package drain

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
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

func TestGCStepModeSkipsUnchangedStoreAndRunsOnSeqOrFallback(t *testing.T) {
	f, l := passFixture(t, "gc-sweep-a")
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}

	capture := store.StartQueryPressureCapture()
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	unchanged := capture.Stop()
	if unchanged.Queries > 3 {
		t.Fatalf("unchanged GC tick issued %d queries, want at most 3", unchanged.Queries)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'fixture.changed', 'item', 'gc-sweep-a', '{}')`)
		return err
	})
	capture = store.StartQueryPressureCapture()
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	advanced := capture.Stop()
	if advanced.Queries <= unchanged.Queries*4 {
		t.Fatalf("advanced store GC tick issued %d queries, want a full sweep above unchanged %d", advanced.Queries, unchanged.Queries)
	}

	now = now.Add(gcSweepFallbackInterval - time.Second)
	capture = store.StartQueryPressureCapture()
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	beforeFallback := capture.Stop()
	if beforeFallback.Queries > 3 {
		t.Fatalf("GC tick issued %d queries before the 120s fallback, want the unchanged-store skip", beforeFallback.Queries)
	}

	now = now.Add(time.Second)
	capture = store.StartQueryPressureCapture()
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	fallback := capture.Stop()
	if fallback.Queries <= unchanged.Queries*4 {
		t.Fatalf("120s fallback GC tick issued %d queries, want a full sweep above unchanged %d", fallback.Queries, unchanged.Queries)
	}
}

func TestTrunkProofStepSkipsUnchangedAndReusesConflictCache(t *testing.T) {
	f, l := passFixture(t, "conflict-cache-trunk")
	ctx := context.Background()
	at := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := range 40 {
			c := item.Conflict{
				ConflictID: fmt.Sprintf("conflict-%02d", i), ItemID: "conflict-cache-trunk",
				RunID: "run-conflict-cache", Text: "fixture", WaitingOn: "design", Status: "raised",
			}
			if err := item.RecordConflict(tx, c, at.Add(time.Duration(i)*time.Second)); err != nil {
				return err
			}
		}
		return nil
	})
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'fixture.changed', 'item', 'conflict-cache-trunk', '{}')`)
		return err
	})

	capture := store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	pressure := capture.Stop()
	for _, stmt := range pressure.Statements {
		if strings.HasPrefix(stmt.SQL, "select payload from events where kind = ? order by seq") {
			t.Fatalf("trunk housekeeping reran a full conflict fold: executions=%d rows=%d", stmt.Executions, stmt.Rows)
		}
	}
}
