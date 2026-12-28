package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
)

func TestHeavyRedReproofOnOutOfBandCommit(t *testing.T) {
	for _, detached := range []bool{false, true} {
		t.Run(fmt.Sprintf("detached=%t", detached), func(t *testing.T) {
			ctx := context.Background()
			h := newRevertHarness(t, nil)
			l, dir, red := seedHeavyRedReproof(t, h, false)
			var calls []string
			if detached {
				argsPath := filepath.Join(l.cfg.LaneRoot, "args.txt")
				gate := filepath.Join(l.cfg.LaneRoot, "gate")
				script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" >> %q\n", argsPath) +
					`printf '%s\n' '{"record_version":1,"kind":"gate.verdict","id":"v1","producer":{"system":"tillr","utility":"tillr-gate","version":"0.1.0"},"created_at":"2026-11-26T00:00:00Z","payload":{"verdict":"pass","checks":[{"check_id":"test-fast","result":"pass","duration_ms":1}]}}'` + "\n"
				if err := os.WriteFile(gate, []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
				l.cfg.Steps = &ProcessSteps{Root: h.root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, HeavyGateBin: gate}
				t.Cleanup(func() {
					args, err := os.ReadFile(argsPath)
					if err != nil || strings.Count(string(args), "--only\ntest-fast\n") != 1 || strings.Count(string(args), "--heavy-tree\n") != 1 {
						t.Errorf("detached gate args = %q, err=%v, want exactly one heavy invocation with --only test-fast", args, err)
					}
				})
			} else {
				l.cfg.Steps = heavyTestSteps{judge: func(_ context.Context, work, only string) ([]HeavyCheck, error) {
					calls = append(calls, only)
					if raw, err := os.ReadFile(filepath.Join(work, "src", "status.txt")); err != nil || string(raw) != "fixed\n" {
						return nil, fmt.Errorf("targeted checkout: got %q, err=%v", raw, err)
					}
					return []HeavyCheck{{CheckID: only, Result: "pass"}}, nil
				}}
			}
			trigger := func(tip string) {
				t.Helper()
				if err := l.maybeRolling(ctx, tip, false, &LoopResult{}); err != nil {
					t.Fatal(err)
				}
				l.heavyState.WG.Wait()
			}
			assertSuppressed := func(tip string) {
				t.Helper()
				trigger(tip)
				trigger(tip)
				line := "loop: heavy proof suppressed for " + shortSHA(tip) + ": red-checks-unproved (unresolved=test-fast)"
				if got := strings.Count(h.report.String(), line); got != 1 {
					t.Fatalf("suppression logged %d times for %s, want 1:\n%s", got, tip, h.report)
				}
				if got := heavyGit(t, h.root, "rev-parse", heavy.GreenRef); got != h.base || len(calls) != 0 {
					t.Fatalf("suppressed tip: green=%s, calls=%v", got, calls)
				}
			}
			assertSuppressed(red)
			assertSuppressed(commitHeavyReproofPath(t, h.root, "docs/note.txt", "unrelated\n"))
			tip := commitHeavyReproofPath(t, h.root, "src/status.txt", "fixed\n")
			trigger(tip)
			trigger(tip)
			if !detached && !slices.Equal(calls, []string{"test-fast"}) {
				t.Fatalf("heavy calls=%v, want [test-fast]", calls)
			}
			wm, err := heavy.ReadCheckWatermarks(ctx, h.root, dir, l.cfg.Store, nil)
			if c := wm.Checks["test-fast"]; err != nil || c.Status != "green" || c.GreenCommit != tip {
				t.Fatalf("aggregate watermark=%+v, err=%v; report:\n%s", c, err, h.report)
			}
			if got := heavyGit(t, h.root, "rev-parse", heavy.GreenRef); got != tip {
				t.Fatalf("green ref=%s, want %s; report:\n%s", got, tip, h.report)
			}
			run := readHeavyReproofReceipt(t, dir)
			if run.Result != "green" || run.TipSHA != tip || !slices.Equal(run.TargetedChecks, []string{"test-fast"}) || len(run.Checks) != 1 {
				t.Fatalf("targeted receipt=%+v", run)
			}
		})
	}
}

func TestHeavyRedReproofAfterMergeDirectPushKeepsAggregateUnresolved(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, nil)
	l, dir, red := seedHeavyRedReproof(t, h, false)
	var calls []string
	l.cfg.Steps = heavyTestSteps{judge: func(_ context.Context, work, only string) ([]HeavyCheck, error) {
		calls = append(calls, only)
		if raw, err := os.ReadFile(filepath.Join(work, "src", "status.txt")); err != nil || string(raw) != "fixed\n" {
			return nil, fmt.Errorf("targeted checkout: got %q, err=%v", raw, err)
		}
		return []HeavyCheck{{CheckID: only, Result: "pass"}}, nil
	}}
	trigger := func(tip string) {
		t.Helper()
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()
	}
	assertSuppressed := func(tip string) {
		t.Helper()
		trigger(tip)
		trigger(tip)
		line := "loop: heavy proof suppressed for " + shortSHA(tip) + ": red-checks-unproved (unresolved=test-fast)"
		if got := strings.Count(h.report.String(), line); got != 1 {
			t.Fatalf("suppression logged %d times for %s, want 1:\n%s", got, tip, h.report)
		}
		if got := heavyGit(t, h.root, "rev-parse", heavy.GreenRef); got != h.base || len(calls) != 0 {
			t.Fatalf("suppressed tip: green=%s, calls=%v", got, calls)
		}
	}
	// A direct push after the red aggregate receipt, outside test-fast's src/ scope,
	// leaves the aggregate unresolved.
	assertSuppressed(red)
	outOfScope := commitHeavyReproofPath(t, h.root, "docs/note.txt", "unrelated\n")
	assertSuppressed(outOfScope)
	// A targeted receipt for an unrelated selector keeps the unjudged aggregate in the
	// red receipt, as judgeRedReproof does for unresolved checks it did not run.
	unrelatedTip := commitHeavyReproofPath(t, h.root, "docs/other.txt", "unrelated\n")
	unrelated := HeavyRun{TipSHA: unrelatedTip, BaseSHA: h.base, Result: "red", TargetedChecks: []string{"already-green"}, Checks: []HeavyCheck{
		{CheckID: "already-green", Result: "pass"},
		{CheckID: "test-fast", Result: "fail", CarriedRedFrom: red},
	}}
	if err := heavyrun.PublishHeavy(dir, unrelated); err != nil {
		t.Fatal(err)
	}
	l.recordHeavyCadenceRun(ctx, unrelated)
	assertSuppressed(unrelatedTip)
	// A direct push inside test-fast's read scope proves it on matching green evidence.
	tip := commitHeavyReproofPath(t, h.root, "src/status.txt", "fixed\n")
	trigger(tip)
	trigger(tip)
	if !slices.Equal(calls, []string{"test-fast"}) {
		t.Fatalf("heavy calls=%v, want [test-fast]; report:\n%s", calls, h.report)
	}
	if got := heavyGit(t, h.root, "rev-parse", heavy.GreenRef); got != tip {
		t.Fatalf("green ref=%s, want %s; report:\n%s", got, tip, h.report)
	}
	if run := readHeavyReproofReceipt(t, dir); run.Result != "green" || run.TipSHA != tip || !slices.Equal(run.TargetedChecks, []string{"test-fast"}) {
		t.Fatalf("targeted receipt=%+v", run)
	}
}

func TestHeavyRedReproofDoesNotRepeatFaultedCheckAfterRestart(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, nil)
	l, dir, red := seedHeavyRedReproof(t, h, false)
	tip := commitHeavyReproofPath(t, h.root, "src/status.txt", "changed\n")
	var calls []string
	l.cfg.Steps = heavyTestSteps{judge: func(_ context.Context, _, only string) ([]HeavyCheck, error) {
		calls = append(calls, only)
		return nil, errors.New("fixture fault before verdict")
	}}
	for _, loop := range []*Loop{l, {cfg: l.cfg, gatePolicy: l.gatePolicy}} {
		if err := loop.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		loop.heavyState.WG.Wait()
	}
	if !slices.Equal(calls, []string{"test-fast"}) {
		t.Fatalf("heavy calls=%v, want [test-fast]", calls)
	}
	if run := readHeavyReproofReceipt(t, dir); run.TipSHA != red || run.Result != "red" {
		t.Fatalf("fault replaced red receipt: %+v", run)
	}
}

func TestHeavyRedReproofPreservesUnselectedRedAndGreenFloor(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, nil)
	l, dir, red := seedHeavyRedReproof(t, h, true)
	var calls []string
	l.cfg.Steps = heavyTestSteps{judge: func(_ context.Context, _, only string) ([]HeavyCheck, error) {
		calls = append(calls, only)
		return []HeavyCheck{{CheckID: only, Result: "pass"}}, nil
	}}
	trigger := func(tip string) {
		t.Helper()
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()
	}
	first := commitHeavyReproofPath(t, h.root, "src/status.txt", "fixed\n")
	trigger(first)
	partial := readHeavyReproofReceipt(t, dir)
	if partial.Result != "red" || len(partial.Checks) != 2 || partial.Checks[1].CheckID != "second-red" || partial.Checks[1].CarriedRedFrom != red {
		t.Fatalf("partial receipt did not preserve other red check: %+v", partial)
	}
	// Change an already-green check's own reads as part of the second repair.
	writeHeavyReproofPath(t, h.root, "audit/status.txt", "changed\n")
	heavyGit(t, h.root, "add", "audit/status.txt")
	tip := commitHeavyReproofPath(t, h.root, "second/status.txt", "fixed\n")
	trigger(tip)
	if !slices.Equal(calls, []string{"test-fast", "second-red"}) {
		t.Fatalf("heavy calls=%v, want [test-fast second-red]", calls)
	}
	if run := readHeavyReproofReceipt(t, dir); run.TipSHA != tip || run.Result != "green" {
		t.Fatalf("final receipt=%+v", run)
	}
	if got := heavyGit(t, h.root, "rev-parse", heavy.GreenRef); got != first {
		t.Fatalf("targeted proof green=%s, want prior tip %s where already-green still had evidence", got, first)
	}
}

func seedHeavyRedReproof(t *testing.T, h *revertHarness, secondRed bool) (*Loop, string, string) {
	t.Helper()
	ctx := context.Background()
	l := h.loop
	l.gatePolicy.LandingStrategy = "after-merge"
	l.gatePolicy.HeavyCadence.IntervalMinutes = 1
	l.cfg.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	l.cfg.Report = h.report
	checks := map[string]heavy.CheckWatermark{}
	var results []HeavyCheck
	for _, spec := range []struct{ id, path, status string }{
		{"test-fast", "src/", "red"}, {"second-red", "second/", "red"}, {"already-green", "audit/", "green"},
	} {
		if spec.id == "second-red" && !secondRed {
			continue
		}
		writeHeavyReproofPath(t, h.root, "tools/gate/checks/"+spec.id+".json", fmt.Sprintf(`{"id":%q,"scope":"tree","tier":"heavy","reads":[%q],"timeout_ms":1000,"command":["true"]}`, spec.id, spec.path))
		wm := heavy.CheckWatermark{Status: spec.status, CheckID: spec.id, Reads: []string{spec.path}, EffectiveReads: []string{spec.path}}
		result := "fail"
		if spec.status == "green" {
			wm.GreenCommit, wm.LastJudgedCommit = h.base, h.base
			result = "pass"
		}
		checks[spec.id] = wm
		results = append(results, HeavyCheck{CheckID: spec.id, Result: result})
	}
	heavyGit(t, h.root, "add", "tools/gate/checks")
	red := commitHeavyReproofPath(t, h.root, "src/status.txt", "broken\n")
	dir, err := heavy.Directory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, wm := range checks {
		if wm.Status == "red" {
			wm.LastJudgedCommit = red
			checks[id] = wm
		}
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavy.CheckWatermarksFile, heavy.CheckWatermarks{Version: heavy.CheckWatermarksVersion, Checks: checks}); err != nil {
		t.Fatal(err)
	}
	if err := heavyrun.PublishHeavy(dir, HeavyRun{TipSHA: red, BaseSHA: h.base, Result: "red", Checks: results}); err != nil {
		t.Fatal(err)
	}
	l.recordHeavyCadenceRun(ctx, HeavyRun{TipSHA: red, Result: "red"})
	return l, dir, red
}

func writeHeavyReproofPath(t *testing.T, root, path, content string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, full, content)
}

func commitHeavyReproofPath(t *testing.T, root, path, content string) string {
	t.Helper()
	writeHeavyReproofPath(t, root, path, content)
	heavyGit(t, root, "add", path)
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "test: change "+path)
	return heavyGit(t, root, "rev-parse", "HEAD")
}

func readHeavyReproofReceipt(t *testing.T, dir string) HeavyRun {
	t.Helper()
	var run HeavyRun
	raw, err := os.ReadFile(filepath.Join(dir, "heavy.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &run); err != nil {
		t.Fatal(err)
	}
	return run
}
