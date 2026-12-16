package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/openclaw"
	"github.com/jhjaggars/comebye/internal/openclaw/openclawtest"
)

func openclawLab(t *testing.T) (*openclawtest.Gateway, *openclaw.Gateway, herdr.AgentInfo) {
	t.Helper()
	fake := openclawtest.New("tok")
	srv, url := fake.Server()
	t.Cleanup(srv.Close)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	g := &openclaw.Gateway{
		Name:     "lab",
		Client:   &openclaw.Client{URL: url, Token: "tok", Identity: openclaw.NewIdentity(priv)},
		Mirror:   &openclaw.Mirror{Dir: t.TempDir()},
		KeepFile: filepath.Join(t.TempDir(), "keep.json"),
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go g.Start(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, a := range g.Agents() {
			if a.Name == "lab-main" && a.Status == herdr.StatusIdle {
				return fake, g, a
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the gateway never listed its main session")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOpenclawApprovalIsADialog(t *testing.T) {
	fake, g, a := openclawLab(t)
	ctx := context.Background()
	if d, _, err := openclawDialog(ctx, g, a); d != nil || err != nil {
		t.Fatalf("idle session: dialog %+v, %v; want none", d, err)
	}
	id := fake.RequestApproval("agent:main:main", "make deploy")
	d, _, err := openclawDialog(ctx, g, a)
	if err != nil || d == nil {
		t.Fatalf("dialog = %+v, %v", d, err)
	}
	if d.Kind != openclawExecDialog || d.Detail != "make deploy" || !d.Answerable || d.Fingerprint == "" {
		t.Errorf("dialog = %+v", d)
	}
	if d.CancelLabel != "" {
		t.Errorf("cancel label %q: Deny is an option, so no separate cancel", d.CancelLabel)
	}
	info, _ := describeBlocked(d, nil)
	if info.Kind != "permission" || info.Label != "approval (make deploy)" {
		t.Errorf("blocked on %+v", info)
	}

	dd := newAnswerDedupe()
	now := time.Now()
	st, _ := answerOpenclaw(ctx, g, a, answerBody{Action: dialog.ActionSelect, Index: 0, Fingerprint: "stale"}, dd, now)
	if st != http.StatusConflict {
		t.Errorf("a stale fingerprint answered %d, want 409", st)
	}
	st, _ = answerOpenclaw(ctx, g, a, answerBody{Action: dialog.ActionToggle, Fingerprint: d.Fingerprint}, dd, now)
	if st != http.StatusBadRequest {
		t.Errorf("toggle answered %d, want 400", st)
	}
	st, body := answerOpenclaw(ctx, g, a, answerBody{Action: dialog.ActionSelect, Index: 0, Fingerprint: d.Fingerprint}, dd, now)
	if st != http.StatusOK {
		t.Fatalf("answer = %d %v", st, body)
	}
	if got := fake.Approval(id).Decision; got != "allow-once" {
		t.Errorf("decision %q, want allow-once", got)
	}
	st, _ = answerOpenclaw(ctx, g, a, answerBody{Action: dialog.ActionSelect, Index: 0, Fingerprint: d.Fingerprint}, dd, now)
	if st != http.StatusConflict {
		t.Errorf("answering twice: %d, want 409", st)
	}
}

func TestOpenclawQuestionCancel(t *testing.T) {
	fake, g, a := openclawLab(t)
	ctx := context.Background()
	id := fake.Ask("agent:main:main", "Pick", "Which one?", "A", "B")
	d, _, err := openclawDialog(ctx, g, a)
	if err != nil || d == nil || d.Kind != openclawQuestionDialog || len(d.Options) != 2 || d.CancelLabel == "" {
		t.Fatalf("dialog = %+v, %v", d, err)
	}
	st, body := answerOpenclaw(ctx, g, a, answerBody{Action: dialog.ActionCancel, Index: -1, Fingerprint: d.Fingerprint}, newAnswerDedupe(), time.Now())
	if st != http.StatusOK {
		t.Fatalf("cancel = %d %v", st, body)
	}
	if !fake.Question(id).Cancelled {
		t.Error("the question was not cancelled")
	}
}
