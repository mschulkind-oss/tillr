package drain

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/store"
)

func queueDispositionFromDecisions(decisions []Decision, inputSeq int64, at time.Time) readiness.QueueDisposition {
	p := readiness.QueueDisposition{Complete: true, InputSeq: inputSeq, ReadAtMS: at.UnixMilli(), Items: map[string]readiness.QueueDispositionItem{}}
	seen := map[string]bool{}
	for _, d := range decisions {
		// Multiple decisions for an item do not prove a unique queue disposition.
		if seen[d.ItemID] {
			delete(p.Items, d.ItemID)
			continue
		}
		seen[d.ItemID] = true
		if item, ok := readiness.PlannerQueueDisposition(d.Action, d.Reason); ok {
			p.Items[d.ItemID] = item
		}
	}
	return p
}

// refreshQueueDisposition plans only the projection, never application inputs,
// and does not retry on concurrent writes.
func (l *Loop) refreshQueueDisposition(ctx context.Context) error {
	if l.cfg.Store == "" || ctx.Err() != nil {
		return nil
	}
	defer l.startPassPhase("refresh_queue_disposition")()
	at := l.cfg.Now()
	var cached *readiness.QueueDisposition
	if err := l.readStore(ctx, func(r *store.Reader) error {
		p, err := readiness.ReadQueueDispositionSnapshot(r)
		if err != nil || p == nil || !p.Complete {
			return err
		}
		age := at.Sub(time.UnixMilli(p.ReadAtMS))
		if p.ReadAtMS != 0 && (age < 0 || age > 5*time.Minute) {
			return nil
		}
		current, err := readiness.QueueDispositionCurrent(r, max(p.InputSeq, p.CheckedThroughSeq))
		if current {
			cached = p
		}
		return err
	}); err != nil {
		return err
	}
	if cached != nil {
		l.rememberIdleDisposition(*cached)
		return nil
	}

	l.endedLanes.planCollectionMu.Lock()
	defer l.endedLanes.planCollectionMu.Unlock()
	var p readiness.QueueDisposition
	if _, _, err := l.passPlansModeWithHousekeeping(ctx, at, nil, false, &p, true); err != nil {
		return err
	}
	if err := l.publishQueueDisposition(ctx, p); err != nil {
		return err
	}
	l.rememberIdleDisposition(p)
	return nil
}

type idleDispositionMark struct {
	inputSeq, checkedThroughSeq, atMS int64
}

func (l *Loop) rememberIdleDisposition(p readiness.QueueDisposition) {
	if l.idleState != nil && p.Complete {
		l.idleState.disposition = idleDispositionMark{p.InputSeq, max(p.InputSeq, p.CheckedThroughSeq), p.ReadAtMS}
	}
}

// revalidateIdleQueueDisposition is called only after an unchanged idle check.
// A newer event can still race that check; only extend through the checked
// frontier, and don't replace a projection published in the meantime.
func (l *Loop) revalidateIdleQueueDisposition(ctx context.Context, now time.Time) error {
	if l.idleState == nil || l.idleState.disposition.atMS == 0 {
		return nil
	}
	mark := &l.idleState.disposition
	l.idleWait.snapMu.RLock()
	checked := l.idleState.eventSeq
	l.idleWait.snapMu.RUnlock()
	if now.UnixMilli() < mark.atMS {
		return nil
	}
	// Refresh before the readers' five-minute TTL. Between heartbeats,
	// write only if something would invalidate the readers' current status.
	if now.Sub(time.UnixMilli(mark.atMS)) < 4*time.Minute {
		if checked <= mark.checkedThroughSeq {
			return nil
		}
		var current bool
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var err error
			current, err = readiness.QueueDispositionCurrent(r, mark.checkedThroughSeq)
			return err
		}); err != nil || current {
			return err
		}
	}
	checked = max(checked, mark.checkedThroughSeq)
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var updated int64
	if err := l.writeTx(ctx, s, func(tx *store.Tx) error {
		res, err := tx.ExecNoWake(`UPDATE queue_disposition
SET payload=json_set(payload, '$.read_at_ms', ?, '$.checked_through_seq', ?)
WHERE singleton=1 AND json_extract(payload,'$.input_seq')=? AND json_extract(payload,'$.read_at_ms')=?`,
			now.UnixMilli(), checked, mark.inputSeq, mark.atMS)
		if err != nil {
			return err
		}
		updated, err = res.RowsAffected()
		return err
	}); err != nil {
		return err
	}
	if updated == 0 {
		*mark = idleDispositionMark{}
	} else {
		mark.checkedThroughSeq, mark.atMS = checked, now.UnixMilli()
	}
	return nil
}

// Keep the actual input frontier even when it was overtaken during planning.
// Freshness is checked by readers, not a precondition for retaining a snapshot.
func (l *Loop) publishQueueDisposition(ctx context.Context, p readiness.QueueDisposition) error {
	if !p.Complete {
		return nil
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return l.writeTx(ctx, s, func(tx *store.Tx) error {
		_, err := tx.ExecNoWake(`INSERT INTO queue_disposition (singleton,payload) VALUES (1,?)
    ON CONFLICT(singleton) DO UPDATE SET payload=excluded.payload
    WHERE queue_disposition.payload<>excluded.payload AND (
      json_extract(excluded.payload,'$.input_seq') > json_extract(queue_disposition.payload,'$.input_seq') OR (
        json_extract(excluded.payload,'$.input_seq') = json_extract(queue_disposition.payload,'$.input_seq') AND
        json_extract(excluded.payload,'$.read_at_ms') >= COALESCE(json_extract(queue_disposition.payload,'$.read_at_ms'),0)
      )
    )`, string(body))
		return err
	})
}
