package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// A build-attempt decision whose available candidate is an operator retry (D-JL38) is outside
// the stale-donor proof: it runs no lookup, so an unresolvable donor base is not an error.
// The same unresolvable donor on an automatic candidate is a phase-1 lookup error.
func TestBuildAttemptProofGateAndLookupErrors(t *testing.T) {
	ctx := context.Background()
	_, l := passFixture(t, "item-a")
	bogus := "0123456789012345678901234567890123456789"
	mk := func(origin string) Decision {
		return Decision{ItemID: "item-a", RetryCandidate: &RetryCandidate{RunID: "run-x", BaseSHA: bogus, HeadSHA: bogus, Available: true, Origin: origin}}
	}
	if proof, err := l.proveCarriedHeads(ctx, mk("operator"), bogus); err != nil || proof.anyStale() {
		t.Fatalf("operator retry proof = %+v, err %v; want exempt, no error", proof, err)
	}
	if _, err := l.proveCarriedHeads(ctx, mk("automatic"), bogus); err == nil {
		t.Fatal("automatic candidate with unresolvable donor base answered without error")
	}
	blocked := Decision{ItemID: "item-a", BlockConflict: &item.Conflict{ObjectorHeadSHA: bogus}, RetryCandidate: &RetryCandidate{RunID: "run-x", BaseSHA: bogus, HeadSHA: bogus, Available: true, Origin: "automatic"}}
	if proof, err := l.proveCarriedHeads(ctx, blocked, bogus); err != nil || proof.anyStale() {
		t.Fatalf("raised conflict proof = %+v, err %v; want out of scope, no error", proof, err)
	}
}

// Phase 2 drops only a proved-stale carried head and what travels with it.
func TestDropStaleCarriedHeadDropsOnlyProvedHeads(t *testing.T) {
	proof := carriedProof{stale: map[string]bool{"stale": true}}

	stale := StageSpec{KeptHeadSHA: "stale", KeptItemBaseSHA: "base", Continue: true}
	d := Decision{SplitDonor: &item.SplitDonor{SHA: "stale", BaseSHA: "base"}}
	dropStaleCarriedHead(&stale, &d, proof)
	if stale.KeptHeadSHA != "" || stale.KeptItemBaseSHA != "" || stale.Continue {
		t.Fatalf("stale head kept: %+v", stale)
	}
	if d.SplitDonor != nil {
		t.Fatal("stale split donor kept")
	}

	current := StageSpec{KeptHeadSHA: "current", KeptItemBaseSHA: "base", Continue: true}
	dc := Decision{SplitDonor: &item.SplitDonor{SHA: "current", BaseSHA: "base"}}
	dropStaleCarriedHead(&current, &dc, proof)
	if current.KeptHeadSHA != "current" || current.KeptItemBaseSHA != "base" || !current.Continue || dc.SplitDonor == nil {
		t.Fatalf("unproved head dropped: spec %+v decision %+v", current, dc)
	}
}
