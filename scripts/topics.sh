#!/bin/bash
set -eu
topics=/opt/kafka/bin/kafka-topics.sh
common=(--bootstrap-server kafka:9092 --create --if-not-exists --replication-factor 1 --partitions 1)
"$topics" "${common[@]}" --topic relay.config --config cleanup.policy=compact
for topic in relay.runtime-events relay.config-ack relay.dead-letter; do
  "$topics" "${common[@]}" --topic "$topic"
done
