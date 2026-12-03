package dev.relay.platform;

import static org.assertj.core.api.Assertions.assertThat;

import org.flywaydb.core.Flyway;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

import java.sql.DriverManager;
import java.util.UUID;

@EnabledIfEnvironmentVariable(named = "RELAY_PLATFORM_INTEGRATION", matches = "1")
class InvitationMigrationTest {
    @Test
    void upgradesExistingMembersContributionsAndKeysInPlace() throws Exception {
        String schema = "inviteupgrade_" + UUID.randomUUID().toString().replace("-", "");
        String url = System.getenv("DB_URL"),
                user = System.getenv("DB_USER"),
                password = System.getenv("DB_PASSWORD");
        try (var conn = DriverManager.getConnection(url, user, password);
                var sql = conn.createStatement()) {
            sql.execute("CREATE SCHEMA " + schema);
            try {
                var ds =
                        new DriverManagerDataSource(
                                url + (url.contains("?") ? "&" : "?") + "currentSchema=" + schema,
                                user,
                                password);
                Flyway.configure().dataSource(ds).schemas(schema).target("1").load().migrate();
                var db = new JdbcTemplate(ds);
                UUID member = UUID.randomUUID(),
                        account = UUID.randomUUID(),
                        pool = UUID.randomUUID(),
                        key = UUID.randomUUID();
                db.update(
                        """
                        INSERT INTO members(id,email,name,password_hash,role)
                        VALUES(?,'legacy@test.invalid','Legacy name','old-hash','member')
                        """,
                        member);
                db.update(
                        """
                        INSERT INTO pools(id,name,base_url,config_version)
                        VALUES(?,'old pool','https://old.invalid',1)
                        """,
                        pool);
                db.update(
                        """
                        INSERT INTO accounts(id,pool_id,owner_id,name,secret_enc,credential_fingerprint,
                                             max_concurrency,config_version)
                        VALUES(?,?,?,'prior contribution','old ciphertext','old fingerprint',3,1)
                        """,
                        account,
                        pool,
                        member);
                db.update(
                        """
                        INSERT INTO relay_keys(id,member_id,name,key_hash,prefix)
                        VALUES(?,?,'old key','old digest','old prefix')
                        """,
                        key,
                        member);

                var result = Flyway.configure().dataSource(ds).schemas(schema).target("2").load().migrate();
                assertThat(result.migrationsExecuted).isOne();
                assertThat(db.queryForObject("SELECT count(*) FROM invitations", Integer.class))
                        .isZero();
                assertThat(
                                db.queryForObject(
                                        """
                                        SELECT count(*)
                                        FROM members m
                                        JOIN accounts a ON a.owner_id=m.id
                                        JOIN relay_keys k ON k.member_id=m.id
                                        WHERE m.id=? AND m.name='Legacy name' AND m.password_hash='old-hash'
                                          AND a.id=? AND a.secret_enc='old ciphertext'
                                          AND k.id=? AND k.key_hash='old digest'
                                        """,
                                        Integer.class,
                                        member,
                                        account,
                                        key))
                        .isOne();
            } finally {
                sql.execute("DROP SCHEMA " + schema + " CASCADE");
            }
        }
    }
}
