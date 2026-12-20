package server

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/summary"
)

// summaries.json: the activity summaries of the last 24 hours, what the loop
// needs to know when the next one is due for each agent, and today's input
// tokens. Mode 0600 in the hub's state directory. It is read by the loop and
// by GET /api/summaries (the user's alone) and by nothing else: a summary is
// never put into anything an agent or a peer can fetch, a push, a to-do, or
// the input of anything but the next summary of the same agent's session.

// summaryKeep is how long a summary is kept.
const summaryKeep = 24 * time.Hour

// summaryResult is one summary as it is kept and served.
type summaryResult struct {
	Agent string `json:"agent"` // host/pane
	// Session is the id of the session it was made from (sessionID, as in
	// the agent's own record): the app shows it only while that session is
	// the agent's. "" when not known, as in those made before it was kept.
	Session  string    `json:"session,omitempty"`
	At       time.Time `json:"at"`
	Doing    string    `json:"doing"`
	Finished string    `json:"finished"`
	Flag     string    `json:"flag"`
	// Model is the model used: homelab, or the Haiku model that answered.
	// The homelab's own model name is never shown.
	Model string `json:"model"`
	Side  Side   `json:"side"`
}

// summaryCursor is where one agent's summaries stand.
type summaryCursor struct {
	// Session is the agent's session (its file); a new one is a cleared
	// session: its activity starts afresh and the old summary is not
	// passed on.
	Session string `json:"session,omitempty"`
	// Seen is the newest activity the last summary covered.
	Seen time.Time `json:"seen,omitempty"`
	// LastAt is when the last summary was made.
	LastAt time.Time `json:"last_at,omitempty"`
	// Working is the agent's status at the last look; Stopped says it
	// stopped since the last summary, so one more call is due.
	Working bool `json:"working,omitempty"`
	Stopped bool `json:"stopped,omitempty"`
	// FailedAt is the last call that failed: the agent waits a while.
	FailedAt time.Time `json:"failed_at,omitempty"`
	// LookedAt is the last look; a cursor not looked at for a day goes.
	LookedAt time.Time `json:"looked_at"`
	// Prev is the last summary of this session, for the next call's input.
	Prev *summary.Summary `json:"prev,omitempty"`
}

type summaryDoc struct {
	Results []summaryResult           `json:"results"`
	Agents  map[string]*summaryCursor `json:"agents,omitempty"`
	// Day (local date) and DayIn: the input tokens sent today, for the
	// daily cap.
	Day   string `json:"day,omitempty"`
	DayIn int64  `json:"day_in,omitempty"`
}

// summaryStore keeps summaries.json. A nil store holds nothing.
type summaryStore struct {
	mu    sync.Mutex
	path  string // "" keeps it in memory
	doc   summaryDoc
	dirty bool
	// shown says a write changes what GET /api/summaries answers: only
	// then is onSave told (a cursor's minute-by-minute look is not news).
	shown  bool
	onSave func()
}

func summariesPath(dir string) string { return filepath.Join(dir, "summaries.json") }

// openSummaryStore reads the file; one that cannot be read starts empty
// (and is overwritten at the next save: it holds nothing that cannot be
// made again).
func openSummaryStore(path string) *summaryStore {
	st := &summaryStore{path: path, doc: summaryDoc{Agents: map[string]*summaryCursor{}}}
	if path == "" {
		return st
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("summaries: %v (starting with none)", err)
		}
		return st
	}
	if err := json.Unmarshal(b, &st.doc); err != nil {
		log.Printf("summaries: %s: %v (starting with none)", path, err)
		st.doc = summaryDoc{}
	}
	if st.doc.Agents == nil {
		st.doc.Agents = map[string]*summaryCursor{}
	}
	return st
}

// save writes the file when anything changed.
func (st *summaryStore) save() error {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	if !st.dirty || st.path == "" {
		st.dirty = false
		st.mu.Unlock()
		return nil
	}
	err := writeFileAtomic(st.path, &st.doc)
	shown := false
	if err == nil {
		st.dirty, shown, st.shown = false, st.shown, false
	}
	hook := st.onSave
	st.mu.Unlock()
	if shown && hook != nil {
		hook()
	}
	return err
}

// prune drops summaries older than summaryKeep, and the cursors of agents
// not looked at for as long.
func (st *summaryStore) prune(now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	keep := st.doc.Results[:0]
	for _, r := range st.doc.Results {
		if now.Sub(r.At) < summaryKeep {
			keep = append(keep, r)
		}
	}
	if len(keep) != len(st.doc.Results) {
		st.dirty, st.shown = true, true
	}
	st.doc.Results = keep
	for id, c := range st.doc.Agents {
		if now.Sub(c.LookedAt) >= summaryKeep {
			delete(st.doc.Agents, id)
			st.dirty = true
		}
	}
}

// results are the summaries of the last summaryKeep, newest first; agent
// "" is every agent's.
func (st *summaryStore) results(now time.Time, agent string) []summaryResult {
	out := []summaryResult{}
	if st == nil {
		return out
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, r := range st.doc.Results {
		if now.Sub(r.At) < summaryKeep && (agent == "" || r.Agent == agent) {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// cursor is a copy of agent's cursor (zero when there is none).
func (st *summaryStore) cursor(agent string) summaryCursor {
	st.mu.Lock()
	defer st.mu.Unlock()
	if c := st.doc.Agents[agent]; c != nil {
		cp := *c
		if c.Prev != nil {
			p := *c.Prev
			cp.Prev = &p
		}
		return cp
	}
	return summaryCursor{}
}

// setCursor replaces agent's cursor.
func (st *summaryStore) setCursor(agent string, c summaryCursor) {
	st.mu.Lock()
	defer st.mu.Unlock()
	cur := st.doc.Agents[agent]
	if cur != nil && sameCursor(*cur, c) {
		return
	}
	st.doc.Agents[agent] = &c
	st.dirty = true
}

func sameCursor(a, b summaryCursor) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// add keeps one summary.
func (st *summaryStore) add(r summaryResult) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.doc.Results = append(st.doc.Results, r)
	st.dirty, st.shown = true, true
}

// dayKey is the local date of t: the daily cap starts again at midnight.
func dayKey(t time.Time) string { return t.Local().Format("2006-01-02") }

// dayIn is the input tokens sent on now's day.
func (st *summaryStore) dayIn(now time.Time) int64 {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.doc.Day != dayKey(now) {
		return 0
	}
	return st.doc.DayIn
}

// addDayIn counts n more input tokens on now's day.
func (st *summaryStore) addDayIn(now time.Time, n int64) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if d := dayKey(now); st.doc.Day != d {
		st.doc.Day, st.doc.DayIn = d, 0
	}
	st.doc.DayIn += n
	st.dirty = true
}
