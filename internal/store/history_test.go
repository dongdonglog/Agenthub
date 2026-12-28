package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/core"
	"github.com/moying/agenthub/internal/store"
)

func TestListConversationMessagesIncludesAllGenerations(t *testing.T) {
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
	const conv = "test:history:user"
	base := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	for i, generation := range []int{1, 1, 2} {
		m := &core.Message{
			ID:             fmt.Sprintf("history-msg-%d", i),
			Role:           "user",
			Generation:     generation,
			ConversationID: conv,
			ExternalID:     fmt.Sprintf("history-ext-%d", i),
			Text:           fmt.Sprintf("message %d", i),
			MsgType:        "text",
			Status:         "completed",
			CreatedAt:      base.Add(time.Duration(i) * time.Minute),
		}
		if _, err := j.SaveMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	got, err := j.ListConversationMessages(ctx, conv, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("messages = %d, want 3", len(got))
	}
	for i, m := range got {
		if m.Text != fmt.Sprintf("message %d", i) {
			t.Fatalf("message[%d] = %q", i, m.Text)
		}
	}
}
