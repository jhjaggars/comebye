package fleet

import (
	"testing"

	"github.com/jhjaggars/comebye/internal/scratch"
)

// What a peer says about its temporary directory is bounded, and its warnings
// are worked out here, not taken on its word.
func TestClipTmp(t *testing.T) {
	c := clipTmp(&scratch.Usage{Path: "/tmp", UsedPct: 3, Warn: true, Limited: true, DiskPct: 140, DiskWarn: false})
	if c.Warn || c.DiskPct != 100 || !c.DiskWarn {
		t.Fatalf("limited: %+v", c)
	}
	c = clipTmp(&scratch.Usage{Path: "/tmp", UsedPct: 50, DiskPct: 95, DiskWarn: true})
	if c.DiskWarn {
		t.Fatalf("a disk warning without a limited directory: %+v", c)
	}
	if clipTmp(nil) != nil {
		t.Fatal("nil")
	}
}
