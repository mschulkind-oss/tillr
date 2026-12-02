package workflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const workflowFixture = `{"name":"scout-then-build","version":1,"stages":[{"id":"scout","kind":"agent","seat":"scout","access":"read_only"},{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[{"from_node":"scout","to_node":"work"}]}`

func TestWorkflowLoaderRules(t *testing.T) {
	for _, tc := range []struct {
		rule string
		edit func(map[string]any)
	}{
		{"workflow-unknown-field", func(d map[string]any) { d["timer"] = 1 }},
		{"workflow-unknown-field", func(d map[string]any) { d["stages"].([]any)[0].(map[string]any)["wall"] = 1 }},
		{"workflow-unknown-field", func(d map[string]any) { d["edges"].([]any)[0].(map[string]any)["condition"] = "true" }},
		{"workflow-edges", func(d map[string]any) { delete(d, "edges") }},
		{"workflow-edges", func(d map[string]any) { d["edges"] = nil }},
		{"workflow-empty-stages", func(d map[string]any) { d["stages"] = []any{} }},
		{"workflow-duplicate-id", func(d map[string]any) { s := d["stages"].([]any); s[1].(map[string]any)["id"] = "scout" }},
		{"workflow-unknown-node", func(d map[string]any) { d["edges"].([]any)[0].(map[string]any)["to_node"] = "absent" }},
		{"workflow-cycle", func(d map[string]any) {
			d["edges"] = append(d["edges"].([]any), map[string]any{"from_node": "work", "to_node": "scout"})
		}},
		{"workflow-unknown-seat", func(d map[string]any) { d["stages"].([]any)[0].(map[string]any)["seat"] = "Absent" }},
		{"workflow-kind", func(d map[string]any) { d["stages"].([]any)[0].(map[string]any)["kind"] = "command" }},
		{"workflow-access", func(d map[string]any) { d["stages"].([]any)[0].(map[string]any)["access"] = "anything" }},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			var d map[string]any
			json.Unmarshal([]byte(workflowFixture), &d)
			tc.edit(d)
			raw, _ := json.Marshal(d)
			_, err := DecodeWorkflow(raw, "scout-then-build@v1")
			if err == nil || !strings.Contains(err.Error(), tc.rule) {
				t.Fatalf("got %v", err)
			}
		})
	}
	w, err := DecodeWorkflow([]byte(workflowFixture), "scout-then-build@v1")
	if err != nil || len(w.Stages) != 2 || w.Stages[0].ID != "scout" {
		t.Fatalf("%+v %v", w, err)
	}
}

func TestWorkflowSkippablePreconditionAndOptionalInputs(t *testing.T) {
	// 1. Valid skippable command, precondition, when_outcome="skip", and optional input.
	valid := `{
		"name": "skippable",
		"version": 1,
		"stages": [
			{"id": "probe", "kind": "command", "command_ref": "probe", "access": "read_only", "skippable": true, "outputs": {"info": "json"}},
			{"id": "work", "kind": "agent", "seat": "build", "access": "write", "precondition": {"command_ref": "check-pre", "flags": {"--mode": "fast"}}, "outputs": {"notes": "markdown"}},
			{"id": "on-skip", "kind": "agent", "seat": "scout", "access": "read_only"},
			{"id": "join", "kind": "agent", "seat": "verify", "access": "read_only", "inputs": {"info": {"type": "json", "optional": true}, "notes": {"type": "markdown", "optional": true}}}
		],
		"edges": [
			{"from_node": "probe", "to_node": "work", "when_outcome": "pass"},
			{"from_node": "probe", "to_node": "on-skip", "when_outcome": "skip"},
			{"from_node": "probe", "to_node": "join", "from_output": "info", "to_input": "info"},
			{"from_node": "work", "to_node": "join", "from_output": "notes", "to_input": "notes"}
		],
		"exit": {"requires_nodes": ["probe", "work", "join"], "requires_candidate": "commit_optional"}
	}`
	w, err := DecodeWorkflow([]byte(valid), "skippable@v1")
	if err != nil {
		t.Fatalf("DecodeWorkflow valid failed: %v", err)
	}
	if !w.Stages[0].Skippable || w.Stages[1].Precondition == nil || w.Stages[1].Precondition.CommandRef != "check-pre" {
		t.Fatalf("decoded skippable/precondition mismatch: %+v", w.Stages)
	}
	if !IsStageSkippable(w, "probe") || !IsStageSkippable(w, "work") || !IsStageSkippable(w, "on-skip") || IsStageSkippable(w, "join") {
		t.Fatalf("IsStageSkippable mismatch: probe=%v work=%v on-skip=%v join=%v",
			IsStageSkippable(w, "probe"), IsStageSkippable(w, "work"), IsStageSkippable(w, "on-skip"), IsStageSkippable(w, "join"))
	}
	if !WorkflowDone(w, map[string]string{"probe": "skipped", "work": "skipped", "join": "passed"}) {
		t.Fatal("WorkflowDone should accept skipped on statically skippable required stages")
	}
	if WorkflowDone(w, map[string]string{"probe": "passed", "work": "failed", "join": "passed"}) {
		t.Fatal("WorkflowDone should reject failed on required skippable stage")
	}
	if WorkflowDone(w, map[string]string{"probe": "passed", "work": "passed", "join": "skipped"}) {
		t.Fatal("WorkflowDone should reject skipped on non-skippable required stage")
	}

	// Round-trip MarshalJSON / UnmarshalJSON preserves OptionalInputs.
	encoded, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	w2, err := DecodeWorkflow(encoded, "skippable@v1")
	if err != nil {
		t.Fatalf("round-trip DecodeWorkflow failed: %v", err)
	}
	if !w2.Stages[3].OptionalInputs["info"] || !w2.Stages[3].OptionalInputs["notes"] {
		t.Fatalf("OptionalInputs lost on round-trip: %+v", w2.Stages[3].OptionalInputs)
	}

	// 2. Reject invalid schemas.
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "skippable-on-agent",
			raw:  `{"name":"bad","version":1,"stages":[{"id":"a","kind":"agent","seat":"scout","access":"read_only","skippable":true}],"edges":[]}`,
			want: "skippable is only allowed on command stages",
		},
		{
			name: "precondition-on-evaluator-slot",
			raw:  `{"name":"bad","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"eval","kind":"agent","seat":"verify","access":"read_only","judge_classes":["verification-only"],"precondition":{"command_ref":"probe"}}],"edges":[{"from_node":"work","to_node":"eval"}],"exit":{"evaluator_slot":"eval","requires_nodes":["work","eval"]}}`,
			want: "workflow-evaluator-access",
		},
		{
			name: "skippable-on-evaluator-slot",
			raw:  `{"name":"bad","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"eval","kind":"command","command_ref":"probe","access":"read_only","judge_classes":["verification-only"],"skippable":true}],"edges":[{"from_node":"work","to_node":"eval"}],"exit":{"evaluator_slot":"eval","requires_nodes":["work","eval"]}}`,
			want: "workflow-evaluator-access",
		},
		{
			name: "invalid-when-outcome",
			raw:  `{"name":"bad","version":1,"stages":[{"id":"a","kind":"agent","seat":"scout","access":"read_only"},{"id":"b","kind":"agent","seat":"build","access":"write"}],"edges":[{"from_node":"a","to_node":"b","when_outcome":"maybe"}]}`,
			want: "workflow-outcome",
		},
		{
			name: "optional-input-from-non-skippable-producer",
			raw:  `{"name":"bad","version":1,"stages":[{"id":"a","kind":"agent","seat":"scout","access":"read_only","outputs":{"info":"json"}},{"id":"b","kind":"agent","seat":"build","access":"write","inputs":{"info":{"type":"json","optional":true}}}],"edges":[{"from_node":"a","to_node":"b","from_output":"info","to_input":"info"}]}`,
			want: "non-skippable producer a",
		},
		{
			name: "precondition-unknown-field",
			raw:  `{"name":"bad","version":1,"stages":[{"id":"a","kind":"agent","seat":"scout","access":"read_only","precondition":{"command_ref":"probe","extra":1}}],"edges":[]}`,
			want: "workflow-unknown-field",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeWorkflow([]byte(tc.raw), "bad@v1"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}

	// 3. LoadWorkflow resolves precondition command_ref against config/tillr/commands.json.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "commands.json"), []byte(`{"probe":{"argv":["true"],"flags":{}},"check-pre":{"argv":["true"],"flags":{"--mode":"string"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "workflows", "skippable@v1.json"), []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadWorkflow(root, "skippable@v1", nil)
	if err != nil {
		t.Fatalf("LoadWorkflow failed: %v", err)
	}
	if len(loaded.Stages[1].Precondition.Command) != 2 || loaded.Stages[1].Precondition.Command[1] != "--mode=fast" {
		t.Fatalf("precondition resolved_argv = %v", loaded.Stages[1].Precondition.Command)
	}
}
