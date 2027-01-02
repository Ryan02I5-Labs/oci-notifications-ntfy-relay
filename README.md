# OCI Notifications to ntfy Relay

[![Latest release](https://img.shields.io/github/v/release/Ryan02I5-Labs/oci-notifications-ntfy-relay)](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/releases/latest)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/badge)](https://scorecard.dev/viewer/?uri=github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay)
[![OpenSSF Best Practices](https://www.bestpractices.dev/projects/16918/badge)](https://www.bestpractices.dev/projects/16918)

Get Oracle Cloud alarms and HCP Terraform run results as readable ntfy push notifications.

The relay is an [OCI Function](https://docs.oracle.com/en-us/iaas/Content/Functions/home.htm)
that you run in your own tenancy. It turns each notification into a short
[ntfy](https://ntfy.sh) message with a clear title, a priority and, where the
source provides one, a link to open.

**An OCI alarm message, shortened:**

```json
{
  "dedupeKey": "example-key",
  "title": "CPU high",
  "body": "CPU above 90% for 5 minutes.",
  "type": "OK_TO_FIRING",
  "severity": "CRITICAL",
  "timestamp": "2026-10-30T10:00:00Z",
  "alarmMetaData": [{
    "dimensions": [{ "resourceDisplayName": "web-1" }],
    "alarmUrl": "https://cloud.oracle.com/monitoring/alarms/example"
  }]
}
```

**What ntfy receives** (priority 5; tapping it opens the alarm):

```text
CRITICAL · CPU high

resource: web-1
CPU above 90% for 5 minutes.
source: OCI Alarm · state: OK_TO_FIRING · time: 2026-10-30 10:00:00 UTC
alarm_url: https://cloud.oracle.com/monitoring/alarms/example
```

## Why use it

OCI Notifications has no ntfy subscription type. Its
[HTTPS subscription](https://docs.oracle.com/en-us/iaas/Content/Notification/Tasks/create-subscription-https.htm)
can post to a URL, but an alarm then arrives as OCI's JSON, and ntfy's
[built-in templates](https://docs.ntfy.sh/publish/#pre-defined-templates) cover
GitHub, Grafana and Alertmanager only. The subscription allows neither query parameters nor
custom headers, so it cannot select a template either. The relay turns the notification into a
readable message, and more:

- **Priority follows urgency.** Each alarm severity has its own priority; recoveries are silent.
- **Fewer duplicates.** OCI Notifications delivers at least once; the relay skips
  a message that is already in the ntfy topic.
- **No secrets in the configuration.** The ntfy topic, the ntfy token and the
  webhook key are read from OCI Vault.
- **Signed webhooks only.** A request through API Gateway without a valid
  HCP Terraform signature gets `401` and is not published.

## Supported sources

```text
OCI Alarm / OSMH event / Cloud Guard event -> OCI Notifications topic -> relay -> ntfy
HCP Terraform notification                 -> OCI API Gateway         -> relay -> ntfy
```

| Source | What the message shows |
|---|---|
| OCI Monitoring alarms | Severity or state, the alarm's title and text, the affected resources, and a link to the alarm. |
| OS Management Hub (OSMH) events | The instance, pending and security updates, and whether it needs a reboot. |
| Cloud Guard problems | Risk level, problem, affected resource and recommendation. |
| Other OCI events | The event type, the resource and the details that the event has. |
| HCP Terraform notifications | Workspace, reason, run status and a link to the run. |

| ntfy priority | Used for |
|---|---|
| 5 | `CRITICAL` alarms, critical Cloud Guard problems, OSMH exploit attempts. |
| 4 | `ERROR` alarms, high-risk Cloud Guard problems, OSMH failures, and other OCI events that report a failure. |
| 3 | `WARNING` alarms, plain text, failed HCP Terraform runs, policies and health assessments, an alarm that ended because its metric stopped reporting (`RESET`), other OCI events, and OSMH event types the relay does not know. |
| 2 (silent) | Recoveries, finished runs, canceled runs, runs waiting for confirmation, `INFO` alarms, routine OSMH events, and informational messages, including HCP Terraform drift. |

See [Messages](docs/messages.md) for the layout, duplicate handling and
how to write alarm texts that read well on a phone.

## Before you start

- **A message can be lost.** When ntfy is unavailable, the relay tries again only until the
  function's timeout, and OCI Notifications can
  [delay or drop](https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationoverview.htm)
  messages above 60 a minute. For alarms that you must not miss, also add an email
  subscription to the same topic. It helps when ntfy or the relay fails, not in a burst: email
  gets at most 10 messages a minute. See [Failed deliveries](docs/messages.md#failed-deliveries).
- **Notifications contain details of your systems**, such as resource names, OCIDs and missing
  security updates. ntfy.sh [stores messages](https://docs.ntfy.sh/privacy/) for 12 hours by
  default and up to 14 days in backups. Anyone who knows a topic that is not reserved can read
  it, send false alarms to it and remove notifications from phones. For sensitive alarms, use your own ntfy server with
  [access control](docs/deploy.md#create-the-ntfy-token).
- **Cost.** Oracle's [price list](https://www.oracle.com/cloud/price-list/) includes
  2 million function invocations and 400,000 GB-seconds per month at no charge
  (December 2026). API Gateway, needed only for HCP Terraform, is billed per call. Other
  resources, such as image storage and networking, have their own prices.

## Quick start

You need an OCI Functions application, a Container Registry (OCIR) repository in
the same region, an OCI Vault, a Notifications topic, and an ntfy server that the
function can reach over HTTPS; from a private subnet, a server on the internet needs a
[NAT gateway](docs/deploy.md#create-the-function). The
[duplicate check](docs/messages.md#duplicate-deliveries) needs ntfy v2.16.0 or later. The commands use Docker with Buildx, the
[OCI CLI](https://docs.oracle.com/en-us/iaas/Content/API/Concepts/cliconcepts.htm) and
the [Fn CLI](https://github.com/fnproject/cli) with a
[context for your compartment](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscreatefncontext.htm).

1. **Store two secrets in OCI Vault:** the ntfy topic (here `ntfy-alert-topic`) and
   an ntfy access token (here `ntfy-function-relay-token`). A token has
   [full access to its user's account](https://docs.ntfy.sh/config/#access-tokens), so
   [create a separate ntfy user](docs/deploy.md#create-the-ntfy-token) that can only read
   and write this topic.

2. **Copy the release image** to OCIR, because OCI Functions runs images from there. To
   check where it comes from first, see
   [Verify the release image](docs/deploy.md#verify-the-release-image).
   The password is an
   [auth token](https://docs.oracle.com/en-us/iaas/Content/Registry/Tasks/registrypushingimagesusingthedockercli.htm);
   a federated user logs in as `<namespace>/<domain-name>/<username>`:

   ```bash
   docker login -u '<namespace>/<username>' <region-key>.ocir.io
   docker buildx imagetools create \
     --tag <region-key>.ocir.io/<namespace>/<repository>:v3.0.0 \
     ghcr.io/ryan02i5-labs/oci-notifications-ntfy-relay:3.0.0
   ```

3. **Create and configure the function:**

   ```bash
   APP=<app-name>
   FN=oci-notifications-ntfy-relay
   fn create function "$APP" "$FN" <region-key>.ocir.io/<namespace>/<repository>:v3.0.0
   fn config function "$APP" "$FN" NTFY_HOST ntfy.example.com
   fn config function "$APP" "$FN" OCI_VAULT_ID <vault-ocid>
   fn config function "$APP" "$FN" NTFY_TOPIC_SECRET_NAME ntfy-alert-topic
   fn config function "$APP" "$FN" NTFY_TOKEN_SECRET_NAME ntfy-function-relay-token
   fn inspect function "$APP" "$FN" id   # the function OCID for the next steps
   ```

4. **Add the IAM policies.** Create a dynamic group with the rule
   `ALL {resource.type = 'fnfunc', resource.id = '<function-ocid>'}` and this policy. For a
   group outside the Default identity domain, see
   [IAM policies](docs/deploy.md#iam-policies):

   ```text
   Allow service FaaS to use virtual-network-family in compartment id <network-compartment-ocid>
   Allow service FaaS to read repos in tenancy
   Allow dynamic-group <function-group> to read secret-bundles in compartment id <vault-compartment-ocid> where all {target.secret.name='ntfy-alert-topic'}
   Allow dynamic-group <function-group> to read secret-bundles in compartment id <vault-compartment-ocid> where all {target.secret.name='ntfy-function-relay-token'}
   ```

5. **Subscribe the function to your topic and send a test message.** First add the ntfy
   topic to the [ntfy app](https://docs.ntfy.sh/subscribe/phone/), with a user that
   [may read it](docs/deploy.md#create-the-ntfy-token). An iPhone gets instant notifications from
   your own server only with
   [`upstream-base-url`](https://docs.ntfy.sh/config/#ios-instant-notifications). If you are not an
   administrator, you need
   [`FN_INVOCATION`](https://docs.oracle.com/en-us/iaas/Content/Notification/Tasks/create-subscription-function.htm)
   on the function, which `use fn-invocation` grants, and access to the topic:

   ```bash
   oci ons subscription create --protocol ORACLE_FUNCTIONS \
     --compartment-id <topic-compartment-ocid> --topic-id <topic-ocid> \
     --subscription-endpoint <function-ocid>
   oci ons message publish --topic-id <topic-ocid> --body "Hello from OCI"
   ```

   Plain text like this arrives as `WARNING · OCI notification`. Alarms that use the
   topic as their destination now reach ntfy. New policies can take up to 15 minutes to
   work: if nothing arrives, publish the message again after that, then see
   [Troubleshooting](docs/deploy.md#troubleshooting).

The [deployment guide](docs/deploy.md) covers the ntfy token, image verification, CPU
architectures, OSMH and Cloud Guard events, HCP Terraform and troubleshooting.

## Configuration

Set these as function configuration keys:

| Key | Required | Meaning |
|---|---|---|
| `NTFY_HOST` | yes | ntfy host name without `https://` or a path. The relay always uses HTTPS. |
| `OCI_VAULT_ID` | yes | OCID of the Vault that holds the secrets below. |
| `NTFY_TOPIC_SECRET_NAME` | yes | Name of the secret with the ntfy topic. |
| `NTFY_TOKEN_SECRET_NAME` | yes | Name of the secret with the ntfy access token. It needs read access too, for the [duplicate check](docs/messages.md#duplicate-deliveries) and before a message is [sent again](docs/messages.md#failed-deliveries). |
| `HCP_TERRAFORM_NOTIFICATION_SECRET_NAME` | for HCP Terraform | Name of the secret with the notification's HMAC token. |
| `TZ` | no | IANA time zone for times in messages, such as `Europe/Berlin`. Default: UTC. |
| `NTFY_LANGUAGE` | no | Language of the words the relay adds: `en` (default) or `zh-Hans`. See [Message language](docs/messages.md#message-language). |
| `LOG_LEVEL` | no | `INFO` (default) or `DEBUG`. Any other value means `INFO`. The relay writes no `DEBUG` entries, so both log the same. |

## Security

- Every request through API Gateway must carry a valid HCP Terraform HMAC-SHA512
  signature, whatever its route. Only direct invocations, such as those from OCI
  Notifications, reach the alarm, OSMH and Cloud Guard formatters.
- The function reads its secrets from OCI Vault with its resource principal. Its logs leave
  out the ntfy topic, the ntfy token and the webhook key. They do contain the title of each
  message.
- Release images carry a build provenance attestation that you can
  [verify](docs/deploy.md#verify-the-release-image).

[SECURITY.md](SECURITY.md) describes whom the relay trusts, what it does not protect
against, and how to report a vulnerability privately.

## Upgrading

The [upgrade guide](docs/upgrading.md) shows how to update a deployed function and how to
roll back. Read it before you move from 2.x: version 3.0.0 changes the priority of many
messages, the logs, and how a failure shows. Version 2.0.0 removed the `/alertmanager` route,
Cloudflare Access support and three configuration keys.

## Help and contributing

One person maintains this project. Only the latest release gets security fixes.

Ask questions and report bugs in
[GitHub issues](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/issues);
remove topics, tokens and other private values first. To change the code, see
[CONTRIBUTING.md](CONTRIBUTING.md). The function is written in Go:

```bash
go test ./...
```

## License

[Universal Permissive License v1.0](LICENSE.txt). The image has the licenses of Go and of the
modules that it contains in `/licenses`.

This is an independent project. It is not affiliated with or endorsed by Oracle, HashiCorp
or ntfy; their names belong to their owners.
