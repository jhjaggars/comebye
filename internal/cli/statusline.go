package cli

import (
	"context"
	"flag"
	"io"
	"time"

	"github.com/jhjaggars/comebye/internal/statusline"
)

var statuslineSpec = &cmdSpec{
	name: "statusline",
	flags: func(fs *flag.FlagSet) {
		fs.String("state-dir", "", "the state directory the readings go to (default: COMEBYE_STATE_DIR, else the server's default)")
	},
	summary:      "Claude Code's status line for the agents Comebye starts (#158): reads the status line JSON on stdin, records rate_limits.five_hour and .seven_day as this host's plan limits of the account (a hash, from `claude auth status`), then runs the user's own status line command with the same stdin and prints its output (a minimal line when there is none). Never fails the status line",
	placeholders: map[string]string{"state-dir": "DIR"},
	examples: []string{
		`comebye statusline < status.json`,
		`comebye statusline --state-dir ~/.local/state/comebye < status.json`,
	},
}

// statuslineBudget bounds a whole run: Claude Code cancels a status line
// still running when the next update comes.
const statuslineBudget = 12 * time.Second

func cmdStatusline(e *Env, args []string) error {
	fs := flag.NewFlagSet("statusline", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "")
	// A flag mistake is a usage error like any command's; once the line is
	// right, nothing at run time fails it.
	if _, err := parseCmd(e, statuslineSpec, fs, args); err != nil {
		return err
	}
	dir := *stateDir
	if dir == "" {
		dir = StateDir(e.Getenv)
	}
	var in []byte
	if e.Stdin != nil {
		in, _ = io.ReadAll(io.LimitReader(e.Stdin, 4<<20))
	}
	ctx, cancel := context.WithTimeout(context.Background(), statuslineBudget)
	defer cancel()
	statusline.Run(ctx, statusline.Config{StateDir: dir, Stdin: in, Stdout: e.Stdout, Stderr: e.Stderr, Getenv: e.Getenv, Now: e.Now})
	return nil
}
