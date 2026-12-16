// Package version reads and orders comebye's binary versions: a release tag
// vX.Y.Z, or a build after one as git describe names it, vX.Y.Z-N-gSHA (N
// commits after the tag). It is the one comparison the hub, the CLI and the
// upgrade use; text comparison would call a newer host a "mismatch" just as
// it calls an older one.
package version

import (
	"regexp"
	"strconv"
)

// re reads the leading version; anything after it (a -dirty mark, say) is
// not part of the order.
var re = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-(\d+)-g[0-9a-f]+)?`)

// Parse reads s as major, minor, patch and commits after the tag (0 for a
// tag itself). ok is false when s is not a version: dev, empty, a
// pseudo-version with no leading X.Y.Z.
func Parse(s string) (v [4]int, ok bool) {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := 1; i <= 4; i++ {
		v[i-1], _ = strconv.Atoi(m[i]) // empty (no -N- part) is 0
	}
	return v, true
}

// Compare orders a against b: -1 when a is older, 1 when newer, 0 when they
// are the same release and build count. ok is false when either does not
// parse, and then the order is 0: the caller decides what an unknown
// version means.
func Compare(a, b string) (c int, ok bool) {
	pa, oka := Parse(a)
	pb, okb := Parse(b)
	if !oka || !okb {
		return 0, false
	}
	for i := range pa {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1, true
			}
			return 1, true
		}
	}
	return 0, true
}

// Skew is how a host's version stands against the hub's.
type Skew string

const (
	Same    Skew = ""        // the same version, or one of them is unknown ("")
	Older   Skew = "older"   // the host runs an older version than the hub
	Newer   Skew = "newer"   // the host runs a newer version than the hub
	Differs Skew = "differs" // they differ, but cannot be ordered (one does not parse, or the same release, another build)
)

// SkewOf says how host's version stands against hub's. An unknown version
// ("") on either side is Same: there is nothing to compare.
func SkewOf(host, hub string) Skew {
	if host == "" || hub == "" || host == hub {
		return Same
	}
	switch c, ok := Compare(host, hub); {
	case !ok || c == 0:
		return Differs
	case c < 0:
		return Older
	default:
		return Newer
	}
}
