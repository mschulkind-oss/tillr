package drain

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr/store"
)

type dirtyHold struct {
	Root      string    `json:"root"`
	Candidate Candidate `json:"candidate"`
}

// Recheck the candidate's change reapplied onto today's trunk, never the stale
// original path set. A conflict must reach Land's conflict handling; it is not
// evidence that owner dirt is still blocking a clean landing.
func (h *dirtyHold) paths(ctx context.Context) ([]string, error) {
	return lanepool.DirtyHoldPaths(ctx, h.Root, h.Candidate.BaseRef, h.Candidate.BaseSHA, h.Candidate.HeadSHA, h.Candidate.RunID)
}

func (l *Loop) holdDirty(ctx context.Context, c Candidate, paths []string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	hold := dirtyHold{Root: l.cfg.Root, Candidate: c}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "trunk-path-dirty"); err != nil {
			return err
		}
		if err := appendEffect(tx, dirtyHeldKind, c.RunID, hold, at); err != nil {
			return err
		}
		d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: c.Request, Seat: c.Seat, From: "candidate", Action: ActionHold, Reason: dirtyReason(paths), PassID: c.TickID}
		identifyDecision(&d)
		return recordDirtyDecision(tx, d, at)
	})
	if err != nil {
		return err
	}
	l.reportf("loop: holding %s (%s); commit, restore, or change your edit on %s; the landing proceeds as soon as it no longer conflicts\n", c.ItemID, dirtyReason(paths), strings.Join(paths, ", "))
	return errDirtyHeld
}

// Store a new decision only when the wait changes, including a return to a
// previously seen path set. Ordinary stable decision IDs would deduplicate that
// return and leave the face showing the intervening wait forever.
func recordDirtyDecision(tx *store.Tx, d Decision, at time.Time) error {
	if err := requireHold(tx.Reader(), d.Reason); err != nil {
		return err
	}
	var action, reason string
	var latest int64
	err := tx.QueryRow(`SELECT action,reason,dispatched_at FROM dispatches WHERE item_id=? ORDER BY dispatched_at DESC,decision_id DESC LIMIT 1`, d.ItemID).Scan(&action, &reason, &latest)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && action == ActionHold && reason == d.Reason {
		return nil
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id=?`, d.ItemID).Scan(&count); err != nil {
		return err
	}
	d.DecisionID += fmt.Sprintf("-wait-%d", count)
	if at.UnixMilli() <= latest {
		at = time.UnixMilli(latest + 1).UTC()
	}
	return recordPassDecision(tx, d, at)
}
