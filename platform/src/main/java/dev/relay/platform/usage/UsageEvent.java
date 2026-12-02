package dev.relay.platform.usage;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;

import java.math.BigDecimal;
import java.time.Instant;
import java.util.UUID;

record UsageEvent(
        long cursor,
        UUID requestId,
        long userId,
        long keyId,
        String projectId,
        String model,
        String provider,
        String upstreamModel,
        Instant startedAt,
        Instant endedAt,
        String status,
        int httpStatus,
        Long inputTokens,
        Long outputTokens,
        Long totalTokens,
        String usageStatus,
        BigDecimal upstreamCost,
        long durationMs,
        String error,
        JsonNode attempts) {

    static UsageEvent read(JsonNode raw, ObjectMapper mapper) {
        UsageEvent e = mapper.convertValue(raw, UsageEvent.class);
        if (e == null
                || e.cursor <= 0
                || e.requestId == null
                || e.startedAt == null
                || e.endedAt == null
                || e.status == null
                || e.usageStatus == null) {
            throw new IllegalArgumentException(
                    "Gateway record is missing identification, timestamps or status");
        }
        return e;
    }

    String meteringStatus() {
        return switch (usageStatus) {
            case "MISSING", "PARTIAL", "ESTIMATED" -> usageStatus;
            case "REPORTED" -> {
                if (inputTokens == null && outputTokens == null && totalTokens == null)
                    yield "MISSING";
                if (inputTokens == null
                        || outputTokens == null
                        || inputTokens < 0
                        || outputTokens < 0
                        || inputTokens > Long.MAX_VALUE - outputTokens) yield "PARTIAL";
                yield totalTokens == null || totalTokens == inputTokens + outputTokens
                        ? "REPORTED"
                        : "PARTIAL";
            }
            default -> throw new IllegalArgumentException("Unrecognized gateway usage status");
        };
    }

    Long effectiveTotal() {
        if (totalTokens != null && totalTokens >= 0) return totalTokens;
        if (inputTokens == null
                || outputTokens == null
                || inputTokens < 0
                || outputTokens < 0
                || inputTokens > Long.MAX_VALUE - outputTokens) return null;
        return inputTokens + outputTokens;
    }
}
