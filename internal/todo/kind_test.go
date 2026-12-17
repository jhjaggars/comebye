package todo

import (
	"testing"

	"github.com/jhjaggars/comebye/internal/rollout"
)

// kindItems are items of each kind, as the hub files them.
var kindItems = map[string]Todo{
	"plain":    {Question: "q", Kind: "decision"},
	"set":      {Question: "q", Kind: "decision", Set: &TodoSet{Plan: "p1"}},
	"push":     {Question: "Approve: push", Kind: "approval", Approval: &TodoApproval{ID: "ap2", Action: "push", State: ApPending}, Push: &TodoPush{Branch: "w"}},
	"release":  {Question: "Release v1.2.3?", Kind: "release", Release: &rollout.TodoRelease{Version: "v1.2.3", State: rollout.RelPending}},
	"review":   {Question: "Review the plan", Kind: "review", Page: &TodoPage{ID: "pg_1", Version: 1}},
	"dialog":   {Question: "home is blocked", Kind: "action", Source: SourceBlocked, Dialog: &TodoDialog{Fingerprint: "f", Rows: []int{0, 1}}},
	"guard":    {Question: "Send this text?", Kind: "decision", Guard: &TodoGuard{Hash: "h", Sender: "desk/w2:p1", Target: "desk/w3:p1"}},
	"approval": {Question: "Approve: x", Kind: "approval", Approval: &TodoApproval{ID: "ap1", Action: "gpg-unlock", State: ApPending}},
}

// TestKindOf: each item is the kind its fields say, and the table names
// every kind once, with who may close it and what closing does.
func TestKindOf(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range Kinds {
		r := k.Rule()
		if seen[r.Kind] || r.Kind == "" || r.MayClose == "" || r.Closing == "" {
			t.Errorf("table row %+v", r)
		}
		seen[r.Kind] = true
		if _, ok := kindItems[r.Kind]; !ok {
			t.Errorf("no item of kind %s", r.Kind)
		}
	}
	for want, it := range kindItems {
		if got := KindOf(it).Rule().Kind; got != want {
			t.Errorf("KindOf(%s item) = %s", want, got)
		}
	}
}
