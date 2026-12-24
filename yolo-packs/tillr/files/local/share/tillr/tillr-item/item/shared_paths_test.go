package item_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

// sharedPathsRule returns the rejection rule an error carries, or "" for an error that is not
// an item rejection.
func sharedPathsRule(err error) string {
	var exit *item.ExitError
	if errors.As(err, &exit) {
		return exit.Rule
	}
	return ""
}

// sharedPathsDenyList denies vendor/legacy, the path the deny-list cases refuse.
var sharedPathsDenyList = item.DenyList{Entries: []item.DenyEntry{{Path: "vendor/legacy", Reason: "frozen vendor tree"}}}

// showSharedPaths reads an item back through Show and returns its shared_paths, decoded from
// the same payload a face prints.
func showSharedPaths(t *testing.T, s *store.Store, root, itemID string) []string {
	t.Helper()
	var shown struct {
		SharedPaths []string `json:"shared_paths"`
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		env, err := item.Show(r, itemID, root)
		if err != nil {
			return err
		}
		return json.Unmarshal(env.Payload, &shown)
	}); err != nil {
		t.Fatal(err)
	}
	return shown.SharedPaths
}

func TestSharedPathsFilingRoundTripLeavesAllowedPathsEmpty(t *testing.T) {
	root := requestRoot(t)
	s := syncStore(t)

	f := fourRequests[0].filing
	f.SharedPaths = []string{"go.mod", "tools/shared/**"}
	env, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var filed map[string]any
	if err := json.Unmarshal(env.Payload, &filed); err != nil {
		t.Fatal(err)
	}
	itemID := filed["item_id"].(string)

	if got := showSharedPaths(t, s, root, itemID); len(got) != 2 || got[0] != "go.mod" || got[1] != "tools/shared/**" {
		t.Fatalf("shared_paths after filing = %v, want [go.mod tools/shared/**]", got)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var allowed string
		if err := r.QueryRow(`SELECT allowed_paths FROM items WHERE item_id = ?`, itemID).Scan(&allowed); err != nil {
			return err
		}
		if allowed != "" {
			t.Fatalf("allowed_paths = %q after filing with shared paths, want the retired column untouched", allowed)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSharedPathsEditSetsAndClears(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)
	s := syncStore(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	f := fourRequests[0].filing
	f.At = t0
	env, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var filed map[string]any
	if err := json.Unmarshal(env.Payload, &filed); err != nil {
		t.Fatal(err)
	}
	itemID := filed["item_id"].(string)

	set := []string{"go.mod"}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{ItemID: itemID, By: "whale", At: t0.Add(time.Minute), SharedPaths: &set})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := showSharedPaths(t, s, root, itemID); len(got) != 1 || got[0] != "go.mod" {
		t.Fatalf("shared_paths after edit = %v, want [go.mod]", got)
	}

	empty := []string{}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{ItemID: itemID, By: "whale", At: t0.Add(2 * time.Minute), SharedPaths: &empty})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := showSharedPaths(t, s, root, itemID); len(got) != 0 {
		t.Fatalf("shared_paths after clearing edit = %v, want none", got)
	}
}

func TestSharedPathsRejectsMalformedGlobsAtFiling(t *testing.T) {
	root := requestRoot(t)
	s := syncStore(t)
	for _, bad := range []string{"", "/go.mod", "./go.mod", "tools/../secret", "a\\b", "tools/**x"} {
		f := fourRequests[0].filing
		f.SharedPaths = []string{bad}
		_, err := fileRequest(t, s, root, f)
		if got := sharedPathsRule(err); got != "shared-path-invalid" {
			t.Fatalf("shared path %q: rule = %q (err %v), want shared-path-invalid", bad, got, err)
		}
	}
}

func TestSharedPathsRejectsDenyListAtFilingAndEdit(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)
	s := syncStore(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	for _, denied := range []string{"vendor/legacy/api.go", "vendor/**", "vendor/*"} {
		f := fourRequests[0].filing
		f.DenyList = sharedPathsDenyList
		f.SharedPaths = []string{denied}
		if _, err := fileRequest(t, s, root, f); sharedPathsRule(err) != "denied-path" {
			t.Fatalf("filing shared path %q: rule = %q (err %v), want denied-path", denied, sharedPathsRule(err), err)
		}
	}

	f := fourRequests[0].filing
	f.At = t0
	env, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var filed map[string]any
	if err := json.Unmarshal(env.Payload, &filed); err != nil {
		t.Fatal(err)
	}
	itemID := filed["item_id"].(string)
	denied := []string{"vendor/**"}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{ItemID: itemID, By: "whale", At: t0.Add(time.Minute), SharedPaths: &denied, DenyList: sharedPathsDenyList})
		return err
	})
	if sharedPathsRule(err) != "denied-path" {
		t.Fatalf("edit shared path %q: rule = %q (err %v), want denied-path", denied[0], sharedPathsRule(err), err)
	}
	if got := showSharedPaths(t, s, root, itemID); len(got) != 0 {
		t.Fatalf("shared_paths after refused edit = %v, want none", got)
	}
}

func TestSharedPathsEditRejectsMalformedGlob(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)
	s := syncStore(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	f := fourRequests[0].filing
	f.At = t0
	env, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var filed map[string]any
	if err := json.Unmarshal(env.Payload, &filed); err != nil {
		t.Fatal(err)
	}
	itemID := filed["item_id"].(string)
	bad := []string{"../outside"}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{ItemID: itemID, By: "whale", At: t0.Add(time.Minute), SharedPaths: &bad})
		return err
	})
	if got := sharedPathsRule(err); got != "shared-path-invalid" {
		t.Fatalf("edit with %q: rule = %q (err %v), want shared-path-invalid", bad[0], got, err)
	}
}

// TestSharedPathsRejectsGlobsOverlappingDirectoryEntries refuses a glob that reaches into a
// denied directory's contents without naming the directory itself: vendor/*/api.go and
// vendor/leg*/ reach vendor/legacy, and .t?llr/state.db reaches .tillr.
func TestSharedPathsRejectsGlobsOverlappingDirectoryEntries(t *testing.T) {
	root := requestRoot(t)
	s := syncStore(t)
	denyList := item.DenyList{Entries: []item.DenyEntry{
		{Path: "vendor/legacy/", Reason: "frozen vendor tree"},
		{Path: ".tillr", Reason: "store directory"},
	}}
	for _, glob := range []string{"vendor/*/api.go", "vendor/leg*/", ".t?llr/state.db"} {
		f := fourRequests[0].filing
		f.DenyList = denyList
		f.SharedPaths = []string{glob}
		if _, err := fileRequest(t, s, root, f); sharedPathsRule(err) != "denied-path" {
			t.Fatalf("filing shared path %q: rule = %q (err %v), want denied-path", glob, sharedPathsRule(err), err)
		}
	}
}

// TestSharedPathsReadsPreV9StoreAndMigratesAdditively opens a store at schema 8, which has no
// items.shared_paths, reads an item through the read-only faces, then migrates it: the column
// arrives empty and the item's allowed_paths is untouched.
func TestSharedPathsReadsPreV9StoreAndMigratesAdditively(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	root := t.TempDir()

	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO items (item_id, title, state, updated_at, allowed_paths) VALUES ('item-old', 'Old item', 'in-queue', 1000, '["internal/**"]')`,
		`ALTER TABLE items DROP COLUMN shared_paths`,
		`DELETE FROM schema_migrations WHERE version >= 9`,
	} {
		if _, err := raw.ExecContext(ctx, stmt); err != nil {
			raw.Close()
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	rs, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		env, err := item.Show(r, "item-old", root)
		if err != nil {
			t.Fatalf("Show on a schema-8 store: %v", err)
		}
		var shown struct {
			SharedPaths []string `json:"shared_paths"`
		}
		if err := json.Unmarshal(env.Payload, &shown); err != nil {
			return err
		}
		if len(shown.SharedPaths) != 0 {
			t.Fatalf("shared_paths on a schema-8 store = %v, want none", shown.SharedPaths)
		}
		if _, err := item.ReadStored(r, "item-old", root); err != nil {
			t.Fatalf("ReadStored on a schema-8 store: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := rs.Close(); err != nil {
		t.Fatal(err)
	}

	migrated, err := store.OpenMigrated(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenMigrated: %v", err)
	}
	defer migrated.Close()
	if version, err := migrated.SchemaVersion(); err != nil || version != 10 {
		t.Fatalf("schema version = %d (%v), want 10", version, err)
	}
	if err := migrated.ReadTx(ctx, func(r *store.Reader) error {
		var shared, allowed string
		if err := r.QueryRow(`SELECT COALESCE(shared_paths, ''), allowed_paths FROM items WHERE item_id = 'item-old'`).Scan(&shared, &allowed); err != nil {
			return err
		}
		if shared != "" {
			t.Fatalf("shared_paths after migration = %q, want empty", shared)
		}
		if allowed != `["internal/**"]` {
			t.Fatalf("allowed_paths after migration = %q, want it unchanged", allowed)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
