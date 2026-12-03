# Relay

Relay 把团队成员贡献的公益 AI 站点账号接到同一个模型入口。成员用自己的 Relay Key 请求公开模型，后台记录实际使用的站点、账号、贡献者和上游用量。默认部署一个 Go 数据面、一个 Java 控制面和一个 Vue 控制台。

## 本地启动

在 Linux 或 WSL 的仓库根目录运行。需要 Docker、支持 Compose 的 Docker CLI 和 OpenSSL。

```sh
./scripts/relay up -d --build
./scripts/relay ps
```

控制台地址为 [http://127.0.0.1:18741](http://127.0.0.1:18741)。客户端可使用 `http://127.0.0.1:18741/v1`。`http://127.0.0.1:18742/v1` 直接连接 Go，适合要求长时间静默的流。使用 `curl http://127.0.0.1:18742/readyz` 可查看网关所用的配置版本。

首次运行会生成仅文件所有者可读的 `.env.relay-share`。管理员邮箱默认 `admin@relay.local`，初始登录密码取自其中的 `BOOTSTRAP_PASSWORD`。启动脚本显式读取该文件，方便和机器上的其他环境并存。数据库和凭证加密密钥在第一次启动时生成，重启时继续使用同一份文件。可配置项见 [.env.example](.env.example)。如本地构建网络无法连接默认 Go 模块源，可运行 `RELAY_GOPROXY=https://goproxy.cn,direct ./scripts/relay build gateway` 后再启动。

## 第一次调用

1. 管理员登录，在「成员与密钥」选择「生成邀请码」，将一次性邀请码交给新成员。
2. 新成员在首页选择「注册」，填写邮箱、密码和邀请码。提交成功后即进入控制台。
3. 管理员在「资源池」创建站点，填写含版本路径的上游 Base URL，例如 `https://example.org/v1`。在「模型目录」添加团队模型及站点映射，选择该站点支持的原生协议与能力。
4. 成员可以在资源池内贡献自己的上游账号。一个实际上游账号作为一份共享容量。团队至少有一个可用账号和兼容的模型映射，就能接收模型请求。
5. 在「成员与密钥」创建个人 Relay Key。创建响应只显示一次完整值。总览中的网关 ACK 追上已保存版本后，用该 Key 访问模型目录。

```sh
read -rs -p 'Relay Key: ' RELAY_KEY; printf '\n'
curl -fsS http://127.0.0.1:18741/v1/models -H "Authorization: Bearer $RELAY_KEY"
unset RELAY_KEY
```

在 Magpie 内添加一个远程 Provider，Base URL、Relay Key 和统一模型名与上述配置一致。OpenAI Responses、Chat Completions 和 Anthropic Messages 使用各自的原生入口。成员可以在「请求记录」用响应头 `X-Relay-Request-Id` 核对调用者、贡献者、原生结果以及各类 Token。

## 项目入口

| 位置 | 内容 |
| --- | --- |
| [架构与技术决策](docs/architecture.md) | 数据所有权、加权路由、并发租约、原生协议、持久化和恢复 |
| [HTTP 与 Kafka 契约](contracts/relay.md) | 管理与模型端点、分页和权限、事件字段与用量口径 |
| [数据库初始化](platform/src/main/resources/db/migration/) | Flyway 迁移、业务关系、索引和版本记录 |
| [验证与实施报告](docs/verification.md) | 实际运行结果、复跑方法与验证边界 |
| [gateway](gateway) · [platform](platform) · [frontend](frontend) | Go、Java、Vue 的实现及模块测试 |

```sh
./scripts/relay logs --tail 80 gateway platform
./scripts/relay stop
./scripts/relay start
```

默认 Compose 项目为 `relay-share`，只通过显式命令启动。主机或 Docker 重启后用 `./scripts/relay up -d` 手动恢复服务。`./scripts/relay down` 移除容器，命名卷仍保留。数据库、Redis、Kafka 和网关本地待发队列均有独立卷。重建时需要同时保留 `.env.relay-share` 与这些卷。
