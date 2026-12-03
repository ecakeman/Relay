# Bifrost 取舍

Relay 使用 Maxim Bifrost 的 `github.com/maximhq/bifrost/core v1.17.0`，固定提交 `d4b5f760a48f5213ba183132047eac8c1dbd4f70`。2026-11-27 发布的 HTTP 网关 `transports/v2.7.0` 位于 `d979e72f205e5ae445002af5cd60d37ee09d22da`，其 `go.mod` 使用该 Core 版本。这两个标签中的 `core/` 内容相同。独立的 `core/v1.17.1` 于 2026-11-30 发布，当前构建使用已验证的 `v1.17.0`。依赖按上游替换指向 Maxim 的 `mcp-go` 版本；模块图含这项间接依赖。网关 HTTP 提供聊天接口和健康探针，资源同步与用量采集使用独立的内部 gRPC 服务。 [发布依赖](https://github.com/maximhq/bifrost/blob/d979e72f205e5ae445002af5cd60d37ee09d22da/transports/go.mod#L15-L26) · [上游 Core go.mod](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/core/go.mod)

## 能力取舍

| 上游能力 | Relay 的实现与理由 |
| --- | --- |
| OpenAI 与 Anthropic 适配 | OpenAI 兼容渠道保留原始 JSON 参数，并替换路由模型。异构渠道先经 `OpenAIChatRequest.ToBifrostChatRequest` 和 `anthropic.ToAnthropicChatRequest` 转成 Messages 协议。普通回复经 `ToBifrostChatResponse` 转回，流调用 `ToBifrostChatCompletionStream`。无须各自维护工具调用、消息内容块的映射表。[OpenAI 请求转换](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/core/providers/openai/chat.go#L14-L36) · [Messages 请求](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/core/providers/anthropic/chat.go#L352-L369) · [普通回复](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/core/providers/anthropic/chat.go#L1261-L1278) · [流式回复](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/core/providers/anthropic/chat.go#L1775-L1819) |
| HTTP 与 SSE | Go `net/http` 将客户端取消和总超时传入每个上游请求。OpenAI 使用 Bifrost 的 `GetSSEDataReader`，Anthropic 使用 `GetSSEEventReader`，每条 Messages 流单独分配转换状态。网关统一设置上游认证头、写 SSE、核对终止信号并脱去内部字段。[SSE 读取接口](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/core/providers/utils/sse.go#L19-L48) |
| API Key 与 Virtual Key | Bifrost 治理存储按密钥值查询，支持轮换宽限期和关联资源预加载。Relay 中 Java 拥有用户与 Key 归属，仅发送 SHA-256 十六进制摘要和版本。Go 在一个 bbolt 事务里维护摘要索引和状态。重复版本且内容相同可重放，旧版本忽略；冲突同版本返回 gRPC `FAILED_PRECONDITION`。[Virtual Key 查询与宽限期](https://github.com/maximhq/bifrost/blob/d979e72f205e5ae445002af5cd60d37ee09d22da/plugins/governance/store.go#L1485-L1509) |
| 模型路由与故障切换 | Bifrost 整站路由插件会读取治理预算与配置存储。Relay 用别名映射有序渠道，检查凭证和启用状态，每次派发持久化一条 attempt。仅当 DNS、拨号或 TLS 建连错误明确发生在请求派发前时才切换渠道。收到上游 HTTP 响应后默认停止回退，包括完整 408、429 或 5xx 响应，也不根据错误体完整性或缺少 Token、cost 推断未执行。上游响应和已观察的计量保留在 attempt 与逻辑记录中；流已开始写给客户端、结果不确定、超时或取消后均终止尝试。[HTTP 路由与治理依赖](https://github.com/maximhq/bifrost/blob/d979e72f205e5ae445002af5cd60d37ee09d22da/transports/bifrost-http/server/plugins.go#L140-L173) |
| 日志与用量查询 | Bifrost HTTP 日志查询默认按时间倒序，接受 offset、limit 及排序条件。Relay 给已完成记录分配单调游标，序号分配、日志写入、移除待完成记录在同一个写事务内提交，采集操作只读。上游晚结束的请求取得新的游标，Java 可按 `cursor > after` 继续并按请求 UUID 去重。[上游日志分页](https://github.com/maximhq/bifrost/blob/d979e72f205e5ae445002af5cd60d37ee09d22da/transports/bifrost-http/handlers/logging.go#L884-L919) |
| 预算、插件、Agent、MCP、A2A | 平台按调用后虚拟额度模型运行。Java 维护价格、账户、消费流水和统计；Go 只启用两个供应商协议、鉴权、路由和持久调用日志。构建直接引用协议包，不启动 Bifrost 整站、插件管理器或 Agent 服务。[上游组件布局](https://github.com/maximhq/bifrost/blob/d979e72f205e5ae445002af5cd60d37ee09d22da/README.md#L114-L130) |

## 一次请求的用量如何确认

1. `relay-chat` 默认先选 OpenAI，`relay-messages` 默认先选 Anthropic。`GATEWAY_ROUTES` 是 JSON 对象，每个别名对应一个按优先级排列的 `{provider,model,disabled}` 数组。启动时注入。外部别名符合 `^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`，与 Java 上下架接口一致。Java 单独的目录编码可以含冒号。没有收到 Java 上架状态的别名默认关闭。
2. 上游每项用量都从原始协议字段读取，保留显式零、总量、分项及上游返回的成本。OpenAI 流主动请求 `include_usage` 并继续读结束原因之后的用量帧。Anthropic 分别在 `message_start` 和 `message_delta` 提供输入与输出，输入计数合并缓存读取、创建数。累计帧重复出现时保留各维度最大值。输入输出均齐且总量一致才是 `REPORTED`。缺分项或总量矛盾为 `PARTIAL`，全缺为 `MISSING`。当前网关不做本地 tokenizer 估算。原版 Core 的取消流估算另有来源标记，无法把估算直接当供应商实报。[上游迟到用量测试](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/core/providers/openai/streamtruncation_test.go#L574-L639) · [估算触发](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/core/streamusage/stream.go#L16-L30)
3. 一次逻辑调用记录一个 `requestId`。OpenAI 返回完整 503 后，即使错误体无 Token、无 cost，`attempts` 仍只有一次，逻辑请求进入待核对状态，不会再向 Anthropic 发请求。只有明确发生在派发前的连接拒绝等传输失败才可回退，此时同一请求可保留首个失败 attempt 和备用渠道的成功用量，Java 仍只结算一次。上游错误响应如果附有可解析的实报用量，也会保留在该 attempt 与逻辑记录。流已开始后发生错误，用户收到已提交的 HTTP 200 和一个 SSE 错误帧，调用日志记失败；上游 attempt 保留错误状态。仅正常结束输出 `[DONE]`。

例如本地模拟上游使用一个 Unicode 码点为一个测试 Token。对 `ping` 返回 `Echo: ping`，两种协议下均实报 4 个输入、10 个输出和 14 个总 Token。这个约定可让端到端脚本独立复算；真实渠道接入时读取其实际用量。

## 持久化与恢复边界

- 网关在派发前提交请求 UUID 及每个 attempt。普通响应在记录提交后才返回客户端，正常 SSE 在记录提交后才写 `[DONE]`。每个已归属的禁用 Key、限流或模型未启用拒绝也有记录。完全未知的 bearer 直接返回 401，无法关联到任何平台账户。
- 流进行时，首次有计量证据就持久化；连续上报的普通进度最多每秒写一次，供应商尾部用量帧及时写入。进程中止后，bbolt 将未完成请求一次性转为 `FAILED`。已保存的输入、输出或成本记 `PARTIAL`；没有观察到证据时记 `MISSING`。恢复不会重新请求上游。外部调用与本地提交之间无法做原子事务，丢失的最新一帧或上游未报告的 Token 仍须对账。
- bbolt 默认同步提交，游标分配与追加原子完成，gRPC `ReadUsagePage` 可以重复读取。恢复网关卷应核对 Java checkpoint。每份 bbolt 文件由一个网关进程持有；每把 Key 的分钟限额由 Redis 共享，网关重启可接续同一窗口。

## 核对方法

在仓库 `gateway/` 运行 `go test -race -count=1 ./...` 与 `go vet ./...`。网关测试覆盖双协议 SSE、配置版本、Key 轮换、限流、流中断与崩溃恢复。中断快照用例在流报告输入 9、输出 3 时复制已提交的 bbolt 文件，再独立打开，按同一请求 ID 查询 `PARTIAL` 证据。`scripts/e2e.py` 通过外部 HTTP 核账；`--recovery` 还会检验平台、网关、Redis 与 RabbitMQ 离线时的处理。

上游原始 `LICENSE` 和 `THIRD_PARTY_NOTICES.md` 随仓库保存在 `gateway/third_party/bifrost/`，运行镜像路径为 `/usr/share/licenses/relay-gateway/bifrost/`。两份文件已与固定标签逐字节核对。Bifrost 本体采用 Apache-2.0，第三方声明列出有关组件的附加许可。[上游许可证](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/LICENSE) · [第三方声明](https://github.com/maximhq/bifrost/blob/d4b5f760a48f5213ba183132047eac8c1dbd4f70/THIRD_PARTY_NOTICES.md)
