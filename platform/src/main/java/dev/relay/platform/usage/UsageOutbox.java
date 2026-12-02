package dev.relay.platform.usage;

import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Repository;
import org.springframework.transaction.annotation.Transactional;

import java.util.Optional;
import java.util.UUID;

@Repository
class UsageOutbox {
    record Claim(UUID requestId, UUID token, byte[] payload) {}

    private final JdbcTemplate db;

    UsageOutbox(JdbcTemplate db) {
        this.db = db;
    }

    @Transactional
    public Optional<Claim> claim() {
        UUID token = UUID.randomUUID();
        return db
                .query(
                        """
WITH due AS (
    SELECT request_id FROM usage_outbox
    WHERE published_at IS NULL AND available_at <= now()
      AND (lease_until IS NULL OR lease_until <= now())
    ORDER BY available_at, request_id LIMIT 1 FOR UPDATE SKIP LOCKED
)
UPDATE usage_outbox o SET claim_token=?, lease_until=now()+interval '30 seconds'
FROM due JOIN usage_events e USING(request_id) WHERE o.request_id=due.request_id
RETURNING o.request_id,convert_to(e.payload::text, 'UTF8')
""",
                        (rs, n) -> new Claim(rs.getObject(1, UUID.class), token, rs.getBytes(2)),
                        token)
                .stream()
                .findFirst();
    }

    public void confirm(Claim claim) {
        db.update(
                """
UPDATE usage_outbox SET published_at=now(), last_error=NULL, claim_token=NULL, lease_until=NULL
WHERE request_id=? AND claim_token=?
""",
                claim.requestId(),
                claim.token());
    }

    public void retry(Claim claim, String reason) {
        db.update(
                """
UPDATE usage_outbox SET attempts=attempts+1, last_error=?, claim_token=NULL, lease_until=NULL,
    available_at=now()+least(60,2*(attempts+1))*interval '1 second'
WHERE request_id=? AND claim_token=?
""",
                reason,
                claim.requestId(),
                claim.token());
    }
}
