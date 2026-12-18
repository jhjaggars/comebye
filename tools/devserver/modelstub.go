package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// The stub model endpoint (-model-stub ADDR): an OpenAI-compatible chat
// completions route for the hub's activity summaries in the dev harness and
// live checks, so no real model and no key is ever used. Every request is
// answered with a fixed summary in the shape internal/summary accepts, and
// logged with the fixture agents whose recorded words arrived in it:
//
//	model-stub: request 3: agents [alpha] (1834 bytes)
//
// An agent's words are recognised by the first 40 characters of each text
// the fake recorded for it (white space folded, as the summary input folds
// it). GET /stub/log answers the log so far as JSON.

type stubLog struct {
	mu    sync.Mutex
	n     int
	lines []stubEntry
	file  string
}

type stubEntry struct {
	N      int       `json:"n"`
	At     time.Time `json:"at"`
	Agents []string  `json:"agents"`
	Bytes  int       `json:"bytes"`
}

func (f *fake) serveModelStub(addr, logFile string) error {
	sl := &stubLog{file: logFile}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err := json.Unmarshal(b, &body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		user := ""
		for _, m := range body.Messages {
			if m.Role == "user" {
				user += m.Content
			}
		}
		agents := f.agentsIn(user)
		e := sl.add(agents, len(user))
		doing := "stub summary: the fixture task is in progress"
		if len(agents) > 0 {
			doing = "stub summary of " + strings.Join(agents, ", ") + ": the fixture task is in progress"
		}
		content, _ := json.Marshal(map[string]string{"doing": doing, "finished": "", "flag": "none"})
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"model":   "stub-model",
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": string(content)}}},
			"usage":   map[string]any{"prompt_tokens": e.Bytes / 4, "completion_tokens": 20},
		})
	})
	mux.HandleFunc("GET /stub/log", func(w http.ResponseWriter, r *http.Request) {
		sl.mu.Lock()
		defer sl.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"requests": sl.lines})
	})
	fmt.Println("model stub listening on", addr)
	return http.ListenAndServe(addr, mux)
}

func (sl *stubLog) add(agents []string, n int) stubEntry {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	sl.n++
	e := stubEntry{N: sl.n, At: time.Now().UTC(), Agents: agents, Bytes: n}
	sl.lines = append(sl.lines, e)
	line := fmt.Sprintf("model-stub: request %d: agents [%s] (%d bytes)", e.N, strings.Join(agents, " "), n)
	log.Print(line)
	if sl.file != "" {
		if fh, err := os.OpenFile(sl.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintln(fh, line)
			fh.Close()
		}
	}
	return e
}

// agentsIn names the fixture agents whose recorded words are in text.
func (f *fake) agentsIn(text string) []string {
	text = strings.Join(strings.Fields(text), " ")
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.agents {
		for _, s := range a.said {
			s = strings.Join(strings.Fields(s), " ")
			if len(s) > 40 {
				s = s[:40]
			}
			if len(s) >= 8 && strings.Contains(text, s) {
				out = append(out, a.Name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}
