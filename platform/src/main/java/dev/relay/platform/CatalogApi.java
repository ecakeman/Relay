package dev.relay.platform;

import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.http.HttpStatus;
import org.springframework.web.bind.annotation.*;

import java.util.Map;
import java.util.UUID;

@RestController
@RequestMapping("/api")
class CatalogApi {
    private static final String PATH = "/{resource:pools|accounts|models|mappings}";
    private final Catalog catalog;
    private final ConfigStore config;

    CatalogApi(Catalog catalog, ConfigStore config) {
        this.catalog = catalog;
        this.config = config;
    }

    @GetMapping("/public/pools")
    Rows.Page pools(@RequestParam Map<String, String> query) {
        return catalog.publicPools(query);
    }

    @GetMapping(PATH)
    Rows.Page list(@PathVariable String resource, @RequestParam Map<String, String> query) {
        return catalog.list(Catalog.Resource.path(resource), query);
    }

    @PostMapping(PATH)
    ObjectNode add(
            @RequestAttribute Identity.Actor actor,
            @PathVariable String resource,
            @RequestBody ObjectNode body) {
        return catalog.save(actor, Catalog.Resource.path(resource), null, body);
    }

    @PatchMapping(PATH + "/{id}")
    ObjectNode update(
            @RequestAttribute Identity.Actor actor,
            @PathVariable String resource,
            @PathVariable UUID id,
            @RequestBody ObjectNode body) {
        return catalog.save(actor, Catalog.Resource.path(resource), id, body);
    }

    @DeleteMapping(PATH + "/{id}")
    @ResponseStatus(HttpStatus.NO_CONTENT)
    void remove(
            @RequestAttribute Identity.Actor actor,
            @PathVariable String resource,
            @PathVariable UUID id) {
        catalog.delete(actor, Catalog.Resource.path(resource), id);
    }

    @GetMapping("/config/status")
    Map<String, Object> status() {
        return config.status();
    }

    @PostMapping("/config/republish")
    Map<String, Object> republish(@RequestAttribute Identity.Actor actor) {
        return config.republish(actor);
    }
}
