#!/usr/bin/env bash
set -euo pipefail

ready=/tmp/relay-queue-policies.ready
rm -f "$ready"
(
    # On a fresh volume the server creates its Erlang cookie and default vhost first.
    until [[ -s /var/lib/rabbitmq/.erlang.cookie ]] && docker-entrypoint.sh rabbitmqctl -q --timeout 15 await_startup; do
        sleep 2
    done
    # Policies apply to existing queues without changing their declaration arguments.
    docker-entrypoint.sh rabbitmqctl -q set_operator_policy --apply-to queues relay-usage-capacity \
        '^relay\.usage\.(billing|analytics)$' '{"max-length":10000,"max-length-bytes":67108864,"overflow":"reject-publish"}'
    docker-entrypoint.sh rabbitmqctl -q set_operator_policy --apply-to queues relay-dlq-capacity \
        '^relay\.usage\.(billing|analytics)\.dlq$' '{"max-length":1000,"max-length-bytes":16777216,"overflow":"reject-publish"}'
    touch "$ready"
) &
exec docker-entrypoint.sh rabbitmq-server
