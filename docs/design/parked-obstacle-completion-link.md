---
title: "Reconcile terminal parked obstacles with workflow outcomes and typed obstacle routes"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - drain
  - obstacles
  - workflow
  - recovery
  - design
summary: "Close the implicit and single-worker blocked-settlement gap so live parked obstacles record terminal node_runs outcomes, and add a before-admission reconciler (reconcileParkedObstacles) that recovers terminal normal-exit runs with durable obstacle evidence (store call.offered first, durable landing-offer.json fallback) through typed obstacle routing, respects existing conflicts and later design answers without repeating design work, holds unvalidatable offers under ReasonCandidateMismatch with a closed-set parked-obstacle-offer-invalid cause while preserving evidence, and keeps ordinary unlinked normal exits held as run-link-missing."
depends-on:
  - ../reference/drain-transitions.md
  - ../reference/tillr-landing-call.md
  - ../reference/operating-rulings.md
  - ./landing-principles.md
  - ./conflict-check-pass-lost-candidate.md
vantage:
  status-chip: true
---

# Reconcile terminal parked obstacles with workflow outcomes and typed obstacle routes

**Status:** 2026-12-23. Decided; nothing here is built. Tree claims were verified on `217b2a2ce686` by reading the named Go and TypeScript functions. [`D-POL1`](#D-POL1) through [`D-POL5`](#D-POL5) are the designer's decisions, written from an operator-filed request; the owner may overturn any of them.

> **In short.** A worker on a suspending harness can call `obstacle` (for example `kind=definition`), write durable `landing-offer.json`, and exit `0` (`StateExited`, `EndNormalExit`, no `RESULT:` footer) while its workflow node (`node_runs`) remains `running`. On `217b2a2ce686`, two gaps leave such items wedged on `run-link-missing` even after a restart or a later design answer: (1) `(*Loop).settleNodeFormat` hands implicit and `single-worker` blocked endings back to `(*Loop).settle` before calling `(*Loop).nodeOutcome`, and none of `(*Loop).settle`'s blocked/obstacle/objection paths update `node_runs.outcome`; and (2) no before-admission reconciler recovers a terminal parked obstacle that lost live settlement or whose later design answer landed while `node_runs.outcome` was still `running`. This design settles all three open build questions: live and reconciled obstacle settlement records terminal `node_runs.outcome` (`blocked`, or `refused` when `routeObstacle` records a refusal, or `fault` on an unvalidatable offer) alongside the typed obstacle route; replay after restart is **store-first (`call.offered`) with durable `landing-offer.json` fallback** validated against the run's own staged base; and an unvalidatable parked offer is never discarded or turned into a generic no-op retry, but is held via `holdItemFaultTx` under `ReasonCandidateMismatch` (`candidate-record-mismatch`) with a closed-set `parked-obstacle-offer-invalid (<subcause>)` detail while leaving `landing-offer.json` intact and keeping `selfheal.SelfHealInterruptedRuns` closed to ordinary normal exits.

**Why it matters.** Holding a terminal parked obstacle on `run-link-missing` forces manual retries or repeats completed design work, breaking [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and [Operating ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next).

**Needs your ruling:** None. The filed request states the required outcomes and deduplication boundaries. Standing rulings ([Operating ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), [Operating ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions), [Landing principles](./landing-principles.md)) and existing drain mechanisms (`(*Loop).nodeOutcome`, `(*Loop).reconcileBeforeAdmission`, `closeStaleExaminationTx`, and the `ReasonCandidateMismatch` offer-mismatch pattern already used for `noChangeWorktreeMismatchError` in `landing_call.go`) decide every remaining choice. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions remain.

**Reads with:** [Drain transition-graph reference](../reference/drain-transitions.md#5-obstacle-triage-and-settlement), [A landing is a suspended tool call](../reference/tillr-landing-call.md#25-the-obstacle-tool), [Recover a conflict whose passed conflict-answer check lost its pending candidate](./conflict-check-pass-lost-candidate.md), and [Settle and reap dead-PID finished workflow nodes without stranding lane leases](./dead-pid-finished-workflow-settlement.md).

---

## 1. Diagnosis on `217b2a2ce686`

Verified on `217b2a2ce686` on 2026-12-23 by reading the named files directly (and running `rg -n "settleWorkflowNode" tools/tillr-drain/drain/`, which returned zero matches; the live workflow settlement functions in `tools/tillr-drain/drain/workflow.go` are `(*Loop).settleNode`, `(*Loop).settleNodeFormat`, `(*Loop).nodeOutcome`, and `(*Loop).recordNodeEnding`).

1. **How a worker parks an obstacle.** On Pi, [`tools/tillr-run/backends/pi/obstacle.ts`](../../tools/tillr-run/backends/pi/obstacle.ts) validates obstacle arguments in `validateObstacleArgs`, atomically writes `landing-offer.json` (`{call_id, tool: "obstacle", base, obstacle: {kind, fields}, transcript}`) in the run's durable directory via `finishObstacle`, and returns `{ park: true }`. Pi exits `0` (`run.StateExited`, `run.EndNormalExit`) without emitting a `RESULT:` footer. Claude Code ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go)) and `native` ([`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go)) write the same `landing-offer.json` contract (`tool: "obstacle"`).
2. **Live settlement gap for implicit and `single-worker` workflows.** In `(*Loop).settle` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)), `(*Loop).intakeLandingOffer` ([`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) accepts commitless obstacle offers and records `call.offered`. `(*Loop).settle` then calls `(*Loop).settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), which converts `offeredObstacle` into `footer = "blocked"` and `log = formatObstacleReport(obs)`. For explicit multi-stage workflows, `settleNodeFormat` calls `(*Loop).reportedBlock` and then `(*Loop).nodeOutcome(ctx, d, "blocked")`. For `d.WorkflowSource == "implicit"` or `d.Workflow.Name == "single-worker"`, however, `settleNodeFormat` returns `false, nil` **before** calling `nodeOutcome`, handing blocked settlement back to `(*Loop).settle`. None of the loop-level blocked/obstacle/objection paths in `(*Loop).settle` (`staleBlockedReport`, `routeObstacle`, `reportedBlock`) call `(*Loop).nodeOutcome`. `(*Loop).reportedBlock` ([`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)) writes `node_endings` via `_ = l.recordNodeEnding(...)` (dropping errors), which does not update `node_runs.outcome`. Thus `node_runs.outcome` stays `running`.
3. **No recovery path after restart, missed settlement, or `landingOfferSettled` short-circuit.** If the drain restarts or drops pending work after the worker exits `0` with `landing-offer.json` on disk (with or without `call.offered` already persisted), or if `intakeLandingOffer` sees an already-answered/closed call and returns `landingOfferSettled` (making `(*Loop).settle` return `laneOutcome{}` immediately), nothing updates `node_runs.outcome` or replays the unlinked obstacle.
4. **Why the planner holds on `run-link-missing` and self-heal does not clear it.**
   - In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `(*planner).mayBeARetry` exempts a normal-exit run only when `prior.NodeOutcome == "passed"`, and `(*planner).decide` bypasses the retry-hold branch via `decision.ConflictID` only when an active `item.Conflict` with `Status == "answered"` is present in `p.Conflicts[item.ItemID]`. When no active `answered` conflict links the item and the run recorded no refusal, gate verdict, or landing, `(*planner).retryHoldReason` falls through to `(*planner).unclassifiedRunReason`, emitting `run-link-missing: latest run <id> (exited, normal-exit, node work running) recorded no refusal or landing`.
   - In [`tools/tillr-drain/internal/selfheal/self_heal.go`](../../tools/tillr-drain/internal/selfheal/self_heal.go), `SelfHealInterruptedRuns` restricts automatic retry authorization to interrupted end causes (`isInterruptedEndCause`) or explicitly orphaned runs, preserving the safety boundary tested by `TestSelfHealInterruptedRunLinkMissingAndRespectsCircuitBreaker` in [`tools/tillr-drain/drain/self_heal_orphan_rebased_test.go`](../../tools/tillr-drain/drain/self_heal_orphan_rebased_test.go).
5. **Later design answers do not heal a dangling `running` node.** `(*Loop).recordBlockAnswerWith` and `(*Loop).saveBlockConflictWithQuota` ([`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)) answer the parked obstacle call (`call.answered`, `Kind: "design-answer"`) and mark the conflict `answered` on `build`, but never update `node_runs.outcome` for `c.RunID`. And when design changes land on trunk without an active `answered` conflict naming the worker run, nothing connects the worker's parked obstacle to those later design landings.

---

## 2. Live settlement and typed obstacle reconciliation (`D-POL1`)

Both live settlement and post-restart reconciliation use the **same typed obstacle routes** already documented in [Section 5 of the drain transition-graph reference](../reference/drain-transitions.md#5-obstacle-triage-and-settlement) and the **same terminal `node_runs.outcome` mapping**.

### 2.1. Closing the live settlement gap

1. **Loop-level blocked/obstacle/objection paths in `(*Loop).settle` (`tools/tillr-drain/drain/loop.go`).** Whenever `decision.Workflow != nil && decision.NodeIndex >= 0 && decision.NodeIndex < len(decision.Workflow.Stages)`, every blocked/obstacle/stated-objection settlement branch in `(*Loop).settle` calls `(*Loop).nodeOutcome(ctx, decision, outcome)` and propagates its error:
   - `staleBlockedReport` returns `true` -> `nodeOutcome(ctx, decision, "blocked")`.
   - `routeObstacle` handles the obstacle -> `nodeOutcome(ctx, decision, "refused")` when `outcome.refused` is `true`, and `nodeOutcome(ctx, decision, "blocked")` otherwise (matching the explicit-workflow stated-objection branch in `(*Loop).settleNodeFormat`).
   - `reportedBlock` returns `nil` -> `nodeOutcome(ctx, decision, "blocked")` (keeping `reportedBlock`'s structured `objection` `recordNodeEnding` write).
2. **Design-answer settlement (`tools/tillr-drain/drain/blocked.go`).** Inside the write transaction of `(*Loop).recordBlockAnswerWith` and `(*Loop).saveBlockConflictWithQuota`, whenever a conflict for a non-empty `c.RunID` transitions to `answered`, `question`, or `closed`, also run `UPDATE node_runs SET outcome='blocked' WHERE run_id=? AND outcome='running'` so a previously dangling node row is closed atomically with the conflict transition.
3. **Already-settled intake (`(*Loop).settle` on `landingOfferSettled`).** When `intakeLandingOffer` returns `landingOfferSettled` for an obstacle run whose `decision.Workflow != nil`, check whether `node_runs` for `record.RunID` still has `outcome = 'running'`; if so, update it to `'blocked'` before returning `laneOutcome{}`.

### 2.2. Before-admission reconciler (`(*Loop).reconcileParkedObstacles`)

Add `(*Loop).reconcileParkedObstacles(ctx context.Context, at time.Time) error` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) and call it from `(*Loop).reconcileBeforeAdmission` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) immediately after `reconcileOrphanedConflictChecks`. That hook runs on every drain pass (including the first pass after restart, in both pure actor mode and non-actor mode), keeping the planner a pure read.

**Detection predicate.** Under a closed read snapshot (`store.OpenRead` + `ReadTx`, closed before any filesystem I/O so WAL is never fenced), select each item where **all** of the following hold:
- the item is non-terminal (`refuseTerminalItem(r, itemID, "parked-obstacle-reconcile")` returns `nil`);
- the item has no active item fault (`ReadItemFaults(r)`);
- the item's latest terminal run `R` (`terminalRecord(r, runID)`, ordered identically to `selfheal.SelfHealInterruptedRuns`) has `State == run.StateExited`, `ExitCode != nil && *ExitCode == 0`, `EndCause == run.EndNormalExit`, `Backend != "command"`, and is not active in this loop (`!l.isActive(R)`) and holds no live non-done current pending work (`!(w != nil && !w.Done && works[itemID] == w && w.Decision.RunRequest != nil)`);
- `R` has no refusal event, no landing row, and no gate verdict, **and** either:
  - `R` has a `node_runs` row with `outcome = 'running'`, or
  - `R` has no `item.Conflict` row with `RunID == R`, no `workflowReleasedKind` or `staleBase` release clearing `R`, and no `call.answered` or `call.closed` event on `R`'s obstacle `call_id`.

Outside the read transaction, before reading `landing-offer.json` or writing any state, check surviving child processes for `R` (`awaitSurvivingRunProcesses`); if any survive, skip `R` for this pass.

**Typed route and node outcome for a validated obstacle.** Once `R`'s obstacle `obs` is obtained and validated ([Section 3](#3-source-of-truth-and-replay-after-restart-d-pol2)) and no existing conflict or later design answer already settled `R` ([Section 4](#4-idempotence-and-later-design-answers-d-pol3)), reconstruct `d` (`Decision` carrying `ItemID`, `LaneID`, `Attempt`, `Workflow`, `NodeIndex`, `NodeBaseSHA`, `Seat`, and `RunRequest` from stored `drain.inputs` / `workflow_selections` / `node_runs` / `runs`) and apply the exact live settlement order:

| Obstacle outcome | Typed route | Terminal `node_runs.outcome` |
| :--- | :--- | :--- |
| `staleBlockedReport(ctx, d)` returns `true` | `recordStaleBase` (restages item on current trunk without raising a conflict) | `blocked` |
| `routeObstacle(...)` handles `delivery`, `trunk`, or `tooling` | Existing `routeObstacle` handler (`RefusalNoOp`, trunk-red hold/rebase, tooling defect hold, or fork restage) | `refused` if `outcome.refused`, else `blocked` |
| `reportedBlock(ctx, d, formatObstacleReport(obs))` for `kind=definition` (default) | Records `item.Conflict` (`ConflictID: "conflict-" + R`, `RunID: R`, `ObstacleKind: "definition"`, `Status: "raised"`, `WaitingOn: "design"`), or closes via `resolveDefinitionAlreadyFixed`, or escalates per settled-decision/repeat rules, plus structured `objection` `node_endings` row | `blocked` |
| `reportedBlock(...)` for `seat`, `owner`, `access`, or unhandled `tooling` | Existing `reportedBlock` handler per [Section 5 of `drain-transitions.md`](../reference/drain-transitions.md#5-obstacle-triage-and-settlement) (never emitting `conflict-owner` or `obstacle-owner` per [Operating ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions)) | `blocked` |
| Unvalidatable durable obstacle offer ([Section 5](#5-unvalidatable-parked-offers-and-recoverable-cause-d-pol4)) | `holdItemFaultTx` with `ReasonCandidateMismatch` and `parked-obstacle-offer-invalid (<subcause>)` detail | `fault` |

Before closing stale examination state, call `(*Loop).ensureRunReleased` for `R` (if `release-run` fails, `ensureRunReleased` records `ReasonRunReleaseFailed` and reconciliation stops for `R` without mutating conflict/node/lease state). Otherwise close any stale examination and release any stale no-expiry lane lease via `closeStaleExaminationTx(tx, laneID, R, at)` inside the final state-writing transaction.

**Negative safety boundary (ordinary normal exits).** If `R` has neither a stored `call.offered` (`tool == "obstacle"`) nor a durable `landing-offer.json` (`tool == "obstacle"`), `reconcileParkedObstacles` performs **no writes** and leaves `R` held as `run-link-missing`. `selfheal.SelfHealInterruptedRuns` is not changed to accept `EndNormalExit`.

---

## 3. Source of truth and replay after restart (`D-POL2`)

Replay after restart follows **store-first with durable `landing-offer.json` fallback**, matching [Section 4.1 of `tillr-landing-call.md`](../reference/tillr-landing-call.md#41-one-record-per-call-one-writer) (one immutable `call.offered` record per call, drain as sole store writer):

1. **Store-first (`call.offered` in SQLite).** Look up `events` with `WHERE kind = 'call.offered' AND json_valid(payload) AND object_type = 'call' AND json_extract(payload, '$.run_id') = R` (including `json_valid(payload)` so SQLite uses the partial index `events_call_offered_run` registered in `tools/tillr-drain/schema/schema.go`, which is defined `WHERE kind = 'call.offered' AND json_valid(payload)`).
   - If a `call.offered` row exists for `R` with `recordedOffer().toolName() == "obstacle"`, that stored `landingCall` is authoritative even if `landing-offer.json` or the lane scratch directory was removed after restart.
   - If `landing-offer.json` also still exists on disk at either durable path (`filepath.Join(run.DurableDir(l.laneDirPath(rec.LaneID), R), landingOfferFile)` or `filepath.Join(RunDir(l.cfg.Root, R), landingOfferFile)`), decode it and check immutability: if it names the same `call_id` but `!existing.recordedOffer().equalOffer(diskOffer)`, route to [Section 5](#5-unvalidatable-parked-offers-and-recoverable-cause-d-pol4) with subcause `immutable-offer-changed` rather than silently choosing one copy.
2. **Disk fallback (`landing-offer.json`) when no `call.offered` exists for `R`.** Check the exact two durable paths `intakeLandingOffer` checks:
   - `filepath.Join(run.DurableDir(l.laneDirPath(rec.LaneID), R), landingOfferFile)` first, then
   - `filepath.Join(RunDir(l.cfg.Root, R), landingOfferFile)`.
   - If neither exists, `R` has no parked obstacle evidence: skip `R`.
   - If a file exists, decode `landingOffer`. If JSON decoding fails, inspect whether the raw bytes are malformed JSON and hold via [Section 5](#5-unvalidatable-parked-offers-and-recoverable-cause-d-pol4) (`unreadable-json`). If valid JSON decodes to a non-obstacle tool (`land`, `no_change`, `surface_work`), skip `R` (not a parked obstacle).
   - For `offer.toolName() == "obstacle"`, validate against **`R`'s own staged run metadata** (not the mutable lane worktree `HEAD`, which may have advanced across a restart or later design landings):
     - Require non-empty `offer.CallID`, non-empty `offer.Base`, non-nil `offer.Obstacle` with non-empty `Kind`, and `obstacleFromOffer(offer.Obstacle).Problem == ""` (failure -> `incomplete-offer`).
     - Verify `offer.CallID` is not already recorded in `call.offered` under a different `run_id` (failure -> `duplicate-call-id`).
     - Derive `R`'s staged base from `R`'s own archived base: first `trunkgreen.ReadRebasedBase(run.DurableDir(l.laneDirPath(rec.LaneID), R))` if a valid receipt exists, else `filepath.Join(RunDir(l.cfg.Root, R), BaseSHAFile)`, else the base recorded in `R`'s `drain.inputs` / pending decision, falling back to `l.laneFile(rec.LaneID, BaseSHAFile)` only when none of those run-scoped pins exist. Require `offer.Base == runStagedBase` (failure -> `base-mismatch`).
     - Resolve the staged session (`ReadSessionID` on the run's artifact dir) and ending capability (`stagedEndingCapability(RunDir(l.cfg.Root, R))`, defaulting cleanly when archived) (missing session -> `missing-session`).
   - Once validated, append `call.offered` transactionally via `appendLandingCallEvent(tx, callOffered, offer.CallID, call, at)` (idempotent on `call.offered`) before routing the obstacle.

---

## 4. Idempotence and later design answers (`D-POL3`)

Reconciliation must never re-raise an already-answered conflict, repeat completed design work, or append duplicate events across repeated passes or restarts. Before calling `routeObstacle` or `reportedBlock`, `reconcileParkedObstacles` checks existing outcomes in this order:

1. **Existing conflict already links `R` (`c.RunID == R`, any status: `raised`, `awaiting`, `answered`, `question`, `whale`, `owner`, `closed`).**
   - Do **not** call `reportedBlock` and do **not** overwrite or re-raise `c`.
   - In one write transaction (after `ensureRunReleased`): update `node_runs` (`SET outcome='blocked' WHERE run_id=? AND outcome='running'`), insert the structured `objection` `node_endings` row if absent (`statedending.RecordEndingTx`), and run `closeStaleExaminationTx`.
   - When `c.Status == "answered"` (`WaitingOn: "build"`), the planner sees `decision.ConflictID = c.ConflictID` and dispatches `build` with the landed design answer — zero repeated design turns and zero `run-link-missing` holds.
2. **`R`'s obstacle `call_id` already has `call.answered` or `call.closed`, with no conflict row naming `R`.**
   - Do **not** re-raise a conflict or re-dispatch `design`.
   - In one write transaction (after `ensureRunReleased`): update `node_runs.outcome` from `'running'` to `'blocked'`, record the `objection` ending if absent, and run `closeStaleExaminationTx`.
   - When `call.answered` (`Kind: "design-answer"`) is present and `workflowReleasedKind` is not already recorded for `R`, also append `workflowReleasedKind` (`reason: "parked-obstacle-answered"`) in the same transaction so `(*planner).mayBeARetry` does not hold `R` as `run-link-missing` and the worker resumes with the recorded answer. For a closed-only call (`call.closed`) or non-`design-answer` answered call, no `workflowReleasedKind` event is appended; closing `node_runs.outcome` to `'blocked'` together with the `call.answered` / `call.closed` exclusion in [Section 2.2](#22-before-admission-reconciler-loopreconcileparkedobstacles) makes `R` ineligible on later passes.
3. **A later design answer already landed for this item after `R` ran** (even though no conflict names `R` directly):
   - Either `p.Conflicts[itemID]` already has a `Status == "answered"` conflict whose answer was recorded after `R` started, OR a `request_amendments` / `item.request-amended` event was recorded for `itemID` after `R` started, OR `(*Loop).staleBlockedReport(ctx, d)` returns `true` (because later design commits on trunk updated what made the item ready past `R`'s base).
   - For `staleBlockedReport == true`: `staleBlockedReport` records `staleBase` (`recordStaleBase`), and the reconciler closes `node_runs.outcome` to `'blocked'` and runs `closeStaleExaminationTx`.
   - For an existing later `answered` conflict or post-`R` request amendment: do **not** raise a new conflict or repeat design work; update `node_runs.outcome` from `'running'` to `'blocked'`, record the `objection` ending if absent, append `workflowReleasedKind` (`reason: "parked-obstacle-superseded-by-design-answer"`) if not already recorded for `R`, and run `closeStaleExaminationTx`.
4. **Strict replay idempotence.** After any branch above (or after [Section 2.2](#22-before-admission-reconciler-loopreconcileparkedobstacles) routes a fresh obstacle, or [Section 5](#5-unvalidatable-parked-offers-and-recoverable-cause-d-pol4) holds an invalid offer), `R` no longer matches the detection predicate (`node_runs.outcome` is terminal, and either a conflict with `RunID == R`, a refusal, a `workflowReleasedKind` or `staleBase` release, a `call.answered` or `call.closed` event on `R`'s obstacle `call_id`, or an active item fault exists). Running a second pass or constructing a fresh `Loop` on the same store appends **zero** new events (`call.offered`, `item.conflict`, `node_endings`, `drain.item-fault`, or `drain.examined`).

---

## 5. Unvalidatable parked offers and recoverable cause (`D-POL4`)

When `reconcileParkedObstacles` finds durable obstacle offer evidence for `R` that fails any check in [Section 3](#3-source-of-truth-and-replay-after-restart-d-pol2):

1. **Preserve durable evidence untouched.** Never unlink, truncate, rename, or overwrite `landing-offer.json` on disk, and never modify or discard any existing `call.offered` event in SQLite.
2. **Record the specific recoverable cause.** After `ensureRunReleased`, in a single SQLite write transaction:
   - Call `(*Loop).holdItemFaultTx` with **`ReasonCandidateMismatch` (`"candidate-record-mismatch"`)**, matching the existing unvalidatable-offer fault pattern used for `noChangeWorktreeMismatchError` in `tools/tillr-drain/drain/landing_call.go`.
   - Format `ItemFault.Detail` with the explicit machine-readable prefix `parked-obstacle-offer-invalid (<subcause>): <facts>`, where `<subcause>` is drawn from the closed set:
     - `unreadable-json` — `landing-offer.json` failed JSON decoding;
     - `incomplete-offer` — missing `call_id`, `base`, or `obstacle.kind`, or `obstacleFromOffer(offer.Obstacle).Problem != ""`;
     - `base-mismatch` — `offer.Base` does not equal `R`'s staged base (naming `offer.Base`, `R`'s staged base, and the offer path);
     - `immutable-offer-changed` — `landing-offer.json` on disk disagrees with the already-recorded `call.offered` for the same `(call_id, run_id)`;
     - `duplicate-call-id` — `offer.CallID` is already recorded in `call.offered` for a different `run_id`;
     - `missing-session` — no staged session ID exists for `R`.
   - Update `node_runs` (`SET outcome='fault' WHERE run_id=? AND outcome='running'`).
   - Run `closeStaleExaminationTx(tx, rec.LaneID, R, at)`.
3. **Why `ReasonCandidateMismatch` (`"candidate-record-mismatch"`).**
   - It is already registered in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) with `HandlerWhale` / `rung:whale` (respecting [Operating ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [Operating ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions)).
   - It is explicitly retry-clearable (`retry_supersede.go`) and acquittable (`AcquitRun`), and is **not** silently wiped across binary upgrades by `ReleasePreUpgradeSettleFaults` (which only clears `ReasonSettleFailed` infra faults).
   - While the fault stands, `ReadItemFaults` prevents `reconcileParkedObstacles` from running again on later passes, and `item_fault.go` deduplicates identical cleared faults for `(item_id, ReasonCandidateMismatch, run_id)`.
   - Never emit `RefusalNoOp` with a missing-commit diagnostic for an unvalidatable obstacle offer, and never authorize an automatic retry.

---

## 6. Build scope, dedup boundaries, and verification (`D-POL5`)

### 6.1. Dedup boundaries

- **TILLR-471 (`item-request-bb6e1b39fb`):** Owns live obstacle base-validation in `(*Loop).validateLandingOffer` / `(*Loop).settle` turning moved-base obstacle offers into generic `RefusalNoOp` / false repeat. On `217b2a2ce686`, `item-request-bb6e1b39fb` has not landed yet (`git log --grep="bb6e1b39fb\|TILLR-471"` returned zero commits on `217b2a2ce686`). This item MUST NOT rewrite `validateLandingOffer`'s live `landingOfferMismatchError -> RefusalNoOp` branch; instead, `reconcileParkedObstacles` validates replay offers against `R`'s own run-scoped staged base and reports unvalidatable replay offers under `ReasonCandidateMismatch` (`parked-obstacle-offer-invalid (<subcause>)`). Once TILLR-471 lands, any shared validation helper it introduces can be called without changing this contract.
- **TILLR-408 (`item-request-c947147678`):** Owns retries that resume an already-parked session and immediately exit empty. Out of scope here.
- **`item-request-14618fe41f`:** Owns preserved-build auto-rebase. Out of scope here.

### 6.2. Files to change in the build commit

- [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go): call `(*Loop).nodeOutcome` on every loop-level blocked/obstacle/objection exit when `decision.Workflow != nil`, and close a still-`running` `node_runs` row on `landingOfferSettled` for obstacle runs.
- [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go): add `(*Loop).reconcileParkedObstacles` (with store-first + `landing-offer.json` fallback, later-design-answer checks, typed routing, `ReasonCandidateMismatch` invalid-offer hold, and `closeStaleExaminationTx`), and close dangling `running` `node_runs` rows inside `recordBlockAnswerWith` and `saveBlockConflictWithQuota`.
- [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go): invoke `(*Loop).reconcileParkedObstacles` inside `(*Loop).reconcileBeforeAdmission` right after `reconcileOrphanedConflictChecks`.
- [`docs/reference/drain-transitions.md`](../../docs/reference/drain-transitions.md) (build commit only): update [Section 5](../reference/drain-transitions.md#5-obstacle-triage-and-settlement) with the live `node_runs.outcome` write and before-admission parked-obstacle reconciliation rows, and run `just pack-sync` if any pack mirror changes.
- New regression test file `tools/tillr-drain/drain/parked_obstacle_reconcile_test.go` (no new non-test `.go` file in `tools/tillr-drain/drain/`).

### 6.3. Verification contract (failing-first regressions)

1. **Terminal parked `definition` obstacle + `node_runs` `work` `running` (failing-first):** Seed a non-terminal item whose latest run exited `0` (`StateExited`, `EndNormalExit`, no `RESULT:` footer, no refusal/landing/verdict), with `node_runs(node_id='work', outcome='running')` and a valid durable `landing-offer.json` (`tool: "obstacle"`, `kind: "definition"`, matching `R`'s staged `BaseSHAFile`). Assert the pre-fix wedge (`Plan` holds on `run-link-missing` mentioning `node work running`). After running `reconcileBeforeAdmission` / one pass, assert: `call.offered` is recorded, `item.Conflict` is recorded with `RunID == R`, `ObstacleKind == "definition"`, `Status == "raised"`, `WaitingOn == "design"`, `node_runs.outcome == "blocked"`, `node_endings` records the `objection` ending, and `Plan` dispatches `design` (no `run-link-missing`).
2. **Live implicit / `single-worker` obstacle settlement:** Exercise live `(*Loop).settle` on an implicit/`single-worker` workflow run that parks with `obstacle(kind="definition")` and assert `node_runs.outcome == "blocked"` immediately on settlement (and `"refused"` when `routeObstacle` returns a refusal).
3. **Restart and replay idempotence (store-first and disk-fallback):**
   - Run a second pass and construct a fresh `Loop` on the same store after Case 1: assert zero additional `call.offered`, `item.conflict`, `node_endings`, or `drain.examined` events.
   - Seed a store-only `call.offered` (`tool: "obstacle"`) with `landing-offer.json` absent from disk and `node_runs.outcome == "running"`: assert reconciliation still succeeds from the store alone.
4. **Later design-answer landing without repeating design work:**
   - Fixture A (answered conflict on `R`): `item.Conflict` with `RunID == R` is already `Status: "answered"`, `WaitingOn: "build"` (with `call.answered` `Kind: "design-answer"`), while `node_runs.outcome == "running"`. Assert reconciliation updates `node_runs.outcome` to `"blocked"`, does not overwrite or re-raise the conflict, and `Plan` dispatches `build` with `decision.ConflictID` (no `run-link-missing`, no second design turn).
   - Fixture B (later design landing / request amendment / stale base after `R` without a conflict naming `R`): assert reconciliation closes `node_runs.outcome` to `"blocked"` and releases/restages for `build` without raising a duplicate design conflict or holding on `run-link-missing`.
5. **Unvalidatable parked offer preserves evidence and records specific recoverable cause:** Test `base-mismatch`, `incomplete-offer`, `unreadable-json`, and `immutable-offer-changed`. Assert `landing-offer.json` remains intact on disk, `ItemFault` is recorded with `Reason == ReasonCandidateMismatch` and `Detail` starting with `parked-obstacle-offer-invalid (<subcause>):`, `node_runs.outcome == "fault"`, no `RefusalNoOp` or automatic retry is recorded, and a second pass appends no duplicate fault.
6. **Ordinary normal unlinked-exit safety preserved:** Retain `TestSelfHealInterruptedRunLinkMissingAndRespectsCircuitBreaker` in [`tools/tillr-drain/drain/self_heal_orphan_rebased_test.go`](../../tools/tillr-drain/drain/self_heal_orphan_rebased_test.go) passing, plus verify that a normal `StateExited`/`EndNormalExit` run with `node_runs.outcome == "running"` and **no** `call.offered` or `landing-offer.json` stays held as `run-link-missing` across `reconcileBeforeAdmission`.

---

## 7. Decision Ledger

All rows are **designer's decisions**, written on 2026-12-23 from an operator-filed request. The owner may overturn any of them.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-POL1"></a>`D-POL1` | **Designer's decision (the owner may overturn this):** Close the live implicit/`single-worker` blocked handoff by calling `(*Loop).nodeOutcome` on every loop-level blocked/obstacle/objection exit (`"refused"` when `routeObstacle` returns `outcome.refused`, `"blocked"` otherwise) and closing dangling `'running'` `node_runs` rows in `recordBlockAnswerWith`, `saveBlockConflictWithQuota`, and `landingOfferSettled`. Reconcile missed terminal parked obstacles in a new before-admission step `(*Loop).reconcileParkedObstacles` called from `(*Loop).reconcileBeforeAdmission`, reusing `staleBlockedReport`, `routeObstacle`, and `reportedBlock` verbatim. | Letting `selfheal.SelfHealInterruptedRuns` auto-retry `EndNormalExit` runs (breaks the normal unlinked-exit safety boundary). Adding a separate parallel obstacle router inside reconciliation (duplicates `routeObstacle`/`reportedBlock` semantics). Mutating store state inside `(*planner).decide` (the planner is a pure read). | Designer, from operator request, 2026-12-23 | Matches `reconcileOrphanedConflictChecks` in `reconcileBeforeAdmission` (`D-CCPL1`) and existing `workflow.go` stated-objection `nodeOutcome` semantics. |
| <a id="D-POL2"></a>`D-POL2` | **Designer's decision (the owner may overturn this):** Replay after restart is **store-first (`call.offered`) with durable `landing-offer.json` fallback**. When `call.offered` exists for `R`, it is authoritative even if disk scratch is gone (while still checking `equalOffer` if `landing-offer.json` remains on disk). When no `call.offered` exists yet, read `landing-offer.json` from the two standard durable paths, validate `offer.Base` against `R`'s own run-scoped staged base (rebased-base receipt, `RunDir(root, R)/BaseSHAFile`, or recorded decision base — not mutable lane `HEAD`), and persist `call.offered` via `appendLandingCallEvent`. | Always requiring `landing-offer.json` on disk (fails after scratch cleanup or worktree eviction). Validating replay `offer.Base` against the lane's current worktree `HEAD` (falsely rejects valid pre-restart offers after trunk moves or design commits land). | Designer, from operator request, 2026-12-23 | Upholds the immutable single-record call contract in [Section 4.1 of `tillr-landing-call.md`](../reference/tillr-landing-call.md#41-one-record-per-call-one-writer) and survives restarts and trunk movement. |
| <a id="D-POL3"></a>`D-POL3` | **Designer's decision (the owner may overturn this):** Before routing a reconciled obstacle, check for an existing conflict with `RunID == R`, an already-answered/closed `call_id` (`call.answered` / `call.closed`), or a later design answer / request amendment / stale base after `R`. Never re-raise or repeat completed design work: close `node_runs.outcome` to `'blocked'`, record the `objection` ending if absent, run `closeStaleExaminationTx`, and append `workflowReleasedKind` for `call.answered` (`Kind: "design-answer"`) or a later design answer / post-`R` request amendment (or `recordStaleBase` on stale base). For a closed-only call (`call.closed`), do not append `workflowReleasedKind`; excluding `call.answered` / `call.closed` runs once `node_runs.outcome` is terminal keeps every branch strictly idempotent. | Always calling `reportedBlock` on replay (re-raises conflicts or triggers false repeat-obstacle escalations after a design answer already landed). Leaving `node_runs.outcome = 'running'` when a conflict is already `answered` (leaves stale running-node metadata and risks `run-link-missing` if the conflict later closes). | Designer, from operator request, 2026-12-23 | Directly satisfies the request's idempotence and no-repeated-design-work requirements without altering planner conflict semantics. |
| <a id="D-POL4"></a>`D-POL4` | **Designer's decision (the owner may overturn this):** Hold any unvalidatable parked obstacle offer via `(*Loop).holdItemFaultTx` under **`ReasonCandidateMismatch` (`"candidate-record-mismatch"`)** with a closed-set detail prefix `parked-obstacle-offer-invalid (<subcause>): <facts>` (`unreadable-json`, `incomplete-offer`, `base-mismatch`, `immutable-offer-changed`, `duplicate-call-id`, `missing-session`), set `node_runs.outcome = 'fault'`, call `closeStaleExaminationTx`, and preserve `landing-offer.json` and any `call.offered` event untouched. | Introducing a brand-new `Reason*` constant across `drainmodel`, `holdrules`, `holdlifecycle`, `retry_supersede`, and `docintake` (unnecessary cross-package churn when `ReasonCandidateMismatch` already carries the exact unvalidatable-offer contract for `noChangeWorktreeMismatchError`). Emitting `RefusalNoOp` or deleting `landing-offer.json` (destroys evidence and conflates an invalid obstacle with a missing commit). Holding under `ReasonSettleFailed` (auto-cleared on binary upgrade by `ReleasePreUpgradeSettleFaults`). | Designer, from operator request, 2026-12-23 | Matches `noChangeWorktreeMismatchError` in `landing_call.go`, routes to `HandlerWhale` (`rung:whale`) per [Operating rulings 1.1 and 2.6](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), and stays retry-clearable without losing evidence. |
| <a id="D-POL5"></a>`D-POL5` | **Designer's decision (the owner may overturn this):** Implement in `loop.go`, `blocked.go`, and `pass.go`, add `parked_obstacle_reconcile_test.go`, and update [Section 5 of `drain-transitions.md`](../reference/drain-transitions.md#5-obstacle-triage-and-settlement) in the build commit. Leave `validateLandingOffer`'s live moved-base `RefusalNoOp` path untouched so `item-request-bb6e1b39fb` (TILLR-471) owns that boundary cleanly. | Modifying `validateLandingOffer`'s live moved-base refusal path inside this item (violates the TILLR-471 dedup boundary). Updating `drain-transitions.md` (`stage: CURRENT`) before the code lands (violates early-document-landing truthfulness). | Designer, from operator request, 2026-12-23 | Preserves the stated TILLR-471 / TILLR-408 / `item-request-14618fe41f` boundaries and keeps reference docs truthful on trunk. |
