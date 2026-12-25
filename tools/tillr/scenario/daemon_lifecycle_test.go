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
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/fakes"
	"github.com/mschulkind-oss/tillr/procgroup"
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

	cmdCtx, cancelCmd := context.WithCancel(ctx)
	cmd := exec.CommandContext(cmdCtx, filepath.Join(w.BinDir, "tillr"), args...)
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

func runTillrInWorld(t *testing.T, ctx context.Context, w *scenario.World, sp *scenario.ScenarioProvider, args ...string) (string, error) {
	t.Helper()
	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, "tillr"), args...)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	// A regular file keeps detached subprocesses from inheriting one of
	// os/exec's internal copy pipes and making Run wait for their lifetime.
	logFile := openLiveDrainLog(t)
	defer logFile.Close()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	err = cmd.Run()
	out, readErr := os.ReadFile(logFile.Name())
	if readErr != nil {
		return "", errors.Join(err, readErr)
	}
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
			s0, err := store.OpenRead(ctx, d.world.StorePath)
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
			s2, err := store.OpenRead(ctx, d.world.StorePath)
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
			d := launchDrainWithWorld(t, ctx, bundleDir, target, localBin, 2, false, false)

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
			d.waitStore(t, "both items landed", `SELECT CASE WHEN COUNT(*) = 2 THEN 1 ELSE 0 END FROM items WHERE item_id IN ('item-proof-a', 'item-proof-b') AND state = 'landed'`)
			d.release(t, "heavy-mid-flight")

			// Wait for heavy proof to advance refs/tillr/green past Item B before stopping
			// and asserting that green matches main.
			mainSHA := d.git(t, "rev-parse", "main")
			d.waitStore(t, "heavy proof green on main",
				`SELECT COUNT(*) FROM events WHERE kind = 'drain.heavy-progress' AND json_extract(payload, '$.phase') = 'ended' AND json_extract(payload, '$.outcome') = 'green' AND json_extract(payload, '$.tip_sha') = ?`,
				mainSHA,
			)
			env, err := d.world.SandboxEnv("", "")
			if err != nil {
				t.Fatal(err)
			}
			tick := time.NewTicker(50 * time.Millisecond)
			defer tick.Stop()
			for {
				// The proof event can be visible before the green ref is published.
				cmd := exec.CommandContext(d.ctx, "git", "rev-parse", "--verify", "--quiet", "refs/tillr/green")
				cmd.Dir, cmd.Env = d.world.RepoDir, env
				out, err := cmd.CombinedOutput()
				if err == nil && strings.TrimSpace(string(out)) == mainSHA {
					break
				}
				var exit *exec.ExitError
				if err != nil && d.ctx.Err() == nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
					t.Fatalf("read refs/tillr/green: %v\n%s", err, out)
				}
				select {
				case <-d.ctx.Done():
					<-d.done
					t.Fatalf("refs/tillr/green never reached main %s (drain: %v)\n%s", mainSHA, d.runErr, d.out)
				case <-tick.C:
				}
			}

			if out, err := runTillrInWorld(t, ctx, d.world, d.sp,
				"drain", "stop", "--root", d.world.RepoDir, "--store", d.world.StorePath,
			); err != nil {
				t.Fatalf("tillr drain stop: %v\n%s", err, out)
			}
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

func TestScenarioQuotaPauseAndResume(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "quota-pause-and-resume")

	// Structured quota-window refusal (backend_windows + quota_pauses) is
	// emitted by native (and mixed, whose build seat is native) and claude.
	for _, target := range []string{"native", "claude", "mixed"} {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()

			t0 := time.Now().UTC().Truncate(time.Second)
			d := launchDrainWithWorld(t, ctx, bundleDir, target, "", 2, false, false,
				"--classify-unanchored=false", "--now", t0.Format(time.RFC3339))

			// Wait for Run 2 (item-quota-2) to reach peer-mid-work and Run 1 (item-quota-1) to reach quota-trigger.
			d.reached(t, "peer-mid-work")
			d.reached(t, "quota-trigger")

			// Release quota-trigger so Run 1 fires quota_window rejected.
			d.release(t, "quota-trigger")

			// Wait for backend_windows and quota_pauses to be recorded, and for Run 2 to finish pausing.
			d.waitStore(t, "backend_windows", `SELECT COUNT(*) FROM backend_windows`)
			d.waitStore(t, "quota_pauses", `SELECT COUNT(*) FROM quota_pauses`)
			d.waitStore(t, "item-quota-2 paused", `SELECT COUNT(*) FROM runs WHERE item_id = 'item-quota-2' AND state = 'paused'`)
			if target == "claude" {
				d.waitStore(t, "backend_quota", `SELECT COUNT(*) FROM backend_quota`)
			}

			// Stop the first loop cleanly without ending quota-paused runs, then update fake quota
			// and advance --now past resetsAt.
			if out, err := runTillrInWorld(t, ctx, d.world, d.sp,
				"drain", "stop", "--root", d.world.RepoDir, "--store", d.world.StorePath,
			); err != nil {
				t.Fatalf("tillr drain stop: %v\n%s", err, out)
			}
			select {
			case <-d.done:
			case <-ctx.Done():
				t.Fatalf("first drain did not exit: %v", ctx.Err())
			}

			// Reset fake quota reading to 0% utilization with a valid future resets_at.
			t1 := t0.Add(2 * time.Hour)
			quotaPath := filepath.Join(d.world.FakeStateDir, "quota.json")
			futureReset := t1.Add(3 * time.Hour).Format(time.RFC3339)
			resetPayload := fmt.Sprintf(`{"five_hour":{"utilization":0.0,"resets_at":%q},"seven_day":{"utilization":0.0,"resets_at":%q}}`, futureReset, futureReset)
			if err := os.WriteFile(quotaPath, []byte(resetPayload+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			// Start replacement loop with --now past the 3600s reset window.
			d2 := launchDrainOnWorld(t, ctx, d.world, d.sp, 2, false, false,
				"--classify-unanchored=false", "--fallback-poll", "200ms", "--now", t1.Format(time.RFC3339))
			d2.waitStore(t, "both items landed", `SELECT CASE WHEN COUNT(*) = 2 THEN 1 ELSE 0 END FROM items WHERE state = 'landed'`)
			d2.waitStore(t, "both worktrees collected", `SELECT CASE WHEN COUNT(*) >= 2 THEN 1 ELSE 0 END FROM events WHERE kind = 'drain.ended-worktree-collected'`)
			if out, err := runTillrInWorld(t, ctx, d2.world, d2.sp,
				"drain", "stop", "--root", d2.world.RepoDir, "--store", d2.world.StorePath,
			); err != nil {
				t.Fatalf("tillr drain stop d2: %v\n%s", err, out)
			}
			d2.finish(t, ctx)

			// Verify quota_pauses was cleared after both items landed.
			if n := d2.storeInt(t, ctx, `SELECT COUNT(*) FROM quota_pauses`); n != 0 {
				t.Fatalf("expected quota_pauses to be cleared after resume, got %d rows", n)
			}
		})
	}

	t.Run("quota-profile-switch", func(t *testing.T) {
		t.Parallel()
		acquireWorld(t)
		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()

		variantPath := filepath.Join(bundleDir, "quota-profile-switch.json")
		w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
			Dir:           filepath.Join(t.TempDir(), "world"),
			BundlePath:    variantPath,
			TargetBackend: "claude",
			SourceRoot:    sharedRoot,
			BinDir:        sharedBinDir,
		})
		if err != nil {
			t.Fatalf("CreateWorld: %v", err)
		}

		// Write backend-policy.backup.json using pi so switching from primary (claude)
		// to backup succeeds while primary's quota window is closed.
		backupPolicy, err := scenario.CompileSeatProfile(w.Bundle.SeatProfile, "pi")
		if err != nil {
			t.Fatal(err)
		}
		backupBytes, err := json.MarshalIndent(backupPolicy, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.PolicyDir, "backend-policy.backup.json"), append(backupBytes, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}

		sp, err := scenario.StartScenarioProvider(w)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sp.Close)
		if err := w.WriteEnvFile(sp.URL(), sp.QuotaURL()); err != nil {
			t.Fatal(err)
		}

		t0 := time.Now().UTC().Truncate(time.Second)
		future := t0.Add(3 * time.Second).Format(time.RFC3339)
		quotaPath := filepath.Join(w.FakeStateDir, "quota.json")
		if err := os.WriteFile(quotaPath, []byte(fmt.Sprintf(`{"five_hour":{"utilization":100.0,"resets_at":%q},"seven_day":{"utilization":0.0,"resets_at":%q}}`, future, future)), 0o644); err != nil {
			t.Fatal(err)
		}

		// Run drain with --profiles primary,backup: primary is exhausted, so it switches to backup and lands switch_1.
		d := launchDrainOnWorld(t, ctx, w, sp, 1, true, true,
			"--classify-unanchored=false", "--profiles", "primary,backup", "--now", t0.Format(time.RFC3339))
		d.finish(t, ctx)

		// Verify drain.profile-switched to backup was recorded.
		var payloads []string
		s, err := store.OpenRead(ctx, w.StorePath)
		if err != nil {
			t.Fatal(err)
		}
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT payload FROM events WHERE kind = 'drain.profile-switched' ORDER BY seq ASC`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var p string
				if err := rows.Scan(&p); err != nil {
					return err
				}
				payloads = append(payloads, p)
			}
			return rows.Err()
		})
		s.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(payloads) == 0 || !strings.Contains(payloads[0], `"backup"`) {
			t.Fatalf("expected drain.profile-switched to backup, got %v", payloads)
		}
	})
}
