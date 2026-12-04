package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr/eventcontract"
)

// TestEventContractTillrLandKinds pins the event kinds this module registers
// against its slice of the embedded contract manifest in tools/tillr/eventcontract.
func TestEventContractTillrLandKinds(t *testing.T) {
	t.Parallel()
	if msg := eventcontract.Mismatch("tillr-land"); msg != "" {
		t.Fatalf("tillr-land event contract drifted; update tools/tillr/eventcontract/contract.json:\n%s", msg)
	}
}
