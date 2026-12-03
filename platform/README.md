# Relay 控制面

控制面使用 Java 21、Spring Boot、Spring Kafka、JdbcTemplate 和 Flyway。启动时自动执行 PostgreSQL 迁移。初次启动用 `BOOTSTRAP_EMAIL` 和 `BOOTSTRAP_PASSWORD` 创建管理员，之后重启沿用数据库里的账号。完整管理接口、返回字段和 Kafka 事件见 [共享契约](../contracts/relay.md)。

`/api/health` 在启动事务提交前返回 503，进入可处理管理请求的状态后返回 200。该端点可用于部署等待和首次登录前的就绪检查。

## 配置与事务

管理员登录后向 `POST /api/invitations` 提交 `{}` 创建邀请码。接口返回 201，包含 `id`、`code` 和 `created_at`。邀请码只在创建响应中显示一次，用一次即失效，没有默认有效期。数据库保存码的 SHA-256 摘要、创建人、使用人和时间。

受邀人向 `POST /api/auth/register` 提交 `email`、`password` 和 `invite_code`。邮箱去除首尾空白并转为小写，初始显示名使用完整邮箱。`Identity` 在同一事务中认领邀请码、创建成员、保存配置快照并建立会话。邀请码无效或已用会返回 400，邮箱已注册会返回 409。输入错误、邮箱冲突或配置写入失败时，事务回滚，邀请码仍可使用。

成员注册后即可创建自己的 Relay Key，随后可以选择贡献或撤回上游账号。`Catalog` 处理站点、账号、模型和映射。删除保留原资源 ID 和历史请求关系，路由快照中移除该资源。已有部署由 Flyway V2 增量创建邀请表，原有成员、贡献账号和 Relay Key 继续使用。

所有配置写入先锁定 `config_state` 的单一版本行，再将业务变更和全量快照写入同一事务。`ConfigPublisher` 串行发布待发送版本，收到 Kafka 确认后标记成功。重复发布使用原 `event_id`。组内规模较小时，全量快照免去启动时重建跨资源依赖的额外步骤，其大小随配置资源总数增长。`/api/config/status` 分别返回保存版本、已发布版本和各 Go 实例的 ACK。

完整配置的 UTF-8 JSON 上限为 900 KiB。超过上限的写操作返回 413，在同一事务中撤回业务变更、版本和 Outbox 写入。Pool 下仍有贡献账号时，修改地址需保留协议、主机和有效端口；账号停用后仍受此约束，贡献全部撤回后可迁移到新站点。

上游凭证用 `RELAY_MASTER_KEY` 做 AES-256-GCM 加密。Java 另用域分离的 HMAC-SHA256 密钥对规范化凭证计算指纹，仅用于同 Pool 去重。新增和替换账号凭证均受数据库唯一约束，已撤回凭证可重新贡献。不同凭证如果由同一个上游账号签发，需要贡献者或管理员根据站点规则识别。`base_url` 规范化协议、主机名、默认端口、路径点段和末尾斜杠；未删除 Pool 的规范化地址唯一。`RELAY_MASTER_KEY` 需要在 Java、Go 以及数据库恢复时保持一致。

`EventConsumer` 消费请求、运行采样和 ACK。`EventStore` 同一 PostgreSQL 事务中去重并保存事实，成功后推进 Kafka 位点。数据库临时不可用时按原位点重试，非法消息在数据库留下来源位置，向 `relay.dead-letter` 发送位置及错误分类。`Metering` 将原协议计量归一化，报表从请求事实直接汇总。`resource_health` 保存各实例最近观测，`health_changes` 只保留新状态；全局健康汇总按每项资源最近观测判断，超过五分钟归入 `unknown`。

## 单独验证

在 `platform/` 下运行单元测试需要 Maven 3.9 和 JDK 21。

```sh
mvn test
```

真实组件集成测试需要面向**独立测试库和 Kafka**设置 `DB_URL`（JDBC URL）、`DB_USER`、`DB_PASSWORD`、`KAFKA_BROKERS`、`RELAY_MASTER_KEY`（32 随机字节的 Base64）、`BOOTSTRAP_EMAIL`、`BOOTSTRAP_PASSWORD`。请使用合成凭证。Kafka 业务 topic 见共享契约，`relay.config` 为单分区 compact topic。

```sh
RELAY_PLATFORM_INTEGRATION=1 mvn clean test
docker build -t relay-share-platform:local .
```

未设置测试开关时 Maven 仅运行单元测试。集成测试会创建测试成员、邀请码、站点、模型、Key 和运行事件，验证 V1 升级、邀请码权限和并发兑换、配置并发、Kafka 发布、事件幂等、双实例 ACK 记录、计算口径、死信及状态时效。完整的双 Go 进程验证由仓库的跨服务集成测试执行。
