package pages

import (
	"strings"
	"time"
)

// AgentMoved follows a publisher whose agent id went from from to to (between
// herdr and the stream): its Pages and versions stay its own, so it may go on
// deleting them and adding versions without naming the one it started from.
// by is how the hub shows it: a version of another agent that had the id
// before is left alone, as is what was made after at.
func (st *PageStore) AgentMoved(from, to, by string, at time.Time) (int, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	prev := st.Data.Pages
	next := append([]Page(nil), prev...)
	n := 0
	moved := func(s string) string { return strings.ReplaceAll(s, from, to) }
	for i := range next {
		p, hit := &next[i], false
		if p.Agent == from && p.By == by && !p.Created.After(at) {
			p.Agent, p.By, hit = to, moved(p.By), true
		}
		h := append([]PageVersion(nil), p.History...)
		for j := range h {
			if v := &h[j]; v.Agent == from && v.By == by && !v.At.After(at) {
				v.Agent, v.By, hit = to, moved(v.By), true
			}
		}
		if hit {
			p.History = h
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	st.Data.Pages = next
	if err := st.saveLocked(); err != nil {
		st.Data.Pages = prev
		return 0, err
	}
	return n, nil
}
