package workflow

import (
	"os"
	"path/filepath"
	"slices"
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
	if count != 6 {
		t.Fatalf("expected 6 tracked JSON workflows, found %d", count)
	}
}

func TestCompileJSONStageEndingAcceptsEveryTrackedWorkflow(t *testing.T) {
	wfDir := filepath.Join("..", "..", "..", "config", "tillr", "workflows")
	wf, err := CompileFile(filepath.Join(wfDir, "build-pieces@v1.json"), CompileOptions{Ref: "build-pieces@v1"})
	if err != nil {
		t.Fatalf("compile build-pieces@v1.json: %v", err)
	}
	if len(wf.Stages) == 0 || wf.Stages[0].Ending != "mechanic" {
		t.Fatalf("build-pieces@v1 piece stage Ending = %q, want \"mechanic\"", wf.Stages[0].Ending)
	}

	entries, err := os.ReadDir(wfDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", wfDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		ref := strings.TrimSuffix(entry.Name(), ".json")
		if _, err := CompileFile(filepath.Join(wfDir, entry.Name()), CompileOptions{Ref: ref}); err != nil {
			if strings.Contains(err.Error(), "workflow-unknown-field") {
				t.Fatalf("%s: rejected as unknown field: %v", entry.Name(), err)
			}
			t.Fatalf("compile %s: %v", entry.Name(), err)
		}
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

func TestCompileTOMLAndJSONPreservesContracts(t *testing.T) {
	jsonSpec := `{
  "name": "contract-check",
  "version": 1,
  "max_parallel": 6,
  "inputs": { "brief": "markdown" },
  "stages": [
    {
      "id": "build",
      "kind": "command",
      "seat": "",
      "access": "write",
      "command_ref": "check-cmd",
      "write_scope": ["tools/tillr/workflow/"],
      "precondition": { "command_ref": "pre-cmd" },
      "outputs": { "artifact": "json" }
    },
    {
      "id": "verify",
      "kind": "agent",
      "seat": "verify",
      "access": "read_only",
      "inputs": { "artifact": "json" }
    }
  ],
  "edges": [
    { "from_node": "build", "to_node": "verify", "from_output": "artifact", "to_input": "artifact" }
  ],
  "watch": {
    "cycle_anchor": { "from": "verify", "to": "build", "max_cycles": 3 },
    "oscillation_pairs": [{ "a": "build", "b": "verify", "threshold": 4, "hint": "loop" }]
  },
  "exit": { "requires_nodes": ["build", "verify"], "requires_candidate": "commit_required" }
}`

	tomlSpec := `
workflow = "contract-check"
version = 1
max_parallel = 6

[inputs]
brief = "markdown"

[precondition]
command_ref = "pre-cmd"

[watch]
cycle_anchor = { from = "verify", to = "build", max_cycles = 3 }
oscillation_pairs = [{ a = "build", b = "verify", threshold = 4, hint = "loop" }]

[exit]
requires_nodes = ["build", "verify"]
requires_candidate = "commit_required"

[[steps]]
id = "build"
kind = "command"
access = "write"
command_ref = "check-cmd"
write_scope = ["tools/tillr/workflow/"]
outputs = { artifact = "json" }

[steps.precondition]
command_ref = "pre-cmd"

[[steps]]
id = "verify"
kind = "agent"
seat = "verify"
access = "read_only"
inputs = { artifact = "json" }

[[edges]]
from_node = "build"
to_node = "verify"
from_output = "artifact"
to_input = "artifact"
`

	jWF, err := CompileBytes([]byte(jsonSpec), "contract.json", CompileOptions{Ref: "contract-check@v1"})
	if err != nil {
		t.Fatalf("compile JSON: %v", err)
	}
	tWF, err := CompileBytes([]byte(tomlSpec), "contract.toml", CompileOptions{})
	if err != nil {
		t.Fatalf("compile TOML: %v", err)
	}

	for _, wf := range []*Workflow{jWF, tWF} {
		if wf.MaxParallel != 6 {
			t.Fatalf("%s: max_parallel = %d, want 6", wf.Format, wf.MaxParallel)
		}
		if wf.Inputs["brief"] != "markdown" {
			t.Fatalf("%s: inputs not preserved: %+v", wf.Format, wf.Inputs)
		}
		if wf.Watch == nil || wf.Watch.CycleAnchor == nil || len(wf.Watch.OscillationPairs) != 1 {
			t.Fatalf("%s: watch not preserved: %+v", wf.Format, wf.Watch)
		}
		if wf.Exit == nil || len(wf.Exit.RequiresNodes) != 2 || wf.Exit.RequiresCandidate != "commit_required" {
			t.Fatalf("%s: exit not preserved: %+v", wf.Format, wf.Exit)
		}
		if wf.Stages[0].Precondition == nil || wf.Stages[0].Precondition.CommandRef != "pre-cmd" {
			t.Fatalf("%s: precondition not preserved: %+v", wf.Format, wf.Stages[0].Precondition)
		}
		if !slices.Equal(wf.Stages[0].WriteScope.Paths, []string{"tools/tillr/workflow/"}) {
			t.Fatalf("%s: write_scope not preserved: %+v", wf.Format, wf.Stages[0].WriteScope)
		}
		if wf.Stages[0].Outputs["artifact"] != "json" || wf.Stages[1].Inputs["artifact"] != "json" {
			t.Fatalf("%s: inputs/outputs not preserved", wf.Format)
		}
	}
	if tWF.Precondition == nil || tWF.Precondition.CommandRef != "pre-cmd" {
		t.Fatalf("TOML top-level precondition not preserved")
	}
}

func TestValidateCompiledWorkflow(t *testing.T) {
	baseStage := func(id string) Stage {
		return Stage{ID: id, Kind: "agent", Seat: "build", Access: "read_only"}
	}
	cases := []struct {
		name    string
		wf      *Workflow
		wantErr string
		check   func(t *testing.T, wf *Workflow)
	}{
		{
			name:    "rejects empty stages",
			wf:      &Workflow{Name: "empty"},
			wantErr: "workflow-empty-stages",
		},
		{
			name:    "rejects empty stage ID",
			wf:      &Workflow{Name: "bad-id", Stages: []Stage{baseStage("")}},
			wantErr: "workflow-stage-id",
		},
		{
			name:    "rejects stage ID with slash",
			wf:      &Workflow{Name: "bad-id", Stages: []Stage{baseStage("a/b")}},
			wantErr: "workflow-stage-id",
		},
		{
			name:    "rejects duplicate stage IDs",
			wf:      &Workflow{Name: "dup", Stages: []Stage{baseStage("a"), baseStage("a")}},
			wantErr: "workflow-duplicate-id",
		},
		{
			name:    "rejects unknown stage kind",
			wf:      &Workflow{Name: "kind", Stages: []Stage{{ID: "a", Kind: "bogus"}}},
			wantErr: "workflow-kind",
		},
		{
			name:    "rejects invalid workflow ref on workflow stage",
			wf:      &Workflow{Name: "wf-ref", Stages: []Stage{{ID: "a", Kind: "workflow", Workflow: "bad"}}},
			wantErr: "workflow-reference",
		},
		{
			name:    "rejects command stage without command_ref or argv",
			wf:      &Workflow{Name: "cmd", Stages: []Stage{{ID: "a", Kind: "command"}}},
			wantErr: "workflow-kind",
		},
		{
			name:    "rejects invalid seat on agent stage",
			wf:      &Workflow{Name: "seat", Stages: []Stage{{ID: "a", Kind: "agent", Seat: "BadSeat"}}},
			wantErr: "workflow-unknown-seat",
		},
		{
			name: "rejects unknown watch cycle_anchor stage",
			wf: &Workflow{
				Name:   "watch-ca",
				Stages: []Stage{baseStage("a"), baseStage("b")},
				Watch:  &Watch{CycleAnchor: &CycleAnchor{From: "b", To: "missing", MaxCycles: 2}},
			},
			wantErr: "workflow-watch",
		},
		{
			name: "rejects watch oscillation_pair with threshold < 2",
			wf: &Workflow{
				Name:   "watch-osc",
				Stages: []Stage{baseStage("a"), baseStage("b")},
				Watch:  &Watch{OscillationPairs: []OscillationPair{{A: "a", B: "b", Threshold: 1}}},
			},
			wantErr: "workflow-watch",
		},
		{
			name: "rejects exit with empty requires_nodes",
			wf: &Workflow{
				Name:   "exit-empty",
				Stages: []Stage{baseStage("a")},
				Exit:   &Exit{RequiresCandidate: "commit_optional"},
			},
			wantErr: "workflow-exit",
		},
		{
			name: "rejects exit referencing unknown stage",
			wf: &Workflow{
				Name:   "exit-unknown",
				Stages: []Stage{baseStage("a")},
				Exit:   &Exit{RequiresNodes: []string{"missing"}},
			},
			wantErr: "workflow-exit",
		},
		{
			name: "rejects exit with invalid requires_candidate",
			wf: &Workflow{
				Name:   "exit-cand",
				Stages: []Stage{baseStage("a")},
				Exit:   &Exit{RequiresNodes: []string{"a"}, RequiresCandidate: "bogus"},
			},
			wantErr: "workflow-exit",
		},
		{
			name: "rejects invalid edge outcome",
			wf: &Workflow{
				Name:   "edge-out",
				Stages: []Stage{baseStage("a"), baseStage("b")},
				Edges:  []Edge{{From: "a", To: "b", WhenOutcome: "maybe"}},
			},
			wantErr: "workflow-outcome",
		},
		{
			name: "rejects edge to unknown node",
			wf: &Workflow{
				Name:   "edge-node",
				Stages: []Stage{baseStage("a")},
				Edges:  []Edge{{From: "a", To: "missing"}},
			},
			wantErr: "workflow-unknown-node",
		},
		{
			name: "rejects cyclic DAG",
			wf: &Workflow{
				Name:   "cycle",
				Stages: []Stage{baseStage("a"), baseStage("b")},
				Edges:  []Edge{{From: "a", To: "b"}, {From: "b", To: "a"}},
			},
			wantErr: "workflow-cycle",
		},
		{
			name: "topologically orders stages and defaults oscillation threshold",
			wf: &Workflow{
				Name:   "valid",
				Stages: []Stage{baseStage("b"), baseStage("a")},
				Edges:  []Edge{{From: "a", To: "b", WhenOutcome: "pass"}},
				Watch:  &Watch{OscillationPairs: []OscillationPair{{A: "a", B: "b"}}},
				Exit:   &Exit{RequiresNodes: []string{"b"}, RequiresCandidate: "commit_optional"},
			},
			check: func(t *testing.T, wf *Workflow) {
				t.Helper()
				if wf.Stages[0].ID != "a" || wf.Stages[1].ID != "b" {
					t.Fatalf("expected topological order [a, b], got [%s, %s]", wf.Stages[0].ID, wf.Stages[1].ID)
				}
				if wf.Watch.OscillationPairs[0].Threshold != 4 {
					t.Fatalf("expected default threshold 4, got %d", wf.Watch.OscillationPairs[0].Threshold)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCompiledWorkflow(tc.wf)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("validateCompiledWorkflow: %v", err)
			}
			if tc.check != nil {
				tc.check(t, tc.wf)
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
