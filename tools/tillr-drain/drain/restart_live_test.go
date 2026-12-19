package drain_test

// The restart protocol against real processes: a built loop, the real run face and pi
// adapter, and a stub harness in place of the model (docs/reference/tillr-restart.md,
// "Replacing the loop and observatory in place").

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/proctest"
)

// rollHarness keeps a fixture worker in flight and records any TERM it receives, so
// the tests can detect a replacement that incorrectly signals the worker.
const rollHarness = harnessCount + `item=$(basename "$(dirname "$PWD")")
seg_file="$STUB_SEGMENT.$item"
n=0; [ ! -f "$seg_file" ] || n=$(cat "$seg_file")
n=$((n+1)); echo "$n" > "$seg_file"
if [ "$n" -lt 2 ] && [ "$item" != lane-4 ]; then
    echo "$$ $item" >> "$STUB_PIDS"
    trap 'date +%s%3N >> "$STUB_SIGNALS"; if [ "$item" = lane-3 ]; then sleep 1.5; fi; exit 143' TERM
    sleep 600 &
    wait $!
else
    cat
    while [ -f "$STUB_HOLD" ]; do sleep 0.05; done
    echo "$item" > candidate.txt
    git add candidate.txt
    git -c user.name=stub -c user.email=stub@example.invalid commit -q -m candidate
    printf 'RESULT: done\n'
fi
`

type rollScenario struct {
	f            loopFixture
	exe          string
	out          string
	cmd          *exec.Cmd
	loopOwner    presence.Owner
	pids         string
	signal       string
	lanes        int
	wantRestarts int
}

func startRoll(t *testing.T, lanes int, pauseKind string, harnessBody ...string) *rollScenario {
	t.Helper()
	return startConfiguredRollWithEnv(t, lanes, pauseKind, nil, nil, harnessBody...)
}

func startRollWithEnv(t *testing.T, lanes int, pauseKind string, extraEnv []string, harnessBody ...string) *rollScenario {
	t.Helper()
	return startConfiguredRollWithEnv(t, lanes, pauseKind, nil, extraEnv, harnessBody...)
}

func startConfiguredRoll(t *testing.T, lanes int, pauseKind string, configure func(loopFixture), harnessBody ...string) *rollScenario {
	t.Helper()
	return startConfiguredRollWithEnv(t, lanes, pauseKind, configure, nil, harnessBody...)
}

func startConfiguredRollWithEnv(t *testing.T, lanes int, pauseKind string, configure func(loopFixture), extraEnv []string, harnessBody ...string) *rollScenario {
	t.Helper()
	adapterDir, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends"))
	if err != nil {
		t.Fatal(err)
	}
	if pauseKind != "" {
		// A copy of the adapter tree whose declaration is the one under test.
		copyTo := filepath.Join(scratch(t, "roll-adapter"), "backends")
		if raw, err := exec.Command("cp", "-r", adapterDir, copyTo).CombinedOutput(); err != nil {
			t.Fatalf("copying the adapter: %v: %s", err, raw)
		}
		adapterDir = copyTo
		writeFile(t, filepath.Join(adapterDir, "pi", "pause-kind"), pauseKind+"\n")
		writeFile(t, filepath.Join(adapterDir, "pi", "ending-capability"), "footer\n")
	}
	body := `[ "${1:-}" != --features ] || exit 2
` + rollHarness
	if len(harnessBody) > 0 {
		body = harnessBody[0]
	}
	harness := stub(t, "pi", body)
	dir := scratch(t, "roll")
	s := &rollScenario{pids: filepath.Join(dir, "pids"), signal: filepath.Join(dir, "signals"), lanes: lanes}
	adapter := filepath.Join(adapterDir, "pi", "run-pi")
	s.f = newLoopFixture(t, adapter)
	s.f.policy.DefaultBackend = "pi"
	delete(s.f.policy.Backends, "fixture")
	s.f.policy.Backends["pi"] = drain.Backend{Adapter: adapter, Model: "fixture-model", Effort: "low", TimeoutSeconds: 0}
	records := []string{}
	for i := 1; i <= lanes && i <= 3; i++ {
		records = append(records, fencedItemRecord("item_04"+strconv.Itoa(i), "in-queue", "candidate.txt"))
	}
	fixtureAt(t, s.f.store, records...)
	if configure != nil {
		configure(s.f)
	}

	// The loop runs from a copy, so the file on disk can be replaced under it.
	s.exe = filepath.Join(dir, "tillr-drain")
	copyFile(t, drainBin(t), s.exe, nil)
	policy := filepath.Join(dir, "policy.json")
	raw, err := json.Marshal(s.f.policy)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, policy, string(raw))
	s.out = filepath.Join(dir, "loop.out")
	outFile, err := os.Create(s.out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { outFile.Close() })
	backends := filepath.Join(adapterDir, "brief-template.md")
	s.cmd = exec.Command(s.exe, "loop", "--root", s.f.root, "--store", s.f.store, "--lane-root", s.f.laneRoot, "--lanes", strconv.Itoa(lanes), "--policy", policy, "--run-bin", sibling(t, "run"), "--item-bin", sibling(t, "item"), "--brief-template", backends, "--gate", always(t, "gate", 0), "--land", always(t, "land", 0), "--verdict", always(t, "verdict", 0), "--fallback-poll", "100ms")
	restartPath := pathWithDrainBinary(t, s.exe)
	for _, kv := range extraEnv {
		if strings.HasPrefix(kv, "TILLR_LAUNCHER=") {
			// A launcher names the build only when PATH offers no tillr-drain.
			restartPath = pathWithoutDrainBinary()
		}
	}
	s.cmd.Env = append(append(os.Environ(), s.f.env...),
		"PATH="+filepath.Dir(harness)+string(os.PathListSeparator)+restartPath,
		"STUB_PIDS="+s.pids,
		"STUB_SIGNALS="+s.signal,
		"STUB_SEGMENT="+filepath.Join(dir, "segment"),
		"STUB_ARGV="+filepath.Join(dir, "argv"),
	)
	s.cmd.Env = append(s.cmd.Env, extraEnv...)
	s.cmd.Stdout, s.cmd.Stderr = outFile, outFile
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s.recordLoopOwner()
	t.Cleanup(func() { s.stop(t) })
	return s
}

func (s *rollScenario) recordLoopOwner() {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	if here, err := presence.CurrentOwner(); err == nil {
		if start, err := presence.ProcessStart(s.cmd.Process.Pid); err == nil && start != "" {
			s.loopOwner = presence.Owner{PID: s.cmd.Process.Pid, Start: start, Domain: here.Domain, UID: here.UID}
		}
	}
}

func storeRunOwners(storePath string, here *presence.Owner) ([]presence.Owner, error) {
	resolved, err := presence.StoreIdentity(storePath)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	wantStore := "TILLR_LOOP_STORE=" + resolved
	var owners []presence.Owner
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		env, err := presence.RunProcessEnvironment(filepath.Join("/proc", entry.Name()), here.UID)
		if presence.ProcessGone(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		hasRun, hasStore := false, false
		for _, kv := range bytes.Split(env, []byte{0}) {
			s := string(kv)
			hasRun = hasRun || (strings.HasPrefix(s, "TILLR_RUN_ID=") && len(s) > len("TILLR_RUN_ID="))
			hasStore = hasStore || s == wantStore
		}
		if !hasRun || !hasStore {
			continue
		}
		start, err := presence.ProcessStart(pid)
		if presence.ProcessGone(err) || (err == nil && start == "") {
			continue
		}
		if err != nil {
			return nil, err
		}
		owners = append(owners, presence.Owner{PID: pid, Start: start, Domain: here.Domain, UID: here.UID})
	}
	return owners, nil
}

func forceEndStoreRuns(storePath string, here *presence.Owner, seen []presence.Owner) {
	if live, err := storeRunOwners(storePath, here); err == nil {
		seen = append(seen, live...)
	}
	signalLive := func(sig syscall.Signal) {
		for _, o := range seen {
			if dead, err := presence.OwnerDead(&o, here); err == nil && !dead {
				if owned := proctest.Resolve(o.PID); owned != 0 {
					_ = proctest.SignalOwned(owned, sig)
				}
			}
		}
	}
	allDead := func() bool {
		if live, err := storeRunOwners(storePath, here); err == nil && len(live) > 0 {
			seen = append(seen, live...)
			return false
		}
		for _, o := range seen {
			if dead, err := presence.OwnerDead(&o, here); err == nil && !dead {
				return false
			}
		}
		return true
	}
	signalLive(syscall.SIGTERM)
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		if allDead() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	signalLive(syscall.SIGKILL)
	killDeadline := time.Now().Add(hangGuard)
	for time.Now().Before(killDeadline) {
		if allDead() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForStoreRunsExit(t *testing.T, ctx context.Context, storePath string, here *presence.Owner, seen []presence.Owner) {
	t.Helper()
	for {
		live, err := storeRunOwners(storePath, here)
		if err != nil {
			forceEndStoreRuns(storePath, here, seen)
			t.Errorf("checking live run processes: %v", err)
			return
		}
		seen = append(seen, live...)
		stillAlive := len(live) > 0
		for i := 0; !stillAlive && i < len(seen); i++ {
			dead, err := presence.OwnerDead(&seen[i], here)
			if err != nil {
				forceEndStoreRuns(storePath, here, seen)
				t.Errorf("checking run process %d: %v", seen[i].PID, err)
				return
			}
			if !dead {
				stillAlive = true
			}
		}
		if !stillAlive {
			return
		}
		if err := ctx.Err(); err != nil {
			forceEndStoreRuns(storePath, here, seen)
			t.Errorf("timed out waiting for run processes to exit: %v", err)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func cleanupStoreRuns(t *testing.T, storePath string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Errorf("reading current owner to clean store runs: %v", err)
		return
	}
	seen, err := storeRunOwners(storePath, here)
	if err != nil {
		t.Errorf("listing live run processes for cleanup: %v", err)
		return
	}
	if len(seen) > 0 {
		if skipped, err := drain.EndRuns(ctx, storePath); err != nil || len(skipped) > 0 {
			forceEndStoreRuns(storePath, here, seen)
		} else {
			waitForStoreRunsExit(t, ctx, storePath, here, seen)
		}
	}
	if err := stopStoreNotifyRelays(ctx, storePath, here); err != nil {
		t.Errorf("stopping notify relays: %v", err)
	}
}

func (s *rollScenario) stop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	here, err := presence.CurrentOwner()
	if err != nil {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
		t.Errorf("reading current owner to stop roll fixture: %v", err)
		return
	}
	seen, _ := storeRunOwners(s.f.store, here)
	if _, err := drain.Stop(ctx, drain.StopConfig{Store: s.f.store, EndRuns: true}); err != nil {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
		forceEndStoreRuns(s.f.store, here, seen)
		_ = stopStoreNotifyRelays(ctx, s.f.store, here)
		t.Errorf("stopping roll fixture: %v", err)
		return
	}
	if s.loopOwner.Start != "" {
		if dead, err := presence.OwnerDead(&s.loopOwner, here); err == nil && !dead {
			// A caller failed before the loop opened its session row in the store.
			_ = s.cmd.Process.Signal(syscall.SIGTERM)
			_ = s.cmd.Wait()
			if _, err := drain.Stop(ctx, drain.StopConfig{Store: s.f.store, EndRuns: true}); err != nil {
				forceEndStoreRuns(s.f.store, here, seen)
				_ = stopStoreNotifyRelays(ctx, s.f.store, here)
				t.Errorf("ending roll runs after early loop stop: %v", err)
				return
			}
		} else {
			_ = s.cmd.Wait()
		}
	} else {
		_ = s.cmd.Wait()
	}
	waitForStoreRunsExit(t, ctx, s.f.store, here, seen)
	if err := stopStoreNotifyRelays(ctx, s.f.store, here); err != nil {
		t.Errorf("stopping roll notify relays: %v", err)
	}
}

func stopStoreNotifyRelays(ctx context.Context, storePath string, here *presence.Owner) error {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	var relays []presence.Owner
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		hasNotify, hasServe, hasStore := false, false, false
		for i, arg := range args {
			if arg == "notify" {
				hasNotify = true
			}
			if arg == "serve" {
				hasServe = true
			}
			if arg == "--store" && i+1 < len(args) && args[i+1] == storePath {
				hasStore = true
			}
		}
		if !hasNotify || !hasServe || !hasStore {
			continue
		}
		start, err := presence.ProcessStart(pid)
		if presence.ProcessGone(err) || (err == nil && start == "") {
			continue
		}
		if err != nil {
			return err
		}
		relays = append(relays, presence.Owner{PID: pid, Start: start, Domain: here.Domain, UID: here.UID})
		if owned := proctest.Resolve(pid); owned != 0 {
			_ = proctest.SignalOwned(owned, syscall.SIGTERM)
		}
	}
	for _, o := range relays {
		for {
			dead, err := presence.OwnerDead(&o, here)
			if err != nil {
				return err
			}
			if dead {
				break
			}
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("timed out waiting for notify relay %d to exit: %w", o.PID, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return nil
}

func copyFile(t *testing.T, from, to string, extra []byte) {
	t.Helper()
	if len(extra) == 0 {
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(to)
		if err := os.Link(from, to); err == nil {
			return
		}
		if err := copyFileStreamForkSafe(from, to, 0o755); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeForkSafe(to, append(raw, extra...), 0o755); err != nil {
		t.Fatal(err)
	}
}

func copyFileStreamForkSafe(from, to string, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(to)
		return err
	}
	return out.Close()
}

// pathWithDrainBinary returns the PATH value a restart settles through: a tillr-drain link to exe
// comes first, so the candidate is the build under test and not a host install on PATH.
func pathWithDrainBinary(t *testing.T, exe string) string {
	t.Helper()
	dir := t.TempDir()
	abs, err := filepath.Abs(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(abs, filepath.Join(dir, "tillr-drain")); err != nil {
		t.Fatal(err)
	}
	return dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

// pathWithoutDrainBinary returns the host PATH minus every directory that holds a tillr-drain,
// so a restart falls through to TILLR_LAUNCHER instead of a host install.
func pathWithoutDrainBinary() string {
	var kept []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, "tillr-drain")); err == nil {
			continue
		}
		kept = append(kept, dir)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

// replaceBinary renames a changed copy over the live path: the running loop's image is now
// an unlinked file, and the path holds a different build.
func (s *rollScenario) replaceBinary(t *testing.T) { s.replaceBinaryWith(t, "\n# a different build\n") }

func (s *rollScenario) replaceBinaryWith(t *testing.T, tail string) {
	t.Helper()
	next := s.exe + ".next"
	copyFile(t, drainBin(t), next, []byte(tail))
	if err := os.Rename(next, s.exe); err != nil {
		t.Fatal(err)
	}
}

func (s *rollScenario) output(t *testing.T) string {
	raw, err := os.ReadFile(s.out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (s *rollScenario) waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for !ok() {
		if s.cmd != nil && s.cmd.Process != nil && procExited(s.cmd.Process.Pid) {
			time.Sleep(50 * time.Millisecond)
			if ok() {
				return
			}
			if procExited(s.cmd.Process.Pid) {
				t.Fatalf("loop exited while waiting for %s\n%s", what, s.output(t))
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s\n%s", what, s.output(t))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *rollScenario) inFlight(t *testing.T, n int) {
	s.waitFor(t, "every harness to be in its first segment", func() bool { return len(lines(t, s.pids)) >= n })
}

func (s *rollScenario) restart(t *testing.T) string {
	t.Helper()
	before := strings.Count(s.output(t), restartedInPlaceMarker)
	raw, err := exec.Command(s.exe, "restart", "--root", s.f.root, "--store", s.f.store, "--wait").CombinedOutput()
	if err != nil {
		t.Fatalf("restart --wait: %v: %s\n%s", err, raw, s.output(t))
	}
	if strings.Contains(string(raw), "restarted") {
		s.wantRestarts = before + 1
	}
	return string(raw)
}

func buildLines(out string) []string {
	var got []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "loop: build ") {
			got = append(got, line)
		}
	}
	return got
}

func alive(pid int) bool { return proctest.IsAlive(pid) }

// The replacement keeps its PID, prints a new build line, and leaves the run alone.
func TestRestartReplacesTheLoopInPlaceWithoutSignalingARun(t *testing.T) {
	t.Parallel()
	restartReplacesTheLoopInPlaceWithoutSignalingARun(t)
}

func restartReplacesTheLoopInPlaceWithoutSignalingARun(t *testing.T, extraEnv ...string) {
	// waitForSuccessorPass counts SQLite trace lines. Enable tracing before
	// launch so the loop carries it through the exec regardless of the runner.
	env := append([]string{"TILLR_SQLITE_TRACE=1", "TILLR_LAUNCHER="}, extraEnv...)
	s := startRollWithEnv(t, 1, "", env)
	s.inFlight(t, 1)
	const id = "run-item_041-a1-n1"
	s.assertLiveWorkerWhy(t, id, false, false)
	before := buildLines(s.output(t))
	if len(before) != 1 {
		t.Fatalf("want one build line before the restart: %v", before)
	}
	pid := s.cmd.Process.Pid
	s.replaceBinary(t)
	answer := s.restart(t)
	if !strings.Contains(answer, "restarted") {
		t.Fatalf("answer = %s", answer)
	}
	if !alive(pid) {
		t.Fatal("the loop's process id did not survive the restart")
	}
	after := buildLines(s.output(t))
	if len(after) != 2 || after[0] == after[1] {
		t.Fatalf("build lines = %v: want two, and the second new", after)
	}
	workerPID := resolveWorkerPID(t, s.cmd.Process.Pid, s.pids)
	if !alive(workerPID) || len(lines(t, s.signal)) != 0 {
		t.Fatal("replacement signaled or ended the in-flight worker")
	}
	s.waitForSuccessorPass(t)
	s.assertLiveWorkerWhy(t, id, false, true)
}

func TestRestartRequestFiledOfflineIsAnsweredByTheNextLoop(t *testing.T) {
	t.Parallel()
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store)
	offlinePath := "PATH=" + pathWithDrainBinary(t, drainBin(t))
	waiter := exec.Command(drainBin(t), "restart", "--root", f.root, "--store", f.store, "--wait")
	waiter.Env = append(os.Environ(), offlinePath)
	stdout, err := waiter.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	waiter.Stderr = &stderr
	if err := waiter.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if waiter.Process != nil && waiter.ProcessState == nil {
			_ = waiter.Process.Kill()
			_ = waiter.Wait()
		}
	})
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		waitErr := waiter.Wait()
		t.Fatalf("restart --wait exited before recording a request: %v (scan: %v)\n%s", waitErr, scanner.Err(), stderr.String())
	}
	var out strings.Builder
	out.WriteString(scanner.Text())
	out.WriteByte('\n')
	if !strings.Contains(out.String(), "restart-drain-") {
		t.Fatalf("restart --wait first line = %q, want a restart-drain id", out.String())
	}
	// Drain the remaining stdout (the answer line) while the loop runs.
	restDone := make(chan error, 1)
	go func() {
		for scanner.Scan() {
			out.WriteString(scanner.Text())
			out.WriteByte('\n')
		}
		restDone <- scanner.Err()
	}()
	policy := filepath.Join(scratch(t, "offline-policy"), "policy.json")
	raw, _ := json.Marshal(f.policy)
	writeFile(t, policy, string(raw))
	loop := exec.Command(drainBin(t), "loop", "--exit-when-drained", "--root", f.root, "--store", f.store, "--lane-root", f.laneRoot, "--lanes", "1", "--policy", policy, "--run-bin", sibling(t, "run"), "--item-bin", sibling(t, "item"), "--brief-template", filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), "--gate", always(t, "gate", 0), "--land", always(t, "land", 0), "--verdict", always(t, "verdict", 0))
	loop.Env = append(append(os.Environ(), f.env...), offlinePath)
	if raw, err := loop.CombinedOutput(); err != nil {
		t.Fatalf("loop: %v: %s", err, raw)
	}
	if err := <-restDone; err != nil {
		t.Fatalf("reading restart --wait output: %v", err)
	}
	if err := waiter.Wait(); err != nil {
		t.Fatalf("restart --wait: %v\n%s\n%s", err, out.String(), stderr.String())
	}
	if !strings.Contains(out.String(), "restart-drain-") || !strings.Contains(out.String(), "already-current") {
		t.Fatalf("restart --wait printed %q", out.String())
	}
}

// The binary on disk is replaced and no request is made: a hundred polls later the real
// running process still prints one build line and is still the original image.
func TestNoRequestMeansTheRunningBinaryNeverRestarts(t *testing.T) {
	t.Parallel()
	noRequestMeansTheRunningBinaryNeverRestarts(t)
}

func noRequestMeansTheRunningBinaryNeverRestarts(t *testing.T, extraEnv ...string) {
	s := startRollWithEnv(t, 1, "", extraEnv)
	s.inFlight(t, 1)
	before := buildLines(s.output(t))
	image, _ := os.Readlink("/proc/" + strconv.Itoa(s.cmd.Process.Pid) + "/exe")
	s.replaceBinary(t)
	time.Sleep(5 * time.Second)
	if after := buildLines(s.output(t)); len(after) != 1 || after[0] != before[0] {
		t.Fatalf("build lines changed with no request: %v -> %v", before, after)
	}
	// The original image, now unlinked by the rename: the process was never replaced.
	if now, _ := os.Readlink("/proc/" + strconv.Itoa(s.cmd.Process.Pid) + "/exe"); now != image+" (deleted)" {
		t.Fatalf("the running image changed from %s to %s", image, now)
	}
	if len(lines(t, s.signal)) != 0 {
		t.Fatal("a run was signalled with no request")
	}
}

// A launcher can name a new build while a worker remains in flight; replacement does
// not wait for that worker.
func TestARestartThroughALauncherReachesTheLaunchersBuild(t *testing.T) {
	t.Parallel()
	restartThroughALauncherReachesTheLaunchersBuild(t)
}

func restartThroughALauncherReachesTheLaunchersBuild(t *testing.T, extraEnv ...string) {
	dir := scratch(t, "roll-launcher")
	current := filepath.Join(dir, "current")
	launcher := filepath.Join(dir, "launcher")
	writeFile(t, launcher, "#!/bin/sh\n[ -n \"$TILLR_LAUNCHER_RESOLVE\" ] && cat "+current+" && exit 0\nexit 9\n")
	os.Chmod(launcher, 0o755)
	env := append([]string{"TILLR_LAUNCHER=" + launcher}, extraEnv...)
	s := startRollWithEnv(t, 1, "", env)
	s.inFlight(t, 1)
	next := filepath.Join(dir, "tillr-drain-next")
	copyFile(t, drainBin(t), next, []byte("\n# the launcher's build\n"))
	writeFile(t, current, next+"\n")
	if answer := s.restart(t); !strings.Contains(answer, "restarted") {
		t.Fatalf("answer = %s\n%s", answer, s.output(t))
	}
	if lines := buildLines(s.output(t)); len(lines) != 2 || lines[0] == lines[1] {
		t.Fatalf("build lines = %v", lines)
	}
}

func randomRollTestMarker(t *testing.T) string {
	t.Helper()
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		t.Fatalf("generating roll test marker: %v", err)
	}
	return hex.EncodeToString(buf[:])
}

func procCmdline(pid int) string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return "<gone>"
	}
	return strings.TrimSpace(strings.ReplaceAll(string(raw), "\x00", " "))
}

func procParentPID(t *testing.T, pid int) int {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatalf("reading /proc/%d/stat: %v", pid, err)
	}
	end := bytes.LastIndexByte(raw, ')')
	if end < 0 {
		t.Fatalf("/proc/%d/stat malformed: %q", pid, raw)
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 2 {
		t.Fatalf("/proc/%d/stat missing ppid: %q", pid, raw)
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("parsing ppid from /proc/%d/stat: %v", pid, err)
	}
	return ppid
}

func ownerAt(t *testing.T, here *presence.Owner, pid int) presence.Owner {
	t.Helper()
	start, err := presence.ProcessStart(pid)
	if err != nil || start == "" {
		t.Fatalf("process %d is not live (start=%q, err=%v)", pid, start, err)
	}
	return presence.Owner{PID: pid, Start: start, Domain: here.Domain, UID: here.UID}
}

func markedRollProcesses(t *testing.T, here *presence.Owner, marker string) ([]presence.Owner, []string) {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("reading /proc: %v", err)
	}
	want := "TILLR_ROLL_TEST_MARKER=" + marker
	var owners []presence.Owner
	var desc []string
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		env, err := presence.RunProcessEnvironment(filepath.Join("/proc", entry.Name()), here.UID)
		if presence.ProcessGone(err) {
			continue
		}
		if err != nil {
			t.Fatalf("reading /proc/%d/environ: %v", pid, err)
		}
		matched := false
		for _, kv := range bytes.Split(env, []byte{0}) {
			if string(kv) == want {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		start, err := presence.ProcessStart(pid)
		if presence.ProcessGone(err) || (err == nil && start == "") {
			continue
		}
		if err != nil {
			t.Fatalf("reading /proc/%d/stat: %v", pid, err)
		}
		owners = append(owners, presence.Owner{PID: pid, Start: start, Domain: here.Domain, UID: here.UID})
		desc = append(desc, fmt.Sprintf("%d (%s)", pid, procCmdline(pid)))
	}
	return owners, desc
}

func cleanupLeakedMarkedProcesses(here *presence.Owner, owners []presence.Owner) {
	for _, o := range owners {
		if dead, err := presence.OwnerDead(&o, here); err == nil && !dead {
			if owned := proctest.Resolve(o.PID); owned != 0 {
				_ = proctest.SignalOwned(owned, syscall.SIGKILL)
			}
		}
	}
}

// assertNoMarkedProcessAliveAfterMarker is assertNoMarkedProcessAliveAfter for a case that
// hands the marker to its own children (the loop it starts) instead of mutating the
// process environment, so the case can run in parallel.
func assertNoMarkedProcessAliveAfterMarker(t *testing.T, name string, fn func(t *testing.T, marker string)) {
	t.Helper()
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatalf("current owner: %v", err)
	}
	marker := randomRollTestMarker(t)
	ok := t.Run(name, func(t *testing.T) { fn(t, marker) })
	owners, desc := markedRollProcesses(t, here, marker)
	if len(owners) > 0 {
		cleanupLeakedMarkedProcesses(here, owners)
		t.Fatalf("%s returned with %d started process(es) still alive:\n%s", name, len(desc), strings.Join(desc, "\n"))
	}
	if !ok {
		t.Fatalf("%s failed", name)
	}
}

func TestRollTestsEndEveryProcessTheyStartBeforeReturning(t *testing.T) {
	t.Parallel()
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatalf("current owner: %v", err)
	}

	var recorded []presence.Owner
	assertNoMarkedProcessAliveAfterMarker(t, "roll_process_tree", func(t *testing.T, marker string) {
		s := startRollWithEnv(t, 1, "", []string{"TILLR_ROLL_TEST_MARKER=" + marker})
		s.inFlight(t, 1)
		workerPID := resolveWorkerPID(t, s.cmd.Process.Pid, s.pids)
		stopAtGapPID := procParentPID(t, workerPID)
		runFacePID := procParentPID(t, stopAtGapPID)
		if cmd := procCmdline(stopAtGapPID); !strings.Contains(cmd, "stop-at-gap") {
			t.Fatalf("worker parent %d cmdline = %q, want stop-at-gap", stopAtGapPID, cmd)
		}
		if cmd := procCmdline(workerPID); !strings.Contains(cmd, "/pi ") {
			t.Fatalf("worker %d cmdline = %q, want stub pi", workerPID, cmd)
		}
		recorded = []presence.Owner{
			ownerAt(t, here, s.cmd.Process.Pid),
			ownerAt(t, here, runFacePID),
			ownerAt(t, here, stopAtGapPID),
			ownerAt(t, here, workerPID),
		}
	})
	for _, o := range recorded {
		dead, err := presence.OwnerDead(&o, here)
		if err != nil {
			t.Fatalf("checking recorded process %d: %v", o.PID, err)
		}
		if !dead {
			if owned := proctest.Resolve(o.PID); owned != 0 {
				_ = proctest.SignalOwned(owned, syscall.SIGKILL)
			}
			t.Fatalf("recorded process %d (%s) still alive after test returned", o.PID, procCmdline(o.PID))
		}
	}

	assertNoMarkedProcessAliveAfterMarker(t, "roll_adapter_stop_at_gap", func(t *testing.T, marker string) {
		s := startRollWithEnv(t, 1, run.PauseWhereItStands, []string{"TILLR_ROLL_TEST_MARKER=" + marker})
		s.inFlight(t, 1)
		workerPID := resolveWorkerPID(t, s.cmd.Process.Pid, s.pids)
		stopAtGapPID := procParentPID(t, workerPID)
		if cmd := procCmdline(stopAtGapPID); !strings.Contains(cmd, "pi-stop-at-gap") {
			t.Fatalf("worker parent %d cmdline = %q, want pi-stop-at-gap", stopAtGapPID, cmd)
		}
		adapterPID := procParentPID(t, stopAtGapPID)
		if cmd := procCmdline(adapterPID); !strings.Contains(cmd, "roll-adapter-") && !strings.Contains(cmd, "tillr-run") {
			t.Fatalf("stop-at-gap parent %d cmdline = %q, want roll-adapter or tillr-run", adapterPID, cmd)
		}
		if cmd := procCmdline(workerPID); !strings.Contains(cmd, "/pi ") {
			t.Fatalf("worker %d cmdline = %q, want stub pi", workerPID, cmd)
		}
	})

	assertNoMarkedProcessAliveAfterMarker(t, "restart_in_place", func(t *testing.T, marker string) {
		restartReplacesTheLoopInPlaceWithoutSignalingARun(t, "TILLR_ROLL_TEST_MARKER="+marker)
	})
	assertNoMarkedProcessAliveAfterMarker(t, "no_request", func(t *testing.T, marker string) {
		noRequestMeansTheRunningBinaryNeverRestarts(t, "TILLR_ROLL_TEST_MARKER="+marker)
	})
	assertNoMarkedProcessAliveAfterMarker(t, "launcher_restart", func(t *testing.T, marker string) {
		restartThroughALauncherReachesTheLaunchersBuild(t, "TILLR_ROLL_TEST_MARKER="+marker)
	})
}

// resolveWorkerPID reads the first worker pid the stub wrote to pidsFile and resolves it
// among descendants of rootPID: the stub writes its own pid from inside the run's PID
// namespace, so the raw number is not unique across parallel runs. It fails the test when no
// live owned descendant has that number.
func resolveWorkerPID(t *testing.T, rootPID int, pidsFile string) int {
	t.Helper()
	reported, err := strconv.Atoi(strings.Fields(lines(t, pidsFile)[0])[0])
	if err != nil {
		t.Fatalf("parsing worker pid: %v", err)
	}
	want := strconv.Itoa(reported)
	entries, err := os.ReadDir("/proc")
	if err == nil {
		for _, e := range entries {
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid <= 1 || pid == os.Getpid() {
				continue
			}
			status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
			if err != nil || nsLastField(string(status)) != want {
				continue
			}
			if ok, _ := proctest.Owned(pid); ok && hasAncestor(pid, rootPID) {
				return pid
			}
		}
	}
	pid := proctest.Resolve(reported)
	if pid == 0 {
		t.Fatalf("worker pid %d is not a live process this test owns", reported)
	}
	return pid
}

func nsLastField(status string) string {
	for line := range strings.SplitSeq(status, "\n") {
		if after, ok := strings.CutPrefix(line, "NSpid:"); ok {
			fields := strings.Fields(after)
			if len(fields) > 0 {
				return fields[len(fields)-1]
			}
			return ""
		}
	}
	return ""
}

func hasAncestor(pid, rootPID int) bool {
	for cur := pid; cur > 1; {
		if cur == rootPID {
			return true
		}
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", cur))
		if err != nil {
			return false
		}
		end := bytes.LastIndexByte(raw, ')')
		if end < 0 {
			return false
		}
		fields := strings.Fields(string(raw[end+1:]))
		if len(fields) < 2 {
			return false
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil || ppid <= 1 || ppid == cur {
			return false
		}
		cur = ppid
	}
	return false
}
