package dev.relay.platform;

import org.springframework.dao.DataIntegrityViolationException;
import org.springframework.http.ResponseEntity;
import org.springframework.http.converter.HttpMessageNotReadableException;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.RestControllerAdvice;
import org.springframework.web.method.annotation.MethodArgumentTypeMismatchException;

import java.util.Map;

@RestControllerAdvice
class ApiErrors {
    @ExceptionHandler(ApiFault.class)
    ResponseEntity<?> error(ApiFault ex) {
        return ResponseEntity.status(ex.status)
                .body(Map.of("error", Map.of("code", ex.code, "message", ex.getMessage())));
    }

    @ExceptionHandler({
        HttpMessageNotReadableException.class,
        MethodArgumentTypeMismatchException.class
    })
    ResponseEntity<?> malformed() {
        return error(ApiFault.invalid("Invalid JSON or parameter value"));
    }

    @ExceptionHandler(DataIntegrityViolationException.class)
    ResponseEntity<?> constraint() {
        return error(ApiFault.conflict("Resource already exists or conflicts with saved data"));
    }
}
