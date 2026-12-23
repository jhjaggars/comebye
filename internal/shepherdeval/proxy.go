package shepherdeval

// The one way out of the sandbox. A run has no network of its own (bwrap --unshare-net: not the host's loopback, not
// its other addresses, not its abstract sockets), so the model's API is reached through this: a CONNECT proxy outside
// the sandbox, on a unix socket in the run's root, that opens a connection to the model providers' hosts and to nothing
// else, and inside the sandbox a listener on its loopback that carries bytes to that socket.

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// modelHosts are the hosts a shepherd's own model needs, by claude or by pi's provider. The hosts that renew a sign-in
// (platform.claude.com, console.anthropic.com, auth.openai.com) are not among them: no run holds what renews one.
var modelHosts = map[string][]string{
	"claude":       {"api.anthropic.com"},
	"openai-codex": {"chatgpt.com"},
	"anthropic":    {"api.anthropic.com"},
	"openai":       {"api.openai.com"},
}

// AllowedHosts are the hosts a run of spec may reach: its own provider's, and extra (--allow-host).
func AllowedHosts(spec Spec, extra []string) ([]string, error) {
	provider := "claude"
	if spec.Kind == "pi" {
		var ok bool
		if provider, _, ok = strings.Cut(spec.Model, "/"); !ok {
			return nil, fmt.Errorf("a pi model is provider/model (openai-codex/gpt-6-luna), got %q", spec.Model)
		}
	}
	hosts := append(slices.Clone(modelHosts[provider]), extra...)
	if len(hosts) == 0 {
		return nil, fmt.Errorf("refusing to start: the hosts of provider %q are not known, so the run could not reach its model: name them with --allow-host HOST", provider)
	}
	return hosts, nil
}

// proxy serves CONNECT on a unix socket.
type proxy struct {
	l     net.Listener
	allow []string
	mu    sync.Mutex
	log   io.Writer
	dial  func(network, addr string) (net.Conn, error)
}

func startProxy(sock string, allow []string, log io.Writer) (*proxy, error) {
	l, err := net.Listen("unix", sock)
	if err != nil {
		return nil, fmt.Errorf("the sandbox's proxy: %w", err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	d := &net.Dialer{Timeout: 30 * time.Second}
	p := &proxy{l: l, allow: allow, log: log, dial: d.Dial}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	return p, nil
}

func (p *proxy) close() { _ = p.l.Close() }

func (p *proxy) note(what, target string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintf(p.log, "%s %s %s\n", time.Now().UTC().Format(time.RFC3339), what, target)
}

func (p *proxy) allowed(target string) bool {
	host, port, err := net.SplitHostPort(target)
	return err == nil && port == "443" && slices.Contains(p.allow, strings.ToLower(host))
}

func (p *proxy) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	if req.Method != http.MethodConnect || !p.allowed(req.Host) {
		p.note("refused", req.Method+" "+req.Host)
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	up, err := p.dial("tcp", req.Host)
	if err != nil {
		p.note("failed", req.Host+": "+err.Error())
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	defer up.Close()
	p.note("connected", req.Host)
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	pipe(c, br, up)
}

// pipe carries bytes both ways until either side ends. from is what to read of a (it may hold buffered bytes).
func pipe(a net.Conn, from io.Reader, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(b, from); done <- struct{}{} }()
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	<-done
}

// forward listens on the sandbox's loopback and carries each connection to the proxy's socket. It returns the
// address an agent's HTTPS_PROXY names.
func forward(sock string) (string, func(), error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("the sandbox's way to its proxy: %w", err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				up, err := net.Dial("unix", sock)
				if err != nil {
					return
				}
				defer up.Close()
				pipe(c, c, up)
			}()
		}
	}()
	return "http://" + l.Addr().String(), func() { _ = l.Close() }, nil
}
