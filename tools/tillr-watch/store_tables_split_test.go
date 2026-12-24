package main

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

func TestSplitPartsLandedUsesRecordedIDs(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "split.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	legacy := fmt.Sprintf("item-part-%x", sha256.Sum256([]byte("parent\x00old")))
	if _, err := db.Exec(`CREATE TABLE items(item_id TEXT PRIMARY KEY, state TEXT, seat TEXT, waiting_on TEXT);
CREATE TABLE item_splits(parent_id TEXT PRIMARY KEY, statement BLOB);
INSERT INTO items(item_id,state) VALUES (?, 'landed'), ('item-part-build-cache', 'landed'), ('parent', 'blocked');
INSERT INTO item_splits VALUES ('parent', '{"parts":[{"label":"old","required":true},{"label":"new","item_id":"item-part-build-cache","required":true}]}')`, legacy); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		row, ok, err := (watchItemTableReader{}).GetItem(db, "parent")
		if err != nil || !ok || row.SplitPartsLanded != want {
			t.Fatalf("GetItem(parent) = %+v, %v, %v; want SplitPartsLanded=%v", row, ok, err, want)
		}
	}
	check(true)
	if _, err := db.Exec(`UPDATE items SET state='in-queue' WHERE item_id='item-part-build-cache'`); err != nil {
		t.Fatal(err)
	}
	check(false)
}
