package testseed_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/testseed"
	"github.com/mschulkind-oss/tillr/store"
)

func TestContractTestseedSeedsAllTables(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	itemID := "item-1"
	runID := "run-1"
	tokens := int64(1200)
	cost := 0.25
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := testseed.SeedRuns(tx, testseed.Run{
			RunID: runID, ItemID: &itemID, LaneID: "lane-1", Backend: "pi-build",
			State: "finished", StartedAt: 1000, FinishedAt: 2000,
			UsageTokens: &tokens, UsageCostUSD: &cost,
		}); err != nil {
			return err
		}
		if err := testseed.SeedLanes(tx, testseed.Lane{
			LaneID: "lane-1", State: "busy", RunID: &runID,
		}); err != nil {
			return err
		}
		if err := testseed.SeedReadOnlyRuns(tx, testseed.ReadOnlyRun{
			RunID: "ro-1", GroupID: "grp-1", ItemID: itemID, LaneID: "lane-1",
		}); err != nil {
			return err
		}
		return testseed.SeedQuotaPauses(tx, testseed.QuotaPause{
			RunID: runID, ItemID: itemID, LaneID: "lane-1", Backend: "pi-build",
			State: "waiting", PausedAt: 1500,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTestseedIsInitFree(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "initfree.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var tableCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('runs', 'lanes', 'read_only_runs', 'quota_pauses')`).Scan(&tableCount)
	}); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Fatalf("importing testseed registered %d run tables on store.Open; expected 0 (init-free)", tableCount)
	}

	var triggerCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name IN ('runs_sm_delete', 'lanes_sm_delete')`).Scan(&triggerCount)
	}); err != nil {
		t.Fatal(err)
	}
	if triggerCount != 0 {
		t.Fatalf("importing testseed registered %d run state-machine triggers on store.Open; expected 0 (init-free)", triggerCount)
	}
}
