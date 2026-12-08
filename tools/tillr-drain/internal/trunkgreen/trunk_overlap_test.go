package trunkgreen

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTrunkOverlapMonotonicAndWorktreePaths(t *testing.T) {
	ctx := context.Background()
	root, base := initGitRepo(t)
	laneDir := t.TempDir()

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if err := os.WriteFile(filepath.Join(root, "shared.go"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(root, "add", "shared.go")
	runGit(root, "commit", "-m", "c1")
	c1 := runGit(root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "other.go"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(root, "add", "other.go")
	runGit(root, "commit", "-m", "c2")
	c2 := runGit(root, "rev-parse", "HEAD")

	changed, err := CommitChangedPaths(ctx, root, base, c1)
	if err != nil {
		t.Fatalf("CommitChangedPaths: %v", err)
	}
	if !slices.Equal(changed, []string{"shared.go"}) {
		t.Fatalf("CommitChangedPaths = %v, want [shared.go]", changed)
	}

	// Modified and untracked paths in worktree.
	if err := os.WriteFile(filepath.Join(root, "shared.go"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "untracked.go"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	touched, err := WorktreeTouchedPaths(ctx, root, c2)
	if err != nil {
		t.Fatalf("WorktreeTouchedPaths: %v", err)
	}
	if !slices.Equal(touched, []string{"shared.go", "untracked.go"}) {
		t.Fatalf("WorktreeTouchedPaths = %v, want [shared.go untracked.go]", touched)
	}

	// Disjoint intersection returns nil and WriteOverlapMonotonic writes nothing.
	if overlap := IntersectPaths(touched, []string{"disjoint.go"}); len(overlap) != 0 {
		t.Fatalf("expected empty intersection, got %v", overlap)
	}
	if _, wrote, err := WriteOverlapMonotonic(ctx, root, laneDir, OverlapStatus{
		TargetSHA:        c1,
		OverlappingPaths: nil,
	}); err != nil || wrote {
		t.Fatalf("expected no write for empty overlap, got wrote=%v err=%v", wrote, err)
	}

	// Write c2 first, then reject older c1 (monotonic).
	st, wrote, err := WriteOverlapMonotonic(ctx, root, laneDir, OverlapStatus{
		TargetSHA:        c2,
		OverlappingPaths: []string{"./shared.go", "shared.go"},
	})
	if err != nil || !wrote || st.Seq != 1 || st.TargetSHA != c2 {
		t.Fatalf("WriteOverlapMonotonic(c2) = (%+v, %v, %v)", st, wrote, err)
	}
	if _, wroteOlder, err := WriteOverlapMonotonic(ctx, root, laneDir, OverlapStatus{
		TargetSHA:        c1,
		OverlappingPaths: []string{"shared.go"},
	}); err != nil || wroteOlder {
		t.Fatalf("expected older c1 to be ignored, got wrote=%v err=%v", wroteOlder, err)
	}

	// Same target with identical paths is a no-op; Reset removes trunk-overlap.json.
	if _, wroteDup, err := WriteOverlapMonotonic(ctx, root, laneDir, OverlapStatus{
		TargetSHA:        c2,
		OverlappingPaths: []string{"shared.go"},
	}); err != nil || wroteDup {
		t.Fatalf("expected duplicate c2 to be no-op, got wrote=%v err=%v", wroteDup, err)
	}
	if err := Reset(laneDir); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if _, ok, err := ReadOverlap(laneDir); err != nil || ok {
		t.Fatalf("expected trunk-overlap.json removed by Reset, got ok=%v err=%v", ok, err)
	}
}
