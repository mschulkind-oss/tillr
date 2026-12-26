package unrelatedstop

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Kind is the event recorded once, when the stop's defect item is filed.
const Kind = "drain.dispatch-stop"

// Criterion is the one criterion the defect item carries.
const Criterion = "failure-fixed"

func init() {
	if err := event.Register(Kind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// Stop is one failure that holds two unrelated items.
type Stop struct {
	Stage string `json:"stage"`
	Error string `json:"error"`
	// Items are the first two held items with disjoint allowed paths.
	Items []string `json:"items"`
	// DefectItem is the item whose landing releases the stop.
	DefectItem string `json:"defect_item"`
	// Filed is false until the defect item exists.
	Filed bool `json:"-"`
}

// DefectItemID is the defect item for a stage and normalized error: the defect prefix,
// "unrelated-" and twelve hex digits of the digest of both, so a third item held by the
// same failure joins the one item.
func DefectItemID(stage, errText string) string {
	sum := sha256.Sum256([]byte(stage + "\x00" + errText))
	return fmt.Sprintf("%sunrelated-%x", drainmodel.DefectItemPrefix, sum[:6])
}

// Line is the one line that says dispatch is stopped, why, and what releases it.
func (s Stop) Line() string {
	return fmt.Sprintf("dispatch stopped: %s failure %q holds %s and %s; defect item %s releases it",
		s.Stage, s.Error, s.Items[0], s.Items[1], s.DefectItem)
}

type held struct {
	id      string
	allowed []string
}

// Find answers the stop in force, or nil. It reads the latest cause statement of each
// item that is still waiting in the queue: two items with the same stage and error and no
// shared allowed path make a stop. An item with no allowed paths is never unrelated to
// another, and a stop whose defect item is finished is over.
func Find(ctx context.Context, r *store.Reader) (*Stop, error) {
	declared, err := definition.ForReader(r)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(`SELECT e.payload, COALESCE(i.allowed_paths, '[]'), i.state
		FROM events e JOIN items i ON i.item_id = e.object_id
		WHERE e.kind = ? AND e.object_type = 'item'
		AND e.seq = (SELECT MAX(seq) FROM events WHERE kind = e.kind AND object_type = 'item' AND object_id = e.object_id)
		ORDER BY e.seq`, holdcause.Kind)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil, nil
		}
		return nil, err
	}
	groups := map[[2]string][]held{}
	var order [][2]string
	for rows.Next() {
		var payload, fence, state string
		if err := rows.Scan(&payload, &fence, &state); err != nil {
			rows.Close()
			return nil, err
		}
		if state != "in-queue" || declared.Parsed.IsFinished(state) {
			continue
		}
		var s holdcause.Statement
		var allowed []string
		if json.Unmarshal([]byte(payload), &s) != nil || s.Stage == "" || s.Error == "" || s.ItemID == "" {
			continue
		}
		if json.Unmarshal([]byte(fence), &allowed) != nil || len(allowed) == 0 || drainmodel.IsDefectItem(s.ItemID) {
			continue
		}
		key := [2]string{s.Stage, s.Error}
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}
		groups[key] = append(groups[key], held{s.ItemID, allowed})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, key := range order {
		items := groups[key]
		for i := range items {
			for j := i + 1; j < len(items); j++ {
				if fixer.PathsOverlap(items[i].allowed, items[j].allowed) {
					continue
				}
				stop := Stop{Stage: key[0], Error: key[1], Items: []string{items[i].id, items[j].id}, DefectItem: DefectItemID(key[0], key[1])}
				var defectState string
				switch err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, stop.DefectItem).Scan(&defectState); {
				case err == nil:
					if declared.Parsed.IsFinished(defectState) {
						continue
					}
					stop.Filed = true
				case errors.Is(err, sql.ErrNoRows):
				default:
					return nil, err
				}
				return &stop, nil
			}
		}
	}
	return nil, nil
}

// Filing says who files the defect item and how it ranks.
type Filing struct {
	Store, Rank, Seat, Utility, Version string
	Now                                 time.Time
}

// File files the stop's defect item and records the stop, once. It files nothing when the
// item already exists, whichever state it is in.
func File(ctx context.Context, f Filing, s Stop) (bool, error) {
	st, err := store.Open(ctx, f.Store, true)
	if err != nil {
		return false, err
	}
	defer st.Close()
	created := false
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		created = false
		var state string
		switch err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, s.DefectItem).Scan(&state); {
		case err == nil:
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		payload, err := json.Marshal(map[string]any{
			"item_id":       s.DefectItem,
			"title":         fmt.Sprintf("fix the %s failure that held %s and %s", s.Stage, s.Items[0], s.Items[1]),
			"state":         "in-queue",
			"blocked_by":    []string{},
			"rank":          f.Rank,
			"allowed_paths": []string{},
			"seat":          f.Seat,
			"criteria": []map[string]string{{
				"criterion_id": Criterion,
				"text":         CriterionText(s),
				"state":        "not-done",
			}},
		})
		if err != nil {
			return err
		}
		env := record.Envelope{
			RecordVersion: 1, Kind: item.RecordKind, ID: "item-" + s.DefectItem,
			Producer:  record.Producer{System: "tillr", Utility: f.Utility, Version: f.Version},
			CreatedAt: f.Now.UTC(), Payload: payload,
		}
		if _, err := item.ApplyFiledAsRepair(ctx, tx, env, f.Utility, cutoffadmission.RepairDefect); err != nil {
			return err
		}
		body, err := json.Marshal(s)
		if err != nil {
			return err
		}
		id := s.DefectItem
		if _, err := tx.Append(event.Event{Kind: Kind, ObjectType: "item", ObjectID: &id, Payload: body, At: f.Now}); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}

// CriterionText names the stage, the normalized error and both held items.
func CriterionText(s Stop) string {
	items := append([]string(nil), s.Items...)
	sort.Strings(items)
	return fmt.Sprintf("The %s failure %q no longer holds work. It held %s and %s, whose allowed paths share no file, so the cause is more likely the tooling than either item. The loop dispatches nothing new until this item lands.",
		s.Stage, s.Error, items[0], items[1])
}
