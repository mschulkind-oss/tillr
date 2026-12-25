package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

const (
	gateNoVerdictKind         = "drain.gate.no-verdict"
	gateNoVerdictAttemptLimit = 2
)

type gateNoVerdictBinding struct {
	ItemID  string `json:"item_id"`
	RunID   string `json:"run_id"`
	BaseSHA string `json:"base_sha"`
	HeadSHA string `json:"head_sha"`
}

// holdGateNoVerdict records one inconclusive gate outcome bound to the exact
// candidate and base. The planner permits one retry, then holds the same
// binding so the released lane can serve other work. A changed base, changed
// head, or explicit re-gate starts a fresh attempt budget.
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
		if err := appendEffect(tx, gateNoVerdictKind, c.RunID, gateNoVerdictBinding{
			ItemID: c.ItemID, RunID: c.RunID, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA,
		}, at); err != nil {
			return err
		}
		d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: c.Request, Seat: c.Seat, From: "candidate", Action: ActionHold, Reason: ReasonGateNoVerdict, PassID: c.TickID}
		identifyDecision(&d)
		return recordDirtyDecision(tx, d, at)
	})
	if err != nil {
		return err
	}
	l.reportf("loop: gate reached no verdict on %s (run %s, lane %s): %s; one automatic retry is allowed per candidate/base binding\n", c.ItemID, c.RunID, c.LaneID, ReasonGateNoVerdict)
	return errGateNoVerdict
}
