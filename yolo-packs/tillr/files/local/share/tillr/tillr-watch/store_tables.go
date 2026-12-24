package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr/watch"
)

func init() {
	if err := watch.RegisterItemTableReader("tillr-watch", watchItemTableReader{}); err != nil {
		panic(err)
	}
	if err := watch.RegisterWorkflowTableReader("tillr-watch", watchWorkflowTableReader{}); err != nil {
		panic(err)
	}
}

func markSplitPartsLanded(rd watch.StateQuerier, parents map[string]watch.ItemRow, loadedStates map[string]sql.NullString) error {
	if len(parents) == 0 {
		return nil
	}
	var exists bool
	if err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='item_splits')`).Scan(&exists); err != nil || !exists {
		return err
	}
	args := make([]any, 0, len(parents))
	for id := range parents {
		args = append(args, id)
	}
	query := `SELECT parent_id, statement FROM item_splits WHERE parent_id IN (?` + strings.Repeat(",?", len(args)-1) + `)`
	queryArgs := args
	rows, err := rd.Query(query, queryArgs...)
	if err != nil {
		return err
	}
	defer rows.Close()
	partsByParent := make(map[string][]string, len(parents))
	partIDs := make(map[string]struct{})
	for rows.Next() {
		var parentID string
		var statement []byte
		if err := rows.Scan(&parentID, &statement); err != nil {
			rows.Close()
			return err
		}
		if _, wanted := parents[parentID]; !wanted {
			continue
		}
		var split struct {
			Parts []struct {
				Label      string   `json:"label"`
				ItemID     string   `json:"item_id"`
				Required   *bool    `json:"required"`
				ReplacedBy []string `json:"replaced_by"`
			} `json:"parts"`
		}
		if err := json.Unmarshal(statement, &split); err != nil {
			rows.Close()
			return err
		}
		for _, part := range split.Parts {
			if part.Required == nil || !*part.Required || len(part.ReplacedBy) != 0 {
				continue
			}
			id := part.ItemID
			if id == "" {
				id = fmt.Sprintf("item-part-%x", sha256.Sum256([]byte(parentID+"\x00"+part.Label)))
			}
			partsByParent[parentID] = append(partsByParent[parentID], id)
			partIDs[id] = struct{}{}
		}
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr != nil {
		return rowsErr
	}
	if closeErr != nil {
		return closeErr
	}
	if loadedStates == nil && len(partIDs) != 0 {
		ids := make([]string, 0, len(partIDs))
		args := make([]any, 0, len(partIDs))
		for id := range partIDs {
			ids = append(ids, id)
			args = append(args, id)
		}
		stateRows, err := rd.Query(`SELECT item_id, state FROM items WHERE item_id IN (?`+strings.Repeat(",?", len(args)-1)+`)`, args...)
		if err != nil {
			return err
		}
		defer stateRows.Close()
		loadedStates = make(map[string]sql.NullString, len(ids))
		for stateRows.Next() {
			var id string
			var state sql.NullString
			if err := stateRows.Scan(&id, &state); err != nil {
				stateRows.Close()
				return err
			}
			loadedStates[id] = state
		}
		rowsErr := stateRows.Err()
		closeErr := stateRows.Close()
		if rowsErr != nil {
			return rowsErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	for parentID, partIDs := range partsByParent {
		if len(partIDs) == 0 {
			continue
		}
		allLanded := true
		for _, id := range partIDs {
			state, ok := loadedStates[id]
			if !ok || !state.Valid || state.String != "landed" {
				allLanded = false
				break
			}
		}
		row := parents[parentID]
		row.SplitPartsLanded = allLanded
		parents[parentID] = row
	}
	return nil
}

type watchItemTableReader struct{}

func (watchItemTableReader) HasItemsTable(rd watch.StateQuerier) (bool, error) {
	var n int
	err := rd.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'items'`).Scan(&n)
	return n != 0, err
}

func (watchItemTableReader) ProbeItems(rd watch.StateQuerier) error {
	rows, err := rd.Query(`SELECT state,seat,waiting_on FROM items WHERE item_id IS NULL LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

func watchHasItemCol(rd watch.StateQuerier, col string) (bool, error) {
	var has bool
	err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name = ?)`, col).Scan(&has)
	return has, err
}

func watchHasItemIndex(rd watch.StateQuerier, index string) (bool, error) {
	var has bool
	err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name=? AND tbl_name='items')`, index).Scan(&has)
	return has, err
}

func (watchItemTableReader) HasItemKind(rd watch.StateQuerier) (bool, error) {
	return watchHasItemCol(rd, "kind")
}

func (watchItemTableReader) HasItemEventSeq(rd watch.StateQuerier) (bool, error) {
	return watchHasItemCol(rd, "event_seq")
}

func (watchItemTableReader) GetItem(rd watch.StateQuerier, itemID string) (watch.ItemRow, bool, error) {
	hasKind, err := watchHasItemCol(rd, "kind")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasEventSeq, err := watchHasItemCol(rd, "event_seq")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasUpdatedAt, err := watchHasItemCol(rd, "updated_at")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasWaitingOn, err := watchHasItemCol(rd, "waiting_on")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasSeat, err := watchHasItemCol(rd, "seat")
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	hasIntakeSource, err := watchHasItemCol(rd, "intake_source")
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
	intakeExpr := "NULL"
	if hasIntakeSource {
		intakeExpr = "intake_source"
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
	q := `SELECT state, ` + seatExpr + `, ` + waitExpr + `, ` + kindExpr + `, ` + intakeExpr + `, ` + updExpr + `, ` + seqExpr + ` FROM items WHERE item_id = ?`
	err = rd.QueryRow(q, itemID).Scan(&row.State, &row.Seat, &row.WaitingOn, &row.Kind, &row.IntakeSource, &row.UpdatedAt, &row.EventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return watch.ItemRow{}, false, nil
	}
	if err != nil {
		return watch.ItemRow{}, false, err
	}
	rows := map[string]watch.ItemRow{itemID: row}
	if err := markSplitPartsLanded(rd, rows, nil); err != nil {
		return watch.ItemRow{}, false, err
	}
	return rows[itemID], true, nil
}

func (watchItemTableReader) GetItems(rd watch.StateQuerier, itemIDs []string) (map[string]watch.ItemRow, error) {
	out := make(map[string]watch.ItemRow, len(itemIDs))
	if len(itemIDs) == 0 {
		return out, nil
	}
	hasKind, err := watchHasItemCol(rd, "kind")
	if err != nil {
		return nil, err
	}
	hasEventSeq, err := watchHasItemCol(rd, "event_seq")
	if err != nil {
		return nil, err
	}
	hasIntakeSource, err := watchHasItemCol(rd, "intake_source")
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
	for rows.Next() {
		var r watch.ItemRow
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
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr != nil {
		return nil, rowsErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if err := markSplitPartsLanded(rd, out, nil); err != nil {
		return nil, err
	}
	return out, nil
}

func (watchItemTableReader) ListAllItems(rd watch.StateQuerier) (map[string]watch.ItemRow, error) {
	hasKind, err := watchHasItemCol(rd, "kind")
	if err != nil {
		return nil, err
	}
	hasEventSeq, err := watchHasItemCol(rd, "event_seq")
	if err != nil {
		return nil, err
	}
	hasIntakeSource, err := watchHasItemCol(rd, "intake_source")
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
	table := "items"
	if indexed, err := watchHasItemIndex(rd, "items_active"); err != nil {
		return nil, err
	} else if indexed {
		table = "items INDEXED BY items_active"
	}
	rows, err := rd.Query(`SELECT ` + cols + ` FROM ` + table + ` WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')`)
	if err != nil {
		return nil, err
	}
	out := map[string]watch.ItemRow{}
	for rows.Next() {
		var r watch.ItemRow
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
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr != nil {
		return nil, rowsErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if err := markSplitPartsLanded(rd, out, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// HasActiveTrunkRepair reports whether a drain-filed trunk repair can still move: a
// best-effort repair carries trunk_repair, a trunk fixer only its fixer-main- id.
// Blocked, not-started, and finished items are not active.
func (watchItemTableReader) HasActiveTrunkRepair(rd watch.StateQuerier) (bool, error) {
	hasItems, err := watchItemTableReader{}.HasItemsTable(rd)
	if err != nil || !hasItems {
		return false, err
	}
	hasTrunkRepair, err := watchHasItemCol(rd, "trunk_repair")
	if err != nil {
		return false, err
	}
	repair := `item_id >= 'fixer-main-' AND item_id < 'fixer-main.'`
	if hasTrunkRepair {
		repair += ` OR trunk_repair = 1`
	}
	var active bool
	err = rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere') AND state NOT IN ('blocked', 'not-started') AND (` + repair + `))`).Scan(&active)
	return active, err
}

func (watchItemTableReader) ListFixerItems(rd watch.StateQuerier, openOnly bool) ([]watch.ItemRow, error) {
	hasWaitingOn, err := watchHasItemCol(rd, "waiting_on")
	if err != nil {
		return nil, err
	}
	hasUpdatedAt, err := watchHasItemCol(rd, "updated_at")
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
	table := "items"
	if openOnly {
		if indexed, err := watchHasItemIndex(rd, "items_active"); err != nil {
			return nil, err
		} else if indexed {
			table = "items INDEXED BY items_active"
		}
	}
	q := `SELECT item_id, state, ` + waitExpr + `, ` + updExpr + ` FROM ` + table + ` WHERE item_id >= 'fixer-main-' AND item_id < 'fixer-main.'`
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

type watchWorkflowTableReader struct{}

func (watchWorkflowTableReader) ProbeWorkflows(rd watch.StateQuerier) error {
	rows, err := rd.Query(`SELECT workflow FROM workflow_selections WHERE item_id IS NULL LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

func (watchWorkflowTableReader) GetWorkflow(rd watch.StateQuerier, itemID string) (string, bool, error) {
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

func (watchWorkflowTableReader) ListAllWorkflows(rd watch.StateQuerier) (map[string]string, error) {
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
