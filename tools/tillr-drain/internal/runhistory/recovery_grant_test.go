package runhistory

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRunRecoveryGrantRecordsSupersededRunAndClearsSameMillisecondZeroSeqRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const itemID = "item-a"
	const runID = "run-item-a-a1-n1"
	at := time.UnixMilli(1700000000000).UTC()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens) VALUES (?,?,'lane-1','fixture','exited',1,?,?,'[]',0,16000000)`,
			runID, itemID, at.UnixMilli(), at.UnixMilli()); err != nil {
			return err
		}
		return RecordRunRecoveryGrant(tx, runrecovery.SettleInvestigationInput{
			ItemID:          itemID,
			RunID:           runID,
			InvestigationID: "inv-1",
		}, at)
	}); err != nil {
		t.Fatal(err)
	}

	var states map[string]CircuitBreakerState
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		states, err = ReadCircuitBreakerStatesForItems(r, []string{itemID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st := states[itemID]
	if st.Tripped {
		t.Fatalf("breaker remained tripped after same-ms zero-seq run recovery grant: %+v", st)
	}
	if st.Reset.SupersededRunID != runID {
		t.Fatalf("Reset.SupersededRunID = %q, want %q", st.Reset.SupersededRunID, runID)
	}
}
