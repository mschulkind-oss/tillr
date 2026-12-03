package drainmodel

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestStepCategoryMapping(t *testing.T) {
	cases := []struct {
		step string
		want string
	}{
		{"run", CPUCategoryAgent},
		{"agent", CPUCategoryAgent},
		{"build", CPUCategoryBuild},
		{"roll", CPUCategoryBuild},
		{"gate", CPUCategoryPreGate},
		{"replay", CPUCategoryPreGate},
		{"fixer-gate", CPUCategoryPreGate},
		{"verdict", CPUCategoryPreGate},
		{"rolling", CPUCategoryPostGate},
		{"heavy", CPUCategoryPostGate},
		{"land", CPUCategoryStagingGit},
		{"stage", CPUCategoryStagingGit},
		{"git", CPUCategoryStagingGit},
		{"rebase", CPUCategoryStagingGit},
		{"item-state", CPUCategoryStagingGit},
		{"unknown-step", ""},
	}
	for _, tc := range cases {
		if got := StepCategory(tc.step); got != tc.want {
			t.Errorf("StepCategory(%q) = %q, want %q", tc.step, got, tc.want)
		}
	}
}

func TestCmdCPUMSAndProcessStateCPUMS(t *testing.T) {
	if ms, src := CmdCPUMS(nil); ms != nil || src != "" {
		t.Fatalf("CmdCPUMS(nil) = (%v, %q), want (nil, \"\")", ms, src)
	}
	if ms, src := ProcessStateCPUMS(nil); ms != nil || src != "" {
		t.Fatalf("ProcessStateCPUMS(nil) = (%v, %q), want (nil, \"\")", ms, src)
	}
	unstarted := exec.Command("true")
	if ms, src := CmdCPUMS(unstarted); ms != nil || src != "" {
		t.Fatalf("CmdCPUMS(unstarted) = (%v, %q), want (nil, \"\")", ms, src)
	}

	cmd := exec.Command("sh", "-c", "i=0; while [ $i -lt 1000 ]; do i=$((i+1)); done")
	if err := cmd.Run(); err != nil {
		t.Fatalf("running helper shell command: %v", err)
	}
	ms, src := CmdCPUMS(cmd)
	if ms == nil || *ms < 0 || src != CPUSourceProcessRusage {
		t.Fatalf("CmdCPUMS(finished) = (%v, %q), want non-nil >=0 and %q", ms, src, CPUSourceProcessRusage)
	}
}

func TestRecordLaneCPUAndReadLaneCPUSummary(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "repo")
	storePath := filepath.Join(tmp, "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	s.Close()

	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	facts := []LaneCPUFact{
		{LaneID: "lane-1", RunID: "run-1", ItemID: "item-1", Category: CPUCategoryAgent, Step: "run", CPUTimeMS: 1200, CPUSource: CPUSourceProcessRusage, StartedAtMS: t0.UnixMilli(), FinishedAtMS: t0.Add(2 * time.Second).UnixMilli()},
		{LaneID: "lane-1", RunID: "run-1", ItemID: "item-1", Category: CPUCategoryPreGate, Step: "gate", CPUTimeMS: 450, CPUSource: CPUSourceProcessRusage, StartedAtMS: t0.Add(2 * time.Second).UnixMilli(), FinishedAtMS: t0.Add(3 * time.Second).UnixMilli()},
		{LaneID: "lane-1", RunID: "run-1", ItemID: "item-1", Category: CPUCategoryStagingGit, Step: "land", CPUTimeMS: 80, CPUSource: CPUSourceProcessRusage, StartedAtMS: t0.Add(3 * time.Second).UnixMilli(), FinishedAtMS: t0.Add(4 * time.Second).UnixMilli()},
		{LaneID: "lane-2", RunID: "run-2", ItemID: "item-2", Category: CPUCategoryAgent, Step: "run", CPUTimeMS: 300, CPUSource: CPUSourceProcessRusage, StartedAtMS: t0.Add(5 * time.Second).UnixMilli(), FinishedAtMS: t0.Add(6 * time.Second).UnixMilli()},
		{LaneID: "trunk", Category: CPUCategoryBuild, Step: "roll", CPUTimeMS: 900, CPUSource: CPUSourceProcessRusage, StartedAtMS: t0.Add(6 * time.Second).UnixMilli(), FinishedAtMS: t0.Add(8 * time.Second).UnixMilli()},
		{LaneID: "trunk", Category: CPUCategoryPostGate, Step: "heavy", CPUTimeMS: 2100, CPUSource: CPUSourceProcessRusage, StartedAtMS: t0.Add(8 * time.Second).UnixMilli(), FinishedAtMS: t0.Add(12 * time.Second).UnixMilli()},
		// Unmeasured or invalid category should be ignored.
		{LaneID: "lane-1", RunID: "run-1", Category: CPUCategoryAgent, Step: "run", CPUTimeMS: 999, CPUSource: ""},
		{LaneID: "lane-1", RunID: "run-1", Category: "invalid", Step: "unknown", CPUTimeMS: 999, CPUSource: CPUSourceProcessRusage},
	}
	for _, f := range facts {
		RecordLaneCPU(ctx, root, storePath, f)
	}

	// Verify trace artifact for run-1.
	traceBytes, err := os.ReadFile(filepath.Join(RunDir(root, "run-1"), LaneCPUFile))
	if err != nil {
		t.Fatalf("read lane.cpu.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(traceBytes)), "\n")
	if len(lines) != 3 {
		t.Fatalf("run-1 lane.cpu.jsonl lines = %d, want 3:\n%s", len(lines), string(traceBytes))
	}
	var first LaneCPUFact
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("unmarshal trace line: %v", err)
	}
	if first.WallMS != 2000 || first.CPUTimeMS != 1200 || first.Category != CPUCategoryAgent {
		t.Fatalf("unexpected first trace line: %+v", first)
	}

	// Verify store aggregation across all time.
	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("open read-only store: %v", err)
	}
	defer rs.Close()

	var summaries []LaneCPUSummary
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		summaries, rerr = ReadLaneCPUSummary(r, time.Time{})
		return rerr
	}); err != nil {
		t.Fatalf("ReadLaneCPUSummary: %v", err)
	}
	if len(summaries) != 3 {
		t.Fatalf("got %d lane summaries, want 3: %+v", len(summaries), summaries)
	}
	want := []LaneCPUSummary{
		{LaneID: "lane-1", AgentMS: 1200, PreGateMS: 450, StagingGitMS: 80, TotalMS: 1730},
		{LaneID: "lane-2", AgentMS: 300, TotalMS: 300},
		{LaneID: "trunk", BuildMS: 900, PostGateMS: 2100, TotalMS: 3000},
	}
	for i := range want {
		if summaries[i] != want[i] {
			t.Fatalf("summary[%d] = %+v, want %+v", i, summaries[i], want[i])
		}
	}

	// Verify window filtering (since t0 + 5s excludes lane-1 events).
	var windowed []LaneCPUSummary
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		windowed, rerr = ReadLaneCPUSummary(r, t0.Add(5*time.Second))
		return rerr
	}); err != nil {
		t.Fatalf("ReadLaneCPUSummary windowed: %v", err)
	}
	if len(windowed) != 2 || windowed[0].LaneID != "lane-2" || windowed[1].LaneID != "trunk" {
		t.Fatalf("unexpected windowed summaries: %+v", windowed)
	}
}

func TestLaneCPUAccumulator(t *testing.T) {
	ctx, acc := WithLaneCPUAccumulator(context.Background())
	if total, ok := acc.Total(); ok || total != 0 {
		t.Fatalf("empty accumulator = (%d, %v), want (0, false)", total, ok)
	}
	for range 2 {
		cmd := exec.Command("true")
		if err := cmd.Run(); err != nil {
			t.Fatalf("running true: %v", err)
		}
		AddLaneCPUToContext(ctx, cmd)
	}
	total, ok := acc.Total()
	if !ok || total < 0 {
		t.Fatalf("populated accumulator = (%d, %v), want (>=0, true)", total, ok)
	}
}
