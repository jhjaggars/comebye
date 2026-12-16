package version

import "testing"

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
		ok   bool
	}{
		{"v1.2.3", "v1.2.3", 0, true},
		{"v1.2.3", "1.2.3", 0, true},
		{"v1.2.4", "v1.2.3", 1, true},
		{"v1.10.0", "v1.9.9", 1, true}, // numeric, not text: "v1.10.0" < "v1.9.9" as text
		{"v1.2.3", "v1.10.0", -1, true},
		{"v1.2.3-4-gabcdef0", "v1.2.3", 1, true},
		{"v1.2.3-4-gabcdef0", "v1.2.3-12-g0123456", -1, true},
		{"v1.2.3-dirty", "v1.2.3", 0, true},
		{"dev", "v1.2.3", 0, false},
		{"v1.2.3", "", 0, false},
	} {
		if got, ok := Compare(c.a, c.b); got != c.want || ok != c.ok {
			t.Errorf("Compare(%q, %q) = %d, %v; want %d, %v", c.a, c.b, got, ok, c.want, c.ok)
		}
	}
}

// A host newer than the hub is newer, an older one older, and one that
// cannot be ordered differs; an unknown version is never a skew.
func TestSkewOf(t *testing.T) {
	for _, c := range []struct {
		host, hub string
		want      Skew
	}{
		{"v1.3.0", "v1.2.0", Newer},
		{"v1.10.0", "v1.9.0", Newer},
		{"v1.2.0-3-gabc1234", "v1.2.0", Newer},
		{"v1.1.0", "v1.2.0", Older},
		{"v1.9.0", "v1.10.0", Older},
		{"dev", "v1.2.0", Differs},
		{"v1.2.0", "garbage", Differs},
		{"v1.2.0-dirty", "v1.2.0", Differs},
		{"v1.2.0", "v1.2.0", Same},
		{"", "v1.2.0", Same},
		{"v1.2.0", "", Same},
	} {
		if got := SkewOf(c.host, c.hub); got != c.want {
			t.Errorf("SkewOf(%q, %q) = %q, want %q", c.host, c.hub, got, c.want)
		}
	}
}
