package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestMechanicBypassesWriteScopeKeepingBoundaryAndDenyList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.name", "Test User")
	runGit(t, root, "config", "user.email", "test@example.com")
	writeForkFile(t, filepath.Join(root, "scoped.txt"), "init\n")
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "config", "tillr", "deny-list.json"), `{"entries":[{"path":".tillr","reason":"store"}]}`+"\n")
	runGit(t, root, "add", "scoped.txt", "config/tillr/deny-list.json")
	runGit(t, root, "commit", "-qm", "init")
	baseSHA := runGit(t, root, "rev-parse", "HEAD")

	laneRoot := filepath.Join(t.TempDir(), "lanes")
	wt := filepath.Join(laneRoot, "lane-1", WorktreeDir)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "worktree", "add", "--detach", wt, baseSHA)
	t.Cleanup(func() {
		runGit(t, root, "worktree", "remove", "--force", wt)
	})

	l := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}
	fencePath := filepath.Join(laneRoot, "lane-1", FenceFile)
	writeForkFile(t, fencePath, "scoped.txt\n")

	// 1. Commit outside planned-piece write_scope ("outside.txt"):
	//    build seat is refused, mechanic seat is allowed.
	writeForkFile(t, filepath.Join(wt, "outside.txt"), "whole-tree fix\n")
	runGit(t, wt, "add", "outside.txt")
	runGit(t, wt, "commit", "-qm", "fix: edit outside piece write_scope")
	headOut := runGit(t, wt, "rev-parse", "HEAD")

	buildEscape, err := l.fenceViolationAt(ctx, Candidate{
		ItemID:   "item-scope",
		LaneID:   "lane-1",
		RunID:    "run-build",
		Worktree: wt,
		BaseSHA:  baseSHA,
		HeadSHA:  headOut,
		Seat:     item.SeatBuild,
	}, fencePath)
	if err != nil {
		t.Fatalf("fenceViolationAt build: %v", err)
	}
	if !strings.Contains(buildEscape, ScopeEscape) {
		t.Fatalf("expected build seat to be refused for outside.txt, got %q", buildEscape)
	}

	mechEscape, err := l.fenceViolationAt(ctx, Candidate{
		ItemID:   "item-scope",
		LaneID:   "lane-1",
		RunID:    "run-mech",
		Worktree: wt,
		BaseSHA:  baseSHA,
		HeadSHA:  headOut,
		Seat:     item.SeatMechanic,
	}, fencePath)
	if err != nil {
		t.Fatalf("fenceViolationAt mechanic: %v", err)
	}
	if mechEscape != "" {
		t.Fatalf("expected mechanic seat to bypass piece write_scope, got %q", mechEscape)
	}

	// 2. MechanicBoundaryViolation remains active on mechanic seat.
	if err := os.MkdirAll(filepath.Join(wt, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt, "tools", "gate", "checks", "fake.json"), "{}\n")
	runGit(t, wt, "add", "tools/gate/checks/fake.json")
	runGit(t, wt, "commit", "-qm", "bad: edit gate check")
	headGate := runGit(t, wt, "rev-parse", "HEAD")

	mechGate, err := l.fenceViolationAt(ctx, Candidate{
		ItemID:   "item-scope",
		LaneID:   "lane-1",
		RunID:    "run-mech",
		Worktree: wt,
		BaseSHA:  baseSHA,
		HeadSHA:  headGate,
		Seat:     item.SeatMechanic,
	}, fencePath)
	if err != nil {
		t.Fatalf("fenceViolationAt mechanic gate check: %v", err)
	}
	if mechGate == "" {
		t.Fatal("expected MechanicBoundaryViolation to refuse tools/gate/checks edit on mechanic seat")
	}

	// 3. DenyListViolation remains active on mechanic seat.
	if err := os.MkdirAll(filepath.Join(wt, ".tillr", "items"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(wt, ".tillr", "items", "bogus.json"), "{}\n")
	runGit(t, wt, "add", "-f", ".tillr/items/bogus.json")
	runGit(t, wt, "commit", "-qm", "bad: touch denied .tillr path")
	headDeny := runGit(t, wt, "rev-parse", "HEAD")

	mechDeny, err := l.fenceViolationAt(ctx, Candidate{
		ItemID:   "item-scope",
		LaneID:   "lane-1",
		RunID:    "run-mech",
		Worktree: wt,
		BaseSHA:  headGate,
		HeadSHA:  headDeny,
		Seat:     item.SeatMechanic,
	}, fencePath)
	if err != nil {
		t.Fatalf("fenceViolationAt mechanic deny list: %v", err)
	}
	if mechDeny == "" {
		t.Fatal("expected DenyListViolation to refuse .tillr path on mechanic seat")
	}
}
