package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLoopRecordsPerLaneCPUByActivityCategory(t *testing.T) {
	gate := stub(t, "gate", "i=0; while [ $i -lt 500 ]; do i=$((i+1)); done\nexit 0\n")
	land := stub(t, "land",
		"run_id=''\nprev=''\nfor arg in \"$@\"; do\n  if [ \"$prev\" = --run-id ] || [ \"$prev\" = --run ]; then run_id=$arg; fi\n  prev=$arg\ndone\n"+
			"printf '{\"record_version\":1,\"kind\":\"land\",\"id\":\"1\",\"producer\":{\"system\":\"tillr\",\"utility\":\"tillr-land\",\"version\":\"test\"},\"created_at\":\"2026-12-03T00:00:00Z\",\"payload\":{\"result\":\"landed\",\"lock_observation\":{\"run_id\":\"%s\",\"events\":[{\"kind\":\"acquired\",\"at_ns\":1},{\"kind\":\"released\",\"at_ns\":2}]}}}\\n' \"$run_id\"\nexit 0\n")
	verdict := stub(t, "verdict", "exit 0\n")

	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store, itemRecord("item_cpu_1", "in-queue"))
	steps := f.steps(t, gate, land, verdict)
	loop := f.newLoop(t, 1, steps)

	ctx := context.Background()
	result, err := loop.Run(ctx)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.Landed != 1 {
		t.Fatalf("the loop landed %d candidate(s), want 1: %s", result.Landed, result.Detail)
	}

	const runID = "run-item_cpu_1-a1-n1"

	// 1. steps.jsonl carries cpu_time_ms, cpu_source, and category for each step.
	rawSteps, err := os.ReadFile(filepath.Join(drain.RunDir(f.root, runID), drain.StepsFile))
	if err != nil {
		t.Fatalf("read steps.jsonl: %v", err)
	}
	wantCategoryByStep := map[string]string{
		"run":        drain.CPUCategoryAgent,
		"gate":       drain.CPUCategoryPreGate,
		"land":       drain.CPUCategoryStagingGit,
		"verdict":    drain.CPUCategoryPreGate,
		"item-state": drain.CPUCategoryStagingGit,
	}
	seenSteps := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(rawSteps)), "\n") {
		if line == "" {
			continue
		}
		var span drain.StepSpan
		if err := json.Unmarshal([]byte(line), &span); err != nil {
			t.Fatalf("decode step span %q: %v", line, err)
		}
		seenSteps[span.Step] = true
		if span.CPUTimeMS == nil || *span.CPUTimeMS < 0 {
			t.Fatalf("step %s missing non-negative cpu_time_ms: %+v", span.Step, span)
		}
		if span.CPUSource != drain.CPUSourceProcessRusage {
			t.Fatalf("step %s cpu_source = %q, want %q", span.Step, span.CPUSource, drain.CPUSourceProcessRusage)
		}
		if wantCat := wantCategoryByStep[span.Step]; span.Category != wantCat {
			t.Fatalf("step %s category = %q, want %q", span.Step, span.Category, wantCat)
		}
	}
	for step := range wantCategoryByStep {
		if !seenSteps[step] {
			t.Fatalf("missing step %q in steps.jsonl; saw %+v", step, seenSteps)
		}
	}

	// 2. lane.cpu.jsonl trace artifact records per-step CPU facts for the run.
	rawTrace, err := os.ReadFile(filepath.Join(drain.RunDir(f.root, runID), drain.LaneCPUFile))
	if err != nil {
		t.Fatalf("read lane.cpu.jsonl: %v", err)
	}
	traceLines := strings.Split(strings.TrimSpace(string(rawTrace)), "\n")
	if len(traceLines) < 5 {
		t.Fatalf("expected at least 5 lines in lane.cpu.jsonl, got %d:\n%s", len(traceLines), string(rawTrace))
	}
	traceSteps := map[string]drain.LaneCPUFact{}
	for _, line := range traceLines {
		var fact drain.LaneCPUFact
		if err := json.Unmarshal([]byte(line), &fact); err != nil {
			t.Fatalf("decode lane.cpu.jsonl line %q: %v", line, err)
		}
		traceSteps[fact.Step] = fact
	}
	if traceSteps["run"].LaneID != "lane-1" || traceSteps["run"].Category != drain.CPUCategoryAgent {
		t.Fatalf("unexpected run fact in lane.cpu.jsonl: %+v", traceSteps["run"])
	}
	if traceSteps["gate"].LaneID != "lane-1" || traceSteps["gate"].Category != drain.CPUCategoryPreGate {
		t.Fatalf("unexpected gate fact in lane.cpu.jsonl: %+v", traceSteps["gate"])
	}
	if traceSteps["land"].LaneID != "lane-1" || traceSteps["land"].Category != drain.CPUCategoryStagingGit {
		t.Fatalf("unexpected land fact in lane.cpu.jsonl: %+v", traceSteps["land"])
	}

	// 3. telemetry.db contains drain.lane-cpu records and ReadLaneCPUSummary aggregates them.
	telemetryReader, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(f.store))
	if err != nil {
		t.Fatalf("open telemetry reader: %v", err)
	}
	telemetryCount, err := telemetryReader.Count(ctx, drain.LaneCPUKind)
	if closeErr := telemetryReader.Close(); err == nil {
		err = closeErr
	}
	if err != nil || telemetryCount == 0 {
		t.Fatalf("telemetry drain.lane-cpu rows = %d, err %v; want rows", telemetryCount, err)
	}

	rs, err := store.OpenRead(ctx, f.store)
	if err != nil {
		t.Fatalf("open read store: %v", err)
	}
	defer rs.Close()

	var summaries []drain.LaneCPUSummary
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		var stateEvents int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, drain.LaneCPUKind).Scan(&stateEvents); err != nil {
			return err
		}
		if stateEvents != 0 {
			t.Fatalf("state.db drain.lane-cpu rows = %d, want 0", stateEvents)
		}
		var rerr error
		summaries, rerr = drain.ReadLaneCPUSummary(r, time.Time{})
		return rerr
	}); err != nil {
		t.Fatalf("ReadLaneCPUSummary: %v", err)
	}
	var lane1 *drain.LaneCPUSummary
	for i := range summaries {
		if summaries[i].LaneID == "lane-1" {
			lane1 = &summaries[i]
			break
		}
	}
	if lane1 == nil {
		t.Fatalf("expected lane-1 in summaries, got %+v", summaries)
	}
	if lane1.TotalMS != lane1.AgentMS+lane1.BuildMS+lane1.PreGateMS+lane1.PostGateMS+lane1.StagingGitMS {
		t.Fatalf("lane-1 total_ms (%d) does not equal sum of categories: %+v", lane1.TotalMS, *lane1)
	}
}
