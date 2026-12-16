package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
)

func TestParseKindArgs(t *testing.T) {
	got := parseKindArgs(hostList{"pi=--auto; claude=--model opus", "", "pi= --verbose ", "codex=--tools a,b"})
	want := map[string][]string{
		"pi":     {"--auto", "--verbose"},
		"claude": {"--model", "opus"},
		"codex":  {"--tools", "a,b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseKindArgs = %v, want %v", got, want)
	}
	if got := parseKindArgs(hostList{""}); len(got) != 0 {
		t.Fatalf("empty = %v", got)
	}
}

func TestWaitForHerdr(t *testing.T) {
	dir, err := os.MkdirTemp("", "waitforherdr")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "h.sock")
	client := herdr.NewClient(sock)
	fast := func(time.Duration) { time.Sleep(2 * time.Millisecond) }

	// No socket: herdr has not started yet — waitForHerdr keeps waiting
	// instead of exiting (the post-reboot crash loop).
	done := make(chan error, 1)
	go func() {
		waitForHerdr(client, sock, fast)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("returned while herdr's socket does not exist")
	case <-time.After(100 * time.Millisecond):
	}

	// A herdr appears on the socket: the wait ends.
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(line, &req)
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"type": "agent_list", "agents": []any{}}})
				c.Write(append(b, '\n'))
			}()
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not return once herdr answered")
	}
}

func TestDefaultSocketPath(t *testing.T) {
	for _, tc := range []struct {
		comebye, herdrEnv, want string
	}{
		{"", "", herdr.DefaultSocketPath},
		{"", "/run/herdr.sock", "/run/herdr.sock"},
		{"/srv/h.sock", "/run/herdr.sock", "/srv/h.sock"},
		{"~/h.sock", "", "~/h.sock"},
	} {
		t.Setenv("COMEBYE_SOCK", tc.comebye)
		t.Setenv("HERDRPHONE_SOCK", "")
		t.Setenv("HERDR_SOCKET_PATH", tc.herdrEnv)
		if got := defaultSocketPath(); got != tc.want {
			t.Errorf("COMEBYE_SOCK=%q HERDR_SOCKET_PATH=%q: got %q, want %q", tc.comebye, tc.herdrEnv, got, tc.want)
		}
	}
}

func TestReleaseFlagsAreRefusedWithoutAnAllowlist(t *testing.T) {
	for _, c := range []struct {
		name          string
		noAuth        bool
		repo, host    string
		up, sim       bool
		addr          string
		noLedger, hub bool
		wantErr       bool
	}{
		{"repo with allowlist", false, "/x", "", false, false, "127.0.0.1:8741", false, false, false},
		{"upgrade with allowlist", false, "", "", true, false, "127.0.0.1:8741", false, false, false},
		{"repo, no auth", true, "/x", "", false, false, "127.0.0.1:8741", false, false, true},
		{"upgrade, no auth", true, "", "", true, false, "127.0.0.1:8741", false, false, true},
		{"nothing, no auth", true, "", "", false, false, "127.0.0.1:8741", false, false, false},
		{"simulate, no auth, loopback (the browser tests)", true, "", "", false, true, "127.0.0.1:18741", false, false, false},
		{"simulate off loopback", false, "", "", false, true, "0.0.0.0:8741", false, false, true},
		{"simulate with repo", false, "/x", "", false, true, "127.0.0.1:8741", false, false, true},
		{"simulate with upgrade", false, "", "", true, true, "127.0.0.1:8741", false, false, true},
		{"upgrade, no ledger, no hub", false, "", "", true, false, "127.0.0.1:8741", true, false, true},
		{"upgrade, no ledger, with hub (a peer)", false, "", "", true, false, "127.0.0.1:8741", true, true, false},
		{"upgrade, with ledger, hub or standalone", false, "", "", true, false, "127.0.0.1:8741", false, false, false},
		{"release host on the hub", false, "", "lab", false, false, "127.0.0.1:8741", false, false, false},
		{"release host, no auth", true, "", "lab", false, false, "127.0.0.1:8741", false, false, true},
		{"release host and a local repo are ambiguous", false, "/x", "lab", false, false, "127.0.0.1:8741", false, false, true},
		{"release host on a peer (-hub)", false, "", "lab", false, false, "127.0.0.1:8741", false, true, true},
		{"release host with no ledger", false, "", "lab", false, false, "127.0.0.1:8741", true, false, true},
		{"release host with simulate", false, "", "lab", false, true, "127.0.0.1:8741", false, false, true},
		{"repo on a peer (the hub tags through it)", false, "/x", "", false, false, "127.0.0.1:8741", true, true, false},
		{"repo, no ledger, no hub", false, "/x", "", false, false, "127.0.0.1:8741", true, false, true},
	} {
		if err := releaseFlagError(c.noAuth, c.repo, c.host, c.up, c.sim, c.addr, c.noLedger, c.hub); (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, want error %v", c.name, err, c.wantErr)
		}
	}
}

func TestParseAutoTodo(t *testing.T) {
	ten, three := 10*time.Minute, 3*time.Minute
	for _, c := range []struct {
		spec     string
		blocked  time.Duration
		question time.Duration
		bad      bool
	}{
		{"blocked,question", ten, three, false},
		{"blocked", ten, 0, false},
		{"question", 0, three, false},
		{" Blocked , QUESTION ", ten, three, false},
		{"off", 0, 0, false},
		{"none", 0, 0, false},
		{"", 0, 0, false},
		{"blocked,sometimes", 0, 0, true},
	} {
		got, err := parseAutoTodo(c.spec, ten, three)
		if (err != nil) != c.bad || (err == nil && (got.Blocked != c.blocked || got.Question != c.question)) {
			t.Errorf("%q = %+v, %v", c.spec, got, err)
		}
	}
	if _, err := parseAutoTodo("question", ten, 0); err == nil {
		t.Error("a zero question delay is refused")
	}
}

func TestReleaseHostMustBeAKnownPeer(t *testing.T) {
	known := func(n string) bool { return n == "lab" }
	for host, wantErr := range map[string]bool{"lab": false, "labx": true, "desk": true, "Bad Name": true, "": true} {
		if err := releaseHostError(host, "desk", known); (err != nil) != wantErr {
			t.Errorf("%q: err = %v, want error %v", host, err, wantErr)
		}
	}
}

func TestReleaseDeployCmd(t *testing.T) {
	for _, c := range []struct {
		name, spec, repo, host string
		sim                    bool
		want                   []string
		err                    string
	}{
		{"unset", "", "", "", false, nil, ""},
		{"ok", "/opt/bump.sh --fast", "/r", "", false, []string{"/opt/bump.sh", "--fast"}, ""},
		{"relative program", "bump.sh", "/r", "", false, nil, "absolute"},
		{"no clone", "/opt/bump.sh", "", "", false, nil, "-release-repo"},
		{"hub that tags through a peer", "/opt/bump.sh", "", "lab", false, nil, "-release-repo"},
		{"both", "/opt/bump.sh", "/r", "lab", false, nil, "-release-host"},
		{"simulate", "/opt/bump.sh", "/r", "", true, nil, "simulate"},
	} {
		got, err := releaseDeployCmd(c.spec, c.repo, c.host, c.sim)
		if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) || strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%s: got %v, %v; want %v, %q", c.name, got, err, c.want, c.err)
		}
	}
}

func TestParseKinds(t *testing.T) {
	got := parseKinds("-allowed-kinds", hostList{"pi, Claude", "pi", " "})
	if strings.Join(got, ",") != "pi,claude" {
		t.Fatalf("parseKinds = %v", got)
	}
	if parseKinds("-allowed-kinds", nil) != nil || checkKind("-default-kind", "") != "" {
		t.Fatal("empty values are no kinds")
	}
}

func TestProvisionFlagError(t *testing.T) {
	for name, c := range map[string]struct {
		noAuth                 bool
		cfg, host, addr        string
		noLedger, hasHub, test bool
		bad                    string
	}{
		"nothing set":                      {addr: "127.0.0.1:8740"},
		"a provisioner peer":               {cfg: "/c", addr: "127.0.0.1:8740", noLedger: true, hasHub: true},
		"the hub's default":                {host: "lab", addr: "127.0.0.1:8740"},
		"both on one process":              {cfg: "/c", host: "lab", addr: "127.0.0.1:8740", noLedger: true, hasHub: true, bad: "ambiguous"},
		"open provisioner":                 {noAuth: true, cfg: "/c", addr: "127.0.0.1:8740", noLedger: true, hasHub: true, bad: "-ts-allow-login"},
		"open hub":                         {noAuth: true, host: "lab", addr: "127.0.0.1:8740", bad: "-ts-allow-login"},
		"open, in the browser tests":       {noAuth: true, cfg: "/c", addr: "127.0.0.1:8740", noLedger: true, hasHub: true, test: true},
		"open on a public address, a test": {noAuth: true, cfg: "/c", addr: "0.0.0.0:8740", noLedger: true, hasHub: true, test: true, bad: "-ts-allow-login"},
		"default on a peer":                {host: "lab", addr: "127.0.0.1:8740", noLedger: true, hasHub: true, bad: "hub"},
		"provisioner that keeps a ledger":  {cfg: "/c", addr: "127.0.0.1:8740", bad: "-ledger=false"},
		"provisioner with no hub":          {cfg: "/c", addr: "127.0.0.1:8740", noLedger: true, bad: "-hub"},
	} {
		err := provisionFlagError(c.noAuth, c.cfg, c.host, c.addr, c.noLedger, c.hasHub, c.test)
		switch {
		case c.bad == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.bad != "" && (err == nil || !strings.Contains(err.Error(), c.bad)):
			t.Errorf("%s: %v, want %q", name, err, c.bad)
		}
	}
	has := func(n string) bool { return n == "lab" }
	if provisionHostError("lab", "desk", has) != nil || provisionHostError("nobody", "desk", has) == nil || provisionHostError("desk", "desk", func(string) bool { return true }) == nil {
		t.Error("-provision-host must be a known peer other than this host")
	}
}

func TestHubOnlyFlagRules(t *testing.T) {
	for _, c := range []struct {
		hasHub, ledger bool
		ok             bool
	}{
		{false, true, true},   // a hub with no herdr
		{true, false, true},   // a peer with no herdr: the provisioner pod
		{true, true, false},   // a peer keeps no ledger
		{false, false, false}, // a hub-only hub is its ledger
	} {
		if err := hubOnlyError(c.hasHub, c.ledger); (err == nil) != c.ok {
			t.Errorf("hasHub=%v ledger=%v: %v", c.hasHub, c.ledger, err)
		}
	}
	// the pod's flags pass the provisioner rule too
	if err := provisionFlagError(false, "/etc/config", "", ":8741", true, true, false); err != nil {
		t.Error(err)
	}
}

// -test-mode does more than poll faster (passkeys.go, approvals.go, the
// loops' clocks): its help must not claim nothing else changes.
func TestTestModeHelpNamesWhatItLoosens(t *testing.T) {
	if strings.Contains(testModeHelp, "nothing else changes") {
		t.Errorf("-test-mode help still says nothing else changes: %q", testModeHelp)
	}
	for _, want := range []string{"localhost", "passkey", "test approval", "never on a real hub"} {
		if !strings.Contains(testModeHelp, want) {
			t.Errorf("-test-mode help does not mention %q: %q", want, testModeHelp)
		}
	}
}

// The retired flags still parse, so a host whose unit sets them starts, and
// each logs one line however often it is given.
func TestRetiredFlagsParseAndLogOnce(t *testing.T) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addr := fs.String("addr", "", "")
	var logged []string
	defineRetiredFlags(fs, func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })
	err := fs.Parse([]string{"-digest-every", "15m", "-park-retention=336h", "-addr", "127.0.0.1:1", "-digest-every=1m"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if *addr != "127.0.0.1:1" || fs.NArg() != 0 {
		t.Fatalf("the flags after a retired one were not read: addr=%q args=%q", *addr, fs.Args())
	}
	if len(logged) != 2 || !strings.HasPrefix(logged[0], "-digest-every is ignored") || !strings.HasPrefix(logged[1], "-park-retention is ignored") {
		t.Fatalf("want one line per retired flag, got %q", logged)
	}
}
