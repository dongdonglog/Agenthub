# 联网搜索与代理

默认关闭。启用后，在后台「互联网搜索」输入公开关键词，或在飞书、钉钉给机器人发送单独一条文字。

```text
/search Kubernetes Pod Pending
联网搜索：Kubernetes 调度事件 FailedScheduling
```

聊天沿用原有白名单和群聊提及要求。请勿附带引用、附件或内部信息。仅发送公开关键词，尤其要避免客户名、日志、密钥、个人标识和内部域名。系统会拒绝部分常见敏感格式，但无法识别所有业务信息。普通对话、个人回顾和案件诊断不会自动触发此搜索服务。

## 选一种接入方式

先按 [README](../README.md#快速开始) 配置应用与数据库。在部署端修改私有环境配置，重新创建相应容器后生效。后台「搜索服务与代理配置」可生成示例，不能修改服务器地址或读取凭据。以下命令面向从源码首次部署的环境。升级已有环境时先备份，保留旧镜像，并使用新的构建标签。

### 1. 随项目部署 SearXNG

适合没有现成搜索服务的团队。组合文件启用 SearXNG 并使用内部地址 `http://searxng:8080/search`，不向宿主机发布搜索端口。需要代理时，在 `.env` 中设置容器可达的代理地址。允许直接访问外网时可以留空。

```dotenv
SEARXNG_OUTBOUND_PROXY=http://proxy.example.org:3128
AGENTHUB_SEARCH_LIMIT=5
AGENTHUB_SEARCH_TIMEOUT_SECONDS=12
AGENTHUB_SEARCH_SUMMARIZE=true
```

```bash
export AGENTHUB_TAG=0.7.0-local
docker compose -f docker-compose.yml -f docker-compose.search.yml config --quiet
docker compose -f docker-compose.yml -f docker-compose.search.yml up -d --build
```

请求路径为 AgentHub → 内网 SearXNG → 可选代理 → 搜索引擎。页面的「应用直连 SearXNG」描述第一段。组合文件将代理放在第二段，优先用 `SEARXNG_OUTBOUND_PROXY`，为空时使用 `AGENTHUB_SEARCH_PROXY`。随附服务支持带端口的 `http://`、`https://`、`socks5://` 地址。容器里的 `127.0.0.1` 指向容器自身。若代理只监听宿主机回环地址，先提供受限的容器网络入口。

[设置模板](../deploy/searxng/settings.yml) 启用了 JSON，按需调整引擎。启动时 [脚本](../deploy/searxng/start.py) 将临时配置写到内存文件系统。不同网络可访问的引擎有差异，某个引擎被限流时其余引擎仍可能返回结果。仅让可信容器加入该网络，勿将搜索端口公开。

### 2. 接入已有 SearXNG

仅使用基础 `docker-compose.yml`。确认现有服务允许 [JSON 格式的搜索请求](https://docs.searxng.org/dev/search_api.html)，填写完整搜索路径，不含账号、查询参数或片段。

```dotenv
AGENTHUB_SEARCH_PROVIDER=searxng
AGENTHUB_SEARCH_ENDPOINT=https://search.example.org/search
```

若 AgentHub 访问该地址需要代理，可设置 `AGENTHUB_SEARCH_PROXY`。已有 SearXNG 到各搜索引擎的出网策略由该服务的维护者配置。

### 3. 直接接入 Brave Search API

仅使用基础 `docker-compose.yml`。在部署端单独注入 `AGENTHUB_SEARCH_API_KEY`，先确认服务额度和费用。客户端使用 [Brave Web Search](https://api-dashboard.search.brave.com/app/documentation/web-search/get-started) 的固定 HTTPS 地址。以下示例让应用通过代理请求该服务。

```dotenv
AGENTHUB_SEARCH_PROVIDER=brave
AGENTHUB_SEARCH_PROXY=http://proxy.example.org:3128
```

以上第 2、3 种方式使用 `AGENTHUB_TAG=0.7.0-local docker compose up -d --build` 启动。应用专用代理支持 HTTP、HTTPS、SOCKS5 和 SOCKS5H，地址须带端口。留空时直连，不沿用进程的系统代理。设置代理后，连接失败会报错。应用不会自动改走直连，飞书、钉钉、模型和内网工具仍使用各自的网络配置。

## 验证与限制

1. 打开 `/admin/#/search`，核对提供方、是否可生成摘要和应用到搜索服务的连接方式。先关闭摘要，搜索公开关键词，检查结果和链接。查看状态只读取配置，不会发起外网请求。
2. 启动时已配置模型且 `AGENTHUB_SEARCH_SUMMARIZE=true` 时，勾选「AI 摘要与出处」再试。模型只收到关键词、标题和摘录，最多返回三条带编号的判断。点击编号可以核对原文。程序验证引用编号是否存在，事实仍需核实。没有有效摘要时保留原始结果。聊天命令按服务器配置决定是否摘要。
3. 若使用代理，在代理端按时间核查搜索服务的出站连接。可在独立测试环境使用不可达的代理地址，确认请求失败。仅靠结果数量无法判断代理是否生效。
4. 启用后台鉴权后，查看状态允许只读角色，执行搜索需要 operator 或 admin。API 为 `GET /admin/api/v1/search` 和同一路径的 `POST`。后者要求头 `X-Requested-With: agenthub` 和 JSON 请求体 `{"query":"Kubernetes Pod Pending","summary":true}`，详见 [OpenAPI](openapi.yaml)。生产请限制管理面访问。

| 限制 | 行为 |
|---|---|
| 关键词 | 1–200 个字符，单行。服务端不抓取结果中的网页，不跟随搜索提供方重定向。 |
| 结果 | `AGENTHUB_SEARCH_LIMIT` 默认 5，范围 1–10。过滤异常链接、清理标签并按 URL 去重。 |
| 耗时 | `AGENTHUB_SEARCH_TIMEOUT_SECONDS` 默认 12，范围 1–60。可选摘要另有 35 秒上限，每个实例最多同时处理 4 次搜索。 |
| 数据 | 后台每次仅提交当前关键词。聊天搜索与回复按原有业务消息策略保存，不进入个人回顾。搜索服务、代理和模型的日志与保留策略由部署方核查。 |

也可在 `config.yaml` 的 `search` 下设置 `provider`、`endpoint`、`api_key`、`proxy`、`limit`、`timeout_seconds` 和 `summarize`。非空环境变量优先。随附 Compose 的 `SEARXNG_OUTBOUND_PROXY` 仅供 SearXNG 启动脚本读取。

## 排障和关闭

- **403**　检查后台权限、请求头和上游授权。自行部署 SearXNG 时检查 `search.formats` 是否包含 `json`。
- **429**　检查并发与上游额度，稍后再试。
- **502**　核对搜索路径、容器 DNS、代理可达性和上游返回格式。全部引擎失败时也会提示服务不可用。不要将完整的环境配置、请求 URL 或代理日志公开。
- **503**　核对提供方是否开启、Compose 组合文件是否生效。
- **关闭**　恢复基础 Compose 配置，设置 `AGENTHUB_SEARCH_PROVIDER=off` 并重新创建应用。使用随附服务时还需停止可选的 `searxng` 容器。搜索本身没有数据库迁移，可切回原应用镜像并保留数据卷。
