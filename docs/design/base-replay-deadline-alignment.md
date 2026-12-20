---
title: "Trunk base-replay deadlines, stall supervision, and trunk-replay-unknown alarms"
status: accepted
stage: DECIDED
stage-since: 2026-12-20
updated: 2026-12-20
tags:
  - tillr
  - drain
  - base-replay
  - gate
  - timeouts
  - design
summary: "Settles trunk base-replay timing within standing owner rulings R-GTC4/D-GR15, D-GR17, R-GTC1, fallback inventory row D17, and D-FD1: the drain stops imposing its own 30-minute wall-clock deadline on a base-replay flight (D-BRD1), supervises the child processes its scoped replay paths start for stalls instead (D-BRD2), keeps a live base_replay_inflight lease while its owner process is alive (D-BRD3), and keeps alarms.TrunkReplayUnknown with no retry when a replay cannot judge (D-BRD4). Wall-clock limits inside tillr-gate and go-affected belong to the gate and are left to a separate follow-up."
depends-on:
  - ./tillr-fallback-inventory.md
  - ./tillr-failure-diagnosis.md
  - ../reference/gate-test-capacity.md
  - ../reference/gate/owner-rulings.md
  - ./base-replay-memo-and-candidate-fast-fail.md
vantage:
  status-chip: true
---

# Trunk base-replay deadlines, stall supervision, and `trunk-replay-unknown` alarms

**Status:** Decided (2026-12-20). Verified against `9848fa39ed12`. The four decisions in the [Decision Ledger](#decision-ledger) ([`D-BRD1`](#D-BRD1) to [`D-BRD4`](#D-BRD4)) are **designer's decisions** made from a filed operator request; the owner may overturn any of them. None of the build work below is built on `9848fa39ed12`. Standing owner rulings decide the policy, so no question is left for the owner ([Section 2](#2-why-standing-rulings-decide-the-policy)).

> **In short.** The message *"trunk replay could not judge: context deadline exceeded"* comes from a deadline the drain itself puts on a base-replay flight: `(*Loop).runReplayFlight` wraps the flight in a 30-minute `context.WithTimeout`, and that clock starts before the replay even gets a gate permit. Owner ruling [`D-GR15`](../reference/gate/owner-rulings.md#D-GR15) says exceeding a budget is never by itself "could not judge", and only a stall seen by the watchdog ends a check early. So the drain drops its own wall-clock deadline, supervises the child processes it starts for stalls, stops handing a live replay's lease to another process after 30 minutes, and keeps the `trunk-replay-unknown` alarm (no retry) for a replay that really cannot judge.

**Why it matters.** On a busy host, a base replay that is queued or still making progress is cut off by the drain's 30-minute clock, `(*Loop).trunkAlreadyRed` cannot tell whether a failing check was already red on the base, and the candidate is refused with an alarm even though nothing stalled.

**The shape.** [Section 1](#1-diagnosis-on-head) shows where the deadline comes from. [Section 2](#2-why-standing-rulings-decide-the-policy) shows why the rulings decide the policy with no owner question. [Section 3](#3-settled-contract) is the build contract. [Section 4](#4-outside-this-designs-reach-wall-clock-limits-inside-the-gate) names the gate's own wall-clock limits, which this design leaves alone. [Section 5](#5-verification) lists the tests.

**Cost.** Changes in `tools/tillr-drain/drain/base_replay_events.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/internal/gatespans/replay_go_affected.go` (plus any stall-supervised child-group helper added beside `RunCheckGroupStarted` in `tools/tillr-drain/heavyrun/errors.go` or in `tools/tillr-drain/internal/gatespans/`), and `tools/tillr-drain/internal/basereplaymemo/lease.go`, a new stall-rule package in the shared module under `tools/tillr/`, a behavior-preserving move of the stall rule out of `tools/tillr-gate/watchdog.go` and its platform sampler files (`cpu_linux.go`, `cpu_darwin.go`, `cpu_other.go`), `just pack-sync` for `yolo-packs/tillr/`, and targeted unit tests. No `tillr-gate` behavior changes.

**Reads with:** [Gate test capacity](../reference/gate-test-capacity.md) ([`R-GTC1`](../reference/gate-test-capacity.md#R-GTC1), [`R-GTC4`](../reference/gate-test-capacity.md#R-GTC4)), [Gate owner rulings](../reference/gate/owner-rulings.md) ([`D-GR15`](../reference/gate/owner-rulings.md#D-GR15), [`D-GR17`](../reference/gate/owner-rulings.md#D-GR17)), [The gate reference](../reference/gate.md#budgets-and-the-stall-watchdog), [Base-replay memo and fast-fail](./base-replay-memo-and-candidate-fast-fail.md#D-BRF3), [Fallback inventory](./tillr-fallback-inventory.md#3-the-inventory) (rows `D7` and `D17`), and [Failure diagnosis](./tillr-failure-diagnosis.md#D-FD1).

---

## 1. Diagnosis on `HEAD`

Read on `9848fa39ed12` on 2026-12-20. Commit `79603af5` fixed only the retired or undeclared check id case and did not touch `(*Loop).runReplayFlight` or `DefaultBaseReplayTimeout`.

**Evidence scope.** The request cites Check-In #17 (`ALARM trunk-replay-unknown` with `'trunk replay could not judge: context deadline exceeded'`). The tree holds no queue wait, run time, or replay path for that one incident, so this section does not claim a measured cause for it. It names the code that produces that exact message.

1. **The drain puts its own 30-minute deadline on every base-replay flight.**
   - In [`base_replay_events.go`](../../tools/tillr-drain/drain/base_replay_events.go), `(*Loop).runReplayFlight` creates the flight context with `context.WithTimeout(context.WithoutCancel(ctx), l.baseReplayTimeout())`. `(*Loop).baseReplayTimeout` returns `LoopConfig.BaseReplayTimeout` when positive ([`loop.go`](../../tools/tillr-drain/drain/loop.go)) and otherwise `DefaultBaseReplayTimeout = 30 * time.Minute` (added in `f09056f0`).
   - The flight goroutine then calls `(*Loop).acquireReplaySlot(flightCtx, candidate)`, which waits on the shared gate semaphore ([`semaphore.go`](../../tools/tillr-drain/internal/gateland/semaphore.go)). Time spent queued behind other gates is charged to the same 30 minutes before `replay.Replay` starts.
   - When the flight context expires during the semaphore wait, `(*Loop).acquireReplaySlot` returns `context.DeadlineExceeded` and the flight records an unknown outcome with that error. When it expires after the permit, `replay.Replay` is running on an expired context, and the flight records whatever outcome and error `replay.Replay` returns. Either way every waiting caller receives the stored error.

2. **The same 30 minutes decides when a live replay's lease may be taken over.** `(*Loop).runCheckReplay` passes `l.baseReplayTimeout()` as the `stale` argument of `basereplaymemo.Acquire` ([`lease.go`](../../tools/tillr-drain/internal/basereplaymemo/lease.go)), which keeps an existing `base_replay_inflight` row only while `PIDAlive(ownerPID) && now.Sub(startedAt) < stale`. A replay still running after 30 minutes can be started again by another lane or process.

3. **How the error becomes the alarm.** `(*Loop).judgeTrunkChecks` returns the replay error. In [`trunk.go`](../../tools/tillr-drain/drain/trunk.go), `(*Loop).trunkAlreadyRed` first propagates `ctx.Err() != nil`, `errRestartPending`, and `cleanupLost(err)` without alarming; for any other replay error it records `alarms.TrunkReplayUnknown` ([`trunk_proof.go`](../../tools/tillr-drain/alarms/trunk_proof.go)) with `"trunk replay could not judge: "` followed by the cause, and refuses acquittal.

4. **What supervises the replay's child processes today.** A full named replay goes through `tillr-loop replay`, which runs `tillr-gate checks --heavy-tree ... --only <check>` for a heavy check or `tillr-gate tree-check --only <check>` otherwise ([`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go)); `tree-check` in turn runs `tillr-gate checks --fast-tree` ([`tree_check.go`](../../tools/tillr-gate/tree_check.go)). `tillr-gate` runs each check through `runCheckWithOptions` in [`run.go`](../../tools/tillr-gate/run.go), which waits on it with `watchCommand` in [`watchdog.go`](../../tools/tillr-gate/watchdog.go), whose stall rule is `watchdogState.observe` in the same file. One sample is taken every `WatchdogSampleInterval = 1000 * time.Millisecond`. The first complete sample is the baseline. A later sample counts as progress when output bytes grew, when `CPUChanged` is set (the read-only process samples saw a runtime or membership change), or when unrounded CPU time grew; any other sample adds one to the silence count, and `WatchdogSilentSamples = 60` silent samples in a row end the process group as stalled. A sampling error is not silence: it marks detection unavailable for that run, is written to the log at once, and no stall kill follows for that run. The scoped replay paths in [`replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go), `ReplayGoCheck` and `RunNamedGoTestsInReplay`, start `go run ... go-affected`, `python3 tools/gate/go_affected.py`, or `go test -json -count=1 -run ...` through `RunCheckGroupStarted` (aliased from [`errors.go`](../../tools/tillr-drain/heavyrun/errors.go) in [`heavy_aliases.go`](../../tools/tillr-drain/internal/gatespans/heavy_aliases.go)) with no stall watchdog of the drain's own; the drain's 30-minute flight deadline is the only bound the drain puts on them. At each of those three launch sites, once the caller's context is still live and `cmd.ProcessState` is set, the code drops the error `RunCheckGroupStarted` returned and judges by exit code alone: `ReplayGoCheck` classifies the exit code with `drainmodel.ClassifyCheck` and returns a nil error on every branch, and `RunNamedGoTestsInReplay` counts any non-zero exit code as red.

---

## 2. Why standing rulings decide the policy

The request asks to *"either give the replay a deadline that fits the gate or route a deadline miss to a retry instead of an alarm."* The standing owner rulings settle which branch is allowed, so no owner question is needed:

- [`D-GR15`](../reference/gate/owner-rulings.md#D-GR15) / [`R-GTC4`](../reference/gate-test-capacity.md#R-GTC4) (owner, 2026-11-17): *"target budgets, watch for stalls, but don't let 'load is high' cause failures that would otherwise finish just fine."* The `D-GR15` row adds that exceeding a budget *"is never by itself a failure, a fault or "could not judge"; only a stall seen by the watchdog ends a check early."* The drain's 30-minute flight deadline produces exactly a "could not judge" from elapsed time. The drain-side rule that fits that standing ruling is therefore no drain wall-clock cut-off, and a stall watchdog on the child processes the drain starts.
- [`D-GR17`](../reference/gate/owner-rulings.md#D-GR17) (owner, 2026-11-19 and 2026-11-20): *"do not add a timeout, a retry or a longer wait as the fix"*. This rules out raising the 30 minutes to a longer number, and rules out a retry.
- [`R-GTC1`](../reference/gate-test-capacity.md#R-GTC1) (owner, 2026-11-20): *"If something fails, you fix it. If it fails loudly, you fix it. You don't hide it with a fallback."* With fallback inventory row `D17`, which keeps `alarms.TrunkReplayUnknown` for a base replay that cannot judge, and [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1), this rules out the retry branch. Retry on a stall (row `D7`) stays with the owner in [`OQ-PR19`](../tillr/decision-provenance-review.md#OQ-PR19) and is not touched here.

The rulings agree with each other, so the open-question gate leaves nothing for the owner.

---

## 3. Settled contract

1. **The drain adds no wall-clock deadline to a base-replay flight ([`D-BRD1`](#D-BRD1)).**
   - Remove `DefaultBaseReplayTimeout`, `(*Loop).baseReplayTimeout`, and `LoopConfig.BaseReplayTimeout`.
   - Create the flight context in `(*Loop).runReplayFlight` with `context.WithCancel(context.WithoutCancel(ctx))`. Neither the semaphore wait nor `replay.Replay` runs under a drain timer. When the last waiting caller leaves or the drain shuts down, `flightCancel()` still ends a queued wait or a running replay.

2. **The drain supervises the child processes it starts for scoped replays ([`D-BRD2`](#D-BRD2)).**
   - Every process group that `ReplayGoCheck` and `RunNamedGoTestsInReplay` start runs under the gate's own stall rule, exactly as described in [Section 1](#1-diagnosis-on-head), item 4: the same three progress signals, the same baseline, the same 60-sample threshold and cadence, and the same handling of a sampling error (detection unavailable, written to the replay's captured output at once, no stall kill for that run). Process-group isolation (`Setpgid: true`), the `onStart(pid)` / `onEnd()` replay-metadata hooks, and `EndProcessGroup` teardown on exit are preserved. A stall-supervised helper used at those three scoped-replay launch sites (leaving `heavyrun.RunCheckGroupStarted`'s existing signature intact for unrelated callers) ends a stalled group and returns a named stall error that names the command.
   - The stall error reaches the judge. At each of the three launch sites, the build checks for the stall error right after the existing `ctx.Err()` check and before reading `cmd.ProcessState`, and returns it as the error: `ReplayGoCheck` returns `handled = true`, `known = false` with the stall error, and `RunNamedGoTestsInReplay` returns `red = false` with the stall error, which `ReplayGoCheck` already forwards. A stalled group is therefore never classified by its exit code, so it can be neither a red verdict nor an unknown verdict with a nil error. `ProcessSteps.Replay` (via `replayOnce`) already returns an unknown outcome with any non-nil error from `replayGoCheck`, and that error reaches `(*Loop).trunkAlreadyRed` ([`D-BRD4`](#D-BRD4)).
   - The rule has one definition. The build moves `watchSample`, `watchdogState` with its `observe` method, `WatchdogSampleInterval`, `WatchdogSilentSamples`, and the platform samplers that `startAccountedCommand` returns (`cpu_linux.go`, `cpu_darwin.go`, `cpu_other.go`) out of `package main` in `tools/tillr-gate/` into a package of the shared `github.com/mschulkind-oss/tillr` module under [`tools/tillr/`](../../tools/tillr/), which both `tools/tillr-gate` and `tools/tillr-drain` already require. `tillr-gate` then calls the moved code with no change in behavior; its existing `watchdog_test.go` cases keep passing. The drain uses the default detector (`process-accounting`), as `tillr-gate` does when `TILLR_GATE_STALL_DETECTOR` is unset.
   - The drain's stall watchdog imposes no elapsed-time cut-off of its own: as long as a supervised child group keeps making progress, the drain does not kill it, however long the host takes. Any wall-clock limit built into the child program itself (such as `go-affected`'s `DefaultInvocationWallTimeout` or a `tillr-gate` check's `timeout_ms`) remains governed by that child ([Section 4](#4-outside-this-designs-reach-wall-clock-limits-inside-the-gate)).
   - Full named replays already reach `watchCommand` through `tillr-gate checks` ([Section 1](#1-diagnosis-on-head), item 4) and need no change here.

3. **A live owner keeps its `base_replay_inflight` lease ([`D-BRD3`](#D-BRD3)).**
   - In `basereplaymemo.Acquire`, a `stale` of zero or less means the existing row is kept while `PIDAlive(ownerPID)` is true and taken over as soon as the owner is dead. A positive `stale` keeps today's age cut-off for any direct caller that passes one.
   - `(*Loop).runCheckReplay` passes `0`. This supersedes the 30-minute takeover clause of [`D-BRF3`](./base-replay-memo-and-candidate-fast-fail.md#D-BRF3), which is amended in the same commit.

4. **A replay that cannot judge still raises the alarm, with no retry ([`D-BRD4`](#D-BRD4)).** `(*Loop).trunkAlreadyRed` keeps its existing error handling unchanged: it continues propagating caller context cancellation (`ctx.Err() != nil`), `errRestartPending`, and `cleanupLost(err)` without alarming, and for any other replay error from `(*Loop).judgeTrunkChecks` — including a stall error that [`D-BRD2`](#D-BRD2) carries up from a scoped replay — it keeps recording `alarms.TrunkReplayUnknown` and refusing acquittal, with no retry.

---

## 4. Outside this design's reach: wall-clock limits inside the gate

Two commands a replay runs carry wall-clock limits of their own. They belong to the gate, are not specific to base replays, and changing them is not something the request's words ask for, so this design leaves them as they are:

- `runCheckWithOptions` in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) (since `b490d3f9`) sets `sources.Timeout` from a check's `timeout_ms` only when `check.TimeoutMS` is positive and `sources.Timeout` is not already positive. `watchCommand` starts a wall-clock timer only when `sources.Timeout` is positive, and ends the process group when that time passes; the check is reported with the cause `"timed out after <ms> ms (timeout_ms=<ms>)"`. A check that declares no `timeout_ms`, run with no other timeout, has no such timer. [The gate reference](../reference/gate.md#a-check-is-one-declaration-file) still says `timeout_ms` *"stops nothing"*.
- Where the `go-affected` runner calls `RunGuardedCommandBounded`, it starts from `DefaultGuardOptions`, whose `WallTimeout` is `DefaultInvocationWallTimeout = 30 * time.Minute` from [`guard_bounds.go`](../../tools/tillr-gate/goaffected/guard_bounds.go) unless a positive `InvocationWallTimeout` option replaces it, and `RunGuardedCommandBounded` ends an invocation that runs past a positive `WallTimeout`. Scoped replays compile `go-affected` from the replayed revision, so that revision's limit applies.

Neither limit produces the flight's `context.DeadlineExceeded`, and this design does not change how a replay judges either outcome. Both conflict with [`D-GR15`](../reference/gate/owner-rulings.md#D-GR15) and the gate reference. Reconciling them is a separate follow-up for the gate (to be filed as its own request), not part of this design.

---

## 5. Verification

The build commit carries these targeted tests:

- `tools/tillr-drain/drain`:
  - replace `TestRunReplayTimeoutEmitsEndedAndDecrementsActiveReplays` and `TestRunReplayTimeoutKillsProcessGroupAndCleansWorktree` in `base_replay_events_internal_test.go` with tests verifying that a flight whose semaphore wait or replay runs with no drain timer is not cancelled by a timer, and that when every caller cancels, a queued or running flight emits `drain.base-replay-ended`, decrements `active_replays` to `0`, kills the child process group, and cleans up the replay worktree;
  - `(*Loop).runCheckReplay` passes `stale == 0` to `basereplaymemo.Acquire`;
  - an ordinary replay error (including a `D-BRD2` stall error, with a live caller context and neither `errRestartPending` nor `cleanupLost(err)`) records `alarms.TrunkReplayUnknown` once, with no retry, while `(*Loop).trunkAlreadyRed` continues propagating `ctx.Err() != nil`, `errRestartPending`, and `cleanupLost(err)` without alarming.
- `tools/tillr-drain/internal/basereplaymemo`: with `stale <= 0`, `Acquire` keeps a lease whose owner PID is alive even when `started_at` is old, and takes it over when the PID is dead; with `stale > 0` the age cut-off still applies.
- `tools/tillr-drain/internal/gatespans` (or `tools/tillr-drain/heavyrun`): a silent child started by each of the three scoped launch sites is ended by the stall rule, and `ReplayGoCheck` returns the stall error with `known = false` (never `red = true`, never a nil error); a synthetic child that keeps writing output past the silence window is not ended by the drain's stall watchdog and runs to completion; a sampling error leaves the child running and writes the unavailable-detection message to the replay's captured output.
- `tools/tillr-gate`: the existing watchdog tests, including `TestProcessMembershipProgressBelowTotal` (runtime or membership change below the CPU high-water mark counts as progress), pass unchanged against the moved stall rule.

---

## Decision Ledger

All rows are **designer's decisions** made from a filed operator request within standing owner rulings [`R-GTC4`](../reference/gate-test-capacity.md#R-GTC4) / [`D-GR15`](../reference/gate/owner-rulings.md#D-GR15), [`D-GR17`](../reference/gate/owner-rulings.md#D-GR17), [`R-GTC1`](../reference/gate-test-capacity.md#R-GTC1), fallback inventory row `D17`, and [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1); the owner may overturn any of them.

| ID | Decision and rejected alternatives | Settled | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-BRD1"></a>`D-BRD1` | **Designer's decision (from a filed operator request; the owner may overturn it).** Remove `DefaultBaseReplayTimeout`, `(*Loop).baseReplayTimeout`, and `LoopConfig.BaseReplayTimeout`, and create the base-replay flight context with `context.WithCancel(context.WithoutCancel(ctx))`, so neither the semaphore wait nor the replay runs under a drain timer (superseding the flight-timeout clause of [`D-BRF3`](./base-replay-memo-and-candidate-fast-fail.md#D-BRF3)). **Rejected:** starting the timer after the permit (still ends progressing work on elapsed time, against `D-GR15`); a longer or declaration-derived deadline (a longer wait as the fix, against `D-GR17`); an optional positive timeout setting (the same kill, made configurable). | 2026-12-20, designer | [Section 3](#3-settled-contract) | Unbuilt |
| <a id="D-BRD2"></a>`D-BRD2` | **Designer's decision (from a filed operator request; the owner may overturn it).** Supervise every process group that `ReplayGoCheck` and `RunNamedGoTestsInReplay` start with the gate's own stall rule (`watchdogState.observe`: output growth, `CPUChanged`, or CPU-time growth is progress; 60 silent samples end the group with a stall error; a sampling error marks detection unavailable instead of counting as silence), with no drain-side wall-clock cut-off on a progressing group, and return that stall error from each launch site before the exit code is classified, so it reaches `(*Loop).trunkAlreadyRed` as a replay error. The rule keeps one definition: the build moves it, its constants, and its platform samplers from `tools/tillr-gate` into a package of the shared `github.com/mschulkind-oss/tillr` module, unchanged in behavior, and both binaries call it. Wall-clock limits inside `tillr-gate` and `go-affected` are left to a gate follow-up ([Section 4](#4-outside-this-designs-reach-wall-clock-limits-inside-the-gate)). **Rejected:** leaving scoped replay children with no bound once the flight deadline is gone (a wedged child would hold its flight until every caller leaves); a second copy of the stall rule in the drain (two definitions drift; a narrower copy could end a group the gate still counts as progressing); changing `tillr-gate` or `go-affected` timers in this design (outside the request's words and not specific to base replays); classifying a stalled group by its exit code (a killed `go test` group would read as red, and a killed `go-affected` group as unknown with no error). | 2026-12-20, designer | [Section 3](#3-settled-contract) | Unbuilt |
| <a id="D-BRD3"></a>`D-BRD3` | **Designer's decision (from a filed operator request; the owner may overturn it).** In `basereplaymemo.Acquire`, a `stale` of zero or less keeps a `base_replay_inflight` row while `PIDAlive(ownerPID)` and takes it over once the owner is dead; `(*Loop).runCheckReplay` passes `0`, superseding the 30-minute takeover clause of [`D-BRF3`](./base-replay-memo-and-candidate-fast-fail.md#D-BRF3). **Rejected:** keeping a 30-minute cut-off for live owners (starts a second copy of a replay that is still progressing, adding load on the busy host that caused the delay). | 2026-12-20, designer | [Section 3](#3-settled-contract) | Unbuilt |
| <a id="D-BRD4"></a>`D-BRD4` | **Designer's decision (from a filed operator request; the owner may overturn it).** Preserve `(*Loop).trunkAlreadyRed`'s existing error branch unchanged: keep propagating `ctx.Err() != nil`, `errRestartPending`, and `cleanupLost(err)` without alarming, and keep recording `alarms.TrunkReplayUnknown` and refusing acquittal (with no retry) for any other replay error from `(*Loop).judgeTrunkChecks`, including a [`D-BRD2`](#D-BRD2) stall error. **Rejected:** routing a deadline miss or stall to a retry instead of the alarm (against `R-GTC1`, `D-GR17`, row `D17`, and `D-FD1`). | 2026-12-20, designer | [Section 3](#3-settled-contract) | Unbuilt |
