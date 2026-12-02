package dev.relay.platform.usage;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.awaitility.Awaitility.await;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.apache.kafka.clients.admin.Admin;
import org.apache.kafka.clients.admin.OffsetSpec;
import org.apache.kafka.common.TopicPartition;
import org.apache.kafka.common.utils.Utils;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.context.annotation.Configuration;
import org.springframework.context.annotation.Import;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.kafka.config.KafkaListenerEndpointRegistry;
import org.springframework.kafka.core.KafkaTemplate;
import org.springframework.test.context.DynamicPropertyRegistry;
import org.springframework.test.context.DynamicPropertySource;
import org.testcontainers.containers.PostgreSQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;
import org.testcontainers.kafka.KafkaContainer;

import java.math.BigDecimal;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.TimeUnit;

@Testcontainers
@SpringBootTest(
        classes = UsagePipelineIntegrationTest.Config.class,
        webEnvironment = SpringBootTest.WebEnvironment.NONE,
        properties = {
            "relay.usage.jobs-enabled=false",
            "relay.internal-token=test-internal",
            "spring.kafka.producer.properties[max.block.ms]=5000",
            "spring.kafka.producer.properties[request.timeout.ms]=3000",
            "spring.kafka.producer.properties[delivery.timeout.ms]=6000",
            "logging.level.org.apache.kafka=WARN",
            "logging.level.org.springframework.kafka=WARN"
        })
class UsagePipelineIntegrationTest {
    @Configuration(proxyBeanMethods = false)
    @EnableAutoConfiguration
    @Import({
        UsageInbox.class,
        UsageBilling.class,
        UsageKafkaConfig.class,
        UsageConsumers.class,
        UsagePublisher.class,
        UsageQueries.class,
        UsageHealth.class
    })
    static class Config {}

    @Container
    static final PostgreSQLContainer<?> postgres = new PostgreSQLContainer<>("postgres:16");

    @Container static final KafkaContainer kafka = new KafkaContainer("apache/kafka:3.9.1");

    @DynamicPropertySource
    static void environment(DynamicPropertyRegistry r) {
        r.add("spring.datasource.url", postgres::getJdbcUrl);
        r.add("spring.datasource.username", postgres::getUsername);
        r.add("spring.datasource.password", postgres::getPassword);
        r.add("spring.kafka.bootstrap-servers", kafka::getBootstrapServers);
    }

    private static final String TOPIC = "gateway-usage-events";
    @Autowired JdbcTemplate db;
    @Autowired UsageInbox inbox;
    @Autowired UsageBilling billing;
    @Autowired UsagePublisher publisher;
    @Autowired UsageQueries queries;
    @Autowired UsageHealth health;
    @Autowired ObjectMapper mapper;
    @Autowired KafkaListenerEndpointRegistry listeners;
    @Autowired KafkaTemplate<String, String> producer;

    private record Owner(long user, long key) {}

    private Owner owner() {
        long user =
                db.queryForObject(
                        "INSERT INTO users(email,display_name,password_hash,role) VALUES"
                            + " (?,'member','unused','USER') RETURNING id",
                        Long.class,
                        UUID.randomUUID() + "@test.invalid");
        db.update("INSERT INTO accounts(user_id,balance) VALUES (?,0)", user);
        long key =
                db.queryForObject(
                        "INSERT INTO api_keys(user_id,project_id,name,prefix,key_hash) VALUES"
                            + " (?,'p','test','rk',?) RETURNING id",
                        Long.class,
                        user,
                        UUID.randomUUID().toString().replace("-", "").repeat(2));
        return new Owner(user, key);
    }

    private ObjectNode event(Owner owner, long cursor, UUID id, String model) {
        ObjectNode e = mapper.createObjectNode();
        e.put("cursor", cursor)
                .put("requestId", id.toString())
                .put("userId", owner.user())
                .put("keyId", owner.key())
                .put("projectId", "p");
        e.put("model", model)
                .put("provider", "local")
                .put("upstreamModel", "fixture")
                .put("startedAt", "2025-10-08T00:00:00Z")
                .put("endedAt", "2025-10-08T00:00:01Z")
                .put("status", "SUCCESS")
                .put("httpStatus", 200)
                .put("durationMs", 1000L);
        e.put("inputTokens", 1000)
                .put("outputTokens", 500)
                .put("totalTokens", 1500)
                .put("usageStatus", "REPORTED");
        e.putArray("attempts").addObject().put("provider", "fallback-a").put("httpStatus", 503);
        e.withArray("attempts").addObject().put("provider", "local").put("httpStatus", 200);
        return e;
    }

    private long count(String table, UUID id) {
        return db.queryForObject(
                "SELECT count(*) FROM " + table + " WHERE request_id::text=?",
                Long.class,
                id.toString());
    }

    private BigDecimal balance(Owner o) {
        return db.queryForObject(
                "SELECT balance FROM accounts WHERE user_id=?", BigDecimal.class, o.user());
    }

    private static long committed(Admin admin, String group, TopicPartition partition)
            throws Exception {
        var offsets =
                admin.listConsumerGroupOffsets(group)
                        .partitionsToOffsetAndMetadata()
                        .get(5, TimeUnit.SECONDS);
        return offsets.containsKey(partition) ? offsets.get(partition).offset() : -1;
    }

    @Test
    void databaseCommitFailurePreservesOffsetAndRestartReplaysWithoutDoubleCharging()
            throws Exception {
        Owner o = owner();
        UUID id = UUID.randomUUID();
        long before = inbox.cursor();
        var raw = event(o, before + 1, id, "relay-chat");
        var page = new UsageInbox.Page(List.of(raw), before + 1);
        inbox.collect(before, page);
        inbox.collect(before, page);
        assertThat(count("usage_events", id)).isEqualTo(1);
        assertThat(count("usage_outbox", id)).isEqualTo(1);

        db.execute("CREATE TABLE test_billing_fault(request_id uuid PRIMARY KEY)");
        db.execute(
                """
                CREATE FUNCTION test_reject_commit() RETURNS trigger LANGUAGE plpgsql AS $$
                BEGIN
                  IF EXISTS (SELECT 1 FROM test_billing_fault WHERE request_id=NEW.request_id) THEN
                    RAISE EXCEPTION 'test injected deferred commit failure';
                  END IF;
                  RETURN NEW;
                END; $$
                """);
        db.execute(
                "CREATE CONSTRAINT TRIGGER test_billing_commit AFTER INSERT ON usage_settlements"
                    + " DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION"
                    + " test_reject_commit()");
        db.update("INSERT INTO test_billing_fault VALUES (?)", id);

        var partition =
                new TopicPartition(
                        TOPIC,
                        Utils.toPositive(
                                        Utils.murmur2(
                                                id.toString().getBytes(StandardCharsets.UTF_8)))
                                % 3);
        try (Admin admin = Admin.create(Map.of("bootstrap.servers", kafka.getBootstrapServers()))) {
            long endBefore =
                    admin.listOffsets(Map.of(partition, OffsetSpec.latest()))
                            .all()
                            .get(8, TimeUnit.SECONDS)
                            .get(partition)
                            .offset();
            // Other completed test events can remain in this otherwise disabled publisher's queue.
            while (publisher.publishOne()) {}
            await().atMost(Duration.ofSeconds(40))
                    .untilAsserted(
                            () -> {
                                assertThat(count("usage_statistics", id)).isEqualTo(1);
                                assertThat(
                                                db.queryForObject(
                                                        "SELECT count(*) FROM usage_consumer_errors"
                                                            + " WHERE group_id=? AND request_id=?"
                                                            + " AND recovered_at IS NULL",
                                                        Long.class,
                                                        UsageConsumers.BILLING,
                                                        id.toString()))
                                        .isEqualTo(1);
                            });
            assertThat(count("ledger_entries", id)).isZero();
            assertThat(count("usage_settlements", id)).isZero();
            assertThat(balance(o)).isEqualByComparingTo("0");
            long failedOffset =
                    db.queryForObject(
                            "SELECT message_offset FROM usage_consumer_errors WHERE group_id=? AND"
                                + " request_id=?",
                            Long.class,
                            UsageConsumers.BILLING,
                            id.toString());
            assertThat(failedOffset).isGreaterThanOrEqualTo(endBefore);
            assertThat(committed(admin, UsageConsumers.BILLING, partition))
                    .isLessThanOrEqualTo(failedOffset);
            await().atMost(Duration.ofSeconds(10))
                    .until(
                            () ->
                                    committed(admin, UsageConsumers.ANALYTICS, partition)
                                            > failedOffset);

            var listener = listeners.getListenerContainer("usageBilling");
            listener.stop();
            db.update("DELETE FROM test_billing_fault WHERE request_id=?", id);
            listener.start();
            await().atMost(Duration.ofSeconds(45))
                    .untilAsserted(
                            () -> {
                                assertThat(committed(admin, UsageConsumers.BILLING, partition))
                                        .isGreaterThan(failedOffset);
                                assertThat(count("ledger_entries", id)).isEqualTo(1);
                                assertThat(balance(o)).isEqualByComparingTo("-2.000000");
                                assertThat(
                                                db.queryForObject(
                                                        "SELECT recovered_at IS NOT NULL FROM"
                                                            + " usage_consumer_errors WHERE"
                                                            + " group_id=? AND request_id=?",
                                                        Boolean.class,
                                                        UsageConsumers.BILLING,
                                                        id.toString()))
                                        .isTrue();
                            });

            inbox.replay(id, o.user());
            assertThat(publisher.publishOne()).isTrue();
            var duplicate =
                    producer.send(TOPIC, partition.partition(), id.toString(), raw.toString())
                            .get(10, TimeUnit.SECONDS)
                            .getRecordMetadata();
            await().atMost(Duration.ofSeconds(25))
                    .until(
                            () ->
                                    committed(admin, UsageConsumers.BILLING, partition)
                                                    > duplicate.offset()
                                            && committed(admin, UsageConsumers.ANALYTICS, partition)
                                                    > duplicate.offset());
            assertThat(count("usage_statistics", id)).isEqualTo(1);
            assertThat(count("ledger_entries", id)).isEqualTo(1);
            assertThat(count("usage_settlements", id)).isEqualTo(1);
            assertThat(balance(o)).isEqualByComparingTo("-2.0");
        }
    }

    @Test
    void pinsPriceAtStartMetersExceptionalCallAndLeavesUnreliableUsageForReview() {
        Owner o = owner();
        Owner other = owner();
        String alias = "history-" + UUID.randomUUID();
        long model =
                db.queryForObject(
                        "INSERT INTO models(code,alias,display_name,category,description,protocol)"
                            + " VALUES (?,?,'m','chat','m','OPENAI') RETURNING id",
                        Long.class,
                        alias,
                        alias);
        long price =
                db.queryForObject(
                        "INSERT INTO model_prices(model_id,input_price,output_price,effective_at)"
                            + " VALUES (?,1,4,'2025-10-01T00:00:00Z') RETURNING id",
                        Long.class,
                        model);
        db.update(
                "INSERT INTO model_prices(model_id,input_price,output_price,effective_at) VALUES"
                    + " (?,3,9,'2025-10-09T00:00:00Z')",
                model);
        long pos = inbox.cursor();
        UUID id = UUID.randomUUID();
        var main = event(o, pos + 1, id, alias).put("status", "TIMEOUT").put("httpStatus", 504);
        var estimated = event(o, pos + 2, UUID.randomUUID(), alias).put("usageStatus", "ESTIMATED");
        var partial = event(o, pos + 3, UUID.randomUUID(), alias).putNull("outputTokens");
        var missing =
                event(o, pos + 4, UUID.randomUUID(), alias)
                        .put("usageStatus", "MISSING")
                        .putNull("inputTokens")
                        .putNull("outputTokens")
                        .putNull("totalTokens");
        var unknownPrice = event(o, pos + 5, UUID.randomUUID(), "absent-model");
        var items = List.of(main, estimated, partial, missing, unknownPrice);
        inbox.collect(pos, new UsageInbox.Page(List.copyOf(items), pos + 5));
        for (var item : items) {
            var eventId = UUID.fromString(item.get("requestId").asText());
            billing.settle(eventId);
            billing.analyze(eventId);
        }
        assertThat(balance(o)).isEqualByComparingTo("-3.0");
        assertThat(
                        db.queryForObject(
                                "SELECT price_id FROM usage_settlements WHERE request_id=?",
                                Long.class,
                                id))
                .isEqualTo(price);
        assertThat(queries.settlements(o.user(), Map.of("status", "NEEDS_REVIEW")).total())
                .isEqualTo(4);
        assertThat(
                        queries.usage(o.user(), Map.of("status", "TIMEOUT"))
                                .items()
                                .getFirst()
                                .get("attempts")
                                .size())
                .isEqualTo(2);
        assertThat(
                        queries.bills(o.user(), Map.of("month", "2025-10"))
                                .items()
                                .getFirst()
                                .get("amount"))
                .isEqualTo(new BigDecimal("3.000000"));
        assertThat(queries.bills(other.user(), Map.of("userId", String.valueOf(o.user()))).total())
                .isZero();
        assertThat(queries.usage(other.user(), Map.of("keyId", String.valueOf(o.key()))).total())
                .isZero();
        assertThatThrownBy(() -> queries.keyStats(other.user(), o.key(), Map.of()))
                .hasMessageContaining("404");
        var totals = queries.keyStats(o.user(), o.key(), Map.of());
        assertThat(totals)
                .containsEntry("requestCount", 5L)
                .containsEntry("errorCount", 1L)
                .containsEntry("missingCount", 1L)
                .containsEntry("partialCount", 1L)
                .containsEntry("estimatedCount", 1L);
    }

    @Test
    void preDispatchRejectionsAreFreeButAnAttemptedOrAmbiguousCallRequiresReview() {
        Owner o = owner();
        long cursor = inbox.cursor();
        UUID rejected = UUID.randomUUID();
        var first =
                event(o, cursor + 1, rejected, "relay-chat")
                        .put("status", "FAILED")
                        .put("httpStatus", 429)
                        .put("provider", "")
                        .put("upstreamModel", "")
                        .put("usageStatus", "MISSING")
                        .putNull("inputTokens")
                        .putNull("outputTokens")
                        .putNull("totalTokens");
        first.putArray("attempts");
        var attempted =
                first.deepCopy()
                        .put("cursor", cursor + 2)
                        .put("requestId", UUID.randomUUID().toString());
        attempted.withArray("attempts").addObject().put("httpStatus", 429);
        var unknown =
                first.deepCopy()
                        .put("cursor", cursor + 3)
                        .put("requestId", UUID.randomUUID().toString());
        unknown.remove("attempts");
        inbox.collect(cursor, new UsageInbox.Page(List.of(first, attempted, unknown), cursor + 3));
        for (var raw : List.of(first, attempted, unknown))
            billing.settle(UUID.fromString(raw.get("requestId").asText()));
        assertThat(
                        db.queryForObject(
                                "SELECT reason FROM usage_settlements WHERE request_id=? AND"
                                    + " status='NO_CHARGE'",
                                String.class,
                                rejected))
                .isEqualTo("REJECTED_BEFORE_DISPATCH");
        assertThat(queries.settlements(o.user(), Map.of("status", "NEEDS_REVIEW")).total())
                .isEqualTo(2);
        assertThat(count("ledger_entries", rejected)).isZero();
        assertThat(balance(o)).isEqualByComparingTo("0");
    }

    @Test
    void brokerOutageKeepsCheckpointAndOutboxRecoverableUntilBothGroupsCatchUp() {
        while (publisher.publishOne()) {}
        Owner o = owner();
        long cursor = inbox.cursor();
        UUID id = UUID.randomUUID();
        inbox.collect(
                cursor,
                new UsageInbox.Page(List.of(event(o, cursor + 1, id, "relay-chat")), cursor + 1));
        var docker = kafka.getDockerClient();
        docker.pauseContainerCmd(kafka.getContainerId()).exec();
        try {
            assertThat(publisher.publishOne()).isFalse();
            var state = health.snapshot();
            assertThat(state).containsEntry("cursor", cursor + 1).containsEntry("failedOutbox", 1L);
            var failed = (List<?>) state.get("outboxErrors");
            assertThat(failed).hasSize(1);
            var groups = (List<?>) state.get("groups");
            assertThat(groups)
                    .allMatch(
                            g ->
                                    ((UsageHealth.GroupLag) g).lag() == null
                                            && ((UsageHealth.GroupLag) g).error() != null);
            assertThat(count("usage_events", id)).isEqualTo(1);
            assertThat(count("ledger_entries", id)).isZero();
        } finally {
            docker.unpauseContainerCmd(kafka.getContainerId()).exec();
        }
        await().atMost(Duration.ofSeconds(45)).until(publisher::publishOne);
        await().atMost(Duration.ofSeconds(45))
                .untilAsserted(
                        () -> {
                            assertThat(count("usage_statistics", id)).isEqualTo(1);
                            assertThat(count("ledger_entries", id)).isEqualTo(1);
                            assertThat(balance(o)).isEqualByComparingTo("-2.000000");
                            var recovered = health.snapshot();
                            assertThat(recovered).containsEntry("failedOutbox", 0L);
                            var groups = (List<?>) recovered.get("groups");
                            assertThat(groups)
                                    .hasSize(2)
                                    .allMatch(
                                            g ->
                                                    Long.valueOf(0L)
                                                            .equals(
                                                                    ((UsageHealth.GroupLag) g)
                                                                            .lag()));
                        });
    }

    @Test
    void invalidCollectorPageRollsBackEventsOutboxAndCheckpointTogether() {
        Owner o = owner();
        long checkpoint = inbox.cursor();
        UUID id = UUID.randomUUID();
        var raw = event(o, checkpoint + 1, id, "relay-chat");
        var untrustedCursor = new UsageInbox.Page(List.of(raw), checkpoint + 10);
        assertThatThrownBy(() -> inbox.collect(checkpoint, untrustedCursor))
                .isInstanceOf(IllegalArgumentException.class);
        assertThat(inbox.cursor()).isEqualTo(checkpoint);
        assertThat(count("usage_events", id)).isZero();
        assertThat(count("usage_outbox", id)).isZero();
    }
}
