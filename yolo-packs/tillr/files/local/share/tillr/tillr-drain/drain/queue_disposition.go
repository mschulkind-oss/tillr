package drain

import (
	"context"
	"encoding/json"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/store"
)

func queueDispositionFromPlans(plans []plannedApplication) *readiness.QueueDisposition {
	if len(plans) == 0 || plans[0].queueInputSeq == nil {
		return nil
	}
	seq := plans[0].queueInputSeq
	p := &readiness.QueueDisposition{Complete: true, InputSeq: *seq, Items: map[string]readiness.QueueDispositionItem{}}
	seen := map[string]bool{}
	for _, plan := range plans {
		if plan.queueInputSeq != seq {
			return nil
		}
		d := plan.decision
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

func (l *Loop) publishQueueDisposition(ctx context.Context, p readiness.QueueDisposition) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return l.writeTx(ctx, s, func(tx *store.Tx) error {
		current, err := readiness.QueueDispositionCurrent(tx.Reader(), p.InputSeq)
		if !current || err != nil {
			return err
		}
		body, err := json.Marshal(p)
		if err != nil {
			return err
		}
		_, err = tx.ExecNoWake(`INSERT INTO queue_disposition (singleton,payload) VALUES (1,?)
    ON CONFLICT(singleton) DO UPDATE SET payload=excluded.payload WHERE queue_disposition.payload<>excluded.payload`, string(body))
		return err
	})
}
