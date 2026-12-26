package land

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestNormalizeKind(t *testing.T) {
	for in, want := range map[string]string{"": KindFinal, "final": KindFinal, "early": KindEarly} {
		if got, err := NormalizeKind(in); err != nil || got != want {
			t.Errorf("NormalizeKind(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeKind("late"); err == nil {
		t.Error("accepted an unknown kind")
	}
	if err := checkLandingRequest(LandingRequest{Kind: "late"}); err == nil {
		t.Error("request check accepted an unknown kind")
	}
}

func TestRecordLandingStoresKind(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "board.sqlite3"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, c := range []struct{ run, kind, want string }{
			{"r1", "", KindFinal}, {"r2", KindEarly, KindEarly}, {"r3", KindFinal, KindFinal},
		} {
			landing := Landing{
				ItemID: "it", RunID: c.run, Kind: c.kind, Result: ResultLanded,
				BaseSHA: "base", HeadSHA: "head", TrunkBefore: "before", TrunkAfter: "after",
				GatedTree: "gated", LandedTree: "landed",
			}
			if c.want == KindFinal {
				landing.VerdictID = "verdict"
			}
			l, err := recordLanding(ctx, tx, landing, time.Now())
			if err != nil {
				return err
			}
			var got string
			if err := tx.QueryRow(`SELECT kind FROM landings WHERE landing_id = ?`, l.LandingID).Scan(&got); err != nil {
				return err
			}
			if got != c.want || l.Kind != c.want {
				t.Errorf("run %s: row kind %q, landing kind %q, want %q", c.run, got, l.Kind, c.want)
			}
		}
		if _, err := recordLanding(ctx, tx, Landing{ItemID: "it", RunID: "r4", Kind: "late"}, time.Now()); err == nil {
			t.Error("recorded an unknown kind")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOpenMigratesLandingsKind(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.sqlite3")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL, verdict_id TEXT NOT NULL, result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL, trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '', landed_tree TEXT NOT NULL DEFAULT '', conflict_paths TEXT NOT NULL DEFAULT '[]', gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0);
		INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after) VALUES ('l1','it','r','v','landed','b','h','t0','t1')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var kind string
		if err := tx.QueryRow(`SELECT kind FROM landings WHERE landing_id = 'l1'`).Scan(&kind); err != nil {
			return err
		}
		if kind != KindFinal {
			t.Errorf("migrated kind = %q, want final", kind)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
