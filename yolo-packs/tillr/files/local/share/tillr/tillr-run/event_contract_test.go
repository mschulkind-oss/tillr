package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr/eventcontract"
)

// TestEventContractTillrRunKinds pins the event kinds this module registers
// against its slice of the embedded contract manifest in tools/tillr/eventcontract.
func TestEventContractTillrRunKinds(t *testing.T) {
	if msg := eventcontract.Mismatch("tillr-run"); msg != "" {
		t.Fatalf("tillr-run event contract drifted; update tools/tillr/eventcontract/contract.json:\n%s", msg)
	}
}
