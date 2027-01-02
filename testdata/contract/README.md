# Contract cases

Each JSON file describes one request to the relay, the calls it must make to
ntfy and the result. `internal/relay/contract_test.go` runs all of them, and
`test/image` uses some to call the function's image.

| Field | Meaning |
|---|---|
| `why` | The rule that the case protects. |
| `env` | Settings that differ from the defaults `NTFY_LANGUAGE=en` and `TZ=UTC`. |
| `payload` or `body` | The request body, as JSON or as exact text. Use `body` where the bytes matter, such as for a signature. |
| `gateway` | Present when the request comes through API Gateway; `headers` are the caller's headers, in lowercase. |
| `ntfy` | Every expected call to ntfy, in order, each with the `reply` it gets. A missing, extra or different call fails the case. |
| `osmh` | The same for calls to the OS Management Hub API, with paths below its version prefix. |
| `result` | `ok`, `unauthorized` or `failed`. |

A `reply` has a `status` and either no body, one object in `json`, or one object
per line in `messages`.

The test differs from the listed calls in two ways:

- The relay adds a random `sequence_id` to a message that has none. Where a case
  lists no `sequence_id`, the test checks that there is one and leaves it out of
  the comparison.
- The relay needs ntfy's confirmation. Where the reply to a message is a 200
  without a body, the test answers with a published message.

The secrets are `example-topic`, `example-token` and `example-hcp-key`. The
test also checks that calls carry the token and that no secret is logged.

Build cases from the fields in the vendor's documentation, with invented values.
Most cases have only the fields that their rule needs. For each source, at least one case has
every field of a vendor example (for HCP Terraform, a workspace notification), so that the test
also reads a message of the real size.
Never paste a real notification.
