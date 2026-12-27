package drain

import (
	"encoding/json"
	"testing"
)

// faultPayloadCause marshals f the way the drain emits drain.item-fault and returns its cause field.
func faultPayloadCause(t *testing.T, f ItemFault) string {
	t.Helper()
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := withFaultCause(raw, f)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		Cause *string `json:"cause"`
	}
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	if fields.Cause == nil {
		t.Fatalf("payload has no cause field: %s", payload)
	}
	return *fields.Cause
}

// Two items whose fault details differ only in item IDs, run IDs, hashes, and numbers carry one
// cause, so the watch folds them into one episode (D-TW-FBC1).
func TestItemFaultCauseIgnoresIdentityAndNumbers(t *testing.T) {
	a := ItemFault{ItemID: "item-alpha", RunID: "run-1", Reason: ReasonSettleFailed,
		Detail: "settle: merge conflict in file 12 at abc123def0 for item-alpha run-1"}
	b := ItemFault{ItemID: "item-beta", RunID: "run-22", Reason: ReasonSettleFailed,
		Detail: "settle: merge conflict in file 98 at fe0099aa11 for item-beta run-22"}

	ca, cb := faultPayloadCause(t, a), faultPayloadCause(t, b)
	if ca == "" {
		t.Fatal("non-empty detail gave an empty cause")
	}
	if ca != cb {
		t.Fatalf("causes differ: %q vs %q", ca, cb)
	}
}

// A different reason, or a different failure, gives a different cause, so those faults stay apart.
func TestItemFaultCauseSeparatesDifferentFailures(t *testing.T) {
	base := ItemFault{ItemID: "item-alpha", Reason: ReasonSettleFailed, Detail: "settle: merge conflict"}
	other := ItemFault{ItemID: "item-alpha", Reason: ReasonSettleFailed, Detail: "settle: gate timed out"}
	otherReason := base
	otherReason.Reason = ReasonCandidateMismatch

	if faultPayloadCause(t, base) == faultPayloadCause(t, other) {
		t.Fatal("different failures share a cause")
	}
	if faultPayloadCause(t, base) == faultPayloadCause(t, otherReason) {
		t.Fatal("different reasons share a cause")
	}
}

// An empty detail gives an empty cause, which the watch never folds.
func TestItemFaultCauseEmptyDetailIsEmpty(t *testing.T) {
	f := ItemFault{ItemID: "item-alpha", Reason: ReasonSettleFailed}
	if got := faultPayloadCause(t, f); got != "" {
		t.Fatalf("empty detail cause = %q, want empty", got)
	}
}
