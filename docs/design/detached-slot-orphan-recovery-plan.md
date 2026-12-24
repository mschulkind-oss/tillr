---
title: "Cross-process ownership leases and bounded orphan recovery for detached worktree slots - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-24
planning-actions: none
next: "Build s1: hold the owner lease through failed-add cleanup and stop recovery from clearing a Git lock"
depends-on:
  - detached-slot-orphan-recovery.md
summary: "Three remaining tasks for the detached-slot orphan recovery design, written against 6a338865c2c6. Most of the design landed in 5ea2bd9a and a8456d9a; s1 closes three lease and lock gaps, s2 makes tillr-drain gc cover the default lane root's spillover slots, and s3 adds the missing regression rows. s1 and s2 also repair one unreliable existing test each."
---

# Cross-process ownership leases and bounded orphan recovery for detached worktree slots - implementation plan

**Design:** [`detached-slot-orphan-recovery.md`](./detached-slot-orphan-recovery.md)
**Written against:** `6a338865c2c6`, 2026-12-24.

The design's status line says "not built". The tree says otherwise: `5ea2bd9a` and `a8456d9a` landed most of it. `638cf75d` then added the `[storage]` keys `scratch_dir` and `ephemeral_dir`, which the design calls not yet deployed; `CandidateDetachedRoots` already reads them, so they need no task here. This plan covers only what the tree still lacks. **Do not rebuild what the first table lists.** No task waits on an open question.

**Precedence:** the design wins on behavior, the tree wins on cosmetic facts (a moved line, a renamed helper), and this plan is advice. **Stop and report, without committing,** when a red test does not fail as quoted, a named symbol is gone, the fix needs a file outside the task's fence, or a check outside the task's scope fails.

**Words used here.** A *slot* is one `slot-*` detached worktree. Its *lease* is the sibling file `.<slot-name>.owner.lock`, held with an exclusive `flock` (a kernel file lock) by the pool that made the slot. *Spillover* is the second-choice slot location, `<lane-root>/.pool-detached` unless `TILLR_SCRATCH_DIR` or `[storage] scratch_dir` in `.tillr.toml` is set.

## Already built

| Decision | Where it lives |
| :--- | :--- |
| [`D-DSOR1`](./detached-slot-orphan-recovery.md#D-DSOR1) lease | `acquireOwnerLock`, `releaseOwnerLock` in [`tools/tillr-drain/internal/detachedpool/recover.go`](../../tools/tillr-drain/internal/detachedpool/recover.go); `slotLocks`, `createSlot`, `destroySlot`, `Close` in [`tools/tillr-drain/internal/detachedpool/pool.go`](../../tools/tillr-drain/internal/detachedpool/pool.go) |
| [`D-DSOR2`](./detached-slot-orphan-recovery.md#D-DSOR2) roots | `CandidateDetachedRoots` in `recover.go` |
| [`D-DSOR3`](./detached-slot-orphan-recovery.md#D-DSOR3) predicate and removal | `RecoverAbandoned`, `recoverSlot`, `registeredGitdir`, `CleanOrphanOwnerLocks` in `recover.go` |
| [`D-DSOR4`](./detached-slot-orphan-recovery.md#D-DSOR4) callers | `reconcileOrphanedBaseReplays` in [`tools/tillr-drain/drain/base_replay_events.go`](../../tools/tillr-drain/drain/base_replay_events.go) (startup), `runPeriodicDirGC` in [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) (periodic), `gcFace` in [`tools/tillr-drain/gc_face.go`](../../tools/tillr-drain/gc_face.go) (command line) |
| [`D-DSOR5`](./detached-slot-orphan-recovery.md#D-DSOR5) evidence | [`tools/tillr-drain/internal/detachedrecovery/recovery.go`](../../tools/tillr-drain/internal/detachedrecovery/recovery.go), `Report.PrunedDetachedSlots` in [`tools/tillr-drain/internal/dirgc/gc.go`](../../tools/tillr-drain/internal/dirgc/gc.go) |

## Gaps found

Each was reproduced on 2026-12-24 by running the test given in its task on the commit above. A trial fix of the shape described turned every one green; the trial was then reverted.

| Gap | Effect | Task |
| :--- | :--- | :--- |
| `recoverSlot` runs `git worktree unlock` just before removal | A Git lock taken after the lock check is erased and the slot deleted. [`D-DSOR3`](./detached-slot-orphan-recovery.md#D-DSOR3) rejects unconditional unlock. | `s1` |
| `createSlot` releases the lease before it cleans up a failed `git worktree add` | A partly made slot is on disk with no lease. [`D-DSOR1`](./detached-slot-orphan-recovery.md#D-DSOR1) holds the lease until the slot is gone. | `s1` |
| `acquireOwnerLock` unlinks the lease file when it loses the `flock` | The loser deletes a live owner's lease. | `s1` |
| `gcFace` passes `--lane-root` alone, which defaults to empty | Plain `tillr-drain gc --root <repo>` never scans `.tillr/lanes/.pool-detached`, though the rest of that command scans `.tillr/lanes`. | `s2` |
| `TestRecoverKeepsLiveActiveAndIdleSlotsOwnedByAnotherPool` stops referring to its pool before recovery runs | A garbage collection at that point closes the pool's lease files, so recovery rightly reclaims the slot and the test fails now and then. The product code is correct. | `s1` |
| `TestGCFaceUsageAndExecution` inherits `TILLR_SCRATCH_DIR` | Since `638cf75d` that variable also moves the run-log directory, so the test fails wherever it is set, including under a worker's `go` command. | `s2` |
| Five retention cases, and the restart path after `TILLR_SCRATCH_DIR` moves, have no test | They behave correctly today and could regress unseen ([Section 4.2](./detached-slot-orphan-recovery.md#42-deterministic-regression-test-matrix)). | `s3` |

## Map

| Path | Change | Task |
| :--- | :--- | :--- |
| `tools/tillr-drain/internal/detachedpool/recover.go` | remove the unlock call and the losing-side unlink | `s1` |
| `tools/tillr-drain/internal/detachedpool/pool.go` | move the lease release in `createSlot` | `s1` |
| `tools/tillr-drain/internal/detachedpool/recover_test.go`, `tools/tillr-drain/internal/detachedpool/pool_test.go` | new tests; keep one existing test's pool alive | `s1`, `s3` |
| `tools/tillr-drain/gc_face.go`, `tools/tillr-drain/gc_face_test.go` | pass spillover roots; new test; isolate one existing test | `s2` |
| `tools/tillr-drain/drain/base_replay_orphan_test.go` | restart test | `s3` |
| `yolo-packs/tillr/`, `tools/tillr/buildstamp/support-revision` | generated by `just pack-sync`; never edit by hand | all |

## Reuse

- `initTestRepo` (`pool_test.go`) builds a two-commit repository. `recoverGetenv`, `recoverTestOpts`, `mustRecover`, `reasonsOf` and `crashPool` (`recover_test.go`) build, crash and inspect a pool.
- `gcChildFixture` and `captureDispatch` (`gc_face_test.go`) make a store and run the real command. The fixture clears the durable-scratch environment variable, so the test never sweeps real worktrees.
- `committedRoot`, `initEmptyStore`, `minimalDrainPolicy`, `executable` and `noopStager` (`tools/tillr-drain/drain`) are what the existing orphan tests use to run a whole `Loop.Run`.
- `dirgc.CollectLaneRoots(root, extra)` already lists the lane roots `gc` inspects.

## Traps

- **Keep the non-slot pass in `cleanupOrphanedReplayWorktrees`.** It looks like the unsafe loop [`D-DSOR4`](./detached-slot-orphan-recovery.md#D-DSOR4) replaces, but it already skips `slot-*`. It clears `go-replay-*` scratch, which `TestStartingLoopEndsDeadLoopsScopedGoReplayAndRecordsEndEvent` needs gone. That test must stay green under the design.
- **Keep `TestArchitecture` green.** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes on `6a338865c2c6`. It refuses new domain files in `tools/tillr-drain/drain/`, so add no non-test `.go` file there.
- **The `detachedpool` tests are slow under load.** The `s1` verify selection took between 20 and 58 seconds on 2026-12-24, so its commands allow 180 seconds. A timeout there is not a deadlock by itself.
- **Keep a live pool reachable in tests.** A test that expects a pool to hold its leases must use the pool after the check, for example with `runtime.KeepAlive(pool)`. Otherwise the garbage collector may close the lease files early.
- **A single `--force` is the protection.** `git worktree remove --force` refuses a locked worktree; `--force --force` does not. Never double it.
- **`destroySlot` and `Close` keep their unlock calls.** Those remove the pool's own slots while holding the lease. Only recovery must respect a lock.
- **Do not edit the parent design in any task.** Sibling tasks sync against it. Its stale status line is corrected when the design graduates to a system reference.

## Tasks

The order is serial. All three regenerate the same pack mirror and `support-revision` file, and `s1` and `s3` share a test file, so parallel lanes would conflict.

For every task: stage new files, run `just format`, run `just pack-sync`, and commit the mirror in the same commit. Report the red output, the green output, and anything the tree forced.

### Task s1: Hold the owner lease through failed-add cleanup and never clear a Git lock during recovery

**Settled, do not re-open.** The lease stays held until after the slot is removed ([`D-DSOR1`](./detached-slot-orphan-recovery.md#D-DSOR1)). Recovery removes only with `git worktree remove --force`, never unlocks unconditionally, and never falls back to `os.RemoveAll` ([`D-DSOR3`](./detached-slot-orphan-recovery.md#D-DSOR3)). A slot Git refuses to remove is retained as `remove-failed`.

**Tests first.** Put the first in `recover_test.go` and the other two in `pool_test.go` (add the `time` import there):

```go
func TestRecoverKeepsSlotLockedAfterInspection(t *testing.T) {
	repo, rev1, _ := initTestRepo(t)
	getenv := recoverGetenv(t.TempDir())
	pool := New(Config{RepoRoot: repo, Getenv: getenv})
	dir, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	crashPool(pool)

	opts := recoverTestOpts(repo, t.TempDir(), getenv)
	locked := false
	opts.WithRegistryLock = func(_ context.Context, _ string, fn func() error) error {
		if !locked {
			locked = true
			if out, err := exec.Command("git", "-C", repo, "worktree", "lock", "--reason", "operator", dir).CombinedOutput(); err != nil {
				t.Fatalf("worktree lock: %v\n%s", err, out)
			}
		}
		return fn()
	}
	rep := mustRecover(t, opts)
	if got := reasonsOf(rep.Retained)[dir]; got != ReasonRemoveFailed || len(rep.Reclaimed) != 0 {
		t.Fatalf("slot locked before removal: want retained %q, got %q (reclaimed %+v)", ReasonRemoveFailed, got, rep.Reclaimed)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("locked slot removed: %v", err)
	}
}

func TestCreateSlotHoldsLeaseThroughFailedAddCleanup(t *testing.T) {
	repo, _, _ := initTestRepo(t)
	parent := t.TempDir()
	cleanups := 0
	pool := New(Config{RepoRoot: repo, UnlockWorktree: func(_ context.Context, _, _, dir string) (string, time.Time, bool, error) {
		cleanups++
		f, err := os.OpenFile(ownerLockPath(dir), os.O_RDWR, 0)
		if err != nil {
			t.Errorf("owner lease missing during failed-add cleanup: %v", err)
			return "", time.Time{}, false, nil
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			t.Error("owner lease free during failed-add cleanup")
		}
		return "", time.Time{}, false, nil
	}})
	if _, err := pool.createSlot(context.Background(), parent, "no-such-revision"); err == nil {
		t.Fatal("createSlot succeeded for a missing revision")
	}
	if cleanups != 1 {
		t.Fatalf("cleanup callbacks = %d, want 1", cleanups)
	}
	left, err := os.ReadDir(parent)
	if err != nil || len(left) != 0 {
		t.Fatalf("failed add left %v (err %v)", left, err)
	}
}

func TestAcquireOwnerLockKeepsLeaseHeldElsewhere(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "slot-held")
	held, err := acquireOwnerLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOwnerLock(dir, held)
	if second, err := acquireOwnerLock(dir); err == nil {
		second.Close()
		t.Fatal("second acquire succeeded")
	}
	if _, err := os.Stat(ownerLockPath(dir)); err != nil {
		t.Fatalf("losing acquire unlinked the live lease: %v", err)
	}
}
```

Red command: `go -C tools/tillr-drain test -timeout 60s ./internal/detachedpool -run 'TestRecoverKeepsSlotLocked|TestCreateSlotHoldsLease|TestAcquireOwnerLockKeeps'`. Expected failures, one per test:

- `slot locked before removal: want retained "remove-failed", got ""`
- `owner lease missing during failed-add cleanup`
- `losing acquire unlinked the live lease`

**Change.**

- `recoverSlot` in `recover.go`: delete the `worktree unlock` call in the removal closure.
- `acquireOwnerLock` in `recover.go`: when `syscall.Flock` fails, close the descriptor and return the error; do not unlink.
- `createSlot` in `pool.go`: in the failed `git worktree add` branch, call `releaseOwnerLock(dir, lock)` after the `worktree prune`, just before the return.
- `TestRecoverKeepsLiveActiveAndIdleSlotsOwnedByAnotherPool` in `recover_test.go`: add `runtime.KeepAlive(pool)` as its last line and import `runtime`. To see the failure first, put `runtime.GC()` and a 50 ms sleep just before its `mustRecover` call; remove both afterward.

**Fence.** `tools/tillr-drain/internal/detachedpool/` and the generated mirror only.

**Commit message:** `fix(tillr-drain): hold slot leases through failed adds and respect late worktree locks`

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 180s ./internal/detachedpool -run 'TestRecover|TestCreateSlot|TestAcquireOwner|TestPool' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** A slot that gains a Git worktree lock after recovery's lock check stays on disk and is retained as `remove-failed`, shown by `TestRecoverKeepsSlotLockedAfterInspection`.
  - **c2:** When `git worktree add` fails, `createSlot` holds the lease until cleanup finishes and leaves neither slot nor lease behind, shown by `TestCreateSlotHoldsLeaseThroughFailedAddCleanup`.
  - **c3:** A lease acquire that loses the `flock` leaves the live owner's lease file in place, shown by `TestAcquireOwnerLockKeepsLeaseHeldElsewhere`.
  - **c4:** `TestRecoverKeepsLiveActiveAndIdleSlotsOwnedByAnotherPool` keeps its pool reachable until its last check, so a garbage collection cannot release the leases it tests.

### Task s2: Reclaim spillover slots under the default lane roots in tillr-drain gc

**Settled, do not re-open.** `<lane-root>/.pool-detached` is a recovery root, and callers may add roots through `RecoverOptions.ExtraRoots` ([`D-DSOR2`](./detached-slot-orphan-recovery.md#D-DSOR2)). `tillr-drain gc` reports reclaimed slots in `pruned_detached_slots` ([`D-DSOR5`](./detached-slot-orphan-recovery.md#D-DSOR5)).

**Test first.** Add to `tools/tillr-drain/gc_face_test.go`, importing `internal/detachedpool`:

```go
func TestGCFaceReclaimsSpilloverSlotUnderDefaultLaneRoot(t *testing.T) {
	root, _, _, _ := gcChildFixture(t)
	t.Setenv(detachedpool.EphemeralDirEnv, t.TempDir())
	t.Setenv(detachedpool.ScratchDirEnv, "")
	git := func(args ...string) {
		t.Helper()
		args = append([]string{"-C", root, "-c", "user.name=Test User", "-c", "user.email=test@example.com"}, args...)
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main")
	git("commit", "--allow-empty", "-m", "base")
	parent := filepath.Join(root, ".tillr", "lanes", detachedpool.FallbackScratchSubdir)
	slot := filepath.Join(parent, "slot-abandoned")
	git("worktree", "add", "--detach", "--force", slot, "HEAD")
	lease := filepath.Join(parent, ".slot-abandoned.owner.lock")
	if err := os.WriteFile(lease, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gc := func(args ...string) dirgc.Report {
		t.Helper()
		code, out, errOut := captureDispatch(t, append([]string{"gc", "--root", root, "--json"}, args...)...)
		if code != record.ExitOK {
			t.Fatalf("gc %v = (%d, %q)", args, code, errOut)
		}
		var rep dirgc.Report
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatalf("decoding gc report: %v\n%s", err, out)
		}
		return rep
	}
	if rep := gc("--dry-run"); len(rep.PrunedDetachedSlots) != 1 || rep.PrunedDetachedSlots[0].Path != slot {
		t.Fatalf("dry run pruned_detached_slots = %+v, want %s", rep.PrunedDetachedSlots, slot)
	}
	if _, err := os.Stat(slot); err != nil {
		t.Fatalf("dry run removed the slot: %v", err)
	}
	if rep := gc(); len(rep.PrunedDetachedSlots) != 1 {
		t.Fatalf("pruned_detached_slots = %+v, want 1", rep.PrunedDetachedSlots)
	}
	for _, path := range []string{slot, lease} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived gc: %v", path, err)
		}
	}
}
```

Red command: `go -C tools/tillr-drain test -timeout 60s . -run '^TestGCFaceReclaimsSpillover'`. Expected failure: `dry run pruned_detached_slots = [], want` followed by the slot path.

**Change.** In `gcFace`, before calling `RecoverAbandonedDetachedSlots`, append `<root>/.pool-detached` to `slotOpts.ExtraRoots` for each root from `dirgc.CollectLaneRoots(*root, *laneRoot)`. Use `detachedpool.FallbackScratchSubdir` for the name. `CandidateDetachedRoots` removes duplicates and `RecoverAbandoned` skips roots that do not exist, so no extra checks are needed.

In `TestGCFaceUsageAndExecution`, add `t.Setenv(detachedpool.ScratchDirEnv, "")` as the first line. To see the failure first, run it with `TILLR_SCRATCH_DIR` set to an empty directory: it reports no pruned loop run where it wants one.

**Fence.** `gc_face.go`, `gc_face_test.go` and the generated mirror. Do not change the `--lane-root` default: `dirgc.Run` reads the same flag.

**Commit message:** `fix(tillr-drain): reclaim default lane-root spillover slots in gc`

- **Seat:** build
- **After:** s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestGCFace' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tillr-drain gc --root <repo> --json` with no `--lane-root` reclaims an abandoned slot under `.tillr/lanes/.pool-detached`, removes its lease, and lists it in `pruned_detached_slots`, shown by `TestGCFaceReclaimsSpilloverSlotUnderDefaultLaneRoot`.
  - **c2:** The same command with `--dry-run` lists the slot and leaves it on disk, shown by the same test.
  - **c3:** `TestGCFaceUsageAndExecution` passes with `TILLR_SCRATCH_DIR` set in the environment.

### Task s3: Cover the remaining retention reasons and restart recovery after a scratch move

**Settled, do not re-open.** Uncertain, dirty, attached or in-use slots are kept with a stable reason ([`D-DSOR3`](./detached-slot-orphan-recovery.md#D-DSOR3)). A restart reclaims without allocating a slot ([`D-DSOR4`](./detached-slot-orphan-recovery.md#D-DSOR4)).

**These tests pass as written; there is no red step.** They pin behavior that already works. If one fails, stop and report it as a defect.

Add to `recover_test.go`:

```go
func crashedSlot(t *testing.T) (repo, dir string, opts RecoverOptions) {
	repo, rev1, _ := initTestRepo(t)
	getenv := recoverGetenv(t.TempDir())
	pool := New(Config{RepoRoot: repo, Getenv: getenv})
	dir, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	crashPool(pool)
	return repo, dir, recoverTestOpts(repo, t.TempDir(), getenv)
}

func TestRecoverRetentionReasons(t *testing.T) {
	cases := []struct {
		name, want string
		setup      func(t *testing.T, repo, dir string, opts *RecoverOptions)
	}{
		{"untracked", ReasonDirtyWorktree, func(t *testing.T, _, dir string, _ *RecoverOptions) {
			if err := os.WriteFile(filepath.Join(dir, "new.txt"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"rebase", ReasonDirtyWorktree, func(t *testing.T, repo, dir string, _ *RecoverOptions) {
			if err := os.Mkdir(filepath.Join(repo, ".git", "worktrees", filepath.Base(dir), "rebase-merge"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"branch", ReasonAttachedBranch, func(t *testing.T, _, dir string, _ *RecoverOptions) {
			if out, err := exec.Command("git", "-C", dir, "checkout", "-b", "kept").CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}},
		{"holder", ReasonLiveProcessHolder, func(_ *testing.T, _, _ string, o *RecoverOptions) {
			o.HoldersOfWorktree = func(...string) ([]int, error) { return []int{4242}, nil }
		}},
		{"symlink lease", ReasonInspectionFailed, func(t *testing.T, _, dir string, _ *RecoverOptions) {
			target := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.Rename(ownerLockPath(dir), target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, ownerLockPath(dir)); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir, opts := crashedSlot(t)
			tc.setup(t, repo, dir, &opts)
			for pass := 1; pass <= 2; pass++ {
				rep := mustRecover(t, opts)
				if got := reasonsOf(rep.Retained)[dir]; got != tc.want || len(rep.Reclaimed) != 0 {
					t.Fatalf("pass %d: want %q, got %q (reclaimed %+v)", pass, tc.want, got, rep.Reclaimed)
				}
			}
			if _, err := os.Stat(dir); err != nil {
				t.Fatalf("retained slot removed: %v", err)
			}
		})
	}
}
```

Add to `tools/tillr-drain/drain/base_replay_orphan_test.go`:

```go
func TestLoopRestartReclaimsSpilloverSlotAfterScratchDirMoves(t *testing.T) {
	root, _ := committedRoot(t)
	tmp := t.TempDir()
	laneRoot := filepath.Join(tmp, "lanes")
	storePath := filepath.Join(tmp, "state.db")
	initEmptyStore(t, storePath)

	parent := filepath.Join(laneRoot, detachedpool.FallbackScratchSubdir)
	slot := filepath.Join(parent, "slot-abandoned")
	if out, err := exec.Command("git", "-C", root, "worktree", "add", "--detach", "--force", slot, "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	lease := filepath.Join(parent, ".slot-abandoned.owner.lock")
	if err := os.WriteFile(lease, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	steps := &ProcessSteps{
		Root: root, LaneRoot: laneRoot,
		ItemBin: executable(t, `printf '{"kind":"item.sync","payload":{}}\n'`),
		ChildEnv: []string{
			detachedpool.EphemeralDirEnv + "=" + filepath.Join(tmp, "ephemeral"),
			detachedpool.ScratchDirEnv + "=" + filepath.Join(tmp, "moved-scratch"),
		},
	}
	loop, err := NewLoop(LoopConfig{
		ExitWhenDrained: true,
		Root:            root,
		Store:           storePath,
		LaneRoot:        laneRoot,
		Lanes:           []string{"lane-1"},
		Policy:          minimalDrainPolicy(),
		Steps:           steps,
		Stage:           noopStager{},
		QuestionsCmd:    []string{executable(t, "")},
		Report:          io.Discard,
		Now:             time.Now,
	})
	if err != nil {
		t.Fatalf("NewLoop: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	if _, err := loop.Run(ctx); err != nil {
		t.Fatalf("loop.Run: %v", err)
	}
	for _, path := range []string{slot, lease} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived restart: %v", path, err)
		}
	}
	if steps.detachedPool != nil {
		t.Fatal("restart recovery constructed a detached pool")
	}
}
```

**Fence.** The two test files and the generated mirror. No production change.

**Commit message:** `test(tillr-drain): cover detached-slot retention reasons and restart recovery`

- **Seat:** test-write
- **After:** s2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 180s ./internal/detachedpool -run '^TestRecover' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestLoopRestartReclaims|TestPeriodicDirGCReclaims|TestStartingLoopEndsDeadLoops|TestStartupDoesNotEnd)' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `TestRecoverRetentionReasons` shows that untracked files, an in-progress rebase, an attached branch, a live process holder and a symlinked lease each keep the slot with the design's reason on two consecutive passes.
  - **c2:** `TestLoopRestartReclaimsSpilloverSlotAfterScratchDirMoves` shows that `Loop.Run` reclaims a slot left in the lane root after `TILLR_SCRATCH_DIR` moves, without constructing a detached pool.
  - **c3:** Both `TestStartingLoopEndsDeadLoops` tests stay green unchanged.

## After the last task

Graduate the design: move its lasting facts and any trap above that proved real into a reference document, then delete the design and this plan in that commit. The design's "not built" status and its first section describe the tree before `5ea2bd9a`.
