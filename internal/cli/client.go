package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jhjaggars/comebye/internal/agenttoken"
)

// Header names, as the server expects them (see server/agentauth.go).
const (
	headerToken = "X-Comebye-Agent-Token"
	// chatTokenEnv holds a chat helper's own token (the server's
	// ChatTokenEnv).
	chatTokenEnv    = "COMEBYE_CHAT_TOKEN"
	headerAgent     = "X-Comebye-Agent"
	headerAgentHost = "X-Comebye-Agent-Host"
	// headerWorkSideOnly: the hub answered a read for a caller it cannot
	// match to an agent, with the work side only.
	headerWorkSideOnly = "X-Comebye-Work-Side-Only"
	// headerUpgradePermit: the one-time permit of an upgrade run the server
	// started (server/deploygate.go).
	headerUpgradePermit = "X-Comebye-Upgrade-Permit"
)

// DefaultURL is the local Comebye's address.
const DefaultURL = "http://127.0.0.1:8741"

// StateDir is the server's default state directory: COMEBYE_STATE_DIR,
// else $XDG_STATE_HOME/comebye, else ~/.local/state/comebye.
func StateDir(getenv func(string) string) string {
	if d := getenv("COMEBYE_STATE_DIR"); d != "" {
		return expandHome(d, getenv)
	}
	if x := getenv("XDG_STATE_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, "comebye")
	}
	return expandHome("~/.local/state/comebye", getenv)
}

func expandHome(p string, getenv func(string) string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home := getenv("HOME")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home != "" {
			return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
		}
	}
	return p
}

// apiError is a failed API call.
type apiError struct {
	status  int
	code    string
	message string
	body    []byte // the raw answer, for a caller that wants more than code and message
}

func (e *apiError) Error() string {
	switch {
	case e.status == http.StatusForbidden && e.code == "agent_forbidden":
		return "not allowed for agents: " + e.message
	case e.message != "":
		return e.message
	case e.code != "":
		return e.code
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

// client talks to the local Comebye as the agent role.
type client struct {
	base      string
	tokenPath string
	token     string
	tokenErr  error
	pane      string
	host      string
	// chat: the token is a chat helper's own (chatTokenEnv), which is all
	// it sends: never the user's login.
	chat bool
	http *http.Client
	// user, when set, makes requests as the user (the Tailscale login
	// header, no agent token): for the registry's user-only routes.
	user string
	// userImplicit: user came from COMEBYE_LOGIN, not --login, for a read
	// (readAs); a read the hub refuses as an agent's (agent_origin) is made
	// again with the agent token.
	userImplicit bool
	// workSideOnly: a read was answered for a caller the hub cannot match to
	// an agent, so it saw only the work side (workSideNote).
	workSideOnly bool
	// once: the requests carry an id the server acts on once, so one whose
	// answer was lost is sent again like a read (a prompt to a streamed
	// agent).
	once bool
	// sleep is the wait between tries through a restart (tests replace it).
	sleep func(time.Duration)
	// approval, when set, rides on the request as the header Approval:
	// the retry of a call the hub gated behind the passkey (gate.go).
	approval string
	// permit, when set, is the only credential sent: the one-time permit
	// of an upgrade run the server started (comebye upgrade, upgrade.go).
	permit string

	// Cached per run.
	agents  *agentsResp
	whoami  *whoamiResp
	ledgerC *ledgerResp
}

func newClient(e *Env) (*client, error) {
	base := strings.TrimRight(strings.TrimSpace(e.Getenv("COMEBYE_URL")), "/")
	if base == "" {
		base = DefaultURL
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("COMEBYE_URL %q: want http://127.0.0.1:<port>", base)
	}
	dir := StateDir(e.Getenv)
	c := &client{base: base, tokenPath: agenttoken.Path(dir), pane: AgentID(e), http: e.HTTP, sleep: e.Sleep}
	if c.sleep == nil {
		c.sleep = time.Sleep
	}
	if tok := strings.TrimSpace(e.Getenv(chatTokenEnv)); tok != "" {
		// A chat helper sends the token it was started with, bound to its
		// Page, and never reads the host's agent token.
		c.token, c.chat = tok, true
	} else {
		c.token, c.tokenErr = agenttoken.Read(dir)
	}
	if h, err := e.Hostname(); err == nil {
		c.host = h
	}
	if c.http == nil {
		c.http = &http.Client{
			Timeout: 200 * time.Second,
			// The local server never redirects; a redirect would carry the
			// token somewhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			// A fresh connection per call: a kept-alive one to a server that
			// has since restarted takes the next request and then fails
			// after it was written, which do may not resend for a POST.
			// Dialled afresh, a restart is a refused connection, always safe
			// to retry. Calls are few and local, so the dial costs nothing.
			Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
		}
	}
	return c, nil
}

// call makes one API request: body (if any) is sent as JSON, a 2xx JSON
// answer is decoded into out (if any).
func (c *client) call(method, path string, query url.Values, body, out any) error {
	raw, err := c.raw(method, path, query, body)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("unexpected answer from %s: %v", path, err)
	}
	return nil
}

// readLogin is the login a read command reads as: --login, else
// COMEBYE_LOGIN when the CLI runs for no agent (no herdr pane or holder:
// the user's own terminal; implicit). "" reads with the agent token.
func readLogin(e *Env, flagVal string) (login string, implicit bool) {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v, false
	}
	if InAgentEnv(e) {
		return "", false
	}
	if v := strings.TrimSpace(e.Getenv("COMEBYE_LOGIN")); v != "" {
		return v, true
	}
	return "", false
}

// readAs makes c's reads as the user when readLogin names one. The hub
// refuses a read as the user from an agent's pane or its processes
// (agent_origin): with --login that is the answer; from COMEBYE_LOGIN the
// read is made again with the agent token (raw).
func (c *client) readAs(e *Env, flagVal string) {
	c.user, c.userImplicit = readLogin(e, flagVal)
}

// ownerAs makes c's plan and handoff actions (release, cancel, loop,
// standing, plan size, link and cancel, publish --plan, handoff --plan,
// shelved restore --resume) the user's when COMEBYE_LOGIN names one outside a herdr pane:
// the hub lets an agent take them only for its own plans and handoffs, and
// an agent with no pane owns none. From an agent's pane the hub refuses the
// login (agent_origin) and the request goes again with the agent token.
func (c *client) ownerAs(e *Env) {
	c.readAs(e, "")
}

// readLoginUsage is the read commands' --login help.
const readLoginUsage = "read as the user, to see both sides (from your own terminal, not an agent's pane; default $COMEBYE_LOGIN outside a herdr pane)"

// workSideNote tells the user, on stderr, that a read saw only the work
// side because it was made with the agent token from no agent's pane.
func (c *client) workSideNote(e *Env) {
	if c.workSideOnly && c.user == "" {
		fmt.Fprintln(e.Stderr, "note: read with the agent token from no agent's pane, so this shows only the work side. If you are the user, pass --login you@example.com (or set COMEBYE_LOGIN) to see everything.")
	}
}

// raw makes the request and returns the 2xx body.
func (c *client) raw(method, path string, query url.Values, body any) ([]byte, error) {
	data, err := c.raw1(method, path, query, body)
	var ae *apiError
	if err != nil && c.userImplicit && errors.As(err, &ae) && ae.status == http.StatusForbidden && ae.code == "agent_origin" {
		c.user, c.userImplicit = "", false
		return c.raw1(method, path, query, body)
	}
	return data, err
}

func (c *client) raw1(method, path string, query url.Values, body any) ([]byte, error) {
	if c.user == "" && c.permit == "" && c.tokenErr != nil {
		if errors.Is(c.tokenErr, os.ErrNotExist) {
			return nil, fmt.Errorf("no agent token at %s: is Comebye running on this host? It creates the token at startup in its state directory (set COMEBYE_STATE_DIR if it uses another one)", c.tokenPath)
		}
		return nil, fmt.Errorf("agent token: %v", c.tokenErr)
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = b
	}
	resp, err := c.do(method, u, payload)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, fmt.Errorf("Comebye at %s did not answer in time", c.base)
		}
		return nil, fmt.Errorf("cannot reach Comebye at %s: is it running? (set COMEBYE_URL if it listens elsewhere)", c.base)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.Header.Get(headerWorkSideOnly) != "" {
		c.workSideOnly = true
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return data, nil
	}
	e := &apiError{status: resp.StatusCode, body: data}
	var m struct{ Code, Message string }
	if json.Unmarshal(data, &m) == nil && (m.Code != "" || m.Message != "") {
		e.code, e.message = m.Code, m.Message
	} else {
		e.message = strings.TrimSpace(string(data))
		if len(e.message) > 300 {
			e.message = e.message[:300]
		}
	}
	if resp.StatusCode == http.StatusNotFound && e.code != "" && !strings.Contains(e.message, "comebye ") {
		if l := notFoundList(path, e.code); l != "" {
			e.message += "; `" + l + "` lists them"
		}
	}
	if resp.StatusCode == http.StatusUnauthorized && c.user != "" {
		e.message = "the local Comebye did not accept the login " + c.user + ": it must be one of its -ts-allow-login logins (pass --login)"
	} else if resp.StatusCode == http.StatusUnauthorized && c.chat {
		e.message = "the local Comebye did not accept this chat's token ($" + chatTokenEnv + "): it was not issued by the server that listens at " + c.base + ", or the chat was removed"
	} else if resp.StatusCode == http.StatusUnauthorized {
		e.message = "the local Comebye did not accept the agent token (" + c.tokenPath + "); was it created by the server that listens at " + c.base + "?"
	}
	return nil, e
}

// notFoundList is the command that lists what a request's id names, for a
// not-found answer (a JSON 404 with a code) to point at: "no such to-do
// item; `comebye todo list` lists them". Empty: no list fits.
func notFoundList(path, code string) string {
	switch code {
	case "agent_not_found", "unknown_agent":
		return "comebye agents"
	case "unknown_plan":
		return "comebye plan list"
	case "unknown_peer":
		return "comebye peer list"
	case "unknown_host":
		return ""
	}
	switch {
	case strings.HasPrefix(path, "/api/todos/"):
		return "comebye todo list"
	case strings.HasPrefix(path, "/api/pages/"):
		return "comebye pages list"
	case strings.HasPrefix(path, "/api/queue/"):
		return "comebye queue"
	case strings.HasPrefix(path, "/api/plans/"):
		return "comebye plan list"
	case path == "/api/archived/restore":
		return "comebye shelved"
	case path == "/api/archived", strings.HasPrefix(path, "/api/handoffs/"), strings.HasPrefix(path, "/api/ledger/"):
		return "comebye ledger"
	}
	return ""
}

// How long the CLI keeps trying while the local server restarts (an upgrade
// takes a few seconds), and the pause between tries.
const (
	retryFor      = 20 * time.Second
	retryFirstGap = 250 * time.Millisecond
	retryMaxGap   = 2 * time.Second
)

// do sends one request, and sends it again while the local server is down
// for a restart, for up to retryFor:
//
//   - a refused connection, for every call: the request never reached the
//     server, so sending it again cannot do anything twice;
//   - a connection reset or closed before an answer, only for GET and HEAD:
//     the server may have read the request, and only a read may be repeated,
//     or a request with an id the server acts on once (c.once).
//
// Any answer from the server, an error status included, is final; so is a
// timeout, since a slow server is not a restarting one.
func (c *client) do(method, u string, payload []byte) (*http.Response, error) {
	waited, gap := time.Duration(0), retryFirstGap
	for {
		req, err := c.newRequest(method, u, payload)
		if err != nil {
			return nil, err
		}
		resp, err := c.http.Do(req)
		again := retryable(method, err) || c.once && retryable(http.MethodGet, err)
		if err == nil || !again || waited+gap > retryFor {
			return resp, err
		}
		c.sleep(gap)
		waited += gap
		if gap *= 2; gap > retryMaxGap {
			gap = retryMaxGap
		}
	}
}

// retryable: err says the local server is not there right now (see do).
func retryable(method string, err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (c *client) newRequest(method, u string, payload []byte) (*http.Request, error) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "comebye-cli/1")
	if c.permit != "" {
		req.Header.Set(headerUpgradePermit, c.permit)
	} else if c.user != "" && !c.chat {
		req.Header.Set("Tailscale-User-Login", c.user)
		// Where it runs, pane and host, so the hub can refuse a request as
		// the user made from an agent's pane on any host (logingate.go); a
		// plain shell's pane is fine.
		if c.pane != "" {
			req.Header.Set(headerAgent, c.pane)
			if c.host != "" {
				req.Header.Set(headerAgentHost, c.host)
			}
		}
	} else {
		req.Header.Set(headerToken, c.token)
		if c.pane != "" {
			req.Header.Set(headerAgent, c.pane)
		}
		if c.host != "" {
			req.Header.Set(headerAgentHost, c.host)
		}
	}
	if c.approval != "" {
		req.Header.Set(headerApproval, c.approval)
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// API shapes (the fields the CLI uses).

type worktreeInfo struct {
	Repo     string `json:"repo"`
	Checkout string `json:"checkout"`
	Linked   bool   `json:"linked"`
	Branch   string `json:"branch"`
}

type apiAgent struct {
	ID         string        `json:"id"`
	Host       string        `json:"host"`
	PaneID     string        `json:"pane_id"`
	Name       string        `json:"name"`
	Agent      string        `json:"agent"`
	Status     string        `json:"agent_status"`
	CWD        string        `json:"cwd"`
	Title      string        `json:"terminal_title_stripped"`
	Worktree   *worktreeInfo `json:"worktree"`
	LastActive *time.Time    `json:"last_active"`
	Instance   string        `json:"instance"`
	QuietSince *time.Time    `json:"quiet_since"`
	// StateLabels carries runtime=stream for an agent comebye runs itself.
	StateLabels map[string]string `json:"state_labels"`
	// Taken is set while the user has it in a terminal (comebye attach).
	Taken *struct {
		Since time.Time `json:"since"`
	} `json:"taken"`
}

// streamed: comebye runs the agent itself (docs/agents.md, "Claude over the
// stream"), and it takes a message id once.
func (a *apiAgent) streamed() bool { return a != nil && a.StateLabels["runtime"] == "stream" }

type apiHost struct {
	Name   string `json:"name"`
	Local  bool   `json:"local"`
	Status string `json:"status"`
	Error  string `json:"error"`
	// Class is the hub's diagnosis while the peer is down: dns, tcp,
	// tls or http. Since is when it last changed status; Addr is the
	// address that last answered when the peer has several.
	Class string     `json:"class"`
	Since *time.Time `json:"since"`
	Addr  string     `json:"addr"`
	// Version is the host's binary version ("" = unknown, e.g. a peer too
	// old to report one); VersionMismatch: it differs from the hub's.
	Version         string `json:"version"`
	VersionMismatch bool   `json:"version_mismatch"`
}

type agentsResp struct {
	Agents []apiAgent `json:"agents"`
	Hosts  []apiHost  `json:"hosts"`
}

type whoamiResp struct {
	Host      string `json:"host"`
	Role      string `json:"role"`
	Agent     string `json:"agent"`
	By        string `json:"by"`
	Hub       string `json:"hub"`
	PublicURL string `json:"public_url"`
	Ledger    bool   `json:"ledger"`
	Version   string `json:"version"`
}

type apiMark struct {
	AgentID string    `json:"agent_id"`
	Host    string    `json:"host"`
	Name    string    `json:"name"`
	By      string    `json:"by"`
	Reason  string    `json:"reason"`
	At      time.Time `json:"at"`
	Ask     *apiAsk   `json:"ask"`
}

// apiUnmark is a mark the hub took off by itself: the user talked to the
// agent.
type apiUnmark struct {
	AgentID    string    `json:"agent_id"`
	Name       string    `json:"name"`
	Reason     string    `json:"reason"`
	At         time.Time `json:"at"`
	MarkBy     string    `json:"mark_by"`
	MarkReason string    `json:"mark_reason"`
}

// apiAsk is a marked session's answer about its own removal.
type apiAsk struct {
	State  string    `json:"state"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

type apiEntry struct {
	ID           string `json:"id"`
	Host         string `json:"host"`
	Repo         string `json:"repo"`
	RepoName     string `json:"repo_name"`
	Branch       string `json:"branch"`
	Base         string `json:"base"`
	Kind         string `json:"kind"`
	KindSource   string `json:"kind_source"`
	Purpose      string `json:"purpose"`
	PurposeSrc   string `json:"purpose_source"`
	Model        string `json:"model"`
	Thinking     string `json:"thinking"`
	ModelSource  string `json:"model_source"`
	ModelWhy     string `json:"model_why"`
	AgentID      string `json:"agent_id"`
	HostInstance string `json:"host_instance"`
	PaneID       string `json:"pane_id"`
	AgentName    string `json:"agent_name"`
	Worktree     string `json:"worktree"`
	From         string `json:"from"`
	Status       string `json:"status"`
	Error        string `json:"error"`
	// Replaced is set on a failed plan member whose work another handoff did.
	Replaced *struct {
		By  string `json:"by"`
		Who string `json:"who"`
	} `json:"replaced"`
	CreatedAt   time.Time  `json:"created_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	RemovedAt   *time.Time `json:"removed_at"`
	LostAt      *time.Time `json:"lost_at"`
	FinalReport string     `json:"final_report"`
	// ReportAt is when the report was written (nil: not recorded), ReportSeq
	// how many reports the worker filed, ReportSource "explicit" for its own.
	ReportAt     *time.Time `json:"report_at"`
	ReportSeq    int        `json:"report_seq"`
	ReportSource string     `json:"report_source"`
	// LastPassReport is the worker's last reply from a turn that ended
	// without a report (a loop pass, or finishing again), kept beside an
	// older report; LastPassReportAt is when that turn ended.
	LastPassReport   string     `json:"last_pass_report"`
	LastPassReportAt *time.Time `json:"last_pass_report_at"`
	// Loop, LoopEvery and LastPassAt describe a loop worker (`comebye loop`).
	Loop             string `json:"loop"`
	LoopEveryMinutes int    `json:"loop_every_minutes"`
	// Standing is the worker's declared standing role (`comebye standing`).
	Standing   string     `json:"standing"`
	LastPassAt *time.Time `json:"last_pass_at"`
	// Progress is the worker's latest `comebye report --progress` note.
	Progress *struct {
		Text  string    `json:"text"`
		Phase string    `json:"phase"`
		At    time.Time `json:"at"`
	} `json:"progress"`
	Mark *apiMark `json:"mark"`
	// Unmarked is why the hub took the entry's last mark off by itself.
	Unmarked *apiUnmark `json:"unmarked"`
	// Kept is the user's unmark: nothing marks the entry again until its
	// next round of work ends.
	Kept *struct {
		By string    `json:"by"`
		At time.Time `json:"at"`
	} `json:"kept"`
	// Archive is the archive record of an archived entry (archived.go).
	Archive  *archivedRecord `json:"archive"`
	Approval *struct {
		By   string `json:"by"`
		Note string `json:"note"`
	} `json:"approval"`
	LandCheck *struct {
		OK      bool     `json:"ok"`
		Base    string   `json:"base"`
		Verdict string   `json:"verdict"`
		Landed  []string `json:"landed"`
	} `json:"land_check"`
	PlanID   string   `json:"plan_id"`
	After    []string `json:"after"`
	WaitKind string   `json:"wait_kind"`
	WaitNote string   `json:"wait_note"`
	Hold     *apiHold `json:"hold"`
	Callback *struct {
		State string `json:"state"`
		To    string `json:"to"`
	} `json:"callback"`
	Live struct {
		Present bool   `json:"present"`
		Status  string `json:"agent_status"`
	} `json:"live"`
	Candidate bool `json:"candidate"`
	Checks    *struct {
		Dirty    bool   `json:"dirty"`
		Unmerged int    `json:"unmerged_commits"`
		BaseUsed string `json:"base_used"`
		Own      *int   `json:"own_commits"`
		OffHead  *struct {
			Branch  string `json:"branch"`
			Commits int    `json:"commits"`
		} `json:"off_head"`
	} `json:"checks"`
}

type apiRole struct {
	Role string    `json:"role"`
	Name string    `json:"name"`
	By   string    `json:"by"`
	At   time.Time `json:"at"`
	Main bool      `json:"main,omitempty"`
}

type ledgerResp struct {
	Entries []apiEntry         `json:"entries"`
	Marks   []apiMark          `json:"marks"`
	Unmarks []apiUnmark        `json:"unmarks"`
	Roles   map[string]apiRole `json:"roles"`
	// Asks are the marked sessions' answers with their items re-checked,
	// by agent id.
	Asks map[string]*apiAskReview `json:"asks"`
}

// apiAskReview is an answer with its items re-checked by the hub.
type apiAskReview struct {
	State      string    `json:"state"`
	AnsweredAt time.Time `json:"answered_at"`
	Items      []struct {
		Type  string `json:"type"`
		Label string `json:"label"`
		State string `json:"state"`
		Now   string `json:"now"`
		Text  string `json:"text"`
	} `json:"items"`
	Resolved  bool       `json:"resolved"`
	Event     bool       `json:"event"`
	Reasking  *time.Time `json:"reasking"`
	ReaskNote string     `json:"reask_note"`
	Reasks    int        `json:"reasks"`
}

func (c *client) getAgents() (*agentsResp, error) {
	if c.agents != nil {
		return c.agents, nil
	}
	var r agentsResp
	if err := c.call("GET", "/api/agents", nil, nil, &r); err != nil {
		return nil, err
	}
	c.agents = &r
	return c.agents, nil
}

func (c *client) getWhoami() (*whoamiResp, error) {
	if c.whoami != nil {
		return c.whoami, nil
	}
	var r whoamiResp
	if err := c.call("GET", "/api/whoami", nil, nil, &r); err != nil {
		return nil, err
	}
	c.whoami = &r
	return c.whoami, nil
}

func (c *client) getLedger() (*ledgerResp, error) {
	if c.ledgerC != nil {
		return c.ledgerC, nil
	}
	var r ledgerResp
	if err := c.call("GET", "/api/ledger", nil, nil, &r); err != nil {
		return nil, err
	}
	c.ledgerC = &r
	return c.ledgerC, nil
}

// target is a resolved agent.
type target struct {
	ID, Host, Pane, Name string
	Live                 *apiAgent
}

func (t target) label() string {
	if t.Name != "" {
		return t.Name + " (" + t.ID + ")"
	}
	return t.ID
}

// resolve turns an agent argument into a target: a host-qualified id
// (host/pane), a bare pane id on the local host, or an agent name
// (unique across hosts).
func (c *client) resolve(arg string) (target, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return target{}, usageErr("an agent is required (host/pane, pane id or name)")
	}
	ar, err := c.getAgents()
	if err != nil {
		return target{}, err
	}
	of := func(a *apiAgent) target {
		return target{ID: a.ID, Host: a.Host, Pane: a.PaneID, Name: a.Name, Live: a}
	}
	for i := range ar.Agents {
		if ar.Agents[i].ID == arg {
			return of(&ar.Agents[i]), nil
		}
	}
	if host, pane, ok := strings.Cut(arg, "/"); ok {
		if host == "" || pane == "" || strings.Contains(pane, "/") {
			return target{}, usageErr("agent %q: a host-qualified id is host/pane, e.g. lab/w1Q:p1", arg)
		}
		// Not running (e.g. a finished worker that is gone): passed as is.
		return target{ID: arg, Host: host, Pane: pane}, nil
	}
	local := ""
	if w, err := c.getWhoami(); err == nil {
		local = w.Host
	}
	var elsewhere []string
	for i := range ar.Agents {
		a := &ar.Agents[i]
		if a.PaneID == arg {
			if a.Host == local {
				return of(a), nil
			}
			elsewhere = append(elsewhere, a.ID)
		}
	}
	var named []*apiAgent
	for i := range ar.Agents {
		if ar.Agents[i].Name != "" && ar.Agents[i].Name == arg {
			named = append(named, &ar.Agents[i])
		}
	}
	switch len(named) {
	case 1:
		return of(named[0]), nil
	case 0:
	default:
		var ids []string
		for _, a := range named {
			ids = append(ids, a.ID)
		}
		return target{}, fmt.Errorf("agent name %q is ambiguous: it matches %s; use a host-qualified id", arg, strings.Join(ids, ", "))
	}
	if len(elsewhere) > 0 {
		return target{}, fmt.Errorf("no agent %q on this host (%s); did you mean %s?", arg, local, strings.Join(elsewhere, " or "))
	}
	return target{}, fmt.Errorf("no agent named or with pane id %q; `comebye agents` lists them", arg)
}

// hostPath is a per-agent API path on the agent's host.
func hostPath(t target, op string) string {
	return "/api/hosts/" + url.PathEscape(t.Host) + "/agents/" + url.PathEscape(t.Pane) + "/" + op
}
