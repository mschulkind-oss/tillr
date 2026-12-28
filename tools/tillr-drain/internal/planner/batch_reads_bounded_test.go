package planner

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

func setupInputDecisionFrontierFixture(tb testing.TB, terminalCount, activeCount int) (*store.Store, []string) {
	tb.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(tb.TempDir(), "tillr.db"), true)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = st.Close() })
	activeIDs := make([]string, activeCount)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < activeCount; i++ {
			itemID := fmt.Sprintf("item-active-%02d", i)
			activeIDs[i] = itemID
			if _, err := tx.Exec(`INSERT INTO items (item_id,title,state,seat,rank,design_doc,updated_at) VALUES (?,?,'in-queue','build','0','docs/design/frontier.md',1)`, itemID, itemID); err != nil {
				return err
			}
		}
		for i := 0; i < terminalCount; i++ {
			itemID := activeIDs[i%activeCount]
			runID := fmt.Sprintf("run-terminal-%04d", i)
			if _, err := tx.Exec(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES (?,?,'lane-1','pi','exited',1,2)`, runID, itemID); err != nil {
				return err
			}
			if err := runhistory.AppendEffect(tx, runhistory.InputRecordedKind, runID, map[string]any{"decision": map[string]any{"item_id": itemID}}, time.Unix(int64(i+10), 0)); err != nil {
				return err
			}
		}
		for i := 0; i < activeCount; i++ {
			runID := fmt.Sprintf("run-active-%02d", i)
			itemID := activeIDs[i]
			if _, err := tx.Exec(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES (?,?,'lane-1','pi','running',1,0)`, runID, itemID); err != nil {
				return err
			}
			if err := runhistory.AppendEffect(tx, runhistory.InputRecordedKind, runID, map[string]any{"decision": map[string]any{"item_id": itemID}}, time.Unix(int64(1000+i), 0)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatal(err)
	}
	return st, activeIDs
}

func benchmarkInputDecisionFrontier(b *testing.B, terminalCount int) {
	st, activeIDs := setupInputDecisionFrontierFixture(b, terminalCount, 5)
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		runIDs, err := readOpenRunIDs(r, activeIDs)
		if err != nil {
			b.Fatal(err)
		}
		capture := store.StartQueryPressureCapture()
		start := time.Now()
		for i := 0; i < b.N; i++ {
			activeRunIDs, err := filterActiveRunIDs(r, runIDs)
			if err != nil {
				b.Fatal(err)
			}
			decisions, err := ReadInputDecisionsForRuns(r, activeRunIDs)
			if err != nil {
				b.Fatal(err)
			}
			if len(decisions) != 5 {
				b.Fatalf("active decisions = %d, want 5", len(decisions))
			}
		}
		elapsed := time.Since(start)
		snapshot := capture.Stop()
		b.ReportMetric(float64(snapshot.Rows)/float64(b.N), "sql-rows/op")
		b.ReportMetric(float64(elapsed.Nanoseconds())/float64(b.N), "ns/op")
		b.ReportAllocs()
		return nil
	}); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkReadInputDecisionsActiveFrontier1x(b *testing.B) {
	benchmarkInputDecisionFrontier(b, 50)
}

func BenchmarkReadInputDecisionsActiveFrontier10x(b *testing.B) {
	benchmarkInputDecisionFrontier(b, 500)
}

func TestInputDecisionFrontierMatchesActiveRuns(t *testing.T) {
	for _, terminalCount := range []int{50, 500} {
		t.Run(fmt.Sprintf("terminal-%d", terminalCount), func(t *testing.T) {
			st, activeIDs := setupInputDecisionFrontierFixture(t, terminalCount, 5)
			if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
				runIDs, err := readOpenRunIDs(r, activeIDs)
				if err != nil {
					return err
				}
				activeRunIDs, err := filterActiveRunIDs(r, runIDs)
				if err != nil {
					return err
				}
				decisions, err := ReadInputDecisionsForRuns(r, activeRunIDs)
				if err != nil {
					return err
				}
				if len(decisions) != 5 {
					t.Fatalf("active decisions = %d, want 5", len(decisions))
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
