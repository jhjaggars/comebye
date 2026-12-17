package server

import (
	"context"
	"errors"
	"log"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Project identity (coordinator scope, slice 5). A project is named by its
// repository's folder name (the ledger's RepoName, the PROJECT column), but
// two checkouts can share a name, and a renamed folder keeps its history. So
// the labels can pin a project name to its git origin URL (labels.json
// "origins": name -> host/owner/repo), and the hub resolves every project
// the checks see from the name and the checkout's origin:
//
//   - a checkout whose origin is pinned to a name is that project, whatever
//     its folder is called (a renamed folder does not escape a label or a
//     scope);
//   - a checkout named like a pinned project but with another origin (or
//     none) is a different project, NAME@ORIGIN: unlabelled, and in no
//     scope that names NAME (two same-named repositories cannot share one);
//   - a name that is not pinned, or a checkout whose origin is not known (an
//     older peer that does not report it), is the name, as before.
//
// Each host stamps its agents' origin (herdr.AgentInfo.Origin) and lists
// its repositories' origins (GET /api/repos); the ledger keeps a handoff's
// (Entry.Origin) and a Page its publisher's (Page.Origin). They are resolved
// when they are checked, so a pin added later applies to what is already on
// file.
//
// Migration: labels written before origins existed are pinned by the hub
// (pinOrigins): a labelled project seen with exactly one origin is pinned to
// it; one seen with several is left by name and the user gets one to-do to
// say which origin the label means (comebye labels origin NAME URL). A pin
// only narrows what a label covers: it never widens one.

// originNone is the origin of a repository that has none.
const originNone = "none"

var originPortRE = regexp.MustCompile(`:\d+$`)

// normOrigin normalises a git remote URL to host/owner/repo (lower-case
// host, no scheme, user, port, ".git" or trailing slash), so the forms git
// accepts for one repository compare equal: git@host:o/r.git,
// https://host/o/r, ssh://git@host:22/o/r.git. A local path stays a path.
// "" stays "" (unknown); "none" stays "none".
func normOrigin(u string) string {
	u = strings.TrimSpace(u)
	if u == "" || u == originNone {
		return u
	}
	rest := u
	switch {
	case strings.Contains(rest, "://"):
		if pu, err := url.Parse(rest); err == nil && pu.Scheme == "file" {
			return "file:" + strings.TrimSuffix(strings.TrimRight(pu.Path, "/"), ".git")
		}
		rest = rest[strings.Index(rest, "://")+3:]
	case strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "."):
		return "file:" + strings.TrimSuffix(strings.TrimRight(filepath.Clean(rest), "/"), ".git")
	default:
		// scp-like: [user@]host:path
		if i := strings.Index(rest, ":"); i > 0 && !strings.Contains(rest[:i], "/") {
			rest = rest[:i] + "/" + strings.TrimLeft(rest[i+1:], "/")
		}
	}
	host, path, _ := strings.Cut(rest, "/")
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}
	host = originPortRE.ReplaceAllString(strings.ToLower(host), "")
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if path == "" {
		return host
	}
	return host + "/" + path
}

// validOrigin: a normalised origin the labels may pin to.
func validOrigin(o string) bool {
	return o != "" && o != originNone && len(o) <= 300 && !strings.ContainsAny(o, " \t\r\n\"'`") && strings.Contains(o, "/")
}

// ---- reading a checkout's origin ----

type originEntry struct {
	origin string
	at     time.Time
}

var origins = struct {
	mu sync.Mutex
	m  map[string]originEntry
	// read is replaced in tests.
	read func(dir string) string
}{m: map[string]originEntry{}, read: gitOrigin}

const originTTL = 5 * time.Minute

// gitOrigin reads dir's origin URL ("none" when the repository has no
// origin remote, "" when dir is not a repository or git fails).
func gitOrigin(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := runGit(ctx, dir, "config", "--get", "remote.origin.url")
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			// config --get exits 1 when the key is not set: a repository
			// with no origin (it would exit 128 outside a repository).
			if _, rerr := runGit(ctx, dir, "rev-parse", "--git-dir"); rerr == nil {
				return originNone
			}
		}
		return ""
	}
	return normOrigin(out)
}

// originOfDir is dir's normalised origin, kept originTTL.
func originOfDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	origins.mu.Lock()
	e, ok := origins.m[dir]
	read := origins.read
	origins.mu.Unlock()
	if ok && time.Since(e.at) < originTTL {
		return e.origin
	}
	o := read(dir)
	origins.mu.Lock()
	if len(origins.m) > 2000 {
		origins.m = map[string]originEntry{}
	}
	origins.m[dir] = originEntry{origin: o, at: time.Now()}
	origins.mu.Unlock()
	return o
}

// annotateOrigins stamps each local agent's origin: its worktree's, else its
// directory's.
func annotateOrigins(agents []herdr.AgentInfo) {
	for i := range agents {
		a := &agents[i]
		dir := a.CWD
		if a.Worktree != nil && a.Worktree.CheckoutPath != "" {
			dir = a.Worktree.CheckoutPath
		}
		a.Origin = originOfDir(dir)
	}
}

// repoOrigin is the origin of the repository at path on host: read here for
// the hub's own host, else from the host's repository list (GET /api/repos,
// kept a minute), else from a live agent there in that checkout. "" when
// none of them tells.
func (s *Server) repoOrigin(ctx context.Context, host, path string) string {
	path = filepath.Clean(path)
	if host == "" || host == s.fleet.LocalName() {
		return originOfDir(path)
	}
	for _, a := range s.fleet.Agents() {
		if sameHost(a.Host, host) && a.Origin != "" && a.Worktree != nil && filepath.Clean(a.CWD) == path {
			return a.Origin
		}
	}
	s.repoCache.mu.Lock()
	c, ok := s.repoCache.m[host]
	s.repoCache.mu.Unlock()
	if !ok || time.Since(c.at) > time.Minute {
		var v struct {
			Repos []repoEntry `json:"repos"`
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		lerr := s.callHost(cctx, host, "repos", nil, nil, &v)
		cancel()
		if lerr != nil {
			return ""
		}
		c = repoCacheEntry{at: time.Now(), origins: map[string]string{}}
		for _, r := range v.Repos {
			c.origins[filepath.Clean(r.Path)] = normOrigin(r.Origin)
		}
		s.repoCache.mu.Lock()
		if s.repoCache.m == nil {
			s.repoCache.m = map[string]repoCacheEntry{}
		}
		s.repoCache.m[host] = c
		s.repoCache.mu.Unlock()
	}
	return c.origins[path]
}

type repoCacheEntry struct {
	at      time.Time
	origins map[string]string
}

type repoOriginCache struct {
	mu sync.Mutex
	m  map[string]repoCacheEntry
}

// ---- resolving ----

// projectKey is the project a checkout named name with origin is, under the
// labels' pins (see the top of this file). Nil labels: the name.
func (l *Labels) projectKey(name, origin string) string {
	if l == nil || name == "" || len(l.Origins) == 0 {
		return name
	}
	o := normOrigin(origin)
	if o == "" {
		return name // not known: by name, as before origins
	}
	if o != originNone {
		// Sorted, so a (refused) duplicate pin could not make it random.
		for _, n := range sortedOriginNames(l.Origins) {
			if l.Origins[n] == o {
				return n
			}
		}
	}
	if pin, ok := l.Origins[name]; ok && pin != o {
		return name + "@" + o
	}
	return name
}

func sortedOriginNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// projectKey resolves name and origin under the current labels.
func (s *Server) projectKey(name, origin string) string {
	if s.labels == nil {
		return name
	}
	return s.labels.get().projectKey(name, origin)
}

// liveOrigin is the origin the live agent with id reports ("" when none).
func (s *Server) liveOrigin(id string) string {
	if id == "" {
		return ""
	}
	for _, a := range s.fleet.Agents() {
		if a.ID == id {
			return a.Origin
		}
	}
	return ""
}

// entryProject is a ledger entry's project: its name and its origin (the
// recorded one, else its live worker's).
func (s *Server) entryProject(e ledger.Entry) string {
	if e.RepoName == "" {
		return ""
	}
	o := e.Origin
	if o == "" {
		o = s.liveOrigin(e.AgentID)
	}
	return s.projectKey(e.RepoName, o)
}

// ---- migration: pinning labelled projects to their origin ----

// originSighting is where a project name was seen with an origin.
type originSighting struct {
	origin string
	where  string
}

// pinOrigins pins every labelled project that has no origin yet to the one
// origin the hub has seen it with (live agents, and the ledger's entries).
// A name seen with several origins is not pinned: the user gets one to-do
// to say which. It returns the names it pinned.
func (s *Server) pinOrigins() []string {
	if s.labels == nil {
		return nil
	}
	l := s.labels.get()
	if l == nil || len(l.Projects) == 0 {
		return nil
	}
	seen := map[string]map[string]string{} // name -> origin -> where
	note := func(name, origin, where string) {
		origin = normOrigin(origin)
		if name == "" || !validOrigin(origin) {
			return
		}
		if seen[name] == nil {
			seen[name] = map[string]string{}
		}
		if _, ok := seen[name][origin]; !ok {
			seen[name][origin] = where
		}
	}
	for _, a := range s.fleet.Agents() {
		name := ""
		if a.Worktree != nil {
			name = a.Worktree.RepoName
		}
		if name == "" {
			name = projectOfDir(a.CWD)
		}
		note(name, a.Origin, "agent "+a.DisplayName()+" on "+a.Host)
	}
	if s.ledger != nil {
		for _, e := range s.ledger.Entries() {
			note(e.RepoName, e.Origin, "handoff "+e.ID+" on "+e.Host)
		}
	}
	pinned := map[string]bool{}
	for _, o := range l.Origins {
		pinned[o] = true
	}
	pins := map[string]string{}
	for _, name := range sortedKeys(l.Projects) {
		if _, ok := l.Origins[name]; ok {
			continue
		}
		var cands []string
		for o := range seen[name] {
			if !pinned[o] {
				cands = append(cands, o)
			}
		}
		sort.Strings(cands)
		switch {
		case len(cands) == 1:
			pins[name] = cands[0]
			pinned[cands[0]] = true
		case len(cands) > 1:
			s.originAskTodo(name, cands, seen[name])
		}
	}
	if len(pins) == 0 {
		return nil
	}
	out, err := s.labels.update(func(l *Labels) bool {
		changed := false
		if l.Origins == nil {
			l.Origins = map[string]string{}
		}
		taken := map[string]bool{}
		for _, o := range l.Origins {
			taken[o] = true
		}
		for n, o := range pins {
			if _, ok := l.Projects[n]; !ok || taken[o] {
				continue
			}
			if _, ok := l.Origins[n]; ok {
				continue
			}
			l.Origins[n], taken[o], changed = o, true, true
		}
		return changed
	}, "hub (origin pin)")
	if err != nil {
		log.Printf("labels: pinning origins: %v", err)
		return nil
	}
	if out == nil {
		return nil
	}
	names := sortedOriginNames(pins)
	for _, n := range names {
		log.Printf("labels: project %s pinned to origin %s (rev %d)", n, pins[n], out.Rev)
	}
	s.Changed(state.ChangedTodos)
	return names
}

// originAskTodo files (once per name) the to-do asking the user which
// origin a labelled project name means.
func (s *Server) originAskTodo(name string, cands []string, where map[string]string) {
	if s.todos == nil {
		return
	}
	var opts strings.Builder
	for i, o := range cands {
		opts.WriteString(itoa(i+1) + ". **" + o + "** (" + where[o] + "): `comebye labels origin " + name + " " + o + " --login …`\n")
	}
	it := todo.Todo{
		Question: "Project " + name + " has checkouts with different git origins: which one does its label mean?",
		Context: "The label for project " + name + " (" + "labels.json" + ") was set by folder name, and the hub has seen checkouts named " + name + " with " + itoa(len(cands)) +
			" different origins. Until you pin one, every checkout named " + name + " counts as that project, for the side check and for coordinator scopes. Pin the label to one origin; the others become separate, unlabelled projects (NAME@ORIGIN) that you can label under another name (`comebye labels set project NAME SIDE --origin URL`).\n\n" +
			opts.String() + "\nMy recommendation: ok 1",
		Kind:        "decision",
		CreatedBy:   "hub",
		CreatedByID: "hub:origins",
	}
	if added, dup, err := s.todos.Add(it); err != nil {
		log.Printf("labels: origin to-do for %s: %v", name, err)
	} else if !dup {
		log.Printf("labels: project %s has %d origins; filed %s", name, len(cands), added.ID)
		s.Changed(state.ChangedTodos)
	}
}

// RunOriginPins pins labelled projects to their origins (pinOrigins) soon
// after the hub starts and every few minutes, until ctx ends. Only the hub
// keeps labels; elsewhere it returns at once.
func (s *Server) RunOriginPins(ctx context.Context) {
	if s.labels == nil {
		return
	}
	every := 5 * time.Minute
	if s.cfg.TestMode {
		every = 10 * time.Second
	}
	s.runOriginPins(ctx, every)
}

func (s *Server) runOriginPins(ctx context.Context, every time.Duration) {
	t := time.NewTimer(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.pinOrigins()
			t.Reset(every)
		}
	}
}
