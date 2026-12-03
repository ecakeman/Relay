package dev.relay.platform.usage;

import static org.assertj.core.api.Assertions.*;
import static org.awaitility.Awaitility.await;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.flywaydb.core.Flyway;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.amqp.core.Message;
import org.springframework.amqp.core.MessageBuilder;
import org.springframework.amqp.rabbit.connection.CachingConnectionFactory;
import org.springframework.amqp.rabbit.connection.CorrelationData;
import org.springframework.amqp.rabbit.core.RabbitTemplate;
import org.springframework.amqp.rabbit.listener.RabbitListenerEndpointRegistry;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.autoconfigure.AutoConfigurations;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.boot.autoconfigure.amqp.RabbitAutoConfiguration;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.runner.ApplicationContextRunner;
import org.springframework.context.annotation.Configuration;
import org.springframework.context.annotation.Import;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.SingleConnectionDataSource;
import org.springframework.test.context.DynamicPropertyRegistry;
import org.springframework.test.context.DynamicPropertySource;
import org.testcontainers.containers.PostgreSQLContainer;
import org.testcontainers.containers.RabbitMQContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

import java.math.BigDecimal;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;

@Testcontainers
@SpringBootTest(
        classes = UsagePipelineIntegrationTest.Config.class,
        webEnvironment = SpringBootTest.WebEnvironment.NONE,
        properties = {
            "relay.usage.jobs-enabled=false",
            "relay.internal-token=isolated-test",
            "spring.rabbitmq.listener.simple.retry.initial-interval=150ms",
            "spring.rabbitmq.listener.simple.retry.max-interval=600ms"
        })
class UsagePipelineIntegrationTest {
    @Configuration(proxyBeanMethods = false)
    @EnableAutoConfiguration
    @Import({
        UsageInbox.class,
        UsageBilling.class,
        UsageTopology.class,
        UsageConsumers.class,
        UsageOutbox.class,
        UsagePublisher.class,
        UsageQueries.class,
        UsageHealth.class
    })
    static class Config {}

    @Container
    static final PostgreSQLContainer<?> postgres = new PostgreSQLContainer<>("postgres:16");

    @Container
    static final RabbitMQContainer broker =
            new RabbitMQContainer("rabbitmq:4.3.8-management")
                    .withEnv(
                            "RABBITMQ_SERVER_ADDITIONAL_ERL_ARGS",
                            "-rabbit dead_letter_worker_publisher_confirm_timeout 1000");

    @DynamicPropertySource
    static void environment(DynamicPropertyRegistry r) {
        r.add("spring.datasource.url", postgres::getJdbcUrl);
        r.add("spring.datasource.username", postgres::getUsername);
        r.add("spring.datasource.password", postgres::getPassword);
        r.add("spring.rabbitmq.host", broker::getHost);
        r.add("spring.rabbitmq.port", broker::getAmqpPort);
        r.add("spring.rabbitmq.username", broker::getAdminUsername);
        r.add("spring.rabbitmq.password", broker::getAdminPassword);
    }

    @Autowired JdbcTemplate db;
    @Autowired UsageInbox inbox;
    @Autowired UsageBilling billing;
    @Autowired UsageOutbox outbox;
    @Autowired UsagePublisher publisher;
    @Autowired UsageQueries queries;
    @Autowired UsageHealth health;
    @Autowired ObjectMapper mapper;
    @Autowired RabbitTemplate rabbit;
    @Autowired RabbitListenerEndpointRegistry listeners;

    @BeforeEach
    void finishPreviousOutbox() {
        while (publisher.publishOne()) {}
    }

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

    private ObjectNode event(Owner o, long cursor, String model) {
        var e =
                mapper.createObjectNode()
                        .put("cursor", cursor)
                        .put("requestId", UUID.randomUUID().toString())
                        .put("userId", o.user())
                        .put("keyId", o.key())
                        .put("projectId", "p")
                        .put("model", model)
                        .put("provider", "local")
                        .put("upstreamModel", "fixture")
                        .put("startedAt", "2025-10-08T00:00:00Z")
                        .put("endedAt", "2025-10-08T00:00:01Z")
                        .put("status", "SUCCESS")
                        .put("httpStatus", 200)
                        .put("durationMs", 1000L)
                        .put("inputTokens", 1000)
                        .put("outputTokens", 500)
                        .put("totalTokens", 1500)
                        .put("usageStatus", "REPORTED");
        e.putArray("attempts").addObject().put("provider", "fallback").put("httpStatus", 503);
        e.withArray("attempts").addObject().put("provider", "local").put("httpStatus", 200);
        return e;
    }

    private static UUID id(JsonNode e) {
        return UUID.fromString(e.get("requestId").textValue());
    }

    private void collect(List<? extends JsonNode> items) {
        long before = inbox.cursor();
        inbox.collect(before, GatewayPages.page(items, items.getLast().get("cursor").longValue()));
    }

    private ObjectNode collect(Owner o) {
        var e = event(o, inbox.cursor() + 1, "relay-chat");
        collect(List.of(e));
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

    private void assertChargedOnce(Owner o, UUID id) {
        assertThat(count("usage_statistics", id)).isOne();
        assertThat(count("usage_settlements", id)).isOne();
        assertThat(count("ledger_entries", id)).isOne();
        assertThat(balance(o)).isEqualByComparingTo("-2");
    }

    @Test
    void commitFailureRetriesWithBackoffThenDeadLettersBeforeOperatorReplay() throws Exception {
        Owner o = owner();
        var raw = collect(o);
        UUID id = id(raw);
        db.execute("CREATE TABLE test_billing_fault(request_id uuid PRIMARY KEY)");
        db.execute(
                """
                CREATE FUNCTION test_reject_commit() RETURNS trigger LANGUAGE plpgsql AS $$
                BEGIN
                  IF EXISTS (SELECT FROM test_billing_fault WHERE request_id=NEW.request_id) THEN
                    RAISE EXCEPTION 'injected deferred commit failure';
                  END IF;
                  RETURN NEW;
                END; $$
                """);
        db.execute(
                "CREATE CONSTRAINT TRIGGER test_billing_commit AFTER INSERT ON usage_settlements"
                    + " DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION"
                    + " test_reject_commit()");
        db.update("INSERT INTO test_billing_fault VALUES (?)", id);
        long started = System.nanoTime();
        assertThat(publisher.publishOne()).isTrue();
        Message dead = rabbit.receive(UsageTopology.BILLING + ".dlq", 15_000);
        assertThat(dead).isNotNull();
        assertThat(Duration.ofNanos(System.nanoTime() - started))
                .isGreaterThan(Duration.ofMillis(700));
        assertThat(mapper.readTree(dead.getBody())).isEqualTo(mapper.readTree(raw.toString()));
        assertThat(count("usage_statistics", id)).isOne();
        assertThat(count("usage_settlements", id)).isZero();
        assertThat(count("ledger_entries", id)).isZero();
        assertThat(balance(o)).isEqualByComparingTo("0");
        assertThat(
                        db.queryForObject(
                                "SELECT attempts FROM usage_delivery_errors WHERE queue_name=? AND"
                                    + " request_id=? AND recovered_at IS NULL",
                                Integer.class,
                                UsageTopology.BILLING,
                                id.toString()))
                .isEqualTo(4);

        db.update("DELETE FROM test_billing_fault WHERE request_id=?", id);
        var listener = listeners.getListenerContainer("usageBilling");
        listener.stop();
        inbox.replay(id, o.user());
        assertThat(publisher.publishOne()).isTrue();
        var queue =
                health.snapshot().queues().stream()
                        .filter(q -> q.queue().equals(UsageTopology.BILLING))
                        .findFirst()
                        .orElseThrow();
        assertThat(queue.ready()).isOne();
        listener.start();
        await().atMost(Duration.ofSeconds(20)).untilAsserted(() -> assertChargedOnce(o, id));
        assertThat(
                        db.queryForObject(
                                "SELECT recovered_at IS NOT NULL FROM usage_delivery_errors WHERE"
                                    + " queue_name=? AND request_id=?",
                                Boolean.class,
                                UsageTopology.BILLING,
                                id.toString()))
                .isTrue();
        assertThat(health.snapshot().queues())
                .allMatch(q -> q.lastSuccessAt() != null && q.error() == null);
    }

    @Test
    void concurrentClaimsCrashAfterConfirmAndStaleOwnerCannotOverwriteReplay() throws Exception {
        Owner o = owner();
        var original = collect(o);
        UUID id = id(original);
        UsageOutbox.Claim first;
        try (var workers = Executors.newFixedThreadPool(5)) {
            java.util.concurrent.Callable<java.util.Optional<UsageOutbox.Claim>> acquire =
                    outbox::claim;
            var futures = workers.invokeAll(java.util.Collections.nCopies(5, acquire));
            List<UsageOutbox.Claim> claims = new ArrayList<>();
            for (var future : futures) future.get(5, TimeUnit.SECONDS).ifPresent(claims::add);
            assertThat(claims).hasSize(1);
            first = claims.getFirst();
        }
        // A new physical connection repairs the binding. Crash after ACK and before outbox confirm.
        rabbit.execute(
                channel -> {
                    channel.queueUnbind(
                            UsageTopology.ANALYTICS,
                            UsageTopology.EXCHANGE,
                            UsageTopology.ROUTING_KEY);
                    return null;
                });
        ((CachingConnectionFactory) rabbit.getConnectionFactory()).resetConnection();
        publisher.publish(first);
        await().atMost(Duration.ofSeconds(15)).untilAsserted(() -> assertChargedOnce(o, id));
        db.update(
                "UPDATE usage_outbox SET lease_until=now()-interval '1 second' WHERE request_id=?",
                id);
        UsageOutbox.Claim reclaimed = outbox.claim().orElseThrow();
        assertThat(reclaimed.token()).isNotEqualTo(first.token());
        outbox.confirm(first);
        assertThat(outbox.claim()).isEmpty();
        inbox.replay(id, o.user());
        outbox.retry(reclaimed, "stale owner");
        assertThat(publisher.publishOne()).isTrue();
        assertThat(
                        db.queryForObject(
                                "SELECT published_at IS NOT NULL AND last_error IS NULL FROM"
                                    + " usage_outbox WHERE request_id=?",
                                Boolean.class,
                                id))
                .isTrue();
        assertChargedOnce(o, id);
    }

    @Test
    void malformedEnvelopeHitsBothInspectableDeadLetterQueues() throws Exception {
        var bad =
                MessageBuilder.withBody("{".getBytes(java.nio.charset.StandardCharsets.UTF_8))
                        .build();
        var invalidId = mapper.createObjectNode().put("requestId", "bad\u0000id").put("cursor", 91)
                .put("status", "FAILED").put("usageStatus", "MISSING");
        var badIdentity = MessageBuilder.withBody(mapper.writeValueAsBytes(invalidId)).build();
        for (Message input : List.of(bad, badIdentity)) {
            rabbit.send(UsageTopology.EXCHANGE, UsageTopology.ROUTING_KEY, input);
            for (String queue : UsageTopology.QUEUES) {
                await().atMost(Duration.ofSeconds(20)).untilAsserted(() -> assertThat(health.snapshot().queues())
                        .anyMatch(q -> q.queue().equals(queue) && Long.valueOf(1).equals(q.deadLetterReady())));
                var dead = rabbit.receive(queue + ".dlq", 5000);
                assertThat(dead.getBody()).isEqualTo(input.getBody());
                assertThat(dead.getMessageProperties().getXDeathHeader()).isNotEmpty();
            }
        }
        var errors = health.snapshot().errors();
        assertThat(errors).filteredOn(e -> e.requestId() == null)
                .hasSize(4).allMatch(e -> e.attempts() == 4);
        assertThat(errors)
                .filteredOn(
                        e -> e.reason().equals("IllegalArgumentException: Invalid usage requestId"))
                .extracting(UsageHealth.ConsumerError::queue)
                .containsExactlyInAnyOrderElementsOf(UsageTopology.QUEUES);
    }

    @Test
    void partiallyAcceptedPublishKeepsOriginalOutboxForRetryWithoutChargingTwice()
            throws Exception {
        var listener = listeners.getListenerContainer("usageAnalytics");
        listener.stop();
        String queue = UsageTopology.ANALYTICS;
        try {
            limitAndFill(queue, 1, 8192);
            Owner o = owner();
            UUID id = id(collect(o));
            assertThat(publisher.publishOne()).isFalse();
            assertThat(
                            db.queryForObject(
                                    "SELECT published_at IS NULL AND claim_token IS NULL AND"
                                        + " attempts=1 AND last_error LIKE '%Broker rejected%' FROM"
                                        + " usage_outbox WHERE request_id=?",
                                    Boolean.class, id))
                    .isTrue();
            await().atMost(Duration.ofSeconds(10))
                    .untilAsserted(
                            () -> {
                                assertThat(count("ledger_entries", id)).isOne();
                                assertThat(balance(o)).isEqualByComparingTo("-2");
                                assertThat(count("usage_statistics", id)).isZero();
                            });

            drainFillers(queue);
            listener.start();
            await().atMost(Duration.ofSeconds(20)).until(publisher::publishOne);
            await().atMost(Duration.ofSeconds(15)).untilAsserted(() -> assertChargedOnce(o, id));
            assertThat(
                            db.queryForObject(
                                    "SELECT published_at IS NOT NULL AND last_error IS NULL AND"
                                        + " attempts=1 FROM usage_outbox WHERE request_id=?",
                                    Boolean.class,
                                    id))
                    .isTrue();
        } finally {
            rabbitCtl("clear_operator_policy", "pressure-" + queue);
            if (!listener.isRunning()) {
                drainFillers(queue);
                listener.start();
            }
        }
    }

    @Test
    void fullDeadLetterQueueRetainsFailedDeliveryUntilSpaceIsReleased() throws Exception {
        String source = UsageTopology.BILLING;
        String dead = source + ".dlq";
        String messageId = UUID.randomUUID().toString();
        var poison =
                MessageBuilder.withBody("{}".getBytes(StandardCharsets.UTF_8))
                        .setMessageId(messageId)
                        .build();
        try {
            int fillers = limitAndFill(dead, 1000, FILLER.length);
            assertThat(sendConfirmed(source, poison).isAck()).isTrue();
            await().atMost(Duration.ofSeconds(20))
                    .untilAsserted(
                            () ->
                                    assertThat(
                                                    db.queryForObject(
                                                            "SELECT coalesce(max(attempts),0) FROM"
                                                                + " usage_delivery_errors WHERE"
                                                                + " queue_name=? AND request_id=?",
                                                            Integer.class,
                                                            source,
                                                            messageId))
                                            .isEqualTo(4));
            // Quorum's messages_dlx includes messages held by the at-least-once worker.
            String retained =
                    "proplists:get_value(messages_dlx,rabbit_quorum_queue:infos("
                            + "rabbit_misc:r(<<\"/\">>,queue,<<\""
                            + source
                            + "\">>),[messages_dlx])).";
            await().atMost(Duration.ofSeconds(15))
                    .untilAsserted(
                            () -> assertThat(rabbitCtl("eval", retained).trim()).isEqualTo("1"));
            for (int i = 0; i < fillers; i++) {
                assertThat(rabbit.receive(dead, 3000).getBody()).isEqualTo(FILLER);
            }
            Message recovered = rabbit.receive(dead, 20_000);
            assertThat(recovered).isNotNull();
            assertThat(recovered.getMessageProperties().getMessageId()).isEqualTo(messageId);
            assertThat(recovered.getMessageProperties().getXDeathHeader()).isNotEmpty();
            assertThat(recovered.getBody()).isEqualTo(poison.getBody());
        } finally {
            rabbitCtl("clear_operator_policy", "pressure-" + dead);
            while (rabbit.receive(dead) != null) {}
        }
    }

    private static final byte[] FILLER = "test pressure".getBytes(StandardCharsets.UTF_8);

    private int limitAndFill(String queue, int maxLength, int maxBytes) throws Exception {
        String policy =
                mapper.createObjectNode()
                        .put("max-length", maxLength)
                        .put("max-length-bytes", maxBytes)
                        .put("overflow", "reject-publish")
                        .toString();
        rabbitCtl(
                "set_operator_policy",
                "--apply-to",
                "quorum_queues",
                "pressure-" + queue,
                "^" + queue.replace(".", "\\.") + "$",
                policy);
        Message filler = MessageBuilder.withBody(FILLER).build();
        for (int accepted = 0; accepted < 32; accepted++) {
            if (!sendConfirmed(queue, filler).isAck()) {
                assertThat(accepted).isPositive();
                return accepted;
            }
        }
        throw new AssertionError("Expected reject-publish from full queue " + queue);
    }

    private CorrelationData.Confirm sendConfirmed(String queue, Message message) throws Exception {
        var correlation = new CorrelationData();
        rabbit.send("", queue, message, correlation);
        var confirm = correlation.getFuture().get(5, TimeUnit.SECONDS);
        assertThat(correlation.getReturned()).isNull();
        return confirm;
    }

    private void drainFillers(String queue) {
        Message next;
        while ((next = rabbit.receive(queue)) != null) assertThat(next.getBody()).isEqualTo(FILLER);
    }

    private static String rabbitCtl(String... args) throws Exception {
        var command = new ArrayList<>(List.of("rabbitmqctl", "-q"));
        command.addAll(List.of(args));
        var result = broker.execInContainer(command.toArray(String[]::new));
        assertThat(result.getExitCode())
                .as("%s %s", result.getStdout(), result.getStderr())
                .isZero();
        return result.getStdout();
    }

    @Test
    void incompatibleQueueFailsStartupAndReconnectUntilCompleteTopologyCanBeDeclared()
            throws Exception {
        String vhost = "topology-" + UUID.randomUUID();
        rabbitCtl("add_vhost", vhost);
        rabbitCtl("set_permissions", "-p", vhost, broker.getAdminUsername(), ".*", ".*", ".*");
        var runner =
                new ApplicationContextRunner()
                        .withConfiguration(AutoConfigurations.of(RabbitAutoConfiguration.class))
                        .withUserConfiguration(UsageTopology.class)
                        .withPropertyValues(
                                "spring.rabbitmq.host=" + broker.getHost(),
                                "spring.rabbitmq.port=" + broker.getAmqpPort(),
                                "spring.rabbitmq.username=" + broker.getAdminUsername(),
                                "spring.rabbitmq.password=" + broker.getAdminPassword(),
                                "spring.rabbitmq.virtual-host=" + vhost,
                                "spring.rabbitmq.publisher-confirm-type=correlated",
                                "spring.rabbitmq.publisher-returns=true",
                                "spring.rabbitmq.template.mandatory=true");
        var independent = new com.rabbitmq.client.ConnectionFactory();
        independent.setHost(broker.getHost());
        independent.setPort(broker.getAmqpPort());
        independent.setUsername(broker.getAdminUsername());
        independent.setPassword(broker.getAdminPassword());
        independent.setVirtualHost(vhost);
        try (var connection = independent.newConnection();
                var channel = connection.createChannel()) {
            String queue = UsageTopology.ANALYTICS;
            Map<String, Object> classic = Map.of("x-queue-type", "classic");
            channel.queueDeclare(queue, true, false, false, classic);
            runner.run(
                    ctx ->
                            assertThat(ctx.getStartupFailure())
                                    .hasStackTraceContaining("PRECONDITION_FAILED"));
            channel.queueDelete(queue);
            runner.run(
                    ctx -> {
                        assertThat(ctx).hasNotFailed();
                        var template = ctx.getBean(RabbitTemplate.class);
                        channel.queueDelete(queue);
                        channel.queueDeclare(queue, true, false, false, classic);
                        ctx.getBean(CachingConnectionFactory.class).resetConnection();
                        // A failed declaration cannot leave a usable connection on the second send.
                        for (int attempt = 0; attempt < 2; attempt++) {
                            assertThatThrownBy(
                                            () ->
                                                    template.convertAndSend(
                                                            UsageTopology.EXCHANGE,
                                                            UsageTopology.ROUTING_KEY,
                                                            "event"))
                                    .hasStackTraceContaining("PRECONDITION_FAILED");
                            assertThat(channel.messageCount(UsageTopology.BILLING)).isZero();
                        }
                        channel.queueDelete(queue);
                        var confirmation = new CorrelationData();
                        template.convertAndSend(
                                UsageTopology.EXCHANGE,
                                UsageTopology.ROUTING_KEY,
                                "event",
                                confirmation);
                        assertThat(confirmation.getFuture().get(5, TimeUnit.SECONDS).isAck())
                                .isTrue();
                        for (String name : UsageTopology.QUEUES)
                            assertThat(channel.messageCount(name)).isOne();
                        for (String name : UsageTopology.QUEUES) {
                            channel.queueUnbind(
                                    name, UsageTopology.EXCHANGE, UsageTopology.ROUTING_KEY);
                        }
                        var unroutable = new CorrelationData();
                        template.convertAndSend(
                                UsageTopology.EXCHANGE,
                                UsageTopology.ROUTING_KEY,
                                "no routes",
                                unroutable);
                        assertThat(unroutable.getFuture().get(5, TimeUnit.SECONDS).isAck())
                                .isTrue();
                        assertThat(unroutable.getReturned()).isNotNull();
                        assertThat(unroutable.getReturned().getReplyText()).isEqualTo("NO_ROUTE");
                    });
            runner.run(
                    ctx -> {
                        // Missing durable bindings must be restored by fresh startup before any
                        // publish.
                        assertThat(ctx).hasNotFailed();
                        channel.confirmSelect();
                        channel.basicPublish(
                                UsageTopology.EXCHANGE, UsageTopology.ROUTING_KEY, null, FILLER);
                        channel.waitForConfirmsOrDie(5000);
                        for (String name : UsageTopology.QUEUES)
                            assertThat(channel.messageCount(name)).isEqualTo(2);
                    });
        } finally {
            rabbitCtl("delete_vhost", vhost);
        }
    }

    @Test
    void brokerPauseRetainsOutboxAndOtherDatabaseWritersAreNotBlocked() throws Exception {
        Owner o = owner();
        UUID id = id(collect(o));
        var docker = broker.getDockerClient();
        docker.pauseContainerCmd(broker.getContainerId()).exec();
        try (var workers = Executors.newVirtualThreadPerTaskExecutor()) {
            var pending = workers.submit(publisher::publishOne);
            await().atMost(Duration.ofSeconds(3))
                    .until(
                            () ->
                                    db.queryForObject(
                                            "SELECT claim_token IS NOT NULL FROM usage_outbox WHERE"
                                                + " request_id=?",
                                            Boolean.class,
                                            id));
            assertThat(
                            workers.submit(
                                            () ->
                                                    db.update(
                                                            "UPDATE usage_outbox SET"
                                                                + " available_at=now() WHERE"
                                                                + " request_id=?",
                                                            id))
                                    .get(1, TimeUnit.SECONDS))
                    .isOne();
            assertThat(pending.get(15, TimeUnit.SECONDS)).isFalse();
            var healthDown = health.snapshot();
            assertThat(healthDown.failedOutbox()).isOne();
            assertThat(healthDown.queues()).allMatch(q -> q.ready() == null && q.error() != null);
            assertThat(healthDown.outboxErrors())
                    .extracting(UsageHealth.PublishError::requestId)
                    .contains(id);
            assertThat(count("ledger_entries", id)).isZero();
        } finally {
            docker.unpauseContainerCmd(broker.getContainerId()).exec();
        }
        await().atMost(Duration.ofSeconds(45)).until(publisher::publishOne);
        await().atMost(Duration.ofSeconds(30)).untilAsserted(() -> assertChargedOnce(o, id));
    }

    @Test
    void pinsHistoricalPriceMetersExceptionalCallsAndRetainsUnreliableUsageForReview() {
        Owner o = owner(), other = owner();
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
        var main = event(o, pos + 1, alias).put("status", "TIMEOUT").put("httpStatus", 504);
        var estimated = event(o, pos + 2, alias).put("usageStatus", "ESTIMATED");
        var partial = event(o, pos + 3, alias).putNull("outputTokens");
        var missing =
                event(o, pos + 4, alias)
                        .put("usageStatus", "MISSING")
                        .putNull("inputTokens")
                        .putNull("outputTokens")
                        .putNull("totalTokens");
        var absent = event(o, pos + 5, "absent-model");
        var items = List.of(main, estimated, partial, missing, absent);
        collect(items);
        for (var item : items) {
            billing.settle(id(item));
            billing.analyze(id(item));
        }
        db.update(
                "INSERT INTO model_prices(model_id,input_price,output_price,effective_at) VALUES"
                    + " (?,99,99,'2025-10-07T00:00:00Z')",
                model);
        billing.settle(id(main));
        assertThat(balance(o)).isEqualByComparingTo("-3");
        assertThat(
                        db.queryForObject(
                                "SELECT price_id FROM usage_settlements WHERE request_id=?",
                                Long.class,
                                id(main)))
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
        assertThat(queries.keyStats(o.user(), o.key(), Map.of()))
                .containsEntry("requestCount", 5L)
                .containsEntry("errorCount", 1L)
                .containsEntry("missingCount", 1L)
                .containsEntry("partialCount", 1L)
                .containsEntry("estimatedCount", 1L);
    }

    @Test
    void redisFailureRequiresExplicitPreDispatchEvidenceAndLegacyAmbiguityIsReviewed() {
        var o = owner();
        long pos = inbox.cursor();
        var rejected =
                event(o, pos + 1, "relay-chat")
                        .put("status", "FAILED")
                        .put("httpStatus", 429)
                        .put("provider", "")
                        .put("upstreamModel", "")
                        .put("usageStatus", "MISSING")
                        .putNull("inputTokens")
                        .putNull("outputTokens")
                        .putNull("totalTokens");
        rejected.putArray("attempts");
        var redis =
                rejected.deepCopy()
                        .put("requestId", UUID.randomUUID().toString())
                        .put("cursor", pos + 2)
                        .put("httpStatus", 503)
                        .put("rejectionReason", "RATE_LIMIT_UNAVAILABLE");
        var attempted =
                redis.deepCopy()
                        .put("requestId", UUID.randomUUID().toString())
                        .put("cursor", pos + 3);
        attempted.withArray("attempts").addObject().put("httpStatus", 503);
        var unknown =
                redis.deepCopy()
                        .put("requestId", UUID.randomUUID().toString())
                        .put("cursor", pos + 4);
        unknown.remove("rejectionReason");
        var omitted =
                rejected.deepCopy()
                        .put("requestId", UUID.randomUUID().toString())
                        .put("cursor", pos + 5);
        omitted.remove("attempts");
        var upstreamCost = rejected.deepCopy().put("requestId", UUID.randomUUID().toString())
                .put("cursor", pos + 6).put("upstreamCost", new BigDecimal("0.001"));
        var items = List.of(rejected, redis, attempted, unknown, omitted, upstreamCost);
        collect(items);
        for (var item : items) billing.settle(id(item));
        assertThat(queries.settlements(o.user(), Map.of("status", "NO_CHARGE")).total())
                .isEqualTo(2);
        assertThat(queries.settlements(o.user(), Map.of("status", "NEEDS_REVIEW")).total())
                .isEqualTo(4);
        assertThat(db.queryForObject("SELECT status FROM usage_settlements WHERE request_id=?", String.class, id(upstreamCost)))
                .isEqualTo("NEEDS_REVIEW");
        assertThat(balance(o)).isEqualByComparingTo("0");
    }

    @Test
    void mismatchedCursorRollsBackEventsAndOutbox() {
        var o = owner();
        long before = inbox.cursor();
        var e = event(o, before + 1, "relay-chat");
        assertThatThrownBy(() -> inbox.collect(before, GatewayPages.page(List.of(e), before + 10)))
                .isInstanceOf(IllegalArgumentException.class);
        assertThat(inbox.cursor()).isEqualTo(before);
        assertThat(count("usage_events", id(e))).isZero();
        assertThat(count("usage_outbox", id(e))).isZero();
    }

    @Test
    void isolatesDamagedEvidenceByJournalCursorAndRetainsExactBytesForValidSibling() {
        var o = owner();
        long start = inbox.cursor();
        var valid = event(o, start + 4, "relay-chat");
        valid.put("futureEvidence", "new-provider-field");
        var exactCost = new BigDecimal("0.12345678901234567890123456789");
        valid.put("upstreamCost", exactCost);
        ((ObjectNode) valid.path("attempts").get(0)).put("upstreamCost", exactCost);
        var malformed =
                dev.relay.gateway.v1.UsageRecord.newBuilder()
                        .setCursor(start + 1)
                        .setRequestId("bad\u0000id")
                        .setRawPayload(com.google.protobuf.ByteString.copyFromUtf8("{damaged"));
        var conflicting =
                GatewayPages.record(event(o, start + 2, "relay-chat")).toBuilder()
                        .setRequestId(UUID.randomUUID().toString());
        var unsupported =
                event(o, start + 3, "relay-chat").put("futureEvidence", "contains \u0000 byte");
        var bytes = com.google.protobuf.ByteString.copyFromUtf8("  " + valid + "\n");
        var complete = GatewayPages.record(valid).toBuilder().setRawPayload(bytes);
        var page =
                dev.relay.gateway.v1.UsagePage.newBuilder()
                        .setNextCursor(start + 4)
                        .addItems(malformed)
                        .addItems(conflicting)
                        .addItems(GatewayPages.record(unsupported))
                        .addItems(complete)
                        .build();
        inbox.collect(start, page);
        inbox.collect(start, page);
        assertThat(inbox.cursor()).isEqualTo(start + 4);
        assertThat(
                        db.queryForList(
                                "SELECT source_cursor FROM usage_quarantine WHERE source_cursor>?"
                                    + " ORDER BY source_cursor",
                                Long.class,
                                start))
                .containsExactly(start + 1, start + 2, start + 3);
        assertThat(
                        db.queryForObject(
                                "SELECT payload FROM usage_quarantine WHERE source_cursor=?",
                                byte[].class,
                                start + 1))
                .isEqualTo(malformed.getRawPayload().toByteArray());
        assertThat(
                        db.queryForObject(
                                "SELECT request_id IS NULL FROM usage_quarantine WHERE"
                                    + " source_cursor=?",
                                Boolean.class,
                                start + 1))
                .isTrue();
        assertThat(
                        db.queryForObject(
                                "SELECT gateway_raw FROM usage_events WHERE request_id=?",
                                byte[].class,
                                id(valid)))
                .isEqualTo(bytes.toByteArray());
        assertThat(count("usage_outbox", id(valid))).isOne();
        assertThat(health.snapshot().quarantinedRecords()).isGreaterThanOrEqualTo(3);
        var detail = queries.usage(o.user(), Map.of("requestId", id(valid).toString())).items().getFirst();
        assertThat(detail.path("upstreamCost").decimalValue()).isEqualByComparingTo(exactCost);
        assertThat(detail.at("/attempts/0/upstreamCost").decimalValue()).isEqualByComparingTo(exactCost);
    }

    @Test
    void upgradesPopulatedVersionTwoWithoutTouchingBalancesPricesOrFinishedWork() {
        String schema = "legacy_usage";
        Flyway.configure()
                .dataSource(postgres.getJdbcUrl(), postgres.getUsername(), postgres.getPassword())
                .schemas(schema)
                .target("2")
                .load()
                .migrate();
        try (var source =
                new SingleConnectionDataSource(
                        postgres.getJdbcUrl(),
                        postgres.getUsername(),
                        postgres.getPassword(),
                        true)) {
            var legacy = new JdbcTemplate(source);
            legacy.execute("SET search_path TO legacy_usage");
            long owner =
                    legacy.queryForObject(
                            "INSERT INTO users(email,display_name,password_hash,role) VALUES"
                                + " ('db@test.invalid','m','p','USER') RETURNING id",
                            Long.class);
            legacy.update("INSERT INTO accounts(user_id,balance) VALUES (?,17)", owner);
            var complete = UUID.randomUUID();
            var billingOnly = UUID.randomUUID();
            var statsOnly = UUID.randomUUID();
            var neither = UUID.randomUUID();
            int cursor = 0;
            for (UUID id : List.of(complete, billingOnly, statsOnly, neither)) {
                legacy.update(
                        """
INSERT INTO usage_events(request_id,source_cursor,user_id,key_id,project_id,model,provider,started_at,ended_at,status,http_status,usage_status,duration_ms,payload)
VALUES (?,?,?,1,'p','relay-chat','test',now(),now(),'SUCCESS',200,'REPORTED',10,'{}')
""",
                        id,
                        ++cursor,
                        owner);
                legacy.update(
                        "INSERT INTO usage_outbox(request_id,published_at) VALUES (?,now())", id);
            }
            for (UUID id : List.of(complete, billingOnly)) {
                legacy.update(
                        "INSERT INTO"
                            + " usage_settlements(request_id,status,reason,amount,price_id,input_price,output_price)"
                            + " SELECT ?,'SETTLED','REPORTED_USAGE',2,id,1,2 FROM model_prices"
                            + " ORDER BY id LIMIT 1",
                        id);
                legacy.update(
                        "INSERT INTO"
                            + " ledger_entries(user_id,kind,amount,balance_after,request_id,reason)"
                            + " VALUES (?,'USAGE',-2,17,?,'historic')",
                        owner,
                        id.toString());
            }
            for (UUID id : List.of(complete, statsOnly)) {
                legacy.update(
                        "INSERT INTO usage_statistics SELECT"
                            + " request_id,user_id,key_id,project_id,model,started_at,status,true,duration_ms,input_tokens,output_tokens,total_tokens,usage_status"
                            + " FROM usage_events WHERE request_id=?",
                        id);
            }
            legacy.update(
                    "INSERT INTO"
                        + " usage_consumer_errors(group_id,topic,partition_id,message_offset,request_id,reason,attempts)"
                        + " VALUES ('relay-analytics','legacy',1,2,?,'historic failure',3)",
                    billingOnly.toString());
            Flyway.configure()
                    .dataSource(
                            postgres.getJdbcUrl(), postgres.getUsername(), postgres.getPassword())
                    .schemas(schema)
                    .load()
                    .migrate();
            assertThat(
                            legacy.queryForList(
                                    "SELECT request_id FROM usage_outbox WHERE published_at IS"
                                        + " NULL",
                                    UUID.class))
                    .containsExactlyInAnyOrder(billingOnly, statsOnly, neither);
            assertThat(
                            legacy.queryForList(
                                    "SELECT request_id FROM usage_outbox WHERE published_at IS NOT"
                                        + " NULL",
                                    UUID.class))
                    .containsExactly(complete);
            assertThat(
                            legacy.queryForObject(
                                    "SELECT balance FROM accounts WHERE user_id=?",
                                    BigDecimal.class,
                                    owner))
                    .isEqualByComparingTo("17");
            assertThat(
                            legacy.queryForObject(
                                    "SELECT count(*) FROM usage_settlements WHERE amount=2 AND"
                                        + " input_price=1 AND output_price=2",
                                    Integer.class))
                    .isEqualTo(2);
            assertThat(legacy.queryForObject("SELECT count(*) FROM ledger_entries", Integer.class))
                    .isEqualTo(2);
            assertThat(
                            legacy.queryForObject(
                                    "SELECT count(*) FROM usage_events WHERE gateway_raw IS NULL",
                                    Integer.class))
                    .isEqualTo(4);
            assertThat(
                            legacy.queryForObject(
                                    "SELECT attempts FROM usage_delivery_errors WHERE queue_name=?"
                                        + " AND request_id=?",
                                    Integer.class,
                                    UsageTopology.ANALYTICS,
                                    billingOnly.toString()))
                    .isEqualTo(3);
        }
    }
}
