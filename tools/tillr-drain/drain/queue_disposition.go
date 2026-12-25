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
	var current bool
	if err := l.readStore(ctx, func(r *store.Reader) error {
		_, seq, age, err := readiness.ReadQueueDispositionAt(r, nil, at)
		current = seq != nil && age == 0
		return err
	}); err != nil || current {
		return err
	}

	l.endedLanes.planCollectionMu.Lock()
	defer l.endedLanes.planCollectionMu.Unlock()
	var p readiness.QueueDisposition
	if _, _, err := l.passPlansModeWithHousekeeping(ctx, at, nil, false, &p, true); err != nil {
		return err
	}
	return l.publishQueueDisposition(ctx, p)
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
