package dev.relay.platform.keys;

import dev.relay.platform.security.SessionUser;

import jakarta.validation.Valid;
import jakarta.validation.constraints.*;

import org.springframework.security.core.annotation.AuthenticationPrincipal;
import org.springframework.web.bind.annotation.*;

@RestController
@RequestMapping("/api")
public class KeyController {
    record Create(
            @NotBlank @Size(max = 100) String name,
            @Pattern(regexp = "[a-zA-Z0-9][a-zA-Z0-9._:-]{0,99}") String projectId) {
        String project() {
            return projectId == null ? "default" : projectId;
        }
    }

    private final KeyService service;

    public KeyController(KeyService service) {
        this.service = service;
    }

    @GetMapping("/keys")
    Object list(
            @AuthenticationPrincipal SessionUser actor,
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return service.list(actor.id(), page, size);
    }

    @PostMapping("/keys")
    Object create(@AuthenticationPrincipal SessionUser actor, @Valid @RequestBody Create input) {
        return service.response(
                service.create(actor, actor.id(), input.name.strip(), input.project(), false));
    }

    @PostMapping("/keys/{id}/disable")
    Object disable(@AuthenticationPrincipal SessionUser actor, @PathVariable long id) {
        return change(actor, id, KeyService.Action.DISABLE, false);
    }

    @PostMapping("/keys/{id}/rotate")
    Object rotate(@AuthenticationPrincipal SessionUser actor, @PathVariable long id) {
        return change(actor, id, KeyService.Action.ROTATE, false);
    }

    @DeleteMapping("/keys/{id}")
    Object delete(@AuthenticationPrincipal SessionUser actor, @PathVariable long id) {
        return change(actor, id, KeyService.Action.DELETE, false);
    }

    @GetMapping("/admin/keys")
    Object adminList(
            @RequestParam(required = false) Long userId,
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return service.list(userId, page, size);
    }

    @PostMapping("/admin/users/{id}/keys")
    Object adminCreate(
            @AuthenticationPrincipal SessionUser admin,
            @PathVariable long id,
            @Valid @RequestBody Create input) {
        return service.response(
                service.create(admin, id, input.name.strip(), input.project(), true));
    }

    @PostMapping("/admin/keys/{id}/disable")
    Object adminDisable(@AuthenticationPrincipal SessionUser admin, @PathVariable long id) {
        return change(admin, id, KeyService.Action.DISABLE, true);
    }

    @PostMapping("/admin/keys/{id}/rotate")
    Object adminRotate(@AuthenticationPrincipal SessionUser admin, @PathVariable long id) {
        return change(admin, id, KeyService.Action.ROTATE, true);
    }

    @DeleteMapping("/admin/keys/{id}")
    Object adminDelete(@AuthenticationPrincipal SessionUser admin, @PathVariable long id) {
        return change(admin, id, KeyService.Action.DELETE, true);
    }

    private Object change(SessionUser actor, long id, KeyService.Action action, boolean managed) {
        return service.response(service.modify(actor, id, action, managed));
    }
}
