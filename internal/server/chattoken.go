package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jhjaggars/comebye/internal/pages"
	"io/fs"
	"net/http"
	"os"
	"sync"
	"time"
)

// A chat helper's own credential.
//
// A claude chat helper is started with a token of its own (ChatTokenEnv, in
// the env of its --settings), which the comebye CLI sends instead of the
// host's agent token. The host that started it keeps what the token is for:
// one Page and the helper's pane. A request with it is that helper's, bound
// to that Page, whatever pane it names or leaves out: the hub's limits on a
// chat helper (the policy table's chat reach) do not depend on the helper sending its pane id.
// A peer forwarding such a request to the hub names the Page
// (HeaderChatPage), and the hub holds the request to it too.
//
// Only the token's SHA-256 is stored (chat-tokens.json, mode 0600), so the
// file does not hand out the credentials it lists.

// ChatTokenEnv is the variable a chat helper's token is in; the CLI sends it
// in place of the agent token file.
const ChatTokenEnv = "COMEBYE_CHAT_TOKEN"

// HeaderChatPage is the Page a forwarded request's chat helper is bound to,
// set by the peer that holds its token.
const HeaderChatPage = "X-Comebye-Chat-Page"

// maxChatTokens bounds chat-tokens.json; the oldest go first.
const maxChatTokens = 500

// chatGrant is what one chat token is for.
type chatGrant struct {
	Page string    `json:"page"`
	Pane string    `json:"pane"`
	At   time.Time `json:"at"`
}

// chatTokens keeps this host's chat tokens: SHA-256 (hex) -> grant. A nil
// store issues none and knows none.
type chatTokens struct {
	mu   sync.Mutex
	path string // "" keeps them in memory only
	data map[string]chatGrant
}

func openChatTokens(path string) (*chatTokens, error) {
	t := &chatTokens{path: path, data: map[string]chatGrant{}}
	if path == "" {
		return t, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &t.data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if t.data == nil {
		t.data = map[string]chatGrant{}
	}
	return t, nil
}

func chatTokenKey(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// mint issues a token for the helper in pane, bound to page.
func (t *chatTokens) mint(page, pane string) (string, error) {
	if t == nil {
		return "", errors.New("this host keeps no chat tokens")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	t.mu.Lock()
	defer t.mu.Unlock()
	for len(t.data) >= maxChatTokens {
		oldest, at := "", time.Time{}
		for k, v := range t.data {
			if oldest == "" || v.At.Before(at) {
				oldest, at = k, v.At
			}
		}
		delete(t.data, oldest)
	}
	t.data[chatTokenKey(tok)] = chatGrant{Page: page, Pane: pane, At: time.Now().UTC()}
	if err := t.saveLocked(); err != nil {
		delete(t.data, chatTokenKey(tok))
		return "", err
	}
	return tok, nil
}

// rebind moves tok to pane (herdr started the helper in another pane than
// the one asked for).
func (t *chatTokens) rebind(tok, pane string) {
	if t == nil || tok == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	k := chatTokenKey(tok)
	if g, ok := t.data[k]; ok && g.Pane != pane {
		g.Pane = pane
		t.data[k] = g
		_ = t.saveLocked()
	}
}

// movePane moves the tokens of the helper in pane from to pane to (a parked
// helper resumed in a new pane with the arguments it started with).
func (t *chatTokens) movePane(from, to string) {
	if t == nil || from == "" || to == "" || from == to {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	moved := false
	for k, g := range t.data {
		if g.Pane == from {
			g.Pane = to
			t.data[k] = g
			moved = true
		}
	}
	if moved {
		_ = t.saveLocked()
	}
}

// lookup returns what tok is for.
func (t *chatTokens) lookup(tok string) (chatGrant, bool) {
	if t == nil || tok == "" {
		return chatGrant{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	g, ok := t.data[chatTokenKey(tok)]
	return g, ok
}

// dropPane revokes the tokens of the helper in pane (it was removed).
func (t *chatTokens) dropPane(pane string) {
	if t == nil || pane == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(t.data)
	for k, g := range t.data {
		if g.Pane == pane {
			delete(t.data, k)
		}
	}
	if len(t.data) != n {
		_ = t.saveLocked()
	}
}

func (t *chatTokens) saveLocked() error {
	if t.path == "" {
		return nil
	}
	return writeFileAtomic(t.path, t.data)
}

// chatPageOf is the Page a forwarded request's helper is bound to, or ""
// when the peer names none. A value that is not a Page id binds the request
// to no Page at all: it keeps only the chat routes that name none.
func chatPageOf(r *http.Request) string {
	v := r.Header.Get(HeaderChatPage)
	if v == "" {
		return ""
	}
	if !pages.PageIDRE.MatchString(v) {
		return chatNoPage
	}
	return v
}

// chatNoPage binds a chat caller to no Page.
const chatNoPage = "-"
