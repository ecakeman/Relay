package dev.relay.platform.usage;

import com.fasterxml.jackson.databind.DeserializationFeature;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.ObjectReader;

import dev.relay.gateway.v1.UsagePage;
import dev.relay.gateway.v1.UsageRecord;

import org.springframework.dao.DataAccessException;
import org.springframework.http.HttpStatus;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;
import org.springframework.transaction.interceptor.TransactionAspectSupport;
import org.springframework.web.server.ResponseStatusException;

import java.io.IOException;
import java.sql.Timestamp;
import java.time.DateTimeException;
import java.util.UUID;

@Service
class UsageInbox {
    private final JdbcTemplate db;
    private final ObjectMapper mapper;
    private final ObjectReader journalReader;

    UsageInbox(JdbcTemplate db, ObjectMapper mapper) {
        this.db = db;
        this.mapper = mapper;
        this.journalReader =
                mapper.reader()
                        .with(
                                DeserializationFeature.USE_BIG_DECIMAL_FOR_FLOATS,
                                DeserializationFeature.FAIL_ON_TRAILING_TOKENS);
    }

    long cursor() {
        return db.queryForObject(
                "SELECT cursor_value FROM collector_checkpoints WHERE source='gateway'",
                Long.class);
    }

    @Transactional
    public void collect(long after, UsagePage page) {
        long current =
                db.queryForObject(
                        "SELECT cursor_value FROM collector_checkpoints WHERE source='gateway' FOR"
                            + " UPDATE",
                        Long.class);
        if (current != after) return;
        if (page == null) throw new IllegalArgumentException("Gateway returned no page");
        long last = after;
        for (var item : page.getItemsList()) {
            // Only the committed bbolt key establishes the position of a damaged journal value.
            if (item.getCursor() <= last)
                throw new IllegalArgumentException("Gateway cursors are not strictly increasing");
            last = item.getCursor();
            collectRecord(item);
        }
        if (last != page.getNextCursor())
            throw new IllegalArgumentException("Gateway nextCursor differs from last record");
        db.update(
                "UPDATE collector_checkpoints SET"
                    + " cursor_value=?,last_collection_at=now(),last_error=NULL WHERE"
                    + " source='gateway'",
                last);
    }

    private void collectRecord(UsageRecord item) {
        byte[] bytes = item.getRawPayload().toByteArray();
        JsonNode raw;
        UsageEvent event;
        String json;
        try {
            raw = journalReader.readTree(bytes);
            event = UsageEvent.read(item, raw, mapper);
            json = raw.toString();
        } catch (IOException | IllegalArgumentException | DateTimeException ex) {
            quarantine(item, bytes, "Invalid or inconsistent gateway journal evidence");
            return;
        }
        // Some syntactically valid JSON values cannot be represented by PostgreSQL JSONB.
        // A savepoint keeps that record local; connectivity, schema and transaction failures
        // propagate.
        var tx = TransactionAspectSupport.currentTransactionStatus();
        var savepoint = tx.createSavepoint();
        try {
            int inserted =
                    db.update(
                            """
INSERT INTO usage_events(request_id,source_cursor,user_id,key_id,project_id,model,provider,started_at,ended_at,
    status,http_status,input_tokens,output_tokens,total_tokens,usage_status,duration_ms,payload,gateway_raw)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?::jsonb,?) ON CONFLICT(request_id) DO NOTHING
""",
                            event.requestId(),
                            event.cursor(),
                            event.userId(),
                            event.keyId(),
                            event.projectId(),
                            event.model(),
                            event.provider(),
                            Timestamp.from(event.startedAt()),
                            Timestamp.from(event.endedAt()),
                            event.status(),
                            event.httpStatus(),
                            event.inputTokens(),
                            event.outputTokens(),
                            event.effectiveTotal(),
                            event.meteringStatus(),
                            event.durationMs(),
                            json,
                            bytes);
            if (inserted == 1) {
                db.update("INSERT INTO usage_outbox(request_id) VALUES (?)", event.requestId());
            } else {
                quarantine(item, bytes, "Request ID already belongs to an earlier journal cursor");
            }
        } catch (DataAccessException ex) {
            if (!(ex.getMostSpecificCause() instanceof java.sql.SQLException sql)
                    || sql.getSQLState() == null
                    || !sql.getSQLState().startsWith("22")) throw ex;
            tx.rollbackToSavepoint(savepoint);
            quarantine(
                    item,
                    bytes,
                    "PostgreSQL cannot represent journal evidence (" + sql.getSQLState() + ")");
        }
        tx.releaseSavepoint(savepoint);
    }

    private void quarantine(UsageRecord item, byte[] bytes, String reason) {
        // The header can be as corrupt as the body, including characters that PG text cannot store.
        db.update(
                "INSERT INTO usage_quarantine(source_cursor,request_id,payload,reason) VALUES"
                    + " (?,?,?,?)",
                item.getCursor(),
                UsageEvent.canonicalRequestId(item.getRequestId()),
                bytes,
                reason);
    }

    @Transactional
    public void replay(UUID id, long adminId) {
        if (db.update(
                        """
UPDATE usage_outbox SET published_at=NULL,attempts=0,available_at=now(),last_error=NULL,claim_token=NULL,lease_until=NULL
WHERE request_id=?
""",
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
