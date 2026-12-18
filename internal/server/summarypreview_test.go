package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/summary"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Every fixture here is made up, as in summaries_test.go.

// preview asks for agent's preview as the user, over the route.
func (r *sumRig) preview(id string) summaryPreview {
	r.t.Helper()
	w := served(r.s, "GET", "/api/summaries/preview?agent="+id, userHdr, "")
	if w.Code != 200 {
		r.t.Fatalf("preview of %s: %d %s", id, w.Code, w.Body)
	}
	var p summaryPreview
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		r.t.Fatal(err)
	}
	return p
}

// dirFiles is every file under dir with its content and time of change.
func dirFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		out[p] = fi.ModTime().String() + "\n" + string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The preview's text is what the loop sends next for the same agent at the
// same clock, through every state that shapes the input: a first summary,
// one with a previous summary, a stopped agent, a cleared session and an
// input over the per-call cap.
func TestSummaryPreviewIsWhatTheLoopSends(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	r.agents = r.agents[1:] // the work agent alone
	r.settings(func(b *summariesSettings) { n := minSummaryCall; b.CallTokens = &n })
	same := func(step string) summaryPreview {
		t.Helper()
		p, before := r.preview(sumWork), hl.calls()
		if hl.calls() != before {
			t.Fatalf("%s: the preview called the model", step)
		}
		if !p.Due || !p.Sends || p.DueWhy == "" || p.Model != summaryHomelab {
			t.Fatalf("%s: the preview says nothing would be sent: %+v", step, p)
		}
		r.pass()
		if hl.calls() != before+1 {
			t.Fatalf("%s: the loop made %d calls, want 1", step, hl.calls()-before)
		}
		if p.User != hl.last() {
			t.Fatalf("%s: the preview differs from what was sent\npreview:\n%s\nsent:\n%s", step, p.User, hl.last())
		}
		if p.System != summary.Prompt {
			t.Fatalf("%s: the preview's prompt is not the one sent", step)
		}
		return p
	}
	r.say(sumWork, workText)
	if p := same("first"); !strings.Contains(p.User, workText) || p.Tokens <= 0 {
		t.Fatalf("first: %+v", p)
	}
	r.advance(defaultSummaryEvery)
	r.say(sumWork, "the second step")
	if p := same("with a previous summary"); !strings.Contains(p.User, summaryMark) {
		t.Fatalf("the previous summary is not in the input:\n%s", p.User)
	}
	r.setAgent(sumWork, func(a *herdr.AgentInfo) { a.Status = herdr.StatusWorking })
	r.advance(time.Minute)
	r.pass()
	r.say(sumWork, "the last step")
	r.setAgent(sumWork, func(a *herdr.AgentInfo) { a.Status = herdr.StatusIdle })
	if p := same("stopped"); !strings.Contains(p.DueWhy, "stopped") {
		t.Fatalf("stopped: %q", p.DueWhy)
	}
	r.advance(defaultSummaryEvery)
	r.setAgent(sumWork, func(a *herdr.AgentInfo) {
		a.AgentSession = &herdr.AgentSessionInfo{Kind: "path", Value: "/s/job-2.jsonl"}
	})
	r.say(sumWork, "a fresh session")
	if p := same("cleared session"); strings.Contains(p.User, summaryMark) {
		t.Fatal("a cleared session's preview holds the old summary")
	}
	r.advance(defaultSummaryEvery)
	for i := 0; i < 60; i++ {
		r.say(sumWork, strings.Repeat("a long stretch of fixture output ", 8))
	}
	if p := same("capped input"); p.Tokens > minSummaryCall {
		t.Fatalf("the preview is over the cap: %d tokens", p.Tokens)
	}
}

// A dry run calls no model, records no usage, moves no cursor and changes
// nothing on disk, with summaries off and on.
func TestSummaryPreviewChangesNothing(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	haiku := r.z.haiku.(*fakeModel)
	r.personalLabels()
	r.say(sumPersonal, personalText)
	r.say(sumWork, workText)
	// The side check looks up the host's default agent kind, which refreshes
	// the hub's cache of installed kinds (kinds.json), as any read of the
	// settings does. Fill it first: nothing after that may change a file.
	served(r.s, "GET", "/api/settings", userHdr, "")
	check := func(step string) {
		t.Helper()
		calls := hl.calls() + haiku.calls()
		files := dirFiles(t, r.s.cfg.StateDir)
		curs := []summaryCursor{r.z.store.cursor(sumPersonal), r.z.store.cursor(sumWork)}
		day, usageBefore := r.z.store.dayIn(r.clock()), len(r.s.usage.store.SnapshotSince(0, 0).Sessions)
		status := r.s.summariesStatus()
		for _, id := range []string{sumPersonal, sumWork} {
			r.preview(id)
		}
		if err := r.z.store.save(); err != nil { // what a preview left to write would show now
			t.Fatal(err)
		}
		if hl.calls()+haiku.calls() != calls {
			t.Errorf("%s: a dry run called a model", step)
		}
		if n := len(r.s.usage.store.SnapshotSince(0, 0).Sessions); n != usageBefore || r.z.store.dayIn(r.clock()) != day {
			t.Errorf("%s: a dry run counted usage", step)
		}
		for i, id := range []string{sumPersonal, sumWork} {
			if !sameCursor(curs[i], r.z.store.cursor(id)) {
				t.Errorf("%s: a dry run moved %s's cursor", step, id)
			}
		}
		if st := r.s.summariesStatus(); st.Homelab.Failures != status.Homelab.Failures || st.State != status.State {
			t.Errorf("%s: a dry run changed the status", step)
		}
		after := dirFiles(t, r.s.cfg.StateDir)
		for p, c := range after {
			if files[p] != c {
				t.Errorf("%s: a dry run changed %s", step, p)
			}
		}
		if len(after) != len(files) {
			t.Errorf("%s: %d files became %d", step, len(files), len(after))
		}
	}
	check("off")
	r.settings(nil)
	r.pass()
	r.advance(20 * time.Minute)
	r.say(sumPersonal, "more")
	r.say(sumWork, "more")
	check("on")
}

// The side, the model, the fallback, and why nothing would be sent.
func TestSummaryPreviewSaysWhere(t *testing.T) {
	r := newSumRig(t, Config{})
	r.personalLabels()
	r.say(sumPersonal, personalText)
	r.say(sumWork, workText)

	// Off, and no endpoint: the text is there to read, nothing goes out.
	p := r.preview(sumPersonal)
	if p.Side != SidePersonal || p.SideWhy == "" || p.Model != "" || !strings.Contains(p.Skipped, "no homelab endpoint") || p.Sends || !strings.Contains(p.Held, "off") || !strings.Contains(p.User, personalText) {
		t.Fatalf("off, no endpoint: %+v", p)
	}
	sumHomelab(r)
	if p = r.preview(sumPersonal); p.Model != summaryHomelab || p.Fallback != summaryHaiku || !p.Due || p.Sends {
		t.Fatalf("off, with an endpoint: %+v", p)
	}
	r.settings(nil)
	if p = r.preview(sumWork); p.Side != SideWork || p.Model != summaryHomelab || p.Fallback != "" || !p.Sends {
		t.Fatalf("a work agent: %+v", p)
	}
	// The homelab down: Haiku for the personal agent, nothing for work.
	r.z.mu.Lock()
	r.z.fails, r.z.lastTry = summaryDownAfter, r.clock()
	r.z.mu.Unlock()
	if p = r.preview(sumPersonal); p.Model != summaryHaiku || !strings.Contains(p.ModelWhy, "down") || p.Fallback != "" {
		t.Fatalf("homelab down, personal: %+v", p)
	}
	if p = r.preview(sumWork); p.Model != "" || !strings.Contains(p.Skipped, "down") || p.Sends {
		t.Fatalf("homelab down, work: %+v", p)
	}
	// Work set to haiku goes nowhere.
	r.settings(func(b *summariesSettings) { b.Work, b.Personal = summaryHaiku, summaryHaiku })
	if p = r.preview(sumWork); p.Model != "" || p.Skipped == "" || p.Sends {
		t.Fatalf("work set to haiku: %+v", p)
	}
	if p = r.preview(sumPersonal); p.Model != summaryHaiku || !strings.Contains(p.ModelWhy, "set to haiku") {
		t.Fatalf("personal set to haiku: %+v", p)
	}
	// The daily cap holds everything.
	r.z.store.addDayIn(r.clock(), defaultSummaryDaily)
	if p = r.preview(sumPersonal); p.Sends || !strings.Contains(p.Held, "cap") {
		t.Fatalf("at the cap: %+v", p)
	}
	// An agent with nothing recent is not due, and says why.
	r.advance(time.Hour)
	if p = r.preview(sumWork); p.Due || !strings.Contains(p.DueWhy, "nothing") {
		t.Fatalf("an idle agent: %+v", p)
	}
}

// What cannot be previewed says so.
func TestSummaryPreviewErrors(t *testing.T) {
	r := newSumRig(t, Config{})
	for path, want := range map[string]int{
		"/api/summaries/preview":                 http.StatusBadRequest,
		"/api/summaries/preview?agent=hub/w9:p9": http.StatusNotFound,
	} {
		if w := served(r.s, "GET", path, userHdr, ""); w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
	r.z.fetch = func(context.Context, herdr.AgentInfo) ([]transcript.Message, error) {
		return nil, errors.New("no session file")
	}
	if w := served(r.s, "GET", "/api/summaries/preview?agent="+sumWork, userHdr, ""); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "summary_unread") {
		t.Errorf("unreadable: %d %s", w.Code, w.Body)
	}
}

// The preview is the user's alone: every agent role is refused, coordinators
// included (also in the route-by-caller matrix).
func TestSummaryPreviewUserOnly(t *testing.T) {
	r := newReadRig(t)
	own, _ := r.s.chatTokens.mint("x", "w9:p1")
	other, _ := r.s.chatTokens.mint("y", "w9:p2")
	for _, c := range hubCallers(own, other) {
		q, cancel := matrixRequest(c, "GET", "/api/summaries/preview?agent=hub/w1:p1", 2*time.Second)
		w := httptest.NewRecorder()
		r.s.mux.ServeHTTP(w, q)
		cancel()
		switch {
		case c.name == "none":
			if w.Code != http.StatusUnauthorized {
				t.Errorf("no identity: %d, want 401", w.Code)
			}
		case c.name == "user":
			if w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
				t.Errorf("the user: %d %s", w.Code, w.Body)
			}
		case w.Code != http.StatusForbidden:
			t.Errorf("%s: %d, want 403", c.name, w.Code)
		}
	}
	if p := policyOf("GET /api/summaries/preview"); p.agent != reachNone || p.tagged != reachNone || p.chat != reachNone || p.open {
		t.Fatalf("policy: %+v", p)
	}
}

// Neither the preview nor what the Settings card reads holds the endpoint's
// address, model name or key, with the endpoint working, failing or refused.
func TestSummaryPreviewAndCardNeverShowTheEndpoint(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("KEY-SECRET-FIXTURE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := newHomelabStub(t)
	for name, url := range map[string]string{"working": stub.URL + "/v1", "refused": "http://llm.example.com/v1"} {
		t.Run(name, func(t *testing.T) {
			r := newSumRig(t, Config{Summary: SummaryConfig{URL: url, Model: "MODEL-NAME-FIXTURE", KeyFile: keyFile}})
			r.settings(nil)
			r.say(sumWork, workText)
			look := func() {
				t.Helper()
				for _, path := range []string{"/api/summaries/preview?agent=" + sumWork, "/api/summaries", "/api/settings"} {
					w := served(r.s, "GET", path, userHdr, "")
					if w.Code != 200 {
						t.Fatalf("%s: %d %s", path, w.Code, w.Body)
					}
					for _, sec := range []string{url, strings.TrimPrefix(stub.URL, "http://"), "llm.example.com", "MODEL-NAME-FIXTURE", keyFile, "KEY-SECRET-FIXTURE"} {
						if strings.Contains(w.Body.String(), sec) {
							t.Errorf("%s shows %q", path, sec)
						}
					}
				}
			}
			look()
			stub.setDown(true)
			for i := 0; i < summaryDownAfter; i++ {
				r.pass()
				r.advance(r.z.failWait)
				r.say(sumWork, workText)
			}
			look()
			stub.setDown(false)
		})
	}
}

// Each refused value's message names its field.
func TestSummariesSettingsRefusalsNameTheField(t *testing.T) {
	r := newSumRig(t, Config{})
	for body, field := range map[string]string{
		`{"summaries":{"interval_minutes":1}}`:      "summaries.interval_minutes",
		`{"summaries":{"interval_minutes":100000}}`: "summaries.interval_minutes",
		`{"summaries":{"call_tokens":10}}`:          "summaries.call_tokens",
		`{"summaries":{"daily_tokens":0}}`:          "summaries.daily_tokens",
		`{"summaries":{"personal":"gpt"}}`:          "summaries.personal",
		`{"summaries":{"work":"gpt"}}`:              "summaries.work",
	} {
		if w := served(r.s, "PUT", "/api/settings", userHdr, body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), field) {
			t.Errorf("%s: %d %s, want 400 naming %s", body, w.Code, w.Body, field)
		}
	}
}
