# AgentHub

**面向技术团队的开源 AI 助手，支持飞书和钉钉。**

AgentHub 将私聊中有价值的问答整理成可追溯的个人知识。需要公开资料时，可以主动发起联网搜索，按引用核对原文。团队值班仍可通过 [pi](https://github.com/earendil-works/pi) 查指标、日志、链路和 K8s，生成带证据的报告，变更经过人工审批。

[![CI](https://github.com/dongdonglog/Agenthub/actions/workflows/ci.yml/badge.svg)](https://github.com/dongdonglog/Agenthub/actions/workflows/ci.yml)
[![Release](https://github.com/dongdonglog/Agenthub/actions/workflows/release.yml/badge.svg)](https://github.com/dongdonglog/Agenthub/actions/workflows/release.yml)
[![Image](https://img.shields.io/badge/image-donglog%2Fagenthub-2496ED?logo=docker)](https://hub.docker.com/r/donglog/agenthub)
[![Go](https://img.shields.io/badge/go-1.23-00ADD8?logo=go)](https://go.dev)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

> AgentHub is a self-hosted AI assistant for engineering teams on Feishu and DingTalk.
> It connects private learning notes, opt-in web search and evidence-backed incident handling.

![个人回顾与判断依据](docs/images/admin-learning.png)

> v0.7.0 开发版首页，使用虚构问答演示两类排队原因。

## 它解决什么

同样是任务排队，可能卡在工作流的资源池，也可能卡在节点调度。AI 将多次问答中的不同条件和依据放在一起，帮助提问者判断下一次从哪里查起。每条判断都可以回到原始经验，后续问题可以补充同一主题。

遇到需要团队处置的告警时，值班人员通常需要跨系统取证。

- 去 Prometheus 查影响面；
- 去 Loki 查错误；
- 去 Tempo 查链路；
- 去 K8s 查 Pod；
- 最后还要写一段能交接的结论。

AgentHub 把这些动作收进一个案件：

```text
告警 → 案件 → 证据 → 诊断 → 处置报告 → 审批动作 → 飞书
```

### 它不是什么

- **不是 AIOps 平台**：不替代 Prometheus、Grafana、Loki、PagerDuty、ITSM；
- **不是无人运维**：默认只读，写操作必须审批；
- **不是通用 Agent 平台**：只做 SRE / 技术支持这一个垂直场景。

## 核心能力

| 能力 | 说明 |
|---|---|
| **个人回顾** | 本人自愿开启，按周查看、跨周归纳、对照来源、收藏和纠正 |
| **[互联网搜索](docs/search.md)** | 自建 SearXNG 或 Brave API，支持独立代理、带出处的可选 AI 摘要 |
| **告警接入** | Alertmanager、Grafana、通用 webhook、PagerDuty；统一事件模型、去重、恢复、按来源 token 与限流 |
| **pi 诊断** | skills、prompts、extensions、subagent、compaction；Prometheus/Loki/Tempo/K8s 通过 MCP 查证据 |
| **处置报告** | pi 通过 `submit_report` 提交结构化报告；Go 保存草稿，人补根因/验证后定稿、关闭、发飞书 |
| **审批动作** | pi 通过 `request_approval` 申请 K8s scale/restart；Go 校验并推审批卡片，批准后由受限执行器执行 |
| **案件闭环** | 告警聚合、时间线、SLA、交接、复盘、手动恢复；案件/报告支持时间筛选 |
| **MCP 工具网关** | 一个 `agenthub-ops-mcp` 聚合内置工具与外部 MCP；前缀、只读策略、allow/deny、审计、超时隔离 |
| **可治理** | 只读 guard、tool_result 脱敏、审批、admin/operator/view RBAC、审计、HA 选主、备份恢复 |

## 一次告警怎么走

1. Alertmanager 把告警推到 `POST /api/v1/alerts/alertmanager`；
2. AgentHub 归一化、去重、聚合告警并创建案件；
3. pi 带着案件上下文、SRE skill 和 MCP 工具启动；
4. pi 查 Prometheus/Loki/Tempo/K8s，输出诊断；
5. pi 调 `submit_report` 提交报告草稿；需要变更时调 `request_approval` 申请动作；
6. 人在案件页补根因、验证，定稿后关闭案件；动作申请经审批后才由受限执行器执行；
7. 报告可以下载 Markdown，也可以发回飞书群。

## 快速开始

前置：Docker 24+、Docker Compose v2、一个飞书企业自建应用。

```bash
git clone https://github.com/dongdonglog/Agenthub.git
cd Agenthub
cp .env.example .env
```

至少填：

```dotenv
AGENTHUB_CHANNEL=feishu
POSTGRES_PASSWORD=change-me
FEISHU_APP_ID=cli_xxx
FEISHU_APP_SECRET=xxx
FEISHU_BOT_OPEN_ID=ou_xxx
AGENTHUB_ADMIN_TOKEN=一段随机串
```

模型（供应商、地址、Key、线路）不在 `.env` 里配：启动后在管理台「模型」页添加，
保存到 `<数据目录>/settings.yaml` 并热更新；没有模型凭据时会退回回显模式。

启动：

```bash
AGENTHUB_TAG=0.7.0-local docker compose up -d --build
curl -s 127.0.0.1:8787/healthz
```

管理台默认只监听回环：

```text
http://127.0.0.1:8788/admin/
```

远端服务器用 SSH 隧道：

```bash
ssh -L 8788:127.0.0.1:8788 user@your-server
```

### 接入 AIOps

```dotenv
AGENTHUB_AIOPS_ENABLED=true
AGENTHUB_AIOPS_TOKEN=change-me
AGENTHUB_AIOPS_CHAT_ID=oc_xxx
AGENTHUB_PROMETHEUS_URL=http://prometheus:9090
AGENTHUB_LOKI_URL=http://loki:3100
```

Alertmanager webhook：

```text
http://<agenthub>:8787/api/v1/alerts/alertmanager
```

完整飞书配置见 [部署指南](docs/deploy.md)；环境变量见 [运维手册](docs/runbook.md)。

## 架构

```mermaid
flowchart LR
  U[飞书 / 钉钉] --> C[通道适配]
  A[Alertmanager / Grafana / PagerDuty] --> C
  C --> E[Engine<br/>去重 · 批次 · 会话代]
  E <--> DB[(PostgreSQL)]
  E --> R[pi 运行时]
  R --> G[MCP 工具网关]
  G --> OBS[Prometheus / Loki / Tempo / K8s]
  R --> MR[模型路由]
  R --> REP[submit_report]
  REP --> DB
  E --> O[Outbox / 投递]
  O --> U
  ADM[管理台 / API] --> E
```

关键不变量：

- 同一会话同时最多一个运行；
- 批次创建后输入冻结；
- 先落库再 ACK，投递使用幂等键；
- 卡片/表情投影失败不影响业务状态；
- `/reset` 递增会话代，旧代历史不进入提示词。

## 管理台

React + TypeScript + Vite，构建产物嵌入 Go 二进制；浅色/深色切换。

| 页面 | 内容 |
|---|---|
| 个人空间 | 首页为个人回顾，另有知识体系、我的收藏。通过本人私聊绑定后查看。 |
| 查找资料 | 互联网搜索、历史会话 |
| 团队运维 → 案件概览 | 原工作台统计、近期案件与等待人工列表 |
| 案件 | 状态/类型/时间/关键词筛选；告警聚合、诊断、证据、审批、报告 |
| 处置报告 | pi 自动草稿，人工定稿、下载、发飞书 |
| 系统 | 运行概览、会话、Skill、MCP、定时任务、审计、设置 |

![案件详情](docs/images/admin-case.png)

![处置报告](docs/images/admin-report.png)

### 个人回顾

私聊机器人发送 `/review on`。解决问题后，AI 从有用的文字问答中提炼适用条件、判断依据和下次检查步骤。相似问题可以对照原始问答，依据不足的经验留给本人核实。

- `/review week` 在私聊里直接阅读最近更新的判断和验证方法。AI 把相同机制合并成一条判断，列出来源编号，再比较不同原因。
- `/review show 编号` 查看最新判断和原始依据。
- `/review library` 查阅跨周积累的主题和判断原则。新问答补充已有主题，保留判断依据和来源编号。
- `/review bind` 获取一次性绑定码，在后台首页「个人回顾」绑定、收藏、纠正和导出。「设置 → 个人回顾」可调整提醒或暂停。
- 默认关闭。开启后每周五 17:00 按业务时区私聊发送，最多三个主题。没有新内容就跳过。发送 `/review off` 可关闭。

需要 PostgreSQL、已验证的飞书或钉钉通道和已配置的模型。详见[启用、成本与访问范围](docs/runbook.md#46-个人回顾)。

### 互联网搜索与代理

默认关闭。按[接入说明](docs/search.md)选择随项目部署的 SearXNG、已有 SearXNG 或 Brave Search API。可以专门为搜索设置出网代理。后台「互联网搜索」提供配置示例与结果预览。

在飞书或钉钉中发送 `/search Kubernetes Pod Pending` 或 `联网搜索：Kubernetes 调度事件`。只把本条命令的关键词交给搜索服务。启用 AI 摘要后，模型还会收到标题和摘录，引用编号指向原始链接。请勿搜索含有内部信息的内容。

## 扩展方式

AgentHub 的分工是：

> **pi 负责“想”和“写”，Go 负责“记住”和“送出去”。**

| 想加什么 | 放哪里 |
|---|---|
| 新 SOP、排查步骤、领域知识 | `pi-package/skills/<name>/SKILL.md` |
| 新输出格式 | `pi-package/prompts/<name>.md` |
| 新只读数据源 | 新增 MCP，挂到 `AGENTHUB_MCP_UPSTREAMS` |
| 安全 / 上下文钩子 | pi extension |
| 新告警源、案件字段、页面、权限 | Go / React |

详细规则见 [最佳实践](docs/best-practices.md)。

## 生产边界

当前开发版本 **`v0.7.0`**，适合内网或受控环境的小团队试用。生产发布以 GitHub Releases 为准。

- 默认只读，写操作审批；K8s 动作仅支持 allowlist 内的 scale/restart；
- 飞书/钉钉长连接由 PostgreSQL advisory lock 选主，单活入口；会话执行另有数据库租约，多实例不会重复跑同一会话；
- `AGENTHUB_ENV=production` 必须配置管理面令牌，否则拒绝启动；
- 钉钉回复依赖 `sessionWebhook`，卡片未接入；
- 没有多租户、SLO/错误预算、生产长跑/压测/灾备；
- 已跑通真实 Alertmanager + Prometheus/Loki + 真实模型的 20 条独立告警，但仍是合成事件，不等于 20 个生产事故。

## 不接飞书先看效果

不需要飞书应用、也不需要模型密钥：

```bash
./scripts/demo.sh                                        # 起一个本地实例
./scripts/verify.sh http://127.0.0.1:20901 http://127.0.0.1:20902   # 推一条告警
```

没有模型凭据时会自动改用回显执行器，链路照常跑通，管理台在
`http://127.0.0.1:20902/admin/`。

## 文档

- [中小企业产品规划（个人回顾、现有后台扩展与版本路线）](docs/work-and-learning.md)
- [最佳实践](docs/best-practices.md)
- [HTTP 接口（OpenAPI）](docs/openapi.yaml)
- [AIOps / 数字员工](docs/aiops.md)
- [工具链与 MCP 网关](docs/tools.md)
- [部署指南](docs/deploy.md)
- [架构设计](docs/architecture.md)
- [运维手册](docs/runbook.md)
- [飞书能力实测](docs/feishu-capabilities.md)
- [CHANGELOG](CHANGELOG.md)

## 开发

需要 Go 1.23+、Node 22+、Docker（集成测试可选）。

```bash
make web
go run ./cmd/agentd
go test ./...
cd web && npm test
```

数据库集成测试：

```bash
AGENTHUB_TEST_DATABASE_URL='postgres://postgres:agenthub@127.0.0.1:55433/agenthub_test?sslmode=disable' \
  go test -p 1 ./internal/core ./internal/store ./internal/learning ./internal/admin
```

## 贡献

欢迎 Issue 和 PR。提交前请跑 `gofmt`、`go test ./...`、`cd web && npm test`；不要提交密钥、业务技能或客户数据。详见 [CONTRIBUTING.md](CONTRIBUTING.md)。

安全问题请走私密渠道，见 [SECURITY.md](SECURITY.md)。

## License

[MIT](LICENSE) © 2026 dongdonglog

## 致谢

- [pi](https://github.com/earendil-works/pi)：agent 运行时；
- [AA](https://github.com/dongdonglog/aa)：同源的飞书/钉钉 agent 实践；
- [Lark OpenAPI SDK](https://github.com/larksuite/oapi-sdk-go)、[DingTalk Stream SDK](https://github.com/open-dingtalk/dingtalk-stream-sdk-go)。
