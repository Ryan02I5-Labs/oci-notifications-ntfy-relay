# Messages

## Layout

Every message starts with what is wrong, so that it can be read on a lock screen:

```text
Title:  <STATE> · <what is affected>
Body:   <explanation>
        source: <source> · <key>: <value> · ...
        <details and links>
```

| State | Tag | Priority | Used for |
|---|---|---|---|
| `CRITICAL` | `rotating_light` | 5 | Alarms with severity `CRITICAL`, Cloud Guard risk `CRITICAL`, OSMH exploit attempts. |
| `ERROR` | `rotating_light` | 4 | Alarms with severity `ERROR`, OSMH crashes and failures, [other OCI events](#other-oci-events) that report a failure. |
| `HIGH RISK` | `rotating_light` | 4 | Cloud Guard risk `HIGH`. |
| `WARNING` | `warning` | 3 | Alarms with severity `WARNING` or none, plain text, [other OCI events](#other-oci-events) that need a look, and from HCP Terraform: errored runs, failed policies and health assessments, and automatic destroy runs that could not be created. |
| `RESET` | `information_source` | 3 | An alarm that ended because its metric stopped reporting. Priority 2 if its severity is `INFO`. |
| `INFO` | `information_source` | 2 | Alarms with severity `INFO`, other Cloud Guard problems and events, routine OSMH events, canceled HCP Terraform runs, and other HCP Terraform notifications such as `assessment:drifted`. |
| `INFO` | `information_source` | 3 | Other OCI events, and OSMH event types the relay does not know. |
| `NEEDS CONFIRMATION` | `hourglass_flowing_sand` | 2 | HCP Terraform runs that wait for a confirmation or a policy override. |
| `RESOLVED` | `white_check_mark` | 2 | Recovered alarms, remediated Cloud Guard problems. |
| `DISMISSED` | `white_check_mark` | 2 | Dismissed Cloud Guard problems, which were not fixed. |
| `COMPLETED` | `white_check_mark` | 2 | Finished HCP Terraform runs, OSMH update events with no updates left. |
| `TEST NOTIFICATION` | `information_source` | 2 | HCP Terraform verification requests. |

Priorities follow the [ntfy scale](https://docs.ntfy.sh/publish/#message-priority), where
2 makes no sound or vibration. ntfy shows the tag's emoji in front of the title.

A text longer than ntfy's default limit of 4,096 bytes is shortened. The relay cuts the longest
line, which is usually the notification's own text, and ends it with `…`, so the time, the
source and the link stay. The click link is set only for an `https://` URL of ordinary length;
the body shows every URL.

## OCI alarms

- The click link is the alarm's `alarmUrl`. It is also in the body.
- **Affected resources:** the names come from the alarm's
  [`dimensions`](https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-format.htm),
  `resourceDisplayName` or `resourceName`. The first line shows at most three. A metric without
  these dimensions shows no resource.
- **`metric_streams`:** how many metric streams a grouped message stands for, when there are
  several.
- **Recovery (`FIRING_TO_OK`):** the alarm body is left out, because OCI sends the same
  text that described the problem.
- **`RESET`:** the body is kept, after a line that says the metric stopped reporting and
  the resource needs a check.
- **Variables without a value:** OCI leaves a
  [dynamic variable](https://docs.oracle.com/en-us/iaas/Content/Monitoring/Tasks/update-alarm-dynamic-variables.htm)
  such as `{{metricValues}}` as literal text when it has no value. The relay removes it
  from the title and body, with the ` | ` separators around it.
- **Alarm without a body:** the message shows the alarm summary, or the raw payload when
  there is none.

### Write alarm texts for ntfy

- Prefer triple braces, such as `{{{query}}}`. They turn off HTML escaping, and
  ntfy messages are plain text.
- Keep the title short and put the problem first. Phones cut long titles; Android recommends
  [at most 30 characters](https://developer.android.com/design/ui/mobile/guides/home-screen/notifications),
  and the relay puts the state, such as `CRITICAL · `, in front.
- To name the resource of a metric that has other dimensions, put one of them, such as
  `{{{dimensions.lbName}}}`, in the first line of the alarm body.
- To get one message per resource,
  [split notifications per metric stream](https://docs.oracle.com/en-us/iaas/Content/Monitoring/Tasks/split-messages.htm).
  OCI then sends
  [at most 60 messages per evaluation](https://docs.oracle.com/en-us/iaas/Content/Monitoring/Concepts/monitoringoverview.htm)
  to a topic and drops the rest, so keep them grouped if more resources can fail together. For
  more than 60 messages a minute Oracle recommends Streaming, which the relay does not read.
- Do not put a dimension in the alarm's title (`notification_title` in Terraform). OCI
  counts it as 256 characters, which is over the title's limit.

## Other OCI events

An event from the OCI Events service that is not from OSMH or Cloud Guard shows its type, the
resource, the compartment, the time and the simple values in `additionalDetails`:

```text
INFO · example-instance: computeapi.terminateinstance.begin

source: OCI Event · object: example-instance · event: computeapi.terminateinstance.begin · compartment: example · time: 2026-10-30 10:00:00 UTC
resource_id: <ocid>
```

Some events have a higher level:

- `ERROR`: a failed instance and critical events of Base Database.
- `WARNING`: preemption and scheduled maintenance of an instance, a budget alert, a failed
  transcription job, and critical events of Autonomous Database, which
  [include recoveries](https://docs.oracle.com/en-us/iaas/autonomous-database-serverless/doc/autonomous-database-events.html).

## HCP Terraform

- The title puts the reason before the workspace, because phones cut long titles at the
  end: `WARNING · Run Errored · example-workspace`.
- A run that needs attention reads `NEEDS CONFIRMATION · example-workspace`, and the
  first body line says what to do.
- Only the first line of the run message is shown. For a run started from version control
  that is the commit subject.
- The click link opens the run. Workspace notifications such as drift have no link.

## Failed deliveries

When ntfy cannot be reached, answers with a server error, `408` or `429`, or does not confirm
the message, the relay tries again. The pauses grow from 1–2 seconds to at most a minute, or
longer when ntfy asks for it with `Retry-After`. The relay gives up shortly before the
[function's timeout](deploy.md#timeout). It does not try again when ntfy refuses the message
with another status, such as `401` or `403`, or answers with a redirect.

ntfy can store a message although its answer is lost. After such a failure the relay looks for
the message in the topic before it sends it again. This needs what the
[duplicate check](#duplicate-deliveries) needs: read access and a message cache. Without them
the relay sends the message again, so it can arrive more than once.

When the relay gives up, it logs `ntfy-relay handler error` with the reason (see
[Troubleshooting](deploy.md#troubleshooting)) and the invocation fails. The message is then
probably lost:

- OCI Notifications
  [retries](https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationoverview.htm)
  when the endpoint does not acknowledge a delivery, for example because OCI Functions is
  busy. It
  ["has no information about a function after it's invoked"](https://docs.oracle.com/en-us/iaas/Content/Notification/Tasks/troubleshootingnotifications.htm).
- Oracle does not say what happens after a function fails. In tests in December 2026, a
  function that failed with a 502 was not invoked again within 16 minutes. Longer periods and
  timeouts were not tested.

An [alarm on the function's errors](deploy.md#monitor-the-relay-itself) tells you when this
happens.

For alarms that must not be missed, also add an
[email subscription](https://docs.oracle.com/en-us/iaas/Content/Notification/Tasks/create-subscription-email.htm)
to the same OCI Notifications topic.

## Duplicate deliveries

OCI Notifications delivers each message
[at least once](https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationoverview.htm)
and retries a delivery that was not acknowledged for two hours by default, so one alarm can
invoke the function twice.
Following
[Oracle's guidance](https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationbestpractices.htm),
the relay identifies an alarm by its `dedupeKey`, `timestampEpochMillis` and `type`, and an
event by its `eventID` (or `eventId`). It publishes a hash of that identity as the ntfy
[sequence ID](https://docs.ntfy.sh/publish/#updating-deleting-notifications).

Before publishing, it reads the topic's cached messages from the last 3 hours and skips the
message when the sequence ID is already there. Limits:

- The ntfy server must be [v2.16.0](https://docs.ntfy.sh/releases/#ntfy-server-v2160) or
  later, the first version with sequence IDs. An older server ignores them: messages arrive,
  but duplicates are not skipped.
- The ntfy token needs read access, and the ntfy server must
  [cache messages](https://docs.ntfy.sh/config/#message-cache). If the check fails, for example
  because the token may only write, the relay logs a warning and publishes anyway: a duplicate
  is better than a lost alert. If the server has no cache, the check finds nothing and there is
  no warning.
- Two deliveries at the same moment can both pass the check.
- HCP Terraform notifications and messages without these fields are not checked.

## Message language

`NTFY_LANGUAGE=zh-Hans` shows the words that the relay adds in Simplified Chinese:

```text
CRITICAL · <what is affected>       紧急 · <what is affected>
source: OCI Alarm · state: REPEAT   来源：OCI Alarm · 状态：触发中（重复提醒）
```

- Text from the source, such as alarm titles, bodies, resource names and run statuses, is
  not translated. Severities, risk levels and alarm message types are.
- Tags, priorities, links and the duplicate check stay the same. Logs stay in English,
  except for message titles.
- An unknown value means English. `LANG` and `LC_ALL` have no effect.

To add a language, add its [BCP 47](https://www.rfc-editor.org/rfc/rfc5646) tag and its texts to
[`translations.go`](../internal/event/translations.go). The tests fail when a text is missing or
unused.
