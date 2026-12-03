package dev.relay.platform;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.stereotype.Repository;
import org.springframework.transaction.annotation.Transactional;

import java.time.Instant;
import java.time.OffsetDateTime;
import java.time.ZoneOffset;
import java.util.Set;
import java.util.UUID;

@Repository
class EventStore {
    private final Rows rows;

    EventStore(Rows rows) {
        this.rows = rows;
    }

    @Transactional
    public void accept(String topic, JsonNode event) {
        String kind = Fields.text(event, "kind", 40);
        if (!event.path("schema_version").isInt() || event.path("schema_version").intValue() != 1)
            throw ApiFault.invalid("Unknown event schema");
        UUID eventId = Fields.id(event, "event_id");
        if (rows.db.update(
                        "INSERT INTO consumed_events(event_id) VALUES(?) ON CONFLICT DO NOTHING",
                        eventId)
                == 0) return;
        if ("relay.config-ack".equals(topic) && "config_ack".equals(kind)) ack(event);
        else if ("relay.runtime-events".equals(topic) && "request_finished".equals(kind))
            request(event);
        else if ("relay.runtime-events".equals(topic) && "resource_observed".equals(kind))
            observed(event, eventId);
        else throw ApiFault.invalid("Unsupported event kind");
    }

    private void ack(JsonNode e) {
        var status = choice(e, "status", Set.of("applied", "rejected"));
        long version = integer(e, "version", 1, Long.MAX_VALUE);
        // Gateway messages can contain credential-adjacent diagnostics. Store a bounded
        // classification rather than persisting a free-form rejection or upstream body.
        String message = status.equals("rejected") ? "Configuration rejected by gateway" : null;
        rows.db.update(
                """
                INSERT INTO instance_ack(instance_id,version,status,message,occurred_at,received_at) VALUES(?,?,?,?,?,now())
                ON CONFLICT(instance_id) DO UPDATE SET version=excluded.version,status=excluded.status,message=excluded.message,
                  occurred_at=excluded.occurred_at,received_at=now()
                WHERE (instance_ack.version,instance_ack.occurred_at) <= (excluded.version,excluded.occurred_at)
                """,
                Fields.text(e, "instance_id", 160),
                version,
                status,
                message,
                time(e, "observed_at"));
    }

    private void request(JsonNode e) {
        String protocol = Fields.protocol(e),
                operation = choice(e, "operation", Set.of("generate", "count_tokens"));
        String status =
                choice(
                        e,
                        "status",
                        Set.of(
                                "succeeded",
                                "upstream_error",
                                "cancelled",
                                "interrupted",
                                "rejected"));
        JsonNode nativeEvent = e.path("native");
        var metering = Metering.from(protocol, operation, nativeEvent.get("usage"));
        var start = time(e, "started_at");
        var finish = time(e, "finished_at");
        Integer upstream =
                nativeEvent.hasNonNull("http_status")
                        ? (int) integer(nativeEvent, "http_status", 100, 599)
                        : null;
        String upstreamId = NativeEvidence.token(nativeEvent.path("request_id").textValue());
        ObjectNode sanitized = rows.json.createObjectNode();
        if (upstream != null) sanitized.put("http_status", upstream);
        if (upstreamId != null) sanitized.put("request_id", upstreamId);
        String finishReason=NativeEvidence.token(nativeEvent.path("finish_reason").textValue());
        if(finishReason!=null) sanitized.put("finish_reason",finishReason);
        if (nativeEvent.path("usage").isObject())
            sanitized.set("usage", numericUsage(nativeEvent.path("usage"), 0));
        if (nativeEvent.path("error").isObject()) {
            NativeEvidence.error(nativeEvent.path("error"),sanitized.putObject("error"));
        }
        rows.db.update(
                """
                INSERT INTO request_records(request_id,member_id,key_id,model_id,model_name,pool_id,account_id,owner_id,
                    instance_id,config_version,operation,protocol,status,http_status,upstream_status,upstream_request_id,native,
                    error_class,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,usage_source,started_at,finished_at,latency_ms)
                VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?::jsonb,?,?,?,?,?,?,?,?,?) ON CONFLICT(request_id) DO NOTHING
                """,
                Fields.id(e, "request_id"),
                optionalId(e, "member_id"),
                optionalId(e, "key_id"),
                optionalId(e, "model_id"),
                optionalText(e, "model_name", 200),
                optionalId(e, "pool_id"),
                optionalId(e, "account_id"),
                optionalId(e, "owner_id"),
                Fields.text(e, "instance_id", 160),
                integer(e, "config_version", 0, Long.MAX_VALUE),
                operation,
                protocol,
                status,
                integer(e, "http_status", 0, 599),
                upstream,
                upstreamId,
                sanitized.toString(),
                optionalText(e, "error_class", 128),
                metering.input(),
                metering.output(),
                metering.cacheRead(),
                metering.cacheWrite(),
                metering.source(),
                start,
                finish,
                integer(e, "latency_ms", 0, Long.MAX_VALUE));
    }

    private ObjectNode numericUsage(JsonNode input, int depth) {
        var output = rows.json.createObjectNode();
        if (depth > 3 || input.size() > 64) return output;
        input.fields()
                .forEachRemaining(
                        entry -> {
                            String key = entry.getKey();
                            JsonNode value = entry.getValue();
                            if (NativeEvidence.token(key)==null) return;
                            if (value.isIntegralNumber()
                                    && value.canConvertToLong()
                                    && value.longValue() >= 0) output.set(key, value);
                            else if (value.isObject())
                                output.set(key, numericUsage(value, depth + 1));
                        });
        return output;
    }

    private void observed(JsonNode e, UUID eventId) {
        String instance = Fields.text(e, "instance_id", 160),
                type = choice(e, "resource_type", Set.of("pool", "account"));
        UUID resource = Fields.id(e, "resource_id");
        String current =
                choice(
                        e,
                        "status",
                        Set.of("healthy", "degraded", "cooldown", "unavailable", "unknown"));
        var at = time(e, "observed_at");
        var until = e.hasNonNull("cooldown_until") ? time(e, "cooldown_until") : null;
        Double health =
                e.hasNonNull("health") && e.get("health").isNumber()
                        ? e.get("health").doubleValue()
                        : null;
        Integer concurrency =
                e.hasNonNull("current_concurrency")
                        ? (int) integer(e, "current_concurrency", 0, Integer.MAX_VALUE)
                        : null;
        // Serialize first observations as well as updates across consumer partitions.
        rows.db.queryForList(
                "SELECT pg_advisory_xact_lock(hashtextextended(?,0))",
                instance + ":" + type + ":" + resource);
        var prior =
                rows.list(
                        "SELECT status FROM resource_health WHERE instance_id=? AND resource_type=?"
                                + " AND resource_id=?",
                        instance,
                        type,
                        resource);
        int applied =
                rows.db.update(
                        """
                        INSERT INTO resource_health(instance_id,resource_type,resource_id,status,health,current_concurrency,cooldown_until,updated_at)
                        VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(instance_id,resource_type,resource_id) DO UPDATE SET status=excluded.status,
                        health=excluded.health,current_concurrency=excluded.current_concurrency,cooldown_until=excluded.cooldown_until,updated_at=excluded.updated_at
                        WHERE resource_health.updated_at < excluded.updated_at
                        """,
                        instance,
                        type,
                        resource,
                        current,
                        health,
                        concurrency,
                        until,
                        at);
        if (applied == 1
                && (prior.isEmpty() || !prior.getFirst().path("status").asText().equals(current))) {
            rows.db.update(
                    "INSERT INTO"
                        + " health_changes(event_id,instance_id,resource_type,resource_id,status,health,current_concurrency,cooldown_until,observed_at)"
                        + " VALUES(?,?,?,?,?,?,?,?,?)",
                    eventId,
                    instance,
                    type,
                    resource,
                    current,
                    health,
                    concurrency,
                    until,
                    at);
        }
    }

    void rejected(String topic, int partition, long offset) {
        rows.db.update(
                "INSERT INTO rejected_events(topic,partition_id,record_offset,reason)"
                        + " VALUES(?,?,?,'invalid_event') ON CONFLICT DO NOTHING",
                topic,
                partition,
                offset);
    }

    static OffsetDateTime time(JsonNode e, String name) {
        try {
            return OffsetDateTime.ofInstant(
                    Instant.parse(Fields.text(e, name, 60)), ZoneOffset.UTC);
        } catch (java.time.format.DateTimeParseException ex) {
            throw ApiFault.invalid("Invalid event time");
        }
    }

    static String optionalText(JsonNode e, String name, int limit) {
        if (!e.hasNonNull(name) || (e.path(name).isTextual() && e.path(name).textValue().isEmpty()))
            return null;
        return Fields.text(e, name, limit);
    }

    static UUID optionalId(JsonNode e, String name) {
        String value = optionalText(e, name, 36);
        return value == null ? null : Fields.uuid(value);
    }

    static long integer(JsonNode e, String name, long min, long max) {
        var n = e.path(name);
        if (!n.isIntegralNumber()
                || !n.canConvertToLong()
                || n.longValue() < min
                || n.longValue() > max) throw ApiFault.invalid("Invalid event number");
        return n.longValue();
    }

    static String choice(JsonNode e, String key, Set<String> supported) {
        String value = Fields.text(e, key, 64);
        if (!supported.contains(value)) throw ApiFault.invalid("Invalid event classification");
        return value;
    }
}
