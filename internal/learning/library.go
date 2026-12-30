package learning

import (
	"context"
	"sort"
	"strings"
	"time"
)

func (c Chapter) ids() []int64 {
	var ids []int64
	for _, b := range c.Branches {
		ids = append(ids, b.Sources...)
	}
	return ids
}

// Keep only chapters whose entire evidence chain is still accessible.
func validLibrary(cs []Chapter, notes []Note) []Chapter {
	valid := map[int64]bool{}
	for _, n := range notes {
		valid[n.ID] = eligible(n)
	}
	var out []Chapter
next:
	for _, c := range cs {
		for _, id := range c.ids() {
			if !valid[id] {
				continue next
			}
		}
		out = append(out, c)
	}
	return out
}

// Rank candidate chapters by overlapping symptom and evidence bigrams.
// The model makes the actual merge/split decision.
func affinity(c Chapter, fresh []Note) int {
	text := strings.ToLower(c.Title + c.Principle)
	for _, b := range c.Branches {
		text += strings.ToLower(b.Signal + b.Reason + b.Check)
	}
	score := 0
	for _, n := range fresh {
		r := []rune(strings.ToLower(n.Topic + n.Evidence + n.Conclusion))
		for i := 1; i < len(r); i++ {
			if strings.Contains(text, string(r[i-1:i+1])) {
				score++
			}
		}
	}
	return score
}

func batch(cs []Chapter, notes []Note) (set []Note, old, keep []Chapter, more bool) {
	covered := map[int64]bool{}
	byID := map[int64]Note{}
	for _, c := range cs {
		for _, id := range c.ids() {
			covered[id] = true
		}
	}
	for _, n := range notes {
		byID[n.ID] = n
		if !covered[n.ID] && eligible(n) {
			if len(set) < 12 {
				set = append(set, n)
			} else {
				more = true
			}
		}
	}
	if len(set) == 0 {
		return nil, nil, cs, false
	}
	scores := map[int64]int{}
	for _, c := range cs {
		scores[c.Anchor] = affinity(c, set)
	}
	sort.SliceStable(cs, func(i, j int) bool { return scores[cs[i].Anchor] > scores[cs[j].Anchor] })
	for _, c := range cs {
		if len(old) >= 2 {
			keep = append(keep, c)
			continue
		}
		old = append(old, c)
		for _, b := range c.Branches {
			// One representative per prior branch. Expand the provenance after generation.
			n := byID[b.Sources[0]]
			n.Topic, n.Condition, n.Conclusion, n.Next = c.Title, b.Signal, b.Reason, b.Check
			set = append(set, n)
		}
	}
	return
}

func mergeChapters(generated, old []Chapter, now time.Time) []Chapter {
	sources := map[int64][]int64{}
	for _, c := range old {
		for _, b := range c.Branches {
			sources[b.Sources[0]] = b.Sources
		}
	}
	for i := range generated {
		c := &generated[i]
		c.Anchor = 0
		c.Updated = now
		for j, b := range c.Branches {
			var ids []int64
			for _, id := range b.Sources {
				if prior := sources[id]; len(prior) > 0 {
					ids = append(ids, prior...)
				} else {
					ids = append(ids, id)
				}
			}
			c.Branches[j].Sources = ids
			for _, id := range ids {
				if c.Anchor == 0 || id < c.Anchor {
					c.Anchor = id
				}
			}
		}
		for _, prior := range old {
			if prior.Anchor != c.Anchor {
				continue
			}
			if len(prior.ids()) == len(c.ids()) && sameIDs(prior, *c) {
				*c = prior
				break
			}

		}
	}
	return generated
}
func sameIDs(a, b Chapter) bool {
	ids := map[int64]bool{}
	for _, id := range a.ids() {
		ids[id] = true
	}
	for _, id := range b.ids() {
		if !ids[id] {
			return false
		}
	}
	return true
}

func selectChapters(cs []Chapter, notes []Note, now, after time.Time, library bool) []Chapter {
	var out []Chapter
	for _, c := range validLibrary(cs, notes) {
		if library || c.Updated.After(after) {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	if !library && len(out) > 3 {
		out = out[:3]
	}
	return out
}

// Do not fall back to the source notes of an already summarized chapter.
func (s *Service) ungrouped(ctx context.Context, u User, notes []Note, now time.Time) []Note {
	covered := map[int64]bool{}
	for _, c := range s.chapters(ctx, u, notes, now, time.Time{}) {
		for _, id := range c.ids() {
			covered[id] = true
		}
	}
	var pending []Note
	for _, n := range notes {
		if !covered[n.ID] {
			pending = append(pending, n)
		}
	}
	return pending
}
