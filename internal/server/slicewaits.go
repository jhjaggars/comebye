package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/version"
)

// Waits that are the hub's (M7). A slice of a plan waits, besides for its
// own plan's earlier slices, for another plan's slice, a date, and a version
// the hub has run for some days (ledger/waits.go). The slice guard
// (sliceGuard) judges every one of them; this file holds what only the hub
// knows: when it first ran each version, and who to tell when a slice that
// waited is ready (or can never be).

// sliceWaits is the hub's state for these waits; its function fields are
// the tests' hooks.
type sliceWaits struct {
	runs *hubRuns
	// now is the clock (nil: time.Now).
	now func() time.Time
	// hostOK says whether the host is up with kind signed in, and if not why
	// (nil: asked of the fleet and the host's settings).
	hostOK func(ctx context.Context, host, kind string) (bool, string)
	// send types a notice into the owner's pane (nil: promptAgent).
	send func(ctx context.Context, a herdr.AgentInfo, text string) error
}

func (w *sliceWaits) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// waitEnv is what the waits of other plans, dates and versions are judged
// against, as of now.
func (s *Server) waitEnv() *ledger.WaitEnv {
	env := &ledger.WaitEnv{Now: s.sw.clock().UTC()}
	if s.ledger != nil {
		env.Plan = func(id string) (ledger.Plan, []ledger.Entry, bool) {
			p, ok := s.ledger.GetPlan(id)
			if !ok {
				return ledger.Plan{}, nil, false
			}
			return p, s.ledger.Members(id), true
		}
	}
	if s.sw.runs != nil {
		env.HubSince = s.sw.runs.Since
	}
	return env
}

// hubRuns is when this hub first ran each version, kept in the state
// directory so a restart keeps it. A version is recorded the first time the
// hub starts on it, unless a newer one was recorded before: a downgrade is
// not a first run. A build with no version number (development) is not
// recorded and never satisfies a wait.
type hubRuns struct {
	mu   sync.Mutex
	path string
	cur  string
	list []HubRun
}

// HubRun is one version the hub has run and when it first did.
type HubRun struct {
	Version  string    `json:"version"`
	FirstRun time.Time `json:"first_run"`
}

func hubRunsPath(dir string) string { return filepath.Join(dir, "hubversions.json") }

// openHubRuns reads the record (path "": in memory) and notes that the hub
// runs current as of now.
func openHubRuns(path, current string, now time.Time) *hubRuns {
	h := &hubRuns{path: path, cur: current}
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			var f struct {
				Versions []HubRun `json:"versions"`
			}
			if err := json.Unmarshal(raw, &f); err != nil {
				log.Printf("hub versions: %s: %v", path, err)
			}
			h.list = f.Versions
		}
	}
	h.note(current, now)
	return h
}

// releaseRE is a version a wait can be judged against: a release (v0.5.99)
// or a build after one as git describe names it (v0.5.99-3-gabc1234).
// A module pseudo-version (v0.5.99-0.2026…), a dirty build and a bare "dev"
// are development builds.
var releaseRE = regexp.MustCompile(`^v?\d+\.\d+\.\d+(-\d+-g[0-9a-f]+)?$`)

func (h *hubRuns) note(v string, now time.Time) {
	if !releaseRE.MatchString(v) {
		return
	}
	for _, r := range h.list {
		if r.Version == v {
			return
		}
		if c, ok := version.Compare(r.Version, v); ok && c > 0 {
			return // a newer one ran before: this is a downgrade, not a first run
		}
	}
	h.list = append(h.list, HubRun{Version: v, FirstRun: now.UTC()})
	h.save()
}

func (h *hubRuns) save() {
	if h.path == "" {
		return
	}
	raw, _ := json.MarshalIndent(map[string]any{"versions": h.list}, "", "  ")
	if err := os.MkdirAll(filepath.Dir(h.path), 0o700); err != nil {
		log.Printf("hub versions: %v", err)
		return
	}
	tmp := h.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Printf("hub versions: %v", err)
		return
	}
	if err := os.Rename(tmp, h.path); err != nil {
		log.Printf("hub versions: %v", err)
	}
}

// Since: the hub runs version min or newer now, and has since this time
// (the first run of the oldest recorded version that is min or newer).
func (h *hubRuns) Since(min string) (time.Time, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := version.Compare(h.cur, min); !releaseRE.MatchString(h.cur) || !ok || c < 0 {
		return time.Time{}, false
	}
	var first time.Time
	found := false
	for _, r := range h.list {
		if c, ok := version.Compare(r.Version, min); ok && c >= 0 && (!found || r.FirstRun.Before(first)) {
			first, found = r.FirstRun, true
		}
	}
	return first, found
}

// List is every version the hub ran, oldest first.
func (h *hubRuns) List() []HubRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := append([]HubRun(nil), h.list...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].FirstRun.Before(out[j].FirstRun) })
	return out
}

// handleHubVersions: GET /api/hub/versions, the version the hub runs and
// when it first ran each (`comebye version --hub`).
func (s *Server) handleHubVersions(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	runs := []HubRun{}
	if s.sw.runs != nil {
		runs = s.sw.runs.List()
	}
	writeJSON(w, map[string]any{"version": s.cfg.Version, "runs": runs})
}

// checkSliceRefs refuses a table whose waits_for name another plan wrongly
// (handlePlanSlices).
func (s *Server) checkSliceRefs(planID string, table []ledger.Slice) error {
	return ledger.CheckSliceRefs(planID, table, s.ledger.GetPlan)
}

// waitsOpenText is what a slice still waits for, in words.
func waitsOpenText(open []ledger.Wait) string { return ledger.WaitTexts(open) }

// ---- the notices ----

// sliceNoticeStep tells each building plan's owner, once, of a slice that
// waited and is ready now (naming a host to start it on), and of a wait
// that can never be met. It is told by the hub, typed into the owner's
// pane: the shepherd's own wake rules do not see it as an event
// (planEventOf), so it adds no second pass.
func (s *Server) sliceNoticeStep(ctx context.Context, agents []herdr.AgentInfo, now time.Time) {
	if s.ledger == nil {
		return
	}
	for _, p := range s.ledger.Plans() {
		if ctx.Err() != nil {
			return
		}
		if !p.ReadyNotices || !p.SlicesFrozen() || p.Cancelled != "" {
			continue
		}
		members := s.ledger.Members(p.ID)
		env := s.waitEnv()
		for _, sl := range p.Slices {
			if !p.SliceApproved(sl.ID) || !sl.HasNewWaits() && len(sl.WaitsFor) == 0 {
				continue
			}
			switch p.SliceState(sl.ID, members) {
			case ledger.SliceHandedOff, ledger.SliceReported, ledger.SliceLanded, ledger.SliceDropped, ledger.SliceProposed:
				continue
			}
			ws := p.SliceWaits(sl.ID, members, env)
			var never []ledger.Wait
			for _, w := range ws {
				if w.Never {
					never = append(never, w)
				}
			}
			switch {
			case len(never) > 0:
				s.noticeSlice(ctx, agents, p, sl, "never", sliceNeverText(p, sl, never))
			case len(ledger.OpenWaits(ws)) == 0 && p.SliceStateIn(env, sl.ID, members) == ledger.SliceReady:
				s.noticeSlice(ctx, agents, p, sl, "ready", s.sliceReadyText(ctx, p, sl))
			}
		}
	}
}

// noticeSlice sends one notice (kind "ready" or "never") of a slice to the
// plan's owner under a send-once key and records it on the plan.
func (s *Server) noticeSlice(ctx context.Context, agents []herdr.AgentInfo, p ledger.Plan, sl ledger.Slice, kind, text string) {
	mark := kind + "/" + sl.ID
	if slices.Contains(p.SliceNoticed, mark) {
		return
	}
	owner, _ := s.planOwner(p)
	if owner == nil || owner.AgentID == "" {
		return
	}
	var to *herdr.AgentInfo
	for i := range agents {
		if agents[i].ID == owner.AgentID {
			to = &agents[i]
		}
	}
	if to == nil || !canTakePrompt(*to) {
		return // not here, or busy: the next tick tries again
	}
	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	out, _, err := s.deliverNotice(sctx, "slice-"+kind+"/"+p.ID+"/"+sl.ID, *to, text, s.sw.send, true)
	if out == outbox.Flying {
		return
	}
	if err != nil && out != outbox.Already {
		if !s.heldFor(err, to.ID, senderLoop) {
			log.Printf("slice notice %s of plan %s to %s: %v", mark, p.ID, to.ID, err)
		}
		return
	}
	if _, _, err := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		if !slices.Contains(q.SliceNoticed, mark) {
			q.SliceNoticed = append(q.SliceNoticed, mark)
		}
		return nil
	}); err != nil {
		log.Printf("plan %s: slice notice record: %v", p.ID, err)
	}
	log.Printf("slice %s of plan %s: owner %s told (%s)", sl.ID, p.ID, to.ID, kind)
}

func sliceNeverText(p ledger.Plan, sl ledger.Slice, never []ledger.Wait) string {
	why := make([]string, len(never))
	for i, w := range never {
		why[i] = w.Why
	}
	return fmt.Sprintf("Comebye (hub notice): slice %s of plan %s (%s) can never become ready: %s. The hub does not treat that wait as met. "+
		"Ask the user what to do: file a new slice with the waits wanted, and a to-do whose option is marked drops=%s, adds=NEWID (a table filed again cannot loosen an approved slice's waits). This notice is sent once.",
		safeText(sl.ID), safeText(p.ID), plainText(sl.Title, 80), plainText(strings.Join(why, "; "), 200), safeText(sl.ID))
}

// sliceReadyText is the notice that slice sl waited and is ready: it names
// a host from the slice's list that is up and signed in, or says that none
// is and why.
func (s *Server) sliceReadyText(ctx context.Context, p ledger.Plan, sl ledger.Slice) string {
	kind := "claude"
	if s.settings != nil {
		if k := s.effective().DefaultKind; k != "" {
			kind = k
		}
	}
	lead := fmt.Sprintf("Comebye (hub notice): slice %s of plan %s (%s) is ready: everything it waited for is met.", safeText(sl.ID), safeText(p.ID), plainText(sl.Title, 80))
	var why []string
	for _, h := range sl.Hosts {
		ok, w := s.hostUsableFor(ctx, h, kind)
		if ok {
			return lead + " Host " + safeText(h) + " is up and " + kindDisplay(kind) + " is signed in there: hand the slice off to it (`comebye handoff --plan " + safeText(p.ID) + " --slice " + safeText(sl.ID) + "`). This notice is sent once."
		}
		why = append(why, safeText(h)+": "+plainText(w, 120))
	}
	if len(sl.Hosts) == 0 {
		return lead + " Its table lists no host: pick one that is up and signed in, then hand the slice off with `comebye handoff --plan " + safeText(p.ID) + " --slice " + safeText(sl.ID) + "`. This notice is sent once."
	}
	return lead + " None of its hosts can take it now (" + strings.Join(why, "; ") + "). Fix that, or hand it off to another host. This notice is sent once, so look at the hosts again yourself."
}

// hostUsableFor says whether host is up and kind is signed in there.
func (s *Server) hostUsableFor(ctx context.Context, host, kind string) (bool, string) {
	if s.sw.hostOK != nil {
		return s.sw.hostOK(ctx, host, kind)
	}
	var hs *struct {
		status, err string
		local       bool
	}
	for _, h := range s.fleet.Hosts() {
		if sameHost(h.Name, host) {
			hs = &struct {
				status, err string
				local       bool
			}{h.Status, h.Error, h.Local}
		}
	}
	switch {
	case hs == nil:
		return false, "the hub does not know this host"
	case hs.local:
		if r := s.readyOf(ctx, kind); !r.Ready {
			return false, r.Message
		}
		return true, ""
	case hs.status != "ok":
		return false, "the host is " + hs.status
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	code, body, err := s.fleet.CallHost(cctx, host, "settings", nil, nil)
	if err != nil || code != http.StatusOK {
		return false, "its sign-in could not be read"
	}
	var v struct {
		AgentReady map[string]agentReady `json:"agent_ready"`
	}
	if json.Unmarshal(body, &v) != nil {
		return false, "its sign-in could not be read"
	}
	r, ok := v.AgentReady[kind]
	switch {
	case !ok:
		return false, kindDisplay(kind) + " is not installed there"
	case !r.Ready:
		return false, r.Message
	}
	return true, ""
}
