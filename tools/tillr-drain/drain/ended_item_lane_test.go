package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type testWriteSteps struct {
	*workflowSteps
	proposal     string
	testWriteRun string
	commitFirst  bool
	nextItemRuns int
}

func (s *testWriteSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	report := "RESULT: done\n"
	if req.ItemID == "item-a" {
		id := strings.SplitN(req.RunID[strings.LastIndex(req.RunID, "-n")+2:], "-", 2)[0]
		switch id {
		case "1":
			proposalArtifact(s.t, s.f.root, req.RunID, s.proposal)
		case "2":
			s.testWriteRun = req.RunID
			if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
				return run.Record{}, "", err
			}
			if s.commitFirst {
				writeForkFile(s.t, filepath.Join(target, "tools/item-a/setup.go"), "package itema\n")
				runGit(s.t, target, "add", "tools/item-a/setup.go")
				runGit(s.t, target, "commit", "-qm", "setup before handoff")
			}
			writeForkFile(s.t, filepath.Join(target, "tools/item-a/failing_test.go"), "package itema\n// uncommitted test-write handoff\n")
			report = "Completed the test-write node. The changes are uncommitted as directed.\nRESULT: done\n"
		}
	} else {
		s.nextItemRuns++
	}
	path := filepath.Join(run.DurableDir(filepath.Join(s.f.laneRoot, req.LaneID), req.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return run.Record{}, "", err
	}
	if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-11-22T00:00:00Z",
		FinishedAt:   "2026-11-22T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

func TestClosingItemAfterTestWriteUncommittedWorkRestoresLane(t *testing.T) {
	f, l, baseSteps := plannedFixture(t)
	l.cfg.Policy.Seats["test-write"] = "fixture"
	steps := &testWriteSteps{
		workflowSteps: baseSteps,
		proposal: pieceProposal([]map[string]any{
			{"id": "tests", "seat": "test-write", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "write failing test"},
			{"id": "impl", "seat": "build", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "implement fix"},
		}),
	}
	l.cfg.Steps = steps
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	ctx := context.Background()

	// Run plan (n1) and test-write (n2). test-write leaves uncommitted files in lane-1.
	for i := 0; i < 6 && steps.testWriteRun == ""; i++ {
		var r LoopResult
		if stop, err := l.pass(ctx, &r); err != nil || stop != "" {
			t.Fatalf("pass %d: stop=%q err=%v", i, stop, err)
		}
		drainOwned(t, l, &LoopResult{})
	}
	if steps.testWriteRun == "" {
		t.Fatal("test-write step never ran")
	}
	// Let the test-write completion settle.
	var r LoopResult
	for i := 0; i < 6 && (i == 0 || l.activeCount() > 0); i++ {
		if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
			t.Fatalf("settle test-write %d: stop=%q err=%v", i, stop, err)
		}
		drainOwned(t, l, &r)
	}
	if l.activeCount() > 0 {
		t.Fatalf("test-write examination still active after settle passes")
	}
	laneWT := l.lanePath("lane-1")
	if status := runGit(t, laneWT, "status", "--porcelain", "--untracked-files=all"); !strings.Contains(status, "failing_test.go") {
		t.Fatalf("expected uncommitted test-write file in lane-1, got status=%q", status)
	}

	// Close item-a (the operator closes it as superseded). No other item takes lane-1 yet,
	// matching the 2026-11-21 incident where lane-4 sat idle until later offered work.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, "item-a", "superseded by ruling", "owner", l.cfg.Now())
		return err
	})

	// Next pass observes item-a closed: should save leftover work and restore lane-1.
	if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
		t.Fatalf("pass after close: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &r)
	if err := l.pruneRunRefs(ctx); err != nil {
		t.Fatalf("pruneRunRefs: %v", err)
	}

	// Now item-b becomes ready and is staged onto lane-1.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue' WHERE item_id='item-b'`)
		return err
	})

	// Staging the next item onto lane-1 must NOT refuse with lane-holds-uncommitted-work.
	stager := l.cfg.Stage.(*LaneStager)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := stager.Stage(ctx, StageSpec{
		ItemID:         "item-b",
		RunID:          "run-item-b-a1",
		LaneID:         "lane-1",
		Backend:        "fixture",
		WorkingDir:     WorktreeDir,
		BaseSHA:        base,
		RetryCandidate: &RetryCandidate{RunID: "run-prev", BaseSHA: base, HeadSHA: base},
	}); err != nil {
		if refusal := asLaneRefusal(err); refusal != nil && refusal.Reason == ReasonLaneUncommittedWork {
			t.Fatalf("lane-1 refused staging as %s after item-a closed: %v", refusal.Reason, err)
		}
		t.Fatalf("staging next item on lane-1 failed: %v", err)
	}

	// Verify lane-1's worktree was restored (clean) and the leftover work was saved under
	// a named ref recorded in an event that survived ref sweeping.
	if status := runGit(t, laneWT, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("lane-1 worktree still dirty after close: %q", status)
	}
	var savedRef string
	fixtureRead(t, f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = 'drain.ended-work-saved' AND object_type = 'run' AND object_id = ?`, steps.testWriteRun)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p struct {
				ItemID    string `json:"item_id"`
				ItemState string `json:"item_state"`
				LaneID    string `json:"lane_id"`
				Ref       string `json:"ref"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return err
			}
			if p.ItemID != "item-a" || p.ItemState != "closed" || p.LaneID != "lane-1" || p.Ref == "" {
				t.Errorf("unexpected ended-work-saved payload: %+v", p)
			}
			savedRef = p.Ref
		}
		return rows.Err()
	})
	if savedRef == "" {
		t.Fatalf("expected drain.ended-work-saved event for %s", steps.testWriteRun)
	}
	if got := runGit(t, f.root, "show", savedRef+":tools/item-a/failing_test.go"); !strings.Contains(got, "uncommitted test-write handoff") {
		t.Fatalf("saved ref %s missing test-write content: %q", savedRef, got)
	}
}

func TestAllTerminalEndingsSaveUncommittedWorkAndRestoreLane(t *testing.T) {
	head := func(t *testing.T, root string) string {
		t.Helper()
		return runGit(t, root, "rev-parse", TrunkRef)
	}
	cases := []struct {
		name      string
		wantState string
		finish    func(t *testing.T, f refusalLoopFixture, l *Loop)
	}{
		{
			name:      "closed",
			wantState: "closed",
			finish: func(t *testing.T, f refusalLoopFixture, l *Loop) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := item.Close(context.Background(), tx, "item-a", "superseded", "owner", l.cfg.Now())
					return err
				})
			},
		},
		{
			name:      "resolved-elsewhere",
			wantState: StateResolvedElsewhere,
			finish: func(t *testing.T, f refusalLoopFixture, l *Loop) {
				sha := head(t, f.root)
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := item.SetStateWithReceipt(context.Background(), tx, "item-a", StateResolvedElsewhere, l.cfg.Now(), item.MoveReceipt{
						Reason:      "covered by another commit",
						By:          "owner",
						ResolvesVia: "commit:" + sha,
					})
					return err
				})
			},
		},
		{
			name:      "landed",
			wantState: StateLanded,
			finish: func(t *testing.T, f refusalLoopFixture, l *Loop) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-a'`, StateLanded)
					return err
				})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l, baseSteps := plannedFixture(t)
			l.cfg.Policy.Seats["test-write"] = "fixture"
			steps := &testWriteSteps{
				workflowSteps: baseSteps,
				proposal: pieceProposal([]map[string]any{
					{"id": "tests", "seat": "test-write", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "write failing test"},
					{"id": "impl", "seat": "build", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "implement fix"},
				}),
			}
			l.cfg.Steps = steps
			l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
			ctx := context.Background()

			for i := 0; i < 6 && steps.testWriteRun == ""; i++ {
				var r LoopResult
				if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
					t.Fatalf("pass %d: stop=%q err=%v", i, stop, err)
				}
				drainOwned(t, l, &r)
			}
			var r LoopResult
			for i := 0; i < 6 && (i == 0 || l.activeCount() > 0); i++ {
				if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
					t.Fatalf("settle %d: stop=%q err=%v", i, stop, err)
				}
				drainOwned(t, l, &r)
			}
			if l.activeCount() > 0 {
				t.Fatalf("examination still active after settle passes")
			}

			tc.finish(t, f, l)

			if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
				t.Fatalf("pass after %s: stop=%q err=%v", tc.name, stop, err)
			}
			drainOwned(t, l, &r)
			if err := l.pruneRunRefs(ctx); err != nil {
				t.Fatalf("pruneRunRefs: %v", err)
			}

			var saved EndedWorkSaved
			fixtureRead(t, f, func(rd *store.Reader) error {
				var raw []byte
				if err := rd.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`, endedWorkSavedKind, steps.testWriteRun).Scan(&raw); err != nil {
					return err
				}
				return json.Unmarshal(raw, &saved)
			})
			if saved.ItemID != "item-a" || saved.ItemState != tc.wantState || saved.LaneID != "lane-1" || saved.Ref != endedWorkPrefix+steps.testWriteRun {
				t.Fatalf("unexpected saved record: %+v", saved)
			}
			if got := runGit(t, f.root, "show", saved.Ref+":tools/item-a/failing_test.go"); !strings.Contains(got, "uncommitted test-write handoff") {
				t.Fatalf("saved ref %s missing content: %q", saved.Ref, got)
			}
			if status := runGit(t, l.lanePath("lane-1"), "status", "--porcelain", "--untracked-files=all"); status != "" {
				t.Fatalf("lane-1 still dirty after %s: %q", tc.name, status)
			}

			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='in-queue' WHERE item_id='item-b'`)
				return err
			})
			stager := l.cfg.Stage.(*LaneStager)
			base := head(t, f.root)
			if err := stager.Stage(ctx, StageSpec{
				ItemID:         "item-b",
				RunID:          "run-item-b-a1",
				LaneID:         "lane-1",
				Backend:        "fixture",
				WorkingDir:     WorktreeDir,
				BaseSHA:        base,
				RetryCandidate: &RetryCandidate{RunID: "run-prev", BaseSHA: base, HeadSHA: base},
			}); err != nil {
				t.Fatalf("staging next item after %s failed: %v", tc.name, err)
			}
		})
	}
}

func TestWorkflowReleaseAfterItemClosedSavesUncommittedHandoff(t *testing.T) {
	f, l, baseSteps := plannedFixture(t)
	l.cfg.Policy.Seats["test-write"] = "fixture"
	steps := &testWriteSteps{
		workflowSteps: baseSteps,
		commitFirst:   true,
		proposal: pieceProposal([]map[string]any{
			{"id": "tests", "seat": "test-write", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "write setup and failing test"},
			{"id": "impl", "seat": "build", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "implement fix"},
		}),
	}
	l.cfg.Steps = steps
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	ctx := context.Background()

	// Run plan (n1) and test-write (n2). Pause live handoff so item-a can be closed
	// immediately after n2 completes (before n2 is settled or n3 runs), forcing the
	// workflow-release path to save the uncommitted handoff and clean lane-1.
	l.pollOnly = true
	var r LoopResult
	for steps.testWriteRun == "" {
		stop, err := l.pass(ctx, &r)
		if err != nil || stop != "" {
			t.Fatalf("advance to n2: stop=%q err=%v", stop, err)
		}
		if l.activeCount() > 0 {
			c, _ := l.recvCompletion(context.Background())
			l.pushCompletion(c)
		}
	}
	// Close item-a immediately after n2 completed (before n2 settles / n3 runs).
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, "item-a", "no longer needed", "owner", l.cfg.Now())
		return err
	})
	l.pollOnly = false
	for {
		stop, err := l.pass(ctx, &r)
		if err != nil {
			t.Fatalf("release pass: %v", err)
		}
		if stop == StopQueueDrained {
			break
		}
		if stop != "" {
			t.Fatalf("release pass: unexpected stop=%q", stop)
		}
	}
	if err := l.pruneRunRefs(ctx); err != nil {
		t.Fatalf("pruneRunRefs: %v", err)
	}
	var saved EndedWorkSaved
	fixtureRead(t, f, func(rd *store.Reader) error {
		var raw []byte
		if err := rd.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND json_extract(payload, '$.item_id') = 'item-a' ORDER BY seq DESC LIMIT 1`, endedWorkSavedKind).Scan(&raw); err != nil {
			rows, _ := rd.Query(`SELECT kind, object_id, payload FROM events WHERE kind IN (?, 'drain.node-advanced', 'drain.refusal') ORDER BY seq`, endedWorkSavedKind)
			if rows != nil {
				defer rows.Close()
				for rows.Next() {
					var k, oid, pl string
					_ = rows.Scan(&k, &oid, &pl)
					t.Logf("event %s %s: %s", k, oid, pl)
				}
			}
			return err
		}
		return json.Unmarshal(raw, &saved)
	})
	if saved.Ref != endedWorkPrefix+steps.testWriteRun || saved.ItemState != "closed" {
		t.Fatalf("unexpected saved handoff: %+v", saved)
	}
	if got := runGit(t, f.root, "show", saved.Ref+":tools/item-a/failing_test.go"); !strings.Contains(got, "uncommitted test-write handoff") {
		t.Fatalf("saved handoff ref missing uncommitted file: %q", got)
	}
	if status := runGit(t, l.lanePath("lane-1"), "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("lane-1 still dirty after workflow release: %q", status)
	}
}

func TestSettleTerminalItemSavesUncommittedWorkAndSurvivesPrune(t *testing.T) {
	f, l, d, _ := savedFixture(t)
	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, d.ItemID, "closed before settlement", "owner", l.cfg.Now())
		return err
	})
	var work *pendingWork
	fixtureRead(t, f, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		work = works[d.ItemID]
		return nil
	})
	if err := l.settleTerminalItem(ctx, work, &itemTerminalError{ItemID: d.ItemID, State: "closed", Step: "plan"}); err != nil {
		t.Fatalf("settleTerminalItem: %v", err)
	}
	ref := endedWorkPrefix + d.RunRequest.RunID
	if got := runGit(t, f.root, "show", ref+":base.txt"); got != "earlier work" {
		t.Fatalf("saved ref %s missing uncommitted work: %q", ref, got)
	}
	if status := runGit(t, l.lanePath(d.LaneID), "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("lane still dirty after settleTerminalItem: %q", status)
	}
}

func TestReclaimEndedItemLanesLeavesActiveItemWorkUntouched(t *testing.T) {
	f, l, baseSteps := plannedFixture(t)
	l.cfg.Policy.Seats["test-write"] = "fixture"
	steps := &testWriteSteps{
		workflowSteps: baseSteps,
		proposal: pieceProposal([]map[string]any{
			{"id": "tests", "seat": "test-write", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "write failing test"},
			{"id": "impl", "seat": "build", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "implement fix"},
		}),
	}
	l.cfg.Steps = steps
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	ctx := context.Background()

	for i := 0; i < 6 && steps.testWriteRun == ""; i++ {
		var r LoopResult
		if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
			t.Fatalf("pass %d: stop=%q err=%v", i, stop, err)
		}
	}
	var r LoopResult
	if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
		t.Fatalf("settle: stop=%q err=%v", stop, err)
	}

	// item-a is still active (in-queue, not closed). reclaimEndedItemLanes must NOT touch lane-1.
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}
	if status := runGit(t, l.lanePath("lane-1"), "status", "--porcelain", "--untracked-files=all"); !strings.Contains(status, "failing_test.go") {
		t.Fatalf("active item's uncommitted work was unexpectedly cleared: %q", status)
	}
}

func TestReclaimEndedItemLanesSkipsPendingFoldAndTempSorts(t *testing.T) {
	f, l, baseSteps := plannedFixture(t)
	l.cfg.Policy.Seats["test-write"] = "fixture"
	steps := &testWriteSteps{
		workflowSteps: baseSteps,
		proposal: pieceProposal([]map[string]any{
			{"id": "tests", "seat": "test-write", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "write failing test"},
			{"id": "impl", "seat": "build", "access": "write", "write_scope": []string{"tools/item-a"}, "prompt": "implement fix"},
		}),
	}
	l.cfg.Steps = steps
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	ctx := context.Background()

	for i := 0; i < 6 && steps.testWriteRun == ""; i++ {
		var r LoopResult
		if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
			t.Fatalf("pass %d: stop=%q err=%v", i, stop, err)
		}
		drainOwned(t, l, &r)
	}
	var r LoopResult
	for i := 0; i < 6 && (i == 0 || l.activeCount() > 0); i++ {
		if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
			t.Fatalf("settle %d: stop=%q err=%v", i, stop, err)
		}
		drainOwned(t, l, &r)
	}

	var recorded []recordedSQLQuery
	l.cfg.EndedLaneQuery = func(query string, args []any) {
		recorded = append(recorded, recordedSQLQuery{query: query, args: args})
	}

	// 1. Idle lane belongs to active item-a (in-queue): must skip readPending.
	before := pendingHistoryCacheFor(f.storePath).Folds.Load()
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("active idle lane reclaimEndedItemLanes: %v", err)
	}
	if folds := pendingHistoryCacheFor(f.storePath).Folds.Load() - before; folds != 0 {
		t.Errorf("active idle lane folded pending history %d times, want 0", folds)
	}

	// 2. All on-disk lanes are leased: must skip readPending.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state = 'leased', retention_state='leased', run_id = 'busy-run' WHERE lane_id = 'lane-1'`)
		return err
	})
	before = pendingHistoryCacheFor(f.storePath).Folds.Load()
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("leased lane reclaimEndedItemLanes: %v", err)
	}
	if folds := pendingHistoryCacheFor(f.storePath).Folds.Load() - before; folds != 0 {
		t.Errorf("all-leased lanes folded pending history %d times, want 0", folds)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state = 'idle', retention_state='free', run_id = NULL WHERE lane_id = 'lane-1'`)
		return err
	})

	// 3. Positive control: item-a closes while lane-1 holds uncommitted work -> folds pending once and reclaims lane-1.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, "item-a", "superseded", "owner", l.cfg.Now())
		return err
	})
	// A lane-2 run opens its bracket while idle lane-1 still holds the ended item's
	// test-write handoff. Reclamation is the drain's write, not lane-2's escape.
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	epochs := l.idleLaneEpochs()
	watched := []string{"lane-1"}
	opening, err := l.snapshotIdleSiblings(ctx, l.lanePath("lane-2"), watched, epochs)
	if err != nil {
		t.Fatalf("opening sibling bracket: %v", err)
	}
	lanePath, err := canonicalDir(l.lanePath("lane-1"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(opening.Lanes, lanePath) {
		t.Fatalf("opening bracket did not watch lane-1: %v", opening.Lanes)
	}
	watchedDirty := false
	for _, worktree := range opening.Worktrees {
		if worktree.Path == lanePath && len(worktree.Status) > 0 {
			watchedDirty = true
		}
	}
	if !watchedDirty {
		t.Fatal("opening bracket did not capture lane-1's dirty status")
	}
	before = pendingHistoryCacheFor(f.storePath).Folds.Load()
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("ended item reclaimEndedItemLanes: %v", err)
	}
	if folds := pendingHistoryCacheFor(f.storePath).Folds.Load() - before; folds != 1 {
		t.Errorf("ended item reclamation folded pending history %d times, want 1", folds)
	}
	if status := runGit(t, l.lanePath("lane-1"), "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("lane-1 still dirty after reclamation: %q", status)
	}

	sibling := Decision{LaneID: "lane-2", RunRequest: &run.Request{RunID: "run-sibling-reclamation", ItemID: "item-b"}}
	var boundary LoopResult
	if _, err := l.closeAsyncBracket(ctx, sibling, l.cfg.Now(), opening, &boundary, watched, epochs); err != nil {
		t.Fatalf("closing sibling bracket: %v", err)
	}
	if check := lastBoundaryCheck(t, f, sibling.RunRequest.RunID); check["clean"] != true {
		t.Errorf("drain reclamation of idle lane-1 convicted lane-2: check=%v, stop step=%q detail=%q", check, boundary.StopStep, boundary.Detail)
	}

	// 4. Repeat pass while ended item's lane-1 sits idle and already clean: must skip readPending.
	before = pendingHistoryCacheFor(f.storePath).Folds.Load()
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("repeat clean ended lane reclaimEndedItemLanes: %v", err)
	}
	if folds := pendingHistoryCacheFor(f.storePath).Folds.Load() - before; folds != 0 {
		t.Errorf("already-clean ended lane folded pending history %d times on repeat pass, want 0", folds)
	}

	assertNoSQLiteTempSortOrEphemeral(t, f.storePath, recorded)
}

func TestEndedLaneOwnerOrderingMatchesChronologicalTieBreak(t *testing.T) {
	t.Parallel()
	earlierEvent := endedLaneOwner{runID: "run-1", itemID: "item-a", seq: 10}
	sameSeqRunEarly := endedLaneOwner{runID: "run-1a", itemID: "item-b", seq: 10, fromRuns: true, finishedAt: 100, startedAt: 50}
	sameSeqRunLate := endedLaneOwner{runID: "run-1b", itemID: "item-c", seq: 10, fromRuns: true, finishedAt: 100, startedAt: 60}
	laterEvent := endedLaneOwner{runID: "run-2", itemID: "item-d", seq: 11}

	if !sameSeqRunEarly.newerOrEqual(earlierEvent) || earlierEvent.newerOrEqual(sameSeqRunEarly) {
		t.Fatal("runs row at equal event_seq must win over event row")
	}
	if !sameSeqRunLate.newerOrEqual(sameSeqRunEarly) || sameSeqRunEarly.newerOrEqual(sameSeqRunLate) {
		t.Fatal("later startedAt at equal (seq, finishedAt) must win")
	}
	if !laterEvent.newerOrEqual(sameSeqRunLate) || sameSeqRunLate.newerOrEqual(laterEvent) {
		t.Fatal("higher seq must win regardless of source")
	}
}

func TestReclaimEndedItemLanesReportsUnsavedWorkOnceUntilChanged(t *testing.T) {
	f, l, _ := plannedFixture(t)
	var report bytes.Buffer
	l.cfg.Report = &report
	ctx := context.Background()

	// Use lane-1 worktree with a closed item's run and uncommitted work.
	laneWorktree := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
	writeForkFile(t, filepath.Join(laneWorktree, "leftover.go"), "package main\n")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes (lane_id, state) VALUES ('lane-1', 'idle')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-a', 'item-a', 'lane-1', 'fixture', 'exited', 1, 2)`); err != nil {
			return err
		}
		_, err := item.Close(ctx, tx, "item-a", "superseded", "owner", l.cfg.Now())
		return err
	})

	// Poison refs/tillr/ended/run-a so saveEndedItemWork fails with a deterministic error.
	headSHA := strings.TrimSpace(runGit(t, laneWorktree, "rev-parse", "HEAD"))
	runGit(t, laneWorktree, "update-ref", endedWorkPrefix+"run-a", headSHA)

	// Pass 1: condition first holds -> reported once and lane-1 taken out of rotation for waiting view.
	var r LoopResult
	if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
		t.Fatalf("pass 1: stop=%q err=%v", stop, err)
	}
	const wantPrefix = "holds uncommitted work from ended item item-a (closed) that could not be saved:"
	if got := strings.Count(report.String(), wantPrefix); got != 1 {
		t.Fatalf("after pass 1: report has %d occurrences of %q, want 1\nreport:\n%s", got, wantPrefix, report.String())
	}
	if n := laneEvents(t, f, laneRefusedKind, "lane-1"); n != 1 {
		t.Fatalf("after pass 1: %d drain.lane-refused events, want 1", n)
	}
	if cond := l.laneConditions["lane-1"]; cond == nil || !cond.out || cond.reason != ReasonLaneUncommittedWork {
		t.Fatalf("after pass 1: lane-1 condition = %+v, want out with %q", cond, ReasonLaneUncommittedWork)
	}

	// Pass 2: no state change -> must not repeat the report or record another event, while waiting view still holds.
	report.Reset()
	if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
		t.Fatalf("pass 2: stop=%q err=%v", stop, err)
	}
	if got := strings.Count(report.String(), wantPrefix); got != 0 {
		t.Fatalf("after pass 2 (unchanged): report has %d occurrences of %q, want 0\nreport:\n%s", got, wantPrefix, report.String())
	}
	if n := laneEvents(t, f, laneRefusedKind, "lane-1"); n != 1 {
		t.Fatalf("after pass 2 (unchanged): %d drain.lane-refused events, want 1", n)
	}
	if n := laneEvents(t, f, laneRestoredKind, "lane-1"); n != 0 {
		t.Fatalf("after pass 2 (unchanged): %d drain.lane-restored events, want 0", n)
	}

	// Pass 3: condition changes (different save failure) -> reported once again.
	otherCommit := strings.TrimSpace(runGit(t, laneWorktree, "commit-tree", headSHA+"^{tree}", "-p", headSHA, "-m", `{"run_id":"other-run","ref":"refs/tillr/ended/other-run"}`))
	runGit(t, laneWorktree, "update-ref", endedWorkPrefix+"run-a", otherCommit)
	report.Reset()
	if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
		t.Fatalf("pass 3: stop=%q err=%v", stop, err)
	}
	if got := strings.Count(report.String(), wantPrefix); got != 1 {
		t.Fatalf("after pass 3 (changed): report has %d occurrences of %q, want 1\nreport:\n%s", got, wantPrefix, report.String())
	}
	if !strings.Contains(report.String(), "names a different run") {
		t.Fatalf("after pass 3: expected new error in report:\n%s", report.String())
	}
	if n := laneEvents(t, f, laneRefusedKind, "lane-1"); n != 2 {
		t.Fatalf("after pass 3 (changed): %d drain.lane-refused events, want 2", n)
	}

	// Pass 4: remove the poisoned ref so saveEndedItemWork succeeds and restores lane-1.
	runGit(t, laneWorktree, "update-ref", "-d", endedWorkPrefix+"run-a")
	report.Reset()
	if stop, err := l.pass(ctx, &r); err != nil || (stop != "" && stop != "queue-drained") {
		t.Fatalf("pass 4: stop=%q err=%v", stop, err)
	}
	if n := laneEvents(t, f, laneRestoredKind, "lane-1"); n != 1 {
		t.Fatalf("after pass 4 (resolved): %d drain.lane-restored events, want 1", n)
	}
	if cond := l.laneConditions["lane-1"]; cond != nil {
		t.Fatalf("after pass 4 (resolved): lane-1 condition = %+v, want nil", cond)
	}
}

func TestSaveEndedItemWorkRecordsKeptFilesAndBytes(t *testing.T) {
	readSaved := func(t *testing.T, f refusalLoopFixture, runID string) EndedWorkSaved {
		t.Helper()
		var saved EndedWorkSaved
		fixtureRead(t, f, func(rd *store.Reader) error {
			var raw []byte
			if err := rd.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`, endedWorkSavedKind, runID).Scan(&raw); err != nil {
				return err
			}
			return json.Unmarshal(raw, &saved)
		})
		return saved
	}

	t.Run("single two-byte scratch file", func(t *testing.T) {
		f, l, _ := plannedFixture(t)
		ctx := context.Background()
		wt := l.lanePath("lane-1")
		writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
		writeForkFile(t, filepath.Join(wt, "scratch.tmp"), "ok")

		saved, err := l.saveEndedItemWork(ctx, "lane-1", "run-item-a-a1-n1", "item-a", "closed", "ended-item-lane")
		if err != nil || !saved {
			t.Fatalf("saveEndedItemWork: saved=%v err=%v", saved, err)
		}
		got := readSaved(t, f, "run-item-a-a1-n1")
		if got.KeptFiles != 1 || got.KeptBytes != 2 {
			t.Fatalf("got kept_files=%d kept_bytes=%d, want 1 and 2 (payload=%+v)", got.KeptFiles, got.KeptBytes, got)
		}
		var commitRecord EndedWorkSaved
		body := runGit(t, f.root, "show", "-s", "--format=%B", got.Ref)
		if err := json.Unmarshal([]byte(body), &commitRecord); err != nil {
			t.Fatalf("unmarshal commit body: %v", err)
		}
		if commitRecord.KeptFiles != 1 || commitRecord.KeptBytes != 2 {
			t.Fatalf("commit record kept_files=%d kept_bytes=%d, want 1 and 2", commitRecord.KeptFiles, commitRecord.KeptBytes)
		}
	})

	t.Run("multiple files including duplicate content, deletion, and distinct staged copy", func(t *testing.T) {
		f, l, _ := plannedFixture(t)
		ctx := context.Background()
		wt := l.lanePath("lane-1")
		writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")

		// Add a tracked file on HEAD so we can delete it cleanly.
		writeForkFile(t, filepath.Join(wt, "tracked.txt"), "tracked")
		runGit(t, wt, "add", "tracked.txt")
		runGit(t, wt, "commit", "-qm", "add tracked file")

		// 1. Delete tracked.txt (1 file, 0 kept bytes).
		if err := os.Remove(filepath.Join(wt, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		// 2. Two untracked files with identical 5-byte content (2 files, 10 bytes).
		writeForkFile(t, filepath.Join(wt, "dup1.txt"), "hello")
		writeForkFile(t, filepath.Join(wt, "dup2.txt"), "hello")
		// 3. One file staged with 4 bytes, then modified in working copy to 9 bytes (1 file, 13 bytes).
		writeForkFile(t, filepath.Join(wt, "staged.txt"), "four")
		runGit(t, wt, "add", "staged.txt")
		writeForkFile(t, filepath.Join(wt, "staged.txt"), "ninebytes")

		saved, err := l.saveEndedItemWork(ctx, "lane-1", "run-item-a-a2-n1", "item-a", "closed", "ended-item-lane")
		if err != nil || !saved {
			t.Fatalf("saveEndedItemWork: saved=%v err=%v", saved, err)
		}
		got := readSaved(t, f, "run-item-a-a2-n1")
		if got.IndexRef == "" {
			t.Fatalf("expected separate index_ref for diverged staged file: %+v", got)
		}
		if got.KeptFiles != 4 || got.KeptBytes != 23 {
			t.Fatalf("got kept_files=%d kept_bytes=%d, want 4 and 23 (payload=%+v)", got.KeptFiles, got.KeptBytes, got)
		}
	})
}

type recordedSQLQuery struct {
	query string
	args  []any
}

func assertNoSQLiteTempSortOrEphemeral(t *testing.T, storePath string, queries []recordedSQLQuery) {
	t.Helper()
	if len(queries) == 0 {
		t.Fatal("expected at least one recorded SQL query")
	}
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		for _, q := range queries {
			planRows, err := r.Query("EXPLAIN QUERY PLAN "+q.query, q.args...)
			if err != nil {
				return err
			}
			var plans []string
			for planRows.Next() {
				var id, parent, unused int
				var detail string
				if err := planRows.Scan(&id, &parent, &unused, &detail); err != nil {
					planRows.Close()
					return err
				}
				plans = append(plans, detail)
			}
			if err := planRows.Err(); err != nil {
				planRows.Close()
				return err
			}
			planRows.Close()
			joinedPlan := strings.Join(plans, "; ")
			if strings.Contains(joinedPlan, "TEMP B-TREE") {
				t.Errorf("query uses SQLite temp B-tree:\n  sql:  %s\n  plan: %s", q.query, joinedPlan)
			}

			vdbeRows, err := r.Query("EXPLAIN "+q.query, q.args...)
			if err != nil {
				return err
			}
			var forbidden []string
			for vdbeRows.Next() {
				var addr int
				var opcode string
				var p1, p2, p3 int
				var p4 sql.NullString
				var p5 int
				var comment sql.NullString
				if err := vdbeRows.Scan(&addr, &opcode, &p1, &p2, &p3, &p4, &p5, &comment); err != nil {
					vdbeRows.Close()
					return err
				}
				switch opcode {
				case "SorterOpen", "SorterInsert", "SorterSort", "SorterNext", "OpenEphemeral", "OpenAutoindex":
					forbidden = append(forbidden, opcode)
				}
				if strings.Contains(p4.String, "json_group_array") {
					forbidden = append(forbidden, "AggStep("+p4.String+")")
				}
			}
			if err := vdbeRows.Err(); err != nil {
				vdbeRows.Close()
				return err
			}
			vdbeRows.Close()
			if len(forbidden) > 0 {
				t.Errorf("query uses SQLite temp sorter/ephemeral opcodes %v:\n  sql: %s", forbidden, q.query)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotWorkInventoriesUntrackedAndSkipsSpecialFiles(t *testing.T) {
	t.Parallel()
	laneRoot := t.TempDir()
	wt := filepath.Join(laneRoot, "lane-1", WorktreeDir)
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", wt}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(wt, "seed"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "seed")
	git("commit", "-q", "-m", "seed")
	if err := os.MkdirAll(filepath.Join(wt, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"out/a", "out/b", "top"} {
		if err := os.WriteFile(filepath.Join(wt, name), []byte("12345"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(wt, "pipe"), 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	l := &Loop{cfg: LoopConfig{Root: wt, LaneRoot: laneRoot}}
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
	snap, err := l.snapshotWork(context.Background(), "lane-1", "run-x")
	if err != nil {
		t.Fatalf("snapshotWork: %v", err)
	}
	u := snap.Untracked
	if u.Files != 3 || u.Bytes != 15 || len(u.TopDirs) == 0 || u.TopDirs[0] != "out" {
		t.Fatalf("inventory = %+v", u)
	}
	if len(snap.Files) != 3 {
		t.Fatalf("files = %+v, want the three regular files", snap.Files)
	}
}

func TestUntrackedOverBoundEndedSaveHoldsCheckoutWithTrackedEditsSaved(t *testing.T) {
	f, l, _ := plannedFixture(t)
	ctx := context.Background()
	l.cfg.PostLanding.Preservation.MaxUntrackedFiles = 1
	wt := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
	writeForkFile(t, filepath.Join(wt, "tracked.txt"), "tracked")
	runGit(t, wt, "add", "tracked.txt")
	runGit(t, wt, "commit", "-qm", "add tracked file")
	writeForkFile(t, filepath.Join(wt, "tracked.txt"), "edited")
	if err := os.MkdirAll(filepath.Join(wt, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt, "build/a.o"), "a")
	writeForkFile(t, filepath.Join(wt, "build/b.o"), "b")

	saved, err := l.saveEndedItemWork(ctx, "lane-1", "run-item-a-a1-n1", "item-a", "closed", "ended-item-lane")
	if !saved || lanepool.AsUntrackedBound(err) == nil {
		t.Fatalf("saveEndedItemWork: saved=%v err=%v, want a saved tracked edit and an untracked-bound hold", saved, err)
	}
	if got := runGit(t, wt, "show", endedWorkPrefix+"run-item-a-a1-n1:tracked.txt"); got != "edited" {
		t.Fatalf("saved tracked.txt = %q, want the tracked edit", got)
	}
	if out, err := exec.Command("git", "-C", wt, "cat-file", "-e", endedWorkPrefix+"run-item-a-a1-n1:build/a.o").CombinedOutput(); err == nil {
		t.Fatalf("an over-bound untracked file was saved: %s", out)
	}
	for _, name := range []string{"build/a.o", "build/b.o"} {
		if _, err := os.Stat(filepath.Join(wt, name)); err != nil {
			t.Fatalf("untracked %s was removed: %v", name, err)
		}
	}
	refusal := endedSaveRefusal("lane-1", "run-item-a-a1-n1", "item-a", "closed", err)
	if refusal.Reason != ReasonUntrackedSaveBoundExceeded || !strings.Contains(refusal.Error(), "build") {
		t.Fatalf("refusal = %q %q, want %s naming build", refusal.Reason, refusal.Error(), ReasonUntrackedSaveBoundExceeded)
	}
	_ = f
}

func TestSaveEndedItemWorkDetectsAndPreservesNestedUntrackedFiles(t *testing.T) {
	f, l, _ := plannedFixture(t)
	ctx := context.Background()
	wt := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
	if err := os.MkdirAll(filepath.Join(wt, "nested/deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt, "nested/deep/note.txt"), "nested note")

	saved, err := l.saveEndedItemWork(ctx, "lane-1", "run-item-a-a1-n1", "item-a", "closed", "ended-item-lane")
	if err != nil || !saved {
		t.Fatalf("saveEndedItemWork: saved=%v err=%v, want saved=true err=nil", saved, err)
	}
	if got := runGit(t, wt, "show", endedWorkPrefix+"run-item-a-a1-n1:nested/deep/note.txt"); got != "nested note" {
		t.Fatalf("saved nested/deep/note.txt = %q, want %q", got, "nested note")
	}
	_ = f
}
