package dev.relay.platform;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ObjectNode;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.ApplicationArguments;
import org.springframework.boot.ApplicationRunner;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;

import java.util.List;
import java.util.Map;
import java.util.UUID;

@Service
class Identity implements ApplicationRunner {
    record Actor(UUID id, String role) {
        void admin() {
            if (!"admin".equals(role)) throw ApiFault.forbidden();
        }

        void owner(UUID owner) {
            if (!id.equals(owner)) admin();
        }
    }

    record Login(ObjectNode member, String token) {}

    private static final String MEMBER = "id,name,role,enabled,created_at";
    private static final String KEY = "id,name,prefix,enabled,created_at";
    private final Rows rows;
    private final Credentials credentials;
    private final ConfigStore config;
    private final String bootstrapEmail;
    private final String bootstrapPassword;

    Identity(
            Rows rows,
            Credentials credentials,
            ConfigStore config,
            @Value("${relay.bootstrap-email}") String bootstrapEmail,
            @Value("${relay.bootstrap-password}") String bootstrapPassword) {
        this.rows = rows;
        this.credentials = credentials;
        this.config = config;
        this.bootstrapEmail = bootstrapEmail;
        this.bootstrapPassword = bootstrapPassword;
    }

    @Override
    @Transactional
    public void run(ApplicationArguments args) {
        rows.db.queryForObject("SELECT version FROM config_state FOR UPDATE", Long.class);
        if (Boolean.TRUE.equals(
                rows.db.queryForObject("SELECT EXISTS(SELECT 1 FROM members)", Boolean.class)))
            return;
        UUID id = UUID.randomUUID();
        var email = Fields.email(rows.json.createObjectNode().put("email", bootstrapEmail));
        rows.db.update(
                "INSERT INTO members(id,name,email,password_hash,role) VALUES(?,?,?,?, 'admin')",
                id,
                "Administrator",
                email,
                credentials.password(bootstrapPassword));
        config.snapshot(config.nextVersion(), "member", id, "bootstrap");
    }

    Actor authenticate(String session) {
        if (session == null || session.length() > 160) throw ApiFault.login();
        var found =
                rows.db.query(
                        "SELECT m.id,m.role FROM web_sessions s JOIN members m ON m.id=s.member_id"
                                + " WHERE s.token_hash=? AND s.expires_at>now() AND m.enabled",
                        (rs, i) -> new Actor(rs.getObject(1, UUID.class), rs.getString(2)),
                        Credentials.hash(session));
        if (found.isEmpty()) throw ApiFault.login();
        return found.getFirst();
    }

    @Transactional
    public Login login(JsonNode body) {
        String email = Fields.email(body), password = Fields.text(body, "password", 256);
        var found =
                rows.list("SELECT id,password_hash FROM members WHERE email=? AND enabled", email);
        if (found.isEmpty()
                || !credentials.matches(
                        password, found.getFirst().get("password_hash").textValue()))
            throw ApiFault.login();
        return session(Fields.id(found.getFirst(), "id"));
    }

    @Transactional
    public Login register(JsonNode body) {
        String email = Fields.email(body);
        String name = email.substring(0, email.indexOf('@'));
        if (name.codePointCount(0, name.length()) > 120) name = name.substring(0, name.offsetByCodePoints(0, 120));
        if (body.hasNonNull("name")) {
            JsonNode provided = body.get("name");
            if (!provided.isTextual()) throw ApiFault.invalid("name must be text");
            if (!provided.textValue().isBlank()) name = Fields.name(body);
        }
        String password = Fields.text(body, "password", 256);
        String code = Fields.text(body, "invite_code", 128).strip();
        var invitations = rows.db.query(
                "SELECT id FROM invitations WHERE code_hash=? AND used_by IS NULL FOR UPDATE",
                (rs, n) -> rs.getObject(1, UUID.class), Credentials.hash(code));
        if (invitations.isEmpty()) throw new ApiFault(
                org.springframework.http.HttpStatus.BAD_REQUEST, "invalid_invite", "Invitation code is invalid or already used");

        String hash = credentials.password(password);
        UUID member = UUID.randomUUID();
        long version = config.nextVersion();
        rows.db.update(
                "INSERT INTO members(id,name,email,password_hash,role) VALUES(?,?,?,?, 'member')",
                member,
                name,
                email,
                hash);
        rows.db.update(
                "UPDATE invitations SET used_by=?,used_at=clock_timestamp() WHERE id=?",
                member, invitations.getFirst());
        config.snapshot(version, "member", member, "create");
        return session(member);
    }

    @Transactional
    public ObjectNode invite(Actor actor) {
        actor.admin();
        UUID id = UUID.randomUUID();
        String code = credentials.token("inv_");
        rows.db.update("INSERT INTO invitations(id,code_hash,created_by) VALUES(?,?,?)",
                id, Credentials.hash(code), actor.id());
        return rows.one("SELECT id,created_at FROM invitations WHERE id=?", id).put("code", code);
    }

    private Login session(UUID member) {
        String token = credentials.token("s_");
        rows.db.update(
                "INSERT INTO web_sessions(token_hash,member_id,expires_at)"
                        + " VALUES(?,?,now()+interval '7 days')",
                Credentials.hash(token),
                member);
        return new Login(member(member), token);
    }

    void logout(String token) {
        if (token != null)
            rows.db.update("DELETE FROM web_sessions WHERE token_hash=?", Credentials.hash(token));
    }

    @Scheduled(fixedDelay = 3600000)
    void expire() {
        rows.db.update("DELETE FROM web_sessions WHERE expires_at<=now()");
    }

    ObjectNode member(UUID id) {
        return rows.one("SELECT " + MEMBER + ",email FROM members WHERE id=?", id);
    }

    @Transactional
    public ObjectNode rename(Actor actor, JsonNode body) {
        String name = Fields.name(body);
        rows.db.update("UPDATE members SET name=? WHERE id=?", name, actor.id());
        return member(actor.id());
    }

    Rows.Page members(Map<String, String> query) {
        return rows.page(MEMBER, "FROM members", "created_at DESC,id", query, List.of());
    }

    @Transactional
    public ObjectNode changeMember(Actor actor, UUID id, JsonNode body) {
        actor.admin();
        if (!body.has("enabled")) throw ApiFault.invalid("enabled is required");
        boolean enabled = Fields.enabled(body, true);
        if (!enabled && actor.id.equals(id))
            throw ApiFault.conflict("Administrator cannot disable their current session owner");
        long version = config.nextVersion();
        if (rows.db.update("UPDATE members SET enabled=? WHERE id=?", enabled, id) == 0)
            throw ApiFault.missing();
        if (!enabled) rows.db.update("DELETE FROM web_sessions WHERE member_id=?", id);
        config.snapshot(version, "member", id, "update");
        return rows.one("SELECT " + MEMBER + " FROM members WHERE id=?", id);
    }

    Rows.Page keys(Actor actor, Map<String, String> query) {
        return rows.page(
                KEY,
                "FROM relay_keys WHERE member_id=?",
                "created_at DESC,id",
                query,
                List.of(actor.id));
    }

    @Transactional
    public ObjectNode key(Actor actor, JsonNode body) {
        long version = config.nextVersion();
        UUID id = UUID.randomUUID();
        String token = credentials.token("rk_"), prefix = token.substring(0, 11);
        rows.db.update(
                "INSERT INTO relay_keys(id,member_id,name,key_hash,prefix) VALUES(?,?,?,?,?)",
                id,
                actor.id,
                Fields.name(body),
                Credentials.hash(token),
                prefix);
        config.snapshot(version, "key", id, "create");
        return rows.one("SELECT " + KEY + " FROM relay_keys WHERE id=?", id).put("token", token);
    }

    @Transactional
    public void revoke(Actor actor, UUID id) {
        long version = config.nextVersion();
        if (rows.db.update(
                        "UPDATE relay_keys SET enabled=false WHERE id=? AND member_id=?",
                        id,
                        actor.id)
                == 0) throw ApiFault.missing();
        config.snapshot(version, "key", id, "delete");
    }
}
