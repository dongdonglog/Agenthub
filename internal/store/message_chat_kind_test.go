package store_test

import (
	"context"
	"testing"

	"github.com/moying/agenthub/internal/core"
	"github.com/moying/agenthub/internal/store"
)

// TestMessageChatKindRoundTrip 守住「会话类型随消息持久化」。
//
// @remarks 钉死的坑：ChatKind 以前只在内存里，重启后 SessionInfos 拿不到
// group/p2p，私聊因此被当成内部会话从管理台隐藏。这条用例保证它落库并读回。
func TestMessageChatKindRoundTrip(t *testing.T) {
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
	if _, err := db.Pool().Exec(ctx, `TRUNCATE message_state`); err != nil {
		t.Fatal(err)
	}

	j := store.NewJournal(db)
	const conv = "tenant:oc_p2p:ou_user"
	msg := &core.Message{
		ID: "1_1", Role: "user", Generation: 1, TraceID: "t",
		ConversationID: conv, ChatID: "oc_p2p", ChatKind: "p2p",
		ExternalID: "om_1", SenderOpenID: "ou_user",
		Text: "hi", MsgType: "text", Status: "done",
	}
	inserted, err := j.SaveMessage(ctx, msg)
	if err != nil {
		t.Fatal(err)
	}
	if !inserted {
		t.Fatal("消息未写入")
	}

	msgs, _, err := j.LoadRecent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("恢复消息数 = %d，期望 1", len(msgs))
	}
	if got := msgs[0].ChatKind; got != "p2p" {
		t.Fatalf("恢复后 ChatKind = %q，期望 p2p（否则管理台会话列表分不清群聊/私聊）", got)
	}
}

// TestUpdateChatKindBackfillsLegacy 守住「历史消息的会话类型能被回填」。
//
// @remarks 老数据没有 chat_kind 列，只补空值；已写准的行不能被改掉。
func TestUpdateChatKindBackfillsLegacy(t *testing.T) {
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
	if _, err := db.Pool().Exec(ctx, `TRUNCATE message_state`); err != nil {
		t.Fatal(err)
	}

	j := store.NewJournal(db)
	const conv = "tenant:oc_legacy:ou_user"
	// 两条历史消息：一条类型为空（老数据），一条已经是 group
	for i, kind := range []string{"", "group"} {
		msg := &core.Message{
			ID: "1_" + string(rune('1'+i)), Role: "user", Generation: 1, TraceID: "t",
			ConversationID: conv, ChatID: "oc_legacy", ChatKind: kind,
			ExternalID: "om_" + string(rune('1'+i)), SenderOpenID: "ou_user",
			Text: "hi", MsgType: "text", Status: "done",
		}
		if _, err := j.SaveMessage(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}

	n, err := j.UpdateChatKind(ctx, conv, "p2p")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("应只回填 1 行空类型，实际 %d", n)
	}

	msgs, _, err := j.LoadRecent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, m := range msgs {
		kinds[m.ChatKind]++
	}
	if kinds["p2p"] != 1 || kinds["group"] != 1 {
		t.Fatalf("回填结果不对: %v", kinds)
	}
}
