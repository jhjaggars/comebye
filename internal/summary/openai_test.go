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
