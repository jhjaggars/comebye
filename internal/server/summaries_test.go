package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/summary"
	"github.com/jhjaggars/comebye/internal/transcript"
	"github.com/jhjaggars/comebye/internal/usage"
)

// Every fixture here is made up: the agents, their projects and their words.

const (
	sumPersonal  = "hub/w1:p1" // project fun
	sumWork      = "hub/w2:p1" // project job
	personalText = "PERSONAL-FIXTURE-TEXT"
	workText     = "WORK-FIXTURE-TEXT"
	summaryMark  = "SUMMARY-MARKER-7f3a"
)

// fakeModel is a summary backend that records every input it is sent.
type fakeModel struct {
	mu     sync.Mutex
	inputs []string
	fail   error
	in     int64 // input tokens it reports (0: a quarter of the input's bytes)
}

func (f *fakeModel) Complete(_ context.Context, _, user string) (summary.Reply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, user)
	if f.fail != nil {
		return summary.Reply{}, f.fail
	}
	in := f.in
	if in == 0 {
		in = int64(len(user) / 4)
	}
	return summary.Reply{Text: `{"doing":"` + summaryMark + ` the fixture task is being built","finished":"","flag":"none"}`,
		Model: "claude-haiku-5-5", Tokens: usage.Tokens{In: in, Out: 12, Calls: 1}}, nil
}

func (f *fakeModel) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.inputs)
}

// saw counts the inputs that hold text.
func (f *fakeModel) saw(text string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, in := range f.inputs {
		if strings.Contains(in, text) {
			n++
		}
	}
	return n
}

func (f *fakeModel) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.inputs) == 0 {
		return ""
	}
	return f.inputs[len(f.inputs)-1]
}

// sumRig is a hub with the summary loop on a fake clock, fake agents and
// fake transcripts.
type sumRig struct {
	t *testing.T
	s *Server
	z *summarizer

	mu     sync.Mutex
	now    time.Time
	agents []herdr.AgentInfo
	msgs   map[string][]transcript.Message
	slow   map[string]bool // hosts whose transcript never comes
}

func newSumRig(t *testing.T, cfg Config) *sumRig {
	t.Helper()
	if cfg.StateDir == "" {
		cfg.StateDir = t.TempDir()
	}
	cfg.HostName, cfg.ReadLines = "hub", 100
	cfg.AllowLogins = []string{"me@example.com"}
	s := newServer(t, cfg, nil, nil)
	if s.summaries == nil {
		t.Fatal("the hub has no summary loop")
	}
	r := &sumRig{t: t, s: s, z: s.summaries, now: time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local),
		msgs: map[string][]transcript.Message{}, slow: map[string]bool{}}
	r.agents = []herdr.AgentInfo{r.agent(sumPersonal, "fun"), r.agent(sumWork, "job")}
	z := r.z
	z.now = r.clock
	z.agents = func() []herdr.AgentInfo {
		r.mu.Lock()
		defer r.mu.Unlock()
		return append([]herdr.AgentInfo(nil), r.agents...)
	}
	z.hostUp = func(string) bool { return true }
	z.fetch = r.fetch
	z.lookTime = 300 * time.Millisecond
	z.haiku = &fakeModel{}
	if s.usage != nil {
		s.usage.store.SetClock(r.clock)
	}
	return r
}

func (r *sumRig) agent(id, project string) herdr.AgentInfo {
	host, pane, _ := strings.Cut(id, "/")
	return herdr.AgentInfo{ID: id, Host: host, PaneID: pane, Name: project + "-agent", Agent: "claude", Status: herdr.StatusIdle,
		CWD: "/home/u/code/" + project, AgentSession: &herdr.AgentSessionInfo{Kind: "path", Value: "/s/" + project + "-1.jsonl"}}
}

func (r *sumRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *sumRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *sumRig) fetch(ctx context.Context, a herdr.AgentInfo) ([]transcript.Message, error) {
	r.mu.Lock()
	slow := r.slow[a.Host]
	ms := append([]transcript.Message(nil), r.msgs[a.ID]...)
	r.mu.Unlock()
	if slow {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return ms, nil
}

// say adds an exchange to an agent's transcript, now.
func (r *sumRig) say(id, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.now.UTC().Format(time.RFC3339Nano)
	r.msgs[id] = append(r.msgs[id],
		transcript.Message{Kind: "user", Time: at, Text: "please work on " + text},
		transcript.Message{Kind: "assistant", Time: at, Text: "working on " + text})
}

func (r *sumRig) setAgent(id string, fn func(a *herdr.AgentInfo)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.agents {
		if r.agents[i].ID == id {
			fn(&r.agents[i])
		}
	}
}

// settings turns the loop on, with fn's changes.
func (r *sumRig) settings(fn func(b *summariesSettings)) {
	r.t.Helper()
	on := true
	b := &summariesSettings{On: &on}
	if fn != nil {
		fn(b)
	}
	if _, err := r.s.settings.put(hostSettings{Summaries: b}, nil, "me", time.Now()); err != nil {
		r.t.Fatal(err)
	}
}

// personalLabels labels host, model and project fun personal, job work.
func (r *sumRig) personalLabels() {
	r.t.Helper()
	cur := 0
	if l := r.s.labels.get(); l != nil {
		cur = l.Rev
	}
	if _, err := r.s.labels.put(Labels{Rev: cur, Hosts: map[string]Side{"hub": SidePersonal}, Models: map[string]Side{"claude": SidePersonal},
		Projects: map[string]Side{"fun": SidePersonal, "job": SideWork}}, "me"); err != nil {
		r.t.Fatal(err)
	}
}

func (r *sumRig) pass() { r.s.summariesOnce(context.Background()) }

func (r *sumRig) results(agent string) []summaryResult { return r.z.store.results(r.clock(), agent) }

// homelabStub is an OpenAI-compatible endpoint that records each request's
// input, as the dev server's stub does.
type homelabStub struct {
	*httptest.Server
	mu     sync.Mutex
	inputs []string
	down   bool
}

func newHomelabStub(t *testing.T) *homelabStub {
	h := &homelabStub{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		b, _ := io.ReadAll(q.Body)
		_ = json.Unmarshal(b, &body)
		h.mu.Lock()
		down := h.down
		if !down && len(body.Messages) > 1 {
			h.inputs = append(h.inputs, body.Messages[1].Content)
		}
		h.mu.Unlock()
		if down {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		content := `{"doing":"` + summaryMark + ` the fixture task is being built","finished":"","flag":"none"}`
		j, _ := json.Marshal(map[string]any{"model": "stub", "choices": []any{map[string]any{"message": map[string]any{"content": content}}},
			"usage": map[string]any{"prompt_tokens": 900, "completion_tokens": 20}})
		w.Header().Set("Content-Type", "application/json")
		w.Write(j)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *homelabStub) saw(text string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, in := range h.inputs {
		if strings.Contains(in, text) {
			n++
		}
	}
	return n
}

func (h *homelabStub) setDown(v bool) {
	h.mu.Lock()
	h.down = v
	h.mu.Unlock()
}

// ---- the trust table ----

// The trust table in full: every host, model and project label (personal,
// work, none), and no labels file at all.
func TestSummaryTrustTable(t *testing.T) {
	if side, _ := summaryTrust(nil, "hub", "claude", "", "fun"); side != SideWork {
		t.Fatalf("no labels file: %s, want work", side)
	}
	labels := []Side{SidePersonal, SideWork, ""}
	for _, hs := range labels {
		for _, ms := range labels {
			for _, ps := range labels {
				l := &Labels{Hosts: map[string]Side{}, Models: map[string]Side{}, Projects: map[string]Side{}}
				if hs != "" {
					l.Hosts["hub"] = hs
				}
				if ms != "" {
					l.Models["claude"] = ms
				}
				if ps != "" {
					l.Projects["fun"] = ps
				}
				want := SideWork
				if hs == SidePersonal && ms == SidePersonal && ps == SidePersonal {
					want = SidePersonal
				}
				side, why := summaryTrust(l, "hub", "claude", "", "fun")
				if side != want || why == "" {
					t.Errorf("host %q model %q project %q: %s (%s), want %s", hs, ms, ps, side, why, want)
				}
			}
		}
	}
	// An unknown kind and an unknown project count as unlabelled.
	l := &Labels{Hosts: map[string]Side{"hub": SidePersonal}, Models: map[string]Side{"claude": SidePersonal}, Projects: map[string]Side{"fun": SidePersonal}}
	if side, _ := summaryTrust(l, "hub", "", "", "fun"); side != SideWork {
		t.Error("an unknown kind counted as personal")
	}
	if side, _ := summaryTrust(l, "hub", "claude", "", ""); side != SideWork {
		t.Error("an unknown project counted as personal")
	}
}

// The side is read from the labels at each call: a label changed between two
// calls moves the agent.
func TestSummaryTrustReadsLabelsPerCall(t *testing.T) {
	r := newSumRig(t, Config{})
	a := r.agent(sumPersonal, "fun")
	if side, _ := r.s.summarySide(context.Background(), a); side != SideWork {
		t.Fatalf("no labels: %s", side)
	}
	r.personalLabels()
	if side, _ := r.s.summarySide(context.Background(), a); side != SidePersonal {
		t.Fatalf("labelled personal: %s", side)
	}
	if _, err := r.s.labels.update(func(l *Labels) bool { l.Projects["fun"] = SideWork; return true }, "me"); err != nil {
		t.Fatal(err)
	}
	if side, _ := r.s.summarySide(context.Background(), a); side != SideWork {
		t.Fatalf("relabelled work: %s", side)
	}
}

func TestSummaryRouteTable(t *testing.T) {
	for _, c := range []struct {
		side           Side
		personal, work string
		set, up        bool
		want           string
	}{
		{SidePersonal, summaryHomelab, summaryHomelab, true, true, summaryHomelab},
		{SidePersonal, summaryHomelab, summaryHomelab, true, false, summaryHaiku}, // the fallback
		{SidePersonal, summaryHomelab, summaryHomelab, false, false, ""},
		{SidePersonal, summaryHaiku, summaryHomelab, true, true, summaryHaiku},
		{SidePersonal, summaryNone, summaryHomelab, true, true, ""},
		{SideWork, summaryHomelab, summaryHomelab, true, true, summaryHomelab},
		{SideWork, summaryHomelab, summaryHomelab, true, false, ""}, // no fallback
		{SideWork, summaryHomelab, summaryHaiku, true, true, ""},
		{SideWork, summaryHomelab, summaryHaiku, true, false, ""},
		{SideWork, summaryHomelab, summaryNone, true, true, ""},
		{SideWork, summaryHaiku, summaryHomelab, false, false, ""},
	} {
		got, why := summaryRoute(c.side, c.personal, c.work, c.set, c.up)
		if got != c.want || (got == "" && why == "") {
			t.Errorf("%+v: %q (%s), want %q", c, got, why, c.want)
		}
	}
}

// ---- routing ----

// By default both sides go to the homelab, through the real OpenAI-compatible
// backend; each result says its side and model, and every call is in usage.
func TestSummariesDefaultBothSidesToHomelab(t *testing.T) {
	stub := newHomelabStub(t)
	r := newSumRig(t, Config{Summary: SummaryConfig{URL: stub.URL + "/v1", Model: "fixture-model"}})
	haiku := r.z.haiku.(*fakeModel)
	r.personalLabels()
	r.settings(nil)
	r.say(sumPersonal, personalText)
	r.say(sumWork, workText)
	r.pass()
	if stub.saw(personalText) != 1 || stub.saw(workText) != 1 {
		t.Fatalf("the homelab saw personal %d, work %d; want 1 and 1", stub.saw(personalText), stub.saw(workText))
	}
	if haiku.calls() != 0 {
		t.Fatalf("Haiku was called %d times", haiku.calls())
	}
	for id, side := range map[string]Side{sumPersonal: SidePersonal, sumWork: SideWork} {
		res := r.results(id)
		if len(res) != 1 || res[0].Side != side || res[0].Model != summaryHomelab || !strings.Contains(res[0].Doing, summaryMark) || res[0].Flag != "none" {
			t.Fatalf("%s: %+v", id, res)
		}
	}
	// Usage: role hub, purpose summaries, by project, model homelab (no price).
	snap := r.s.usage.store.SnapshotSince(0, 0)
	got := map[string]int64{}
	for _, se := range snap.Sessions {
		if se.Kind != usage.KindCall {
			continue
		}
		if se.L.Role != "hub" || se.L.Purpose != "summaries" {
			t.Fatalf("recorded call labels: %+v", se.L)
		}
		for _, row := range se.Rows {
			if row.M != summaryHomelab {
				t.Fatalf("recorded model %q, want homelab", row.M)
			}
			got[se.L.Project] += row.T.In
		}
	}
	if got["fun"] != 900 || got["job"] != 900 {
		t.Fatalf("recorded input tokens by project: %v", got)
	}
	if _, priced := usage.Effective(nil).Lookup(summaryHomelab); priced {
		t.Fatal("homelab tokens carry a price")
	}
}

// With the work side set to none or haiku, a work agent's text reaches no
// model at all; the personal agent's still does.
func TestSummariesWorkSideOff(t *testing.T) {
	for _, work := range []string{summaryNone, summaryHaiku} {
		t.Run(work, func(t *testing.T) {
			stub := newHomelabStub(t)
			r := newSumRig(t, Config{Summary: SummaryConfig{URL: stub.URL, Model: "fixture-model"}})
			haiku := r.z.haiku.(*fakeModel)
			r.personalLabels()
			r.settings(func(b *summariesSettings) { b.Work = work })
			r.say(sumPersonal, personalText)
			r.say(sumWork, workText)
			r.pass()
			if stub.saw(workText) != 0 || haiku.saw(workText) != 0 {
				t.Fatalf("a work agent's text reached a model (homelab %d, haiku %d)", stub.saw(workText), haiku.saw(workText))
			}
			if stub.saw(personalText) != 1 {
				t.Fatalf("the personal agent's text reached the homelab %d times", stub.saw(personalText))
			}
			if len(r.results(sumWork)) != 0 {
				t.Fatal("a work agent has a summary")
			}
		})
	}
}

// With no labels, every agent counts as work: the homelab, never Haiku, even
// with the personal side set to haiku.
func TestSummariesNoLabelsIsWork(t *testing.T) {
	stub := newHomelabStub(t)
	r := newSumRig(t, Config{Summary: SummaryConfig{URL: stub.URL, Model: "fixture-model"}})
	haiku := r.z.haiku.(*fakeModel)
	r.settings(func(b *summariesSettings) { b.Personal = summaryHaiku })
	r.say(sumPersonal, personalText)
	r.pass()
	if stub.saw(personalText) != 1 || haiku.calls() != 0 {
		t.Fatalf("homelab %d, haiku %d", stub.saw(personalText), haiku.calls())
	}
	if res := r.results(sumPersonal); len(res) != 1 || res[0].Side != SideWork {
		t.Fatalf("%+v", res)
	}
}

// The homelab down: after three failures in a row personal agents use Haiku
// on the hub, and a work or unlabelled agent's text never reaches Haiku. The
// homelab is tried again every 10 minutes, and once it answers the personal
// side goes back to it (back-off, fallback and return).
func TestSummariesHomelabDownFallbackAndReturn(t *testing.T) {
	stub := newHomelabStub(t)
	r := newSumRig(t, Config{Summary: SummaryConfig{URL: stub.URL, Model: "fixture-model"}})
	haiku := r.z.haiku.(*fakeModel)
	r.agents = append(r.agents, r.agent("hub/w3:p1", "loose")) // an unlabelled project
	r.personalLabels()
	r.settings(nil)
	stub.setDown(true)

	// Three failing calls in one pass (one per agent): the homelab is down.
	r.say(sumPersonal, personalText)
	r.say(sumWork, workText)
	r.say("hub/w3:p1", "LOOSE-FIXTURE-TEXT")
	r.pass()
	if st := r.s.summariesStatus(); !st.Homelab.Down || st.Homelab.Failures < 3 || st.Homelab.NextTry == nil {
		t.Fatalf("status after three failures: %+v", st.Homelab)
	}
	// The failed agents wait, then are due again: the personal one goes to
	// Haiku, the others to nothing.
	r.advance(r.z.failWait)
	r.say(sumPersonal, personalText+"-2")
	r.say(sumWork, workText+"-2")
	r.say("hub/w3:p1", "LOOSE-FIXTURE-TEXT-2")
	r.pass()
	if haiku.saw(personalText) != 1 {
		t.Fatalf("Haiku saw the personal agent %d times, want 1", haiku.saw(personalText))
	}
	if haiku.saw(workText) != 0 || haiku.saw("LOOSE-FIXTURE-TEXT") != 0 {
		t.Fatal("a work or unlabelled agent's text reached Haiku")
	}
	if res := r.results(sumPersonal); len(res) != 1 || res[0].Model != "claude-haiku-5-5" || res[0].Side != SidePersonal {
		t.Fatalf("the fallback's result: %+v", res)
	}
	if len(r.results(sumWork)) != 0 || len(r.results("hub/w3:p1")) != 0 {
		t.Fatal("work agents were summarised while the homelab was down")
	}

	// Ten minutes on the homelab is back: it is tried again, and the
	// personal agent returns to it; the work agents are summarised again.
	stub.setDown(false)
	r.advance(15 * time.Minute) // past the retry, and past the personal agent's interval since its Haiku summary
	r.say(sumPersonal, personalText+"-3")
	r.say(sumWork, workText+"-3")
	r.pass()
	if stub.saw(personalText+"-3") != 1 || stub.saw(workText+"-3") != 1 {
		t.Fatalf("after the return the homelab saw personal %d, work %d", stub.saw(personalText+"-3"), stub.saw(workText+"-3"))
	}
	if haiku.saw(personalText+"-3") != 0 {
		t.Fatal("the personal agent stayed on Haiku after the homelab came back")
	}
	if st := r.s.summariesStatus(); st.Homelab.Down || st.Homelab.Failures != 0 {
		t.Fatalf("status after the return: %+v", st.Homelab)
	}
}

// A down homelab is not tried again before its 10 minutes.
func TestSummariesHomelabBackOff(t *testing.T) {
	hl := &fakeModel{fail: errors.New("connection refused")}
	r := newSumRig(t, Config{})
	r.z.homelab = hl
	r.settings(nil)
	for i := 0; i < 3; i++ {
		r.say(sumWork, fmt.Sprintf("%s-%d", workText, i))
		r.pass()
		r.advance(r.z.failWait)
	}
	if hl.calls() != 3 {
		t.Fatalf("%d calls before the back-off, want 3", hl.calls())
	}
	for i := 0; i < 4; i++ { // within the 10 minutes after the last try
		r.advance(time.Minute)
		r.say(sumWork, fmt.Sprintf("%s-more-%d", workText, i))
		r.pass()
	}
	if hl.calls() != 3 {
		t.Fatalf("the homelab was tried %d times during its back-off", hl.calls()-3)
	}
	r.advance(summaryRetryEvery)
	r.say(sumWork, workText+"-retry")
	r.pass()
	if hl.calls() != 4 {
		t.Fatalf("the homelab was not tried again after 10 minutes (%d calls)", hl.calls())
	}
}

// ---- triggers, on a fake clock ----

func sumHomelab(r *sumRig) *fakeModel {
	hl := &fakeModel{}
	r.z.homelab = hl
	return hl
}

// The interval: new text is summarised once 15 minutes have passed since
// the last summary, not before.
func TestSummaryTriggerInterval(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	r.settings(nil)
	r.say(sumWork, "first")
	r.pass()
	if hl.calls() != 1 {
		t.Fatalf("first summary: %d calls", hl.calls())
	}
	for i := 1; i < 15; i++ {
		r.advance(time.Minute)
		r.say(sumWork, fmt.Sprintf("step %d", i))
		r.pass()
	}
	if hl.calls() != 1 {
		t.Fatalf("summarised again within the interval (%d calls)", hl.calls())
	}
	r.advance(time.Minute)
	r.pass()
	if hl.calls() != 2 {
		t.Fatalf("not summarised after the interval (%d calls)", hl.calls())
	}
}

// Early growth: about the per-call cap of new text is summarised sooner,
// but never within 5 minutes of the last summary.
func TestSummaryTriggerGrowthAndGap(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	r.settings(nil)
	r.say(sumWork, "first")
	r.pass()
	big := strings.Repeat("a long stretch of fixture output ", 30)
	r.advance(2 * time.Minute)
	for i := 0; i < 40; i++ {
		r.say(sumWork, fmt.Sprintf("%d %s", i, big))
	}
	r.pass()
	if hl.calls() != 1 {
		t.Fatalf("summarised within the 5-minute gap (%d calls)", hl.calls())
	}
	r.advance(3 * time.Minute)
	r.pass()
	if hl.calls() != 2 {
		t.Fatalf("not summarised after the gap with much new text (%d calls)", hl.calls())
	}
	// A little new text five minutes on is not enough.
	r.advance(5 * time.Minute)
	r.say(sumWork, "a little more")
	r.pass()
	if hl.calls() != 2 {
		t.Fatalf("a little new text was summarised early (%d calls)", hl.calls())
	}
}

// An agent that stops working gets one more summary, once.
func TestSummaryTriggerStopOnce(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	r.settings(nil)
	r.setAgent(sumWork, func(a *herdr.AgentInfo) { a.Status = herdr.StatusWorking })
	r.say(sumWork, "first")
	r.pass()
	r.advance(time.Minute)
	r.say(sumWork, "the last step")
	r.setAgent(sumWork, func(a *herdr.AgentInfo) { a.Status = herdr.StatusIdle })
	r.pass()
	if hl.calls() != 2 {
		t.Fatalf("no summary when the agent stopped (%d calls)", hl.calls())
	}
	if !strings.Contains(hl.last(), "Status: stopped") {
		t.Fatalf("the input does not say it stopped:\n%s", hl.last())
	}
	r.advance(time.Minute)
	r.say(sumWork, "a hub notice")
	r.pass()
	if hl.calls() != 2 {
		t.Fatalf("the stop was summarised twice (%d calls)", hl.calls())
	}
}

// An agent with nothing new is never sent, however long it waits; nor is one
// whose only text is older than the activity window.
func TestSummaryTriggerIdleNeverSent(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	r.say(sumWork, "long ago")
	r.advance(2 * time.Hour)
	r.settings(nil)
	for i := 0; i < 90; i++ {
		r.pass()
		r.advance(time.Minute)
	}
	if hl.calls() != 0 {
		t.Fatalf("an idle agent was sent %d times", hl.calls())
	}
}

// A restarted hub keeps where each agent stands: no call for old text, and
// the interval runs from the last summary before the restart.
func TestSummaryTriggerRestartedHub(t *testing.T) {
	dir := t.TempDir()
	r := newSumRig(t, Config{StateDir: dir})
	hl := sumHomelab(r)
	r.settings(nil)
	r.say(sumWork, "before the restart")
	r.pass()
	if hl.calls() != 1 {
		t.Fatal("no first summary")
	}
	r.s.waitBackground()

	r2 := newSumRig(t, Config{StateDir: dir})
	r2.now, r2.msgs = r.clock().Add(time.Minute), r.msgs
	hl2 := sumHomelab(r2)
	r2.pass()
	if hl2.calls() != 0 {
		t.Fatal("the restarted hub summarised old text again")
	}
	if len(r2.results(sumWork)) != 1 {
		t.Fatal("the summary did not survive the restart")
	}
	r2.advance(5 * time.Minute)
	r2.say(sumWork, "after the restart")
	r2.pass()
	if hl2.calls() != 0 {
		t.Fatal("the restarted hub ignored the interval")
	}
	r2.advance(10 * time.Minute)
	r2.pass()
	if hl2.calls() != 1 {
		t.Fatalf("no summary once the interval passed (%d)", hl2.calls())
	}
	if !strings.Contains(hl2.last(), "Your previous summary") {
		t.Fatal("the previous summary was not passed on after the restart")
	}
	if fi, err := os.Stat(summariesPath(dir)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("summaries.json: %v %v", fi, err)
	}
}

// A cleared session starts afresh: its new text is summarised without the old
// session's summary.
func TestSummaryTriggerClearedSession(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	r.settings(nil)
	r.say(sumWork, "the old session")
	r.pass()
	r.advance(15 * time.Minute)
	r.mu.Lock()
	r.msgs[sumWork] = nil
	r.mu.Unlock()
	r.setAgent(sumWork, func(a *herdr.AgentInfo) {
		a.AgentSession = &herdr.AgentSessionInfo{Kind: "path", Value: "/s/job-2.jsonl"}
	})
	r.say(sumWork, "the new session")
	r.pass()
	if hl.calls() != 2 {
		t.Fatalf("the cleared session was not summarised (%d)", hl.calls())
	}
	if in := hl.last(); strings.Contains(in, "Your previous summary") || strings.Contains(in, "the old session") || !strings.Contains(in, "the new session") {
		t.Fatalf("the cleared session's input:\n%s", in)
	}
}

// Every summary names the session it was made from, by the id the agent's own
// record has while that session lasts: once the session is cleared the two
// differ (the app then hides the old line), until the new one is summarised.
func TestSummaryNamesItsSession(t *testing.T) {
	r := newSumRig(t, Config{})
	sumHomelab(r)
	r.settings(nil)
	current := func() string {
		for _, a := range r.s.slimAgents(r.z.agents()) {
			if a.ID == sumWork {
				return a.Session
			}
		}
		t.Fatal("no agent")
		return ""
	}
	r.say(sumWork, "the old session")
	r.pass()
	if got := r.results(sumWork); len(got) != 1 || got[0].Session != "job-1" || current() != "job-1" {
		t.Fatalf("before: %+v, the agent's %q", got, current())
	}

	const sid = "9f1c2d3e-aaaa-bbbb-cccc-0123456789ab"
	r.mu.Lock()
	r.msgs[sumWork] = nil
	r.mu.Unlock()
	r.setAgent(sumWork, func(a *herdr.AgentInfo) {
		a.AgentSession = &herdr.AgentSessionInfo{Agent: "claude", Kind: "id", Value: sid}
	})
	r.advance(defaultSummaryEvery)
	r.pass()
	if got := r.results(sumWork); len(got) != 1 || got[0].Session == current() {
		t.Fatalf("the old line still passes for the new session's: %+v, the agent's %q", got, current())
	}

	r.say(sumWork, "the new session")
	r.pass()
	if got := r.results(sumWork); len(got) != 2 || got[0].Session != sid || got[1].Session != "job-1" || current() != sid {
		t.Fatalf("after: %+v, the agent's %q", got, current())
	}

	// As served, and as kept: the id alone, never the session file's path.
	w := httptest.NewRecorder()
	r.s.handleSummaries(w, httptest.NewRequest("GET", "/api/summaries", nil))
	if b := w.Body.String(); !strings.Contains(b, `"session":"`+sid+`"`) || !strings.Contains(b, `"session":"job-1"`) || strings.Contains(b, "/s/job") {
		t.Fatalf("served: %s", b)
	}
}

// An agent that reports no session, and a summary kept by a hub from before
// sessions were recorded: the field is absent, and nothing is lost.
func TestSummaryWithoutASession(t *testing.T) {
	dir := t.TempDir()
	old := `{"results":[{"agent":"` + sumWork + `","at":"` + time.Date(2026, 12, 18, 9, 50, 0, 0, time.Local).Format(time.RFC3339) + `","doing":"an older hub's line","finished":"","flag":"none","model":"homelab","side":"work"}]}`
	if err := os.WriteFile(summariesPath(dir), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newSumRig(t, Config{StateDir: dir})
	sumHomelab(r)
	r.settings(nil)
	r.setAgent(sumWork, func(a *herdr.AgentInfo) { a.AgentSession = nil })
	r.say(sumWork, "a session nobody named")
	r.pass()
	got := r.results(sumWork)
	if len(got) != 2 || got[0].Session != "" || got[1].Session != "" || got[1].Doing != "an older hub's line" {
		t.Fatalf("%+v", got)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "session\"") {
		t.Fatalf("an unknown session is served: %s", b)
	}
}

// ---- caps and recovery ----

// The daily cap: at the cap nothing is sent until midnight, and the status
// says why.
func TestSummaryDailyCap(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	hl.in = 6000
	r.now = time.Date(2026, 12, 18, 22, 0, 0, 0, time.Local)
	daily := int64(minSummaryDaily)
	r.settings(func(b *summariesSettings) { b.DailyTokens = &daily })
	r.say(sumPersonal, personalText)
	r.say(sumWork, workText)
	r.pass() // two calls: 12000 tokens
	if hl.calls() != 2 {
		t.Fatalf("%d calls", hl.calls())
	}
	r.advance(20 * time.Minute)
	r.say(sumWork, "more")
	r.pass()
	if hl.calls() != 2 {
		t.Fatal("a call was made past the daily cap")
	}
	st := r.s.summariesStatus()
	if st.State != "capped" || !strings.Contains(st.Why, "midnight") || st.DayIn < daily {
		t.Fatalf("status at the cap: %+v", st)
	}
	r.advance(2 * time.Hour) // past midnight
	r.say(sumWork, "after midnight")
	r.pass()
	if hl.calls() != 3 {
		t.Fatalf("not resumed after midnight (%d calls)", hl.calls())
	}
}

// One call's input stays under about the per-call cap.
func TestSummaryCallCap(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	callCap := minSummaryCall
	r.settings(func(b *summariesSettings) { b.CallTokens = &callCap })
	for i := 0; i < 60; i++ {
		r.say(sumWork, fmt.Sprintf("line %d of a long fixture stretch with plenty of words in it", i))
	}
	r.pass()
	if hl.calls() != 1 {
		t.Fatal("no call")
	}
	if n := (len(summary.Prompt) + len(hl.last())) / 4; n > callCap {
		t.Fatalf("the call's input is about %d tokens, over the cap of %d", n, callCap)
	}
	if !strings.Contains(hl.last(), "line 59") {
		t.Fatal("the newest activity was dropped")
	}
}

// A peer that does not answer holds up no one else.
func TestSummaryUnreachablePeer(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	r.settings(nil)
	r.agents = append(r.agents, r.agent("slow/w9:p1", "far"))
	r.slow["slow"] = true
	r.say("slow/w9:p1", "never read")
	r.say(sumWork, workText)
	start := time.Now()
	r.pass()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the pass took %s", d)
	}
	if hl.saw(workText) != 1 {
		t.Fatal("the reachable agent was not summarised")
	}
}

// The loop does nothing while off (the default).
func TestSummariesOffByDefault(t *testing.T) {
	r := newSumRig(t, Config{})
	hl := sumHomelab(r)
	r.say(sumWork, workText)
	r.pass()
	if hl.calls() != 0 || r.z.haiku.(*fakeModel).calls() != 0 {
		t.Fatal("a call was made with summaries off")
	}
	if st := r.s.summariesStatus(); st.On || st.State != "off" {
		t.Fatalf("%+v", st)
	}
}

// ---- what can be seen ----

// A summary appears in nothing a worker, a coordinator, a peer's agent or a
// chat helper can fetch: every route, as every kind of agent caller.
func TestSummaryInvisibleToAgents(t *testing.T) {
	r := newReadRig(t)
	s := r.s
	if s.summaries == nil {
		t.Fatal("no summary loop")
	}
	for _, id := range []string{"desk/wA:p1", "desk/wH:p1", "kube/wS:p1", "kube/wC:p1", "w1/wS:p1"} {
		s.summaries.store.add(summaryResult{Agent: id, At: time.Now(), Doing: summaryMark + " doing", Finished: summaryMark + " finished", Flag: "none", Model: summaryHomelab, Side: SideWork})
		s.summaries.store.setCursor(id, summaryCursor{LookedAt: time.Now(), Prev: &summary.Summary{Doing: summaryMark + " prev", Flag: "none"}})
	}
	if err := s.summaries.store.save(); err != nil {
		t.Fatal(err)
	}
	own, _ := s.chatTokens.mint("x", "w9:p1")
	other, _ := s.chatTokens.mint("y", "w9:p2")
	for _, c := range hubCallers(own, other) {
		if c.user {
			continue
		}
		for _, rt := range matrixRoutes(s) {
			method, path, _ := strings.Cut(rt.pattern, " ")
			for _, p := range []string{matrixSubst.ReplaceAllString(path, "x"), strings.NewReplacer("{host}", "desk", "{target}", "wA:p1", "{id}", "x").Replace(path)} {
				p = matrixSubst.ReplaceAllString(p, "x")
				q, cancel := matrixRequest(c, method, p, 2*time.Second)
				w := httptest.NewRecorder()
				func() {
					defer func() { recover() }()
					s.mux.ServeHTTP(w, q)
				}()
				cancel()
				if w.Code == http.StatusMisdirectedRequest {
					t.Fatalf("%s %s: the request never reached the routes", method, p)
				}
				if strings.Contains(w.Body.String(), summaryMark) {
					t.Errorf("%s %s as %s shows a summary: %d", method, p, c.name, w.Code)
				}
			}
		}
	}
	// The user reads them.
	w := served(s, "GET", "/api/summaries", userHdr, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), summaryMark) {
		t.Fatalf("the user's GET /api/summaries: %d %s", w.Code, w.Body)
	}
}

// A summary goes nowhere but summaries.json: no to-do, push, event, outbox,
// ledger or other file of the hub's holds it after a pass.
func TestSummaryStaysInItsStore(t *testing.T) {
	dir := t.TempDir()
	stub := newHomelabStub(t)
	r := newSumRig(t, Config{StateDir: dir, Summary: SummaryConfig{URL: stub.URL, Model: "fixture-model"}})
	r.settings(nil)
	r.say(sumWork, workText)
	r.setAgent(sumWork, func(a *herdr.AgentInfo) { a.Status = herdr.StatusWorking })
	r.pass()
	r.advance(time.Minute)
	r.setAgent(sumWork, func(a *herdr.AgentInfo) { a.Status = herdr.StatusIdle })
	r.say(sumWork, workText+"-2")
	r.pass()
	if len(r.results(sumWork)) != 2 {
		t.Fatalf("%d summaries", len(r.results(sumWork)))
	}
	r.s.waitBackground()
	if err := r.s.usage.store.Save(); err != nil {
		t.Fatal(err)
	}
	found := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), summaryMark) {
			if filepath.Base(p) != "summaries.json" {
				t.Errorf("%s holds a summary", p)
			}
			found++
		}
		return nil
	})
	if found != 1 {
		t.Fatalf("summaries.json not found holding the summaries (%d files)", found)
	}
	if r.s.todos != nil && len(r.s.todos.Data.Items) != 0 {
		t.Fatalf("to-dos were filed: %+v", r.s.todos.Data.Items)
	}
}

// ---- routes and settings ----

// GET /api/summaries is the user's alone: every agent role is refused,
// coordinators included (also in the route-by-caller matrix).
func TestSummariesRouteUserOnly(t *testing.T) {
	r := newReadRig(t)
	own, _ := r.s.chatTokens.mint("x", "w9:p1")
	other, _ := r.s.chatTokens.mint("y", "w9:p2")
	for _, c := range hubCallers(own, other) {
		if c.name == "none" {
			continue
		}
		q, cancel := matrixRequest(c, "GET", "/api/summaries", 2*time.Second)
		w := httptest.NewRecorder()
		r.s.mux.ServeHTTP(w, q)
		cancel()
		switch {
		case c.name == "user":
			if w.Code != 200 {
				t.Errorf("the user: %d %s", w.Code, w.Body)
			}
		case w.Code != http.StatusForbidden:
			t.Errorf("%s: %d, want 403", c.name, w.Code)
		}
	}
	if p := policyOf("GET /api/summaries"); p.agent != reachNone || p.tagged != reachNone || p.chat != reachNone || p.open {
		t.Fatalf("policy: %+v", p)
	}
}

// GET /api/settings and GET /api/summaries never show the homelab's address,
// model or key; the settings block has no endpoint fields, and a PUT cannot
// set one.
func TestSummariesEndpointNeverShown(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("KEY-SECRET-FIXTURE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := newHomelabStub(t)
	r := newSumRig(t, Config{Summary: SummaryConfig{URL: stub.URL + "/v1", Model: "MODEL-NAME-FIXTURE", KeyFile: keyFile}})
	r.settings(nil)
	r.say(sumWork, workText)
	r.pass()
	secrets := []string{stub.URL, strings.TrimPrefix(stub.URL, "http://"), "MODEL-NAME-FIXTURE", keyFile, "KEY-SECRET-FIXTURE"}
	for _, path := range []string{"/api/settings", "/api/summaries"} {
		w := served(r.s, "GET", path, userHdr, "")
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		for _, sec := range secrets {
			if strings.Contains(w.Body.String(), sec) {
				t.Errorf("%s shows %q", path, sec)
			}
		}
	}
	// A PUT that tries to set an endpoint stores none of it.
	w := served(r.s, "PUT", "/api/settings", userHdr, `{"summaries":{"on":true,"url":"https://llm.example.ts.net/v1","model":"x","key_file":"/k"}}`)
	if w.Code != 200 {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}
	b, _ := os.ReadFile(settingsPath(r.s.cfg.StateDir))
	for _, sec := range []string{"llm.example.ts.net", "key_file", "\"url\""} {
		if strings.Contains(string(b), sec) {
			t.Errorf("settings.json holds %q", sec)
		}
	}
}

// The summaries block in the settings: defaults, a PUT, an older client that
// omits it, and refused values.
func TestSummariesSettingsBlock(t *testing.T) {
	r := newSumRig(t, Config{})
	v := r.s.summariesView()
	if v.On || v.IntervalMinutes != 15 || v.CallTokens != 5000 || v.DailyTokens != 3_000_000 || v.Personal != summaryHomelab || v.Work != summaryHomelab {
		t.Fatalf("defaults: %+v", v)
	}
	w := served(r.s, "PUT", "/api/settings", userHdr, `{"summaries":{"on":true,"interval_minutes":30,"call_tokens":4000,"daily_tokens":1000000,"personal":"haiku","work":"none"}}`)
	if w.Code != 200 {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}
	want := summariesView{On: true, IntervalMinutes: 30, CallTokens: 4000, DailyTokens: 1_000_000, Personal: summaryHaiku, Work: summaryNone}
	if got := r.s.summariesView(); got != want {
		t.Fatalf("after the PUT: %+v", got)
	}
	// An older client sends no summaries block: the stored one stays.
	if w := served(r.s, "PUT", "/api/settings", userHdr, `{"default_kind":""}`); w.Code != 200 {
		t.Fatalf("older PUT: %d %s", w.Code, w.Body)
	}
	if got := r.s.summariesView(); got != want {
		t.Fatalf("an older client's PUT changed the block: %+v", got)
	}
	var sv struct {
		Summaries summariesView `json:"summaries"`
	}
	if err := json.Unmarshal(served(r.s, "GET", "/api/settings", userHdr, "").Body.Bytes(), &sv); err != nil || sv.Summaries != want {
		t.Fatalf("GET /api/settings: %+v %v", sv.Summaries, err)
	}
	for _, bad := range []string{
		`{"summaries":{"interval_minutes":1}}`,
		`{"summaries":{"call_tokens":10}}`,
		`{"summaries":{"daily_tokens":5}}`,
		`{"summaries":{"work":"gpt"}}`,
	} {
		if w := served(r.s, "PUT", "/api/settings", userHdr, bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	// An agent may not change it.
	if w := served(r.s, "PUT", "/api/settings", map[string]string{HeaderAgentToken: testToken, HeaderAgent: "w1:p1"}, `{"summaries":{"on":false}}`); w.Code == 200 {
		t.Fatal("an agent changed the summaries setting")
	}
}

// The app is told when the summaries change, not at every look.
func TestSummaryStoreTellsOnlyOnNewResults(t *testing.T) {
	st := openSummaryStore(filepath.Join(t.TempDir(), "summaries.json"))
	n := 0
	st.onSave = func() { n++ }
	st.setCursor("a", summaryCursor{LookedAt: time.Now()})
	if err := st.save(); err != nil || n != 0 {
		t.Fatalf("a look told the app (%d, %v)", n, err)
	}
	st.add(summaryResult{Agent: "a", At: time.Now(), Doing: "d"})
	if err := st.save(); err != nil || n != 1 {
		t.Fatalf("a new summary was not told (%d, %v)", n, err)
	}
	if fi, err := os.Stat(st.path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", fi, err)
	}
}

// Summaries older than 24 hours go.
func TestSummaryStoreKeeps24Hours(t *testing.T) {
	st := openSummaryStore(filepath.Join(t.TempDir(), "summaries.json"))
	now := time.Now()
	st.add(summaryResult{Agent: "a", At: now.Add(-25 * time.Hour), Doing: "old"})
	st.add(summaryResult{Agent: "a", At: now.Add(-time.Hour), Doing: "new"})
	st.setCursor("gone", summaryCursor{LookedAt: now.Add(-30 * time.Hour)})
	st.prune(now)
	if res := st.results(now, ""); len(res) != 1 || res[0].Doing != "new" {
		t.Fatalf("%+v", res)
	}
	if c := st.cursor("gone"); !c.LookedAt.IsZero() {
		t.Fatal("an old cursor stayed")
	}
}
