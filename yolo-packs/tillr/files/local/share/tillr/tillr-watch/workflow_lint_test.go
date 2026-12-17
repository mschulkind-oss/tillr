package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkflowLintAcceptsBuildPiecesEnding proves the shipped build-pieces
// workflow, which declares the typed stage "ending" field, passes the
// watch-lint-workflow-schema check.
func TestWorkflowLintAcceptsBuildPiecesEnding(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "config", "tillr", "workflows", "build-pieces@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "config", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "build-pieces@v1.json"), src, 0600); err != nil {
		t.Fatal(err)
	}
	const policy = `{
  "default_backend": "pi",
  "seats": {"build": "pi", "plan": "pi", "verify": "pi", "scout": "pi"},
  "read_only_seats": ["scout"],
  "backends": {"pi": {"adapter": "tools/tillr-run/backends/pi/run-pi", "model": "test-model"}}
}`
	if err := os.MkdirAll(filepath.Join(dir, "config", "tillr"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config", "tillr", "backend-policy.json"), []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	run(t.Context(), []string{"lint", dir}, &stdout, &stderr)
	if strings.Contains(stdout.String(), "watch-lint-workflow-schema") {
		t.Fatalf("build-pieces@v1.json rejected:\n%s\nstderr=%s", stdout.String(), stderr.String())
	}
}
