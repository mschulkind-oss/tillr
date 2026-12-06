package conditionhold

import (
	"context"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Load reads every active condition wait from the store, grouped by item. A store that has
// never held an item on a condition answers an empty map and spends no query beyond the
// table check.
func Load(r *store.Reader) (map[string][]item.ConditionWait, error) {
	return item.ReadConditionWaits(r)
}

// Keys lists an item's waited condition keys, sorted, one entry per condition.
func Keys(waits []item.ConditionWait) []string {
	keys := make([]string, 0, len(waits))
	for _, w := range waits {
		keys = append(keys, w.ConditionKey)
	}
	return keys
}

// Detail words the condition part of a hold reason: the keys, joined by `, `.
func Detail(waits []item.ConditionWait) string {
	return strings.Join(Keys(waits), ", ")
}

// Held reports whether an item is held on any condition. The planner calls it before it
// offers the item a lane or a backend, so a held item never consumes either.
func Held(all map[string][]item.ConditionWait, itemID string) bool {
	return len(all[itemID]) > 0
}

// Answer records one clearing fact for a condition in a single write transaction: every
// waiting item leaves its hold, with no per-item retry, state change or dependency edit.
// It then wakes a live loop with a queue.changed hint, published only after the commit.
func Answer(ctx context.Context, s *store.Store, req item.AnswerConditionRequest) (record.Envelope, error) {
	if req.At.IsZero() {
		req.At = time.Now().UTC()
	}
	var env record.Envelope
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		env, err = item.AnswerCondition(ctx, tx, req)
		if err != nil {
			return err
		}
		tx.Notify(notify.TopicQueueChanged)
		return nil
	})
	return env, err
}
