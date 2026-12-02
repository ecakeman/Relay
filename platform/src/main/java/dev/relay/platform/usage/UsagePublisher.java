package dev.relay.platform.usage;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.kafka.core.KafkaTemplate;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

import java.util.List;
import java.util.UUID;
import java.util.concurrent.TimeUnit;

@Service
class UsagePublisher {
    private record Pending(UUID id, String payload) {}

    private final JdbcTemplate db;
    private final KafkaTemplate<String, String> kafka;
    private final String topic;

    UsagePublisher(
            JdbcTemplate db,
            KafkaTemplate<String, String> kafka,
            @Value("${relay.usage.topic:gateway-usage-events}") String topic) {
        this.db = db;
        this.kafka = kafka;
        this.topic = topic;
    }

    @Transactional
    public boolean publishOne() {
        List<Pending> rows =
                db.query(
                        """
SELECT o.request_id,e.payload::text FROM usage_outbox o JOIN usage_events e USING(request_id)
WHERE o.published_at IS NULL AND o.available_at<=now() ORDER BY o.available_at,o.request_id
LIMIT 1 FOR UPDATE OF o SKIP LOCKED
""",
                        (r, n) -> new Pending(r.getObject(1, UUID.class), r.getString(2)));
        if (rows.isEmpty()) return false;
        Pending row = rows.getFirst();
        try {
            kafka.send(topic, row.id().toString(), row.payload()).get(10, TimeUnit.SECONDS);
        } catch (Exception ex) {
            if (ex instanceof InterruptedException) Thread.currentThread().interrupt();
            db.update(
                    """
UPDATE usage_outbox SET attempts=attempts+1,last_error=?,
    available_at=now()+least(60,2*(attempts+1))*interval '1 second' WHERE request_id=?
""",
                    UsagePipeline.reason(ex),
                    row.id());
            return false;
        }
        // An ACK followed by a rollback is safe: both consumers deduplicate by logical request ID.
        db.update(
                "UPDATE usage_outbox SET attempts=attempts+1,published_at=now(),last_error=NULL"
                    + " WHERE request_id=?",
                row.id());
        return true;
    }
}
