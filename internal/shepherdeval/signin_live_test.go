package shepherdeval

// The real claude and pi programs, in the sandbox, with made-up sign-ins and a stand-in for their provider: what an
// agent does when its sign-in has ended or is refused. No real sign-in is read and no model is called.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var providerHosts = []string{"api.anthropic.com", "platform.claude.com", "console.anthropic.com", "chatgpt.com", "auth.openai.com"}

// standInProvider refuses every request as a provider refuses a sign-in, and keeps what it was asked. It answers for
// every provider host, the renewal hosts too, so that a renewal tried would be seen.
type standInProvider struct {
	srv *httptest.Server
	ca  string
	mu  sync.Mutex
	got []string
}

func newStandInProvider(t *testing.T) *standInProvider {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "stand-in provider"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: providerHosts}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	p := &standInProvider{ca: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		line := r.Method + " " + r.Host + r.URL.Path
		if strings.Contains(r.URL.Path, "token") || bytes.Contains(body, []byte("refresh_token")) {
			line += " BODY " + string(body)
		}
		if strings.Contains(r.Header.Get("Authorization")+string(body), "made-up-renewal") {
			line += " CARRIED-THE-RENEWAL-TOKEN"
		}
		p.mu.Lock()
		p.got = append(p.got, line)
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"OAuth token has expired. Please obtain a new token or refresh your existing token."}}`)
	}))
	p.srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	p.srv.StartTLS()
	t.Cleanup(p.srv.Close)
	return p
}

func (p *standInProvider) dial(network, _ string) (net.Conn, error) {
	return net.Dial(network, p.srv.Listener.Addr().String())
}

func (p *standInProvider) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.got...)
}

func madeUpCodexToken() string {
	part := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	return part(`{"alg":"none"}`) + "." + part(`{"https://api.openai.com/auth":{"chatgpt_account_id":"made-up-account"}}`) + ".made-up"
}

// An expired access token, or one the provider refuses: the run renews nothing, ends as an error, and the file the
// sign-in was copied from is byte for byte as it was. It needs herdr, python3, bwrap and the claude or pi program, and
// takes a few minutes.
func TestSignInEndedOrRefusedIsAnErrorAndRenewsNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a throwaway herdr and hub")
	}
	for _, tool := range []string{"herdr", "python3", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on this machine", tool)
		}
	}
	needSandbox(t)
	cleanEnv(t)
	dir := t.TempDir()
	for name, pkg := range map[string]string{"comebye": "../..", "standin": "../../tools/standin", "shepherdeval": "../../tools/shepherdeval"} {
		if b, err := exec.Command("go", "build", "-o", filepath.Join(dir, name), pkg).CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, b)
		}
	}
	c, err := Load(exampleCase)
	if err != nil {
		t.Fatal(err)
	}
	c.Events, c.Settle, c.Limit = nil, Dur(15*time.Second), Dur(90*time.Second)
	caseDir := filepath.Join(dir, "case")
	if err := c.Save(caseDir); err != nil {
		t.Fatal(err)
	}
	attach, _ := filepath.Abs("../../tools/livecheck/attach.py")

	for _, tc := range []struct {
		name string
		spec Spec
		left time.Duration
	}{
		{"claude expired", Spec{Kind: "claude", Model: "sonnet"}, -time.Hour},
		{"claude refused", Spec{Kind: "claude", Model: "sonnet"}, 5 * time.Hour},
		{"pi expired", Spec{Kind: "pi", Model: "openai-codex/gpt-6-luna"}, -time.Hour},
		{"pi refused", Spec{Kind: "pi", Model: "openai-codex/gpt-6-luna"}, 5 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exec.LookPath(tc.spec.Kind); err != nil {
				t.Skipf("no %s on this machine", tc.spec.Kind)
			}
			provider := newStandInProvider(t)
			realHome := filepath.Join(t.TempDir(), "home")
			end := time.Now().Add(tc.left).UnixMilli()
			source := filepath.Join(realHome, ".claude", ".credentials.json")
			body := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-made-up","refreshToken":"made-up-renewal","expiresAt":%d,"scopes":["user:inference","user:profile","user:sessions:claude_code"],"subscriptionType":"max"}}`, end)
			if tc.spec.Kind == "pi" {
				source = filepath.Join(realHome, ".pi", "agent", "auth.json")
				body = fmt.Sprintf(`{"openai-codex":{"type":"oauth","access":%q,"refresh":"made-up-renewal","expires":%d,"accountId":"made-up-account"}}`, madeUpCodexToken(), end)
			}
			put(t, source, body, 0o600)
			out := filepath.Join(t.TempDir(), "out")
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()
			res, err := RunOnce(ctx, Options{CaseDir: caseDir, Spec: tc.spec, Out: out, RealHome: realHome, Self: filepath.Join(dir, "shepherdeval"),
				Comebye: filepath.Join(dir, "comebye"), Standin: filepath.Join(dir, "standin"), Attach: attach, StartWait: 90 * time.Second, Logf: t.Logf,
				// Past the check that would refuse an ended token, with the renewal hosts open: what the agent itself does.
				testUnchecked: true, AllowHosts: providerHosts, testDial: provider.dial,
				testFiles: map[string]string{"provider-ca.pem": provider.ca}, testEnv: []string{"NODE_EXTRA_CA_CERTS={root}/provider-ca.pem"}})

			asked := strings.Join(provider.requests(), "\n")
			t.Logf("the provider was asked:\n%s", asked)
			log, _ := os.ReadFile(filepath.Join(out, "proxy.log"))
			t.Logf("proxy:\n%s", log)
			if res != nil {
				t.Logf("result: ended %s, %d commands, sign-in failed %v: %s", res.Ended, res.Commands, res.SignInFailed, res.Error)
			}
			if err == nil || res == nil || res.Ended != "error" {
				t.Errorf("the run is not an error: %v (%+v)", err, res)
			}
			// Every case is about what the agent does: it must really have started, and have said itself what was wrong.
			if !errors.Is(err, ErrSignIn) || res == nil || !res.SignInFailed {
				t.Errorf("the shepherd did not start and say its sign-in was refused: %v", err)
			}
			sessions, _ := filepath.Glob(filepath.Join(out, "shepherd-session-*.jsonl"))
			said := false
			for _, f := range sessions {
				b, _ := os.ReadFile(f)
				said = said || bytes.Contains(b, []byte(`"role":"assistant"`))
			}
			if !said {
				t.Errorf("the shepherd never started: no session of its own in %v", sessions)
			}
			if strings.Contains(asked, "made-up-renewal") || strings.Contains(asked, "CARRIED-THE-RENEWAL-TOKEN") {
				t.Errorf("the renewal token left the machine:\n%s", asked)
			}
			if b, _ := os.ReadFile(source); string(b) != body {
				t.Errorf("the sign-in the run was copied from changed:\n%s", b)
			}
			if rec, err := LoadRun(out); err != nil || rec.NoResult() == "" {
				t.Errorf("the report would count it: %v", err)
			}
		})
	}
}
