package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStartDetachedGateWithRelativeRootAndStore(t *testing.T) {
	repo := t.TempDir()
	worktree := filepath.Join(repo, ".tillr", "items", "lane-1", "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	gateScript := filepath.Join(repo, "ok-gate.sh")
	if err := os.WriteFile(gateScript, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(repo)

	steps := &ProcessSteps{
		Root:        ".",
		Store:       filepath.Join(".tillr", "state.db"),
		LaneRoot:    filepath.Join(".tillr", "items"),
		GateProgram: gateScript,
		Now:         time.Now,
	}
	candidate := Candidate{
		RunID:    "run-rel-1",
		ItemID:   "item-rel-1",
		LaneID:   "lane-1",
		BaseSHA:  "0000000000000000000000000000000000000001",
		HeadSHA:  "0000000000000000000000000000000000000002",
		Worktree: filepath.Join(".tillr", "items", "lane-1", "worktree"),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	handle, err := steps.startOrAttachDetachedGate(ctx, candidate)
	if err != nil {
		t.Fatalf("startOrAttachDetachedGate with relative --root failed: %v", err)
	}

	rawSpec, err := os.ReadFile(filepath.Join(handle.dir, gateSpecFile))
	if err != nil {
		t.Fatalf("read gate.spec.json: %v", err)
	}
	var spec detachedGateSpec
	if err := json.Unmarshal(rawSpec, &spec); err != nil {
		t.Fatalf("unmarshal gate.spec.json: %v", err)
	}
	for name, val := range map[string]string{
		"Store":        spec.Store,
		"Cwd":          spec.Cwd,
		"StdoutFile":   spec.StdoutFile,
		"StderrFile":   spec.StderrFile,
		"FaceFile":     spec.FaceFile,
		"DoneFile":     spec.DoneFile,
		"DetachedFile": spec.DetachedFile,
	} {
		if !filepath.IsAbs(val) {
			t.Errorf("spec.%s = %q, want absolute path", name, val)
		}
	}

	done, err := steps.awaitDetachedGate(ctx, nil, handle)
	if err != nil {
		t.Fatalf("awaitDetachedGate: %v", err)
	}
	if done.ExitCode != 0 {
		t.Fatalf("gate exit code = %d, want 0", done.ExitCode)
	}
}
