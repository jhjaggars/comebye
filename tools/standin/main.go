// Command standin stands in for gh, ssh, scp and git (push only) on an agent's PATH: link it under each name.
// It logs every call and answers from a rules file; see internal/standin for the interface. Linked as claude or pi it
// is the throwaway world's agent instead (internal/standin/agent.go).
package main

import (
	"os"
	"path/filepath"
	"syscall"

	"github.com/jhjaggars/comebye/internal/standin"
)

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func main() {
	tool := filepath.Base(os.Args[0])
	if standin.IsAgent(tool) {
		code, realBin := standin.RunAgent(tool, os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
		if realBin != "" {
			err := syscall.Exec(realBin, append([]string{realBin}, os.Args[1:]...), os.Environ())
			os.Stderr.WriteString(tool + ": could not run " + realBin + ": " + err.Error() + "\n")
			os.Exit(127)
		}
		os.Exit(code)
	}
	code, execReal := standin.Run(tool, os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	if execReal {
		git := "/usr/bin/git" // never a search of PATH: its first git is this stand-in
		if dir := os.Getenv(standin.EnvDir); dir != "" {
			if p := filepath.Join(dir, standin.GitLink); exists(p) {
				git = p
			}
		}
		_ = syscall.Exec(git, append([]string{"git"}, os.Args[1:]...), os.Environ())
		os.Stderr.WriteString("git: could not run " + git + "\n")
		os.Exit(127)
	}
	os.Exit(code)
}
