# Deployment guide

The [quick start](../README.md#quick-start) covers the shortest path. This page adds
the details for each step.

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
Verify it, then copy the image by digest. The password for `docker login` is an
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
| Update counts, errata and package names in OSMH messages (optional) | `Allow dynamic-group <function-group> to read osmh-family in compartment id <osmh-compartment-ocid>` |
| HCP Terraform through API Gateway | `Allow dynamic-group <gateway-group> to use functions-family in compartment id <function-compartment-ocid>` |

The gateway's dynamic group uses the rule
`ALL {resource.type = 'apigateway', resource.id = '<gateway-ocid>'}`
([matching rules](https://docs.oracle.com/en-us/iaas/Content/Identity/dynamicgroups/Writing_Matching_Rules_to_Define_Dynamic_Groups.htm)).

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

### HCP Terraform

1. Store a random HMAC token as a Vault secret, set
   `HCP_TERRAFORM_NOTIFICATION_SECRET_NAME` to the secret's name, and add its
   `read secret-bundles` statement.
2. Create an API Gateway deployment with a `POST` route whose
   [back end is this function](https://docs.oracle.com/en-us/iaas/Content/APIGateway/Tasks/apigatewayusingfunctionsbackend.htm).
3. In HCP Terraform, add a
   [webhook notification](https://developer.hashicorp.com/terraform/cloud-docs/workspaces/settings/notifications)
   with the route's URL and the same token. The verification request arrives as
   `TEST NOTIFICATION · <target>`.

## Troubleshooting

The relay's log lines are in the application's
[function logs](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsexportingfunctionlogfiles.htm),
which you enable for the application. A changed policy or dynamic group can take
[15 minutes](https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsaccessingociresources.htm)
to have an effect.

The relay logs errors and warnings by default. With `LOG_LEVEL=DEBUG` it also logs each
published message with its title, but library debug logs stay off because they could
contain the ntfy topic.

| Log text or response | Meaning |
|---|---|
| `ntfy-relay handler error` | The message was not published. `stage` names the failing step, such as `load_env` (a missing key), `read_topic_secret` (Vault or IAM) or `publish_ntfy` (ntfy refused or was unreachable). See [Failed deliveries](messages.md#failed-deliveries). |
| `401` with `unauthorized` | The request came through API Gateway without a valid HCP Terraform signature. |
| `duplicate check failed; publishing anyway` | The relay could not read the topic, for example because the token may only write. The message was still sent. |
| `skipped redelivered notification` | The topic already had this message. |
| `failed to enrich OSMH notification` | The relay could not read the managed instance; check the `osmh-family` policy. The message was sent without update counts. |
