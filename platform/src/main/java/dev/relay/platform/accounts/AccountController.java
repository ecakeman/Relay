package dev.relay.platform.accounts;

import dev.relay.platform.security.SessionUser;
import dev.relay.platform.sync.GatewaySync;

import jakarta.validation.Valid;
import jakarta.validation.constraints.*;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.ApplicationRunner;
import org.springframework.context.annotation.Bean;
import org.springframework.security.core.annotation.AuthenticationPrincipal;
import org.springframework.web.bind.annotation.*;

import java.math.BigDecimal;

@RestController
@RequestMapping("/api")
public class AccountController {
    record Credentials(
            @NotBlank @Email @Size(max = 254) String email,
            @NotBlank @Size(max = 128) String password) {}

    record Profile(@NotBlank @Size(max = 100) String displayName) {}

    record Status(@NotNull Boolean enabled) {}

    record Adjustment(@NotNull BigDecimal amount, @NotBlank @Size(max = 512) String reason) {}

    private final AccountService service;
    private final AuditLog audit;
    private final GatewaySync sync;

    public AccountController(AccountService service, AuditLog audit, GatewaySync sync) {
        this.service = service;
        this.audit = audit;
        this.sync = sync;
    }

    @Bean
    ApplicationRunner initializeAdministrator(
            @Value("${relay.admin-email:}") String email,
            @Value("${relay.admin-password:}") String password) {
        return args -> service.bootstrap(email, password);
    }

    @PostMapping("/auth/register")
    AccountService.LoginResult register(@Valid @RequestBody Credentials input) {
        return service.register(input.email, input.password);
    }

    @PostMapping("/auth/login")
    AccountService.LoginResult login(@Valid @RequestBody Credentials input) {
        return service.login(input.email, input.password);
    }

    @PostMapping("/auth/logout")
    @ResponseStatus(org.springframework.http.HttpStatus.NO_CONTENT)
    void logout(
            @AuthenticationPrincipal SessionUser actor,
            @RequestHeader("Authorization") String authorization) {
        service.logout(actor.id(), authorization.substring("Bearer ".length()));
    }

    @GetMapping("/me")
    AccountService.UserInfo me(@AuthenticationPrincipal SessionUser actor) {
        return service.user(actor.id());
    }

    @PutMapping("/me")
    AccountService.UserInfo profile(
            @AuthenticationPrincipal SessionUser actor, @Valid @RequestBody Profile input) {
        return service.profile(actor.id(), input.displayName);
    }

    @GetMapping("/account")
    AccountService.Balance account(@AuthenticationPrincipal SessionUser actor) {
        return service.balance(actor.id());
    }

    @GetMapping("/ledger")
    Object ledger(
            @AuthenticationPrincipal SessionUser actor,
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return service.ledger(actor.id(), page, size);
    }

    @GetMapping("/admin/users")
    Object users(
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return service.users(page, size);
    }

    @PutMapping("/admin/users/{id}/status")
    Object status(
            @AuthenticationPrincipal SessionUser admin,
            @PathVariable long id,
            @Valid @RequestBody Status input) {
        var result = service.status(admin, id, input.enabled);
        sync.flushUser(id);
        return result;
    }

    @PostMapping("/admin/users/{id}/credits")
    Object adjust(
            @AuthenticationPrincipal SessionUser admin,
            @PathVariable long id,
            @Valid @RequestBody Adjustment input) {
        return service.adjust(admin, id, input.amount, input.reason.strip());
    }

    @GetMapping("/admin/ledger")
    Object adminLedger(
            @RequestParam(required = false) Long userId,
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return service.ledger(userId, page, size);
    }

    @GetMapping("/admin/audit")
    Object audit(
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return audit.list(page, size);
    }
}
