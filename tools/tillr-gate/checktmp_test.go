package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func tcDirs(t *testing.T) map[string]bool {
	t.Helper()
	m, _ := filepath.Glob("/tmp/tc-" + strconv.Itoa(os.Getpid()) + "-*")
	out := map[string]bool{}
	for _, p := range m {
		out[p] = true
	}
	return out
}

func TestCheckPrivateTmpIsRemovedAndNodeCacheDisabled(t *testing.T) {
	t.Setenv("TILLR_RUN_TMPDIR", "")
	dir := scratch(t, "checktmp")
	probe := filepath.Join(dir, "probe")
	script := `echo "$TMPDIR" > ` + probe + `; [ "$TMPDIR" = "$GOTMPDIR" ] || exit 3; [ "$NODE_DISABLE_COMPILE_CACHE" = 1 ] || exit 4
mkdir -p "$TMPDIR/a/b"; echo x > "$TMPDIR/a/b/f"; echo y > "$GOTMPDIR/g"; test -s "$TMPDIR/g" || exit 5
if command -v node >/dev/null; then node -e 'require("node:module").enableCompileCache()'; fi`
	before := tcDirs(t)
	cacheBefore, _ := filepath.Glob("/tmp/node-compile-cache*")
	got := runCheck(PlanCheck{CheckID: "tmp", Scope: "change", Command: []string{"sh", "-c", script}}, dir, dir, 0)
	if got.Result != ResultPass {
		t.Fatalf("check: %+v", got)
	}
	body, _ := os.ReadFile(probe)
	tmp := strings.TrimSpace(string(body))
	if !strings.HasPrefix(tmp, "/tmp/tc-") {
		t.Fatalf("TMPDIR = %q", tmp)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("private tmp left behind: %v", err)
	}
	if after := tcDirs(t); len(after) != len(before) {
		t.Fatalf("tc dirs left: %v", after)
	}
	if cacheAfter, _ := filepath.Glob("/tmp/node-compile-cache*"); len(cacheAfter) != len(cacheBefore) {
		t.Fatalf("node compile cache created: %v", cacheAfter)
	}
}

func TestCheckEnvOverrideKeepsExplicitTmp(t *testing.T) {
	dir := scratch(t, "checktmp-override")
	out := filepath.Join(dir, "out")
	got := runCheck(PlanCheck{CheckID: "o", Scope: "change", Env: map[string]string{"TMPDIR": dir},
		Command: []string{"sh", "-c", `echo "$TMPDIR" > ` + out}}, dir, dir, 0)
	body, _ := os.ReadFile(out)
	if got.Result != ResultPass || strings.TrimSpace(string(body)) != dir {
		t.Fatalf("override lost: %+v %q", got, body)
	}
}

func TestCanceledCheckRemovesPrivateTmp(t *testing.T) {
	t.Setenv("TILLR_RUN_TMPDIR", "")
	dir := scratch(t, "checktmp-cancel")
	ready := filepath.Join(dir, "ready")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for i := 0; i < 500; i++ {
			if _, err := os.Stat(ready); err == nil {
				break
			}
			<-ticker.C
		}
		// Negative control: the file existed in $TMPDIR while the check ran.
		if b, _ := os.ReadFile(ready); len(b) > 0 {
			if _, err := os.Stat(filepath.Join(strings.TrimSpace(string(b)), "work")); err != nil {
				_ = os.WriteFile(filepath.Join(dir, "control-failed"), nil, 0o600)
			}
		}
		cancel()
	}()
	sources := &watchSources{Context: ctx}
	runCheckWithOptions(PlanCheck{CheckID: "c", Scope: "change",
		Command: []string{"sh", "-c", `echo w > "$TMPDIR/work"; echo "$TMPDIR" > ` + ready + `; sleep 60 & wait`}}, dir, dir, 0, RunOptions{watchdog: sources}, nil)
	if _, err := os.Stat(filepath.Join(dir, "control-failed")); err == nil {
		t.Fatal("file written in $TMPDIR was not present during execution")
	}
	if b, _ := os.ReadFile(ready); len(b) == 0 {
		t.Fatal("check never ran")
	}
	if left := tcDirs(t); len(left) != 0 {
		t.Fatalf("tc dirs left: %v", left)
	}
}

func TestWithCheckTmpExportsNotifyDirUnlessOverridden(t *testing.T) {
	got := withCheckTmp(nil, PlanCheck{}, "/tmp/tc-1-1")
	if !slices.Contains(got, "TILLR_NOTIFY_DIR=/tmp/tc-1-1/n") {
		t.Fatalf("env = %v, want TILLR_NOTIFY_DIR=/tmp/tc-1-1/n", got)
	}
	over := PlanCheck{Env: map[string]string{"TILLR_NOTIFY_DIR": "/elsewhere"}}
	for _, e := range withCheckTmp(nil, over, "/tmp/tc-1-1") {
		if strings.HasPrefix(e, "TILLR_NOTIFY_DIR=") {
			t.Fatalf("overridden TILLR_NOTIFY_DIR was set: %s", e)
		}
	}
}

func TestFailingCheckPreservesBoundedDiagnosticArtifactsAndPassingWritesNone(t *testing.T) {
	t.Setenv("TILLR_RUN_TMPDIR", "")
	workDir := scratch(t, "checktmp-artifacts-work")
	passLogs := scratch(t, "checktmp-artifacts-pass")
	gotPass := runCheck(PlanCheck{
		CheckID: "pass-art",
		Scope:   "change",
		Command: []string{"sh", "-c", `echo ok > "$TMPDIR/diag.log"`},
	}, workDir, passLogs, 0)
	if gotPass.Result != ResultPass {
		t.Fatalf("pass check: %+v", gotPass)
	}
	if matches, _ := filepath.Glob(filepath.Join(passLogs, "*-artifacts")); len(matches) != 0 {
		t.Fatalf("passing check created artifacts dir: %v", matches)
	}
	if left := tcDirs(t); len(left) != 0 {
		t.Fatalf("tc dirs left after pass: %v", left)
	}

	failLogs := scratch(t, "checktmp-artifacts-fail")
	script := `set -eu
mkdir -p "$TMPDIR/go-build123" "$TMPDIR/sub"
echo skip > "$TMPDIR/go-build123/cache.txt"
printf '\177ELFbinary' > "$TMPDIR/sub/fake.test"
echo "failure detail" > "$TMPDIR/sub/diag.log"
dd if=/dev/zero bs=1048576 count=17 2>/dev/null | tr '\0' 'A' > "$TMPDIR/sub/big.log"
exit 2`
	gotFail := runCheck(PlanCheck{
		CheckID: "fail-art",
		Scope:   "change",
		Command: []string{"sh", "-c", script},
	}, workDir, failLogs, 0)
	if gotFail.Result != ResultFail {
		t.Fatalf("fail check: %+v", gotFail)
	}
	if left := tcDirs(t); len(left) != 0 {
		t.Fatalf("tc dirs left after fail: %v", left)
	}
	artDir := strings.TrimSuffix(gotFail.LogRef, filepath.Ext(gotFail.LogRef)) + "-artifacts"
	if _, err := os.Stat(filepath.Join(artDir, "go-build123")); !os.IsNotExist(err) {
		t.Fatalf("go-build123 should not be preserved, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(artDir, "sub", "fake.test")); !os.IsNotExist(err) {
		t.Fatalf("fake.test should not be preserved, stat err=%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(artDir, "sub", "diag.log")); err != nil || strings.TrimSpace(string(data)) != "failure detail" {
		t.Fatalf("diag.log = %q (err=%v), want failure detail", string(data), err)
	}
	var total int64
	err := filepath.Walk(artDir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			total += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatalf("walk artifacts: %v", err)
	}
	if total == 0 || total > maxCheckArtifactsBytes {
		t.Fatalf("preserved bytes = %d, want in (0, %d]", total, maxCheckArtifactsBytes)
	}
}

func TestCheckPrivateTmpUsesRunTmpDirWhenSet(t *testing.T) {
	runTmp := scratch(t, "run-tmpdir")
	t.Setenv("TILLR_RUN_TMPDIR", runTmp)

	workDir := scratch(t, "checktmp-runtmp-work")
	probe := filepath.Join(workDir, "probe")
	before := tcDirs(t)
	got := runCheck(PlanCheck{
		CheckID: "runtmp",
		Scope:   "change",
		Command: []string{"sh", "-c", `printf '%s\n' "$TMPDIR" > ` + probe + `; [ "$TMPDIR" = "$GOTMPDIR" ] || exit 3; echo ok > "$TMPDIR/work"`},
	}, workDir, workDir, 0)
	if got.Result != ResultPass {
		t.Fatalf("check with TILLR_RUN_TMPDIR: %+v", got)
	}
	body, err := os.ReadFile(probe)
	if err != nil {
		t.Fatalf("read probe: %v", err)
	}
	tmp := strings.TrimSpace(string(body))
	wantPrefix := filepath.Join(runTmp, "tc-")
	if !strings.HasPrefix(tmp, wantPrefix) {
		t.Fatalf("TMPDIR = %q, want prefix %q", tmp, wantPrefix)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("private tmp left behind: %v", err)
	}
	if after := tcDirs(t); len(after) != len(before) {
		t.Fatalf("unexpected /tmp/tc-* dirs created: %v", after)
	}

	// Non-existent TILLR_RUN_TMPDIR falls back to /tmp/tc-*.
	t.Setenv("TILLR_RUN_TMPDIR", filepath.Join(workDir, "missing-run-tmpdir"))
	got = runCheck(PlanCheck{
		CheckID: "runtmp-fallback",
		Scope:   "change",
		Command: []string{"sh", "-c", `printf '%s\n' "$TMPDIR" > ` + probe},
	}, workDir, workDir, 0)
	if got.Result != ResultPass {
		t.Fatalf("check fallback: %+v", got)
	}
	body, err = os.ReadFile(probe)
	if err != nil {
		t.Fatalf("read fallback probe: %v", err)
	}
	if fallbackTmp := strings.TrimSpace(string(body)); !strings.HasPrefix(fallbackTmp, "/tmp/tc-") {
		t.Fatalf("fallback TMPDIR = %q, want /tmp/tc-*", fallbackTmp)
	}
}

func TestCheckPrivateTmpHoldsFlockWhileRunning(t *testing.T) {
	t.Setenv("TILLR_RUN_TMPDIR", "")
	workDir := scratch(t, "checktmp-flock-work")
	logsDir := scratch(t, "checktmp-flock-logs")
	ready := filepath.Join(workDir, "ready")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var lockContended bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		var tmp string
		for i := 0; i < 500; i++ {
			if b, err := os.ReadFile(ready); err == nil && len(bytesTrimSpace(b)) > 0 {
				tmp = bytesTrimSpace(b)
				break
			}
			<-ticker.C
		}
		if tmp != "" {
			if f, err := os.OpenFile(filepath.Join(tmp, ".tillr-live.lock"), os.O_RDWR, 0); err == nil {
				err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
				if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
					lockContended = true
				}
				_ = f.Close()
			}
		}
		cancel()
	}()

	sources := &watchSources{Context: ctx}
	runCheckWithOptions(PlanCheck{
		CheckID: "flock",
		Scope:   "change",
		Command: []string{"sh", "-c", `echo "$TMPDIR" > ` + ready + `; echo detail > "$TMPDIR/diag.log"; sleep 60 & wait`},
	}, workDir, logsDir, 0, RunOptions{watchdog: sources}, nil)
	<-done
	if !lockContended {
		t.Fatal("expected $TMPDIR/.tillr-live.lock to be flock-held while check ran")
	}
	if _, err := os.Stat(filepath.Join(logsDir, "00-flock-artifacts", ".tillr-live.lock")); !os.IsNotExist(err) {
		t.Fatalf(".tillr-live.lock should not be preserved in artifacts, stat err=%v", err)
	}
}

func bytesTrimSpace(b []byte) string {
	return strings.TrimSpace(string(b))
}

func TestRunGoTmpDirIsolatedAndCleanedUp(t *testing.T) {
	scratchDir := scratch(t, "gotmp-scratch")
	t.Setenv("TILLR_RUN_TMPDIR", "")
	t.Setenv("TILLR_SCRATCH_DIR", scratchDir)

	dir1, cleanup1 := makeRunGoTmpDir("")
	dir2, cleanup2 := makeRunGoTmpDir("")
	if dir1 == "" || dir2 == "" {
		t.Fatalf("expected non-empty dirs, got %q and %q", dir1, dir2)
	}
	if dir1 == dir2 {
		t.Fatalf("concurrent calls returned identical GOTMPDIR %q", dir1)
	}
	if filepath.Dir(dir1) != scratchDir || filepath.Dir(dir2) != scratchDir {
		t.Fatalf("GOTMPDIRs %q, %q not inside TILLR_SCRATCH_DIR %q", dir1, dir2, scratchDir)
	}
	if err := os.WriteFile(filepath.Join(dir1, "probe"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanup1()
	cleanup2()
	for _, d := range []string{dir1, dir2} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("GOTMPDIR %q survived cleanup: %v", d, err)
		}
	}

	// TILLR_RUN_TMPDIR takes precedence over TILLR_SCRATCH_DIR.
	runTmp := scratch(t, "gotmp-runtmp")
	t.Setenv("TILLR_RUN_TMPDIR", runTmp)
	dir3, cleanup3 := makeRunGoTmpDir("")
	if filepath.Dir(dir3) != runTmp {
		t.Fatalf("GOTMPDIR %q not inside TILLR_RUN_TMPDIR %q", dir3, runTmp)
	}
	cleanup3()
	if _, err := os.Stat(dir3); !os.IsNotExist(err) {
		t.Fatalf("GOTMPDIR %q survived cleanup: %v", dir3, err)
	}
}

func TestRunGateIsolatesAndCleansGoTmpDir(t *testing.T) {
	scratchDir := scratch(t, "rungate-gotmp-scratch")
	t.Setenv("TILLR_RUN_TMPDIR", "")
	t.Setenv("TILLR_SCRATCH_DIR", scratchDir)
	t.Setenv("GOTMPDIR", "/tmp")

	workDir := scratch(t, "rungate-gotmp-work")
	logsDir := scratch(t, "rungate-gotmp-logs")
	probe := filepath.Join(workDir, "gotmp.probe")

	out := runGateProgram(GateProgram{
		Command: []string{"sh", "-c", `printf '%s\n' "$GOTMPDIR" > ` + probe + `; echo ok > "$GOTMPDIR/item"`},
	}, workDir, logsDir)
	if out.check.Result != ResultPass {
		t.Fatalf("runGateProgram: %+v (err=%v)", out.check, out.failure)
	}
	raw, err := os.ReadFile(probe)
	if err != nil {
		t.Fatalf("read probe: %v", err)
	}
	got := strings.TrimSpace(string(raw))
	if filepath.Dir(got) != scratchDir || !strings.HasPrefix(filepath.Base(got), "gotmp-") {
		t.Fatalf("GOTMPDIR = %q, want %s/gotmp-*", got, scratchDir)
	}
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("runGateProgram GOTMPDIR %q survived exit: %v", got, err)
	}
}
