package dev.relay.platform;

import jakarta.servlet.http.Cookie;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;

import org.springframework.stereotype.Component;
import org.springframework.web.servlet.HandlerInterceptor;
import org.springframework.web.servlet.config.annotation.InterceptorRegistry;
import org.springframework.web.servlet.config.annotation.WebMvcConfigurer;

import java.net.URI;
import java.util.Set;

@Component
class WebAccess implements HandlerInterceptor, WebMvcConfigurer {
    static final String COOKIE = "relay_session";
    private static final Set<String> PUBLIC =
            Set.of(
                    "GET /api/health",
                    "GET /api/public/pools",
                    "POST /api/auth/login",
                    "POST /api/auth/register");
    private final Identity identity;

    WebAccess(Identity identity) {
        this.identity = identity;
    }

    public void addInterceptors(InterceptorRegistry registry) {
        registry.addInterceptor(this).addPathPatterns("/api/**");
    }

    public boolean preHandle(HttpServletRequest req, HttpServletResponse res, Object handler) {
        String method = req.getMethod();
        if (!method.equals("GET") && !method.equals("HEAD")) {
            if ("cross-site".equals(req.getHeader("Sec-Fetch-Site"))) throw ApiFault.forbidden();
            String origin = req.getHeader("Origin");
            if (origin != null) {
                try {
                    if (!URI.create(origin)
                            .getRawAuthority()
                            .equalsIgnoreCase(req.getHeader("Host"))) throw ApiFault.forbidden();
                } catch (NullPointerException | IllegalArgumentException ex) {
                    throw ApiFault.forbidden();
                }
            }
        }
        res.setHeader("Cache-Control", "no-store");
        if (!PUBLIC.contains(method + " " + req.getRequestURI()))
            req.setAttribute("actor", identity.authenticate(token(req)));
        return true;
    }

    static String token(HttpServletRequest req) {
        if (req.getCookies() != null)
            for (Cookie cookie : req.getCookies())
                if (COOKIE.equals(cookie.getName())) return cookie.getValue();
        return null;
    }
}
