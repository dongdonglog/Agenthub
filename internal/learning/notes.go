package learning

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Lesson struct {
	Hook       string `json:"hook,omitempty"`
	Topic      string `json:"topic"`
	Condition  string `json:"condition"`
	Evidence   string `json:"evidence"`
	Conclusion string `json:"conclusion"`
	Next       string `json:"next"`
	Verified   bool   `json:"verified"`
}

type Revision struct {
	Lesson
	At time.Time `json:"at"`
}

type Note struct {
	Generation int `json:"generation"`
	Lesson
	ID           int64      `json:"id"`
	Run          string     `json:"run"`
	Conversation string     `json:"conversation"`
	Question     string     `json:"question"`
	SourceAt     time.Time  `json:"sourceAt"`
	ChangedAt    time.Time  `json:"changedAt"`
	Version      int        `json:"version"`
	Favorite     bool       `json:"favorite"`
	Practice     string     `json:"practice"`
	Revisions    []Revision `json:"revisions"`
	Related      []Note     `json:"related,omitempty"`
}

type Edit struct {
	Version    int     `json:"version"`
	Favorite   *bool   `json:"favorite,omitempty"`
	Practice   string  `json:"practice,omitempty"`
	Correction *Lesson `json:"correction,omitempty"`
}

type Page struct {
	Chapters []Chapter `json:"chapters,omitempty"`
	Notes    []Note    `json:"notes"`
	Start    string    `json:"start"`
	End      string    `json:"end"`
}

const sourceQuestion = `(SELECT string_agg(m.text,E'\n' ORDER BY i.pos)
 FROM jsonb_array_elements_text(src.input_ids) WITH ORDINALITY i(id,pos)
 JOIN message_state m ON m.id=i.id)`

func (s *Service) notes(ctx context.Context, u User) ([]Note, error) {
	rows, err := s.db.Pool().Query(ctx, `SELECT n.id,n.run_id,n.version,n.favorite,n.practice,n.changed_at,n.lesson,n.revisions,
 src.conversation_id,src.ended_at,(SELECT generation FROM message_state WHERE id=src.input_ids->>0),left(`+sourceQuestion+`,1000)
 FROM learning_note n JOIN learning_source src USING(run_id,owner)
 WHERE n.owner=$1 AND n.state='ready' ORDER BY n.changed_at DESC,n.id DESC`, u.Owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var notes []Note
	for rows.Next() {
		var n Note
		if err = rows.Scan(&n.ID, &n.Run, &n.Version, &n.Favorite, &n.Practice, &n.ChangedAt, &n.Lesson, &n.Revisions, &n.Conversation, &n.SourceAt, &n.Generation, &n.Question); err != nil {
			return nil, err
		}
		n.Question = clean(n.Question)
		notes = append(notes, n)
	}
	return notes, rows.Err()
}

// 只归一化症状的表述，不对根因做模糊匹配。
var topicModifiers = strings.NewReplacer("一直", "", "持续", "", "长时间", "", "处于", "", "问题", "", "现象", "", "状态", "")

func topicKey(topic string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, topicModifiers.Replace(topic))
}

// 同一症状的不同判断保持独立。优先对照不同条件、不同结论的例子。
func topicIndex(notes []Note) map[string][]Note {
	index := make(map[string][]Note)
	for _, n := range notes {
		if !n.Verified || n.Practice == "muted" || n.Practice == "mastered" {
			continue
		}
		n.Revisions = nil
		k := topicKey(n.Topic)
		index[k] = append(index[k], n)
	}
	return index
}

func related(n Note, index map[string][]Note) []Note {
	var same, different []Note
	if n.Practice == "muted" {
		return nil
	}
	for _, other := range index[topicKey(n.Topic)] {
		if other.ID == n.ID || (repeatKey(n) != "" && repeatKey(other) == repeatKey(n)) {
			continue
		}
		if n.Condition != other.Condition && n.Conclusion != other.Conclusion {
			different = append(different, other)
		} else if len(same) < 2 {
			same = append(same, other)
		}
		if len(different) == 2 {
			break
		}
	}
	out := append(different, same...)
	return out[:min(len(out), 2)]
}

func (s *Service) List(ctx context.Context, u User, filter, conv string, offset int) (Page, error) {
	if offset < 0 || offset > 5200 {
		return Page{}, ErrInvalid
	}
	now := s.now().In(s.zone)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.zone).AddDate(0, 0, -(int(now.Weekday())+6)%7-offset*7)
	end := start.AddDate(0, 0, 7)
	page := Page{Notes: []Note{}, Start: start.Format(time.DateOnly), End: end.AddDate(0, 0, -1).Format(time.DateOnly)}
	all, err := s.notes(ctx, u)
	if err != nil {
		return page, err
	}
	var links map[int64][]Note
	if filter != "export" && offset == 0 {
		after := now.AddDate(0, 0, -7)
		if filter == "library" {
			after = time.Time{}
		}
		cs := s.chapters(ctx, u, all, now, after)
		if len(cs) > 0 {
			links = studyLinks(cs, all)
		}
		if filter == "week" || filter == "" || filter == "library" {
			page.Chapters = cs
		}
	}
	index := topicIndex(all)
	for _, n := range all {
		switch filter {
		case "", "week":
			if n.ChangedAt.Before(start) || !n.ChangedAt.Before(end) {
				continue
			}
		case "favorites":
			if !n.Favorite {
				continue
			}
		case "conversation":
			if conv == "" || n.Conversation != conv {
				continue
			}
		case "export", "library":
		default:
			return Page{}, ErrInvalid
		}
		if filter != "export" {
			if examples, ok := links[n.ID]; ok {
				n.Related = examples
			} else {
				n.Related = related(n, index)
			}
		}
		page.Notes = append(page.Notes, n)
	}
	return page, nil
}

func normalize(l *Lesson) bool {
	for _, v := range []*string{&l.Topic, &l.Condition, &l.Evidence, &l.Conclusion, &l.Next, &l.Hook} {
		*v = strings.TrimSpace(clean(*v))
		if utf8.RuneCountInString(*v) > 320 {
			return false
		}
	}
	return !strings.Contains(l.Topic, "[已隐藏]") && len([]rune(topicKey(l.Topic))) >= 2 && utf8.RuneCountInString(l.Topic) <= 64 && l.Condition != "" && l.Conclusion != "" && l.Next != ""
}

// 单次修改只接受一个动作。每次都用来源、归属与版本做条件更新。
func (s *Service) Edit(ctx context.Context, u User, id int64, e Edit, remove bool) error {
	if id <= 0 || e.Version < 1 {
		return ErrInvalid
	}
	q := `UPDATE learning_note n SET version=version+1, `
	args := []any{u.Owner, id, e.Version}
	switch {
	case remove:
		q += `state='deleted',lesson=NULL,revisions='[]',practice='muted',favorite=false`
	case e.Correction != nil && e.Favorite == nil && e.Practice == "":
		l := *e.Correction
		l.Hook = ""
		if !normalize(&l) {
			return ErrInvalid
		}
		if len([]rune(l.Evidence)) < 4 || strings.Contains(l.Evidence, "[已隐藏]") {
			l.Verified = false
		}
		data, _ := json.Marshal(l)
		args = append(args, data)
		q += `revisions=revisions||jsonb_build_array(lesson||jsonb_build_object('at',now())),
 lesson=$4::jsonb,changed_at=now(),practice=CASE WHEN practice='muted' THEN practice ELSE 'new' END`
	case e.Favorite != nil && e.Practice == "" && e.Correction == nil:
		q += "favorite=$4"
		args = append(args, *e.Favorite)
	case e.Favorite == nil && e.Correction == nil:
		switch e.Practice {
		case "new", "muted":
		default:
			return ErrInvalid
		}
		q += "practice=$4"
		args = append(args, e.Practice)
	default:
		return ErrInvalid
	}
	tag, err := s.db.Pool().Exec(ctx, q+` WHERE owner=$1 AND id=$2 AND version=$3 AND state='ready'
 AND EXISTS(SELECT 1 FROM learning_source s WHERE s.owner=n.owner AND s.run_id=n.run_id)`, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return nil
}

func paragraph(s string) string {
	s = strings.TrimSpace(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	if s != "" && !strings.ContainsRune(".!?。？！", last) {
		s += "。"
	}
	return s
}

func teachingCase(n Note) string {
	return strings.TrimRight(n.Condition, "。") + "\n" + paragraph(n.Conclusion) + "\n" + paragraph(n.Next)
}

func describe(n Note) string {
	status := "待核实"
	if n.Verified {
		status = "有依据"
	}
	text := fmt.Sprintf("#%d %s（%s）\n适用条件　%s\n依据　%s\n判断　%s\n下次先查　%s", n.ID, n.Topic, status, n.Condition, n.Evidence, n.Conclusion, n.Next)
	return text
}

func (s *Service) digest(notes []Note, now time.Time) string {
	return selectDigest(notes, now, now.In(s.zone).AddDate(0, 0, -7))
}

func selectDigest(notes []Note, now, after time.Time) string {
	var candidates []Note
	index := topicIndex(notes)
	for _, n := range notes {
		if !n.Verified || n.Practice == "muted" || n.Practice == "mastered" || !n.ChangedAt.After(after) || n.ChangedAt.After(now) {
			continue
		}
		n.Related = related(n, index)
		candidates = append(candidates, n)
	}
	rank := func(n Note) int {
		score := 0
		if n.Favorite {
			score += 4
		}
		if len(n.Revisions) > 0 {
			score += 2
		}
		if len(n.Related) > 0 {
			score++
		}
		return score
	}
	sort.SliceStable(candidates, func(i, j int) bool { return rank(candidates[i]) > rank(candidates[j]) })
	seen := map[string]bool{}
	repeated := map[string]bool{}
	var parts []string
	for _, n := range candidates {
		key := topicKey(n.Topic)
		if seen[key] || repeated[repeatKey(n)] {
			continue
		}
		seen[key] = true
		if k := repeatKey(n); k != "" {
			repeated[k] = true
		}
		title := n.Hook
		if title == "" && len(n.Related) > 0 {
			title = n.Related[0].Hook
		}
		if title == "" {
			title = n.Topic
		}
		t := title + "\n\n" + fmt.Sprintf("#%d  %s", n.ID, teachingCase(n))
		if len(n.Related) > 0 {
			prev := n.Related[0]
			t += fmt.Sprintf("\n\n对照 #%d  %s", prev.ID, teachingCase(prev))
		}
		parts = append(parts, t)
		if len(parts) == 3 {
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "每周学习回顾\n\n" + strings.Join(parts, "\n\n") + "\n\n发送 /review show 编号 查看原始依据和判断思路。"
}
