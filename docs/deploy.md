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
your phone. Without a reservation, anyone who knows the topic can read it, publish false alarms
and [delete](https://docs.ntfy.sh/publish/#deleting-notifications) notifications, so choose a
[name that cannot be guessed](https://docs.ntfy.sh/publish/#picking-a-topic).

## Get the image into Container Registry

OCI Functions creates a function from an image in Container Registry (OCIR)
[in the current region](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscreatingfunction-task.htm),
so copy the release image there. Pick a version from the
[releases](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/releases);
release `vX.Y.Z` has the image tags `X.Y.Z` and `X.Y`. `latest` is the most recently
published release, so it also moves to a new major version; deploy a full version instead.
A pre-release such as `vX.Y.Z-rc.1` has only its full version as a tag and does not move
`X.Y` or `latest`.

### Verify the release image

Each release image has a build provenance
[attestation](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations).
Verify it with the [GitHub CLI](https://cli.github.com/), then copy the image by digest. The
password for `docker login` is an
[auth token](https://docs.oracle.com/en-us/iaas/Content/Registry/Tasks/registrypushingimagesusingthedockercli.htm),
and a federated user logs in as `<namespace>/<domain-name>/<username>`:

```bash
IMAGE=ghcr.io/ryan02i5-labs/oci-notifications-ntfy-relay
TAG=v3.0.0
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
Dockerfile too. The function logs the value of `VERSION`, or `dev` without it:

```bash
docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=<tag> \
  --tag <region-key>.ocir.io/<namespace>/<repository>:<tag> --push .
```

### CPU architectures

Release images support `linux/amd64` and `linux/arm64`, so they fit applications with
the shape `GENERIC_X86`, `GENERIC_ARM` or `GENERIC_X86_ARM`. The release workflow
runs the pushed image with a real ntfy server on both architectures before it attests the image.

With `GENERIC_X86_ARM`, OCI Functions chooses the architecture by available capacity,
and Oracle asks you to
[check that the function runs on both](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsspecifyingcomputearchitectures.htm).
Every log line of the relay has an `architecture` field (`amd64` or `arm64`), and there is one
line for every published message.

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

### Timeout

While ntfy is unavailable, the relay tries again until shortly before the function's timeout.
A longer timeout therefore gets a message through a longer outage. OCI Functions has
[two timeouts](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscustomizing.htm):

- The **synchronous** timeout, 300 seconds at most, applies to requests through API Gateway.
- The **detached** timeout,
  [3600 seconds](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsinvokingfunctions.htm)
  at most, applies to messages from OCI Notifications, which used detached invocations in tests
  in December 2026. While it is not set, the synchronous one applies.

Set the detached timeout to the longest outage of ntfy that the relay should bridge, for example
15 minutes. If you use HCP Terraform, raise the synchronous one too:

```bash
oci fn function update container-function --function-id <function-ocid> \
  --detached-mode-timeout-in-seconds 900 --timeout-in-seconds 120
```

With a long timeout, the [alarm on failures](#monitor-the-relay-itself) comes later too, because a
call fails only when its time is up. Each message is sent again on its own, so after an outage a
recovery can arrive before its alarm: go by the time in the message.

An invocation that waits for ntfy uses GB-seconds for all of that time.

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

The route is public, and a request without a valid signature still runs the function. When the
signature has the right form but is wrong, the function also reads the HMAC token from Vault
before it answers `401`. Add a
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

The relay writes one JSON object per line. By default it logs every published message with its
title, every skipped duplicate, warnings and errors. The ntfy topic, the ntfy token and the HMAC
token are never logged. `version` in each line is the release that runs.

### No message and no log line

1. **Enable the function logs** if they are off; without them the relay's errors are not kept.
2. **Invoke the function directly**, without OCI Notifications. This publishes a real message:

   ```bash
   echo -n test | fn invoke <app-name> oci-notifications-ntfy-relay
   ```

   | Output | Meaning |
   |---|---|
   | `{"ok":true}` | ntfy confirmed the message. If you do not see it, check the topic in the Vault secret and your ntfy subscription. |
   | `{"ok":true}`, but an iPhone shows nothing until you open the app | Your own ntfy server needs [`upstream-base-url`](https://docs.ntfy.sh/config/#ios-instant-notifications). |
   | `Error invoking function. status: 502 message: error receiving function response` | Usually the relay failed. Look for `ntfy-relay handler error` in the function logs and see [the tables below](#log-lines-and-responses). |
   | `Error invoking function. status: ...` with another message | Usually OCI Functions could not run the function, for example because it could not pull the image or use the subnet, or because the function did not start; see [Oracle's list of errors](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionstroubleshooting_topic-Issues-invoking-functions.htm). |

3. **Check the subscription** if the direct call works. Its `lifecycle-state` must be `ACTIVE`:

   ```bash
   oci ons subscription list --compartment-id <topic-compartment-ocid> --topic-id <topic-ocid>
   ```

   The topic's Delivered Messages Count and Failed Messages Count metrics show whether
   OCI Notifications
   [reached the function](https://docs.oracle.com/en-us/iaas/Content/Notification/Tasks/troubleshootingnotifications.htm).

### Log lines and responses

`msg` in a log line is one of these:

| `msg` | Meaning |
|---|---|
| `published ntfy relay message` | ntfy confirmed the message. |
| `skipped redelivered notification` | The topic already had this message. |
| `ntfy did not confirm the message; trying again` | `error` says why, and `wait` how long the relay pauses. |
| `could not check whether ntfy has the message` | The relay could not read the topic before sending a message again, for example because the token may only write. The message can arrive twice. |
| `duplicate check failed; publishing anyway` | The same, before the message was sent for the first time. |
| `a request to OCI failed` | A request to Vault or OS Management Hub failed, and the relay tries again while there is time. |
| `failed to enrich OSMH notification` | The relay could not read the managed instance, or only its errata or packages; check the `osmh-managed-instances` policy. The message is sent without these details. |
| `unknown TZ; showing times in UTC`, `unknown NTFY_LANGUAGE; showing messages in English` | The value of this configuration key is not valid. |
| `ntfy-relay handler error` | The message was not published. `error` says why; see the next table and [Failed deliveries](messages.md#failed-deliveries). |

`error` in a `ntfy-relay handler error` line usually contains one of these:

| `error` | What to check |
|---|---|
| `missing configuration: ...` | Set the configuration keys that it names. |
| `NTFY_HOST must be a host name without https:// or a path` | Remove `https://` and any `/` from `NTFY_HOST`. |
| `get the function's identity` | The function runs without a resource principal, for example outside OCI Functions. |
| `read secret <name>` | `OCI_VAULT_ID`, the secret's name, its `read secret-bundles` statement, and whether the subnet reaches OCI. |
| `secret <name> is empty` | Store a value in the secret. |
| `ntfy answered 400` | The topic secret. It must hold only the topic's name, not a URL: at most 64 letters, digits, `-` and `_`, and not a name that ntfy reserves. |
| `ntfy answered 401` or `403` | The ntfy token, and whether its user may write to the topic. |
| `ntfy answered 3xx` | `NTFY_HOST` redirects to another address, or a login proxy is in front of ntfy. Use the name of the ntfy server itself, and let the relay reach it with only the ntfy token. |
| `the answer does not confirm the message; is NTFY_HOST an ntfy server?` | Something else answers, such as the login page of a proxy. |
| `gave up retrying` or `stopped retrying` | ntfy was unavailable until the time ran out. The rest of the text is the last failure. A longer [timeout](#timeout) bridges a longer outage. With `429`, a [limit](https://docs.ntfy.sh/publish/#limitations) of the server was reached; on ntfy.sh it is 250 messages a day. |
| `no secret with the HCP Terraform key is configured` | Set `HCP_TERRAFORM_NOTIFICATION_SECRET_NAME`. |
| `unexpected HCP Terraform payload` | The signed request is not a JSON object. |
| `missing or invalid HCP Terraform notification signature` | A request came through API Gateway without a valid signature, and the relay answered `401` with `unauthorized`. For HCP Terraform's own requests, the token there and the one in Vault differ. |

ntfy's own errors end with its error code, such as `(code 40301)`. An `ntfy answered` error without
one usually comes from something in front of ntfy, such as a proxy.

The errors of OCI's SDK suggest to set `OCI_GO_SDK_DEBUG`. The relay ignores it, because the SDK
would then log the secrets.

## Monitor the relay itself

A message that the relay cannot deliver does not reach your phone, and neither does an alarm
about it that goes through the relay. So give this alarm another way:

1. Create a second Notifications topic with only an
   [email subscription](https://docs.oracle.com/en-us/iaas/Content/Notification/Tasks/create-subscription-email.htm),
   and confirm the subscription. Do not subscribe the relay to this topic: the alarm would call
   the function that just failed.
2. Create an alarm on `FunctionResponseCount`, the
   [metric](https://docs.oracle.com/en-us/iaas/Content/Functions/Reference/functionsmetrics.htm)
   behind the function's Errors chart, with that topic as its destination:

   ```bash
   oci monitoring alarm create --display-name "ntfy relay failed" --severity CRITICAL \
     --compartment-id <function-compartment-ocid> \
     --metric-compartment-id <function-compartment-ocid> \
     --namespace oci_faas \
     --query-text 'FunctionResponseCount[5m]{resourceId = "<function-ocid>", responseType = "Error"}.count() > 0' \
     --destinations '["<email-topic-ocid>"]' --is-enabled true
   ```

The query counts data points because in tests in December 2026 the value of one failed detached
invocation was sometimes 0. The alarm also fires for errors of OCI Functions itself, such as a
`503` when it is busy, after which OCI Notifications can still deliver the message. The
dimensions `ErrorCode` and `ErrorMessage` tell them apart. Calls that OCI Functions throttles
(`429`) have the `responseType` `Throttled` and do not trigger this alarm.

A [failure destination](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsinvokingfunctions.htm)
of the function can report failed detached invocations too. Its record has the IDs and the error
of the invocation, but not the message, so it cannot be used to send the message again. Never send it to a topic that
the relay subscribes to: each failure would call the relay again.

### Rejected requests

A request that the relay answers with `401` is not an error of the function, and one that API
Gateway denies does not reach it, so the alarm above sees neither. If you use HCP Terraform, add
an alarm on the gateway's
[`HttpResponses`](https://docs.oracle.com/en-us/iaas/Content/APIGateway/Reference/apigatewaymetrics.htm).
It shows, for example, that the HMAC token in HCP Terraform and the one in Vault differ:

```bash
oci monitoring alarm create --display-name "ntfy relay rejects requests" --severity WARNING \
  --compartment-id <gateway-compartment-ocid> \
  --metric-compartment-id <gateway-compartment-ocid> \
  --namespace oci_apigateway \
  --query-text 'HttpResponses[5m]{deploymentId = "<deployment-ocid>", httpStatusCategory =~ "4xx|5xx"}.sum() > 0' \
  --destinations '["<email-topic-ocid>"]' --is-enabled true
```

The route is public, so requests from strangers count too. If they cause too many alarms, let only
the `notifications` [IP ranges of HCP Terraform](https://developer.hashicorp.com/terraform/cloud-docs/api-docs/ip-ranges)
reach the gateway with a
[network security group](https://docs.oracle.com/en-us/iaas/Content/APIGateway/Tasks/apigatewaycreatinggateway.htm). The
ranges can change: requests from a range that is missing never reach the gateway, and no alarm
shows it.
