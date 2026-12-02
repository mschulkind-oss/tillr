package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/shards"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

func TestBuildSlownessProfileGoNonGoReusedNotRunAndWallZero(t *testing.T) {
	t.Parallel()
	cpuBudget := int64(500)
	wallTarget := int64(1000)
	policy := testbudgets.Policy{
		Present:         true,
		TopSlowestTests: 2,
		Checks: map[string]testbudgets.CheckBudget{
			"go-check": {CPUBudgetMS: &cpuBudget, WallTargetMS: &wallTarget},
		},
	}

	collector := newSlownessProfileCollector()
	shardZero := 0
	collector.Set("go-check", shards.CheckProfile{
		TopTests: []shards.TestProfileEntry{
			{Package: "example.com/p", Test: "TestSlow", ElapsedMS: 800, Parallel: true, Shard: &shardZero},
			{Package: "example.com/p", Test: "TestSlow/sub", ElapsedMS: 400, Parallel: true, Shard: &shardZero},
			{Package: "example.com/p", Test: "TestFast", ElapsedMS: 10, Parallel: false, Shard: &shardZero},
		},
		Parallelism: shards.ParallelismProfile{
			TotalTests:          3,
			ParallelTests:       2,
			SerialTests:         1,
			PauseEventsSeen:     2,
			RunnerParallelLimit: 1,
		},
		Builds: shards.BuildsProfile{
			GoBuildInvocations:   1,
			CachedPackages:       0,
			UncachedPackages:     1,
			TestSubprocessBuilds: []shards.TestSubprocessBuild{},
		},
	})
	// Reused check's sidecar (if any) must not be emitted as ran test data.
	collector.Set("reused-check", shards.CheckProfile{
		TopTests: []shards.TestProfileEntry{{Package: "example.com/p", Test: "TestStale", ElapsedMS: 999}},
	})

	wallGo := int64(1200)
	wallNonGo := int64(50)
	wallZero := int64(0)
	verdict := VerdictPayload{
		VerdictID: "verdict-123",
		Result:    ResultPass,
		Checks: []VerdictCheck{
			{
				CheckID:    "go-check",
				Execution:  executionRan,
				Result:     ResultPass,
				WallMS:     &wallGo,
				DurationMS: 1200,
				CPUTimeMS:  750,
				CPUSource:  "kernel task-clock counter",
			},
			{
				CheckID:    "non-go-check",
				Execution:  executionRan,
				Result:     ResultPass,
				WallMS:     &wallNonGo,
				DurationMS: 50,
				CPUTimeMS:  10,
				CPUSource:  "cgroup v2 cpu.stat",
			},
			{
				CheckID:   "reused-check",
				Execution: executionReused,
				Memory:    "remembered",
				Result:    ResultPass,
				WallMS:    &wallZero,
			},
			{
				CheckID:   "not-run-check",
				Execution: executionNotRun,
				Result:    ResultSkipped,
				WallMS:    &wallZero,
			},
		},
	}

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	profile := BuildSlownessProfile(verdict, "run-abc", policy, collector, now)
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["record_version"] != float64(1) || decoded["kind"] != "gate.slowness-profile" {
		t.Fatalf("unexpected header: %v", decoded)
	}
	if decoded["verdict_id"] != "verdict-123" || decoded["run_id"] != "run-abc" {
		t.Fatalf("unexpected ids: %v", decoded)
	}

	checks := decoded["checks"].([]any)
	if len(checks) != 4 {
		t.Fatalf("len(checks) = %d, want 4", len(checks))
	}

	goMap := checks[0].(map[string]any)
	if _, ok := goMap["cpu_utilization_ratio"]; !ok {
		t.Fatalf("expected cpu_utilization_ratio on go-check")
	}
	if len(goMap["top_tests"].([]any)) != 2 {
		t.Fatalf("expected top_tests truncated to TopSlowestTests=2, got %v", goMap["top_tests"])
	}
	budgetMap := goMap["budget"].(map[string]any)
	if budgetMap["over_cpu_budget_ms"] != float64(250) || budgetMap["over_wall_target_ms"] != float64(200) {
		t.Fatalf("unexpected budget: %v", budgetMap)
	}

	for _, idx := range []int{1, 2, 3} {
		cm := checks[idx].(map[string]any)
		if _, ok := cm["top_tests"].([]any); !ok || len(cm["top_tests"].([]any)) != 0 {
			t.Fatalf("check %d expected empty array top_tests, got %T %v", idx, cm["top_tests"], cm["top_tests"])
		}
		if _, ok := cm["structural_findings"].([]any); !ok || len(cm["structural_findings"].([]any)) != 0 {
			t.Fatalf("check %d expected empty array structural_findings, got %T %v", idx, cm["structural_findings"], cm["structural_findings"])
		}
		bm := cm["builds"].(map[string]any)
		if _, ok := bm["test_subprocess_builds"].([]any); !ok || len(bm["test_subprocess_builds"].([]any)) != 0 {
			t.Fatalf("check %d expected empty array test_subprocess_builds, got %T %v", idx, bm["test_subprocess_builds"], bm["test_subprocess_builds"])
		}
	}

	for _, idx := range []int{2, 3} {
		cm := checks[idx].(map[string]any)
		if _, ok := cm["cpu_utilization_ratio"]; ok {
			t.Fatalf("check %d with wall_ms=0 must omit cpu_utilization_ratio, got %v", idx, cm["cpu_utilization_ratio"])
		}
	}
}

func TestWriteSlownessProfileAtomicError(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := writeSlownessProfileAtomic(filepath.Join(blocker, "gate.slowness-profile.json"), SlownessProfile{
		RecordVersion: SlownessProfileVersion,
		Kind:          SlownessProfileKind,
		Checks:        []SlownessCheckProfile{},
	})
	if err == nil {
		t.Fatal("expected error writing under a regular file")
	}
}
