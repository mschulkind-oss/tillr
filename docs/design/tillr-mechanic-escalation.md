---
title: "The Mechanic Agent and Automatic Threshold Escalation Chain"
status: accepted
stage: DECIDED
updated: 2026-12-26
tags:
  - tillr
  - drain
  - mechanic
  - escalation
  - repair
  - thresholds
  - design
summary: "Turns the mechanic from an ordinary build worker into a dedicated seat (`mechanic`) with seven bounded, store-audited abilities inside one unified repair-escalation path (`worker -> split call -> mechanic -> design -> question-open`). Fixed thresholds in `.tillr.toml` (`[mechanic]`, marked fixed by ruling and paired with live store readings) escalate non-converging work without waiting on the owner or stopping other items. Mechanical guards forbid publishing, raw history rewrite, altering owner rulings, criteria, or gate checks, and skipping, retrying, or loosening failing checks. Automatic post-gate revert dispatch and per-seat model escalation are excluded; the bounded gated `mechanic-revert` CLI remains an explicit repair ability."
next: "Implement remaining Tasks s4-s8 in the companion plan; s9 is already satisfied by the global refusal of per-seat automatic escalation."
depends-on:
  - ./escalation-ladder.md
  - ./tillr-item-split.md
  - ../reference/tillr-lane-shims.md
  - ./tillr-vocabulary.md
  - ./landing-principles.md
  - ./operator-decisions-inside-tillr.md
  - ./tillr-seat-profiles.md
  - ../reference/tillr-per-step-question-holds.md
  - ../tillr/decision-provenance-review.md#OQ-PR8
  - ../reference/tillr-restart.md
related:
  - ./tillr-mechanic-escalation-plan.md
  - ../reference/trunk-proof-per-test-flaky-judgment.md
  - ../reference/tillr-alert-triage-seat.md
  - ../reference/gate-test-capacity.md
  - ./restart-during-trunk-proof.md
  - ../reference/tillr-quota-profile-switching.md
vantage:
  status-chip: true
---

# The Mechanic Agent and Automatic Threshold Escalation Chain

**Status:** 2026-12-22. Accepted and decided, with companion implementation plan [`tillr-mechanic-escalation-plan.md`](./tillr-mechanic-escalation-plan.md). Slices `s1` (`b69225ac`), `s2` (`df35b7da`), and `s3` (`ab4baa3f`) are built. The current tree still lacks the `s4`–`s8` routing, pause, explicit revert, filing, and status surfaces (`rg -n 'drain\.escalated|escalated-mechanic|escalated-design-from-mechanic|mechanic-dependency-paused' tools` returns nothing). The 2026-12-22 ruling removes automatic post-gate revert dispatch, but preserves the explicitly invoked, gated `mechanic-revert` ability as a separate recovery tool. `s9` is already satisfied by the global policy rule that refuses every non-empty per-seat `escalate` list; `OBSTACLE: seat` routes to `design`, and the mechanic starts on the backend selected for that seat. [`R-MC1`](#R-MC1) quotes the owner's 2026-11-27 words; all remaining mechanism choices are settled designer decisions, not open owner questions.

> **In short.** Fit non-converging repair into the [escalation ladder](./escalation-ladder.md) so there is **one chain and not two**: worker repair, then the split call, then the mechanic, then design. Design may land an `OQ-*` question for a genuine owner-reserved choice; the item waits on `question-open`, never on a direct owner conflict. Every threshold is marked **fixed by ruling** (`R-MC1`), applies to any item as well as a red trunk, never stops other items, and never holds an item on the owner by count.

**Why it matters.** Measured on 2026-11-27: the trunk had no proved commit from `07:04` for over nine hours and `30` landings. One mechanic (`fixer-main-…`) produced `15` candidates whose gates failed on a different set of tests each time, while the trunk proof failed `38` tests. Because `repeatedEnding` only matches *identical* failure keys and [`tillr-item-split.md`](./tillr-item-split.md) read split signals only at `verify`, nothing escalated. The operator had to read the proof logs by hand, see that the `38` failures came from multiple causes, and file a split manually.

**The shape.** Five connected parts:

- **One chain fitted to the authority ladder ([Section 2](#2-one-unified-escalation-chain-fitted-to-the-escalation-ladder), [`D-MC2`](#D-MC2)–[`D-MC4`](#D-MC4)).** Joins specification authority (`worker < plan < design < owner` in [`escalation-ladder.md`](./escalation-ladder.md#3-authority-model)) and repair convergence (`worker -> split call -> mechanic -> design`, followed by `question-open` only for a documented owner choice), aligned with [`tillr-item-split.md`](./tillr-item-split.md)'s gate-refusal split signal `S11` ([`OQ-SP2`](./tillr-item-split.md#OQ-SP2)) and verifier-less trunk-fixer splits ([§7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)) so splittable multi-cause or oversized refusals divide cleanly without racing mechanic escalation.
- **Fixed `.tillr.toml` thresholds with live store readings ([Section 3](#3-fixed-thresholds-in-tillrtoml-and-live-readings), [`D-MC5`](#D-MC5)).** Four settings under `[mechanic]` (`non_converging_refusals = 5`, `distinct_failing_causes = 4`, `unproved_trunk_landings = 10`, `mechanic_refusal_limit = 3`), each naming the exact fact it reads, marked `"standing": "fixed-by-ruling"`, and recorded beside live `mechanic_readings` from the first refusal so values can be tuned later.
- **Seven bounded abilities and mechanical prohibitions ([Section 4](#4-mechanic-abilities-limits-store-records-and-prohibitions), [`D-MC6`](#D-MC6), [`D-MC7`](#D-MC7)).** Settles cross-run/proof log inspection, isolated sharded full-suite runs, whole-tree edits, an explicitly invoked gated landing revert ([`OQ-MC2`](#OQ-MC2)), deduplicated filing/splitting/reordering ([`OQ-MC1`](#OQ-MC1)), clearing-fact-bound pauses of dependent items *only*, and digest-guarded loop restarts - each with a hard mechanical limit and store event - while extending [`tools/tillr-run/shims/`](../../tools/tillr-run/shims/) and pre-gate diff checks to block publish, raw history rewrite, owner-ruling/criterion/gate-check edits, and check skipping, retrying, or loosening. Automatic post-gate revert dispatch is removed; a mechanic may use `mechanic-revert` only by naming the landing and checks explicitly.
- **A dedicated `mechanic` seat ([Section 5.1](#51-seatmechanic-in-backend-policy-and-seat-profiles-d-mc8), [`D-MC8`](#D-MC8)).** Declared in [`tools/tillr-item/item/seat.go`](../../tools/tillr-item/item/seat.go) and mapped in seat profiles so the operator chooses its model strength independently of `build` and `design`, running in its own concurrency pool so ordinary lanes never stall. Each mechanic run starts on that seat's selected backend; automatic per-seat model escalation is globally refused.
- **Store events and status surfaces ([Section 5.2](#52-escalation-and-ability-store-events-drainescalated-and-drainmechanic-action-d-mc9) and [Section 5.3](#53-hold-rules-and-status-surfaces-d-mc9), [`D-MC9`](#D-MC9)).** `drain.escalated` and `drain.mechanic-action` (registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json)) record every rung transition and ability use, and `tillr drain why`, `tillr item show`, `tillr view waiting`, `tillr view status`, and the Observatory show who holds each stuck item and why.

**Start at:** [Section 2](#2-one-unified-escalation-chain-fitted-to-the-escalation-ladder) for the chain and gate-refusal split agreement, [Section 3](#3-fixed-thresholds-in-tillrtoml-and-live-readings) for the `[mechanic]` thresholds, [Section 4](#4-mechanic-abilities-limits-store-records-and-prohibitions) for abilities and prohibitions, [Build Slices](#build-slices) for the rollout sequence, and [`tillr-mechanic-escalation-plan.md`](./tillr-mechanic-escalation-plan.md) for the task breakdown.

**Needs your ruling:** None. [`D-MC1`](#D-MC1)–[`D-MC10`](#D-MC10) and pruned [`OQ-MC1`](#OQ-MC1)–[`OQ-MC2`](#OQ-MC2) are designer decisions the owner may overturn; later standing rulings settle the former [`OQ-MC3`](#OQ-MC3) and remove automatic revert dispatch while preserving explicit gated `mechanic-revert`.

**Reads with:** [the companion build plan](./tillr-mechanic-escalation-plan.md), [the escalation ladder](./escalation-ladder.md), [the item split design](./tillr-item-split.md), [preventative lane shims](../reference/tillr-lane-shims.md), [per-test trunk proof disabling](../reference/trunk-proof-per-test-flaky-judgment.md), [the vocabulary](./tillr-vocabulary.md), [landing principles](./landing-principles.md), [operator decisions inside tillr](./operator-decisions-inside-tillr.md), [drain seat profiles](./tillr-seat-profiles.md), [alert triage seat](../reference/tillr-alert-triage-seat.md), [gate test capacity](../reference/gate-test-capacity.md), [per-step question holds](../reference/tillr-per-step-question-holds.md), and [the restart reference](../reference/tillr-restart.md).

**Words.** **Item**, **criterion**, **candidate**, **seat**, **verdict**, **mechanic**, **revert**, and **green pointer** keep their definitions in [the vocabulary](./tillr-vocabulary.md#5-the-words): the **mechanic** is tillr's name for repair work that diagnoses and fixes red-trunk or non-converging failures (stored on trunk repairs under `fixer-main-<sha>` as a backward-compatible ID alias per [`D-VO12`](./tillr-vocabulary.md#6-renames), and executed on `SeatMechanic = "mechanic"`). Three terms are coined here:

- **Convergence epoch** *(coined here)*: the span of candidate verdicts on one item since the newest named change to its assignment or base - item creation (`item.add`), a split filing on the item (`item.update` with `waiting_on.source == "split"` or `item.split-answer` with `status == "split"`), a new `design`/`owner` conflict answer (the first `item.conflict` event with `status == "answered"` for that answer; writing the same answer again does not count, [`D-MC11`](#D-MC11)), or a stale-base or trunk-repair wait release (`drain.stale-base` or `item.wait-released`, plus [`D-GP18`](./tillr-graph-is-the-path.md#D-GP18) when built). *Excludes:* infrastructure faults, quota pauses, and no-verdict gate/judge retries, which are non-verdicts ([Landing Principle 5](./landing-principles.md#5-only-verdicts-charge)).
- **Scoped dependency pause** *(coined here)*: a store-recorded dispatch hold (`drain.mechanic-pause`) placed by the mechanic on queued items that depend on a named broken item, check, or path set, bound to a machine-verifiable clearing fact (`item-landed` or `check-green`). *Excludes:* global drain pauses, wall-clock sleeps or cooldowns, and interrupting live runs.
- **Standing `fixed-by-ruling`** *(coined here)*: the classification of a routing threshold set under owner authorization ([`R-MC1`](#R-MC1)) to escalate stuck work between agents *inside* tillr without stopping work or waiting on the owner, as distinct from `measured` and `advisory` split signals in [`tillr-item-split.md` §6](./tillr-item-split.md#6-the-signals).

---

## 1. Owner Ruling, the 2026-11-27 Measurement, and What Exists Today

### 1.1 The 2026-11-27 owner ruling and the operator's reading (`R-MC1`, `D-MC1`)

On 2026-11-27, the owner stated ([`R-MC1`](#R-MC1)):

> *"we should also have a fixer agent with real abilities that can be in a escalation chain for fixing when we hit some thresholds. auto fixed thresholds that don't bother me and stop things are just fine. just don't want it to stop progress."*

Confirming the operator's reading as [`D-MC1`](#D-MC1) (a designer's confirmation of an operator reading, which the owner may overturn):

1. **Fixed thresholds may trigger automatic escalation inside tillr.** A configured threshold in `.tillr.toml` may route non-converging work automatically to the `mechanic` agent (and from a non-converging `mechanic` to `design`), provided the transition asks nothing of the owner and stops no other work in the drain.
2. **Narrow, explicit relaxation of [`tillr-item-split.md` §10.5](./tillr-item-split.md#105-no-count-of-attempts-stops-work).** Prior rulings ([`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger), `D-JL10`, `R-SP2`, `D-SP15`) banned unmeasured attempt counts because earlier counters parked items in `"exhausted"` states or stopped progress on the owner. [`R-MC1`](#R-MC1) relaxes *"no count routes an item"* solely for internal escalation to repair/decomposition agents inside tillr, while **preserving untouched** the rule that no threshold ever closes, drops, fails, or holds an item on the owner.
3. **Aligned with [`R-OD1`](./operator-decisions-inside-tillr.md#1-the-ruling) (2026-11-21).** Because diagnosing logs across runs, running full-suite shards, reverting a bad unproved landing, splitting multi-cause repairs, and pausing broken dependents are actions the operator previously performed by hand without asking the owner, moving them to a responsible agent inside tillr carries out [Landing Principle 16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr).

### 1.2 The 2026-11-27 red-trunk measurement

On 2026-11-27, the trunk went without a proved green commit (`refs/tillr/green`) from `07:04` for more than nine hours while `30` landings accumulated on top of it:

- One generated trunk mechanic (`fixer-main-…`) ran `15` consecutive times as an ordinary `build` worker.
- Each of those `15` candidates failed the landing gate on a *different* subset of tests, while the asynchronous trunk proof failed `38` tests across multiple causes.
- Neither `repeatedEnding` (which requires identical normalized failure keys) nor [`tillr-item-split.md`](./tillr-item-split.md) (which had no gate-refusal split caller and no mechanic escalation) fired.
- Recovery happened only when the operator inspected `.tillr/heavy/` logs manually, saw multiple independent root causes, and split the repair by hand.

### 1.3 What exists in the tree at `f4459250caf9`

| Seam | Current implementation | Gap this design closes |
| :--- | :--- | :--- |
| **Authority escalation** | [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (`item.conflict`), [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) (`ObstacleContract`), [`blocked.go`](../../tools/tillr-drain/drain/blocked.go) (`conflictDecision`), [`workflow.go`](../../tools/tillr-drain/drain/workflow.go) (first-pass plan-wrong `OBSTACLE: definition -> plan` in `79a47f1c`) | Routes explicit `OBSTACLE:` reports through plan/design and the current executable owner-question handlers, with no connection yet to non-converging candidate refusals (`s6`). |
| **Refusal return & repeat check** | [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go), [`repeated_ending.go`](../../tools/tillr-drain/drain/repeated_ending.go), [`internal/runhistory/refusal.go`](../../tools/tillr-drain/internal/runhistory/refusal.go) (`GateRefusalCauses`), [`internal/mechanic/readings.go`](../../tools/tillr-drain/internal/mechanic/readings.go) (`b69225ac`) | `drain.refusal` now records `mechanic_readings` from the first refusal (`s1`) and `tillr item show` exposes them, but post-refusal routing still returns to `WorkerSession` without escalating (`s6`); `repeatedEnding` fires only when `producer + cause + evidence` match verbatim. |
| **Splitting** | [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) (`FileSplit`, `verifierSplitCall` on `S1`, donor carving, async split closing checks, and `defective`-part design replacement in `dbfbbab7`), [`internal/boundary/candidate_size.go`](../../tools/tillr-drain/internal/boundary/candidate_size.go) | `S1` verifier split calls are built; [`tillr-item-split.md`](./tillr-item-split.md) (`2ed36011`) specifies gate-refusal signal `S11` (advisory pending [`OQ-SP2`](./tillr-item-split.md#OQ-SP2)) and verifier-less trunk-fixer splits ([§7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)), neither yet built, and `mechanic` cannot yet split (`s4`) or escalate after `"no split"` (`s6`). |
| **Post-gate proof, disabled tests & repair** | [`tools/tillr-drain/fixer/fixer.go`](../../tools/tillr-drain/fixer/fixer.go), proof-job creation, `fixer_gate.go`, and the existing gated inverse-landing helpers | Later standing rulings make post-gate failures best-effort targeted repair items rather than automatic revert dispatch. `s6` routes those generated repair items onto `SeatMechanic` for fix-forward work; `s5` separately exposes the explicit, gated `mechanic-revert` CLI, never as a threshold-triggered path. |
| **Seats, lane shims, settings & contracts** | [`tools/tillr-item/item/seat.go`](../../tools/tillr-item/item/seat.go) (`SeatMechanic`), lane shims, `[mechanic]` settings, mechanic internals, boundary checks, and event contracts | `s1`–`s3` are built (`mechanic_readings`, seat/pool/shims, action records, logs, suite, whole-tree scope). `mechanic-pause`, `drain.escalated`, and the two normal escalation holds remain unbuilt in `s4` and `s6`. |

---

## 2. One Unified Escalation Chain Fitted to the Escalation Ladder

### 2.1 Fitting convergence escalation onto the authority ladder (`D-MC2`)

*Designer's decision (`D-MC2`, from an operator request); the owner may overturn this.*

[The escalation ladder](./escalation-ladder.md#3-authority-model) orders seats by **authority over the specification and policy**: `worker` < `plan` < `design` < `owner`. Repair non-convergence orders seats by **diagnostic reach and decomposition power while keeping the specification fixed**. Fitting the two together yields **one deterministic chain** with four repair rungs. A genuine owner choice is then published as an ordinary documented `OQ-*` question rather than a fifth repair-seat hold:

| Rung | Stage / Seat | Specification authority ([`escalation-ladder.md`](./escalation-ladder.md#31-the-four-authority-levels)) | Operational reach | What moves work out of this rung |
| ---: | :--- | :--- | :--- | :--- |
| **1** | **Worker's own repair** (`build`, `edit`, `docs`, `test-write`, `tricky`, plus `plan` within a planned workflow) | `worker` (and `plan` for intra-item piece boundaries) | Item worktree, narrow targeted tests, refusal continuation, tooling-defect filing | **Landed**; **design shortcut** on item-spec `OBSTACLE: definition`; **Rung 2** on an active split signal; **Rung 3** when a fixed threshold holds and no split applies. `OBSTACLE: seat` follows the normal design route because per-seat escalation lists are forbidden. |
| **2** | **The split call** (`split-call-design` on `design` seat, [`tillr-item-split.md`](./tillr-item-split.md)) | `design` (sole divider of user-facing criteria under rule `P3`) | Pins refused candidate as donor, releases worker slot, divides oversized or multi-cause item into independent parts via `FileSplit` - or records `"no split"` with the shared-invariant reason | **Parts filed (`FileSplit`):** each independent part starts at **Rung 1** with a fresh convergence epoch while accepted donor work lands first. **`"no split"`:** if a `[mechanic]` threshold already holds, advances immediately to **Rung 3 (`mechanic`)**; otherwise returns to **Rung 1** with `"no split"` recorded against that signal frontier. |
| **3** | **The mechanic** (`mechanic` seat) | `worker` over user criteria and standing policies (cannot rewrite criteria, gate checks, or owner rulings) | Cross-run/proof log inspection, isolated suite runs, whole-tree edits, fix-forward defect filing and generated-item splits, scoped dependent pauses, digest-guarded restart requests | **Repaired & landed** or generated repair split; **Rung 4 (`design`)** when mechanic non-convergence holds, an owner-authored item needs criteria division, or the obstacle is definition/seat. |
| **4** | **Design authority** (`design` seat) | `design` | Reads the pinned candidate and diagnosis; splits, amends, or routes to an executable machinery handler. | **Split or amended:** returns work to Rung 1. **Owner choice:** lands a contextualized `OQ-*` question and only the dependent item waits on `question-open`. |

```mermaid
flowchart TD
    W["1. Worker's own repair (build / plan)"] -->|"Candidate passes verify + gate"| Land(["Landed on trunk"])
    W -->|"Refusal below split & mechanic thresholds"| W
    W -->|"OBSTACLE: definition / seat"| D["4. Design seat (authority over design & criteria)"]
    W -->|"Verify or gate split signal holds (unsplitted item)"| S["2. Split call (design writes division or 'no split')"]
    S -->|"FileSplit: independent parts queued"| W
    S -->|"'no split' and mechanic threshold holds"| M["3. Mechanic seat (6 bounded abilities)"]
    S -->|"'no split' below mechanic threshold"| W
    W -->|"Fixed [mechanic] threshold holds (no split eligible / generated item)"| M
    M -->|"Direct fix lands or generated repair splits"| Land
    M -->|"Definition, seat, criteria division, or non-convergence"| D
    D -->|"Splits work or amends design/criteria on main (fresh epoch)"| W
    D -->|"Genuine owner choice: lands contextualized OQ-* question"| O["question-open: only dependent item waits"]
```

Why this is **one chain and not two**:

- Every transition writes into the same item lifecycle and conflict/escalation stream rather than maintaining a sideband "repair queue" ([`D-VO11`](./tillr-vocabulary.md#1-what-an-item-is)).
- Authority shortcuts (`OBSTACLE: definition` and `OBSTACLE: seat`) jump to `design` on first proof rather than wasting repeated repair turns. Design lands a question only when the irreducible choice is genuinely owner-reserved; it never sends the item directly to `conflict-owner`.
- Conversely, convergence thresholds (`[mechanic]`) advance silent loops through Rung 2 (`split call`), Rung 3 (`mechanic`), and Rung 4 (`design`) when no worker ever emitted an `OBSTACLE:`.

### 2.2 Agreement with gate-refusal split signals and verifier-less splits (`D-MC3`)

*Designer's decision (`D-MC3`, from an operator request); the owner may overturn this.*

[`tillr-item-split.md`](./tillr-item-split.md#6-the-signals) (`2ed36011`, `D-SP17` and `D-SP18`) specifies gate-refusal split signal `S11` (shifting non-empty failing check and leaf-test sets across consecutive candidate gate refusals since last landing, currently advisory pending [`OQ-SP2`](./tillr-item-split.md#OQ-SP2)) alongside verifier split signal `S1` (`verifierSplitCall` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)) and verifier-less cause-part splits ([`tillr-item-split.md` §7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)). Both designs read the same `drain.refusal` facts already populated in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go): `candidate_size` (`measureCandidateSize` in [`internal/boundary/candidate_size.go`](../../tools/tillr-drain/internal/boundary/candidate_size.go)) and `refusal_causes` (`GateRefusalCauses` in [`internal/runhistory/refusal.go`](../../tools/tillr-drain/internal/runhistory/refusal.go)). Four rules keep the two designs in exact agreement with zero race or double-routing:

1. **Active measured split signals evaluate before mechanic thresholds at every candidate refusal.** In the post-refusal router (`settleCandidateRefusal`), the drain evaluates active measured split signals (`S1` at `verify-not-done` today, plus `S11` at `gate` once promoted under [`OQ-SP2`](./tillr-item-split.md#OQ-SP2)) **before** evaluating `[mechanic]` refusal thresholds:
   - If an active measured split signal holds on an unsplitted item and `design` has not already answered `"no split"` for the current signal set in this convergence epoch, the drain pins the candidate as the donor and transitions the item to `split-call-design` (**Rung 2**), even if a `[mechanic]` threshold became true on that exact refusal.
   - Dividing an oversized or multi-behavior item first lets accepted work land immediately ([`OQ-SP1`](./tillr-item-split.md#OQ-SP1)) and keeps `mechanic` capacity focused on genuinely coupled root causes. While `S11` remains advisory, shifting gate refusals accumulate `non_converging_refusals` and `distinct_failing_causes` cleanly and route to **`mechanic`** (**Rung 3**) with zero dead gap.
2. **`"no split"` hands off cleanly to the mechanic.** When `design` answers a split call with `"no split"` (because the failing checks share one coupled invariant across files), that `"no split"` answer is recorded on the item. If any `[mechanic]` threshold (`non_converging_refusals` or `distinct_failing_causes`) already holds at that point - or on the first subsequent refusal where one holds - the router skips repeating the answered split call and dispatches **`mechanic`** (**Rung 3**).
3. **Generated and verifier-less repair items (`fixer-main-*`, proof mechanic jobs, `defect-*`) reach `mechanic` directly and split by cause.** Generated repairs have no owner-authored prose criteria to divide under `P3` (and once [`trunk-proof-per-test-flaky-judgment.md`](../reference/trunk-proof-per-test-flaky-judgment.md) Slice 5 lands, proof repair jobs start on `SeatMechanic` directly). When a generated trunk fixer on `SeatBuild` faces multi-cause gate or proof failures (`distinct_failing_causes >= 4`, as in the `38`-test 2026-11-27 proof) or `unproved_trunk_landings >= 10`, it escalates immediately to **`mechanic`**, which can invoke `FileSplit` directly ([Section 4.2](#42-behavioral-rules-for-each-ability)) using [`tillr-item-split.md` §7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)'s verifier-less cause-part contract (one required part per cause of failure, generated words, failing-set coverage, part-scoped post-gate named-check proofs, and full fixer-gate parent closure).
4. **Shared cause keys, zero duplicate computation.** Both `S11` and `[mechanic] distinct_failing_causes` read the exact `[]RefusalCause` slice computed once by `GateRefusalCauses` on `drain.refusal`.

### 2.3 Why progress never stops and thresholds never wait on the owner (`D-MC4`)

*Designer's decision (`D-MC4`, from an operator request); the owner may overturn this.*

Four structural invariants guarantee that stuck work neither blocks unrelated items nor ends up parked on the owner by a threshold:

1. **Dedicated mechanic concurrency pool (`[mechanic] max_concurrent = 1`).** Mechanic runs claim slots from their own pool (`mechanic-1` .. `mechanic-<max_concurrent>`, outside `--lanes` / `--max-agents`, matching `express` and `max_concurrent_triage` in [`tillr-alert-triage-seat.md` §3.2](../reference/tillr-alert-triage-seat.md#32-concurrency-pool-staging-and-brief-template)). Even on a 2-lane drain (`--max-agents = 2`), a mechanic running full-suite shards occupies **zero** ordinary worker slots, so unrelated queued items keep building, gating, and landing at full width.
2. **Scoped dependency pauses hold only proven dependents.** When a broken shared package or check would cause dependent items to fail identically, `mechanic-pause` ([Section 4.2](#42-behavioral-rules-for-each-ability)) holds *only* items matching the named item, check, or path dependency until a machine-checked clearing fact holds. Unrelated items never pause.
3. **A mechanic that does not converge preserves its work and escalates to `design`, never to `owner` by count.** Reaching `mechanic_refusal_limit` **never** closes an item, **never** discards the mechanic's committed candidate (`refs/tillr/runs/<run_id>` stays pinned on the item branch as a donor), **never** cancels independent `defect-*` or split repair items the mechanic already filed, and **never** writes `conflict-owner`. Instead, it emits `drain.escalated` (`from_stage: "mechanic"`, `to_stage: "design"`) and routes to `design` (`escalated-design-from-mechanic`) to carve working parts from the mechanic's candidate or amend the specification/plan.
4. **Only an owner-reserved decision becomes a question, and only dependent work waits.** The design seat splits separable work first and lands a contextualized `OQ-*` question in the owning document only when the remaining choice is genuinely owner-reserved. The irreducible item waits on `question-open`; machinery failures route elsewhere, and direct `conflict-owner`/`obstacle-owner` states are retired.

---

## 3. Fixed Thresholds in `.tillr.toml` and Live Readings

### 3.1 The `[mechanic]` table and the four thresholds (`D-MC5`)

*Designer's decision (`D-MC5`, carrying out [`R-MC1`](#R-MC1) from an operator request); the owner may overturn the exact keys and values.*

[`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) adds `"mechanic": true` to the strict top-level `.tillr.toml` allowlist (`Settings.Mechanic`), reloaded on trunk landings that modify `.tillr.toml` alongside `[candidate_size]` (`reloadSettingsOnLanding` in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)):

```toml
[mechanic]
# Escalation thresholds are fixed by owner ruling (R-MC1, 2026-11-27), not store-measured.
# Every reading is recorded beside its setting from the first refusal so values can be tuned later.
non_converging_refusals = 5
distinct_failing_causes = 4
unproved_trunk_landings = 10
mechanic_refusal_limit = 3

# Concurrency bound for the dedicated mechanic pool (outside ordinary --max-agents lanes).
max_concurrent = 1
```

Every threshold applies to **any item** in the queue - ordinary `build` items, planned items, split parts, `defect-*` items, and generated `fixer-main-*` trunk mechanics - not only to a red trunk:

| Setting key in `[mechanic]` | Default | Standing | Exact fact read (and what is excluded) | Item scope & transition triggered |
| :--- | ---: | :--- | :--- | :--- |
| **`non_converging_refusals`** | **`5`** | **`fixed-by-ruling`** ([`R-MC1`](#R-MC1), 2026-11-27; not measured) | Count of candidate verdict refusals (`drain.refusal` with `step` in `gate`, `verify-not-done`, `conflict`, `reverted`, or candidate-fault `land`) on the item in its current **convergence epoch** (since `item.add`, split filing via `item.update` `waiting_on.source == "split"` or `item.split-answer` `status == "split"`, the first `item.conflict` `status == "answered"` for each answer ([`D-MC11`](#D-MC11)), `drain.stale-base`, or `item.wait-released`) while `seat != "mechanic"`. *Excludes:* `AttemptInfrastructure`, quota pauses, `gate-no-verdict`, `verify-no-verdict`, `gate-stall-rerun`, and non-candidate lander refusals (`verdict-error`, `trunk-worktree-uncommitted`, `trunk-rewritten`, `already-on-trunk`) per [Landing Principle 5](./landing-principles.md#5-only-verdicts-charge). | **Any item.** Once `reading >= non_converging_refusals` (and split-call check either does not apply or answered `"no split"`), emits `drain.escalated` and dispatches the item on `seat = "mechanic"`. |
| **`distinct_failing_causes`** | **`4`** | **`fixed-by-ruling`** ([`R-MC1`](#R-MC1), 2026-11-27; not measured) | Count of distinct `RefusalCause.Cause` strings (`GateRefusalCauses` `<check>:<case>` or `<check>` keys, `verify-not-done` `<criterion>:<place>` keys, and `conflict:<path>` keys) accumulated across `drain.refusal` events in the item's current convergence epoch while `seat != "mechanic"` - **or**, for an open `fixer-main-*` item, the maximum of that count and the distinct failing `<check>:<case>` / `<check>` keys in its attributed `heavy.json` proof failure set. | **Any item.** On an unsplitted user item, a multi-cause gate/verdict split signal calls **Rung 2 (`split-call-design`)** first; after `"no split"` (or immediately on a generated `fixer-main-*` / atomic part), `reading >= distinct_failing_causes` routes directly to `seat = "mechanic"` (routing the `38`-test 2026-11-27 trunk failure on dispatch `1`). |
| **`unproved_trunk_landings`** | **`10`** | **`fixed-by-ruling`** ([`R-MC1`](#R-MC1), 2026-11-27; not measured) | Commit count `git rev-list --count refs/tillr/green..refs/heads/<trunk>` when `refs/tillr/green` exists **and** either `heavy.json` carries failing checks (`red`) or an open targeted fix-forward repair item exists (excluding healthy in-flight first proofs with zero recorded proof failures). | **Trunk repair & trunk-blocked items.** Promotes the open targeted repair (`fixer-main-*`, `heavy-repair-*`, or proof repair job) covering the recorded failing checks immediately to `seat = "mechanic"`. If no open item covers that failure fingerprint, the router first deduplicates by failing-check fingerprint, files one targeted fix-forward repair item with the recorded proof evidence, and dispatches that item on `SeatMechanic`. This threshold never waits for or attempts an auto-revert. |
| **`mechanic_refusal_limit`** | **`3`** | **`fixed-by-ruling`** ([`R-MC1`](#R-MC1), 2026-11-27; not measured) | Count of candidate verdict refusals (`drain.refusal`, same non-verdict exclusions as `non_converging_refusals`) on runs executed with `seat = "mechanic"` in the item's current mechanic episode without landing or splitting. | **Any item on `mechanic`.** Pins the mechanic's latest candidate and escalates to **`design`** (`escalated-design-from-mechanic`) with full diagnostic context - never closing the item and never holding it on `owner` by count. |

Validation rules in `settings.read()`:

- Each of `non_converging_refusals`, `unproved_trunk_landings`, `mechanic_refusal_limit`, and `max_concurrent` must be `>= 1`, and `distinct_failing_causes` must be `>= 2`; zero or negative values fail `.tillr.toml` validation (and `tillr-drain loop --check`) with exit `2`.
- Candidate-worktree `.tillr.toml` reads remain restricted to `[gate] checks_dir` (`settings.ReadChecksDir` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)); `[mechanic]` is read strictly from the loop's trusted root/trunk `.tillr.toml` (`reloadSettingsOnLanding` in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)), never from an unmerged candidate's `.tillr.toml`.
- When `[mechanic]` is omitted from `.tillr.toml`, `DefaultMechanicSettings()` supplies `{NonConvergingRefusals: 5, DistinctFailingCauses: 4, UnprovedTrunkLandings: 10, MechanicRefusalLimit: 3, MaxConcurrent: 1}`.
- `StartupLine()` prints `mechanic={refusals:5,causes:4,unproved_landings:10,mechanic_limit:3,max_concurrent:1}` so startup logs record the active thresholds verbatim.

### 3.2 Recording and showing readings for later tuning (`D-MC5`)

Because these four numbers are **fixed by ruling** rather than derived from store percentiles, tillr records the observed readings on every refusal and proof settlement from the very first run - whether or not any threshold fired - so empirical store history accumulates for tuning `[mechanic]` later:

```json
{
  "epoch_anchor": { "kind": "item.add", "seq": 14820 },
  "standing": "fixed-by-ruling",
  "ruling_ref": "R-MC1",
  "non_converging_refusals": { "reading": 2, "threshold": 5, "held": false },
  "distinct_failing_causes": {
    "reading": 3,
    "threshold": 4,
    "held": false,
    "causes": [
      "go-test-tillr-drain:TestLoopPass",
      "go-test-tillr-drain:TestHoldRules",
      "go-vet"
    ]
  },
  "unproved_trunk_landings": {
    "reading": 4,
    "threshold": 10,
    "trunk_red": false,
    "held": false,
    "green_sha": "895c6cb31b66",
    "trunk_sha": "4e273e02511e"
  },
  "mechanic_refusals": { "reading": 0, "threshold": 3, "held": false }
}
```

*Designer's module-boundary and CLI-output decision (`D-MC5`, from an operator request; the owner may overturn this).* `tools/tillr-drain/internal/mechanic/` computes `mechanic_readings`, embeds it on candidate-verdict `drain.refusal` payloads in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) (alongside `candidate_size` and `refusal_causes`), and computes it live in `tillr drain why` and the Observatory item page ([Section 5.3](#53-hold-rules-and-status-surfaces-d-mc9)). Because [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) requires only `github.com/mschulkind-oss/tillr` (plus `go-toml/v2`) while [`tools/tillr-drain/go.mod`](../../tools/tillr-drain/go.mod) imports `github.com/mschulkind-oss/tillr-item`, `tillr item show` cannot import `tools/tillr-drain/internal/mechanic`; instead, `ShowWithQuestions` in [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) reads `.tillr/state.db`'s `events` table (`r *store.Reader`) to re-expose `fields["mechanic_readings"]` verbatim from the item's newest `drain.refusal` after its latest convergence-epoch reset event (omitting `mechanic_readings` when no refusal in the current epoch carries one, and leaving `ReadStored`, `itemPayload`, and [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) untouched). `showFace`, now in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) (`tillr item show --store <path> --item <id>`), prints the JSON `item.record` envelope by default, which [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) and [`tools/tillr/examples/recorded-verdict/hook.go`](../../tools/tillr/examples/recorded-verdict/hook.go) decode directly. It has no `--json` flag. `s1` added no text mode; a later change (`23e4a8c5`) added an optional `--text` summary and left the JSON default alone. Escalation text and its `--json` form stay on `tillr drain why` ([`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go)).

---

## 4. Mechanic Abilities, Limits, Store Records, and Prohibitions

### 4.1 Summary of the seven abilities, their limits, and their store records (`D-MC6`)

*Designer's decision (`D-MC6`, from an operator request, with [`OQ-MC1`](#OQ-MC1) and [`OQ-MC2`](#OQ-MC2) settled as Option A and amended 2026-12-22 by the standing automatic-revert ruling); the owner may overturn the details.*

Each ability gives the `mechanic` seat something an ordinary `build` worker lacks, binds it to a hard mechanical limit enforced by CLI/shim/boundary code, and writes an auditable record in `.tillr/state.db`. Automatic post-gate repair chooses a targeted fix-forward item; it never calls `mechanic-revert`. The explicit `mechanic-revert` ability remains separately available only when the mechanic names the landing, reason, and proving checks.

| # | Ability (`ability` key) | What `mechanic` may do that `build` may not | Hard mechanical limit | Store record in `.tillr/state.db` |
| ---: | :--- | :--- | :--- | :--- |
| **1** | **Read every run's logs and trunk proof logs** (`inspect-logs`) | Read sibling `<lane-root>/*/scratch/` logs, `<lane-root>/.rolling/logs/` proof logs, loop run artifacts (`.tillr/loop/run-*/` by default, resolved via `drainmodel.LoopDir`), `.tillr/heavy/` (`heavy.json`, `heavy-progress.json`, check logs, `.revert/logs/`), and all read-only `tillr` query faces (`tillr drain mechanic-logs`). | Strictly **read-only** (`MS_RDONLY` mount where `CLONE_NEWNS` is permitted + `CompareRunObserved` conviction on attributed cross-lane writes); `sqlite3` blocked; `--max-bytes` capped at `256 KiB` per read with byte cursor pagination. | `drain.mechanic-action` (`ability: "inspect-logs"`, `targets`, `bytes_read`) + post-run `boundary.check`. |
| **2** | **Run the full suite** (`run-suite`) | Run `tillr drain mechanic-suite` (`tillr-gate shards <module>`, or `go test -p 1 -timeout 600s <checks...>` when `--check` / positional check arguments are passed without `--module`) in an isolated detached worktree (originally `<lane-root>/<item-id>/nodes/suite-<seq>/worktree` in `ab4baa3f`; unified onto `detachedpool.Pool` in `b0322f9d`) to reproduce multi-package or `38`-test proof failures. | Max `3` suite invocations per mechanic run; `GOMAXPROCS=1` and `-p 1` per shard or direct `go test` invocation (`-timeout 600s`) with cgroup/`nice` class (`repair` for `fixer-main-*`, `worker` otherwise per [`gate-test-capacity.md`](../reference/gate-test-capacity.md)); never writes `gate.verdict` or `refs/tillr/green`; staged worktree released and temporary scratch deleted on exit. | `drain.mechanic-action` (`ability: "run-suite"`, `tree_sha`, `checks`, `result`, `duration_ms`, `summary`; `ActionPayload` also defines optional `failing_cases` and `artifact_ref`). |
| **3** | **Write across the whole tree without an item's path fence** (`write-tree`) | Edit any tracked repository path inside `<lane-root>/<item-id>/worktree` with no planned-piece `write_scope` restriction, including removing repaired test selectors from `[gate] disabled_tests` ([`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json)) (`just format` and `just pack-sync` required when `tools/tillr*` changes). | Refused by `DenyListViolation` (`.tillr`, `.forks`, `item-declaration`), `MechanicBoundaryViolation` (refuses edits to `tools/gate/**` check definitions/code, additions to `[gate] disabled_tests`, `.tillr.toml` `[gate]`/`[candidate_size]`, item criteria, and owner ledger/`Answer:` text), and repository `[scope] owns`; re-enabled selectors must pass `--prove-disabled` in [`fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) before squash-landing via `tools/tillr-land`. | `drain.mechanic-action` (`ability: "write-tree"`, `base_sha`, `head_sha`, `files_changed`, `code_areas`) + `boundary.check` + `gate.verdict` + `landings` row. |
| **4** | **Revert a named landing through the lander** (`revert-landing`) | Explicitly call `tillr drain mechanic-revert --landing <sha>... --check <id>... --reason <text>` to build and squash-land a forward inverse commit under `land.lock` and return the reverted item(s) to `in-queue` (`landing-reverted`) with diagnosis attached. This is never selected by a fixed threshold. | Only recorded `landings` rows strictly after `refs/tillr/green`; never rewrites Git history; requires fast gate **and** every named `<check>` to pass on the post-revert tree; max `1` revert transaction per mechanic run; allows ordered leaf-first revert of `1`–`3` unproved post-green landings including a broken fixer or unproved dependents ([`OQ-MC2`](#OQ-MC2) Option A). | `drain.revert` (`actor: "mechanic"`, `mechanic_run_id`, `landing`, `revert`, `checks`, `result`, `reason`) + `landings` row + `item.update` (`landing-reverted`) + `drain.mechanic-action`. |
| **5** | **File, split, and reorder items** (`file-item`, `split-item`, `reorder-item`) | File deduplicated `defect-*`/repair items (`tillr item request --filed-by mechanic --dedup-key`), wire `tillr item dep --add`, split generated items directly (`FileSplit`) or propose donor splits to `design` on user items (`P3`), and promote blockers ahead of waiters strictly via `blocked_by` edges and trunk-red priority ([`OQ-MC1`](#OQ-MC1) Option A, designer's decision). | Mandatory `--dedup-key`; max `8` new items and max `12` split parts per run; never closes, deletes, narrows, or finishes an existing item; never drops a required part or removes a `blocked_by` edge; never mutates the owner's stored queue order. | `item.add` (`filed_by: "mechanic"`, `dedup_key`), `item.split` (`called_by: "mechanic"`), `item.dep` (`added_by: "mechanic"`), and `drain.mechanic-action`. |
| **6** | **Pause dispatch of items depending on the broken thing, and only those** (`pause-dependents`) | Call `tillr drain mechanic-pause` naming specific broken `--target-check`, `--target-paths`, or `--target-item` selectors plus a mandatory `--until-item` or `--until-check-green` clearing fact, holding **only** matching dependent items while unrelated items keep dispatching. | Rejects global/wildcard selectors (`"."`, `"*"`, `"**"`, empty); forbids wall-clock timers (`--seconds` / timestamps); requires a live open repair item or currently failing check as clearing fact; max `3` active pauses per run; never kills live runs; auto-clears on first pass where fact holds. | `drain.mechanic-pause` + `drain.mechanic-pause-cleared` + `drain.mechanic-action` + `holdrules.go` (`mechanic-dependency-paused`). |
| **7** | **Request a loop restart** (`request-restart`) | Call `tillr drain restart --role drain --by mechanic --reason <text>` (`restart.File`) so a fixed/rolled `tillr-drain` binary replaces the running loop in place at a safe pass boundary after `tillr-drain loop --check`. | Store request only (`kill`, `pkill`, `killall`, `tillr drain stop` forbidden); max `1` request per `(mechanic_run_id, candidate_binary_digest)` (refuses duplicates and `already-current` loops); never bypasses `loop --check`, `land.lock`, or active proof safety. | `drain.restart-request` (`requested_by: "mechanic"`, `run_id`, `reason`) + `drain.restart-answer` + `drain.mechanic-action`. |

### 4.2 Behavioral rules for each ability

1. **Cross-run and trunk-proof log inspection (`inspect-logs`):**
   - `tillr drain mechanic-logs` exposes structured listing and bounded byte-range reading (`--run <run-id>`, `--item <item-id>`, `--proof`, `--check <check-id>`, `--after-byte <n>`, `--max-bytes <n>`) over `<lane-root>/*/scratch/`, `<lane-root>/.rolling/logs/`, loop run directories resolved via `drainmodel.LoopDir` (`.tillr/loop/run-*/` by default, or Tier-2 storage when configured), and `.tillr/heavy/`.
   - On Linux hosts where `CLONE_NEWNS` is available, `tillr-run` bind-mounts sibling lane directories, `<lane-root>/.rolling/logs/`, and `.tillr/heavy/` read-only (`MS_RDONLY`) into the mechanic's mount namespace while keeping only the mechanic's own `<lane-root>/<item-id>/worktree` and `<lane-root>/<item-id>/scratch/<run-id>` writable (following [`tillr-lane-shims.md`](../reference/tillr-lane-shims.md) and [`tillr-alert-triage-seat.md` §4.1](../reference/tillr-alert-triage-seat.md#41-hard-command-and-mount-boundary-triage_guard)). Where `CLONE_NEWNS` is unavailable, [`tools/tillr-run/shims/`](../../tools/tillr-run/shims/) (`paths.sh`) and `CompareRunObserved` (`boundary.check` in [`tools/tillr-drain/internal/boundary/boundary.go`](../../tools/tillr-drain/internal/boundary/boundary.go)) enforce read-only access.
2. **Isolated full-suite execution (`run-suite`):**
   - `tillr drain mechanic-suite` stages an isolated detached worktree at the requested repair-tree commit (`HEAD` of the mechanic's worktree by default) (originally under `<lane-root>/<item-id>/nodes/suite-<seq>/worktree` in `ab4baa3f`, and unified onto `detachedpool.Pool` ([`tools/tillr-drain/internal/detachedpool/pool.go`](../../tools/tillr-drain/internal/detachedpool/pool.go)) in `b0322f9d`). When `--check` or positional check arguments are passed without `--module`, `RunSuite` runs `go test -p 1 -timeout 600s <checks...>` in that worktree; otherwise it runs `tillr-gate shards <module> --scratch <scratchDir>` (defaulting `<module>` to `tools/tillr-drain`). It captures combined stdout and stderr in a `bytes.Buffer` returned as `SuiteResult.Output` (without streaming progress to `watchdog.go`), appends `drain.mechanic-action`, and releases the worktree and deletes the temporary scratch before returning ([`tillr-vocabulary.md` §3.2](./tillr-vocabulary.md#32-who-holds-what)).
   - Under [`gate-test-capacity.md` §2.1](../reference/gate-test-capacity.md#21-per-invocation-fan-out-and-single-test-shard-hygiene) and [§3.1](../reference/gate-test-capacity.md#31-four-work-conserving-classes), no cross-run lock pool exists ([`OQ-GTC1`](../reference/gate-test-capacity.md#OQ-GTC1)): each sharded suite sets `GOMAXPROCS=1` and `-p 1` per shard (`D-GTC3`), and kernel scheduling weights (`repair > proof > gate > worker`) place `fixer-main-*` mechanic suite runs in `repair` (`cpu.weight = 400`, `nice = base + 0`) while placing ordinary-item mechanic suite runs in `worker` (`cpu.weight = 50`, `nice = base + 15`) so an ordinary item's mechanic never slows trunk `repair`, trunk `proof`, or ready candidate `gate` runs.
3. **Whole-tree editing (`write-tree`):**
   - Inside `<lane-root>/<item-id>/worktree`, the mechanic has no piece `write_scope` restriction. When fixing an ordinary item reveals a prerequisite bug in an unrelated module (for instance, a `tools/tillr-store` bug exposed while building a `tools/tillr-view` item), the mechanic either files a dedicated `defect-*` blocker with its reproduction (`file-item`) so the two changes land as small independent commits ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)), or lands the cross-tree repair directly when the item itself is a `fixer-main-*` or `defect-*` repair.
4. **Explicit gated landing revert (`revert-landing`):**
   - `tillr drain mechanic-revert` reuses the loop's `revertMu`-serialized inverse-squash path ([`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)): it builds the three-way inverse on the current trunk tip in `.revert/worktree`, gates the resulting tree through the fast gate plus every `--check` named, and lands the revert commit via `tools/tillr-land` (`Trunk.Squash` + `Trunk.Move` under `land.lock` with `LandingIdentity`). The threshold router never calls this command; absent an explicit request naming the landing and checks, post-gate regressions use fix-forward repair.
   - Every reverted item transitions to `in-queue` (`landing-reverted`) with the mechanic's `reason`, check logs, and `requiredChecks` attached so its worker repairs and re-lands it cleanly - zero work is discarded.
   - Under [`OQ-MC2`](#OQ-MC2) Option A, the explicit command allows ordered leaf-first gated revert of `1`–`3` unproved post-green `landings` commits (including a broken fixer landing and its unproved landed dependents) in one lander transaction, returning every reverted item to `in-queue` (`landing-reverted`) in dependency order so zero work is lost.
5. **Filing, splitting, and reordering items (`file-item`, `split-item`, `reorder-item`):**
   - **Filing:** `tillr item request --filed-by mechanic --dedup-key <cause-key>` checks open and in-flight items with the same `dedup_key`; if one exists, it links `blocked_by` (`tillr item dep --add`) without creating a duplicate item.
   - **Splitting:** On generated or verifier-less repair items (`fixer-main-*`, proof mechanic jobs, `defect-*`), `tillr drain split` (`FileSplit`) directly creates `2`–`12` child repair items under [`tillr-item-split.md` §7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first) (generated words, failing-set coverage, part-scoped post-gate named-check proofs) and blocks the parent until all parts land and pass the closing check. On owner-authored or document-backed items, `P3` of [`tillr-item-split.md`](./tillr-item-split.md#4-the-rules-a-split-keeps) reserves dividing user-facing criteria to `design`; the mechanic calls `tillr drain split-call --by mechanic` with its pinned donor commit and proposed cause-to-part map, routing the item to `split-call-design` so `design` validates coverage and files the parts.
   - **Reordering:** Under [`OQ-MC1`](#OQ-MC1) (Option A, designer's decision pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn), mechanic item reordering stays strictly derived from recorded `blocked_by` edges and trunk-red priority without mutating the owner's stored queue order: wiring `tillr item dep --add <waiter> --needs <repair>` automatically promotes `<repair>` to the earliest rank and express standing of everything waiting on it ([`operator-decisions-inside-tillr.md` §5.6](./operator-decisions-inside-tillr.md#56-a-blocking-defect-moved-to-the-front)), trunk-red repairs already dispatch first of all ([`roadmap.md` ordering rule 2](../roadmap.md#ordering-basis)), and direct queue-rank mutation commands are refused from `TILLR_SEAT=mechanic`.
6. **Pausing dependent items and only those (`pause-dependents`):**
   - Suppose `go-test-tillr-store` is red on trunk because of a broken migration helper, and `fixer-main-<sha>` (or `defect-<hash>`) is repairing `tools/tillr-store/`. Calling:
     ```sh
     tillr drain mechanic-pause \
       --target-check go-test-tillr-store \
       --target-paths "tools/tillr-store/**" \
       --until-item fixer-main-<sha> \
       --reason "migration helper broken at trunk; dependent store items fail identically"
     ```
     holds **only** queued items whose declared/touched paths match `tools/tillr-store/**`, whose change-scoped check set includes `go-test-tillr-store`, or whose last `drain.refusal` failed `go-test-tillr-store`. Docs items, `tillr-view` UI items, `tillr-watch` items, and every other unrelated item continue dispatching across all lanes.
   - On every pass, the loop evaluates active `drain.mechanic-pause` records before planning: the instant `fixer-main-<sha>` lands (or closes/blocks, installing the new mover per [Landing Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)) or `--until-check-green` passes on a commit containing the pause's `trunk_sha`, the loop appends `drain.mechanic-pause-cleared` and releases every held dependent item in the same pass.
7. **Requesting a loop restart (`request-restart`):**
   - `tillr drain restart --role drain --by mechanic --reason <text>` resolves the candidate launcher binary (`TILLR_LAUNCHER_RESOLVE` / binary path), hashes its `FileDigest`, refuses with exit `2` if this `mechanic_run_id` already requested a restart for that digest or if the running loop already matches that digest (`already-current` precheck), and otherwise calls `restart.File` ([`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go)). The loop validates `tillr-drain loop --check` and replaces itself at its safe pass boundary without killing active gates, proofs, or workers ([`docs/reference/tillr-restart.md`](../reference/tillr-restart.md), [`restart-during-trunk-proof.md`](./restart-during-trunk-proof.md)).

### 4.3 What the mechanic may not do, and mechanical enforcement (`D-MC7`)

*Designer's decision (`D-MC7`, carrying out the request's prohibitions); the owner may overturn the enforcement details.*

Six categories of action are strictly forbidden to the mechanic. None relies on prompt advice alone; each is enforced by extending [`tools/tillr-run/shims/`](../../tools/tillr-run/shims/) (`TILLR_SEAT=mechanic` pinned in read-only `config.env`, non-bypassable command refusals in `shims/bin/` and `lane-bash-env.sh`, backed by [`tools/tillr-run/run/git_guard.go`](../../tools/tillr-run/run/git_guard.go)) and by `MechanicBoundaryViolation` in `tools/tillr-drain/internal/boundary/` before any candidate enters `tillr-gate`:

| Forbidden action | Specific operations refused | Mechanical enforcement |
| :--- | :--- | :--- |
| **1. Publish** | `git push`, `git remote set-url`, `gh pr/issue/release/api` writes, package publishing, or external deployment calls. | `shims/bin/git` and `shims/bin/gh` refuse `push`, remote mutation, and write verbs without bypass; only the loop's own `[push]` controller ever pushes `refs/tillr/green`. |
| **2. Rewrite history** | Raw `git reset`, `git update-ref`, `git symbolic-ref`, `git branch -f` on trunk or `refs/tillr/*`, force-push, or landing an automatic inverse/revert commit after a post-gate failure. | `shims/lib/git.sh` and `git_guard.go` refuse ref-mutating plumbing outside the mechanic's own worktree `HEAD`; `tillr-land` enforces forward-only `Trunk.Move` CAS. The sole exception is the mediated `mechanic-revert` command, which must be explicitly invoked with named landings/checks and remain forward-only. Automatic repair stays fix-forward through an item and the normal gate. |
| **3. Change an owner ruling** | Editing, deleting, or rewording any `owner`-attributed row in a `Decision Ledger`, filling or altering an `Answer:` block under any `OQ-*`, or presenting unquoted text as an owner ruling. | `MechanicBoundaryViolation` diffs `base_sha..head_sha` across `docs/**/*.md` and refuses any mutation to existing `owner` ledger rows or `Answer:` sections on `seat == "mechanic"`. |
| **4. Change or drop a criterion** | Mutating `criterion` rows in `.tillr/state.db`, adding/editing/removing `tillr: item` HTML declaration directives, closing an item, or dropping a required split part (`P1`). | `shims/lib/store.sh` blocks `sqlite3` on the live store and opens only the seven mediated `mechanic` abilities plus read-only query faces (refusing `tillr item state`, `tillr item apply`, and `tillr item dep --remove`); `DenyListViolation` refuses `item-declaration` edits; `FileSplit` requires `100%` parent coverage. |
| **5. Change the gate's checks** | Adding, editing, deleting, or renaming files under `tools/gate/**` (except removing repaired test selectors from `[gate] disabled_tests` in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json)), or editing `[gate]`, `[candidate_size]`, or `[review]` in `.tillr.toml`. | `MechanicBoundaryViolation` refuses any candidate from `seat == "mechanic"` touching those paths (if a gate check itself has a defect, the mechanic files a standalone `defect-*` item whose own reviewed criteria and `verify` step govern that fix). |
| **6. Skip, retry, or loosen a failing check** | Passing `--no-verify` or `core.hooksPath`, calling `tillr-gate enable` or *adding* entries to [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json), re-running a failed check on an **unchanged tree** to overwrite a `fail` verdict, adding `t.Skip` / `.skip` to existing tests, or weakening gate budgets (`budget_ms`, `tsSizeRefuseLines`). | `shims/` blocks `tillr-gate enable` and `--no-verify` (`core.hooksPath`) without bypass; `gate.verdict` binds `(base_sha, head_sha^{tree})`; `MechanicBoundaryViolation` refuses selector *additions* in `[gate] disabled_tests` (while selector *removals* must pass `--prove-disabled` in [`fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go), [`trunk-proof-per-test-flaky-judgment.md` §3.4](../reference/trunk-proof-per-test-flaky-judgment.md#34-re-enabling-a-test-the-one-run-repair-gate)) and refuses newly added skip calls or budget increases on `seat == "mechanic"`. |

**When a fix genuinely requires one of those six things:**

- The mechanic first lands or files any separable lawful repairs so nothing independent waits on the blocked item.
- For an item that genuinely needs a prohibited specification or policy change (for example, two owner rulings contradict each other or an obsolete criterion asks for deleted behavior), the mechanic records `OBSTACLE: definition` with the exact evidence. The design seat owns the amendment and, only when the choice is genuinely owner-reserved, lands a contextualized `OQ-*` question in the owning document. The item waits only on `question-open`; `conflict-owner` and `obstacle-owner` are not live routes.
- Machinery failures or repeat contradictions route to the executable whale/drain handlers, never to a direct owner hold. The mechanic slot is released while unrelated work continues.

---

## 5. Dedicated Seat, Profiles, Store Events, and Status Surfaces

### 5.1 `SeatMechanic` in backend policy and seat profiles (`D-MC8`)

*Designer's decision (`D-MC8`, from an operator request, reconciled 2026-12-22 with the global no-seat-escalation policy); the owner may overturn the seat details.*

1. **Seat constant and brief template:**
   - [`tools/tillr-item/item/seat.go`](../../tools/tillr-item/item/seat.go) declares `SeatMechanic = "mechanic"`.
   - `tools/tillr-run/backends/brief-template-mechanic.md` (mirrored into `yolo-packs/tillr/` via `just pack-sync`) carries the ten required preflight `##` headings ([`tools/tillr-run/backends/preflight.sh`](../../tools/tillr-run/backends/preflight.sh)) and injects: the escalation reason and `mechanic_readings`, the item's full refusal history and `refusal_causes`, any pinned donor commit (`refs/tillr/runs/<run_id>`), active `.tillr/heavy/` failure summaries, the seven bounded `mechanic-*` CLI abilities with their remaining per-run limits, and the six hard prohibitions.
2. **Seat profile mapping (owner chooses model strength):**
   - [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) (the tracked placeholder specimen, `D-DSP14`) adds `"mechanic": "pi-designer"` (`example-vendor/model-frontier`) in `seats`, omits `"mechanic"` from `read_only_seats`, and adds `seat_purposes["mechanic"]`: `"Diagnose and repair non-converging items or red trunk episodes using cross-run logs, full-suite runs, explicit gated reverts, splits, and scoped dependency pauses."`
   - In the owner's personal profiles (`~/.config/tillr/backend-policy.<name>.json`, [`tillr-seat-profiles.md` `D-DSP10`](./tillr-seat-profiles.md#decision-ledger)), `"mechanic"` is an independent key in `seats`, so the owner chooses directly how strong a model and effort level fills it in each profile (for example, pairing Opus / frontier high-effort on `mechanic` while keeping Sonnet / medium-tier on `build`).
   - Compatible out of the box with ordered subscription profile switching ([`tillr-quota-profile-switching.md`](../reference/tillr-quota-profile-switching.md)): `"mechanic"` is an active seat backend validated across every listed profile at startup (`tillr-drain loop --check`).
   - Backend profiles map `"mechanic"` directly to one selected backend. `Policy.CheckEscalate` refuses every non-empty `escalate` entry, so `escalate["mechanic"]` is not an exception and cannot silently warm up a weaker model on already-stuck work. A real `OBSTACLE: seat` routes to `design` under the current policy; the design seat may split, amend, or file a defect, while a profile switch selects a different backend for later runs.

### 5.2 Escalation and ability store events (`drain.escalated` and `drain.mechanic-action`, `D-MC9`)

*Designer's decision (`D-MC9`, from an operator request); the owner may overturn this.*

Every rung transition and every ability invocation writes an immutable event in `.tillr/state.db` (registered for utility `"drain"` in `event.Register` and declared in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) with `"provider": "tillr-drain"`, `"owner": "drain"`):

1. **`drain.escalated` (`object_type = "item"`, `object_id = <item_id>`):**
   ```json
   {
     "item_id": "fixer-main-<sha>",
     "from_stage": "worker",
     "to_stage": "mechanic",
     "from_seat": "build",
     "to_seat": "mechanic",
     "trigger_kind": "fixed-threshold",
     "threshold_name": "distinct_failing_causes",
     "reading": 38,
     "threshold": 4,
     "standing": "fixed-by-ruling",
     "ruling_ref": "R-MC1",
     "donor_run_id": "run-fixer-main-<sha>-a1",
     "donor_sha": "<candidate-sha>",
     "reason": "38 distinct failing cases in attributed trunk proof (>= 4 fixed-by-ruling threshold)",
     "mechanic_readings": { "...": "full snapshot from Section 3.2" }
   }
   ```
   `trigger_kind` is a closed enum: `"split-signal"` (`worker -> split-call-design`), `"fixed-threshold"` (`worker/split -> mechanic` or `mechanic -> design`), `"identical-repeat"` (`worker -> mechanic/design`), `"authority-conflict"` (`worker/mechanic -> design` on `OBSTACLE: definition` or a prohibited specification change), or `"question-published"` (`design -> question-open` for an owner-reserved choice). No value routes directly to `conflict-owner`.

2. **`drain.mechanic-action` (`object_type = "item"`, `object_id = <item_id>`):**
   ```json
   {
     "mechanic_run_id": "run-fixer-main-<sha>-m1",
     "item_id": "fixer-main-<sha>",
     "ability": "pause-dependents",
     "outcome": "ok",
     "summary": "paused 2 queued items touching go-test-tillr-store until fixer-main-<sha> lands",
     "usage_in_run": 1,
     "limit_in_run": 3,
     "linked_ids": ["pause-01"]
   }
   ```
   Refused attempts (such as a `mechanic-pause` rejected for a wildcard path, a `mechanic-revert` whose inverse checks fail, or a split that exceeds its part limit) also record `drain.mechanic-action` with `"outcome": "refused"` and the refusal reason so nothing the mechanic tried is invisible.

### 5.3 Hold rules and status surfaces (`D-MC9`)

[`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) adds three rules (verified by `TestEveryReasonConstantHasAHoldRule`, `TestWaitingEveryDrainReasonHasARule`, and [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/) snapshots `names/hold-reasons.txt` and `holds/hold-rules.json`):

| Reason constant | `Class` | `Where` | `Mover` |
| :--- | :--- | :--- | :--- |
| **`"escalated-mechanic"`** | `"waits on work"` | `"queue"` | `"the mechanic seat; dispatches when a mechanic slot is free"` |
| **`"escalated-design-from-mechanic"`** | `"waits on work"` | `"queue"` | `"design; divide or reframe the non-converging mechanic candidate"` |
| **`"mechanic-dependency-paused"`** | `"waits on work"` | `"queue"` | `"the named repair item to land or the named check to turn green"` |

All three carry `Class = "waits on work"` - never `"needs you"` and never `"alarm"` - because an active agent or machine-checked repair inside tillr owns the next move ([Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) and [Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)). A genuine owner question is represented by `question-open`, not a mechanic hold or direct conflict-owner state.

How each status surface renders stuck items and readings:

- **`tillr drain why` and `tillr drain why <item>`:** Displays the active chain rung (`worker`, `split-call-design`, `mechanic`, `design (post-mechanic)`, or `owner`), the latest `drain.escalated` trigger (`threshold_name`, `reading` vs `threshold`, `"fixed by ruling R-MC1"`), the live `mechanic_readings` block, any `mechanic-dependency-paused` clearing target (`until item <id> lands` or `until check <id> is green`), and a count of `drain.mechanic-action` events on the item.
- **`tillr item show --store <path> --item <id>` (`item.record` JSON envelope by default; optional `--text`, no `--json` flag):** `ShowWithQuestions` in [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) reads `.tillr/state.db`'s `events` table via `r *store.Reader` (without importing `tools/tillr-drain`) to expose `mechanic_readings` from the first candidate refusal in the current convergence epoch onward (`s1`), and in `s7` adds `escalation_rung`, `escalation_holder`, `mechanic_actions`, and `paused_by` from recorded `drain.escalated`, `drain.mechanic-action`, and `drain.mechanic-pause` events.
- **`tillr view waiting` and `tillr view status`:** Shows mechanic pool occupancy (`mechanics: M/K running`), lists items queued for or running on `mechanic` and items held in `mechanic-dependency-paused` with their exact mover and reason, and keeps `tillr view alarms` clean unless a genuine backend or loop fault occurs.
- **Observatory (`tools/tillr-view/web`, `ItemRunPages.tsx`):** Renders the four repair rungs (`Worker -> Split -> Mechanic -> Design`) and links a design-authored `question-open` state separately when present. It displays the four `[mechanic]` threshold gauges labeled `fixed by ruling`, lists mechanic actions with links to child items/logs, and shows scoped dependency-pause badges naming the clearing item or check.

---

## 6. Motivating Case Replayed and Alternatives Considered

### 6.1 The 2026-11-27 episode replayed

| Step | What happened on 2026-11-27 (unbuilt) | What happens under this design |
| :--- | :--- | :--- |
| **Proof fails `38` tests across multiple causes; auto-revert not possible** | `fixer-main-<sha>` dispatches on `SeatBuild` as an ordinary worker. | `fixer-main-<sha>` has `distinct_failing_causes = 38 >= 4` (`fixed-by-ruling`). `drain.escalated` fires immediately on pass `1`; `fixer-main-<sha>` dispatches on **`SeatMechanic`** in its dedicated mechanic slot while all ordinary build lanes keep running unrelated items. |
| **Diagnosis** | The `build` worker sees only the truncated summary in its brief, cannot read `.tillr/heavy/` check logs or sibling run logs, and guesses a monolithic fix that fails gate on shifting tests `15` times across `9+` hours and `30` landings. | The mechanic calls `tillr drain mechanic-logs --proof` (`inspect-logs`), reads the `38` failing test outputs across `.tillr/heavy/`, and identifies three independent root causes (`C_A` from one bad unproved landing, `C_B` in `pack-sync-test`, and `C_C` in `tillr-drain`). |
| **Isolation & parallel repair** | Nothing splits; unrelated landings keep piling up while items touching the broken checks fail redundantly. | The mechanic files or splits targeted fix-forward repairs for `C_A`, `C_B`, and `C_C`, pauses *only* dependent checks on `C_A`/`C_B`/`C_C` through those repair items, and never lands an automatic inverse of an already-landed commit. |
| **Convergence** | Required manual operator log reading and hand-filed split after `9` hours. | Both small child repairs land independently through `tillr-gate` and `tools/tillr-land`; `mechanic-pause` auto-clears as each lands; the next trunk proof passes and advances `refs/tillr/green`; zero owner wakeups and zero global drain stops occur. |

### 6.2 Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| **Give every `build` worker all seven mechanic abilities** | **Rejected.** Letting every ordinary build run explicitly revert named landings, pause peer items, run full heavy suites, and bypass piece `write_scope` destroys least-privilege isolation and multiplies suite load across all lanes. |
| **Wait to measure store percentiles before setting `[mechanic]` thresholds (`D-SP15`)** | **Rejected by [`R-MC1`](#R-MC1).** The owner explicitly authorized *"auto fixed thresholds that don't bother me and stop things"* (`2026-11-27`) so 9-hour loops stop happening now, while recording live `mechanic_readings` lets values be tuned from real runs later. |
| **Park an item on `owner` when `mechanic_refusal_limit` is reached** | **Rejected.** Violates [`R-MC1`](#R-MC1) (*"auto fixed thresholds that don't bother me"*), the request's rule that a threshold never holds an item on the owner, and [`operator-decisions-inside-tillr.md` T2](./operator-decisions-inside-tillr.md#4-the-rules). Routing `mechanic_refusal_limit` to `design` decomposes or reframes stuck work inside tillr, reaching `owner` only on a genuine owner-reserved question. |
| **Skip the split call and route multi-cause gate refusals straight to `mechanic`** | **Rejected.** Contradicts [`tillr-item-split.md` `P3`](./tillr-item-split.md#4-the-rules-a-split-keeps) (where `design` alone divides user criteria so accepted donor parts land immediately) and disagrees with the gate-refusal split-signal design. |
| **Pause the entire drain while `mechanic` repairs a red trunk** | **Rejected by [`R-MC1`](#R-MC1)** (*"just don't want it to stop progress"*). `mechanic-pause` holds *only* items that depend on the broken item, check, or path, with a mandatory auto-clearing fact. |

### 6.3 What this design does not do

- **Never ends, drops, or parks an item on the owner by count.** Crossing a fixed threshold routes work between agents inside tillr (`mechanic`, then `design`). Only a concrete owner-reserved choice becomes a landed `OQ-*` question and `question-open` hold.
- **Never creates a second repair queue or background daemon.** Mechanic work stays ordinary store-backed item runs scheduled by `tillr-drain` inside its dedicated `max_concurrent` slot pool (wired under `tools/tillr-drain/internal/` via `bgactors.State` without adding direct fields or mutexes to `drain.Loop`).
- **Never grants specification or gate authority to `SeatMechanic`.** Rewriting user-facing prose criteria (`P3`), amending `design`-authority invariants, editing `tools/gate/**` check definitions, or adding entries to [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) remain outside `mechanic`'s boundary; the mechanic repairs code, re-enables fixed tests, splits verifier-less repairs, or escalates with evidence.
- **Never replaces [`trunk-proof-per-test-flaky-judgment.md`](../reference/trunk-proof-per-test-flaky-judgment.md) or [`tillr-item-split.md`](./tillr-item-split.md).** Per-test proof disabling (`D-TPF6`) supplies the proof-triggered mechanic jobs that run on `SeatMechanic`, and [`tillr-item-split.md`](./tillr-item-split.md) (`S1`, `S11`, and [§7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)) governs split signals and verifier-less cause-part validation.

---

## Open Questions

None. The former [`OQ-MC3`](#OQ-MC3) is settled by the repository-wide policy that `Policy.CheckEscalate` refuses every non-empty per-seat `escalate` list. `mechanic` maps to exactly the backend selected for that seat, and a seat obstacle escalates through `design`; there is no mechanic-specific model ladder to design. [`OQ-MC2`](#OQ-MC2) remains settled as Option A for an explicitly invoked, gated revert ability; the 2026-12-22 ruling removes only automatic threshold dispatch of that ability.

---

## Decision Ledger

Per [`decision-provenance-review.md` §6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), [`R-MC1`](#R-MC1) quotes the owner's dated words verbatim. [`D-MC1`](#D-MC1)–[`D-MC10`](#D-MC10) and pruned [`OQ-MC1`](#OQ-MC1)–[`OQ-MC2`](#OQ-MC2) are designer decisions the owner may overturn. [`OQ-MC2`](#OQ-MC2) remains Option A with an explicit-call boundary; the automatic path is removed. [`OQ-MC3`](#OQ-MC3) is closed without becoming owner policy because later global engineering policy decides its subject.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="R-MC1"></a>[`R-MC1`](#R-MC1) | **Owner ruling:** *"we should also have a fixer agent with real abilities that can be in a escalation chain for fixing when we hit some thresholds. auto fixed thresholds that don't bother me and stop things are just fine. just don't want it to stop progress."* | 2026-11-27, owner | [§1.1](#11-the-2026-11-27-owner-ruling-and-the-operators-reading-r-mc1-d-mc1) | Partly (`s1`–`s3`: `b69225ac`, `df35b7da`, `ab4baa3f`; routing in `s6`) |
| <a id="OQ-MC1"></a>[`OQ-MC1`](#OQ-MC1) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - settled by [`operator-decisions-inside-tillr.md` §5.6](./operator-decisions-inside-tillr.md#56-a-blocking-defect-moved-to-the-front); owner may overturn).** Keep mechanic reordering strictly derived from recorded `blocked_by` edges and trunk-red priority without mutating the owner's stored queue order (Option A). | 2026-12-02, designer | [§4](#4-mechanic-abilities-limits-store-records-and-prohibitions) | No (`s8`) |
| <a id="OQ-MC2"></a>[`OQ-MC2`](#OQ-MC2) | **Designer's decision (pruned under the open-question gate; owner may overturn).** Keep the explicitly invoked, ordered leaf-first gated revert of `1`–`3` unproved post-green landings as a mechanic ability (Option A). [Operating rulings §3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) removes **automatic** post-gate revert dispatch, not the mediated `mechanic-revert` command: thresholds route to targeted fix-forward repair, while a mechanic may separately name the exact landing, reason, and proving checks. | 2026-12-02; amended 2026-12-22 | [§4](#4-mechanic-abilities-limits-store-records-and-prohibitions) | No (`s5`) |
| <a id="OQ-MC3"></a>[`OQ-MC3`](#OQ-MC3) | **Superseded as a non-question.** [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) and `Policy.CheckEscalate` already settle the repository-wide engineering rule: no seat has an automatic model-escalation list; `mechanic` starts on its selected backend and a seat obstacle routes to `design`. No owner ruling or mechanic-specific exception is claimed. | 2026-12-22, designer | [§5.1](#51-seatmechanic-in-backend-policy-and-seat-profiles-d-mc8) | Yes (`Policy.CheckEscalate`) |
| <a id="D-MC1"></a>[`D-MC1`](#D-MC1) | **Designer's decision (confirming the operator's reading of [`R-MC1`](#R-MC1), from an operator request); the owner may overturn this.** A fixed threshold in `.tillr.toml` may trigger an automatic escalation to an agent inside tillr (`mechanic`, and from a non-converging `mechanic` to `design`), provided the escalation asks nothing of the owner and stops no other work in the drain. This relaxes, for internal agent escalation only, the rule in [`tillr-item-split.md` §10.5](./tillr-item-split.md#105-no-count-of-attempts-stops-work) (`D-JL10`, `D-SP15`) that no count routes an item, while keeping intact the rule that no threshold ever closes, drops, fails, or holds an item on the owner. The retry breaker is a narrower path: at `retry_breaker_held`, run one read-only mechanic diagnosis per item, then route every later trip directly to `rung:whale` with that diagnosis. See [Retry breaker triage](#retry-breaker-triage). | 2026-11-27, designer, from an operator request | [§1.1](#11-the-2026-11-27-owner-ruling-and-the-operators-reading-r-mc1-d-mc1) | Partly (`s1`: `b69225ac` thresholds and readings; routing in `s6`) |
| <a id="D-MC2"></a>[`D-MC2`](#D-MC2) | **Designer's decision (from an operator request); the owner may overturn this.** Fit repair convergence and specification authority into the unified ladder: worker repair -> split call -> mechanic -> design; design then uses the normal executable handlers, landing a contextualized `OQ-*` question only for a genuine owner-reserved choice. `OBSTACLE: definition` goes to `design`; direct `conflict-owner` and `obstacle-owner` routes do not exist. `mechanic` holds elevated operational reach with worker-level specification authority. | 2026-11-27, amended 2026-12-22 | [§2.1](#21-fitting-convergence-escalation-onto-the-authority-ladder-d-mc2) | No (`s6`) |
| <a id="D-MC3"></a>[`D-MC3`](#D-MC3) | **Designer's decision (from an operator request); the owner may overturn this.** Harmonize mechanic escalation with [`tillr-item-split.md`](./tillr-item-split.md)'s gate-refusal signal `S11` ([`OQ-SP2`](./tillr-item-split.md#OQ-SP2)) and verifier-less splits ([§7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)): at every `verify-not-done` or `gate` refusal, active measured split signals (`S1`, and `S11` once promoted) are evaluated **before** `[mechanic]` thresholds on unsplitted user items so `design` divides splittable items first (`P3`); `"no split"` answers, post-split parts, and multi-cause generated repairs (`fixer-main-*`, proof mechanic jobs, `defect-*`) advance directly to `mechanic`, sharing the single `GateRefusalCauses` calculation on `drain.refusal`. **Rejected:** routing splittable oversized items straight to `mechanic` ahead of `split-call-design`. | 2026-11-27 (updated 2026-11-30), designer, from an operator request | [§2.2](#22-agreement-with-gate-refusal-split-signals-and-verifier-less-splits-d-mc3) | No (`s6`) |
| <a id="D-MC4"></a>[`D-MC4`](#D-MC4) | **Designer's decision (from an operator request); the owner may overturn this.** Run `mechanic` in a dedicated concurrency pool (`[mechanic] max_concurrent = 1`, outside ordinary `--lanes` / `--max-agents`) so ordinary items keep dispatching without interruption; when `mechanic` reaches `mechanic_refusal_limit`, keep its candidate pinned on the item branch and independent filed repairs running while escalating to `design` (`escalated-design-from-mechanic`) - never ending work and never parking on `owner` by count. | 2026-11-27, designer, from an operator request | [§2.3](#23-why-progress-never-stops-and-thresholds-never-wait-on-the-owner-d-mc4) | Partly (`s2`: `df35b7da` dedicated mechanic pool; post-mechanic design escalation in `s6`) |
| <a id="D-MC5"></a>[`D-MC5`](#D-MC5) | **Designer's decision (from an operator request); the owner may overturn this.** Add `[mechanic]` to `.tillr.toml` ([`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)) with four universal escalation thresholds - `non_converging_refusals = 5`, `distinct_failing_causes = 4`, `unproved_trunk_landings = 10`, and `mechanic_refusal_limit = 3` - plus `max_concurrent = 1`, reloaded on trunk `.tillr.toml` landings in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go). Exclude infrastructure/quota/no-verdict endings per [Landing Principle 5](./landing-principles.md#5-only-verdicts-charge), reset item convergence epochs on named assignment/base events (`item.add`, `item.update` `waiting_on.source == "split"` / `item.split-answer` `status == "split"`, `item.conflict` `status == "answered"` as narrowed by [`D-MC11`](#D-MC11), `drain.stale-base`, `item.wait-released`), mark every threshold `"standing": "fixed-by-ruling"` (`R-MC1`), compute `mechanic_readings` in `tools/tillr-drain/internal/mechanic/` to embed on `drain.refusal` payloads from the first refusal, and re-expose the latest current-epoch `drain.refusal` `mechanic_readings` from `.tillr/state.db` `events` in `ShowWithQuestions` ([`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go)) on `tillr item show`'s JSON `item.record` envelope (keeping JSON as `showFace`'s default output and [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) unchanged). **Rejected:** trunk-only thresholds; counting `AttemptInfrastructure` or `gate-no-verdict` toward mechanic escalation; hiding readings below threshold; adding a `tools/tillr-drain` import to `tillr-item`; adding a text mode to `tillr item show` as part of `s1`. **Later change:** `23e4a8c5` added an optional `--text` summary to `tillr item show`, so the last rejection no longer describes the CLI; JSON is still the default. | 2026-11-27 (updated 2026-12-24), designer, from an operator request | [§3](#3-fixed-thresholds-in-tillrtoml-and-live-readings) | Yes (`s1`: `b69225ac`) |
| <a id="D-MC6"></a>[`D-MC6`](#D-MC6) | **Designer's decision (from an operator request), amended by later owner rulings.** Grant `seat == "mechanic"` seven bounded, store-audited abilities: log inspection, isolated suite runs, whole-tree edits, explicitly invoked gated `mechanic-revert`, deduplicated filing/splitting/reordering, scoped dependent pauses, and a digest-deduplicated restart request. Automatic inverse-landing dispatch is excluded by the 2026-12-22 fix-forward policy; only the named, checked explicit command remains. | 2026-11-27, amended 2026-12-22 | [§4.1](#41-summary-of-the-seven-abilities-their-limits-and-their-store-records-d-mc6), [§4.2](#42-behavioral-rules-for-each-ability) | Partly (`s3`: `ab4baa3f`; `s4`, `s5`, and `s8` remain) |
| <a id="D-MC7"></a>[`D-MC7`](#D-MC7) | **Designer's decision (from an operator request); the owner may overturn this.** Enforce the six prohibitions mechanically through shims and `MechanicBoundaryViolation`. A genuinely owner-reserved change goes through `design` and a landed `question-open` document question; it never uses `conflict-owner` or `obstacle-owner`. | 2026-11-27, amended 2026-12-22 | [§4.3](#43-what-the-mechanic-may-not-do-and-mechanical-enforcement-d-mc7) | Yes (`s2`: `df35b7da`) |
| <a id="D-MC8"></a>[`D-MC8`](#D-MC8) | **Designer's decision (from an operator request), settled 2026-12-22 (reconciled 2026-12-25); the owner may overturn this.** Add `SeatMechanic = "mechanic"`, its brief, and the profile mapping. The selected profile backend is the mechanic backend; every non-empty per-seat `escalate` list is globally invalid (`Policy.CheckEscalate` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go), invoked by `Policy.Check` in [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go) and tested by `TestPolicyCheckRejectsNonEmptyEscalate` in [`tools/tillr-drain/internal/policy/seat_escalation_test.go`](../../tools/tillr-drain/internal/policy/seat_escalation_test.go); [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json) maps `"mechanic"` to `"pi-designer"` with no `"escalate"` key), so former [`OQ-MC3`](#OQ-MC3) requires no new implementation. Retire companion-plan task `s9` (`item-tillr-mechanic-escalation-s9`) via `- **Cancelled by ruling:**` under [`tillr-mechanic-escalation-plan.md#task-s9-apply-the-ruled-seatmechanic-profile-escalation-policy`](./tillr-mechanic-escalation-plan.md#task-s9-apply-the-ruled-seatmechanic-profile-escalation-policy) so `tillr item sync` closes the open stored item instead of stranding it after `3482b454` deleted the heading (answering `conflict-run-item-tillr-mechanic-escalation-s9-a1-n1`). **Rejected:** adding a mechanic-specific `escalate["mechanic"]` exception against [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) (`3ec96100`), or deleting the `### Task s9` heading without a cancellation marker. | 2026-11-27, settled 2026-12-22 (reconciled 2026-12-25), designer | [§5.1](#51-seatmechanic-in-backend-policy-and-seat-profiles-d-mc8) | Yes (`s2`: `df35b7da` plus `Policy.CheckEscalate`: `3ec96100`) |
| <a id="D-MC9"></a>[`D-MC9`](#D-MC9) | **Designer's decision (from an operator request); the owner may overturn this.** Emit `drain.escalated` on every rung transition and `drain.mechanic-action` on every ability call (including refused calls), register new `drain.*` events in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), register `"escalated-mechanic"`, `"escalated-design-from-mechanic"`, and `"mechanic-dependency-paused"` (`Class = "waits on work"`) in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/), and surface the active holder, reason, `mechanic_readings`, scoped pauses, and mechanic actions across `tillr drain why`, `tillr item show`, `tillr view waiting`, `tillr view status`, and Observatory `ItemRunPages.tsx`. | 2026-11-27 (updated 2026-11-30), designer, from an operator request | [§5.2](#52-escalation-and-ability-store-events-drainescalated-and-drainmechanic-action-d-mc9), [§5.3](#53-hold-rules-and-status-surfaces-d-mc9) | Partly (`s3`: `ab4baa3f` `drain.mechanic-action`; `drain.escalated` and hold rules in `s4`/`s6`; CLI/Observatory surfaces in `s7`) |
| <a id="D-MC10"></a>[`D-MC10`](#D-MC10) | **Designer's sequencing decision, reconciled 2026-12-22.** Keep Tasks `s1`–`s8`; `s9` is satisfied by the global escalation-policy rule. The remaining question-free work is `s4`–`s8`; `s5` is an explicit gated recovery tool and is never an automatic threshold action. | 2026-11-27, amended 2026-12-22 | [Build Slices](#build-slices) | Partly (`s1`–`s3` built; five tasks remain) |
| <a id="D-MC11"></a>[`D-MC11`](#D-MC11) | **Designer's decision (from an operator request); the owner may overturn this.** Narrow [`D-MC5`](#D-MC5): an `item.conflict` event with `status == "answered"` starts a new convergence epoch only the first time that answer is recorded for the item. Two events carry the same answer when `conflict_id`, `design_run_id`, `design_answer_run_id`, `design_answer` and `answer_detail` are all equal. Compare with every earlier `answered` event for the item, not only the previous one, because a `closed` event usually sits between two copies. Commit fields such as `objector_head_sha`, `answer_head` and `cut_sha` are left out: they change when the drain moves or drops a commit, not when someone answers. A new conflict or a new design run's answer still starts an epoch. The refusal count (`resetsEpoch` in `tools/tillr-drain/internal/mechanic/readings.go`) and `tillr item show` (`currentMechanicReadings` in `tools/tillr-item/item/mechanic_readings.go`) use one shared rule, kept in `tools/tillr-item/item/`. The [`R-MC1`](#R-MC1) thresholds do not change. This replaces the narrower rule `8647140a` put in `resetsEpoch`, which ignores an `answered` event only when that conflict's previous status is `closed` and did not change `tillr item show`. **Rejected:** keeping that previous-status rule, since it ignores a new answer that directly follows `closed` and still resets for a repeated answer that follows another `answered` event; resetting on a changed `objector_head_sha`, since a moved commit is not an answer; and skipping only the duplicate event, since the drain needs the reopened record to build again ([`D-SCH2`](./spent-conflict-head.md#D-SCH2)). | 2026-12-24, reconciled with `8647140a` 2026-12-25, designer, from an operator request | [§3](#3-fixed-thresholds-in-tillrtoml-and-live-readings) | No (built with [`D-SCH4`](./spent-conflict-head.md#D-SCH4)) |
| <a id="D-MC12"></a>[`D-MC12`](#D-MC12) | **Designer's decision (from an operator request); the owner may overturn this.** Only a valid mechanic verdict spends the retry breaker's one mechanic allowance. An infra-invalid ending is recorded as `drain.breaker-triage-invalid`, leaves the allowance unspent, and holds the item for the whale. The drain re-arms the mechanic only after the mechanic environment changes, and never after three infra-invalid endings on one item. This applies [Landing Principle 5](./landing-principles.md#5-only-verdicts-charge) to the breaker. It keeps the one-diagnosis limit in [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) and [`D-MC1`](#D-MC1), because an infra-invalid ending gives no diagnosis. **Rejected:** re-arming at once with nothing changed, since the same fault would repeat; one re-arm per new binary with no total limit, since this repository rolls new binaries often; never re-arming, since that leaves the item stranded after the fault is fixed; and a flag on `drain.breaker-triage` instead of a new kind, since an older binary counts every event of that kind as a spent allowance. | 2026-12-25, designer, from an operator request | [Retry breaker triage](#retry-breaker-triage) | No |
| <a id="D-MC13"></a>[`D-MC13`](#D-MC13) | **Designer's decision (from an operator request); the owner may overturn this.** Bind `retry_with_brief` to one edit revision, one commit and one breaker generation, and require structured findings, at least one of which matches a refusal recorded in that generation. Without a match, the item goes to the whale. The drain stamps the authorization with what it captured when it dispatched the mechanic, and spends it in the transaction that records `drain.staged`. A retry with a preserved candidate starts from that candidate in a fresh session, and lost commits take the `candidate-lost` hold. The breaker reason never selects a destination. **Rejected:** a special case for the token ceiling, since the match rule already covers it; matching against `refusal_causes`, since those strings carry test and assertion text; stamping at settlement, since an edit made during the mechanic run would go unnoticed; binding to the trunk tip, since every landing would void the retry; spending when the run is claimed, since a staging failure would use up the authorization with no run; and restarting from the base, since that discards the work the findings describe. | 2026-12-26, designer, from an operator request | [What a mechanic retry is bound to](#what-a-mechanic-retry-is-bound-to) | No |

---

### Retry breaker triage

The [per-item retry breaker](./drain-quota-burn-and-scope-controls.md#OQ-QB5) stops ordinary dispatch at its existing ceiling. Its first trip allows one read-only mechanic run, with the trigger, recent failed runs, split calls, verifier findings and trunk history. This allowance survives retry and amendment generations. If the seat is not configured, or the run does not return a usable diagnosis, the whale takes over. Once a valid verdict is recorded, a second trip always bypasses the mechanic and includes its prior diagnosis in the whale hold.

**Only a valid verdict spends the allowance ([`D-MC12`](#D-MC12), decided 2026-12-25, not built yet).** Until this is built, a mechanic run that ends without a verdict also spends the allowance, because `settleBreakerTriage` in [`workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go) records it as an `escalate_whale` verdict. The decided behavior is:

- **Valid verdict:** the run exited with code 0 and `run.DecodeMechanicVerdict` accepts its summary. All five verdicts count: `close_obsolete`, `retry_with_brief`, `amend_or_split`, `file_defect_and_wait` and `escalate_whale`. A valid verdict still counts when the drain has to route it to the whale instead, for example when a close is refused. It is recorded once as `drain.breaker-triage`, spends the allowance for good, and is never re-armed.
- **Infra-invalid ending** *(coined here)*: any other ending of that run, such as exit code 2 (`refused-by-check`), a killed run, or a summary that does not decode. It is recorded once per run as a new event kind, `drain.breaker-triage-invalid`, with the run id, the attempt, the reason and the mechanic environment. It does not spend the allowance. The item stays held for the whale, and the hold says the mechanic returned no verdict and what would re-arm it.
- **Mechanic environment** *(coined here)*: what could make the same run end differently. It is the digest of the running drain binary (`BuildStamp.Digest`), the name of the backend chosen for the mechanic run, and a hash of that backend's policy entry. The drain captures it when it dispatches the run, not when it settles it, because a restart can fall between the two.
- **Re-arming:** at the next planning pass, the drain may dispatch the mechanic again only if the current environment differs from the environment of every earlier infra-invalid ending on the item. An unknown binary digest never counts as a change. Three infra-invalid endings on one item, across all generations, end automatic re-arming, and the whale keeps the hold. The limit of three follows [operating ruling 1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down).
- **Items already stranded:** older `drain.breaker-triage` events whose disposition is `escalate_whale` and whose whole diagnosis is the generated text `mechanic ended without a valid verdict (<run state>)` are read as infra-invalid endings with an unknown environment. They count toward the limit of three, and the first identified environment re-arms them. Stored events are not rewritten.

The mechanic returns a structured decision, not a change. It may ask to close the item with a full commit SHA reachable from trunk, authorize exactly one fresh attempt with its diagnostic brief ([bound as described below](#what-a-mechanic-retry-is-bound-to)), hand off to the split-design workflow for amendment or splitting, report a tillr defect, or escalate to the whale. If a live conflict or an exhausted auxiliary workflow rules out amendment or splitting, the whale gets the diagnosis instead. For tillr defects, `breaker_tillr_bug_route` accepts `"escalate-whale"` (the default for consumers) or `"file-item"` (self-hosted tillr). The latter files or joins a deduplicated defect and makes the original item wait on it.

#### What a mechanic retry is bound to

*Designer's decision ([`D-MC13`](#D-MC13), 2026-12-26, from an operator request); the owner may overturn this. Not built yet.* Until this is built, a `retry_with_brief` verdict carries only prose and is bound to no revision or commit. The planner also sets no retry candidate for it, so the worker starts on the trunk without the refused commits.

Three terms are used below:

- **Breaker generation:** the item's runs since its last breaker reset, as `EvaluateCircuitBreaker` in [`repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go) selects them. An operator retry, an amendment and an edit are resets. A mechanic verdict is not.
- **Bound commit** *(coined here)*: the commit the mechanic's findings describe. It is the head of the preserved candidate from the last run that finished before the mechanic. If that run left no candidate, it is that run's recorded base. It is not the trunk tip, so a moving trunk does not change it.
- **Retry authorization** *(coined here)*: the drain's permission to start one run from one `retry_with_brief` verdict. It is stored on that verdict's `drain.breaker-triage` event. It is not an operator retry, and it does not reset the breaker generation.

**The breaker reason is a fact, not a route.** The mechanic's brief states why dispatch stopped. No drain code maps any reason, including the token ceiling, to a verdict or a destination.

**Findings.** A `retry_with_brief` verdict carries a `findings` list. The verdict's existing 8,192-byte limit covers the whole list, so there is no separate limit on entries. Each entry has:

| Field | Content |
| :--- | :--- |
| `criterion` or `check` | Exactly one of them: a criterion id such as `c5`, or a check name |
| `problem` | What is still wrong; not empty |
| `paths` | One or more repository-relative paths; an absolute path or one containing `..` is refused |

**At least one finding must match a recorded refusal.** When the verdict settles, the drain compares names exactly with the `drain.refusal` events of the item's current breaker generation, leaving out runs the breaker acquits:

- **A `criterion`** matches a criterion the refusal records as not done. `verify_feedback.findings[].criterion` holds one only when the verifier classified its findings. The build must therefore record every not-done criterion id in a new `unmet_criteria` list on the refusal. The drain never reads ids out of the `detail` prose.
- **A `check`** matches an entry of `failing_checks`. For a refusal with no criterion and no failing check, such as `fence` or `conflict`, it matches the refusal's `step`.
- **`refusal_causes`** is not compared. Its strings join a check, a test and an assertion, so a plain check name would not equal them.

The mechanic's brief lists every name that can match, because the refusal payloads it shows are cut at 1,200 characters.

If the list is missing or empty, any entry breaks the table above, or nothing matches, the drain refuses the retry. The item goes to the whale with the diagnosis and the reason for the refusal. The verdict still spends the mechanic allowance ([`D-MC12`](#D-MC12)). A generation with no recorded refusal can never match, so a trip on the token ceiling alone cannot become a retry.

**Stamping.** When the drain dispatches the mechanic, it captures the item's `edit_revision`, the bound commit, the run that commit came from, and the breaker generation. When the verdict settles, it copies them into the authorization. The mechanic never supplies them, and any that it sends are ignored. Because they are captured at dispatch, an edit made while the mechanic was reading voids the authorization.

**Checking and spending.** An authorization is valid only while all of these hold:

1. Its breaker generation is still the current one.
2. The item's `edit_revision` equals the stamped one.
3. The bound commit, resolved again the same way without counting the mechanic's own run, equals the stamped one.
4. No run has spent it.

The planner makes the decision: it checks all four before it offers the retry. The drain makes the write: the transaction that records `drain.staged` checks all four again and records the spend, as a new `drain.breaker-retry-spent` event that names the mechanic run and the retry run. Nothing else writes that event.

| What happens | Result |
| :--- | :--- |
| A check fails in the staging transaction | Nothing is staged, the claim is withdrawn, and the next planning pass decides again |
| The drain stops before that transaction commits | The authorization is unspent |
| The drain stops after it commits | The same run id is launched again; a second run never starts |
| The authorization is invalid and the breaker is still tripped | No run starts. The breaker hold stands for the whale and names the failed check |
| An edit, an amendment or an operator retry reset the breaker | No hold is left to stand. Ordinary dispatch decides, without the authorization or its findings |
| A `retry_with_brief` event has no stamp because it was recorded before this was built | It is not a valid authorization |

**Where the retry starts.** It always uses a fresh worker session.

- **With a preserved candidate:** it starts at the writing step, from the bound commit with that candidate's recorded base. It does not replay the candidate onto a newer trunk first. This covers every refusal that left commits, including a gate refusal. A reverted landing or a failed live check is not a preserved candidate, because that work already reached the trunk.
- **When those commits cannot be restored:** the item takes the existing `candidate-lost` hold. It never falls back to the base, and the authorization stays unspent.
- **With no candidate:** it starts on the current trunk, as today.
- **When a raised conflict is waiting for design:** the design run that answers it is the one run the authorization starts. It is checked and spent the same way. How that run picks its starting commit does not change.

The brief of the run it starts shows the diagnosis, then every finding with its name, problem and paths.

**Done means** tests show all of these:

- A token-only trip with no refusal never starts a retry.
- After the edit revision or the bound commit changes, no run starts from the authorization.
- One authorization starts at most one run, including across a drain restart.
- A retry with a preserved candidate starts from its commits, with the findings in its brief.

## Build Slices

*Designer's sequencing decision ([`D-MC10`](#D-MC10)); the owner may overturn this.* Concrete task definitions live in the companion plan [`tillr-mechanic-escalation-plan.md`](./tillr-mechanic-escalation-plan.md). **Tasks `s1`, `s2`, and `s3` are built on `HEAD`**. **Tasks `s4`–`s8` have no open questions and remain to build.** `s5` implements only explicit gated `mechanic-revert`; automatic revert remains removed. `s9` is already implemented by the global refusal of non-empty per-seat escalation lists. Whenever a code slice touches `tools/tillr*`, run `just format` and `just pack-sync` in the same commit.

1. **Slice 1 (`s1`, built in `b69225ac`) - `[mechanic]` settings in `.tillr.toml` and recorded `mechanic_readings` from the first refusal (observation-only; `D-MC5`).**
   - Add `Settings.Mechanic` (`non_converging_refusals = 5`, `distinct_failing_causes = 4`, `unproved_trunk_landings = 10`, `mechanic_refusal_limit = 3`, `max_concurrent = 1`), validation, `DefaultMechanicSettings()`, and `StartupLine()` output in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (trusted root/trunk `.tillr.toml` only; `ReadChecksDir` unchanged), plus trunk-landing reload (`reloadSettingsOnLanding`) in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go).
   - Compute convergence-epoch `mechanic_readings` (`standing: "fixed-by-ruling"`, excluding non-verdicts per [Landing Principle 5](./landing-principles.md#5-only-verdicts-charge)) in new package `tools/tillr-drain/internal/mechanic/`, embed them on candidate-verdict `drain.refusal` payloads without changing routing yet, and re-expose the latest current-epoch `drain.refusal` `mechanic_readings` from `.tillr/state.db` `events` in `ShowWithQuestions` ([`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go)) on `tillr item show`'s JSON `item.record` envelope (leaving `showFace` flags, `ReadStored`, and [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) unchanged).
2. **Slice 2 (`s2`, built in `df35b7da`) - `SeatMechanic = "mechanic"`, dedicated concurrency pool, brief template, and mechanical prohibition guards (`D-MC4`, `D-MC7`, `D-MC8`).**
   - Add `SeatMechanic = "mechanic"` in [`tools/tillr-item/item/seat.go`](../../tools/tillr-item/item/seat.go), map `"mechanic"` in [`config/tillr/backend-policy.json`](../../config/tillr/backend-policy.json), add `tools/tillr-run/backends/brief-template-mechanic.md`, and add the dedicated `max_concurrent` mechanic pool inside `tools/tillr-drain/internal/mechanic/` wired via `bgactors.State`. The selected backend is used directly because global policy refuses non-empty per-seat `escalate` lists.
   - Extend [`tools/tillr-run/shims/`](../../tools/tillr-run/shims/) (`TILLR_SEAT=mechanic` pinned in `config.env`, non-bypassable `gh` write-verb refusal, `--no-verify` refusal, and `shims/lib/store.sh` opening only mediated `mechanic` CLI faces and read-only queries while keeping `sqlite3`, `tillr-gate enable`, `tillr item state`, `tillr item apply`, and `tillr item dep --remove` blocked) plus `MechanicBoundaryViolation` in `tools/tillr-drain/internal/boundary/` (refusing `tools/gate/**` check/code edits, selector additions in `[gate] disabled_tests`, `.tillr.toml` `[gate]`/`[candidate_size]`/`[review]`, owner `Decision Ledger` / `Answer:` blocks, and newly added test-skip directives, while allowing selector removals in `[gate] disabled_tests`).
3. **Slice 3 (`s3`, built in `ab4baa3f`) - Log inspection (`mechanic-logs`), isolated sharded `mechanic-suite`, whole-tree edits, and `drain.mechanic-action` events (`D-MC6`, `D-MC9`).**
   - Register `drain.mechanic-action` in `event.Register` and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json); implement `tillr drain mechanic-logs` (read-only paged access to sibling run scratch, `<lane-root>/.rolling/logs/`, loop run directories via `drainmodel.LoopDir`, and `.tillr/heavy/`, plus `MS_RDONLY` namespace mounts where `CLONE_NEWNS` is available), `tillr drain mechanic-suite` (isolated detached worktree, originally `<lane-root>/<item-id>/nodes/suite-<seq>/worktree` and unified onto `detachedpool.Pool` in `b0322f9d`, released on exit, max `3`/run, kernel cgroup/`nice` class placement per [`gate-test-capacity.md`](../reference/gate-test-capacity.md)), and whole-tree write scope on `seat == "mechanic"`.
4. **Slice 4 (`s4`) - Scoped dependency pauses (`mechanic-pause`), deduplicated defect filing and splitting, and digest-guarded `restart` requests (zero open questions, `D-MC6`, `D-MC9`).**
   - Implement `tillr drain mechanic-pause` (`drain.mechanic-pause` and automatic `drain.mechanic-pause-cleared` registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), refusing wildcards and timers, holding *only* matching dependent items while unrelated items dispatch), add `"mechanic-dependency-paused"` to [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/), enable `--filed-by mechanic --dedup-key` defect filing + `tillr item dep --add` blocker promotion ([`operator-decisions-inside-tillr.md` §5.6](./operator-decisions-inside-tillr.md#56-a-blocking-defect-moved-to-the-front)), enable direct `FileSplit` on generated/verifier-less items ([`tillr-item-split.md` §7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)) and `split-call --by mechanic` on user items, and add digest-deduplicated `tillr drain restart --role drain --by mechanic`.
5. **Slice 5 (`s5`) - Explicit gated `mechanic-revert` through `tools/tillr-land` (zero open questions, `D-MC6`, [`OQ-MC2`](#OQ-MC2) Option A).**
   - Implement `tillr drain mechanic-revert` under `revertMu` and `land.lock` for explicitly named, leaf-first reverts of `1`–`3` unproved post-green landings. It requires the fast gate plus every named check, publishes a forward inverse commit, records `drain.revert` + `drain.mechanic-action`, and returns reverted items to `in-queue`. The command is never selected by `unproved_trunk_landings` or another threshold; automatic routing stays fix-forward.
6. **Slice 6 (`s6`) - Unified escalation-chain routing and `drain.escalated` events (waits on `s4`; zero open questions, `D-MC2`–`D-MC5`, `D-MC9`).**
   - Wire the unified post-settlement router: evaluate active measured `verify` and `gate` split signals **first** on unsplitted user items, route no-split / parts / generated items crossing a fixed threshold to `seat = "mechanic"`, route mechanic non-convergence to `design` with its candidate pinned, and route genuine owner-reserved choices through design-authored `OQ-*` questions and `question-open`. On `unproved_trunk_landings`, promote an open targeted fix-forward item covering the failing-check fingerprint or, when none exists, file and dispatch one deduplicated targeted repair with the proof evidence; never depend on auto-revert. Add the two normal escalation holds and emit `drain.escalated`; no direct owner hold is emitted.
7. **Slice 7 (`s7`) - CLI (`tillr drain why`, `tillr item show`, `tillr view waiting/status`) and Observatory surfaces (waits on `s6`; zero open questions, `D-MC9`).**
   - Surface the active chain holder, `drain.escalated` reason, live `mechanic_readings` (`fixed by ruling`), active `mechanic-dependency-paused` clearing facts, mechanic pool counts, and `drain.mechanic-action` history across `tillr drain why` (text and `--json`), `tillr item show` (`item.record` JSON envelope from store events), `tillr view waiting`, `tillr view status`, and Observatory `ItemRunPages.tsx`.
8. **Slice 8 (`s8`) - Mechanic item-reordering enforcement per [`OQ-MC1`](#OQ-MC1) Option A (waits on `s4`; zero open questions, `D-MC6`).**
   - Lock in [`OQ-MC1`](#OQ-MC1) Option A (designer's decision, owner may overturn): keep stored queue order strictly owner-owned (`tillr item dep --add` + trunk-red priority only), refuse direct queue-rank mutation commands from `TILLR_SEAT=mechanic`, and record `drain.mechanic-action` (`ability: "reorder-item"`, `"ok"` or `"refused"`).
9. **Slice 9 (`s9`, retired via `Cancelled by ruling:` in the companion plan) - Satisfied by the global no-seat-escalation policy.**
   - No mechanic-specific code remains. `Policy.CheckEscalate` (`3ec96100`) refuses all non-empty `escalate` entries, so the selected `mechanic` backend starts directly and a genuine seat obstacle follows the normal `design` route. The companion plan keeps `### Task s9` with `- **Cancelled by ruling:**` so `tillr item sync` closes any open `item-tillr-mechanic-escalation-s9` and never creates it again.
