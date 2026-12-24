import base64
import hashlib
import hmac
import io
import json
import logging
import os
import platform
import re
import time
from datetime import datetime, timezone, tzinfo
from typing import Any, Optional
from urllib.parse import urlparse
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

# Cold-start diagnosis: time the third-party imports, which load most of the module.
_IMPORT_STARTED = time.monotonic()

import oci  # noqa: E402
import requests  # noqa: E402
from fdk import response  # noqa: E402

_LOG_LEVELS = {
    "CRITICAL": logging.CRITICAL,
    "ERROR": logging.ERROR,
    "WARNING": logging.WARNING,
    "INFO": logging.INFO,
    "DEBUG": logging.DEBUG,
}


QUIET_LIBRARY_LOGGERS = ("urllib3", "requests", "oci", "circuitbreaker")


def _configure_logging() -> logging.Logger:
    level_name = os.environ.get("LOG_LEVEL", "INFO").strip().upper()
    level = _LOG_LEVELS.get(level_name, logging.INFO)
    # LOG_LEVEL applies to the relay logger only. The Fn FDK sets the root
    # logger to DEBUG when it starts (fdk/log.py), so library loggers get an
    # explicit level: urllib3 logs request paths at DEBUG, and the ntfy topic
    # is the path.
    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s %(levelname)s %(message)s",
    )
    for name in QUIET_LIBRARY_LOGGERS:
        logging.getLogger(name).setLevel(logging.WARNING)
    logger = logging.getLogger("ntfy-relay")
    logger.setLevel(level)
    return logger


LOGGER = _configure_logging()
NotificationMessage = tuple[str, str, str, str, str, str]
# (connect, read) timeouts for OCI SDK calls, well inside the 30 s function
# timeout; the SDK default read timeout is 60 s.
OCI_CLIENT_TIMEOUT = (5, 10)
ALERTMANAGER_ROUTE_SUFFIX = "/alertmanager"
# Alarm message types from Oracle's Alarm Message Format reference
# (https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-format.htm).
ALARM_RESOLVED_TYPES = {"OK", "FIRING_TO_OK"}
ALARM_RESET_TYPE = "RESET"
ALARM_MESSAGE_TYPES = {"OK_TO_FIRING", "FIRING_TO_OK", "REPEAT", ALARM_RESET_TYPE}
# Machine architecture of this container (x86_64 or aarch64). On a
# GENERIC_X86_ARM application OCI Functions picks the architecture per
# container, and Oracle asks function owners to log it to confirm the function
# runs on both ("Specifying the Compute Architecture on Which to Run Functions").
RUNTIME_ARCHITECTURE = platform.machine()
# OCI Notifications delivers each message at least once, so a function
# subscription can be invoked twice for one alarm or event. Oracle asks the
# consumer to de-duplicate on "a combination of dedupekey and
# timestampEpochMillis" for alarms and on "eventID" for events
# (https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationbestpractices.htm).
# Oracle's message examples spell the key "dedupeKey"
# (https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-examples.htm),
# its parameter reference "dedupekey"; the relay accepts both.
# The relay turns that identity into an ntfy sequence ID and skips a delivery
# whose sequence ID is already in the topic's message cache. The window covers
# Notifications' default two-hour retry duration
# (https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationoverview.htm);
# ntfy keeps messages for 12 h by default (https://docs.ntfy.sh/config/).
DEDUPE_WINDOW = "3h"
SEQUENCE_ID_PREFIX = "oci-"
# (connect, read): a slow check fails open quickly and leaves the 30 s budget to the publish.
DEDUPE_POLL_TIMEOUT = (3, 5)
# A single "|" is the separator OCI alarm texts use; "||" is left alone.
POLL_HEADER_NAMES = ("Authorization", "CF-Access-Client-Id", "CF-Access-Client-Secret")
SEPARATOR = re.compile(r"(?<!\|)\|(?!\|)")
# OCI Monitoring leaves a dynamic variable such as {{metricValues}} as literal
# text when it has no value, for example in an OK or RESET message. The same page
# documents the triple-brace form ({{{metricValues}}}) that turns off HTML escaping,
# which alarm texts sent to ntfy as plain text use, so both forms are matched
# (https://docs.oracle.com/en-us/iaas/Content/Monitoring/Tasks/update-alarm-dynamic-variables.htm).
UNRESOLVED_VARIABLE = re.compile(r"\{\{\{[^{}\n]*\}\}\}|\{\{[^{}\n]*\}\}")


class RelayAuthError(RuntimeError):
    """Request reached the relay through API Gateway without valid credentials."""


def _log_json(level: int, message: str, **fields: Any) -> None:
    fields.setdefault("architecture", RUNTIME_ARCHITECTURE)
    LOGGER.log(level, "%s %s", message, json.dumps(fields, ensure_ascii=False, sort_keys=True))


def _process_age_seconds() -> Optional[float]:
    """Seconds since this Python process started, or None where /proc is unavailable.

    Uses the process start time (field 22 of /proc/self/stat, in clock ticks since boot)
    and the system uptime (/proc/uptime), both documented in proc(5).
    """
    try:
        with open("/proc/self/stat", encoding="ascii") as stat:
            # Fields after the parenthesised command name start at field 3 (state).
            start_ticks = int(stat.read().rsplit(")", 1)[1].split()[19])
        with open("/proc/uptime", encoding="ascii") as uptime:
            uptime_seconds = float(uptime.read().split()[0])
        return round(uptime_seconds - start_ticks / os.sysconf("SC_CLK_TCK"), 3)
    except (OSError, ValueError, IndexError):
        return None


def _display_zone() -> tzinfo:
    # TZ is the POSIX variable the function configuration already sets; a leading
    # ":" (POSIX "implementation-defined" form) is dropped. zoneinfo reads the system
    # database and falls back to the pinned tzdata package
    # (https://docs.python.org/3/library/zoneinfo.html#data-sources).
    name = os.environ.get("TZ", "").strip().removeprefix(":")
    if not name:
        return timezone.utc
    try:
        return ZoneInfo(name)
    except (ZoneInfoNotFoundError, ValueError):
        _log_json(logging.WARNING, "unknown TZ; showing times in UTC", tz=name)
        return timezone.utc


DISPLAY_ZONE = _display_zone()


# Words this relay adds to a message, by language tag (BCP 47, https://www.rfc-editor.org/rfc/rfc5646).
# The key is the English text, so a missing entry falls back to English. Values copied
# from a payload (names, run statuses) are not translated, except fixed words: severities,
# risk levels and the four message types of the Alarm Message Format.
TRANSLATIONS = {
    "zh-Hans": {
        # Titles
        "CRITICAL": "紧急",
        "WARNING": "警告",
        "RESOLVED": "已恢复",
        "INFO": "提示",
        "COMPLETED": "已完成",
        "NEEDS CONFIRMATION": "等待确认",
        "TEST NOTIFICATION": "测试通知",
        "NOTICE": "通知",
        "RESET": "已结束（无数据）",
        "OCI notification": "OCI 通知",
        "Alertmanager event": "Alertmanager 事件",
        "HCP Terraform notification": "HCP Terraform 通知",
        "notification": "通知",
        # Punctuation: Chinese text uses full-width marks
        ": ": "：",
        ", ": "，",
        # Other severities and risk levels
        "ERROR": "错误",
        "HIGH": "高",
        "MEDIUM": "中",
        "LOW": "低",
        "MINOR": "轻微",
        # Fields shared by several sources
        "source": "来源",
        "severity": "级别",
        "state": "状态",
        "status": "状态",
        "region": "区域",
        "time": "时间",
        "event": "事件",
        "object": "对象",
        # OCI Alarm: message types, and the line in front of the text of an alarm that ended
        "OK_TO_FIRING": "触发中",
        "REPEAT": "触发中（重复提醒）",
        "FIRING_TO_OK": "已恢复",
        "The alarm has recovered. Its text from when it fired:": "告警已恢复。以下是触发时的内容：",
        "The metric stopped reporting, so the alarm ended without a confirmed recovery. Check that the resource is healthy. Its text from when it fired:":
            "指标不再上报，告警自动结束，不代表问题已解决。请确认资源是否正常。以下是触发时的内容：",
        # OCI Alarm and Alertmanager
        "alarm_url": "查看告警",
        "alert": "告警",
        "alerts": "告警数量",
        "started": "首次触发",
        "ended": "恢复时间",
        "runbook": "运行手册",
        "graph": "查看图表",
        "FIRING": "触发中",
        # OCI OS Management Hub
        "OSMH event": "OSMH 事件",
        "Refresh software inventory": "刷新软件清单",
        "Exploit attempt": "漏洞利用尝试",
        "Update all packages job": "安装全部更新",
        "Update bugfix packages job": "安装缺陷修复更新",
        "Update enhancement packages job": "安装功能增强更新",
        "Update other packages job": "安装其他更新",
        "Update selected packages job": "安装所选更新",
        "Update security packages job": "安装安全更新",
        "updates": "可用更新",
        "{count} total": "共 {count} 个",
        "{count} security": "安全 {count} 个",
        "{count} bugfix": "缺陷修复 {count} 个",
        "{count} enhancement": "功能增强 {count} 个",
        "{count} other": "其他 {count} 个",
        "os": "系统",
        "reboot_required": "需要重启",
        "yes": "是",
        "no": "否",
        "security_errata": "安全公告",
        "package_examples": "软件包示例",
        "resource_id": "资源 ID",
        "next_hop": "下一步",
        "review the managed instance and investigate the related security advisory before changing packages.":
            "先检查这台实例，查看相关安全公告，再改动软件包。",
        "review this managed instance in OCI OS Management Hub before scheduling maintenance.":
            "先在 OCI OS Management Hub 查看这台实例，再安排维护。",
        # OCI Cloud Guard
        "problem": "问题",
        "detected": "已发现",
        "dismissed": "已忽略",
        "resolved": "已解决",
        "risk": "风险",
        "UNKNOWN": "未知",
        "resource": "资源",
        "resource_type": "资源类型",
        "recommendation": "处理建议",
        "compartment": "区间",
        "first_detected": "首次发现",
        "last_detected": "最近发现",
        "problem_id": "问题 ID",
        # HCP Terraform
        "trigger": "触发原因",
        "organization": "组织",
        "workspace": "工作区",
        "notification_configuration_id": "通知配置 ID",
        "branch": "分支",
        "commit": "提交",
        "run_id": "运行 ID",
        "pull_request": "拉取请求",
        "run_url": "查看运行",
        "HCP Terraform notification verification": "HCP Terraform 测试通知",
        "verification request": "测试请求",
        "The run waits for confirmation: confirm or discard the apply (or override the policy check) in HCP Terraform.":
            "有一次运行在等你确认。请到 HCP Terraform 确认或放弃 apply；如果卡在策略检查，也可以选择放行。",
    },
}


def _message_language() -> str:
    # A setting of its own rather than LANG: images set LANG for their own reasons, and
    # that must not change what a phone shows.
    name = os.environ.get("NTFY_LANGUAGE", "").strip()
    supported = ["en", *TRANSLATIONS]
    for language in supported:
        # Language tags are case-insensitive (RFC 5646, section 2.1.1).
        if name.lower() == language.lower():
            return language
    if name:
        _log_json(logging.WARNING, "unknown NTFY_LANGUAGE; showing messages in English", language=name, supported=supported)
    return "en"


MESSAGE_LANGUAGE = _message_language()


def _t(text: str) -> str:
    """Return the relay's own text in the message language. For display only: compare the English text."""
    return TRANSLATIONS.get(MESSAGE_LANGUAGE, {}).get(text, text)


def _parse_time(value: str) -> Optional[datetime]:
    """Parse an ISO 8601 time; None when it does not parse or is Go's zero time."""
    try:
        moment = datetime.fromisoformat(value.strip())
    except (TypeError, ValueError, AttributeError):
        return None
    if moment.tzinfo is None:
        moment = moment.replace(tzinfo=timezone.utc)
    if moment.year < 1971:
        # Alertmanager sends 0001-01-01T00:00:00Z for an unset endsAt.
        return None
    return moment


def _display_time(value: str) -> str:
    """Render an ISO 8601 time in DISPLAY_ZONE, e.g. "2026-11-16 16:43:30 JST".

    A value that does not parse is returned unchanged, so an upstream format
    change never hides the time; Go's zero time and "" render as "".
    """
    if not value:
        return ""
    moment = _parse_time(value)
    if moment is None:
        return "" if value.strip().startswith("0001-01-01") else value
    return _format_time(moment)


def _format_time(moment: datetime) -> str:
    return moment.astimezone(DISPLAY_ZONE).strftime("%Y-%m-%d %H:%M:%S %Z")


def _require_env(name: str) -> str:
    value = os.environ.get(name, "").strip()
    if not value:
        raise RuntimeError(f"missing required env: {name}")
    return value


def _get_secret_value(vault_id: str, secret_name: str) -> str:
    signer = oci.auth.signers.get_resource_principals_signer()
    secrets_client = oci.secrets.SecretsClient(config={}, signer=signer, timeout=OCI_CLIENT_TIMEOUT)
    bundle = secrets_client.get_secret_bundle_by_name(
        secret_name=secret_name,
        vault_id=vault_id,
        stage="CURRENT",
    ).data
    content = bundle.secret_bundle_content.content
    return base64.b64decode(content).decode("utf-8").strip()


def _get_optional_secret_value(vault_id: str, env_name: str) -> str:
    secret_name = os.environ.get(env_name, "").strip()
    if not secret_name:
        return ""
    return _get_secret_value(vault_id, secret_name)


def _ctx_headers(ctx: Any) -> dict[str, str]:
    # HTTPHeaders holds only the caller's headers on API Gateway invocations;
    # Headers merges them with Fn platform headers, so prefer the former.
    for accessor_name in ("HTTPHeaders", "Headers"):
        accessor = getattr(ctx, accessor_name, None)
        if accessor is None:
            continue
        headers = accessor() if callable(accessor) else accessor
        if not headers:
            continue
        return {
            str(key).lower(): ",".join(str(value_part) for value_part in value) if isinstance(value, list) else str(value)
            for key, value in dict(headers).items()
        }
    return {}


def _ctx_request_url(ctx: Any) -> str:
    accessor = getattr(ctx, "RequestURL", None)
    if accessor is None:
        return ""
    request_url = accessor() if callable(accessor) else accessor
    return str(request_url).strip() if request_url else ""


def _parse_payload(raw_text: str) -> tuple[dict[str, Any], dict[str, Any]]:
    payload: dict[str, Any] = {}
    message_body: dict[str, Any] = {}

    try:
        parsed = json.loads(raw_text)
    except json.JSONDecodeError:
        return payload, message_body
    if not isinstance(parsed, dict):
        return payload, message_body
    payload = parsed

    body = payload.get("body")
    if isinstance(body, str):
        try:
            decoded = json.loads(body)
            if isinstance(decoded, dict):
                message_body = decoded
        except json.JSONDecodeError:
            message_body = {}
    elif isinstance(body, dict):
        message_body = body

    return payload, message_body


def _pick(*values: Any) -> str:
    for value in values:
        if isinstance(value, str) and value.strip():
            return value.strip()
    return ""


def _pick_path(payload: dict[str, Any], *paths: tuple[str, ...]) -> str:
    for path in paths:
        current: Any = payload
        for key in path:
            if not isinstance(current, dict) or key not in current:
                current = None
                break
            current = current[key]
        if isinstance(current, str) and current.strip():
            return current.strip()
    return ""


def _first_dict(items: Any) -> dict[str, Any]:
    if isinstance(items, list):
        for item in items:
            if isinstance(item, dict):
                return item
    return {}


def _first_notification(payload: dict[str, Any]) -> dict[str, Any]:
    return _first_dict(payload.get("notifications"))


def _strip_prefix(value: str, prefix: str) -> str:
    if value.lower().startswith(prefix.lower()):
        return value[len(prefix):].strip()
    return value.strip()


def _header_safe_value(value: str, fallback: str) -> str:
    """Return a header value that ntfy reads back unchanged.

    HTTP clients send non-ASCII header text as Latin-1 bytes, which ntfy keeps
    as invalid UTF-8. ntfy decodes RFC 2047 encoded words in headers instead
    (https://docs.ntfy.sh/publish/#message-title, server/util.go
    maybeDecodeHeader), so any non-ASCII value is sent as one UTF-8 base64
    encoded word.
    """
    candidate = value.strip() or fallback
    if candidate.isascii():
        return candidate
    encoded = base64.b64encode(candidate.encode("utf-8")).decode("ascii")
    return f"=?UTF-8?B?{encoded}?="


def _drop_unresolved_variables(text: str) -> str:
    """Remove literal OCI dynamic variables, with the " | " separators around them."""
    lines = []
    for line in text.splitlines():
        if not UNRESOLVED_VARIABLE.search(line):
            lines.append(line)
            continue
        parts = [re.sub(r"\s{2,}", " ", part).strip() for part in SEPARATOR.split(UNRESOLVED_VARIABLE.sub("", line))]
        lines.append(" | ".join(part for part in parts if part.strip(" .,;:。，；：")))
    return "\n".join(lines)


def _sequence_id(raw_text: str) -> str:
    """ntfy sequence ID for an OCI alarm or event, or "" when the payload has no identity.

    ntfy accepts [-_A-Za-z0-9]{1,64} (server.go sequenceIDRegex), so the identity is hashed.
    """
    try:
        payload = json.loads(raw_text) if raw_text else {}
    except json.JSONDecodeError:
        return ""
    if not isinstance(payload, dict):
        return ""
    event_id = _pick(payload.get("eventID"))
    dedupe_key = _pick(payload.get("dedupeKey"), payload.get("dedupekey"))
    millis = payload.get("timestampEpochMillis")
    if isinstance(millis, bool) or not isinstance(millis, (int, str)):
        millis = ""
    millis = str(millis).strip()
    if event_id:
        identity = f"event|{event_id}"
    elif dedupe_key and millis:
        identity = f"alarm|{dedupe_key}|{millis}|{_pick(payload.get('type'))}"
    else:
        return ""
    return SEQUENCE_ID_PREFIX + hashlib.sha256(identity.encode("utf-8")).hexdigest()[:40]


def _already_published(url: str, headers: dict[str, str], sequence_id: str) -> bool:
    """True when the topic cache already holds a message with this sequence ID.

    Polls the cached messages (https://docs.ntfy.sh/subscribe/api/#poll-for-messages);
    a message published with X-Sequence-ID carries it as sequence_id. Only
    credentials are sent: ntfy reads Title, Tags and Priority request headers
    as subscribe filters (server/types.go parseQueryFilters).
    """
    poll_headers = {name: value for name, value in headers.items() if name in POLL_HEADER_NAMES}
    poll = requests.get(
        f"{url}/json",
        params={"poll": "1", "since": DEDUPE_WINDOW},
        headers=poll_headers,
        timeout=DEDUPE_POLL_TIMEOUT,
    )
    poll.raise_for_status()
    for line in poll.text.splitlines():
        try:
            message = json.loads(line)
        except json.JSONDecodeError:
            continue
        if isinstance(message, dict) and message.get("event") == "message" and message.get("sequence_id") == sequence_id:
            return True
    return False


def _priority_for_tag(tag: str, *, resolved: bool = False) -> str:
    if resolved:
        return "2"
    if tag == "rotating_light":
        return "5"
    if tag == "warning":
        return "4"
    if tag in ("information_source", "hourglass_flowing_sand"):
        # Nothing to act on now: ntfy priority 2 neither sounds nor vibrates
        # (https://docs.ntfy.sh/publish/#message-priority).
        return "2"
    return "3"


# Lock-screen layout shared by every source: the title says the state and what
# is affected, the first body line is the human-readable explanation, the
# second compresses source and metadata into one line, and links come last.
# ntfy shows the emoji of the first tag before the title, so titles carry none
# (https://docs.ntfy.sh/publish/#tags-emojis).
STATE_WORDS = {
    "rotating_light": "CRITICAL",
    "warning": "WARNING",
    "white_check_mark": "RESOLVED",
    "information_source": "INFO",
    "hourglass_flowing_sand": "NEEDS CONFIRMATION",
}


def _state_word(tag: str) -> str:
    return _t(STATE_WORDS.get(tag, "NOTICE"))


def _titles(state: str, what: str, fallback: str) -> tuple[str, str]:
    display_title = f"{state} · {what}"
    return display_title, _header_safe_value(display_title, fallback)


def _field(name: str, value: str) -> str:
    return f"{_t(name)}{_t(': ')}{value}"


def _meta_line(source: str, *fields: tuple[str, str]) -> str:
    return " · ".join(_field(name, value) for name, value in (("source", source), *fields) if value)


def _build_publish_headers(
    *,
    token: str,
    header_title: str,
    tag: str,
    priority: str,
    click: str,
    cf_access_client_id: str,
    cf_access_client_secret: str,
    sequence_id: str = "",
) -> dict[str, str]:
    headers = {
        "Authorization": f"Bearer {token}",
        "Title": header_title,
        "Tags": tag,
        "Priority": priority,
    }
    if click:
        headers["Click"] = click
    if sequence_id:
        headers["X-Sequence-ID"] = sequence_id
    if cf_access_client_id and cf_access_client_secret:
        headers["CF-Access-Client-Id"] = cf_access_client_id
        headers["CF-Access-Client-Secret"] = cf_access_client_secret
    return headers


def _verify_bearer_token(headers: dict[str, str], expected_token: str) -> None:
    authorization = headers.get("authorization", "").strip()
    if not authorization.lower().startswith("bearer "):
        raise RelayAuthError("missing bearer authorization header")
    provided = authorization.split(" ", 1)[1].strip()
    if not hmac.compare_digest(provided, expected_token):
        raise RelayAuthError("invalid bearer token")


def _redact(text: str, secret_values: list[str]) -> str:
    for value in secret_values:
        if value:
            text = text.replace(value, "<redacted>")
    return text



def _coerce_int(value: Any) -> int:
    if isinstance(value, bool):
        return int(value)
    if isinstance(value, int):
        return value
    if isinstance(value, str):
        try:
            return int(value.strip())
        except ValueError:
            return 0
    return 0


def _field_value(item: Any, *names: str) -> Any:
    for name in names:
        dict_keys = {name, name.replace("_", "-")}
        if isinstance(item, dict):
            for dict_key in dict_keys:
                if dict_key in item:
                    return item[dict_key]
            continue
        for attr_name in {name, name.replace("-", "_")}:
            if hasattr(item, attr_name):
                return getattr(item, attr_name)
    return None


def _oci_items(result: Any) -> list[Any]:
    data = getattr(result, "data", None)
    if isinstance(data, list):
        return data
    items = getattr(data, "items", None)
    if isinstance(items, list):
        return items
    return []


def _is_osmh_event(raw_text: str) -> bool:
    try:
        payload = json.loads(raw_text) if raw_text else {}
    except json.JSONDecodeError:
        return False
    if not isinstance(payload, dict):
        return False
    event_type = _pick(payload.get("eventType"))
    source = _pick(payload.get("source"))
    return source.lower() == "osmh" or event_type.startswith("com.oraclecloud.osmh.")


OSMH_EVENT_LABELS = {
    "com.oraclecloud.osmh.refreshsoftwareonmanagedinstance": "Refresh software inventory",
    "com.oraclecloud.osmh.createevent.exploitattempt": "Exploit attempt",
    "com.oraclecloud.osmh.createevent.softwareupdate.updateallpackages": "Update all packages job",
    "com.oraclecloud.osmh.createevent.softwareupdate.updatebugfix": "Update bugfix packages job",
    "com.oraclecloud.osmh.createevent.softwareupdate.updateenhancement": "Update enhancement packages job",
    "com.oraclecloud.osmh.createevent.softwareupdate.updateother": "Update other packages job",
    "com.oraclecloud.osmh.createevent.softwareupdate.updatepackages": "Update selected packages job",
    "com.oraclecloud.osmh.createevent.softwareupdate.updatesecurity": "Update security packages job",
}
# Substrings that mark an OSMH event as a failure rather than routine status.
OSMH_FAILURE_MARKERS = ("crash", "fail", "error")


def _osmh_event_label(event_type: str) -> str:
    if event_type in OSMH_EVENT_LABELS:
        return _t(OSMH_EVENT_LABELS[event_type])
    return _strip_prefix(event_type, "com.oraclecloud.osmh.") or _t("OSMH event")


def _get_osmh_managed_instance_summary(managed_instance_id: str) -> dict[str, Any]:
    signer = oci.auth.signers.get_resource_principals_signer()
    client = oci.os_management_hub.ManagedInstanceClient(config={}, signer=signer, timeout=OCI_CLIENT_TIMEOUT)
    managed_instance = client.get_managed_instance(managed_instance_id=managed_instance_id).data

    summary = {
        "display_name": _pick(str(_field_value(managed_instance, "display_name") or "")),
        "updates_available": _coerce_int(_field_value(managed_instance, "updates_available")),
        "security_updates_available": _coerce_int(_field_value(managed_instance, "security_updates_available")),
        "bug_updates_available": _coerce_int(_field_value(managed_instance, "bug_updates_available")),
        "enhancement_updates_available": _coerce_int(_field_value(managed_instance, "enhancement_updates_available")),
        "other_updates_available": _coerce_int(_field_value(managed_instance, "other_updates_available")),
        "reboot_required": bool(_field_value(managed_instance, "is_reboot_required")),
        "os_name": _pick(str(_field_value(managed_instance, "os_name") or "")),
        "os_version": _pick(str(_field_value(managed_instance, "os_version") or "")),
    }

    if summary["security_updates_available"] > 0:
        try:
            security_errata = []
            for item in _oci_items(
                client.list_managed_instance_errata(
                    managed_instance_id=managed_instance_id,
                    classification_type=["SECURITY"],
                    limit=2,
                    sort_by="name",
                )
            ):
                advisory_name = _pick(str(_field_value(item, "name") or ""))
                if advisory_name:
                    security_errata.append(advisory_name)
            summary["security_errata"] = security_errata
        except Exception as exc:  # noqa: BLE001
            _log_json(
                logging.WARNING,
                "failed to enrich OSMH security errata",
                managed_instance_id=managed_instance_id,
                error_type=type(exc).__name__,
                error=str(exc),
            )

    if summary["updates_available"] > 0:
        package_kwargs: dict[str, Any] = {
            "managed_instance_id": managed_instance_id,
            "limit": 3,
            "sort_by": "displayName",
        }
        if summary["security_updates_available"] > 0:
            package_kwargs["classification_type"] = ["SECURITY"]
        try:
            package_examples = []
            for item in _oci_items(client.list_managed_instance_updatable_packages(**package_kwargs)):
                package_name = _pick(str(_field_value(item, "name") or ""))
                if package_name:
                    package_examples.append(package_name)
            summary["package_examples"] = package_examples
        except Exception as exc:  # noqa: BLE001
            _log_json(
                logging.WARNING,
                "failed to enrich OSMH package examples",
                managed_instance_id=managed_instance_id,
                error_type=type(exc).__name__,
                error=str(exc),
            )

    return summary


def _format_osmh_message(raw_text: str) -> NotificationMessage:
    payload = json.loads(raw_text) if raw_text else {}
    if not isinstance(payload, dict):
        raise RuntimeError("unexpected OSMH event payload")

    event_type = _pick(payload.get("eventType"))
    event_label = _osmh_event_label(event_type)
    event_time = _pick(payload.get("eventTime"), payload.get("time"))
    data = payload.get("data") if isinstance(payload.get("data"), dict) else {}
    resource_id = _pick(data.get("resourceId"))
    resource_name = _pick(data.get("resourceName"))

    summary: dict[str, Any] = {}
    if resource_id:
        try:
            summary = _get_osmh_managed_instance_summary(resource_id)
        except Exception as exc:  # noqa: BLE001
            _log_json(
                logging.WARNING,
                "failed to enrich OSMH notification",
                event_type=event_type,
                resource_id=resource_id,
                error_type=type(exc).__name__,
                error=str(exc),
            )

    instance_name = _pick(summary.get("display_name"), resource_name, resource_id)

    total_updates = _coerce_int(summary.get("updates_available"))
    security_updates = _coerce_int(summary.get("security_updates_available"))
    bug_updates = _coerce_int(summary.get("bug_updates_available"))
    enhancement_updates = _coerce_int(summary.get("enhancement_updates_available"))
    other_updates = _coerce_int(summary.get("other_updates_available"))

    os_name = _pick(str(summary.get("os_name") or ""))
    os_version = _pick(str(summary.get("os_version") or ""))
    lines = []
    if summary:
        update_parts = [_t("{count} total").format(count=total_updates), _t("{count} security").format(count=security_updates)]
        if bug_updates:
            update_parts.append(_t("{count} bugfix").format(count=bug_updates))
        if enhancement_updates:
            update_parts.append(_t("{count} enhancement").format(count=enhancement_updates))
        if other_updates:
            update_parts.append(_t("{count} other").format(count=other_updates))
        lines.append(_field("updates", _t(", ").join(update_parts)))
    else:
        lines.append(event_label)
    lines.append(_meta_line(
        "OCI OS Management Hub",
        ("object", instance_name),
        ("event", event_label),
        ("time", _display_time(event_time) if event_time else ""),
        ("os", " ".join(part for part in [os_name, os_version] if part)),
        ("reboot_required", _t("yes" if summary.get("reboot_required") else "no") if summary else ""),
    ))

    if summary:
        security_errata = summary.get("security_errata") if isinstance(summary.get("security_errata"), list) else []
        if security_errata:
            lines.append(_field("security_errata", _t(", ").join(str(item) for item in security_errata[:2])))

        package_examples = summary.get("package_examples") if isinstance(summary.get("package_examples"), list) else []
        if package_examples:
            lines.append(_field("package_examples", _t(", ").join(str(item) for item in package_examples[:3])))
    elif resource_id:
        lines.append(_field("resource_id", resource_id))

    if event_type == "com.oraclecloud.osmh.createevent.exploitattempt":
        lines.append(_field("next_hop", _t("review the managed instance and investigate the related security advisory before changing packages.")))
    else:
        lines.append(_field("next_hop", _t("review this managed instance in OCI OS Management Hub before scheduling maintenance.")))

    tag = "information_source"
    resolved = False
    if event_type == "com.oraclecloud.osmh.createevent.exploitattempt":
        tag = "rotating_light"
    elif any(marker in event_type for marker in OSMH_FAILURE_MARKERS):
        tag = "warning"
    elif event_type in OSMH_EVENT_LABELS and total_updates == 0 and summary:
        # Only known inventory/update events with nothing pending are done.
        tag = "white_check_mark"
        resolved = True

    priority = _priority_for_tag(tag, resolved=resolved)
    if tag == "information_source" and event_type not in OSMH_EVENT_LABELS:
        # An event type this relay does not know yet keeps the default priority
        # instead of going silent with the routine ones.
        priority = "3"
    display_title, header_title = _titles(_t("COMPLETED") if resolved else _state_word(tag), f"{instance_name}{_t(': ')}{event_label}", "OCI OSMH")
    return display_title, header_title, "\n".join(lines).strip(), tag, priority, ""


def _is_cloud_guard_event(raw_text: str) -> bool:
    try:
        payload = json.loads(raw_text) if raw_text else {}
    except json.JSONDecodeError:
        return False
    if not isinstance(payload, dict):
        return False
    return _pick(payload.get("eventType")).startswith("com.oraclecloud.cloudguard.")


def _format_cloud_guard_message(raw_text: str) -> NotificationMessage:
    # Field layout follows Oracle's Cloud Guard event reference
    # (https://docs.oracle.com/iaas/cloud-guard/using/export-notifs-config.htm):
    # data.resourceName is the problem name, data.resourceId the problem OCID,
    # and data.additionalDetails carries the risk level and affected resource.
    payload = json.loads(raw_text) if raw_text else {}
    if not isinstance(payload, dict):
        raise RuntimeError("unexpected Cloud Guard event payload")

    event_type = _pick(payload.get("eventType"))
    data = payload.get("data") if isinstance(payload.get("data"), dict) else {}
    details = data.get("additionalDetails") if isinstance(data.get("additionalDetails"), dict) else {}

    event_label = {
        "com.oraclecloud.cloudguard.problemdetected": "detected",
        "com.oraclecloud.cloudguard.problemdismissed": "dismissed",
        "com.oraclecloud.cloudguard.problemremediated": "resolved",
    }.get(event_type, _strip_prefix(event_type, "com.oraclecloud.cloudguard."))
    risk = _pick(details.get("riskLevel")).upper()
    problem_name = _pick(data.get("resourceName"), details.get("problemType"), _t("problem"))

    description = _pick(details.get("problemDescription"))
    recommendation = _pick(details.get("problemRecommendation"))
    lines = [
        description or _field("problem", problem_name),
        _meta_line(
            "OCI Cloud Guard",
            ("risk", _t(risk or "UNKNOWN")),
            ("event", _t(event_label)),
            ("resource", _pick(details.get("resourceName"))),
            ("resource_type", _pick(details.get("resourceType"))),
            ("region", _pick(details.get("region"))),
        ),
    ]
    if recommendation:
        lines.append(_field("recommendation", recommendation))
    for label, value in (
        ("compartment", _pick(data.get("compartmentName"))),
        ("status", _pick(details.get("status"))),
        ("first_detected", _display_time(_pick(details.get("firstDetected")))),
        ("last_detected", _display_time(_pick(details.get("lastDetected")))),
        ("problem_id", _pick(data.get("resourceId"))),
    ):
        if value:
            lines.append(_field(label, value))

    resolved = event_label in {"dismissed", "resolved"}
    if resolved:
        tag = "white_check_mark"
    elif risk == "CRITICAL":
        tag = "rotating_light"
    elif risk == "HIGH":
        tag = "warning"
    else:
        tag = "information_source"

    # A dismissed problem was not fixed, so the title says which of the two it is.
    state_word = _t(event_label).upper() if resolved else _state_word(tag)
    display_title, header_title = _titles(state_word, problem_name, "OCI Cloud Guard")
    return display_title, header_title, "\n".join(lines).strip(), tag, _priority_for_tag(tag, resolved=resolved), ""


def _object_scope(labels: dict[str, Any]) -> str:
    scope_parts = [
        _pick(labels.get("namespace")),
        _pick(labels.get("pod"), labels.get("persistentvolumeclaim"), labels.get("node"), labels.get("instance")),
    ]
    scope_parts = [part for part in scope_parts if part]
    return "/".join(scope_parts)


def _format_message(raw_text: str) -> NotificationMessage:
    payload, body = _parse_payload(raw_text)

    title = _pick(
        _drop_unresolved_variables(_pick(payload.get("title"))),
        body.get("alarmDisplayName"),
        body.get("displayName"),
        body.get("type"),
        _t("OCI notification"),
    )
    severity = _pick(body.get("severity"), payload.get("severity"))
    lifecycle = _pick(
        body.get("lifecycleState"),
        body.get("status"),
        payload.get("type"),
    )
    region = _pick(body.get("region"), payload.get("region"))
    timestamp = _pick(
        body.get("timestamp"),
        body.get("eventTime"),
        payload.get("timestamp"),
    )
    # Raw alarm messages carry a plain-text "body" and an "alarmMetaData" list
    # with the alarm URL and summary.
    alarm_metadata = _first_dict(payload.get("alarmMetaData"))
    plain_body = payload.get("body") if isinstance(payload.get("body"), str) and not body else ""
    # Clean each candidate before picking, so a body made only of unresolved
    # variables falls through to the next one instead of to the raw payload.
    summary = _pick(*(
        _drop_unresolved_variables(value) if isinstance(value, str) else value
        for value in (
            body.get("body"),
            body.get("summary"),
            body.get("message"),
            plain_body,
            alarm_metadata.get("alarmSummary"),
        )
    ))
    click = _pick(alarm_metadata.get("alarmUrl"))
    normalized_state = lifecycle.upper() if lifecycle else "EVENT"
    state = ""
    if lifecycle:
        state = _t(normalized_state) if normalized_state in ALARM_MESSAGE_TYPES else normalized_state
    tag = "warning"
    resolved = False
    if normalized_state in ALARM_RESOLVED_TYPES:
        tag = "white_check_mark"
        resolved = True
    elif normalized_state == ALARM_RESET_TYPE:
        # RESET means the alarm is back to OK because the firing metric stream
        # went missing; Oracle asks to check the resource. Publish it at ntfy's
        # default priority: below a firing alarm, but not silent like a recovery.
        tag = "information_source"
    elif severity.upper() in {"CRITICAL", "ERROR"}:
        tag = "rotating_light"
    elif severity.upper() == "INFO":
        tag = "information_source"

    # RESET is neither firing nor recovered (Oracle: the metric stream went
    # missing), so the title says so instead of a severity word.
    ended = resolved or normalized_state == ALARM_RESET_TYPE
    state_word = _t("RESET") if normalized_state == ALARM_RESET_TYPE else _state_word(tag)
    # The title carries the state of an ended alarm and the severity of a firing one;
    # the metadata line adds only the other.
    severity_word = _t(severity.upper()) if severity else ""
    meta = _meta_line(
        "OCI Alarm",
        ("severity", severity_word if severity_word != state_word else ""),
        ("state", "" if ended else state),
        ("region", region),
        ("time", _display_time(timestamp) if timestamp else ""),
    )
    # Without a summary the raw payload is the only explanation; keep the
    # metadata line first so the lock screen still says where it came from.
    lines = [summary, meta] if summary else [meta, raw_text[:4000]]
    if click:
        lines.append(_field("alarm_url", click))

    # An alarm has one body for all its messages and no conditional syntax, so the
    # text of an ended alarm still describes the problem as present. Keep it, as
    # Grafana's and Alertmanager's default templates do, and say first that it is over.
    if summary and resolved:
        lines.insert(0, _t("The alarm has recovered. Its text from when it fired:"))
    elif summary and normalized_state == ALARM_RESET_TYPE:
        lines.insert(0, _t(
            "The metric stopped reporting, so the alarm ended without a confirmed recovery."
            " Check that the resource is healthy. Its text from when it fired:"
        ))

    display_title, header_title = _titles(state_word, title, "OCI Alarm")
    priority = "3" if normalized_state == ALARM_RESET_TYPE else _priority_for_tag(tag, resolved=resolved)
    return display_title, header_title, "\n".join(lines).strip(), tag, priority, click



def _verify_hcp_signature(raw_body: bytes, signature: str, token: str) -> None:
    expected = hmac.new(token.encode("utf-8"), raw_body, hashlib.sha512).hexdigest()
    provided = signature.strip()
    if provided.startswith("sha512="):
        provided = provided.split("=", 1)[1]
    if not hmac.compare_digest(provided.lower(), expected.lower()):
        raise RelayAuthError("invalid HCP Terraform notification signature")


def _merged(fallback: Any, preferred: Any) -> dict[str, Any]:
    merged = dict(fallback) if isinstance(fallback, dict) else {}
    if isinstance(preferred, dict):
        merged.update(preferred)
    return merged


def _format_alertmanager_message(raw_text: str) -> NotificationMessage:
    payload = json.loads(raw_text) if raw_text else {}
    if not isinstance(payload, dict):
        raise RuntimeError("unexpected Alertmanager webhook payload")

    alerts = [item for item in payload.get("alerts", []) if isinstance(item, dict)]
    if not alerts:
        raise RuntimeError("missing Alertmanager alerts")

    first_alert = alerts[0]
    # commonLabels / commonAnnotations hold only values shared by every alert
    # in the group, so fall back to the first alert for anything missing.
    labels = _merged(first_alert.get("labels"), payload.get("commonLabels"))
    annotations = _merged(first_alert.get("annotations"), payload.get("commonAnnotations"))

    status = _pick(payload.get("status"), first_alert.get("status"), "firing").lower()
    severity = _pick(labels.get("severity"), "warning").lower()
    alertname = _pick(labels.get("alertname"), _t("Alertmanager event"))
    scope = _object_scope(labels)
    summary = _pick(annotations.get("summary"))
    description = _pick(annotations.get("description"))
    runbook_url = _pick(annotations.get("runbook_url"))
    generator_url = _pick(first_alert.get("generatorURL"), payload.get("externalURL"))
    alert_count = str(len(alerts))

    display_title = f"Alertmanager | {_t(status.upper())} | {alertname}"
    if scope:
        display_title = f"{display_title} | {scope}"
    header_title = _header_safe_value(display_title, "Alertmanager")

    lines = [
        _field("source", "Alertmanager"),
        _field("status", _t(status.upper())),
        _field("severity", _t(severity.upper())),
        _field("alert", alertname),
    ]
    if scope:
        lines.append(_field("object", scope))
    if alert_count != "1":
        lines.append(_field("alerts", alert_count))
    # A group can hold alerts that started at different times: show the earliest
    # start and, once resolved, the latest end.
    starts = [m for m in (_parse_time(_pick(a.get("startsAt"))) for a in alerts) if m]
    if starts:
        lines.append(_field("started", _format_time(min(starts))))
    ends = [m for m in (_parse_time(_pick(a.get("endsAt"))) for a in alerts) if m] if status == "resolved" else []
    if ends:
        lines.append(_field("ended", _format_time(max(ends))))
    if summary:
        lines.append("")
        lines.append(summary)
    if description and description != summary:
        lines.append("")
        lines.append(description)
    if runbook_url:
        lines.append("")
        lines.append(_field("runbook", runbook_url))
    elif generator_url:
        lines.append("")
        lines.append(_field("graph", generator_url))

    tag = "warning"
    if status == "resolved":
        tag = "white_check_mark"
    elif severity in {"critical", "error"}:
        tag = "rotating_light"

    # The runbook is the operator's next step and is usually public. generatorURL
    # comes from Prometheus --web.external-url, which defaults to the in-cluster
    # address, so a phone cannot open it; keep it only as the fallback.
    click = runbook_url or generator_url
    return display_title, header_title, "\n".join(lines).strip(), tag, _priority_for_tag(tag, resolved=status == "resolved"), click


def _format_hcp_message(raw_text: str) -> NotificationMessage:
    payload = json.loads(raw_text) if raw_text else {}
    if not isinstance(payload, dict):
        raise RuntimeError("unexpected HCP Terraform webhook payload")

    notification = _first_notification(payload)
    # HCP Terraform puts the run status in notifications[].run_status
    # (https://developer.hashicorp.com/terraform/cloud-docs/api-docs/notification-configurations/workspace#run-notification-payload).
    run_status = _pick(
        _pick_path(notification, ("run_status",)),
        _pick_path(
            payload,
            ("run_status",),
            ("run", "status"),
            ("data", "attributes", "status"),
        ),
    )
    trigger = _pick(
        _pick_path(payload, ("trigger",), ("run", "trigger"), ("notification_trigger",)),
        _pick_path(notification, ("trigger",)),
    )
    run_message = _pick(
        _pick_path(payload, ("message",), ("run_message",), ("run", "message")),
        _pick_path(notification, ("message",)),
    )
    organization = _pick_path(payload, ("organization_name",), ("organization", "name"))
    workspace = _pick_path(payload, ("workspace_name",), ("workspace", "name"))
    run_url = _pick_path(payload, ("run_url",), ("run", "url"))
    run_id = _pick_path(payload, ("run_id",), ("run", "id"))
    branch = _pick_path(payload, ("vcs_branch_name",), ("run", "vcs_branch_name"), ("vcs", "branch"))
    commit_sha = _pick_path(payload, ("vcs_commit_sha",), ("run", "vcs_commit_sha"), ("vcs", "commit_sha"))
    pull_request_url = _pick_path(payload, ("vcs_pull_request_url",), ("run", "vcs_pull_request_url"), ("vcs", "pull_request_url"))
    notification_configuration_id = _pick_path(payload, ("notification_configuration_id",))

    if trigger.lower() == "verification":
        verification_target = _pick(
            _strip_prefix(run_message, "Verification of"),
            workspace,
            notification_configuration_id,
            _t("notification"),
        )
        title, header_title = _titles(_t("TEST NOTIFICATION"), verification_target, "HCP Terraform verification")
        lines = [
            run_message or _t("HCP Terraform notification verification"),
            _meta_line("HCP Terraform", ("trigger", "verification"), ("organization", organization), ("workspace", workspace)),
        ]
        if notification_configuration_id:
            lines.append(_field("notification_configuration_id", notification_configuration_id))
        return title, header_title, "\n".join(lines).strip(), "information_source", "2", ""

    title = _pick(workspace, _t("HCP Terraform notification"))
    status = run_status.lower()
    trigger_name = trigger.lower()

    meta = _meta_line(
        "HCP Terraform",
        ("status", run_status),
        ("trigger", trigger),
        ("branch", branch),
        ("commit", commit_sha[:12]),
    )
    lines = [run_message, meta] if run_message else [meta, raw_text[:4000] if raw_text else _t("verification request")]
    for label, value in (
        ("organization", organization),
        ("run_id", run_id),
        ("pull_request", pull_request_url),
        ("run_url", run_url),
    ):
        if value:
            lines.append(_field(label, value))

    # Classify on both the run status and the trigger: a run:needs_attention
    # notification can carry a non-error status such as "planned".
    tag = "information_source"
    if "error" in status or "error" in trigger_name:
        tag = "rotating_light"
    elif "attention" in status or "attention" in trigger_name:
        # run:needs_attention: the run waits for someone to confirm the apply or override a
        # policy check (HCP Terraform notification triggers). Nothing failed and the run
        # waits as long as needed, so it is a silent to-do rather than a page.
        tag = "hourglass_flowing_sand"
        first = run_message.splitlines()[0] if run_message else ""
        lines = [
            _t("The run waits for confirmation: confirm or discard the apply (or override the policy check) in HCP Terraform."),
            *([first] if first else []),
            meta,
            *lines[2 if run_message else 1:],
        ]
    elif status in {"applied", "planned_and_finished", "completed"} or (not status and "completed" in trigger_name):
        tag = "white_check_mark"

    resolved = tag == "white_check_mark"
    # Reason before the workspace: workspace names are long and a phone cuts the title at the end.
    # notifications[].message is HCP's human-readable reason, such as "Run Canceled"
    # (https://developer.hashicorp.com/terraform/cloud-docs/api-docs/notification-configurations/workspace);
    # run_status is the fallback.
    reason = _pick(_pick_path(notification, ("message",)), run_status)
    if tag == "hourglass_flowing_sand":
        # HCP's own wording ("Cost Estimated - Needs Confirmation") names a run stage, not
        # what is wanted; the state word already says it, so keep the workspace visible.
        reason = ""
    what = f"{reason} · {title}" if reason else title
    # A finished run is not a recovery: nothing was reported broken before it.
    state_word = _t("COMPLETED") if resolved else _state_word(tag)
    display_title, header_title = _titles(state_word, what, "HCP Terraform notification")
    return display_title, header_title, "\n".join(lines).strip(), tag, _priority_for_tag(tag, resolved=resolved), run_url


def handler(ctx, data: Optional[io.BytesIO] = None):
    stage = "init"
    try:
        stage = "load_env"
        ntfy_host = _require_env("NTFY_HOST")
        vault_id = _require_env("OCI_VAULT_ID")
        topic_secret_name = _require_env("NTFY_TOPIC_SECRET_NAME")
        token_secret_name = _require_env("NTFY_TOKEN_SECRET_NAME")
        headers = _ctx_headers(ctx)
        request_url = _ctx_request_url(ctx)

        stage = "parse_payload"
        raw_body = data.getvalue() if data else b""
        raw_text = raw_body.decode("utf-8").strip()
        stage = "read_topic_secret"
        topic = _get_secret_value(vault_id, topic_secret_name)
        stage = "read_token_secret"
        token = _get_secret_value(vault_id, token_secret_name)
        stage = "read_cloudflare_access_secrets"
        cf_access_client_id = _get_optional_secret_value(vault_id, "NTFY_CLOUDFLARE_ACCESS_CLIENT_ID_SECRET_NAME")
        cf_access_client_secret = _get_optional_secret_value(
            vault_id,
            "NTFY_CLOUDFLARE_ACCESS_CLIENT_SECRET_SECRET_NAME",
        )
        if bool(cf_access_client_id) != bool(cf_access_client_secret):
            raise RuntimeError("Cloudflare Access client id and secret must be configured together")
        # Only API Gateway sets Fn-Http-Request-Url, so such a request came
        # from the public internet. Every gateway route must authenticate;
        # routes other than Alertmanager fail closed on the HCP signature.
        via_alertmanager_route = bool(request_url) and urlparse(request_url).path.endswith(ALERTMANAGER_ROUTE_SUFFIX)
        if request_url and not via_alertmanager_route:
            stage = "verify_hcp_terraform_signature"
            hcp_secret_name = _require_env("HCP_TERRAFORM_NOTIFICATION_SECRET_NAME")
            hcp_token = _get_secret_value(vault_id, hcp_secret_name)
            signature = headers.get("x-tfe-notification-signature", "").strip()
            if not signature:
                raise RelayAuthError("missing HCP Terraform notification signature header")
            _verify_hcp_signature(raw_body, signature, hcp_token)
            stage = "format_hcp_terraform_message"
            title, header_title, message, tag, priority, click = _format_hcp_message(raw_text)
        elif via_alertmanager_route:
            stage = "verify_alertmanager_bearer_token"
            alertmanager_secret_name = _require_env("ALERTMANAGER_WEBHOOK_TOKEN_SECRET_NAME")
            alertmanager_token = _get_secret_value(vault_id, alertmanager_secret_name)
            _verify_bearer_token(headers, alertmanager_token)
            stage = "format_alertmanager_message"
            title, header_title, message, tag, priority, click = _format_alertmanager_message(raw_text)
        elif _is_osmh_event(raw_text):
            stage = "format_osmh_message"
            title, header_title, message, tag, priority, click = _format_osmh_message(raw_text)
        elif _is_cloud_guard_event(raw_text):
            stage = "format_cloud_guard_message"
            title, header_title, message, tag, priority, click = _format_cloud_guard_message(raw_text)
        else:
            stage = "format_message"
            title, header_title, message, tag, priority, click = _format_message(raw_text)
        # The formatter names the notification source in the logs, so per-source
        # counts do not depend on the title wording.
        formatter = stage
        _log_json(logging.DEBUG, "prepared ntfy relay payload", stage=stage, formatter=formatter, title=title, tag=tag, priority=priority, click=click)

        # Only OCI Notifications redelivers; gateway callers get no sequence ID.
        sequence_id = "" if request_url else _sequence_id(raw_text)
        publish_url = f"https://{ntfy_host}/{topic}"
        publish_headers = _build_publish_headers(
            token=token,
            header_title=header_title,
            tag=tag,
            priority=priority,
            click=click,
            cf_access_client_id=cf_access_client_id,
            cf_access_client_secret=cf_access_client_secret,
            sequence_id=sequence_id,
        )
        if sequence_id:
            stage = "check_duplicate"
            try:
                duplicate = _already_published(publish_url, publish_headers, sequence_id)
            except Exception as exc:  # noqa: BLE001
                # A failed check must not drop an alert: publish and accept a possible duplicate.
                # Only the type and status are logged; exception text can carry the topic URL.
                duplicate = False
                _log_json(
                    logging.WARNING,
                    "duplicate check failed; publishing anyway",
                    error_type=type(exc).__name__,
                    http_status=getattr(getattr(exc, "response", None), "status_code", None),
                    sequence_id=sequence_id,
                )
            if duplicate:
                _log_json(logging.INFO, "skipped redelivered notification", formatter=formatter, sequence_id=sequence_id, title=title)
                return response.Response(
                    ctx,
                    response_data=json.dumps({"ok": True, "duplicate": True, "title": title}, ensure_ascii=False),
                    headers={"Content-Type": "application/json"},
                    status_code=200,
                )

        stage = "publish_ntfy"
        publish_response = requests.post(
            publish_url,
            headers=publish_headers,
            data=message.encode("utf-8"),
            timeout=15,
        )
        publish_response.raise_for_status()
        _log_json(
            logging.DEBUG,
            "published ntfy relay message",
            stage=stage,
            formatter=formatter,
            title=title,
            sequence_id=sequence_id,
            status_code=publish_response.status_code,
        )

        body = {
            "ok": True,
            "title": title,
        }
        return response.Response(
            ctx,
            response_data=json.dumps(body, ensure_ascii=False),
            headers={"Content-Type": "application/json"},
            status_code=200,
        )
    except Exception as exc:  # noqa: BLE001
        status_code = 401 if isinstance(exc, RelayAuthError) else 500
        secret_values = [
            locals().get(name, "")
            for name in (
                "topic",
                "token",
                "cf_access_client_id",
                "cf_access_client_secret",
                "hcp_token",
                "alertmanager_token",
            )
        ]
        # No traceback: exception text (for example a requests error URL) can
        # carry the topic, so only the redacted message is logged.
        LOGGER.error(
            "ntfy-relay handler error %s",
            json.dumps(
                {
                    "architecture": RUNTIME_ARCHITECTURE,
                    "error_type": type(exc).__name__,
                    "stage": stage,
                    "ntfy_host": locals().get("ntfy_host", ""),
                    "topic_secret_name": locals().get("topic_secret_name", ""),
                    "token_secret_name": locals().get("token_secret_name", ""),
                    "topic_resolved": bool(locals().get("topic", "")),
                    "raw_text_present": bool(locals().get("raw_text", "")),
                    "exception_message": _redact(str(exc), secret_values),
                    "http_status": getattr(getattr(exc, "response", None), "status_code", None),
                },
                ensure_ascii=False,
                sort_keys=True,
            ),
        )
        body = {
            "ok": False,
            "error": "unauthorized" if status_code == 401 else "internal server error",
            "stage": stage,
            "error_type": type(exc).__name__,
        }
        return response.Response(
            ctx,
            response_data=json.dumps(body, ensure_ascii=False),
            headers={"Content-Type": "application/json"},
            status_code=status_code,
        )


# One line per container start. Together with the platform's "Received function invocation
# request" timestamp it splits a cold start into platform provisioning (before the process
# started), Python start-up and imports, and the handler itself.
_log_json(
    logging.INFO,
    "relay module loaded",
    import_seconds=round(time.monotonic() - _IMPORT_STARTED, 3),
    process_age_seconds=_process_age_seconds(),
)
