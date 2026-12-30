package core

import (
	"context"
	"errors"
	"time"

	"github.com/moying/agenthub/internal/channel"
)

// Message 是一条已受理的消息。
type Message struct {
	ReviewOwner string `json:"-"`
	ID          string
	// Role 是 user 或 assistant。
	Role           string
	Generation     int
	TraceID        string
	ConversationID string
	CaseID         string
	ChatID         string
	ChatKind       string
	ExternalID     string
	NoReply        bool
	// SentByAdmin 表示这条消息来自管理员跨会话干预。
	SentByAdmin  bool
	ReadOnly     bool
	ToolAllow    []string
	SenderOpenID string
	SenderName   string
	Text         string
	MsgType      string
	Status       string // queued | processing | done | failed | stopped
	Attachments  []channel.Attachment
	CreatedAt    time.Time
}

// Run 是一次执行。
type Run struct {
	ID             string
	ConversationID string
	CaseID         string
	ChatID         string
	// Round 是同一群（或私聊）内按运行递增的轮次编号。
	Round        int
	State        string // running | completed | failed | interrupted
	InputIDs     []string
	Output       string
	Error        string
	StartedAt    time.Time
	EndedAt      time.Time
	InputTokens  int
	OutputTokens int
	TraceID      string
	// HeartbeatAt 是执行者最后一次存活的时间；停止刷新即说明进程已消失。
	HeartbeatAt time.Time
	// CardHandle 是「处理中」卡片的句柄，供任意实例在回收时把它改成中断态。
	CardHandle string
	// CardClosed 表示卡片已写入终态；未关闭的会被巡检反复重试。
	CardClosed bool
}

// Delivery 是一次结果投递。
type Delivery struct {
	RunID          string
	IdempotencyKey string
	ChatID         string
	ReplyTo        string
	Text           string
	// Kind 为 text、file、image 或 zip；空值等同于 text。
	Kind string
	// Name 是产物文件名，仅产物投递使用。
	Name string
	// ArtifactID 关联 run_artifact.id。
	ArtifactID string
	// ArtifactPath 是产物本地路径，重启补偿时使用。
	ArtifactPath string
	State        string // pending | sending | retrying | sent | failed | ambiguous
	Error        string
	ExternalID   string
	Attempts     int
	CreatedAt    time.Time
	// SendStartedAt 是最近一次调用通道前的时间；重启时用于识别结果不确定的投递。
	SendStartedAt time.Time
	// LeaseOwner 是领取投递的实例标识。
	LeaseOwner string
	// LeaseToken 是本次领取的令牌；状态更新必须匹配，避免旧发送覆盖新领取。
	LeaseToken string
	// LeaseExpiresAt 是租约到期时间；到期后 claimed 可重试，calling 进入歧义。
	LeaseExpiresAt time.Time
	// SendPhase 是发送阶段：claimed（已领取未调用通道）| calling（已调用，结果未知）。
	SendPhase string
	// NextAttempt 是下一次重试时间，零值表示立即。
	NextAttempt time.Time
	TraceID     string
}

// Artifact 是一次运行产出并已落盘的交付物。
type Artifact struct {
	ID             string    `json:"id"`
	RunID          string    `json:"run_id"`
	ConversationID string    `json:"conversation_id"`
	Name           string    `json:"name"`
	Kind           string    `json:"kind"`
	Size           int64     `json:"size"`
	SHA256         string    `json:"sha256"`
	Path           string    `json:"-"`
	CreatedAt      time.Time `json:"created_at"`
}

// Metrics 是核心向指标系统上报的最小接口。
type Metrics interface {
	Inc(name string, labels map[string]string)
}

// RunEvent 是一条运行事件，用于管理台回放。
type RunEvent struct {
	RunID      string    `json:"run_id"`
	Kind       string    `json:"kind"` // phase | tool
	Name       string    `json:"name,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	DurationMS int64     `json:"duration_ms,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// Presentation 描述一次运行对应的可更新输出。
type Presentation struct {
	ConversationID string
	CaseID         string
	ChatID         string
	ReplyTo        string
	RunID          string
	Inputs         int
}

// Presenter 是可更新输出的展示层。
//
// @remarks Open 失败时调用方退回纯文本；Close 成功表示结果已由卡片承载。
type Presenter interface {
	Open(ctx context.Context, p Presentation) (string, error)
	Update(ctx context.Context, handle, phase, detail string) error
	Close(ctx context.Context, handle, body string, failed bool) error
}

// ErrRateLimited 表示会话消息发送过于频繁。
var ErrRateLimited = errors.New("rate limited")

// ErrCardBodyTooLong 表示卡片正文超限，已改为摘要卡、正文另行投递。
//
// @remarks 这是预期的降级结果，不是故障：卡片已被成功写成「结果较长」，
// 不能算「卡片没收尾」，否则巡检会一直重试（实测同一张卡重试过 2.6 万次）。
var ErrCardBodyTooLong = errors.New("结果超过卡片上限")

// Identity 是会话的展示信息。
type Identity struct {
	ChatName string `json:"chat_name"`
	UserName string `json:"user_name"`
}

// SessionInfo 是管理台的会话条目。
type SessionInfo struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // p2p | group | scheduled | unknown
	ChatID      string `json:"chat_id"`
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	ChatName    string `json:"chat_name"`
	UserName    string `json:"user_name"`
	Messages    int    `json:"messages"`
	LastActive  string `json:"last_active"`
	Internal    bool   `json:"internal"`
}

// ProfileSelection 是绑定到会话代的配置档案快照。
type ProfileSelection struct {
	Name   string   `json:"name"`
	Skills []string `json:"skills"`
	MCPs   []string `json:"mcps"`
}

// Journal 是核心状态的持久化接口。
//
// @remarks 实现方负责幂等：同一会话同一外部消息 ID 只应写入一次。
type Journal interface {
	SaveMessage(ctx context.Context, m *Message) (bool, error)
	SetMessageStatus(ctx context.Context, ids []string, status string) error
	// LoadMessageStatuses 读取消息当前状态，用于执行前跨实例校准。
	LoadMessageStatuses(ctx context.Context, ids []string) (map[string]string, error)
	// ClaimMessages 原子领取消息：只有仍是 queued 的会被置为 processing 并返回。
	ClaimMessages(ctx context.Context, ids []string) ([]string, error)
	// TryAcquireConversationLease 申请会话执行租约；跨实例互斥。
	TryAcquireConversationLease(ctx context.Context, conv, owner string, ttl time.Duration) (bool, error)
	// RenewConversationLease 续租；false 表示租约已被别的实例接管。
	RenewConversationLease(ctx context.Context, conv, owner string, ttl time.Duration) (bool, error)
	// DropConversationLease 无条件清除某会话的租约，用于确认执行者已死亡时。
	//
	// @remarks 进程被 kill 后租约不会自己消失，要等到 TTL（15 分钟）过期；
	// 期间该会话下一条消息只能排队。回收死运行时必须把它一并清掉。
	DropConversationLease(ctx context.Context, conv string) error
	// ReleaseConversationLease 释放自己持有的会话租约。
	ReleaseConversationLease(ctx context.Context, conv, owner string) error
	SaveGeneration(ctx context.Context, conversationID string, generation int) error
	LoadGenerations(ctx context.Context) (map[string]int, error)
	SaveRun(ctx context.Context, r *Run) error
	// HeartbeatRun 刷新运行心跳；停止刷新即表示执行进程已消失。
	HeartbeatRun(ctx context.Context, id string, at time.Time) error
	SaveDelivery(ctx context.Context, d *Delivery) error
	ClaimDelivery(ctx context.Context, key, owner, token string, lease time.Duration) (*Delivery, bool, error)
	MarkDeliveryCalling(ctx context.Context, key, token string) (bool, error)
	FinishDelivery(ctx context.Context, key, token, state, errText, externalID string, next time.Time) (bool, error)
	RecoverDeliveries(ctx context.Context, limit int) ([]*Delivery, error)
	// RecoverStaleRuns 回收失去执行者的非终态运行；exclude 是本进程正在执行的运行 ID。
	//
	// @remarks 必须按运行 ID 排除，不能按会话：重启时旧运行与新运行可能同属一个会话，
	// 按会话排除会让旧运行永远无法回收，那张卡片就永远停在「处理中」。
	RecoverStaleRuns(ctx context.Context, cutoff, now time.Time, exclude []string) ([]*Run, error)
	// MarkCardClosed 记录卡片已写入终态。
	MarkCardClosed(ctx context.Context, id string) error
	// LoadUnclosedCards 返回已结束但卡片尚未收尾的运行。
	LoadUnclosedCards(ctx context.Context, limit int) ([]*Run, error)
	// BumpCardCloseAttempt 记录一次结算失败；返回累计次数。
	BumpCardCloseAttempt(ctx context.Context, id string) (int, error)
	SaveArtifact(ctx context.Context, a *Artifact) error
	LoadArtifacts(ctx context.Context, runID string) ([]*Artifact, error)
	LoadArtifact(ctx context.Context, id string) (*Artifact, error)
	LoadRecent(ctx context.Context, limit int) ([]*Message, []*Run, error)
	LoadPendingDeliveries(ctx context.Context, limit int) ([]*Delivery, error)
	LoadDeliveriesByRun(ctx context.Context, runID string) ([]*Delivery, error)
	LoadDelivery(ctx context.Context, key string) (*Delivery, error)
	SaveReaction(ctx context.Context, messageID, state, reactionID string) error
	LoadReactions(ctx context.Context, limit int) (map[string]string, error)
	ResolveDeliveryConversation(ctx context.Context, externalID string) (conversationID, chatID string, ok bool, err error)
	SaveIdentity(ctx context.Context, conv, chatName, userName string) error
	SavePriority(ctx context.Context, conv string, priority int) error
	LoadPriorities(ctx context.Context, limit int) (map[string]int, error)
	LoadIdentities(ctx context.Context, limit int) (map[string][2]string, error)
	SaveProfileBinding(ctx context.Context, conv string, generation int, p ProfileSelection) error
	LoadProfileBindings(ctx context.Context, limit int) (map[string]ProfileSelection, error)
	SaveRunEvent(ctx context.Context, ev RunEvent) error
	LoadRunEvents(ctx context.Context, runID string) ([]RunEvent, error)
}
