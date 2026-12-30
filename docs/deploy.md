# Deployment guide

The [quick start](../README.md#quick-start) covers the shortest path. This page adds
the details for each step.

## Create the ntfy token

An ntfy access token has
[full access to its user's account](https://docs.ntfy.sh/config/#access-tokens); it cannot
be limited to one topic. Give the relay its own user instead, never an admin or your own.

On your own ntfy server with
[access control](https://docs.ntfy.sh/config/#access-control), create a regular user, let it
read and write the topic, and create its token:

```bash
ntfy user add oci-relay                  # asks for a password; the default role is "user"
ntfy access oci-relay <topic> read-write
ntfy token add --label=oci-relay oci-relay
```

The user is limited to this topic only if the server's `auth-default-access` is `deny-all`.
The default, `read-write`, opens every topic without an access entry to everyone. With
`deny-all`, the user that you sign in with on your phone needs access too, or no message
appears there:

```bash
ntfy access <your-user> <topic> read-only
```

On ntfy.sh you cannot add users to the server. Sign up for a separate account that only the
relay uses, and create the token in the web app's
[Account section](https://docs.ntfy.sh/publish/#access-tokens). If you reserve the topic,
reserve it with that account; if others cannot read it then, sign in with the same account on
your phone. Without a reservation, anyone who knows the topic can read it, so choose a
[name that cannot be guessed](https://docs.ntfy.sh/publish/#picking-a-topic).

## Get the image into Container Registry

OCI Functions creates a function from an image in Container Registry (OCIR)
[in the current region](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscreatingfunction-task.htm),
so copy the release image there. Pick a version from the
[releases](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/releases);
release `vX.Y.Z` has the image tags `X.Y.Z` and `X.Y`. `latest` is the most recently
published release, so it also moves to a new major version; deploy a full version instead.

### Verify the release image

Each release image has a build provenance
[attestation](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations).
Verify it with the [GitHub CLI](https://cli.github.com/), then copy the image by digest. The password for `docker login` is an
[auth token](https://docs.oracle.com/en-us/iaas/Content/Registry/Tasks/registrypushingimagesusingthedockercli.htm),
and a federated user logs in as `<namespace>/<domain-name>/<username>`:

```bash
IMAGE=ghcr.io/ryan02i5-labs/oci-notifications-ntfy-relay
TAG=v2.1.0
DIGEST="$(docker buildx imagetools inspect "${IMAGE}:${TAG#v}" --format '{{.Manifest.Digest}}')"

gh attestation verify "oci://${IMAGE}@${DIGEST}" \
  --repo Ryan02I5-Labs/oci-notifications-ntfy-relay \
  --signer-workflow Ryan02I5-Labs/oci-notifications-ntfy-relay/.github/workflows/release.yml \
  --source-ref "refs/tags/${TAG}" \
  --deny-self-hosted-runners

docker login -u '<namespace>/<username>' <region-key>.ocir.io
docker buildx imagetools create \
  --tag "<region-key>.ocir.io/<namespace>/<repository>:${TAG}" \
  "${IMAGE}@${DIGEST}"
docker buildx imagetools inspect "<region-key>.ocir.io/<namespace>/<repository>:${TAG}"
```

Check that the digest in the last output equals `DIGEST`. The image index also carries
BuildKit provenance and an SBOM.

### Build it yourself

This builds the same Dockerfile and pushes the image to OCIR; `fn build` uses the
Dockerfile too:

```bash
docker buildx build --platform linux/amd64,linux/arm64 \
  --tag <region-key>.ocir.io/<namespace>/<repository>:<tag> --push .
```

### CPU architectures

Release images support `linux/amd64` and `linux/arm64`, so they fit applications with
the shape `GENERIC_X86`, `GENERIC_ARM` or `GENERIC_X86_ARM`. The release workflow
imports the function from the pushed image on both architectures before it attests the
image.

With `GENERIC_X86_ARM`, OCI Functions chooses the architecture by available capacity,
and Oracle asks you to
[check that the function runs on both](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsspecifyingcomputearchitectures.htm).
The relay's structured log lines have an `architecture` field (`x86_64` or `aarch64`).
Set `LOG_LEVEL=DEBUG` to get one for every published message.

## Create the function

Use the `fn` commands in the quick start, or the
[Console, OCI CLI or API](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscreatingfunction-task.htm).
`func.yaml` sets 128 MB of memory and a 30 second timeout, which are also the
[OCI Functions defaults](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscustomizing.htm).
The function calls OCI APIs and `https://<NTFY_HOST>`, so the application's subnet
must allow both. A private subnet needs a
[NAT gateway](https://docs.oracle.com/en-us/iaas/Content/Network/Tasks/NATgateway.htm) to
reach an ntfy server on the internet; a service gateway reaches only Oracle's services.

All keys are in [Configuration](../README.md#configuration).

## IAM policies

The function's dynamic group uses the rule
`ALL {resource.type = 'fnfunc', resource.id = '<function-ocid>'}`.

| Needed for | Policy statement |
|---|---|
| OCI Functions to use the subnet | `Allow service FaaS to use virtual-network-family in compartment id <network-compartment-ocid>` |
| OCI Functions to pull the image | `Allow service FaaS to read repos in tenancy` |
| Each Vault secret you configure | `Allow dynamic-group <function-group> to read secret-bundles in compartment id <vault-compartment-ocid> where all {target.secret.name='<secret-name>'}` |
| Update counts, errata and package names in OSMH messages (optional) | `Allow dynamic-group <function-group> to read osmh-managed-instances in compartment id <osmh-compartment-ocid>` ([reference](https://docs.oracle.com/en-us/iaas/osmh/doc/policies-reference.htm)) |
| HCP Terraform through API Gateway | `Allow dynamic-group <gateway-group> to use functions-family in compartment id <function-compartment-ocid>` |

The gateway's dynamic group uses the rule
`ALL {resource.type = 'apigateway', resource.id = '<gateway-ocid>'}`
([matching rules](https://docs.oracle.com/en-us/iaas/Content/Identity/dynamicgroups/Writing_Matching_Rules_to_Define_Dynamic_Groups.htm)).

A name without an identity domain means the Default domain. For a dynamic group in another
domain, write `dynamic-group '<identity-domain-name>'/'<group-name>'` or
`dynamic-group id <dynamic-group-ocid>`
([policy subjects](https://docs.oracle.com/en-us/iaas/Content/Identity/policysyntax/subject.htm)).

The people who create the function and its network need their own permissions; see
[Oracle's policy list for OCI Functions](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscreatingpolicies.htm).

## Connect the sources

### OCI Monitoring alarms

Use the subscribed topic as the alarm's destination. No other setup is needed.

### OS Management Hub and Cloud Guard

Both services send events to the OCI Events service. Create an
[Events rule](https://docs.oracle.com/en-us/iaas/Content/Events/home.htm) that
matches the event types you want and publishes to the subscribed topic:

- [OS Management Hub event types](https://docs.oracle.com/en-us/iaas/osmh/doc/oci-events.htm)
- [Cloud Guard event types](https://docs.oracle.com/en-us/iaas/Content/cloud-guard/using/export-notifs-config.htm):
  the relay has wording for `problemdetected`, `problemdismissed` and
  `problemremediated`. Create this rule in your Cloud Guard reporting region.

Cloud Guard sends these events through the
[Cloud Event responder rule](https://docs.oracle.com/en-us/iaas/Content/cloud-guard/using/export-notifs-config.htm).
The rule is on by default. If no events arrive, check that the responder recipe is attached
to your target, and that the rule is enabled and set to execute automatically.

### HCP Terraform

1. Store a random HMAC token as a Vault secret, set
   `HCP_TERRAFORM_NOTIFICATION_SECRET_NAME` to the secret's name, and add its
   `read secret-bundles` statement.
2. Create an API Gateway deployment with a `POST` route whose
   [back end is this function](https://docs.oracle.com/en-us/iaas/Content/APIGateway/Tasks/apigatewayusingfunctionsbackend.htm),
   and [limit its request rate](#limit-the-request-rate).
3. In HCP Terraform, add a
   [webhook notification](https://developer.hashicorp.com/terraform/cloud-docs/workspaces/settings/notifications)
   with the route's URL and the same token. The verification request arrives as
   `TEST NOTIFICATION · <target>`.

#### Limit the request rate

The route is public, and a request without a valid signature still runs the function, which
reads the Vault secrets before it answers `401`. Add a
[rate limit](https://docs.oracle.com/en-us/iaas/Content/APIGateway/Tasks/apigatewaylimitingbackendaccess.htm)
to the deployment specification:

```json
{
  "requestPolicies": {
    "rateLimiting": { "rateKey": "TOTAL", "rateInRequestsPerSecond": 10 }
  },
  "routes": [
    {
      "path": "/hcp-terraform",
      "methods": ["POST"],
      "backend": { "type": "ORACLE_FUNCTIONS_BACKEND", "functionId": "<function-ocid>" }
    }
  ]
}
```

The limit applies to all routes of the deployment; `10` is an example.

- `TOTAL` counts the requests of all clients together. It caps how often the function runs,
  but another client can use up the limit, and HCP Terraform's requests are then denied too.
- `CLIENT_IP` counts each client IP address separately (for IPv6, each /64 prefix). One client
  cannot use up another's limit, but there is no cap on the total.

## Troubleshooting

The relay's log lines are in the application's
[function logs](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsexportingfunctionlogfiles.htm),
which you enable for the application. A changed policy or dynamic group can take
[15 minutes](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsaccessingociresources.htm)
to have an effect.

The relay logs errors, warnings and skipped duplicates by default. With `LOG_LEVEL=DEBUG`
it also logs each published message with its title, but library debug logs stay off because
they could contain the ntfy topic.

### No message and no log line

1. **Enable the function logs** if they are off; without them the relay's errors are not kept.
2. **Invoke the function directly**, without OCI Notifications. This publishes a real message:

   ```bash
   echo -n test | fn invoke <app-name> oci-notifications-ntfy-relay
   ```

   | Output | Meaning |
   |---|---|
   | `{"ok": true, "title": "WARNING · OCI notification"}` | ntfy accepted the message. If you do not see it, check the topic in the Vault secret and your ntfy subscription. |
   | `{"ok": false, "error": "internal server error", "stage": "...", "error_type": "..."}` | The relay failed at `stage`; see the table below. |
   | `Error invoking function. status: ...` | OCI Functions refused the call or got no answer from the function; see [Oracle's list of errors](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionstroubleshooting_topic-Issues-invoking-functions.htm). |

3. **Check the subscription** if the direct call works. Its `lifecycle-state` must be `ACTIVE`:

   ```bash
   oci ons subscription list --compartment-id <topic-compartment-ocid> --topic-id <topic-ocid>
   ```

   The topic's Delivered Messages Count and Failed Messages Count metrics show whether
   OCI Notifications
   [reached the function](https://docs.oracle.com/en-us/iaas/Content/Notification/Tasks/troubleshootingnotifications.htm).

### Log lines and responses

| Log text or response | Meaning |
|---|---|
| `ntfy-relay handler error` | The message was not published. `stage` names the failing step; the next rows list the common ones. See [Failed deliveries](messages.md#failed-deliveries). |
| `stage`: `load_env` | A required configuration key is missing. |
| `stage`: `read_topic_secret` or `read_token_secret` | The relay could not read the ntfy topic or the ntfy token: check `OCI_VAULT_ID`, the secret's name and its `read secret-bundles` statement. |
| `stage`: `verify_hcp_terraform_signature` | With `401`, the signature is missing or wrong. With `500`, `HCP_TERRAFORM_NOTIFICATION_SECRET_NAME` is not set or its secret could not be read. |
| `stage`: `publish_ntfy` | ntfy refused the message or was unreachable; `http_status` in the log is ntfy's answer. |
| `401` with `unauthorized` | The request came through API Gateway without a valid HCP Terraform signature. |
| `duplicate check failed; publishing anyway` | The relay could not read the topic, for example because the token may only write. The message was still sent. |
| `skipped redelivered notification` | The topic already had this message. |
| `failed to enrich OSMH notification` | The relay could not read the managed instance; check the `osmh-managed-instances` policy. The message was sent without update counts. |
