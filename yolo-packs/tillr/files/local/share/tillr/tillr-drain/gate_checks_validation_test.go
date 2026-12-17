package main_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLoopCheckRejectsInvalidGateCheckDeclaration(t *testing.T) {
	root, _, itemStub := setupMinimalLoopCheckRoot(t)
	storePath := filepath.Join(t.TempDir(), "state.db")
	raw := []byte(`{
  "definition": "minimal-lean",
  "version": 1,
  "states": ["not-started", "blocked", "in-queue", "landed", "closed"],
  "ready": "in-queue",
  "blocked": "blocked",
  "closed": "closed",
  "finished": ["landed", "closed"],
  "transitions": [
    {"from": "not-started", "to": "in-queue"},
    {"from": "in-queue", "to": "landed"},
    {"from": "in-queue", "to": "blocked"},
    {"from": "in-queue", "to": "closed"}
  ],
  "completes": "landing",
  "retention": "keep"
}`)
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		s.Close()
		t.Fatalf("definition.Set: %v", err)
	}
	s.Close()

	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	badDecl := `{"id":"bad","label":"bad","command":["true"],"scope":"tree","tier":"fast","budget_ms":1000,"timeout_ms":5000}`
	if err := os.WriteFile(filepath.Join(checksDir, "bad.json"), []byte(badDecl), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out := invoke(t,
		"loop", "--check",
		"--root", root,
		"--store", storePath,
		"--item-bin", itemStub,
		"--brief-template", filepath.Join(root, "brief.md"),
		"--gate", "true", "--land", "true", "--verdict", "true",
	)
	if code == 0 {
		t.Fatalf("loop --check unexpectedly succeeded on invalid gate check declaration:\n%s", out)
	}
	if !strings.Contains(string(out), "timeout_ms is not allowed for tier fast") {
		t.Fatalf("expected timeout_ms validation error, got:\n%s", out)
	}
}
