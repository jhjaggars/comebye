package codexlimits

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

// The fixtures in testdata follow the published schema
// (codex-rs/app-server-protocol: GetAccountRateLimitsResponse,
// AccountRateLimitsUpdatedNotification; the core protocol's session_meta
// and token_count lines). Account ids are neutral.

const (
	fixtureAccount    = "acct-fixture-0001" // the app-server's accountId
	fixtureLogAccount = "acct-fixture-0002" // the newest session's creator_account_id
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestFakeAppServer is not a test: it is the fake `codex app-server` the
// tests below start (FAKE_CODEX names its behaviour).
func TestFakeAppServer(t *testing.T) {
	mode := os.Getenv("FAKE_CODEX")
	if mode == "" {
		t.Skip("the fake app-server")
	}
	dir := os.Getenv("FAKE_CODEX_DATA")
	out := bufio.NewWriter(os.Stdout)
	say := func(name string) {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		out.Write(append([]byte(strings.TrimSpace(string(b))), '\n'))
		out.Flush()
	}
	sayRaw := func(s string) { out.WriteString(s + "\n"); out.Flush() }
	if mode == "exit" {
		os.Exit(1)
	}
	sc := bufio.NewScanner(os.Stdin)
	step := 0
	for sc.Scan() {
		var m struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
			Result any    `json:"result"`
			Error  any    `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			os.Exit(3)
		}
		// The order the protocol asks for: initialize, initialized, then
		// the read. Anything else ends the fake with an error.
		switch {
		case step == 0 && m.Method == "initialize" && m.ID != nil && *m.ID == 1:
			sayRaw(`not json: a log line on stdout`)
			sayRaw(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"primary":{"usedPercent":1,"windowDurationMins":300,"resetsAt":1}}}}`)
			say("initialize_response.json")
		case step == 1 && m.Method == "initialized" && m.ID == nil:
		case step == 2 && m.Method == "account/rateLimits/read" && m.ID != nil && *m.ID == 2:
			switch mode {
			case "ok":
				// A request of the server's first: the client must answer it.
				sayRaw(`{"id":"srv-1","method":"item/tool/requestUserInput","params":{}}`)
				if !sc.Scan() || !strings.Contains(sc.Text(), `"srv-1"`) || !strings.Contains(sc.Text(), `"error"`) {
					os.Exit(4)
				}
				say("ratelimits_read.json")
				say("ratelimits_updated.json")
			case "hang":
				say("ratelimits_read.json")
				time.Sleep(time.Hour) // does not exit when stdin closes
			case "unavailable":
				say("ratelimits_unavailable.json")
			case "noaccount":
				sayRaw(`{"id":2,"result":{"rateLimits":{"primary":null,"secondary":null},"accountId":null}}`)
			case "email":
				sayRaw(`{"id":2,"error":{"code":-32603,"message":"refresh failed for someone@example.com"}}`)
			}
		default:
			os.Exit(2)
		}
		step++
	}
	os.Exit(0)
}

func fakeCommand(t *testing.T, mode string) func(ctx context.Context, codex string) *exec.Cmd {
	data, _ := filepath.Abs("testdata")
	return func(ctx context.Context, codex string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFakeAppServer$")
		cmd.Env = append(os.Environ(), "FAKE_CODEX="+mode, "FAKE_CODEX_DATA="+data)
		return cmd
	}
}

func fakeCodexBin(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFromSnapshotFillsTheNeutralShape(t *testing.T) {
	var msg struct {
		Result rateLimitsResponse `json:"result"`
	}
	if err := json.Unmarshal(fixture(t, "ratelimits_read.json"), &msg); err != nil {
		t.Fatal(err)
	}
	seen := time.Unix(1797070000, 0)
	l := FromSnapshot(*msg.Result.RateLimits, *msg.Result.AccountID, SourceAppServer, seen)
	if l.Provider != "codex" || l.Account != usage.AccountKey("codex", fixtureAccount) || l.Plan != "plus" || l.Seen != seen.Unix() || l.Source != "app-server" {
		t.Fatalf("limits = %+v", l)
	}
	want := []usage.LimitWindow{
		{ID: "primary", Label: "5 hours", UsedPct: 42.5, WindowMin: 300, ResetsAt: 1797081600, Seen: seen.Unix(), Source: "app-server"},
		{ID: "secondary", Label: "7 days", UsedPct: 61, WindowMin: 10080, ResetsAt: 1797436800, Seen: seen.Unix(), Source: "app-server"},
	}
	if fmt.Sprint(l.Windows) != fmt.Sprint(want) {
		t.Fatalf("windows = %+v\nwant %+v", l.Windows, want)
	}
	if l.Extra["credits"] != "none" || len(l.Extra) != 1 {
		t.Fatalf("extra = %v", l.Extra)
	}
	// What the hub would store: the account id itself is nowhere.
	st, _ := usage.OpenLimits(filepath.Join(t.TempDir(), "limits.json"), "devbox")
	if err := st.Record(l); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(st.Snapshot())
	if strings.Contains(string(b), fixtureAccount) {
		t.Fatalf("the account id was kept: %s", b)
	}
}

func TestSparseUpdateMergesOverTheRead(t *testing.T) {
	var r struct {
		Result rateLimitsResponse `json:"result"`
	}
	var u struct {
		Params rateLimitsUpdated `json:"params"`
	}
	json.Unmarshal(fixture(t, "ratelimits_read.json"), &r)
	json.Unmarshal(fixture(t, "ratelimits_updated.json"), &u)
	s := r.Result.RateLimits.Merge(*u.Params.RateLimits)
	l := FromSnapshot(s, fixtureAccount, SourceAppServer, time.Unix(1797070000, 0))
	// The update's used percent, the read's window length and reset (null in
	// the update), the read's secondary and plan (absent in the update).
	if len(l.Windows) != 2 || l.Windows[0].UsedPct != 100 || l.Windows[0].WindowMin != 300 || l.Windows[0].ResetsAt != 1797081600 ||
		l.Windows[1].UsedPct != 61 || l.Plan != "plus" || l.Extra["reached"] != "rate limit reached" || l.Extra["credits"] != "none" {
		t.Fatalf("merged = %+v", l)
	}
}

func TestWindowLabel(t *testing.T) {
	for min, want := range map[int]string{300: "5 hours", 60: "1 hour", 10080: "7 days", 1440: "1 day", 90: "90 min", 0: ""} {
		if got := WindowLabel(min); got != want {
			t.Errorf("WindowLabel(%d) = %q, want %q", min, got, want)
		}
	}
}

func TestReaderReadsTheAppServer(t *testing.T) {
	now := time.Unix(1797070000, 0)
	r := &Reader{Codex: fakeCodexBin(t), Home: t.TempDir(), Now: func() time.Time { return now }, command: fakeCommand(t, "ok")}
	ls, err := r.Read(context.Background())
	if err != nil || len(ls) != 1 {
		t.Fatalf("read = %+v, %v", ls, err)
	}
	l := ls[0]
	// The read, then the update sent after it (the earlier one, before the
	// read's answer, is older and left out).
	if l.Source != SourceAppServer || l.Account != usage.AccountKey("codex", fixtureAccount) || l.Windows[0].UsedPct != 100 || l.Windows[1].UsedPct != 61 {
		t.Fatalf("limits = %+v", l)
	}
	// Paced: a second read inside Every reads nothing.
	if ls, err := r.Read(context.Background()); ls != nil || err != nil {
		t.Fatalf("second read = %+v, %v", ls, err)
	}
	now = now.Add(DefaultEvery)
	if ls, err := r.Read(context.Background()); len(ls) != 1 || err != nil {
		t.Fatalf("read after Every = %+v, %v", ls, err)
	}
}

func TestReaderKeepsTheAnswerOfAServerThatDoesNotExit(t *testing.T) {
	old := UpdateGrace
	UpdateGrace = 200 * time.Millisecond
	t.Cleanup(func() { UpdateGrace = old })
	r := &Reader{Codex: fakeCodexBin(t), Home: t.TempDir(), command: fakeCommand(t, "hang"), Timeout: 10 * time.Second}
	start := time.Now()
	ls, err := r.Read(context.Background())
	if err != nil || len(ls) != 1 || ls[0].Windows[0].UsedPct != 42.5 {
		t.Fatalf("read = %+v, %v", ls, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("read took %v", d)
	}
}

// Where codex is not installed there is no reader: nothing read, no error,
// and the session logs are not looked at either.
func TestNoCodexNoReader(t *testing.T) {
	home := sessionsHome(t)
	t.Setenv("PATH", t.TempDir())
	for _, r := range []*Reader{
		{Home: home, command: fakeCommand(t, "ok")},
		{Codex: filepath.Join(t.TempDir(), "codex"), Home: home, command: fakeCommand(t, "ok")},
	} {
		if ls, err := r.Read(context.Background()); ls != nil || err != nil {
			t.Fatalf("read = %+v, %v", ls, err)
		}
	}
	// On PATH, it is found.
	dir := filepath.Dir(fakeCodexBin(t))
	t.Setenv("PATH", dir)
	r := &Reader{Home: home, command: fakeCommand(t, "ok")}
	if ls, err := r.Read(context.Background()); len(ls) != 1 || err != nil {
		t.Fatalf("read with codex on PATH = %+v, %v", ls, err)
	}
}

// sessionsHome is a Codex home holding the fixture sessions, each file's
// time its last line's.
func sessionsHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	src := filepath.Join("testdata", "sessions")
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		dst := filepath.Join(home, "sessions", rel)
		os.MkdirAll(filepath.Dir(dst), 0o755)
		b, _ := os.ReadFile(p)
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		var last struct{ Timestamp string }
		json.Unmarshal([]byte(lines[len(lines)-1]), &last)
		ts, _ := time.Parse(time.RFC3339Nano, last.Timestamp)
		return os.Chtimes(dst, ts, ts)
	})
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func TestReaderFallsBackToTheSessionLogs(t *testing.T) {
	for _, mode := range []string{"unavailable", "exit", "noaccount"} {
		home := sessionsHome(t)
		r := &Reader{Codex: fakeCodexBin(t), Home: home, command: fakeCommand(t, mode)}
		ls, err := r.Read(context.Background())
		if err != nil || len(ls) != 1 {
			t.Fatalf("%s: read = %+v, %v", mode, ls, err)
		}
		l := ls[0]
		at, _ := time.Parse(time.RFC3339, "2026-12-12T09:05:00Z")
		// The newest token_count with rate limits (a later one has none; a
		// user message naming token_count is not one).
		if l.Source != SourceSessionLog || l.Account != usage.AccountKey("codex", fixtureLogAccount) || l.Plan != "pro" || l.Seen != at.Unix() ||
			len(l.Windows) != 2 || l.Windows[0].UsedPct != 24 || l.Windows[1].UsedPct != 56 || l.Windows[0].ResetsAt != 1797081600 || l.Extra["credits"] != "12.50" {
			t.Fatalf("%s: limits = %+v", mode, l)
		}
	}
}

func TestReaderErrorIsAnsweredOnce(t *testing.T) {
	now := time.Unix(1797070000, 0)
	r := &Reader{Codex: fakeCodexBin(t), Home: t.TempDir(), Now: func() time.Time { return now }, command: fakeCommand(t, "email")}
	_, err := r.Read(context.Background())
	if err == nil || !strings.Contains(err.Error(), "app-server") || !strings.Contains(err.Error(), "session logs") {
		t.Fatalf("err = %v", err)
	}
	if usage.HasEmail(err.Error()) {
		t.Fatalf("the error holds an email: %v", err)
	}
	now = now.Add(DefaultEvery)
	if ls, err := r.Read(context.Background()); ls != nil || err != nil {
		t.Fatalf("the same error again = %+v, %v", ls, err)
	}
}

func TestLogsOfTheOlderShape(t *testing.T) {
	home := sessionsHome(t)
	// Only the older session left: no account on its meta, resets in
	// seconds from the line's time.
	os.RemoveAll(filepath.Join(home, "sessions", "2026", "12", "12"))
	if _, err := LatestFromLogs(filepath.Join(home, "sessions"), ""); err == nil {
		t.Fatal("a session with no account was read")
	}
	l, err := LatestFromLogs(filepath.Join(home, "sessions"), fixtureAccount)
	if err != nil {
		t.Fatal(err)
	}
	at, _ := time.Parse(time.RFC3339, "2026-12-11T18:10:00Z")
	if l.Account != usage.AccountKey("codex", fixtureAccount) || l.Plan != "" || l.Windows[0].UsedPct != 91 ||
		l.Windows[0].ResetsAt != at.Unix()+1800 || l.Windows[1].ResetsAt != at.Unix()+259200 || l.Windows[1].Label != "7 days" {
		t.Fatalf("limits = %+v", l)
	}
	if _, err := LatestFromLogs(filepath.Join(t.TempDir(), "none"), fixtureAccount); err == nil {
		t.Fatal("no sessions directory, and no error")
	}
}

// A token_count far into a long session is found from the file's end.
func TestLogTailOfALongSession(t *testing.T) {
	home := sessionsHome(t)
	p := filepath.Join(home, "sessions", "2026", "12", "12", "rollout-2026-12-12T09-00-00-00000000-0000-4000-8000-000000000012.jsonl")
	b, _ := os.ReadFile(p)
	lines := strings.SplitAfter(string(b), "\n")
	f, _ := os.Create(p)
	io.WriteString(f, lines[0])
	pad := `{"timestamp":"2026-12-12T09:02:00.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + strings.Repeat("x", 4000) + `"}]}}` + "\n"
	for i := 0; i < 1000; i++ { // about 4 MB, past the tail read
		io.WriteString(f, pad)
	}
	for _, l := range lines[1:] {
		io.WriteString(f, l)
	}
	f.Close()
	l, err := LatestFromLogs(filepath.Join(home, "sessions"), "")
	if err != nil || l.Windows[0].UsedPct != 24 || l.Account != usage.AccountKey("codex", fixtureLogAccount) {
		t.Fatalf("limits = %+v, %v", l, err)
	}
}
