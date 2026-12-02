package dev.relay.platform.usage;

import com.fasterxml.jackson.annotation.JsonIgnoreProperties;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.google.protobuf.Timestamp;

import dev.relay.gateway.v1.UsageRecord;

import java.math.BigDecimal;
import java.time.Instant;
import java.util.Objects;
import java.util.UUID;

@JsonIgnoreProperties(ignoreUnknown = true)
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
        String rejectionReason,
        BigDecimal upstreamCost,
        long durationMs,
        String error,
        JsonNode attempts) {

    static UsageEvent read(UsageRecord item, JsonNode raw, ObjectMapper mapper) {
        UsageEvent e = mapper.convertValue(raw, UsageEvent.class);
        if (e == null
                || e.requestId == null
                || !e.requestId.toString().equals(item.getRequestId())
                || item.getCursor() != e.cursor
                || !raw.path("cursor").isIntegralNumber()
                || !item.hasStartedAt()
                || !item.hasEndedAt()
                || !item.hasMetering()
                || item.getStatus().isBlank()
                || item.getMetering().getUsageStatus().isBlank()) {
            throw new IllegalArgumentException(
                    "Missing or inconsistent gateway identity, timestamp or status");
        }
        var meter = item.getMetering();
        if (item.getUserId() != e.userId
                || item.getKeyId() != e.keyId
                || !item.getProjectId().equals(e.projectId)
                || !item.getModel().equals(e.model)
                || !item.getProvider().equals(e.provider)
                || !item.getUpstreamModel().equals(e.upstreamModel)
                || !item.getStatus().equals(e.status)
                || item.getHttpStatus() != e.httpStatus
                || item.getDurationMs() != e.durationMs
                || !instant(item.getStartedAt()).equals(e.startedAt)
                || !instant(item.getEndedAt()).equals(e.endedAt)
                || !meter.getUsageStatus().equals(e.usageStatus)
                || !Objects.equals(
                        meter.hasInputTokens() ? meter.getInputTokens() : null, e.inputTokens)
                || !Objects.equals(
                        meter.hasOutputTokens() ? meter.getOutputTokens() : null, e.outputTokens)
                || !Objects.equals(
                        meter.hasTotalTokens() ? meter.getTotalTokens() : null, e.totalTokens)
                || !Objects.equals(
                        item.hasRejectionReason() ? item.getRejectionReason() : null,
                        e.rejectionReason)
                || (e.attempts != null && !e.attempts.isNull() && !e.attempts.isArray())
                || (e.attempts == null ? 0 : e.attempts.size()) != item.getAttemptsCount()) {
            throw new IllegalArgumentException("Typed gateway facts differ from journal evidence");
        }
        if (meter.hasUpstreamCost() != (e.upstreamCost != null)
                || (meter.hasUpstreamCost()
                        && new BigDecimal(meter.getUpstreamCost()).compareTo(e.upstreamCost) != 0))
            throw new IllegalArgumentException("Typed upstream cost differs from journal evidence");
        e.meteringStatus(); // Unrecognized evidence cannot advance into the billable inbox.
        return e;
    }

    private static Instant instant(Timestamp timestamp) {
        return Instant.ofEpochSecond(timestamp.getSeconds(), timestamp.getNanos());
    }

    static String canonicalRequestId(String value) {
        if (value == null || value.length() != 36) return null;
        try {
            String canonical = UUID.fromString(value).toString();
            return canonical.equals(value) ? canonical : null;
        } catch (IllegalArgumentException ex) {
            return null;
        }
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
