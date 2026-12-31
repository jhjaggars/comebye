package todo

import (
	"strings"
	"time"
)

// AgentMoved follows an agent whose id went from from to to (between herdr
// and the stream): the items it asked, proposed or waits for, and those about
// a Page of its, are its own still. An item made after at is another agent's
// that has the old id now. Guards keep their ids: an approval is bound to the
// sender and the target it was given for, and is asked again.
func (t *TodoStore) AgentMoved(from, to, name string, at time.Time) error {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	changed := false
	is := func(id, n string) bool { return id == from && (n == "" || n == name) }
	shown := func(s string) string { return strings.ReplaceAll(s, "("+from+")", "("+to+")") }
	for i := range t.Data.Items {
		it := &t.Data.Items[i]
		if it.CreatedAt.After(at) {
			continue
		}
		// Copy on write: served copies share the pointers.
		if w := it.Waiting; w != nil && is(w.ID, w.Name) {
			c := *w
			c.ID = to
			it.Waiting, changed = &c, true
		}
		if it.CreatedByID == from && (it.CreatedBy == from || it.CreatedBy == name+" ("+from+")" || it.CreatedBy == name) {
			it.CreatedByID, it.CreatedBy, changed = to, shown(it.CreatedBy), true
		}
		if p := it.ProposedBy; p != nil && is(p.ID, p.Name) {
			c := *p
			c.ID = to
			it.ProposedBy, changed = &c, true
		}
		if p := it.Page; p != nil && p.Agent == from && p.By == name+" ("+from+")" {
			c := *p
			c.Agent, c.By = to, shown(p.By)
			it.Page, changed = &c, true
		}
	}
	if !changed {
		return nil
	}
	return t.save()
}
