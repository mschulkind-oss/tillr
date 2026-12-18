package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestGitRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc add(a, b int) int { return a + b }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "--no-gpg-sign", "-m", "base")
	baseSHA := runGit("rev-parse", "HEAD")
	return dir, baseSHA
}

func TestRunBacktestTillrGateAndPathFence(t *testing.T) {
	wt, baseSHA := initTestGitRepo(t)
	passGate := filepath.Join(t.TempDir(), "tillr-gate")
	if err := os.WriteFile(passGate, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := runBacktestTillrGate(context.Background(), BacktestGateRequest{
		Binary:      passGate,
		WorktreeDir: wt,
		BaseSHA:     baseSHA,
		HeadSHA:     baseSHA,
		RunID:       "run-1",
	})
	if err != nil {
		t.Fatalf("runBacktestTillrGate pass: %v", err)
	}
	if !res.Passed || !res.PathFenceOK || res.ExitCode != 0 {
		t.Fatalf("expected gate pass, got %+v", res)
	}

	// Dirty file outside path_fence fails even if tillr-gate exits 0.
	if err := os.WriteFile(filepath.Join(wt, "secret.txt"), []byte("oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	resFence, err := runBacktestTillrGate(context.Background(), BacktestGateRequest{
		Binary:      passGate,
		WorktreeDir: wt,
		BaseSHA:     baseSHA,
		HeadSHA:     baseSHA,
		RunID:       "run-2",
		PathFence:   []string{"**/*.go"},
	})
	if err != nil {
		t.Fatalf("runBacktestTillrGate fence: %v", err)
	}
	if resFence.Passed || resFence.PathFenceOK || len(resFence.FenceViolations) != 1 || resFence.FenceViolations[0] != "secret.txt" {
		t.Fatalf("expected path_fence violation on secret.txt, got %+v", resFence)
	}

	failGate := filepath.Join(t.TempDir(), "tillr-gate-fail")
	if err := os.WriteFile(failGate, []byte("#!/bin/sh\necho 'gate failed' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	resFail, err := runBacktestTillrGate(context.Background(), BacktestGateRequest{
		Binary:      failGate,
		WorktreeDir: wt,
		BaseSHA:     baseSHA,
		HeadSHA:     baseSHA,
		RunID:       "run-3",
	})
	if err != nil {
		t.Fatalf("runBacktestTillrGate fail: %v", err)
	}
	if resFail.Passed || resFail.ExitCode != 1 || !strings.Contains(resFail.Reason, "gate failed") {
		t.Fatalf("expected gate failure, got %+v", resFail)
	}
}
