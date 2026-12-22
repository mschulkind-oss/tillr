package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestWorkThenJudgeHonorsItemSeat verifies that work-then-judge@v1 gives the work stage the
// item's seat on fresh, default, and stored-graph loads, while the judge stage keeps review.
func TestWorkThenJudgeHonorsItemSeat(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	policy := &Policy{Seats: map[string]string{"build": "fixture", "review": "fixture", "design": "fixture", "docs": "fixture", "tricky": "fixture"}}
	const ref = "work-then-judge@v1"
	for _, seat := range []string{"design", "docs", "tricky"} {
		t.Run(seat, func(t *testing.T) {
			t.Parallel()
			assertStages := func(label string, w *Workflow) {
				t.Helper()
				if w == nil || len(w.Stages) != 2 {
					t.Fatalf("%s: workflow = %+v, want two stages", label, w)
				}
				if got := w.Stages[0].Seat; got != seat {
					t.Fatalf("%s: work seat = %q, want %q", label, got, seat)
				}
				if got := w.Stages[1].Seat; got != "review" {
					t.Fatalf("%s: judge seat = %q, want review", label, got)
				}
			}

			row := itemRow{ItemID: "item-a", Seat: seat, Workflow: ref}
			fresh, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, row, nil, policy)
			if err != nil || selected != ref || source != "block" {
				t.Fatalf("fresh selection = (%q, %q, %v), want (%q, block, nil)", selected, source, err, ref)
			}
			assertStages("fresh", fresh)

			defaultRow := itemRow{ItemID: "item-a", Seat: seat}
			defaults := map[string]string{seat: ref}
			defaulted, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, defaultRow, defaults, policy)
			if err != nil || selected != ref || source != "default" {
				t.Fatalf("default selection = (%q, %q, %v), want (%q, default, nil)", selected, source, err, ref)
			}
			assertStages("default", defaulted)

			// A graph stored with the shipped build seat must be reloaded onto the item's seat.
			shipped, err := loadWorkflow(root, ref, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(shipped)
			if err != nil {
				t.Fatal(err)
			}
			reloaded, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{selected: ref, source: "block", graph: string(raw)}, root, row, nil, policy)
			if err != nil || selected != ref || source != "block" {
				t.Fatalf("stored selection = (%q, %q, %v), want (%q, block, nil)", selected, source, err, ref)
			}
			assertStages("stored", reloaded)
		})
	}

	t.Run("long stored default", func(t *testing.T) {
		shipped, err := loadWorkflow(root, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		long := *shipped
		long.Name = "work-then-judge-long"
		raw, err := json.Marshal(&long)
		if err != nil {
			t.Fatal(err)
		}
		const longRef = "work-then-judge-long@v1"
		w, selected, source, err := selectWorkflowFromStored(
			storedWorkflowSelection{selected: longRef, source: "default", graph: string(raw)},
			root,
			itemRow{ItemID: "item-a", Seat: "tricky"},
			map[string]string{"tricky": longRef},
			policy,
		)
		if err != nil || selected != longRef || source != "default" {
			t.Fatalf("long default selection = (%q, %q, %v), want (%q, default, nil)", selected, source, err, longRef)
		}
		if w == nil || len(w.Stages) != 2 || w.Stages[0].Seat != "tricky" || w.Stages[1].Seat != "review" {
			t.Fatalf("long default workflow = %+v, want work/tricky and judge/review", w)
		}
	})

	t.Run("unmapped seat", func(t *testing.T) {
		t.Parallel()
		row := itemRow{ItemID: "item-a", Seat: "nope", Workflow: ref}
		_, _, _, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, row, nil, policy)
		if err == nil || !strings.Contains(err.Error(), "workflow-unknown-seat: work: seat nope is not mapped by policy") {
			t.Fatalf("unmapped seat error = %v, want workflow-unknown-seat", err)
		}
	})
}

// TestWorkThenJudgeSeatDispatchAfterRetry verifies the seat at the process boundary, not only
// in the resolved graph: the initial work request and the work request after a judge rejection
// both receive the item's tricky seat, while the judge receives review.
func TestWorkThenJudgeSeatDispatchAfterRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		ref  string
		long bool
	}{
		{name: "standard", ref: "work-then-judge@v1"},
		{name: "long", ref: "work-then-judge-long@v1", long: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
			if tc.long {
				standardPath := filepath.Join(f.root, "config", "tillr", "workflows", "work-then-judge@v1.json")
				raw, err := os.ReadFile(standardPath)
				if err != nil {
					t.Fatal(err)
				}
				longPath := filepath.Join(f.root, "config", "tillr", "workflows", tc.ref+".json")
				writeForkFile(t, longPath, strings.Replace(string(raw), `"name": "work-then-judge"`, `"name": "work-then-judge-long"`, 1))
				runGit(t, f.root, "add", longPath)
				runGit(t, f.root, "commit", "-qm", "load long work-then-judge workflow")
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET seat='tricky', workflow=? WHERE item_id='item-a'`, tc.ref)
				return err
			})
			l.cfg.Policy.Seats["tricky"] = "fixture"
			steps := &workThenJudgeNormalFailSteps{gitLeanSteps: base, rejectAttempts: 1}
			l.cfg.Steps = steps

			result := &LoopResult{}
			for i := 0; i < 12; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
				steps.mu.Lock()
				runCount := len(steps.runs)
				steps.mu.Unlock()
				if runCount >= 3 {
					break
				}
			}
			steps.mu.Lock()
			runs := append([]run.Request(nil), steps.runs...)
			steps.mu.Unlock()
			if len(runs) < 3 {
				t.Fatalf("dispatched %d runs, want initial work, judge, and retry work", len(runs))
			}
			if runs[0].NodeID != "work" || runs[0].Seat != "tricky" || runs[0].Backend != "fixture" {
				t.Fatalf("initial dispatched request = %+v, want work on tricky/fixture", runs[0])
			}
			if runs[1].NodeID != "judge" || runs[1].Seat != "review" {
				t.Fatalf("judge dispatched request = %+v, want judge on review", runs[1])
			}
			if runs[2].NodeID != "work" || runs[2].Seat != "tricky" || runs[2].Backend != "fixture" || runs[2].Attempt != 2 {
				t.Fatalf("retry dispatched request = %+v, want attempt-2 work on tricky/fixture", runs[2])
			}
		})
	}
}

// TestWorkThenJudgeSeatChangeAfterRejectionRebindsRetry refuses attempt 1 of work-then-judge on
// build at the gate, which retains the build worker session and its workflow snapshot. The item
// is then switched to tricky and planned again: the retained graph must rebind the work node to
// tricky, so the planner starts a fresh session on tricky's backend, not a resumed build session.
func TestWorkThenJudgeSeatChangeAfterRejectionRebindsRetry(t *testing.T) {
	f, l, _ := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	declareWorkerResumeFixture(t, l)
	l.cfg.Policy.Seats["tricky"] = "fixture-tricky"
	l.cfg.Policy.Backends["fixture-tricky"] = Backend{Adapter: fixtureAdapterPath(t)}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["candidate.txt"]', body_ref='', seat='build', workflow='work-then-judge@v1' WHERE item_id='item-a'`)
		return err
	})
	first := mustPlan(t, l)[0]
	if first.decision.RunRequest == nil || first.decision.RunRequest.Backend != "fixture" {
		t.Fatalf("attempt 1 decision %+v, want work on backend fixture", first.decision.RunRequest)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	dir := l.laneDirPath(first.decision.LaneID)
	writeForkFile(t, filepath.Join(dir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, FenceFile), "candidate.txt\n")
	seedRunRecordFiles(t, f.root, dir, first.decision.RunRequest.RunID, "", base)
	target := l.laneTarget(first.decision.LaneID)
	writeForkFile(t, filepath.Join(target, "candidate.txt"), "first\n")
	runGit(t, target, "add", "candidate.txt")
	runGit(t, target, "commit", "-qm", "first")
	finishRefused(t, f, l, first, RefusalGate, "fixture refusal", "documents", "dead anchor")
	if stop := l.abandon(context.Background(), first.decision.LaneID, first.decision.RunRequest.RunID, runGit(t, target, "rev-parse", "HEAD")); stop != "" {
		t.Fatal(stop)
	}
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat='tricky' WHERE item_id='item-a'`)
		return err
	})
	retry := mustPlan(t, l)
	if len(retry) != 1 || retry[0].decision.RunRequest == nil {
		t.Fatalf("retry plan = %+v, want one work dispatch", retry)
	}
	req := retry[0].decision.RunRequest
	if req.Seat != "tricky" || req.Backend != "fixture-tricky" {
		t.Fatalf("retry request = %+v, want work on tricky/fixture-tricky", req)
	}
	if req.SessionTurn || req.Resume {
		t.Fatalf("retry resumed the build session; want a fresh session on tricky")
	}
	if retry[0].decision.Returned == nil || retry[0].decision.Returned.WorkerSession == nil || retry[0].decision.Returned.WorkerSession.Workflow == nil {
		t.Fatalf("retry lost the retained worker session workflow snapshot")
	}
	if got := retry[0].decision.Returned.WorkerSession.Workflow.Stages[0].Seat; got != "build" {
		t.Fatalf("retained snapshot work seat = %s, want build (not mutated in place)", got)
	}
	if st := retry[0].decision.Workflow.Stages; st[0].Seat != "tricky" || st[1].Seat != "review" {
		t.Fatalf("rebound workflow seats work=%s judge=%s, want tricky/review", st[0].Seat, st[1].Seat)
	}
	if req.NodeID != "work" {
		t.Fatalf("retry node = %s, want work", req.NodeID)
	}
}
