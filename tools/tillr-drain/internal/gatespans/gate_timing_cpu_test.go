package gatespans

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRecordGateTimingPreservesCPUAndBudget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runID := "run-cpu-1"
	dir := drainmodel.RunDir(root, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(root, "timing.db")
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	verdict := `{
		"payload": {
			"checks": [
				{"check_id": "beta", "execution": "ran", "wall_ms": 250, "cpu_time_ms": 500, "cpu_source": "cgroup v2 cpu.stat", "budget_ms": 200, "over_budget_ms": 50},
				{"check_id": "alpha", "execution": "ran", "wall_ms": 120, "cpu_time_ms": 500, "cpu_source": "kernel task-clock counter", "budget_ms": 1000, "over_budget_ms": 0},
				{"check_id": "gamma", "execution": "ran", "wall_ms": 300, "cpu_time_ms": 100, "cpu_source": "process accounting", "budget_ms": 500, "over_budget_ms": 0},
				{"check_id": "docs", "execution": "reused", "wall_ms": 400, "cpu_time_ms": 0, "cpu_source": "kernel task-clock counter", "budget_ms": 100, "over_budget_ms": 0},
				{"check_id": "lint", "execution": "not-run", "cpu_time_ms": 0, "budget_ms": 100}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, GateFastVerdictFile), []byte(verdict), 0o644); err != nil {
		t.Fatal(err)
	}

	exitZero := 0
	RecordGateTiming(ctx, root, storePath, "item-cpu", runID, drainmodel.StepSpan{
		StartedAtMS:  1000,
		FinishedAtMS: 1500,
		ExitCode:     &exitZero,
	})

	raw, err := os.ReadFile(filepath.Join(dir, GateTimingFile))
	if err != nil {
		t.Fatal(err)
	}
	var obs struct {
		TotalCPUMS *int64                          `json:"total_cpu_ms"`
		Checks     map[string]GateCheckMeasurement `json:"checks"`
	}
	if err := json.Unmarshal(raw, &obs); err != nil {
		t.Fatal(err)
	}
	if obs.TotalCPUMS == nil || *obs.TotalCPUMS != 1100 {
		t.Fatalf("gate.timing.jsonl total_cpu_ms = %v, want 1100", obs.TotalCPUMS)
	}

	alpha := obs.Checks["alpha"]
	if alpha.Execution != GateExecutionRan || alpha.CPUTimeMS == nil || *alpha.CPUTimeMS != 500 ||
		alpha.CPUSource != "kernel task-clock counter" || alpha.BudgetMS == nil || *alpha.BudgetMS != 1000 ||
		alpha.OverBudgetMS == nil || *alpha.OverBudgetMS != 0 {
		t.Fatalf("alpha CPU/budget mismatch: %+v", alpha)
	}
	beta := obs.Checks["beta"]
	if beta.Execution != GateExecutionRan || beta.CPUTimeMS == nil || *beta.CPUTimeMS != 500 ||
		beta.CPUSource != "cgroup v2 cpu.stat" || beta.BudgetMS == nil || *beta.BudgetMS != 200 ||
		beta.OverBudgetMS == nil || *beta.OverBudgetMS != 50 {
		t.Fatalf("beta CPU/budget mismatch: %+v", beta)
	}
	docs := obs.Checks["docs"]
	if docs.Execution != GateExecutionReused || docs.WallMS == nil || *docs.WallMS != 400 ||
		docs.CPUTimeMS != nil || docs.CPUSource != "" || docs.BudgetMS != nil || docs.OverBudgetMS != nil {
		t.Fatalf("reused check altered or gained CPU/budget fields: %+v", docs)
	}
	lint := obs.Checks["lint"]
	if lint.Execution != GateExecutionNotRun || lint.CPUTimeMS != nil || lint.CPUSource != "" ||
		lint.BudgetMS != nil || lint.OverBudgetMS != nil {
		t.Fatalf("not-run check altered or gained CPU/budget fields: %+v", lint)
	}

	s2, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	sample, ok, err := s2.Latest(ctx, storelog.FastGateTimingKind)
	if err != nil || !ok {
		t.Fatalf("Latest = (%+v, %v, %v)", sample, ok, err)
	}
	var payload FastGateTimingPayload
	if err := json.Unmarshal(sample.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.TotalCPUMS == nil || *payload.TotalCPUMS != 1100 {
		t.Fatalf("want total_cpu_ms=1100, got %+v", payload.TotalCPUMS)
	}
	if payload.SlowestCPUCheck != "alpha" || payload.SlowestCPUMS == nil || *payload.SlowestCPUMS != 500 {
		t.Fatalf("want slowest_cpu_check=alpha (500ms) on tie, got %q (%v)", payload.SlowestCPUCheck, payload.SlowestCPUMS)
	}
	if payload.SlowestCheck != "gamma" || payload.SlowestCheckMS == nil || *payload.SlowestCheckMS != 300 {
		t.Fatalf("want slowest_check=gamma (300ms), got %q (%v)", payload.SlowestCheck, payload.SlowestCheckMS)
	}
}

func TestRecordGateTimingOmitsCPUWhenUnmeasured(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runID := "run-no-cpu"
	dir := drainmodel.RunDir(root, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(root, "timing.db")
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	verdict := `{"payload":{"checks":[{"check_id":"docs","execution":"ran","wall_ms":42}]}}`
	if err := os.WriteFile(filepath.Join(dir, GateFastVerdictFile), []byte(verdict), 0o644); err != nil {
		t.Fatal(err)
	}
	exitZero := 0
	RecordGateTiming(ctx, root, storePath, "item-no-cpu", runID, drainmodel.StepSpan{
		StartedAtMS:  1000,
		FinishedAtMS: 1100,
		ExitCode:     &exitZero,
	})

	s2, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	sample, ok, err := s2.Latest(ctx, storelog.FastGateTimingKind)
	if err != nil || !ok {
		t.Fatalf("Latest = (%+v, %v, %v)", sample, ok, err)
	}
	var payload FastGateTimingPayload
	if err := json.Unmarshal(sample.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.TotalCPUMS != nil || payload.SlowestCPUCheck != "" || payload.SlowestCPUMS != nil {
		t.Fatalf("expected nil/empty CPU fields when unmeasured, got %+v", payload)
	}
	rawTiming, err := os.ReadFile(filepath.Join(dir, GateTimingFile))
	if err != nil {
		t.Fatal(err)
	}
	var obs struct {
		TotalCPUMS *int64 `json:"total_cpu_ms"`
	}
	if err := json.Unmarshal(rawTiming, &obs); err != nil {
		t.Fatal(err)
	}
	if obs.TotalCPUMS != nil {
		t.Fatalf("expected nil total_cpu_ms in gate.timing.jsonl when unmeasured, got %v", *obs.TotalCPUMS)
	}
}

func TestMedianFastGateTimingReadsLegacyEventsWithoutKindIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DROP INDEX events_by_kind`); err != nil {
			return err
		}
		for i := range 19 {
			if _, err := tx.Exec(`INSERT INTO events (ts, kind, payload) VALUES (0, ?, json_object('wall_ms', ?))`, storelog.FastGateTimingKind, i*2); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	median, err := medianFastGateTiming(ctx, path, 38)
	if err != nil {
		t.Fatal(err)
	}
	if median == nil || *median != 19 {
		t.Fatalf("median = %v, want 19 ms", median)
	}
}
