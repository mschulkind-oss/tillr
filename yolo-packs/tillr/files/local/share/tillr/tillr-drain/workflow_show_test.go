package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const showJSONWorkflow = `{
  "name": "show-build",
  "version": 1,
  "stages": [
    {"id": "work", "kind": "agent", "seat": "build", "access": "write"},
    {"id": "review", "kind": "agent", "seat": "review", "access": "read_only"}
  ],
  "edges": [{"from_node": "work", "to_node": "review"}],
  "watch": {
    "cycle_anchor": {"from": "review", "to": "work", "max_cycles": 2},
    "oscillation_pairs": [{"a": "review", "b": "work"}]
  }
}`

func writeShowFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runShow(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := workflowShow(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestWorkflowShowPrintsDAGDefaultsAndWatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "show-build.json")
	writeShowFile(t, path, showJSONWorkflow)
	code, out, errOut := runShow(path)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"workflow show-build (version 1)",
		"defaults: check_timeout=5m",
		"  work kind=agent seat=build access=write",
		"  review kind=agent seat=review access=read_only",
		"  work -> review",
		"  cycle_anchor review -> work max_cycles=2",
		"  oscillation_pairs review <-> work threshold=4",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestWorkflowShowJSONEmitsCompiledIR(t *testing.T) {
	path := filepath.Join(t.TempDir(), "show-build.json")
	writeShowFile(t, path, showJSONWorkflow)
	code, out, errOut := runShow("--json", path)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	var got struct {
		Name     string `json:"name"`
		Defaults struct {
			CheckTimeout string `json:"check_timeout"`
		} `json:"defaults"`
		Stages []struct {
			ID string `json:"id"`
		} `json:"stages"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("--json output is not JSON: %v\n%s", err, out)
	}
	if got.Name != "show-build" || got.Defaults.CheckTimeout != "5m" || len(got.Stages) != 2 {
		t.Fatalf("unexpected IR: %+v", got)
	}
}

func TestWorkflowShowResolvesTOMLDescriptionFile(t *testing.T) {
	dir := t.TempDir()
	writeShowFile(t, filepath.Join(dir, "assets", "a.md"), "do the thing")
	path := filepath.Join(dir, "workflows", "w.toml")
	writeShowFile(t, path, "workflow = \"w\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\ndescription_file = \"../assets/a.md\"\n")
	code, out, errOut := runShow(path)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "description_file=") || !strings.Contains(out, "assets"+string(filepath.Separator)+"a.md (inline, 12 bytes)") {
		t.Fatalf("resolved description_file missing:\n%s", out)
	}
}

func TestWorkflowShowRefusals(t *testing.T) {
	if code, _, errOut := runShow(); code != 2 || !strings.Contains(errOut, "Usage") {
		t.Fatalf("no target: exit %d stderr %q", code, errOut)
	}
	if code, _, _ := runShow("--bogus", "x.json"); code != 2 {
		t.Fatalf("unknown flag: exit %d, want 2", code)
	}
	if code, _, _ := runShow("--help"); code != 0 {
		t.Fatalf("--help: exit %d, want 0", code)
	}
	if code, _, errOut := runShow(filepath.Join(t.TempDir(), "missing.json")); code != 1 || errOut == "" {
		t.Fatalf("missing file: exit %d stderr %q", code, errOut)
	}
}
