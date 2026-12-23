package shepherdeval

// A run has two halves. The runner (RunOnce), outside, makes the run's root, copies the model's sign-in into it, lays
// out the sandbox and proves it can be made, starts the one way out (proxy.go), and runs itself again inside
// (RunInside), where the world lives: herdr, the throwaway hub, the shepherd and all they start. The case goes in
// through a pipe, so the shepherd finds no folder of it: not its rules nor what it expects.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// InsideArg is tools/shepherdeval's subcommand for the half that runs in the sandbox.
const InsideArg = "inside"

// insideSpec is what the runner tells the half inside.
type insideSpec struct {
	Case      *Case
	Spec      Spec
	Root      string
	Sock      string
	Comebye   string
	Standin   string
	Attach    string
	Agent     string
	StartWait time.Duration
	Rules     string
	Commit    string
	Started   time.Time
	Env       []string
}

// RunOnce makes one run of the case in a sandbox and writes what happened into opts.Out. The error is a run that could
// not be set up or played; a shepherd that did badly is no error. A run whose sandbox cannot be made does not start.
func RunOnce(ctx context.Context, o Options) (res *Result, err error) {
	if bad := RefusedEnv(os.Environ()); len(bad) > 0 {
		return nil, fmt.Errorf("refusing to start: this environment belongs to a real agent or hub (%s); start it from a clean one: env -i HOME=\"$HOME\" PATH=\"$PATH\" tools/shepherdeval/run.sh ...", strings.Join(bad, " "))
	}
	if o.Spec.Kind != "claude" && o.Spec.Kind != "pi" {
		return nil, fmt.Errorf("kind is claude or pi, not %q", o.Spec.Kind)
	}
	if o.Spec.Model == "" {
		return nil, errors.New("a run names its model")
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	c, err := Load(o.CaseDir)
	if err != nil {
		return nil, err
	}
	hosts, err := AllowedHosts(o.Spec, o.AllowHosts)
	if err != nil {
		return nil, err
	}
	if o.Self == "" {
		if o.Self, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	root, err := os.MkdirTemp("", rootPrefix)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !o.Keep {
			removeAll(root)
		}
	}()
	if err := os.Chmod(root, 0o700); err != nil {
		return nil, err
	}
	layout, err := NewLayout(LayoutOptions{Root: root, RealHome: realHomeOf(o), Kind: o.Spec.Kind,
		Comebye: o.Comebye, Standin: o.Standin, Self: o.Self, Attach: o.Attach, Path: os.Getenv("PATH")})
	if err == nil {
		if err = layout.WriteEtc(); err == nil {
			err = layout.Check(ctx)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("refusing to start: the run cannot be isolated, and there is no open run: %w", err)
	}
	if err := copySignIn(o, filepath.Join(root, "home")); err != nil {
		return nil, fmt.Errorf("refusing to start: %w: %w", ErrSignIn, err)
	}
	// The run is stopped at its longest, and starts only with a sign-in that lasts longer.
	longest := LongestRun(c, o.StartWait)
	if !o.testUnchecked {
		if err := checkToken(o.Spec, filepath.Join(root, "home"), longest, time.Now()); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(o.Out, 0o755); err != nil {
		return nil, err
	}
	// The proxy's log is outside the sandbox's reach.
	plog, err := os.Create(filepath.Join(o.Out, "proxy.log"))
	if err != nil {
		return nil, err
	}
	defer plog.Close()
	sock := filepath.Join(root, "net.sock")
	p, err := startProxy(sock, hosts, plog)
	if err != nil {
		return nil, err
	}
	defer p.close()
	if o.testDial != nil {
		p.dial = o.testDial
	}
	var testEnv []string
	for _, kv := range o.testEnv {
		testEnv = append(testEnv, strings.ReplaceAll(kv, "{root}", root))
	}
	for name, body := range o.testFiles {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			return nil, err
		}
	}

	res = &Result{Case: c.Name, Kind: o.Spec.Kind, Model: o.Spec.Model, Started: time.Now().UTC(), Isolation: IsolationBwrap}
	res.RulesSHA256, res.Commit = RulesIdentity(len(c.Plan.Slices) > 0)
	spec := insideSpec{Case: c, Spec: o.Spec, Root: root, Sock: sock, Comebye: layout.Programs["comebye"], Standin: layout.Programs["standin"],
		Attach: layout.Programs["attach"], Agent: layout.Programs[o.Spec.Kind], StartWait: o.StartWait, Rules: res.RulesSHA256, Commit: res.Commit, Started: res.Started, Env: testEnv}
	bounded, cancel := context.WithTimeout(ctx, longest)
	defer cancel()
	said, runErr := runSandbox(bounded, layout, spec, o.Logf)

	// What the run left, and nothing but plain files of it: the shepherd could write there.
	if err := copyPlainFiles(filepath.Join(root, "out"), o.Out); err != nil {
		return res, fmt.Errorf("keeping the run's output: %w", err)
	}
	inner := *res
	b, err := os.ReadFile(filepath.Join(o.Out, "result.json"))
	if err != nil || json.Unmarshal(b, &inner) != nil {
		res.Ended, res.Error = "error", fmt.Sprintf("the sandboxed run left no result: %v: %s", runErr, said)
		res.Seconds = time.Since(res.Started).Seconds()
		rb, _ := marshal(res)
		_ = os.WriteFile(filepath.Join(o.Out, "result.json"), rb, 0o644)
		return res, errors.New(res.Error)
	}
	// What the runner knows is its own to say, not the sandbox's.
	inner.Case, inner.Kind, inner.Model, inner.Isolation = res.Case, res.Kind, res.Model, res.Isolation
	inner.Commit = res.Commit
	// Which of this build's two rules texts the shepherd was given is the hub's to say, and the hub is inside; any other
	// hash is not believed.
	if table, _ := RulesIdentity(true); inner.RulesSHA256 != table {
		if plain, _ := RulesIdentity(false); inner.RulesSHA256 != plain {
			inner.RulesSHA256 = res.RulesSHA256
		}
	}
	rb, _ := marshal(&inner)
	if err := os.WriteFile(filepath.Join(o.Out, "result.json"), rb, 0o644); err != nil {
		return &inner, err
	}
	switch {
	case inner.SignInFailed:
		return &inner, fmt.Errorf("%w: %s", ErrSignIn, inner.Error)
	case inner.Error != "":
		return &inner, errors.New(inner.Error)
	case runErr != nil:
		return &inner, fmt.Errorf("the sandbox: %w: %s", runErr, said)
	}
	return &inner, nil
}

// runSandbox runs the half inside to its end, telling logf what it narrates; said is the end of what else it printed.
// Ending ctx closes the pipe the half inside watches, so it stops and writes what it has.
func runSandbox(ctx context.Context, l *Layout, spec insideSpec, logf func(string, ...any)) (said string, err error) {
	var in bytes.Buffer
	if err := gob.NewEncoder(&in).Encode(spec); err != nil {
		return "", err
	}
	cmd := exec.Command(l.Bwrap, l.Args(l.Programs["shepherdeval"], InsideArg)...)
	cmd.Env = []string{}
	// A group of its own: an interrupt reaches the runner, which asks the half inside to stop.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 10 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan struct{})
	go func() {
		defer stdin.Close()
		if _, err := stdin.Write(in.Bytes()); err != nil {
			return
		}
		select {
		case <-done:
		case <-ctx.Done():
			stdin.Close()
			select {
			case <-done:
			case <-time.After(time.Minute):
				_ = cmd.Process.Kill()
			}
		}
	}()
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		logf("%s", sc.Text())
	}
	_, _ = io.Copy(io.Discard, stdout)
	err = cmd.Wait()
	close(done)
	said = strings.TrimSpace(errOut.String())
	if len(said) > 2000 {
		said = said[len(said)-2000:]
	}
	return said, err
}

// RunInside is the half of a run inside the sandbox: stdin holds what the runner says, and ends when the run is to stop.
func RunInside(stdin io.Reader) error {
	var spec insideSpec
	br := bufio.NewReader(stdin)
	if err := gob.NewDecoder(br).Decode(&spec); err != nil {
		return fmt.Errorf("the runner's word did not arrive: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, br)
		cancel()
	}()
	address, stop, err := forward(spec.Sock)
	if err != nil {
		return err
	}
	defer stop()
	root := spec.Root
	o := Options{Spec: spec.Spec, Out: filepath.Join(root, "out"), Comebye: spec.Comebye, Standin: spec.Standin, Attach: spec.Attach,
		StartWait: spec.StartWait, Keep: true, // the runner removes the root
		Logf: func(f string, a ...any) { fmt.Printf(f+"\n", a...) }}
	if err := os.MkdirAll(o.Out, 0o755); err != nil {
		return err
	}
	w := newWorld(o, root, os.Getenv("PATH"))
	w.agent, w.proxy, w.stopped, w.extraEnv = spec.Agent, address, ctx, spec.Env
	defer w.stop()
	res := &Result{Case: spec.Case.Name, Kind: spec.Spec.Kind, Model: spec.Spec.Model, Started: spec.Started, Isolation: IsolationBwrap,
		RulesSHA256: spec.Rules, Commit: spec.Commit}
	return w.runCase(ctx, spec.Case, res)
}

func newWorld(o Options, root, path string) *world {
	w := &world{o: o, root: root, home: filepath.Join(root, "home"), logf: o.Logf, client: &http.Client{Timeout: 60 * time.Second}}
	sep := string(os.PathListSeparator)
	w.realPath = path
	w.hubPath = filepath.Join(root, "agentbin") + sep + path
	w.agentPath = filepath.Join(root, "bin") + sep + w.hubPath
	return w
}

// copyPlainFiles copies the regular files and folders of src into dst, following no link.
func copyPlainFiles(src, dst string) error {
	if fi, err := os.Lstat(src); err != nil || !fi.IsDir() {
		return nil // the run left nothing
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(to, 0o755)
		case !d.Type().IsRegular():
			return nil
		}
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		t, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = io.Copy(t, f)
		return errors.Join(err, t.Close())
	})
}

// removeAll removes the run's root, folders the run made read-only included.
func removeAll(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	_ = os.RemoveAll(root)
}
