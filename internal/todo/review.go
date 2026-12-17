package todo

import (
	"log"
	"time"
)

// TodoPage is the Page version an item is about. Title, publisher and
// thumbnails are filled by the hub when the item is added (and thumbnails
// refreshed when served).
type TodoPage struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Title   string `json:"title,omitempty"`
	// Agent is the publisher's fleet id ("host/pane"), empty when the user
	// published the Page; By is how the publisher is shown.
	Agent string `json:"agent,omitempty"`
	By    string `json:"by,omitempty"`
	// URL is the in-app link to this version; Thumbs the schemes ("light",
	// "dark") that have a thumbnail of this version and ThumbURL the
	// template for fetching one, with {scheme} to fill (computed when served).
	URL      string   `json:"url,omitempty"`
	Thumbs   []string `json:"thumbs,omitempty"`
	ThumbURL string   `json:"thumb_url,omitempty"`
}

// ReviewVerdict is the user's answer to a review.
type ReviewVerdict struct {
	Verdict string `json:"verdict"`
	Note    string `json:"note,omitempty"`
	Kind    string `json:"kind,omitempty"` // fix, idea or looks_off, on "changes"
	By      string `json:"by"`
	// Agent: an agent (a coordinator) recorded the verdict, not the user;
	// it is labelled as that agent's wherever it is told (attribution.go).
	Agent bool      `json:"agent,omitempty"`
	At    time.Time `json:"at"`
	// UndoUntil is when a Looks good can no longer be taken back.
	UndoUntil *time.Time `json:"undo_until,omitzero"`
}

// ReviewRoute tracks telling the verdict to whoever should hear it.
type ReviewRoute struct {
	To    string    `json:"to,omitempty"`   // fleet id once sent
	Name  string    `json:"name,omitempty"` // who it went to
	Via   string    `json:"via,omitempty"`  // publisher or coordinator
	State string    `json:"state"`          // pending, sent, expired
	Due   time.Time `json:"due"`            // not before (the undo window)
	Tries int       `json:"tries,omitempty"`
}

// TodoReview is the review state of a kind "review" item.
type TodoReview struct {
	Verdict *ReviewVerdict `json:"verdict,omitempty"`
	Route   *ReviewRoute   `json:"route,omitempty"`
	FixID   string         `json:"fix_id,omitempty"` // the Fix item a Needs changes filed
	// Stale is computed when served: open for more than reviewStale.
	Stale bool `json:"stale,omitempty"`
	// CanUndo is computed when served: a Looks good still inside its window.
	CanUndo bool `json:"can_undo,omitempty"`
}

func (t *TodoStore) PendingRoutes() []Todo {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	var out []Todo
	for _, it := range t.Data.Items {
		if it.Review != nil && it.Review.Route != nil && it.Review.Route.State == "pending" && it.Review.Verdict != nil && it.Page != nil && !t.routing[it.ID] {
			out = append(out, it)
		}
	}
	return out
}

func (t *TodoStore) ClaimRoute(id string) bool {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	if t.routing[id] {
		return false
	}
	if t.routing == nil {
		t.routing = map[string]bool{}
	}
	t.routing[id] = true
	return true
}

func (t *TodoStore) ReleaseRoute(id string, failed bool) {
	t.Mu.Lock()
	delete(t.routing, id)
	for i := range t.Data.Items {
		if it := &t.Data.Items[i]; it.ID == id && failed && it.Review != nil && it.Review.Route != nil {
			rv := *it.Review
			rt := *rv.Route
			rt.Tries++
			rv.Route, it.Review = &rt, &rv
		}
	}
	t.Mu.Unlock()
}

func (t *TodoStore) SettleRoute(id, state, to, name, via string) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	delete(t.routing, id)
	for i := range t.Data.Items {
		it := &t.Data.Items[i]
		if it.ID != id || it.Review == nil || it.Review.Route == nil {
			continue
		}
		rv := *it.Review
		rt := *rv.Route
		rt.State, rt.To, rt.Name, rt.Via = state, to, name, via
		rv.Route, it.Review = &rt, &rv
	}
	if err := t.save(); err != nil {
		log.Printf("todo: %v", err)
	}
}
