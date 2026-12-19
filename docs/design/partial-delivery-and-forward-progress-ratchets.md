---
title: "Partial delivery and forward-progress ratchets across roll, judge, gate and drain"
status: in-review
stage: DESIGN
updated: 2026-12-19
tags: [design, ratchet, partial-delivery, roll, judge, gate, circuit-breaker, drain]
summary: "Ten places where tillr discards or re-pays verified work because the unit of delivery is all-or-nothing: binary rolls, judge landing, judge re-review, oversized candidates, the retry breaker, non-test heavy reds, cancelled gates, stale donors, the worker wall and returned-candidate gating. Each gets one forward-progress rule: bank what is proven, deliver the proven subset, and charge only the remainder."
next: "Owner rules OQ-PFR1 through OQ-PFR7. The roll ratchet (mechanism 1) needs no ruling and is already under way."
depends-on:
  - ./landing-principles.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ./judge-ratchet-convergence.md
  - ./tillr-item-split.md
  - ../reference/gate.md
vantage:
  status-chip: true
design-audit:
  open-oqs:
    - OQ-PFR1
    - OQ-PFR2
    - OQ-PFR3
    - OQ-PFR4
    - OQ-PFR5
    - OQ-PFR6
    - OQ-PFR7
---

# Partial delivery and forward-progress ratchets across roll, judge, gate and drain

**Status:** 2026-12-19. Proposed. Nothing in this document is built except where a mechanism says so. Every decision below is a designer's decision unless it names an owner ruling, and the owner may overturn it.

> **In short.** A candidate, a roll or a gate run that is 90% proven is often treated as 0% delivered. The next attempt then re-pays the proven 90% and risks losing it again. This document names ten such places and gives each the same remedy: record what was proven, deliver the proven subset when it is safe to, and send only the unproven remainder back for work. It does not move any ceiling the owner set, and it does not weaken any check. It changes what happens to proven work at the moment a whole-unit rule says no.

## 1. Problem and principle

An audit of the perfection gates found ten mechanisms where the unit of delivery is all-or-nothing. The audit is a read-only sweep of `tools/tillr-roll`, `tools/tillr-drain`, `tools/tillr-gate` and `tools/tillr-item` against the designs and references listed in the frontmatter, taken on 2026-12-19. Its claims about mechanisms are cited here by function, file and decision anchor. Figures quoted from other designs, such as the share of judge refusals in [`judge-ratchet-convergence.md`](./judge-ratchet-convergence.md), are theirs and are not re-verified here.

**The ratchet principle.** A forward-progress ratchet has three parts:

1. **Bank.** Every unit of verified work (a passed check, a `done` criterion, a module that tested green) is recorded at the moment it is proven, keyed to the tree it was proven on.
2. **Deliver.** When a whole-unit rule would refuse, and the proven subset is independently safe, deliver the subset.
3. **Charge the remainder.** The next attempt, review or gate run pays only for what was never proven.

A ratchet never lowers a bar. A candidate still needs a green gate and an independent verdict to land. The change is that a failure on part of the unit no longer erases the proof of the rest.

## 2. Reconciliation with settled rules

| Rule | What this design does with it |
| :--- | :--- |
| [Landing principle 4](./landing-principles.md): an unchanged repeat is a defect | Mechanisms 7 and 10 enforce it for gate re-runs. |
| [Landing principle 15](./landing-principles.md): a verifier refuses a whole candidate for one unmet case | Mechanism 2 amends this for the narrow case `D-JL42` already allows. |
| [Landing principle 18](./landing-principles.md): verifier judgment survives a clean rebase | Mechanism 7 extends it to conflict-only resolutions. |
| `D-JL42` in the [judge and lifecycle reference](../reference/tillr-judge-and-lifecycle.md#23-accepting-part-of-a-candidate-accept-partial-d-jl42) | Mechanism 2 builds it and asks whether to widen it. |
| `D-JR1` to `D-JR4` in [judge ratchet convergence](./judge-ratchet-convergence.md) | Mechanism 3 is a pointer to that design, not a second one. |
| `D-GR6` in the [gate owner rulings](../reference/gate/owner-rulings.md#D-GR6) | Mechanism 6 asks to amend it for non-test reds. |
| `D-SP6` in [item split](./tillr-item-split.md) | Mechanism 8 asks to narrow it further. |
| Retry ceilings (4 failed attempts, 15M tokens, [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5), settled) | Untouched. Mechanism 5 acts before the ceiling, never moves it. |

## 3. The ten mechanisms

Each subsection gives the mechanism as it stands, the trap, the rule proposed, and what is built.

### 3.1 Ratchet rolls and a per-module proof cache (mechanism 1)

> **Owner-decided and in progress.** The owner ruled that if a candidate binary passes strictly more tests or modules than the currently rolled binary, with zero regressions against it, the roll goes to it. The implementation is under way; this section records the contract it must meet so that review has something to check.

**Today.** In `tools/tillr-roll/roll/roll.go`, `TestCommit` stops at the first failing module, and `RunScenarios` fails the whole roll. `BuildStagedPrograms` and `SmokeStagedPrograms` in `lifecycle.go` abort on the first build or smoke failure. `TestCommit` diffs from the running drain revision, not from the last proven commit, so every retry re-tests every module changed since the live build, serially.

**Trap.** One failing module keeps every binary on the old build. A retry learns nothing new, because later modules were never tested.

**Rule.**

- **Proof cache.** Keep a `last-proven` record of which modules passed at which tree. A roll diffs from it, so only unproven modules run.
- **Collect, do not stop.** Module tests and scenarios run to completion and every result is kept. The first failure no longer hides the rest.
- **Strict ratchet.** The roll picks the newest first-parent commit whose proven set is a strict superset of the rolled binary's proven set, with no module that passed on the rolled binary now failing. Equal is not an improvement and does not roll.
- **Partial install.** When the newest commit does not fully pass, install only the programs whose own module and transitive dependencies passed, and keep the old binary for the rest.
- **All-or-nothing stays.** Schema roll, loop-check, and drain and view version compatibility are not partially installed.

**Built.** In progress. `rg 'last-proven|watermark' tools/tillr-roll` returned nothing on 2026-12-19, before that work lands.

### 3.2 Judge partial landing, `accept-partial` (mechanism 2)

**Today.** `verify_return.go` returns the whole candidate to the builder on any `not-done` criterion. `D-JL42` designs a third judge outcome, `accept-partial`, and it is designed and not built.

**Trap.** Criteria already `done`, and a gate-passing diff, are held back until every criterion is met.

**Rule.**

- Build `accept-partial` exactly as `D-JL42` states it. The gate runs once, the lander lands once as the item's one squash, and the `not-done` criteria become one follow-up item keyed on the item and the landed commit.
- Landing principle 15 is amended by reference: a verifier still refuses a whole candidate for a defect, but it need not refuse for a gap that a follow-up can carry.
- Today `D-JL42` limits the outcome to a filed request on the build seat. Whether to widen it is [`OQ-PFR1`](#OQ-PFR1).

**Built.** No. A worker-side `left_undone` on `land` exists for filed requests.

### 3.3 Judge ratchet and bounded re-review (mechanism 3)

**Today.** Every re-review is a full review, and each can raise a new finding after the worker fixed every earlier one. [`judge-ratchet-convergence.md`](./judge-ratchet-convergence.md) owns the design: `D-JR1` limits what a re-review may block on, `D-JR2` labels every refusal, `D-JR3` carries the label to the retry breaker.

**Rule.** This document adds nothing to it. It records the dependency: mechanisms 2, 4 and 5 assume the re-review is bounded. A re-review blocks only on a `not-fixed` prior finding, a finding in the fix delta, a `secret` or `removed-check` finding, or a finding that cites a criterion or a recorded decision anchor. Other findings are recorded and filed as one follow-up. Whether a candidate may land with such a finding open is [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4), and [`OQ-PFR2`](#OQ-PFR2) asks the owner to settle it together with the other follow-up filing in this document.

**Built.** No. `rg judge-ratchet tools` returned nothing on 2026-12-19.

### 3.4 Early split and banking before the split (mechanism 4)

**Today.** [Item split](./tillr-item-split.md) splits at `AttemptSplitLimit` (4) in `internal/docintake/split.go`. The pre-verify size check `S1` runs only for some items. The split design records two items that spent about $17.59 over 7 and 8 attempts without a split. The verified-good part of the candidate is not landed meanwhile.

**Rule.**

- Run the size check before the first verify, and again on each `not-done` return.
- When the candidate is oversized and has `done` criteria that satisfy the `accept-partial` conditions, bank them through mechanism 2 first, then split only the remainder. When it does not, split as today.
- A `SPLIT-ANSWER: no-split` suppresses a repeat `S1` on the same generation unless the diff grows past a stated threshold, as [`OQ-SP7`](./tillr-item-split.md#OQ-SP7) proposes. This document's [`OQ-PFR3`](#OQ-PFR3) asks the owner to rule it, because without it early checking would loop.

**Built.** Partly. `S1` and `S12` exist. The earlier check and the banking step do not.

### 3.5 Circuit-breaker progress banking (mechanism 5)

**Today.** `retry-circuit-breaker` in `holdrules.go` holds an item for the whale after 4 failed attempts or 15M tokens, whatever progress was made.

**Rule.** The ceilings do not move. Before the hold fires:

- If a gate-passing candidate exists with at least one own criterion `done`, run mechanism 2 or 4 instead of holding.
- Otherwise hold as today, with a **progress ledger** in the hold text: per attempt, the criteria newly `done`, the criteria regressed, and the tokens spent.

The label from `D-JR3` and the ledger are separate facts. The label says why the breaker tripped. The ledger says what was gained. Whether banking may replace the hold is [`OQ-PFR4`](#OQ-PFR4).

**Built.** Only the `D-JR3` label is designed. Banking and the ledger are new.

### 3.6 Non-test heavy-proof reds (mechanism 6)

**Today.** `revertLanding` in `tools/tillr-drain/drain/heavy_revert.go` reverts when the full suite proves a landing broke the trunk (`D-GR6`). Failed tests are already disabled rather than reverted, under the [`OQ-TPF1`](../reference/gate/owner-rulings.md#OQ-TPF1) ruling that `D-GR6` records. A non-test red (build, lint, contract check) still throws the whole landing away for one check.

**Rule.** For a red that is attributable to one check, prefer one of two forward moves over a revert:

- **Targeted forward fix.** File a fixer scoped to the failing check, and keep the landing.
- **Check quarantine.** Disable the deterministically attributable check as tests are disabled, with a filed repair, and with no regression of `refs/tillr/green`.

Revert remains the move when the red cannot be attributed. This amends a settled owner ruling, so it is [`OQ-PFR5`](#OQ-PFR5). It is related to, and not the same as, [`OQ-GP8`](./tillr-graph-is-the-path.md#OQ-GP8), which concerns duplicate attribution per SHA.

**Built.** Per-check green and the test-disable path are built. A non-test equivalent is not.

### 3.7 Incremental pass banking and delta re-verify (mechanism 7)

**Today.** `activeGate` in `drain/gate_conflict.go` cancels a running candidate gate when the squash conflicts on a moved tip or the trunk moves past a broken base. Only registry-reused passes survive. Whether a killed gate writes the checks it already passed to the registry is unconfirmed, and the first task is to settle that with a test. A conflict resolved by a `-cfix` worker invalidates the passing verifier receipt, because `D-DR8` and principle 18 cover only clean rebases and mirror-only cases.

**Rule.**

- **Bank as you go.** Write each check's pass to the evidence registry when it completes, keyed by tree, never at the end of the run. A cancelled gate then keeps its passes.
- **Delta re-verify.** After a `-cfix` resolution that touches only conflict hunks, keep the verifier receipt and re-verify the delta only. A resolution that touches anything outside the conflict hunks voids the receipt as today.

Mechanism 10's gate stalls and no-verdict runs use the same banking and add nothing else: with every pass written when it lands, the loop's re-gate of the same commit runs only the checks that never finished. Writing a pass records only a definite `pass`, never a timeout or an error, per landing principle 8.

**Built.** No test shows it. Principle 18 covers the clean-rebase and mirror-only cases only.

### 3.8 Selective donor carry-over (mechanism 8)

**Today.** [Invalidate stale donor](./invalidate-stale-donor-on-trunk-update.md) stops carrying a failed build donor after a trunk-mode conflict-answer or a plan or definition update. Donor carry-over exists for operator retry only. An automatic retry after an amendment starts fresh and re-pays the work, even where most of the donor still applies.

**Rule.** Carry the rebased donor forward with an explicit "criteria changed" diff in the brief, and drop only the donor commits that contradict the amended criteria. Whether that narrows `D-SP6` is [`OQ-PFR6`](#OQ-PFR6), and the roadmap already tracks the invalidation question as `R-ISD1`.

**Built.** The donor mechanism exists. Selective carry-over does not.

### 3.9 Wall pause during `offer-check`, commit-first on expiry (mechanism 9)

**Today.** [Offer-check outer wall pause](./offer-check-outer-wall-pause.md) (`D-OCW1` to `D-OCW3`) designs a pause of the outer `--timeout` during a live `offer-check`, and it is not built. `D-RW2` in the [run wall ruling](../reference/run-wall-ruling.md) settles a commit before the run is held as `run-unjudged`.

**Rule.** No new decision. Two requirements for review: the wall never kills a worker mid-`offer-check`, and on expiry the worktree is preserved through `preserveWork` and whatever is committed is judged. Uncommitted work is preserved, never discarded.

**Built.** Commit-first settlement is built. The pause is designed only.

### 3.10 Failed-checks-first on returned candidates (mechanism 10)

**Today.** A returned candidate's next gate runs the full change set. Only the revert path pins a failed check (`requiredChecks`), and the fixer path runs targeted checks first and stops at the first failure (`fixer_gate.go`).

**Rule.** When re-gating a returned candidate, run the previously failed checks first, then the rest. This saves time, not tokens, and it never skips a check the full gate would run. Gate no-verdict and stall re-gates are covered by the banking in [Section 3.7](#37-incremental-pass-banking-and-delta-re-verify-mechanism-7).

**Built.** The pattern exists for fixers only.

## 4. How the mechanisms depend on each other

```mermaid
flowchart LR
  M7[7 bank each pass] --> M10[10 failed checks first]
  M3[3 bounded re-review] --> M2[2 accept-partial]
  M2 --> M4[4 bank, then split]
  M2 --> M5[5 bank before hold]
  M4 --> M5
  M1[1 ratchet roll]
  M6[6 non-test red]
  M8[8 donor carry-over]
  M9[9 wall pause]
```

Mechanisms 1, 6, 8 and 9 stand alone. The judge chain is 3, then 2, then 4 and 5.

## 5. Failure modes and invariants

- **A ratchet may not launder a regression.** Mechanism 1 counts a module that passed on the rolled binary and fails on the candidate as a regression, and refuses. Mechanism 2 refuses on any `regression` or `unasked-change` finding, as `D-JL42` does.
- **A banked pass is keyed to a tree.** A pass recorded for one tree is never reused for another. Evidence outlives a cancelled run only for the same tree and the same check digest.
- **No new ceiling bypass.** Banking before the breaker is a delivery, not a retry. It never resets the attempt or token count.
- **A follow-up is a separate item.** Every follow-up filed here has its own landing, so one item still makes one landing.
- **Flakes stay defects.** A quarantined check (mechanism 6) carries a filed repair, per the standing rule that a flake is a defect.

## 6. Verification

Each mechanism is verified by deterministic tests, not by historical telemetry:

| Mechanism | Test that must exist |
| :--- | :--- |
| 1 | A roll with one failing module installs the passing programs and keeps the old build for the rest. A candidate with equal proof does not roll. |
| 2 | `RecordJudge` accepts `accept-partial` under the `D-JL42` conditions and refuses each condition's violation by name. |
| 4 | An oversized candidate with `done` criteria banks then splits. A `no-split` answer does not loop. |
| 5 | A gate-passing partial candidate at the fourth attempt is banked, not held. Hold text carries the ledger. |
| 6 | A non-test red attributable to one check is quarantined or fixed forward. An unattributed red still reverts. |
| 7 | A gate cancelled by trunk movement leaves its finished checks in the registry. A conflict-only `-cfix` keeps the receipt. |
| 8, 9, 10 | Donor brief carries the criteria diff. Expiry preserves committed and uncommitted work. A returned gate runs failed checks first. |

## 7. Decision ledger

| ID | Decision and rejected alternatives | Settled | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PFR1"></a>`D-PFR1` | **Owner ruling (principle) / designer (contract).** Roll to a candidate binary that passes strictly more tests or modules than the rolled binary with zero regressions, and install per program on a partial pass. **Rejected:** rolling on equal proof; all-or-nothing install for programs whose module and dependencies passed. | 2026-12-19, owner (principle) / designer (contract) | [Section 3.1](#31-ratchet-rolls-and-a-per-module-proof-cache-mechanism-1) | In progress |
| <a id="D-PFR2"></a>`D-PFR2` | **Designer's decision; the owner may overturn it.** Bank each check pass at completion, keyed by tree, so a cancelled, stalled or no-verdict gate keeps its passes, and keep the verifier receipt across a conflict-only `-cfix`. **Rejected:** writing the registry only at the end of a run; keeping the receipt when the fix touches anything outside the conflict hunks. | 2026-12-19, designer | [Section 3.7](#37-incremental-pass-banking-and-delta-re-verify-mechanism-7) | Unbuilt |
| <a id="D-PFR3"></a>`D-PFR3` | **Designer's decision; the owner may overturn it.** Bank before the breaker: with a gate-passing candidate and one or more own criteria `done`, run `accept-partial` or a split instead of holding, and add a progress ledger to every hold. Ceilings do not move. **Rejected:** raising the ceilings; holding with counts only. | 2026-12-19, designer | [Section 3.5](#35-circuit-breaker-progress-banking-mechanism-5) | Unbuilt |
| <a id="D-PFR4"></a>`D-PFR4` | **Designer's decision; the owner may overturn it.** Run previously failed checks first when re-gating a returned candidate, without skipping any check the full gate runs. **Rejected:** running only the failed checks. | 2026-12-19, designer | [Section 3.10](#310-failed-checks-first-on-returned-candidates-mechanism-10) | Unbuilt |

## 8. Open questions

Each question is an owner decision. The leaning is the designer's and binds nothing.

| ID | Question and options | Status | Blocks |
| :--- | :--- | :--- | :--- |
| <a id="OQ-PFR1"></a>[`OQ-PFR1`](#OQ-PFR1) | **Open owner decision.** Scope of `accept-partial`. `D-JL42` limits it to a filed request on the build seat. A: keep that limit. B: widen to planned-build items. C: widen to planned-build and document items, whose follow-up would need a new tracked block. Leaning A until the build is proven, then B. | open | Mechanisms 2, 4, 5 beyond filed requests |
| <a id="OQ-PFR2"></a>[`OQ-PFR2`](#OQ-PFR2) | **Open owner decision.** Non-blocking re-review findings. A: record them and file one follow-up, landing the candidate (the `D-JR1` default). B: hold the landing until they are fixed. Settles [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4) as a side effect. Leaning A. | open | Mechanism 3 intake |
| <a id="OQ-PFR3"></a>[`OQ-PFR3`](#OQ-PFR3) | **Open owner decision.** Repeat size check after `no-split`. A: suppress on the same generation unless the diff grows by 50% or 1000 lines. B: keep as now. This is [`OQ-SP7`](./tillr-item-split.md#OQ-SP7); the owner may answer it there and cite the answer here. Leaning A. | open | Mechanism 4 early check |
| <a id="OQ-PFR4"></a>[`OQ-PFR4`](#OQ-PFR4) | **Open owner decision.** Banking at the breaker. A: bank a gate-passing partial candidate instead of holding. B: always hold, and only add the ledger. C: bank only when the owner has opted the item in. Leaning A, because the ceilings stay. | open | Mechanism 5 |
| <a id="OQ-PFR5"></a>[`OQ-PFR5`](#OQ-PFR5) | **Open owner decision.** Non-test heavy red, amending `D-GR6`. A: keep the whole-landing revert. B: forward targeted fix when attributable. C: quarantine the attributable check with a filed repair. Revert only when unattributed in B and C. Leaning B, with C for deterministic checks. | open | Mechanism 6 |
| <a id="OQ-PFR6"></a>[`OQ-PFR6`](#OQ-PFR6) | **Open owner decision.** Donor after an amendment, narrowing `D-SP6`. A: drop the donor, as now. B: carry it rebased with a criteria-changed diff and drop contradicting commits. Leaning B. | open | Mechanism 8 |
| <a id="OQ-PFR7"></a>[`OQ-PFR7`](#OQ-PFR7) | **Open owner decision.** Receipt kept across a conflict fix. A: keep the verifier receipt when the `-cfix` touches only conflict hunks, and re-verify the delta. B: void it, as now. Extends landing principle 18. Leaning A. | open | Mechanism 7 delta re-verify |

The questions in this document use the prefix `OQ-PFR` so they do not collide with the unrelated [`OQ-PD1`](./provisional-design-docs.md#OQ-PD1) to [`OQ-PD4`](./provisional-design-docs.md#OQ-PD4) of the provisional-design document.

## 9. Suggested order

1. Mechanism 1, already under way, needs no ruling.
2. Mechanisms 7 and 10 together. They share per-check banking and need only [`OQ-PFR7`](#OQ-PFR7) for the delta re-verify half.
3. Mechanism 3 as `jr1`, `jr2`, `jr3`, then mechanism 2, then mechanism 4, then mechanism 5.
4. Mechanisms 6 and 8 after their rulings. Mechanism 9 as its own design already says.
