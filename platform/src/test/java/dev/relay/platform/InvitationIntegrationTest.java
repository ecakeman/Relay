package dev.relay.platform;

import static org.assertj.core.api.Assertions.*;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.*;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.*;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import jakarta.servlet.http.Cookie;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.test.web.servlet.MockMvc;

import java.util.List;
import java.util.Locale;
import java.util.UUID;
import java.util.concurrent.CyclicBarrier;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;

@SpringBootTest
@AutoConfigureMockMvc
@EnabledIfEnvironmentVariable(named = "RELAY_PLATFORM_INTEGRATION", matches = "1")
class InvitationIntegrationTest {
    @Autowired Identity identity;
    @Autowired ConfigStore config;
    @Autowired Rows rows;
    @Autowired ObjectMapper json;
    @Autowired MockMvc mvc;

    private Cookie adminSession() {
        var request =
                json.createObjectNode()
                        .put("email", System.getenv("BOOTSTRAP_EMAIL"))
                        .put("password", System.getenv("BOOTSTRAP_PASSWORD"));
        return new Cookie(WebAccess.COOKIE, identity.login(request).token());
    }

    private ObjectNode registerBody(String email, String invite) {
        return json.createObjectNode()
                .put("email", email)
                .put("password", "integration-only")
                .put("invite_code", invite);
    }

    private ObjectNode issue(Cookie admin) throws Exception {
        var response =
                mvc.perform(
                                post("/api/invitations")
                                        .cookie(admin)
                                        .contentType("application/json")
                                        .content("{}"))
                        .andExpect(status().isCreated())
                        .andReturn()
                        .getResponse();
        return (ObjectNode) json.readTree(response.getContentAsString());
    }

    @Test
    void adminIssuesOneTimeSecretAndMemberJoinsWithoutAContribution() throws Exception {
        var admin = adminSession();
        mvc.perform(post("/api/invitations").contentType("application/json").content("{}"))
                .andExpect(status().isUnauthorized());
        long before = ((Number) config.status().get("version")).longValue();
        var invite = issue(admin);
        assertThat(invite.size()).isEqualTo(3);
        assertThat(invite.hasNonNull("created_at")).isTrue();
        var inviteId = Fields.id(invite, "id");
        String raw = invite.get("code").textValue();
        var stored = rows.one("SELECT * FROM invitations WHERE id=?", inviteId);
        assertThat(stored.toString()).doesNotContain(raw);
        assertThat(stored.path("code_hash").textValue()).isEqualTo(Credentials.hash(raw));
        assertThat(stored.path("created_by").textValue())
                .isEqualTo(identity.authenticate(admin.getValue()).id().toString());
        assertThat(stored.path("used_by").isNull()).isTrue();
        assertThat(config.status().get("version")).isEqualTo(before);

        // Exercise both a long (over 120 characters) but valid email and a long-held invitation.
        rows.db.update(
                "UPDATE invitations SET created_at=now()-interval '5 years' WHERE id=?", inviteId);
        String email = UUID.randomUUID() + "@" + "a".repeat(60) + "." + "b".repeat(40) + ".invalid";
        var body = registerBody(" " + email.toUpperCase(Locale.ROOT) + " ", raw);
        var member =
                mvc.perform(
                                post("/api/auth/register")
                                        .contentType("application/json")
                                        .content(body.toString()))
                        .andExpect(status().isOk())
                        .andExpect(jsonPath("$.name").value(email.substring(0, email.indexOf('@'))))
                        .andExpect(jsonPath("$.email").value(email))
                        .andExpect(jsonPath("$.role").value("member"))
                        .andReturn()
                        .getResponse();
        var cookie = member.getCookie(WebAccess.COOKIE);
        var memberId = identity.authenticate(cookie.getValue()).id();
        assertThat(
                        rows.db.queryForObject(
                                "SELECT used_by=? AND used_at IS NOT NULL FROM invitations WHERE"
                                        + " id=?",
                                Boolean.class,
                                memberId,
                                inviteId))
                .isTrue();
        assertThat(
                        rows.db.queryForObject(
                                "SELECT count(*) FROM accounts WHERE owner_id=?",
                                Integer.class,
                                memberId))
                .isZero();
        String snapshot =
                rows.db.queryForObject(
                        "SELECT payload FROM config_outbox WHERE version=?",
                        String.class,
                        before + 1);
        assertThat(snapshot)
                .contains(memberId.toString())
                .doesNotContain(raw, Credentials.hash(raw));
        mvc.perform(
                        post("/api/invitations")
                                .cookie(cookie)
                                .contentType("application/json")
                                .content("{}"))
                .andExpect(status().isForbidden());
        mvc.perform(
                        post("/api/keys")
                                .cookie(cookie)
                                .contentType("application/json")
                                .content("{\"name\":\"device\"}"))
                .andExpect(status().isOk());
        mvc.perform(get("/api/public/pools").cookie(cookie)).andExpect(status().isNotFound());
        mvc.perform(get("/api/public/pools")).andExpect(status().isUnauthorized());
    }

    @Test
    void invalidInputsAndDuplicateEmailLeaveInviteAvailable() throws Exception {
        var invite = issue(adminSession());
        String raw = invite.path("code").textValue();
        String email = UUID.randomUUID() + "@test.invalid";
        var body = registerBody(email, raw);
        var before = config.status().get("version");
        for (var bad :
                new ObjectNode[] {
                    body.deepCopy().put("invite_code", "invalid"),
                    body.deepCopy().without("invite_code"),
                    body.deepCopy().put("email", "invalid"),
                    body.deepCopy().put("password", "short")
                }) {
            var response =
                    mvc.perform(
                                    post("/api/auth/register")
                                            .contentType("application/json")
                                            .content(bad.toString()))
                            .andExpect(status().isBadRequest())
                            .andReturn()
                            .getResponse();
            assertThat(response.getCookie(WebAccess.COOKIE)).isNull();
        }
        mvc.perform(
                        post("/api/auth/register")
                                .contentType("application/json")
                                .content(
                                        body.deepCopy()
                                                .put("email", System.getenv("BOOTSTRAP_EMAIL"))
                                                .toString()))
                .andExpect(status().isConflict());
        assertThat(config.status().get("version")).isEqualTo(before);
        assertThat(
                        rows.db.queryForObject(
                                "SELECT used_by IS NULL AND used_at IS NULL FROM invitations WHERE"
                                        + " id=?",
                                Boolean.class,
                                Fields.id(invite, "id")))
                .isTrue();
        mvc.perform(
                        post("/api/auth/register")
                                .contentType("application/json")
                                .content(body.toString()))
                .andExpect(status().isOk());
    }

    @Test
    void concurrentRedemptionCreatesExactlyOneMemberSessionAndConfiguration() throws Exception {
        var invite = issue(adminSession());
        String raw = invite.path("code").textValue();
        String first = UUID.randomUUID() + "@test.invalid",
                second = UUID.randomUUID() + "@test.invalid";
        long before = ((Number) config.status().get("version")).longValue();
        var barrier = new CyclicBarrier(2);
        try (var threads = Executors.newFixedThreadPool(2)) {
            var firstAttempt = threads.submit(() -> redeemAfterBarrier(barrier, first, raw));
            var secondAttempt = threads.submit(() -> redeemAfterBarrier(barrier, second, raw));
            assertThat(
                            List.of(
                                    firstAttempt.get(12, TimeUnit.SECONDS),
                                    secondAttempt.get(12, TimeUnit.SECONDS)))
                    .containsExactlyInAnyOrder(200, 400);
        }
        assertThat(config.status().get("version")).isEqualTo(before + 1);
        var used =
                rows.one(
                        "SELECT m.email,m.id FROM invitations i JOIN members m ON m.id=i.used_by"
                                + " WHERE i.id=? AND i.used_at IS NOT NULL",
                        Fields.id(invite, "id"));
        assertThat(used.path("email").textValue()).isIn(first, second);
        assertThat(
                        rows.db.queryForObject(
                                "SELECT count(*) FROM members WHERE email IN (?,?)",
                                Integer.class,
                                first,
                                second))
                .isOne();
        assertThat(
                        rows.db.queryForObject(
                                "SELECT count(*) FROM web_sessions WHERE member_id=?",
                                Integer.class,
                                Fields.id(used, "id")))
                .isOne();
    }

    private int redeemAfterBarrier(CyclicBarrier barrier, String email, String invite)
            throws Exception {
        barrier.await(8, TimeUnit.SECONDS);
        return mvc.perform(
                        post("/api/auth/register")
                                .contentType("application/json")
                                .content(registerBody(email, invite).toString()))
                .andReturn()
                .getResponse()
                .getStatus();
    }
}
