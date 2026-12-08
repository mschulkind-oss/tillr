package gatespans

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

func TestSlowCheckSliceIDStabilityAndCollisionResistance(t *testing.T) {
	t.Parallel()

	id1 := SlowCheckSliceID("go-affected", SlowCheckSliceKindPackage, "tools/tillr-drain/drain")
	id2 := SlowCheckSliceID("go-affected", SlowCheckSliceKindPackage, "tools/tillr-drain/drain")
	if id1 != id2 {
		t.Fatalf("SlowCheckSliceID not deterministic: %q != %q", id1, id2)
	}
	if !drainmodel.IsSlowCheckItem(id1) {
		t.Fatalf("SlowCheckSliceID(%q) does not satisfy IsSlowCheckItem", id1)
	}

	// Two long test names sharing the first 35 characters must still get distinct IDs.
	longA := SlowCheckSliceID("github.com/mschulkind-oss/tillr-drain/drain", SlowCheckSliceKindTest, "TestVeryLongSharedPrefixNameForSlowCheckCaseAlpha")
	longB := SlowCheckSliceID("github.com/mschulkind-oss/tillr-drain/drain", SlowCheckSliceKindTest, "TestVeryLongSharedPrefixNameForSlowCheckCaseBeta")
	if longA == longB {
		t.Fatalf("expected distinct slice IDs for long test names with shared prefix, both got %q", longA)
	}

	// Empty kind or target falls back to SlowCheckBaseID.
	if got := SlowCheckSliceID("docs-check", "", ""); got != SlowCheckBaseID("docs-check") {
		t.Fatalf("empty slice fallback = %q, want %q", got, SlowCheckBaseID("docs-check"))
	}
}

func TestSlowCheckDriftSplitsMultiPackageCheckIntoPackageSlices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	for _, rel := range []string{
		"tools/tillr-drain/drain",
		"tools/tillr-drain/internal/gatespans",
		"tools/tillr-gate/goaffected",
		"tools/tillr-cli",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	policy := testbudgets.Policy{
		Present: true,
		Checks: map[string]testbudgets.CheckBudget{
			"go-affected": {CPUBudgetMS: int64Ptr(1000)},
		},
		Drift: testbudgets.DriftPolicy{
			FileMaintenanceItem: true,
			WindowRuns:          4,
			MinOverTargetRuns:   2,
		},
	}

	makeMultiPkgProfile := func(runID string) *SlownessProfile {
		return &SlownessProfile{
			RecordVersion: 1,
			Kind:          "gate.slowness-profile",
			RunID:         runID,
			Checks: []SlownessCheckProfile{{
				CheckID:   "go-affected",
				Execution: GateExecutionRan,
				WallMS:    8000,
				CPUTimeMS: 12000,
				CPUSource: "kernel task-clock counter",
				TopTests: []SlownessTestEntry{
					{Package: "tools/tillr-drain/drain", Test: "TestDrainSlowA", ElapsedMS: 4500},
					{Package: "tools/tillr-drain/drain", Test: "TestDrainSlowB", ElapsedMS: 2500},
					{Package: "tools/tillr-drain/internal/gatespans", Test: "TestGateSlow", ElapsedMS: 3200},
					{Package: "tools/tillr-gate/goaffected", Test: "TestAffectedSlow", ElapsedMS: 2100},
					{Package: "tools/tillr-cli", Test: "TestCLISlow", ElapsedMS: 1200},
				},
				Builds: SlownessBuildsProfile{
					GoBuildInvocations: 3,
					TestSubprocessBuilds: []SlownessSubprocessBuild{
						{File: "tools/tillr-drain/drain/cli_test.go", Test: "TestDrainSlowA", Count: 2},
						{File: "tools/tillr-gate/goaffected/run_test.go", Test: "TestAffectedSlow", Count: 1},
					},
				},
				StructuralFindings: []SlownessStructuralFinding{
					{Rule: "forbid_explicit_sleep", File: "tools/tillr-drain/drain/retry_test.go", Symbol: "TestDrainSlowB", Severity: "profile", Detail: "time.Sleep(1s)"},
					{Rule: "forbid_explicit_sleep", File: "tools/tillr-drain/internal/gatespans/slow_test.go", Symbol: "TestGateSlow", Severity: "profile", Detail: "time.Sleep(2s)"},
				},
			}},
		}
	}

	now := time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC)
	recordTestGateRun(t, ctx, root, storePath, "run-mp-1", now, map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(8000), CPUTimeMS: int64Ptr(12000), CPUSource: "kernel task-clock counter"},
	}, makeMultiPkgProfile("run-mp-1"))
	recordTestGateRun(t, ctx, root, storePath, "run-mp-2", now.Add(time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(8000), CPUTimeMS: int64Ptr(12500), CPUSource: "kernel task-clock counter"},
	}, makeMultiPkgProfile("run-mp-2"))

	filed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-mp-2", policy, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wantDrain := SlowCheckSliceID("go-affected", SlowCheckSliceKindPackage, "tools/tillr-drain/drain")
	wantSpans := SlowCheckSliceID("go-affected", SlowCheckSliceKindPackage, "tools/tillr-drain/internal/gatespans")
	wantGate := SlowCheckSliceID("go-affected", SlowCheckSliceKindPackage, "tools/tillr-gate/goaffected")
	if len(filed) != 3 || filed[0] != wantDrain || filed[1] != wantSpans || filed[2] != wantGate {
		t.Fatalf("filed = %v, want [%s %s %s]", filed, wantDrain, wantSpans, wantGate)
	}

	// Verify allowed_paths, scoped criteria, and scoped profile for the top package slice.
	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		var allowed, crit string
		if err := r.QueryRow(`SELECT allowed_paths FROM items WHERE item_id = ?`, wantDrain).Scan(&allowed); err != nil {
			return err
		}
		if !strings.Contains(allowed, "tools/tillr-drain/drain/") {
			t.Fatalf("allowed_paths = %q, want tools/tillr-drain/drain/", allowed)
		}
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ? AND criterion_id = ?`, wantDrain, SlowCheckCriterion).Scan(&crit); err != nil {
			return err
		}
		for _, want := range []string{"tools/tillr-drain/drain", "TestDrainSlowA", "TestDrainSlowB", "retry_test.go"} {
			if !strings.Contains(crit, want) {
				t.Fatalf("criteria missing %q:\n%s", want, crit)
			}
		}
		for _, notWant := range []string{"TestGateSlow", "TestAffectedSlow", "TestCLISlow"} {
			if strings.Contains(crit, notWant) {
				t.Fatalf("criteria leaked unrelated package test %q:\n%s", notWant, crit)
			}
		}
		return nil
	}); err != nil {
		rs.Close()
		t.Fatal(err)
	}
	rs.Close()

	// Run 3 refreshes open slices without filing duplicates.
	recordTestGateRun(t, ctx, root, storePath, "run-mp-3", now.Add(2*time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(8000), CPUTimeMS: int64Ptr(13000), CPUSource: "kernel task-clock counter"},
	}, makeMultiPkgProfile("run-mp-3"))
	refreshed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-mp-3", policy, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(refreshed) != 3 || refreshed[0] != wantDrain || refreshed[1] != wantSpans || refreshed[2] != wantGate {
		t.Fatalf("refreshed = %v, want [%s %s %s]", refreshed, wantDrain, wantSpans, wantGate)
	}

	// Land the top slice -> Run 4 files wantDrain-2 while keeping the other 2 slices deduplicated.
	ws, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, wantDrain)
		return err
	}); err != nil {
		ws.Close()
		t.Fatal(err)
	}
	ws.Close()

	recordTestGateRun(t, ctx, root, storePath, "run-mp-4", now.Add(3*time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(8000), CPUTimeMS: int64Ptr(13500), CPUSource: "kernel task-clock counter"},
	}, makeMultiPkgProfile("run-mp-4"))
	nextFiled, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-mp-4", policy, now.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(nextFiled) != 3 || nextFiled[0] != wantDrain+"-2" || nextFiled[1] != wantSpans || nextFiled[2] != wantGate {
		t.Fatalf("after landing top slice: filed = %v, want [%s %s %s]", nextFiled, wantDrain+"-2", wantSpans, wantGate)
	}
}

func TestSlowCheckDriftSplitsSinglePackageCheckIntoPerTestSlices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-drain", "drain"), 0o755); err != nil {
		t.Fatal(err)
	}

	policy := testbudgets.Policy{
		Present: true,
		Checks: map[string]testbudgets.CheckBudget{
			"go-test-tillr-drain": {CPUBudgetMS: int64Ptr(2000)},
		},
		Drift: testbudgets.DriftPolicy{
			FileMaintenanceItem: true,
			WindowRuns:          4,
			MinOverTargetRuns:   2,
		},
	}

	makeSinglePkgProfile := func(runID string) *SlownessProfile {
		return &SlownessProfile{
			RecordVersion: 1,
			Kind:          "gate.slowness-profile",
			RunID:         runID,
			Checks: []SlownessCheckProfile{{
				CheckID:   "go-test-tillr-drain",
				Execution: GateExecutionRan,
				WallMS:    6000,
				CPUTimeMS: 9000,
				CPUSource: "kernel task-clock counter",
				TopTests: []SlownessTestEntry{
					{Package: "tools/tillr-drain/drain", Test: "TestCachedHuge", ElapsedMS: 9000, Cached: true},
					{Package: "tools/tillr-drain/drain", Test: "TestAlpha", ElapsedMS: 4200},
					{Package: "tools/tillr-drain/drain", Test: "TestBeta", ElapsedMS: 3100},
					{Package: "tools/tillr-drain/drain", Test: "TestGamma", ElapsedMS: 2200},
					{Package: "tools/tillr-drain/drain", Test: "TestDelta", ElapsedMS: 1500},
					{Package: "tools/tillr-drain/drain", Test: "TestFast", ElapsedMS: 200},
				},
			}},
		}
	}

	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	recordTestGateRun(t, ctx, root, storePath, "run-sp-1", now, map[string]GateCheckMeasurement{
		"go-test-tillr-drain": {Execution: GateExecutionRan, WallMS: int64Ptr(6000), CPUTimeMS: int64Ptr(9000), CPUSource: "kernel task-clock counter"},
	}, makeSinglePkgProfile("run-sp-1"))
	recordTestGateRun(t, ctx, root, storePath, "run-sp-2", now.Add(time.Minute), map[string]GateCheckMeasurement{
		"go-test-tillr-drain": {Execution: GateExecutionRan, WallMS: int64Ptr(6000), CPUTimeMS: int64Ptr(9500), CPUSource: "kernel task-clock counter"},
	}, makeSinglePkgProfile("run-sp-2"))

	filed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-sp-2", policy, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wantA := SlowCheckSliceID("go-test-tillr-drain", SlowCheckSliceKindTest, "tools/tillr-drain/drain/TestAlpha")
	wantB := SlowCheckSliceID("go-test-tillr-drain", SlowCheckSliceKindTest, "tools/tillr-drain/drain/TestBeta")
	wantC := SlowCheckSliceID("go-test-tillr-drain", SlowCheckSliceKindTest, "tools/tillr-drain/drain/TestGamma")
	if len(filed) != 3 || filed[0] != wantA || filed[1] != wantB || filed[2] != wantC {
		t.Fatalf("filed = %v, want [%s %s %s]", filed, wantA, wantB, wantC)
	}

	// Re-run deduplicates without filing duplicates.
	recordTestGateRun(t, ctx, root, storePath, "run-sp-3", now.Add(2*time.Minute), map[string]GateCheckMeasurement{
		"go-test-tillr-drain": {Execution: GateExecutionRan, WallMS: int64Ptr(6000), CPUTimeMS: int64Ptr(9600), CPUSource: "kernel task-clock counter"},
	}, makeSinglePkgProfile("run-sp-3"))
	again, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-sp-3", policy, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 3 || again[0] != wantA || again[1] != wantB || again[2] != wantC {
		t.Fatalf("deduped = %v, want [%s %s %s]", again, wantA, wantB, wantC)
	}
}

func TestSlowCheckDriftFallbackWithoutSubBreakdownAndLegacyCoarseOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-drain", "drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-gate"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Part A: Package over pre_gate_budget_ms with only tiny sub-second tests -> falls back to SlowCheckBaseID(pkg).
	manyTiny := map[string]map[string]float64{
		"github.com/mschulkind-oss/tillr-gate": {},
	}
	for i := 0; i < 30; i++ {
		manyTiny["github.com/mschulkind-oss/tillr-gate"][fmt.Sprintf("TestTiny%02d", i)] = 0.5
	}
	durRaw, err := json.Marshal(manyTiny)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools", "go-test-durations.json"), durRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	preGate := int64(10000) // 10s; 30 * 0.5s = 15s > 10s, but every test < 1s
	policy := testbudgets.Policy{
		Present:         true,
		PreGateBudgetMS: &preGate,
		Checks: map[string]testbudgets.CheckBudget{
			"go-affected": {CPUBudgetMS: int64Ptr(1000)},
		},
		Drift: testbudgets.DriftPolicy{
			FileMaintenanceItem: true,
			WindowRuns:          4,
			MinOverTargetRuns:   2,
		},
	}

	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	// Part B: First trigger a coarse slow-check-go-affected with no sub-breakdown.
	recordTestGateRun(t, ctx, root, storePath, "run-fb-1", now, map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(2000), CPUTimeMS: int64Ptr(3000), CPUSource: "kernel task-clock counter"},
	}, nil)
	recordTestGateRun(t, ctx, root, storePath, "run-fb-2", now.Add(time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(2000), CPUTimeMS: int64Ptr(3100), CPUSource: "kernel task-clock counter"},
	}, nil)

	filed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-fb-2", policy, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wantCoarseCheck := SlowCheckBaseID("go-affected")
	wantCoarsePkg := SlowCheckBaseID("github.com/mschulkind-oss/tillr-gate")
	if len(filed) != 2 || filed[0] != wantCoarseCheck || filed[1] != wantCoarsePkg {
		t.Fatalf("fallback filed = %v, want [%s %s]", filed, wantCoarseCheck, wantCoarsePkg)
	}

	// While slow-check-go-affected is still open, a multi-package profile refreshes it instead of double-filing slices.
	multiProf := &SlownessProfile{
		RecordVersion: 1,
		Kind:          "gate.slowness-profile",
		RunID:         "run-fb-3",
		Checks: []SlownessCheckProfile{{
			CheckID:   "go-affected",
			Execution: GateExecutionRan,
			WallMS:    4000,
			CPUTimeMS: 5000,
			CPUSource: "kernel task-clock counter",
			TopTests: []SlownessTestEntry{
				{Package: "tools/tillr-drain/drain", Test: "TestOne", ElapsedMS: 2500},
				{Package: "tools/tillr-gate", Test: "TestTwo", ElapsedMS: 2000},
			},
		}},
	}
	recordTestGateRun(t, ctx, root, storePath, "run-fb-3", now.Add(2*time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(4000), CPUTimeMS: int64Ptr(5000), CPUSource: "kernel task-clock counter"},
	}, multiProf)
	refreshed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-fb-3", policy, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(refreshed) != 2 || refreshed[0] != wantCoarseCheck || refreshed[1] != wantCoarsePkg {
		t.Fatalf("with open legacy coarse item: filed = %v, want [%s %s]", refreshed, wantCoarseCheck, wantCoarsePkg)
	}

	// Once the legacy coarse item lands, subsequent runs file the new per-package slices.
	ws, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, wantCoarseCheck)
		return err
	}); err != nil {
		ws.Close()
		t.Fatal(err)
	}
	ws.Close()

	multiProf4 := *multiProf
	multiProf4.RunID = "run-fb-4"
	recordTestGateRun(t, ctx, root, storePath, "run-fb-4", now.Add(3*time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(4000), CPUTimeMS: int64Ptr(5100), CPUSource: "kernel task-clock counter"},
	}, &multiProf4)
	sliced, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-fb-4", policy, now.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wantSlice1 := SlowCheckSliceID("go-affected", SlowCheckSliceKindPackage, "tools/tillr-drain/drain")
	wantSlice2 := SlowCheckSliceID("go-affected", SlowCheckSliceKindPackage, "tools/tillr-gate")
	if len(sliced) != 3 || sliced[0] != wantSlice1 || sliced[1] != wantSlice2 || sliced[2] != wantCoarsePkg {
		t.Fatalf("after landing legacy coarse item: filed = %v, want [%s %s %s]", sliced, wantSlice1, wantSlice2, wantCoarsePkg)
	}
}
