package main

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr/watch"
)

func init() {
	if err := watch.RegisterItemTableReader("tillr-view", viewItemTableReader{}); err != nil {
		panic(err)
	}
}

type viewItemTableReader struct{}

func (viewItemTableReader) HasItemsTable(rd watch.StateQuerier) (bool, error) {
	var n int
	err := rd.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'items'`).Scan(&n)
	return n != 0, err
}

func (viewItemTableReader) ProbeItems(rd watch.StateQuerier) error {
	rows, err := rd.Query(`SELECT state,seat,waiting_on FROM items WHERE item_id IS NULL LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

func viewHasItemCol(rd watch.StateQuerier, col string) (bool, error) {
	var has bool
	err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name = ?)`, col).Scan(&has)
	return has, err
}

func (viewItemTableReader) HasItemKind(rd watch.StateQuerier) (bool, error) {
	return viewHasItemCol(rd, "kind")
}

func (viewItemTableReader) HasItemEventSeq(rd watch.StateQuerier) (bool, error) {
	return viewHasItemCol(rd, "event_seq")
}

func (viewItemTableReader) GetItem(rd watch.StateQuerier, itemID string) (watch.ItemRow, bool, error) {
	hasKind, err := viewHasItemCol(rd, "kind")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasEventSeq, err := viewHasItemCol(rd, "event_seq")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasUpdatedAt, err := viewHasItemCol(rd, "updated_at")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasWaitingOn, err := viewHasItemCol(rd, "waiting_on")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasSeat, err := viewHasItemCol(rd, "seat")
	if err != nil {
		return watch.ItemRow{}, false, err
	}

	seatExpr := "NULL"
	if hasSeat {
		seatExpr = "seat"
	}
	waitExpr := "NULL"
	if hasWaitingOn {
		waitExpr = "waiting_on"
	}
	kindExpr := "NULL"
	if hasKind {
		kindExpr = "kind"
	}
	updExpr := "0"
	if hasUpdatedAt {
		updExpr = "COALESCE(updated_at, 0)"
	}
	seqExpr := "0"
	if hasEventSeq {
		seqExpr = "COALESCE(event_seq, 0)"
	}

	row := watch.ItemRow{ItemID: itemID}
	q := `SELECT state, ` + seatExpr + `, ` + waitExpr + `, ` + kindExpr + `, ` + updExpr + `, ` + seqExpr + ` FROM items WHERE item_id = ?`
	err = rd.QueryRow(q, itemID).Scan(&row.State, &row.Seat, &row.WaitingOn, &row.Kind, &row.UpdatedAt, &row.EventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return watch.ItemRow{}, false, nil
	}
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	return row, true, nil
}

func (viewItemTableReader) GetItems(rd watch.StateQuerier, itemIDs []string) (map[string]watch.ItemRow, error) {
	out := make(map[string]watch.ItemRow, len(itemIDs))
	if len(itemIDs) == 0 {
		return out, nil
	}
	hasKind, err := viewHasItemCol(rd, "kind")
	if err != nil {
		return nil, err
	}
	hasEventSeq, err := viewHasItemCol(rd, "event_seq")
	if err != nil {
		return nil, err
	}
	cols := "item_id, state"
	if hasKind {
		cols += ", kind"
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
		var r watch.ItemRow
		dest := []any{&r.ItemID, &r.State}
		if hasKind {
			dest = append(dest, &r.Kind)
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

func (viewItemTableReader) ListAllItems(rd watch.StateQuerier) (map[string]watch.ItemRow, error) {
	hasKind, err := viewHasItemCol(rd, "kind")
	if err != nil {
		return nil, err
	}
	hasEventSeq, err := viewHasItemCol(rd, "event_seq")
	if err != nil {
		return nil, err
	}
	cols := "item_id, state, seat, waiting_on"
	if hasKind {
		cols += ", kind"
	}
	if hasEventSeq {
		cols += ", COALESCE(event_seq, 0)"
	}
	rows, err := rd.Query(`SELECT ` + cols + ` FROM items`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]watch.ItemRow{}
	for rows.Next() {
		var r watch.ItemRow
		dest := []any{&r.ItemID, &r.State, &r.Seat, &r.WaitingOn}
		if hasKind {
			dest = append(dest, &r.Kind)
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

func (viewItemTableReader) ListFixerItems(rd watch.StateQuerier, openOnly bool) ([]watch.ItemRow, error) {
	hasWaitingOn, err := viewHasItemCol(rd, "waiting_on")
	if err != nil {
		return nil, err
	}
	hasUpdatedAt, err := viewHasItemCol(rd, "updated_at")
	if err != nil {
		return nil, err
	}
	waitExpr := "NULL"
	if hasWaitingOn {
		waitExpr = "waiting_on"
	}
	updExpr := "0"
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
	var out []watch.ItemRow
	for rows.Next() {
		var r watch.ItemRow
		if err := rows.Scan(&r.ItemID, &r.State, &r.WaitingOn, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
