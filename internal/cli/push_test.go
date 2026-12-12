package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agenttoken"
)

// pushHub answers POST /api/push as the hub does: 428 with the preview, 428
// approval_pending while the passkey has not answered, then final.
func pushHub(t *testing.T, pending int, final answer) (*Env, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path+" "+r.Header.Get(headerApproval))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Header.Get(headerApproval) == "":
			w.WriteHeader(428)
			io.WriteString(w, `{"code":"approval_required","text":"push desk proj feat/x 4c1e9a0f00000000000000000000000000000000 git@example.com:o/proj.git",`+
				`"approval":{"id":"ap_p1","state":"pending","expires_at":"2026-11-03T09:02:00Z"},"todo":{"id":"t0123456789"},`+
				`"push":{"host":"desk","branch":"feat/x","tip":"4c1e9a0f00000000000000000000000000000000","remote":"origin","url":"git@example.com:o/proj.git","base":"origin/main",`+
				`"commits":[{"sha":"4c1e9a0f00000000000000000000000000000000","subject":"add the thing"}],"diffstat":" f.txt | 2 +-\n 1 file changed"}}`)
		case pending > 0:
			pending--
			w.WriteHeader(428)
			io.WriteString(w, `{"code":"approval_pending","text":"push …","approval":{"id":"ap_p1","state":"pending"}}`)
		default:
			w.WriteHeader(final.code)
			io.WriteString(w, final.body)
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	agenttoken.LoadOrCreate(dir)
	m := map[string]string{"COMEBYE_URL": srv.URL, "COMEBYE_STATE_DIR": dir, "HERDR_PANE_ID": "w2:p1"}
	var out, errb strings.Builder
	return &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""),
		Getenv: func(k string) string { return m[k] }, Hostname: func() (string, error) { return "desk", nil },
		Now: func() time.Time { return time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC) }, Sleep: func(time.Duration) {}}, &calls
}

func TestPushRequestWaitsThenPrintsTheOutcome(t *testing.T) {
	e, calls := pushHub(t, 2, answer{200, `{"push":{"remote":"origin","url":"git@example.com:o/proj.git","branch":"feat/x","tip":"4c1e9a0f00000000000000000000000000000000","ok":true,"outcome":"pushed","lines":["To git@example.com:o/proj.git","*\t4c1e9a0:refs/heads/feat/x\t[new branch]"]},"todo":"t0123456789"}`})
	if code := run(e, "push", "request"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.Stderr)
	}
	errs, out := e.Stderr.(*strings.Builder).String(), e.Stdout.(*strings.Builder).String()
	for _, want := range []string{"Push feat/x at 4c1e9a0 to origin (git@example.com:o/proj.git), from desk.", "1 commit not in origin/main:", "4c1e9a0 add the thing", "f.txt | 2 +-", "t0123456789"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errs)
		}
	}
	if !strings.Contains(out, "Pushed 4c1e9a0 to feat/x on origin") || !strings.Contains(out, "[new branch]") {
		t.Errorf("stdout = %q", out)
	}
	want := "POST /api/push |POST /api/push ap_p1|POST /api/push ap_p1|POST /api/push ap_p1"
	if got := strings.Join(*calls, "|"); got != want {
		t.Fatalf("calls %q, want %q", got, want)
	}
}

func TestPushRequestRejectedExitsNonZero(t *testing.T) {
	e, _ := pushHub(t, 0, answer{200, `{"push":{"remote":"origin","branch":"feat/x","tip":"4c1e9a0","ok":false,"outcome":"rejected","lines":["! [rejected] (fetch first)"]}}`})
	if code := run(e, "push", "request"); code == 0 {
		t.Fatal("a rejected push exited 0")
	}
	if out := e.Stdout.(*strings.Builder).String(); !strings.Contains(out, "the remote has moved. Nothing was forced or retried") || !strings.Contains(out, "(fetch first)") {
		t.Fatalf("stdout = %q", out)
	}
}

func TestPushRequestRefusedApprovalPushesNothing(t *testing.T) {
	e, _ := pushHub(t, 0, answer{403, `{"code":"approval_refused","message":"that approval is for \"push … a\", not \"push … b\": send the call without one to ask again"}`})
	if code := run(e, "push", "request"); code == 0 {
		t.Fatal("exit 0")
	}
	if errs := e.Stderr.(*strings.Builder).String(); !strings.Contains(errs, "nothing was pushed: that approval is for") {
		t.Fatalf("stderr = %q", errs)
	}
}
