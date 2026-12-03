package dev.relay.platform;

import org.springframework.http.HttpStatus;

final class ApiFault extends RuntimeException {
    final HttpStatus status;
    final String code;

    ApiFault(HttpStatus status, String code, String message) {
        super(message);
        this.status = status;
        this.code = code;
    }

    static ApiFault invalid(String detail) {
        return new ApiFault(HttpStatus.BAD_REQUEST, "invalid_request", detail);
    }

    static ApiFault missing() {
        return new ApiFault(HttpStatus.NOT_FOUND, "not_found", "Resource not found");
    }

    static ApiFault forbidden() {
        return new ApiFault(HttpStatus.FORBIDDEN, "forbidden", "Permission denied");
    }

    static ApiFault login() {
        return new ApiFault(HttpStatus.UNAUTHORIZED, "unauthorized", "Authentication required");
    }

    static ApiFault conflict(String detail) {
        return new ApiFault(HttpStatus.CONFLICT, "conflict", detail);
    }
}
