---
title: "Clear a lane-run-children-live refusal alert when the next node after the run that left the processes starts on that lane"
author: "Agent"
date: 2026-12-18
status: accepted
stage: DECIDED
stage-since: 2026-12-18
tags: [tillr, watch, drain, lanes, alert, design]
summary: "Amend D-TW49 backward-only. drain.lane-refused gains ended_run_id, the run whose processes held the lane. When a claim first allocates a lane to a new run (on the ordinary hand-off, the drain's pre-dispatch claim), tillr-run records predecessor_run_id on that run.allocate. It does so only if the lane's previous allocation was a run of the same item, workflow and attempt, at a different node, whose terminal row says it exited 0 with end cause normal-exit or settled-idle. tillr-run then records run.worker-started once the worker process has launched, copying the run's own allocation's predecessor_run_id as ended_run_id, even when the exec claim only refreshes the drain's claim. A new rule, drain-lane-children-live, groups by lane_id and ended_run_id, and clears on drain.lane-restored or a matching start."
next: "Build the single follow-up slice in Section 3 across tools/tillr-drain, tools/tillr-run/run, tools/tillr-watch/rules, just pack-sync and their tests; the owner may review D-TW-LCL1."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW17
  - ../tillr-watch.md#D-TW22
  - ../tillr-watch.md#D-TW48
  - ../tillr-watch.md#D-TW49
  - ../tillr-watch.md#D-TW50
  - ../tillr-watch.md#D-TW89
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#D-TW-DR1
related:
  - ./heavy-fault-green-proof-clear.md
  - ./ended-run-scratch-process.md
vantage:
  status-chip: true
---

# Clear a `lane-run-children-live` refusal alert when the next node after the run that left the processes starts on that lane

**Status:** 2026-12-18, read against `8ca005ee5600`. [`D-TW-LCL1`](#D-TW-LCL1) is not built yet:
[`drain-lane-refused.toml`](../../../tools/tillr-watch/rules/drain-lane-refused.toml) clears only
on `drain.lane-restored`, `LaneRefusal` in
[`lanepool/lane_rotation.go`](../../../tools/tillr-drain/internal/lanepool/lane_rotation.go) has no
`ended_run_id` field, the `claim` payload of `run.allocate` in
[`lease.go`](../../../tools/tillr-run/run/lease.go) has no `predecessor_run_id` field, and
`tillr-run` records no event once a worker process has launched. Under owner ruling
[`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), this record lives in its own file and edits zero
lines of [`../tillr-watch.md`](../tillr-watch.md). It amends [`D-TW49`](../tillr-watch.md#D-TW49)
backward-only.

> **In short.** A workflow node can exit cleanly a few seconds before the next node on the same lane
> starts. In that gap the drain can refuse the lane as `lane-run-children-live`, and the
> `drain-lane-refused` alert stays open after the next node is running. That one reason moves to its
> own rule, keyed by lane and by the run that left the processes. It clears only when the store
> records that the run which took the lane straight after that exact run has launched its worker
> process, and that the new run is a different node of the same item and attempt. A retry of the
> same node, another item's run or a run after an unclean exit does not clear it.

**Needs your ruling:** None. [`D-TW-LCL1`](#D-TW-LCL1) answers an operator request filed on
2026-12-18. It is the designer's decision, not an owner ruling, and the owner may overturn it. It
leaves owner ruling [`D-TW48`](../tillr-watch.md#D-TW48) unchanged: no lane is swept, and every
other refusal reason keeps its alert until the drain restores the lane.

## 1. What holds today

- `drain-lane-refused` groups by `["lane_id", "reason"]`, has no window and clears only on
  `drain.lane-restored`. Under [`D-TW50`](../tillr-watch.md#D-TW50), a restore that carries only
  `lane_id` clears every reason on that lane.
- **How a partial subject clears.** For a list-valued `group_by`, `observeCompositeRecord` in
  [`pattern.go`](../../../tools/tillr/watch/pattern.go) handles an event that carries only the
  leading names. It evaluates `clear_when` once, and if it holds, clears every subject with that
  prefix. So any clearing arm that can match an event without the second name clears the whole
  lane. Only `drain.lane-restored` may do that.
- The drain records `drain.lane-restored` from `restoreLane` in
  [`drain/lane_rotation.go`](../../../tools/tillr-drain/drain/lane_rotation.go). On 2026-12-18, at
  `8ca005ee5600`, `rg -n "restoreLane\(|RestoreLane\(|RestoreLane:" tools/tillr-drain --type go -g
  '!*_test.go'` found these callers and no others:
  - `stageDispatches` in [`loop.go`](../../../tools/tillr-drain/drain/loop.go), after a successful
    staging;
  - `recheckLanes` in `lane_rotation.go`, for each lane in `cleanLanes`. That includes a lane whose
    uncommitted work has become clean, and a lane whose untracked save is no longer over its bound;
  - `reclaimEndedItemLanes` (twice) and `collectEndedItemDir` in
    [`ended_item_lane.go`](../../../tools/tillr-drain/drain/ended_item_lane.go), for a lane held for
    `lane-holds-uncommitted-work`;
  - `RecheckLaneChildrenWithProcRoot` in
    [`lane_children.go`](../../../tools/tillr-drain/internal/procguard/lane_children.go), through the
    `RestoreLane` hook that `recheckLaneChildren` in
    [`procguard_bridge.go`](../../../tools/tillr-drain/drain/procguard_bridge.go) sets to
    `restoreLane`, once no marked process remains on a held lane.

  Each restore carries only `lane_id`, so any of them clears every reason on the lane. In the
  operator's report none of them cleared the episode after the next node started. Reading the code
  does not show why. The follow-up's reproduction may show it, but this decision does not depend on
  it.
- **The ended run is known when the drain refuses.** `RecheckLaneChildrenWithProcRoot` picks the
  matched run with the latest end (`bestRun`) and passes it to `ResolveRunLeftBy`.
  `drain.lane-refused` keeps only the display text, `left_by`, made by `FormatLeftBy`. A rule cannot
  group on part of that text.
- **`run.allocate` does not show a clean start.** `claimLaneWithExec` in `exec.go` appends
  `run.allocate` in the claim transaction (`claimLeaseWithExec` in
  [`lease.go`](../../../tools/tillr-run/run/lease.go)). That happens before pre-launch setup and
  before `startSubreaperCmd` starts the worker. After `startSubreaperCmd` succeeds, and after
  `nsStatus.waitStart` where a namespace supervisor is used, `exec.go` appends nothing until the
  terminal record. `run.started` is a notify topic (`TopicRunStarted` in
  [`notify.go`](../../../tools/tillr/notify/notify.go)), not a registered event kind.
- **The claim already reads the lane's previous allocation.** `claimLeaseWithExec` selects the
  latest `run.allocate` payload for the lane into `allocated` (a `claim`). It returns early, without
  a new `run.allocate`, when the run already holds the claim (`allocated.RunID == req.RunID`), on a
  resume, or for an existing read-only group member. Otherwise it appends a new `run.allocate`
  whose `claim` carries `run_id`, `item_id`, `attempt`, `workflow` and `node`, among others. Its
  comment notes that the `runs` row is created by the terminal write. So when a later run claims the
  lane, the previous run's row, if it finished, says how it ended: `state` (`StateExited` is
  `"exited"`), `exit_code` and `end_cause`.
- **Exit code 0 alone is not a clean exit.** `Exec` in [`exec.go`](../../../tools/tillr-run/run/exec.go)
  records `state` `exited` with the process's own exit code for several endings that are not a
  normal finish. The `monitor.repeating` branch records `end_cause` `repeating-call` (`EndRepeatingCall`
  in [`apply.go`](../../../tools/tillr-run/run/apply.go)), and the process may still exit 0, as
  `TestALoopDetectedStreamEndsAsRepeatingCall` in
  [`repeating_call_test.go`](../../../tools/tillr-run/run/repeating_call_test.go) checks. A later
  step in `Exec` can also turn `normal-exit` or `settled-idle` into `provider-error` or
  `budget-exhausted` without changing the exit code. Only two end causes mean the run finished
  normally: `EndNormalExit` (`normal-exit`) and `EndSettledIdle` (`settled-idle`). `Exec` itself
  treats exactly that pair as the normal endings (`payload.EndCause == EndNormalExit ||
  payload.EndCause == EndSettledIdle`) when it decides whether a provider error or a budget overrun
  replaces the ending. `normal-exit` also covers non-zero exits, as the comment above the end-cause
  constants says, so the exit code is checked as well.
- **On an ordinary hand-off the previous run's row exists before the next claim.** A run that
  finishes frees its lane in the same transaction that writes its terminal record. That is the
  contract tested by `TestTheTerminalRecordReleasesTheLaneWithoutAReaper` in
  [`lease_test.go`](../../../tools/tillr-run/run/lease_test.go). So n2 cannot lease the lane until
  n1's row is written.
- **The drain claims before it runs.** `applyPlanRecorded` in
  [`pass.go`](../../../tools/tillr-drain/drain/pass.go) stamps each staged request and calls
  `run.ClaimLease` in the dispatch transaction. That claim appends `run.allocate` for n2. When the
  run is executed, `claimLaneWithExec` calls `claimLeaseWithExec` again, finds
  `allocated.RunID == req.RunID`, and only refreshes the lease.
- **Why the drain's predecessor helper is not used.** The drain's `workflowPredecessorRun` method in
  [`preserved.go`](../../../tools/tillr-drain/drain/preserved.go) returns `(string, error)`, a run
  id only. It walks `EffectiveNodeRuns` in
  [`worker_session.go`](../../../tools/tillr-drain/internal/flowgraph/worker_session.go), which
  includes rows reused from source attempts, and picks the last eligible run, not a graph edge. The
  dispatch reason does not settle it either: a restart can also carry `workflow-next-node`. The
  successor below is therefore defined by what happened on the lane, not by the planner's reason.

## 2. The contract ([`D-TW-LCL1`](#D-TW-LCL1))

### 2.1 Three recorded facts

- **`ended_run_id` on `drain.lane-refused`.** For a `lane-run-children-live` refusal, the drain sets
  it to `bestRun`, the ended run whose marked processes held the lane. It is empty when that run is
  unknown, and for every other reason. `left_by` keeps its current text.
- **`predecessor_run_id` on `run.allocate`.** `claimLeaseWithExec` sets it on the new `claim`, only
  on the path that appends a new `run.allocate`. Whichever claim reaches that path first for a run
  decides the value. On the drain's ordinary hand-off, that is the drain's own claim:
  `applyPlanRecorded` in [`pass.go`](../../../tools/tillr-drain/drain/pass.go) calls
  `run.ClaimLease`, which calls `claimLeaseWithExec`, before the run is executed. The later claim in
  `claimLaneWithExec` finds `allocated.RunID == req.RunID` and only refreshes. The value is set only
  when every one of these holds for `allocated`, the lane's previous allocation:
  - `allocated.RunID` is non-empty and differs from `req.RunID`;
  - `allocated.ItemID` is non-empty and equals `req.ItemID`;
  - `allocated.Workflow` is non-empty and equals `req.Workflow`;
  - `allocated.Attempt` equals `req.Attempt`;
  - `allocated.Node` and `req.effectiveNode()` are both non-empty and differ;
  - the `runs` row for `allocated.RunID`, read in the same transaction, has `state = 'exited'`,
    `exit_code = 0`, and `end_cause` either `normal-exit` or `settled-idle`. Together these are
    what this record calls a clean exit.

  Otherwise the field is omitted. That covers a first run on the lane, a run of another item, a
  retry or repeated call of the same node, a new attempt, a previous run that failed, was
  interrupted or timed out, a previous run that exited 0 with any other end cause (such as
  `repeating-call`, `provider-error` or `budget-exhausted`), and a previous run with no terminal row
  yet. The planner's dispatch
  reason plays no part. A restart that sends the item to a different node straight after a clean
  exit on the same lane also counts as a successor; the hand-off the request describes is the same
  either way.
- **`run.worker-started`**, a new event kind registered by `tillr-run` beside the kinds in
  [`schema.go`](../../../tools/tillr-run/run/schema.go). `exec.go` appends it with
  `object_type = "run"` once the worker process has started: after `startSubreaperCmd` returns no
  error, and after `nsStatus.waitStart` succeeds where a supervisor is used. Its payload carries
  `run_id`, `item_id`, `lane_id`, `workflow`, `node`, `started_at` and `ended_run_id`.
  `ended_run_id` is copied from the `predecessor_run_id` of this run's own `run.allocate`, whichever
  claim appended it, and is omitted when that is empty. `claimLeaseWithExec` hands that value back
  to `claimLaneWithExec` on every path:
  - when it appends a new `run.allocate`, the value it just set;
  - when it returns early with `allocated.RunID == req.RunID`, `allocated`'s `predecessor_run_id`.
    This covers the drain's pre-dispatch claim followed by the exec refresh, and a resume whose run
    still holds the lane's latest allocation;
  - otherwise (an existing read-only group member, or a resume after another run allocated the
    lane), empty.

  So on the ordinary hand-off, the drain's claim of n2 records n1 as `predecessor_run_id`, the exec
  claim refreshes it, and n2's start carries `ended_run_id` n1. A run whose start fails records no
  `run.worker-started`. If the append itself fails, the run carries on
  and the alert stays open until `drain.lane-restored`. Nothing assumes the start.

### 2.2 The rules

A new shipped rule, `drain-lane-children-live`, in
`tools/tillr-watch/rules/drain-lane-children-live.toml`:

```toml
[[rule]]
id = "drain-lane-children-live"
scope = "core"
severity = "warning"

[rule.reads]
events = ["drain.lane-refused", "drain.lane-restored", "run.worker-started"]

[rule.when]
group_by = ["lane_id", "ended_run_id"]
pattern = "predicate_match"
match = 'event.kind == "drain.lane-refused" and event.reason == "lane-run-children-live" and not empty(event.ended_run_id)'
clear_when = 'event.kind == "drain.lane-restored" or (event.kind == "run.worker-started" and not empty(event.ended_run_id))'
```

How each event lands:

| Event | Names it carries | Effect |
| :--- | :--- | :--- |
| `drain.lane-refused` (children, known run) | `lane_id`, `ended_run_id` | Opens the subject for that lane and run |
| `run.worker-started` from a successor | `lane_id`, `ended_run_id` | Clears only the subject with the same lane and the same ended run |
| `run.worker-started` with no `ended_run_id` | `lane_id` only | Takes the prefix path. `clear_when` is false because of `not empty(...)`, so nothing clears |
| `drain.lane-restored` | `lane_id` only | Takes the prefix path. `clear_when` holds, so every subject on that lane clears, as under [`D-TW50`](../tillr-watch.md#D-TW50) |

The new rule's guidance follows `drain-lane-refused` and names `{{event.lane_id}}`,
`{{event.detail}}` and `{{event.left_by}}`. Its delivery is the same: `escalate` to
`operator-session`, with `also_notify = ["subscribers"]`.

`drain-lane-refused` changes its `match` to

```toml
match = 'event.kind == "drain.lane-refused" and (event.reason != "lane-run-children-live" or empty(event.ended_run_id))'
```

So a children refusal whose run is unknown, including every refusal recorded before this build,
stays under the old rule and its old clear. Nothing else in that rule changes.

### 2.3 Why this shape

- **The successor of that exact run.** The clear needs the start event's `ended_run_id` to equal the
  refusal's `ended_run_id`. `tillr-run` sets it only for the run that claimed the lane straight
  after that run, at a different node of the same item, workflow and attempt, after a clean exit
  of that run: exit code 0 with end cause `normal-exit` or `settled-idle`. Each other case gets an empty or different value and clears nothing:
  - a retry or a repeated call of the same node;
  - another item's run, or a later attempt;
  - a run after one that failed, was interrupted or timed out;
  - a run after one that exited 0 but with another end cause, such as a runner-detected repeated
    call (`repeating-call`);
  - a run after a different previous run on the lane.
- **Why at claim time in `tillr-run`.** The claim transaction is the one place that sees both the
  lane's previous allocation and the new run, with no gap for another run to claim between them. It
  needs no new drain field and no graph lookup.
- **Started cleanly.** The event exists only when the worker process has launched, so a run that
  fails during setup or launch clears nothing.
- **Why a separate rule.** Clearing on a run start inside `drain-lane-refused` would clear every
  reason on the lane through the [`D-TW50`](../tillr-watch.md#D-TW50) prefix clear. That includes
  uncommitted or unlanded work, which owner ruling [`D-TW48`](../tillr-watch.md#D-TW48) keeps open
  for manual cleanup. That is more than the request asks for.
- **Why auto-resolve and not a debounce.** A fixed delay would hide a real hold for that long and
  would still fire when a handoff takes longer. The recorded start is exact.
- **A refusal recorded after the successor starts is not cleared by that start.**
  `predicate_match` clears only on a later event. Such a refusal stays open until
  `drain.lane-restored`.
- **Processes that really outlive the ended run stay covered.** `recordLaneRefusal` records no new
  event for an unchanged condition. If the ended run's processes are still alive after its
  successor starts, this episode stays cleared. The shipped `drain-run-scratch-process-live` rule
  ([`D-TW89`](../tillr-watch.md#D-TW89)) still alerts on that run's processes, grouped by `run_id`.

## 3. The follow-up build slice

One build item does all of the following:

- In `tools/tillr-drain`:
  - Add `ended_run_id` to `LaneRefusal` and pass `bestRun` through the children-hold path.
  - Add a test: a children refusal records the ended run; another reason records none.
- In `tools/tillr-run/run`:
  - Add `predecessor_run_id` to `claim` and set it in `claimLeaseWithExec` as in
    [§2.1](#21-three-recorded-facts).
  - Register `run.worker-started` and append it in `exec.go` as in
    [§2.1](#21-three-recorded-facts).
  - Add tests. After run A at node n1 exits 0 on lane L, run B of the same item, workflow and
    attempt at node n2 records `predecessor_run_id` A, and its worker start records `ended_run_id`
    A. One such test must follow the drain's order: claim B with `run.ClaimLease` first, then run B
    through `Exec`, whose claim only refreshes. B's start must still record `ended_run_id` A. No `predecessor_run_id` is recorded when A exited non-zero or was interrupted, when A exited 0
    with end cause `repeating-call` (or `provider-error`, or `budget-exhausted`), when A has no
    terminal row, when B is the same node, a different item or a different attempt. A run that
    fails to start records no `run.worker-started`.
- Add `drain-lane-children-live.toml` and the `match` change to
  [`drain-lane-refused.toml`](../../../tools/tillr-watch/rules/drain-lane-refused.toml) as in
  [§2.2](#22-the-rules). Run `just pack-sync`.
- Add a scratch-store test beside `TestDrainLaneRefusedRule` in
  [`lane_refused_rule_test.go`](../../../tools/tillr-watch/lane_refused_rule_test.go):
  - A children refusal for run R on lane L, followed by `run.worker-started` with lane L and
    `ended_run_id` R, leaves no open episode.
  - The same refusal stays open after any of these, or when it is recorded after the start:
    - a start with a different `ended_run_id`;
    - a start with no `ended_run_id`;
    - a start on another lane;
    - `run.allocate` alone.
  - A `lane-holds-uncommitted-work` refusal followed by a matching start stays open under
    `drain-lane-refused`.
- Update the shipped-rule counts in `TestShippedRuleReceiversMatchAlertTriageDesign` in
  [`triage_cutover_test.go`](../../../tools/tillr-watch/triage_cutover_test.go) for one more
  escalating rule. `tillr watch lint` passes on the shipped rules.

## Decision Ledger

| ID | Decision | Date | Built |
| :--- | :--- | :--- | :--- |
| <a id="D-TW-LCL1"></a>**D-TW-LCL1** | Designer (answering a 2026-12-18 operator request; not an owner ruling, and the owner may overturn it): `drain.lane-refused` gains `ended_run_id` (the run whose processes held the lane). When a claim first allocates a lane to a run (on the ordinary hand-off, the drain's pre-dispatch `run.ClaimLease`), `claimLeaseWithExec` records `predecessor_run_id` on that `run.allocate` only if the lane's previous allocation was a run of the same item, workflow and attempt, at a different node, whose terminal row shows a clean exit: `state` `exited`, `exit_code` 0, and `end_cause` `normal-exit` or `settled-idle`. `tillr-run` records `run.worker-started` once the worker process has launched, copying the `predecessor_run_id` of the run's own `run.allocate` as `ended_run_id`, including when the exec claim only refreshes the drain's claim. A `lane-run-children-live` refusal with a known run moves to a new `core` rule, `drain-lane-children-live`. It is `predicate_match` grouped by `["lane_id", "ended_run_id"]`, and clears on `drain.lane-restored` or a later `run.worker-started` with a non-empty, matching `ended_run_id`. It keeps the `drain-lane-refused` delivery. `drain-lane-refused` keeps every other refusal and is otherwise unchanged. This amends [`D-TW49`](../tillr-watch.md#D-TW49) backward-only. | 2026-12-18 | no |
