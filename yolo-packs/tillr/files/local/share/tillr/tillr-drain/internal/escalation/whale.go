package escalation

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// WhaleEscalationBound is how long a whale-held conflict may make zero progress
// before drain:whaleBoundPromote hands it to the owner (whale_escalation_bound).
const WhaleEscalationBound = 30 * time.Minute

// Rung spellings a routed escalation carries.
const (
	Whale = "whale"
	Owner = "owner"
)

// Input is what RouteEscalation decides from. OwnerOnly marks an escalation only
// the owner can answer (an access obstacle, a published owner question). Whale is
// the answer WhaleActive gave for this store.
type Input struct {
	OwnerOnly bool
	Whale     bool
}

// Route is the conflict disposition an escalation lands on.
type Route struct {
	Status    string
	WaitingOn string
	Mover     string
}

// RouteEscalation walks worker -> designer -> whale (if active) -> owner for an
// escalation that has already passed the worker and designer rungs. An owner-only
// escalation, or one with no active whale, goes straight to the owner.
func RouteEscalation(in Input) Route {
	if in.Whale && !in.OwnerOnly {
		return Route{Status: Whale, WaitingOn: Whale, Mover: Whale}
	}
	return Route{Status: Owner, WaitingOn: Owner, Mover: Owner}
}

// WhaleActive reports whether a whale session is attached: some delivery_cursors
// (or legacy foreground_delivery) row is waiting. A store without that table has no whale.
func WhaleActive(ctx context.Context, storePath string) (bool, error) {
	if storePath == "" {
		return false, nil
	}
	if watch.HasSidecar(storePath) {
		var attached bool
		err := watch.ReadSidecarOrStore(ctx, storePath, nil, func(q watch.StateQuerier) error {
			var err error
			attached, err = whaleActiveInQuerier(q, "delivery_cursors")
			return err
		})
		return attached, err
	}
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return false, err
	}
	defer r.Close()
	var attached bool
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		attached, err = WhaleActiveInReader(tx)
		return err
	})
	return attached, err
}

// WhaleActiveInReader reports whether a whale session is attached inside an open
// read transaction.
func WhaleActiveInReader(tx *store.Reader) (bool, error) {
	if watch.HasSidecar(tx.StorePath()) {
		var attached bool
		err := watch.ReadSidecarOrStore(context.Background(), tx.StorePath(), nil, func(q watch.StateQuerier) error {
			var err error
			attached, err = whaleActiveInQuerier(q, "delivery_cursors")
			return err
		})
		return attached, err
	}
	return whaleActiveInQuerier(tx, "foreground_delivery")
}

func whaleActiveInQuerier(q watch.StateQuerier, table string) (bool, error) {
	var exists bool
	if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, table).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}
	var attached bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM ` + table + ` WHERE waiting_since IS NOT NULL)`).Scan(&attached)
	return attached, err
}

// PromoteWhaleBound is drain:whaleBoundPromote. It promotes every whale-held
// conflict whose item has had no event for bound (WhaleEscalationBound when zero)
// to the owner, and returns the promoted item ids. It writes only when one is due.
func PromoteWhaleBound(ctx context.Context, storePath string, now time.Time, bound time.Duration) ([]string, error) {
	if storePath == "" {
		return nil, nil
	}
	if bound <= 0 {
		bound = WhaleEscalationBound
	}
	var due []item.Conflict
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		due, err = dueWhaleConflicts(tx, now, bound)
		return err
	})
	r.Close()
	if err != nil || len(due) == 0 {
		return nil, err
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var promoted []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, c := range due {
			route := RouteEscalation(Input{})
			c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
			if err := item.RecordConflict(tx, c, now); err != nil {
				return err
			}
			promoted = append(promoted, c.ItemID)
		}
		return nil
	})
	return promoted, err
}

func dueWhaleConflicts(r *store.Reader, now time.Time, bound time.Duration) ([]item.Conflict, error) {
	conflicts, err := item.ReadConflicts(r)
	if err != nil {
		return nil, err
	}
	cutoff := now.Add(-bound).UnixMilli()
	var due []item.Conflict
	for id, c := range conflicts {
		if c.Status != Whale || c.WaitingOn != Whale {
			continue
		}
		var last int64
		if err := r.QueryRow(`SELECT COALESCE(MAX(ts), 0) FROM events WHERE object_id = ?`, id).Scan(&last); err != nil {
			return nil, err
		}
		if last <= cutoff {
			due = append(due, c)
		}
	}
	return due, nil
}
