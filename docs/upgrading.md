# Upgrading

## Update a deployed function

1. Read the [release notes](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/releases)
   of every version in between, and the section below when you move from 1.x.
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
