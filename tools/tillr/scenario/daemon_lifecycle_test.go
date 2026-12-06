package scenario_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/fakes"
	"github.com/mschulkind-oss/tillr/scenario"
	"github.com/mschulkind-oss/tillr/store"
)

// startLiveDrainWithOpts starts `tillr drain loop` in a throwaway world with
// optional extra flags and optional custom BinDir.
func startLiveDrainWithOpts(t *testing.T, ctx context.Context, bundle, target, binDir string, lanes int, useProfiles bool, extraArgs ...string) *liveDrain {
	t.Helper()
	return launchDrainWithWorld(t, ctx, bundle, target, binDir, lanes, useProfiles, true, extraArgs...)
}

func launchDrainWithWorld(t *testing.T, ctx context.Context, bundle, target, binDir string, lanes int, useProfiles, exitWhenDrained bool, extraArgs ...string) *liveDrain {
	t.Helper()
	if binDir == "" {
		binDir = sharedBinDir
	}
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
	return launchDrainOnWorld(t, ctx, w, sp, lanes, useProfiles, exitWhenDrained, extraArgs...)
}

func launchDrainOnWorld(t *testing.T, ctx context.Context, w *scenario.World, sp *scenario.ScenarioProvider, lanes int, useProfiles, exitWhenDrained bool, extraArgs ...string) *liveDrain {
	t.Helper()
	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		t.Fatal(err)
	}
	args := []string{
		"drain", "loop",
		"--root", w.RepoDir,
		"--store", w.StorePath,
		"--lane-root", w.LaneRoot,
	}
	if !useProfiles {
		args = append(args, "--policy", w.PolicyPath)
	}
	args = append(args,
		"--rolling", "",
		"--lanes", fmt.Sprintf("%d", lanes),
	)
	if exitWhenDrained {
		args = append(args, "--exit-when-drained")
	}
	args = append(args, extraArgs...)

	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, "tillr"), args...)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	var buf lockedBuffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting tillr drain loop: %v", err)
	}
	d := &liveDrain{
		world:    w,
		barriers: fakes.Barriers{Dir: filepath.Join(w.FakeStateDir, "barriers")},
		done:     make(chan struct{}),
		sp:       sp,
	}
	waitCtx, cancelWait := context.WithCancel(ctx)
	d.ctx = waitCtx
	go func() {
		d.runErr = cmd.Wait()
		d.out = buf.Bytes()
		cancelWait()
		close(d.done)
	}()
	return d
}

func runTillrInWorld(t *testing.T, ctx context.Context, w *scenario.World, sp *scenario.ScenarioProvider, args ...string) (string, error) {
	t.Helper()
	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, "tillr"), args...)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestScenarioRestartMidRun(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "restart-mid-run")
	targets := []string{"native", "pi", "claude", "agy", "muse", "mixed"}
	for _, target := range targets {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()

			localBin := copyBinDirForRestart(t, sharedBinDir)
			d := launchDrainWithWorld(t, ctx, bundleDir, target, localBin, 1, false, false)

			// Wait for the worker to reach the turn-1-done barrier.
			d.reached(t, "turn-1-done")

			// Find the active work run_id and pause it via `tillr run pause` so
			// `tillr-run exec` exercises pause-kind (stops-at-a-gap /
			// stops-where-it-stands / cannot-resume) and records StatePaused.
			var activeRunID string
			s0, err := store.Open(ctx, d.world.StorePath, false)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			err = s0.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT run_id FROM runs WHERE state = 'running' AND run_id LIKE '%-n2%' ORDER BY started_at DESC LIMIT 1`).Scan(&activeRunID)
			})
			s0.Close()
			if err != nil || activeRunID == "" {
				t.Fatalf("querying active work run: err=%v run_id=%q", err, activeRunID)
			}

			if out, err := runTillrInWorld(t, ctx, d.world, d.sp,
				"run", "pause", "--run", activeRunID, "--store", d.world.StorePath,
			); err != nil {
				t.Fatalf("tillr run pause: %v\n%s", err, out)
			}

			// Verify a paused run was recorded with end_cause = 'restart'.
			d.waitStore(t, "paused run row", `SELECT COUNT(*) FROM runs WHERE run_id = ? AND state = 'paused' AND end_cause = 'restart'`, activeRunID)

			// Also exercise an in-place `tillr drain restart --wait` while the
			// paused run is being handed off to the replacement loop.
			drainExe := filepath.Join(localBin, "tillr-drain")
			origBytes, err := os.ReadFile(drainExe)
			if err != nil {
				t.Fatal(err)
			}
			nextExe := drainExe + ".next"
			if err := os.WriteFile(nextExe, append(origBytes, []byte("\n# restart-mid-run\n")...), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(nextExe, drainExe); err != nil {
				t.Fatal(err)
			}
			if out, err := runTillrInWorld(t, ctx, d.world, d.sp,
				"drain", "restart", "--root", d.world.RepoDir, "--store", d.world.StorePath, "--wait",
			); err != nil {
				t.Fatalf("tillr drain restart --wait: %v\n%s", err, out)
			}

			// Wait for the replacement loop to finish landing the item and
			// proving main, then stop the loop cleanly.
			d.waitStore(t, "item-restart-mid landed", `SELECT COUNT(*) FROM items WHERE item_id = 'item-restart-mid' AND state = 'landed'`)
			d.waitStore(t, "worktree collected", `SELECT COUNT(*) FROM events WHERE kind = 'drain.ended-worktree-collected'`)
			if out, err := runTillrInWorld(t, ctx, d.world, d.sp,
				"drain", "stop", "--root", d.world.RepoDir, "--store", d.world.StorePath,
			); err != nil {
				t.Fatalf("tillr drain stop: %v\n%s", err, out)
			}
			d.finish(t, ctx)

			// Verify session handoff semantics per pause-kind from run.allocate / run.resume events.
			var allocSession, resumeSession, freshReason, resumeReason string
			s2, err := store.Open(ctx, d.world.StorePath, false)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			err = s2.ReadTx(ctx, func(r *store.Reader) error {
				_ = r.QueryRow(`SELECT COALESCE(json_extract(payload, '$.session_id'), '') FROM events WHERE kind = 'run.allocate' AND object_id = ? ORDER BY seq ASC LIMIT 1`, activeRunID).Scan(&allocSession)
				return r.QueryRow(`SELECT COALESCE(json_extract(payload, '$.session_id'), ''), COALESCE(json_extract(payload, '$.fresh_reason'), ''), COALESCE(json_extract(payload, '$.resume_reason'), '') FROM events WHERE kind = 'run.resume' AND object_id = ? ORDER BY seq DESC LIMIT 1`, activeRunID).Scan(&resumeSession, &freshReason, &resumeReason)
			})
			s2.Close()
			if err != nil {
				t.Fatalf("querying run.resume for %s: %v", activeRunID, err)
			}
			if resumeSession == "" {
				t.Fatalf("expected non-empty resume session_id for %s", activeRunID)
			}

			switch target {
			case "native", "pi", "claude", "mixed":
				// stops-at-a-gap (native, pi, mixed->native) and stops-where-it-stands (claude)
				// must resume the exact same session_id with fresh_reason="".
				if freshReason != "" {
					t.Fatalf("%s: expected empty fresh_reason, got %q (resume_reason=%q)", target, freshReason, resumeReason)
				}
				if allocSession != "" && allocSession != resumeSession {
					t.Fatalf("%s: expected same session_id across pause/resume, alloc=%q resume=%q", target, allocSession, resumeSession)
				}
			case "agy", "muse":
				// cannot-resume must record fresh_reason="cannot-resume" and mint a fresh continuation session_id.
				if freshReason != "cannot-resume" {
					t.Fatalf("%s (cannot-resume): expected fresh_reason='cannot-resume', got %q", target, freshReason)
				}
				if allocSession != "" && allocSession == resumeSession {
					t.Fatalf("%s (cannot-resume): expected new continuation session_id, got same %q", target, resumeSession)
				}
			}
		})
	}
}

func copyBinDirForRestart(t *testing.T, srcBinDir string) string {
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
		if e.Name() == "tillr-drain" || e.Name() == "tillr" {
			raw, err := os.ReadFile(srcPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dstPath, raw, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.Symlink(srcPath, dstPath); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func TestScenarioRestartDuringTrunkProof(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "restart-during-trunk-proof")
	for _, target := range activeWorkflowBackends {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()

			localBin := copyBinDirForRestart(t, sharedBinDir)
			d := startLiveDrainWithOpts(t, ctx, bundleDir, target, localBin, 2, false)

			// Wait until Item A has landed and SuperviseHeavyProof has paused at heavy-mid-flight,
			// and Item B is paused at item-b-ready.
			d.reached(t, "heavy-mid-flight")
			d.reached(t, "item-b-ready")

			// Verify `tillr drain why` surfaces state while proof is running.
			whyOut, whyErr := runTillrInWorld(t, ctx, d.world, d.sp,
				"drain", "why", "--root", d.world.RepoDir, "--store", d.world.StorePath,
			)
			if whyErr != nil {
				t.Fatalf("tillr drain why mid-proof failed: %v\n%s", whyErr, whyOut)
			}

			// Mutate tillr-drain binary digest and request an in-place restart.
			drainExe := filepath.Join(localBin, "tillr-drain")
			origBytes, err := os.ReadFile(drainExe)
			if err != nil {
				t.Fatal(err)
			}
			nextExe := drainExe + ".next"
			if err := os.WriteFile(nextExe, append(origBytes, []byte("\n# restart-during-proof\n")...), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(nextExe, drainExe); err != nil {
				t.Fatal(err)
			}

			restartOut, restartErr := runTillrInWorld(t, ctx, d.world, d.sp,
				"drain", "restart", "--root", d.world.RepoDir, "--store", d.world.StorePath, "--wait",
			)
			if restartErr != nil {
				t.Fatalf("tillr drain restart --wait failed: %v\n%s", restartErr, restartOut)
			}
			if !strings.Contains(restartOut, "restarted") {
				t.Fatalf("expected restart answer to contain 'restarted', got:\n%s", restartOut)
			}

			// Release Item B so it finishes and gates while heavy proof is in flight or after,
			// then release heavy-mid-flight.
			d.release(t, "item-b-ready")
			d.waitStore(t, "item-proof-b landed", `SELECT COUNT(*) FROM items WHERE item_id = 'item-proof-b' AND state = 'landed'`)
			d.release(t, "heavy-mid-flight")

			d.finish(t, ctx)

			// Verify neither landing was reverted and refs/tillr/green matches main.
			subjects := d.mainSubjects(t)
			for _, sub := range subjects {
				if strings.HasPrefix(sub, "revert:") {
					t.Fatalf("unexpected revert on main: %v", subjects)
				}
			}
			if tips := d.greenTips(t, ctx); len(tips) == 0 {
				t.Fatalf("expected at least one green tip from heavy proof")
			}
		})
	}
}
