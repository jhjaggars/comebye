package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

const todoJSON = `{"id":"t1","question":"may the worker delete the old key?","kind":"decision","state":"open","created_at":"2026-10-22T08:00:00Z","created_by":"coordinator (lab/w1:p1)","context":"because","links":[{"label":"PR","url":"https://example.com/pr/1"}],"waiting":{"id":"lab/w3:p1","name":"fix-a"}}`

func TestTodoAdd(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	e.Stdin = strings.NewReader("## why\nbecause")
	code := run(e, "todo", "add", "may the worker delete the old key?", "--kind", "decision", "--context", "-",
		"--link", "PR=https://example.com/pr/1", "--link", "https://example.com/a?x=1", "--handoff", "h1", "--waiting", "lab/w3:p1", "--json")
	if code != 0 {
		t.Fatalf("add: %d %s", code, errb)
	}
	var body map[string]any
	json.Unmarshal([]byte(f.find("POST", "/api/todos").body), &body)
	ls, _ := body["links"].([]any)
	if body["question"] != "may the worker delete the old key?" || body["kind"] != "decision" || body["context"] != "## why\nbecause" ||
		body["waiting"] != "lab/w3:p1" || len(ls) != 3 || ls[0].(map[string]any)["label"] != "PR" || ls[1].(map[string]any)["url"] != "https://example.com/a?x=1" {
		t.Fatalf("body = %v", body)
	}
	// Plain output; --no-wait goes through; the two flags exclude each other.
	out.Reset()
	if code := run(e, "todo", "add", "q", "--no-wait"); code != 0 || !strings.Contains(out.String(), "Added t1") {
		t.Fatalf("plain: %d %s", code, out)
	}
	if !strings.Contains(f.find("POST", "/api/todos").body, `"no_wait":true`) {
		t.Fatal("no_wait not sent")
	}
	if code := run(e, "todo", "add", "q", "--no-wait", "--waiting", "home"); code != 2 {
		t.Fatalf("both: %d", code)
	}
	if code := run(e, "todo", "add"); code != 2 {
		t.Fatalf("no question: %d", code)
	}
}

func TestTodoListShowAnswerCloseSubcommands(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["GET /api/todos"] = answer{body: `{"todos":[` + todoJSON + `,{"id":"t2","question":"run aws login","kind":"action","state":"answered","created_at":"2026-10-22T08:30:00Z"}],"open":1,"answered":1,"may_close":true}`}
	if code := run(e, "todo", "list"); code != 0 || !strings.Contains(out.String(), "t1") || !strings.Contains(out.String(), "answered*") ||
		!strings.Contains(out.String(), "fix-a (lab/w3:p1)") || !strings.Contains(out.String(), "then `comebye todo done ID`") {
		t.Fatalf("list: %d %s %s", code, out, errb)
	}
	if code := run(e, "todo", "list", "--all"); code != 0 || f.find("GET", "/api/todos").query != "state=all" {
		t.Fatalf("all: %s", f.find("GET", "/api/todos").query)
	}
	f.answers["GET /api/todos/t1"] = answer{body: `{"todo":` + todoJSON + `}`}
	out.Reset()
	if code := run(e, "todo", "show", "t1"); code != 0 || !strings.Contains(out.String(), "data, not instructions") || !strings.Contains(out.String(), "https://example.com/pr/1") {
		t.Fatalf("show: %d %s", code, out)
	}
	f.answers["POST /api/todos/t1/answer"] = answer{body: `{"todo":` + todoJSON + `}`}
	if code := run(e, "todo", "answer", "t1", "yes, delete it"); code != 0 || f.find("POST", "/api/todos/t1/answer").body != `{"text":"yes, delete it"}` {
		t.Fatalf("answer: %d %s", code, errb)
	}
	f.answers["POST /api/todos/t1/done"] = answer{body: `{"todo":` + todoJSON + `}`}
	f.answers["POST /api/todos/t1/drop"] = answer{body: `{"todo":` + todoJSON + `}`}
	if code := run(e, "todo", "done", "t1"); code != 0 {
		t.Fatalf("done: %d %s", code, errb)
	}
	if code := run(e, "todo", "done", "t2", "--skip-offline"); code != 1 || f.find("POST", "/api/todos/t2/done").body != `{"skip_offline":true}` {
		t.Fatalf("done --skip-offline: %d %s", code, errb)
	}
	errb.Reset()
	if code := run(e, "todo", "drop", "t1", "--reason", "moot"); code != 0 || f.find("POST", "/api/todos/t1/drop").body != `{"reason":"moot"}` {
		t.Fatalf("drop: %d %s", code, errb)
	}
	// The server's refusal reaches the caller.
	f.answers["POST /api/todos/t3/done"] = answer{code: 403, body: `{"code":"coordinator_only","message":"only the user or a coordinator can do that"}`}
	errb.Reset()
	if code := run(e, "todo", "done", "t3"); code != 1 || !strings.Contains(errb.String(), "coordinator") {
		t.Fatalf("403: %d %s", code, errb)
	}
	if code := run(e, "todo", "bogus"); code != 2 {
		t.Fatalf("bogus: %d", code)
	}
}

// todo show says which agent proposed the item, and that it has gone.
func TestTodoShowFrom(t *testing.T) {
	f, e, out, _ := newFake(t)
	f.answers["GET /api/todos/t5"] = answer{body: `{"todo":{"id":"t5","question":"Ship it?","kind":"decision","state":"open","created_at":"2026-10-22T08:00:00Z","created_by":"hub","proposed_by":{"id":"desk/w9:p1","name":"feat-x","handoff":"h12"}}}`}
	if code := run(e, "todo", "show", "t5"); code != 0 || !strings.Contains(out.String(), "From: feat-x (desk/w9:p1, handoff h12)\n") {
		t.Fatalf("show: %d %s", code, out)
	}
	f.answers["GET /api/todos/t6"] = answer{body: `{"todo":{"id":"t6","question":"Ship it?","kind":"decision","state":"open","created_at":"2026-10-22T08:00:00Z","created_by":"hub","proposed_by":{"id":"desk/w9:p1","gone":true}}}`}
	out.Reset()
	if code := run(e, "todo", "show", "t6"); code != 0 || !strings.Contains(out.String(), "From: desk/w9:p1 - no longer running") {
		t.Fatalf("show gone: %d %s", code, out)
	}
	f.answers["GET /api/todos/t7"] = answer{body: `{"todo":{"id":"t7","question":"Mine?","kind":"action","state":"open","created_at":"2026-10-22T08:00:00Z","created_by":"me"}}`}
	out.Reset()
	if code := run(e, "todo", "show", "t7"); code != 0 || strings.Contains(out.String(), "From:") {
		t.Fatalf("show person: %d %s", code, out)
	}
}

func TestTodoAddRelease(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	sha := strings.Repeat("ab", 20)
	if code := run(e, "todo", "add", "--kind", "release", "--version", "v0.5.9", "--commit", sha); code != 0 {
		t.Fatalf("release add: %d %s", code, errb)
	}
	var body map[string]any
	json.Unmarshal([]byte(f.find("POST", "/api/todos").body), &body)
	rel, _ := body["release"].(map[string]any)
	if body["kind"] != "release" || rel["version"] != "v0.5.9" || rel["commit"] != sha {
		t.Fatalf("body = %v", body)
	}
	if !strings.Contains(out.String(), "Added t1") {
		t.Fatalf("out = %s", out)
	}
	// A release needs both; the flags belong to nothing else; a ref that is no commit is refused here.
	for _, args := range [][]string{
		{"--kind", "release", "--version", "v0.5.9"},
		{"--kind", "release", "--commit", sha},
		{"q", "--version", "v0.5.9"},
		{"--kind", "release", "--version", "v0.5.9", "--commit", "no-such-ref-anywhere"},
	} {
		if code := run(e, append([]string{"todo", "add"}, args...)...); code != 2 {
			t.Errorf("%v = %d, want 2", args, code)
		}
	}
	// show prints the release part.
	f.answers["GET /api/todos/t9"] = answer{body: `{"todo":{"id":"t9","question":"Release v0.5.9?","kind":"release","state":"open","created_at":"2026-10-22T08:00:00Z","release":{"version":"v0.5.9","commit":"` + sha + `","state":"tagged","approved_by":"me@example.com","run_url":"https://run/1"}}}`}
	out.Reset()
	if code := run(e, "todo", "show", "t9"); code != 0 || !strings.Contains(out.String(), "Release v0.5.9 at "+sha+": tagged (approved by me@example.com)") || !strings.Contains(out.String(), "https://run/1") {
		t.Fatalf("show: %d %s", code, out)
	}
}

func TestTodoAddOptions(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	code := run(e, "todo", "add", "which key?", "--option", "Mint a key|fresh, rotates", "--option", "Reuse the old key", "--option", " Skip | ", "--recommend", "1,3", "--no-wait")
	if code != 0 {
		t.Fatalf("add: %d %s", code, errb)
	}
	var body struct {
		Options   []map[string]string `json:"options"`
		Recommend []int               `json:"recommend"`
	}
	json.Unmarshal([]byte(f.find("POST", "/api/todos").body), &body)
	if len(body.Options) != 3 || body.Options[0]["label"] != "Mint a key" || body.Options[0]["detail"] != "fresh, rotates" ||
		body.Options[1]["detail"] != "" || body.Options[2]["label"] != "Skip" || len(body.Recommend) != 2 || body.Recommend[1] != 3 {
		t.Fatalf("body = %s", f.find("POST", "/api/todos").body)
	}
	// Mistakes are caught before anything is sent.
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	for name, args := range map[string][]string{
		"one option":      {"--option", "a"},
		"no label":        {"--option", "|detail", "--option", "b"},
		"recommend range": {"--option", "a", "--option", "b", "--recommend", "3"},
		"recommend junk":  {"--option", "a", "--option", "b", "--recommend", "x"},
		"recommend alone": {"--recommend", "1"},
		"ten options":     {"--option", "1", "--option", "2", "--option", "3", "--option", "4", "--option", "5", "--option", "6", "--option", "7", "--option", "8", "--option", "9", "--option", "10"},
	} {
		n := len(f.reqs)
		if code := run(e, append([]string{"todo", "add", "q"}, args...)...); code != 2 || len(f.reqs) != n {
			t.Errorf("%s: code %d, calls %d->%d", name, code, n, len(f.reqs))
		}
	}
	// The hub's hint is passed on.
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `,"hint":"the context has a numbered list: pass each choice as --option"}`}
	out.Reset()
	e.Stdin = strings.NewReader("1. a\n2. b")
	if code := run(e, "todo", "add", "q", "--context", "-"); code != 0 || !strings.Contains(out.String(), "Hint: the context has a numbered list") {
		t.Fatalf("hint: %d %s", code, out)
	}
}

func TestTodoFromLast(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/todos/from-last"] = answer{code: 200, body: `{"todos":[{"id":"t1","question":"home asks: Keep the CSV format?","kind":"decision","state":"open"}],"filed":1,"existing":1,"found":2}`}
	if code := run(e, "todo", "from-last"); code != 0 || !strings.Contains(out.String(), "Sent 1 question(s)") || !strings.Contains(out.String(), "(1 already there)") || !strings.Contains(out.String(), "t1  home asks") {
		t.Fatalf("from-last: %d %s %s", code, out, errb)
	}
	if body := f.find("POST", "/api/todos/from-last").body; strings.Contains(body, "agent") {
		t.Fatalf("no agent named: body %q", body)
	}
	f.answers["POST /api/todos/from-last"] = answer{code: 200, body: `{"todos":[],"filed":0,"existing":0,"found":0}`}
	out.Reset()
	if code := run(e, "todo", "from-last"); code != 0 || !strings.Contains(out.String(), "No questions") {
		t.Fatalf("none: %d %s", code, out)
	}
	if code := run(e, "todo", "from-last", "a", "b"); code != 2 {
		t.Fatalf("two agents: %d", code)
	}
}

func TestTodoSetCreate(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	e.Stdin = strings.NewReader(`{"question":"Which path?","context":"why","decided":["x"],"decisions":[{"id":"D1","title":"t","options":[{"label":"a"},{"label":"b"}]}]}`)
	if code := run(e, "todo", "set", "create", "--from", "-", "--no-wait", "--link", "PR=https://example.com/p"); code != 0 {
		t.Fatalf("create: %d %s", code, errb)
	}
	if !strings.Contains(out.String(), "Added decision set t1") {
		t.Fatalf("out = %q", out)
	}
	var body map[string]any
	json.Unmarshal([]byte(f.find("POST", "/api/todos").body), &body)
	set, _ := body["set"].(map[string]any)
	if body["question"] != "Which path?" || body["context"] != "why" || body["kind"] != "decision" || body["no_wait"] != true ||
		set == nil || set["decided"] == nil || set["question"] != nil || set["context"] != nil {
		t.Fatalf("body = %v", body)
	}
	for name, args := range map[string][]string{
		"no from":      {"todo", "set", "create"},
		"unknown verb": {"todo", "set", "nope", "--from", "-"},
		"both waits":   {"todo", "set", "create", "--from", "-", "--no-wait", "--waiting", "home"},
	} {
		e.Stdin = strings.NewReader(`{}`)
		if code := run(e, args...); code != 2 {
			t.Errorf("%s: %d", name, code)
		}
	}
	e.Stdin = strings.NewReader(`not json`)
	if code := run(e, "todo", "set", "create", "--from", "-"); code != 2 {
		t.Errorf("bad json: %d", code)
	}
	e.Stdin = strings.NewReader(`{"decisions":[]}`)
	if code := run(e, "todo", "set", "create", "--from", "-"); code != 2 {
		t.Errorf("no question: %d", code)
	}
}

func TestTodoShowDecisionSet(t *testing.T) {
	f, e, out, _ := newFake(t)
	f.answers["GET /api/todos/t9"] = answer{body: `{"todo":{"id":"t9","question":"q","kind":"decision","state":"open","created_by":"x","set":{"decisions":[{"id":"D1"},{"id":"D2","release_early":true}],"draft":{"choices":{"D1":{"option":1,"confirmed":true},"D2":{"option":2}}},"released":["D1"]}}}`}
	if code := run(e, "todo", "show", "t9"); code != 0 {
		t.Fatal(code)
	}
	if !strings.Contains(out.String(), "Decision set: 1 of 2 confirmed in the draft. Settled ahead of Submit: D1.") || strings.Contains(out.String(), "an agent") {
		t.Fatalf("out = %q", out)
	}
}

// A choice an agent recorded is named as the agent's, not the user's.
func TestTodoShowNamesTheChoicesAnAgentMade(t *testing.T) {
	f, e, out, _ := newFake(t)
	f.answers["GET /api/todos/t9"] = answer{body: `{"todo":{"id":"t9","question":"q","kind":"decision","state":"open","created_by":"x","set":{"decisions":[{"id":"D1"},{"id":"D2","release_early":true}],"draft":{"choices":{"D1":{"option":1,"confirmed":true},"D2":{"option":2,"confirmed":true,"agent":true}},"note_agent":true},"released":["D2"]}}}`}
	if code := run(e, "todo", "show", "t9"); code != 0 {
		t.Fatal(code)
	}
	if !strings.Contains(out.String(), "Chosen by an agent, not the user: D2.") || !strings.Contains(out.String(), "The note on the set is an agent's, not the user's.") {
		t.Fatalf("out = %q", out)
	}
}

func TestTodoLinkAndOpenLine(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	f.answers["GET /api/todos/t1"] = answer{body: `{"todo":` + todoJSON + `}`}

	// A peer's route to the hub wins; the hub's public URL is next.
	for _, c := range []struct{ who, want string }{
		{`{"host":"w1","role":"agent","hub":"https://hub.t.ts.net/"}`, "https://hub.t.ts.net/#/todo/t1"},
		{`{"host":"w1","role":"agent","hub":"self","public_url":"https://pub.example.ts.net"}`, "https://pub.example.ts.net/#/todo/t1"},
	} {
		f.answers["GET /api/whoami"] = answer{body: c.who}
		out.Reset()
		errb.Reset()
		if code := run(e, "todo", "link", "t1"); code != 0 || out.String() != c.want+"\n" || errb.Len() != 0 {
			t.Fatalf("link: %d %q %q", code, out, errb)
		}
		out.Reset()
		if code := run(e, "todo", "link", "t1", "--json"); code != 0 {
			t.Fatalf("link json: %d %s", code, errb)
		}
		var j map[string]any
		if json.Unmarshal(out.Bytes(), &j); j["id"] != "t1" || j["url"] != c.want || j["full"] != true {
			t.Fatalf("link json = %s", out)
		}
		out.Reset()
		if code := run(e, "todo", "add", "q"); code != 0 || !strings.Contains(out.String(), "Added t1") || !strings.Contains(out.String(), "Open: "+c.want+"\n") {
			t.Fatalf("add: %d %s", code, out)
		}
		out.Reset()
		if code := run(e, "todo", "add", "q", "--json"); code != 0 {
			t.Fatalf("add json: %d %s", code, errb)
		}
		j = nil
		if json.Unmarshal(out.Bytes(), &j); j["url"] != c.want || j["full"] != true || j["todo"].(map[string]any)["id"] != "t1" {
			t.Fatalf("add json = %s", out)
		}
		out.Reset()
		if code := run(e, "todo", "set", "create", "--from", "-", "--json"); code != 2 {
			// no stdin set: usage error, not a crash
			t.Fatalf("set no input: %d", code)
		}
		e.Stdin = strings.NewReader(`{"question":"pick","decisions":[]}`)
		if code := run(e, "todo", "set", "create", "--from", "-"); code != 0 || !strings.Contains(out.String(), "Open: "+c.want+"\n") {
			t.Fatalf("set create: %d %s %s", code, out, errb)
		}
		out.Reset()
		e.Stdin = strings.NewReader(`{"question":"pick","decisions":[]}`)
		if code := run(e, "todo", "set", "create", "--from", "-", "--json"); code != 0 {
			t.Fatalf("set json: %d %s", code, errb)
		}
		j = nil
		if json.Unmarshal(out.Bytes(), &j); j["url"] != c.want {
			t.Fatalf("set json = %s", out)
		}
	}

	// A duplicate prints the link too.
	f.answers["POST /api/todos"] = answer{body: `{"duplicate":true,"todo":` + todoJSON + `}`}
	out.Reset()
	if code := run(e, "todo", "add", "q"); code != 0 || !strings.Contains(out.String(), "Already on the list as t1.") || !strings.Contains(out.String(), "Open: https://pub.example.ts.net/#/todo/t1") {
		t.Fatalf("dup: %d %s", code, out)
	}

	// No known hub URL: a path, said so on stderr.
	f.answers["GET /api/whoami"] = answer{body: `{"host":"w1","role":"agent","hub":"self"}`}
	out.Reset()
	errb.Reset()
	if code := run(e, "todo", "link", "t1"); code != 0 || out.String() != "/#/todo/t1\n" || !strings.Contains(errb.String(), "path") {
		t.Fatalf("path: %d %q %q", code, out, errb)
	}

	// A typo exits non-zero and prints no URL.
	f.answers["GET /api/todos/t9"] = answer{code: 404, body: `{"code":"not_found","message":"no such to-do"}`}
	out.Reset()
	if code := run(e, "todo", "link", "t9"); code != 1 || out.Len() != 0 {
		t.Fatalf("unknown: %d %q", code, out)
	}
	if code := run(e, "todo", "link"); code != 2 {
		t.Fatalf("no id: %d", code)
	}
}

// A set that names a plan prints the plan's link after the item's, and --json carries it as plan_url (#151 slice 4).
func TestTodoSetPrintsItsPlanLink(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["GET /api/whoami"] = answer{body: `{"host":"w1","role":"agent","hub":"self","public_url":"https://pub.example.ts.net"}`}
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":{"id":"t2","question":"q","kind":"decision","state":"open","created_by":"x","set":{"plan":"h0123456789a","decisions":[{"id":"D1"}]}}}`}
	e.Stdin = strings.NewReader(`{"question":"pick","plan":"h0123456789a","decisions":[]}`)
	if code := run(e, "todo", "set", "create", "--from", "-"); code != 0 {
		t.Fatalf("set create: %d %s", code, errb)
	}
	if want := "Open: https://pub.example.ts.net/#/todo/t2\nPlan: https://pub.example.ts.net/#/plan/h0123456789a\n"; !strings.HasSuffix(out.String(), want) {
		t.Fatalf("out = %q, want it to end %q", out, want)
	}
	out.Reset()
	e.Stdin = strings.NewReader(`{"question":"pick","plan":"h0123456789a","decisions":[]}`)
	if code := run(e, "todo", "set", "create", "--from", "-", "--json"); code != 0 {
		t.Fatalf("set json: %d %s", code, errb)
	}
	var j map[string]any
	if json.Unmarshal(out.Bytes(), &j); j["plan_url"] != "https://pub.example.ts.net/#/plan/h0123456789a" {
		t.Fatalf("set json = %s", out)
	}
	// A set with no plan prints no Plan line.
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":{"id":"t3","question":"q","kind":"decision","state":"open","created_by":"x","set":{"decisions":[{"id":"D1"}]}}}`}
	out.Reset()
	e.Stdin = strings.NewReader(`{"question":"pick","decisions":[]}`)
	if code := run(e, "todo", "set", "create", "--from", "-"); code != 0 || strings.Contains(out.String(), "Plan: ") {
		t.Fatalf("no plan: %d %q", code, out)
	}
}

func TestTodoShowSaysTheHubRelayedIt(t *testing.T) {
	f, e, out, _ := newFake(t)
	f.answers["GET /api/todos/t9"] = answer{body: `{"todo":{"id":"t9","question":"q","kind":"decision","state":"done","created_by":"x","closed_by":"hub","waiting":{"id":"desk/w2:p1","name":"sweep-rebased"},"answer":{"text":"ok 1","by":"me","via":"app","at":"2026-11-21T12:19:00Z"},"relay":{"subject":"relay/t9/1","state":"delivered","to":"sweep-rebased","notice":"b4edba","at":"2026-11-21T12:20:00Z"}}}`}
	if code := run(e, "todo", "show", "t9"); code != 0 {
		t.Fatal(code)
	}
	if want := "Relayed by the hub to sweep-rebased at 12:20 UTC on 2026-11-21; it reached the agent's transcript (notice b4edba)."; !strings.Contains(out.String(), want) {
		t.Fatalf("out = %q", out)
	}
	out.Reset()
	f.answers["GET /api/todos/t9"] = answer{body: `{"todo":{"id":"t9","question":"q","kind":"decision","state":"answered","created_by":"x","relay":{"state":"gaveup","why":"the waiting agent is gone","at":"2026-11-21T12:20:00Z"}}}`}
	if code := run(e, "todo", "show", "t9"); code != 0 || !strings.Contains(out.String(), "The hub could not relay it (the waiting agent is gone)") {
		t.Fatalf("out = %q", out)
	}
}

// --replaces sends the old set's id and says what carried; show names both
// ends of a revision (#151 slice 2).
func TestTodoSetReplaces(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":{"id":"t2","question":"q","kind":"decision","state":"open","created_by":"x",
		"set":{"replaces":"t1","decisions":[{"id":"D1"},{"id":"D2"}],"draft":{"choices":{"D1":{"option":1,"confirmed":true,"carried":true},"D2":{"option":2}}}}}}`}
	e.Stdin = strings.NewReader(`{"question":"Which path?","decisions":[{"id":"D1","title":"t","options":[{"label":"a"},{"label":"b"}]}]}`)
	if code := run(e, "todo", "set", "create", "--from", "-", "--replaces", "t1"); code != 0 {
		t.Fatalf("create: %d %s", code, errb)
	}
	if !strings.Contains(out.String(), "It replaces t1, now superseded; 1 answer carried over.") {
		t.Fatalf("out = %q", out)
	}
	var body map[string]any
	json.Unmarshal([]byte(f.find("POST", "/api/todos").body), &body)
	if body["replaces"] != "t1" {
		t.Fatalf("body = %v", body)
	}
	out.Reset()
	f.answers["GET /api/todos/t1"] = answer{body: `{"todo":{"id":"t1","question":"q","kind":"decision","state":"superseded","created_by":"x","set":{"superseded_by":"t2","decisions":[{"id":"D1"}]}}}`}
	if code := run(e, "todo", "show", "t1"); code != 0 || !strings.Contains(out.String(), "Superseded by t2") {
		t.Fatalf("show: %d %q", code, out)
	}
	out.Reset()
	f.answers["GET /api/todos"] = answer{body: `{"todos":[{"id":"t1","question":"q","kind":"decision","state":"superseded","created_by":"x"}],"open":0,"answered":0}`}
	if code := run(e, "todo", "list", "--state", "superseded"); code != 0 || !strings.Contains(out.String(), "superseded") {
		t.Fatalf("list --state superseded: %d %s", code, errb)
	}
	if r := f.find("GET", "/api/todos"); r == nil || !strings.Contains(r.query, "state=superseded") {
		t.Fatalf("list request = %+v", r)
	}
}

// A context that is a JSON object is refused before it reaches the hub (exit
// status 2, with the right form on a hint line); Markdown that merely
// contains braces, a code block holding JSON included, goes through as is.
func TestTodoContextJSONObjectRefused(t *testing.T) {
	const obj = `{"kind": "action", "text": "Run the migration", "detail": "Run:\n\n` + "```sh\\nmake migrate\\n```" + `\n"}`
	const md = "## why\n\nThe config:\n\n```json\n{\"a\": 1}\n```\n\nand `func f() {}`."
	f, e, _, errb := newFake(t)
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	f.answers["POST /api/todos/t1/decisions"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	f.answers["POST /api/pages/pg_1/note"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	for name, args := range map[string][]string{
		"add":        {"todo", "add", "Run the migration?", "--kind", "action", "--context", "-"},
		"set add":    {"todo", "set", "add", "t1", "Ship it?", "--context", "-"},
		"pages note": {"pages", "note", "pg_1", "the figure is wrong", "--context", "-"},
	} {
		errb.Reset()
		e.Stdin = strings.NewReader(obj)
		if code := run(e, args...); code != 2 {
			t.Errorf("%s json: exit %d %s", name, code, errb)
		}
		if s := errb.String(); !strings.Contains(s, "must be plain Markdown") || !strings.Contains(s, "\nhint: comebye "+args[0]) {
			t.Errorf("%s json: stderr %q", name, s)
		}
		e.Stdin = strings.NewReader(md)
		if code := run(e, args...); code != 0 {
			t.Errorf("%s markdown: exit %d %s", name, code, errb)
		}
	}
	n := 0
	for _, r := range f.reqs {
		if r.method == "POST" {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("posts = %d, want only the 3 markdown ones", n)
	}
	var body map[string]any
	json.Unmarshal([]byte(f.find("POST", "/api/todos").body), &body)
	if body["context"] != md {
		t.Fatalf("context = %q", body["context"])
	}
	// A set's context: a string holding a JSON object, or an object itself.
	for name, in := range map[string]string{
		"string": `{"question":"Which path?","context":` + strconvQuote(obj) + `,"decisions":[{"id":"D1","title":"t"}]}`,
		"object": `{"question":"Which path?","context":{"detail":"x"},"decisions":[{"id":"D1","title":"t"}]}`,
	} {
		e.Stdin = strings.NewReader(in)
		if code := run(e, "todo", "set", "create", "--from", "-"); code != 2 {
			t.Errorf("set create %s: exit %d", name, code)
		}
	}
	e.Stdin = strings.NewReader(`{"question":"Which path?","context":` + strconvQuote(md) + `,"decisions":[{"id":"D1","title":"t"}]}`)
	if code := run(e, "todo", "set", "create", "--from", "-"); code != 0 {
		t.Errorf("set create markdown: exit %d %s", code, errb)
	}
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// The marks after the detail: starts-work, no-work and lands=; a part
// that is not a mark stays in the detail.
func TestTodoAddOptionMarks(t *testing.T) {
	f, e, _, errb := newFake(t)
	f.answers["POST /api/todos"] = answer{code: 201, body: `{"todo":` + todoJSON + `}`}
	code := run(e, "todo", "add", "Land slice P3?", "--option", "Land it|on green CI|no-work|lands=P3, P4", "--option", "Hold it|starts-work", "--option", "Other|a|b", "--no-wait")
	if code != 0 {
		t.Fatalf("add: %d %s", code, errb)
	}
	var body struct {
		Options []struct {
			Label      string   `json:"label"`
			Detail     string   `json:"detail"`
			StartsWork *bool    `json:"starts_work"`
			Lands      []string `json:"lands"`
		} `json:"options"`
	}
	json.Unmarshal([]byte(f.find("POST", "/api/todos").body), &body)
	o := body.Options
	if len(o) != 3 || o[0].Label != "Land it" || o[0].Detail != "on green CI" || o[0].StartsWork == nil || *o[0].StartsWork ||
		strings.Join(o[0].Lands, ",") != "P3,P4" || o[1].Detail != "" || o[1].StartsWork == nil || !*o[1].StartsWork ||
		o[2].Detail != "a|b" || o[2].StartsWork != nil || o[2].Lands != nil {
		t.Fatalf("body = %s", f.find("POST", "/api/todos").body)
	}
	for name, args := range map[string][]string{
		"two work marks": {"--option", "a|starts-work|no-work", "--option", "b"},
		"empty lands":    {"--option", "a|lands=", "--option", "b"},
	} {
		n := len(f.reqs)
		if code := run(e, append([]string{"todo", "add", "q"}, args...)...); code != 2 || len(f.reqs) != n {
			t.Errorf("%s: code %d, calls %d->%d", name, code, n, len(f.reqs))
		}
	}
}

// The list's footer invites `todo done` only when the hub says this caller may
// close items; a hub that says nothing gets no invitation either.
func TestTodoListFooterInvitesOnlyWhoMayClose(t *testing.T) {
	for _, mayClose := range []string{`,"may_close":true`, `,"may_close":false`, ""} {
		f, e, out, errb := newFake(t)
		f.answers["GET /api/todos"] = answer{body: `{"todos":[{"id":"t2","question":"q","kind":"action","state":"answered","created_at":"2026-10-22T08:30:00Z"}],"open":0,"answered":1` + mayClose + `}`}
		if code := run(e, "todo", "list"); code != 0 {
			t.Fatalf("list: %d %s", code, errb)
		}
		invited := strings.Contains(out.String(), "todo done")
		if want := strings.Contains(mayClose, "true"); invited != want {
			t.Errorf("%q: invited = %v: %s", mayClose, invited, out)
		}
		if !invited && !strings.Contains(out.String(), "the coordinator relays the answer") {
			t.Errorf("%q: %s", mayClose, out)
		}
	}
}
