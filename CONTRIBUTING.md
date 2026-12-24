# Contributing

Thanks for helping improve the relay. This project is maintained by one person,
so small, focused changes are the easiest to review.

## Reporting bugs and requesting features

- Open a [GitHub issue](https://github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/issues)
  for bugs and enhancement requests. Include the notification source (OCI Alarm,
  OSMH, Cloud Guard, HCP Terraform or Alertmanager), what you expected, and what
  ntfy showed. Remove topics, tokens and other private values from payloads.
- Report suspected vulnerabilities privately as described in
  [SECURITY.md](SECURITY.md), not in a public issue.

Issues and pull requests are the public record of discussion and decisions.

## Making a change

1. Fork the repository and create a branch from `main`.
2. Make one focused change per pull request.
3. Add or update tests (see [Testing policy](#testing-policy)) and update
   `README.md` when behavior, configuration or the message layout changes.
4. Open a pull request against `main` that says why the change is needed and
   what it changes.

For a pull request from outside, a maintainer first approves the CI run and
requests the automated review, so both can take a while to start.

A pull request is merged when:

- CI passes: unit tests, the container smoke test on `linux/amd64` and
  `linux/arm64`, and CodeQL analysis;
- automated code review has no unresolved findings;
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
- Never log or return secret values (ntfy topic, tokens, access credentials);
  log only redacted text or booleans.
- GitHub Actions are pinned to full commit SHAs, and container base images to
  digests.

## Testing policy

Every new feature and every bug fix must add or update tests in
`test_func.py` that exercise the new behavior. Run them before opening a pull
request:

```bash
python3 -m pip install --require-hashes -r requirements.txt  # in a virtual environment
python3 -m unittest discover -s . -p 'test_func.py' -v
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
