package schema_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

// The occupied-states check is the item owner's; definition.SetTx delegates to it,
// so the per-kind behavior is proved here where the items table is real.
func TestSetChecksPerKindOccupiedStates(t *testing.T) {
	twoKindCharter := func(defaultKind string) []byte {
		dk := ""
		if defaultKind != "" {
			dk = fmt.Sprintf(`"default_kind": %q,`, defaultKind)
		}
		return []byte(fmt.Sprintf(`{
			"definition": "product-qa",
			"version": 1,
			%s
			"kinds": {
				"finding": {
					"states": ["in-queue", "blocked", "confirmed", "closed"],
					"ready": "in-queue",
					"blocked": "blocked",
					"closed": "closed",
					"finished": ["confirmed", "closed"],
					"transitions": [
						{"from": "in-queue", "to": "blocked"},
						{"from": "in-queue", "to": "confirmed"},
						{"from": "in-queue", "to": "closed"},
						{"from": "blocked", "to": "in-queue"},
						{"from": "blocked", "to": "closed"},
						{"from": "closed", "to": "in-queue"}
					]
				},
				"bug": {
					"states": ["in-queue", "blocked", "reported", "closed"],
					"ready": "in-queue",
					"blocked": "blocked",
					"closed": "closed",
					"finished": ["reported", "closed"],
					"transitions": [
						{"from": "in-queue", "to": "blocked"},
						{"from": "in-queue", "to": "reported"},
						{"from": "in-queue", "to": "closed"},
						{"from": "blocked", "to": "in-queue"},
						{"from": "blocked", "to": "closed"},
						{"from": "closed", "to": "in-queue"}
					]
				}
			},
			"prerequisites": [],
			"completes": "hook",
			"retention": "keep",
			"brief_template": "brief.md",
			"hooks": {"argv": ["true"], "names": ["complete-item"]}
		}`, dk))
	}

	t.Run("without-kind-column", func(t *testing.T) {
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`DROP TABLE items; CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO items(item_id, state) VALUES ('f-1', 'confirmed')`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		// Without default_kind, untyped row cannot resolve kind.
		_, err = definition.Set(ctx, s, twoKindCharter(""))
		var occ *definition.OccupiedStatesError
		if !errors.As(err, &occ) || len(occ.Items) != 1 {
			t.Fatalf("Set without default_kind = %v, want OccupiedStatesError", err)
		}
		// With default_kind=bug, 'confirmed' is not a bug state.
		_, err = definition.Set(ctx, s, twoKindCharter("bug"))
		if !errors.As(err, &occ) || len(occ.Items) != 1 {
			t.Fatalf("Set with default_kind=bug = %v, want OccupiedStatesError", err)
		}
		// With default_kind=finding, 'confirmed' is valid.
		if _, err := definition.Set(ctx, s, twoKindCharter("finding")); err != nil {
			t.Fatalf("Set with default_kind=finding failed: %v", err)
		}
	})

	t.Run("with-kind-column", func(t *testing.T) {
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`DROP TABLE items; CREATE TABLE items (item_id TEXT PRIMARY KEY, kind TEXT NOT NULL DEFAULT '', state TEXT NOT NULL)`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO items(item_id, kind, state) VALUES ('f-1', 'finding', 'confirmed'), ('b-1', 'bug', 'reported')`); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := definition.Set(ctx, s, twoKindCharter("")); err != nil {
			t.Fatalf("Set with valid per-kind states failed: %v", err)
		}
		// Now put a finding in a bug-only state and verify OccupiedStatesError.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id, kind, state) VALUES ('f-bad', 'finding', 'reported')`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		_, err = definition.Set(ctx, s, twoKindCharter(""))
		var occ *definition.OccupiedStatesError
		if !errors.As(err, &occ) || len(occ.Items) != 1 || !strings.Contains(occ.Items[0], "f-bad") {
			t.Fatalf("Set with finding in bug-only state = %v, want OccupiedStatesError naming f-bad", err)
		}
	})
}

func TestLegacyPreRankStoreMigratesItemsActiveIndex(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")

	// Create a pre-rank store (schema version 4 shape: items without rank).
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (4, 1000)`,
		`CREATE TABLE items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL, body_ref TEXT, state TEXT NOT NULL, design_doc TEXT, updated_at INTEGER NOT NULL, event_seq INTEGER NOT NULL DEFAULT 0, allowed_paths TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-old-1', 'Old active', 'in-queue', 1000), ('item-old-2', 'Old landed', 'landed', 1000)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			t.Fatalf("seeding legacy store (%s): %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// OpenMigrated must add missing columns (including rank) before creating items_active.
	s, err := store.OpenMigrated(ctx, path)
	if err != nil {
		t.Fatalf("OpenMigrated on pre-rank store failed: %v", err)
	}
	defer s.Close()

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var idxCount int
		if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='items_active'`).Scan(&idxCount); err != nil {
			return err
		}
		if idxCount != 1 {
			t.Fatalf("items_active index count = %d, want 1", idxCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
