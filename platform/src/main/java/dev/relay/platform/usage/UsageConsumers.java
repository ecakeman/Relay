package dev.relay.platform.usage;

import com.fasterxml.jackson.databind.ObjectMapper;

import org.apache.kafka.clients.consumer.ConsumerRecord;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.kafka.annotation.KafkaListener;
import org.springframework.kafka.support.Acknowledgment;
import org.springframework.stereotype.Component;

import java.util.UUID;

@Component
class UsageConsumers {
    static final String BILLING = "relay-billing";
    static final String ANALYTICS = "relay-analytics";
    private final UsageBilling billing;
    private final JdbcTemplate db;
    private final ObjectMapper mapper;

    UsageConsumers(UsageBilling billing, JdbcTemplate db, ObjectMapper mapper) {
        this.billing = billing;
        this.db = db;
        this.mapper = mapper;
    }

    @KafkaListener(
            id = "usageBilling",
            groupId = BILLING,
            topics = "${relay.usage.topic:gateway-usage-events}",
            containerFactory = "usageKafkaFactory",
            autoStartup = "${relay.usage.listeners-enabled:true}",
            properties = {
                "enable.auto.commit=false",
                "auto.offset.reset=earliest",
                "max.poll.records=20"
            })
    public void bill(ConsumerRecord<String, String> record, Acknowledgment ack) {
        consume(BILLING, record, ack);
    }

    @KafkaListener(
            id = "usageAnalytics",
            groupId = ANALYTICS,
            topics = "${relay.usage.topic:gateway-usage-events}",
            containerFactory = "usageKafkaFactory",
            autoStartup = "${relay.usage.listeners-enabled:true}",
            properties = {
                "enable.auto.commit=false",
                "auto.offset.reset=earliest",
                "max.poll.records=20"
            })
    public void analyze(ConsumerRecord<String, String> record, Acknowledgment ack) {
        consume(ANALYTICS, record, ack);
    }

    private void consume(String group, ConsumerRecord<String, String> record, Acknowledgment ack) {
        UUID id;
        try {
            id = UUID.fromString(mapper.readTree(record.value()).path("requestId").asText());
            if (!id.toString().equals(record.key()))
                throw new IllegalArgumentException("Message key and requestId differ");
        } catch (Exception ex) {
            recordError(group, record, "Invalid usage event envelope");
            ack.acknowledge(); // Malformed messages are durable operator-visible failures.
            return;
        }
        try {
            if (!db.queryForObject(
                    "SELECT EXISTS(SELECT 1 FROM usage_events WHERE request_id=?)",
                    Boolean.class,
                    id)) {
                recordError(group, record, "No matching event in the durable gateway inbox");
                ack.acknowledge();
                return;
            }
            if (group.equals(BILLING)) billing.settle(id);
            else billing.analyze(id);
            db.update(
                    """
UPDATE usage_consumer_errors SET recovered_at=now() WHERE group_id=? AND topic=? AND partition_id=?
AND message_offset=? AND recovered_at IS NULL
""",
                    group,
                    record.topic(),
                    record.partition(),
                    record.offset());
        } catch (RuntimeException ex) {
            try {
                recordError(group, record, UsagePipeline.reason(ex));
            } catch (RuntimeException errorWriteFailure) {
                ex.addSuppressed(
                        errorWriteFailure); // DB outage: keep the Kafka offset uncommitted.
            }
            throw ex;
        }
        ack.acknowledge();
    }

    private void recordError(String group, ConsumerRecord<String, String> record, String reason) {
        db.update(
                """
INSERT INTO usage_consumer_errors(group_id,topic,partition_id,message_offset,request_id,reason)
VALUES (?,?,?,?,?,?) ON CONFLICT(group_id,topic,partition_id,message_offset)
DO UPDATE SET attempts=usage_consumer_errors.attempts+1,reason=excluded.reason,last_seen_at=now(),recovered_at=NULL
""",
                group,
                record.topic(),
                record.partition(),
                record.offset(),
                record.key(),
                reason);
    }
}
