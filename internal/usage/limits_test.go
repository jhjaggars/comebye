package usage

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var limitsT0 = time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)

// fixture: one account's five-hour and weekly windows, read at seen.
func limitsFixture(account string, seen time.Time, five, week float64) Limits {
	return Limits{Provider: "claude", Account: account, Plan: "max", Source: "fixture", Seen: seen.Unix(),
		Windows: []LimitWindow{
			{ID: "seven_day", Label: "week", UsedPct: week, WindowMin: 7 * 24 * 60, ResetsAt: seen.Add(72 * time.Hour).Unix()},
			{ID: "five_hour", Label: "5 hours", UsedPct: five, WindowMin: 300, ResetsAt: seen.Add(2 * time.Hour).Unix()},
		}}
}

func openLimitsAt(t *testing.T, host string, now *time.Time) *LimitsStore {
	t.Helper()
	st, err := OpenLimits(filepath.Join(t.TempDir(), "limits.json"), host)
	if err != nil {
		t.Fatal(err)
	}
	st.SetClock(func() time.Time { return *now })
	return st
}

func TestAccountKeyIsAHash(t *testing.T) {
	k := AccountKey("claude", "org-0000-test")
	if k == "" || strings.Contains(k, "org") || k != AccountKey("claude", " org-0000-test ") || k == AccountKey("codex", "org-0000-test") {
		t.Fatalf("key %q", k)
	}
	if !limitIDRE.MatchString(k) {
		t.Fatalf("key %q is not a valid account", k)
	}
}

// Two hosts signed in to one account show as one box: each window is the
// newest reading of it, and both hosts are listed.
func TestTwoHostsOnOneAccountMergeToOneBox(t *testing.T) {
	now := limitsT0
	hub := openLimitsAt(t, "hub-a", &now)
	acct := AccountKey("claude", "acct-1")

	// The hub read the account at t0; the peer read it ten minutes later,
	// but only its five-hour window.
	if err := hub.Record(limitsFixture(acct, limitsT0, 20, 40)); err != nil {
		t.Fatal(err)
	}
	peer := limitsFixture(acct, limitsT0.Add(10*time.Minute), 35, 0)
	peer.Windows = peer.Windows[1:] // five_hour only
	peer.Plan = ""
	now = limitsT0.Add(15 * time.Minute)
	hub.MergePeer("host-b", LimitsSnapshot{Host: "someone-else", Limits: []Limits{peer}})

	got := hub.Merged()
	if len(got) != 1 {
		t.Fatalf("%d boxes, want 1: %+v", len(got), got)
	}
	b := got[0]
	if b.Account != acct || b.Plan != "max" || strings.Join(b.Hosts, ",") != "host-b,hub-a" {
		t.Fatalf("box %+v", b)
	}
	if b.Seen != limitsT0.Add(10*time.Minute).Unix() || b.Stale {
		t.Fatalf("seen %d stale %v", b.Seen, b.Stale)
	}
	if len(b.Windows) != 2 || b.Windows[0].ID != "five_hour" || b.Windows[1].ID != "seven_day" {
		t.Fatalf("windows %+v", b.Windows)
	}
	// The five-hour window is the peer's newer reading (and says so, not
	// the name the peer gave itself); the week is the hub's.
	if w := b.Windows[0]; w.UsedPct != 35 || w.Host != "host-b" {
		t.Fatalf("five-hour %+v", w)
	}
	if w := b.Windows[1]; w.UsedPct != 40 || w.Host != "hub-a" {
		t.Fatalf("week %+v", w)
	}

	// A second account stays its own box.
	other := AccountKey("claude", "acct-2")
	hub.MergePeer("host-b", LimitsSnapshot{Limits: []Limits{peer, limitsFixture(other, now, 1, 2)}})
	if got := hub.Merged(); len(got) != 2 {
		t.Fatalf("%d boxes, want 2", len(got))
	}
}

// The merge does not depend on the order hosts come in, even on equal
// readings.
func TestMergeLimitsOrderIndependent(t *testing.T) {
	acct := AccountKey("codex", "acct-1")
	a, _ := sanitizeLimits(limitsFixture(acct, limitsT0, 10, 10), "host-a")
	b, _ := sanitizeLimits(limitsFixture(acct, limitsT0, 90, 90), "host-b")
	x, _ := json.Marshal(MergeLimits([]Limits{a, b}, limitsT0))
	y, _ := json.Marshal(MergeLimits([]Limits{b, a}, limitsT0))
	if string(x) != string(y) {
		t.Fatalf("order changed the merge:\n%s\n%s", x, y)
	}
	if m := MergeLimits([]Limits{b, a}, limitsT0); m[0].Windows[0].Host != "host-a" {
		t.Fatalf("tie went to %q", m[0].Windows[0].Host)
	}
}

// An old reading is marked stale, a window past its reset is marked passed:
// both are still answered, with the numbers they had.
func TestLimitsStaleAndPassedAreShown(t *testing.T) {
	now := limitsT0
	st := openLimitsAt(t, "hub-a", &now)
	acct := AccountKey("claude", "acct-1")
	if err := st.Record(limitsFixture(acct, limitsT0, 80, 50)); err != nil {
		t.Fatal(err)
	}
	if b := st.Merged()[0]; b.Stale || b.Windows[0].Passed || b.Windows[0].Stale {
		t.Fatalf("fresh reading marked: %+v", b)
	}
	now = limitsT0.Add(LimitsStaleAfter + time.Minute)
	if b := st.Merged()[0]; !b.Stale || !b.Windows[0].Stale || b.Windows[0].Passed {
		t.Fatalf("after %v: %+v", LimitsStaleAfter, b)
	}
	now = limitsT0.Add(3 * time.Hour) // past the five-hour reset, not the week's
	b := st.Merged()[0]
	if !b.Windows[0].Passed || b.Windows[0].UsedPct != 80 || b.Windows[1].Passed {
		t.Fatalf("after the reset: %+v", b.Windows)
	}
	// Retention: an account unread for two weeks is gone.
	now = limitsT0.Add(LimitsRetention + time.Hour)
	if got := st.Merged(); len(got) != 0 {
		t.Fatalf("kept %+v", got)
	}
	st.Prune()
	if len(st.Snapshot().Limits) != 0 {
		t.Fatal("prune kept the account")
	}
}

// A recording replaces the windows it names and keeps the others.
func TestLimitsRecordKeepsUnnamedWindows(t *testing.T) {
	now := limitsT0
	st := openLimitsAt(t, "hub-a", &now)
	acct := AccountKey("claude", "acct-1")
	_ = st.Record(limitsFixture(acct, limitsT0, 10, 20))
	now = limitsT0.Add(time.Minute)
	if err := st.Record(Limits{Provider: "claude", Account: acct, Windows: []LimitWindow{{ID: "five_hour", UsedPct: 12, WindowMin: 300}}}); err != nil {
		t.Fatal(err)
	}
	l := st.Snapshot().Limits[0]
	if len(l.Windows) != 2 || l.Windows[0].UsedPct != 12 || l.Windows[0].Seen != now.Unix() || l.Windows[1].UsedPct != 20 || l.Plan != "max" {
		t.Fatalf("%+v", l)
	}
}

func TestLimitsSanitized(t *testing.T) {
	now := limitsT0
	st := openLimitsAt(t, "hub-a", &now)
	for _, bad := range []Limits{
		{Provider: "claude", Account: "", Windows: []LimitWindow{{ID: "w", UsedPct: 1}}},
		{Provider: "", Account: "abc", Windows: []LimitWindow{{ID: "w", UsedPct: 1}}},
		{Provider: "claude", Account: "Some Name", Windows: []LimitWindow{{ID: "w", UsedPct: 1}}},
		{Provider: "claude", Account: "someone@example.com", Windows: []LimitWindow{{ID: "w", UsedPct: 1}}},
		{Provider: "claude", Account: "abc"}, // no windows
	} {
		if err := st.Record(bad); err == nil {
			t.Errorf("recorded %+v", bad)
		}
	}
	in := Limits{Provider: "Claude", Account: "abc", Windows: []LimitWindow{
		{ID: "five_hour", UsedPct: 140, WindowMin: -5},
		{ID: "five_hour", UsedPct: 1}, // a second of the same id
		{ID: "BAD ID", UsedPct: 1},
		{ID: "nan", UsedPct: math.NaN()},
		{ID: "neg", UsedPct: -3},
	}}
	if err := st.Record(in); err != nil {
		t.Fatal(err)
	}
	l := st.Snapshot().Limits[0]
	if l.Provider != "claude" || len(l.Windows) != 2 {
		t.Fatalf("%+v", l)
	}
	for _, w := range l.Windows {
		if (w.ID == "five_hour" && (w.UsedPct != 100 || w.WindowMin != 0)) || (w.ID == "neg" && w.UsedPct != 0) || w.Host != "hub-a" {
			t.Fatalf("window %+v", w)
		}
	}
	// A peer cannot flood the hub.
	var many []Limits
	for i := range maxLimitAccounts + 5 {
		many = append(many, limitsFixture(AccountKey("claude", string(rune('a'+i))), now, 1, 1))
	}
	st.MergePeer("host-b", LimitsSnapshot{Limits: many})
	if n := len(st.Merged()); n != maxLimitAccounts+1 {
		t.Fatalf("%d accounts", n)
	}
}

// No stored or answered snapshot holds an email-shaped string, wherever a
// reader or a peer tried to put one.
func TestLimitsNeverHoldAnEmail(t *testing.T) {
	const mail = "someone@example.com"
	now := limitsT0
	dir := t.TempDir()
	path := filepath.Join(dir, "limits.json")
	st, err := OpenLimits(path, "hub-a")
	if err != nil {
		t.Fatal(err)
	}
	st.SetClock(func() time.Time { return now })
	acct := AccountKey("claude", mail)
	l := limitsFixture(acct, now, 5, 5)
	l.Plan = "max (" + mail + ")"
	l.Source = mail
	l.Extra = map[string]string{"owner": mail, mail: "x", "credits": "12"}
	l.Windows[0].Label = "week for " + mail
	l.Windows[0].Source = "<" + mail + ">"
	l.Windows[0].Host = mail
	l.Hosts = []string{mail}
	if err := st.Record(l); err != nil {
		t.Fatal(err)
	}
	st.MergePeer("host-b", LimitsSnapshot{Host: mail, Limits: []Limits{l}})
	st.PeerFailed("host-c", "login "+mail+" expired")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	check := func(what string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if HasEmail(string(b)) {
			t.Fatalf("%s holds an email: %s", what, b)
		}
	}
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if HasEmail(string(file)) {
		t.Fatalf("limits.json holds an email: %s", file)
	}
	check("snapshot", st.Snapshot())
	check("merged", st.Merged())
	check("peers", st.Peers())
	if got := st.Merged(); len(got) != 1 || got[0].Extra["credits"] != "12" {
		t.Fatalf("lost the clean fields: %+v", got)
	}

	// A file written by hand, or by an older build, is cleaned on reading.
	raw := `{"v":1,"host":"hub-a","own":[{"provider":"claude","account":"abc","plan":"` + mail + `","windows":[{"id":"five_hour","used_pct":3,"label":"` + mail + `","seen":1}],"seen":1}],` +
		`"peers":{"host-b":{"ok":1,"err":"` + mail + `","limits":[{"provider":"claude","account":"abc","windows":[{"id":"w","used_pct":1,"host":"` + mail + `"}],"hosts":["` + mail + `"]}]}}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	st2, err := OpenLimits(path, "hub-a")
	if err != nil {
		t.Fatal(err)
	}
	st2.SetClock(func() time.Time { return time.Unix(2, 0) })
	check("reopened snapshot", st2.Snapshot())
	check("reopened merged", st2.Merged())
	check("reopened peers", st2.Peers())
	// Saved with no new reading, the file holds only what was kept.
	if err := st2.Save(); err != nil {
		t.Fatal(err)
	}
	if file, _ := os.ReadFile(path); HasEmail(string(file)) {
		t.Fatalf("rewritten limits.json holds an email: %s", file)
	}
}

func TestLimitsStoreRoundTrip(t *testing.T) {
	now := limitsT0
	dir := t.TempDir()
	path := filepath.Join(dir, "limits.json")
	st, _ := OpenLimits(path, "hub-a")
	st.SetClock(func() time.Time { return now })
	acct := AccountKey("claude", "acct-1")
	_ = st.Record(limitsFixture(acct, now, 10, 20))
	st.MergePeer("host-b", LimitsSnapshot{Limits: []Limits{limitsFixture(acct, now.Add(time.Minute), 11, 21)}})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stat %v %v", fi, err)
	}
	st2, err := OpenLimits(path, "hub-a")
	if err != nil {
		t.Fatal(err)
	}
	st2.SetClock(func() time.Time { return now })
	a, _ := json.Marshal(st.Merged())
	b, _ := json.Marshal(st2.Merged())
	if string(a) != string(b) {
		t.Fatalf("round trip:\n%s\n%s", a, b)
	}
	// A file that cannot be read is an error, never overwritten.
	if err := os.WriteFile(path, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLimits(path, "hub-a"); err == nil {
		t.Fatal("opened a broken file")
	}
}

func TestPaceIsTheShareOfTheWindowGone(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		w    LimitWindow
		want float64
		ok   bool
	}{
		{LimitWindow{WindowMin: 300, ResetsAt: now.Add(150 * time.Minute).Unix()}, 50, true},
		{LimitWindow{WindowMin: 300, ResetsAt: now.Add(300 * time.Minute).Unix()}, 0, true},
		{LimitWindow{WindowMin: 300, ResetsAt: now.Add(400 * time.Minute).Unix()}, 0, true}, // clamped
		{LimitWindow{WindowMin: 300, ResetsAt: now.Unix()}, 0, false},                       // reset
		{LimitWindow{WindowMin: 0, ResetsAt: now.Add(time.Hour).Unix()}, 0, false},
		{LimitWindow{WindowMin: 300}, 0, false},
	} {
		got, ok := Pace(c.w, now)
		if ok != c.ok || math.Abs(got-c.want) > 0.01 {
			t.Errorf("Pace(%+v) = %v %v, want %v %v", c.w, got, ok, c.want, c.ok)
		}
	}
}

// The same plan-limit readings gathered or read again write nothing and tell no one; a new reading does both.
func TestLimitsSaveOnlyWhenAReadingChanged(t *testing.T) {
	now := limitsT0
	st := openLimitsAt(t, "hub", &now)
	save := saver(t, st.path, st.OnSave, st.Save)
	want := func(what string, changed bool) {
		t.Helper()
		now = now.Add(2 * time.Second)
		if w, n := save(); w != changed || n != changed {
			t.Fatalf("%s: wrote %v told %v, want %v", what, w, n, changed)
		}
	}
	acct := AccountKey("claude", "a")
	snap := func(five float64) LimitsSnapshot {
		return LimitsSnapshot{Host: "kube", Limits: []Limits{limitsFixture(acct, limitsT0, five, 20)}}
	}
	st.MergePeer("empty", LimitsSnapshot{Host: "empty"})
	st.MergePeer("kube", snap(10))
	want("the first gather", true)
	st.MergePeer("empty", LimitsSnapshot{Host: "empty", Limits: []Limits{}})
	st.MergePeer("kube", snap(10))
	want("the same readings", false)
	if got := st.Peers()["kube"].OK; got <= limitsT0.Unix() {
		t.Fatalf("the time of the gather did not move: %d", got)
	}
	st.MergePeer("kube", snap(11))
	want("a window moved", true)
	st.PeerFailed("kube", "down")
	want("the peer fails", true)
	st.MergePeer("kube", snap(11))
	want("it answers again", true)
	for _, c := range []struct {
		what    string
		changed bool
	}{{"this host's own reading", true}, {"the same own reading again", false}} {
		if err := st.Record(limitsFixture(acct, limitsT0, 12, 20)); err != nil {
			t.Fatal(err)
		}
		want(c.what, c.changed)
	}
}
