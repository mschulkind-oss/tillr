package escalation

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/conflictcache"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// WhaleEscalationBound bounds the time a diagnosed whale conflict may wait
// without progress before it returns to design.
const WhaleEscalationBound = 30 * time.Minute

// TypedDiagnosisMarker identifies conflicts already routed through drain diagnosis.
const TypedDiagnosisMarker = "The drain records a typed diagnosis hold"

// NeedsLegacyConflictRoute reports whether a conflict predates typed diagnosis routing.
func NeedsLegacyConflictRoute(c item.Conflict) bool {
	return c.ConflictID != "" && c.WaitingOn == Whale &&
		(c.Status == Whale || c.Status == "raised" || c.Status == "awaiting") &&
		!strings.Contains(c.Text, TypedDiagnosisMarker)
}

// Rung spellings a routed escalation carries.
const (
	Whale = "whale"
	Owner = "owner"
)

// Input is what RouteEscalation decides from. OwnerOnly is retained for callers
// handling legacy reports; current conflict routing never promotes it to an owner hold.
// Question routes a conflict that already names a committed Vantage question. Whale is
// the answer WhaleActive gave for this store.
type Input struct {
	OwnerOnly bool
	Whale     bool
	Question  bool
}

// Route is the conflict disposition an escalation lands on.
type Route struct {
	Status    string
	WaitingOn string
	Mover     string
}

// RouteEscalation sends unresolved conflicts to the design seat. A committed OQ-*
// remains a question hold; other failures must be diagnosed into a typed drain route.
func RouteEscalation(in Input) Route {
	if in.Question {
		return Route{Status: "question", WaitingOn: Owner, Mover: ""}
	}
	return Route{Status: "raised", WaitingOn: "design", Mover: ""}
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

// PromoteWhaleBound is drain:whaleBoundPromote. It returns diagnosed whale holds
// to design when their items have had no event for the bound.
// Legacy holds stay in place for the drain to verify or adopt their route.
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
		current, err := item.ReadConflicts(tx.Reader())
		if err != nil {
			return err
		}
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		hasKind, err := itemsHasKindColumn(tx.Reader())
		if err != nil {
			return err
		}
		for _, c := range due {
			cur := current[c.ItemID]
			if cur.ConflictID != c.ConflictID || cur.Status != Whale || cur.WaitingOn != Whale || NeedsLegacyConflictRoute(cur) {
				continue
			}
			finished, err := itemFinishedOrMissing(tx.Reader(), declared.Parsed, hasKind, c.ItemID)
			if err != nil {
				return err
			}
			if finished {
				continue
			}
			cur.Status, cur.WaitingOn, cur.Mover = "raised", "design", ""
			cur.Text += "\n\nThe whale escalation made no progress; route it to the design seat to amend the owning design document or author a contextualized Vantage OQ-* for any genuine owner decision."
			if err := item.RecordConflict(tx, cur, now); err != nil {
				return err
			}
			promoted = append(promoted, cur.ItemID)
		}
		return nil
	})
	return promoted, err
}

func dueWhaleConflicts(r *store.Reader, now time.Time, bound time.Duration) ([]item.Conflict, error) {
	conflicts, err := conflictcache.Read(r)
	if err != nil {
		return nil, err
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return nil, err
	}
	hasKind, err := itemsHasKindColumn(r)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(conflicts))
	for id := range conflicts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	cutoff := now.Add(-bound).UnixMilli()
	var due []item.Conflict
	for _, id := range ids {
		c := conflicts[id]
		if c.Status != Whale || c.WaitingOn != Whale || NeedsLegacyConflictRoute(c) {
			continue
		}
		finished, err := itemFinishedOrMissing(r, declared.Parsed, hasKind, id)
		if err != nil {
			return nil, err
		}
		if finished {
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

func itemsHasKindColumn(r *store.Reader) (bool, error) {
	var has bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&has); err != nil {
		return false, err
	}
	return has, nil
}

func itemFinishedOrMissing(r *store.Reader, def definition.Definition, hasKind bool, itemID string) (bool, error) {
	var state, kind string
	var err error
	if hasKind {
		err = r.QueryRow(`SELECT state, COALESCE(kind, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &kind)
	} else {
		err = r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if lc, ok := def.LifecycleFor(kind); ok {
		return lc.IsFinished(state), nil
	}
	return def.IsFinished(state), nil
}
