package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// holdGateNoVerdict records the wait after a gate that reached no verdict. The
// examination may release the lane once the candidate pin is verified. The loop
// gives the same binding one retry. Nothing is counted, acknowledged or newly
// authorized; the first hold's mover is the next pass, while a second no-verdict
// result becomes a gate-harness fault. The gate's answer is recorded as `gate.verdict` (result
// "error"), which is the evidence a reader follows.
//
// The operator-held `gate-harness-error` remains for the one case re-gating cannot help:
// the gate step itself failed (Steps.Gate returned an external error), so the drain could
// not start the gate or read or record what it answered, and the same step would fail the
// same way again until someone repairs it.
func (l *Loop) holdGateNoVerdict(ctx context.Context, c Candidate) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, ReasonGateNoVerdict); err != nil {
			return err
		}
		at := l.cfg.Now().UTC()
		var bindingAt int64
		if err := tx.QueryRow(
			`SELECT COALESCE(MAX(ts), 0) FROM events WHERE object_id=? AND kind IN (?, ?, ?, ?, ?)`,
			c.RunID, candidateReadyKind, candidatePreparedKind, candidateRetirementKind,
			candidateCarriedKind, CandidateRegateKind,
		).Scan(&bindingAt); err != nil {
			return err
		}
		if at.UnixMilli() <= bindingAt {
			at = time.UnixMilli(bindingAt + 1).UTC()
		}
		d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: c.Request, Seat: c.Seat, From: "candidate", Action: ActionHold, Reason: ReasonGateNoVerdict, PassID: c.TickID}
		identifyDecision(&d)
		return recordDirtyDecision(tx, d, at)
	})
	if err != nil {
		return err
	}
	l.reportf("loop: gate reached no verdict on %s (run %s, lane %s): %s; the next pass gates the same candidate again\n", c.ItemID, c.RunID, c.LaneID, ReasonGateNoVerdict)
	return errGateNoVerdict
}
