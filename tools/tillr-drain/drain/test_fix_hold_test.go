package drain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func writeGateLog(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

type testFixSteps struct {
	obstacleRequestSteps
	mu        sync.Mutex
	gateCalls []Candidate
	runIDs    []string
	gateFn    func(c Candidate) (GateOutcome, error)
	replays   map[string]ReplayOutcome
	commitSeq int
}

func (s *testFixSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.commitSeq++
	seq := s.commitSeq
	s.runIDs = append(s.runIDs, req.RunID)
	s.mu.Unlock()
	if req.ItemID != "" && !IsTrunkFixer(req.ItemID) {
		target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
		name := req.ItemID + ".txt"
		path := filepath.Join(target, name)
		if err := os.WriteFile(path, []byte("change "+string(rune('0'+seq))+"\n"), 0o644); err != nil {
			return run.Record{}, "", err
		}
		runGit(s.t, target, "add", name)
		runGit(s.t, target, "commit", "-qm", "candidate commit "+req.ItemID)
	}
	return s.obstacleRequestSteps.Run(ctx, req)
}

func (s *testFixSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gateCalls = append(s.gateCalls, c)
	fn := s.gateFn
	s.mu.Unlock()
	return fn(c)
}

func (s *testFixSteps) Replay(_ context.Context, _ Candidate, rev string, _ []string) (ReplayOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if out, ok := s.replays[rev]; ok {
		return out, nil
	}
	return ReplayOutcome{Rev: rev, Known: true}, nil
}

func hasRefusalStep(t *testing.T, f refusalLoopFixture, itemID, step string) bool {
	t.Helper()
	var count int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT count(*) FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ? AND json_extract(payload, '$.step') = ?`,
			RefusalKind, itemID, step,
		).Scan(&count)
	})
	return count > 0
}

// TestCandidateHeldBehindOpenTestFixItemAndRegatedOnLanding verifies both halves
// of the open-test-fix hold on a single lane:
//  1. When a candidate's gate times out on a test that an open item names as
//     the test it fixes (and trunk replay does not confirm trunk red), the
//     candidate is held blocked by that item with no refusal recorded, keeping
//     its commit and releasing its lane so the fixing item can run and land.
//  2. When the fixing item lands, the held candidate is rebased onto the new
//     trunk and gated again without a new worker run, then lands.
func TestCandidateHeldBehindOpenTestFixItemAndRegatedOnLanding(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Implement feature change.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, true)
	fixerID := fileFixtureRequestWith(t, f,
		"TestFiftyRepoOrgStaysFarUnderTheHourlyQuota times out in sync/github; fix the test at its cause.\n",
		"build", item.SingleWorkerWorkflow, []string{"fixer.txt"}, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET title=? WHERE item_id=?`,
			"Fix TestFiftyRepoOrgStaysFarUnderTheHourlyQuota timeout, at its cause", fixerID); err != nil {
			return err
		}
		// Ensure candID runs first on the single lane.
		if _, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET rank='b' WHERE item_id=?`, fixerID)
		return err
	})

	logDir := t.TempDir()
	failLog := writeGateLog(t, logDir, "drain-unit.log",
		"panic: test timed out after 2m0s\n"+
			"\trunning tests:\n"+
			"\t\tTestFiftyRepoOrgStaysFarUnderTheHourlyQuota (2m0s)\n"+
			"\n"+
			"goroutine 1 [running]:\n")

	var candRuns, fixerRuns int
	var candGates, fixerGates []Candidate
	steps := &testFixSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		// Replay passes on base (load-sensitive failure, not trunk-already-red).
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
	}
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		if c.ItemID == candID {
			candGates = append(candGates, c)
			if len(candGates) == 1 {
				return GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{"go-tool/tools-tillr-drain"},
					CheckLogs:     map[string]string{"go-tool/tools-tillr-drain": failLog},
				}, nil
			}
			return GateOutcome{Outcome: GatePassed}, nil
		}
		fixerGates = append(fixerGates, c)
		return GateOutcome{Outcome: GatePassed}, nil
	}
	l.cfg.Steps = steps
	var report strings.Builder
	l.cfg.Report = &report

	// Pass 1: candID runs on the single lane, gates, fails only on the test
	// fixerID fixes, and is held blocked by fixerID while releasing its lane.
	res1 := &LoopResult{}
	if _, err := l.pass(ctx, res1); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res1)

	for _, rid := range steps.runIDs {
		if strings.Contains(rid, candID) {
			candRuns++
		} else if strings.Contains(rid, fixerID) {
			fixerRuns++
		}
	}
	if candRuns != 1 || len(candGates) != 1 {
		t.Fatalf("after pass 1: candRuns=%d candGates=%d (runs=%v, report=%s), want 1 and 1", candRuns, len(candGates), steps.runIDs, report.String())
	}
	if got := fixerState(t, f, candID); got != StateBlocked {
		t.Fatalf("after pass 1: candidate state = %s, want %s", got, StateBlocked)
	}
	var wait *item.WaitingOn
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		wait, _, err = item.ReadWaitingOn(r, candID)
		return err
	})
	if wait == nil || wait.Waiter != "item:"+fixerID || !strings.HasPrefix(wait.Reason, TestFixWaitPrefix) {
		t.Fatalf("candidate waiting_on = %+v, want Waiter=item:%s with prefix %q", wait, fixerID, TestFixWaitPrefix)
	}
	if hasRefusalStep(t, f, candID, RefusalGate) {
		t.Fatalf("unexpected gate refusal recorded for %s", candID)
	}
	if d := planFor(t, l, candID); d.Action != ActionHold || d.Reason != ReasonBlocked || d.DeferredBy != fixerID {
		t.Fatalf("held plan = %+v, want hold/%s deferred by %s", d, ReasonBlocked, fixerID)
	}

	// Pass 2: with the single lane released, fixerID runs, gates, and lands.
	// candID must not be dispatched again while fixerID is still open.
	res2 := &LoopResult{}
	if _, err := l.pass(ctx, res2); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res2)

	if got := fixerState(t, f, fixerID); got != StateLanded {
		t.Fatalf("after pass 2: fixer state = %s, want %s", got, StateLanded)
	}
	landedTip := runGit(t, f.root, "rev-parse", TrunkRef)
	if landedTip == base {
		t.Fatalf("expected trunk to advance when %s landed", fixerID)
	}

	// Pass 3: fixerID has landed, so candID is released, rebased onto the new
	// trunk tip, and re-gated WITHOUT a new worker run, then lands.
	res3 := &LoopResult{}
	if _, err := l.pass(ctx, res3); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res3)

	candRuns = 0
	for _, rid := range steps.runIDs {
		if strings.Contains(rid, candID) {
			candRuns++
		}
	}
	if candRuns != 1 {
		t.Fatalf("candidate worker runs = %d, want 1 (no new worker run after fixer landed)", candRuns)
	}
	if len(candGates) != 2 {
		t.Fatalf("candidate gate calls = %d, want 2", len(candGates))
	}
	if candGates[1].RunID != candGates[0].RunID {
		t.Fatalf("re-gated run = %s, want same run %s", candGates[1].RunID, candGates[0].RunID)
	}
	if candGates[1].BaseSHA != landedTip {
		t.Fatalf("re-gated base = %s, want rebased onto landed fixer %s", candGates[1].BaseSHA, landedTip)
	}
	if got := fixerState(t, f, candID); got != StateLanded {
		t.Fatalf("after pass 3: candidate state = %s, want %s", got, StateLanded)
	}
}

// TestCandidateHeldBehindOpenTestFixItemFixingBothFailingTests covers the rule
// that when a candidate's gate fails on two tests that one open repair item
// names as tests it fixes, the candidate is held test-fix-open behind that item
// with no gate refusal recorded.
func TestCandidateHeldBehindOpenTestFixItemFixingBothFailingTests(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, true)
	fixerID := fileFixtureRequestWith(t, f, "Fix TestAlpha and TestBeta under load.\n", "build", item.SingleWorkerWorkflow, []string{"fixer.txt"}, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET title='Fix TestAlpha and TestBeta', rank='b' WHERE item_id=?`, fixerID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID)
		return err
	})

	failLog := writeGateLog(t, t.TempDir(), "unit.log",
		"--- FAIL: TestAlpha (0.01s)\n--- FAIL: TestBeta (0.01s)\nFAIL\n")
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				CheckLogs:     map[string]string{"unit": failLog},
			}, nil
		},
	}
	l.cfg.Steps = steps

	res := &LoopResult{}
	if _, err := l.pass(ctx, res); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res)

	if got := fixerState(t, f, candID); got != StateBlocked {
		t.Fatalf("candidate state = %s, want %s", got, StateBlocked)
	}
	var wait *item.WaitingOn
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		wait, _, err = item.ReadWaitingOn(r, candID)
		return err
	})
	if wait == nil || wait.Waiter != "item:"+fixerID || !strings.HasPrefix(wait.Reason, TestFixWaitPrefix) {
		t.Fatalf("candidate waiting_on = %+v, want Waiter=item:%s with prefix %q", wait, fixerID, TestFixWaitPrefix)
	}
	if !strings.Contains(wait.Reason, "TestAlpha") || !strings.Contains(wait.Reason, "TestBeta") {
		t.Fatalf("candidate waiting_on.Reason = %q, want both TestAlpha and TestBeta", wait.Reason)
	}
	if hasRefusalStep(t, f, candID, RefusalGate) {
		t.Fatalf("unexpected gate refusal recorded for %s", candID)
	}
	if d := planFor(t, l, candID); d.Action != ActionHold || d.Reason != ReasonBlocked || d.DeferredBy != fixerID {
		t.Fatalf("held plan = %+v, want hold/%s deferred by %s", d, ReasonBlocked, fixerID)
	}
}

// TestCandidateNotHeldWhenOpenItemFixesOnlyOneOfTwoFailingTests covers the rule
// that when a candidate's gate fails on two tests and the open repair item names
// only one of them, the candidate takes the ordinary gate refusal.
func TestCandidateNotHeldWhenOpenItemFixesOnlyOneOfTwoFailingTests(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, true)
	fixerID := fileFixtureRequestWith(t, f, "Fix TestAlpha under load.\n", "build", item.SingleWorkerWorkflow, []string{"fixer.txt"}, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET title='Fix TestAlpha', rank='b' WHERE item_id=?`, fixerID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID)
		return err
	})

	failLog := writeGateLog(t, t.TempDir(), "unit.log",
		"--- FAIL: TestAlpha (0.01s)\n--- FAIL: TestBeta (0.01s)\nFAIL\n")
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				CheckLogs:     map[string]string{"unit": failLog},
			}, nil
		},
	}
	l.cfg.Steps = steps

	res := &LoopResult{}
	if _, err := l.pass(ctx, res); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res)

	if got := fixerState(t, f, candID); got == StateBlocked {
		t.Fatalf("candidate failing TestAlpha and TestBeta was unexpectedly held blocked behind an item fixing only TestAlpha")
	}
	if !hasRefusalStep(t, f, candID, RefusalGate) {
		t.Fatalf("expected ordinary gate refusal when open item fixes only one of two failing tests")
	}
}

func TestCandidateNotHeldWhenTwoFailingTestsSplitAcrossOpenItems(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, true)
	fixerA := fileFixtureRequestWith(t, f, "Fix TestAlpha under load.\n", "build", item.SingleWorkerWorkflow, []string{"fixerA.txt"}, true)
	fixerB := fileFixtureRequestWith(t, f, "Fix TestBeta under load.\n", "build", item.SingleWorkerWorkflow, []string{"fixerB.txt"}, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET title='Fix TestAlpha', rank='b' WHERE item_id=?`, fixerA); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET title='Fix TestBeta', rank='c' WHERE item_id=?`, fixerB); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID)
		return err
	})

	failLog := writeGateLog(t, t.TempDir(), "unit.log",
		"--- FAIL: TestAlpha (0.01s)\n--- FAIL: TestBeta (0.01s)\nFAIL\n")
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				CheckLogs:     map[string]string{"unit": failLog},
			}, nil
		},
	}
	l.cfg.Steps = steps

	res := &LoopResult{}
	if _, err := l.pass(ctx, res); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res)

	if got := fixerState(t, f, candID); got == StateBlocked {
		t.Fatalf("candidate with failing tests split across two open items was unexpectedly held blocked")
	}
	if !hasRefusalStep(t, f, candID, RefusalGate) {
		t.Fatalf("expected ordinary gate refusal when failing tests are split across two open items")
	}
}

func TestCandidateNotHeldWhenOpenItemOnlyMentionsTestIncidentally(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, true)
	otherID := fileFixtureRequestWith(t, f,
		"What happened: item-request-abc's gate failed only on TestAlpha, the load-sensitive test that open item item-request-xyz fixes. Hold the candidate instead of redoing it.\n",
		"build", item.SingleWorkerWorkflow, []string{"other.txt"}, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET title='A candidate refused only by a test an open item is fixing waits for that fix', rank='b' WHERE item_id=?`, otherID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID)
		return err
	})

	failLog := writeGateLog(t, t.TempDir(), "unit.log", "--- FAIL: TestAlpha (0.01s)\nFAIL\n")
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				CheckLogs:     map[string]string{"unit": failLog},
			}, nil
		},
	}
	l.cfg.Steps = steps

	res := &LoopResult{}
	if _, err := l.pass(ctx, res); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res)

	if got := fixerState(t, f, candID); got == StateBlocked {
		t.Fatalf("candidate was falsely held behind an item that only mentioned TestAlpha incidentally")
	}
	if !hasRefusalStep(t, f, candID, RefusalGate) {
		t.Fatalf("expected ordinary gate refusal")
	}
}

func TestOpenTestFixerDoesNotBlockOnSelf(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	fixerID := fileFixtureRequestWith(t, f, "Fix TestAlpha under load.\n", "build", item.SingleWorkerWorkflow, []string{"fixer.txt"}, false)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET title='Fix TestAlpha' WHERE item_id=?`, fixerID)
		return err
	})

	failLog := writeGateLog(t, t.TempDir(), "unit.log", "--- FAIL: TestAlpha (0.01s)\nFAIL\n")
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				CheckLogs:     map[string]string{"unit": failLog},
			}, nil
		},
	}
	l.cfg.Steps = steps

	res := &LoopResult{}
	if _, err := l.pass(ctx, res); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res)

	if got := fixerState(t, f, fixerID); got == StateBlocked {
		t.Fatalf("fixer item blocked on itself")
	}
	if !hasRefusalStep(t, f, fixerID, RefusalGate) {
		t.Fatalf("expected ordinary gate refusal for fixer failing its own test")
	}
}

func TestSingleFailingTestNames(t *testing.T) {
	dir := t.TempDir()
	triageOne := writeGateLog(t, dir, "triage-one.log",
		"fork-check: triage -- 1 failing check\n"+
			"  triage go-tool/drain: drain tests\n"+
			"    case: TestOneAppliedPassSharesItsGenerationAcrossRequests -- trigger_test.go:101\n"+
			"    assertion: one pass allocated multiple generations\n")
	triageTwo := writeGateLog(t, dir, "triage-two.log",
		"fork-check: triage -- 1 failing check\n"+
			"  triage go-tool/drain: drain tests\n"+
			"    case: TestOne -- a_test.go:10\n"+
			"    case: TestTwo -- b_test.go:20\n")
	triageUnnamed := writeGateLog(t, dir, "triage-unnamed.log",
		"fork-check: triage -- 1 failing check\n"+
			"  triage lint: lint check\n"+
			"    no case named in the output; reproduce with: lint\n")
	rawGoOne := writeGateLog(t, dir, "go-one.log", "--- FAIL: TestAlpha (0.02s)\nFAIL\n")
	rawGoSub := writeGateLog(t, dir, "go-sub.log", "--- FAIL: TestAlpha (0.02s)\n    --- FAIL: TestAlpha/case_1 (0.01s)\nFAIL\n")
	rawGoTwoSubs := writeGateLog(t, dir, "go-two-subs.log", "--- FAIL: TestAlpha (0.02s)\n    --- FAIL: TestAlpha/a (0.01s)\n    --- FAIL: TestAlpha/b (0.01s)\nFAIL\n")
	rawBuildFail := writeGateLog(t, dir, "build-fail.log", "FAIL\tgithub.com/example/pkg [build failed]\n")
	rawShard := writeGateLog(t, dir, "shard.log", "go-test-shards: drain shard 2 failed (exit 1): TestShardedFlake\n")
	rawTimeout := writeGateLog(t, dir, "timeout.log", "panic: test timed out after 2m0s\n\trunning tests:\n\t\tTestFiftyRepoOrgStaysFarUnderTheHourlyQuota (2m0s)\n\ngoroutine 1 [running]:\n")

	cases := []struct {
		name string
		gate GateOutcome
		want []string
	}{
		{
			name: "triage block single test",
			gate: GateOutcome{FailingChecks: []string{"gate:python3"}, CheckLogs: map[string]string{"gate:python3": triageOne}},
			want: []string{"TestOneAppliedPassSharesItsGenerationAcrossRequests"},
		},
		{
			name: "triage block two tests",
			gate: GateOutcome{FailingChecks: []string{"gate:python3"}, CheckLogs: map[string]string{"gate:python3": triageTwo}},
			want: nil,
		},
		{
			name: "triage block unnamed failure",
			gate: GateOutcome{FailingChecks: []string{"gate:python3"}, CheckLogs: map[string]string{"gate:python3": triageUnnamed}},
			want: nil,
		},
		{
			name: "raw go test single",
			gate: GateOutcome{FailingChecks: []string{"unit"}, CheckLogs: map[string]string{"unit": rawGoOne}},
			want: []string{"TestAlpha"},
		},
		{
			name: "raw go test single subtest",
			gate: GateOutcome{FailingChecks: []string{"unit"}, CheckLogs: map[string]string{"unit": rawGoSub}},
			want: []string{"TestAlpha/case_1", "TestAlpha"},
		},
		{
			name: "raw go test multiple subtests same parent",
			gate: GateOutcome{FailingChecks: []string{"unit"}, CheckLogs: map[string]string{"unit": rawGoTwoSubs}},
			want: []string{"TestAlpha"},
		},
		{
			name: "go build failure",
			gate: GateOutcome{FailingChecks: []string{"unit"}, CheckLogs: map[string]string{"unit": rawBuildFail}},
			want: nil,
		},
		{
			name: "go-test-shards single test",
			gate: GateOutcome{FailingChecks: []string{"unit"}, CheckLogs: map[string]string{"unit": rawShard}},
			want: []string{"TestShardedFlake"},
		},
		{
			name: "go test timeout running test",
			gate: GateOutcome{FailingChecks: []string{"unit"}, CheckLogs: map[string]string{"unit": rawTimeout}},
			want: []string{"TestFiftyRepoOrgStaysFarUnderTheHourlyQuota"},
		},
		{
			name: "second failing check has no log",
			gate: GateOutcome{FailingChecks: []string{"unit", "lint"}, CheckLogs: map[string]string{"unit": rawGoOne}},
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := singleFailingTestNames("", Candidate{}, tc.gate)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("singleFailingTestNames = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDisabledTestNamesMatch(t *testing.T) {
	cases := []struct {
		name     string
		selector string
		tests    []string
		want     bool
	}{
		{
			name:     "parent disables subtest",
			selector: "go-test:mod:pkg:TestFoo",
			tests:    []string{"TestFoo/sub"},
			want:     true,
		},
		{
			name:     "non-matching prefix",
			selector: "go-test:mod:pkg:TestFoo",
			tests:    []string{"TestFooBar"},
			want:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := disabledTestNamesMatch(tc.selector, tc.tests); got != tc.want {
				t.Fatalf("disabledTestNamesMatch(%q, %v) = %v, want %v", tc.selector, tc.tests, got, tc.want)
			}
		})
	}
}

func TestItemFixesTest(t *testing.T) {
	cases := []struct {
		name     string
		title    string
		criteria []string
		prose    string
		words    string
		testName string
		want     bool
	}{
		{
			name:     "title names test with fix intent",
			title:    "Fix TestAlpha under load",
			testName: "TestAlpha",
			want:     true,
		},
		{
			name:     "criterion names test with pass intent",
			title:    "Drain stability",
			criteria: []string{"TestAlpha passes under load"},
			testName: "TestAlpha",
			want:     true,
		},
		{
			name:     "test-fix title with test named in request words",
			title:    "Make the one-pass-one-generation drain test pass under load, at its cause",
			words:    "TestOneAppliedPassSharesItsGenerationAcrossRequests fails intermittently in trigger_test.go.",
			testName: "TestOneAppliedPassSharesItsGenerationAcrossRequests",
			want:     true,
		},
		{
			name:     "direct fix statement in request words",
			title:    "trigger_test.go race",
			words:    "Fix TestOneAppliedPassSharesItsGenerationAcrossRequests at its cause.",
			testName: "TestOneAppliedPassSharesItsGenerationAcrossRequests",
			want:     true,
		},
		{
			name:     "incidental mention in incident report",
			title:    "A candidate refused only by a test an open item is fixing waits for that fix instead of being redone",
			words:    "What happened, 2026-11-23 (ET): item-request-c37e25c799's gate failed at 05:15 only on TestOneAppliedPassSharesItsGenerationAcrossRequests (\"one pass allocated multiple generations\", trigger_test.go), the load-sensitive test that open item item-request-2eb7c49739 (\"Make the one-pass-one-generation drain test pass under load, at its cause\") fixes.",
			testName: "TestOneAppliedPassSharesItsGenerationAcrossRequests",
			want:     false,
		},
		{
			name:     "substring identifier does not match",
			title:    "Fix TestAlphaExtended",
			testName: "TestAlpha",
			want:     false,
		},
		{
			name:     "negated mention in words does not match",
			title:    "Refactor drain",
			words:    "Do not fix TestAlpha in this item.",
			testName: "TestAlpha",
			want:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := itemFixesTest(tc.title, tc.criteria, tc.prose, tc.words, tc.testName); got != tc.want {
				t.Fatalf("itemFixesTest = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestClosingTestFixItemWithoutLandingHoldsCandidateAndKeepsLoopRunning reproduces
// the 2026-11-23 sequence: a candidate's gate fails on a single test with an open fix
// item so the candidate is held as test-fix-open; the fix item is closed without
// landing; the next loop pass does not end with stop=fault, keeps the candidate held
// naming its cause and the operator retry command, and continues dispatching other
// items.
func TestClosingTestFixItemWithoutLandingHoldsCandidateAndKeepsLoopRunning(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Implement feature change.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, true)
	fixerID := fileFixtureRequestWith(t, f,
		"TestOneAppliedPassSharesItsGenerationAcrossRequests fails under load in trigger_test.go; fix the race at its cause.\n",
		"build", item.SingleWorkerWorkflow, []string{"fixer.txt"}, true)
	otherID := fileFixtureRequestWith(t, f, "Independent ready item.\n", "build", item.SingleWorkerWorkflow, []string{"other.txt"}, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET title=? WHERE item_id=?`,
			"Make the one-pass-one-generation drain test pass under load, at its cause", fixerID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET rank='b' WHERE item_id=?`, fixerID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET rank='c' WHERE item_id=?`, otherID)
		return err
	})

	logDir := t.TempDir()
	failLog := writeGateLog(t, logDir, "drain-unit.log",
		"=== RUN   TestOneAppliedPassSharesItsGenerationAcrossRequests\n"+
			"    trigger_test.go:101: one pass allocated multiple generations\n"+
			"--- FAIL: TestOneAppliedPassSharesItsGenerationAcrossRequests (0.04s)\n"+
			"FAIL\n")

	var candRunID string
	steps := &testFixSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
	}
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		if c.ItemID == candID {
			candRunID = c.RunID
			if err := appendJudgment(ctx, f.storePath, GateVerdictKind, "run", c.RunID, map[string]string{"result": GateFailed}, l.cfg.Now().UTC()); err != nil {
				return GateOutcome{}, err
			}
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"go-tool/tools-tillr-drain"},
				CheckLogs:     map[string]string{"go-tool/tools-tillr-drain": failLog},
			}, nil
		}
		return GateOutcome{Outcome: GatePassed}, nil
	}
	l.cfg.Steps = steps

	// Pass 1: candID runs, gates, fails on the test fixerID fixes, and is held as
	// test-fix-open behind fixerID, releasing the single lane.
	res1 := &LoopResult{}
	if stop, err := l.pass(ctx, res1); err != nil || stop == StopFault {
		t.Fatalf("pass 1 = (%q, %v), want no fault", stop, err)
	}
	drainOwned(t, l, res1)

	if candRunID == "" {
		t.Fatal("expected candID to reach gate in pass 1")
	}
	if got := fixerState(t, f, candID); got != StateBlocked {
		t.Fatalf("after pass 1: candidate state = %s, want %s", got, StateBlocked)
	}
	var wait *item.WaitingOn
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		wait, _, err = item.ReadWaitingOn(r, candID)
		return err
	})
	if wait == nil || wait.Waiter != "item:"+fixerID || !strings.HasPrefix(wait.Reason, TestFixWaitPrefix) {
		t.Fatalf("after pass 1: waiting_on = %+v, want Waiter=item:%s with prefix %q", wait, fixerID, TestFixWaitPrefix)
	}

	// Operator closes fixerID without landing.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, fixerID)
		return err
	})

	// Pass 2: the loop must not fault; candID stays held naming its cause and the
	// retry command, and otherID is dispatched and lands.
	res2 := &LoopResult{}
	stop2, err2 := l.pass(ctx, res2)
	if err2 != nil || stop2 == StopFault {
		t.Fatalf("pass 2 after closing fixer = (%q, %v), want loop to continue without fault", stop2, err2)
	}
	drainOwned(t, l, res2)

	if got := fixerState(t, f, otherID); got != StateLanded {
		t.Fatalf("after pass 2: otherID state = %s, want %s (other items must still dispatch)", got, StateLanded)
	}
	if got := fixerState(t, f, candID); got != StateBlocked {
		t.Fatalf("after pass 2: candID state = %s, want %s", got, StateBlocked)
	}
	candRuns := 0
	for _, rid := range steps.runIDs {
		if strings.Contains(rid, candID) {
			candRuns++
		}
	}
	if candRuns != 1 {
		t.Fatalf("candID worker runs = %d, want 1", candRuns)
	}

	wantCmd := retryCommand(candID, candRunID, RetryAckGateFailed)
	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		var found *WhyRow
		for i := range answer.Rows {
			if answer.Rows[i].ItemID == candID {
				found = &answer.Rows[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("Why() returned no row for %s", candID)
		}
		if found.State != StateBlocked || found.Decision.Action != ActionHold || found.Reason != ReasonBlocked || found.Class != "needs you" {
			t.Fatalf("held row = %+v, want blocked/hold/needs you", found)
		}
		if !strings.Contains(found.Why, fixerID) || !strings.Contains(found.Why, "closed without landing") || !strings.Contains(found.Why, TestFixWaitPrefix) {
			t.Fatalf("held row Why = %q, want fixer %s, 'closed without landing', and %q", found.Why, fixerID, TestFixWaitPrefix)
		}
		if !strings.HasPrefix(found.Mover, "drain; ") || !strings.Contains(found.Mover, wantCmd) {
			t.Fatalf("held row Mover = %q, want drain mover naming %q", found.Mover, wantCmd)
		}
		if answer.Summary.DrainNext != 1 {
			t.Fatalf("Summary.DrainNext = %d, want 1", answer.Summary.DrainNext)
		}
		return nil
	})

	// Pass 3: with only the held item left, the loop still does not end with stop=fault.
	res3 := &LoopResult{}
	stop3, err3 := l.pass(ctx, res3)
	if err3 != nil || stop3 == StopFault {
		t.Fatalf("pass 3 with only held item = (%q, %v), want no fault", stop3, err3)
	}
}

// A candidate held behind a test-fix item whose close reason names the landed commit
// or landed item that fixed the fault is released, moved onto the current trunk, and
// gated again without `tillr drain retry` or a new worker run.
func TestHeldCandidateReleasedWhenFixerClosedWithLandedFixReason(t *testing.T) {
	for _, tc := range []struct {
		name      string
		byItemRef bool
	}{
		{name: "commit", byItemRef: false},
		{name: "item", byItemRef: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l, _ := workflowLoopFixture(t, "")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='closed'`)
				return err
			})
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			runGit(t, f.root, "update-ref", GreenRef, base)

			candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, true)
			fixerID := fileFixtureRequestWith(t, f, "Fix TestAlpha flake.\n", "build", item.SingleWorkerWorkflow, []string{"fixer.txt"}, true)
			otherFixID := fileFixtureRequestWith(t, f, "Earlier fix.\n", "build", item.SingleWorkerWorkflow, []string{"other.txt"}, false)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET title='Fix TestAlpha', rank='b' WHERE item_id=?`, fixerID); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id=?`, otherFixID)
				return err
			})

			failLog := writeGateLog(t, t.TempDir(), "unit.log", "--- FAIL: TestAlpha (0.01s)\nFAIL\n")
			var candGates []Candidate
			steps := &testFixSteps{
				obstacleRequestSteps: obstacleRequestSteps{
					t: t, f: f,
					report: func(req run.Request) (string, *landingOffer) {
						return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
					},
				},
				replays: map[string]ReplayOutcome{
					base: {Rev: base, Red: nil, Known: true},
				},
			}
			steps.gateFn = func(c Candidate) (GateOutcome, error) {
				if c.ItemID == candID {
					candGates = append(candGates, c)
					if c.BaseSHA == base {
						if err := appendJudgment(ctx, f.storePath, GateVerdictKind, "run", c.RunID, map[string]string{"result": GateFailed}, l.cfg.Now().UTC()); err != nil {
							return GateOutcome{}, err
						}
						return GateOutcome{
							Outcome:       GateFailed,
							FailingChecks: []string{"go-tool/tools-tillr-drain"},
							CheckLogs:     map[string]string{"go-tool/tools-tillr-drain": failLog},
						}, nil
					}
				}
				return GateOutcome{Outcome: GatePassed}, nil
			}
			l.cfg.Steps = steps

			// Pass 1: candID runs, gates, fails on TestAlpha, and is held behind fixerID.
			res1 := &LoopResult{}
			if stop, err := l.pass(ctx, res1); err != nil || stop == StopFault {
				t.Fatalf("pass 1 = (%q, %v), want no fault", stop, err)
			}
			drainOwned(t, l, res1)
			if got := fixerState(t, f, candID); got != StateBlocked {
				t.Fatalf("after pass 1: candID state = %s, want %s", got, StateBlocked)
			}

			// Another commit lands the fix on trunk, and the operator closes fixerID
			// with a reason naming the landed commit or item.
			repairedTip := ownerCommit(t, f.root, "landed-fix.txt")
			runGit(t, f.root, "update-ref", GreenRef, repairedTip)
			closeReason := "duplicate: already fixed in " + repairedTip[:12]
			if tc.byItemRef {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`UPDATE items SET state='in-queue' WHERE item_id=?`, otherFixID); err != nil {
						return err
					}
					_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, otherFixID)
					return err
				})
				closeReason = "duplicate of landed " + otherFixID
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := item.Close(ctx, tx, fixerID, closeReason, "operator", l.cfg.Now())
				return err
			})

			// Pass 2: candID is released without `tillr drain retry`, rebased onto
			// repairedTip, and gated again with no new worker run, then lands.
			res2 := &LoopResult{}
			if stop, err := l.pass(ctx, res2); err != nil || stop == StopFault {
				t.Fatalf("pass 2 = (%q, %v), want no fault", stop, err)
			}
			drainOwned(t, l, res2)

			candRuns := 0
			for _, rid := range steps.runIDs {
				if strings.Contains(rid, candID) {
					candRuns++
				}
			}
			if candRuns != 1 {
				t.Fatalf("candID worker runs = %d, want 1 (no new worker run)", candRuns)
			}
			if len(candGates) != 2 {
				t.Fatalf("candID gate calls = %d, want 2", len(candGates))
			}
			if candGates[1].RunID != candGates[0].RunID {
				t.Fatalf("re-gated run = %s, want same run %s", candGates[1].RunID, candGates[0].RunID)
			}
			if candGates[1].BaseSHA != repairedTip {
				t.Fatalf("re-gated base = %s, want %s", candGates[1].BaseSHA, repairedTip)
			}
			if got := fixerState(t, f, candID); got != StateLanded {
				t.Fatalf("after pass 2: candID state = %s, want %s", got, StateLanded)
			}
		})
	}
}

// TestTrunkObstacleHeldBehindOpenTestFixAndReleasedOnLanding verifies that when
// a worker reports OBSTACLE: trunk on a check whose timed-out test (from its prior
// gate failure) is named by an open item as the test it fixes, and base replay
// does not confirm the claim on the base, the item is held behind that open item
// with no no-op refusal and released when the open item lands.
func TestTrunkObstacleHeldBehindOpenTestFixAndReleasedOnLanding(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	putTrunkObstacleChecks(t, f.root)
	base := commitBlock(t, f.root, "item-a", "- **c1:** do work")
	runGit(t, f.root, "update-ref", GreenRef, base)

	// Re-open item-a (a document-block item, not a filed request) and file fixerID.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='in-queue', rank='a', workflow=? WHERE item_id='item-a'`, item.SingleWorkerWorkflow); err != nil {
			return err
		}
		return nil
	})
	fixerID := fileFixtureRequestWith(t, f,
		"TestFiftyRepoOrgStaysFarUnderTheHourlyQuota times out; fix the timeout.\n",
		"build", item.SingleWorkerWorkflow, []string{"fixer.txt"}, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET title=?, rank='b' WHERE item_id=?`,
			"Fix TestFiftyRepoOrgStaysFarUnderTheHourlyQuota timeout", fixerID); err != nil {
			return err
		}
		// Record a prior gate refusal for item-a with its gate.verdict.json log.
		return appendEffect(tx, RefusalKind, "run-item-a-prev", refusalPayload{
			Step:   RefusalGate,
			ItemID: "item-a",
			LaneID: "lane-1",
		}, l.cfg.Now().UTC())
	})
	failLog := writeGateLog(t, t.TempDir(), "go-tool-unit.log",
		"panic: test timed out after 2m0s\n"+
			"\trunning tests:\n"+
			"\t\tTestFiftyRepoOrgStaysFarUnderTheHourlyQuota (2m0s)\n"+
			"\n"+
			"goroutine 1 [running]:\n")
	if err := os.MkdirAll(RunDir(f.root, "run-item-a-prev"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(f.root, "run-item-a-prev"), "gate.verdict.json"), mustJSON(map[string]any{
		"record_version": 1,
		"kind":           "gate.verdict",
		"payload": map[string]any{
			"result": "fail",
			"checks": []map[string]any{
				{"check_id": "go-tool/unit", "result": "fail", "log_ref": failLog},
			},
		},
	}))

	var fixerLanded bool
	steps := &testFixSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				if req.ItemID == "item-a" && !fixerLanded {
					// Reset the commit testFixSteps.Run made so item-a ends with an
					// obstacle rather than a candidate commit.
					target := filepath.Join(f.laneRoot, req.LaneID, WorktreeDir)
					runGit(t, target, "reset", "-q", "--hard", base)
					return wrapExtractedReport(req.RunID,
						"OBSTACLE: trunk\nCHECKS: go-tool/unit passes when run alone\nBASE: "+base+"\nRESULT: blocked\n"), nil
				}
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: nil, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{Outcome: GatePassed}, nil
		},
	}
	l.cfg.Steps = steps

	var report strings.Builder
	l.cfg.Report = &report

	// Pass 1: item-a reports OBSTACLE: trunk, replay does not confirm on base,
	// and item-a is held behind fixerID with no no-op refusal.
	res1 := &LoopResult{}
	if _, err := l.pass(ctx, res1); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res1)

	if got := fixerState(t, f, "item-a"); got != StateBlocked {
		t.Fatalf("after pass 1: item-a state = %s, want %s (runs=%v, report=%s)", got, StateBlocked, steps.runIDs, report.String())
	}
	var wait *item.WaitingOn
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		wait, _, err = item.ReadWaitingOn(r, "item-a")
		return err
	})
	if wait == nil || wait.Waiter != "item:"+fixerID || !strings.HasPrefix(wait.Reason, TestFixWaitPrefix) {
		t.Fatalf("item-a waiting_on = %+v, want Waiter=item:%s with prefix %q", wait, fixerID, TestFixWaitPrefix)
	}
	if hasRefusalStep(t, f, "item-a", RefusalNoOp) {
		t.Fatalf("unexpected no-op refusal recorded for item-a")
	}

	// Pass 2: fixerID runs on the released lane, gates, and lands.
	res2 := &LoopResult{}
	if _, err := l.pass(ctx, res2); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res2)

	if got := fixerState(t, f, fixerID); got != StateLanded {
		t.Fatalf("after pass 2: fixer state = %s, want %s", got, StateLanded)
	}
	fixerLanded = true

	// Pass 3: item-a is released once fixerID lands, dispatched, and lands.
	res3 := &LoopResult{}
	if _, err := l.pass(ctx, res3); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, res3)

	if got := fixerState(t, f, "item-a"); got != StateLanded {
		t.Fatalf("after pass 3: item-a state = %s, want %s", got, StateLanded)
	}
}

const testFixProofCheck = "go-tool/unit"
const testFixProofTest = "TestOneAppliedPassSharesItsGenerationAcrossRequests"

type testFixProofFixture struct {
	f         refusalLoopFixture
	l         *Loop
	candidate string
	fix       string
	base      string
	trunk     string
	filedAt   time.Time
	heldAt    time.Time
	proofAt   time.Time
}

func newTestFixProofFixture(t *testing.T) testFixProofFixture {
	t.Helper()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	candidate := fileFixtureRequestWith(t, f, "Implement feature change.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, true)
	fix := fileFixtureRequestWith(t, f,
		testFixProofTest+" fails under load in trigger_test.go; fix the race at its cause.\n",
		"build", item.SingleWorkerWorkflow, []string{"fixer.txt"}, true)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	filedAt := l.cfg.Now().UTC()
	heldAt := filedAt.Add(2 * time.Minute)
	proofAt := heldAt.Add(time.Minute)
	runID := "run-" + candidate + "-a1"
	decision := Decision{ItemID: candidate, Action: ActionDispatch, LaneID: "lane-1", RunRequest: &run.Request{ItemID: candidate, RunID: runID, LaneID: "lane-1", Backend: "fixture"}}
	candidateRun := Candidate{ItemID: candidate, RunID: runID, LaneID: "lane-1", BaseSHA: base}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: decision, BaseSHA: base, Candidate: &candidateRun}, filedAt.Add(time.Minute)); err != nil {
			return err
		}
		_, err := item.SetState(context.Background(), tx, candidate, StateBlocked, heldAt, item.WaitingOn{
			Waiter: "item:" + fix,
			Reason: TestFixWaitPrefix + testFixProofTest + " (fixed by " + fix + ")",
		})
		return err
	})
	runDir := RunDir(f.root, runID)
	gateLog := filepath.Join(runDir, "logs", "unit.log")
	writeReplayTestFile(t, gateLog, "--- FAIL: "+testFixProofTest+" (0.01s)\nFAIL\n")
	writeTestRecordEnvelope(t, filepath.Join(runDir, GateVerdictRecord), "gate.verdict", "verdict-"+runID, map[string]any{
		"checks": []map[string]any{{"check_id": testFixProofCheck, "result": "fail", "log_ref": gateLog}},
	})
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "trunk moves on")
	trunk := runGit(t, f.root, "rev-parse", TrunkRef)
	return testFixProofFixture{f: f, l: l, candidate: candidate, fix: fix, base: base, trunk: trunk, filedAt: filedAt, heldAt: heldAt, proofAt: proofAt}
}

func (x testFixProofFixture) proof(at time.Time, whole bool, passed string) checkProof {
	proof := checkProof{Commit: x.trunk, Whole: whole, ProvedAt: at, At: map[string]time.Time{}}
	if passed != "" {
		proof.At[passed] = at
	}
	return proof
}

func assertTestFixOpen(t *testing.T, x testFixProofFixture) {
	t.Helper()
	if got := fixerState(t, x.f, x.fix); got != StateInQueue {
		t.Fatalf("test-fix item state=%s, want %s", got, StateInQueue)
	}
}

func TestTestFixItemClosesOnNewerTrunkGreenProofAndReleasesHeldCandidate(t *testing.T) {
	ctx := context.Background()

	t.Run("partial failing progress proof", func(t *testing.T) {
		x := newTestFixProofFixture(t)
		if err := x.l.resolveProvedTestFixes(ctx, []checkProof{x.proof(x.proofAt, false, testFixProofCheck)}); err != nil {
			t.Fatal(err)
		}
		assertTestFixOpen(t, x)
	})

	t.Run("empty or unrelated check proof", func(t *testing.T) {
		x := newTestFixProofFixture(t)
		for _, proof := range []checkProof{x.proof(x.proofAt, true, ""), x.proof(x.proofAt, true, "go-tool/other")} {
			if err := x.l.resolveProvedTestFixes(ctx, []checkProof{proof}); err != nil {
				t.Fatal(err)
			}
			assertTestFixOpen(t, x)
		}
	})

	t.Run("quarantined or disabled test proof", func(t *testing.T) {
		x := newTestFixProofFixture(t)
		proof := x.proof(x.proofAt, true, testFixProofCheck)
		selector := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:" + testFixProofTest
		proof.Disabled = map[string]bool{selector: true}
		if err := x.l.resolveProvedTestFixes(ctx, []checkProof{proof}); err != nil {
			t.Fatal(err)
		}
		assertTestFixOpen(t, x)
	})

	t.Run("test disabled at proof commit", func(t *testing.T) {
		x := newTestFixProofFixture(t)
		selector := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:" + testFixProofTest
		path := filepath.Join(x.l.cfg.Root, x.l.disabledTestsPath())
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"version":1,"disabled":[{"selector":"` + selector + `","source":"hand"}]}` + "\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, x.l.cfg.Root, "add", x.l.disabledTestsPath())
		runGit(t, x.l.cfg.Root, "commit", "-qm", "disable held test")
		proof := x.proof(x.proofAt, true, testFixProofCheck)
		proof.Commit = runGit(t, x.l.cfg.Root, "rev-parse", TrunkRef)
		if err := x.l.resolveProvedTestFixes(ctx, []checkProof{proof}); err != nil {
			t.Fatal(err)
		}
		assertTestFixOpen(t, x)
	})

	t.Run("proof newer than filing but older than hold", func(t *testing.T) {
		x := newTestFixProofFixture(t)
		proofAt := x.filedAt.Add(time.Minute)
		if !(proofAt.After(x.filedAt) && proofAt.Before(x.heldAt)) {
			t.Fatal("test clock does not place proof between filing and hold")
		}
		if err := x.l.resolveProvedTestFixes(ctx, []checkProof{x.proof(proofAt, true, testFixProofCheck)}); err != nil {
			t.Fatal(err)
		}
		assertTestFixOpen(t, x)
	})

	t.Run("proof older than held candidate base", func(t *testing.T) {
		x := newTestFixProofFixture(t)
		fixtureWrite(t, x.f, func(tx *store.Tx) error {
			runID := "run-" + x.candidate + "-a1"
			c := Candidate{ItemID: x.candidate, RunID: runID, LaneID: "lane-1", BaseSHA: x.trunk}
			decision := Decision{ItemID: x.candidate, Action: ActionDispatch, LaneID: "lane-1", RunRequest: &run.Request{ItemID: x.candidate, RunID: runID, LaneID: "lane-1", Backend: "fixture"}}
			return appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: decision, BaseSHA: x.trunk, Candidate: &c}, x.heldAt)
		})
		proof := x.proof(x.proofAt, true, testFixProofCheck)
		proof.Commit = x.base
		if err := x.l.resolveProvedTestFixes(ctx, []checkProof{proof}); err != nil {
			t.Fatal(err)
		}
		assertTestFixOpen(t, x)
	})

	t.Run("whole matching proof releases kept candidate", func(t *testing.T) {
		x := newTestFixProofFixture(t)
		proof := x.proof(x.proofAt, true, testFixProofCheck)
		if err := x.l.resolveProvedTestFixes(ctx, []checkProof{proof}); err != nil {
			t.Fatal(err)
		}
		if got := fixerState(t, x.f, x.fix); got != "closed" {
			t.Fatalf("test-fix item state = %s, want closed", got)
		}
		fixtureRead(t, x.f, func(r *store.Reader) error {
			var resolves string
			if err := r.QueryRow(`SELECT COALESCE(close_reason, '') FROM items WHERE item_id=?`, x.fix).Scan(&resolves); err != nil {
				return err
			}
			if !strings.Contains(resolves, x.trunk) {
				t.Fatalf("close reason %q does not name proving trunk commit %s", resolves, x.trunk)
			}
			return nil
		})
		if err := x.l.releaseTrunkAcquittals(ctx); err != nil {
			t.Fatal(err)
		}
		fixtureRead(t, x.f, func(r *store.Reader) error {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, x.candidate).Scan(&state); err != nil {
				return err
			}
			waiting, _, err := item.ReadWaitingOn(r, x.candidate)
			if err != nil {
				return err
			}
			if state != StateInQueue || waiting != nil {
				t.Fatalf("candidate state=%s waiting_on=%+v, want %s and nil", state, waiting, StateInQueue)
			}
			return nil
		})
	})
}
