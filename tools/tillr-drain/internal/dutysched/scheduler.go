package dutysched

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/schema/ddl"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	EventDutyDecided   = "whale.duty.decided"
	EventDutyDelivered = "whale.duty.delivered"
)

const SchemaDDL = ddl.DutyDDL

func init() {
	for _, kind := range []string{EventDutyDecided, EventDutyDelivered} {
		if err := event.Register(kind, "dutysched"); err != nil {
			panic(err)
		}
	}
}

// Deliver selects a delivery from within the decision transaction. It must not
// start another store transaction or perform external I/O.
type Deliver func(context.Context, Output) error

type deliveryAttemptKey struct{}

type deliveryAttempt struct {
	tx        *store.Tx
	recipient string
}

// DeliverForeground addresses the handoff to one current tillr-watch waiter.
// Evaluate commits the addressed notice on the same event relay as watch alerts.
func DeliverForeground(ctx context.Context, out Output) error {
	attempt, ok := ctx.Value(deliveryAttemptKey{}).(*deliveryAttempt)
	if !ok {
		return errors.New("dutysched: foreground delivery requires a decision transaction")
	}
	if !tableExists(attempt.tx.Reader(), "foreground_delivery") {
		return sql.ErrNoRows
	}
	return attempt.tx.QueryRow(`SELECT owner_handle FROM foreground_delivery
		WHERE waiting_since > 0 AND (owner_handle = ?
		  OR (? IN ('operator-session','whale','foreground','triage') AND owner_handle IN ('operator-session','whale','foreground')))
		ORDER BY owner_handle <> ?, CASE owner_handle WHEN 'operator-session' THEN 0 WHEN 'whale' THEN 1 ELSE 2 END
		LIMIT 1`, out.Payload.Responder, out.Payload.Responder, out.Payload.Responder).Scan(&attempt.recipient)
}

type deliveredDuty struct {
	Output
	Recipient    string    `json:"recipient,omitempty"`
	ActionableAt time.Time `json:"actionable_at"`
	ProgressAt   time.Time `json:"progress_at"`
	PressureRank int       `json:"pressure_rank"`
	Completion   string    `json:"completion"`
}

// Evaluate records the decision and any successful handoff in one transaction.
// A failed or suppressed handoff cannot spend its subject's delivery opportunity.
func Evaluate(ctx context.Context, s *store.Store, in Input, deliver Deliver) (Output, error) {
	var out Output
	var deliveryErr error
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		deliveryErr = nil
		var err error
		in := in // Keep transaction retries on the original planner input.
		out, err = Plan(in)
		if err != nil {
			return err
		}
		var actionableAt time.Time
		for _, fact := range in.Facts {
			if fact.Subject == out.Payload.OldestSubject && (actionableAt.IsZero() || fact.ActionableAt.Before(actionableAt)) {
				actionableAt = fact.ActionableAt.UTC()
			}
		}
		if out.Payload.OldestSubject != "" {
			progress, err := dutySubjectProgress(tx, in, out.Payload.OldestSubject)
			if err != nil {
				return err
			}
			if !progress.After(actionableAt) || progress.After(in.Now) {
				progress = time.Time{}
			}
			if !progress.Equal(in.LastProgress) {
				in.LastProgress = progress
				out, err = Plan(in)
				if err != nil {
					return err
				}
			}
		}
		payload, err := json.Marshal(out)
		if err != nil {
			return err
		}
		var lastProgress int64
		if !in.LastProgress.IsZero() {
			lastProgress = in.LastProgress.UnixMilli()
		}
		_, err = tx.ExecNoWake(`INSERT INTO whale_duties
          (responsibility,responder,cadence_ms,grace_ms,completion,last_progress,last_decision,pressure,oldest_actionable_subject,updated_at)
          VALUES (?,?,?,?,?,?,?,?,?,?)
          ON CONFLICT(responsibility) DO UPDATE SET
          responder=excluded.responder,cadence_ms=excluded.cadence_ms,grace_ms=excluded.grace_ms,
          completion=excluded.completion,last_progress=excluded.last_progress,last_decision=excluded.last_decision,
          pressure=excluded.pressure,oldest_actionable_subject=excluded.oldest_actionable_subject,updated_at=excluded.updated_at`,
			in.Definition.Responsibility, in.Definition.Responder,
			in.Definition.Cadence.Milliseconds(), in.Definition.Grace.Milliseconds(), in.Definition.Completion,
			lastProgress, out.Decision, out.Decision, out.Payload.OldestSubject, in.Now.UnixMilli())
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{Kind: EventDutyDecided, ObjectType: "whale-duty", ObjectID: &in.Definition.Responsibility, Payload: payload, At: in.Now}); err != nil {
			return err
		}
		if deliver == nil || !deliverable(out, in) {
			return nil
		}
		// Age, acknowledgments, backlog size and detach/reattach do not
		// distinguish one handoff from the next. A new fact, evidenced
		// advance, or increase in pressure does.
		handoff := deliveredDuty{Output: out, ActionableAt: actionableAt, ProgressAt: in.LastProgress.UTC(),
			PressureRank: pressureRank(out.Decision), Completion: in.Definition.Completion}
		var alreadyDelivered bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_id=?
			AND json_extract(payload,'$.payload.oldest_subject')=? AND json_extract(payload,'$.payload.responder')=?
			AND json_extract(payload,'$.actionable_at')=? AND json_extract(payload,'$.progress_at')=?
			AND json_extract(payload,'$.pressure_rank')>=?)`, EventDutyDelivered, in.Definition.Responsibility,
			out.Payload.OldestSubject, out.Payload.Responder, handoff.ActionableAt.Format(time.RFC3339Nano), handoff.ProgressAt.Format(time.RFC3339Nano), handoff.PressureRank).Scan(&alreadyDelivered); err != nil || alreadyDelivered {
			return err
		}
		attempt := deliveryAttempt{tx: tx}
		if err := deliver(context.WithValue(ctx, deliveryAttemptKey{}, &attempt), out); err != nil {
			// A detach between fact collection and selection is not a failed store write.
			if !errors.Is(err, sql.ErrNoRows) {
				deliveryErr = fmt.Errorf("dutysched: delivering %s: %w", in.Definition.Responsibility, err)
			}
			return nil
		}
		handoff.Recipient = attempt.recipient
		payload, err = json.Marshal(handoff)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: EventDutyDelivered, ObjectType: "whale-duty", ObjectID: &in.Definition.Responsibility, Payload: payload, At: in.Now})
		return err
	}); err != nil {
		return Output{}, fmt.Errorf("dutysched: record decision and delivery: %w", err)
	}
	return out, deliveryErr
}

// Do not inherit progress carried over in the legacy responsibility-wide state
// row from another subject. Planner inputs can also supply current progress facts.
func dutySubjectProgress(tx *store.Tx, in Input, subject string) (time.Time, error) {
	progress := in.LastProgress
	var scoped sql.NullInt64
	var recorded bool
	if err := tx.QueryRow(`SELECT max(CASE WHEN fact_subject=? THEN fact_at END),
		COALESCE(max(fact_at=?),0) FROM whale_duty_progress WHERE responsibility=? AND advances_completion=1`,
		subject, progress.UnixMilli(), in.Definition.Responsibility).Scan(&scoped, &recorded); err != nil {
		return time.Time{}, err
	}
	if recorded {
		progress = time.Time{}
	}
	if scoped.Valid && time.UnixMilli(scoped.Int64).After(progress) {
		progress = time.UnixMilli(scoped.Int64).UTC()
	}
	return progress, nil
}

func deliverable(out Output, in Input) bool {
	return in.Definition.Responder != "" && in.ResponderAttached &&
		out.Decision != Observe && out.Decision != Complete
}

func pressureRank(d Decision) int {
	switch d {
	case Observe:
		return 1
	case Nudge:
		return 2
	case Urgent:
		return 3
	case Escalate:
		return 4
	default:
		return 0
	}
}

// RecordProgress records an evidenced advance once for its subject and time.
func RecordProgress(ctx context.Context, s *store.Store, responsibility, subject string, at time.Time, advances bool) error {
	if !advances || subject == "" || at.IsZero() {
		return nil
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO whale_duties (responsibility,cadence_ms,grace_ms,updated_at) VALUES (?,?,?,?)
          ON CONFLICT(responsibility) DO NOTHING`, responsibility, 0, 0, at.UnixMilli())
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO whale_duty_progress (responsibility,fact_subject,fact_at,advances_completion,recorded_at)
			SELECT ?,?,?,1,? WHERE NOT EXISTS (SELECT 1 FROM whale_duty_progress
			WHERE responsibility=? AND fact_subject=? AND fact_at=? AND advances_completion=1)`,
			responsibility, subject, at.UnixMilli(), at.UnixMilli(), responsibility, subject, at.UnixMilli())
		return err
	})
}
