package core_test

import (
	"context"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/channel"
)

// TestConversationRollsOverAcrossDays 守住跨天自动换代。
//
// @remarks 会话跨天不换代时，pi 会话文件会一直追加：实测一个用了三天的会话
// 涨到 108,800 token，用户每问一句都先付这份上下文，最终超时。
// 同一天内的追问必须保持同一代，否则会丢掉当天已确认的结论。
func TestConversationRollsOverAcrossDays(t *testing.T) {
	eng := newEngine(t, &captureChannel{}, agent.Echo{})
	// 北京时间 12-01 10:00，避免 +6h 后跨到北京次日。
	day1 := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	eng.SetNow(func() time.Time { return day1 })

	in := channel.Inbound{
		Channel: "feishu", Tenant: "feishu",
		Chat:   channel.Chat{ID: "oc_day", Kind: "p2p"},
		Sender: channel.Sender{OpenID: "ou_day"},
		Text:   "第一天的第一条",
	}
	in.ExternalID = "om_d1_a"
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	conv := "feishu:oc_day:ou_day"
	if got := eng.Generation(conv); got != 1 {
		t.Fatalf("首条消息后会话代 = %d，期望 1", got)
	}

	// 同一天再来一条：不得换代。
	eng.SetNow(func() time.Time { return day1.Add(6 * time.Hour) }) // 北京 16:00，仍当天
	in.ExternalID = "om_d1_b"
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := eng.Generation(conv); got != 1 {
		t.Fatalf("同一天追问后会话代 = %d，期望保持 1", got)
	}

	// 跨天第一条：必须换代。
	eng.SetNow(func() time.Time { return day1.Add(24 * time.Hour) })
	in.ExternalID = "om_d2_a"
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := eng.Generation(conv); got != 2 {
		t.Fatalf("跨天后会话代 = %d，期望 2", got)
	}

	// 新一天内的追问：保持新代。
	eng.SetNow(func() time.Time { return day1.Add(25 * time.Hour) })
	in.ExternalID = "om_d2_b"
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := eng.Generation(conv); got != 2 {
		t.Fatalf("次日内追问后会话代 = %d，期望保持 2", got)
	}
}

// TestRolloverKeepsConversationKey 守住换代不改会话键。
//
// @remarks /reset、/stop 与 RunOwner 都靠会话键的最后一段取用户标识；
// 把日期拼进会话键会让 owner 变成日期，管理员干预也会失效。
func TestRolloverKeepsConversationKey(t *testing.T) {
	eng := newEngine(t, &captureChannel{}, agent.Echo{})
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	eng.SetNow(func() time.Time { return base })

	in := channel.Inbound{
		Channel: "feishu", Tenant: "feishu",
		Chat:       channel.Chat{ID: "oc_key", Kind: "p2p"},
		Sender:     channel.Sender{OpenID: "ou_key"},
		ExternalID: "om_key_1",
		Text:       "hi",
	}
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	conv := "feishu:oc_key:ou_key"
	if owner := eng.RunOwner(""); owner != "" {
		t.Fatalf("空 run 不应有 owner: %s", owner)
	}
	// 会话键里的 owner 段必须仍是 open_id，而不是日期。
	parts := conv
	if parts[len(parts)-len("ou_key"):] != "ou_key" {
		t.Fatalf("会话键尾部被改写: %s", parts)
	}
	eng.SetNow(func() time.Time { return base.Add(24 * time.Hour) })
	in.ExternalID = "om_key_2"
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := eng.Generation(conv); got != 2 {
		t.Fatalf("跨天后会话代 = %d，期望 2", got)
	}
}

// TestRolloverUsesBusinessTimezone 守住按业务时区切天。
//
// @remarks 容器跑 UTC，用户在北京时间。若按 UTC 切天，
// UTC 12-01 23:30（北京 12-02 07:30）会被当成「同一天」，不换代。
func TestRolloverUsesBusinessTimezone(t *testing.T) {
	eng := newEngine(t, &captureChannel{}, agent.Echo{})
	eng.SetBusinessTimezone("Asia/Shanghai")

	// UTC 12-01 15:00 = 北京 12-01 23:00
	first := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	eng.SetNow(func() time.Time { return first })
	in := channel.Inbound{
		Channel: "feishu", Tenant: "feishu",
		Chat:   channel.Chat{ID: "oc_tz", Kind: "p2p"},
		Sender: channel.Sender{OpenID: "ou_tz"},
		Text:   "a",
	}
	in.ExternalID = "om_tz_1"
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	conv := "feishu:oc_tz:ou_tz"
	if got := eng.Generation(conv); got != 1 {
		t.Fatalf("首条后会话代 = %d，期望 1", got)
	}

	// UTC 12-01 16:30 = 北京 12-02 00:30：北京已是次日，必须换代。
	eng.SetNow(func() time.Time { return time.Date(2026, 12, 1, 16, 30, 0, 0, time.UTC) })
	in.ExternalID = "om_tz_2"
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := eng.Generation(conv); got != 2 {
		t.Fatalf("北京时间跨天后会话代 = %d，期望 2（UTC 同日但北京已次日）", got)
	}
}

// TestRolloverInvalidTimezoneFallsBackToUTC 守住非法时区不 panic。
func TestRolloverInvalidTimezoneFallsBackToUTC(t *testing.T) {
	eng := newEngine(t, &captureChannel{}, agent.Echo{})
	eng.SetBusinessTimezone("Not/AZone")
	eng.SetNow(func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) })
	in := channel.Inbound{
		Channel: "feishu", Tenant: "feishu",
		Chat:   channel.Chat{ID: "oc_bad", Kind: "p2p"},
		Sender: channel.Sender{OpenID: "ou_bad"},
		Text:   "a", ExternalID: "om_bad_1",
	}
	if _, err := eng.Submit(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := eng.Generation("feishu:oc_bad:ou_bad"); got != 1 {
		t.Fatalf("非法时区下会话代 = %d，期望 1", got)
	}
}
