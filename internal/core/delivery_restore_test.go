package core_test

import (
	"context"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/channel"
	"github.com/moying/agenthub/internal/core"
	"github.com/moying/agenthub/internal/store"
)

func TestSendingDeliveryBecomesAmbiguousOnRestart(t *testing.T) {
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
	if _, err := db.Pool().Exec(ctx, `TRUNCATE delivery_state, run_artifact, run_trace, message_state, run_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `
		INSERT INTO delivery_state
			(idempotency_key, run_id, chat_id, reply_to, text, state, attempts, created_at, send_started_at)
		VALUES ('run_x:result', 'run_x', 'oc_1', 'om_1', '结果', 'sending', 1, now(), now())`); err != nil {
		t.Fatal(err)
	}

	ch := &captureChannel{}
	journal := store.NewJournal(db)
	engine := core.New(agent.Echo{}, ch, nil)
	engine.SetJournal(journal)
	if err := engine.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if ch.count() != 0 {
		t.Fatalf("歧义投递不应自动重发，实际发送 %d 次", ch.count())
	}
	var state string
	if err := db.Pool().QueryRow(ctx, `SELECT state FROM delivery_state WHERE idempotency_key = 'run_x:result'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "ambiguous" {
		t.Fatalf("state = %s, want ambiguous", state)
	}
	items := engine.DeliveriesFor("run_x")
	if len(items) != 1 || items[0].State != "ambiguous" {
		t.Fatalf("deliveries = %+v", items)
	}
}

func TestSendPersistsSendingBeforeChannelCall(t *testing.T) {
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
	if _, err := db.Pool().Exec(ctx, `TRUNCATE delivery_state, run_artifact, run_trace, message_state, run_state`); err != nil {
		t.Fatal(err)
	}

	ch := &probeChannel{db: db}
	engine := core.New(agent.Echo{}, ch, nil)
	engine.SetJournal(store.NewJournal(db))
	if _, err := engine.Submit(ctx, inbound("om_probe", "你好")); err != nil {
		t.Fatal(err)
	}
	if err := engine.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if ch.seen != "sending:calling" {
		t.Fatalf("调用通道前数据库状态 = %q, want sending:calling", ch.seen)
	}
}

type probeChannel struct {
	db   *store.DB
	seen string
}

func (c *probeChannel) SendText(ctx context.Context, _ channel.Outbound) (channel.Receipt, error) {
	_ = c.db.Pool().QueryRow(ctx, `SELECT state || ':' || send_phase FROM delivery_state LIMIT 1`).Scan(&c.seen)
	return channel.Receipt{}, nil
}

func TestClaimedLeaseRetriesAfterExpiry(t *testing.T) {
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
	if _, err := db.Pool().Exec(ctx, `TRUNCATE delivery_state, run_artifact, run_trace, message_state, run_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `
		INSERT INTO delivery_state
			(idempotency_key, run_id, chat_id, reply_to, text, state, attempts, created_at,
			 send_started_at, lease_owner, lease_token, lease_expires_at, send_phase)
		VALUES ('run_claimed:result', 'run_claimed', 'oc_1', 'om_1', '结果', 'sending', 1, now(),
			now() - interval '2 minutes', 'dead', 'token', now() - interval '1 minute', 'claimed')`); err != nil {
		t.Fatal(err)
	}

	ch := &captureChannel{}
	engine := core.New(agent.Echo{}, ch, nil)
	engine.SetJournal(store.NewJournal(db))
	if err := engine.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ch.count() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if ch.count() != 1 {
		t.Fatalf("claimed 过期应重试一次，实际 %d", ch.count())
	}
	// 投递与状态回写不在同一瞬间完成：看到通道发出后状态可能还在 sending，
	// 因此轮询等待终态，避免用例偶发失败。
	var state string
	for time.Now().Before(deadline) {
		if err := db.Pool().QueryRow(ctx, `SELECT state FROM delivery_state WHERE idempotency_key = 'run_claimed:result'`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "sent" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if state != "sent" {
		t.Fatalf("state = %s, want sent", state)
	}
}

func TestCallingLeaseBecomesAmbiguous(t *testing.T) {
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
	if _, err := db.Pool().Exec(ctx, `TRUNCATE delivery_state, run_artifact, run_trace, message_state, run_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `
		INSERT INTO delivery_state
			(idempotency_key, run_id, chat_id, reply_to, text, state, attempts, created_at,
			 send_started_at, lease_owner, lease_token, lease_expires_at, send_phase)
		VALUES ('run_calling:result', 'run_calling', 'oc_1', 'om_1', '结果', 'sending', 1, now(),
			now() - interval '2 minutes', 'dead', 'token', now() - interval '1 minute', 'calling')`); err != nil {
		t.Fatal(err)
	}

	ch := &captureChannel{}
	engine := core.New(agent.Echo{}, ch, nil)
	engine.SetJournal(store.NewJournal(db))
	if err := engine.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if ch.count() != 0 {
		t.Fatalf("calling 过期不应自动重发，实际 %d", ch.count())
	}
	var state string
	if err := db.Pool().QueryRow(ctx, `SELECT state FROM delivery_state WHERE idempotency_key = 'run_calling:result'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "ambiguous" {
		t.Fatalf("state = %s, want ambiguous", state)
	}
}
