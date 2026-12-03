package dev.relay.platform;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.security.crypto.password.Pbkdf2PasswordEncoder;
import org.springframework.stereotype.Component;

import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.security.GeneralSecurityException;
import java.security.MessageDigest;
import java.security.SecureRandom;
import java.util.Base64;
import java.util.HexFormat;
import java.util.UUID;

import javax.crypto.Cipher;
import javax.crypto.Mac;
import javax.crypto.spec.GCMParameterSpec;
import javax.crypto.spec.SecretKeySpec;

@Component
class Credentials {
    private final SecureRandom random = new SecureRandom();
    private final Pbkdf2PasswordEncoder passwords =
            Pbkdf2PasswordEncoder.defaultsForSpringSecurity_v5_8();
    private final SecretKeySpec master;
    private final SecretKeySpec fingerprintKey;

    Credentials(@Value("${relay.master-key}") String encoded) {
        byte[] bytes = Base64.getDecoder().decode(encoded);
        if (bytes.length != 32)
            throw new IllegalArgumentException("RELAY_MASTER_KEY must encode 32 bytes");
        master = new SecretKeySpec(bytes, "AES");
        try {
            Mac derive=Mac.getInstance("HmacSHA256");
            derive.init(new SecretKeySpec(bytes,"HmacSHA256"));
            fingerprintKey=new SecretKeySpec(derive.doFinal("relay/account-fingerprint/v1".getBytes(StandardCharsets.US_ASCII)),"HmacSHA256");
        } catch (GeneralSecurityException ex) { throw new IllegalStateException(ex); }
    }

    String password(String raw) {
        if (raw == null || raw.length() < 8 || raw.length() > 256)
            throw ApiFault.invalid("Password must contain 8 to 256 characters");
        return passwords.encode(raw);
    }

    boolean matches(String raw, String hash) {
        return passwords.matches(raw, hash);
    }

    String token(String prefix) {
        byte[] bytes = new byte[32];
        random.nextBytes(bytes);
        return prefix + Base64.getUrlEncoder().withoutPadding().encodeToString(bytes);
    }

    static String hash(String value) {
        try {
            return HexFormat.of()
                    .formatHex(
                            MessageDigest.getInstance("SHA-256")
                                    .digest(value.getBytes(StandardCharsets.UTF_8)));
        } catch (GeneralSecurityException ex) {
            throw new IllegalStateException(ex);
        }
    }

    record Sealed(String ciphertext,String fingerprint) {}

    Sealed seal(String raw) {
        String credential=raw==null?null:raw.strip();
        if (credential == null
                || credential.isBlank()
                || credential.length() > 8192
                || credential.chars().anyMatch(c -> c < 32 || c == 127))
            throw ApiFault.invalid("Invalid upstream credential");
        try {
            Mac mac=Mac.getInstance("HmacSHA256");
            mac.init(fingerprintKey);
            String fingerprint=HexFormat.of().formatHex(mac.doFinal(credential.getBytes(StandardCharsets.UTF_8)));
            return new Sealed(encrypt(credential.getBytes(StandardCharsets.UTF_8), null), fingerprint);
        } catch (GeneralSecurityException ex) {
            throw new IllegalStateException("Cannot encrypt credential", ex);
        }
    }

    String sealPoolHeaders(UUID pool, ObjectNode headers) {
        if (headers.isEmpty()) return null;
        return encrypt(headers.toString().getBytes(StandardCharsets.UTF_8), headerAad(pool));
    }

    ObjectNode openPoolHeaders(UUID pool, String ciphertext, ObjectMapper json) {
        if (ciphertext == null) return json.createObjectNode();
        try {
            byte[] bytes = Base64.getDecoder().decode(ciphertext);
            Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
            cipher.init(Cipher.DECRYPT_MODE, master, new GCMParameterSpec(128, bytes, 0, 12));
            cipher.updateAAD(headerAad(pool));
            byte[] plain = cipher.doFinal(bytes, 12, bytes.length - 12);
            if (json.readTree(plain) instanceof ObjectNode headers) return headers;
        } catch (GeneralSecurityException | java.io.IOException | IllegalArgumentException ignored) {
            // Parser diagnostics can include plaintext. Only expose the failure classification.
        }
        throw new IllegalStateException("Cannot open protected pool headers");
    }

    private static byte[] headerAad(UUID pool) {
        return ("relay/pool-headers/v1:" + pool).getBytes(StandardCharsets.US_ASCII);
    }

    private String encrypt(byte[] plain, byte[] aad) {
        try {
            byte[] nonce = new byte[12];
            random.nextBytes(nonce);
            Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
            cipher.init(Cipher.ENCRYPT_MODE, master, new GCMParameterSpec(128, nonce));
            if (aad != null) cipher.updateAAD(aad);
            byte[] sealed = cipher.doFinal(plain);
            return Base64.getEncoder().encodeToString(
                    ByteBuffer.allocate(nonce.length + sealed.length).put(nonce).put(sealed).array());
        } catch (GeneralSecurityException ex) {
            throw new IllegalStateException("Cannot encrypt credential", ex);
        }
    }
}
