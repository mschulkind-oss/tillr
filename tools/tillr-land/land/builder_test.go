package land_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSeedLandingsAndClaims(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := land.SeedLandings(tx,
			land.SeedLanding{
				LandingID:  "land-1",
				ItemID:     "item-1",
				RunID:      "run-1",
				TrunkAfter: "sha-1",
				EventSeq:   1,
			},
			land.SeedLanding{
				LandingID:     "land-2",
				ItemID:        "item-1",
				RunID:         "run-2",
				Result:        land.ResultSquashConflict,
				Kind:          land.KindEarly,
				ConflictPaths: []string{"a.txt"},
				EventSeq:      2,
			},
		); err != nil {
			return err
		}
		return land.SeedLandingClaims(tx, land.SeedLandingClaim{
			RunID:  "run-3",
			ItemID: "item-1",
		})
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var result, kind, conflicts string
		if err := r.QueryRow(`SELECT result, kind, conflict_paths FROM landings WHERE landing_id = 'land-2'`).Scan(&result, &kind, &conflicts); err != nil {
			return err
		}
		if result != land.ResultSquashConflict || kind != land.KindEarly || conflicts != `["a.txt"]` {
			t.Fatalf("got (%q, %q, %q)", result, kind, conflicts)
		}
		var state string
		if err := r.QueryRow(`SELECT state FROM landing_claims WHERE run_id = 'run-3'`).Scan(&state); err != nil {
			return err
		}
		if state != land.LandingStatePrepared {
			t.Fatalf("claim state = %q, want %q", state, land.LandingStatePrepared)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return land.ClearLandingClaims(tx, "run-3")
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM landing_claims`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("remaining claims = %d, want 0", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
