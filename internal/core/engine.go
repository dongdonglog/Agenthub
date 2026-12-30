// Package core 实现受理、会话串行、批次快照与投递的最小闭环。
//
// 本包当前使用内存状态，便于在没有数据库的环境中验证语义；持久化实现
// 将在 M2 接入，接口保持稳定。
package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/channel"
)

// Engine 负责把入站消息收敛成批次并驱动执行与投递。
type Engine struct {
	resolvePrivate func(context.Context, string, string) (channel.Outbound, error)
	mu             sync.Mutex
	agent          agent.Agent
	ch             channel.Channel
	log            *slog.Logger
	now            func() time.Time

	messages    map[string]*Message
	order       map[string][]string
	dedupe      map[string]string
	runs        map[string]*Run
	runOrder    []string
	active      map[string]string
	cancels     map[string]context.CancelFunc
	deliveries  map[string]*Delivery
	sent        map[string]bool
	seq         map[string]int64
	runSeq      int64
	journal     Journal
	presenter   Presenter
	metrics     Metrics
	generations map[string]int
	// lastActive 记录会话最后一次活跃的日期（YYYY-MM-DD），用于跨天自动换代。
	lastActive  map[string]string
	profiles    map[string]ProfileSelection
	profileSrc  func() ProfileSelection
	identities  map[string]Identity
	priority    map[string]int
	rounds      map[string]int
	genCleaner  func(conv string, generation int)
	events      map[string][]RunEvent
	artifacts   map[string]*Artifact
	artifactDir string
	// bizTimezone 是跨天换代使用的业务时区，空表示 Asia/Shanghai。
	bizTimezone  string
	reportSink   func(ctx context.Context, caseID string, raw []byte) error
	approvalSink func(ctx context.Context, caseID string, raw json.RawMessage) error
	// artifactMaxBytes / artifactMaxCount / artifactMaxTotal 限制单次产物交付。
	artifactMaxBytes int64
	artifactMaxCount int
	artifactMaxTotal int64
	// runSem 限制跨会话并发运行数；nil 表示不限制。
	runSem chan struct{}
	// rateLimit 是每会话每窗口允许的消息数；0 表示不限制。
	rateLimit  int
	rateWindow time.Duration
	queueTTL   time.Duration
	hits       map[string][]time.Time
	// deliveryOwner 标识当前进程；deliveryLease 是单次发送领取的租约。
	deliveryOwner string
	// stopReason 记录「为什么中止」的非用户主动原因（如租约丢失），
	// 让 abort 文案不再一律写成「收到停止指令」。
	stopReason    map[string]string
	deliveryLease time.Duration
	// leaseTTL 是会话执行租约的持有时长。
	//
	// @remarks 持有者每 10s 续租一次，所以 TTL 只需覆盖「续租间隔 + 抖动」。
	// 它同时是进程被 kill 后残留租约的兜底回收窗口：这个值越大，重启后同一会话
	// 的新消息排队越久（曾经 15 分钟，用户看到的就是「会话直接死了」）。
	leaseTTL time.Duration
	// staleRunAfter 是判定「运行已失去执行者」的阈值。
	staleRunAfter time.Duration
	reactor       channel.Reactor
	reactions     map[string]string
	reactionMu    sync.Mutex
	// outboundQPS 是跨会话共享的发送令牌桶；0 表示不限。
	outboundQPS    int
	outboundTokens float64
	outboundLast   time.Time
	// retryDelay 计算投递重试间隔，默认指数退避。
	retryDelay func(attempt int) time.Duration

	// 内存上限，避免长跑无界增长。
	maxMessagesPerConv int
	maxConversations   int
	maxRuns            int
	maxDeliveries      int
	pruneAt            time.Time
}

// New 构造执行引擎。
//
// @param a 执行器；为 nil 时使用回显实现
// @param ch 发送通道；为 nil 时投递只记录不发送
func New(a agent.Agent, ch channel.Channel, log *slog.Logger) *Engine {
	if a == nil {
		a = agent.Echo{}
	}
	if log == nil {
		log = slog.Default()
	}
	return &Engine{
		agent:              a,
		ch:                 ch,
		log:                log,
		now:                time.Now,
		messages:           make(map[string]*Message),
		order:              make(map[string][]string),
		dedupe:             make(map[string]string),
		runs:               make(map[string]*Run),
		active:             make(map[string]string),
		cancels:            make(map[string]context.CancelFunc),
		deliveries:         make(map[string]*Delivery),
		generations:        make(map[string]int),
		lastActive:         make(map[string]string),
		profiles:           make(map[string]ProfileSelection),
		identities:         make(map[string]Identity),
		priority:           make(map[string]int),
		rounds:             make(map[string]int),
		hits:               make(map[string][]time.Time),
		rateWindow:         time.Minute,
		events:             make(map[string][]RunEvent),
		artifacts:          make(map[string]*Artifact),
		artifactMaxBytes:   20 << 20,
		artifactMaxCount:   10,
		artifactMaxTotal:   50 << 20,
		maxMessagesPerConv: 100,
		maxConversations:   200,
		maxRuns:            200,
		maxDeliveries:      500,
		reactions:          make(map[string]string),
		deliveryOwner:      newLeaseToken(),
		stopReason:         map[string]string{},
		deliveryLease:      2 * time.Minute,
		// 会话执行租约：跨实例互斥，需长于单次运行上限；运行期间由心跳续租。
		leaseTTL: 3 * time.Minute,
		// 按心跳判定执行者是否存活：心跳间隔 10s，超过 1 分钟没刷新即视为进程已消失。
		// 这样卡片最迟在 1 分钟内被改成中断态，而不是一直停在「处理中」。
		staleRunAfter: runHeartbeatTimeout,
		retryDelay: func(attempt int) time.Duration {
			d := time.Duration(1<<uint(attempt)) * time.Second
			if d > 30*time.Second {
				d = 30 * time.Second
			}
			return d
		},
		sent: make(map[string]bool),
		seq:  make(map[string]int64),
	}
}

// SetRetryDelay 覆盖投递重试间隔，主要用于测试。
func (e *Engine) SetRetryDelay(fn func(attempt int) time.Duration) {
	if fn != nil {
		e.retryDelay = fn
	}
}

// SetLimits 覆盖内存上限，主要用于测试。
func (e *Engine) SetLimits(messagesPerConv, conversations, runs, deliveries int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if messagesPerConv > 0 {
		e.maxMessagesPerConv = messagesPerConv
	}
	if conversations > 0 {
		e.maxConversations = conversations
	}
	if runs > 0 {
		e.maxRuns = runs
	}
	if deliveries > 0 {
		e.maxDeliveries = deliveries
	}
}

// SetMetrics 注入指标上报；为空时不上报。
func (e *Engine) SetMetrics(m Metrics) {
	e.metrics = m
}

// SetPresenter 注入可更新输出；为空时只发文本。
func (e *Engine) SetPresenter(p Presenter) {
	e.presenter = p
}

// SetJournal 注入持久化实现；为空表示纯内存运行。
func (e *Engine) SetJournal(j Journal) {
	e.journal = j
}

// Restore 从持久化恢复最近消息与运行。
//
// @remarks 重启时处于 processing 的消息重新排队，避免中断后卡住。
// SetPriority 覆盖会话的调度优先级并持久化（数值越大越优先）。
func (e *Engine) SetPriority(ctx context.Context, conv string, p int) error {
	e.mu.Lock()
	e.priority[conv] = p
	e.mu.Unlock()
	if e.journal != nil {
		return e.journal.SavePriority(ctx, conv, p)
	}
	return nil
}

// PriorityOf 返回会话已显式设置的优先级。
func (e *Engine) PriorityOf(conv string) (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.priority[conv]
	return p, ok
}

// localDay 把时刻折算成业务时区的日期字符串。
//
// @remarks 容器默认跑 UTC，用户在北京时间：直接按 UTC 切天会让北京时间
// 早上 8 点前的消息仍算「昨天」，换代点错位一整天。业务时区可由
// AGENTHUB_BUSINESS_TIMEZONE 指定（默认 Asia/Shanghai），非法时区退回 UTC。
func (e *Engine) localDay(at time.Time) string {
	name := e.bizTimezone
	if name == "" {
		name = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return at.UTC().Format("2006-01-02")
	}
	return at.In(loc).Format("2006-01-02")
}

// SetNow 替换时钟，供测试使用。
func (e *Engine) SetNow(fn func() time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if fn != nil {
		e.now = fn
	}
}

// SetReportSink 设置 pi 处置报告回写钩子。
func (e *Engine) SetReportSink(fn func(ctx context.Context, caseID string, raw []byte) error) {
	e.reportSink = fn
}

// SetApprovalSink 设置 pi 动作申请回写钩子。
//
// @remarks 回调只负责「记录申请并请人审批」，不得执行动作；
// 执行仍由审批通过后的受控路径完成。
func (e *Engine) SetApprovalSink(fn func(ctx context.Context, caseID string, raw json.RawMessage) error) {
	e.approvalSink = fn
}

// SetBusinessTimezone 指定跨天换代使用的时区，空值表示 Asia/Shanghai。
//
// @remarks 必须以业务时区切天，否则容器跑 UTC、用户在北京时间时，
// 换代点会错位到北京时间 08:00。
func (e *Engine) SetBusinessTimezone(name string) {
	e.mu.Lock()
	e.bizTimezone = name
	e.mu.Unlock()
}

// SetConcurrency 限制跨会话并发运行数；n <= 0 表示不限制。
func (e *Engine) SetConcurrency(n int) {
	if n <= 0 {
		e.runSem = nil
		return
	}
	e.runSem = make(chan struct{}, n)
}

// SetRateLimit 设置每会话每窗口的消息上限；n <= 0 关闭限流。
func (e *Engine) SetRateLimit(n int, window time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rateLimit = n
	if window > 0 {
		e.rateWindow = window
	}
}

// SetOutboundQPS 设置跨会话共享的出站消息速率；0 表示不限制。
func (e *Engine) SetOutboundQPS(qps int) {
	e.mu.Lock()
	if qps <= 0 {
		e.outboundQPS = 0
	} else {
		e.outboundQPS = qps
		e.outboundTokens = 1
		e.outboundLast = time.Now()
	}
	e.mu.Unlock()
}

// SetReactor 设置可选的消息状态表情投影。
func (e *Engine) SetReactor(reactor channel.Reactor) {
	e.mu.Lock()
	e.reactor = reactor
	e.mu.Unlock()
}

// SetDeliveryLease 设置投递领取租约；应大于单次通道调用可能耗时。
func (e *Engine) SetDeliveryLease(lease time.Duration) {
	e.mu.Lock()
	if lease > 0 {
		e.deliveryLease = lease
	}
	e.mu.Unlock()
}

// SetLeaseTTL 设置会话执行租约时长；应大于单次运行上限。
func (e *Engine) SetLeaseTTL(d time.Duration) {
	e.mu.Lock()
	if d > 0 {
		e.leaseTTL = d
	}
	e.mu.Unlock()
}

// SetStaleRunAfter 设置判定「运行已失去执行者」的阈值；应明显大于单次运行上限。
func (e *Engine) SetStaleRunAfter(d time.Duration) {
	e.mu.Lock()
	if d > 0 {
		e.staleRunAfter = d
	}
	e.mu.Unlock()
}

// SetQueueTTL 设置消息在队列中的最长等待时间；0 表示不限制。
func (e *Engine) SetQueueTTL(ttl time.Duration) {
	e.mu.Lock()
	e.queueTTL = ttl
	e.mu.Unlock()
}

// SetProfileSource 设置新会话代绑定配置的来源（通常是当前生效 Profile）。
func (e *Engine) SetProfileSource(fn func() ProfileSelection) {
	e.profileSrc = fn
}

// profileFor 返回会话代绑定的配置；首次出现时按当前来源固化。
func (e *Engine) profileFor(ctx context.Context, conv string, generation int) ProfileSelection {
	key := conv + "#" + strconv.Itoa(generation)
	e.mu.Lock()
	if p, ok := e.profiles[key]; ok {
		e.mu.Unlock()
		return p
	}
	e.mu.Unlock()

	var src ProfileSelection
	if e.profileSrc != nil {
		src = e.profileSrc()
	}
	e.mu.Lock()
	if p, ok := e.profiles[key]; ok {
		e.mu.Unlock()
		return p
	}
	e.profiles[key] = src
	e.mu.Unlock()

	if e.journal != nil {
		if err := e.journal.SaveProfileBinding(ctx, conv, generation, src); err != nil {
			e.log.Debug("persist profile binding failed", "error", err)
		}
	}
	return src
}

// RebindProfile 把会话当前代重新绑定到指定 Profile。
//
// @remarks 只影响当前代；下一批运行即生效。数据库写入失败时内存已更新，返回错误供调用方提示。
func (e *Engine) RebindProfile(ctx context.Context, conv string, p ProfileSelection) error {
	gen := e.Generation(conv)
	key := conv + "#" + strconv.Itoa(gen)
	e.mu.Lock()
	e.profiles[key] = p
	e.mu.Unlock()
	if e.journal != nil {
		return e.journal.SaveProfileBinding(ctx, conv, gen, p)
	}
	return nil
}

// ApplyProfileToCurrentGenerations 把一份 Profile 选择绑定到所有已有会话的当前代。
//
// @returns 受影响的会话数；单个持久化失败不阻止其他会话，返回首个错误。
func (e *Engine) ApplyProfileToCurrentGenerations(ctx context.Context, p ProfileSelection) (int, error) {
	infos := e.SessionInfos()
	e.mu.Lock()
	gens := make(map[string]int)
	for _, info := range infos {
		if info.Internal {
			continue
		}
		gens[info.ID] = e.generationLocked(info.ID)
	}
	for conv, gen := range gens {
		e.profiles[conv+"#"+strconv.Itoa(gen)] = p
	}
	e.mu.Unlock()

	var firstErr error
	if e.journal != nil {
		for conv, gen := range gens {
			if err := e.journal.SaveProfileBinding(ctx, conv, gen, p); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return len(gens), firstErr
}

// ProfileOf 返回会话当前代绑定的 Profile 名称。
func (e *Engine) ProfileOf(conv string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.profiles[conv+"#"+strconv.Itoa(e.generationLocked(conv))]
	return p.Name
}

// newTraceID 生成短 trace 标识，用于贯通消息 → 运行 → 投递日志。
func newLeaseToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("lease_%d", time.Now().UnixNano())
	}
	return "lease_" + hex.EncodeToString(b[:])
}

func newTraceID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("tr_%d", time.Now().UnixNano())
	}
	return "tr_" + hex.EncodeToString(b[:])
}

// newRunID 生成本实例内唯一、跨实例也不冲突的运行 ID。
//
// @remarks 序号只用于日志可读性，真正的唯一性来自随机后缀。
// 只用自增序号时，两个共用同一个数据库的实例会生成相同的 run_N，
// SaveRun 的 upsert 会互相覆写——没有卡片通道的实例一写，
// 就会把 card_handle 冲成空，那张卡从此没人能关闭。
func newRunID(seq int64) string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("run_%d_%d", seq, time.Now().UnixNano())
	}
	return fmt.Sprintf("run_%d_%s", seq, hex.EncodeToString(b[:]))
}

func (e *Engine) Submit(ctx context.Context, in channel.Inbound) (bool, error) {
	if in.ExternalID == "" {
		return false, errors.New("缺少外部消息 ID")
	}
	if in.Chat.ID == "" {
		return false, errors.New("缺少 chat_id")
	}
	conv := conversationKey(in)
	if in.AdminIntervention && in.TargetConversation != "" {
		conv = in.TargetConversation
	}
	dedupeKey := conv + "|" + in.ExternalID

	e.rolloverGeneration(conv)

	e.mu.Lock()
	if _, ok := e.dedupe[dedupeKey]; ok {
		e.mu.Unlock()
		return false, nil
	}
	if _, ok := e.priority[conv]; !ok {
		switch in.Chat.Kind {
		case "p2p":
			e.priority[conv] = 10
		default:
			e.priority[conv] = 5
		}
	}
	if e.rateLimit > 0 && !e.allowLocked(conv, e.now()) {
		e.mu.Unlock()
		return false, ErrRateLimited
	}

	e.seq[conv]++
	msg := &Message{
		ID:             fmt.Sprintf("msg_%s_%d", conv, e.seq[conv]),
		ConversationID: conv,
		CaseID:         in.CaseID,
		ChatID:         in.Chat.ID,
		Role:           "user",
		Generation:     e.generation(conv),
		TraceID:        newTraceID(),
		ExternalID:     in.ExternalID,
		NoReply:        in.NoReply,
		SentByAdmin:    in.AdminIntervention,
		ReviewOwner:    in.ReviewOwner,
		ReadOnly:       in.ReadOnly,
		ToolAllow:      in.ToolAllow,
		SenderOpenID:   in.Sender.OpenID,
		SenderName:     in.Sender.Name,
		// ChatKind 必须落到消息上：SessionInfos 靠它区分群聊/私聊。
		// 以前只在内存里，重启后一律退化成 unknown，私聊会话会被当成
		// 内部会话从管理台隐藏。
		ChatKind:    in.Chat.Kind,
		Text:        in.Text,
		MsgType:     in.MsgType,
		Status:      "queued",
		Attachments: in.Attachments,
		CreatedAt:   e.now(),
	}
	e.messages[msg.ID] = msg
	e.dedupe[dedupeKey] = msg.ID
	e.order[conv] = append(e.order[conv], msg.ID)
	e.mu.Unlock()
	if e.metrics != nil {
		e.metrics.Inc("agenthub_messages_accepted_total", nil)
	}
	e.projectReaction(msg, "queued")

	if e.journal != nil {
		inserted, err := e.journal.SaveMessage(ctx, msg)
		switch {
		case err != nil:
			e.log.Error("persist message failed", "error", err, "message", msg.ExternalID)
		case !inserted:
			e.dropMessage(conv, dedupeKey, msg.ID)
			return false, nil
		}
		// 记录展示名：管理台会话列表靠它显示「群聊 · XXX / 私聊 · 张三」。
		// 此前 SaveIdentity 没有任何调用者，重启后所有会话都只剩 ID。
		if in.Chat.Name != "" || in.Sender.Name != "" {
			e.SetIdentity(conv, in.Chat.Name, in.Sender.Name)
			if err := e.journal.SaveIdentity(ctx, conv, in.Chat.Name, in.Sender.Name); err != nil {
				e.log.Warn("persist identity failed", "error", err, "conversation", conv)
			}
		}
	}
	return true, nil
}

// rolloverGeneration 在会话跨天时自动开启新会话代。
// @remarks 为什么要按天换代：pi 的会话文件是跨天追加的，一个用了三天的会话
// 会把前几天的整轮工具结果带进今天（实测涨到 108,800 token，每次提问都先付这份
// 上下文）。Go 侧的 history 也按代过滤，换代同时切断两侧的历史注入。
// 只按「上次活跃日期」判断：同一天内的追问保持同一会话，跨天第一条消息换代。
func (e *Engine) rolloverGeneration(conv string) {
	today := e.localDay(e.now())

	e.mu.Lock()
	last := e.lastActive[conv]
	e.lastActive[conv] = today
	rolled := last != "" && last != today
	if rolled {
		e.generations[conv] = e.generationLocked(conv) + 1
	}
	gen := e.generationLocked(conv)
	e.mu.Unlock()

	if !rolled || e.journal == nil {
		return
	}
	if err := e.journal.SaveGeneration(context.Background(), conv, gen); err != nil {
		e.log.Error("persist generation failed", "error", err, "conversation", conv)
	}
	e.log.Info("conversation rolled over to new generation",
		"conversation", conv, "last_active", last, "generation", gen)
}

func (e *Engine) dropMessage(conv, dedupeKey, id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.messages, id)
	delete(e.dedupe, dedupeKey)
	ids := e.order[conv][:0]
	for _, existing := range e.order[conv] {
		if existing != id {
			ids = append(ids, existing)
		}
	}
	e.order[conv] = ids
}

// WaitIdle 等待所有活动运行结束。
//
// @remarks 用于优雅停机：先停止接收新事件，再等在途运行收敛。
// 返回 true 表示已空闲，false 表示超时仍有运行。

// Prune 立即按内存上限裁剪历史数据。
//
// @remarks 只裁剪内存，数据库仍是完整事实源；排队与处理中消息不会被删除。
func (e *Engine) Flush(ctx context.Context) error {
	e.prune()
	e.mu.Lock()
	convs := make([]string, 0, len(e.order))
	for conv, ids := range e.order {
		if len(ids) > 0 && e.active[conv] == "" {
			convs = append(convs, conv)
		}
	}
	e.mu.Unlock()

	sort.Strings(convs)
	var firstErr error
	for _, conv := range convs {
		if err := e.runBatch(ctx, conv); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Stop 中止会话当前批次。
//
// @returns 没有活动运行时返回 false

// Generation 返回会话当前代。

// RunEvents 返回一次运行的事件列表。
//
// @remarks 内存缺失时从数据库补齐，因此重启后仍可回放。

// RunOwner 返回运行所属会话的用户标识（会话键最后一段）。

// StopRun 停止指定运行所属会话的当前批次。

// RunByID 返回指定运行。

// DeliveriesFor 返回某次运行的投递记录。

// Status 返回会话的排队数与当前运行。

// Clear 取消会话全部排队消息，返回取消数量。

// Reset 停止当前运行、清空排队并开启新会话代。
//
// @remarks 新代不再携带旧历史；旧消息仍保留在库中供追溯。

// Messages 返回某个会话的消息快照（按创建时间排序）。

// Runs 返回全部运行的快照。

// Deliveries 返回全部投递记录。

func conversationKey(in channel.Inbound) string {
	if in.ConversationKey != "" {
		return in.ConversationKey
	}
	return in.Tenant + ":" + in.Chat.ID + ":" + in.Sender.OpenID
}
