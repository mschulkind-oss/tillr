---
title: "Cutting trunk-conflict cost: stale bases, post-verify repair, pre-gate checks, and shared documents"
status: in-review
stage: DESIGN
updated: 2026-12-02
next: "Build Tasks tcc1 and tcc2 in tillr-trunk-conflict-cost-plan.md (no open-question wait under OQ-PR8, alongside unbuilt s2 in tillr-verifier-judgment-across-rebase-plan.md); the owner rules OQ-TCC1 (Task tcc3, alongside OQ-CAR1) for shared-document layout."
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
summary: "Reconciles the 2026-12-01 measurement (119 conflict refusals across 87 items, 7,970 minutes refusal-to-next-outcome) against HEAD (2127d3a570d1) and the eighteen landing principles. Rejects unconditional last-step build/verify rebases under the trunk-activity rule, requires in-place conflict repair on verified candidates instead of restarting planned builds at plan, extends existing worktree-free pre-gate merge-tree checks to pre-verify plus non-cfix Go verdict inheritance, and separates low-cost conflict recovery from the owner's layout choice (OQ-TCC1) for shared documents after pre-dispatch ReasonPathHeld removal (f2217ef5)."
vantage:
  status-chip: true
---

# Cutting trunk-conflict cost: stale bases, post-verify repair, pre-gate checks, and shared documents

**Status:** 2026-12-02, verified at `2127d3a570d1`. Decisions [`D-TCC1`](#D-TCC1) through [`D-TCC4`](#D-TCC4) in the [Decision Ledger](#decision-ledger) are designer's decisions from a filed operator request that the owner may overturn; repository-layout choices for shared documents stay open in [`OQ-TCC1`](#OQ-TCC1) (and [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)). Companion build plan: [`tillr-trunk-conflict-cost-plan.md`](./tillr-trunk-conflict-cost-plan.md) (Tasks `tcc1`–`tcc2` wait on no open question under [`OQ-PR8`](../tillr/decision-provenance-review.md#decision-ledger); Task `tcc3` waits on [`OQ-TCC1`](#OQ-TCC1)).

> **In short.** Unconditional last-step rebases inside `build` or `verify` fail the trunk-activity rule and are rejected; instead, verified candidates repair conflicts in place rather than restarting at `plan`, existing worktree-free `merge-tree` checks extend to pre-verify with Go package verdict inheritance across non-`-cfix` conflict returns, and shared-document hotspots are absorbed by low-cost mechanical/in-place repair until the owner rules structural splits in [`OQ-TCC1`](#OQ-TCC1).

**Why it matters.** Between 2026-11-25 and 2026-12-01, 119 conflict refusals across 87 items cost 7,970 minutes from refusal to next outcome (median 18.8m, p90 64m), with 75 stale-base finishes, 45 post-verify conflicts (19 planned builds restarting at `plan`), 38 post-gate conflicts (median 20 gate minutes each), and 38 shared-document-only conflicts.

**The shape.** Four targeted loop rules ([`D-TCC1`](#D-TCC1)–[`D-TCC4`](#D-TCC4)) closing the exact gaps remaining after `lane_base: "tip"`, `prepareActiveGate`, `preRebaseRepairedTrunk`, mechanical conflict rebase (`5a25a56e`), and warm footer repair (`1b85946c`), paired with one open owner question ([`OQ-TCC1`](#OQ-TCC1)).

**Cost.** Zero extra cost on disjoint trunk landings ($O(0)$ per unrelated trunk move) and zero pre-dispatch queue holds; shared-document append contention remains until [`OQ-TCC1`](#OQ-TCC1) and [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1) settle.

**Start at [§2](#2-no-last-step-rebase-in-build-or-verify-d-tcc1)** for the four decisions, [§6](#6-audit-against-landing-principles) for the principles audit, and [§7](#7-follow-up-build-items) for the build items.

**Needs your ruling:** [`OQ-TCC1`](#OQ-TCC1) (alongside [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1) for [`tillr-utility-contracts.md`](./tillr-utility-contracts.md)).

**Reads with:** [implementation plan](./tillr-trunk-conflict-cost-plan.md) (Tasks `tcc1`–`tcc2` ready under [`OQ-PR8`](../tillr/decision-provenance-review.md#decision-ledger); `tcc3` held on [`OQ-TCC1`](#OQ-TCC1)), [`landing-principles.md`](./landing-principles.md) (the eighteen standing principles), [`tillr-conflict-avoidance-and-repair.md`](./tillr-conflict-avoidance-and-repair.md) (prior 2026-11-25 conflict audit and [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)–[`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3)), [`tillr-shared-path-serialization.md`](./tillr-shared-path-serialization.md) (first-write base refresh, overlap pre-gate rebase, and removal of pre-dispatch `ReasonPathHeld` in `f2217ef5`), [`tillr-verifier-judgment-across-rebase.md`](./tillr-verifier-judgment-across-rebase.md) (Principle 18 carry-over), and [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) (why raw worker `git rebase` causes `base_sha` drift).

---

## 1. The 2026-12-01 measurement reconciled against `HEAD`

Between 2026-11-25 and 2026-12-01, the store and `git log` recorded **119 conflict refusals across 87 items**:

- **Total delay:** refusal to the item's next outcome took a median of **18.8 minutes** (90th percentile **64 minutes**, total **7,970 minutes**). When a repair run was given, it took a median of **6 minutes**.
- **Stale bases (75 conflicts):** every conflicting trunk commit had already landed before the agent run ended (median base age **72 minutes**, **7 trunk commits** behind).
- **Post-verify conflicts and restarts (45 / 39 / 19):** **45** conflicts hit a candidate whose `verify` had already passed. **39** conflicts received no `-cfix` repair run; all **19** of those refused at `verify` in a planned build restarted at `plan`.
- **Post-gate conflicts (38):** **38** conflicts arrived after the gate had passed, discarding a median of **20 gate minutes** each.
- **Shared documents (38):** **38** conflicts touched shared documents only — led by [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (**13**), [`docs/reference/gate.md`](../reference/gate.md) (**11**), and [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (**10**).
- **Pack mirrors (28):** **28** conflicts included pack mirror paths, and **none** were mirror-only.

Several conflict-reduction mechanisms landed during and after that seven-day window: `lane_base: "tip"` in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json), `prepareActiveGate` and `checkActiveGatesOnTrunkMove` in [`gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go), overlap-triggered `preRebaseRepairedTrunk` in [`trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go), `TILLR_GO_VERDICTS_IN`/`OUT` plus incremental package verdict flushing in [`change_gate.go`](../../tools/tillr-gate/change_gate.go) and [`runner.go`](../../tools/tillr-gate/goaffected/runner.go), clean mechanical conflict rebase with `effectivebase` detection (`5a25a56e`), warm `footer` conflict repair with conflict-return dispatch priority (`1b85946c`), worktree-free `RebasePreservesTree` in [`rebase_preserves.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves.go) (`d90a0b77`), and the preventative `git rebase` lane shim (`b616dbaf`). Separately, `f2217ef5` removed pre-dispatch `ReasonPathHeld` serialization from [`plan.go`](../../tools/tillr-drain/drain/plan.go) and [`blocked.go`](../../tools/tillr-drain/drain/blocked.go) (`livePaths.Contended` has no production callers), and `5e3fe0cd` moved new design links out of the Icebox into active sections of [`docs/tillr/roadmap.md`](../tillr/roadmap.md). Even at `2127d3a570d1`, however, four specific gaps remain live in the tree and explain the remaining measured losses without repeating anything [`landing-principles.md`](./landing-principles.md) already settles:

1. **No `conflictBuildReturn` path for land-coordinator conflict returns (`tcc1`):** When `l.isLandCoordinatorActive()` is true in [`conflict.go`](../../tools/tillr-drain/drain/conflict.go), `conflictFix` never launches `-cfix`; it records `RefusalConflict` (`FixRunID: ""`) and returns the item to the planner. In [`plan.go`](../../tools/tillr-drain/drain/plan.go), `verifyBuildReturn`, `verifyNoVerdictReturn`, `pieceScopeReturn`, `readOnlyBoundaryReturn`, and `gateBuildReturn` retain the workflow graph when a worker session cannot be resumed, but `RefusalConflict` is absent — so planned builds fall back to `resumeNode = 0` (`plan`).
2. **Go package verdicts are not inherited across non-`-cfix` conflict returns (`tcc1`):** `LoadPriorRunVerdicts` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) reads predecessor runs only for `-cfix` run IDs (`IsCfixRunID`), so land-coordinator conflict returns (`ReasonReturned`, ordinary attempt IDs) discard prior passing Go package digests.
3. **No pre-verify `merge-tree` check (`tcc2`):** `prepareActiveGate` runs only *after* `verify` finishes (`workflow_evaluator.go` and `judgeCandidate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) run before `prepareActiveGate`), so an already-conflicted candidate still pays for a `verify` run before conflict repair. (Live detached gates *are* already passed through `prepareActiveGate` on reattach when `!doneGate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go), though no regression test pins that reattach registration yet.)
4. **Shared-document append tails and Principle 18 carry-over remain open ([`OQ-TCC1`](#OQ-TCC1), [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1), sibling `s2`):** With pre-dispatch `ReasonPathHeld` removed (`f2217ef5`), shared-document conflicts on [`docs/tillr/roadmap.md`](../tillr/roadmap.md), [`docs/reference/gate.md`](../reference/gate.md), and [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) are mitigated by mechanical rebase (`5a25a56e`) and warm/in-place repair (`1b85946c`, `tcc1`), while eliminating single-file append tails waits on the owner's layout rulings in [`OQ-TCC1`](#OQ-TCC1) and [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1). Principle 18 `JudgeReceipt` carry-over (`s2` in [`tillr-verifier-judgment-across-rebase-plan.md`](./tillr-verifier-judgment-across-rebase-plan.md)) also remains unbuilt (`rg -n 'JudgedBase|judged_base' tools/` returns nothing).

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

- **Before dispatch (already built):** `lane_base: "tip"` ([`D-GR55`](../reference/gate.md#D-GR55)) and first-write base refresh (`D-SPS4`) start every writing stage on the current tip, and `5a25a56e` mechanically rebases clean conflicts onto trunk with `effectivebase` detection.
- **Before `verify` starts (net-new, `tcc2`):** Run one worktree-free `git merge-tree --write-tree --merge-base=<base_sha> <trunk_tip> <head_sha>` (`checkTrunkSquashConflict` in [`gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go)) when a candidate finishes writing and before `verify` is dispatched (`workflow_evaluator.go` and `judgeCandidate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go)). If trunk moved on disjoint files or merged cleanly, `verify` runs unchanged with zero rebase cost; if mergeability is already broken, the candidate routes immediately to in-place conflict repair ([§3](#3-post-verify-conflicts-repair-in-place-never-restart-at-plan-d-tcc2)) instead of spending a `verify` run on an unmergeable tree.
- **Before the gate starts (built + unbuilt sibling `s2`):** `preRebaseRepairedTrunk` in [`trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) already rebases cleanly only when a trunk repair is newer than `base_sha` or `pathclaims.TrunkOverlaps` finds exact-path overlap, and `RebasePreservesTree` (`s1` of [`tillr-verifier-judgment-across-rebase-plan.md`](./tillr-verifier-judgment-across-rebase-plan.md)) landed in `d90a0b77`. Landing `s2` (`JudgeReceipt` carry-over in [`judge.go`](../../tools/tillr-drain/drain/judge.go), [Principle 18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)) ensures that clean loop rebase never triggers a second verifier run.
- **Mid-run during long builds (ordered sibling):** Path-filtered turn-gap notices (`<lane>/trunk-overlap.json`, `s5` in [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md) ordered after [`tillr-green-trunk-worker-rebase.md`](./tillr-green-trunk-worker-rebase.md) and [`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3)) notify a running worker only when `changed_paths ∩ lane_touched != ∅`.

**Forbidden behavior:** Neither `build` nor `verify` may run `git rebase` onto `main` as a default last step, and no loop hook may rebase a candidate whose `base_sha..trunk_tip` diff has zero path overlap and no newer recorded trunk repair.

---

## 3. Post-verify conflicts: repair in place, never restart at `plan` (`D-TCC2`)

**Decision ([`D-TCC2`](#D-TCC2), designer's decision from an operator request of 2026-12-01; the owner may overturn it):** A conflict on a candidate that already passed `verify` performs an **in-place repair on the verified candidate** — never a restart at `plan`. Restarting the workflow from `plan` occurs **only** on a second identical conflict in the same retry cycle, as owner ruling `D-JL12` ([`tillr-judge-and-lifecycle.md`](./tillr-judge-and-lifecycle.md#decision-ledger), `restartConflicted` in [`conflict_restart.go`](../../tools/tillr-drain/drain/conflict_restart.go)) already settles.

### 3.1 Why 19 planned-build conflicts at `verify` restarted at `plan`

Tracing `HEAD` (`2127d3a570d1`) isolates the exact defect behind the 39 conflicts with no `-cfix` run and the 19 `verify`-stage restarts (even after `5a25a56e` landed clean mechanical rebase and `1b85946c` landed warm `footer` conflict repair with conflict-return dispatch priority):

1. In [`conflict.go`](../../tools/tillr-drain/drain/conflict.go), when the standalone land coordinator is active (`l.isLandCoordinatorActive()`, started in [`loop.go`](../../tools/tillr-drain/drain/loop.go)), `conflictFix` deliberately avoids running a synchronous repair inside landing. It pins `refs/tillr/runs/<run_id>`, records a `drain.refusal` with `Step: RefusalConflict` and `FixRunID: ""`, and returns the item to the scheduling pass (`ReasonReturned`).
2. On the next pass, [`plan.go`](../../tools/tillr-drain/drain/plan.go) tries to retain the workflow graph for `e := p.returnedEnding(item.ItemID)`. First it checks whether the exact worker session can resume (`workerSessionReason == "resumed-worker"`). When it cannot (a completed `verify` stage, a non-resumable backend, or a released lane), [`plan.go`](../../tools/tillr-drain/drain/plan.go) falls back to `verifyBuildReturn(e)`, `verifyNoVerdictReturn(e)`, `pieceScopeReturn(e)`, `readOnlyBoundaryReturn(e)`, and `gateBuildReturn(e)` (with `buildStageForGateReturn` in [`worker_session.go`](../../tools/tillr-drain/drain/worker_session.go)).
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

### 4.1 Why 38 conflicts still happened after the gate passed (and the remaining gaps to close)

Three concrete causes explain why 38 conflicts still lost a median of 20 gate minutes each despite `prepareActiveGate`:

1. **Historical rollout inside the measurement window:** `prepareActiveGate` (`2c1adc45`) landed on 2026-11-26 and overlap-triggered `preRebaseRepairedTrunk` (`24130a26`) landed on 2026-11-30, after part of the 2026-11-25..12-01 window had already run.
2. **Pre-verify blind spot and post-gate landing gap:** `prepareActiveGate` runs only *after* `verify` finishes (`workflow_evaluator.go` and `judgeCandidate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) run before `prepareActiveGate`). Once a gate finishes and `unregisterActiveGate(active)` runs, a sibling landing during the brief `scanAndLand` wait can still conflict at `tillr-land`. (On `HEAD`, `verifyStepOnce` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) already calls `prepareActiveGate` for live detached gates when `!doneGate` on reattach, registering them in `l.activeGates` and stopping them immediately if they already conflict.)
3. **Discarded Go package verdicts on land-coordinator conflict returns:** `TILLR_GO_VERDICTS_IN`/`OUT` and incremental flushing in [`runner.go`](../../tools/tillr-gate/goaffected/runner.go) are already built on `HEAD`, **but** `LoadPriorRunVerdicts` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) reads predecessor runs only when `IsCfixRunID(run_id)` is true. Because the active land coordinator returns conflicts as ordinary `ReasonReturned` runs (`run-item-*-a2-n*`, no `-cfix` suffix), the post-repair gate ignores the 20 minutes of passing Go package digests banked by the conflicted run.

### 4.2 Closing the gaps at $O(0)$ trunk-activity cost

1. **Pre-verify `merge-tree` check (`tcc2`):** Run `checkTrunkSquashConflict` once before dispatching `verify` (`workflow_evaluator.go` and `judgeCandidate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go)), using the same worktree-free `git merge-tree --write-tree` call. Disjoint trunk moves cost `< 10 ms` and zero rebases; already-broken candidates skip `verify` and go straight to in-place repair ([§3](#3-post-verify-conflicts-repair-in-place-never-restart-at-plan-d-tcc2)). Pin the existing live detached-gate reattach registration and conflict cancellation in `l.activeGates` with a regression test in [`gate_conflict_test.go`](../../tools/tillr-drain/drain/gate_conflict_test.go).
2. **Pass prior run verdicts to non-`-cfix` conflict returns (`tcc1`):** When `PlanPass` dispatches a `ReasonReturned` run with `Cause == RefusalConflict` (and `!Restart`), pass the conflicted run's `RunID` (or copy/reference its `gate.go-packages.json`) so `MaterializePriorVerdictsIn` in [`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go) loads its passing package digests just as it does for `-cfix` runs. Every unaffected Go package whose cryptographic input digest matches on the repaired tree is skipped on re-gate, collapsing a 20-minute post-gate conflict on a shared document to seconds.

**Concurrency and invariants:** `git merge-tree --write-tree` reads immutable Git objects in `l.cfg.Root` with no worktree or index lock, so parallel `prepareActiveGate`, pre-verify checks, and `checkActiveGatesOnTrunkMove` calls never race each other. `struct Loop` gains zero new fields or mutexes (`TestArchitecture`).

---

## 5. Keeping shared documents out of conflicts (`D-TCC4`)

Thirty-eight of the 119 conflicts touched **shared documents only**: [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (13), [`docs/reference/gate.md`](../reference/gate.md) (11), and [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (10).

### 5.1 Why single-file append tails collide under parallel lanes

1. **Single-file append tails have the wrong polarity.** Forcing concurrent designs to append to the same active section of [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (after `5e3fe0cd` moved new design links out of the Icebox into active sections), every gate change to append to [`docs/reference/gate.md`](../reference/gate.md) (`## Known gaps`, `## Current values`, `## Why it's this way`), and every utility build to edit [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) creates a shared write hotspot whose contention rises with trunk activity.
2. **Pre-dispatch `ReasonPathHeld` serialization is no longer in the loop (`f2217ef5`).** Commit `f2217ef5` removed pre-dispatch `ReasonPathHeld` holds from [`plan.go`](../../tools/tillr-drain/drain/plan.go) and [`blocked.go`](../../tools/tillr-drain/drain/blocked.go) (`livePaths.Contended` has no production callers on `HEAD`). Adding [`docs/tillr/roadmap.md`](../tillr/roadmap.md) to `StaticDocPaths` or naming secondary docs in `classify` `write_paths` therefore has zero dispatch-time serialization effect today — the earlier `TCC-B3` sketch is retired rather than built as dead wiring.

### 5.2 Two-layer defense: low-cost recovery (`D-TCC4`) and owner layout choice

- **Engineering layer (`D-TCC4`, designer's decision from an operator request of 2026-12-01, refreshed 2026-12-02 after `f2217ef5`; the owner may overturn it):**
  1. **Absorb shared-doc conflicts without queue locks or directory holds:** Rely on landed clean mechanical rebase (`5a25a56e`), warm `footer` repair (`1b85946c`), in-place repair plus non-`-cfix` Go verdict inheritance (`tcc1`), and pre-verify `merge-tree` (`tcc2`) — never directory prefix locks ([`D-SPS2`](./tillr-shared-path-serialization.md#D-SPS2)) and no revived pre-dispatch `ReasonPathHeld` hold unless the owner asks for one. Non-overlapping edits to different sections of a shared doc merge cleanly via `Trunk.Squash` or mechanical rebase + Principle 18 carry-over.
- **Document-layout layer (owner decision — not guessed here):** Changing repository document layout belongs to the owner ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)).
  - For [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md) (13 conflicts), [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1) already poses the split into existing `docs/design/tillr-utility-contracts/<utility>.md` files and is linked rather than duplicated.
  - For [`docs/reference/gate.md`](../reference/gate.md) (11 conflicts) and [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (10 conflicts), [`OQ-TCC1`](#OQ-TCC1) asks the owner whether to remove the single-file append tails structurally or keep them as single files relying on low-cost conflict recovery.

---

## 6. Audit against landing principles

| Point | Checked against [`landing-principles.md`](./landing-principles.md) | Result |
| :--- | :--- | :--- |
| **No last-step `build`/`verify` rebase ([`D-TCC1`](#D-TCC1))** | [§2 (*Re-application preserves the change*)](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3 (*Gate what will be the tip, once*)](./landing-principles.md#3-gate-what-will-be-the-tip-once), [`D-GR2`](../reference/gate.md#D-GR2) | **Passes.** Rejects $O(\lambda)$ unconditional rebases; only overlap-triggered loop rebases, mechanical conflict rebases (`5a25a56e`), and `Trunk.Squash` touch moved trunks ($O(0)$ on disjoint landings). |
| **In-place conflict repair after `verify` ([`D-TCC2`](#D-TCC2))** | [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§4](./landing-principles.md#4-every-outcome-is-state-changing), [§5 (*Only verdicts charge*)](./landing-principles.md#5-only-verdicts-charge), [§6 (*A budget escalates*)](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran), [§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree), `D-JL12` | **Passes.** Clean rebases carry passing `JudgeReceipt` ([§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)); first textual conflicts repair in place (no uncounted restart penalty); second identical conflicts still restart via `D-JL12`. |
| **Pre-verify/pre-gate `merge-tree` + verdict inheritance ([`D-TCC3`](#D-TCC3))** | [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§9 (*Fix the machinery*)](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work), [§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4) | **Passes.** Worktree-free $O(1)$ check with no global gate lock; pre-verify `merge-tree` and non-`-cfix` verdict inheritance prevent wasted `verify` and gate minutes without slowing disjoint lanes. |
| **Low-cost shared-doc recovery + structural split ([`D-TCC4`](#D-TCC4), [`OQ-TCC1`](#OQ-TCC1))** | [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§15 (*Smallest functional change*)](./landing-principles.md#15-land-the-smallest-functional-change), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) | **Passes.** Zero pre-dispatch queue holds; structural splits remove the single-file bottleneck permanently once ruled by the owner ([`OQ-TCC1`](#OQ-TCC1), [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)). |

---

## 7. Follow-up build items

### 7.1 Net-new build items in [`tillr-trunk-conflict-cost-plan.md`](./tillr-trunk-conflict-cost-plan.md)

1. **`tcc1` — In-place conflict repair for workflow candidates and non-`-cfix` Go verdict inheritance (unblocked):**
   - Add `conflictBuildReturn(e)` and `buildStageForConflictReturn` in [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go), [`plan.go`](../../tools/tillr-drain/drain/plan.go), [`returned.go`](../../tools/tillr-drain/drain/returned.go), and [`loop.go`](../../tools/tillr-drain/drain/loop.go) so a first `RefusalConflict` (`!e.Restart`) retains the workflow graph at its build stage with the pinned candidate and conflict markers instead of restarting `planned-build@v1` at `plan`.
   - Pass the conflicted run's `gate.go-packages.json` into `MaterializePriorVerdictsIn` ([`verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go)) for `RefusalConflict` returned runs even when the run ID has no `-cfix` suffix.
   - *Done looks like:* a `planned-build@v1` candidate that passes `verify` and conflicts under the active land coordinator dispatches directly to an in-place build repair (never `plan`) and reuses unchanged Go package digests on re-gate; a second identical conflict still restarts at `plan` (`D-JL12`).
2. **`tcc2` — Pre-verify `merge-tree` check and detached-gate reattach regression test (unblocked):**
   - Run `checkTrunkSquashConflict` before dispatching `verify` (`workflow_evaluator.go` and `judgeCandidate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go)) so an already-conflicted candidate enters in-place repair before paying for `verify`.
   - Add a focused regression test in [`gate_conflict_test.go`](../../tools/tillr-drain/drain/gate_conflict_test.go) pinning that a reattached live detached gate (`liveGate && !doneGate`) registers in `l.activeGates` via `prepareActiveGate` and cancels immediately when a landing breaks its mergeability.
   - *Done looks like:* a candidate whose base conflicted before `verify` starts never launches a `verify` run, and live detached-gate reattach conflict cancellation is pinned by test.
3. **`tcc3` — Structural split of [`docs/reference/gate.md`](../reference/gate.md) and [`docs/tillr/roadmap.md`](../tillr/roadmap.md) append tails (waits on [`OQ-TCC1`](#OQ-TCC1)):**
   - Execute the owner's chosen layout from [`OQ-TCC1`](#OQ-TCC1) (cancelled under Option B).

*(Earlier sketch `TCC-B3` — adding [`docs/tillr/roadmap.md`](../tillr/roadmap.md) to `StaticDocPaths` and secondary docs to `classify` `write_paths` for `ReasonPathHeld` serialization — is retired after `f2217ef5` removed pre-dispatch `ReasonPathHeld` holds.)*

### 7.2 Already-planned sibling items (not duplicated here)

- [`tillr-verifier-judgment-across-rebase-plan.md`](./tillr-verifier-judgment-across-rebase-plan.md): `s1` (`RebasePreservesTree`, **landed** in `d90a0b77`); `s2` (`JudgeReceipt` carry-over across clean loop rebases, unblocked).
- [`tillr-conflict-avoidance-and-repair-plan.md`](./tillr-conflict-avoidance-and-repair-plan.md): `s1` (effective-base detection + clean mechanical rebase, **landed** in `5a25a56e`), `s2` (warm-session `footer` conflict turns + conflict-return dispatch priority, **landed** in `1b85946c`), `s3` (Go package verdict reuse + incremental flushing, **landed** in `d41e0ecc`), `s4` (splitting [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md), waits on [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1)), and `s5` (`<lane>/trunk-overlap.json` turn-gap notices, ordered after [`tillr-green-trunk-worker-rebase-plan.md`](./tillr-green-trunk-worker-rebase-plan.md) and waiting on [`OQ-CAR3`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR3)).
- [`tillr-green-trunk-worker-rebase-plan.md`](./tillr-green-trunk-worker-rebase-plan.md): `wr1` (preventative `git rebase` lane shim, **landed** in `b616dbaf`) and `wr2`–`wr5` (waiting on [`OQ-WR1`](./tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](./tillr-green-trunk-worker-rebase.md#OQ-WR3)).

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TCC1"></a>`D-TCC1` | **Designer's decision from an operator request (2026-12-01; the owner may overturn it):** Neither `build` nor `verify` brings its lane up to trunk as its last step; unconditional last-step rebases fail the trunk-activity rule ([§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)), violate `verify`'s read-only boundary, and risk `base_sha` drift. Stale bases are handled only on path overlap or broken mergeability (pre-verify `merge-tree`, overlap-triggered `preRebaseRepairedTrunk`, mechanical conflict rebase `5a25a56e` + Principle 18 carry-over, and path-filtered turn-gap notices). | 2026-12-01 | [§2](#2-no-last-step-rebase-in-build-or-verify-d-tcc1) | Partial (`preRebaseRepairedTrunk`, `5a25a56e`, and `d90a0b77` built; `tcc2` and sibling `s2` unbuilt) |
| <a id="D-TCC2"></a>`D-TCC2` | **Designer's decision from an operator request (2026-12-01; the owner may overturn it):** A conflict on a candidate that already passed `verify` repairs in place on the verified candidate — mechanically with zero LLM runs and carried-over `JudgeReceipt` when clean ([§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)), or via an in-place `conflictBuildReturn` build stage on the pinned candidate when non-mirror hunks conflict — and never restarts at `plan` on a first conflict. Restart at `plan` remains exclusively for a second identical conflict (`D-JL12`). | 2026-12-01 | [§3](#3-post-verify-conflicts-repair-in-place-never-restart-at-plan-d-tcc2) | Partial (`5a25a56e` mechanical rebase and `1b85946c` warm repair built; `tcc1` unbuilt) |
| <a id="D-TCC3"></a>`D-TCC3` | **Designer's decision from an operator request (2026-12-01; the owner may overturn it):** Keep worktree-free pre-gate and mid-gate `git merge-tree --write-tree` (`prepareActiveGate` + `checkActiveGatesOnTrunkMove`) with no global gate lock ([`OQ-GTC4`](./gate-test-capacity.md#OQ-GTC4)); extend it with a pre-verify `merge-tree` check (`tcc2`) and Go package verdict inheritance across non-`-cfix` `RefusalConflict` returns (`tcc1`). | 2026-12-01 | [§4](#4-pre-gate-test-merge-and-post-gate-conflict-gaps-d-tcc3) | Partial (`prepareActiveGate`, live detached-gate reattach, and `-cfix` verdicts built; `tcc1`/`tcc2` unbuilt) |
| <a id="D-TCC4"></a>`D-TCC4` | **Designer's decision from an operator request (2026-12-01, refreshed 2026-12-02 after `f2217ef5`; the owner may overturn it):** Do not add directory locks or dead `StaticDocPaths` serialization after `f2217ef5` removed pre-dispatch `ReasonPathHeld` holds; absorb shared-document conflicts via mechanical rebase (`5a25a56e`), warm/in-place repair (`1b85946c`, `tcc1`), and pre-verify `merge-tree` (`tcc2`), paired with owner layout choices in [`OQ-TCC1`](#OQ-TCC1) and [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1). | 2026-12-02 | [§5](#5-keeping-shared-documents-out-of-conflicts-d-tcc4) | Partial (`5a25a56e` and `1b85946c` built; `tcc1`/`tcc2` unbuilt; `tcc3` waits on [`OQ-TCC1`](#OQ-TCC1)) |

---

## Open Questions

1. 💬 **OQ-TCC1: How should [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (10 conflicts) and [`docs/reference/gate.md`](../reference/gate.md) (11 conflicts) stay out of shared-document conflicts?**

   Concurrent design runs collide on active sections of [`docs/tillr/roadmap.md`](../tillr/roadmap.md), and unrelated gate changes collide on the shared decision/gap tables of [`docs/reference/gate.md`](../reference/gate.md). (The third hotspot, [`docs/design/tillr-utility-contracts.md`](./tillr-utility-contracts.md), is already posed in [`OQ-CAR1`](./tillr-conflict-avoidance-and-repair.md#OQ-CAR1).)

   - **A — Decouple roadmap links and split gate ledgers:** Stop requiring design runs to edit [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (route new designs via periodic reconciliation or owner placement), and split [`docs/reference/gate.md`](../reference/gate.md)'s volatile gap/decision tables into topic-scoped files under `docs/reference/gate/`.
   - **B — Keep both as single files:** Rely on mechanical rebase and in-place conflict repair with no layout change.
   - **C — Decouple [`docs/tillr/roadmap.md`](../tillr/roadmap.md) only; keep [`docs/reference/gate.md`](../reference/gate.md) as one file.**

   <!-- vantage: question id=OQ-TCC1 leaning="A — removing single-file append tails eliminates contention as lane count grows instead of paying repeated conflict repairs on unrelated design and gate items." -->

   _Leaning:_ A — removing single-file append tails eliminates contention as lane count grows instead of paying repeated conflict repairs on unrelated design and gate items.

   **Answer:**
   > _(empty — fill in when decided)_
