package lanepool

import (
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
)

func TestLiveProofBlockersPureHoldsBlockedByAndFlagsAfter(t *testing.T) {
	states := map[string]string{"a": drainmodel.StateLanded, "b": drainmodel.StateLanded}
	edges := map[string][]ItemEdge{
		"hold":  {{Target: "a", Kind: item.EdgeKindBlockedBy}},
		"flag":  {{Target: "a", Kind: item.EdgeKindAfter}},
		"clean": {{Target: "b", Kind: item.EdgeKindBlockedBy}},
	}
	holds, flags := LiveProofBlockersPure(map[string]bool{"a": true}, states, edges)
	if !reflect.DeepEqual(holds, map[string]string{"hold": drainmodel.ReasonLiveProofOwed}) {
		t.Fatalf("holds = %v", holds)
	}
	if !reflect.DeepEqual(flags, map[string][]string{"flag": {"a"}}) {
		t.Fatalf("flags = %v", flags)
	}
	holds, flags = LiveProofBlockersPure(map[string]bool{}, states, edges)
	if len(holds) != 0 || len(flags) != 0 {
		t.Fatalf("no owed proofs: holds=%v flags=%v", holds, flags)
	}
}
