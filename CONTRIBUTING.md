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

- CI passes: the image build with its unit tests on `linux/amd64` and
  `linux/arm64`, the Go checks, the test of the Go image with an ntfy server, the
  security check of the workflows, and CodeQL analysis;
- automated code review has no unresolved P0 or P1 findings (it labels each finding
  P0, P1 or P2, from most to least severe; a P2 alone does not hold back a merge);
- review conversations are resolved.

Maintainers then add it to GitHub's merge queue ("Merge when ready"). The
queue runs the required checks on the latest `main` and squash-merges it, so a
pull request that is behind `main` does not need to be updated.

Publishing a release waits for a maintainer to approve the `release`
environment.

## Requirements for acceptable contributions

- Python 3.12, standard library first. A new dependency needs a reason in the
  pull request and must be pinned in `requirements.in`. `requirements.txt` is
  generated from it and locks every package with its hashes; regenerate it on
  Linux with Python 3.12 and [pip-tools](https://pip-tools.pypa.io/):
  `pip-compile --generate-hashes --strip-extras requirements.in`.
- Follow the existing style in `func.py`: small functions, type hints, and a
  link to the upstream documentation for any payload field or API behavior the
  code relies on.
- The Go code in `cmd/` and `internal/` is not part of a release: the published image
  runs `func.py`. It uses the standard library first and passes
  `golangci-lint run`; [mise](https://mise.jdx.dev/) installs the pinned version.
- Never log or return secret values (ntfy topic, tokens, access credentials);
  log only redacted text or booleans.
- GitHub Actions are pinned to full commit SHAs, and container base images to
  digests.

## Testing policy

Every new feature and every bug fix must add or update tests that exercise the
new behavior. What a request leads to (the calls to ntfy and the result) goes in
a [contract case](testdata/contract/README.md); internals go in `test_func.py`.
Run both before opening a pull request, and the Go tests when you change
`internal/` or a contract case:

```bash
docker build --target test .
go test ./...
```

CI also calls the Go image with a real ntfy server behind it. To run these tests on Linux,
where they need Docker and
[permission to listen on port 443](https://docs.kernel.org/networking/ip-sysctl.html):

```bash
docker build --file go.Dockerfile --tag go-function .
docker build --file test/image/ntfy.Dockerfile --tag ntfy-server test/image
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

Merging a dependency update does not publish it. A security update that affects
the image is released as a patch version soon after it is merged.
