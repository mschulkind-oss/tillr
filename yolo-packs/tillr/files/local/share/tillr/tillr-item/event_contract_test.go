package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr/eventcontract"
)

// TestEventContractTillrItemKinds pins the event kinds this module registers
// against its slice of the embedded contract manifest in tools/tillr/eventcontract.
func TestEventContractTillrItemKinds(t *testing.T) {
	if msg := eventcontract.Mismatch("tillr-item"); msg != "" {
		t.Fatalf("tillr-item event contract drifted; update tools/tillr/eventcontract/contract.json:\n%s", msg)
	}
}
