---
title: "RAM-backed /tmp for tillr's workspace — build plan"
status: accepted
stage: BUILT
updated: 2026-12-03
planning-actions: none
summary: "Build tasks for workspace-tmpfs-scratch.md against HEAD 9a010977: Tasks s1 through s6 are built (123f510c, 2e3c666b, 70c72ed2, 1a172b7f, de8990ce, aab7689f, a247b891, cd69eafc, 9a010977), relying on yolo's default tmpfs mount plus the 2 GiB drain-tmp-usage-high watch alert without a hard mount cap per OQ-WT1 Option A."
depends-on:
  - workspace-tmpfs-scratch.md
vantage:
  status-chip: true
---

# RAM-backed `/tmp` for tillr's workspace — build plan

**Status:** 2026-12-03 (verified at `9a010977`; targeted tests across `tools/tillr/notify`, `tools/tillr-gate` (`run`, `shards`, `goaffected`), `tools/gate` (`GoBuild`), `tools/tillr-drain` (`TestArchitecture`, `internal/procguard`, `internal/gatespans`, `drain`), and `tools/tillr-watch` pass). Every task in this plan (`s1`–`s6`) has landed on `HEAD`.
**Design stamped at:** `a3aabc06e78e3f010567ae4fa85b7ee70a730ab5`
**Tree verified at:** `9a010977` (2026-12-03)

Companion build plan for [RAM-backed `/tmp` for tillr's workspace, with `/tmp` use measured and shrunk to fit](./workspace-tmpfs-scratch.md) ([§6](./workspace-tmpfs-scratch.md#6-the-first-slice-and-the-build-order)). Every task boundary, item identifier, seat, dependency edge, verification command, and acceptance criterion here is a designer decision (`[designer]`) implementing `D-WT1` through `D-WT7`, never an owner ruling, and the owner may overturn any of them. **Tasks `s1` through `s6` are built** (`123f510c`, `2e3c666b`, `70c72ed2`, `1a172b7f`, `de8990ce`, `aab7689f`, `a247b891`, `cd69eafc`, `9a010977`). [`OQ-WT1`](./workspace-tmpfs-scratch.md#OQ-WT1) and [`OQ-WT2`](./workspace-tmpfs-scratch.md#OQ-WT2) settled on Option A in the parent design's [Decision Ledger](./workspace-tmpfs-scratch.md#decision-ledger) (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn), relying on `yolo`'s default `ephemeral_storage = "tmpfs"` mount plus the `2 GiB` `drain-tmp-usage-high` watch alert without a hard mount cap, and leaving `ephemeral_storage = "tmpfs"` to the separate repository's `yolo-jail.toml`.

## Tasks

### Task s1: Isolate each `tillr-gate` check in a private `/tmp` directory and disable Node compile cache

**Status:** Built (`123f510c`).

Implement Slice 1 ([`workspace-tmpfs-scratch.md` §6.1](./workspace-tmpfs-scratch.md#61-the-first-slice-as-one-behavior), `D-WT1`, `D-WT4`) in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) (`runCheckWithPriorFail` and `checkEnv`). Before starting each check subprocess, allocate a short private directory `/tmp/tc-<pid>-<seq>` (defaulting the parent root to `/tmp`, with an optional test-override env var for isolated unit tests, so downstream `AF_UNIX` paths remain well below Linux's 108-byte `sun_path` limit even when outer `TMPDIR` is deep). Export `TMPDIR=<check-tmp>`, `GOTMPDIR=<check-tmp>`, and `NODE_DISABLE_COMPILE_CACHE=1` in the check's environment unless `check.Env` explicitly overrides a key, remove `<check-tmp>` unconditionally after `endCheckGroup` completes on pass, fail, timeout, or context cancellation, and run `just format` and `just pack-sync`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test ./... -run 'TestRun'`
- **Criteria:**
  - **c1:** Each check spawned by `tillr-gate run` (`runCheckWithPriorFail` in `tools/tillr-gate/run.go`) receives its own private `/tmp/tc-<pid>-<seq>` directory in `TMPDIR` and `GOTMPDIR` plus `NODE_DISABLE_COMPILE_CACHE=1` (preserving any explicit per-check override in `check.Env`).
  - **c2:** When a check exits `0`, exits non-zero, times out, or is killed via context cancellation, `<check-tmp>` and all nested files left by the check or its process group are removed after `endCheckGroup` completes.
  - **c3:** Automated tests in `tools/tillr-gate` verify that (a) a check writing into `$TMPDIR` and `$GOTMPDIR` and invoking `node -e 'require("node:module").enableCompileCache()'` leaves zero entries behind and creates no `/tmp/node-compile-cache` files, and (b) a check killed on cancellation leaves zero `/tmp/tc-*` directories behind, with negative controls proving files written inside `$TMPDIR` existed during execution; `pack-sync` is clean.

### Task s2: Unlink notify `.sock.lock` files on `Serve` exit and honor `TILLR_NOTIFY_DIR`

**Status:** Built (`2e3c666b`).

Implement Slice 2 ([`workspace-tmpfs-scratch.md` §3.2](./workspace-tmpfs-scratch.md#32-writer-by-writer-disposition-d-wt1-through-d-wt5) and [§6.2](./workspace-tmpfs-scratch.md#62-subsequent-slices), `D-WT5`) across [`tools/tillr/notify/notify.go`](../../tools/tillr/notify/notify.go), [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go), [`tools/tillr-drain/drain/examine_coordinator_test.go`](../../tools/tillr-drain/drain/examine_coordinator_test.go), and [`tools/tillr-run/run/notify_exited_test.go`](../../tools/tillr-run/run/notify_exited_test.go). Update `notify.Serve` to unlink `LockPath(sockPath)` (`<sock>.lock`) alongside `<sock>` while still holding `LOCK_EX` before unlocking and closing its lock fd on all exit paths, and verify `os.SameFile` (`fstat` vs `stat`) after `Flock(LOCK_EX|LOCK_NB)` (retrying `OpenFile` + `Flock` if a departing server just unlinked the previous inode) so single-instance locking stays race-free. Update `notify.SocketPath` to check `TILLR_NOTIFY_DIR` first when non-empty, then `$XDG_RUNTIME_DIR/tillr`, then `/tmp/tillr-<uid>`, keeping `0700` directory permissions and `< 104`-byte `sun_path`. Export `TILLR_NOTIFY_DIR=<check-tmp>/n` from `tillr-gate` check environments, update `examine_coordinator_test.go` and `notify_exited_test.go` to prefer `TILLR_NOTIFY_DIR` or `os.TempDir()` whenever the resulting socket path fits Linux's `AF_UNIX` limit (falling back to `"/tmp"` only under deep standalone `TMPDIR`s), keep `tools/tillr-drain` compliant with `TestArchitecture` (no new domain `.go` file in `drain/`, `<= 10`-line bridge/alias wrappers, and `struct Loop` within field and mutex ceilings), and run `just format` and `just pack-sync`.

- **After:** s1
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./notify/... && go -C tools/tillr-gate test . -run 'TestRun' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestExamineCoordinator' && go -C tools/tillr-run test ./run -run 'TestExecutePublishesRunExited'`
- **Criteria:**
  - **c1:** `notify.Serve` (`tools/tillr/notify/notify.go`) unlinks both `<sock>` and `<sock>.lock` on context cancellation, idle exit, and listener error while preserving race-free single-instance `ErrAlreadyRunning` exclusivity via `fstat`/`stat` inode verification after `Flock`.
  - **c2:** `notify.SocketPath` resolves runtime directories in the order `TILLR_NOTIFY_DIR`, `$XDG_RUNTIME_DIR/tillr`, `/tmp/tillr-<uid>`, and `tillr-gate` (`tools/tillr-gate/run.go`) exports `TILLR_NOTIFY_DIR=<check-tmp>/n` unless overridden in `check.Env`.
  - **c3:** `tools/tillr-drain/drain/examine_coordinator_test.go` and `tools/tillr-run/run/notify_exited_test.go` place their test notify directories inside `TILLR_NOTIFY_DIR` / short `os.TempDir()` instead of unconditionally hardcoding `"/tmp"`, without exceeding Linux's 108-byte `AF_UNIX` limit when run standalone under a deep `TMPDIR`.
  - **c4:** Unit tests in `tools/tillr/notify` verify zero residual `.sock` or `.sock.lock` files after `Serve` exits, `TILLR_NOTIFY_DIR` precedence in `SocketPath`, and concurrent back-to-back `Serve` restarts without lock races; `pack-sync` is clean.

### Task s3: Bound `JudgeHeavy` and `tillr-run` `/tmp` directories with lifeline and startup sweeps

**Status:** Built (`70c72ed2`, `1a172b7f`, `de8990ce`).

Implement Slice 3 ([`workspace-tmpfs-scratch.md` §3.2](./workspace-tmpfs-scratch.md#32-writer-by-writer-disposition-d-wt1-through-d-wt5), [§6.2](./workspace-tmpfs-scratch.md#62-subsequent-slices), and [§7.1](./workspace-tmpfs-scratch.md#71-edge-cases), `D-WT1`, `D-WT4`) across [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), [`tools/tillr-drain/heavyrun/`](../../tools/tillr-drain/heavyrun/), [`tools/tillr-drain/internal/procguard/`](../../tools/tillr-drain/internal/procguard/), [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), and [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi). Have each `JudgeHeavy` step allocate `/tmp/th-<pid>-<seq>` with `TMPDIR`, `GOTMPDIR`, `TILLR_NOTIFY_DIR=<step-tmp>/n`, and `NODE_DISABLE_COMPILE_CACHE=1`, remove it unconditionally when the step finishes or cancels, and register it with the heavy supervisor lifeline so `SIGKILL` of the parent cleans `/tmp/th-*`. Have `tillr-run` (`exec.go`) allocate `/tmp/tr-<pid>-<seq>` with `TMPDIR`, `TILLR_RUN_TMPDIR`, and `NODE_DISABLE_COMPILE_CACHE=1` (leaving `GOTMPDIR` unset so `go` uses `$TMPDIR`), coordinate `run-pi` (and [`pi-harness.sh`](../../tools/tillr-run/backends/pi/pi-harness.sh) / [`pi_tmpdir_test.go`](../../tools/tillr-run/pi_tmpdir_test.go)) so `tillr-run`-dispatched `pi` runs keep `TMPDIR` on `/tmp/tr-*` instead of resetting it onto `<lane>/scratch/<run-id>/tmp` on disk while standalone `run-pi` invocations keep their fallback, and remove `/tmp/tr-*` when the worker lease closes or its lifeline fires. Add a startup sweep in `tillr-drain loop` (keeping all new domain `.go` files in `internal/procguard/` with `<= 10`-line wrappers in `drain/procguard_bridge.go` and `struct Loop` under its field and mutex ceilings per `TestArchitecture`) that removes dead-owner `/tmp/t[chr]-<pid>-*` directories owned by the current UID, and run `just format` and `just pack-sync`.

- **After:** s1, s2
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./heavyrun/... ./internal/procguard/... ./internal/gatespans/... && go -C tools/tillr-run test ./... -run 'TmpDir|Exec'`
- **Criteria:**
  - **c1:** Each `JudgeHeavy` check step runs with its own `/tmp/th-<pid>-<seq>` (`TMPDIR`, `GOTMPDIR`, `TILLR_NOTIFY_DIR`, `NODE_DISABLE_COMPILE_CACHE=1`), removed on normal exit, failure, timeout, cancellation, and supervisor lifeline teardown on parent `SIGKILL`.
  - **c2:** Each `tillr-run` execution runs with its own `/tmp/tr-<pid>-<seq>` (`TMPDIR`, `TILLR_RUN_TMPDIR`, `NODE_DISABLE_COMPILE_CACHE=1`, `GOTMPDIR` unset), `run-pi` preserves `TILLR_RUN_TMPDIR` instead of redirecting `TMPDIR` back onto workspace disk while standalone `run-pi` invocations still clean their fallback temp dir, and `/tmp/tr-*` is removed when the run lease closes.
  - **c3:** On startup, `tillr-drain loop` sweeps `/tmp/t[chr]-<pid>-*` directories owned by the current UID whose `<pid>` is dead (`/proc/<pid>` absent), leaving live-PID and foreign-UID directories untouched, while `tools/tillr-drain` `TestArchitecture` stays green.
  - **c4:** Tests in `tools/tillr-drain` and `tools/tillr-run` verify heavy-step `/tmp/th-*` cleanup (including killed parent / lifeline teardown), worker `/tmp/tr-*` cleanup across `pi` and command runs, and dead-PID vs live-PID startup sweeping; `pack-sync` is clean.

### Task s4: Strip and deduplicate sharded Go test binaries, cap `go-build` waves, and shrink heavy test fixtures

**Status:** Built (`aab7689f`, `a247b891`).

Implement Slice 4 ([`workspace-tmpfs-scratch.md` §3.2](./workspace-tmpfs-scratch.md#32-writer-by-writer-disposition-d-wt1-through-d-wt5) and [§6.2](./workspace-tmpfs-scratch.md#62-subsequent-slices), `D-WT2`, `D-WT3`, `D-WT4`) across [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go), [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go), [`tools/gate/go_build.go`](../../tools/gate/go_build.go), Observatory build helpers in `tools/tillr-view`, [`tools/tillr-drain/keep/keep_test.go`](../../tools/tillr-drain/keep/keep_test.go), [`tools/tillr-drain/drain/restart_live_test.go`](../../tools/tillr-drain/drain/restart_live_test.go), and [`tools/tillr-watch/wake_test.go`](../../tools/tillr-watch/wake_test.go). In `tillr-gate shards`: (a) `RunUncached` (`runner.go`) passes `-ldflags="-s -w"` to `go test -c` and unlinks each `package-<N>.test` binary as soon as all shards of package `N` complete; (b) `RunCached` (`cached.go`) bounds concurrent shard jobs to `max(k, 4)`, passes `-ldflags="-s -w"`, and deduplicates multi-shard `link` actions by `-buildid` via a `tillr-gate` `-toolexec` link-cache helper (hardlinking `$WORK/b001/<pkg>.test` across sibling shards on the same mount and unlinking the cached binary once that package's shards complete) while preserving Go's native `(cached)` test-result cache across runs and worktrees. In `tools/gate/go_build.go`, pass `-ldflags=-s -w` directly in `go test -exec true` and `go build` argv (not in `GOFLAGS`, so `moduleKeys` keeps remembered tree pass keys bound) and cap concurrent module builds per wave at `4` ([`tools/tillr-roll/roll/web.go`](../../tools/tillr-roll/roll/web.go) already exports `NODE_DISABLE_COMPILE_CACHE=1` as of `aab7689f`). In `keep_test.go` and `restart_live_test.go`, hardlink (`os.Link` with cross-mount copy fallback) read-only helper binaries instead of copying `30–37.5 MB` binaries per test (keeping `tools/tillr-drain` compliant with `TestArchitecture`: no new domain `.go` file in `drain/`, `<= 10`-line bridge/alias wrappers, and `struct Loop` within its field and mutex ceilings); in `wake_test.go`, bound `TestWatchWaitIdleUnderStoreWritesAndDeliversAlert`'s synthetic SQLite WAL burst so its `t.TempDir()` peak stays `<= 32 MiB` while still proving idle CPU and alert delivery under store writes. Run `just format` and `just pack-sync`.

- **After:** s3
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-gate test ./shards/... && go -C tools/gate test ./... -run 'GoBuild' && go -C tools/tillr-watch test . -run 'TestWatchWaitIdleUnderStoreWritesAndDeliversAlert'`
- **Criteria:**
  - **c1:** `tillr-gate shards` passes `-ldflags="-s -w"` in both uncached and `--cache` modes, unlinks uncached `package-<N>.test` binaries per package as shards complete, bounds `--cache` concurrency while deduplicating multi-shard `link` actions, and keeps `TestCachedSubThresholdRunsSingleGroupAndHitsAcrossWorktrees` and `TestCachedLargePackageShardsWithFormulaAndHitsOnRepeat` passing with `"hit"` on repeat runs.
  - **c2:** `tools/gate/go_build.go` passes `-ldflags=-s -w` in `go test -exec true` and `go build` argv without setting `fileFlags` in `moduleKeys` (remembered pass cache still hits on unchanged trees) and caps concurrent module builds per dependency wave at `4`.
  - **c3:** `keep_test.go` and `restart_live_test.go` hardlink (`os.Link` when on the same filesystem, falling back to `io.Copy` across mounts) read-only helper binaries instead of duplicating full binary payloads, and `tools/tillr-roll/roll/web.go` continues to export `NODE_DISABLE_COMPILE_CACHE=1`.
  - **c4:** `TestWatchWaitIdleUnderStoreWritesAndDeliversAlert` in `tools/tillr-watch/wake_test.go` keeps its `t.TempDir()` peak `<= 32 MiB` while continuing to verify idle `tillr-watch wait` CPU budget and alert delivery under concurrent SQLite writes; `pack-sync` is clean.

### Task s5: Record `drain.tmp-usage` every minute and ship `drain-tmp-usage-high` watch rule

**Status:** Built (`cd69eafc`).

Implement Slice 5 ([`workspace-tmpfs-scratch.md` §4.2](./workspace-tmpfs-scratch.md#42-recorded-fact-draintmp-usage-and-watch-alert-d-wt7) and [§6.2](./workspace-tmpfs-scratch.md#62-subsequent-slices), `D-WT7`, [`OQ-WT1`](./workspace-tmpfs-scratch.md#OQ-WT1) Option A). Add `TmpUsageKind = "drain.tmp-usage"`, `TmpUsageFact`, and `TmpWriterEntry` in [`tools/tillr-drain/internal/procguard/`](../../tools/tillr-drain/internal/procguard/) (bridged via `<= 10`-line forwarding wrappers in [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go) with zero new domain `.go` files in `drain/` and `struct Loop` within `TestArchitecture`'s field and mutex ceilings, and listed alongside `ProcessCPUKind` in [`tools/tillr-drain/drain/idle.go`](../../tools/tillr-drain/drain/idle.go) and [`tools/tillr-drain/drain/trigger_notify_test.go`](../../tools/tillr-drain/drain/trigger_notify_test.go)). Sample `/tmp` every 60 seconds using both `statfs` (`fs_used_bytes` populated when `fstype == "tmpfs"` (`f_type == 0x01021994`) and `0` otherwise) and a directory scan (`tree_bytes`, `tree_alloc_bytes`, `file_count`, `entry_count`, `top_writer`, `top_writer_bytes`, `top_writers`), computing `tmp_used_bytes = max(tree_alloc_bytes, fs_used_bytes)`. Add `"drain.tmp-usage"` to [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), ship `tools/tillr-watch/rules/drain-tmp-usage-high.toml` with `remediation = "auto-item"` and `receiver = "triage"` at the `2 GiB` (`2,147,483,648`-byte) ceiling settled in [`OQ-WT1`](./workspace-tmpfs-scratch.md#OQ-WT1) (`event.tmp_used_bytes > 2147483648` to open, `event.tmp_used_bytes <= 2147483648` to clear), and run `just format` and `just pack-sync`.

- **After:** s4
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/procguard -run 'TmpUsage' && go -C tools/tillr-watch test .`
- **Criteria:**
  - **c1:** `drain.tmp-usage` is registered under `drainmodel.Utility` in `tools/tillr-drain/internal/procguard/`, sampled on a 60-second cadence on both active passes and idle heartbeats, excluded from non-idle store-activity checks in `drain/idle.go`, and passes `tools/tillr-drain` `TestArchitecture`.
  - **c2:** `TmpUsageFact` computes `fs_used_bytes` from `statfs` when `fstype == "tmpfs"` (catching open-but-unlinked files when `fs_used_bytes > tree_alloc_bytes`) and sets `fs_used_bytes = 0` on non-`tmpfs` filesystems so `tmp_used_bytes = max(tree_alloc_bytes, fs_used_bytes)` works on both `btrfs` and `tmpfs`.
  - **c3:** `"drain.tmp-usage"` is listed in `tools/tillr/eventcontract/contract.json`, and `tools/tillr-watch/rules/drain-tmp-usage-high.toml` loads cleanly under `tools/tillr-watch` shipped-rule tests, opening when `event.tmp_used_bytes > 2147483648` (`2 GiB`) and clearing only when a sample arrives at `event.tmp_used_bytes <= 2147483648`.
  - **c4:** Unit tests in `tools/tillr-drain` and `tools/tillr-watch` verify fake-directory and `statfs` calculations (`btrfs` vs `tmpfs`, including unlinked-file `fs_used_bytes > tree_alloc_bytes`), 60-second cadence, store-busy non-fatal logging, and watch rule open/clear behavior; `pack-sync` is clean.

### Task s6: Move ephemeral workspace scratch into per-check `/tmp` with bounded failure preservation

**Status:** Built (`9a010977`; `ephemeral_storage = "tmpfs"` waits on the separate repository's `yolo-jail.toml`).

Implement Slice 6 ([`workspace-tmpfs-scratch.md` §5](./workspace-tmpfs-scratch.md#5-what-happens-to-scratch-kept-under-the-workspace) and [§6.2](./workspace-tmpfs-scratch.md#62-subsequent-slices), `D-WT6`, [`OQ-WT1`](./workspace-tmpfs-scratch.md#OQ-WT1) Option A, [`OQ-WT2`](./workspace-tmpfs-scratch.md#OQ-WT2) Option A). Move ephemeral check and suite scratch in [`tools/tillr-gate/goaffected/`](../../tools/tillr-gate/goaffected/) (`.go-affected-scratch`), [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) (`go-test-shards-slots`), and the six `TestMain` suites (`tillr-drain`, `tillr-land`, `tillr-item`, `tillr-run`, `tillr-gate`, `tillr`) into per-check `/tmp` (`tmpfs`), copying bounded (`<= 16 MiB`) diagnostic logs/artifacts to disk only when a check or suite fails before `/tmp` teardown, while keeping all durable workspace paths (`D-WT6`) on disk and keeping `tools/tillr-drain` compliant with `TestArchitecture` (no new domain `.go` file in `drain/`, `<= 10`-line bridge/alias wrappers, and `struct Loop` under its field and mutex ceilings). Per [`OQ-WT1`](./workspace-tmpfs-scratch.md#OQ-WT1) Option A, rely on `yolo`'s default `ephemeral_storage = "tmpfs"` mount plus the `2 GiB` `drain-tmp-usage-high` alert without adding a custom hard `tmpfs` mount size cap (leaving `ephemeral_storage = "tmpfs"` to the separate repository's `yolo-jail.toml`), update [`workspace-tmpfs-scratch.md`](./workspace-tmpfs-scratch.md) and this plan to reflect the built state, and run `just format` and `just pack-sync`.

- **After:** s5
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-gate test ./goaffected/... ./shards/... && go test ./tests -run 'TestTillrScratchCleanup|TestTillrTestMain'`
- **Criteria:**
  - **c1:** Ephemeral slot and `TestMain` scratch across `tools/tillr-gate/goaffected/`, `tools/tillr-gate/shards/`, and the six Go `TestMain` suites (`tillr-drain`, `tillr-land`, `tillr-item`, `tillr-run`, `tillr-gate`, `tillr`) uses per-check `/tmp` (`tmpfs`), while durable workspace paths named in `D-WT6` remain on disk.
  - **c2:** Failing checks preserve bounded (`<= 16 MiB`) diagnostic logs/artifacts on disk before per-check `/tmp/tc-*` or `/tmp/th-*` teardown, while passing checks write zero ephemeral slot/suite files onto `/workspace`.
  - **c3:** [`workspace-tmpfs-scratch.md`](./workspace-tmpfs-scratch.md) and this plan reflect the built state (recording [`OQ-WT1`](./workspace-tmpfs-scratch.md#OQ-WT1) Option A's default `tmpfs` mount + `2 GiB` watch alert without a hard mount cap), targeted tests in `tests/tillr_scratch_test.go`, `tools/tillr-gate`, and `tools/tillr-drain` pass (including `TestArchitecture`), and `pack-sync` is clean.
