package dev.relay.platform.shared;

import org.springframework.jdbc.core.JdbcTemplate;

import java.util.Arrays;
import java.util.List;
import java.util.Map;

public record Page<T>(List<T> items, long total) {
    public static Page<Map<String, Object>> query(
            JdbcTemplate db, String select, String order, int page, int size, Object... params) {
        if (page < 1 || size < 1 || size > 200) {
            throw Problem.bad("page must be positive and size must be between 1 and 200");
        }
        long total =
                db.queryForObject(
                        "SELECT count(*) FROM (" + select + ") results", Long.class, params);
        Object[] window = Arrays.copyOf(params, params.length + 2);
        window[params.length] = size;
        window[params.length + 1] = ((long) page - 1) * size;
        return new Page<>(
                db.queryForList(select + " ORDER BY " + order + " LIMIT ? OFFSET ?", window),
                total);
    }
}
