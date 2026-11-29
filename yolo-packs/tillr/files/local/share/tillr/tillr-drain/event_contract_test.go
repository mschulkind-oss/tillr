package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr/eventcontract"
)

// TestEventContractTillrDrainKinds pins the event kinds this module registers
// against its slice of the embedded contract manifest in tools/tillr/eventcontract.
func TestEventContractTillrDrainKinds(t *testing.T) {
	if msg := eventcontract.Mismatch("tillr-drain"); msg != "" {
		t.Fatalf("tillr-drain event contract drifted; update tools/tillr/eventcontract/contract.json:\n%s", msg)
	}
}
