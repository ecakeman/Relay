package dev.relay.platform.accounts;

import com.baomidou.mybatisplus.annotation.IdType;
import com.baomidou.mybatisplus.annotation.TableId;
import com.baomidou.mybatisplus.annotation.TableName;

import java.math.BigDecimal;
import java.time.OffsetDateTime;

@TableName("accounts")
public class Account {
    @TableId(type = IdType.INPUT)
    public Long userId;

    public BigDecimal balance;
    public OffsetDateTime updatedAt;
}
