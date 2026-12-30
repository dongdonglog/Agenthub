package learning

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/channel"
	"github.com/moying/agenthub/internal/core"
	"github.com/moying/agenthub/internal/store"
)

func database(t *testing.T) *store.DB {
	t.Helper()
	raw := os.Getenv("AGENTHUB_TEST_DATABASE_URL")
	u, err := url.Parse(raw)
	if err != nil || !strings.HasSuffix(u.Path, "_test") {
		t.Skip("需要独立的 AGENTHUB_TEST_DATABASE_URL（库名以 _test 结尾）")
	}
	ctx := context.Background()
	db, err := store.Open(ctx, raw, 6)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err = store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Pool().Exec(ctx, "TRUNCATE learning_note,learning_user,delivery_state,run_state,message_state,conversation_lease"); err != nil {
		t.Fatal(err)
	}
	return db
}

func inbound(who, text string) channel.Inbound {
	return channel.Inbound{Channel: "feishu", Tenant: "org", Sender: channel.Sender{OpenID: who}, Chat: channel.Chat{Kind: "p2p", ID: "dm-" + who}, MsgType: "text", Text: text}
}

func TestPrivateOnly(t *testing.T) {
	s := &Service{cfg: Config{Channel: "feishu", Users: []string{"a"}}}
	for _, change := range []func(*channel.Inbound){
		func(m *channel.Inbound) { m.AdminIntervention = true }, func(m *channel.Inbound) { m.Chat.Kind = "group" }, func(m *channel.Inbound) { m.Tenant = "" }, func(m *channel.Inbound) { m.ParentID = "ref" }, func(m *channel.Inbound) { m.NoReply = true }, func(m *channel.Inbound) { m.Sender.OpenID = "other" }, func(m *channel.Inbound) { m.MsgType = "post" }, func(m *channel.Inbound) { m.CaseID = "ticket" },
	} {
		m := inbound("a", "/review bind")
		change(&m)
		if owner, reply := s.Handle(context.Background(), m); owner != "" || reply == "" {
			t.Fatal("accepted unsafe command")
		}
	}
}

const first = `{"topic":"任务排队","condition":"没有 Pod","evidence":"资源池已满","conclusion":"资源池不足","next":"查看资源池余量","verified":true,"quiz":"旧练习"}`
const second = `{"topic":"任务一直排队","condition":"已有 Pod","evidence":"GPU 不足","conclusion":"卡不足","next":"看调度事件","verified":true,"quiz":"如何验证？"}`

func TestEvidenceAndDigest(t *testing.T) {
	n, err := extract(first, "没有相关证据")
	if err != nil || n.Verified || n.Evidence != "" {
		t.Fatal("unsupported evidence escaped")
	}
	if _, err = extract("bad", ""); err == nil {
		t.Fatal("malformed response accepted")
	}
	if v, e := extract(`{"skip":true}`, ""); e != nil || v != nil {
		t.Fatal("skip")
	}
	if value := clean("token=should-hide"); strings.Contains(value, "should-hide") {
		t.Fatal("sensitive text")
	}
	s := Service{zone: time.UTC}
	now := time.Now()
	var notes []Note
	for i := 0; i < 5; i++ {
		notes = append(notes, Note{Lesson: Lesson{Topic: fmt.Sprintf("主题%d", i), Verified: true}, ID: int64(i), ChangedAt: now, Favorite: i == 4})
	}
	if digest := s.digest(notes, now); strings.Count(digest, "主题") != 3 || !strings.Contains(digest, "主题4") {
		t.Fatal("digest selection")
	}
	if s.digest(notes, now.AddDate(0, 0, 8)) != "" {
		t.Fatal("sent stale digest")
	}
}

type sink struct{ received []channel.Outbound }

func (c *sink) SendText(_ context.Context, o channel.Outbound) (channel.Receipt, error) {
	if o.PrivateOwner != "" {
		c.received = append(c.received, o)
		return channel.Receipt{}, channel.Ambiguous(errors.New("timeout"))
	}
	return channel.Receipt{}, nil
}

func TestPersonalReviewFlow(t *testing.T) {
	ctx := context.Background()
	db := database(t)
	out := &sink{}
	journal := store.NewJournal(db)
	engine := core.New(agent.Echo{}, out, slog.Default())
	engine.SetJournal(journal)
	calls := 0
	s := New(db, Config{Channel: "feishu", AppID: "app", Timezone: "Asia/Shanghai", Dispatch: engine.DispatchPersisted,
		Distill: func(ctx context.Context, text string) (string, error) {
			calls++
			if strings.Contains(text, "GPU 不足") {
				return second, nil
			}
			return first, nil
		}})
	engine.SetPrivateResolver(s.Resolve)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	k := 0
	submit := func(who, text string, quoted bool) {
		k++
		m := inbound(who, text+"。当前任务已经一直处于排队状态，请帮我排查问题，应该如何判断原因和验证结果？")
		m.ExternalID = fmt.Sprint(k)
		if quoted {
			m.ParentID = "other"
		}
		m.ReviewOwner, _ = s.Handle(ctx, m)
		ok, e := engine.Submit(ctx, m)
		must(e)
		if !ok {
			t.Fatal("not accepted")
		}
	}
	submit("a", "资源池已满", false)
	must(engine.Flush(ctx))
	login := func(name string) User {
		_, _ = s.Handle(ctx, inbound(name, "/review on"))
		_, reply := s.Handle(ctx, inbound(name, "/review bind"))
		parts := strings.Split(reply, "\n")
		code := parts[len(parts)-1]
		sess, e := s.Bind(ctx, code)
		must(e)
		if _, e = s.Bind(ctx, code); e == nil {
			t.Fatal("reused code")
		}
		user, e := s.Authenticate(ctx, sess)
		must(e)
		if !user.Enabled {
			t.Fatal("disabled")
		}
		return user
	}
	a, b := login("a"), login("b")
	submit("a", "资源池已满", false)
	submit("a", "外部转引", true)
	must(engine.Flush(ctx))
	submit("a", "资源池已满", false)
	must(engine.Flush(ctx))
	submit("a", "GPU 不足", false)
	must(engine.Flush(ctx))
	submit("b", "资源池已满", false)
	must(engine.Flush(ctx))
	for i := 0; i < 6; i++ {
		must(s.work(ctx))
	}
	page, e := s.List(ctx, a, "week", "", 0)
	must(e)
	others, e := s.List(ctx, b, "export", "", 0)
	must(e)
	if calls != 3 || len(page.Notes) != 2 || len(others.Notes) != 1 || len(page.Notes[0].Related) != 1 {
		t.Fatalf("calls %d, notes %d/%d", calls, len(page.Notes), len(others.Notes))
	}
	n := page.Notes[1]
	if n.Related[0].Conclusion != "卡不足" || n.Generation != 1 {
		t.Fatal("missing contrast")
	}
	v := true
	edit := Edit{Version: 1, Favorite: &v}
	if !errors.Is(s.Edit(ctx, b, n.ID, edit, false), ErrConflict) {
		t.Fatal("cross-user edit")
	}
	_, reply := s.Handle(ctx, inbound("a", fmt.Sprintf("/review save %d", n.ID)))
	if !strings.Contains(reply, "已收藏") {
		t.Fatal("private bookmark")
	}
	_, reply = s.Handle(ctx, inbound("b", fmt.Sprintf("/review show %d", n.ID)))
	if strings.Contains(reply, "资源池不足") {
		t.Fatal("cross-owner command")
	}
	if !errors.Is(s.Edit(ctx, a, n.ID, edit, false), ErrConflict) {
		t.Fatal("stale version")
	}
	now := time.Now().In(s.zone).Add(time.Second)
	s.now = func() time.Time { return now }
	a.Weekday = int(now.Weekday())
	a.Minute = now.Hour()*60 + now.Minute()
	must(s.Update(ctx, a, a.Settings))
	b.Paused = true
	must(s.Update(ctx, b, b.Settings))
	original := s.cfg.Dispatch
	var key string
	s.cfg.Dispatch = func(ctx context.Context, k string) { key = k }
	must(s.schedule(ctx))
	if key == "" {
		t.Fatal("not scheduled")
	}
	fix := n.Lesson
	fix.Conclusion = "触发并发上限"
	fix.Evidence = "本次并发达到上限"
	fix.Next = "核对本次并发"
	revision := Edit{Version: 2, Correction: &fix}
	if !errors.Is(s.Edit(ctx, b, n.ID, revision, false), ErrConflict) || calls != 3 {
		t.Fatal("unauthorized model call")
	}
	must(s.Edit(ctx, a, n.ID, revision, false))
	must(s.work(ctx))
	_, text := s.Handle(ctx, inbound("a", fmt.Sprintf("/review show %d", n.ID)))
	if calls != 3 || !strings.Contains(text, "本次并发达到上限") || strings.Contains(text, "旧练习") {
		t.Fatal("revision must be readable without generating any quiz")
	}
	if !errors.Is(s.Edit(ctx, a, n.ID, revision, false), ErrConflict) {
		t.Fatal("stale revision")
	}
	if _, e = s.Resolve(ctx, key, b.Chat); e == nil {
		t.Fatal("wrong recipient")
	}
	a.Paused = true
	must(s.Update(ctx, a, a.Settings))
	if _, e = s.Resolve(ctx, key, a.Chat); e == nil {
		t.Fatal("sent while paused")
	}
	a.Paused = false
	must(s.Update(ctx, a, a.Settings))
	s.cfg.Dispatch = original
	must(s.schedule(ctx))
	must(s.schedule(ctx))
	if len(out.received) != 1 || out.received[0].ChatID != a.Chat || !strings.Contains(out.received[0].Text, "触发并发上限") || strings.Contains(out.received[0].Text, "资源池不足") || strings.Contains(out.received[0].Text, "旧练习") {
		t.Fatal("stale, duplicate or missing digest")
	}
	d, e := journal.LoadDelivery(ctx, key)
	must(e)
	if text, err := s.reminder(ctx, a, now.AddDate(0, 0, 1)); err != nil || text != "" {
		t.Fatal("repeated after schedule change")
	}
	if d.State != "ambiguous" || d.Text != "" {
		t.Fatal("delivery must not store content or auto-retry")
	}
	fav, e := s.List(ctx, a, "favorites", "", 0)
	must(e)
	if len(fav.Notes) != 1 || len(fav.Notes[0].Revisions) != 1 || fav.Notes[0].Revisions[0].Conclusion != "资源池不足" {
		t.Fatal("revision history")
	}
	must(s.Edit(ctx, a, n.ID, Edit{Version: 3}, true))
	must(s.Edit(ctx, a, page.Notes[0].ID, Edit{Version: 1, Practice: "muted"}, false))
	must(s.work(ctx))
	if _, e = s.Resolve(ctx, key, a.Chat); e == nil || calls != 3 {
		t.Fatal("removed or muted note reused")
	}
	if _, e = journal.PurgeBefore(ctx, now.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	var count int
	must(db.Pool().QueryRow(ctx, "SELECT count(*) FROM learning_note").Scan(&count))
	if count != 0 {
		t.Fatal("retained expired data")
	}
}

func TestContrastShowsBothChecks(t *testing.T) {
	now := time.Now()
	a := Note{ID: 1, ChangedAt: now, Lesson: Lesson{Topic: "任务排队", Verified: true, Next: "核对池槽位"}}
	b := Note{ID: 2, ChangedAt: now, Lesson: Lesson{Topic: "任务一直排队", Verified: true, Next: "核对单机余量"}}
	digest := selectDigest([]Note{a, b}, now, now.Add(-time.Hour))
	for _, want := range []string{"核对池槽位", "核对单机余量", "对照 #2"} {
		if strings.Count(digest, want) != 1 {
			t.Fatalf("expected one %s", want)
		}
	}
}

func TestDigestIgnoresLegacyQuiz(t *testing.T) {
	const raw = `{"topic":"任务排队","hook":"还有空卡，为什么要等？","condition":"所属池无槽位","evidence":"池内没有空闲槽位","conclusion":"无法取得槽位","next":"核对任务申请量","quiz":"只剩一个槽位能否申请两个？","quizAnswer":"不能，申请超过余量。","verified":true}`
	l, err := extract(raw, "1. 池内没有空闲槽位。")
	if err != nil || !l.Verified {
		t.Fatal("direct statement")
	}
	now := time.Now()
	n := Note{ID: 1, Lesson: *l, ChangedAt: now}
	digest := selectDigest([]Note{n}, now, now.Add(-time.Hour))
	if !strings.Contains(digest, l.Hook) || strings.Contains(digest+describe(n), "只剩一个槽位") || strings.Contains(digest+describe(n), "申请超过余量") {
		t.Fatal("legacy quiz visible")
	}
	if strings.Contains(prompt("", "")+synthesisPrompt([]Note{n}, nil), "quiz") {
		t.Fatal("still asking for quizzes")
	}
	missing, err := extract(raw, "任务在排队，可能是池的问题吗？")
	if err != nil || missing.Verified || missing.Hook != "" {
		t.Fatal("unsupported lesson")
	}
}
