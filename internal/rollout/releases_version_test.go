package rollout

import "testing"

// A host is current when it runs the release or anything newer by number,
// a build after the tag included; an older, unknown or unparsable version
// holds the release open.
func TestMarkRolloutOrdersVersions(t *testing.T) {
	hosts := []RelHost{
		{Name: "same", Status: "ok", Version: "v0.5.9"},
		{Name: "after", Status: "ok", Version: "v0.5.9-3-gabc1234"},
		{Name: "newer", Status: "ok", Version: "v0.10.0"},
		{Name: "older", Status: "ok", Version: "v0.5.8"},
		{Name: "dev", Status: "ok", Version: "dev"},
		{Name: "unknown", Status: "ok"},
	}
	MarkRollout(hosts, "v0.5.9")
	want := map[string]bool{"same": true, "after": true, "newer": true}
	for _, h := range hosts {
		if h.Current != want[h.Name] {
			t.Errorf("%s (%s): current %v, want %v", h.Name, h.Version, h.Current, want[h.Name])
		}
	}
}
