package dutysched

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	EventDutyDecided   = "whale.duty.decided"
	EventDutyDelivered = "whale.duty.delivered"
)

const SchemaDDL = `
CREATE TABLE IF NOT EXISTS whale_duties (
  responsibility TEXT PRIMARY KEY,
  responder TEXT NOT NULL DEFAULT '',
  cadence_ms INTEGER NOT NULL,
  grace_ms INTEGER NOT NULL,
  completion TEXT NOT NULL DEFAULT '',
  last_progress INTEGER NOT NULL DEFAULT 0,
  last_decision TEXT NOT NULL DEFAULT 'observe',
  pressure TEXT NOT NULL DEFAULT 'observe',
  quiet_until INTEGER NOT NULL DEFAULT 0,
  oldest_actionable_subject TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS whale_duty_progress (
  progress_id INTEGER PRIMARY KEY AUTOINCREMENT,
  responsibility TEXT NOT NULL REFERENCES whale_duties(responsibility),
  fact_subject TEXT NOT NULL,
  fact_at INTEGER NOT NULL,
  advances_completion INTEGER NOT NULL DEFAULT 0,
  recorded_at INTEGER NOT NULL
);
`

func init() {
	if err := store.RegisterDDL("whale-duties", SchemaDDL); err != nil {
		panic(err)
	}
	for _, kind := range []string{EventDutyDecided, EventDutyDelivered} {
		if err := event.Register(kind, "dutysched"); err != nil {
			panic(err)
		}
	}
}

// Deliver is called only for a concrete, attached responder and a deliverable decision.
type Deliver func(context.Context, Output) error

// Evaluate atomically records one planner output and is the sole duty-state writer.
// Delivery happens after the write and never mutates item, route, or alert state.
func Evaluate(ctx context.Context, s *store.Store, in Input, deliver Deliver) (Output, error) {
	out, err := Plan(in)
	if err != nil {
		return Output{}, err
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return Output{}, fmt.Errorf("dutysched: marshal decision: %w", err)
	}
	nowMS := in.Now.UnixMilli()
	lastProgress := in.LastProgress.UnixMilli()
	deliverNow := false
	if in.LastProgress.IsZero() {
		lastProgress = 0
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var previous string
		var quietUntil int64
		if err := tx.Reader().QueryRow(`SELECT last_decision, quiet_until FROM whale_duties WHERE responsibility=?`, in.Definition.Responsibility).Scan(&previous, &quietUntil); err != nil && err != sql.ErrNoRows {
			return err
		}
		deliverNow = deliverable(out, in) && (previous == "" || pressureRank(out.Decision) > pressureRank(Decision(previous)) || nowMS >= quietUntil)
		nextQuiet := quietUntil
		if deliverNow {
			nextQuiet = nowMS + in.Definition.Cadence.Milliseconds()
		}
		_, err := tx.Exec(`INSERT INTO whale_duties
          (responsibility,responder,cadence_ms,grace_ms,completion,last_progress,last_decision,pressure,quiet_until,oldest_actionable_subject,updated_at)
          VALUES (?,?,?,?,?,?,?,?,?,?,?)
          ON CONFLICT(responsibility) DO UPDATE SET
          responder=excluded.responder,cadence_ms=excluded.cadence_ms,grace_ms=excluded.grace_ms,
          completion=excluded.completion,last_progress=excluded.last_progress,last_decision=excluded.last_decision,
          pressure=excluded.pressure,quiet_until=excluded.quiet_until,oldest_actionable_subject=excluded.oldest_actionable_subject,updated_at=excluded.updated_at`,
			in.Definition.Responsibility, in.Definition.Responder,
			in.Definition.Cadence.Milliseconds(), in.Definition.Grace.Milliseconds(), in.Definition.Completion,
			lastProgress, out.Decision, out.Decision, nextQuiet, out.Payload.OldestSubject, nowMS)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: EventDutyDecided, ObjectType: "whale-duty", ObjectID: &in.Definition.Responsibility, Payload: payload, At: in.Now})
		return err
	}); err != nil {
		return Output{}, fmt.Errorf("dutysched: record decision: %w", err)
	}
	if deliverNow && deliver != nil {
		if err := deliver(ctx, out); err != nil {
			return out, fmt.Errorf("dutysched: delivering %s: %w", in.Definition.Responsibility, err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: EventDutyDelivered, ObjectType: "whale-duty", ObjectID: &in.Definition.Responsibility, Payload: payload, At: in.Now})
			return err
		}); err != nil {
			return out, fmt.Errorf("dutysched: record delivery: %w", err)
		}
	}
	return out, nil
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

// RecordProgress records a fact that may advance a duty's completion predicate.
func RecordProgress(ctx context.Context, s *store.Store, responsibility, subject string, at time.Time, advances bool) error {
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO whale_duties (responsibility,cadence_ms,grace_ms,updated_at) VALUES (?,?,?,?)
          ON CONFLICT(responsibility) DO NOTHING`, responsibility, 0, 0, at.UnixMilli())
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO whale_duty_progress (responsibility,fact_subject,fact_at,advances_completion,recorded_at) VALUES (?,?,?,?,?)`,
			responsibility, subject, at.UnixMilli(), boolInt(advances), at.UnixMilli())
		if advances {
			_, err = tx.Exec(`UPDATE whale_duties SET last_progress=?, updated_at=? WHERE responsibility=?`, at.UnixMilli(), at.UnixMilli(), responsibility)
		}
		return err
	})
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
