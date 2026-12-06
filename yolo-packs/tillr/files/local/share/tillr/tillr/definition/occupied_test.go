package definition_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func openOccupiedStore(t *testing.T, items bool) (*store.Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if items {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return s, ctx
}

func TestOccupiedStatesUnregisteredRefusesWhenItemsExist(t *testing.T) {
	definition.ResetOccupiedStatesChecker()
	defer definition.ResetOccupiedStatesChecker()
	s, ctx := openOccupiedStore(t, true)
	_, err := definition.Set(ctx, s, mustLanding(t, ctx, s))
	if err == nil || !strings.Contains(err.Error(), "no occupied-states checker") {
		t.Fatalf("Set with an items table and no checker = %v, want an explicit refusal", err)
	}
	var occ *definition.OccupiedStatesError
	if errors.As(err, &occ) {
		t.Fatalf("refusal must not be an OccupiedStatesError: %v", err)
	}
	s, ctx = openOccupiedStore(t, false)
	if _, err := definition.Set(ctx, s, mustLanding(t, ctx, s)); err != nil {
		t.Fatalf("Set with no items table and no checker failed: %v", err)
	}
}

func TestOccupiedStatesRegisteredCheckerDecides(t *testing.T) {
	definition.ResetOccupiedStatesChecker()
	defer definition.ResetOccupiedStatesChecker()
	var calls int
	fn := func(r *store.Reader, next definition.Definition) ([]string, error) {
		calls++
		return []string{"x-1 (gone)"}, nil
	}
	if err := definition.RegisterOccupiedStatesChecker("item", fn); err != nil {
		t.Fatal(err)
	}
	if err := definition.RegisterOccupiedStatesChecker("item", fn); err != nil {
		t.Fatalf("same owner registering again = %v, want a no-op", err)
	}
	if err := definition.RegisterOccupiedStatesChecker("other", fn); err == nil {
		t.Fatal("a second owner was accepted")
	}
	s, ctx := openOccupiedStore(t, true)
	_, err := definition.Set(ctx, s, mustLanding(t, ctx, s))
	var occ *definition.OccupiedStatesError
	if !errors.As(err, &occ) || len(occ.Items) != 1 || calls != 1 {
		t.Fatalf("Set = %v after %d calls, want the checker's OccupiedStatesError", err, calls)
	}
}

func mustLanding(t *testing.T, ctx context.Context, s *store.Store) []byte {
	t.Helper()
	rec, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(rec.Content)
}
