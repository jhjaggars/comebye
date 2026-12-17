package vocab

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/jhjaggars/comebye/web"
)

// Each shared list has one Go definition here; the copies in the app and the
// Python module sit in marked blocks that must hold exactly the same values,
// in the same order. The app's blocks may sit in any script the page loads
// (web.PageSource joins them), so moving one between scripts changes nothing.
func TestBlocksMatchGo(t *testing.T) {
	cases := []struct {
		file, block string
		want        []string
	}{
		{"web", "board-statuses", BoardStatuses},
		{"web", "id-patterns", []string{PageIDPattern, TodoIDPattern}},
		{"../apipy/comebye/__init__.py", "active-statuses", ActiveStatuses},
		{"../apipy/comebye/__init__.py", "board-statuses", BoardStatuses},
	}
	for _, c := range cases {
		var b []byte
		var err error
		if c.file == "web" {
			b, err = web.PageSource()
		} else {
			b, err = os.ReadFile(c.file)
		}
		if err != nil {
			t.Fatal(err)
		}
		got, err := Block(string(b), c.block)
		if err != nil {
			t.Errorf("%s: %v", c.file, err)
			continue
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s block %s = %q, Go has %q", c.file, c.block, got, c.want)
		}
	}
}

// The two status lists differ by archived alone, and board is in active order.
func TestStatusLists(t *testing.T) {
	if want := append(slices.Clone(BoardStatuses), "archived"); !slices.Equal(ActiveStatuses, want) {
		t.Fatalf("ActiveStatuses = %q, want board + archived %q", ActiveStatuses, want)
	}
}

func TestIDPatterns(t *testing.T) {
	page := regexp.MustCompile("^" + PageIDPattern + "$")
	todo := regexp.MustCompile("^" + TodoIDPattern + "$")
	for s, want := range map[string][2]bool{
		"pg_0123456789": {true, false}, "pg_012345678": {false, false}, "pg_ABCDEF0123": {false, false},
		"t0123abcdef": {false, true}, "t0123abcde": {false, false},
	} {
		if page.MatchString(s) != want[0] || todo.MatchString(s) != want[1] {
			t.Errorf("%q: page %v todo %v, want %v", s, page.MatchString(s), todo.MatchString(s), want)
		}
	}
}

func TestBlockParse(t *testing.T) {
	src := "x\n// vocab:begin a (note)\nconst A = [\"one\", 'two'];\n// a \"comment\" is skipped\n// vocab:end a\n# vocab:begin ab\nB = (\"three\",)\n# vocab:end ab\n"
	if got, err := Block(src, "a"); err != nil || !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("a = %q, %v", got, err)
	}
	if got, err := Block(src, "ab"); err != nil || !slices.Equal(got, []string{"three"}) {
		t.Fatalf("ab = %q, %v", got, err)
	}
	for _, bad := range []string{"", "// vocab:begin a\n", "// vocab:begin a\n// vocab:end a\n// vocab:begin a\n// vocab:end a\n"} {
		if _, err := Block(bad, "a"); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}
