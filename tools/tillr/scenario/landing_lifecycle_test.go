package scenario_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/fakes"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/scenario"
	"github.com/mschulkind-oss/tillr/store"
)

// hangGuard bounds every wait on the product: a hung drain fails the test
// rather than stalling the suite. No scenario here asserts elapsed time.
// It must sit below the default `go test` timeout (10m): when it is longer,
// a hang panics the whole binary before the waiting helper reports the drain
// log, and the hang is left undiagnosable. 9m still leaves headroom over the
// slowest recorded run under concurrent load (about 391s).
const hangGuard = 9 * time.Minute

// liveDrain is a running `tillr drain loop` in a throwaway world, so a test
// can rendezvous with scripted workers through barrier files and inspect the
// world mid-flight.
type liveDrain struct {
	world    *scenario.World
	barriers fakes.Barriers
	// ctx ends when the drain process exits, so a barrier wait cannot outlive it.
	ctx     context.Context
	done    chan struct{}
	out     []byte
	logPath string
	runErr  error
	sp      *scenario.ScenarioProvider
}

func startLiveDrain(t *testing.T, ctx context.Context, bundle, target string, lanes int) *liveDrain {
	t.Helper()
	return startLiveDrainWithBinDir(t, ctx, bundle, target, sharedBinDir, lanes)
}

func startLiveDrainWithBinDir(t *testing.T, ctx context.Context, bundle, target, binDir string, lanes int) *liveDrain {
	t.Helper()
	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(t.TempDir(), "world"),
		BundlePath:    bundle,
		TargetBackend: target,
		SourceRoot:    sharedRoot,
		BinDir:        binDir,
	})
	if err != nil {
		t.Fatalf("CreateWorld(%s): %v", target, err)
	}
	sp, err := scenario.StartScenarioProvider(w)
	if err != nil {
		t.Fatalf("StartScenarioProvider: %v", err)
	}
	t.Cleanup(sp.Close)
	if err := w.WriteEnvFile(sp.URL(), sp.QuotaURL()); err != nil {
		t.Fatal(err)
	}
	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		t.Fatal(err)
	}
	cmdCtx, cancelCmd := context.WithCancel(ctx)
	cmd := exec.CommandContext(cmdCtx, filepath.Join(w.BinDir, "tillr"),
		"drain", "loop",
		"--root", w.RepoDir,
		"--store", w.StorePath,
		"--lane-root", w.LaneRoot,
		"--policy", w.PolicyPath,
		"--rolling", "",
		"--lanes", fmt.Sprintf("%d", lanes),
		"--exit-when-drained",
	)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	logFile := openLiveDrainLog(t)
	configureLiveDrainCommand(cmd, logFile)
	if err := cmd.Start(); err != nil {
		cancelCmd()
		t.Fatalf("starting tillr drain loop: %v", err)
	}
	d := &liveDrain{
		world:    w,
		barriers: fakes.Barriers{Dir: filepath.Join(w.FakeStateDir, "barriers")},
		done:     make(chan struct{}),
		logPath:  logFile.Name(),
		sp:       sp,
	}
	waitCtx, cancelWait := context.WithCancel(cmdCtx)
	d.ctx = waitCtx
	go func() {
		d.runErr = cmd.Wait()
		_ = procgroup.Kill(cmd.Process.Pid)
		d.out = d.output()
		_ = logFile.Close()
		cancelWait()
		close(d.done)
	}()
	t.Cleanup(func() {
		cancelCmd()
		<-d.done
	})
	return d
}

// reached blocks until a scripted worker reaches barrier name. It fails the
// test when the drain exits first.
func (d *liveDrain) reached(t *testing.T, name string) {
	t.Helper()
	if err := d.barriers.WaitReached(d.ctx, name); err != nil {
		<-d.done
		t.Fatalf("barrier %q never reached: %v (drain: %v)\n%s", name, err, d.runErr, d.out)
	}
}

func (d *liveDrain) release(t *testing.T, name string) {
	t.Helper()
	if err := d.barriers.Release(name); err != nil {
		t.Fatalf("release %q: %v", name, err)
	}
}

// finish waits for the drain to exit, requires success, and returns the
// scenario's declarative CheckWorld result.
func (d *liveDrain) finish(t *testing.T, ctx context.Context) *scenario.CheckResult {
	t.Helper()
	select {
	case <-d.done:
	case <-ctx.Done():
		t.Fatalf("drain did not finish: %v\n%s", ctx.Err(), d.output())
	}
	res, checkErr := scenario.CheckWorld(ctx, d.world.Dir)
	if d.runErr != nil {
		t.Fatalf("tillr drain loop failed (world %s): %v\n%s", d.world.Dir, d.runErr, d.out)
	}
	if checkErr != nil {
		t.Fatalf("scenario check failed (world %s): %v\n%s", d.world.Dir, checkErr, d.out)
	}
	if res == nil || res.CapturesChecked == 0 {
		t.Fatalf("expected DialectContract captures checked, got %+v", res)
	}
	return res
}

// storeInt runs a COUNT-style query against the world's store.
func (d *liveDrain) storeInt(t *testing.T, ctx context.Context, query string, args ...any) int {
	t.Helper()
	s, err := store.OpenRead(ctx, d.world.StorePath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()
	var n int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(query, args...).Scan(&n)
	}); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

func (d *liveDrain) git(t *testing.T, args ...string) string {
	t.Helper()
	return gitInWorld(t, d.world, d.world.RepoDir, args...)
}

// mainSubjects lists first-parent subjects on main, oldest first, after the seed commit.
func (d *liveDrain) mainSubjects(t *testing.T) []string {
	t.Helper()
	out := d.git(t, "log", "--first-parent", "--reverse", "--format=%s", "main")
	lines := strings.Split(out, "\n")
	if len(lines) > 0 {
		lines = lines[1:] // the seed commit
	}
	return lines
}

// greenTips lists the commits the trunk proof ended green on, in order.
func (d *liveDrain) greenTips(t *testing.T, ctx context.Context) []string {
	t.Helper()
	s, err := store.OpenRead(ctx, d.world.StorePath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()
	var tips []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT json_extract(payload, '$.tip_sha') FROM events
			WHERE kind = 'drain.heavy-progress' AND json_extract(payload, '$.phase') = 'ended'
			AND json_extract(payload, '$.outcome') = 'green' ORDER BY seq ASC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var tip string
			if err := rows.Scan(&tip); err != nil {
				return err
			}
			tips = append(tips, tip)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("querying green tips: %v", err)
	}
	return tips
}

// waitStore blocks until query (a COUNT) returns at least one row's worth of
// evidence (n > 0) in the world's store, or the drain exits. It rendezvous on
// recorded state, not on elapsed time. Polls stay read-only so repeatedly
// opening a live store cannot contend with the drain as another writer.
func (d *liveDrain) waitStore(t *testing.T, what, query string, args ...any) {
	t.Helper()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		ctx, cancel := context.WithTimeout(d.ctx, hangGuard)
		s, err := store.OpenRead(ctx, d.world.StorePath)
		if err == nil {
			var n int
			err = s.ReadTx(ctx, func(r *store.Reader) error { return r.QueryRow(query, args...).Scan(&n) })
			s.Close()
			if err == nil && n > 0 {
				cancel()
				return
			}
		}
		cancel()
		select {
		case <-d.ctx.Done():
			<-d.done
			t.Fatalf("never saw %s (drain: %v)\n%s", what, d.runErr, d.out)
		case <-tick.C:
		}
	}
}

// waitGreenRef waits for publication of the exact proved tip. A proof event can
// be visible before Git has the ref, so an absent or older ref is not yet a verdict.
func (d *liveDrain) waitGreenRef(t *testing.T, want string) {
	t.Helper()
	env, err := d.world.SandboxEnv("", "")
	if err != nil {
		t.Fatal(err)
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		cmd := exec.CommandContext(d.ctx, "git", "rev-parse", "--verify", "--quiet", "refs/tillr/green")
		cmd.Dir, cmd.Env = d.world.RepoDir, env
		out, err := cmd.CombinedOutput()
		if err == nil && strings.TrimSpace(string(out)) == want {
			return
		}
		var exit *exec.ExitError
		if err != nil && d.ctx.Err() == nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
			t.Fatalf("read refs/tillr/green: %v\n%s", err, out)
		}
		select {
		case <-d.ctx.Done():
			<-d.done
			t.Fatalf("refs/tillr/green never reached main %s (drain: %v)\n%s", want, d.runErr, d.out)
		case <-tick.C:
		}
	}
}

func TestScenarioTrunkProofRevert(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "trunk-proof-revert-and-reland")
	for _, target := range activeWorkflowBackends {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()

			d := startLiveDrain(t, ctx, bundleDir, target, 1)
			d.finish(t, ctx)

			subjects := d.mainSubjects(t)
			if len(subjects) != 1 || subjects[0] != "feat(feature): draft the feature" {
				t.Fatalf("final main = %q, want only the original red landing", subjects)
			}
			brokenSHA := d.git(t, "rev-parse", "main")
			if green := d.git(t, "rev-parse", "refs/tillr/green"); green == brokenSHA {
				t.Fatalf("refs/tillr/green = %s, the red landing", green)
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(*) FROM events WHERE kind = 'drain.revert'`); n != 0 {
				t.Fatalf("drain.revert events = %d, want 0", n)
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`); n != 0 {
				t.Fatalf("fixer-main-* items = %d, want 0 for an after-merge proof", n)
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(*) FROM events WHERE kind = 'drain.heavy-progress'
				AND json_extract(payload, '$.phase') = 'ended' AND json_extract(payload, '$.outcome') = 'red'`); n != 1 {
				t.Fatalf("red heavy proofs = %d, want 1", n)
			}
			if st := queryItemState(t, ctx, d.world.StorePath, "item-feature"); st != "landed" {
				t.Fatalf("item-feature = %q, want landed", st)
			}
			status, err := os.ReadFile(filepath.Join(d.world.RepoDir, "heavy", "status.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(status)) != "broken" {
				t.Fatalf("heavy/status.txt = %q, want broken after the recorded proof", status)
			}
		})
	}
}

func openLiveDrainLog(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "drain-output-*.log")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// configureLiveDrainCommand keeps drain output in a real file so cmd.Wait does
// not wait for a descendant that inherited one of os/exec's internal copy pipes.
func configureLiveDrainCommand(cmd *exec.Cmd, logFile *os.File) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := procgroup.Kill(cmd.Process.Pid); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
	cmd.WaitDelay = 10 * time.Second
	cmd.Stdout = logFile
	cmd.Stderr = logFile
}

func (d *liveDrain) output() []byte {
	if d.logPath == "" {
		return append([]byte(nil), d.out...)
	}
	out, err := os.ReadFile(d.logPath)
	if err != nil {
		return append([]byte(nil), d.out...)
	}
	return out
}

func TestLiveDrainCommandWaitDoesNotDependOnDescendantOutputPipe(t *testing.T) {
	logFile := openLiveDrainLog(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 60 & exit 0")
	configureLiveDrainCommand(cmd, logFile)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("shell wait: %v", err)
		}
	case <-time.After(hangGuard):
		_ = procgroup.Kill(cmd.Process.Pid)
		<-done
		t.Fatal("cmd.Wait remained blocked on a descendant holding an output pipe")
	}
	_ = procgroup.Kill(cmd.Process.Pid)
	_ = logFile.Close()
}

func TestScenarioTrunkFixer(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "trunk-fixer-and-inherited-pass")
	for _, target := range activeWorkflowBackends {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()

			d := launchDrainWithWorld(t, ctx, bundleDir, target, sharedBinDir, 2, false, false)

			// Both workers start on the red trunk. Land the unrelated change before
			// the intersecting candidate files a fixer, so the fixer's named check
			// proves the tree that will land, including the greeting.
			d.reached(t, "greet-hold")
			d.reached(t, "broken-hold")
			d.release(t, "greet-hold")
			d.waitStore(t, "item-greet landed", `SELECT COUNT(*) FROM items WHERE item_id = 'item-greet' AND state = 'landed'`)
			d.release(t, "broken-hold")
			// The loop files the fixer once the intersecting candidate is acquitted.
			d.reached(t, "fixer-hold")
			d.waitStore(t, "item-broken waiting on the fixer", `SELECT COUNT(*) FROM items WHERE item_id = 'item-broken' AND state = 'blocked'`)

			if subjects := d.mainSubjects(t); len(subjects) != 1 || subjects[0] != "feat(greet): update the greeting" {
				t.Fatalf("main while the fixer is held = %q, want only the unrelated item's landing", subjects)
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(*) FROM items WHERE item_id GLOB 'fixer-main-[0-9a-f]*' AND length(item_id) = length('fixer-main-') + 12`); n != 1 {
				t.Fatalf("fixer-main-<sha12> items = %d, want exactly 1 (deduplicated)", n)
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(*) FROM events WHERE kind = 'drain.refusal' AND object_id = 'run-item-broken-a1-n2'
				AND json_extract(payload, '$.step') = 'trunk-already-red' AND json_extract(payload, '$.failing_checks[0]') = 'lint-tree'
				AND json_extract(payload, '$.fixer_item') GLOB 'fixer-main-*'`); n != 1 {
				t.Fatalf("trunk-already-red refusals for the intersecting item = %d, want 1", n)
			}
			verdict, err := os.ReadFile(filepath.Join(d.world.RepoDir, ".tillr", "loop", "run-item-greet-a1-n2", "gate.verdict.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(verdict), `"pass-inherited"`) {
				t.Fatalf("item-greet gate.verdict.json is not pass-inherited:\n%s", verdict)
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(*) FROM events WHERE kind = 'drain.refusal' AND object_id = 'run-item-greet-a1-n2'`); n != 0 {
				t.Fatalf("unrelated item was refused %d time(s), want 0", n)
			}
			waiting, err := runInWorld(t, d.world, d.world.RepoDir, "tillr", "view", "waiting", "--store", d.world.StorePath)
			if err != nil {
				t.Fatalf("tillr view waiting: %v\n%s", err, waiting)
			}
			if !strings.Contains(waiting, "item-broken") || !strings.Contains(waiting, "trunk-broken") || !strings.Contains(waiting, "not waiting on owner") {
				t.Fatalf("tillr view waiting does not show item-broken waiting uncharged on the trunk repair:\n%s", waiting)
			}
			d.release(t, "fixer-hold")

			// An empty queue can precede the asynchronous proof of the final landing.
			d.waitStore(t, "item-broken landed", `SELECT COUNT(*) FROM items WHERE item_id = 'item-broken' AND state = 'landed'`)
			d.waitGreenRef(t, d.git(t, "rev-parse", "main"))
			if out, err := runTillrInWorld(t, ctx, d.world, d.sp,
				"drain", "stop", "--root", d.world.RepoDir, "--store", d.world.StorePath,
			); err != nil {
				t.Fatalf("tillr drain stop: %v\n%s", err, out)
			}
			d.finish(t, ctx)

			subjects := d.mainSubjects(t)
			want := []string{"feat(greet): update the greeting", "fix(broken): clear the lint finding", "docs(broken): annotate the package"}
			if strings.Join(subjects, "\n") != strings.Join(want, "\n") {
				t.Fatalf("final main = %q, want %q (the fixer lands before the item it held)", subjects, want)
			}
			if green, head := d.git(t, "rev-parse", "refs/tillr/green"), d.git(t, "rev-parse", "main"); green != head {
				t.Fatalf("refs/tillr/green = %s, want main %s", green, head)
			}
			for _, id := range []string{"item-greet", "item-broken"} {
				if st := queryItemState(t, ctx, d.world.StorePath, id); st != "landed" {
					t.Fatalf("%s = %q, want landed", id, st)
				}
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(*) FROM items WHERE item_id GLOB 'fixer-main-*' AND state = 'landed'`); n != 1 {
				t.Fatalf("landed fixer-main-<sha12> items = %d, want 1", n)
			}
			// The fixer's Phase 1 named-check gate judges only lint-tree (not suite-heavy)
			// and records logs/fixer-named.log + gate.verdict.json.
			namedLogs, _ := filepath.Glob(filepath.Join(d.world.RepoDir, ".tillr", "loop", "run-fixer-main-*", "logs", "fixer-named.log"))
			if len(namedLogs) != 1 {
				t.Fatalf("fixer-named.log files = %v, want exactly one", namedLogs)
			}
			verdictFiles, _ := filepath.Glob(filepath.Join(d.world.RepoDir, ".tillr", "loop", "run-fixer-main-*", "gate.verdict.json"))
			if len(verdictFiles) != 1 {
				t.Fatalf("fixer gate.verdict.json files = %v, want exactly one", verdictFiles)
			}
			verdictRaw, err := os.ReadFile(verdictFiles[0])
			if err != nil {
				t.Fatal(err)
			}
			var gv struct {
				Payload struct {
					Result string `json:"result"`
					Checks []struct {
						CheckID string `json:"check_id"`
						Result  string `json:"result"`
					} `json:"checks"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(verdictRaw, &gv); err != nil {
				t.Fatalf("parse fixer gate.verdict.json: %v\n%s", err, verdictRaw)
			}
			if gv.Payload.Result != "pass" {
				t.Fatalf("fixer gate.verdict.json result = %q, want pass\n%s", gv.Payload.Result, verdictRaw)
			}
			var sawLint, sawSuite bool
			for _, c := range gv.Payload.Checks {
				if c.CheckID == "lint-tree" && c.Result == "pass" {
					sawLint = true
				}
				if c.CheckID == "suite-heavy" {
					sawSuite = true
				}
			}
			if !sawLint || sawSuite {
				t.Fatalf("fixer gate.verdict.json checks = %+v, want only lint-tree pass (no suite-heavy)", gv.Payload.Checks)
			}
		})
	}
}

// wrapLandWithBarrier clones srcBinDir into a bin directory and wraps tillr-land so its
// first `pass` invocation pauses on barrier until released, preventing an early
// landing from canceling a peer lane's still-finishing gate before it reaches
// the lander.
func wrapLandWithBarrier(t *testing.T, srcBinDir, barrier string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(srcBinDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		srcPath := filepath.Join(srcBinDir, e.Name())
		dstPath := filepath.Join(dst, e.Name())
		if e.Name() == "tillr-land" {
			script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "pass" ]; then
  b="$TILLR_FAKE_STATE_DIR/barriers"
  mkdir -p "$b"
  if [ ! -f "$b/%s.release" ]; then
    : > "$b/%s.reached"
    while [ ! -f "$b/%s.release" ]; do
      sleep 0.01
    done
  fi
fi
exec %q "$@"
`, barrier, barrier, barrier, srcPath)
			if err := os.WriteFile(dstPath, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		linkOrCopyTestBinary(t, srcPath, dstPath)
	}
	return dst
}

// linkOrCopyTestBinary places a regular file at dstPath holding the bytes of
// srcPath (resolving any symlink first), via hard link with a copy fallback.
// It must not be a symlink: siblings.Resolve follows symlinks and would then
// find the unwrapped sibling beside the real file, bypassing the wrapper.
func linkOrCopyTestBinary(t *testing.T, srcPath, dstPath string) {
	t.Helper()
	if real, err := filepath.EvalSymlinks(srcPath); err == nil {
		srcPath = real
	}
	if err := os.Link(srcPath, dstPath); err == nil {
		return
	}
	data, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dstPath, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestScenarioConflictRepair(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "conflict-repair")
	for _, target := range activeWorkflowBackends {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()

			binDir := wrapLandWithBarrier(t, sharedBinDir, "land-first")
			d := startLiveDrainWithBinDir(t, ctx, bundleDir, target, binDir, 2)

			// Both lanes branch from the same trunk and are released together, then
			// held inside routes-fast until both are gating on that trunk so neither
			// can land before the other enters its gate. The land-first barrier then
			// holds the first `tillr-land pass` until both candidates have completed
			// gating and recorded `drain.gated` (strictly after unregisterActiveGate),
			// preventing checkActiveGatesOnTrunkMove from canceling the peer's gate
			// before it reaches the lander's squash-conflict check.
			d.reached(t, "lane-one-ready")
			d.reached(t, "lane-two-ready")
			d.release(t, "lane-one-ready")
			d.release(t, "lane-two-ready")
			d.reached(t, "gate-one")
			d.reached(t, "gate-two")
			d.release(t, "gate-one")
			d.release(t, "gate-two")
			d.waitStore(t, "both candidates gated", `SELECT COUNT(DISTINCT json_extract(payload, '$.item_id')) >= 2 FROM events WHERE kind = 'drain.gated'`)
			d.reached(t, "land-first")
			d.release(t, "land-first")

			d.finish(t, ctx)

			const q = `SELECT COUNT(*) FROM landings WHERE result = 'squash-conflict'`
			if n := d.storeInt(t, ctx, q); n != 1 {
				t.Fatalf("squash-conflict landings = %d, want 1", n)
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(DISTINCT item_id) FROM landings WHERE result = 'landed' AND item_id IN ('item-route-one', 'item-route-two')`); n != 2 {
				t.Fatalf("items with a landed landing = %d, want both", n)
			}
			if n := d.storeInt(t, ctx, `SELECT COUNT(*) FROM landings l WHERE l.result = 'landed' AND EXISTS (
				SELECT 1 FROM landings c WHERE c.item_id = l.item_id AND c.result = 'squash-conflict')`); n != 1 {
				t.Fatalf("landed repairs of a conflicted item = %d, want 1", n)
			}
			routes := d.git(t, "show", "main:shared/routes.go")
			for _, want := range []string{`"/users/v1"`, `"/users/v2"`} {
				if !strings.Contains(routes, want) {
					t.Fatalf("shared/routes.go on main lacks %s:\n%s", want, routes)
				}
			}
			if subjects := d.mainSubjects(t); len(subjects) != 2 {
				t.Fatalf("main subjects = %q, want one landing per item", subjects)
			}
		})
	}
}
