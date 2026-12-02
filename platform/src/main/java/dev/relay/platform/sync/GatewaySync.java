package dev.relay.platform.sync;

import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Service;
import org.springframework.web.client.RestClientException;

import java.util.List;

@Service
public class GatewaySync {
    private final JdbcTemplate db;
    private final GatewayClient client;

    record Resource(String type, long id) {}

    record Model(String alias, GatewayClient.ModelState state) {}

    public GatewaySync(JdbcTemplate db, GatewayClient client) {
        this.db = db;
        this.client = client;
    }

    /** Called inside the transaction changing the authoritative resource. */
    public void changed(String type, long id) {
        db.update(
                """
INSERT INTO gateway_sync(resource_type,resource_id) VALUES(?,?) ON CONFLICT(resource_type,resource_id)
DO UPDATE SET version=gateway_sync.version+1,attempts=0,next_attempt_at=now(),last_error=NULL
""",
                type,
                id);
    }

    @Scheduled(fixedDelayString = "${relay.gateway-sync-ms:500}")
    public void retryPending() {
        List<Resource> rows =
                db.query(
                        """
SELECT resource_type,resource_id FROM gateway_sync WHERE synced_version<version AND next_attempt_at<=now()
ORDER BY next_attempt_at,resource_id LIMIT 40
""",
                        (rs, i) -> new Resource(rs.getString(1), rs.getLong(2)));
        rows.forEach(row -> deliver(row.type, row.id));
    }

    public void flushUser(long userId) {
        var ids =
                db.queryForList(
                        """
SELECT k.id FROM api_keys k JOIN gateway_sync s ON s.resource_type='KEY' AND s.resource_id=k.id
WHERE k.user_id=? AND s.synced_version<s.version ORDER BY k.id LIMIT 30
""",
                        Long.class,
                        userId);
        // An unavailable gateway leaves the rest to the durable retry loop.
        for (long id : ids) if (!deliver("KEY", id)) break;
    }

    public boolean deliver(String type, long id) {
        long version;
        Runnable write;
        if (type.equals("KEY")) {
            var rows =
                    db.query(
                            """
SELECT k.id,k.user_id,k.project_id,k.key_hash,(k.enabled AND u.enabled AND k.deleted_at IS NULL),s.version
FROM gateway_sync s JOIN api_keys k ON k.id=s.resource_id JOIN users u ON u.id=k.user_id
WHERE s.resource_type='KEY' AND k.id=? AND s.synced_version<s.version
""",
                            (rs, i) ->
                                    new GatewayClient.KeyState(
                                            rs.getLong(1),
                                            rs.getLong(2),
                                            rs.getString(3),
                                            rs.getString(4),
                                            rs.getBoolean(5),
                                            rs.getLong(6)),
                            id);
            if (rows.isEmpty()) return true;
            var key = rows.getFirst();
            version = key.version();
            write = () -> client.putKey(key);
        } else {
            var rows =
                    db.query(
                            """
SELECT m.alias,m.enabled,s.version FROM gateway_sync s JOIN models m ON m.id=s.resource_id
WHERE s.resource_type='MODEL' AND m.id=? AND s.synced_version<s.version
""",
                            (rs, i) ->
                                    new Model(
                                            rs.getString(1),
                                            new GatewayClient.ModelState(
                                                    rs.getBoolean(2), rs.getLong(3))),
                            id);
            if (rows.isEmpty()) return true;
            var model = rows.getFirst();
            version = model.state.version();
            write = () -> client.putModel(model.alias, model.state);
        }
        try {
            write.run();
        } catch (RestClientException ex) {
            db.update(
                    """
                    UPDATE gateway_sync SET attempts=attempts+1,last_error=?,next_attempt_at=now()+
                    interval '1 second'*least(60,power(2,least(attempts,6)))
                    WHERE resource_type=? AND resource_id=? AND version=? AND synced_version<version
                    """,
                    ex.getClass().getSimpleName(),
                    type,
                    id,
                    version);
            return false;
        }
        int updated =
                db.update(
                        """
                        UPDATE gateway_sync SET synced_version=version,attempts=0,last_error=NULL
                        WHERE resource_type=? AND resource_id=? AND version=?
                        """,
                        type,
                        id,
                        version);
        return updated == 1;
    }
}
