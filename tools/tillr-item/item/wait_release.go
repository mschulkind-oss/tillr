package item

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// WaitReleasedKind records why a named wait ended and which finished run it answered.
const WaitReleasedKind = "item.wait-released"

func init() {
	if err := event.Register(WaitReleasedKind, Utility); err != nil {
		panic(err)
	}
}

// LandedBlocker returns the item that fulfilled a named wait, if any: a landed item, or one
// resolved-elsewhere with a commit:<sha> resolution, or one resolved-elsewhere with an item:<id>
// resolution whose chain reaches such an item. Closed and doc:<path> resolutions are not
// fulfilments; an absent blocker supplies no evidence.
func LandedBlocker(r *store.Reader, wait *WaitingOn) (string, error) {
	if wait == nil {
		return "", nil
	}
	id, ok := strings.CutPrefix(wait.Waiter, "item:")
	if !ok || id == "" {
		return "", nil
	}
	fulfilled, err := fulfilsWait(r, id, map[string]bool{})
	if err != nil || !fulfilled {
		return "", err
	}
	return id, nil
}

// fulfilsWait reports whether itemID fulfils a wait: it landed, it resolved-elsewhere with a
// commit, or it resolved-elsewhere with an item:<target> that fulfils a wait itself. visited
// holds the items already followed, so a resolution cycle ends without fulfilment.
func fulfilsWait(r *store.Reader, itemID string, visited map[string]bool) (bool, error) {
	if visited[itemID] {
		return false, nil
	}
	visited[itemID] = true
	var state, resolvesVia string
	err := r.QueryRow(`SELECT state, resolves_via FROM items WHERE item_id=?`, itemID).Scan(&state, &resolvesVia)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if state == "landed" || resolvedElsewhereCommit(state, resolvesVia) != "" {
		return true, nil
	}
	target, ok := resolvedElsewhereItemTarget(state, resolvesVia)
	if !ok {
		return false, nil
	}
	return fulfilsWait(r, target, visited)
}

// resolvedElsewhereItemTarget returns the item a `resolved-elsewhere` transition names with
// `item:<id>`, or false when the state is not resolved-elsewhere or the resolution names no item.
func resolvedElsewhereItemTarget(state, resolvesVia string) (string, bool) {
	if state != "resolved-elsewhere" {
		return "", false
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(resolvesVia), "item:")
	target = strings.TrimSpace(target)
	return target, ok && target != ""
}

func recordWaitRelease(tx *store.Tx, id, blocker, reason string, at time.Time) error {
	if strings.TrimSpace(reason) == "" {
		reason = "blocker landed"
	}
	p := struct {
		Blocker string `json:"blocker"`
		RunID   string `json:"run_id,omitempty"`
		Reason  string `json:"reason"`
	}{Blocker: blocker, Reason: reason}
	hasRuns, err := hasReaderTable(tx.Reader(), "runs")
	if err != nil {
		return err
	}
	if hasRuns {
		err := tx.QueryRow(`SELECT run_id FROM runs WHERE item_id=? AND state IN (?, ?, ?, ?, ?, ?, ?)
			ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
			id, runStateExited, runStateFailedToStart, runStateTimedOut,
			runMachineSucceeded, runMachineFailed, runMachineInterrupted, runMachineCancelled).Scan(&p.RunID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: WaitReleasedKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at})
	return err
}

// resolvedElsewhereCommit returns the sha a `resolved-elsewhere` transition names with
// `commit:<sha>`, or "" when the state is not resolved-elsewhere or the resolution is not a commit
// (such as `doc:<path>`, which settles no external ticket and releases no waiter).
func resolvedElsewhereCommit(state, resolvesVia string) string {
	if state != "resolved-elsewhere" {
		return ""
	}
	sha, ok := strings.CutPrefix(strings.TrimSpace(resolvesVia), "commit:")
	if !ok {
		return ""
	}
	return strings.TrimSpace(sha)
}
