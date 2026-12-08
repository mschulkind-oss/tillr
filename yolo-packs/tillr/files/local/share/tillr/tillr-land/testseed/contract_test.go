package testseed_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-land/testseed"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestContractTestseedSeedsAllTables(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := testseed.SeedLandings(tx, testseed.Landing{
			LandingID: "land-1", ItemID: "item-1", RunID: "run-1", VerdictID: "v-1",
			Result: "landed", BaseSHA: "aaa", HeadSHA: "bbb", TrunkBefore: "aaa", TrunkAfter: "ccc",
			GatedTree: "ddd", LandedTree: "ddd", EventSeq: 1,
		}); err != nil {
			return err
		}
		return testseed.SeedLandingClaims(tx, testseed.LandingClaim{
			RunID: "run-2", ItemID: "item-2", BaseRef: "refs/heads/main",
			HeadSHA: "eee", CommitSHA: "fff", TrunkBefore: "ccc", ClaimedAt: 1000,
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
		return r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('landings', 'landing_claims')`).Scan(&tableCount)
	}); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Fatalf("importing testseed registered %d land tables on store.Open; expected 0 (init-free)", tableCount)
	}

	if _, err := event.Lookup("land.landing"); err == nil {
		t.Fatal(`importing testseed registered event "land.landing" via init(); expected init-free`)
	}
}
