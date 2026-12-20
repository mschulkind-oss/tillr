package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// A seat obstacle says the task exceeds the model the run was given, with the worker's own
// evidence: what it tried and what it is missing. Automatic seat escalation is removed:
// tested seat obstacles route directly to the design seat for a plan or split
// (obstacleDesignInstruction), or to the owner for generated repair items.
//
// CheckEscalate refuses any non-empty `escalate` policy entry. SeatEscalatedKind remains
// registered so historical `drain.seat-escalated` store events stay readable.

// SeatEscalatedKind is the historical event a seat obstacle wrote. Kept registered so
// historical store events remain readable.
const SeatEscalatedKind = "drain.seat-escalated"

func init() {
	if err := event.Register(SeatEscalatedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

type SeatEscalation struct {
	ItemID string `json:"item_id"`
	RunID  string `json:"run_id"`
	From   string `json:"from"`
	To     string `json:"to"`
	// Profile names the seat profile in force when the escalation was recorded.
	// An escalation applies only while that profile is in force. A row with no
	// profile (recorded before profile switching, or under --policy) applies
	// while the policy in force defines the backend it moved to.
	Profile string `json:"profile,omitempty"`
}

// AppliesTo reports whether the escalation holds under policy p.
func (e SeatEscalation) AppliesTo(p *Policy) bool {
	if e.Profile != "" {
		return p != nil && e.Profile == p.Profile
	}
	if p == nil {
		return true
	}
	_, ok := p.Backends[e.To]
	return ok
}

// NextSeatBackend answers the next backend after from in a seat's ordered policy
// list. It is deliberately generic: no model names or tier classes are embedded.
// A singleton or unmapped seat has no stronger rung.
func (p Policy) NextSeatBackend(seat, from string) string {
	if seat == "" {
		seat = "build"
	}
	list := p.SeatList(seat)
	for i, name := range list {
		if name == from {
			if i+1 < len(list) {
				return list[i+1]
			}
			return ""
		}
	}
	if len(list) > 1 && from == "" {
		return list[1]
	}
	return ""
}

// EscalationNext answers the backend after `from` on the deprecated obstacle
// escalation list that the item has not yet named a seat obstacle on.
func (p Policy) EscalationNext(seat, from string, tried map[string]bool) string {
	if seat == "" {
		seat = "build"
	}
	list := p.Escalate[seat]
	start := 0
	for i, name := range list {
		if name == from {
			start = i + 1
		}
	}
	for _, name := range list[start:] {
		if !tried[name] && name != from {
			return name
		}
	}
	return ""
}

// CheckEscalate refuses any non-empty escalate entry: automatic seat escalation is
// removed and tested seat obstacles route to the design seat.
func (p Policy) CheckEscalate() error {
	for seat, list := range p.Escalate {
		if len(list) > 0 {
			return fmt.Errorf("escalate.%s must be empty: automatic seat escalation is removed and tested seat obstacles route to the design seat", seat)
		}
	}
	return nil
}

// ReadEscalations answers every item's escalations, oldest first.
func ReadEscalations(r *store.Reader) (map[string][]SeatEscalation, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind=? ORDER BY seq`, SeatEscalatedKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]SeatEscalation{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var e SeatEscalation
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, storelog.ReadFailure(fmt.Errorf("decode %s: %w", SeatEscalatedKind, err))
		}
		if e.ItemID != "" {
			out[e.ItemID] = append(out[e.ItemID], e)
		}
	}
	return out, rows.Err()
}

// ReadEscalationsForItems reads seat escalations for the named items via events_by_object.
// SeatEscalatedKind is recorded on object_type="run" (object_id=runID), so runIDs
// must be included alongside itemIDs.
func ReadEscalationsForItems(r *store.Reader, itemIDs, runIDs []string) (map[string][]SeatEscalation, error) {
	out := map[string][]SeatEscalation{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	itemSet := make(map[string]bool, len(itemIDs))
	objectIDs := make([]string, 0, len(itemIDs)+len(runIDs))
	for _, id := range itemIDs {
		if id != "" {
			itemSet[id] = true
			objectIDs = append(objectIDs, id)
		}
	}
	objectIDs = append(objectIDs, runIDs...)
	events, err := r.EventsForObjects(0, objectIDs, SeatEscalatedKind)
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		var e SeatEscalation
		if err := json.Unmarshal(ev.Payload, &e); err != nil {
			return nil, storelog.ReadFailure(fmt.Errorf("decode %s: %w", SeatEscalatedKind, err))
		}
		if e.ItemID != "" && itemSet[e.ItemID] {
			out[e.ItemID] = append(out[e.ItemID], e)
		}
	}
	return out, nil
}

// EscalatedBackend answers the backend an item's latest escalation that holds under
// policy p moved it to, or "". An escalation recorded under another profile is skipped,
// so an item escalated on a preferred profile starts at the fallback profile's own
// backend for the seat, and escalates again on the preferred profile after switch-back.
func EscalatedBackend(escalations []SeatEscalation, p *Policy) string {
	for i := len(escalations) - 1; i >= 0; i-- {
		if escalations[i].AppliesTo(p) {
			return escalations[i].To
		}
	}
	return ""
}

// EscalateSeat records a seat obstacle's move for an item from the run's backend to the
// next one, and answers it; "" means the list is spent and the design seat is asked.
func EscalateSeat(ctx context.Context, storePath string, p *Policy, now func() time.Time, itemID, runID, seat, from string) (string, error) {
	if p == nil {
		return "", nil
	}
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	var prior []SeatEscalation
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		all, err := ReadEscalations(tx)
		prior = all[itemID]
		return err
	})
	r.Close()
	if err != nil {
		return "", err
	}
	tried := map[string]bool{from: true}
	for _, e := range prior {
		if e.AppliesTo(p) {
			tried[e.From] = true
		}
	}
	next := p.EscalationNext(seat, from, tried)
	if next == "" {
		return "", nil
	}
	return next, storelog.AppendJudgment(ctx, storePath, SeatEscalatedKind, "run", runID, SeatEscalation{ItemID: itemID, RunID: runID, From: from, To: next, Profile: p.Profile}, now().UTC())
}
