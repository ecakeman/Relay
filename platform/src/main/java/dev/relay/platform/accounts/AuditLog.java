package dev.relay.platform.accounts;

import dev.relay.platform.shared.Page;

import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Service;

import java.util.Map;

@Service
public class AuditLog {
    private final JdbcTemplate db;

    public AuditLog(JdbcTemplate db) {
        this.db = db;
    }

    public void add(long admin, String action, String type, long id, String detail) {
        db.update(
                "INSERT INTO admin_audit_logs(admin_id,action,target_type,target_id,detail)"
                    + " VALUES(?,?,?,?,?)",
                admin,
                action,
                type,
                id,
                detail);
    }

    public Page<Map<String, Object>> list(int page, int size) {
        return Page.query(
                db,
                """
SELECT a.id,a.admin_id AS "adminId", u.email AS "adminEmail", a.action,
a.target_type AS "targetType",a.target_id AS "targetId",a.detail,a.created_at AS "createdAt"
FROM admin_audit_logs a JOIN users u ON u.id=a.admin_id
""",
                "a.id DESC",
                page,
                size);
    }
}
