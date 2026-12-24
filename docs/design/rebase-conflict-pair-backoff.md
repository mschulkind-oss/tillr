---
title: "Stop repeated rebase conflicts on identical (node_base_sha, trunk_sha) pairs structurally"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-24
tags:
  - tillr
  - drain
  - rebase
  - conflict
  - design
summary: "Adds a cycle-scoped durable structural stop on repeated mechanical rebase conflicts against the exact same (item_id, node_base_sha, trunk_sha) pair across between-node and pre-gate rebase callers: the first conflict routes normally via D-JL12 and D-WR8 while recording rebase_node_base_sha and rebase_trunk_sha on drain.refusal; a second conflict on the same pair in the same retry cycle retires any unlaunched successor and holds cleanly via drain.item-fault (ReasonStageFailed for between-node staging or ReasonSettleFailed for pre-gate/examination) without emitting conflict-owner or adding an arbitrary numeric retry budget."
depends-on:
  - ../reference/tillr-green-trunk-worker-rebase.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/operating-rulings.md
  - ./landing-principles.md
vantage:
  status-chip: true
---

# Stop repeated rebase conflicts on identical `(node_base_sha, trunk_sha)` pairs structurally

**Status:** 2026-12-24. The repeat stop ([`D-RCPB1`](#D-RCPB1) through [`D-RCPB4`](#D-RCPB4)) is in the tree (`bc7a90b8`). [`D-RCPB5`](#D-RCPB5), which removes a false conflict that trips that stop, is decided and not built. The diagnosis in [Section 1](#1-diagnosis-and-ground-truth-on-caa4989e5dfe) describes the tree at `caa4989e5dfe`, before the stop was built. All five are designer's decisions (synthesized from filed requests, standing owner rulings, and the existing [green-trunk rebase](../reference/tillr-green-trunk-worker-rebase.md) and [judge and lifecycle](../reference/tillr-judge-and-lifecycle.md) contracts), not owner rulings; the owner may overturn any of them.

> **In short.** Commits `3417a0e7` and `c8acc567` eliminated the known between-node continuation replay loop by advancing durable lane base files and retiring conflicted unlaunched successors, yet `tools/tillr-drain` still carries no defense-in-depth guard keyed on the exact `(node_base_sha, trunk_sha)` pair that failed `git rebase --onto`. Because `conflictRepeatsIn` in [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go) compares only `ConflictEndingKey` across *distinct* run IDs and `writeConflictRefusal` deduplicates repeated conflict refusals on the same predecessor run ID, any unretired continuation, stale-base restage, or pre-gate replay that re-attempts rebasing the exact same commit `H` onto the exact same target `T` can still loop without tripping `D-JL12`. This design adds a cycle-scoped durable **structural stop on identical repeat**: every `*candidateRebaseConflict` caller passes `RebaseTargetSHA: conflict.Tip` into `routeConflict`; the first conflict on `(item_id, node_base_sha, trunk_sha)` in a retry cycle follows `D-JL12` and `D-WR8` unchanged while stamping `rebase_node_base_sha` and `rebase_trunk_sha` on `RefusalPayload`; a repeated conflict on that exact pair in the same retry cycle halts immediately via `holdRepeatedRebaseConflict`, retiring any unlaunched successor and holding on `ReasonStageFailed` (between-node staging) or `ReasonSettleFailed` (pre-gate/examination) without emitting `conflict-owner` or introducing an arbitrary numeric retry counter.

**Why it matters.** A mechanical `git rebase --onto <trunk_sha> <base>` of an immutable commit `<node_base_sha>` onto an immutable target `<trunk_sha>` is deterministic: once it conflicts, re-running the exact same rebase without changing either SHA can never succeed. Repeating it violates [Landing principles Section 4](./landing-principles.md#4-every-outcome-is-state-changing) (*"A pass may not return a candidate to the queue in the same state, against the same tip, with the same authored tip... A repeat is a defect by definition"*) and wastes drain passes, git I/O, and lane leases until an operator intervenes manually.

**The shape.** Add `RebaseTargetSHA` to `steps.LandOutcome` in [`tools/tillr-drain/internal/steps/land_outcome.go`](../../tools/tillr-drain/internal/steps/land_outcome.go); add `RebaseNodeBaseSHA` and `RebaseTrunkSHA` to `RefusalPayload` in [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go); pass `RebaseTargetSHA` from every `*candidateRebaseConflict` caller (`trunk_repair.go`, `loop.go`, `gate_conflict.go`); check `rebaseConflictPairSeenInCycle` and route repeats to `holdRepeatedRebaseConflict` inside `(*Loop).routeConflict` in [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go); stamp both SHA fields in `recordConflict` and `recordConflictRestart` (including `writeConflictRefusal` when a run hits a new rebase target SHA); and add regression tests in [`tools/tillr-drain/drain/trunk_green_test.go`](../../tools/tillr-drain/drain/trunk_green_test.go).

**Cost.** Zero new hold reasons in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), zero new SQLite tables or event kinds in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), zero new `Loop` struct fields or mutexes, and zero new non-test `.go` files in `tools/tillr-drain/drain/` (keeping `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) green).

**Start at [Section 1](#1-diagnosis-and-ground-truth-on-caa4989e5dfe)** - what `3417a0e7` and `c8acc567` already fixed and the exact gaps that still allow an identical `(node_base_sha, trunk_sha)` pair to loop.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing owner rulings already prune every incompatible option without contradiction:
- [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) (owner ruling, 2026-11-17) and [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) (owner ruling, 2026-11-17: *"No attempt counts, retry budgets or 'exhausted' states."*) prune any arbitrary numeric retry budget (`max_rebase_retries = N`) in favor of a structural stop on identical repeat;
- [Landing principles Section 4](./landing-principles.md#4-every-outcome-is-state-changing) and [Section 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [Operating rulings Section 1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down), and [Operating rulings Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) (owner ruling, 2026-12-19) require circuit breakers that stop unmitigated repeat loops and route tripped breakers to the whale / drain rather than the owner;
- [Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) (owner ruling, 2026-12-19) retire `conflict-owner` and `operator_next`, requiring routine machinery repeat faults to settle through `drain` defect-escalatable holds or `conflict-whale`; and
- [`D-JL12`](../reference/tillr-judge-and-lifecycle.md#D-JL12) (owner ruling, 2026-11-20) remains completely intact for ordinary worker landing conflicts on changed commits or moved trunk tips.

Designer's decisions [`D-RCPB1`](#D-RCPB1)–[`D-RCPB5`](#D-RCPB5) remain open to owner review and overturn.

**Reads with:** [Green-trunk worker notifications and bounded rebase](../reference/tillr-green-trunk-worker-rebase.md), [Judge and lifecycle](../reference/tillr-judge-and-lifecycle.md), [Landing principles](./landing-principles.md), [Operating rulings](../reference/operating-rulings.md), and [Bound consecutive orphaned workflow restarts on `conflict-answer` nodes structurally](./conflict-answer-orphan-restart-bound.md).

---

## 1. Diagnosis and ground truth on `caa4989e5dfe`

Verified directly against [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go), [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go), [`tools/tillr-drain/drain/conflict_restart.go`](../../tools/tillr-drain/drain/conflict_restart.go), [`tools/tillr-drain/drain/unlaunched_claim.go`](../../tools/tillr-drain/drain/unlaunched_claim.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go), [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go), [`tools/tillr-drain/internal/runhistory/returned.go`](../../tools/tillr-drain/internal/runhistory/returned.go), and [`tools/tillr-drain/drain/trunk_green_test.go`](../../tools/tillr-drain/drain/trunk_green_test.go):

1. **Existing between-node protections (`3417a0e7`, `c8acc567`).** `rebaseWorkflowLaneOntoTarget` advances durable lane base files via `recordBetweenNodeBaseFiles(laneDir, decision.LaneID, "", targetSHA, targetSHA)` and clears `spec` continuation fields after calling `routeConflict`; `writeConflictRefusal` calls `retireConflictedSuccessor` even on refusal replay; and `retirePreviouslyRefusedSuccessor` retires persisted `workflow-next-node` continuations whose `NodeBaseSHA` already carries a conflict refusal. `TestBetweenNodeConflictRetiresSuccessorBeforeCollectionAndRedispatch` in [`tools/tillr-drain/drain/trunk_green_test.go`](../../tools/tillr-drain/drain/trunk_green_test.go) pins that happy-path recovery.
2. **Five gaps leave identical `(node_base_sha, trunk_sha)` rebase conflicts unguarded:**
   - **No pair fields on `RefusalPayload`:** `RefusalPayload` ([`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go)) carries `base_sha`, `head_sha`, and `trunk_before`, but `routeConflict` overwrites `landed.TrunkBefore` with a fresh read of `refs/heads/main` (`mainSHA`) rather than the attempted rebase target `c.Tip` (`targetSHA`); `recordConflict(repeated=true)` omits `base_sha` and `head_sha`; and `recordConflictRestart` omits `trunk_before`, `base_sha`, and `head_sha`.
   - **Same-run and empty-key blind spots in `conflictRepeatsIn`:** `RepeatedEnding` ([`tools/tillr-drain/internal/runhistory/returned.go`](../../tools/tillr-drain/internal/runhistory/returned.go)) skips any entry with `earlier.RunID == latest.RunID` and returns `false` whenever `latest.Key == ""`. In `rebaseWorkflowLaneOntoTarget`, repeated staging attempts for an unretired continuation reuse the same predecessor `prevRunID` (`cand.RunID`) and `writeConflictRefusal` returns `nil` without appending a second refusal once `step == RefusalConflict` exists for `prevRunID`.
   - **Non-`workflow-next-node` stale-base callers:** `retirePreviouslyRefusedSuccessor` ([`tools/tillr-drain/drain/unlaunched_claim.go`](../../tools/tillr-drain/drain/unlaunched_claim.go)) guards only `d.Reason == "workflow-next-node" && d.NodeIndex > 0`. Other callers of `rebaseWorkflowLaneOntoTarget` (`advanceStaleWorkflowSpecForLandedBlockers` and `restageRefusedStaleBase` via `advanceStaleSpec`) and pre-gate / examination rebase callers (`preRebaseRepairedTrunk`, `replayOffBaseCandidate`, `rebaseCandidateOntoTip` in `loop.go`, `gate_conflict.go`, and `trunk.go`) have no pair-keyed repeat guard.
   - **Crash window between store write and lane-file write:** `routeConflict` commits the refusal transaction in SQLite before `rebaseWorkflowLaneOntoTarget` writes `item_base_sha` and `base_sha` on disk via `recordBetweenNodeBaseFiles`. A process exit in that window leaves old lane base files beside the recorded refusal.
   - **Meaning of `node_base_sha` vs. `item_base_sha`:** In `rebaseWorkflowLaneOntoTarget`, the git command is `git rebase --onto targetSHA itemBase`, where `itemBase` is the rebase exclusion base (`B`), `targetHead` (`spec.KeptHeadSHA` when non-continuing with a kept head, else `headBefore`, matching `decision.NodeBaseSHA` on sequential continuations) is the conflicting commit `H` (`cand.HeadSHA`), and `targetSHA` (`c.Tip`) is the attempted trunk target `T`.

---

## 2. Pair key and durable recording on `RefusalPayload` (`D-RCPB1`)

All five `*candidateRebaseConflict` callers already converge on `(*Loop).routeConflict` ([`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go)) via either `routeConflict` directly or its wrapper `conflictFix`. Carrying the attempted target SHA on `steps.LandOutcome` and persisting the pair on `drain.refusal` keeps detection durable across drain restarts with zero new tables, event kinds, or `Loop` fields.

1. **Exact pair key `(item_id, node_base_sha, trunk_sha)`:**
   - **`item_id`**: `candidate.ItemID`.
   - **`node_base_sha`**: `candidate.HeadSHA` — the exact conflicting commit `H` whose history failed to rebase (`targetHead` in `rebaseWorkflowLaneOntoTarget`; `candidate.HeadSHA` in `preRebaseRepairedTrunk`, `replayOffBaseCandidate`, and `rebaseCandidateOntoTip`, or `candidate.WorkerHeadSHA` when `rebaseCandidateOntoTip` replayed a non-empty `WorkerHeadSHA`).
   - **`trunk_sha`**: `landed.RebaseTargetSHA` — the exact commit `T` from `candidateRebaseConflict.Tip` (`targetSHA` in `rebaseWorkflowLaneOntoTarget`; `conflict.Tip` in `loop.go` and `gate_conflict.go`), **not** a re-read of `refs/heads/main`.
   - When `landed.RebaseTargetSHA == ""` (ordinary `tillr-land` `squash-conflict` outcomes) or `candidate.HeadSHA == ""`, the pair guard does not apply and `D-JL12` proceeds unchanged.

2. **Schema additions (optional fields only, backwards-compatible):**
   - In [`tools/tillr-drain/internal/steps/land_outcome.go`](../../tools/tillr-drain/internal/steps/land_outcome.go), add `RebaseTargetSHA string` to `LandOutcome`.
   - In [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go), add two optional JSON fields to `RefusalPayload`:
     - `RebaseNodeBaseSHA string` (`json:"rebase_node_base_sha,omitempty"`)
     - `RebaseTrunkSHA string` (`json:"rebase_trunk_sha,omitempty"`)
   - Populate `RebaseTargetSHA: c.Tip` (or `conflict.Tip`) at every `*candidateRebaseConflict` call site that invokes `routeConflict` or `conflictFix`:
     - `(*Loop).rebaseWorkflowLaneOntoTarget` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go);
     - the `replayOffBaseCandidate`, `preRebaseRepairedTrunk`, and propagated base-replay `candidateRebaseConflict` handlers in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go);
     - `(*Loop).handleStaleBaseGate` in [`tools/tillr-drain/drain/gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go).
   - In both `(*Loop).recordConflict` ([`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go)) and `(*Loop).recordConflictRestart` ([`tools/tillr-drain/drain/conflict_restart.go`](../../tools/tillr-drain/drain/conflict_restart.go)), whenever `landed.RebaseTargetSHA != ""` and `candidate.HeadSHA != ""`, stamp `payload.RebaseNodeBaseSHA = candidate.HeadSHA` and `payload.RebaseTrunkSHA = landed.RebaseTargetSHA` (including when `repeated == true` or `Restart == true`).
   - In `(*Loop).writeConflictRefusal` ([`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go)), when `seen > 0 && step == RefusalConflict` and `payload.RebaseNodeBaseSHA != "" && payload.RebaseTrunkSHA != ""`, check whether an earlier `drain.refusal` on `(payload.ItemID, runID)` already recorded that exact `(rebase_node_base_sha, rebase_trunk_sha)` pair; if not (for example, `prevRunID` previously conflicted against an older target `T1` and now conflicts against a new target `T2`), append the `RefusalKind` event so the new pair `(H, T2)` is durably recorded on its first failure and caught on any repeat.

3. **Cycle-scoped durable lookup `(*Loop).rebaseConflictPairSeenInCycle`:**
   - Add `(*Loop).rebaseConflictPairSeenInCycle(ctx, itemID, nodeBaseSHA, trunkSHA) (priorRunID string, seen bool, err error)` in [`tools/tillr-drain/drain/conflict_restart.go`](../../tools/tillr-drain/drain/conflict_restart.go) (or [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go)).
   - Return `"", false, nil` immediately when `l.cfg.Store == ""`, `itemID == ""`, `nodeBaseSHA == ""`, or `trunkSHA == ""`.
   - Open a read transaction and compute `cycleStartSeq` so an explicit retry or fault clearance starts a fresh cycle:
     1. Read the item's latest retry row via `readRetriesForItems(r, []string{itemID})` (`runhistory.ReadRetriesForItems`). If present with non-empty `SupersedesRunID`, take `MAX(seq)` from `events` where `object_type = 'run' AND object_id = row.SupersedesRunID`.
     2. Also take `MAX(seq)` from `events` where `kind = itemFaultClearedKind AND object_type = 'item' AND object_id = itemID` (so `tillr-drain clear-fault` and `D-JL37` stage retries via `drain.retry.stage` also open a clean cycle).
     3. Set `cycleStartSeq` to the greater of the two.
   - Query `events` scoped strictly to `kind = RefusalKind AND object_type = 'run' AND seq > cycleStartSeq AND json_valid(payload) AND json_extract(payload, '$.item_id') = itemID AND json_extract(payload, '$.step') = RefusalConflict` where:
     - `json_extract(payload, '$.rebase_node_base_sha') = nodeBaseSHA AND json_extract(payload, '$.rebase_trunk_sha') = trunkSHA`, and
     - `e.seq > COALESCE((SELECT MAX(seq) FROM events WHERE object_type = 'run' AND object_id = e.object_id AND kind = storelog.CandidateRegateKind), 0)` (so a superseded pre-regate refusal does not false-trigger).
   - **No legacy `(head_sha, trunk_before)` fallback:** `routeConflict` populates `landed.TrunkBefore` from a fresh read of `refs/heads/main` rather than `candidateRebaseConflict.Tip`, and pre-rollout `drain.refusal` rows carry no discriminator separating ordinary `tillr-land` `squash-conflict` refusals from mechanical rebase conflicts. Matching only on explicit `(rebase_node_base_sha, rebase_trunk_sha)` guarantees zero false positives on first rebase failures (`D-RCPB2`); any pre-rollout in-flight rebase loop takes at most one post-rollout conflict that stamps `(rebase_node_base_sha, rebase_trunk_sha)` and halts deterministically on the next repeat.
   - Matching runs include the **same** `runID` (`prevRunID`) as well as any other run of the same item in the current retry cycle, and do not depend on `ConflictEndingKey` being non-empty.

---

## 3. Structural stop on repeat and hold routing (`D-RCPB2`, `D-RCPB3`)

### 3.1 Structural stop on identical repeat (`D-RCPB2`)

In `(*Loop).routeConflict` ([`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go)), immediately after `checkItemTerminal` and the `candidate.HeadSHA` checkout check — before `mergeTree`, mechanical repair, `conflictCycleOf`, or `recordConflict`:

- **First conflict on `(item_id, node_base_sha, trunk_sha)` in the current retry cycle (`!seen`):**
  - Proceed through `routeConflict` normally (`D-JL12` and `D-WR8` unchanged): return uncounted to the producer (or restart from trunk on second identical `ConflictEndingKey` across distinct runs), pin `candidate.HeadSHA`, retire any unlaunched successor, and stamp `rebase_node_base_sha` and `rebase_trunk_sha` on `RefusalPayload`.
  - When the producer later commits a new head `H2 != H`, or when the rebase target advances to `T2 != T`, `(item_id, H2, T)` and `(item_id, H, T2)` are new pairs and are **not** blocked by the pair guard; `D-JL12` continues to govern them.
- **Second (repeated) conflict on the exact same `(item_id, node_base_sha, trunk_sha)` in the current retry cycle (`seen`):**
  - **Stop immediately** via `(*Loop).holdRepeatedRebaseConflict(ctx, candidate, landed, priorRunID, successor)` and return `"", false, nil`.
  - No arbitrary numeric retry counter (`max_rebase_retries = N`) is introduced, honoring [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) and [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) in exact parity with [`D-CAOR1`](./conflict-answer-orphan-restart-bound.md#D-CAOR1) and [`D-CACB2`](./conflict-answer-check-no-verdict.md#D-CACB2).

### 3.2 Hold routing, successor retirement, and clearing (`D-RCPB3`)

`(*Loop).holdRepeatedRebaseConflict(ctx, candidate, landed, priorRunID, successor)` executes a clean, state-changing stop that frees the lane and never emits `conflict-owner` or `item.HoldCauseConflictOwner`:

1. **Diagnostic detail:** Format one clear single-line detail naming both SHAs, the prior conflicting run, and the conflicting paths:
   `"repeated rebase conflict on identical pair (node_base_sha=<H>, trunk_sha=<T>); prior conflict run <priorRunID>; paths: <paths>"` (omitting the paths suffix when `conflictPaths(landed.ConflictPaths)` is empty).
2. **Preserve conflict evidence pin:** Ensure `candidate.HeadSHA` remains pinned at `refs/tillr/runs/<candidate.RunID>` (`pinCandidateHead` when not already pinned) without overwriting an existing pin.
3. **Between-node / staging rebase conflict (`successor != nil`, from `rebaseWorkflowLaneOntoTarget`):**
   - Select `faultRunID`: `successor.RunRequest.RunID` when `successor.RunRequest != nil && successor.RunRequest.RunID != ""`, else `candidate.RunID` (preserving [`D-JL37`](../reference/tillr-judge-and-lifecycle.md#D-JL37) so `tillr drain retry` accepts the unstarted run ID named in the `stage-failed` hold).
   - Build `f := ItemFault{ItemID: candidate.ItemID, RunID: faultRunID, LaneID: candidate.LaneID, HeadSHA: candidate.HeadSHA, WorkerHeadSHA: candidate.WorkerHeadSHA, Reason: ReasonStageFailed, Detail: detail}` and call `f.DeclareClearingFact()`.
   - Open one `store.WriteTx` and execute atomically:
     1. `retireConflictedSuccessor(tx, successor, at)` — records `examinationDoneKind` (`RefusalConflict`) and calls `retractClaimEffects`, releasing the lane lease immediately (`D-JL13`) and guaranteeing that `stageAssignedRun` -> `cancelStaging` -> `retractClaim` cannot call `restorePendingBeforeClaim` to re-queue the looping successor.
     2. `l.appendItemFaultTx(tx, f)` — records durable `drain.item-fault` (`ReasonStageFailed`). Because `isRoutineDefectEscalatable(ReasonStageFailed)` is `true` ([`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)), drain-source repositories automatically file a deduplicated drain defect item (`drain-hold:stage-failed...`) and link its clearing fact; consumer repositories without `tools/tillr-drain/` source hold cleanly on `ReasonStageFailed` and surface `drain-item-fault` to the whale.
   - Return `"", false, nil` to `rebaseWorkflowLaneOntoTarget`, which executes its existing post-`routeConflict` cleanup (`recordBetweenNodeBaseFiles(laneDir, decision.LaneID, "", targetSHA, targetSHA)` and clearing `spec` continuation fields) and returns `handled = true, nil`.
4. **Pre-gate / examination rebase conflict (`successor == nil`, from `loop.go` / `gate_conflict.go` / `trunk.go`):**
   - Call `l.holdItemFault(ctx, candidate, ReasonSettleFailed, detail)` (`isRoutineDefectEscalatable(ReasonSettleFailed)` is `true`, reusing existing `holdrules.Rules["settle-failed"]` with `HandlerDrain`, `drain:recoverOrFileDefect`, automatic deduplicated defect filing in drain-source repositories, and `drain-item-fault` escalation to the whale in consumer repositories).
   - Return `"", false, nil` so the examination caller completes `markExamined` and releases the lane.
5. **Subsequent passes and recovery:**
   - Every subsequent `Plan` pass hits `faultHeld` and emits `ActionHold` (`ReasonStageFailed` or `ReasonSettleFailed`) with zero further rebase attempts, zero worker launches, and zero lane leases held.
   - Clearing via `tillr-drain retry` or `tillr-drain clear-fault` (or landing of the auto-filed drain defect in drain-source repositories) advances `cycleStartSeq` (via `retries[itemID]` or `itemFaultClearedKind`), allowing the next authorized attempt to proceed cleanly.
   - Neither path ever writes `ReasonConflictOwner`, `item.HoldCauseConflictOwner`, or an `operator_next` wait, honoring [Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), [Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), and [Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds).

### 3.3 A between-node rebase replays only commits the target lacks (`D-RCPB5`)

The stop in [Section 3.1](#31-structural-stop-on-identical-repeat-d-rcpb2) assumes that the conflict is real. A between-node rebase can also report a conflict that the lane's own work does not have. `rebaseWorkflowLaneOntoTarget` runs `git rebase --onto <target> <item base>`, using the lane's recorded item base as the *exclusion base* (the commit whose history git leaves out of the replay). When the lane's commit was cut from a newer trunk commit than the recorded item base, git also replays the trunk commits between the two. The target already contains those commits, and replaying one of them can conflict with a later trunk edit of the same lines.

**Evidence (2026-12-24).** One lane was held as `stage-failed` by the repeat stop, with `docs/design/tillr-review-rules-plan.md` as the conflicting path. Each commit was replayed by itself with `git merge-tree --write-tree --merge-base=<commit>^ <target> <commit>`:

- The lane's commit `e1f8253f0f2a` replayed onto the target `ed2955e7e448` without a conflict, and it does not change the reported path. [unlanded]
- Trunk commit `bcb111c5`, an ancestor of both the lane's commit and the target, conflicted on exactly the reported path. Trunk commit `4c84ae9e` edits the same file later.

The lane's commit could not have caused the reported conflict, so the rebase must have replayed trunk commits. The recorded item base itself was not read; this follows from the replay results.

**Contract:**

1. **Choose the exclusion base from the commit being replayed.** After restoring the lane to the commit it will replay, and before starting the rebase, `rebaseWorkflowLaneOntoTarget` ([`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go)) passes the recorded item base, that commit and the target to `effectivebase.EffectiveBase` ([`tools/tillr-drain/internal/effectivebase/effectivebase.go`](../../tools/tillr-drain/internal/effectivebase/effectivebase.go)). It uses the answer as the exclusion base. `preRebaseRepairedTrunk` in the same file already does this for its own rebase.
2. **Keep the helper's existing fallback.** It returns the merge base of the commit and the target only when the commit has one parent and the recorded item base is an ancestor of that merge base. In every other case it returns the recorded item base, and the rebase behaves as it does today.
3. **An error from the helper is a staging error, not a conflict.** Return it before the rebase starts, and record no conflict refusal.
4. **Change nothing else in the function.** The candidate's `BaseSHA`, the base files written after success or conflict, the base-advanced note, and the pair key all stay as they are.
5. **Real conflicts are still stopped.** If the lane's own commits conflict with the target, the first conflict returns to the producer and an identical repeat is held, as [Section 3.1](#31-structural-stop-on-identical-repeat-d-rcpb2) says.

**How an existing hold clears.** No new clearing code is needed. In a repository that holds the drain's source, the `stage-failed` hold waits on the defect item filed for it. `clearLandedItemFaults` ([`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)) clears the hold after that item lands and the running drain contains the landing. The clear starts a new retry cycle, so the held pair is tried again, this time with the right exclusion base.

**Not covered.** `rebaseCandidateOntoTip` also passes a candidate's recorded base to git unchanged. It runs after a gate failure, and a repeated conflict there is held as `settle-failed`, so it is not the cause of this `stage-failed` hold. Changing it is separate work.

---

## 4. Build scope, reference update, pack sync, and verification (`D-RCPB4`)

The files and tests below belong to the repeat stop, which is built. The remaining work is [`D-RCPB5`](#D-RCPB5):

- **Code:** `rebaseWorkflowLaneOntoTarget` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go), which already imports `effectivebase`. Then run `just pack-sync` to update the mirror under `yolo-packs/tillr/files/local/share/tillr/tillr-drain/`.
- **Regression test, written first, in [`tools/tillr-drain/drain/trunk_green_test.go`](../../tools/tillr-drain/drain/trunk_green_test.go):** leave the lane's recorded item base at the fixture base. Add two trunk commits that edit the same line of `base.txt`, cut the lane's commit from the second one so that it changes only another file, then advance the trunk once more and stage the next node against that tip. Before the fix, this records a conflict refusal. After it, the node is staged, no conflict refusal or item fault exists, and the lane's head is one commit on top of the target that holds only the lane's change.
- **Existing tests that must still pass:** `TestStageDispatchesBetweenNodeRebaseTrunkGreen`, `TestStageDispatchesBetweenNodeRebaseConflictRoutesUncounted` and `TestRepeatedBetweenNodeRebaseConflictPairHoldsAndRetiresSuccessor`.
- **Reference:** add the exclusion-base rule to [Section 4 of the green-trunk reference](../reference/tillr-green-trunk-worker-rebase.md#4-multi-node-nodebasesha-pre-gate-take-in-and-conflict-handling-d-wr6-d-wr7-d-wr8) in the build commit.

**The repeat stop:**

- **Files in scope (zero new non-test `.go` files in `tools/tillr-drain/drain/`):**
  - [`tools/tillr-drain/internal/steps/land_outcome.go`](../../tools/tillr-drain/internal/steps/land_outcome.go): add `RebaseTargetSHA string` to `LandOutcome`.
  - [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go): add `RebaseNodeBaseSHA` and `RebaseTrunkSHA` to `RefusalPayload`.
  - [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), and [`tools/tillr-drain/drain/gate_conflict.go`](../../tools/tillr-drain/drain/gate_conflict.go): pass `RebaseTargetSHA: c.Tip` (or `conflict.Tip`) on every `*candidateRebaseConflict` -> `routeConflict` / `conflictFix` call.
  - [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go) and [`tools/tillr-drain/drain/conflict_restart.go`](../../tools/tillr-drain/drain/conflict_restart.go): stamp `RebaseNodeBaseSHA` and `RebaseTrunkSHA` in `recordConflict` and `recordConflictRestart`, update `writeConflictRefusal` to record a new target pair on an already-conflicted run, add `rebaseConflictPairSeenInCycle` and `holdRepeatedRebaseConflict`, and invoke the pair check in `routeConflict`.
  - [`docs/reference/tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md): update [Section 4](../reference/tillr-green-trunk-worker-rebase.md#4-multi-node-nodebasesha-pre-gate-take-in-and-conflict-handling-d-wr6-d-wr7-d-wr8) (`D-WR8` conflict handling) in the build commit to note the structural stop on repeated identical `(node_base_sha, trunk_sha)` rebase conflicts.
  - Run `just pack-sync` so the mirrored `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` tree stays synchronized.
- **Required regression tests in [`tools/tillr-drain/drain/trunk_green_test.go`](../../tools/tillr-drain/drain/trunk_green_test.go):**
  1. **Between-node repeated identical `(node_base_sha, trunk_sha)` rebase conflict stops on the second attempt:**
     - Stage a between-node rebase conflict for `(H, T)`: verify attempt 1 routes normally via `routeConflict`, records `drain.refusal` with `rebase_node_base_sha == H` and `rebase_trunk_sha == T`, and records no `ItemFault`.
     - Re-attempt `rebaseWorkflowLaneOntoTarget` / `stageAssignedRun` on the exact same `(H, T)` pair in the same retry cycle (simulating an unretired or replayed continuation): verify attempt 2 trips `holdRepeatedRebaseConflict`, retires the unlaunched successor, releases the lane lease, records `ItemFault` with `ReasonStageFailed` naming both `H` and `T` (and never `conflict-owner`), keeps `refs/tillr/runs/<priorRun>` pinned at `H`, and causes subsequent `Plan` passes to return `ActionHold` (`ReasonStageFailed`) with zero further rebase attempts.
  2. **Pre-gate repeated identical `(head_sha, trunk_sha)` rebase conflict holds cleanly:**
     - Trigger `conflictFix` with `RebaseTargetSHA: T` twice for the same `(H, T)` pair in the same retry cycle: verify attempt 1 records `drain.refusal` with the pair and attempt 2 records `ItemFault` with `ReasonSettleFailed` naming `(H, T)` instead of looping.
  3. **Negative controls (no false positives):**
     - **Moved trunk target `(H, T2)` or new commit `(H2, T)`:** a second rebase conflict with a changed `node_base_sha` or changed `trunk_sha` does **not** trip `holdRepeatedRebaseConflict` and continues through `D-JL12` (`conflictEndingKey` / restart) normally.
     - **New retry cycle after `tillr-drain retry` or `clear-fault`:** after clearing the fault (`itemFaultClearedKind`) or recording a retry authorization (`retries`), a fresh attempt against `(H, T)` is treated as attempt 1 of the new cycle rather than immediately held.
     - **Non-rebase and pre-rollout rows do not false-trigger:** an existing `drain.refusal` lacking `rebase_node_base_sha`/`rebase_trunk_sha` (such as an ordinary `tillr-land` `squash-conflict` or a pre-rollout refusal carrying `head_sha == H` and `trunk_before == T`) does **not** hold a first mechanical rebase conflict for `(H, T)`; instead, that first post-rollout mechanical rebase conflict stamps `(rebase_node_base_sha: H, rebase_trunk_sha: T)` and the next identical repeat halts cleanly.
     - **Existing happy-path recovery stays green:** `TestBetweenNodeConflictRetiresSuccessorBeforeCollectionAndRedispatch` continues to pass unchanged (single between-node conflict still returns to the producer cleanly without tripping `ReasonStageFailed`).

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from filed requests, standing owner rulings, and the existing rebase and conflict-routing contracts on the dates shown), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-RCPB1"></a>`D-RCPB1` | **Key mechanical rebase-conflict repeat detection on `(item_id, node_base_sha, trunk_sha)` using `candidate.HeadSHA` and `LandOutcome.RebaseTargetSHA` (populated from `candidateRebaseConflict.Tip` across all five rebase-conflict callers), persist `rebase_node_base_sha` and `rebase_trunk_sha` on `RefusalPayload`, and query cycle-scoped `drain.refusal` rows matching explicit `(rebase_node_base_sha, rebase_trunk_sha)` with `readRetriesForItems` / `itemFaultClearedKind` cycle boundary and `CandidateRegateKind` supersession.** | Tracking repeat counts only in a volatile `Loop` map (lost across drain restarts and grows `Loop` fields/mutexes), comparing `mainSHA` / `trunk_before` instead of the attempted `targetSHA`, matching untyped legacy `(head_sha, trunk_before)` rows (which cannot distinguish `tillr-land` squash conflicts or stale `mainSHA` reads), or relying solely on `ConflictEndingKey` (which skips same-`run_id` replays and empty keys). | Designer (from operator request), 2026-12-23 | Survives process restarts, covers between-node and pre-gate callers uniformly through `routeConflict`, prevents false positives on first mechanical rebase failures, stays O(1) per item, and adds zero tables, event kinds, or `Loop` fields. |
| <a id="D-RCPB2"></a>`D-RCPB2` | **Apply a structural stop on identical repeat: the first rebase conflict on `(item_id, node_base_sha, trunk_sha)` in a retry cycle follows `D-JL12` and `D-WR8` unchanged; a second conflict on that exact pair in the same retry cycle halts immediately without an arbitrary numeric retry budget.** | Adding a configurable or hardcoded numeric retry counter (`max_rebase_retries = N`), replacing `D-JL12`'s `ConflictEndingKey` rule for ordinary worker landing conflicts, or looping endlessly on deterministic git rebase failures. | Designer (from operator request), 2026-12-23 | Obeys [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10), [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), [Landing principles Section 4](./landing-principles.md#4-every-outcome-is-state-changing) and [Section 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), and matches [`D-CAOR1`](./conflict-answer-orphan-restart-bound.md#D-CAOR1) and [`D-CACB2`](./conflict-answer-check-no-verdict.md#D-CACB2). |
| <a id="D-RCPB3"></a>`D-RCPB3` | **On a repeated `(item_id, node_base_sha, trunk_sha)` rebase conflict, call `(*Loop).holdRepeatedRebaseConflict`: atomically retire any unlaunched successor (`retireConflictedSuccessor`) and record `ReasonStageFailed` (`drain.item-fault`) for between-node staging conflicts (`successor != nil`, preserving `D-JL37` retryable `run_id`), or record `ReasonSettleFailed` for pre-gate/examination conflicts (`successor == nil`), preserving the `refs/tillr/runs/<run_id>` evidence pin and never emitting `conflict-owner` or `item.HoldCauseConflictOwner`.** | Emitting `conflict-owner` / `HoldCauseConflictOwner`, adding a new hold reason outside `holdrules.go` / `isRoutineDefectEscalatable`, or cancelling staging without retiring the unlaunched continuation (which lets `restorePendingBeforeClaim` replay the loop). | Designer (from operator request), 2026-12-23 | Satisfies [Operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), [Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), and [Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), frees the lane immediately (`D-JL13`), and auto-files deduplicated drain defects in drain-source repos while alerting the whale in consumer repos. |
| <a id="D-RCPB4"></a>`D-RCPB4` | **Deliver in existing Go files (`land_outcome.go`, `hooks.go`, `trunk_repair.go`, `loop.go`, `gate_conflict.go`, `conflict.go`, `conflict_restart.go`, `trunk_green_test.go`), update `docs/reference/tillr-green-trunk-worker-rebase.md` Section 4, and run `just pack-sync` with zero new non-test `.go` files in `tools/tillr-drain/drain/`.** | Creating a new domain `.go` file in `tools/tillr-drain/drain/` or omitting the reference doc / pack mirror update. | Designer (from operator request), 2026-12-23 | Keeps `TestArchitecture` green and keeps `stage: CURRENT` reference docs and pack mirrors synchronized on landing. |
| <a id="D-RCPB5"></a>`D-RCPB5` | **`rebaseWorkflowLaneOntoTarget` takes its exclusion base from `effectivebase.EffectiveBase`, so a between-node rebase does not replay trunk commits that the target already contains.** Not built. | Clearing or retrying the `stage-failed` hold on a timer (the same rebase conflicts again), loosening the repeat stop (real conflicts would loop), or rewriting the recorded item base files (other code reads them, and the rebase alone needs the newer base). | Designer (from a request the drain filed for a `stage-failed` hold), 2026-12-24 | [Section 3.3](#33-a-between-node-rebase-replays-only-commits-the-target-lacks-d-rcpb5): the lane's own commit replays cleanly, and an older trunk commit reproduces the reported conflict. `preRebaseRepairedTrunk` already chooses its base this way. |
