package drain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/competition"
	"github.com/mschulkind-oss/tillr-run/run"
)

func TestCheckNodeOutputsBundle(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runID := "run-bundle-1"
	bundleDir := filepath.Join(nodeOutputsDir(root, runID), "entry")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "entry.json"), []byte(`{"title":"T","summary":"S","entrypoint":"index.html"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "index.html"), []byte("<p>ok</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	want, err := competition.CheckBundle(bundleDir)
	if err != nil {
		t.Fatal(err)
	}

	d := Decision{
		Workflow: &Workflow{
			Stages: []WorkflowStage{
				{ID: "entrant", Outputs: map[string]string{"entry": "bundle"}},
			},
		},
		NodeIndex:  0,
		RunRequest: &run.Request{RunID: runID},
	}
	artifacts, err := checkNodeOutputs(root, d)
	if err != nil {
		t.Fatalf("checkNodeOutputs: %v", err)
	}
	if len(artifacts) != 1 || artifacts[0].Type != "bundle" || artifacts[0].SHA256 != want.SHA256 || artifacts[0].Location != bundleDir {
		t.Fatalf("artifacts = %+v, want sha=%s", artifacts, want.SHA256)
	}

	// Symlink inside bundle must be refused by checkNodeOutputs.
	if err := os.Symlink("index.html", filepath.Join(bundleDir, "link.html")); err != nil {
		t.Fatal(err)
	}
	if _, err := checkNodeOutputs(root, d); err == nil || !strings.Contains(err.Error(), "node-output-missing") {
		t.Fatalf("expected node-output-missing for symlink in bundle, got %v", err)
	}
}

func TestInputsFileWrittenWhenInputPathsPresent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := &LaneStager{Root: root}

	// Empty InputPaths writes no inputs.json.
	specNoInputs := StageSpec{
		RunID: "run-no-inputs",
		Node:  &WorkflowStage{ID: "rubric", Seat: "review", Access: "read_only"},
	}
	if _, err := s.workflowNodeBrief(specNoInputs, "brief", true, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(RunDir(root, specNoInputs.RunID), "inputs.json")); !os.IsNotExist(err) {
		t.Fatalf("inputs.json unexpectedly exists when InputPaths is empty: %v", err)
	}

	// Non-empty InputPaths writes deterministic JSON.
	specWithInputs := StageSpec{
		RunID: "run-with-inputs",
		Node:  &WorkflowStage{ID: "select", Kind: "command", Access: "read_only"},
		InputPaths: map[string][]NodeInput{
			"rubric":  {{Producer: "rubric", Path: "/tmp/rubric.json"}},
			"ratings": {{Producer: "judge-1", Path: "/tmp/ratings.json"}},
		},
	}
	if _, err := s.workflowNodeBrief(specWithInputs, "brief", true, ""); err != nil {
		t.Fatal(err)
	}
	inputsPath := filepath.Join(RunDir(root, specWithInputs.RunID), "inputs.json")
	raw1, err := os.ReadFile(inputsPath)
	if err != nil {
		t.Fatalf("reading inputs.json: %v", err)
	}
	var decoded map[string][]NodeInput
	if err := json.Unmarshal(raw1, &decoded); err != nil {
		t.Fatalf("unmarshaling inputs.json: %v", err)
	}
	if len(decoded["rubric"]) != 1 || decoded["rubric"][0].Producer != "rubric" || len(decoded["ratings"]) != 1 || decoded["ratings"][0].Path != "/tmp/ratings.json" {
		t.Fatalf("decoded = %+v", decoded)
	}

	// Re-staging produces byte-identical inputs.json.
	if _, err := s.workflowNodeBrief(specWithInputs, "brief", true, ""); err != nil {
		t.Fatal(err)
	}
	raw2, err := os.ReadFile(inputsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw1) != string(raw2) {
		t.Fatalf("inputs.json is not deterministic:\n%s\nvs\n%s", raw1, raw2)
	}
}
