package dev.relay.platform;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.flywaydb.core.Flyway;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

import java.sql.DriverManager;
import java.util.UUID;

@EnabledIfEnvironmentVariable(named = "RELAY_PLATFORM_INTEGRATION", matches = "1")
class PoolHeaderMigrationTest {
    private final ObjectMapper json = new ObjectMapper();
    private final Credentials credentials = new Credentials(System.getenv("RELAY_MASTER_KEY"));

    private void seedSnapshot(
            JdbcTemplate db, int version, boolean published, ObjectNode... pools) {
        var snapshot = json.createObjectNode().put("version", version);
        var list = snapshot.putArray("pools");
        for (var pool : pools) list.add(pool);
        db.update(
                """
                INSERT INTO config_outbox(version,event_id,payload,published_at)
                VALUES(?,?,?,CASE WHEN ? THEN now() END)
                """,
                version,
                UUID.randomUUID(),
                snapshot.toString(),
                published);
    }

    private ObjectNode legacyPool(UUID pool, String value) {
        var item = json.createObjectNode().put("id", pool.toString());
        item.putObject("headers").put("X-Tenant", value);
        return item;
    }

    private ObjectNode[] largeLegacySnapshot() {
        var pools = new ObjectNode[12];
        for (int i = 0; i < pools.length; i++) {
            var item = json.createObjectNode().put("id", UUID.randomUUID().toString());
            var headers = item.putObject("headers");
            for (int j = 0; j < 32; j++) headers.put("X-Old-" + j, "v".repeat(2048));
            pools[i] = item;
        }
        return pools;
    }

    @Test
    void upgradesCurrentDeletedPublishedAndPendingHeadersAtomicallyAndKeepsBootlessGatewaysOffline()
            throws Exception {
        String schema = "headerupgrade_" + UUID.randomUUID().toString().replace("-", "");
        String url = System.getenv("DB_URL"),
                user = System.getenv("DB_USER"),
                pass = System.getenv("DB_PASSWORD");
        try (var connection = DriverManager.getConnection(url, user, pass);
                var sql = connection.createStatement()) {
            sql.execute("CREATE SCHEMA " + schema);
            try {
                var ds =
                        new DriverManagerDataSource(
                                url + (url.contains("?") ? "&" : "?") + "currentSchema=" + schema,
                                user,
                                pass);
                Flyway.configure().dataSource(ds).schemas(schema).target("2").load().migrate();
                var db = new JdbcTemplate(ds);
                UUID active = UUID.randomUUID(), deleted = UUID.randomUUID();
                db.update(
                        "INSERT INTO pools(id,name,base_url,headers,config_version,deleted)"
                            + " VALUES(?,?,'https://a',?::jsonb,3,false),(?,?,'https://d',?::jsonb,3,true)",
                        active,
                        "active",
                        legacyPool(active, "fixture-secret-current").get("headers").toString(),
                        deleted,
                        "withdrawn",
                        legacyPool(deleted, "fixture-secret-withdrawn").get("headers").toString());
                db.update(
                        "INSERT INTO"
                            + " instance_ack(instance_id,version,status,received_at,occurred_at)"
                            + " VALUES('legacy',3,'applied',now(),now())");
                seedSnapshot(
                        db,
                        1,
                        true,
                        legacyPool(active, "fixture-secret-replaced"),
                        legacyPool(deleted, "fixture-secret-withdrawn"));
                seedSnapshot(db, 2, false, legacyPool(active, "fixture-secret-current"));
                seedSnapshot(db, 3, false, largeLegacySnapshot());
                db.update("UPDATE config_state SET version=3");

                var upgraded =
                        Flyway.configure()
                                .dataSource(ds)
                                .schemas(schema)
                                .target("4")
                                .javaMigrations(new V3__protect_pool_headers(credentials, json))
                                .load();
                assertThat(upgraded.migrate().migrationsExecuted).isEqualTo(2);
                assertThat(upgraded.migrate().migrationsExecuted).isZero();
                assertThat(
                                db.queryForObject(
                                        "SELECT count(*) FROM pools p WHERE row_to_json(p)::text"
                                                + " LIKE '%fixture-secret%'",
                                        Integer.class))
                        .isZero();
                assertThat(
                                db.queryForObject(
                                        "SELECT count(*) FROM config_outbox WHERE payload LIKE"
                                                + " '%fixture-secret%'",
                                        Integer.class))
                        .isZero();
                assertThat(
                                db.queryForObject(
                                        "SELECT count(*) FROM pools WHERE headers='{}' AND"
                                                + " secret_header_names='[\"X-Tenant\"]' AND"
                                                + " config_version=4",
                                        Integer.class))
                        .isEqualTo(2);
                assertThat(
                                db.queryForObject(
                                        "SELECT count(*) FROM config_outbox WHERE superseded_at IS"
                                            + " NOT NULL AND published_at IS NULL AND version=3",
                                        Integer.class))
                        .isOne();
                assertThat(
                                db.queryForObject(
                                        "SELECT count(*) FROM config_outbox WHERE published_at IS"
                                                + " NULL AND superseded_at IS NULL",
                                        Integer.class))
                        .isEqualTo(2);
                var past =
                        json.readTree(
                                db.queryForObject(
                                        "SELECT payload FROM config_outbox WHERE version=1",
                                        String.class));
                assertThat(
                                credentials
                                        .openPoolHeaders(
                                                active,
                                                past.at("/pools/0/secret_headers_enc").asText(),
                                                json)
                                        .get("X-Tenant")
                                        .asText())
                        .isEqualTo("fixture-secret-replaced");
                assertThat(
                                credentials
                                        .openPoolHeaders(
                                                deleted,
                                                past.at("/pools/1/secret_headers_enc").asText(),
                                                json)
                                        .get("X-Tenant")
                                        .asText())
                        .isEqualTo("fixture-secret-withdrawn");
                var latest =
                        json.readTree(
                                db.queryForObject(
                                        "SELECT payload FROM config_outbox WHERE version=4",
                                        String.class));
                assertThat(latest.at("/change/operation").asText())
                        .isEqualTo("protect_pool_headers");
                assertThat(latest.path("pools")).hasSize(1);
                assertThat(
                                credentials
                                        .openPoolHeaders(
                                                active,
                                                latest.at("/pools/0/secret_headers_enc").asText(),
                                                json)
                                        .get("X-Tenant")
                                        .asText())
                        .isEqualTo("fixture-secret-current");
                var config = new ConfigStore(new Rows(db, json), 60);
                assertThat(config.status().get("instances").toString())
                        .contains(
                                "legacy",
                                "\"online\":false",
                                "\"boot_id\":null",
                                "\"status\":null");
            } finally {
                sql.execute("DROP SCHEMA " + schema + " CASCADE");
            }
        }
    }

    @Test
    void oversizedCurrentSnapshotRollsBackAndCanBeRetriedAfterReducingActiveConfiguration()
            throws Exception {
        String schema = "headerretry_" + UUID.randomUUID().toString().replace("-", "");
        String url = System.getenv("DB_URL"),
                user = System.getenv("DB_USER"),
                pass = System.getenv("DB_PASSWORD");
        try (var connection = DriverManager.getConnection(url, user, pass);
                var sql = connection.createStatement()) {
            sql.execute("CREATE SCHEMA " + schema);
            try {
                var ds =
                        new DriverManagerDataSource(
                                url + (url.contains("?") ? "&" : "?") + "currentSchema=" + schema,
                                user,
                                pass);
                Flyway.configure().dataSource(ds).schemas(schema).target("2").load().migrate();
                var db = new JdbcTemplate(ds);
                var pools = largeLegacySnapshot();
                for (var pool : pools) {
                    UUID id = Fields.id(pool, "id");
                    db.update(
                            """
                            INSERT INTO pools(id,name,base_url,headers,config_version)
                            VALUES(?,?,?,?::jsonb,1)
                            """,
                            id,
                            id.toString(),
                            "https://" + id + ".test.invalid",
                            pool.get("headers").toString());
                }
                seedSnapshot(db, 1, false, pools);
                db.update("UPDATE config_state SET version=1");
                String oldPayloadDigest =
                        db.queryForObject("SELECT md5(payload) FROM config_outbox", String.class);
                assertThat(
                                db.queryForObject(
                                        "SELECT octet_length(payload) FROM config_outbox",
                                        Integer.class))
                        .isLessThan(ConfigStore.MAX_SNAPSHOT_BYTES);
                var upgraded =
                        Flyway.configure()
                                .dataSource(ds)
                                .schemas(schema)
                                .target("3")
                                .javaMigrations(new V3__protect_pool_headers(credentials, json))
                                .load();
                assertThatThrownBy(upgraded::migrate)
                        .hasRootCauseInstanceOf(ApiFault.class)
                        .hasRootCauseMessage("Configuration snapshot exceeds 900 KiB");
                assertThat(db.queryForObject("SELECT version FROM config_state", Long.class))
                        .isOne();
                assertThat(
                                db.queryForObject(
                                        "SELECT md5(payload) FROM config_outbox", String.class))
                        .isEqualTo(oldPayloadDigest);
                assertThat(
                                db.queryForObject(
                                        """
SELECT count(*) FROM pools WHERE headers->>'X-Old-31'=repeat('v',2048) AND config_version=1
""",
                                        Integer.class))
                        .isEqualTo(pools.length);
                assertThat(
                                db.queryForObject(
                                        """
SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND
    ((table_name='pools' AND column_name IN ('secret_headers_enc','secret_header_names')) OR
     (table_name='config_outbox' AND column_name='superseded_at'))
""",
                                        Integer.class))
                        .isZero();

                UUID retained = Fields.id(pools[0], "id");
                db.update("UPDATE pools SET headers='{}' WHERE id<>?", retained);
                assertThat(upgraded.migrate().migrationsExecuted).isOne();
                assertThat(db.queryForObject("SELECT version FROM config_state", Long.class))
                        .isEqualTo(2);
                assertThat(
                                db.queryForObject(
                                        "SELECT count(*) FROM config_outbox WHERE version=1 AND"
                                            + " superseded_at IS NOT NULL",
                                        Integer.class))
                        .isOne();
                assertThat(
                                db.queryForObject(
                                        "SELECT payload::jsonb#>>'{change,operation}' FROM"
                                            + " config_outbox WHERE version=2",
                                        String.class))
                        .isEqualTo("protect_pool_headers");
                var cipher =
                        db.queryForObject(
                                "SELECT secret_headers_enc FROM pools WHERE id=? AND headers='{}'",
                                String.class,
                                retained);
                assertThat(credentials.openPoolHeaders(retained, cipher, json))
                        .isEqualTo(pools[0].get("headers"));
            } finally {
                sql.execute("DROP SCHEMA " + schema + " CASCADE");
            }
        }
    }
}
