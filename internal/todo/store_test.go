package todo

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTodoStoreLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "json")
	st := NewTodoStore(path)
	now := time.Now()
	st.Now = func() time.Time { return now }
	for i := 0; i < TodoRate; i++ {
		if _, _, err := st.Add(Todo{Question: string(rune('a'+i)) + "q", CreatedBy: "x", CreatedByID: "h/p"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.Add(Todo{Question: "over", CreatedBy: "x", CreatedByID: "h/p"}); err != ErrTodoRate {
		t.Fatalf("err = %v", err)
	}
	now = now.Add(2 * time.Minute)
	if _, _, err := st.Add(Todo{Question: "later", CreatedBy: "x", CreatedByID: "h/p"}); err != nil {
		t.Fatal(err)
	}
	// Persisted and reloaded.
	re, err := OpenTodoStore(path)
	if err != nil || len(re.List("")) != TodoRate+1 {
		t.Fatalf("reload = %v %d", err, len(re.List("")))
	}
	// Settled items go after the retention.
	id := re.List("")[0].ID
	re.Close(id, TodoDone, "me", "")
	re.Now = func() time.Time { return now.Add(TodoRetention + time.Hour) }
	if len(re.List("all")) != TodoRate {
		t.Fatalf("not pruned: %d", len(re.List("all")))
	}
	// The cap on active items.
	full := NewTodoStore("")
	for i := 0; i < TodoMaxActive; i++ {
		full.Data.Items = append(full.Data.Items, Todo{ID: "t", State: TodoOpen, Question: "q"})
	}
	if _, _, err := full.Add(Todo{Question: "one more"}); err != ErrTodoFull {
		t.Fatalf("err = %v", err)
	}
}

// An agent's CreatedBy gains its name once the fleet learns it; asking the
// same question after that is still the same item, decided by its id.
func TestTodoDuplicateFollowsTheAgentNotItsName(t *testing.T) {
	st := NewTodoStore("")
	w := &TodoAgent{ID: "desk/w9:p1"}
	first, dup, err := st.Add(Todo{Question: "q", CreatedBy: "desk/w9:p1", CreatedByID: "desk/w9:p1", Waiting: w})
	if err != nil || dup {
		t.Fatalf("first: %v %v", dup, err)
	}
	again, dup, err := st.Add(Todo{Question: "q", CreatedBy: "chat-garage (desk/w9:p1)", CreatedByID: "desk/w9:p1", Waiting: w})
	if err != nil || !dup || again.ID != first.ID {
		t.Fatalf("named again: dup=%v id=%s want %s, %v", dup, again.ID, first.ID, err)
	}
	// Another agent with the same name is not the same author.
	other, dup, err := st.Add(Todo{Question: "q", CreatedBy: "chat-garage (desk/w9:p1)", CreatedByID: "desk/w8:p1", Waiting: w})
	if err != nil || dup || other.ID == first.ID {
		t.Fatalf("other agent: dup=%v %v", dup, err)
	}
	// The user (no id) still dedupes by name.
	u, _, _ := st.Add(Todo{Question: "mine", CreatedBy: "me"})
	if again, dup, _ := st.Add(Todo{Question: "mine", CreatedBy: "me"}); !dup || again.ID != u.ID {
		t.Fatalf("user dup = %v", dup)
	}
}

func TestAutoQuestionDedupesPerQuestionAcrossWordings(t *testing.T) {
	st := NewTodoStore("")
	w := &TodoAgent{ID: "desk/w9:p1"}
	if _, err := st.AddAuto(Todo{Question: "home asks: Should I commit?", CreatedBy: "hub", Source: SourceQuestion, AutoKey: "k1", Waiting: w}); err != nil {
		t.Fatal(err)
	}
	if !st.ActiveQuestion("desk/w9:p1", "home asks:  should I COMMIT ?") || st.ActiveQuestion("desk/w8:p1", "home asks: Should I commit?") ||
		st.ActiveQuestion("desk/w9:p1", "Should I push?") {
		t.Fatal("same agent and question only")
	}
}
