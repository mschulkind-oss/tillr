---
title: "Repair candidate and verdict handoff across trunk history rewrites"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - drain
  - gate
  - rewrite-history
  - recovery
  - design
summary: "Settle the end-to-end candidate and verdict handoff across trunk history rewrites: align rewrite-history candidate discovery with planner event kinds and translate worker_head_sha and retirement_tree_sha across normal replay and keep-ref adoption; clear stale pre-rewrite holds and conflict bindings on CandidateCarriedKind in the planner with warm-cache and cold-restart parity; clear and bind-validate detached gate artifacts (gate.done.json, gate.verdict.json, gate.plan.json) against candidate base_sha and tree(head_sha); and classify deterministic exit-4 gate precondition refusals (including --head is not checked out and unresolvable --head) as PreconditionError faults instead of looping on holdGateNoVerdict."
depends-on:
  - ./landing-principles.md
  - ../reference/operating-rulings.md
  - ../reference/tillr-request-amendment.md
vantage:
  status-chip: true
---

# Repair candidate and verdict handoff across trunk history rewrites

**Status:** 2026-12-23. Decided; not built yet. Every tree fact below was verified on `07ed02f1` by reading the named files and functions. [`D-RHV1`](#D-RHV1) through [`D-RHV4`](#D-RHV4) in the [Decision Ledger](#7-decision-ledger) are **designer's decisions**, written from an operator-filed request; the owner may overturn any of them. No owner ruling is quoted verbatim here.

> **In short.** After `tillr drain rewrite-history`, a waiting candidate can enter repeated gate runs on an obsolete base/head pair or loop indefinitely on `holdGateNoVerdict` without landing or recording an actionable fault. Four interacting seams cause this: `internal/rewritehistory/rewrite.go` discovers a narrower set of candidate-bearing events than the planner, drops embedded candidates on node/graph advances, and leaves stale `worker_head_sha` / `retirement_tree_sha` or unreparented keep-ref heads; `internal/planner/pass.go` does not clear stale pre-rewrite holds or conflict fields on `CandidateCarriedKind`; `drain/steps.go` leaves `gate.verdict.json` and `gate.plan.json` on fresh detached launches and consumes `gate.done.json` / `gate.verdict.json` / `gate.plan.json` without checking candidate bindings; and `tillr-gate` / `drain/steps.go` leave deterministic exit-4 precondition refusals such as `--head is not checked out` and unresolvable `--head` unclassified so they fall into `holdGateNoVerdict`. This design settles all four seams without amending the request, waiving gates, or adding a numeric retry cap.

**Why it matters.** Repeatedly gating an obsolete candidate pair or looping forever on a deterministic precondition refusal wastes capacity, obscures actionable faults, and violates [Landing principle 1](./landing-principles.md#1-a-refusal-must-be-a-verdict), [Landing principle 5](./landing-principles.md#5-only-verdicts-charge), [Landing principle 8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), and [Landing principle 16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr).

**Needs your ruling:** None. Standing rulings ([Landing principles](./landing-principles.md), [Operating rulings](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)) and the saved request words settle the policy: preserve authored candidate custody, never waive gates, never substitute a numeric retry cap for diagnosing deterministic mismatches, and preserve `TestGateNonAncestorErrorHoldsInsteadOfRegating`. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions remain.

---

## 1. Request audit (`P6`) and diagnosis on `07ed02f1`

Auditing the full saved request against [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json) per [Request amendment principles](../reference/tillr-request-amendment.md#11-standing-principles) (`P6`) finds **no `F1`–`F7` flaw**:

- All requested changes and tests are `build`-seat Go work (`F1` does not hold).
- The request explicitly notes that no consumer artifacts were inspected locally and asks to trace and repair the handoff in this repository (`F2` does not hold).
- Every named file and symbol exists on `07ed02f1`: `internal/rewritehistory/rewrite.go`, `internal/planner/pass.go`, `drain/steps.go`, `drain/gate_no_verdict.go`, `ProcessSteps`, and `TestGateNonAncestorErrorHoldsInsteadOfRegating` (`F3` does not hold).
- Scope is bounded to the history-rewrite candidate/verdict handoff, pending-cache restart parity, gate artifact bindings, and deterministic precondition refusal handling (`F4`, `F5`, `F6`, and `F7` do not hold). Criterion `c5` stands as written.

Direct inspection of `07ed02f1` establishes four concrete defect clusters:

1. **`rewrite-history` candidate discovery and translation drift from the planner.**
   - In [`tools/tillr-drain/internal/rewritehistory/rewrite.go`](../../tools/tillr-drain/internal/rewritehistory/rewrite.go), `pendingCandidateKinds` and `readPendingCandidates` omit six event kinds that `FoldPendingHistoryWithMeta` in [`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go) folds as `work.Candidate` updates: `runhistory.CandidateRetirementKind` (`drain.retirement`), `heavyproof.RedCapHeldKind` (`drain.red-cap`), `lanepool.DirtyHeldKind` (`drain.trunk-path-dirty`), `gatespans.GateStallHeldKind` (`drain.gate-stall`), `stager.CandidateReleaseStartedKind` (`drain.candidate-release-started`), and `stager.CandidateLaneKind` (`drain.candidate-lane`). By contrast, `RepairHeldKind` (`drain.repair-held`) in `pass.go` sets only `work.RepairHold` and does not assign `work.Candidate`.
   - `readPendingCandidates` decodes `flowgraph.NodeAdvancedKind` (`drain.node-advanced`) and `flowgraph.GraphChangedKind` (`drain.graph-changed`) into a reduced struct without `candidate` and overwrites `byRun[*e.ObjectID]` with `HasCandidate: false`, whereas `FoldPendingHistoryWithMeta` unmarshals full `PendingWork` including its embedded `Candidate`. A waiting candidate whose latest workflow event is a node or graph advance is therefore missed by `RewriteHistory` even while `writeBaseFiles` and worktree reset advance the checkout to `newTip`.
   - `applyCandidateMap` replaces `info.CandidateRaw` wholesale while only updating extracted `BaseSHA`/`HeadSHA` when non-empty. On normal replay (`Repo.ReplayCandidate` in [`tools/tillr-drain/internal/rewritehistory/replay.go`](../../tools/tillr-drain/internal/rewritehistory/replay.go)), an unpaired candidate (`WorkerHeadOld == HeadOld`) returns empty `WorkerHeadNew`, leaving any prior raw `worker_head_sha` untouched, and a paired replay never recomputes `retirement_tree_sha` (`Candidate.RetirementTreeSHA` in [`tools/tillr-drain/internal/judgesettle/candidate.go`](../../tools/tillr-drain/internal/judgesettle/candidate.go)), which `recoverRetirement` in [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go) checks strictly against `git rev-parse HEAD^{tree}` and `HEAD^1 == WorkerHeadSHA`.
   - In `RewriteHistory`'s keep-ref adoption branch (`keepByRun`), `ReplayCandidate` is invoked without `WorkerHeadOld`, `worker_head_sha` and `retirement_tree_sha` are not updated, and replay errors or conflicts are silently ignored — leaving `hNew = keptOID` parented on the old trunk while setting `base_sha = bNew`.
   - `RewriteHistory` renames `gate.verdict.json` to `gate.verdict.pre-rewrite.json` (discarding rename errors) and does not archive `gate.plan.json` or detached supervisor state files (`gate.face.json`, `gate.done.json`, `gate.detached.json`, `gate.spec.json`).
2. **Planner `CandidateCarriedKind` retains stale pre-rewrite holds and conflict bindings.**
   - In `FoldPendingHistoryWithMeta` ([`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go)), `runhistory.CandidateCarriedKind` updates `work.BaseSHA`, replaces `work.Candidate`, and resets `Gated`, `JudgeLanded`, `Examining`, `Examiner`, and `ExaminationStartedAt`, but leaves `DirtyHold`, `RedCapHold`, `RepairHold`, `GateStall`, `ConflictHeadSHA`, `ConflictTrunkSHA`, `ConflictPaths`, `ReopenedHeadSHA`, and `ReopenedBaseSHA` intact.
   - In [`tools/tillr-drain/internal/gateland/coordinator.go`](../../tools/tillr-drain/internal/gateland/coordinator.go), `GateEligible` rejects work when `HasDirtyHold`, `HasRedCapHold`, or `HasRepairHold` is true, while `LandEligible` accepts `HasDirtyHold` or `HasRedCapHold` as alternatives to `Gated`. A stale pre-rewrite hold therefore both blocks re-gating of the carried candidate and can falsely satisfy `LandEligible` with an embedded pre-rewrite `Candidate`.
   - [`tools/tillr-drain/internal/planner/pending_cache.go`](../../tools/tillr-drain/internal/planner/pending_cache.go) (`LoadFoldedPendingHistoryStateCached`, `ClonePendingHistoryForDelta`, `CloneWorkValue`) folds appended `CandidateCarriedKind` events through the same reducer; `SamePendingAnchor` in [`tools/tillr-drain/internal/runhistory/pending_cache.go`](../../tools/tillr-drain/internal/runhistory/pending_cache.go) compares `Seq`, `At`, `Kind`, and `Payload` without checking `ObjectID` or `ObjectType`.
3. **Detached gate launch and consumption do not clear or bind-validate gate artifacts.**
   - `startOrAttachDetachedGate` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) removes `GateSpansFile`, `GateFastVerdictFile`, `GateChecksFile`, and `change-logs/GateChecksFile` on a fresh launch, but omits `GateVerdictRecord` (`gate.verdict.json`, which `GateWithBinary` in [`tools/tillr-drain/drain/gate_recovery.go`](../../tools/tillr-drain/drain/gate_recovery.go) removes) and `GatePlanRecord` (`gate.plan.json`, omitted by both).
   - `startOrAttachDetachedGate`'s post-start readiness fallback (when `readDetachedGateFace` is false and `readDetachedGateDone` succeeds), `awaitDetachedGate`, and `finishDetachedGate` consume `gate.done.json` without verifying `RunID == candidate.RunID`, `BaseSHA == candidate.BaseSHA`, and `HeadSHA == candidate.HeadSHA`.
   - `gate.VerdictPayload` and `gate.PlanPayload` in [`tools/tillr-gate/gate/gate.go`](../../tools/tillr-gate/gate/gate.go) carry `base_sha` and `tree_sha` (verified by reading both struct definitions: neither carries `head_sha` or `run_id`). `gateFailureContextChecked` (`drain/steps.go`) decodes both `GateVerdictRecord` (`gate.verdict.json`) and `GatePlanRecord` (`gate.plan.json`) without validating `BaseSHA`, `TreeSHA`, or `PlanID` against the current candidate. Four additional readers read `GateVerdictRecord` (`gate.verdict.json`) only (none reads `GatePlanRecord`) without checking `BaseSHA` or `TreeSHA`: `finishDetachedGate` (`drain/steps.go`, pass path via `gate.DecodeVerdict`), `GateWithBinary` (`drain/gate_recovery.go`, pass path via `gate.DecodeVerdict`), `gateErrorTriage` ([`tools/tillr-drain/drain/gate_start_error.go`](../../tools/tillr-drain/drain/gate_start_error.go), via `gate.DecodeVerdict`), and `GateFailingChecksWith` ([`tools/tillr-drain/internal/steps/failing_checks.go`](../../tools/tillr-drain/internal/steps/failing_checks.go), via `json.Unmarshal`, called through `gateFailingChecks` in [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go)).
4. **Deterministic exit-4 gate precondition refusals outside non-ancestor loop on `holdGateNoVerdict`.**
   - In [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go), `changeGateFace` exits `record.ExitExternal` (`4`) before writing any verdict when `--head` is not checked out (`change-gate: could not judge: --head is not checked out`) or when `git rev-parse HEAD` / `git rev-parse <head>^{commit}` fails (currently printing bare `change-gate: could not judge: exit status 128`).
   - In [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go), `checksFace` emits `--base must resolve to an ancestor of --head` for both non-ancestor pairs and unresolvable `--base`.
   - `finishDetachedGate` (`drain/steps.go`) classifies only start errors, `GateNonAncestorError`, `GateCheckDeclarationError`, and usage errors. Any other exit-4 precondition refusal leaves `outcome.ErrorDetail == ""` and `outcome.PreconditionError == false`, routing through `GateErrored` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) into `holdGateNoVerdict` ([`tools/tillr-drain/drain/gate_no_verdict.go`](../../tools/tillr-drain/drain/gate_no_verdict.go)), which re-gates the same broken pair on every pass.

---

## 2. Rewrite-history candidate discovery and translation (`D-RHV1`)

**Designer's decision (from an operator-filed request; the owner may overturn this):** `readPendingCandidates` and candidate carry construction in [`tools/tillr-drain/internal/rewritehistory/rewrite.go`](../../tools/tillr-drain/internal/rewritehistory/rewrite.go) must mirror every candidate-bearing event folded by the planner and keep all commit and tree bindings consistent on `B_new`.

1. **Event-kind parity.** Add `runhistory.CandidateRetirementKind`, `heavyproof.RedCapHeldKind`, `lanepool.DirtyHeldKind`, `gatespans.GateStallHeldKind`, `stager.CandidateReleaseStartedKind`, and `stager.CandidateLaneKind` to `pendingCandidateKinds` and handle them in `readPendingCandidates`:
   - `CandidateRetirementKind` applies its payload directly via `applyCandidateMap` (same shape as `CandidateReadyKind`/`CandidatePreparedKind`).
   - `RedCapHeldKind`, `DirtyHeldKind`, `GateStallHeldKind`, `CandidateReleaseStartedKind`, and `CandidateLaneKind` extract their embedded `"candidate"` map (same wrapper shape as `CandidateAssignedKind`) and apply it via `applyCandidateMap` when present (respecting `CandidateDiscardedKind` for `DirtyHeldKind`, matching `pass.go`).
   - `NodeAdvancedKind` and `GraphChangedKind` decode the optional embedded `candidate` (`map[string]any`) alongside `base_sha` and `decision`. When the payload carries a non-empty embedded `candidate`, apply it; when it omits `candidate` and `byRun[*e.ObjectID]` already has a discovered candidate for the same run, preserve the prior candidate rather than resetting `HasCandidate` to `false`.
2. **Non-destructive candidate-map merge.** `applyCandidateMap` copies and merges incoming keys into `info.CandidateRaw` (rather than discarding prior metadata keys when a partial payload arrives), while always synchronizing `BaseSHA`, `HeadSHA`, `WorkerHeadSHA`, `ObservedTrunk`, `Worktree`, `LaneID`, and `ItemID`.
3. **Complete binding translation on replay.** After `Repo.ReplayCandidate` succeeds:
   - Set `raw["base_sha"] = replayed.BaseNew`, `raw["head_sha"] = replayed.HeadNew`, and `raw["observed_trunk"] = newTip`.
   - When `replayed.WorkerHeadNew != ""`: set `raw["worker_head_sha"] = replayed.WorkerHeadNew`; if `raw["retirement_tree_sha"]` is non-empty, recompute it via `repo.TreeOf(ctx, replayed.HeadNew)` so `recoverRetirement` ([`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go)) accepts the carried maintenance commit.
   - When `replayed.WorkerHeadNew == ""` (unpaired candidate): if `raw["worker_head_sha"]` was set, replace it with `replayed.HeadNew` (or delete it if it matched the old unpaired head) so no pre-rewrite SHA survives; delete any stale `retirement_tree_sha` when no maintenance pair exists.
4. **Fail-closed keep-ref adoption.** In the `keepByRun` branch, pass `WorkerHeadOld: info.WorkerHeadSHA` to `ReplayCandidate` when re-parenting `keptOID` onto `bNew` (or resolve `worker_head_sha` when `keptOID`'s parent already equals `bNew`), translate `worker_head_sha` and recompute `retirement_tree_sha` identically to normal replay, and never silently adopt an unreparented `keptOID` on replay failure: return on replay error, or append a `plannedConflict` whose nested `conflict` (`ConflictedCandidate`) carries `Reason: "rewrite-merge-conflict"` (matching the existing normal-replay conflict branch) when `replayed.Conflict != nil`.
5. **Pre-rewrite gate artifact invalidation.** When `RewriteHistory` archives run-directory gate artifacts, archive `storelog.GatePlanRecord` (`gate.plan.json`) alongside `storelog.GateVerdictRecord` (`gate.verdict.json`), remove stale detached gate supervisor files (`gate.face.json`, `gate.done.json`, `gate.detached.json`, `gate.spec.json`) if present, and surface non-`os.ErrNotExist` errors rather than discarding them.

**Rejected:** silently keeping `hNew = keptOID` on keep-ref replay conflict. Emitting `base_sha = bNew` with a head still parented on the old trunk manufactures a guaranteed non-ancestor gate failure on restart.

---

## 3. Planner `CandidateCarriedKind` hold clearing and cache parity (`D-RHV2`)

**Designer's decision (from an operator-filed request; the owner may overturn this):** Carrying a candidate across a trunk history rewrite starts a fresh gate/land evaluation on the rewritten pair, so every pre-rewrite hold and conflict binding must be cleared on `runhistory.CandidateCarriedKind`.

1. **Clear stale holds and conflict/reopen bindings.** In `FoldPendingHistoryWithMeta` ([`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go)), the `runhistory.CandidateCarriedKind` case must clear:
   - `work.DirtyHold = nil`
   - `work.RedCapHold = nil`
   - `work.RepairHold = nil`
   - `work.GateStall = nil`
   - `work.ConflictHeadSHA = ""`
   - `work.ConflictTrunkSHA = ""`
   - `work.ConflictPaths = nil`
   - `work.ReopenedHeadSHA = ""`
   - `work.ReopenedBaseSHA = ""`
   (matching the hold-clearing discipline already used by `storelog.CandidateRegateKind`).
2. **Eligibility invariant.** Immediately after folding `CandidateCarriedKind` on an active, staged, non-`NoChange` candidate with no examiner, `gateland.GateEligible` returns `true` and `gateland.LandEligible` returns `false`, with `work.BaseSHA == c.BaseSHA` and `work.Candidate.HeadSHA == c.HeadSHA`.
3. **Warm-cache and cold-restart parity.** `LoadFoldedPendingHistoryStateCached` ([`tools/tillr-drain/internal/planner/pending_cache.go`](../../tools/tillr-drain/internal/planner/pending_cache.go)) must produce an identical `PendingWork` on a warm incremental fold of `CandidateCarriedKind` as a cold restart fold from sequence zero. Extend `SamePendingAnchor` ([`tools/tillr-drain/internal/runhistory/pending_cache.go`](../../tools/tillr-drain/internal/runhistory/pending_cache.go)) to also compare `ObjectType` and `ObjectID` (with safe nil-pointer equality) so an anchor identity mismatch cannot reuse a stale cached prefix.

**Rejected:** rewriting embedded `Candidate` structs inside old holds in place. Those holds described pre-rewrite trunk or gate conditions (`trunk-path-dirty`, `red-cap`, `gate-stall`, `repair-held`) that no longer apply to the carried commit.

---

## 4. Detached gate artifact cleanup and candidate binding validation (`D-RHV3`)

**Designer's decision (from an operator-filed request; the owner may overturn this):** No gate pass, failure, or error triage may consume a `gate.done.json`, `gate.verdict.json`, or `gate.plan.json` from a different `(RunID, BaseSHA, HeadSHA / TreeSHA)` binding.

1. **Clear verdict and plan before every fresh launch.**
   - `startOrAttachDetachedGate` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)) removes `GateVerdictRecord` (`gate.verdict.json`) and `GatePlanRecord` (`gate.plan.json`) alongside `GateSpansFile`, `GateFastVerdictFile`, `GateChecksFile`, and `change-logs/GateChecksFile` whenever starting a new detached gate process.
   - `GateWithBinary` ([`tools/tillr-drain/drain/gate_recovery.go`](../../tools/tillr-drain/drain/gate_recovery.go)) adds `GatePlanRecord` to its existing cleanup list for parity.
2. **Revalidate `gate.done.json` identity on every read.**
   - Define a single predicate `detachedGateDoneMatches(d detachedGateDone, candidate Candidate) bool` checking `d.RunID == candidate.RunID && d.BaseSHA == candidate.BaseSHA && d.HeadSHA == candidate.HeadSHA`.
   - Enforce it in `startOrAttachDetachedGate` (both `consumeDone` and the post-start `!ok` face-missing fallback), `awaitDetachedGate`, and `finishDetachedGate`. A mismatched `gate.done.json` in `finishDetachedGate` returns an external error rather than attributing another pair's exit code to `candidate`.
3. **Validate `gate.verdict.json` and `gate.plan.json` against `BaseSHA` and `tree(HeadSHA)`.**
   - Because `gate.VerdictPayload` and `gate.PlanPayload` ([`tools/tillr-gate/gate/gate.go`](../../tools/tillr-gate/gate/gate.go)) record `base_sha` and `tree_sha` (no `head_sha` or `run_id`), resolve the candidate's expected tree SHA via `git rev-parse <head>^{tree}` in `candidate.Worktree` (falling back to `s.Root` if needed).
   - A verdict payload matches `candidate` only when `v.BaseSHA == candidate.BaseSHA` and (when expected tree is resolvable) `v.TreeSHA == expectedTreeSHA`. When `gate.plan.json` is also present, require `p.BaseSHA == candidate.BaseSHA`, `p.TreeSHA == expectedTreeSHA`, and (when both carry `PlanID`) `v.PlanID == p.PlanID`.
   - **Pass path (`finishDetachedGate` and `GateWithBinary`):** both pass paths decode `GateVerdictRecord` (`gate.verdict.json`) only (neither adds a `GatePlanRecord` reader). If `gate.verdict.json` exists with non-empty `BaseSHA` or `TreeSHA` that conflicts with `candidate`, refuse to accept the pass as matching (classify as `GateErrored` with a clear binding-mismatch `ErrorDetail` rather than silently consuming an obsolete verdict or `inherited-pass`). Keep compatibility with minimal synthetic test fixtures that write no `gate.verdict.json` or omit `base_sha`/`tree_sha` on non-standard test scripts.
   - **Fail path (`gateFailureContextChecked`):** validates both `GateVerdictRecord` and `GatePlanRecord` (which it already decodes). When either carries non-empty `BaseSHA`/`TreeSHA` that does not match `candidate` (or when both carry `PlanID` and `v.PlanID != p.PlanID`), return a binding-mismatch error so `finishDetachedGate` records `GateErrored` with an explicit `ErrorDetail` instead of citing stale failing check IDs or suspect paths.
   - **Error triage and failing-check log readers (`gateErrorTriage` in `drain/gate_start_error.go`, `GateFailingChecksWith` in `internal/steps/failing_checks.go`):** ignore any `gate.verdict.json` whose non-empty `BaseSHA`/`TreeSHA` does not match `candidate`, so stale pre-rewrite check logs never drive error classification.

**Rejected:** widening `gate.VerdictPayload` schema with a new mandatory `head_sha` field. `base_sha` + `tree_sha` already uniquely bind the judged tree diff and preserve wire compatibility with existing gate binaries and test fixtures.

---

## 5. Deterministic gate precondition refusal classification (`D-RHV4`)

**Designer's decision (from an operator-filed request; the owner may overturn this):** Deterministic exit-4 candidate-binding refusals emitted before any verdict exists must be classified as `outcome.PreconditionError = true` with an actionable `ErrorDetail`, routing through `(*Loop).candidateFault` (`ReasonCandidateMismatch`) in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) instead of looping in `holdGateNoVerdict`.

1. **Explicit diagnostic for unresolvable `--head` in `tillr-gate`.**
   - In `changeGateFace` ([`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go)), when `git rev-parse <head>^{commit}` fails, emit a clear refusal naming `--head` (for example `change-gate: could not judge: --head %s could not be resolved: %v`) instead of bare `change-gate: could not judge: exit status 128`, and similarly name `HEAD` when `git rev-parse HEAD` fails. Keep `record.ExitExternal` (`4`) and keep the exact existing `--head is not checked out` string unchanged.
2. **Precondition classifiers in `internal/gatespans/` and `drain/steps.go`.**
   - Preserve `GateNonAncestorError`, `GateCheckDeclarationError`, `TestGateNonAncestorErrorHoldsInsteadOfRegating`, and `TestProcessStepsGateClassifiesNonAncestorRefusal` without weakening or altering them.
   - Add deterministic precondition classifiers in `tools/tillr-drain/internal/gatespans/` (bridged in `tools/tillr-drain/drain/gatespans_bridge.go` and called in `finishDetachedGate` in `drain/steps.go`) for:
     - `--head is not checked out` (`change-gate: could not judge: --head is not checked out`);
     - unresolvable `--head` (`--head ... could not be resolved`);
     - unresolvable `--base` if surfaced outside the existing non-ancestor message.
   - Every classifier ignores stderr/triage containing `killed by a signal` (matching `GateNonAncestorError`), formats an actionable `ErrorDetail` naming the candidate's `HeadSHA` (and `BaseSHA` where relevant) plus the remedy (restage the lane or run `tillr drain retry`), and sets `outcome.PreconditionError = true`.
3. **No numeric retry cap and no gate waiver.**
   - `holdGateNoVerdict` ([`tools/tillr-drain/drain/gate_no_verdict.go`](../../tools/tillr-drain/drain/gate_no_verdict.go)) retains its existing semantics for genuine transient no-verdict errors (signal kills, interrupted runs, unclassified external exits).
   - `(*Loop).candidateFault` preserves authored candidate custody (never drops or supersedes successful worker commits) and never raises `GateStartFailed` or calls `acquitInstalledGateFault`.

**Rejected:** adding a numeric retry cap to `holdGateNoVerdict`. A numeric cap violates the saved request words and [Landing principle 8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which): deterministic binding mismatches must be diagnosed on the first refusal, while transient no-verdict runs remain uncounted.

---

## 6. Build scope, boundaries, and verification

1. **Do not duplicate commit `1956ca82`.** `Loop.proveCarriedHeads` and `dropStaleCarriedHead` in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) already prove and selectively clear stale carried donors at staging time; leave that contract intact.
2. **Sync pack mirror when required.** Keep `yolo-packs/tillr/` synchronized if the repository gate checks mirror parity for edited Go files under `tools/tillr-drain/` or `tools/tillr-gate/`.
3. **Required targeted verification (criterion `c5` and request verify clause).** The lane `go` shim (`tools/tillr-run/shims/lib/go.sh`) allows narrow `-run '^Test...$'` test runs and compile checks (`go -C tools/tillr-drain test -exec true ./...`). Add and run focused regression tests covering:
   - **End-to-end rewrite-history + loop restart (`c5`):** modelled on `TestRewriteHistory20261125FiveCandidatesAndConflict` in [`tools/tillr-drain/drain/rewrite_history_integration_test.go`](../../tools/tillr-drain/drain/rewrite_history_integration_test.go), reproduce a waiting candidate (including retirement / hold / node-advance events) carried across `rewritehistory.RewriteHistory`, restart/reconstruct `Loop`, and prove each gate receives the rewritten `BaseSHA`/`HeadSHA`, consumes the matching verdict, and lands (plus a companion case where an invalid/mismatched checkout produces an actionable `ReasonCandidateMismatch` fault on pass 1 with zero `ReasonGateNoVerdict` repeats).
   - **Rewrite-history discovery & binding translation unit tests:** cover `CandidateRetirementKind` (`retirement_tree_sha` recomputation verified against `recoverRetirement`), embedded candidates on `NodeAdvancedKind`/`GraphChangedKind` and hold/lane events (`RedCapHeldKind`, `DirtyHeldKind`, `GateStallHeldKind`, `CandidateLaneKind`), unpaired `worker_head_sha` cleanup, and fail-closed keep-ref adoption conflict handling.
   - **Planner hold-clearing and warm-cache vs cold-restart parity tests:** verify `CandidateCarriedKind` clears `DirtyHold`, `RedCapHold`, `RepairHold`, `GateStall`, and conflict/reopen fields so `GateEligible` is true and `LandEligible` is false, and prove identical folded `PendingWork` between warm `LoadFoldedPendingHistoryStateCached` and cold `ReadPendingHistoryState`.
   - **Real `ProcessSteps.Gate` artifact handoff and precondition tests:** prove `startOrAttachDetachedGate` clears stale `gate.verdict.json` and `gate.plan.json`, prove mismatched `gate.done.json` and mismatched `gate.verdict.json` (`base_sha`/`tree_sha`) are never consumed as matching, prove `--head is not checked out` and unresolvable `--head` classify as `PreconditionError = true` and hold on `ReasonCandidateMismatch` without re-gating, and confirm `TestGateNonAncestorErrorHoldsInsteadOfRegating` and `TestProcessStepsGateClassifiesNonAncestorRefusal` stay green.

---

## 7. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-RHV1"></a>`D-RHV1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Align `rewritehistory.readPendingCandidates` with all candidate-bearing planner events (`drain.retirement`, `drain.red-cap`, `drain.trunk-path-dirty`, `drain.gate-stall`, `drain.candidate-release-started`, `drain.candidate-lane`, plus embedded candidates on `drain.node-advanced`/`drain.graph-changed`), merge `CandidateRaw` non-destructively, translate `worker_head_sha` and recompute `retirement_tree_sha` on replay, fail closed on keep-ref replay errors/conflicts, and archive `gate.plan.json` and detached gate files alongside `gate.verdict.json`. **Rejected:** silently keeping unreparented `keptOID` with `base_sha = bNew`. | 2026-12-23, designer | Prevents dropped candidates, stale retirement trees, and synthetic non-ancestor pairs after trunk history rewrites. |
| <a id="D-RHV2"></a>`D-RHV2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Clear `DirtyHold`, `RedCapHold`, `RepairHold`, `GateStall`, `ConflictHeadSHA`, `ConflictTrunkSHA`, `ConflictPaths`, `ReopenedHeadSHA`, and `ReopenedBaseSHA` on `CandidateCarriedKind` in `planner.FoldPendingHistoryWithMeta`, and compare `ObjectType`/`ObjectID` in `runhistory.SamePendingAnchor`. **Rejected:** rewriting embedded candidates inside pre-rewrite holds. | 2026-12-23, designer | Prevents stale holds from blocking `GateEligible` or falsely satisfying `LandEligible`, and keeps warm pending-cache and cold restart folds identical. |
| <a id="D-RHV3"></a>`D-RHV3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Clear `GateVerdictRecord` and `GatePlanRecord` on fresh detached gate launch (`startOrAttachDetachedGate`, plus `GatePlanRecord` in `GateWithBinary`), revalidate `gate.done.json` `RunID`/`BaseSHA`/`HeadSHA` on every read (including the post-start fallback and `awaitDetachedGate`), and bind-validate `gate.verdict.json`/`gate.plan.json` against `candidate.BaseSHA` and `tree(candidate.HeadSHA)` across pass, fail, and error triage readers. **Rejected:** adding a new mandatory `head_sha` field to `gate.VerdictPayload`. | 2026-12-23, designer | Guarantees an obsolete pair's verdict, plan, done record, or check logs can never be consumed for a rewritten candidate while preserving wire compatibility. |
| <a id="D-RHV4"></a>`D-RHV4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Emit an explicit `--head` resolution error in `tools/tillr-gate/change_gate.go` and classify deterministic exit-4 precondition refusals (`--head is not checked out`, unresolvable `--head`/`--base`) as `PreconditionError = true` routing to `candidateFault` (`ReasonCandidateMismatch`), preserving `TestGateNonAncestorErrorHoldsInsteadOfRegating` and authored candidate custody. **Rejected:** adding a numeric retry cap to `holdGateNoVerdict` or waiving gates. | 2026-12-23, designer | Turns deterministic binding mismatches into immediate actionable faults on pass 1 without masking transient gate failures or discarding worker work. |
