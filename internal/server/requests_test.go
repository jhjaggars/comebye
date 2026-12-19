package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/todo"
)

// askDriver stands for a streamed agent in pane w2:p1: what it waits on, and
// the answers that reached it.
type askDriver struct {
	driver.Driver
	mu      sync.Mutex
	waits   []*dialog.Dialog
	replies []dialog.Reply
}

func (d *askDriver) Owns(a herdr.AgentInfo) bool { return a.PaneID == "w2:p1" }

func (d *askDriver) Requests(context.Context, herdr.AgentInfo) ([]*dialog.Dialog, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*dialog.Dialog(nil), d.waits...), nil
}

func (d *askDriver) Reply(_ context.Context, _ herdr.AgentInfo, r dialog.Reply) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, q := range d.waits {
		if q.Request == r.Request {
			d.waits = append(d.waits[:i:i], d.waits[i+1:]...)
			d.replies = append(d.replies, r)
			return nil
		}
	}
	for _, was := range d.replies {
		if was.Request == r.Request {
			return driver.Errorf(http.StatusConflict, "already_answered", "already answered")
		}
	}
	return driver.Errorf(http.StatusConflict, "request_gone", "gone")
}

func permissionRequest(id string) *dialog.Dialog {
	return &dialog.Dialog{Kind: claude.PermissionDialog, Source: "stream", Title: "Allow Bash?", Question: "Run " + id, Detail: "touch " + id,
		Options: []dialog.Option{{Label: "Yes"}, {Label: "No"}}, CancelLabel: "No", Answerable: true, Request: id, Fingerprint: "fp-" + id}
}

// requestRig is a hub whose agent home (w2:p1) asks by id.
func requestRig(t *testing.T, waits ...*dialog.Dialog) (*Server, *askDriver, func(now time.Time, reqs ...string)) {
	t.Helper()
	s, _, _ := todoServer(t)
	d := &askDriver{waits: waits}
	s.drivers = driver.NewSet(s.drivers.Fallback(), d)
	s.initAutoTodo(AutoTodoConfig{Blocked: 10 * time.Minute})
	step := func(now time.Time, reqs ...string) {
		a := autoAgent("desk/w2:p1", "home", herdr.StatusBlocked, now)
		if a.Requests = reqs; len(reqs) == 0 {
			a.Status = herdr.StatusIdle
		}
		s.autoTodoStep(context.Background(), []herdr.AgentInfo{a}, now)
	}
	return s, d, step
}

func openRequests(s *Server) map[string]todo.Todo {
	out := map[string]todo.Todo{}
	for _, it := range s.todos.List(todo.TodoOpen) {
		out[it.RequestID()] = it
	}
	return out
}

// Each request has an item of its own at once, even while its agent is
// open in the app, and once only.
func TestRequestItems(t *testing.T) {
	s, d, step := requestRig(t, permissionRequest("r1"), permissionRequest("r2"))
	s.auto.viewing = func(herdr.AgentInfo) bool { return true }
	step(autoT0, "r1", "r2")
	step(autoT0, "r1", "r2")
	open := openRequests(s)
	if len(open) != 2 || len(s.todos.List("all")) != 2 {
		t.Fatalf("items: %+v", s.todos.List("all"))
	}
	if it := open["r1"]; it.Kind != "action" || !strings.Contains(it.Question, "home asks for permission: Run r1") || it.Dialog.Request.Detail != "touch r1" ||
		!strings.Contains(it.Context, "touch r1") || it.Waiting.ID != "desk/w2:p1" {
		t.Fatalf("item %+v", it)
	}

	// The user drops one: it stays dropped while the agent still waits.
	if _, err := s.todos.Close(open["r2"].ID, todo.TodoDropped, "me", ""); err != nil {
		t.Fatal(err)
	}
	step(autoT0, "r1", "r2")
	if got := openRequests(s); len(got) != 1 {
		t.Fatalf("a dropped item came back: %+v", got)
	}

	// comebye restarts: the agent is out of the list for a moment. Its item
	// is back, the same one, when the agent is.
	s.autoTodoStep(context.Background(), []herdr.AgentInfo{autoAgent("desk/w1:p1", "coordinator", herdr.StatusIdle, autoT0)}, autoT0)
	if got := openRequests(s); len(got) != 0 {
		t.Fatalf("the agent is gone: %+v", got)
	}
	step(autoT0, "r1", "r2")
	if got := openRequests(s); len(got) != 1 || got["r1"].ID != open["r1"].ID {
		t.Fatalf("after the restart: %+v", got)
	}

	// Answered elsewhere, or given up: closed.
	d.waits = nil
	step(autoT0)
	if got := openRequests(s); len(got) != 0 {
		t.Fatalf("nothing waits: %+v", got)
	}
}

// An item's answer goes to its own request, once, and only the user's.
func TestRequestAnsweredFromTodo(t *testing.T) {
	s, d, step := requestRig(t, permissionRequest("r1"), permissionRequest("r2"))
	step(autoT0, "r1", "r2")
	open := openRequests(s)
	url := "/api/todos/" + open["r2"].ID + "/answer"

	// Words do not answer it, nor does an answer for another request.
	if w := do(s, "POST", url, userHdr, `{"text":"ok 1"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("text: %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", url, userHdr, `{"reply":{"request":"r1","action":"select"}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("another request's id: %d %s", w.Code, w.Body)
	}
	// An agent cannot answer, as for any dialog.
	if w := do(s, "POST", url, agentHdr("w2:p1"), `{"reply":{"action":"select"}}`); w.Code < 400 {
		t.Fatalf("an agent answered: %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", url, agentHdr("w1:p1"), `{"text":"ok 1"}`); w.Code != http.StatusForbidden || openRequests(s)["r2"].ID == "" {
		t.Fatalf("the coordinator answered the item: %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/agents/w2:p1/answer", agentHdr("w1:p1"), `{"request":"r2","action":"select"}`); w.Code != http.StatusForbidden {
		t.Fatalf("the coordinator answered in the chat: %d %s", w.Code, w.Body)
	}
	if len(d.replies) != 0 {
		t.Fatalf("sent: %+v", d.replies)
	}

	w := do(s, "POST", url, userHdr, `{"reply":{"action":"select","index":1,"text":"use mkdir"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	if it := todoOf(t, w.Body.Bytes()); it.State != todo.TodoDone || it.Answer == nil || it.Answer.Text != "No: use mkdir" {
		t.Fatalf("item %+v", it)
	}
	if len(d.replies) != 1 || d.replies[0].Request != "r2" || d.replies[0].Index != 1 || d.replies[0].Text != "use mkdir" {
		t.Fatalf("sent: %+v", d.replies)
	}
	// The same answer again: refused, and not given to r1, which still waits.
	if w := do(s, "POST", url, userHdr, `{"reply":{"action":"select","index":1}}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already_answered") {
		t.Fatalf("again: %d %s", w.Code, w.Body)
	}
	if len(d.replies) != 1 || len(d.waits) != 1 {
		t.Fatalf("sent %+v, waiting %+v", d.replies, d.waits)
	}

	// r1 is given up while its item is open: the late answer is refused and
	// the item closes.
	d.waits = []*dialog.Dialog{permissionRequest("r3")}
	if w := do(s, "POST", "/api/todos/"+open["r1"].ID+"/answer", userHdr, `{"reply":{"action":"select"}}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "request_gone") {
		t.Fatalf("late: %d %s", w.Code, w.Body)
	}
	if it, _ := s.todos.Get(open["r1"].ID); it.State != todo.TodoDropped || len(d.replies) != 1 {
		t.Fatalf("after a late answer: %+v, sent %+v", it, d.replies)
	}
}

// The chat's routes: every request is listed, an answer by id closes the
// item too, and a client that knows no ids answers by fingerprint.
func TestRequestAnsweredInTheChat(t *testing.T) {
	s, d, step := requestRig(t, permissionRequest("r1"), permissionRequest("r2"))
	step(autoT0, "r1", "r2")
	open := openRequests(s)
	var got struct {
		Dialog   *dialog.Dialog   `json:"dialog"`
		Requests []*dialog.Dialog `json:"requests"`
	}
	decode(t, do(s, "GET", "/api/agents/w2:p1/dialog", userHdr, ""), &got)
	if got.Dialog == nil || got.Dialog.Request != "r1" || len(got.Requests) != 2 {
		t.Fatalf("dialog: %+v", got)
	}
	if w := do(s, "POST", "/api/agents/w2:p1/answer", userHdr, `{"request":"r2","action":"select","index":0,"fingerprint":"fp-r2"}`); w.Code != http.StatusOK {
		t.Fatalf("by id: %d %s", w.Code, w.Body)
	}
	if it, _ := s.todos.Get(open["r2"].ID); it.State != todo.TodoDone || it.Answer == nil || it.Answer.Text != "Yes" {
		t.Fatalf("its item: %+v", it)
	}
	for body, code := range map[string]string{
		`{"request":"r2","action":"select","index":0}`:                     "already_answered",
		`{"request":"r9","action":"select","index":0}`:                     "request_gone",
		`{"request":"r1","action":"select","index":0,"fingerprint":"old"}`: "dialog_changed",
		`{"action":"select","index":0,"fingerprint":"fp-r2"}`:              "dialog_changed",
	} {
		if w := do(s, "POST", "/api/agents/w2:p1/answer", userHdr, body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), code) {
			t.Errorf("%s: %d %s, want %s", body, w.Code, w.Body, code)
		}
	}
	if len(d.replies) != 1 {
		t.Fatalf("sent: %+v", d.replies)
	}
	if w := do(s, "POST", "/api/agents/w2:p1/answer", userHdr, `{"action":"select","index":0,"fingerprint":"fp-r1"}`); w.Code != http.StatusOK || len(d.replies) != 2 || d.replies[1].Request != "r1" {
		t.Fatalf("by fingerprint: %d %s, sent %+v", w.Code, w.Body, d.replies)
	}
}

// A streamed claude's folder is asked about once per repository.
func TestFolderTrust(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, linked, plain, forged := filepath.Join(base, "repo"), filepath.Join(base, "linked"), filepath.Join(base, "plain"), filepath.Join(base, "forged")
	for _, d := range []string{filepath.Join(repo, "sub"), plain, forged} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "x")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "w", linked)
	b, err := os.ReadFile(filepath.Join(linked, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(forged, ".git"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	r, d := newStreamRig(t, nil)
	if lerr := r.s.askFolderTrust(t.Context(), repo, false); lerr != nil {
		t.Fatalf("a host that cannot start it asked: %+v", lerr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = holder.Daemon(ctx, holder.DaemonOptions{Dir: d.Dir, Exe: "/bin/false"})
	}()
	t.Cleanup(func() { cancel(); <-done })
	for end := time.Now().Add(5 * time.Second); !holder.DaemonRunning(d.Dir); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the holders' service did not start")
		}
	}
	asks := func(dir string, trust bool) bool {
		t.Helper()
		lerr := r.s.askFolderTrust(t.Context(), dir, trust)
		if lerr != nil && (lerr.code != "folder_not_trusted" || lerr.status != http.StatusConflict) {
			t.Fatalf("%s: %+v", dir, lerr)
		}
		return lerr != nil
	}
	for _, dir := range []string{repo, filepath.Join(repo, "sub"), linked, plain} {
		if !asks(dir, false) {
			t.Errorf("%s is new to the host and was not asked about", dir)
		}
	}
	if asks(filepath.Join(repo, "sub"), true) {
		t.Fatal("the user's yes was refused")
	}
	for _, dir := range []string{repo, filepath.Join(repo, "sub"), linked} {
		if asks(dir, false) {
			t.Errorf("%s: asked again for a repository the user trusted", dir)
		}
	}
	for _, dir := range []string{plain, forged} {
		if !asks(dir, false) {
			t.Errorf("%s was trusted along with another folder", dir)
		}
	}
	raw, _ := json.Marshal(trustedClaudeFolders())
	if string(raw) != `{"`+repo+`":true}` {
		t.Fatalf("recorded %s, want only %s", raw, repo)
	}
}
