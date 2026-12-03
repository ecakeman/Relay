# Relay

Relay 是面向个人开发者的 AI API 与虚拟 Credits 计费平台。开发者注册、创建 API Key 后，可以通过同一接口调用 OpenAI Compatible 或 Anthropic Messages 上游。控制台可以按请求 ID 查到上游尝试、输入和输出 Token、当时生效的价格、消费金额和账户流水。

[项目文档](docs/Relay/Relay%20项目索引.md) · [整改与代码 Review](docs/Relay/整改报告与代码导读.md) · [数据模型与计费](docs/Relay/数据模型与计费.md) · [验收记录与截图](docs/Relay/验收记录.md)

## 本地启动

需要 Docker Engine 或 Docker Desktop、支持 `docker compose up --wait` 的 Docker Compose v2、Python 3。Go race 集成测试和 Java Testcontainers 测试也需要测试进程能访问 Docker Engine。以下命令在含 `compose.yaml` 的目录运行，Windows 可在项目所在的 WSL 终端执行。首次构建需要联网下载镜像和依赖。

```bash
python3 scripts/init_env.py
docker compose up -d --build --wait
docker compose ps
```

打开 [Relay 控制台](http://127.0.0.1:18740)。个人用户可直接注册。管理员邮箱与初始密码分别位于项目私有 `.env` 的 `ADMIN_EMAIL`、`ADMIN_PASSWORD`。初始化脚本生成随机凭据，旧安装只追加缺少的 RabbitMQ 密码。管理员在空库的第一次启动时创建。

默认启动前端、Java 平台、Go 网关、PostgreSQL、Redis、RabbitMQ 和双协议 Mock。宿主机只开放前端回环端口 `18740`。Nginx 将 `/api/` 转发给 Java、`/v1/` 转发给 Go。Java 在内部网络通过 `gateway:9090` 调用 gRPC。修改 `.env` 中的 `RELAY_PORT` 可更换本地端口。已有部署切换方法见[本地部署与演示](docs/Relay/本地部署与演示.md)。

```bash
docker compose stop                   # 暂停，保留容器与数据
docker compose up -d --wait           # 再次启动
docker compose logs --tail=80 platform gateway
docker compose down                   # 移除该部署的容器，保留命名卷
```

## 核对第一笔消费

1. 注册并登录，在「API Keys」创建一把密钥，保存仅在创建窗口出现的完整值。等列表显示「已同步」。在「可用模型」能看到 `relay-chat` 和 `relay-messages`。
2. 在 Bash 中运行下列命令，按提示输入密钥。接口返回 `X-Request-ID` 和包含 Token 数的 JSON。读取密钥时终端关闭回显。

   ```bash
   read -rsp 'Relay API Key: ' RELAY_KEY && printf '\n'
   curl -si http://127.0.0.1:18740/v1/chat/completions \
     -H "Authorization: Bearer $RELAY_KEY" -H 'Content-Type: application/json' \
     -d '{"model":"relay-chat","messages":[{"role":"user","content":"ping"}]}'
   ```

3. 用响应中的请求 ID 查询「调用记录」和「消费明细」。初始配置下，Mock 返回 `Echo: ping`，按 Unicode 字符计数，输入 4、输出 10。每千 Token 的输入价为 1、输出价为 2，本次扣 `(4 × 1 + 10 × 2) / 1000 = 0.024000 Credits`。新账户从 `100.000000` 变为 `99.976000`。月账单按 UTC 月份汇总，采集和两个消费者异步执行。
4. 下面的请求经过不同的上游协议，验证流式输出、用量尾帧和 `[DONE]`。零用量、缺失用量和失败切换可用后文的自动验收命令复现。

   ```bash
   curl -sS -N http://127.0.0.1:18740/v1/chat/completions \
     -H "Authorization: Bearer $RELAY_KEY" -H 'Content-Type: application/json' \
     -d '{"model":"relay-messages","messages":[{"role":"user","content":"ping"}],"stream":true,"stream_options":{"include_usage":true}}'
   unset RELAY_KEY
   ```

管理员从「用户与额度」调整 Credits 并填写原因，从「模型与定价」发布新价格。「采集与消息」展示采集游标、Outbox 重试、两个业务队列的可领取消息、死信及最近成功时间。

## 实现边界

| 部件 | 实现与职责 |
| --- | --- |
| `gateway/` | Go，选择性使用 Bifrost Core `v1.17.0` 的协议转换与 SSE 解析。网关本地验证密钥哈希，按别名选择有序渠道，控制超时、取消、回退和每 Key 速率。仅能证明请求尚未派发的 DNS、拨号或 TLS 建连失败允许切换，任何上游 HTTP 响应均保留原状态与计量证据并停止回退。bbolt 保存归属明确的原始请求和上游尝试，按完成顺序提供稳定游标。 |
| `platform/` | Java 21、Spring Boot 3 MVC、Security、MyBatis-Plus、JdbcTemplate、Flyway。模块化单体管理用户、Key、目录、历史价格、虚拟账户、结算、统计与审计。PostgreSQL 保存业务事实，通过 [gRPC 契约](proto/relay/gateway/v1/gateway.proto) 同步网关及增量采集。 |
| `frontend/` | Vue 3、TypeScript、Element Plus 和 Nginx。个人与管理员共用控制台，服务端执行授权与计算。 |
| 共享限流 | Go 在派发前用 Redis 与 Lua 按 Key ID 和分钟计数。超限返回 429。Redis 不可用返回 503，同时保留派发前拒绝证据。 |
| 消息链路 | Java 将用量事实、Outbox 和游标同事务提交。应用初始化时声明 RabbitMQ 拓扑并检查两条业务绑定，发布器在数据库事务外等待 RabbitMQ 确认。计费、统计接收各自队列的消息，先提交账务或统计事务，再确认投递。源队列限 10,000 条或 64 MiB，DLQ 限 1,000 条或 16 MiB，满时拒收发布以支持至少一次死信转发。 |

每笔调用按**开始时刻**的历史销售价计算，完整实报用量按分项合计后舍入到六位小数。消费、账户余额和快照在同一事务中更新。已发生的消费可使虚拟余额为负。明确的实报零或有证据的派发前拒绝记为零消费。已尝试上游但计量缺失、估算或不完整时保留待核对状态。多次回退和消息重放都以同一逻辑请求 ID 核账。账户使用虚拟 Credits，由管理员手动调整。

当前部署为单台主机。一个网关独占 bbolt 日志卷和一条采集游标。多个限流客户端可以共享 Redis 计数。RabbitMQ 使用单节点 quorum 队列；主机及其磁盘丢失需要从备份恢复。Java 与 Go 断联时，网关沿用最后同步的 Key 和模型状态。公网 TLS、多网关日志汇聚和跨主机容灾需单独部署及验证。

## 接入真实上游

在私有 `.env` 填写 `OPENAI_BASE_URL`、`OPENAI_API_KEY`、`OPENAI_MODEL`，或对应的 `ANTHROPIC_*`。基础地址填服务根地址，例如 `https://api.openai.com` 或 `https://api.anthropic.com`，网关会追加协议路径。清空未使用供应商的 Key 即可禁用该供应商。公网 HTTPS 上游使用 `GATEWAY_ALLOW_PRIVATE_UPSTREAM=false`。默认本机演示需要 `true` 以连接 Compose 内的 `mock`。

`GATEWAY_ROUTES` 可覆盖完整路由表。JSON 键是控制台中的网关别名，数组顺序即优先级，每项由 `provider`、`model` 及可选的 `disabled` 组成。例如仅使用一个 OpenAI Compatible 渠道时，可在 `.env` 配置以下值，并在控制台下架未提供的模型。

```dotenv
GATEWAY_ROUTES='{"relay-chat":[{"provider":"openai","model":"my-upstream-model"}]}'
```

修改路由或上游凭证后执行 `docker compose up -d --wait gateway`。新增模型同时需要在管理员目录中登记对应的网关别名和销售价。默认的 `relay-chat` 优先 OpenAI，`relay-messages` 优先 Anthropic。自动验收脚本针对本地 Mock 配置。

## 复跑验收

| 验收 | 运行方式 |
| --- | --- |
| Go 网关、双协议、取消、超时、并发、持久化与崩溃恢复 | 在 `gateway/` 使用 Go 1.27.4，且测试进程能访问 Docker Engine（限流集成测试通过 Testcontainers 启动 Redis），运行 `go test -race -count=1 ./...` 和 `go vet ./...`。 |
| Java 业务与真实中间件 | 在 `platform/` 使用 Java 21、Maven 3.9 和可用的 Docker，运行 `mvn test`。跨语言用例还需 Go 1.27.4 在 `PATH`，或设置 `RELAY_TEST_GO` 为其绝对路径。Testcontainers 启动独立的 PostgreSQL、RabbitMQ 与契约测试所需依赖。 |
| HTTP 端到端 | 启动默认 Compose 后，在根目录运行 `python3 -B scripts/e2e.py`。生成独立测试用户，核对用量、流水、账单、数据隔离和重放。 |
| 故障演练 | 在本机测试部署运行 `python3 -B scripts/e2e.py --recovery`。该命令还会依次短暂停止、恢复 `platform`、`gateway`、`redis` 和 `rabbitmq`，核验补采、离线密钥变更、503 零扣费、积压恢复与一次入账。 |
| 控制台 | 在 `frontend/` 使用 Node.js 22，执行 `npm ci`、`npm run build`。部署启动后执行 `npx playwright install chromium` 和 `npm run test:ui`。可通过 `PLAYWRIGHT_CHROMIUM_EXECUTABLE` 指向已有 Chromium。 |

GitHub Actions 的最小 CI 在每次 push 和 pull request 上分别执行 Go race/vet、Java 测试和前端构建，不发布镜像或部署服务。

部署配置由 [Compose](compose.yaml) 与 [环境变量样例](.env.example) 定义。数据库迁移在 [Flyway 目录](platform/src/main/resources/db/migration/)。Bifrost 的原始许可和第三方声明位于 [网关分发目录](gateway/third_party/bifrost/)。

## 维护项目笔记

项目笔记在 Obsidian Vault 的 **Relay** 文件夹编辑，仓库中保存在 `docs/Relay/`。两处使用相同的 Markdown 相对链接。可以从仓库根目录用以下命令同步改过的笔记和截图，`RELAY_NOTES` 填本机 Vault 中的 Relay 项目文件夹。提交文档改名或删除时，在两处保持同样的名称。

```bash
RELAY_NOTES='/path/to/Obsidian Vault/Relay'
rsync -rt --include='/附件/' --include='/附件/*.png' --include='/*.md' --exclude='*' "$RELAY_NOTES/" docs/Relay/
git status --short -- docs/Relay
```
