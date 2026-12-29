# Contract cases

Each JSON file describes one request to the relay, the calls it must make to
ntfy and the result. `test_contract.py` runs them against `func.py`, and the
tests in `internal/event` compare the published message.

| Field | Meaning |
|---|---|
| `why` | The rule that the case protects. |
| `env` | Settings that differ from the defaults `NTFY_LANGUAGE=en` and `TZ=UTC`. |
| `payload` or `body` | The request body, as JSON or as exact text. Use `body` where the bytes matter, such as for a signature. |
| `gateway` | Present when the request comes through API Gateway; `headers` are the caller's headers, in lowercase. |
| `ntfy` | Every expected call to ntfy, in order, each with the `reply` it gets. A missing, extra or different call fails the case. |
| `osmh` | The same for calls to the OS Management Hub API, with paths below its version prefix. |
| `result` | `ok`, `unauthorized` or `failed`. |

The secrets are `example-topic`, `example-token` and `example-hcp-key`. The
runner also checks that calls carry the token and that no secret is logged.

Build cases from the fields in the vendor's documentation, with invented values.
Never paste a real notification.
