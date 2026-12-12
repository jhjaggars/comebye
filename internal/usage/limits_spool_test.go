package usage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSpoolIsTakenInAndEmptied(t *testing.T) {
	state := t.TempDir()
	dir := LimitsSpoolDir(state)
	now := time.Unix(1_800_000_000, 0)
	acct := AccountKey("claude", "acct-test-1")
	if err := WriteLimitsSpool(dir, Limits{Provider: "claude", Account: acct, Plan: "max",
		Windows: []LimitWindow{{ID: "five_hour", UsedPct: 12, ResetsAt: now.Unix() + 3600, Seen: now.Unix()}}, Seen: now.Unix(), Source: "statusline"}); err != nil {
		t.Fatal(err)
	}
	// Refused: no account, no windows, an email for an account.
	for _, l := range []Limits{{Provider: "claude", Windows: []LimitWindow{{ID: "w"}}}, {Provider: "claude", Account: acct},
		{Provider: "claude", Account: "someone@example.com", Windows: []LimitWindow{{ID: "w"}}}} {
		if err := WriteLimitsSpool(dir, l); err == nil {
			t.Errorf("%+v was written", l)
		}
	}
	os.WriteFile(filepath.Join(dir, "junk.json"), []byte("{"), 0o600)
	if fi, err := os.Stat(filepath.Join(dir, "claude-"+acct+".json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("spool file: %v %v", fi, err)
	}
	st, err := OpenLimits(filepath.Join(state, "limits.json"), "host-a")
	if err != nil {
		t.Fatal(err)
	}
	st.SetClock(func() time.Time { return now })
	if n := st.IngestSpool(dir); n != 1 {
		t.Fatalf("ingested %d", n)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("left in the spool: %v", ents)
	}
	snap := st.Snapshot()
	if len(snap.Limits) != 1 || snap.Limits[0].Account != acct || snap.Limits[0].Windows[0].Host != "host-a" || snap.Limits[0].Plan != "max" {
		t.Fatalf("snapshot = %+v", snap)
	}
	// A missing spool is nothing to take in.
	if n := st.IngestSpool(filepath.Join(state, "none")); n != 0 {
		t.Fatalf("ingested %d", n)
	}
}
