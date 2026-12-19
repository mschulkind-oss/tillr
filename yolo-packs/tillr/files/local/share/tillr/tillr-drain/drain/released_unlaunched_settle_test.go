package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type classifyOnlySteps struct {
	*workflowSteps
}

func (s *classifyOnlySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	report := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	out := "RESULT: done\n"
	if req.NodeID == "classify" {
		dir := nodeOutputsDir(s.f.root, req.RunID)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(dir, deliveryOutput), `{"kind":"repo","write_paths":["tools/item-a/x.txt"]}`)
	} else {
		target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/"+req.RunID+".txt"), "finished\n")
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", "node")
	}
	writeForkFile(s.t, report, out)
	rec := run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: countPtr(0),
		StartedAt: "2026-12-01T00:00:00Z", FinishedAt: "2026-12-01T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, "", err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, out, err
}

// singleWorkerUnlaunchedBuildFixture runs classify to completion on a single-worker
// request workflow (classify -> build), leaving the build node recorded with
// LaneReleased=true, Ready=true, Examining=false, Candidate=nil, and no build run.
func singleWorkerUnlaunchedBuildFixture(t *testing.T) (refusalLoopFixture, *Loop, *classifyOnlySteps) {
	t.Helper()
	f, l, old := workflowLoopFixture(t, "")
	if err := os.MkdirAll(filepath.Join(f.root, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "bin/pi-forks.list"), "upstream/pi patch/pi\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "single-worker forks")
	old.firstHead = runGit(t, f.root, "rev-parse", TrunkRef)
	// With no fork catalog, only an unanchored request gets its classify node.
	l.cfg.ClassifyUnanchored = true
	l.cfg.Policy.Seats = map[string]string{"classify": "fixture", "build": "fixture", "scout": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='single-worker@v1', seat='build', allowed_paths='[]' WHERE item_id='item-a'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
		return err
	})
	steps := &classifyOnlySteps{workflowSteps: old}
	l.cfg.Steps = steps

	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.NodeIndex != 0 {
		t.Fatalf("initial plan = %+v, want dispatch node 0", p.decision)
	}
	ok, _, err := l.applyPlan(context.Background(), p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("apply classify: ok=%v err=%v", ok, err)
	}
	staged, err := l.stageDispatches(context.Background(), []Decision{p.decision}, runGit(t, f.root, "rev-parse", TrunkRef), &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage classify: %d, %v", len(staged), err)
	}
	if _, _, err := steps.Run(context.Background(), *staged[0].RunRequest); err != nil {
		t.Fatalf("run classify: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, staged[0].LaneID)
		return err
	})
	graphPass(t, l, &LoopResult{})

	w := pendingForTest(t, f, "item-a")
	if w.Examining {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, examinationReleasedKind, w.Decision.RunRequest.RunID, struct{}{}, l.cfg.Now())
		})
		w = pendingForTest(t, f, "item-a")
	}
	if !w.Ready || !w.LaneReleased || w.Examining || w.Candidate != nil || w.Decision.NodeIndex != 1 || w.ParentRunID != "run-item-a-a1-n1" {
		t.Fatalf("unexpected pending work after classify: %+v", w)
	}
	return f, l, steps
}

func runsForItem(runs []run.Request, itemID string) []run.Request {
	var out []run.Request
	for _, r := range runs {
		if r.ItemID == itemID {
			out = append(out, r)
		}
	}
	return out
}

func TestSettleUnlaunchedBuildAfterReleasedClassify(t *testing.T) {
	t.Run("closed_by_hand", func(t *testing.T) {
		f, l, steps := singleWorkerUnlaunchedBuildFixture(t)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-a'`)
			return err
		})
		next := replaceGraphLoop(t, f, l, steps)
		graphPass(t, next, &LoopResult{})

		w := pendingForTest(t, f, "item-a")
		if !w.Done {
			t.Fatalf("pending work after settling closed item = %+v, want Done=true", w)
		}
		if n := countStoreEvents(t, f.storePath, examinationDoneKind, "run-item-a-a1-n2"); n != 1 {
			t.Fatalf("examinationDoneKind count = %d, want 1", n)
		}
		if got := runsForItem(steps.runs, "item-a"); len(got) != 1 {
			t.Fatalf("item-a runs = %+v, want only classify run", got)
		}
		var state string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state)
		})
		if state != "closed" {
			t.Fatalf("item state = %q, want closed", state)
		}
	})

	t.Run("blocked_by_hand_then_ready", func(t *testing.T) {
		f, l, steps := singleWorkerUnlaunchedBuildFixture(t)
		var initialState string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&initialState)
		})
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-a'`)
			return err
		})
		next := replaceGraphLoop(t, f, l, steps)
		graphPass(t, next, &LoopResult{})

		w := pendingForTest(t, f, "item-a")
		if !w.Done {
			t.Fatalf("pending work after settling blocked item = %+v, want Done=true", w)
		}
		if n := countStoreEvents(t, f.storePath, examinationDoneKind, "run-item-a-a1-n2"); n != 1 {
			t.Fatalf("examinationDoneKind count = %d, want 1", n)
		}
		if got := runsForItem(steps.runs, "item-a"); len(got) != 1 {
			t.Fatalf("item-a runs while blocked = %+v, want only classify run", got)
		}

		// Re-opening the item to its ready state dispatches it again without crashing.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-a'`, initialState)
			return err
		})
		graphPass(t, next, &LoopResult{})
		if got := runsForItem(steps.runs, "item-a"); len(got) < 2 {
			t.Fatalf("expected item-a to dispatch again after returning to %q, runs = %+v, next plan = %+v", initialState, got, decisionFor(t, next, "item-a").decision)
		}
	})

	t.Run("old_lane_leased_by_other_item", func(t *testing.T) {
		f, l, steps := singleWorkerUnlaunchedBuildFixture(t)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-a'`); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id='run-item-b-a1', leased_until=NULL WHERE lane_id='lane-1'`)
			return err
		})
		next := replaceGraphLoop(t, f, l, steps)
		graphPass(t, next, &LoopResult{})

		w := pendingForTest(t, f, "item-a")
		if !w.Done {
			t.Fatalf("pending work after settling closed item with busy old lane = %+v, want Done=true", w)
		}
		if state, holder, _ := laneRow(t, f, "lane-1"); state != "leased" || holder != "run-item-b-a1" {
			t.Fatalf("lane-1 = %s/%s, want leased/run-item-b-a1 untouched", state, holder)
		}
	})
}
