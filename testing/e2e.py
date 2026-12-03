"""Run real service integration in disposable volumes. Execute inside Linux/WSL."""

import argparse
import hashlib
import json
import os
import subprocess
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta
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
                if row["online"]
                and row["version"] == target
                and row["config_version"] == target
                and row["status"] == "applied"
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
        assert self.contributor["name"] == email.split("@")[0]
        directory = self.team.json("/api/members")["items"]
        assert all(set(row) == {"id", "name", "role", "enabled", "created_at"} for row in directory)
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
        self.tenant = uuid.uuid4().hex
        self.pool = self.web.json(
            "/api/pools",
            "POST",
            {
                "name": "Test Site",
                "base_url": "http://mock:8000/v1",
                "enabled": True,
                "headers": {"X-Fixture-Pool": "configured"},
                "secret_headers": {"X-Tenant-Token": self.tenant},
            },
        )["id"]
        pools = self.team.json("/api/pools")
        assert {row["id"] for row in pools["items"]} == {self.pool}
        assert pools["items"][0]["secret_header_names"] == ["X-Tenant-Token"]
        assert self.tenant not in json.dumps(pools)
        assert self.tenant not in self.stack.sql("SELECT row_to_json(p)::text FROM pools p")
        assert self.tenant not in self.stack.sql("SELECT payload FROM config_outbox")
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

    def wait_consumed(self, event_id):
        event_id = uuid.UUID(event_id)
        wait(
            "Java consumption of event " + str(event_id),
            lambda: (
                self.stack.sql(f"SELECT EXISTS(SELECT 1 FROM consumed_events WHERE event_id='{event_id}')")
                == "t"
            ),
        )

    def protocols(self):
        raw, cid = self.invoke(
            "chat/completions",
            self.payload("sensitive-fixture-transcript"),
            headers={**self.headers(), "X-Private-Probe": "private", "User-Agent": "Relay integration/1.0"},
        )
        assert json.loads(raw)["choices"][0]["message"]["content"] == "OK"
        last = self.stack.mock.json("/control")["last"]
        assert (
            last["model"] == "native-chat"
            and last["account"] == "a"
            and last["pool_header"] == "configured"
            and last["private_header"] is None
            and last["user_agent"] == "Relay integration/1.0"
            and last["tenant_digest"] == hashlib.sha256(self.tenant.encode()).hexdigest()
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

    def privacy_and_catalog(self):
        self.team.json("/api/auth/me", "PATCH", {"name": "Team contributor"})
        row = self.record(self.sample_id)
        assert row["member_name"] == row["owner_name"] == "Team contributor"
        assert self.team.json("/api/usage?member_id=" + self.contributor["id"])["requests"] > 0
        assert self.team.json("/api/auth/me")["email"] == self.contributor["email"]
        before = self.ack()
        nonce = uuid.uuid4().hex
        replacement = "fixture-tenant-" + nonce
        saved = self.web.json(
            "/api/pools/" + self.pool, "PATCH", {"secret_headers": {"X-Tenant-Token": replacement}}
        )
        assert saved["config_version"] > before and replacement not in json.dumps(saved)
        self.ack()
        self.invoke("chat/completions", self.payload(), client=self.stack.second)
        assert (
            self.stack.mock.json("/control")["last"]["tenant_digest"]
            == hashlib.sha256(replacement.encode()).hexdigest()
        )
        probe = {**self.payload("probe:tenant_error"), "metadata": {"user_id": nonce}}
        failed_requests = set()
        for path, body, status in (
            ("chat/completions", probe, 400),
            ("messages", {**probe, "stream": True, "max_tokens": 10}, 200),
        ):
            # Check status here so the generic HTTP failure reporter cannot print a reflected error code.
            raw, headers, code = self.web.raw(
                "/v1/" + path, "POST", body, self.headers(), expected=range(100, 600)
            )
            assert code == status and replacement.encode() not in raw and replacement not in str(headers)
            if body["stream"]:
                lines = raw.splitlines()
                assert b"event: error" in lines
                frames = [json.loads(line[6:]) for line in lines if line.startswith(b"data: ")]
                assert frames and frames[-1]["type"] == "error" and frames[-1]["error"]["type"]
            else:
                assert json.loads(raw)["error"]["type"]
            request_id = str(uuid.UUID(headers["X-Relay-Request-Id"]))
            failed_requests.add(request_id)
            row = self.record(request_id)
            assert (
                row["status"] == "upstream_error" and row["http_status"] == row["upstream_status"] == status
            )
            assert row["native"]["http_status"] == status and replacement not in json.dumps(row["native"])
        self.web.json("/api/pools/" + self.pool, "PATCH", {"remove_secret_headers": ["x-tenant-token"]})
        assert self.ack() > saved["config_version"]
        self.invoke("chat/completions", self.payload())
        assert self.stack.mock.json("/control")["last"]["tenant_digest"] is None
        for topic in ("relay.config", "relay.runtime-events"):
            events = self.stack.read_topic(topic)
            records = json.dumps(events)
            assert self.tenant not in records and replacement not in records
            if topic == "relay.runtime-events":
                recorded = {
                    event.get("request_id") for event in events if event.get("kind") == "request_finished"
                }
                assert len(failed_requests) == 2 and failed_requests <= recorded
        summary = next(m for m in self.team.json("/api/models")["items"] if m["id"] == self.model)
        assert summary["published"] and summary["enabled_account_count"] == 1
        assert summary["availability"] == "available"
        passed(
            "header rotation/deletion, upstream forwarding, Kafka privacy and renamed historical attribution"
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
            assert self.stack.second.json("/v1/models", headers=self.headers())["data"]
            wait(
                "capacity visible in console model catalog",
                lambda: self.team.json("/api/models")["items"][0]["availability"] == "at_capacity",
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
        assert self.stack.second.json("/v1/models", headers=self.headers())["data"]
        assert self.team.json("/api/models")["items"][0]["availability"] == "no_accounts"
        self.invoke("chat/completions", self.payload(), client=self.stack.second, expected=(503,))
        self.team.json("/api/accounts/" + self.account, "PATCH", {"enabled": True})
        self.ack()
        passed(
            "lease renewal across long idle SSE, cross-gateway capacity, rotation, disable and client cancellation"
        )

    def crash(self):
        self.ack()

        def second():
            return next(
                i for i in self.web.json("/api/config/status")["instances"] if i["instance_id"] == "gateway-2"
            )

        def first_online():
            return any(
                i["instance_id"] == "gateway-1" and i["online"]
                for i in self.web.json("/api/config/status")["instances"]
            )

        previous = second()
        wait(
            "heartbeat advances without a config change",
            lambda: second()["last_seen_at"] > previous["last_seen_at"],
        )
        # Replaying an already recorded request yields a consumed event ID without adding usage.
        original = next(
            e for e in self.stack.read_topic("relay.runtime-events") if e.get("request_id") == self.sample_id
        )
        marker = {**original, "event_id": str(uuid.uuid4())}
        self.stack.mock.json("/control/hold", "POST", {})
        held = self.open_hold(self.stack.second)
        ident = held.headers["X-Relay-Request-Id"]
        try:
            self.stack.compose("pause", "kafka")
            try:
                self.stack.compose("kill", "-s", "SIGKILL", "gateway2")
                # This last test observation is newer than any heartbeat produced by the killed process.
                # Age it using the same database clock and threshold as the online projection.
                observed = datetime.fromisoformat(self.stack.sql("SELECT clock_timestamp()"))
                expiry = observed + timedelta(
                    seconds=int(self.stack.env["RELAY_GATEWAY_OFFLINE_AFTER_SECONDS"])
                )
                wait(
                    "broker outage exceeds the gateway presence window",
                    lambda: datetime.fromisoformat(self.stack.sql("SELECT clock_timestamp()")) > expiry,
                )
                assert not second()["online"]
            finally:
                self.stack.compose("unpause", "kafka")
            wait("live gateway heartbeats resume after Kafka unpauses", first_online)

            def recovered():
                _, _, code = self.stack.gate.raw(
                    "/v1/chat/completions", "POST", self.payload(), self.headers(), expected=(200, 503)
                )
                return code == 200

            wait("orphaned Redis lease expires", recovered, 12)
            stopped = second()
            assert not stopped["online"] and datetime.fromisoformat(stopped["last_seen_at"]) < observed
            delayed = {
                "schema_version": 1,
                "kind": "gateway_heartbeat",
                "event_id": str(uuid.uuid4()),
                "instance_id": "gateway-2",
                "boot_id": previous["boot_id"],
                "boot_started_at": previous["boot_started_at"],
                "config_version": previous["config_version"],
                "observed_at": observed.isoformat(),
            }
            reordered = {
                **delayed,
                "event_id": str(uuid.uuid4()),
                "observed_at": previous["last_seen_at"],
                "config_version": previous["config_version"] + 1,
            }
            # One producer and one key establish order within the partition. A committed marker means
            # that Java has handled both preceding heartbeats, even when the second one is ignored.
            self.stack.publish(
                "relay.runtime-events", [("gateway-2", event) for event in (delayed, reordered, marker)]
            )
            self.wait_consumed(marker["event_id"])
            offline = second()
            assert not offline["online"] and offline["boot_id"] == previous["boot_id"]
            assert datetime.fromisoformat(offline["last_seen_at"]) == observed
            assert offline["config_version"] == delayed["config_version"]
        finally:
            # Resume this exact gateway regardless of the broker healthcheck's last
            # cached result. Configuration and heartbeats below verify service recovery.
            container = self.stack.compose(
                "ps", "--all", "--quiet", "gateway2", capture_output=True, text=True
            ).stdout.strip()
            subprocess.run(["docker", "start", container], check=True, stdout=subprocess.DEVNULL)
            self.stack.second = Http(self.stack.url("gateway2", 8081))
            held.close()
            self.stack.mock.json("/control/release", "POST", {})
        row = self.record(ident)
        self.ack()
        new = second()
        assert new["online"] and new["boot_id"] != previous["boot_id"]
        obsolete = {
            **delayed,
            "kind": "config_ack",
            "event_id": str(uuid.uuid4()),
            "version": new["version"] + 50,
            "status": "rejected",
            "error": "old boot",
            "observed_at": new["observed_at"],
        }
        assert new["version"] > 1
        older_version = {
            **obsolete,
            "event_id": str(uuid.uuid4()),
            "boot_id": new["boot_id"],
            "boot_started_at": new["boot_started_at"],
            "version": new["version"] - 1,
        }
        for ack in (obsolete, older_version):
            self.stack.publish("relay.config-ack", [("gateway-2", ack)])
            self.wait_consumed(ack["event_id"])
            current = second()
            assert (current["boot_id"], current["version"], current["status"]) == (
                new["boot_id"],
                new["version"],
                "applied",
            )
        assert (row["status"], row["error_class"], row["upstream_status"]) == (
            "interrupted",
            "gateway_restarted",
            None,
        )
        passed(
            "SIGKILL lease recovery, interrupted record, Kafka heartbeat replay and boot-scoped ACK ordering"
        )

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
        self.team.json("/api/accounts/" + self.account, "PATCH", {"max_concurrency": 2})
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
        self.wait_consumed(duplicate["event_id"])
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
        reserved_ids = []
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
            self.stack.mock.json("/control/hold", "POST", {})
            with self.open_hold(self.stack.gate) as held:
                held_id = held.headers["X-Relay-Request-Id"]
                for _ in range(16):
                    before_count = self.stack.mock.json("/control")["count"]
                    response, headers, code = self.stack.gate.raw(
                        "/v1/chat/completions", "POST", self.payload(), self.headers(), expected=(200, 503)
                    )
                    if code == 503:
                        assert json.loads(response)["error"]["type"] == "journal_full"
                        assert self.stack.mock.json("/control")["count"] == before_count
                        break
                    reserved_ids.append(headers["X-Relay-Request-Id"])
                else:
                    raise AssertionError("journal did not limit new generations")
                metrics = self.stack.gate.json("/readyz", expected=(503,))["journal"]
                assert (
                    metrics["state"] == "throttled"
                    and metrics["pending_events"] > 0
                    and metrics["inflight_requests"] == 1
                )
                assert (
                    metrics["reserved_bytes"] > 0
                    and metrics["disk_free_bytes"] > 0
                    and metrics["oldest_pending_at"]
                )
                assert self.stack.gate.json("/v1/models", headers=self.headers())["data"]
                self.stack.mock.json("/control/release", "POST", {})
                assert b"[DONE]" in held.read()
                reserved_ids.append(held_id)
        finally:
            self.stack.compose("start", "kafka")
        assert self.record(rid)["status"] == self.record(after)["status"] == "succeeded"
        assert reserved_ids and all(self.record(ident)["status"] == "succeeded" for ident in reserved_ids)
        wait(
            "journal resumes admissions",
            lambda: self.stack.gate.raw("/readyz", expected=(200, 503))[2] == 200,
        )
        assert self.stack.gate.json("/readyz")["journal"]["last_published_at"]
        assert self.ack() == pending["version"]
        passed(
            "Kafka outage and replay, bounded journal admission, reserved SSE completion and backlog recovery"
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
            checks.privacy_and_catalog,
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
