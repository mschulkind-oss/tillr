---
title: "Prevent heavy trunk proof from self-triggering cascading quarantine commits"
status: accepted
stage: BUILT
stage-since: 2026-12-08
updated: 2026-12-22
tags:
  - tillr
  - drain
  - heavy-proof
  - quarantine
  - design
summary: "Built anti-cascade guard: heavy trunk proof scheduling and landDisabledTests ignore a trunk-proof quarantine commit carrying the Tillr-Disabled-By: trunk-proof trailer, stopping cascading disable commits and fixer-main-* filings by a recorded commit fact with no cooldown, timer, or counter."
depends-on:
  - landing-principles.md
  - tillr-failure-diagnosis.md
  - operator-decisions-inside-tillr.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Prevent heavy trunk proof from self-triggering cascading quarantine commits

**Status:** Built on `main` at `d116175c615a` (2026-12-15) and still enforced on verified tree `3537bed9b836` (2026-12-22). [`D-TPQC1`](#D-TPQC1) through [`D-TPQC4`](#D-TPQC4) in the [Decision Ledger](#4-decision-ledger) are designer's decisions synthesized from the filed request and standing rules, not owner rulings; the owner may overturn any of them. The completed implementation task `tpqc1` is recorded in [`trunk-proof-quarantine-cascade-plan.md`](./trunk-proof-quarantine-cascade-plan.md); no build work remains.

> **In short.** Before the fix, a heavy trunk proof that landed a `chore(gate): disable tests...` quarantine commit immediately treated that commit as another unproved landing, which could land another quarantine commit and spawn another `fixer-main-*` item in a tight loop. The built guard checks the recorded `Tillr-Disabled-By: trunk-proof` trailer in both heavy proof scheduling and `Loop.landDisabledTests`, breaking the cascade structurally without any cooldown, timer, or counter while leaving manual edits to `disabled-tests.json` proved normally.

**Why it matters.** On 2026-12-08 between 01:13 and 01:21 EST, 7 consecutive self-triggering `chore(gate): disable tests that failed the trunk proof of <prev-quarantine-sha>` commits (`b9f9877a`, `baaac6e5`, `ac6c8bdc`, `8c25d8b7`, `d545fa21`, `7f6b540e`, `69e3ec4f`) jumped `tools/gate/disabled-tests.json` from 18 to 57 disabled tests in 8 minutes and spawned 7 cascading `fixer-main-*` items. Each quarantine commit moved `main` forward, which immediately triggered another heavy proof on the quarantine commit itself.

**The built shape.** One shared trailer predicate `heavy.IsTrunkProofDisableCommit` (`tools/tillr-drain/heavy/heavy.go`), re-exported through `internal/heavyproof`, is keyed on `DisableTrailer` (`Tillr-Disabled-By`) and guards two seams: (1) heavy proof scheduling (`heavycadence.CheckDue`, `heavycadence.ShouldRun`, and `HeavyRunner.RunAttempt`) skips a tip carrying `Tillr-Disabled-By: trunk-proof`; and (2) `Loop.landDisabledTests` refuses to file a mechanic job or land another `chore(gate): disable tests...` commit when `run.TipSHA` itself carries that trailer.

**Cost.** Zero new binaries, zero store schema changes, zero new files in `tools/tillr-drain/drain/`, zero cooldowns, timers, or counters, and no change to how manual commits touching `disabled-tests.json` (such as re-enabling a test) are proved.

**Start at [Section 2](#2-trailer-based-anti-cascade-guard)** - the built predicate, scheduling seam, quarantine-commit guard, and verification.

**Needs your ruling:** None. Avoiding cooldowns, timers, and counters in favor of a single recorded commit fact is settled by [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1), [Rule T4](./operator-decisions-inside-tillr.md#4-the-rules), and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-TPQC1`](#D-TPQC1)–[`D-TPQC4`](#D-TPQC4) remain open to owner review and overturn.

**Reads with:** [Completed companion plan](./trunk-proof-quarantine-cascade-plan.md) (`tpqc1`), [Landing principles](./landing-principles.md) (Principle 11 and Principle 17), [Failure diagnosis](./tillr-failure-diagnosis.md) (`D-FD1`), and [Operator decisions inside tillr](./operator-decisions-inside-tillr.md) (Rule T4).

---

## 1. Diagnosis

The original failure mechanism was verified on `d53651fb72a6` on 2026-12-08:

1. **Quarantine commits already carry a structured Git trailer.** [`Loop.landDisabledTests`](../../tools/tillr-drain/drain/heavy_revert.go) formats every trunk-proof disable commit with `heavyproof.DisableTrailer` (`"Tillr-Disabled-By"`, defined in [`tools/tillr-drain/internal/heavyproof/heavy_revert.go`](../../tools/tillr-drain/internal/heavyproof/heavy_revert.go)) as `Tillr-Disabled-By: trunk-proof <sha>`. Running `git log -1 --format='%(trailers:key=Tillr-Disabled-By,valueonly)' b9f9877a` returns `trunk-proof ba876ad0a432732ce6e6ce57b6b7b5b4eec1b350`.
2. **Heavy proof scheduling treats a quarantine commit as a new unproved landing.**
   - Before `d116175c615a`, [`heavycadence.CheckDue`](../../tools/tillr-drain/internal/heavycadence/repairs.go) and [`heavycadence.ShouldRun`](../../tools/tillr-drain/internal/heavycadence/cadence.go) returned due for an every-landing or cadence-due tip without checking whether `tip` carried `Tillr-Disabled-By: trunk-proof`.
   - [`HeavyRunner.RunAttempt`](../../tools/tillr-drain/heavyrun/heavy.go) invokes `r.Report(run)` (which calls `Loop.landDisabledTests`) and immediately checks `newest := rev-parse r.Trunk^{commit}`; because `landDisabledTests` just advanced `main`, `newest != tip` holds and `RunAttempt` loops immediately to prove the quarantine commit itself without consulting `CheckDue`.
3. **`Loop.landDisabledTests` does not guard against a quarantine tip.** [`Loop.landDisabledTests`](../../tools/tillr-drain/drain/heavy_revert.go) proceeds directly to `checksStillRedAtTip`, `fileMechanicJob`, and landing a new `chore(gate): disable tests...` commit even when `run.TipSHA` itself carries `Tillr-Disabled-By: trunk-proof`.

---

## 2. Trailer-based anti-cascade guard

### 2.1 Shared trailer predicate (`D-TPQC1`)

`IsTrunkProofDisableCommit(ctx context.Context, root, sha string) (bool, error)` is implemented in [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go) alongside `DisableTrailer` and re-exported by [`tools/tillr-drain/internal/heavyproof/heavy_revert.go`](../../tools/tillr-drain/internal/heavyproof/heavy_revert.go):

- If `root == ""` or `strings.TrimSpace(sha) == ""`, return `false, nil`.
- Run `heavy.GitOutput(ctx, root, "log", "-1", "--format=%(trailers:key="+DisableTrailer+",valueonly)", sha)`.
- Scan non-empty trimmed lines of the output: return `true, nil` if any line equals `"trunk-proof"` or begins with `"trunk-proof "` (matching `Tillr-Disabled-By: trunk-proof <sha>`).
- Otherwise return `false, nil`.

Using Git's native `%(trailers:key=...,valueonly)` parser prevents false positives from commit-body prose, stays repo-agnostic (independent of `[gate] disabled_tests` paths), and distinguishes automated trunk-proof quarantine commits from manual commits that edit `disabled-tests.json` (for example, re-enabling a test). The concrete helper lives in the shared `heavy` package and `internal/heavyproof` re-exports it, so cadence, runner, and drain callers share one predicate without import cycles or new domain files in `drain/`.

### 2.2 Heavy proof scheduling skips trunk-proof quarantine tips (`D-TPQC2`)

Both scheduling seams use the shared predicate:

1. **`heavycadence.CheckDue` and `heavycadence.ShouldRun`** ([`tools/tillr-drain/internal/heavycadence/repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go) and [`tools/tillr-drain/internal/heavycadence/cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go)):
   - Check `heavy.IsTrunkProofDisableCommit(ctx, root, tip)` before the `!policy.Enabled()` (`every-landing`) and cadence checks.
   - When `true`, return `false, "trunk-proof-disable-commit"`.
   - When `IsTrunkProofDisableCommit` returns an error (for example, an unreachable commit during a rewrite), continue normal cadence evaluation so a transient Git read error never wedges trunk proof. Later release-mode support was removed; the guard remains before every active cadence branch.
2. **`HeavyRunner.RunAttempt`** ([`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go)):
   - At the end of a proof iteration when `newest != tip`, check `heavy.IsTrunkProofDisableCommit(ctx, r.Root, newest)`. When `true`, return `out, nil` instead of setting `out.PendingTip = newest` and looping onto the quarantine commit `r.Report(run)` just landed.
   - On loop entry when `tip != base`, a matching trailer likewise returns `out, nil` without running a proof.

Manual commits that touch `disabled-tests.json` without the `Tillr-Disabled-By: trunk-proof` trailer return `false` from `IsTrunkProofDisableCommit` and continue to trigger heavy proof normally. When any subsequent non-quarantine landing moves `main` past the quarantine commit, its tip does not carry the trailer and heavy proof runs normally for the range including the quarantine commit.

### 2.3 Refuse cascading quarantine commits in `Loop.landDisabledTests` (`D-TPQC3`)

At the top of [`Loop.landDisabledTests`](../../tools/tillr-drain/drain/heavy_revert.go), after confirming the run has disabled tests and before `checksStillRedAtTip`, `fileMechanicJob`, or the disable worktree:

- Check `isTrunkProofDisableCommit(ctx, l.cfg.Root, run.TipSHA)`, the drain bridge to the shared predicate.
- When `true`, log a clear single-line report (`loop: heavy %s is itself a trunk-proof disable commit; refusing cascading disable commit\n`) and return `nil` without filing a mechanic job (`fixer-main-*`) or landing a new `chore(gate): disable tests...` commit.

This provides structural defense-in-depth keyed strictly on a recorded Git commit fact: even if `landDisabledTests` is invoked directly on a `HeavyRun` whose `TipSHA` is a quarantine commit, it refuses to cascade - with zero cooldown, zero timer, and zero landing counter ([Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1), [Rule T4](./operator-decisions-inside-tillr.md#4-the-rules)).

### 2.4 Unit tests and existing test alignment (`D-TPQC4`)

1. **Cadence coverage:** [`tools/tillr-drain/internal/heavycadence/cadence_test.go`](../../tools/tillr-drain/internal/heavycadence/cadence_test.go) verifies that `CheckDue` and `ShouldRun` return `false, "trunk-proof-disable-commit"` for a quarantined tip, including every-landing mode, while a manual `disabled-tests.json` edit and a prose mention of the trailer still return due.
2. **End-to-end drain coverage:** [`TestTrunkProofDisableCommitDoesNotCascade`](../../tools/tillr-drain/drain/heavy_disable_test.go) verifies that neither `RunAttempt` nor the cadence path follows a quarantine tip, no cascading fixer or second quarantine commit is produced, a direct `landDisabledTests` call refuses the cascade, and a later manual edit is proved normally.
3. **Existing test alignment:** [`TestTheTrunkProofListsAFailedTestInOneLandedCommit`](../../tools/tillr-drain/drain/heavy_disable_test.go) now expects `GreenRef` to remain at `proved` until a non-quarantine commit lands and is proved.

---

## 3. State ownership, invariants, and verification

- **Single recorded fact:** The commit trailer `Tillr-Disabled-By: trunk-proof <sha>` (`heavyproof.DisableTrailer`) in Git history is the sole signal; no new store table, column, cadence counter, or timestamp is introduced.
- **Architecture constraints (`TestArchitecture`):** No new domain `.go` file was added under `tools/tillr-drain/drain/`; the concrete predicate lives in the shared `heavy` package, bridge files remain thin wrappers, and `struct Loop` gained no field or mutex.
- **Implementation verification:** `d116175c615a` added the predicate, both scheduler guards, the `RunAttempt` guards, the `landDisabledTests` refusal, regression coverage, and the synchronized pack mirror. On 2026-12-22 the targeted commands in the companion plan pass on `3537bed9b836` (see the plan's landed baseline).

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request, `amend-item-request-ed24801ee5-1`, and standing rulings on 2026-12-08), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-TPQC1"></a>`D-TPQC1` | **Detect trunk-proof quarantine commits via the shared `heavy.IsTrunkProofDisableCommit` predicate keyed on `DisableTrailer` (`Tillr-Disabled-By`).** Parse `%(trailers:key=Tillr-Disabled-By,valueonly)` for a `trunk-proof` value rather than matching file paths such as `tools/gate/disabled-tests.json`. Built in `d116175c615a`. | Designer (from filed request), 2026-12-08 | Keeps core repo-agnostic (respecting `[gate] disabled_tests`), avoids false positives from commit-body prose, and ensures manual edits to `disabled-tests.json` (such as re-enabling a test) are still proved normally. |
| <a id="D-TPQC2"></a>`D-TPQC2` | **Skip `Tillr-Disabled-By: trunk-proof` tips in heavy proof scheduling (`heavycadence.CheckDue`, `heavycadence.ShouldRun`, and `HeavyRunner.RunAttempt`).** Return `false, "trunk-proof-disable-commit"` before normal cadence evaluation, and stop `RunAttempt` from looping onto a newly landed quarantine tip. Built in `d116175c615a`; the later removal of release-mode did not alter this guard. | Designer (from filed request), 2026-12-08 | Breaks the self-triggering proof loop at every scheduling entry point (cadence check, inline/detached post-run loop, and `RunAttempt`'s internal tip-moved loop). |
| <a id="D-TPQC3"></a>`D-TPQC3` | **Refuse to land a new quarantine commit or file a mechanic job in `Loop.landDisabledTests` when `run.TipSHA` carries `Tillr-Disabled-By: trunk-proof`, with no cooldown, timer, or landing counter.** Built in `d116175c615a`. | Designer (from filed request), 2026-12-08 | Enforces [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1), and [Rule T4](./operator-decisions-inside-tillr.md#4-the-rules) (no timing or counting mechanisms; every trigger is a recorded fact). |
| <a id="D-TPQC4"></a>`D-TPQC4` | **Lock both seams with unit tests in `tools/tillr-drain` and align `TestTheTrunkProofListsAFailedTestInOneLandedCommit`.** Cover quarantine-tip skip, direct `landDisabledTests` refusal, no cascading `fixer-main-*` filing, and normal proof of manual `disabled-tests.json` edits. Built in `d116175c615a`. | Designer (from filed request), 2026-12-08 | Repository rule: every new or changed behavior carries a regression test in the same commit, and existing tests reflect the non-self-triggering `GreenRef` behavior. |
