package dev.relay.platform;

import static org.assertj.core.api.Assertions.*;

import com.fasterxml.jackson.databind.ObjectMapper;

import org.junit.jupiter.api.Test;

import java.nio.charset.StandardCharsets;
import java.util.Arrays;
import java.util.Base64;
import java.util.List;
import java.util.UUID;

import javax.crypto.Cipher;
import javax.crypto.spec.GCMParameterSpec;
import javax.crypto.spec.SecretKeySpec;

class PoolHeadersTest {
    final ObjectMapper json = new ObjectMapper();

    @Test
    void onlyDedicatedInputAcceptsSecretNamesAndAllNamesAreCaseInsensitive() {
        for (String name :
                List.of(
                        "X-Auth",
                        "X_TOKEN",
                        "Api.Key",
                        "Password",
                        "X-Passwd",
                        "X-Pwd-Id",
                        "X-Session",
                        "X-Provider-Key",
                        "X-ClientCredential",
                        "SigningKey",
                        "X-Signature",
                        "X-Private_Key",
                        "customKey")) {
            var header = json.createObjectNode().put(name, "value");
            assertThatThrownBy(() -> Fields.headers(header)).isInstanceOf(ApiFault.class);
            assertThat(Fields.headers(header, true)).isEqualTo(header);
        }
        var duplicate = json.createObjectNode().put("X-Region", "one").put("x-region", "two");
        assertThatThrownBy(() -> Fields.headers(duplicate, true)).isInstanceOf(ApiFault.class);
        assertThatThrownBy(() -> Fields.headers(duplicate)).isInstanceOf(ApiFault.class);
        assertThatThrownBy(
                        () ->
                                Fields.headers(
                                        json.createObjectNode().put("X-Opt", "value\r\nmore"),
                                        true))
                .isInstanceOf(ApiFault.class);
        var prior = json.createObjectNode().put("X-Pass", "original");
        var conflict = json.createObjectNode();
        conflict.putObject("secret_headers").put("x-Pass", "new");
        conflict.putArray("remove_secret_headers").add("X-PASS");
        assertThatThrownBy(
                        () -> Fields.mergeSecretHeaders(prior, conflict, json.createObjectNode()))
                .isInstanceOf(ApiFault.class);
    }

    @Test
    void ciphertextBindsThePoolAndPurposeAndRandomizesEachNonce() throws Exception {
        var raw = new byte[32];
        var keys = new Credentials(Base64.getEncoder().encodeToString(raw));
        UUID pool = UUID.randomUUID();
        var headers = json.createObjectNode().put("X-Site-Secret", "fixture-value");
        String ciphertext = keys.sealPoolHeaders(pool, headers);
        assertThat(keys.sealPoolHeaders(pool, headers)).isNotEqualTo(ciphertext);
        byte[] encrypted = Base64.getDecoder().decode(ciphertext);
        var cipher = Cipher.getInstance("AES/GCM/NoPadding");
        cipher.init(
                Cipher.DECRYPT_MODE,
                new SecretKeySpec(raw, "AES"),
                new GCMParameterSpec(128, encrypted, 0, 12));
        cipher.updateAAD(("relay/pool-headers/v1:" + pool).getBytes(StandardCharsets.US_ASCII));
        assertThat(
                        json.readTree(
                                cipher.doFinal(
                                        Arrays.copyOfRange(encrypted, 12, encrypted.length))))
                .isEqualTo(headers);
        assertThatThrownBy(() -> keys.openPoolHeaders(UUID.randomUUID(), ciphertext, json))
                .isInstanceOf(IllegalStateException.class);
        assertThatThrownBy(
                        () ->
                                keys.openPoolHeaders(
                                        pool, keys.seal(headers.toString()).ciphertext(), json))
                .isInstanceOf(IllegalStateException.class);
    }
}
