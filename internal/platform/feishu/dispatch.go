package feishu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/moying/agenthub/internal/channel"
	"github.com/moying/agenthub/internal/core"
)

// Options 是事件受理策略。
//
// @remarks 长连接与 webhook 两种传输共用同一套策略，避免行为分叉。
type Options struct {
	Review channel.PrivateHandler
	// BotOpenID 是机器人自身 open_id；为空时把任意 @ 视为 @机器人。
	BotOpenID string
	// RequireMention 为 true 时群聊必须 @机器人。
	RequireMention bool
	// AllowedUsers 非空时只接受列表内的 open_id。
	AllowedUsers []string
	// AllowedChats 非空时只接受列表内的 chat_id。
	AllowedChats []string
	// AdminOpenIDs 是允许引用机器人消息干预他人会话的管理员。
	AdminOpenIDs []string
	// MentionFreeChats 中的群聊不要求 @机器人。
	MentionFreeChats []string
	// ModelName 用于 /model 命令展示。
	ModelName string
	// ModelBaseURL 用于 /model 命令展示。
	ModelBaseURL string
	// Client 用于下载附件；为空表示不下载。
	Client *Client
	// AttachmentsDir 是附件落盘根目录。
	AttachmentsDir string
	// OnAccepted 在消息受理成功后异步回调，用于补齐会话展示名。
	OnAccepted func(ctx context.Context, in channel.Inbound)
}

// Dispatcher 把飞书事件转换成标准消息并交给核心。
//
// @remarks 只做解析、策略与受理；执行与投递由核心异步完成，
// 因此可以满足事件 3 秒内确认的要求。
type Dispatcher struct {
	engine       *core.Engine
	opts         Options
	log          *slog.Logger
	allowedUsers map[string]struct{}
	allowedChats map[string]struct{}
	adminUsers   map[string]struct{}
	mentionFree  map[string]struct{}
}

// NewDispatcher 构造事件分发器。
func NewDispatcher(engine *core.Engine, opts Options, log *slog.Logger) *Dispatcher {
	if log == nil {
		log = slog.Default()
	}
	return &Dispatcher{
		engine:       engine,
		opts:         opts,
		log:          log,
		allowedUsers: toSet(opts.AllowedUsers),
		allowedChats: toSet(opts.AllowedChats),
		adminUsers:   toSet(opts.AdminOpenIDs),
		mentionFree:  toSet(opts.MentionFreeChats),
	}
}

// HandlePayload 处理一份原始事件 JSON。
//
// @remarks 长连接与 webhook 都走这里；非消息事件返回 nil。
// @throws JSON 非法或受理失败时返回错误
func (d *Dispatcher) HandlePayload(ctx context.Context, raw []byte) error {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	return d.HandleEvent(ctx, &p)
}

// HandleEvent 处理已解析的事件。
func (d *Dispatcher) HandleEvent(ctx context.Context, p *Payload) error {
	msg, ok := ParseMessage(p, d.opts.BotOpenID)
	if !ok {
		return nil
	}
	if msg.ParentID != "" && d.opts.Client != nil {
		quoteCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if quoted, err := d.opts.Client.GetMessage(quoteCtx, msg.ParentID); err == nil {
			if quoted.Text != "" && !strings.Contains(quoted.Text, "一次性绑定码") {
				msg.Text = "（引用消息：" + quoted.Text + "）\n" + msg.Text
			}
			// 回复机器人的消息视为与 @机器人 等价，方便连续追问。
			if quoted.FromBot {
				msg.MentionsBot = true
			}
			// 引用消息的附件与当前命令消息分属两条事件：把被引用消息的附件
			// 一并带入，后续下载与受控动作按附件自己的 message_id 定位。
			// 只接受同群引用：跨群引用不能作为发布输入。
			if len(quoted.Attachments) > 0 && (quoted.ChatID == "" || quoted.ChatID == msg.Chat.ID) {
				for _, a := range quoted.Attachments {
					if a.MessageID == "" {
						a.MessageID = quoted.MessageID
					}
					msg.Attachments = append(msg.Attachments, a)
				}
			}
		}
		cancel()
	}

	if d.isAdmin(msg.Sender.OpenID) && msg.ParentID != "" {
		if target, chat, ok := d.engine.ResolveConversationForMessage(ctx, msg.ParentID); ok && chat == msg.Chat.ID {
			msg.AdminIntervention = true
			msg.TargetConversation = target
			d.log.Info("feishu admin intervention accepted", "sender", msg.Sender.OpenID, "target", target, "chat", chat)
		}
	}

	if ok, reason := d.allowed(msg); !ok {
		d.log.Warn("feishu message ignored",
			"reason", reason, "chat", msg.Chat.ID, "sender", msg.Sender.OpenID, "kind", msg.Chat.Kind)
		return nil
	}
	_, search := channel.SearchQuery(msg.Text)
	// The reserved internal type must only be assigned after the checks below.
	if msg.MsgType == channel.SearchType {
		return nil
	}
	if search && msg.ParentID == "" && len(msg.Attachments) == 0 && p.Event.Sender.SenderType == "user" && (msg.MsgType == "text" || reviewTextPost(p.Event.Message)) {
		msg.MsgType = channel.SearchType
	} else if d.opts.Review != nil {
		if reviewTextPost(p.Event.Message) && p.Event.Sender.SenderType == "user" {
			msg.MsgType = "text"
		}
		var reply string
		msg.ReviewOwner, reply = d.opts.Review(ctx, msg)
		if reply != "" {
			if d.opts.Client != nil {
				_, _ = d.opts.Client.SendText(ctx, msg.Chat.ID, msg.ExternalID, reply)
			}
			return nil
		}
	}
	if msg.MsgType != channel.SearchType && strings.HasPrefix(strings.TrimSpace(msg.Text), "/") {
		d.handleCommand(ctx, msg)
		return nil
	}

	if len(msg.Attachments) > 0 && d.opts.Client != nil && d.opts.AttachmentsDir != "" {
		// 附件下载可能超过事件确认窗口，放到后台完成后再入队。
		go func(m channel.Inbound) {
			dlCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			d.fetchAttachments(dlCtx, &m)
			if _, err := d.engine.Submit(context.Background(), m); err != nil {
				d.log.Error("submit with attachments failed", "error", err, "message", m.ExternalID)
			}
		}(msg)
		return nil
	}

	inserted, err := d.engine.Submit(ctx, msg)
	if err != nil {
		if errors.Is(err, core.ErrRateLimited) {
			if d.opts.Client != nil {
				_, _ = d.opts.Client.SendText(ctx, msg.Chat.ID, msg.ExternalID, "请求太频繁，请稍后再试。")
			}
			return nil
		}
		return err
	}
	if inserted {
		if d.opts.OnAccepted != nil {
			go d.opts.OnAccepted(context.Background(), msg)
		}
		d.log.Info("feishu message accepted",
			"message", msg.ExternalID, "chat", msg.Chat.ID, "kind", msg.Chat.Kind,
			"sender", msg.Sender.OpenID, "type", msg.MsgType, "chars", len(msg.Text))
	} else {
		d.log.Info("feishu duplicate message ignored", "message", msg.ExternalID)
	}
	return nil
}

// handleCommand 处理文本命令，不进入队列。
func (d *Dispatcher) handleCommand(ctx context.Context, msg channel.Inbound) {
	if d.opts.Client == nil {
		return
	}
	conv := msg.Tenant + ":" + msg.Chat.ID + ":" + msg.Sender.OpenID
	fields := strings.Fields(strings.TrimSpace(msg.Text))
	cmd := fields[0]
	var reply string
	switch cmd {
	case "/help":
		reply = "可用命令：\n/status 当前状态\n/model 当前模型\n/stop 停止当前处理\n/clear 取消排队消息\n/reset 停止并清空\n/review 个人回顾（仅私聊）\n/search 公开关键词 联网搜索（请勿发送内部信息）"
	case "/model":
		reply = fmt.Sprintf("当前模型：%s\n网关：%s", d.opts.ModelName, d.opts.ModelBaseURL)
	case "/status":
		queued, runID := d.engine.Status(conv)
		state := "空闲"
		if runID != "" {
			state = "处理中（" + runID + "）"
		}
		reply = fmt.Sprintf("当前状态：%s，排队 %d 条", state, queued)
	case "/stop":
		if d.engine.Stop(conv) {
			reply = "已请求停止当前处理。"
		} else {
			reply = "当前没有正在处理的批次。"
		}
	case "/clear":
		if n := d.engine.Clear(conv); n > 0 {
			reply = fmt.Sprintf("已取消 %d 条排队消息。", n)
		} else {
			reply = "没有排队中的消息。"
		}
	case "/reset":
		d.engine.Reset(conv)
		reply = "已停止当前处理、清空排队，并开启新的会话上下文。"
	default:
		reply = "未知命令，发送 /help 查看可用命令。"
	}
	if _, err := d.opts.Client.SendText(ctx, msg.Chat.ID, msg.ExternalID, reply); err != nil {
		d.log.Warn("command reply failed", "error", err, "command", cmd)
	}
}

var unsafePath = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// fetchAttachments 把附件流式下载到本地并回填路径。
//
// @remarks 单个附件失败只记录日志，消息仍会入队；模型会看到"未下载成功"。
// maxAttachmentBytes 是单个附件的下载上限。
//
// @remarks 与官网发布技能的 ZIP 上限（128 MiB）对齐；超过上限直接拒绝落盘，
// 避免把超大文件写满数据卷。
const maxAttachmentBytes = 128 << 20

// errAttachmentTooLarge 表示下载超过上限。
var errAttachmentTooLarge = errors.New("附件超过 128 MiB 上限")

// limitedWriter 在写入超过上限时返回错误，用于截断过大的下载。
type limitedWriter struct {
	W       io.Writer
	Remain  int64
	tooMany bool
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.Remain <= 0 {
		l.tooMany = true
		return 0, errAttachmentTooLarge
	}
	if int64(len(p)) > l.Remain {
		n, _ := l.W.Write(p[:l.Remain])
		l.Remain -= int64(n)
		l.tooMany = true
		return n, errAttachmentTooLarge
	}
	n, err := l.W.Write(p)
	l.Remain -= int64(n)
	return n, err
}

func (d *Dispatcher) fetchAttachments(ctx context.Context, msg *channel.Inbound) {
	for i := range msg.Attachments {
		a := &msg.Attachments[i]
		if a.FileKey == "" {
			continue
		}
		sourceID := a.MessageID
		if sourceID == "" {
			sourceID = msg.ExternalID
		}
		dir := filepath.Join(d.opts.AttachmentsDir, unsafePath.ReplaceAllString(sourceID, "_"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			d.log.Error("create attachment dir failed", "error", err)
			continue
		}
		name := unsafePath.ReplaceAllString(a.Name, "_")
		if name == "" {
			name = unsafePath.ReplaceAllString(a.FileKey, "_")
		}
		index := a.Index
		if index == 0 && i != 0 {
			index = i
		}
		path := filepath.Join(dir, fmt.Sprintf("%d_%s", index, name))
		file, err := os.Create(path)
		if err != nil {
			d.log.Error("create attachment failed", "error", err, "path", path)
			continue
		}
		hasher := sha256.New()
		limited := &limitedWriter{W: io.MultiWriter(file, hasher), Remain: maxAttachmentBytes}
		n, err := d.opts.Client.DownloadResource(ctx, sourceID, a.FileKey, a.Kind, limited)
		closeErr := file.Close()
		if err != nil || closeErr != nil || limited.tooMany {
			_ = os.Remove(path)
			d.log.Warn("download attachment failed", "message", sourceID, "file", a.Name, "error", err)
			continue
		}
		// 飞书不告诉我们图片真实格式（image_key 无扩展名），按内容纠正后缀，
		// 避免文件名写 .png 而实际是 JPEG 这类误导。
		if a.Kind == "image" {
			if mime := sniffImageMime(path); mime != "" {
				if fixed := withImageExt(path, mime); fixed != path {
					if err := os.Rename(path, fixed); err == nil {
						path = fixed
					}
				}
				a.Mime = mime
			}
		}
		a.Path = path
		a.Size = n
		a.SHA256 = hex.EncodeToString(hasher.Sum(nil))
		d.log.Info("attachment saved", "message", sourceID, "name", filepath.Base(path), "bytes", n, "sha256", a.SHA256[:12])
	}
}

// sniffImageMime 按文件头判断图片真实类型。
//
// @remarks 与 pi 的判定保持一致（JPEG/PNG/GIF/WebP/BMP），
// 这样落盘扩展名和模型实际识别到的类型不会互相矛盾。
func sniffImageMime(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	head := make([]byte, 16)
	n, err := io.ReadFull(file, head)
	if err != nil && n < 4 {
		return ""
	}
	head = head[:n]
	switch {
	case len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF:
		return "image/jpeg"
	case len(head) >= 16 && string(head[1:4]) == "PNG" && string(head[12:16]) == "IHDR":
		return "image/png"
	case len(head) >= 6 && (string(head[:6]) == "GIF87a" || string(head[:6]) == "GIF89a"):
		return "image/gif"
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return "image/webp"
	case len(head) >= 2 && head[0] == 'B' && head[1] == 'M':
		return "image/bmp"
	default:
		return ""
	}
}

// withImageExt 把扩展名改成与真实类型一致。
func withImageExt(path, mime string) string {
	ext := map[string]string{
		"image/jpeg": ".jpg",
		"image/png":  ".png",
		"image/gif":  ".gif",
		"image/webp": ".webp",
		"image/bmp":  ".bmp",
	}[mime]
	if ext == "" {
		return path
	}
	return strings.TrimSuffix(path, filepath.Ext(path)) + ext
}

func (d *Dispatcher) isAdmin(openID string) bool {
	_, ok := d.adminUsers[openID]
	return ok
}

func (d *Dispatcher) allowed(msg channel.Inbound) (bool, string) {
	if len(d.allowedChats) > 0 {
		if _, ok := d.allowedChats[msg.Chat.ID]; !ok {
			return false, "chat_not_allowed"
		}
	}
	if len(d.allowedUsers) > 0 && !msg.AdminIntervention {
		if _, ok := d.allowedUsers[msg.Sender.OpenID]; !ok {
			return false, "sender_not_allowed"
		}
	}
	if !msg.AdminIntervention && d.opts.RequireMention && msg.Chat.Kind != "p2p" && !msg.MentionsBot {
		if _, ok := d.mentionFree[msg.Chat.ID]; !ok {
			return false, "group_message_without_mention"
		}
	}
	return true, ""
}

func toSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		if item != "" {
			out[item] = struct{}{}
		}
	}
	return out
}
