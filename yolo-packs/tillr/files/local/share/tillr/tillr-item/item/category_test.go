package item

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCategorySchemaAndApplyValidation(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")

	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Verify category column exists on items table.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		cols, err := itemColumns(r)
		if err != nil {
			return err
		}
		if !cols["category"] {
			t.Fatal("items table missing category column")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// Valid categories persist and round-trip.
	for _, cat := range Categories() {
		id := "item-cat-" + cat
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, err := envelopeOf(RecordKind, "item-"+id, now, itemPayload{
				ItemID:   id,
				Title:    "Item " + cat,
				State:    "in-queue",
				Category: cat,
				Criteria: []criterion{{CriterionID: "c1", Text: "passes"}},
			})
			if err != nil {
				return err
			}
			_, err = Apply(ctx, tx, env)
			return err
		}); err != nil {
			t.Fatalf("Apply(%s): %v", cat, err)
		}

		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			got, found, err := storedItem(r, id)
			if err != nil {
				return err
			}
			if !found {
				t.Fatalf("%s not found", id)
			}
			if got.Category != cat {
				t.Fatalf("%s stored category = %q, want %q", id, got.Category, cat)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Unknown non-empty category is rejected.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := envelopeOf(RecordKind, "item-bad-cat", now, itemPayload{
			ItemID:   "item-bad-cat",
			Title:    "Bad category",
			State:    "in-queue",
			Category: "bogus",
			Criteria: []criterion{{CriterionID: "c1", Text: "passes"}},
		})
		if err != nil {
			return err
		}
		_, err = Apply(ctx, tx, env)
		return err
	})
	if err == nil {
		t.Fatal("expected rejection for unknown category")
	}
	var rej *ExitError
	if !errors.As(err, &rej) || rej.Rule != "invalid-category" {
		t.Fatalf("got err %v, want ExitError(invalid-category)", err)
	}
}

func TestCategoryDeterministicClassificationAndLegacyFallback(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "state.db")

	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	// Filing paths classify deterministically when category is omitted.
	cases := []struct {
		id          string
		title       string
		seat        string
		trunkRepair bool
		paths       []string
		want        string
	}{
		{id: "fixer-main-01", title: "Main is red", seat: "mechanic", trunkRepair: true, want: CategoryFix},
		{id: "defect-01", title: "Defect in gate", want: CategoryFix},
		{id: "item-docs-01", title: "Update docs", seat: "docs", paths: []string{"docs/guide.md"}, want: CategoryDoc},
		{id: "item-maint-01", title: "Refactor store", paths: []string{"tools/tillr/store/"}, want: CategoryMaintenance},
		{id: "item-feat-01", title: "Add control room", paths: []string{"tools/tillr-view/"}, want: CategoryFeature},
	}
	for _, tc := range cases {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, err := envelopeOf(RecordKind, "item-"+tc.id, now, itemPayload{
				ItemID:       tc.id,
				Title:        tc.title,
				Seat:         tc.seat,
				TrunkRepair:  tc.trunkRepair,
				AllowedPaths: tc.paths,
				State:        "in-queue",
				Criteria:     []criterion{{CriterionID: "c1", Text: "passes"}},
			})
			if err != nil {
				return err
			}
			_, err = Apply(ctx, tx, env)
			return err
		}); err != nil {
			t.Fatalf("Apply(%s): %v", tc.id, err)
		}

		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			got, found, err := storedItem(r, tc.id)
			if err != nil {
				return err
			}
			if !found || got.Category != tc.want {
				t.Fatalf("%s category = %q (found=%v), want %q", tc.id, got.Category, found, tc.want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Historical row with empty category gets deterministic read-time fallback in ReadStored/Show.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, updated_at, category) VALUES ('item-legacy-doc', 'Legacy doc task', 'in-queue', 'docs', 1000, '')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		env, err := ReadStored(r, "item-legacy-doc", root)
		if err != nil {
			return err
		}
		var payload struct {
			Category string `json:"category"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		if payload.Category != CategoryDoc {
			t.Fatalf("legacy ReadStored category = %q, want %q", payload.Category, CategoryDoc)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Ensure record.Record kind compiles and envelope works as expected.
	_ = record.Envelope{}
}
