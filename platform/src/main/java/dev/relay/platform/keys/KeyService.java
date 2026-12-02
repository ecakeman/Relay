package dev.relay.platform.keys;

import dev.relay.platform.accounts.AuditLog;
import dev.relay.platform.security.SessionUser;
import dev.relay.platform.shared.Page;
import dev.relay.platform.shared.Problem;
import dev.relay.platform.shared.Secrets;
import dev.relay.platform.sync.GatewaySync;

import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

import java.util.LinkedHashMap;
import java.util.Map;

@Service
public class KeyService {
    private static final String SELECT =
            """
SELECT k.id,k.user_id AS "userId",k.project_id AS "projectId",k.name,k.prefix,k.enabled,
(u.enabled AND k.enabled AND k.deleted_at IS NULL) AS "effectiveEnabled",k.created_at AS "createdAt",
(s.version=s.synced_version) AS synced,s.last_error AS "syncError",s.version
FROM api_keys k JOIN users u ON u.id=k.user_id JOIN gateway_sync s ON s.resource_type='KEY' AND s.resource_id=k.id
""";
    private final JdbcTemplate db;
    private final GatewaySync sync;
    private final AuditLog audit;

    public KeyService(JdbcTemplate db, GatewaySync sync, AuditLog audit) {
        this.db = db;
        this.sync = sync;
        this.audit = audit;
    }

    public Page<Map<String, Object>> list(Long userId, int page, int size) {
        String query = SELECT + " WHERE k.deleted_at IS NULL";
        return userId == null
                ? Page.query(db, query, "k.id DESC", page, size)
                : Page.query(db, query + " AND k.user_id=?", "k.id DESC", page, size, userId);
    }

    private void lockOwner(long owner) {
        if (db.queryForList("SELECT id FROM users WHERE id=? FOR UPDATE", Long.class, owner)
                .isEmpty()) throw Problem.missing("User not found");
    }

    public record Result(long id, String secret) {}

    @Transactional
    public Result create(
            SessionUser actor, long owner, String name, String projectId, boolean managed) {
        lockOwner(owner);
        String secret = Secrets.issue("rk_");
        long id =
                db.queryForObject(
                        """
INSERT INTO api_keys(user_id,name,project_id,key_hash,prefix) VALUES(?,?,?,?,?) RETURNING id
""",
                        Long.class,
                        owner,
                        name,
                        projectId,
                        Secrets.hash(secret),
                        secret.substring(0, 10));
        sync.changed("KEY", id);
        if (managed) audit.add(actor.id(), "CREATE_KEY", "KEY", id, "For user " + owner);
        return new Result(id, secret);
    }

    public enum Action {
        DISABLE,
        ROTATE,
        DELETE
    }

    @Transactional
    public Result modify(SessionUser actor, long id, Action action, boolean managed) {
        var owners =
                db.queryForList(
                        "SELECT user_id FROM api_keys WHERE id=? AND deleted_at IS NULL",
                        Long.class,
                        id);
        if (owners.isEmpty() || (!managed && owners.getFirst() != actor.id()))
            throw Problem.missing("API key not found");
        lockOwner(owners.getFirst());
        var state =
                db.queryForList(
                        "SELECT enabled FROM api_keys WHERE id=? AND deleted_at IS NULL FOR UPDATE",
                        Boolean.class,
                        id);
        if (state.isEmpty()) throw Problem.missing("API key not found");
        String secret = null;
        switch (action) {
            case ROTATE -> {
                if (!state.getFirst()) throw Problem.conflict("Disabled keys cannot be rotated");
                secret = Secrets.issue("rk_");
                db.update(
                        "UPDATE api_keys SET key_hash=?,prefix=? WHERE id=?",
                        Secrets.hash(secret),
                        secret.substring(0, 10),
                        id);
            }
            case DISABLE -> db.update("UPDATE api_keys SET enabled=false WHERE id=?", id);
            case DELETE ->
                    db.update("UPDATE api_keys SET enabled=false,deleted_at=now() WHERE id=?", id);
        }
        sync.changed("KEY", id);
        if (managed)
            audit.add(
                    actor.id(), action.name() + "_KEY", "KEY", id, "For user " + owners.getFirst());
        return new Result(id, secret);
    }

    public Map<String, Object> response(Result result) {
        sync.deliver("KEY", result.id);
        var metadata = new LinkedHashMap<>(db.queryForMap(SELECT + " WHERE k.id=?", result.id));
        if (result.secret != null) metadata.put("secret", result.secret);
        return metadata;
    }
}
