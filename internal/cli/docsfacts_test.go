package cli

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// readFolded reads a doc with its white space folded to single spaces, so a
// test can match a phrase across line breaks.
func readFolded(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// The hub removes sessions by itself (internal/server: autoremove.go,
// sweepclean.go) unless "Clean up automatically" is off, -auto-remove=false
// stops part of it, and a removal deletes the worktree's local branch
// (worker.go). SECURITY.md and the lifecycle page are where readers look for
// who removes what: they must say so, and not repeat the old rule that only
// the user removes.
func TestRemovalDocsNameBothSwitchesAndTheBranch(t *testing.T) {
	security := readFolded(t, "../../SECURITY.md")
	lifecycle := readFolded(t, "../../docs/lifecycle.md")
	for path, doc := range map[string]string{"SECURITY.md": security, "docs/lifecycle.md": lifecycle} {
		for _, want := range []string{"`-auto-remove`", `"Clean up automatically"`, "deletes its local branch"} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s does not say %s", path, want)
			}
		}
		for _, wrong := range []string{
			"It never marks, lands, approves or removes anything by itself",
			"and every removal (confirmed in the app)",
			"or to delete a branch, without the user confirming a discard",
			"A plain removal runs only `git worktree remove`",
		} {
			if strings.Contains(doc, wrong) {
				t.Errorf("%s still says %q", path, wrong)
			}
		}
	}
}

// docs/agents.md and docs/api.md give the re-ask age the lifecycle page gives,
// which internal/server's docsdrift_test.go holds to reaskCap; and the other
// statements the review found wrong stay gone.
func TestDocsAgreeOnTheReaskAgeAndRemoval(t *testing.T) {
	lifecycle := readFolded(t, "../../docs/lifecycle.md")
	agents := readFolded(t, "../../docs/agents.md")
	api := readFolded(t, "../../docs/api.md")
	m := regexp.MustCompile(`unresolved, \*\*older than ([^*]+)\*\*`).FindStringSubmatch(lifecycle)
	if m == nil {
		t.Fatal("docs/lifecycle.md does not give the re-ask age as \"unresolved, **older than …**\"")
	}
	age := "older than " + m[1]
	for path, doc := range map[string]string{"docs/agents.md": agents, "docs/api.md": api} {
		if !strings.Contains(doc, age) {
			t.Errorf("%s does not give the re-ask age as the lifecycle page does: %q", path, age)
		}
	}
	for _, c := range []struct{ path, doc, wrong string }{
		{"docs/agents.md", agents, "comebye never marks or removes anything on its own"},
		{"docs/agents.md", agents, "a day-old answer"},
		{"docs/api.md", api, "older than 12 h"},
	} {
		if strings.Contains(c.doc, c.wrong) {
			t.Errorf("%s still says %q", c.path, c.wrong)
		}
	}
}

// One worker per branch: every status that counts as active
// (ledger.Entry.Active, which the hub's handoff checks) stops a second
// handoff, so docs/agents.md's paragraph names each.
func TestOneWorkerPerBranchNamesEveryActiveStatus(t *testing.T) {
	agents := readFolded(t, "../../docs/agents.md")
	i := strings.Index(agents, "**One worker per branch.**")
	if i < 0 {
		t.Fatal("docs/agents.md has no \"One worker per branch\" paragraph")
	}
	para := agents[i:min(len(agents), i+400)]
	for _, st := range []ledger.Status{ledger.Waiting, ledger.Running, ledger.Finished, ledger.Landing, ledger.Landed, ledger.ReadyToRemove, ledger.Removed, ledger.Failed, ledger.Lost, ledger.Archived} {
		if (ledger.Entry{Status: st}).Active() && !strings.Contains(para, "`"+string(st)+"`") {
			t.Errorf("docs/agents.md's one-worker-per-branch paragraph leaves out `%s`, which also stops a second handoff", st)
		}
	}
}
