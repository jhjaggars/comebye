package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/release"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The release and upgrade routes: the HTTP side of release.go,
// release_deploy.go, release_remote.go and releases.go.

// HeaderCSRF carries the page's CSRF token on the routes that act.
const HeaderCSRF = "X-Comebye-Csrf"

// csrf is an HMAC of the caller's login under a key made at start-up. A page
// gets it from GET /api/release/{id} (same-origin; another site cannot read
// the answer) and sends it back in X-Comebye-Csrf. It stands beside
// http.CrossOriginProtection and the JSON-only rule: three separate reasons
// for a forged cross-site request to fail.
func (s *Server) csrfToken(r *http.Request) string {
	m := hmac.New(sha256.New, s.ro.Rel.Key)
	m.Write([]byte(strings.ToLower(strings.TrimSpace(r.Header.Get("Tailscale-User-Login")))))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Server) csrfOK(r *http.Request) bool {
	got := r.Header.Get(HeaderCSRF)
	return got != "" && hmac.Equal([]byte(got), []byte(s.csrfToken(r)))
}

// relGuard is the common start of the routes that act: user role only (the
// route's own s.auth, repeated), the CSRF header, JSON.
func (s *Server) relGuard(w http.ResponseWriter, r *http.Request, needCSRF bool) bool {
	if callerOf(r).agent() {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "agent_forbidden", "message": "agents cannot release or upgrade"})
		return false
	}
	if needCSRF && !s.csrfOK(r) {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "csrf", "message": "this page's token is missing or stale: reload the page"})
		return false
	}
	return true
}

func relErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSONStatus(w, status, map[string]string{"code": code, "message": msg})
}

// audit records an action in the ledger and the journal. A peer has no
// ledger, so only the journal.
func (s *Server) audit(r *http.Request, e ledger.AuditEvent) {
	e.By = s.by(r, "")
	s.auditBy(e)
}

// auditBy records an action in the ledger and the journal.
func (s *Server) auditBy(e ledger.AuditEvent) {
	e.At = time.Now().UTC()
	if e.Host == "" {
		e.Host = s.fleet.LocalName()
	}
	log.Printf("audit: %s by %s on %s (todo %s): ok=%v %s", e.Action, e.By, e.Host, e.Todo, e.OK, e.Detail)
	if s.ledger != nil {
		if err := s.ledger.AddAudit(e); err != nil {
			log.Printf("audit: ledger: %v", err)
		}
	}
}

// releaseFromAdd handles the release part of POST /api/todos: who may
// raise one, and what it has to hold. It writes the refusal itself.
func (s *Server) releaseFromAdd(w http.ResponseWriter, r *http.Request, b *todoAddBody) (*rollout.TodoRelease, bool) {
	switch {
	case b.Kind != "release" && b.Release == nil:
		return nil, true
	case b.Kind != "release":
		relErr(w, http.StatusBadRequest, "bad_release", "release data goes with kind release")
		return nil, false
	case b.Release == nil:
		relErr(w, http.StatusBadRequest, "bad_release", "a release item needs release.version and release.commit")
		return nil, false
	}
	// Only the user or a recorded coordinator proposes a release; a tagged
	// worker or any other agent may not.
	if c := callerOf(r); c.agent() && (c.tagged || !s.callerIsCoordinator(c)) {
		code := "coordinator_only"
		if c.tagged {
			code = "worker_forbidden"
		}
		relErr(w, http.StatusForbidden, code, "only the user or a coordinator can propose a release")
		return nil, false
	}
	v, c := strings.TrimSpace(b.Release.Version), strings.ToLower(strings.TrimSpace(b.Release.Commit))
	if !release.VersionRE.MatchString(v) {
		relErr(w, http.StatusBadRequest, "bad_release", "the version is vMAJOR.MINOR.PATCH")
		return nil, false
	}
	if !release.CommitRE.MatchString(c) {
		relErr(w, http.StatusBadRequest, "bad_release", "the commit is the full 40-character id (git rev-parse)")
		return nil, false
	}
	// The title is the server's, not an agent's wording.
	b.Question = fmt.Sprintf("Release %s (%s)?", v, c[:7])
	for _, it := range s.todos.List("") {
		if it.Release != nil && it.Release.Version == v {
			relErr(w, http.StatusConflict, "release_exists", "there is an open item for "+v+" already: "+it.ID)
			return nil, false
		}
	}
	return &rollout.TodoRelease{Version: v, Commit: c, State: rollout.RelPending}, true
}

func (s *Server) releaseItem(w http.ResponseWriter, id string) (todo.Todo, bool) {
	it, ok := s.todos.Get(id)
	if !ok || it.Release == nil {
		todoErr(w, todo.ErrTodoNotFound)
		return it, false
	}
	return it, true
}

// handleReleaseView: GET /api/release/{id}. What the page shows: the live
// check of the commit (CI from GitHub, the changes since the last tag), the
// release build once tagged, every host with its version, the audit trail
// and the CSRF token. The Releases tab reads GET /api/releases instead, which
// returns the same view for the current release.
func (s *Server) handleReleaseView(w http.ResponseWriter, r *http.Request) {
	if !s.relReadGuard(w, r) {
		return
	}
	it, ok := s.releaseItem(w, r.PathValue("id"))
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	writeJSON(w, s.releaseViewOf(ctx, r, it, r.URL.Query().Get("refresh") == "1", nil))
}

// relReadGuard is relGuard for the two GETs that run git and gh: a GET is not
// covered by the cross-origin rule, so a page that is not this one cannot have
// it done.
func (s *Server) relReadGuard(w http.ResponseWriter, r *http.Request) bool {
	if !s.relGuard(w, r, false) || s.todoOff(w, r) {
		return false
	}
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
		relErr(w, http.StatusForbidden, "cross_site", "not from another site")
		return false
	}
	return true
}

// releaseViewOf builds what the page shows for one release item. hosts, when
// not nil, is a list the caller already fetched (and marked).
func (s *Server) releaseViewOf(ctx context.Context, r *http.Request, it todo.Todo, refresh bool, hosts []rollout.RelHost) map[string]any {
	cfg := s.cfg.Release
	checkAge, buildAge := rollout.RelCheckTTL, rollout.RelBuildTTL
	if refresh {
		checkAge, buildAge = rollout.RelForceGap, rollout.RelForceGap
	}
	if cfg.Tool != nil && it.Active() && it.Release.State == rollout.RelFailed {
		// A push that went through without being acknowledged left the item
		// failed: if the tag is on origin at this commit, record that.
		if ck, err := s.ro.RelCheck(ctx, asItem(it), checkAge); err == nil && s.ro.ReconcileTagged(asItem(it), ck) {
			it, _ = s.todos.Get(it.ID)
		}
	}
	out := map[string]any{
		"todo": s.todoGone(it), "csrf": s.csrfToken(r),
		"can_tag": cfg.Tool != nil, "simulated": cfg.Simulated,
		"release_host": s.ro.ReleaseHost(),
		"audit":        s.ledger.AuditLog(it.ID),
	}
	var ck *release.Check
	var bd *release.Build
	if cfg.Tool != nil {
		switch {
		case it.Release.State == rollout.RelTagging:
			// While the tag is being pushed the page shows the stored state: a
			// check now would fetch in the clone the push is using.
		case it.Release.State == rollout.RelTagged:
			// A tagged release is shown while it rolls out, whether or not
			// its to-do item is still open.
			b, err := s.ro.RelBuild(ctx, asItem(it), buildAge)
			if err != nil {
				out["build_error"] = err.Error()
			} else {
				out["build"], bd = b, &b
			}
		case it.Active():
			c, err := s.ro.RelCheck(ctx, asItem(it), checkAge)
			if err != nil {
				out["check_error"] = err.Error()
			} else {
				out["check"], ck = c, &c
			}
		}
	}
	out["dry_run"] = cfg.DryRun || s.ro.RemoteDry() // after the check: the release host reports its mode with it
	var dep *rollout.DeployStatus
	var depErr error
	if hosts == nil {
		hosts = s.ro.RelHosts(ctx)
		if it.Release.State == rollout.RelTagged {
			rollout.MarkRollout(hosts, it.Release.Version)
		}
	}
	s.markWakeable(ctx, hosts)
	// The fleet is listed whatever the release's state; only a tagged release
	// has a rollout to track.
	out["hosts"] = hosts
	if it.Release.State == rollout.RelTagged {
		if u := rollout.NotesURL(it.Release); u != "" {
			out["notes_url"] = u
		}
		ro := rollout.RolloutOf(hosts)
		out["rollout"] = ro
		if cfg.Tool != nil {
			// The deploy command lives on the host that owns the clone.
			dctx, dcancel := context.WithTimeout(ctx, 8*time.Second)
			if st, err := s.ro.DeployStatusFor(dctx); err != nil {
				out["deploy_error"] = oneLine(err.Error(), 200)
				depErr = err
			} else if st.Enabled {
				out["deploy"] = st
				dep = &st
				s.ro.SettleDeployAudit(st)
			}
			dcancel()
		}
		out["needs_you"], out["needs_text"] = s.ro.RelNeeds(asItem(it), ck, bd, hosts, ro, dep)
		s.rolloutView(out, it, hosts, dep, depErr)
	} else {
		out["needs_you"], out["needs_text"] = s.ro.RelNeeds(asItem(it), ck, bd, nil, rollout.RelRollout{}, nil)
	}
	return out
}

type approveBody struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// handleReleaseApprove: POST /api/release/{id}/approve {version, commit}.
// The body must repeat what the item holds, the one the page named in its
// confirm step; the preconditions are checked again right now.
func (s *Server) handleReleaseApprove(w http.ResponseWriter, r *http.Request) {
	if !s.relGuard(w, r, true) || s.todoOff(w, r) {
		return
	}
	cfg := s.cfg.Release
	if cfg.Tool == nil {
		relErr(w, http.StatusConflict, "release_disabled", "this host does not tag releases: start comebye with -release-repo <checkout> or -release-host <peer> (or run tools/release/tag by hand)")
		return
	}
	var b approveBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	it, ok := s.releaseItem(w, r.PathValue("id"))
	if !ok {
		return
	}
	if !it.Active() {
		todoErr(w, todo.ErrTodoClosed)
		return
	}
	if b.Version != it.Release.Version || strings.ToLower(b.Commit) != it.Release.Commit {
		relErr(w, http.StatusConflict, "confirm_mismatch", "the version and commit you confirmed are not this item's: reload the page")
		return
	}
	if st := it.Release.State; st != rollout.RelPending && st != rollout.RelFailed {
		relErr(w, http.StatusConflict, "release_state", "this release is already "+st)
		return
	}
	if !s.ro.Rel.Mu.TryLock() {
		relErr(w, http.StatusConflict, "release_busy", "a release is being tagged: wait for it to finish")
		return
	}
	unlock := true
	defer func() {
		if unlock {
			s.ro.Rel.Mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	ck, err := s.ro.RelCheck(ctx, asItem(it), 0)
	if err != nil || !ck.OK {
		why := ck.Problem
		if err != nil {
			why = err.Error()
		}
		s.audit(r, ledger.AuditEvent{Action: "release.refused", Todo: it.ID, Detail: it.Release.Version + " " + it.Release.Commit + ": " + why})
		relErr(w, http.StatusConflict, "precondition_failed", why)
		return
	}
	now := time.Now().UTC()
	by := s.by(r, "")
	// In flight first, so a drop cannot slip in between the state change and
	// the goroutine; cleared if the change fails.
	s.ro.SetTagging(it.ID, true)
	if _, err := s.todos.Mutate(it.ID, func(t *todo.Todo) error {
		if !t.Active() || t.Release == nil || (t.Release.State != rollout.RelPending && t.Release.State != rollout.RelFailed) {
			return todo.ErrTodoClosed
		}
		rel := *t.Release
		rel.State, rel.ApprovedBy, rel.ApprovedAt, rel.Error, rel.Host = rollout.RelTagging, by, &now, "", s.ro.ReleaseHost()
		rollout.CheckRelease(t.ID, t.Release.State, rel.State)
		t.Release = &rel
		return nil
	}); err != nil {
		s.ro.SetTagging(it.ID, false)
		todoErr(w, err)
		return
	}
	s.audit(r, ledger.AuditEvent{Action: "release.approve", Todo: it.ID, Host: s.ro.ReleaseHost(), OK: true, Detail: fmt.Sprintf("%s at %s (dry run %v)", it.Release.Version, it.Release.Commit, cfg.DryRun)})
	unlock = false
	s.spawn(func() { s.ro.TagRelease(asItem(it), by) })
	cur, _ := s.todos.Get(it.ID)
	writeJSONStatus(w, http.StatusAccepted, map[string]any{"todo": s.todoGone(cur)})
}

// handleUpgradeStatus: GET /api/release/upgrade, this host's side: whether
// the app may upgrade it and what the last run did. The hub asks each peer.
func (s *Server) handleUpgradeStatus(w http.ResponseWriter, r *http.Request) {
	if !s.relGuard(w, r, false) {
		return
	}
	writeJSON(w, s.ro.UpgradeStatus())
}

// handleUpgradeLocal: POST /api/release/upgrade {version, rollback?}. The
// peer side of an upgrade, for the hub only: it needs the hub-call marker
// (fleet.HeaderHubCall, set by the hub's own calls and by no browser path)
// and is refused on a host that keeps the ledger, since a hub starts its own
// upgrade through handleHostUpgrade, which needs the page's CSRF token and a
// tagged release whose build passed. User role only, so an agent never
// reaches it either way.
func (s *Server) handleUpgradeLocal(w http.ResponseWriter, r *http.Request) {
	if !s.relGuard(w, r, false) {
		return
	}
	if s.ledger != nil || r.Header.Get(fleet.HeaderHubCall) != "1" {
		relErr(w, http.StatusForbidden, "hub_only", "this route is for a hub upgrading its peer; use the release page")
		return
	}
	var b rollout.UpgradeBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	rec, code, msg := s.ro.StartUpgrade(s.by(r, ""), b.Version, b.Rollback)
	if code != http.StatusAccepted {
		relErr(w, code, msg[0], msg[1])
		return
	}
	writeJSONStatus(w, http.StatusAccepted, map[string]any{"record": rec})
}

type hostUpgradeBody struct {
	Todo     string `json:"todo"`
	Version  string `json:"version"`
	Rollback bool   `json:"rollback,omitempty"`
}

// handleHostUpgrade: POST /api/hosts/{host}/release/upgrade {todo, version,
// rollback?}. The page's button. On the hub: the item must be a tagged
// release whose build is green and whose version the body names, the host
// must be known; then this host starts the run, or the peer is asked to.
func (s *Server) handleHostUpgrade(w http.ResponseWriter, r *http.Request) {
	if !s.relGuard(w, r, true) || s.todoOff(w, r) {
		return
	}
	host := r.PathValue("host")
	var b hostUpgradeBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	it, ok := s.releaseItem(w, b.Todo)
	if !ok {
		return
	}
	if it.Release.State != rollout.RelTagged {
		relErr(w, http.StatusConflict, "not_released", "this release has not been tagged")
		return
	}
	if b.Version != it.Release.Version {
		relErr(w, http.StatusConflict, "confirm_mismatch", "the version you confirmed is not this item's: reload the page")
		return
	}
	local := host == s.fleet.LocalName()
	if !local && !s.fleet.HasPeer(host) {
		relErr(w, http.StatusNotFound, "unknown_host", "no such host")
		return
	}
	// The build gate needs gh and the checkout, so a hub upgrades hosts only
	// with -release-repo set.
	if s.cfg.Release.Tool == nil {
		relErr(w, http.StatusConflict, "release_disabled", "this hub cannot check the release build: start comebye with -release-repo <checkout>")
		return
	}
	{
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		defer cancel()
		if bd, err := s.ro.RelBuild(ctx, asItem(it), 0); err != nil || bd.State != "success" {
			why := "the release build is " + bd.State
			if err != nil {
				why = err.Error()
			}
			s.audit(r, ledger.AuditEvent{Action: "upgrade.refused", Todo: it.ID, Host: host, Detail: b.Version + ": " + why})
			relErr(w, http.StatusConflict, "build_not_green", why)
			return
		}
	}
	if s.rolloutLive() {
		relErr(w, http.StatusConflict, "rollout_active", "a rollout is in progress: pause or cancel it before upgrading a host by hand")
		return
	}
	by := s.by(r, "")
	inner, _ := json.Marshal(rollout.UpgradeBody{Version: b.Version, Rollback: b.Rollback})
	if local {
		rec, code, msg := s.ro.StartUpgrade(by, b.Version, b.Rollback)
		s.auditBy(ledger.AuditEvent{By: by, Action: "upgrade.request", Todo: it.ID, Host: host, OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s rollback=%v -> %d", b.Version, b.Rollback, code)})
		if code != http.StatusAccepted {
			relErr(w, code, msg[0], msg[1])
			return
		}
		writeJSONStatus(w, http.StatusAccepted, map[string]any{"record": rec})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	code, body, err := s.fleet.CallHost(ctx, host, "release-upgrade", url.Values{}, inner)
	s.ro.DropRelHosts()
	if err != nil {
		s.auditBy(ledger.AuditEvent{By: by, Action: "upgrade.request", Todo: it.ID, Host: host, Detail: b.Version + ": " + oneLine(err.Error(), 200)})
		relErr(w, http.StatusBadGateway, "peer_error", "could not reach "+host+": "+oneLine(err.Error(), 200))
		return
	}
	s.auditBy(ledger.AuditEvent{By: by, Action: "upgrade.request", Todo: it.ID, Host: host, OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s rollback=%v -> %d", b.Version, b.Rollback, code)})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

// handleReleases: GET /api/releases[?refresh=1]. The Releases tab: the current
// release in the shape of GET /api/release/{id} (or none), the fleet's
// versions, the history, and whether the user is needed. It also closes any
// release item whose rollout has finished.
func (s *Server) handleReleases(w http.ResponseWriter, r *http.Request) {
	if !s.relReadGuard(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	hosts := s.ro.RelHosts(ctx)
	s.ro.SweepReleasesWith(hosts)
	items := s.ro.ReleaseItems()
	pick, ok := s.ro.PickCurrent(items, hosts, time.Now())
	var cur todo.Todo
	if ok {
		cur, ok = s.todos.Get(pick.ID)
	}
	var out map[string]any
	if ok {
		// pickCurrent marked the hosts for the newest tagged release; the view
		// needs them marked for its own version.
		if cur.Release.State == rollout.RelTagged {
			rollout.MarkRollout(hosts, cur.Release.Version)
		}
		out = s.releaseViewOf(ctx, r, cur, r.URL.Query().Get("refresh") == "1", hosts)
		out["current"] = true
	} else {
		cfg := s.cfg.Release
		out = map[string]any{
			"current": false, "csrf": s.csrfToken(r), "can_tag": cfg.Tool != nil, "simulated": cfg.Simulated,
			"release_host": s.ro.ReleaseHost(), "dry_run": cfg.DryRun || s.ro.RemoteDry(), "hosts": hosts,
			"needs_you": false, "needs_text": "",
		}
	}
	out["history"] = s.ro.ReleaseHistory(items, cur.ID)
	// A live job of another release (a stopped older one, say) is shown too,
	// with its Retry and Cancel: otherwise nothing on the page could end it.
	if s.ro.Rollout != nil {
		if j, has := s.ro.Rollout.Get(); has && j.Live() && (!ok || j.Todo != cur.ID) {
			out["rollout_other"] = j
			if j.State == rollout.RoStopped || j.State == rollout.RoPaused {
				why := " is paused"
				if j.Stop != nil {
					why = " stopped at " + j.Stop.Host + ": " + oneLine(j.Stop.Reason, 120)
				} else if j.State == rollout.RoStopped {
					why = " stopped"
				}
				out["needs_you"], out["needs_text"] = true, "Rollout of "+j.Version+why
			}
		}
	}
	writeJSON(w, out)
}

type dismissBody struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// handleReleaseDismiss: POST /api/release/{id}/dismiss {version, commit}. The
// user abandons a tagged release's rollout: the item is marked dismissed (and
// closed as dropped if still open), the release leaves the tab, the badge and
// the auto-close sweep, and the audit log says who did it. Nothing is undone on
// any host. The user alone, with the page's CSRF token, naming what the page
// showed.
func (s *Server) handleReleaseDismiss(w http.ResponseWriter, r *http.Request) {
	if !s.relGuard(w, r, true) || s.todoOff(w, r) {
		return
	}
	var b dismissBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	it, ok := s.releaseItem(w, r.PathValue("id"))
	if !ok {
		return
	}
	if it.Release.State != rollout.RelTagged {
		relErr(w, http.StatusConflict, "not_released", "only a tagged release can be dismissed; drop a proposal that was never tagged")
		return
	}
	if it.Release.Dismissed {
		relErr(w, http.StatusConflict, "already_dismissed", "this release is already dismissed")
		return
	}
	if b.Version != it.Release.Version || strings.ToLower(b.Commit) != it.Release.Commit {
		relErr(w, http.StatusConflict, "confirm_mismatch", "the version and commit you confirmed are not this item's: reload the page")
		return
	}
	by := s.by(r, "")
	now := time.Now().UTC()
	out, err := s.todos.Mutate(it.ID, func(t *todo.Todo) error {
		if t.Release == nil || t.Release.Dismissed {
			return todo.ErrTodoClosed
		}
		rel := *t.Release
		rel.Dismissed, rel.DismissedBy, rel.DismissedAt = true, by, &now
		t.Release = &rel
		if t.Active() {
			t.State, t.ClosedBy, t.ClosedAt, t.DropReason, t.Notice = todo.TodoDropped, by, &now, "release dismissed", nil
		}
		return nil
	})
	if err != nil {
		todoErr(w, err)
		return
	}
	s.audit(r, ledger.AuditEvent{Action: "release.dismiss", Todo: it.ID, OK: true, Detail: it.Release.Version + ": rollout abandoned by the user; nothing was changed on any host"})
	writeJSON(w, map[string]any{"todo": s.todoGone(out)})
}

// handlePeerDeploy: POST /api/release/deploy {version, todo?, by?}. Starts
// the deploy command, after checking for itself that the version's Release
// build passed: a forged call cannot deploy a version that was never built.
func (s *Server) handlePeerDeploy(w http.ResponseWriter, r *http.Request) {
	if !s.peerRelGuard(w, r) {
		return
	}
	var b rollout.DeployReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	b.Version = strings.TrimSpace(b.Version)
	if !release.VersionRE.MatchString(b.Version) {
		relErr(w, http.StatusBadRequest, "bad_release", "the version is vMAJOR.MINOR.PATCH")
		return
	}
	if !s.ro.DeployEnabled() {
		relErr(w, http.StatusConflict, "deploy_disabled", "this host has no deploy command: start comebye with -release-deploy-cmd")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	if bd, err := s.cfg.Release.Tool.Build(ctx, b.Version); err != nil || bd.State != "success" {
		why := "the release build is " + bd.State
		if err != nil {
			why = oneLine(err.Error(), 300)
		}
		s.audit(r, ledger.AuditEvent{Action: "deploy.refused", Todo: b.Todo, Detail: b.Version + ": " + why})
		relErr(w, http.StatusConflict, "build_not_green", why)
		return
	}
	by := s.by(r, "")
	if hub := oneLine(b.By, 80); hub != "" && !strings.EqualFold(hub, by) {
		by = fmt.Sprintf("%s (hub says: by %s)", by, hub) // said once when both are the same person
	}
	rec, code, msg := s.ro.StartDeployLocal(by, b.Todo, b.Version)
	s.audit(r, ledger.AuditEvent{Action: "deploy.request", Todo: b.Todo, OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s -> %d", b.Version, code)})
	if code != http.StatusAccepted {
		relErr(w, code, msg[0], msg[1])
		return
	}
	writeJSONStatus(w, http.StatusAccepted, map[string]any{"record": rec})
}

// handlePeerDeployStatus: GET /api/release/deploy.
func (s *Server) handlePeerDeployStatus(w http.ResponseWriter, r *http.Request) {
	if !s.peerRelGuard(w, r) {
		return
	}
	writeJSON(w, s.ro.DeployStatusLocal())
}

type deployBody struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// handleReleaseDeploy: POST /api/release/{id}/deploy {version, commit}.
func (s *Server) handleReleaseDeploy(w http.ResponseWriter, r *http.Request) {
	if !s.relGuard(w, r, true) || s.todoOff(w, r) {
		return
	}
	cfg := s.cfg.Release
	if cfg.Tool == nil {
		relErr(w, http.StatusConflict, "release_disabled", "this hub cannot check the release build: start comebye with -release-repo or -release-host")
		return
	}
	var b deployBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	it, ok := s.releaseItem(w, r.PathValue("id"))
	if !ok {
		return
	}
	// A tagged release is deployed while it rolls out, whether or not its
	// item is still open.
	if it.Release.State != rollout.RelTagged {
		if !it.Active() {
			todoErr(w, todo.ErrTodoClosed)
			return
		}
		relErr(w, http.StatusConflict, "not_released", "this release has not been tagged")
		return
	}
	if b.Version != it.Release.Version || strings.ToLower(b.Commit) != it.Release.Commit {
		relErr(w, http.StatusConflict, "confirm_mismatch", "the version and commit you confirmed are not this item's: reload the page")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	if bd, err := s.ro.RelBuild(ctx, asItem(it), 0); err != nil || bd.State != "success" {
		why := "the release build is " + bd.State
		if err != nil {
			why = err.Error()
		}
		s.audit(r, ledger.AuditEvent{Action: "deploy.refused", Todo: it.ID, Detail: b.Version + ": " + why})
		relErr(w, http.StatusConflict, "build_not_green", why)
		return
	}
	if s.rolloutLive() {
		relErr(w, http.StatusConflict, "rollout_active", "a rollout is in progress and does the hub wave itself: pause or cancel it first")
		return
	}
	by := s.by(r, "")
	if cfg.Host == "" {
		rec, code, msg := s.ro.StartDeployLocal(by, it.ID, b.Version)
		s.auditBy(ledger.AuditEvent{By: by, Action: "deploy.request", Todo: it.ID, Host: s.ro.ReleaseHost(), OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s -> %d", b.Version, code)})
		if code != http.StatusAccepted {
			relErr(w, code, msg[0], msg[1])
			return
		}
		writeJSONStatus(w, http.StatusAccepted, map[string]any{"record": rec})
		return
	}
	inner, _ := json.Marshal(rollout.DeployReq{Version: b.Version, Todo: it.ID, By: by})
	code, body, err := s.fleet.CallHost(ctx, cfg.Host, "release-deploy", url.Values{}, inner)
	s.ro.DropRelHosts()
	if err != nil {
		s.auditBy(ledger.AuditEvent{By: by, Action: "deploy.request", Todo: it.ID, Host: cfg.Host, Detail: b.Version + ": " + oneLine(err.Error(), 200)})
		relErr(w, http.StatusBadGateway, "peer_error", "could not reach "+cfg.Host+": "+oneLine(err.Error(), 200))
		return
	}
	s.auditBy(ledger.AuditEvent{By: by, Action: "deploy.request", Todo: it.ID, Host: cfg.Host, OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s -> %d", b.Version, code)})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

// peerRelGuard is the start of the peer routes: the user role only (the
// route's own s.auth, repeated; an agent token, a forwarded peer agent and a
// tagged node never get this far), the hub's own call (fleet.HeaderHubCall,
// which no browser forward carries) and a host that keeps no ledger, i.e. a
// peer: a hub or a standalone instance never runs another host's tagging for
// a caller that merely adds the header. The marker is a guard, not
// authentication: whoever can present the hub device owner's login can add
// it. What bounds that is in the script (CI-green commit of main, newer than
// the last tag, origin pinned) and in docs/security.md.
func (s *Server) peerRelGuard(w http.ResponseWriter, r *http.Request) bool {
	if !s.relGuard(w, r, false) {
		return false
	}
	if s.ledger != nil || r.Header.Get(fleet.HeaderHubCall) != "1" {
		relErr(w, http.StatusForbidden, "hub_only", "this route is for a hub tagging through its peer; use the release page")
		return false
	}
	if s.cfg.Release.Tool == nil {
		relErr(w, http.StatusConflict, "release_disabled", "this host does not tag releases: start comebye with -release-repo <dedicated clone>")
		return false
	}
	return true
}

func (s *Server) peerRelBody(w http.ResponseWriter, r *http.Request) (rollout.PeerRelReq, bool) {
	var b rollout.PeerRelReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return b, false
	}
	b.Commit = strings.ToLower(strings.TrimSpace(b.Commit))
	b.Version = strings.TrimSpace(b.Version)
	if !release.VersionRE.MatchString(b.Version) {
		relErr(w, http.StatusBadRequest, "bad_release", "the version is vMAJOR.MINOR.PATCH")
		return b, false
	}
	if !release.CommitRE.MatchString(b.Commit) {
		relErr(w, http.StatusBadRequest, "bad_release", "the commit is the full 40-character id")
		return b, false
	}
	return b, true
}

// handlePeerCheck: POST /api/release/check. Read-only (git fetch and gh run
// list), so it only goes to the journal when it cannot run.
func (s *Server) handlePeerCheck(w http.ResponseWriter, r *http.Request) {
	if !s.peerRelGuard(w, r) {
		return
	}
	b, ok := s.peerRelBody(w, r)
	if !ok {
		return
	}
	// A check runs git fetch in the clone a tagging is using: not meanwhile.
	if s.ro.Rel.PeerTagging.Load() {
		relErr(w, http.StatusConflict, "release_busy", "a release is being tagged here: wait for it to finish")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 95*time.Second)
	defer cancel()
	ck, err := s.cfg.Release.Tool.Check(ctx, b.Version, b.Commit)
	out := rollout.PeerCheckResp{Check: ck, DryRun: s.cfg.Release.DryRun}
	if err != nil {
		out.Error = oneLine(err.Error(), 600)
		s.audit(r, ledger.AuditEvent{Action: "release.check_failed", Detail: b.Version + " " + b.Commit + ": " + oneLine(err.Error(), 300)})
	}
	writeJSON(w, out)
}

// handlePeerTag: POST /api/release/tag. Tags and pushes, under this host's
// credentials, one at a time. The push is not tied to the hub's connection: a
// hub that gives up waiting does not leave a half-finished push behind; the
// next try then finds the tag on origin (or none) and says so.
func (s *Server) handlePeerTag(w http.ResponseWriter, r *http.Request) {
	if !s.peerRelGuard(w, r) {
		return
	}
	b, ok := s.peerRelBody(w, r)
	if !ok {
		return
	}
	if !s.ro.Rel.Mu.TryLock() {
		relErr(w, http.StatusConflict, "release_busy", "a release is being tagged here: wait for it to finish")
		return
	}
	defer s.ro.Rel.Mu.Unlock()
	s.ro.Rel.PeerTagging.Store(true)
	defer s.ro.Rel.PeerTagging.Store(false)
	cfg := s.cfg.Release
	dry := cfg.DryRun || b.DryRun
	claim := fmt.Sprintf("(hub says: todo %s, by %s)", oneLine(b.Todo, 40), oneLine(b.By, 80))
	res, err := cfg.Tool.Tag(context.WithoutCancel(r.Context()), b.Version, b.Commit, dry)
	ev := ledger.AuditEvent{}
	switch {
	case err != nil:
		ev.Action, ev.Detail = "release.failed", b.Version+": "+oneLine(err.Error(), 300)+" "+claim
	case dry:
		ev.Action, ev.OK, ev.Detail = "release.dry_run", true, b.Version+": nothing tagged "+claim
	default:
		ev.Action, ev.OK, ev.Detail = "release.tagged", true, b.Version+" at "+b.Commit+" "+res.RunURL+" "+claim
	}
	s.audit(r, ev)
	if err != nil {
		relErr(w, http.StatusInternalServerError, "tag_failed", oneLine(err.Error(), 600))
		return
	}
	writeJSON(w, rollout.PeerTagResp{Result: res, DryRun: dry})
}

// handlePeerBuild: GET /api/release/build?version=. The Release workflow run
// of a tag, as gh reports it.
func (s *Server) handlePeerBuild(w http.ResponseWriter, r *http.Request) {
	if !s.peerRelGuard(w, r) {
		return
	}
	v := r.URL.Query().Get("version")
	if !release.VersionRE.MatchString(v) {
		relErr(w, http.StatusBadRequest, "bad_release", "the version is vMAJOR.MINOR.PATCH")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	bd, err := s.cfg.Release.Tool.Build(ctx, v)
	if err != nil {
		relErr(w, http.StatusBadGateway, "build_failed", oneLine(err.Error(), 300))
		return
	}
	writeJSON(w, bd)
}
