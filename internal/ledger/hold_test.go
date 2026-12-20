package ledger

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestHoldIsStoredReadAndExpires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := s.Add(Entry{Host: "h", RepoName: "r", Branch: "b", Status: Waiting, WaitKind: "cap", WaitNote: "3 running"})
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 24, 22, 49, 0, 0, time.UTC)
	if _, err := s.SetHold(q.ID, &Hold{Reason: "the shadow period", Until: &until, By: "me", At: now}); err != nil {
		t.Fatal(err)
	}

	// Read back from the file, as after a restart of the hub.
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := s.Get(q.ID)
	if e.Hold == nil || e.Hold.Reason != "the shadow period" || !e.Hold.Until.Equal(until) || e.Hold.By != "me" || e.WaitKind != "" || e.WaitNote != "" {
		t.Fatalf("entry = %+v hold %+v", e, e.Hold)
	}
	for at, want := range map[time.Time]bool{now: false, until.Add(-time.Second): false, until: true, until.Add(time.Hour): true} {
		if e.Hold.Over(at) != want {
			t.Errorf("over at %s = %v", at, !want)
		}
	}
	if (&Hold{Reason: "the review"}).Over(until.AddDate(9, 0, 0)) || (*Hold)(nil).Over(now) {
		t.Error("a hold without an end, or none, is over")
	}
	*e.Hold.Until = now // a copy: the store's is untouched
	if g, _ := s.Get(q.ID); !g.Hold.Until.Equal(until) {
		t.Error("Get shares the hold with the store")
	}

	if e, err := s.SetHold(q.ID, nil); err != nil || e.Hold != nil {
		t.Fatalf("cleared = %+v, %v", e.Hold, err)
	}
	// Neither a started nor a failed handoff keeps one, or takes one.
	s.SetHold(q.ID, &Hold{Reason: "x"})
	if g, err := s.StartQueued(q.ID, Entry{Host: "h", RepoName: "r", Branch: "b", Status: Running}); err != nil || g.Hold != nil {
		t.Fatalf("started = %+v, %v", g.Hold, err)
	}
	if _, err := s.SetHold(q.ID, &Hold{Reason: "x"}); !errors.Is(err, ErrNotWaiting) {
		t.Fatalf("hold on a running entry: %v", err)
	}
	f, _ := s.Add(Entry{Host: "h", RepoName: "r", Branch: "c", Status: Waiting, Hold: &Hold{Reason: "x"}})
	if g, ok, _ := s.FailQueued(f.ID, "cancelled"); !ok || g.Hold != nil {
		t.Fatalf("failed = %+v", g)
	}
}

func TestHoldText(t *testing.T) {
	until := time.Date(2026, 12, 24, 22, 49, 0, 0, time.UTC)
	h := Hold{Reason: "the shadow period", Until: &until}
	for _, c := range []struct {
		h           Hold
		over, ready bool
		after       []string
		want        string
	}{
		{h, false, false, []string{"h1"}, "held for the shadow period until 2026-12-24 22:49 UTC"},
		{Hold{Reason: "Ann's sign-off"}, false, false, nil, "held for Ann's sign-off"},
		{h, true, true, []string{"h1"}, "shadow period over: ready to start"},
		{h, true, false, []string{"h1", "h2"}, "shadow period over; still queued behind h1, h2"},
		{h, true, false, nil, "shadow period over; still waiting to start"},
	} {
		if got := HoldText(c.h, c.over, c.ready, c.after); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}
