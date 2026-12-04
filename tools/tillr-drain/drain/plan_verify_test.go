package drain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanGuidanceBrief(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := &LaneStager{Root: root}
	spec := StageSpec{RunID: "run-a", Node: &WorkflowStage{ID: "plan", Seat: "plan", Access: "read_only"}}
	brief, err := s.workflowNodeBrief(spec, "brief", true, "")
	if err != nil || strings.Contains(brief, "Model-use guidance") {
		t.Fatalf("missing guidance: %q %v", brief, err)
	}
	if err := os.MkdirAll(filepath.Join(root, "config/tillr"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "config/tillr/plan-guidance.md"), "cheap models for mechanical work")
	brief, err = s.workflowNodeBrief(spec, "brief", true, "")
	if err != nil || !strings.Contains(brief, "cheap models for mechanical work") {
		t.Fatalf("guidance: %q %v", brief, err)
	}
	quickPath := filepath.Join(nodeOutputsDir(root, "run-a"), quickWayFile)
	if strings.Contains(brief, quickPath) || strings.Contains(brief, "do it now") || !strings.Contains(brief, "Read only: do not change files in the target or commit.") {
		t.Fatalf("read-only plan brief must not offer the quick way: %q", brief)
	}
	spec.Node.Seat = "scout"
	brief, err = s.workflowNodeBrief(spec, "brief", true, "")
	if err != nil || strings.Contains(brief, quickPath) || !strings.Contains(brief, "Read only: do not change files in the target or commit.") {
		t.Fatalf("non-plan read-only brief: %q %v", brief, err)
	}
	spec.Node.Seat = "build"
	brief, err = s.workflowNodeBrief(spec, "brief", true, "")
	if err != nil || strings.Contains(brief, "cheap models for mechanical work") {
		t.Fatalf("non-plan guidance: %q %v", brief, err)
	}
	_ = os.Remove(filepath.Join(root, "config/tillr/plan-guidance.md"))
}

func TestPlanBriefDocumentBlockItemAvoidsRequestOnlyEdits(t *testing.T) {
	t.Parallel()
	s := &LaneStager{Root: t.TempDir()}
	node := &WorkflowStage{ID: "plan", Seat: "plan", Access: "read_only"}
	brief, err := s.workflowNodeBrief(StageSpec{RunID: "run-a", Node: node, DocumentBlockItem: true}, "brief", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(brief, "On a filed request, if the request's words") {
		t.Fatalf("document-block brief invites a flaw call: %q", brief)
	}
	for _, want := range []string{"keeps its existing path", "Do not write", "request-only path edit"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("document-block brief missing %q: %q", want, brief)
		}
	}
	brief, err = s.workflowNodeBrief(StageSpec{RunID: "run-a", Node: node}, "brief", true, "")
	if err != nil || !strings.Contains(brief, "On a filed request, if the request's words") {
		t.Fatalf("filed-request brief lost the flaw call: %q %v", brief, err)
	}
}
