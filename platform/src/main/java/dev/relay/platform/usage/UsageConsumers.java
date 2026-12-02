package dev.relay.platform.usage;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;

import org.springframework.amqp.core.Message;
import org.springframework.amqp.rabbit.annotation.RabbitListener;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Component;
import org.springframework.transaction.support.TransactionTemplate;

import java.io.IOException;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.HexFormat;
import java.util.UUID;

@Component
class UsageConsumers {
    private final UsageBilling billing;
    private final JdbcTemplate db;
    private final ObjectMapper mapper;
    private final TransactionTemplate transaction;

    UsageConsumers(
            UsageBilling billing,
            JdbcTemplate db,
            ObjectMapper mapper,
            TransactionTemplate transaction) {
        this.billing = billing;
        this.db = db;
        this.mapper = mapper;
        this.transaction = transaction;
    }

    @RabbitListener(
            id = "usageBilling",
            queues = UsageTopology.BILLING,
            autoStartup = "${relay.usage.listeners-enabled:true}")
    public void bill(Message message) {
        consume(UsageTopology.BILLING, message);
    }

    @RabbitListener(
            id = "usageAnalytics",
            queues = UsageTopology.ANALYTICS,
            autoStartup = "${relay.usage.listeners-enabled:true}")
    public void analyze(Message message) {
        consume(UsageTopology.ANALYTICS, message);
    }

    private void consume(String queue, Message message) {
        String messageId =
                UsageEvent.canonicalRequestId(message.getMessageProperties().getMessageId());
        try {
            UUID id = validate(message, messageId);
            // The listener container ACKs only after the business and progress transaction commits.
            transaction.executeWithoutResult(
                    tx -> {
                        if (!Boolean.TRUE.equals(
                                db.queryForObject(
                                        "SELECT EXISTS (SELECT FROM usage_events WHERE"
                                            + " request_id=?)",
                                        Boolean.class,
                                        id))) {
                            throw new IllegalArgumentException(
                                    "No corresponding persisted usage event");
                        }
                        if (queue.equals(UsageTopology.BILLING)) billing.settle(id);
                        else billing.analyze(id);
                        db.update(
                                """
                                UPDATE usage_delivery_errors SET recovered_at=clock_timestamp()
                                WHERE queue_name=? AND request_id=? AND recovered_at IS NULL
                                """,
                                queue,
                                id.toString());
                        db.update(
                                """
INSERT INTO usage_listener_progress(queue_name,last_success_at) VALUES (?,clock_timestamp())
ON CONFLICT(queue_name) DO UPDATE SET last_success_at=greatest(usage_listener_progress.last_success_at,excluded.last_success_at)
""",
                                queue);
                    });
        } catch (RuntimeException ex) {
            try {
                String key = messageId == null ? "body/" + digest(message.getBody()) : messageId;
                db.update(
                        """
INSERT INTO usage_delivery_errors(queue_name,failure_key,request_id,reason) VALUES (?,?,?,?)
ON CONFLICT(queue_name,failure_key) DO UPDATE SET attempts=usage_delivery_errors.attempts+1,
   reason=excluded.reason,last_seen_at=now(),recovered_at=NULL
""",
                        queue,
                        key,
                        messageId,
                        UsagePipeline.reason(ex));
            } catch (RuntimeException storageFailure) {
                ex.addSuppressed(storageFailure);
            }
            throw ex;
        }
    }

    private UUID validate(Message message, String messageId) {
        try {
            JsonNode event = mapper.readTree(message.getBody());
            if (event == null
                    || !event.isObject()
                    || !event.path("requestId").isTextual()
                    || !event.path("cursor").isIntegralNumber()
                    || event.path("cursor").asLong() <= 0
                    || !event.path("usageStatus").isTextual()
                    || !event.path("status").isTextual()) {
                throw new IllegalArgumentException("Invalid usage event envelope");
            }
            String id = UsageEvent.canonicalRequestId(event.get("requestId").textValue());
            if (id == null) throw new IllegalArgumentException("Invalid usage requestId");
            if (!id.equals(messageId))
                throw new IllegalArgumentException("Message ID differs from requestId");
            return UUID.fromString(id);
        } catch (IOException ex) {
            throw new IllegalArgumentException("Malformed usage event JSON");
        }
    }

    private static String digest(byte[] bytes) {
        try {
            return HexFormat.of().formatHex(MessageDigest.getInstance("SHA-256").digest(bytes));
        } catch (NoSuchAlgorithmException ex) {
            throw new IllegalStateException(ex);
        }
    }
}
