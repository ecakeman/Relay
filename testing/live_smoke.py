"""Opt-in smoke for the supplied site. Reads a key from a prompt or stdin."""

import argparse
import getpass
import json
import sys
import urllib.error
import urllib.request

from harness import ROOT, Http, Stack, wait


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


ORIGIN = "https://sub.omniai.cc/v1"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--via-relay",
        action="store_true",
        help="exercise current Relay images in a fresh RAM-backed Compose stack",
    )
    args = parser.parse_args()
    token = getpass.getpass("Upstream test key: ") if sys.stdin.isatty() else sys.stdin.readline().strip()
    if not token:
        raise SystemExit("A test credential is required")
    client = urllib.request.build_opener(NoRedirect())

    def call(path, body=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(
            ORIGIN + path,
            data=data,
            headers={
                "Authorization": "Bearer " + token,
                "Content-Type": "application/json",
                "User-Agent": "Relay-compatibility-test/1.0",
            },
        )
        try:
            with client.open(req, timeout=120) as response:
                return json.load(response)
        except urllib.error.HTTPError as err:
            raise SystemExit(f"{path} HTTP {err.code}") from None

    models = {model["id"] for model in call("/models")["data"]}
    print(f"Catalog HTTP 200, {len(models)} models", flush=True)
    preferred = ("gpt-5.4-nano", "gpt-4o-mini", "gpt-5.4-mini", "gpt-5-mini", "gpt-6.1-sol", "gpt-5.4")
    model = next((name for name in preferred if name in models), None)
    if not model:
        raise SystemExit("Catalog has none of the supported smoke-test models")
    if args.via_relay:
        return model_through_relay(token, model)
    response = call(
        "/responses", {"model": model, "input": "Reply with OK.", "max_output_tokens": 64, "store": False}
    )
    usage = response.get("usage") or {}
    print(
        f"Responses HTTP 200, model={model}, status={response.get('status')}, "
        f"input_tokens={usage.get('input_tokens')}, output_tokens={usage.get('output_tokens')}"
    )
    if response.get("error") or response.get("status") != "completed":
        raise SystemExit("The site returned a non-completed model result")


def model_through_relay(credential, upstream_model):
    stack = Stack()
    stack.command.extend(["-f", str(ROOT / "compose.yaml"), "-f", str(ROOT / "testing/live-memory.yaml")])
    try:
        stack.compose("up", "-d", "--no-build", "frontend")
        web = Http(stack.url("frontend", 80))
        wait("control plane", lambda: web.raw("/api/health", expected=range(200, 600))[2] == 200, 120)
        gateway = Http(stack.url("gateway", 8081))
        wait(
            "initial live gateway configuration",
            lambda: gateway.raw("/readyz", expected=(200, 503))[2] == 200,
        )
        web.json(
            "/api/auth/login",
            "POST",
            {"email": stack.config["BOOTSTRAP_EMAIL"], "password": stack.config["BOOTSTRAP_PASSWORD"]},
        )
        pool = web.json(
            "/api/pools", "POST", {"name": "live-smoke", "base_url": ORIGIN, "headers": {}, "enabled": True}
        )
        web.json(
            "/api/accounts",
            "POST",
            {"pool_id": pool["id"], "name": "smoke", "credential": credential, "max_concurrency": 1},
        )
        model = web.json("/api/models", "POST", {"name": "live-test", "enabled": True})
        web.json(
            "/api/mappings",
            "POST",
            {
                "pool_id": pool["id"],
                "model_id": model["id"],
                "upstream_model": upstream_model,
                "protocol": "responses",
                "capabilities": [],
                "enabled": True,
            },
        )
        key = web.json("/api/keys", "POST", {"name": "live-check"})

        def applied():
            cfg = web.json("/api/config/status")
            return any(i["status"] == "applied" and i["version"] == cfg["version"] for i in cfg["instances"])

        wait("live configuration ACK", applied)
        body, headers, code = web.raw(
            "/v1/responses",
            "POST",
            {"model": "live-test", "input": "Reply with OK.", "max_output_tokens": 64, "store": False},
            {"Authorization": "Bearer " + key["token"]},
            expected=range(200, 600),
            timeout=150,
        )
        rid = headers["X-Relay-Request-Id"]

        def record():
            raw, _, status = web.raw("/api/requests/" + rid, expected=(200, 404))
            return json.loads(raw) if status == 200 else None

        saved = wait("live model request persisted through Kafka", record)
        print(
            f"Via Relay model={upstream_model}, client HTTP={code}, upstream HTTP={saved['upstream_status']}, "
            f"outcome={saved['status']}, usage={saved['usage_source']}, input={saved['input_tokens']}, output={saved['output_tokens']}"
        )
        if code != 200 or saved["status"] != "succeeded" or json.loads(body).get("status") != "completed":
            raise SystemExit("Live inference did not complete; the observed outcome is printed above")
    finally:
        stack.close()


if __name__ == "__main__":
    main()
