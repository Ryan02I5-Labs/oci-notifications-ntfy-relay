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
| `CRITICAL` | `rotating_light` | 5 | Alarms with severity `CRITICAL` or `ERROR`, Cloud Guard risk `CRITICAL`, OSMH exploit attempts, errored HCP Terraform runs. |
| `WARNING` | `warning` | 4 | Other firing alarms except `INFO`, Cloud Guard risk `HIGH`, OSMH crashes and failures. |
| `RESET` | `information_source` | 3 | An alarm that ended because its metric stopped reporting. |
| `INFO` | `information_source` | 2 | Alarms with severity `INFO`, other Cloud Guard problems, routine OSMH events, and other HCP Terraform notifications such as `assessment:drifted`. OSMH event types the relay does not know use priority 3. |
| `NEEDS CONFIRMATION` | `hourglass_flowing_sand` | 2 | HCP Terraform runs that wait for a confirmation or a policy override. |
| `RESOLVED` | `white_check_mark` | 2 | Recovered alarms, remediated Cloud Guard problems. |
| `DISMISSED` | `white_check_mark` | 2 | Dismissed Cloud Guard problems, which were not fixed. |
| `COMPLETED` | `white_check_mark` | 2 | Finished HCP Terraform runs, OSMH update events with no updates left. |
| `TEST NOTIFICATION` | `information_source` | 2 | HCP Terraform verification requests. |

Priorities follow the [ntfy scale](https://docs.ntfy.sh/publish/#message-priority), where
2 makes no sound or vibration. ntfy shows the tag's emoji in front of the title.
A message longer than ntfy's default limit of 4,096 bytes is cut.

## OCI alarms

- The click link is the alarm's `alarmUrl`. It is also in the body.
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
- To name the affected resource, put a dimension such as `{{{dimensions.resourceDisplayName}}}`
  in the first line of the alarm body and
  [split notifications per metric stream](https://docs.oracle.com/en-us/iaas/Content/Monitoring/Tasks/split-messages.htm).
- Do not put a dimension in the alarm's title (`notification_title` in Terraform). OCI
  counts it as 256 characters, which is over the title's limit.

## HCP Terraform

- The title puts the reason before the workspace, because phones cut long titles at the
  end: `CRITICAL · Run Errored · example-workspace`.
- A run that needs attention reads `NEEDS CONFIRMATION · example-workspace`, and the
  first body line says what to do.
- Only the first line of the run message is shown. For a run started from version control
  that is the commit subject.
- The click link opens the run. Workspace notifications such as drift have no link.

## Failed deliveries

The relay sends each message to ntfy once. When ntfy cannot be reached or refuses the
message, the relay logs `ntfy-relay handler error` (see
[Troubleshooting](deploy.md#troubleshooting)) and the message is probably lost:

- OCI Notifications
  [retries](https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationoverview.htm)
  when the endpoint does not acknowledge a delivery, for example because OCI Functions is
  busy. It
  ["has no information about a function after it's invoked"](https://docs.oracle.com/en-us/iaas/Content/Notification/Tasks/troubleshootingnotifications.htm).
- Oracle does not say what happens after a function returns an error. In tests in December
  2026, OCI Functions counted the relay's own errors as successful invocations, and a function
  that failed with a 502 was not invoked again within 16 minutes. Longer periods and timeouts
  were not tested.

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
event by its `eventID`. It publishes a hash of that identity as the ntfy
[sequence ID](https://docs.ntfy.sh/publish/#updating-deleting-notifications).

Before publishing, it reads the topic's cached messages from the last 3 hours and skips the
message when the sequence ID is already there. Limits:

- The ntfy server must be [v2.16.0](https://docs.ntfy.sh/releases/#ntfy-server-v2160) or
  later, the first version with sequence IDs. An older server ignores them: messages arrive,
  but duplicates are not skipped.
- The ntfy token needs read access, and the ntfy server must cache messages. If the check
  fails, the relay publishes anyway: a duplicate is better than a lost alert.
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

To add a language, add its [BCP 47](https://www.rfc-editor.org/rfc/rfc5646) tag to
`TRANSLATIONS` in [`func.py`](../func.py) and to
[`translations.go`](../internal/event/translations.go). The Python and Go tests fail when a text is missing or unused.
