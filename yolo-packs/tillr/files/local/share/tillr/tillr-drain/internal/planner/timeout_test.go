package planner_test

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
)

func TestResolveStageTimeoutMS(t *testing.T) {
	t.Parallel()

	buildStage := workflow.WorkflowStage{ID: "work", Seat: "build"}
	designStage := workflow.WorkflowStage{ID: "answer", Seat: "design"}
	scoutStage := workflow.WorkflowStage{ID: "scout", Seat: "scout"}
	explicitStage := workflow.WorkflowStage{ID: "work", Seat: "build", TimeoutMS: 120000}
	explicitEvalStage := workflow.WorkflowStage{ID: "check", Seat: "review", TimeoutMS: 1200000}

	if got := planner.ResolveStageTimeoutMS(explicitStage, 300000, planner.DefaultNodeTimeoutMS); got != 120000 {
		t.Fatalf("explicit stage timeout = %d, want 120000", got)
	}
	if got := planner.ResolveStageTimeoutMS(explicitEvalStage, 4800000, planner.DefaultNodeTimeoutMS); got != 1200000 {
		t.Fatalf("explicit eval stage timeout = %d, want 1200000", got)
	}
	if got := planner.ResolveStageTimeoutMS(buildStage, 300000, planner.DefaultNodeTimeoutMS); got != 300000 {
		t.Fatalf("explicit policy timeout = %d, want 300000", got)
	}
	if got := planner.ResolveStageTimeoutMS(buildStage, 0, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("build default timeout = %d, want %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(designStage, 0, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("design default timeout = %d, want %d", got, planner.DefaultNodeTimeoutMS)
	}
	for _, seat := range []string{"verify", "review", "docs", "plan"} {
		evalStage := workflow.WorkflowStage{ID: seat, Seat: seat}
		if got := planner.ResolveStageTimeoutMS(evalStage, 0, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
			t.Fatalf("%s default timeout = %d, want %d", seat, got, planner.DefaultNodeTimeoutMS)
		}
		if got := planner.ResolveStageTimeoutMS(evalStage, 4800000, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
			t.Fatalf("%s 80m policy timeout = %d, want tightened ceiling %d", seat, got, planner.DefaultNodeTimeoutMS)
		}
		if got := planner.ResolveStageTimeoutMS(evalStage, 300000, planner.DefaultNodeTimeoutMS); got != 300000 {
			t.Fatalf("%s stricter 5m policy timeout = %d, want 300000", seat, got)
		}
		if got := planner.ResolveStageTimeoutMS(evalStage, 0, 0); got != planner.DefaultNodeTimeoutMS {
			t.Fatalf("%s defaultNodeTimeoutMS=0 timeout = %d, want finite fallback %d", seat, got, planner.DefaultNodeTimeoutMS)
		}
	}
	if got := planner.ResolveStageTimeoutMS(scoutStage, 0, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("scout default timeout = %d, want %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(buildStage, 0, 0); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("build defaultNodeTimeoutMS=0 timeout = %d, want finite fallback %d", got, planner.DefaultNodeTimeoutMS)
	}
}

func TestResolveStageMaxTurns(t *testing.T) {
	t.Parallel()

	classifyStage := workflow.WorkflowStage{ID: "classify", Seat: "classify"}
	buildStage := workflow.WorkflowStage{ID: "work", Seat: "build"}
	planStage := workflow.WorkflowStage{ID: "plan", Seat: "plan"}

	if planner.DefaultClassifyMaxTurns != 45 {
		t.Fatalf("DefaultClassifyMaxTurns = %d, want 45", planner.DefaultClassifyMaxTurns)
	}
	if got := planner.ResolveStageMaxTurns(classifyStage, 0); got != 45 {
		t.Fatalf("classify unbounded max turns = %d, want 45", got)
	}
	if got := planner.ResolveStageMaxTurns(classifyStage, 100); got != 45 {
		t.Fatalf("classify 100 max turns = %d, want capped 45", got)
	}
	if got := planner.ResolveStageMaxTurns(classifyStage, 30); got != 30 {
		t.Fatalf("classify stricter 30 max turns = %d, want 30", got)
	}
	if got := planner.ResolveStageMaxTurns(classifyStage, 12); got != 12 {
		t.Fatalf("classify stricter 12 max turns = %d, want 12", got)
	}
	if got := planner.ResolveStageMaxTurns(buildStage, 0); got != 0 {
		t.Fatalf("build unbounded max turns = %d, want 0", got)
	}
	if got := planner.ResolveStageMaxTurns(planStage, 50); got != 50 {
		t.Fatalf("plan 50 max turns = %d, want 50", got)
	}
}

func TestResolveStageTimeoutMSClassifyFiniteDefault(t *testing.T) {
	t.Parallel()

	classifyStage := workflow.WorkflowStage{ID: "classify", Seat: "classify"}
	explicitClassifyStage := workflow.WorkflowStage{ID: "classify", Seat: "classify", TimeoutMS: 180000}

	if planner.DefaultClassifyTimeoutMS != 15*60*1000 {
		t.Fatalf("DefaultClassifyTimeoutMS = %d, want 900000", planner.DefaultClassifyTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(explicitClassifyStage, 300000, planner.DefaultNodeTimeoutMS); got != 180000 {
		t.Fatalf("explicit classify stage timeout = %d, want 180000", got)
	}
	if got := planner.ResolveStageTimeoutMS(classifyStage, 0, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("classify default timeout = %d, want %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(classifyStage, 0, 0); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("classify timeout with defaultNodeTimeoutMS=0 = %d, want finite fallback %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(classifyStage, 4800000, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("classify 80m policy timeout = %d, want tightened ceiling %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(classifyStage, 300000, planner.DefaultNodeTimeoutMS); got != 300000 {
		t.Fatalf("classify stricter 5m policy timeout = %d, want 300000", got)
	}
	if got := planner.ResolveStageTimeoutMS(classifyStage, 0, 420000); got != 420000 {
		t.Fatalf("classify custom 7m defaultNodeTimeoutMS = %d, want 420000", got)
	}
}

func TestStampDecisionRequestClassifyFiniteTimeout(t *testing.T) {
	t.Parallel()

	wf := &workflow.Workflow{
		Name:    "single-worker",
		Version: 1,
		Stages: []workflow.WorkflowStage{
			{ID: "classify", Kind: "agent", Access: "read_only", Seat: "classify"},
			{ID: "work", Kind: "agent", Access: "write", Seat: "build"},
		},
	}
	req := &run.Request{RunID: "run-classify-1", Backend: "pi", Command: []string{"bin/pi"}}
	planner.StampDecisionRequest(planner.Decision{Workflow: wf, NodeIndex: 0, Seat: "classify"}, req)
	if req.TimeoutMS != planner.DefaultClassifyTimeoutMS {
		t.Fatalf("workflow classify TimeoutMS = %d, want %d", req.TimeoutMS, planner.DefaultClassifyTimeoutMS)
	}

	nonWFReq := &run.Request{RunID: "run-classify-2", Backend: "pi", Command: []string{"bin/pi"}}
	planner.StampDecisionRequest(planner.Decision{Seat: "classify"}, nonWFReq)
	if nonWFReq.TimeoutMS != planner.DefaultClassifyTimeoutMS {
		t.Fatalf("non-workflow classify TimeoutMS = %d, want %d", nonWFReq.TimeoutMS, planner.DefaultClassifyTimeoutMS)
	}

	presetReq := &run.Request{RunID: "run-classify-3", Backend: "pi", Command: []string{"bin/pi"}, TimeoutMS: 300000}
	planner.StampDecisionRequest(planner.Decision{Workflow: wf, NodeIndex: 0, Seat: "classify"}, presetReq)
	if presetReq.TimeoutMS != 300000 {
		t.Fatalf("preset classify TimeoutMS = %d, want preserved 300000", presetReq.TimeoutMS)
	}
}

func TestResolveStageTimeoutMSScoutFiniteDefault(t *testing.T) {
	t.Parallel()

	scoutStage := workflow.WorkflowStage{ID: "scout", Seat: "scout"}
	explicitScoutStage := workflow.WorkflowStage{ID: "scout", Seat: "scout", TimeoutMS: 180000}

	if got := planner.ResolveStageTimeoutMS(explicitScoutStage, 300000, planner.DefaultNodeTimeoutMS); got != 180000 {
		t.Fatalf("explicit scout stage timeout = %d, want 180000", got)
	}
	if got := planner.ResolveStageTimeoutMS(scoutStage, 0, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("scout default timeout = %d, want %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(scoutStage, 0, 0); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("scout timeout with defaultNodeTimeoutMS=0 = %d, want finite fallback %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(scoutStage, 4800000, planner.DefaultNodeTimeoutMS); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("scout 80m policy timeout = %d, want tightened ceiling %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(scoutStage, 4800000, 0); got != planner.DefaultNodeTimeoutMS {
		t.Fatalf("scout 80m policy timeout with defaultNodeTimeoutMS=0 = %d, want tightened ceiling %d", got, planner.DefaultNodeTimeoutMS)
	}
	if got := planner.ResolveStageTimeoutMS(scoutStage, 300000, planner.DefaultNodeTimeoutMS); got != 300000 {
		t.Fatalf("scout stricter 5m policy timeout = %d, want 300000", got)
	}
	if got := planner.ResolveStageTimeoutMS(scoutStage, 300000, 0); got != 300000 {
		t.Fatalf("scout stricter 5m policy timeout with defaultNodeTimeoutMS=0 = %d, want 300000", got)
	}
	if got := planner.ResolveStageTimeoutMS(scoutStage, 0, 420000); got != 420000 {
		t.Fatalf("scout custom 7m defaultNodeTimeoutMS = %d, want 420000", got)
	}
}

func TestResolveStageTimeoutMSNeverZeroForAnySeat(t *testing.T) {
	t.Parallel()

	seats := []string{"classify", "scout", "build", "design", "verify", "review", "docs", "plan", "custom", ""}
	combos := []struct {
		name                 string
		stageTimeoutMS       int
		currentTimeoutMS     int
		defaultNodeTimeoutMS int
	}{
		{name: "all zero", stageTimeoutMS: 0, currentTimeoutMS: 0, defaultNodeTimeoutMS: 0},
		{name: "negative defaults", stageTimeoutMS: 0, currentTimeoutMS: -1, defaultNodeTimeoutMS: -1},
		{name: "default 15m only", stageTimeoutMS: 0, currentTimeoutMS: 0, defaultNodeTimeoutMS: planner.DefaultNodeTimeoutMS},
		{name: "custom default 7m", stageTimeoutMS: 0, currentTimeoutMS: 0, defaultNodeTimeoutMS: 420000},
		{name: "stricter policy 5m", stageTimeoutMS: 0, currentTimeoutMS: 300000, defaultNodeTimeoutMS: 0},
		{name: "longer policy 80m", stageTimeoutMS: 0, currentTimeoutMS: 4800000, defaultNodeTimeoutMS: 0},
		{name: "explicit stage 2m", stageTimeoutMS: 120000, currentTimeoutMS: 0, defaultNodeTimeoutMS: 0},
	}

	for _, seat := range seats {
		for _, tc := range combos {
			stage := workflow.WorkflowStage{ID: "node-" + seat, Seat: seat, TimeoutMS: tc.stageTimeoutMS}
			got := planner.ResolveStageTimeoutMS(stage, tc.currentTimeoutMS, tc.defaultNodeTimeoutMS)
			if got <= 0 {
				t.Fatalf("seat=%q (%s): ResolveStageTimeoutMS = %d, want strictly positive (> 0)", seat, tc.name, got)
			}
		}
	}
}

func TestStampDecisionRequestFiniteTimeoutAllSeats(t *testing.T) {
	t.Parallel()

	seats := []string{"classify", "scout", "build", "design", "verify", "review", "docs", "plan", "custom"}
	for _, seat := range seats {
		wf := &workflow.Workflow{
			Name:    "single-" + seat,
			Version: 1,
			Stages: []workflow.WorkflowStage{
				{ID: seat, Kind: "agent", Access: "read_only", Seat: seat},
			},
		}
		req := &run.Request{RunID: "run-wf-" + seat, Backend: "pi", Command: []string{"bin/pi"}}
		planner.StampDecisionRequest(planner.Decision{Workflow: wf, NodeIndex: 0, Seat: seat}, req)
		if req.TimeoutMS != planner.DefaultNodeTimeoutMS {
			t.Fatalf("workflow seat=%q TimeoutMS = %d, want %d", seat, req.TimeoutMS, planner.DefaultNodeTimeoutMS)
		}

		nonWFReq := &run.Request{RunID: "run-nowf-" + seat, Backend: "pi", Command: []string{"bin/pi"}}
		planner.StampDecisionRequest(planner.Decision{Seat: seat}, nonWFReq)
		if nonWFReq.TimeoutMS != planner.DefaultNodeTimeoutMS {
			t.Fatalf("non-workflow seat=%q TimeoutMS = %d, want %d", seat, nonWFReq.TimeoutMS, planner.DefaultNodeTimeoutMS)
		}

		presetReq := &run.Request{RunID: "run-preset-" + seat, Backend: "pi", Command: []string{"bin/pi"}, TimeoutMS: 300000}
		planner.StampDecisionRequest(planner.Decision{Workflow: wf, NodeIndex: 0, Seat: seat}, presetReq)
		if presetReq.TimeoutMS != 300000 {
			t.Fatalf("preset seat=%q TimeoutMS = %d, want preserved 300000", seat, presetReq.TimeoutMS)
		}
	}
}
