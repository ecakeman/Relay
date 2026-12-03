package dev.relay.platform;

import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.stereotype.Repository;

import java.time.OffsetDateTime;
import java.time.format.DateTimeParseException;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.UUID;

@Repository
class Reports {
    private final Rows rows;
    private static final String REQUEST_FIELDS =
            """
            r.request_id,r.member_id,r.key_id,r.model_id,r.model_name,r.pool_id,r.account_id,r.owner_id,r.protocol,r.operation,
            r.status,r.error_class,r.started_at,r.finished_at,r.latency_ms,r.http_status,r.upstream_status,r.upstream_request_id,
            r.input_tokens,r.output_tokens,r.cache_read_tokens,r.cache_write_tokens,r.usage_source,r.instance_id,
            m.name AS member_name,p.name AS pool_name,a.name AS account_name,o.name AS owner_name
            """;
    private static final String REQUEST_FROM =
            """
            FROM request_records r LEFT JOIN members m ON r.member_id=m.id LEFT JOIN members o ON r.owner_id=o.id
            LEFT JOIN pools p ON r.pool_id=p.id LEFT JOIN accounts a ON r.account_id=a.id
            """;

    Reports(Rows rows) {
        this.rows = rows;
    }

    private record Filter(String where, List<Object> args) {}

    private Filter filter(Map<String, String> query) {
        List<Object> args = new ArrayList<>();
        var where = new StringBuilder(" WHERE true");
        for (String field : List.of("member_id", "model_id", "pool_id", "account_id", "owner_id")) {
            if (query.containsKey(field)) {
                where.append(" AND r.").append(field).append("=?");
                args.add(Fields.uuid(query.get(field)));
            }
        }
        if (query.containsKey("status")) {
            where.append(" AND r.status=?");
            args.add(query.get("status"));
        }
        try {
            var from = query.containsKey("from") ? OffsetDateTime.parse(query.get("from")) : null;
            var to = query.containsKey("to") ? OffsetDateTime.parse(query.get("to")) : null;
            if (from != null && to != null && !from.isBefore(to))
                throw ApiFault.invalid("Invalid time range");
            if (from != null) {
                where.append(" AND r.started_at>=?");
                args.add(from);
            }
            if (to != null) {
                where.append(" AND r.started_at<?");
                args.add(to);
            }
        } catch (DateTimeParseException ex) {
            throw ApiFault.invalid("Invalid RFC 3339 time");
        }
        return new Filter(where.toString(), args);
    }

    Rows.Page requests(Map<String, String> query) {
        var filter = filter(query);
        return rows.page(
                REQUEST_FIELDS,
                REQUEST_FROM + filter.where(),
                "r.started_at DESC,r.request_id",
                query,
                filter.args());
    }

    ObjectNode detail(UUID requestId) {
        return rows.one(
                "SELECT " + REQUEST_FIELDS + ",r.native " + REQUEST_FROM + " WHERE r.request_id=?",
                requestId);
    }

    ObjectNode usage(Map<String, String> query) {
        var f = filter(query);
        String from = " FROM request_records r" + f.where();
        String counts =
                "count(*) AS requests,count(*) FILTER(WHERE status='succeeded') AS"
                        + " succeeded,count(*) FILTER(WHERE status='upstream_error') AS"
                        + " upstream_errors";
        var result =
                rows.one(
                        "SELECT "
                                + counts
                                + """
                                ,sum(input_tokens) FILTER(WHERE operation='generate') AS input_tokens,
                                sum(output_tokens) FILTER(WHERE operation='generate') AS output_tokens,
                                sum(cache_read_tokens) FILTER(WHERE operation='generate') AS cache_read_tokens,
                                sum(cache_write_tokens) FILTER(WHERE operation='generate') AS cache_write_tokens,
                                count(*) FILTER(WHERE usage_source='reported') AS reported,count(*) FILTER(WHERE usage_source='estimated') AS estimated,
                                count(*) FILTER(WHERE usage_source='missing') AS missing
                                """
                                + from,
                        f.args().toArray());
        var trend =
                rows.list(
                        "SELECT (started_at AT TIME ZONE 'UTC')::date AS day,"
                                + counts
                                + from
                                + " GROUP BY day ORDER BY day",
                        f.args().toArray());
        result.putArray("trend").addAll(trend);
        return result;
    }

    Map<String, Map<String, Long>> summary() {
        return Map.of(
                "pools",
                healthCounts("pools", "pool"),
                "accounts",
                healthCounts("accounts", "account"));
    }

    private Map<String, Long> healthCounts(String table, String type) {
        var values = new LinkedHashMap<String, Long>();
        for (String state : List.of("healthy", "degraded", "cooldown", "unavailable", "unknown"))
            values.put(state, 0L);
        rows.db.query(
                """
                SELECT CASE WHEN h.updated_at>=now()-interval '5 minutes' THEN h.status ELSE 'unknown' END bucket,count(*) total
                FROM %s r LEFT JOIN LATERAL (SELECT status,updated_at FROM resource_health WHERE resource_type=? AND resource_id=r.id
                  ORDER BY updated_at DESC,instance_id LIMIT 1) h ON true
                WHERE r.enabled AND NOT r.deleted GROUP BY bucket
                """
                        .formatted(table),
                rs -> {
                    while (rs.next()) values.put(rs.getString("bucket"), rs.getLong("total"));
                    return null;
                },
                type);
        return values;
    }

    Rows.Page history(Map<String, String> query) {
        var from = new StringBuilder("FROM health_changes WHERE true");
        var args = new ArrayList<Object>();
        if (query.containsKey("resource_type")) {
            String type = query.get("resource_type");
            if (!List.of("pool", "account").contains(type))
                throw ApiFault.invalid("Invalid resource type");
            from.append(" AND resource_type=?");
            args.add(type);
        }
        if (query.containsKey("resource_id")) {
            from.append(" AND resource_id=?");
            args.add(Fields.uuid(query.get("resource_id")));
        }
        return rows.page(
                "resource_type,resource_id,status,health,current_concurrency,cooldown_until,observed_at,instance_id",
                from.toString(),
                "observed_at DESC,event_id",
                query,
                args);
    }
}
