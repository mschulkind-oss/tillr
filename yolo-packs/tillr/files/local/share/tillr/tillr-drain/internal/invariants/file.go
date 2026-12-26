package invariants

// This file is the filing: one defect item per violation, and the wait of each stalled item.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Criterion is the one criterion an invariant defect item carries.
const Criterion = "invariant-holds"

// Filing says how a defect item is made: the id prefix, the rank and seat the loop gives
// its own repair items, and who files it.
type Filing struct {
	Store   string
	Prefix  string
	Rank    string
	Seat    string
	Utility string
	Version string
	Now     time.Time
	// RepairKind is the cutoffadmission.Repair* kind every item this filing files carries. It is
	// required: a filed violation is a loop repair, and only its kind lets it pass a cutoff.
	RepairKind string
	// SeatMapped answers whether a backend policy maps the seat. A defect whose seat is
	// unmapped cannot be built, so no item waits on it: the report stands, the stall does
	// not. Nil means every seat is mapped.
	SeatMapped func(seat string) bool
}

// Filed is one violation's outcome: the defect item, whether this call created it, and
// the items now waiting on it.
type Filed struct {
	Violation Violation
	ItemID    string
	Created   bool
	Waiting   []string
}

// File files the deduplicated defect item for each violation and wires each stalled item
// to wait on it with a blocked_by edge. It writes nothing else: the state the violation
// describes is left as found. A defect item that already exists, open or finished, is
// not filed again, and an item is never wired to wait on a finished defect item.
func File(ctx context.Context, f Filing, violations []Violation) ([]Filed, error) {
	if len(violations) == 0 {
		return nil, nil
	}
	if !cutoffadmission.ValidRepairKind(f.RepairKind) {
		return nil, fmt.Errorf("invariant filing needs a known repair kind, not %q", f.RepairKind)
	}
	s, err := store.Open(ctx, f.Store, true)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var out []Filed
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		out = out[:0]
		for _, v := range violations {
			filed, err := fileOne(ctx, tx, f, v)
			if err != nil {
				return err
			}
			out = append(out, filed)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func fileOne(ctx context.Context, tx *store.Tx, f Filing, v Violation) (Filed, error) {
	id := v.ItemID(f.Prefix)
	filed := Filed{Violation: v, ItemID: id}
	var state string
	err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state)
	switch {
	case err == nil:
		if state == "landed" || state == "resolved-elsewhere" || state == "closed" {
			return filed, nil
		}
	case errors.Is(err, sql.ErrNoRows):
		payload, err := json.Marshal(map[string]any{
			"item_id":       id,
			"title":         fmt.Sprintf("make the %s invariant hold: %s", v.Kind, clip(v.Subject, 80)),
			"state":         "in-queue",
			"blocked_by":    []string{},
			"rank":          f.Rank,
			"allowed_paths": []string{},
			"seat":          f.Seat,
			"criteria": []map[string]string{{
				"criterion_id": Criterion,
				"text":         criterionText(v),
				"state":        "not-done",
			}},
		})
		if err != nil {
			return filed, err
		}
		env := record.Envelope{
			RecordVersion: 1,
			Kind:          item.RecordKind,
			ID:            "item-" + id,
			Producer:      record.Producer{System: "tillr", Utility: f.Utility, Version: f.Version},
			CreatedAt:     f.Now.UTC(),
			Payload:       payload,
		}
		if _, err := item.ApplyFiledAsRepair(ctx, tx, env, f.Utility, f.RepairKind); err != nil {
			return filed, err
		}
		filed.Created = true
	default:
		return filed, err
	}
	if f.SeatMapped != nil && !f.SeatMapped(f.Seat) {
		return filed, nil
	}
	for _, waiter := range v.Stalled {
		wired, err := wire(tx, waiter, id)
		if err != nil {
			return filed, err
		}
		if wired {
			filed.Waiting = append(filed.Waiting, waiter)
		}
	}
	return filed, nil
}

// wire records that waiter is blocked by the defect item. It is idempotent and records
// nothing for a missing, finished or self-same item, or when the defect item would
// reach the waiter (a cycle).
func wire(tx *store.Tx, waiter, defect string) (bool, error) {
	if waiter == "" || waiter == defect {
		return false, nil
	}
	var state string
	if err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, waiter).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if state != "in-queue" && state != "blocked" && state != "in-progress" {
		return false, nil
	}
	var cycle bool
	if err := tx.QueryRow(`WITH RECURSIVE reach(id) AS (SELECT ? UNION SELECT e.blocked_by FROM item_edges e JOIN reach ON e.item_id = reach.id WHERE COALESCE(NULLIF(e.kind, ''), 'blocked_by') != 'derived_from') SELECT EXISTS(SELECT 1 FROM reach WHERE id = ?)`, defect, waiter).Scan(&cycle); err != nil || cycle {
		return false, err
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, ?)`, waiter, defect, item.EdgeKindBlockedBy)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func criterionText(v Violation) string {
	return fmt.Sprintf("The %s invariant holds for %s, and the state below no longer occurs. The drain found this state and left it as found; it was observed as:\n\n%s", v.Kind, v.Subject, clip(v.Observed, 2000))
}

func clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + " [clipped]"
}
