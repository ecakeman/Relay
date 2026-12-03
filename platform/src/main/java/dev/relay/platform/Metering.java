package dev.relay.platform;

import com.fasterxml.jackson.databind.JsonNode;

record Metering(Long input, Long output, Long cacheRead, Long cacheWrite, String source) {
    static Metering from(String protocol, String operation, JsonNode raw) {
        if (raw == null || !raw.isObject()) return new Metering(null, null, null, null, "missing");
        Long input = number(raw, "input_tokens"), output = number(raw, "output_tokens");
        Long cached = null, written = null;
        if ("messages".equals(protocol)) {
            cached = number(raw, "cache_read_input_tokens");
            written = number(raw, "cache_creation_input_tokens");
            if (input != null)
                input =
                        Math.addExact(
                                Math.addExact(input, cached == null ? 0 : cached),
                                written == null ? 0 : written);
        } else {
            if (input == null) input = number(raw, "prompt_tokens");
            if (output == null) output = number(raw, "completion_tokens");
            JsonNode detail =
                    raw.has("input_tokens_details")
                            ? raw.path("input_tokens_details")
                            : raw.path("prompt_tokens_details");
            cached = number(detail, "cached_tokens");
        }
        boolean available = input != null || output != null || cached != null || written != null;
        String source =
                available
                        ? ("count_tokens".equals(operation) ? "estimated" : "reported")
                        : "missing";
        return new Metering(input, output, cached, written, source);
    }

    static Long number(JsonNode node, String key) {
        var value = node.path(key);
        if (value.isMissingNode() || value.isNull()) return null;
        if (!value.isIntegralNumber() || !value.canConvertToLong() || value.longValue() < 0)
            throw ApiFault.invalid("Invalid token value");
        return value.longValue();
    }
}
