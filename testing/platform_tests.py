"""Run the Java suite against disposable PostgreSQL and Kafka services."""

import os
import subprocess
import sys
from pathlib import Path

from harness import ROOT, Stack


def main():
    stack = Stack()
    try:
        stack.compose("up", "-d", "--wait", "postgres", "kafka")
        stack.compose("run", "--rm", "--no-deps", "topics")
        cache = Path(os.environ.get("RELAY_TEST_M2", Path.home() / ".m2/repository")).resolve()
        cache.mkdir(parents=True, exist_ok=True)
        target = Path(stack.directory.name) / "maven-target"
        target.mkdir()
        settings = {
            **stack.config,
            "DB_URL": "jdbc:postgresql://postgres:5432/relay",
            "DB_USER": "relay",
            "KAFKA_BROKERS": "kafka:9092",
            "RELAY_PLATFORM_INTEGRATION": "1",
        }
        flags = [flag for name in settings for flag in ("--env", name)]
        subprocess.run(
            [
                "docker",
                "run",
                "--rm",
                "--network",
                stack.project + "_default",
                "--user",
                f"{os.getuid()}:{os.getgid()}",
                "-e",
                "MAVEN_CONFIG=/tmp/maven",
                "-e",
                "MAVEN_OPTS=-Duser.home=/tmp",
                *flags,
                "-v",
                f"{ROOT / 'platform/pom.xml'}:/work/pom.xml:ro",
                "-v",
                f"{ROOT / 'platform/src'}:/work/src:ro",
                "-v",
                f"{target}:/work/target",
                "-v",
                f"{cache}:/m2",
                "-w",
                "/work",
                "maven:3.9-eclipse-temurin-21",
                "mvn",
                "-B",
                "--no-transfer-progress",
                "-Dmaven.repo.local=/m2",
                *sys.argv[1:],
                "test",
            ],
            env={**os.environ, **settings},
            check=True,
        )
    finally:
        stack.close()


if __name__ == "__main__":
    main()
