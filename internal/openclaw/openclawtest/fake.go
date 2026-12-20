// Package openclawtest is a fake OpenClaw gateway for tests and the dev
// server: the handshake (a signed device and the shared token), sessions,
// history, prompts (it answers "echo: <text>"), aborts, command approvals
// and questions, over the same WebSocket protocol as the real one.
package openclawtest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/jhjaggars/comebye/internal/openclaw"
)

// Gateway is the fake. Build it with New; serve it with Server or Handler.
type Gateway struct {
	Token string
	// Pairing: when set, a device not in Paired is refused with
	// PAIRING_REQUIRED, as a gateway does for a LAN client.
	Pairing bool
	// Reply makes the assistant's answer to a prompt; default "echo: <text>".
	Reply func(text string) string
	// HoldReply, when set, is asked about every call once its answer is made:
	// the answer is sent only when the channel it returns closes (nil: at
	// once), and later calls are served meanwhile. Set it before serving.
	HoldReply func(method string) <-chan struct{}
	// Refuse, when set, is asked about every call before it is served: a
	// non-nil error is the answer. Set it before serving.
	Refuse func(method string) *openclaw.Error

	mu       sync.Mutex
	paired   map[string]bool
	sessions []*Session
	conns    map[*conn]bool
	pending  []*Approval
	asks     []*Question
	seq      int
	calls    []string
	now      func() time.Time
}

// Session is one session of the fake.
type Session struct {
	Key, ID, Agent, Label string
	Kind                  string // "direct" by default
	UpdatedAt             int64
	Running               bool
	Messages              []map[string]any
}

// Approval is a pending command approval.
type Approval struct {
	ID, SessionKey, Command string
	Decision                string // set once resolved
	onResolve               func(decision string)
}

// Question is a pending question.
type Question struct {
	ID, SessionKey, Header, Text string
	Options                      []string
	Answer                       string
	Cancelled                    bool
}

// New returns a fake with the token and one agent's main session.
func New(token string) *Gateway {
	g := &Gateway{Token: token, paired: map[string]bool{}, conns: map[*conn]bool{}, now: time.Now}
	g.AddSession("agent:main:main", "main", "")
	return g
}

// Pair lets a device connect while Pairing is on.
func (g *Gateway) Pair(deviceID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paired[deviceID] = true
}

// Calls lists the methods called so far, in order.
func (g *Gateway) Calls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

// AddSession adds a session and returns it.
func (g *Gateway) AddSession(key, agent, label string) *Session {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seq++
	s := &Session{Key: key, ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", g.seq), Agent: agent, Label: label,
		Kind: "direct", UpdatedAt: g.now().UnixMilli()}
	g.sessions = append(g.sessions, s)
	return s
}

// RemoveSession forgets a session, without an event.
func (g *Gateway) RemoveSession(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, s := range g.sessions {
		if s.Key == key {
			g.sessions = append(g.sessions[:i:i], g.sessions[i+1:]...)
			return
		}
	}
}

// Session finds a session by key.
func (g *Gateway) Session(key string) *Session {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.session(key)
}

func (g *Gateway) session(key string) *Session {
	for _, s := range g.sessions {
		if s.Key == key {
			return s
		}
	}
	return nil
}

// AddMessage appends a message to a session's history and returns its id.
func (g *Gateway) AddMessage(key string, m map[string]any) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.addMessage(g.session(key), m)
}

func (g *Gateway) addMessage(s *Session, m map[string]any) string {
	g.seq++
	id := fmt.Sprintf("m%06d", g.seq)
	m["__openclaw"] = map[string]any{"id": id, "seq": len(s.Messages) + 1}
	if _, ok := m["timestamp"]; !ok {
		m["timestamp"] = g.now().UnixMilli()
	}
	s.Messages = append(s.Messages, m)
	s.UpdatedAt = g.now().UnixMilli()
	return id
}

// RequestApproval starts a run in the session that waits on a command
// approval; allowing it runs the "command" (a tool result), denying it
// refuses. It returns the approval's id.
func (g *Gateway) RequestApproval(key, command string) string {
	g.mu.Lock()
	s := g.session(key)
	g.seq++
	callID := fmt.Sprintf("call_%d", g.seq)
	g.addMessage(s, map[string]any{"role": "assistant", "content": []any{
		map[string]any{"type": "toolCall", "id": callID, "name": "exec", "arguments": map[string]any{"command": command}}},
		"stopReason": "toolUse"})
	s.Running = true
	a := &Approval{ID: fmt.Sprintf("ap-%d", g.seq), SessionKey: key, Command: command}
	a.onResolve = func(decision string) {
		out := "ran: " + command
		if decision == "deny" {
			out = "Exec denied (user-denied): " + command
		}
		g.addMessage(s, map[string]any{"role": "toolResult", "toolCallId": callID, "toolName": "exec",
			"content": []any{map[string]any{"type": "text", "text": out}}})
		g.addMessage(s, map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "done"}}, "stopReason": "stop"})
		s.Running = false
	}
	g.pending = append(g.pending, a)
	g.mu.Unlock()
	g.broadcast("sessions.changed", map[string]any{"sessionKey": key, "phase": "start", "hasActiveRun": true})
	g.broadcast("exec.approval.requested", map[string]any{"id": a.ID, "request": map[string]any{"sessionKey": key, "command": command}})
	return a.ID
}

// Approval returns an approval by id.
func (g *Gateway) Approval(id string) *Approval {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, a := range g.pending {
		if a.ID == id {
			return a
		}
	}
	return nil
}

// Ask adds a pending question to the session and returns its id.
func (g *Gateway) Ask(key, header, text string, options ...string) string {
	g.mu.Lock()
	g.seq++
	q := &Question{ID: fmt.Sprintf("q-%d", g.seq), SessionKey: key, Header: header, Text: text, Options: options}
	g.asks = append(g.asks, q)
	g.mu.Unlock()
	g.broadcast("question.requested", map[string]any{"id": q.ID, "sessionKey": key})
	return q.ID
}

// Question returns a question by id.
func (g *Gateway) Question(id string) *Question {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, q := range g.asks {
		if q.ID == id {
			return q
		}
	}
	return nil
}

// Server serves the fake on a test server; its URL is ws://.
func (g *Gateway) Server() (*httptest.Server, string) {
	srv := httptest.NewServer(g.Handler())
	return srv, "ws" + strings.TrimPrefix(srv.URL, "http")
}

// Handler is the fake's WebSocket endpoint.
func (g *Gateway) Handler() http.Handler {
	return websocket.Server{
		// No Origin check: comebye, like any backend client, sends none.
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler:   g.serve,
	}
}

type conn struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (c *conn) send(v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = websocket.JSON.Send(c.ws, v)
}

// Event sends an event to every connected client.
func (g *Gateway) Event(name string, payload any) { g.broadcast(name, payload) }

func (g *Gateway) broadcast(event string, payload any) {
	g.mu.Lock()
	var cs []*conn
	for c := range g.conns {
		cs = append(cs, c)
	}
	g.mu.Unlock()
	for _, c := range cs {
		c.send(map[string]any{"type": "event", "event": event, "payload": payload})
	}
}

type frame struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (g *Gateway) serve(ws *websocket.Conn) {
	c := &conn{ws: ws}
	nonce := fmt.Sprintf("nonce-%d", time.Now().UnixNano())
	c.send(map[string]any{"type": "event", "event": "connect.challenge", "payload": map[string]any{"nonce": nonce, "ts": time.Now().UnixMilli()}})
	var f frame
	if websocket.JSON.Receive(ws, &f) != nil || f.Method != "connect" {
		return
	}
	if code, msg := g.checkConnect(f.Params, nonce); code != "" {
		c.send(map[string]any{"type": "res", "id": f.ID, "ok": false, "error": map[string]any{"code": "UNAUTHORIZED", "message": msg, "details": map[string]any{"code": code, "requestId": "req-1"}}})
		return
	}
	c.send(map[string]any{"type": "res", "id": f.ID, "ok": true, "payload": map[string]any{
		"type": "hello-ok", "protocol": 4, "server": map[string]any{"version": "fake", "connId": "c1"},
		"auth":   map[string]any{"role": "operator", "scopes": []string{"operator.read", "operator.write", "operator.approvals", "operator.questions"}},
		"policy": map[string]any{"tickIntervalMs": 30000}}})
	g.mu.Lock()
	g.conns[c] = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.conns, c)
		g.mu.Unlock()
	}()
	for {
		var f frame
		if websocket.JSON.Receive(ws, &f) != nil {
			return
		}
		g.mu.Lock()
		g.calls = append(g.calls, f.Method)
		g.mu.Unlock()
		if g.Refuse != nil {
			if e := g.Refuse(f.Method); e != nil {
				c.send(map[string]any{"type": "res", "id": f.ID, "ok": false, "error": e})
				continue
			}
		}
		payload, err := g.call(f.Method, f.Params)
		if err != nil {
			c.send(map[string]any{"type": "res", "id": f.ID, "ok": false, "error": map[string]any{"code": "INVALID_REQUEST", "message": err.Error()}})
			continue
		}
		res := map[string]any{"type": "res", "id": f.ID, "ok": true, "payload": payload}
		if g.HoldReply != nil {
			if release := g.HoldReply(f.Method); release != nil {
				go func() {
					<-release
					c.send(res)
				}()
				continue
			}
		}
		c.send(res)
	}
}

// checkConnect verifies the token and the device signature, as a gateway
// does (the v3 payload, the device id the key's SHA-256).
func (g *Gateway) checkConnect(raw json.RawMessage, nonce string) (code, msg string) {
	var p struct {
		Client struct{ ID, Mode, Platform, DeviceFamily string }
		Role   string
		Scopes []string
		Auth   struct{ Token string }
		Device struct {
			ID, PublicKey, Signature, Nonce string
			SignedAt                        int64
		}
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return "INVALID", err.Error()
	}
	if p.Auth.Token != g.Token {
		return "AUTH_TOKEN_MISMATCH", "gateway token mismatch"
	}
	pub, err := base64.RawURLEncoding.DecodeString(p.Device.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return "DEVICE_AUTH_INVALID", "bad public key"
	}
	sum := sha256.Sum256(pub)
	if hex.EncodeToString(sum[:]) != p.Device.ID {
		return "DEVICE_ID_MISMATCH", "device id is not the key's"
	}
	if p.Device.Nonce != nonce {
		return "DEVICE_AUTH_NONCE_MISMATCH", "nonce mismatch"
	}
	payload := strings.Join([]string{"v3", p.Device.ID, p.Client.ID, p.Client.Mode, p.Role, strings.Join(p.Scopes, ","),
		fmt.Sprint(p.Device.SignedAt), p.Auth.Token, nonce, strings.ToLower(p.Client.Platform), strings.ToLower(p.Client.DeviceFamily)}, "|")
	sig, err := base64.RawURLEncoding.DecodeString(p.Device.Signature)
	if err != nil || !ed25519.Verify(pub, []byte(payload), sig) {
		return "DEVICE_AUTH_SIGNATURE_INVALID", "device signature invalid"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Pairing && !g.paired[p.Device.ID] {
		return "PAIRING_REQUIRED", "pairing required"
	}
	return "", ""
}

func (g *Gateway) call(method string, raw json.RawMessage) (any, error) {
	var p map[string]any
	_ = json.Unmarshal(raw, &p)
	str := func(k string) string { s, _ := p[k].(string); return s }
	g.mu.Lock()
	defer g.mu.Unlock()
	switch method {
	case "sessions.subscribe":
		return map[string]any{"subscribed": true}, nil
	case "sessions.list":
		var rows []any
		for _, s := range g.sessions {
			rows = append(rows, map[string]any{"key": s.Key, "sessionId": s.ID, "agentId": s.Agent, "kind": s.Kind,
				"label": s.Label, "updatedAt": s.UpdatedAt, "hasActiveRun": s.Running, "isMain": strings.HasSuffix(s.Key, ":main")})
		}
		return map[string]any{"sessions": rows}, nil
	case "chat.history":
		s := g.session(str("sessionKey"))
		if s == nil {
			return nil, fmt.Errorf("unknown session")
		}
		limit, _ := p["limit"].(float64)
		offset, _ := p["offset"].(float64)
		end := len(s.Messages) - int(offset)
		if end < 0 {
			end = 0
		}
		start := end - int(limit)
		if limit == 0 || start < 0 {
			start = 0
		}
		return map[string]any{"messages": s.Messages[start:end], "hasMore": start > 0, "sessionId": s.ID}, nil
	case "chat.send":
		s := g.session(str("sessionKey"))
		if s == nil {
			return nil, fmt.Errorf("unknown session")
		}
		text := str("message")
		g.addMessage(s, map[string]any{"role": "user", "content": text})
		reply := "echo: " + text
		if g.Reply != nil {
			reply = g.Reply(text)
		}
		g.addMessage(s, map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": reply}}, "stopReason": "stop"})
		key := s.Key
		go func() {
			g.broadcast("sessions.changed", map[string]any{"sessionKey": key, "phase": "start"})
			g.broadcast("sessions.changed", map[string]any{"sessionKey": key, "phase": "end"})
		}()
		return map[string]any{"runId": "run-" + str("idempotencyKey"), "status": "started"}, nil
	case "chat.abort":
		if s := g.session(str("sessionKey")); s != nil {
			s.Running = false
			// The run ends, as a gateway announces it.
			key := s.Key
			go g.broadcast("sessions.changed", map[string]any{"sessionKey": key, "phase": "end"})
		}
		return map[string]any{"ok": true, "aborted": true}, nil
	case "sessions.create":
		g.mu.Unlock()
		s := g.AddSession(fmt.Sprintf("agent:%s:dashboard:%d", str("agentId"), time.Now().UnixNano()), str("agentId"), str("label"))
		g.mu.Lock()
		return map[string]any{"key": s.Key, "sessionId": s.ID}, nil
	case "exec.approval.list":
		var out []any
		for _, a := range g.pending {
			if a.Decision == "" {
				out = append(out, map[string]any{"id": a.ID, "request": map[string]any{"command": a.Command, "sessionKey": a.SessionKey}})
			}
		}
		return out, nil
	case "plugin.approval.list":
		return []any{}, nil
	case "exec.approval.resolve":
		for _, a := range g.pending {
			if a.ID == str("id") && a.Decision == "" {
				a.Decision = str("decision")
				a.onResolve(a.Decision)
				key := a.SessionKey
				go g.broadcast("sessions.changed", map[string]any{"sessionKey": key, "phase": "end"})
				go g.broadcast("exec.approval.resolved", map[string]any{"id": a.ID})
				return map[string]any{"ok": true}, nil
			}
		}
		return nil, fmt.Errorf("unknown or expired approval id")
	case "question.list":
		var out []any
		for _, q := range g.asks {
			if q.Answer != "" || q.Cancelled {
				continue
			}
			var opts []any
			for _, o := range q.Options {
				opts = append(opts, map[string]any{"label": o})
			}
			out = append(out, map[string]any{"id": q.ID, "sessionKey": q.SessionKey, "status": "pending",
				"questions": []any{map[string]any{"questionId": "q", "header": q.Header, "question": q.Text, "options": opts}}})
		}
		return map[string]any{"questions": out}, nil
	case "question.resolve":
		for _, q := range g.asks {
			if q.ID != str("id") {
				continue
			}
			if c, _ := p["cancel"].(bool); c {
				q.Cancelled = true
			} else {
				ans, _ := p["answers"].(map[string]any)
				m, _ := ans["answers"].(map[string]any)
				if v, _ := m["q"].([]any); len(v) > 0 {
					q.Answer, _ = v[0].(string)
				}
			}
			go g.broadcast("question.resolved", map[string]any{"id": q.ID})
			return map[string]any{"status": "answered"}, nil
		}
		return nil, fmt.Errorf("unknown question")
	}
	return nil, fmt.Errorf("unknown method %s", method)
}
