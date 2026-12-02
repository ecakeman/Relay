package dev.relay.platform.usage;

import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.client.JdkClientHttpRequestFactory;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Component;
import org.springframework.web.client.RestClient;

import java.net.http.HttpClient;
import java.time.Duration;

@Component
@ConditionalOnProperty(
        name = "relay.usage.jobs-enabled",
        havingValue = "true",
        matchIfMissing = true)
class UsagePipeline {
    private static final Logger log = LoggerFactory.getLogger(UsagePipeline.class);
    private final UsageInbox inbox;
    private final UsagePublisher publisher;
    private final JdbcTemplate db;
    private final RestClient gateway;

    UsagePipeline(
            UsageInbox inbox,
            UsagePublisher publisher,
            JdbcTemplate db,
            RestClient.Builder builder,
            @Value("${relay.gateway-url:${GATEWAY_URL:http://gateway:8081}}") String url,
            @Value("${relay.internal-token:${INTERNAL_TOKEN:}}") String token) {
        this.inbox = inbox;
        this.publisher = publisher;
        this.db = db;
        var transport =
                new JdkClientHttpRequestFactory(
                        HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(3)).build());
        transport.setReadTimeout(Duration.ofSeconds(5));
        gateway =
                builder.baseUrl(url)
                        .requestFactory(transport)
                        .defaultHeader("X-Internal-Token", token)
                        .build();
    }

    @Scheduled(fixedDelayString = "${relay.usage.collect-delay-ms:1500}")
    public void collect() {
        try {
            long after = inbox.cursor();
            var page =
                    gateway.get()
                            .uri("/internal/usage?after={after}&limit=100", after)
                            .retrieve()
                            .body(UsageInbox.Page.class);
            inbox.collect(after, page);
        } catch (Exception ex) {
            String error = reason(ex);
            db.update(
                    "UPDATE collector_checkpoints SET last_error=? WHERE source='gateway'", error);
            log.warn("Gateway usage collection failed: {}", error);
        }
    }

    @Scheduled(fixedDelayString = "${relay.usage.publish-delay-ms:500}")
    public void publish() {
        for (int i = 0; i < 100; i++) {
            if (!publisher.publishOne()) break;
        }
    }

    static String reason(Exception ex) {
        Throwable cause = ex;
        while (cause.getCause() != null && cause.getCause() != cause) cause = cause.getCause();
        String value = cause.getClass().getSimpleName() + ": " + String.valueOf(cause.getMessage());
        return value.substring(0, Math.min(500, value.length()));
    }
}
