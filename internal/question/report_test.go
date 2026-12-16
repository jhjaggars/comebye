package question

import (
	"testing"

	"github.com/jhjaggars/comebye/internal/report"
	"github.com/jhjaggars/comebye/internal/report/reporttest"
)

// The shared table (internal/report/reporttest), read by the extractor: a
// section that says "None." or that the worker filed itself leaves no item,
// and each decision is an item, with its choices.
func TestExtractSharedTable(t *testing.T) {
	for _, c := range reporttest.Cases {
		ex := Extract(c.Text)
		switch {
		case c.None || c.Filed > 0:
			if len(ex.Items) != 0 {
				t.Errorf("%s: items %+v", c.Name, ex.Items)
			}
		case c.N > 0:
			if len(ex.Items) < min(c.N, MaxItems) || len(ex.Items[0].Options) != c.Opts {
				t.Errorf("%s: items %+v", c.Name, ex.Items)
			}
		}
	}
}

// The extractor and the hub agree on any text: no items where the hub reads
// "None." or a filed set, and at least one item for every decision the
// hub reads (up to MaxItems), when the decision has words.
func FuzzExtractAgreesWithReport(f *testing.F) {
	for _, c := range reporttest.Cases {
		f.Add(c.Text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		d := report.Decisions(text)
		ex := Extract(text)
		if (d.None || len(d.FiledIDs) > 0) && len(ex.Items) != 0 {
			t.Fatalf("hub reads none/filed, extractor %d items", len(ex.Items))
		}
		worded := 0
		for _, it := range d.Items {
			if Key(it.Question) != "" {
				worded++
			}
		}
		if worded > 0 && len(ex.Items) == 0 {
			t.Fatalf("hub reads %d decisions, extractor none", worded)
		}
	})
}
