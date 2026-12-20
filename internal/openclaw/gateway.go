package openclaw

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
)

// Config lists the gateways a comebye host connects to. It lives in a JSON
// file (-openclaw-config); tokens stay in files of their own.
type Config struct {
	Gateways []GatewayConfig `json:"gateways"`
	// DeviceKey is the device key file, if not <state dir>/openclaw/device.key.
	// A gateway shows a run's approvals to, and lets it be stopped by, the
	// device that started it, so the key must outlive a restart.
	DeviceKey string `json:"device_key,omitempty"`
}

// GatewayConfig is one gateway.
type GatewayConfig struct {
	// Name names the gateway in agent names and ids: a lowercase label.
	Name string `json:"name"`
	// URL is the gateway's WebSocket, ws://host:18789 or wss://...
	URL string `json:"url"`
	// TokenFile holds the gateway's shared token (gateway.auth.token),
	// mode 0600.
	TokenFile string `json:"token_file"`
	// RecentHours is how long a session stays listed after it was last
	// active (default 24).
	RecentHours int `json:"recent_hours,omitempty"`
}

var gatewayNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}$`)

func validGatewayName(s string) bool { return gatewayNameRE.MatchString(s) }

// LoadConfig reads and checks a config file.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, g := range c.Gateways {
		if !validGatewayName(g.Name) {
			return nil, fmt.Errorf("%s: gateway name %q must be a lowercase label of up to 16 characters", path, g.Name)
		}
		if seen[g.Name] {
			return nil, fmt.Errorf("%s: gateway %q is listed twice", path, g.Name)
		}
		seen[g.Name] = true
		if !strings.HasPrefix(g.URL, "ws://") && !strings.HasPrefix(g.URL, "wss://") {
			return nil, fmt.Errorf("%s: gateway %q: url must start with ws:// or wss://", path, g.Name)
		}
	}
	return &c, nil
}

// ReadToken reads a token file, refusing one others can read.
func ReadToken(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s: token file must not be readable by others (chmod 600)", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// row is a session as the gateway lists it, kept as the merged JSON object
// so event deltas (only the fields that changed) apply field by field.
type row map[string]json.RawMessage

func (r row) str(k string) string {
	var s string
	json.Unmarshal(r[k], &s)
	return s
}

func (r row) num(k string) float64 {
	var f float64
	json.Unmarshal(r[k], &f)
	return f
}

func (r row) flag(k string) bool {
	var b bool
	json.Unmarshal(r[k], &b)
	return b
}

// Gateway mirrors one OpenClaw gateway's sessions as comebye agents.
type Gateway struct {
	Name   string
	Client *Client
	Mirror *Mirror
	// Recent is how long an idle session stays listed (default 24h).
	Recent time.Duration
	// OnChange is called (not blocking) whenever the agent list may differ.
	OnChange func()
	// KeepFile records the sessions comebye started, which stay listed.
	KeepFile string
	// Now is the clock (tests).
	Now func() time.Time

	mu        sync.Mutex
	rows      map[string]row
	connected bool
	problem   string
	server    string
	waiting   map[string]string // session key -> what it waits for
	// waiting is made from the last good answer of each of waitingCalls.
	// Refreshes are numbered as they start (waitingSeq).
	waitingSeq uint64
	answers    [len(waitingCalls)]waitingAnswer
	keep       map[string]bool
	// listing: a relist is running. listAgain: another was asked for since
	// it started. meanwhile: what events said since then, by session key.
	listing   bool
	listAgain bool
	meanwhile map[string]*change
}

// waitingCalls are the calls that list what sessions wait for. A session in
// several waits for the first.
var waitingCalls = [...]struct{ method, what string }{
	{"exec.approval.list", "a command approval"},
	{"plugin.approval.list", "an approval"},
	{"question.list", "an answer to a question"},
}

// waitingAnswer is what one of waitingCalls answered.
type waitingAnswer struct {
	from uint64   // the refresh that asked
	keys []string // the sessions that wait
}

// change is what events said of a session while a relist ran.
type change struct {
	fields row
	isNew  bool // the session was not listed before
}

func (g *Gateway) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *Gateway) changed() {
	if g.OnChange != nil {
		g.OnChange()
	}
}

// Start wires the client's callbacks and runs it until ctx ends.
func (g *Gateway) Start(ctx context.Context) {
	g.mu.Lock()
	if g.rows == nil {
		g.rows = map[string]row{}
	}
	g.waiting = map[string]string{}
	g.keep = g.loadKeep()
	g.mu.Unlock()
	g.Client.OnEvent = g.onEvent
	g.Client.OnState = func(p string) {
		g.mu.Lock()
		g.problem = p
		g.connected = p == ""
		g.mu.Unlock()
		g.changed()
	}
	g.Client.OnConnect = func(cctx context.Context, h Hello) {
		g.mu.Lock()
		g.server = h.Server.Version
		g.mu.Unlock()
		sctx, cancel := context.WithTimeout(cctx, 30*time.Second)
		if _, err := g.Client.Call(sctx, "sessions.subscribe", map[string]any{}); err != nil {
			log.Printf("openclaw %s: sessions.subscribe: %v", g.Name, err)
		}
		cancel()
		g.relist()
		g.refreshWaiting(cctx)
		// The safety net: events can be missed across a slow reconnect.
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-cctx.Done():
				return
			case <-t.C:
				g.relist()
				g.refreshWaiting(cctx)
			}
		}
	}
	g.Client.Run(ctx)
}

// relist reads the session index and replaces the rows. One runs at a time:
// one asked for meanwhile runs after it, as the running one may have read the
// index before whatever the other is for. That can outlast the connection the
// running one began on, so it takes no context of the caller's; a call ends
// with its connection anyway.
func (g *Gateway) relist() {
	g.mu.Lock()
	if g.listing {
		g.listAgain = true
		g.mu.Unlock()
		return
	}
	g.listing = true
	g.meanwhile = map[string]*change{}
	g.mu.Unlock()

	rows, err := g.listSessions()

	g.mu.Lock()
	if err == nil {
		// Events that came since are newer than the list, or say the same.
		for key, c := range g.meanwhile {
			if rows[key] == nil && !c.isNew {
				continue // listed before and not now: it is gone
			}
			rows[key] = rows[key].with(key, c.fields)
		}
		g.rows = rows
	}
	again := g.listAgain
	g.listing, g.listAgain, g.meanwhile = false, false, nil
	g.mu.Unlock()
	if err != nil {
		log.Printf("openclaw %s: sessions.list: %v", g.Name, err)
	} else {
		g.changed()
	}
	if again {
		go g.relist()
	}
}

// listSessions reads the session index.
func (g *Gateway) listSessions() (map[string]row, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, err := g.Client.Call(ctx, "sessions.list", map[string]any{"limit": 500, "includeDerivedTitles": true})
	if err != nil {
		return nil, err
	}
	var res struct {
		Sessions []row `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	rows := map[string]row{}
	for _, r := range res.Sessions {
		if k := r.str("key"); k != "" {
			rows[k] = r
		}
	}
	return rows, nil
}

// with returns a new row for key: r with fields over it. Rows are read
// outside the lock (a sync holds one while it fetches), so a listed row is
// never written to.
func (r row) with(key string, fields row) row {
	n := row{"key": json.RawMessage(fmt.Sprintf("%q", key))}
	for k, v := range r {
		n[k] = v
	}
	for k, v := range fields {
		n[k] = v
	}
	return n
}

// update sets fields of a session's row, and keeps them for a relist that is
// running, whose answer may be older. g.mu is held.
func (g *Gateway) update(key string, fields row) {
	old := g.rows[key]
	g.rows[key] = old.with(key, fields)
	if !g.listing {
		return
	}
	c := g.meanwhile[key]
	if c == nil {
		c = &change{isNew: old == nil}
		g.meanwhile[key] = c
	}
	c.fields = c.fields.with(key, fields)
}

// refreshWaiting reads the pending approvals and questions: a session with
// one is blocked on the user. Refreshes can overlap (on connect, on events,
// after an answer), and the gateway may answer them in any order: one that
// ends after a later-started one has stored its answer is dropped, as what it
// read may be older. Nothing is lost by that: a change the later one missed
// comes with an event, which starts another. This goes for each call by
// itself, and one that failed (a timeout, a lost connection) has no answer:
// the last good one stays.
func (g *Gateway) refreshWaiting(ctx context.Context) {
	g.mu.Lock()
	g.waitingSeq++
	seq := g.waitingSeq
	g.mu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var keys [len(waitingCalls)][]string
	var failed [len(waitingCalls)]bool
	for i, c := range waitingCalls {
		raw, err := g.Client.Call(wctx, c.method, map[string]any{})
		switch {
		case err == nil:
			keys[i] = pendingSessionKeys(raw)
		case !notServed(err):
			failed[i] = true
			log.Printf("openclaw %s: %s: %v", g.Name, c.method, err)
		}
	}
	g.mu.Lock()
	waiting := map[string]string{}
	for i, c := range waitingCalls {
		if !failed[i] && seq > g.answers[i].from {
			g.answers[i] = waitingAnswer{from: seq, keys: keys[i]}
		}
		for _, key := range g.answers[i].keys {
			if _, ok := waiting[key]; !ok {
				waiting[key] = c.what
			}
		}
	}
	same := maps.Equal(waiting, g.waiting)
	g.waiting = waiting
	g.mu.Unlock()
	if !same {
		g.changed()
	}
}

// notServed says whether err is the gateway refusing a list call as such: an
// older gateway without the method, or a scope this device lacks. Nothing
// waits there as far as comebye can tell, and a kept answer would never clear.
func notServed(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == "INVALID_REQUEST"
}

// pendingSessionKeys finds the session of every pending item in an
// approval or question list response.
func pendingSessionKeys(raw json.RawMessage) []string {
	var keys []string
	for _, it := range listItems(raw) {
		var a approvalItem
		if json.Unmarshal(it, &a) != nil || (a.Status != "" && a.Status != "pending") {
			continue
		}
		if k := a.sessionKey(); k != "" {
			keys = append(keys, k)
		}
	}
	return keys
}

func (g *Gateway) onEvent(e Event) {
	switch e.Name {
	case "sessions.changed":
		var d row
		if json.Unmarshal(e.Payload, &d) != nil {
			return
		}
		key := d.str("sessionKey")
		if key == "" {
			key = d.str("key")
		}
		if key == "" {
			return
		}
		g.mu.Lock()
		fields := row{}
		for k, v := range d {
			if k == "sessionKey" || k == "reason" || k == "phase" || k == "runId" || k == "ts" {
				continue
			}
			fields[k] = v
		}
		// The lifecycle phase on the event says whether a run is going.
		switch d.str("phase") {
		case "start":
			fields["hasActiveRun"] = json.RawMessage("true")
		case "end", "error":
			fields["hasActiveRun"] = json.RawMessage("false")
		}
		g.update(key, fields)
		g.mu.Unlock()
		switch {
		case d.str("phase") == "start":
			// The prompt that started the run shows at once.
			go g.syncKey(key)
		case d.str("phase") == "end" || d.str("reason") == "agent.input.settled":
			go g.syncKey(key)
			// A run shorter than the mirror's gap skips the sync above:
			// sync once more after it, so the reply is never left out.
			time.AfterFunc(3*time.Second, func() { g.syncKey(key) })
		}
		g.changed()
	case "sessions.deleted", "socket.drain":
		go g.relist()
	case "exec.approval.requested", "exec.approval.resolved",
		"plugin.approval.requested", "plugin.approval.resolved",
		"question.requested", "question.resolved":
		go g.refreshWaiting(context.Background())
	}
}

// syncKey refreshes a session's mirror after a turn ends.
func (g *Gateway) syncKey(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	g.mu.Lock()
	r := g.rows[key]
	show := r != nil && g.visible(r)
	g.mu.Unlock()
	if !show {
		return
	}
	if _, err := g.sync(ctx, r); err != nil {
		log.Printf("openclaw %s: mirror %s: %v", g.Name, key, err)
	}
	g.changed()
}

// visible says whether a session gets a card: each agent's main session,
// sessions comebye started, any session waiting on the user, and
// conversations running or active within Recent. A background or scripted
// run (cron, sub-agent, task flow) only while it waits on the user.
func (g *Gateway) visible(r row) bool {
	key := r.str("key")
	if r.flag("archived") {
		return false
	}
	if g.waiting[key] != "" || g.keep[key] || isMainKey(r) {
		return true
	}
	// A run no one talks to (a cron job, a sub-agent, a task flow's step)
	// shows only while it waits on you: a busy gateway starts dozens.
	if !conversation(r) {
		return false
	}
	if r.flag("hasActiveRun") {
		return true
	}
	recent := g.Recent
	if recent == 0 {
		recent = 24 * time.Hour
	}
	last := lastActivity(r)
	return !last.IsZero() && g.now().Sub(last) < recent
}

// conversation says whether a session is one people talk in: a main
// session, a chat channel, thread or direct message, the Control UI's
// (dashboard), the TUI or voice. The gateway's classification says so;
// background runs and "custom" keys (task flows, scripts) are not.
func conversation(r row) bool {
	if r.flag("isBackground") || strings.Contains(r.str("key"), ":cron:") ||
		strings.Contains(r.str("key"), ":subagent:") || r.str("spawnedBy") != "" {
		return false
	}
	switch r.str("classification") {
	case "custom", "explicit", "hook", "node", "system", "harness", "acp", "cron", "subagent", "dreaming", "heartbeat":
		return false
	}
	return true
}

func isMainKey(r row) bool {
	if r.flag("isMain") {
		return true
	}
	parts := strings.Split(r.str("key"), ":")
	return len(parts) == 3 && parts[0] == "agent" && parts[2] == "main"
}

func lastActivity(r row) time.Time {
	ms := r.num("lastInteractionAt")
	if v := r.num("lastActivityAt"); v > ms {
		ms = v
	}
	if ms == 0 {
		ms = r.num("updatedAt")
	}
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(ms))
}

func agentIDOf(r row) string {
	if a := r.str("agentId"); a != "" {
		return a
	}
	if parts := strings.Split(r.str("key"), ":"); len(parts) >= 2 && parts[0] == "agent" {
		return parts[1]
	}
	return "main"
}

// PaneID is the stable id of a session's card: comebye's pane ids are only
// unique per host, and this one cannot clash with herdr's (wN:pM).
func PaneID(gateway, key string) string {
	sum := sha256.Sum256([]byte(gateway + "\x00" + key))
	return "oc-" + gateway + "-" + hex.EncodeToString(sum[:5])
}

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = strings.Trim(slugRE.ReplaceAllString(strings.ToLower(s), "-"), "-")
	return s
}

// title is what a person would call a session.
func title(r row) string {
	for _, k := range []string{"label", "displayName", "derivedTitle", "autoLabel"} {
		if v := strings.TrimSpace(r.str(k)); v != "" {
			return v
		}
	}
	if isMainKey(r) {
		return agentIDOf(r) + " (main)"
	}
	if c := r.str("channel"); c != "" {
		return c + " " + r.str("chatType")
	}
	return r.str("key")
}

// name is a session's agent name: herdr's rule ([a-z][a-z0-9_-]{0,31}),
// stable for as long as the session's title is.
func name(gateway string, r row) string {
	base := gateway + "-" + slug(agentIDOf(r))
	if !isMainKey(r) {
		t := slug(title(r))
		if t == "" || t == slug(r.str("key")) {
			t = "s"
		}
		base += "-" + t
	}
	if len(base) > 32 {
		base = strings.TrimRight(base[:32], "-")
	}
	if base == "" || base[0] < 'a' || base[0] > 'z' {
		base = "oc-" + base
	}
	return base
}

// Agents returns the visible sessions as comebye agents (Host and ID are
// stamped by the state manager).
func (g *Gateway) Agents() []herdr.AgentInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	var rows []row
	for _, r := range g.rows {
		if g.visible(r) {
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		mi, mj := isMainKey(rows[i]), isMainKey(rows[j])
		if mi != mj {
			return mi
		}
		return rows[i].str("key") < rows[j].str("key")
	})
	if len(rows) == 0 && g.problem != "" {
		// Nothing listed yet and the gateway is not reachable (or not
		// paired): one card says so, instead of nothing at all.
		return []herdr.AgentInfo{{
			Name: g.Name + "-gateway", PaneID: PaneID(g.Name, ""), Agent: Kind, DisplayAgent: "OpenClaw",
			Status: herdr.StatusUnknown, Title: "OpenClaw " + g.Name + ": " + g.problem,
			TitleStripped: "OpenClaw " + g.Name + ": " + g.problem, StatusNote: g.problem,
			StateLabels: map[string]string{"openclaw_gateway": g.Name},
		}}
	}
	used := map[string]bool{}
	out := make([]herdr.AgentInfo, 0, len(rows))
	for _, r := range rows {
		key := r.str("key")
		n := name(g.Name, r)
		if used[n] {
			sum := sha256.Sum256([]byte(key))
			suffix := "-" + hex.EncodeToString(sum[:2])
			if len(n)+len(suffix) > 32 {
				n = strings.TrimRight(n[:32-len(suffix)], "-")
			}
			n += suffix
		}
		used[n] = true
		status := herdr.StatusIdle
		note := ""
		switch {
		case !g.connected:
			status = herdr.StatusUnknown
			note = "gateway " + g.Name + ": " + g.problem
		case g.waiting[key] != "":
			status = herdr.StatusBlocked
			note = "waiting for " + g.waiting[key] + " in OpenClaw"
		case r.flag("hasActiveRun"):
			status = herdr.StatusWorking
		}
		t := title(r)
		a := herdr.AgentInfo{
			Name: n, PaneID: PaneID(g.Name, key), Agent: Kind, DisplayAgent: "OpenClaw",
			Status: status, StatusNote: note, Title: t, TitleStripped: t,
			StateLabels: map[string]string{"openclaw_gateway": g.Name, "openclaw_session": key, "openclaw_agent": agentIDOf(r)},
		}
		if sid := r.str("sessionId"); sid != "" && g.Mirror != nil {
			if p := g.Mirror.Path(g.Name, sid); p != "" {
				a.AgentSession = &herdr.AgentSessionInfo{Source: "openclaw", Agent: Kind, Kind: "path", Value: p}
			}
		}
		if last := lastActivity(r); !last.IsZero() {
			a.LastActive = &last
		}
		out = append(out, a)
	}
	return out
}

// Owns says whether paneID is one of this gateway's cards.
func (g *Gateway) Owns(paneID string) bool {
	return strings.HasPrefix(paneID, "oc-"+g.Name+"-")
}

// lookup finds the session behind a card.
func (g *Gateway) lookup(paneID string) (row, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, r := range g.rows {
		if PaneID(g.Name, k) == paneID {
			return r, nil
		}
	}
	if !g.connected {
		return nil, fmt.Errorf("OpenClaw gateway %s is not connected: %s", g.Name, g.problem)
	}
	return nil, errors.New("no such OpenClaw session")
}

// ErrBlocked is returned by Prompt while the session waits on an approval
// or question: a message would not answer it.
var ErrBlocked = errors.New("the OpenClaw session is waiting for an approval or an answer")

func newIdempotencyKey() string {
	b := make([]byte, 12)
	rand.Read(b)
	return "comebye-" + hex.EncodeToString(b)
}

// Prompt sends text to the session as a new user message.
func (g *Gateway) Prompt(ctx context.Context, paneID, text string) error {
	r, err := g.lookup(paneID)
	if err != nil {
		return err
	}
	key := r.str("key")
	g.mu.Lock()
	blocked := g.waiting[key] != ""
	g.mu.Unlock()
	if blocked {
		return ErrBlocked
	}
	_, err = g.Client.Call(ctx, "chat.send", map[string]any{
		"sessionKey": key, "message": text, "idempotencyKey": newIdempotencyKey(),
	})
	if err != nil {
		return err
	}
	g.mu.Lock()
	if old := g.rows[key]; old != nil {
		r := row{}
		for k, v := range old {
			r[k] = v
		}
		r["hasActiveRun"] = json.RawMessage("true")
		g.rows[key] = r
	}
	g.mu.Unlock()
	g.changed()
	return nil
}

// Abort stops the session's running turn.
func (g *Gateway) Abort(ctx context.Context, paneID string) error {
	r, err := g.lookup(paneID)
	if err != nil {
		return err
	}
	_, err = g.Client.Call(ctx, "chat.abort", map[string]any{"sessionKey": r.str("key")})
	return err
}

// Sync refreshes the mirror of a card's session and returns its path.
func (g *Gateway) Sync(ctx context.Context, paneID string) (string, error) {
	r, err := g.lookup(paneID)
	if err != nil {
		return "", err
	}
	return g.sync(ctx, r)
}

func (g *Gateway) sync(ctx context.Context, r row) (string, error) {
	if g.Mirror == nil {
		return "", errors.New("no mirror directory")
	}
	key, sid := r.str("key"), r.str("sessionId")
	if sid == "" {
		return "", errors.New("the session has no id yet")
	}
	created := time.UnixMilli(int64(r.num("createdAt")))
	if r.num("createdAt") == 0 {
		created = lastActivity(r)
	}
	cwd := "/openclaw/" + g.Name + "/" + agentIDOf(r)
	return g.Mirror.Sync(ctx, g.Name, sid, cwd, created, func(ctx context.Context, offset, limit int) (*HistoryPage, error) {
		p := map[string]any{"sessionKey": key, "limit": limit}
		if offset > 0 {
			p["offset"] = offset
		}
		raw, err := g.Client.Call(ctx, "chat.history", p)
		if err != nil {
			return nil, err
		}
		var page HistoryPage
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		return &page, nil
	})
}

// CreateSession starts a new session for agentID (empty: the gateway's
// default agent) with a first message, keeps it listed, and returns its card's pane id.
func (g *Gateway) CreateSession(ctx context.Context, agentID, label, message string) (string, error) {
	p := map[string]any{"idempotencyKey": newIdempotencyKey()}
	if agentID != "" {
		p["agentId"] = agentID
	}
	if label != "" {
		p["label"] = label
	}
	if message != "" {
		p["message"] = message
	}
	raw, err := g.Client.Call(ctx, "sessions.create", p)
	if err != nil {
		return "", err
	}
	var res struct {
		Key        string `json:"key"`
		SessionKey string `json:"sessionKey"`
	}
	json.Unmarshal(raw, &res)
	key := res.Key
	if key == "" {
		key = res.SessionKey
	}
	if key == "" {
		return "", fmt.Errorf("sessions.create returned no key: %.200s", raw)
	}
	g.mu.Lock()
	g.keep[key] = true
	if g.rows[key] == nil {
		g.update(key, row{"hasActiveRun": json.RawMessage(fmt.Sprint(message != ""))})
	}
	keep := g.keepList()
	g.mu.Unlock()
	g.saveKeep(keep)
	go g.relist()
	g.changed()
	return PaneID(g.Name, key), nil
}

func (g *Gateway) keepList() []string {
	var out []string
	for k := range g.keep {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (g *Gateway) loadKeep() map[string]bool {
	keep := map[string]bool{}
	if g.KeepFile == "" {
		return keep
	}
	b, err := os.ReadFile(g.KeepFile)
	if err != nil {
		return keep
	}
	var keys []string
	json.Unmarshal(b, &keys)
	for _, k := range keys {
		keep[k] = true
	}
	return keep
}

func (g *Gateway) saveKeep(keys []string) {
	if g.KeepFile == "" {
		return
	}
	b, _ := json.Marshal(keys)
	if err := os.MkdirAll(filepath.Dir(g.KeepFile), 0o700); err == nil {
		if err := writeFileAtomic(g.KeepFile, b); err != nil {
			log.Printf("openclaw %s: %v", g.Name, err)
		}
	}
}

// Status is a gateway's connection state, for the app and `comebye status`.
type Status struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Connected bool   `json:"connected"`
	Problem   string `json:"problem,omitempty"`
	Server    string `json:"server_version,omitempty"`
	Sessions  int    `json:"sessions"`
	Shown     int    `json:"shown"`
	DeviceID  string `json:"device_id,omitempty"`
}

// Status reports the gateway's state.
func (g *Gateway) Status() Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := Status{Name: g.Name, URL: g.Client.URL, Connected: g.connected, Problem: g.problem, Server: g.server, Sessions: len(g.rows)}
	for _, r := range g.rows {
		if g.visible(r) {
			s.Shown++
		}
	}
	if g.Client.Identity != nil {
		s.DeviceID = g.Client.Identity.DeviceID()
	}
	return s
}
