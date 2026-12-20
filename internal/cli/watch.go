package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/jhjaggars/comebye/internal/driver/claude"
)

// `comebye watch`: a streamed agent's conversation as it goes, in the user's
// terminal. It reads and cannot write: what is typed goes nowhere.

type watchOpts struct {
	lines int
	here  bool
}

func (o *watchOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.here, "here", false, "only an agent of this host, never on to another (what the ssh hop to the agent's host passes)")
	fs.IntVar(&o.lines, "lines", 20, "how many of its newest messages to show first")
}

var watchSpec = &cmdSpec{
	name:    "watch",
	flags:   func(fs *flag.FlagSet) { new(watchOpts).bind(fs) },
	summary: "show a streamed agent live in this terminal, read-only, until Ctrl+C, wherever it runs (over ssh, from another host; the user's alone; agents use read). Without AGENT, at a terminal, lists them to pick from",
	args:    "[AGENT]",
	examples: []string{
		`comebye watch fix-login`,
		`comebye watch fix-login --lines 100`,
	},
}

func cmdWatch(e *Env, args []string) error {
	var o watchOpts
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, watchSpec, fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 || len(pos) == 0 && (o.here || !termCheck(e)) {
		return usageErr("want one AGENT")
	}
	if o.lines < 0 {
		return usageErr("--lines %d: want 0 or more", o.lines)
	}
	if err := refuseAgent(e, "watching an agent", "read it instead (comebye read)"); err != nil {
		return err
	}
	if len(pos) == 0 {
		id, err := pickAgent(e, "watch")
		if err != nil {
			return err
		}
		pos = []string{id}
	}
	dir, s, err := heldAgent(e, pos[0])
	var ra *remoteAgent
	if errors.As(err, &ra) && !o.here {
		return hop(e, ra, "watch", []string{"--lines", strconv.Itoa(o.lines)})
	}
	if err != nil {
		return err
	}
	if in, ok := e.Stdin.(*os.File); ok {
		defer muteTyping(in)()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	name := firstNonEmpty(s.Labels[claude.LabelName], s.ID)
	fmt.Fprintf(e.Stdout, "Watching %s: read-only, Ctrl+C to stop. To take it over: comebye attach %s\n\n", name, name)
	if err := claude.Watch(ctx, dir, s.ID, o.lines, func(l string) { fmt.Fprintf(e.Stdout, "%s\n\n", plainText(l)) }); err != nil {
		return err
	}
	if ctx.Err() == nil {
		fmt.Fprintf(e.Stdout, "%s has ended.\n", name)
	}
	return nil
}

// muteTyping stops a terminal from showing what is typed; the answer puts it
// back and drops what was typed, so that the shell does not run it.
func muteTyping(in *os.File) func() {
	fd := int(in.Fd())
	old, err := unix.IoctlGetTermios(fd, ttyGet)
	if err != nil {
		return func() {}
	}
	quiet := *old
	quiet.Lflag &^= unix.ECHO
	_ = unix.IoctlSetTermios(fd, ttySet, &quiet)
	return func() { _ = unix.IoctlSetTermios(fd, ttySet, old) }
}
