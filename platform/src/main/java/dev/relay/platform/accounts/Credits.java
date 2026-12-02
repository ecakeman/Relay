package dev.relay.platform.accounts;

import dev.relay.platform.shared.Problem;

import java.math.BigDecimal;
import java.math.RoundingMode;

public final class Credits {
    private Credits() {}

    public static BigDecimal validate(BigDecimal value) {
        if (value == null || value.scale() > 6 || value.precision() - value.scale() > 18) {
            throw Problem.bad("Credits require up to 18 integer and 6 fractional digits");
        }
        return value.setScale(6, RoundingMode.UNNECESSARY);
    }
}
