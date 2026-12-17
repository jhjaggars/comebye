package todo

import (
	"errors"
	"time"

	"github.com/jhjaggars/comebye/internal/question"
)

const (
	// SourceBlocked marks an item filed because an agent sat blocked.
	SourceBlocked = "hub-blocked"
	// SourceQuestion marks a suggestion: an agent sat idle on a question.
	SourceQuestion = "hub-question"
	// SourceAgent marks an item an agent added with `comebye todo add`.
	SourceAgent = "agent"
	// AutoCreator is the CreatedBy and ClosedBy of the hub's own items.
	AutoCreator     = "hub"
	AutoMaxActive   = 20 // active auto items, all agents
	AutoMaxPerAgent = 8  // room for question.MaxItems suggestions and a dialog item
)

var (
	ErrAutoCap   = errors.New("auto_cap")
	ErrAutoHuman = errors.New("auto_human")
	ErrAutoDup   = errors.New("auto_dup")
)

// WantsAuto reports whether an auto item for key may still be filed for the
// agent: nothing was filed under key before (in any state, so a closed item
// is not refiled), the agent has no active item of the hub's, and no person
// or agent has an active item waiting on it.
func (t *TodoStore) WantsAuto(key, agentID string) bool {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, e := range t.Data.Items {
		if e.AutoKey == key {
			return false
		}
		if e.Active() && e.Waiting != nil && e.Waiting.ID == agentID {
			return false
		}
	}
	return true
}

// HasAutoKey reports whether an item (open or closed) carries the key.
func (t *TodoStore) HasAutoKey(key string) bool {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, e := range t.Data.Items {
		if e.AutoKey == key {
			return true
		}
	}
	return false
}

// AddAuto stores an auto item. It is exempt from the per-creator rate limit
// but not from the global cap, and it has caps of its own: AutoMaxActive in
// all and AutoMaxPerAgent for one agent. It refuses (ErrAutoHuman) when an
// item not made by the hub already waits on the same agent.
func (t *TodoStore) AddAuto(it Todo) (Todo, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.PruneLocked()
	active, auto, perAgent := 0, 0, 0
	for _, e := range t.Data.Items {
		if e.AutoKey != "" && e.AutoKey == it.AutoKey {
			return e, ErrAutoDup
		}
		if !e.Active() {
			continue
		}
		active++
		if e.CreatedBy == AutoCreator {
			auto++
			if sameWaiting(e.Waiting, it.Waiting) {
				perAgent++
			}
		} else if e.Waiting != nil && it.Waiting != nil && e.Waiting.ID == it.Waiting.ID {
			return e, ErrAutoHuman
		}
	}
	switch {
	case active >= TodoMaxActive:
		return it, ErrTodoFull
	case auto >= AutoMaxActive, perAgent >= AutoMaxPerAgent:
		return it, ErrAutoCap
	}
	now := t.Now()
	it.ID, it.CreatedAt, it.UpdatedAt, it.State = newTodoID(), now, now, TodoOpen
	t.Data.Items = append(t.Data.Items, it)
	return it, t.save()
}

// AutoStub is all an agent-role reader sees of an auto item about a session
// that is neither a handoff worker nor a coordinator: that it exists, not
// what the session said or ran. The app shows the full item.
func AutoStub(it Todo) Todo {
	name := "a session"
	if it.Waiting != nil && it.Waiting.Name != "" {
		name = "session " + oneLine(it.Waiting.Name, 60)
	}
	out := Todo{ID: it.ID, Kind: it.Kind, State: it.State, Source: it.Source, Suggested: it.Suggested,
		CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt, CreatedBy: it.CreatedBy, ClosedBy: it.ClosedBy, ClosedAt: it.ClosedAt,
		Question: name + " is waiting on you (details are in the app)", Waiting: it.Waiting}
	return out
}

// ActiveQuestion reports an active item waiting on the agent with the same
// question (however worded), whoever filed it.
func (t *TodoStore) ActiveQuestion(agentID, q string) bool {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	want := question.Key(q)
	for _, e := range t.Data.Items {
		if e.Active() && e.Waiting != nil && e.Waiting.ID == agentID && question.Key(e.Question) == want {
			return true
		}
	}
	return false
}

// FiledBy returns the id of an item filed (not by the hub) by the agent at
// or after from, "" when there is none. Items of any state count: a
// coordinator that filed one and saw it answered has still said it.
func (t *TodoStore) FiledBy(agentID string, from time.Time) string {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, e := range t.Data.Items {
		if e.CreatedByID == agentID && e.CreatedBy != AutoCreator && !e.CreatedAt.Before(from) {
			return e.ID
		}
	}
	return ""
}

// autoStat counts what the user did with the hub's items, the tuning data
// for the thresholds and the classifier: kept:<source>, dismissed:<source>
// and dismissed:<source>:<why>. The counts outlive the items (which are
// pruned after TodoRetention).
func (t *TodoStore) countLocked(key string) {
	if t.Data.Auto == nil {
		t.Data.Auto = map[string]int{}
	}
	t.Data.Auto[key]++
}

// Keep turns a suggestion into a plain item. It reports ErrTodoClosed for
// an item that is closed.
func (t *TodoStore) Keep(id string) (Todo, error) {
	return t.Mutate(id, func(it *Todo) error {
		if !it.Active() {
			return ErrTodoClosed
		}
		if it.Suggested {
			it.Suggested = false
			t.countLocked("kept:" + it.Source)
		}
		return nil
	})
}

// DismissReasons are what the user may say about a suggestion.
var DismissReasons = map[string]string{
	"not_a_question":  "not a question for me",
	"already_handled": "already handled",
	"other":           "",
}

// Dismiss drops a suggestion and counts it by source and reason.
func (t *TodoStore) Dismiss(id, by, why string) (Todo, error) {
	return t.Mutate(id, func(it *Todo) error {
		if !it.Active() {
			return ErrTodoClosed
		}
		now := t.Now()
		reason := "dismissed"
		if txt := DismissReasons[why]; txt != "" {
			reason += ": " + txt
		}
		it.State, it.ClosedBy, it.ClosedAt, it.DropReason, it.Notice = TodoDropped, by, &now, reason, nil
		key := "dismissed:" + it.Source
		t.countLocked(key)
		if why != "" && why != "other" {
			t.countLocked(key + ":" + why)
		}
		return nil
	})
}

// AutoStats copies the counters.
func (t *TodoStore) AutoStats() map[string]int {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	out := make(map[string]int, len(t.Data.Auto))
	for k, v := range t.Data.Auto {
		out[k] = v
	}
	return out
}
