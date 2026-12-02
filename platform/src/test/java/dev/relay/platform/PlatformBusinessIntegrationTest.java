package dev.relay.platform;

import static org.assertj.core.api.Assertions.*;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.*;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.request;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;

import dev.relay.platform.accounts.AccountService;
import dev.relay.platform.security.SessionUser;
import dev.relay.platform.shared.Secrets;
import dev.relay.platform.sync.GatewayClient;
import dev.relay.platform.sync.GatewaySync;

import org.junit.jupiter.api.Test;
import org.mockito.ArgumentCaptor;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.http.HttpMethod;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.test.context.DynamicPropertyRegistry;
import org.springframework.test.context.DynamicPropertySource;
import org.springframework.test.context.bean.override.mockito.MockitoBean;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.web.client.ResourceAccessException;
import org.springframework.web.server.ResponseStatusException;
import org.testcontainers.containers.PostgreSQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

import java.math.BigDecimal;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.Callable;
import java.util.concurrent.Executors;

@Testcontainers
@AutoConfigureMockMvc
@SpringBootTest(
        properties = {
            "relay.admin-email=admin@example.test",
            "relay.admin-password=test-admin-pass",
            "relay.initial-credits=100",
            "relay.internal-token=integration-test-only",
            "relay.gateway-sync-ms=3600000",
            "relay.usage.jobs-enabled=false",
            "relay.usage.listeners-enabled=false",
            "spring.kafka.admin.auto-create=false"
        })
class PlatformBusinessIntegrationTest {
    @Container
    static final PostgreSQLContainer<?> postgres = new PostgreSQLContainer<>("postgres:16");

    @DynamicPropertySource
    static void database(DynamicPropertyRegistry r) {
        r.add("spring.datasource.url", postgres::getJdbcUrl);
        r.add("spring.datasource.username", postgres::getUsername);
        r.add("spring.datasource.password", postgres::getPassword);
    }

    @Autowired MockMvc http;
    @Autowired ObjectMapper json;
    @Autowired JdbcTemplate db;
    @Autowired GatewaySync sync;
    @Autowired AccountService accounts;
    @MockitoBean GatewayClient gateway;

    private static final String PASSWORD = "correct password";

    private JsonNode call(HttpMethod method, String route, String token, Object input, int expected)
            throws Exception {
        var req = request(method, route);
        if (token != null) req.header("Authorization", "Bearer " + token);
        if (input != null)
            req.contentType("application/json").content(json.writeValueAsBytes(input));
        var response = http.perform(req).andReturn().getResponse();
        assertThat(response.getStatus())
                .as("%s %s: %s", method, route, response.getContentAsString())
                .isEqualTo(expected);
        return json.readTree(response.getContentAsByteArray());
    }

    private JsonNode register() throws Exception {
        return call(
                HttpMethod.POST,
                "/api/auth/register",
                null,
                Map.of("email", UUID.randomUUID() + "@example.test", "password", PASSWORD),
                200);
    }

    private JsonNode admin() throws Exception {
        return call(
                HttpMethod.POST,
                "/api/auth/login",
                null,
                Map.of("email", "admin@example.test", "password", "test-admin-pass"),
                200);
    }

    @Test
    void logoutRevokesOnlyTheCurrentSession() throws Exception {
        var first = register();
        String firstToken = first.get("token").asText();
        var second =
                call(
                        HttpMethod.POST,
                        "/api/auth/login",
                        null,
                        Map.of("email", first.at("/user/email").asText(), "password", PASSWORD),
                        200);
        call(HttpMethod.POST, "/api/auth/logout", firstToken, null, 204);
        call(HttpMethod.GET, "/api/me", firstToken, null, 401);
        call(HttpMethod.GET, "/api/me", second.get("token").asText(), null, 200);
    }

    @Test
    void registrationLoginProfileAndIsolation() throws Exception {
        JsonNode first = register(), second = register();
        String token = first.get("token").asText(), email = first.at("/user/email").asText();
        assertThat(first.at("/user/role").asText()).isEqualTo("USER");
        assertThat(first.get("user").has("passwordHash")).isFalse();
        assertThat(
                        db.queryForObject(
                                "SELECT password_hash FROM users WHERE email=?",
                                String.class,
                                email))
                .startsWith("$2");
        call(
                HttpMethod.POST,
                "/api/auth/login",
                null,
                Map.of("email", email, "password", PASSWORD),
                200);
        call(
                HttpMethod.POST,
                "/api/auth/login",
                null,
                Map.of("email", email, "password", "incorrect"),
                401);
        call(HttpMethod.GET, "/api/account", null, null, 401);
        call(HttpMethod.GET, "/api/admin/users", token, null, 403);
        call(HttpMethod.PUT, "/api/me", token, Map.of("displayName", "Relay user"), 200);
        assertThat(call(HttpMethod.GET, "/api/me", token, null, 200).get("displayName").asText())
                .isEqualTo("Relay user");
        var key = call(HttpMethod.POST, "/api/keys", token, Map.of("name", "my client"), 200);
        assertThat(
                        call(HttpMethod.GET, "/api/keys", second.get("token").asText(), null, 200)
                                .get("total")
                                .asLong())
                .isZero();
        call(
                HttpMethod.POST,
                "/api/keys/" + key.get("id").asLong() + "/disable",
                second.get("token").asText(),
                null,
                404);
        assertThat(
                        call(HttpMethod.GET, "/api/ledger", token, null, 200)
                                .at("/items/0/userId")
                                .asLong())
                .isEqualTo(first.at("/user/id").asLong());
    }

    @Test
    void syncRetryRotationAndDeleteRetainOnlyLatestSecretHash() throws Exception {
        var user = register();
        String token = user.get("token").asText();
        doThrow(new ResourceAccessException("test disconnect")).when(gateway).putKey(any());
        var created =
                call(
                        HttpMethod.POST,
                        "/api/keys",
                        token,
                        Map.of("name", "script", "projectId", "build"),
                        200);
        long id = created.get("id").asLong();
        String secret = created.get("secret").asText();
        assertThat(created.get("synced").asBoolean()).isFalse();
        assertThat(db.queryForObject("SELECT key_hash FROM api_keys WHERE id=?", String.class, id))
                .isEqualTo(Secrets.hash(secret));
        assertThat(call(HttpMethod.GET, "/api/keys", token, null, 200).toString())
                .doesNotContain(secret, "keyHash");
        reset(gateway);
        db.update(
                "UPDATE gateway_sync SET next_attempt_at=now() WHERE resource_type='KEY' AND"
                        + " resource_id=?",
                id);
        sync.retryPending();
        assertThat(
                        call(HttpMethod.GET, "/api/keys", token, null, 200)
                                .at("/items/0/synced")
                                .asBoolean())
                .isTrue();
        var rotated = call(HttpMethod.POST, "/api/keys/" + id + "/rotate", token, null, 200);
        assertThat(rotated.get("secret").asText()).isNotEqualTo(secret);
        call(HttpMethod.POST, "/api/keys/" + id + "/disable", token, null, 200);
        call(HttpMethod.DELETE, "/api/keys/" + id, token, null, 200);
        var states = ArgumentCaptor.forClass(GatewayClient.KeyState.class);
        verify(gateway, times(4)).putKey(states.capture());
        assertThat(states.getAllValues())
                .extracting(GatewayClient.KeyState::enabled)
                .containsExactly(true, true, false, false);
        assertThat(states.getAllValues())
                .extracting(GatewayClient.KeyState::version)
                .containsExactly(1L, 2L, 3L, 4L);
        assertThat(states.getAllValues().get(1).keyHash())
                .isEqualTo(Secrets.hash(rotated.get("secret").asText()));
        assertThat(call(HttpMethod.GET, "/api/keys", token, null, 200).get("total").asInt())
                .isZero();
    }

    @Test
    void disabledUsersLoseSessionsAndOnlyTheirActiveKeysCanReturn() throws Exception {
        var user = register();
        long userId = user.at("/user/id").asLong();
        String token = user.get("token").asText(), manager = admin().get("token").asText();
        var key =
                call(
                        HttpMethod.POST,
                        "/api/admin/users/" + userId + "/keys",
                        manager,
                        Map.of("name", "managed"),
                        200);
        long keyId = key.get("id").asLong();
        call(
                HttpMethod.PUT,
                "/api/admin/users/" + userId + "/status",
                manager,
                Map.of("enabled", false),
                200);
        call(HttpMethod.GET, "/api/me", token, null, 401);
        call(
                HttpMethod.POST,
                "/api/auth/login",
                null,
                Map.of("email", user.at("/user/email").asText(), "password", PASSWORD),
                401);
        var disabled =
                call(HttpMethod.GET, "/api/admin/keys?userId=" + userId, manager, null, 200)
                        .at("/items/0");
        assertThat(disabled.get("effectiveEnabled").asBoolean()).isFalse();
        verify(gateway)
                .putKey(
                        argThat(
                                state ->
                                        state.keyId() == keyId
                                                && state.version() == 2
                                                && !state.enabled()));
        call(HttpMethod.POST, "/api/admin/keys/" + keyId + "/disable", manager, null, 200);
        call(
                HttpMethod.PUT,
                "/api/admin/users/" + userId + "/status",
                manager,
                Map.of("enabled", true),
                200);
        verify(gateway)
                .putKey(
                        argThat(
                                state ->
                                        state.keyId() == keyId
                                                && state.version() == 4
                                                && !state.enabled()));
        call(HttpMethod.GET, "/api/me", token, null, 401);
    }

    @Test
    void catalogCodeAndGatewayAliasUseTheirRespectiveConstraints() throws Exception {
        String token = admin().get("token").asText();
        var values = new java.util.HashMap<String, Object>(Map.of("code", "research:" + UUID.randomUUID(),
                "gatewayAlias", "invalid:alias", "inputPrice", 1, "outputPrice", 2));
        call(HttpMethod.POST, "/api/admin/models", token, values, 400);
        values.remove("gatewayAlias");
        values.put("alias", "invalid:alias");
        call(HttpMethod.POST, "/api/admin/models", token, values, 400);
        values.put("alias", "model.v2_" + UUID.randomUUID());
        var model = call(HttpMethod.POST, "/api/admin/models", token, values, 200);
        assertThat(model.get("code").asText()).startsWith("research:");
        assertThat(model.get("gatewayAlias").asText()).isEqualTo(values.get("alias"));
    }

    @Test
    void catalogPricesAndAdminAuditStayHistorical() throws Exception {
        String admin = admin().get("token").asText(), user = register().get("token").asText();
        String alias = "fixture-" + UUID.randomUUID();
        var model =
                call(
                        HttpMethod.POST,
                        "/api/admin/models",
                        admin,
                        Map.of(
                                "alias",
                                alias,
                                "code",
                                "docs-" + alias,
                                "category",
                                "coding",
                                "inputPrice",
                                "1.25",
                                "outputPrice",
                                "2.5"),
                        200);
        long id = model.get("id").asLong();
        assertThat(model.get("code").asText()).isNotEqualTo(model.get("gatewayAlias").asText());
        call(
                HttpMethod.POST,
                "/api/admin/models/" + id + "/prices",
                admin,
                Map.of("inputPrice", "3.25", "outputPrice", "6.5"),
                200);
        var history = call(HttpMethod.GET, "/api/admin/models/" + id + "/prices", admin, null, 200);
        assertThat(history.get("total").asInt()).isEqualTo(2);
        assertThat(history.at("/items/1/inputPrice").decimalValue()).isEqualByComparingTo("1.25");
        assertThat(
                        call(HttpMethod.GET, "/api/models/" + id, user, null, 200)
                                .get("inputPrice")
                                .decimalValue())
                .isEqualByComparingTo("3.25");
        call(HttpMethod.PUT, "/api/admin/models/" + id, admin, Map.of("enabled", false), 200);
        call(HttpMethod.GET, "/api/models/" + id, user, null, 404);
        call(HttpMethod.GET, "/api/admin/models/" + id, admin, null, 200);
        assertThat(call(HttpMethod.GET, "/api/admin/audit", admin, null, 200).toString())
                .contains("CHANGE_PRICE", "UPDATE_MODEL");
    }

    @Test
    void concurrentAdjustmentsKeepBalanceLedgerAndAuditConsistent() throws Exception {
        var user = register();
        var admin = admin();
        long userId = user.at("/user/id").asLong();
        var actor =
                new SessionUser(
                        admin.at("/user/id").asLong(), admin.at("/user/email").asText(), "ADMIN");
        Callable<Boolean> debit =
                () -> {
                    try {
                        accounts.adjust(actor, userId, new BigDecimal("-60"), "quota correction");
                        return true;
                    } catch (ResponseStatusException expected) {
                        assertThat(expected.getStatusCode().value()).isEqualTo(409);
                        return false;
                    }
                };
        try (var pool = Executors.newFixedThreadPool(2)) {
            var results = pool.invokeAll(java.util.List.of(debit, debit));
            assertThat(java.util.List.of(results.get(0).get(), results.get(1).get()))
                    .containsExactlyInAnyOrder(true, false);
        }
        String token = user.get("token").asText();
        assertThat(
                        call(HttpMethod.GET, "/api/account", token, null, 200)
                                .get("balance")
                                .decimalValue())
                .isEqualByComparingTo("40");
        var ledger = call(HttpMethod.GET, "/api/ledger", token, null, 200);
        assertThat(ledger.get("total").asInt()).isEqualTo(2);
        assertThat(ledger.at("/items/0/amount").decimalValue()).isEqualByComparingTo("-60");
        assertThat(ledger.at("/items/0/actorId").asLong()).isEqualTo(actor.id());
        assertThat(
                        db.queryForObject(
                                "SELECT sum(amount) FROM ledger_entries WHERE user_id=?",
                                BigDecimal.class,
                                userId))
                .isEqualByComparingTo("40");
        assertThat(
                        db.queryForObject(
                                "SELECT count(*) FROM admin_audit_logs WHERE"
                                        + " action='ADJUST_CREDITS' AND target_id=?",
                                Integer.class,
                                userId))
                .isEqualTo(1);
    }
}
