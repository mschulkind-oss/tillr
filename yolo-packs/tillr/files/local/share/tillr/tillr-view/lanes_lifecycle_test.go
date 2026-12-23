package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/schema/ddl"
	"github.com/mschulkind-oss/tillr/store"
)

// A retired lane row is history. The read-only lane readers must not show it: it is
// neither a lane in the strip nor a known lane for the pass plan.
func TestReadOnlyLaneReadersExcludeRetiredRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tillr.db")
	s, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ddl.RunDDL); err != nil {
			return err
		}
		for _, row := range []struct{ id, state, lifecycle string }{
			{"lane-1", "idle", "active"},
			{"lane-2", "idle", "draining"},
			{"lane-3", "idle", "retired"},
		} {
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, lifecycle) VALUES (?, ?, ?)`, row.id, row.state, row.lifecycle); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed lanes: %v", err)
	}
	_ = s.Close()

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer func() { _ = ro.Close() }()
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		lanes, err := readLanesWith(r, func() (map[string]bool, error) { return map[string]bool{}, nil })
		if err != nil {
			return err
		}
		got := map[string]bool{}
		for _, l := range lanes {
			got[l.LaneID] = true
		}
		if got["lane-3"] || !got["lane-1"] || !got["lane-2"] {
			t.Errorf("readLanesWith lanes = %v, want lane-1 and lane-2 without retired lane-3", got)
		}
		ids, known, _, err := passLanes(r, time.Now())
		if err != nil {
			return err
		}
		if known["lane-3"] || len(ids) != 2 {
			t.Errorf("passLanes ids = %v known[lane-3] = %v, want retired lane-3 excluded", ids, known["lane-3"])
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}
