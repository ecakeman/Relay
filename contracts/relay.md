# Relay 1.0 接口与事件契约

## 管理 HTTP

统一入口 `/api`，JSON 使用 snake_case，资源 ID 和事件 ID 为 UUID 字符串，时间用 RFC 3339 UTC。会话由 Java 写入 HttpOnly、SameSite cookie。登录或注册成功返回成员并建立会话。写操作提交数据库后返回。业务错误为 `{ "error": { "code": "...", "message": "..." } }`。列表使用 `page`（从 1 起）、`size`（默认 20，上限 100），返回 `{items,total,page,size}`，按创建时间降序，ID 用于稳定排序。启停、修改、撤销以及软删除均产生配置版本。

| 方法与路径 | 用途及请求体 | 成功响应 |
| --- | --- | --- |
| GET /health | Java 初始化就绪检查。引导事务提交前返回 503 | `{status}` |
| POST /auth/login | `{email,password}` | 本人资料 |
| POST /auth/register | `{email,password,invite_code,name?}`。一次性消费管理员签发的邀请码；可选显示名称，未填时取规范化邮箱的本地部分 | 本人资料 |
| POST /invitations | 管理员生成一个邀请码，请求体 `{}`。每个码限一次成功注册 | 201 `{id,code,created_at}`，明文仅此时返回 |
| GET /auth/me · PATCH /auth/me · POST /auth/logout | 查看本人资料，提交 `{name}` 修改本人显示名称，或退出 | 本人资料或 204 |
| GET /members · PATCH /members/{id} | 团队目录。管理员可改 `{enabled}` | 分页 Member 或 Member |
| GET /keys · POST /keys · DELETE /keys/{id} | 当前用户的 Key。创建传 `{name}`。撤销后失效 | 分页 Key、`{id,name,prefix,enabled,created_at,token}` 或 204 |
| GET /pools · POST /pools · PATCH /pools/{id} · DELETE /pools/{id} | 站点配置 `{name,base_url,headers,secret_headers,remove_secret_headers,enabled}`。管理员写 | 分页 Pool、Pool 或 204 |
| GET /accounts · POST /accounts · PATCH /accounts/{id} · DELETE /accounts/{id} | 列表可按 `pool_id,owner_id` 筛选。新增 `{pool_id,name,credential,max_concurrency,enabled}`，默认本人贡献。管理员可指定 `owner_id`。修改支持名称、并发、启停、凭证替换。本人或管理员写 | 分页 Account、Account 或 204 |
| GET /models · POST /models · PATCH /models/{id} · DELETE /models/{id} | 统一模型 `{name,enabled}`。管理员写 | 分页 Model、Model 或 204 |
| GET /mappings · POST /mappings · PATCH /mappings/{id} · DELETE /mappings/{id} | 按 `model_id,pool_id` 过滤；映射 `{model_id,pool_id,protocol,upstream_model,capabilities,enabled}`。管理员写 | 分页 Mapping、Mapping 或 204 |
| GET /config/status · POST /config/republish | 全员查看已保存及已发布版本、实例心跳和配置 ACK。管理员重发新版本 | ConfigStatus |
| GET /runtime/summary · GET /runtime/history | 团队启用资源的状态分布、状态变化历史。历史可按 `resource_type,resource_id` 过滤并分页 | `{pools,accounts}`（按状态计数），或分页运行样本 |
| GET /requests · GET /requests/{request_id} | 团队请求列表与详情 | 分页 Request、Request（含 native） |
| GET /usage | 使用与请求相同的筛选范围，聚合全量匹配记录 | Usage |

Member 的公开字段为 `id,name,role,enabled,created_at`，角色 `admin/member`。登录、注册、查看或更新本人资料的响应另含 `email`。管理员启停成员返回相同的公开字段。显示名称通过成员 ID 与历史记录关联，改名后旧请求和用量筛选仍按同一身份查询，Relay Key 继续有效。Key 列表含 `id,name,prefix,enabled,created_at`。

Pool 含 `id,name,base_url,headers,secret_header_names,enabled,created_at,config_version,runtime`。`headers` 为可读普通头的完整对象。`secret_headers` 为只写的增量对象，非空值新增或替换，省略或已有字段留空保留原值。`remove_secret_headers` 为显式删除的名称数组。名称在两个集合中按大小写不敏感去重，合计最多 32 个。认证、Cookie、Host、连接和传输头、User-Agent 等受保护字段禁止自定义。含明显认证、密码、Token 或 Key 含义的字段必须走敏感输入。敏感值和密文均从查询及写入响应中省略，`secret_header_names` 中有该名称即表示已配置。

Account 含 `id,pool_id,owner_id,name,max_concurrency,enabled,created_at,config_version,runtime`。Mapping 含 `id,pool_id,model_id,protocol,upstream_model,capabilities,enabled,created_at,config_version`。能力为 `stream,tools,stateful`，协议为 `chat,responses,messages`，计数走 `messages`。`runtime` 可空，存在时含 `status,health,current_concurrency,cooldown_until,observed_at`。运行状态枚举 `healthy,degraded,cooldown,unavailable,unknown`。

Model 含 `id,name,enabled,created_at,config_version,published,enabled_account_count,availability`。`published` 服从下文模型目录条件。后台对有效映射下的启用账号按 ID 去重。`no_accounts` 表示无启用账号，`available` 表示至少一个账号有空位且站点及账号均有可接受的观测，`at_capacity` 表示有满载候选，`unhealthy` 表示已知候选全异常或冷却，`unknown` 表示观测不足。样本窗口为五分钟。多个候选并存时，先报告可用，再考虑未知和满载。

`ConfigStatus` 含数据库期望 `version`、broker 确认的最高 `published_version` 和 `instances`。每个实例含 `instance_id,boot_id,boot_started_at,last_seen_at,online,config_version,version,status,observed_at,error`。`config_version` 为最近心跳报告的实际版本，`version/status/observed_at` 为当前启动周期的配置确认，可能为空。迁移后的旧实例在首次新心跳前只有 `instance_id` 和 `online=false`。总览只统计在线实例，目标版本的 `applied`、`rejected` 和尚无确认分别显示已应用、失败和待应用。离线实例仍可查看最近一次观测。

`/requests`、`/usage` 查询参数为 `member_id,model_id,pool_id,account_id,owner_id,status,from,to`（时间范围左闭右开）。Request 字段为 `request_id,member_id,key_id,model_id,model_name,pool_id,account_id,owner_id,protocol,operation,status,error_class,started_at,finished_at,latency_ms,http_status,upstream_status,upstream_request_id,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,usage_source,instance_id`。上游未返回的计量值为 null。四个名称 `member_name,pool_name,account_name,owner_name` 可为 null。详情另有 `native`。Usage 返回 `{requests,succeeded,upstream_errors,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,reported,estimated,missing,trend:[{day,requests,succeeded,upstream_errors}]}`；计数操作保留独立请求和估算来源，生成用量总计排除计数操作。估算不冒充上游报告。

## 模型 HTTP

`GET /v1/models` 返回 OpenAI 目录。三个生成端点是 `POST /v1/chat/completions`、`/v1/responses`、`/v1/messages`，计数为 `POST /v1/messages/count_tokens`。使用 `Authorization: Bearer <relay_key>` 或 Anthropic `x-api-key`，响应含 `X-Relay-Request-Id` 供后台检索。Go 将请求的 `model` 替换为映射的 `upstream_model`，拼接 Pool 的完整 Base URL（包括路径前缀，例如 `/v1`）和端点后缀。可用 `X-Relay-Session-Id` 指示成员内的软会话亲和。`previous_response_id` 强制校验成员及原账号。上游重定向不得携带凭证跟随。流式响应按原协议转发。

目录按名称排序，每个启用模型至少有一条启用映射指向启用 Pool 才会出现。账号数量、冷却、并发或站点故障均不改变目录。实际生成无可用账号时返回 503。上游 `User-Agent` 取自客户端提供的值，缺省时网关省略此头。网关先应用普通站点头，再应用客户端白名单协议头和站点敏感头，最后由 Account 注入认证；Pool 禁止设置受保护头。

所有 Pool 的非 2xx HTTP 正文和 SSE 显式错误都受凭证保护，包括 HTTP 200 中的 `event: error`、`event: response.failed` 和原生协议识别的数据错误。受保护的值包括 Account API Key、调用方 Bearer 和 `X-Api-Key`、Pool 自定义敏感头及其中的 Bearer 或 Basic 凭证。网关保留上游 HTTP 状态。非流式错误正文超过 256 KiB 或读失败时返回协议对应的通用错误。先声明错误的 SSE 事件可包含纯文本或多行 JSON，其数据超过 256 KiB 或读取不完整时使用对应的通用错误帧。帧尾才声明错误时，前面的 `data`、`id` 和注释同样检查回显。Kafka 和请求详情只保留受限的原生诊断字段。

成功的非流式响应逐字节转发。普通 SSE 文本和工具参数可以包含恰与凭证相同的内容。出现匹配时，网关在既有 16 MiB 观测窗口内等待本帧分类，再决定是否原样发送。超过窗口仍无法分类时会遮盖命中值。未命中凭证的大帧仍可逐块转发。

Go 的 `GET /readyz` 返回 `{status,version,instance_id,boot_id,journal}`。`journal.state` 为 `normal/warning/throttled`。`pending_events,pending_bytes,inflight_requests,reserved_bytes,db_bytes,disk_free_bytes,last_published_at,oldest_pending_at` 可用于观察积压，`terminal_retries_pending,write_failures,last_write_failure_at,admissions_refused,observations_skipped` 可定位存储故障或背压。限流、无快照或 Redis 离线时返回 503。容量不足的生成及计数在派发前返回 HTTP 503，`error.type=journal_full`，已取得预留的终态记录仍可入队。

## Kafka

三个业务 topic 使用架构原名 `relay.config`、`relay.runtime-events`、`relay.config-ack`。所有消息 JSON，共有 `schema_version:1,event_id,kind`，事件类型尾随的 v1 由 schema_version 表达。时间 RFC 3339，配置版本 `version` 为全局递增 int64。`relay.config` 使用 key `snapshot`、单分区、compact，保留最新完整快照。每个 Go 实例独立消费并确认。`relay.runtime-events` 和 `relay.config-ack` 支持至少一次投递。

- **配置** `kind:"snapshot"`。另含 `version,created_at,change:{resource,id,operation}`，operation 为 `create,update,delete,republish,bootstrap,protect_pool_headers` 之一。业务变更事务同时写全量快照进 Outbox。快照包含 `members:[{id,enabled}],keys:[{id,member_id,key_hash,enabled}],pools:[{id,name,base_url,headers,secret_headers_enc,enabled}],accounts:[{id,pool_id,owner_id,name,secret_enc,max_concurrency,enabled}],models:[{id,name,enabled}],mappings:[{id,pool_id,model_id,upstream_model,protocol,capabilities,enabled}]`。`key_hash` 为 Relay Key 的 SHA-256 hex。`secret_enc` 和有值的 `secret_headers_enc` 均使用标准 Base64 封装 12 字节随机 nonce、AES-256-GCM 密文和 16 字节 tag。账号沿用原有格式，Pool 字段加密整个 JSON 对象，AAD 为 ASCII `relay/pool-headers/v1:<pool_id>`。`RELAY_MASTER_KEY` 为标准 Base64 编码的 32 字节共享密钥。
- **心跳** `relay.runtime-events` 的 `kind:"gateway_heartbeat"`，key 为 `instance_id`。含 `instance_id,boot_id,boot_started_at,config_version,observed_at`。首次加载快照前可报告版本 0。Go 合并同实例待发心跳；Java 按观测时间、启动周期和配置的在线窗口判断在线。启动周期由进程生成的 UUID 和 UTC 启动时间标识。
- **ACK** `relay.config-ack` 的 `kind:"config_ack"`，key 为 `instance_id`。含 `instance_id,boot_id,boot_started_at,version,status,observed_at,error?`，状态为 `applied/rejected`。只展示当前启动周期的 ACK。同一启动周期旧版本和同版本更旧的确认不能覆盖当前状态。来自两个 topic 的消息可任意先后到达，单独到达的 ACK 不会让实例上线。
- **请求** `kind:"request_finished"`，key 为 request_id，包含 `instance_id,request_id,member_id,key_id,model_id,model_name,pool_id,account_id,owner_id,protocol,operation,status,error_class,started_at,finished_at,latency_ms,http_status,config_version,native`。`operation` 为 `generate/count_tokens`，`status` 为 `succeeded,upstream_error,cancelled,interrupted,rejected`，`http_status` 指下游实际或本地返回码。未派发的上游身份和状态可空。`native:{http_status,request_id,usage,error,finish_reason}` 均可缺失。`error` 保留经脱敏的原生错误对象（类型、码、可安全公开的信息），不传递请求体、对话、工具参数、认证头和凭证。`usage` 保留原始协议计量数据。Java 依协议归一化后按 event_id 和 request_id 分别去重。
- **运行采样** `kind:"resource_observed"`，key 为资源 ID，包含 `instance_id,resource_type,resource_id,status,health,current_concurrency,cooldown_until,observed_at`，资源类型 `pool/account`。Java 以时间判断样本新旧。只由 Go 计算路由健康，管理状态由 Java 单独维护。

OpenAI `prompt_tokens/input_tokens` 已包含缓存命中。Anthropic 输入总数为普通输入、缓存读取及缓存写入之和，流式累计字段按最后一次上报覆盖。`count_tokens` 的 `input_tokens` 来源为 `estimated`。上游没有 usage 时保留 `missing`。错误统计的 `upstream_error` 仅包含明确的原生 HTTP 或协议错误。

从旧版本升级时，发布器在 broker 确认加密后的新快照后，将 `relay.config` 调整为 `compact,delete`，时间/字节保留均为 `-1`，再将分区可读起点推进到最新安全快照。失败后重试，保留一份可供冷启动读取的完整快照。全新数据库沿用单分区 compact 配置。
