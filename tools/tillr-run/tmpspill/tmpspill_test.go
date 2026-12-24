package tmpspill

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setFreeBytes(t *testing.T, free uint64) {
	t.Helper()
	prev := FreeSpaceFn
	FreeSpaceFn = func(string) (uint64, error) { return free, nil }
	t.Cleanup(func() { FreeSpaceFn = prev })
}

func TestSpillIsSkippedWhenTmpHasRoom(t *testing.T) {
	setFreeBytes(t, MinFreeBytes())
	dir, cleanup, err := Spill(t.TempDir())
	defer cleanup()
	if err != nil || dir != "" {
		t.Fatalf("Spill with room on /tmp = (%q, %v), want empty dir and no error", dir, err)
	}
}

// isolateSpillEnv points every spill-root candidate at a temp dir so tests never touch the real cache.
func isolateSpillEnv(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv(SpillDirEnv, "")
	t.Setenv(DurableDirEnv, "")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(base, "xdg"))
	t.Setenv("HOME", filepath.Join(base, "home"))
	return base
}

func assertOutsideProtected(t *testing.T, dir string) {
	t.Helper()
	for _, seg := range strings.Split(filepath.ToSlash(dir), "/") {
		if seg == ".tillr" || seg == ".pool-lanes" {
			t.Fatalf("spill dir %q lies under a protected .tillr or .pool-lanes path", dir)
		}
	}
}

func TestSpillCreatesDirUnderResolvedRootAndCleansUp(t *testing.T) {
	setFreeBytes(t, 0)
	base := isolateSpillEnv(t)
	root := filepath.Join(base, "spill-root")
	t.Setenv(SpillDirEnv, root)
	dir, cleanup, err := Spill(t.TempDir())
	if err != nil {
		t.Fatalf("Spill: %v", err)
	}
	if !strings.HasPrefix(dir, root+string(os.PathSeparator)) {
		t.Fatalf("spill dir %q is not under %s", dir, root)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("spill dir %q not created: %v", dir, err)
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("spill dir survived cleanup (stat err=%v)", err)
	}
}

func TestSpillNeverPlacesUnderTillrOrPoolLanesWhenParentIsInStore(t *testing.T) {
	setFreeBytes(t, 0)
	base := isolateSpillEnv(t)
	parent := filepath.Join(base, "workspace", ".tillr", "items", "item-1", ".tillr")
	dir, cleanup, err := Spill(parent)
	if err != nil {
		t.Fatalf("Spill(%q): %v", parent, err)
	}
	defer cleanup()
	assertOutsideProtected(t, dir)
	if strings.HasPrefix(dir, parent) {
		t.Fatalf("spill dir %q placed under the repoRoot %q", dir, parent)
	}
	if _, err := os.Stat(filepath.Join(parent, "tmp")); !os.IsNotExist(err) {
		t.Fatalf("spill created under parent .tillr (stat err=%v)", err)
	}
}

func TestSpillNeverPlacesUnderPoolLanes(t *testing.T) {
	setFreeBytes(t, 0)
	base := isolateSpillEnv(t)
	parent := filepath.Join(base, ".pool-lanes", "lane-1", "worktree")
	dir, cleanup, err := Spill(parent)
	if err != nil {
		t.Fatalf("Spill: %v", err)
	}
	defer cleanup()
	assertOutsideProtected(t, dir)
}

func TestResolveSpillDirPrefersEnvOrderAndSkipsProtectedPaths(t *testing.T) {
	base := isolateSpillEnv(t)
	durable := filepath.Join(base, "durable")
	xdg := filepath.Join(base, "xdg")

	t.Setenv(DurableDirEnv, durable)
	t.Setenv("XDG_CACHE_HOME", xdg)
	got, err := ResolveSpillDir()
	if err != nil || got != filepath.Join(durable, "tillr-tmp") {
		t.Fatalf("ResolveSpillDir with durable = (%q, %v), want durable/tillr-tmp", got, err)
	}

	t.Setenv(SpillDirEnv, filepath.Join(base, "explicit"))
	if got, err := ResolveSpillDir(); err != nil || got != filepath.Join(base, "explicit") {
		t.Fatalf("ResolveSpillDir with %s = (%q, %v), want explicit dir", SpillDirEnv, got, err)
	}

	// A protected candidate is skipped in favour of the next usable one.
	t.Setenv(SpillDirEnv, filepath.Join(base, "repo", ".tillr", "tmp"))
	t.Setenv(DurableDirEnv, filepath.Join(base, ".pool-lanes", "x"))
	if got, err := ResolveSpillDir(); err != nil || got != filepath.Join(xdg, "tillr", "tmp") {
		t.Fatalf("ResolveSpillDir skipping protected = (%q, %v), want XDG_CACHE_HOME/tillr/tmp", got, err)
	}
}

func TestResolveSpillDirFallsBackToHomeCache(t *testing.T) {
	base := isolateSpillEnv(t)
	t.Setenv("XDG_CACHE_HOME", "")
	got, err := ResolveSpillDir()
	want := filepath.Join(base, "home", ".cache", "tillr", "tmp")
	if err != nil || got != want {
		t.Fatalf("ResolveSpillDir with no XDG = (%q, %v), want %q", got, err, want)
	}
}

func TestResolveSpillDirRefusesWhenEveryCandidateIsProtected(t *testing.T) {
	isolateSpillEnv(t)
	setFreeBytes(t, 0)
	t.Setenv(SpillDirEnv, "/w/.tillr/tmp")
	t.Setenv(DurableDirEnv, "")
	t.Setenv("XDG_CACHE_HOME", "/w/.pool-lanes/cache")
	t.Setenv("HOME", "")
	if got, err := ResolveSpillDir(); !errors.Is(err, ErrNoSpillRoot) {
		t.Fatalf("ResolveSpillDir = (%q, %v), want ErrNoSpillRoot", got, err)
	}
	if _, cleanup, err := Spill("/w"); err == nil {
		cleanup()
		t.Fatal("Spill with no usable root succeeded; want an error rather than a protected path")
	}
}

func TestMinFreeBytesReadsOverride(t *testing.T) {
	t.Setenv(MinFreeBytesEnv, "4096")
	if got := MinFreeBytes(); got != 4096 {
		t.Fatalf("MinFreeBytes() = %d, want 4096", got)
	}
	t.Setenv(MinFreeBytesEnv, "not-a-number")
	if got := MinFreeBytes(); got != defaultMinFree {
		t.Fatalf("MinFreeBytes() with bad override = %d, want default %d", got, defaultMinFree)
	}
}

func TestRunRootHonorsExplicitOverrides(t *testing.T) {
	t.Setenv(RootEnv, "/relocated/tmp")
	t.Setenv("TILLR_EPHEMERAL_DIR", "/ephemeral")
	t.Setenv("TMPDIR", "/tmp/explicit")
	if got := RunRoot(); got != "/relocated/tmp" {
		t.Fatalf("RunRoot() = %q, want per-run root", got)
	}

	t.Setenv(RootEnv, "")
	if got := RunRoot(); got != "/ephemeral" {
		t.Fatalf("RunRoot() = %q, want Tier-1 override", got)
	}

	t.Setenv("TILLR_EPHEMERAL_DIR", "")
	if got := RunRoot(); got != "/tmp/explicit" {
		t.Fatalf("RunRoot() = %q, want TMPDIR override", got)
	}
}

func TestRunRootPrefersVarTmpOnlyWithIndependentHeadroom(t *testing.T) {
	t.Setenv(RootEnv, "")
	t.Setenv("TILLR_EPHEMERAL_DIR", "")
	t.Setenv("TMPDIR", "")
	old := tempRootStatusFn
	oldWritable := writableDirFn
	t.Cleanup(func() {
		tempRootStatusFn = old
		writableDirFn = oldWritable
	})
	// Both roots are reported writable so the choice depends only on the stubbed statistics,
	// not on whether the real /tmp or /var/tmp accepts a probe file at test time.
	writableDirFn = func(string) bool { return true }

	tempRootStatusFn = func(dir string) (tempRootStatus, error) {
		if dir == "/tmp" {
			return tempRootStatus{freeBytes: 10, inodes: 100, freeInodes: 20, device: 1}, nil
		}
		return tempRootStatus{freeBytes: 20, inodes: 100, freeInodes: 30, device: 2}, nil
	}
	if got := RunRoot(); got != "/var/tmp" {
		t.Fatalf("RunRoot() = %q, want /var/tmp with more bytes and inodes", got)
	}

	tempRootStatusFn = func(dir string) (tempRootStatus, error) {
		if dir == "/tmp" {
			return tempRootStatus{freeBytes: 10, inodes: 100, freeInodes: 40, device: 1}, nil
		}
		return tempRootStatus{freeBytes: 20, inodes: 100, freeInodes: 30, device: 1}, nil
	}
	if got := RunRoot(); got != "/tmp" {
		t.Fatalf("RunRoot() = %q, want /tmp when /var/tmp is not an independent headroom win", got)
	}
}

func TestEnvSetsGoTmpDirAndShortTmpDir(t *testing.T) {
	got := Env([]string{"PATH=/bin", "GOTMPDIR=/tmp/old", "TMPDIR=/tmp/tr-1"}, "/w/.tillr/tmp/spill-1")
	want := []string{"PATH=/bin", "GOTMPDIR=/w/.tillr/tmp/spill-1", "TMPDIR=/w/.tillr/tmp/spill-1"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Env = %q, want %q", got, want)
	}
}

func TestEnvLeavesTmpDirAloneWhenTooLong(t *testing.T) {
	long := "/" + strings.Repeat("d", maxTMPDIRBytes)
	got := Env([]string{"TMPDIR=/tmp/tr-1"}, long)
	want := []string{"TMPDIR=/tmp/tr-1", "GOTMPDIR=" + long}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Env with long dir = %q, want %q", got, want)
	}
}

func TestCheckRoomAllowsRunWhenTmpHasRoom(t *testing.T) {
	setFreeBytes(t, MinFreeBytes())
	if err := CheckRoom(t.TempDir()); err != nil {
		t.Fatalf("CheckRoom with room on /tmp = %v, want nil", err)
	}
}

func TestCheckRoomAllowsRunWhenSpillRootHasRoom(t *testing.T) {
	prev := FreeSpaceFn
	FreeSpaceFn = func(dir string) (uint64, error) {
		if dir == sysTmp {
			return 0, nil
		}
		return MinFreeBytes(), nil
	}
	t.Cleanup(func() { FreeSpaceFn = prev })
	if err := CheckRoom(t.TempDir()); err != nil {
		t.Fatalf("CheckRoom with /tmp full but spill root free = %v, want nil (Spill takes over)", err)
	}
}

func TestCheckRoomRefusesRetryablyWhenNoRootHasRoom(t *testing.T) {
	setFreeBytes(t, 0)
	err := CheckRoom(t.TempDir())
	if !errors.Is(err, ErrNoRoom) {
		t.Fatalf("CheckRoom with no free space anywhere = %v, want ErrNoRoom", err)
	}
}

func TestResolveSpillDirSkipsSymlinkIntoProtectedDirs(t *testing.T) {
	base := isolateSpillEnv(t)
	store := filepath.Join(base, "workspace", ".tillr", "items", "item-1")
	pool := filepath.Join(base, "workspace", ".pool-lanes", "lane-1")
	for _, d := range []string{store, pool} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	durable := filepath.Join(base, "durable")
	t.Setenv(DurableDirEnv, durable)
	for i, target := range []string{store, pool} {
		link := filepath.Join(base, fmt.Sprintf("link-%d", i))
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		t.Setenv(SpillDirEnv, link)
		got, err := ResolveSpillDir()
		if err != nil || got != filepath.Join(durable, "tillr-tmp") {
			t.Fatalf("ResolveSpillDir with symlink to %s = (%q, %v), want durable fallback", target, got, err)
		}
	}
}

func TestResolveSpillDirSkipsDanglingAndUnwritableCandidates(t *testing.T) {
	base := isolateSpillEnv(t)
	durable := filepath.Join(base, "durable")
	t.Setenv(DurableDirEnv, durable)

	dangling := filepath.Join(base, "dangling")
	if err := os.Symlink(filepath.Join(base, "missing", ".tillr"), dangling); err != nil {
		t.Fatal(err)
	}
	t.Setenv(SpillDirEnv, dangling)
	if got, err := ResolveSpillDir(); err != nil || got != filepath.Join(durable, "tillr-tmp") {
		t.Fatalf("ResolveSpillDir with dangling symlink = (%q, %v), want durable fallback", got, err)
	}

	// A regular file where the root directory should be makes every write fail.
	blocker := filepath.Join(base, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(SpillDirEnv, filepath.Join(blocker, "root"))
	if got, err := ResolveSpillDir(); err != nil || got != filepath.Join(durable, "tillr-tmp") {
		t.Fatalf("ResolveSpillDir with unwritable %s = (%q, %v), want durable fallback", SpillDirEnv, got, err)
	}
}

func TestSpillStaysOutsideTillrWhenRepoRootIsInItemStore(t *testing.T) {
	setFreeBytes(t, 0)
	base := isolateSpillEnv(t)
	repo := filepath.Join(base, "workspace", ".tillr", "items", "item-1", "worktree")
	t.Setenv(SpillDirEnv, filepath.Join(base, "spill"))
	dir, cleanup, err := Spill(repo)
	if err != nil {
		t.Fatalf("Spill(%q): %v", repo, err)
	}
	defer cleanup()
	assertOutsideProtected(t, dir)
	if !strings.HasPrefix(dir, filepath.Join(base, "spill")+string(os.PathSeparator)) {
		t.Fatalf("spill dir %q not under the resolved spill root", dir)
	}
}

func TestRunRootStaysOnTmpWhenVarTmpNotWritable(t *testing.T) {
	t.Setenv(RootEnv, "")
	t.Setenv("TILLR_EPHEMERAL_DIR", "")
	t.Setenv("TMPDIR", "")
	oldStatus := tempRootStatusFn
	oldWritable := writableDirFn
	t.Cleanup(func() {
		tempRootStatusFn = oldStatus
		writableDirFn = oldWritable
	})
	tempRootStatusFn = func(dir string) (tempRootStatus, error) {
		if dir == "/tmp" {
			return tempRootStatus{freeBytes: 10, inodes: 100, freeInodes: 20, device: 1}, nil
		}
		return tempRootStatus{freeBytes: 20, inodes: 100, freeInodes: 30, device: 2}, nil
	}
	writableDirFn = func(dir string) bool { return dir != "/var/tmp" }
	if got := RunRoot(); got != "/tmp" {
		t.Fatalf("RunRoot() = %q, want /tmp when /var/tmp is not writable", got)
	}
}
