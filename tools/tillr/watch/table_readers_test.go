package watch

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func init() {
	if err := RegisterItemTableReader("watch-test", testItemTableReader{}); err != nil {
		panic(err)
	}
	if err := RegisterWorkflowTableReader("watch-test", testWorkflowTableReader{}); err != nil {
		panic(err)
	}
}

func TestRegisterItemTableReader(t *testing.T) {
	if err := RegisterItemTableReader("", testItemTableReader{}); err == nil {
		t.Fatal("RegisterItemTableReader with empty owner = nil, want error")
	}
	if err := RegisterItemTableReader("watch-test", nil); err == nil {
		t.Fatal("RegisterItemTableReader with nil reader = nil, want error")
	}
	if err := RegisterItemTableReader("watch-test", testItemTableReader{}); err != nil {
		t.Fatalf("RegisterItemTableReader same-owner re-registration = %v, want nil", err)
	}
	if err := RegisterItemTableReader("other-owner", testItemTableReader{}); err == nil {
		t.Fatal("RegisterItemTableReader second owner = nil, want error")
	}

	tableReaderMu.Lock()
	savedOwner, savedReader := itemReaderOwner, itemTableReader
	itemReaderOwner, itemTableReader = "", nil
	tableReaderMu.Unlock()
	t.Cleanup(func() {
		tableReaderMu.Lock()
		itemReaderOwner, itemTableReader = savedOwner, savedReader
		tableReaderMu.Unlock()
	})

	if currentItemTableReader() != nil {
		t.Fatal("currentItemTableReader() != nil after reset")
	}
	if err := RegisterItemTableReader("alpha", testItemTableReader{}); err != nil {
		t.Fatalf("fresh RegisterItemTableReader(alpha) = %v, want nil", err)
	}
	if currentItemTableReader() == nil {
		t.Fatal("currentItemTableReader() == nil after registration")
	}
	if err := RegisterItemTableReader("alpha", testItemTableReader{}); err != nil {
		t.Fatalf("idempotent RegisterItemTableReader(alpha) = %v, want nil", err)
	}
	if err := RegisterItemTableReader("beta", testItemTableReader{}); err == nil || !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("conflicting RegisterItemTableReader(beta) = %v, want error naming alpha", err)
	}
}

func TestRegisterWorkflowTableReader(t *testing.T) {
	if err := RegisterWorkflowTableReader("", testWorkflowTableReader{}); err == nil {
		t.Fatal("RegisterWorkflowTableReader with empty owner = nil, want error")
	}
	if err := RegisterWorkflowTableReader("watch-test", nil); err == nil {
		t.Fatal("RegisterWorkflowTableReader with nil reader = nil, want error")
	}
	if err := RegisterWorkflowTableReader("watch-test", testWorkflowTableReader{}); err != nil {
		t.Fatalf("RegisterWorkflowTableReader same-owner re-registration = %v, want nil", err)
	}
	if err := RegisterWorkflowTableReader("other-owner", testWorkflowTableReader{}); err == nil {
		t.Fatal("RegisterWorkflowTableReader second owner = nil, want error")
	}

	tableReaderMu.Lock()
	savedOwner, savedReader := workflowReaderOwner, workflowTableReader
	workflowReaderOwner, workflowTableReader = "", nil
	tableReaderMu.Unlock()
	t.Cleanup(func() {
		tableReaderMu.Lock()
		workflowReaderOwner, workflowTableReader = savedOwner, savedReader
		tableReaderMu.Unlock()
	})

	if currentWorkflowTableReader() != nil {
		t.Fatal("currentWorkflowTableReader() != nil after reset")
	}
	if err := RegisterWorkflowTableReader("alpha", testWorkflowTableReader{}); err != nil {
		t.Fatalf("fresh RegisterWorkflowTableReader(alpha) = %v, want nil", err)
	}
	if currentWorkflowTableReader() == nil {
		t.Fatal("currentWorkflowTableReader() == nil after registration")
	}
	if err := RegisterWorkflowTableReader("alpha", testWorkflowTableReader{}); err != nil {
		t.Fatalf("idempotent RegisterWorkflowTableReader(alpha) = %v, want nil", err)
	}
	if err := RegisterWorkflowTableReader("beta", testWorkflowTableReader{}); err == nil || !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("conflicting RegisterWorkflowTableReader(beta) = %v, want error naming alpha", err)
	}
}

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

	rd := testItemTableReader{}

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

type testItemTableReader struct{}

func (testItemTableReader) HasItemsTable(rd StateQuerier) (bool, error) {
	var n int
	err := rd.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'items'`).Scan(&n)
	return n != 0, err
}

func (testItemTableReader) ProbeItems(rd StateQuerier) error {
	rows, err := rd.Query(`SELECT state,seat,waiting_on FROM items WHERE item_id IS NULL LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

func testHasItemCol(rd StateQuerier, col string) (bool, error) {
	var has bool
	err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name = ?)`, col).Scan(&has)
	return has, err
}

func (testItemTableReader) HasItemKind(rd StateQuerier) (bool, error) {
	return testHasItemCol(rd, "kind")
}

func (testItemTableReader) HasItemEventSeq(rd StateQuerier) (bool, error) {
	return testHasItemCol(rd, "event_seq")
}

func (testItemTableReader) GetItem(rd StateQuerier, itemID string) (ItemRow, bool, error) {
	hasKind, err := testHasItemCol(rd, "kind")
	if err != nil {
		return ItemRow{}, false, err
	}
	hasEventSeq, err := testHasItemCol(rd, "event_seq")
	if err != nil {
		return ItemRow{}, false, err
	}
	hasUpdatedAt, err := testHasItemCol(rd, "updated_at")
	if err != nil {
		return ItemRow{}, false, err
	}
	hasWaitingOn, err := testHasItemCol(rd, "waiting_on")
	if err != nil {
		return ItemRow{}, false, err
	}
	hasSeat, err := testHasItemCol(rd, "seat")
	if err != nil {
		return ItemRow{}, false, err
	}
	hasIntakeSource, err := testHasItemCol(rd, "intake_source")
	if err != nil {
		return ItemRow{}, false, err
	}

	seatExpr, waitExpr, kindExpr, intakeExpr, updExpr, seqExpr := "NULL", "NULL", "NULL", "NULL", "0", "0"
	if hasSeat {
		seatExpr = "seat"
	}
	if hasWaitingOn {
		waitExpr = "waiting_on"
	}
	if hasKind {
		kindExpr = "kind"
	}
	if hasIntakeSource {
		intakeExpr = "intake_source"
	}
	if hasUpdatedAt {
		updExpr = "COALESCE(updated_at, 0)"
	}
	if hasEventSeq {
		seqExpr = "COALESCE(event_seq, 0)"
	}

	row := ItemRow{ItemID: itemID}
	q := `SELECT state, ` + seatExpr + `, ` + waitExpr + `, ` + kindExpr + `, ` + intakeExpr + `, ` + updExpr + `, ` + seqExpr + ` FROM items WHERE item_id = ?`
	err = rd.QueryRow(q, itemID).Scan(&row.State, &row.Seat, &row.WaitingOn, &row.Kind, &row.IntakeSource, &row.UpdatedAt, &row.EventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return ItemRow{}, false, nil
	}
	if err != nil {
		return ItemRow{}, false, err
	}
	return row, true, nil
}

func (testItemTableReader) GetItems(rd StateQuerier, itemIDs []string) (map[string]ItemRow, error) {
	out := make(map[string]ItemRow, len(itemIDs))
	if len(itemIDs) == 0 {
		return out, nil
	}
	hasKind, err := testHasItemCol(rd, "kind")
	if err != nil {
		return nil, err
	}
	hasEventSeq, err := testHasItemCol(rd, "event_seq")
	if err != nil {
		return nil, err
	}
	hasIntakeSource, err := testHasItemCol(rd, "intake_source")
	if err != nil {
		return nil, err
	}
	cols := "item_id, state"
	if hasKind {
		cols += ", kind"
	}
	if hasIntakeSource {
		cols += ", intake_source"
	}
	if hasEventSeq {
		cols += ", COALESCE(event_seq, 0)"
	}
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	q := `SELECT ` + cols + ` FROM items WHERE item_id IN (?` + strings.Repeat(",?", len(itemIDs)-1) + `)`
	rows, err := rd.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ItemRow
		dest := []any{&r.ItemID, &r.State}
		if hasKind {
			dest = append(dest, &r.Kind)
		}
		if hasIntakeSource {
			dest = append(dest, &r.IntakeSource)
		}
		if hasEventSeq {
			dest = append(dest, &r.EventSeq)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out[r.ItemID] = r
	}
	return out, rows.Err()
}

func (testItemTableReader) ListAllItems(rd StateQuerier) (map[string]ItemRow, error) {
	hasKind, err := testHasItemCol(rd, "kind")
	if err != nil {
		return nil, err
	}
	hasEventSeq, err := testHasItemCol(rd, "event_seq")
	if err != nil {
		return nil, err
	}
	hasIntakeSource, err := testHasItemCol(rd, "intake_source")
	if err != nil {
		return nil, err
	}
	cols := "item_id, state, seat, waiting_on"
	if hasKind {
		cols += ", kind"
	}
	if hasIntakeSource {
		cols += ", intake_source"
	}
	if hasEventSeq {
		cols += ", COALESCE(event_seq, 0)"
	}
	rows, err := rd.Query(`SELECT ` + cols + ` FROM items`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ItemRow{}
	for rows.Next() {
		var r ItemRow
		dest := []any{&r.ItemID, &r.State, &r.Seat, &r.WaitingOn}
		if hasKind {
			dest = append(dest, &r.Kind)
		}
		if hasIntakeSource {
			dest = append(dest, &r.IntakeSource)
		}
		if hasEventSeq {
			dest = append(dest, &r.EventSeq)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out[r.ItemID] = r
	}
	return out, rows.Err()
}

func (testItemTableReader) ListFixerItems(rd StateQuerier, openOnly bool) ([]ItemRow, error) {
	hasWaitingOn, err := testHasItemCol(rd, "waiting_on")
	if err != nil {
		return nil, err
	}
	hasUpdatedAt, err := testHasItemCol(rd, "updated_at")
	if err != nil {
		return nil, err
	}
	waitExpr, updExpr := "NULL", "0"
	if hasWaitingOn {
		waitExpr = "waiting_on"
	}
	if hasUpdatedAt {
		updExpr = "COALESCE(updated_at, 0)"
	}
	q := `SELECT item_id, state, ` + waitExpr + `, ` + updExpr + ` FROM items WHERE item_id >= 'fixer-main-' AND item_id < 'fixer-main.'`
	if openOnly {
		q += ` AND state NOT IN ('landed', 'closed', 'resolved-elsewhere')`
	}
	q += ` ORDER BY item_id`
	rows, err := rd.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ItemRow
	for rows.Next() {
		var r ItemRow
		if err := rows.Scan(&r.ItemID, &r.State, &r.WaitingOn, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type testWorkflowTableReader struct{}

func (testWorkflowTableReader) ProbeWorkflows(rd StateQuerier) error {
	rows, err := rd.Query(`SELECT workflow FROM workflow_selections WHERE item_id IS NULL LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

func (testWorkflowTableReader) GetWorkflow(rd StateQuerier, itemID string) (string, bool, error) {
	var wf sql.NullString
	err := rd.QueryRow(`SELECT workflow FROM workflow_selections WHERE item_id = ?`, itemID).Scan(&wf)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return wf.String, wf.Valid, nil
}

func (testWorkflowTableReader) ListAllWorkflows(rd StateQuerier) (map[string]string, error) {
	rows, err := rd.Query(`SELECT item_id, workflow FROM workflow_selections`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id string
		var wf sql.NullString
		if err := rows.Scan(&id, &wf); err != nil {
			return nil, err
		}
		if wf.Valid {
			out[id] = wf.String
		}
	}
	return out, rows.Err()
}
