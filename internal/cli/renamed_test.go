package cli

import (
	"strings"
	"testing"
)

const (
	shelvedBody = `{"archived":[{"id":"h1","name":"old-thing","project":"app","branch":"feat/x","archive":{"why":"done","unmerged":0}}],"count":1}`
	startedBody = `{"entry":{"id":"h1","host":"lab","branch":"feat/x","agent_name":"x","agent_id":"lab/w1:p1"}}`
)

// run1 runs one command line against a fresh fake hub.
func run1(t *testing.T, tty, errTTY bool, args ...string) (code int, out, errs, calls string) {
	t.Helper()
	f, e, o, eb := newFake(t)
	f.answers["GET /api/archived"] = answer{body: shelvedBody}
	f.answers["POST /api/archived"] = answer{body: `{"entry":{"id":"h1","agent_name":"old-thing","branch":"feat/x","archive":{}}}`}
	f.answers["POST /api/archived/restore"] = answer{body: `{"entry":{"id":"h1","agent_name":"old-thing","status":"finished"}}`}
	f.answers["POST /api/handoffs/h1/release"] = answer{body: startedBody}
	e.TTY, e.ErrTTY = tty, errTTY
	code = run(e, args...)
	var made []string
	for _, r := range f.reqs {
		made = append(made, r.method+" "+r.path+" "+r.body)
	}
	return code, o.String(), eb.String(), strings.Join(made, "\n")
}

// An old name does exactly what the new one does: same calls, output and
// exit code. Piped, or with --json, it says nothing more.
func TestOldNamesMatchNew(t *testing.T) {
	for _, c := range []struct{ old, now string }{
		{"archived", "shelved"},
		{"archived list --json", "shelved list --json"},
		{"archived add old-thing --reason done", "shelved add old-thing --reason done"},
		{"archived restore old-thing", "shelved restore old-thing"},
		{"archived --bogus", "shelved --bogus"},
		{"archived --help", "shelved --help"},
		{"help archived", "help shelved"},
		{"release h1", "handoff start h1"},
		{"release h1 --json", "handoff start h1 --json"},
		{"release --json h1", "handoff start --json h1"},
		{"release", "handoff start"},
		{"release a b", "handoff start a b"},
		{"release --help", "handoff start --help"},
		{"help release", "help handoff start"},
	} {
		for _, tty := range [][2]bool{{false, false}, {false, true}, {true, false}} {
			oc, oo, oe, or := run1(t, tty[0], tty[1], strings.Fields(c.old)...)
			nc, no, ne, nr := run1(t, tty[0], tty[1], strings.Fields(c.now)...)
			if oc != nc || oo != no || oe != ne || or != nr {
				t.Errorf("tty %v: comebye %s = %d %q %q %q, comebye %s = %d %q %q %q", tty, c.old, oc, oo, oe, or, c.now, nc, no, ne, nr)
			}
		}
		// At a terminal: the new name's output, plus one hint line unless --json.
		oc, oo, oe, _ := run1(t, true, true, strings.Fields(c.old)...)
		nc, no, ne, _ := run1(t, true, true, strings.Fields(c.now)...)
		if oc != nc || oo != no {
			t.Errorf("at a terminal: comebye %s = %d %q, comebye %s = %d %q", c.old, oc, oo, c.now, nc, no)
		}
		if strings.Contains(c.old, "--json") {
			if oe != ne {
				t.Errorf("comebye %s: --json carries a hint: %q", c.old, oe)
			}
			continue
		}
		hint, rest, _ := strings.Cut(oe, "\n")
		if !strings.Contains(hint, "is now `") || !strings.Contains(hint, "still works") || rest != ne {
			t.Errorf("comebye %s: stderr %q, want one hint line then %q", c.old, oe, ne)
		}
		if strings.Contains(ne, "is now `") || strings.Contains(oo, "is now `") {
			t.Errorf("comebye %s: a hint where none belongs: %q %q", c.old, ne, oo)
		}
	}
}

func TestHandoffStart(t *testing.T) {
	code, out, errs, calls := run1(t, false, false, "handoff", "start", "h1")
	if code != 0 || errs != "" || out != "Started feat/x on lab (x, lab/w1:p1).\n" || !strings.HasPrefix(calls, "POST /api/handoffs/h1/release ") {
		t.Errorf("handoff start: %d %q %q %q", code, out, errs, calls)
	}
}

// handoff's own calls are read as before: a flag's value "start" is a value,
// and `start` anywhere but right after handoff starts nothing.
func TestHandoffFlagsStillRead(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/handoffs"] = answer{body: startedBody}
	e.Stdin = strings.NewReader("the brief")
	code := run(e, "handoff", "--name", "start", "--host", "lab", "--repo", "/r", "--branch", "start", "--model", "sonnet", "--brief", "-")
	if code != 0 || len(f.reqs) != 1 || f.reqs[0].path != "/api/handoffs" || !strings.Contains(f.reqs[0].body, `"name":"start"`) {
		t.Fatalf("handoff --name start: %d %q %q %+v", code, out, errb, f.reqs)
	}
	for _, args := range [][]string{{"handoff", "--json", "start", "h1"}, {"handoff", "--host", "lab", "start"}} {
		c, _, errs, calls := run1(t, false, false, args...)
		if c != 2 || calls != "" || !strings.Contains(errs, "`start` goes right after `handoff`") {
			t.Errorf("%v: %d %q %q", args, c, errs, calls)
		}
	}
}

func TestOldNamesInHelp(t *testing.T) {
	_, help, _ := runOffline(t, "help")
	for old, now := range oldNames {
		if !strings.Contains(help, "comebye "+now+" ") || !strings.Contains(help, "(also spelled `comebye "+old+"`)") || strings.Contains(help, "\n  comebye "+old+" ") {
			t.Errorf("help lists %s / %s wrongly:\n%s", old, now, help)
		}
		if _, out, _ := runOffline(t, "help", old); !strings.Contains(out, "usage: comebye "+now+" ") || !strings.Contains(out, "Also spelled: comebye "+old+".") {
			t.Errorf("help %s:\n%s", old, out)
		}
		if !IsCommand(old) {
			t.Errorf("IsCommand(%q) is false", old)
		}
	}
}
