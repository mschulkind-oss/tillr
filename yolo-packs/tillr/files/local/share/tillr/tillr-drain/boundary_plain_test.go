package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

func TestPlainBoundaryCLI(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "root")
	laneRoot := filepath.Join(tmp, "lanes")
	target := filepath.Join(laneRoot, "item-1")
	if err := os.MkdirAll(filepath.Join(root, ".tillr", "loop", "run-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(target, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "definition.json"), []byte(`{"name":"demo"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "brief.md"), []byte("brief"), 0o644); err != nil {
		t.Fatal(err)
	}

	beforePath := filepath.Join(tmp, "before.json")
	afterCleanPath := filepath.Join(tmp, "after-clean.json")
	afterDirtyPath := filepath.Join(tmp, "after-dirty.json")

	if code := boundaryFace([]string{"snapshot", "--plain", "--root", root, "--lane-root", laneRoot, "--target", target, "--out", beforePath}); code != record.ExitOK {
		t.Fatalf("snapshot before exit = %d, want %d", code, record.ExitOK)
	}
	if err := os.WriteFile(filepath.Join(target, "work", "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := boundaryFace([]string{"snapshot", "--plain", "--root", root, "--lane-root", laneRoot, "--target", target, "--out", afterCleanPath}); code != record.ExitOK {
		t.Fatalf("snapshot after-clean exit = %d, want %d", code, record.ExitOK)
	}
	if code := boundaryFace([]string{"check", "--plain", "--before", beforePath, "--after", afterCleanPath}); code != record.ExitOK {
		t.Fatalf("check clean exit = %d, want %d", code, record.ExitOK)
	}

	if err := os.WriteFile(filepath.Join(root, "definition.json"), []byte(`{"name":"changed"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := boundaryFace([]string{"snapshot", "--plain", "--root", root, "--lane-root", laneRoot, "--target", target, "--out", afterDirtyPath}); code != record.ExitOK {
		t.Fatalf("snapshot after-dirty exit = %d, want %d", code, record.ExitOK)
	}
	if code := boundaryFace([]string{"check", "--plain", "--before", beforePath, "--after", afterDirtyPath}); code != record.ExitNegative {
		t.Fatalf("check dirty exit = %d, want %d", code, record.ExitNegative)
	}
}
