package openclaw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Protocol is the gateway protocol version this client speaks (OpenClaw's
// PROTOCOL_VERSION; v4 since 2026.8).
const Protocol = 4

// The client presents itself as a backend gateway client, an operator.
const (
	clientID   = "gateway-client"
	clientMode = "backend"
	role       = "operator"
)

// Scopes are what comebye asks for: read sessions and history, send and
// stop, and answer approvals and questions.
var Scopes = []string{"operator.read", "operator.write", "operator.approvals", "operator.questions"}

// Caps are the client capabilities comebye advertises.
var Caps = []string{"tool-events", "approvals", "exec-approvals", "plugin-approvals"}

// Error is an RPC error from the gateway.
type Error struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Details json.RawMessage `json:"details,omitempty"`
}

func (e *Error) Error() string {
	if e.Message == "" {
		return "openclaw: " + e.Code
	}
	return "openclaw: " + e.Code + ": " + e.Message
}

// DetailCode is error.details.code ("PAIRING_REQUIRED", "AUTH_TOKEN_MISMATCH", ...).
func (e *Error) DetailCode() string {
	var d struct {
		Code string `json:"code"`
	}
	json.Unmarshal(e.Details, &d)
	return d.Code
}

// RequestID is the pairing request a PAIRING_REQUIRED refusal names, if any.
func (e *Error) RequestID() string {
	var d struct {
		RequestID string `json:"requestId"`
	}
	json.Unmarshal(e.Details, &d)
	return d.RequestID
}

// ErrNotConnected is returned by Call while there is no live connection.
var ErrNotConnected = errors.New("openclaw: not connected to the gateway")

type frame struct {
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	OK      bool            `json:"ok,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *Error          `json:"error,omitempty"`
	Event   string          `json:"event,omitempty"`
	Seq     *int64          `json:"seq,omitempty"`
}

// Event is a gateway event.
type Event struct {
	Name    string
	Payload json.RawMessage
}

// Hello is the part of hello-ok comebye uses.
type Hello struct {
	Protocol int `json:"protocol"`
	Server   struct {
		Version string `json:"version"`
		ConnID  string `json:"connId"`
	} `json:"server"`
	Auth struct {
		Role   string   `json:"role"`
		Scopes []string `json:"scopes"`
	} `json:"auth"`
	Policy struct {
		TickIntervalMs int64 `json:"tickIntervalMs"`
	} `json:"policy"`
}

// Client is one gateway connection, kept up by Run.
type Client struct {
	URL      string
	Token    string // the gateway's shared token (gateway.auth.token)
	Identity *Identity
	Version  string // comebye's version, sent as client.version
	// PairRetry is how often to try again while the gateway waits for this
	// device to be approved (default 10s).
	PairRetry time.Duration

	// OnEvent gets every event, on the read goroutine: it must not block.
	OnEvent func(Event)
	// OnConnect runs after each successful handshake, on its own goroutine,
	// with a context that ends when the connection does.
	OnConnect func(ctx context.Context, h Hello)
	// OnState reports connection trouble for the app to show ("" when
	// connected).
	OnState func(problem string)

	next    atomic.Int64
	mu      sync.Mutex
	ws      *wsConn
	pending map[string]chan frame
	hello   *Hello
}

// Hello returns the live connection's hello, or nil.
func (c *Client) Hello() *Hello {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hello
}

// Call sends method with params and waits for its response payload.
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	ws := c.ws
	if ws == nil || c.hello == nil {
		c.mu.Unlock()
		return nil, ErrNotConnected
	}
	id := strconv.FormatInt(c.next.Add(1), 10)
	ch := make(chan frame, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	b, err := json.Marshal(frame{Type: "req", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	if err := ws.WriteText(b); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case f, ok := <-ch:
		if !ok {
			return nil, ErrNotConnected
		}
		if !f.OK {
			if f.Error == nil {
				return nil, &Error{Code: "UNKNOWN", Message: "request failed"}
			}
			return nil, f.Error
		}
		return f.Payload, nil
	}
}

// Run keeps a connection up until ctx ends, reconnecting with backoff.
func (c *Client) Run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		problem := describe(err)
		if c.OnState != nil {
			c.OnState(problem)
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		wait := backoff
		var oe *Error
		if errors.As(err, &oe) && (oe.DetailCode() == "PAIRING_REQUIRED" || oe.Code == "PAIRING_REQUIRED") {
			// Waiting for `openclaw devices approve`: retry steadily.
			wait = c.PairRetry
			if wait == 0 {
				wait = 10 * time.Second
			}
		} else if backoff < 2*time.Minute {
			backoff *= 2
		}
		log.Printf("openclaw %s: %s; retrying in %s", c.URL, problem, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// describe turns a connection error into a line for the app.
func describe(err error) string {
	var oe *Error
	if errors.As(err, &oe) {
		switch code := oe.DetailCode(); code {
		case "PAIRING_REQUIRED":
			if id := oe.RequestID(); id != "" {
				return "waiting for pairing approval: run `openclaw devices approve " + id + "` on the gateway host"
			}
			return "waiting for pairing approval: run `openclaw devices list` and `openclaw devices approve <id>` on the gateway host"
		case "AUTH_TOKEN_MISMATCH", "AUTH_TOKEN_MISSING":
			return "the gateway refused the token (" + code + ")"
		case "":
		default:
			return oe.Message + " (" + code + ")"
		}
		return oe.Error()
	}
	if err == nil {
		return "disconnected"
	}
	return err.Error()
}

// session runs one connection: handshake, then read until it fails.
func (c *Client) session(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	ws, err := dialWS(dctx, c.URL, nil)
	cancel()
	if err != nil {
		return err
	}
	defer ws.Close()
	stop := context.AfterFunc(ctx, func() { ws.conn.Close() })
	defer stop()

	// The gateway speaks first: connect.challenge with a nonce and its time.
	ws.conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	raw, err := ws.ReadMessage()
	if err != nil {
		return fmt.Errorf("waiting for the connect challenge: %w", err)
	}
	var ch frame
	if err := json.Unmarshal(raw, &ch); err != nil || ch.Type != "event" || ch.Event != "connect.challenge" {
		return fmt.Errorf("expected connect.challenge, got %.120s", raw)
	}
	var chal struct {
		Nonce string `json:"nonce"`
		Ts    int64  `json:"ts"`
	}
	if err := json.Unmarshal(ch.Payload, &chal); err != nil || chal.Nonce == "" {
		return errors.New("bad connect.challenge")
	}
	params := c.connectParams(chal.Nonce, chal.Ts)
	b, _ := json.Marshal(frame{Type: "req", ID: "connect", Method: "connect", Params: params})
	if err := ws.WriteText(b); err != nil {
		return err
	}
	var hello Hello
	for {
		raw, err := ws.ReadMessage()
		if err != nil {
			return fmt.Errorf("waiting for hello: %w", err)
		}
		var f frame
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		if f.Type != "res" || f.ID != "connect" {
			continue
		}
		if !f.OK {
			if f.Error != nil {
				return f.Error
			}
			return errors.New("connect refused")
		}
		if err := json.Unmarshal(f.Payload, &hello); err != nil {
			return fmt.Errorf("bad hello: %w", err)
		}
		break
	}
	// A tick arrives every tickIntervalMs; missing several means the
	// connection is dead even if TCP has not noticed.
	idle := 2 * time.Minute
	if t := hello.Policy.TickIntervalMs; t > 0 && time.Duration(t)*time.Millisecond*4 > idle {
		idle = time.Duration(t) * time.Millisecond * 4
	}
	c.mu.Lock()
	c.ws = ws
	c.hello = &hello
	c.pending = map[string]chan frame{}
	c.mu.Unlock()
	if c.OnState != nil {
		c.OnState("")
	}
	connCtx, connCancel := context.WithCancel(ctx)
	defer func() {
		connCancel()
		c.mu.Lock()
		c.ws, c.hello = nil, nil
		for _, ch := range c.pending {
			close(ch)
		}
		c.pending = nil
		c.mu.Unlock()
	}()
	if c.OnConnect != nil {
		go c.OnConnect(connCtx, hello)
	}
	for {
		ws.conn.SetReadDeadline(time.Now().Add(idle))
		raw, err := ws.ReadMessage()
		if err != nil {
			return err
		}
		var f frame
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		switch f.Type {
		case "res":
			c.mu.Lock()
			ch := c.pending[f.ID]
			c.mu.Unlock()
			if ch != nil {
				ch <- f
			}
		case "event":
			if c.OnEvent != nil {
				c.OnEvent(Event{Name: f.Event, Payload: f.Payload})
			}
		}
	}
}

func (c *Client) connectParams(nonce string, ts int64) map[string]any {
	platform := runtime.GOOS
	version := c.Version
	if version == "" {
		version = "dev"
	}
	p := map[string]any{
		"minProtocol": Protocol,
		"maxProtocol": Protocol,
		"client": map[string]any{
			"id":          clientID,
			"displayName": "comebye",
			"version":     version,
			"platform":    platform,
			"mode":        clientMode,
		},
		"role":   role,
		"scopes": Scopes,
		"caps":   Caps,
	}
	if c.Token != "" {
		p["auth"] = map[string]any{"token": c.Token}
	}
	if c.Identity != nil {
		payload := authPayload(c.Identity.DeviceID(), clientID, clientMode, role, Scopes, ts, c.Token, nonce, platform, "")
		p["device"] = map[string]any{
			"id":        c.Identity.DeviceID(),
			"publicKey": c.Identity.PublicKey(),
			"signature": c.Identity.Sign(payload),
			"signedAt":  ts,
			"nonce":     nonce,
		}
	}
	return p
}
