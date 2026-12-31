package server

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/pages"
	"github.com/jhjaggars/comebye/internal/scratch"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/state"
)

// Browsers get a slim view of the agent list: only the fields the app
// reads. herdr's full records (session paths, terminal ids, revisions,
// focus) are about three times larger and change without anything on the
// phone changing, which costs radio time and redraws on every update. A
// hub reading a peer asks for the full records with ?full=1: it needs the
// session to fetch notification excerpts.

type browserAgent struct {
	ID            string              `json:"id,omitempty"`
	Host          string              `json:"host,omitempty"`
	PaneID        string              `json:"pane_id"`
	Name          string              `json:"name,omitempty"`
	Agent         string              `json:"agent,omitempty"`
	DisplayAgent  string              `json:"display_agent,omitempty"`
	Status        herdr.AgentStatus   `json:"agent_status"`
	StateLabels   map[string]string   `json:"state_labels,omitempty"`
	CWD           string              `json:"cwd,omitempty"`
	TerminalTitle string              `json:"terminal_title_stripped,omitempty"`
	Worktree      *herdr.WorktreeInfo `json:"worktree,omitempty"`
	LastActive    *time.Time          `json:"last_active,omitempty"`
	StatusSince   *time.Time          `json:"status_since,omitempty"`
	// Session: the id of the agent's current session (sessionID), absent when not known. A new one in the same pane
	// is a cleared session, or another agent.
	Session string `json:"session,omitempty"`
	// Instance is the host's incarnation (the hub's peer registry).
	Instance string `json:"instance,omitempty"`
	// BlockedOn says what a blocked agent is blocked on, once the hub has
	// read its dialog.
	BlockedOn *blockedOn `json:"blocked_on,omitempty"`
	// StatusNote: herdr said blocked, the screen shows no dialog and a
	// running spinner, so the agent is reported as working (state.verifyBlocked).
	StatusNote string `json:"status_note,omitempty"`
	// Setup: the agent is blocked on a setup screen (sign_in, first_run,
	// trust or auto_mode; state.surfaceDialogs), and StatusNote says which.
	Setup string `json:"setup,omitempty"`
	// Background: an idle or done agent's running background tasks (a test
	// run, a CI watch, a Monitor), which will wake it when they end.
	Background []bgBrief `json:"background,omitempty"`
	// Requests: the ids of what a streamed agent waits on (requests.go); the
	// app reads them again when they change.
	Requests []string `json:"requests,omitempty"`
	// Taken: the user has taken this streamed agent over in a terminal
	// (comebye attach), since when; what is sent to it waits.
	Taken *herdr.Taken `json:"taken,omitempty"`
	// Cut: this streamed agent was cut off in the middle of a turn and was
	// not told yet; it is blocked, and StatusNote says why.
	Cut *herdr.Cut `json:"cut,omitempty"`
	// Restart: a restart of this streamed agent waits for what it is doing.
	Restart *herdr.RestartWait `json:"restart_waiting,omitempty"`
	// QuietSince: a working handoff worker has written nothing for a long time (quiet.go).
	QuietSince *time.Time `json:"quiet_since,omitempty"`
	// ParkHint: the hub suggests parking this agent (parksuggest.go).
	ParkHint *herdr.ParkHint `json:"park_hint,omitempty"`
	// Chat: this agent is a "Chat about this" helper (chat.go); the app shows
	// the strip and the chip.
	Chat *chatMark `json:"chat,omitempty"`
	// Owner: the id of the coordinator that owns this agent (it handed the work off, planned it, or last prompted
	// it), the same owner its notices go to (route.go). Absent for a coordinator, and when nobody owns the agent or
	// its owner is no longer a coordinator.
	Owner string `json:"owner,omitempty"`
}

// chatMark says which Page a chat helper is about. Version is the Page's
// version the chat has been told about (0 when unknown).
type chatMark struct {
	Page    string `json:"page"`
	Title   string `json:"title,omitempty"`
	Version int    `json:"version,omitempty"`
	// Writable: started with the read-only check overridden (the kind has no
	// read-only mode); the app marks it "not read-only".
	Writable bool `json:"writable,omitempty"`
	// Edit: the user lets this chat edit its Page ("Let it edit").
	Edit bool `json:"edit,omitempty"`
	// Edited: the Page's newest version is this chat's edit; the app says
	// "Page is now vN, by <chat>" with Restore of the version before it.
	Edited *chatEdited `json:"edited,omitempty"`
}

// chatEdited is the newest version of a chat's Page when the chat made it.
type chatEdited struct {
	N    int    `json:"n"`
	Prev int    `json:"prev,omitempty"` // the kept version before it, 0 if none
	By   string `json:"by"`
}

// chatEditedOf is p's newest version when the helper agent made it.
func chatEditedOf(p pages.Page, agent string) *chatEdited {
	var cur *pages.PageVersion
	prev := 0
	for i := range p.History {
		v := &p.History[i]
		if v.N == p.Version {
			cur = v
		} else if v.N < p.Version && v.N > prev {
			prev = v.N
		}
	}
	if cur == nil || cur.Via != pages.ViaChat || cur.Agent != agent {
		return nil
	}
	return &chatEdited{N: cur.N, Prev: prev, By: pages.VersionMaker(*cur)}
}

// chatMarkOf is the chat marker of a, from the hub's roles (nil when a is no
// chat helper). A pane that now runs another agent has no mark.
func (s *Server) chatMarkOf(a herdr.AgentInfo, roles map[string]Role) *chatMark {
	r, ok := roles[a.ID]
	if !ok || r.Role != RoleChat || r.Page == "" || (r.Name != "" && a.Name != "" && r.Name != a.Name) {
		return nil
	}
	m := &chatMark{Page: r.Page}
	var page *pages.Page
	if s.pages != nil {
		if p, ok := s.pages.Get(r.Page); ok {
			m.Title = p.Title
			page = &p
		}
	}
	if s.chats != nil {
		if rec, ok := s.chats.get(r.Page); ok && rec.Agent == a.ID {
			m.Version = rec.Version
			m.Writable = rec.Writable
			m.Edit = rec.Edit
			if page != nil {
				m.Edited = chatEditedOf(*page, a.ID)
			}
		}
	}
	return m
}

// browserHost drops LastSeen, which changes with every peer ping and is
// not shown. Class and Since (the hub's diagnosis of a down peer and
// when it went down) are kept; so is Addr when the peer has more than
// one address (which one answered).
type browserHost struct {
	Name   string     `json:"name"`
	Local  bool       `json:"local,omitempty"`
	Status string     `json:"status"`
	Error  string     `json:"error,omitempty"`
	Class  string     `json:"class,omitempty"`
	Since  *time.Time `json:"since,omitempty"`
	Addr   string     `json:"addr,omitempty"`
	// Version is the host's binary version ("" = unknown); VersionMismatch
	// marks a peer that differs from the hub, for the app's badge, and
	// VersionSkew says which way ("newer", "older" or "differs").
	Version         string             `json:"version,omitempty"`
	VersionMismatch bool               `json:"version_mismatch,omitempty"`
	VersionSkew     string             `json:"version_skew,omitempty"`
	Agents          int                `json:"agents"`
	NoAgents        bool               `json:"no_agents,omitempty"`
	Role            string             `json:"role,omitempty"`
	PartOf          string             `json:"part_of,omitempty"`
	PartIssues      []string           `json:"part_issues,omitempty"`
	RepoDamage      []state.RepoDamage `json:"repo_damage,omitempty"`
	Tmp             *scratch.Usage     `json:"tmp,omitempty"`
	TestRuns        []state.TestRun    `json:"test_runs,omitempty"`
	TestHistory     []state.TestRun    `json:"test_history,omitempty"`
}

type browserEvent struct {
	Type    string         `json:"type"`
	Reason  string         `json:"reason,omitempty"`
	Kind    string         `json:"kind,omitempty"`
	Agents  []browserAgent `json:"agents,omitempty"`
	Hosts   []browserHost  `json:"hosts,omitempty"`
	Version string         `json:"version,omitempty"`
}

func (s *Server) slimAgents(agents []herdr.AgentInfo) []browserAgent {
	out := make([]browserAgent, len(agents))
	agents = append([]herdr.AgentInfo(nil), agents...) // stamped below; the fleet's copy stays as it is
	s.stampQuiet(agents)
	s.stampPark(agents)
	s.seenStore().apply(agents)
	var roles map[string]Role
	if s.roles != nil {
		roles = s.roles.all()
	}
	for i, a := range agents {
		out[i] = browserAgent{
			ID: a.ID, Host: a.Host, PaneID: a.PaneID, Name: a.Name,
			Agent: a.Agent, DisplayAgent: a.DisplayAgent, Status: a.Status,
			StateLabels: a.StateLabels, CWD: a.CWD, TerminalTitle: a.TitleStripped, Session: sessionID(a),
			Worktree: a.Worktree, LastActive: a.LastActive, StatusSince: a.StatusSince, Instance: a.Instance,
			BlockedOn: s.blockedOnOf(a), StatusNote: a.StatusNote, Setup: a.Setup, Background: s.backgroundOfAgent(a),
			Requests: a.Requests, Taken: a.Taken, Cut: a.Cut, Restart: a.Restart, QuietSince: a.QuietSince, ParkHint: a.ParkHint,
			Chat:  s.chatMarkOf(a, roles),
			Owner: s.ownerIDOf(a),
		}
	}
	return out
}

// sessionID is the id of a's session as browsers see it: the one its host reported, or its session file's name
// without the directory and .jsonl. "" when not known.
func sessionID(a herdr.AgentInfo) string {
	sess := a.AgentSession
	if sess == nil || sess.Value == "" {
		return ""
	}
	if sess.Kind == "path" {
		return strings.TrimSuffix(filepath.Base(sess.Value), ".jsonl")
	}
	return sess.Value
}

// ownerIDOf is the id of the coordinator that owns a (see Owner); "" when a is a coordinator itself or nobody does.
func (s *Server) ownerIDOf(a herdr.AgentInfo) string {
	if s.isCoordinatorID(a.ID) {
		return ""
	}
	if c := s.owningCoordinator(s.ownerOfAgent(a.ID, a.Name)); c != nil {
		return c.AgentID
	}
	return ""
}

func slimHosts(hosts []state.HostStatus) []browserHost {
	out := make([]browserHost, len(hosts))
	for i, h := range hosts {
		out[i] = browserHost{Name: h.Name, Local: h.Local, Status: h.Status, Error: h.Error, Class: h.Class, Since: h.Since, Addr: h.Addr, Version: h.Version, VersionMismatch: h.VersionMismatch, VersionSkew: h.VersionSkew, Agents: h.Agents, NoAgents: h.NoAgents, Role: h.Role, PartOf: h.PartOf, PartIssues: h.PartIssues, RepoDamage: h.RepoDamage, Tmp: h.Tmp, TestRuns: h.TestRuns, TestHistory: h.TestHistory}
	}
	return out
}

func (s *Server) slimEvent(ev state.Event) browserEvent {
	out := browserEvent{Type: ev.Type, Reason: ev.Reason, Kind: ev.Kind, Version: ev.Version}
	if ev.Agents != nil {
		out.Agents = s.slimAgents(ev.Agents)
	}
	if ev.Hosts != nil {
		out.Hosts = slimHosts(ev.Hosts)
	}
	return out
}
