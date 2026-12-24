---
title: "Stop the live worker of an item that is resolved elsewhere, and release its berth"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-24
tags:
  - tillr
  - drain
  - lifecycle
  - design
summary: "Settles what the drain does with a live worker whose item moves to resolved-elsewhere: it stops the worker and releases its lane lease on the next pass, through the same endRuns path that already ends the worker of a closed item. The planner and endRuns each test only for the closed state today, so a resolved-elsewhere item never reaches that path."
depends-on:
  - ../reference/tillr-item-states.md
  - ./tillr-state-machines.md
  - ./tillr-queue-rescue.md
---

# Stop the live worker of an item that is resolved elsewhere, and release its berth

**Status:** 2026-12-24. Decided; not built. Verified by reading the source at `d5316c5a538a`; the code named in [Section 4](#4-build-scope-and-tests) was read again at `ef618626f258`. [`D-RLW1`](#D-RLW1) to [`D-RLW4`](#D-RLW4) are the designer's decisions from an operator-filed request. None is an owner ruling, and the owner may overturn any of them.

> **In short.** The drain already stops a live worker when its item is `closed`. It does not do so when the item is `resolved-elsewhere`, because two state tests recognize only `closed`. Make both tests recognize `resolved-elsewhere` as well, and the existing path stops the worker and releases its lease.

**Terms.** `resolved-elsewhere` is the stored item state meaning the intent was satisfied by another path ([item states](../reference/tillr-item-states.md)). A *live worker* is a run with a running process and no terminal record. A *berth* is the running-agent slot that run counts against; here it is freed by releasing the run's *lane lease*, the `lanes` row marked `leased` to that run. A *pass* is one planning cycle of the drain loop.

## 1. What happens today

The drain handles a live worker of a finished item in two steps:

1. **The planner marks the item.** `planItems` in [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go) sets `endLive` when `docintake.ClosedState` is true, or when a `landed` item was finished explicitly by an operator (`operatorFinishedLanding`). It then plans `ActionHold` with `ReasonItemAlreadyTerminal`.
2. **The pass ends the marked runs.** [`pass.go`](../../tools/tillr-drain/drain/pass.go) collects those items and calls `endRunsWithLocator` in [`stop.go`](../../tools/tillr-drain/drain/stop.go). That function rechecks each item with `itemClosedInStore`, a helper in [`terminal_item.go`](../../tools/tillr-drain/drain/terminal_item.go) that applies `ClosedState`, or with `operatorFinishedLanding`, and skips an item that meets neither.

`ClosedState` in [`definition.go`](../../tools/tillr-drain/internal/docintake/definition.go) is true only for `closed` or the state a charter names as its `Closed` role. A `resolved-elsewhere` item therefore fails both tests. Its live run is left alone and keeps its lease until the worker ends by itself.

The closed case was built in `0856a5cc` (2026-11-23) and is covered by `TestClosingItemMidRunInterruptsOnlyClosedItemRun` and `TestClosingWorkflowItemMidRunEndsLiveNodeBeforeRelease` in [`closed_item_live_run_test.go`](../../tools/tillr-drain/drain/closed_item_live_run_test.go).

The request also reports one incident from another project's store (2026-12-16). That store is not in this repository, so this document does not claim which path that run took. The gap above follows from the source alone.

## 2. Decision: stop the worker (`D-RLW1`)

When an item moves to `resolved-elsewhere`, the drain stops its live worker. It does not hold the worker under a named reason.

- **The two finished states should behave alike.** In both, nothing the worker produces will be landed: `terminalSettlement` in [`terminal_item.go`](../../tools/tillr-drain/drain/terminal_item.go) settles the run without a gate or a landing. Letting it finish spends quota and a berth on discarded work.
- **The drain already does this for one kind of item.** `settleResolvedFixerRuns` in [`fixer_settle.go`](../../tools/tillr-drain/drain/fixer_settle.go) signals the live workers of `resolved-elsewhere` trunk fixers and releases their lanes.
- **A hold has no use here.** A hold waits for something that will let the run continue. A finished item has no such event.
- **Stopping keeps the work.** `settleTerminalItem` calls `saveEndedItemWork` before it resets the lane, as it does for a closed item.

[`D7`](./tillr-state-machines.md#D7) does not forbid this. It keeps the read-only *reconciler* from killing live workers when it finds rows that disagree. Here the item's state is an explicit, recorded move, and the pass acts on it, not the reconciler.

## 3. Contract

### 3.1 One shared state test (`D-RLW2`)

Add one predicate beside `ClosedState`, for example `EndsLiveRun`, that is true for `ClosedState` or for `resolved-elsewhere`. Use it in both places from [Section 1](#1-what-happens-today): the `endLive` test in `planItems`, and the recheck in `endRunsWithLocator`. The recheck's state test is inside `itemClosedInStore`, which has no other caller, so change that helper and rename it to match. Changing only one has no effect, because each step filters independently. Leave the `operatorFinishedLanding` condition as it is.

**Do not widen `ClosedState` itself.** `BlockerSatisfied` in the same file treats a finished state that is not `ClosedState` as a delivered dependency. Widening `ClosedState` would make items that depend on a `resolved-elsewhere` item stay blocked.

### 3.2 Stop and release in one settlement (`D-RLW3`)

Reuse `endRunsWithLocator` unchanged in order and in safety checks. On the first pass that sees the item as `resolved-elsewhere`, that one call:

1. records the interruption (`drain.orphaned`) and the reason (`drain.run-ended-item-closed`);
2. sends `SIGTERM` to the run's processes, and waits up to two seconds for them to exit;
3. releases the run's lane leases with `run.ReleaseAllLanesForRun` and records `drain.lane-released`.

`main.go` in [`tools/tillr-run`](../../tools/tillr-run/main.go) turns that `SIGTERM` into a canceled context, using `signal.NotifyContext`, and passes the context to `run.Exec`.

"The same settlement" means this call. It does not mean the transaction in `tillr-item` that writes the item's state. `tillr-item` does not import `tillr-run` or `tillr-drain` ([module boundary](./tillr-queue-rescue.md#13-module-boundary-go-edges-invariant)), so it cannot stop a run or release a lease.

The event must state what happened. Keep the kind `drain.run-ended-item-closed`, so no new event is registered. For this case set `item_state` to `resolved-elsewhere`, `reason` to `item-resolved-elsewhere`, and say in `detail` that the item was resolved elsewhere. The payload for a `closed` item does not change.

### 3.3 What stays the same

- A run owned by another loop process domain, or one with no recorded owner that is not a live continuation, is still skipped and reported, with its lease kept. The existing exception for a foreign owner proved gone still applies.
- Runs of other items are not touched.
- A run that already has a terminal record and no live continuation is not signaled.
- `settleResolvedFixerRuns` keeps its own path.
- The handling of a `landed` item does not change.
- **A loop restart can still hide the worker.** `endRunsWithLocator` finds runs through `readPending`. When the loop's in-memory history is empty, that read uses the stored projection in [`projection.go`](../../tools/tillr-drain/internal/pendingprojection/projection.go), whose `terminalStates` list leaves out finished items. If the loop restarts after the item moves and before a pass stops the worker, the worker can be missed. The review of the first build attempt saw this for `resolved-elsewhere` on 2026-12-24, by dropping the cache in a scratch copy. From reading the code it expects the same for `closed`, but did not run that case. The gap predates this change and needs its own request; this build does not fix it.

## 4. Build scope and tests

### 4.1 The files to change (`D-RLW4`)

The work is delivered to this repository; no fork is involved. The build changes these six files:

| File | Change |
| --- | --- |
| `tools/tillr-drain/internal/docintake/definition.go` | Add the shared predicate. |
| `tools/tillr-drain/internal/docintake/docintake_test.go` | Test the predicate, and test 3 below. |
| `tools/tillr-drain/internal/planner/plan.go` | Use the predicate for `endLive` in `planItems`. |
| `tools/tillr-drain/drain/terminal_item.go` | Use the predicate in the recheck helper, `itemClosedInStore` today. |
| `tools/tillr-drain/drain/stop.go` | Call the renamed helper, and set the event's `reason` and `detail`. |
| `tools/tillr-drain/drain/resolved_elsewhere_live_run_test.go` | New file: tests 1 and 2 below. |

Each file has a mirror copy, which `just pack-sync tillr-drain` writes and `just pack-sync-test` checks. The mirror adds these six paths:

- `yolo-packs/tillr/files/local/share/tillr/tillr-drain/internal/docintake/definition.go`
- `yolo-packs/tillr/files/local/share/tillr/tillr-drain/internal/docintake/docintake_test.go`
- `yolo-packs/tillr/files/local/share/tillr/tillr-drain/internal/planner/plan.go`
- `yolo-packs/tillr/files/local/share/tillr/tillr-drain/drain/terminal_item.go`
- `yolo-packs/tillr/files/local/share/tillr/tillr-drain/drain/stop.go`
- `yolo-packs/tillr/files/local/share/tillr/tillr-drain/drain/resolved_elsewhere_live_run_test.go`

These twelve paths are the whole write set. Many other files mention `resolved-elsewhere`, but the two state tests in [Section 1](#1-what-happens-today) are the ones that keep this path from stopping the worker, so a search for the word does not widen the list.

### 4.2 Tests

Add these tests in the same commit, and see the first two fail before the fix:

1. **Ordinary run.** With two items running, move one to `resolved-elsewhere` with a resolves-via pointer. After one pass its worker process has exited, its lane is no longer leased to that run, and the event carries the values in [Section 3.2](#32-stop-and-release-in-one-settlement-d-rlw3). The other item's run and lease are unchanged.
2. **Workflow run.** Do the same with a live workflow node, and assert every step. While the node is live, the planner answers `ActionHold` with `ReasonItemAlreadyTerminal`. One pass then stops the worker, releases the lane and records the event with the same values. After the node ends, a later pass settles the work and lands nothing. Checking only the planner's answer is not enough.
3. **Dependents.** `BlockerSatisfied` still returns true for `resolved-elsewhere`, and `ClosedState` still returns false for it.

**Set up the workflow test like a loop that is already running.** `plannedFixture` starts a new loop, and two startup effects keep the stop step from being tested. Between claiming the node and moving the item:

- Set `l.staleRunsRepaired = true`. Otherwise `repairStaleRunRecords`, which runs once per store, releases the lane before the stop step runs.
- Call `mustPlan(t, l)` once, so that the loop has the run in its in-memory history. Otherwise the restart gap in [Section 3.3](#33-what-stays-the-same) hides the run.

The review of the first build attempt ran the full stop, release and settle test with these two lines on 2026-12-24, in a scratch copy with the fix applied. It passed for `resolved-elsewhere` and for `closed`.

**Leave the existing closed-item tests unedited.** The same review found that `TestClosingWorkflowItemMidRunEndsLiveNodeBeforeRelease` already fails without this change, because it lacks that setup. That failure is not evidence against this build, and repairing the test is separate work. The closed-item tests that pass without this change must still pass with it.

## Decision Ledger

All rows are the designer's decisions from an operator-filed request. The owner may overturn any of them.

| ID | Decision | Date | Built |
| --- | --- | --- | --- |
| <a id="D-RLW1"></a>`D-RLW1` | **Designer's decision; the owner may overturn it.** Stop the live worker when its item moves to `resolved-elsewhere`, as for `closed`. **Rejected:** holding the worker under a named reason, since no event would release the hold; letting it finish, since its result is never landed. | 2026-12-24 | No |
| <a id="D-RLW2"></a>`D-RLW2` | **Designer's decision; the owner may overturn it.** Use one shared predicate in `planItems` and `endRunsWithLocator`. **Rejected:** widening `ClosedState`, which would leave dependents of a `resolved-elsewhere` item blocked. | 2026-12-24 | No |
| <a id="D-RLW3"></a>`D-RLW3` | **Designer's decision; the owner may overturn it.** Release the lease in the same `endRunsWithLocator` call that stops the worker, and reuse `drain.run-ended-item-closed` with values naming `resolved-elsewhere`. **Rejected:** releasing it in the `tillr-item` state write, which the module boundary rules out; a new event kind. | 2026-12-24 | No |
| <a id="D-RLW4"></a>`D-RLW4` | **Designer's decision; the owner may overturn it.** The write set is the twelve paths in [Section 4.1](#41-the-files-to-change-d-rlw4), and the workflow test asserts the stop and the release, not only the plan. **Rejected:** fixing the restart gap or the failing closed-item test here, since both exist without this change and can land without it. | 2026-12-24 | No |
