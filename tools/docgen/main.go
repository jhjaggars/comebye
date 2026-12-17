// Command docgen writes the generated blocks of the docs: the route list in
// docs/api.md, the server flags in docs/setup.md, and the statuses and
// limits in docs/lifecycle.md. Each block sits between marker comments:
//
//	<!-- docgen:NAME ... -->
//	...
//	<!-- /docgen:NAME -->
//
// It reads the server's route table and limits (internal/server), the
// ledger's statuses (internal/ledger) and the flags `comebye serve -h`
// prints, with their environment variables from main.go. Run it with
// go generate ./docs; -check changes nothing and exits 1 when a block is
// stale. tools/docgen's test runs the check.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

func main() {
	root := flag.String("root", "..", "the repository root")
	check := flag.Bool("check", false, "change nothing; exit 1 when a generated block is stale")
	flag.Parse()
	f, err := gather(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "docgen:", err)
		os.Exit(1)
	}
	stale, err := update(*root, f, !*check)
	if err != nil {
		fmt.Fprintln(os.Stderr, "docgen:", err)
		os.Exit(1)
	}
	if *check && len(stale) > 0 {
		fmt.Fprintf(os.Stderr, "docgen: stale blocks: %s; run go generate ./docs\n", strings.Join(stale, ", "))
		os.Exit(1)
	}
}
