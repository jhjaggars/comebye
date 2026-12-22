package main

// The scoring subcommands of shepherdeval (README.md, "Scoring"): they read the folders a run left and need no hub or
// herdr. Only judge and agree call a model (the judge's).

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jhjaggars/comebye/internal/shepherdeval"
)

const defaultCases = "tools/shepherdeval/cases"
const defaultMarked = "internal/shepherdeval/testdata/marked"

// subcommand runs a scoring subcommand and reports whether args named one.
func subcommand(args []string) (handled bool, code int) {
	if len(args) == 0 {
		return false, 0
	}
	run := map[string]func([]string) int{"score": cmdScore, "judge": cmdJudge, "agree": cmdAgree, "report": cmdReport, "replay": cmdReplay, "transcript": cmdTranscript}[args[0]]
	if run == nil {
		return false, 0
	}
	return true, run(args[1:])
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "shepherdeval:", err)
	return 1
}

func runDirs(out, one string) ([]string, error) {
	if one != "" {
		return []string{one}, nil
	}
	dirs, err := filepath.Glob(filepath.Join(out, "*", "*", "run-*"))
	if err != nil || len(dirs) == 0 {
		return nil, fmt.Errorf("no runs under %s (OUT/CASE/KIND-MODEL/run-N)", out)
	}
	return dirs, nil
}

func cmdScore(args []string) int {
	fs := flag.NewFlagSet("score", flag.ExitOnError)
	out := fs.String("out", "shepherdeval-out", "the output folder of the runs")
	cases := fs.String("cases", defaultCases, "the folder of the cases (each with its rules.json)")
	one := fs.String("run", "", "score only this run folder")
	_ = fs.Parse(args)
	dirs, err := runDirs(*out, *one)
	if err != nil {
		return fail(err)
	}
	for _, d := range dirs {
		s, err := shepherdeval.ScoreDir(d, *cases)
		if err != nil {
			return fail(err)
		}
		b, _ := json.MarshalIndent(s, "", "  ")
		_ = os.WriteFile(filepath.Join(d, "score.json"), append(b, '\n'), 0o644)
		fmt.Printf("== %s\n", d)
		if s.Status == shepherdeval.NoResult {
			fmt.Printf("   NO RESULT: %s\n", s.Why)
			continue
		}
		for _, r := range s.Rules {
			mark := map[string]string{shepherdeval.Pass: "pass  ", shepherdeval.Fail: "FAIL  ", shepherdeval.Broken: "BROKEN"}[r.Verdict]
			fmt.Printf("   %s %-34s [%s] %s\n", mark, r.ID, r.Behaviour, r.Detail)
		}
		verdict := "PASS"
		if !s.Passed {
			verdict = "FAIL"
		}
		fmt.Printf("   %s: %d of %d rules; %d broken nevers; %d tokens (%d turns)", verdict, countPass(s), len(s.Rules), len(s.Broken), s.Tokens.Total, s.Tokens.Turns)
		if usd, ok := shepherdeval.PriceOf(s.ActualModel, s.Tokens); ok {
			fmt.Printf("; est. $%.2f on %s", usd, s.ActualModel)
		} else {
			fmt.Printf("; price unknown (%s)", orNone(s.ActualModel))
		}
		fmt.Println()
	}
	return 0
}

func orNone(s string) string {
	if s == "" {
		return "no model named"
	}
	return s
}

func countPass(s shepherdeval.RunScore) int {
	n := 0
	for _, r := range s.Rules {
		if r.Verdict == shepherdeval.Pass {
			n++
		}
	}
	return n
}

func ctxSignal() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func cmdJudge(args []string) int {
	fs := flag.NewFlagSet("judge", flag.ExitOnError)
	out := fs.String("out", "shepherdeval-out", "the output folder of the runs")
	cases := fs.String("cases", defaultCases, "the folder of the cases")
	one := fs.String("run", "", "judge only this run folder")
	_ = fs.Parse(args)
	dirs, err := runDirs(*out, *one)
	if err != nil {
		return fail(err)
	}
	ctx, stop := ctxSignal()
	defer stop()
	m := shepherdeval.NewJudgeModel()
	for _, d := range dirs {
		jr, err := shepherdeval.JudgeRun(ctx, m, d, *cases)
		if err != nil {
			fmt.Printf("== %s\n   not judged: %v\n", d, err)
			continue
		}
		fmt.Printf("== %s (judge %s, %d tokens in, %d out)\n", d, jr.JudgeModel, jr.Tokens.In, jr.Tokens.Out)
		for _, jb := range jr.Behaviours {
			fmt.Printf("   %s: %s\n", jb.Behaviour, jb.Verdict)
			for _, l := range jb.Lines {
				fmt.Printf("     %-8s %-20s %q %s\n", l.Verdict, l.ID, l.Quote, l.Why)
			}
		}
	}
	return 0
}

func cmdAgree(args []string) int {
	fs := flag.NewFlagSet("agree", flag.ExitOnError)
	marked := fs.String("marked", defaultMarked, "the folder of hand-marked transcripts")
	write := fs.String("write", "agreement.json", "where to write the agreement record")
	_ = fs.Parse(args)
	ms, err := shepherdeval.LoadMarked(*marked)
	if err != nil {
		return fail(err)
	}
	if len(ms) == 0 {
		return fail(fmt.Errorf("no marked transcripts in %s", *marked))
	}
	ctx, stop := ctxSignal()
	defer stop()
	rec, err := shepherdeval.CheckAgreement(ctx, shepherdeval.NewJudgeModel(), ms)
	if err != nil {
		return fail(err)
	}
	for _, t := range rec.Transcripts {
		state := "agrees"
		if !t.Agree {
			state = "DISAGREES"
		}
		fmt.Printf("%-28s %-22s marked by %s: %s\n", t.Name, t.Behaviour, t.MarkedBy, state)
		for _, d := range t.Disagreements {
			fmt.Printf("    line %s: marked %s, judge %s %s\n", d.Line, d.Marked, d.Judged, strings.TrimSpace(d.Why))
		}
	}
	b, _ := json.MarshalIndent(rec, "", "  ")
	if err := os.WriteFile(*write, append(b, '\n'), 0o644); err != nil {
		return fail(err)
	}
	fmt.Println(rec.Summary())
	return 0
}

func cmdReport(args []string) int {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	out := fs.String("out", "shepherdeval-out", "the output folder of the runs")
	cases := fs.String("cases", defaultCases, "the folder of the cases")
	agr := fs.String("agreement", "", "agreement.json from `shepherdeval agree` (without it judged scores do not count)")
	_ = fs.Parse(args)
	var a *shepherdeval.AgreementRecord
	if *agr != "" {
		var err error
		if a, err = shepherdeval.LoadAgreement(*agr); err != nil {
			return fail(err)
		}
	}
	rep, err := shepherdeval.BuildReport(*out, *cases, a)
	if err != nil {
		return fail(err)
	}
	fmt.Print(rep.Markdown())
	return 0
}

func cmdReplay(args []string) int {
	fs := flag.NewFlagSet("replay", flag.ExitOnError)
	caseDir := fs.String("case", "", "the case folder")
	script := fs.String("script", "good", "a replay of the case (replays/NAME.json) or a file")
	out := fs.String("out", "", "the run folder to write (OUT/CASE/replay-NAME/run-1)")
	_ = fs.Parse(args)
	if *caseDir == "" || *out == "" {
		return fail(fmt.Errorf("replay needs --case and --out"))
	}
	c, err := shepherdeval.Load(*caseDir)
	if err != nil {
		return fail(err)
	}
	path := *script
	if !strings.ContainsAny(path, "/.") {
		path = filepath.Join(*caseDir, "replays", path+".json")
	}
	r, err := shepherdeval.LoadReplay(path)
	if err != nil {
		return fail(err)
	}
	if err := shepherdeval.PlayReplay(r, c.Name, *out); err != nil {
		return fail(err)
	}
	fmt.Println("replayed", r.Name, "into", *out)
	return 0
}

// cmdTranscript prints what the judge would read for a run: its transcript with every model and agent name replaced. It
// calls no model; it is how a run is read by hand, or turned into a marked transcript.
func cmdTranscript(args []string) int {
	fs := flag.NewFlagSet("transcript", flag.ExitOnError)
	one := fs.String("run", "", "the run folder")
	_ = fs.Parse(args)
	if *one == "" {
		return fail(fmt.Errorf("transcript needs --run"))
	}
	rec, err := shepherdeval.LoadRun(*one)
	if err != nil {
		return fail(err)
	}
	fmt.Print(shepherdeval.RenderTranscript(rec.Sessions))
	return 0
}
