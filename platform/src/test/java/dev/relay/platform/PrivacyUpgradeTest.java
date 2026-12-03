package dev.relay.platform;

import static org.assertj.core.api.Assertions.assertThat;

import com.fasterxml.jackson.databind.ObjectMapper;

import org.apache.kafka.clients.admin.Admin;
import org.apache.kafka.clients.admin.NewTopic;
import org.apache.kafka.clients.admin.OffsetSpec;
import org.apache.kafka.clients.consumer.KafkaConsumer;
import org.apache.kafka.common.TopicPartition;
import org.apache.kafka.common.serialization.StringDeserializer;
import org.flywaydb.core.Flyway;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;
import org.springframework.kafka.core.KafkaAdmin;
import org.springframework.kafka.core.KafkaTemplate;
import org.springframework.transaction.annotation.Transactional;

import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.TimeUnit;

@SpringBootTest
@EnabledIfEnvironmentVariable(named = "RELAY_PLATFORM_INTEGRATION", matches = "1")
class PrivacyUpgradeTest {
    @Autowired JdbcTemplate db;
    @Autowired Credentials credentials;
    @Autowired ObjectMapper json;
    @Autowired KafkaAdmin kafkaAdmin;
    @Autowired KafkaTemplate<String, String> kafka;
    @Autowired ConfigPublisher publisher;
    @Autowired ConfigStore config;

    @Test
    void migratesDefaultNamesWithoutChangingAnExistingLogin() {
        String schema = "names_" + UUID.randomUUID().toString().replace("-", "");
        db.execute("CREATE SCHEMA " + schema);
        try {
            String url = System.getenv("DB_URL");
            var ds =
                    new DriverManagerDataSource(
                            url + (url.contains("?") ? "&" : "?") + "currentSchema=" + schema,
                            System.getenv("DB_USER"),
                            System.getenv("DB_PASSWORD"));
            var flyway =
                    Flyway.configure()
                            .dataSource(ds)
                            .schemas(schema)
                            .javaMigrations(new V3__protect_pool_headers(credentials, json));
            flyway.target("2").load().migrate();
            var old = new JdbcTemplate(ds);
            UUID id = UUID.randomUUID();
            String passwordHash = credentials.password("migration-test-only");
            old.update(
                    "INSERT INTO members(id,email,name,password_hash,role)"
                        + " VALUES(?,'prior@test.invalid','prior@test.invalid',?,'member')",
                    id,
                    passwordHash);
            old.update(
                    "INSERT INTO members(id,email,name,password_hash,role) VALUES(?,"
                        + " 'admin@test.invalid','Administrator',?,'admin')",
                    UUID.randomUUID(),
                    passwordHash);
            flyway.target("latest").load().migrate();
            assertThat(
                            old.queryForObject(
                                    "SELECT name FROM members WHERE id=? AND"
                                        + " email='prior@test.invalid' AND password_hash=?",
                                    String.class,
                                    id,
                                    passwordHash))
                    .isEqualTo("prior");
            assertThat(
                            old.queryForObject(
                                    "SELECT name FROM members WHERE role='admin'", String.class))
                    .isEqualTo("Administrator");
        } finally {
            db.execute("DROP SCHEMA " + schema + " CASCADE");
        }
    }

    @Test
    @Transactional
    void removesOnlyRecordsBeforeConfirmedSafeSnapshot() throws Exception {
        String name = "config-upgrade-" + UUID.randomUUID();
        var partition = new TopicPartition(name, 0);
        try (var admin = Admin.create(kafkaAdmin.getConfigurationProperties())) {
            admin.createTopics(
                            List.of(
                                    new NewTopic(name, 1, (short) 1)
                                            .configs(Map.of("cleanup.policy", "compact"))))
                    .all()
                    .get(10, TimeUnit.SECONDS);
            try {
                long oldOffset =
                        kafka.send(name, "snapshot", "old-format-fixture")
                                .get(10, TimeUnit.SECONDS)
                                .getRecordMetadata()
                                .offset();
                long version = config.nextVersion();
                config.snapshot(version, "config", new UUID(0L, 0L), "protect_pool_headers");
                db.update(
                        "UPDATE config_outbox SET legacy_prefix_pending=true WHERE version=?",
                        version);
                publisher.trimLegacySnapshots(name);
                assertThat(
                                admin.listOffsets(Map.of(partition, OffsetSpec.latest()))
                                        .all()
                                        .get(10, TimeUnit.SECONDS)
                                        .get(partition)
                                        .offset())
                        .isEqualTo(oldOffset + 1);

                String safe =
                        db.queryForObject(
                                "SELECT payload FROM config_outbox WHERE version=?",
                                String.class,
                                version);
                long confirmed =
                        kafka.send(name, "snapshot", safe)
                                .get(10, TimeUnit.SECONDS)
                                .getRecordMetadata()
                                .offset();
                db.update("UPDATE config_outbox SET published_at=now() WHERE version=?", version);
                publisher.trimLegacySnapshots(name);
                assertThat(
                                db.queryForObject(
                                        "SELECT legacy_prefix_pending FROM config_outbox WHERE"
                                            + " version=?",
                                        Boolean.class,
                                        version))
                        .isFalse();
                publisher.trimLegacySnapshots(name);
                long anchor = confirmed + 1;
                assertThat(
                                admin.listOffsets(Map.of(partition, OffsetSpec.earliest()))
                                        .all()
                                        .get(10, TimeUnit.SECONDS)
                                        .get(partition)
                                        .offset())
                        .isEqualTo(anchor);
                assertThat(
                                admin.listOffsets(Map.of(partition, OffsetSpec.latest()))
                                        .all()
                                        .get(10, TimeUnit.SECONDS)
                                        .get(partition)
                                        .offset())
                        .isEqualTo(anchor + 1);
                try (var reader =
                        new KafkaConsumer<>(
                                kafkaAdmin.getConfigurationProperties(),
                                new StringDeserializer(),
                                new StringDeserializer())) {
                    reader.assign(List.of(partition));
                    reader.seekToBeginning(List.of(partition));
                    var records = reader.poll(Duration.ofSeconds(10)).records(partition);
                    assertThat(records).hasSize(1);
                    assertThat(records.getFirst().value()).isEqualTo(safe);
                }
            } finally {
                admin.deleteTopics(List.of(name)).all().get(10, TimeUnit.SECONDS);
            }
        }
    }
}
