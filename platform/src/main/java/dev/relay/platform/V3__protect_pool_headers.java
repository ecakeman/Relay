package dev.relay.platform;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.flywaydb.core.api.migration.BaseJavaMigration;
import org.flywaydb.core.api.migration.Context;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.SingleConnectionDataSource;
import org.springframework.stereotype.Component;

import java.nio.charset.StandardCharsets;
import java.util.UUID;

/** Registered as a Flyway JavaMigration bean to share the configured application master key. */
@Component
class V3__protect_pool_headers extends BaseJavaMigration {
    private final Credentials credentials;
    private final ObjectMapper json;

    V3__protect_pool_headers(Credentials credentials, ObjectMapper json) {
        this.credentials = credentials;
        this.json = json;
    }

    @Override
    public void migrate(Context context) {
        var db = new JdbcTemplate(new SingleConnectionDataSource(context.getConnection(), true));
        db.setFetchSize(16);
        db.queryForList("SELECT version FROM config_state FOR UPDATE");
        db.queryForList("SELECT pg_advisory_xact_lock(82055103)");
        db.execute(
                """
                ALTER TABLE pools ADD COLUMN secret_headers_enc text,
                    ADD COLUMN secret_header_names jsonb NOT NULL DEFAULT '[]',
                    ADD CHECK (jsonb_typeof(secret_header_names)='array' AND
                               (secret_headers_enc IS NULL)=(secret_header_names='[]'::jsonb))
                """);
        db.execute("ALTER TABLE config_outbox ADD COLUMN superseded_at timestamptz");
        if (!Boolean.TRUE.equals(
                db.queryForObject(
                        """
SELECT EXISTS(SELECT 1 FROM config_outbox) OR EXISTS(SELECT 1 FROM pools WHERE headers<>'{}'::jsonb)
""",
                        Boolean.class))) return;

        var config = new ConfigStore(new Rows(db, json), 60);
        long version = config.nextVersion();
        db.query(
                "SELECT id,headers::text FROM pools WHERE headers<>'{}'::jsonb",
                rs -> {
                    UUID pool = rs.getObject(1, UUID.class);
                    var headers = legacyHeaders(readObject(rs.getString(2)));
                    var names = json.createArrayNode();
                    headers.fieldNames().forEachRemaining(names::add);
                    db.update(
                            """
UPDATE pools SET headers='{}',secret_headers_enc=?,secret_header_names=?::jsonb,config_version=? WHERE id=?
""",
                            credentials.sealPoolHeaders(pool, headers),
                            names.toString(),
                            version,
                            pool);
                });
        // Historical snapshots may contain a different value, or a pool that has since been
        // withdrawn.
        db.query(
                "SELECT version,payload FROM config_outbox ORDER BY version",
                rs -> {
                    var snapshot = readObject(rs.getString(2));
                    if (!snapshot.path("pools").isArray()) throw invalidSnapshot();
                    for (var node : snapshot.path("pools")) {
                        if (!(node instanceof ObjectNode pool)) throw invalidSnapshot();
                        var headers = legacyHeaders(pool.get("headers"));
                        pool.put(
                                "secret_headers_enc",
                                credentials.sealPoolHeaders(Fields.id(pool, "id"), headers));
                        pool.putObject("headers");
                    }
                    String payload = snapshot.toString();
                    boolean oversized =
                            payload.getBytes(StandardCharsets.UTF_8).length
                                    > ConfigStore.MAX_SNAPSHOT_BYTES;
                    db.update(
                            """
UPDATE config_outbox SET payload=?,
    superseded_at=CASE WHEN published_at IS NULL AND ? THEN statement_timestamp() END
WHERE version=?
""",
                            payload,
                            oversized,
                            rs.getLong(1));
                });
        config.snapshot(version, "config", new UUID(0L, 0L), "protect_pool_headers");
    }

    private ObjectNode legacyHeaders(com.fasterxml.jackson.databind.JsonNode value) {
        if (!(value instanceof ObjectNode headers)) throw invalidSnapshot();
        Fields.headers(headers, true);
        return headers;
    }

    private ObjectNode readObject(String text) {
        try {
            if (json.readTree(text) instanceof ObjectNode object) return object;
        } catch (com.fasterxml.jackson.core.JsonProcessingException ignored) {
            // The legacy text may contain secrets, including in parser context.
        }
        throw invalidSnapshot();
    }

    private static IllegalStateException invalidSnapshot() {
        return new IllegalStateException("Invalid legacy pool header configuration");
    }
}
