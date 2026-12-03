package dev.relay.platform;

import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.stereotype.Repository;
import org.springframework.transaction.annotation.Transactional;

import java.time.Instant;
import java.nio.charset.StandardCharsets;
import org.springframework.http.HttpStatus;
import java.util.Map;
import java.util.UUID;

@Repository
class ConfigStore {
    static final int MAX_SNAPSHOT_BYTES=900 * 1024;
    private final Rows rows;
    private final int offlineAfterSeconds;

    ConfigStore(Rows rows, @Value("${relay.gateway-offline-after-seconds:60}") int offlineAfterSeconds) {
        this.rows = rows;
        if (offlineAfterSeconds < 1) throw new IllegalArgumentException("Gateway offline timeout must be positive");
        this.offlineAfterSeconds = offlineAfterSeconds;
    }

    // All configuration writers acquire this lock before touching business rows. The
    // version and every array in the resulting snapshot describe one committed view.
    long nextVersion() {
        return rows.db.queryForObject(
                "UPDATE config_state SET version=version+1 RETURNING version", Long.class);
    }

    void snapshot(long version, String resource, UUID id, String operation) {
        UUID event = UUID.randomUUID();
        ObjectNode state = rows.json.createObjectNode();
        state.put("schema_version", 1)
                .put("kind", "snapshot")
                .put("event_id", event.toString())
                .put("version", version)
                .put("created_at", Instant.now().toString());
        state.putObject("change")
                .put("resource", resource)
                .put("id", id.toString())
                .put("operation", operation);
        array(state, "members", "SELECT id,enabled FROM members ORDER BY id");
        array(
                state,
                "keys",
                "SELECT id,member_id,key_hash,enabled FROM relay_keys WHERE enabled ORDER BY id");
        array(
                state,
                "pools",
                "SELECT id,name,base_url,headers,secret_headers_enc,enabled FROM pools WHERE NOT deleted ORDER BY id");
        array(
                state,
                "accounts",
                "SELECT a.id,a.pool_id,a.owner_id,a.name,a.secret_enc,a.max_concurrency,a.enabled"
                    + " FROM accounts a JOIN pools p ON a.pool_id=p.id WHERE NOT a.deleted AND NOT"
                    + " p.deleted ORDER BY a.id");
        array(state, "models", "SELECT id,name,enabled FROM models WHERE NOT deleted ORDER BY id");
        array(
                state,
                "mappings",
                "SELECT"
                    + " m.id,m.model_id,m.pool_id,m.protocol,m.upstream_model,m.capabilities,m.enabled"
                    + " FROM mappings m JOIN pools p ON p.id=m.pool_id JOIN models d ON"
                    + " d.id=m.model_id WHERE NOT m.deleted AND NOT p.deleted AND NOT d.deleted"
                    + " ORDER BY m.id");
        String payload=state.toString();
        if(payload.getBytes(StandardCharsets.UTF_8).length>MAX_SNAPSHOT_BYTES)
            throw new ApiFault(HttpStatus.PAYLOAD_TOO_LARGE,"configuration_too_large","Configuration snapshot exceeds 900 KiB");
        rows.db.update(
                "INSERT INTO config_outbox(version,event_id,payload) VALUES(?,?,?)",
                version,
                event,
                payload);
    }

    private void array(ObjectNode snapshot, String key, String query) {
        snapshot.putArray(key).addAll(rows.list(query));
    }

    Map<String, Object> status() {
        var versions =
                rows.db.queryForMap(
                        "SELECT version,(SELECT coalesce(max(version),0) FROM config_outbox WHERE"
                                + " published_at IS NOT NULL) published_version FROM config_state");
        versions.put(
                "instances",
                rows.list(
                        """
                        SELECT i.instance_id,i.boot_id,i.boot_started_at,i.last_seen_at,i.config_version,
                            coalesce(i.last_seen_at BETWEEN statement_timestamp() - (? * interval '1 second')
                                AND statement_timestamp(),false) AS online,
                            a.version,a.status,a.occurred_at AS observed_at,a.message AS error
                        FROM gateway_instances i LEFT JOIN instance_ack a
                            ON a.instance_id=i.instance_id AND a.boot_id=i.boot_id AND a.boot_started_at=i.boot_started_at
                        ORDER BY i.instance_id
                        """, offlineAfterSeconds));
        return versions;
    }

    @Transactional
    public Map<String, Object> republish(Identity.Actor actor) {
        actor.admin();
        snapshot(nextVersion(), "config", new UUID(0L, 0L), "republish");
        return status();
    }
}
