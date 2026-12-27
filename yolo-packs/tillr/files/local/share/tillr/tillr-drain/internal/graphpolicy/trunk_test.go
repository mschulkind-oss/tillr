package graphpolicy

import (
	"testing"

	"github.com/mschulkind-oss/tillr/graphstore"
)

func red(check string, reads []string, item string) graphstore.TrunkRedFact {
	return graphstore.TrunkRedFact{CheckID: check, Status: graphstore.TrunkRedStatusRed, Reads: reads, RemedyItemID: item}
}

// TestWaitingRuleGraphFacts: a red check holds only a candidate that changes its declared
// inputs, names the mechanic as mover, and is not disabled or released by name.
func TestWaitingRuleGraphFacts(t *testing.T) {
	reds := []graphstore.TrunkRedFact{
		red("unit", []string{"pkg/a"}, "mech-unit"),
		red("lint", []string{"pkg/b"}, ""),
		red("whole", []string{"."}, "mech-whole"),
		red("none", nil, "mech-none"),
		{CheckID: "cleared", Status: graphstore.TrunkRedStatusCleared, Reads: []string{"pkg/a"}},
		red("off", []string{"pkg/a"}, "mech-off"),
		red("rel", []string{"pkg/a"}, "mech-rel"),
	}
	disabled := map[string]bool{"off": true}
	released := map[string]bool{"rel": true}

	got := RedChecksFor(reds, disabled, released, []string{"pkg/a/x.go"})
	if len(got) != 1 || got["unit"] != "mech-unit" {
		t.Fatalf("candidate in pkg/a: RedChecks = %v, want only unit held by mech-unit", got)
	}

	got = RedChecksFor(reds, disabled, released, []string{"pkg/c/x.go"})
	if len(got) != 0 {
		t.Fatalf("unrelated candidate held: %v", got)
	}

	got = RedChecksFor(reds, disabled, released, []string{"pkg/b/x.go", "pkg/a/y.go"})
	if len(got) != 2 || got["lint"] != DefaultMover {
		t.Fatalf("intersecting both: RedChecks = %v, want unit and lint (mover %q)", got, DefaultMover)
	}

	// The held candidate waits through row 8 and lands once the owner names the check.
	rowWait := Facts{RedChecks: RedChecksFor(reds, disabled, nil, []string{"pkg/a/x.go"})}
	if _, red := redCheck(rowWait); !red {
		t.Fatal("row 8 did not see the held check")
	}
	rel := RedChecksFor(reds, disabled, map[string]bool{"unit": true}, []string{"pkg/a/x.go"})
	if _, held := rel["unit"]; held {
		t.Fatalf("unit still held after owner release: %v", rel)
	}
	if rel["rel"] != "mech-rel" {
		t.Fatalf("unreleased check rel should still hold: %v", rel)
	}
}
