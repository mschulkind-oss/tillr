package statemachine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Event kinds the package appends, owned by the "statemachine" utility.
const (
	TransitionKind = "statemachine.transition"
	RefusedKind    = "statemachine.transition.refused"
)

func init() {
	for _, kind := range []string{TransitionKind, RefusedKind} {
		if err := event.Register(kind, "statemachine"); err != nil {
			panic(err)
		}
	}
}

// Request is one compare-and-swap move of one row.
type Request struct {
	ID          string
	From        string
	To          string
	ExpectedGen int64
	At          time.Time
}

// RefusalError says a move was refused and why. The row is untouched.
type RefusalError struct {
	Table  string
	Req    Request
	Reason string
}

func (e *RefusalError) Error() string {
	return fmt.Sprintf("statemachine: %s %s: %s -> %s refused: %s", e.Table, e.Req.ID, e.Req.From, e.Req.To, e.Reason)
}

func (e *RefusalError) refusedPayload() json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"table": e.Table, "from": e.Req.From, "to": e.Req.To,
		"expected_generation": e.Req.ExpectedGen, "reason": e.Reason,
	})
	return b
}

// TransitionTx makes the move inside the caller's transaction: it checks the
// declared edge, runs the guard, swaps the row on (id, state, generation),
// increments the generation and appends the transition event. A refusal
// returns *RefusalError; the caller's transaction must then roll back.
func TransitionTx(tx *store.Tx, d Declaration, req Request) error {
	if err := d.Validate(); err != nil {
		return err
	}
	refuse := func(reason string) error { return &RefusalError{Table: d.Table, Req: req, Reason: reason} }
	edge, ok := d.Edge(req.From, req.To)
	if !ok {
		return refuse("undeclared edge")
	}
	if edge.Guard != nil {
		if err := edge.Guard(tx, req.ID, req.From, req.To); err != nil {
			return refuse("guard failed: " + err.Error())
		}
	}
	res, err := tx.Exec(fmt.Sprintf(
		"UPDATE %[1]s SET %[2]s = ?, %[3]s = %[3]s + 1 WHERE %[4]s = ? AND %[2]s = ? AND %[3]s = ?",
		d.Table, d.StateColumn, d.GenerationColumn, d.IDColumn),
		req.To, req.ID, req.From, req.ExpectedGen)
	if err != nil {
		return fmt.Errorf("statemachine: moving %s %s: %w", d.Table, req.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return refuse("row is not at the expected state and generation")
	}
	id := req.ID
	gen := req.ExpectedGen + 1
	payload, _ := json.Marshal(map[string]any{"table": d.Table, "from": req.From, "to": req.To, "generation": gen})
	_, err = tx.Append(event.Event{Kind: TransitionKind, ObjectType: d.Table, ObjectID: &id, Revision: &gen, Payload: payload, At: req.At})
	return err
}

// Transition runs TransitionTx in its own write transaction. A refusal rolls
// that transaction back, then appends RefusedKind in a second write so the
// diagnostic survives the rollback, and returns the *RefusalError.
func Transition(ctx context.Context, s *store.Store, d Declaration, req Request) error {
	err := s.WriteTx(ctx, func(tx *store.Tx) error { return TransitionTx(tx, d, req) })
	var refusal *RefusalError
	if !errors.As(err, &refusal) {
		return err
	}
	id := req.ID
	diag := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: RefusedKind, ObjectType: d.Table, ObjectID: &id, Payload: refusal.refusedPayload(), At: req.At})
		return err
	})
	if diag != nil {
		return errors.Join(refusal, fmt.Errorf("statemachine: recording the refusal: %w", diag))
	}
	return refusal
}
