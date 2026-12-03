package heavyrun

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func initHeavyCPUStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(scratchUnderDurable(t), "state.db")
	db, err := store.InitFixture(context.Background(), path)
	if err != nil {
		t.Fatalf("init store: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	return path
}

func TestHeavyRunnerRecordsCPUInStoreAndArtifacts(t *testing.T) {
	t.Parallel()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	tip := heavyCommit(t, root, "cpu-tip")
	storePath := initHeavyCPUStore(t)

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	stalledOnce := false
	runner := heavyFixture(t, root, func(_ context.Context, _ string, only string) ([]HeavyCheck, error) {
		if only == "lint" {
			return []HeavyCheck{{
				CheckID:    "lint",
				Result:     "pass",
				DurationMS: 120,
				CPUTimeMS:  95,
				CPUSource:  "kernel task-clock counter",
			}}, nil
		}
		if !stalledOnce {
			stalledOnce = true
			return []HeavyCheck{
				{
					CheckID:    "unit",
					Result:     "pass",
					DurationMS: 400,
					CPUTimeMS:  750,
					CPUSource:  "kernel task-clock counter",
				},
				{
					CheckID:    "lint",
					Result:     "stalled",
					DurationMS: 500,
					CPUTimeMS:  40,
					CPUSource:  "kernel task-clock counter",
				},
			}, nil
		}
		return nil, nil
	})
	runner.Store = storePath
	runner.Now = func() time.Time {
		now = now.Add(time.Second)
		return now
	}

	out, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(out.Runs) != 1 || out.Runs[0].Result != "green" {
		t.Fatalf("Runs = %+v", out.Runs)
	}
	// 750 (unit) + 40 (lint stall) + 95 (lint retry) = 885
	if out.Runs[0].TotalCPUMS == nil || *out.Runs[0].TotalCPUMS != 885 {
		t.Fatalf("Run.TotalCPUMS = %v, want 885", out.Runs[0].TotalCPUMS)
	}

	dir, err := HeavyDirectory(context.Background(), root)
	if err != nil {
		t.Fatalf("HeavyDirectory: %v", err)
	}

	// Verify heavy.json
	rawHeavy, err := os.ReadFile(filepath.Join(dir, "heavy.json"))
	if err != nil {
		t.Fatalf("read heavy.json: %v", err)
	}
	var savedRun HeavyRun
	if err := json.Unmarshal(rawHeavy, &savedRun); err != nil {
		t.Fatalf("unmarshal heavy.json: %v", err)
	}
	if savedRun.TotalCPUMS == nil || *savedRun.TotalCPUMS != 885 {
		t.Fatalf("heavy.json total_cpu_ms = %v, want 885", savedRun.TotalCPUMS)
	}

	// Verify heavy.timing.jsonl
	rawTiming, err := os.ReadFile(filepath.Join(dir, HeavyTimingFile))
	if err != nil {
		t.Fatalf("read %s: %v", HeavyTimingFile, err)
	}
	lines := bytes.Split(bytes.TrimSpace(rawTiming), []byte("\n"))
	if len(lines) != 1 {
		t.Fatalf("heavy.timing.jsonl lines = %d, want 1", len(lines))
	}
	var obs HeavyTimingObservation
	if err := json.Unmarshal(lines[0], &obs); err != nil {
		t.Fatalf("unmarshal heavy.timing.jsonl: %v", err)
	}
	if obs.TipSHA != tip || obs.Result != "green" || obs.TotalCPUMS == nil || *obs.TotalCPUMS != 885 {
		t.Fatalf("obs = %+v", obs)
	}
	if obs.Checks["unit"].CPUTimeMS == nil || *obs.Checks["unit"].CPUTimeMS != 750 || obs.Checks["unit"].CPUSource != "kernel task-clock counter" {
		t.Fatalf("obs unit = %+v", obs.Checks["unit"])
	}
	if obs.Checks["lint"].CPUTimeMS == nil || *obs.Checks["lint"].CPUTimeMS != 135 || obs.Checks["lint"].CPUSource != "kernel task-clock counter" {
		t.Fatalf("obs lint = %+v", obs.Checks["lint"])
	}

	// Verify drain.heavy-progress events in store
	facts := readHeavyProgressFacts(t, storePath)
	var progressCPU []int64
	var endedTotal *int64
	for _, f := range facts {
		if f.Phase == "progress" && f.CPUTimeMS != nil {
			progressCPU = append(progressCPU, *f.CPUTimeMS)
		}
		if f.Phase == "ended" {
			endedTotal = f.TotalCPUMS
		}
	}
	if len(progressCPU) != 3 || progressCPU[0] != 750 || progressCPU[1] != 40 || progressCPU[2] != 95 {
		t.Fatalf("progress CPU events = %v, want [750 40 95]", progressCPU)
	}
	if endedTotal == nil || *endedTotal != 885 {
		t.Fatalf("ended total_cpu_ms = %v, want 885", endedTotal)
	}
}

func TestHeavyRunnerExcludesReusedAndOmitsUnmeasuredCPU(t *testing.T) {
	t.Parallel()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	tip := heavyCommit(t, root, "reuse-tip")
	storePath := initHeavyCPUStore(t)

	dir, err := HeavyDirectory(context.Background(), root)
	if err != nil {
		t.Fatalf("HeavyDirectory: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed heavy-progress.json with a passing check on tip so it is reused.
	if err := PublishHeavyJSON(dir, "heavy-progress.json", HeavyProgress{
		TipSHA: tip,
		Checks: map[string]HeavyCheck{
			"unit": {
				CheckID:    "unit",
				Result:     "pass",
				DurationMS: 500,
				CPUTimeMS:  900,
				CPUSource:  "cgroup v2 cpu.stat",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	runner := heavyFixture(t, root, func(ctx context.Context, _ string, _ string) ([]HeavyCheck, error) {
		unit, ok := ReuseHeavyCheck(ctx, "unit")
		if !ok {
			t.Fatal("expected unit to be reused")
		}
		return []HeavyCheck{
			unit,
			{
				CheckID:    "vet",
				Result:     "pass",
				DurationMS: 100,
				CPUTimeMS:  300,
				CPUSource:  "cgroup v2 cpu.stat",
			},
		}, nil
	})
	runner.Store = storePath
	out, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(out.Runs) != 1 || out.Runs[0].TotalCPUMS == nil || *out.Runs[0].TotalCPUMS != 300 {
		t.Fatalf("Run.TotalCPUMS = %v, want 300 (excluding reused unit)", out.Runs[0].TotalCPUMS)
	}

	facts := readHeavyProgressFacts(t, storePath)
	last := facts[len(facts)-1]
	if last.Phase != "ended" || last.TotalCPUMS == nil || *last.TotalCPUMS != 300 {
		t.Fatalf("ended fact = %+v, want total_cpu_ms=300", last)
	}

	// Unmeasured checks omit total_cpu_ms.
	tip2 := heavyCommit(t, root, "unmeasured-tip")
	storePath2 := initHeavyCPUStore(t)
	runner2 := heavyFixture(t, root, func(_ context.Context, _ string, _ string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "docs", Result: "pass", DurationMS: 50}}, nil
	})
	runner2.Store = storePath2
	out2, err := runner2.Run(context.Background())
	if err != nil {
		t.Fatalf("Run unmeasured: %v", err)
	}
	if len(out2.Runs) != 1 || out2.Runs[0].TipSHA != tip2 || out2.Runs[0].TotalCPUMS != nil {
		t.Fatalf("unmeasured Run.TotalCPUMS = %v, want nil", out2.Runs[0].TotalCPUMS)
	}
	facts2 := readHeavyProgressFacts(t, storePath2)
	last2 := facts2[len(facts2)-1]
	if last2.Phase != "ended" || last2.TotalCPUMS != nil {
		t.Fatalf("unmeasured ended fact = %+v, want nil total_cpu_ms", last2)
	}
}
