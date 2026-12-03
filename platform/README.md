# Relay 控制面

控制面使用 Java 21、Spring Boot、Spring Kafka、JdbcTemplate 和 Flyway。启动时自动执行 PostgreSQL 迁移。初次启动用 `BOOTSTRAP_EMAIL` 和 `BOOTSTRAP_PASSWORD` 创建管理员，之后重启沿用数据库里的账号。完整管理接口、返回字段和 Kafka 事件见 [共享契约](../contracts/relay.md)。

`/api/health` 在启动事务提交前返回 503，进入可处理管理请求的状态后返回 200。该端点可用于部署等待和首次登录前的就绪检查。

## 配置与事务

管理员登录后向 `POST /api/invitations` 提交 `{}` 创建邀请码。接口返回 201，包含 `id`、`code` 和 `created_at`。邀请码只在创建响应中显示一次，用一次即失效，没有默认有效期。数据库保存码的 SHA-256 摘要、创建人、使用人和时间。

受邀人向 `POST /api/auth/register` 提交 `email`、`password`、`invite_code`，也可以提交显示名 `name`。邮箱去除首尾空白并转为小写。省略显示名或留空时使用邮箱 `@` 之前的部分。`Identity` 在同一事务中认领邀请码、创建成员、保存配置快照并建立会话。邀请码无效或已用会返回 400，邮箱已注册会返回 409。输入错误、邮箱冲突或配置写入失败时，事务回滚，邀请码仍可使用。

`GET /api/members` 只展示成员 ID、显示名、角色、启停状态和创建时间。`GET /api/auth/me` 可查看自己的登录邮箱，`PATCH /api/auth/me` 接受 `{"name":"显示名"}`。历史请求和用量按成员 ID 归属，展示当前显示名。V5 将已有成员原先直接使用邮箱的默认名称更新为邮箱本地部分，并保留初始化管理员名称 `Administrator`。

成员注册后即可创建自己的 Relay Key，随后可以选择贡献或撤回上游账号。`Catalog` 处理站点、账号、模型和映射。删除保留原资源 ID 和历史请求关系，路由快照中移除该资源。已有部署由 Flyway V2 增量创建邀请表，原有成员、贡献账号和 Relay Key 继续使用。

所有配置写入先锁定 `config_state` 的单一版本行，再将业务变更和全量快照写入同一事务。`ConfigPublisher` 串行发布待发送版本，收到 Kafka 确认后标记成功。重复发布使用原 `event_id`。组内规模较小时，全量快照免去启动时重建跨资源依赖的额外步骤，其大小随配置资源总数增长。

完整配置的 UTF-8 JSON 上限为 900 KiB。超过上限的写操作返回 413，在同一事务中撤回业务变更、版本和 Outbox 写入。Pool 下仍有贡献账号时，修改地址需保留协议、主机和有效端口；账号停用后仍受此约束，贡献全部撤回后可迁移到新站点。

上游凭证用 `RELAY_MASTER_KEY` 做 AES-256-GCM 加密。Java 另用域分离的 HMAC-SHA256 密钥对规范化凭证计算指纹，仅用于同 Pool 去重。新增和替换账号凭证均受数据库唯一约束，已撤回凭证可重新贡献。不同凭证如果由同一个上游账号签发，需要贡献者或管理员根据站点规则识别。`base_url` 规范化协议、主机名、默认端口、路径点段和末尾斜杠；未删除 Pool 的规范化地址唯一。`RELAY_MASTER_KEY` 需要在 Java、Go 以及数据库恢复时保持一致。

`EventConsumer` 消费请求、运行采样和 ACK。`EventStore` 同一 PostgreSQL 事务中去重并保存事实，成功后推进 Kafka 位点。数据库临时不可用时按原位点重试，非法消息在数据库留下来源位置，向 `relay.dead-letter` 发送位置及错误分类。`Metering` 将原协议计量归一化，报表从请求事实直接汇总。`resource_health` 保存各实例最近观测，`health_changes` 只保留新状态；全局健康汇总按每项资源最近观测判断，超过五分钟归入 `unknown`。

## Pool 请求头

`POST /api/pools` 和 `PATCH /api/pools/{id}` 接受 `headers`、`secret_headers` 和 `remove_secret_headers`。`headers` 替换整组普通 Header。`secret_headers` 按名称合并，新名称需提供值，已有名称提交空白时保留旧值。`remove_secret_headers` 中的名称会被移除。普通 Header 与剩余敏感 Header 的名称按大小写不敏感匹配，两类合计最多 32 项。`Authorization`、`X-API-Key`、`Cookie`、`User-Agent`、幂等键和受保护的传输头均不可自定义。带 `token`、`secret`、`auth` 等凭证含义的名称需走敏感输入。

Pool 的查询和写入响应含普通 `headers` 和已配置敏感名称数组 `secret_header_names`。数据库单独保存 `secret_headers_enc`。配置快照发送普通 Header 和该密文字段，无敏感 Header 时显式发送 `null`。密文采用标准 Base64 编码，内容依次为 12 字节随机 nonce 和 AES-256-GCM 密文（含 16 字节认证标签）。加密明文是 UTF-8 JSON 对象，AAD 为 `relay/pool-headers/v1:` 加小写规范 Pool UUID。Java 和 Go 使用同一个 32 字节主密钥。

升级旧部署时先停止旧版写入进程。Flyway V3 在应用启动时使用已配置的主密钥，将原有自定义 Header 全部转入敏感字段，覆盖已撤回 Pool 和 PostgreSQL 中每个历史快照各自保存的值。有旧配置时会在同一事务中追加一份新的完整配置。若历史待发快照加密后超过 900 KiB，V3 保留加密后的历史行并用 `superseded_at` 标记，新完整快照接替发布。若当前实际配置加密后超过 900 KiB，V3 会回滚，需缩减有效配置后再升级。已确认可公开的旧字段，可通过同一次 PATCH 显式移除敏感名称并设置普通 Header 值。

V7 记录需要清理的 Kafka 旧前缀。确认新版完整快照已发布后，控制面重新发布一份可用快照，按其确切 offset 截断 `relay.config` 的旧记录。清理依赖该 topic 的修改配置及 `DeleteRecords` 权限，失败会重试。升级前导出的备份、归档和已复制的消息仍应按原有敏感数据处理，已经泄露的上游秘密应由持有者轮换。

## Gateway 在线状态

Go 默认每 15 秒在 `relay.runtime-events` 发送 `gateway_heartbeat`。V4 增加 `gateway_instances` 并按启动周期记录 ACK。`GET /api/config/status` 给出保存版本 `version`、已发布版本 `published_version` 和实例列表。每个实例包含 `instance_id`、`boot_id`、`boot_started_at`、`last_seen_at`、`online`、心跳报告的 `config_version`，以及当前启动周期的 ACK 字段 `version`、`status`、`observed_at` 和 `error`。

在线时限由 `RELAY_GATEWAY_OFFLINE_AFTER_SECONDS` 设置，默认 60 秒。Java 采用 `observed_at` 更新最近观测时间，忽略未来心跳和同一启动周期内更早的观测。离线记录保留在列表中。只有当前 boot 的 ACK 对外可见，首次匹配心跳前到达的 ACK 会暂存；后续仅接受较高版本或同版本较新的观测。新 boot 的首个心跳可以先报告实际已加载版本，此时 ACK 字段为空。旧版缺少 boot 标识的实例最初显示为离线。

## 单独验证

在 `platform/` 下运行单元测试需要 Maven 3.9 和 JDK 21。

```sh
mvn test
```

在仓库根目录运行以下命令，会为整套 Java 测试启动独立的 PostgreSQL、Kafka 和 Maven 容器。运行器生成合成凭证，并在结束后清理临时容器、网络和数据卷。`RELAY_TEST_M2` 可指定 Maven 依赖缓存。

```sh
python3 testing/platform_tests.py
```

手动运行时需为独立测试环境设置 `RELAY_PLATFORM_INTEGRATION=1`、`DB_URL`、`DB_USER`、`DB_PASSWORD`、`KAFKA_BROKERS`、`RELAY_MASTER_KEY`、`BOOTSTRAP_EMAIL` 和 `BOOTSTRAP_PASSWORD`。未设置测试开关时 Maven 仅运行单元测试。真实组件测试覆盖数据升级、邀请码并发兑换、配置发布、Kafka 消息中 Header 脱敏、成员隐私、用量幂等和跨启动周期的心跳及 ACK。双 Gateway 进程的故障恢复由仓库的跨服务测试执行。
