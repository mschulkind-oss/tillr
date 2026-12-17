package tmpspill

import (
	"errors"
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

func TestSpillCreatesDirUnderParentAndCleansUp(t *testing.T) {
	setFreeBytes(t, 0)
	parent := t.TempDir()
	dir, cleanup, err := Spill(parent)
	if err != nil {
		t.Fatalf("Spill: %v", err)
	}
	if !strings.HasPrefix(dir, filepath.Join(parent, ".tillr", "tmp")+string(os.PathSeparator)) {
		t.Fatalf("spill dir %q is not under %s", dir, filepath.Join(parent, ".tillr", "tmp"))
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("spill dir %q not created: %v", dir, err)
	}
	cleanup()
	if _, err := os.Stat(filepath.Join(parent, ".tillr")); !os.IsNotExist(err) {
		t.Fatalf("spill parent .tillr survived cleanup (stat err=%v)", err)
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

func TestRunRootHonorsRootEnv(t *testing.T) {
	t.Setenv(RootEnv, "/relocated/tmp")
	if got := RunRoot(); got != "/relocated/tmp" {
		t.Fatalf("RunRoot() = %q, want relocated root", got)
	}
	t.Setenv(RootEnv, "")
	if got := RunRoot(); got != "/tmp" {
		t.Fatalf("RunRoot() with no override = %q, want /tmp", got)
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
