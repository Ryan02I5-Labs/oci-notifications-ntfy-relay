# Contributing

Thanks for helping improve the relay. This project is maintained by one person,
so small, focused changes are the easiest to review.

## Reporting bugs and requesting features

- Open a [GitHub issue](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/issues)
  for bugs and enhancement requests. For a bug, include the relay version, the
  notification source (OCI Alarm, OSMH, Cloud Guard or HCP Terraform), what you
  expected, and what ntfy showed. Remove topics, tokens and other private values from payloads.
- Report suspected vulnerabilities privately as described in
  [SECURITY.md](SECURITY.md), not in a public issue.

Issues and pull requests are the public record of discussion and decisions.

## Making a change

1. Fork the repository and create a branch from `main`.
2. Make one focused change per pull request.
3. Add or update tests (see [Testing policy](#testing-policy)) and update
   `README.md` or `docs/` when behavior, configuration or the message layout changes.
4. Open a pull request against `main` that says why the change is needed and
   what it changes. Its title becomes the commit message on `main`, so write it as a
   [Conventional Commit](https://www.conventionalcommits.org/en/v1.0.0/), such as
   `fix: keep the alarm link on updates`.

For a pull request from outside, a maintainer first approves the CI run and
requests the automated review, so both can take a while to start.

A pull request is merged when:

- CI passes: the Go checks, the tests of the image with a real ntfy server on `linux/amd64`
  and `linux/arm64`, the workflow audit, and CodeQL analysis;
- automated code review has no unresolved P0 or P1 findings (it labels each finding
  P0, P1 or P2, from most to least severe; a P2 alone does not hold back a merge);
- review conversations are resolved.

Maintainers then add it to GitHub's merge queue ("Merge when ready"). The
queue runs the required checks on the latest `main` and squash-merges it, so a
pull request that is behind `main` does not need to be updated.

Publishing a release waits for a maintainer to approve the `release`
environment.

## Requirements for acceptable contributions

- Go, standard library first. A new dependency needs a reason in the pull request, and
  `go mod tidy` must leave `go.mod` and `go.sum` unchanged.
- The code passes `mise exec -- golangci-lint run --build-tags image`;
  [mise](https://mise.jdx.dev/) installs the pinned version.
- Follow the existing style: small functions, and a link to the upstream documentation for any
  payload field or API behavior the code relies on.
- Never log or return secret values (ntfy topic, tokens, access credentials);
  log only redacted text or booleans.
- GitHub Actions are pinned to full commit SHAs, and container base images to
  digests.

## Adding a notification source

For a source that OCI Notifications delivers:

1. Add a formatter to `internal/event`, as in `cloudguard.go`, and call it from `FromOCI` in
   `oci.go`, before the check for other OCI events. The formatter sets the title, the text and
   the level, which decides the tag and the priority. `FromOCI` sets `Source`, which the logs show.
2. If messages of the source can be delivered twice, check that `SequenceID` finds its identity.
3. Add the relay's own words with their `zh-Hans` translation to `translations.go`. If the code
   translates a value that is not a literal, list its values in `translations_test.go`.
4. If the message needs data from an OCI API, read it in `internal/ociapi`, add it to the `OCI`
   interface and `FromOCI` in `internal/relay`, and let the contract cases answer the call
   (`contractCase` and `network.RoundTrip` in `contract_test.go`, and the fields in
   [their description](testdata/contract/README.md)). Add the policy to
   [IAM policies](docs/deploy.md#iam-policies).
5. Add contract cases, and update the tables in `README.md` and `docs/messages.md` and
   [Connect the sources](docs/deploy.md#connect-the-sources).

A source that calls through API Gateway also needs its own authentication. Every such request is
treated as an HCP Terraform notification (`handle` in `cmd/oci-notifications-ntfy-relay/main.go`),
and one without that signature gets `401`.

## Testing policy

Every new feature and every bug fix must add or update tests that exercise the
new behavior. What a request leads to (the calls to ntfy and the result) goes in
a [contract case](testdata/contract/README.md); internals go in a `_test.go` file next to the
code. Run the tests before opening a pull request:

```bash
go test ./...
```

CI also calls the image with a real ntfy server behind it. To run these tests on Linux,
where they need Docker and
[permission to listen on port 443](https://docs.kernel.org/networking/ip-sysctl.html):

```bash
docker build --tag go-function .
docker build --file test/image/ntfy.Dockerfile --tag ntfy-server test/image
sudo sysctl --write net.ipv4.ip_unprivileged_port_start=443
go test -tags image -count=1 ./test/image
```

## Releases

Releases follow [Semantic Versioning](https://semver.org/) and are tagged
`vX.Y.Z`. Each GitHub Release has release notes that summarize user-visible
changes and name any security fix.

The version number covers what a deployment depends on:

- configuration keys and their meaning,
- the routes and how each one authenticates,
- the priority and tag of a message, and the OCI permissions the function needs.

A breaking change to any of these is a major version. The wording and layout of
messages and logs are not covered and can change in a minor version.

A release candidate is a GitHub pre-release tagged `vX.Y.Z-rc.N`. The final version is a new
release with its own tag, because the tag of a published release cannot change.

Merging a dependency update does not publish it. A security update that affects
the image is released as a patch version soon after it is merged.
