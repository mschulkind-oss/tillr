package main_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestAfterEdgesRetiredOnCLIAndApply(t *testing.T) {
	db := filepath.Join(scratch(t, "after-retired"), "board.sqlite3")
	for _, id := range []string{"dep-a", "target"} {
		it := base(id, "item "+id)
		if code, out := apply(t, db, envelope(t, "item.record", "setup-"+id, it)); code != 0 {
			t.Fatalf("apply %s: %d: %s", id, code, out)
		}
	}

	// --add-after is retired from tillr-item dep.
	code, out := run(t, "dep", "--store", db, "--item", "target", "--add-after", "dep-a")
	if code == 0 {
		t.Fatalf("dep --add-after unexpectedly succeeded: %s", out)
	}

	// apply refuses creating a new after edge.
	withAfter := base("with-after", "item with after")
	withAfter.After = []string{"dep-a"}
	code, out = apply(t, db, envelope(t, "item.record", "apply-after", withAfter))
	if code != 1 || decode(t, out).Payload.Rule != "edge-after-retired" {
		t.Fatalf("apply with after: %d: %s", code, out)
	}

	// --after-item is retired from tillr-item request.
	path, _ := placeFixture(t, "a")
	root := scratch(t, "request-after-retired")
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "tillr", "workflows", "planned-build@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "config/tillr/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config/tillr/workflows/planned-build@v1.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	reqCode, reqOut := requestRun(t, "Retired after-item flag.\n",
		"--store", path, "--root", root,
		"--title", "Retired flag",
		"--after-item", "0",
	)
	if reqCode == 0 {
		t.Fatalf("request --after-item unexpectedly succeeded: %s", reqOut)
	}
}

func TestAfterEdgesLegacyRowsToleratedOnReadAndRemove(t *testing.T) {
	db := filepath.Join(scratch(t, "after-legacy-rows"), "board.sqlite3")
	for _, id := range []string{"first", "second"} {
		it := base(id, id+" item")
		if code, out := apply(t, db, envelope(t, "item.record", "s-"+id, it)); code != 0 {
			t.Fatalf("apply %s: %d: %s", id, code, out)
		}
	}
	// Seed a legacy kind='after' edge directly in SQLite.
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('second', 'first', 'after')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	// show and list read the legacy after edge cleanly; show -> apply round-trip preserves it.
	code, shown := run(t, "show", "--store", db, "--item", "second")
	if code != 0 {
		t.Fatalf("show second: %d: %s", code, shown)
	}
	if !strings.Contains(string(shown), `"after":["first"]`) {
		t.Fatalf("show missing legacy after: %s", shown)
	}
	if code, out := apply(t, db, string(shown)); code != 0 {
		t.Fatalf("show->apply round-trip on legacy after item failed: %d: %s", code, out)
	}

	items := listItems(t, db)
	want := []listedItem{
		{ItemID: "first", Title: "first item", State: "not-started", BlockedBy: []string{}, UpdatedAt: "2026-11-10T00:00:00Z"},
		{ItemID: "second", Title: "second item", State: "not-started", BlockedBy: []string{}, After: []string{"first"}, UpdatedAt: "2026-11-10T00:00:00Z"},
	}
	if !slices.EqualFunc(items, want, func(a, b listedItem) bool {
		return a.ItemID == b.ItemID && a.Title == b.Title && a.State == b.State &&
			slices.Equal(a.BlockedBy, b.BlockedBy) && slices.Equal(a.After, b.After) && a.UpdatedAt == b.UpdatedAt
	}) {
		t.Fatalf("list = %+v, want %+v", items, want)
	}

	// dep --remove removes the legacy after edge cleanly.
	code, out := run(t, "dep", "--store", db, "--item", "second", "--remove", "first", "--now", "2026-11-26T10:02:00Z")
	if code != 0 {
		t.Fatalf("dep remove legacy after: %d: %s", code, out)
	}
	got := decode(t, out)
	if len(got.Payload.BlockedBy) != 0 || len(got.Payload.After) != 0 {
		t.Fatalf("after remove legacy: blocked_by=%v after=%v", got.Payload.BlockedBy, got.Payload.After)
	}
}

func TestAfterEdgesLegacyStoreWithoutKind(t *testing.T) {
	db := filepath.Join(scratch(t, "after-legacy"), "legacy.sqlite3")
	it42 := base("item_042", "blocker")
	if code, out := apply(t, db, envelope(t, "item.record", "s1", it42)); code != 0 {
		t.Fatalf("apply item_042: %d: %s", code, out)
	}
	it43 := base("item_043", "dependent")
	it43.BlockedBy = []string{"item_042"}
	if code, out := apply(t, db, envelope(t, "item.record", "s2", it43)); code != 0 {
		t.Fatalf("apply item_043: %d: %s", code, out)
	}

	// Simulate a legacy store whose item_edges table predates the kind column.
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE item_edges_old (item_id TEXT NOT NULL, blocked_by TEXT NOT NULL, PRIMARY KEY (item_id, blocked_by));
		INSERT INTO item_edges_old SELECT item_id, blocked_by FROM item_edges;
		DROP TABLE item_edges;
		ALTER TABLE item_edges_old RENAME TO item_edges;`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	code, out := run(t, "show", "--store", db, "--item", "item_043")
	if code != 0 {
		t.Fatalf("legacy show: %d: %s", code, out)
	}
	if !strings.Contains(string(out), `"blocked_by":["item_042"]`) {
		t.Fatalf("legacy show missing blocked_by: %s", out)
	}

	// Reopening via store.Open migrates the column automatically.
	s, err := store.Open(context.Background(), db, false)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	code, out = run(t, "dep", "--store", db, "--item", "item_043", "--remove", "item_042")
	if code != 0 {
		t.Fatalf("dep remove after migration: %d: %s", code, out)
	}
}
