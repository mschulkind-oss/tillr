package workflow

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/testinputs"
)

// The repository's shipped workflows, relative to this package directory.
const shippedWorkflowsGlob = "../../../config/tillr/workflows/*.json"

func TestEndingEveryShippedWorkflowNodeDeclaresContract(t *testing.T) {
	paths, err := filepath.Glob(shippedWorkflowsGlob)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no workflows matched %s", shippedWorkflowsGlob)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrPermission) && os.Getenv(testinputs.LandlockPolicyEnv) != "" {
			// The gate's Landlock sandbox does not grant reads of config/ to this package;
			// the unsandboxed suite still sweeps the shipped workflows.
			t.Skipf("shipped workflows unreadable under the Landlock sandbox: %v", err)
		}
		if err != nil {
			t.Fatal(err)
		}
		w, err := DecodeWorkflow(raw, strings.TrimSuffix(filepath.Base(path), ".json"))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for i := range w.Stages {
			stage := &w.Stages[i]
			if stage.Kind != "agent" {
				continue
			}
			contract, err := EndingContractFor(stage)
			if err != nil {
				t.Errorf("%s: node %q: %v", filepath.Base(path), stage.ID, err)
				continue
			}
			if !slices.Contains(EndingKinds, contract.Kind) {
				t.Errorf("%s: node %q: resolved unknown kind %q", filepath.Base(path), stage.ID, contract.Kind)
			}
		}
	}
}

func TestEndingRejectsUnknownAndMissingKind(t *testing.T) {
	for _, raw := range []string{"", "Land", "finish", "bogus"} {
		if _, err := ParseEndingKind(raw); err == nil {
			t.Errorf("ParseEndingKind(%q) accepted an invalid kind", raw)
		}
	}
	missing := &WorkflowStage{ID: "work", Kind: "agent", Seat: "build", Access: "write"}
	if _, err := EndingContractFor(missing); err == nil {
		t.Error("EndingContractFor accepted a stage with no declared ending")
	}
	unknown := &WorkflowStage{ID: "work", Kind: "agent", Seat: "build", Access: "write", Ending: "bogus"}
	if _, err := EndingContractFor(unknown); err == nil {
		t.Error("EndingContractFor accepted an unknown ending kind")
	}
}

func TestEndingDecodeRefusesUnknownDeclaredEnding(t *testing.T) {
	raw := []byte(`{"name":"bad-ending","version":1,"edges":[],"stages":[{"id":"work","kind":"agent","seat":"build","access":"write","ending":"finish"}]}`)
	if _, err := DecodeWorkflow(raw, "bad-ending@v1"); err == nil {
		t.Error("DecodeWorkflow accepted a stage with an unknown declared ending")
	}
}

func TestEndingRequiredToolsPerKind(t *testing.T) {
	want := map[EndingKind][]string{
		EndingLand:           {"land", "obstacle"},
		EndingVerdict:        {"verdict", "obstacle"},
		EndingPlan:           {"finish_node", "obstacle"},
		EndingConflictAnswer: {"finish_node", "obstacle"},
		EndingMechanic:       {"finish_node", "obstacle"},
		EndingReport:         {"finish_node", "obstacle"},
	}
	for _, kind := range EndingKinds {
		got, err := kind.RequiredTools()
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if !slices.Equal(got, want[kind]) {
			t.Errorf("%s: required tools %v, want %v", kind, got, want[kind])
		}
	}
	if len(want) != len(EndingKinds) {
		t.Fatalf("test table covers %d kinds, EndingKinds has %d", len(want), len(EndingKinds))
	}
}
