"""Controllable native-protocol upstream used only by the Compose test profile."""

import hashlib
import json
import select
import socket
import threading
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Probes:
    def __init__(self):
        self.lock = threading.Lock()
        self.release = threading.Event()
        self.count = 0
        self.active = 0
        self.last = {}


probes = Probes()


class Upstream(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def reply(self, status, data):
        payload = json.dumps(data).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.send_header("X-Request-Id", "up-test")
        self.end_headers()
        self.wfile.write(payload)

    def do_GET(self):
        if self.path == "/control":
            with probes.lock:
                result = {"count": probes.count, "active": probes.active, "last": probes.last}
            self.reply(200, result)
        else:
            self.reply(404, {})

    def do_POST(self):
        content = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        body = json.loads(content or b"{}")
        if self.path in ("/control/hold", "/control/release"):
            if self.path.endswith("/hold"):
                probes.release.clear()
            else:
                probes.release.set()
            self.reply(200, {})
            return
        anthropic = self.path in ("/v1/messages", "/v1/messages/count_tokens")
        account = (
            self.headers.get("x-api-key")
            if anthropic
            else self.headers.get("authorization", "").removeprefix("Bearer ")
        )
        if account not in ("fixture-account-a", "fixture-account-b", "fixture-account-rotated"):
            self.reply(401, {"error": {"type": "authentication_error", "code": "invalid_api_key"}})
            return
        with probes.lock:
            probes.count += 1
            probes.active += 1
            probes.last = {
                "account": account.removeprefix("fixture-account-"),
                "model": body.get("model"),
                "pool_header": self.headers.get("X-Fixture-Pool"),
                "tenant_digest": hashlib.sha256(self.headers["X-Tenant-Token"].encode()).hexdigest()
                if "X-Tenant-Token" in self.headers
                else None,
                "user_agent": self.headers.get("User-Agent"),
                "experimental": self.headers.get("anthropic-beta"),
                "version": self.headers.get("anthropic-version"),
                "private_header": self.headers.get("X-Private-Probe"),
                "tools": bool(body.get("tools")),
                "previous": bool(body.get("previous_response_id")),
                "tool_result": any(
                    m.get("role") == "tool" and m.get("tool_call_id") == "call1"
                    for m in body.get("messages", [])
                ),
            }
        try:
            if b"probe:tenant_error" in content:
                # Build only the known fixture from the caller's test nonce.
                metadata = body.get("metadata")
                nonce = metadata.get("user_id") if isinstance(metadata, dict) else None
                marker = f"fixture-tenant-{nonce}"
                if (
                    not isinstance(nonce, str)
                    or len(nonce) != 32
                    or self.headers.get("X-Tenant-Token") != marker
                ):
                    self.reply(409, {"error": {"type": "fixture_mismatch"}})
                    return
                error = {"type": "invalid_request_error", "code": marker, "message": "Invalid " + marker}
                if body.get("stream"):
                    self.stream(body, content, error)
                else:
                    self.reply(400, {"error": error})
            elif b"probe:http_error" in content:
                self.reply(
                    400,
                    {
                        "error": {
                            "type": "invalid_request_error",
                            "code": "bad_probe",
                            "message": "Invalid fixture input",
                        }
                    },
                )
            elif body.get("stream"):
                self.stream(body, content)
            elif self.path == "/v1/messages/count_tokens":
                self.reply(200, {"input_tokens": 42})
            elif anthropic:
                self.reply(
                    200,
                    {
                        "id": "msg_test",
                        "type": "message",
                        "role": "assistant",
                        "model": body["model"],
                        "content": [{"type": "text", "text": "OK"}],
                        "stop_reason": "end_turn",
                        "usage": {
                            "input_tokens": 4096,
                            "cache_creation_input_tokens": 4096,
                            "cache_read_input_tokens": 8192,
                            "output_tokens": 2,
                        },
                    },
                )
            elif self.path == "/v1/responses":
                self.reply(
                    200,
                    {
                        "id": "resp_" + uuid.uuid4().hex,
                        "object": "response",
                        "status": "completed",
                        "model": body["model"],
                        "output": [],
                        "usage": {
                            "input_tokens": 16384,
                            "input_tokens_details": {"cached_tokens": 8192},
                            "output_tokens": 1,
                            "total_tokens": 16385,
                        },
                    },
                )
            elif self.path == "/v1/chat/completions":
                self.reply(
                    200,
                    {
                        "id": "chatcmpl_fixture",
                        "object": "chat.completion",
                        "model": body["model"],
                        "choices": [
                            {
                                "index": 0,
                                "finish_reason": "stop",
                                "message": {"role": "assistant", "content": "OK"},
                            }
                        ],
                        "usage": {"prompt_tokens": 12, "completion_tokens": 3, "total_tokens": 15},
                    },
                )
            else:
                self.reply(404, {})
        except (ConnectionResetError, BrokenPipeError):
            pass
        finally:
            with probes.lock:
                probes.active -= 1

    def data(self, obj, event=None):
        if event:
            self.wfile.write(f"event: {event}\n".encode())
        data = obj if isinstance(obj, str) else json.dumps(obj)
        self.wfile.write(f"data: {data}\n\n".encode())
        self.wfile.flush()

    def stream(self, body, raw, fixture_error=None):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Connection", "close")
        self.send_header("X-Request-Id", "up-test-stream")
        self.end_headers()
        self.close_connection = True
        self.wfile.write(b": fixture connected\n\n")
        self.wfile.flush()
        if b"probe:hold" in raw:
            while not probes.release.wait(0.12):
                if select.select([self.connection], [], [], 0)[0] and not self.connection.recv(
                    1, socket.MSG_PEEK
                ):
                    return
        if b"probe:interrupt" in raw:
            return
        if fixture_error or b"probe:sse_error" in raw:
            self.data(
                {
                    "type": "error",
                    "error": fixture_error
                    or {"type": "overloaded_error", "code": "overloaded", "message": "Busy"},
                },
                "error",
            )
            return
        if self.path == "/v1/messages":
            self.data(
                {
                    "type": "message_start",
                    "message": {"id": "msg_stream", "usage": {"input_tokens": 7, "output_tokens": 1}},
                },
                "message_start",
            )
            self.data(
                {
                    "type": "message_delta",
                    "delta": {"stop_reason": "end_turn"},
                    "usage": {"output_tokens": 3},
                },
                "message_delta",
            )
            self.data({"type": "message_stop"}, "message_stop")
        elif self.path == "/v1/responses":
            ident = "resp_" + uuid.uuid4().hex
            for delta in ('{"city":', '"Beijing"}'):
                self.data(
                    {
                        "type": "response.function_call_arguments.delta",
                        "item_id": "fc1",
                        "output_index": 0,
                        "delta": delta,
                    },
                    "response.function_call_arguments.delta",
                )
            self.data(
                {
                    "type": "response.completed",
                    "response": {
                        "id": ident,
                        "status": "completed",
                        "output": [],
                        "usage": {"input_tokens": 15, "output_tokens": 4},
                    },
                },
                "response.completed",
            )
        else:
            for call in (
                {
                    "index": 0,
                    "id": "call1",
                    "type": "function",
                    "function": {"name": "weather", "arguments": '{"city":'},
                },
                {"index": 0, "function": {"arguments": '"Beijing"}'}},
            ):
                self.data(
                    {
                        "id": "chatcmpl_stream",
                        "choices": [{"index": 0, "delta": {"tool_calls": [call]}, "finish_reason": None}],
                    }
                )
            self.data(
                {
                    "id": "chatcmpl_stream",
                    "choices": [{"index": 0, "delta": {}, "finish_reason": "tool_calls"}],
                    "usage": {"prompt_tokens": 7, "completion_tokens": 4},
                }
            )
            self.data("[DONE]")


if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", 8000), Upstream).serve_forever()
