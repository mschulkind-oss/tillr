package amendment

import (
	"database/sql"
	"errors"
	"sync"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// ActiveRunEditState records the edit_revision at which an active run was staged.
type ActiveRunEditState struct {
	RunID        string
	ItemID       string
	EditRevision int
}

// EditTracker tracks the staged edit_revision of active runs so a loop pass can
// detect when an open item's stored edit_revision advances above a running run's
// staged revision (§6.6, OQ-RA2).
type EditTracker struct {
	mu   sync.Mutex
	runs map[string]ActiveRunEditState
}

// NewEditTracker constructs an empty EditTracker.
func NewEditTracker() *EditTracker {
	return &EditTracker{runs: map[string]ActiveRunEditState{}}
}

// Track records the staged edit_revision for an active run.
func (t *EditTracker) Track(runID, itemID string, editRevision int) {
	if t == nil || runID == "" || itemID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.runs == nil {
		t.runs = map[string]ActiveRunEditState{}
	}
	t.runs[runID] = ActiveRunEditState{
		RunID:        runID,
		ItemID:       itemID,
		EditRevision: editRevision,
	}
}

// Untrack removes a run from edit-revision tracking once it finishes or is canceled.
func (t *EditTracker) Untrack(runID string) {
	if t == nil || runID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.runs, runID)
}

// TrackedRevision returns the staged edit_revision for runID, if tracked.
func (t *EditTracker) TrackedRevision(runID string) (int, bool) {
	if t == nil || runID == "" {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.runs[runID]
	return st.EditRevision, ok
}

// Snapshot returns a copy of all currently tracked active runs.
func (t *EditTracker) Snapshot() []ActiveRunEditState {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.runs) == 0 {
		return nil
	}
	out := make([]ActiveRunEditState, 0, len(t.runs))
	for _, st := range t.runs {
		out = append(out, st)
	}
	return out
}

// StaleRuns returns every tracked active run whose open item's stored edit_revision
// has advanced strictly above the active run's staged edit_revision.
func (t *EditTracker) StaleRuns(r *store.Reader) ([]ActiveRunEditState, error) {
	snap := t.Snapshot()
	if len(snap) == 0 || r == nil {
		return nil, nil
	}
	type itemRev struct {
		open bool
		rev  int
	}
	cache := make(map[string]itemRev, len(snap))
	var stale []ActiveRunEditState
	for _, st := range snap {
		cached, ok := cache[st.ItemID]
		if !ok {
			var state string
			err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, st.ItemID).Scan(&state)
			if errors.Is(err, sql.ErrNoRows) {
				cache[st.ItemID] = itemRev{}
				continue
			}
			if err != nil {
				return nil, err
			}
			open := state != "done" && state != "closed" && state != "withdrawn" && state != "landed" && state != "resolved-elsewhere"
			var rev int
			if open {
				rev, err = item.CurrentEditRevision(r, st.ItemID)
				if err != nil {
					return nil, err
				}
			}
			cached = itemRev{open: open, rev: rev}
			cache[st.ItemID] = cached
		}
		if cached.open && cached.rev > st.EditRevision {
			stale = append(stale, st)
		}
	}
	return stale, nil
}
