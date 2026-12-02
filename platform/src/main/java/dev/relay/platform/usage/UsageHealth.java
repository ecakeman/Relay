package dev.relay.platform.usage;

import org.springframework.amqp.rabbit.core.RabbitTemplate;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Service;

import java.time.OffsetDateTime;
import java.util.List;
import java.util.UUID;

@Service
class UsageHealth {
    record QueueState(
            String queue,
            Long ready,
            String deadLetterQueue,
            Long deadLetterReady,
            OffsetDateTime lastSuccessAt,
            String error) {}

    record ConsumerError(
            String queue,
            String requestId,
            String reason,
            int attempts,
            OffsetDateTime createdAt,
            OffsetDateTime recoveredAt) {}

    record PublishError(
            UUID requestId, int attempts, String reason, OffsetDateTime nextAttemptAt) {}

    record Snapshot(
            long cursor,
            OffsetDateTime lastCollectionAt,
            String lastCollectionError,
            long pendingOutbox,
            long failedOutbox,
            long publishedOutbox,
            long pendingSettlements,
            long failedMessages,
            long quarantinedRecords,
            List<QueueState> queues,
            List<ConsumerError> errors,
            List<PublishError> outboxErrors) {}

    private final JdbcTemplate db;
    private final RabbitTemplate rabbit;

    UsageHealth(JdbcTemplate db, RabbitTemplate rabbit) {
        this.db = db;
        this.rabbit = rabbit;
    }

    Snapshot snapshot() {
        List<QueueState> queues = UsageTopology.QUEUES.stream().map(this::queueState).toList();
        var errors =
                db.query(
                        """
SELECT queue_name,request_id,reason,attempts,created_at,recovered_at FROM usage_delivery_errors
ORDER BY last_seen_at DESC LIMIT 50
""",
                        (r, n) ->
                                new ConsumerError(
                                        r.getString(1),
                                        r.getString(2),
                                        r.getString(3),
                                        r.getInt(4),
                                        r.getObject(5, OffsetDateTime.class),
                                        r.getObject(6, OffsetDateTime.class)));
        var failed =
                db.query(
                        """
SELECT request_id,attempts,last_error,available_at FROM usage_outbox
WHERE published_at IS NULL AND last_error IS NOT NULL ORDER BY available_at LIMIT 50
""",
                        (r, n) ->
                                new PublishError(
                                        r.getObject(1, UUID.class),
                                        r.getInt(2),
                                        r.getString(3),
                                        r.getObject(4, OffsetDateTime.class)));
        return db.queryForObject(
                """
SELECT cursor_value,last_collection_at,last_error,
    (SELECT count(*) FROM usage_outbox WHERE published_at IS NULL),
    (SELECT count(*) FROM usage_outbox WHERE published_at IS NULL AND last_error IS NOT NULL),
    (SELECT count(*) FROM usage_outbox WHERE published_at IS NOT NULL),
    (SELECT count(*) FROM usage_events e LEFT JOIN usage_settlements s USING(request_id)
     WHERE s.status IS NULL OR s.status='NEEDS_REVIEW'),
    (SELECT count(*) FROM usage_delivery_errors WHERE recovered_at IS NULL),
    (SELECT count(*) FROM usage_quarantine)
FROM collector_checkpoints WHERE source='gateway'
""",
                (r, n) ->
                        new Snapshot(
                                r.getLong(1),
                                r.getObject(2, OffsetDateTime.class),
                                r.getString(3),
                                r.getLong(4),
                                r.getLong(5),
                                r.getLong(6),
                                r.getLong(7),
                                r.getLong(8),
                                r.getLong(9),
                                queues,
                                errors,
                                failed));
    }

    private QueueState queueState(String queue) {
        String dead = queue + ".dlq";
        var success =
                db
                        .query(
                                "SELECT last_success_at FROM usage_listener_progress WHERE"
                                    + " queue_name=?",
                                (r, n) -> r.getObject(1, OffsetDateTime.class),
                                queue)
                        .stream()
                        .findFirst()
                        .orElse(null);
        Long ready = null;
        try {
            ready =
                    rabbit.execute(
                            channel -> (long) channel.queueDeclarePassive(queue).getMessageCount());
            Long deadReady =
                    rabbit.execute(
                            channel -> (long) channel.queueDeclarePassive(dead).getMessageCount());
            return new QueueState(queue, ready, dead, deadReady, success, null);
        } catch (RuntimeException ex) {
            return new QueueState(queue, ready, dead, null, success, UsagePipeline.reason(ex));
        }
    }
}
