import base64
import hashlib
import hmac
import io
import json
import sys
import types
import unittest
from pathlib import Path
from unittest.mock import patch


MODULE_DIR = Path(__file__).resolve().parent
sys.path.insert(0, str(MODULE_DIR))

import func  # noqa: E402
from fdk.context import InvokeContext  # noqa: E402


class FormatMessageTests(unittest.TestCase):
    # Payload shape from Oracle's Cloud Guard "Detected - Problem Example".
    CLOUD_GUARD_EVENT = {
        "eventType": "com.oraclecloud.cloudguard.problemdetected",
        "cloudEventsVersion": "0.1",
        "eventTypeVersion": "2.0",
        "source": "CloudGuardResponderEngine",
        "eventTime": "2026-10-29T04:00:00Z",
        "contentType": "application/json",
        "data": {
            "compartmentId": "ocid1.compartment.oc1..example",
            "compartmentName": "example",
            "resourceName": "Bucket is public",
            "resourceId": "ocid1.cloudguardproblem.oc1.ap-osaka-1.example",
            "additionalDetails": {
                "tenantId": "ocid1.tenancy.oc1..example",
                "problemDescription": "Object Storage supports anonymous access.",
                "riskLevel": "CRITICAL",
                "problemRecommendation": "Ensure the bucket is not public.",
                "status": "OPEN",
                "problemType": "CONFIG_CHANGE",
                "resourceName": "example-bucket",
                "resourceId": "ocid1.bucket.oc1.ap-osaka-1.example",
                "resourceType": "Bucket",
                "targetId": "ocid1.cloudguardtarget.oc1..example",
                "labels": "CIS_OCI_V1.1_OBJECTSTORAGE",
                "firstDetected": "2026-10-29T03:58:00.000Z",
                "lastDetected": "2026-10-29T03:58:00.000Z",
                "region": "ap-osaka-1",
            },
        },
        "eventID": "example",
    }

    def test_identifies_cloud_guard_event_by_event_type(self):
        self.assertTrue(func._is_cloud_guard_event(self.CLOUD_GUARD_EVENT))
        self.assertFalse(func._is_cloud_guard_event({"eventType": "com.oraclecloud.osmh.createevent.exploitattempt"}))
        self.assertFalse(func._is_osmh_event(self.CLOUD_GUARD_EVENT))

    def test_formats_cloud_guard_problem_detected(self):
        title, message, tag, priority, click = func._format_cloud_guard_message(self.CLOUD_GUARD_EVENT)

        self.assertEqual(title, "CRITICAL · Bucket is public")
        lines = message.splitlines()
        self.assertTrue(lines[1].startswith("source: OCI Cloud Guard · risk: CRITICAL · event: detected"))
        self.assertIn("resource: example-bucket", message)
        self.assertIn("resource_type: Bucket", message)
        self.assertIn("region: ap-osaka-1", message)
        self.assertIn("problem_id: ocid1.cloudguardproblem.oc1.ap-osaka-1.example", message)
        self.assertIn("recommendation: Ensure the bucket is not public.", message)
        self.assertNotIn('"eventType"', message)
        self.assertEqual(tag, "rotating_light")
        self.assertEqual(priority, "5")
        self.assertEqual(click, "")

    def test_formats_cloud_guard_high_and_resolved_events(self):
        high = json.loads(json.dumps(self.CLOUD_GUARD_EVENT))
        high["data"]["additionalDetails"]["riskLevel"] = "HIGH"
        _, _, tag, priority, _ = func._format_cloud_guard_message(high)
        self.assertEqual((tag, priority), ("warning", "4"))

        remediated = json.loads(json.dumps(self.CLOUD_GUARD_EVENT))
        remediated["eventType"] = "com.oraclecloud.cloudguard.problemremediated"
        title, _, tag, priority, _ = func._format_cloud_guard_message(remediated)
        self.assertEqual(title, "RESOLVED · Bucket is public")
        self.assertEqual((tag, priority), ("white_check_mark", "2"))

        dismissed = {**self.CLOUD_GUARD_EVENT, "eventType": "com.oraclecloud.cloudguard.problemdismissed"}
        self.assertEqual(func._format_cloud_guard_message(dismissed)[0], "DISMISSED · Bucket is public")

    def test_verifies_hcp_signature_against_exact_request_body(self):
        token = "test-token"
        raw_body = b'{"payload_version":1}\n'
        signature = hmac.new(token.encode("utf-8"), raw_body, hashlib.sha512).hexdigest()

        func._verify_hcp_signature(raw_body, signature, token)

        stripped_signature = hmac.new(token.encode("utf-8"), raw_body.strip(), hashlib.sha512).hexdigest()
        with self.assertRaises(RuntimeError):
            func._verify_hcp_signature(raw_body, stripped_signature, token)

    def test_identifies_osmh_event_by_source_and_event_type(self):
        payload = {
            "source": "osmh",
            "eventType": "com.oraclecloud.osmh.refreshsoftwareonmanagedinstance",
        }

        self.assertTrue(func._is_osmh_event(payload))

    def test_credential_headers_add_cloudflare_access_only_when_configured(self):
        self.assertEqual(func._credential_headers("token-123", "", ""), {"Authorization": "Bearer token-123"})
        self.assertEqual(func._credential_headers("token-123", "client-id", "client-secret"), {
            "Authorization": "Bearer token-123",
            "CF-Access-Client-Id": "client-id",
            "CF-Access-Client-Secret": "client-secret",
        })

    @staticmethod
    def _publish_body(**changes):
        fields = {"topic": "t", "title": "紧急 · 磁盘", "message": "m", "tag": "warning", "priority": "4", "click": "", "sequence_id": ""}
        return func._publish_body(**{**fields, **changes})

    def test_publish_body_leaves_out_empty_fields(self):
        self.assertEqual(json.loads(self._publish_body()), {
            "topic": "t", "title": "紧急 · 磁盘", "message": "m", "tags": ["warning"], "priority": 4,
        })
        full = json.loads(self._publish_body(click="https://example.com", sequence_id="oci-1"))
        self.assertEqual((full["click"], full["sequence_id"]), ("https://example.com", "oci-1"))

    def test_long_message_is_cut_to_what_ntfy_accepts(self):
        body = self._publish_body(message="警" * 4000)
        # ntfy accepts a JSON request of up to twice its message size.
        self.assertLess(len(body), 2 * func.MESSAGE_SIZE_LIMIT)
        self.assertEqual(json.loads(body)["message"], "警" * (func.MESSAGE_SIZE_LIMIT // 3))

    def test_formats_hcp_verification_payload_compactly(self):
        payload = {
            "payload_version": 1,
            "notification_configuration_id": "nc-8cizDrtSpBkh5cUo",
            "run_url": None,
            "run_id": None,
            "run_message": None,
            "workspace_name": None,
            "organization_name": None,
            "notifications": [
                {
                    "message": "Verification of example notification",
                    "trigger": "verification",
                    "run_status": None,
                }
            ],
        }
        title, message, tag, priority, click = func._format_hcp_message(payload)

        self.assertEqual(title, "TEST NOTIFICATION · example notification")
        self.assertEqual(message.splitlines()[:2], [
            "Verification of example notification",
            "source: HCP Terraform · trigger: verification",
        ])
        self.assertIn("notification_configuration_id: nc-8cizDrtSpBkh5cUo", message)
        self.assertNotIn('"payload_version"', message)
        self.assertEqual(tag, "information_source")
        self.assertEqual(priority, "2")
        self.assertEqual(click, "")

    def test_formats_hcp_run_payload_with_run_context(self):
        payload = {
            "workspace_name": "example-workspace",
            "organization_name": "example-org",
            "trigger": "run:completed",
            "run_status": "planned_and_finished",
            "run_id": "run-example",
            "run_url": "https://app.terraform.io/app/example-org/example-workspace/runs/run-example",
            "run_message": "Manual verification run for ntfy notification wiring",
            "vcs_branch_name": "main",
            "vcs_commit_sha": "067da5131047408ebf88a329b8eba5a5b373cf8b",
        }
        title, message, tag, priority, click = func._format_hcp_message(payload)

        # No notifications[].message in this payload, so the run status is the reason.
        self.assertEqual(title, "COMPLETED · planned_and_finished · example-workspace")
        self.assertEqual(message.splitlines()[:2], [
            "Manual verification run for ntfy notification wiring",
            (
                "source: HCP Terraform · status: planned_and_finished · trigger: run:completed"
                " · branch: main · commit: 067da5131047"
            ),
        ])
        self.assertIn("run_url: https://app.terraform.io/app/example-org/example-workspace/runs/run-example", message)
        self.assertEqual(tag, "white_check_mark")
        self.assertEqual(priority, "2")
        self.assertEqual(
            click,
            "https://app.terraform.io/app/example-org/example-workspace/runs/run-example",
        )

    def test_formats_oci_notification_without_regression(self):
        payload = {
            "title": "example | server | Backup Freshness",
            "body": json.dumps(
                {
                    "severity": "CRITICAL",
                    "status": "FIRING",
                    "timestamp": "2026-05-19T19:00:00+09:00",
                    "body": "backup freshness alert",
                }
            ),
        }
        title, message, tag, priority, click = func._format_message(payload)

        self.assertEqual(title, "CRITICAL · example | server | Backup Freshness")
        lines = message.splitlines()
        self.assertEqual(lines[0], "backup freshness alert")
        self.assertTrue(lines[1].startswith("source: OCI Alarm · state: FIRING · time: "))
        self.assertEqual(tag, "rotating_light")
        self.assertEqual(priority, "5")
        self.assertEqual(click, "")

    def test_formats_osmh_refresh_event_with_managed_instance_summary(self):
        payload = {
            "source": "osmh",
            "eventType": "com.oraclecloud.osmh.refreshsoftwareonmanagedinstance",
            "eventTime": "2026-06-19T06:36:51Z",
            "data": {
                "resourceId": "ocid1.instance.oc1.ap-osaka-1.example",
                "resourceName": "example-worker-01",
            },
        }

        with patch.object(
            func,
            "_get_osmh_managed_instance_summary",
            return_value={
                "display_name": "example-worker-01",
                "updates_available": 12,
                "security_updates_available": 1,
                "bug_updates_available": 11,
                "enhancement_updates_available": 0,
                "other_updates_available": 0,
                "reboot_required": False,
                "os_name": "Oracle Linux Server",
                "os_version": "9",
                "security_errata": ["ELSA-2026-50319"],
                "package_examples": ["kernel-uek", "kernel-uek-core", "ksplice-tools"],
            },
        ):
            title, message, tag, priority, click = func._format_osmh_message(payload, {})

        self.assertEqual(title, "INFO · example-worker-01: Refresh software inventory")
        lines = message.splitlines()
        self.assertEqual(lines[0], "updates: 12 total, 1 security, 11 bugfix")
        self.assertTrue(lines[1].startswith(
            "source: OCI OS Management Hub · object: example-worker-01 · event: Refresh software inventory · time: "))
        self.assertTrue(lines[1].endswith(" · os: Oracle Linux Server 9 · reboot_required: no"))
        self.assertIn("security_errata: ELSA-2026-50319", message)
        self.assertIn("package_examples: kernel-uek, kernel-uek-core, ksplice-tools", message)
        self.assertIn("next_hop: review this managed instance in OCI OS Management Hub before scheduling maintenance.", message)
        self.assertNotIn('"eventType"', message)
        self.assertEqual(tag, "information_source")
        # Informational: ntfy priority 2, no sound or vibration (#15).
        self.assertEqual(priority, "2")
        self.assertEqual(click, "")

    def test_formats_osmh_refresh_event_without_updates_as_check_mark(self):
        payload = {
            "source": "osmh",
            "eventType": "com.oraclecloud.osmh.refreshsoftwareonmanagedinstance",
            "eventTime": "2026-06-19T08:36:51Z",
            "data": {
                "resourceId": "ocid1.instance.oc1.ap-osaka-1.example",
                "resourceName": "example-server-osa1-01",
            },
        }

        with patch.object(
            func,
            "_get_osmh_managed_instance_summary",
            return_value={
                "display_name": "example-server-osa1-01",
                "updates_available": 0,
                "security_updates_available": 0,
                "bug_updates_available": 0,
                "enhancement_updates_available": 0,
                "other_updates_available": 0,
                "reboot_required": False,
                "os_name": "Oracle Linux Server",
                "os_version": "9",
            },
        ):
            title, message, tag, priority, click = func._format_osmh_message(payload, {})

        self.assertEqual(title, "COMPLETED · example-server-osa1-01: Refresh software inventory")
        self.assertIn("updates: 0 total, 0 security", message)
        self.assertEqual(tag, "white_check_mark")
        self.assertEqual(priority, "2")
        self.assertEqual(click, "")

    def test_formats_osmh_exploit_attempt_without_raw_json_fallback(self):
        payload = {
            "source": "osmh",
            "eventType": "com.oraclecloud.osmh.createevent.exploitattempt",
            "eventTime": "2026-06-19T07:05:00Z",
            "data": {
                "resourceId": "ocid1.instance.oc1.ap-osaka-1.example",
                "resourceName": "example-edge-osa1-01",
            },
        }

        with patch.object(
            func,
            "_get_osmh_managed_instance_summary",
            side_effect=RuntimeError("permission denied"),
        ):
            title, message, tag, priority, click = func._format_osmh_message(payload, {})

        self.assertEqual(title, "CRITICAL · example-edge-osa1-01: Exploit attempt")
        self.assertEqual(message.splitlines()[0], "Exploit attempt")
        self.assertIn("event: Exploit attempt", message)
        self.assertIn("resource_id: ocid1.instance.oc1.ap-osaka-1.example", message)
        self.assertIn("next_hop: review the managed instance and investigate the related security advisory before changing packages.", message)
        self.assertNotIn('"eventType"', message)
        self.assertEqual(tag, "rotating_light")
        self.assertEqual(priority, "5")
        self.assertEqual(click, "")

    CLIENT_OPTIONS = {"config": {}, "signer": "rp-signer", "timeout": (1, 1), "retry_strategy": None}

    def test_get_osmh_managed_instance_summary_uses_list_classification_type(self):
        calls = {}

        class FakeClient:
            def __init__(self, config, signer, timeout, retry_strategy):
                calls["config"] = config
                calls["signer"] = signer
                calls["timeout"] = timeout

            def get_managed_instance(self, managed_instance_id):
                calls["managed_instance_id"] = managed_instance_id
                return types.SimpleNamespace(
                    data=types.SimpleNamespace(
                        display_name="example-worker-01",
                        updates_available=12,
                        security_updates_available=2,
                        bug_updates_available=10,
                        enhancement_updates_available=0,
                        other_updates_available=0,
                        is_reboot_required=False,
                        os_name="oraclelinux",
                        os_version="9.7",
                    )
                )

            def list_managed_instance_errata(self, **kwargs):
                calls["errata_kwargs"] = kwargs
                return types.SimpleNamespace(
                    data=types.SimpleNamespace(items=[types.SimpleNamespace(name="ELSA-2026-50319")])
                )

            def list_managed_instance_updatable_packages(self, **kwargs):
                calls["package_kwargs"] = kwargs
                return types.SimpleNamespace(
                    data=types.SimpleNamespace(
                        items=[
                            types.SimpleNamespace(name="kernel-uek"),
                            types.SimpleNamespace(name="kernel-uek-core"),
                        ]
                    )
                )

        with patch.object(
            func.oci,
            "os_management_hub",
            types.SimpleNamespace(ManagedInstanceClient=FakeClient),
            create=True,
        ):
            summary = func._get_osmh_managed_instance_summary("ocid1.instance.oc1.ap-osaka-1.example", self.CLIENT_OPTIONS)

        self.assertEqual(summary["display_name"], "example-worker-01")
        self.assertEqual(summary["updates_available"], 12)
        self.assertEqual(summary["security_errata"], ["ELSA-2026-50319"])
        self.assertEqual(summary["package_examples"], ["kernel-uek", "kernel-uek-core"])
        self.assertEqual(calls["managed_instance_id"], "ocid1.instance.oc1.ap-osaka-1.example")
        self.assertEqual(calls["errata_kwargs"]["classification_type"], ["SECURITY"])
        self.assertEqual(calls["package_kwargs"]["classification_type"], ["SECURITY"])
        self.assertEqual(calls["signer"], "rp-signer")

    def test_get_osmh_managed_instance_summary_reads_sdk_models_with_unset_fields(self):
        models = func.oci.os_management_hub.models

        class FakeClient:
            def __init__(self, **kwargs):
                pass

            def get_managed_instance(self, managed_instance_id):
                return types.SimpleNamespace(data=models.ManagedInstance(display_name="example-worker-01", updates_available=3))

            def list_managed_instance_updatable_packages(self, **kwargs):
                packages = [models.UpdatablePackageSummary(name="openssl"), models.UpdatablePackageSummary()]
                return types.SimpleNamespace(data=models.UpdatablePackageCollection(items=packages))

        with patch.object(func.oci.os_management_hub, "ManagedInstanceClient", FakeClient):
            summary = func._get_osmh_managed_instance_summary("ocid1.instance.oc1.ap-osaka-1.example", self.CLIENT_OPTIONS)

        self.assertEqual(summary, {
            "display_name": "example-worker-01",
            "updates_available": 3,
            "security_updates_available": 0,
            "bug_updates_available": 0,
            "enhancement_updates_available": 0,
            "other_updates_available": 0,
            "reboot_required": False,
            "os_name": "",
            "os_version": "",
            "package_examples": ["openssl"],
        })

    def test_get_osmh_managed_instance_summary_keeps_base_fields_when_optional_enrich_fails(self):
        class FakeClient:
            def __init__(self, **kwargs):
                pass

            def get_managed_instance(self, managed_instance_id):
                return types.SimpleNamespace(
                    data=types.SimpleNamespace(
                        display_name="example-worker-01",
                        updates_available=12,
                        security_updates_available=2,
                        bug_updates_available=10,
                        enhancement_updates_available=0,
                        other_updates_available=0,
                        is_reboot_required=False,
                        os_name="oraclelinux",
                        os_version="9.7",
                    )
                )

            def list_managed_instance_errata(self, **kwargs):
                raise RuntimeError("errata unavailable")

            def list_managed_instance_updatable_packages(self, **kwargs):
                raise RuntimeError("packages unavailable")

        with patch.object(
            func.oci,
            "os_management_hub",
            types.SimpleNamespace(ManagedInstanceClient=FakeClient),
            create=True,
        ), patch.object(func, "_log_json") as log_json:
            summary = func._get_osmh_managed_instance_summary("ocid1.instance.oc1.ap-osaka-1.example", self.CLIENT_OPTIONS)

        self.assertEqual(summary["display_name"], "example-worker-01")
        self.assertEqual(summary["updates_available"], 12)
        self.assertEqual(summary["security_updates_available"], 2)
        self.assertNotIn("security_errata", summary)
        self.assertNotIn("package_examples", summary)
        self.assertEqual(log_json.call_count, 2)

    def test_formats_alertmanager_payload_compactly(self):
        payload = {
            "receiver": "ntfy",
            "status": "firing",
            "commonLabels": {
                "alertname": "KubePodCrashLooping",
                "namespace": "monitoring",
                "pod": "loki-0",
                "severity": "warning",
            },
            "commonAnnotations": {
                "summary": "Pod is crash looping.",
                "description": "Pod monitoring/loki-0 is in waiting state (reason: CrashLoopBackOff)",
                "runbook_url": "https://runbooks.prometheus-operator.dev/runbooks/kubernetes/kubepodcrashlooping",
            },
            "alerts": [
                {
                    "status": "firing",
                    "labels": {
                        "alertname": "KubePodCrashLooping",
                        "namespace": "monitoring",
                        "pod": "loki-0",
                        "severity": "warning",
                    },
                    "annotations": {
                        "summary": "Pod is crash looping.",
                        "description": "Pod monitoring/loki-0 is in waiting state (reason: CrashLoopBackOff)",
                        "runbook_url": "https://runbooks.prometheus-operator.dev/runbooks/kubernetes/kubepodcrashlooping",
                    },
                    "generatorURL": "http://kps-prometheus.monitoring:9090/graph?g0.expr=test",
                }
            ],
        }

        title, message, tag, priority, click = func._format_alertmanager_message(payload)

        self.assertEqual(title, "Alertmanager | FIRING | KubePodCrashLooping | monitoring/loki-0")
        self.assertIn("source: Alertmanager", message)
        self.assertIn("status: FIRING", message)
        self.assertIn("object: monitoring/loki-0", message)
        self.assertIn("runbook: https://runbooks.prometheus-operator.dev/runbooks/kubernetes/kubepodcrashlooping", message)
        self.assertEqual(tag, "warning")
        self.assertEqual(priority, "4")
        self.assertEqual(click, "https://runbooks.prometheus-operator.dev/runbooks/kubernetes/kubepodcrashlooping")

    def test_alertmanager_click_falls_back_to_generator_url_without_runbook(self):
        payload = {
            "status": "firing",
            "commonLabels": {"alertname": "Watchdog", "severity": "none"},
            "alerts": [
                {
                    "status": "firing",
                    "labels": {"alertname": "Watchdog", "severity": "none"},
                    "annotations": {"summary": "An alert that should always be firing."},
                    "generatorURL": "http://kps-prometheus.monitoring:9090/graph?g0.expr=vector%281%29",
                }
            ],
        }

        _, message, _, _, click = func._format_alertmanager_message(payload)

        self.assertEqual(click, "http://kps-prometheus.monitoring:9090/graph?g0.expr=vector%281%29")
        self.assertIn("graph: http://kps-prometheus.monitoring:9090/graph?g0.expr=vector%281%29", message)

    # Raw alarm message with the field names of Oracle's alarm message examples
    # (https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-examples.htm).
    @staticmethod
    def _raw_alarm(message_type, status):
        return {
            "dedupeKey": "example",
            "title": "example | ntfy-relay | Relay Errors",
            "body": "ntfy relay function returned errors.",
            "type": message_type,
            "severity": "CRITICAL",
            "timestampEpochMillis": 1793354400000,
            "timestamp": "2026-10-30T10:00:00Z",
            "version": "1.5",
            "alarmMetaData": [
                {
                    "id": "ocid1.alarm.oc1..example",
                    "status": status,
                    "severity": "CRITICAL",
                    "namespace": "oci_faas",
                    "query": "FunctionResponseCount[5m].sum() > 0",
                    "totalMetricsFiring": 1,
                    "dimensions": [],
                    "metricValues": [],
                    "alarmUrl": "https://cloud.oracle.com/monitoring/alarms/example",
                    "alarmSummary": "Alarm is in a FIRING state",
                    "notificationType": "Grouped messages across metric streams",
                }
            ],
        }

    def test_formats_raw_alarm_firing_with_body_and_alarm_url(self):
        title, message, tag, priority, click = func._format_message(self._raw_alarm("OK_TO_FIRING", "FIRING"))

        self.assertEqual(title, "CRITICAL · example | ntfy-relay | Relay Errors")
        self.assertEqual(message.splitlines()[0], "ntfy relay function returned errors.")
        self.assertEqual(message.splitlines()[-1], "alarm_url: https://cloud.oracle.com/monitoring/alarms/example")
        self.assertNotIn("alarmMetaData", message)
        self.assertEqual(tag, "rotating_light")
        self.assertEqual(priority, "5")
        self.assertEqual(click, "https://cloud.oracle.com/monitoring/alarms/example")

    def test_alarm_without_body_puts_metadata_before_raw_payload(self):
        payload = {"title": "example | server | Disk", "body": json.dumps({"severity": "WARNING", "status": "FIRING"})}
        _, message, _, _, _ = func._format_message(payload)

        self.assertTrue(message.splitlines()[0].startswith("source: OCI Alarm · "))

    def test_formats_raw_alarm_recovery_as_resolved(self):
        title, _, tag, priority, _ = func._format_message(self._raw_alarm("FIRING_TO_OK", "OK"))

        self.assertEqual(title, "RESOLVED · example | ntfy-relay | Relay Errors")
        self.assertEqual(tag, "white_check_mark")
        self.assertEqual(priority, "2")

    def test_formats_raw_alarm_reset_below_a_firing_alarm(self):
        title, _, tag, priority, _ = func._format_message(self._raw_alarm("RESET", "OK"))

        self.assertEqual(title, "RESET · example | ntfy-relay | Relay Errors")
        self.assertEqual(tag, "information_source")
        self.assertEqual(priority, "3")

    def test_reset_message_drops_unresolved_dynamic_variables(self):
        payload = self._raw_alarm("RESET", "OK")
        payload["body"] = "Trigger: HostDriftCount > 0 for a node | {{metricValues}} | 2026-12-02T03:55:00Z."
        payload["alarmMetaData"][0]["alarmSummary"] = "Host drift at 2026-12-02T03:55:00Z | {{metricValues}}"

        _, message, _, _, _ = func._format_message(payload)

        self.assertNotIn("{{", message)
        self.assertEqual(message.splitlines()[1], "Trigger: HostDriftCount > 0 for a node | 2026-12-02T03:55:00Z.")

    def test_body_of_only_unresolved_variables_falls_back_to_alarm_summary(self):
        payload = self._raw_alarm("RESET", "OK")
        payload["body"] = "{{metricValues}}"
        payload["alarmMetaData"][0]["alarmSummary"] = "Host drift at 2026-12-02T03:55:00Z | {{metricValues}}"

        _, message, _, _, _ = func._format_message(payload)

        self.assertEqual(message.splitlines()[1], "Host drift at 2026-12-02T03:55:00Z")
        self.assertNotIn("alarmMetaData", message)

    def test_drop_unresolved_variables_keeps_other_text(self):
        drop = func._drop_unresolved_variables
        self.assertEqual(drop("Host drift at 10:00 | {{metricValues}}"), "Host drift at 10:00")
        self.assertEqual(drop("value {{metricValues}} now"), "value now")
        self.assertEqual(drop("a | {{x}} | {{y}}."), "a")
        self.assertEqual(drop("first | line\nsecond {{x}}"), "first | line\nsecond")
        self.assertEqual(drop("no variables | here"), "no variables | here")
        self.assertEqual(drop("query: a || b | {{metricValues}}"), "query: a || b")

    def test_drop_unresolved_variables_removes_leftover_full_width_punctuation(self):
        drop = func._drop_unresolved_variables
        self.assertEqual(drop("触发条件：X > 0 | {{{metricValues}}} | {{timestamp}}。"), "触发条件：X > 0")
        self.assertEqual(drop("{{metricValues}}。"), "")

    def test_drop_unresolved_variables_removes_triple_brace_form(self):
        # {{{variable}}} turns off HTML escaping in OCI alarm messages; none of its braces may remain.
        drop = func._drop_unresolved_variables
        self.assertEqual(drop("Host drift at 10:00 | {{{metricValues}}}"), "Host drift at 10:00")
        self.assertEqual(drop("value {{{metricValues}}} now"), "value now")
        self.assertEqual(drop("a | {{{metricValues}}} | {{timestamp}}."), "a")

    def test_reset_message_drops_unresolved_triple_brace_variables(self):
        payload = self._raw_alarm("RESET", "OK")
        payload["body"] = "Trigger: HostDriftCount > 0 for a node | {{{metricValues}}} | 2026-12-02T03:55:00Z."

        _, message, _, _, _ = func._format_message(payload)

        self.assertNotIn("{", message)
        self.assertNotIn("}", message)
        self.assertEqual(message.splitlines()[1], "Trigger: HostDriftCount > 0 for a node | 2026-12-02T03:55:00Z.")

    def test_sequence_id_follows_oracle_dedupe_identity(self):
        firing = self._raw_alarm("OK_TO_FIRING", "FIRING")
        later = self._raw_alarm("OK_TO_FIRING", "FIRING")
        later["timestampEpochMillis"] = 1793354460000
        recovered = self._raw_alarm("FIRING_TO_OK", "OK")

        sequence_id = func._sequence_id(firing)
        self.assertRegex(sequence_id, r"^[-_A-Za-z0-9]{1,64}$")
        self.assertEqual(sequence_id, func._sequence_id(firing))
        self.assertNotEqual(sequence_id, func._sequence_id(later))
        self.assertNotEqual(sequence_id, func._sequence_id(recovered))

    def test_sequence_id_accepts_both_documented_spellings_of_the_dedupe_key(self):
        example = self._raw_alarm("OK_TO_FIRING", "FIRING")
        reference = dict(example)
        reference["dedupekey"] = reference.pop("dedupeKey")

        self.assertRegex(func._sequence_id(example), r"^oci-[0-9a-f]{40}$")
        self.assertEqual(func._sequence_id(example), func._sequence_id(reference))

    def test_sequence_id_uses_event_id_and_skips_payloads_without_identity(self):
        event = func._sequence_id({"eventType": "com.oraclecloud.cloudguard.problemdetected", "eventID": "e-1"})
        self.assertRegex(event, r"^oci-[0-9a-f]{40}$")
        self.assertNotEqual(event, func._sequence_id({"eventID": "e-2"}))
        self.assertEqual(func._sequence_id({"title": "x", "body": "y"}), "")
        self.assertEqual(func._sequence_id({"dedupeKey": "k", "timestampEpochMillis": True}), "")


    def test_formats_hcp_official_payload_status_from_notifications(self):
        # Shape from HashiCorp's run notification payload reference.
        payload = {
            "payload_version": 1,
            "notification_configuration_id": "nc-example",
            "run_url": "https://app.terraform.io/app/example-org/example-workspace/runs/run-example",
            "run_id": "run-example",
            "run_message": "Queued manually",
            "workspace_name": "example-workspace",
            "organization_name": "example-org",
            "notifications": [
                {
                    "message": "Run Applied",
                    "trigger": "run:completed",
                    "run_status": "applied",
                    "run_updated_at": "2026-10-31T00:00:00.000Z",
                    "run_updated_by": "example-user",
                }
            ],
        }
        title, message, tag, priority, _ = func._format_hcp_message(payload)

        # The reason comes first, in HCP's own wording (notifications[].message).
        self.assertEqual(title, "COMPLETED · Run Applied · example-workspace")
        self.assertIn("status: applied", message)
        self.assertEqual(tag, "white_check_mark")
        self.assertEqual(priority, "2")

    def test_hcp_workspace_event_names_the_workspace(self):
        # Shape from HashiCorp's workspace notification payload reference.
        payload = {
            "payload_version": "2",
            "notification_configuration_id": "nc-example",
            "trigger_scope": "assessment",
            "trigger": "assessment:drifted",
            "message": "Drift Detected",
            "details": {"workspace_name": "example-workspace", "organization_name": "example-org"},
        }
        title, message, tag, priority, _ = func._format_hcp_message(payload)

        self.assertEqual(title, "INFO · example-workspace")
        self.assertEqual(message.splitlines(), [
            "Drift Detected",
            "source: HCP Terraform · trigger: assessment:drifted",
            "organization: example-org",
        ])
        self.assertEqual((tag, priority), ("information_source", "2"))

    def test_hcp_needs_attention_trigger_wins_over_planned_status(self):
        payload = {
            "workspace_name": "example-workspace",
            "notifications": [{"trigger": "run:needs_attention", "run_status": "planned", "message": "Run Needs Attention"}],
        }
        title, _, tag, priority, _ = func._format_hcp_message(payload)

        self.assertEqual(title, "NEEDS CONFIRMATION · example-workspace")
        self.assertEqual(tag, "hourglass_flowing_sand")
        self.assertEqual(priority, "2")

    def test_hcp_needs_attention_says_what_is_wanted_first(self):
        payload = {
            "workspace_name": "example-workspace",
            "run_url": "https://app.terraform.io/app/example-org/example-workspace/runs/run-example",
            "run_message": "feat: example change (#1)\n\nLonger description that the phone does not need.",
            "notifications": [{
                "trigger": "run:needs_attention",
                "run_status": "cost_estimated",
                "message": "Cost Estimated - Needs Confirmation",
            }],
        }
        title, message, tag, priority, click = func._format_hcp_message(payload)

        self.assertEqual(title, "NEEDS CONFIRMATION · example-workspace")
        lines = message.splitlines()
        self.assertTrue(lines[0].startswith("The run waits for confirmation"))
        self.assertEqual(lines[1], "feat: example change (#1)")
        self.assertTrue(lines[2].startswith("source: HCP Terraform · status: cost_estimated"))
        self.assertNotIn("Longer description", message)
        self.assertEqual((tag, priority), ("hourglass_flowing_sand", "2"))
        self.assertEqual(click, payload["run_url"])

    def test_hcp_errored_run_stays_critical(self):
        payload = {
            "workspace_name": "example-workspace",
            "notifications": [{"trigger": "run:errored", "run_status": "errored", "message": "Run Errored"}],
        }
        title, _, tag, priority, _ = func._format_hcp_message(payload)

        self.assertEqual(title, "CRITICAL · Run Errored · example-workspace")
        self.assertEqual((tag, priority), ("rotating_light", "5"))

    def test_osmh_failure_event_without_updates_is_not_a_recovery(self):
        event = {
            "eventType": "com.oraclecloud.osmh.createevent.reboot.rebootfailed",
            "source": "osmh",
            "data": {"resourceId": "ocid1.instance.oc1..example", "resourceName": "example-worker-01"},
        }
        summary = {"display_name": "example-worker-01", "updates_available": 0}
        with patch.object(func, "_get_osmh_managed_instance_summary", return_value=summary):
            _, _, tag, priority, _ = func._format_osmh_message(event, {})

        self.assertEqual(tag, "warning")
        self.assertEqual(priority, "4")

    def test_unmapped_osmh_event_keeps_its_type(self):
        self.assertEqual(func._osmh_event_label("com.oraclecloud.osmh.createevent.kernelcrash"), "createevent.kernelcrash")

    def test_alertmanager_group_keeps_first_alert_details(self):
        payload = {
            "receiver": "ntfy",
            "status": "firing",
            "commonLabels": {"alertname": "KubePodCrashLooping", "severity": "warning"},
            "commonAnnotations": {},
            "alerts": [
                {"labels": {"namespace": "monitoring", "pod": "a-0"}, "annotations": {"summary": "a-0 is crash looping"}},
                {"labels": {"namespace": "monitoring", "pod": "b-0"}, "annotations": {"summary": "b-0 is crash looping"}},
            ],
        }
        _, message, _, _, _ = func._format_alertmanager_message(payload)

        self.assertIn("a-0 is crash looping", message)
        self.assertIn("alerts: 2", message)

    def test_debug_log_level_does_not_enable_library_debug_logs(self):
        with patch.dict(func.os.environ, {"LOG_LEVEL": "DEBUG"}):
            logger = func._configure_logging()

        self.assertEqual(logger.level, func.logging.DEBUG)
        self.assertFalse(func.logging.getLogger("urllib3").isEnabledFor(func.logging.DEBUG))

    def test_library_debug_logs_stay_off_when_fdk_sets_root_debug(self):
        root = func.logging.getLogger()
        previous = root.level
        try:
            with patch.dict(func.os.environ, {"LOG_LEVEL": "DEBUG"}):
                func._configure_logging()
            # The Fn FDK does this after the function module is imported.
            root.setLevel(func.logging.DEBUG)
            for name in ("urllib3", "urllib3.connectionpool", "requests", "oci"):
                self.assertFalse(func.logging.getLogger(name).isEnabledFor(func.logging.DEBUG), name)
        finally:
            root.setLevel(previous)

    def test_oci_retries_end_before_the_function_times_out(self):
        clock = [0.0]
        attempts = []

        def failing_call(seconds, error):
            attempts.append(clock[0])
            clock[0] += seconds
            raise error

        unavailable = func.oci.exceptions.ServiceError(503, "ServiceUnavailable", {}, "unavailable")
        no_answer = func.oci.exceptions.RequestException("read timed out")
        for seconds, error, expected in ((0, unavailable, 3), (sum(func.OCI_CLIENT_TIMEOUT), no_answer, 1)):
            clock[0] = 0.0
            attempts.clear()
            with self.subTest(error=error), patch("time.time", lambda: clock[0]), patch(
                "time.sleep", lambda wait: clock.__setitem__(0, clock[0] + wait)
            ), self.assertRaises(type(error)):
                func.OCI_RETRY_STRATEGY.make_retrying_call(failing_call, seconds, error)
            self.assertEqual(len(attempts), expected)
            self.assertLess(attempts[-1] + sum(func.OCI_CLIENT_TIMEOUT), 30)


class HandlerTests(unittest.TestCase):
    SECRETS = {
        "topic-secret": "secret-topic",
        "token-secret": "secret-token",
        "hcp-secret": "hcp-hmac-key",
        "am-secret": "am-bearer",
    }
    ENV = {
        "NTFY_HOST": "ntfy.example.com",
        "OCI_VAULT_ID": "ocid1.vault.oc1..example",
        "NTFY_TOPIC_SECRET_NAME": "topic-secret",
        "NTFY_TOKEN_SECRET_NAME": "token-secret",
        "HCP_TERRAFORM_NOTIFICATION_SECRET_NAME": "hcp-secret",
        "ALERTMANAGER_WEBHOOK_TOKEN_SECRET_NAME": "am-secret",
    }

    class Ctx:
        def __init__(self, request_url=None, headers=None):
            self._request_url = request_url
            self._headers = headers or {}

        def RequestURL(self):
            return self._request_url

        def HTTPHeaders(self):
            return self._headers

        def Headers(self):
            return {}

    def _invoke(self, body, *, request_url=None, headers=None, post=None, poll=None):
        published = []
        self.polls = []
        self.poll_headers = []

        def fake_post(url, headers, data, timeout):
            self.assertEqual((url, headers), ("https://ntfy.example.com/", {"Authorization": "Bearer secret-token"}))
            published.append(json.loads(data))
            if post:
                return post(url)
            return types.SimpleNamespace(status_code=200, raise_for_status=lambda: None)

        def fake_get(url, params, headers, timeout):
            self.polls.append((url, params))
            self.poll_headers.append(headers)
            if poll:
                return poll(url)
            return types.SimpleNamespace(status_code=200, raise_for_status=lambda: None, text="")

        def fake_response(ctx, response_data, headers, status_code):
            return {"status_code": status_code, "body": json.loads(response_data)}

        self.oci_clients = oci_clients = []
        secrets = self.SECRETS

        class FakeSecretsClient:
            def __init__(self, **options):
                oci_clients.append(options)

            def get_secret_bundle_by_name(self, secret_name, vault_id, stage):
                content = base64.b64encode(secrets[secret_name].encode("utf-8")).decode("ascii")
                return types.SimpleNamespace(
                    data=types.SimpleNamespace(secret_bundle_content=types.SimpleNamespace(content=content))
                )

        class FakeManagedInstanceClient:
            def __init__(self, **options):
                oci_clients.append(options)

            def get_managed_instance(self, managed_instance_id):
                return types.SimpleNamespace(data=func.oci.os_management_hub.models.ManagedInstance(display_name="example-worker-01"))

        raw = body.encode("utf-8")
        with patch.dict(func.os.environ, self.ENV, clear=False), patch.object(
            func.oci.auth.signers, "get_resource_principals_signer", side_effect=object
        ), patch.object(func.oci.secrets, "SecretsClient", FakeSecretsClient), patch.object(
            func.oci.os_management_hub, "ManagedInstanceClient", FakeManagedInstanceClient
        ), patch.object(func, "requests", types.SimpleNamespace(post=fake_post, get=fake_get)), patch.object(
            func, "response", types.SimpleNamespace(Response=fake_response)
        ):
            result = func.handler(self.Ctx(request_url, headers), io.BytesIO(raw))
        return result, published

    def test_gateway_request_without_signature_is_rejected(self):
        alarm = json.dumps({"title": "spoofed", "body": "click here"})
        result, published = self._invoke(alarm, request_url="/webhooks/hcp-terraform-learning")

        self.assertEqual(result["status_code"], 401)
        self.assertEqual(published, [])

    def test_oci_clients_share_one_signer_and_have_limits(self):
        event = {
            "eventType": "com.oraclecloud.osmh.refreshsoftwareonmanagedinstance",
            "data": {"resourceId": "ocid1.instance.oc1..example"},
        }
        result, published = self._invoke(json.dumps(event))

        self.assertEqual(result["status_code"], 200)
        self.assertEqual(published[0]["title"], "COMPLETED · example-worker-01: Refresh software inventory")
        self.assertEqual(len(self.oci_clients), 2)
        self.assertIs(self.oci_clients[0]["signer"], self.oci_clients[1]["signer"])
        for options in self.oci_clients:
            self.assertEqual(options["timeout"], func.OCI_CLIENT_TIMEOUT)
            self.assertIs(options["retry_strategy"], func.OCI_RETRY_STRATEGY)

    def test_gateway_repeated_credential_header_is_rejected(self):
        body = json.dumps({"status": "firing", "alerts": [{"labels": {"alertname": "X"}}]})
        signature = hmac.new(b"hcp-hmac-key", body.encode("utf-8"), hashlib.sha512).hexdigest()
        for url, name, value in (
            ("/webhooks/hcp-terraform", "x-tfe-notification-signature", signature),
            ("/webhooks/alertmanager", "authorization", "Bearer am-bearer"),
        ):
            for repeated, status in ((value, 200), ([value, value], 401)):
                # Headers as the FDK reads them from an API Gateway invocation.
                fn_headers = {"Fn-Intent": "httprequest", f"Fn-Http-H-{name}": repeated}
                context = InvokeContext("app", "app", "fn", "fn", "call", headers={k.lower(): v for k, v in fn_headers.items()})
                with self.subTest(url=url, status=status):
                    result, published = self._invoke(body, request_url=url, headers=context.HTTPHeaders())
                    self.assertEqual(result["status_code"], status)
                    self.assertEqual(len(published), 1 if status == 200 else 0)

    def test_text_that_is_not_a_json_object(self):
        for body in ("plain text", "[1]"):
            with self.subTest(body=body):
                result, published = self._invoke(body)
                self.assertEqual(result["status_code"], 200)
                self.assertIn(body, published[0]["message"])
                self.assertNotIn("sequence_id", published[0])

                signature = hmac.new(b"hcp-hmac-key", body.encode("utf-8"), hashlib.sha512).hexdigest()
                result, published = self._invoke(
                    body,
                    request_url="/webhooks/hcp-terraform",
                    headers={"x-tfe-notification-signature": signature},
                )
                self.assertEqual(result["status_code"], 500)
                self.assertEqual(published, [])

    def test_gateway_unknown_route_fails_closed(self):
        result, published = self._invoke("{}", request_url="/webhooks/other")

        self.assertEqual(result["status_code"], 401)
        self.assertEqual(published, [])

    def test_gateway_hcp_request_with_valid_signature_is_published(self):
        body = json.dumps({"payload_version": 1, "workspace_name": "ws", "notifications": [{"trigger": "run:completed"}]})
        signature = hmac.new(b"hcp-hmac-key", body.encode("utf-8"), hashlib.sha512).hexdigest()
        result, published = self._invoke(
            body,
            request_url="/webhooks/hcp-terraform-learning",
            headers={"x-tfe-notification-signature": signature},
        )

        self.assertEqual(result["status_code"], 200)
        self.assertEqual([message["topic"] for message in published], ["secret-topic"])

    def test_gateway_alertmanager_requires_bearer_token(self):
        body = json.dumps({"receiver": "ntfy", "status": "firing", "alerts": [{"labels": {"alertname": "X"}}]})
        rejected, published = self._invoke(body, request_url="/webhooks/alertmanager")
        accepted, _ = self._invoke(
            body,
            request_url="/webhooks/alertmanager",
            headers={"authorization": "Bearer am-bearer"},
        )

        self.assertEqual(rejected["status_code"], 401)
        self.assertEqual(published, [])
        self.assertEqual(accepted["status_code"], 200)

    def test_notifications_invocation_without_gateway_is_published(self):
        result, published = self._invoke(json.dumps(FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING")))

        self.assertEqual(result["status_code"], 200)
        self.assertEqual([message["topic"] for message in published], ["secret-topic"])

    def test_alarm_is_published_with_sequence_id_after_cache_check(self):
        alarm = json.dumps(FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING"))
        result, published = self._invoke(alarm)

        self.assertEqual(result["status_code"], 200)
        self.assertEqual([message["topic"] for message in published], ["secret-topic"])
        self.assertEqual(published[0]["sequence_id"], func._sequence_id(json.loads(alarm)))
        self.assertEqual(self.polls, [("https://ntfy.example.com/secret-topic/json", {"poll": "1", "since": "3h"})])
        self.assertEqual(self.poll_headers, [{"Authorization": "Bearer secret-token"}])

    def test_redelivered_alarm_is_not_published_again(self):
        alarm = json.dumps(FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING"))
        cached = "\n".join([
            json.dumps({"event": "message", "id": "a", "sequence_id": "a"}),
            json.dumps({"event": "message", "id": "b", "sequence_id": func._sequence_id(json.loads(alarm))}),
        ])

        with self.assertLogs("ntfy-relay", level="INFO") as logs:
            result, published = self._invoke(
                alarm,
                poll=lambda url: types.SimpleNamespace(status_code=200, raise_for_status=lambda: None, text=cached),
            )

        self.assertEqual(result["status_code"], 200)
        self.assertTrue(result["body"]["duplicate"])
        self.assertEqual(published, [])
        self.assertIn("skipped redelivered notification", "\n".join(logs.output))

    def test_failed_cache_check_still_publishes_without_leaking_topic(self):
        def failing_poll(url):
            raise RuntimeError(f"403 Client Error: Forbidden for url: {url}")

        with self.assertLogs("ntfy-relay", level="WARNING") as logs:
            result, published = self._invoke(
                json.dumps(FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING")),
                poll=failing_poll,
            )

        self.assertEqual(result["status_code"], 200)
        self.assertEqual([message["topic"] for message in published], ["secret-topic"])
        joined = "\n".join(logs.output)
        self.assertIn("duplicate check failed", joined)
        self.assertNotIn("secret-topic", joined)

    def test_gateway_requests_skip_the_cache_check(self):
        body = json.dumps({"payload_version": 1, "workspace_name": "ws", "notifications": [{"trigger": "run:completed"}]})
        signature = hmac.new(b"hcp-hmac-key", body.encode("utf-8"), hashlib.sha512).hexdigest()
        result, published = self._invoke(
            body,
            request_url="/webhooks/hcp-terraform-learning",
            headers={"x-tfe-notification-signature": signature},
        )

        self.assertEqual(result["status_code"], 200)
        self.assertEqual(self.polls, [])
        self.assertNotIn("sequence_id", published[0])

    def test_structured_logs_include_runtime_architecture(self):
        with self.assertLogs("ntfy-relay", level="INFO") as logs:
            func._log_json(func.logging.INFO, "probe", stage="test")
        self.assertIn('"architecture": "%s"' % func.RUNTIME_ARCHITECTURE, logs.output[0])
        self.assertTrue(func.RUNTIME_ARCHITECTURE)

    def test_publish_error_log_redacts_topic(self):
        def failing_post(url):
            raise RuntimeError(f"404 Client Error: Not Found for url: {url}secret-topic")

        with self.assertLogs("ntfy-relay", level="ERROR") as logs:
            result, _ = self._invoke(
                json.dumps(FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING")),
                post=failing_post,
            )

        self.assertEqual(result["status_code"], 500)
        joined = "\n".join(logs.output)
        self.assertNotIn("secret-topic", joined)
        self.assertIn("<redacted>", joined)
        self.assertIn('"architecture": "%s"' % func.RUNTIME_ARCHITECTURE, joined)


class DisplayTimeTests(unittest.TestCase):
    """Times follow the TZ variable (#15)."""

    def setUp(self):
        patcher = patch.object(func, "DISPLAY_ZONE", func.ZoneInfo("Asia/Tokyo"))
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_iso_times_render_in_the_tz_zone(self):
        self.assertEqual(func._display_time("2026-10-30T10:00:00Z"), "2026-10-30 19:00:00 JST")
        self.assertEqual(func._display_time("2026-11-16T07:43:30.633875+00:00"), "2026-11-16 16:43:30 JST")
        # Go (Alertmanager) writes nanoseconds; Python 3.12 truncates them.
        self.assertEqual(func._display_time("2026-11-16T07:00:00.123456789Z"), "2026-11-16 16:00:00 JST")

    def test_unparseable_value_is_kept_and_unset_values_are_empty(self):
        self.assertEqual(func._display_time("yesterday"), "yesterday")
        self.assertEqual(func._display_time(""), "")
        self.assertEqual(func._display_time("0001-01-01T00:00:00Z"), "")

    def test_zone_defaults_to_utc_and_tolerates_an_unknown_name(self):
        with patch.dict(func.os.environ, {}, clear=True):
            self.assertIs(func._display_zone(), func.timezone.utc)
        with patch.dict(func.os.environ, {"TZ": "Asia/Tokyo"}):
            self.assertEqual(str(func._display_zone()), "Asia/Tokyo")
        with patch.dict(func.os.environ, {"TZ": ":Asia/Tokyo"}):
            self.assertEqual(str(func._display_zone()), "Asia/Tokyo")
        with patch.dict(func.os.environ, {"TZ": "Not/AZone"}):
            self.assertIs(func._display_zone(), func.timezone.utc)

    def test_unknown_osmh_event_keeps_default_priority(self):
        payload = {"eventType": "com.oraclecloud.osmh.createevent.somethingnew", "data": {"resourceName": "node-1"}}
        _, _, tag, priority, _ = func._format_osmh_message(payload, {})
        self.assertEqual((tag, priority), ("information_source", "3"))

    def test_oci_alarm_time_is_shown_in_the_tz_zone(self):
        payload = FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING")
        _, message, _, _, _ = func._format_message(payload)
        self.assertIn("time: 2026-10-30 19:00:00 JST", message)

    def test_info_alarm_is_informational_and_silent(self):
        payload = FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING")
        payload["severity"] = "INFO"
        _, _, tag, priority, _ = func._format_message(payload)
        self.assertEqual((tag, priority), ("information_source", "2"))

    def test_alertmanager_shows_start_and_end_times(self):
        alert = {
            "status": "firing",
            "labels": {"alertname": "KubePodCrashLooping", "namespace": "apps", "pod": "ntfy-0", "severity": "warning"},
            "annotations": {"summary": "Pod is crash looping."},
            "startsAt": "2026-11-16T07:00:00Z",
            "endsAt": "0001-01-01T00:00:00Z",
        }
        _, message, _, _, _ = func._format_alertmanager_message({"status": "firing", "alerts": [alert]})
        self.assertIn("started: 2026-11-16 16:00:00 JST", message)
        self.assertNotIn("ended:", message)

        resolved = dict(alert, status="resolved", endsAt="2026-11-16T07:30:00Z")
        _, message, _, _, _ = func._format_alertmanager_message({"status": "resolved", "alerts": [resolved]})
        self.assertIn("started: 2026-11-16 16:00:00 JST", message)
        self.assertIn("ended: 2026-11-16 16:30:00 JST", message)

    def test_alertmanager_group_shows_earliest_start_and_latest_end(self):
        def alert(starts, ends):
            return {"status": "resolved", "labels": {"alertname": "X"}, "annotations": {}, "startsAt": starts, "endsAt": ends}

        group = [alert("2026-11-16T07:00:00Z", "2026-11-16T07:30:00Z"), alert("2026-11-16T05:00:00Z", "2026-11-16T08:00:00Z")]
        _, message, _, _, _ = func._format_alertmanager_message({"status": "resolved", "alerts": group})
        self.assertIn("started: 2026-11-16 14:00:00 JST", message)
        self.assertIn("ended: 2026-11-16 17:00:00 JST", message)



class MessageLanguageTests(unittest.TestCase):
    OSMH_SUMMARY = {
        "display_name": "example-worker-01",
        "updates_available": 12,
        "security_updates_available": 2,
        "bug_updates_available": 4,
        "enhancement_updates_available": 5,
        "other_updates_available": 1,
        "reboot_required": True,
        "os_name": "Oracle Linux",
        "os_version": "9.6",
        "security_errata": ["ELSA-2026-1000"],
        "package_examples": ["openssl"],
    }

    def setUp(self):
        self.enterContext(patch.object(func, "DISPLAY_ZONE", func.timezone.utc))

    @staticmethod
    def _cloud_guard(event, **details):
        return {
            "eventType": f"com.oraclecloud.cloudguard.{event}",
            "data": {
                "resourceName": "Bucket is public",
                "resourceId": "ocid1.cloudguardproblem.oc1..example",
                "compartmentName": "example",
                "additionalDetails": details,
            },
        }

    def _samples(self):
        """Yield payloads that together reach every text the relay adds."""
        alarm = FormatMessageTests._raw_alarm
        yield func._format_message, {**alarm("OK_TO_FIRING", "FIRING"), "region": "ap-osaka-1"}, None
        yield func._format_message, alarm("FIRING_TO_OK", "OK"), None
        yield func._format_message, alarm("RESET", "OK"), None
        yield func._format_message, alarm("REPEAT", "FIRING"), None
        yield func._format_message, {"body": "text"}, None
        # The title says CRITICAL for an ERROR alarm, so the metadata line names the severity.
        yield func._format_message, {**alarm("OK_TO_FIRING", "FIRING"), "severity": "ERROR"}, None

        osmh = "com.oraclecloud.osmh."
        for event_type in (*func.OSMH_EVENT_LABELS, osmh, f"{osmh}createevent.somethingnew"):
            event = {"eventType": event_type, "eventTime": "2026-10-30T10:00:00Z", "data": {"resourceId": "ocid1.example"}}
            for summary in (self.OSMH_SUMMARY, {"display_name": "example-worker-01"}, {}):
                yield func._format_osmh_message, event, summary

        details = {
            "riskLevel": "CRITICAL",
            "problemDescription": "Anyone can read the bucket.",
            "problemRecommendation": "Make the bucket private.",
            "resourceName": "example-bucket",
            "resourceType": "Bucket",
            "region": "ap-osaka-1",
            "status": "OPEN",
            "firstDetected": "2026-10-30T10:00:00Z",
            "lastDetected": "2026-10-30T11:00:00Z",
        }
        for event in ("problemdetected", "problemdismissed", "problemremediated"):
            yield func._format_cloud_guard_message, self._cloud_guard(event, **details), None
        for risk in ("HIGH", "MEDIUM", "LOW", "MINOR"):
            yield func._format_cloud_guard_message, self._cloud_guard("problemdetected", riskLevel=risk), None
        yield func._format_cloud_guard_message, {"eventType": "com.oraclecloud.cloudguard.problemdetected"}, None

        alert = {"startsAt": "2026-10-30T10:00:00Z", "endsAt": "2026-10-30T11:00:00Z", "generatorURL": "https://prometheus.example"}
        labels = {"alertname": "KubePodCrashLooping", "namespace": "monitoring", "severity": "critical"}
        yield func._format_alertmanager_message, {"status": "firing", "alerts": [alert]}, None
        yield func._format_alertmanager_message, {
            "status": "resolved",
            "commonLabels": labels,
            "commonAnnotations": {"summary": "Pod is crash looping.", "runbook_url": "https://runbooks.example"},
            "alerts": [alert, alert],
        }, None

        run = {
            "organization_name": "example",
            "workspace_name": "example-workspace",
            "run_id": "run-example",
            "run_url": "https://app.terraform.io/example",
            "run_message": "Merge pull request",
            "vcs_branch_name": "main",
            "vcs_commit_sha": "0123456789abcdef",
            "vcs_pull_request_url": "https://github.com/example/example/pull/1",
        }
        for trigger, status in (("run:needs_attention", "planned"), ("run:errored", "errored"), ("run:completed", "applied")):
            yield func._format_hcp_message, {**run, "notifications": [{"trigger": trigger, "run_status": status}]}, None
        yield func._format_hcp_message, {}, None
        verification = {"trigger": "verification", "notification_configuration_id": "nc-example"}
        yield func._format_hcp_message, {**run, **verification, "run_message": ""}, None
        yield func._format_hcp_message, {"trigger": "verification"}, None

    def _render(self, language, formatter, payload, summary):
        with patch.object(func, "MESSAGE_LANGUAGE", language), patch.object(
            func, "_get_osmh_managed_instance_summary", return_value=summary
        ):
            return formatter(payload, *([{}] if formatter is func._format_osmh_message else []))

    def test_oci_alarm_in_both_languages(self):
        payload = {**FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING"), "region": "ap-osaka-1"}
        title, message, _, _, _ = self._render("en", func._format_message, payload, None)
        self.assertEqual(title, "CRITICAL · example | ntfy-relay | Relay Errors")
        self.assertEqual(message, (
            "ntfy relay function returned errors.\n"
            "source: OCI Alarm · state: OK_TO_FIRING · region: ap-osaka-1 · time: 2026-10-30 10:00:00 UTC\n"
            "alarm_url: https://cloud.oracle.com/monitoring/alarms/example"
        ))

        title, message, _, _, _ = self._render("zh-Hans", func._format_message, payload, None)
        self.assertEqual(title, "紧急 · example | ntfy-relay | Relay Errors")
        self.assertEqual(message, (
            "ntfy relay function returned errors.\n"
            "来源：OCI Alarm · 状态：触发中 · 区域：ap-osaka-1 · 时间：2026-10-30 10:00:00 UTC\n"
            "查看告警：https://cloud.oracle.com/monitoring/alarms/example"
        ))

    def test_ended_oci_alarm_says_so_before_the_text_of_the_firing_alarm(self):
        alarm = FormatMessageTests._raw_alarm
        for language, message_type, first_line, state in (
            ("en", "FIRING_TO_OK", "The alarm has recovered. Its text from when it fired:", "severity: CRITICAL"),
            ("en", "RESET", "The metric stopped reporting, so the alarm ended without a confirmed recovery."
             " Check that the resource is healthy. Its text from when it fired:", "severity: CRITICAL"),
            ("zh-Hans", "FIRING_TO_OK", "告警已恢复。以下是触发时的内容：", "级别：紧急"),
            ("zh-Hans", "RESET", "指标不再上报，告警自动结束，不代表问题已解决。请确认资源是否正常。以下是触发时的内容：", "级别：紧急"),
        ):
            with self.subTest(language=language, type=message_type):
                message = self._render(language, func._format_message, alarm(message_type, "OK"), None)[1]
                self.assertEqual(message.splitlines()[:2], [first_line, "ntfy relay function returned errors."])
                self.assertIn(f" · {state} · ", message)

        for message_type, state in (("OK_TO_FIRING", "触发中"), ("REPEAT", "触发中（重复提醒）")):
            with self.subTest(type=message_type):
                message = self._render("zh-Hans", func._format_message, alarm(message_type, "FIRING"), None)[1]
                self.assertEqual(message.splitlines()[0], "ntfy relay function returned errors.")
                self.assertIn(f" · 状态：{state} · ", message)

    def test_unresolved_dimension_is_dropped_from_the_alarm_title(self):
        payload = FormatMessageTests._raw_alarm("RESET", "OK")
        payload["title"] = "example | hosts | Drift | {{{dimensions.node}}}"
        title = self._render("en", func._format_message, payload, None)[0]
        self.assertEqual(title, "RESET · example | hosts | Drift")

    def test_osmh_in_both_languages(self):
        payload = {
            "eventType": "com.oraclecloud.osmh.refreshsoftwareonmanagedinstance",
            "eventTime": "2026-10-30T10:00:00Z",
            "data": {"resourceId": "ocid1.example"},
        }
        title, message, _, _, _ = self._render("en", func._format_osmh_message, payload, self.OSMH_SUMMARY)
        self.assertEqual(title, "INFO · example-worker-01: Refresh software inventory")
        self.assertEqual(message, (
            "updates: 12 total, 2 security, 4 bugfix, 5 enhancement, 1 other\n"
            "source: OCI OS Management Hub · object: example-worker-01 · event: Refresh software inventory"
            " · time: 2026-10-30 10:00:00 UTC · os: Oracle Linux 9.6 · reboot_required: yes\n"
            "security_errata: ELSA-2026-1000\n"
            "package_examples: openssl\n"
            "next_hop: review this managed instance in OCI OS Management Hub before scheduling maintenance."
        ))

        title, message, _, _, _ = self._render("zh-Hans", func._format_osmh_message, payload, self.OSMH_SUMMARY)
        self.assertEqual(title, "提示 · example-worker-01：刷新软件清单")
        self.assertEqual(message, (
            "可用更新：共 12 个，安全 2 个，缺陷修复 4 个，功能增强 5 个，其他 1 个\n"
            "来源：OCI OS Management Hub · 对象：example-worker-01 · 事件：刷新软件清单"
            " · 时间：2026-10-30 10:00:00 UTC · 系统：Oracle Linux 9.6 · 需要重启：是\n"
            "安全公告：ELSA-2026-1000\n"
            "软件包示例：openssl\n"
            "下一步：先在 OCI OS Management Hub 查看这台实例，再安排维护。"
        ))

    def test_translations_match_the_texts_in_use(self):
        used = set()
        translate = func._t

        def recording(text):
            used.add(text)
            return translate(text)

        with patch.object(func, "_t", recording):
            func._state_word("tag without a state word")
            for sample in self._samples():
                self._render("en", *sample)
        for language, texts in func.TRANSLATIONS.items():
            with self.subTest(language=language):
                self.assertEqual(sorted(used - set(texts)), [], "missing translations")
                self.assertEqual(sorted(set(texts) - used), [], "translations no sample uses")
                for text, translation in texts.items():
                    self.assertEqual(translation.count("{count}"), text.count("{count}"), text)

    def test_every_label_is_translated(self):
        for sample in self._samples():
            _, message, _, _, _ = self._render("zh-Hans", *sample)
            self.assertNotRegex(message, r"(?m)(?:^| · )[a-z_]+(?:: |：)")

    def test_language_does_not_change_tag_priority_or_click(self):
        for sample in self._samples():
            with self.subTest(formatter=sample[0].__name__, payload=sample[1]):
                self.assertEqual(self._render("zh-Hans", *sample)[2:], self._render("en", *sample)[2:])

    def test_payload_text_is_not_translated(self):
        payload = {**FormatMessageTests._raw_alarm("OK_TO_FIRING", "FIRING"), "title": "status", "body": "status: WARNING\nresolved"}
        title, message, _, _, _ = self._render("zh-Hans", func._format_message, payload, None)
        self.assertEqual(title, "紧急 · status")
        self.assertEqual(message.splitlines()[:2], ["status: WARNING", "resolved"])

    def test_language_setting(self):
        for value, language in (("", "en"), ("en", "en"), ("zh-Hans", "zh-Hans"), (" zh-hans ", "zh-Hans")):
            with self.subTest(value=value), patch.dict(func.os.environ, {"NTFY_LANGUAGE": value, "LANG": "zh_CN.UTF-8"}), patch.object(
                func, "_log_json"
            ) as log_json:
                self.assertEqual(func._message_language(), language)
                log_json.assert_not_called()
        with patch.dict(func.os.environ, {"NTFY_LANGUAGE": "xx"}), patch.object(func, "_log_json") as log_json:
            self.assertEqual(func._message_language(), "en")
            log_json.assert_called_once()


if __name__ == "__main__":
    unittest.main()
