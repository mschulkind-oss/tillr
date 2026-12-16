package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

func TestDetachedGateRelativeRootAndStore(t *testing.T) {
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

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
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
	if !filepath.IsAbs(spec.Cwd) {
		t.Errorf("spec.Cwd = %q, want absolute path", spec.Cwd)
	}
	worktreeArg := ""
	rootArg := ""
	for i, arg := range spec.Argv {
		if arg == "--worktree" && i+1 < len(spec.Argv) {
			worktreeArg = spec.Argv[i+1]
		}
		if arg == "--root" && i+1 < len(spec.Argv) {
			rootArg = spec.Argv[i+1]
		}
	}
	if worktreeArg != worktree {
		t.Errorf("spec.Argv --worktree = %q, want absolute %q", worktreeArg, worktree)
	}
	if rootArg != repo {
		t.Errorf("spec.Argv --root = %q, want absolute %q", rootArg, repo)
	}
	forksRootFound := false
	for _, envEntry := range spec.Env {
		if strings.TrimPrefix(envEntry, "PI_FORKS_ROOT=") != envEntry {
			forksRootFound = true
			value := strings.TrimPrefix(envEntry, "PI_FORKS_ROOT=")
			if value != repo {
				t.Errorf("PI_FORKS_ROOT = %q, want absolute %q", value, repo)
			}
			if !filepath.IsAbs(value) {
				t.Errorf("PI_FORKS_ROOT = %q, want absolute path", value)
			}
		}
	}
	if !forksRootFound {
		t.Error("PI_FORKS_ROOT missing from spec.Env")
	}

	done, err := steps.awaitDetachedGate(ctx, nil, handle)
	if err != nil {
		t.Fatalf("awaitDetachedGate: %v", err)
	}
	if done.ExitCode != 0 {
		t.Fatalf("gate exit code = %d, want 0", done.ExitCode)
	}
	if spec.StdinFile != "" {
		t.Errorf("spec.StdinFile = %q, want empty", spec.StdinFile)
	}
	for _, envPrefix := range []string{"TILLR_GATE_SPANS_OUT=", "TILLR_FAST_VERDICT_OUT="} {
		var found string
		for _, envEntry := range spec.Env {
			if len(envEntry) >= len(envPrefix) && envEntry[:len(envPrefix)] == envPrefix {
				found = envEntry[len(envPrefix):]
				break
			}
		}
		if !filepath.IsAbs(found) {
			t.Errorf("%s = %q, want absolute path", envPrefix[:len(envPrefix)-1], found)
		}
	}
	if !filepath.IsAbs(handle.dir) {
		t.Errorf("gateDir = %q, want absolute path", handle.dir)
	}
	if _, err := os.Stat(filepath.Join(handle.dir, GateFaceFile)); err != nil {
		t.Errorf("live face missing in absolute gateDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(handle.dir, GateDoneFile)); err != nil {
		t.Errorf("gate done file missing in absolute gateDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, GateDoneFile)); !os.IsNotExist(err) {
		t.Errorf("gate done file unexpectedly written under candidate worktree: err=%v", err)
	}
	if _, err := steps.finishDetachedGate(ctx, candidate, handle, done); err != nil {
		t.Fatalf("finishDetachedGate: %v", err)
	}
}

func TestDetachedGateRelativeRootAbsFailureLoud(t *testing.T) {
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	doomed := filepath.Join(t.TempDir(), "removed-cwd")
	if err := os.Mkdir(doomed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(doomed); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(oldwd) }()
	if err := os.Remove(doomed); err != nil {
		t.Fatal(err)
	}

	steps := &ProcessSteps{Store: "."}
	_, err = steps.startOrAttachDetachedGate(context.Background(), Candidate{RunID: "run-abs-fail", Worktree: "."})
	if err == nil {
		t.Fatal("startOrAttachDetachedGate succeeded after cwd became unresolvable")
	}
	if !strings.Contains(err.Error(), "resolving store") {
		t.Fatalf("error = %v, want loud resolving store failure", err)
	}
	if ExitCode(err) != record.ExitExternal {
		t.Fatalf("ExitCode(%v) = %d, want %d", err, ExitCode(err), record.ExitExternal)
	}
}

func TestDetachedGateRelativePreAttachConsumeDoneAndFace(t *testing.T) {
	repo := t.TempDir()
	worktree := filepath.Join(repo, ".tillr", "items", "lane-pre", "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	candidate := Candidate{
		RunID:    "run-pre-1",
		ItemID:   "item-pre-1",
		LaneID:   "lane-pre",
		BaseSHA:  "0000000000000000000000000000000000000001",
		HeadSHA:  "0000000000000000000000000000000000000002",
		Worktree: filepath.Join(".tillr", "items", "lane-pre", "worktree"),
	}
	steps := &ProcessSteps{Root: ".", Now: time.Now}
	absRoot, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	gateDir := filepath.Join(absRoot, ".tillr", "loop", candidate.RunID)
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(gateDir, GateDoneFile), detachedGateDone{
		RunID: candidate.RunID, BaseSHA: candidate.BaseSHA, HeadSHA: candidate.HeadSHA,
		ExitCode: 0,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(gateDir, GateFaceFile), detachedGateFace{
		PID: 1, StartTicks: "1",
		RunID: candidate.RunID, BaseSHA: candidate.BaseSHA, HeadSHA: candidate.HeadSHA,
	}); err != nil {
		t.Fatal(err)
	}

	handle, err := steps.startOrAttachDetachedGate(context.Background(), candidate)
	if err != nil {
		t.Fatalf("pre-attach startOrAttachDetachedGate: %v", err)
	}
	if !filepath.IsAbs(handle.dir) {
		t.Errorf("gateDir = %q, want absolute path", handle.dir)
	}
	if handle.dir != gateDir {
		t.Errorf("gateDir = %q, want %q", handle.dir, gateDir)
	}
	if handle.preDone == nil {
		t.Fatal("consumeDone did not return pre-existing done record")
	}
	if handle.face.RunID != candidate.RunID {
		t.Errorf("readDetachedGateFace RunID = %q, want %q", handle.face.RunID, candidate.RunID)
	}
}

func TestDetachedGateRelativeEmptyOptionalStoreAndRootPreserved(t *testing.T) {
	repo := t.TempDir()
	worktree := filepath.Join(repo, "lane-empty")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	gateScript := filepath.Join(repo, "ok-empty-gate.sh")
	if err := os.WriteFile(gateScript, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	candidate := Candidate{
		RunID: "run-empty", ItemID: "item-empty", LaneID: "lane-empty",
		BaseSHA:  "0000000000000000000000000000000000000001",
		HeadSHA:  "0000000000000000000000000000000000000002",
		Worktree: "lane-empty",
	}
	steps := &ProcessSteps{GateProgram: gateScript, Now: time.Now}
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	handle, err := steps.startOrAttachDetachedGate(ctx, candidate)
	if err != nil {
		t.Fatalf("startOrAttachDetachedGate with empty Store/Root: %v", err)
	}
	defer steps.stopDetachedGate(handle)
	raw, err := os.ReadFile(filepath.Join(handle.dir, gateSpecFile))
	if err != nil {
		t.Fatal(err)
	}
	var spec detachedGateSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Store != "" {
		t.Errorf("spec.Store = %q, want empty", spec.Store)
	}
	if spec.Cwd != worktree {
		t.Errorf("spec.Cwd = %q, want absolute worktree %q", spec.Cwd, worktree)
	}
	for _, envEntry := range spec.Env {
		if strings.HasPrefix(envEntry, "PI_FORKS_ROOT=") {
			t.Errorf("PI_FORKS_ROOT unexpectedly set with empty Root: %q", envEntry)
		}
	}
	for i, arg := range spec.Argv {
		if arg == "--root" {
			t.Errorf("spec.Argv unexpectedly contains --root: %v", spec.Argv)
		}
		if arg == "--worktree" && i+1 < len(spec.Argv) && spec.Argv[i+1] != worktree {
			t.Errorf("spec.Argv --worktree = %q, want %q", spec.Argv[i+1], worktree)
		}
	}
	done, err := steps.awaitDetachedGate(ctx, nil, handle)
	if err != nil || done.ExitCode != 0 {
		t.Fatalf("awaitDetachedGate: err=%v exit=%d, want nil and 0", err, done.ExitCode)
	}
	if _, err := steps.finishDetachedGate(ctx, candidate, handle, done); err != nil {
		t.Fatalf("finishDetachedGate: %v", err)
	}
}
