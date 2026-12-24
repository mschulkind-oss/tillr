package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRetryAcceptsWriterRunForLatestPostGateReaderHold(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	writerRunID := d.RunRequest.RunID
	readerRunID := writerRunID + "-pgr-compliance-29a3e147-judge-fresh"
	readerAt := l.cfg.Now().Add(time.Second)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID:        readerRunID,
			ItemID:       d.ItemID,
			LaneID:       d.LaneID,
			Backend:      "fixture",
			Seat:         "compliance",
			Node:         "post-gate-compliance-29a3e147",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    readerAt.Format(time.RFC3339),
			FinishedAt:   readerAt.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		payload, err := json.Marshal(map[string]string{
			"writer_run_id":    writerRunID,
			"post_gate_reader": "compliance",
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind: judgeRequestKind, ObjectType: "run", ObjectID: &readerRunID,
			Payload: payload, At: readerAt,
		}); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE items SET state='blocked', waiting_on=? WHERE item_id=?`,
			`{"waiter":"owner","reason":"compliance-repeat"}`, d.ItemID)
		return err
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		priors, err := readPriorRuns(r)
		if err != nil {
			return err
		}
		_, latest := indexPriorRuns(priors)
		if latest[d.ItemID] != writerRunID {
			t.Fatalf("latest worker attempt = %q, want %q (reader %q is not an attempt)", latest[d.ItemID], writerRunID, readerRunID)
		}
		for _, requested := range []string{writerRunID, readerRunID} {
			inspect, supersede, err := postGateRetryRuns(r, d.ItemID, requested)
			if err != nil {
				return err
			}
			if inspect != readerRunID || supersede != writerRunID {
				t.Fatalf("postGateRetryRuns(%q) = (%q, %q), want (%q, %q)", requested, inspect, supersede, readerRunID, writerRunID)
			}
		}
		return nil
	})

	var retry Retry
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		retry, err = AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID: d.ItemID, RunID: writerRunID, By: "whale",
			Why: "repair the latest post-gate compliance finding", At: readerAt.Add(time.Second),
		})
		return err
	})
	if retry.SupersedesRunID != writerRunID {
		t.Fatalf("retry supersedes %q, want writer run %q", retry.SupersedesRunID, writerRunID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var waiting sql.NullString
		if err := r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id=?`, d.ItemID).Scan(&state, &waiting); err != nil {
			return err
		}
		if state != StateInQueue || waiting.String != "" {
			t.Fatalf("after retry: state=%q waiting_on=%q, want in-queue", state, waiting.String)
		}
		return nil
	})
}

// A run held on an owner obstacle leaves its item blocked on the design seat. When a verify-triage
// fault also names that run, tillr-drain retry must supersede the run and return the item
// to in-queue, so the loop dispatches it without a separate tillr-item state call.
func TestRetryClearsObstacleOwnerHoldAndReturnsItemToQueue(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := l.laneBase(d.LaneID)
	if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(f.root, d.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
	obs := parseObstacle("RESULT: blocked\nOBSTACLE: owner\nQUESTION: Which regression evidence should I provide?\n")
	if err := l.recordObstacleHold(ctx, d, obs); err != nil {
		t.Fatal(err)
	}
	c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
	if err := l.holdItemFault(ctx, c, reasonVerifyTriage, "repeated verifier finding"); err != nil {
		t.Fatal(err)
	}
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatal(err)
	}
	// The abolished owner hold is represented as a design wait before retry.
	fixtureRead(t, f, func(r *store.Reader) error {
		var state, waiter, reason sql.NullString
		if err := r.QueryRow(`SELECT state, json_extract(waiting_on,'$.waiter'), json_extract(waiting_on,'$.reason') FROM items WHERE item_id=?`, d.ItemID).Scan(&state, &waiter, &reason); err != nil {
			return err
		}
		if state.String != "blocked" || waiter.String != "design" || reason.String == "" {
			t.Fatalf("before retry: state=%q waiter=%q reason=%q, want blocked on design with a question", state.String, waiter.String, reason.String)
		}
		return nil
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: d.ItemID, RunID: d.RunRequest.RunID, By: "owner", Why: "Use the targeted test evidence", At: l.cfg.Now()})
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
		return nil
	})
	// The item is dispatchable: the planner now chooses a retry for it.
	if got := planFor(t, l, d.ItemID).Action; got != ActionRetry {
		t.Fatalf("after retry: planner action=%v, want ActionRetry", got)
	}
}
