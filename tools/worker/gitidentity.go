package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The git identity: user.name and user.email for the worker user, so an
// agent's commit on a worker does not fail with "Please tell me who you are".
// It comes from the worker config (git_user_name, git_user_email), which lives
// outside the repository; there is no default. The values reach the worker on
// stdin and are not printed: create's output can end up in a hub's job log.

var gitEmailRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._%+-]*@[A-Za-z0-9][A-Za-z0-9.-]*$`)

func (c *Config) hasGitIdentity() bool { return c.GitUserName != "" && c.GitUserEmail != "" }

// validateGitIdentity wants both settings or neither. A name is free text
// (spaces, accents, apostrophes), so it is limited by what git can store.
func (c *Config) validateGitIdentity() error {
	if c.GitUserName == "" && c.GitUserEmail == "" {
		return nil
	}
	if !c.hasGitIdentity() {
		return fmt.Errorf("git_user_name and git_user_email go together: set both or neither")
	}
	n := c.GitUserName
	if len(n) > 200 || !utf8.ValidString(n) || strings.HasPrefix(n, "-") || strings.ContainsAny(n, "<>") ||
		strings.ContainsFunc(n, unicode.IsControl) || !strings.ContainsFunc(n, unicode.IsLetter) {
		return fmt.Errorf("bad git_user_name %q", n)
	}
	if len(c.GitUserEmail) > 254 || !gitEmailRe.MatchString(c.GitUserEmail) {
		return fmt.Errorf("bad git_user_email %q", c.GitUserEmail)
	}
	return nil
}

// gitIdentityScript is the user script that writes the identity to the worker
// user's global git config and checks that git takes it. A repository's own
// user.name or user.email still wins over it.
func gitIdentityScript(c *Config) (string, error) {
	if !c.hasGitIdentity() {
		return "", fmt.Errorf("no git identity in the worker config: set git_user_name and git_user_email")
	}
	if err := c.validateGitIdentity(); err != nil {
		return "", err
	}
	return `set -eu
cd "$HOME"
git config --global --replace-all user.name ` + shellQuote(c.GitUserName) + `
git config --global --replace-all user.email ` + shellQuote(c.GitUserEmail) + `
git var GIT_AUTHOR_IDENT >/dev/null
git var GIT_COMMITTER_IDENT >/dev/null
`, nil
}

// setGitIdentity writes the configured identity on a worker the tool can
// already reach.
func (e *env) setGitIdentity(ctx context.Context, name string) error {
	s, err := gitIdentityScript(e.Cfg)
	if err != nil {
		return err
	}
	if _, err := e.sh(ctx, name, "bash -s", []byte(s)); err != nil {
		return fmt.Errorf("setting the git identity: %w", err)
	}
	e.printf("  git identity: user.name and user.email set from the worker config\n")
	return nil
}

// createGitIdentity is create's step: without the settings it says what will
// go wrong and goes on.
func (e *env) createGitIdentity(ctx context.Context, name string) error {
	if !e.Cfg.hasGitIdentity() {
		e.printf("  git identity: none (git_user_name and git_user_email are not set); commits on this worker will fail until it has one\n")
		return nil
	}
	return e.setGitIdentity(ctx, name)
}

func gitIdentityPlan(c *Config) string {
	if !c.hasGitIdentity() {
		return "git identity: none (git_user_name and git_user_email are not set); commits on the worker will fail"
	}
	return "git identity: global user.name and user.email from git_user_name and git_user_email"
}

// gitIdentity sets the configured identity on an existing worker and does
// nothing else: no tailnet step, no service restart.
func (e *env) gitIdentity(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if _, err := gitIdentityScript(e.Cfg); err != nil {
		return err // before the cloud is asked
	}
	if err := e.owned(ctx, name); err != nil {
		return err
	}
	e.printf("%s:\n", name)
	return e.setGitIdentity(ctx, name)
}
