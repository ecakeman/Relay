#!/usr/bin/env python3
"""Exercise the running Compose stack through its public HTTP APIs using the local mock upstreams."""

import argparse
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime
from decimal import Decimal, ROUND_HALF_UP
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import Request, urlopen
import uuid


ROOT = Path(__file__).resolve().parents[1]


class CheckFailed(Exception):
    pass


def check(condition, message):
    if not condition:
        raise CheckFailed(message)


def settings():
    path = ROOT / ".env"
    result = {}
    if path.is_file():
        for line in path.read_text(encoding="utf-8-sig").splitlines():
            line = line.strip()
            if line and not line.startswith("#") and "=" in line:
                key, val = line.split("=", 1)
                val = val.strip()
                if len(val) >= 2 and val[0] == val[-1] and val[0] in ("'", '"'):
                    val = val[1:-1]
                result[key.strip()] = val
    return {**result, **os.environ}


@dataclass
class Reply:
    status: int
    headers: object
    body: bytes

    def value(self):
        try:
            return json.loads(self.body, parse_float=Decimal)
        except (ValueError, UnicodeError) as exc:
            raise CheckFailed("Expected JSON in an HTTP response") from exc


class API:
    def __init__(self, base):
        self.base = base.rstrip("/")

    def http(self, path, token=None, *, method="GET", data=None, expected=(200,)):
        headers = {"Accept": "application/json"}
        if token:
            headers["Authorization"] = "Bearer " + token
        payload = None
        if data is not None:
            headers["Content-Type"] = "application/json"
            payload = json.dumps(data).encode()
        req = Request(self.base + path, data=payload, headers=headers, method=method)
        try:
            resp = urlopen(req, timeout=45)
        except HTTPError as err:
            resp = err
        with resp:
            result = Reply(resp.status, resp.headers, resp.read())
        if result.status not in expected:
            # An API error may echo input. Keep response bodies and all credentials out of logs.
            raise CheckFailed(f"{method} {path.split('?')[0]} returned HTTP {result.status}, expected {expected}")
        return result

    def get(self, path, token):
        return self.http(path, token).value()

    def post(self, path, token=None, data=None, expected=(200,)):
        return self.http(path, token, method="POST", data=data, expected=expected).value()


def wait_for(label, fn, timeout=100):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        try:
            result = fn()
            if result:
                return result
        except (CheckFailed, URLError, TimeoutError, OSError) as err:
            last = type(err).__name__
        time.sleep(0.65)
    raise CheckFailed(f"Timed out waiting for {label}" + (f" ({last})" if last else ""))


def new_user(api):
    email = f"relay-acceptance-{uuid.uuid4().hex}@example.test"
    credentials = {"email": email, "password": secrets.token_urlsafe(30)}
    signed = api.post("/api/auth/register", data=credentials, expected=(200, 201))
    logged = api.post("/api/auth/login", data=credentials)
    check(logged["user"]["id"] == signed["user"]["id"], "Registration and login user IDs differ")
    return logged


def new_key(api, session, name):
    key = api.post("/api/keys", session, {"name": name, "projectId": "e2e"}, expected=(200, 201))
    check(bool(key.get("secret")), "New key did not issue a one-time secret")
    wait_key(api, session, key["id"])
    return key


def wait_key(api, session, key_id):
    def synced():
        keys = api.get("/api/keys", session)["items"]
        check(all("secret" not in key and "keyHash" not in key for key in keys), "Key list exposes secret material")
        return any(key["id"] == key_id and key["synced"] for key in keys)
    wait_for("gateway key sync", synced)


@dataclass
class Case:
    model: str
    prompt: str
    stream: bool = False
    metering: str = "REPORTED"
    http: int = 200
    connection_refused: bool = False


def send_chat(api, secret, case):
    payload = {"model": case.model, "messages": [{"role": "user", "content": case.prompt}], "stream": case.stream}
    if case.stream:
        payload["stream_options"] = {"include_usage": True}
    result = api.http("/v1/chat/completions", secret, method="POST", data=payload, expected=(case.http,))
    request_id = result.headers.get("X-Request-ID")
    check(request_id is not None, "Gateway omitted X-Request-ID")
    uuid.UUID(request_id)
    if case.http != 200:
        check("error" in result.value(), "Gateway failure did not return an API error")
        return request_id
    if case.stream:
        check("text/event-stream" in result.headers.get("Content-Type", ""), "Expected SSE headers")
        frames = [line[5:].strip() for line in result.body.decode().splitlines() if line.startswith("data:")]
        check(bool(frames) and frames[-1] == "[DONE]", "SSE did not terminate normally")
        events = [json.loads(frame) for frame in frames[:-1]]
        check(all(event.get("model") == case.model for event in events), "Stream leaked upstream model instead of alias")
        rendered = "".join(choice.get("delta", {}).get("content", "") or "" for event in events for choice in event.get("choices", []))
    else:
        value = result.value()
        check(value["model"] == case.model, "Response model differs from requested alias")
        rendered = value["choices"][0]["message"]["content"]
    check(rendered == "Echo: " + case.prompt, "Mock response content did not survive protocol conversion")
    return request_id


def drain(api, admin, after=None):
    def caught_up():
        p = api.get("/api/admin/pipeline", admin)
        queues = p["queues"]
        if p["pendingOutbox"] or {q["queue"] for q in queues} != {"relay.usage.billing", "relay.usage.analytics"}:
            return None
        if any(q["ready"] != 0 or not q["lastSuccessAt"] or q["error"] for q in queues):
            return None
        progress = {q["queue"]: datetime.fromisoformat(q["lastSuccessAt"].replace('Z', '+00:00')) for q in queues}
        if after and any(when <= after[name] for name, when in progress.items()):
            return None
        return progress
    return wait_for("published outbox and both consumer commits", caught_up, timeout=120)


def keyed(items):
    return {v["requestId"]: v for v in items}


def reconcile(api, token, user_id, key_id, cases, start_balance):
    def received():
        events = api.get("/api/usage?size=100", token)
        settled = api.get("/api/settlements?size=100", token)
        stats = api.get("/api/statistics", token)
        if events["total"] == settled["total"] == stats["requestCount"] == len(cases):
            return keyed(events["items"]), keyed(settled["items"]), stats
        return None

    events, settlements, stats = wait_for("collector, billing and analytics for all test requests", received)
    check(set(events) == set(settlements) == set(cases), "Request IDs are missing or duplicated")
    ledger = api.get("/api/ledger?size=100", token)["items"]
    usage_rows = [row for row in ledger if row["kind"] == "USAGE"]
    ledger_by_id = keyed(usage_rows)
    check(len(ledger_by_id) == len(usage_rows), "Duplicate charge in credit ledger")
    charged = Decimal(0)
    total_input = total_output = accounted = 0
    for ident, case in cases.items():
        event, entry = events[ident], settlements[ident]
        label = f"{case.model}, {case.metering}, HTTP {case.http}"
        check(event["userId"] == user_id and event["keyId"] == key_id and event["projectId"] == "e2e", "Incorrect usage ownership")
        check(event["model"] == case.model and event["usageStatus"] == case.metering and event["httpStatus"] == case.http, f"Incorrect event for {label}")
        check(event["status"] == ("SUCCESS" if case.http == 200 else "FAILED"), f"Incorrect request status for {label}")
        attempts = event["attempts"]
        metering_fields = ("inputTokens", "outputTokens", "totalTokens", "upstreamCost")
        if case.connection_refused:
            check([(a["provider"], a["httpStatus"]) for a in attempts] == [("openai", 502), ("anthropic", 200)], "Connection-refused attempt trail is incorrect")
            first, second = attempts
            check(first["error"] and first["usageStatus"] == "MISSING" and all(first[k] is None for k in metering_fields), "Incorrect evidence for connection refusal")
            check(event["provider"] == "anthropic" and all(second[k] == event[k] for k in (*metering_fields, "usageStatus")), "Fallback usage differs from the successful attempt")
        else:
            want = "openai" if case.model == "relay-chat" else "anthropic"
            check(event["provider"] == want and [(a["provider"], a["httpStatus"]) for a in attempts] == [(want, case.http)], f"Wrong attempt trail for {label}")
            if case.http == 503:
                check(attempts[0]["error"] and attempts[0]["usageStatus"] == "MISSING", "Missing upstream 503 evidence")
                check(all(row[k] is None for row in (attempts[0], event) for k in metering_fields), "Complete 503 acquired token or cost evidence")
        if case.metering != "REPORTED":
            check(entry["status"] == "NEEDS_REVIEW" and ident not in ledger_by_id, "Unconfirmed usage generated a charge")
            if case.metering == "MISSING":
                check(all(event[k] is None for k in ("inputTokens", "outputTokens", "totalTokens")), "Missing usage was coerced to zero")
            else:
                check(event["totalTokens"] is not None and event["inputTokens"] is None and event["outputTokens"] is None, "Partial profile lost the total or invented a split")
            continue
        accounted += 1
        if case.prompt == "[fixture:zero]":
            check(event["inputTokens"] == event["outputTokens"] == event["totalTokens"] == 0, "Reported zero not preserved")
            check(entry["status"] == "NO_CHARGE" and ident not in ledger_by_id, "Reported zero generated a charge")
            continue
        expect_in, expect_out = len(case.prompt), len("Echo: " + case.prompt)
        check((event["inputTokens"], event["outputTokens"], event["totalTokens"]) == (expect_in, expect_out, expect_in + expect_out), "Wrong mock token counts")
        amount = ((Decimal(entry["inputPrice"]) * expect_in + Decimal(entry["outputPrice"]) * expect_out) / 1000).quantize(Decimal("0.000001"), rounding=ROUND_HALF_UP)
        check(entry["priceId"] and entry["status"] == "SETTLED" and entry["amount"] == amount, "Price snapshot could not reproduce settlement")
        check(ident in ledger_by_id and ledger_by_id[ident]["amount"] == -amount, "Ledger disagrees with the settlement")
        charged += amount
        total_input += expect_in
        total_output += expect_out
    check(api.get("/api/account", token)["balance"] == start_balance - charged, "Balance does not reconcile")
    bills = api.get("/api/bills", token)["items"]
    check(sum(row["amount"] for row in bills) == charged and sum(row["requestCount"] for row in bills) == accounted, "Bill differs from the settlement total")
    for report in (stats, api.get(f"/api/keys/{key_id}/statistics", token)):
        check(report["requestCount"] == len(cases) and report["totalCost"] == charged, "Usage statistics count or amount differs")
        check((report["inputTokens"], report["outputTokens"], report["totalTokens"]) == (total_input, total_output, total_input + total_output), "Statistics token mismatch")
        check(report["missingCount"] == sum(c.metering == "MISSING" for c in cases.values()) and report["partialCount"] == sum(c.metering == "PARTIAL" for c in cases.values()), "Quality counters differ")
    return charged


def standard(api, admin):
    user, other = new_user(api), new_user(api)
    token, owner = user["token"], user["user"]["id"]
    key = new_key(api, token, "normal-and-streaming")
    models = {m["gatewayAlias"] for m in api.get("/api/models", token)["items"]}
    check({"relay-chat", "relay-messages"} <= models, "Required gateway model aliases are missing")
    initial = api.get("/api/account", token)["balance"]
    api.post(f"/api/admin/users/{owner}/credits", admin, {"amount": "1.234567", "reason": "E2E ledger reconciliation"})
    start_balance = api.get("/api/account", token)["balance"]
    check(start_balance == initial + Decimal("1.234567"), "Admin adjustment did not change balance by the expected amount")
    cases = [Case("relay-chat", "ping"), Case("relay-chat", "stream", True), Case("relay-messages", "messages"),
             Case("relay-messages", "stream messages", True), Case("relay-chat", "[fixture:primary-503]", metering="MISSING", http=503),
             Case("relay-chat", "[fixture:missing]", True, "MISSING"), Case("relay-chat", "[fixture:partial]", True, "PARTIAL"),
             Case("relay-messages", "[fixture:zero]", False), Case("relay-messages", "[fixture:error]", metering="MISSING", http=503)]
    calls = {send_chat(api, key["secret"], case): case for case in cases}
    check(len(calls) == len(cases), "Multiple HTTP calls shared a request ID")
    charged = reconcile(api, token, owner, key["id"], calls, start_balance)
    ident = next(iter(calls))
    foreign = other["token"]
    check(api.get(f"/api/usage?userId={owner}&requestId={ident}", foreign)["total"] == 0, "Other user can see invocation")
    check(api.get(f"/api/settlements?userId={owner}", foreign)["total"] == 0 and api.get("/api/bills", foreign)["total"] == 0, "Other user can see charges")
    api.http(f"/api/keys/{key['id']}/statistics", foreign, expected=(404,))
    api.http(f"/api/keys/{key['id']}/disable", foreign, method="POST", expected=(404,))
    api.http("/api/admin/pipeline", foreign, expected=(403,))
    before_replay = drain(api, admin)
    api.post(f"/api/admin/usage/{ident}/replay", admin, expected=(202,))
    drain(api, admin, after=before_replay)
    check(reconcile(api, token, owner, key["id"], calls, start_balance) == charged, "Replay changed total")
    print(f"PASS {len(calls)} logical requests, both providers/consumers, SSE, single-attempt upstream 503s, usage quality, isolation, ledger/bills, replay. Credits charged {charged:.6f}.", flush=True)


def check_connect_fallback(api):
    user = new_user(api)
    token = user["token"]
    key = new_key(api, token, "connect-refused")
    balance = api.get("/api/account", token)["balance"]
    case = Case("relay-chat", "ping", connection_refused=True)
    request_id = send_chat(api, key["secret"], case)
    charged = reconcile(api, token, user["user"]["id"], key["id"], {request_id: case}, balance)
    print(f"PASS {request_id}: connection refused before dispatch, Anthropic succeeded, one ledger charge of {charged:.6f} Credits.", flush=True)


def compose(*args, output=False):
    cmd = ["docker", "compose", "--project-directory", str(ROOT), "-f", str(ROOT / "compose.yaml"), *args]
    result = subprocess.run(cmd, cwd=ROOT, check=False, capture_output=True, text=True, timeout=150)
    if result.returncode:
        raise CheckFailed(f"docker compose {' '.join(args)} failed with exit {result.returncode}")
    return result.stdout.strip() if output else None


@contextmanager
def service_stopped(service):
    check(bool(compose("ps", "--status", "running", "-q", service, output=True)), f"Compose service {service} must already be running")
    print(f"Recovery test stopping Relay service {service}", flush=True)
    try:
        compose("stop", service)
        yield
    finally:
        compose("start", service)
        print(f"Recovery test restarted Relay service {service}", flush=True)


def recovery(api, admin):
    user = new_user(api)
    session = user["token"]
    first, second = new_key(api, session, "disable-offline"), new_key(api, session, "rotate-offline")
    balance = api.get("/api/account", session)["balance"]
    case = Case("relay-chat", "platform offline")
    with service_stopped("platform"):
        request_id = send_chat(api, first["secret"], case)
    wait_for("platform restarted", lambda: api.get("/api/me", session).get("id") == user["user"]["id"], timeout=180)
    reconcile(api, session, user["user"]["id"], first["id"], {request_id: case}, balance)
    with service_stopped("gateway"):
        disabled = api.post(f"/api/keys/{first['id']}/disable", session)
        rotated = api.post(f"/api/keys/{second['id']}/rotate", session)
        check(not disabled["synced"] and not rotated["synced"] and bool(rotated.get("secret")), "Offline key changes did not enter pending sync")
    wait_key(api, session, first["id"])
    wait_key(api, session, second["id"])
    for revoked in (first["secret"], second["secret"]):
        api.http("/v1/chat/completions", revoked, method="POST", data={"model": "relay-chat", "messages": [{"role": "user", "content": "revoked"}]}, expected=(401,))
    new_id = send_chat(api, rotated["secret"], Case("relay-chat", "rotated after restart"))
    wait_for("rotated key invocation settlement", lambda: any(r["status"] == "SETTLED" for r in api.get("/api/settlements?requestId=" + new_id, session)["items"]))
    drain(api, admin)
    print("PASS platform downtime backlog, gateway restart, offline disable/rotation, old credentials rejected and new credential settled.", flush=True)

    def settlement(request_id):
        entries = api.get('/api/settlements?requestId=' + request_id, session)['items']
        return entries[0] if entries else None

    with service_stopped('redis'):
        rejected_id = send_chat(api, rotated['secret'], Case('relay-chat', 'redis offline', http=503))
        rejected = wait_for('pre-dispatch rejection collected and settled', lambda: settlement(rejected_id))
        check(rejected['status'] == 'NO_CHARGE' and rejected['amount'] == 0, 'Redis rejection was billed')
        event = api.get('/api/usage?requestId=' + rejected_id, session)['items'][0]
        check(not event['attempts'] and event.get('rejectionReason') == 'RATE_LIMIT_UNAVAILABLE',
              'Missing evidence of pre-dispatch Redis failure')
    wait_for('gateway ready after Redis restart', lambda: 'healthy' == compose_service_health('gateway'))
    with service_stopped('rabbitmq'):
        backlog_id = send_chat(api, rotated['secret'], Case('relay-chat', 'broker offline'))
        wait_for('usage collected while broker offline', lambda: api.get('/api/usage?requestId=' + backlog_id, session)['items'])
        check(settlement(backlog_id) is None, 'Broker-offline request was already settled')
        snapshot = api.get('/api/admin/pipeline', admin)
        check(snapshot['pendingOutbox'] > 0 and all(q['ready'] is None and q['error'] for q in snapshot['queues']),
              'Outbox or unavailable queue state was incorrectly reported')
    processed = wait_for('billing catches up after broker restart', lambda: settlement(backlog_id), timeout=180)
    check(processed['status'] == 'SETTLED', 'Backlogged request was not billed')
    wait_for('analytics catches up after broker restart',
             lambda: api.get('/api/statistics?requestId=' + backlog_id, session)['requestCount'] == 1)
    drain(api, admin)
    check(sum(row.get('requestId') == backlog_id for row in api.get('/api/ledger?size=100', session)['items']) == 1,
          'Recovered request has incorrect number of ledger entries')
    print('PASS Redis outage returns 503 with zero charge; broker outage retains the event and posts one charge after recovery.', flush=True)


def compose_service_health(service):
    return compose('ps', '--format', '{{.Health}}', service, output=True)


def main():
    cfg = settings()
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default=cfg.get("RELAY_BASE_URL", "http://127.0.0.1:" + cfg.get("RELAY_PORT", "18740")))
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--recovery", action="store_true", help="Exercise local platform, gateway, Redis and RabbitMQ outages in sequence")
    modes.add_argument("--check-connect-fallback", action="store_true", help="Check one request with OpenAI configured at a closed local port and Anthropic at the local mock")
    args = parser.parse_args()
    check(cfg.get("ADMIN_EMAIL") and cfg.get("ADMIN_PASSWORD"), "Set ADMIN_EMAIL/ADMIN_PASSWORD or initialize the project .env")
    for name in ("OPENAI_BASE_URL", "ANTHROPIC_BASE_URL"):
        check(urlsplit(cfg.get(name, "http://mock:8090")).hostname in ("mock", "127.0.0.1", "localhost", "::1"), "E2E tests require the local deterministic mock upstreams")
    api = API(args.base_url)
    if args.check_connect_fallback:
        check_connect_fallback(api)
        return
    if args.recovery:
        entry = urlsplit(api.base)
        check(entry.hostname in ('127.0.0.1', 'localhost', '::1'), 'Recovery needs the local Compose project')
        published = compose('port', 'frontend', '80', output=True).splitlines()
        selected_port = entry.port or (443 if entry.scheme == 'https' else 80)
        check(any(urlsplit('//' + binding).port == selected_port for binding in published),
              'Recovery URL differs from the selected Compose project. Check COMPOSE_PROJECT_NAME and --base-url.')
    admin = api.post("/api/auth/login", data={"email": cfg["ADMIN_EMAIL"], "password": cfg["ADMIN_PASSWORD"]})["token"]
    standard(api, admin)
    if args.recovery:
        recovery(api, admin)


if __name__ == "__main__":
    try:
        main()
    except (CheckFailed, URLError, TimeoutError, OSError, KeyError, ValueError, subprocess.SubprocessError) as exc:
        print(f"FAIL {exc}", file=sys.stderr)
        sys.exit(1)
