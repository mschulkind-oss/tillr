package procguard

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestSweepStaleTmpDirsRemovesDeadOwnedLeavesLiveAndForeign(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	procRoot := t.TempDir()
	const myUID = 1000
	const foreignUID = 2000

	livePID := 4242
	deadPID := 999991
	if err := os.Mkdir(filepath.Join(procRoot, strconv.Itoa(livePID)), 0o755); err != nil {
		t.Fatal(err)
	}

	mustMkdirWithFile := func(name string) string {
		dir := filepath.Join(tmpRoot, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "artifact.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	deadTC := mustMkdirWithFile("tc-" + strconv.Itoa(deadPID) + "-1")
	deadTH := mustMkdirWithFile("th-" + strconv.Itoa(deadPID) + "-2")
	deadTR := mustMkdirWithFile("tr-" + strconv.Itoa(deadPID) + "-3")
	staleTime := time.Now().Add(-scopedTmpLegacyGrace - time.Minute)
	for _, dir := range []string{deadTC, deadTH, deadTR} {
		if err := os.Chtimes(dir, staleTime, staleTime); err != nil {
			t.Fatal(err)
		}
	}
	freshUnlockedDeadTC := mustMkdirWithFile("tc-" + strconv.Itoa(deadPID) + "-fresh")
	liveTC := mustMkdirWithFile("tc-" + strconv.Itoa(livePID) + "-1")
	liveTH := mustMkdirWithFile("th-" + strconv.Itoa(livePID) + "-2")
	liveTR := mustMkdirWithFile("tr-" + strconv.Itoa(livePID) + "-3")
	foreignName := "tc-" + strconv.Itoa(deadPID) + "-foreign"
	foreignTC := mustMkdirWithFile(foreignName)
	unrelated := mustMkdirWithFile("other-" + strconv.Itoa(deadPID) + "-1")
	noSeq := mustMkdirWithFile("tc-" + strconv.Itoa(deadPID))
	badPID := mustMkdirWithFile("tc-notapid-1")

	regFile := filepath.Join(tmpRoot, "tr-"+strconv.Itoa(deadPID)+"-file")
	if err := os.WriteFile(regFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	symTarget := mustMkdirWithFile("keep-target")
	symPath := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(deadPID)+"-sym")
	if err := os.Symlink(symTarget, symPath); err != nil {
		t.Fatal(err)
	}

	ownerUID := func(info os.FileInfo) (int, bool) {
		if info.Name() == foreignName {
			return foreignUID, true
		}
		return myUID, true
	}

	if err := SweepStaleTmpDirsWith(tmpRoot, procRoot, myUID, ownerUID); err != nil {
		t.Fatalf("SweepStaleTmpDirsWith: %v", err)
	}

	for _, removed := range []string{deadTC, deadTH, deadTR} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("dead-PID dir %q still exists (err=%v)", removed, err)
		}
	}
	for _, kept := range []string{freshUnlockedDeadTC, liveTC, liveTH, liveTR, foreignTC, unrelated, noSeq, badPID, regFile, symPath, symTarget} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("expected %q to remain untouched, got stat err=%v", kept, err)
		}
	}
}

func TestSweepStaleTmpDirsRealProcLeavesCurrentPID(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	liveDir := filepath.Join(tmpRoot, "th-"+strconv.Itoa(os.Getpid())+"-1")
	if err := os.Mkdir(liveDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SweepStaleTmpDirs(tmpRoot); err != nil {
		t.Fatalf("SweepStaleTmpDirs: %v", err)
	}
	if _, err := os.Stat(liveDir); err != nil {
		t.Fatalf("expected live current-PID dir %q to remain, got err=%v", liveDir, err)
	}
}

func TestSweepStaleTmpDirsSkipsInsideWorkerRun(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "run-test-worker-1")
	tmpRoot := t.TempDir()
	outerDir := filepath.Join(tmpRoot, "tc-99999999-1")
	if err := os.Mkdir(outerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SweepStaleTmpDirs(tmpRoot); err != nil {
		t.Fatalf("SweepStaleTmpDirs: %v", err)
	}
	if _, err := os.Stat(outerDir); err != nil {
		t.Fatalf("expected outer-namespace dir %q to remain untouched inside worker run, got err=%v", outerDir, err)
	}
}

func TestSweepStaleTmpDirsSkipsInsideFakeSandbox(t *testing.T) {
	t.Setenv("TILLR_FAKE_STATE_DIR", "/tmp/fake-state")
	tmpRoot := t.TempDir()
	outerDir := filepath.Join(tmpRoot, "tc-99999999-1")
	if err := os.Mkdir(outerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SweepStaleTmpDirs(tmpRoot); err != nil {
		t.Fatalf("SweepStaleTmpDirs: %v", err)
	}
	if _, err := os.Stat(outerDir); err != nil {
		t.Fatalf("expected outer-namespace dir %q to remain untouched inside scenario sandbox, got err=%v", outerDir, err)
	}
}

func TestSweepStaleTmpDirsSkipsWhenRunTmpDirConfinedOrDisabled(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  string
		val  string
	}{
		{name: "run_tmpdir", env: "TILLR_RUN_TMPDIR", val: "/tmp/tc-99999999-1"},
		{name: "confined_pid_ns", env: "TILLR_CONFINED_PID_NS", val: "1"},
		{name: "no_tmp_sweep", env: "TILLR_NO_TMP_SWEEP", val: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TILLR_RUN_ID", "")
			t.Setenv("TILLR_RUN_TMPDIR", "")
			t.Setenv("TILLR_CONFINED_PID_NS", "")
			t.Setenv("TILLR_NO_TMP_SWEEP", "")
			t.Setenv("TILLR_FAKE_STATE_DIR", "")
			t.Setenv(tc.env, tc.val)

			tmpRoot := t.TempDir()
			outerDir := filepath.Join(tmpRoot, "tc-99999999-1")
			if err := os.Mkdir(outerDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := SweepStaleTmpDirs(tmpRoot); err != nil {
				t.Fatalf("SweepStaleTmpDirs: %v", err)
			}
			if _, err := os.Stat(outerDir); err != nil {
				t.Fatalf("expected outer-namespace dir %q to remain untouched with %s=%q, got err=%v", outerDir, tc.env, tc.val, err)
			}
		})
	}
}

func TestSweepStaleTmpDirsSingleColumnContainerSweepsDeadAndLeavesLive(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	t.Setenv("TILLR_RUN_TMPDIR", "")
	t.Setenv("TILLR_CONFINED_PID_NS", "")
	t.Setenv("TILLR_NO_TMP_SWEEP", "")
	t.Setenv("TILLR_FAKE_STATE_DIR", "")

	tmpRoot := t.TempDir()
	procRoot := t.TempDir()
	const livePID = 4242
	const deadPID = 999991
	if err := os.Mkdir(filepath.Join(procRoot, strconv.Itoa(livePID)), 0o755); err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(statusPath, []byte("Name:\ttillr-drain\nNSpid:\t42\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deadTC := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(deadPID)+"-1")
	deadTH := filepath.Join(tmpRoot, "th-"+strconv.Itoa(deadPID)+"-2")
	deadTR := filepath.Join(tmpRoot, "tr-"+strconv.Itoa(deadPID)+"-3")
	liveTC := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(livePID)+"-1")
	staleTime := time.Now().Add(-scopedTmpLegacyGrace - time.Minute)
	for _, dir := range []string{deadTC, deadTH, deadTR, liveTC} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, staleTime, staleTime); err != nil {
			t.Fatal(err)
		}
	}

	if err := sweepStaleTmpDirs(tmpRoot, statusPath, procRoot); err != nil {
		t.Fatalf("sweepStaleTmpDirs: %v", err)
	}
	for _, removed := range []string{deadTC, deadTH, deadTR} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("dead-PID dir %q still exists (err=%v)", removed, err)
		}
	}
	if _, err := os.Stat(liveTC); err != nil {
		t.Fatalf("expected live-PID dir %q to remain untouched, got err=%v", liveTC, err)
	}
}

func TestSweepStaleTmpDirsMultiColumnNestedSkips(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	t.Setenv("TILLR_RUN_TMPDIR", "")
	t.Setenv("TILLR_CONFINED_PID_NS", "")
	t.Setenv("TILLR_NO_TMP_SWEEP", "")
	t.Setenv("TILLR_FAKE_STATE_DIR", "")

	tmpRoot := t.TempDir()
	procRoot := t.TempDir()
	statusPath := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(statusPath, []byte("Name:\tgo\nNSpid:\t12345\t42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outerDir := filepath.Join(tmpRoot, "tc-999991-1")
	if err := os.Mkdir(outerDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := sweepStaleTmpDirs(tmpRoot, statusPath, procRoot); err != nil {
		t.Fatalf("sweepStaleTmpDirs: %v", err)
	}
	if _, err := os.Stat(outerDir); err != nil {
		t.Fatalf("expected outer-namespace dir %q to remain untouched in nested PID namespace, got err=%v", outerDir, err)
	}
}

func TestStatusHasNestedPIDNamespace(t *testing.T) {
	t.Parallel()
	if statusHasNestedPIDNamespace("Name:\ttillr-drain\nNSpid:\t12345\n") {
		t.Fatalf("single NSpid should not be treated as nested")
	}
	if !statusHasNestedPIDNamespace("Name:\tgo\nNSpid:\t12345\t42\n") {
		t.Fatalf("two NSpid columns must be treated as nested PID namespace")
	}
}

func TestSweepStaleTmpDirsReapsStaleGoBuildAndPreservesLiveAndRecent(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	procRoot := t.TempDir()
	const myUID = 1000
	const foreignUID = 2000

	now := time.Now()
	oldTime := now.Add(-goBuildGracePeriod - time.Minute)
	recentTime := now.Add(-goBuildGracePeriod + time.Minute)

	mustMkdirWithFile := func(name string, modTime time.Time) string {
		dir := filepath.Join(tmpRoot, name)
		if err := os.MkdirAll(filepath.Join(dir, "b001", "exe"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "b001", "pkg.a"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, modTime, modTime); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	staleDir := mustMkdirWithFile("go-build1", oldTime)
	staleDir2 := mustMkdirWithFile("go-build999", oldTime)
	recentDir := mustMkdirWithFile("go-build-recent", recentTime)
	liveCwdDir := mustMkdirWithFile("go-build-cwd", oldTime)
	liveExeDir := mustMkdirWithFile("go-build-exe", oldTime)
	liveFdDir := mustMkdirWithFile("go-build10", oldTime)
	foreignName := "go-build-foreign"
	foreignDir := mustMkdirWithFile(foreignName, oldTime)

	regFile := filepath.Join(tmpRoot, "go-build-file")
	if err := os.WriteFile(regFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(regFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	symTarget := mustMkdirWithFile("keep-go-build-target", oldTime)
	symPath := filepath.Join(tmpRoot, "go-build-sym")
	if err := os.Symlink(symTarget, symPath); err != nil {
		t.Fatal(err)
	}

	// Process 101: cwd inside liveCwdDir.
	pid101 := filepath.Join(procRoot, "101")
	if err := os.MkdirAll(filepath.Join(pid101, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(liveCwdDir, "b001"), filepath.Join(pid101, "cwd")); err != nil {
		t.Fatal(err)
	}

	// Process 102: exe inside liveExeDir (with " (deleted)" suffix).
	pid102 := filepath.Join(procRoot, "102")
	if err := os.MkdirAll(filepath.Join(pid102, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(liveExeDir, "b001", "exe", "pkg.test")+" (deleted)", filepath.Join(pid102, "exe")); err != nil {
		t.Fatal(err)
	}

	// Process 103: open fd inside liveFdDir ("go-build10" must not protect "go-build1").
	pid103 := filepath.Join(procRoot, "103")
	if err := os.MkdirAll(filepath.Join(pid103, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(liveFdDir, "b001", "pkg.a"), filepath.Join(pid103, "fd", "3")); err != nil {
		t.Fatal(err)
	}

	ownerUID := func(info os.FileInfo) (int, bool) {
		if info.Name() == foreignName {
			return foreignUID, true
		}
		return myUID, true
	}

	if err := sweepStaleTmpDirsWith(tmpRoot, procRoot, myUID, ownerUID, now, goBuildGracePeriod); err != nil {
		t.Fatalf("sweepStaleTmpDirsWith: %v", err)
	}

	for _, removed := range []string{staleDir, staleDir2} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("stale go-build dir %q still exists (err=%v)", removed, err)
		}
	}
	for _, kept := range []string{recentDir, liveCwdDir, liveExeDir, liveFdDir, foreignDir, regFile, symPath, symTarget} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("expected %q to remain untouched, got lstat err=%v", kept, err)
		}
	}
}

func TestSweepStaleTmpDirsRealProcPreservesOpenFDGoBuild(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	activeDir := filepath.Join(tmpRoot, "go-build-active-fd")
	if err := os.Mkdir(activeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(activeDir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	staleDir := filepath.Join(tmpRoot, "go-build-orphaned")
	if err := os.Mkdir(staleDir, 0o700); err != nil {
		t.Fatal(err)
	}

	oldTime := time.Now().Add(-goBuildGracePeriod - time.Minute)
	if err := os.Chtimes(activeDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(staleDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	if err := SweepStaleTmpDirsWith(tmpRoot, "/proc", os.Getuid(), nil); err != nil {
		t.Fatalf("SweepStaleTmpDirsWith: %v", err)
	}
	if _, err := os.Stat(activeDir); err != nil {
		t.Fatalf("expected active go-build dir %q with open fd to remain, got err=%v", activeDir, err)
	}
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected orphaned go-build dir %q to be removed, got err=%v", staleDir, err)
	}
}

func TestSweepStaleTmpDirsMissingProcRootDoesNotReapGoBuild(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	missingProc := filepath.Join(t.TempDir(), "missing-proc")
	staleDir := filepath.Join(tmpRoot, "go-build-orphan")
	if err := os.Mkdir(staleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	oldTime := now.Add(-goBuildGracePeriod - time.Minute)
	if err := os.Chtimes(staleDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	err := sweepStaleTmpDirsWith(tmpRoot, missingProc, os.Getuid(), nil, now, goBuildGracePeriod)
	if err == nil {
		t.Fatalf("expected error when procRoot does not exist")
	}
	if _, statErr := os.Stat(staleDir); statErr != nil {
		t.Fatalf("expected %q to remain when procRoot cannot be read, got err=%v", staleDir, statErr)
	}
}

func TestSweepStaleTmpDirsReapsStaleDrainAndRollDirsAndPreservesLiveAndRecent(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	procRoot := t.TempDir()
	const myUID = 1000
	const foreignUID = 2000

	now := time.Now()
	oldTime := now.Add(-goBuildGracePeriod - time.Minute)
	recentTime := now.Add(-goBuildGracePeriod + time.Minute)

	mustMkdirWithFile := func(name string, modTime time.Time) string {
		dir := filepath.Join(tmpRoot, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tillr-drain"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, modTime, modTime); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	staleBin := mustMkdirWithFile("tillr-drain-bin-1234", oldTime)
	staleLostWorker := mustMkdirWithFile("roll-lost-worker-5678", oldTime)
	staleShared := mustMkdirWithFile("tillr-drain-shared-9012", oldTime)

	recentBin := mustMkdirWithFile("tillr-drain-bin-recent", recentTime)
	recentLostWorker := mustMkdirWithFile("roll-lost-worker-recent", recentTime)
	recentShared := mustMkdirWithFile("tillr-drain-shared-recent", recentTime)

	liveExeBin := mustMkdirWithFile("tillr-drain-bin-live-exe", oldTime)
	liveCwdLostWorker := mustMkdirWithFile("roll-lost-worker-live-cwd", oldTime)
	liveFdShared := mustMkdirWithFile("tillr-drain-shared-live-fd", oldTime)

	foreignName := "tillr-drain-bin-foreign"
	foreignBin := mustMkdirWithFile(foreignName, oldTime)
	noDash := mustMkdirWithFile("tillr-drain-bin", oldTime)

	regFile := filepath.Join(tmpRoot, "roll-lost-worker-file")
	if err := os.WriteFile(regFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(regFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	symTarget := mustMkdirWithFile("keep-shared-target", oldTime)
	symPath := filepath.Join(tmpRoot, "tillr-drain-shared-sym")
	if err := os.Symlink(symTarget, symPath); err != nil {
		t.Fatal(err)
	}

	// Process 201: exe inside liveExeBin.
	pid201 := filepath.Join(procRoot, "201")
	if err := os.MkdirAll(filepath.Join(pid201, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(liveExeBin, "tillr-drain"), filepath.Join(pid201, "exe")); err != nil {
		t.Fatal(err)
	}

	// Process 202: cwd inside liveCwdLostWorker.
	pid202 := filepath.Join(procRoot, "202")
	if err := os.MkdirAll(filepath.Join(pid202, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(liveCwdLostWorker, filepath.Join(pid202, "cwd")); err != nil {
		t.Fatal(err)
	}

	// Process 203: open fd inside liveFdShared.
	pid203 := filepath.Join(procRoot, "203")
	if err := os.MkdirAll(filepath.Join(pid203, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(liveFdShared, "tillr-drain"), filepath.Join(pid203, "fd", "4")); err != nil {
		t.Fatal(err)
	}

	ownerUID := func(info os.FileInfo) (int, bool) {
		if info.Name() == foreignName {
			return foreignUID, true
		}
		return myUID, true
	}

	if err := sweepStaleTmpDirsWith(tmpRoot, procRoot, myUID, ownerUID, now, goBuildGracePeriod); err != nil {
		t.Fatalf("sweepStaleTmpDirsWith: %v", err)
	}

	for _, removed := range []string{staleBin, staleLostWorker, staleShared} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("stale dir %q still exists (err=%v)", removed, err)
		}
	}
	for _, kept := range []string{
		recentBin, recentLostWorker, recentShared,
		liveExeBin, liveCwdLostWorker, liveFdShared,
		foreignBin, noDash, regFile, symPath, symTarget,
	} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("expected %q to remain untouched, got lstat err=%v", kept, err)
		}
	}
}

func TestSweepStaleTmpDirsPreservesFlockedDirAcrossPIDNamespaces(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	procRoot := t.TempDir()
	const myUID = 1000
	const foreignPID = 999999

	// Simulates a live check/gate running inside a nested PID namespace whose
	// inner PID does not exist in outer /proc, even when mtime is old.
	flockedDir := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(foreignPID)+"-1")
	if err := os.Mkdir(flockedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockFile, err := os.OpenFile(filepath.Join(flockedDir, tmpLiveLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}
	staleTime := time.Now().Add(-time.Hour)
	if err := os.Chtimes(flockedDir, staleTime, staleTime); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}

	// Backwards compatibility: legacy .lock held by an older binary is also preserved.
	legacyLockedDir := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(foreignPID)+"-legacy-locked")
	if err := os.Mkdir(legacyLockedDir, 0o700); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}
	legacyLockFile, err := os.OpenFile(filepath.Join(legacyLockedDir, tmpLegacyLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}
	defer legacyLockFile.Close()
	if err := syscall.Flock(int(legacyLockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}

	// Unlocked lockfile (crashed owner): reclaimed immediately even with fresh mtime.
	unlockedDir := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(foreignPID)+"-2")
	if err := os.Mkdir(unlockedDir, 0o700); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unlockedDir, tmpLiveLockName), nil, 0o600); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}

	// Legacy unlocked dir (no lockfile): preserved while recent, reclaimed once stale.
	legacyRecentDir := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(foreignPID)+"-3")
	if err := os.Mkdir(legacyRecentDir, 0o700); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}
	legacyStaleDir := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(foreignPID)+"-4")
	if err := os.Mkdir(legacyStaleDir, 0o700); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}
	if err := os.Chtimes(legacyStaleDir, staleTime, staleTime); err != nil {
		_ = lockFile.Close()
		t.Fatal(err)
	}

	ownerUID := func(os.FileInfo) (int, bool) { return myUID, true }
	if err := SweepStaleTmpDirsWith(tmpRoot, procRoot, myUID, ownerUID); err != nil {
		_ = lockFile.Close()
		t.Fatalf("SweepStaleTmpDirsWith (while locked): %v", err)
	}

	for _, kept := range []string{flockedDir, legacyLockedDir, legacyRecentDir} {
		if _, err := os.Stat(kept); err != nil {
			_ = lockFile.Close()
			t.Fatalf("expected %q to remain untouched while locked/recent, got err=%v", kept, err)
		}
	}
	for _, removed := range []string{unlockedDir, legacyStaleDir} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			_ = lockFile.Close()
			t.Fatalf("expected %q to be removed, got err=%v", removed, err)
		}
	}

	// Release/close the lock on flockedDir and confirm SweepStaleTmpDirsWith reclaims it cleanly.
	if err := lockFile.Close(); err != nil {
		t.Fatalf("close lockFile: %v", err)
	}
	if err := os.Chtimes(flockedDir, time.Now(), time.Now()); err != nil {
		t.Fatalf("touch flockedDir: %v", err)
	}
	// Closing lockFile drops this process's descriptor, but a sibling parallel test's
	// fork can hold a copy of it until that child execs, keeping the flock held for a
	// moment. Sweep again until the last copy is gone.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := SweepStaleTmpDirsWith(tmpRoot, procRoot, myUID, ownerUID); err != nil {
			t.Fatalf("SweepStaleTmpDirsWith (after unlock): %v", err)
		}
		_, err := os.Stat(flockedDir)
		if os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %q to be reclaimed after lock release, got err=%v", flockedDir, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSweepStaleTmpDirsKeepsLockedScopedDirWithDeadOwner(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	procRoot := t.TempDir()
	const myUID = 1000
	ownerUID := func(os.FileInfo) (int, bool) { return myUID, true }

	dir := filepath.Join(tmpRoot, "tc-"+strconv.Itoa(999992)+"-1")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, tmpLiveLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	staleTime := time.Now().Add(-scopedTmpLegacyGrace - time.Minute)
	if err := os.Chtimes(dir, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}
	if err := sweepStaleTmpDirsWith(tmpRoot, procRoot, myUID, ownerUID, time.Now(), goBuildGracePeriod); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("live-locked scoped dir was reaped: %v", err)
	}
}

func TestSweepStaleTmpDirsKeepsScopedDirWhoseOwnerIsAliveWithoutLock(t *testing.T) {
	t.Parallel()
	tmpRoot := t.TempDir()
	procRoot := t.TempDir()
	const myUID = 1000
	ownerUID := func(os.FileInfo) (int, bool) { return myUID, true }
	pid := 4343
	if err := os.Mkdir(filepath.Join(procRoot, strconv.Itoa(pid)), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tmpRoot, "th-"+strconv.Itoa(pid)+"-2")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleTime := time.Now().Add(-scopedTmpLegacyGrace - time.Minute)
	if err := os.Chtimes(dir, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}
	if err := sweepStaleTmpDirsWith(tmpRoot, procRoot, myUID, ownerUID, time.Now(), goBuildGracePeriod); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("scoped dir of a live owner was reaped: %v", err)
	}
}
