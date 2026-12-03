package dev.relay.platform;

import static org.assertj.core.api.Assertions.assertThat;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.patch;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import jakarta.servlet.http.Cookie;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.autoconfigure.web.servlet.MockMvcPrint;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.mock.web.MockHttpServletResponse;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.request.MockHttpServletRequestBuilder;
import org.springframework.transaction.annotation.Transactional;

import java.time.Instant;
import java.util.HashSet;
import java.util.List;
import java.util.UUID;

@SpringBootTest
@AutoConfigureMockMvc(print = MockMvcPrint.NONE)
@EnabledIfEnvironmentVariable(named = "RELAY_PLATFORM_INTEGRATION", matches = "1")
@Transactional
class MemberCatalogIntegrationTest {
    @Autowired MockMvc mvc;
    @Autowired ObjectMapper json;
    @Autowired Identity identity;
    @Autowired EventStore events;

    private Cookie admin() {
        var input =
                json.createObjectNode()
                        .put("email", System.getenv("BOOTSTRAP_EMAIL"))
                        .put("password", System.getenv("BOOTSTRAP_PASSWORD"));
        return new Cookie(WebAccess.COOKIE, identity.login(input).token());
    }

    private JsonNode body(MockHttpServletResponse response) throws Exception {
        return json.readTree(response.getContentAsByteArray());
    }

    private JsonNode write(Cookie session, MockHttpServletRequestBuilder request, ObjectNode input)
            throws Exception {
        return body(
                mvc.perform(
                                request.cookie(session)
                                        .contentType("application/json")
                                        .content(input.toString()))
                        .andExpect(status().isOk())
                        .andReturn()
                        .getResponse());
    }

    private JsonNode read(Cookie session, String path) throws Exception {
        return body(
                mvc.perform(get(path).cookie(session))
                        .andExpect(status().isOk())
                        .andReturn()
                        .getResponse());
    }

    private static JsonNode row(JsonNode page, String id) {
        for (JsonNode item : page.get("items")) {
            if (item.get("id").asText().equals(id)) return item;
        }
        throw new AssertionError("Newly created resource is missing from the directory");
    }

    private void expectModel(
            Cookie session, String id, boolean published, int count, String availability)
            throws Exception {
        var model = row(read(session, "/api/models?size=100"), id);
        assertThat(model.required("published").booleanValue()).isEqualTo(published);
        assertThat(model.required("enabled_account_count").intValue()).isEqualTo(count);
        assertThat(model.required("availability").textValue()).isEqualTo(availability);
    }

    private void observe(String type, String id, String status, Integer concurrency, Instant at) {
        var event =
                json.createObjectNode()
                        .put("kind", "resource_observed")
                        .put("schema_version", 1)
                        .put("event_id", UUID.randomUUID().toString())
                        .put("instance_id", "catalog-observer")
                        .put("resource_type", type)
                        .put("resource_id", id)
                        .put("status", status)
                        .put("observed_at", at.toString());
        if (concurrency != null) event.put("current_concurrency", concurrency.intValue());
        events.accept("relay.runtime-events", event);
    }

    @Test
    void managementCatalogDeduplicatesProtocolsAndSeparatesPublicationFromAvailability()
            throws Exception {
        var session = admin();
        String name = "catalog-" + UUID.randomUUID();
        String model =
                write(session, post("/api/models"), json.createObjectNode().put("name", name))
                        .get("id")
                        .asText();
        String pool =
                write(
                                session,
                                post("/api/pools"),
                                json.createObjectNode()
                                        .put("name", name)
                                        .put("base_url", "http://mock/" + name))
                        .get("id")
                        .asText();
        expectModel(session, model, false, 0, "no_accounts");

        for (String protocol : List.of("chat", "messages", "responses")) {
            write(
                    session,
                    post("/api/mappings"),
                    json.createObjectNode()
                            .put("model_id", model)
                            .put("pool_id", pool)
                            .put("protocol", protocol)
                            .put("upstream_model", "upstream-" + protocol));
        }
        expectModel(session, model, true, 0, "no_accounts");
        String account =
                write(
                                session,
                                post("/api/accounts"),
                                json.createObjectNode()
                                        .put("name", "contribution")
                                        .put("pool_id", pool)
                                        .put("credential", "test-only")
                                        .put("max_concurrency", 2))
                        .get("id")
                        .asText();
        expectModel(session, model, true, 1, "unknown");

        var now = Instant.now();
        observe("pool", pool, "healthy", null, now.minusSeconds(30));
        observe("account", account, "healthy", 0, now.minusSeconds(600));
        expectModel(session, model, true, 1, "unknown");
        observe("account", account, "healthy", 1, now.minusSeconds(20));
        expectModel(session, model, true, 1, "available");
        observe("account", account, "healthy", 2, now.minusSeconds(15));
        expectModel(session, model, true, 1, "at_capacity");
        observe("account", account, "unavailable", 0, now.minusSeconds(10));
        expectModel(session, model, true, 1, "unhealthy");

        write(
                session,
                patch("/api/accounts/" + account),
                json.createObjectNode().put("enabled", false));
        expectModel(session, model, true, 0, "no_accounts");
        write(session, patch("/api/pools/" + pool), json.createObjectNode().put("enabled", false));
        expectModel(session, model, false, 0, "no_accounts");
    }

    private record Guest(String email, String id, Cookie cookie) {}

    private Guest register(Cookie admin, String email, String name) throws Exception {
        var invite = identity.invite(identity.authenticate(admin.getValue()));
        var input =
                json.createObjectNode()
                        .put("invite_code", invite.get("code").asText())
                        .put("email", email)
                        .put("password", "test-only-password");
        if (name != null) input.put("name", name);
        var registered =
                mvc.perform(
                                post("/api/auth/register")
                                        .contentType("application/json")
                                        .content(input.toString()))
                        .andExpect(status().isOk())
                        .andReturn()
                        .getResponse();
        var member = body(registered);
        assertThat(member.required("name").textValue())
                .isEqualTo(name != null ? name : email.substring(0, email.indexOf('@')));
        assertThat(member.required("email").textValue()).isEqualTo(email);
        Cookie cookie = registered.getCookie(WebAccess.COOKIE);
        assertThat(cookie).isNotNull();
        return new Guest(email, member.get("id").asText(), cookie);
    }

    @Test
    void eachMemberCanReadTheirLoginEmailAndOnlyPublicFieldsInTheDirectory() throws Exception {
        var admin = admin();
        String local = "contributor-" + UUID.randomUUID();
        var fallback = register(admin, local + "@example.invalid", null);
        var named =
                register(admin, "guest-" + UUID.randomUUID() + "@example.invalid", "Display name");
        var renamed =
                write(
                        named.cookie(),
                        patch("/api/auth/me"),
                        json.createObjectNode().put("name", "Renamed guest"));
        assertThat(renamed.required("id").textValue()).isEqualTo(named.id());
        assertThat(renamed.required("email").textValue()).isEqualTo(named.email());

        for (var guest : List.of(named, fallback)) {
            var self = read(guest.cookie(), "/api/auth/me");
            assertThat(self.required("email").textValue()).isEqualTo(guest.email());
            assertThat(self.required("id").textValue()).isEqualTo(guest.id());
            assertThat(self.required("name").textValue())
                    .isEqualTo(guest == named ? "Renamed guest" : local);
        }
        for (var viewer : List.of(named.cookie(), fallback.cookie(), admin)) {
            var directory = read(viewer, "/api/members?size=100");
            for (JsonNode member : directory.get("items")) {
                var fields = new HashSet<String>();
                member.fieldNames().forEachRemaining(fields::add);
                assertThat(fields)
                        .containsExactlyInAnyOrder("id", "name", "role", "enabled", "created_at");
            }
            assertThat(row(directory, named.id()).get("name").asText()).isEqualTo("Renamed guest");
            assertThat(row(directory, fallback.id()).get("name").asText()).isEqualTo(local);
        }
    }
}
