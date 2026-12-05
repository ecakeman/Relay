# Go 网关迁移 Gin：边界调查与应用规格

本规格以 `4ba40ab7775e9de42a31024352c9c5538cb82d91` 的网关实现为行为基线。Gin 1.12.0 已接管 HTTP 路由和入口适配，保持现有模型协议、请求处理顺序、流传输、状态和进程生命周期。调查先核对源码、契约、调用方和现有测试断言，随后实施和验证。下文源码行号定位到上述基线；静态推演与文末本次执行结果分开记录。

## 改动范围与推荐方案

使用 `gin.New()` 显式注册路由，保持 `gateway.handler() http.Handler` 接口，将现有 `http.ResponseWriter` / `*http.Request` 业务处理函数接入 Gin。Gin 不进入 Redis 协调、原生协议观察器、Journal 或 Kafka 消息模型。关闭尾斜杠和固定路径自动重定向；按现有 ServeMux 行为单独处理 HEAD、错误方法、未匹配路径及路径规范化。

本次实施范围为 `gateway` 的路由/适配代码、`go.mod`、`go.sum`、必要的路由回归测试、本文及 README 导航。调查开始时 Windows Git 显示 `scripts/init-env`、`scripts/relay`、`scripts/topics.sh` 有模式差异；WSL 检查仍为可执行且无内容差异，本次未修改这些脚本。

不引入 Gin 默认 Logger、Recovery、自动绑定/校验、JSON 渲染或 SSE 重编码。理由分别是避免新增请求信息输出、改变 panic 后连接行为、提前消费请求体、改变现有错误结构以及改变原生响应字节。仍由已有 `http.Server` 启停服务，不调用 Gin 的 `Run` 接管监听。

Java 的 `/api`、Vue、Nginx、PostgreSQL、Redis 键与 Lua、bbolt 格式、Kafka topic/schema、凭证加密和部署端口均不属于本次改造。外部消费者已有明确分工：Nginx 将 `/api/` 转给 Java、`/v1/` 转给 Go，Vite 开发代理相同；前端业务客户端只使用 `/api`。证据：`frontend/nginx.conf:7`、`:13`，`frontend/vite.config.ts:8`，`frontend/src/api.ts:4`。

## 七个入口

| 方法与路径 | 入口职责 | 保留条件 |
| --- | --- | --- |
| GET `/healthz` | 进程存活 | 无鉴权，200 JSON `{"status":"ok"}` |
| GET `/readyz` | 配置、Redis、Journal 就绪状态 | 无鉴权；未加载配置、Journal throttled 或 Redis 不可用时 503，保留实例、启动、版本及 Journal 指标 |
| GET `/v1/models` | OpenAI 格式模型目录 | 生成请求 ID，加载快照并鉴权；目录不随账号满载/冷却变化，不占用生成请求预留 |
| POST `/v1/chat/completions` | Chat 生成 | `protocol=chat`，`operation=generate` |
| POST `/v1/responses` | Responses 生成 | `protocol=responses`，`operation=generate` |
| POST `/v1/messages` | Messages 生成 | `protocol=messages`，`operation=generate` |
| POST `/v1/messages/count_tokens` | Messages 计数 | `protocol=messages`，`operation=count_tokens`，同样经过鉴权和 Journal 准入 |

源注册位置为 `gateway/server.go:117`，四个原生操作定义位于 `:152`。GET 对 HEAD 的兼容由基线 ServeMux 提供，不能因迁移而只注册 GET 后遗漏。

## 源行为、保留规则与目标责任

| 源行为与证据 | 必须保留的规则 | Gin 迁移中的责任 |
| --- | --- | --- |
| `gateway/server.go:158`：生成请求 ID 后仅加载一次快照，继而鉴权 | 请求内身份、模型、映射和配置版本来自同一快照；未就绪优先于鉴权失败 | 入口适配保留现有处理函数；不拆成各自重新加载快照的中间件 |
| `gateway/server.go:171`：鉴权成功后预留 Journal，随后解析请求体 | 未鉴权不读模型请求体、不创建请求记录；队列已满优先返回 503 `journal_full`；解析失败仍有已准入请求终态 | 不使用 Gin binding 提前解析，不把 Journal 移到转发之后 |
| `gateway/server.go:29`：32 MiB 限制，`map[string]json.RawMessage` 解析 | 超限 413；非法对象/必需字段 400；保留原生扩展字段，只替换映射后的 `model` | 沿用 `http.MaxBytesReader` 和现有解析器，不换成固定 DTO |
| `gateway/server.go:108`：协议对应错误封装 | Chat/Responses 使用 `{"error":...}`；Messages 额外保留顶层 `"type":"error"`；现有 status、type、Content-Type 和编码方式不变 | 沿用 `localError` / `writeJSON`，不用统一 Gin 错误中间件覆盖 |
| `gateway/config.go:246`：Relay Key 鉴权 | 保留 Bearer / X-Api-Key 接受规则、双头冲突处理、成员与 Key 启用状态校验 | 不替换为通用 BasicAuth，也不把 Java 会话鉴权迁入 Go |
| `gateway/server.go:206`、`:224`：原生能力与账号选择 | 保留协议/能力过滤、响应引用范围、加权路由、原子租约和错误分类 | 复用现有协调器；Gin 只交付原请求及其 context |
| `gateway/server.go:311`：构造上游请求 | Base URL 含已有路径；模型名映射、头应用顺序及单次派发不变；不跟随上游重定向 | 不引入 ReverseProxy 的重试/头默认规则；保留现有 HTTP client |
| `gateway/server.go:378`、`response_stream.go:122`：原生响应与 Flush | 成功正文逐字节传输；SSE 保留帧、元数据、分片及刷出；错误保护规则和响应头白名单不变 | 使用可保留底层 writer 能力的适配；不使用 `c.SSEvent`、`c.JSON` 或响应缓冲中间件 |
| `gateway/server.go:233`、`:407`：取消及终态 | 请求取消沿 `Request.Context()` 到上游/续租；分类优先级不变；释放租约用独立清理 context | 不把 `*gin.Context` 传给后台任务，不在 handler 返回后持有池化 context/writer |
| `gateway/main.go:74`：后台任务和退出顺序 | HTTP drain、请求取消、等待在途、停后台、关闭存储依次完成 | 只替换 `http.Server.Handler` 的来源，不修改生命周期 |
| `platform/.../ConfigStore.java:34`、`EventStore.java:24`：跨服务配置与事件 | `schema_version=1`、字段含义、版本/身份、请求终态和幂等依据全部保留 | 不修改事件生产、消费及持久数据格式；无需数据迁移 |

上表中的 Java 路径前缀为 `platform/src/main/java/dev/relay/platform/`。HTTP 与 Kafka 的对外定义见 [接口契约](../contracts/relay.md)，模型 HTTP 从第 37 行开始。

## 一次模型调用的固定顺序

1. 为已匹配的模型入口生成 `X-Relay-Request-Id`，读取一次配置快照。无快照则 503 `not_ready`；否则按该快照鉴权，失败为 401 `invalid_api_key`。
2. 建立带成员、Key、协议、操作和配置版本的请求记录，在 Journal 写入在途并预留终态空间。预留失败不向上游派发；预留成功后保证执行终态处理。
3. 按 32 MiB 上限读取并解析请求；校验模型、session、原生能力和 `previous_response_id`。每个拒绝沿用现有 status/error type，不跳过已准入请求的终态记录。
4. 在 Redis 选择账号并取得租约；从原 `Request.Context()` 派生带 cause 的 context，启动续租。补写路由归属之后才派发一次上游 POST。
5. 按上游 HTTP 状态及 Content-Type 选择成功正文、受保护 HTTP 错误或受保护 SSE 转发；观察原生 usage、终态和响应引用，保留 HTTP 200 SSE 显式错误与普通成功流的区别。
6. 根据 HTTP 错误、原生协议错误、客户端取消、租约丢失、读写中断和原生终态确定结果。退出时先停止续租并释放租约，再执行 Journal 终态写入；存储失败继续沿用现有重试/恢复路径。

尤其不能将鉴权、请求解析、快照读取和 Journal 准入简单拆成默认中间件链。它们的先后次序决定错误优先级、是否产生记录及是否允许派发。

## 路由兼容规则

| 输入 | 目标行为 | 验收重点 |
| --- | --- | --- |
| HEAD 三个 GET 入口 | 与 GET 相同处理逻辑，真实 HTTP 连接不发送正文 | 显式 HEAD 适配；保留目录鉴权和 ready 状态 |
| 错误方法访问已知路径 | 405；`Allow` 对 GET 路径为 `GET, HEAD`，对生成/计数为 `POST` | 错误体、Content-Type、换行及必要响应头与 ServeMux 对照；不进入模型业务链 |
| 未知路径、大小写变化、额外尾斜杠 | 原有 404；不自动尝试修正后派发 | 例如 `/v1/models/`、`/V1/models` 不得被 Gin 自动重定向或识别为已有入口 |
| 重复斜杠、`.` / `..` 路径段 | 保留基线 ServeMux 的规范化重定向及 query | 不直接靠 Gin `RedirectFixedPath` 代替；重定向状态需按实际工具链分别对照 |
| 百分号编码路径段 | 保留 ServeMux 按段解码的匹配语义 | `%6dodels` 可匹配 `models`；编码斜杠不能变成路由层级分隔符；编码点不应被当成字面 dot 段清理 |
| query、OPTIONS、CONNECT | query 不参与路由选择；普通 OPTIONS 不新增 CORS；CONNECT 的路径规则和特殊请求行为按基线对照 | 不增加框架隐式路由或清理行为；`OPTIONS *` 仍由外层 net/http 处理 |

已知路由错误不使用模型协议 JSON 封装，因为基线由 ServeMux 返回路由层错误。它们也不应额外创建 `X-Relay-Request-Id`、鉴权结果或 Journal 请求记录。

## 流与生命周期边界

Gin 的 ResponseWriter 满足 `http.Flusher` 不足以证明兼容。现有 `http.NewResponseController(w).Flush()` 会观察底层 Flush 错误，流循环据此退出（`gateway/response_stream.go:164`、`:168`）。Gin 1.12.0 的 `Flush()` 没有错误返回，因此适配器显式提供 `FlushError()`：先同步 Gin 已提交状态，再通过底层 ResponseController 刷出并返回错误。`WriteHeader` 立即提交首个最终状态，其他 1xx 直接发送且不阻止随后提交最终状态，101 则按最终状态处理。

`http.MaxBytesReader` 还依赖 net/http 私有的请求超限通知接口，不会自动沿 `Unwrap()` 查找。`parseInput` 因而仅在创建限额读取器时解包原始 writer，保留超出 32 MiB 后的 413 及 HTTP/1 关闭连接行为；正常响应仍经过 Gin 适配器。

保留请求 context 的取消/cause；后台工作只使用已有 `context.Context` 和明确的数据，不保存 `*gin.Context`。流已提交 200 后取消，不能再追加一份 499 JSON。现有终态记录此时为 `cancelled/client_cancelled`，HTTP 状态仍是已收到的上游状态；连接尚未取得响应时取消才走现有 499 分支（`gateway/server.go:278`、`:407`）。

上游连接、HTTP client、首 Token 和模型总时长不新增 deadline。外层 `http.Server` 继续只设 10 秒 `ReadHeaderTimeout`，使用请求根 context；收到退出信号后先做 8 秒 `Shutdown`，再取消请求、关闭连接、等待所有 handler、停止并等待四个后台任务，最后关闭资源（`gateway/main.go:74`）。Nginx 已关闭缓冲、压缩与上游重试，并使用 24 天相邻读写空闲上限；迁移不改这条外部链路。

**静态推演：流取消。** 假设配置版本 7，成员 Key 有效，只有一个容量为 1 的账号，Journal 有空间。客户端 POST `/v1/responses`，body 为 `{"model":"team-model","stream":true}`。请求依次绑定版本 7、获得终态预留、取得账号租约并派发；假设可控上游回 200 SSE `: ping\n\n` 后保持静默，尚未发送原生终止事件。首块应立即刷给客户端；静默跨越一个租约 TTL 时续租仍运行，第二个请求只能获得 503 `no_available_account`。第一位客户端此时取消，请求 context 取消上游读取和续租，结果记为 `cancelled/client_cancelled`、HTTP 200。清理使用独立的 2 秒 context 释放名额，随后 Journal 提交终态和移除在途预留。此推演依据 `server.go:233`、`:407`；已有 `TestStreamingOccupancyAndCancellation` 断言首块、占用、上游取消及记录分类，但调查阶段未运行该测试。

## 第一实施切片与验收

第一切片是七个入口整体切换到 Gin，同时用旧 ServeMux 作为路由行为参照。业务核心与状态逻辑保持原实现，使现有经过 `g.handler()` 的协议、流和 Journal 测试自然覆盖新入口。不要把 `gin.WrapH(oldMux)` 作为最终结果，否则路由实际仍由旧 mux 承担。

| 验收范围 | 可判定结果 | 现有依据与新增检查 |
| --- | --- | --- |
| 路由矩阵 | 正常七入口、HEAD、404、405/Allow、query、规范化和转义路径一致 | 新增与旧 ServeMux 对照的路由回归；用真实 HTTP 验证 HEAD 无正文 |
| 鉴权/快照/准入顺序 | 未就绪优先于鉴权；鉴权失败不读 body；Journal 已满不解析/派发；请求中配置变化不混用版本 | `server_test.go`、`journal_test.go`；补充能区分顺序错误的断言 |
| 原生协议与响应 | model 映射、协议头、上游请求次数、成功字节、错误保护和诊断字段保持 | `TestNativeRoutesAndEvidence`、`TestNativeFailureNoRetry`、`response_privacy_test.go`、`response_metadata_test.go` |
| 长流与错误传播 | 首帧及时送达；跨 TTL 占用；客户端取消；Flush 失败使流退出；不追加错误正文 | `TestStreamingOccupancyAndCancellation`、`TestProtectedStreamFlushAndSplitCredential`；补充底层 FlushError 探针 |
| 状态与跨实例 | 目录不随容量消失，引用跨成员拒绝，Key/配置变更生效，Kafka 故障恢复和 journal_full 不超派发 | 现有 Go 测试及 `testing/e2e.py:751` 的九组场景 |
| 生产构建 | 选定 Gin 版本可在模块最低 Go 版本及现有生产镜像构建，CGO=0 保持 | `go test -race -count=1 ./...`、`go vet ./...`，再构建 gateway 镜像 |

局部检查通过后，使用现有 `python3 -u testing/e2e.py` 验证两个 Go 网关、Java、Kafka、Redis 和可控上游。没有修改前端时浏览器并非判断 Gin 流兼容性的替代证据；需要复核整个交付链时可沿用 `--browser`。这些驱动会创建独立容器/卷/临时凭证，结束时清理；不得把历史验证文档中的成功结果作为本次迁移通过。

## 构建、验证状态与交接

- `gateway/go.mod:3` 声明 Go `1.25.0`，CI 从该文件选择工具链（`.github/workflows/ci.yml:19`）；`gateway/Dockerfile:1` 使用 `golang:1.27-alpine`，以 `CGO_ENABLED=0` 构建。此次迁移不能顺便抬高模块最低 Go 版本。选定 Gin 版本后须核对其 Go 要求、直接/间接依赖及默认构建路径。
- 路由兼容要标明工具链。本机 Go 1.27 标准库对路径清理使用 307；不能把熟悉的较早 ServeMux 301 行为直接写成所有环境的现状。实施时应在模块基线与生产工具链分别对照，明确最终保留行为及其证据。
- 调查时 Windows Go 为 `go1.27.0 windows/amd64`；WSL 常用路径未发现 Go，Docker client/server 为 `29.6.1`，已缓存 `golang:1.25.7-bookworm`、`golang:1.27-alpine` 和 `redis:7.4.2`。这是只读环境检查，未证明构建/测试成功。现有 `journal_requests.go:60` 使用 `syscall.Statfs`，应在 Linux/WSL 或 Linux 容器验证。
- `gateway/coordination_test.go:26` 的 `TestMain` 默认启动独立 Docker Redis；指定 `RELAY_TEST_REDIS_ADDR` 时，测试使用并清空 DB 14（`:67`）。因此 Go 测试不是无服务的纯内存检查，应使用一次性 Redis，不能把共享 Redis 当作测试地址。
- 调查已支持：外部职责、入口及处理顺序、协议与状态不变要求、流和生命周期接点、验收入口。实施与执行证据见下节。

本切片不改变数据格式，回退对象是网关代码/依赖与镜像，无需数据库、Redis 或 Journal 迁移。实际回退仍需沿用现有退出顺序、保留各实例的数据卷，并等待在途流结束或记录中断。

## 本次实施与执行记录（2026-12-05）

固定 [Gin v1.12.0](https://github.com/gin-gonic/gin/tree/v1.12.0)，其 [go.mod](https://github.com/gin-gonic/gin/blob/v1.12.0/go.mod) 最低 Go 版本为 1.25.0，与本仓声明一致。新增框架带来了其间接依赖；现有共享依赖中 `klauspost/compress` 从 1.15.9 变为 1.17.6，`x/sys` 从 0.29.0 变为 0.41.0。由 `go mod tidy` 固定依赖及校验和，没有启用额外 HTTP/3、binding 或跨协议能力，也没有据此宣称性能提升。

实际改动：

- `gateway/router.go` 注册全部业务路由和 GET 对应的 HEAD；关闭 Gin 两类路径自动跳转，使用标准 405 正文并排序 `Allow`。一个**没有注册业务路由**的 ServeMux 只处理 404 和路径清理重定向，保留构建工具链自己的 301/307 策略。编码斜杠在进入 Gin 前检查，避免全路径解码误匹配及错误的 `Allow` 头。该适配仅针对当前精确静态路径；将来添加参数、host 或 subtree 路由时须重新评估。
- 同文件的 writer 适配保留即时状态提交、底层 Flush 错误和解包能力。`server.go` 切换路由装配，并在限额读取器处取原始 writer；鉴权、准入、代理、协议和持久化函数保持原有顺序。
- `main.go` 在启动时设置 Gin ReleaseMode；HTTP server、请求根 context、后台任务和关停流程沿用原实现。
- `router_test.go` 与 `router_stream_test.go` 新增 10 个顶层测试：其中 152 个 method/path 组合独立对照 ServeMux，另覆盖 30 个早期拒绝组合、模型目录依赖边界、真实 HTTP HEAD、Flush 能力和超限连接关闭。

| 执行 | 实际结果 |
| --- | --- |
| 迁移前基线，Go 1.25.7 Linux，独立临时 Redis，`go test -race -count=1 ./...` | 通过，21.421 秒 |
| 迁移后 Go 1.25.7，`go test -race -count=1 ./...` | 通过，21.460 秒；随后新增的真实 HTTP HEAD 用例单独以 `-race -count=1` 运行通过，1.064 秒 |
| Go 1.25.7，`go vet ./...` | 通过，无诊断 |
| Go 1.27.4 Alpine，`go test -count=1 -run '^(TestHTTPRouter\|TestGatewayRejectsBeforeReadingBody\|TestGatewayHealthAndModels)' ./...` | 通过，1.171 秒；覆盖 152 个路由对照、真实 HTTP HEAD、Flush 与超限连接关闭，以及鉴权/目录边界。路径清理跳转在该工具链上与其 ServeMux 的 307 一致 |
| 现有租约时序用例 `go test -race -count=3 -run '^TestAtomicCapacityRenewRelease$' ./...` | 三次通过，5.135 秒。首轮迁移测试曾出现一次续租超时失败；未改协调代码或放宽断言，单项复核及后续全套均通过，单次失败原因未被进一步定位 |
| 生产构建与双网关整栈，`RELAY_GOPROXY=https://goproxy.cn,direct python3 -u testing/e2e.py` | 从本次源码构建，沿用 Go 1.27.4 Alpine / CGO=0；九组场景全部通过，含 SIGKILL、跨网关租约/引用、Kafka 中断与恢复、Journal 背压及 Key 撤销。临时项目的容器、卷及镜像标签已由驱动清理 |

测试上游为可控 fixture；本次未请求真实收费站点，未运行浏览器套件或压缩 codec 专项。整栈通过支持当前协议与消息链路兼容，不代表性能基准或高可用验证。日常部署未被本次测试替换。
