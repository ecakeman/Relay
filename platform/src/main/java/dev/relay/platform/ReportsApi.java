package dev.relay.platform;

import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

import java.util.Map;
import java.util.UUID;

@RestController
@RequestMapping("/api")
class ReportsApi {
    private final Reports reports;

    ReportsApi(Reports reports) {
        this.reports = reports;
    }

    @GetMapping("/requests")
    Rows.Page requests(@RequestParam Map<String, String> query) {
        return reports.requests(query);
    }

    @GetMapping("/requests/{id}")
    ObjectNode detail(@PathVariable UUID id) {
        return reports.detail(id);
    }

    @GetMapping("/usage")
    ObjectNode usage(@RequestParam Map<String, String> query) {
        return reports.usage(query);
    }

    @GetMapping("/runtime/summary")
    Map<String, Map<String, Long>> summary() {
        return reports.summary();
    }

    @GetMapping("/runtime/history")
    Rows.Page history(@RequestParam Map<String, String> query) {
        return reports.history(query);
    }
}
