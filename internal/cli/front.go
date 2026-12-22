package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/jhjaggars/comebye/internal/holder"
)

// Version is this binary's version; main sets it before Front runs.
var Version = "dev"

// ServeFunc starts the server with its flags and returns the exit status.
// bare is true when the command line had no "serve" (the deprecated
// spelling kept for units not yet updated).
type ServeFunc func(args []string, bare bool) int

// Front is the binary's front door: it decides what a command line is
// (issue #145, slice 2) and runs it. A first word that is not a flag is
// always a CLI word: a command, "serve", or an unknown word, which is a
// usage error (exit 2) and never reaches serve. Bare comebye, or only
// flags, starts the server outside an agent environment; inside one it
// prints the home view instead.
func Front(args []string, e *Env, serve ServeFunc) int {
	if len(args) == 0 {
		if InAgentEnv(e) {
			home(e)
			return 0
		}
		return serve(nil, true)
	}
	switch a := args[0]; {
	case a == "-v" || a == "-V":
		if len(args) > 1 {
			fmt.Fprintf(e.Stderr, "comebye: %s takes no arguments\n", a)
			return 2
		}
		fmt.Fprintln(e.Stdout, Version)
		return 0
	case a == "serve":
		return serve(args[1:], false)
	case strings.HasPrefix(a, "-") && a != "-" && a != "--":
		// Server flags: -h and --version only print and exit, so they may
		// go to the server's flag parser anywhere.
		if InAgentEnv(e) && !asksOnly(args) {
			home(e)
			fmt.Fprintln(e.Stderr, "comebye: server flags without `serve` start no server in an agent environment; run `comebye serve` with them")
			return 2
		}
		return serve(args, true)
	case IsCommand(a):
		return Run(args, e)
	default:
		unknownCommand(e, a)
		return 2
	}
}

// asksOnly reports whether a server command line only asks for help or the
// version (the flag parser prints it and exits; nothing starts).
func asksOnly(args []string) bool {
	for _, a := range args {
		switch a {
		case "-h", "-help", "--help", "-version", "--version":
			return true
		}
	}
	return false
}

// InAgentEnv reports whether comebye runs inside an agent's environment:
// a herdr pane ($HERDR_PANE_ID) or a holder ($COMEBYE_AGENT_ID), the same
// signal the CLI attributes its calls with (AgentID).
func InAgentEnv(e *Env) bool { return AgentID(e) != "" }

// AgentID is the id of the agent the CLI runs for, the one it names in its
// calls: $COMEBYE_AGENT_ID for an agent a holder runs (internal/holder),
// else $HERDR_PANE_ID for one in a herdr pane; "" for neither (the user's
// own terminal). A holder removes the HERDR_ variables from its agent's
// environment; were a child of a held agent to set one, the held id still
// wins, so it is never taken for a pane that runs no agent.
func AgentID(e *Env) string {
	if v := strings.TrimSpace(e.Getenv(holder.EnvAgentID)); v != "" {
		return v
	}
	return e.Getenv("HERDR_PANE_ID")
}

// unknownCommand prints the usage error for an unknown first word, with
// the nearest command when one is close.
func unknownCommand(e *Env, word string) {
	msg := fmt.Sprintf("comebye: unknown command %q", word)
	if s := suggest(word); s != "" {
		msg += "; did you mean " + s + "?"
	}
	fmt.Fprintf(e.Stderr, "%s\n`comebye help` lists the commands; `comebye serve` starts the server.\n", msg)
}

// suggest returns the command nearest to word, or "" when none is close
// (an edit distance of at most 2, or 1 for words of up to 4 letters).
func suggest(word string) string {
	names := []string{"serve"}
	for _, c := range commands {
		names = append(names, c.name)
	}
	limit := 2
	if len(word) <= 4 {
		limit = 1
	}
	best, bestD := "", limit+1
	for _, n := range names {
		if d := editDistance(strings.ToLower(word), n); d < bestD {
			best, bestD = n, d
		}
	}
	return best
}

// editDistance is the Damerau-Levenshtein (optimal string alignment)
// distance, so a swapped pair of letters ("versoin") counts as one edit.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	d := make([][]int, len(ra)+1)
	for i := range d {
		d[i] = make([]int, len(rb)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(ra)][len(rb)]
}

// cmdVersion is `comebye version`: the bare version.
func cmdVersion(e *Env, args []string) error {
	hub := false
	for _, a := range args {
		switch a {
		case "-h", "-help", "--help":
			fmt.Fprintln(e.Stdout, "usage: comebye version [--hub]\n\nprint this binary's version (also comebye -v, -V or --version)\n\n  --hub  ask the hub which version it runs and when it first ran each version it has run")
			return errHelpShown
		case "--hub", "-hub":
			hub = true
		default:
			return usageErr("unexpected argument %q", a)
		}
	}
	fmt.Fprintln(e.Stdout, Version)
	if !hub {
		return nil
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	var r struct {
		Version string `json:"version"`
		Runs    []struct {
			Version  string `json:"version"`
			FirstRun string `json:"first_run"`
		} `json:"runs"`
	}
	if err := c.call("GET", "/api/hub/versions", nil, nil, &r); err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "hub: %s\n", dash(r.Version))
	if len(r.Runs) == 0 {
		fmt.Fprintln(e.Stdout, "the hub has recorded no release version yet (a development build is not recorded)")
	}
	for _, v := range r.Runs {
		fmt.Fprintf(e.Stdout, "  %s  first ran %s\n", v.Version, v.FirstRun)
	}
	return nil
}

// home is the home view: what bare comebye prints in an agent
// environment instead of starting a server.
func home(e *Env) {
	w := e.Stdout
	exe, err := os.Executable()
	if err != nil {
		exe = "comebye"
	}
	fmt.Fprintf(w, "comebye %s (%s)\n", Version, exe)
	fmt.Fprintln(w, "Comebye runs your agents from a phone; agents use these commands to read the fleet and hand off, report and file to-dos.")
	fmt.Fprintln(w)
	c, err := newClient(e)
	if err != nil {
		fmt.Fprintf(w, "whoami: unavailable (%v)\n", err)
		fmt.Fprintf(w, "board:  unavailable\n")
	} else {
		whoErr := ""
		if who, err := c.getWhoami(); err != nil {
			whoErr = oneLineErr(err)
			fmt.Fprintf(w, "whoami: unavailable (%s)\n", whoErr)
		} else {
			hub := who.Hub
			switch hub {
			case "self":
				hub = "this host is the hub"
			case "":
				hub = "no hub"
			default:
				hub = "hub " + hub
			}
			fmt.Fprintf(w, "whoami: %s, %s role, host %s; %s\n", firstNonEmpty(who.By, who.Agent, "an agent"), who.Role, who.Host, hub)
		}
		if lanes, err := getBoard(c); err != nil {
			if e := oneLineErr(err); e == whoErr {
				fmt.Fprintln(w, "board:  unavailable (the same error)")
			} else {
				fmt.Fprintf(w, "board:  unavailable (%s)\n", e)
			}
		} else {
			var parts []string
			for _, l := range lanes {
				parts = append(parts, fmt.Sprintf("%s %d", strings.ToLower(l.Name), l.Count))
			}
			if len(parts) == 0 {
				parts = append(parts, "empty")
			}
			fmt.Fprintf(w, "board:  %s\n", strings.Join(parts, " · ")) // lane names hold commas
		}
	}
	fmt.Fprint(w, `
help: comebye help            every command, one line each
help: comebye board           the board, item by item
help: comebye COMMAND --help  one command's flags and examples
`)
}

func oneLineErr(err error) string {
	s, _, _ := strings.Cut(err.Error(), "\n")
	return s
}
