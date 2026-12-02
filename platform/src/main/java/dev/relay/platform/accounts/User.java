package dev.relay.platform.accounts;

import com.baomidou.mybatisplus.annotation.IdType;
import com.baomidou.mybatisplus.annotation.TableId;
import com.baomidou.mybatisplus.annotation.TableName;

import java.time.OffsetDateTime;

@TableName("users")
public class User {
    @TableId(type = IdType.AUTO)
    public Long id;

    public String email;
    public String displayName;
    public String passwordHash;
    public String role;
    public Boolean enabled;
    public OffsetDateTime createdAt;
}
