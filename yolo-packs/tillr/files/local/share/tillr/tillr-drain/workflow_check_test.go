package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkflowCheckCommand(t *testing.T) {
	dir := scratch(t, "workflow-check")
	path := filepath.Join(dir, "large@v1.json")
	stages := []map[string]any{}
	edges := []map[string]string{}
	// 150 nodes in nine levels, with the widest outgoing fan-out equal to 19.
	for i := 0; i < 150; i++ {
		stages = append(stages, map[string]any{"id": fmt.Sprint(i), "kind": "agent", "seat": "scout", "access": "read_only"})
		if i > 0 {
			parent := 0
			if i >= 20 {
				parent = i - 19
			}
			edges = append(edges, map[string]string{"from_node": fmt.Sprint(parent), "to_node": fmt.Sprint(i)})
		}
	}
	raw, _ := json.Marshal(map[string]any{"name": "large", "version": 1, "stages": stages, "edges": edges})
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}
	code, out := invoke(t, "workflow", "check", path)
	if code != 0 || !strings.Contains(string(out), "nodes=150 depth=9 fan-out=19") {
		t.Fatalf("code=%d %s", code, out)
	}
	code, out = invoke(t, "workflow", "check", "--help")
	if code != 0 || !strings.Contains(string(out), "workflow-expansion-cycle") || !strings.Contains(string(out), "workflow-exit") {
		t.Fatalf("help code=%d %s", code, out)
	}
	if err := os.WriteFile(path, []byte(`{"name":"wrong","version":1,"stages":[],"edges":[]}`), 0644); err != nil {
		t.Fatal(err)
	}
	code, out = invoke(t, "workflow", "check", dir)
	if code != 1 || !strings.Contains(string(out), path) || !strings.Contains(string(out), "stage=") || !strings.Contains(string(out), "workflow-identity") {
		t.Fatalf("code=%d %s", code, out)
	}
}

func TestWorkflowCheckDirectory(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.Clean(filepath.Join(wd, "..", "..")), "config", "tillr", "charters", "git-lean", "workflows")
	code, out := invoke(t, "workflow", "check", dir)
	if code != 0 {
		t.Fatalf("code=%d %s", code, out)
	}
	first := filepath.Join(dir, "single-worker@v1.json")
	second := filepath.Join(dir, "work-then-judge@v1.json")
	text := string(out)
	firstAt, secondAt := strings.Index(text, first), strings.Index(text, second)
	if firstAt < 0 || secondAt < 0 || firstAt >= secondAt {
		t.Fatalf("workflow summaries are not in sorted file order:\n%s", text)
	}
	if strings.Count(text, " nodes=") != 2 {
		t.Fatalf("expected one summary per workflow file:\n%s", text)
	}
}

func TestWorkThenJudgePromptBoundsRetryScope(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Clean(filepath.Join(wd, "..", "..")), "config", "tillr", "charters", "git-lean", "workflows", "work-then-judge@v1.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"On a retry, verify the latest prior findings and regressions introduced by the repair",
		"Do not reject for newly invented speculative edge cases outside that scope",
		"Approve when the prior findings are fixed, the explicit criteria are met, and the repair introduced no regression",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("work-then-judge prompt lacks %q", want)
		}
	}
}

func TestWorkflowCheckDirectoryTOML(t *testing.T) {
	dir := scratch(t, "workflow-check-toml")
	path := filepath.Join(dir, "review@v1.toml")
	workflow := `workflow = "review"
version = 1

[[steps]]
id = "review"
kind = "agent"
seat = "review"
access = "read_only"
`
	if err := os.WriteFile(path, []byte(workflow), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := invoke(t, "workflow", "check", dir)
	if code != 0 || !strings.Contains(string(out), path+" nodes=1 depth=1 fan-out=0 expansion-depth=0") {
		t.Fatalf("code=%d %s", code, out)
	}
}

func TestWorkflowCheckDirectoryErrors(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		dir := scratch(t, "workflow-check-empty")
		code, out := invoke(t, "workflow", "check", dir)
		if code != 2 || !strings.Contains(string(out), dir) || !strings.Contains(string(out), "no .json or .toml workflow files") {
			t.Fatalf("code=%d %s", code, out)
		}
	})

	t.Run("malformed workflow", func(t *testing.T) {
		dir := scratch(t, "workflow-check-malformed")
		path := filepath.Join(dir, "broken@v1.json")
		if err := os.WriteFile(path, []byte(`{"name":`), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out := invoke(t, "workflow", "check", dir)
		if code == 0 || !strings.Contains(string(out), path) || !strings.Contains(string(out), "workflow-json") {
			t.Fatalf("code=%d %s", code, out)
		}
	})
}

func TestWorkflowCheckFindsCommandRegistryOutsideGitRepo(t *testing.T) {
	parent := scratch(t, "workflow-check-nongit")
	t.Setenv("GIT_CEILING_DIRECTORIES", parent)
	root := filepath.Join(parent, "project")
	wfDir := filepath.Join(root, "config", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "commands.json"), []byte(`{"probe":{"argv":["true"],"flags":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	wfPath := filepath.Join(wfDir, "probe@v1.json")
	wfBody := `{"name":"probe","version":1,"stages":[{"id":"run","kind":"command","command_ref":"probe","access":"read_only"}],"edges":[]}`
	if err := os.WriteFile(wfPath, []byte(wfBody), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := invoke(t, "workflow", "check", wfPath)
	if code != 0 || !strings.Contains(string(out), "nodes=1 depth=1 fan-out=0") {
		t.Fatalf("workflow check outside git repo: code=%d %s", code, out)
	}
}
