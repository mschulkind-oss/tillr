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
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

func int64Ptr(v int64) *int64 { return &v }

func recordTestGateRun(
	t *testing.T,
	ctx context.Context,
	root, storePath, runID string,
	at time.Time,
	checks map[string]GateCheckMeasurement,
	profile *SlownessProfile,
) {
	t.Helper()
	dir := drainmodel.RunDir(root, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	wallMS := int64(1000)
	obs := struct {
		RunID       string                          `json:"run_id"`
		ExecutionID string                          `json:"gate_execution_id"`
		WallMS      *int64                          `json:"wall_ms,omitempty"`
		ExitCode    int                             `json:"exit_code"`
		Checks      map[string]GateCheckMeasurement `json:"checks"`
	}{
		RunID:       runID,
		ExecutionID: "exec-" + runID,
		WallMS:      &wallMS,
		ExitCode:    0,
		Checks:      checks,
	}
	if err := drainmodel.AppendRunLine(root, runID, GateTimingFile, obs); err != nil {
		t.Fatal(err)
	}
	if profile != nil {
		raw, err := json.Marshal(profile)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, SlownessProfileFile), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := AppendFastGateTiming(ctx, storePath, FastGateTimingPayload{
		ItemID:       "item-test",
		RunID:        runID,
		WallMS:       wallMS,
		ExitCode:     0,
		SlowestCheck: "go-affected",
	}, at); err != nil {
		t.Fatal(err)
	}
}

func TestSlowCheckDriftCPUSourceAndExecutionFiltering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	policy := testbudgets.Policy{
		Present: true,
		Checks: map[string]testbudgets.CheckBudget{
			"go-affected": {
				CPUBudgetMS:  int64Ptr(1000),
				WallTargetMS: int64Ptr(5000),
			},
		},
		Drift: testbudgets.DriftPolicy{
			FileMaintenanceItem: true,
			WindowRuns:          3,
			MinOverTargetRuns:   2,
		},
	}

	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	// 1. /proc fallback and "unavailable" must NOT trigger cpu_budget_ms drift,
	//    and reused/not-run must NOT count toward window_runs.
	recordTestGateRun(t, ctx, root, storePath, "run-1", now, map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(500), CPUTimeMS: int64Ptr(9000), CPUSource: "/proc"},
	}, nil)
	recordTestGateRun(t, ctx, root, storePath, "run-2", now.Add(time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(500), CPUTimeMS: int64Ptr(9000), CPUSource: "unavailable"},
	}, nil)
	recordTestGateRun(t, ctx, root, storePath, "run-3", now.Add(2*time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionReused, WallMS: int64Ptr(9000), CPUTimeMS: int64Ptr(9000), CPUSource: "kernel task-clock counter"},
	}, nil)
	recordTestGateRun(t, ctx, root, storePath, "run-4", now.Add(3*time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionNotRun, WallMS: int64Ptr(9000), CPUTimeMS: int64Ptr(9000), CPUSource: "cgroup v2 cpu.stat"},
	}, nil)

	filed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "", policy, now.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 0 {
		t.Fatalf("expected no drift item for /proc, unavailable, reused, not-run; got %v", filed)
	}

	// 2. Two kernel-backed CPU overruns (task-clock + cgroup v2 cpu.stat) in the last 3 ran runs trigger filing.
	recordTestGateRun(t, ctx, root, storePath, "run-5", now.Add(4*time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(500), CPUTimeMS: int64Ptr(1500), CPUSource: "kernel task-clock counter"},
	}, nil)
	recordTestGateRun(t, ctx, root, storePath, "run-6", now.Add(5*time.Minute), map[string]GateCheckMeasurement{
		"go-affected": {Execution: GateExecutionRan, WallMS: int64Ptr(500), CPUTimeMS: int64Ptr(1600), CPUSource: "cgroup v2 cpu.stat"},
	}, nil)

	filed, err = EvaluateSlowCheckDrift(ctx, root, storePath, "run-6", policy, now.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 || filed[0] != "slow-check-go-affected" {
		t.Fatalf("filed = %v, want [slow-check-go-affected]", filed)
	}
}

func TestSlowCheckDriftWallTargetTriggersAcrossAllExecutedRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	policy := testbudgets.Policy{
		Present: true,
		Checks: map[string]testbudgets.CheckBudget{
			"docs-check": {
				CPUBudgetMS:  int64Ptr(5000),
				WallTargetMS: int64Ptr(1000),
			},
		},
		Drift: testbudgets.DriftPolicy{
			FileMaintenanceItem: true,
			WindowRuns:          4,
			MinOverTargetRuns:   2,
		},
	}

	now := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	// Even with /proc and unavailable cpu_source, wall_target_ms applies across all executed runs.
	recordTestGateRun(t, ctx, root, storePath, "run-w1", now, map[string]GateCheckMeasurement{
		"docs-check": {Execution: GateExecutionRan, WallMS: int64Ptr(1500), CPUTimeMS: int64Ptr(100), CPUSource: "/proc"},
	}, nil)
	recordTestGateRun(t, ctx, root, storePath, "run-w2", now.Add(time.Minute), map[string]GateCheckMeasurement{
		"docs-check": {Execution: GateExecutionRan, WallMS: int64Ptr(1800), CPUSource: "unavailable"},
	}, nil)

	filed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-w2", policy, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 || filed[0] != "slow-check-docs-check" {
		t.Fatalf("filed = %v, want [slow-check-docs-check]", filed)
	}
}

func TestSlowCheckDriftDeduplicationRefreshAndSequence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Write repo gate-policy.json so RecordGateTiming triggers drift evaluation automatically.
	cfgDir := filepath.Join(root, "config", "tillr")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	policyJSON := `{
  "test_budgets": {
    "checks": {
      "go-affected": { "cpu_budget_ms": 1000, "wall_target_ms": 2000 }
    },
    "drift": {
      "file_maintenance_item": true,
      "window_runs": 5,
      "min_over_target_runs": 2
    }
  }
}`
	if err := os.WriteFile(filepath.Join(cfgDir, "gate-policy.json"), []byte(policyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	writeVerdictAndProfile := func(runID string, cpuMS, wallMS int64, testName string) {
		t.Helper()
		dir := drainmodel.RunDir(root, runID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		verdict := fmt.Sprintf(`{"payload":{"checks":[{"check_id":"go-affected","result":"pass","duration_ms":%d,"cpu_time_ms":%d,"cpu_source":"kernel task-clock counter","start_unix_nano":1000000,"end_unix_nano":2000000}]}}`, wallMS, cpuMS)
		if err := os.WriteFile(filepath.Join(dir, GateFastVerdictFile), []byte(verdict), 0o644); err != nil {
			t.Fatal(err)
		}
		prof := SlownessProfile{
			RecordVersion: 1,
			Kind:          "gate.slowness-profile",
			RunID:         runID,
			Checks: []SlownessCheckProfile{{
				CheckID:   "go-affected",
				Execution: GateExecutionRan,
				WallMS:    wallMS,
				CPUTimeMS: cpuMS,
				CPUSource: "kernel task-clock counter",
				TopTests: []SlownessTestEntry{{
					Package:   "tools/tillr-drain/drain",
					Test:      testName,
					ElapsedMS: 950,
				}},
				Builds: SlownessBuildsProfile{
					GoBuildInvocations: 4,
					TestSubprocessBuilds: []SlownessSubprocessBuild{{
						File:  "tools/tillr-drain/drain/cli_test.go",
						Test:  "TestCLISmoke",
						Count: 2,
					}},
				},
				StructuralFindings: []SlownessStructuralFinding{{
					Rule:     "forbid_explicit_sleep",
					File:     "tools/tillr-drain/drain/retry_test.go",
					Symbol:   "TestRetryBackoff",
					Severity: "profile",
					Detail:   "time.Sleep(1s)",
				}},
			}},
		}
		raw, err := json.Marshal(prof)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, SlownessProfileFile), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	exit0 := 0
	// Run 1 & Run 2: trigger slow-check-go-affected.
	writeVerdictAndProfile("run-seq-1", 1500, 1000, "TestSlowAlpha")
	RecordGateTiming(ctx, root, storePath, "item-1", "run-seq-1", drainmodel.StepSpan{
		StartedAtMS: now.UnixMilli(), FinishedAtMS: now.Add(time.Second).UnixMilli(), ExitCode: &exit0,
	})
	writeVerdictAndProfile("run-seq-2", 1600, 1000, "TestSlowBeta")
	RecordGateTiming(ctx, root, storePath, "item-2", "run-seq-2", drainmodel.StepSpan{
		StartedAtMS: now.Add(time.Minute).UnixMilli(), FinishedAtMS: now.Add(time.Minute + time.Second).UnixMilli(), ExitCode: &exit0,
	})

	// Verify item filed with ordinary rank, non-blocking, criteria, and .tillr/profiles/slow-check-go-affected.json.
	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		var state, rank, seat, intake, kind, critText string
		if err := r.QueryRow(`SELECT state, rank, seat, intake_source, repair_kind FROM items WHERE item_id = 'slow-check-go-affected'`).Scan(&state, &rank, &seat, &intake, &kind); err != nil {
			return err
		}
		if state != drainmodel.StateInQueue || rank != "" || seat != item.SeatBuild || intake != item.IntakeSourceGenerated {
			t.Fatalf("unexpected item row: state=%q rank=%q seat=%q intake=%q", state, rank, seat, intake)
		}
		if kind != cutoffadmission.RepairSlowCheck {
			t.Fatalf("slow-check repair_kind = %q, want %q", kind, cutoffadmission.RepairSlowCheck)
		}
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = 'slow-check-go-affected' AND criterion_id = ?`, SlowCheckCriterion).Scan(&critText); err != nil {
			return err
		}
		for _, want := range []string{"TestSlowBeta", "TestCLISmoke", "forbid_explicit_sleep", "Facts carried"} {
			if !strings.Contains(critText, want) {
				t.Fatalf("criteria missing %q:\n%s", want, critText)
			}
		}
		if strings.Contains(critText, "tillr-trace slow") || strings.Contains(critText, ".tillr/profiles") {
			t.Fatalf("criteria cite a dead command or unstaged path:\n%s", critText)
		}
		return nil
	}); err != nil {
		rs.Close()
		t.Fatal(err)
	}
	rs.Close()

	profPath := filepath.Join(root, ".tillr", "profiles", "slow-check-go-affected.json")
	profBytes, err := os.ReadFile(profPath)
	if err != nil || !strings.Contains(string(profBytes), "TestSlowBeta") {
		t.Fatalf("profile missing or stale: err=%v body=%s", err, string(profBytes))
	}

	// Run 3: open item exists -> refresh profile and append update event, do NOT file duplicate.
	writeVerdictAndProfile("run-seq-3", 1700, 1000, "TestSlowGamma")
	RecordGateTiming(ctx, root, storePath, "item-3", "run-seq-3", drainmodel.StepSpan{
		StartedAtMS: now.Add(2 * time.Minute).UnixMilli(), FinishedAtMS: now.Add(2*time.Minute + time.Second).UnixMilli(), ExitCode: &exit0,
	})

	profBytes, err = os.ReadFile(profPath)
	if err != nil || !strings.Contains(string(profBytes), "TestSlowGamma") {
		t.Fatalf("profile not refreshed: err=%v body=%s", err, string(profBytes))
	}
	rs, err = store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		var count, logsCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'slow-check-go-affected%'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("expected 1 slow-check item (deduplicated), got %d", count)
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = 'slow-check-go-affected'`, storelog.FixerLogsKind).Scan(&logsCount); err != nil {
			return err
		}
		if logsCount != 1 {
			t.Fatalf("expected 1 fixer-logs update event on refresh, got %d", logsCount)
		}
		return nil
	}); err != nil {
		rs.Close()
		t.Fatal(err)
	}
	rs.Close()

	// Land slow-check-go-affected, then Run 4 -> files slow-check-go-affected-2.
	ws, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'slow-check-go-affected'`)
		return err
	}); err != nil {
		ws.Close()
		t.Fatal(err)
	}
	ws.Close()

	writeVerdictAndProfile("run-seq-4", 1800, 1000, "TestSlowDelta")
	RecordGateTiming(ctx, root, storePath, "item-4", "run-seq-4", drainmodel.StepSpan{
		StartedAtMS: now.Add(3 * time.Minute).UnixMilli(), FinishedAtMS: now.Add(3*time.Minute + time.Second).UnixMilli(), ExitCode: &exit0,
	})

	prof2Path := filepath.Join(root, ".tillr", "profiles", "slow-check-go-affected-2.json")
	if raw2, err := os.ReadFile(prof2Path); err != nil || !strings.Contains(string(raw2), "TestSlowDelta") {
		t.Fatalf("expected second sequence profile at %s: err=%v", prof2Path, err)
	}
}

func TestEvaluateSlowCheckDriftPreGateBudgetPackagePressure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-drain", "drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	durations := `{
  "github.com/mschulkind-oss/tillr-drain/drain": {"TestHeavyDrain": 150.0, "TestOther": 5.0},
  "github.com/mschulkind-oss/tillr-gate": {"TestFast": 14.5},
  "github.com/mschulkind-oss/tillr/scenario": {"TestE2E": 300.0}
}`
	if err := os.WriteFile(filepath.Join(root, "tools", "go-test-durations.json"), []byte(durations), 0o644); err != nil {
		t.Fatal(err)
	}

	preGate := int64(120000)
	policy := testbudgets.Policy{
		Present:           true,
		PreGateBudgetMS:   &preGate,
		PostMergePackages: []string{"github.com/mschulkind-oss/tillr/scenario"},
		TopSlowestTests:   5,
		Drift: testbudgets.DriftPolicy{
			FileMaintenanceItem:        true,
			WindowRuns:                 10,
			MinOverTargetRuns:          3,
			ThrottleOverBudgetPackages: true,
		},
	}

	filed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-pkg-1", policy, now)
	if err != nil {
		t.Fatalf("EvaluateSlowCheckDrift: %v", err)
	}
	pkg := "github.com/mschulkind-oss/tillr-drain/drain"
	wantHeavyID := SlowCheckSliceID(pkg, SlowCheckSliceKindTest, "TestHeavyDrain")
	wantOtherID := SlowCheckSliceID(pkg, SlowCheckSliceKindTest, "TestOther")
	if len(filed) != 2 || filed[0] != wantHeavyID || filed[1] != wantOtherID {
		t.Fatalf("filed = %v, want [%s %s]", filed, wantHeavyID, wantOtherID)
	}

	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range []struct {
			id      string
			want    string
			notWant string
		}{
			{wantHeavyID, "TestHeavyDrain", "TestOther"},
			{wantOtherID, "TestOther", "TestHeavyDrain"},
		} {
			var state, rank, allowed, crit string
			if err := r.QueryRow(`SELECT state, rank, allowed_paths FROM items WHERE item_id = ?`, tc.id).Scan(&state, &rank, &allowed); err != nil {
				return err
			}
			if state != drainmodel.StateInQueue || rank != "000" || !strings.Contains(allowed, "tools/tillr-drain/drain/") {
				t.Fatalf("%s row = state=%q rank=%q allowed=%q", tc.id, state, rank, allowed)
			}
			if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ? AND criterion_id = ?`, tc.id, SlowCheckCriterion).Scan(&crit); err != nil {
				return err
			}
			if !strings.Contains(crit, tc.want) || !strings.Contains(crit, "^"+tc.want+"$") {
				t.Fatalf("%s criteria missing focused test %s:\n%s", tc.id, tc.want, crit)
			}
			if strings.Contains(crit, tc.notWant) {
				t.Fatalf("%s criteria leaked unrelated test %s:\n%s", tc.id, tc.notWant, crit)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	profPath := filepath.Join(root, ".tillr", "profiles", wantHeavyID+".json")
	if raw, err := os.ReadFile(profPath); err != nil || !strings.Contains(string(raw), "TestHeavyDrain") || strings.Contains(string(raw), "TestOther") {
		t.Fatalf("scoped profile missing or leaked at %s: err=%v body=%s", profPath, err, string(raw))
	}

	// Re-running with the same durations deduplicates both open per-test slices.
	filedAgain, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-pkg-2", policy, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("second EvaluateSlowCheckDrift: %v", err)
	}
	if len(filedAgain) != 2 || filedAgain[0] != wantHeavyID || filedAgain[1] != wantOtherID {
		t.Fatalf("second filed = %v, want [%s %s]", filedAgain, wantHeavyID, wantOtherID)
	}
	rs2, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs2.Close()
	if err := rs2.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'slow-check-%'`).Scan(&count); err != nil {
			return err
		}
		if count != 2 {
			t.Fatalf("expected 2 deduplicated slice items, got %d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStageSlowProfileCopiesProfileIntoScratch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	scratch := filepath.Join(t.TempDir(), "scratch")
	profDir := filepath.Join(root, ".tillr", "profiles")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profDir, "slow-check-x.json"), []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	facts, err := StageSlowProfile(root, "slow-check-x", scratch)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(scratch, "slowness-profile.json"))
	if err != nil || string(got) != `{"a":1}` {
		t.Fatalf("staged profile = %q, %v", got, err)
	}
	if !strings.Contains(facts, filepath.Join(scratch, "slowness-profile.json")) {
		t.Fatalf("facts do not name the staged path: %s", facts)
	}
	if f, err := StageSlowProfile(root, "slow-check-missing", scratch); err != nil || !strings.Contains(f, "none was recorded") {
		t.Fatalf("missing profile = %q, %v", f, err)
	}
	if f, err := StageSlowProfile(root, "item-other", scratch); err != nil || f != "" {
		t.Fatalf("non-slow item = %q, %v", f, err)
	}
}

func TestSlowCheckDriftDocumentsParallelContentionWithinBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	policy := testbudgets.Policy{
		Present: true,
		Checks: map[string]testbudgets.CheckBudget{
			"documents": {
				CPUBudgetMS:  int64Ptr(2000),
				WallTargetMS: int64Ptr(10000),
			},
		},
		Drift: testbudgets.DriftPolicy{
			FileMaintenanceItem: true,
			WindowRuns:          10,
			MinOverTargetRuns:   3,
		},
	}

	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		runID := fmt.Sprintf("run-doc-%d", i+1)
		recordTestGateRun(t, ctx, root, storePath, runID, now.Add(time.Duration(i)*time.Minute), map[string]GateCheckMeasurement{
			"documents": {
				Execution: GateExecutionRan,
				WallMS:    int64Ptr(6300),
				CPUTimeMS: int64Ptr(988),
				CPUSource: "kernel task-clock counter",
			},
		}, nil)
	}

	filed, err := EvaluateSlowCheckDrift(ctx, root, storePath, "run-doc-5", policy, now.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 0 {
		t.Fatalf("expected no drift item for documents under parallel contention (cpu=988ms, wall=6300ms); got %v", filed)
	}
}
