package planner

import (
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

type GateStallHold struct {
	Candidate          judgesettle.Candidate        `json:"candidate"`
	HeadTree           string                       `json:"head_tree"`
	GatesInFlight      int                          `json:"gates_in_flight"`
	Observations       []gatespans.StallObservation `json:"observations"`
	SecondObservations []gatespans.StallObservation `json:"-"`
}

// RecordGateStallHold records first-stall evidence and the waiting transition in the verdict's transaction.
func RecordGateStallHold(tx *store.Tx, hold GateStallHold, at time.Time, identify func(*Decision), recordDirty func(*store.Tx, Decision, time.Time) error) error {
	c := hold.Candidate
	if err := runhistory.AppendEffect(tx, gatespans.GateStallHeldKind, c.RunID, hold, at); err != nil {
		return err
	}
	if _, err := item.RecordHold(tx, item.HoldRecord{
		ItemID:              c.ItemID,
		Cause:               item.HoldCauseGateStall,
		AuthorizedMover:     "operator",
		ReleasePredicate:    "gate-retry",
		ReleaseAfterAttempt: int64(hold.GatesInFlight),
		InputDigest:         hold.HeadTree,
	}, at); err != nil {
		return err
	}
	d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: c.Request, Seat: c.Seat, From: "candidate", Action: drainmodel.ActionHold, Reason: gatespans.ReasonGateStallRerun, PassID: c.TickID}
	if identify != nil {
		identify(&d)
	}
	return recordDirty(tx, d, at)
}

func (h *GateStallHold) CanRetry(gates int) bool {
	return gatespans.CanRetryGateStall(len(h.SecondObservations), gates, h.GatesInFlight)
}
