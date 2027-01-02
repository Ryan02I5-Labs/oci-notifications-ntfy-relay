# Upgrading

## Update a deployed function

1. Read the [release notes](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/releases)
   of every version in between, and the sections below for each major version.
2. Copy the new image to OCIR under its own tag, as in
   [Verify the release image](deploy.md#verify-the-release-image). Keep the old tag for a
   rollback.
3. Point the function at the new tag. Its configuration, OCID and subscriptions stay the same:

   ```bash
   APP=<app-name>
   FN=oci-notifications-ntfy-relay
   fn update function "$APP" "$FN" \
     --image <region-key>.ocir.io/<namespace>/<repository>:<new-tag> \
     --annotation oracle.com/oci/imageDigest='""'
   fn inspect function "$APP" "$FN"
   ```

   OCI Functions
   [records the image's digest](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsupdatingfunctions-about.htm)
   and pulls that version. The empty annotation makes it look up the digest of the tag you
   name. Check that `image` and `oracle.com/oci/imageDigest` in the output are those of the
   new image. The
   [Console and the OCI CLI](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsupdatingfunctions.htm)
   can change the image too.
4. Send a test message and check that it arrives:

   ```bash
   oci ons message publish --topic-id <topic-ocid> --body "Hello from OCI"
   ```

   If it does not, see [Troubleshooting](deploy.md#troubleshooting).

### Roll back

Run the same `fn update function` command with the old tag, then send a test message again.
This changes only the image: if you changed configuration keys or policies for the new
version, restore those as well.

## From 2.x to 3.0.0

Version 3.0.0 is a new implementation of the function in Go.

**What stays the same:** the names of the configuration keys, the Vault secrets, the IAM
policies, the API Gateway route, the memory and the timeout, and how duplicates are recognized,
also across the upgrade. To upgrade, [change the image](#update-a-deployed-function). To go back,
[change it back](#roll-back) to 2.1.0.

Check these before you upgrade:

- **`NTFY_HOST` must be only a host name.** With `https://`, a path or a trailing `/`, every
  invocation fails.
- **`NTFY_HOST` must be the ntfy server itself.** The relay does not follow redirects, and it
  counts a message as sent only when ntfy confirms it. 2.x reported success for any answer that
  was not an error, such as a proxy's login page.
- **The ntfy token needs read access**, as in 2.x, and the server must cache messages. The relay
  also uses both before it sends a message again. Without them a retry can cause duplicates.
- **`LOG_LEVEL` accepts `INFO` and `DEBUG` only.** Values such as `WARNING` now mean `INFO`.
- **An image built on top of the release image** has no Python and no shell to work with.

### Messages

| Notification | 2.x | 3.0.0 |
|---|---|---|
| Alarm with severity `ERROR` | `CRITICAL`, priority 5 | `ERROR`, priority 4 |
| Alarm with severity `WARNING` or none, and plain text | `WARNING`, priority 4 | `WARNING`, priority 3 |
| Alarm with severity `INFO` that ended with `RESET` | `RESET`, priority 3 | `RESET`, priority 2 |
| Cloud Guard problem with risk `HIGH` | `WARNING`, priority 4 | `HIGH RISK`, priority 4, tag `rotating_light` |
| OSMH crash or failure | `WARNING`, priority 4 | `ERROR`, priority 4, tag `rotating_light` |
| HCP Terraform run that failed | `CRITICAL`, priority 5 | `WARNING`, priority 3 |
| HCP Terraform run that was canceled, when sent as `run:errored` | `CRITICAL`, priority 5 | `INFO`, priority 2 |
| HCP Terraform policy that failed (`policy_soft_failed`), health assessment or check that failed | `INFO`, priority 2 | `WARNING`, priority 3 |
| HCP Terraform automatic destroy run that could not be created | `INFO`, priority 2, without the reason | `WARNING`, priority 3, with the reason |
| HCP Terraform automatic destroy run that failed | `INFO`, priority 2 | `WARNING`, priority 3 |
| HCP Terraform automatic destroy run that finished | `INFO`, priority 2 | `COMPLETED`, priority 2, tag `white_check_mark` |
| OSMH kernel oops, or a management station that is unavailable or unhealthy | `INFO`, priority 3 | `ERROR`, priority 4 |
| [Other OCI events](messages.md#other-oci-events) | `WARNING · OCI notification`, priority 4, with the raw JSON | `INFO` with the event type and resource, priority 3; `WARNING`, priority 3, or `ERROR`, priority 4, when the event [reports a problem](messages.md#other-oci-events) |

The tag follows the state. If you filter or route by priority or tag, for example in the ntfy
app, check those rules. If a `WARNING` alarm must stay as loud as before, set its severity in OCI
to `ERROR`. Plain text always has priority 3; send it as an
[alarm message](https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-format.htm) with
a `severity` to choose another one. Also:

- **Alarms name the affected resource** when their metric has its name.
- **Long texts** lose the end of their longest line, marked with `…`. 2.x cut the end of the
  message, which removed the time and the link.
- **The click link** is set only for `https://` URLs of ordinary length. The body still shows
  the URL.
- **Every message has a sequence ID**, also those from HCP Terraform.

### Failures

- **The relay tries again** while ntfy or OCI is unavailable, until shortly before the
  function's timeout. 2.x sent a message once. An invocation can therefore take longer; a longer
  [timeout](deploy.md#timeout) gives it more time.
- **A failure makes the invocation fail.** 2.x answered with status 500 and JSON that had
  `stage` and `error_type`, and OCI Functions counted that as a success. Now the relay closes the
  connection without an answer, the caller gets a 502 from OCI Functions, and the error shows in
  the function's metrics. An existing alarm on errors starts to see these failures, and you can
  [add one](deploy.md#monitor-the-relay-itself).
- **A success answers `{"ok":true}`**, without `title` and `duplicate`. A request without a valid
  signature still gets `401`, with `{"error":"unauthorized","ok":false}`.
- **A request without a usable signature gets `401`** also when
  `HCP_TERRAFORM_NOTIFICATION_SECRET_NAME` is not set. 2.x answered 500.

### Logs

Update log searches and alarms that read the logs:

- Each line is one JSON object with `time`, `level`, `msg`, `version` and `architecture`. 2.x
  wrote the text, followed by JSON.
- `architecture` is `amd64` or `arm64` instead of `x86_64` or `aarch64`, and `version` is new.
- Every published message is logged by default, with its title. 2.x did that only with
  `LOG_LEVEL=DEBUG`. If titles are sensitive, limit who can read the logs.
- `LOG_LEVEL=DEBUG` adds no entries. `prepared ntfy relay payload` is gone.
- `source` replaces `formatter`, only in `published ntfy relay message`. Its values are
  `monitoring`, `osmh`, `cloud-guard`, `events` and `hcp-terraform`.
- `ntfy-relay handler error` keeps its text but has one field, `error`, instead of `stage`,
  `error_type`, `exception_message`, `http_status` and the others. Warnings about a failed
  request give the reason in `error` too.
- `skipped redelivered notification` has the `sequence_id` and no title.
- The two texts about OSMH errata and package examples became
  `failed to enrich OSMH notification`.

[Troubleshooting](deploy.md#log-lines-and-responses) lists the texts.

## From 1.x to 2.0.0

Version 2.0.0 removes inputs and options that 1.x accepted.

- **The `/alertmanager` route.** Every request through API Gateway now needs an
  HCP Terraform signature, so Alertmanager requests are rejected and nothing is
  published. Move Alertmanager to one of these before you upgrade:
  - ntfy v2.14.0 or later renders Alertmanager webhooks itself. Point the
    [webhook receiver](https://prometheus.io/docs/alerting/latest/configuration/#webhook_config)
    at `https://<ntfy-host>/<topic>?template=alertmanager`, or use your own
    [template file](https://docs.ntfy.sh/publish/#custom-templates). A template
    sets the title, message and priority, but not tags or a click URL, and the
    built-in one sets no priority.
  - [alertmanager-ntfy](https://github.com/alexbakker/alertmanager-ntfy) is a
    separate service that can also set tags and a click URL.
- **Cloudflare Access.** The relay no longer sends a service token. ntfy must be
  reachable with its own access token alone.
- **Alarm fields inside a JSON `body`.** OCI Monitoring sends them at the top
  level ([Alarm Message Format](https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-format.htm)).
  A JSON `body` is now shown as text.
- **HCP Terraform fields outside the
  [documented payload](https://developer.hashicorp.com/terraform/cloud-docs/api-docs/notification-configurations/workspace#notification-payload).**
  Messages no longer show a branch, commit or pull request.

These configuration keys are no longer read. Remove them, together with their
Vault secrets and `read secret-bundles` statements if nothing else uses them:

- `ALERTMANAGER_WEBHOOK_TOKEN_SECRET_NAME`
- `NTFY_CLOUDFLARE_ACCESS_CLIENT_ID_SECRET_NAME`
- `NTFY_CLOUDFLARE_ACCESS_CLIENT_SECRET_SECRET_NAME`
