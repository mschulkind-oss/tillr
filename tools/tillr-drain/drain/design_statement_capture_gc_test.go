package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// n1Settlement files a request, stages the n1 conflict-answer design run with its durable
// statement, and queues n2 so settlement runs exactly as the drain runs it.
type n1Settlement struct {
	f         refusalLoopFixture
	l         *Loop
	itemID    string
	n1, n2    string
	scN1      string
	n1Durable string
	head      string
	conflict  item.Conflict
	d         Decision
	rec       run.Record
}

func newN1Settlement(t *testing.T, words, statementFile string, statement []byte) n1Settlement {
	t.Helper()
	const n1, n2 = "run-cn-gc-n1", "run-cn-gc-n2"
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1
	itemID := fileFixtureRequestWith(t, f, words, "build", item.SingleWorkerWorkflow, requestFence, false)

	_, _, scN1, _, head := stageFixtureItemDir(t, f, itemID, n1)
	n1Durable := run.DurableDir(filepath.Join(l.cfg.LaneRoot, itemID), n1)
	writeCollectFile(t, filepath.Join(n1Durable, statementFile), string(statement))

	conflict := item.Conflict{
		ConflictID: "conflict-" + itemID, ItemID: itemID, RunID: "run-" + itemID + "-a1",
		Text: "Settle the filed request.", WaitingOn: "design", Status: "awaiting",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='not-started' WHERE item_id=?`, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id=?`, time.Now().UnixMilli()-30000, n1); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, conflict, time.Now().UTC()); err != nil {
			return err
		}
		d := Decision{ItemID: itemID, LaneID: itemID, Attempt: 2, NodeIndex: 1, AnswerRunID: n1,
			RunRequest: &run.Request{ItemID: itemID, LaneID: itemID, RunID: n2}}
		return appendEffect(tx, nodeAdvancedKind, n2, pendingWork{Decision: d, ParentRunID: n1, Ready: true}, time.Now().UTC())
	})
	c := conflict
	return n1Settlement{
		f: f, l: l, itemID: itemID, n1: n1, n2: n2, scN1: scN1, n1Durable: n1Durable, head: head, conflict: c,
		d:   Decision{ItemID: itemID, LaneID: itemID, Attempt: 2, NodeIndex: 1, AnswerRunID: n1, BlockConflict: &c, RunRequest: &run.Request{ItemID: itemID, LaneID: itemID, RunID: n2}},
		rec: run.Record{RunID: n1, State: run.StateExited, ExitCode: intPtr(0)},
	}
}

// settle runs n1 settlement (settleConflictAnswerMechanical) on the durable statement.
func (s n1Settlement) settle(t *testing.T) (bool, error) {
	t.Helper()
	return s.l.settleConflictAnswerMechanical(context.Background(), s.d, s.rec, s.scN1, s.head, s.head, &LoopResult{})
}

// TestDesignStatementsSurviveLRUGCBetweenN1AndN2 reproduces TILLR-452 end to end: n1 settlement
// captures the split statement to nodeOutputsDir, lru-bound disk-budget GC then runs before the
// check (n2) is staged and lands, and with n1's scratch copy gone the n2 staging and landing still
// read the durable statement and execute it.
func TestDesignStatementsSurviveLRUGCBetweenN1AndN2(t *testing.T) {
	ctx := context.Background()
	split := []byte(`{"parts":[{"label":"a","title":"A","share":"Implement A.","required":true,"criteria":["A works"]},` +
		`{"label":"b","title":"B","share":"Implement B.","required":true,"criteria":["B works"]}],"coverage":{}}` + "\n")
	s := newN1Settlement(t, "Split feature X and feature Y.\n", rewriteSplitFile, split)
	f, l, itemID, n1 := s.f, s.l, s.itemID, s.n1

	handled, err := s.settle(t)
	if err != nil || handled {
		t.Fatalf("settleConflictAnswerMechanical = (%v, %v), want (false, nil)", handled, err)
	}
	if _, err := os.Stat(filepath.Join(nodeOutputsDir(l.cfg.Root, n1), rewriteSplitFile)); err != nil {
		t.Fatalf("n1 settlement did not capture the split statement: %v", err)
	}

	// lru-bound GC runs between n1 settlement and n2 dispatch; n1's scratch is protected.
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(s.scN1); err != nil {
		t.Fatalf("n1 scratch collected under lru-bound: %v", err)
	}

	// The scratch copy is gone before n2 stages and lands.
	if err := os.RemoveAll(s.scN1); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(s.n1Durable); err != nil {
		t.Fatal(err)
	}

	// n2 staging reads the statement from the durable artifact.
	st := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot}
	conflict := s.conflict
	inputs, err := st.conflictCheckInputs(ctx, StageSpec{ItemID: itemID, LaneID: itemID, AnswerRunID: n1, BlockConflict: &conflict}, stagedItem{}, nil)
	if err != nil {
		t.Fatalf("conflictCheckInputs: %v", err)
	}
	staged := false
	for _, in := range inputs {
		if in[0] == rewriteSplitFile && in[1] == string(split) {
			staged = true
		}
	}
	if !staged {
		t.Fatalf("n2 staged inputs %v lack the durable split statement", inputs)
	}

	// n2 landing executes the split from the durable artifact and closes the conflict.
	c := conflict
	c.ObjectorHeadSHA = s.head
	cand := Candidate{ItemID: itemID, LaneID: itemID, RunID: s.n2, AnswerRunID: n1, BaseSHA: s.head, HeadSHA: s.head, BlockConflict: &c, ConflictAnswerOnTrunk: true}
	if err := l.recordBlockAnswer(ctx, cand); err != nil {
		t.Fatalf("recordBlockAnswer: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var splits int
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_splits WHERE parent_id = ?`, itemID).Scan(&splits); err != nil {
			return err
		}
		if splits != 1 {
			t.Fatalf("item_splits count = %d, want 1", splits)
		}
		var children int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE state = 'in-queue' AND item_id != ?`, itemID).Scan(&children); err != nil {
			return err
		}
		if children != 2 {
			t.Fatalf("child items count = %d, want 2", children)
		}
		return nil
	})
	got, ok := conflictOf(t, f, itemID)
	if !ok || got.Status != "closed" || got.DesignRunID != n1 {
		t.Fatalf("conflict = %+v (ok=%v), want closed by the n1 split", got, ok)
	}
}

func TestActivePendingWorkForCollectionDoesNotReserveAbandonedConflictChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*store.Tx, n1Settlement) error
	}{
		{"independent owner wait", func(tx *store.Tx, s n1Settlement) error {
			_, err := item.SetState(context.Background(), tx, s.itemID, "blocked", time.Now().UTC(), item.WaitingOn{Waiter: "owner", Reason: "operator hold"})
			return err
		}},
		{"check failed to start", func(tx *store.Tx, s n1Settlement) error {
			_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
				s.n2, s.itemID, s.itemID, "fixture", run.StateFailedToStart, 1, 2, 1)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newN1Settlement(t, "Split feature X and feature Y.\n", rewriteSplitFile, nil)
			fixtureWrite(t, s.f, func(tx *store.Tx) error { return tc.change(tx, s) })
			fixtureRead(t, s.f, func(r *store.Reader) error {
				works, _, err := readPendingHistory(r)
				if err != nil {
					return err
				}
				active, abandoned, err := activePendingWorkForCollection(r, works, nil)
				if err == nil && (active[s.itemID] != nil || !abandoned[s.itemID]) {
					t.Errorf("pending check classified as active=%t abandoned=%t, want abandoned", active[s.itemID] != nil, abandoned[s.itemID])
				}
				return err
			})
		})
	}
}

// TestMalformedN1SplitIsRefusedWithoutDurableCopy pins that a split statement n1 settlement cannot
// parse is refused and is never copied into nodeOutputsDir.
func TestMalformedN1SplitIsRefusedWithoutDurableCopy(t *testing.T) {
	s := newN1Settlement(t, "Split feature X and feature Y.\n", rewriteSplitFile, []byte(`{"parts":[`))
	if _, err := s.settle(t); err != nil {
		t.Fatalf("settleConflictAnswerMechanical: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nodeOutputsDir(s.l.cfg.Root, s.n1), rewriteSplitFile)); !os.IsNotExist(err) {
		t.Fatalf("malformed split persisted to nodeOutputsDir (stat err = %v)", err)
	}
}

// TestAmendmentStatementSurvivesScratchLossThroughN2 pins that amendment-statement.json, captured
// by n1 settlement, survives scratch loss: n2 staging stages it and n2 landing records the amendment.
func TestAmendmentStatementSurvivesScratchLossThroughN2(t *testing.T) {
	ctx := context.Background()
	stmt := []byte(`{"reasons":[{"flaw":"F2","evidence":"scope changed"}],"scope":["Deliver only what the tree establishes."]}`)
	s := newN1Settlement(t, "Implement the filed request.\n", amendmentStatementFile, stmt)
	f, l, itemID, n1 := s.f, s.l, s.itemID, s.n1

	if _, err := s.settle(t); err != nil {
		t.Fatalf("settleConflictAnswerMechanical: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nodeOutputsDir(l.cfg.Root, n1), amendmentStatementFile)); err != nil {
		t.Fatalf("n1 settlement did not capture the amendment statement: %v", err)
	}
	if err := os.RemoveAll(s.scN1); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(s.n1Durable); err != nil {
		t.Fatal(err)
	}

	st := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot}
	conflict := s.conflict
	inputs, err := st.conflictCheckInputs(ctx, StageSpec{ItemID: itemID, LaneID: itemID, AnswerRunID: n1, BlockConflict: &conflict}, stagedItem{}, nil)
	if err != nil {
		t.Fatalf("conflictCheckInputs: %v", err)
	}
	staged := false
	for _, in := range inputs {
		if in[0] == amendmentStatementFile && in[1] == string(stmt) {
			staged = true
		}
	}
	if !staged {
		t.Fatalf("n2 staged inputs %v lack the durable amendment statement", inputs)
	}

	c := conflict
	c.ObjectorHeadSHA = s.head
	cand := Candidate{ItemID: itemID, LaneID: itemID, RunID: s.n2, AnswerRunID: n1, BaseSHA: s.head, HeadSHA: s.head, BlockConflict: &c, ConflictAnswerOnTrunk: true}
	if err := l.recordBlockAnswer(ctx, cand); err != nil {
		t.Fatalf("recordBlockAnswer: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		ams, err := item.Amendments(r, itemID)
		if err != nil {
			return err
		}
		if len(ams) != 1 || ams[0].DesignRunID != n1 {
			t.Fatalf("amendments = %+v, want one recorded by %s", ams, n1)
		}
		return nil
	})
}

// TestReconcileOrphanedConflictChecksExecutesDurableN1SplitAfterScratchLoss pins that an orphaned
// n2 check executes a filed request's n1 split from nodeOutputsDir once n1's scratch is gone: the
// reconcile pass resolves n1 as the check's answer, settles from the durable split, and closes the
// conflict on n1's split. The lost candidate leaves no pending advance for n2.
func TestReconcileOrphanedConflictChecksExecutesDurableN1SplitAfterScratchLoss(t *testing.T) {
	const n1, n2 = "run-cn-orphan-n1", "run-cn-orphan-n2"
	split := []byte(`{"parts":[{"label":"a","title":"A","share":"Implement A.","required":true,"criteria":["A works"]},` +
		`{"label":"b","title":"B","share":"Implement B.","required":true,"criteria":["B works"]}],"coverage":{}}` + "\n")
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1
	itemID := fileFixtureRequestWith(t, f, "Split feature X and feature Y.\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	_, _, scN1, _, head := stageFixtureItemDir(t, f, itemID, n1)
	n1Durable := run.DurableDir(filepath.Join(l.cfg.LaneRoot, itemID), n1)
	writeCollectFile(t, filepath.Join(n1Durable, rewriteSplitFile), string(split))

	// n1 settles and captures the split durably, as the drain does before n2 is staged.
	conflict := filedRequestConflict(itemID)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id=?`, time.Now().UnixMilli()-30000, n1); err != nil {
			return err
		}
		return item.RecordConflict(tx, conflict, time.Now().UTC())
	})
	d := Decision{ItemID: itemID, LaneID: itemID, Attempt: 2, NodeIndex: 1, AnswerRunID: n1, BlockConflict: &conflict,
		RunRequest: &run.Request{ItemID: itemID, LaneID: itemID, RunID: n2}}
	rec := run.Record{RunID: n1, State: run.StateExited, ExitCode: intPtr(0)}
	if handled, err := l.settleConflictAnswerMechanical(context.Background(), d, rec, scN1, head, head, &LoopResult{}); err != nil || handled {
		t.Fatalf("settleConflictAnswerMechanical = (%v, %v), want (false, nil)", handled, err)
	}
	if err := os.RemoveAll(scN1); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(n1Durable); err != nil {
		t.Fatal(err)
	}

	// n2 passed, its candidate was lost, and the conflict still awaits its verdict.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='not-started' WHERE item_id=?`, itemID); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{RunID: n2, ItemID: itemID, LaneID: itemID, Backend: "designer",
			State: run.StateExited, ExitCode: intPtr(0), StartedAt: "2026-12-05T01:15:00Z", FinishedAt: "2026-12-05T01:18:56Z",
			ArtifactRefs: []run.ArtifactRef{}}); err != nil {
			return err
		}
		// n1 is the attempt-2 answer node run whose check is n2.
		if _, err := tx.Exec(`UPDATE node_runs SET node_id='answer', attempt=2 WHERE run_id=?`, n1); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,2,'check',?,'passed')`, itemID, n2); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('land-orphan',?,?,'v','landed','base1',?,'t0','t1',1)`, itemID, n2, head); err != nil {
			return err
		}
		c := conflict
		c.DesignRunID = n2
		return item.RecordConflict(tx, c, time.Now().UTC())
	})
	writeCollectFile(t, filepath.Join(nodeOutputsDir(l.cfg.Root, n2), "verdict"), orphanPassVerdict)

	reconcileAcrossRestart(t, f, l)
	if c, _ := conflictOf(t, f, itemID); c.Status != "closed" || c.DesignRunID != n1 {
		t.Fatalf("conflict = %s, design run %s; want closed by n1 %s", c.Status, c.DesignRunID, n1)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM item_splits WHERE parent_id = ?`, itemID); n != 1 {
		t.Fatalf("item_splits count = %d, want 1", n)
	}
}

// filedRequestConflict is the awaiting conflict a filed request's n1 answer settles.
func filedRequestConflict(itemID string) item.Conflict {
	return item.Conflict{ConflictID: "conflict-" + itemID, ItemID: itemID, RunID: "run-" + itemID + "-a1",
		Text: "Settle the filed request.", WaitingOn: "design", Status: "awaiting"}
}
