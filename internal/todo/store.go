package todo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/rollout"
)

type todoFile struct {
	Version int    `json:"version"`
	Items   []Todo `json:"items"`
	// Auto counts what the user did with the hub's own items (autotodo.go).
	Auto map[string]int `json:"auto,omitempty"`
}

// TodoStore keeps todo.json.
type TodoStore struct {
	Mu   sync.Mutex
	path string
	Data todoFile
	Now  func() time.Time
	// OnSave is told of each write, with the lock held (changed.go).
	OnSave func()
	rate   map[string][]time.Time
	// RateMax is the adds per creator per minute (TodoRate); 0 here means the default, -1 no limit (test mode).
	RateMax int
	// Last and sending pace the coordinator notice; send types it for the
	// outbox (default Server.promptAgent; tests replace it).
	Last    time.Time
	Sending bool
	Send    func(ctx context.Context, a herdr.AgentInfo, text string) error
	// routing: reviews whose verdict is being sent (review.go).
	routing map[string]bool
	// Relaying: items whose answer the hub is relaying now; RelayFail is
	// when a relay last failed (relay.go). In memory only.
	Relaying  map[string]bool
	RelayFail map[string]time.Time
	// RelaySend delivers a relay to the waiting agent (default
	// Server.promptAgent, typed for the outbox; tests replace it).
	RelaySend func(ctx context.Context, a herdr.AgentInfo, text string) error
}

// rateLimit is the most adds per creator per minute; 0 means unlimited.
func (t *TodoStore) rateLimit() int {
	switch {
	case t.RateMax < 0:
		return 0
	case t.RateMax == 0:
		return TodoRate
	}
	return t.RateMax
}

func NewTodoStore(path string) *TodoStore {
	return &TodoStore{path: path, Data: todoFile{Version: 1}, Now: time.Now, rate: map[string][]time.Time{}}
}

func OpenTodoStore(path string) (*TodoStore, error) {
	t := NewTodoStore(path)
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return t, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &t.Data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	t.Data.Version = 1
	return t, nil
}

func (t *TodoStore) save() error {
	if t.OnSave != nil {
		defer t.OnSave()
	}
	if t.path == "" {
		return nil
	}
	return writeFileAtomic(t.path, &t.Data)
}

func newTodoID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "t" + hex.EncodeToString(b)
}

var (
	ErrTodoFull     = errors.New("todo_full")
	ErrTodoRate     = errors.New("todo_rate")
	ErrTodoNotFound = errors.New("not_found")
	ErrTodoClosed   = errors.New("already_closed")
)

// PruneLocked drops settled items past their retention. The newest tagged
// release item is kept whatever its age: the automatic rollout's catch-up
// upgrades a host that is back to it, with no time limit, and the upgrade
// checks that release's item (issue #141, slice 4).
func (t *TodoStore) PruneLocked() {
	now := t.Now()
	newest := ""
	var newestV string
	for _, it := range t.Data.Items {
		if r := it.Release; r != nil && r.State == rollout.RelTagged && !r.Dismissed && (newest == "" || rollout.NewerVersion(r.Version, newestV)) {
			newest, newestV = it.ID, r.Version
		}
	}
	keep := t.Data.Items[:0]
	for _, it := range t.Data.Items {
		if !it.Active() && now.Sub(it.UpdatedAt) > TodoRetention && it.ID != newest {
			continue
		}
		keep = append(keep, it)
	}
	t.Data.Items = keep
}

// Add stores a new item. An identical active one (same question, creator
// and waiting agent) is returned instead (dup).
func (t *TodoStore) Add(it Todo) (out Todo, dup bool, err error) {
	return t.AddReplacing(it, "", nil)
}

// AddReplacing is add for a decision set that takes the place of the open
// set replaces (todoset.go): under one lock, prep readies the new item from
// the old one (or refuses), the old one is not a duplicate, and once the new
// item is stored the old closes as superseded, pointing at it.
func (t *TodoStore) AddReplacing(it Todo, replaces string, prep func(old Todo, it *Todo) error) (out Todo, dup bool, err error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.PruneLocked()
	now := t.Now()
	if replaces != "" {
		found := false
		for _, e := range t.Data.Items {
			if e.ID == replaces {
				if err := prep(e, &it); err != nil {
					return it, false, err
				}
				found = true
				break
			}
		}
		if !found {
			return it, false, ErrTodoNotFound
		}
	}
	active := 0
	for _, e := range t.Data.Items {
		if !e.Active() || e.ID == replaces {
			continue
		}
		active++
		if e.Question == it.Question && sameAuthor(e, it) && sameWaiting(e.Waiting, it.Waiting) {
			return e, true, nil
		}
	}
	if active >= TodoMaxActive {
		return it, false, ErrTodoFull
	}
	key := it.CreatedByID
	if key == "" {
		key = "user"
	}
	recent := t.rate[key][:0]
	for _, at := range t.rate[key] {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	if max := t.rateLimit(); max > 0 && len(recent) >= max {
		t.rate[key] = recent
		return it, false, ErrTodoRate
	}
	t.rate[key] = append(recent, now)
	it.ID, it.CreatedAt, it.UpdatedAt, it.State = newTodoID(), now, now, TodoOpen
	t.Data.Items = append(t.Data.Items, it)
	for i := range t.Data.Items {
		if o := &t.Data.Items[i]; replaces != "" && o.ID == replaces {
			ts := o.Set.Clone()
			ts.SupersededBy, ts.EarlyPending = it.ID, nil
			o.Set = ts
			o.State, o.ClosedBy, o.ClosedAt, o.Notice, o.UpdatedAt = TodoSuperseded, it.CreatedBy, &now, nil, now
		}
	}
	return it, false, t.save()
}

// sameAuthor reports whether two items were filed by the same caller. An
// agent's CreatedBy carries its name once the fleet has learned it ("name
// (host/pane)") and only the id before then, so the id decides when both have
// one: an agent asking again after it was named still gets its duplicate.
func sameAuthor(a, b Todo) bool {
	if a.CreatedByID != "" && b.CreatedByID != "" {
		return a.CreatedByID == b.CreatedByID
	}
	return a.CreatedBy == b.CreatedBy
}

func sameWaiting(a, b *TodoAgent) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && a.Instance == b.Instance
}

func (t *TodoStore) Get(id string) (Todo, bool) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, it := range t.Data.Items {
		if it.ID == id {
			return it, true
		}
	}
	return Todo{}, false
}

// List returns the items oldest first. state "" is the active ones (open
// and answered), "all" everything, else that state.
func (t *TodoStore) List(state string) []Todo {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.PruneLocked()
	out := []Todo{}
	for _, it := range t.Data.Items {
		switch {
		case state == "all", state == "" && it.Active(), state == it.State:
			out = append(out, it)
		}
	}
	return out
}

// Mutate applies fn to the item with id and saves.
func (t *TodoStore) Mutate(id string, fn func(it *Todo) error) (Todo, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for i := range t.Data.Items {
		it := &t.Data.Items[i]
		if it.ID != id {
			continue
		}
		if err := fn(it); err != nil {
			return *it, err
		}
		it.UpdatedAt = t.Now()
		return *it, t.save()
	}
	return Todo{}, ErrTodoNotFound
}

// Answer records an answer on an active item. An answer given in the app
// queues the notice to the coordinator; a relayed one does not.
func (t *TodoStore) Answer(id string, a TodoAnswer) (Todo, error) {
	return t.Mutate(id, func(it *Todo) error {
		if !it.Active() {
			return ErrTodoClosed
		}
		a.At = t.Now()
		it.State, it.Answer, it.Notice = TodoAnswered, &a, nil
		if it.Suggested { // answering it is keeping it
			it.Suggested = false
			t.countLocked("kept:" + it.Source)
		}
		if a.Via == "app" {
			it.Notice = &TodoNotice{State: TodoNoticePending, At: a.At}
		}
		return nil
	})
}

// Close finishes (done) or drops an active item.
func (t *TodoStore) Close(id, state, by, reason string) (Todo, error) {
	return t.Mutate(id, func(it *Todo) error {
		if !it.Active() {
			return ErrTodoClosed
		}
		now := t.Now()
		it.State, it.ClosedBy, it.ClosedAt, it.DropReason, it.Notice = state, by, &now, reason, nil
		return nil
	})
}

// PendingNotices are the answered items whose notice has not gone out.
func (t *TodoStore) PendingNotices() []Todo {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	var out []Todo
	for _, it := range t.Data.Items {
		if (it.State == TodoAnswered || it.EarlyPending()) && it.Notice != nil && it.Notice.State == TodoNoticePending {
			out = append(out, it)
		}
	}
	return out
}

// SettleNotices marks the notices of ids (that are still pending) as state.
func (t *TodoStore) SettleNotices(ids []string, state string) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	for i := range t.Data.Items {
		it := &t.Data.Items[i]
		if want[it.ID] && it.Notice != nil && it.Notice.State == TodoNoticePending {
			// Copy on write: copies of the item handed out earlier share the pointer.
			n := *it.Notice
			n.State, n.At = state, t.Now()
			it.Notice = &n
			if it.Set != nil && len(it.Set.EarlyPending) > 0 {
				it.Set = it.Set.Clone()
				it.Set.EarlyPending = nil
			}
		}
	}
	if err := t.save(); err != nil {
		log.Printf("todo: %v", err)
	}
}

func (t *TodoStore) NoticeTried(ids []string) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	for i := range t.Data.Items {
		if it := &t.Data.Items[i]; want[it.ID] && it.Notice != nil {
			n := *it.Notice
			n.Tries++
			it.Notice = &n
		}
	}
}

func TodoPath(dir string) string { return filepath.Join(dir, "todo.json") }

// AddExtracted stores an item filed by hand from an agent's message:
// deduplicated on its AutoKey, bound only by the global cap.
func (t *TodoStore) AddExtracted(it Todo) (out Todo, dup bool, err error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.PruneLocked()
	active := 0
	for _, e := range t.Data.Items {
		if e.AutoKey != "" && e.AutoKey == it.AutoKey {
			return e, true, nil
		}
		if e.Active() {
			active++
		}
	}
	if active >= TodoMaxActive {
		return it, false, ErrTodoFull
	}
	now := t.Now()
	it.ID, it.CreatedAt, it.UpdatedAt, it.State = newTodoID(), now, now, TodoOpen
	t.Data.Items = append(t.Data.Items, it)
	return it, false, t.save()
}

// CoversAgent returns the id of a to-do that already says this agent needs
// the user: one made by the agent at or after from, or one made by anybody
// but the hub, waiting on the agent, that is still active or (not
// activeOnly) was made at or after from. "" when there is none.
func (t *TodoStore) CoversAgent(agentID string, from time.Time, activeOnly bool) string {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, e := range t.Data.Items {
		if e.CreatedBy == AutoCreator {
			continue
		}
		if e.CreatedByID == agentID && !e.CreatedAt.Before(from) {
			return e.ID
		}
		if e.Waiting != nil && e.Waiting.ID == agentID && (e.Active() || (!activeOnly && !e.CreatedAt.Before(from))) {
			return e.ID
		}
	}
	return ""
}
