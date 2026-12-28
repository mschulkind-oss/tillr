package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func captureDispatch(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	code := dispatch(args)
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	outBytes, _ := io.ReadAll(outR)
	errBytes, _ := io.ReadAll(errR)
	outR.Close()
	errR.Close()
	return code, string(outBytes), string(errBytes)
}

func TestStandaloneRunningAgentLimitUsesStoredZeroThenLaneCount(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.OrdinaryLanes, 0, "test", time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if got, err := standaloneRunningAgentLimit(ctx, storePath); err != nil || got != 0 {
		t.Fatalf("stored zero limit = (%d, %v), want (0, nil)", got, err)
	}
}

func TestGCFaceUsageAndExecution(t *testing.T) {
	// A lane worker sets TILLR_SCRATCH_DIR, which moves the loop directory gc
	// scans away from <root>/.tillr/loop and hides the fixture run below.
	// Clear it so the test checks the repository-local layout it builds.
	t.Setenv("TILLR_SCRATCH_DIR", "")
	code, out, _ := captureDispatch(t, "gc", "--help")
	if code != record.ExitOK || !strings.Contains(out, "-dry-run") || !strings.Contains(out, "-retain-age") {
		t.Fatalf("gc --help = (%d, %q), want exit 0 with flags", code, out)
	}

	code, _, errOut := captureDispatch(t, "gc")
	if code != record.ExitUsage || !strings.Contains(errOut, "needs --root") {
		t.Fatalf("gc (no args) = (%d, %q), want exit %d", code, errOut, record.ExitUsage)
	}

	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	runDir := filepath.Join(root, ".tillr", "loop", "run-stale-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "out.log"), []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(runDir, old, old); err != nil {
		t.Fatal(err)
	}

	code, out, errOut = captureDispatch(t, "gc", "--root", root, "--dry-run", "--json")
	if code != record.ExitOK {
		t.Fatalf("gc --dry-run --json failed (%d): %s", code, errOut)
	}
	var dryRep dirgc.Report
	if err := json.Unmarshal([]byte(out), &dryRep); err != nil {
		t.Fatalf("decoding dry-run json: %v\n%s", err, out)
	}
	if !dryRep.DryRun || len(dryRep.PrunedLoopRuns) != 1 {
		t.Fatalf("dryRep = %+v, want dry_run=true and 1 pruned loop run", dryRep)
	}
	if _, err := os.Stat(runDir); err != nil {
		t.Fatalf("dry-run deleted %s", runDir)
	}

	code, out, errOut = captureDispatch(t, "gc", "--root", root, "--retain-age", "7d")
	if code != record.ExitOK || !strings.Contains(out, "pruned 0 lane dir(s), 0 terminal artifact(s), 1 loop run dir(s)") {
		t.Fatalf("gc run = (%d, %q, %q)", code, out, errOut)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be pruned, stat err=%v", runDir, err)
	}
}

func gcChildFixture(t *testing.T) (root, storePath, lane, scratch string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("marked process detection uses Linux /proc")
	}
	// Clear the durable root so gc neither sweeps real durable worktrees nor scans
	// the host's roll dirs when this test runs inside a YOLO jail.
	t.Setenv("YOLO_DURABLE_DIR", "")
	root = t.TempDir()
	storePath = filepath.Join(root, ".tillr", "state.db")
	lane = filepath.Join(root, ".tillr", "items", "item-child")
	scratch = filepath.Join(lane, "scratch", "run-item-child-a1-n1")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return root, storePath, lane, scratch
}

func TestGCFaceReportsProcessScanFailure(t *testing.T) {
	root, _, _, scratch := gcChildFixture(t)
	orig := procguard.ProcessStoreIdentity
	procguard.ProcessStoreIdentity = func(string) (string, error) { return "", os.ErrPermission }
	t.Cleanup(func() { procguard.ProcessStoreIdentity = orig })

	code, out, errOut := captureDispatch(t, "gc", "--root", root, "--retain-age", "0", "--json")
	var rep dirgc.Report
	if code != record.ExitOK || json.Unmarshal([]byte(out), &rep) != nil || len(rep.Errors) != 1 || !strings.Contains(rep.Errors[0], os.ErrPermission.Error()) {
		t.Fatalf("gc = (%d, %q, %q), want one probe error", code, out, errOut)
	}
	if _, err := os.Stat(scratch); err != nil {
		t.Fatalf("gc removed scratch after scan failure: %v", err)
	}
}

func TestGCFaceKeepsMarkedChildUntilExit(t *testing.T) {
	root, storePath, lane, scratch := gcChildFixture(t)
	child := exec.Command("sh", "-c", `printf ready; read -r release || exit 0`)
	child.Dir = scratch
	child.Env = []string{"TILLR_RUN_ID=" + filepath.Base(scratch), "TILLR_LOOP_STORE=" + storePath}
	release, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	ready, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = release.Close()
			_ = child.Wait()
		}
	})
	var buf [5]byte
	if _, err := io.ReadFull(ready, buf[:]); err != nil || string(buf[:]) != "ready" {
		t.Fatalf("child readiness = %q, err = %v", buf, err)
	}

	gc := func(extra ...string) dirgc.Report {
		t.Helper()
		args := []string{"gc", "--root", root, "--retain-age", "0", "--json"}
		code, out, errOut := captureDispatch(t, append(args, extra...)...)
		var rep dirgc.Report
		if code != record.ExitOK || json.Unmarshal([]byte(out), &rep) != nil || len(rep.Errors) != 0 {
			t.Fatalf("gc = (%d, %q, %q)", code, out, errOut)
		}
		return rep
	}
	for i, rep := range []dirgc.Report{gc("--dry-run"), gc()} {
		if rep.DryRun != (i == 0) || len(rep.Skipped) != 1 || rep.Skipped[0].Path != lane || rep.Skipped[0].Reason != "live-process" {
			t.Errorf("expected live-process skip: %+v", rep)
		}
		if len(rep.PrunedLanes) != 0 || len(rep.PrunedScratch) != 0 {
			t.Errorf("gc selected live child's directory: %+v", rep)
		}
	}
	if _, err := os.Stat(scratch); err != nil {
		t.Fatalf("gc removed live child's scratch: %v", err)
	}
	// A child may exit between two directory checks in the same sweep.
	check := drain.LiveChildProcessChecker(storePath, func(err error) { t.Fatal(err) })
	if !check(lane) {
		t.Fatal("snapshot missed live child")
	}
	if err := release.Close(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if check(lane) {
		t.Fatal("snapshot still protected exited child")
	}
	rep := gc()
	if _, err := os.Stat(lane); !os.IsNotExist(err) || len(rep.PrunedLanes) != 1 {
		t.Fatalf("expected cleanup after child exit, stat err = %v, report = %+v", err, rep)
	}
}

func TestGCFaceRollAndDurableWorktreeRootFlags(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("marked process detection uses Linux /proc")
	}
	t.Setenv("YOLO_DURABLE_DIR", "")
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	rollRoot := t.TempDir()
	staleRoll := filepath.Join(rollRoot, "tillr-roll-stale")
	freshRoll := filepath.Join(rollRoot, "tillr-roll-fresh")
	for _, d := range []string{staleRoll, freshRoll} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(staleRoll, old, old); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := captureDispatch(t, "gc", "--root", root, "--roll-root", rollRoot, "--json")
	if code != record.ExitOK {
		t.Fatalf("gc --roll-root --json = (%d, %s)", code, errOut)
	}
	var rep dirgc.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("decoding gc json: %v\n%s", err, out)
	}
	if len(rep.PrunedRollDirs) != 1 || rep.PrunedRollDirs[0].Path != staleRoll {
		t.Fatalf("PrunedRollDirs = %+v, want only %s", rep.PrunedRollDirs, staleRoll)
	}
	if _, err := os.Stat(staleRoll); !os.IsNotExist(err) {
		t.Fatalf("stale roll dir still present: %v", err)
	}
	if _, err := os.Stat(freshRoll); err != nil {
		t.Fatalf("fresh roll dir was removed: %v", err)
	}

	// A non-git root for --durable-worktree-root must fail closed without error exit.
	durable := t.TempDir()
	code, _, errOut = captureDispatch(t, "gc", "--root", root, "--durable-worktree-root", durable, "--dry-run", "--json")
	if code != record.ExitOK {
		t.Fatalf("gc --durable-worktree-root = (%d, %s)", code, errOut)
	}
}
