# 工具链

镜像在 Node 22 + pi 1.4.0 基础上内置常用 CLI，Agent 通过 `bash` 直接调用；不需要额外安装。

## 文件与文本

| 工具 | 用途 |
|---|---|
| `rg` | 快速内容搜索 |
| `fd` / `fdfind` | 快速文件查找 |
| `tree` | 目录树 |
| `file` | 文件类型识别 |
| `less` | 分页查看 |
| `xxd` | 十六进制查看 |
| `jq` / `yq` | JSON / YAML 处理 |
| `zip` / `unzip` | 压缩与解压 |
| `sqlite3` | 本地 SQLite 查询 |

## 开发与协作

| 工具 | 用途 |
|---|---|
| `git` / `git-lfs` | 版本控制与大文件 |
| `gh` | GitHub CLI |
| `glab` | GitLab CLI（1.128.0） |
| `openssh-client` | SSH 远程执行 |
| `curl` / `wget` | HTTP 请求 |
| `node` / `npm` / `npx` | Node 工具链 |
| `python3` / `pip3` | Python 工具链 |

pi 自身暴露的工具为：

```text
read,bash,edit,write,grep,find,ls,tool_search
```

其中 `edit` / `write` 直接修改工作区文件，`bash` 可调用上面的 CLI；MCP 工具通过管理台配置。

## 认证与可写目录

容器根文件系统只读，`/data` 是可写卷，工具配置已经指向该卷：

| 变量 | 默认 | 用途 |
|---|---|---|
| `HOME` | `/data/home` | 通用用户配置 |
| `GH_CONFIG_DIR` | `/data/gh` | `gh auth login` |
| `GLAB_CONFIG_DIR` | `/data/glab` | `glab auth login` |
| `XDG_CONFIG_HOME` | `/data/home/.config` | 其他 CLI 配置 |
| `GIT_CONFIG_GLOBAL` | `/data/home/.gitconfig` | Git 全局配置 |

示例：

```bash
docker exec -it agenthub-app-1 gh auth login
docker exec -it agenthub-app-1 glab auth login --hostname gitlab.example.com
```

SSH 密钥放在 `/data/home/.ssh`，不要把宿主机个人 `~/.ssh` 整体挂进容器；生产环境应使用专用只读密钥卷。

## 安全边界

- 容器以 `node` 非 root 运行，根文件系统只读，`/data` 与 `/tmp` 可写；
- 不挂载 Docker socket、业务仓库或宿主机个人配置目录；
- `bash` 能访问容器网络；需要出站白名单时由部署层网络策略限制；
- 工具会继承容器环境变量，接入凭据应只放容器环境或 `/data` 卷，不要写入技能/日志。

## 扩展方式

- 新增领域 SOP/知识：在 `pi-package/skills/<name>/SKILL.md` 增加 skill，pi 自动发现，不需要改 Go；
- 新增只读数据源：优先加 MCP server，并通过 `AGENTHUB_MCP_UPSTREAMS` 挂到工具网关；
- 新增固定输出格式：加 `pi-package/prompts/<name>.md`；
- 新增安全/上下文钩子：加 pi extension；
- 只有新的告警来源、案件字段、权限或 UI 才需要改 Go/React。

## MCP 工具网关

`agenthub-ops-mcp` 是统一工具网关，不是每个数据源一个 server：

- 内置 Prometheus/Loki/Tempo/K8s 工具；
- 通过 `AGENTHUB_MCP_UPSTREAMS` 聚合上游 MCP server；
- 工具名自动加前缀（如 `datadog__query_metrics`），避免冲突；
- `read_only=false` 的上游默认跳过，只有 `AGENTHUB_MCP_ALLOW_WRITE=true` 才装载；
- 单个上游启动失败不影响内置工具。已接入的上游返回 JSON-RPC 错误时，网关保留连接并返回本次错误。请先检查参数、权限和所选集群。
- 单次请求超过 15 秒、管道断开或读写失败时，网关回收对应子进程。下一次调用该上游时重新握手和读取工具列表。失败的请求不会自动重发，其他上游沿用原连接。
- `AGENTHUB_MCP_UPSTREAMS_FILE` 可从文件读取上游配置，避免凭据长期在环境变量；
- `AGENTHUB_MCP_TOOL_ALLOW` / `AGENTHUB_MCP_TOOL_DENY` 在工具发现和调用时都生效，重连后沿用相同策略。
- `AGENTHUB_MCP_AUDIT_FILE` 写 JSONL 审计（工具、耗时、错误，不记录参数）。

```bash
AGENTHUB_MCP_UPSTREAMS='[{"name":"demo","command":"npx","args":["-y","@demo/mcp"],"prefix":"demo","read_only":true}]' \
  /app/agenthub-ops-mcp
```

排查持续不可用时，先按上游查审计里的第一条错误，再在同一条 stdio 连接中用已知有效的小查询验证恢复。可用 `go test -race ./cmd/agenthub-ops-mcp -count=3` 离线验证参数错误、超时、进程退出、重连失败与请求不重放。容器停止会中断整个 stdio 连接，容器恢复后需要客户端重新连接网关。

## 推荐 MCP

常用 MCP 配方（filesystem、playwright、fetch、brave-search、github、gitlab、postgres、memory）见
[`examples/mcp/README.md`](../examples/mcp/README.md)。

这些服务默认不启用：MCP 会扩大工具与网络边界，必须由部署方按需配置凭据并逐项验证。
