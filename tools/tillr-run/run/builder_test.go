package run_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	_ "github.com/mschulkind-oss/tillr-run/schema"
	"github.com/mschulkind-oss/tillr/store"
)

func TestContractBuilderSeedsAllTables(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := run.SeedLanes(tx, run.SeedLane{
			LaneID: "lane-1",
		}); err != nil {
			return err
		}
		if err := run.SeedRuns(tx, run.SeedRun{
			RunID:     "run-1",
			LaneID:    "lane-1",
			StartedAt: 1000,
		}); err != nil {
			return err
		}
		if err := run.SeedReadOnlyRuns(tx, run.SeedReadOnlyRun{
			RunID:   "run-1",
			GroupID: "g-1",
			ItemID:  "item-1",
			LaneID:  "lane-1",
		}); err != nil {
			return err
		}
		return run.SeedQuotaPauses(tx, run.SeedQuotaPause{
			RunID:    "run-1",
			ItemID:   "item-1",
			LaneID:   "lane-1",
			Backend:  "pi-build",
			PausedAt: 1000,
		})
	}); err != nil {
		t.Fatal(err)
	}
}
