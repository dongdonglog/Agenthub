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

func exampleStudy(a, b []int64) synthesis {
	return synthesis{Chapters: []Chapter{{
		Title: "为何有空卡也排队？", Principle: "区分准入和调度",
		Branches: []Branch{{a, "没有槽位", "有卡不等于有槽", "核对池余量"}, {b, "无法同机分配", "卡分散", "核对单机容量"}},
	}}}
}

func TestStudySourceChecks(t *testing.T) {
	notes := []Note{{ID: 3, Question: "问题甲"}, {ID: 4, Question: "问题乙"}, {ID: 5, Question: "问题甲"}, {ID: 6, Question: "另一种问法"}}
	valid := func(st synthesis) bool {
		data, _ := json.Marshal(st)
		_, err := parseStudy(string(data), notes)
		return err == nil
	}
	if !valid(exampleStudy([]int64{3, 5}, []int64{4, 6})) {
		t.Fatal("valid grouping rejected")
	}
	for _, test := range []synthesis{
		exampleStudy([]int64{3}, []int64{4, 5, 6}),
		exampleStudy([]int64{3, 5}, []int64{4, 6, 7}),
		exampleStudy([]int64{3, 5}, []int64{4, 4, 6}),
		exampleStudy([]int64{3, 5}, []int64{4}),
	} {
		if valid(test) {
			t.Fatal("split duplicate, foreign, repeated or missing source")
		}
	}
	now := time.Now()
	for i := range notes {
		notes[i].Lesson = Lesson{Topic: fmt.Sprint("现象", i), Verified: true}
		notes[i].ChangedAt = now
	}
	notes[1].Practice = "muted"
	notes[3].Practice = "mastered"
	if got := selectDigest(notes, now, now.Add(-time.Hour)); strings.Count(got, "现象") != 1 {
		t.Fatal("fallback reused repeated question")
	}
}

func TestStudyLifecycle(t *testing.T) {
	ctx := context.Background()
	db := database(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	engine := core.New(agent.Echo{}, nil, nil)
	engine.SetJournal(store.NewJournal(db))
	s := New(db, Config{Channel: "feishu", AppID: "application", Distill: func(_ context.Context, p string) (string, error) {
		if strings.Contains(p, "GPU 不足") {
			return second, nil
		}
		return first, nil
	}})
	cmd := func(who, text string) string { _, reply := s.Handle(ctx, inbound(who, "/review "+text)); return reply }
	owner, _ := s.Handle(ctx, inbound("a", "/review on"))
	u, err := s.user(ctx, owner, "")
	must(err)
	for i, q := range []string{"资源池已满", "GPU 不足", "资源池已满", "GPU 不足"} {
		m := inbound("a", q+"。这是正在排队的任务，如何核对原因？请给出可复用的判断条件和具体的下一步检查方法。")
		m.ExternalID = fmt.Sprint(i)
		m.ReviewOwner, _ = s.Handle(ctx, m)
		ok, e := engine.Submit(ctx, m)
		must(e)
		if !ok {
			t.Fatal("submit")
		}
		must(engine.Flush(ctx))
		must(s.work(ctx))
	}
	notes, err := s.notes(ctx, u)
	must(err)
	if len(notes) != 4 {
		t.Fatal("missing inputs")
	}
	id := notes[0].ID
	sample := exampleStudy([]int64{id, notes[2].ID}, []int64{notes[1].ID, notes[3].ID})
	data, _ := json.Marshal(sample)
	due := func() {
		_, e := db.Pool().Exec(ctx, "update learning_user set synthesis_due=now() where owner=$1", owner)
		must(e)
	}
	calls := 0
	s.cfg.Distill = func(_ context.Context, p string) (string, error) {
		calls++
		if strings.Contains(p, owner) || !strings.Contains(p, "GPU 不足") {
			t.Fatal("invalid model scope")
		}
		return string(data), nil
	}
	due()
	must(s.synthesize(ctx))
	must(s.synthesize(ctx))
	page, err := s.List(ctx, u, "week", "", 0)
	must(err)
	if calls != 1 || len(page.Chapters) != 1 || len(page.Notes) != 4 || len(page.Notes[0].Related) != 1 || page.Notes[0].Related[0].ID != notes[1].ID {
		t.Fatal("grouping or claim")
	}
	weekly := cmd("a", "week")
	reminder, err := s.reminder(ctx, u, s.now())
	must(err)
	if weekly != reminder || !strings.Contains(weekly, "区分准入") || strings.Contains(weekly, "看调度层级") {
		t.Fatal("digest mismatch")
	}
	for _, cmdName := range []string{"quiz", "drill", "answer", "later", "right", "wrong"} {
		if cmd("a", fmt.Sprintf("%s %d 1", cmdName, id)) != help {
			t.Fatal("retired command still active")
		}
	}
	fix := notes[0].Lesson
	fix.Next = "更新后的检查方法"
	must(s.Edit(ctx, u, id, Edit{Version: 1, Correction: &fix}, false))
	if strings.Contains(cmd("a", "week"), "区分准入") {
		t.Fatal("stale after edit")
	}
	s.cfg.Distill = func(_ context.Context, _ string) (string, error) {
		must(s.Edit(ctx, u, id, Edit{Version: 2}, true))
		return string(data), nil
	}
	due()
	must(s.synthesize(ctx))
	var cleared bool
	must(db.Pool().QueryRow(ctx, "select synthesis is null from learning_user where owner=$1", owner).Scan(&cleared))
	if !cleared || strings.Contains(cmd("a", "week"), "区分准入") {
		t.Fatal("late response survived delete")
	}
}
