package main

import (
	"database/sql"
	"testing"
)

func TestHasActiveTrunkRepair(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(label string, want bool) {
		t.Helper()
		if got, err := (watchItemTableReader{}).HasActiveTrunkRepair(db); err != nil || got != want {
			t.Fatalf("%s: HasActiveTrunkRepair = (%v, %v), want %v", label, got, err, want)
		}
	}
	check("no items table", false)
	exec(`CREATE TABLE items(item_id TEXT PRIMARY KEY, state TEXT)`)
	exec(`INSERT INTO items VALUES ('fixer-main-1', 'in-queue')`)
	check("store without trunk_repair column", true)
	exec(`ALTER TABLE items ADD COLUMN trunk_repair INTEGER NOT NULL DEFAULT 0`)
	for _, state := range []string{"blocked", "not-started", "landed", "closed", "resolved-elsewhere"} {
		exec(`UPDATE items SET state = ?`, state)
		check("fixer "+state, false)
	}
	exec(`INSERT INTO items VALUES ('ordinary', 'in-queue', 0)`)
	check("ordinary item", false)
	exec(`INSERT INTO items VALUES ('heavy-repair-1', 'in-queue', 1)`)
	check("trunk_repair item beside a finished fixer", true)
}
