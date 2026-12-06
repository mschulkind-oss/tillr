package schema

import (
	"database/sql"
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
