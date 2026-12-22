package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// The hub keeps a plan's tracking issue (slice M6). When a plan's set is
// submitted (and the plan has a slice table), the hub creates the issue from
// the planner's text plus a checklist it generates from the approved slices,
// or keeps the checklist of the issue the plan already has. It then
//
//   - ticks a slice once the slice has landed (the hub's own landing check)
//     and its landed commit's CI is green, never before;
//   - notes a slice dropped from the approved list, and adds a line for a
//     slice an answer added;
//   - closes the issue, with a fixed comment, once every approved slice is
//     ticked; and when the plan is cancelled says so and leaves it open.
//
// No agent edits the issue. The hub changes only its own checklist lines (it
// finds them by the marker "<!-- comebye:slice=ID -->", or by the slice id at
// the start of a checkbox line in an issue it did not write), reads the issue
// just before it writes, and every pass derives what to do from the plan and
// the issue as they are, so a pass repeated (also after a restart in the
// middle of one) changes nothing more.
//
// Every text the hub adds to GitHub goes through checkPostText first: one
// that holds one of the hub's host names, an address, a pane id or an e-mail
// address is not posted, and the plan's owner is told which text and why.
// The github_dry_run setting records the writing gh commands instead of
// running them (`comebye plan show` lists them). gh missing, not signed in or
// not allowed to write puts a note on the plan and tells its owner once; the
// plan goes on, and no landing or handoff waits for GitHub.

// ghIssueCmd runs gh with args (a read or a write) in dir, with stdin as its
// standard input. Tests replace it; a smoke puts a stand-in gh on PATH.
var ghIssueCmd = func(ctx context.Context, dir, stdin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = dir
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
		err = fmt.Errorf("%v: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return out, err
}

const (
	sliceMarkPrefix = "<!-- comebye:slice="
	droppedMark     = "<!-- comebye:dropped -->"
	droppedNote     = " — dropped (not approved) " + droppedMark
	cancelMark      = "<!-- comebye:cancelled -->"
	planMarkPrefix  = "<!-- comebye:plan="
	doneMark        = "<!-- comebye:done -->"
	cancelComment   = "The plan was cancelled. The slices ticked above landed on green CI; the others were not built. This issue stays open. " + cancelMark
	doneComment     = "Every approved slice of this plan has landed on green CI: closing. " + doneMark
	// issueRetry is how long a pass that gh refused waits before it tries again.
	issueRetry = 5 * time.Minute
)

// planIssueSyncer is the server's memory of its passes over plans' issues
// (the ledger holds the rest, so none of it is needed to be right).
type planIssueSyncer struct {
	mu    sync.Mutex
	busy  map[string]bool
	done  map[string]string // plan -> the state of its last finished pass
	retry map[string]time.Time
}

var (
	checkLineRE = regexp.MustCompile(`^(\s*(?:[-*+]|\d+[.)])\s+\[)([ xX])(\]\s*)(.*)$`)
	sliceMarkRE = regexp.MustCompile(regexp.QuoteMeta(sliceMarkPrefix) + `([A-Za-z][A-Za-z0-9_-]*) -->`)
	issueURLRE  = regexp.MustCompile(`https?://\S+/issues/\d+`)
)

// ---- the checklist ----

// checklistLine is the line the hub writes for a slice.
func checklistLine(sl ledger.Slice, done bool) string {
	box := " "
	if done {
		box = "x"
	}
	return fmt.Sprintf("- [%s] %s%s --> **%s** %s", box, sliceMarkPrefix, sl.ID, sl.ID, plainText(sl.Title, ledger.MaxSliceTitle))
}

// checklistEdit is the result of editChecklist.
type checklistEdit struct {
	Body string
	// Added is the text the hub adds beyond what the issue holds (the new
	// lines): it goes through the text check before anything is posted.
	Added []string
	// What changed, by slice id.
	Ticked, Noted, Appended []string
}

func (c checklistEdit) changed(old string) bool { return c.Body != old }

// lineSlice is the slice a checklist line belongs to ("" when none): the
// hub's marker, else the slice id the line starts with.
func lineSlice(rest string, p ledger.Plan) string {
	if m := sliceMarkRE.FindStringSubmatch(rest); m != nil && p.SliceByID(m[1]) != nil {
		return m[1]
	}
	t := strings.TrimLeft(rest, " \t*_`[#")
	best := ""
	for _, sl := range p.Slices {
		if strings.HasPrefix(t, sl.ID) && len(sl.ID) > len(best) {
			if r := t[len(sl.ID):]; r == "" || !strings.ContainsAny(r[:1], "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") {
				best = sl.ID
			}
		}
	}
	return best
}

// editChecklist applies the plan's state to body, changing only the hub's
// checklist lines: a slice in green (landed on green CI) is ticked, one
// that is not on the approved list is noted, and a slice with no line gets one
// (every approved slice in an issue the hub made, an added one in any other;
// noAdd leaves new lines out).
// Nothing is ever unticked.
func editChecklist(body string, p ledger.Plan, green map[string]bool, own, noAdd bool) checklistEdit {
	lines := strings.Split(body, "\n")
	found := map[string]int{}
	last := -1
	for i, l := range lines {
		m := checkLineRE.FindStringSubmatch(strings.TrimSuffix(l, "\r"))
		if m == nil {
			continue
		}
		if id := lineSlice(m[4], p); id != "" {
			if _, dup := found[id]; !dup {
				found[id] = i
			}
			last = max(last, i)
		}
	}
	var out checklistEdit
	var add []string
	for _, sl := range p.Slices {
		approved := p.SliceApproved(sl.ID)
		i, has := found[sl.ID]
		if !has {
			if !noAdd && approved && (own || addedByAnswer(p, sl.ID)) {
				add = append(add, checklistLine(sl, green[sl.ID]))
				out.Appended = append(out.Appended, sl.ID)
			}
			continue
		}
		cr := ""
		l := lines[i]
		if strings.HasSuffix(l, "\r") {
			cr, l = "\r", strings.TrimSuffix(l, "\r")
		}
		m := checkLineRE.FindStringSubmatch(l)
		box, rest := m[2], m[4]
		switch {
		case green[sl.ID] && box == " ":
			box = "x"
			out.Ticked = append(out.Ticked, sl.ID)
		case !approved && !green[sl.ID] && box == " " && !strings.Contains(rest, droppedMark):
			rest += droppedNote
			out.Noted = append(out.Noted, sl.ID)
		case approved && strings.Contains(rest, droppedMark):
			rest = strings.Replace(rest, droppedNote, "", 1) // added back by a later answer
		}
		lines[i] = m[1] + box + m[3] + rest + cr
	}
	if len(add) > 0 {
		out.Added = add
		switch {
		case last >= 0:
			lines = slices.Insert(lines, last+1, add...)
		case strings.TrimSpace(body) == "":
			lines = append([]string{"## Slices", ""}, add...)
		default:
			lines = append(append(lines, "", "## Slices", ""), add...)
		}
	}
	out.Body = strings.Join(lines, "\n")
	return out
}

func addedByAnswer(p ledger.Plan, id string) bool {
	return slices.ContainsFunc(p.SliceChanges, func(c ledger.SliceChange) bool { return c.Slice == id && !c.Drop })
}

// greenSlices are the slices that landed on green CI: a member built the
// slice, the hub's landing check found its work on the base, and CI of the
// landed commit finished well. A slice landed with CI red, running, absent
// or unknown is not in it.
func greenSlices(p ledger.Plan, members []ledger.Entry) map[string]bool {
	g := map[string]bool{}
	for _, sl := range p.Slices {
		for _, e := range members {
			if ledger.SliceLandedBy(e, sl.ID) && e.LandCheck.CI != nil && e.LandCheck.CI.State == ledger.CISuccess {
				g[sl.ID] = true
			}
		}
	}
	return g
}

// allGreen: the plan has approved slices, and each landed on green CI.
func allGreen(p ledger.Plan, green map[string]bool) bool {
	if len(p.Approved) == 0 {
		return false
	}
	for _, id := range p.Approved {
		if !green[id] {
			return false
		}
	}
	return true
}

// ---- the text check ----

// checkPostText says what a text holds that must not go to GitHub: one of
// the hub's host names or addresses, a pane id, an e-mail address. nil: it is
// clean. hosts and panes are the hub's own names and ids (privateNames).
func checkPostText(text string, hosts, panes []string) []string {
	var why []string
	for _, h := range hosts {
		if hasWord(text, h) {
			why = append(why, "a host name of the hub")
			break
		}
	}
	if ipv4RE.MatchString(text) || hasIPv6(text) {
		why = append(why, "an address")
	}
	paneHit := panePatternRE.MatchString(text)
	for _, p := range panes {
		if paneHit {
			break
		}
		paneHit = strings.Contains(text, p)
	}
	if paneHit {
		why = append(why, "a pane id")
	}
	if emailRE.MatchString(text) {
		why = append(why, "an e-mail address")
	}
	return why
}

var (
	ipv4RE        = regexp.MustCompile(`(?:^|[^0-9.])(?:\d{1,3}\.){3}\d{1,3}(?:$|[^0-9])`)
	ipv6RE        = regexp.MustCompile(`(?i)[0-9a-f:]*[0-9a-f]*:[0-9a-f]*:[0-9a-f:]*`)
	panePatternRE = regexp.MustCompile(`\b[A-Za-z0-9]{1,8}:p[0-9]+\b`)
	emailRE       = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
)

// hasIPv6 finds an IPv6 address: a run of hex groups with colons that has "::"
// or eight groups (so a time such as 12:30:45 is not one).
func hasIPv6(text string) bool {
	for _, c := range ipv6RE.FindAllString(text, -1) {
		if strings.Count(c, ":") >= 2 && (strings.Contains(c, "::") || strings.Count(c, ":") >= 7) {
			return true
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_'
}

// hasWord: word is in text (case blind) and neither side of it is a letter,
// a digit or _.
func hasWord(text, word string) bool {
	if len(word) < 2 {
		return false
	}
	lt, lw := strings.ToLower(text), strings.ToLower(word)
	for i := 0; i < len(lt); {
		j := strings.Index(lt[i:], lw)
		if j < 0 {
			return false
		}
		a, b := i+j, i+j+len(lw)
		if (a == 0 || !isWordByte(lt[a-1])) && (b == len(lt) || !isWordByte(lt[b])) {
			return true
		}
		i = a + 1
	}
	return false
}

// privateNames are the hub's own host names and addresses, and the pane and
// agent ids it knows: what no text it posts may hold.
func (s *Server) privateNames() (hosts, panes []string) {
	add := func(dst *[]string, v string) {
		if v = strings.TrimSpace(v); len(v) >= 2 && !slices.Contains(*dst, v) {
			*dst = append(*dst, v)
		}
	}
	if s.fleet != nil {
		add(&hosts, s.fleet.LocalName())
		for _, h := range s.fleet.Hosts() {
			add(&hosts, h.Name)
			add(&hosts, h.Addr)
		}
		for _, a := range s.fleet.Agents() {
			add(&panes, a.PaneID)
		}
	}
	if h, err := os.Hostname(); err == nil {
		add(&hosts, h)
		add(&hosts, strings.SplitN(h, ".", 2)[0])
	}
	if s.ledger != nil {
		for _, e := range s.ledger.Entries() {
			add(&hosts, e.Host)
			add(&panes, e.PaneID)
			add(&panes, e.AgentID)
		}
	}
	return hosts, panes
}

// ---- passes ----

// planIssueWanted: the hub keeps this plan's issue.
func planIssueWanted(p ledger.Plan) bool {
	return p.HasSlices() && p.SlicesFrozen() && p.IssueSync != nil && p.IssueSync.Managed
}

// planIssueSig is the state a pass depends on: when it is the same as at the
// end of the last pass, there is nothing new to do.
func (s *Server) planIssueSig(p ledger.Plan, members []ledger.Entry) string {
	g := greenSlices(p, members)
	var ids []string
	for id := range g {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	origin, _ := s.issueRepo(p, members)
	h := sha256.Sum256([]byte(fmt.Sprintf("%v|%v|%q|%s|%s|%v|%s", p.Approved, ids, p.Cancelled, p.Issue, p.IssueText, s.githubDryRun(), origin)))
	return hex.EncodeToString(h[:8])
}

// planIssueSweep looks at every plan the hub keeps an issue for.
func (s *Server) planIssueSweep() {
	if s.ledger == nil {
		return
	}
	for _, p := range s.ledger.Plans() {
		if planIssueWanted(p) {
			s.planIssueKick(p.ID)
		}
	}
}

// planIssueKick starts a pass over the plan's issue in the background when
// the plan has changed since its last one (never twice at once). It blocks
// nothing: a landing or a handoff does not wait for GitHub.
func (s *Server) planIssueKick(id string) {
	if s.ledger == nil {
		return
	}
	p, ok := s.ledger.GetPlan(id)
	if !ok || !planIssueWanted(p) {
		return
	}
	sig := s.planIssueSig(p, s.ledger.Members(id))
	y := &s.issues
	y.mu.Lock()
	if y.busy == nil {
		y.busy, y.done, y.retry = map[string]bool{}, map[string]string{}, map[string]time.Time{}
	}
	if y.busy[id] || y.done[id] == sig || time.Now().Before(y.retry[id]) {
		y.mu.Unlock()
		return
	}
	y.busy[id] = true
	y.mu.Unlock()
	s.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		ok := s.syncPlanIssue(ctx, id)
		y.mu.Lock()
		defer y.mu.Unlock()
		y.busy[id] = false
		if ok {
			y.done[id] = sig
			delete(y.retry, id)
		} else {
			y.retry[id] = time.Now().Add(issueRetry)
		}
	})
}

// issueRepo is the plan's own repository: its origin (host/owner/repo) and a
// checkout of it on this host when there is one.
func (s *Server) issueRepo(p ledger.Plan, members []ledger.Entry) (origin, dir string) {
	var cands []ledger.Entry
	for _, id := range []string{p.Shepherd, p.Planner} {
		if e, ok := s.ledger.Get(id); ok && id != "" {
			cands = append(cands, e)
		}
	}
	cands = append(cands, members...)
	for _, e := range cands {
		if o := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(e.Origin)), ".git"); hostedOrigin(o) {
			if e.Host == s.fleet.LocalName() {
				dir = e.Repo
			}
			return o, dir
		}
	}
	return "", ""
}

// hostedOrigin: a normalised origin of the form host/owner/repo (a local
// path, "file:..." or "none" is not a repository gh can write to).
func hostedOrigin(o string) bool {
	parts := strings.Split(o, "/")
	return len(parts) == 3 && strings.Contains(parts[0], ".") && !strings.ContainsAny(parts[0], ":@") && parts[1] != "" && parts[2] != ""
}

// issueRef reads an issue URL: its repository as host/owner/repo (lower
// case) and its number.
func issueRef(raw string) (repo string, n int, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", 0, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "issues" {
		return "", 0, false
	}
	n, err = strconv.Atoi(parts[3])
	if err != nil || n < 1 {
		return "", 0, false
	}
	return strings.ToLower(u.Host + "/" + parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")), n, true
}

// issueNotice records a note on the plan and, the first time its key is
// seen, tells the plan's owner (the text is the hub's own, with no part of
// the refused text in it).
func (s *Server) issueNotice(id, kind, key, text string) {
	var first bool
	p, _, err := s.ledger.UpdatePlan(id, func(q *ledger.Plan) error {
		sy := q.Sync()
		if !sy.WasTold(key) {
			first = true
			sy.Told = append(sy.Told, key)
			sy.AddNote(kind, text, time.Now())
		}
		return nil
	})
	if err != nil {
		log.Printf("plan %s: issue note: %v", id, err)
	}
	if !first {
		return
	}
	if owner, _ := s.planOwner(p); owner != nil && owner.AgentID != "" {
		s.tellAgent(owner.AgentID, owner.Name, fmt.Sprintf("Comebye (hub notice): plan %q (%s), tracking issue: %s The plan goes on; no landing or handoff waits for it.", plainText(p.Title, 120), safeText(p.ID), text))
	}
}

// issueTextOK runs the text check on what the hub is about to post. When
// something is refused nothing is posted: the plan's owner is told which text
// (label) and why.
func (s *Server) issueTextOK(id, label string, texts ...string) bool {
	hosts, panes := s.privateNames()
	for _, t := range texts {
		if why := checkPostText(t, hosts, panes); len(why) > 0 {
			sum := sha256.Sum256([]byte(t))
			s.issueNotice(id, "refused_text", "refused:"+label+":"+hex.EncodeToString(sum[:4]),
				fmt.Sprintf("the hub did not post %s: it holds %s (the text check refuses a host name of the hub, an address, a pane id and an e-mail address). Nothing of it went to GitHub; change the text and the hub tries again.", label, strings.Join(why, " and ")))
			return false
		}
	}
	return true
}

// issueUnavailable: gh could not do what the hub asked (missing, not signed in, not allowed).
func (s *Server) issueUnavailable(id string, err error) {
	s.issueNotice(id, "unavailable", "unavailable",
		fmt.Sprintf("the hub could not use gh for it (%s). The plan goes on without the issue being kept; the hub tries again later.", plainText(err.Error(), 160)))
}

// issueWrite runs a gh command that changes GitHub, or in dry-run records it.
func (s *Server) issueWrite(ctx context.Context, id, dir, stdin string, args ...string) (out []byte, ran bool, err error) {
	if s.githubDryRun() {
		_, _, uerr := s.ledger.UpdatePlan(id, func(q *ledger.Plan) error {
			q.Sync().Record(ledger.IssueCmd{At: time.Now().UTC(), Args: append([]string{"gh"}, args...), Stdin: stdin})
			return nil
		})
		return nil, false, uerr
	}
	out, err = ghIssueCmd(ctx, dir, stdin, args...)
	return out, err == nil, err
}

// syncPlanIssue is one pass over a plan's issue. It reports whether it ran to
// its end (false: gh was not usable, so a later pass should try again).
func (s *Server) syncPlanIssue(ctx context.Context, id string) bool {
	p, ok := s.ledger.GetPlan(id)
	if !ok || !planIssueWanted(p) {
		return true
	}
	members := s.ledger.Members(id)
	green := greenSlices(p, members)
	origin, dir := s.issueRepo(p, members)
	if p.Issue == "" {
		if p.Cancelled != "" {
			return true // nothing was made for it, and nothing is now
		}
		var res createResult
		if p, res = s.createPlanIssue(ctx, p, origin, dir, green); res != createdOK {
			return res == createdNone
		}
	}
	if sy := p.IssueSync; (sy.Own && sy.OwnURL != p.Issue) || ((sy.Closed || sy.CancelNoted) && sy.FlagsURL != p.Issue) {
		// The plan was linked to another issue: what the hub did to the one it made says nothing about this one.
		p, _, _ = s.ledger.UpdatePlan(id, func(q *ledger.Plan) error {
			sy := q.Sync()
			sy.Own, sy.OwnURL, sy.Closed, sy.CancelNoted, sy.FlagsURL = false, "", false, false, ""
			return nil
		})
	}
	repo, n, ok := issueRef(p.Issue)
	switch {
	case !ok:
		s.issueNotice(id, "foreign_issue", "badlink", "its linked issue is not a GitHub issue URL the hub can read, so it is left alone.")
		return true
	case origin == "" || repo != origin: // whoever made it, only the plan's own repository is written to
		s.issueNotice(id, "foreign_issue", "foreign:"+repo, "its linked issue is not in the plan's own repository, so the hub leaves it alone (link an issue of the repository to have it kept).")
		return true
	}
	ref := strconv.Itoa(n)
	raw, err := ghIssueCmd(ctx, dir, "", "issue", "view", ref, "--repo", repo, "--json", "body,state,comments")
	if err != nil {
		s.issueUnavailable(id, err)
		return false
	}
	var cur struct {
		Body     string `json:"body"`
		State    string `json:"state"`
		Comments []struct {
			Body string `json:"body"`
		} `json:"comments"`
	}
	if json.Unmarshal(raw, &cur) != nil {
		s.issueUnavailable(id, fmt.Errorf("gh answered with something that is not an issue"))
		return false
	}
	posted := func(mark string) bool {
		return slices.ContainsFunc(cur.Comments, func(c struct {
			Body string `json:"body"`
		}) bool {
			return strings.Contains(c.Body, mark)
		})
	}
	edit := editChecklist(cur.Body, p, green, p.IssueSync.Own, false)
	clean := true
	if len(edit.Added) > 0 && !s.issueTextOK(id, "the checklist line of a slice", edit.Added...) {
		// The refused line is not posted; the ticks still are, but the
		// issue is not closed with a slice missing from it.
		clean = false
		edit = editChecklist(cur.Body, p, green, p.IssueSync.Own, true)
	}
	if edit.changed(cur.Body) {
		if _, _, err := s.issueWrite(ctx, id, dir, edit.Body, "issue", "edit", ref, "--repo", repo, "--body-file", "-"); err != nil {
			s.issueUnavailable(id, err)
			return false
		}
	}
	if p.Cancelled != "" {
		if !p.IssueSync.CancelNoted && !posted(cancelMark) && s.issueTextOK(id, "the note that the plan was cancelled", cancelComment) {
			if _, ran, err := s.issueWrite(ctx, id, dir, "", "issue", "comment", ref, "--repo", repo, "--body", cancelComment); err != nil {
				s.issueUnavailable(id, err)
				return false
			} else if ran {
				s.issueFlag(id, func(sy *ledger.IssueSync) { sy.CancelNoted = true })
			}
		}
		return true
	}
	if clean && allGreen(p, green) && !p.IssueSync.Closed {
		switch {
		case strings.EqualFold(cur.State, "closed") || posted(doneMark):
			s.issueFlag(id, func(sy *ledger.IssueSync) { sy.Closed = true })
		case s.issueTextOK(id, "the closing comment", doneComment):
			if _, ran, err := s.issueWrite(ctx, id, dir, "", "issue", "close", ref, "--repo", repo, "--comment", doneComment); err != nil {
				s.issueUnavailable(id, err)
				return false
			} else if ran {
				s.issueFlag(id, func(sy *ledger.IssueSync) { sy.Closed = true })
			}
		}
	}
	return true
}

// createResult is how creating the plan's issue went.
type createResult int

const (
	createdOK   createResult = iota // the plan has its issue now
	createdNone                     // nothing was made, and a pass again would make the same decision (refused text, dry run, no repository)
	createdFail                     // gh failed: a later pass tries again
)

// planMark is the hidden marker unique to a plan, put in the body of its
// issue so a creation that may have happened can be found again.
func planMark(id string) string { return planMarkPrefix + id + " -->" }

// findPlanIssue looks, among the repository's recent issues of any state
// (listed by body, not through the search index, which lags), for the one
// carrying the plan's marker. found false with a nil error: there is none.
func (s *Server) findPlanIssue(ctx context.Context, dir, origin, id string) (link string, found bool, err error) {
	raw, err := ghIssueCmd(ctx, dir, "", "issue", "list", "--repo", origin, "--state", "all", "--limit", "100", "--json", "url,body")
	if err != nil {
		return "", false, err
	}
	var list []struct {
		URL  string `json:"url"`
		Body string `json:"body"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return "", false, fmt.Errorf("gh answered with something that is not a list of issues")
	}
	for _, it := range list {
		if strings.Contains(it.Body, planMark(id)) {
			return cleanIssueURL(it.URL), true, nil
		}
	}
	return "", false, nil
}

// createPlanIssue makes the plan's issue from the planner's text and the
// checklist of its approved slices. It is safe to repeat: the body carries the
// plan's marker, the attempt is recorded before gh runs, and a later attempt
// first looks for an issue with the marker and adopts it; when that look-up
// fails nothing is created.
func (s *Server) createPlanIssue(ctx context.Context, p ledger.Plan, origin, dir string, green map[string]bool) (ledger.Plan, createResult) {
	if origin == "" {
		s.issueNotice(p.ID, "unavailable", "norepo", "the hub does not know the plan's repository (none of its handoffs told its origin, or it is not a GitHub repository), so it makes no issue; link one with `comebye plan link`.")
		return p, createdNone
	}
	body := editChecklist(p.IssueText, p, green, true, false)
	title := plainText(p.Title, 120)
	if !s.issueTextOK(p.ID, "the planner's issue text", p.IssueText) ||
		!s.issueTextOK(p.ID, "the issue's title", title) ||
		!s.issueTextOK(p.ID, "the checklist of slices", body.Added...) ||
		!s.issueTextOK(p.ID, "the plan's marker", planMark(p.ID)) {
		return p, createdNone
	}
	full := strings.TrimRight(body.Body, "\n") + "\n\n" + planMark(p.ID)
	if s.githubDryRun() {
		s.issueWrite(ctx, p.ID, dir, full, "issue", "create", "--repo", origin, "--title", title, "--body-file", "-")
		return p, createdNone // recorded, not run
	}
	adopt := func(link string) (ledger.Plan, createResult) {
		q, _, uerr := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
			if q.Issue == "" {
				q.Issue = link
				sy := q.Sync()
				sy.Own, sy.OwnURL = true, link
			}
			return nil
		})
		if uerr != nil {
			log.Printf("plan %s: issue: %v", p.ID, uerr)
			return p, createdFail
		}
		return q, createdOK
	}
	tries := 0
	if p.IssueSync != nil {
		tries = p.IssueSync.CreateTries
	}
	if tries >= ledger.MaxIssueCreateTries {
		s.issueNotice(p.ID, "unavailable", "createtries", fmt.Sprintf("the hub tried %d times to create the issue and could not confirm it; it makes no more. Link the issue by hand with `comebye plan link`, or look for one with the plan's marker in the repository.", tries))
		return p, createdNone
	}
	if tries > 0 { // an earlier attempt may have made it
		link, found, err := s.findPlanIssue(ctx, dir, origin, p.ID)
		if err != nil {
			s.issueUnavailable(p.ID, err)
			return p, createdFail // not sure there is none: create nothing
		}
		if found && link != "" {
			return adopt(link)
		}
	}
	if _, _, uerr := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { q.Sync().CreateTries++; return nil }); uerr != nil {
		log.Printf("plan %s: issue: %v", p.ID, uerr)
		return p, createdFail // the attempt could not be recorded: do not make one
	}
	out, err := ghIssueCmd(ctx, dir, full, "issue", "create", "--repo", origin, "--title", title, "--body-file", "-")
	if err != nil {
		s.issueUnavailable(p.ID, err)
		return p, createdFail
	}
	link := cleanIssueURL(issueURLRE.FindString(string(out)))
	if link == "" {
		s.issueUnavailable(p.ID, fmt.Errorf("gh did not print the new issue's URL"))
		return p, createdFail // the next pass finds it by its marker
	}
	return adopt(link)
}

func (s *Server) issueFlag(id string, f func(*ledger.IssueSync)) {
	if _, _, err := s.ledger.UpdatePlan(id, func(q *ledger.Plan) error { f(q.Sync()); q.Sync().FlagsURL = q.Issue; return nil }); err != nil {
		log.Printf("plan %s: issue: %v", id, err)
	}
}
