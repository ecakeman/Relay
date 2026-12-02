package dev.relay.platform.sync;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.http.MediaType;
import org.springframework.http.client.JdkClientHttpRequestFactory;
import org.springframework.stereotype.Component;
import org.springframework.web.client.RestClient;

import java.net.http.HttpClient;
import java.time.Duration;

@Component
public class GatewayClient {
    public record KeyState(
            long keyId,
            long userId,
            String projectId,
            String keyHash,
            boolean enabled,
            long version) {}

    public record ModelState(boolean enabled, long version) {}

    private final RestClient client;

    public GatewayClient(
            @Value("${relay.gateway-url}") String url,
            @Value("${relay.internal-token}") String token) {
        if (token.isBlank()) throw new IllegalArgumentException("INTERNAL_TOKEN must be set");
        var factory =
                new JdkClientHttpRequestFactory(
                        HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(2)).build());
        factory.setReadTimeout(Duration.ofSeconds(3));
        client =
                RestClient.builder()
                        .baseUrl(url)
                        .requestFactory(factory)
                        .defaultHeader("X-Internal-Token", token)
                        .build();
    }

    public void putKey(KeyState key) {
        client.put()
                .uri("/internal/keys/{id}", key.keyId())
                .contentType(MediaType.APPLICATION_JSON)
                .body(key)
                .retrieve()
                .toBodilessEntity();
    }

    public void putModel(String alias, ModelState model) {
        client.put()
                .uri("/internal/models/{alias}", alias)
                .contentType(MediaType.APPLICATION_JSON)
                .body(model)
                .retrieve()
                .toBodilessEntity();
    }
}
