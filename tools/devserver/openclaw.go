package main

import (
	"encoding/json"
	"log"
	"net/http"
	"sync"

	"github.com/jhjaggars/comebye/internal/openclaw/openclawtest"
)

// serveOpenclaw serves a fake OpenClaw gateway for the dev server and the
// browser checks (openclaw.mjs): an agent "main" with its main session and
// one labelled session, each with a short history. The control endpoints
// raise what a running agent would:
//
//	POST /control/approval?command=...   a command approval in the main session
//	POST /control/ask?question=...       a question (options Red, Blue)
//
// Each answers {"id": ...}; GET /control/state shows what was decided.
func serveOpenclaw(addr, token string) error {
	g := openclawtest.New(token)
	g.AddMessage("agent:main:main", map[string]any{"role": "user", "content": "What is on the calendar today?"})
	g.AddMessage("agent:main:main", map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Two meetings: a design review at 10:00 and a 1:1 at 15:00."}}, "stopReason": "stop"})
	g.AddSession("agent:main:dashboard:groceries", "main", "groceries")
	g.AddMessage("agent:main:dashboard:groceries", map[string]any{"role": "user", "content": "Add oat milk to the list"})
	g.AddMessage("agent:main:dashboard:groceries", map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Added oat milk."}}, "stopReason": "stop"})
	var mu sync.Mutex
	ids := map[string]string{}
	mux := http.NewServeMux()
	mux.Handle("/", g.Handler())
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("POST /control/approval", func(w http.ResponseWriter, r *http.Request) {
		cmd := r.URL.Query().Get("command")
		if cmd == "" {
			cmd = "make deploy"
		}
		id := g.RequestApproval("agent:main:main", cmd)
		mu.Lock()
		ids["approval"] = id
		mu.Unlock()
		reply(w, map[string]string{"id": id})
	})
	mux.HandleFunc("POST /control/ask", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("question")
		if q == "" {
			q = "Which color should the widget be?"
		}
		id := g.Ask("agent:main:main", "Color", q, "Red", "Blue")
		mu.Lock()
		ids["question"] = id
		mu.Unlock()
		reply(w, map[string]string{"id": id})
	})
	mux.HandleFunc("GET /control/state", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		aid, qid := ids["approval"], ids["question"]
		mu.Unlock()
		out := map[string]any{"calls": g.Calls()}
		if a := g.Approval(aid); a != nil {
			out["approval"] = a.Decision
		}
		if q := g.Question(qid); q != nil {
			out["question"] = map[string]any{"answer": q.Answer, "cancelled": q.Cancelled}
		}
		reply(w, out)
	})
	log.Printf("fake OpenClaw gateway on ws://%s/", addr)
	return http.ListenAndServe(addr, mux)
}
