package usage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Plan limits (#158): how much of a subscription's rate-limit windows (five
// hours, a week) an account has used, in a shape that does not depend on the
// provider. A reader (Claude's status line, Codex's app-server) records what
// it saw on its host; each host keeps its own readings in limits.json; the
// hub gathers its peers' (GET /api/usage/limits, hub-only) and merges them by
// account, so hosts signed in to one account show as one box.
//
// An account is never stored by name: it is a hash of the provider's account
// or organisation id (AccountKey). No field may hold an email-shaped string:
// Record and the hub's merge drop one.

// LimitWindow is one rate-limit window of an account.
type LimitWindow struct {
	ID        string  `json:"id"`                   // the provider's window, e.g. five_hour, seven_day
	Label     string  `json:"label,omitempty"`      // for people, e.g. "5 hours"
	UsedPct   float64 `json:"used_pct"`             // 0 to 100, as last read
	WindowMin int     `json:"window_min,omitempty"` // the window's length in minutes
	ResetsAt  int64   `json:"resets_at,omitempty"`  // unix seconds the window resets
	Seen      int64   `json:"seen"`                 // unix seconds of this reading
	Source    string  `json:"source,omitempty"`     // the reader that saw it
	Host      string  `json:"host,omitempty"`       // the host whose reading this is
	// Passed: resets_at is behind the clock, so the window has reset since
	// this reading and used_pct is what it was before (set when answering).
	Passed bool `json:"passed,omitempty"`
	// Stale: this reading is older than LimitsStaleAfter (set when answering).
	Stale bool `json:"stale,omitempty"`
}

// Limits is one account's windows, as one host read them or as the hub
// merged them.
type Limits struct {
	Provider string        `json:"provider"`       // claude, codex
	Account  string        `json:"account"`        // AccountKey: a hash, never a name
	Plan     string        `json:"plan,omitempty"` // e.g. max, pro
	Windows  []LimitWindow `json:"windows"`
	// Extra is what a provider says beyond its windows (credits, overage):
	// a few short labelled values.
	Extra  map[string]string `json:"extra,omitempty"`
	Seen   int64             `json:"seen"`             // the newest reading, unix seconds
	Source string            `json:"source,omitempty"` // the reader of the newest reading
	Hosts  []string          `json:"hosts,omitempty"`  // the hosts that have read this account
	// Stale: no reading of this account for LimitsStaleAfter (set when
	// answering); its numbers are shown as they were.
	Stale bool `json:"stale,omitempty"`
}

const (
	// LimitsStaleAfter: a reading this old is marked stale. A status line
	// reads the limits only while an agent works, so an idle fleet goes stale.
	LimitsStaleAfter = 30 * time.Minute
	// LimitsRetention: an account not read for this long is dropped.
	LimitsRetention = 14 * 24 * time.Hour

	maxLimitAccounts = 16 // per host
	maxLimitWindows  = 8  // per account
	maxLimitExtra    = 8
	maxLimitText     = 64
)

// AccountKey is the stored form of a provider's account or organisation
// id: a hash, so the id itself (or an email, if that is all a provider
// gives) is never kept.
func AccountKey(provider, id string) string {
	h := sha256.Sum256([]byte(provider + "\x00" + strings.TrimSpace(id)))
	return hex.EncodeToString(h[:8])
}

var (
	emailRE   = regexp.MustCompile(`[^\s@<>"]+@[^\s@<>"]+\.[A-Za-z]{2,}`)
	limitIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
)

// HasEmail says whether s holds something shaped like an email address.
func HasEmail(s string) bool { return emailRE.MatchString(s) }

// limitText is s cleaned for storage: printable, short, and empty when it
// holds an email.
func limitText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if HasEmail(s) {
		return ""
	}
	if len(s) > maxLimitText {
		s = s[:maxLimitText]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

var errLimitsAccount = errors.New("limits: a provider and an account key (lowercase letters, digits, _ . -) are needed")

// sanitizeLimits checks and cleans one reading. host, when set, replaces the
// host of every window. It refuses a reading without a provider or a
// well-formed account key; it drops windows it cannot use.
func sanitizeLimits(in Limits, host string) (Limits, error) {
	out := Limits{Provider: strings.ToLower(strings.TrimSpace(in.Provider)), Account: strings.TrimSpace(in.Account),
		Plan: limitText(in.Plan), Source: limitText(in.Source), Seen: in.Seen}
	if !limitIDRE.MatchString(out.Provider) || !limitIDRE.MatchString(out.Account) {
		return Limits{}, errLimitsAccount
	}
	for k, v := range in.Extra {
		k, v = limitText(k), limitText(v)
		if k == "" || v == "" || len(out.Extra) >= maxLimitExtra {
			continue
		}
		if out.Extra == nil {
			out.Extra = map[string]string{}
		}
		out.Extra[k] = v
	}
	seenID := map[string]bool{}
	for _, w := range in.Windows {
		w.ID = strings.ToLower(strings.TrimSpace(w.ID))
		if !limitIDRE.MatchString(w.ID) || seenID[w.ID] || len(out.Windows) >= maxLimitWindows {
			continue
		}
		if math.IsNaN(w.UsedPct) || math.IsInf(w.UsedPct, 0) {
			continue
		}
		seenID[w.ID] = true
		w.UsedPct = math.Max(0, math.Min(100, w.UsedPct))
		if w.WindowMin < 0 || w.WindowMin > 366*24*60 {
			w.WindowMin = 0
		}
		if w.ResetsAt < 0 {
			w.ResetsAt = 0
		}
		if w.Seen <= 0 {
			w.Seen = in.Seen
		}
		w.Label, w.Source = limitText(w.Label), limitText(w.Source)
		if w.Source == "" {
			w.Source = out.Source
		}
		if host != "" {
			w.Host = host
		}
		w.Host = limitText(w.Host)
		w.Passed, w.Stale = false, false
		out.Windows = append(out.Windows, w)
		if w.Seen > out.Seen {
			out.Seen = w.Seen
		}
	}
	sort.Slice(out.Windows, func(i, j int) bool { return windowLess(out.Windows[i], out.Windows[j]) })
	if host != "" {
		out.Hosts = []string{limitText(host)}
	} else {
		for _, h := range in.Hosts {
			if h = limitText(h); h != "" {
				out.Hosts = append(out.Hosts, h)
			}
		}
	}
	return out, nil
}

// windowLess orders windows shortest first, then by id.
func windowLess(a, b LimitWindow) bool {
	if a.WindowMin != b.WindowMin {
		return a.WindowMin < b.WindowMin
	}
	return a.ID < b.ID
}

func limitKey(provider, account string) string { return provider + "/" + account }

// LimitsSnapshot is what a host gives the hub: its own readings.
type LimitsSnapshot struct {
	Host   string   `json:"host"`
	Limits []Limits `json:"limits"`
}

// LimitsPeer is what the hub holds of one peer's readings.
type LimitsPeer struct {
	OK     int64    `json:"ok,omitempty"` // unix seconds of the last good gather
	Err    string   `json:"err,omitempty"`
	Limits []Limits `json:"limits,omitempty"`
}

// LimitsStore is a host's own plan-limit readings and, on the hub, its
// peers'. It is a single JSON file (limits.json), written atomically.
type LimitsStore struct {
	mu    sync.Mutex
	path  string
	host  string
	own   map[string]Limits
	peers map[string]*LimitsPeer
	dirty bool
	// onSave is told of each write (OnSave).
	onSave func()
	now    func() time.Time
}

type limitsFile struct {
	V     int                    `json:"v"`
	Host  string                 `json:"host"`
	Own   []Limits               `json:"own"`
	Peers map[string]*LimitsPeer `json:"peers,omitempty"`
}

// OpenLimits reads the store at path (it need not exist) for the local host.
// A file that cannot be parsed is an error: it is never overwritten.
func OpenLimits(path, host string) (*LimitsStore, error) {
	st := &LimitsStore{path: path, host: host, own: map[string]Limits{}, peers: map[string]*LimitsPeer{}, now: time.Now}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	var d limitsFile
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	// What is read back is cleaned again: a file from an older build, or
	// edited by hand, cannot bring an email in.
	for _, l := range d.Own {
		if c, err := sanitizeLimits(l, host); err == nil {
			st.own[limitKey(c.Provider, c.Account)] = c
		}
	}
	for name, p := range d.Peers {
		if p == nil || name == host {
			continue
		}
		cp := &LimitsPeer{OK: p.OK, Err: limitText(p.Err)}
		cp.Limits = sanitizeAll(p.Limits, name)
		st.peers[name] = cp
	}
	// Written back at the next save, so the file holds only what was kept.
	st.dirty = true
	return st, nil
}

func sanitizeAll(in []Limits, host string) []Limits {
	var out []Limits
	for _, l := range in {
		if len(out) >= maxLimitAccounts {
			break
		}
		if c, err := sanitizeLimits(l, host); err == nil {
			out = append(out, c)
		}
	}
	return out
}

// SetClock replaces the clock (tests).
func (st *LimitsStore) SetClock(now func() time.Time) { st.mu.Lock(); st.now = now; st.mu.Unlock() }

// Record keeps a reading this host made, replacing the windows it names
// (a window it does not name keeps its last reading). Seen defaults to now.
func (st *LimitsStore) Record(l Limits) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now().Unix()
	if l.Seen <= 0 {
		l.Seen = now
	}
	c, err := sanitizeLimits(l, st.host)
	if err != nil {
		return err
	}
	if len(c.Windows) == 0 && len(c.Extra) == 0 {
		return errors.New("limits: a reading with no windows")
	}
	key := limitKey(c.Provider, c.Account)
	old, had := st.own[key]
	if !had && len(st.own) >= maxLimitAccounts {
		return errors.New("limits: too many accounts on this host")
	}
	if had {
		c = mergeInto(old, c)
	}
	if !had || !reflect.DeepEqual(old, c) {
		st.own[key] = c
		st.dirty = true
	}
	return nil
}

// Snapshot is this host's own readings, for the hub.
func (st *LimitsStore) Snapshot() LimitsSnapshot {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := LimitsSnapshot{Host: st.host, Limits: []Limits{}}
	for _, l := range st.own {
		out.Limits = append(out.Limits, cloneLimits(l))
	}
	sortLimits(out.Limits)
	return out
}

// MergePeer replaces what the hub holds of host's readings with snap's,
// cleaned, the host of each window set to host whatever the peer said. The
// same readings again leave the store as saved: only the time of the gather
// moves, in memory, and it is written with the next change.
func (st *LimitsStore) MergePeer(host string, snap LimitsSnapshot) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if host == st.host {
		return
	}
	p := &LimitsPeer{OK: st.now().Unix(), Limits: sanitizeAll(snap.Limits, host)}
	old := st.peers[host]
	st.peers[host] = p
	if old == nil || old.Err != "" || len(old.Limits) != len(p.Limits) || (len(p.Limits) > 0 && !reflect.DeepEqual(old.Limits, p.Limits)) {
		st.dirty = true
	}
}

// PeerFailed records that gathering host's readings failed; what was
// gathered before is kept (and ages into stale).
func (st *LimitsStore) PeerFailed(host, msg string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	p := st.peers[host]
	if p == nil {
		p = &LimitsPeer{}
		st.peers[host] = p
	}
	if msg = limitText(msg); p.Err != msg {
		p.Err = msg
		st.dirty = true
	}
}

// Peers is what is known of each peer's gather.
func (st *LimitsStore) Peers() map[string]LimitsPeer {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := map[string]LimitsPeer{}
	for k, p := range st.peers {
		out[k] = LimitsPeer{OK: p.OK, Err: p.Err}
	}
	return out
}

// Merged is every account any host has read, one entry per account: for
// each window the newest reading wins, and Hosts lists every host that read
// the account. Staleness and windows past their reset are marked, not
// hidden; accounts unread for LimitsRetention are left out.
func (st *LimitsStore) Merged() []Limits {
	st.mu.Lock()
	now := st.now()
	all := make([]Limits, 0, len(st.own))
	for _, l := range st.own {
		all = append(all, l)
	}
	for _, p := range st.peers {
		all = append(all, p.Limits...)
	}
	st.mu.Unlock()
	return MergeLimits(all, now)
}

// MergeLimits merges readings by provider and account (see Merged).
func MergeLimits(readings []Limits, now time.Time) []Limits {
	// Oldest first, then by host, so equal readings merge the same way
	// whatever order the hosts come in.
	readings = append([]Limits(nil), readings...)
	sort.SliceStable(readings, func(i, j int) bool {
		if readings[i].Seen != readings[j].Seen {
			return readings[i].Seen < readings[j].Seen
		}
		return firstHost(readings[i]) > firstHost(readings[j])
	})
	by := map[string]Limits{}
	for _, l := range readings {
		key := limitKey(l.Provider, l.Account)
		if old, ok := by[key]; ok {
			by[key] = mergeInto(old, l)
		} else {
			by[key] = cloneLimits(l)
		}
	}
	cutoff := now.Add(-LimitsRetention).Unix()
	stale := now.Add(-LimitsStaleAfter).Unix()
	out := make([]Limits, 0, len(by))
	for _, l := range by {
		if l.Seen < cutoff {
			continue
		}
		l.Stale = l.Seen < stale
		for i := range l.Windows {
			w := &l.Windows[i]
			w.Stale = w.Seen < stale
			w.Passed = w.ResetsAt > 0 && w.ResetsAt <= now.Unix()
		}
		out = append(out, l)
	}
	sortLimits(out)
	return out
}

// mergeInto combines two readings of one account: each window from the
// newer reading of it, the plan and extra from the newer reading that has
// them, and the union of the hosts.
func mergeInto(a, b Limits) Limits {
	out := cloneLimits(a)
	newer := b.Seen >= a.Seen // MergeLimits sorts the readings oldest first
	if newer {
		out.Seen, out.Source = b.Seen, b.Source
	}
	if b.Plan != "" && (newer || out.Plan == "") {
		out.Plan = b.Plan
	}
	if len(b.Extra) > 0 && (newer || len(out.Extra) == 0) {
		out.Extra = cloneExtra(b.Extra)
	}
	idx := map[string]int{}
	for i, w := range out.Windows {
		idx[w.ID] = i
	}
	for _, w := range b.Windows {
		i, ok := idx[w.ID]
		switch {
		case !ok:
			if len(out.Windows) < maxLimitWindows {
				idx[w.ID] = len(out.Windows)
				out.Windows = append(out.Windows, w)
			}
		case w.Seen > out.Windows[i].Seen || (w.Seen == out.Windows[i].Seen && w.Host < out.Windows[i].Host):
			// Equal readings: the first host by name, so the answer is the
			// same whatever order the hosts come in.
			out.Windows[i] = w
		}
	}
	sort.Slice(out.Windows, func(i, j int) bool { return windowLess(out.Windows[i], out.Windows[j]) })
	hosts := map[string]bool{}
	for _, h := range append(append([]string(nil), out.Hosts...), b.Hosts...) {
		hosts[h] = true
	}
	out.Hosts = out.Hosts[:0]
	for h := range hosts {
		out.Hosts = append(out.Hosts, h)
	}
	sort.Strings(out.Hosts)
	return out
}

func firstHost(l Limits) string {
	if len(l.Hosts) == 0 {
		return ""
	}
	return l.Hosts[0]
}

func cloneLimits(l Limits) Limits {
	l.Windows = append([]LimitWindow(nil), l.Windows...)
	l.Hosts = append([]string(nil), l.Hosts...)
	l.Extra = cloneExtra(l.Extra)
	return l
}

func cloneExtra(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func sortLimits(ls []Limits) {
	sort.Slice(ls, func(i, j int) bool {
		if ls[i].Provider != ls[j].Provider {
			return ls[i].Provider < ls[j].Provider
		}
		return ls[i].Account < ls[j].Account
	})
}

// Prune drops this host's and the peers' accounts unread for LimitsRetention.
func (st *LimitsStore) Prune() {
	st.mu.Lock()
	defer st.mu.Unlock()
	cutoff := st.now().Add(-LimitsRetention).Unix()
	for k, l := range st.own {
		if l.Seen < cutoff {
			delete(st.own, k)
			st.dirty = true
		}
	}
	for _, p := range st.peers {
		kept := p.Limits[:0]
		for _, l := range p.Limits {
			if l.Seen >= cutoff {
				kept = append(kept, l)
			}
		}
		if len(kept) != len(p.Limits) {
			p.Limits = kept
			st.dirty = true
		}
	}
}

// Save writes the store if it changed (mode 0600).
func (st *LimitsStore) Save() error {
	st.mu.Lock()
	if !st.dirty || st.path == "" {
		st.mu.Unlock()
		return nil
	}
	d := limitsFile{V: 1, Host: st.host, Own: []Limits{}, Peers: map[string]*LimitsPeer{}}
	for _, l := range st.own {
		d.Own = append(d.Own, l)
	}
	sortLimits(d.Own)
	for k, p := range st.peers {
		cp := *p
		d.Peers[k] = &cp
	}
	b, err := json.Marshal(d)
	st.dirty = false
	st.mu.Unlock()
	if err == nil {
		err = writeFileAtomic(st.path, b)
	}
	if err != nil {
		st.mu.Lock()
		st.dirty = true
		st.mu.Unlock()
		return err
	}
	st.mu.Lock()
	fn := st.onSave
	st.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

// OnSave sets fn, called (without the store's lock) after each write, which
// Save makes only when a reading or a peer's error changed (and once after
// opening an existing file).
func (st *LimitsStore) OnSave(fn func()) { st.mu.Lock(); st.onSave = fn; st.mu.Unlock() }

func writeFileAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".limits-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
	}
	return werr
}

// PaceSlack is how far (percentage points) a window's used share may run
// over its pace before it is called ahead of pace.
const PaceSlack = 5.0

// Pace is the pace mark of a window at now: the share (0 to 100) of the
// window's time that has gone by, which is what an even spend would have
// used. false when the window's length or reset is unknown, or it has
// already reset.
func Pace(w LimitWindow, now time.Time) (float64, bool) {
	if w.WindowMin <= 0 || w.ResetsAt <= 0 {
		return 0, false
	}
	left := float64(w.ResetsAt - now.Unix())
	span := float64(w.WindowMin) * 60
	if left <= 0 {
		return 0, false
	}
	p := (1 - left/span) * 100
	return math.Max(0, math.Min(100, p)), true
}
