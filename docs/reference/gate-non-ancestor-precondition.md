---
title: "Gate non-ancestor precondition guard and exit 4 classification"
status: accepted
stage: CURRENT
verified: 2026-12-08
verified_commit: 9baf86462b8ad7b3d25e614118b7f18e0f4d8c4b
covers:
  - tools/tillr-gate/checks.go
  - tools/tillr-drain/internal/gatespans/gate_non_ancestor_error.go
  - tools/tillr-drain/internal/gatespans/gate_non_ancestor_error_test.go
  - tools/tillr-drain/internal/steps/gate_outcome.go
  - tools/tillr-drain/drain/gatespans_bridge.go
  - tools/tillr-drain/drain/steps.go
  - tools/tillr-drain/drain/trunk_repair.go
  - tools/tillr-drain/drain/trunk_repair_test.go
  - tools/tillr-drain/drain/loop.go
  - tools/tillr-drain/drain/fixer_gate.go
  - tools/tillr-drain/drain/fixer_gate_test.go
  - tools/tillr-drain/drain/gate_non_ancestor_error_test.go
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/drain/retry_supersede.go
tags:
  - tillr
  - drain
  - gate
  - landing
  - reference
summary: "How tillr-drain prevents infinite gate-no-verdict loops when a candidate's base_sha is not an ancestor of its head_sha: a broadened pre-gate ancestry guard replays off-base candidates onto base_sha where safe or holds immediately as candidate-record-mismatch where replay is disallowed, and defense-in-depth classification turns tillr-gate exit 4 ('--base must resolve to an ancestor of --head') directly into a non-retryable candidate-record-mismatch hold."
vantage:
  status-chip: true
---

# Gate non-ancestor precondition guard and exit 4 classification

**Status:** Verified 2026-12-08 against `9baf86462b8ad7b3d25e614118b7f18e0f4d8c4b`. Both defense
layers are built on `main` (`5f367f4d` for exit-4 classification and non-retryable hold routing;
`29c5d590` for the broadened pre-gate ancestry guard). Designer's decisions [`D-GNA1`](#D-GNA1)
through [`D-GNA4`](#D-GNA4) (synthesized from Flapboard TILLR-15 and standing rulings; open to
owner overturn) are preserved in [Why it's this way](#5-why-its-this-way).

When a candidate's recorded `base_sha` is not an ancestor of its `head_sha`, `tillr-gate checks`
cannot derive a valid diff and exits deterministically with `record.ExitExternal` (`4`) and
`--base must resolve to an ancestor of --head`. `tillr-drain` prevents that deterministic refusal
from looping on `gate-no-verdict` through two cooperating layers: (1) a pre-gate ancestry guard
that mechanically replays `fork..head` onto `base_sha` wherever safe and holds immediately as
`candidate-record-mismatch` where replay is disallowed or fails, and (2) defense-in-depth
classification of exit `4` non-ancestor refusals directly into `candidate-record-mismatch` without
invoking installed-gate acquittal (probing direct gate execution to blame the installed `tillr-gate`
binary) or `gate-no-verdict` (the retryable hold for a gate run that exited without a verdict).

| Component | Lives in |
| :--- | :--- |
| Deterministic `--base` ancestry precondition check (`record.ExitExternal` = `4`) | [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) (`checksFace`) |
| Pre-gate off-base replay and disallowed-replay ancestry check | [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) (`replayOffBaseCandidate`, `disallowedReplayReason`, `disallowedReplayDetail`, `verifyPreGateAncestry`), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`Loop.verifyStepOnce`) |
| Pure exit-4 non-ancestor signature matcher and detail formatter | [`tools/tillr-drain/internal/gatespans/gate_non_ancestor_error.go`](../../tools/tillr-drain/internal/gatespans/gate_non_ancestor_error.go) (`GateNonAncestorError`, `GateNonAncestorDetail`, `IsGateNonAncestorDetail`), bridged via [`tools/tillr-drain/drain/gatespans_bridge.go`](../../tools/tillr-drain/drain/gatespans_bridge.go) |
| Structured precondition-error outcome flag and span classification | [`tools/tillr-drain/internal/steps/gate_outcome.go`](../../tools/tillr-drain/internal/steps/gate_outcome.go) (`GateOutcome.PreconditionError`), [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) (`ProcessSteps.finishDetachedGate`) |
| Non-retryable `candidate-record-mismatch` routing (ordinary and fixer gates) | [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`Loop.verifyStepOnce`), [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) (`Loop.settleFixerGate`) |
| Hold rule mapping and retry supersession for `candidate-record-mismatch` | [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) (`"candidate-record-mismatch"` -> `HandlerWhale` / `rung:whale`), [`tools/tillr-drain/drain/retry_supersede.go`](../../tools/tillr-drain/drain/retry_supersede.go) (`ReasonCandidateMismatch`) |
| Regression coverage | [`tools/tillr-drain/internal/gatespans/gate_non_ancestor_error_test.go`](../../tools/tillr-drain/internal/gatespans/gate_non_ancestor_error_test.go), [`tools/tillr-drain/drain/gate_non_ancestor_error_test.go`](../../tools/tillr-drain/drain/gate_non_ancestor_error_test.go), [`tools/tillr-drain/drain/fixer_gate_test.go`](../../tools/tillr-drain/drain/fixer_gate_test.go) (`TestSettleFixerGatePhaseTwoAndEmptyIDs`), [`tools/tillr-drain/drain/trunk_repair_test.go`](../../tools/tillr-drain/drain/trunk_repair_test.go) (`TestReplayOffBaseCandidateBroadenedPaths`, `TestPreGateNonAncestorDisallowedReplayHolds`) |

**Reads with:** [Gate](./gate.md) (`ExitExternal` and check preconditions),
[Landing principles](../design/landing-principles.md) (verdicts vs. machinery faults,
state-changing passes, and no looping), and [Operating rulings](./operating-rulings.md)
(automatic drain recovery and escalation).

**Terms:**

- **Off-base candidate:** A candidate whose `HeadSHA` does not have `BaseSHA` as an ancestor
  (`git merge-base --is-ancestor BaseSHA HeadSHA` fails).
- **Precondition refusal:** A deterministic `tillr-gate checks` exit `4` (`record.ExitExternal`)
  refusing to judge a `(base, head)` pair because `--base must resolve to an ancestor of --head`.
- **Installed-gate acquittal:** The drain's fault probe (`acquitInstalledGateFault` in
  [`tools/tillr-drain/drain/gate_recovery.go`](../../tools/tillr-drain/drain/gate_recovery.go)) that
  re-runs gate checks directly on a candidate's worktree after a `GateErrored` outcome to determine
  whether the installed `tillr-gate` binary is defective.
- **`gate-no-verdict`:** The retryable hold (`holdGateNoVerdict`) recorded when a gate run exits
  without producing a verdict, which re-gates the candidate on subsequent ticks.
- **`candidate-record-mismatch`:** The non-retryable item-fault hold (`ReasonCandidateMismatch` in
  [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go))
  recorded when a candidate's workspace commits do not match its recorded attempt; routed to the
  [whale](./authority-not-approval.md#terms) (`HandlerWhale` / `rung:whale`) and superseded by
  `tillr drain retry`.

---

## 1. Precondition boundary and why `merge-base` substitution is forbidden

In [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go), `checksFace` verifies
`git merge-base --is-ancestor effectiveBase *head` before deriving the changed-file set. When
`effectiveBase` is not an ancestor of `*head`, `tillr-gate` prints
`tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: <err>` to stderr
and exits `record.ExitExternal` (`4`). For an unchanged `(base, head)` pair, this answer is
deterministic on every invocation.

`tillr-drain` never substitutes `merge-base(base, head)` as `--base` while leaving
`candidate.HeadSHA` un-rebased onto `candidate.BaseSHA` ([`D-GNA1`](#D-GNA1)):

- `tillr-land` checks that `gate.verdict` binds `(base_sha, head_sha^{tree})`: a verdict recorded
  against `merge-base` fails `verdict-mismatch` at landing time.
- Squashing `base_sha..head_sha` onto `trunk_before` when `head_sha` does not descend from
  `base_sha` would silently revert every commit in `merge-base..base_sha`.

Mechanical recovery therefore preserves `BaseSHA` and advances `HeadSHA` by replaying `fork..head`
onto `BaseSHA`.

---

## 2. Layer 1 — Pre-gate ancestry guard

Before `Loop.verifyStepOnce` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go))
invokes `Steps.Gate`, it enforces ancestry on every candidate with non-empty `Worktree`, `BaseSHA`,
and `HeadSHA` ([`D-GNA2`](#D-GNA2)):

1. **Broadened mechanical replay (`replayOffBaseCandidate`).** In
   [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go),
   `Loop.replayOffBaseCandidate` runs `git merge-base --is-ancestor candidate.BaseSHA candidate.HeadSHA`
   across ordinary candidates, `l.nonLanding` consumer repositories, explicit `candidate.BaseRef != ""`
   candidates, `candidate.LandingKind == "early"` candidates (when `WorkerHeadSHA == ""`), and
   `IsTrunkFixer` / `IsRemoteSyncItem` candidates.
   - If `BaseSHA` is already an ancestor of `HeadSHA`, the candidate proceeds unchanged.
   - If `ctx` is canceled during the git check, `ctx.Err()` is returned without recording a fault.
   - On an off-base pair where replay is allowed, `replayOffBaseCandidate` computes
     `fork = merge-base(BaseSHA, HeadSHA)` and replays `fork..HeadSHA` onto `BaseSHA` under
     `withLaneIndexLock`. On clean replay, `candidate.HeadSHA` updates to the replayed commit
     (recording `RebasedFromHead` and `candidatePreparedKind` in the store) and gating proceeds
     normally. On merge conflict, the rebase aborts, the lane restores `candidate.HeadSHA`, and
     `Loop.verifyStepOnce` routes the candidate to `conflictFix`. On disjoint history or a
     non-conflict replay error, `Loop` holds immediately via `l.candidateFault`
     (`ReasonCandidateMismatch` = `candidate-record-mismatch`).
2. **Immediate hold where replay is disallowed.** When mechanical replay is disallowed —
   `candidate.WorkerHeadSHA != ""` (bound maintenance tree) or `l.laneForkTarget(candidate.LaneID) != ""`
   (fork delivery lane), identified by `Loop.disallowedReplayReason` — `replayOffBaseCandidate`
   does not invoke `Steps.Gate`. It holds the item immediately via `l.candidateFault` with
   `disallowedReplayDetail`, naming `base_sha`, `head_sha`, why mechanical replay was disallowed,
   and the remedy (`restage the lane or run tillr drain retry`).
3. **Detached-gate reattach guard (`verifyPreGateAncestry`).** On the `reattaching` branch in
   `Loop.verifyStepOnce`, `Loop.verifyPreGateAncestry` runs the same `merge-base --is-ancestor`
   check before reattaching; if it fails (and `ctx.Err() == nil`), it holds immediately via
   `l.candidateFault` with reason `"reattaching to a detached gate"`.
4. **Degenerate inputs.** When `Worktree`, `BaseSHA`, or `HeadSHA` is empty, Layer 1 is a no-op
   and Layer 2 remains active as defense in depth.

---

## 3. Layer 2 — Exit 4 non-ancestor classification and non-retryable hold

Layer 2 ensures that even if a non-ancestor `(base, head)` reaches a gate step (for example in fake
step fixtures, a detached gate started before a lane reset, or any future code path), `tillr-drain`
never records `gate-no-verdict` or loops ([`D-GNA3`](#D-GNA3), [`D-GNA4`](#D-GNA4)):

1. **Pure classifier (`tools/tillr-drain/internal/gatespans`).**
   [`gate_non_ancestor_error.go`](../../tools/tillr-drain/internal/gatespans/gate_non_ancestor_error.go)
   (bridged into `drain` via [`gatespans_bridge.go`](../../tools/tillr-drain/drain/gatespans_bridge.go))
   provides:
   - `GateNonAncestorError(stderr, triage string) bool`: case-insensitive match for
     `"--base must resolve to an ancestor of --head"` in either `stderr` or `triage`, returning
     `false` if either mentions `"killed by a signal"`.
   - `GateNonAncestorDetail(baseSHA, headSHA, stderr, triage string) string`: produces the
     deterministic detail
     `gate precondition refused: candidate base_sha <base> is not an ancestor of head_sha <head> (<line>); remedy: restage the lane or run tillr drain retry`.
   - `IsGateNonAncestorDetail(detail string) bool`: matches the `gate precondition refused: candidate base_sha ` prefix.
2. **Structured outcome (`GateOutcome.PreconditionError`).**
   [`tools/tillr-drain/internal/steps/gate_outcome.go`](../../tools/tillr-drain/internal/steps/gate_outcome.go)
   adds `PreconditionError bool` to `GateOutcome`. In `ProcessSteps.finishDetachedGate`
   ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)), when
   `outcome.Outcome == GateErrored` and `outcome.ErrorDetail == ""`, `gateStartErrorDetail` is
   checked first, followed by `gateNonAncestorError(span.StderrTail, triage)` before
   `gateUsageError`. When matched, `outcome.ErrorDetail` is populated via `gateNonAncestorDetail`
   and `outcome.PreconditionError` is set to `true`.
3. **Direct hold as `candidate-record-mismatch` without acquittal.**
   - In `Loop.verifyStepOnce` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go),
     `case GateErrored:`), when `gate.PreconditionError || isGateNonAncestorDetail(gate.ErrorDetail)`
     holds, the loop skips `acquitInstalledGateFault`, `recordGateStartFailed`, and
     `holdGateNoVerdict`, and holds the item immediately via `l.candidateFault(ctx, candidate, detail)`
     (`ReasonCandidateMismatch` = `candidate-record-mismatch`), releasing the lane with zero
     `gate-no-verdict` waits.
   - In `Loop.settleFixerGate` ([`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go)),
     Phase 2 pre-merge gate errors with `gate.PreconditionError || isGateNonAncestorDetail(gate.ErrorDetail)`
     likewise route to `l.candidateFault` instead of `l.gateFault` (`gate-harness-error`).
   - `candidate-record-mismatch` maps in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)
     to `HandlerWhale` (`rung:whale`), renders in `tillr drain why` and `tillr-view waiting`, and
     is superseded cleanly by `tillr drain retry`
     ([`tools/tillr-drain/drain/retry_supersede.go`](../../tools/tillr-drain/drain/retry_supersede.go)).

---

## 4. State ownership, concurrency, and invariants

- **One writer:** `Loop` owns `candidatePreparedKind` (when Layer 1 updates `candidate.HeadSHA`
  after clean replay) and item-fault holds (`l.candidateFault` / `ReasonCandidateMismatch`).
  `ProcessSteps.finishDetachedGate` is read-only with respect to git history and only classifies
  completed gate stderr/triage into `GateOutcome`.
- **Concurrency:** Layer 1 acquires the lane's index lock (`withLaneIndexLock`) around
  `git rebase --onto`. Layer 2 is pure string classification on the completed gate span with no
  shared mutable state.
- **Invariants:**
  - `merge-base(base, head)` is never passed as `--base` to `tillr-gate` for an un-rebased `head`.
  - A gate exit `4` carrying `--base must resolve to an ancestor of --head` never records
    `gate-no-verdict`, never invokes `acquitInstalledGateFault`, and never raises
    `gate-start-failed`.
  - Every off-base candidate either replays cleanly onto `BaseSHA` before gating, routes a replay
    conflict to `conflictFix`, or holds immediately on the first pass as `candidate-record-mismatch`
    with `0` `gate-no-verdict` dispatches.

---

## 5. Why it's this way

Before `5f367f4d` and `29c5d590`, `replayOffBaseCandidate` skipped `nonLanding`, `BaseRef`,
`early`, `fixer`/`remote-sync`, `WorkerHeadSHA`, fork-lane, and `reattaching` candidates, while
`ProcessSteps` left `tillr-gate` exit `4` (`--base must resolve to an ancestor of --head`)
unclassified. Any off-base candidate hitting those paths looped indefinitely on `gate-no-verdict`
because `acquitInstalledGateFault` re-ran direct checks on the same non-ancestor pair and failed
the same check on every pass — violating
[Landing principles §4](../design/landing-principles.md#4-every-outcome-is-state-changing),
[§6](../design/landing-principles.md#6-a-budget-escalates-it-does-not-loop), and
[§8](../design/landing-principles.md#8-a-gate-that-cannot-answer-must-say-which).

### Designer's decisions (owner may overturn)

All entries below are **designer's decisions** (synthesized from Flapboard TILLR-15 and standing
rulings on 2026-12-07), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-GNA1"></a>`D-GNA1` | **Replay onto `BaseSHA`, never substitute `merge-base` as `--base`.** Recover off-base candidates by rebasing `fork..head` onto `BaseSHA`; never invoke `tillr-gate --base <merge-base>` for an un-rebased `head`. | Designer (from TILLR-15; owner may overturn), 2026-12-07 | Preserves `tillr-land`'s `(base_sha, head_sha^{tree})` verdict binding and prevents silent reverts of `fork..base` ([Landing principles §2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once)). |
| <a id="D-GNA2"></a>`D-GNA2` | **Broaden pre-gate ancestry guard to all candidates.** Replay off-base candidates across `nonLanding`, `BaseRef != ""`, `early` (without `WorkerHeadSHA`), and `fixer`/`remote-sync` paths; for paths where replay is disallowed (`WorkerHeadSHA != ""`, fork lanes, reattach), check ancestry and hold immediately as `candidate-record-mismatch` without calling the gate. | Designer (from TILLR-15; owner may overturn), 2026-12-07 | Closes the bypasses that let consumer repos and resumed sessions reach `tillr-gate` with non-ancestor `(base, head)` pairs. |
| <a id="D-GNA3"></a>`D-GNA3` | **Classify gate exit `4` non-ancestor refusal in `internal/gatespans` and `ProcessSteps.finishDetachedGate`.** Match `"--base must resolve to an ancestor of --head"` in stderr/triage and populate `GateOutcome.ErrorDetail` + `GateOutcome.PreconditionError = true`. | Designer (from TILLR-15; owner may overturn), 2026-12-07 | Defense in depth: guarantees no code path can loop on `gate-no-verdict` when `tillr-gate` rejects `--base`/`--head` ancestry ([Landing principles §4](../design/landing-principles.md#4-every-outcome-is-state-changing), [§6](../design/landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§8](../design/landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)). |
| <a id="D-GNA4"></a>`D-GNA4` | **Hold non-ancestor precondition faults as `candidate-record-mismatch` without installed-gate acquittal.** Route `GateOutcome.PreconditionError` to `l.candidateFault` (`ReasonCandidateMismatch`), skipping `acquitInstalledGateFault` and `gate-start-failed`. | Designer (from TILLR-15; owner may overturn), 2026-12-07 | Matches `replayOffBaseCandidate` fault semantics, avoids false gate-binary defect filings, and integrates with `HandlerWhale` (`rung:whale`) and `tillr drain retry`. |
