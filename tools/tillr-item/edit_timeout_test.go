package main_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// --timeout stores the item's own wall timeout and 0 clears it; neither touches the stored
// workflow selection. Refused values leave the item unchanged.
func TestEditCLITimeout(t *testing.T) {
	path, s, root, ids := editFixture(t)
	id := ids[0]
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS workflow_selections(item_id TEXT PRIMARY KEY, workflow TEXT, source TEXT, graph TEXT)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, source, graph) VALUES (?, 'bench@v1', 'block', '{}')`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	edit := func(value string) (int, string) {
		code, out := run(t, "edit", "--store", path, "--root", root, "--item", id, "--timeout", value,
			"--by", "whale", "--why", "multi-arm benchmark", "--now", "2026-12-05T11:00:00Z")
		return code, string(out)
	}
	stored := func() (ms, history int) {
		t.Helper()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT timeout_ms, (SELECT COUNT(*) FROM item_edit_history WHERE item_id = items.item_id) FROM items WHERE item_id = ?`, id).Scan(&ms, &history)
		}); err != nil {
			t.Fatal(err)
		}
		return ms, history
	}

	if code, out := edit("3h"); code != 0 {
		t.Fatalf("edit --timeout 3h: %d %s", code, out)
	}
	if ms, n := stored(); ms != 10800000 || n != 1 {
		t.Fatalf("timeout_ms = %d with %d audit rows, want 10800000 and 1", ms, n)
	}
	if code, out := run(t, "show", "--store", path, "--item", id); code != 0 || !strings.Contains(string(out), `"timeout_ms":10800000`) {
		t.Fatalf("show: %d %s", code, out)
	}
	for _, bad := range []string{"-1h", "500ms", "1500ms"} {
		if code, out := edit(bad); code == 0 {
			t.Fatalf("edit --timeout %s accepted: %s", bad, out)
		}
	}
	if ms, n := stored(); ms != 10800000 || n != 1 {
		t.Fatalf("after refusals timeout_ms = %d with %d audit rows", ms, n)
	}
	if code, out := edit("0"); code != 0 {
		t.Fatalf("edit --timeout 0: %d %s", code, out)
	}
	if ms, _ := stored(); ms != 0 {
		t.Fatalf("cleared timeout_ms = %d, want 0", ms)
	}
	var selections int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM workflow_selections WHERE item_id = ?`, id).Scan(&selections)
	}); err != nil {
		t.Fatal(err)
	}
	if selections != 1 {
		t.Fatalf("clearing the timeout left %d workflow selections, want 1", selections)
	}
}
