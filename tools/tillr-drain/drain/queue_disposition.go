package drain

import (
	"context"
	"encoding/json"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/store"
)

func queueDispositionFromPlans(plans []plannedApplication, inputSeq int64) readiness.QueueDisposition {
	p := readiness.QueueDisposition{Complete: true, InputSeq: inputSeq, Items: map[string]readiness.QueueDispositionItem{}}
	seen := map[string]bool{}
	for _, plan := range plans {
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

// publishQueueDisposition reports false when a readiness change requires a fresh plan.
func (l *Loop) publishQueueDisposition(ctx context.Context, p readiness.QueueDisposition) (bool, error) {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var current bool
	err = l.writeTx(ctx, s, func(tx *store.Tx) error {
		var err error
		current, err = readiness.QueueDispositionCurrent(tx.Reader(), p.InputSeq)
		if !current || err != nil {
			return err
		}
		// Only bookkeeping raced this plan. Bind the publication to the current
		// frontier without ever advancing an older, invalidated classification.
		p.InputSeq, err = tx.Reader().EventHeadSeq()
		if err != nil {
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
	return current && err == nil, err
}
