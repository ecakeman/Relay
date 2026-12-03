# Relay 验收报告

整栈测试使用两个独立网关、PostgreSQL 16、Kafka 3.9.1、Redis 7.4.2、Nginx 和可控上游。管理员、邀请码、Relay Key、Pool Header 和上游凭证均为测试数据。

## 代码质量改进

本轮从 `165f5b997014ee12ef8fbf72ab5f28ac32a10fcb` 开始。基线网关仅在 Pool 配置了自定义敏感 Header 时清洗响应。测试通过真实 Gateway handler 复现了无此配置的 HTTP 400、401、500 及 SSE 错误回显。

| 涉及文件 | 本轮改动与审查要点 |
| --- | --- |
| `gateway/server.go`、`gateway/native.go` | `forward` 负责单次派发，把构造上游请求、转发响应和记录终态交给 `buildUpstreamRequest`、`writeUpstreamResponse`、`finishUpstreamResponse`。成功的非流式正文保留原始字节。 |
| `gateway/response_privacy.go`、`gateway/response_match.go`、`gateway/response_stream.go`，以及同目录的 `response_privacy_test.go`、`response_metadata_test.go` | 原单文件按 HTTP 错误正文与结构化清洗、跨读取分片的凭证匹配、SSE 帧转发拆分。回归用例检查客户端正文和事件元数据、上游状态、单次派发和请求记录。 |
| `gateway/journal.go`、`journal_events.go`、`journal_requests.go`、`journal_outbox.go`、`journal_status.go`（均在 `gateway/` 下） | 原文件负责整个 Journal。现在入口负责打开 bbolt、恢复和配置持久化，其余四个文件分别管理事件结构、容量与终态事务、投递与确认、运行指标。对照基线，48 个非导入声明及函数体逐字相同。 |
| `frontend/src/components/ResourceState.vue`、`frontend/src/data.ts`、`frontend/tests/console.spec.ts` | 原页面直接显示样本的 `status`。现在冷却到期后显示“冷却已结束，等待重新确认”，收到新健康样本后才显示“健康”。浏览器测试从截止前 1 毫秒推进到截止时刻和采样过期时刻，验证期间只请求一次列表。 |
| `contracts/relay.md`、`docs/architecture.md`、`docs/verification.md` | 同步凭证保护范围，记录基线和本轮验收依据。 |

修改前的条件是 `protected && stream`、`protected && httpFailure`，其中 `protected` 等于 `len(selected.pool.secretHeaders) != 0`。现在按响应自身的状态和类型选择转发路径。

```go
if stream {
    _ = http.NewResponseController(w).Flush()
    return copyProtectedStream(w, resp.Body, o, httpFailure)
}
if httpFailure {
    return copyProtectedHTTPError(w, resp.Body, o)
}
return copySuccessfulBody(w, resp.Body, o)
```

对成功数据和错误数据使用相同的合成凭证，分别验证正常输出逐字节一致和错误中的凭证不可见。普通 SSE 帧里的文本可能恰好等于凭证，错误标记也可能出现在帧尾。网关沿用 16 MiB 观测窗口，超出窗口仍无法判定的帧会遮盖命中值。这种情况下，超大成功帧中恰与凭证相同的内容也可能被遮盖。

### 本轮本地验收

| 范围 | 实际结果 |
| --- | --- |
| Go | Go 1.25.0，`go test -race -count=1 -v ./...` 通过 32 个顶层用例和 35 个子用例，耗时 34.934 秒。`go vet ./...` 零诊断。新增回归覆盖无自定义头、UTF-8 和 JSON 转义逐字节输入、前置 SSE 元数据、晚到错误缺最后空行，以及超过 16 MiB 后才声明错误。 |
| Java | `mvn test` 通过 8 项单元测试。`python3 -u testing/platform_tests.py` 启动独立 PostgreSQL 和 Kafka 后运行全部 32 项，零失败、零跳过。 |
| 前端 | `npm ci`、`npm run build` 和 `npm test` 成功。13 项 Playwright 用例全部通过。Vite 仍提示 `Dashboard` 构建产物超过默认 500 kB 提示线。 |
| 双网关整栈 | `python3 -u testing/e2e.py --browser` 从本轮源码构建，9 组场景全部通过，覆盖 SSE 租约、错误分类、Kafka 中断与恢复。Chromium 通过真实管理端验证了邀请注册、敏感头更新、六个页面及移动布局。 |

## 基线本地验收 `165f5b9`

| 范围 | 执行及观测 |
| --- | --- |
| Go | 使用 `go.mod` 指定的 Go 1.25.0 执行 `go test -race -count=1 ./...`，28 个顶层用例、12 个子用例全部通过，耗时 23.113 秒。`go vet ./...` 通过，零诊断。独立 Redis 参与租约、权重、会话绑定和并发测试。HTTP 测试覆盖 User-Agent、受保护头、缓存升级和模型目录。SSE 测试逐字节分片，覆盖纯文本、JSON 数值、多行 `data`、`event` 晚于 `data` 的错误回显，以及超过 16 MiB 的正常工具帧逐字节透传。bbolt 测试覆盖磁盘底线、事务回滚、旧队列顺序和 ACK 发送。默认容量下，513 个同时在途的请求全部获得预留并写入终态，结束后在途数和预留字节均归零。 |
| Java | 32 项通过，零失败、零跳过。其中 8 项为单元测试，24 项使用独立 PostgreSQL 或 Kafka。覆盖 V1/V2 升级、超限回滚与重试、真实 Kafka 消息、配置版本并发、两层幂等、心跳跨周期及乱序、成员目录白名单和模型可用性五种状态。 |
| 前端 | `npm ci`、`vue-tsc --noEmit` 和 Vite 生产构建通过。12 项 Playwright 用例全部通过，覆盖邀请注册、可选名称、本人资料、接口错误、敏感头编辑、网关四种状态和目录资源状态。 |
| 整栈 | 9 组业务与故障场景通过，随后 Chromium 通过真实管理 API 完成登录、发码、具名注册、修改本人资料、敏感头新增/留空/替换/删除、模型增改删及六页导航。390px 宽度下检查移动页面溢出，用请求 ID 从页面查到真实调用及上游 ID `up-test`。 |

### 双网关与故障场景

1. 两个访客同时兑换同一码，只有一人成功。缺码、无效码和已消费的码均被拒绝。重复邮箱回滚后邀请码仍可使用。成员可用原邮箱再次登录，只能在本人资料读到登录邮箱。
2. 新成员贡献账号，重复凭证被拒。管理员发布模型的三种协议映射，两个 Gateway 都有心跳并确认同一版本。普通成员可以查看资源和用量，只有管理员可以改团队模型或发邀请码。
3. 在 Chat、Responses、Messages、Token Count 和目录走真实 HTTP。分片的工具参数可重新拼成 JSON，跨网关续调成功，跨成员续调在派发前拒绝。控制面记录了 4 次调用、32,780 个生成输入 Token 和 16,384 个缓存读取 Token，Token Count 的估算单列。
4. Mock Upstream 收到的敏感 Header 摘要和客户端 User-Agent 与输入匹配。两个网关应用替换和删除版本。上游在 HTTP 400 JSON 和 HTTP 200 的 SSE `error` 终态中回显合成凭证，分别按请求 ID 检查客户端响应、Kafka 事件与 Java 详情。三处均无标记且保留错误分类。Pool 查询和写响应、PostgreSQL 的 Pool/Outbox 及 Kafka 配置快照也通过明文检查。成员改名后，原请求的调用者和贡献者均显示新名，原 Relay Key 继续有效。
5. 持有 SSE 并静默超过测试租约 TTL，第二个网关无法超额派发。动态扩容、收缩、取消和轮换凭证依次生效。账号满载时后台显示 `at_capacity`，所有账号停用时为 `no_accounts`，在两种状态下 `/v1/models` 都仍列出模型，实际无容量请求返回 503。
6. 暂停 Kafka 后，对持有 SSE 的网关发送 `SIGKILL`。另一个网关在 Redis 租约到期后取得名额，控制面按最后心跳判离线。恢复 Kafka，先重放过期心跳，再重放时间更早的心跳，等候同分区后续事件入库，确认实例仍离线、实际版本没有倒退。重启产生不同 `boot_id`；旧周期的高版本失败 ACK 和当前周期的低版本失败 ACK 均经过 Java 消费，当前 ACK 保持正常。原请求以 `interrupted/gateway_restarted` 恢复。
7. 原生 HTTP 400 只派发一次，HTTP 200 中的 SSE 错误计为 `upstream_error`，没有终止标记的断流计为 `interrupted`。请求记录能查到上游状态和分类，资源历史保留状态变化。
8. 同一 `event_id` 重放，以及换事件 ID 重放同一 `request_id`，均不增加请求总数。停 Kafka 后平台仍可保存配置，Go 重启能恢复缓存。另一个网关保留在途 SSE，持续接入调用直至首次 `503 journal_full`；该尝试未增加上游调用计数。此时 `/readyz` 报 `throttled` 并显示在途预留和最早待发时间。释放 SSE 后得到 `[DONE]`，恢复 Kafka 后逐笔查到已接收请求，两个网关追上新版本且重新就绪。
9. 成员撤回最后一个贡献后仍能用另一成员的账号，旧请求归属仍可追溯。撤销 Relay Key 并等待两个实例确认后，以该 Key 调另一个网关得到 401。

### 旧数据升级

| Flyway 版本 | 迁移内容与验证 |
| --- | --- |
| V3 | 使用现有主密钥和 Pool 专属 AAD 加密旧 Pool 全部自定义头，包含删除的站点、没有认证字样的名称、已发布和待发布的历史快照。升级给活动配置增加一个完整版本。旧待发快照因密文膨胀超过 900 KiB 时记为 `superseded_at`，保留加密历史；发布器跳过它。若当前完整配置也超限，整次 V3 包括 DDL 和版本回滚。用同一数据库缩减活动配置后复跑成功。 |
| V4 | 新建 `gateway_instances`，按实例和启动周期保存 ACK。旧 ACK 缺少启动标识，保留实例名单并显示离线，直到收到新心跳。测试覆盖先 ACK 后心跳、倒序心跳和同周期版本回退。 |
| V5 | 将旧邮箱派生名及空名改成邮箱本地部分，保留现有自定义名称、成员 ID、邮箱、密码摘要及历史外键。初始管理员保持 `Administrator`。 |
| V6 | 创建 `model_catalog` 视图。一个 Pool 同时映射三个协议仍只计一次账号。真实 API 验证了无账号、可用、满载、异常，以及因缺少或过期样本而未知。 |
| V7 | 为 V3 的升级版本建立 Kafka 清理标记。真实 broker 上验证发布确认前不裁剪，确认后推进可读起点，保留可读取的最新安全快照，成功后清标记。再次执行不会再追加或裁剪消息。 |

Go 启动时还会把旧 bbolt 缓存中的未分类头转成密文，向同目录私有临时文件紧凑复制有效页，再原子替换。测试直接读取替换后的文件检查合成标记，核对路由仍持有预期的 Header。该步骤需要卷上容得下一个紧凑副本。完整协议与容量计算见[接口契约](../contracts/relay.md)和[架构说明](architecture.md)。

## 复跑与持续集成

在 Linux 或 WSL 的仓库根目录运行。需要 Docker Compose、OpenSSL、Python 3、Go 对应工具链及 Node.js 22。Java 组件驱动使用 Maven 3.9/JDK 21 容器，自动创建一次性数据库、Kafka、topic 和凭证。Maven 依赖缓存默认取 `~/.m2/repository`，可用 `RELAY_TEST_M2` 指向其他缓存目录。

```sh
(cd gateway && go test -race -count=1 ./... && go vet ./...)
python3 -u testing/platform_tests.py
(cd frontend && npm ci && npm run build && npx playwright install --with-deps chromium && npm test)
python3 -u testing/e2e.py --browser
```

GitHub Actions 对 `push`、`pull_request` 和手动触发运行四个独立 Ubuntu job。Go 按 `go.mod` 安装工具链，自动启动临时 Redis。Java 先在 JDK 21 运行单测，再运行真实组件驱动。前端安装依赖及 Chromium，执行类型检查、构建和浏览器测试。整栈 job 启动双网关并从浏览器复核。Compose 名称、端口、数据卷和凭证独立，默认整栈构建使用本次测试专属应用镜像。所有驱动结束时清理测试资源。`--no-build` 可显式使用本地已有镜像。基线的本地 `actionlint` 1.7.7 检查通过，零诊断。[CI 工作流](../.github/workflows/ci.yml)

GitHub 托管记录显示，`main` 提交 `165f5b997014ee12ef8fbf72ab5f28ac32a10fcb` 的 `gateway`、`platform`、`frontend` 和 `integration` 四项于 2026-12-03 全部成功。每次推送的验证结果按该次提交号查询。[基线运行 47125452327](https://github.com/ecakeman/Relay/actions/runs/47125452327) · [main 的 CI 运行记录](https://github.com/ecakeman/Relay/actions/workflows/ci.yml?query=branch%3Amain)

本轮代码质量改进的实现提交为 `4dc694810a0f656f9a716bbf41261277fb980e8d`。GitHub 托管运行 `47141504897` 的 `gateway`、`platform`、`frontend`、`integration` 四项均已成功，含双网关与 Chromium 整栈验收。[实现提交](https://github.com/ecakeman/Relay/commit/4dc694810a0f656f9a716bbf41261277fb980e8d) · [本轮运行 47141504897](https://github.com/ecakeman/Relay/actions/runs/47141504897)

另用本机没有缓存的 `redis:7.4.2-bookworm` 镜像执行了 Go 租约测试。Docker 首次拉取并启动实例，测试取得容器 ID、连接随机端口并通过了续租与释放检查。结束时临时容器和本次下载的镜像标签均已清理。

## 基线修改文件清单

下表文件名相对于左栏目录。

| 目录 | 文件 |
| --- | --- |
| 仓库根、契约、文档 | `.env.example`、`compose.yaml`、`README.md`、`contracts/relay.md`、`docs/architecture.md`、`docs/verification.md`、`platform/README.md` |
| `.github/workflows` | `ci.yml` |
| `gateway` | `broker.go`、`cache_upgrade.go`、`config.go`、`journal.go`、`main.go`、`native.go`、`pool_headers.go`、`response_privacy.go`、`server.go`、`coordination_test.go`、`journal_test.go`、`pool_headers_test.go`、`server_test.go` |
| `platform/src/main/java/dev/relay/platform` | `Catalog.java`、`ConfigPublisher.java`、`ConfigStore.java`、`Credentials.java`、`EventStore.java`、`Fields.java`、`Identity.java`、`MemberApi.java`、`V3__protect_pool_headers.java` |
| `platform/src/main/resources` | `application.yml`、`db/migration/V4__gateway_heartbeat.sql`、`db/migration/V5__member_display_names.sql`、`db/migration/V6__model_availability.sql`、`db/migration/V7__legacy_kafka_prefix.sql` |
| `platform/src/test/java/dev/relay/platform` | `GatewayHeartbeatIntegrationTest.java`、`InvitationIntegrationTest.java`、`InvitationMigrationTest.java`、`MemberCatalogIntegrationTest.java`、`PlatformIntegrationTest.java`、`PoolHeaderIntegrationTest.java`、`PoolHeaderMigrationTest.java`、`PoolHeadersTest.java`、`PrivacyUpgradeTest.java` |
| `frontend/src/components` | `Auth.vue`、`ConfigPanel.vue`、`ModelMappings.vue`、`PoolForm.vue`、`ResourceState.vue` |
| `frontend/src` | `data.ts`、`stores.ts`、`style.css`、`types.ts`、`views/Guide.vue`、`views/Members.vue`、`views/Models.vue`、`views/Pools.vue` |
| `frontend/tests` | `compose.mjs`、`console.spec.ts`、`fixture.ts` |
| `testing` | `e2e.py`、`harness.py`、`platform_tests.py`、`upstream.py` |

## 运行边界

默认仍为单机部署。网关与数据库依赖协调的系统时钟，Kafka 中断超过在线窗口时控制台会把仍在服务但无法送达心跳的网关列为离线。bbolt 队列上限计算逻辑记录和预留，物理文件可保留空闲页。磁盘损坏、卷丢失或其他进程抢占磁盘仍可能影响落盘。升级覆盖现行查询、Kafka 可读记录和正在使用的网关缓存。已经导出的备份、数据库 WAL、归档和离线副本须按各自保存策略处理。上游连接、TLS 握手、HTTP 客户端、首 Token、生成总时长和 SSE 长连接沿用原策略。本轮所有上游成功及故障样本来自可控上游，日常部署保持关闭。

上轮保留的真实站点记录显示，授权站点目录曾返回 HTTP 200 和 4 个模型，最小 Responses 生成在直连及经 Relay 时均返回上游 429。该样本保留了错误归属和缺失用量，本轮没有向该站点发送请求。原有路由抽样也曾测得，会话首选被选中 849/1,024 次，空位比 4∶1 时空位多的账号被选中 832/1,024 次。抽样回归检查权重趋势，每次结果可不同。
