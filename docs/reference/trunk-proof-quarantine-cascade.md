---
title: "Trunk-proof quarantine commit anti-cascade guard"
status: accepted
stage: CURRENT
verified: 2026-12-23
verified_commit: 59c2b808edc9514c66736002edc88d579fe2da95
covers:
  - tools/tillr-drain/heavy/heavy.go
  - tools/tillr-drain/internal/heavyproof/heavy_revert.go
  - tools/tillr-drain/internal/heavycadence/cadence.go
  - tools/tillr-drain/internal/heavycadence/repairs.go
  - tools/tillr-drain/internal/heavycadence/cadence_test.go
  - tools/tillr-drain/heavyrun/heavy.go
  - tools/tillr-drain/drain/heavy_revert.go
  - tools/tillr-drain/drain/heavyproof_bridge.go
  - tools/tillr-drain/drain/heavy_disable_test.go
tags:
  - tillr
  - drain
  - heavy-proof
  - quarantine
  - reference
summary: "How heavy.IsTrunkProofDisableCommit reads the Tillr-Disabled-By: trunk-proof Git commit trailer so heavy proof scheduling (heavycadence.CheckDue, heavycadence.ShouldRun, HeavyRunner.RunAttempt) and Loop.landDisabledTests stop cascading quarantine commits and fixer-main-* filings without timers, cooldowns, or counters."
vantage:
  status-chip: true
---

# Trunk-proof quarantine commit anti-cascade guard

**Status:** Verified 2026-12-23 against `59c2b808edc9`. Built on `main` in `d116175c615a`. Designer's decisions [`D-TPQC1`](#D-TPQC1) through [`D-TPQC4`](#D-TPQC4) (from the filed request and standing rules; open to owner overturn) are preserved in [Why it's this way](#why-its-this-way).

When a heavy trunk proof disables failing tests, it lands a list-only commit on trunk carrying the structured Git trailer `Tillr-Disabled-By: trunk-proof <sha>`. Because that commit advances trunk past `refs/tillr/green`, an unguarded heavy proof loop treats the quarantine commit as a fresh unproved landing and can cascade into repeated disable commits and `fixer-main-*` repair jobs. The anti-cascade guard breaks that loop structurally using one shared trailer predicate in `tools/tillr-drain/heavy` across heavy proof scheduling (`heavycadence` and `heavyrun`) and defense-in-depth refusal in `Loop.landDisabledTests`, while continuing to prove manual edits to `[gate] disabled_tests` normally.

| Component | Lives in |
| :--- | :--- |
| Shared trailer key and Git trailer predicate | `tools/tillr-drain/heavy` ([`heavy.go`](../../tools/tillr-drain/heavy/heavy.go): `DisableTrailer`, `IsTrunkProofDisableCommit`) |
| Internal re-export and drain bridge | `tools/tillr-drain/internal/heavyproof` ([`heavy_revert.go`](../../tools/tillr-drain/internal/heavyproof/heavy_revert.go)), `tools/tillr-drain/drain` ([`heavyproof_bridge.go`](../../tools/tillr-drain/drain/heavyproof_bridge.go)) |
| Cadence scheduling guards | `tools/tillr-drain/internal/heavycadence` ([`cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go): `ShouldRun`; [`repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go): `CheckDue`) |
| Proof runner entry and follow-up tip guards | `tools/tillr-drain/heavyrun` ([`heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go): `HeavyRunner.RunAttempt`) |
| Quarantine-commit emission and cascading-disable refusal | `tools/tillr-drain/drain` ([`heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go): `Loop.landDisabledTests`; [`flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go): `Loop.migrateDisabledMarkers`) |
| Regression tests | `tools/tillr-drain/internal/heavycadence` ([`cadence_test.go`](../../tools/tillr-drain/internal/heavycadence/cadence_test.go)), `tools/tillr-drain/drain` ([`heavy_disable_test.go`](../../tools/tillr-drain/drain/heavy_disable_test.go)) |

**Reads with:** [Trunk-proof per-test disabling](./trunk-proof-per-test-flaky-judgment.md) (how quarantine commits and `fixer-main-*` jobs are produced), [Heavy-gate decoupling and release mode](./heavy-gate-decoupling-and-release-mode.md) (heavy cadence evaluation), [Gate](./gate.md) (fast gate, heavy proof, and `refs/tillr/green`), [Landing principles](../design/landing-principles.md) (Principle 11 and Principle 17), [Failure diagnosis](../design/tillr-failure-diagnosis.md) (`D-FD1`), and [Operator decisions inside tillr](../design/operator-decisions-inside-tillr.md) (Rule T4).

**Terms:**

- **Heavy trunk proof**: Post-landing execution of heavy-tier gate checks against a trunk commit to verify trunk health and advance `refs/tillr/green` (see [Gate](./gate.md)).
- **Proved pointer (`refs/tillr/green`)**: The Git reference marking the latest trunk commit proved green by the heavy trunk proof (see [Gate](./gate.md)).
- **Trunk-proof quarantine commit** *(also called a trunk-proof disable commit)*: An automated list-only commit landed on trunk by `Loop.landDisabledTests` (or legacy marker migration in `Loop.migrateDisabledMarkers`) that appends newly failed selectors to `[gate] disabled_tests` and carries the `Tillr-Disabled-By: trunk-proof <sha>` Git trailer (see [Trunk-proof per-test disabling](./trunk-proof-per-test-flaky-judgment.md#33-how-the-disabling-commit-lands)).
- **Disable trailer**: The structured Git commit trailer keyed by `heavy.DisableTrailer` (`Tillr-Disabled-By`) that distinguishes automated trunk-proof quarantine commits from human or repair commits touching `[gate] disabled_tests`.
- **Cadence evaluation**: The scheduling decision in `heavycadence.ShouldRun` and `heavycadence.CheckDue` that determines whether a trunk tip is due for a heavy trunk proof (see [Heavy-gate decoupling and release mode](./heavy-gate-decoupling-and-release-mode.md#11-heavy-cadence-gating)).
- **Trunk fixer job (`fixer-main-<tip12>`)**: The high-priority repair item filed by `Loop.landDisabledTests` (`fileMechanicJob`) covering selectors disabled by a trunk proof run (see [Trunk-proof per-test disabling](./trunk-proof-per-test-flaky-judgment.md#31-one-repair-job-per-proof-run)).

---

## Invariants and boundaries

- **Single recorded Git commit fact ([`D-TPQC1`](#D-TPQC1), [`D-TPQC3`](#D-TPQC3)).** Every anti-cascade decision reads only the commit's native Git trailer via `heavy.IsTrunkProofDisableCommit`. `heavycadence.ShouldRun`, `heavycadence.CheckDue`, `HeavyRunner.RunAttempt`, and `Loop.landDisabledTests` inspect this commit fact directly without consulting any cooldown, timer, landing counter, store table, or `struct Loop` field, enforcing [Landing Principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [`D-FD1`](../design/tillr-failure-diagnosis.md#D-FD1), and [Rule T4](../design/operator-decisions-inside-tillr.md#4-the-rules).
- **Repo-agnostic detection ([`D-TPQC1`](#D-TPQC1)).** Detection keys strictly on Git's native trailer parser (`%(trailers:key=Tillr-Disabled-By,valueonly)`), never on changed file paths such as `tools/gate/disabled-tests.json` or commit-body substring matching. Repositories that configure a custom `[gate] disabled_tests` path inherit the guard automatically, and prose mentioning `Tillr-Disabled-By` outside the trailer block never suppresses a proof.
- **Manual edits stay proved ([`D-TPQC1`](#D-TPQC1), [`D-TPQC2`](#D-TPQC2)).** A commit that edits `[gate] disabled_tests` without the `Tillr-Disabled-By: trunk-proof` trailer (such as a repair re-enabling a test or a manual list edit) returns `false` from `IsTrunkProofDisableCommit` and triggers heavy proof under normal cadence rules.
- **Subsequent non-quarantine landings prove the full range ([`D-TPQC2`](#D-TPQC2)).** Skipping a quarantine commit as a standalone tip leaves `refs/tillr/green` at the previously proved commit. As soon as any non-quarantine commit lands past the quarantine commit, the new tip lacks the trailer and heavy proof runs normally over the range from `refs/tillr/green` to that tip, covering the quarantine commit along with the new landing.
- **Fail-open on transient Git read errors ([`D-TPQC2`](#D-TPQC2)).** Every scheduling and refusal caller checks `err == nil && skip`. If Git cannot inspect the commit (for example, an unreachable commit during a trunk rewrite), the guard falls through to normal evaluation rather than wedging trunk proof.

> [!WARNING]
> **Do not replace trailer inspection with path matching or a cooldown.** Matching changes to `[gate] disabled_tests` suppresses heavy proof on manual edits and test re-enables, and hardcoding a path breaks repos using custom `[gate] disabled_tests` settings. Adding a cooldown or landing counter violates [Landing Principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) and leaves a narrow window where cascades still occur or valid landings stall.

> [!WARNING]
> **Keep the predicate in `tools/tillr-drain/heavy`, not inside `drain/`.** `heavycadence`, `heavyrun`, `internal/heavyproof`, and `drain` all consume `IsTrunkProofDisableCommit`. Placing the concrete implementation in `tools/tillr-drain/heavy` with thin re-exports in `internal/heavyproof` and `drain/heavyproof_bridge.go` avoids import cycles and keeps shared domain logic out of `tools/tillr-drain/drain/`.

### What this mechanism does not cover

- **Non-quarantine failure loops.** Repeated failures on distinct ordinary landings or unpinnable trunk-red checks are governed by heavy cadence and fixer escalation, not this trailer guard.
- **Moving `refs/tillr/green` onto a quarantine commit.** This guard suppresses proofing the quarantine commit itself; `refs/tillr/green` stays at the proved commit until a later non-quarantine commit passes heavy proof.
- **Manual commits carrying `Tillr-Disabled-By: trunk-proof`.** Any commit whose Git trailer block carries `Tillr-Disabled-By: trunk-proof` (with or without a trailing SHA) is treated as an automated quarantine commit; manual commits must not add that trailer.

---

## How it works

### Shared trailer predicate

Under [`D-TPQC1`](#D-TPQC1), `heavy.IsTrunkProofDisableCommit(ctx, root, sha)` in [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go) is the single predicate shared by every caller (re-exported as `heavyproof.IsTrunkProofDisableCommit` in [`tools/tillr-drain/internal/heavyproof/heavy_revert.go`](../../tools/tillr-drain/internal/heavyproof/heavy_revert.go) and bridged to `drain` as `isTrunkProofDisableCommit` in [`tools/tillr-drain/drain/heavyproof_bridge.go`](../../tools/tillr-drain/drain/heavyproof_bridge.go)):

1. Trims `sha`; returns `false, nil` immediately when `root` or trimmed `sha` is empty.
2. Runs `heavy.GitOutput` with `git log -1 --format=%(trailers:key=Tillr-Disabled-By,valueonly) <sha>` (constructing the key from `heavy.DisableTrailer`).
3. Scans each trimmed line of the trailer output and returns `true, nil` when any line equals `"trunk-proof"` or begins with `"trunk-proof "` (matching the `Tillr-Disabled-By: trunk-proof <full-sha>` trailer emitted by `Loop.landDisabledTests` in [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go) and `Loop.migrateDisabledMarkers` in [`tools/tillr-drain/drain/flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go)).
4. Returns `false, nil` when no trailer value matches, or `false, err` if Git returns an error.

### Heavy proof scheduling guards

Under [`D-TPQC2`](#D-TPQC2), three entry points guard heavy proof scheduling before any check executes:

1. **`heavycadence.ShouldRun`** ([`tools/tillr-drain/internal/heavycadence/cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go)): immediately after confirming `tipSHA != "" && tipSHA != greenSHA`, calls `heavy.IsTrunkProofDisableCommit(ctx, root, tipSHA)`. When `err == nil && skip`, it returns `false, "trunk-proof-disable-commit", nil` ahead of the every-landing (`!policy.Enabled()`), `already-judged-tip`, `interval-elapsed`, and `commit-threshold` branches.
2. **`heavycadence.CheckDue`** ([`tools/tillr-drain/internal/heavycadence/repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go)): immediately after confirming `root != ""`, calls `heavy.IsTrunkProofDisableCommit(ctx, root, tip)` and returns `false, "trunk-proof-disable-commit"` ahead of `!policy.Enabled()` and cadence state reads.
3. **`HeavyRunner.RunAttempt`** ([`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go)):
   - **Loop entry guard:** after resolving `tip` and `base` (`refs/tillr/green`), if `tip != base` and `heavy.IsTrunkProofDisableCommit(ctx, r.Root, tip)` returns `true` with `nil` error, clears `out.PendingTip` and returns `out, nil` before entering `heavy.Step` (`EventBeginProof`) or publishing a status file.
   - **Post-run follow-up guard:** after `r.Report(run)` finishes (the callback that invokes `Loop.landDisabledTests` and can advance trunk), when `!r.DeferSettlement && !r.NoSupersedeOrdinary`, resolves `newest` at `r.Trunk^{commit}`. If `newest != tip` (and after the two-consecutive-tips circuit breaker), checks `heavy.IsTrunkProofDisableCommit(ctx, r.Root, newest)`; when `true` with `nil` error, returns `out, nil` instead of setting `out.PendingTip = newest` and looping onto the freshly landed quarantine commit.

### Defense-in-depth refusal in `Loop.landDisabledTests`

Under [`D-TPQC3`](#D-TPQC3), at the top of `Loop.landDisabledTests` ([`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)), immediately after confirming `len(disabledByRun(run)) > 0` and before `checksStillRedAtTip`, `linkMatchingOpenFixers`, `fileMechanicJob`, or `acquireDetachedWorktree`:

- Calls `isTrunkProofDisableCommit(ctx, l.cfg.Root, run.TipSHA)`.
- When `err == nil && skip`, emits a single-line report (`loop: heavy <short-sha> is itself a trunk-proof disable commit; refusing cascading disable commit`) and returns `nil` without filing a `fixer-main-*` mechanic job or landing another `chore(gate): disable tests...` commit.

Even if a caller invokes `Loop.landDisabledTests` directly with a `HeavyRun` whose `TipSHA` is already a quarantine commit, the refusal prevents cascading disable commits and fixer filings.

### Failure modes

- **Git trailer lookup fails (`err != nil`):** All four call sites (`ShouldRun`, `CheckDue`, `RunAttempt`, `landDisabledTests`) require `err == nil && skip`, so an unreadable or rewritten commit falls through to normal cadence/runner handling instead of permanently suppressing proofs.
- **Empty `root` or blank `sha`:** `IsTrunkProofDisableCommit` returns `false, nil` without spawning Git.
- **Quarantine commit lands while another landing arrives concurrently:** If a non-quarantine commit lands after the quarantine commit before `RunAttempt` inspects `newest`, `newest` does not carry the trailer and is proved normally; if the quarantine commit is still the tip, it is skipped.

---

## Verification coverage

Regression coverage ([`D-TPQC4`](#D-TPQC4)) locks both seams and the negative cases:

- **Cadence seam (`TestShouldRunAndCheckDueSkipTrunkProofDisableCommit` in [`tools/tillr-drain/internal/heavycadence/cadence_test.go`](../../tools/tillr-drain/internal/heavycadence/cadence_test.go)):** Verifies `ShouldRun` (both every-landing and cadence-enabled policies) and `CheckDue` return `(false, "trunk-proof-disable-commit")` for a quarantine tip, while a non-trailer body mention of `Tillr-Disabled-By: trunk-proof` and a manual edit to `tools/gate/disabled-tests.json` still return due.
- **Runner, drain, and refusal seams (`TestTrunkProofDisableCommitDoesNotCascade` in [`tools/tillr-drain/drain/heavy_disable_test.go`](../../tools/tillr-drain/drain/heavy_disable_test.go)):** Verifies that `RunAttempt` does not loop onto a quarantine commit it just landed, `refs/tillr/green` stays at `proved`, only one `fixer-main-*` item is filed, `heavyCadenceDue` returns `(false, "trunk-proof-disable-commit")`, a follow-up `RunAttempt` does not invoke the judge, a direct `landDisabledTests` call on the quarantine tip logs the refusal without filing a fixer or advancing trunk, and a subsequent manual edit to `[gate] disabled_tests` triggers proof and advances `refs/tillr/green`.
- **Single-commit list expectation (`TestTheTrunkProofListsAFailedTestInOneLandedCommit` in [`tools/tillr-drain/drain/heavy_disable_test.go`](../../tools/tillr-drain/drain/heavy_disable_test.go)):** Verifies that after a quarantine commit lands, `refs/tillr/green` remains at the proved non-quarantine commit rather than advancing through a self-triggered follow-up proof.

---

## Current values

Verified at `59c2b808edc9`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Git trailer key (`DisableTrailer`) | `Tillr-Disabled-By` | [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go), re-exported in [`tools/tillr-drain/internal/heavyproof/heavy_revert.go`](../../tools/tillr-drain/internal/heavyproof/heavy_revert.go) and [`tools/tillr-drain/drain/heavyproof_bridge.go`](../../tools/tillr-drain/drain/heavyproof_bridge.go) |
| Matched trailer value | Exact `"trunk-proof"` or prefix `"trunk-proof "` | `IsTrunkProofDisableCommit` in [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go) |
| Emitted trailer line | `Tillr-Disabled-By: trunk-proof <full-sha>` | `Loop.landDisabledTests` in [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go), `Loop.migrateDisabledMarkers` in [`tools/tillr-drain/drain/flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go) |
| Git trailer format argument | `--format=%(trailers:key=Tillr-Disabled-By,valueonly)` | `IsTrunkProofDisableCommit` in [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go) |
| Cadence skip reason string | `"trunk-proof-disable-commit"` | `ShouldRun` in [`tools/tillr-drain/internal/heavycadence/cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go), `CheckDue` in [`tools/tillr-drain/internal/heavycadence/repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go) |
| Direct refusal log message | `loop: heavy <short-sha> is itself a trunk-proof disable commit; refusing cascading disable commit` | `Loop.landDisabledTests` in [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go) |
| Consecutive proved-tip runner circuit breaker | `completedTips >= 2` (checked before follow-up trailer skip) | `HeavyRunner.RunAttempt` in [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go) |

---

## Why it's this way

All entries below are **designer's decisions** (synthesized from the filed request and standing rulings on 2026-12-08), not owner rulings. The owner may overturn any entry.

| ID | Decision |
| :--- | :--- |
| <a id="D-TPQC1"></a>`D-TPQC1` | **Designer's decision (owner may overturn):** Detect trunk-proof quarantine commits through one shared `heavy.IsTrunkProofDisableCommit` predicate parsing Git's native `%(trailers:key=Tillr-Disabled-By,valueonly)` for `"trunk-proof"` rather than matching file paths such as `tools/gate/disabled-tests.json`, keeping core repo-agnostic, ignoring prose mentions, and proving manual edits normally. |
| <a id="D-TPQC2"></a>`D-TPQC2` | **Designer's decision (owner may overturn):** Skip `Tillr-Disabled-By: trunk-proof` tips at every heavy proof scheduling seam (`heavycadence.CheckDue`, `heavycadence.ShouldRun` returning `false, "trunk-proof-disable-commit"`, and both entry and post-run follow-up checks in `HeavyRunner.RunAttempt`) so a quarantine commit never self-triggers a proof. |
| <a id="D-TPQC3"></a>`D-TPQC3` | **Designer's decision (owner may overturn):** Refuse to file a `fixer-main-*` job or land another `chore(gate): disable tests...` commit in `Loop.landDisabledTests` when `run.TipSHA` carries `Tillr-Disabled-By: trunk-proof`, relying solely on the recorded commit trailer with no cooldown, timer, or landing counter ([Landing Principle 11](../design/landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [`D-FD1`](../design/tillr-failure-diagnosis.md#D-FD1), [Rule T4](../design/operator-decisions-inside-tillr.md#4-the-rules)). |
| <a id="D-TPQC4"></a>`D-TPQC4` | **Designer's decision (owner may overturn):** Lock both scheduling and direct-refusal seams with targeted regression tests (`TestShouldRunAndCheckDueSkipTrunkProofDisableCommit`, `TestTrunkProofDisableCommitDoesNotCascade`) and keep `TestTheTrunkProofListsAFailedTestInOneLandedCommit` expecting `refs/tillr/green` at the proved commit until a non-quarantine commit lands. |
