package dev.relay.platform.usage;

import static org.assertj.core.api.Assertions.assertThat;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.fasterxml.jackson.databind.DeserializationFeature;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.cfg.JsonNodeFeature;
import dev.relay.platform.accounts.AccountService;
import dev.relay.platform.sync.GatewayClient;
import java.math.BigDecimal;
import java.util.UUID;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.http.HttpHeaders;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.test.context.DynamicPropertyRegistry;
import org.springframework.test.context.DynamicPropertySource;
import org.springframework.test.context.bean.override.mockito.MockitoBean;
import org.springframework.test.web.servlet.MockMvc;
import org.testcontainers.containers.PostgreSQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

@Testcontainers
@AutoConfigureMockMvc
@SpringBootTest(properties = {
        "relay.admin-email=precision-admin@example.test", "relay.admin-password=test-precision-admin",
        "relay.internal-token=isolated-test", "relay.gateway-sync-ms=3600000",
        "relay.usage.jobs-enabled=false", "relay.usage.listeners-enabled=false"
})
class UsageQueryPrecisionIntegrationTest {
    @Container static final PostgreSQLContainer<?> postgres = new PostgreSQLContainer<>("postgres:16");

    @DynamicPropertySource
    static void database(DynamicPropertyRegistry registry) {
        registry.add("spring.datasource.url", postgres::getJdbcUrl);
        registry.add("spring.datasource.username", postgres::getUsername);
        registry.add("spring.datasource.password", postgres::getPassword);
    }

    @Autowired AccountService accounts;
    @Autowired JdbcTemplate db;
    @Autowired ObjectMapper mapper;
    @Autowired MockMvc http;
    @MockitoBean GatewayClient gateway;

    @Test
    void publicAndAdminUsageReturnExactDecimalEvidenceFromPostgres() throws Exception {
        var owner = accounts.register("precision-user@example.test", "test-precision-user");
        var admin = accounts.login("precision-admin@example.test", "test-precision-admin");
        var id = UUID.randomUUID();
        String payload = """
                {"requestId":"%s","upstreamCost":0.12345678901234567890123456789,
                 "attempts":[{"upstreamCost":12345678901234567890.0000000001234500},{"upstreamCost":null}],
                 "totalTokens":null}
                """.formatted(id);
        db.update("""
                INSERT INTO usage_events(request_id, source_cursor, user_id, key_id, project_id, model,
                    provider, started_at, ended_at, status, http_status, input_tokens, output_tokens,
                    total_tokens, usage_status, duration_ms, payload)
                VALUES (?,1,?,1,'p','relay-chat','openai',now(),now(),'SUCCESS',200,4,10,14,'REPORTED',1,?::jsonb)
                """, id, owner.user().id(), payload);

        assertCosts("/api/usage", owner.token(), id);
        assertCosts("/api/admin/usage", admin.token(), id);
    }

    private void assertCosts(String path, String session, UUID id) throws Exception {
        var response = http.perform(get(path).param("requestId", id.toString())
                        .header(HttpHeaders.AUTHORIZATION, "Bearer " + session))
                .andExpect(status().isOk()).andReturn().getResponse().getContentAsByteArray();
        JsonNode rows = mapper.reader().with(DeserializationFeature.USE_BIG_DECIMAL_FOR_FLOATS)
                .without(JsonNodeFeature.STRIP_TRAILING_BIGDECIMAL_ZEROES).readTree(response);
        assertThat(rows.path("items").size()).isEqualTo(1);
        var item = rows.path("items").get(0);
        var totalCost = item.path("upstreamCost");
        var firstAttempt = item.at("/attempts/0/upstreamCost");
        assertThat(totalCost.isNumber()).isTrue();
        assertThat(firstAttempt.isNumber()).isTrue();
        assertThat(totalCost.decimalValue()).isEqualTo(new BigDecimal("0.12345678901234567890123456789"));
        assertThat(firstAttempt.decimalValue().toPlainString()).isEqualTo("12345678901234567890.0000000001234500");
        assertThat(item.at("/attempts/1/upstreamCost").isNull()).isTrue();
        assertThat(item.path("totalTokens").longValue()).isEqualTo(14L);
    }
}
