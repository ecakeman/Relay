package dev.relay.platform.usage;

import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import dev.relay.platform.sync.GatewayClient;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Component;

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
    private final GatewayClient gateway;

    UsagePipeline(
            UsageInbox inbox,
            UsagePublisher publisher,
            JdbcTemplate db,
            GatewayClient gateway) {
        this.inbox = inbox;
        this.publisher = publisher;
        this.db = db;
        this.gateway = gateway;
    }

    @Scheduled(fixedDelayString = "${relay.usage.collect-delay-ms:1500}")
    public void collect() {
        try {
            long after = inbox.cursor();
            inbox.collect(after, gateway.readUsagePage(after, 100));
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
