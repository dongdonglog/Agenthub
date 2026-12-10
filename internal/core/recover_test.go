package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/channel"
	"github.com/moying/agenthub/internal/core"
	"github.com/moying/agenthub/internal/store"
)

// TestRecoverStaleRuns 覆盖进程被 kill 后的场景：库里留着 state=running 的运行，
// 没有任何执行者。不回收，卡片会永远停在「处理中」。
func TestRecoverStaleRuns(t *testing.T) {
	url := testDatabaseURL(t)
	ctx := context.Background()
	db, err := store.Open(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `TRUNCATE message_state, run_state, delivery_state, conversation_lease`); err != nil {
		t.Fatal(err)
	}

	journal := store.NewJournal(db)
	now := time.Now()
	stale := &core.Run{
		ID: "run_stale", ConversationID: "aiops:inc_x", ChatID: "oc_chat",
		State: "running", InputIDs: []string{"msg_stale"},
		StartedAt: now.Add(-2 * time.Hour), TraceID: "tr_stale",
	}
	fresh := &core.Run{
		ID: "run_fresh", ConversationID: "aiops:inc_y", ChatID: "oc_chat",
		State: "running", InputIDs: []string{"msg_fresh"},
		StartedAt: now.Add(-time.Minute), TraceID: "tr_fresh",
	}
	done := &core.Run{
		ID: "run_done", ConversationID: "aiops:inc_z", ChatID: "oc_chat",
		State: "completed", InputIDs: []string{"msg_done"}, StartedAt: now.Add(-3 * time.Hour),
	}
	for _, r := range []*core.Run{stale, fresh, done} {
		if err := journal.SaveRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	// 死进程留下的租约：运行被 kill 后不会自己消失，会阻塞该会话的新消息。
	// 回收死运行时必须把它一并清掉，否则消息要等到 TTL 过期才可能被调度。
	if _, err := journal.TryAcquireConversationLease(ctx, stale.ConversationID, "dead-proc#dead", 15*time.Minute); err != nil {
		t.Fatal(err)
	}
	// 活着的运行对应的租约不能被误删。
	if _, err := journal.TryAcquireConversationLease(ctx, fresh.ConversationID, "live-proc#live", 15*time.Minute); err != nil {
		t.Fatal(err)
	}

	ch := &captureChannel{}
	engine := core.New(agent.Echo{}, ch, nil)
	engine.SetJournal(journal)
	engine.SetStaleRunAfter(time.Hour)

	if n := engine.RecoverStaleRuns(ctx); n != 1 {
		t.Fatalf("回收数 = %d, want 1（只回收超时的 running）", n)
	}

	// 超时的被标记为 interrupted，且写入结束时间与原因。
	_, runs, err := journal.LoadRecent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*core.Run{}
	for _, r := range runs {
		byID[r.ID] = r
	}
	if got := byID["run_stale"]; got == nil || got.State != "interrupted" || got.EndedAt.IsZero() {
		t.Fatalf("run_stale = %+v", got)
	}
	if got := byID["run_fresh"]; got == nil || got.State != "running" {
		t.Fatalf("新鲜运行不应被回收: %+v", got)
	}
	if got := byID["run_done"]; got == nil || got.State != "completed" {
		t.Fatalf("终态运行不应被改写: %+v", got)
	}

	// 死运行的租约必须被清掉，活运行的租约必须保留。
	var leased int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM conversation_lease WHERE conversation_id = $1`,
		stale.ConversationID).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != 0 {
		t.Fatalf("死运行的会话租约没有被清除，新消息会被阻塞到 TTL 过期")
	}
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM conversation_lease WHERE conversation_id = $1`,
		fresh.ConversationID).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != 1 {
		t.Fatalf("活运行的租约被误删了")
	}

	// 中断必须有结果说明（不变量：中断/失败都要有说明投递）。
	if ch.count() != 1 {
		t.Fatalf("应投递 1 条中断说明，实际 %d", ch.count())
	}

	// 重复执行不应重复投递。
	if n := engine.RecoverStaleRuns(ctx); n != 0 {
		t.Fatalf("第二次回收数 = %d, want 0", n)
	}
	if ch.count() != 1 {
		t.Fatalf("不应重复投递，实际 %d", ch.count())
	}
}

// TestRecoverStaleRunsInConversationWithLiveRun 覆盖真实踩到的场景：
// 重启后消息被重新排队，同一会话里同时存在「已死的旧运行」和「刚启动的新运行」。
//
// @remarks 旧实现按会话排除，旧运行永远回收不掉，卡片永久停在「处理中」。
// 这里用真实运行路径构造该场景，锁住两件事：
// 旧运行必须被回收；新运行的输入不能被旧运行的回收误标成 stopped。
func TestRecoverStaleRunsInConversationWithLiveRun(t *testing.T) {
	url := testDatabaseURL(t)
	ctx := context.Background()
	db, err := store.Open(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `TRUNCATE message_state, run_state, delivery_state`); err != nil {
		t.Fatal(err)
	}

	journal := store.NewJournal(db)
	presenter := &fakePresenter{}
	blocked := &blockingAgent{started: make(chan struct{}), release: make(chan struct{})}
	engine := core.New(blocked, &captureChannel{}, nil)
	engine.SetJournal(journal)
	engine.SetPresenter(presenter)
	engine.SetStaleRunAfter(time.Minute)

	conv := "aiops:inc_shared"
	if _, err := engine.Submit(ctx, channel.Inbound{
		Channel: "aiops", Tenant: "aiops", ConversationKey: conv,
		ExternalID: "incident:inc_shared:firing",
		Chat:       channel.Chat{ID: "oc_chat", Kind: "group"},
		Sender:     channel.Sender{OpenID: "alertmanager"},
		Text:       "诊断", MsgType: "text", NoReply: true,
	}); err != nil {
		t.Fatal(err)
	}
	flushDone := make(chan struct{})
	go func() { defer close(flushDone); _ = engine.Flush(ctx) }()
	select {
	case <-blocked.started:
	case <-time.After(2 * time.Second):
		t.Fatal("新运行未启动")
	}

	runs := engine.Runs()
	if len(runs) != 1 {
		t.Fatalf("运行数 = %d, want 1", len(runs))
	}
	liveID := runs[0].ID
	sharedInput := runs[0].InputIDs[0]

	// 插入一条同会话、同输入、心跳早已停止的旧运行，卡片还挂着。
	now := time.Now()
	dead := &core.Run{
		ID: "run_dead", ConversationID: conv, ChatID: "oc_chat",
		State: "running", InputIDs: []string{sharedInput},
		StartedAt: now.Add(-10 * time.Minute), HeartbeatAt: now.Add(-10 * time.Minute),
		CardHandle: "om_dead_card", TraceID: "tr_dead",
	}
	if err := journal.SaveRun(ctx, dead); err != nil {
		t.Fatal(err)
	}

	if n := engine.RecoverStaleRuns(ctx); n != 1 {
		t.Fatalf("回收数 = %d, want 1（旧运行必须被回收）", n)
	}

	_, loaded, err := journal.LoadRecent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*core.Run{}
	for _, r := range loaded {
		byID[r.ID] = r
	}
	if got := byID["run_dead"]; got == nil || got.State != "interrupted" {
		t.Fatalf("旧运行应被回收: %+v", got)
	}
	if got := byID[liveID]; got == nil || got.State != "running" {
		t.Fatalf("新运行不应被回收: %+v", got)
	}

	// 旧卡片被关掉。
	if !strings.Contains(presenter.body, "中断") {
		t.Fatalf("旧卡片应写入中断说明，实际 %q", presenter.body)
	}

	// 关键：与仍在执行的新运行共享的输入不能被标成 stopped。
	var status string
	if err := db.Pool().QueryRow(ctx, `SELECT status FROM message_state WHERE id = $1`, sharedInput).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status == "stopped" {
		t.Fatal("共享输入被旧运行的回收误标为 stopped，仍在执行的新运行会被弄坏")
	}
	// 新运行仍可被停止：active 不能被旧运行的回收清掉。
	if !engine.Stop(conv) {
		t.Fatal("新运行的 active 被误清，已无法停止")
	}

	close(blocked.release)
	select {
	case <-flushDone:
	case <-time.After(3 * time.Second):
		t.Fatal("收尾超时")
	}
}

// TestSweepUnclosedCards 覆盖「运行已结束，但改卡片那步失败」这条路径。
//
// @remarks 只回收 running 是不够的：运行正常结束后如果 Close 卡片失败，
// 卡片同样会停在「处理中」。巡检必须持续重试直到成功。
func TestSweepUnclosedCards(t *testing.T) {
	url := testDatabaseURL(t)
	ctx := context.Background()
	db, err := store.Open(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `TRUNCATE message_state, run_state, delivery_state`); err != nil {
		t.Fatal(err)
	}

	journal := store.NewJournal(db)
	now := time.Now()
	run := &core.Run{
		ID: "run_card", ConversationID: "aiops:inc_card", ChatID: "oc_chat",
		State: "completed", Output: "诊断完成", StartedAt: now.Add(-time.Minute),
		EndedAt: now, TraceID: "tr_card", CardHandle: "card_open_1",
	}
	if err := journal.SaveRun(ctx, run); err != nil {
		t.Fatal(err)
	}

	presenter := &fakePresenter{}
	engine := core.New(agent.Echo{}, &captureChannel{}, nil)
	engine.SetJournal(journal)
	engine.SetPresenter(presenter)

	// 第一次结算失败：卡片仍是「处理中」，且未被标记为已关闭。
	presenter.closeErr = errors.New("feishu 500")
	if n := engine.SweepUnclosedCards(ctx); n != 0 {
		t.Fatalf("失败时收尾数 = %d, want 0", n)
	}
	if pending, err := journal.LoadUnclosedCards(ctx, 10); err != nil || len(pending) != 1 {
		t.Fatalf("失败的卡片应留在待收尾列表: %v %v", pending, err)
	}

	// 恢复后重试成功：卡片写入终态，并从待收尾列表消失。
	presenter.closeErr = nil
	if n := engine.SweepUnclosedCards(ctx); n != 1 {
		t.Fatalf("重试收尾数 = %d, want 1", n)
	}
	if pending, err := journal.LoadUnclosedCards(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("收尾后不应再有待处理卡片: %v %v", pending, err)
	}
	if !strings.Contains(presenter.body, "诊断完成") {
		t.Fatalf("卡片应写入运行输出，实际 body = %q", presenter.body)
	}
}

// TestCardFallbackDoesNotRepeatDeliveredOutput 守住「卡片收不了尾别重发全文」。
//
// @remarks 钉死的坑：已完成的运行如果一直改不动卡片，补发逻辑会把整篇输出
// 当新消息再发一次。实测一条 4263 字的巡检报告被这样重复投递过。
// 结果已投递时只能发一句定位提示。
func TestCardFallbackDoesNotRepeatDeliveredOutput(t *testing.T) {
	url := testDatabaseURL(t)
	ctx := context.Background()
	db, err := store.Open(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `TRUNCATE message_state, run_state, delivery_state`); err != nil {
		t.Fatal(err)
	}

	journal := store.NewJournal(db)
	now := time.Now()
	const longOutput = "## 一、结论\n核心差距是统一账本、准入配额、闭环反馈三件事都没做。"
	run := &core.Run{
		ID: "run_dup", ConversationID: "aiops:inc_dup", ChatID: "oc_chat",
		State: "completed", Output: longOutput, StartedAt: now.Add(-time.Minute),
		EndedAt: now, TraceID: "tr_dup", CardHandle: "card_open_dup",
	}
	if err := journal.SaveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	// 结果已经成功投递过
	if err := journal.SaveDelivery(ctx, &core.Delivery{
		RunID: "run_dup", IdempotencyKey: "run_dup:result", ChatID: "oc_chat",
		Text: longOutput, State: "sent", CreatedAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	presenter := &fakePresenter{closeErr: errors.New("feishu 500")}
	engine := core.New(agent.Echo{}, &captureChannel{}, nil)
	engine.SetJournal(journal)
	engine.SetPresenter(presenter)
	if err := engine.Restore(ctx); err != nil {
		t.Fatal(err)
	}

	// 一直失败，直到放弃重试并走补发路径
	for i := 0; i < 25; i++ {
		engine.SweepUnclosedCards(ctx)
	}

	delivered := engine.Deliveries()
	var fallback *core.Delivery
	for _, d := range delivered {
		if d.IdempotencyKey == "interrupted:run_dup" {
			fallback = d
		}
	}
	if fallback == nil {
		t.Fatal("放弃收尾时应补发一条说明")
	}
	if strings.Contains(fallback.Text, "统一账本") {
		t.Fatalf("不应重发已投递的正文: %q", fallback.Text)
	}
	if !strings.Contains(fallback.Text, "run_dup") {
		t.Fatalf("补发内容应带运行 ID 便于定位: %q", fallback.Text)
	}
}

// TestSweepSettlesOversizedCard 守住「正文超限的卡片要一次收尾，不能无限重试」。
//
// @remarks 钉死的坑：结果超过卡片上限时，presenter 会把卡片改写成摘要并返回
// ErrCardBodyTooLong；巡检却把它当普通失败，每 20 秒重试一次，
// 线上同一张卡片累计重试了 26,415 次。
func TestSweepSettlesOversizedCard(t *testing.T) {
	url := testDatabaseURL(t)
	ctx := context.Background()
	db, err := store.Open(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `TRUNCATE message_state, run_state, delivery_state`); err != nil {
		t.Fatal(err)
	}

	journal := store.NewJournal(db)
	now := time.Now()
	if err := journal.SaveRun(ctx, &core.Run{
		ID: "run_long", ConversationID: "aiops:inc_long", ChatID: "oc_chat",
		State: "completed", Output: strings.Repeat("长", 5000), StartedAt: now.Add(-time.Minute),
		EndedAt: now, TraceID: "tr_long", CardHandle: "card_long",
	}); err != nil {
		t.Fatal(err)
	}

	engine := core.New(agent.Echo{}, &captureChannel{}, nil)
	engine.SetJournal(journal)
	engine.SetPresenter(&fakePresenter{closeErr: core.ErrCardBodyTooLong})

	if n := engine.SweepUnclosedCards(ctx); n != 1 {
		t.Fatalf("超限卡片应收尾 1 张，实际 %d", n)
	}
	pending, err := journal.LoadUnclosedCards(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("收尾后不应再被巡检捞到，实际 %d 张", len(pending))
	}
}

// TestSweepGiveUpIsTerminal 守住「放弃重试后必须落终态」。
//
// @remarks 以前放弃分支只打日志不落库，导致每轮巡检都重新计入 attempts，
// 卡片永远留在待收尾列表里。
func TestSweepGiveUpIsTerminal(t *testing.T) {
	url := testDatabaseURL(t)
	ctx := context.Background()
	db, err := store.Open(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `TRUNCATE message_state, run_state, delivery_state`); err != nil {
		t.Fatal(err)
	}

	journal := store.NewJournal(db)
	now := time.Now()
	if err := journal.SaveRun(ctx, &core.Run{
		ID: "run_giveup", ConversationID: "aiops:inc_giveup", ChatID: "oc_chat",
		State: "completed", Output: "结果", StartedAt: now.Add(-time.Minute),
		EndedAt: now, TraceID: "tr_giveup", CardHandle: "card_giveup",
	}); err != nil {
		t.Fatal(err)
	}

	engine := core.New(agent.Echo{}, &captureChannel{}, nil)
	engine.SetJournal(journal)
	// 持续失败，直到超过重试上限
	engine.SetPresenter(&fakePresenter{closeErr: errors.New("feishu 500")})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		engine.SweepUnclosedCards(ctx)
		if pending, err := journal.LoadUnclosedCards(ctx, 10); err == nil && len(pending) == 0 {
			return // 已落终态
		}
	}

	pending, _ := journal.LoadUnclosedCards(ctx, 10)
	t.Fatalf("放弃重试后应落终态，仍有 %d 张待收尾", len(pending))
}
