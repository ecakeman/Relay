package dev.relay.platform.usage;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.DeserializationFeature;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.ObjectReader;
import com.fasterxml.jackson.databind.cfg.JsonNodeFeature;
import com.fasterxml.jackson.databind.node.ObjectNode;

import dev.relay.platform.shared.Page;
import dev.relay.platform.shared.Problem;

import org.springframework.http.HttpStatus;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Service;
import org.springframework.web.server.ResponseStatusException;

import java.sql.Timestamp;
import java.time.YearMonth;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.UUID;

@Service
class UsageQueries {
    private final JdbcTemplate db;
    private final ObjectReader evidenceReader;

    UsageQueries(JdbcTemplate db, ObjectMapper mapper) {
        this.db = db;
        this.evidenceReader =
                mapper.readerFor(ObjectNode.class)
                        .with(DeserializationFeature.USE_BIG_DECIMAL_FOR_FLOATS)
                        .without(JsonNodeFeature.STRIP_TRAILING_BIGDECIMAL_ZEROES);
    }

    private record Filter(String where, Object[] args, int page, int size) {}

    private static Filter filter(Long owner, Map<String, String> q, String statusColumn) {
        StringBuilder sql = new StringBuilder(" WHERE true");
        List<Object> args = new ArrayList<>();
        int page;
        int size;
        try {
            page = Integer.parseInt(q.getOrDefault("page", "1"));
            size = Integer.parseInt(q.getOrDefault("size", "20"));
            if (owner != null) add(sql, args, "e.user_id=?", owner);
            else if (present(q, "userId"))
                add(sql, args, "e.user_id=?", Long.valueOf(q.get("userId")));
            if (present(q, "keyId")) add(sql, args, "e.key_id=?", Long.valueOf(q.get("keyId")));
            if (present(q, "projectId")) add(sql, args, "e.project_id=?", q.get("projectId"));
            if (present(q, "model")) add(sql, args, "e.model=?", q.get("model"));
            if (present(q, "status")) add(sql, args, statusColumn + "=?", q.get("status"));
            if (present(q, "requestId"))
                add(sql, args, "e.request_id=?", UUID.fromString(q.get("requestId")));
            if (present(q, "month")) {
                YearMonth month = YearMonth.parse(q.get("month"));
                add(
                        sql,
                        args,
                        "e.started_at>=?",
                        Timestamp.from(month.atDay(1).atStartOfDay(ZoneOffset.UTC).toInstant()));
                add(
                        sql,
                        args,
                        "e.started_at<?",
                        Timestamp.from(
                                month.plusMonths(1)
                                        .atDay(1)
                                        .atStartOfDay(ZoneOffset.UTC)
                                        .toInstant()));
            }
        } catch (IllegalArgumentException | java.time.DateTimeException ex) {
            throw Problem.bad("Invalid usage query parameters");
        }
        return new Filter(sql.toString(), args.toArray(), page, size);
    }

    private static boolean present(Map<String, String> q, String key) {
        return q.containsKey(key) && !q.get(key).isBlank();
    }

    private static void add(
            StringBuilder where, List<Object> args, String condition, Object value) {
        where.append(" AND ").append(condition);
        args.add(value);
    }

    Page<ObjectNode> usage(Long owner, Map<String, String> query) {
        Filter f = filter(owner, query, "e.status");
        var page =
                Page.query(
                        db,
                        "SELECT e.payload::text AS raw,e.usage_status,e.total_tokens FROM"
                            + " usage_events e"
                                + f.where(),
                        "e.started_at DESC,e.request_id",
                        f.page(),
                        f.size(),
                        f.args());
        List<ObjectNode> rows =
                page.items().stream()
                        .map(
                                row -> {
                                    try {
                                        ObjectNode event =
                                                evidenceReader.readValue((String) row.get("raw"));
                                        event.put("usageStatus", (String) row.get("usage_status"));
                                        event.put("totalTokens", (Long) row.get("total_tokens"));
                                        return event;
                                    } catch (JsonProcessingException ex) {
                                        throw new IllegalStateException(
                                                "Invalid persisted usage event", ex);
                                    }
                                })
                        .toList();
        return new Page<>(rows, page.total());
    }

    Page<Map<String, Object>> settlements(Long owner, Map<String, String> query) {
        Filter f = filter(owner, query, "s.status");
        return Page.query(
                db,
                """
SELECT e.request_id AS "requestId",e.user_id AS "userId",e.key_id AS "keyId",e.project_id AS "projectId",e.model,
       e.started_at AS "startedAt",s.status,s.reason,s.price_id AS "priceId",s.input_price AS "inputPrice",
       s.output_price AS "outputPrice",e.input_tokens AS "inputTokens",e.output_tokens AS "outputTokens",s.amount,
       s.settled_at AS "settledAt" FROM usage_settlements s JOIN usage_events e USING(request_id)
"""
                        + f.where(),
                "e.started_at DESC,e.request_id",
                f.page(),
                f.size(),
                f.args());
    }

    Page<Map<String, Object>> bills(Long owner, Map<String, String> query) {
        Filter f = filter(owner, query, "s.status");
        return Page.query(
                db,
                """
SELECT to_char(e.started_at AT TIME ZONE 'UTC','YYYY-MM') AS month,e.user_id AS "userId",count(*) AS "requestCount",
       coalesce(sum(e.input_tokens),0) AS "inputTokens",coalesce(sum(e.output_tokens),0) AS "outputTokens",sum(s.amount) AS amount
FROM usage_settlements s JOIN usage_events e USING(request_id)
"""
                        + f.where()
                        + " AND s.status IN ('SETTLED','NO_CHARGE') GROUP BY 1,2",
                "month DESC,\"userId\"",
                f.page(),
                f.size(),
                f.args());
    }

    Map<String, Object> keyStats(long owner, long key, Map<String, String> query) {
        if (!db.queryForObject(
                "SELECT EXISTS(SELECT 1 FROM api_keys WHERE id=? AND user_id=?)",
                Boolean.class,
                key,
                owner))
            throw new ResponseStatusException(HttpStatus.NOT_FOUND, "API Key not found");
        var scoped = new LinkedHashMap<>(query);
        scoped.put("keyId", Long.toString(key));
        return statistics(owner, scoped);
    }

    Map<String, Object> statistics(Long owner, Map<String, String> query) {
        Filter f = filter(owner, query, "e.status");
        String from = " FROM usage_statistics e" + f.where();
        String totals =
                """
count(*) AS "requestCount",coalesce(sum(e.input_tokens) FILTER (WHERE e.usage_status='REPORTED'),0) AS "inputTokens",
coalesce(sum(e.output_tokens) FILTER (WHERE e.usage_status='REPORTED'),0) AS "outputTokens",
coalesce(sum(e.total_tokens) FILTER (WHERE e.usage_status='REPORTED'),0) AS "totalTokens"
""";
        Map<String, Object> result =
                new LinkedHashMap<>(
                        db.queryForMap(
                                "SELECT "
                                        + totals
                                        + """
,count(*) FILTER (WHERE e.success) AS "successCount",count(*) FILTER (WHERE NOT e.success) AS "errorCount",
count(*) FILTER (WHERE e.usage_status='ESTIMATED') AS "estimatedCount",count(*) FILTER (WHERE e.usage_status='MISSING') AS "missingCount",
count(*) FILTER (WHERE e.usage_status='PARTIAL') AS "partialCount",coalesce(round(avg(e.duration_ms),2),0) AS "averageDurationMs"
"""
                                        + from,
                                f.args()));
        result.put(
                "totalCost",
                db.queryForObject(
                        "SELECT coalesce(sum(s.amount),0) FROM usage_settlements s JOIN"
                            + " usage_events e USING(request_id)"
                                + f.where()
                                + " AND s.status='SETTLED'",
                        java.math.BigDecimal.class,
                        f.args()));
        result.put(
                "byModel",
                db.queryForList(
                        "SELECT e.model," + totals + from + " GROUP BY 1 ORDER BY count(*) DESC,1",
                        f.args()));
        result.put(
                "byDay",
                db.queryForList(
                        "SELECT to_char(e.started_at AT TIME ZONE 'UTC','YYYY-MM-DD') AS day,"
                                + totals
                                + from
                                + " GROUP BY 1 ORDER BY 1",
                        f.args()));
        return result;
    }
}
