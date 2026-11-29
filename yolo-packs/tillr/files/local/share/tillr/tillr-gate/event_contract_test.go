package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr/eventcontract"
)

// TestEventContractTillrGateKinds pins the event kinds this module registers
// against its slice of the embedded contract manifest in tools/tillr/eventcontract.
func TestEventContractTillrGateKinds(t *testing.T) {
	if msg := eventcontract.Mismatch("tillr-gate"); msg != "" {
		t.Fatalf("tillr-gate event contract drifted; update tools/tillr/eventcontract/contract.json:\n%s", msg)
	}
}
