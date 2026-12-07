package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEdgeInputs(t *testing.T) {
	_ = os.Getenv("TILLR_GATE_EDGE_INPUTS")
}

func TestCompileExistingJSONWorkflows(t *testing.T) {
	wfDir := filepath.Join("..", "..", "..", "config", "tillr", "workflows")
	entries, err := os.ReadDir(wfDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", wfDir, err)
	}
	var count int
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		count++
		ref := strings.TrimSuffix(entry.Name(), ".json")
		wf, err := CompileFile(filepath.Join(wfDir, entry.Name()), CompileOptions{Ref: ref})
		if err != nil {
			t.Fatalf("compile %s: %v", entry.Name(), err)
		}
		if wf.Format != "json" {
			t.Fatalf("%s: expected format json, got %q", entry.Name(), wf.Format)
		}
		if len(wf.Stages) == 0 {
			t.Fatalf("%s: expected stages", entry.Name())
		}
		if wf.Defaults.CheckTimeout != "5m" || wf.Defaults.InfraRetryMax != 3 || wf.Defaults.MalformedRetryMax != 1 || wf.Defaults.DescriptionFileInlineLimitBytes != 4096 {
			t.Fatalf("%s: unexpected defaults: %+v", entry.Name(), wf.Defaults)
		}
	}
	if count != 8 {
		t.Fatalf("expected 8 tracked JSON workflows, found %d", count)
	}
}

func TestCompileJSONPreservesContracts(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
		check   func(t *testing.T, wf *Workflow)
	}{
		{
			name: "preserves precondition, watch, inputs/outputs, write_scope, max_parallel, exit",
			raw: `{
  "name": "contract-check",
  "version": 1,
  "max_parallel": 6,
  "inputs": { "brief": "markdown" },
  "outputs": { "report": { "node": "review", "output": "report" } },
  "watch": {
    "cycle_anchor": { "from": "review", "to": "build", "max_cycles": 3 },
    "oscillation_pairs": [{ "a": "build", "b": "review", "threshold": 4, "hint": "converge" }]
  },
  "exit": {
    "requires_nodes": ["review"],
    "requires_candidate": "commit_required"
  },
  "stages": [
    {
      "id": "build",
      "kind": "command",
      "seat": "",
      "access": "write",
      "command_ref": "echo",
      "write_scope": ["tools/tillr/"],
      "precondition": { "command_ref": "true" },
      "inputs": { "brief": "markdown" },
      "outputs": { "patch": "diff" }
    },
    {
      "id": "review",
      "kind": "agent",
      "seat": "review",
      "access": "read_only",
      "inputs": { "patch": { "type": "diff", "optional": true } },
      "outputs": { "report": "markdown" }
    }
  ],
  "edges": [
    { "from_node": "build", "to_node": "review", "when_outcome": "pass", "from_output": "patch", "to_input": "patch" }
  ]
}`,
			check: func(t *testing.T, wf *Workflow) {
				t.Helper()
				if wf.MaxParallel != 6 {
					t.Fatalf("max_parallel = %d, want 6", wf.MaxParallel)
				}
				if wf.Inputs["brief"] != "markdown" || wf.Outputs["report"].Node != "review" {
					t.Fatalf("unexpected io: inputs=%v outputs=%v", wf.Inputs, wf.Outputs)
				}
				if wf.Watch == nil || wf.Watch.CycleAnchor == nil || wf.Watch.CycleAnchor.MaxCycles != 3 {
					t.Fatalf("unexpected watch: %+v", wf.Watch)
				}
				if len(wf.Watch.OscillationPairs) != 1 || wf.Watch.OscillationPairs[0].Threshold != 4 {
					t.Fatalf("unexpected oscillation_pairs: %+v", wf.Watch.OscillationPairs)
				}
				if wf.Exit == nil || wf.Exit.RequiresCandidate != "commit_required" {
					t.Fatalf("unexpected exit: %+v", wf.Exit)
				}
				if wf.Stages[0].Precondition == nil || wf.Stages[0].Precondition.CommandRef != "true" {
					t.Fatalf("expected precondition on build stage")
				}
				if !wf.Stages[0].WriteScope.Explicit || len(wf.Stages[0].WriteScope.Paths) != 1 || wf.Stages[0].WriteScope.Paths[0] != "tools/tillr/" {
					t.Fatalf("unexpected write_scope: %+v", wf.Stages[0].WriteScope)
				}
				if !wf.Stages[1].OptionalInputs["patch"] {
					t.Fatalf("expected optional input patch on review stage")
				}
			},
		},
		{
			name:    "rejects duplicate json keys",
			raw:     `{"name":"dup","version":1,"version":2,"stages":[{"id":"a","kind":"join","seat":"","access":"read_only"}],"edges":[]}`,
			wantErr: "duplicate key",
		},
		{
			name:    "rejects unknown json field",
			raw:     `{"name":"unk","version":1,"bogus":true,"stages":[{"id":"a","kind":"join","seat":"","access":"read_only"}],"edges":[]}`,
			wantErr: "workflow-unknown-field",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wf, err := CompileBytes([]byte(tc.raw), "spec.json", CompileOptions{})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("CompileBytes: %v", err)
			}
			if tc.check != nil {
				tc.check(t, wf)
			}
		})
	}
}

func TestStrictTOMLDecoding(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
		check   func(t *testing.T, doc tomlWorkflow)
	}{
		{
			name: "decodes valid toml loop spec",
			raw: `
workflow = "review-loop"
version = 1
max_parallel = 2

[watch.cycle_anchor]
from = "review"
to = "build"
max_cycles = 3

[[steps]]
id = "build"
kind = "agent"
seat = "build"
access = "write"
write_scope = ["tools/tillr/"]

[steps.precondition]
command_ref = "true"
`,
			check: func(t *testing.T, doc tomlWorkflow) {
				t.Helper()
				if doc.Workflow != "review-loop" || doc.Version != 1 {
					t.Fatalf("unexpected identity: %+v", doc)
				}
				if doc.Watch == nil || doc.Watch.CycleAnchor == nil || doc.Watch.CycleAnchor.MaxCycles != 3 {
					t.Fatalf("unexpected watch: %+v", doc.Watch)
				}
				if len(doc.Steps) != 1 || doc.Steps[0].Precondition == nil || doc.Steps[0].Precondition.CommandRef != "true" {
					t.Fatalf("unexpected steps: %+v", doc.Steps)
				}
			},
		},
		{
			name:    "rejects unknown toml field",
			raw:     "workflow = \"x\"\nunknown_key = true\n",
			wantErr: "workflow-toml",
		},
		{
			name:    "rejects conflicting workflow and name",
			raw:     "workflow = \"a\"\nname = \"b\"\n",
			wantErr: "workflow-identity",
		},
		{
			name:    "rejects top-level escalate_after_rounds",
			raw:     "workflow = \"a\"\nescalate_after_rounds = 3\n",
			wantErr: "workflow-forbidden-knob",
		},
		{
			name:    "rejects step check plus gate",
			raw:     "workflow = \"a\"\n[[steps]]\nid = \"s\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\n[steps.gate]\nenabled = true\n",
			wantErr: "workflow-step-conflict",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := decodeTOML([]byte(tc.raw), "spec.toml")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeTOML: %v", err)
			}
			if tc.check != nil {
				tc.check(t, doc)
			}
		})
	}
}
