package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// `comebye attach`: the user takes a streamed agent over in their own
// terminal, in claude's normal interface, and hands it back by quitting
// (docs/agents.md, "Taking over from a terminal"). It works on the host the
// agent runs on, with the holder itself, so it works while comebye is down
// too. The hub is asked only who else there is: the agent of a name this host
// does not hold, and whether the herdr pane it runs in is an agent's.

type attachOpts struct{ now, yes, here bool }

func (o *attachOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.now, "now", false, "interrupt its turn instead of waiting for it to end")
	fs.BoolVar(&o.yes, "yes", false, "do not ask when a background task of the agent will be stopped")
	fs.BoolVar(&o.here, "here", false, "only an agent of this host, never on to another (what the ssh hop to the agent's host passes)")
}

var attachSpec = &cmdSpec{
	name:    "attach",
	flags:   func(fs *flag.FlagSet) { new(attachOpts).bind(fs) },
	summary: "take a streamed agent over in this terminal, wherever it runs (over ssh, from another host): waits for its turn to end, opens claude on the same session, and hands it back when you quit (the user's alone). Without AGENT, at a terminal, lists them to pick from",
	args:    "[AGENT]",
	examples: []string{
		`comebye attach fix-login`,
		`comebye attach fix-login --now`,
		`comebye attach`,
	},
}

// callerAgents are the agents this process was started for (tests replace it).
var callerAgents = func() []string { return holder.AgentsAbove("/proc", os.Getpid()) }

// refuseAgent refuses what (a command) to an agent: one a holder runs, one in
// a herdr pane (the user's own shell may be in a pane too, one that runs no
// agent, so the hub is asked), a chat helper.
func refuseAgent(e *Env, what, instead string) error {
	refuse := func(who string) error {
		return fmt.Errorf("%s is the user's alone, and this runs from an agent (%s): %s", what, who, instead)
	}
	ids := append([]string{AgentID(e)}, callerAgents()...)
	if e.Getenv(chatTokenEnv) != "" {
		return refuse("a chat helper")
	}
	for _, id := range ids {
		if holder.ValidID(id) {
			return refuse(id)
		}
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		c, err := newClient(e)
		if err != nil {
			return err
		}
		r, err := c.getAgents()
		if err != nil {
			return fmt.Errorf("%s is the user's alone, and whether herdr pane %s runs an agent cannot be told: %v", what, id, err)
		}
		for _, a := range r.Agents {
			if a.PaneID == id && (a.Host == "" || a.Host == localHost(r)) {
				return refuse(id)
			}
		}
	}
	return nil
}

func localHost(r *agentsResp) string {
	for _, h := range r.Hosts {
		if h.Local {
			return h.Name
		}
	}
	return ""
}

// heldAgent is the streamed agent of this host that name names (its name,
// its id, or HOST/ID).
func heldAgent(e *Env, name string) (dir string, s holder.Spec, err error) {
	dir = holder.DefaultDir(e.Getenv)
	_, id, qualified := strings.Cut(name, "/")
	if !qualified {
		id = name
	}
	ids, _ := holder.IDs(dir)
	for _, x := range ids {
		sp, rerr := holder.ReadSpec(dir, x)
		if rerr != nil || sp.State != holder.StateRun || sp.Labels[held.LabelDriver] != claude.DriverLabel {
			continue
		}
		if x == id || sp.Labels[held.LabelName] == name {
			return dir, sp, nil
		}
	}
	// Not here: the hub may know where.
	if c, cerr := newClient(e); cerr == nil {
		if t, terr := c.resolve(name); terr == nil && t.Live != nil {
			switch r, _ := c.getAgents(); {
			case !t.Live.streamed():
				return dir, s, fmt.Errorf("%s runs in a herdr pane, not over the stream: open it in herdr", plainLine(t.label()))
			case r != nil && t.Host != localHost(r):
				ra := &remoteAgent{label: plainLine(t.label()), host: t.Host, id: t.Pane}
				for _, h := range r.Hosts {
					ra.peer = ra.peer || h.Name == t.Host && !h.Local
				}
				return dir, s, ra
			}
		}
	}
	return dir, s, fmt.Errorf("no streamed agent %q runs on this host (`comebye agents` lists the agents)", name)
}

// ownPath is this comebye as a plain ssh command can run it: by its path, for
// ~/.local/bin is often not on the PATH of one (docs/agents.md).
func ownPath() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return ".local/bin/comebye"
}

func cmdAttach(e *Env, args []string) error {
	var o attachOpts
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, attachSpec, fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 || len(pos) == 0 && (o.here || !termCheck(e)) {
		return usageErr("want one AGENT")
	}
	if err := refuseAgent(e, "taking an agent over", "send it a message instead (comebye prompt)"); err != nil {
		return err
	}
	if !termCheck(e) {
		return fmt.Errorf("attach needs a terminal (over ssh: ssh -t HOST %s attach AGENT)", ownPath())
	}
	if len(pos) == 0 {
		id, err := pickAgent(e, "attach")
		if err != nil {
			return err
		}
		pos = []string{id}
	}
	dir, s, err := heldAgent(e, pos[0])
	var ra *remoteAgent
	if errors.As(err, &ra) && !o.here {
		var fl []string
		if o.now {
			fl = append(fl, "--now")
		}
		if o.yes {
			fl = append(fl, "--yes")
		}
		return hop(e, ra, "attach", fl)
	}
	if err != nil {
		return err
	}
	in, out := e.Stdin.(*os.File), e.Stdout.(*os.File)
	name := firstNonEmpty(s.Labels[held.LabelName], s.ID)

	term, err := holder.LockTerm(dir, s.ID)
	if errors.Is(err, holder.ErrTaken) {
		return fmt.Errorf("%s is already taken over in another terminal: quit claude there first", name)
	}
	if err != nil {
		return err
	}
	released := false
	release := func() {
		if !released {
			released = true
			term.Release()
		}
	}
	defer release()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	env, program, err := held.Take{Dir: dir, ID: s.ID, Now: o.now,
		OnWait: func(note string) {
			switch {
			case o.now:
				fmt.Fprintf(out, "Interrupting %s…\n", name)
			case strings.HasPrefix(note, "asks"):
				fmt.Fprintf(out, "%s %s: answer it in the app, and I take over when its turn ends. (Ctrl+C gives up; --now interrupts it.)\n", name, note)
			default:
				fmt.Fprintf(out, "%s is working: waiting for its turn to end. (Ctrl+C gives up; --now interrupts it.)\n", name)
			}
		},
		OK: func(tasks []agent.BackgroundTask) bool {
			fmt.Fprintf(out, "%s has background work running, and it does not survive a take-over: claude stops it, and you or the agent must start it again.\n", name)
			for _, t := range tasks {
				fmt.Fprintf(out, "  - %s: %s\n", t.Kind, plainText(t.Label))
			}
			return o.yes || confirm(in, out, "Take over and stop it?")
		}}.Do(ctx)
	switch {
	case errors.Is(err, held.ErrDeclined), errors.Is(err, context.Canceled):
		fmt.Fprintf(out, "Not taken over: %s goes on as it was.\n", name)
		return nil
	case errors.Is(err, holder.ErrUnsupported):
		return fmt.Errorf("%s was started by an older comebye, whose holder cannot hand it over: it can be taken over once its host has restarted", name)
	case err != nil:
		return fmt.Errorf("taking %s over: %v", name, err)
	}
	stop()

	// From here the agent is this terminal's until release.
	runErr := runInTerminal(dir, s.ID, program, env, in, out, term)
	release()
	if runErr != nil {
		fmt.Fprintf(e.Stderr, "comebye attach: %v\n", runErr)
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		c, err := holder.Dial(dir, s.ID, time.Second)
		if err != nil {
			continue
		}
		st := c.Status()
		c.Close()
		if st != nil && st.State == "running" {
			fmt.Fprintf(out, "Handed back: comebye runs %s again, on the session you left.\n", name)
			return nil
		}
	}
	return fmt.Errorf("%s did not come back yet: see %s/%s.log on this host", name, dir, s.ID)
}

// runInTerminal runs id's claude in this terminal until it is quit. program,
// when set, is the newer copy its holder moves it to at the hand-back.
func runInTerminal(dir, id, program string, env []string, in, out *os.File, term *holder.Term) error {
	s, err := holder.ReadSpec(dir, id)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if program != "" {
		fmt.Fprintf(out, "Opening Claude Code %s, which %s runs from the hand-back on. Should the session not resume on it, comebye goes back to the copy it had, on the same session.\n",
			filepath.Base(filepath.Dir(program)), firstNonEmpty(s.Labels[held.LabelName], s.ID))
	}
	argv, err := claude.TerminalArgv(s, program, shellWords(exe, "claude", "session", "--holders", dir, id))
	if err != nil {
		return err
	}
	// The keys that stop a program go to claude, which reads them itself.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	modes, merr := unix.IoctlGetTermios(int(in.Fd()), ttyGet)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = s.Dir, append(env, terminalEnv(os.Environ())...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, out
	cmd.SysProcAttr = holder.TermAttr()
	// Its death signal fires when the thread that started it ends.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := term.Running(cmd.Process.Pid); err != nil {
		fmt.Fprintf(out, "comebye attach: %v\n", err)
	}
	// Removed in the moment before its pid was written down: the holder is
	// gone and did not see this claude, so it is ended here.
	if s, rerr := holder.ReadSpec(dir, id); rerr != nil || s.State != holder.StateRun {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	err = cmd.Wait()
	if err != nil && merr == nil {
		// It did not leave the way it should: put the terminal back (the
		// cursor, pasting, the mouse, the main screen).
		_ = unix.IoctlSetTermios(int(in.Fd()), ttySet, modes)
		fmt.Fprint(out, "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1004l\x1b[?2004l\x1b[?1049l\x1b[?25h\r\n")
		return fmt.Errorf("claude ended: %v", err)
	}
	return nil
}

// terminalEnv is what claude needs to know of the terminal it draws on. The
// rest of its environment is the holder's, so that it is the same claude:
// nothing set in the user's shell (an API key) changes how it runs.
func terminalEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case k == "TERM", k == "COLORTERM", k == "LANG", k == "NO_COLOR", k == "TMUX", k == "TMUX_PANE", k == "STY", k == "WT_SESSION",
			strings.HasPrefix(k, "LC_"), strings.HasPrefix(k, "TERM_"), strings.HasPrefix(k, "SSH_"), strings.HasPrefix(k, "KITTY_"):
			out = append(out, kv)
		}
	}
	return out
}

// shellWords quotes words for sh.
func shellWords(words ...string) string {
	for i, w := range words {
		words[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(words, " ")
}

// confirm asks a yes or no question; anything but yes is no.
func confirm(in, out *os.File, q string) bool {
	fmt.Fprintf(out, "%s [y/N] ", q)
	l, _ := bufio.NewReader(in).ReadString('\n')
	l = strings.ToLower(strings.TrimSpace(l))
	return l == "y" || l == "yes"
}

// plainText is agent text without the control characters a terminal acts on.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f) {
			return r
		}
		return -1
	}, s)
}
