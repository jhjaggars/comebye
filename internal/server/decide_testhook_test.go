package server

import "os"

// COMEBYE_TEST_DECIDER=old runs the whole package with the old rules acting
// (an unset session_decider means old), so the park and archive tests run
// against both deciders: go test ./internal/server, then the same with the
// variable set.
func init() {
	if v := os.Getenv("COMEBYE_TEST_DECIDER"); v == DeciderOld {
		deciderDefault = DeciderOld
	}
}
