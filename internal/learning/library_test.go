package learning

import (
	"context"
	"encoding/json"

	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/moying/agenthub/internal/agent"
	"github.com/moying/agenthub/internal/core"
	"github.com/moying/agenthub/internal/store"
)

func TestLibraryCrossWeek(t *testing.T) {
	ctx := context.Background()
	db := database(t)
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	eng := core.New(agent.Echo{}, nil, nil)
	eng.SetJournal(store.NewJournal(db))
	var output string
	s := New(db, Config{Channel: "feishu", AppID: "app", Timezone: "Asia/Shanghai", Distill: func(_ context.Context, p string) (string, error) {
		if strings.Contains(p, "跨周积累") {
			return output, nil
		}
		if strings.Contains(p, "GPU 不足") {
			return second, nil
		}
		return first, nil
	}})
	owner, _ := s.Handle(ctx, inbound("a", "/review on"))
	u, e := s.user(ctx, owner, "")
	check(e)
	now := time.Now()
	s.now = func() time.Time { return now }
	add := func(i int, question string) int64 {
		m := inbound("a", question+"。这是正在排队的任务，如何核对原因？请给出可复用的判断条件和具体的下一步检查方法。")
		m.ExternalID = fmt.Sprint(i)
		m.ReviewOwner, _ = s.Handle(ctx, m)
		ok, e := eng.Submit(ctx, m)
		check(e)
		if !ok {
			t.Fatal("submit")
		}
		check(eng.Flush(ctx))
		check(s.work(ctx))
		notes, e := s.notes(ctx, u)
		check(e)
		if len(notes) != i {
			t.Fatal("missing note")
		}
		return notes[0].ID
	}
	run := func(a, b []int64) {
		data, e := json.Marshal(exampleStudy(a, b))
		check(e)
		output = string(data)
		_, e = db.Pool().Exec(ctx, "UPDATE learning_user SET synthesis_due=now() WHERE owner=$1", owner)
		check(e)
		check(s.synthesize(ctx))
	}
	page := func(filter string) Page { p, e := s.List(ctx, u, filter, "", 0); check(e); return p }
	current := func() Chapter {
		cs := page("library").Chapters
		if len(cs) != 1 {
			t.Fatalf("chapters %d", len(cs))
		}
		return cs[0]
	}
	a, b := add(1, "资源池已满"), add(2, "GPU 不足")
	run([]int64{a}, []int64{b})
	before := current()
	now = now.AddDate(0, 0, 8)
	if len(page("week").Chapters) != 0 || !current().Updated.Equal(before.Updated) {
		t.Fatal("week rollover")
	}
	c := add(3, "资源池已满")
	run([]int64{c, a}, []int64{b})
	updated := current()
	if updated.Anchor != before.Anchor || len(updated.ids()) != 3 || !updated.Updated.After(before.Updated) {
		t.Fatal("merge")
	}
	_, reply := s.Handle(ctx, inbound("b", "/review library"))
	if strings.Contains(reply, updated.Title) {
		t.Fatal("foreign library")
	}
	_, reply = s.Handle(ctx, inbound("a", "/review library"))
	if !strings.Contains(reply, updated.Principle) || strings.Contains(reply, "复习日") {
		t.Fatal("missing principle")
	}
	_, reply = s.Handle(ctx, inbound("a", "/review week"))
	if !strings.Contains(reply, updated.Principle) || strings.Contains(reply, "/review answer") {
		t.Fatal("weekly projection")
	}
	check(s.Edit(ctx, u, c, Edit{Version: 1}, true))
	if len(page("library").Chapters) != 0 {
		t.Fatal("deleted evidence visible")
	}
}

func TestLibraryExpansionAndCapacity(t *testing.T) {
	old := exampleStudy([]int64{1, 2, 3}, []int64{4}).Chapters[0]
	old.Anchor = 1
	fresh := exampleStudy([]int64{5, 1}, []int64{4}).Chapters
	got := mergeChapters(fresh, []Chapter{old}, time.Now())[0]
	if fmt.Sprint(got.Branches[0].Sources) != "[5 1 2 3]" {
		t.Fatal("lost evidence")
	}
	var notes []Note
	for i := 1; i <= 30; i++ {
		notes = append(notes, Note{ID: int64(i), Lesson: Lesson{Verified: true}})
	}
	set, prior, keep, more := batch([]Chapter{got}, notes)
	if !more || len(set) != 14 || len(prior) != 1 || len(keep) != 0 {
		t.Fatal("batch limit")
	}
}
