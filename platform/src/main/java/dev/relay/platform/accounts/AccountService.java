package dev.relay.platform.accounts;

import com.baomidou.mybatisplus.core.conditions.query.QueryWrapper;
import com.baomidou.mybatisplus.core.conditions.update.UpdateWrapper;

import dev.relay.platform.security.SessionUser;
import dev.relay.platform.shared.Page;
import dev.relay.platform.shared.Problem;
import dev.relay.platform.shared.Secrets;
import dev.relay.platform.sync.GatewaySync;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.http.HttpStatus;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.security.crypto.password.PasswordEncoder;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;
import org.springframework.web.server.ResponseStatusException;

import java.math.BigDecimal;
import java.nio.charset.StandardCharsets;
import java.time.OffsetDateTime;
import java.util.Locale;
import java.util.Map;

@Service
public class AccountService {
    public record UserInfo(
            long id,
            String email,
            String displayName,
            String role,
            boolean enabled,
            OffsetDateTime createdAt) {}

    public record LoginResult(String token, UserInfo user) {}

    public record Balance(long userId, BigDecimal balance, String unit) {}

    private final UserMapper users;
    private final AccountMapper accounts;
    private final JdbcTemplate db;
    private final PasswordEncoder passwords;
    private final AuditLog audit;
    private final GatewaySync sync;
    private final BigDecimal initial;
    private final String adminEmail;
    private final String dummyHash;

    public AccountService(
            UserMapper users,
            AccountMapper accounts,
            JdbcTemplate db,
            PasswordEncoder passwords,
            AuditLog audit,
            GatewaySync sync,
            @Value("${relay.initial-credits}") BigDecimal initial,
            @Value("${relay.admin-email:}") String adminEmail) {
        this.users = users;
        this.accounts = accounts;
        this.db = db;
        this.passwords = passwords;
        this.audit = audit;
        this.sync = sync;
        this.initial = Credits.validate(initial);
        this.adminEmail = normalize(adminEmail);
        if (initial.signum() < 0)
            throw new IllegalArgumentException("INITIAL_CREDITS must be non-negative");
        this.dummyHash = passwords.encode(Secrets.issue(""));
    }

    private static String normalize(String email) {
        return email.strip().toLowerCase(Locale.ROOT);
    }

    private User insertUser(String email, String password, String role) {
        if (password.length() < 8 || password.getBytes(StandardCharsets.UTF_8).length > 72) {
            throw Problem.bad(
                    "Password must contain at least 8 characters and at most 72 UTF-8 bytes");
        }
        var user = new User();
        user.email = normalize(email);
        user.displayName = user.email.split("@", 2)[0];
        user.passwordHash = passwords.encode(password);
        if (user.displayName.length() > 100) user.displayName = user.displayName.substring(0, 100);
        user.role = role;
        user.enabled = true;
        user.createdAt = OffsetDateTime.now();
        users.insert(user);
        var account = new Account();
        account.userId = user.id;
        account.balance = initial;
        account.updatedAt = user.createdAt;
        accounts.insert(account);
        db.update(
                "INSERT INTO ledger_entries(user_id,kind,amount,balance_after,reason)"
                        + " VALUES(?,'INITIAL',?,?,?)",
                user.id,
                initial,
                initial,
                "Initial virtual credits");
        return user;
    }

    @Transactional
    public LoginResult register(String email, String password) {
        if (normalize(email).equals(adminEmail))
            throw Problem.conflict("Email is reserved for the bootstrap administrator");
        return session(insertUser(email, password, "USER"));
    }

    @Transactional
    public void bootstrap(String email, String password) {
        if (email.isBlank() && password.isBlank()) return;
        if (email.isBlank() || password.isBlank())
            throw new IllegalStateException("Set both ADMIN_EMAIL and ADMIN_PASSWORD");
        db.execute("SELECT pg_advisory_xact_lock(773244509) ");
        User existing = byEmail(email);
        if (existing == null) insertUser(email, password, "ADMIN");
        else if (!"ADMIN".equals(existing.role))
            throw new IllegalStateException(
                    "Bootstrap email belongs to an existing regular account");
    }

    private User byEmail(String email) {
        return users.selectOne(new QueryWrapper<User>().eq("email", normalize(email)));
    }

    @Transactional
    public LoginResult login(String email, String password) {
        // Disabling an account must invalidate even a login racing that change.
        User user =
                users.selectOne(
                        new QueryWrapper<User>().eq("email", normalize(email)).last("FOR SHARE"));
        boolean matched =
                password.getBytes(StandardCharsets.UTF_8).length <= 72
                        && passwords.matches(
                                password, user == null ? dummyHash : user.passwordHash);
        if (!matched || user == null || !user.enabled)
            throw new ResponseStatusException(HttpStatus.UNAUTHORIZED, "Invalid email or password");
        return session(user);
    }

    private LoginResult session(User user) {
        String plaintext = Secrets.issue("rs_");
        db.update(
                "INSERT INTO auth_sessions(token_hash,user_id,expires_at) VALUES(?,?,now()+interval"
                        + " '12 hours')",
                Secrets.hash(plaintext),
                user.id);
        return new LoginResult(plaintext, info(user));
    }

    @Scheduled(fixedDelayString = "${relay.session-cleanup-ms:3600000}")
    public void expireSessions() {
        db.update("DELETE FROM auth_sessions WHERE expires_at <= now()");
    }

    public void logout(long userId, String token) {
        db.update(
                "DELETE FROM auth_sessions WHERE user_id=? AND token_hash=?",
                userId,
                Secrets.hash(token));
    }

    private static UserInfo info(User user) {
        return new UserInfo(
                user.id, user.email, user.displayName, user.role, user.enabled, user.createdAt);
    }

    public UserInfo user(long id) {
        User user = users.selectById(id);
        if (user == null) throw Problem.missing("User not found");
        return info(user);
    }

    public UserInfo profile(long id, String name) {
        users.update(
                null, new UpdateWrapper<User>().eq("id", id).set("display_name", name.strip()));
        return user(id);
    }

    public Page<Map<String, Object>> users(int page, int size) {
        return Page.query(
                db,
                """
SELECT u.id,u.email,u.display_name AS "displayName",u.role,u.enabled,u.created_at AS "createdAt",a.balance
FROM users u JOIN accounts a ON a.user_id=u.id
""",
                "u.id DESC",
                page,
                size);
    }

    @Transactional
    public UserInfo status(SessionUser admin, long id, boolean enabled) {
        if (admin.id() == id && !enabled)
            throw Problem.conflict("Cannot disable your own administrator account");
        User current = users.selectOne(new QueryWrapper<User>().eq("id", id).last("FOR UPDATE"));
        if (current == null) throw Problem.missing("User not found");
        if (current.enabled == enabled) return info(current);
        users.update(null, new UpdateWrapper<User>().eq("id", id).set("enabled", enabled));
        if (!enabled) db.update("DELETE FROM auth_sessions WHERE user_id=?", id);
        for (Long key :
                db.queryForList(
                        "SELECT id FROM api_keys WHERE user_id=? AND deleted_at IS NULL ORDER BY"
                                + " id",
                        Long.class,
                        id)) {
            sync.changed("KEY", key);
        }
        audit.add(
                admin.id(),
                enabled ? "ENABLE_USER" : "DISABLE_USER",
                "USER",
                id,
                "Account status changed");
        return user(id);
    }

    public Balance balance(long id) {
        Account account = accounts.selectById(id);
        if (account == null) throw Problem.missing("Account not found");
        return new Balance(id, account.balance, "credits");
    }

    @Transactional
    public Balance adjust(SessionUser admin, long id, BigDecimal amount, String reason) {
        amount = Credits.validate(amount);
        if (amount.signum() == 0) throw Problem.bad("Adjustment must be nonzero");
        var account = accounts.lock(id);
        if (account == null) throw Problem.missing("Account not found");
        BigDecimal result = Credits.validate(account.balance.add(amount));
        if (amount.signum() < 0 && result.signum() < 0)
            throw Problem.conflict("Insufficient credits for the adjustment");
        account.balance = result;
        account.updatedAt = OffsetDateTime.now();
        accounts.updateById(account);
        db.update(
                "INSERT INTO ledger_entries(user_id,kind,amount,balance_after,actor_id,reason)"
                        + " VALUES(?,'ADJUSTMENT',?,?,?,?)",
                id,
                amount,
                result,
                admin.id(),
                reason);
        audit.add(
                admin.id(),
                "ADJUST_CREDITS",
                "USER",
                id,
                amount.toPlainString() + " credits: " + reason);
        return new Balance(id, result, "credits");
    }

    public Page<Map<String, Object>> ledger(Long owner, int page, int size) {
        String query =
                """
SELECT id,user_id AS "userId",kind,amount,balance_after AS "balanceAfter",request_id AS "requestId",
       actor_id AS "actorId",reason,created_at AS "createdAt" FROM ledger_entries
""";
        return owner == null
                ? Page.query(db, query, "id DESC", page, size)
                : Page.query(db, query + " WHERE user_id=?", "id DESC", page, size, owner);
    }
}
