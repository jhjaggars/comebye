package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

// keygen, run, verify, index, recall and delete, end to end on fixture dirs.
func TestArchiveAndRecallCommands(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	d := t.TempDir()
	sid := "33333333-3333-4333-8333-333333333333"
	sess := filepath.Join(d, "claude", "-proj", sid+".jsonl")
	os.MkdirAll(filepath.Dir(sess), 0o755)
	os.WriteFile(sess, []byte(`{"type":"ai-title","sessionId":"`+sid+`","aiTitle":"Plan the october migration"}`+"\n"+
		`{"type":"user","sessionId":"`+sid+`","cwd":"/w/proj","gitBranch":"main","timestamp":"2026-10-07T08:00:00Z","message":{"role":"user","content":"remember the zebra migration"}}`+"\n"), 0o644)
	os.Chtimes(sess, mtime(), mtime())
	ledger := filepath.Join(d, "ledger.json")
	os.WriteFile(ledger, []byte(`{"entries":[]}`), 0o644)

	run := func(args ...string) (string, error) {
		var out, errb bytes.Buffer
		env := &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string { return "" }}
		if args[0] == "recall" {
			args = append(args[:2:2], append([]string{"--index", filepath.Join(d, "idx.db")}, args[2:len(args)-2]...)...)
		} else {
			args = append(args[:2:2], append([]string{"--encryption", "age", "--dir", filepath.Join(d, "store"), "--identity", filepath.Join(d, "keys", "identity.key"),
				"--claude-dir", filepath.Join(d, "claude"), "--pi-dir", filepath.Join(d, "pi"), "--index", filepath.Join(d, "idx.db"), "--host", "lab"}, args[2:]...)...)
		}
		if st := Run(args, env); st != 0 {
			return out.String() + errb.String(), fmt.Errorf("exit %d", st)
		}
		return out.String(), nil
	}
	if out, err := run("archive", "keygen", "--out", filepath.Join(d, "keys")); err != nil {
		t.Fatal(out)
	}
	rcpt, _ := os.ReadFile(filepath.Join(d, "keys", "recipient.pub"))
	if !strings.HasPrefix(string(rcpt), "age1pq1") {
		t.Fatalf("keygen made a classic key: %.20s", rcpt)
	}
	os.Setenv("X", "")
	runR := func(args ...string) (string, error) {
		return run(append(args, "--recipient", strings.TrimSpace(string(rcpt)))...)
	}
	if out, err := runR("archive", "run"); err != nil || !strings.Contains(out, "1 segments written") {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := runR("archive", "verify"); err != nil || !strings.Contains(out, "1 match their archive") {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := runR("archive", "index", "--ledger", ledger); err != nil || !strings.Contains(out, "1 indexed") {
		t.Fatalf("%v %s", err, out)
	}
	out, err := runR("recall", "search", "zebra", "--since", "2026-10-01", "--until", "2026-11-01")
	if err != nil || !strings.Contains(out, "33333333") || !strings.Contains(out, "october migration") || strings.Contains(out, "0 sessions") {
		t.Fatalf("%v %s", err, out)
	}
	if out, err = runR("recall", "ask", "we once planned the zebra migration, what happened"); err != nil || !strings.Contains(out, "october migration") || !strings.Contains(out, "[t-") || !strings.Contains(out, "outcome:") {
		t.Fatalf("%v %s", err, out)
	}
	if out, _ = runR("recall", "list", "--since", "2026-11-01"); !strings.Contains(out, "0 sessions are in the index --since 2026-11-01\n") {
		t.Fatalf("%s", out)
	}
	if out, err = runR("archive", "delete", "3333"); err != nil || !strings.Contains(out, "would delete") {
		t.Fatalf("%v %s", err, out)
	}
	if out, err = runR("archive", "delete", "3333", "--yes"); err != nil || !strings.Contains(out, "deleted claude") {
		t.Fatalf("%v %s", err, out)
	}
	if out, _ = runR("recall", "search", "zebra"); !strings.Contains(out, "0 sessions match \"zebra\"\n") {
		t.Fatalf("deleted session still found: %s", out)
	}
	if out, _ = runR("archive", "run"); !strings.Contains(out, "0 segments written") {
		t.Fatalf("deleted session archived again: %s", out)
	}
}

func mtime() (t time.Time) { return time.Now().Add(-time.Hour) }

// The plaintext mode end to end: explicit choice, no key, verify warns about
// loose permissions, a mixed mode is refused, and rewrap converts to age.
func TestArchivePlaintextModeCommands(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	d := t.TempDir()
	sid := "55555555-5555-4555-8555-555555555555"
	sess := filepath.Join(d, "claude", "-proj", sid+".jsonl")
	os.MkdirAll(filepath.Dir(sess), 0o755)
	os.WriteFile(sess, []byte(`{"type":"user","sessionId":"`+sid+`","cwd":"/w/proj","gitBranch":"main","timestamp":"2026-10-07T08:00:00Z","message":{"role":"user","content":"plain mode zebra"}}`+"\n"), 0o644)
	os.Chtimes(sess, mtime(), mtime())
	store := filepath.Join(d, "store")
	run := func(args ...string) (string, string, error) {
		var out, errb bytes.Buffer
		env := &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string { return "" }}
		full := append(args[:2:2], append([]string{"--claude-dir", filepath.Join(d, "claude"), "--pi-dir", filepath.Join(d, "pi"), "--index", filepath.Join(d, "i", "idx.db"), "--host", "lab"}, args[2:]...)...)
		if args[0] == "recall" {
			full = args
		}
		if st := Run(full, env); st != 0 {
			return out.String(), errb.String(), fmt.Errorf("exit %d", st)
		}
		return out.String(), errb.String(), nil
	}
	if _, e, err := run("archive", "run", "--dir", store); err == nil || !strings.Contains(e, "explicitly") {
		t.Fatalf("a missing mode must be refused: %v %s", err, e)
	}
	if out, e, err := run("archive", "run", "--dir", store, "--encryption", "none"); err != nil || !strings.Contains(out, "1 segments written") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	if _, e, err := run("archive", "run", "--dir", store, "--encryption", "age", "--recipient", "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"); err == nil {
		t.Fatalf("a mixed mode must be refused: %s", e)
	}
	os.Chmod(store, 0o755)
	out, e, err := run("archive", "verify", "--dir", store, "--encryption", "none")
	if err != nil || !strings.Contains(out, "1 match their archive") || !strings.Contains(e, "group or others") || !strings.Contains(e, "plaintext") {
		t.Fatalf("%v %s | %s", err, out, e)
	}
	os.Chmod(store, 0o700)
	if _, e, _ = run("archive", "verify", "--dir", store, "--encryption", "none"); strings.Contains(e, "group or others") {
		t.Fatalf("a private dir was warned about: %s", e)
	}
	if out, e, err = run("archive", "index", "--dir", store, "--encryption", "none", "--ledger", "none"); err != nil || !strings.Contains(out, "1 indexed") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	if out, _, err = run("recall", "search", "zebra", "--index", filepath.Join(d, "i", "idx.db")); err != nil || strings.Contains(out, "nothing found") {
		t.Fatalf("%v %s", err, out)
	}
	// Convert to age; the new archive verifies with its identity.
	if _, _, err = run("archive", "keygen", "--out", filepath.Join(d, "keys")); err != nil {
		t.Fatal(err)
	}
	store2 := filepath.Join(d, "store2")
	if out, e, err = run("archive", "rewrap", "--dir", store, "--encryption", "none", "--to-dir", store2, "--to-encryption", "age", "--to-recipient", filepath.Join(d, "keys", "recipient.pub")); err != nil || !strings.Contains(out, "none to age") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	if out, e, err = run("archive", "verify", "--dir", store2, "--encryption", "age", "--identity", filepath.Join(d, "keys", "identity.key"), "--recipient", filepath.Join(d, "keys", "recipient.pub")); err != nil || !strings.Contains(out, "1 match their archive") {
		t.Fatalf("%v %s %s", err, out, e)
	}
}

// A worker's sessions live under a host other than this machine's, and every
// command that names a session reaches them with --host.
func TestArchiveCommandsReachAnotherHostWithHostFlag(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	d := t.TempDir()
	t.Setenv("HOME", d)
	sid := "2026-11-06T10-00-00-000Z_abcd"
	sess := filepath.Join(d, "pi", "--data-w--", sid+".jsonl")
	os.MkdirAll(filepath.Dir(sess), 0o755)
	body := `{"type":"session","version":3,"id":"abcd","timestamp":"2026-11-06T10:00:00Z","cwd":"/data/w"}` + "\n" + `{"partial`
	os.WriteFile(sess, []byte(body), 0o644)
	run := func(args ...string) (string, string, error) {
		var out, errb bytes.Buffer
		env := &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string { return "" }}
		if st := Run(args, env); st != 0 {
			return out.String(), errb.String(), fmt.Errorf("exit %d", st)
		}
		return out.String(), errb.String(), nil
	}
	store := filepath.Join(d, "store")
	host := "w1.i-0abc"
	common := []string{"--dir", store, "--encryption", "none", "--pi-dir", filepath.Join(d, "pi"), "--claude-dir", filepath.Join(d, "claude"), "--index", filepath.Join(d, "i", "idx.db")}
	at := func(sub string, h string, more ...string) (string, string, error) {
		a := append([]string{"archive", sub}, common...)
		if h != "" {
			a = append(a, "--host", h)
		}
		return run(append(a, more...)...)
	}
	if out, e, err := at("run", host, "--final"); err != nil || !strings.Contains(out, "1 segments written") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	// Without --host it is not this machine's session, and the error says what to do.
	if _, e, err := at("restore", "lab", "abcd", "--to", filepath.Join(d, "nope")); err == nil || !strings.Contains(e, "--host") {
		t.Fatalf("%v %s", err, e)
	}
	to := filepath.Join(d, "restored")
	if out, e, err := at("restore", host, "abcd", "--to", to); err != nil {
		t.Fatalf("%v %s %s", err, out, e)
	}
	got, err := os.ReadFile(filepath.Join(to, "--data-w--", sid+".jsonl"))
	if err != nil || string(got) != body {
		t.Fatalf("restored %q, %v (--final must keep the unterminated last line)", got, err)
	}
	if out, e, err := at("summary", host, "abcd", "a summary"); err != nil {
		t.Fatalf("%v %s %s", err, out, e)
	}
	if out, e, err := at("index", host, "--ledger", "none"); err != nil || !strings.Contains(out, "1 indexed") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	out, e, err := run("recall", "list", "--index", filepath.Join(d, "i", "idx.db"), "--host", "w1")
	if err != nil || !strings.Contains(out, host) || !strings.Contains(out, "a summary") {
		t.Fatalf("recall must show the host and the summary: %v %s %s", err, out, e)
	}
	if out, e, err := at("delete", host, "abcd"); err != nil || !strings.Contains(out, "would delete") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	if out, e, err := at("delete", host, "abcd", "--yes"); err != nil || !strings.Contains(out, "deleted") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	if out, e, err := at("verify", host); err != nil || !strings.Contains(out, "0 not archived") {
		t.Fatalf("a deleted session is not a missing one: %v %s %s", err, out, e)
	}
}

// Two hosts in one store: each builds its own index of both, and the commands
// answer for both hosts. All through the CLI.
func TestAllHostsIfChangedAndVerifyCommands(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	d := t.TempDir()
	store := filepath.Join(d, "store")
	session := func(host, sid, cwd, branch, start, text string) {
		t.Helper()
		p := filepath.Join(d, host, "claude", "-p", sid+".jsonl")
		os.MkdirAll(filepath.Dir(p), 0o755)
		line := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q,"gitBranch":%q,"timestamp":%q,"message":{"role":"user","content":%q}}`+"\n", sid, cwd, branch, start, text)
		os.WriteFile(p, []byte(line), 0o644)
		os.Chtimes(p, mtime(), mtime())
	}
	as := func(host string, args ...string) (string, string, error) {
		var out, errb bytes.Buffer
		env := &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string { return "" }}
		full := append(args[:2:2], append([]string{"--dir", store, "--encryption", "none", "--host", host,
			"--claude-dir", filepath.Join(d, host, "claude"), "--pi-dir", filepath.Join(d, host, "pi"),
			"--index", filepath.Join(d, host, "state", "index.db")}, args[2:]...)...)
		if st := Run(full, env); st != 0 {
			return out.String(), errb.String(), fmt.Errorf("exit %d", st)
		}
		return out.String(), errb.String(), nil
	}
	recall := func(host string, args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		env := &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string { return "" }}
		full := append(args[:2:2], append([]string{"--index", filepath.Join(d, host, "state", "index.db")}, args[2:]...)...)
		if st := Run(full, env); st != 0 {
			t.Fatalf("%v: %s", args, errb.String())
		}
		return out.String()
	}
	session("lab", "aaaaaaaa-1111-4111-8111-111111111111", "/w/.worktrees/app/feat-span", "feat/span", "2026-10-02T08:00:00Z", "the second half with a zebra")
	session("hub", "bbbbbbbb-2222-4222-8222-222222222222", "/w/.worktrees/app/feat-span", "feat/span", "2026-10-01T08:00:00Z", "the first half with a zebra")
	session("hub", "cccccccc-3333-4333-8333-333333333333", "/w/code/solo", "main", "2026-10-03T08:00:00Z", "only on the hub")
	for _, h := range []string{"lab", "hub"} {
		if out, e, err := as(h, "archive", "run"); err != nil {
			t.Fatalf("%s: %v %s %s", h, err, out, e)
		}
	}
	for args, want := range map[string]string{
		"archive index --if-changed":       "needs --all-hosts",
		"archive index --all-hosts --pull": "--pull are gone",
		"archive index --publish":          "--pull are gone",
		"archive verify --all-hosts":       "needs --no-source",
	} {
		if _, e, err := as("lab", strings.Fields(args)...); err == nil || !strings.Contains(e, want) {
			t.Errorf("%s: %v %s", args, err, e)
		}
	}
	tick := func(host string) string {
		t.Helper()
		out, e, err := as(host, "archive", "index", "--all-hosts", "--if-changed", "--ledger", "none", "--git=false")
		if err != nil {
			t.Fatalf("%s: %v %s %s", host, err, out, e)
		}
		return out
	}
	for _, h := range []string{"lab", "hub"} {
		if out := tick(h); !strings.Contains(out, "3 sessions in 2 threads") {
			t.Errorf("%s: %s", h, out)
		}
		if out := tick(h); !strings.Contains(out, "nothing changed") {
			t.Errorf("%s, nothing new: %s", h, out)
		}
	}
	out, _, err := as("hub", "archive", "status")
	if err != nil || !strings.Contains(out, "last checked") || !strings.Contains(out, "3 sessions on") {
		t.Fatalf("%v %s", err, out)
	}
	// A new session on one host shows up on the other's next tick.
	session("lab", "dddddddd-4444-4444-8444-444444444444", "/w/code/more", "main", "2026-10-04T08:00:00Z", "a later one")
	if out, e, err := as("lab", "archive", "run"); err != nil {
		t.Fatalf("%v %s %s", err, out, e)
	}
	if out := tick("hub"); !strings.Contains(out, "1 indexed") {
		t.Errorf("%s", out)
	}

	// Each row names its own host, whichever host answers.
	list := recall("hub", "recall", "list")
	if !strings.Contains(list, "aaaaaaaa  lab") || !strings.Contains(list, "bbbbbbbb  hub") {
		t.Errorf("no host column:\n%s", list)
	}
	if s := recall("hub", "recall", "search", "zebra", "--host", "lab"); !strings.Contains(s, "aaaaaaaa  lab") || strings.Contains(s, "bbbbbbbb") {
		t.Errorf("search --host:\n%s", s)
	}
	threads := recall("hub", "recall", "threads", "--host", "lab")
	if !strings.Contains(threads, "2 sessions on hub,lab") {
		t.Errorf("threads --host:\n%s", threads)
	}
	if s := recall("hub", "recall", "threads", "--host", "lah"); !strings.Contains(s, "0 threads are in the index --host lah\n") {
		t.Errorf("a part of a host name should not match:\n%s", s)
	}

	out, e, err := as("hub", "archive", "verify", "--all-hosts", "--no-source")
	if err != nil || !strings.Contains(out, "2 hosts [hub lab]") || !strings.Contains(out, "4 streams, 4 segments") || !strings.Contains(out, "0 bad, 0 gaps, 0 overlaps") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	if out, _, err = as("hub", "archive", "verify", "--no-source"); err != nil || !strings.Contains(out, "1 hosts [hub]") {
		t.Fatalf("%v %s", err, out)
	}
	// A damaged segment is a fault,
	// and the command fails.
	var seg string
	filepath.WalkDir(filepath.Join(store, "v1", "lab"), func(p string, de os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".seg") {
			seg = p
		}
		return nil
	})
	os.Chmod(seg, 0o600)
	if err := os.WriteFile(seg, []byte("nonsense"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, e, err = as("hub", "archive", "verify", "--all-hosts", "--no-source"); err == nil || !strings.Contains(e, "fault:") {
		t.Fatalf("%v %s", err, e)
	}
}

// A post-quantum store end to end through the CLI: written to an age1pq1
// recipient, then read back (verify, status, index, restore, rewrap) with
// the identity alone; a recipient list mixing post-quantum and classic keys
// is refused before anything is written.
func TestArchivePostQuantumCommands(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	d := t.TempDir()
	sid := "66666666-6666-4666-8666-666666666666"
	sess := filepath.Join(d, "claude", "-proj", sid+".jsonl")
	os.MkdirAll(filepath.Dir(sess), 0o755)
	os.WriteFile(sess, []byte(`{"type":"user","sessionId":"`+sid+`","cwd":"/w/proj","gitBranch":"main","timestamp":"2026-10-07T08:00:00Z","message":{"role":"user","content":"quantum okapi"}}`+"\n"), 0o644)
	os.Chtimes(sess, mtime(), mtime())
	store := filepath.Join(d, "store")
	run := func(args ...string) (string, string, error) {
		var out, errb bytes.Buffer
		env := &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string { return "" }}
		full := append(args[:2:2], append([]string{"--claude-dir", filepath.Join(d, "claude"), "--pi-dir", filepath.Join(d, "pi"), "--index", filepath.Join(d, "i", "idx.db"), "--host", "lab", "--dir", store, "--encryption", "age"}, args[2:]...)...)
		if st := Run(full, env); st != 0 {
			return out.String(), errb.String(), fmt.Errorf("exit %d", st)
		}
		return out.String(), errb.String(), nil
	}
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	idf, pubf := filepath.Join(d, "identity.key"), filepath.Join(d, "recipient.pub")
	os.WriteFile(idf, []byte(id.String()+"\n"), 0o600)
	os.WriteFile(pubf, []byte(id.Recipient().String()+"\n"), 0o644)
	cid, err := age.GenerateX25519Identity() //nolint:staticcheck // a classic key, as older stores have
	if err != nil {
		t.Fatal(err)
	}
	classic := cid.Recipient().String()
	if _, e, err := run("archive", "run", "--recipient", id.Recipient().String()+","+classic); err == nil || !strings.Contains(e, "cannot encrypt to both") {
		t.Fatalf("a mixed list must be refused: %v %s", err, e)
	}
	if _, err := os.Stat(filepath.Join(store, "v1")); err == nil {
		t.Fatal("the refused run wrote segments")
	}
	if out, e, err := run("archive", "run", "--recipient", pubf); err != nil || !strings.Contains(out, "1 segments written") || strings.Contains(e, "classic") {
		t.Fatalf("%v %s %s", err, out, e)
	}
	// Reading commands: identity only, no recipient.
	if out, e, err := run("archive", "verify", "--identity", idf); err != nil || !strings.Contains(out, "1 match their archive") || strings.Contains(e, "classic") {
		t.Fatalf("verify: %v %s %s", err, out, e)
	}
	if out, e, err := run("archive", "verify", "--no-source", "--identity", idf); err != nil || !strings.Contains(out, "0 bad") {
		t.Fatalf("verify --no-source: %v %s %s", err, out, e)
	}
	if out, e, err := run("archive", "status"); err != nil || !strings.Contains(out, "1 sessions") {
		t.Fatalf("status: %v %s %s", err, out, e)
	}
	if out, e, err := run("archive", "index", "--identity", idf, "--ledger", "none"); err != nil || !strings.Contains(out, "1 indexed") {
		t.Fatalf("index: %v %s %s", err, out, e)
	}
	to := filepath.Join(d, "restored")
	if out, e, err := run("archive", "restore", sid[:8], "--to", to, "--identity", idf); err != nil || !strings.Contains(out, "1 files") {
		t.Fatalf("restore: %v %s %s", err, out, e)
	}
	a, _ := os.ReadFile(sess)
	b, _ := os.ReadFile(filepath.Join(to, "-proj", sid+".jsonl"))
	if !bytes.Equal(a, b) {
		t.Fatal("restore is not byte-exact")
	}
	if out, e, err := run("archive", "rewrap", "--identity", idf, "--to-dir", filepath.Join(d, "store2"), "--to-encryption", "age", "--to-recipient", pubf); err != nil || !strings.Contains(out, "1 segments") {
		t.Fatalf("rewrap: %v %s %s", err, out, e)
	}
	// Writing still needs a usable recipient (derived here from the identity).
	if _, e, err := run("archive", "summary", sid[:8], "a note", "--identity", idf); err != nil {
		t.Fatalf("summary with a derived pq recipient: %v %s", err, e)
	}
	if _, e, err := run("archive", "summary", sid[:8], "a note"); err == nil || !strings.Contains(e, "no recipients") {
		t.Fatalf("summary without keys: %v %s", err, e)
	}
}

// keygen makes a post-quantum key; a classic (X25519 or SSH) recipient is
// still accepted, with a warning printed once per run on stderr and listed in
// verify's warnings; old X25519 identities still read their segments.
func TestArchiveClassicRecipientWarning(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	d := t.TempDir()
	sid := "77777777-7777-4777-8777-777777777777"
	sess := filepath.Join(d, "claude", "-proj", sid+".jsonl")
	os.MkdirAll(filepath.Dir(sess), 0o755)
	os.WriteFile(sess, []byte(`{"type":"user","sessionId":"`+sid+`","cwd":"/w/proj","gitBranch":"main","timestamp":"2026-10-07T08:00:00Z","message":{"role":"user","content":"classic marmot"}}`+"\n"), 0o644)
	os.Chtimes(sess, mtime(), mtime())
	store := filepath.Join(d, "store")
	run := func(args ...string) (string, string, error) {
		var out, errb bytes.Buffer
		env := &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string { return "" }}
		full := append(args[:2:2], append([]string{"--claude-dir", filepath.Join(d, "claude"), "--pi-dir", filepath.Join(d, "pi"), "--index", filepath.Join(d, "i", "idx.db"), "--host", "lab", "--dir", store, "--encryption", "age"}, args[2:]...)...)
		if st := Run(full, env); st != 0 {
			return out.String(), errb.String(), fmt.Errorf("exit %d", st)
		}
		return out.String(), errb.String(), nil
	}
	// keygen: a post-quantum pair, and its JSON says so.
	out, e, err := run("archive", "keygen", "--out", filepath.Join(d, "pq"), "--json")
	if err != nil {
		t.Fatalf("%v %s", err, e)
	}
	var kg struct {
		Recipient   string `json:"recipient"`
		PostQuantum bool   `json:"post_quantum"`
	}
	if err := json.Unmarshal([]byte(out), &kg); err != nil || !kg.PostQuantum || !strings.HasPrefix(kg.Recipient, "age1pq1") {
		t.Fatalf("keygen: %v %s", err, out)
	}
	if _, err := age.ParseHybridRecipient(kg.Recipient); err != nil {
		t.Fatal(err)
	}
	idText, _ := os.ReadFile(filepath.Join(d, "pq", "identity.key"))
	if !strings.Contains(string(idText), "AGE-SECRET-KEY-PQ-1") || !strings.Contains(string(idText), "post-quantum") {
		t.Fatalf("identity file: %.200s", idText)
	}

	// An old X25519 key, as a store sealed before keygen changed has.
	cid, err := age.GenerateX25519Identity() //nolint:staticcheck // old keys must keep working
	if err != nil {
		t.Fatal(err)
	}
	cidf := filepath.Join(d, "classic.key")
	os.WriteFile(cidf, []byte(cid.String()+"\n"), 0o600)
	classic := cid.Recipient().String()
	once := func(what, stderr string) {
		t.Helper()
		if n := strings.Count(stderr, "not post-quantum"); n != 1 {
			t.Fatalf("%s: the classic warning shows %d times, want once: %s", what, n, stderr)
		}
	}
	out, e, err = run("archive", "run", "--recipient", classic)
	if err != nil || !strings.Contains(out, "1 segments written") {
		t.Fatalf("run: %v %s %s", err, out, e)
	}
	once("run", e)
	// verify: the old identity still reads its segment; the warning is in its
	// warnings, printed once.
	out, e, err = run("archive", "verify", "--identity", cidf)
	if err != nil || !strings.Contains(out, "1 match their archive") {
		t.Fatalf("verify: %v %s %s", err, out, e)
	}
	once("verify", e)
	out, e, err = run("archive", "verify", "--identity", cidf, "--recipient", classic, "--json")
	if err != nil {
		t.Fatalf("verify --json: %v %s", err, e)
	}
	var vj struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(out), &vj); err != nil || len(vj.Warnings) != 1 || !strings.Contains(vj.Warnings[0], "classic recipient") {
		t.Fatalf("verify --json warnings: %v %s", err, out)
	}
	if strings.Contains(e, "post-quantum") {
		t.Fatalf("verify --json also printed the warning: %s", e)
	}
	out, e, err = run("archive", "verify", "--no-source", "--identity", cidf, "--json")
	if err != nil || json.Unmarshal([]byte(out), &vj) != nil || len(vj.Warnings) != 1 {
		t.Fatalf("verify --no-source --json: %v %s %s", err, out, e)
	}
	_, e, err = run("archive", "verify", "--no-source", "--identity", cidf)
	if err != nil {
		t.Fatal(err)
	}
	once("verify --no-source", e)
	to := filepath.Join(d, "restored")
	if out, e, err = run("archive", "restore", sid[:8], "--to", to, "--identity", cidf); err != nil || !strings.Contains(out, "1 files") {
		t.Fatalf("restore with the old identity: %v %s %s", err, out, e)
	}

	// Switching writers: the post-quantum recipient, with the old line kept
	// in the identity file. No warning; the store now holds both kinds.
	both := filepath.Join(d, "both.key")
	os.WriteFile(both, append([]byte(cid.String()+"\n"), idText...), 0o600)
	f, _ := os.OpenFile(sess, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"user","sessionId":"` + sid + `","timestamp":"2026-10-08T08:00:00Z","message":{"role":"user","content":"after the switch"}}` + "\n")
	f.Close()
	os.Chtimes(sess, mtime(), mtime())
	pub := filepath.Join(d, "pq", "recipient.pub")
	if out, e, err = run("archive", "run", "--recipient", pub); err != nil || !strings.Contains(out, "1 segments written") || strings.Contains(e, "post-quantum") {
		t.Fatalf("run, pq: %v %s %s", err, out, e)
	}
	if out, e, err = run("archive", "verify", "--identity", both, "--recipient", pub); err != nil || !strings.Contains(out, "1 match their archive") || strings.Contains(e, "post-quantum") {
		t.Fatalf("verify, combined: %v %s %s", err, out, e)
	}
	// rewrap warns about its own classic destination, once.
	_, e, err = run("archive", "rewrap", "--identity", both, "--recipient", pub, "--to-dir", filepath.Join(d, "store2"), "--to-recipient", classic)
	if err != nil {
		t.Fatalf("rewrap: %v %s", err, e)
	}
	once("rewrap", e)
}
