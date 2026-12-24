package readystephold

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// IsTrackedReason reports whether reason is one of the ready-step pass-over
// hold reasons recorded by readystephold.
func IsTrackedReason(reason string) bool {
	switch reason {
	case drainmodel.ReasonPathHeld,
		drainmodel.ReasonAgentLimit,
		drainmodel.ReasonBackendCapped,
		drainmodel.ReasonSeatCapped,
		drainmodel.ReasonWorkCapped,
		drainmodel.ReasonNoLane,
		drainmodel.ReasonWorktreeBound,
		drainmodel.ReasonForkHeld,
		drainmodel.ReasonBackendWindow:
		return true
	default:
		return false
	}
}

// Observation describes the planner's outcome for one item on a pass.
type Observation struct {
	ItemID         string
	RunID          string
	Node           string
	Seat           string
	Backend        string
	PassID         string
	Ready          bool
	Action         string
	Reason         string
	DeferredBy     string
	ContendedPaths []string
}

// Row mirrors one row in the ready_step_holds projection table.
type Row struct {
	ItemID             string
	RunID              string
	Node               string
	Seat               string
	Reason             string
	DeferredBy         string
	ContendedPathsJSON string
	FirstHeldAt        int64
	LastPassID         string
}

// Hold describes the active ready_step_holds projection row for one item.
type Hold struct {
	ItemID         string   `json:"item_id,omitempty"`
	RunID          string   `json:"run_id,omitempty"`
	Node           string   `json:"node,omitempty"`
	Seat           string   `json:"seat,omitempty"`
	Reason         string   `json:"reason"`
	DeferredBy     string   `json:"deferred_by,omitempty"`
	ContendedPaths []string `json:"contended_paths,omitempty"`
	FirstHeldAt    int64    `json:"first_held_at"`
	LastPassID     string   `json:"last_pass_id,omitempty"`
}

// Transition describes one recorded drain.ready-step-held event for an item.
type Transition struct {
	EventSeq       int64    `json:"event_seq"`
	AtMS           int64    `json:"at_ms"`
	RunID          string   `json:"run_id,omitempty"`
	Node           string   `json:"node,omitempty"`
	Seat           string   `json:"seat,omitempty"`
	Backend        string   `json:"backend,omitempty"`
	Reason         string   `json:"reason"`
	DeferredBy     string   `json:"deferred_by,omitempty"`
	ContendedPaths []string `json:"contended_paths,omitempty"`
	PassID         string   `json:"pass_id,omitempty"`
}

// EventPayload is the JSON payload emitted for drain.ready-step-held.
type EventPayload struct {
	ItemID         string   `json:"item_id"`
	RunID          string   `json:"run_id,omitempty"`
	Node           string   `json:"node,omitempty"`
	Seat           string   `json:"seat,omitempty"`
	Backend        string   `json:"backend,omitempty"`
	Reason         string   `json:"reason"`
	DeferredBy     string   `json:"deferred_by,omitempty"`
	ContendedPaths []string `json:"contended_paths,omitempty"`
	PassID         string   `json:"pass_id,omitempty"`
}

// Delta holds the transition-only changes required for one reconciliation pass.
type Delta struct {
	Deletes []string
	Inserts []Observation
	Updates []Observation
}

// Empty reports whether the delta requires no store writes.
func (d Delta) Empty() bool {
	return len(d.Deletes) == 0 && len(d.Inserts) == 0 && len(d.Updates) == 0
}

func normalizeObservation(obs Observation) Observation {
	if len(obs.ContendedPaths) > 0 {
		paths := slices.Clone(obs.ContendedPaths)
		slices.Sort(paths)
		paths = slices.Compact(paths)
		obs.ContendedPaths = paths
	} else {
		obs.ContendedPaths = nil
	}
	return obs
}

func isActiveHold(obs Observation) bool {
	return obs.Ready && obs.Action == drainmodel.ActionHold && IsTrackedReason(obs.Reason)
}

func encodeContendedPaths(paths []string) (string, error) {
	if len(paths) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(paths)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func readExisting(r *store.Reader) (map[string]Row, error) {
	rows, err := r.Query(`SELECT item_id, run_id, node, seat, reason, deferred_by, contended_paths_json, first_held_at, last_pass_id FROM ready_step_holds`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") && strings.Contains(err.Error(), "ready_step_holds") {
			return map[string]Row{}, nil
		}
		return nil, err
	}
	defer rows.Close()

	out := map[string]Row{}
	for rows.Next() {
		var row Row
		if err := rows.Scan(&row.ItemID, &row.RunID, &row.Node, &row.Seat, &row.Reason, &row.DeferredBy, &row.ContendedPathsJSON, &row.FirstHeldAt, &row.LastPassID); err != nil {
			return nil, err
		}
		out[row.ItemID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// PlanPassDelta computes the transition-only deletes, inserts, and updates for a
// full planning pass against the current ready_step_holds table.
func PlanPassDelta(r *store.Reader, observations []Observation) (Delta, error) {
	existing, err := readExisting(r)
	if err != nil {
		return Delta{}, err
	}
	desired := make(map[string]Observation)
	for _, obs := range observations {
		if obs.ItemID == "" {
			continue
		}
		if isActiveHold(obs) {
			desired[obs.ItemID] = normalizeObservation(obs)
		} else {
			delete(desired, obs.ItemID)
		}
	}
	var delta Delta
	for itemID := range existing {
		if _, ok := desired[itemID]; !ok {
			delta.Deletes = append(delta.Deletes, itemID)
		}
	}
	sort.Strings(delta.Deletes)

	for itemID, obs := range desired {
		prev, ok := existing[itemID]
		if !ok {
			delta.Inserts = append(delta.Inserts, obs)
			continue
		}
		if prev.Reason != obs.Reason || prev.DeferredBy != obs.DeferredBy {
			delta.Updates = append(delta.Updates, obs)
		}
	}
	sort.Slice(delta.Inserts, func(i, j int) bool { return delta.Inserts[i].ItemID < delta.Inserts[j].ItemID })
	sort.Slice(delta.Updates, func(i, j int) bool { return delta.Updates[i].ItemID < delta.Updates[j].ItemID })
	return delta, nil
}

// ApplyDelta writes delta to ready_step_holds and emits drain.ready-step-held
// events for inserts and (reason, deferred_by) transitions.
func ApplyDelta(tx *store.Tx, delta Delta, at time.Time, passID string) error {
	if delta.Empty() {
		return nil
	}
	atUTC := at.UTC()
	firstHeldAt := atUTC.UnixMilli()

	if (len(delta.Inserts) > 0 || len(delta.Updates) > 0) && passID == "" {
		hasPassID := true
		for _, obs := range delta.Inserts {
			if obs.PassID == "" {
				hasPassID = false
				break
			}
		}
		if hasPassID {
			for _, obs := range delta.Updates {
				if obs.PassID == "" {
					hasPassID = false
					break
				}
			}
		}
		if !hasPassID {
			var err error
			passID, err = drainmodel.AllocateGeneration(tx)
			if err != nil {
				return err
			}
		}
	}

	for _, itemID := range delta.Deletes {
		if _, err := tx.Exec(`DELETE FROM ready_step_holds WHERE item_id = ?`, itemID); err != nil {
			return err
		}
	}

	emitEvent := func(obs Observation, effPassID string) error {
		id := obs.ItemID
		payload := EventPayload{
			ItemID:         obs.ItemID,
			RunID:          obs.RunID,
			Node:           obs.Node,
			Seat:           obs.Seat,
			Backend:        obs.Backend,
			Reason:         obs.Reason,
			DeferredBy:     obs.DeferredBy,
			ContendedPaths: obs.ContendedPaths,
			PassID:         effPassID,
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       storelog.ReadyStepHeldKind,
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    body,
			At:         atUTC,
		})
		return err
	}

	for _, obs := range delta.Inserts {
		effPassID := obs.PassID
		if effPassID == "" {
			effPassID = passID
		}
		pathsJSON, err := encodeContendedPaths(obs.ContendedPaths)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO ready_step_holds (item_id, run_id, node, seat, reason, deferred_by, contended_paths_json, first_held_at, last_pass_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			obs.ItemID, obs.RunID, obs.Node, obs.Seat, obs.Reason, obs.DeferredBy, pathsJSON, firstHeldAt, effPassID,
		); err != nil {
			return err
		}
		if err := emitEvent(obs, effPassID); err != nil {
			return err
		}
	}

	for _, obs := range delta.Updates {
		effPassID := obs.PassID
		if effPassID == "" {
			effPassID = passID
		}
		pathsJSON, err := encodeContendedPaths(obs.ContendedPaths)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE ready_step_holds SET run_id = ?, node = ?, seat = ?, reason = ?, deferred_by = ?, contended_paths_json = ?, last_pass_id = ? WHERE item_id = ?`,
			obs.RunID, obs.Node, obs.Seat, obs.Reason, obs.DeferredBy, pathsJSON, effPassID, obs.ItemID,
		); err != nil {
			return err
		}
		if err := emitEvent(obs, effPassID); err != nil {
			return err
		}
	}
	return nil
}

// ReconcilePass reconciles all items from a planning pass, doing zero writes
// when no ready_step_holds row was added, deleted, or transitioned.
func ReconcilePass(ctx context.Context, storePath string, observations []Observation, at time.Time, passID string) error {
	if storePath == "" {
		return nil
	}
	sr, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	var delta Delta
	err = sr.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		delta, err = PlanPassDelta(r, observations)
		return err
	})
	sr.Close()
	if err != nil || delta.Empty() {
		return err
	}

	sw, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer sw.Close()
	return sw.WriteTx(ctx, func(tx *store.Tx) error {
		d, err := PlanPassDelta(tx.Reader(), observations)
		if err != nil || d.Empty() {
			return err
		}
		return ApplyDelta(tx, d, at, passID)
	})
}

// PlanItemDelta computes the transition-only delta for a single item.
func PlanItemDelta(r *store.Reader, obs Observation) (Delta, error) {
	if obs.ItemID == "" {
		return Delta{}, nil
	}
	var prevReason, prevDeferredBy string
	err := r.QueryRow(`SELECT reason, deferred_by FROM ready_step_holds WHERE item_id = ?`, obs.ItemID).Scan(&prevReason, &prevDeferredBy)
	if err != nil && err != sql.ErrNoRows {
		if strings.Contains(err.Error(), "no such table") && strings.Contains(err.Error(), "ready_step_holds") {
			return Delta{}, nil
		}
		return Delta{}, err
	}
	hasRow := err == nil
	if !isActiveHold(obs) {
		if hasRow {
			return Delta{Deletes: []string{obs.ItemID}}, nil
		}
		return Delta{}, nil
	}
	norm := normalizeObservation(obs)
	if !hasRow {
		return Delta{Inserts: []Observation{norm}}, nil
	}
	if prevReason != norm.Reason || prevDeferredBy != norm.DeferredBy {
		return Delta{Updates: []Observation{norm}}, nil
	}
	return Delta{}, nil
}

// ReconcileItem reconciles one item's ready_step_holds state, doing zero writes
// when no transition or deletion is needed.
func ReconcileItem(ctx context.Context, storePath string, obs Observation, at time.Time) error {
	if storePath == "" || obs.ItemID == "" {
		return nil
	}
	sr, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	var delta Delta
	err = sr.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		delta, err = PlanItemDelta(r, obs)
		return err
	})
	sr.Close()
	if err != nil || delta.Empty() {
		return err
	}

	sw, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer sw.Close()
	return sw.WriteTx(ctx, func(tx *store.Tx) error {
		d, err := PlanItemDelta(tx.Reader(), obs)
		if err != nil || d.Empty() {
			return err
		}
		return ApplyDelta(tx, d, at, obs.PassID)
	})
}

func decodeContendedPaths(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return nil, nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(trimmed), &paths); err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}
	return paths, nil
}

// ReadHoldsForItems reads active ready_step_holds rows for the named items,
// degrading cleanly to an empty map on older stores lacking ready_step_holds.
func ReadHoldsForItems(r *store.Reader, itemIDs []string) (map[string]Hold, error) {
	out := map[string]Hold{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	rows, err := r.Query(
		`SELECT item_id, run_id, node, seat, reason, deferred_by, contended_paths_json, first_held_at, last_pass_id FROM ready_step_holds WHERE item_id IN (`+placeholders+`)`,
		args...,
	)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") && strings.Contains(err.Error(), "ready_step_holds") {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h Hold
		var pathsJSON string
		if err := rows.Scan(&h.ItemID, &h.RunID, &h.Node, &h.Seat, &h.Reason, &h.DeferredBy, &pathsJSON, &h.FirstHeldAt, &h.LastPassID); err != nil {
			return nil, err
		}
		paths, err := decodeContendedPaths(pathsJSON)
		if err != nil {
			return nil, err
		}
		h.ContendedPaths = paths
		out[h.ItemID] = h
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ReadRecentTransitionsForItems reads drain.ready-step-held transition events
// for the named items in chronological order, keeping at most limitPerItem
// most recent transitions per item when limitPerItem > 0.
func ReadRecentTransitionsForItems(r *store.Reader, itemIDs []string, limitPerItem int) (map[string][]Transition, error) {
	out := map[string][]Transition{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	args := make([]any, 0, len(itemIDs)+1)
	args = append(args, storelog.ReadyStepHeldKind)
	for _, id := range itemIDs {
		args = append(args, id)
	}
	rows, err := r.Query(
		`SELECT seq, ts, object_id, payload FROM events WHERE kind = ? AND object_type = 'item' AND object_id IN (`+placeholders+`) ORDER BY seq`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq, ts int64
		var itemID, raw string
		if err := rows.Scan(&seq, &ts, &itemID, &raw); err != nil {
			return nil, err
		}
		var payload EventPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return nil, err
		}
		out[itemID] = append(out[itemID], Transition{
			EventSeq:       seq,
			AtMS:           ts,
			RunID:          payload.RunID,
			Node:           payload.Node,
			Seat:           payload.Seat,
			Backend:        payload.Backend,
			Reason:         payload.Reason,
			DeferredBy:     payload.DeferredBy,
			ContendedPaths: payload.ContendedPaths,
			PassID:         payload.PassID,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if limitPerItem > 0 {
		for itemID, list := range out {
			if len(list) > limitPerItem {
				out[itemID] = list[len(list)-limitPerItem:]
			}
		}
	}
	return out, nil
}
