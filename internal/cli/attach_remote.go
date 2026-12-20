package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/jhjaggars/comebye/internal/holder"
)

// `comebye attach` and `comebye watch` from another machine than the agent's
// own: the take-over itself runs on the agent's host, and this side runs the
// system's ssh to it, on this terminal (`ssh -t`). No ssh library, no ssh
// command line for the user to know.
//
// What reaches the command line of that ssh comes from the hub, so it is
// checked first: the host must be a peer the hub lists (a plain host name,
// never one that starts with "-"), the id a held id. They are passed as
// separate arguments, and nothing else of the agent (name, project, note)
// goes there. The remote side is told --here, so that it never goes on to
// another host by itself.

// remoteAgent is the error of an agent that runs on another host: the hop
// follows it. Its text is what a caller that does not hop shows.
type remoteAgent struct {
	label string // plain text
	host  string
	id    string // the holder id there
	peer  bool   // the hub lists host as a peer of this one
}

func (r *remoteAgent) Error() string {
	return fmt.Sprintf("%s runs on %s: run this there", r.label, plainText(r.host))
}

var hostRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// termCheck says whether this process runs in a terminal (tests replace it).
var termCheck = func(e *Env) bool {
	in, ok1 := e.Stdin.(*os.File)
	out, ok2 := e.Stdout.(*os.File)
	return ok1 && ok2 && isTerminal(in) && isTerminal(out)
}

// hopCommand is `ssh [-F CONFIG] -t -- HOST .local/bin/comebye VERB --here
// ARGS ID`, as a list. It is by path because ~/.local/bin is often not on the
// PATH of a command given to ssh.
func hopCommand(e *Env, r *remoteAgent, verb string, args []string, tty bool) (ssh []string, err error) {
	if !r.peer || !hostRE.MatchString(r.host) {
		return nil, fmt.Errorf("%s runs on %q, which is not a host this comebye knows: run `comebye attach` there", r.label, plainText(r.host))
	}
	if !holder.ValidID(r.id) {
		return nil, fmt.Errorf("%s has an id that cannot be taken over from here", r.label)
	}
	if verb != "attach" && verb != "watch" {
		return nil, fmt.Errorf("cannot hop with %q", verb)
	}
	if cfg := workerSSHConfig(e, r.host); cfg != "" {
		ssh = append(ssh, "-F", cfg)
	}
	if tty {
		ssh = append(ssh, "-t")
	}
	ssh = append(ssh, "--", r.host, ".local/bin/comebye", verb, "--here")
	ssh = append(ssh, args...)
	return append(ssh, r.id), nil
}

// workerSSHConfig is the private ssh config the worker tool wrote for host,
// when there is one (its host key checking is strict and pinned): the state
// directory of tools/worker, where XDG_STATE_HOME and `state_dir` in its
// config file move it. "" means plain ssh, with the user's own ~/.ssh/config.
func workerSSHConfig(e *Env, host string) string {
	home := e.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	expand := func(p string) string {
		if p == "~" || strings.HasPrefix(p, "~/") {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
		return p
	}
	state := filepath.Join(home, ".local", "state", "comebye-worker")
	if d := e.Getenv("XDG_STATE_HOME"); d != "" {
		state = filepath.Join(d, "comebye-worker")
	}
	conf := filepath.Join(home, ".config", "comebye-worker", "config")
	if d := e.Getenv("XDG_CONFIG_HOME"); d != "" {
		conf = filepath.Join(d, "comebye-worker", "config")
	}
	if f, err := os.Open(conf); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
			if ok && strings.ToLower(strings.TrimSpace(k)) == "state_dir" {
				if v = strings.Trim(strings.TrimSpace(v), `"'`); v != "" {
					state = expand(v)
				}
			}
		}
		f.Close()
	}
	p := filepath.Join(state, host, "ssh_config")
	if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
		return p
	}
	return ""
}

// hop runs the take-over on r's host through ssh, on this terminal, and
// returns what it returned: the exit status of the command there.
func hop(e *Env, r *remoteAgent, verb string, args []string) error {
	tty := termCheck(e)
	if verb == "attach" && !tty {
		return errors.New("attach needs a terminal")
	}
	argv, err := hopCommand(e, r, verb, args, tty)
	if err != nil {
		return err
	}
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return fmt.Errorf("%s runs on %s, and there is no ssh here to get there: install ssh, or run `comebye %s %s` on %s", r.label, r.host, verb, r.id, r.host)
	}
	// ssh -t makes this terminal raw, so Ctrl+C goes to the other side as a
	// key; one that arrives as a signal anyway is not for this process.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	cmd := exec.Command(bin, argv...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = e.Stdin, e.Stdout, e.Stderr
	cmd.Env = os.Environ()
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ee) && ee.ExitCode() == 255:
		cfg := "ssh " + r.host
		if len(argv) > 1 && argv[0] == "-F" {
			cfg = "ssh -F " + argv[1] + " " + r.host
		}
		fmt.Fprintf(e.Stderr, "comebye %s: could not reach %s over ssh (tried `%s`). Check that the host is up and that `ssh %s` works from here, or run `comebye %s %s` on %s.\n",
			verb, r.host, cfg, r.host, verb, r.id, r.host)
		return exitStatus(1)
	case errors.As(err, &ee):
		if c := ee.ExitCode(); c > 0 {
			return exitStatus(c)
		}
		return exitStatus(1)
	}
	return fmt.Errorf("running ssh: %v", err)
}

// plainLine is agent text for a single line of a terminal: no control
// characters, no line breaks.
func plainLine(s string) string {
	return strings.Join(strings.Fields(plainText(s)), " ")
}

// pickAgent lists the streamed agents that can be taken over and asks for one
// by number.
func pickAgent(e *Env, verb string) (string, error) {
	c, err := newClient(e)
	if err != nil {
		return "", err
	}
	r, err := c.getAgents()
	if err != nil {
		return "", err
	}
	status := map[string]string{}
	for _, h := range r.Hosts {
		status[h.Name] = h.Status
	}
	var list []apiAgent
	for _, a := range r.Agents {
		if !a.streamed() || !holder.ValidID(a.PaneID) || a.ID != a.Host+"/"+a.PaneID {
			continue
		}
		if a.Host != "" && a.Host != localHost(r) && !hostRE.MatchString(a.Host) {
			continue
		}
		if st, ok := status[a.Host]; ok && st != "" && st != "ok" {
			continue // its host does not answer
		}
		list = append(list, a)
	}
	if len(list) == 0 {
		return "", errors.New("no streamed agent can be taken over (`comebye agents` lists the agents)")
	}
	fmt.Fprintf(e.Stdout, "%-4s %-24s %-14s %-9s %s\n", "", "NAME", "HOST", "STATUS", "PROJECT")
	for i, a := range list {
		fmt.Fprintf(e.Stdout, "%-4d %-24s %-14s %-9s %s\n", i+1,
			firstNonEmpty(plainLine(a.Name), a.PaneID), plainLine(a.Host), plainLine(a.Status), plainLine(filepath.Base(a.CWD)))
	}
	fmt.Fprintf(e.Stdout, "%s which? [1-%d] ", verb, len(list))
	l, _ := bufio.NewReader(e.Stdin).ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(l))
	if err != nil || n < 1 || n > len(list) {
		return "", errors.New("not one of the numbers listed: nothing done")
	}
	return list[n-1].ID, nil
}
