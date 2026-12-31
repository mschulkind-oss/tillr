package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitHookCharterPrintsRequestNextStep(t *testing.T) {
	dir := t.TempDir()
	defPath := filepath.Join(dir, "def.json")
	def := `{
		"definition": "deep-research",
		"version": 1,
		"states": ["in-queue", "blocked", "confirmed", "closed"],
		"ready": "in-queue",
		"blocked": "blocked",
		"closed": "closed",
		"finished": ["confirmed", "closed"],
		"transitions": [{"from": "in-queue", "to": "confirmed"}],
		"prerequisites": [],
		"completes": "hook",
		"retention": "keep",
		"hooks": {"argv": ["true"], "names": ["complete-item"]}
	}`
	if err := os.WriteFile(defPath, []byte(def), 0o644); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(dir, "state.db")
	code, _, stderr := runStderr(t, "init", "--store", storePath, "--definition", defPath)
	if code != 0 {
		t.Fatalf("init failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stderr, "tillr item request --store "+storePath) || !strings.Contains(stderr, "--charter deep-research") {
		t.Fatalf("stderr = %q, want hook charter next steps", stderr)
	}
	if strings.Contains(stderr, "tillr-item sync") {
		t.Fatalf("stderr = %q, must not print the tillr-item sync hint for a hook charter", stderr)
	}
}
