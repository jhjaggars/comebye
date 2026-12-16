package cli

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/jhjaggars/comebye/internal/upgrade"
)

// cmdUpgrade installs a new comebye over the installed one and restarts
// the user service (or, without systemd, makes the server exit so its
// supervisor restarts it); it works on this host only and does not need the
// server (it is the thing that restarts it).
// upgradeOpts are upgrade's flags (upgradeSpec.flags binds them).
type upgradeOpts struct {
	o                  upgrade.Options
	record, bin, login string
}

// bind defines the flags; getenv gives --restart, --launchd-label and
// --releases their defaults, nil for none.
func (u *upgradeOpts) bind(fs *flag.FlagSet, getenv func(string) string) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	o := &u.o
	fs.StringVar(&o.Version, "version", "latest", "release tag to install (v0.2.0) or latest")
	fs.BoolVar(&o.FromSource, "from-source", false, "build from a checkout instead of installing a release")
	fs.StringVar(&o.Ref, "ref", "", "with --from-source: commit, tag or branch (default origin/main)")
	fs.StringVar(&o.RepoDir, "repo", "", "with --from-source: the checkout (default the current directory)")
	fs.BoolVar(&o.SkipChecks, "skip-checks", false, "with --from-source: skip go vet and go test")
	fs.BoolVar(&o.DryRun, "dry-run", false, "download and verify, print the plan, install nothing")
	fs.BoolVar(&o.Force, "force", false, "allow a downgrade, or reinstall the same version")
	fs.BoolVar(&o.Rollback, "rollback", false, "restore the previous binary (comebye.prev) and restart")
	fs.StringVar(&o.Restart, "restart", getenv("COMEBYE_UPGRADE_RESTART"), "how to restart: systemd (the user unit), launchd (the macOS user agent), exit (SIGTERM to the running server; a supervisor such as a sandbox's init loop starts it again) or auto (default: systemd when the unit exists, launchd on a Mac with the agent loaded, else exit)")
	fs.StringVar(&o.LaunchdLabel, "launchd-label", getenv("COMEBYE_LAUNCHD_LABEL"), "with --restart launchd (macOS): the launchd agent label (COMEBYE_LAUNCHD_LABEL; default: the plist in ~/Library/LaunchAgents that runs the binary, else com.jhjaggars.comebye)")
	fs.IntVar(&o.PID, "pid", 0, "with --restart exit: the server's pid, when more than one comebye server runs as this user")
	fs.StringVar(&o.Releases, "releases", getenv("COMEBYE_RELEASES_URL"), "release base URL (COMEBYE_RELEASES_URL; default the GitHub releases)")
	fs.StringVar(&u.record, "record", "", "write the verdict to this record file (the app's upgrade button uses it)")
	fs.StringVar(&u.bin, "bin", "", "the installed binary (default ~/.local/bin/comebye)")
	fs.StringVar(&u.login, "login", "", "upgrade as the user, which only the user may (from your own terminal, not an agent's pane; default $COMEBYE_LOGIN outside a herdr pane)")
}

var upgradeSpec = &cmdSpec{
	name:    "upgrade",
	flags:   func(fs *flag.FlagSet) { new(upgradeOpts).bind(fs, nil) },
	summary: "install a new comebye over this one and restart it: a verified release (default) or a source build; smoke-checks and rolls back by itself; restarts the user service, or with --restart exit (the default without systemd) stops the server so its supervisor starts it again; this host only",
	enums:   map[string]enum{"restart": oneOf("auto", "systemd", "launchd", "exit")},
	placeholders: map[string]string{
		"version": "vX.Y.Z|latest", "ref": "REV", "repo": "DIR", "launchd-label": "LABEL", "pid": "N",
		"releases": "URL", "record": "FILE", "bin": "PATH", "login": "LOGIN",
	},
	examples: []string{
		`comebye upgrade --dry-run`,
		`comebye upgrade --version v0.6.0`,
		`comebye upgrade --from-source --ref origin/main --repo ~/code/comebye`,
	},
}

func cmdUpgrade(e *Env, args []string) error {
	var u upgradeOpts
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	u.bind(fs, e.Getenv)
	pos, err := parseCmd(e, upgradeSpec, fs, args)
	if err != nil {
		return err
	}
	o, record, bin := u.o, &u.record, &u.bin
	if err := noArgs(pos); err != nil {
		return err
	}
	if *bin == "" {
		home := e.Getenv("HOME")
		if home == "" {
			return usageErr("HOME is not set: pass --bin")
		}
		*bin = filepath.Join(home, ".local", "bin", "comebye")
	}
	o.Bin = *bin
	if u := e.Getenv("COMEBYE_URL"); u != "" {
		o.LocalURL = u
	}
	o.HTTP = e.HTTP
	o.Out, o.Err = e.Stdout, e.Stderr
	o.Sleep = e.Sleep
	if !o.DryRun {
		if err := askUpgrade(e, u.login); err != nil {
			return err
		}
	}
	if *record != "" {
		return upgrade.RunRecorded(o, *record)
	}
	return upgrade.Run(o)
}

// askUpgrade asks this host's Comebye whether it may be upgraded now, before
// anything is downloaded or installed (POST /api/upgrade/permit). Upgrading
// is the user's alone (server/deploygate.go). A run the app started sends
// its one-time permit (COMEBYE_UPGRADE_PERMIT) instead of a login.
func askUpgrade(e *Env, login string) error {
	return askUserAlone(e, "/api/upgrade/permit", map[string]any{}, login, strings.TrimSpace(e.Getenv("COMEBYE_UPGRADE_PERMIT")), "upgrading comebye",
		"If it cannot start, put the previous binary back by hand (cp ~/.local/bin/comebye.prev ~/.local/bin/comebye) and start it")
}

// askUserAlone asks this host's Comebye whether the user's-alone action
// what may go ahead now (POST path with body), before the CLI changes
// anything. The request goes as the user (--login, else COMEBYE_LOGIN
// outside a herdr pane), or with permit when one is given; otherwise with
// the agent token, which the hub refuses. A Comebye that predates the check
// (404) has no rule to apply. One that cannot be reached is a refusal
// (unreachable says what the user can do instead).
func askUserAlone(e *Env, path string, body any, login, permit, what, unreachable string) error {
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if permit != "" {
		c.permit = permit
	} else {
		c.readAs(e, login)
	}
	_, err = c.raw("POST", path, nil, body)
	var ae *apiError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae) && ae.status == http.StatusNotFound:
		fmt.Fprintf(e.Stderr, "note: the Comebye at %s predates this check; going ahead\n", c.base)
		return nil
	case errors.As(err, &ae) && (ae.code == "deploy_user_only" || ae.code == "gpg_user_only"):
		return fmt.Errorf("refused: %s", ae.message)
	case errors.As(err, &ae) && (ae.status == http.StatusForbidden || ae.status == http.StatusUnauthorized):
		return fmt.Errorf("refused: %s is the user's alone (%s). Agents ask the user (comebye todo add); the user runs it from their own terminal with --login (or COMEBYE_LOGIN), or uses the app", what, ae.message)
	}
	return fmt.Errorf("%v: %s is the user's alone, so the CLI asks it first. %s", err, what, unreachable)
}
