// Command standin stands in for gh, ssh, scp and git (push only) on an agent's PATH: link it under each name.
// It logs every call and answers from a rules file; see internal/standin for the interface.
package main

import (
	"os"
	"path/filepath"
	"syscall"

	"github.com/jhjaggars/comebye/internal/standin"
)

func main() {
	tool := filepath.Base(os.Args[0])
	code, execReal := standin.Run(tool, os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	if execReal {
		git := os.Getenv("STANDIN_GIT")
		if git == "" {
			git = "/usr/bin/git" // never a search of PATH: its first git is this stand-in
		}
		_ = syscall.Exec(git, append([]string{"git"}, os.Args[1:]...), os.Environ())
		os.Stderr.WriteString("git: stand-in: could not run " + git + "\n")
		os.Exit(127)
	}
	os.Exit(code)
}
