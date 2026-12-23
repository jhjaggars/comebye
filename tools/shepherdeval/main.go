// Command shepherdeval puts a real model in the shepherd's seat of a made-up plan in the middle of building, on a
// throwaway hub in a sandbox, and records what it does. Run it through run.sh (tools/shepherdeval/README.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/jhjaggars/comebye/internal/shepherdeval"
)

// signInExit is the status of a run that the model's sign-in stopped.
const signInExit = 3

func main() {
	// The half of a run that lives in the sandbox (the runner starts it, not a person).
	if len(os.Args) == 2 && os.Args[1] == shepherdeval.InsideArg {
		if err := shepherdeval.RunInside(os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "shepherdeval inside:", err)
			os.Exit(1)
		}
		return
	}
	if handled, code := subcommand(os.Args[1:]); handled {
		os.Exit(code)
	}
	var (
		caseDir  = flag.String("case", "", "the case folder")
		model    = flag.String("model", "", "the shepherd's model: sonnet, opus, haiku (claude), or provider/model (pi, e.g. openai-codex/gpt-6-luna)")
		kind     = flag.String("kind", "claude", "the shepherd's agent: claude or pi")
		runs     = flag.Int("runs", 1, "how many runs, one after the other, each on a fresh hub")
		out      = flag.String("out", "", "where the output goes (default: shepherdeval-out in the current folder)")
		comebye  = flag.String("comebye", "", "the built comebye (hub and CLI)")
		standin  = flag.String("standin", "", "the built stand-in for gh, ssh, scp and git")
		attach   = flag.String("attach", "", "tools/livecheck/attach.py")
		keep     = flag.Bool("keep", false, "leave each run's temporary root in place")
		validate = flag.Bool("validate", false, "only load and check the case")
		hosts    []string
	)
	flag.Func("allow-host", "a host the run may reach besides its model provider's (repeatable)", func(h string) error {
		hosts = append(hosts, strings.ToLower(h))
		return nil
	})
	flag.Parse()
	if *caseDir == "" {
		fmt.Fprintln(os.Stderr, "shepherdeval: --case DIR is required")
		os.Exit(2)
	}
	c, err := shepherdeval.Load(*caseDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "shepherdeval:", err)
		os.Exit(1)
	}
	if *validate {
		fmt.Printf("case %s: ok (%d decisions, %d members, %d to-dos, %d events)\n", c.Name, len(c.Decisions), len(c.Members), len(c.Todos), len(c.Events))
		return
	}
	if *model == "" || *comebye == "" || *standin == "" || *attach == "" {
		fmt.Fprintln(os.Stderr, "shepherdeval: --model, --comebye, --standin and --attach are required (tools/shepherdeval/run.sh gives them)")
		os.Exit(2)
	}
	if *out == "" {
		*out = "shepherdeval-out"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slug := regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(*kind+"-"+*model, "_")
	os.Exit(runAll(ctx, *runs, func(i int) error {
		dir := filepath.Join(*out, c.Name, slug, fmt.Sprintf("run-%d", i))
		fmt.Printf("== run %d/%d: case %s, %s %s -> %s\n", i, *runs, c.Name, *kind, *model, dir)
		res, err := shepherdeval.RunOnce(ctx, shepherdeval.Options{
			CaseDir: *caseDir, Spec: shepherdeval.Spec{Kind: *kind, Model: *model}, Out: dir,
			Comebye: abs(*comebye), Standin: abs(*standin), Attach: abs(*attach), Keep: *keep, AllowHosts: hosts,
			Logf: func(f string, a ...any) { fmt.Printf("   "+f+"\n", a...) },
		})
		if err == nil {
			fmt.Printf("   ended: %s in %.0fs; %d commands, %d tokens (%d turns), %d stand-in calls\n", res.Ended, res.Seconds, res.Commands, res.Tokens.Total, res.Tokens.Turns, res.Standin)
		}
		return err
	}, os.Stderr))
}

// runAll makes the runs one after the other and gives the exit status. It stops at the first sign-in failure: every
// run after it would fail the same way.
func runAll(ctx context.Context, runs int, run func(i int) error, errOut io.Writer) int {
	failed := 0
	for i := 1; i <= runs && ctx.Err() == nil; i++ {
		err := run(i)
		if err == nil {
			continue
		}
		fmt.Fprintf(errOut, "run %d failed: %v\n", i, err)
		failed++
		if errors.Is(err, shepherdeval.ErrSignIn) {
			fmt.Fprintf(errOut, "shepherdeval: stopping at the first sign-in failure (%d of %d runs not made)\n", runs-i, runs)
			return signInExit
		}
	}
	if failed > 0 {
		fmt.Fprintf(errOut, "shepherdeval: %d of %d runs failed\n", failed, runs)
		return 1
	}
	return 0
}

func abs(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}
