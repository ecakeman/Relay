package dev.relay.platform;

import org.apache.kafka.clients.admin.Admin;
import org.apache.kafka.clients.admin.AlterConfigOp;
import org.apache.kafka.clients.admin.ConfigEntry;
import org.apache.kafka.clients.admin.RecordsToDelete;
import org.apache.kafka.common.TopicPartition;
import org.apache.kafka.common.config.ConfigResource;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.kafka.core.KafkaAdmin;
import org.springframework.kafka.core.KafkaTemplate;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Component;
import org.springframework.transaction.support.TransactionTemplate;

import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.concurrent.TimeUnit;

@Component
class ConfigPublisher {
    private static final Logger log = LoggerFactory.getLogger(ConfigPublisher.class);
    private final Rows rows;
    private final KafkaTemplate<String, String> kafka;
    private final TransactionTemplate tx;
    private final KafkaAdmin adminConfig;

    ConfigPublisher(
            Rows rows,
            KafkaTemplate<String, String> kafka,
            TransactionTemplate tx,
            KafkaAdmin adminConfig) {
        this.rows = rows;
        this.kafka = kafka;
        this.tx = tx;
        this.adminConfig = adminConfig;
    }

    @Scheduled(fixedDelayString = "${relay.publish-delay-ms:350}")
    void publish() {
        try {
            for (int i = 0; i < 20; i++) {
                if (!Boolean.TRUE.equals(tx.execute(status -> publishNext()))) break;
            }
        } catch (RuntimeException ex) {
            log.warn("Configuration publication pending ({})", ex.getClass().getSimpleName());
        }
    }

    private boolean publishNext() {
        // Serialize publishers as well as records: compaction retains the last append.
        if (!Boolean.TRUE.equals(
                rows.db.queryForObject(
                        "SELECT pg_try_advisory_xact_lock(82055103)", Boolean.class))) return false;
        var batch =
                rows.db.query(
                        "SELECT version,payload FROM config_outbox WHERE published_at IS NULL AND"
                            + " superseded_at IS NULL ORDER BY version LIMIT 1",
                        (rs, i) -> new Pending(rs.getLong(1), rs.getString(2)));
        if (batch.isEmpty()) return false;
        Pending event = batch.getFirst();
        try {
            kafka.send("relay.config", "snapshot", event.payload()).get(15, TimeUnit.SECONDS);
        } catch (InterruptedException ex) {
            Thread.currentThread().interrupt();
            throw new IllegalStateException("Publish interrupted", ex);
        } catch (Exception ex) {
            throw new IllegalStateException("Broker confirmation pending", ex);
        }
        rows.db.update(
                "UPDATE config_outbox SET published_at=now() WHERE version=?", event.version());
        return true;
    }

    private record Pending(long version, String payload) {}

    // Retry independently of normal publication. A verified fresh complete snapshot
    // remains readable at the cutoff, even if the broker was restored between retries.
    @Scheduled(fixedDelay = 30000)
    void maintainConfigTopic() {
        try {
            tx.executeWithoutResult(status -> trimLegacySnapshots("relay.config"));
        } catch (RuntimeException ex) {
            log.warn("Legacy configuration cleanup pending ({})", ex.getClass().getSimpleName());
        }
    }

    void trimLegacySnapshots(String topic) {
        if (!Boolean.TRUE.equals(
                rows.db.queryForObject(
                        "SELECT EXISTS (SELECT 1 FROM config_outbox WHERE legacy_prefix_pending AND"
                            + " published_at IS NOT NULL)",
                        Boolean.class))) return;
        if (!Boolean.TRUE.equals(
                rows.db.queryForObject(
                        "SELECT pg_try_advisory_xact_lock(82055103)", Boolean.class))) return;
        String snapshot =
                rows.db.queryForObject(
                        "SELECT payload FROM config_outbox WHERE published_at IS NOT NULL ORDER BY"
                            + " version DESC LIMIT 1",
                        String.class);
        var admin = Admin.create(adminConfig.getConfigurationProperties());
        try {
            var metadata =
                    kafka.send(topic, "snapshot", snapshot)
                            .get(15, TimeUnit.SECONDS)
                            .getRecordMetadata();
            trimPrefix(
                    admin,
                    new TopicPartition(metadata.topic(), metadata.partition()),
                    metadata.offset());
            rows.db.update(
                    "UPDATE config_outbox SET legacy_prefix_pending=false WHERE"
                        + " legacy_prefix_pending");
        } catch (InterruptedException ex) {
            Thread.currentThread().interrupt();
            throw new IllegalStateException("Interrupted cleaning legacy configurations", ex);
        } catch (Exception ex) {
            throw new IllegalStateException("Legacy configuration cleanup pending", ex);
        } finally {
            admin.close(Duration.ofSeconds(2));
        }
    }

    private static void trimPrefix(Admin admin, TopicPartition partition, long offset)
            throws Exception {
        var topic = new ConfigResource(ConfigResource.Type.TOPIC, partition.topic());
        // DeleteRecords requires delete policy. Unlimited time and size retention
        // preserve the original compacted topic's latest snapshot during inactivity.
        var options =
                List.of(
                        new AlterConfigOp(
                                new ConfigEntry("cleanup.policy", "compact,delete"),
                                AlterConfigOp.OpType.SET),
                        new AlterConfigOp(
                                new ConfigEntry("retention.ms", "-1"), AlterConfigOp.OpType.SET),
                        new AlterConfigOp(
                                new ConfigEntry("retention.bytes", "-1"),
                                AlterConfigOp.OpType.SET));
        admin.incrementalAlterConfigs(Map.of(topic, options)).all().get(10, TimeUnit.SECONDS);
        long lowWatermark =
                admin.deleteRecords(Map.of(partition, RecordsToDelete.beforeOffset(offset)))
                        .lowWatermarks()
                        .get(partition)
                        .get(10, TimeUnit.SECONDS)
                        .lowWatermark();
        if (lowWatermark < offset)
            throw new IllegalStateException("Kafka has not trimmed the legacy prefix");
    }
}
