---
title: "Cross-process ownership leases and bounded orphan recovery for detached worktree slots"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - drain
  - detachedpool
  - worktrees
  - gc
  - reliability
  - design
summary: "Adds per-slot kernel flock ownership leases outside detached checkout trees in tools/tillr-drain/internal/detachedpool, enumerates bounded repository-scoped current and legacy detached roots (including legacy /tmp/tillr-ephemeral after root-selection moves), and introduces fail-closed, bounded orphan recovery for clean unlocked abandoned detached slots at drain restart, during periodic dirgc maintenance, and in tillr-drain gc with structured reclamation and retention evidence."
depends-on:
  - tiered-scratch-placement-and-worktree-gc.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Cross-process ownership leases and bounded orphan recovery for detached worktree slots

**Status:** 2026-12-23. Decided; not built (verified on `HEAD` `3b5dcddb6aa86f0e202c2b79016fbe95fda62355`). Decisions [`D-DSOR1`](#D-DSOR1) through [`D-DSOR5`](#D-DSOR5) in the [Decision Ledger](#5-decision-ledger) are designer's decisions made in answer to an operator-filed request (`TILLR-477` consumer report); none is an owner ruling, and the owner may overturn any of them. No owner ruling is quoted here.

> **In short.** `detachedpool.Pool` currently tracks `idle` and `inUse` detached worktrees only in memory, so another drain process cannot tell a live pool's idle warm slot from a crashed pool's abandoned slot. Each `detachedpool.Pool` will hold a per-slot advisory `flock` on a sibling dotfile outside the worktree (`<parent>/.<slot-name>.owner.lock`) for the entire lifetime of the slot across both `inUse` and `idle` states; on unexpected exit the kernel releases the lock atomically without PID-reuse races or raw process signaling. A bounded, fail-closed `RecoverAbandoned` sweeper in `tools/tillr-drain/internal/detachedpool` will reclaim clean, unlocked, registered abandoned slots of the current repository across current and legacy detached roots (including legacy `/tmp/tillr-ephemeral` when root selection moves) at drain restart, during periodic maintenance, and in standalone `tillr-drain gc` — independent of any new slot allocation — while preserving live active and live idle slots, unleased/uncertain slots, dirty or locked worktrees, and other repositories' slots, and recording structured reclamation and retention evidence.

**Why it matters.** A consumer (`TILLR-477`, `forms-auto-qa`) accumulated a 779 MB unlocked detached checkout under `/tmp/tillr-ephemeral/<repo-scope>/detached/slot-*` after an unexpected drain exit and had to remove it manually. `(*Pool).createSlot` invokes `ClearAbandoned` only on first allocation per parent, and `boundary.ReleaseAbandonedUnder` handles only registrations still locked `"initializing"`. Conversely, `(*Loop).cleanupOrphanedReplayWorktrees` at startup currently falls through to a catch-all directory loop that kills holders and removes untracked directories under only the current root without cross-process pool ownership checks, dirty checks, or legacy-root coverage.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions is preferred when standing rulings and standard engineering practice settle the design: preserving live warm pools follows [Operating rulings Section 0.3](../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription), automatic recovery without waking the whale follows [Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), keeping recovery language-agnostic follows [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), and kernel-managed advisory `flock` leases already govern lane claims (`tools/tillr-drain/internal/lanelock/lock.go`), roll sessions (`tools/tillr-roll/roll/roll.go`), and watch receivers (`tools/tillr/watch/receiver.go`).

---

## 1. Diagnosis on `3b5dcddb6aa86f0e202c2b79016fbe95fda62355`

Direct inspection of `HEAD` (`3b5dcddb6aa86f0e202c2b79016fbe95fda62355`) establishes four facts:

1. **Detached-pool ownership is process-local only.** `Pool` in [`tools/tillr-drain/internal/detachedpool/pool.go`](../../tools/tillr-drain/internal/detachedpool/pool.go) stores `idle []string` and `inUse map[string]bool` solely in memory, and `(*Pool).Owns` checks only those in-memory structures. Four production call sites construct `detachedpool.Pool`: `(*ProcessSteps).detachedWorktreePool` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), `(*Loop).detachedPool` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), `tools/tillr-drain/heavyrun/heavy_proof_supervisor.go` (a separate detached OS process that can outlive or run concurrently with `tillr-drain loop`), and the fallback pool in [`tools/tillr-drain/internal/mechanic/suite.go`](../../tools/tillr-drain/internal/mechanic/suite.go). A live pool's idle slot holds no working directory, command-line argument, `GIT_WORK_TREE` environment variable, or open file descriptor inside the checkout, so `boundary.HoldersOfWorktree` in [`tools/tillr-drain/internal/boundary/abandoned_registration.go`](../../tools/tillr-drain/internal/boundary/abandoned_registration.go) cannot distinguish it from an abandoned slot.
2. **Allocation-time cleanup is first-allocation-only and `"initializing"`-only.** `(*Pool).createSlot` calls `cfg.ClearAbandoned` at most once per `parent` (guarded by `p.cleaned[parent]`), and `(*ProcessSteps).clearAbandonedReplays` delegates to `boundary.ReleaseAbandonedUnder`, which inspects only Git registrations whose `<common>/worktrees/<name>/locked` file contains `InitializingLockReason` (`"initializing"`). An ordinary unlocked detached slot left behind by a crashed pool is never touched by `ReleaseAbandonedUnder`, and this `ClearAbandoned` path does not run until a pool allocates a new detached slot under `parent` (contrast the separate startup-only replay reconciliation in item 3 below).
3. **Startup replay reconciliation has an unsafe catch-all directory loop and no legacy-root or periodic coverage.** `(*Loop).Run` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) calls `(*Loop).reconcileOrphanedBaseReplays` -> `(*Loop).cleanupOrphanedReplayWorktrees` in [`tools/tillr-drain/drain/base_replay_events.go`](../../tools/tillr-drain/drain/base_replay_events.go). Its first pass reconciles `*.meta.json`-tracked dead-loop base-replay sessions (verified by `TestStartingLoopEndsDeadLoopsDefaultBaseReplayAndRecordsEndEvent` and `TestStartingLoopEndsDeadLoopsScopedGoReplayAndRecordsEndEvent` in [`tools/tillr-drain/drain/base_replay_orphan_test.go`](../../tools/tillr-drain/drain/base_replay_orphan_test.go)). Its second pass iterates every remaining direct-child directory under `replayParent` not owned by this process's `ProcessSteps` pool and calls `killHolders(wt)` (using `endProcessGroup` / `syscall.Kill`) followed by `removeWorktree(wt)` — without checking cross-process pool ownership (such as a live `heavy_proof_supervisor` pool), worktree dirtiness, Git registration ownership, or fail-closed inspection errors. Moreover, `reconcileOrphanedBaseReplays` runs only at startup, never during periodic maintenance (`(*Loop).runPeriodicDirGC` in [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go)) or standalone `tillr-drain gc` (`gcFace` in [`tools/tillr-drain/gc_face.go`](../../tools/tillr-drain/gc_face.go)), and does not include the legacy `/tmp/tillr-ephemeral` root when `TILLR_EPHEMERAL_DIR` moves root selection elsewhere.
4. **Repository `[storage]` placement keys are not yet deployed on `HEAD`.** `parseStorage` in [`tools/tillr/settings/storage.go`](../../tools/tillr/settings/storage.go) currently accepts only the seven integer retention and compaction keys (`terminal_grace_days` through `compaction_size_threshold_mb`); `ephemeral_dir` and `scratch_dir` from [Tiered scratch placement](./tiered-scratch-placement-and-worktree-gc.md#21-tillrtoml-storage-schema-and-validation-d-tsp1) are not yet built. Detached-pool root resolution on `HEAD` is therefore governed by `EphemeralDirEnv` (`TILLR_EPHEMERAL_DIR`), `ScratchDirEnv` (`TILLR_SCRATCH_DIR`), `LaneRoot`, and `os.TempDir()` in `tools/tillr-drain/internal/detachedpool/pool.go`.

---

## 2. Cross-process slot ownership lease (`D-DSOR1`)

Every `detachedpool.Pool` establishes positive, kernel-managed cross-process ownership for every slot it creates without placing untracked files inside the Git checkout and without raw process signaling.

### 2.1 Sidecar lockfile layout and lifecycle

For any slot directory `<parent>/<slotName>` (where `<slotName>` is generated by `os.MkdirTemp(parent, "slot-")`), its owner lease file is the sibling dotfile:

```text
<parent>/.<slotName>.owner.lock
```

Placing the lease file outside `<slotDir>` guarantees that `git status --porcelain` inside `<slotDir>` never sees it as an untracked file and `git clean -ffdx` inside `(*Pool).reuseSlot` never removes it. Leading with `.` keeps dotfile-skipping scanners (such as `dirgc`) and directory-only scans from treating it as a worktree.

`Pool` gains a mutex-protected `slotLocks map[string]*os.File` field (keyed by `filepath.Clean(dir)`):

1. **Acquisition in `(*Pool).createSlot`:** Inside `p.withRegistryLock`, immediately after `os.MkdirTemp(parent, "slot-")` succeeds and **before** running `git worktree add --detach --force`, `createSlot` opens `<parent>/.<slotName>.owner.lock` with `os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)` (Go's `os.OpenFile` sets `O_CLOEXEC`, so child subprocesses spawned inside the slot do not inherit the lease descriptor) and acquires a non-blocking exclusive advisory flock via `syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)`.
   - If opening or flocking fails, `createSlot` removes the temporary directory and returns an error without running `git worktree add`.
   - If `git worktree add` fails, `createSlot` unlocks/removes the worktree directory and prunes as today, then calls `os.Remove(lockPath)`, unlocks, and closes `f` before returning.
   - On success, `createSlot` stores `f` in `p.slotLocks[filepath.Clean(dir)]` before leaving `withRegistryLock`.
2. **Retention across `inUse` and `idle`:** The open `*os.File` holding `LOCK_EX` remains in `p.slotLocks` while the slot is `inUse`, after `makeRelease` returns the slot to `p.idle`, and across every `(*Pool).reuseSlot` cycle. A live pool's idle slot therefore remains provably owned across processes even when zero processes hold open FDs, `cwd`, argv, or `GIT_WORK_TREE` references inside the checkout.
3. **Release in `(*Pool).destroySlot` and `(*Pool).Close`:** After removing the worktree (`git worktree unlock`, `git worktree remove --force`, `os.RemoveAll(dir)`) under `withRegistryLock`, the pool unlinks `lockPath` (`os.Remove(lockPath)`), then calls `syscall.Flock(int(f.Fd()), syscall.LOCK_UN)` and `f.Close()`, and deletes the entry from `p.slotLocks`. Because `dir` is removed before `lockPath` is unlinked and `LOCK_EX` stays held until after unlink, there is never a window in which a live slot exists on disk with a free owner lock.
4. **Crash behavior:** If the owning process terminates unexpectedly (`SIGKILL`, OOM, panic, host power loss), the OS kernel releases `LOCK_EX` on `.<slotName>.owner.lock` immediately and atomically, leaving both `<slotName>/` and the unlocked `.<slotName>.owner.lock` on disk as positive evidence that the owning pool is gone.

### 2.2 Same-process flock semantics and deadlock freedom

On Linux/Unix, `flock(2)` (`syscall.Flock`) binds to the open file description rather than the process (unlike POSIX `fcntl` record locks, and matching `tools/tillr-drain/internal/lanelock/lock.go` and `tools/tillr/watch/receiver.go`): opening `<lockPath>` a second time in the same process and probing `LOCK_EX|LOCK_NB` returns `EWOULDBLOCK` while the pool holds its descriptor. As defense-in-depth, recovery also checks an optional `LocalOwns` callback (`(*Pool).Owns`) before touching the lockfile.

Deadlock freedom across `WithRegistryLock` and per-slot `flock`:

- `createSlot` acquires `WithRegistryLock` then `LOCK_EX|LOCK_NB` on a freshly generated `slot-*` name (never blocks on a slot lock).
- `destroySlot` and `Close` already hold the slot's `LOCK_EX` from creation and acquire `WithRegistryLock` (never acquire a second slot lock).
- `RecoverAbandoned` acquires `LOCK_EX|LOCK_NB` on at most one candidate slot lock at a time (never blocks on a slot lock), and only when that non-blocking probe succeeds does it acquire `WithRegistryLock` for removal.

No cycle of blocking lock waits can form.

### 2.3 Unleased slots (missing `.owner.lock`) are retained fail-closed

If a `slot-*` directory exists on disk without a corresponding `.<slotName>.owner.lock` file (for example, an idle slot held in memory by a pre-upgrade `tillr-drain` or `heavy_proof_supervisor` process during a rolling upgrade, or a manually created directory), recovery cannot establish whether a live owner exists. Under the fail-closed requirement to preserve uncertain ownership, `RecoverAbandoned` retains the slot with reason `"missing-owner-lock"` and records that retention in its report.

**Rejected alternatives:**

- *Lockfile inside `<slotDir>` (like `<dir>/.tillr-live.lock` in `tools/tillr-drain/internal/gatespans/heavy_tmp.go`):* pollutes `git status --porcelain` (making every clean slot appear dirty) and is deleted by `git clean -ffdx` during `(*Pool).reuseSlot`.
- *PID file with `syscall.Kill(pid, 0)`:* violates the request's prohibition on introducing raw process signaling and is vulnerable to PID reuse unless combined with OS-specific start-tick parsing.
- *`/proc`-only inspection (`HoldersOfWorktree` or open FDs):* cannot distinguish a live pool's idle slot from an abandoned slot.

---

## 3. Bounded root scope and orphan recovery contract (`D-DSOR2`, `D-DSOR3`, `D-DSOR4`)

### 3.1 Bounded repository-scoped detached roots (`D-DSOR2`)

Add `CandidateDetachedRoots(repoRoot, laneRoot, legacyTmpDir string, getenv func(string) string, extraRoots ...string) []string` in `tools/tillr-drain/internal/detachedpool` returning the deduplicated, canonicalized (`canonicalBasePath`) ordered list of repository-scoped detached roots for `repoRoot`:

1. **Current Tier-1 root:** `EphemeralDetachedRoot(repoRoot, getenv(EphemeralDirEnv))`.
2. **Current Tier-2 spillover root (when non-empty):** `ScratchDetachedRoot(repoRoot, laneRoot, getenv(ScratchDirEnv))`.
3. **Fallback lane-root spillover root (when `laneRoot != ""`):** `filepath.Join(canonicalBasePath(laneRoot), FallbackScratchSubdir)` (`.pool-detached`), so spillover slots written before `TILLR_SCRATCH_DIR` was configured are still covered after `TILLR_SCRATCH_DIR` is enabled.
4. **Legacy default ephemeral root:** `EphemeralDetachedRoot(repoRoot, "")` (`<os.TempDir()>/tillr-ephemeral/<repo-scope>/detached`), so slots written under the default ephemeral base before `TILLR_EPHEMERAL_DIR` moved are still covered.
5. **Explicit `/tmp/tillr-ephemeral` root when `os.TempDir()` differs from `/tmp`:** when `legacyTmpDir` is empty and `filepath.Clean(os.TempDir()) != "/tmp"`, include `EphemeralDetachedRoot(repoRoot, filepath.Join("/tmp", "tillr-ephemeral"))` so changing `TMPDIR` away from `/tmp` still covers the legacy `/tmp/tillr-ephemeral/<repo-scope>/detached` path reported in `TILLR-477`. When `RecoverOptions.LegacyTmpDir` is set (for deterministic tests), use `EphemeralDetachedRoot(repoRoot, filepath.Join(opts.LegacyTmpDir, "tillr-ephemeral"))` instead of probing host `/tmp`.
6. **Caller-supplied `RecoverOptions.ExtraRoots` (optional):** accepts additional repository-scoped detached roots (supporting future `.tillr.toml` `[storage] ephemeral_dir` / `scratch_dir` wiring once `D-TSP1`–`D-TSP4` lands, without assuming `[storage]` placement keys exist on `HEAD`).

**Hard scan boundaries:**

- Every default root is strictly scoped to `repoScope(repoRoot)` or `<laneRoot>/.pool-detached`. Recovery never walks `/tmp`, `/tmp/tillr-ephemeral`, or sibling `<other-repo-scope>` directories, and never scans arbitrary user paths.
- Non-existent roots are skipped without error.
- Within each existing root, recovery inspects **only depth-1 direct children** that are real directories (never symlinks, never regular files) whose basename starts with `"slot-"`.

### 3.2 Fail-closed recovery predicate and removal (`D-DSOR3`)

Add `RecoverAbandoned(ctx context.Context, opts RecoverOptions) (RecoveryReport, error)` in a new file `tools/tillr-drain/internal/detachedpool/recover.go` with:

```go
const DefaultMaxRecoverPerPass = 32

type RecoverOptions struct {
    RepoRoot          string
    LaneRoot          string
    Getenv            func(string) string
    LegacyTmpDir      string   // optional override for /tmp in deterministic tests
    ExtraRoots        []string // optional additional detached roots
    LocalOwns         func(wt string) bool
    HoldersOfWorktree func(paths ...string) ([]int, error)
    WithRegistryLock  func(ctx context.Context, repo string, fn func() error) error
    GitEnv            []string
    MaxPerPass        int  // <= 0 defaults to DefaultMaxRecoverPerPass
    DryRun            bool
}
```

When `RepoRoot` is empty or `git -C <RepoRoot> rev-parse --path-format=absolute --git-common-dir` fails, `RecoverAbandoned` fails closed, reclaims nothing, and returns/records the error.

For each candidate root in `CandidateDetachedRoots`, sorted deterministically by entry name, each direct-child `slot-*` directory passes through this ordered fail-closed predicate pipeline:

1. **Non-symlink directory guard:** Skip symlinks (`os.ModeSymlink`) and non-directories.
2. **Local-pool guard:** If `opts.LocalOwns != nil && opts.LocalOwns(slotDir)` -> **retain** (`reason: "live-pool-owner"`).
3. **Owner-lease probe (cross-process active & idle protection):**
   - Open `<parent>/.<slotName>.owner.lock` with `os.OpenFile(lockPath, os.O_RDWR|syscall.O_NOFOLLOW, 0)` (no `O_CREATE`).
   - If `errors.Is(err, os.ErrNotExist)` -> **retain** (`reason: "missing-owner-lock"`).
   - If any other open error (e.g., `ELOOP` symlink, `EACCES`) -> **retain** (`reason: "ownership-inspection-failed"`).
   - Verify `fdStat, err := f.Stat()` succeeds and `fdStat.Mode().IsRegular()` -> on error or non-regular file, close and **retain** (`reason: "ownership-inspection-failed"`).
   - Call `syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)`:
     - On `syscall.EWOULDBLOCK` or `syscall.EAGAIN` -> close and **retain** (`reason: "live-pool-owner"`).
     - On any other error -> close and **retain** (`reason: "ownership-inspection-failed"`).
   - Verify inode stability: `pathStat, err := os.Lstat(lockPath)` and `os.SameFile(fdStat, pathStat)` -> on mismatch/error, unlock, close, and **retain** (`reason: "ownership-inspection-failed"`).
   - Hold `f` open (`LOCK_EX`) through steps 4–7.
4. **Live-process / checkout-holder check (zero raw process signaling):**
   - If `opts.HoldersOfWorktree == nil` -> **retain** (`reason: "ownership-inspection-failed"`).
   - Call `holders, err := opts.HoldersOfWorktree(slotDir)` (wired by `drain` to `boundary.HoldersOfWorktree`, which inspects `/proc/*/cwd`, `/proc/*/cmdline`, and `/proc/*/environ` `GIT_WORK_TREE=` with no `syscall.Kill`).
   - If `err != nil` -> **retain** (`reason: "ownership-inspection-failed"`).
   - If `len(holders) > 0` -> **retain** (`reason: "live-process-holder"`).
5. **Repository isolation, lock, and detached-HEAD proof:**
   - Read `<slotDir>/.git` via `os.Lstat` + `os.ReadFile`; require it to be a regular file (never a symlink or `.git/` directory) carrying `gitdir: <target>`.
   - Resolve `<gitdir>` (canonicalizing symlinks as in `dirgc`'s `linkedWorktreeGitdir` in [`tools/tillr-drain/internal/dirgc/workspace_retention.go`](../../tools/tillr-drain/internal/dirgc/workspace_retention.go)) and verify:
     a. `filepath.Dir(cleanGitdir) == filepath.Join(commonDir, "worktrees")`, AND
     b. `<gitdir>/gitdir` exists and points back to `<slotDir>/.git` (matching literal or symlink-resolved canonical path, as in `findLockedRegistration` in `tools/tillr-drain/internal/boundary/abandoned_registration.go`).
     If either check fails -> **retain** (`reason: "non-owned-registration"`).
   - Stat `<gitdir>/locked`: if it exists -> **retain** (`reason: "locked-worktree"`); on any stat error other than `os.ErrNotExist` -> **retain** (`reason: "ownership-inspection-failed"`).
   - Read `<gitdir>/HEAD`: if read fails -> **retain** (`reason: "ownership-inspection-failed"`); if trimmed content starts with `"ref: "` (attached to a named branch rather than detached) -> **retain** (`reason: "attached-branch"`).
6. **Dirty-state check (fail-closed):**
   - Check `worktreeInProgress(gitdir)` (existing helper in `tools/tillr-drain/internal/detachedpool/pool.go`). If true -> **retain** (`reason: "dirty-worktree"`).
   - Run `git -C <slotDir> --no-optional-locks status --porcelain --untracked-files=normal` with a bounded timeout (15s) and `subprocenv.Git(nil, "").WithMergeRaw(opts.GitEnv...)` (matching `isWorktreeDirty` in [`tools/tillr-drain/internal/dirgc/gc.go`](../../tools/tillr-drain/internal/dirgc/gc.go)).
   - If the command errors -> **retain** (`reason: "dirty-check-failed"`).
   - If output is non-empty -> **retain** (`reason: "dirty-worktree"`).
7. **Pass-cap check and serialized removal:**
   - Measure `slotBytes` (best-effort directory size) for evidence.
   - If `len(report.Reclaimed) >= maxPerPass` -> increment `report.DeferredCount`, **retain** (`reason: "deferred-pass-cap"`), unlock and close `f`, and continue scanning so deferred count and retention evidence are accurate.
   - If `opts.DryRun` -> append to `report.Reclaimed` (`reason: "abandoned-detached-slot"`), add `slotBytes` to `report.FreedBytes`, unlock and close `f` without modifying disk.
   - Otherwise, acquire `opts.WithRegistryLock` (wired to `boundary.WithWorktreeRegistryLock` in `drain`, falling back to direct execution only when `nil` in isolated unit tests):
     - Run `git -C <RepoRoot> worktree remove --force <slotDir>`.
     - If `git worktree remove --force` fails: do **not** fall back to `os.RemoveAll` (fail closed, matching `dirgc.SweepStaleDurableWorktrees`), append the error to `report.Errors`, record as retained (`reason: "remove-failed"`), unlock and close `f`.
     - If `git worktree remove --force` succeeds: remove any empty leftover `<slotDir>` with `os.Remove(slotDir)` (never `os.RemoveAll`), unlink `lockPath` (`os.Remove(lockPath)`), unlock and close `f`, append to `report.Reclaimed` (`reason: "abandoned-detached-slot"`), and add `slotBytes` to `report.FreedBytes`.

After all candidate roots are scanned, when `!opts.DryRun`:

- If `len(report.Reclaimed) > 0`, run `git -C <RepoRoot> worktree prune` once under `opts.WithRegistryLock`.
- For each candidate root, perform bounded, idempotent cleanup of orphaned `.<slotName>.owner.lock` files (matching prefix `".slot-"` and suffix `".owner.lock"`) whose corresponding `<parent>/<slotName>` directory does not exist (`os.IsNotExist`): open with `O_RDWR|syscall.O_NOFOLLOW`, acquire `LOCK_EX|LOCK_NB`, verify regular file + `os.SameFile` + `<parent>/<slotName>` still `os.IsNotExist`, then `os.Remove(lockPath)` before unlocking and closing.

Repeated calls when no new abandoned slots exist are idempotent: `len(Reclaimed) == 0`, no `git worktree prune` runs, and all live/dirty/locked/unleased/foreign slots remain untouched with stable retention reasons.

### 3.3 Integration points without changing proof cadence (`D-DSOR4`)

1. **Drain restart (`tools/tillr-drain/drain/base_replay_events.go` and `tools/tillr-drain/drain/loop.go`):**
   - Keep the first (`*.meta.json`) pass of `cleanupOrphanedReplayWorktrees` intact (including on legacy `<laneRoot>/.replay`) so dead loops' active base-replay sessions still end and emit `BaseReplayEndedKind` (`owner-loop-gone`), keeping `tools/tillr-drain/drain/base_replay_orphan_test.go` passing.
   - Replace the unsafe second (non-`.meta.json` directory) pass of `cleanupOrphanedReplayWorktrees` on detached-pool roots with `l.recoverAbandonedDetachedSlots(ctx, "startup")`, which calls `detachedpool.RecoverAbandoned` across `CandidateDetachedRoots` with `LocalOwns` checking `ps.ownsReplayWorktree` (or `l.heavyState.DetachedPool.Owns` under `l.heavyState.DetachedPoolMu` when already constructed, without forcing lazy construction), `HoldersOfWorktree: boundary.HoldersOfWorktree`, `WithRegistryLock: withWorktreeRegistryLock`, `Getenv: l.getenv` (or `ps.childEnvValue` when `ps != nil`), and `GitEnv: l.cfg.ChildEnv`. Do not call `killHolders` or raw `syscall.Kill` on ordinary detached slots.
   - Startup recovery runs automatically on every `Loop.Run` restart even if the restarted drain never allocates a new detached slot.
2. **Bounded periodic maintenance (`tools/tillr-drain/drain/worktree_collect.go`):**
   - Inside `(*Loop).runPeriodicDirGC` (already rate-limited by `l.actors.ShouldRunDirGC(now, dirgc.DefaultPeriodicInterval)`), invoke `l.recoverAbandonedDetachedSlots(ctx, "periodic")`. This reclaims slots abandoned by crashed detached `heavy_proof_supervisor` or `mechanic` pools while the loop stays running, without adding a new background goroutine or altering heavy-proof cadence.
3. **Standalone CLI GC (`tools/tillr-drain/gc_face.go` and `tools/tillr-drain/internal/dirgc/gc.go`):**
   - Export a helper in `drain` (e.g., `RecoverAbandonedDetachedSlots`) wiring `boundary.WithWorktreeRegistryLock` and `boundary.HoldersOfWorktree`.
   - Call it from `gcFace` (passing `DryRun: *dryRun` and `MaxPerPass: *maxItems` when `*maxItems > 0`) and attach the reclaimed slots to a new `PrunedDetachedSlots []Entry` field on `dirgc.Report` (with `Kind: "detached-slot"`), append retained slots to `rep.Skipped` (with `Kind: "detached-slot"`), and fold `FreedBytes`, `DeferredCount`, and `Errors` into `rep`.
4. **Unchanged interrupted-add recovery:** `(*Pool).createSlot`'s `ClearAbandoned` -> `(*ProcessSteps).clearAbandonedReplays` -> `boundary.ReleaseAbandonedUnder` stays intact for `"initializing"`-locked registrations left by an interrupted `git worktree add`.

---

## 4. Evidence recording and verification scope (`D-DSOR5`)

### 4.1 Reclamation and retention evidence

`detachedpool.RecoverAbandoned` returns a structured `RecoveryReport`:

```go
type SlotRecoveryEntry struct {
    Root   string `json:"root"`
    Name   string `json:"name"`
    Path   string `json:"path"`
    Reason string `json:"reason"`
    Bytes  int64  `json:"bytes,omitempty"`
    Detail string `json:"detail,omitempty"`
}

type RecoveryReport struct {
    DryRun        bool                `json:"dry_run,omitempty"`
    RootsScanned  []string            `json:"roots_scanned,omitempty"`
    Reclaimed     []SlotRecoveryEntry `json:"reclaimed,omitempty"`
    Retained      []SlotRecoveryEntry `json:"retained,omitempty"`
    DeferredCount int                 `json:"deferred_count,omitempty"`
    FreedBytes    int64               `json:"freed_bytes,omitempty"`
    Errors        []string            `json:"errors,omitempty"`
}
```

Closed retention reason strings: `"live-pool-owner"`, `"live-process-holder"`, `"missing-owner-lock"`, `"ownership-inspection-failed"`, `"non-owned-registration"`, `"locked-worktree"`, `"attached-branch"`, `"dirty-worktree"`, `"dirty-check-failed"`, `"deferred-pass-cap"`, and `"remove-failed"`.

Evidence persistence across callers:

- **Drain loop (`(*Loop).recoverAbandonedDetachedSlots`):** When `len(rep.Reclaimed) > 0 || len(rep.Retained) > 0 || len(rep.Errors) > 0`, log a concise summary via `l.reportf` (reclaimed count, freed bytes, retained count with reasons, deferred count, error count) and append a durable event `drain.detached-slot-recovery` (`detachedSlotRecoveryKind`, registered in `tools/tillr-drain/drain/worktree_collect.go`'s `init()` via `event.Register(kind, Utility)` alongside `worktreeCollectedKind`) to `l.cfg.Store` when `l.cfg.Store != ""`.
- **Standalone CLI (`tillr-drain gc`):** Emitted in full by `tillr-drain gc --json` via `dirgc.Report.PrunedDetachedSlots` and `dirgc.Report.Skipped`, and printed in human output (with `rep.Errors` written to stderr).

### 4.2 Deterministic regression test matrix

The build item must include deterministic tests (in `tools/tillr-drain/internal/detachedpool/` and `tools/tillr-drain/drain/`) covering all of:

1. **Crash survival reclaimed without new allocation:** A pool creates an unlocked, clean, registered detached slot (acquiring `.slot-*.owner.lock`), exits/simulates crash (releasing the flock while leaving the worktree and lockfile on disk), and recovery (both unit-level `RecoverAbandoned` and `Loop.Run` restart / `runPeriodicDirGC`) reclaims the slot, prunes its Git registration, removes the lockfile, and records reclamation evidence without allocating any new detached slot.
2. **Legacy root after configuration changes:** A slot abandoned under the default/legacy ephemeral root (`<legacyTmpDir>/tillr-ephemeral/<repo-scope>/detached` or `<laneRoot>/.pool-detached`) is reclaimed after `TILLR_EPHEMERAL_DIR` or `TILLR_SCRATCH_DIR` moves root selection to a new directory.
3. **Live active and live idle pool ownership:** Both an `inUse` slot and an `idle` slot owned by a live `detachedpool.Pool` (with zero open FDs or processes inside the checkout — tested across processes or independent file descriptions without relying on `LocalOwns`) are retained with `"live-pool-owner"`.
4. **Unleased slot retention:** A clean `slot-*` worktree lacking `.owner.lock` is retained with `"missing-owner-lock"`.
5. **Dirty and locked slots:** Slots with modified tracked files, untracked files, an in-progress rebase/merge marker, or an intentional `<gitdir>/locked` file are retained (`"dirty-worktree"`, `"locked-worktree"`).
6. **Ownership-inspection failure (fail-closed):** When `HoldersOfWorktree` returns an error (e.g., unreadable `ProcRoot`), when `HoldersOfWorktree` is nil, or when `.owner.lock` is a symlink or unreadable, the slot is retained (`"ownership-inspection-failed"`).
7. **Repository isolation:** Another repository's detached root is untouched, and a foreign repository's linked worktree placed inside the scanned parent is retained (`"non-owned-registration"`).
8. **Bounded and idempotent repeated recovery:** With more abandoned slots than `MaxPerPass`, pass 1 reclaims exactly `MaxPerPass` and reports `DeferredCount`; subsequent passes drain the remainder; once drained, repeated passes reclaim 0 slots and preserve retained entries with stable reasons.
9. **Existing base-replay orphan reconciliation preserved:** `TestStartingLoopEndsDeadLoopsDefaultBaseReplayAndRecordsEndEvent` and `TestStartingLoopEndsDeadLoopsScopedGoReplayAndRecordsEndEvent` in `tools/tillr-drain/drain/base_replay_orphan_test.go` remain green.
10. **Constraints:** No raw process signaling (`syscall.Kill`) is introduced in `recover.go` or `recoverAbandonedDetachedSlots`, and heavy-proof cadence is unchanged.

---

## 5. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-DSOR1"></a>`D-DSOR1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** `detachedpool.Pool` holds a per-slot advisory `flock` (`LOCK_EX\|LOCK_NB`, `O_CLOEXEC`) on sibling dotfile `<parent>/.<slot-name>.owner.lock` outside the worktree from `createSlot` (before `git worktree add`) across both `inUse` and `idle` states until after worktree removal and lockfile unlink in `destroySlot`/`Close`. Unleased `slot-*` directories lacking `.owner.lock` are retained fail-closed (`"missing-owner-lock"`). **Rejected:** in-worktree lockfile (pollutes `git status` / wiped by `git clean -ffdx`), PID file with `syscall.Kill(pid, 0)`, `/proc`-only holder checks. | 2026-12-23, designer | Kernel releases `flock` atomically on crash without PID-reuse races or raw signaling, and keeps live idle slots protected even with zero open FDs in the checkout. |
| <a id="D-DSOR2"></a>`D-DSOR2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** `CandidateDetachedRoots` enumerates a finite, deduplicated, repository-scoped root set: current Tier-1 (`TILLR_EPHEMERAL_DIR` or `<os.TempDir()>/tillr-ephemeral`), current Tier-2 (`TILLR_SCRATCH_DIR` or `<laneRoot>/.pool-detached`), fallback `<laneRoot>/.pool-detached`, legacy default `<os.TempDir()>/tillr-ephemeral` (plus `/tmp/tillr-ephemeral` when `os.TempDir()` differs from `/tmp`, injectable for tests via `LegacyTmpDir`), and optional caller `ExtraRoots`; scans only depth-1 real `slot-*` directories. **Rejected:** scanning `/tmp` or `/tmp/tillr-ephemeral` across repositories, or assuming unbuilt `.tillr.toml` `[storage]` keys exist. | 2026-12-23, designer | Covers root-selection moves (including `TILLR-477`'s `/tmp/tillr-ephemeral/<repo-scope>/detached`) while strictly preventing arbitrary-path or cross-repo scanning. |
| <a id="D-DSOR3"></a>`D-DSOR3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** `detachedpool.RecoverAbandoned` applies an ordered fail-closed predicate pipeline: local `Owns`, `O_NOFOLLOW` regular-file `flock(LOCK_EX\|LOCK_NB)` + `os.SameFile`, `HoldersOfWorktree` (fail-closed on nil/error/non-empty), Git registration backpointer proof against `<commonDir>/worktrees/` + `<gitdir>/gitdir`, unlocked and detached HEAD check, and bounded `git status --porcelain` + `worktreeInProgress` dirty check; removes only via `git worktree remove --force` under `WithRegistryLock` (never falling back to `os.RemoveAll`), prunes once when slots were reclaimed, cleans orphaned lockfiles, and enforces `MaxPerPass` (default `DefaultMaxRecoverPerPass = 32`). **Rejected:** `os.RemoveAll` fallback on Git refusal, unconditional unlock, unbounded deletion. | 2026-12-23, designer | Guarantees active, idle, dirty, locked, uncertain, and foreign worktrees are never damaged while keeping recovery bounded, serialized, and idempotent. |
| <a id="D-DSOR4"></a>`D-DSOR4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Wire `RecoverAbandoned` into `Loop.Run` startup (replacing the unsafe non-`.meta.json` catch-all loop in `cleanupOrphanedReplayWorktrees` on detached-pool roots while preserving `.meta.json` dead-loop base-replay reconciliation), into `(*Loop).runPeriodicDirGC` on the existing `dirgc.DefaultPeriodicInterval` cadence, and into `gcFace` (`tillr-drain gc`); leave `createSlot`'s `ClearAbandoned` / `boundary.ReleaseAbandonedUnder` intact for `"initializing"`-locked registrations. **Rejected:** keeping blind `killHolders` + `removeWorktree` on detached-pool directories or adding a new timer that alters proof cadence. | 2026-12-23, designer | Reclaims orphans automatically after restart and during bounded maintenance without new allocation, without disturbing live sibling pools, and without changing proof cadence. |
| <a id="D-DSOR5"></a>`D-DSOR5` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Record structured reclamation and retention evidence via `detachedpool.RecoveryReport` (`Reclaimed`, `Retained` with closed reason strings, `DeferredCount`, `FreedBytes`, `Errors`), logged by `l.reportf` and persisted as durable store event `drain.detached-slot-recovery` (`event.Register(..., Utility)`) in `drain`, and exposed in `dirgc.Report.PrunedDetachedSlots` / `dirgc.Report.Skipped` for `tillr-drain gc` and `--json`. **Rejected:** stderr-only logging without retention reasons or structured report fields. | 2026-12-23, designer | Makes both reclaims and fail-closed retentions auditable in tests, drain journals, and operator GC reports. |
