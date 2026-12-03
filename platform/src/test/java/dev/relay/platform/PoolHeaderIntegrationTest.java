package dev.relay.platform;

import static org.assertj.core.api.Assertions.assertThat;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.*;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.*;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import jakarta.servlet.http.Cookie;

import org.apache.kafka.clients.consumer.KafkaConsumer;
import org.apache.kafka.common.TopicPartition;
import org.apache.kafka.common.serialization.StringDeserializer;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.request.MockHttpServletRequestBuilder;

import java.time.Duration;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.UUID;

@SpringBootTest
@AutoConfigureMockMvc
@EnabledIfEnvironmentVariable(named = "RELAY_PLATFORM_INTEGRATION", matches = "1")
class PoolHeaderIntegrationTest {
    @Autowired MockMvc mvc;
    @Autowired ObjectMapper json;
    @Autowired Identity identity;
    @Autowired Rows rows;
    @Autowired Credentials credentials;

    private ObjectNode input() {
        String name = "headers-" + UUID.randomUUID();
        return json.createObjectNode().put("name", name).put("base_url", "http://mock/" + name);
    }

    private Identity.Login admin() {
        return identity.login(
                json.createObjectNode()
                        .put("email", System.getenv("BOOTSTRAP_EMAIL"))
                        .put("password", System.getenv("BOOTSTRAP_PASSWORD")));
    }

    private JsonNode write(
            Identity.Login admin, MockHttpServletRequestBuilder request, ObjectNode body)
            throws Exception {
        var response =
                mvc.perform(
                                request.cookie(new Cookie(WebAccess.COOKIE, admin.token()))
                                        .contentType("application/json")
                                        .content(body.toString()))
                        .andExpect(status().isOk())
                        .andReturn()
                        .getResponse();
        return json.readTree(response.getContentAsString());
    }

    @Test
    void createReplaceKeepAndRemoveAcrossMemberQueriesDatabaseAndKafka() throws Exception {
        var admin = admin();
        var member =
                identity.register(
                        json.createObjectNode()
                                .put("email", UUID.randomUUID() + "@fixture.invalid")
                                .put("password", "fixture-only-password")
                                .put(
                                        "invite_code",
                                        identity.invite(identity.authenticate(admin.token()))
                                                .path("code")
                                                .asText()));
        var input = input();
        input.putObject("headers").put("X-Region", "region-1");
        input.putObject("secret_headers")
                .put("X-Service-Token", "fixture-secret-one")
                .put("X-Tenant", "fixture-secret-two");
        var first = write(admin, post("/api/pools"), input);
        assertThat(first.toString()).doesNotContain("fixture-secret", "secret_headers_enc");
        assertThat(first.path("secret_header_names").toString())
                .isEqualTo("[\"X-Service-Token\",\"X-Tenant\"]");
        UUID pool = Fields.id(first, "id");
        String path = "/api/pools/" + pool;
        String database =
                rows.db.queryForObject(
                        "SELECT row_to_json(p)::text FROM pools p WHERE id=?", String.class, pool);
        assertThat(database).contains("region-1").doesNotContain("fixture-secret");
        String api =
                mvc.perform(
                                get("/api/pools")
                                        .param("size", "100")
                                        .cookie(new Cookie(WebAccess.COOKIE, member.token())))
                        .andExpect(status().isOk())
                        .andReturn()
                        .getResponse()
                        .getContentAsString();
        assertThat(api)
                .contains(pool.toString(), "X-Service-Token")
                .doesNotContain("fixture-secret", "secret_headers_enc");

        var edit = json.createObjectNode();
        edit.putObject("secret_headers")
                .put("x-service-token", "fixture-secret-new")
                .put("X-Tenant", "   ");
        var second = write(admin, patch(path), edit);
        long created = first.path("config_version").longValue(),
                updated = second.path("config_version").longValue();
        var remove = json.createObjectNode();
        remove.putArray("remove_secret_headers").add("X-Tenant").add("x-SERVICE-token");
        var last = write(admin, patch(path), remove);
        assertThat(last.path("secret_header_names").isEmpty()).isTrue();
        long deleted = last.path("config_version").longValue();
        assertThat(created).isLessThan(updated);
        assertThat(updated).isLessThan(deleted);
        assertThat(
                        rows.db.queryForObject(
                                "SELECT count(*) FROM config_outbox WHERE payload LIKE"
                                    + " '%fixture-secret%'",
                                Integer.class))
                .isZero();

        try (var kafka =
                new KafkaConsumer<>(
                        Map.of(
                                "bootstrap.servers",
                                System.getenv("KAFKA_BROKERS"),
                                "enable.auto.commit",
                                false),
                        new StringDeserializer(),
                        new StringDeserializer())) {
            var partition = new TopicPartition("relay.config", 0);
            kafka.assign(List.of(partition));
            kafka.seekToBeginning(List.of(partition));
            var seen = new java.util.HashSet<Long>();
            Instant until = Instant.now().plusSeconds(30);
            while (Instant.now().isBefore(until) && seen.size() < 3) {
                for (var record : kafka.poll(Duration.ofMillis(500))) {
                    var snapshot = json.readTree(record.value());
                    long version = snapshot.path("version").longValue();
                    if (version != created && version != updated && version != deleted) continue;
                    assertThat(record.value()).doesNotContain("fixture-secret");
                    var pools = snapshot.path("pools");
                    var entry =
                            pools.findParents("base_url").stream()
                                    .filter(p -> pool.toString().equals(p.path("id").asText()))
                                    .findFirst()
                                    .orElseThrow();
                    assertThat(entry.path("headers").toString())
                            .isEqualTo("{\"X-Region\":\"region-1\"}");
                    assertThat(entry.has("secret_headers_enc")).isTrue();
                    if (version == deleted)
                        assertThat(entry.get("secret_headers_enc").isNull()).isTrue();
                    else {
                        var opened =
                                credentials.openPoolHeaders(
                                        pool, entry.get("secret_headers_enc").textValue(), json);
                        assertThat(opened.path("X-Service-Token").asText())
                                .isEqualTo(
                                        version == created
                                                ? "fixture-secret-one"
                                                : "fixture-secret-new");
                        assertThat(opened.path("X-Tenant").asText())
                                .isEqualTo("fixture-secret-two");
                    }
                    seen.add(version);
                }
            }
            assertThat(seen).containsExactlyInAnyOrder(created, updated, deleted);
        }
    }

    @Test
    void protectedDuplicateAndConflictingHeadersCannotBeWritten() throws Exception {
        var admin = admin();
        var cookie = new Cookie(WebAccess.COOKIE, admin.token());
        var input = input();
        for (var field : List.of("headers", "secret_headers")) {
            for (String name :
                    List.of(
                            "Authorization",
                            "X-API-Key",
                            "Cookie",
                            "Host",
                            "Content-Length",
                            "Connection",
                            "user-agent")) {
                var body = input.deepCopy();
                body.putObject(field).put(name, "fixture-secret-invalid");
                mvc.perform(
                                post("/api/pools")
                                        .cookie(cookie)
                                        .contentType("application/json")
                                        .content(body.toString()))
                        .andExpect(status().isBadRequest())
                        .andExpect(
                                content()
                                        .string(
                                                org.hamcrest.Matchers.not(
                                                        org.hamcrest.Matchers.containsString(
                                                                "fixture-secret-invalid"))));
            }
        }
        var body = input.deepCopy();
        body.putObject("headers").put("X-Tenant", "shared");
        body.putObject("secret_headers").put("x-TENANT", "hidden");
        mvc.perform(
                        post("/api/pools")
                                .cookie(cookie)
                                .contentType("application/json")
                                .content(body.toString()))
                .andExpect(status().isBadRequest());
        var duplicate =
                input.toString()
                        .replace("}", ",\"secret_headers\":{\"X-Opt\":\"one\",\"X-Opt\":\"two\"}}");
        mvc.perform(
                        post("/api/pools")
                                .cookie(cookie)
                                .contentType("application/json")
                                .content(duplicate))
                .andExpect(status().isBadRequest());
    }
}
