package dev.relay.platform.security;

import dev.relay.platform.shared.Secrets;

import jakarta.servlet.FilterChain;
import jakarta.servlet.ServletException;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;

import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.security.authentication.UsernamePasswordAuthenticationToken;
import org.springframework.security.config.annotation.web.builders.HttpSecurity;
import org.springframework.security.config.http.SessionCreationPolicy;
import org.springframework.security.core.authority.SimpleGrantedAuthority;
import org.springframework.security.core.context.SecurityContextHolder;
import org.springframework.security.crypto.bcrypt.BCryptPasswordEncoder;
import org.springframework.security.crypto.password.PasswordEncoder;
import org.springframework.security.web.SecurityFilterChain;
import org.springframework.security.web.authentication.UsernamePasswordAuthenticationFilter;
import org.springframework.web.filter.OncePerRequestFilter;

import java.io.IOException;
import java.util.List;

@Configuration
public class SecurityConfig {
    @Bean
    PasswordEncoder passwordEncoder() {
        return new BCryptPasswordEncoder(11);
    }

    @Bean
    SecurityFilterChain filterChain(HttpSecurity http, JdbcTemplate db) throws Exception {
        var bearer =
                new OncePerRequestFilter() {
                    @Override
                    protected void doFilterInternal(
                            HttpServletRequest request,
                            HttpServletResponse response,
                            FilterChain next)
                            throws IOException, ServletException {
                        String token = request.getHeader("Authorization");
                        if (token != null
                                && token.startsWith("Bearer rs_")
                                && token.length() < 128) {
                            var user =
                                    db
                                            .query(
                                                    """
SELECT u.id,u.email,u.role FROM auth_sessions s JOIN users u ON u.id=s.user_id
WHERE s.token_hash=? AND s.expires_at>now() AND u.enabled
""",
                                                    (rs, i) ->
                                                            new SessionUser(
                                                                    rs.getLong(1),
                                                                    rs.getString(2),
                                                                    rs.getString(3)),
                                                    Secrets.hash(token.substring(7)))
                                            .stream()
                                            .findFirst();
                            user.ifPresent(
                                    p ->
                                            SecurityContextHolder.getContext()
                                                    .setAuthentication(
                                                            UsernamePasswordAuthenticationToken
                                                                    .authenticated(
                                                                            p,
                                                                            null,
                                                                            List.of(
                                                                                    new SimpleGrantedAuthority(
                                                                                            "ROLE_"
                                                                                                    + p
                                                                                                            .role())))));
                        }
                        next.doFilter(request, response);
                    }
                };
        return http.csrf(c -> c.disable())
                .sessionManagement(s -> s.sessionCreationPolicy(SessionCreationPolicy.STATELESS))
                .authorizeHttpRequests(
                        a ->
                                a.requestMatchers(
                                                "/api/auth/register",
                                                "/api/auth/login",
                                                "/actuator/health",
                                                "/error")
                                        .permitAll()
                                        .requestMatchers("/api/admin/**")
                                        .hasRole("ADMIN")
                                        .anyRequest()
                                        .authenticated())
                .exceptionHandling(
                        e ->
                                e.authenticationEntryPoint(
                                                (r, s, x) ->
                                                        jsonError(
                                                                s, 401, "Authentication required"))
                                        .accessDeniedHandler(
                                                (r, s, x) ->
                                                        jsonError(
                                                                s,
                                                                403,
                                                                "Administrator role required")))
                .addFilterBefore(bearer, UsernamePasswordAuthenticationFilter.class)
                .build();
    }

    private static void jsonError(HttpServletResponse response, int status, String message)
            throws IOException {
        response.setStatus(status);
        response.setContentType("application/json");
        response.getWriter().write("{\"message\":\"" + message + "\"}");
    }
}
