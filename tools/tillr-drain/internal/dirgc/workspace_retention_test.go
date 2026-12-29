package dirgc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestIsStaleRollDirName(t *testing.T) {
	for name, want := range map[string]bool{
		"tillr-roll-123":       true,
		"tillr-build-9":        true,
		".yolo":                false,
		".tillr-schema-roll-1": false,
		"tillr-roll.lock":      false,
		"bin":                  false,
		"tillr-roll.commit":    false,
		"other":                false,
	} {
		if got := IsStaleRollDirName(name); got != want {
			t.Errorf("IsStaleRollDirName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSweepStaleRollDirsPrunesStaleAndPreservesActiveAndProtected(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	root := t.TempDir()

	mk := func(name string, mt time.Time) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "f"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		setDirTimes(t, p, mt)
		return p
	}
	stale := mk("tillr-roll-stale", old)
	fresh := mk("tillr-roll-fresh", now)
	live := mk("tillr-build-live", old)
	yolo := mk(".yolo-keep", old)
	bin := mk("bin", old)

	rep, err := SweepStaleRollDirs(ctx, RollSweepOptions{
		Roots:          []string{root},
		Now:            now,
		HasLiveProcess: func(p string) bool { return p == live },
	})
	if err != nil {
		t.Fatal(err)
	}
	if dirExists(stale) {
		t.Errorf("stale roll dir was not pruned")
	}
	for _, p := range []string{fresh, live, yolo, bin} {
		if !dirExists(p) {
			t.Errorf("%s should be preserved", p)
		}
	}
	if len(rep.Pruned) != 1 || rep.Pruned[0].Reason != "expired-age" {
		t.Errorf("pruned = %+v, want one expired-age entry", rep.Pruned)
	}
}

func TestSweepStaleRollDirsFailsClosedWhileRollLockHeld(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	root := t.TempDir()
	stale := filepath.Join(root, "tillr-roll-stale")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	setDirTimes(t, stale, now.Add(-48*time.Hour))

	lockPath := filepath.Join(root, rollLockName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("flock: %v", err)
	}

	rep, err := SweepStaleRollDirs(ctx, RollSweepOptions{Roots: []string{root}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !dirExists(stale) {
		t.Errorf("roll dir pruned while tillr-roll.lock was held")
	}
	if len(rep.Pruned) != 0 || len(rep.Skipped) != 1 || rep.Skipped[0].Reason != "active-roll-lock" {
		t.Errorf("report = %+v, want one active-roll-lock skip", rep)
	}
}

func TestSweepStaleRollDirsHonorsByteCapAndDryRun(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	root := t.TempDir()
	for _, name := range []string{"tillr-roll-a", "tillr-roll-b"} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "blob"), make([]byte, 100), 0o644); err != nil {
			t.Fatal(err)
		}
		setDirTimes(t, p, now.Add(-time.Hour))
	}
	rep, err := SweepStaleRollDirs(ctx, RollSweepOptions{
		Roots: []string{root}, Now: now, MaxBytes: 150, MaxBytesSet: true, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Pruned) != 1 || rep.Pruned[0].Reason != "exceeds-byte-cap" {
		t.Fatalf("pruned = %+v, want one exceeds-byte-cap entry", rep.Pruned)
	}
	if !dirExists(filepath.Join(root, "tillr-roll-a")) || !dirExists(filepath.Join(root, "tillr-roll-b")) {
		t.Errorf("dry run removed directories")
	}
}

func TestSweepStaleDurableWorktreesPrunesStaleAndPreservesActiveDirtyLockedAndForeign(t *testing.T) {
	ctx := context.Background()
	root, _, env := initTestRepo(t)
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	durable := t.TempDir()

	gitIn := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	mkWT := func(name string, mt time.Time) string {
		p := filepath.Join(durable, name)
		gitIn(root, "worktree", "add", "--detach", p, "HEAD")
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return p
	}
	stale := mkWT("stale", old)
	fresh := mkWT("fresh", now)
	active := mkWT("active", old)
	dirty := mkWT("dirty", old)
	locked := mkWT("locked", old)
	gitIn(root, "worktree", "lock", locked)
	if err := os.WriteFile(filepath.Join(dirty, "scratch.txt"), []byte("u"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dirty, old, old); err != nil {
		t.Fatal(err)
	}

	// A standalone repository that is not a linked worktree of root.
	foreign := filepath.Join(durable, "foreign")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(foreign, "init", "-b", "main")
	setDirTimes(t, foreign, old)

	// A .yolo metadata directory must never be touched.
	yolo := filepath.Join(durable, ".yolo")
	if err := os.MkdirAll(yolo, 0o755); err != nil {
		t.Fatal(err)
	}
	setDirTimes(t, yolo, old)

	rep, err := SweepStaleDurableWorktrees(ctx, DurableWorktreeSweepOptions{
		RepoRoot:    root,
		Roots:       []string{durable},
		ActivePaths: map[string]bool{active: true},
		Now:         now,
		GitEnv:      env,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dirExists(stale) {
		t.Errorf("stale clean durable worktree was not pruned")
	}
	for _, p := range []string{fresh, active, dirty, locked, foreign, yolo} {
		if !dirExists(p) {
			t.Errorf("%s should be preserved", p)
		}
	}
	if len(rep.Pruned) != 1 || rep.Pruned[0].Path != stale {
		t.Errorf("pruned = %+v, want only stale", rep.Pruned)
	}
}

func TestRunPrunesStaleRollAndDurableWorktreesWhenRootsConfigured(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)

	roll := t.TempDir()
	staleRoll := filepath.Join(roll, "tillr-roll-old")
	if err := os.MkdirAll(staleRoll, 0o755); err != nil {
		t.Fatal(err)
	}
	setDirTimes(t, staleRoll, old)

	durable := t.TempDir()
	wt := filepath.Join(durable, "done")
	cmd := exec.Command("git", "-C", root, "worktree", "add", "--detach", wt, "HEAD")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("worktree add: %v\n%s", err, out)
	}
	if err := os.Chtimes(wt, old, old); err != nil {
		t.Fatal(err)
	}

	rep, err := Run(context.Background(), noPendingCheckouts, Options{
		Root:                 root,
		Store:                storePath,
		Now:                  now,
		RollScanRoots:        []string{roll},
		DurableWorktreeRoots: []string{durable},
		GitEnv:               env,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dirExists(staleRoll) {
		t.Errorf("stale roll dir not pruned by Run")
	}
	if dirExists(wt) {
		t.Errorf("stale durable worktree not pruned by Run")
	}
	if len(rep.PrunedRollDirs) != 1 || len(rep.PrunedDurableWorktrees) != 1 {
		t.Errorf("report roll=%d durable=%d, want 1 and 1", len(rep.PrunedRollDirs), len(rep.PrunedDurableWorktrees))
	}
}

func TestDurableActivePathsProtectsWarmPoolSymlinkTargets(t *testing.T) {
	ctx := context.Background()
	root, _, env := initTestRepo(t)
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	durable := t.TempDir()
	wt := filepath.Join(durable, "slot-target")
	cmd := exec.Command("git", "-C", root, "worktree", "add", "--detach", wt, "HEAD")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("worktree add: %v\n%s", err, out)
	}
	setDirTimes(t, wt, old)

	laneRoot := t.TempDir()
	slot := filepath.Join(laneRoot, ".pool-lanes", "slot-1")
	if err := os.MkdirAll(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(wt, filepath.Join(slot, "worktree")); err != nil {
		t.Fatal(err)
	}

	active := durableActivePaths([]string{laneRoot}, nil)
	if !active[wt] {
		t.Fatalf("durableActivePaths missing warm-pool symlink target %s: %v", wt, active)
	}
	rep, err := SweepStaleDurableWorktrees(ctx, DurableWorktreeSweepOptions{
		RepoRoot:    root,
		Roots:       []string{durable},
		ActivePaths: active,
		Now:         now,
		GitEnv:      env,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dirExists(wt) {
		t.Errorf("warm-pool slot target was pruned")
	}
	if len(rep.Pruned) != 0 {
		t.Errorf("pruned = %+v, want none", rep.Pruned)
	}
}

func TestRunPreservesWarmPoolSlotTargetWhileRemovingStaleWorktree(t *testing.T) {
	root, storePath, env := initTestRepo(t)
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	durable := t.TempDir()

	mk := func(name string) string {
		p := filepath.Join(durable, name)
		cmd := exec.Command("git", "-C", root, "worktree", "add", "--detach", p, "HEAD")
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("worktree add: %v\n%s", err, out)
		}
		setDirTimes(t, p, old)
		return p
	}
	slotTarget := mk("slot-target")
	stale := mk("stale")

	laneRoot := t.TempDir()
	slot := filepath.Join(laneRoot, ".pool-lanes", "slot-1")
	if err := os.MkdirAll(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slotTarget, filepath.Join(slot, "worktree")); err != nil {
		t.Fatal(err)
	}

	rep, err := Run(context.Background(), noPendingCheckouts, Options{
		Root:                 root,
		Store:                storePath,
		Now:                  now,
		LaneRoot:             laneRoot,
		DurableWorktreeRoots: []string{durable},
		GitEnv:               env,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dirExists(slotTarget) {
		t.Errorf("warm-pool slot target pruned by Run")
	}
	if dirExists(stale) {
		t.Errorf("stale durable worktree not pruned by Run")
	}
	if len(rep.PrunedDurableWorktrees) != 1 {
		t.Errorf("PrunedDurableWorktrees = %+v, want only stale", rep.PrunedDurableWorktrees)
	}
}

func TestSweepStaleDurableWorktreesFailsClosedWithoutForceDelete(t *testing.T) {
	ctx := context.Background()
	root, _, env := initTestRepo(t)
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	durable := t.TempDir()

	// A linked-worktree pointer whose admin entry is gone: git cannot verify
	// the checkout, so the sweep must skip it rather than delete it outright.
	orphan := filepath.Join(durable, "orphan")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	gitFile := filepath.Join(orphan, ".git")
	if err := os.WriteFile(gitFile, []byte("gitdir: "+filepath.Join(root, ".git", "worktrees", "gone")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "work.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	setDirTimes(t, orphan, old)

	rep, err := SweepStaleDurableWorktrees(ctx, DurableWorktreeSweepOptions{
		RepoRoot: root,
		Roots:    []string{durable},
		Now:      now,
		GitEnv:   env,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dirExists(orphan) {
		t.Errorf("orphaned checkout with unverifiable git state was deleted")
	}
	if len(rep.Pruned) != 0 {
		t.Errorf("pruned = %+v, want none", rep.Pruned)
	}
}

func TestPeriodicFingerprintTracksOnlyOwnedDurableWorktrees(t *testing.T) {
	root, _, env := initTestRepo(t)
	durable := t.TempDir()
	t.Setenv("YOLO_DURABLE_DIR", durable)
	group := filepath.Join(durable, "worktrees", "group")
	if err := os.MkdirAll(group, 0o755); err != nil {
		t.Fatal(err)
	}
	loopDir := filepath.Join(root, ".tillr", "loop")
	fingerprint := func() uint64 {
		t.Helper()
		fp, ok := PeriodicFingerprint(root, "", loopDir)
		if !ok {
			t.Fatal("could not fingerprint retention inputs")
		}
		return fp
	}
	before := fingerprint()
	for _, dir := range []string{filepath.Join(group, "unrelated"), filepath.Join(loopDir, "profiles", "capture")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr", "state.db-wal"), []byte("new WAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fingerprint(); got != before {
		t.Fatal("unrelated worktree, profiling, or WAL activity invalidated retention")
	}
	cmd := exec.Command("git", "-C", root, "worktree", "add", "--detach", filepath.Join(group, "owned"), "HEAD")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	if got := fingerprint(); got == before {
		t.Fatal("an owned worktree did not invalidate retention")
	}
}
