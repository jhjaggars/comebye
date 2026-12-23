package shepherdeval

import (
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"runtime/debug"
	"strings"

	"github.com/jhjaggars/comebye/internal/server"
)

// RulesIdentity names the shepherd's rules a run measures: the hash of the rules text this build gives the shepherd of a
// plan with a slice table (sliceTable) or without one, and the commit this build is from ("-dirty" when the tree had changes; "" when neither the build nor git says).
func RulesIdentity(sliceTable bool) (sha, commit string) {
	sum := sha256.Sum256([]byte(server.ShepherdRulesText(sliceTable)))
	sha = hex.EncodeToString(sum[:])
	dirty := false
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				commit = s.Value
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
	}
	if commit == "" { // go run / go test stamp nothing: ask git, in the current folder
		if out, err := exec.Command("git", "rev-parse", "HEAD").Output(); err == nil {
			commit = strings.TrimSpace(string(out))
			if st, err := exec.Command("git", "status", "--porcelain").Output(); err == nil && len(strings.TrimSpace(string(st))) > 0 {
				dirty = true
			}
		}
	}
	if commit != "" && dirty {
		commit += "-dirty"
	}
	return sha, commit
}
