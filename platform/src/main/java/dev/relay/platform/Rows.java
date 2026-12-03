package dev.relay.platform;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Component;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;

@Component
class Rows {
    final JdbcTemplate db;
    final ObjectMapper json;

    Rows(JdbcTemplate db, ObjectMapper json) {
        this.db = db;
        this.json = json;
    }

    ObjectNode object(String jsonText) {
        try {
            return (ObjectNode) json.readTree(jsonText);
        } catch (Exception ex) {
            throw new IllegalStateException("Invalid persisted object", ex);
        }
    }

    List<ObjectNode> list(String sql, Object... params) {
        return db.query(
                "SELECT row_to_json(r)::text FROM (" + sql + ") r",
                (rs, i) -> object(rs.getString(1)),
                params);
    }

    ObjectNode one(String sql, Object... params) {
        var result = list(sql, params);
        if (result.isEmpty()) throw ApiFault.missing();
        return result.getFirst();
    }

    record Page(List<ObjectNode> items, long total, int page, int size) {}

    Page page(
            String select,
            String from,
            String order,
            Map<String, String> query,
            List<Object> params) {
        int page, size;
        try {
            page = Integer.parseInt(query.getOrDefault("page", "1"));
            size = Integer.parseInt(query.getOrDefault("size", "20"));
        } catch (NumberFormatException ex) {
            throw ApiFault.invalid("Invalid pagination");
        }
        if (page < 1 || size < 1 || size > 100) throw ApiFault.invalid("Invalid page or size");
        long total = db.queryForObject("SELECT count(*) " + from, Long.class, params.toArray());
        var arguments = new ArrayList<>(params);
        arguments.add(size);
        arguments.add((long) (page - 1) * size);
        return new Page(
                list(
                        "SELECT "
                                + select
                                + " "
                                + from
                                + " ORDER BY "
                                + order
                                + " LIMIT ? OFFSET ?",
                        arguments.toArray()),
                total,
                page,
                size);
    }
}
