package main

import (
	"reflect"
	"testing"
)

// TestLiveProofFlagsOrderCriteriaNaturally checks that a blocker's failed live-proof flags come
// back in c<N> order (c1, c2, c10, c16) even when the snapshot lists them out of order.
func TestLiveProofFlagsOrderCriteriaNaturally(t *testing.T) {
	t.Parallel()
	edges := map[string][]storeEdge{"item-live": {{ItemID: "item-live", BlockedBy: "blocker-live", Kind: edgeKindBlockedBy}}}
	var failed []liveProofFlag
	for _, id := range []string{"c16", "c10", "c2", "c1"} {
		failed = append(failed, liveProofFlag{BlockerID: "blocker-live", CriterionID: id, Status: "failed"})
	}
	live := liveProofSnapshot{FailedByItem: map[string][]liveProofFlag{"blocker-live": failed}}
	got := transitiveLiveProofFlags(edges, "item-live", live)
	var order []string
	for _, f := range got {
		order = append(order, f.CriterionID)
	}
	if want := []string{"c1", "c2", "c10", "c16"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("live proof flag order = %v, want %v", order, want)
	}
}
