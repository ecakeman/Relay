package dev.relay.platform;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ObjectNode;

import java.net.URI;
import java.util.HashSet;
import java.util.Locale;
import java.util.Set;
import java.util.TreeMap;
import java.util.UUID;
import java.util.regex.Pattern;

final class Fields {
    private static final Pattern HEADER = Pattern.compile("[!#$%&'*+.^_`|~0-9A-Za-z-]+");
    private static final Pattern SECRET_NAME = Pattern.compile(
            "auth|secret|token|password|passwd|credential|apikey|accesskey|privatekey|signingkey|signature|sessionkey|key$");
    private static final Pattern SECRET_WORD = Pattern.compile("(?:^|[^a-z0-9])(?:key|pwd|session)(?:[^a-z0-9]|$)");
    private static final Set<String> RESERVED =
            Set.of(
                    "authorization",
                    "user-agent",
                    "idempotency-key",
                    "x-idempotency-key",
                    "proxy-authorization",
                    "proxy-authenticate",
                    "x-api-key",
                    "api-key",
                    "cookie",
                    "set-cookie",
                    "host",
                    "connection",
                    "keep-alive",
                    "content-length",
                    "transfer-encoding",
                    "trailer",
                    "te",
                    "upgrade",
                    "forwarded",
                    "via",
                    "x-forwarded-for",
                    "proxy-connection",
                    "content-type",
                    "accept-encoding",
                    "content-encoding");

    static String text(JsonNode node, String key, int limit) {
        var value = node.get(key);
        if (value == null
                || !value.isTextual()
                || value.textValue().isBlank()
                || value.textValue().length() > limit) throw ApiFault.invalid("Invalid " + key);
        return value.textValue();
    }

    static String name(JsonNode node) {
        return text(node, "name", 120).strip();
    }

    static String email(JsonNode body) {
        String email = text(body, "email", 254).strip().toLowerCase(Locale.ROOT);
        if (!email.matches("[^\\s@]+@[^\\s@]+\\.[^\\s@]+")) throw ApiFault.invalid("Invalid email");
        return email;
    }

    static UUID id(JsonNode node, String key) {
        return uuid(text(node, key, 36));
    }

    static UUID uuid(String value) {
        try {
            UUID id = UUID.fromString(value);
            if (!id.toString().equalsIgnoreCase(value)) throw new IllegalArgumentException();
            return id;
        } catch (IllegalArgumentException ex) {
            throw ApiFault.invalid("Invalid UUID");
        }
    }

    static boolean enabled(JsonNode body, boolean fallback) {
        if (!body.has("enabled")) return fallback;
        if (!body.get("enabled").isBoolean()) throw ApiFault.invalid("Invalid enabled");
        return body.get("enabled").booleanValue();
    }

    static int capacity(JsonNode body, int fallback) {
        if (!body.has("max_concurrency")) return fallback;
        var value = body.get("max_concurrency");
        if (!value.isIntegralNumber()
                || !value.canConvertToInt()
                || value.intValue() < 1
                || value.intValue() > 10000)
            throw ApiFault.invalid("max_concurrency must be between 1 and 10000");
        return value.intValue();
    }

    static String url(JsonNode body) {
        String value = text(body, "base_url", 2048).strip();
        try {
            URI uri = URI.create(value).normalize();
            String scheme = String.valueOf(uri.getScheme()).toLowerCase(Locale.ROOT);
            if (!("https".equals(scheme) || "http".equals(scheme))
                    || uri.getHost() == null
                    || uri.getRawUserInfo() != null
                    || uri.getRawQuery() != null
                    || uri.getRawFragment() != null) throw new IllegalArgumentException();
            int port = uri.getPort();
            if (port > 65535 || port == 0) throw new IllegalArgumentException();
            boolean defaultPort = port == -1 || (scheme.equals("http") && port == 80) || (scheme.equals("https") && port == 443);
            String path = uri.getRawPath().replaceFirst("/+$", "");
            return scheme + "://" + uri.getHost().toLowerCase(Locale.ROOT) + (defaultPort ? "" : ":" + port) + path;
        } catch (IllegalArgumentException ex) {
            throw ApiFault.invalid("Invalid upstream base_url");
        }
    }

    static JsonNode headers(JsonNode value) {
        return headers(value, false);
    }

    static JsonNode headers(JsonNode value, boolean secret) {
        if (value == null || !value.isObject() || value.size() > 32)
            throw ApiFault.invalid("Invalid headers");
        Set<String> names = new HashSet<>();
        value.fields()
                .forEachRemaining(
                        field -> {
                            String name = field.getKey();
                            String normalized = headerName(name);
                            var content = field.getValue();
                            if (!names.add(normalized)
                                    || (!secret && sensitiveName(normalized))
                                    || !content.isTextual()
                                    || content.textValue().length() > 2048
                                    || content.textValue().chars().anyMatch(c -> c < 32 || c > 126))
                                throw ApiFault.invalid("Invalid or protected upstream header");
                        });
        return value;
    }

    private static boolean sensitiveName(String lowerName) {
        return SECRET_NAME.matcher(lowerName.replaceAll("[^a-z0-9]", "")).find()
                || SECRET_WORD.matcher(lowerName).find();
    }

    private static String headerName(String name) {
        String normalized = name.toLowerCase(Locale.ROOT);
        if (name.length() > 128 || !HEADER.matcher(name).matches() || RESERVED.contains(normalized)
                || normalized.startsWith("x-relay-") || normalized.startsWith("x-forwarded-"))
            throw ApiFault.invalid("Invalid or protected upstream header");
        return normalized;
    }

    static ObjectNode mergeSecretHeaders(ObjectNode previous, ObjectNode body, JsonNode ordinary) {
        var merged = new TreeMap<String, String>(String.CASE_INSENSITIVE_ORDER);
        previous.fields().forEachRemaining(entry -> merged.put(entry.getKey(), entry.getValue().textValue()));
        Set<String> changed = new HashSet<>();
        if (body.has("secret_headers")) {
            var updates = headers(body.get("secret_headers"), true).fields();
            updates.forEachRemaining(entry -> {
                String name = entry.getKey(), value = entry.getValue().textValue();
                changed.add(name.toLowerCase(Locale.ROOT));
                if (!value.isBlank()) merged.put(name, value);
                else if (!merged.containsKey(name)) throw ApiFault.invalid("Missing secret header value");
            });
        }
        if (body.has("remove_secret_headers")) {
            var removals = body.get("remove_secret_headers");
            if (!removals.isArray() || removals.size() > 32) throw ApiFault.invalid("Invalid secret header removal");
            for (var item : removals) {
                if (!item.isTextual() || !changed.add(headerName(item.textValue())))
                    throw ApiFault.invalid("Invalid or conflicting secret header removal");
                merged.remove(item.textValue());
            }
        }
        if (ordinary.size() + merged.size() > 32) throw ApiFault.invalid("At most 32 pool headers are allowed");
        ordinary.fieldNames().forEachRemaining(name -> {
            if (merged.containsKey(name)) throw ApiFault.invalid("Conflicting ordinary and secret header");
        });
        var result = previous.objectNode();
        merged.forEach(result::put);
        return result;
    }

    static JsonNode capabilities(JsonNode value) {
        if (value == null || !value.isArray() || value.size() > 3)
            throw ApiFault.invalid("Invalid capabilities");
        Set<String> seen = new HashSet<>();
        for (JsonNode item : value) {
            if (!item.isTextual()
                    || !Set.of("stream", "tools", "stateful").contains(item.textValue())
                    || !seen.add(item.textValue())) throw ApiFault.invalid("Invalid capability");
        }
        return value;
    }

    static String protocol(JsonNode body) {
        String value = text(body, "protocol", 12);
        if (!Set.of("chat", "responses", "messages").contains(value))
            throw ApiFault.invalid("Invalid protocol");
        return value;
    }
}
