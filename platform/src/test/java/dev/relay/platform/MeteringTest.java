package dev.relay.platform;

import static org.assertj.core.api.Assertions.*;

import com.fasterxml.jackson.databind.ObjectMapper;

import org.junit.jupiter.api.Test;

import java.nio.charset.StandardCharsets;
import java.util.Arrays;
import java.util.Base64;

import javax.crypto.Cipher;
import javax.crypto.spec.GCMParameterSpec;
import javax.crypto.spec.SecretKeySpec;

class MeteringTest {
    final ObjectMapper json = new ObjectMapper();

    @Test void fixedHeadersReserveGatewayIdentityForwardingAndIdempotency() {
        for(String name:java.util.List.of("uSeR-aGeNt","X-Relay-Session-Id","X-Forwarded-Proto","IDEMPOTENCY-Key","X-Idempotency-Key"))
            assertThatThrownBy(()->Fields.headers(json.createObjectNode().put(name,"fixture"))).isInstanceOf(ApiFault.class);
        assertThat(Fields.headers(json.createObjectNode().put("X-Provider-Region","region")).size()).isOne();
    }

    @Test void nativeDiagnosticsKeepOnlyKnownSafeFields() {
        var raw=json.createObjectNode().put("type","server_error").put("code","overloaded").put("param","messages.1.content")
                .put("status",503).put("event_type","response.failed").put("message","Service unavailable").put("raw_body","private text");
        var clean=json.createObjectNode();
        NativeEvidence.error(raw,clean);
        assertThat(clean.size()).isEqualTo(6);
        assertThat(clean.path("param").asText()).isEqualTo("messages.1.content");
        assertThat(clean.path("message").asText()).isEqualTo("Service unavailable");
        assertThat(NativeEvidence.token("rk_sensitive-test-only")).isNull();
        assertThat(NativeEvidence.token("req_public-123")).isEqualTo("req_public-123");
        var unsafe=json.createObjectNode().put("code","sk-fixture-only").put("message","user supplied text").put("param","custom.secret");
        var blocked=json.createObjectNode();
        NativeEvidence.error(unsafe,blocked);
        assertThat(blocked.toString()).isEqualTo("{\"type\":\"upstream_error\"}");
    }

    @Test
    void anthropicAddsCacheInputsAndKeepsMissingFieldsUnknown() throws Exception {
        var usage =
                json.readTree(
                        "{\"input_tokens\":10,\"output_tokens\":7,\"cache_read_input_tokens\":4,\"cache_creation_input_tokens\":3}");
        assertThat(Metering.from("messages", "generate", usage))
                .isEqualTo(new Metering(17L, 7L, 4L, 3L, "reported"));
        assertThat(Metering.from("messages", "count_tokens", json.readTree("{\"input_tokens\":0}")))
                .isEqualTo(new Metering(0L, null, null, null, "estimated"));
        assertThat(Metering.from("messages", "generate", null).source()).isEqualTo("missing");
    }

    @Test
    void openAiNeverAddsCacheToReportedInput() throws Exception {
        var chat =
                json.readTree(
                        "{\"prompt_tokens\":10,\"completion_tokens\":2,\"prompt_tokens_details\":{\"cached_tokens\":4}}");
        assertThat(Metering.from("chat", "generate", chat))
                .isEqualTo(new Metering(10L, 2L, 4L, null, "reported"));
        var responses =
                json.readTree(
                        "{\"input_tokens\":10,\"output_tokens\":2,\"input_tokens_details\":{\"cached_tokens\":4}}");
        assertThat(Metering.from("responses", "generate", responses))
                .isEqualTo(new Metering(10L, 2L, 4L, null, "reported"));
    }

    @Test
    void ciphertextMatchesGatewayContractAndRandomizesNonce() throws Exception {
        var master = new byte[32];
        var credentials = new Credentials(Base64.getEncoder().encodeToString(master));
        String first = credentials.seal("upstream-test-only").ciphertext();
        byte[] bytes = Base64.getDecoder().decode(first);
        var cipher = Cipher.getInstance("AES/GCM/NoPadding");
        cipher.init(
                Cipher.DECRYPT_MODE,
                new SecretKeySpec(master, "AES"),
                new GCMParameterSpec(128, Arrays.copyOf(bytes, 12)));
        assertThat(
                        new String(
                                cipher.doFinal(Arrays.copyOfRange(bytes, 12, bytes.length)),
                                StandardCharsets.UTF_8))
                .isEqualTo("upstream-test-only");
        assertThat(credentials.seal("upstream-test-only").ciphertext()).isNotEqualTo(first);
        assertThat(credentials.seal(" upstream-test-only ").fingerprint()).isEqualTo(credentials.seal("upstream-test-only").fingerprint());
    }

    @Test
    void protectsHeadersAndCredentialValues() throws Exception {
        assertThatThrownBy(() -> Fields.headers(json.readTree("{\"AUTHORIZATION\":\"other\"}")))
                .isInstanceOf(ApiFault.class);
        assertThatThrownBy(
                        () -> Fields.headers(json.readTree("{\"Accept-Language\":\"a\\r\\nb\"}")))
                .isInstanceOf(ApiFault.class);
    }
}
