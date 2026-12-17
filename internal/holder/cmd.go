package holder

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

// Main runs `comebye holder ...`; args are the words after "holder". Nothing
// in comebye uses holders yet (H6 will run agents in them): these commands
// run the service, a holder, and the fake agent, and let a person look in.
func Main(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		holderUsage(stderr)
		return 2
	}
	fs := flag.NewFlagSet("comebye holder "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", DefaultDir(getenv), "the holders directory")
	fail := func(err error) int {
		fmt.Fprintf(stderr, "comebye holder %s: %v\n", args[0], err)
		return 1
	}
	pos := func(n int, what string) ([]string, bool) {
		if fs.NArg() != n {
			fmt.Fprintf(stderr, "comebye holder %s: want %s\n", args[0], what)
			return nil, false
		}
		return fs.Args(), true
	}
	switch args[0] {
	case "daemon":
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		exe, err := os.Executable()
		if err != nil {
			return fail(err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		if err := Daemon(ctx, DaemonOptions{Dir: *dir, Exe: exe}); err != nil {
			return fail(err)
		}
		return 0
	case "run":
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		a, ok := pos(1, "the agent's id")
		if !ok {
			return 2
		}
		signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		if err := Run(ctx, Options{Dir: *dir, ID: a[0]}); err != nil {
			return fail(err)
		}
		return 0
	case "start":
		id := fs.String("id", "", "the agent's id (default: a new one)")
		cwd := fs.String("cwd", "", "the agent's working directory (default: this one)")
		resume := fs.String("resume", "", "the command, as a JSON array, that resumes the agent's session when it comes back")
		wait := fs.Duration("wait", 15*time.Second, "how long to wait for its holder; 0 does not wait")
		limit := fs.Int64("journal-limit", 0, "the most one journal file holds, in bytes (default 8 MiB; two are kept)")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		if fs.NArg() == 0 {
			fmt.Fprintln(stderr, "comebye holder start: want the agent's command (after --)")
			return 2
		}
		s := Spec{ID: *id, Argv: fs.Args(), Dir: *cwd, State: StateRun, Created: time.Now().UTC(), JournalLimit: *limit}
		if s.ID == "" {
			s.ID = NewID()
		} else if !ValidID(s.ID) {
			return fail(fmt.Errorf("%q is not a held agent's id (held- and 12 hex digits)", s.ID))
		}
		if s.Dir == "" {
			s.Dir, _ = os.Getwd()
		}
		if *resume != "" {
			if err := json.Unmarshal([]byte(*resume), &s.Resume); err != nil || len(s.Resume) == 0 {
				return fail(fmt.Errorf("--resume: want a JSON array of words"))
			}
		}
		if err := EnsureDir(*dir); err != nil {
			return fail(err)
		}
		if !DaemonRunning(*dir) {
			return fail(errors.New("the holders' service is not running here (systemctl --user start comebye-agents)"))
		}
		if err := WriteSpec(*dir, s); err != nil {
			return fail(err)
		}
		if *wait > 0 {
			deadline := time.Now().Add(*wait)
			for {
				if c, err := Dial(*dir, s.ID, time.Second); err == nil {
					c.Close()
					break
				}
				if startedSince(*dir, s.ID, s.Created) { // and already ended
					break
				}
				if time.Now().After(deadline) {
					return fail(fmt.Errorf("%s: no holder answered in %s (see %s)", s.ID, *wait, path(*dir, s.ID, ".log")))
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		fmt.Fprintln(stdout, s.ID)
		return 0
	case "ls", "list":
		asJSON := fs.Bool("json", false, "machine-readable output")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		rows, err := List(*dir)
		if err != nil {
			return fail(err)
		}
		if *asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(rows)
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tSPEC\tHOLDER\tAGENT\tPROTO\tEVENTS\tCOMMAND")
		for _, r := range rows {
			holder, agent, proto := "down", "-", "-"
			if r.Holder != nil {
				holder = fmt.Sprintf("pid %d (%s)", r.Holder.HolderPID, r.Holder.Version)
				agent = r.Holder.State
				if r.Holder.AgentPID != 0 {
					agent += fmt.Sprintf(" pid %d", r.Holder.AgentPID)
				}
				proto = fmt.Sprint(r.Proto)
			}
			events := fmt.Sprintf("%d..%d", r.First, r.Last)
			if r.Damaged > 0 {
				events += fmt.Sprintf(" (%d damaged)", r.Damaged)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Spec.State, holder, agent, proto, events, strings.Join(r.Spec.Argv, " "))
		}
		tw.Flush()
		return 0
	case "tail":
		after := fs.Uint64("after", 0, "show the events after this number")
		cursor := fs.String("cursor", "", "a file that keeps the last number shown: read on from it, and move it")
		follow := fs.Bool("f", false, "follow: keep reading while the agent runs")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		a, ok := pos(1, "the agent's id")
		if !ok {
			return 2
		}
		show := func(e Event) error {
			_, err := fmt.Fprintf(stdout, "%d\t%s\t%s\t%s\n", e.Seq, e.Time.Local().Format("15:04:05.000"), e.Kind, e.Data)
			return err
		}
		gap := func(g Gap) {
			fmt.Fprintf(stdout, "-\tgap\t%d..%d cannot be read (rolled over or damaged)\n", g.From, g.To)
		}
		if *cursor != "" {
			if err := ReadOn(*dir, a[0], Cursor{Path: *cursor}, *follow, show, gap); err != nil {
				return fail(err)
			}
			return 0
		}
		c, err := Dial(*dir, a[0], 5*time.Second)
		if err != nil {
			if *follow {
				return fail(err)
			}
			// No holder: the journal is still there to read.
			evs, _, bad, jerr := ReadJournal(JournalPath(*dir, a[0]), *after)
			if jerr != nil {
				return fail(jerr)
			}
			want := *after + 1
			for _, e := range evs {
				if e.Seq > want {
					gap(Gap{From: want, To: e.Seq - 1})
				}
				want = e.Seq + 1
				_ = show(e)
			}
			if bad > 0 {
				fmt.Fprintf(stderr, "comebye holder tail: %d damaged records skipped\n", bad)
			}
			return 0
		}
		defer c.Close()
		if err := c.Read(*after, *follow, func(a Answer) error {
			if a.Gap != nil {
				gap(*a.Gap)
				return nil
			}
			return show(*a.Ev)
		}); err != nil {
			return fail(err)
		}
		return 0
	case "send":
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		if fs.NArg() < 2 {
			fmt.Fprintln(stderr, "comebye holder send: want the agent's id and the text")
			return 2
		}
		c, err := Dial(*dir, fs.Arg(0), 5*time.Second)
		if err != nil {
			return fail(err)
		}
		defer c.Close()
		seq, err := c.Send(strings.Join(fs.Args()[1:], " "))
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, seq)
		return 0
	case "stop":
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		a, ok := pos(1, "the agent's id")
		if !ok {
			return 2
		}
		c, err := Dial(*dir, a[0], 5*time.Second)
		if err != nil {
			// No holder: keep it from being started again.
			s, serr := ReadSpec(*dir, a[0])
			if serr != nil {
				return fail(serr)
			}
			s.State = StateStopped
			if err := WriteSpec(*dir, s); err != nil {
				return fail(err)
			}
			return 0
		}
		defer c.Close()
		if err := c.Stop(); err != nil {
			return fail(err)
		}
		return 0
	case "fake-agent":
		sdir := fs.String("session-dir", ".", "where it keeps its sessions")
		chunks := fs.Int("chunks", 5, "chunks per turn")
		delay := fs.Duration("delay", 300*time.Millisecond, "the wait before each chunk")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		if err := (FakeAgent{SessionDir: *sdir, Chunks: *chunks, Delay: *delay, Getenv: getenv}).Run(os.Stdin, stdout); err != nil {
			return fail(err)
		}
		return 0
	}
	holderUsage(stderr)
	return 2
}

func holderUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: comebye holder <command> [--dir DIR] ...

Holders keep agents running while comebye restarts or upgrades (nothing
uses them yet but the fake agent):

  daemon                     the holders' service (deploy/comebye-agents.service)
  run ID                     one agent's holder (the daemon starts it)
  start [--id ID] [--cwd D] [--resume JSON] -- COMMAND...
                             keep COMMAND running as a held agent; prints its id
  ls [--json]                the held agents and their holders
  tail [--after N | --cursor FILE] [-f] ID
                             an agent's journal
  send ID TEXT...            a line to an agent
  stop ID                    stop an agent for good
  fake-agent                 the agent the holder is tested with
`)
}

// startedSince reports whether id's journal has a start since t.
func startedSince(dir, id string, t time.Time) bool {
	evs, _, _, err := ReadJournal(JournalPath(dir, id), 0)
	if err != nil {
		return false
	}
	for _, e := range evs {
		if e.Kind == KindStart && !e.Time.Before(t) {
			return true
		}
	}
	return false
}

// Row is one held agent, as ls shows it.
type Row struct {
	ID      string  `json:"id"`
	Spec    Spec    `json:"spec"`
	Holder  *Status `json:"holder,omitempty"` // nil: no holder answers
	Proto   int     `json:"proto,omitempty"`
	First   uint64  `json:"first"`
	Last    uint64  `json:"last"`
	Damaged int     `json:"damaged"`
}

// List is every held agent in dir, with what its holder and journal say.
func List(dir string) ([]Row, error) {
	ids, err := IDs(dir)
	if err != nil {
		return nil, err
	}
	var rows []Row
	for _, id := range ids {
		s, err := ReadSpec(dir, id)
		if err != nil {
			continue
		}
		r := Row{ID: id, Spec: s}
		if c, err := Dial(dir, id, 2*time.Second); err == nil {
			r.Holder, r.Proto = c.Status(), c.Hello.Proto
			c.Close()
		}
		evs, first, bad, err := ReadJournal(JournalPath(dir, id), 0)
		if err == nil {
			r.First, r.Damaged = first, bad
			if len(evs) > 0 {
				r.Last = evs[len(evs)-1].Seq
			}
		}
		rows = append(rows, r)
	}
	return rows, nil
}
