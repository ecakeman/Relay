package dev.relay.platform.catalog;

import dev.relay.platform.accounts.AuditLog;
import dev.relay.platform.accounts.Credits;
import dev.relay.platform.shared.Page;
import dev.relay.platform.shared.Problem;
import dev.relay.platform.sync.GatewaySync;

import jakarta.validation.constraints.*;

import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

import java.math.BigDecimal;
import java.util.Map;

@Service
public class ModelCatalog {
    private static final String CATALOG_CODE = "[A-Za-z0-9][A-Za-z0-9._:-]{0,99}";
    private static final String GATEWAY_ALIAS = "[A-Za-z0-9][A-Za-z0-9._-]{0,99}";

    public record Edit(
            @Pattern(regexp = CATALOG_CODE) String code,
            @Pattern(regexp = GATEWAY_ALIAS) String alias,
            @Pattern(regexp = GATEWAY_ALIAS) String gatewayAlias,
            @Size(min = 1, max = 100) String displayName,
            @Size(min = 1, max = 64) String category,
            @Size(max = 1000) String description,
            @Pattern(regexp = "OPENAI|ANTHROPIC") String protocol,
            Boolean enabled,
            @PositiveOrZero BigDecimal inputPrice,
            @PositiveOrZero BigDecimal outputPrice) {}

    public record Price(
            @NotNull @PositiveOrZero BigDecimal inputPrice,
            @NotNull @PositiveOrZero BigDecimal outputPrice) {}

    private static final String SELECT =
            """
SELECT m.id,m.code,m.alias,m.alias AS "gatewayAlias",m.display_name AS "displayName",m.category,
       m.description,m.protocol,m.enabled,p.input_price AS "inputPrice",p.output_price AS "outputPrice",
       p.id AS "priceVersion",p.effective_at AS "effectiveAt",s.version=s.synced_version AS synced,s.last_error AS "syncError"
FROM models m JOIN gateway_sync s ON s.resource_type='MODEL' AND s.resource_id=m.id
JOIN LATERAL (SELECT id,input_price,output_price,effective_at FROM model_prices WHERE model_id=m.id
              AND effective_at<=clock_timestamp() ORDER BY effective_at DESC,id DESC LIMIT 1) p ON true
""";
    private static final String PRICES =
            """
SELECT id,model_id AS "modelId",input_price AS "inputPrice",output_price AS "outputPrice",
       effective_at AS "effectiveAt",actor_id AS "actorId" FROM model_prices WHERE model_id=?
""";
    private final JdbcTemplate db;
    private final AuditLog audit;
    private final GatewaySync sync;

    public ModelCatalog(JdbcTemplate db, AuditLog audit, GatewaySync sync) {
        this.db = db;
        this.audit = audit;
        this.sync = sync;
    }

    public Page<Map<String, Object>> list(boolean admin, int page, int size) {
        return Page.query(db, SELECT + (admin ? "" : " WHERE m.enabled"), "m.id", page, size);
    }

    public Map<String, Object> detail(long id, boolean admin) {
        return db
                .queryForList(SELECT + " WHERE m.id=?" + (admin ? "" : " AND m.enabled"), id)
                .stream()
                .findFirst()
                .orElseThrow(() -> Problem.missing("Model not found"));
    }

    private static String alias(Edit data) {
        if (data.alias() != null
                && data.gatewayAlias() != null
                && !data.alias().equals(data.gatewayAlias())) {
            throw Problem.bad("alias and gatewayAlias must match");
        }
        return data.alias() != null ? data.alias() : data.gatewayAlias();
    }

    private static String text(String value, String fallback) {
        if (value == null) return fallback;
        if (value.isBlank()) throw Problem.bad("Model name and category must contain text");
        return value.strip();
    }

    @Transactional
    public long create(long admin, Edit data) {
        String alias = alias(data);
        if (alias == null || data.inputPrice() == null || data.outputPrice() == null) {
            throw Problem.bad("A gateway alias and both prices are required");
        }
        long id =
                db.queryForObject(
                        """
INSERT INTO models(code,alias,display_name,category,description,protocol,enabled) VALUES(?,?,?,?,?,?,?) RETURNING id
""",
                        Long.class,
                        data.code() == null ? alias : data.code(),
                        alias,
                        text(data.displayName(), alias),
                        text(data.category(), "chat"),
                        data.description() == null ? "" : data.description(),
                        data.protocol() == null ? "OPENAI" : data.protocol(),
                        data.enabled() == null || data.enabled());
        appendPrice(id, admin, new Price(data.inputPrice(), data.outputPrice()));
        sync.changed("MODEL", id);
        audit.add(admin, "CREATE_MODEL", "MODEL", id, "Added model " + alias);
        return id;
    }

    @Transactional
    public void update(long id, long admin, Edit data) {
        String current = lock(id);
        if (alias(data) != null && !current.equals(alias(data)))
            throw Problem.conflict(
                    "The gateway alias is immutable; create a new model for a different alias");
        if ((data.inputPrice() == null) != (data.outputPrice() == null))
            throw Problem.bad("Setting a price requires both input and output prices");
        db.update(
                """
UPDATE models SET code=coalesce(?,code),display_name=coalesce(?,display_name),category=coalesce(?,category),
      description=coalesce(?,description),protocol=coalesce(?,protocol),enabled=coalesce(?,enabled) WHERE id=?
""",
                data.code(),
                text(data.displayName(), null),
                text(data.category(), null),
                data.description(),
                data.protocol(),
                data.enabled(),
                id);
        if (data.inputPrice() != null) {
            appendPrice(id, admin, new Price(data.inputPrice(), data.outputPrice()));
            audit.add(admin, "CHANGE_PRICE", "MODEL", id, "Updated both per-1000-token prices");
        }
        sync.changed("MODEL", id);
        audit.add(
                admin,
                "UPDATE_MODEL",
                "MODEL",
                id,
                "Updated catalog entry "
                        + current
                        + (data.enabled() == null ? "" : ", enabled=" + data.enabled()));
    }

    private String lock(long id) {
        return db
                .queryForList("SELECT alias FROM models WHERE id=? FOR UPDATE", String.class, id)
                .stream()
                .findFirst()
                .orElseThrow(() -> Problem.missing("Model not found"));
    }

    private long appendPrice(long id, long actor, Price data) {
        var in = Credits.validate(data.inputPrice());
        var out = Credits.validate(data.outputPrice());
        if (in.signum() < 0 || out.signum() < 0) throw Problem.bad("Prices must be non-negative");
        return db.queryForObject(
                """
INSERT INTO model_prices(model_id,input_price,output_price,actor_id) VALUES(?,?,?,?) RETURNING id
""",
                Long.class,
                id,
                in,
                out,
                actor);
    }

    @Transactional
    public Map<String, Object> reprice(long id, long admin, Price data) {
        lock(id);
        long version = appendPrice(id, admin, data);
        audit.add(
                admin,
                "CHANGE_PRICE",
                "MODEL",
                id,
                "Version "
                        + version
                        + " per 1,000 input/output Tokens: "
                        + data.inputPrice()
                        + "/"
                        + data.outputPrice());
        return db.queryForMap(PRICES + " AND id=?", id, version);
    }

    public Page<Map<String, Object>> prices(long id, int page, int size) {
        return Page.query(db, PRICES, "effective_at DESC,id DESC", page, size, id);
    }
}
