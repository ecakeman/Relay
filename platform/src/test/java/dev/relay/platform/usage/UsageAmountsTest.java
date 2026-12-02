package dev.relay.platform.usage;

import static org.assertj.core.api.Assertions.assertThat;

import org.junit.jupiter.api.Test;

import java.math.BigDecimal;

class UsageAmountsTest {
    @Test
    void roundsOnlyAfterBothRatesAreApplied() {
        assertThat(UsageBilling.cost(1, 1, new BigDecimal("0.000300"), new BigDecimal("0.000200")))
                .isEqualTo(new BigDecimal("0.000001"));
        assertThat(
                        UsageBilling.cost(
                                1001, 7, new BigDecimal("0.123456"), new BigDecimal("1.234567")))
                .isEqualTo(new BigDecimal("0.132221"));
    }
}
