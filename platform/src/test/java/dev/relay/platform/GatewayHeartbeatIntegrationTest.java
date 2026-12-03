package dev.relay.platform;

import static org.assertj.core.api.Assertions.assertThat;
import static org.awaitility.Awaitility.await;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;

import java.time.Duration;
import java.time.Instant;
import java.util.List;
import java.util.Optional;
import java.util.UUID;

@SpringBootTest
@EnabledIfEnvironmentVariable(named = "RELAY_PLATFORM_INTEGRATION", matches = "1")
class GatewayHeartbeatIntegrationTest {
    @Autowired EventStore events;
    @Autowired ConfigStore config;
    @Autowired Rows rows;
    @Autowired ObjectMapper json;

    private record Process(String instance, UUID boot, Instant started) {}

    private ObjectNode event(Process process, String kind, Instant at) {
        return json.createObjectNode()
                .put("schema_version", 1)
                .put("kind", kind)
                .put("event_id", UUID.randomUUID().toString())
                .put("instance_id", process.instance)
                .put("boot_id", process.boot.toString())
                .put("boot_started_at", process.started.toString())
                .put("observed_at", at.toString());
    }

    private void beat(Process p, Instant at, int version) {
        events.accept(
                "relay.runtime-events",
                event(p, "gateway_heartbeat", at).put("config_version", version));
    }

    private void ack(Process p, Instant at, int version, String status) {
        events.accept(
                "relay.config-ack",
                event(p, "config_ack", at)
                        .put("version", version)
                        .put("status", status)
                        .put("error", "private raw diagnostics"));
    }

    @SuppressWarnings("unchecked")
    private Optional<ObjectNode> instance(ConfigStore status, String id) {
        var instances = (List<ObjectNode>) status.status().get("instances");
        return instances.stream()
                .filter(item -> item.path("instance_id").asText().equals(id))
                .findFirst();
    }

    @Test
    void lateAndFutureHeartbeatsCannotRestoreAnExitedInstance() {
        var briefWindow = new ConfigStore(rows, 2);
        var now = Instant.now();
        var process =
                new Process("pause-" + UUID.randomUUID(), UUID.randomUUID(), now.minusSeconds(120));
        beat(process, now.minusSeconds(70), 0);
        assertThat(instance(config, process.instance).orElseThrow().path("online").asBoolean())
                .isFalse();
        beat(process, now.minusSeconds(65), 1);
        assertThat(instance(config, process.instance).orElseThrow().path("online").asBoolean())
                .isFalse();
        beat(process, now, 2);
        var latest = instance(briefWindow, process.instance).orElseThrow();
        assertThat(latest.path("online").asBoolean()).isTrue();
        assertThat(latest.path("config_version").intValue()).isEqualTo(2);
        assertThat(latest.hasNonNull("version")).isFalse();
        await().atMost(Duration.ofSeconds(6))
                .until(
                        () ->
                                !instance(briefWindow, process.instance)
                                        .orElseThrow()
                                        .path("online")
                                        .asBoolean());
        beat(process, now.minusSeconds(60), 1);
        beat(process, now.plusSeconds(600), 9);
        var offline = instance(briefWindow, process.instance).orElseThrow();
        assertThat(offline.path("online").asBoolean()).isFalse();
        assertThat(offline.path("last_seen_at")).isEqualTo(latest.path("last_seen_at"));
        assertThat(offline.path("config_version").intValue()).isEqualTo(2);
    }

    @Test
    void ackBeforeFirstHeartbeatStaysPrivateAndOldBootAndVersionCannotOverwriteRestart() {
        var now = Instant.now();
        String instance = "restart-" + UUID.randomUUID();
        var old = new Process(instance, UUID.randomUUID(), now.minusSeconds(120));
        var next = new Process(instance, UUID.randomUUID(), now.minusSeconds(10));
        ack(old, now.minusSeconds(20), 99, "applied");
        assertThat(instance(config, instance)).isEmpty();
        beat(old, now.minusSeconds(19), 99);
        assertThat(instance(config, instance).orElseThrow().path("version").intValue())
                .isEqualTo(99);
        ack(next, now.minusSeconds(8), 5, "rejected");
        assertThat(instance(config, instance).orElseThrow().path("boot_id").asText())
                .isEqualTo(old.boot.toString());
        beat(next, now.minusSeconds(5), 4);
        var rejected = instance(config, instance).orElseThrow();
        assertThat(rejected.path("online").asBoolean()).isTrue();
        assertThat(rejected.path("boot_id").asText()).isEqualTo(next.boot.toString());
        assertThat(rejected.path("version").intValue()).isEqualTo(5);
        assertThat(rejected.path("config_version").intValue()).isEqualTo(4);
        assertThat(rejected.path("status").asText()).isEqualTo("rejected");
        assertThat(rejected.toString()).doesNotContain("private raw diagnostics");
        ack(old, now, 100, "applied");
        beat(old, now, 100);
        ack(next, now, 4, "applied");
        ack(next, now.plusSeconds(600), 6, "applied");
        assertThat(instance(config, instance).orElseThrow()).isEqualTo(rejected);
        var finalBoot = new Process(instance, UUID.randomUUID(), now.minusSeconds(1));
        beat(finalBoot, now, 0);
        assertThat(instance(config, instance).orElseThrow().hasNonNull("status")).isFalse();
    }
}
