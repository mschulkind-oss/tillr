---
title: "Cutting trunk-conflict cost: stale bases, post-verify repair, pre-gate checks, and shared documents"
status: in-review
stage: DESIGN
next: "Build TCC-B1 through TCC-B3 (plus unbuilt sibling slices in tillr-verifier-judgment-across-rebase-plan.md and tillr-conflict-avoidance-and-repair-plan.md); the owner rules OQ-TCC1 (alongside OQ-CAR1) for shared-document layout."
depends-on:
  - landing-principles.md
  - tillr-conflict-avoidance-and-repair.md
  - tillr-shared-path-serialization.md
  - tillr-verifier-judgment-across-rebase.md
  - tillr-green-trunk-worker-rebase.md
  - tillr-judge-and-lifecycle.md
  - ../reference/gate.md
tags:
  - tillr
  - drain
  - gate
  - conflict
  - rebase
  - design
summary: "Reconciles the 2026-12-01 measurement (119 conflict refusals across 87 items, 7,970 minutes refusal-to-next-outcome) against HEAD (2dc82b3127f0) and the eighteen landing principles. Rejects unconditional last-step build/verify rebases under the trunk-activity rule, requires in-place conflict repair on verified candidates instead of restarting planned builds at plan, extends existing pre-gate merge-tree checks to pre-verify and detached-gate reattach plus non-cfix Go verdict inheritance, and separates engineering path-claim coverage from the owner's layout choice (OQ-TCC1) for shared documents."
vantage:
  status-chip: true
---

# Cutting trunk-conflict cost: stale bases, post-verify repair, pre-gate checks, and shared documents

**Status:** 2026-12-01, verified at `2dc82b3127f0`. Decisions [`D-TCC1`](#D-TCC1) through [`D-TCC4`](#D-TCC4) in the [Decision Ledger](#decision-ledger) are designer's decisions from a filed operator request that the owner may overturn; repository-layout choices for shared documents stay open in [`OQ-TCC1`](#OQ-TCC1) (and [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)).

> **In short.** Unconditional last-step rebases inside `build` or `verify` fail the trunk-activity rule and are rejected; instead, verified candidates repair conflicts in place rather than restarting at `plan`, existing worktree-free `merge-tree` checks extend to pre-verify and detached-gate reattach with Go package verdict inheritance across returned conflict runs, and shared documents stay out of conflicts through `livePaths` coverage plus owner-ruled structural splits.

**Why it matters.** Between 2026-11-25 and 2026-12-01, 119 conflict refusals across 87 items cost 7,970 minutes from refusal to next outcome (median 18.8m, p90 64m), with 75 stale-base finishes, 45 post-verify conflicts (19 planned builds restarting at `plan`), 38 post-gate conflicts (median 20 gate minutes each), and 38 shared-document-only conflicts.

**The shape.** Four targeted loop rules ([`D-TCC1`](#D-TCC1)–[`D-TCC4`](#D-TCC4)) closing exact gaps left after `lane_base: "tip"`, `prepareActiveGate`, `livePaths`, and `preRebaseRepairedTrunk`, paired with one open owner question ([`OQ-TCC1`](#OQ-TCC1)).

**Cost.** Zero extra cost on disjoint trunk landings ($O(0)$ per unrelated trunk move); one interim `docs/tillr/roadmap.md` serialization hold on concurrent design stages until [`OQ-TCC1`](#OQ-TCC1) settles.

**Start at [§2](#2-no-last-step-rebase-in-build-or-verify-d-tcc1)** for the four decisions, [§6](#6-audit-against-landing-principles) for the principles audit, and [§7](#7-follow-up-build-items) for the build items.

**Needs your ruling:** [`OQ-TCC1`](#OQ-TCC1) (alongside [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1) for [`tillr-utility-contracts.md`](./tillr-utility-contracts.md)).

**Reads with:** [`landing-principles.md`](./landing-principles.md) (the eighteen standing principles), [`tillr-conflict-avoidance-and-repair.md`](./tillr-conflict-avoidance-and-repair.md) (prior 2026-11-25 conflict audit and [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)–[`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3)), [`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md) (`livePaths` and `D-SPS1`–`D-SPS9`), [`tillr-verifier-judgment-across-rebase.md`](./tillr-verifier-judgment-across-rebase.md) (Principle 18 carry-over), and [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) (why raw worker `git rebase` causes `base_sha` drift).

---

## 1. The 2026-12-01 measurement reconciled against `HEAD`

Between 2026-11-25 and 2026-12-01, the store and `git log` recorded **119 conflict refusals across 87 items**:

- **Total delay:** refusal to the item's next outcome took a median of **18.8 minutes** (90th percentile **64 minutes**, total **7,970 minutes**). When a repair run was given, it took a median of **6 minutes**.
- **Stale bases (75 conflicts):** every conflicting trunk commit had already landed before the agent run ended (median base age **72 minutes**, **7 trunk commits** behind).
- **Post-verify conflicts and restarts (45 / 39 / 19):** **45** conflicts hit a candidate whose `verify` had already passed. **39** conflicts received no `-cfix` repair run; all **19** of those refused at `verify` in a planned build restarted at `plan`.
- **Post-gate conflicts (38):** **38** conflicts arrived after the gate had passed, discarding a median of **20 gate minutes** each.
- **Shared documents (38):** **38** conflicts touched shared documents only — led by [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (**13**), [`docs/reference/gate.md`](../reference/gate.md) (**11**), and [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (**10**).
- **Pack mirrors (28):** **28** conflicts included pack mirror paths, and **none** were mirror-only.

Several conflict-reduction mechanisms landed *during* that seven-day window (`lane_base: "tip"` in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json), `prepareActiveGate` and `checkActiveGatesOnTrunkMove` in [`gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go), `livePaths` in [`pathclaims.go`](../../tools/tillr-drain/internal/pathclaims/pathclaims.go), overlap-triggered `preRebaseRepairedTrunk` in [`trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go), and `TILLR_GO_VERDICTS_IN`/`OUT` plus incremental package verdict flushing in [`change_gate.go`](../../tools/tillr-gate/change_gate.go) and [`runner.go`](../../tools/tillr-gate/goaffected/runner.go)). Even at `2dc82b3127f0`, however, four specific gaps remain live in the tree and explain the measured losses without repeating anything [`landing-principles.md`](./landing-principles.md) already settles:

1. **No `conflictBuildReturn` path for land-coordinator conflict returns:** When `l.isLandCoordinatorActive()` is true in [`conflict.go`](../../tools/tillr-drain/drain/conflict.go), `conflictFix` never launches `-cfix`; it records `RefusalConflict` (`FixRunID: ""`) and returns the item to the planner. In [`plan.go`](../../tools/tillr-drain/drain/plan.go), `verifyBuildReturn`, `verifyNoVerdictReturn`, `pieceScopeReturn`, and `gateBuildReturn` retain the workflow graph when a worker session cannot be resumed, but `RefusalConflict` is absent — so planned builds fall back to `resumeNode = 0` (`plan`).
2. **No pre-verify `merge-tree` check and no detached-gate re-registration on restart:** `prepareActiveGate` runs only *after* `verify` finishes, and in-memory `l.activeGates` is empty after a loop roll even when a detached gate is reattached.
3. **Go package verdicts are not inherited across non-`-cfix` conflict returns:** `LoadPriorRunVerdicts` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) reads predecessor runs only for `-cfix` run IDs, so land-coordinator conflict returns (`ReasonReturned`, ordinary attempt IDs) discard prior passing Go package digests.
4. **Undeclared secondary edits to shared documents bypass `livePaths` and hit single-file append tails:** `StaticDocPaths` does not claim [`docs/tillr/roadmap.md`](../tillr/roadmap.md) on design stages, build/design runs edit [`docs/reference/gate.md`](../reference/gate.md) and [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) without claiming them up front, and Principle 18 carry-over (`RebasePreservesTree` in [`tillr-verifier-judgment-across-rebase.md`](./tillr-verifier-judgment-across-rebase.md)) is not yet built (`rg -n 'JudgedBase|RebasePreservesTree' tools/` returns nothing).

---

## 2. No last-step rebase in `build` or `verify` (`D-TCC1`)

**Decision ([`D-TCC1`](#D-TCC1), designer's decision from an operator request of 2026-12-01; the owner may overturn it):** Neither a `build` run nor a `verify` run brings its lane up to the trunk as its last step.

### 2.1 Why a last-step rebase fails the trunk-activity rule

[Landing Principles §2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once) (owner ruling [`D-GR2`](../reference/gate.md#D-GR2)) state the polarity test: *a mechanism whose cost rises with trunk activity is pointed the wrong way*. An unconditional last-step rebase inside `build` or `verify` fails that test on three counts:

1. **Cost rises linearly with unrelated trunk velocity.** At ten or twenty concurrent lanes, `main` moves during almost every 30-to-70-minute build or verify run. Re-applying a lane onto `main` at the end of every run touches working-tree files and commit history even when 100% of intervening trunk commits touched disjoint files, invalidating local Go build and test caches and forcing re-verification proportional to sibling throughput.
2. **Violates `verify`'s read-only contract and causes `base_sha` drift on `build`.** In [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json), `verify` is `access: "read_only"`; mutating the branch during `verify` breaks its read-only boundary and alters the exact commit it just judged. On `build`, raw worker `git rebase` without atomically advancing `<lane>/base_sha` causes `base_sha` drift (already diagnosed in [`tillr-green-trunk-worker-rebase.md` §4.1](./tillr-green-trunk-worker-rebase.md#41-why-raw-git-rebase-by-a-worker-is-unsafe-today)), causing `Trunk.Squash` and `change-gate` to replay intervening sibling commits as the worker's own diff.
3. **Duplicates what `Trunk.Squash` and overlap-triggered loop rebases already do at $O(0)$ cost on disjoint landings.** `Trunk.Squash` in [`trunk.go`](../../tools/tillr-land/land/trunk.go) already three-way merges `base_sha..head_sha` onto a moved tip with no working tree and no second gate ([§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)).

### 2.2 How stale-base conflicts are cut without rising with trunk activity

Instead of an unconditional last-step rebase, stale bases are addressed only when trunk actually touched the candidate's files or broke mergeability — costing **$O(0)$ LLM turns and zero rebases on disjoint trunk landings**:

- **Before dispatch (already built):** `lane_base: "tip"` ([`D-GR55`](../reference/gate.md#D-GR55)) and first-write base refresh (`D-SPS4`) start every writing stage on the current tip, and `livePaths` ([`D-SPS1`](./tillr-shared-path-serialization.md#D-SPS1)) holds a second writer on the same file until the first lands.
- **Before `verify` starts (net-new, `TCC-B2`):** Run one worktree-free `git merge-tree --write-tree --merge-base=<base_sha> <trunk_tip> <head_sha>` (`checkTrunkSquashConflict` in [`gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go)) when a candidate finishes writing and before `verify` is dispatched. If trunk moved on disjoint files or merged cleanly, `verify` runs unchanged with zero rebase cost; if mergeability is already broken, the candidate routes immediately to in-place conflict repair ([§3](#3-post-verify-conflicts-repair-in-place-never-restart-at-plan-d-tcc2)) instead of spending a `verify` run on an unmergeable tree.
- **Before the gate starts (built + unbuilt sibling):** `preRebaseRepairedTrunk` in [`trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) already rebases cleanly only when a trunk repair is newer than `base_sha` or `pathclaims.TrunkOverlaps` finds exact-path overlap. Landing [`tillr-verifier-judgment-across-rebase.md`](./tillr-verifier-judgment-across-rebase.md) (`D-VJR1`/`D-VJR2`, [Principle 18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)) ensures that clean loop rebase never triggers a second verifier run.
- **Mid-run during long builds (ordered sibling):** Path-filtered turn-gap notices (`<lane>/trunk-overlap.json`, `s5` in [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md) ordered after [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) and [`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3)) notify a running worker only when `changed_paths ∩ lane_touched != ∅`.

**Forbidden behavior:** Neither `build` nor `verify` may run `git rebase` onto `main` as a default last step, and no loop hook may rebase a candidate whose `base_sha..trunk_tip` diff has zero path overlap and no newer recorded trunk repair.

---

## 3. Post-verify conflicts: repair in place, never restart at `plan` (`D-TCC2`)

**Decision ([`D-TCC2`](#D-TCC2), designer's decision from an operator request of 2026-12-01; the owner may overturn it):** A conflict on a candidate that already passed `verify` performs an **in-place repair on the verified candidate** — never a restart at `plan`. Restarting the workflow from `plan` occurs **only** on a second identical conflict in the same retry cycle, as owner ruling `D-JL12` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#decision-ledger), `restartConflicted` in [`conflict_restart.go`](../../tools/tillr-drain/drain/conflict_restart.go)) already settles.

### 3.1 Why 19 planned-build conflicts at `verify` restarted at `plan`

Tracing `HEAD` (`2dc82b3127f0`) isolates the exact defect behind the 39 conflicts with no `-cfix` run and the 19 `verify`-stage restarts:

1. In [`conflict.go`](../../tools/tillr-drain/drain/conflict.go), when the standalone land coordinator is active (`l.isLandCoordinatorActive()`, started in [`loop.go`](../../tools/tillr-drain/drain/loop.go)), `conflictFix` deliberately avoids running a synchronous repair inside landing. It pins `refs/tillr/runs/<run_id>`, records a `drain.refusal` with `Step: RefusalConflict` and `FixRunID: ""`, and returns the item to the scheduling pass (`ReasonReturned`).
2. On the next pass, [`plan.go`](../../tools/tillr-drain/drain/plan.go) tries to retain the workflow graph for `e := p.returnedEnding(item.ItemID)`. First it checks whether the exact worker session can resume (`workerSessionReason == "resumed-worker"`). When it cannot (a completed `verify` stage, a non-resumable backend, or a released lane), [`plan.go`](../../tools/tillr-drain/drain/plan.go) falls back to `verifyBuildReturn(e)`, `verifyNoVerdictReturn(e)`, `pieceScopeReturn(e)`, and `gateBuildReturn(e)` (with `buildStageForGateReturn` in [`worker_session.go`](../../tools/tillr-drain/drain/worker_session.go)).
3. **`RefusalConflict` is missing from those fallback predicates** (and from `freshCandidateReturn` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) and [`worker_session.go`](../../tools/tillr-drain/drain/worker_session.go)). As a result, `retainedGraph` remains `false`, `resumeNode` remains `0`, and `planned-build@v1` restarts from `plan` — discarding a completed plan, build, and passing `verify` even on a first conflict.

### 3.2 Pure decision and effectful shell for post-verify conflict handling

| Conflict class on a verified candidate | Pure decision | Effectful shell | Re-run scope |
| :--- | :--- | :--- | :--- |
| **1. Clean mechanical rebase** (`git merge-tree --write-tree` exits `0`, or mirror-only conflict) | Rebase mechanically onto `trunk_tip`; keep passing `JudgeReceipt` ([Principle 18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree), `D-VJR1`/`D-VJR2`). | Loop creates rebased commit (`RebasedFromHead = H_0`), updates `<lane>/base_sha`, emits `candidate.prepared`, **zero LLM runs**. | **Gate only** (reusing matching Go package digests). |
| **2. First textual conflict on non-mirror paths** (`!e.Restart`) | Repair in place on `trunk_tip` using pinned candidate `refs/tillr/runs/<run_id>` and conflict markers (`conflictBuildReturn`). | Planner retains the workflow graph via `buildStageForConflictReturn` (reusing the warm build session when resumable, else an unscoped `work` stage on the current `trunk_tip`, **never** `plan`), passing conflict paths, markers, and the pinned candidate ref. | **In-place repair -> `verify` -> gate** (worker authored a new commit per [`D-DR8`](./tillr-diff-review.md#D-DR8); gate reuses unchanged Go package digests). |
| **3. Second identical conflict in the same retry cycle** (`conflictRepeatsIn` -> `e.Restart == true`) | Discard candidate and restart from stage 0 (`D-JL12`). | `restartConflicted` pins the candidate, resets the lane to `trunk_tip`, records `Restart: true`, and planner dispatches stage 0 (`plan`). | Full workflow restart on current trunk. |
| **4. Conflict after a conflict restart** (`cycle.restarted == true`) | Park for the operator (`D-JL12`). | `recordConflict(..., true)` parks the item at examination. | Operator action. |

**Why repair in place is required by the landing principles:** A repair run took a median of **6 minutes** versus **18.8 minutes median / 64 minutes p90** across all conflict recoveries. Restarting at `plan` on a first conflict charges a candidate whose plan and implementation already passed `verify` for unrelated trunk movement ([§5](./landing-principles.md#5-only-verdicts-charge), [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran)), and wastes `plan`, `work`, and `verify` tokens without any verdict saying the plan was wrong.

**Degenerate cases and failure paths:**
- *No `WorkerSession` or missing `Workflow` on `RefusalConflict`:* `buildStageForConflictReturn` falls back to the item's freshly loaded workflow `w` at its unscoped `work` / build stage (just as `buildStageForGateReturn(w, -1)` does for `RefusalGate` in [`plan.go`](../../tools/tillr-drain/drain/plan.go)), never stage `0` (`plan`).
- *Pack-mirror paths present alongside canonical conflicts (28 of 119 conflicts, 0 mirror-only):* `filterMirrorConflictReports` in [`conflict.go`](../../tools/tillr-drain/drain/conflict.go) already strips derived mirror paths from the worker's conflict brief (`MirrorOmitted: true`) so the repair worker reconciles only canonical files and `just pack-sync` / `prepareCandidate` regenerates mirrors. No new mirror mechanism is needed.
- *Unlaunched or interrupted repair:* `refs/tillr/runs/<run_id>` remains pinned until the repair commits, so a crashed repair retries cleanly on the latest trunk without losing the verified candidate.

---

## 4. Pre-gate test-merge and post-gate conflict gaps (`D-TCC3`)

**Decision ([`D-TCC3`](#D-TCC3), designer's decision from an operator request of 2026-12-01; the owner may overturn it):** Yes — every trunk-squashing candidate is test-merged against the trunk tip via worktree-free `git merge-tree --write-tree` before the gate starts and re-checked whenever trunk moves during the gate. **That check is already built on `HEAD`** (`prepareActiveGate` and `checkActiveGatesOnTrunkMove` in [`gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go), called from [`loop.go`](../../tools/tillr-drain/drain/loop.go), [`post_landing.go`](../../tools/tillr-drain/drain/post_landing.go), and [`remote_sync_landing.go`](../../tools/tillr-drain/drain/remote_sync_landing.go)). No second gate queue or global gate lock is added ([§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), owner ruling [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4)).

### 4.1 Why 38 conflicts still happened after the gate passed (and the three gaps to close)

Three concrete causes explain why 38 conflicts still lost a median of 20 gate minutes each despite `prepareActiveGate`:

1. **Historical rollout inside the measurement window:** `prepareActiveGate` (`2c1adc45`) landed on 2026-11-26 and overlap-triggered `preRebaseRepairedTrunk` (`24130a26`) landed on 2026-11-30, after part of the 2026-11-25..12-01 window had already run.
2. **Detached gates across loop restarts and the post-gate landing gap:** When `tillr-drain` rolls and reattaches to an already-running detached gate (`startOrAttachDetachedGate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go)), any gate whose `prepareActiveGate` ran before the roll is absent from the new process's in-memory `l.activeGates` until registered — so `checkActiveGatesOnTrunkMove` cannot cancel it. Separately, once a gate finishes and `unregisterActiveGate(active)` runs, a sibling landing during the brief `scanAndLand` wait can still conflict at `tillr-land`.
3. **Discarded Go package verdicts on land-coordinator conflict returns:** `TILLR_GO_VERDICTS_IN`/`OUT` and incremental flushing in [`runner.go`](../../tools/tillr-gate/goaffected/runner.go) are already built on `HEAD`, **but** `LoadPriorRunVerdicts` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) reads predecessor runs only when `IsCfixRunID(run_id)` is true. Because the active land coordinator returns conflicts as ordinary `ReasonReturned` runs (`run-item-*-a2-n*`, no `-cfix` suffix), the post-repair gate ignores the 20 minutes of passing Go package digests banked by the conflicted run!

### 4.2 Closing the three gaps at $O(0)$ trunk-activity cost

1. **Pre-verify `merge-tree` check (`TCC-B2`):** Run `checkTrunkSquashConflict` once before dispatching `verify`, using the same worktree-free `git merge-tree --write-tree` call. Disjoint trunk moves cost `< 10 ms` and zero rebases; already-broken candidates skip `verify` and go straight to in-place repair ([§3](#3-post-verify-conflicts-repair-in-place-never-restart-at-plan-d-tcc2)).
2. **Re-register detached gates in `l.activeGates` on reattach (`TCC-B2`):** Ensure every reattached detached gate is registered in `l.activeGates` and checked immediately against `l.trunkRef()` so a trunk move during or after a loop roll cancels doomed gates immediately.
3. **Pass prior run verdicts to non-`-cfix` conflict returns (`TCC-B1`):** When `PlanPass` dispatches a `ReasonReturned` run with `Cause == RefusalConflict` (and `!Restart`), pass the conflicted run's `RunID` (or copy/reference its `gate.go-packages.json`) so `MaterializePriorVerdictsIn` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) loads its passing package digests just as it does for `-cfix` runs. Every unaffected Go package whose cryptographic input digest matches on the repaired tree is skipped on re-gate, collapsing a 20-minute post-gate conflict on a shared document to seconds.

**Concurrency and invariants:** `git merge-tree --write-tree` reads immutable Git objects in `l.cfg.Root` with no worktree or index lock, so parallel `prepareActiveGate`, pre-verify checks, and `checkActiveGatesOnTrunkMove` calls never race each other. `struct Loop` gains zero new fields or mutexes (`TestArchitecture`).

---

## 5. Keeping shared documents out of conflicts (`D-TCC4`)

Thirty-eight of the 119 conflicts touched **shared documents only**: [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (13), [`docs/reference/gate.md`](../reference/gate.md) (11), and [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (10).

### 5.1 Why `livePaths` did not prevent them

1. **Undeclared secondary document edits escape dispatch-time `livePaths`.** `StaticDocPaths` in [`pathclaims.go`](../../tools/tillr-drain/internal/pathclaims/pathclaims.go) claims `item.DesignDoc` and `item.BodyRef` for design/docs stages, but **never claims [`docs/tillr/roadmap.md`](../tillr/roadmap.md)** even though the `design` workflow node instructs every new design to append a link to the Icebox! Likewise, build items targeting Go code routinely update a section of [`docs/reference/gate.md`](../reference/gate.md) or a table row in [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) without naming that doc in `write_paths`, so `livePaths` learns about the shared file only *after* both lanes commit (Source 1).
2. **Single-file append tails have the wrong polarity.** Even with perfect `livePaths` claims, forcing every concurrent design to append to the bottom of [`docs/tillr/roadmap.md`](../tillr/roadmap.md), every gate change to append to [`docs/reference/gate.md`](../reference/gate.md) (`## Known gaps`, `## Current values`, `## Why it's this way`), and every utility build to edit [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) creates a global write lock whose contention rises with trunk activity.

### 5.2 Two-layer defense: engineering guard (`D-TCC4`) and owner layout choice

- **Engineering layer (`D-TCC4`, designer's decision from an operator request of 2026-12-01; the owner may overturn it):**
  1. **Claim [`docs/tillr/roadmap.md`](../tillr/roadmap.md) in `StaticDocPaths` for `design` stages (`TCC-B3`)** for as long as the repository's `design` workflow requires design runs to append to the roadmap. This immediately stops concurrent design runs from colliding on the Icebox tail, with zero effect on disjoint build lanes.
  2. **Require `classify` `write_paths` to name secondary shared docs (`TCC-B3`):** Update the `classify` prompt so any item that updates a reference or contract document (such as [`docs/reference/gate.md`](../reference/gate.md) or [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md)) lists that exact file in `write_paths`, allowing `livePaths` to serialize colliding writers before lane allocation.
  3. **Keep exact-file granularity — never directory locks:** Never claim `docs/design/` or `docs/reference/` as prefixes ([`D-SPS2`](./tillr-shared-path-serialization.md#D-SPS2)). Non-overlapping edits to different sections of a shared doc continue to merge cleanly via `Trunk.Squash` or `preRebaseRepairedTrunk` + Principle 18 carry-over.
- **Document-layout layer (owner decision — not guessed here):** Changing repository document layout belongs to the owner ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)).
  - For [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (13 conflicts), [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1) already poses the split into existing `docs/design/tillr-utility-contracts/<utility>.md` files and is linked rather than duplicated.
  - For [`docs/reference/gate.md`](../reference/gate.md) (11 conflicts) and [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (10 conflicts), [`OQ-TCC1`](#OQ-TCC1) asks the owner whether to remove the single-file append tails structurally or keep them as single files serialized by `livePaths`.

---

## 6. Audit against landing principles

| Point | Checked against [`landing-principles.md`](./landing-principles.md) | Result |
| :--- | :--- | :--- |
| **No last-step `build`/`verify` rebase ([`D-TCC1`](#D-TCC1))** | [§2 (*Re-application preserves the change*)](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3 (*Gate what will be the tip, once*)](./landing-principles.md#3-gate-what-will-be-the-tip-once), [`D-GR2`](../reference/gate.md#D-GR2) | **Passes.** Rejects $O(\lambda)$ unconditional rebases; only overlap-triggered loop rebases and `Trunk.Squash` touch moved trunks ($O(0)$ on disjoint landings). |
| **In-place conflict repair after `verify` ([`D-TCC2`](#D-TCC2))** | [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§4](./landing-principles.md#4-every-outcome-is-state-changing), [§5 (*Only verdicts charge*)](./landing-principles.md#5-only-verdicts-charge), [§6 (*A budget escalates*)](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran), [§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree), `D-JL12` | **Passes.** Clean rebases carry passing `JudgeReceipt` ([§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)); first textual conflicts repair in place (no uncounted restart penalty); second identical conflicts still restart via `D-JL12`. |
| **Pre-verify/pre-gate `merge-tree` + verdict inheritance ([`D-TCC3`](#D-TCC3))** | [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§9 (*Fix the machinery*)](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work), [§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4) | **Passes.** Worktree-free $O(1)$ check with no global gate lock; closing detached-gate reattach and non-`-cfix` verdict inheritance prevents wasted gate minutes without slowing disjoint lanes. |
| **Shared-doc `livePaths` coverage + structural split ([`D-TCC4`](#D-TCC4), [`OQ-TCC1`](#OQ-TCC1))** | [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§13 (*A held state names a mover*)](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), [§15 (*Smallest functional change*)](./landing-principles.md#15-land-the-smallest-functional-change), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) | **Passes.** Exact-file `ReasonPathHeld` names an active mover ([§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)); structural splits remove the single-file bottleneck permanently once ruled by the owner ([`OQ-TCC1`](#OQ-TCC1), [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)). |

---

## 7. Follow-up build items

### 7.1 Net-new build items from this design

1. **`TCC-B1` — In-place conflict repair for workflow candidates and non-`-cfix` Go verdict inheritance (unblocked):**
   - Add `conflictBuildReturn(e)` and `buildStageForConflictReturn` in [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go), [`plan.go`](../../tools/tillr-drain/drain/plan.go), and [`loop.go`](../../tools/tillr-drain/drain/loop.go) so a first `RefusalConflict` (`!e.Restart`) retains the workflow graph at its build stage with the pinned candidate and conflict markers instead of restarting `planned-build@v1` at `plan`.
   - Pass the conflicted run's `gate.go-packages.json` into `MaterializePriorVerdictsIn` ([`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go)) for `RefusalConflict` returned runs even when the run ID has no `-cfix` suffix.
   - *Done looks like:* a `planned-build@v1` candidate that passes `verify` and conflicts under the active land coordinator dispatches directly to an in-place build repair (never `plan`) and reuses unchanged Go package digests on re-gate; a second identical conflict still restarts at `plan` (`D-JL12`).
2. **`TCC-B2` — Pre-verify `merge-tree` check and detached-gate `activeGates` re-registration (unblocked):**
   - Run `checkTrunkSquashConflict` before dispatching `verify` so an already-conflicted candidate enters in-place repair before paying for `verify`.
   - Re-register reattached detached gates in `l.activeGates` during `startOrAttachDetachedGate` and immediately check against `l.trunkRef()`.
   - *Done looks like:* a candidate whose base conflicted before `verify` starts never launches a `verify` run, and a detached gate surviving a loop restart cancels immediately when a landing breaks its mergeability.
3. **`TCC-B3` — Shared-document `livePaths` claim coverage (unblocked, interim guard):**
   - Include [`docs/tillr/roadmap.md`](../tillr/roadmap.md) in `StaticDocPaths` ([`pathclaims.go`](../../tools/tillr-drain/internal/pathclaims/pathclaims.go)) for `design` stages while the design workflow requires Icebox links, and update the `classify` prompt to include secondary reference/contract docs in `write_paths`.
   - *Done looks like:* two concurrent design items serialize on [`docs/tillr/roadmap.md`](../tillr/roadmap.md) via `ReasonPathHeld` instead of colliding at landing, with zero effect on disjoint build items.
4. **`TCC-B4` — Structural split of [`docs/reference/gate.md`](../reference/gate.md) and [`docs/tillr/roadmap.md`](../tillr/roadmap.md) append tails (waits on [`OQ-TCC1`](#OQ-TCC1)):**
   - Execute the owner's chosen layout from [`OQ-TCC1`](#OQ-TCC1), retiring or narrowing `TCC-B3`'s roadmap hold if design runs no longer edit [`docs/tillr/roadmap.md`](../tillr/roadmap.md).

### 7.2 Already-planned unbuilt sibling items (not duplicated here)

- [`tillr-verifier-judgment-across-rebase-plan.md`](./tillr-verifier-judgment-across-rebase-plan.md) (`s1`, `s2`, unblocked): Principle 18 carry-over (`RebasePreservesTree`) across clean loop rebases.
- [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md): `s1` (effective-base detection + clean mechanical rebase with zero LLM turns, unblocked), `s2` (warm-session conflict turns on `footer` sessions + conflict-return dispatch priority, unblocked), `s4` (splitting [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md), waits on [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)), and `s5` (`<lane>/trunk-overlap.json` turn-gap notices, ordered after [`tillr-green-trunk-worker-rebase-plan.md`](./tillr-green-trunk-worker-rebase-plan.md) and waiting on [`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3)).
- [`tillr-green-trunk-worker-rebase-plan.md`](./tillr-green-trunk-worker-rebase-plan.md): `wr1` (preventative `git rebase` lane shim, unblocked) and `wr2`–`wr5` (waiting on [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3)).

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TCC1"></a>`D-TCC1` | **Designer's decision from an operator request (2026-12-01; the owner may overturn it):** Neither `build` nor `verify` brings its lane up to trunk as its last step; unconditional last-step rebases fail the trunk-activity rule ([§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)), violate `verify`'s read-only boundary, and risk `base_sha` drift. Stale bases are handled only on path overlap or broken mergeability (pre-verify `merge-tree`, overlap-triggered `preRebaseRepairedTrunk` + Principle 18 carry-over, and path-filtered turn-gap notices). | 2026-12-01 | [§2](#2-no-last-step-rebase-in-build-or-verify-d-tcc1) | Partial (`preRebaseRepairedTrunk` built; `TCC-B2` and Principle 18 unbuilt) |
| <a id="D-TCC2"></a>`D-TCC2` | **Designer's decision from an operator request (2026-12-01; the owner may overturn it):** A conflict on a candidate that already passed `verify` repairs in place on the verified candidate — mechanically with zero LLM runs and carried-over `JudgeReceipt` when clean ([§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)), or via an in-place `conflictBuildReturn` build stage on the pinned candidate when non-mirror hunks conflict — and never restarts at `plan` on a first conflict. Restart at `plan` remains exclusively for a second identical conflict (`D-JL12`). | 2026-12-01 | [§3](#3-post-verify-conflicts-repair-in-place-never-restart-at-plan-d-tcc2) | No (`TCC-B1`) |
| <a id="D-TCC3"></a>`D-TCC3` | **Designer's decision from an operator request (2026-12-01; the owner may overturn it):** Keep worktree-free pre-gate and mid-gate `git merge-tree --write-tree` (`prepareActiveGate` + `checkActiveGatesOnTrunkMove`) with no global gate lock ([`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4)); extend it with a pre-verify `merge-tree` check, detached-gate re-registration in `l.activeGates` on loop restart, and Go package verdict inheritance across non-`-cfix` `RefusalConflict` returns. | 2026-12-01 | [§4](#4-pre-gate-test-merge-and-post-gate-conflict-gaps-d-tcc3) | Partial (`prepareActiveGate` and `-cfix` verdicts built; `TCC-B1`/`TCC-B2` unbuilt) |
| <a id="D-TCC4"></a>`D-TCC4` | **Designer's decision from an operator request (2026-12-01; the owner may overturn it):** Claim [`docs/tillr/roadmap.md`](../tillr/roadmap.md) in `StaticDocPaths` on `design` stages while design runs edit the roadmap, require `classify` `write_paths` to list secondary shared reference/contract docs, and keep exact-file `livePaths` granularity (never directory locks), paired with owner layout choices in [`OQ-TCC1`](#OQ-TCC1) and [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1). | 2026-12-01 | [§5](#5-keeping-shared-documents-out-of-conflicts-d-tcc4) | No (`TCC-B3`) |

---

## Open Questions

1. 💬 **OQ-TCC1: How should [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (10 conflicts) and [`docs/reference/gate.md`](../reference/gate.md) (11 conflicts) stay out of shared-document conflicts?**

   Concurrent design runs collide on the Icebox tail of [`docs/tillr/roadmap.md`](../tillr/roadmap.md), and unrelated gate changes collide on the shared decision/gap tables of [`docs/reference/gate.md`](../reference/gate.md). (The third hotspot, [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md), is already posed in [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1).)

   - **A — Decouple roadmap links and split gate ledgers:** Stop requiring design runs to append to [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (route new designs via a periodic reconciliation or owner placement), and split [`docs/reference/gate.md`](../reference/gate.md)'s volatile gap/decision tables into topic-scoped files under `docs/reference/gate/`.
   - **B — Keep both as single files, serialized by `livePaths`:** Claim [`docs/tillr/roadmap.md`](../tillr/roadmap.md) on every design stage and [`docs/reference/gate.md`](../reference/gate.md) via `classify` `write_paths`, accepting serialized waits.
   - **C — Decouple [`docs/tillr/roadmap.md`](../tillr/roadmap.md) only; keep [`docs/reference/gate.md`](../reference/gate.md) as one file serialized by `livePaths`.**

   <!-- vantage: question id=OQ-TCC1 leaning="A — removing single-file append tails eliminates contention as lane count grows instead of serializing unrelated design and gate items in the queue." -->

   _Leaning:_ A — removing single-file append tails eliminates contention as lane count grows instead of serializing unrelated design and gate items in the queue.

   **Answer:**
   > _(empty — fill in when decided)_
