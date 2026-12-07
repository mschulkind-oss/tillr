---
title: "Restage or hold instead of looping on gate exit 4 (--base not ancestor of --head) — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-07
planning-actions: none
depends-on:
  - gate-non-ancestor-precondition.md
summary: "Surveyed at commit 2d667ad89eb6: classifies tillr-gate exit 4 ('--base must resolve to an ancestor of --head') as a non-retryable candidate-record-mismatch fault and closes the pre-gate ancestry guard bypasses in tools/tillr-drain across two single-commit build slices (gna1 and gna2) with zero open-question waits."
---

# Restage or hold instead of looping on gate exit 4 (`--base` not ancestor of `--head`) — implementation plan

**Design:** [`gate-non-ancestor-precondition.md`](./gate-non-ancestor-precondition.md)
**Tree surveyed at:** `2d667ad89eb6` (2026-12-07)

All decisions ([`D-GNA1`](./gate-non-ancestor-precondition.md#D-GNA1)–[`D-GNA4`](./gate-non-ancestor-precondition.md#D-GNA4)) are designer's engineering decisions (from Flapboard TILLR-15 and standing [Landing Principles](./landing-principles.md) [§1](./landing-principles.md#1-a-refusal-must-be-a-verdict)–[§4](./landing-principles.md#4-every-outcome-is-state-changing), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which) and [Operating Rulings](../reference/operating-rulings.md) [§1.1](../reference/operating-rulings.md#11-the-whale-is-optional--abolish-operator_next), [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)), which the owner may overturn. Tasks `gna1` and `gna2` wait on zero open questions.

## Ground truth on HEAD (`2d667ad89eb6`)

- **Gate precondition exit `4`:** `checksFace` in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) exits `record.ExitExternal` (`4`) with `tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: <err>`.
- **Unclassified in `ProcessSteps.Gate`:** [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) runs `gateStartErrorDetail` and `gateUsageError` (`gatespans.GateUsageError` in [`tools/tillr-drain/internal/gatespans/gate_usage_error.go`](../../tools/tillr-drain/internal/gatespans/gate_usage_error.go)); neither matches `--base must resolve to an ancestor of --head`, leaving `outcome.ErrorDetail == ""` and looping on `holdGateNoVerdict` (`gate-no-verdict`) in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go).
- **Partial pre-gate replay:** `replayOffBaseCandidate` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) already replays ordinary off-base candidates onto `BaseSHA`, but returns early on `l.nonLanding`, `candidate.BaseRef != ""`, `l.laneForkTarget != ""`, `IsTrunkFixer`, and `IsRemoteSyncItem`, and is skipped in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) when `reattaching`, `candidate.WorkerHeadSHA != ""`, or `candidate.LandingKind == "early"`.

## Map and traps

- **Drain architecture limits (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new domain `.go` files to `tools/tillr-drain/drain/` (`drainAllowlist`). Put new pure classifier helpers in `tools/tillr-drain/internal/gatespans/`, keep any forwarding wrapper in `tools/tillr-drain/drain/gatespans_bridge.go` to `<= 10` lines, and add zero fields or mutexes to `struct Loop` (`maxLoopFields = 148`, `maxLoopMutexes = 22`).
- **Existing hold reason reuse:** Hold non-ancestor precondition faults via `l.candidateFault` (`ReasonCandidateMismatch` = `candidate-record-mismatch`), which already has a registered `HandlerWhale` (`rung:whale`) rule in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and `retry_supersede.go` support — add no new hold reason.
- **Formatting and pack mirror:** Every commit touching `tools/tillr*` must run `just format` (after `git add`) and `just pack-sync`, committing the synced pack mirror in the same commit.

## Tasks

### Task gna1: Classify gate exit 4 non-ancestor refusal and hold as `candidate-record-mismatch`

Add pure non-ancestor error classification (`GateNonAncestorError`, `GateNonAncestorDetail`, `IsGateNonAncestorDetail`) in `tools/tillr-drain/internal/gatespans/` (bridged in `tools/tillr-drain/drain/gatespans_bridge.go`), add `PreconditionError bool` to `GateOutcome` in `tools/tillr-drain/internal/steps/`, classify exit `4` non-ancestor refusals in `ProcessSteps.Gate` (`tools/tillr-drain/drain/steps.go`), and route `GateOutcome.PreconditionError` in `tools/tillr-drain/drain/loop.go` (`case GateErrored:`) and `tools/tillr-drain/drain/fixer_gate.go` (`settleFixerGate`) directly to `l.candidateFault` (`ReasonCandidateMismatch`) without invoking `acquitInstalledGateFault`, `recordGateStartFailed`, or `holdGateNoVerdict` ([Section 2.3](./gate-non-ancestor-precondition.md#23-layer-2--classify-gate-exit-4-non-ancestor-refusal-as-non-retryable-d-gna3-d-gna4), [`D-GNA3`](./gate-non-ancestor-precondition.md#D-GNA3), [`D-GNA4`](./gate-non-ancestor-precondition.md#D-GNA4)). Add unit and loop regression tests in `tools/tillr-drain/internal/gatespans/` and `tools/tillr-drain/drain/`. Obey `TestArchitecture` (no new domain `.go` files in `drain/`, `<= 10`-line bridge wrappers, zero new `struct Loop` fields/mutexes), run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/gatespans -run 'TestGateNonAncestor' && go -C tools/tillr-drain test ./drain -run 'TestGateNonAncestor|TestGateUsageError|TestProcessStepsGateClassifiesUsageRefusal'`
- **Criteria:**
  - **c1:** `gatespans.GateNonAncestorError(stderr, triage)` detects `--base must resolve to an ancestor of --head` (case-insensitive) while ignoring signal kills (`killed by a signal`), and `gatespans.GateNonAncestorDetail(baseSHA, headSHA, stderr, triage)` produces a deterministic detail string naming `baseSHA`, `headSHA`, the gate error line, and the restage/retry remedy.
  - **c2:** `ProcessSteps.Gate` classifies exit `4` carrying `--base must resolve to an ancestor of --head` as `GateErrored` with `PreconditionError: true` and populated `ErrorDetail`; `Loop` and `settleFixerGate` hold the item on the first pass as `candidate-record-mismatch` (`ReasonCandidateMismatch`) with `0` `gate-no-verdict` dispatches, without calling `acquitInstalledGateFault` or raising `gate-start-failed`.
  - **c3:** Regression tests in `tools/tillr-drain/internal/gatespans/` and `tools/tillr-drain/drain/` prove the classifier, `ProcessSteps.Gate`, and `Loop.Run` hold on the first pass (gating at most once with zero `gate-no-verdict` waits); `TestArchitecture`, `just format`, and `just pack-sync` pass cleanly.

### Task gna2: Close pre-gate ancestry bypasses in `replayOffBaseCandidate` and `Loop`

Broaden `replayOffBaseCandidate` in `tools/tillr-drain/drain/trunk_repair.go` and its call site in `tools/tillr-drain/drain/loop.go` so off-base candidates in `l.nonLanding`, `candidate.BaseRef != ""`, `candidate.LandingKind == "early"` (when `WorkerHeadSHA == ""`), and `IsTrunkFixer` / `IsRemoteSyncItem` paths are replayed onto `candidate.BaseSHA` before gating (without ever substituting `merge-base` as `--base`), while paths where mechanical replay is disallowed (`candidate.WorkerHeadSHA != ""`, `l.laneForkTarget != ""`, or `reattaching`) still verify `git merge-base --is-ancestor candidate.BaseSHA candidate.HeadSHA` and hold immediately as `candidate-record-mismatch` without calling `Steps.Gate` ([Section 2.1](./gate-non-ancestor-precondition.md#21-why-merge-base-substitution-is-rejected-d-gna1), [Section 2.2](./gate-non-ancestor-precondition.md#22-layer-1--tighten-the-pre-gate-ancestry-guard-d-gna2), [`D-GNA1`](./gate-non-ancestor-precondition.md#D-GNA1), [`D-GNA2`](./gate-non-ancestor-precondition.md#D-GNA2)). Add regression tests in `tools/tillr-drain/drain/trunk_repair_test.go` covering `nonLanding`/`BaseRef` off-base replay and disallowed-replay (`WorkerHeadSHA != ""`) immediate hold. Obey `TestArchitecture` (no new domain `.go` files in `drain/`, zero new `struct Loop` fields/mutexes), run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** gna1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestReplayOffBaseCandidate|TestPreGateNonAncestor'`
- **Criteria:**
  - **c1:** Off-base candidates in `nonLanding`, `BaseRef != ""`, `LandingKind == "early"` (with `WorkerHeadSHA == ""`), and `IsTrunkFixer` / `IsRemoteSyncItem` paths are mechanically replayed onto `candidate.BaseSHA` before `Steps.Gate` (preserving `candidate.BaseSHA` and updating `candidate.HeadSHA`), routing merge conflicts to `conflictFix` and disjoint/failed replays to `candidate-record-mismatch`.
  - **c2:** When mechanical replay is disallowed (`candidate.WorkerHeadSHA != ""`, fork lanes, or `reattaching`) and `candidate.BaseSHA` is not an ancestor of `candidate.HeadSHA`, `Loop` does not invoke `Steps.Gate` and holds the item immediately as `candidate-record-mismatch` naming `base_sha`, `head_sha`, and the restage/retry remedy (while returning `ctx.Err()` on context cancellation).
  - **c3:** Targeted regression tests in `tools/tillr-drain/drain/` cover both broadened off-base replay (`nonLanding` / `BaseRef`) and disallowed-replay immediate hold with `0` gate invocations and `0` `gate-no-verdict` waits; `TestArchitecture`, `just format`, and `just pack-sync` pass cleanly.
