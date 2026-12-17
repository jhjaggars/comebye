package server

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The release side keeps its own copy of a few of the to-do list's facts
// (service.go): they must be the list's.
func TestReleaseSideSharesTheListsFacts(t *testing.T) {
	if rollout.ItemMaxQuestion != todo.TodoMaxQuestion || rollout.ItemMaxContext != todo.TodoMaxContext {
		t.Errorf("item limits %d/%d, the list's %d/%d", rollout.ItemMaxQuestion, rollout.ItemMaxContext, todo.TodoMaxQuestion, todo.TodoMaxContext)
	}
	if rollout.HubCreator != todo.AutoCreator {
		t.Errorf("hubCreator %q, AutoCreator %q", rollout.HubCreator, todo.AutoCreator)
	}
	if rollout.ErrItemClosed.Error() != todo.ErrTodoClosed.Error() || rollout.ErrItemDup.Error() != todo.ErrAutoDup.Error() {
		t.Errorf("the release side's errors read differently from the list's")
	}
}

// todoItems is the to-do list in the release side's terms: a Mutate writes
// back what fn changed, a closed item reads errItemClosed, and an alarm is
// one per AutoKey.
func TestTodoItemsAdapter(t *testing.T) {
	ts := todo.NewTodoStore(filepath.Join(t.TempDir(), "todo.json"))
	items := todoItems{ts}
	it, _, err := ts.Add(todo.Todo{Question: "Release v1.2.3 (abcdef0)?", Kind: "release", CreatedBy: "user",
		Release: &rollout.TodoRelease{Version: "v1.2.3", Commit: "abcdef0123456789abcdef0123456789abcdef01", State: rollout.RelPending}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	got, err := items.Mutate(it.ID, func(t *rollout.Item) error {
		rel := *t.Release
		rel.RolloutNote = "noted"
		t.Release = &rel
		t.State, t.ClosedBy, t.ClosedAt, t.DropNotice = todo.TodoDone, "comebye", &now, true
		return nil
	})
	if err != nil || got.State != todo.TodoDone || got.Release.RolloutNote != "noted" {
		t.Fatalf("Mutate = %+v, %v", got, err)
	}
	back, _ := ts.Get(it.ID)
	if back.State != todo.TodoDone || back.ClosedBy != "comebye" || back.Release.RolloutNote != "noted" || back.Notice != nil {
		t.Fatalf("stored %+v", back)
	}
	if _, err := items.Close(it.ID, todo.TodoDone, rollout.HubCreator, "again"); !errors.Is(err, rollout.ErrItemClosed) {
		t.Fatalf("closing a closed item: %v, want errItemClosed", err)
	}
	a := rollout.Alarm{Question: "The v1.2.3 upgrade of w1 failed", Context: "why", Kind: "action", LinkLabel: "Open", LinkURL: "/#/todo/" + it.ID,
		CreatedBy: rollout.HubCreator, Source: rollout.SourceRollout, AutoKey: "k1"}
	first, err := items.AddAlarm(a)
	if err != nil || first.ID == "" || first.Source != rollout.SourceRollout {
		t.Fatalf("AddAlarm = %+v, %v", first, err)
	}
	if dup, err := items.AddAlarm(a); !errors.Is(err, rollout.ErrItemDup) || dup.ID != first.ID {
		t.Fatalf("second AddAlarm = %+v, %v; want the first and errItemDup", dup, err)
	}
	stored, _ := ts.Get(first.ID)
	if len(stored.Links) != 1 || stored.Links[0].URL != a.LinkURL || stored.CreatedBy != rollout.HubCreator || stored.Kind != "action" {
		t.Fatalf("alarm stored as %+v", stored)
	}
}
