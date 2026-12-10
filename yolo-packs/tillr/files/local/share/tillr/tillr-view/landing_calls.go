package main

import (
	"encoding/json"

	"github.com/mschulkind-oss/tillr/store"
)

// Landing-call states, as an operator reads them. A call's state is derived from its
// call.* events (reference: docs/reference/tillr-landing-call.md, Sections 3 and 4.1): the drain
// is the only writer, and this module only reads.
const (
	callStateOpen      = "open"
	callStateLanded    = "landed, proof pending"
	callStateAnswered  = "answered"
	callStateDelivered = "delivered"
	callStateClosed    = "closed"
)

// landingCallView is one landing call as the item page and the status report show it.
type landingCallView struct {
	CallID    string `json:"call_id"`
	ItemID    string `json:"item_id"`
	Tool      string `json:"tool,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// State is one of open, "landed, proof pending", answered, delivered or closed.
	State string `json:"state"`
	// Parked is true while the call is unanswered and unclosed (open, or landed with the
	// proof pending): the worker's session is suspended on the tool call.
	Parked       bool   `json:"parked"`
	OfferCommit  string `json:"offer_commit,omitempty"`
	LandedCommit string `json:"landed_commit,omitempty"`
	AnswerKind   string `json:"answer_kind,omitempty"`
	AnswerStage  string `json:"answer_stage,omitempty"`
	DeliveryForm string `json:"delivery_form,omitempty"`
	CloseReason  string `json:"close_reason,omitempty"`
	OfferedAtMS  int64  `json:"offered_at_ms"`

	landed, answered, delivered, closed bool
}

// isOpen answers whether the call counts toward the queue's open-call figure: unanswered
// and unclosed, including a landed call still waiting for the proof.
func (c landingCallView) isOpen() bool { return c.Parked }

// readLandingCalls folds every call.* event in the store into one view per call, in offer
// order. A store without an events table answers none.
func readLandingCalls(r *store.Reader) ([]landingCallView, error) {
	rows, err := r.Query(`SELECT object_id, kind, ts, payload FROM events WHERE kind IN ('call.offered', 'call.landed', 'call.answered', 'call.delivered', 'call.closed') AND object_type = 'call' ORDER BY seq`)
	if isMissingTable(err) {
		return []landingCallView{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	calls := []landingCallView{}
	index := map[string]int{}
	for rows.Next() {
		var id, kind, raw string
		var at int64
		if err := rows.Scan(&id, &kind, &at, &raw); err != nil {
			return nil, err
		}
		var p struct {
			ItemID    string `json:"item_id"`
			Tool      string `json:"tool"`
			RunID     string `json:"run_id"`
			SessionID string `json:"session_id"`
			Commit    string `json:"commit"`
			Kind      string `json:"kind"`
			Stage     string `json:"stage"`
			Form      string `json:"form"`
			Reason    string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, err
		}
		i, seen := index[id]
		if !seen {
			if kind != "call.offered" {
				continue // an event for a call whose offer this store does not hold
			}
			index[id] = len(calls)
			i = len(calls)
			calls = append(calls, landingCallView{CallID: id, ItemID: p.ItemID, State: callStateOpen, Parked: true,
				Tool: p.Tool, RunID: p.RunID, SessionID: p.SessionID, OfferCommit: p.Commit, OfferedAtMS: at})
			continue
		}
		c := &calls[i]
		switch kind {
		case "call.landed":
			c.LandedCommit, c.landed = p.Commit, true
		case "call.answered":
			c.AnswerKind, c.AnswerStage, c.answered = p.Kind, p.Stage, true
		case "call.delivered":
			c.DeliveryForm, c.delivered = p.Form, true
		case "call.closed":
			c.CloseReason, c.closed = p.Reason, true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range calls {
		c := &calls[i]
		switch {
		case c.closed:
			c.State = callStateClosed
		case c.delivered:
			c.State = callStateDelivered
		case c.answered:
			c.State = callStateAnswered
		case c.landed:
			c.State = callStateLanded
		default:
			c.State = callStateOpen
		}
		c.Parked = c.State == callStateOpen || c.State == callStateLanded
	}
	return calls, nil
}

// callsForItem is the item's calls in offer order; never nil, so the JSON is a list.
func callsForItem(calls []landingCallView, itemID string) []landingCallView {
	out := []landingCallView{}
	for _, c := range calls {
		if c.ItemID == itemID {
			out = append(out, c)
		}
	}
	return out
}

// openLandingCalls is the queue-wide count of calls that are open or landed with the
// proof pending.
func openLandingCalls(calls []landingCallView) int {
	n := 0
	for _, c := range calls {
		if c.isOpen() {
			n++
		}
	}
	return n
}

// parkedOnCall answers whether any of the calls leaves the item's session suspended.
func parkedOnCall(calls []landingCallView) bool {
	return openLandingCalls(calls) > 0
}
