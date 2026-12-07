package item_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCurrentLandingIgnoresEarlyLandings(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "board.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return land.SeedLandings(tx,
			land.SeedLanding{
				LandingID:  "l-early",
				ItemID:     "a",
				RunID:      "r1",
				Result:     land.ResultLanded,
				TrunkAfter: "c1",
				EventSeq:   1,
				Kind:       land.KindEarly,
			},
			land.SeedLanding{
				LandingID:  "l-final",
				ItemID:     "b",
				RunID:      "r2",
				Result:     land.ResultLanded,
				TrunkAfter: "c2",
				EventSeq:   2,
				Kind:       land.KindFinal,
			},
		)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if got, err := item.CurrentLanding(r, "a"); err != nil || got != nil {
			t.Errorf("early-only item: %+v, %v", got, err)
		}
		if got, err := item.CurrentLanding(r, "b"); err != nil || got == nil || got.LandingID != "l-final" {
			t.Errorf("final item: %+v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
