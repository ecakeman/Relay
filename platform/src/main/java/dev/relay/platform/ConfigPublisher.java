package dev.relay.platform;

import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.kafka.core.KafkaTemplate;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Component;
import org.springframework.transaction.support.TransactionTemplate;

import java.util.concurrent.TimeUnit;

@Component
class ConfigPublisher {
    private static final Logger log = LoggerFactory.getLogger(ConfigPublisher.class);
    private final Rows rows;
    private final KafkaTemplate<String, String> kafka;
    private final TransactionTemplate tx;

    ConfigPublisher(Rows rows, KafkaTemplate<String, String> kafka, TransactionTemplate tx) {
        this.rows = rows;
        this.kafka = kafka;
        this.tx = tx;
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
                        "SELECT version,payload FROM config_outbox WHERE published_at IS NULL ORDER"
                                + " BY version LIMIT 1",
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
}
