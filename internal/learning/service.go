// Package learning 管理自愿开启的私聊回顾。身份只能来自已验证的通道事件。
package learning

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moying/agenthub/internal/channel"
	"github.com/moying/agenthub/internal/store"
)

type Config struct {
	Channel, AppID, Timezone string
	Users, Chats             []string
	Distill                  func(context.Context, string) (string, error)
	Dispatch                 func(context.Context, string)
	Reachable                func(chat, owner string) bool
}

type Service struct {
	db    *store.DB
	cfg   Config
	scope string
	zone  *time.Location
	now   func() time.Time
}

type Settings struct {
	Enabled bool `json:"enabled"`
	Paused  bool `json:"paused"`
	Weekday int  `json:"weekday"`
	Minute  int  `json:"minute"`
}

type User struct {
	Settings
	Owner  string `json:"-"`
	Sender string `json:"-"`
	Chat   string `json:"-"`
}

var ErrUnavailable = errors.New("个人回顾不可用")
var ErrInvalid = errors.New("请检查回顾内容或时间")
var ErrConflict = errors.New("经验已更新或不可用，请刷新后重试")

func New(db *store.DB, c Config) *Service {
	if db == nil || c.Channel == "" || c.AppID == "" {
		return nil
	}
	if c.Timezone == "" {
		c.Timezone = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		loc = time.UTC
	}
	return &Service{db: db, cfg: c, scope: hash(c.Channel, c.AppID), zone: loc, now: time.Now}
}

func hash(values ...string) string {
	b, _ := json.Marshal(values)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func randomCode() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Service) allowed(sender, chat string) bool {
	return sender != "" && chat != "" && (len(s.cfg.Users) == 0 || slices.Contains(s.cfg.Users, sender)) && (len(s.cfg.Chats) == 0 || slices.Contains(s.cfg.Chats, chat))
}

const help = `/review on 开启私聊提炼与每周提醒
/review off 关闭
/review week 看近期新判断
/review library 查看跨周主题
/review show 编号 看最新版
/review save 编号 收藏
/review mute 编号 不再推荐
/review bind 绑定后台（收藏、纠正、暂停或删除）
/review logout 解除后台绑定`

// Handle 不把个人命令写入会话。普通消息返回归属标记，入库时再校验订阅。
func (s *Service) Handle(ctx context.Context, m channel.Inbound) (string, string) {
	f := strings.Fields(m.Text)
	if len(f) == 0 {
		return "", ""
	}
	command := strings.EqualFold(f[0], "/review")
	if s == nil || m.Channel != s.cfg.Channel || m.Tenant == "" || m.Chat.Kind != "p2p" || !s.allowed(m.Sender.OpenID, m.Chat.ID) ||
		m.AdminIntervention || m.ParentID != "" || len(m.Attachments) > 0 || m.MsgType != "text" || m.CaseID != "" || m.NoReply {
		if command {
			return "", "请使用已接入个人回顾的机器人私聊，直接发送纯文本命令。"
		}
		return "", ""
	}
	owner := hash(s.scope, m.Tenant, m.Sender.OpenID, m.Chat.ID)
	if !command {
		if strings.HasPrefix(f[0], "/") || s.cfg.Distill == nil {
			return "", ""
		}
		return owner, ""
	}
	if len(f) == 1 {
		return owner, help
	}
	reply, err := s.command(ctx, owner, m, f[1:])
	if err != nil {
		return owner, "暂时无法读取个人回顾，请稍后再试。"
	}
	return owner, reply
}

func (s *Service) command(ctx context.Context, owner string, m channel.Inbound, f []string) (string, error) {
	pool := s.db.Pool()
	_, err := pool.Exec(ctx, `INSERT INTO learning_user(owner,scope,sender,chat_id) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, owner, s.scope, m.Sender.OpenID, m.Chat.ID)
	if err != nil {
		return "", err
	}
	u, err := s.user(ctx, owner, "")
	if err != nil {
		return "", err
	}
	switch f[0] {
	case "on", "off":
		u.Enabled = f[0] == "on"
		err = s.Update(ctx, u, u.Settings)
		if !u.Enabled {
			return "已关闭私聊提炼和每周提醒。已有经验可在后台查看或删除。", err
		}
		if s.cfg.Distill == nil {
			return "已开启，目前没有可用的提炼模型。", err
		}
		return "已开启。只提炼之后的私聊文字问答，使用当前模型。发送 /review bind 绑定后台调整提醒。", err
	case "bind":
		code, e := randomCode()
		if e != nil {
			return "", e
		}
		_, err = pool.Exec(ctx, `UPDATE learning_user SET bind_hash=$2,bind_until=now()+interval '5 minutes' WHERE owner=$1`, owner, hash(code))
		return "在后台「系统 → 历史会话 → 个人回顾」输入下方一次性绑定码。5 分钟内有效，请勿转发。\n" + code, err
	case "logout":
		_, err = pool.Exec(ctx, `UPDATE learning_user SET bind_hash=NULL,session_hash=NULL WHERE owner=$1`, owner)
		return "已解除后台绑定。", err
	case "library", "week", "show", "save", "mute":
		notes, e := s.notes(ctx, u)
		if e != nil {
			return "", e
		}
		if f[0] == "library" || f[0] == "week" {
			now := s.now()
			after := time.Time{}
			if f[0] == "week" {
				after = now.In(s.zone).AddDate(0, 0, -7)
			}
			cs := s.chapters(ctx, u, notes, now, after)
			if f[0] == "library" {
				lines := []string{"个人知识体系"}
				for _, c := range cs {
					line := fmt.Sprintf("#%d %s（%d 条经验）", c.Anchor, c.Title, len(c.ids()))
					line += "\n" + c.Principle
					lines = append(lines, line)
				}
				if len(cs) == 0 {
					return "暂时没有可用的知识主题。", nil
				}
				return strings.Join(lines, "\n\n"), nil
			}
			if len(cs) > 0 {
				return renderStudy(cs), nil
			}
		}
		if f[0] != "week" {
			if len(f) == 2 {
				for _, n := range notes {
					if strconv.FormatInt(n.ID, 10) == strings.TrimPrefix(f[1], "#") {
						return s.noteCommand(ctx, u, n, f[0])
					}
				}
			}
			return "请在命令后填写本人仍可访问的经验编号。", nil
		}
		text := s.digest(s.ungrouped(ctx, u, notes, s.now()), s.now())
		if text == "" {
			text = "近七天没有适合推荐的经验。发送 /review library 查看已积累的主题。"
		}
		return text, nil
	}
	return help, nil
}

func (s *Service) user(ctx context.Context, owner, session string) (User, error) {
	var u User
	err := s.db.Pool().QueryRow(ctx, `SELECT owner,sender,chat_id,enabled,paused,weekday,minute FROM learning_user
 WHERE scope=$1 AND (owner=$2 OR (session_hash=$3 AND session_until>now()))`, s.scope, owner, session).Scan(&u.Owner, &u.Sender, &u.Chat, &u.Enabled, &u.Paused, &u.Weekday, &u.Minute)
	if err != nil || !s.allowed(u.Sender, u.Chat) {
		return User{}, ErrUnavailable
	}
	return u, nil
}

func (s *Service) Bind(ctx context.Context, code string) (string, error) {
	if len(code) != 32 {
		return "", ErrInvalid
	}
	session, err := randomCode()
	if err != nil {
		return "", err
	}
	var owner string
	err = s.db.Pool().QueryRow(ctx, `UPDATE learning_user SET bind_hash=NULL,bind_until=NULL,session_hash=$3,session_until=now()+interval '12 hours'
 WHERE scope=$1 AND bind_hash=$2 AND bind_until>now() RETURNING owner`, s.scope, hash(code), hash(session)).Scan(&owner)
	if err != nil {
		return "", ErrUnavailable
	}
	if _, err = s.user(ctx, owner, ""); err != nil {
		return "", err
	}
	return session, nil
}

func (s *Service) Authenticate(ctx context.Context, session string) (User, error) {
	if len(session) != 32 {
		return User{}, ErrUnavailable
	}
	return s.user(ctx, "", hash(session))
}

func (s *Service) Logout(ctx context.Context, session string) error {
	_, err := s.db.Pool().Exec(ctx, `UPDATE learning_user SET session_hash=NULL WHERE scope=$1 AND session_hash=$2`, s.scope, hash(session))
	return err
}

func (s *Service) Update(ctx context.Context, u User, v Settings) error {
	if v.Weekday < 0 || v.Weekday > 6 || v.Minute < 0 || v.Minute >= 1440 {
		return ErrInvalid
	}
	_, err := s.db.Pool().Exec(ctx, `UPDATE learning_user SET enabled=$2,paused=$3,weekday=$4,minute=$5,
 synthesis=CASE WHEN enabled<>$2 THEN NULL ELSE synthesis END, synthesis_due=CASE WHEN enabled<>$2 AND $2 THEN now()+interval '45 seconds' WHEN NOT $2 THEN NULL ELSE synthesis_due END, synthesis_attempts=CASE WHEN enabled<>$2 THEN 0 ELSE synthesis_attempts END,
 since=CASE WHEN enabled<>$2 THEN now() ELSE since END WHERE owner=$1`, u.Owner, v.Enabled, v.Paused, v.Weekday, v.Minute)
	return err
}

func (s *Service) Status() map[string]any {
	if s == nil {
		return map[string]any{"available": false}
	}
	return map[string]any{"available": true, "model": s.cfg.Distill != nil, "timezone": s.zone.String(), "channel": s.cfg.Channel}
}

func (s *Service) weekKey(t time.Time, owner string) string {
	year, week := t.In(s.zone).ISOWeek()
	return fmt.Sprintf("weekly:%s:%04d-%02d", owner, year, week)
}

func (s *Service) noteCommand(ctx context.Context, u User, n Note, cmd string) (string, error) {
	edit := Edit{Version: n.Version}
	message := ""
	switch cmd {
	case "show":
		return describe(n), nil
	case "save":
		v := true
		edit.Favorite = &v
		message = "已收藏"
	case "mute":
		edit.Practice = "muted"
		message = "已停止推荐"
	default:
		return help, nil
	}
	return message + " · " + n.Topic, s.Edit(ctx, u, n.ID, edit, false)
}
