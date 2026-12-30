// Package feishu 实现飞书通道的协议转换、发送与事件入口。
package feishu

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/moying/agenthub/internal/channel"
)

// Header 是飞书事件头。
type Header struct {
	EventID    string `json:"event_id"`
	EventType  string `json:"event_type"`
	CreateTime string `json:"create_time"`
	Token      string `json:"token"`
	AppID      string `json:"app_id"`
	TenantKey  string `json:"tenant_key"`
}

// Mention 是一次 @。
type Mention struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	ID   struct {
		OpenID  string `json:"open_id"`
		UnionID string `json:"union_id"`
		UserID  string `json:"user_id"`
	} `json:"id"`
}

// Message 是飞书消息体。
type Message struct {
	MessageID   string    `json:"message_id"`
	ChatID      string    `json:"chat_id"`
	ChatType    string    `json:"chat_type"`
	MessageType string    `json:"message_type"`
	Content     string    `json:"content"`
	ParentID    string    `json:"parent_id"`
	RootID      string    `json:"root_id"`
	CreateTime  string    `json:"create_time"`
	Mentions    []Mention `json:"mentions"`
}

// EventBody 是事件正文。
type EventBody struct {
	Sender struct {
		SenderID struct {
			OpenID  string `json:"open_id"`
			UnionID string `json:"union_id"`
			UserID  string `json:"user_id"`
		} `json:"sender_id"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Message Message `json:"message"`
}

// Payload 是事件回调的完整载荷。
type Payload struct {
	Type      string    `json:"type"`
	Challenge string    `json:"challenge"`
	Token     string    `json:"token"`
	Schema    string    `json:"schema"`
	Header    Header    `json:"header"`
	Event     EventBody `json:"event"`
}

// IsURLVerification 判断是否为回调地址校验请求。
func (p *Payload) IsURLVerification() bool {
	return p.Type == "url_verification" || p.Challenge != ""
}

// ParseMessage 把消息事件转换为标准入站消息。
//
// @param botOpenID 机器人自身的 open_id；为空时把任意 @ 视为 @机器人
// @returns ok 为 false 表示不是需要处理的消息事件（非消息事件、机器人自己发的）
func ParseMessage(p *Payload, botOpenID string) (channel.Inbound, bool) {
	if p.Header.EventType != "im.message.receive_v1" {
		return channel.Inbound{}, false
	}
	if p.Event.Sender.SenderType == "app" {
		return channel.Inbound{}, false
	}
	msg := p.Event.Message
	if msg.MessageID == "" || msg.ChatID == "" {
		return channel.Inbound{}, false
	}

	text, attachments := extractContent(msg)
	// 附件必须带上所属消息 ID 与消息内序号：引用消息的附件原消息是另一条。
	for i := range attachments {
		attachments[i].MessageID = msg.MessageID
		attachments[i].Index = i
	}
	mentionsBot := false
	if len(msg.Mentions) > 0 {
		if botOpenID == "" {
			mentionsBot = true
		} else {
			for _, m := range msg.Mentions {
				if m.ID.OpenID == botOpenID {
					mentionsBot = true
					break
				}
			}
		}
	}
	if msg.ChatType == "p2p" {
		mentionsBot = true
	}

	tenant := p.Header.TenantKey
	if tenant == "" {
		tenant = p.Header.AppID
	}

	return channel.Inbound{
		Channel:      "feishu",
		Tenant:       tenant,
		ExternalID:   msg.MessageID,
		SentAt:       parseMillis(msg.CreateTime),
		Sender:       channel.Sender{OpenID: p.Event.Sender.SenderID.OpenID},
		Chat:         channel.Chat{ID: msg.ChatID, Kind: msg.ChatType, Name: ""},
		Text:         text,
		MsgType:      msg.MessageType,
		MentionsBot:  mentionsBot,
		ParentID:     msg.ParentID,
		Attachments:  attachments,
		RawEventType: p.Header.EventType,
	}, true
}

func extractContent(msg Message) (string, []channel.Attachment) {
	switch msg.MessageType {
	case "text":
		var c struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(msg.Content), &c); err != nil {
			return "", nil
		}
		return stripMentions(c.Text, msg.Mentions), nil

	case "post":
		text, attachments := parsePost(msg.Content)
		return text, attachments

	case "image":
		var c struct {
			ImageKey string `json:"image_key"`
		}
		_ = json.Unmarshal([]byte(msg.Content), &c)
		return "[图片]", []channel.Attachment{{Kind: "image", FileKey: c.ImageKey, Name: imageName(c.ImageKey)}}

	case "file":
		var c struct {
			FileKey  string `json:"file_key"`
			FileName string `json:"file_name"`
		}
		_ = json.Unmarshal([]byte(msg.Content), &c)
		return fmt.Sprintf("[文件：%s]", c.FileName), []channel.Attachment{{Kind: "file", FileKey: c.FileKey, Name: c.FileName}}

	case "audio":
		var c struct {
			FileKey string `json:"file_key"`
		}
		_ = json.Unmarshal([]byte(msg.Content), &c)
		return "[语音]", []channel.Attachment{{Kind: "audio", FileKey: c.FileKey}}

	case "media":
		var c struct {
			FileKey  string `json:"file_key"`
			FileName string `json:"file_name"`
		}
		_ = json.Unmarshal([]byte(msg.Content), &c)
		return "[视频]", []channel.Attachment{{Kind: "media", FileKey: c.FileKey, Name: c.FileName}}

	case "merge_forward":
		var c struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
		}
		_ = json.Unmarshal([]byte(msg.Content), &c)
		text := strings.TrimSpace(c.Title)
		if summary := strings.TrimSpace(c.Summary); summary != "" {
			if text != "" {
				text += "\n" + summary
			} else {
				text = summary
			}
		}
		if text == "" {
			text = "[合并转发]"
		}
		return text, nil

	case "sticker":
		var c struct {
			FileKey string `json:"file_key"`
		}
		_ = json.Unmarshal([]byte(msg.Content), &c)
		return "[表情包]", []channel.Attachment{{Kind: "image", FileKey: c.FileKey}}

	default:
		return fmt.Sprintf("[暂不支持的消息类型：%s]", msg.MessageType), nil
	}
}

type postBody struct {
	Title   string          `json:"title"`
	Content [][]postElement `json:"content"`
}

type postElement struct {
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Href     string `json:"href"`
	UserID   string `json:"user_id"`
	ImageKey string `json:"image_key"`
	FileName string `json:"file_name"`
	FileKey  string `json:"file_key"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

// 飞书粘贴带样式的文字也会生成 post。两个版本都只允许文字，防止
// parsePost 忽略无法识别的节点后把混合消息误当成回顾命令。
func reviewTextPost(m Message) bool {
	if m.MessageType != "post" || m.ChatType != "p2p" || m.ParentID != "" || m.RootID != "" || len(m.Mentions) > 0 {
		return false
	}
	var p struct {
		postBody
		V2 [][]postElement `json:"content_v2"`
	}
	if json.Unmarshal([]byte(m.Content), &p) != nil || len(p.Content) == 0 {
		return false
	}
	var original string
	for i, lines := range [][][]postElement{p.Content, p.V2} {
		if i == 1 && lines == nil {
			continue
		}
		var b strings.Builder
		for _, line := range lines {
			for _, e := range line {
				if e.Tag != "text" || e.Href != "" || e.UserID != "" || e.FileKey != "" || e.ImageKey != "" {
					return false
				}
				b.WriteString(e.Text)
			}
			b.WriteByte('\n')
		}
		if i == 1 && b.String() != original {
			return false
		}
		original = b.String()
	}
	return strings.TrimSpace(original) != ""
}

// parsePost 把富文本消息拆成纯文本与附件。
//
// @remarks 图片拖进输入框发送时飞书会发 post 而不是 image，图片只出现在
// content 的 img 标签里；只取 text 会把图片整条丢掉。
// @returns 文本与按出现顺序排列的图片附件
func parsePost(raw string) (string, []channel.Attachment) {
	var p postBody
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return "[富文本]", nil
	}
	var b strings.Builder
	var attachments []channel.Attachment
	if p.Title != "" {
		b.WriteString(p.Title)
		b.WriteString("\n")
	}
	for _, line := range p.Content {
		for _, el := range line {
			switch el.Tag {
			case "text":
				b.WriteString(el.Text)
			case "a":
				b.WriteString(el.Text)
				if el.Href != "" {
					b.WriteString("(" + el.Href + ")")
				}
			case "at":
				if el.UserID != "" {
					b.WriteString("@")
				}
			case "img":
				b.WriteString("[图片]")
				if el.ImageKey != "" {
					attachments = append(attachments, channel.Attachment{
						Kind: "image", FileKey: el.ImageKey, Name: imageName(el.ImageKey),
					})
				}
			case "media":
				b.WriteString("[视频]")
				if el.FileKey != "" {
					attachments = append(attachments, channel.Attachment{
						Kind: "media", FileKey: el.FileKey, Name: el.FileName,
					})
				}
			case "file":
				label := el.FileName
				if label == "" {
					label = el.FileKey
				}
				b.WriteString("[文件：" + label + "]")
				if el.FileKey != "" {
					attachments = append(attachments, channel.Attachment{
						Kind: "file", FileKey: el.FileKey, Name: el.FileName,
					})
				}
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()), attachments
}

// imageName 给没有文件名的图片补一个可读名。
//
// @remarks 附件落盘文件名会拼上序号，这里只需要保证有区分度与图片扩展名，
// 让 pi 的 read 工具能按内容嗅探出 MIME。
func imageName(imageKey string) string {
	if imageKey == "" {
		return "image.png"
	}
	return imageKey + ".png"
}

func stripMentions(text string, mentions []Mention) string {
	for _, m := range mentions {
		if m.Key != "" {
			text = strings.ReplaceAll(text, m.Key, "")
		}
	}
	return strings.TrimSpace(text)
}

func parseMillis(raw string) time.Time {
	if raw == "" {
		return time.Now()
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Now()
	}
	return time.UnixMilli(ms)
}
