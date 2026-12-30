# Changelog

格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)；
版本号遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/)。

## [Unreleased]

- v0.7.0 开发版将个人回顾设为后台首页，增加知识体系、收藏、互联网搜索一级入口。原工作台移至「团队运维 → 案件概览」。保留旧的回顾链接。
- 新增显式联网搜索。支持自建 SearXNG、Brave API、独立代理、带出处的可选 AI 摘要和飞书、钉钉搜索命令。默认关闭，详见[配置及验证](docs/search.md)。
- MCP 上游连接中断后可重连，不重放结果不明的工具调用，并应用工具访问策略。

- v0.6.4 支持个人知识跨周归纳。新问答补充已有主题，飞书直接阅读判断与验证思路。后台在个人回顾中增加知识体系。启动执行迁移 0044。

### Added

- **v0.6 个人回顾**。本人开启后从重要私聊提炼经验，每周最多回顾三个主题，支持相似问题对照、查看来源、收藏、纠正和删除。复用历史会话、会话详情和设置，保留现有后台导航与首页。新增迁移 `0042` 与个人回顾 API，详见[操作手册](docs/runbook.md#46-个人回顾)。

- **管理台分页支持直接跳页，长文本支持展开/收起**。分页控件原来只有上一页/下一页，
  页数多时翻起来很累；并新增 `Collapsible` 组件——超过 320 字或 8 行的内容默认折叠，
  显示「展开全文（共 N 字）」。已用于会话消息、历史消息、案件摘要与时间线、在线试跑输出；
  短内容不折叠，避免制造多余点击。

- **管理台测试接口支持带附件**。此前 `/admin/api/v1/test` 只收纯文本，出问题只能等真实用户发消息才能复现。现在可以传容器内已存在的文件路径（≤10MB），
  用当初失败的那张图直接做回归。实测用一张真实截图连续跑三轮：30.2s / 27.0s / 79.5s 全部成功，
  其中 79.5s 那一轮正好落在旧代码 90s 腰斩的边缘，可见此前的截断不是偶发。

- **接入飞书 25 个官方技能，pi 现在能读飞书文档/多维表格/群成员/任务**。镜像内安装
  `@larksuite/cli`，构建时把 CLI 内建的 25 个 `lark-*` 技能导出到
  `pi-package/skills-lark`（不在仓库里存副本，换 CLI 版本重新导出即可），启动时
  **合并进管理台读取的技能目录**（只补缺失项，不覆盖管理台改过的版本），因此页面上
  能看见、也能按 Profile 裁剪。启动时还用 `FEISHU_APP_ID/APP_SECRET` 自动初始化
  `$HOME/.lark-cli/config.json`，凭据经 stdin 传入不出现在进程列表；没装 CLI 或
  没配凭据时静默跳过，不阻断启动。实测页面可见 50 个技能（25 运维 + 25 飞书），
  pi 能列出全部 lark 技能并读到「QMNN业务群」。
- **lark-cli 写权限护栏**：只有文档（doc/docs/wiki/markdown）与任务（task）域允许写，
  其余域一律只读。原因是 lark-cli 能直接发消息、改多维表格、建群，而 AgentHub 的约定是
  写操作走 `request_approval` 审批通路；若放任 CLI 写入，审批与审计就形同虚设。
  护栏替换 `/usr/local/bin/lark-cli`，真实二进制放在 `lark-cli-real`。实测 pi 尝试在群里
  发消息被拦截且未产生任何消息。**注意**：这是策略层拦截，不是权限边界——真正的边界是
  飞书应用开通的 scope，两者应同时收紧。

### Changed

- **删除 v1 单供应商模型配置的整条迁移兜底**。`settings.yaml`（v2）已是唯一配置来源，
  v1 的 `AGENTHUB_AGENT_{PROVIDER,BASE_URL,API_KEY,MODEL,FALLBACK_MODEL,VISION_MODEL}`、
  `store.ModelSettingsStore`、`modelcfg.Legacy()` 一并移除，启动时不再尝试「没有 providers
  就把旧配置转成 v2」。没有可用 provider 时执行器仍退回回显模式（本地冒烟/CI 用），
  管理台概览与设置页也不再有任何回退分支——它们只反映 `settings.yaml` 的真实内容。
  `README`、`docs/deploy.md`、`docs/runbook.md`、`.env.example` 同步改为「模型在管理台配置」。

- **清理已失效的单供应商模型配置**。`AGENTHUB_AGENT_{PROVIDER,BASE_URL,API_KEY,MODEL,FALLBACK_MODEL,VISION_MODEL}`
  在 `settings.yaml`（v2）存在时完全不被读取，只作为「没有 providers」时的 v1 迁移兜底；
  留着会让管理台显示过期信息（实测显示 `deepseek` / `172.30.0.1:3050`，真实流量走 `xiaomu`）。
  `.env.example` 里已注释并标注「仅 v1 迁移兜底」，`docs/runbook.md` 同步说明；
  `/admin/api/v1/settings` 也改用与概览页同源的 `modelView()`，不再有第二个接口读旧字段。

- **模型全部切到小木（xiaomuai.cn）单一供应商**。
  `main` 线路 `primary=xiaomu/deepseek-flash`、`fallback=xiaomu/gpt-6.2-sol`；
  `vision` 也走 `xiaomu/gpt-6.2-sol`（实测支持识图）。自有网关不再参与路由。
  选型依据（均为实测）：小木的 `/v1/models` 会列出实际不可用的模型——
  `deepseek-v4.1-flash` 被上游拒绝（`supported names are deepseek-flash,
  deepseek-v4-pro`）、`deepseek-v4-flash` 只是 `deepseek-flash` 的别名，
  MiniMax 全系余额不足或已下线。因此主力取真实可用的 `deepseek-flash`，
  备选与视觉用 `gpt-6.2-sol`（文本 / 工具 / 识图三项均验证通过）。
  **注意**：现在没有跨供应商兜底，小木整体不可用时无退路；
  配置在运行时 `settings.yaml`（密钥 0600、不入库）。

- **主力模型换成 MiniMax M4，`deepseek-v4.1-flash` 退为 fallback**。
  `main` 线路候选 `primary=minimax/minimax-m4`（原 `deepseek-v4.1-flash`）、
  `fallback=deepseek/deepseek-v4.1-flash`（原 `deepseek-v4-pro`）。选型依据：
  flash 是推理模型，每个回合都先吐 `reasoning_content` 再回答，一次只发两个
  `tool_search` 的首回合就烧掉 2,248 输出 token；而耗时几乎等于
  `输出 token ÷ 70~90 tok/s`（48 小时内实测 347s/17,403、604s/43,598、496s/46,454），
  因此推理开销直接把运行推向超时。M4 同样带推理但显著更省，且实测能正常发出
  `tool_calls`、能识图（`main` 线路无视觉候选时按既有逻辑回落 `vision`）。
  该改动保存在运行时 `settings.yaml`（管理台可热更新，不入库），
  新环境下若需保持一致请按此调整候选顺序。

### Fixed

- 修复同一会话中后续助手回复因空外部编号而未写入历史的问题。新回复按运行编号去重，保留输入批次的会话代。已有缺失记录不自动回填。

- **聊天里更新内置技能（如 `tech-support`）失败，重启后仍像旧版本**。`pi-package/skills` 里的内置技能原来只作为 `--skill` 目录传给 pi，不在共享技能库里，`skill` MCP 的 `skill_read/skill_save` 找不到它；且该聊天/发送者不在技能更新白名单，更新稿只落在 `submit/`。现在启动时把内置技能以只补缺失项的方式合并进 `<data>/pi/agent/skills`（与管理台技能同一套持久化与版本管理），并从 pi 的额外 `--skill` 移除；同时把 `tech-support` 的新规则（RoboDog DOG 单号、DataHub 详情、评论与标签、`Affects Version/s` 测试大包）落到仓库并重新部署。已在技能更新白名单的版本仍由管理台修改优先。

- **管理台会话详情只显示最近 100 条消息**。消息原本已经完整写入 PostgreSQL，但会话详情的 API 从内存读取，而内存按会话保留 100 条，超出部分不会显示，导致误以为「后台不记录了」。现在详情页优先从数据库读取当前会话代的完整消息（上限提高到 1000 条），内存副本只作为无数据库时的兜底。

- **重启后会话「直接死了」十几分钟**。运行被 kill（重启/崩溃）后，它持有的会话执行租约
  不会自己消失，要等 TTL 过期；期间该会话的新消息只能排队，用户看到的就是「发了没反应」。
  实测：16:29 部署重启打断了一个运行，16:34 的消息一直 queued 到租约 08:47 过期。
  现在回收死运行（心跳超时 1 分钟）时会**一并清除该会话的租约**（同会话仍有活运行则跳过），
  并把 `leaseTTL` 从 15 分钟降到 3 分钟作为兜底（持有者每 10s 续租，不影响长任务）。
  新增断言：死运行的租约被清、活运行的租约保留。

- **管理台多处列表没有分页，页面被撑得很长**。后端多数接口本就支持 `page/size`，
  但前端要么写死 `page=1&size=100`、要么完全不传，用户看不到也翻不到后面的数据：
  - Skill（实测 50 条一页全渲染）、MCP、处置报告、定时任务补上分页控件；
  - Skill 的「可关联/已停用/已归档」筛选原先是在**当前页**上过滤，一分页就会漏数据，
    改为后端按 `status` 过滤后再切页；
  - 会话详情（最多 100 条消息、200 条运行）与案件时间线（最多 300 条）改为客户端分页，
    每页 20 条；
  - 处置报告与定时任务接口新增 `page/size` 返回字段，与其它列表保持一致。

- **管理台首页显示的模型信息与实际生效配置不一致**。首页读的是旧 v1 字段
  `cfg.Agent.{Provider,Model,BaseURL}`，而 `settings.yaml` 的 v2 路由才是实际生效的配置；
  旧字段只用于「没有 providers 时的迁移兜底」，切到 v2 后仍留在 `.env` 里，
  于是首页一直显示 `deepseek/deepseek-v4.1-flash`、`http://172.30.0.1:3050/v1`，
  而真实流量走 `xiaomu`。现在 `/admin/api/v1/overview` 的 `model` 由 v2 配置推导，
  并新增 `source`（v2/legacy）与 `routes`（每条线路的候选），首页同时展示各线路。

- **会话执行租约误删导致运行被中止，并误报为「收到停止指令」**。租约 owner 原先是进程级，
  于是 `TryAcquire` 的 `owner = EXCLUDED.owner` 对同进程恒成立（新运行直接接管旧租约）；
  紧接着旧运行的 `defer` 释放（`DELETE ... WHERE owner = 我`）把新租约一起删掉。
  新运行 10 秒后首次续租发现行没了，被判「租约丢失」而主动中止——线上表现为
  「pi 运行被中止：收到停止指令（已执行 4 次工具调用）」，但飞书里根本没人点停止。
  现在 owner 为 `进程 token + "#" + 每次运行 token`，释放与续租只能命中自己的租约；
  同时把「租约丢失」记进 `Engine.stopReason`，中止文案不再冒充用户操作。
  新增 `TestConversationLeaseIsPerOwner` 钉住「旧 owner 无法影响新租约」。

- **流式代理补齐「块间空闲超时 / 提交后信令 / 候选退避」**（参照 LiteLLM 的
  `stream_timeout`、Envoy 的 `idle_timeout` 语义）。这三项此前缺失，导致两个后果：
  上游吐完首块后卡死会让客户端干等 `totalTimeout`（10 分钟）；而流被截断时客户端
  只看到「没有 finish_reason 的流」，只能报含糊的 error。现在：
  - **块间空闲看门狗**：每收到一块重置计时，超过
    `AGENTHUB_MODEL_STREAM_IDLE_TIMEOUT_SECONDS`（默认 120s）判定上游失速；
  - **提交响应后不再换候选**（响应头已发出，换候选会破坏协议），改为补发一帧
    `upstream_stream_error` 与 `[DONE]`，让调用方拿到明确原因；
  - **候选间退避**：按 `retry.backoff_ms` 等待后再试下一家，避免瞬时放大压力。

- **流式响应不再被首字节超时腰斩（含图请求报 `pi 运行失败: error` 的根因）**。
  `tryStream` 把 `firstByteTimeout`（90s）套在**整个请求**上，等于给流式响应设了硬上限：
  推理模型带图 + 28 个工具 + 长上下文时总耗时经常超过 90s，流被截断，pi 收到
  「Stream ended without finish_reason」后报 `pi 运行失败: error`。线上四条失败记录
  的 `durationMs` 稳定在 90,0xx 就是铁证。现在首字节用独立看门狗（`firstByteTimeout`，
  默认放宽到 300s，可用 `AGENTHUB_MODEL_FIRST_BYTE_TIMEOUT_SECONDS` 覆盖），
  **首字节到达后立即撤掉该限制**，整段流只受 `totalTimeout`（10min）约束。
  实测：把首字节时限压到 2s，一段 9.5s 的流仍能完整跑完（旧实现会在 2s 处截断）。
  同时修正超时与取消的分类——只有外层上下文取消才算客户端取消，首字节超时仍计入熔断。

- **用户点「停止」不再被当成模型故障**。`tryStream` 里只要 `client.Do` 失败就调
  `circuit.failure`，其中包含请求方主动取消（`context canceled`）。于是用户点几次停止
  就把候选打进熔断冷却，之后同类请求全部立刻失败并报 `候选处于熔断冷却中`，
  在 pi 侧表现为「pi 运行失败: error」。线上 `route=vision` 就是这样被误熔断的，
  带图请求接连失败。现在流式与非流式两条路径都会区分客户端取消：只记 `canceled`
  指标，不计入熔断。

- **护栏放行多维表格写入（策略层），但飞书侧仍需单独授权**。此前白名单只有文档与
  任务域，`base` 一概被拦，表现是「给了多维表格链接也写不进去」。现在把 `base`/`bitable`
  加入可写白名单（发消息、建群、改日历仍然只读）。
  **注意**：策略放行不等于能写——实测飞书仍返回 `99991672`，缺
  `base:record:read` / `base:record:create` / `base:record:update` /
  `base:record:delete`，需在开发者后台补 scope 并重新发布应用。
  排查时先看错误码：护栏拦截是我们自己的文案（`[agentHub] 已阻断…`），
  `99991672` 才是飞书侧缺权限。

- **卡片正文超限不再被当成故障无限重试**。结果超过卡片上限（3000 字）时，
  presenter 会把卡片改写成「结果较长，完整内容见下一条消息」并返回错误，让引擎
  改用文本投递——这是**预期的降级**。但引擎把它当成普通失败，`card_closed` 一直保持
  false，巡检每 20 秒重试一次：线上同一张卡片累计重试 **26,433 次**（从 12-03 起持续
  六天），每次都可能补发一条消息。现在：
  - 新增 `core.ErrCardBodyTooLong` 哨兵，引擎据此把卡片记为已收尾（正文照常文本投递）；
  - 巡检遇到该错误直接标记收尾，不再计入重试；
  - 放弃重试（`maxCardCloseAttempts`）时也落终态，避免每轮重新计数。

- **不再把已投递的报告再发一遍**。`SweepUnclosedCards` 在卡片连续改失败时会补发一条
  文本，而补发正文取的是 `run.Output`——对**已经完成并成功投递**的运行，这就等于把整篇
  报告作为新消息重发一次（实测一条 4,263 字的巡检分析被重复投递）。现在只有「结果尚未
  送出」才补全文，已投递过则只发一句带 run ID 的定位提示。终态投递不在内存里
  （`Restore` 只加载 pending），所以判定改为查库。

- **管理台不再隐藏私聊会话**。飞书事件不带群名/用户名，而会话列表此前把「没有展示名」
  当作内部会话过滤掉，于是真实用户的私聊在默认列表里消失——用户侧就是「我明明在私聊，
  页面上看不到这个人」。另外 `ChatKind` 只存在内存里，重启后群聊/私聊一律退化成
  `unknown`；`SaveIdentity` 也从没有调用者。现在：
  - `message_state` 新增 `chat_kind` 列（迁移 0040），随消息落库并在恢复时读回；
  - `Submit` 把 `chat.kind` 写进消息，并在有名字时持久化展示名；
  - 只有 `cron:` 前缀的会话才算内部会话；
  - 启动时对历史会话回填类型（`ChatInfo` 同时修正为读 `chat_mode`，此前读
    `chat_type` 得到空值）。

- **群聊/私聊会话不再跨天累积上下文（同定时任务，按天换代）**。pi 会话文件是跨天追加的，
  一个用了三天的会话涨到 **108,800 token**：用户每问一句都先付这份历史，模型在 10 万级
  上下文上思考，单轮输出 1,000+ token，最终 604 秒撞上超时——而 Go 侧记录的 `input_tokens`
  只有几百，问题被统计口径掩盖了很久。现在 `Engine.Submit` 在会话跨天时自动换代
  （`lastActive` 按业务时区切天），既切 pi 会话文件也切 Go 侧 `history`（本就按代过滤）。
  同一天内的追问保持同一代；`/reset`、`/stop`、`RunOwner` 依赖的会话键保持不变。
  新增 `AGENTHUB_BUSINESS_TIMEZONE`（默认 `Asia/Shanghai`），否则容器 UTC 会把北京时间
  早上 8 点前的消息算作「昨天」。重启后从已恢复消息的时间重建 `lastActive`。
- **pi 的自动压缩阈值改为 70,400 token（原 111,616）**。pi 的条件是
  `contextTokens > contextWindow - reserveTokens`，默认 `reserveTokens=16384` 配 128000 窗口
  意味着要涨到 111,616 才压缩，而实测运行停在 10~11 万——几乎每次都在满窗上下边上跑。
  现在 `PrepareAgentDir` 生成 `<agent-dir>/settings.json` 把预留提到窗口的 45%
  （`CompactionReserveTokens` 可覆盖），压缩后上下文从 29,696 起算而非 10 万。
- **「排查节奏」提示词改为「敢下结论」**：超时的真实形态是**反复自我推翻**（一次 604 秒的
  运行里 560 秒在模型思考，40 次工具调用反复查同一个 ConfigMap 7 次、scheduler 日志 8 次，
  最后停在「Hmm wait… So there are two sets?」并以超时告终，没有任何结论）。现在明确：
  同一查询不许重复；两次无新信息即下结论；「我还不确定」是合法且被鼓励的输出；
  不要反复推翻自己（除非出现直接反证）；消耗约 1/2 时间预算就交付。
- **飞书图片消息修复：拖进输入框发的图现在能收到**。飞书把拖拽/粘贴进输入框的图片
  放进富文本 `post` 消息的 `img` 标签，而 `parsePost` 此前只认 `text`/`a`/`at`，
  图片既不生成占位文本也不产生附件——下载逻辑根本没被触发，用户看到的就是
  「发了图，机器人说没收到」。现在 `img`/`media`/`file` 都会解析成附件并把
  `[图片]`/`[视频]`/`[文件：xxx]` 写进正文；`message_type=image` 的单图消息原本就是好的。
  下载后按文件内容纠正图片后缀（飞书 `image_key` 无扩展名，实际多为 JPEG），
  避免出现「名字叫 image.png 内容是 JPEG」这种误导性证据。
- **带图请求不再被路由到纯文本模型**：`main` 线路的候选都是 `capabilities: [text]`，
  而 pi 固定只读 `models.json` 里的单条线路，无法自己切到 `vision` 线路，于是带图请求
  直接 400。现在路由器在请求含 `image_url` 且主线路无视觉候选时回落到 `vision` 线路
  （指标 `model_router_route_fallbacks_total`），纯文本请求仍走 `main`。
- **`models.json` 现在会声明图片输入**：`SupportsImages` 只按 `main` 候选计算，
  视觉模型在 `models.json` 里仍是 `"input": ["text"]`，pi 的 read 工具据此判定
  「当前模型不支持图片」并丢弃图片。现在 main 无视觉模型时改按 `vision` 线路判定，
  且为该模型写 `"input": ["text", "image"]`。
- **定时任务不再跨天累积上下文**：会话键从固定的 `cron:<chat>:scheduler` 改为
  `cron:<task_id>:<chat_id>:<YYYY-MM-DD>`。此前每日巡检第 2 次触发就继承前一天的完整
  工具结果，输入 token 达 33 万、耗时 606 秒并撞上超时；改为按天分键后每次都是干净上下文。
  同一天内手动补跑仍复用同一会话。
- **「pi 运行被中止」现在能区分是超时还是人工停止**：此前 `ctx.Done()` 与 `timer.C`
  都返回同一个 `errAborted`，排障时无法判断是谁停的。现在超时文案为
  `超过 10m0s 未完成（已执行 N 次工具调用，可加大 PI_TIMEOUT_SECONDS…）`，
  人工停止为 `收到停止指令（已中止）`；`errors.Is(err, errAborted)` 语义不变。

### Added

- 系统提示词新增「排查节奏」章节：指代不明先消歧、禁止 `kubectl … -o json` 全量导出后
  本地过滤、先窄后宽、同一查询不许重复、两次无新信息即下结论、不要反复推翻自己、
  消耗约 1/2 时限就先交付已有结论。起因是一次真实超时：一句模糊提问触发 71 次工具调用 /
  242k 输入 token 的全集群扫描，最后停在「Hmm wait… So there are two sets?」没有任何结论。
- `docs/runbook.md` §6.0「『pi 运行被中止』怎么读」：两种措辞的判据与处置。

## [0.6.3] - 2026-12-30

- 历史会话支持通过 `/admin/#/history?review=1` 直接展开个人回顾。绑定后可查看综合回顾与三阶练习。

- **跨问答综合回顾**。重复判断合并并保留原始编号，同一问题的不同机制放在一起比较。新增三阶练习和解析，后台沿用历史会话入口。数据库需迁移至 `0043`。练习入口已在 v0.6.4 移除。

## [0.5.0] - 2026-11-18

**升级注意**：`AGENTHUB_ENV=production` 现在必须配置管理面令牌，否则进程以退出码 2
拒绝启动。这是有意为之——此前生产环境下管理面可能完全裸奔。升级前先确认
`AGENTHUB_ADMIN_TOKEN`（或 operator/view 任一）已配置。

### Added

- `request_approval` 扩展：pi 可申请受控动作（K8s scale/restart），Go 校验形状后创建 `approval_request`
  并推审批卡片；执行仍由审批通过后的 `internal/action` 完成；
- 定时任务崩溃恢复：`ClaimDue` 记录 `claimed_at`，`RecoverStaleClaims` 找回超时未回填的领取（迁移 0036）；
- CI 增加 PostgreSQL service 与串行的 `test-db` 步骤，数据库用例不再是永久 `t.Skip`；
- `.claude/skills/` 三个仓库内技能：dev-loop（验证闭环）、onboard（接手路径）、change-map（改动落点）；
- `CLAUDE.md` 指向 `AGENTS.md`，避免两份说明分叉。
- pi 原生 SRE 包：guard（含证据门禁）/redact/compaction/subagent 扩展、sre/tech-support skills、diagnose/handoff/postmortem prompts；
- Tempo trace 查询、K8s 只读工具与审批后 scale/restart 真实环境验证；员工级工具授权与知识团队隔离；PostgreSQL advisory lock 多实例单活入口；管理台 admin/operator/view RBAC；审批与受控 K8s scale/restart 动作；技术支持工单入口与 tech-support 员工；案件反馈与员工绩效；Tempo trace 与 K8s 只读工具；数字员工/统一案件/工作台/交接/复盘草稿；服务目录；Prometheus/Loki 只读 MCP 自动注册并接入 pi；
- AIOps：Alertmanager webhook、事故/告警事件/时间线、只读诊断、管理台事故页；
- 镜像工具链：git/git-lfs/gh/glab/ssh/jq/yq/rg/fd/tree/sqlite3/zip 等；pi 增加 `edit`/`write` 工具；
- 投递租约：`claimed/calling` 阶段、租约令牌、过期恢复扫描；结果不明标记 `ambiguous` 并停止自动重试；
- 队列 TTL：过期排队消息跳过并提示重新发送；
- 跨会话共享出站 QPS 令牌桶；
- 钉钉群内免用户白名单 `DINGTALK_GROUP_OPEN`；
- 飞书管理员引用机器人消息干预他人会话；
- Profile 真正裁剪技能/MCP；Skill 可执行文件进入会话 PATH；
- 群聊按群统一轮次编号；钉钉合并转发/富文本解析；
- 历史会话执行轨迹；管理台投递人工重试；批次发送者身份；进度卡展示工具阶段；
- 钉钉入站文件/图片下载；出站文件/图片通过 sessionWebhook 交付；
- 飞书消息状态表情投影（queued/processing/completed/failed/interrupted）；
- 管理台“应用当前配置”：同步工作区并把 Profile 绑定刷新到已有会话代；
- 产物交付：工作区 `submit/` → 文件/图片回传；多文档 ZIP（UTF-8 文件名）；
- 单文件/数量/总量上限与超限说明；飞书文件与图片上传；
- 管理台运行详情查看、下载产物；
- `docs/openapi.yaml`：覆盖接入面与管理面全部接口，并由 `internal/admin/routes_test.go`
  双向校验规范与路由表一致（加了路由忘写文档、或文档留着已删接口都会失败）；
- 零凭据演示链路：`scripts/demo.sh` 起实例、`scripts/verify.sh` 推告警走完全流程，
  无模型凭据时自动回退回显执行器；
- 定时任务执行路径测试：`Run`/`tick`/`execute`/`submit` 此前覆盖率为 0，包覆盖率 13.1% → 72.1%；
- 接入面 webhook 测试：告警与工单 handler 覆盖鉴权三路分支、按来源 token、限流、非法载荷与 503。

### Changed

- 管理面路由收进 `internal/admin/routes.go` 的 `apiRoutes` 表，`Handler()` 只做装配；
- `admin.go` 按资源拆分为 `handlers_*.go`（1873 行 → 342 行，纯文件移动）；
- 删除 `internal/mcp` 包、`agent/skills.go`、`agent/settings.go` 等无引用代码，累计约 1200 行；
- 管理面 `production` 未配置令牌时拒绝启动（退出码 2）。

### Fixed

- **「处理中」卡片永久残留**：运行心跳回收（迁移 0038）、卡片句柄持久化
  （`card_handle` / `card_closed`）、未关闭卡片巡检重试，三个根因一并修复；
- **多实例重复执行同一会话**：会话执行租约（迁移 0039），任何非终态运行即占用会话，
  另一实例领取失败直接退回队列；
- 重启后消息语义（`case_id` / `no_reply` / `read_only` / `tool_allow`）丢失，导致重复作答；
- 保留期清理误删仍在运行的运行行（零值时间列必须写 NULL，否则比较不到）；
- 被停用（`.disabled/`）或归档（`.archived/`）的技能仍被注入会话工作区；
- `AGENTHUB_READONLY` 从未真正传给 pi（`cmd.Env` 被整体覆盖），只读 guard 长期哑火；
- guard 扩展按切片位置取值，装配顺序一变子调查就脱离约束；
- `.gitignore` 的 `skills/` 误伤 `pi-package/skills`，核心 SOP 未进入版本库与镜像；
- `TestCollectRecoversStaleOutbox` 依赖文件系统时间戳精度，在 overlayfs 上随机失败，
  导致 CI（以及发布门禁）偶发红灯；改为显式固定 mtime，并补一条回收时间边界的用例。

## [0.4.0] - 2026-11-13

### Added

- 多供应商模型主备：`providers` / `models` / `routes` 三级配置，有序候选、重试、
  熔断、vision 能力路由与候选健康面板；
- 内置回环 OpenAI 兼容模型路由，pi 指向 `127.0.0.1` 随机端口，无需外部网关；
- 管理台 React + TypeScript + Vite 重构，浅色/深色主题；
- 会话类型（群聊/私聊/定时任务）、搜索、筛选与 ID 复制；
- 路由指标 `model_router_*`。

### Changed

- 旧版单供应商模型配置启动时自动迁移为 v2 线路；
- 定时任务会话不再混入用户会话列表，显示任务名。

### Fixed

- 容器 `HEALTHCHECK` 误启完整实例并覆盖 `models.json` 路由端口；
- 工作区复制使用硬链接导致技能/配置被截断为 0 字节；
- MCP 在 pi 下不可见（exposure、相对路径、保存后未重载）；
- 扁平技能无法编辑、归档后从列表消失；
- 定时任务「立即运行」不更新状态与上次运行时间。

## [0.3.0] - 2026-11-13

### Added

- 管理台 React 版本；
- 会话语义：kind、搜索、筛选、内部会话默认隐藏。

## [0.2.0] - 2026-11-11

### Added

- pi 运行时（RPC、会话文件 v3、工作区、附件）；
- 飞书卡片与停止按钮、定时任务、调度公平队列；
- 管理台 Skill / MCP / 审计 / 队列；
- Docker 多架构镜像与 tag 自动发布。

[Unreleased]: https://github.com/dongdonglog/Agenthub/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/dongdonglog/Agenthub/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/dongdonglog/Agenthub/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/dongdonglog/Agenthub/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/dongdonglog/Agenthub/releases/tag/v0.2.0
