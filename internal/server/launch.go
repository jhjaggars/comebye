package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/pages"
	"github.com/jhjaggars/comebye/internal/playbook"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/statusline"
)

// Launching: the app can start a new agent in a directory on a host. The
// directory must lie inside one of the host's launch roots (-launch-root,
// default ~/code), checked after resolving symlinks, so a phone can browse
// and start agents in your checkouts but nowhere else on the machine.
//
// A launch opens a new herdr workspace in the directory (unfocused, so the
// terminal you are sitting at stays put), starts the agent in its shell
// pane with agent.start (which answers once the agent is ready for input),
// and submits the first prompt, if any.

const (
	// maxDirEntries caps one directory listing.
	maxDirEntries = 300
	// maxRecentDirs caps the "recent" directories in the launch options.
	maxRecentDirs = 10
	// launchStartTimeout is herdr's wait for the agent to become ready;
	// launchTimeout bounds the whole launch request.
	launchStartTimeout = 60 * time.Second
	launchTimeout      = 90 * time.Second
	// maxLaunchPrompt matches the prompt endpoint's body cap.
	maxLaunchPrompt = 1 << 20
)

// agentNameRe is herdr's rule for agent names.
var agentNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// kindExecutables lists, per kind, executables besides the kind's own
// name that mean it is installed (herdr's detection aliases).
var kindExecutables = map[string][]string{
	"agy":    {"antigravity"},
	"cursor": {"cursor-agent"},
	"kiro":   {"kiro-cli"},
	"muse":   {"muse-cli"},
}

// userBinDirs are searched besides PATH: a systemd user unit's PATH is
// minimal, while agents are usually installed per user. Entries may hold
// glob patterns: node version managers keep one bin directory per node
// version (npm -g installs land there).
var userBinDirs = []string{
	"~/.local/bin", "~/.npm-global/bin", "~/.bun/bin", "~/go/bin", "~/.cargo/bin", "/usr/local/bin", "/opt/homebrew/bin",
	"~/.nvm/versions/node/*/bin", "~/.local/share/fnm/node-versions/*/installation/bin", "~/.fnm/node-versions/*/installation/bin",
	"~/.local/share/mise/installs/node/*/bin", "~/.local/share/mise/shims", "~/.asdf/shims", "~/.volta/bin",
	"~/.opencode/bin", "~/.local/share/pnpm", "~/.yarn/bin", "/home/linuxbrew/.linuxbrew/bin", "/snap/bin",
}

// installed reports whether an executable named name is on PATH or in one
// of userBinDirs.
func installed(name string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	home, _ := os.UserHomeDir()
	return inDirs(name, home, userBinDirs)
}

// lookExec is the path of the executable named name on PATH or in one of
// userBinDirs, "" when it is in neither.
func lookExec(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	return findInDirs(name, home, userBinDirs)
}

// FindExec is lookExec, for main.
func FindExec(name string) string { return lookExec(name) }

// AgentPath is the PATH for an agent that comebye starts itself: this process's,
// and the directories where a user's programs are that it lacks. An agent in
// herdr has its shell's.
func AgentPath() string {
	home, _ := os.UserHomeDir()
	dirs := filepath.SplitList(os.Getenv("PATH"))
	for _, d := range userBinDirs {
		if rest, ok := strings.CutPrefix(d, "~/"); ok {
			if home == "" {
				continue
			}
			d = filepath.Join(home, rest)
		}
		ms, _ := filepath.Glob(d)
		for _, m := range ms {
			if fi, err := os.Stat(m); err == nil && fi.IsDir() && !slices.Contains(dirs, m) {
				dirs = append(dirs, m)
			}
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

// inDirs reports whether an executable file name is in one of dirs ("~/"
// is home; glob patterns are expanded).
func inDirs(name, home string, dirs []string) bool {
	return findInDirs(name, home, dirs) != ""
}

// findInDirs is inDirs returning the executable's path ("" when absent).
func findInDirs(name, home string, dirs []string) string {
	for _, d := range dirs {
		if rest, ok := strings.CutPrefix(d, "~/"); ok {
			if home == "" {
				continue
			}
			d = filepath.Join(home, rest)
		}
		matches := []string{d}
		if strings.ContainsAny(d, "*?[") {
			matches, _ = filepath.Glob(d)
		}
		for _, m := range matches {
			if fi, err := os.Stat(filepath.Join(m, name)); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
				return filepath.Join(m, name)
			}
		}
	}
	return ""
}

// launchRoots returns the configured roots that exist, symlinks resolved,
// without duplicates. Checked per request, so a root created later counts.
func (s *Server) launchRoots() []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range s.cfg.LaunchRoots {
		if !filepath.IsAbs(r) {
			continue
		}
		p, err := filepath.EvalSymlinks(r)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// within reports whether path p (clean, absolute) is root or below it.
func within(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func withinAny(p string, roots []string) bool {
	for _, r := range roots {
		if within(p, r) {
			return true
		}
	}
	return false
}

// launchError is a refused launch request.
type launchError struct {
	status        int
	code, message string
	// workspace is a workspace the failed request left open, if any.
	workspace string
	// kind and reason say which agent kind is not ready, and why, for a
	// refusal with code agent_not_ready (readiness.go).
	kind, reason string
}

// resolveLaunchDir resolves p to a real directory inside one of roots.
// Paths that do not resolve are reported as missing only when they would
// lie inside a root, so the answers say nothing about the rest of the disk.
func resolveLaunchDir(p string, roots []string) (string, *launchError) {
	if p == "" {
		return "", &launchError{status: http.StatusBadRequest, code: "bad_path", message: "a directory is required"}
	}
	if !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", &launchError{status: http.StatusBadRequest, code: "bad_path", message: "the directory must be an absolute path"}
	}
	clean := filepath.Clean(p)
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		if withinAny(clean, roots) {
			return "", &launchError{status: http.StatusNotFound, code: "not_found", message: "no such directory"}
		}
		return "", &launchError{status: http.StatusForbidden, code: "outside_roots", message: "that directory is outside the launch roots"}
	}
	if !withinAny(real, roots) {
		return "", &launchError{status: http.StatusForbidden, code: "outside_roots", message: "that directory is outside the launch roots"}
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return "", &launchError{status: http.StatusBadRequest, code: "not_a_directory", message: "not a directory"}
	}
	return real, nil
}

func writeLaunchError(w http.ResponseWriter, e *launchError) {
	body := map[string]string{"code": e.code, "message": e.message}
	if e.workspace != "" {
		body["workspace_id"] = e.workspace
	}
	if e.kind != "" {
		body["kind"], body["reason"] = e.kind, e.reason
	}
	writeJSONStatus(w, e.status, body)
}

// homeLabel shows p with the home directory as ~.
func homeLabel(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || home == "/" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+"/"); ok {
		return "~/" + rest
	}
	return p
}

// isGitDir reports whether dir is a git checkout (.git is a directory, or
// a file in a linked worktree).
func isGitDir(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// launchDir is one directory offered in the launch sheet.
type launchDir struct {
	Name  string `json:"name,omitempty"`
	Path  string `json:"path"`
	Label string `json:"label,omitempty"`
	Git   bool   `json:"git"`
}

// localAgents is the local host's cached agent list (none without a
// manager, in tests).
func (s *Server) localAgents() []herdr.AgentInfo {
	if s.manager == nil {
		return nil
	}
	return s.manager.Agents()
}

// launchKinds returns the herdr agent kinds that can be launched here:
// those installed on this host plus those already running on it (proof
// enough that they work), in herdr's order, plus those that worked within
// the last 90 days (kinds.json) even if they cannot be found now.
func (s *Server) launchKinds(running []herdr.AgentInfo) []string {
	kinds, _ := s.launchKindsDetail(running)
	return kinds
}

// launchKindsDetail is launchKinds, and the kinds that are offered only
// because they worked before.
func (s *Server) launchKindsDetail(running []herdr.AgentInfo) (kinds []string, remembered map[string]bool) {
	have := map[string]bool{}
	for _, a := range running {
		have[a.Agent] = true
	}
	find := s.findExec
	if find == nil {
		find = installed
	}
	now := time.Now()
	remembered = map[string]bool{}
	for _, k := range herdr.LaunchKinds {
		ok := have[k] || find(k)
		for _, alt := range kindExecutables[k] {
			ok = ok || find(alt)
		}
		if ok {
			s.kinds.remember(k, now)
		} else if s.kinds.recalled(k, now) {
			ok, remembered[k] = true, true
		}
		if ok {
			kinds = append(kinds, k)
		}
	}
	if allowed := s.effective().AllowedKinds; len(allowed) > 0 {
		kinds = slices.DeleteFunc(kinds, func(k string) bool { return !slices.Contains(allowed, k) })
	}
	return kinds, remembered
}

// defaultKind is the kind most running agents here use, else the first.
func defaultKind(kinds []string, running []herdr.AgentInfo) string {
	if len(kinds) == 0 {
		return ""
	}
	n := map[string]int{}
	for _, a := range running {
		n[a.Agent]++
	}
	best := kinds[0]
	for _, k := range kinds {
		if n[k] > n[best] {
			best = k
		}
	}
	return best
}

// recentDirs returns the distinct working directories of this host's
// agents that lie inside the roots, most recently active first.
func recentDirs(running []herdr.AgentInfo, roots []string) []launchDir {
	agents := append([]herdr.AgentInfo(nil), running...)
	sort.SliceStable(agents, func(i, j int) bool {
		a, b := agents[i].LastActive, agents[j].LastActive
		if a == nil || b == nil {
			return a != nil
		}
		return a.After(*b)
	})
	out := []launchDir{}
	seen := map[string]bool{}
	for _, a := range agents {
		if a.CWD == "" || !filepath.IsAbs(a.CWD) {
			continue
		}
		p, err := filepath.EvalSymlinks(a.CWD)
		if err != nil || seen[p] || !withinAny(p, roots) {
			continue
		}
		seen[p] = true
		out = append(out, launchDir{Name: filepath.Base(p), Path: p, Label: homeLabel(p), Git: isGitDir(p)})
		if len(out) == maxRecentDirs {
			break
		}
	}
	return out
}

// handleLaunchOptions tells the launch sheet what it can offer on this
// host: whether launching is on, the roots, the agent kinds and the
// directories agents recently ran in.
func (s *Server) handleLaunchOptions(w http.ResponseWriter, r *http.Request) {
	running := s.localAgents()
	roots := s.launchRoots()
	resp := map[string]any{"enabled": false, "roots": []launchDir{}, "kinds": []string{}, "default_kind": "", "recent": []launchDir{}}
	switch {
	case len(s.cfg.LaunchRoots) == 0:
		resp["reason"] = "launching is turned off on this host"
	case len(roots) == 0:
		labels := make([]string, len(s.cfg.LaunchRoots))
		for i, r := range s.cfg.LaunchRoots {
			labels[i] = homeLabel(r)
		}
		resp["reason"] = "no launch root exists on this host (" + strings.Join(labels, ", ") + ")"
	default:
		kinds := s.launchKinds(running)
		rootDirs := make([]launchDir, len(roots))
		for i, p := range roots {
			rootDirs[i] = launchDir{Name: homeLabel(p), Path: p, Label: homeLabel(p), Git: isGitDir(p)}
		}
		resp["enabled"] = len(kinds) > 0
		if len(kinds) == 0 {
			resp["reason"] = "no supported agent is installed on this host"
		}
		resp["roots"] = rootDirs
		resp["kinds"] = kinds
		resp["default_kind"] = defaultKind(kinds, running)
		if eff := s.effective(); eff.DefaultKind != "" && slices.Contains(kinds, eff.DefaultKind) {
			resp["default_kind"] = eff.DefaultKind
			resp["default_source"] = eff.DefaultSource
		}
		if dk, _ := resp["default_kind"].(string); dk != "" {
			// What a start of that kind uses without a choice: the app preselects it.
			if ks, ok := s.settings.get().Kinds[dk]; ok {
				if ks.Model != "" {
					resp["default_model"] = ks.Model
				}
				if ks.Thinking != "" && dk == "pi" {
					resp["default_thinking"] = ks.Thinking
				}
			}
		}
		resp["kind_settings"] = s.settings.get().Kinds
		resp["model_kinds"] = modelKinds // the kinds the app offers a model picker for
		resp["recent"] = recentDirs(running, roots)
		if d := s.coordinatorDir(); d != "" {
			resp["coordinator_dir"] = homeLabel(d)
		}
	}
	writeJSON(w, resp)
}

// handleLaunchDirs lists the subdirectories of ?path= (inside a launch
// root), or the roots themselves without one. Hidden directories are left
// out, and so are symlinks that lead outside the roots.
func (s *Server) handleLaunchDirs(w http.ResponseWriter, r *http.Request) {
	roots := s.launchRoots()
	if len(roots) == 0 {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "launch_disabled", "message": "launching is not available on this host"})
		return
	}
	p := r.URL.Query().Get("path")
	if p == "" {
		entries := make([]launchDir, len(roots))
		for i, root := range roots {
			entries[i] = launchDir{Name: homeLabel(root), Path: root, Git: isGitDir(root)}
		}
		writeJSON(w, map[string]any{"path": "", "entries": entries})
		return
	}
	dir, lerr := resolveLaunchDir(p, roots)
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	list, err := os.ReadDir(dir)
	if err != nil {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "unreadable", "message": "cannot read that directory"})
		return
	}
	entries := []launchDir{}
	for _, e := range list {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		switch {
		case e.IsDir():
		case e.Type()&os.ModeSymlink != 0:
			// Offered only if it leads to a directory the app may open.
			real, err := filepath.EvalSymlinks(full)
			if err != nil || !withinAny(real, roots) {
				continue
			}
			if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
				continue
			}
		default:
			continue
		}
		entries = append(entries, launchDir{Name: name, Path: full})
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if a != b {
			return a < b
		}
		return entries[i].Name < entries[j].Name
	})
	truncated := len(entries) > maxDirEntries
	if truncated {
		entries = entries[:maxDirEntries]
	}
	for i := range entries {
		entries[i].Git = isGitDir(entries[i].Path)
	}
	resp := map[string]any{"path": dir, "label": homeLabel(dir), "git": isGitDir(dir), "entries": entries, "truncated": truncated}
	// The parent is offered while it is still inside a root; above a root
	// the app goes back to the list of roots.
	if parent := filepath.Dir(dir); parent != dir && withinAny(parent, roots) {
		resp["parent"] = parent
	}
	writeJSON(w, resp)
}

// launchBody is the JSON body of a launch request.
type launchBody struct {
	Dir    string `json:"dir"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
	// Model and Thinking choose the agent's model (and pi's thinking
	// level); empty is the agent's own default.
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// Coordinator: the "Coordinator" preset. The agent starts in the
	// coordinator directory (Dir is ignored; it need not be in a launch
	// root), is named coordinator (or coordinator-N), gets the harness's
	// permission arguments and a first prompt pointing it at the
	// playbook, and is recorded as a coordinator on the hub.
	Coordinator bool `json:"coordinator"`
	// NewCoordinator, with Coordinator, makes one more coordinator (comebye
	// coordinator new): Name is required, Dir (inside a launch root) is where
	// it works, default <state>/coordinators/<name>. Its first prompt says
	// it is one of several.
	NewCoordinator bool `json:"new_coordinator,omitempty"`
	// Scope, with Coordinator, is its scope (scope.go: all, work, personal,
	// project:NAME, read-only), checked on the hub against the host's and
	// the model's side before anything starts. Empty: no scope, which is
	// read-only once labels exist.
	Scope string `json:"scope,omitempty"`
	// Chat is a Page id: the "Chat about this" helper (chat.go). The agent
	// starts in a fresh scratch directory under <state>/chats (Dir is
	// ignored; it need not be in a launch root), read-only where the
	// harness has a mode for it.
	Chat string `json:"chat,omitempty"`
	// ChatWritable, with Chat, is the user's explicit "start it anyway" for a
	// kind with no read-only mode. Only the user may send it.
	ChatWritable bool `json:"chat_writable,omitempty"`
	// Trust is the user's yes to starting a streamed claude in a folder this
	// host has not seen (409 folder_not_trusted without it, claudetrust.go).
	Trust bool `json:"trust,omitempty"`
}

// coordinatorDir is where the Coordinator preset starts agents, symlinks
// resolved ("" when unknown).
func (s *Server) coordinatorDir() string {
	d := s.cfg.CoordinatorDir
	if d == "" || d == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		d = home
	}
	if !filepath.IsAbs(d) {
		return ""
	}
	real, err := filepath.EvalSymlinks(d)
	if err != nil {
		return ""
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return ""
	}
	return real
}

// handleLaunch starts a new agent: a fresh workspace in the directory, the
// agent started in its pane, then the first prompt. A failure after the
// workspace exists leaves it open (with its shell) for the user to look
// at, and says so.
func (s *Server) handleLaunch(w http.ResponseWriter, r *http.Request) {
	var body launchBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLaunchPrompt+64<<10)).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if body.ChatWritable && callerOf(r).agent() {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "chat_override_user_only", "message": "only the user can start a helper that is not read-only"})
		return
	}
	if f := s.checkLaunch(r.Context(), s.fleet.LocalName(), body); f != nil {
		writeSideRefusal(w, f)
		return
	}
	var scope *Scope
	if s.roles != nil { // the hub records the role, so it checks the scope
		var ok bool
		if scope, ok = s.launchScope(w, r, s.fleet.LocalName(), body); !ok {
			return
		}
	}
	roots := s.launchRoots()
	if len(roots) == 0 {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "launch_disabled", "message": "launching is not available on this host"})
		return
	}
	s.holdIdle("launch", inFlightHold, "a launch") // work in flight (R2)
	var dir string
	switch {
	case body.Chat != "":
		if !pages.PageIDRE.MatchString(body.Chat) || body.Coordinator {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_chat", "message": "chat takes a Page id"})
			return
		}
		if s.cfg.StateDir == "" {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "no_state_dir", "message": "this host keeps no state directory, so it has no place for a chat's scratch directory"})
			return
		}
	case body.Coordinator && body.NewCoordinator:
		name := strings.TrimSpace(body.Name)
		if !agentNameRe.MatchString(name) {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_name", "message": "a new coordinator needs a name: lowercase letters, digits, - and _, starting with a letter (at most 32)"})
			return
		}
		if body.Dir != "" {
			var lerr *launchError
			if dir, lerr = resolveLaunchDir(body.Dir, roots); lerr != nil {
				writeLaunchError(w, lerr)
				return
			}
		} else {
			if s.cfg.StateDir == "" {
				writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "no_state_dir", "message": "this host keeps no state directory, so it has no default place for a coordinator: pass a directory"})
				return
			}
			dir = filepath.Join(s.cfg.StateDir, "coordinators", name)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "coordinator_dir", "message": "could not make the coordinator's directory: " + err.Error()})
				return
			}
			if real, err := filepath.EvalSymlinks(dir); err == nil {
				dir = real
			}
		}
	case body.Coordinator:
		// The one launch outside the roots: a fixed directory from the
		// server's configuration, never one from the request.
		if dir = s.coordinatorDir(); dir == "" {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "no_coordinator_dir", "message": "the coordinator directory (-coordinator-dir) does not exist on this host"})
			return
		}
	default:
		var lerr *launchError
		if dir, lerr = resolveLaunchDir(body.Dir, roots); lerr != nil {
			writeLaunchError(w, lerr)
			return
		}
	}
	running := s.localAgents()
	choice, lerr := s.chooseAgent(r.Context(), body.Kind, body.Model, body.Thinking, "", running)
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	// Never start an agent into its login or first-run screen (readiness.go).
	if lerr := s.notReadyError(r.Context(), choice.Kind); lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	kind := choice.Kind
	chatWritable := false
	if body.Chat != "" {
		if why := chatKindRefusal(kind); why != "" && !body.ChatWritable {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "chat_no_readonly", "message": why})
			return
		} else if why != "" {
			chatWritable = true
		}
	}
	name := strings.TrimSpace(body.Name)
	named := name != ""
	if named && !agentNameRe.MatchString(name) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_name", "message": "names are lowercase letters, digits, - and _, starting with a letter (at most 32)"})
		return
	}
	if len(body.Prompt) > maxLaunchPrompt {
		writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "prompt_too_large", "message": "the prompt is too long"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), launchTimeout)
	defer cancel()
	// Names must be unique among live agents: check herdr itself rather
	// than the cache, which may lag a launch made a moment ago.
	live, err := s.drivers.Fallback().List(ctx)
	if err != nil {
		writeError(w, err)
		return
	}
	taken := map[string]bool{}
	for _, a := range live {
		if a.Name != "" {
			taken[a.Name] = true
		}
	}
	s.streamNames(ctx, taken)
	switch {
	case !named && body.Chat != "":
		name = defaultAgentName(RoleChat, func(n string) bool { return taken[n] })
	case !named && body.Coordinator:
		name = defaultAgentName(RoleCoordinator, func(n string) bool { return taken[n] })
	case !named:
		name = defaultAgentName(dir, func(n string) bool { return taken[n] })
	case taken[name]:
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "agent_name_taken", "message": "an agent named " + name + " is already running"})
		return
	}
	// The model comes first: claude's --allowedTools swallows what follows.
	args := choice.Args
	var coordWarnings []string
	if body.Coordinator {
		// The reset hook's settings (installed with `comebye coordinator
		// install-hook`) go before --allowedTools, which swallows what follows.
		if kind == "claude" && s.cfg.StateDir != "" {
			if p := filepath.Join(s.cfg.StateDir, "coordinator", playbook.HookSettingsName); fileExists(p) {
				args = append(args, "--settings", p)
			} else if body.NewCoordinator {
				coordWarnings = append(coordWarnings, "the coordinator reset hook is not installed on this host, so this coordinator cannot be given a fresh start: run `comebye coordinator install-hook` there, then start it again")
			}
		}
		args = append(append(args, playbook.AgentArgs(kind, name)...), s.cfg.CoordinatorArgs[kind]...)
		if strings.TrimSpace(body.Prompt) == "" {
			if body.NewCoordinator {
				body.Prompt = playbook.NewFirstPrompt(kind, name)
			} else {
				body.Prompt = playbook.FirstPrompt(kind)
			}
		}
	}

	if s.streamsKind(kind) && body.Chat == "" {
		// As the stream setting says: a holder, no herdr pane (stream.go).
		// A coordinator's own directory is comebye's, not a folder to ask about.
		_, own := s.coordDirOf(dir)
		if kind == "claude" {
			if lerr := s.askFolderTrust(ctx, dir, body.Trust || own && body.Coordinator); lerr != nil {
				writeLaunchError(w, lerr)
				return
			}
		}
		var more func(string, map[string]any)
		if body.Coordinator {
			more = func(id string, resp map[string]any) {
				if w := s.coordinatorLaunched(id, name, s.by(r, ""), scope, coordWarnings, resp); len(w) > 0 {
					resp["warnings"] = append(append([]string(nil), choice.Warnings...), w...)
				}
			}
		}
		s.launchStreamed(w, ctx, kind, name, dir, args, body.Prompt, choice, more)
		return
	}

	if body.Chat != "" {
		// A fresh directory for each chat: nothing in it to damage, no
		// branch, no worktree, and outside the launch roots like the
		// coordinator directory. The helper's file tools are kept to it.
		var derr error
		if dir, derr = s.makeChatDir(body.Chat); derr != nil {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "chat_dir", "message": "could not make the chat's scratch directory: " + derr.Error()})
			return
		}
	}

	// The first prompt goes on the command line where the harness takes
	// one; otherwise it is sent once the agent is up (below). It goes after
	// the chat arguments, which need the pane.
	promptArgs := firstPromptArgs(kind, body.Prompt)
	label := filepath.Base(dir)
	if named || body.Coordinator || body.Chat != "" {
		label = name
	}
	ws, err := s.createWorkspace(ctx, dir, label)
	if err != nil {
		writeError(w, err)
		return
	}
	pane := ws.RootPaneID
	if pane == "" {
		panes, err := s.client.ListPanes(ctx, ws.WorkspaceID)
		if err == nil && len(panes) > 0 {
			pane = panes[0].PaneID
		}
		if pane == "" {
			s.launchFailed(w, ws, "find the new workspace's pane", err)
			return
		}
	}
	var chatTok string
	if body.Chat != "" {
		// A helper whose tools are enforced gets a token of its own, bound
		// to its Page (chattoken.go).
		if chatReadOnly(kind) != "" {
			var terr error
			if chatTok, terr = s.chatTokens.mint(body.Chat, pane); terr != nil {
				s.launchFailed(w, ws, "issue the chat helper's token", terr)
				return
			}
		}
		args = append(args, chatArgs(kind, chatTok)...)
	}
	args = append(args, promptArgs...)
	agent, err := s.startAgent(ctx, name, kind, pane, args...)
	if err != nil {
		s.chatTokens.dropPane(pane)
		s.launchFailed(w, ws, "start "+kind, err)
		return
	}
	if s.manager != nil {
		s.manager.Refresh()
	}
	if agent.PaneID == "" {
		agent.PaneID = pane
	}
	s.chatTokens.rebind(chatTok, agent.PaneID)
	host := s.fleet.LocalName()
	id := state.QualifiedID(host, agent.PaneID)
	resp := map[string]any{
		"agent": browserAgent{
			ID: id, Host: host, PaneID: agent.PaneID,
			Name: name, Agent: kind, Status: agent.Status, CWD: dir,
		},
		"workspace_id": ws.WorkspaceID,
	}
	resp["kind_source"] = choice.KindSource
	warnings := append([]string(nil), choice.Warnings...)
	if body.Coordinator {
		warnings = append(warnings, s.coordinatorLaunched(id, name, s.by(r, ""), scope, coordWarnings, resp)...)
	}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	if choice.Model != "" {
		resp["model"] = choice.Model
	}
	if choice.Thinking != "" {
		resp["thinking"] = choice.Thinking
	}
	if body.Chat != "" {
		resp["chat"] = map[string]any{"page": body.Chat, "dir": dir, "read_only": chatReadOnly(kind), "writable": chatWritable}
	}
	if promptArgs == nil && strings.TrimSpace(body.Prompt) != "" {
		// Submission only: the app shows the agent working from here.
		queued, err := s.deliverOrQueue(ctx, id, name, body.Prompt)
		switch {
		case err != nil:
			resp["prompt_error"] = "the agent started, but its first prompt was not delivered: " + err.Error()
		case queued:
			resp["prompt_note"] = "the agent started at a dialog (answer it in the app): its first prompt is queued and is sent once the dialog is answered"
		}
	}
	writeJSON(w, resp)
}

// coordinatorLaunched records the role of the coordinator just started as id,
// and adds what its answer says of it; it returns warnings and the scope's.
func (s *Server) coordinatorLaunched(id, name, by string, scope *Scope, warnings []string, resp map[string]any) []string {
	resp["coordinator"] = true
	if s.roles == nil { // on a peer: the hub that launches it here records it
		return warnings
	}
	if err := s.recordRole(id, name, RoleCoordinator, by, scope); err != nil {
		log.Printf("roles: %v", err)
	}
	resp["scope"] = scope.String()
	if sw := s.scopeWarning(scope); sw != "" {
		warnings = append(warnings, sw)
	}
	return warnings
}

// maxArgPrompt is the longest first prompt passed on the command line;
// herdr types the command into the pane's shell.
const maxArgPrompt = 4 << 10

// firstPromptArgs passes a launch's first prompt as the harness's own
// initial-prompt argument (claude [prompt], pi [messages...]), nil when the
// prompt has to be sent with agent.prompt instead. Sent with agent.prompt
// right after agent.start, it can reach the TUI before it reads input and
// be lost; a coordinator then never learns its role. "--" ends option
// parsing, so a variadic option (claude's --allowedTools) cannot swallow
// the prompt and a prompt starting with "-" stays a prompt. Multi-line and
// long prompts go through agent.prompt, since they would be typed into a
// shell.
func firstPromptArgs(kind, prompt string) []string {
	if strings.TrimSpace(prompt) == "" || len(prompt) > maxArgPrompt || strings.ContainsAny(prompt, "\r\n") {
		return nil
	}
	switch kind {
	case "claude", "pi":
		return []string{"--", prompt}
	}
	return nil
}

// startAgent runs agent.start and then waits for the launch to become
// an active named agent. It retries briefly while herdr reports the pane
// unavailable: a brand-new workspace's shell may still be starting up
// (reading its rc files) when the first attempt arrives, and herdr also
// refuses a pane whose shell is not yet at its prompt with
// agent_pane_busy. Once herdr admits the launch it waits for the name to
// become promptable: herdr's socket API answers agent.start as soon as
// the launch is queued, before the agent is detected in the pane and
// ready for input, and agent.prompt refuses a name whose launch has not
// activated ("is not an active named agent") — the wait mirrors what
// herdr's own CLI does after agent.start.
func (s *Server) startAgent(ctx context.Context, name, kind, pane string, args ...string) (herdr.AgentInfo, error) {
	if herdr.IsReported(kind) {
		return s.startGoose(ctx, name, pane, args...)
	}
	args = s.withStatusLine(kind, args)
	deadline := time.Now().Add(10 * time.Second)
	for {
		a, err := s.drivers.Fallback().Start(ctx, driver.StartRequest{Name: name, Kind: kind, Pane: pane, TimeoutMs: launchStartTimeout.Milliseconds(), Args: args})
		if err == nil {
			if ps := s.parkStore(); ps != nil {
				ps.NoteLaunch(name, kind, args, time.Now()) // so a park can resume it the same way
			}
			return a, s.waitForNamedAgent(ctx, name)
		}
		var he *herdr.Error
		if !errors.As(err, &he) || (he.Code != "agent_pane_unavailable" && he.Code != "agent_pane_busy") || time.Now().After(deadline) {
			return a, err
		}
		select {
		case <-ctx.Done():
			return a, err
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// withStatusLine gives a Claude agent Comebye's status line, the
// plan-limits tap (#158), through --settings (the user's settings.json is
// never edited). Any other kind, plan limits off, or a failure: args as
// they were.
func (s *Server) withStatusLine(kind string, args []string) []string {
	if kind != "claude" || s.cfg.StatusLineExe == "" || s.cfg.StateDir == "" || s.usage == nil || s.usage.limits == nil {
		return args
	}
	out, err := statusline.ClaudeArgs(args, s.cfg.StateDir, s.cfg.StatusLineExe, statusline.UserSettingsPath(os.Getenv))
	if err != nil {
		log.Printf("statusline: %v (the agent starts without the plan-limits status line)", err)
		return args
	}
	return out
}

// waitForNamedAgent polls agent.get until herdr resolves name to an
// agent that is ready for input (InteractiveReady): herdr resolves the
// name as soon as the launch is registered, but agent.prompt needs the
// launch to have activated, a few seconds later, once the agent is
// detected in its pane. herdr drops a launch that never activates, so
// the wait is also where a broken launch is reported instead of every
// later prompt failing with "is not an active named agent". An agent
// blocked at a startup dialog ends the wait too: it will not activate
// until the dialog is answered, which only the user can do.
func (s *Server) waitForNamedAgent(ctx context.Context, name string) error {
	waitCtx, cancel := context.WithTimeout(ctx, s.agentReadyWait)
	defer cancel()
	for {
		a, err := s.drivers.Fallback().Get(waitCtx, name)
		switch {
		case err == nil && a.InteractiveReady:
			return nil
		case err == nil && herdr.IsReported(a.Agent) && a.Status != herdr.StatusUnknown && a.Status != "":
			// A kind comebye starts itself (goose): herdr never marks it
			// interactive-ready; its reported state says it is up.
			return nil
		case err == nil && a.Status == herdr.StatusBlocked:
			// Blocked before it is ready: the harness stopped at a startup
			// dialog (Claude's trust-this-folder prompt) and herdr keeps the
			// launch pending until it is answered. The launch worked; the
			// user answers the dialog in the app, and a first prompt that
			// cannot be typed over it is queued by deliverOrQueue.
			return nil
		case err != nil:
			var he *herdr.Error
			if !errors.As(err, &he) {
				// A call cut short by the wait's own deadline is the
				// timeout below, not a transport failure: the dial
				// can see the deadline pass before waitCtx.Err() is set.
				if errors.Is(err, context.DeadlineExceeded) {
					return fmt.Errorf("agent %s did not become an active named agent within %s", name, s.agentReadyWait)
				}
				return fmt.Errorf("agent %s: %w", name, err) // transport or parse error, not "not ready yet"
			}
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("agent %s did not become an active named agent within %s", name, s.agentReadyWait)
		case <-time.After(s.agentReadyPoll):
		}
	}
}

// createWorkspace opens a plain herdr workspace, unfocused, in dir, which
// must exist: a launch, a worker's worktree (made with git first) or a
// resumed agent's.
func (s *Server) createWorkspace(ctx context.Context, dir, label string) (herdr.CreatedWorkspace, error) {
	return s.client.CreateWorkspace(ctx, dir, label, false)
}

// launchFailed reports a launch that failed after its workspace was
// created. The workspace is left for the user to inspect.
func (s *Server) launchFailed(w http.ResponseWriter, ws herdr.CreatedWorkspace, step string, err error) {
	code, status := "launch_failed", http.StatusBadGateway
	var he *herdr.Error
	if errors.As(err, &he) {
		code = he.Code
		if he.Code == "agent_name_taken" {
			status = http.StatusConflict
		}
	}
	label := ws.Label
	if label == "" {
		label = ws.WorkspaceID
	}
	writeJSONStatus(w, status, map[string]string{
		"code":         code,
		"message":      fmt.Sprintf("could not %s: %s. The new workspace %q is left open in herdr for you to inspect or close.", step, errMessage(err), label),
		"workspace_id": ws.WorkspaceID,
	})
}

// errMessage is err's text, herdr's message alone for a herdr error.
func errMessage(err error) string {
	if err == nil {
		return "unknown error"
	}
	var he *herdr.Error
	if errors.As(err, &he) && he.Message != "" {
		return he.Message
	}
	return err.Error()
}

// defaultAgentName derives an agent name from the directory's name
// (lowercased, other characters folded into -), adding -2, -3, ... when
// taken says the name is in use.
func defaultAgentName(dir string, taken func(string) bool) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(filepath.Base(dir)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	name := strings.Trim(b.String(), "-_")
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		name = strings.TrimRight("agent-"+name, "-")
	}
	if len(name) > 28 { // room for a -NN suffix
		name = strings.TrimRight(name[:28], "-_")
	}
	if !taken(name) {
		return name
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s-%d", name, i); !taken(n) {
			return n
		}
	}
}

// handleHostLaunch is POST /api/hosts/{host}/launch: the local host's
// launch, or a peer's through the hub. A Coordinator launch on a peer is
// made by the hub itself (fleet.CallHost) so it can record the new agent's
// role; any other launch is proxied as is.
func (s *Server) handleHostLaunch(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	raw, body, ok := readLaunchBody(w, r)
	if !ok {
		return
	}
	if body.Coordinator && s.coordViaHub(w, r, host, raw) {
		return
	}
	switch {
	case host == s.fleet.LocalName():
		r.Body = io.NopCloser(bytes.NewReader(raw))
		s.handleLaunch(w, r)
		return
	case !s.fleet.HasPeer(host):
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "unknown_host", "message": "no such host"})
		return
	}
	if f := s.checkLaunch(r.Context(), host, body); f != nil {
		writeSideRefusal(w, f)
		return
	}
	var scope *Scope
	if body.Coordinator {
		var ok bool
		if scope, ok = s.launchScope(w, r, host, body); !ok {
			return
		}
	}
	if s.wakeGate(w, r, host, "a launch") { // a stopped worker is started (wakeuse.go)
		return
	}
	if !body.Coordinator {
		r.Body = io.NopCloser(bytes.NewReader(raw))
		s.fleet.ProxyHost(w, r, host, "launch")
		return
	}
	status, data, err := s.fleet.CallHost(r.Context(), host, "launch", nil, raw)
	if err != nil {
		writeJSONStatus(w, http.StatusBadGateway, map[string]string{"code": "host_unreachable", "message": err.Error()})
		return
	}
	if status == http.StatusOK && s.roles != nil {
		var res struct {
			Agent browserAgent `json:"agent"`
		}
		if json.Unmarshal(data, &res) == nil && res.Agent.PaneID != "" {
			if err := s.recordRole(state.QualifiedID(host, res.Agent.PaneID), res.Agent.Name, RoleCoordinator, s.by(r, ""), scope); err != nil {
				log.Printf("roles: %v", err)
			}
			data = addLaunchScope(data, scope, s.scopeWarning(scope))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// handleLocalLaunch is POST /api/launch: handleLaunch, except that a
// peer sends a coordinator launch to its hub (coordViaHub).
func (s *Server) handleLocalLaunch(w http.ResponseWriter, r *http.Request) {
	raw, body, ok := readLaunchBody(w, r)
	if !ok {
		return
	}
	if body.Coordinator && s.coordViaHub(w, r, s.fleet.LocalName(), raw) {
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	s.handleLaunch(w, r)
}

// readLaunchBody reads a launch request's body, answering a bad one.
func readLaunchBody(w http.ResponseWriter, r *http.Request) ([]byte, launchBody, bool) {
	var body launchBody
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLaunchPrompt+64<<10))
	if err == nil {
		err = json.Unmarshal(raw, &body)
	}
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return nil, body, false
	}
	return raw, body, true
}

// coordLaunchTimeout bounds a coordinator launch a peer sends to its hub:
// the hub's own call to the host that starts it, and a little more.
const coordLaunchTimeout = 150 * time.Second

// coordViaHub sends a coordinator launch made on a peer to the hub, as
// /api/hosts/{host}/launch, and reports whether it did. Roles live on the
// hub alone: a peer that started the coordinator itself could not record
// it, and the agent would run with a coordinator's prompt but be listed
// nowhere as one (not by `comebye coordinator list`, `comebye agents` or
// the app). The hub starts it with its own call (fleet.HeaderHubCall), which
// the host then answers itself, and records the role. Off a peer (a hub, or
// a host with no hub) and for the hub's own call, it does nothing.
func (s *Server) coordViaHub(w http.ResponseWriter, r *http.Request, host string, raw []byte) bool {
	if s.roles != nil || s.cfg.Upstream == nil || r.Header.Get(fleet.HeaderHubCall) == "1" {
		return false
	}
	s.cfg.Upstream.Forward(r.Context(), w, fleet.UpstreamRequest{
		Method: http.MethodPost, Segments: []string{"api", "hosts", host, "launch"},
		Body: raw, MaxBody: maxLaunchPrompt + 64<<10, Timeout: coordLaunchTimeout,
	})
	return true
}

// onHostLaunch routes a host-qualified launch call like onHost does for
// agent calls: the local host's to the local handler, a peer's to it.
func (s *Server) onHostLaunch(op string, local http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host := r.PathValue("host")
		switch {
		case host == s.fleet.LocalName():
			local(w, r)
		case s.fleet.HasPeer(host):
			if op == "resume" && s.wakeGate(w, r, host, "a resume") { // a stopped worker is started (wakeuse.go)
				return
			}
			s.fleet.ProxyHost(w, r, host, op)
		case s.cfg.Upstream != nil && (op == "settings" || op == "settings-set") && !callerOf(r).agent():
			// On a peer, the user's call for a host it does not know goes to
			// its hub, which knows every host (an agent's was forwarded by guard).
			s.userViaHub(w, r)
		default:
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "unknown_host", "message": "no such host"})
		}
	}
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// userViaHub sends the user's host-qualified settings call (already checked
// by this host's own login rule) to the hub. It carries no forwarded
// marker, so the hub sees the peer's own identity, as for any user call.
func (s *Server) userViaHub(w http.ResponseWriter, r *http.Request) {
	req := fleet.UpstreamRequest{
		Method: r.Method, Segments: strings.Split(strings.Trim(r.URL.Path, "/"), "/"),
		MaxBody: 64 << 10, Timeout: 30 * time.Second,
	}
	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, req.MaxBody))
		if err != nil {
			writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "too_large", "message": "the request is too large"})
			return
		}
		req.Body = b
	}
	s.cfg.Upstream.Forward(r.Context(), w, req)
}

// launchScope reads and checks a coordinator launch's scope on the hub: it
// must parse, suit the side of the agent it starts (host, kind, model), and
// come from the user, not an agent's pane (userGate). It answers a refusal
// itself. A launch with no scope gets an empty one (read-only once labels
// exist).
func (s *Server) launchScope(w http.ResponseWriter, r *http.Request, host string, body launchBody) (*Scope, bool) {
	if !body.Coordinator || strings.TrimSpace(body.Scope) == "" {
		return &Scope{}, true
	}
	sc, err := ParseScope(body.Scope)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_scope", "message": err.Error()})
		return nil, false
	}
	if !s.userGate(w, r, "a coordinator's scope") {
		return nil, false
	}
	if f := s.checkScopeStart(r.Context(), host, body.Kind, body.Model, sc); f != nil {
		writeSideRefusal(w, f)
		return nil, false
	}
	return sc, true
}

// scopeWarning is what a launch says about a coordinator started with no
// scope while labels exist.
func (s *Server) scopeWarning(sc *Scope) string {
	if !sc.empty() || s.labels.get() == nil {
		return ""
	}
	return "it has no scope, so it is read-only: it may read, but every handoff, prompt and other write is refused (give it one with `comebye coordinator scope NAME SCOPE`)"
}

// addLaunchScope adds the scope (and a warning) to a peer's launch answer.
func addLaunchScope(data []byte, sc *Scope, warning string) []byte {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return data
	}
	m["scope"] = sc.String()
	if warning != "" {
		ws, _ := m["warnings"].([]any)
		m["warnings"] = append(ws, warning)
	}
	out, err := json.Marshal(m)
	if err != nil {
		return data
	}
	return out
}
