"""Run testdata/contract/*.json through the handler; the format is in testdata/contract/README.md."""

import base64
import io
import json
import os
import types
import unittest
from pathlib import Path
from unittest.mock import patch
from urllib.parse import parse_qsl, urlsplit

import requests

import func

CASES = Path(__file__).resolve().parent / "testdata" / "contract"
SECRETS = {"topic-name": "example-topic", "token-name": "example-token", "hcp-name": "example-hcp-key"}
ENVIRONMENT = {
    "HCP_TERRAFORM_NOTIFICATION_SECRET_NAME": "hcp-name",
    "NTFY_HOST": "ntfy.example.com",
    "NTFY_LANGUAGE": "en",
    "NTFY_TOKEN_SECRET_NAME": "token-name",
    "NTFY_TOPIC_SECRET_NAME": "topic-name",
    "OCI_VAULT_ID": "example-vault",
    "TZ": "UTC",
}
RESULTS = {200: "ok", 401: "unauthorized", 500: "failed"}
REQUIRED = {"why", "ntfy", "result"}
OPTIONAL = {"env", "gateway", "payload", "body"}


class FakeSecretsClient:
    def __init__(self, **_):
        pass

    def get_secret_bundle_by_name(self, secret_name, **_):
        content = base64.b64encode(SECRETS[secret_name].encode()).decode()
        bundle = types.SimpleNamespace(secret_bundle_content=types.SimpleNamespace(content=content))
        return types.SimpleNamespace(data=bundle)


class FakeNtfy:
    """Stands in for the network below requests, so its URL, status and redirect handling is real."""

    def __init__(self, exchanges):
        self.replies = [exchange["reply"] for exchange in exchanges]
        self.calls = []
        self.origins = set()

    def send(self, request, **_):
        url = urlsplit(request.url)
        self.origins.add((url.scheme, url.netloc, request.headers.get("Authorization")))
        call = {"call": f"{request.method} {url.path}"}
        if url.query:
            call["query"] = dict(parse_qsl(url.query))
        if request.body:
            call["json"] = json.loads(request.body)
        self.calls.append(call)
        # A call the case does not list still gets an answer; comparing the calls reports it.
        reply = self.replies[len(self.calls) - 1] if len(self.calls) <= len(self.replies) else {"status": 500}
        response = requests.Response()
        response.status_code = reply["status"]
        response.url = request.url
        response.request = request
        response.encoding = "utf-8"
        response.raw = io.BytesIO("\n".join(json.dumps(message) for message in reply.get("messages", [])).encode())
        return response


class ContractTests(unittest.TestCase):
    maxDiff = None

    def test_cases(self):
        paths = sorted(CASES.glob("*.json"))
        self.assertTrue(paths, "no contract cases found")
        for path in paths:
            with self.subTest(case=path.stem):
                self._run_case(json.loads(path.read_text(encoding="utf-8")))

    def _run_case(self, case):
        self.assertLessEqual(REQUIRED, set(case))
        self.assertLessEqual(set(case), REQUIRED | OPTIONAL)
        self.assertNotEqual("payload" in case, "body" in case, "a case has either payload or body")
        body = case["body"] if "body" in case else json.dumps(case["payload"])
        gateway = case.get("gateway")
        ctx = types.SimpleNamespace(
            HTTPHeaders=lambda: gateway["headers"] if gateway else {},
            RequestURL=lambda: "/webhooks/hcp-terraform" if gateway else None,
        )
        ntfy = FakeNtfy(case["ntfy"])
        with (
            patch.dict(os.environ, {**ENVIRONMENT, **case.get("env", {})}),
            patch.object(func.oci.auth.signers, "get_resource_principals_signer", return_value=object()),
            patch.object(func.oci.secrets, "SecretsClient", FakeSecretsClient),
            patch.object(func.response, "Response", lambda ctx, response_data, headers, status_code: status_code),
            patch.object(requests.adapters.HTTPAdapter, "send", lambda _, request, **kwargs: ntfy.send(request, **kwargs)),
            self.assertLogs("ntfy-relay", level="DEBUG") as logs,
        ):
            func.LOGGER.debug("assertLogs needs at least one record")
            # func reads both settings once, at import.
            with (
                patch.object(func, "DISPLAY_ZONE", func._display_zone()),
                patch.object(func, "MESSAGE_LANGUAGE", func._message_language()),
            ):
                status_code = func.handler(ctx, io.BytesIO(body.encode()))

        expected = [{key: value for key, value in exchange.items() if key != "reply"} for exchange in case["ntfy"]]
        self.assertEqual(ntfy.calls, expected)
        self.assertLessEqual(ntfy.origins, {("https", "ntfy.example.com", "Bearer example-token")})
        self.assertEqual(RESULTS[status_code], case["result"])
        for value in SECRETS.values():
            self.assertNotIn(value, "\n".join(logs.output))


if __name__ == "__main__":
    unittest.main()
