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

// A worker run (no design_run_id) that puts its item into conflict-whale, and whose verify-triage
// fault names the same run, leaves the item blocked on the whale. A valid operator retry of that
// run must clear the whale conflict and return the item to the queue without a manual state call.
func TestRetryOfWorkerRunReleasesConflictWhaleHold(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := l.laneBase(d.LaneID)
	if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(f.root, d.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
	runID := d.RunRequest.RunID
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-" + runID, ItemID: d.ItemID, RunID: runID, BodyRef: "docs/work.md#work", Text: "worker conflict", Status: "whale", WaitingOn: "whale", Mover: "whale"}, at)
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: runID, LaneID: d.LaneID}, reasonVerifyTriage, "repeated verifier finding"); err != nil {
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
		if state.String != "blocked" || waiter.String != "whale" {
			t.Fatalf("before retry: state=%q waiter=%q, want blocked on whale", state.String, waiter.String)
		}
		return nil
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: d.ItemID, RunID: runID, By: "whale", Why: "trunk is fixed", At: at.Add(time.Minute)})
		return err
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var waiting sql.NullString
		if err := r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id=?`, d.ItemID).Scan(&state, &waiting); err != nil {
			return err
		}
		if state != "in-queue" {
			t.Fatalf("after retry: state=%q waiting_on=%q, want in-queue", state, waiting.String)
		}
		if p := planFor(t, l, d.ItemID); p.Reason == "conflict-whale" {
			t.Fatalf("after retry: planner still holds on conflict-whale")
		}
		return nil
	})
}

// A verify-triage fault names the retried run, but the conflict whale hold belongs to a different
// worker run. The retry must not release that unrelated hold: the item stays blocked on the whale.
func TestRetryOfWorkerRunKeepsUnrelatedConflictWhaleHold(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := l.laneBase(d.LaneID)
	if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(f.root, d.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
	runID := d.RunRequest.RunID
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-other-run", ItemID: d.ItemID, RunID: "run-other-worker", BodyRef: "docs/work.md#work", Text: "unrelated worker conflict", Status: "whale", WaitingOn: "whale", Mover: "whale"}, at)
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: runID, LaneID: d.LaneID}, reasonVerifyTriage, "repeated verifier finding"); err != nil {
		t.Fatal(err)
	}
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: d.ItemID, RunID: runID, By: "whale", Why: "trunk is fixed", At: at.Add(time.Minute)})
		return err
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var waiting sql.NullString
		if err := r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id=?`, d.ItemID).Scan(&state, &waiting); err != nil {
			return err
		}
		if state == "in-queue" {
			t.Fatalf("retry of run %s released the unrelated whale hold of another run: state=%q waiting_on=%q", runID, state, waiting.String)
		}
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		if c := conflicts[d.ItemID]; c.Status != "whale" || c.RunID != "run-other-worker" {
			t.Fatalf("unrelated whale conflict changed: %+v", c)
		}
		return nil
	})
}
