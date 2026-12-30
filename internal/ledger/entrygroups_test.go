package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Entry's groups are embedded structs, so that the stored file and the API
// stay flat. testdata/ledger_before_groups.json was written before the
// fields were grouped, with every field of its first entry set;
// ledger_golden.json is the same ledger as it is written now (only the
// order of the keys differs).

func rewritten(t *testing.T, from string) []byte {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ledger.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	err = s.save()
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEntryGroupsKeepTheStoredFile(t *testing.T) {
	const before, golden = "testdata/ledger_before_groups.json", "testdata/ledger_golden.json"
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got := rewritten(t, golden); string(got) != string(want) {
		t.Errorf("the golden ledger is not written back byte for byte:\n%s", got)
	}
	if got := rewritten(t, before); string(got) != string(want) {
		t.Errorf("a ledger from before the groups is not written as the golden one:\n%s", got)
	}
	old, err := os.ReadFile(before)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(old, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Error("the keys and values differ from those written before the groups")
	}
}

// Go drops both fields, silently, when two embedded structs hold one JSON
// name, and an embedded type's MarshalJSON or String would become Entry's.
func TestEntryGroupsStayFlat(t *testing.T) {
	seen := map[string]bool{}
	var walk func(reflect.Type)
	walk = func(ty reflect.Type) {
		for i := range ty.NumField() {
			f := ty.Field(i)
			if f.Anonymous {
				if n := reflect.PointerTo(f.Type).NumMethod(); n != 0 {
					t.Errorf("%s has %d methods: Entry would inherit them", f.Type.Name(), n)
				}
				walk(f.Type)
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" || seen[name] {
				t.Errorf("%s.%s: JSON name %q is empty or used twice", ty.Name(), f.Name, name)
			}
			seen[name] = true
		}
	}
	walk(reflect.TypeOf(Entry{}))

	var old struct{ Entries []map[string]any }
	b, err := os.ReadFile("testdata/ledger_before_groups.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatal(err)
	}
	for k := range old.Entries[0] {
		if !seen[k] {
			t.Errorf("Entry has lost the JSON key %q", k)
		}
	}
}

// A restart starts a new round: the whole round group goes, and what spans
// rounds stays.
func TestRestartResetsTheRoundGroup(t *testing.T) {
	s, err := Open("testdata/ledger_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	s.path = "" // keep the golden file as it is
	before, ok := s.Get("h000000000001")
	if !ok {
		t.Fatal("no entry")
	}
	round := reflect.ValueOf(before.RoundState)
	for i := range round.NumField() {
		if round.Field(i).IsZero() {
			t.Fatalf("set %s in the golden ledger", round.Type().Field(i).Name)
		}
	}
	after, err := s.Restart(before.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.RoundState, RoundState{}) {
		t.Errorf("the round group survived: %+v", after.RoundState)
	}
	if after.Mark != nil || after.MarkedFrom != "" || after.LostAt != nil || after.Callback != nil {
		t.Errorf("mark, lost or callback survived: %+v", after)
	}
	want := before
	want.Status, want.RoundState = Running, RoundState{}
	want.Mark, want.MarkedFrom, want.LostAt, want.Callback = nil, "", nil, nil
	if !reflect.DeepEqual(after, want) {
		t.Errorf("a restart changed more:\n got %+v\nwant %+v", after, want)
	}
}
