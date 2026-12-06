package schema_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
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
