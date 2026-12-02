package dev.relay.platform.usage;

import com.fasterxml.jackson.databind.node.ObjectNode;

import dev.relay.platform.security.SessionUser;
import dev.relay.platform.shared.Page;

import org.springframework.http.HttpStatus;
import org.springframework.security.core.annotation.AuthenticationPrincipal;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.ResponseStatus;
import org.springframework.web.bind.annotation.RestController;

import java.util.Map;
import java.util.UUID;

@RestController
class UsageController {
    private final UsageQueries queries;
    private final UsageInbox inbox;
    private final UsageHealth health;

    UsageController(UsageQueries queries, UsageInbox inbox, UsageHealth health) {
        this.queries = queries;
        this.inbox = inbox;
        this.health = health;
    }

    @GetMapping("/api/usage")
    Page<ObjectNode> usage(
            @AuthenticationPrincipal SessionUser user, @RequestParam Map<String, String> q) {
        return queries.usage(user.id(), q);
    }

    @GetMapping("/api/admin/usage")
    Page<ObjectNode> adminUsage(@RequestParam Map<String, String> q) {
        return queries.usage(null, q);
    }

    @GetMapping("/api/settlements")
    Page<Map<String, Object>> settlements(
            @AuthenticationPrincipal SessionUser user, @RequestParam Map<String, String> q) {
        return queries.settlements(user.id(), q);
    }

    @GetMapping("/api/admin/settlements")
    Page<Map<String, Object>> adminSettlements(@RequestParam Map<String, String> q) {
        return queries.settlements(null, q);
    }

    @GetMapping("/api/bills")
    Page<Map<String, Object>> bills(
            @AuthenticationPrincipal SessionUser user, @RequestParam Map<String, String> q) {
        return queries.bills(user.id(), q);
    }

    @GetMapping("/api/admin/bills")
    Page<Map<String, Object>> adminBills(@RequestParam Map<String, String> q) {
        return queries.bills(null, q);
    }

    @GetMapping("/api/statistics")
    Map<String, Object> stats(
            @AuthenticationPrincipal SessionUser user, @RequestParam Map<String, String> q) {
        return queries.statistics(user.id(), q);
    }

    @GetMapping("/api/keys/{id}/statistics")
    Map<String, Object> keyStats(
            @AuthenticationPrincipal SessionUser user,
            @PathVariable long id,
            @RequestParam Map<String, String> q) {
        return queries.keyStats(user.id(), id, q);
    }

    @GetMapping("/api/admin/statistics")
    Map<String, Object> adminStats(@RequestParam Map<String, String> q) {
        return queries.statistics(null, q);
    }

    @GetMapping("/api/admin/pipeline")
    UsageHealth.Snapshot pipeline() {
        return health.snapshot();
    }

    @PostMapping("/api/admin/usage/{requestId}/replay")
    @ResponseStatus(HttpStatus.ACCEPTED)
    Map<String, String> replay(
            @AuthenticationPrincipal SessionUser admin, @PathVariable UUID requestId) {
        inbox.replay(requestId, admin.id());
        return Map.of("requestId", requestId.toString(), "status", "QUEUED");
    }
}
