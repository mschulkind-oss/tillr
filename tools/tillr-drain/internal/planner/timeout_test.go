package planner_test

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/workflow"
)

func TestResolveStageTimeoutMS(t *testing.T) {
	t.Parallel()

	buildStage := workflow.WorkflowStage{ID: "work", Seat: "build"}
	designStage := workflow.WorkflowStage{ID: "answer", Seat: "design"}
	reviewStage := workflow.WorkflowStage{ID: "check", Seat: "review"}
	explicitStage := workflow.WorkflowStage{ID: "work", Seat: "build", TimeoutMS: 120000}

	if got := planner.ResolveStageTimeoutMS(explicitStage, 300000, planner.DefaultNodeTimeoutMS); got != 120000 {
		t.Fatalf("explicit stage timeout = %d, want 120000", got)
	}
	if got := planner.ResolveStageTimeoutMS(buildStage, 300000, planner.DefaultNodeTimeoutMS); got != 300000 {
		t.Fatalf("explicit policy timeout = %d, want 300000", got)
	}
	if got := planner.ResolveStageTimeoutMS(buildStage, 0, planner.DefaultNodeTimeoutMS); got != 900000 {
		t.Fatalf("build default timeout = %d, want 900000", got)
	}
	if got := planner.ResolveStageTimeoutMS(designStage, 0, planner.DefaultNodeTimeoutMS); got != 900000 {
		t.Fatalf("design default timeout = %d, want 900000", got)
	}
	if got := planner.ResolveStageTimeoutMS(reviewStage, 0, planner.DefaultNodeTimeoutMS); got != 0 {
		t.Fatalf("review default timeout = %d, want 0", got)
	}
	if got := planner.ResolveStageTimeoutMS(buildStage, 0, 0); got != 0 {
		t.Fatalf("disabled default timeout = %d, want 0", got)
	}
}
