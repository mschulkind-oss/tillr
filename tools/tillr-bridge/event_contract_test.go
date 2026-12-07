package main

import (
	"testing"

	_ "github.com/mschulkind-oss/tillr-bridge/outbox"
	"github.com/mschulkind-oss/tillr/eventcontract"
)

// TestEventContractTillrBridgeKinds pins the event kinds registered by
// tillr-bridge against its slice of tools/tillr/eventcontract/contract.json.
func TestEventContractTillrBridgeKinds(t *testing.T) {
	if msg := eventcontract.Mismatch("tillr-bridge"); msg != "" {
		t.Fatalf("tillr-bridge event contract drifted; update tools/tillr/eventcontract/contract.json:\n%s", msg)
	}
}
