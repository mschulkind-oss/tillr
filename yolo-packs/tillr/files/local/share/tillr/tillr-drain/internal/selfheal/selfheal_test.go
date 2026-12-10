package selfheal

import (
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
)

func TestMarshalItemFaultPayloadStampsBuildHash(t *testing.T) {
	t.Parallel()
	raw, err := MarshalItemFaultPayload(runhistory.ItemFault{
		ItemID: "item-1",
		Reason: runhistory.ReasonSettleFailed,
		Detail: "boom",
	}, "abc123456789")
	if err != nil {
		t.Fatalf("MarshalItemFaultPayload: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got[drainBuildHashField] != "abc123456789" {
		t.Fatalf("%s = %v, want abc123456789", drainBuildHashField, got[drainBuildHashField])
	}
}

func TestMarshalItemFaultPayloadSkipsNonSettleFault(t *testing.T) {
	t.Parallel()
	raw, err := MarshalItemFaultPayload(runhistory.ItemFault{
		ItemID: "item-1",
		Reason: "other-reason",
	}, "abc123456789")
	if err != nil {
		t.Fatalf("MarshalItemFaultPayload: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := got[drainBuildHashField]; ok {
		t.Fatalf("unexpected %s on non-settle fault", drainBuildHashField)
	}
}
