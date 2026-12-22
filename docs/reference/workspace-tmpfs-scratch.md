---
title: "RAM-backed /tmp for tillr's workspace, with /tmp use measured and shrunk to fit"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: ce3ad1e91bac0846957439ed2a30c6701a2a4f8d
covers:
  - tools/tillr/notify/notify.go
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-gate/run.go
  - tools/tillr-gate/shards/runner.go
  - tools/tillr-gate/shards/cached.go
  - tools/tillr-gate/shards/link_cache.go
  - tools/tillr-gate/shards/edges.go
  - tools/tillr-gate/goaffected/discovery.go
  - tools/tillr-gate/goaffected/runner.go
  - tools/gate/go_build.go
  - tools/tillr-drain/internal/gatespans/heavy_steps.go
  - tools/tillr-drain/internal/gatespans/heavy_go.go
  - tools/tillr-drain/heavyrun/heavy_supervisor.go
  - tools/tillr-drain/internal/procguard/tmp_sweep.go
  - tools/tillr-drain/internal/procguard/tmp_usage.go
  - tools/tillr-drain/drain/procguard_bridge.go
  - tools/tillr-drain/drain/loop.go
  - tools/tillr-drain/drain/pass_observation.go
  - tools/tillr-drain/drain/idle.go
  - tools/tillr-drain/contract/names/event-kinds.txt
  - tools/tillr-run/run/exec.go
  - tools/tillr-run/backends/pi/run-pi
  - tools/tillr-roll/roll/web.go
  - tools/tillr-watch/rules/drain-tmp-usage-high.toml
  - tools/tillr-watch/internal/wire/wire.go
tags:
  - tillr
  - workspace
  - tmpfs
  - gate
  - drain
  - watch
  - reference
summary: "How tillr bounds every gate check, trunk-proof step, and worker run to a short private /tmp directory reaped on exit or SIGKILL, strips and deduplicates sharded Go test binaries, disables Node's /tmp/node-compile-cache in ephemeral runs, stops leaking notify .sock.lock files, moves ephemeral check and suite scratch off workspace btrfs with bounded failure-artifact preservation, and monitors /tmp occupancy against a 2 GiB ceiling on drain.tmp-usage."
vantage:
  status-chip: true
---

# RAM-backed /tmp for tillr's workspace, with /tmp use measured and shrunk to fit

**Status:** Verified 2026-12-03 against `ce3ad1e91bac0846957439ed2a30c6701a2a4f8d`. All six
implementation slices are built in this repository (`123f510c`, `2e3c666b`, `70c72ed2`, `1a172b7f`,
`de8990ce`, `aab7689f`, `a247b891`, `cd69eafc`, `9a010977`); enabling `ephemeral_storage = "tmpfs"`
in `yolo-jail.toml` waits on tillr's move to its separate repository (`git check-ignore -q
yolo-jail.toml` holds in this checkout, and `/workspace/yolo-jail.toml` omits `ephemeral_storage`).
In [Why it's this way](#6-why-its-this-way), only rows in
[Settled by the owner](#settled-by-the-owner) (`R-WT1`, `R-WT2`, quoting the owner's dated words
verbatim) are owner rulings; every row in [The designer's decisions](#the-designers-decisions)
(`D-WT1`–`D-WT7`, [`OQ-WT1`](#OQ-WT1), and [`OQ-WT2`](#OQ-WT2)) is a designer's decision that the
owner may overturn.

To stop ephemeral build, test, and runtime churn from hitting the host's btrfs filesystem without
letting RAM-backed `tmpfs` grow unbounded, tillr scopes every check and run to a short private
`/tmp` directory reaped on exit or `SIGKILL`, shrinks Go and test-fixture footprints, disables
Node's ephemeral compile cache, cleans up notify lockfiles, moves ephemeral workspace scratch into
per-check `/tmp` with bounded failure-artifact preservation on disk, and watches `/tmp` occupancy
against a `2 GiB` (`2,147,483,648`-byte) ceiling on `drain.tmp-usage`.

| Component | Lives in |
| :--- | :--- |
| Per-check `/tmp/tc-<pid>-<seq>`, `NODE_DISABLE_COMPILE_CACHE=1`, `TILLR_NOTIFY_DIR`, and `<= 16 MiB` failure-artifact preservation | [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) (`makeCheckTmp`, `withCheckTmp`, `preserveCheckTmpArtifacts`) |
| Notify `<sock>.lock` unlink, `os.SameFile` flock check, and `TILLR_NOTIFY_DIR` / `$XDG_RUNTIME_DIR/tillr` | [`tools/tillr/notify/notify.go`](../../tools/tillr/notify/notify.go) (`Serve`, `SocketPath`, `LockPath`) |
| Heavy trunk-proof `/tmp/th-<pid>-<seq>`, lifeline cleanup, and failure-artifact preservation | [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go), [`tools/tillr-drain/heavyrun/heavy_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_supervisor.go) |
| Worker run `/tmp/tr-<pid>-<seq>` and `run-pi` `TILLR_RUN_TMPDIR` coordination | [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) |
| Startup and periodic (`/tmp/t[chr]-<pid>-*` and age-gated) scratch sweep, throttled to at most once per minute while running (skipped in nested PID namespaces, worker sandboxes, and test binaries) | [`tools/tillr-drain/internal/procguard/tmp_sweep.go`](../../tools/tillr-drain/internal/procguard/tmp_sweep.go), [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/pass_observation.go`](../../tools/tillr-drain/drain/pass_observation.go) |
| Stripped/deduplicated `tillr-gate shards`, capped `go-build` waves, hardlinked test fixtures, and bounded watch WAL burst | [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go), [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go), [`tools/tillr-gate/shards/link_cache.go`](../../tools/tillr-gate/shards/link_cache.go), [`tools/gate/go_build.go`](../../tools/gate/go_build.go), [`tools/tillr-roll/roll/web.go`](../../tools/tillr-roll/roll/web.go), [`tools/tillr-drain/keep/keep_test.go`](../../tools/tillr-drain/keep/keep_test.go), [`tools/tillr-drain/drain/restart_live_test.go`](../../tools/tillr-drain/drain/restart_live_test.go), [`tools/tillr-watch/wake_test.go`](../../tools/tillr-watch/wake_test.go) |
| Ephemeral `go-affected`, shard-slot, and `TestMain` scratch on per-check `/tmp` | [`tools/tillr-gate/goaffected/discovery.go`](../../tools/tillr-gate/goaffected/discovery.go), [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go), [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go), `TestMain` / conformance helpers across `tools/tillr*` |
| 60-second `drain.tmp-usage` sampler and idle-check exclusion | [`tools/tillr-drain/internal/procguard/tmp_usage.go`](../../tools/tillr-drain/internal/procguard/tmp_usage.go), [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go), [`tools/tillr-drain/drain/idle.go`](../../tools/tillr-drain/drain/idle.go), [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt), [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) |
| `drain-tmp-usage-high` watch rule and wire registration | [`tools/tillr-watch/rules/drain-tmp-usage-high.toml`](../../tools/tillr-watch/rules/drain-tmp-usage-high.toml), [`tools/tillr-watch/internal/wire/wire.go`](../../tools/tillr-watch/internal/wire/wire.go) |

**Reads with:** [gate test capacity](./gate-test-capacity.md) (process-concurrency and memory-pressure
rulings), [utility contracts](../design/tillr-utility-contracts.md) (`D-UC18` `tillr-gate shards`),
[tillr-watch](../design/tillr-watch.md) (observational watch alerts),
[landing principles](../design/landing-principles.md),
[authority, not approval](./authority-not-approval.md), and
[operating rulings](./operating-rulings.md#22a-open-question-gate-for-design-documents).

---

## 1. Per-execution `/tmp` bounding, lifelines, and startup sweeps

Every check execution and worker run gets a short, private `/tmp` directory so temporary compiler
objects, test directories, and Unix sockets are scoped to one execution and cannot leak across runs
([`D-WT1`](#D-WT1), [`D-WT4`](#D-WT4), [`D-WT5`](#D-WT5)):

| Runner | Private directory | Exported environment | Teardown and crash recovery |
| :--- | :--- | :--- | :--- |
| `tillr-gate` ([`run.go`](../../tools/tillr-gate/run.go)) | `/tmp/tc-<pid>-<seq>` | `TMPDIR=<dir>`, `GOTMPDIR=<dir>`, `TILLR_NOTIFY_DIR=<dir>/n`, `NODE_DISABLE_COMPILE_CACHE=1` (unless overridden by `check.Env`) | Unconditional `os.RemoveAll` on pass, fail, timeout, or context cancellation (after preserving `<= 16 MiB` failure artifacts on red checks) |
| `JudgeHeavy` / `JudgeHeavyGo` ([`heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), [`heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go), [`heavy_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_supervisor.go)) | `/tmp/th-<pid>-<seq>` | `TMPDIR=<dir>`, `GOTMPDIR=<dir>`, `TILLR_NOTIFY_DIR=<dir>/n`, `NODE_DISABLE_COMPILE_CACHE=1` | Guarded removal on step finish, failure, timeout, or cancel (after failure-artifact preservation while `.tillr-live.lock` is held, then releasing and closing `.tillr-live.lock`): remove immediately only when `.tillr-live.lock` is unheld and no live process references the directory (`cwd`, `exe`, open `fd`, or file-backed `/proc/<pid>/maps`); otherwise leave the directory with its unlocked `.tillr-live.lock` for the live loop's periodic sweep (`SweepStaleTmpDirsIfDue`, throttled to at most once per minute). Supervisor lifeline removes on parent `SIGKILL` under the same lock and live-reference guard (revised [`D-WT1`](#D-WT1); teardown live-reference guard and live-PID `/tmp/th-*` sweep pending build) |
| `tillr-run` ([`exec.go`](../../tools/tillr-run/run/exec.go), [`run-pi`](../../tools/tillr-run/backends/pi/run-pi)) | `/tmp/tr-<pid>-<seq>` | `TMPDIR=<dir>`, `TILLR_RUN_TMPDIR=<dir>`, `NODE_DISABLE_COMPILE_CACHE=1` (`GOTMPDIR` left unset so `go` uses `$TMPDIR`) | Removed when the run lease closes; `run-pi` honors `TILLR_RUN_TMPDIR` instead of resetting `TMPDIR` onto `<lane>/scratch/<run-id>/tmp` on disk |
| Observatory web builds ([`web.go`](../../tools/tillr-roll/roll/web.go), [`run.sh`](../../tools/observatory/run.sh)) | Inherits caller `TMPDIR` | `NODE_DISABLE_COMPILE_CACHE=1` | Prevents Node v24 `module.enableCompileCache()` from writing unbounded `/tmp/node-compile-cache` entries |

**Notify socket and lockfile hygiene ([`D-WT5`](#D-WT5)):**

- `SocketPath` in [`tools/tillr/notify/notify.go`](../../tools/tillr/notify/notify.go) resolves
  `TILLR_NOTIFY_DIR` first, then `$XDG_RUNTIME_DIR/tillr`, and falls back to `/tmp/tillr-<uid>` with
  `0700` permissions. Short `<check-tmp>/n` paths keep `AF_UNIX` `sun_path` well below Linux's
  108-byte limit (`~46` bytes for `/tmp/tc-1234567-99/n/<16-hex>.sock.lock`).
- `Serve` unlinks `LockPath(sockPath)` (`<sock>.lock`) alongside `<sock>` while still holding
  `LOCK_EX` before unlocking and closing its lock fd, and verifies `os.SameFile` (`fstat` vs `stat`)
  after `Flock(LOCK_EX|LOCK_NB)` (retrying if a departing server unlinked the prior inode).
- `examine_coordinator_test.go` (`tools/tillr-drain/drain`) and `notify_exited_test.go`
  (`tools/tillr-run/run`) allocate their notify runtime directory under `TILLR_NOTIFY_DIR` or a
  short `os.TempDir()`, falling back to `"/tmp"` only under deep standalone `TMPDIR`s.

**Startup and periodic sweep ([`tmp_sweep.go`](../../tools/tillr-drain/internal/procguard/tmp_sweep.go)):**

- On startup, and while running at loop-pass and observation-heartbeat call sites throttled to at
  most once per minute (`SweepStaleTmpDirsIfDue`, called via `sweepStaleTmpDirsIfDue` in
  [`loop.go`](../../tools/tillr-drain/drain/loop.go) and
  [`pass_observation.go`](../../tools/tillr-drain/drain/pass_observation.go)), `tillr-drain loop`
  sweeps UID-owned `/tmp/t[chr]-<pid>-*` directories whose `<pid>` is no longer alive and whose
  `.tillr-live.lock` (or legacy `.lock`) is unheld (with a 10-minute grace period when no lockfile
  exists), plus age-gated `/tmp/go-build*`, `/tmp/tillr-drain-bin-*`, `/tmp/roll-lost-worker-*`,
  and `/tmp/tillr-drain-shared-*` directories not referenced by any live process in `/proc`.
- Under revised [`D-WT1`](#D-WT1) (pending build), `makeHeavyStepTmp` teardown leaves
  `.tillr-live.lock` on disk as an unlocked marker whenever `/tmp/th-<pid>-<seq>` survives teardown
  (because a surviving process still references it or removal was incomplete), `findLiveTmpDirs`
  checks file-backed memory mappings (`/proc/<pid>/maps`) alongside `cwd`, `exe`, and open `fd`,
  and `sweepStaleTmpDirsWith` reclaims UID-owned `/tmp/th-<pid>-*` directories whose
  `.tillr-live.lock` is released and that have no live process references even while `<pid>`
  remains alive. Directories with a held lock, absent lockfile under a live `<pid>`, or any live
  process reference (`cwd`, `exe`, open `fd`, or `/proc/<pid>/maps`) are preserved.
- The sweep is skipped inside nested PID namespaces, worker sandboxes (`TILLR_RUN_ID`,
  `TILLR_RUN_TMPDIR`, `TILLR_CONFINED_PID_NS`, `TILLR_NO_TMP_SWEEP`, `TILLR_FAKE_STATE_DIR`), and
  `*.test` binaries so an isolated test or worker namespace never deletes live host-namespace check
  directories.

---

## 2. Shrunk build, shard, and test footprints

Four targeted reductions keep peak live `/tmp` occupancy under `256 MiB` for a serial trunk proof
and under `50 MiB` for a cold `go-build` ([`D-WT2`](#D-WT2), [`D-WT3`](#D-WT3)):

1. **`tillr-gate shards` uncached mode ([`runner.go`](../../tools/tillr-gate/shards/runner.go)):**
   compiles **one** stripped test binary (`go test -c -ldflags="-s -w"`) per package and unlinks
   `package-<N>.test` as soon as that package's shards finish.
2. **`tillr-gate shards` `--cache` mode ([`cached.go`](../../tools/tillr-gate/shards/cached.go), [`link_cache.go`](../../tools/tillr-gate/shards/link_cache.go)):**
   bounds concurrent shard jobs to `max(k, 4)`, passes `-ldflags="-s -w"`, and deduplicates
   multi-shard `link` actions by `-buildid` via a `tillr-gate` `-toolexec` link-cache helper
   (hardlinking sibling shard binaries on the same mount and unlinking the cached binary once that
   package's shards complete) while preserving Go's native `(cached)` test-result cache across runs
   and worktrees.
3. **`go-build` ([`tools/gate/go_build.go`](../../tools/gate/go_build.go)):** passes `-ldflags=-s -w`
   directly in `go test -exec true` and `go build` argv (not in `GOFLAGS`, so `moduleKeys` keeps
   remembered tree verdicts bound) and caps concurrent module builds per wave at `4`.
4. **Heavy test fixtures:** [`keep_test.go`](../../tools/tillr-drain/keep/keep_test.go) and
   [`restart_live_test.go`](../../tools/tillr-drain/drain/restart_live_test.go) hardlink
   (`os.Link` with cross-mount `io.Copy` fallback) read-only helper binaries instead of duplicating
   `30–37.5 MB` binaries per test; `TestWatchWaitIdleUnderStoreWritesAndDeliversAlert` in
   [`wake_test.go`](../../tools/tillr-watch/wake_test.go) bounds its synthetic SQLite WAL burst so
   its `t.TempDir()` peak stays `<= 32 MiB`.

---

## 3. Workspace scratch vs durable state and failure-artifact preservation

Tillr separates durable workspace state (which stays on disk, [`D-WT6`](#D-WT6)) from ephemeral check
and suite scratch (which runs inside per-check `/tmp` with bounded failure-artifact preservation on
disk, [`OQ-WT2`](#OQ-WT2) Option A):

| Workspace path | Role | Disposition |
| :--- | :--- | :--- |
| `.tillr/state.db` (`-wal`, `-shm`, `.loops`, `.watch-attached`, `keeper.*`) | Canonical SQLite store, WAL, and loop coordination locks | **Disk (`D-WT6`)** |
| `.tillr/loop/<run-id>/` (`brief.md`, `node-report.md`, `progress.json`) | Staged briefs and run reports read by the judge and `tillr-view` | **Disk (`D-WT6`)** |
| `.tillr/lanes/<item-or-lane>/worktree` and `.tillr/lanes/.rolling` | Staged item worktrees and trunk-proof checkout | **Disk (`D-WT6`)** |
| `.tillr/lanes/<item-or-lane>/scratch/<run-id>/` (and legacy `durable/<run-id>/`) | Worker transcripts (`events.jsonl`), `landing-state.json`, `node-report.md` | **Disk (`D-WT6`)** (ephemeral worker `tmp/` uses `/tmp/tr-<pid>-<seq>`) |
| `.tillr/lanes/.requests`, `.fixers`, `.replay`, `.revert`, and `<git-common-dir>/tillr-gate/` | Detached check requests/verdicts and remembered gate verdicts | **Disk (`D-WT6`)** |
| `<durable-root>/bin/` and `<durable-root>/tillr-observatory/<key>/` | Content-addressed built binaries and Observatory web bundles | **Disk (`D-WT6`)** |
| `.go-affected-scratch`, `go-test-shards` slots, and `TestMain` `scratch()` across `tools/tillr*` | Short-lived per-test / per-slot compiler and fixture directories | **Per-check `/tmp` ([`OQ-WT2`](#OQ-WT2) Option A)** - zero steady-state disk churn; failing checks preserve `<= 16 MiB` of diagnostic artifacts onto disk before `/tmp` teardown (`preserveCheckTmpArtifacts`) |

---

## 4. Accepted `/tmp` ceiling, `drain.tmp-usage`, and `drain-tmp-usage-high`

### 4.1 Accepted `/tmp` peak: `2,147,483,648` bytes (`2 GiB`)

Under [`D-WT7`](#D-WT7) and [`OQ-WT1`](#OQ-WT1) Option A, tillr accepts a peak `/tmp` occupancy of
**`2,147,483,648` bytes (`2 GiB` / `2,048 MiB`)** over `yolo`'s default `ephemeral_storage = "tmpfs"`
mount (with no custom hard mount size cap):

| Concurrent consumer at 10 lanes | Typical steady state | Simultaneous burst ceiling | Basis |
| :--- | ---: | ---: | :--- |
| Daemons (`tillr-drain`, `tillr-view`, `tillr-watch`) + `mise-cache` | `< 1 MiB` | `1 MiB` | `1` notify socket + `mise-cache` (`< 1 KiB`) |
| 1 serial trunk proof (`JudgeHeavy` on `.rolling`) | `40–180 MiB` | `256 MiB` | Single-binary `-ldflags="-s -w"` package shards (`D-WT2`), hardlinked fixtures & bounded WAL (`D-WT3`), `0 B` Node compile cache (`D-WT4`) |
| Concurrent candidate gates (bounded by [gate test capacity](./gate-test-capacity.md)) | `10–120 MiB` | `640 MiB` | Warm gate `< 1 MiB`; cold `go-build` `<= 50 MiB`; active Go-testing `go-affected` slots `~40–80 MiB` each across concurrent gates |
| Up to 10 active worker runs (`/tmp/tr-<pid>-<seq>`) | `50–200 MiB` | `400 MiB` | Worker transcripts and landing state live on disk under `<lane>/scratch/<run_id>/`; targeted `go test` in lanes uses `~15–40 MiB` per active Go worker |
| **Total across the workspace** | **`~150–450 MiB`** | **`~1,297 MiB` (`1.27 GiB`)** | **`0 B` cumulative leak across completed checks and runs** |

`2 GiB` gives `1.58x` headroom over the `1.27 GiB` ten-lane simultaneous burst ceiling while capping
accepted `/tmp` RAM at `1.6%` of the host's `125 GiB` RAM.

### 4.2 Recorded fact (`drain.tmp-usage`) and watch alert

`tillr-drain loop` samples `/tmp` every 60 seconds
([`tools/tillr-drain/internal/procguard/tmp_usage.go`](../../tools/tillr-drain/internal/procguard/tmp_usage.go),
bridged via [`procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go), and excluded
from store-idle activity checks in [`idle.go`](../../tools/tillr-drain/drain/idle.go)) and appends a
`drain.tmp-usage` event (`TmpUsageKind = "drain.tmp-usage"`, registered under `drainmodel.Utility`
and [`contract.json`](../../tools/tillr/eventcontract/contract.json)):

- **Dual accounting:** When `/tmp` is mounted as `tmpfs` (`f_type == 0x01021994`, `fstype == "tmpfs"`),
  `fs_used_bytes` records `(Blocks - Bfree) * Bsize` from `statfs`, which includes open-but-unlinked
  files pinning RAM pages. On non-`tmpfs` filesystems (such as `btrfs` before the separate-repo
  cutover), `fs_used_bytes` is `0` so whole-disk occupancy never triggers false alerts.
- **Single alert metric:** `tmp_used_bytes = max(tree_alloc_bytes, fs_used_bytes)`. Whenever
  `fs_used_bytes > tree_alloc_bytes`, an open-but-unlinked file descriptor is pinning RAM; otherwise
  `top_writers` (up to `10` top-level `/tmp` prefixes) names the culprit directly.
- **Shipped watch rule ([`drain-tmp-usage-high.toml`](../../tools/tillr-watch/rules/drain-tmp-usage-high.toml)):**
  opens an unwindowed `warning` episode (`remediation = "auto-item"`, `receiver = "triage"`) when
  `event.tmp_used_bytes > 2147483648` and clears only when a subsequent sample reports
  `event.tmp_used_bytes <= 2147483648`. Per
  [tillr-watch's standing ruling](../design/tillr-watch.md#32-standing-ruling-an-alert-never-fails-benches-or-caps-work-d-tw2),
  the alert is observational and never kills work.

---

## 5. Edge cases and `yolo-jail.toml` cutover boundary

| Case | Current behavior |
| :--- | :--- |
| Linux `AF_UNIX` 108-byte `sun_path` limit | `/tmp/tc-<pid>-<seq>/n/<16-hex>.sock.lock` is `~46` bytes, staying well under 108 bytes even when workspace paths are deep |
| Detached gate or heavy proof supervisor receives `SIGKILL` | The lifeline guard removes `/tmp/tc-*` (and removes `/tmp/th-*` once `.tillr-live.lock` is unheld and no live process references it under revised [`D-WT1`](#D-WT1)) when its parent pipe closes; on container restart `tmpfs` clears automatically and `tillr-drain loop` sweeps stale `/tmp/t[chr]-<pid>-*` directories |
| Heavy step finishes, fails, or cancels while a surviving process still uses `/tmp/th-<pid>-<seq>` | Under revised [`D-WT1`](#D-WT1) (pending build), teardown preserves failure artifacts while holding `.tillr-live.lock`, unlocks and closes `.tillr-live.lock` without unlinking it, detects the live reference (`cwd`, `exe`, open `fd`, or `/proc/<pid>/maps`), and skips immediate `os.RemoveAll`; the live loop's periodic `SweepStaleTmpDirsIfDue` (throttled to at most once per minute at loop-pass and observation-heartbeat call sites) reclaims the directory once all references exit |
| Child opens a large file in `/tmp`, unlinks it, and keeps the fd open | On `tmpfs`, `statfs` (`fs_used_bytes`) still counts the pinned RAM pages, so `tmp_used_bytes = max(tree_alloc_bytes, fs_used_bytes)` alerts and `fs_used_bytes > tree_alloc_bytes` diagnoses the unlinked fd |
| Running before `ephemeral_storage = "tmpfs"` is enabled | `fstype` is `"btrfs"` (not `"tmpfs"`), so `fs_used_bytes = 0` and `tmp_used_bytes = tree_alloc_bytes` |
| Cross-mount binary hardlink (`os.Link`) | Fixture helpers try `os.Link` first and fall back to `io.Copy` across mounts |
| Enabling `ephemeral_storage = "tmpfs"` | Deferred to tillr's separate repository's `yolo-jail.toml` (`R-WT2`); no custom `tmpfs` size cap is configured ([`OQ-WT1`](#OQ-WT1) Option A) |

---

## 6. Why it's this way

**Baseline measurements that motivated the design (2026-11-25 at `95d7043eb6a9163e4efadf1e2a73d8a64a294869`):**
On a live ten-lane workspace (`125 GiB` host RAM, `go1.27.3`, `node v24.19.0`), `/tmp` held
`1,034,861,473` bytes across `44,151` entries (`670.30 MB` of orphaned `/tmp/go-build*` trees,
`318.88 MB` / `4,496` entries in `/tmp/node-compile-cache`, and `36,656` leaked `.sock.lock` files
in `/tmp/tillr-0`). Measuring all 15 candidate-gate checks and all 28 trunk-proof checks in an
isolated Linux mount namespace (`CLONE_NEWNS`) showed a `1,142,629,379`-byte (`1.06 GiB`) serial
trunk-proof peak (`go-test-tillr-drain`), a `258.38 MB` `go-test-tillr-watch` peak (`242.71 MB`
synthetic WAL burst), a `137.28 MB` cold `go-build` peak, and `13,307,888` bytes across `2,117`
files leaked per clean proof pass - alongside `~1.80 GiB` of ephemeral `.go-affected-scratch`,
`sibling-cache-*`, and `TestMain` churn on `/workspace` btrfs.

### Settled by the owner

| ID | Decision | Date |
| :--- | :--- | :--- |
| <a id="R-WT1"></a>`R-WT1` | **Owner ruling (verbatim).** *"we're chrning a ton of files that is causing btrfs issues, and we can eithe rget our own subvlume, or fix this churn, or both."* | 2026-11-24, owner |
| <a id="R-WT2"></a>`R-WT2` | **Owner ruling (verbatim).** *"when we move to the separate repo, you can set ephemeral storage to tmpfs so we don't destroy btrfs with our /tmp usage and if we shrink /tmp usage enough we won't destroy ram either."* | 2026-11-24, owner |

### The designer's decisions

Every row below is the designer's decision (never an owner ruling) and the owner may overturn it.

| ID | Decision | Date | Built |
| :--- | :--- | :--- | :--- |
| <a id="OQ-WT1"></a>[`OQ-WT1`](#OQ-WT1) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Accept the `2 GiB` (`2,147,483,648`-byte) ten-lane `/tmp` ceiling watched by `drain.tmp-usage` over `yolo`'s default `ephemeral_storage = "tmpfs"` mount without a hard mount cap (Option A). | 2026-12-02, designer | `cd69eafc`, `9a010977` |
| <a id="OQ-WT2"></a>[`OQ-WT2`](#OQ-WT2) | **Designer's decision (pruned under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Move ephemeral check and suite scratch (`.go-affected-scratch`, `go-test-shards-slots`, and `TestMain` `scratch()`) into per-check `/tmp` (`tmpfs`), copying bounded (`<= 16 MiB`) failure logs/artifacts to disk only on failure (Option A). | 2026-12-02, designer | `9a010977` |
| <a id="D-WT1"></a>`D-WT1` | **Designer's decision (revised 2026-12-22 from an operator request; owner may overturn).** Every gate check (`tillr-gate`), heavy trunk-proof check (`JudgeHeavy` / `JudgeHeavyGo`), and worker run (`tillr-run`) allocates a short private `/tmp` directory (`/tmp/tc-<pid>-<seq>`, `/tmp/th-<pid>-<seq>`, `/tmp/tr-<pid>-<seq>`) exported as `TMPDIR` (and `GOTMPDIR` for checks). `tillr-gate` and `tillr-run` remove their scratch on completion/timeout/cancellation and on lifeline/lease close. For heavy trunk-proof scratch (`/tmp/th-<pid>-<seq>`), teardown (in `judgeHeavy`, `JudgeHeavyGo`, and `superviseHeavy`/`superviseStep`) preserves bounded failure artifacts while `.tillr-live.lock` is held, releases and closes `.tillr-live.lock` without unlinking it while the directory still exists, and removes the directory immediately only when `.tillr-live.lock` is unheld and no live process references a path inside it via `cwd`, `exe`, open `fd`, or file-backed memory mapping (`/proc/<pid>/maps`); otherwise the directory remains with its unlocked `.tillr-live.lock` marker so `tillr-drain loop`'s startup sweep and periodic `SweepStaleTmpDirsIfDue` (throttled to at most once per minute at loop-pass and observation-heartbeat call sites) reclaim it once unreferenced even while the owning loop `<pid>` remains alive (alongside dead-owner `/tmp/t[chr]-<pid>-*` sweeps). **Rejected:** redirecting `TMPDIR`/`GOTMPDIR` onto `/workspace` btrfs; blind `os.RemoveAll` of `/tmp/th-*` while a surviving process still references it; excluding unlocked `/tmp/th-*` directories from sweeping indefinitely while the parent loop PID stays alive. *(Base bounding and startup/periodic dead-owner sweep built; heavy-step teardown live-reference guard, `/proc/<pid>/maps` check, and live-PID released-`th-*` sweep pending build.)* | 2026-11-25 (updated 2026-11-28, revised 2026-12-22), designer | `123f510c`, `70c72ed2`, `1a172b7f`, `de8990ce` (2026-12-22 revision pending) |
| <a id="D-WT2"></a>`D-WT2` | In `tillr-gate shards` ([`D-UC18`](../design/tillr-utility-contracts.md#decision-ledger)), uncached mode compiles one stripped test binary (`go test -c -ldflags="-s -w"`) per package and unlinks it once those shards finish; `--cache` mode bounds concurrent shard jobs to `max(k, 4)`, passes `-ldflags="-s -w"`, and deduplicates multi-shard `link` actions by `-buildid` via `-toolexec` while preserving Go's `(cached)` hits; `tools/gate/go_build.go` passes `-ldflags=-s -w` in argv and caps concurrent module builds per wave at `4`. | 2026-11-25 (updated 2026-11-28), designer | `a247b891` |
| <a id="D-WT3"></a>`D-WT3` | Fixture tests in `tillr-drain` (`keep_test.go`, `restart_live_test.go`) hardlink (`os.Link` with cross-mount copy fallback) read-only helper binaries instead of copying `30–37.5 MB` executables per test, and `TestWatchWaitIdleUnderStoreWritesAndDeliversAlert` in `wake_test.go` bounds its synthetic WAL write burst so its `t.TempDir()` stays `<= 32 MiB`. | 2026-11-25 (updated 2026-11-28), designer | `a247b891` |
| <a id="D-WT4"></a>`D-WT4` | `tillr-gate`, `JudgeHeavy`, `tillr-run`, and Observatory build helpers export `NODE_DISABLE_COMPILE_CACHE=1` so Node v24's `module.enableCompileCache()` writes zero files into `/tmp/node-compile-cache` during ephemeral runs. **Rejected:** keeping `/tmp/node-compile-cache` enabled across temp-copied `web/` trees. | 2026-11-25, designer | `123f510c`, `70c72ed2`, `aab7689f`, `a247b891` |
| <a id="D-WT5"></a>`D-WT5` | `Serve` in `tools/tillr/notify/notify.go` unlinks `<sock>.lock` alongside `<sock>` while holding `LOCK_EX` and checks `os.SameFile` after `Flock(LOCK_EX|LOCK_NB)`; `SocketPath` honors `TILLR_NOTIFY_DIR` (set to `<check-tmp>/n` by check runners) and prefers `$XDG_RUNTIME_DIR/tillr` for live daemons; `examine_coordinator_test.go` and `notify_exited_test.go` prefer `TILLR_NOTIFY_DIR` / short `os.TempDir()` instead of unconditional `"/tmp"`. | 2026-11-25 (updated 2026-11-28), designer | `2e3c666b` |
| <a id="D-WT6"></a>`D-WT6` | Durable workspace paths (`.tillr/state.db*`, `.tillr/loop/`, worktrees, run transcripts under `scratch/` / legacy `durable/`, `.rolling`, `.requests`/`.fixers`/`.replay`/`.revert`, `<git-common-dir>/tillr-gate/`, content-addressed `bin/` and `tillr-observatory/`) stay on disk; ephemeral check and suite scratch follows [`OQ-WT2`](#OQ-WT2). | 2026-11-25 (updated 2026-11-28), designer | `9a010977` |
| <a id="D-WT7"></a>`D-WT7` | Accept a ten-lane `/tmp` peak ceiling of **`2,147,483,648` bytes (`2 GiB`)** ([`OQ-WT1`](#OQ-WT1)), record `/tmp` occupancy every 60 seconds in `drain.tmp-usage` (`tmp_used_bytes = max(tree_alloc_bytes, fs_used_bytes)` with `fs_used_bytes` populated only on `tmpfs`), and alert via `tools/tillr-watch/rules/drain-tmp-usage-high.toml` when `event.tmp_used_bytes > 2147483648` (observational only). | 2026-11-25 (updated 2026-12-03), designer | `cd69eafc`, `9a010977` |
