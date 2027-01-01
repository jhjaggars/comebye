package held

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The labels of a held agent's spec (holder.Spec.Labels).
const (
	LabelDriver  = "driver"  // Proto.Label: whose the spec is
	LabelName    = "name"    // the agent's name
	LabelSession = "session" // the program's session id
)

// Tracked is one agent the driver follows, guarded by Driver.Mu.
type Tracked struct {
	Spec    holder.Spec
	Sess    Session
	cancel  context.CancelFunc
	wait    *agent.RestartWait // a restart that waits for it (SetWaiting)
	Refused string             // why comebye stopped it (claude: an API key where the subscription is expected)
	claimed map[string]bool    // request ids whose answer is being sent (requests.go)
	asks    string             // the request ids last written to the asks file
	msgs    []byte             // what was last written of its messages (kept.go)
	msgsAge int64              // the bytes of its journal since then
	Replay  bool               // the journal is being read from its start
}

// Changed tells OnChange.
func (d *Driver) Changed() {
	if d.OnChange != nil {
		d.OnChange()
	}
}

// Name is the driver's name, its specs' label.
func (d *Driver) Name() string { return d.P.Label() }

// Owns is true for an agent this driver started (its holder spec is the
// driver's).
func (d *Driver) Owns(a agent.AgentInfo) bool {
	if !holder.ValidID(a.PaneID) {
		return false
	}
	d.Mu.Lock()
	defer d.Mu.Unlock()
	_, ok := d.Agents[a.PaneID]
	return ok
}

// HasScreen is false: a streamed agent draws nothing.
func (d *Driver) HasScreen() bool { return false }

// Run keeps the driver's view of its agents: every Poll it reads the
// holders directory for its specs, and follows each agent's journal. It
// returns when ctx ends.
func (d *Driver) Run(ctx context.Context) {
	every := d.Poll
	if every <= 0 {
		every = time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		d.scan(ctx)
		select {
		case <-ctx.Done():
			d.Mu.Lock()
			for _, a := range d.Agents {
				a.cancel()
			}
			d.Mu.Unlock()
			return
		case <-t.C:
		}
	}
}

// Scan reads the holders directory once (Run does it every Poll).
func (d *Driver) Scan(ctx context.Context) { d.scan(ctx) }

func (d *Driver) scan(ctx context.Context) {
	ids, _ := holder.IDs(d.Dir)
	seen := map[string]bool{}
	gone := false
	for _, id := range ids {
		d.specMu.Lock() // an edit (editSpec) between the read and t.Spec would be lost there
		s, err := holder.ReadSpec(d.Dir, id)
		if err != nil || s.Labels[LabelDriver] != d.P.Label() || s.State == holder.StateStopped || s.State == holder.StateParked {
			d.specMu.Unlock()
			continue
		}
		seen[id] = true
		d.Mu.Lock()
		if d.Agents == nil {
			d.Agents = map[string]*Tracked{}
		}
		t, ok := d.Agents[id]
		fctx := ctx
		if !ok {
			var cancel context.CancelFunc
			fctx, cancel = context.WithCancel(ctx)
			t = &Tracked{Spec: s, Sess: NewSession(d.P), cancel: cancel}
			t.Sess.OnUnknown = func(key, line string) {
				d.Log("%s: an unknown message (%s), passed over: %.300s", id, key, line)
			}
			t.wait = d.waits[id]
			d.Agents[id] = t
		} else {
			if t.Spec.Labels[LabelSession] != s.Labels[LabelSession] {
				gone = true // a terminal's /clear or /resume: it has another session
			}
			if len(t.Spec.Argv) > 0 && len(s.Argv) > 0 && t.Spec.Argv[0] != s.Argv[0] {
				gone = true // moved to another copy: it has another version
			}
			t.Spec = s
		}
		gone = t.Sess.expire(time.Now()) || gone
		d.Mu.Unlock()
		d.specMu.Unlock()
		if !ok {
			// What it did so far first, so that no reader sees it without the
			// requests it waits on.
			d.replay(id)
			go d.follow(fctx, id)
			gone = true // a new one: the list changed
		}
	}
	d.Mu.Lock()
	for id, t := range d.Agents {
		if !seen[id] {
			t.cancel()
			delete(d.Agents, id)
			gone = true
		}
	}
	d.Mu.Unlock()
	if gone {
		d.Changed()
	}
}

// follow reads id's journal for as long as ctx lasts: from its holder while
// one runs, else from the file.
func (d *Driver) follow(ctx context.Context, id string) {
	var gone time.Time // since when it has no holder
	for ctx.Err() == nil {
		after := d.Seq(id)
		c, err := holder.Dial(d.Dir, id, 2*time.Second)
		if err == nil {
			gone = time.Time{}
			stop := context.AfterFunc(ctx, func() { c.Close() })
			// The read ends when the holder ends or lets this reader go:
			// either way, read on from where it got to.
			_ = c.Read(after, true, func(a holder.Answer) error {
				d.Apply(id, a)
				return ctx.Err()
			})
			stop()
			c.Close()
		} else if evs, _, _, jerr := holder.ReadJournal(holder.JournalPath(d.Dir, id), after); jerr == nil {
			for _, e := range evs {
				d.Apply(id, holder.Answer{Ev: &e})
			}
			switch {
			case len(evs) > 0 || holder.Held(d.Dir, id):
				gone = time.Time{}
			case gone.IsZero():
				gone = time.Now()
			case time.Since(gone) > lostAfter:
				d.setLost(id)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// lostAfter is how long an agent may have no holder before one in the middle
// of a turn shows as cut off: the holders' service starts another within a
// second or two, when it runs.
const lostAfter = 5 * time.Second

func (d *Driver) setLost(id string) {
	d.Mu.Lock()
	t := d.Agents[id]
	was := t == nil || t.Sess.Lost
	if t != nil {
		t.Sess.Lost = true
	}
	d.Mu.Unlock()
	if !was {
		d.Changed()
	}
}

// Seq is the newest journal event of id that was read.
func (d *Driver) Seq(id string) uint64 {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	if t := d.Agents[id]; t != nil {
		return t.Sess.Seq
	}
	return 0
}

// view is what the list shows of a session: a change of it is a change.
type view struct {
	status  agent.AgentStatus
	note    string
	pending string
	bg      int
	taken   int
	session string
	takenBy bool // a terminal has it
	cut     uint64
}

func (d *Driver) view(t *Tracked) view {
	v := view{t.Sess.Status(), d.note(t), strings.Join(t.Sess.RequestIDs(), " "), len(t.Sess.Background), t.Sess.Took, t.Sess.SessionID, t.Sess.Taken, 0}
	if t.Sess.Cut != nil {
		v.cut = t.Sess.Cut.ID
	}
	return v
}

// waiting is the restart that waits for the agent, with what it waits for
// as it is now.
func (t *Tracked) waiting() *agent.RestartWait {
	if t.wait == nil {
		return nil
	}
	w := *t.wait
	if doing := t.Sess.Doing(); w.Failed == "" && len(doing) > 0 {
		w.For, w.Loses = doing[0], doing
	}
	return &w
}

// SetWaiting shows (or, with nil, stops showing) a restart that waits for id.
func (d *Driver) SetWaiting(id string, w *agent.RestartWait) {
	d.Mu.Lock()
	if d.waits == nil {
		d.waits = map[string]*agent.RestartWait{}
	}
	if w == nil {
		delete(d.waits, id)
	} else {
		d.waits[id] = w
	}
	if t := d.Agents[id]; t != nil {
		t.wait = w
	}
	d.Mu.Unlock()
	d.Changed()
}

func (d *Driver) note(t *Tracked) string {
	if t.Refused != "" {
		return t.Refused
	}
	return t.Sess.Note()
}

func (d *Driver) Apply(id string, a holder.Answer) {
	d.Mu.Lock()
	t := d.Agents[id]
	if t == nil {
		d.Mu.Unlock()
		return
	}
	before := d.view(t)
	size := 0
	if a.Gap != nil {
		if t.Sess.Gap(); t.Sess.Seq > 0 {
			t.Sess.missed()
		}
		t.Sess.restore(d.readAsks(id), a.Gap.To)
		if a.Gap.To > t.Sess.Seq {
			t.Sess.Seq = a.Gap.To
		}
	} else if a.Ev != nil {
		t.Sess.Apply(*a.Ev)
		size = len(a.Ev.Data)
	}
	after := d.view(t)
	resume := len(t.Spec.Resume) == 0 && t.Spec.State == holder.StateRun && t.Sess.SessionID != ""
	quiet := t.Replay // scan says it changed once it is read
	d.saveAsks(id, t)
	d.saveMsgs(id, t, size)
	d.Mu.Unlock()
	if resume {
		d.setResume(id)
	}
	if !quiet && d.Applied != nil {
		d.Applied(id)
	}
	if before != after && !quiet {
		d.Changed()
	}
}

// setResume makes the spec resume the agent's session when the agent comes
// back (after a reboot): only once the session exists, since one never
// written cannot be resumed.
func (d *Driver) setResume(id string) {
	if err := d.EditSpec(id, func(cur *holder.Spec) bool {
		if cur.State != holder.StateRun || len(cur.Resume) > 0 {
			return false
		}
		cur.Resume = d.P.Resume(*cur)
		return len(cur.Resume) > 0
	}); err != nil {
		d.Log("%s: spec: %v", id, err)
	}
}

// List is every agent the driver runs (stopped ones are gone).
func (d *Driver) List(context.Context) ([]agent.AgentInfo, error) {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	out := make([]agent.AgentInfo, 0, len(d.Agents))
	for id, t := range d.Agents {
		out = append(out, d.Info(t, id))
	}
	slices.SortFunc(out, func(a, b agent.AgentInfo) int { return strings.Compare(a.PaneID, b.PaneID) })
	return out, nil
}

// Info is the agent id as the list has it. The caller holds Mu.
func (d *Driver) Info(t *Tracked, id string) agent.AgentInfo {
	s := &t.Sess
	a := agent.AgentInfo{
		Name: t.Spec.Labels[LabelName], PaneID: id, Agent: d.P.Kind(),
		Status: s.Status(), CWD: t.Spec.Dir, InteractiveReady: s.Running,
		StateLabels: map[string]string{"runtime": Runtime},
		StatusNote:  d.note(t),
		Background:  slices.Clone(s.Background),
		Requests:    s.RequestIDs(),
	}
	d.P.Info(t.Spec, s, &a)
	if s.Taken {
		a.Taken = &agent.Taken{Since: s.TakenAt}
	}
	a.Restart = t.waiting()
	if s.CutOff() {
		if a.Cut = s.Cut; a.Cut == nil || s.Busy() {
			a.Cut = &agent.Cut{Kind: agent.CutHolder, Why: whyHolderLost, At: s.LastActive}
		} else {
			c := *s.Cut
			a.Cut = &c
		}
	}
	if t.Refused != "" {
		a.Status, a.Cut = agent.StatusDone, nil
	}
	if !s.LastActive.IsZero() {
		la := s.LastActive
		a.LastActive = &la
	}
	if s.Model != "" {
		a.StateLabels["model"] = s.Model
	}
	return a
}

// Lookup finds an agent by its id or its name.
func (d *Driver) Lookup(target string) (string, *Tracked) {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	if t, ok := d.Agents[target]; ok {
		return target, t
	}
	for id, t := range d.Agents {
		if t.Spec.Labels[LabelName] == target && target != "" {
			return id, t
		}
	}
	return "", nil
}

func (d *Driver) Get(ctx context.Context, target string) (agent.AgentInfo, error) {
	id, t := d.Lookup(target)
	if t == nil {
		return agent.AgentInfo{}, driver.ErrNotFound(target)
	}
	d.Mu.Lock()
	defer d.Mu.Unlock()
	return d.Info(t, id), nil
}

// waitSeen waits a little for the follower to have read the agent's start
// and the journal's event seq (what was just sent), so what the caller
// reads next is the agent's true status.
func (d *Driver) waitSeen(ctx context.Context, id string, seq uint64) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		d.Mu.Lock()
		t := d.Agents[id]
		ok := t == nil || (t.Sess.Running || t.Sess.Ended != "") && t.Sess.Seq >= seq
		d.Mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// send writes one line to id's program; seq is its journal event's number.
func (d *Driver) send(id, line string) (uint64, error) {
	defer d.lockSend(id)()
	if d.IsTaken(id) {
		return 0, ErrTaken(id, "it is answered and stopped")
	}
	c, err := holder.Dial(d.Dir, id, 5*time.Second)
	if err != nil {
		return 0, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s's holder does not answer: %v", id, err)
	}
	defer c.Close()
	return WriteLine(c, id, line)
}

// lockSend takes id's write lock; the answer releases it.
func (d *Driver) lockSend(id string) func() {
	mu, _ := d.sendMu.LoadOrStore(id, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// WriteLine writes one line to the program of id; seq is its journal event's
// number.
func WriteLine(c *holder.Conn, id, line string) (uint64, error) {
	seq, err := c.SendLine(line)
	if err != nil {
		if errors.Is(err, holder.ErrUnsupported) {
			return 0, driver.Errorf(http.StatusConflict, "holder_too_old", "%s's holder is too old to take a line this long", id)
		}
		return 0, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s did not take it: %v", id, err)
	}
	return seq, nil
}

// Guard refuses a prompt while the agent waits on an answer: it would sit in
// its queue behind the question, unread.
func (d *Driver) Guard(_ context.Context, a agent.AgentInfo, _ *transcript.Ask, _ bool) error {
	if _, t := d.Lookup(a.PaneID); t != nil {
		d.Mu.Lock()
		blocked := len(t.Sess.Pending) > 0
		d.Mu.Unlock()
		if blocked {
			return driver.ErrDialogOpen
		}
	}
	return nil
}

// Prompt sends text as the user's message, under an id of its own. Sent while
// a turn runs, the agent takes it when the program comes to it. With a wait
// it returns once the agent has settled (or the timeout passed, 10 minutes by
// default).
func (d *Driver) Prompt(ctx context.Context, target, text string, opts driver.PromptOptions) (agent.AgentInfo, error) {
	id, t := d.Lookup(target)
	if t == nil {
		return agent.AgentInfo{}, driver.ErrNotFound(target)
	}
	d.Mu.Lock()
	blocked, running, taken := len(t.Sess.Pending) > 0, t.Sess.Running, t.Sess.Taken
	err := d.P.Refuse(&t.Sess, text)
	if err == nil && running {
		err = d.P.Hold(&t.Sess, text)
	}
	d.Mu.Unlock()
	switch {
	case taken:
		return agent.AgentInfo{}, ErrTaken(target, "it is written to")
	case blocked:
		return agent.AgentInfo{}, driver.ErrDialogOpen
	case !running:
		return agent.AgentInfo{}, driver.Errorf(http.StatusConflict, "agent_not_running", "%s is not running", target)
	case err != nil:
		return agent.AgentInfo{}, err
	}
	seq, err := d.send(id, d.P.Message(NewMessageID(), text))
	if err != nil {
		return agent.AgentInfo{}, err
	}
	d.waitSeen(ctx, id, seq)
	return d.Settle(ctx, id, opts)
}

// Settle is the agent named by target, with a wait once it has settled (or
// the timeout passed, 10 minutes by default).
func (d *Driver) Settle(ctx context.Context, id string, opts driver.PromptOptions) (agent.AgentInfo, error) {
	if opts.Wait {
		timeout := 10 * time.Minute
		if opts.TimeoutMs > 0 {
			timeout = time.Duration(opts.TimeoutMs) * time.Millisecond
		}
		until := opts.Until
		if len(until) == 0 {
			until = []agent.AgentStatus{agent.StatusIdle, agent.StatusBlocked, agent.StatusDone}
		}
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			a, err := d.Get(ctx, id)
			if err != nil || slices.Contains(until, a.Status) {
				break
			}
			Sleep(ctx, 100*time.Millisecond)
		}
	}
	return d.Get(ctx, id)
}

// Sleep waits for dur or the end of ctx.
func Sleep(ctx context.Context, dur time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(dur):
	}
}

func (d *Driver) StopTurn(id string) error {
	d.Mu.Lock()
	var lines []string
	if t := d.Agents[id]; t != nil {
		lines = d.P.Stop(&t.Sess)
	}
	d.Mu.Unlock()
	for _, line := range lines {
		seq, err := d.send(id, line)
		if err != nil {
			return err
		}
		d.waitSeen(context.Background(), id, seq)
	}
	return nil
}

// Interrupt stops the agent's turn (Proto.Stop): it ends the turn and waits
// for the next message.
func (d *Driver) Interrupt(_ context.Context, a agent.AgentInfo) error {
	id, t := d.Lookup(a.PaneID)
	if t == nil {
		return driver.ErrNotFound(a.PaneID)
	}
	return d.StopTurn(id)
}

// Keys maps Escape and Ctrl+C to Interrupt and refuses the rest: there is
// no keyboard.
func (d *Driver) Keys(ctx context.Context, target string, keys []string) error {
	_, t := d.Lookup(target)
	if t == nil {
		return driver.ErrNotFound(target)
	}
	for _, k := range keys {
		switch strings.ToLower(k) {
		case "esc", "ctrl+c":
			a, err := d.Get(ctx, target)
			if err != nil {
				return err
			}
			return d.Interrupt(ctx, a)
		}
	}
	return driver.Errorf(http.StatusBadRequest, "bad_key", "a streamed agent takes no keys but Escape or Ctrl+C (stop)")
}

// Type is refused: a streamed agent has no screen to type into.
func (d *Driver) Type(context.Context, agent.AgentInfo, string) error {
	return driver.Errorf(http.StatusConflict, "no_screen", "a streamed agent has no screen to type into")
}

// Read is the "screen" of an agent that has none: its newest conversation
// as text.
func (d *Driver) Read(_ context.Context, a agent.AgentInfo, req driver.ReadRequest) (driver.ReadResult, error) {
	_, t := d.Lookup(a.PaneID)
	if t == nil {
		return driver.ReadResult{}, driver.ErrNotFound(a.PaneID)
	}
	n := req.Lines
	if req.Source == "visible" || n <= 0 {
		n = 40
	}
	d.Mu.Lock()
	text := t.Sess.Text(n)
	d.Mu.Unlock()
	return driver.ReadResult{Text: text, Format: "text", Source: "stream"}, nil
}

// Sync has nothing to do: the program writes its own session file.
func (d *Driver) Sync(context.Context, agent.AgentInfo) {}

// Stop ends the agent for good: its holder stops the program, and its spec says
// stopped, so nothing starts it again.
func (d *Driver) Stop(_ context.Context, a agent.AgentInfo) error {
	id, t := d.Lookup(a.PaneID)
	if t == nil {
		return driver.ErrNotFound(a.PaneID)
	}
	if c, err := holder.Dial(d.Dir, id, 2*time.Second); err == nil {
		err = c.Stop()
		c.Close()
		if err != nil {
			return driver.Errorf(http.StatusBadGateway, "holder", "%v", err)
		}
	} else {
		s, err := holder.ReadSpec(d.Dir, id)
		if err != nil {
			return driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
		}
		s.State = holder.StateStopped
		if err := holder.WriteSpec(d.Dir, s); err != nil {
			return driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
		}
	}
	d.scan(context.Background())
	return nil
}

// Session is a copy of id's session (tests, the server's holds).
func (d *Driver) Session(id string) (Session, bool) {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	t, ok := d.Agents[id]
	if !ok {
		return Session{}, false
	}
	s := t.Sess
	s.Pending = slices.Clone(s.Pending)
	s.Background = slices.Clone(s.Background)
	s.Lines, s.Msgs = nil, nil
	return s, true
}

// Started waits up to timeout for the holder of the agent whose spec was just
// written, and where it is to go on with a session (resumed), for its program
// to answer. An agent that did not come up so is stopped for good.
func (d *Driver) Started(ctx context.Context, s holder.Spec, timeout time.Duration, resumed bool) error {
	id := s.ID
	d.scan(context.Background())
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		if c, err := holder.Dial(d.Dir, id, time.Second); err == nil {
			c.Close()
			break
		}
		if cur, ok := d.Session(id); ok && cur.StartSeq > 0 && cur.Ended != "" {
			break // it ended already: a session that does not resume (Up says so)
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			if resumed {
				d.Forget(id) // it must not start later, beside the one that goes on
			}
			return driver.Errorf(http.StatusGatewayTimeout, "holder_not_started",
				"no holder answered for %s in %s (see %s.log in %s)", id, timeout, id, d.Dir)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if resumed {
		if err := d.Up(ctx, id, 0); err != nil {
			d.Forget(id)
			return err
		}
	}
	return nil
}

// First sends the first message, if any, and answers the agent that was just
// started.
func (d *Driver) First(ctx context.Context, s holder.Spec, prompt string) (agent.AgentInfo, error) {
	var seq uint64
	if prompt != "" {
		var err error
		if seq, err = d.send(s.ID, d.P.Message(NewMessageID(), prompt)); err != nil {
			return agent.AgentInfo{}, err
		}
	}
	d.waitSeen(ctx, s.ID, seq)
	d.Changed()
	d.Mu.Lock()
	defer d.Mu.Unlock()
	if t := d.Agents[s.ID]; t != nil {
		return d.Info(t, s.ID), nil
	}
	// Already gone (comebye stopped it at once): it started all the same.
	return agent.AgentInfo{Name: s.Labels[LabelName], PaneID: s.ID, Agent: d.P.Kind(), Status: agent.StatusDone, CWD: s.Dir}, nil
}

// CheckStart refuses a start that no program of this kind could be given: no
// holders' service, no directory, a name that is taken.
func (d *Driver) CheckStart(req driver.StartRequest) error {
	if !holder.DaemonRunning(d.Dir) {
		return ErrNoHolders
	}
	if req.Dir == "" {
		return driver.Errorf(http.StatusBadRequest, "bad_dir", "a streamed agent needs a working directory")
	}
	if req.Name != "" {
		if _, t := d.Lookup(req.Name); t != nil {
			return driver.Errorf(http.StatusConflict, "agent_name_taken", "an agent named %s is already running", req.Name)
		}
	}
	if req.ID != "" && !holder.ValidID(req.ID) {
		return driver.Errorf(http.StatusBadRequest, "bad_agent_id", "%q is not a held agent's id", req.ID)
	}
	return nil
}

// ErrNoHolders: nothing would start the agent.
var ErrNoHolders = driver.Errorf(http.StatusServiceUnavailable, "holders_not_running",
	"the holders' service is not running on this host (systemctl --user start comebye-agents)")
