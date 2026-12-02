package dev.relay.platform.usage;

import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

import java.math.BigDecimal;
import java.math.RoundingMode;
import java.sql.Timestamp;
import java.util.List;
import java.util.UUID;

@Service
class UsageBilling {
    private record Facts(
            long userId,
            long keyId,
            String project,
            String model,
            Timestamp started,
            String metering,
            Long input,
            Long output,
            boolean rejectedBeforeDispatch) {}

    private record Price(long id, BigDecimal input, BigDecimal output) {}

    private final JdbcTemplate db;

    UsageBilling(JdbcTemplate db) {
        this.db = db;
    }

    static BigDecimal cost(long input, long output, BigDecimal inputPrice, BigDecimal outputPrice) {
        return inputPrice
                .multiply(BigDecimal.valueOf(input))
                .add(outputPrice.multiply(BigDecimal.valueOf(output)))
                .movePointLeft(3)
                .setScale(6, RoundingMode.HALF_UP);
    }

    @Transactional
    public void settle(UUID id) {
        // Serializes duplicate deliveries and replays, including the first delivery with no
        // settlement row yet.
        Facts event = lockedFacts(id);
        if (db.queryForObject(
                "SELECT EXISTS(SELECT 1 FROM usage_settlements WHERE request_id=? AND"
                        + " status<>'NEEDS_REVIEW')",
                Boolean.class,
                id)) return;
        if (event.rejectedBeforeDispatch()) {
            save(id, "NO_CHARGE", "REJECTED_BEFORE_DISPATCH", null, BigDecimal.ZERO);
            return;
        }
        if (!event.metering().equals("REPORTED")) {
            save(id, "NEEDS_REVIEW", "USAGE_" + event.metering(), null, null);
            return;
        }
        if (event.input() == 0 && event.output() == 0) {
            save(id, "NO_CHARGE", "ZERO_REPORTED_USAGE", null, BigDecimal.ZERO);
            return;
        }
        if (!db.queryForObject(
                "SELECT EXISTS(SELECT 1 FROM api_keys WHERE id=? AND user_id=? AND project_id=?)",
                Boolean.class,
                event.keyId(),
                event.userId(),
                event.project())) {
            save(id, "NEEDS_REVIEW", "UNKNOWN_KEY_OWNERSHIP", null, null);
            return;
        }
        List<Price> prices = pricesAtStart(event);
        if (prices.isEmpty()) {
            save(id, "NEEDS_REVIEW", "NO_PRICE_AT_START", null, null);
            return;
        }
        Price price = prices.getFirst();
        BigDecimal amount = cost(event.input(), event.output(), price.input(), price.output());
        debitAccount(id, event, amount);
        save(id, "SETTLED", "REPORTED_USAGE", price, amount);
    }

    private Facts lockedFacts(UUID id) {
        return db.queryForObject(
                """
SELECT user_id,key_id,project_id,model,started_at,usage_status,input_tokens,output_tokens,
    (status='FAILED' AND provider='' AND coalesce(payload->>'upstreamModel','')=''
     AND payload->'attempts'='[]'::jsonb AND usage_status='MISSING'
     AND input_tokens IS NULL AND output_tokens IS NULL AND total_tokens IS NULL
     AND payload->>'upstreamCost' IS NULL
     AND (http_status IN (400,401,403,413,429)
         OR (http_status=503 AND payload->>'rejectionReason'='RATE_LIMIT_UNAVAILABLE')))
FROM usage_events WHERE request_id=? FOR UPDATE
""",
                (r, n) ->
                        new Facts(
                                r.getLong(1),
                                r.getLong(2),
                                r.getString(3),
                                r.getString(4),
                                r.getTimestamp(5),
                                r.getString(6),
                                r.getObject(7, Long.class),
                                r.getObject(8, Long.class),
                                r.getBoolean(9)),
                id);
    }

    private List<Price> pricesAtStart(Facts event) {
        return db.query(
                """
SELECT p.id,p.input_price,p.output_price FROM model_prices p JOIN models m ON m.id=p.model_id
WHERE m.alias=? AND p.effective_at<=? ORDER BY p.effective_at DESC,p.id DESC LIMIT 1
""",
                (r, n) -> new Price(r.getLong(1), r.getBigDecimal(2), r.getBigDecimal(3)),
                event.model(),
                event.started());
    }

    private void debitAccount(UUID id, Facts event, BigDecimal amount) {
        BigDecimal balance =
                db.queryForObject(
                        "UPDATE accounts SET balance=balance-?,updated_at=now() WHERE user_id=?"
                                + " RETURNING balance",
                        BigDecimal.class,
                        amount,
                        event.userId());
        db.update(
                "INSERT INTO ledger_entries(user_id,kind,amount,balance_after,request_id,reason)"
                        + " VALUES (?,'USAGE',?,?,?,?)",
                event.userId(),
                amount.negate(),
                balance,
                id.toString(),
                "Model usage: " + event.model());
    }

    private void save(UUID id, String status, String reason, Price price, BigDecimal amount) {
        db.update(
                """
INSERT INTO usage_settlements(request_id,status,reason,price_id,input_price,output_price,amount)
VALUES (?,?,?,?,?,?,?) ON CONFLICT(request_id) DO UPDATE SET status=excluded.status,reason=excluded.reason,
price_id=excluded.price_id,input_price=excluded.input_price,output_price=excluded.output_price,
amount=excluded.amount,settled_at=now() WHERE usage_settlements.status='NEEDS_REVIEW'
""",
                id,
                status,
                reason,
                price == null ? null : price.id(),
                price == null ? null : price.input(),
                price == null ? null : price.output(),
                amount);
    }

    @Transactional
    public void analyze(UUID id) {
        // Read the immutable facts that Java committed when it advanced the gateway cursor.
        int inserted =
                db.update(
                        """
INSERT INTO usage_statistics(request_id,user_id,key_id,project_id,model,started_at,status,success,duration_ms,
        input_tokens,output_tokens,total_tokens,usage_status)
SELECT request_id,user_id,key_id,project_id,model,started_at,status,
    (http_status BETWEEN 200 AND 299 AND status='SUCCESS'),
    duration_ms,input_tokens,output_tokens,total_tokens,usage_status FROM usage_events WHERE request_id=?
ON CONFLICT DO NOTHING
""",
                        id);
        if (inserted == 0
                && !db.queryForObject(
                        "SELECT EXISTS(SELECT 1 FROM usage_statistics WHERE request_id=?)",
                        Boolean.class,
                        id)) throw new IllegalStateException("Missing persisted usage event");
    }
}
