package procguard

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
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
	for _, kept := range []string{liveTC, liveTH, liveTR, foreignTC, unrelated, noSeq, badPID, regFile, symPath, symTarget} {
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

func TestPIDNamespaceTargetIsNested(t *testing.T) {
	t.Parallel()
	if pidNamespaceTargetIsNested(rootPIDNamespaceTarget) {
		t.Fatalf("root PID namespace target %q should not be treated as nested", rootPIDNamespaceTarget)
	}
	if !pidNamespaceTargetIsNested("pid:[4026533498]") {
		t.Fatalf("non-root PID namespace target must be treated as nested")
	}
	if pidNamespaceTargetIsNested("") || pidNamespaceTargetIsNested("mnt:[4026531840]") {
		t.Fatalf("non-pid namespace target should not be treated as nested")
	}
}

func TestInNestedPIDNamespaceDetectsNonRootNSLinkEvenWithSingleNSpid(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	nsLink := filepath.Join(dir, "pid")
	if err := os.Symlink("pid:[4026533498]", nsLink); err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(dir, "status")
	if err := os.WriteFile(statusPath, []byte("Name:\tgo\nNSpid:\t42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !inNestedPIDNamespace(nsLink, statusPath) {
		t.Fatalf("expected non-root /proc/self/ns/pid symlink to be detected as nested even with single NSpid column")
	}

	rootLink := filepath.Join(dir, "pid-root")
	if err := os.Symlink(rootPIDNamespaceTarget, rootLink); err != nil {
		t.Fatal(err)
	}
	if inNestedPIDNamespace(rootLink, statusPath) {
		t.Fatalf("expected root /proc/self/ns/pid symlink with single NSpid column not to be treated as nested")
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
