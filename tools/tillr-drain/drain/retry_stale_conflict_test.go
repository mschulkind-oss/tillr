package drain

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A design run that raised a conflict, then a stale raised conflict from an earlier design
// attempt, leave the item blocked on the owner (compliance-repeat). The operator's retry of
// the latest run must clear the owner hold and supersede the stale raised conflict, so the
// planner dispatches the item instead of refusing with "waiting on the design seat".
func TestRetryRefusesRetiredOwnerHoldOverStaleRaisedConflict(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := l.laneBase(d.LaneID)
	if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(f.root, d.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
	runID := d.RunRequest.RunID
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	// The latest run's own design conflict makes it a design run of this item.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-" + runID, ItemID: d.ItemID, RunID: runID, BodyRef: "docs/work.md#work", Text: "requires a design answer", Status: "raised", WaitingOn: "design", DesignRunID: runID}, at)
	})
	// A stale raised conflict from an earlier attempt names another design run.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-run-item-a-a2", ItemID: d.ItemID, RunID: "run-item-a-a2", BodyRef: "docs/work.md#work", Text: "stale design conflict", Status: "raised", WaitingOn: "design", DesignRunID: "run-item-a-a2"}, at.Add(time.Minute))
	})
	// The owner hold comes last: state=blocked, waiting on the owner for compliance-repeat.
	obs := parseObstacle("RESULT: blocked\nOBSTACLE: owner\nQUESTION: compliance-repeat: the same rule failed again. Which rule text is authoritative?\n")
	if err := l.recordObstacleHold(ctx, d, obs); err != nil {
		t.Fatal(err)
	}
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state, waiter sql.NullString
		if err := r.QueryRow(`SELECT state, json_extract(waiting_on,'$.waiter') FROM items WHERE item_id=?`, d.ItemID).Scan(&state, &waiter); err != nil {
			return err
		}
		if state.String != "blocked" || waiter.String != "design" {
			t.Fatalf("before retry: state=%q waiter=%q, want blocked on design", state.String, waiter.String)
		}
		return nil
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: d.ItemID, RunID: runID, By: "whale", Why: "compliance repeat was a false positive", At: at.Add(3 * time.Minute)})
		if err == nil {
			t.Fatal("expected design-owned conflict to reject a retry command")
		}
		return nil
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		var state, waiter string
		if err := r.QueryRow(`SELECT state, json_extract(waiting_on,'$.waiter') FROM items WHERE item_id=?`, d.ItemID).Scan(&state, &waiter); err != nil {
			return err
		}
		if state != "blocked" || waiter != "design" {
			t.Fatalf("after retry refusal: state=%q waiter=%q, want blocked/design", state, waiter)
		}
		return nil
	})
	if got := planFor(t, l, d.ItemID); got.Reason == ReasonConflictOwner || got.Reason == ReasonObstacleOwner {
		t.Fatalf("planner emitted retired owner reason: %+v", got)
	}
}

// staleOwnerConflict decides which raised conflict a retry may supersede under an owner hold.
// A raised conflict the owner hold does not name as its source is stale, whether an earlier
// attempt or the retry's own run raised it. An awaiting conflict, and a raised conflict whose
// owner hold names it as the source, are never stale. The hold's reason is the conflict's first
// line, as a conflict-owned wait records it.
func TestStaleOwnerConflictRule(t *testing.T) {
	const runID = "run-item-a-a4"
	for _, tc := range []struct {
		name, status, conflictRun, conflictWaiter, source string
		wantStale                                         bool
	}{
		{"earlier run raised", "raised", "run-item-a-a2", "design", "", true},
		{"earlier run raised, hold names another source", "raised", "run-item-a-a2", "design", "conflict:other", true},
		{"own run raised, source mismatch", "raised", runID, "design", "", true},
		{"own run raised, hold names it", "raised", runID, "owner", "conflict:conflict-" + runID, false},
		{"earlier run awaiting", "awaiting", "run-item-a-a2", "design", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := passFixture(t, "item-a")
			at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
			conflictID := "conflict-" + tc.conflictRun
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := item.RecordConflict(tx, item.Conflict{ConflictID: conflictID, ItemID: "item-a", RunID: tc.conflictRun, BodyRef: "docs/work.md#work", Text: "design conflict", Status: tc.status, WaitingOn: tc.conflictWaiter, DesignRunID: tc.conflictRun}, at); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on=? WHERE item_id='item-a'`,
					`{"waiter":"owner","reason":"design conflict","source":"`+tc.source+`"}`)
				return err
			})
			fixtureRead(t, f, func(r *store.Reader) error {
				got, err := staleOwnerConflict(r, "item-a", runID, true)
				if err != nil {
					return err
				}
				if (got != nil) != tc.wantStale {
					t.Fatalf("staleOwnerConflict = %v, want stale=%v", got, tc.wantStale)
				}
				return nil
			})
		})
	}
}
