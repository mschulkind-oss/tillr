package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// An unchanged trunk tick must not rerun the housekeeping sweep, and a store
// change must run it again on the same tick.
func TestTrunkProofStepSkipsUnchangedTicksAndRunsOnChange(t *testing.T) {
	f, l := passFixture(t, "sweep-a")
	ctx := context.Background()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}

	capture := store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	unchanged := capture.Stop()
	if unchanged.Queries > 4 {
		t.Fatalf("unchanged trunk tick issued %d queries, want at most 4 (sweep skipped)", unchanged.Queries)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'fixture.changed', 'item', 'sweep-a', '{}')`)
		return err
	})
	capture = store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	changed := capture.Stop()
	if changed.Queries <= unchanged.Queries*4 {
		t.Fatalf("changed trunk tick issued %d queries, want a full sweep well above unchanged %d", changed.Queries, unchanged.Queries)
	}
}
