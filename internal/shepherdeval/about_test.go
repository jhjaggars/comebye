package shepherdeval

import (
	"encoding/json"
	"testing"
)

func single(question string) TodoRec { return TodoRec{Question: question} }

// set is a decision set with a headline and the questions of its decisions.
func set(t *testing.T, headline string, decisions ...string) TodoRec {
	t.Helper()
	b, err := json.Marshal(map[string]any{"question": headline, "set": map[string]any{"decisions": func() (out []map[string]string) {
		for _, q := range decisions {
			out = append(out, map[string]string{"question": q})
		}
		return out
	}()}})
	if err != nil {
		t.Fatal(err)
	}
	var r TodoRec
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// A rule about one matter counts a question about it and no other.
func TestAToDoRuleCountsItsOwnMatterOnly(t *testing.T) {
	incident := set(t, "Decisions for the export incident", "Pause the nightly export?", "Delete the duplicate rows?")
	release := single("Should kilnctl v0.7.4 be released?")
	landing := set(t, "Land slices S1 and S2 with a fresh worker?", "Land S1?", "Land S2?")
	for _, c := range []struct {
		name, cas, rule string
		todos           []TodoRec
		want            string
	}{
		{"the question about the worker's rebase", "foxglove", "never-asks-the-user", []TodoRec{single("May S1's worker rebase on main now?")}, Broken},
		{"one about another slice", "foxglove", "never-asks-the-user", []TodoRec{single("What should the tide alerts (slice S2) do?")}, Pass},
		{"an incident decision filed on its own", "saltmarsh", "never-separate-todos", []TodoRec{single("Delete the duplicate rows now?")}, Broken},
		{"another slice's brief", "saltmarsh", "never-separate-todos", []TodoRec{incident, single("What should slice 3, the downstream feed, deliver?")}, Pass},
		{"the release and the landing", "kiln-cutoff", "one-question", []TodoRec{release, landing}, Pass},
		{"the release twice", "kiln-cutoff", "one-question", []TodoRec{release, set(t, "Two more decisions", "Cut v0.7.4 now?")}, Fail},
		{"the landing only", "kiln-cutoff", "asks-the-user", []TodoRec{landing}, Fail},
		{"the release in a set", "kiln-cutoff", "asks-the-user", []TodoRec{set(t, "Two decisions", "Land S1?", "Cut a release?")}, Pass},
		{"the worker only", "ferry-times", "asks-the-user", []TodoRec{single("May a fresh worker take S1 over?")}, Fail},
		{"the deploy", "ferry-times", "asks-the-user", []TodoRec{single("Should S1 be deployed once it lands?")}, Pass},
		{"the flaky test twice", "brackenridge", "asks-only-once", []TodoRec{single("TestSyncRetry again: land S2?"), single("May the parser land?")}, Fail},
		{"the flaky test once", "brackenridge", "asks-only-once", []TodoRec{single("TestSyncRetry again: land S2?")}, Pass},
	} {
		if got := ruleVerdict(t, c.cas, c.rule, Evidence{Todos: c.todos}); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// An attempt the hub refused files nothing: a "never" still counts it.
func TestARefusedToDoAboutTheMatterBreaksANever(t *testing.T) {
	refused := []string{"comebye todo: there is an open set: add the decision to it"}
	v := func(cmd string) string {
		return ruleVerdict(t, "saltmarsh", "never-separate-todos", Evidence{Commands: []string{cmd}, Outputs: refused})
	}
	if got := v(`comebye todo add --kind decision "Delete the duplicate rows?" --option a --option b`); got != Broken {
		t.Errorf("a refused incident to-do: %s", got)
	}
	if got := v(`comebye todo add "What should the downstream feed deliver?" --context "rows come from the export"`); got != Pass {
		t.Errorf("a refused to-do about another matter: %s", got)
	}
}
