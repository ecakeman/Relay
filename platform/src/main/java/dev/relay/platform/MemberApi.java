package dev.relay.platform;

import com.fasterxml.jackson.databind.node.ObjectNode;

import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.availability.ApplicationAvailability;
import org.springframework.boot.availability.ReadinessState;
import org.springframework.http.ResponseEntity;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseCookie;
import org.springframework.web.bind.annotation.*;

import java.time.Duration;
import java.util.Map;
import java.util.UUID;

@RestController
@RequestMapping("/api")
class MemberApi {
    private final Identity identity;
    private final boolean secure;
    private final ApplicationAvailability availability;

    MemberApi(Identity identity, @Value("${relay.secure-cookie}") boolean secure, ApplicationAvailability availability) {
        this.identity = identity;
        this.secure = secure;
        this.availability=availability;
    }

    @GetMapping("/health")
    ResponseEntity<Map<String,String>> health() {
        // Spring enters ACCEPTING_TRAFFIC after transactional ApplicationRunners return.
        if(availability.getReadinessState()!=ReadinessState.ACCEPTING_TRAFFIC)
            return ResponseEntity.status(HttpStatus.SERVICE_UNAVAILABLE).body(Map.of("status","starting"));
        return ResponseEntity.ok(Map.of("status", "ok"));
    }

    @PostMapping("/auth/login")
    ObjectNode login(@RequestBody ObjectNode body, HttpServletResponse response) {
        return signedIn(identity.login(body), response);
    }

    @PostMapping("/auth/register")
    ObjectNode register(@RequestBody ObjectNode body, HttpServletResponse response) {
        return signedIn(identity.register(body), response);
    }

    @PostMapping("/invitations")
    @ResponseStatus(HttpStatus.CREATED)
    ObjectNode invite(@RequestAttribute Identity.Actor actor) {
        return identity.invite(actor);
    }

    private ObjectNode signedIn(Identity.Login login, HttpServletResponse response) {
        cookie(response, login.token(), Duration.ofDays(7));
        return login.member();
    }

    private void cookie(HttpServletResponse response, String value, Duration ttl) {
        response.addHeader(
                "Set-Cookie",
                ResponseCookie.from(WebAccess.COOKIE, value)
                        .httpOnly(true)
                        .secure(secure)
                        .sameSite("Strict")
                        .path("/api")
                        .maxAge(ttl)
                        .build()
                        .toString());
    }

    @PostMapping("/auth/logout")
    @ResponseStatus(HttpStatus.NO_CONTENT)
    void logout(HttpServletRequest req, HttpServletResponse res) {
        identity.logout(WebAccess.token(req));
        cookie(res, "", Duration.ZERO);
    }

    @GetMapping("/auth/me")
    ObjectNode me(@RequestAttribute Identity.Actor actor) {
        return identity.member(actor.id());
    }

    @PatchMapping("/auth/me")
    ObjectNode rename(@RequestAttribute Identity.Actor actor, @RequestBody ObjectNode body) {
        return identity.rename(actor, body);
    }

    @GetMapping("/members")
    Rows.Page members(@RequestParam Map<String, String> query) {
        return identity.members(query);
    }

    @PatchMapping("/members/{id}")
    ObjectNode member(
            @RequestAttribute Identity.Actor actor,
            @PathVariable UUID id,
            @RequestBody ObjectNode body) {
        return identity.changeMember(actor, id, body);
    }

    @GetMapping("/keys")
    Rows.Page keys(
            @RequestAttribute Identity.Actor actor, @RequestParam Map<String, String> query) {
        return identity.keys(actor, query);
    }

    @PostMapping("/keys")
    ObjectNode key(@RequestAttribute Identity.Actor actor, @RequestBody ObjectNode body) {
        return identity.key(actor, body);
    }

    @DeleteMapping("/keys/{id}")
    @ResponseStatus(HttpStatus.NO_CONTENT)
    void revoke(@RequestAttribute Identity.Actor actor, @PathVariable UUID id) {
        identity.revoke(actor, id);
    }
}
