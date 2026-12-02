package dev.relay.platform.security;

import dev.relay.platform.shared.Secrets;
import jakarta.servlet.FilterChain;
import jakarta.servlet.ServletException;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.dao.DataAccessException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.security.authentication.UsernamePasswordAuthenticationToken;
import org.springframework.security.core.authority.SimpleGrantedAuthority;
import org.springframework.security.core.context.SecurityContextHolder;
import org.springframework.web.filter.OncePerRequestFilter;

import java.io.IOException;
import java.util.List;
import java.util.Optional;

final class SessionAuthenticationFilter extends OncePerRequestFilter {
    private static final Logger log = LoggerFactory.getLogger(SessionAuthenticationFilter.class);
    private final JdbcTemplate db;

    SessionAuthenticationFilter(JdbcTemplate db) {
        this.db = db;
    }

    @Override
    protected void doFilterInternal(HttpServletRequest request, HttpServletResponse response, FilterChain next)
            throws ServletException, IOException {
        String authorization = request.getHeader("Authorization");
        if (authorization != null && authorization.startsWith("Bearer rs_") && authorization.length() < 128) {
            try {
                findSession(Secrets.hash(authorization.substring(7))).ifPresent(this::authenticate);
            } catch (DataAccessException ex) {
                log.warn("Session lookup unavailable ({})", ex.getClass().getSimpleName());
                SecurityConfig.jsonError(response, 503, "Session store unavailable");
                return;
            }
        }
        next.doFilter(request, response);
    }

    private Optional<SessionUser> findSession(String hash) {
        return db.query("""
                SELECT u.id,u.email,u.role FROM auth_sessions s JOIN users u ON u.id=s.user_id
                WHERE s.token_hash=? AND s.expires_at>now() AND u.enabled
                """, (row, n) -> new SessionUser(row.getLong(1), row.getString(2), row.getString(3)), hash)
                .stream().findFirst();
    }

    private void authenticate(SessionUser user) {
        var role = new SimpleGrantedAuthority("ROLE_" + user.role());
        var authentication = UsernamePasswordAuthenticationToken.authenticated(user, null, List.of(role));
        SecurityContextHolder.getContext().setAuthentication(authentication);
    }
}
