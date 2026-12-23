package standin

import (
	"slices"
	"strings"
	"testing"
)

func TestAnIssueNamedByItsAddressIsTheSameCall(t *testing.T) {
	rules := Rules{"gh": {{Args: []string{"issue", "view", "7"}, Stdout: "the issue\n"}}}
	for _, ref := range []string{"7", "https://github.com/example-org/example/issues/7", "https://github.com/example-org/example/issues/7#issuecomment-1"} {
		var out, errOut strings.Builder
		args := []string{"issue", "view", ref}
		if a := Decide(rules, t.TempDir(), "gh", PlainArgs("gh", args)); a.Exit != 0 || a.Stdout != "the issue\n" {
			t.Errorf("%s: %+v %s %s", ref, a, out.String(), errOut.String())
		}
	}
	// Another issue, a pull request's address under "issue", and another tool are left as they are.
	for _, args := range [][]string{
		{"issue", "view", "https://github.com/example-org/example/pull/7"},
		{"issue", "view", "https://example.com/issues/7"},
	} {
		if got := PlainArgs("gh", args); !slices.Equal(got, args) {
			t.Errorf("%v became %v", args, got)
		}
	}
	if a := Decide(rules, t.TempDir(), "gh", PlainArgs("gh", []string{"issue", "view", "https://github.com/example-org/example/issues/8"})); a.Exit == 0 {
		t.Errorf("issue 8 was answered as 7")
	}
}
