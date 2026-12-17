package item

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	HoldStateActive     = "active"
	HoldStateCleared    = "cleared"
	HoldStateSuperseded = "superseded"
)

const (
	HoldCauseDependency     = "dependency"
	HoldCauseConflictDesign = "conflict-design"
	HoldCauseConflictOwner  = "conflict-owner"
	HoldCauseTrunkRed       = "trunk-red"
	HoldCauseGateStall      = "gate-stall"
	HoldCauseItemFault      = "item-fault"
	HoldCauseBackendWindow  = "backend-window"
)

var validHoldCauses = []string{
	HoldCauseDependency,
	HoldCauseConflictDesign,
	HoldCauseConflictOwner,
	HoldCauseTrunkRed,
	HoldCauseGateStall,
	HoldCauseItemFault,
	HoldCauseBackendWindow,
}

func init() {
	if err := statemachine.RegisterMachine("item-holds", "hold", DeclaredHoldMachine()); err != nil {
		panic(err)
	}
}

// HoldRecord describes one row in the holds table.
type HoldRecord struct {
	HoldID              string
	ItemID              string
	State               string
	Generation          int64
	Cause               string
	AuthorizedMover     string
	ReleasePredicate    string
	ReleaseAfterAttempt int64
	ReleaseTipSHA       string
	InputDigest         string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// RecordHold records a new active hold, superseding any existing active hold on the same
// (item_id, cause). It enforces typed causes and non-empty authorized_mover.
func RecordHold(tx *store.Tx, h HoldRecord, at time.Time) (string, error) {
	if h.ItemID == "" {
		return "", fmt.Errorf("hold: item_id is required")
	}
	if !slices.Contains(validHoldCauses, h.Cause) {
		return "", fmt.Errorf("hold: invalid cause %q", h.Cause)
	}
	if h.AuthorizedMover == "" {
		return "", fmt.Errorf("hold: authorized_mover is required")
	}
	// Supersede any active hold for the same (item_id, cause).
	rows, err := tx.Query(`SELECT hold_id, generation FROM holds WHERE item_id = ? AND cause = ? AND state = ?`,
		h.ItemID, h.Cause, HoldStateActive)
	if err != nil {
		return "", err
	}
	type activeRow struct {
		id  string
		gen int64
	}
	var toSupersede []activeRow
	for rows.Next() {
		var r activeRow
		if err := rows.Scan(&r.id, &r.gen); err != nil {
			rows.Close()
			return "", err
		}
		toSupersede = append(toSupersede, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()
	for _, r := range toSupersede {
		if err := statemachine.TransitionTx(tx, DeclaredHoldMachine(), statemachine.Request{
			ID: r.id, From: HoldStateActive, To: HoldStateSuperseded, ExpectedGen: r.gen, At: at,
		}); err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE holds SET updated_at = ? WHERE hold_id = ?`, at.UnixMilli(), r.id); err != nil {
			return "", err
		}
	}

	holdID := h.HoldID
	if holdID == "" {
		var seq int64
		if err := tx.QueryRow(`SELECT coalesce(max(rowid), 0) + 1 FROM holds`).Scan(&seq); err != nil {
			return "", err
		}
		holdID = fmt.Sprintf("hold-%s-%s-%d-%d", h.ItemID, h.Cause, at.UnixNano(), seq)
	}
	ms := at.UnixMilli()
	if _, err := tx.Exec(`INSERT INTO holds (
		hold_id, item_id, state, generation, cause, authorized_mover,
		release_predicate, release_after_attempt, release_tip_sha, input_digest,
		created_at, updated_at
	) VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?)`,
		holdID, h.ItemID, HoldStateActive, h.Cause, h.AuthorizedMover,
		h.ReleasePredicate, h.ReleaseAfterAttempt, h.ReleaseTipSHA, h.InputDigest,
		ms, ms,
	); err != nil {
		return "", err
	}
	return holdID, nil
}

// ClearHold transitions an active hold to cleared if mover matches authorized_mover
// and (when input_digest is set, except for a conflict-owner hold) newInputDigest differs
// from the recorded input_digest.
func ClearHold(tx *store.Tx, holdID, mover, newInputDigest string, at time.Time) error {
	var state, authMover, inputDigest, cause string
	var gen int64
	err := tx.QueryRow(`SELECT state, generation, authorized_mover, input_digest, cause FROM holds WHERE hold_id = ?`, holdID).
		Scan(&state, &gen, &authMover, &inputDigest, &cause)
	if errors.Is(err, sql.ErrNoRows) {
		return &statemachine.RefusalError{
			Table:  "holds",
			Req:    statemachine.Request{ID: holdID, From: HoldStateActive, To: HoldStateCleared, At: at},
			Reason: "hold not found",
		}
	}
	if err != nil {
		return err
	}
	if state != HoldStateActive {
		return &statemachine.RefusalError{
			Table:  "holds",
			Req:    statemachine.Request{ID: holdID, From: state, To: HoldStateCleared, ExpectedGen: gen, At: at},
			Reason: fmt.Sprintf("hold is %s, not active", state),
		}
	}
	if authMover != "" && mover != authMover {
		return &statemachine.RefusalError{
			Table:  "holds",
			Req:    statemachine.Request{ID: holdID, From: HoldStateActive, To: HoldStateCleared, ExpectedGen: gen, At: at},
			Reason: fmt.Sprintf("mover %q is not authorized (expected %q)", mover, authMover),
		}
	}
	// A conflict-owner hold clears on settlement even when its input is unchanged: the
	// unchanged-digest rule only prevents re-raising a duplicate (CheckRepeatInputDigest).
	if cause != HoldCauseConflictOwner && inputDigest != "" && newInputDigest == inputDigest {
		return &statemachine.RefusalError{
			Table:  "holds",
			Req:    statemachine.Request{ID: holdID, From: HoldStateActive, To: HoldStateCleared, ExpectedGen: gen, At: at},
			Reason: "changed input digest required before clearing repeated hold",
		}
	}
	if err := statemachine.TransitionTx(tx, DeclaredHoldMachine(), statemachine.Request{
		ID: holdID, From: HoldStateActive, To: HoldStateCleared, ExpectedGen: gen, At: at,
	}); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE holds SET updated_at = ? WHERE hold_id = ?`, at.UnixMilli(), holdID)
	return err
}

// CheckRepeatInputDigest refuses re-dispatch or repeated refusal/conflict when an active hold
// for (itemID, cause) already recorded the same input_digest.
func CheckRepeatInputDigest(r *store.Reader, itemID, cause, newInputDigest string) error {
	if newInputDigest == "" {
		return nil
	}
	var holdID, digest string
	err := r.QueryRow(`SELECT hold_id, input_digest FROM holds WHERE item_id = ? AND cause = ? AND state = ? ORDER BY created_at DESC LIMIT 1`,
		itemID, cause, HoldStateActive).Scan(&holdID, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if digest != "" && digest == newInputDigest {
		return &statemachine.RefusalError{
			Table:  "holds",
			Req:    statemachine.Request{ID: holdID, From: HoldStateActive, To: HoldStateActive},
			Reason: fmt.Sprintf("item %s already has active %s hold %s with unchanged input digest %s", itemID, cause, holdID, digest),
		}
	}
	return nil
}

// ClearTrunkRedHolds clears active trunk-red holds whose release_tip_sha is an ancestor of
// (or equal to) currentTipSHA.
func ClearTrunkRedHolds(tx *store.Tx, currentTipSHA string, isDescendant func(ancestor, descendant string) (bool, error), at time.Time) (int, error) {
	rows, err := tx.Query(`SELECT hold_id, generation, release_tip_sha FROM holds WHERE cause = ? AND state = ?`,
		HoldCauseTrunkRed, HoldStateActive)
	if err != nil {
		return 0, err
	}
	type redRow struct {
		id     string
		gen    int64
		tipSHA string
	}
	var active []redRow
	for rows.Next() {
		var r redRow
		if err := rows.Scan(&r.id, &r.gen, &r.tipSHA); err != nil {
			rows.Close()
			return 0, err
		}
		active = append(active, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	cleared := 0
	for _, r := range active {
		ok := r.tipSHA == "" || r.tipSHA == currentTipSHA
		if !ok && isDescendant != nil {
			ok, err = isDescendant(r.tipSHA, currentTipSHA)
			if err != nil {
				return cleared, err
			}
		}
		if !ok {
			continue
		}
		if err := statemachine.TransitionTx(tx, DeclaredHoldMachine(), statemachine.Request{
			ID: r.id, From: HoldStateActive, To: HoldStateCleared, ExpectedGen: r.gen, At: at,
		}); err != nil {
			return cleared, err
		}
		if _, err := tx.Exec(`UPDATE holds SET updated_at = ? WHERE hold_id = ?`, at.UnixMilli(), r.id); err != nil {
			return cleared, err
		}
		cleared++
	}
	return cleared, nil
}

// ClearActiveHoldsByCause clears any active holds for (itemID, cause) using ClearHold.
func ClearActiveHoldsByCause(tx *store.Tx, itemID, cause, mover, newInputDigest string, at time.Time) error {
	rows, err := tx.Query(`SELECT hold_id FROM holds WHERE item_id = ? AND cause = ? AND state = ?`,
		itemID, cause, HoldStateActive)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		if err := ClearHold(tx, id, mover, newInputDigest, at); err != nil {
			return err
		}
	}
	return nil
}

// clearActiveHoldsOnTerminal clears every active hold on an item that reached a
// terminal state, so closed or resolved items do not retain stale active holds.
func clearActiveHoldsOnTerminal(r *store.Reader, tx *store.Tx, itemID string, at time.Time) error {
	have, err := hasReaderTable(r, "holds")
	if err != nil || !have {
		return err
	}
	rows, err := tx.Query(`SELECT hold_id, generation FROM holds WHERE item_id = ? AND state = ? ORDER BY hold_id`,
		itemID, HoldStateActive)
	if err != nil {
		return Internalf("reading active holds of %s: %v", itemID, err)
	}
	type activeHold struct {
		id  string
		gen int64
	}
	var active []activeHold
	for rows.Next() {
		var h activeHold
		if err := rows.Scan(&h.id, &h.gen); err != nil {
			rows.Close()
			return Internalf("reading active holds of %s: %v", itemID, err)
		}
		active = append(active, h)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Internalf("reading active holds of %s: %v", itemID, err)
	}
	rows.Close()
	for _, h := range active {
		if err := statemachine.TransitionTx(tx, DeclaredHoldMachine(), statemachine.Request{
			ID: h.id, From: HoldStateActive, To: HoldStateCleared, ExpectedGen: h.gen, At: at,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE holds SET updated_at = ? WHERE hold_id = ?`, at.UnixMilli(), h.id); err != nil {
			return Internalf("clearing active hold %s of %s: %v", h.id, itemID, err)
		}
	}
	return nil
}

// UpdateTitle updates an item's title inside the owning item package.
func UpdateTitle(tx *store.Tx, itemID, title string) error {
	res, err := tx.Exec(`UPDATE items SET title = ? WHERE item_id = ?`, title, itemID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("item: UpdateTitle %q affected %d rows, want 1", itemID, n)
	}
	return nil
}

// UpdateAllowedPaths updates an item's allowed_paths inside the owning item package.
func UpdateAllowedPaths(tx *store.Tx, itemID, allowedPathsJSON string) error {
	res, err := tx.Exec(`UPDATE items SET allowed_paths = ? WHERE item_id = ?`, allowedPathsJSON, itemID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("item: UpdateAllowedPaths %q affected %d rows, want 1", itemID, n)
	}
	return nil
}
