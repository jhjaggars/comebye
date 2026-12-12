package codexlimits

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

// The app-server exchange: initialize, initialized, account/rateLimits/read;
// then stdin is closed, and the server's account/rateLimits/updated
// notifications are merged until it exits. Messages are JSON-RPC 2.0, one
// per line, without the "jsonrpc" member (the app-server leaves it out and
// does not need it).

// Result is what one exchange read.
type Result struct {
	Snapshot  RateLimitSnapshot
	AccountID string
	Updates   int // account/rateLimits/updated notifications merged
}

// maxLine bounds one message from the app-server.
const maxLine = 4 << 20

type rpcMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// rateLimitsResponse is the protocol's GetAccountRateLimitsResponse, the
// fields this reader uses.
type rateLimitsResponse struct {
	RateLimits *RateLimitSnapshot `json:"rateLimits"`
	AccountID  *string            `json:"accountId"`
}

type rateLimitsUpdated struct {
	RateLimits *RateLimitSnapshot `json:"rateLimits"`
}

// UpdateGrace is how long, after the read's answer, the exchange waits for
// the server to exit, merging the updates it sends meanwhile.
var UpdateGrace = 2 * time.Second

const (
	idInitialize = 1
	idRateLimits = 2
)

// Exchange runs cmd (a `codex app-server`) and reads the account's rate
// limits from it. cmd's stdin and stdout must be unset; Exchange starts it
// and waits for it.
func Exchange(ctx context.Context, cmd *exec.Cmd) (Result, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	res, xerr := exchange(ctx, stdin, stdout)
	_ = stdin.Close()
	// Answered or not, the server is done with: one that has not exited
	// after the grace is stopped.
	_ = cmd.Process.Kill()
	werr := cmd.Wait()
	if xerr != nil {
		if ctx.Err() != nil {
			return Result{}, fmt.Errorf("no answer in time: %w", ctx.Err())
		}
		return Result{}, xerr
	}
	_ = werr // the answer was read; how the server exited after is not ours
	return res, nil
}

func exchange(ctx context.Context, w io.WriteCloser, r io.Reader) (Result, error) {
	send := func(m map[string]any) error {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		_, err = w.Write(append(b, '\n'))
		return err
	}
	if err := send(map[string]any{"id": idInitialize, "method": "initialize", "params": map[string]any{
		"clientInfo":   map[string]any{"name": "comebye", "title": "comebye", "version": "1"},
		"capabilities": nil,
	}}); err != nil {
		return Result{}, err
	}

	lines := make(chan []byte)
	readErr := make(chan error, 1)
	done := make(chan struct{})
	defer close(done)
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), maxLine)
		for sc.Scan() {
			b := append([]byte(nil), sc.Bytes()...)
			select {
			case lines <- b:
			case <-done:
				return
			}
		}
		err := sc.Err()
		if err == nil {
			err = io.EOF
		}
		readErr <- err
	}()

	var res Result
	got := false
	var grace <-chan time.Time // after the answer: how long updates are waited for
	for {
		var line []byte
		select {
		case <-ctx.Done():
			if got {
				return res, nil
			}
			return Result{}, ctx.Err()
		case <-grace:
			return res, nil
		case err := <-readErr:
			if got {
				return res, nil
			}
			if errors.Is(err, io.EOF) {
				return Result{}, errors.New("codex app-server exited before it answered")
			}
			return Result{}, err
		case line = <-lines:
		}
		var m rpcMessage
		if json.Unmarshal(line, &m) != nil {
			continue // not a message (a stray log line)
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			// A request of the server's: this client offers nothing.
			_ = send(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "not supported"}})
		case m.Method == "account/rateLimits/updated":
			if !got {
				continue // the read's answer is the base; an earlier update is older
			}
			var u rateLimitsUpdated
			if json.Unmarshal(m.Params, &u) == nil && u.RateLimits != nil {
				res.Snapshot = res.Snapshot.Merge(*u.RateLimits)
				res.Updates++
			}
		case m.Method != "":
			// Another notification.
		case idIs(m.ID, idInitialize):
			if m.Error != nil {
				return Result{}, fmt.Errorf("initialize: %s", oneLine(m.Error.Message))
			}
			if err := send(map[string]any{"method": "initialized"}); err != nil {
				return Result{}, err
			}
			if err := send(map[string]any{"id": idRateLimits, "method": "account/rateLimits/read"}); err != nil {
				return Result{}, err
			}
		case idIs(m.ID, idRateLimits):
			if m.Error != nil {
				return Result{}, fmt.Errorf("account/rateLimits/read: %s (%d)", oneLine(m.Error.Message), m.Error.Code)
			}
			var rr rateLimitsResponse
			if err := json.Unmarshal(m.Result, &rr); err != nil {
				return Result{}, fmt.Errorf("account/rateLimits/read: %v", err)
			}
			if rr.RateLimits == nil {
				return Result{}, errors.New("account/rateLimits/read: no rateLimits")
			}
			res.Snapshot = *rr.RateLimits
			if rr.AccountID != nil {
				res.AccountID = strings.TrimSpace(*rr.AccountID)
			}
			got = true
			grace = time.After(UpdateGrace)
			// Done asking: closing stdin ends the server, and what it sends
			// until then (an update) is merged.
			_ = w.Close()
		}
	}
}

func idIs(raw json.RawMessage, id int) bool {
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return false
	}
	v, err := n.Int64()
	return err == nil && v == int64(id)
}

// oneLine is an error message cut to one short line.
func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if usage.HasEmail(s) {
		return "(a message naming an account, left out)"
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
