package dev.relay.platform.usage;

import org.apache.kafka.clients.admin.Admin;
import org.apache.kafka.clients.admin.AdminClientConfig;
import org.apache.kafka.clients.admin.OffsetSpec;
import org.apache.kafka.common.TopicPartition;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.kafka.core.KafkaAdmin;
import org.springframework.stereotype.Service;

import java.time.Duration;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.TimeUnit;

@Service
class UsageHealth {
    record GroupLag(String groupId, Long lag, String error) {}

    private final JdbcTemplate db;
    private final KafkaAdmin broker;
    private final String topic;

    UsageHealth(
            JdbcTemplate db,
            KafkaAdmin broker,
            @Value("${relay.usage.topic:gateway-usage-events}") String topic) {
        this.db = db;
        this.broker = broker;
        this.topic = topic;
    }

    Map<String, Object> snapshot() {
        Map<String, Object> status =
                new LinkedHashMap<>(
                        db.queryForMap(
                                """
SELECT cursor_value AS cursor,last_collection_at AS "lastCollectionAt",last_error AS "lastCollectionError",
   (SELECT count(*) FROM usage_outbox WHERE published_at IS NULL) AS "pendingOutbox",
   (SELECT count(*) FROM usage_outbox WHERE published_at IS NULL AND last_error IS NOT NULL) AS "failedOutbox",
   (SELECT count(*) FROM usage_outbox WHERE published_at IS NOT NULL) AS "publishedOutbox",
   (SELECT count(*) FROM usage_events e LEFT JOIN usage_settlements s USING(request_id)
    WHERE s.status IS NULL OR s.status='NEEDS_REVIEW') AS "pendingSettlements",
   (SELECT count(*) FROM usage_consumer_errors WHERE recovered_at IS NULL) AS "failedMessages"
FROM collector_checkpoints WHERE source='gateway'
"""));
        status.put(
                "errors",
                db.queryForList(
                        """
SELECT group_id AS "groupId",request_id AS "requestId",topic,partition_id AS partition,message_offset AS "offset",
    reason,attempts,created_at AS "createdAt",recovered_at AS "recoveredAt"
FROM usage_consumer_errors ORDER BY last_seen_at DESC LIMIT 50
"""));
        status.put(
                "outboxErrors",
                db.queryForList(
                        """
SELECT request_id AS "requestId",attempts,last_error AS reason,available_at AS "nextAttemptAt"
FROM usage_outbox WHERE published_at IS NULL AND last_error IS NOT NULL ORDER BY available_at LIMIT 50
"""));
        status.put("groups", lag());
        return status;
    }

    private List<GroupLag> lag() {
        var config = new HashMap<>(broker.getConfigurationProperties());
        config.put(AdminClientConfig.DEFAULT_API_TIMEOUT_MS_CONFIG, 2500);
        config.put(AdminClientConfig.REQUEST_TIMEOUT_MS_CONFIG, 2000);
        List<String> groups = List.of(UsageConsumers.BILLING, UsageConsumers.ANALYTICS);
        List<GroupLag> result = new ArrayList<>();
        Admin admin = Admin.create(config);
        try {
            var description =
                    admin.describeTopics(List.of(topic))
                            .allTopicNames()
                            .get(3, TimeUnit.SECONDS)
                            .get(topic);
            Map<TopicPartition, OffsetSpec> ends = new HashMap<>();
            Map<TopicPartition, OffsetSpec> starts = new HashMap<>();
            for (var part : description.partitions()) {
                var tp = new TopicPartition(topic, part.partition());
                ends.put(tp, OffsetSpec.latest());
                starts.put(tp, OffsetSpec.earliest());
            }
            var end = admin.listOffsets(ends).all().get(3, TimeUnit.SECONDS);
            var start = admin.listOffsets(starts).all().get(3, TimeUnit.SECONDS);
            for (String group : groups) {
                try {
                    var commits =
                            admin.listConsumerGroupOffsets(group)
                                    .partitionsToOffsetAndMetadata()
                                    .get(3, TimeUnit.SECONDS);
                    long lag = 0;
                    for (var tp : ends.keySet()) {
                        long offset =
                                commits.containsKey(tp)
                                        ? commits.get(tp).offset()
                                        : start.get(tp).offset();
                        lag +=
                                Math.max(
                                        0L,
                                        end.get(tp).offset()
                                                - Math.max(start.get(tp).offset(), offset));
                    }
                    result.add(new GroupLag(group, lag, null));
                } catch (Exception ex) {
                    result.add(new GroupLag(group, null, UsagePipeline.reason(ex)));
                }
            }
        } catch (Exception ex) {
            return groups.stream()
                    .map(g -> new GroupLag(g, null, UsagePipeline.reason(ex)))
                    .toList();
        } finally {
            admin.close(Duration.ofMillis(300));
        }
        return result;
    }
}
