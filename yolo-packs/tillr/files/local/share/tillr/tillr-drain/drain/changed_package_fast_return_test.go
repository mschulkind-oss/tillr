package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

type changedPkgTestSteps struct {
	obstacleRequestSteps
	mu             sync.Mutex
	changedRelPath string
	changedContent string
	runIDs         []string
	gateCalls      []Candidate
	gateFn         func(c Candidate) (GateOutcome, error)
	entered        chan string
	release        chan struct{}
	redByRev       map[string][]string
	replayCalls    atomic.Int32
}

func (s *changedPkgTestSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.runIDs = append(s.runIDs, req.RunID)
	attempt := len(s.runIDs)
	relPath := s.changedRelPath
	content := s.changedContent
	s.mu.Unlock()

	if req.ItemID != "" && !IsTrunkFixer(req.ItemID) && relPath != "" {
		target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
		full := filepath.Join(target, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return run.Record{}, "", err
		}
		body := content
		if attempt > 1 {
			body += "\n// builder attempt 2\n"
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			return run.Record{}, "", err
		}
		runGit(s.t, target, "add", relPath)
		runGit(s.t, target, "commit", "-qm", "candidate change")
	}
	return s.obstacleRequestSteps.Run(ctx, req)
}

func (s *changedPkgTestSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gateCalls = append(s.gateCalls, c)
	fn := s.gateFn
	s.mu.Unlock()
	if fn == nil {
		return GateOutcome{Outcome: GatePassed}, nil
	}
	return fn(c)
}

func (s *changedPkgTestSteps) Replay(ctx context.Context, _ Candidate, rev string, _ []string) (ReplayOutcome, error) {
	s.replayCalls.Add(1)
	if s.entered != nil {
		select {
		case s.entered <- rev:
		default:
		}
	}
	if s.release != nil {
		select {
		case <-s.release:
		case <-ctx.Done():
			return ReplayOutcome{}, ctx.Err()
		}
	}
	s.mu.Lock()
	red := append([]string(nil), s.redByRev[rev]...)
	s.mu.Unlock()
	return ReplayOutcome{Rev: rev, Red: red, Known: true}, nil
}

func writeTestRecordEnvelope(t *testing.T, path, kind, id string, payload any) {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := record.Encode(record.Envelope{
		RecordVersion: 1,
		Kind:          kind,
		ID:            id,
		Producer:      record.Producer{System: "tillr", Utility: "gate", Version: "0.1.0"},
		CreatedAt:     time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
		Payload:       rawPayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeReplayTestFile(t, path, string(raw))
}

func setupConsumerWorkflowFixture(t *testing.T, changedRelPath string) (refusalLoopFixture, *Loop, string, string) {
	t.Helper()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})

	writeReplayTestFile(t, filepath.Join(f.root, "go.mod"), "module example.com/consumer\n\ngo 1.22\n")
	writeReplayTestFile(t, filepath.Join(f.root, "pkg", "changed", "calc.go"), "package changed\n\nfunc Add(a, b int) int { return a + b }\n")
	writeReplayTestFile(t, filepath.Join(f.root, "pkg", "untouched", "other.go"), "package untouched\n\nfunc Mul(a, b int) int { return a * b }\n")
	writeReplayTestFile(t, filepath.Join(f.root, "web", "src", "calc.ts"), "export const sum = (a: number, b: number) => a + b;\n")
	writeReplayTestFile(t, filepath.Join(f.root, "services", "billing", "invoice.py"), "def total(x):\n    return x\n")
	runGit(t, f.root, "add", "go.mod", "pkg", "web", "services")
	runGit(t, f.root, "commit", "-qm", "seed consumer packages")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Implement package update.\n", "build", item.SingleWorkerWorkflow, []string{changedRelPath}, true)
	return f, l, candID, base
}

func TestChangedPackageGateFailureStagesNextBuilderRunBeforeBaseReplayEnds(t *testing.T) {
	ctx := context.Background()

	t.Run("go_package_diff", func(t *testing.T) {
		f, l, candID, _ := setupConsumerWorkflowFixture(t, "pkg/changed/calc.go")

		releaseReplay := make(chan struct{})
		var closeOnce sync.Once
		replayClosed := false
		t.Cleanup(func() {
			closeOnce.Do(func() { close(releaseReplay) })
		})

		steps := &changedPkgTestSteps{
			obstacleRequestSteps: obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
				},
			},
			changedRelPath: "pkg/changed/calc.go",
			changedContent: "package changed\n\nfunc Add(a, b int) int { return a - b }\n",
			release:        releaseReplay,
		}
		steps.gateFn = func(c Candidate) (GateOutcome, error) {
			if len(steps.gateCalls) == 1 {
				runDir := RunDir(f.root, c.RunID)
				gateLog := filepath.Join(runDir, "logs", "consumer-suite.log")
				writeReplayTestFile(t, gateLog, ""+
					"=== RUN   TestAdd\n"+
					"    calc_test.go:14: Add(2, 3) = -1, want 5\n"+
					"--- FAIL: TestAdd (0.01s)\n"+
					"FAIL\texample.com/consumer/pkg/changed\t0.015s\n")
				writeTestRecordEnvelope(t, filepath.Join(runDir, GateVerdictRecord), "gate.verdict", "v-go-1", map[string]any{
					"checks": []map[string]any{
						{"check_id": "consumer-suite", "result": "fail", "log_ref": gateLog},
					},
				})
				return GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{"consumer-suite"},
					CheckLogs:     map[string]string{"consumer-suite": gateLog},
				}, nil
			}
			return GateOutcome{Outcome: GatePassed}, nil
		}
		l.cfg.Steps = steps

		// Pass 1: builder attempt 1 runs, gate fails in pkg/changed, and fast-return
		// settles RefusalGate immediately without entering or waiting on base replay.
		res1 := &LoopResult{}
		if _, err := l.pass(ctx, res1); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, res1)

		if replayClosed {
			t.Fatal("base replay release channel was closed unexpectedly")
		}
		if got := steps.replayCalls.Load(); got != 0 {
			t.Fatalf("Replay calls = %d, want 0 when failing test is in changed package", got)
		}
		if !hasRefusalStep(t, f, candID, RefusalGate) {
			t.Fatalf("expected RefusalGate recorded immediately for %s", candID)
		}

		// Before any base replay ends (releaseReplay is still open), the next pass
		// plans and stages the builder's attempt 2 run with the failing test in its brief.
		nextDec := planFor(t, l, candID)
		if nextDec.Action != ActionDispatch || nextDec.Attempt != 2 || nextDec.RunRequest == nil {
			t.Fatalf("next builder plan = %+v, want ActionDispatch attempt 2 before any base replay ends", nextDec)
		}
		attempt2RunID := nextDec.RunRequest.RunID

		res2 := &LoopResult{}
		if _, err := l.pass(ctx, res2); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, res2)

		if got := steps.replayCalls.Load(); got != 0 {
			t.Fatalf("Replay calls after attempt 2 = %d, want 0", got)
		}
		if len(steps.runIDs) != 2 || steps.runIDs[1] != attempt2RunID {
			t.Fatalf("builder runIDs = %v, want 2 runs with second=%s", steps.runIDs, attempt2RunID)
		}
		briefRaw, err := os.ReadFile(filepath.Join(RunDir(f.root, attempt2RunID), BriefFile))
		if err != nil {
			t.Fatalf("read attempt 2 staged brief: %v", err)
		}
		if !strings.Contains(string(briefRaw), "TestAdd") {
			t.Fatalf("attempt 2 staged brief missing failing test TestAdd:\n%s", string(briefRaw))
		}
	})

	t.Run("adapter_test_report_diff", func(t *testing.T) {
		f, l, candID, _ := setupConsumerWorkflowFixture(t, "web/src/calc.ts")

		releaseReplay := make(chan struct{})
		var closeOnce sync.Once
		t.Cleanup(func() {
			closeOnce.Do(func() { close(releaseReplay) })
		})

		steps := &changedPkgTestSteps{
			obstacleRequestSteps: obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
				},
			},
			changedRelPath: "web/src/calc.ts",
			changedContent: "export const sum = (a: number, b: number) => a - b;\n",
			release:        releaseReplay,
		}
		steps.gateFn = func(c Candidate) (GateOutcome, error) {
			if len(steps.gateCalls) == 1 {
				runDir := RunDir(f.root, c.RunID)
				reportRel := filepath.Join("test-reports", "web-suite.json")
				writeTestRecordEnvelope(t, filepath.Join(runDir, reportRel), "gate.adapter.run-result", "tr-web-1", map[string]any{
					"check_id": "web-suite",
					"adapter":  "vitest",
					"status":   "fail",
					"tests": []map[string]any{
						{
							"id":           map[string]any{"adapter": "vitest", "suite": "web:tests/calc.test.ts", "case": []string{"sum", "adds two numbers"}},
							"outcome":      "fail",
							"failure_kind": "assertion",
							"where":        "web/tests/calc.test.ts:9",
							"message":      "expected -1 to equal 5",
							"reproduce":    "npx --prefix web vitest run tests/calc.test.ts -t 'adds two numbers'",
						},
					},
					"unattributed_errors": []any{},
				})
				writeTestRecordEnvelope(t, filepath.Join(runDir, GateVerdictRecord), "gate.verdict", "v-web-1", map[string]any{
					"checks": []map[string]any{
						{"check_id": "web-suite", "result": "fail", "test_report_ref": reportRel},
					},
				})
				return GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{"web-suite"},
				}, nil
			}
			return GateOutcome{Outcome: GatePassed}, nil
		}
		l.cfg.Steps = steps

		res1 := &LoopResult{}
		if _, err := l.pass(ctx, res1); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, res1)

		if got := steps.replayCalls.Load(); got != 0 {
			t.Fatalf("Replay calls = %d, want 0 for touched adapter suite", got)
		}
		nextDec := planFor(t, l, candID)
		if nextDec.Action != ActionDispatch || nextDec.Attempt != 2 || nextDec.RunRequest == nil {
			t.Fatalf("next builder plan = %+v, want ActionDispatch attempt 2", nextDec)
		}
		attempt2RunID := nextDec.RunRequest.RunID

		res2 := &LoopResult{}
		if _, err := l.pass(ctx, res2); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, res2)

		briefRaw, err := os.ReadFile(filepath.Join(RunDir(f.root, attempt2RunID), BriefFile))
		if err != nil {
			t.Fatalf("read attempt 2 staged brief: %v", err)
		}
		if !strings.Contains(string(briefRaw), "sum > adds two numbers") {
			t.Fatalf("attempt 2 staged brief missing adapter failing test:\n%s", string(briefRaw))
		}
	})

	t.Run("explicit_check_reads_diff", func(t *testing.T) {
		f, l, candID, _ := setupConsumerWorkflowFixture(t, "services/billing/invoice.py")

		releaseReplay := make(chan struct{})
		var closeOnce sync.Once
		t.Cleanup(func() {
			closeOnce.Do(func() { close(releaseReplay) })
		})

		steps := &changedPkgTestSteps{
			obstacleRequestSteps: obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
				},
			},
			changedRelPath: "services/billing/invoice.py",
			changedContent: "def total(x):\n    return x - 1\n",
			release:        releaseReplay,
		}
		steps.gateFn = func(c Candidate) (GateOutcome, error) {
			if len(steps.gateCalls) == 1 {
				runDir := RunDir(f.root, c.RunID)
				triageLog := filepath.Join(runDir, "logs", "billing-suite.log")
				writeReplayTestFile(t, triageLog, ""+
					"fork-check: triage -- 1 failed check(s), diagnosed from this run's own output and never re-run:\n"+
					"  triage billing-suite: billing integration tests\n"+
					"       case: test_invoice_total -- tests/test_billing.py:19\n"+
					"       assertion: expected 10, got 9\n")
				writeTestRecordEnvelope(t, filepath.Join(runDir, GateVerdictRecord), "gate.verdict", "v-billing-1", map[string]any{
					"checks": []map[string]any{
						{"check_id": "billing-suite", "result": "fail", "log_ref": triageLog},
					},
				})
				return GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{"billing-suite"},
					CheckReads:    map[string][]string{"billing-suite": {"services/billing/"}},
					CheckLogs:     map[string]string{"billing-suite": triageLog},
				}, nil
			}
			return GateOutcome{Outcome: GatePassed}, nil
		}
		l.cfg.Steps = steps

		res1 := &LoopResult{}
		if _, err := l.pass(ctx, res1); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, res1)

		if got := steps.replayCalls.Load(); got != 0 {
			t.Fatalf("Replay calls = %d, want 0 for touched explicit check reads", got)
		}
		nextDec := planFor(t, l, candID)
		if nextDec.Action != ActionDispatch || nextDec.Attempt != 2 || nextDec.RunRequest == nil {
			t.Fatalf("next builder plan = %+v, want ActionDispatch attempt 2", nextDec)
		}
		attempt2RunID := nextDec.RunRequest.RunID

		res2 := &LoopResult{}
		if _, err := l.pass(ctx, res2); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, res2)

		briefRaw, err := os.ReadFile(filepath.Join(RunDir(f.root, attempt2RunID), BriefFile))
		if err != nil {
			t.Fatalf("read attempt 2 staged brief: %v", err)
		}
		if !strings.Contains(string(briefRaw), "test_invoice_total") {
			t.Fatalf("attempt 2 staged brief missing triage case:\n%s", string(briefRaw))
		}
	})
}

func TestUntouchedPackageGateFailureBaseReplayDecidesOutcome(t *testing.T) {
	ctx := context.Background()
	const hangGuard = 5 * time.Minute

	t.Run("base_red_acquits_behind_trunk_fixer", func(t *testing.T) {
		f, l, candID, base := setupConsumerWorkflowFixture(t, "pkg/changed/calc.go")

		releaseReplay := make(chan struct{})
		var closeOnce sync.Once
		t.Cleanup(func() {
			closeOnce.Do(func() { close(releaseReplay) })
		})

		steps := &changedPkgTestSteps{
			obstacleRequestSteps: obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
				},
			},
			changedRelPath: "pkg/changed/calc.go",
			changedContent: "package changed\n\nfunc Add(a, b int) int { return a + b + 0 }\n",
			entered:        make(chan string, 4),
			release:        releaseReplay,
			redByRev: map[string][]string{
				base: {"consumer-suite"},
			},
		}
		steps.gateFn = func(c Candidate) (GateOutcome, error) {
			runDir := RunDir(f.root, c.RunID)
			untouchedLog := filepath.Join(runDir, "logs", "consumer-suite.log")
			writeReplayTestFile(t, untouchedLog, ""+
				"=== RUN   TestMul\n"+
				"    other_test.go:12: Mul(2, 3) = 0, want 6\n"+
				"--- FAIL: TestMul (0.01s)\n"+
				"FAIL\texample.com/consumer/pkg/untouched\t0.015s\n")
			writeTestRecordEnvelope(t, filepath.Join(runDir, GateVerdictRecord), "gate.verdict", "v-untouched-red", map[string]any{
				"checks": []map[string]any{
					{"check_id": "consumer-suite", "result": "fail", "log_ref": untouchedLog},
				},
			})
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"consumer-suite"},
				CheckReads:    map[string][]string{"consumer-suite": {"pkg/"}},
				CheckLogs:     map[string]string{"consumer-suite": untouchedLog},
			}, nil
		}
		l.cfg.Steps = steps

		passDone := make(chan error, 1)
		go func() {
			res := &LoopResult{}
			if _, err := l.pass(ctx, res); err != nil {
				passDone <- err
				return
			}
			drainOwned(t, l, res)
			passDone <- nil
		}()

		select {
		case rev := <-steps.entered:
			if rev != base {
				t.Fatalf("first replay rev = %s, want base %s", rev, base)
			}
		case err := <-passDone:
			t.Fatalf("pass exited before base replay started: %v", err)
		case <-time.After(hangGuard):
			t.Fatal("base replay did not start for failure outside candidate's changed packages")
		}

		// While base replay is still in flight, the candidate has not been refused or re-staged.
		if hasRefusalStep(t, f, candID, RefusalGate) {
			t.Fatal("unexpected RefusalGate before base replay finished")
		}
		if during := planFor(t, l, candID); during.Action == ActionDispatch {
			t.Fatalf("builder unexpectedly planned for dispatch while base replay still running: %+v", during)
		}

		closeOnce.Do(func() { close(releaseReplay) })
		select {
		case err := <-passDone:
			if err != nil {
				t.Fatalf("pass error after base replay: %v", err)
			}
		case <-time.After(hangGuard):
			t.Fatal("pass did not finish after base replay released")
		}

		if steps.replayCalls.Load() < 1 {
			t.Fatalf("Replay calls = %d, want >= 1", steps.replayCalls.Load())
		}
		if hasRefusalStep(t, f, candID, RefusalGate) {
			t.Fatal("unexpected RefusalGate when base replay proved trunk was already red")
		}
		if got := fixerState(t, f, candID); got != StateBlocked {
			t.Fatalf("candidate state = %s, want %s behind trunk fixer", got, StateBlocked)
		}
		var wait *item.WaitingOn
		fixtureRead(t, f, func(r *store.Reader) error {
			var rerr error
			wait, _, rerr = item.ReadWaitingOn(r, candID)
			return rerr
		})
		wantFixer := "item:" + TrunkFixerID(base)
		if wait == nil || wait.Waiter != wantFixer {
			t.Fatalf("candidate waiting_on = %+v, want Waiter=%q", wait, wantFixer)
		}
	})

	t.Run("base_green_returns_to_builder_after_replay", func(t *testing.T) {
		f, l, candID, base := setupConsumerWorkflowFixture(t, "pkg/changed/calc.go")

		releaseReplay := make(chan struct{})
		var closeOnce sync.Once
		t.Cleanup(func() {
			closeOnce.Do(func() { close(releaseReplay) })
		})

		steps := &changedPkgTestSteps{
			obstacleRequestSteps: obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
				},
			},
			changedRelPath: "pkg/changed/calc.go",
			changedContent: "package changed\n\nfunc Add(a, b int) int { return a - b }\n",
			entered:        make(chan string, 4),
			release:        releaseReplay,
			redByRev: map[string][]string{
				base: nil,
			},
		}
		steps.gateFn = func(c Candidate) (GateOutcome, error) {
			if len(steps.gateCalls) == 1 {
				runDir := RunDir(f.root, c.RunID)
				untouchedLog := filepath.Join(runDir, "logs", "consumer-suite.log")
				writeReplayTestFile(t, untouchedLog, ""+
					"=== RUN   TestMul\n"+
					"    other_test.go:12: downstream caller broke\n"+
					"--- FAIL: TestMul (0.01s)\n"+
					"FAIL\texample.com/consumer/pkg/untouched\t0.015s\n")
				writeTestRecordEnvelope(t, filepath.Join(runDir, GateVerdictRecord), "gate.verdict", "v-untouched-green", map[string]any{
					"checks": []map[string]any{
						{"check_id": "consumer-suite", "result": "fail", "log_ref": untouchedLog},
					},
				})
				return GateOutcome{
					Outcome:       GateFailed,
					FailingChecks: []string{"consumer-suite"},
					CheckReads:    map[string][]string{"consumer-suite": {"pkg/"}},
					CheckLogs:     map[string]string{"consumer-suite": untouchedLog},
				}, nil
			}
			return GateOutcome{Outcome: GatePassed}, nil
		}
		l.cfg.Steps = steps

		passDone := make(chan error, 1)
		go func() {
			res := &LoopResult{}
			if _, err := l.pass(ctx, res); err != nil {
				passDone <- err
				return
			}
			drainOwned(t, l, res)
			passDone <- nil
		}()

		select {
		case rev := <-steps.entered:
			if rev != base {
				t.Fatalf("first replay rev = %s, want base %s", rev, base)
			}
		case err := <-passDone:
			t.Fatalf("pass exited before base replay started: %v", err)
		case <-time.After(hangGuard):
			t.Fatal("base replay did not start for failure outside candidate's changed packages")
		}

		// While base replay is still running, attempt 2 is NOT yet staged.
		if hasRefusalStep(t, f, candID, RefusalGate) {
			t.Fatal("unexpected RefusalGate before green base replay finished")
		}
		if during := planFor(t, l, candID); during.Action == ActionDispatch {
			t.Fatalf("builder unexpectedly planned for dispatch before base replay finished: %+v", during)
		}

		closeOnce.Do(func() { close(releaseReplay) })
		select {
		case err := <-passDone:
			if err != nil {
				t.Fatalf("pass error after green base replay: %v", err)
			}
		case <-time.After(hangGuard):
			t.Fatal("pass did not finish after green base replay")
		}

		if steps.replayCalls.Load() != 1 {
			t.Fatalf("Replay calls = %d, want 1", steps.replayCalls.Load())
		}
		if !hasRefusalStep(t, f, candID, RefusalGate) {
			t.Fatal("expected RefusalGate after green base replay proved candidate caused cross-package failure")
		}
		nextDec := planFor(t, l, candID)
		if nextDec.Action != ActionDispatch || nextDec.Attempt != 2 {
			t.Fatalf("next builder plan after green base replay = %+v, want ActionDispatch attempt 2", nextDec)
		}
	})
}

func TestChangedPackageGateFailureRespectsFixerHoldsAndTrunkObstacle(t *testing.T) {
	ctx := context.Background()

	t.Run("open_trunk_fixer_for_check_bypasses_fast_return", func(t *testing.T) {
		f, l, candID, base := setupConsumerWorkflowFixture(t, "pkg/changed/calc.go")

		fixerID, err := l.fileTrunkFixerNoted(ctx, base, []string{"consumer-suite"}, GateOutcome{
			CheckWatches: map[string][]string{"consumer-suite": {"pkg/"}},
		}, "")
		if err != nil {
			t.Fatalf("fileTrunkFixerNoted: %v", err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE items SET state='blocked', rank='z' WHERE item_id=?`, fixerID)
			return err
		})

		steps := &changedPkgTestSteps{
			obstacleRequestSteps: obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
				},
			},
			changedRelPath: "pkg/changed/calc.go",
			changedContent: "package changed\n\nfunc Add(a, b int) int { return a + b + 0 }\n",
			redByRev: map[string][]string{
				base: {"consumer-suite"},
			},
		}
		steps.gateFn = func(c Candidate) (GateOutcome, error) {
			if c.ItemID != candID {
				return GateOutcome{Outcome: GatePassed}, nil
			}
			runDir := RunDir(f.root, c.RunID)
			gateLog := filepath.Join(runDir, "logs", "consumer-suite.log")
			writeReplayTestFile(t, gateLog, ""+
				"--- FAIL: TestAdd (0.01s)\n"+
				"FAIL\texample.com/consumer/pkg/changed\t0.010s\n")
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"consumer-suite"},
				CheckReads:    map[string][]string{"consumer-suite": {"pkg/"}},
				CheckLogs:     map[string]string{"consumer-suite": gateLog},
			}, nil
		}
		l.cfg.Steps = steps

		res := &LoopResult{}
		if _, err := l.pass(ctx, res); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, res)

		if steps.replayCalls.Load() < 1 {
			t.Fatalf("Replay calls = %d, want >= 1 when an open trunk fixer already names the failing check", steps.replayCalls.Load())
		}
		if hasRefusalStep(t, f, candID, RefusalGate) {
			t.Fatal("unexpected RefusalGate when an open trunk fixer already covers the check")
		}
		if got := fixerState(t, f, candID); got != StateBlocked {
			t.Fatalf("candidate state = %s, want %s", got, StateBlocked)
		}
	})

	t.Run("open_single_test_fixer_holds_fast_return_candidate_without_refusal", func(t *testing.T) {
		f, l, candID, _ := setupConsumerWorkflowFixture(t, "pkg/changed/calc.go")
		fixerID := fileFixtureRequestWith(t, f, "Fix TestAdd flake under load.\n", "build", item.SingleWorkerWorkflow, []string{"pkg/changed/calc_test.go"}, true)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET title='Fix TestAdd flake', rank='z' WHERE item_id=?`, fixerID); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE items SET rank='a' WHERE item_id=?`, candID)
			return err
		})

		releaseReplay := make(chan struct{})
		var closeOnce sync.Once
		t.Cleanup(func() {
			closeOnce.Do(func() { close(releaseReplay) })
		})

		steps := &changedPkgTestSteps{
			obstacleRequestSteps: obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
				},
			},
			changedRelPath: "pkg/changed/calc.go",
			changedContent: "package changed\n\nfunc Add(a, b int) int { return a + b + 0 }\n",
			release:        releaseReplay,
		}
		steps.gateFn = func(c Candidate) (GateOutcome, error) {
			if c.ItemID != candID {
				return GateOutcome{Outcome: GatePassed}, nil
			}
			runDir := RunDir(f.root, c.RunID)
			gateLog := filepath.Join(runDir, "logs", "consumer-suite.log")
			writeReplayTestFile(t, gateLog, ""+
				"--- FAIL: TestAdd (0.01s)\n"+
				"FAIL\texample.com/consumer/pkg/changed\t0.010s\n")
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"consumer-suite"},
				CheckLogs:     map[string]string{"consumer-suite": gateLog},
			}, nil
		}
		l.cfg.Steps = steps

		res := &LoopResult{}
		if _, err := l.pass(ctx, res); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, res)

		if got := steps.replayCalls.Load(); got != 0 {
			t.Fatalf("Replay calls = %d, want 0", got)
		}
		if hasRefusalStep(t, f, candID, RefusalGate) {
			t.Fatal("unexpected RefusalGate when an open test-fix item already owns TestAdd")
		}
		if got := fixerState(t, f, candID); got != StateBlocked {
			t.Fatalf("candidate state = %s, want %s behind %s", got, StateBlocked, fixerID)
		}
	})

	t.Run("obstacle_trunk_still_runs_clean_base_replay", func(t *testing.T) {
		f, l, candID, base := setupConsumerWorkflowFixture(t, "pkg/changed/calc.go")
		steps := &changedPkgTestSteps{
			obstacleRequestSteps: obstacleRequestSteps{t: t, f: f},
			redByRev: map[string][]string{
				base: {"consumer-suite"},
			},
		}
		l.cfg.Steps = steps

		cand := Candidate{ItemID: candID, RunID: "run-" + candID + "-a1", LaneID: "lane-1", BaseSHA: base}
		reading, err := l.trunkAlreadyRed(ctx, cand, GateOutcome{FailingChecks: []string{"consumer-suite"}})
		if err != nil || !reading.Confirmed || reading.RedSHA != base {
			t.Fatalf("OBSTACLE: trunk reading = %+v, err = %v; want confirmed on base %s", reading, err, base)
		}
		if steps.replayCalls.Load() < 1 {
			t.Fatalf("Replay calls = %d, want >= 1 for OBSTACLE: trunk", steps.replayCalls.Load())
		}
	})
}
