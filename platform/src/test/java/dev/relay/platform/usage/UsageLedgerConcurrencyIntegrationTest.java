package dev.relay.platform.usage;

import static org.assertj.core.api.Assertions.assertThat;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import dev.relay.platform.accounts.AccountService;
import dev.relay.platform.security.SessionUser;
import dev.relay.platform.sync.GatewayClient;
import java.math.BigDecimal;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CyclicBarrier;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.test.context.DynamicPropertyRegistry;
import org.springframework.test.context.DynamicPropertySource;
import org.springframework.test.context.bean.override.mockito.MockitoBean;
import org.testcontainers.containers.PostgreSQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

@Testcontainers
@SpringBootTest(properties = {
        "relay.admin-email=ledger-admin@example.test", "relay.admin-password=test-ledger-password",
        "relay.initial-credits=20", "relay.internal-token=isolated-test", "relay.gateway-sync-ms=3600000",
        "relay.usage.jobs-enabled=false", "relay.usage.listeners-enabled=false", "spring.kafka.admin.auto-create=false"
})
class UsageLedgerConcurrencyIntegrationTest {
    @Container static final PostgreSQLContainer<?> postgres = new PostgreSQLContainer<>("postgres:16");

    @DynamicPropertySource
    static void database(DynamicPropertyRegistry registry) {
        registry.add("spring.datasource.url", postgres::getJdbcUrl);
        registry.add("spring.datasource.username", postgres::getUsername);
        registry.add("spring.datasource.password", postgres::getPassword);
    }

    @Autowired AccountService accounts;
    @Autowired UsageInbox inbox;
    @Autowired UsageBilling billing;
    @Autowired JdbcTemplate db;
    @Autowired ObjectMapper json;
    @MockitoBean GatewayClient gateway;

    private record Entry(String kind, String requestId, BigDecimal change, BigDecimal after, Long actor) {}

    @Test
    void sameAccountConcurrentChargesDuplicatesAndAdminAdjustmentsPreserveEveryLedgerBalance() throws Exception {
        var adminInfo = accounts.login("ledger-admin@example.test", "test-ledger-password").user();
        var admin = new SessionUser(adminInfo.id(), adminInfo.email(), adminInfo.role());
        long owner = accounts.register("ledger-user@example.test", "test-user-password").user().id();
        long key = db.queryForObject("""
                INSERT INTO api_keys(user_id,project_id,name,prefix,key_hash) VALUES (?,'p','test','rk',?) RETURNING id
                """, Long.class, owner, UUID.randomUUID().toString().replace("-", "").repeat(2));

        List<UUID> ids = new ArrayList<>();
        List<JsonNode> events = new ArrayList<>();
        long cursor = inbox.cursor();
        for (int i = 0; i < 14; i++) {
            UUID id = UUID.randomUUID();
            ids.add(id);
            var event = json.createObjectNode();
            event.put("cursor", cursor + i + 1).put("requestId", id.toString()).put("userId", owner).put("keyId", key)
                    .put("projectId", "p").put("model", "relay-chat").put("provider", "openai").put("upstreamModel", "fixture")
                    .put("startedAt", "2025-10-08T00:00:00Z").put("endedAt", "2025-10-08T00:00:01Z")
                    .put("status", "SUCCESS").put("httpStatus", 200).put("durationMs", 1000)
                    .put("inputTokens", 1000).put("outputTokens", 500).put("totalTokens", 1500).put("usageStatus", "REPORTED");
            event.putArray("attempts").addObject().put("provider", "openai").put("httpStatus", 200);
            events.add(event);
        }
        inbox.collect(cursor, new UsageInbox.Page(events, cursor + events.size()));

        // With six possible debits the manual deduction can succeed under every interleaving.
        List<Runnable> first = deliveries(ids.subList(0, 6));
        first.add(() -> accounts.adjust(admin, owner, new BigDecimal("3"), "Concurrent test credit"));
        first.add(() -> accounts.adjust(admin, owner, new BigDecimal("-2"), "Concurrent test debit"));
        concurrently(first);
        assertThat(accounts.balance(owner).balance()).isEqualByComparingTo("9");
        concurrently(deliveries(ids)); // Includes the six previously settled requests.

        var entries = db.query("""
                SELECT kind,request_id,amount,balance_after,actor_id FROM ledger_entries WHERE user_id=? ORDER BY id
                """, (r,n) -> new Entry(r.getString(1), r.getString(2), r.getBigDecimal(3), r.getBigDecimal(4), r.getObject(5, Long.class)), owner);
        assertThat(entries).hasSize(17); // opening, fourteen usage charges, two adjustments
        Set<UUID> charged = new HashSet<>();
        List<BigDecimal> adjustments = new ArrayList<>();
        BigDecimal running = BigDecimal.ZERO;
        for (Entry row : entries) {
            running = running.add(row.change());
            assertThat(row.after()).as("balance after %s %s", row.kind(), row.requestId()).isEqualByComparingTo(running);
            switch (row.kind()) {
                case "INITIAL" -> assertThat(row.change()).isEqualByComparingTo("20");
                case "USAGE" -> {
                    assertThat(charged.add(UUID.fromString(row.requestId()))).as("unique usage ledger request").isTrue();
                    assertThat(row.change()).isEqualByComparingTo("-2");
                }
                case "ADJUSTMENT" -> {
                    assertThat(row.actor()).isEqualTo(admin.id());
                    adjustments.add(row.change());
                }
                default -> throw new AssertionError("Unexpected ledger kind " + row.kind());
            }
        }
        assertThat(charged).containsExactlyInAnyOrderElementsOf(ids);
        assertThat(adjustments).containsExactlyInAnyOrder(new BigDecimal("3.000000"), new BigDecimal("-2.000000"));
        assertThat(running).isEqualByComparingTo("-7");
        assertThat(accounts.balance(owner).balance()).isEqualByComparingTo(running);
        assertThat(db.queryForObject("""
                SELECT count(*) FROM usage_settlements s JOIN usage_events e USING(request_id)
                WHERE e.user_id=? AND s.status='SETTLED' AND s.amount=2
                """, Long.class, owner)).isEqualTo(14);
        assertThat(db.queryForObject("""
                SELECT count(*) FROM admin_audit_logs WHERE admin_id=? AND target_id=? AND action='ADJUST_CREDITS'
                """, Long.class, admin.id(), owner)).isEqualTo(2);
    }

    private List<Runnable> deliveries(List<UUID> ids) {
        var calls = new ArrayList<Runnable>();
        for (UUID id : ids) {
            for (int i = 0; i < 3; i++) calls.add(() -> billing.settle(id));
        }
        return calls;
    }

    private static void concurrently(List<Runnable> calls) throws Exception {
        var start = new CyclicBarrier(calls.size());
        try (var workers = Executors.newVirtualThreadPerTaskExecutor()) {
            List<Future<Void>> results = new ArrayList<>();
            for (Runnable call : calls) {
                results.add(workers.submit(() -> {
                    start.await(15, TimeUnit.SECONDS);
                    call.run();
                    return null;
                }));
            }
            for (var result : results) result.get(30, TimeUnit.SECONDS);
        }
    }
}
