package dev.relay.platform.catalog;

import dev.relay.platform.security.SessionUser;
import dev.relay.platform.sync.GatewaySync;

import jakarta.validation.Valid;

import org.springframework.security.core.annotation.AuthenticationPrincipal;
import org.springframework.web.bind.annotation.*;

@RestController
@RequestMapping("/api")
public class ModelController {
    private final ModelCatalog models;
    private final GatewaySync sync;

    public ModelController(ModelCatalog models, GatewaySync sync) {
        this.models = models;
        this.sync = sync;
    }

    @GetMapping("/models")
    Object models(
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return models.list(false, page, size);
    }

    @GetMapping("/models/{id}")
    Object model(@PathVariable long id) {
        return models.detail(id, false);
    }

    @GetMapping("/admin/models")
    Object adminModels(
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return models.list(true, page, size);
    }

    @GetMapping("/admin/models/{id}")
    Object adminModel(@PathVariable long id) {
        return models.detail(id, true);
    }

    @PostMapping("/admin/models")
    Object create(
            @AuthenticationPrincipal SessionUser admin,
            @Valid @RequestBody ModelCatalog.Edit data) {
        long id = models.create(admin.id(), data);
        sync.deliver("MODEL", id);
        return models.detail(id, true);
    }

    @PutMapping("/admin/models/{id}")
    Object update(
            @AuthenticationPrincipal SessionUser admin,
            @PathVariable long id,
            @Valid @RequestBody ModelCatalog.Edit data) {
        models.update(id, admin.id(), data);
        sync.deliver("MODEL", id);
        return models.detail(id, true);
    }

    @PostMapping("/admin/models/{id}/prices")
    Object price(
            @AuthenticationPrincipal SessionUser admin,
            @PathVariable long id,
            @Valid @RequestBody ModelCatalog.Price price) {
        return models.reprice(id, admin.id(), price);
    }

    @GetMapping("/admin/models/{id}/prices")
    Object history(
            @PathVariable long id,
            @RequestParam(defaultValue = "1") int page,
            @RequestParam(defaultValue = "30") int size) {
        return models.prices(id, page, size);
    }
}
