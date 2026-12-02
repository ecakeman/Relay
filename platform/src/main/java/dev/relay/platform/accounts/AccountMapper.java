package dev.relay.platform.accounts;

import com.baomidou.mybatisplus.core.mapper.BaseMapper;

import org.apache.ibatis.annotations.Mapper;
import org.apache.ibatis.annotations.Select;

@Mapper
public interface AccountMapper extends BaseMapper<Account> {
    @Select("SELECT user_id,balance,updated_at FROM accounts WHERE user_id=#{id} FOR UPDATE")
    Account lock(long id);
}
