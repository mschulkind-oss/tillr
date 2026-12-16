---
title: "Settle and reap dead-PID finished workflow nodes without stranding lane leases"
status: accepted
stage: DECIDED
stage-since: 2026-12-16
updated: 2026-12-16
tags:
  - tillr
  - drain
  - procguard
  - selfheal
  - workflow
  - design
summary: "Reconciles split-brain legacy runs.state rows and releases stranded lane leases and examination claims on dead-PID finished workflow nodes so ActionSettle advances the workflow."
depends-on:
  - tillr-fallback-inventory.md
  - ../reference/tillr-restart.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/tillr-shared-path-serialization.md
vantage:
  status-chip: true
---

# Settle and reap dead-PID finished workflow nodes without stranding lane leases

**Status:** 2026-12-16. Decided; implementation has not started. Verified on 2026-12-16 against `694bbe9135a0` (which contains `176b7e91`). Decisions [`D-DPF1`](#D-DPF1) through [`D-DPF5`](#D-DPF5) in [Section 5](#5-decision-ledger) are designer's decisions from Flapboard `TILLR-193`, not owner rulings. The owner may overturn any of them.

> **In short.** A pre-candidate workflow node can finish cleanly, write `artifacts/verdict`, and exit before its owning loop settles the node. Today, five guards across `procguard`, `selfheal`, and `drain` trap that dead run in `ORPHANED` and `run-live`, holding its lane lease indefinitely. This design chooses settle-first reconciliation over discarding and replaying the node. Reconciliation closes any split-brain legacy `runs.state = 'running'` row to match its terminal `machine_state`, preserves the terminal record and verdict artifact, and releases the stale lease and examination claim. On the next pass, `ActionSettle` consumes `artifacts/verdict` and advances the workflow.

**Why it matters.** A cleanly completed workflow node whose owning loop vanished must neither hold a lane lease forever nor discard a valid verdict.

**The shape.** Five targeted fixes align `internal/procguard`, `internal/selfheal`, and `drain/restart_examination.go` around one settle-first rule. Existing planner and workflow settlement code then advances the node without duplicating settlement logic.

**Cost.** Zero new binaries, zero store migrations, and zero new packages. Live-worker and live-examiner protections remain unchanged. All code edits stay inside `tools/tillr-drain` and its `yolo-packs/tillr` mirror.

**Start at [Section 2](#2-settle-first-policy-and-legacy-run-state-reconciliation-d-dpf1)** for the settle-first rule and legacy-state reconciliation contract.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), owner rulings [`D-RT3`](../reference/tillr-restart.md#decision-ledger) and [`D-FB1`](./tillr-fallback-inventory.md#D-FB1), together with inventory entries [`X2`](./tillr-fallback-inventory.md#3-the-inventory) and [`S13`](./tillr-fallback-inventory.md#3-the-inventory), already rule out discarding and replaying a cleanly finished node. Designer's decisions [`D-DPF1`](#D-DPF1) through [`D-DPF5`](#D-DPF5) remain open to owner overturn.

**Reads with:** [Restarting tillr in place](../reference/tillr-restart.md#decision-ledger) ([`D-RT3`](../reference/tillr-restart.md#decision-ledger)), [Every fallback in the drain](./tillr-fallback-inventory.md#D-FB1) ([`D-FB1`](./tillr-fallback-inventory.md#D-FB1), [`X2`](./tillr-fallback-inventory.md#3-the-inventory), [`S12`](./tillr-fallback-inventory.md#3-the-inventory), [`S13`](./tillr-fallback-inventory.md#3-the-inventory)), [The Item Judge and Lifecycle in Tillr](../reference/tillr-judge-and-lifecycle.md#4-a-failed-attempt-is-never-a-verdict-and-never-a-count), and [Shared-path serialization](../reference/tillr-shared-path-serialization.md#D-SPS9) ([`D-SPS9`](../reference/tillr-shared-path-serialization.md#D-SPS9)).

**Terms.** [The vocabulary](./tillr-vocabulary.md) defines item, node, run, session, candidate, judge, and workflow. This document adds four terms:

- **Split-brain run row** (coined here): a `runs` row whose legacy `runs.state` is `'running'` while `runs.machine_state` is already terminal (`succeeded`, `failed`, `interrupted`, or `cancelled` in `run.DeclaredRunMachine` at [`tools/tillr-run/run/zz_generated_run_machine.go`](../../tools/tillr-run/run/zz_generated_run_machine.go)).
- **Pre-candidate workflow node** (defined here): a workflow stage, such as `judge` in [`work-then-judge@v1.json`](../../config/tillr/charters/git-lean/workflows/work-then-judge@v1.json), that runs before `finishWorkflow` produces a `Candidate`, so `pendingWork.Candidate` is `nil`.
- **Unbounded lane lease** (defined here): a `lanes` row with `state = 'leased'` and `leased_until IS NULL`.
- **Examination claim** (defined here): the `Examining` and `Examiner` claim recorded on `pendingWork` while a loop examines a finished run before settlement.

---

## 1. Diagnosis

Flapboard `TILLR-193` reported a `work-then-judge@v1` judge run whose OS process exited cleanly with `RESULT: done` and wrote `verdict=pass` to `artifacts/verdict`. The run stayed listed under `ORPHANED (1)` in `tillr-view running`. `tillr-drain why` held it as `run-live` with `lane kept: no recorded candidate to restore; settlement or continuation needs the original worktree and session` (`KeepReason` in [`tools/tillr-drain/lanestate/read.go`](../../tools/tillr-drain/lanestate/read.go)).

We verified every path below on 2026-12-16 against `694bbe9135a0`.

### 1.1 Why settlement stalls while the row or lease is wedged

- `runhistory.TerminalRecord` ([`tools/tillr-drain/internal/runhistory/pending.go`](../../tools/tillr-drain/internal/runhistory/pending.go)) returns `(nil, nil)` whenever `status.Run.State == run.StateRunning`. That check hides a split-brain run row whose `machine_state` is already `succeeded`.
- When `TerminalRecord` returns `nil`, `pendingDecisionInternal` ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)) keeps the baseline hold `ActionHold` / `ReasonRunLive` ([`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go)).
- Even with a terminal record, `pendingDecisionInternal` downgrades `ActionSettle` to `ActionHold` / `ReasonNoLane` if an examination claim is stranded. It also downgrades when `activeLeasesExcept` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), bridged by [`tools/tillr-drain/drain/planner_bridge.go`](../../tools/tillr-drain/drain/planner_bridge.go)) finds an active lease on `!work.LaneReleased`.
- `reconcileRunningOrphans` ([`tools/tillr-view/running.go`](../../tools/tillr-view/running.go)) moves any active or leased dead run into `ORPHANED`.

### 1.2 The five blocking guards

| Guard | Location | Blocking behavior on `694bbe9135a0` |
| :--- | :--- | :--- |
| Guard 1 (`ReapDeadLoopRuns`, `terminal > 0` branch) | [`tools/tillr-drain/internal/procguard/orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go) | Counts terminal rows via `state != ? OR machine_state IN (?, ?, ?, ?)`. When `terminal > 0` and `!resumed`, only `rec != nil && rec.EndCause == run.EndSignal` calls `markOrphaned()`. Every other terminal row executes `continue` without reconciling `runs.state` or releasing the lane lease. |
| Guard 2 (`ev.DeadPIDRuns`) | [`tools/tillr-drain/internal/procguard/orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go) | `GatherReapEvidence` queries `dpRows` with `WHERE r.state = ?` (`run.StateRunning`), skipping ended rows that still hold a leased lane. Inside `ReapDeadLoopRuns`, `if !alreadyTerminal` skips closing `runs.state = 'running'` when `machine_state` is already terminal. |
| Guard 3 (`GatherDeadOrphanedRuns` and `ReapDeadOrphanedRunsTx`) | [`tools/tillr-drain/internal/selfheal/orphan_reap.go`](../../tools/tillr-drain/internal/selfheal/orphan_reap.go) | Queries `FROM runs WHERE state = ?` (`run.StateRunning`) and skips every row where `isTerminalOrphanMachineState(c.machineState)` is true. `ReapDeadOrphanedRunsTx` always writes `StateTimedOut` / `EndLeaseReclaimed`, so it has no reconcile-only path. |
| Guard 4 (`ev.StaleLeases`) | [`tools/tillr-drain/internal/procguard/orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go) | `GatherReapEvidence` sets `protected = true` whenever `!w.Done && (w.Ready || w.Examining || w.Examiner != nil || ownerLiveInFlight || resumed[w.RunID].RunID != "")`. That blocks stale-lease release for an ended dead run on an unfinished workflow node. |
| Guard 5 (`reclaimDetachedGateExaminationsWith`) | [`tools/tillr-drain/drain/restart_examination.go`](../../tools/tillr-drain/drain/restart_examination.go) | Starts its pending-work loop with `if w.Done || w.Candidate == nil || w.Decision.RunRequest == nil { continue }`. Pre-candidate stages such as `judge` have `w.Candidate == nil`, so stranded examination claims and unbounded leases are never reclaimed. |

Note on the comment cited in the conflict record: `"A terminal result alone does not establish that the supervisor interrupted it. Ordinary stops intentionally leave workers alive."` lives in Guard 1 of [`orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go), not in [`tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md). By the time Guard 1 runs, `!ev.Live[id]` has already confirmed that no worker process is alive.

---

## 2. Settle-first policy and legacy run-state reconciliation (`D-DPF1`)

### 2.1 Governing outcome: settle the finished verdict

Standing rules pick **settle-first** and reject discarding and replaying a cleanly finished node:

- Owner ruling [`D-RT3`](../reference/tillr-restart.md#decision-ledger) (2026-11-15): *"The loop replaces itself in place at once; running workers keep their leases and the new loop takes up their results"*
- Owner ruling [`D-FB1`](./tillr-fallback-inventory.md#D-FB1) (2026-11-20): *"That fallback isn't just models. That is everything. Like, fallbacks are the devil. It is never, almost, almost, almost never, without huge justification and bringing it by me to have a fallback. If something fails, you fix it. If it fails loudly, you fix it. You don't hide it with a fallback."*
- Designer inventory entries [`X2`](./tillr-fallback-inventory.md#3-the-inventory) (*"Not a fallback. The run's own terminal record is settled; nothing runs again."*) and [`S13`](./tillr-fallback-inventory.md#3-the-inventory) (forbidding silent restart from scratch when a run's process vanished across a loop restart).
- `pendingDecisionInternal` ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)) excludes cleanly exited runs (`rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0`) from orphan replay and selects `ActionSettle`.
- [The lifecycle reference](../reference/tillr-judge-and-lifecycle.md#31-stored-owner-disposition-vs-derived-execution-projection-d-jl3) derives `working` from live runs, so a terminal run with no live process must not stay in `run-live`.

When a dead-PID workflow node already has a terminal `runs.state` or terminal `runs.machine_state`, reconciliation preserves `machine_state` and `artifacts/verdict`. It clears only the wedged legacy `runs.state`, lane lease, and examination claim so `ActionSettle` settles the node on the next pass.

**Rejected alternative:** marking cleanly finished dead-PID workflow nodes `drain.orphaned` / `interrupted` and replaying the judge stage from scratch. That alternative discards valid work and violates [`D-RT3`](../reference/tillr-restart.md#decision-ledger) and [`S13`](./tillr-fallback-inventory.md#3-the-inventory).

### 2.2 Reconciling split-brain legacy `runs.state`

The build commit adds two new helpers: `endedLegacyRunState` and `reconcileTerminalLegacyRunState` in `procguard`, reused or mirrored in `selfheal`. They close split-brain run rows where `runs.state = 'running'` coexists with a terminal `runs.machine_state` (`isTerminalRunMachineState(machineState)`):

| Stored `runs.machine_state` | Reconciled legacy `runs.state` ([`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go)) | `exit_code` backfill | `finished_at` backfill |
| :--- | :--- | :--- | :--- |
| `succeeded` | `exited` (`run.StateExited`) | Set to `0` only when `exit_code IS NULL` (matches `run.RunMachineStateForRecord` in [`tools/tillr-run/run/machines.go`](../../tools/tillr-run/run/machines.go)) | Set to `at.UnixMilli()` only when `COALESCE(finished_at, 0) = 0` |
| `failed` | `exited` (`run.StateExited`) | Leave unchanged | Set to `at.UnixMilli()` only when `COALESCE(finished_at, 0) = 0` |
| `interrupted`, `cancelled` | `interrupted` (`run.StateInterrupted`) | Leave unchanged | Set to `at.UnixMilli()` only when `COALESCE(finished_at, 0) = 0` |

Hard invariants for legacy-state reconciliation:

- Never rewrite `runs.machine_state`, `artifact_refs`, or any file under the run's artifacts directory.
- Never emit `drain.orphaned` (`LoopOrphanedKind`) and never set `node_runs.outcome = 'interrupted'` when `machine_state` is `succeeded` or `failed`. Existing `EndSignal` handling in Guard 1 stays unchanged.
- Update `isEndedRunState` ([`tools/tillr-drain/internal/procguard/orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go)) to include `run.StateInterrupted` alongside `run.StateExited`, `run.StateFailedToStart`, and `run.StateTimedOut`. Both `staleRunRowEvidence` and `ev.DeadPIDRuns` then recognize reconciled interrupted rows consistently.

---

## 3. Exact fixes across all five guards

### 3.1 Guard 1 and Guard 2 in `procguard/orphan.go` (`D-DPF2`)

**Guard 1 (`ReapDeadLoopRuns`, `terminal > 0` and `!resumed` branch).**

- Keep `RestartClaimOverEndedRun`, the `resumed` branch, and the `rec != nil && rec.EndCause == run.EndSignal` branch unchanged.
- Before the terminal branch's final `continue`, call a new helper `releaseEndedRunLease(tx, work, at, ev, h)`:
  - Skip if `ev.ReleaseFailed[id] || work.AwaitsPreservation || ev.DetachedGates[id]`.
  - Read `COALESCE(machine_state, '')` from `runs WHERE run_id = ?`. If `isTerminalRunMachineState(machineState)` is true, call `reconcileTerminalLegacyRunState` ([`D-DPF1`](#D-DPF1)).
  - Release any lane lease held by `id` with `run.ReleaseLaneByRun(tx, work.LaneID, id, false, at)`.
  - If a lease was released, append `LaneReleasedKind` (`Cause: LaneReleaseReap`) with evidence naming the dead ended run, and append a line to `ev.Reclaimed`.
- Guard 1 runs only after `(ev.OwnerDead(work.Owner) || priorSession)` and `!ev.Live[id]` hold, so no live worker can write to the lane.

**Guard 2 (`ev.DeadPIDRuns` in `GatherReapEvidence` and `ReapDeadLoopRuns`).**

- In `GatherReapEvidence`, widen `dpRows` from `WHERE r.state = ?` to:
  `WHERE (r.state = ? OR EXISTS (SELECT 1 FROM lanes l WHERE l.run_id = r.run_id AND l.state = ?))` (binding `run.StateRunning` and `run.LaneStateLeased`). Keep the non-null `runner_pid` and `runner_start` predicates.
- Keep every existing safety filter: `!h.IsActive(cand.RunID)`, `foreignRuns[cand.RunID] == ""`, `!w.AwaitsPreservation`, `!w.Examining`, `!ev.Live[cand.RunID]`, `!ev.Faces[cand.RunID]`, `!ev.DetachedGates[cand.RunID]`, `!run.RunnerProcessLive(cand.RunnerPID, cand.RunnerStart)`, and `!streamsOpenForWriting`.
- Inside `ReapDeadLoopRuns`'s `ev.DeadPIDRuns` loop:
  - Re-read `state`, `machine_state`, `lane_id`, `runner_pid`, and `runner_start` inside `WriteTx`. Verify `runner_pid` and `runner_start` still match `cand`.
  - Skip the row only when `runState != run.StateRunning` and no `lanes` row is leased to `cand.RunID`. An already-`exited` run with a dead PID and a leased lane still releases its lane.
  - Set `alreadyTerminal := isTerminalRunMachineState(machineState)`.
  - When `alreadyTerminal` is true, call `reconcileTerminalLegacyRunState` if `runState == run.StateRunning`. Do not mutate `machine_state`, call `closeDeadRunningRow`, update `node_runs`, or append `LoopOrphanedKind`.
  - When `!alreadyTerminal && runState == run.StateRunning`, keep the existing non-terminal reap path (`closeDeadRunningRow`, `node_runs.outcome = 'interrupted'`, `LoopOrphanedKind`).
  - In both branches, settle `read_only_runs` (`run.SettleReadOnlyRun`), release every leased lane held by `cand.RunID` (`run.ReleaseLaneByRun` and `LaneReleasedKind` with `Cause: LaneReleaseReap`), and append to `ev.Reclaimed` whenever legacy state closed, a non-terminal row closed, or a lane was released.

**Rejected alternative:** leaving `terminal > 0` to `continue` without lease release, or skipping legacy `runs.state` closure when `alreadyTerminal` is true. Both leave split-brain rows and dead leases stuck.

### 3.2 Guard 3 in `selfheal/orphan_reap.go` (`D-DPF3`)

- In `GatherDeadOrphanedRuns`, stop skipping rows where `isTerminalOrphanMachineState(c.machineState)` is true. Keep `c.runID == ""` skipped. Add a new `MachineState string` field to `DeadOrphanedRun`.
- Keep every existing liveness and ownership guard: `IsActive`, `IsTriageRunActive`, `DetachedGates`, `ReleaseFailed`, `LiveRunProcessIDs`, `AwaitsPreservation`, `run.RunnerProcessLive`, foreign-domain stream checks, and no-PID owner or session proof.
- In `ReapDeadOrphanedRunsTx`:
  - Re-read `state` and `machine_state` inside `WriteTx`. Skip only if the row is absent or `runState != run.StateRunning`.
  - When `isTerminalOrphanMachineState(machineState)` is true, reconcile legacy `runs.state` per [`D-DPF1`](#D-DPF1). Settle `read_only_runs` (`run.SettleReadOnlyRun`), release each leased lane held by `cand.RunID` via `run.ReleaseLaneByRun`, append `runhistory.LaneReleasedKind` (`laneReleasedPayload{LaneID: leasedLane, Cause: procguard.LaneReleaseReap}`), increment `reaped`, and report reconciliation. Do not call `run.Apply` with `StateTimedOut` / `EndLeaseReclaimed`, do not update `node_runs`, and do not emit `drain.orphaned`.
  - When `isTerminalOrphanMachineState(machineState)` is false, keep the existing non-terminal reap path unchanged.

**Rejected alternative:** skipping terminal `machine_state` rows in `GatherDeadOrphanedRuns`, or overwriting `succeeded` rows as `interrupted`. Skipping leaves startup self-heal blind to split-brain rows; overwriting destroys valid verdicts.

### 3.3 Guard 4 (`ev.StaleLeases`) and Guard 5 (`reclaimDetachedGateExaminationsWith`) (`D-DPF4`)

**Guard 4 (`ev.StaleLeases` in `procguard/orphan.go`).**

- `staleRunRowEvidence` classifies a stale lease as `"no run row"`, `"ended run row (...)"`, or `"terminal run row (...)"`. Add a new `runTerminal bool` field on `staleLeaseCandidate`, set to `true` for ended or terminal run rows and `false` for `"no run row"`.
- In `GatherReapEvidence`'s `staleCandidates` protection loop, when `cand.runTerminal` is true (and no live process, run face, detached gate, read-only member, or open stream exists):
  - Keep protection for `w.AwaitsPreservation`, `ev.DetachedGates[w.RunID]`, `resumed[w.RunID].RunID != ""` (`ReclaimOrphanedResume`), `h.IsActive(w.RunID)`, and live examinations (`(w.Examining || w.Examiner != nil)` with a live examiner).
  - Do not protect a confirmed ended or terminal dead run's lease solely because `w.Ready` is true or because `ownerLiveInFlight` holds for the same dead `w.RunID == cand.runID`. Keep `ownerLiveInFlight` for `!cand.runTerminal`, `w.HasParallel`, and `w.RunID != cand.runID`.
- In `ReapDeadLoopRuns`'s `ev.StaleLeases` loop, if `runs.state = 'running'` coexists with a terminal `machine_state`, reconcile legacy `runs.state` per [`D-DPF1`](#D-DPF1) inside the same `WriteTx` that releases the lane lease.

**Guard 5 (`reclaimDetachedGateExaminationsWith` in `drain/restart_examination.go`).**

This extends [`D-SPS9`](../reference/tillr-shared-path-serialization.md#D-SPS9) so stranded examination claims and stale unbounded leases on pre-candidate workflow nodes self-heal on the next pass:

- Allow `w.Candidate == nil` in the pending-work scan when `w.Decision.Workflow != nil && w.Decision.RunRequest != nil`, `!w.Done`, `!l.isRunActive(id)`, and `!busy[w.Decision.LaneID]`. Require the stored `runs` row for `id` (or `lane.runID` for an earlier ended run of the item) to already have an ended `state` or terminal `machine_state`.
- Match [`D-SPS9`](../reference/tillr-shared-path-serialization.md#D-SPS9) eligibility: either a stranded examination claim (`ownsExamination(w, here)` or `examOwner != nil` proven dead via `ownerDead`) or a stale unbounded lane lease (`t.staleLease`) with `!t.lane.hasDeadline`.
- Never probe for a detached candidate gate or synthesize `ActionJudge` when `w.Candidate == nil` (`live, done = false, false`).
- Verify no live `runFace` or worker process exists for `id` or `lane.runID` via `liveRunFaces` and `liveRunWorkers`.
- Inside the release-only `WriteTx`, re-verify `!w2.Done`, `w2.Candidate == nil`, `w2.Decision.RunRequest.RunID == id`, `!l.isRunActive(id)`, and `!runAwaitsPreservation`. Also verify ownership (`ownsExamination(w2, here)` or `sameExaminationOwner(w2, tg.deadExaminer)` when `w2.Examining || w2.Examiner != nil`) and confirm the `runs` row is still ended or terminal. Then atomically:
  1. release any stranded `Examining` or `Examiner` claim (`examinationReleasedKind` and nil `examinationOwnerKind`),
  2. reconcile any split-brain `runs.state = 'running'` with terminal `machine_state` per [`D-DPF1`](#D-DPF1), and
  3. release the unbounded lane lease via `run.ReleaseLaneByRun(tx, w2.Decision.LaneID, lane.runID, true, now)` and append `laneReleasedKind` (`laneReleased{LaneID: w2.Decision.LaneID, Cause: laneReleaseReap}`).

**Rejected alternative:** requiring `w.Candidate != nil` in `reclaimDetachedGateExaminationsWith`, or relying only on cross-process `OwnerDead` reaping. That fails after a `syscall.Exec` same-PID restart or a stranded same-owner examination claim.

---

## 4. End-to-end settlement flow, invariants, and verification (`D-DPF5`)

### 4.1 Next-pass settlement flow

Once guards 1 to 5 reconcile the finished node:

1. **Observatory (`tillr-view running`):** `runs.state` is `'exited'` and `lanes.state` is `'idle'`. `reconcileRunningOrphans` ([`tools/tillr-view/running.go`](../../tools/tillr-view/running.go)) stops listing the run under `Active` or `ORPHANED`.
2. **Planner (`pendingDecisionInternal` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)):** `runhistory.TerminalRecord` returns the terminal `run.Record` (`State: "exited"`, `ExitCode: 0`). With no active lane lease and no stranded examination claim, the planner emits `ActionSettle` instead of `ReasonRunLive` or `ReasonNoLane`.
3. **Workflow advancement:** `examineClaimed` ([`pass.go`](../../tools/tillr-drain/drain/pass.go)) calls `(*Loop).settle` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)), which calls `settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)). For a `work-then-judge@v1` `judge` node with `verdict=pass` in `artifacts/verdict`, `settleNodeFormat` records the passed node and calls `finishWorkflow` ([`tools/tillr-drain/drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go)) to create the `Candidate` and advance it to gate and land.
4. **Loud failure on rejection or unrecoverable state:** If the verdict was a rejection or worktree state is unrecoverable, `settleNodeFormat` applies the standard refusal or hold path loudly instead of sticking in `run-live`.

**Rejected alternative:** adding a second verdict-advancement engine inside `procguard` or `selfheal`. That would violate package boundaries (`procguard` and `selfheal` never import `drain`) and duplicate `settleNodeFormat`.

### 4.2 Safety invariants

- **Live work stays protected.** Every path keeps `!h.IsActive` or `!l.isRunActive`, `/proc` `LiveRunProcessIDs` (`ev.Live`, `ev.Faces`), `run.RunnerProcessLive`, `streamsOpenForWriting`, `ev.DetachedGates`, `work.AwaitsPreservation`, and `ev.ReleaseFailed`.
- **No silent fallback or synthetic outcome.** Reconciliation obeys [`D-FB1`](./tillr-fallback-inventory.md#D-FB1) and [`S12`](./tillr-fallback-inventory.md#3-the-inventory): it never invents a pass for a non-`succeeded` run and never rewrites a `succeeded` run to `interrupted`.
- **Single-writer transactions.** Process evidence is gathered outside SQLite transactions, and every `runs`, `lanes`, and effect write re-checks the stored row inside `WriteTx`.
- **Pack mirror parity.** The build commit runs `just pack-sync` to update `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` and verifies `just pack-sync-test`.

### 4.3 Required regression tests in the build commit

1. **`tools/tillr-drain/internal/procguard`:**
   - Guard 1 (`ReapDeadLoopRuns`, `terminal > 0`): test a dead pre-candidate workflow judge (`HasWorkflow: true`) across three row shapes:
     - split-brain `state = 'running', machine_state = 'succeeded', exit_code = NULL`,
     - already-ended `state = 'exited', machine_state = 'succeeded', exit_code = 0` with a leased lane, and
     - split-brain `state = 'running', machine_state = 'interrupted'`.
     Assert lease release, `drain.lane-released` (`cause = "reap"`), legacy `runs.state` reconciliation, unchanged `machine_state`, and no `drain.orphaned` for `succeeded`.
   - Guard 2 (`ev.DeadPIDRuns`): test dead runner PIDs for both split-brain `running`/`succeeded` and ended `exited`/`succeeded` rows holding a leased lane. Assert legacy state closure, lease release, unchanged `machine_state`, and preserved non-terminal `machine_state = 'running'` reap behavior.
   - Guard 4 (`ev.StaleLeases`): test a dead terminal run holding an unbounded lease with `!w.Done` and `w.Ready = true` or same-run `ownerLiveInFlight`. Assert lease release while live examinations, `AwaitsPreservation`, active resumes, and live workers stay protected.
2. **`tools/tillr-drain/internal/selfheal`:**
   - Guard 3 (`GatherDeadOrphanedRuns` and `ReapDeadOrphanedRunsTx`): test a dead-PID split-brain `running`/`succeeded` row with a leased lane. Assert reconciliation to `exited` (`exit_code = 0`), preserved `machine_state = 'succeeded'`, lease release, and no `drain.orphaned`. Assert non-terminal `machine_state = 'running'` rows still reap to `StateTimedOut` / `EndLeaseReclaimed` / `interrupted` with `drain.orphaned`.
3. **`tools/tillr-drain/drain`:**
   - Guard 5 (`reclaimDetachedGateExaminationsWith`) and end-to-end settlement: test a pre-candidate `work-then-judge@v1` `judge` node (`w.Candidate == nil`) with a terminal `runs` row, `verdict=pass` in `artifacts/verdict`, a stranded same-owner examination claim, and an unbounded lease. Assert that `reclaimDetachedGateExaminationsWith` clears the claim and lease, `Plan` emits `ActionSettle`, and settlement advances the workflow without replaying the judge node.

---

## 5. Decision Ledger

All entries below are **designer's decisions** from Flapboard `TILLR-193` and standing rulings, not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DPF1"></a>`D-DPF1` | **Settle-first reconciliation:** preserve terminal `runs.machine_state` and verdict artifacts on dead-PID finished workflow nodes; reconcile split-brain `runs.state = 'running'` to `exited` (backfilling NULL `exit_code = 0` for `succeeded`) or `interrupted` without mutating `machine_state`, `node_runs`, or emitting `drain.orphaned`; include `run.StateInterrupted` in `isEndedRunState`. | Marking cleanly finished dead-PID workflow nodes `drain.orphaned` / `interrupted` and replaying the judge stage from scratch. | Designer (from operator request `TILLR-193`), 2026-12-16; owner may overturn. | Owner rulings [`D-RT3`](../reference/tillr-restart.md#decision-ledger) and [`D-FB1`](./tillr-fallback-inventory.md#D-FB1), inventory entries [`X2`](./tillr-fallback-inventory.md#3-the-inventory) and [`S13`](./tillr-fallback-inventory.md#3-the-inventory), and `run.RunMachineStateForRecord`. |
| <a id="D-DPF2"></a>`D-DPF2` | **Guards 1 and 2 (`procguard/orphan.go`):** release stale lane leases and reconcile split-brain `runs.state` in `ReapDeadLoopRuns`'s non-resumed `terminal > 0` branch via `releaseEndedRunLease`; widen `ev.DeadPIDRuns` (`dpRows`) to cover dead-PID rows holding a leased lane even when `runs.state != 'running'`, and reconcile `runs.state` when `alreadyTerminal` holds. | Leaving `terminal > 0` to `continue` without lease release, or skipping legacy `runs.state` closure when `alreadyTerminal` holds. | Designer (from operator request `TILLR-193`), 2026-12-16; owner may overturn. | Closes Guards 1 and 2 while keeping `EndSignal` replay, `RestartClaimOverEndedRun`, and live-process protections intact. |
| <a id="D-DPF3"></a>`D-DPF3` | **Guard 3 (`selfheal/orphan_reap.go`):** gather dead split-brain `runs.state = 'running'` rows even when `isTerminalOrphanMachineState(machine_state)` is true, carry `MachineState` on `DeadOrphanedRun`, and reconcile them in `ReapDeadOrphanedRunsTx` per [`D-DPF1`](#D-DPF1) instead of writing `StateTimedOut` / `EndLeaseReclaimed`. | Skipping terminal `machine_state` rows in `GatherDeadOrphanedRuns`, or overwriting `succeeded` rows as `interrupted`. | Designer (from operator request `TILLR-193`), 2026-12-16; owner may overturn. | Keeps startup and periodic self-heal consistent with `procguard` without losing verdicts. |
| <a id="D-DPF4"></a>`D-DPF4` | **Guards 4 and 5 (`ev.StaleLeases` and `reclaimDetachedGateExaminationsWith`):** stop letting `w.Ready` or same-run `ownerLiveInFlight` protect a dead ended or terminal run's lease in `ev.StaleLeases` (and reconcile split-brain `runs.state` on release); extend [`D-SPS9`](../reference/tillr-shared-path-serialization.md#D-SPS9) in `reclaimDetachedGateExaminationsWith` to release-only self-healing on pre-candidate (`w.Candidate == nil`) workflow nodes whose `runs` row is already terminal. | Requiring `w.Candidate != nil` in `reclaimDetachedGateExaminationsWith`, or relying only on cross-process `OwnerDead` reaping. | Designer (from operator request `TILLR-193`), 2026-12-16; owner may overturn. | Handles `syscall.Exec` same-PID restarts and stranded pre-candidate examination claims without synthesizing `ActionJudge` on a nil candidate. |
| <a id="D-DPF5"></a>`D-DPF5` | **End-to-end settlement and verification:** once guards 1 to 5 reconcile `runs.state` and release the lease and claim, rely on existing `runhistory.TerminalRecord`, `pendingDecisionInternal` (`ActionSettle`), `(*Loop).settle`, `settleNodeFormat`, and `finishWorkflow` to consume `artifacts/verdict` and advance the workflow, verified by regression tests and `just pack-sync`. | Adding a duplicate verdict-advancement engine inside `procguard` or `selfheal`. | Designer (from operator request `TILLR-193`), 2026-12-16; owner may overturn. | Preserves package boundaries (`procguard` and `selfheal` never import `drain`) and reuses the single workflow-settlement pipeline. |
