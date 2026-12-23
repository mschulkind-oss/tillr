package lanestate

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/schema/ddl"
	"github.com/mschulkind-oss/tillr/store"
)

// seedLanes writes lane rows into a fresh store at path, migrated to the current schema.
func seedLanes(t *testing.T, path string, rows [][4]string) {
	t.Helper()
	ctx := context.Background()
	s, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = s.Close() }()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ddl.RunDDL); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM lanes`); err != nil {
			return err
		}
		for _, r := range rows {
			var runID any
			if r[2] != "" {
				runID = r[2]
			}
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, run_id, lifecycle) VALUES (?, ?, ?, ?)`, r[0], r[1], runID, r[3]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed lanes: %v", err)
	}
}

func readStatus(t *testing.T, path string) (PoolStatus, PoolStatus) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer func() { _ = s.Close() }()
	var ord, exp PoolStatus
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		ord, exp, err = Status(r)
		return err
	}); err != nil {
		t.Fatalf("status: %v", err)
	}
	return ord, exp
}

// A migrated store counts active lanes, names each draining lane's reason, and leaves
// retired rows and desk lanes out of every count.
func TestStatusMigratedStoreExcludesRetiredAndNamesReasons(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tillr.db")
	seedLanes(t, path, [][4]string{
		{"lane-1", "leased", "run-a", "active"},
		{"lane-2", "idle", "", "active"},
		{"lane-3", "leased", "run-b", "draining"},
		{"lane-4", "idle", "", "retired"},
		{"express-1", "idle", "", "active"},
		{"express-2", "idle", "", "draining"},
		{"express-3", "idle", "", "retired"},
		{"desk-docs", "idle", "", "active"},
	})
	ord, exp := readStatus(t, path)
	if ord.Active != 2 {
		t.Errorf("ordinary active = %d, want 2 (retired lane-4 excluded)", ord.Active)
	}
	if exp.Active != 1 {
		t.Errorf("express active = %d, want 1 (retired express-3 excluded)", exp.Active)
	}
	if len(ord.Draining) != 1 || ord.Draining[0].LaneID != "lane-3" || ord.Draining[0].Reason != RetainRunning {
		t.Errorf("ordinary draining = %+v, want lane-3 running", ord.Draining)
	}
	if len(exp.Draining) != 1 || exp.Draining[0].LaneID != "express-2" || exp.Draining[0].Reason != RetainWorkflow {
		t.Errorf("express draining = %+v, want express-2 finishing a workflow", exp.Draining)
	}
}

// A store that predates lanes.lifecycle reads every lane as active and runs no migration.
func TestStatusLegacyStoreWithoutLifecycleColumnReadsActive(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tillr.db")
	seedLanes(t, path, [][4]string{
		{"lane-1", "leased", "run-a", "active"},
		{"lane-2", "idle", "", "active"},
	})
	s, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`ALTER TABLE lanes DROP COLUMN lifecycle`)
		return err
	}); err != nil {
		t.Fatalf("drop lifecycle column: %v", err)
	}
	_ = s.Close()

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer func() { _ = ro.Close() }()
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		has, err := LifecycleColumn(r)
		if err != nil {
			return err
		}
		if has {
			t.Errorf("LifecycleColumn = true on a store without the column")
		}
		return nil
	}); err != nil {
		t.Fatalf("introspect: %v", err)
	}
	ord, exp := readStatus(t, path)
	if ord.Active != 2 || len(ord.Draining) != 0 || exp.Active != 0 {
		t.Errorf("legacy status = ordinary %+v express %+v, want 2 active, none draining", ord, exp)
	}
}
