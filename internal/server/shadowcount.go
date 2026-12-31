package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/lifecycle"
)

// The shadow's counts (shadow.go). A decision-diff event says where the two
// deciders differ, and only once per key; it says nothing about how often
// they were asked or whether a rule was ever asked at all. The counts do:
// for each site and each step the rule in force answered, how many
// comparisons agreed, how many differed and were explained (knownDiffs), and
// how many differed and were not, since the counting began.
//
// They are not events: they live in their own file (shadow-counts.json), so
// they push nothing out of the event log, and the numbers of the two differ
// on purpose (an event is once per key, a count is per comparison).
//
// A raw count mostly measures ticks: several sites ask again on every tick.
// So each row also keeps how many different sessions were compared, as a set
// of short hashes of the subject ids, at most shadowSessionsMax per row, in
// memory and on disk; a row that reached the bound says "at least".

const (
	shadowCountsFile = "shadow-counts.json"
	// shadowFlushEvery is the longest a count waits in memory. A comparison
	// writes the file only when this long has passed since the last write, so
	// a site that asks every tick costs a few writes an hour; a clean stop
	// writes at once (ShuttingDown), and a crash loses the counts of the last
	// five minutes at most.
	shadowFlushEvery = 5 * time.Minute
	// shadowSessionsMax bounds the sessions kept per row: 500 hashes of 16
	// characters is about 10 kB a row, 23 rows of the grid about 200 kB at worst.
	shadowSessionsMax = 500
)

// shadowGrid is each site's steps the rule in force can answer: a row of
// each is always shown, with 0 when it was never asked, because "never
// asked" is what the reader is looking for. A step outside it is still
// counted, as an extra row.
var shadowGrid = []struct {
	Site  string
	Steps []string
}{
	{siteSweep, []string{"keep", "mark", "mark for the user"}},
	{siteAutoremove, []string{"keep", "remove"}},
	{siteSweepclean, []string{"keep", "remove"}},
	{siteArchive, []string{"keep", "archive"}},
	{sitePark, []string{"keep", "park"}},
	{siteAutopark, []string{"keep", "park"}},
	{siteReview, []string{"keep", "remove"}},
}

// The outcomes of a comparison.
const (
	shadowAgreed      = "agreed"
	shadowExplained   = "explained"
	shadowUnexplained = "unexplained"
)

// shadowRow is one site and step.
type shadowRow struct {
	Site        string `json:"site"`
	Step        string `json:"step"` // what the rule in force answered
	Agreed      int    `json:"agreed"`
	Explained   int    `json:"explained"`
	Unexplained int    `json:"unexplained"`
	// Sessions is how many different sessions were compared; AtLeast says the
	// bound was reached and there were more.
	Sessions int  `json:"sessions"`
	AtLeast  bool `json:"sessions_at_least,omitempty"`
}

// shadowView answers GET /api/shadow.
type shadowView struct {
	Since   time.Time   `json:"since"` // when the counting started
	Decider string      `json:"decider"`
	Rows    []shadowRow `json:"rows"`
	Note    string      `json:"note"`
}

const shadowNote = "For park, autopark, archive and sweep the new decision acts and the old rule is asked beside it; the removal sites (autoremove, sweepclean, review) follow the old rule and the new decider is asked beside it. The step on each row is what the old rule said, whoever acts. Counts are comparisons, not events: a site that asks again on every tick counts every tick, so read `sessions` (different sessions compared, kept to " +
	"500 a row) beside each count. A decision-diff event is logged once per key, so its number and `explained` plus `unexplained` differ on purpose. " +
	"The counts start when this hub first ran with the shadow on; a crash can lose the last five minutes."

type shadowRec struct {
	Agreed      int      `json:"agreed,omitempty"`
	Explained   int      `json:"explained,omitempty"`
	Unexplained int      `json:"unexplained,omitempty"`
	Sessions    []string `json:"sessions,omitempty"` // hashes of subject ids, at most shadowSessionsMax
	AtLeast     bool     `json:"sessions_at_least,omitempty"`
}

type shadowCounts struct {
	mu      sync.Mutex
	path    string
	since   time.Time
	rows    map[string]*shadowRec // "site\x00step"
	seen    map[string]map[string]bool
	dirty   bool
	written time.Time
	now     func() time.Time
	writes  int // files written, for tests
}

func shadowCountsPath(dir string) string { return filepath.Join(dir, shadowCountsFile) }

func openShadowCounts(path string) *shadowCounts {
	c := &shadowCounts{path: path, rows: map[string]*shadowRec{}, seen: map[string]map[string]bool{}, now: time.Now}
	c.since = c.now().UTC()
	if path == "" {
		return c
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("shadow counts: %v (starting empty)", err)
		}
		return c
	}
	var f struct {
		Since time.Time             `json:"since"`
		Rows  map[string]*shadowRec `json:"rows"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		log.Printf("shadow counts: %v (starting empty)", err)
		return c
	}
	if !f.Since.IsZero() {
		c.since = f.Since
	}
	for k, r := range f.Rows {
		if r == nil {
			continue
		}
		c.rows[k] = r
		c.seen[k] = map[string]bool{}
		for _, h := range r.Sessions {
			c.seen[k][h] = true
		}
	}
	return c
}

func shadowKey(site, step string) string { return site + "\x00" + step }

func subjectHash(subject string) string {
	h := sha256.Sum256([]byte(subject))
	return hex.EncodeToString(h[:8])
}

// add counts one comparison. It writes the file only when shadowFlushEvery
// has passed since the last write (the first count writes at once, so the
// start time is kept).
func (c *shadowCounts) add(site, step, subject, outcome string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := shadowKey(site, step)
	r := c.rows[k]
	if r == nil {
		r = &shadowRec{}
		c.rows[k] = r
		c.seen[k] = map[string]bool{}
	}
	switch outcome {
	case shadowAgreed:
		r.Agreed++
	case shadowExplained:
		r.Explained++
	default:
		r.Unexplained++
	}
	if h := subjectHash(subject); !c.seen[k][h] {
		if len(r.Sessions) >= shadowSessionsMax {
			r.AtLeast = true
		} else {
			c.seen[k][h] = true
			r.Sessions = append(r.Sessions, h)
		}
	}
	c.dirty = true
	if c.written.IsZero() || c.now().Sub(c.written) >= shadowFlushEvery {
		c.flushLocked()
	}
}

// flush writes what is waiting.
func (c *shadowCounts) flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushLocked()
}

func (c *shadowCounts) flushLocked() {
	if !c.dirty || c.path == "" {
		return
	}
	b, err := json.Marshal(struct {
		Since time.Time             `json:"since"`
		Rows  map[string]*shadowRec `json:"rows"`
	}{c.since, c.rows})
	if err != nil {
		return
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("shadow counts: %v", err)
		return
	}
	if err := os.Rename(tmp, c.path); err != nil {
		log.Printf("shadow counts: %v", err)
		return
	}
	c.dirty = false
	c.written = c.now()
	c.writes++
}

// hiddenSites are sites the hub does not compare: a counts file may hold
// their rows, which stay in it and are not shown.
var hiddenSites = map[string]bool{"autoclean": true}

// view is every row of the grid (0 when never asked), then any other.
func (c *shadowCounts) view() ([]shadowRow, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	row := func(site, step string) shadowRow {
		out := shadowRow{Site: site, Step: step}
		if r := c.rows[shadowKey(site, step)]; r != nil {
			out.Agreed, out.Explained, out.Unexplained = r.Agreed, r.Explained, r.Unexplained
			out.Sessions, out.AtLeast = len(r.Sessions), r.AtLeast
		}
		return out
	}
	var rows []shadowRow
	inGrid := map[string]bool{}
	for _, g := range shadowGrid {
		for _, st := range g.Steps {
			inGrid[shadowKey(g.Site, st)] = true
			rows = append(rows, row(g.Site, st))
		}
	}
	var extra []string
	for k := range c.rows {
		if !inGrid[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		if site, step, ok := strings.Cut(k, "\x00"); ok && !hiddenSites[site] {
			rows = append(rows, row(site, step))
		}
	}
	return rows, c.since
}

// countShadow is the part of Server.shadow that counts: old is what the rule
// in force answered, outcome how the comparison went.
func (s *Server) countShadow(site, subject string, old lifecycle.Decision, outcome string) {
	if s.shadowN != nil {
		s.shadowN.add(site, stepText(old), subject, outcome)
	}
}

// handleShadow answers GET /api/shadow: the counts, and how the decider runs.
func (s *Server) handleShadow(w http.ResponseWriter, r *http.Request) {
	// The counts are the hub's. A host that forwards to one says where it is.
	if s.ledger == nil && s.cfg.Upstream != nil && !callerOf(r).agent() {
		hub := s.cfg.Upstream.URL()
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"code": "ledger_disabled", "hub": hub,
			"message": "this host is not the hub, and the counts are kept on the hub, " + hub + ": run `comebye shadow` there, or open " + strings.TrimRight(hub, "/") + "/api/shadow in your browser"})
		return
	}
	if s.ledgerOff(w, r) {
		return
	}
	decider := DeciderShadow
	if !s.shadowOn() {
		decider = DeciderOld
	}
	v := shadowView{Decider: decider, Note: shadowNote, Rows: []shadowRow{}}
	if s.shadowN != nil {
		v.Rows, v.Since = s.shadowN.view()
	}
	writeJSON(w, v)
}
