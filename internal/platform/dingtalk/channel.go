// Package dingtalk 实现钉钉机器人 Stream 模式接入。
package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/open-dingtalk/dingtalk-stream-sdk-go/chatbot"
	"github.com/open-dingtalk/dingtalk-stream-sdk-go/client"

	"github.com/moying/agenthub/internal/channel"
	"github.com/moying/agenthub/internal/core"
)

// Config 是钉钉接入配置。
type Config struct {
	ClientID       string
	ClientSecret   string
	RequireMention bool
	AllowedUsers   []string
	AllowedChats   []string
	GroupOpen      bool
	BotName        string
	ModelName      string
	ModelBaseURL   string
	AttachmentsDir string
	// APIBase 用于附件下载，测试可覆盖。
	APIBase string
	// OAPIBase 用于媒体上传，测试可覆盖。
	OAPIBase string
}

// Channel 同时承担 Stream 连接与发送。
type Channel struct {
	review channel.PrivateHandler
	cfg    Config
	engine *core.Engine
	log    *slog.Logger
	cli    *client.StreamClient

	mu              sync.Mutex
	hooks           map[string]webhook // conversationID -> session webhook
	token           string
	tokenExpiry     time.Time
	oapiAccessToken string
	oapiTokenExpiry time.Time
}

type webhook struct {
	owner    string
	url      string
	expireAt time.Time
	userName string
}

// New 构造钉钉通道。
func New(cfg Config, engine *core.Engine, log *slog.Logger) *Channel {
	if log == nil {
		log = slog.Default()
	}
	if cfg.APIBase == "" {
		cfg.APIBase = defaultDingtalkAPIBase
	}
	return &Channel{cfg: cfg, engine: engine, log: log, hooks: make(map[string]webhook)}
}

// SetEngine 注入核心引擎（构造顺序所限，连接建立前调用）。
func (c *Channel) SetEngine(engine *core.Engine) {
	c.engine = engine
}

// Start 建立 Stream 长连接并阻塞直到 ctx 结束。
func (c *Channel) Start(ctx context.Context) error {
	if c.cfg.ClientID == "" || c.cfg.ClientSecret == "" {
		return errors.New("缺少 DINGTALK_CLIENT_ID / DINGTALK_CLIENT_SECRET")
	}
	cli := client.NewStreamClient(
		client.WithAppCredential(client.NewAppCredentialConfig(c.cfg.ClientID, c.cfg.ClientSecret)),
		client.WithAutoReconnect(true),
	)
	cli.RegisterChatBotCallbackRouter(c.onMessage)
	c.cli = cli
	c.log.Info("dingtalk stream starting")
	if err := cli.Start(ctx); err != nil {
		return fmt.Errorf("钉钉长连接退出: %w", err)
	}
	return nil
}

// SetReview 在启动事件循环前注入私聊受理器。
func (c *Channel) SetReview(h channel.PrivateHandler) { c.review = h }

// onMessage 处理机器人回调。
func (c *Channel) onMessage(ctx context.Context, data *chatbot.BotCallbackDataModel) ([]byte, error) {
	if data == nil {
		return nil, nil
	}
	text := strings.TrimSpace(data.Text.Content)
	if text == "" {
		text = dingtalkContentText(data.Content)
	}
	refs := parseAttachmentRefs(data.Content)
	if text == "" && len(refs) == 0 {
		return nil, nil
	}
	if c.cfg.BotName != "" {
		text = strings.TrimSpace(strings.TrimPrefix(text, "@"+c.cfg.BotName))
	}

	kind := "p2p"
	if data.ConversationType == "2" {
		kind = "group"
	}
	if kind == "group" && c.cfg.RequireMention && !data.IsInAtList {
		c.log.Debug("dingtalk group message without mention ignored", "conversation", data.ConversationId)
		return nil, nil
	}
	sender := data.SenderStaffId
	if sender == "" {
		sender = data.SenderId
	}
	if !c.allowed(sender, data.ConversationId, kind) {
		c.log.Debug("dingtalk message rejected by allowlist", "sender", sender, "conversation", data.ConversationId)
		return nil, nil
	}

	conv := "dingtalk:" + data.ConversationId + ":" + sender
	var owner, reply string
	msgType := dingtalkMsgType(data.Msgtype)
	_, search := channel.SearchQuery(text)
	if msgType == channel.SearchType {
		return nil, nil
	}
	if search && len(refs) == 0 && strings.TrimSpace(data.Text.Content) != "" && (data.Msgtype == "text" || data.Msgtype == "") {
		msgType = channel.SearchType
	} else if c.review != nil {
		privateKind := kind
		if data.ConversationType != "1" || len(refs) > 0 {
			privateKind = "group"
		}
		owner, reply = c.review(ctx, channel.Inbound{Channel: "dingtalk", Tenant: data.SenderCorpId, Chat: channel.Chat{ID: data.ConversationId, Kind: privateKind}, Sender: channel.Sender{OpenID: sender}, Text: text, MsgType: data.Msgtype})
	}
	c.rememberPrivateHook(data.ConversationId, data.SessionWebhook, data.SessionWebhookExpiredTime, data.SenderNick, owner)
	if reply != "" {
		_, _ = c.SendText(ctx, channel.Outbound{ChatID: data.ConversationId, Text: reply, PrivateOwner: owner})
		return nil, nil
	}
	c.engine.SetIdentity(conv, data.ConversationTitle, data.SenderNick)

	if msgType != channel.SearchType && text != "" && c.handleCommand(ctx, conv, data.ConversationId, text) {
		return nil, nil
	}

	attachments := c.downloadAttachments(ctx, data.MsgId, refs)
	if text == "" && len(attachments) == 0 {
		return nil, nil
	}

	if _, err := c.engine.Submit(ctx, channel.Inbound{
		Channel:     "dingtalk",
		ReviewOwner: owner,
		Tenant:      "dingtalk",
		ExternalID:  data.MsgId,
		SentAt:      time.UnixMilli(data.CreateAt),
		Sender:      channel.Sender{OpenID: sender, Name: data.SenderNick},
		Chat:        channel.Chat{ID: data.ConversationId, Kind: kind, Name: data.ConversationTitle},
		Text:        text,
		MsgType:     msgType,
		MentionsBot: data.IsInAtList,
		Attachments: attachments,
	}); err != nil {
		if errors.Is(err, core.ErrRateLimited) {
			_, _ = c.SendText(ctx, channel.Outbound{ChatID: data.ConversationId, Text: "请求太频繁，请稍后再试。"})
			return nil, nil
		}
		c.log.Error("dingtalk submit failed", "error", err)
	}
	return nil, nil
}

// dingtalkContentText 从 content 中还原可读文本。
//
// @remarks 合并转发在钉钉回调里只有 title + summary，不能展开原始聊天记录；
// 富文本按段落拼接，图片/文件只保留占位。
func dingtalkContentText(content any) string {
	payload := content
	if raw, ok := content.(string); ok {
		var parsed any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			payload = parsed
		}
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	if title, _ := obj["title"].(string); strings.TrimSpace(title) != "" {
		summary, _ := obj["summary"].(string)
		if strings.TrimSpace(summary) == "" {
			return strings.TrimSpace(title)
		}
		return strings.TrimSpace(title) + "\n" + strings.TrimSpace(summary)
	}
	if text, _ := obj["text"].(string); strings.TrimSpace(text) != "" {
		return strings.TrimSpace(text)
	}
	if rich, ok := obj["richText"].([]any); ok {
		var lines []string
		for _, item := range rich {
			if part, ok := item.(map[string]any); ok {
				if value, _ := part["text"].(string); strings.TrimSpace(value) != "" {
					lines = append(lines, strings.TrimSpace(value))
				}
			}
		}
		return strings.Join(lines, "\n")
	}
	return ""
}

func dingtalkMsgType(msgType string) string {
	if msgType == "" {
		return "text"
	}
	return msgType
}

// PrivateReachable 仅持有本人有效私聊 webhook 的实例能领取回顾。
func (c *Channel) PrivateReachable(chat, owner string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	hook, ok := c.hooks[chat]
	return ok && owner != "" && hook.owner == owner && time.Now().Before(hook.expireAt.Add(-30*time.Second))
}

// SendText 通过会话 webhook 回复。
func (c *Channel) SendText(ctx context.Context, out channel.Outbound) (channel.Receipt, error) {
	c.mu.Lock()
	hook, ok := c.hooks[out.ChatID]
	c.mu.Unlock()
	if !ok || (out.PrivateOwner != "" && hook.owner != out.PrivateOwner) {
		return channel.Receipt{}, channel.Definite(errors.New("没有可用的会话 webhook"))
	}
	if time.Now().After(hook.expireAt.Add(-30 * time.Second)) {
		return channel.Receipt{}, channel.Definite(errors.New("会话 webhook 已过期"))
	}
	text := out.Text
	if hook.userName != "" && !strings.HasPrefix(text, "@"+hook.userName) {
		text = "@" + hook.userName + " " + text
	}
	replier := chatbot.NewChatbotReplier()
	if err := replier.SimpleReplyText(ctx, hook.url, []byte(text)); err != nil {
		// SDK 只返回传输错误，无法确认消息是否已发送。
		return channel.Receipt{}, channel.Ambiguous(err)
	}
	return channel.Receipt{}, nil
}

func (c *Channel) rememberHook(convID, url string, expireAtMs int64, userName string) {
	c.rememberPrivateHook(convID, url, expireAtMs, userName, "")
}
func (c *Channel) rememberPrivateHook(convID, url string, expireAtMs int64, userName, owner string) {
	if url == "" {
		return
	}
	expire := time.UnixMilli(expireAtMs)
	if expireAtMs == 0 {
		expire = time.Now().Add(time.Hour)
	}
	c.mu.Lock()
	c.hooks[convID] = webhook{owner: owner, url: url, expireAt: expire, userName: userName}
	c.mu.Unlock()
}

func (c *Channel) allowed(sender, chatID, kind string) bool {
	groupOpen := kind == "group" && c.cfg.GroupOpen
	if len(c.cfg.AllowedUsers) > 0 && !groupOpen && !contains(c.cfg.AllowedUsers, sender) {
		return false
	}
	if len(c.cfg.AllowedChats) > 0 && !contains(c.cfg.AllowedChats, chatID) {
		return false
	}
	return true
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
