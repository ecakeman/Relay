# Relay 1.0 接口与事件契约

## 管理 HTTP

统一入口 `/api`，JSON 使用 snake_case，资源 ID 和事件 ID 为 UUID 字符串，时间用 RFC 3339 UTC。会话由 Java 写入 HttpOnly、SameSite cookie。登录或注册成功返回成员并建立会话。写操作提交数据库后返回。业务错误为 `{ "error": { "code": "...", "message": "..." } }`。列表使用 `page`（从 1 起）、`size`（默认 20，上限 100），返回 `{items,total,page,size}`，按创建时间降序，ID 用于稳定排序。启停、修改、撤销以及软删除均产生配置版本。

| 方法与路径 | 用途及请求体 | 成功响应 |
| --- | --- | --- |
| GET /health | Java 初始化就绪检查。引导事务提交前返回 503 | `{status}` |
| POST /auth/login | `{email,password}` | Member |
| POST /auth/register | `{email,password,invite_code}`。消费一个由管理员签发的邀请码并创建成员，初始显示名取规范化后的邮箱 | Member |
| POST /invitations | 管理员生成一个邀请码，请求体 `{}`。每个码限一次成功注册 | 201 `{id,code,created_at}`，明文仅此时返回 |
| GET /auth/me · POST /auth/logout | 当前会话、退出 | Member 或 204 |
| GET /members · PATCH /members/{id} | 团队目录。管理员可改 `{enabled}` | 分页 Member 或 Member |
| GET /keys · POST /keys · DELETE /keys/{id} | 当前用户的 Key。创建传 `{name}`。撤销后失效 | 分页 Key、`{id,name,prefix,enabled,created_at,token}` 或 204 |
| GET /pools · POST /pools · PATCH /pools/{id} · DELETE /pools/{id} | 站点配置 `{name,base_url,headers,enabled}`。管理员写 | 分页 Pool、Pool 或 204 |
| GET /accounts · POST /accounts · PATCH /accounts/{id} · DELETE /accounts/{id} | 列表可按 `pool_id,owner_id` 筛选。新增 `{pool_id,name,credential,max_concurrency,enabled}`，默认本人贡献。管理员可指定 `owner_id`。修改支持名称、并发、启停、凭证替换。本人或管理员写 | 分页 Account、Account 或 204 |
| GET /models · POST /models · PATCH /models/{id} · DELETE /models/{id} | 统一模型 `{name,enabled}`。管理员写 | 分页 Model、Model 或 204 |
| GET /mappings · POST /mappings · PATCH /mappings/{id} · DELETE /mappings/{id} | 按 `model_id,pool_id` 过滤；映射 `{model_id,pool_id,protocol,upstream_model,capabilities,enabled}`。管理员写 | 分页 Mapping、Mapping 或 204 |
| GET /config/status · POST /config/republish | 全员查看已保存版本和各实例 ACK。管理员重发新版本 | ConfigStatus |
| GET /runtime/summary · GET /runtime/history | 团队启用资源的状态分布、状态变化历史。历史可按 `resource_type,resource_id` 过滤并分页 | `{pools,accounts}`（按状态计数），或分页运行样本 |
| GET /requests · GET /requests/{request_id} | 团队请求列表与详情 | 分页 Request、Request（含 native） |
| GET /usage | 使用与请求相同的筛选范围，聚合全量匹配记录 | Usage |

Member 含 `id,name,email,role,enabled,created_at`，角色 `admin/member`。Key 列表仅含 `id,name,prefix,enabled,created_at`。Pool 含 `id,name,base_url,headers,enabled,created_at,config_version,runtime`。Account 含 `id,pool_id,owner_id,name,max_concurrency,enabled,created_at,config_version,runtime`。Model 含 `id,name,enabled,created_at,config_version`。Mapping 含 `id,pool_id,model_id,protocol,upstream_model,capabilities,enabled,created_at,config_version`。能力枚举 `stream,tools,stateful`；需流式、工具或引用续调时，Go 仅使用声明了对应能力的映射。`protocol` 枚举 `chat,responses,messages`，计数走 `messages`。`runtime` 可空，存在时含 `status,health,current_concurrency,cooldown_until,observed_at`，不适用的值允许为 null。运行状态枚举 `healthy,degraded,cooldown,unavailable,unknown`。

ConfigStatus 为 `{version,published_version,instances:[{instance_id,version,status,observed_at,error}]}`。`version` 是数据库当前全局版本，`published_version` 是已经得到 broker 确认的最高版本，实例 `version` 对应确认的配置版本，`status` 取 `applied` 或 `rejected`。列表为空或实例落后时 UI 显示待应用。

`/requests`、`/usage` 查询参数为 `member_id,model_id,pool_id,account_id,owner_id,status,from,to`（时间范围左闭右开）。Request 字段为 `request_id,member_id,key_id,model_id,model_name,pool_id,account_id,owner_id,protocol,operation,status,error_class,started_at,finished_at,latency_ms,http_status,upstream_status,upstream_request_id,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,usage_source,instance_id`。上游未返回的计量值为 null。四个名称 `member_name,pool_name,account_name,owner_name` 可为 null。详情另有 `native`。Usage 返回 `{requests,succeeded,upstream_errors,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,reported,estimated,missing,trend:[{day,requests,succeeded,upstream_errors}]}`；计数操作保留独立请求和估算来源，生成用量总计排除计数操作。估算不冒充上游报告。

## 模型 HTTP

`GET /v1/models` 返回 OpenAI 目录。三个生成端点是 `POST /v1/chat/completions`、`/v1/responses`、`/v1/messages`，计数为 `POST /v1/messages/count_tokens`。使用 `Authorization: Bearer <relay_key>` 或 Anthropic `x-api-key`，响应含 `X-Relay-Request-Id` 供后台检索。Go 将请求的 `model` 替换为映射的 `upstream_model`，拼接 Pool 的完整 Base URL（包括路径前缀，例如 `/v1`）和端点后缀。可用 `X-Relay-Session-Id` 指示成员内的软会话亲和。`previous_response_id` 强制校验成员及原账号。上游重定向不得携带凭证跟随。流式响应按原协议转发。

## Kafka

三个业务 topic 使用架构原名 `relay.config`、`relay.runtime-events`、`relay.config-ack`。所有消息 JSON，共有 `schema_version:1,event_id,kind`，事件类型尾随的 v1 由 schema_version 表达。时间 RFC 3339，配置版本 `version` 为全局递增 int64。`relay.config` 使用 key `snapshot`、单分区、compact，保留最新完整快照。每个 Go 实例独立消费并确认。`relay.runtime-events` 和 `relay.config-ack` 支持至少一次投递。

- **配置** `kind:"snapshot"`。另含 `version,created_at,change:{resource,id,operation}`，operation 为 `create,update,delete,republish,bootstrap` 之一。业务变更事务同时写全量快照进 Outbox。快照包含 `members:[{id,enabled}],keys:[{id,member_id,key_hash,enabled}],pools:[{id,name,base_url,headers,enabled}],accounts:[{id,pool_id,owner_id,name,secret_enc,max_concurrency,enabled}],models:[{id,name,enabled}],mappings:[{id,pool_id,model_id,upstream_model,protocol,capabilities,enabled}]`。完整替换会移除已删除资源。`key_hash` 是原始 Relay Key 的小写 SHA-256 hex。`secret_enc` 为标准 Base64，解码后依次为 12 字节随机 nonce、AES-256-GCM 密文和 16 字节 tag，无 AAD。`RELAY_MASTER_KEY` 为标准 Base64 编码的 32 字节共享密钥。
- **ACK** `kind:"config_ack"`，key 为 instance_id，包含 `instance_id,version,status,observed_at,error`。status 为 `applied/rejected`。旧版本不覆盖新版本。失败确认不冒充成功应用。
- **请求** `kind:"request_finished"`，key 为 request_id，包含 `instance_id,request_id,member_id,key_id,model_id,model_name,pool_id,account_id,owner_id,protocol,operation,status,error_class,started_at,finished_at,latency_ms,http_status,config_version,native`。`operation` 为 `generate/count_tokens`，`status` 为 `succeeded,upstream_error,cancelled,interrupted,rejected`，`http_status` 指下游实际或本地返回码。未派发的上游身份和状态可空。`native:{http_status,request_id,usage,error,finish_reason}` 均可缺失。`error` 保留经脱敏的原生错误对象（类型、码、可安全公开的信息），不传递请求体、对话、工具参数、认证头和凭证。`usage` 保留原始协议计量数据。Java 依协议归一化后按 event_id 和 request_id 分别去重。
- **运行采样** `kind:"resource_observed"`，key 为资源 ID，包含 `instance_id,resource_type,resource_id,status,health,current_concurrency,cooldown_until,observed_at`，资源类型 `pool/account`。Java 以时间判断样本新旧。只由 Go 计算路由健康，管理状态由 Java 单独维护。

OpenAI `prompt_tokens/input_tokens` 已包含缓存命中。Anthropic 输入总数为普通输入、缓存读取及缓存写入之和，流式累计字段按最后一次上报覆盖。`count_tokens` 的 `input_tokens` 来源为 `estimated`。上游没有 usage 时保留 `missing`。错误统计的 `upstream_error` 仅包含明确的原生 HTTP 或协议错误。
