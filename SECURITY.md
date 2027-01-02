# Security Policy

## Supported versions

Only the latest release receives security fixes.

## Reporting a vulnerability

Please report vulnerabilities privately through
[GitHub private vulnerability reporting](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/security/advisories/new).
Do not open a public issue for a suspected vulnerability.

You can expect an acknowledgement within 7 days. Once a fix is available it is
published as a new release, and the advisory is disclosed after that release.

## Security model

- **Trusted:** everyone who can publish to the OCI Notifications topic or invoke the function
  directly, HCP Terraform, and the ntfy server, which sees every message.
- **Protected:** a request through API Gateway is published only with a valid HCP Terraform
  signature. The ntfy topic, the ntfy token and the HMAC token are read from OCI Vault and
  never logged.
- **Forged alarms are not detected.** The relay does not check who sent a message to the OCI
  topic, so anyone who can publish there can fake an alarm, including its priority and link.
  Anyone who may write to the ntfy topic can also do that, and remove notifications from phones.
- **The text of a message comes from its source.** The relay does not check names or links in
  it, so treat an unexpected link as untrusted.
- **Replayed HCP Terraform requests are not detected.** A signed request that is sent again is
  published again.
- **Request floods are not limited by the relay.** Set a
  [rate limit](docs/deploy.md#limit-the-request-rate) in API Gateway.

## Verifying release images

Every release image is built by `.github/workflows/release.yml` on
GitHub-hosted runners and carries a build provenance attestation.
[Verify the release image](docs/deploy.md#verify-the-release-image) has the commands.
