package summary

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "made-up-key-0123456789abcdef"

func keyFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(p, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func newTestOpenAI(t *testing.T, url string, timeout time.Duration) *OpenAI {
	t.Helper()
	o, err := NewOpenAI(OpenAIConfig{URL: url + "/v1", Model: "made-up-model", KeyFile: keyFile(t), Timeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func answer(content string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	return string(b)
}

func TestOpenAIRequestAndAnswer(t *testing.T) {
	fixture, err := os.ReadFile("testdata/openai_ok.json")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+testKey {
			http.Error(w, "unauthorized", 401)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.Write(fixture)
	}))
	defer srv.Close()
	o := newTestOpenAI(t, srv.URL, 0)
	s, rep, err := Summarise(context.Background(), o, Request{Role: "worker", Working: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if s.Flag != "none" || !strings.HasPrefix(s.Doing, "S2 (CSV export") {
		t.Fatalf("summary %+v", s)
	}
	if rep.Model != "made-up-model" || rep.Tokens.In != 1000 || rep.Tokens.CR != 200 || rep.Tokens.Out != 80 || rep.Tokens.Calls != 1 {
		t.Fatalf("reply %+v", rep)
	}
	if got["max_tokens"] != float64(2000) || got["model"] != "made-up-model" || got["stream"] != false {
		t.Fatalf("request %v", got)
	}
	if got["no-log"] != true {
		t.Fatalf("the request lacks the top-level no-log field: %v", got)
	}
	if k, _ := got["chat_template_kwargs"].(map[string]any); k["enable_thinking"] != false {
		t.Fatalf("reasoning not turned off: %v", got)
	}
	msgs := got["messages"].([]any)
	if msgs[0].(map[string]any)["content"] != Prompt || msgs[0].(map[string]any)["role"] != "system" {
		t.Fatal("the prompt was not sent as the system message")
	}
}

func TestOpenAIKeyNeverInError(t *testing.T) {
	// A server that echoes the key back in its error body.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request from "+r.Header.Get("Authorization"), 400)
	}))
	defer srv.Close()
	_, err := newTestOpenAI(t, srv.URL, 0).Complete(context.Background(), Prompt, "x")
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), testKey[:12]) {
		t.Fatalf("the key is in the error: %v", err)
	}
	// Nor when the connection fails.
	srv.Close()
	_, err = newTestOpenAI(t, srv.URL, 0).Complete(context.Background(), Prompt, "x")
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("err = %v", err)
	}
	// A missing key file is an error that names no key.
	o, _ := NewOpenAI(OpenAIConfig{URL: "https://llm.example.ts.net/v1", Model: "m", KeyFile: filepath.Join(t.TempDir(), "none")})
	if _, err := o.Complete(context.Background(), Prompt, "x"); err == nil || !strings.Contains(err.Error(), "key file") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenAIRedirectRefused(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(answer(`{"doing":"A","finished":"","flag":"none"}`)))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	_, err := newTestOpenAI(t, srv.URL, 0).Complete(context.Background(), Prompt, "x")
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("err = %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("the redirect was followed")
	}
}

func TestCheckURL(t *testing.T) {
	peers := []string{"corp.example"}
	for _, ok := range []string{
		"https://llm.example.ts.net/v1",
		"https://LLM.Example.TS.NET./v1",
		"https://llm.corp.example/v1",
		"http://127.0.0.1:8080/v1",
		"https://127.0.0.1:8080",
		"http://localhost:9/v1",
		"http://[::1]:8080/v1",
	} {
		if _, err := CheckURL(ok, peers); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"http://llm.example.ts.net/v1", // not https
		"https://api.example.com/v1",   // public
		"https://evilts.net/v1",        // not under ts.net
		"https://ts.net/v1",            // the domain itself
		"https://corp.example.attacker.test/v1",
		"https://10.0.0.5/v1", // an address, not a private-network name
		"ftp://127.0.0.1/",
		"https://user:pw@llm.example.ts.net/v1",
		"llm.example.ts.net/v1",
		"",
	} {
		if _, err := CheckURL(bad, peers); !errors.Is(err, ErrAddress) {
			t.Errorf("%q accepted (err %v)", bad, err)
		}
		if _, err := NewOpenAI(OpenAIConfig{URL: bad, Model: "m", PeerDomains: peers}); err == nil {
			t.Errorf("NewOpenAI accepted %q", bad)
		}
	}
}

func TestOpenAIFailures(t *testing.T) {
	cases := []struct {
		name string
		body string
		want error
	}{
		{"all reasoning in tags", answer("<think>" + strings.Repeat("hmm ", 500) + "</think>"), ErrReasoning},
		{"reasoning cut off", answer("<think>" + strings.Repeat("hmm ", 500)), ErrReasoning},
		{"reasoning in its own field", `{"choices":[{"message":{"content":"","reasoning_content":"I think..."}}]}`, ErrReasoning},
		{"null content", `{"choices":[{"message":{"content":null}}]}`, ErrEmpty},
		{"no choices", `{"choices":[]}`, ErrEmpty},
		{"not JSON", `<html>gateway</html>`, ErrMalformed},
		{"prose", answer("The agent is building the export."), ErrMalformed},
		{"oversized answer", answer(`{"doing":"` + strings.Repeat("very ", 60) + `","finished":"","flag":"none"}`), ErrOversized},
		{"oversized body", answer(strings.Repeat("x", maxBody)), ErrOversized},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(c.body)) }))
			defer srv.Close()
			_, _, err := Summarise(context.Background(), newTestOpenAI(t, srv.URL, 0), Request{Now: now})
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestOpenAITimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()
	defer close(release) // before Close, which waits for the handler
	start := time.Now()
	_, err := newTestOpenAI(t, srv.URL, 200*time.Millisecond).Complete(context.Background(), Prompt, "x")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
	if o, _ := NewOpenAI(OpenAIConfig{URL: "https://llm.example.ts.net", Model: "m"}); o.cfg.Timeout != 60*time.Second || o.endpoint != "https://llm.example.ts.net/chat/completions" {
		t.Fatalf("defaults %+v %s", o.cfg, o.endpoint)
	}
}

func TestOpenAINoLogConfigurable(t *testing.T) {
	var bodies []map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		bodies = append(bodies, m)
		mu.Unlock()
		w.Write([]byte(answer(`{"doing":"A","finished":"","flag":"none"}`)))
	}))
	defer srv.Close()
	for _, allow := range []bool{false, true} {
		o, err := NewOpenAI(OpenAIConfig{URL: srv.URL, Model: "m", AllowLogging: allow})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := o.Complete(context.Background(), Prompt, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if v, ok := bodies[0]["no-log"]; !ok || v != true {
		t.Fatalf("by default the body must carry \"no-log\": true at the top level: %v", bodies[0])
	}
	if _, ok := bodies[1]["no-log"]; ok {
		t.Fatalf("AllowLogging still sent no-log: %v", bodies[1])
	}
}

func TestOpenAIOneRequestAtATime(t *testing.T) {
	var inFlight, most, hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		hits.Add(1)
		time.Sleep(30 * time.Millisecond)
		w.Write([]byte(answer(`{"doing":"A","finished":"","flag":"none"}`)))
	}))
	defer srv.Close()
	o := newTestOpenAI(t, srv.URL, 0)
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := o.Complete(context.Background(), Prompt, "x")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if most.Load() != 1 || hits.Load() != 5 {
		t.Fatalf("at most %d requests at once (want 1), %d in all (want 5)", most.Load(), hits.Load())
	}
}

// busyServer answers 429 to its first n requests (all of them if n < 0), with
// Retry-After when ra is set and the caller's key echoed in the body.
func busyServer(t *testing.T, n int32, ra string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := hits.Add(1)
		if n < 0 || h <= n {
			if ra != "" {
				w.Header().Set("Retry-After", ra)
			}
			http.Error(w, "no free slot for "+r.Header.Get("Authorization"), http.StatusTooManyRequests)
			return
		}
		w.Write([]byte(answer(`{"doing":"A","finished":"","flag":"none"}`)))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// recordSleeps makes o's back-off instant and keeps the waits asked for.
func recordSleeps(o *OpenAI) *[]time.Duration {
	var waits []time.Duration
	o.sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	return &waits
}

func TestOpenAI429ThenOK(t *testing.T) {
	srv, hits := busyServer(t, 1, "3")
	o := newTestOpenAI(t, srv.URL, 0)
	waits := recordSleeps(o)
	s, _, err := Summarise(context.Background(), o, Request{Now: now})
	if err != nil || s.Doing != "A" {
		t.Fatalf("%+v %v", s, err)
	}
	if hits.Load() != 2 || len(*waits) != 1 || (*waits)[0] != 3*time.Second {
		t.Fatalf("hits %d waits %v (want 2 hits, one wait of Retry-After's 3s)", hits.Load(), *waits)
	}
	// Without Retry-After, the back-off is used; a huge Retry-After is capped.
	srv2, _ := busyServer(t, 2, "")
	o2 := newTestOpenAI(t, srv2.URL, 0)
	w2 := recordSleeps(o2)
	if _, err := o2.Complete(context.Background(), Prompt, "x"); err != nil {
		t.Fatal(err)
	}
	if len(*w2) != 2 || (*w2)[0] != time.Second || (*w2)[1] != 2*time.Second {
		t.Fatalf("back-off %v", *w2)
	}
	if got := o2.retryWait(1, "3600"); got != retryMaxWait {
		t.Fatalf("Retry-After 3600 waits %v", got)
	}
}

func TestOpenAI429GivesUp(t *testing.T) {
	srv, hits := busyServer(t, -1, "")
	o := newTestOpenAI(t, srv.URL, 0)
	waits := recordSleeps(o)
	_, err := o.Complete(context.Background(), Prompt, "x")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
	if hits.Load() != retryTries || len(*waits) != retryTries-1 {
		t.Fatalf("%d tries, waits %v", hits.Load(), *waits)
	}
	var total time.Duration
	for _, w := range *waits {
		total += w
	}
	if total > 20*time.Second {
		t.Fatalf("back-off totals %v, not well within the 60 s time-out", total)
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), testKey[:12]) {
		t.Fatalf("the key is in the error: %v", err)
	}
	// A wait that would end past the deadline is not started.
	srv2, hits2 := busyServer(t, -1, "10")
	o2 := newTestOpenAI(t, srv2.URL, 5*time.Second)
	recordSleeps(o2)
	if _, err := o2.Complete(context.Background(), Prompt, "x"); !errors.Is(err, ErrBusy) || hits2.Load() != 1 {
		t.Fatalf("err %v after %d tries", err, hits2.Load())
	}
}

func TestOpenAI429RealWait(t *testing.T) {
	// The real sleep honours Retry-After: 1 and the call succeeds.
	srv, _ := busyServer(t, 1, "1")
	start := time.Now()
	if _, err := newTestOpenAI(t, srv.URL, 0).Complete(context.Background(), Prompt, "x"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < time.Second || d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}
