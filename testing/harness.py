"""Disposable Compose deployment and HTTP helpers for cross-service tests."""

import http.cookiejar
import json
import os
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def wait(label, check, seconds=50):
    end = time.monotonic() + seconds
    last = None
    while time.monotonic() < end:
        try:
            last = check()
            if last:
                return last
        except (OSError, ConnectionError):
            pass
        time.sleep(0.25)
    raise AssertionError(f"Timed out waiting for {label}")


class Http:
    def __init__(self, base):
        self.base = base
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar())
        )

    def open(self, path, method="GET", data=None, headers=None, timeout=20):
        request = urllib.request.Request(
            self.base + path,
            data=json.dumps(data).encode() if data is not None else None,
            headers={"Content-Type": "application/json", **(headers or {})},
            method=method,
        )
        try:
            return self.opener.open(request, timeout=timeout)
        except urllib.error.HTTPError as error:
            return error

    def raw(self, path, method="GET", data=None, headers=None, expected=(200, 201, 204), timeout=20):
        with self.open(path, method, data, headers, timeout) as response:
            body = response.read()
            if response.status not in expected:
                # Never print complete bodies (creation and auth responses may carry secrets).
                try:
                    err = json.loads(body).get("error", {}).get("code")
                except (ValueError, AttributeError):
                    err = None
                raise AssertionError(
                    f"{method} {path} returned HTTP {response.status} ({err}), expected {expected}"
                )
            return body, response.headers, response.status

    def json(self, *args, **kwargs):
        body, _, _ = self.raw(*args, **kwargs)
        return json.loads(body) if body else None


class Stack:
    def __init__(self):
        self.project = "relay-check-" + uuid.uuid4().hex[:10]
        self.built_images = []
        self.directory = tempfile.TemporaryDirectory(prefix=self.project)
        envfile = Path(self.directory.name) / "test.env"
        subprocess.run([ROOT / "scripts/init-env", envfile], check=True, cwd=ROOT, stdout=subprocess.DEVNULL)
        self.config = dict(line.split("=", 1) for line in envfile.read_text().splitlines())
        self.env = {
            **os.environ,
            **self.config,
            "RELAY_HTTP_PORT": "0",
            "RELAY_MODEL_PORT": "0",
            "RELAY_MOCK_PORT": "0",
            "RELAY_SECOND_PORT": "0",
            "LEASE_TTL": "3s",
            "HEARTBEAT_INTERVAL": "1s",
            "RELAY_GATEWAY_OFFLINE_AFTER_SECONDS": "6",
            "JOURNAL_MAX_EVENTS": "12",
            "JOURNAL_MAX_BYTES": "1048576",
        }
        self.command = [
            "docker",
            "compose",
            "-p",
            self.project,
            "--env-file",
            str(envfile),
            "--profile",
            "test",
        ]

    def compose(self, *args, **kwargs):
        return subprocess.run(self.command + list(args), env=self.env, cwd=ROOT, check=True, **kwargs)

    def url(self, service, port):
        addr = self.compose("port", service, str(port), capture_output=True, text=True).stdout.strip()
        return "http://" + addr

    def start(self, build):
        if build:
            services = ("gateway", "platform", "frontend")
            self.env["RELAY_IMAGE_PREFIX"] = self.project
            self.built_images = [f"{self.project}-{service}:local" for service in services]
            self.compose("build", *services)
        self.compose("up", "-d", "--no-build")
        self.web = Http(self.url("frontend", 80))
        self.gate = Http(self.url("gateway", 8081))
        self.second = Http(self.url("gateway2", 8081))
        self.mock = Http(self.url("mock", 8000))
        wait(
            "Java control plane", lambda: self.web.raw("/api/health", expected=range(200, 600))[2] == 200, 100
        )
        for gateway in (self.gate, self.second):
            wait(
                "initial gateway configuration",
                lambda gateway=gateway: gateway.raw("/readyz", expected=(200, 503))[2] == 200,
            )

    def sql(self, query):
        return self.compose(
            "exec",
            "-T",
            "postgres",
            "psql",
            "-X",
            "-U",
            "relay",
            "-d",
            "relay",
            "-qAt",
            "-v",
            "ON_ERROR_STOP=1",
            "-c",
            query,
            capture_output=True,
            text=True,
        ).stdout.strip()

    def publish(self, topic, rows):
        payload = "".join(key + "|" + json.dumps(value, separators=(",", ":")) + "\n" for key, value in rows)
        self.compose(
            "exec",
            "-T",
            "kafka",
            "/opt/kafka/bin/kafka-console-producer.sh",
            "--bootstrap-server",
            "kafka:9092",
            "--topic",
            topic,
            "--property",
            "parse.key=true",
            "--property",
            "key.separator=|",
            input=payload,
            text=True,
            stdout=subprocess.DEVNULL,
        )

    def read_topic(self, topic):
        # Active heartbeat partitions never idle. Stop at the high-water mark
        # captured for this assertion instead of following new records forever.
        def offset(which):
            result = self.compose(
                "exec",
                "-T",
                "kafka",
                "/opt/kafka/bin/kafka-get-offsets.sh",
                "--bootstrap-server",
                "kafka:9092",
                "--topic",
                topic,
                "--time",
                which,
                capture_output=True,
                text=True,
            )
            return int(result.stdout.strip().rsplit(":", 1)[1])

        first, end = offset("earliest"), offset("latest")
        if end <= first:
            return []
        result = self.compose(
            "exec",
            "-T",
            "kafka",
            "/opt/kafka/bin/kafka-console-consumer.sh",
            "--bootstrap-server",
            "kafka:9092",
            "--topic",
            topic,
            "--partition",
            "0",
            "--offset",
            str(first),
            "--max-messages",
            str(end - first),
            "--timeout-ms",
            "2000",
            capture_output=True,
            text=True,
        )
        return [json.loads(line) for line in result.stdout.splitlines() if line.startswith("{")]

    def close(self):
        # Only this random test project's containers and volumes are selected.
        try:
            self.compose("down", "--volumes", "--remove-orphans", "--timeout", "4", stdout=subprocess.DEVNULL)
        finally:
            for image in self.built_images:
                if (
                    subprocess.run(
                        ["docker", "image", "inspect", image], check=False, capture_output=True
                    ).returncode
                    == 0
                ):
                    subprocess.run(["docker", "image", "rm", image], check=True, stdout=subprocess.DEVNULL)
            self.directory.cleanup()
