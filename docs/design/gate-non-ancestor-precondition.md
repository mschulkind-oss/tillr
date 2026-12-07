---
title: "Restage or hold instead of looping on gate exit 4 (--base not ancestor of --head)"
status: accepted
stage: DECIDED
stage-since: 2026-12-07
updated: 2026-12-07
tags:
  - tillr
  - drain
  - gate
  - landing
  - design
summary: "Closes the pre-gate ancestry bypasses in tillr-drain and classifies tillr-gate exit 4 ('--base must resolve to an ancestor of --head') as a deterministic non-ancestor precondition fault so an off-base candidate is mechanically replayed onto its recorded base where safe or held immediately as candidate-record-mismatch instead of looping forever on gate-no-verdict."
depends-on:
  - landing-principles.md
  - ../reference/operating-rulings.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Restage or hold instead of looping on gate exit 4 (`--base` not ancestor of `--head`)

**Status:** 2026-12-07. Decided; nothing specified here is built beyond the partial ordinary-lane guard `replayOffBaseCandidate` verified at `2d667ad89eb6`. [`D-GNA1`](#D-GNA1) through [`D-GNA4`](#D-GNA4) in the [Decision Ledger](#4-decision-ledger) are the designer's engineering decisions (from Flapboard TILLR-15, reported by `project:forms-auto-qa/agent`), not owner rulings; the owner may overturn any of them. Implementation tasks `gna1`–`gna2` live in [`gate-non-ancestor-precondition-plan.md`](./gate-non-ancestor-precondition-plan.md).

> **In short.** A candidate whose `head_sha` does not descend from its recorded `base_sha` can never receive a verdict from `tillr-gate checks`: `tillr-drain` must replay the candidate onto `base_sha` wherever mechanical replay is safe, and otherwise hold it on the first failure as `candidate-record-mismatch` — never re-queueing the unchanged `(base, head)` pair on `gate-no-verdict`.

**Why it matters.** When a resumed session, non-landing repository, `BaseRef` item, or maintenance-prepared candidate arrives at the gate with a `head_sha` whose parent predates `base_sha`, `tillr-gate checks` exits `4` (`record.ExitExternal`) with `--base must resolve to an ancestor of --head`. Today `tillr-drain` leaves that error unclassified, loops indefinitely on `gate-no-verdict`, burns a lane berth on every pass, and raises no actionable fault or alert.

**The shape.** Two cooperating guards in `tools/tillr-drain`: (1) an expanded pre-gate ancestry guard that mechanically replays `fork..head` onto `base_sha` whenever safe and holds immediately as `candidate-record-mismatch` when replay is disallowed or fails, and (2) defense-in-depth classification of `--base must resolve to an ancestor of --head` in `ProcessSteps.Gate` and `Loop` so exit `4` with that precondition refusal never reaches `holdGateNoVerdict` or `acquitInstalledGateFault`.

**Cost.** Zero new hold reasons, zero new store tables, and zero changes to `tillr-gate` or `tillr-land`. Candidates whose replay is disallowed (bound `WorkerHeadSHA`, fork lanes, or detached-gate reattachment) now stop on the first pass as `candidate-record-mismatch` instead of silently spinning on `gate-no-verdict`.

**Start at [Section 2](#2-two-layer-defense-pre-gate-guard-and-gate-error-classification)** — the replay boundary, the non-retryable exit-4 classifier, and why `merge-base` substitution is rejected.

**Needs your ruling:** None. Standing rulings ([Landing Principles](./landing-principles.md) [§1](./landing-principles.md#1-a-refusal-must-be-a-verdict), [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§4](./landing-principles.md#4-every-outcome-is-state-changing), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which) and [Operating Rulings](../reference/operating-rulings.md) [§1.1](../reference/operating-rulings.md#11-the-whale-is-optional--abolish-operator_next), [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)) decide the boundary; designer's decisions [`D-GNA1`](#D-GNA1)–[`D-GNA4`](#D-GNA4) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./gate-non-ancestor-precondition-plan.md) (`gna1`–`gna2` implementation slices), [Landing principles](./landing-principles.md) (verdicts vs. machinery faults, state-changing passes, no looping), [Operating rulings](../reference/operating-rulings.md) (automatic drain recovery and escalation), and [the gate reference](../reference/gate.md) (`ExitExternal` and check preconditions).

---

## 1. Diagnosis

Verified on `2d667ad89eb6` on 2026-12-07:

1. **Deterministic gate precondition refusal.** In [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go), `checksFace` runs `git merge-base --is-ancestor effectiveBase *head` before deriving the change. When `effectiveBase` is not an ancestor of `*head`, it prints `tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: <err>` to stderr and exits `record.ExitExternal` (`4`). For a fixed `(base, head)` pair this answer is deterministic and never changes on re-invocation.
2. **Pre-gate replay has multiple bypasses.** `replayOffBaseCandidate` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) already checks `git merge-base --is-ancestor` and replays `fork..head` onto `BaseSHA`, routing conflicts to `conflictFix` and unreplayable pairs to `candidateFault` (`candidate-record-mismatch`). However, it is skipped whenever:
   - `loop.go` skips the block (`reattaching` is true, `candidate.WorkerHeadSHA != ""`, or `candidate.LandingKind == "early"`); or
   - `replayOffBaseCandidate` itself returns early (`l.nonLanding`, `candidate.BaseRef != ""`, `l.laneForkTarget(candidate.LaneID) != ""`, `IsTrunkFixer(candidate.ItemID)`, or `IsRemoteSyncItem(candidate.ItemID)`).
   In any of those paths — including consumer repositories operating in non-landing or explicit `BaseRef` mode — a non-ancestor `(base, head)` reaches `Steps.Gate` unchecked.
3. **Exit `4` non-ancestor refusal loops forever on `gate-no-verdict`.** In [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), `ProcessSteps.Gate` inspects `span.StderrTail` on `GateErrored` with two classifiers: `gateStartErrorDetail` (`tools/tillr-drain/drain/gate_start_error.go`, which treats `tillr-gate checks:` as a progress marker and returns `""`) and `gatespans.GateUsageError` (`tools/tillr-drain/internal/gatespans/gate_usage_error.go`, which matches only CLI flag/usage errors). Neither matches `--base must resolve to an ancestor of --head`, so `outcome.ErrorDetail` remains `""`.
4. **The repeat-acquittal path cannot break the loop.** In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`case GateErrored:`), an empty `ErrorDetail` skips `gateFault` and calls `holdGateNoVerdict`, re-queueing the unchanged `(base, head)` pair on `gate-no-verdict`. On pass 2 and every pass after, `hasPriorGateNoVerdict` invokes `acquitInstalledGateFault` (`tools/tillr-drain/drain/gate_recovery.go`), which runs `runDirectGateChecks` on the same non-ancestor `(base, head)` pair, fails the same ancestry check (`acquitted == false`), and falls straight back to `holdGateNoVerdict` — violating [Landing Principle §4](./landing-principles.md#4-every-outcome-is-state-changing), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), and [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which).

---

## 2. Two-layer defense: pre-gate guard and gate-error classification

### 2.1 Why `merge-base` substitution is rejected (`D-GNA1`)

Passing `merge-base(base, head)` to `tillr-gate --base` while leaving `candidate.HeadSHA` un-rebased onto `candidate.BaseSHA` is forbidden. `tillr-land` verifies that `gate.verdict` binds `(base_sha, head_sha^{tree})` and three-way squashes `base_sha..head_sha` onto `trunk_before` ([Landing Principles §2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)):

- If `candidate.BaseSHA` stays unchanged while the verdict records `merge-base`, `tillr-land` refuses `verdict-mismatch`.
- If `candidate.HeadSHA` does not descend from `candidate.BaseSHA`, squashing `base_sha..head_sha` onto `trunk_before` silently reverts every commit in `merge-base..base_sha`.

Mechanical recovery therefore means **replaying `fork..head` onto `BaseSHA`** (preserving `BaseSHA` and advancing `HeadSHA`), never weakening `--base` to `merge-base`.

### 2.2 Layer 1 — Tighten the pre-gate ancestry guard (`D-GNA2`)

Before `Loop` invokes `Steps.Gate` on any candidate with non-empty `Worktree`, `BaseSHA`, and `HeadSHA`:

1. **Replay where safe.** Broaden `replayOffBaseCandidate` so it runs whenever `BaseSHA` and `HeadSHA` are resolvable commits in `candidate.Worktree` and the candidate is not a bound maintenance tree (`WorkerHeadSHA != ""`), not a fork delivery lane (`laneForkTarget != ""`), and not reattaching to an existing detached gate (`reattaching`). Specifically, allow safe replay for:
   - ordinary candidates,
   - `l.nonLanding` candidates (consumer repositories without trunk landing),
   - `candidate.BaseRef != ""` candidates (explicit base branch whose `BaseSHA` is resolved in the worktree),
   - `candidate.LandingKind == "early"` candidates with `WorkerHeadSHA == ""`, and
   - `IsTrunkFixer` / `IsRemoteSyncItem` candidates whenever `preRebaseFixer` did not already produce a descendant of `BaseSHA`.
   On clean replay, `candidate.HeadSHA` updates to the replayed commit (recording `RebasedFromHead` and `candidatePreparedKind` in the store), and gating proceeds normally. On merge conflict, the rebase aborts, the lane restores `candidate.HeadSHA`, and the candidate routes to `conflictFix`. On disjoint history or non-conflict replay error, `Loop` holds immediately via `candidateFault` (`candidate-record-mismatch`) with the concrete SHAs and remedy.
2. **Hold immediately where replay is disallowed.** When replay is intentionally skipped (`WorkerHeadSHA != ""`, `laneForkTarget != ""`, or `reattaching`) and `git merge-base --is-ancestor candidate.BaseSHA candidate.HeadSHA` still fails (with `ctx.Err() == nil`), do **not** invoke `Steps.Gate`: record `candidateFault` (`candidate-record-mismatch`) immediately with an actionable detail naming `base_sha`, `head_sha`, why mechanical replay was skipped, and the remedy (`restage the lane or run tillr drain retry`).
3. **Degenerate inputs.** If `Worktree`, `BaseSHA`, or `HeadSHA` is empty, Layer 1 is a no-op and Layer 2 remains active as defense in depth. If `ctx` is canceled during the git check, return `ctx.Err()` rather than recording a fault.

### 2.3 Layer 2 — Classify gate exit 4 non-ancestor refusal as non-retryable (`D-GNA3`, `D-GNA4`)

Even with Layer 1 in place, a gate invocation can still return exit `4` with `--base must resolve to an ancestor of --head` (for example, in unit/fake step fixtures, a detached gate started before a lane reset, or a future code path). Layer 2 guarantees that `tillr-drain` **never** loops on `gate-no-verdict` for this refusal:

1. **Pure classifier in `tools/tillr-drain/internal/gatespans` (`D-GNA3`).** Add a pure predicate `GateNonAncestorError(stderr, triage string) bool` and formatter `GateNonAncestorDetail(baseSHA, headSHA, stderr, triage string) string` in `tools/tillr-drain/internal/gatespans/` (next to `GateUsageError`). It matches the case-insensitive signature `"--base must resolve to an ancestor of --head"` in either `stderr` or `triage`, ignoring signal kills (`"killed by a signal"`).
2. **Structured outcome on `GateOutcome` (`D-GNA3`).** In `ProcessSteps.Gate` (`tools/tillr-drain/drain/steps.go`), when `outcome.Outcome == GateErrored` and `outcome.ErrorDetail == ""`, check `GateNonAncestorError(span.StderrTail, triage)` before `GateUsageError`. When matched, set `outcome.ErrorDetail` to `GateNonAncestorDetail(...)` and mark `outcome.PreconditionError = true` (a boolean on `GateOutcome` in `internal/steps`, zero new fields on `struct Loop`).
3. **Route directly to `candidate-record-mismatch`, skipping `acquitInstalledGateFault` (`D-GNA4`).** In `Loop` (`tools/tillr-drain/drain/loop.go`, `case GateErrored:`):
   - When `gate.PreconditionError` is true (or `gatespans.IsGateNonAncestorDetail(gate.ErrorDetail)`), **do not** call `acquitInstalledGateFault` (the installed `tillr-gate` binary is not defective; direct checks would fail the same `merge-base --is-ancestor` check and never acquit) and **do not** raise `gate-start-failed`.
   - Hold the item immediately on the first failure via `l.candidateFault(ctx, candidate, gate.ErrorDetail)` (`ReasonCandidateMismatch` = `candidate-record-mismatch`), releasing the lane and recording zero `gate-no-verdict` waits.
   - `candidate-record-mismatch` already maps in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) to `HandlerWhale` (`rung:whale`), renders in `tillr drain why` and `tillr-view waiting`, and is superseded cleanly by `tillr drain retry` (`tools/tillr-drain/drain/retry_supersede.go`).
4. **Trunk-fixer pre-merge gate parity.** In `settleFixerGate` (`tools/tillr-drain/drain/fixer_gate.go`), the second verification phase (running the ordinary pre-merge gate after targeted trunk-repair checks pass) already holds on `GateErrored` rather than looping on `gate-no-verdict`; routing `gate.PreconditionError` to `l.candidateFault` there too ensures trunk-fixer candidates report `candidate-record-mismatch` instead of `gate-harness-error`.

---

## 3. State ownership, concurrency, and invariants

- **One writer:** `Loop` owns `candidatePreparedKind` (when Layer 1 updates `candidate.HeadSHA` after clean replay) and item-fault holds (`candidateFault` / `ReasonCandidateMismatch`). `ProcessSteps.Gate` is read-only with respect to git history and only classifies stderr/triage into `GateOutcome`.
- **Concurrency:** Layer 1 acquires the lane's index lock (`withLaneIndexLock`) around `git rebase --onto`, matching existing `replayOffBaseCandidate`. Layer 2 is pure string classification on the completed gate span; no concurrent writer exists.
- **Forbidden behaviors:**
  - Never pass `merge-base(base, head)` as `--base` to `tillr-gate` for an un-rebased `head`.
  - Never record `gate-no-verdict` for a gate exit `4` carrying `--base must resolve to an ancestor of --head`.
  - Never invoke `acquitInstalledGateFault` or raise `gate-start-failed` for a non-ancestor precondition refusal.
  - Never add new domain `.go` files to `tools/tillr-drain/drain/` or new fields/mutexes to `struct Loop` (`TestArchitecture` in `tools/tillr-drain/architecture_test.go`).
- **Observable done state:**
  - An off-base candidate in a replayable path (`ordinary`, `nonLanding`, `BaseRef != ""`, `early`, or `fixer`/`remote-sync`) is replayed onto `BaseSHA` and gated once without hitting exit `4`.
  - An off-base candidate that cannot be replayed (disjoint history, replay failure, or disallowed replay such as `WorkerHeadSHA != ""`) or whose gate returns exit `4` with `--base must resolve to an ancestor of --head` is gated at most once, held immediately as `candidate-record-mismatch` with `base_sha`, `head_sha`, and the restage/retry remedy in `fault.Detail`, and records `0` `gate-no-verdict` dispatches.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from Flapboard TILLR-15 and standing rulings on 2026-12-07), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-GNA1"></a>`D-GNA1` | **Replay onto `BaseSHA`, never substitute `merge-base` as `--base`.** Recover off-base candidates by rebasing `fork..head` onto `BaseSHA`; never invoke `tillr-gate --base <merge-base>` for an un-rebased `head`. | Designer (from TILLR-15), 2026-12-07 | Preserves `tillr-land`'s `(base_sha, head_sha^{tree})` verdict binding and prevents silent reverts of `fork..base` ([Landing Principles §2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)). |
| <a id="D-GNA2"></a>`D-GNA2` | **Broaden pre-gate ancestry guard to all candidates.** Replay off-base candidates across `nonLanding`, `BaseRef != ""`, `early` (without `WorkerHeadSHA`), and `fixer`/`remote-sync` paths; for paths where replay is disallowed (`WorkerHeadSHA != ""`, fork lanes, reattach), check ancestry and hold immediately as `candidate-record-mismatch` without calling the gate. | Designer (from TILLR-15), 2026-12-07 | Closes the bypasses that let consumer repos and resumed sessions reach `tillr-gate` with non-ancestor `(base, head)` pairs. |
| <a id="D-GNA3"></a>`D-GNA3` | **Classify gate exit `4` non-ancestor refusal in `internal/gatespans` and `ProcessSteps.Gate`.** Match `"--base must resolve to an ancestor of --head"` in stderr/triage and populate `GateOutcome.ErrorDetail` + `GateOutcome.PreconditionError = true`. | Designer (from TILLR-15), 2026-12-07 | Defense in depth: guarantees no code path can ever loop on `gate-no-verdict` when `tillr-gate` rejects `--base`/`--head` ancestry ([Landing Principles §4](./landing-principles.md#4-every-outcome-is-state-changing), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)). |
| <a id="D-GNA4"></a>`D-GNA4` | **Hold non-ancestor precondition faults as `candidate-record-mismatch` without installed-gate acquittal.** Route `GateOutcome.PreconditionError` to `l.candidateFault` (`ReasonCandidateMismatch`), skipping `acquitInstalledGateFault` and `gate-start-failed`. | Designer (from TILLR-15), 2026-12-07 | Matches existing `replayOffBaseCandidate` fault semantics, avoids false gate-binary defect filings, and integrates with `HandlerWhale` (`rung:whale`) and `tillr drain retry`. |
