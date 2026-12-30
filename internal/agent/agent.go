// Package agent 定义执行器的输入输出契约。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/moying/agenthub/internal/channel"
)

// Message 是交给执行器的一条输入消息。
type Message struct {
	WebSearch bool
	ID        string
	// ExternalID 是通道侧原始消息 ID（如飞书 om_xxx），供受控动作核对可信上下文。
	ExternalID  string
	Role        string
	Text        string
	Attachments []channel.Attachment
	// Sender / SenderName 是批次内发送者身份，供多人群聊区分。
	Sender     string
	SenderName string
	// SentByAdmin 表示管理员跨会话干预。
	SentByAdmin bool
}

// Input 是一次运行的输入。
// ErrAborted 表示运行没有正常结束（被停止、超时或执行权失效）。
//
// @remarks 上层用它区分「正常失败」与「中止」，避免依赖错误文本匹配。
var ErrAborted = errors.New("pi 运行被中止")

type Input struct {
	ConversationID string
	// Generation 是会话代，用于定位 pi 工作区与会话文件。
	Generation int
	// TraceID 用于日志关联。
	TraceID string
	// RunID 是本次运行的标识。
	RunID string
	// CaseID 是本次运行关联的案件，用于回写处置报告。
	CaseID string
	// ReadOnly 表示本次运行禁止写操作。
	ReadOnly bool
	// ToolAllow 是本次运行允许的工具；空表示使用运行时配置。
	ToolAllow []string
	// SkillAllow 是本次运行允许的技能；为空表示不限制。
	SkillAllow []string
	// MCPAllow 是本次运行允许的 MCP 服务；为空表示不限制。
	MCPAllow []string
	// History 是本批之前的对话上下文。
	History  []Message
	Messages []Message
	// Progress 是阶段回调，可为空；实现方不得阻塞。
	Progress func(phase string)
	// OnTool 在每次工具调用结束后回调，可为空。
	OnTool func(name string, duration time.Duration, err error)
}

// Usage 是一次运行的 token 用量。
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// Output 是一次运行的产出。
type Output struct {
	Text   string
	Report []byte
	Usage  Usage
	// Artifacts 是本次运行写入工作区 outbox 的产物。
	Artifacts []channel.Artifact
	// Approvals 是本次运行申请、等待人工审批的受控动作；每项是一份原始 JSON。
	// 只表示「申请」，是否执行由审批结果与部署侧 allowlist 决定。
	Approvals []json.RawMessage
}

// Agent 执行一批输入并返回结果。
type Agent interface {
	Run(ctx context.Context, in Input) (Output, error)
}

// Echo 是用于本地开发与测试的确定性执行器。
//
// @remarks 它把输入按顺序回显，便于验证批次、串行与投递语义；
// 不调用任何模型。
type Echo struct{}

// Run 实现 {@link Agent}。
func (Echo) Run(_ context.Context, in Input) (Output, error) {
	parts := make([]string, 0, len(in.Messages))
	for _, m := range in.Messages {
		text := m.Text
		if text == "" {
			text = "（附件消息）"
		}
		parts = append(parts, text)
	}
	return Output{Text: fmt.Sprintf("收到 %d 条消息：%s", len(in.Messages), strings.Join(parts, " / "))}, nil
}
