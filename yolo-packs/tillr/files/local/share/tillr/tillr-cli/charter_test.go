package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

func TestCharterListAndShow(t *testing.T) {
	root := t.TempDir()
	envDir := t.TempDir()
	bundleDir := filepath.Join(envDir, "demo-chart")
	if err := os.MkdirAll(filepath.Join(bundleDir, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	defJSON := `{"definition":"demo-chart","version":1,"states":["queued","blocked","closed","published"],"ready":"queued","blocked":"blocked","closed":"closed","finished":["published","closed"],"transitions":[{"from":"queued","to":"published"}],"prerequisites":[],"completes":"hook","brief_template":"brief.md","hooks":{"argv":["./hook.sh"],"names":["complete-item"]}}`
	if err := os.WriteFile(filepath.Join(bundleDir, "definition.json"), []byte(defJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "commands.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "workflows", "step@v1.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "hook.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_CHARTER_PATH", envDir)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_DATA_DIRS", t.TempDir())

	var stdout, stderr bytes.Buffer
	if code := runCharter([]string{"list", "--root", root, "--json"}, &stdout, &stderr); code != record.ExitOK {
		t.Fatalf("charter list failed (%d): %s", code, stderr.String())
	}
	var listed []charterSummary
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		t.Fatalf("parse list json: %v\n%s", err, stdout.String())
	}
	found := false
	for _, c := range listed {
		if c.Name == "demo-chart" && c.Origin == "env" && c.CommandsJSON != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("demo-chart missing from list: %+v", listed)
	}

	stdout.Reset()
	stderr.Reset()
	if code := runCharter([]string{"show", "--root", root, "--json", "demo-chart"}, &stdout, &stderr); code != record.ExitOK {
		t.Fatalf("charter show failed (%d): %s", code, stderr.String())
	}
	var shown charterSummary
	if err := json.Unmarshal(stdout.Bytes(), &shown); err != nil {
		t.Fatalf("parse show json: %v\n%s", err, stdout.String())
	}
	if shown.Name != "demo-chart" || shown.Origin != "env" || len(shown.Workflows) != 1 || shown.Workflows[0] != "step@v1" {
		t.Fatalf("unexpected show output: %+v", shown)
	}
	if len(shown.HookArgv) != 1 || !strings.HasSuffix(shown.HookArgv[0], filepath.Join("demo-chart", "hook.sh")) {
		t.Fatalf("expected resolved hook argv, got %v", shown.HookArgv)
	}
}
