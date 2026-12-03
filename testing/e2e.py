"""Run real service integration in disposable volumes. Execute inside Linux/WSL."""

import argparse
import json
import os
import subprocess
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from threading import Barrier

from harness import ROOT, Http, Stack, wait


def passed(name):
    print("PASS", name, flush=True)


class RelayChecks:
    def __init__(self, stack):
        self.stack = stack
        self.web = stack.web
        self.config = self.stack.config

    def ack(self):
        def current():
            result = self.web.json("/api/config/status")
            target = result["version"]
            applied = {
                row["instance_id"]
                for row in result["instances"]
                if row["version"] == target and row["status"] == "applied"
            }
            return (
                target
                if applied == {"gateway-1", "gateway-2"} and result["published_version"] == target
                else None
            )

        return wait("matching ACKs from two independent gateways", current)

    def enrollment(self):
        self.admin = self.web.json(
            "/api/auth/login",
            "POST",
            {"email": self.config["BOOTSTRAP_EMAIL"], "password": self.config["BOOTSTRAP_PASSWORD"]},
        )
        guest = Http(self.web.base)
        guest.raw("/api/usage", expected=(401,))
        guest.raw("/api/invitations", "POST", {}, expected=(401,))
        password = uuid.uuid4().hex
        identity = {"email": "guest@example.test", "password": password}
        for fields in ({}, {"invite_code": ""}, {"invite_code": uuid.uuid4().hex}):
            guest.raw("/api/auth/register", "POST", {**identity, **fields}, expected=(400,))
        guest.raw("/api/auth/me", expected=(401,))
        assert self.web.json("/api/members")["total"] == 1

        invite = self.web.json("/api/invitations", "POST", {}, expected=(201,))
        assert set(invite) == {"id", "code", "created_at"} and invite["code"] and invite["created_at"]
        uuid.UUID(invite["id"])
        code = invite["code"]
        guest.raw(
            "/api/auth/register",
            "POST",
            {**identity, "email": self.admin["email"], "invite_code": code},
            expected=(409,),
        )
        barrier = Barrier(2)

        def register(email):
            client = Http(self.web.base)
            barrier.wait(timeout=10)
            data, _, status = client.raw(
                "/api/auth/register",
                "POST",
                {"email": email, "password": password, "invite_code": code},
                expected=(200, 400),
            )
            return status, client, email, json.loads(data)

        with ThreadPoolExecutor(max_workers=2) as workers:
            registrations = list(workers.map(register, ("first@example.test", "second@example.test")))
        winner, loser = sorted(registrations, key=lambda result: result[0])
        assert (winner[0], loser[0]) == (200, 400) and loser[3]["error"]["code"] == "invalid_invite"
        _, self.team, email, self.contributor = winner
        _, declined, declined_email, _ = loser
        declined.raw("/api/auth/me", expected=(401,))
        declined.raw(
            "/api/auth/login", "POST", {"email": declined_email, "password": password}, expected=(401,)
        )
        replay = guest.json("/api/auth/register", "POST", {**identity, "invite_code": code}, expected=(400,))
        assert replay["error"]["code"] == "invalid_invite"
        assert self.web.json("/api/members")["total"] == 2
        assert self.contributor["role"] == "member" and self.contributor["email"] == email
        assert self.team.json("/api/auth/me")["id"] == self.contributor["id"]
        self.team.raw("/api/auth/logout", "POST", expected=(204,))
        self.team.raw("/api/auth/me", expected=(401,))
        member = self.team.json("/api/auth/login", "POST", {"email": email, "password": password})
        assert member["id"] == self.contributor["id"]
        assert self.team.json("/api/accounts")["total"] == 0
        self.team.raw("/api/invitations", "POST", {}, expected=(403,))
        passed(
            "administrator-only invitations, atomic single use across concurrent registrations and login without contributions"
        )

    def setup(self):
        self.pool = self.web.json(
            "/api/pools",
            "POST",
            {
                "name": "Test Site",
                "base_url": "http://mock:8000/v1",
                "enabled": True,
                "headers": {"X-Fixture-Pool": "configured"},
            },
        )["id"]
        pools = self.team.json("/api/pools")
        assert {row["id"] for row in pools["items"]} == {self.pool}
        self.web.raw(
            "/api/pools/" + self.pool,
            "PATCH",
            {"headers": {"Authorization": "forbidden"}},
            expected=(400, 422),
        )
        contribution = {
            "name": "Primary",
            "pool_id": self.pool,
            "max_concurrency": 1,
        }
        self.team.raw("/api/accounts", "POST", contribution, expected=(400,))
        contribution["credential"] = "fixture-account-a"
        account = self.team.json("/api/accounts", "POST", contribution)
        assert account["owner_id"] == self.contributor["id"] and account["pool_id"] == self.pool
        self.account = account["id"]
        self.team.raw("/api/accounts", "POST", {**contribution, "name": "Duplicate"}, expected=(409,))
        assert self.team.json("/api/accounts?pool_id=" + self.pool)["total"] == 1
        model = self.web.json("/api/models", "POST", {"name": "team-model", "enabled": True})
        self.model = model["id"]
        self.web.raw("/api/models", "POST", {"name": " team-model "}, expected=(409,))
        for protocol in ("chat", "responses", "messages"):
            self.web.json(
                "/api/mappings",
                "POST",
                {
                    "pool_id": self.pool,
                    "model_id": self.model,
                    "protocol": protocol,
                    "upstream_model": "native-" + protocol,
                    "capabilities": ["tools", "stream", "stateful"],
                    "enabled": True,
                },
            )
        self.team.raw("/api/models", "POST", {"name": "not-allowed"}, expected=(403,))
        self.key = self.team.json("/api/keys", "POST", {"name": "Team test"})
        self.other_key = self.web.json("/api/keys", "POST", {"name": "Manager test"})
        assert self.key["token"] not in json.dumps(self.team.json("/api/keys"))
        assert "fixture-account-a" not in json.dumps(self.web.json("/api/accounts"))
        self.ack()
        models = self.stack.second.json("/v1/models", headers=self.headers())
        assert "team-model" in [m["id"] for m in models["data"]]
        self.stack.gate.raw("/v1/models", headers={"Authorization": "Bearer invalid"}, expected=(401,))
        passed(
            "member contributions, duplicate rejection, one-time keys, protected headers and two configuration ACKs"
        )

    def headers(self, key=None):
        return {"Authorization": "Bearer " + (key or self.key)["token"]}

    def payload(self, marker="hi", stream=False):
        return {"model": "team-model", "messages": [{"role": "user", "content": marker}], "stream": stream}

    def invoke(self, path, data, *, client=None, headers=None, expected=(200,)):
        raw, metadata, _ = (client or self.web).raw(
            "/v1/" + path, "POST", data, headers or self.headers(), expected
        )
        ident = metadata.get("X-Relay-Request-Id")
        assert ident, f"Missing gateway request ID for {path}"
        uuid.UUID(ident)
        return raw, ident

    def record(self, ident):
        def check():
            data, _, code = self.team.raw("/api/requests/" + ident, expected=(200, 404))
            return json.loads(data) if code == 200 else None

        return wait("Java request record " + ident, check)

    def protocols(self):
        raw, cid = self.invoke(
            "chat/completions",
            self.payload("sensitive-fixture-transcript"),
            headers={**self.headers(), "X-Private-Probe": "private"},
        )
        assert json.loads(raw)["choices"][0]["message"]["content"] == "OK"
        last = self.stack.mock.json("/control")["last"]
        assert (
            last["model"] == "native-chat"
            and last["account"] == "a"
            and last["pool_header"] == "configured"
            and last["private_header"] is None
        )
        row = self.record(cid)
        assert (row["member_id"], row["owner_id"], row["account_id"], row["status"], row["usage_source"]) == (
            self.contributor["id"],
            self.contributor["id"],
            self.account,
            "succeeded",
            "reported",
        )
        assert (row["input_tokens"], row["output_tokens"], row["upstream_request_id"]) == (12, 3, "up-test")
        raw, rid = self.invoke(
            "responses", {"model": "team-model", "input": "Hi"}, headers=self.headers(self.other_key)
        )
        response_id = json.loads(raw)["id"]
        assert (
            self.record(rid)["owner_id"] == self.contributor["id"]
            and self.record(rid)["member_id"] == self.admin["id"]
        )
        anthropic = {
            "x-api-key": self.key["token"],
            "anthropic-version": "2023-06-01",
            "anthropic-beta": "fixture",
        }
        _, aid = self.invoke("messages", {**self.payload(), "max_tokens": 24}, headers=anthropic)
        last = self.stack.mock.json("/control")["last"]
        assert last["experimental"] == "fixture" and last["version"] == "2023-06-01"
        _, tid = self.invoke("messages/count_tokens", self.payload(), headers=anthropic)
        assert self.record(tid)["usage_source"] == "estimated"
        row_a, row_r = self.record(aid), self.record(rid)
        assert row_a["input_tokens"] == row_r["input_tokens"] == 16384
        assert row_a["cache_read_tokens"] == row_r["cache_read_tokens"] == 8192
        usage = self.team.json("/api/usage?model_id=" + self.model)
        assert (
            usage["requests"],
            usage["input_tokens"],
            usage["output_tokens"],
            usage["cache_read_tokens"],
            usage["estimated"],
        ) == (4, 32780, 6, 16384, 1), usage
        page = self.team.json("/api/requests?size=1&member_id=" + self.admin["id"])
        assert page["total"] == 1 and page["items"][0]["request_id"] == rid
        prior = self.stack.mock.json("/control")["count"]
        self.invoke(
            "responses",
            {"model": "team-model", "input": "follow-up", "previous_response_id": response_id},
            expected=(400, 403, 404, 503),
        )
        assert prior == self.stack.mock.json("/control")["count"]
        self.invoke(
            "responses",
            {"model": "team-model", "input": "follow-up", "previous_response_id": response_id},
            client=self.stack.second,
            headers=self.headers(self.other_key),
        )
        assert self.stack.mock.json("/control")["last"]["previous"]
        tools = [{"type": "function", "function": {"name": "weather", "parameters": {"type": "object"}}}]
        stream, sid = self.invoke("chat/completions", {**self.payload(stream=True), "tools": tools})
        chunks = [json.loads(line[6:]) for line in stream.splitlines() if line.startswith(b"data: {")]
        calls = [
            call
            for part in chunks
            for choice in part["choices"]
            for call in choice["delta"].get("tool_calls", [])
        ]
        arguments = "".join(call["function"]["arguments"] for call in calls)
        assert (
            json.loads(arguments) == {"city": "Beijing"}
            and b"[DONE]" in stream
            and self.record(sid)["output_tokens"] == 4
        )
        tool_call = {
            "type": "function",
            "id": calls[0]["id"],
            "function": {"name": calls[0]["function"]["name"], "arguments": arguments},
        }
        self.invoke(
            "chat/completions",
            {
                "model": "team-model",
                "tools": tools,
                "messages": [
                    {"role": "assistant", "tool_calls": [tool_call]},
                    {"role": "tool", "tool_call_id": tool_call["id"], "content": "25"},
                ],
            },
        )
        assert self.stack.mock.json("/control")["last"]["tool_result"]
        stream, sid = self.invoke("responses", {"model": "team-model", "input": "tool", "stream": True})
        assert (
            b"response.function_call_arguments.delta" in stream and self.record(sid)["status"] == "succeeded"
        )
        stream, sid = self.invoke(
            "messages", {**self.payload(stream=True), "max_tokens": 24}, headers=anthropic
        )
        assert b"message_stop" in stream and (
            self.record(sid)["input_tokens"],
            self.record(sid)["output_tokens"],
        ) == (7, 3)
        self.sample_id = cid
        passed(
            "all five HTTP endpoints, fragmented SSE tools, scoped continuation, global usage and native cache accounting"
        )

    def open_hold(self, client):
        response = client.open(
            "/v1/chat/completions", "POST", self.payload("probe:hold", True), self.headers()
        )
        assert response.status == 200 and response.readline().startswith(b":")
        return response

    def leases(self):
        self.stack.mock.json("/control/hold", "POST", {})
        with self.open_hold(self.stack.gate) as first:
            time.sleep(4.2)  # Test lease is 3s. The upstream sends no bytes during this period.
            _, rejected = self.invoke(
                "chat/completions", self.payload(), client=self.stack.second, expected=(503,)
            )
            assert (
                self.record(rejected)["status"] == "rejected" and self.record(rejected)["account_id"] is None
            )
            self.team.json("/api/accounts/" + self.account, "PATCH", {"max_concurrency": 2})
            self.ack()
            with self.open_hold(self.stack.second) as second:
                assert self.stack.mock.json("/control")["active"] == 2
                self.invoke("chat/completions", self.payload(), expected=(503,))
                self.stack.mock.json("/control/release", "POST", {})
                assert b"[DONE]" in second.read() and b"[DONE]" in first.read()
        self.stack.mock.json("/control/hold", "POST", {})
        client_response = self.open_hold(self.stack.gate)
        ident = client_response.headers["X-Relay-Request-Id"]
        client_response.close()
        assert self.record(ident)["status"] == "cancelled"
        wait("upstream cancellation", lambda: self.stack.mock.json("/control")["active"] == 0)
        self.stack.mock.json("/control/release", "POST", {})
        self.team.json(
            "/api/accounts/" + self.account,
            "PATCH",
            {"max_concurrency": 1, "credential": "fixture-account-rotated"},
        )
        self.ack()
        self.invoke("chat/completions", self.payload())
        assert self.stack.mock.json("/control")["last"]["account"] == "rotated"
        self.team.json("/api/accounts/" + self.account, "PATCH", {"enabled": False})
        self.ack()
        self.invoke("chat/completions", self.payload(), client=self.stack.second, expected=(503,))
        self.team.json("/api/accounts/" + self.account, "PATCH", {"enabled": True})
        self.ack()
        passed(
            "lease renewal across long idle SSE, cross-gateway capacity, rotation, disable and client cancellation"
        )

    def crash(self):
        self.stack.mock.json("/control/hold", "POST", {})
        held = self.open_hold(self.stack.second)
        ident = held.headers["X-Relay-Request-Id"]
        try:
            self.stack.compose("kill", "-s", "SIGKILL", "gateway2")

            def recovered():
                _, _, code = self.stack.gate.raw(
                    "/v1/chat/completions", "POST", self.payload(), self.headers(), expected=(200, 503)
                )
                return code == 200

            wait("orphaned Redis lease expires", recovered, 12)
        finally:
            self.stack.compose("start", "gateway2")
            self.stack.second = Http(self.stack.url("gateway2", 8081))
            held.close()
            self.stack.mock.json("/control/release", "POST", {})
        row = self.record(ident)
        assert (row["status"], row["error_class"], row["upstream_status"]) == (
            "interrupted",
            "gateway_restarted",
            None,
        )
        passed("SIGKILL releases orphaned Redis quota on expiry and restores an interrupted record")

    def outcomes(self):
        before = self.stack.mock.json("/control")["count"]
        _, rid = self.invoke("chat/completions", self.payload("probe:http_error"), expected=(400,))
        assert self.stack.mock.json("/control")["count"] == before + 1
        row = self.record(rid)
        assert (
            row["status"] == "upstream_error"
            and row["upstream_status"] == 400
            and row["native"]["error"]["code"] == "bad_probe"
        )
        _, rid = self.invoke("chat/completions", self.payload("probe:interrupt", True))
        assert self.record(rid)["status"] == "interrupted"
        _, rid = self.invoke("messages", {**self.payload("probe:sse_error", True), "max_tokens": 10})
        row = self.record(rid)
        assert (
            row["status"] == "upstream_error"
            and row["upstream_status"] == 200
            and "overloaded" in json.dumps(row["native"]["error"])
        )
        summary = self.web.json("/api/runtime/summary")
        assert sum(summary["accounts"].values()) == 1 and sum(summary["pools"].values()) == 1
        history = self.web.json("/api/runtime/history?resource_type=account&size=1")
        assert history["total"] >= 1
        passed("native HTTP and in-stream errors, interrupted stream, request history and resource health")

    def transport(self):
        version = self.ack()
        events = self.stack.read_topic("relay.runtime-events")
        sample = next(e for e in events if e.get("request_id") == self.sample_id)
        snapshot = self.stack.read_topic("relay.config")[-1]
        for text in (
            "sensitive-fixture-transcript",
            "fixture-account-rotated",
            "fixture-account-a",
            self.key["token"],
            self.other_key["token"],
        ):
            assert text not in json.dumps(events) and text not in json.dumps(snapshot)
        before = self.team.json("/api/usage")["requests"]
        duplicate = {**sample, "event_id": str(uuid.uuid4())}
        self.stack.publish("relay.runtime-events", [(self.sample_id, sample), (self.sample_id, duplicate)])
        eid = duplicate["event_id"]
        wait(
            "consumption of second event ID",
            lambda: self.stack.sql(f"SELECT count(*) FROM consumed_events WHERE event_id='{eid}'") == "1",
        )
        assert self.team.json("/api/usage")["requests"] == before
        stale = {**snapshot, "event_id": str(uuid.uuid4()), "version": version - 1, "keys": []}
        latest = self.web.json("/api/config/status")["instances"]
        seen = {i["instance_id"]: i["observed_at"] for i in latest}
        self.stack.publish("relay.config", [("snapshot", stale), ("snapshot", snapshot)])
        wait(
            "each instance processes replay after stale version",
            lambda: all(
                i["observed_at"] != seen[i["instance_id"]]
                for i in self.web.json("/api/config/status")["instances"]
            ),
        )
        # A newer authoritative republish restores the compacted broker head after the duplicate fixture.
        assert self.stack.gate.json("/v1/models", headers=self.headers())["data"]
        self.web.json("/api/config/republish", "POST", {})
        assert self.ack() > version
        self.stack.publish(
            "relay.runtime-events", [("bad-fixture", {"kind": "unsupported", "schema_version": -1})]
        )
        wait(
            "sanitized dead letter", lambda: int(self.stack.sql("SELECT count(*) FROM rejected_events")) == 1
        )
        assert any(x.get("reason") == "invalid_event" for x in self.stack.read_topic("relay.dead-letter"))
        self.stack.compose("stop", "kafka")
        try:
            pending = self.web.json("/api/config/republish", "POST", {})
            assert pending["version"] > pending["published_version"]
            _, rid = self.invoke("chat/completions", self.payload(), client=self.stack.second)
            self.stack.compose("restart", "--no-deps", "gateway2")
            self.stack.second = Http(self.stack.url("gateway2", 8081))
            wait(
                "cached config after gateway restart with broker down",
                lambda: (
                    self.stack.second.raw("/v1/models", headers=self.headers(), expected=range(200, 600))[2]
                    == 200
                ),
            )
            running = self.stack.compose(
                "ps", "--services", "--status", "running", capture_output=True, text=True
            ).stdout.splitlines()
            assert "kafka" not in running
            _, after = self.invoke("chat/completions", self.payload(), client=self.stack.second)
        finally:
            self.stack.compose("start", "kafka")
        assert self.record(rid)["status"] == self.record(after)["status"] == "succeeded"
        assert self.ack() == pending["version"]
        passed(
            "Kafka payload privacy, two idempotency keys, stale config, dead letter and recovery of both outboxes"
        )

    def withdrawal(self):
        self.team.json("/api/accounts/" + self.account, "DELETE")
        self.ack()
        assert self.team.json("/api/auth/me")["enabled"]
        assert self.team.json("/api/accounts?owner_id=" + self.contributor["id"])["total"] == 0
        account = self.web.json(
            "/api/accounts",
            "POST",
            {
                "pool_id": self.pool,
                "name": "Another contributor",
                "credential": "fixture-account-b",
                "max_concurrency": 1,
            },
        )
        self.ack()
        _, rid = self.invoke("chat/completions", self.payload())
        assert (
            self.record(rid)["owner_id"] == self.admin["id"]
            and self.record(rid)["account_id"] == account["id"]
        )
        assert self.record(self.sample_id)["account_id"] == self.account
        self.team.raw("/api/accounts/" + account["id"], "PATCH", {"enabled": False}, expected=(403,))
        self.team.json("/api/keys/" + self.key["id"], "DELETE")
        self.ack()
        self.stack.second.raw("/v1/models", headers=self.headers(), expected=(401,))
        passed(
            "withdraw last contribution, continue using another member's account, preserve attribution and revoke Key"
        )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--no-build", action="store_true", help="use existing relay-share local images")
    parser.add_argument(
        "--browser", action="store_true", help="also run frontend/tests/compose.mjs against this stack"
    )
    args = parser.parse_args()
    stack = Stack()
    try:
        stack.start(not args.no_build)
        checks = RelayChecks(stack)
        for case in (
            checks.enrollment,
            checks.setup,
            checks.protocols,
            checks.leases,
            checks.crash,
            checks.outcomes,
            checks.transport,
            checks.withdrawal,
        ):
            case()
        if args.browser:
            subprocess.run(
                ["npm", "run", "test:compose"],
                check=True,
                cwd=ROOT / "frontend",
                env={
                    **os.environ,
                    "RELAY_WEB_URL": stack.web.base,
                    "RELAY_ADMIN_EMAIL": stack.config["BOOTSTRAP_EMAIL"],
                    "RELAY_ADMIN_PASSWORD": stack.config["BOOTSTRAP_PASSWORD"],
                    "RELAY_TEST_REQUEST_ID": checks.sample_id,
                },
            )
        print("Integration suite passed", flush=True)
    finally:
        stack.close()


if __name__ == "__main__":
    main()
