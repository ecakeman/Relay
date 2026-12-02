package dev.relay.platform.usage;

import com.fasterxml.jackson.databind.JsonNode;
import com.google.protobuf.ByteString;
import com.google.protobuf.Timestamp;

import dev.relay.gateway.v1.Metering;
import dev.relay.gateway.v1.UpstreamAttempt;
import dev.relay.gateway.v1.UsagePage;
import dev.relay.gateway.v1.UsageRecord;

import java.time.Instant;
import java.util.List;

final class GatewayPages {
    private GatewayPages() {}

    static UsagePage page(List<? extends JsonNode> events, long next) {
        var page = UsagePage.newBuilder().setNextCursor(next);
        for (var event : events) page.addItems(record(event));
        return page.build();
    }

    static UsageRecord record(JsonNode e) {
        var meter = Metering.newBuilder().setUsageStatus(e.path("usageStatus").asText());
        if (e.hasNonNull("inputTokens")) meter.setInputTokens(e.get("inputTokens").longValue());
        if (e.hasNonNull("outputTokens")) meter.setOutputTokens(e.get("outputTokens").longValue());
        if (e.hasNonNull("totalTokens")) meter.setTotalTokens(e.get("totalTokens").longValue());
        if (e.hasNonNull("upstreamCost")) meter.setUpstreamCost(e.get("upstreamCost").asText());
        var r =
                UsageRecord.newBuilder()
                        .setCursor(e.path("cursor").longValue())
                        .setRequestId(e.path("requestId").asText())
                        .setUserId(e.path("userId").longValue())
                        .setKeyId(e.path("keyId").longValue())
                        .setProjectId(e.path("projectId").asText())
                        .setModel(e.path("model").asText())
                        .setProvider(e.path("provider").asText())
                        .setUpstreamModel(e.path("upstreamModel").asText())
                        .setStatus(e.path("status").asText())
                        .setHttpStatus(e.path("httpStatus").intValue())
                        .setDurationMs(e.path("durationMs").longValue())
                        .setMetering(meter)
                        .setStartedAt(timestamp(e.path("startedAt").asText()))
                        .setEndedAt(timestamp(e.path("endedAt").asText()))
                        .setRawPayload(ByteString.copyFromUtf8(e.toString()));
        if (e.hasNonNull("rejectionReason"))
            r.setRejectionReason(e.get("rejectionReason").textValue());
        for (var a : e.path("attempts"))
            r.addAttempts(
                    UpstreamAttempt.newBuilder()
                            .setProvider(a.path("provider").asText())
                            .setHttpStatus(a.path("httpStatus").intValue()));
        return r.build();
    }

    private static Timestamp timestamp(String value) {
        var instant = Instant.parse(value);
        return Timestamp.newBuilder()
                .setSeconds(instant.getEpochSecond())
                .setNanos(instant.getNano())
                .build();
    }
}
