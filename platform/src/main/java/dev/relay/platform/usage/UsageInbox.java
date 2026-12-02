package dev.relay.platform.usage;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.ObjectReader;
import com.fasterxml.jackson.databind.DeserializationFeature;
import dev.relay.gateway.v1.UsagePage;

import org.springframework.http.HttpStatus;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;
import org.springframework.web.server.ResponseStatusException;

import java.sql.Timestamp;
import java.util.ArrayList;
import java.io.IOException;
import java.util.List;
import java.util.UUID;

@Service
class UsageInbox {
    record Page(List<JsonNode> items, long nextCursor) {}

    private final JdbcTemplate db;
    private final ObjectMapper mapper;
    private final ObjectReader journalReader;

    UsageInbox(JdbcTemplate db, ObjectMapper mapper) {
        this.db = db;
        this.mapper = mapper;
        this.journalReader = mapper.reader().with(DeserializationFeature.USE_BIG_DECIMAL_FOR_FLOATS);
    }

    @Transactional
    public void collect(long requestedAfter, UsagePage page) {
        var records = new ArrayList<JsonNode>(page.getItemsCount());
        for (var item : page.getItemsList()) {
            try {
                JsonNode raw = journalReader.readTree(item.getRawPayload().newInput());
                if (raw == null || !raw.path("cursor").isIntegralNumber()
                        || raw.path("cursor").longValue() != item.getCursor()
                        || !raw.path("requestId").asText().equals(item.getRequestId())) {
                    throw new IllegalArgumentException("Journal identity differs from the protobuf record");
                }
                records.add(raw);
            } catch (IOException ex) {
                throw new IllegalArgumentException("Invalid gateway journal JSON", ex);
            }
        }
        collect(requestedAfter, new Page(records, page.getNextCursor()));
    }

    long cursor() {
        return db.queryForObject(
                "SELECT cursor_value FROM collector_checkpoints WHERE source='gateway'",
                Long.class);
    }

    @Transactional
    public void collect(long requestedAfter, Page page) {
        long committed =
                db.queryForObject(
                        "SELECT cursor_value FROM collector_checkpoints WHERE source='gateway' FOR"
                            + " UPDATE",
                        Long.class);
        if (committed != requestedAfter)
            return; // Another collector committed while this request was in flight.
        if (page == null || page.items() == null)
            throw new IllegalArgumentException("Gateway returned no page");
        long last = committed;
        for (JsonNode raw : page.items()) {
            UsageEvent e = UsageEvent.read(raw, mapper);
            if (e.cursor() <= last)
                throw new IllegalArgumentException("Gateway cursors are not strictly increasing");
            last = e.cursor();
            int added =
                    db.update(
                            """
INSERT INTO usage_events(request_id,source_cursor,user_id,key_id,project_id,model,provider,started_at,ended_at,
    status,http_status,input_tokens,output_tokens,total_tokens,usage_status,duration_ms,payload)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?::jsonb) ON CONFLICT(request_id) DO NOTHING
""",
                            e.requestId(),
                            e.cursor(),
                            e.userId(),
                            e.keyId(),
                            text(e.projectId()),
                            text(e.model()),
                            text(e.provider()),
                            Timestamp.from(e.startedAt()),
                            Timestamp.from(e.endedAt()),
                            e.status(),
                            e.httpStatus(),
                            e.inputTokens(),
                            e.outputTokens(),
                            e.effectiveTotal(),
                            e.meteringStatus(),
                            e.durationMs(),
                            raw.toString());
            if (added == 1)
                db.update("INSERT INTO usage_outbox(request_id) VALUES (?)", e.requestId());
        }
        if (page.nextCursor() != last)
            throw new IllegalArgumentException("Gateway nextCursor does not match the last record");
        db.update(
                "UPDATE collector_checkpoints SET"
                    + " cursor_value=?,last_collection_at=now(),last_error=NULL WHERE"
                    + " source='gateway'",
                last);
    }

    private static String text(String value) {
        return value == null ? "" : value;
    }

    @Transactional
    public void replay(UUID id, long adminId) {
        if (db.update(
                        "UPDATE usage_outbox SET"
                            + " published_at=NULL,attempts=0,available_at=now(),last_error=NULL"
                            + " WHERE request_id=?",
                        id)
                == 0)
            throw new ResponseStatusException(HttpStatus.NOT_FOUND, "Usage record not found");
        db.update(
                """
INSERT INTO admin_audit_logs(admin_id,action,target_type,target_id,detail)
SELECT ?,'REPLAY_USAGE','USAGE',source_cursor,request_id::text FROM usage_events WHERE request_id=?
""",
                adminId,
                id);
    }
}
