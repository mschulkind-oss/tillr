package liverun

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// MechanicalActor is the actor recorded on a verdict the live runner issues.
const MechanicalActor = "drain/live-run"

// appendLivePass appends a passing drain.live-run event and, in the same
// transaction, records a mechanical done verdict on the live-run criterion of
// every item the run proves. A verdict the item record refuses rolls the event
// back too, so the store never holds a pass that nothing could act on.
func (c *Coordinator) appendLivePass(ctx context.Context, payload storelog.LiveRunPayload, proved []OwedItem) error {
	payload.LandedSHAs = make(map[string]string, len(proved))
	for _, it := range proved {
		payload.LandedSHAs[it.ItemID] = it.LandedSHA
	}
	st, err := store.Open(ctx, c.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	now := c.cfg.Now().UTC()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		if err := storelog.AppendLiveRun(tx, payload, now); err != nil {
			return err
		}
		for _, it := range proved {
			if err := recordMechanicalDone(ctx, tx, payload, it, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func recordMechanicalDone(ctx context.Context, tx *store.Tx, run storelog.LiveRunPayload, it OwedItem, now time.Time) error {
	text, class, err := item.LookupCriterion(ctx, tx.Reader(), it.ItemID, it.CriterionID)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"item_id":        it.ItemID,
		"criterion_id":   it.CriterionID,
		"criterion_hash": item.CriterionHash(text),
		"verdict":        item.VerdictDone,
		"claim_class":    class,
		"reason":         fmt.Sprintf("live check %s passed at %s", run.CheckID, run.EvaluatedCommit),
		"evidence":       []string{"live-run:" + run.LiveRunID, "commit:" + it.LandedSHA},
		"actor_kind":     item.ActorMechanical,
		"actor":          MechanicalActor,
	})
	if err != nil {
		return err
	}
	_, err = item.RecordVerdict(ctx, tx, record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.VerdictRecordKind,
		ID:            run.LiveRunID + "-" + it.ItemID + "-" + it.CriterionID,
		Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
		CreatedAt:     now,
		Payload:       body,
	})
	return err
}
