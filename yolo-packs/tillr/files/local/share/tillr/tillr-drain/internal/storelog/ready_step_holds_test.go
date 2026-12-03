package storelog

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReadyStepHoldsSchemaAndEventRegistered(t *testing.T) {
	t.Parallel()
	if _, err := event.Lookup(ReadyStepHeldKind); err != nil {
		t.Fatalf("%q not registered in event registry: %v", ReadyStepHeldKind, err)
	}

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	var cols []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`PRAGMA table_info(ready_step_holds)`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cid int
			var name, ctype string
			var notnull, pk int
			var dflt *string
			if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				return err
			}
			cols = append(cols, name)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("pragma table_info(ready_step_holds): %v", err)
	}

	want := []string{
		"item_id",
		"run_id",
		"node",
		"seat",
		"reason",
		"deferred_by",
		"contended_paths_json",
		"first_held_at",
		"last_pass_id",
	}
	if !slices.Equal(cols, want) {
		t.Fatalf("ready_step_holds columns = %v, want %v", cols, want)
	}
}
