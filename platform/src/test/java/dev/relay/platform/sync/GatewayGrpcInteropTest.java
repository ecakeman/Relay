package dev.relay.platform.sync;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

import com.sun.net.httpserver.HttpServer;
import dev.relay.gateway.v1.KeyState;
import dev.relay.gateway.v1.ModelState;
import dev.relay.platform.shared.Secrets;
import io.grpc.Status;
import io.grpc.StatusRuntimeException;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;
import org.testcontainers.containers.GenericContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;
import org.testcontainers.utility.DockerImageName;

import java.io.IOException;
import java.net.InetSocketAddress;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.time.Instant;
import java.util.UUID;
import java.util.concurrent.TimeUnit;
import java.util.regex.Pattern;

@Testcontainers
class GatewayGrpcInteropTest {
    private static final String PRICE = "0.12345678901234567890123456789";
    private static final HttpClient HTTP = HttpClient.newHttpClient();

    @Container
    static final GenericContainer<?> redis = new GenericContainer<>(DockerImageName.parse("redis:8.12.0-trixie"))
            .withExposedPorts(6379);

    @Test
    void javaStubControlsRealGoGatewayAndReadsExactEvidence(@TempDir Path temp) throws Exception {
        var binary = temp.resolve("relay-gateway");
        var build = new ProcessBuilder(System.getenv().getOrDefault("RELAY_TEST_GO", "go"),
                "build", "-mod=readonly", "-o", binary.toString(), ".")
                .directory(Path.of("../gateway").toAbsolutePath().normalize().toFile()).inheritIO().start();
        try {
            assertThat(build.waitFor(5, TimeUnit.MINUTES)).as("Go gateway compiled").isTrue();
            assertThat(build.exitValue()).isZero();
        } finally {
            if (build.isAlive()) build.destroyForcibly();
        }

        var upstream = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        upstream.createContext("/v1/chat/completions", exchange -> {
            var input = new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
            var usage = input.contains("zero")
                    ? ",\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":0,\"total_tokens\":0,\"cost\":" + PRICE + "}" : "";
            var data = ("{\"model\":\"fixture\",\"choices\":[{\"message\":{\"role\":\"assistant\",\"content\":\"ok\"}}]" + usage + "}")
                    .getBytes(StandardCharsets.UTF_8);
            try (exchange) {
                exchange.getResponseHeaders().set("Content-Type", "application/json");
                exchange.sendResponseHeaders(200, data.length);
                exchange.getResponseBody().write(data);
            }
        });
        upstream.start();
        String token = UUID.randomUUID().toString();
        var logs = temp.resolve("gateway.log");
        var process = new ProcessBuilder(binary.toString()).redirectErrorStream(true).redirectOutput(logs.toFile());
        var env = process.environment();
        env.keySet().removeIf(k -> k.startsWith("GATEWAY_") || k.startsWith("ANTHROPIC_") || k.startsWith("OPENAI_"));
        env.put("GATEWAY_ADDR", "127.0.0.1:0");
        env.put("GATEWAY_GRPC_ADDR", "127.0.0.1:0");
        env.put("GATEWAY_DB", temp.resolve("journal.db").toString());
        env.put("GATEWAY_ALLOW_PRIVATE_UPSTREAM", "true");
        env.put("GATEWAY_REDIS_ADDR", redis.getHost() + ":" + redis.getMappedPort(6379));
        env.put("OPENAI_BASE_URL", "http://127.0.0.1:" + upstream.getAddress().getPort());
        env.put("OPENAI_API_KEY", UUID.randomUUID().toString());
        env.put("INTERNAL_TOKEN", token);
        Process gateway = null;
        try {
            gateway = process.start();
            String rpc = listener(gateway, logs, "control");
            String http = listener(gateway, logs, "http");
            String key = UUID.randomUUID().toString();
            try (var java = new GatewayClient(rpc, token, ""); var denied = new GatewayClient(rpc, "invalid", "")) {
                assertThatThrownBy(() -> denied.readUsagePage(0, 1)).isInstanceOfSatisfying(StatusRuntimeException.class,
                        e -> assertThat(e.getStatus().getCode()).isEqualTo(Status.Code.UNAUTHENTICATED));
                var state = KeyState.newBuilder().setKeyId(11).setUserId(22).setProjectId("interop")
                        .setKeyHash(Secrets.hash(key)).setEnabled(true).setVersion(3).build();
                java.putKey(state);
                java.putKey(state);
                java.putKey(state.toBuilder().setEnabled(false).setVersion(2).build());
                assertThatThrownBy(() -> java.putKey(state.toBuilder().setUserId(33).setVersion(4).build()))
                        .isInstanceOfSatisfying(StatusRuntimeException.class,
                                e -> assertThat(e.getStatus().getCode()).isEqualTo(Status.Code.FAILED_PRECONDITION));
                java.putModel(ModelState.newBuilder().setAlias("relay-chat").setEnabled(true).setVersion(1).build());
                var zeroId = invoke(http, key, "zero");
                var missingId = invoke(http, key, "missing");
                var first = java.readUsagePage(0, 1);
                var zero = first.getItems(0);
                assertThat(zero.getRequestId()).isEqualTo(zeroId);
                assertThat(zero.getCursor()).isEqualTo(first.getNextCursor());
                assertThat(zero.hasStartedAt() && zero.hasEndedAt()).isTrue();
                assertThat(zero.getMetering().hasInputTokens()).isTrue();
                assertThat(zero.getMetering().getInputTokens()).isZero();
                assertThat(zero.getMetering().getUpstreamCost()).isEqualTo(PRICE);
                assertThat(zero.getAttempts(0).getMetering().getUpstreamCost()).isEqualTo(PRICE);
                assertThat(zero.getRawPayload().toStringUtf8()).contains(PRICE, zeroId);
                var second = java.readUsagePage(first.getNextCursor(), 1);
                var missing = second.getItems(0);
                assertThat(missing.getRequestId()).isEqualTo(missingId);
                assertThat(missing.getMetering().hasInputTokens() || missing.getMetering().hasOutputTokens()).isFalse();
                assertThat(missing.getMetering().getUsageStatus()).isEqualTo("MISSING");
                assertThat(java.readUsagePage(0, 1)).isEqualTo(first);
                var empty = java.readUsagePage(second.getNextCursor(), 1);
                assertThat(empty.getItemsCount()).isZero();
                assertThat(empty.getNextCursor()).isEqualTo(second.getNextCursor());

                stop(gateway);
                assertThatThrownBy(() -> java.readUsagePage(0, 1)).isInstanceOf(StatusRuntimeException.class);
                env.put("GATEWAY_GRPC_ADDR", rpc);
                gateway = process.start();
                listener(gateway, logs, "control");
                org.awaitility.Awaitility.await().atMost(Duration.ofSeconds(15)).ignoreExceptions()
                        .untilAsserted(() -> assertThat(java.readUsagePage(0, 1)).isEqualTo(first));
            }
        } finally {
            try { if (gateway != null) stop(gateway); } finally { upstream.stop(0); }
        }
    }

    private static String listener(Process process, Path log, String kind) throws Exception {
        var pattern = Pattern.compile(kind + " listening\\\"? address=(127\\.0\\.0\\.1:\\d+)");
        Instant deadline = Instant.now().plusSeconds(25);
        do {
            if (Files.exists(log)) {
                var match = pattern.matcher(Files.readString(log));
                if (match.find()) return match.group(1);
            }
            if (!process.isAlive()) throw new IOException("Go gateway exited with " + process.exitValue());
            Thread.sleep(50);
        } while (Instant.now().isBefore(deadline));
        throw new IOException("Go gateway timed out starting " + kind + " listener");
    }

    private static String invoke(String address, String key, String input) throws Exception {
        var body = "{\"model\":\"relay-chat\",\"messages\":[{\"role\":\"user\",\"content\":\"" + input + "\"}]}";
        var request = HttpRequest.newBuilder(URI.create("http://" + address + "/v1/chat/completions"))
                .timeout(Duration.ofSeconds(8)).header("Authorization", "Bearer " + key)
                .header("Content-Type", "application/json").POST(HttpRequest.BodyPublishers.ofString(body)).build();
        var response = HTTP.send(request, HttpResponse.BodyHandlers.discarding());
        assertThat(response.statusCode()).isEqualTo(200);
        return response.headers().firstValue("X-Request-ID").orElseThrow();
    }

    private static void stop(Process gateway) throws InterruptedException {
        if (!gateway.isAlive()) return;
        gateway.destroy();
        if (!gateway.waitFor(12, TimeUnit.SECONDS)) {
            gateway.destroyForcibly().waitFor(5, TimeUnit.SECONDS);
            throw new AssertionError("Gateway did not shut down within the grace period");
        }
        assertThat(gateway.exitValue()).as("graceful Go process exit").isZero();
    }
}
