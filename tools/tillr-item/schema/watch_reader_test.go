package schema

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestItemTableReaderPreservesSQLNullVsEmptyString(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "items.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE items (
			item_id TEXT PRIMARY KEY,
			state TEXT,
			seat TEXT,
			waiting_on TEXT,
			kind TEXT,
			updated_at INTEGER,
			event_seq INTEGER
		);
		INSERT INTO items(item_id, state, seat, waiting_on, kind, updated_at, event_seq) VALUES
			('fixer-main-null', NULL, NULL, NULL, NULL, 10, 1),
			('fixer-main-empty', '', '', '', '', 20, 2);
	`)
	if err != nil {
		t.Fatal(err)
	}

	rd := itemTableReader{}

	has, err := rd.HasItemsTable(db)
	if err != nil || !has {
		t.Fatalf("HasItemsTable = (%v, %v), want (true, nil)", has, err)
	}
	if err := rd.ProbeItems(db); err != nil {
		t.Fatalf("ProbeItems = %v", err)
	}
	if hasKind, err := rd.HasItemKind(db); err != nil || !hasKind {
		t.Fatalf("HasItemKind = (%v, %v), want (true, nil)", hasKind, err)
	}
	if hasSeq, err := rd.HasItemEventSeq(db); err != nil || !hasSeq {
		t.Fatalf("HasItemEventSeq = (%v, %v), want (true, nil)", hasSeq, err)
	}

	nullRow, ok, err := rd.GetItem(db, "fixer-main-null")
	if err != nil || !ok {
		t.Fatalf("GetItem(fixer-main-null) = (%+v, %v, %v)", nullRow, ok, err)
	}
	if nullRow.State.Valid || nullRow.Seat.Valid || nullRow.WaitingOn.Valid || nullRow.Kind.Valid {
		t.Fatalf("GetItem(null) coerced NULL to valid string: %+v", nullRow)
	}

	emptyRow, ok, err := rd.GetItem(db, "fixer-main-empty")
	if err != nil || !ok {
		t.Fatalf("GetItem(fixer-main-empty) = (%+v, %v, %v)", emptyRow, ok, err)
	}
	if !emptyRow.State.Valid || emptyRow.State.String != "" ||
		!emptyRow.Seat.Valid || emptyRow.Seat.String != "" ||
		!emptyRow.WaitingOn.Valid || emptyRow.WaitingOn.String != "" ||
		!emptyRow.Kind.Valid || emptyRow.Kind.String != "" {
		t.Fatalf("GetItem(empty) lost empty string validity: %+v", emptyRow)
	}

	all, err := rd.ListAllItems(db)
	if err != nil {
		t.Fatal(err)
	}
	if all["fixer-main-null"].WaitingOn.Valid || !all["fixer-main-empty"].WaitingOn.Valid {
		t.Fatalf("ListAllItems NULL vs empty mismatch: null=%+v empty=%+v", all["fixer-main-null"], all["fixer-main-empty"])
	}

	byIDs, err := rd.GetItems(db, []string{"fixer-main-null", "fixer-main-empty"})
	if err != nil {
		t.Fatal(err)
	}
	if byIDs["fixer-main-null"].State.Valid || byIDs["fixer-main-null"].Kind.Valid {
		t.Fatalf("GetItems(null) coerced NULL: %+v", byIDs["fixer-main-null"])
	}
	if !byIDs["fixer-main-empty"].State.Valid || !byIDs["fixer-main-empty"].Kind.Valid {
		t.Fatalf("GetItems(empty) lost empty string validity: %+v", byIDs["fixer-main-empty"])
	}

	fixers, err := rd.ListFixerItems(db, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixers) != 2 {
		t.Fatalf("len(ListFixerItems) = %d, want 2", len(fixers))
	}
	if fixers[1].WaitingOn.Valid || !fixers[0].WaitingOn.Valid {
		t.Fatalf("ListFixerItems NULL vs empty mismatch: %+v", fixers)
	}
}

func TestItemTableReaderIntakeSourcePresentAndAbsent(t *testing.T) {
	rd := itemTableReader{}

	// Store with intake_source column.
	dbWith, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "with.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbWith.Close()
	_, err = dbWith.Exec(`
		CREATE TABLE items (
			item_id TEXT PRIMARY KEY,
			state TEXT,
			seat TEXT,
			waiting_on TEXT,
			kind TEXT,
			intake_source TEXT,
			updated_at INTEGER,
			event_seq INTEGER
		);
		INSERT INTO items(item_id, state, seat, waiting_on, kind, intake_source, updated_at, event_seq) VALUES
			('item-design-a', 'blocked', 'design', NULL, 'design', 'sync-design', 10, 1),
			('item-null', 'in-queue', 'build', NULL, '', NULL, 20, 2);
	`)
	if err != nil {
		t.Fatal(err)
	}

	got, ok, err := rd.GetItem(dbWith, "item-design-a")
	if err != nil || !ok || !got.IntakeSource.Valid || got.IntakeSource.String != "sync-design" {
		t.Fatalf("GetItem(item-design-a) = (%+v, %v, %v), want intake_source=sync-design", got, ok, err)
	}
	gotNull, ok, err := rd.GetItem(dbWith, "item-null")
	if err != nil || !ok || gotNull.IntakeSource.Valid {
		t.Fatalf("GetItem(item-null) = (%+v, %v, %v), want NULL intake_source", gotNull, ok, err)
	}
	byIDs, err := rd.GetItems(dbWith, []string{"item-design-a", "item-null"})
	if err != nil || !byIDs["item-design-a"].IntakeSource.Valid || byIDs["item-design-a"].IntakeSource.String != "sync-design" || byIDs["item-null"].IntakeSource.Valid {
		t.Fatalf("GetItems intake_source mismatch: %+v, err=%v", byIDs, err)
	}
	all, err := rd.ListAllItems(dbWith)
	if err != nil || !all["item-design-a"].IntakeSource.Valid || all["item-design-a"].IntakeSource.String != "sync-design" || all["item-null"].IntakeSource.Valid {
		t.Fatalf("ListAllItems intake_source mismatch: %+v, err=%v", all, err)
	}

	// Older store without intake_source column.
	dbOld, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbOld.Close()
	_, err = dbOld.Exec(`
		CREATE TABLE items (
			item_id TEXT PRIMARY KEY,
			state TEXT,
			seat TEXT,
			waiting_on TEXT,
			updated_at INTEGER
		);
		INSERT INTO items(item_id, state, seat, waiting_on, updated_at) VALUES ('item-old', 'in-queue', 'build', NULL, 10);
	`)
	if err != nil {
		t.Fatal(err)
	}
	oldRow, ok, err := rd.GetItem(dbOld, "item-old")
	if err != nil || !ok || oldRow.IntakeSource.Valid {
		t.Fatalf("GetItem(old) = (%+v, %v, %v), want invalid IntakeSource", oldRow, ok, err)
	}
	oldByIDs, err := rd.GetItems(dbOld, []string{"item-old"})
	if err != nil || oldByIDs["item-old"].IntakeSource.Valid {
		t.Fatalf("GetItems(old) = (%+v, %v), want invalid IntakeSource", oldByIDs, err)
	}
	oldAll, err := rd.ListAllItems(dbOld)
	if err != nil || oldAll["item-old"].IntakeSource.Valid {
		t.Fatalf("ListAllItems(old) = (%+v, %v), want invalid IntakeSource", oldAll, err)
	}
}

func TestItemTableReaderSplitParentProjection(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "split.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE items(item_id TEXT PRIMARY KEY, state TEXT, seat TEXT, waiting_on TEXT, kind TEXT, updated_at INTEGER, event_seq INTEGER);
CREATE TABLE item_splits(parent_id TEXT PRIMARY KEY, statement BLOB);`); err != nil {
		t.Fatal(err)
	}
	partID := func(parent, label string) string {
		return fmt.Sprintf("item-part-%x", sha256.Sum256([]byte(parent+"\x00"+label)))
	}
	statement := `{"parts":[{"label":"required","required":true},{"label":"optional","required":false},{"label":"superseded","required":true,"replaced_by":["new"]}]}`
	if _, err := db.Exec(`INSERT INTO items(item_id,state) VALUES (?, 'blocked'), (?, 'landed')`, "parent", partID("parent", "required")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO item_splits(parent_id,statement) VALUES ('parent', ?)`, statement); err != nil {
		t.Fatal(err)
	}
	rd := itemTableReader{}
	all, err := rd.ListAllItems(db)
	if err != nil || !all["parent"].SplitPartsLanded {
		t.Fatalf("ListAllItems(parent) = %+v, %v", all["parent"], err)
	}
	byIDs, err := rd.GetItems(db, []string{"parent", partID("parent", "required")})
	if err != nil || !byIDs["parent"].SplitPartsLanded {
		t.Fatalf("GetItems(parent) = %+v, %v", byIDs["parent"], err)
	}
	row, ok, err := rd.GetItem(db, "parent")
	if err != nil || !ok || !row.SplitPartsLanded {
		t.Fatalf("GetItem(parent) = %+v, %v, %v", row, ok, err)
	}
	// A missing required part row and a split with no active required parts are both false.
	if _, err := db.Exec(`INSERT INTO items(item_id,state) VALUES ('missing-parent','blocked'), ('zero-parent','blocked'); INSERT INTO item_splits VALUES ('missing-parent', '{"parts":[{"label":"missing","required":true}]}'), ('zero-parent', '{"parts":[{"label":"optional","required":false}]}');`); err != nil {
		t.Fatal(err)
	}
	all, err = rd.ListAllItems(db)
	if err != nil || all["missing-parent"].SplitPartsLanded || all["zero-parent"].SplitPartsLanded {
		t.Fatalf("non-complete split parents: %+v, %v", all, err)
	}

	old, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := old.Exec(`CREATE TABLE items(item_id TEXT PRIMARY KEY, state TEXT, seat TEXT, waiting_on TEXT); INSERT INTO items VALUES ('ordinary','resolved-elsewhere',NULL,NULL);`); err != nil {
		t.Fatal(err)
	}
	ordinary, ok, err := rd.GetItem(old, "ordinary")
	if err != nil || !ok || ordinary.SplitPartsLanded {
		t.Fatalf("absent item_splits: %+v, %v, %v", ordinary, ok, err)
	}
}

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
		if got, err := (itemTableReader{}).HasActiveTrunkRepair(db); err != nil || got != want {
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

func TestItemTableReaderSplitPartsLandedUsesRecordedIDs(t *testing.T) {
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
		row, ok, err := (itemTableReader{}).GetItem(db, "parent")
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
