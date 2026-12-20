package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/summary"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Activity summaries (plan h90faa797c101, slice Q2): the hub's loop. It is off
// by default (settings: summaries.on). Once a minute it looks at every agent
// the fleet sees, reads its newest messages through the transcript route it
// already uses for peers, and asks internal/summary for a summary when one is
// due:
//
//   - the interval (15 minutes) has passed and there is new text; or
//   - about the per-call cap (5k tokens) of new text has built up, at least 5
//     minutes after the last summary; or
//   - the agent has stopped working since the last one (once).
//
// An agent with nothing new is never sent. Where each agent's text goes is
// decided per call from the labels (summarytrust.go). The homelab endpoint
// (an OpenAI-compatible one) comes from the hub's environment only, never
// from settings.json, and is never shown. Limits: one homelab call and one
// Haiku call in flight, 60 s each, the per-call input cap, and a daily cap of
// input tokens after which nothing is sent until midnight. After three
// homelab failures in a row the homelab is tried again every 10 minutes;
// meanwhile personal agents use Haiku on the hub and work agents wait. Every
// call is recorded in usage (role hub, purpose summaries). The results are
// kept 24 hours in summaries.json (summarystore.go) and served by
// GET /api/summaries to the user alone. Nothing else reads them.

// SummaryConfig is the homelab endpoint, from the hub's environment
// (COMEBYE_SUMMARY_URL, COMEBYE_SUMMARY_MODEL, COMEBYE_SUMMARY_KEY_FILE) or
// main's matching flags. It is never written to settings.json nor shown.
type SummaryConfig struct {
	URL     string
	Model   string
	KeyFile string // the key, in a mode 0600 file ("" sends none)
	// ClaudeBin runs Haiku on the hub ("": claude on PATH).
	ClaudeBin string
}

// Defaults of the summaries block, and its limits.
const (
	defaultSummaryEvery      = 15 * time.Minute
	summaryGap               = 5 * time.Minute // early growth waits at least this long after the last summary
	defaultSummaryCallTokens = 5000
	defaultSummaryDaily      = 3_000_000
	minSummaryEvery          = 5
	maxSummaryEvery          = 240
	minSummaryCall           = 2000 // the prompt and the owner's words alone can be about 1600
	maxSummaryCall           = 20000
	minSummaryDaily          = 10_000
	maxSummaryDaily          = 100_000_000

	summaryTick       = time.Minute
	summaryDownAfter  = 3                // homelab failures in a row before it counts as down
	summaryRetryEvery = 10 * time.Minute // a down homelab is tried again this often
	summaryFailWait   = 5 * time.Minute  // an agent whose call failed waits this long
	summaryLookTime   = 20 * time.Second // reading one agent's messages
	summaryCallTime   = summary.DefaultTimeout + 10*time.Second
	summaryFetchLimit = 200 // the newest messages read at each look
	summaryLooks      = 8   // agents looked at side by side
)

// summariesSettings is the "summaries" part of settings.json. It holds no
// endpoint: the homelab's address, model and key are the hub's environment's.
type summariesSettings struct {
	On              *bool  `json:"on,omitempty"`
	IntervalMinutes *int   `json:"interval_minutes,omitempty"`
	CallTokens      *int   `json:"call_tokens,omitempty"`
	DailyTokens     *int64 `json:"daily_tokens,omitempty"`
	// Personal and Work are each side's model: homelab (default), haiku or
	// none.
	Personal string `json:"personal,omitempty"`
	Work     string `json:"work,omitempty"`
}

func normalizeSummaries(in *summariesSettings) *summariesSettings {
	if in == nil {
		return nil
	}
	out := &summariesSettings{Personal: strings.ToLower(strings.TrimSpace(in.Personal)), Work: strings.ToLower(strings.TrimSpace(in.Work))}
	if in.On != nil {
		v := *in.On
		out.On = &v
	}
	if in.IntervalMinutes != nil {
		n := min(max(*in.IntervalMinutes, minSummaryEvery), maxSummaryEvery)
		out.IntervalMinutes = &n
	}
	if in.CallTokens != nil {
		n := min(max(*in.CallTokens, minSummaryCall), maxSummaryCall)
		out.CallTokens = &n
	}
	if in.DailyTokens != nil {
		n := min(max(*in.DailyTokens, minSummaryDaily), maxSummaryDaily)
		out.DailyTokens = &n
	}
	if !validSummaryModel(out.Personal) {
		out.Personal = ""
	}
	if !validSummaryModel(out.Work) {
		out.Work = ""
	}
	if *out == (summariesSettings{}) {
		return nil
	}
	return out
}

func validSummaryModel(m string) bool {
	for _, v := range summaryModels {
		if m == v {
			return true
		}
	}
	return false
}

// checkSummaries says what is wrong with a block the user sent ("" when
// nothing).
func checkSummaries(b *summariesSettings) string {
	if b == nil {
		return ""
	}
	if n := b.IntervalMinutes; n != nil && (*n < minSummaryEvery || *n > maxSummaryEvery) {
		return fmt.Sprintf("summaries.interval_minutes: want %d to %d", minSummaryEvery, maxSummaryEvery)
	}
	if n := b.CallTokens; n != nil && (*n < minSummaryCall || *n > maxSummaryCall) {
		return fmt.Sprintf("summaries.call_tokens: want %d to %d", minSummaryCall, maxSummaryCall)
	}
	if n := b.DailyTokens; n != nil && (*n < minSummaryDaily || *n > maxSummaryDaily) {
		return fmt.Sprintf("summaries.daily_tokens: want %d to %d", minSummaryDaily, maxSummaryDaily)
	}
	for side, m := range map[string]string{"personal": b.Personal, "work": b.Work} {
		if m = strings.ToLower(strings.TrimSpace(m)); m != "" && !validSummaryModel(m) {
			return "summaries." + side + ": want " + strings.Join(summaryModels, ", ")
		}
	}
	return ""
}

func copySummaries(in *summariesSettings) *summariesSettings { return normalizeSummaries(in) }

// summaryConf is the setting in force.
type summaryConf struct {
	On          bool
	Every, Gap  time.Duration
	CallTokens  int
	DailyTokens int64
	Personal    string
	Work        string
}

func (s *Server) summaryConf() summaryConf {
	c := summaryConf{Every: defaultSummaryEvery, Gap: summaryGap, CallTokens: defaultSummaryCallTokens, DailyTokens: defaultSummaryDaily,
		Personal: summaryHomelab, Work: summaryHomelab}
	if v := s.settings.get().Summaries; v != nil {
		if v.On != nil {
			c.On = *v.On
		}
		if v.IntervalMinutes != nil {
			c.Every = time.Duration(*v.IntervalMinutes) * time.Minute
		}
		if v.CallTokens != nil {
			c.CallTokens = *v.CallTokens
		}
		if v.DailyTokens != nil {
			c.DailyTokens = *v.DailyTokens
		}
		if v.Personal != "" {
			c.Personal = v.Personal
		}
		if v.Work != "" {
			c.Work = v.Work
		}
	}
	if z := s.summaries; z != nil && z.testEvery > 0 {
		c.Every, c.Gap = z.testEvery, z.testEvery/3
	}
	return c
}

// summariesView is the summaries block in force, as GET /api/settings shows
// it. It has no endpoint fields.
type summariesView struct {
	On              bool   `json:"on"`
	IntervalMinutes int    `json:"interval_minutes"`
	CallTokens      int    `json:"call_tokens"`
	DailyTokens     int64  `json:"daily_tokens"`
	Personal        string `json:"personal"`
	Work            string `json:"work"`
}

func (s *Server) summariesView() summariesView {
	c := s.summaryConf()
	return summariesView{On: c.On, IntervalMinutes: max(1, int(c.Every/time.Minute)), CallTokens: c.CallTokens, DailyTokens: c.DailyTokens, Personal: c.Personal, Work: c.Work}
}

// summarizer is the loop's state.
type summarizer struct {
	store *summaryStore
	// homelab is the OpenAI-compatible backend (nil: none configured, or
	// refused: homelabErr says why, without the address).
	homelab    summary.Backend
	homelabErr string
	haiku      summary.Backend
	haikuSlot  chan struct{} // one Haiku call at a time
	now        func() time.Time
	tick       time.Duration
	testEvery  time.Duration // -test-summary-every: the interval (and a third of it, the gap)
	lookTime   time.Duration
	failWait   time.Duration
	retryEvery time.Duration

	// agents, hostUp and fetch are the fleet's; tests replace them.
	agents func() []herdr.AgentInfo
	hostUp func(host string) bool
	fetch  func(ctx context.Context, a herdr.AgentInfo) ([]transcript.Message, error)

	mu      sync.Mutex
	fails   int       // homelab failures in a row
	lastTry time.Time // the last homelab call
	state   string    // off, running or capped
	why     string
	lastRun time.Time
	busy    bool
}

// initSummaries sets the loop up on the hub (the host with the ledger).
func (s *Server) initSummaries(cfg Config) {
	if s.ledger == nil || cfg.StateDir == "" {
		return
	}
	z := &summarizer{store: openSummaryStore(summariesPath(cfg.StateDir)), haikuSlot: make(chan struct{}, 1), now: time.Now,
		tick: summaryTick, lookTime: summaryLookTime, failWait: summaryFailWait, retryEvery: summaryRetryEvery}
	if cfg.TestMode && cfg.TestSummaryEvery > 0 {
		z.testEvery, z.tick, z.failWait, z.retryEvery = cfg.TestSummaryEvery, time.Second, cfg.TestSummaryEvery, 2*cfg.TestSummaryEvery
	}
	if u := strings.TrimSpace(cfg.Summary.URL); u != "" {
		b, err := summary.NewOpenAI(summary.OpenAIConfig{URL: u, Model: cfg.Summary.Model, KeyFile: cfg.Summary.KeyFile})
		if err != nil {
			// The error names the address: logged on the hub, never served.
			log.Printf("summaries: homelab endpoint: %v (the homelab is off)", err)
			z.homelabErr = "the homelab endpoint in the hub's environment was refused (see the hub's log)"
		} else {
			z.homelab = b
		}
	}
	z.haiku = summary.NewClaude(summary.ClaudeConfig{Bin: cfg.Summary.ClaudeBin})
	z.agents = s.fleet.Agents
	z.hostUp = func(host string) bool {
		for _, h := range s.fleet.Hosts() {
			if h.Name == host {
				return h.Local || h.Status == "ok"
			}
		}
		return false
	}
	z.fetch = s.summaryFetch
	s.summaries = z
}

// RunSummaries is the loop: a look every minute, until ctx ends. It does
// nothing while the setting is off, or on a host that is not the hub.
func (s *Server) RunSummaries(ctx context.Context) {
	z := s.summaries
	if z == nil {
		return
	}
	for {
		s.summariesOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(z.tick):
		}
	}
}

func (z *summarizer) setState(state, why string) {
	z.mu.Lock()
	z.state, z.why = state, why
	z.mu.Unlock()
}

// homelabUp says the homelab may be tried now: it is configured, and not
// backing off after summaryDownAfter failures in a row (then it is tried
// again every retryEvery).
func (z *summarizer) homelabUp(now time.Time) bool {
	if z.homelab == nil {
		return false
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.fails < summaryDownAfter || now.Sub(z.lastTry) >= z.retryEvery
}

// summaryJob is one agent a summary is due for.
type summaryJob struct {
	a      herdr.AgentInfo
	cur    summaryCursor
	msgs   []transcript.Message
	newest time.Time
	// why is summaryDue's reason; newTokens about how much new text there is.
	why       string
	newTokens int
}

// summariesOnce is one pass: look at every agent, then make the summaries
// that are due.
func (s *Server) summariesOnce(ctx context.Context) {
	z := s.summaries
	z.mu.Lock()
	if z.busy {
		z.mu.Unlock()
		return
	}
	z.busy = true
	z.mu.Unlock()
	defer func() {
		z.mu.Lock()
		z.busy = false
		z.mu.Unlock()
		if err := z.store.save(); err != nil {
			log.Printf("summaries: save: %v", err)
		}
	}()
	now := z.now()
	z.store.prune(now)
	conf := s.summaryConf()
	if !conf.On {
		z.setState("off", "summaries are off (settings: summaries.on)")
		return
	}
	if z.store.dayIn(now) >= conf.DailyTokens {
		z.setState("capped", "the daily cap of "+strconv.FormatInt(conf.DailyTokens, 10)+" input tokens is reached: summaries resume at midnight")
		return
	}
	z.setState("running", "")
	z.mu.Lock()
	z.lastRun = now
	z.mu.Unlock()

	// Every agent is looked at side by side, each within lookTime, so a
	// peer that does not answer holds up no one else.
	agents := z.agents()
	jobs := make([]*summaryJob, len(agents))
	sem := make(chan struct{}, summaryLooks)
	var wg sync.WaitGroup
	for i, a := range agents {
		if a.ID == "" || !z.hostUp(a.Host) {
			continue
		}
		wg.Add(1)
		go func(i int, a herdr.AgentInfo) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			jobs[i] = s.summaryLook(ctx, a, now, conf)
		}(i, a)
	}
	wg.Wait()

	// The calls: the homelab's one at a time and Haiku's one at a time,
	// side by side.
	var queues = map[string][]*summaryJob{}
	for _, j := range jobs {
		if j == nil {
			continue
		}
		side, _ := s.summarySide(ctx, j.a)
		backend, _ := summaryRoute(side, conf.Personal, conf.Work, z.homelab != nil, z.homelabUp(now))
		if backend != "" {
			queues[backend] = append(queues[backend], j)
		}
	}
	var cw sync.WaitGroup
	for backend, q := range queues {
		cw.Add(1)
		go func(backend string, q []*summaryJob) {
			defer cw.Done()
			for _, j := range q {
				if ctx.Err() != nil {
					return
				}
				s.summaryCall(ctx, j, backend, conf)
			}
		}(backend, q)
	}
	cw.Wait()
}

// summaryLook reads one agent's newest messages, notes its status and says
// whether a summary is due (nil when not).
func (s *Server) summaryLook(ctx context.Context, a herdr.AgentInfo, now time.Time, conf summaryConf) *summaryJob {
	z := s.summaries
	j, due, err := s.summaryRead(ctx, a, now, conf)
	z.store.setCursor(a.ID, j.cur)
	if err != nil || !due {
		return nil
	}
	return j
}

// summaryRead reads one agent as a look does: its cursor as the look would
// keep it, its newest messages, and whether a summary is due (j.why says why,
// or why not). It keeps nothing: the look stores the cursor, the preview
// (summarypreview.go) does not.
func (s *Server) summaryRead(ctx context.Context, a herdr.AgentInfo, now time.Time, conf summaryConf) (j *summaryJob, due bool, err error) {
	z := s.summaries
	c := z.store.cursor(a.ID)
	j = &summaryJob{a: a}
	defer func() { j.cur = c }()
	working := a.Status == herdr.StatusWorking
	if c.Working && !working {
		c.Stopped = true
	}
	if working {
		c.Stopped = false
	}
	c.Working, c.LookedAt = working, now

	lctx, cancel := context.WithTimeout(ctx, z.lookTime)
	defer cancel()
	if j.msgs, err = z.fetch(lctx, a); err != nil {
		return j, false, err
	}
	if sess := summarySession(a); sess != c.Session {
		if c.Session != "" { // a cleared session: start afresh
			c.Seen, c.Prev = time.Time{}, nil
		}
		c.Session = sess
	}
	lines, tok := summaryNew(j.msgs, c.Seen, now)
	if len(lines) > 0 {
		j.newest = lines[len(lines)-1].At
	}
	j.newTokens = tok
	due, j.why = summaryDue(c, len(lines), tok, now, conf, z.failWait)
	return j, due, nil
}

// summarySession names an agent's session: its session file when known.
func summarySession(a herdr.AgentInfo) string {
	if s := a.AgentSession; s != nil {
		return s.Value
	}
	return ""
}

// summaryNew is the activity after seen (and within the activity window
// the model is shown), and roughly how many tokens of text it is.
func summaryNew(msgs []transcript.Message, seen, now time.Time) ([]summary.Line, int) {
	from := now.Add(-summary.Window)
	if !seen.IsZero() && !seen.Before(from) {
		from = seen.Add(time.Nanosecond)
	}
	lines := summary.Messages(msgs).Since(from)
	n := 0
	for _, l := range lines {
		n += len(l.From) + len(l.Text) + 16
	}
	return lines, n / 4
}

// summaryDue says whether a summary is due, and why: there is new text, the
// agent's last call did not fail recently, and the interval has passed, the
// agent has stopped since the last summary, or about the per-call cap of new
// text has built up at least the gap after the last summary. The reason is
// first, interval, stopped or grew, or when none is due: nothing (no new
// text), failed (waiting after a failed call) or early.
func summaryDue(c summaryCursor, newLines, newTokens int, now time.Time, conf summaryConf, failWait time.Duration) (bool, string) {
	if newLines == 0 {
		return false, "nothing"
	}
	if !c.FailedAt.IsZero() && now.Sub(c.FailedAt) < failWait {
		return false, "failed"
	}
	if c.LastAt.IsZero() {
		return true, "first"
	}
	since := now.Sub(c.LastAt)
	switch {
	case since >= conf.Every:
		return true, "interval"
	case c.Stopped:
		return true, "stopped"
	case newTokens >= conf.CallTokens && since >= conf.Gap:
		return true, "grew"
	}
	return false, "early"
}

// summarySide is the side of an agent's text now, from the labels now.
func (s *Server) summarySide(ctx context.Context, a herdr.AgentInfo) (Side, string) {
	l := s.labels.get()
	if l == nil {
		return summaryTrust(nil, "", "", "", "")
	}
	model := ""
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(state.AgentKey(&a)); ok {
			model = e.Model
		}
	}
	_, model = s.startModel(ctx, a.Host, a.Agent, model)
	return summaryTrust(l, a.Host, a.Agent, model, s.agentProject(a))
}

// summaryRole is the agent's role, as the prompt names it.
func (s *Server) summaryRole(a herdr.AgentInfo) (role, brief string) {
	if s.isCoordinator(a.ID, a.Name) {
		return "coordinator", ""
	}
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(state.AgentKey(&a)); ok {
			return "worker", e.Brief
		}
	}
	return "home", ""
}

// summaryRequest is what a call for j's agent sends, capped, and about how
// many input tokens it is. The loop and the preview both build it here.
func (s *Server) summaryRequest(j *summaryJob, conf summaryConf, now time.Time) (summary.Request, int) {
	role, brief := s.summaryRole(j.a)
	title, intent := summary.TaskOf(brief)
	req := summary.Request{Role: role, Working: j.a.Status == herdr.StatusWorking, Anchor: summary.Anchor(title, intent, j.msgs, now),
		Previous: j.cur.Prev, Activity: summary.Messages(j.msgs), Now: now}
	if !req.Working && j.a.StatusSince != nil {
		req.StoppedAt = *j.a.StatusSince
	}
	est := capSummaryInput(&req, conf.CallTokens)
	return req, est
}

// summaryCall makes one agent's summary on backend, if its side may still
// use it (the labels and the homelab's health are read again now).
func (s *Server) summaryCall(ctx context.Context, j *summaryJob, backend string, conf summaryConf) {
	z := s.summaries
	now := z.now()
	if z.store.dayIn(now) >= conf.DailyTokens {
		z.setState("capped", "the daily cap of "+strconv.FormatInt(conf.DailyTokens, 10)+" input tokens is reached: summaries resume at midnight")
		return
	}
	side, _ := s.summarySide(ctx, j.a)
	if b, _ := summaryRoute(side, conf.Personal, conf.Work, z.homelab != nil, z.homelabUp(now)); b != backend {
		return // the labels or the homelab changed meanwhile: the next look decides again
	}
	req, est := s.summaryRequest(j, conf, now)

	var b summary.Backend
	switch backend {
	case summaryHomelab:
		b = z.homelab
		z.mu.Lock()
		z.lastTry = now
		z.mu.Unlock()
	case summaryHaiku:
		b = z.haiku
		select {
		case z.haikuSlot <- struct{}{}:
			defer func() { <-z.haikuSlot }()
		case <-ctx.Done():
			return
		}
	}
	cctx, cancel := context.WithTimeout(ctx, summaryCallTime)
	sum, rep, err := summary.Summarise(cctx, b, req)
	cancel()

	in := rep.Tokens.In + rep.Tokens.CW + rep.Tokens.CR
	if in == 0 {
		in = int64(est)
	}
	z.store.addDayIn(now, in)
	model := summaryHomelab
	if backend == summaryHaiku {
		model = rep.Model
		if model == "" {
			model = summaryHaiku
		}
	}
	tok := rep.Tokens
	tok.Calls = 1
	s.recordHubCall(usagePurposeSummaries, s.agentProject(j.a), model, tok)

	c := z.store.cursor(j.a.ID)
	if err != nil {
		if backend == summaryHomelab {
			z.mu.Lock()
			if summaryUnreachable(err) {
				z.fails++
			} else {
				z.fails = 0 // it answered, if badly
			}
			z.mu.Unlock()
		}
		log.Printf("summaries: %s on %s: %v", j.a.ID, backend, err)
		c.FailedAt = now
		z.store.setCursor(j.a.ID, c)
		return
	}
	if backend == summaryHomelab {
		z.mu.Lock()
		z.fails = 0
		z.mu.Unlock()
	}
	z.store.add(summaryResult{Agent: j.a.ID, Session: sessionID(j.a), At: now, Doing: sum.Doing, Finished: sum.Finished, Flag: sum.Flag, Model: model, Side: side})
	c.LastAt, c.Seen, c.Stopped, c.FailedAt = now, j.newest, false, time.Time{}
	p := sum
	c.Prev = &p
	z.store.setCursor(j.a.ID, c)
}

// summaryUnreachable says err is the endpoint failing (no answer, a time-out,
// an HTTP error, persistent 429s) rather than an answer of the wrong shape.
func summaryUnreachable(err error) bool {
	for _, e := range []error{summary.ErrEmpty, summary.ErrReasoning, summary.ErrOversized, summary.ErrMalformed, summary.ErrFlag} {
		if errors.Is(err, e) {
			return false
		}
	}
	return true
}

// capSummaryInput keeps a request's input under about limit tokens, dropping
// the oldest activity first (the format is the summary package's own), and
// returns the estimate of what it sends.
func capSummaryInput(r *summary.Request, limit int) int {
	est := func() int { return (len(summary.Prompt) + len(r.UserText())) / 4 }
	n := est()
	if n <= limit || r.Activity == nil {
		return n
	}
	lines := r.Activity.Since(r.Now.Add(-summary.Window))
	for len(lines) > 0 && n > limit {
		lines = lines[max(1, len(lines)/8):]
		r.Activity = lineSource(lines)
		n = est()
	}
	return n
}

// lineSource is activity already read, as a Source.
type lineSource []summary.Line

func (ls lineSource) Since(t time.Time) []summary.Line {
	var out []summary.Line
	for _, l := range ls {
		if !l.At.Before(t) {
			out = append(out, l)
		}
	}
	return out
}

// summaryFetch reads an agent's newest messages as the hub: a local one's
// session file, a peer's through its transcript route. The hub's own record
// of what it typed marks each user message's origin, as for the app.
func (s *Server) summaryFetch(ctx context.Context, a herdr.AgentInfo) ([]transcript.Message, error) {
	var t *transcript.Transcript
	if a.Host == "" || a.Host == s.fleet.LocalName() {
		s.syncOpencode(ctx, a, false)
		s.syncGoose(ctx, a, false)
		s.driverFor(&a).Sync(ctx, a)
		path, err := transcript.SessionPath(a, s.localAgents())
		if err != nil {
			return nil, err
		}
		if t, err = transcript.Read(path, summaryFetchLimit, 0); err != nil {
			return nil, err
		}
	} else {
		var err error
		if t, err = s.fleet.AgentTranscript(ctx, a.Host, a.PaneID, summaryFetchLimit); err != nil {
			return nil, err
		}
	}
	if s.typed != nil {
		s.typed.markOrigins(a.ID, t)
	}
	return t.Messages, nil
}

// ---- GET /api/summaries ----

// summariesStatus says whether summaries are being made, and why not.
type summariesStatus struct {
	On    bool   `json:"on"`
	State string `json:"state"` // off, running or capped
	Why   string `json:"why,omitempty"`
	// DayIn is today's input tokens, against DailyTokens.
	DayIn       int64      `json:"day_in"`
	DailyTokens int64      `json:"daily_tokens"`
	LastRun     *time.Time `json:"last_run,omitempty"`
	Homelab     struct {
		Configured bool       `json:"configured"`
		Problem    string     `json:"problem,omitempty"`
		Failures   int        `json:"failures"`
		Down       bool       `json:"down"`
		NextTry    *time.Time `json:"next_try,omitempty"`
	} `json:"homelab"`
}

func (s *Server) summariesStatus() summariesStatus {
	z := s.summaries
	conf := s.summaryConf()
	now := z.now()
	st := summariesStatus{On: conf.On, DayIn: z.store.dayIn(now), DailyTokens: conf.DailyTokens}
	z.mu.Lock()
	st.State, st.Why = z.state, z.why
	if !z.lastRun.IsZero() {
		t := z.lastRun
		st.LastRun = &t
	}
	st.Homelab.Configured, st.Homelab.Problem, st.Homelab.Failures = z.homelab != nil, z.homelabErr, z.fails
	if z.homelab != nil && z.fails >= summaryDownAfter {
		st.Homelab.Down = true
		t := z.lastTry.Add(z.retryEvery)
		st.Homelab.NextTry = &t
	}
	z.mu.Unlock()
	switch {
	case !conf.On:
		st.State, st.Why = "off", "summaries are off (settings: summaries.on)"
	case st.DayIn >= conf.DailyTokens:
		st.State, st.Why = "capped", "the daily cap of "+strconv.FormatInt(conf.DailyTokens, 10)+" input tokens is reached: summaries resume at midnight"
	case st.State == "" || st.State == "off":
		st.State = "running"
	}
	return st
}

// summaryAgentParam is the request's ?agent=HOST/PANE.
func summaryAgentParam(r *http.Request) string {
	agent := strings.TrimSpace(r.URL.Query().Get("agent"))
	if a, err := url.PathUnescape(agent); err == nil {
		agent = a
	}
	return agent
}

// handleSummaries is GET /api/summaries: the summaries of the last 24 hours,
// newest first (?agent=HOST/PANE for one agent's), and the loop's status.
// The user's alone: the policy table refuses every agent role.
func (s *Server) handleSummaries(w http.ResponseWriter, r *http.Request) {
	if s.summaries == nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "summaries_off", "message": "summaries are made on the hub only"})
		return
	}
	writeJSON(w, map[string]any{"summaries": s.summaries.store.results(s.summaries.now(), summaryAgentParam(r)), "status": s.summariesStatus()})
}
