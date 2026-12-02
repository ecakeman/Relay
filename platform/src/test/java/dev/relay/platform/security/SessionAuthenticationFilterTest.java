package dev.relay.platform.security;

import static org.assertj.core.api.Assertions.assertThat;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.when;

import org.junit.jupiter.api.Test;
import org.mockito.ArgumentMatchers;
import org.springframework.dao.DataAccessResourceFailureException;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.jdbc.core.RowMapper;
import org.springframework.mock.web.MockFilterChain;
import org.springframework.mock.web.MockHttpServletRequest;
import org.springframework.mock.web.MockHttpServletResponse;

class SessionAuthenticationFilterTest {
    @Test
    void failedLookupReturns503WithoutContinuingOrDisclosingCredentials() throws Exception {
        var db = mock(JdbcTemplate.class);
        when(db.query(anyString(), ArgumentMatchers.<RowMapper<SessionUser>>any(), anyString()))
                .thenThrow(new DataAccessResourceFailureException("database unavailable"));
        var request = new MockHttpServletRequest("GET", "/api/me");
        request.addHeader("Authorization", "Bearer rs_test_fixture");
        var response = new MockHttpServletResponse();
        var chain = new MockFilterChain();

        new SessionAuthenticationFilter(db).doFilter(request, response, chain);

        assertThat(response.getStatus()).isEqualTo(503);
        assertThat(response.getContentAsString()).isEqualTo("{\"message\":\"Session store unavailable\"}");
        assertThat(chain.getRequest()).isNull();
    }
}
