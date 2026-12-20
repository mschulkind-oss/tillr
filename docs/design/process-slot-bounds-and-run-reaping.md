---
title: "Counting process slots, stopping shim loops, and reaping or holding run survivors"
status: in-review
stage: DESIGN
updated: 2026-12-20
tags:
  - tillr
  - drain
  - run
  - watch
  - process
  - shims
  - cgroup
  - design
summary: "Establishes from 2026-11-29 crash records, live /proc inspections, and a 21,800-fork/sec reproduction why the container hit pids.max = 32768 and died, and specifies four orthogonal fixes across tools/tillr-run, tools/tillr-drain, and tools/tillr-watch: skipping every lane shim directory in shim_resolve and enforcing go/whole-suite on scratch clones (D-PSB1, built in bdfdf5a6, ca3577fd), recording 1-minute cgroup v2 task utilization in drain.cgroup-pids and alerting at 50% via drain-cgroup-pids-high (D-PSB2, D-TW-CPH1, built in e68efe37), enabling PR_SET_CHILD_SUBREAPER with descendant-tree reaping and immutable TILLR_ROOT_* lineage markers in tillr-run exec (D-PSB3, built in b99942f6), and holding and naming PPID 1 and /tmp survivors via owned-process attribution without cmdline/exe-only false holds (D-PSB4, initial build in dc59194c, narrowed to RequireOwnedProcessMatch for lane-run-children-live in 5eb786ad and pending for run-processes-live) — while leaving writable per-run cgroup delegation (Task s5) open for the owner in OQ-PSB1."
next: "Apply revised D-PSB4 owned-process matching (RequireOwnedProcessMatch: true) to SurvivingRunProcesses (run-processes-live) to match RecheckLaneChildren (5eb786ad), and answer OQ-PSB1 to decide whether yolo-jail delegates writable child cgroups for hard per-run pids.max caps (Task s5 in process-slot-bounds-and-run-reaping-plan.md); Tasks s1 through s3 and the lane-run-children-live half of revised s4 are built on main (bdfdf5a6, ca3577fd, e68efe37, b99942f6, dc59194c, 5eb786ad)."
depends-on:
  - ./landing-principles.md
  - ./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report
  - ./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out
  - ./landing-principles.md#12-a-principle-cites-the-measurement-that-produced-it
  - ./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act
  - ./landing-principles.md#15-land-the-smallest-functional-change
  - ../reference/authority-not-approval.md
  - ../reference/authority-not-approval.md#terms
  - ../reference/authority-not-approval.md#what-owner-only-is-for
  - ../reference/tillr-lane-shims.md
  - ../reference/tillr-lane-shims.md#OQ-LS2
  - ../reference/tillr-lane-shims.md#OQ-LS3
  - ../reference/tillr-lane-shims.md#decision-ledger
  - ../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2
  - ./tillr-watch.md
  - ./tillr-watch/decision-record-files.md#R-TW-DR1
  - ./tillr-watch/decision-record-files.md#R-TW-DR2
  - ./tillr-watch/decision-record-files.md#D-TW-DR1
  - ./tillr-watch/ended-run-scratch-process.md#D-TW-ERSP1
  - ./tillr-vocabulary.md#5-the-words
  - ../tillr/decision-provenance-review.md#OQ-PR8
  - ../tillr/decision-provenance-review.md#6-how-this-stops-happening
related:
  - ./tillr-watch/cgroup-pids-high.md
  - ./process-slot-bounds-and-run-reaping-plan.md
  - ../reference/gate-test-capacity.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "30ac2b54efcfe434cfcfee64f7fa334b549df6c3a70f1445b475bf32b0e87ea2"
  open-oqs:
    - OQ-EMS2
    - OQ-PSB1
---

# Counting process slots, stopping shim loops, and reaping or holding run survivors

**Status:** 2026-12-17 (verified at `987150a73312`). Tasks `s1`–`s3` ([`D-PSB1`](#D-PSB1)–[`D-PSB3`](#D-PSB3) and [`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1)) are built on `main`: lane-shim loop prevention and scratch-clone `go/whole-suite` enforcement in `bdfdf5a6` and `ca3577fd`, `drain.cgroup-pids` and `drain-cgroup-pids-high` in `e68efe37` (rule delivery reclassified in `f8a45056`), and Linux `PR_SET_CHILD_SUBREAPER` with descendant-tree reaping and immutable `TILLR_ROOT_*` lineage in `b99942f6`. Initial Task `s4` (`PPID = 1` / `/tmp` survivor holds) landed in `dc59194c`; commit `5eb786ad` subsequently narrowed `RecheckLaneChildren` (`lane-run-children-live`) to owned-process attribution (`RequireOwnedProcessMatch: true`) after `/proc/<pid>/cmdline` and `/proc/<pid>/exe` path strings caused false holds on unrelated processes, and the 2026-12-17 designer revision to [`D-PSB4`](#D-PSB4) extends that same owned-process rule to `SurvivingRunProcesses` (`run-processes-live`, pending build). Every mechanism, event payload, teardown rule, hold rule, and build slice below ([`D-PSB1`](#D-PSB1) through [`D-PSB4`](#D-PSB4) in the [Decision Ledger](#decision-ledger), paired with [`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1)) is recorded from an operator request as **the designer's decision, not an owner ruling**, which the owner may overturn ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). Only dated verbatim quotations of the owner's words are cited as owner rulings, and container cgroup delegation policy (Task `s5`) remains open for the owner in [`OQ-PSB1`](#OQ-PSB1).

> **In short.** On 2026-11-29 at about 07:12 ET, the container hit its single shared cgroup v2 ceiling (`pids.max = 32768` kernel tasks) and died with `fork: retry: Resource temporarily unavailable`. Four measured causes drove the climb: nested lane runs placed two `shims/bin` directories on `PATH` so `shim_resolve` bounced between inner and outer shims at `21,800` forks per second while holding the outer PID alive indefinitely; `verify` runs cloned the repository into `$TILLR_SCRATCH_DIR` where `shim__go_repo_module` exempted them from `go/whole-suite`; `pids.current` counts every OS thread across `tillr-drain`, the gate, the operator session, and ten concurrent Go and Node lanes; and backgrounded and nested test processes left their process group, overwrote `TILLR_RUN_ID` and `TILLR_LOOP_STORE`, changed `cwd` to `/tmp`, and reparented to container `PID 1`, escaping both `endRunProcesses` and `lane-run-children-live`. Fixing `shim_resolve` and scratch-clone detection ([Section 2](#2-stopping-shim-ping-pong-and-scratch-clone-whole-suite-bypasses-d-psb1)), sampling cgroup v2 `pids.current` against `pids.max` with an early watch alert ([Section 3](#3-recording-container-task-count-against-pidsmax-and-alerting-early-d-psb2)), making `tillr-run exec` a Linux child subreaper with immutable `TILLR_ROOT_*` lineage markers ([Section 4.1](#41-subreaper-teardown-and-immutable-root-run-lineage-in-tillr-run-exec-d-psb3)), and widening settlement and lane-rotation holds to catch and name `PPID = 1` and `/tmp` survivors ([Section 4.2](#42-holding-and-naming-ppid-1-and-tmp-survivors-in-tillr-drain-d-psb4)) closes every gap inside the existing container, while [`OQ-PSB1`](#OQ-PSB1) asks the owner whether `yolo-jail` should also delegate writable child cgroups for hard per-run `pids.max` caps.

**Why it matters.** When `pids.current` reaches `pids.max`, every `fork` and `clone` in the container fails — killing `tillr-drain`, active gates, and the attached operator session at once, with zero prior warning in the store or `tillr-watch`. Even hours after the 2026-11-29 restart, live `/proc` inspection at 17:40 ET caught four orphaned `PPID = 1` shim-forwarding loops and five leaked `PPID = 1` test helpers still running undetected inside the new container ([Section 1.2](#12-mutual-infinite-forwarding-between-outer-and-nested-lane-shims-shim_resolve) and [Section 1.4](#14-ended-run-processes-at-ppid-1-surviving-teardown-and-holds)).

**The shape.** Four independent slices (`s1`–`s4`, with `s1`–`s3` and the `lane-run-children-live` owned-process refinement of `s4` built on `main`, and the `run-processes-live` owned-process refinement of `s4` pending build), plus one optional container-delegation slice (`s5`) gated on [`OQ-PSB1`](#OQ-PSB1):

- **Stop nested shim forwarding and scratch-clone whole-suite bypasses ([Section 2](#2-stopping-shim-ping-pong-and-scratch-clone-whole-suite-bypasses-d-psb1), [`D-PSB1`](#D-PSB1)).** Teach `shim_resolve` (`tools/tillr-run/shims/lib/shim-lib.sh`) to skip every lane shim directory on `PATH`, deduplicate prior shim directories in `WireLaneShimEnv` and `lane-bash-env.sh`, and match `go.mod` module paths in `shim__go_repo_module` (`tools/tillr-run/shims/lib/go.sh`) so repository clones under `$TILLR_SCRATCH_DIR` or `$TMPDIR` still obey `go/whole-suite`.
- **Record cgroup v2 task count against `pids.max` and alert at 50% ([Section 3](#3-recording-container-task-count-against-pidsmax-and-alerting-early-d-psb2), [`D-PSB2`](#D-PSB2), [`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1)).** Sample `/sys/fs/cgroup` (`pids.current`, `pids.max`, `pids.peak`, `pids.events`) once at loop startup and every minute in `tools/tillr-drain/internal/procguard/cgroup_pids.go`, emit `drain.cgroup-pids`, and fire `drain-cgroup-pids-high` when `utilization_pct >= 50` (`16,384` of `32,768` slots).
- **Reap reparented descendants in `tillr-run exec` and preserve root-run lineage ([Section 4.1](#41-subreaper-teardown-and-immutable-root-run-lineage-in-tillr-run-exec-d-psb3), [`D-PSB3`](#D-PSB3)).** Set `PR_SET_CHILD_SUBREAPER` in `tillr-run exec` so double-forked, `setsid()`, and env-scrubbed descendants reparent to `tillr-run exec` rather than `PID 1`, preserve write-once `TILLR_ROOT_*` markers across nested `tillr-run` and `drain.test` runs, and terminate plus `wait4`-reap the full descendant tree and root-marked set before releasing the lane lease.
- **Hold and name `PPID = 1` and `/tmp` survivors at settlement and across passes ([Section 4.2](#42-holding-and-naming-ppid-1-and-tmp-survivors-in-tillr-drain-d-psb4), [`D-PSB4`](#D-PSB4)).** Widen `SurvivingRunProcesses` (`run-processes-live`) and `RecheckLaneChildren` (`lane-run-children-live`) to attribute processes via owned-process proofs (`RequireOwnedProcessMatch: true`): store-scoped `TILLR_RUN_ID`/`TILLR_ROOT_*`/`exec_id` env markers, bounded marked-ancestor lineage (`ancestorRunIDs`), or owned `/proc/<pid>/cwd` inside run scratch, `/tmp/tr-*`, or inactive lane directories — never `/proc/<pid>/cmdline` or `/proc/<pid>/exe` path strings alone — dropping the requirement that `cwd` sit inside `<lane>/worktree` and printing `ppid` alongside `pid` and command.

**Cost.** One shell helper update in `shim-lib.sh` and `go.sh`, one internal sampler file `tools/tillr-drain/internal/procguard/cgroup_pids.go` (adding zero fields or mutexes to `struct Loop`), one shipped watch rule `tools/tillr-watch/rules/drain-cgroup-pids-high.toml`, `PR_SET_CHILD_SUBREAPER` + `TILLR_ROOT_*` in `tools/tillr-run/run/`, and widened `/proc` attribution in `tools/tillr-drain/internal/procguard/`. Zero new database tables and zero extra subprocesses per pass.

**Start at:** [Section 1](#1-empirical-root-cause-of-the-2026-11-29-climb-to-pidsmax) for the forensic measurements and reproduction, [Section 2](#2-stopping-shim-ping-pong-and-scratch-clone-whole-suite-bypasses-d-psb1) for the two-shim and scratch-clone fixes, [Section 3](#3-recording-container-task-count-against-pidsmax-and-alerting-early-d-psb2) for cgroup task telemetry and the watch alert, [Section 4](#4-ending-or-holding-every-process-that-outlives-a-run-including-ppid-1-d-psb3-d-psb4) for subreaper reaping and `PPID = 1` holds, and [Section 7](#7-open-questions) for [`OQ-PSB1`](#OQ-PSB1).

**Needs your ruling:** [`OQ-PSB1`](#OQ-PSB1) on whether `yolo-jail` should delegate a writable cgroup v2 subtree so `tillr-run exec` can enforce a hard per-run `pids.max` cap (plus four designer decisions [`D-PSB1`](#D-PSB1)–[`D-PSB4`](#D-PSB4) in the [Decision Ledger](#decision-ledger) and [`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1), which the owner may overturn).

**Reads with:** [the lane shims design](../reference/tillr-lane-shims.md), [the watch alert rule record for cgroup task utilization](./tillr-watch/cgroup-pids-high.md), [the companion build plan](./process-slot-bounds-and-run-reaping-plan.md), [standalone watch decision records](./tillr-watch/decision-record-files.md), [ended-run scratch process alerts](./tillr-watch/ended-run-scratch-process.md), [landing principles](./landing-principles.md), and [authority, not approval](../reference/authority-not-approval.md).

**Words.** **Item**, **run**, **lane**, **seat**, **candidate**, **verdict**, and **whale** (**operator**) keep their definitions in [the vocabulary](./tillr-vocabulary.md#5-the-words) and [authority, not approval](../reference/authority-not-approval.md#terms). Three terms are coined here:

- **Cgroup task budget** *(coined here)*: the cgroup v2 `pids` controller ceiling (`pids.max`) and current usage (`pids.current`) governing the container, where Linux counts every live kernel task (`CLONE_THREAD` OS thread as well as process) against `pids.max`. *Excludes:* `ps` process counts (which count only thread-group leaders) and `RLIMIT_NPROC` (which the Linux kernel does not enforce on `uid = 0`).
- **Root-run lineage** *(coined here)*: the immutable set of environment markers (`TILLR_ROOT_RUN_EXEC_ID`, `TILLR_ROOT_RUN_ID`, `TILLR_ROOT_LANE_ID`, `TILLR_ROOT_LOOP_STORE`, `TILLR_RUN_TMPDIR`) stamped by the outermost `tillr-run exec` of a worker run and preserved untouched across nested `tillr-run exec` calls and test binaries. *Excludes:* `TILLR_RUN_ID`, `TILLR_RUN_EXEC_ID`, and `TILLR_LOOP_STORE`, which inner test fixtures overwrite for their own isolated sweeps.
- **Subreaper teardown** *(coined here)*: setting Linux `PR_SET_CHILD_SUBREAPER` on `tillr-run exec` before starting the backend adapter so any orphaned descendant that leaves the worker process group reparents to `tillr-run exec` rather than container `PID 1`, allowing `endRunProcesses` to signal and `wait4`-reap the entire descendant tree before releasing the lane lease. *Excludes:* container-wide `pkill` or `pgrep` sweeps.

---

## 1. Empirical Root Cause of the 2026-11-29 Climb to `pids.max`

Recorded run traces from 2026-11-29 (`04:42`–`07:12 ET`), kernel probes inside the container, live `/proc` inspections at `2026-11-29 17:40 ET`, and a controlled two-shim reproduction establish four compounding mechanisms behind the `07:12 ET` container death.

### 1.1 One shared `32,768`-task cgroup v2 pool (`pids.current` counts threads, not just processes)

Probing cgroup v2 files on 2026-11-29 (`read` on `/proc/self/cgroup` and `/sys/fs/cgroup/{pids.current,pids.max,pids.peak,pids.events}`) established three facts about the container boundary:

1. **Single shared pool (`pids.max = 32768`):** `/proc/self/cgroup` reports `0::/` and `/sys/fs/cgroup/pids.max` is `32768`. At `2026-11-29 06:26:37 ET`, an attempt to partition a child cgroup (`mkdir /sys/fs/cgroup/supervisor`) failed with `read-only file system` because `/sys/fs/cgroup` is mounted read-only inside `yolo-jail`. Consequently, `tillr-drain`, `tillr-gate`, revert-replay checks, `tillr-view`, `tillr-watch`, the operator session, and all ordinary and express lanes share one `32,768`-slot budget.
2. **Every OS thread consumes one slot:** Under Linux's cgroup v2 `pids` controller, `pids.current` counts every kernel `task_struct` (`CLONE_THREAD` threads plus processes). Live sampling on 2026-11-29 showed `pids.current` is `6`–`12x` larger than `ps -ef` process count: each compiled Go binary or `*.test` shard holds `10`–`25` OS threads, and each `node`/`pi`/`claude` worker holds `11`–`20` OS threads. Ten concurrent Go test suites plus a heavy proof already occupy `3,000`–`4,700` task slots (`pids.peak = 4698` observed during healthy 10-lane operation after restart) before any runaway fork loop or leaked test tree is added.
3. **`RLIMIT_NPROC` is inert for `uid = 0`:** Because the container runs as `uid = 0` (`CAP_SYS_RESOURCE` / `CAP_SYS_ADMIN`), the Linux kernel bypasses `RLIMIT_NPROC` on `fork`/`clone`, leaving cgroup `pids.max` as the sole hard limit. When `pids.current` reached `32768` at `2026-11-29 ~07:12 ET`, `git` calls printed `fork: retry: Resource temporarily unavailable`, Go's runtime printed `fork/exec …: cannot allocate memory` (`EAGAIN` from `clone` during task exhaustion while memory had zero OOM events), and the container died.

### 1.2 Mutual infinite forwarding between outer and nested lane shims (`shim_resolve`)

Commit `7c313eba` (`2026-11-29 00:20 ET`) taught Go's `findRealGit` (`isLaneShimBin` in [`tools/tillr-run/run/git_guard.go`](../../tools/tillr-run/run/git_guard.go)) to skip *every* staged lane shim directory (`<dir>/../lib/shim-lib.sh`), noting in its comment that otherwise two shims `exec` each other forever. However, `shim_resolve` in [`tools/tillr-run/shims/lib/shim-lib.sh`](../../tools/tillr-run/shims/lib/shim-lib.sh) was left stripping only `$TILLR_SHIM_BIN`:

```sh
case $__r_dir in
    "$TILLR_SHIM_BIN" | "$TILLR_SHIM_BIN"/) continue ;;
esac
```

When a test running inside an outer lane (`PATH=<outer>/shims/bin:/usr/bin:...`) invokes a nested `tillr-run exec` or `InstallLaneShims`, `WireLaneShimEnv` in [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go) strips only the inner `binDir` and prepends `<inner>/shims/bin` ahead of `<outer>/shims/bin`, producing `PATH=<inner>/shims/bin:<outer>/shims/bin:/usr/bin:...`:

1. Any allowed shimmed command (`git add .`, `git --version`, `go env`, `just`, `rm`, `kill`, `sqlite3`) enters `<inner>/shims/bin/<tool>`, sources `<inner>/config.env` (`TILLR_SHIM_BIN=<inner>/shims/bin`), skips `<inner>/shims/bin` in `shim_resolve`, and calls `exec <outer>/shims/bin/<tool> "$@"` **with `PATH` unchanged** (`<inner>/shims/bin` still first).
2. `<outer>/shims/bin/<tool>` sources `<outer>/config.env` (`TILLR_SHIM_BIN=<outer>/shims/bin`), skips only `<outer>/shims/bin`, resolves `<inner>/shims/bin/<tool>` at the front of `PATH`, and calls `exec <inner>/shims/bin/<tool> "$@"`.
3. Because `shim_forward` uses `exec`, the outer process **keeps the same PID forever without returning** (explaining why `git add .` under a lane shim sat unreturned for over 85 minutes before the `07:12 ET` crash), while every bounce forks short-lived subshells (`$(dirname ...)`, `$(cd ... && pwd -P)`, `readlink`, `shim__ts`).

**Controlled reproduction and live `/proc` evidence (2026-11-29):**

- Staging two real shim trees (`outer/shims/bin` and `inner/shims/bin`) from [`tools/tillr-run/shims/lib/shim-lib.sh`](../../tools/tillr-run/shims/lib/shim-lib.sh) on 2026-11-29 with `PATH=<inner>/shims/bin:<outer>/shims/bin:/usr/bin:/bin` and running `<inner>/shims/bin/git --version` remained alive after `250 ms` and advanced `/proc/loadavg`'s last-allocated PID by **`5,460` forks in `250 ms` (`~21,800` forks/sec)** until ended by exact PID.
- Inspecting `/proc/[0-9]*/{stat,cmdline,environ}` on the live container at `2026-11-29 17:40 ET` caught **four live `PPID = 1` runaway shim loops** left behind after their parent `go test` processes timed out and exited:
  - `PID 631455`: `/tmp/TestGoShimWholeSuite2279212190/001/lanes/lane-1/scratch/run-1/shims/bin/go` bouncing against the outer lane's `shims/bin/go`;
  - `PID 508325` and `PID 3456748`: two `TestGoTestChildrenInheritTheShims` inner `shims/bin/git` processes bouncing against their outer lanes' `shims/bin/git`;
  - `PID 722792`: `TestRepeatingCallRecoveryAndEndRepeatingCallViaRunExec` inner `shims/bin/git` bouncing against its outer lane's `shims/bin/git`.

### 1.3 Scratch-directory repository clones bypassing `go/whole-suite`

In [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), the read-only `verify` prompt instructs verifiers that need a writable git checkout to clone into `$TILLR_SCRATCH_DIR`:

```sh
git clone --shared --no-checkout . "<scratch>/cand" && git -C "<scratch>/cand" checkout --detach <head>
```

Meanwhile, `shim__go_repo_module` in [`tools/tillr-run/shims/lib/go.sh`](../../tools/tillr-run/shims/lib/go.sh) begins with:

```sh
shim_within "$__gq" "${TILLR_SCRATCH_DIR:-}" && return 1
```

That single line exempted every repository clone under `$TILLR_SCRATCH_DIR` (and any clone under `$TMPDIR`) from [`OQ-LS2`](../reference/tillr-lane-shims.md#OQ-LS2)'s `go/whole-suite` guardrail. Recorded run artifacts leading into `2026-11-29 07:12 ET` show four `verify` runs (`run-item-request-5868523887-a2-n3`, `run-item-request-8b08e1cace-a2-n3`, `run-item-request-e16c2f7372-a2-n3`, and `run-item-request-9f209df716-a3-n3-003-fresh`) cloning `/workspace` into scratch `cand` and `base` directories and running unsharded whole-package `go test ./drain/ -count=1` concurrently alongside ten active lanes and commit `abf9945a2d83`'s revert-replay heavy checks (`06:51`–`07:11 ET`), driving 32-core load average between `140` and `231`.

### 1.4 Ended-run processes at `PPID 1` surviving teardown and holds

Inspecting `proc-exec.jsonl` traces under the loop run directories from `2026-11-29` proved that ended runs continued spawning processes hours after settlement:

- `run-item-request-5868523887-a2-n3` finished at `2026-11-29 04:42:14 ET` (`08:42:14Z`), yet its `proc-exec.jsonl` kept recording child `exec` events from its backgrounded `drain.test` binary (`TestLiveJudgeRunSurvivesLoopRest`, looping `sleep 0.05` inside `run-item-a-a1-judge`) until **`07:10:42 ET` (`11:10:42Z`) — `8,908` seconds (2 hours 28 minutes) after the run ended**, stopping only when the container exhausted `pids.max`.
- Three other runs (`run-item-request-eb4c3b6424-a1-n2` for `+344s` right up to `07:12:54 ET`, plus two `pi-scout` runs for `+157s` and `+139s`) also recorded post-finish child `exec` events.
- Live `/proc` inspection on `2026-11-29 17:40 ET` likewise caught **five `PPID = 1` leaked test helpers** from ended runs (`PID 2937206` and `PID 2958011` from `TestQuotaPausedRunContinuesOnCurrentBackendAfterProfileChange`; `PID 2991`, `PID 82125`, and `PID 3238978` from `TestLiveJudgeRunSurvivesLoopRest`) still alive alongside the four `PPID = 1` shim loops.

Reading [`tools/tillr-run/run/children.go`](../../tools/tillr-run/run/children.go), [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), [`tools/tillr-drain/drain/process_identity_test.go`](../../tools/tillr-drain/drain/process_identity_test.go), [`tools/tillr-drain/internal/procguard/surviving_processes.go`](../../tools/tillr-drain/internal/procguard/surviving_processes.go), and [`tools/tillr-drain/internal/procguard/lane_children.go`](../../tools/tillr-drain/internal/procguard/lane_children.go) identifies the **four exact code gaps** through which those processes escaped both `endRunProcesses` and `lane-run-children-live`:

1. **Process-group escape and reparenting to `PID 1`:** `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) starts the backend adapter in one process group (`Setpgid: true`) without setting `PR_SET_CHILD_SUBREAPER`. Every child that starts its own process group or session (`Setpgid: true` in nested `tillr-run exec`, `go test` subprocesses, or backgrounded subshells) leaves the worker's PGID and reparents directly to container `PID 1` when its immediate parent exits.
2. **Nested `tillr-run exec` and `drain.test` overwrite run identity variables:**
   - `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) strips and overwrites `TILLR_RUN_ID`, `TILLR_RUN_EXEC_ID`, `TILLR_LANE_EXEC_ID`, and `TILLR_LANE_ID` with the inner test fixture's IDs (`run-item-a-a1-judge`, `lane-1`).
   - `init()` in [`tools/tillr-drain/drain/process_identity_test.go`](../../tools/tillr-drain/drain/process_identity_test.go) overwrites `TILLR_LOOP_STORE` with `/nonexistent/tillr-test-process-<pid>-<ns>/state.db` for the entire `drain.test` binary and every subprocess it spawns.
   - Because `execMark.matches` (`children.go`), `SurvivingRunProcesses` (`surviving_processes.go`), and `LiveRunWorkers` (`presence.go`) check **only** `TILLR_RUN_EXEC_ID` or `(TILLR_RUN_ID && TILLR_LOOP_STORE)`, every `drain.test` subprocess and every nested `tillr-run exec` child becomes invisible to the outer run's reaper and to `tillr-drain`!
3. **Constructed minimal environments (`cmd.Env`):** Any test helper started with an explicit `cmd.Env = []string{"PATH=...", "HOME=..."}` carries zero `TILLR_*` variables, escaping environment-only `/proc` scans once reparented to `PID 1`.
4. **`RecheckLaneChildren` requires `/proc/<pid>/cwd` inside `<laneRoot>/<lane>`:** `RecheckLaneChildren` in [`tools/tillr-drain/internal/procguard/lane_children.go`](../../tools/tillr-drain/internal/procguard/lane_children.go) filters `marked` through `ProcessInCheckout(p, filepath.Join(laneRoot, lane))`. Any survivor whose working directory is `t.TempDir()` (`/tmp/Test...`), `/tmp/tr-*`, or `/workspace` fails `ProcessInCheckout`, so `lane-run-children-live` never holds the lane.

---

## 2. Stopping Shim Ping-Pong and Scratch-Clone Whole-Suite Bypasses (`D-PSB1`)

*Designer's decision (`D-PSB1`, from an operator request, amending `D-LS2` in [`tillr-lane-shims.md`](../reference/tillr-lane-shims.md#decision-ledger) backward-only); the owner may overturn this.*

### 2.1 Skip every lane shim directory in `shim_resolve` and deduplicate `PATH`

1. **Structural lane-shim detection in `shim_resolve` ([`tools/tillr-run/shims/lib/shim-lib.sh`](../../tools/tillr-run/shims/lib/shim-lib.sh)):**
   `shim__lane_dir <dir>` in `shim-lib.sh` (built in `bdfdf5a6`) mirrors `isLaneShimBin` in [`tools/tillr-run/run/git_guard.go`](../../tools/tillr-run/run/git_guard.go):
   - Returns `0` (is a lane shim `bin` directory) when `<dir>` equals `$TILLR_SHIM_BIN` / `$TILLR_SHIM_BIN/` **or** when `[ -f "<dir>/../lib/shim-lib.sh" ] && [ -f "<dir>/../config.env" ]` (checking both raw `<dir>` and physical `cd -P "<dir>/.." && pwd -P` only when `<dir>/../lib/shim-lib.sh` exists, so ordinary `/usr/bin` entries pay zero subshell forks!).
   - Notice the zero-fork fast path: `[ -f "$__r_dir/../lib/shim-lib.sh" ]` is a pure POSIX shell builtin (`[` / `test`) with **zero child processes spawned**.
   - In `shim_resolve`, skip every `$__r_dir` where `shim__lane_dir "$__r_dir"` succeeds, while continuing to preserve downstream `# tillr-git-guard`, `triage-guard`, and `/home/agent/.yolo/bin/block/*` shims (`D-LS2`).
2. **Scrubbing foreign lane-shim `bin` entries when wiring `PATH` ([`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go) and [`tools/tillr-run/shims/lane-bash-env.sh`](../../tools/tillr-run/shims/lane-bash-env.sh)):**
   - Update `WireLaneShimEnv` (`lane_shims.go`) to drop **every** directory satisfying `isLaneShimBin(dir)` (not just the current run's `binDir`) before prepending the active run's `binDir`, and do the same in `lane-bash-env.sh` so nested `tillr-run exec` runs never accumulate multiple `<scratch>/shims/bin` entries on `PATH` in the first place.
   - Keeping both defenses means `WireLaneShimEnv` keeps `PATH` clean by construction, while `shim_resolve` guarantees termination in zero shim-to-shim hops even when a caller or test explicitly constructs `PATH=<shimA>/bin:<shimB>/bin:/usr/bin` (in either `<inner>:<outer>` or `<outer>:<inner>` order).
3. **Required regression tests (`c6`, in `tools/tillr-run/run/lane_shims_rules_test.go`):**
   - Stage an outer lane shim tree and an inner nested lane shim tree, and exercise nested `InstallLaneShims` / `WireLaneShimEnv`, explicit `PATH=<inner>/shims/bin:<outer>/shims/bin:...`, and reverse `PATH=<outer>/shims/bin:<inner>/shims/bin:...` across shimmed `git` (`git status` and `git add .`) and `go` (`go version`). Assert completion under `2s`, exit code `0`, single real-tool execution, and zero surviving child processes.

### 2.2 Enforce `go/whole-suite` on repository clones in `$TILLR_SCRATCH_DIR` and `$TMPDIR`

1. **Module-identity check in `shim__go_repo_module` ([`tools/tillr-run/shims/lib/go.sh`](../../tools/tillr-run/shims/lib/go.sh)):**
   - Replace the unconditional `shim_within "$__gq" "${TILLR_SCRATCH_DIR:-}" && return 1` and `$TMPDIR` exemptions with a module-path match against the repository:
     - First, when `$__gq` sits directly inside `$TILLR_TARGET_DIR` or `$TILLR_REPO_ROOT` (and outside `$TILLR_SCRATCH_DIR` and external `$TMPDIR`), map it to its relative path `<rel>` as today.
     - Second, when `$__gq` is inside `$TILLR_SCRATCH_DIR` or `$TMPDIR`, read the `module <modpath>` directive from `$__gq/go.mod` using shell `read` builtins (zero forks). Check whether any `<root>/go.mod` or `<root>/tools/*/go.mod` under `${TILLR_TARGET_DIR:-}` or `${TILLR_REPO_ROOT:-}` declares that exact `module <modpath>`.
     - If it matches `<root>/<rel>/go.mod`, print `<rel>` and return `0`! That causes `go/whole-suite` to refuse unsharded whole-package `go test` inside `$S/cand/tools/tillr-drain` with the exact `-run` and `tillr-gate shards` remedies ([`OQ-LS2`](../reference/tillr-lane-shims.md#OQ-LS2)), while still honoring a loop-written suite grant (`$TILLR_LOOP_STORE/suite-grants/<run_id>/tools__tillr-drain.json`, [`OQ-ER2`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2)).
     - If `$__gq/go.mod` declares a synthetic module path (`module example.com/fixture`, `module test/mod`, etc.) not declared in the repository, return `1` so unit tests that create temporary Go modules under `t.TempDir()` or `$TILLR_SCRATCH_DIR` continue to run freely.
2. **Align `verify` clone guidance in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go):**
   - Update the scratch-clone paragraph in `judge.go` to remind `verify` runs explicitly that targeted `go test ./pkg -run '^TestName$'` selection (and `tillr-gate shards` only when granted) applies equally inside scratch clones, never unsharded whole-package `go test`.

### 2.3 Alternatives considered and rejected for `D-PSB1`

| Alternative | Why it fails | Verdict |
| :--- | :--- | :--- |
| **Hardcode `exec /usr/bin/<tool>` in `shim_forward`** | Bypasses `# tillr-git-guard` (which protects shared `.git/config`), `triage-guard`, and `/home/agent/.yolo/bin/block/{rm,mv,git}` ([`tillr-lane-shims.md` Section 2](../reference/tillr-lane-shims.md#2-how-yolo-jail-shims-work-and-where-a-lane-differs)). | Rejected. |
| **Track recursion with an exported `TILLR_SHIM_HOP=1` counter** | Still wastes one extra shim hop and subshell spawns, fails if an intermediate wrapper resets env vars while keeping `PATH`, and leaves outer shim rules running against inner commands. | Rejected. |
| **Forbid `git clone` in `verify` runs altogether** | `verify` runs occasionally need a detached scratch checkout to test a candidate command without dirtying the lane worktree; enforcing `go/whole-suite` on cloned repo modules blocks the whole-suite storm without breaking legitimate targeted checks. | Rejected. |

---

## 3. Recording Container Task Count Against `pids.max` and Alerting Early (`D-PSB2`)

*Designer's decision (`D-PSB2`, from an operator request, paired with standalone watch decision record [`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1)); the owner may overturn this.*

### 3.1 Cgroup v2 sampler and `drain.cgroup-pids` event in `tillr-drain`

To respect `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) (`drainAllowlist`, `maxLoopFields = 159`, `maxLoopMutexes = 26`, and `<= 10`-line wrappers in `*_bridge.go`), all cgroup sampling logic lives in **`tools/tillr-drain/internal/procguard/cgroup_pids.go`** and piggybacks on `Loop`'s existing `processCPUMu` and `lastProcessCPU *procguard.ProcessCPUSnapshot` (adding **zero** fields and **zero** mutexes to `struct Loop`, and **zero** new domain files in `tools/tillr-drain/drain/`):

1. **Cgroup path resolution (`resolveSelfCgroupDir`):**
   - Read `<procRoot>/<selfPID>/cgroup` (defaulting to `/proc/<os.Getpid()>/cgroup`) and find the unified cgroup v2 line `0::<relpath>`.
   - Join `<relpath>` under configurable `cgroupRoot` (default `/sys/fs/cgroup`; injectable in `CPUTrackerParams` so unit tests exercise synthetic cgroup trees in `t.TempDir()`). Inside `yolo-jail` (`cgroupns=private`), `/proc/self/cgroup` is `0::/`, which joins to `/sys/fs/cgroup`; on unnamespaced Linux hosts, `0::<relpath>` joins to `/sys/fs/cgroup/<relpath>`. Under [`R-TW-DR2`](./tillr-watch/decision-record-files.md#R-TW-DR2), resolve that single deterministic path and return `ok = false` without fallback when cgroup v2 `pids.current` is not mounted (for example on macOS).
2. **Files read (pure in-process file reads, zero subprocesses):**
   - `pids.current` -> `pids_current` (`int64`, current kernel tasks/threads + processes in the cgroup).
   - `pids.max` -> when `"max"`, `limited = false`, `pids_max = 0`, `utilization_pct = 0`, `utilization_bps = 0`; when a positive integer `M`, `limited = true`, `pids_max = M`, `utilization_pct = (pids_current * 100) / M` (`int64`, integer percent `0..100+`), and `utilization_bps = (pids_current * 10000) / M` (`int64`, basis points `0..10000+`).
   - `pids.peak` (optional kernel 6.2+ file; `0` if absent on older kernels) -> `pids_peak` (`int64`).
   - `pids.events` (`max <N>` line) -> `fork_failures_max` (`int64`, cumulative times `pids.max` refused a `fork`/`clone` in this cgroup) and `fork_failures_max_delta` (`int64`, increase since the previous sample in this loop session, `0` on the startup baseline sample).
3. **Why integer `utilization_pct` and `utilization_bps` are mandatory:**
   - In [`tools/tillr/watch/expression.go`](../../tools/tillr/watch/expression.go), relational operators (`<`, `<=`, `>`, `>=`) evaluate operands through `integer(v)`, which calls `json.Number.Int64()` and returns `false` on any JSON number containing a decimal point! Emitting integer `utilization_pct` (`int64`) and `utilization_bps` (`int64`) ensures `tillr-watch` predicates (`event.utilization_pct >= 50`, `event.utilization_pct < 50`) evaluate deterministically with zero floating-point parse failures.
4. **Sampling cadence and event registration:**
   - Register `CgroupPidsKind = "drain.cgroup-pids"` in `tools/tillr-drain/internal/procguard/cgroup_pids.go` (`event.Register(CgroupPidsKind, drainmodel.Utility)`), re-export `CgroupPidsKind` and `CgroupPidsFact` in [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go), and add `"drain.cgroup-pids"` in sorted order to [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json).
   - Unlike `drain.process-cpu` (which needs two tick snapshots a minute apart before emitting its first delta), cgroup `pids.current` and `pids.max` are instantaneous gauges: emit one `drain.cgroup-pids` event immediately on first sample after loop session initialization and once every minute thereafter inside `RecordProcessCPUIfDue` (`object_type = "cgroup"`, `object_id = &cgroupPath`), logging store write errors via `Reportf` without stopping the loop.

```json
{
  "session_id": "sess-20261129-01",
  "cgroup_path": "/sys/fs/cgroup",
  "limited": true,
  "pids_current": 1842,
  "pids_max": 32768,
  "pids_peak": 4698,
  "utilization_pct": 5,
  "utilization_bps": 562,
  "fork_failures_max": 0,
  "fork_failures_max_delta": 0
}
```

### 3.2 Watch rule `drain-cgroup-pids-high` ([`./tillr-watch/cgroup-pids-high.md`](./tillr-watch/cgroup-pids-high.md))

Per owner ruling [`R-TW-DR1`](./tillr-watch/decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./tillr-watch/decision-record-files.md#D-TW-DR1), the complete `tillr-watch` rule contract and ledger row [`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1) live in their own standalone decision record [`docs/design/tillr-watch/cgroup-pids-high.md`](./tillr-watch/cgroup-pids-high.md) with zero edits to [`docs/design/tillr-watch.md`](./tillr-watch.md) or any existing file under `docs/design/tillr-watch/`. In summary:

- **Rule ID and file:** `drain-cgroup-pids-high` (`severity = "high"`, `scope = "core"`) in `tools/tillr-watch/rules/drain-cgroup-pids-high.toml`.
- **Pattern and threshold:** Unwindowed `predicate_match` grouped by `cgroup_path`, opening when `(event.limited == true and event.utilization_pct >= 50) or event.fork_failures_max_delta > 0` (`16,384` of `32,768` tasks — `3.48x` above the measured 10-lane peak of `4,698` tasks so normal busy 10-lane operation never alerts per [`D-TW73`](./tillr-watch.md#D-TW73), while leaving `16,384` task slots of headroom before `pids.max` kills the container) and resolving (`condition-cleared`) when `(event.limited == false or event.utilization_pct < 50) and event.fork_failures_max_delta == 0`.

### 3.3 Alternatives considered and rejected for `D-PSB2`

| Alternative | Why it fails | Verdict |
| :--- | :--- | :--- |
| **Count `/proc` PIDs (`os.ReadDir("/proc")` or `ps`) and compare against `RLIMIT_NPROC`** | Misses `CLONE_THREAD` OS threads (`6`–`12x` undercount relative to cgroup `pids.current`) and reads `RLIMIT_NPROC`, which does not bound `uid = 0` in the container. | Rejected. |
| **Emit `utilization_pct` as a JSON float (`56.25`)** | `integer()` in [`tools/tillr/watch/expression.go`](../../tools/tillr/watch/expression.go) rejects decimal JSON numbers on `>=` and `<`, silently preventing the watch rule from ever matching. | Rejected. |
| **Read `/sys/fs/cgroup` directly inside `tillr-watch`** | Violates [`D-TW4`](./tillr-watch.md#D-TW4) (watch rules are pure store readers) and leaves no historical `pids.current` climb record in `.tillr/state.db` if the container dies. | Rejected. |

---

## 4. Ending or Holding Every Process That Outlives a Run, Including `PPID 1` (`D-PSB3`, `D-PSB4`)

### 4.1 Subreaper teardown and immutable root-run lineage in `tillr-run exec` (`D-PSB3`)

*Designer's decision (`D-PSB3`, from an operator request); the owner may overturn this.*

Two kernel and environment invariants in [`tools/tillr-run/run/`](../../tools/tillr-run/run/) close the teardown gaps identified in [Section 1.4](#14-ended-run-processes-at-ppid-1-surviving-teardown-and-holds) before a normal or timed-out run ever releases its lane lease:

1. **Make `tillr-run exec` a child subreaper on Linux (`PR_SET_CHILD_SUBREAPER`):**
   - Verified live inside this container on 2026-11-29 (`prctl(PR_SET_CHILD_SUBREAPER, 1)` returns `0` with no extra capabilities required): add `setChildSubreaper()` in `tools/tillr-run/run/subreaper_linux.go` (`unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)`) and a no-op stub in `subreaper_other.go`, invoked at the start of `Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) before starting the backend adapter.
   - **Effect:** Whenever any descendant of the run — a `go test` binary, a nested `tillr-run exec`, a `setsid()` daemon, a double-forked helper with `cwd = "/tmp"`, or a subprocess launched with an empty `cmd.Env = []string{}` — outlives its immediate parent while `tillr-run exec` is still running, the Linux kernel reparents it to **`tillr-run exec` (`ppid == os.Getpid()`) instead of container `PID 1`**.
   - **Safe `wait4` reaping without racing Go's `exec.Cmd.Wait()`:** While the backend adapter (`cmd`) is still running, `tillr-run exec` must **not** call `wait4(-1, ...)` concurrently with `cmd.Wait()`, because stealing `cmd.Process.Pid`'s exit status would make `cmd.Wait()` fail with `ECHILD`. Instead, `cmd.Wait()` finishes first (reaping the direct adapter child); immediately afterward, inside `endRunProcesses`, `tillr-run exec` is free to call `unix.Wait4(-1, &ws, unix.WNOHANG, nil)` in a loop to reap every reparented orphan zombie cleanly.
2. **Stamp write-once `TILLR_ROOT_*` lineage variables in `Exec` ([`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)):**
   - Define five immutable root-run variables:
     - `TILLR_ROOT_RUN_EXEC_ID`
     - `TILLR_ROOT_RUN_ID`
     - `TILLR_ROOT_LANE_ID`
     - `TILLR_ROOT_LOOP_STORE`
     - `TILLR_RUN_TMPDIR` (canonical path of the run's `/tmp/tr-*` directory when created)
   - **Write-once rule:** In `Exec` (`exec.go`), do **not** include `TILLR_ROOT_*` in the `withoutEnv` strip list! Populate each `TILLR_ROOT_*` key **only when absent or empty in the incoming `env`**:
     - Outermost `tillr-run exec` (dispatched by `tillr-drain`) sees `TILLR_ROOT_*` unset and stamps `TILLR_ROOT_RUN_EXEC_ID=<execID>`, `TILLR_ROOT_RUN_ID=<req.RunID>`, `TILLR_ROOT_LANE_ID=<laneID>`, and `TILLR_ROOT_LOOP_STORE=<canonical storePath>` (and records `exec_id` on `run.allocate` / `runs` so `tillr-drain` knows every `exec_id` a run ever leased).
     - Nested `tillr-run exec` inside a test (`TestLiveJudgeRunSurvivesLoopRest`, `TestRepeatingCallRecoveryAndEndRepeatingCallViaRunExec`, etc.) overwrites `TILLR_RUN_EXEC_ID` and `TILLR_RUN_ID` so the inner `Exec` reaps only its own inner fixture, **while preserving the outer run's `TILLR_ROOT_*` markers intact** on every nested child!
     - `init()` in [`tools/tillr-drain/drain/process_identity_test.go`](../../tools/tillr-drain/drain/process_identity_test.go) continues overwriting `TILLR_LOOP_STORE` so concurrent `drain.test` runs never sweep one another, **while leaving `TILLR_ROOT_LOOP_STORE` untouched** so when the outer worker run finishes, the outer reaper and `tillr-drain` still own every leaked `drain.test` child!
3. **Unified descendant-tree + root-marker teardown in `endRunProcesses` ([`tools/tillr-run/run/children.go`](../../tools/tillr-run/run/children.go)):**
   - Update `scanMarkedProcesses` (renamed or accompanied by `scanOwnedRunProcesses`) to collect every live non-zombie same-UID process in `/proc` (excluding `runnerLineage()`) that either:
     1. lies in the transitive `PPID` descendant tree rooted at `os.Getpid()` (`tillr-run exec` as subreaper, catching `env={}` and `setsid()` orphans!), **or**
     2. matches `execMark` on current markers (`TILLR_RUN_EXEC_ID=<execID>` or `TILLR_RUN_ID=<runID>` + `TILLR_LOOP_STORE=<store>`), **or**
     3. when this `Exec` is the root run (`os.Getenv("TILLR_ROOT_RUN_EXEC_ID") == ""` at entry, i.e., `mark.isRoot`), matches `TILLR_ROOT_RUN_EXEC_ID=<execID>` or (`TILLR_ROOT_RUN_ID=<runID>` + `TILLR_ROOT_LOOP_STORE=<store>`).
   - **All process-group signals go through [`tools/tillr/procgroup`](../../tools/tillr/procgroup/procgroup.go)** (`procgroup.Signal` / `procgroup.Kill`, preserving `TestNoDirectGroupKillOutsideHelper`), and individual PIDs are signaled via `pidfd_open` + `pidfd_send_signal` after verifying `/proc/<pid>/stat` `starttime` matches.
   - Send `SIGTERM` first with a bounded grace (`250ms` max wait when any target survives, polling every `10ms` while calling `unix.Wait4(-1, &ws, unix.WNOHANG, nil)`), then `SIGKILL` any remaining targets across repeated `10ms` sweeps (up to `2s`) with `Wait4(-1, WNOHANG)` until zero owned non-zombie processes remain (returning an error naming surviving PIDs if unkillable `D`-state processes persist).
4. **Orthogonality with [`tillr-lane-shims.md` `OQ-LS3`](../reference/tillr-lane-shims.md#OQ-LS3) (`CLONE_NEWPID`):**
   - `PR_SET_CHILD_SUBREAPER` is set on `tillr-run exec` in the **outer** PID namespace, and `/proc` scans in `children.go` read the outer `/proc` (`/proc/<outer_pid>/...`). When `CLONE_NEWPID` is active on a child namespace helper, kernel PID-namespace teardown (`zap_pid_ns_processes`) additionally `SIGKILL`s the child namespace on namespace-init exit; when `CLONE_NEWPID` is off or unsupported, `PR_SET_CHILD_SUBREAPER` + `TILLR_ROOT_*` still catches every `setsid()` and env-scrubbed descendant. Outer `kill` / `procgroup.Signal` never receives an inner-namespace PID.

### 4.2 Holding and naming `PPID 1` and `/tmp` survivors in `tillr-drain` (`D-PSB4`)

*Designer's decision (`D-PSB4`, from an operator request; revised backward-only on 2026-12-17 from an operator request and repository evidence in `5eb786ad`); not an owner ruling — the owner may overturn this.*

Even with `PR_SET_CHILD_SUBREAPER` in `tillr-run exec`, a process can still outlive an ended run and be reparented to **container `PID 1`**: if `tillr-run exec` itself dies abruptly (`SIGKILL`, crash, power/container kill before `endRunProcesses` runs), the kernel reparents all of `tillr-run exec`'s subreaped children to `PID 1`.

Initial `D-PSB4` (`dc59194c`) attributed survivors by `/proc/<pid>/cmdline` and `/proc/<pid>/exe` path strings in addition to environment markers and `/proc/<pid>/cwd`. Repository evidence subsequently proved that attributing by `/proc/<pid>/cmdline` or `/proc/<pid>/exe` alone produces false holds whenever an unrelated operator or diagnostic process (`bash`, `rg`, `ps`, `sh -c "echo <scratch>"`, or inspection tooling) mentions a run ID or run path in its arguments: commit `5eb786ad` (`fix(drain): verify lane child process ownership`) added `RequireOwnedProcessMatch: true` to `SurvivorMatchInput` (`tools/tillr-drain/internal/procguard/survivor_match.go`) and enabled it on `RecheckLaneChildren` (`lane-run-children-live`), leaving `SurvivingRunProcessesWithOptions` (`run-processes-live`) still running with `RequireOwnedProcessMatch: false`. Revised `D-PSB4` aligns both `SurvivingRunProcesses` ([`tools/tillr-drain/internal/procguard/surviving_processes.go`](../../tools/tillr-drain/internal/procguard/surviving_processes.go), emitting `ReasonRunProcessesLive = "run-processes-live"` on `drain.item-fault` at settlement) and `RecheckLaneChildren` ([`tools/tillr-drain/internal/procguard/lane_children.go`](../../tools/tillr-drain/internal/procguard/lane_children.go), emitting `ReasonLaneChildren = "lane-run-children-live"` on `drain.lane-refused` across passes and before lane reuse) on the same owned-process attribution rule (`RequireOwnedProcessMatch: true`):

1. **Unified owned-process attribution (`ScanRunSurvivors` with `RequireOwnedProcessMatch: true` in [`tools/tillr-drain/internal/procguard/survivor_match.go`](../../tools/tillr-drain/internal/procguard/survivor_match.go)):**
   A live non-zombie (`state != 'Z' && state != 'X'`) same-UID process in `procRoot` (`pid != selfPID`, not in the current loop's ancestor lineage, and not an unmarked child/descendant of `selfPID`, **explicitly including `PPID == 1`**) is attributed to an ended run `(runID, laneID, execIDs, scratchDirs, runTmpDirs)` when it does **not** carry a `TILLR_RUN_ID` or `TILLR_ROOT_RUN_ID` belonging to a currently live run (`lanes.state = 'leased'` or unsettled `read_only_runs`) **and** satisfies at least one of three owned-process proofs:
   - **Store-scoped environment lineage (`/proc/<pid>/environ`):**
     - `(TILLR_RUN_ID == runID && TILLR_LOOP_STORE == resolvedStore)` (existing match), **or**
     - `(TILLR_ROOT_RUN_ID == runID && TILLR_ROOT_LOOP_STORE == resolvedStore)`, **or**
     - `(TILLR_RUN_EXEC_ID in execIDs && TILLR_LOOP_STORE == resolvedStore)` or `(TILLR_ROOT_RUN_EXEC_ID in execIDs && TILLR_ROOT_LOOP_STORE == resolvedStore)`, **or**
     - (for `RecheckLaneChildren` when `laneID` has no live lease) `(TILLR_ROOT_LANE_ID == laneID && TILLR_ROOT_LOOP_STORE == resolvedStore)`;
   - **Bounded marked-ancestor lineage (`ancestorRunIDs`):**
     - Walking up `/proc/<pid>/stat` `PPID` (up to 64 hops, stopping at `PID <= 1` or loop ancestors), any live ancestor carries one of the store-scoped run, root-run, exec, or root-exec environment markers above for `runID` (catching live env-scrubbed children/grandchildren of a marked run process without matching unrelated processes);
   - **Owned working directory (`/proc/<pid>/cwd`):**
     - `readlink(/proc/<pid>/cwd)` (stripping `" (deleted)"`) matches on a **path-component boundary** (both raw and symlink-resolved; `lane-1` never matches `lane-10` and `run-1` never matches `run-10`):
       1. the ended run's durable/scratch directory (`<laneRoot>/<laneID>/durable/<runID>`, `<laneRoot>/<laneID>/scratch/<runID>`, and any `{Kind: "scratch"}` path in `runs.artifact_refs`),
       2. the ended run's recorded temp directory (`/tmp/tr-*` stored from `TILLR_RUN_TMPDIR`), or
       3. (when `laneID` has no live lease) the lane's directory (`<laneRoot>/<laneID>`).
   - **Explicitly excluded (never ownership evidence alone):** `/proc/<pid>/cmdline` (argv) mentioning a run ID, scratch path, `/tmp/tr-*` path, or lane directory; `/proc/<pid>/exe` paths alone; and `TILLR_RUN_EXEC_ID` / `TILLR_ROOT_RUN_EXEC_ID` markers without a matching `TILLR_LOOP_STORE` / `TILLR_ROOT_LOOP_STORE`. Per-run cgroup ownership is not available while `/sys/fs/cgroup` remains read-only (open in [`OQ-PSB1`](#OQ-PSB1)).
2. **Drop `ProcessInCheckout` as a prerequisite in `RecheckLaneChildren` (`lane_children.go`):**
   - Previously, `RecheckLaneChildren` ignored an ended run's marked survivor whenever `/proc/<pid>/cwd` had moved outside `<laneRoot>/<lane>` (such as `/tmp/Test...` or `/workspace`).
   - Under `D-PSB4`, **every** surviving process attributed to an ended run of `lane` by the owned-process proofs above holds `lane` with `ReasonLaneChildren` (`lane-run-children-live`), regardless of whether its `cwd` is `/workspace/.tillr/lanes/<lane>/worktree`, `/tmp/Test...`, or `/` and regardless of whether its `PPID` is `1`! Once all attributed PIDs exit, the next pass's `RecheckLaneChildren` restores the lane automatically (`drain.lane-restored`), preserving existing self-healing recovery.
3. **Include `PPID` in hold diagnostics (`SurvivingProcess` and `FormatLaneChildrenRefusalProcs`):**
   - Extend `SurvivingProcess` (`surviving_processes.go`) with `PPID int` (read from `/proc/<pid>/stat` field 4 alongside `Start`), formatting each entry as `"<pid> (ppid=<ppid>, <command>)"` in `ReasonRunProcessesLive` (`drain.item-fault`) and in `FormatLaneChildrenRefusalProcs` (`drain.lane-refused`, `tillr drain why`, and `tillr view waiting`), with the exact `kill <pid ...>` remedy naming only verified PIDs (never `pkill`, `killall`, or `pgrep`).
4. **Relationship to [`./tillr-watch/ended-run-scratch-process.md`](./tillr-watch/ended-run-scratch-process.md#D-TW-ERSP1):**
   - `D-TW-ERSP1` specifies a separate background watch event (`drain.run-scratch-process`) for `cmdline` scratch matches. `D-PSB4` acts immediately in the control plane (`run-processes-live` at settlement + `lane-run-children-live` across passes, already watched by [`tools/tillr-watch/rules/drain-lane-refused.toml`](../../tools/tillr-watch/rules/drain-lane-refused.toml)) using owned-process attribution (`RequireOwnedProcessMatch: true`) so operator inspection commands never fault active items or lanes. `ended-run-scratch-process.md` is not edited here ([`./tillr-watch/decision-record-files.md` Section 3.1](./tillr-watch/decision-record-files.md#31-pure-range-predicate-basehead), Clause 2).

### 4.3 Alternatives considered and rejected for `D-PSB3` and `D-PSB4`

| Alternative | Why it fails | Verdict |
| :--- | :--- | :--- |
| **Auto-kill survivors inside `tillr-drain` when `RecheckLaneChildren` sees them** | Violates owner rulings [`OQ-TW2`](./tillr-watch.md#OQ-TW2) and [`D-TW48`](./tillr-watch.md#D-TW48) (`"We don't cover issues. We use this to find the issues and fix them"`): `tillr-run exec` reaps its own run before exiting, and anything that somehow survives `tillr-run exec` is a defect that holds the item/lane and names the exact PIDs for diagnosis rather than silently sweeping `/proc` from the loop. | Rejected. |
| **Sweep processes by command pattern (`pkill -f`, `pgrep`)** | Matches sibling lanes, the landing gate, and the trunk proof running as the same UID; on 2026-11-20 `pkill -f go-test-shards` killed the trunk proof and left trunk unproved for eight hours. | Rejected. |
| **Keep `ProcessInCheckout` (`/proc/<pid>/cwd` under `<lane>`) on `lane-run-children-live`** | Directly caused `RecheckLaneChildren` to miss `PPID = 1` `drain.test` helpers and shim loops whose `cwd` was `/tmp/Test...` on 2026-11-29; even a process in `/tmp` consumes the shared cgroup `pids.max` pool and still holds inherited descriptors or env credentials from the ended run. | Rejected. |
| **Attribute `run-processes-live` / `lane-run-children-live` by `/proc/<pid>/cmdline` or `/proc/<pid>/exe` path strings alone** | Initially built in `dc59194c`, but caused false holds on unrelated operator `bash`/`inspect`/`ps`/`rg` commands whose argv mentioned a run ID or run path; superseded by `RequireOwnedProcessMatch: true` (`5eb786ad` for `lane-run-children-live`, extended to `run-processes-live` in the 2026-12-17 revision of `D-PSB4`). | Rejected (superseded). |
| **Match only bare `TILLR_RUN_ID=<run_id>` (dropping `TILLR_LOOP_STORE`, `TILLR_ROOT_*`, `exec_id`, `ancestorRunIDs`, and owned `cwd`)** | Cross-matches runs with identical IDs in other stores and breaks [`D-PSB3`](#D-PSB3) coverage for nested `tillr-run exec` and `drain.test` survivors whose `TILLR_RUN_ID` / `TILLR_LOOP_STORE` were overwritten, as well as env-scrubbed descendants (`ancestorRunIDs`) and orphans holding an owned run `cwd`. | Rejected. |

---

## 5. Check Against Landing Principles and Authority, Not Approval

| Principle / Rule | How this design conforms |
| :--- | :--- |
| **[Landing Principle 7 — Surface parked work](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)** & **[Principle 13 — Name an active mover](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)** | `run-processes-live` (`drain.item-fault`) and `lane-run-children-live` (`drain.lane-refused`) surface every held item and lane on `tillr drain why`, `tillr view waiting`, and `drain-lane-refused` alerts with exact `PID`, `PPID`, and `kill <pids>` remediation, and clear automatically once those PIDs exit. |
| **[Landing Principle 11 — Diagnose, never wait out](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)** & **[Principle 12 — Cite measurements](./landing-principles.md#12-a-principle-cites-the-measurement-that-produced-it)** | Every fix targets a reproduced or trace-recorded mechanism from 2026-11-29 (`5,460` forks / `250 ms` two-shim reproduction, `8,908s` post-finish `drain.test` trace, `4,698` healthy 10-lane task peak vs `32,768` `pids.max`); no blind sleep or cooldown hides a leak. |
| **[Landing Principle 15 — Smallest functional change](./landing-principles.md#15-land-the-smallest-functional-change)** | Split into four independent slices (`s1`–`s4`) that each land and verify alone, plus optional `s5` behind [`OQ-PSB1`](#OQ-PSB1). |
| **[Authority, Not Approval — Owner-only boundary](../reference/authority-not-approval.md#what-owner-only-is-for)** & **[`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)** | Fixing buggy shim loops (`s1`), recording telemetry + alerting (`s2`), reaping a run's own descendants on exit (`s3`), and holding lanes with surviving processes (`s4`) alter no external container security policy and wait on no question. Changing `yolo-jail` host-container cgroup mounts and setting a hard per-run task ceiling that fails runs with `EAGAIN` (`s5`) is container/capacity policy routed to the owner in [`OQ-PSB1`](#OQ-PSB1). |

---

## 6. Build Slices

*Designer's sequencing decision (from an operator request); the owner may overturn this.* Executable task specifications, verification commands, and criteria live in the companion build plan [`docs/design/process-slot-bounds-and-run-reaping-plan.md`](./process-slot-bounds-and-run-reaping-plan.md). Tasks `s1`–`s3` and the initial + `lane-run-children-live` owned-process build of `s4` are on `main`; the `run-processes-live` owned-process refinement of `s4` (per the 2026-12-17 revision of [`D-PSB4`](#D-PSB4)) is pending build, and optional Task `s5` remains open behind [`OQ-PSB1`](#OQ-PSB1):

1. **Task `s1` (Built in `bdfdf5a6`, `ca3577fd`; `Waits on questions: none`, `After: none`):** Skips all lane shim directories in `shim_resolve` (`shim__lane_dir`), deduplicates shim `PATH` entries in `WireLaneShimEnv` and `lane-bash-env.sh`, enforces `go/whole-suite` on repository module clones under `$TILLR_SCRATCH_DIR` and `$TMPDIR`, updates `judge.go` scratch-clone guidance, and adds the nested two-shim regression tests (`c6`).
2. **Task `s2` (Built in `e68efe37`; `Waits on questions: none`, `After: none`):** Adds `drain.cgroup-pids` (`tools/tillr-drain/internal/procguard/cgroup_pids.go`, zero new `Loop` fields/mutexes, `TestArchitecture` green), registers `"drain.cgroup-pids"` in `tools/tillr/eventcontract/contract.json`, and ships `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` (`c7`, [`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1); delivery reclassified in `f8a45056`).
3. **Task `s3` (Built in `b99942f6`; `Waits on questions: none`, `After: none`):** Enables Linux `PR_SET_CHILD_SUBREAPER` in `tillr-run exec`, stamps write-once `TILLR_ROOT_*` and `TILLR_RUN_TMPDIR` lineage variables, and updates `endRunProcesses` to signal and `wait4`-reap the full subreaper descendant tree and root-marked processes via `tools/tillr/procgroup` (`c8`, runner half).
4. **Task `s4` (Initial build in `dc59194c`; `lane-run-children-live` owned-process match built in `5eb786ad`; `run-processes-live` owned-process match pending; `Waits on questions: none`, `After: s3`):** Holds and names `PPID = 1` and `cwd = /tmp` survivors in `SurvivingRunProcesses` (`run-processes-live`) and `RecheckLaneChildren` (`lane-run-children-live`) via `ScanRunSurvivors` with `RequireOwnedProcessMatch: true` (store-scoped `TILLR_RUN_ID`/`TILLR_ROOT_*`/`exec_id` env markers, bounded marked-ancestor lineage `ancestorRunIDs`, and owned `/proc/<pid>/cwd`, never `/proc/<pid>/cmdline` or `/proc/<pid>/exe` alone), dropping `ProcessInCheckout` as a prerequisite and reporting `ppid` (`c8`, hold half).
5. **Task `s5` (Remaining; `After: s2, s3`, waiting on [`OQ-PSB1`](#OQ-PSB1)):** If [`OQ-PSB1`](#OQ-PSB1) chooses Option A (or Option C), delegate a writable cgroup v2 subtree into `yolo-jail` and place each `tillr-run exec` in a per-run child cgroup with its own `pids.max` and `cgroup.kill` teardown.

---

## 7. Open Questions

1. 💬 **OQ-PSB1: Should `yolo-jail` delegate a writable cgroup v2 subtree so each `tillr-run exec` gets its own hard per-run `pids.max` cap (and/or partition supervisor headroom), or keep `/sys/fs/cgroup` read-only and rely on `s1`–`s4`?**

   Today `/sys/fs/cgroup` is mounted read-only inside `yolo-jail` with a single `pids.max = 32768` shared by `tillr-drain`, the gate, your operator session, and all lanes, and Linux ignores `RLIMIT_NPROC` for `uid = 0`. Tasks `s1`–`s4` fix the nested-shim fork loop, block scratch-clone whole-suite runs, alert at `50%` (`16,384` tasks), and reap or hold run survivors without changing `yolo-jail` mounts. However, without writable child cgroups, a single novel fork bomb inside one worker run can still consume all `32,768` slots in under two seconds before a 1-minute sample fires, killing `tillr-drain` and the operator session with it.

   - **A — Delegate a writable cgroup v2 subtree to `yolo-jail` and place each `tillr-run exec` into a per-run child cgroup (`pids.max = 4096`, `cgroup.kill = 1` on exit).** A runaway fork loop inside one lane hits `EAGAIN` at `4,096` tasks (~`2x` above a heavy 6-shard Go suite's ~`1,200`–`1,800` tasks) and fails *only that run*, leaving `tillr-drain`, the gate, other lanes, and the operator session untouched; writing `1` to `cgroup.kill` on run exit atomically kills every task in the run's cgroup in kernel space. Requires updating `yolo-jail`'s Podman cgroup mount/delegation flags on the host.
   - **B — Keep `/sys/fs/cgroup` read-only inside `yolo-jail` (no hard per-run task cap; rely on `s1`–`s4` and `drain-cgroup-pids-high`).** Zero changes to `yolo-jail` container flags or host cgroup delegation; `s1`–`s4` eliminate the measured causes from 2026-11-29 and alert at `16,384 / 32,768` tasks, accepting that an instantaneous sub-minute fork bomb in one run can still exhaust the shared container pool.
   - **C — Option A plus raise the outer container `pids.max` (for example to `65536`) or reserve `4,096` slots outside the `/lanes` cgroup subtree.** Pairs per-run `pids.max = 4096` caps with an aggregate `/lanes/pids.max = 28672` ceiling (or higher outer `pids.max`) so ten simultaneously maxed-out lanes still leave `>= 4,096` guaranteed task slots for `tillr-drain`, `tillr-gate`, and the operator session.

   <!-- vantage: question id=OQ-PSB1 leaning="C (or A if keeping outer pids.max = 32768) — delegating a writable /lanes/<run-id> cgroup subtree with per-run pids.max = 4096, aggregate /lanes/pids.max = 28672, and cgroup.kill = 1 makes it kernel-impossible for lane runs to starve tillr-drain or the operator session of process slots." -->

   _Leaning:_ **C** (or **A** with `/lanes/pids.max = 28672` inside the existing `32768` outer limit) — `s1`–`s4` stop every leak seen on 2026-11-29, and adding a delegated `/lanes` cgroup subtree turns container-wide death from any future worker fork bomb into an isolated single-run failure with atomic `cgroup.kill` cleanup. Choose **B** if you prefer keeping `/sys/fs/cgroup` strictly read-only inside `yolo-jail`.

   **Answer:**

   > _(empty — fill in when decided)_

2. <a id="OQ-EMS2"></a>💬 **OQ-EMS2: Should `EndLeaseReclaimed` reapers extract bounded partial transcript usage from disk alongside `Route` preservation, or stay store-only while preserving `Route`?**

   <!-- vantage: question id=OQ-EMS2 leaning="Option A — persist Route on claim and carry it through closeRun and drain reapers, backfill empty Route from a unique observed UsageDetails.Models entry, and extract bounded partial transcript usage on EndLeaseReclaimed and EndStreamSilence while keeping every unmeasured cost or token field nil (NULL, never 0)." -->

   Raised 2026-12-20 by [Land metadata limits, obstacle tool schemas, partial spend on reclaimed runs, and request split scope](./ending-metadata-and-partial-spend.md#3-clause-2--partial-usage-and-real-model-route-on-reclaimed-and-stream-silence-runs) (Flapboard TILLR-221). On `c2cf3983dd8e`, `type claim struct` in [`tools/tillr-run/run/lease.go`](../../tools/tillr-run/run/lease.go) omits `Route`, `closeRun` and `TimeOutLeaseReclaimedRun` ([`tools/tillr-run/run/run_table_writes.go`](../../tools/tillr-run/run/run_table_writes.go)) write `EndLeaseReclaimed` with no `Route` or `Usage`, and `DescribeSpend` ([`tools/tillr-run/run/spend.go`](../../tools/tillr-run/run/spend.go)) marks `Usage == nil` as `"unreported"`. [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (*Partial usage on reclaimed or timed-out runs*) records that partial usage on reclaimed runs is not covered and that unknown cost must remain distinct from zero:

   - **Option A (recommended). Preserve `Route` everywhere and extract bounded partial transcript usage on `EndLeaseReclaimed` and `EndStreamSilence`.** Add `Route` to `claim` (`claimLeaseWithExec`, `closeRun`, and drain reclaim writers in `stop.go`, `retries.go`, `orphan_reap.go`, `orphan.go`), backfill empty `Route` from a unique observed `UsageDetails.Models` entry without substituting backend names such as `pi-build`, and run bounded dialect extraction (`PiDialect`, `ClaudeDialect`, `NativeDialect`, `Details`) over existing run logs in filesystem-aware drain reclaim paths (plus truncated `EndStreamSilence` logs) while keeping every unmeasured cost or token field `nil` (`NULL`, never `0`).
   - **Option B. Preserve and backfill `Route` and verify `EndStreamSilence` extraction, but keep `EndLeaseReclaimed` store-only.** Record real `Route` on `EndLeaseReclaimed` without adding filesystem log reads to lease reapers, leaving `Usage: nil` and `SpendStatus = "unreported"` on reclaimed ends.

   _Leaning:_ Option A. Recovering bounded partial transcript usage and real model routes on lease-reclaimed and stream-silence runs stops multi-hour runs from disappearing from spend accounting while keeping unmeasured cost and token fields strictly `nil` (`NULL`, never synthetic `0`).

   **Answer:**

   > _(empty — fill in when decided)_

---

## Decision Ledger

Per [`decision-provenance-review.md` Section 6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), every row `D-PSB1` through `D-PSB4` below is **the designer's decision (from an operator request), not an owner ruling**, and the owner may overturn any of them. The companion watch rule decision [`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1) is recorded in [`docs/design/tillr-watch/cgroup-pids-high.md`](./tillr-watch/cgroup-pids-high.md), and [`OQ-PSB1`](#OQ-PSB1) will enter this ledger only when closed with the owner's dated words verbatim.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PSB1"></a>[`D-PSB1`](#D-PSB1) | **Designer's decision (from an operator request, amending `D-LS2` in [`tillr-lane-shims.md`](../reference/tillr-lane-shims.md#decision-ledger) backward-only); the owner may overturn this.** Teach `shim_resolve` (`tools/tillr-run/shims/lib/shim-lib.sh`) to skip `$TILLR_SHIM_BIN` and every directory holding `../lib/shim-lib.sh` and `../config.env` (`shim__lane_dir`), strip all lane shim `bin` directories before prepending the active shim in `WireLaneShimEnv` (`tools/tillr-run/run/lane_shims.go`) and `lane-bash-env.sh`, and match `go.mod` `module` paths in `shim__go_repo_module` (`tools/tillr-run/shims/lib/go.sh`) so repository clones under `$TILLR_SCRATCH_DIR` or `$TMPDIR` obey `go/whole-suite` while synthetic fixture modules stay exempt (updating `judge.go`'s clone note to match). **Rejected:** hardcoding `/usr/bin/<tool>`, hop-counter env vars, and banning `git clone` in `verify`. | 2026-11-29, designer, from an operator request | [Section 2](#2-stopping-shim-ping-pong-and-scratch-clone-whole-suite-bypasses-d-psb1) | Yes (`bdfdf5a6`, `ca3577fd`) |
| <a id="D-PSB2"></a>[`D-PSB2`](#D-PSB2) | **Designer's decision (from an operator request); the owner may overturn this.** Sample cgroup v2 `pids.current`, `pids.max`, `pids.peak`, and `pids.events` (`max`) on loop startup and every minute in `tools/tillr-drain/internal/procguard/cgroup_pids.go` (adding zero fields or mutexes to `struct Loop` by storing state on `ProcessCPUSnapshot`), and append `drain.cgroup-pids` with integer `utilization_pct` (`0..100+`) and `utilization_bps` (`0..10000+`) watched by `drain-cgroup-pids-high` ([`D-TW-CPH1`](./tillr-watch/cgroup-pids-high.md#D-TW-CPH1)). **Rejected:** `/proc` process-only counts against `RLIMIT_NPROC`, floating-point `utilization_pct`, and polling `/sys/fs/cgroup` inside `tillr-watch`. | 2026-11-29, designer, from an operator request | [Section 3](#3-recording-container-task-count-against-pidsmax-and-alerting-early-d-psb2) | Yes (`e68efe37`) |
| <a id="D-PSB3"></a>[`D-PSB3`](#D-PSB3) | **Designer's decision (from an operator request); the owner may overturn this.** Enable Linux `PR_SET_CHILD_SUBREAPER` in `tillr-run exec` before starting the adapter, stamp write-once `TILLR_ROOT_RUN_EXEC_ID`, `TILLR_ROOT_RUN_ID`, `TILLR_ROOT_LANE_ID`, `TILLR_ROOT_LOOP_STORE`, and `TILLR_RUN_TMPDIR` markers when absent (never overwritten by nested `tillr-run exec` or `drain.test` `init()`), and update `endRunProcesses` (`tools/tillr-run/run/children.go`) to terminate (via `tools/tillr/procgroup` and `pidfd_send_signal`) and `wait4`-reap the union of the worker PGID, the subreaper `PPID` descendant tree, and current/root marked processes after `cmd.Wait()` completes. **Rejected:** pattern-based kills (`pkill`/`pgrep`). | 2026-11-29, designer, from an operator request | [Section 4.1](#41-subreaper-teardown-and-immutable-root-run-lineage-in-tillr-run-exec-d-psb3) | Yes (`b99942f6`) |
| <a id="D-PSB4"></a>[`D-PSB4`](#D-PSB4) | **Designer's decision (from an operator request, revised backward-only on 2026-12-17 from an operator request and `5eb786ad`); not an owner ruling — the owner may overturn this.** Require owned-process attribution (`RequireOwnedProcessMatch: true`) in `ScanRunSurvivors` (`tools/tillr-drain/internal/procguard/`) for both `SurvivingRunProcesses` (`run-processes-live`) and `RecheckLaneChildren` (`lane-run-children-live`), matching live non-zombie same-UID processes (including `PPID == 1` and `cwd = /tmp`, excluding processes of live runs and unmarked self-children) only by store-scoped `TILLR_RUN_ID` / `TILLR_ROOT_*` / `exec_id` environment markers, bounded marked-ancestor lineage (`ancestorRunIDs`), or owned `/proc/<pid>/cwd` inside run scratch, `/tmp/tr-*`, or inactive lane directories — never `/proc/<pid>/cmdline` or `/proc/<pid>/exe` path strings alone — while removing `ProcessInCheckout` as a prerequisite in `RecheckLaneChildren` and reporting `ppid` alongside `pid` and command. **Rejected:** auto-killing survivors inside `tillr-drain`, restricting `lane-run-children-live` to `cwd` inside `<lane>/worktree`, attributing by `cmdline`/`exe` path strings alone (superseded from `dc59194c`), and matching only bare `TILLR_RUN_ID`. | 2026-11-29 (revised 2026-12-17), designer, from an operator request | [Section 4.2](#42-holding-and-naming-ppid-1-and-tmp-survivors-in-tillr-drain-d-psb4) | Partial (`dc59194c`; `lane-run-children-live` owned-process match in `5eb786ad`; `run-processes-live` owned-process match pending) |
