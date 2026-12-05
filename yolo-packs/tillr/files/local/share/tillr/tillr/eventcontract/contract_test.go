package eventcontract_test

import (
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr/eventcontract"
	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

var (
	_ = loops.EventBriefReady
	_ = store.FlushSQLiteTraceAtExit
	_ = watch.LoadRules
	_ = watchlinks.ItemLinkedKind
	_ = statemachine.RefusedKind
)

// TestEventContractTillrKinds pins the store and watch kinds this module registers.
func TestEventContractTillrKinds(t *testing.T) {
	if msg := eventcontract.Mismatch("tillr"); msg != "" {
		t.Fatalf("tillr event contract drifted:\n%s", msg)
	}
}

func TestEventContractManifestShape(t *testing.T) {
	providers := eventcontract.Providers()
	for _, name := range []string{"tillr", "tillr-item", "tillr-run", "tillr-land", "tillr-drain", "tillr-gate"} {
		p, ok := providers[name]
		if !ok || len(p.Kinds) == 0 || len(p.Owners) == 0 {
			t.Errorf("provider %q missing or empty in the manifest", name)
		}
	}
	for _, kind := range []string{"gate.change", "gate.plan", "gate.shadow", "gate.verdict"} {
		if !eventcontract.Has(kind) {
			t.Errorf("manifest lacks %s", kind)
		}
	}
	all := eventcontract.Kinds()
	if !slices.IsSorted(all) {
		t.Error("Kinds must be sorted")
	}
	if eventcontract.Has("not.a.kind") {
		t.Error("Has accepted an unknown kind")
	}
}
