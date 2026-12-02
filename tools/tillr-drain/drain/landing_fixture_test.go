package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// Lock reuse loads land's registered schema. Fixtures that only exercise proof
// lookup still supply a complete row instead of replacing that schema with a
// reduced table; these rows are test data, not actual landing transactions.
func recordFixtureLanding(tx *store.Tx, itemID, runID, tip string, seq int) error {
	if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,?,'fixture-verdict','landed','fixture-base',?,'fixture-before',?,?)`, "fixture-"+itemID+runID+tip, itemID, runID, tip, tip, seq); err != nil {
		return err
	}
	var hasGated bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='run' AND object_id=?)`, candidateGatedKind, runID).Scan(&hasGated); err != nil {
		return err
	}
	if hasGated {
		return nil
	}
	return appendEffect(tx, candidateGatedKind, runID, Candidate{
		ItemID:        itemID,
		RunID:         runID,
		HeadSHA:       tip,
		WorkerSession: &WorkerSession{RunID: runID, SessionID: "sess-" + runID},
	}, time.Unix(0, 0).UTC())
}

func recordFixtureLandings(t *testing.T, storePath string, tips ...string) {
	t.Helper()
	if len(tips) == 0 {
		return
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, tip := range tips {
			if err := recordFixtureLanding(tx, "fixture-"+tip, "run-"+tip, tip, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
