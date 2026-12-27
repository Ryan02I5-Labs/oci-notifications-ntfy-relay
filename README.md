# OCI Notifications to ntfy Relay

[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/badge)](https://scorecard.dev/viewer/?uri=github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay)
[![OpenSSF Best Practices](https://www.bestpractices.dev/projects/16918/badge)](https://www.bestpractices.dev/projects/16918)

An [OCI Function](https://docs.oracle.com/en-us/iaas/Content/Functions/home.htm)
that turns Oracle Cloud Infrastructure notifications and HCP Terraform webhooks
into short, readable [ntfy](https://ntfy.sh) push messages.

```text
OCI Alarm / OSMH event / Cloud Guard event -> OCI Notifications topic -> function -> ntfy
HCP Terraform notification                 -> OCI API Gateway        -> function -> ntfy
```

The relay only formats and forwards. OCI Monitoring keeps owning alarm state
and deduplication, and OCI Notifications keeps owning fan-out.

Upgrading from 1.x: see [Upgrading to 2.0.0](#upgrading-to-200).

## Features

| Source | How it arrives | What the relay does |
|---|---|---|
| OCI Monitoring alarms | Notifications subscription (`ORACLE_FUNCTIONS`) | Parses the [Alarm Message Format](https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-format.htm): state from `type`, plain-text `body`, `alarmMetaData[].alarmUrl` as the click link. `FIRING_TO_OK` is a recovery, `RESET` stays a warning. |
| OS Management Hub events | Notifications subscription | Summarises the managed instance: pending updates, security errata, reboot flag. |
| Cloud Guard problem events | Notifications subscription | Shows risk level, problem, resource and recommendation. |
| HCP Terraform notifications | API Gateway route | Verifies `X-TFE-Notification-Signature` (HMAC-SHA512) and shows workspace, run status and links. |

The relay publishes each message
[as JSON](https://docs.ntfy.sh/publish/#publish-as-json) with a title, a tag, a
priority and, when there is a next hop, a click URL. Text beyond ntfy's default
message size of 4,096 bytes is cut. Priority follows the
[ntfy priority scale](https://docs.ntfy.sh/publish/#message-priority): 5 for
critical, 4 for warnings, 2 (silent) for recoveries, for HCP Terraform runs that
wait for confirmation, and for informational messages such as an OCI alarm with
severity `INFO`. The link is also kept in the body.

### Redelivered notifications

OCI Notifications delivers each message
[at least once](https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationoverview.htm)
and retries when the function does not answer in time, for example during a
cold start, so one alarm can invoke the function twice. Following Oracle's
[duplicate-processing guidance](https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationbestpractices.htm),
the relay derives an identity from `dedupeKey` + `timestampEpochMillis` (+ `type`)
for alarms and from `eventID` for events, and publishes it as the ntfy
[sequence ID](https://docs.ntfy.sh/publish/) (`sequence_id`, hashed to fit
ntfy's `[-_A-Za-z0-9]{1,64}`). Before publishing, it polls the topic's cached
messages from the last 3 hours, which covers Notifications' default two-hour
retry duration, and skips the delivery when that sequence ID is already there.

- The ntfy token needs read access to the topic for this check. If the poll
  fails (for example `403` for a write-only token), the relay logs
  `duplicate check failed; publishing anyway` and publishes: a possible
  duplicate is better than a lost alert.
- Two deliveries that arrive at the same moment can both pass the check; the
  redeliveries seen in practice come a minute or more apart.
- HCP Terraform requests are not checked; they carry no sequence ID.
- OCI Monitoring leaves a dynamic variable that has no value, such as
  `{{metricValues}}` in an `OK` or `RESET` message, as literal text
  ([dynamic variables](https://docs.oracle.com/en-us/iaas/Content/Monitoring/Tasks/update-alarm-dynamic-variables.htm)).
  The relay removes such leftovers, together with the ` | ` separators around
  them, from the alarm title and body. This covers the triple-brace form as
  well (`{{{metricValues}}}`), which the same page documents for turning off
  HTML escaping. Alarm texts sent to ntfy are plain text, so prefer that form:
  with double braces OCI shows characters such as `=` and `"` in the metric
  expression as `&#61;` and `&quot;`.

### Message layout

OCI alarm, OSMH, Cloud Guard and HCP Terraform messages share one layout
so that the lock screen answers "what is wrong" first:

```text
Title:  <STATE> · <what is affected>
Body:   <human-readable explanation>
        source: <source> · <key>: <value> · ...
        <details and links>
```

- `STATE` is `CRITICAL`, `WARNING`, `INFO`, `NEEDS CONFIRMATION` or `RESOLVED`,
  derived from the same tag that sets the priority. Work that finished without a
  problem before it, such as an applied run, says `COMPLETED`, and a dismissed
  Cloud Guard problem says `DISMISSED`: neither is a recovery. An OCI alarm in `RESET` says `RESET` and is
  published at the default priority 3: the alarm ended because its metric data
  stopped, so it ranks below a firing alarm but is not silent like a recovery.
  Its tag is `information_source`.
  ntfy shows the tag's emoji in front of the title, so titles carry none.
- An HCP Terraform title puts the reason before the workspace, because a phone
  cuts long titles at the end: `CRITICAL · Run Errored · <workspace>`.
  The reason is HCP's own `notifications[].message`
  ([payload reference](https://developer.hashicorp.com/terraform/cloud-docs/api-docs/notification-configurations/workspace)),
  falling back to `run_status`. A workspace event such as `assessment:drifted`
  reads `INFO · <workspace>`. A verification request reads
  `TEST NOTIFICATION · <target>`.
- An HCP Terraform `run:needs_attention` reads
  `NEEDS CONFIRMATION · <workspace>` at priority 2: the run waits
  for someone to confirm the apply or override a policy check, which is a to-do,
  not a failure. HCP's own reason (`Cost Estimated - Needs Confirmation`) names the
  run stage rather than what is wanted, so the first body line says what to do,
  then the run message; the click opens the run.
- The explanation is the alarm body, the Cloud Guard problem description, the
  first line of the HCP Terraform run message (for a VCS run, the commit
  subject), or the OSMH update counts. When an OCI alarm has
  no body, the metadata line comes first and the raw payload follows it.
- An OCI alarm has one body for all its messages, so the body of an ended alarm
  still describes the problem as present. A recovery leaves the body out, since
  the title names what recovered. A `RESET` keeps it and puts one line in front:
  the alarm ended because its metric stopped reporting, and the resource needs a
  look. The metadata line leaves out the
  severity or state that the title already gives.
- To name the affected resource, put a dimension in the alarm's own text, such
  as `{{{dimensions.node}}}` in the first line of the body, and split
  notifications per metric stream
  ([split messages](https://docs.oracle.com/en-us/iaas/Content/Monitoring/Tasks/split-messages.htm)):
  in a grouped message OCI shows only the first value. Do not put it in
  `notification_title`: OCI limits the title to 256 bytes and counts a dimension
  variable as if it were that long, so the alarm is rejected.
- Logs record the formatter of every published message (`formatter`, such as
  `format_message` for OCI alarms), so per-source counts do not depend on the
  title wording.

### Message language

`NTFY_LANGUAGE=zh-Hans` shows the words the relay itself adds in Simplified
Chinese: the state word in the title, field names, and fixed sentences.

```text
CRITICAL · <what is affected>       紧急 · <what is affected>
source: OCI Alarm · state: REPEAT   来源：OCI Alarm · 状态：触发中（重复提醒）
```

- Text from the notification stays as the source sent it: alarm titles and
  bodies, resource names and run statuses. Fixed words are translated:
  severities, risk levels and the alarm message types (`OK_TO_FIRING`,
  `FIRING_TO_OK`, `REPEAT`, `RESET`). Logs stay in English, except that a logged
  title is the title that was sent.
- Tags, priorities, the click URL and the duplicate check do not depend on it.
- `LANG` and `LC_ALL` have no effect.

To add a language, add its [BCP 47](https://www.rfc-editor.org/rfc/rfc5646) tag
to `TRANSLATIONS` in `func.py`. The tests fail when a text is missing or unused.

## Security model

- A request that reaches the function through API Gateway (the Fn FDK sees
  `Fn-Http-Request-Url`, which only HTTP-triggered invocations carry) must
  carry a valid HCP Terraform signature, whatever its route. Anything else gets
  `401` and nothing is published.
- Only direct invocations from OCI Notifications (no `Fn-Http-Request-Url`)
  reach the OCI alarm, OSMH and Cloud Guard formatters.
- Every secret comes from OCI Vault through the function's resource principal.
- Error logs carry no traceback, and Vault values in exception text are
  replaced with `<redacted>`.

## Configuration

Function configuration keys:

| Key | Required | Meaning |
|---|---|---|
| `NTFY_HOST` | yes | ntfy server host name; the relay posts to `https://<NTFY_HOST>/<topic>`. |
| `OCI_VAULT_ID` | yes | OCID of the Vault that holds the secrets below. |
| `NTFY_TOPIC_SECRET_NAME` | yes | Vault secret holding the ntfy topic. |
| `NTFY_TOKEN_SECRET_NAME` | yes | Vault secret holding an ntfy token with read-write access to the topic (read is used only for the [duplicate check](#redelivered-notifications); with write-only access the relay still publishes). |
| `HCP_TERRAFORM_NOTIFICATION_SECRET_NAME` | for HCP Terraform | Vault secret holding the notification HMAC token. |
| `LOG_LEVEL` | optional | `INFO` (default) or `DEBUG`. |
| `TZ` | optional | IANA time zone for times in message bodies, for example `Asia/Tokyo`; times show the zone abbreviation. Unset or unknown means UTC. Zone data comes from the pinned `tzdata` package when the image has none. |
| `NTFY_LANGUAGE` | optional | Language of the words the relay adds to a message: `en` (default) or `zh-Hans`. Unknown means English. See [Message language](#message-language). |

## Deploy

### 1. Get the image into your OCI Container Registry

OCI Functions only runs images from Container Registry in the function's own
region; creating a function from a GHCR image is rejected with
`The image must be an OCIR image in this region's registry`. Release images are
multi-architecture (`linux/amd64`, `linux/arm64`), so they work for
`GENERIC_X86`, `GENERIC_ARM` and `GENERIC_X86_ARM` application shapes. On
`GENERIC_X86_ARM` OCI Functions chooses the architecture per container by
capacity; every structured log line carries an `architecture` field
(`x86_64` or `aarch64`) so you can confirm the function runs on both, as
[Oracle recommends](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsspecifyingcomputearchitectures.htm).
CI runs the unit tests inside the image on a native `ubuntu-24.04` and
`ubuntu-24.04-arm` runner, and the release workflow runs the pushed digest on
both before attesting it, so an attested release has started on both
architectures. To check the OCI Functions runtime itself, create the same
image in a `GENERIC_X86` and a `GENERIC_ARM` application as well.

Verify the release image, then copy it by digest:

```bash
IMAGE=ghcr.io/ryan02i5-labs/oci-notifications-ntfy-relay
TAG=v1.0.0
DIGEST="$(docker buildx imagetools inspect "${IMAGE}:${TAG#v}" --format '{{.Manifest.Digest}}')"

gh attestation verify "oci://${IMAGE}@${DIGEST}" \
  --repo Ryan02I5-Labs/oci-notifications-ntfy-relay \
  --signer-workflow Ryan02I5-Labs/oci-notifications-ntfy-relay/.github/workflows/release.yml \
  --source-ref "refs/tags/${TAG}" \
  --deny-self-hosted-runners

docker login <region-key>.ocir.io
docker buildx imagetools create \
  --tag "<region-key>.ocir.io/<namespace>/<repository>:${TAG}" \
  "${IMAGE}@${DIGEST}"
docker buildx imagetools inspect "<region-key>.ocir.io/<namespace>/<repository>:${TAG}"
```

`imagetools create` copies an image index as is
([Docker docs](https://docs.docker.com/reference/cli/docker/buildx/imagetools/create/));
check that the digest it reports equals `DIGEST`.

You can also build the image yourself from this repository with
`docker buildx build` or `fn build`.

### 2. Create the function

Create it from the OCIR image with the
[Console, CLI or Terraform](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscreatingfunction-task.htm),
for example:

```bash
fn create function <app-name> oci-notifications-ntfy-relay \
  <region-key>.ocir.io/<namespace>/<repository>:v1.0.0
fn config function <app-name> oci-notifications-ntfy-relay NTFY_HOST ntfy.example.com
fn config function <app-name> oci-notifications-ntfy-relay OCI_VAULT_ID <vault-ocid>
fn config function <app-name> oci-notifications-ntfy-relay NTFY_TOPIC_SECRET_NAME ntfy-alert-topic
fn config function <app-name> oci-notifications-ntfy-relay NTFY_TOKEN_SECRET_NAME ntfy-function-relay-token
```

128 MB of memory and a 30 second timeout are enough.

### 3. IAM

Create a dynamic group for the function
(`ALL {resource.type = 'fnfunc', resource.id = '<function-ocid>'}`) and grant:

```text
Allow service FaaS to use virtual-network-family in compartment id <compartment-ocid>
Allow service FaaS to read repos in tenancy
Allow dynamic-group <function-group> to read secret-bundles in compartment id <compartment-ocid> where all {target.secret.name='ntfy-alert-topic'}
Allow dynamic-group <function-group> to read secret-bundles in compartment id <compartment-ocid> where all {target.secret.name='ntfy-function-relay-token'}
```

Add one `read secret-bundles` statement per optional secret you configure. For
richer OS Management Hub messages, also allow:

```text
Allow dynamic-group <function-group> to read osmh-family in compartment id <compartment-ocid>
```

If you use API Gateway, give the gateway's dynamic group
(`ALL {resource.type = 'apigateway', resource.id = '<gateway-ocid>'}`)
`use functions-family`, as in
[Adding a Function as an API Gateway Back End](https://docs.oracle.com/en-us/iaas/Content/APIGateway/Tasks/apigatewayusingfunctionsbackend.htm).

### 4. Connect the sources

- **OCI Notifications:** add a subscription with protocol `ORACLE_FUNCTIONS`
  and this function as the endpoint. Alarms, OS Management Hub events and
  Cloud Guard events published to the topic invoke the function directly.
- **HCP Terraform:** create an API Gateway deployment with a `POST` route whose
  back end is this function, and use the route URL as a generic webhook
  notification with an HMAC token equal to the Vault secret.

## Upgrading to 2.0.0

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

## Releases and verification

Publishing a GitHub Release `vX.Y.Z` runs `.github/workflows/release.yml` on
GitHub-hosted runners. It runs the tests, pushes
`ghcr.io/ryan02i5-labs/oci-notifications-ntfy-relay:X.Y.Z` (and `X.Y`), and
attests the build provenance with
[artifact attestations](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations).
BuildKit also attaches its own provenance and an SBOM to the image index.
Deploy by digest, not by tag.

## Development

```bash
docker build --target test .   # unit tests, inside the image
docker buildx build --platform linux/amd64,linux/arm64 .
```

Dependencies and base images are pinned and updated by Dependabot.

See [CONTRIBUTING.md](CONTRIBUTING.md) for how to report issues and submit
changes.

## Related

- The ntfy [integrations list](https://docs.ntfy.sh/integrations/) links here.
- A minimal version of this relay is proposed as an Oracle sample in
  [oracle-samples/oracle-functions-samples#73](https://github.com/oracle-samples/oracle-functions-samples/pull/73).

## License

[Universal Permissive License v1.0](LICENSE.txt).
