---
title: "Judges that ratchet: bound the re-review, tell a ratcheting judge from a spinning worker, and land verified work with a follow-up"
status: draft
stage: DESIGN
updated: 2026-12-19
tags:
  - tillr
  - judge
  - review
  - convergence
  - circuit-breaker
  - design
summary: "A judged item can loop for many attempts because each fresh review may raise new findings after the worker fixed every earlier one. Partial landing (D-JL42) is one part of the fix, not all of it. D-JR1 limits what a re-review may block on to unfixed earlier findings, regressions in the lines changed since the last review, safety categories, and stated criteria or recorded decisions. D-JR2 labels every judge refusal new-findings-after-fix or unaddressed-prior-finding. D-JR3 carries that label to the retry circuit breaker and the whale without changing the owner's ceilings. Whether a candidate may land while a non-blocking finding stays open, filed as a follow-up, is the owner's call, OQ-DR4 in the landing-review design."
next: "Answer OQ-DR4 (tillr-diff-review.md). D-JR2 and D-JR3 can be planned and built before the answer; D-JR1's intake classification is built with whichever disposition OQ-DR4 picks."
depends-on:
  - tillr-diff-review.md#OQ-DR4
  - shortening-verify-rounds.md
  - drain-quota-burn-and-scope-controls.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "dbded7711242eef87b599a4611999c68386b8f1b93ff8ba52365119b57beccd6"
  open-oqs:
    - docs/design/tillr-diff-review.md#OQ-DR4
---

# Judges that ratchet: bound the re-review, tell a ratcheting judge from a spinning worker, and land verified work with a follow-up

**Status:** 2026-12-19. Draft. Nothing here is built. Tree claims were checked on `fb353dfa` by reading the named files and functions. [`D-JR1`](#D-JR1) through [`D-JR4`](#D-JR4) are the designer's decisions, from an operator-filed request, and the owner may overturn any of them. [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4) waits for the owner.

> **In short.** On a judged item, every review after the first is a fresh full review, and the recorded design tells the worker to fix whatever new thing it finds. So a judge that finds one new minor point each round keeps the item looping even when every earlier finding was fixed. Partial landing ([`D-JL42`](../reference/tillr-judge-and-lifecycle.md#D-JL42)) does not stop that on its own: it covers criteria that are not finished, and it refuses any candidate that carries a diff finding. Three changes are needed together. A re-review blocks only on what it can tie to the earlier review, to the lines changed since then, or to a stated rule ([`D-JR1`](#D-JR1)). Every judge refusal is labelled by whether the worker fixed the earlier findings ([`D-JR2`](#D-JR2)). The retry circuit breaker and the whale read that label ([`D-JR3`](#D-JR3)). What happens to a re-review finding that no longer blocks is the owner's call ([`OQ-DR4`](./tillr-diff-review.md#OQ-DR4)).

**Why it matters.** The request reports that on real multi-pull-request batches judges reject about 66–75% of candidates and items average 8–13 attempts, until a person narrows the criteria by hand. Those figures are the request's; this tree holds no measurement of them ([Section 7](#7-build-items-and-what-done-looks-like) item `m1` measures the labelled rate once [`D-JR2`](#D-JR2) ships).

**Needs your ruling:** [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4), whether a candidate may land while a non-blocking re-review finding stays open, filed as a follow-up.

**Reads with:** [Diff review](./tillr-diff-review.md) (the landing review, its rule that a new objection is not a disagreement, and open question [`OQ-DR3`](./tillr-diff-review.md#OQ-DR3)), [Shortening verify rounds](./shortening-verify-rounds.md) (Signal A, the existing unfixed-criterion route), [the quota-burn controls](./drain-quota-burn-and-scope-controls.md) (the owner's breaker ruling [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)), [the judge and lifecycle reference](../reference/tillr-judge-and-lifecycle.md) (partial landing and how a worker's ending moves its item), and [the operating rulings](../reference/operating-rulings.md) (the three-attempt ceiling).

**Terms.** [The vocabulary](./tillr-vocabulary.md) defines item, criterion, candidate, judge, seat and gate. This document also uses these words, coined here:

- **Judge run:** either kind of review that can refuse a candidate: the workflow evaluator (the `verify` node, which writes criterion verdicts with `earlier_finding_fates`) or the post-gate landing review ([diff review](./tillr-diff-review.md#5-the-three-outcomes)).
- **Item generation:** the span the retry circuit breaker counts over. It starts when the item starts and again at each explicit operator or whale retry, amendment, edit or reopen (`CircuitBreakerReset` in `tools/tillr-drain/internal/runhistory/repeated_ending.go`).
- **First review** and **re-review:** the first judge run of an item generation is its first review. Every later judge run of the same kind in that generation, after one of them refused, is a re-review.
- **Prior finding:** a finding or not-met criterion that the previous judge run of the same kind returned to the worker as blocking.
- **Fix delta:** the change between the candidate the previous judge run read and the candidate the re-review reads, as `git diff <previous judged head> <current head>` reports it, with line ranges.
- **Ratchet:** a run of judge refusals in which the worker fixed every prior finding each time, and each review raised something new.

---

## 1. Diagnosis

Checked on `fb353dfa`, 2026-12-19, by reading the files named.

1. **A re-review is a full review by design.** The landing review's brief gives the next review "the earlier objection and the worker's answer" and otherwise asks for everything a first review asks for ([diff review, Section 5.2](./tillr-diff-review.md#52-an-objection)). Its Section 5.4 rules that "a new objection is not a disagreement. If the second review objects to something else, the worker fixes that too," and names the gap: "The weak point is a chain in which every objection is new, which never repeats" ([diff review, Section 5.4](./tillr-diff-review.md#54-when-the-reviewer-and-the-worker-disagree)). The ratchet in the request is that weak point.
2. **A worker's refusal ending returns every finding.** The owner's ruling [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) routes an evaluator's `not-done` as "Every unanswered finding returns to the worker with its full reason" ([lifecycle reference, Section 4.4](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10), ending 1b).
3. **The spinning worker is already detected, for the evaluator only.** The evaluator's verdict file may carry `earlier_finding_fates`, each `fixed` or `not-fixed` (`EarlierFindingFate` in `tools/tillr-item/item/verdict.go`). Signal A routes a criterion refused twice with a `not-fixed` fate to the design seat (`ReasonVerifyRepeatedUnfixed`, `"repeated-unfixed-criterion"`; [Signal A](./shortening-verify-rounds.md#41-signal-a--criterion-refused-twice-unfixed-repeated-unfixed-criterion)). The landing review's verdict (`LandingVerdict` in `tools/tillr-drain/internal/reviewcheck/landing.go`) has fields `outcome`, `criteria`, `findings` and `paths` and no fates. Its only repeat signal is the identical evidence key (`LandingKey`), which stops for the owner under [`OQ-DR2`](./tillr-diff-review.md#decision-ledger).
4. **Nothing labels the ratchet.** `CircuitBreakerState` in `tools/tillr-drain/internal/runhistory/repeated_ending.go` counts failed attempts, total attempts, ping-pong cycles, design churn and tokens against the owner's ceilings (`DefaultCircuitBreakerMaxFailedAttempts = 4`, `DefaultCircuitBreakerMaxTokens` 15,000,000), and `TrippedBy` names which ceiling. The `retry-circuit-breaker` hold in `tools/tillr-drain/holdrules/holdrules.go` tells the whale to "inspect the failed attempts and amend the item or authorize an explicit retry". No field says whether the judge's findings were new. A ratchet and a worker failing the same defect trip the breaker with the same text.
5. **Partial landing does not cover the ratchet.** [`D-JL42`](../reference/tillr-judge-and-lifecycle.md#23-accepting-part-of-a-candidate-accept-partial-d-jl42) (designed, not built) accepts `accept-partial` only on a filed request on the build seat, only when every finding on a `not-done` criterion is a `gap`, and only when the top-level diff `findings` list is empty (refusal `accept-partial-diff-finding`). A candidate whose criteria are all met but which carries one new minor `bug` finding from a re-review is refused by partial landing and returns to the worker.

---

## 2. Is partial landing most or all of the solution? No: it is one of three parts (`D-JR4`)

*Designer's decision ([`D-JR4`](#D-JR4)); the owner may overturn it.*

Partial landing answers "the work is verified but unfinished". The ratchet is a different case: the work is finished as asked, and the judge keeps finding something else. Three reasons partial landing alone does not end it:

- **It refuses the ratchet's usual shape.** A late minor finding is mostly a top-level diff finding (`bug`, `unrelated`, `message-mismatch`), which `D-JL42` refuses outright ([Section 1](#1-diagnosis) item 5).
- **It does not bound the judge.** Without [`D-JR1`](#D-JR1), a re-review can mark a met criterion `not-done` for a new reason each round. Partial landing would then land and move the criterion to a follow-up, where a fresh first review starts the ratchet again.
- **It gives the breaker nothing to read.** A ratchet that ends without a partial landing still trips the breaker as if the worker were broken.

So the solution is: bound what a re-review blocks on ([`D-JR1`](#D-JR1)), label each refusal ([`D-JR2`](#D-JR2)), let the breaker and whale read the label ([`D-JR3`](#D-JR3)), and decide what happens to findings that no longer block ([`OQ-DR4`](./tillr-diff-review.md#OQ-DR4)). Partial landing stays as designed and composes with them: a re-review that leaves only a criterion gap can still end `accept-partial`.

---

## 3. A re-review blocks only on what it can tie to the earlier review, the fix delta, or a stated rule (`D-JR1`)

*Designer's decision ([`D-JR1`](#D-JR1)); the owner may overturn it.*

**The first review is unchanged.** It reads everything and may object to anything its brief allows.

**A re-review still reads everything.** The owner's ruling [`D-DR1`](./tillr-diff-review.md#D-DR1) requires the reviewer to "consider everything while looking at the diff", and [`D-DR11`](./tillr-diff-review.md#D-DR11) requires every changed path to be read. Neither changes. What changes is which findings block.

**What still blocks on a re-review.** A finding or not-met criterion blocks when the intake can confirm at least one of these from the files, without asking the reviewer how serious it is:

| Ground | What the intake checks |
| :--- | :--- |
| A prior finding is not fixed | The re-review's `earlier_finding_fates` names it `not-fixed`. Every prior finding must have an entry, or the file is refused back to the reviewer as incomplete. |
| A regression | The finding's path and line fall inside the fix delta. Any category counts. |
| A safety category | The category is `secret` or `removed-check`, wherever it sits. |
| A stated rule | The finding or verdict cites an item criterion id, or a decision anchor in a tracked document (a `D-*`, `R-*` or answered `OQ-*` id) that exists on the candidate's tree. The intake checks the anchor exists; it does not judge the argument. |

**What no longer blocks.** Any other new finding on a re-review: outside the fix delta, not a safety category, and citing no criterion or recorded decision. That covers the speculative edge case and the line the earlier review read and did not flag. The intake records it on the verdict as non-blocking, under the same category, path and line, with the ground it failed. It is shown on the item's page. What else happens to it is [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4).

**A met criterion turned not-met.** When a re-review marks `not-done` a criterion the previous review marked `done`, its evidence must cite a path in the fix delta or a recorded decision. Otherwise the intake refuses the verdict file back to the reviewer's own session, naming the reason, as it does any invalid verdict file ([diff review, Section 5.3](./tillr-diff-review.md#53-cannot-judge)). The reviewer may then mark the criterion met and record its concern as a finding, which the table above classifies. The intake never changes a verdict itself.

**Why the intake classifies and not the reviewer.** A reviewer asked to rate its own findings as minor or blocking would rate them as the model happens to; the request's observed problem is exactly a judge that cannot be held to a bar by asking. Every ground above is checked against the diff, the prior verdict and the tree.

**What the brief says.** The re-review brief adds, after the existing step 4 ("read any earlier review and the author's answer"): state the fate of every prior finding; the change since the last review is in `fix.diff`; a new point outside that change blocks only if it cites a criterion or a recorded decision, or is a secret or removed check; anything else is recorded and does not block. The first-review brief is unchanged.

**Out of scope.** The same rule for a standalone judge (`tillr item judge`) and for compliance checks. Neither is part of the retry loop the request describes.

---

## 4. Every judge refusal carries a convergence label (`D-JR2`)

*Designer's decision ([`D-JR2`](#D-JR2)); the owner may overturn it.*

When a judge run refuses, the drain records one label on the refusal, computed from the files alone:

| Label | When |
| :--- | :--- |
| `first-review` | No earlier refusal of the same judge kind in the item generation. |
| `unaddressed-prior-finding` | Any prior finding has the fate `not-fixed`, or the refusal's evidence key equals an earlier one's (`LandingKey` or the evaluator's repeat condition). |
| `new-findings-after-fix` | Every prior finding has the fate `fixed`, and the refusal blocks on at least one new finding or criterion. |

`unaddressed-prior-finding` wins when both could apply. The landing review gains the `earlier_finding_fates` field the evaluator already has, with the same decoder (`EarlierFindingFates.UnmarshalJSON`), so both judge kinds are labelled the same way.

**What each label already moves.** The routes that exist keep their triggers: Signal A still sends a `not-fixed` criterion to the design seat, and an identical evidence key still stops for the owner under [`OQ-DR2`](./tillr-diff-review.md#decision-ledger). The label adds no new route of its own. It is shown in `tillr-drain why` beside the refusal and carried into the breaker.

---

## 5. The breaker and the whale read the label; the owner's ceilings stay (`D-JR3`)

*Designer's decision ([`D-JR3`](#D-JR3)); the owner may overturn it.*

**The ceilings are the owner's and do not move.** The owner ruled on 2026-12-07 for "a per-item circuit breaker of 4 failed attempts or 15M cumulative tokens escalating to whale" ([`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)), and the standing operating ruling says "Never let any item spin past roughly three attempts without intervention: stop, diagnose the root cause, then fix the blocker or finish and land cleanly" ([operating rulings, Section 1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down)). Every judge refusal still counts as a failed attempt, whatever its label. Not counting `new-findings-after-fix` refusals would change what the owner ruled.

**What changes is what the hold says.** Each `CircuitBreakerAttempt` carries its refusal's label. When the breaker trips and the generation's last two or more judge refusals are all `new-findings-after-fix`, `TrippedBy` gains `judge-ratchet`, the hold reason says so ("the worker fixed every prior finding in the last N reviews; each review raised new findings"), and the whale's mover text in `holdrules.go` names the two acts that fit a ratchet instead of a broken worker: narrow or amend the criteria the new findings attach to, or retry under the bounded re-review. When any of those refusals is `unaddressed-prior-finding`, the hold reads as today. This is the diagnosis the three-attempt ruling asks the whale for, made by the drain before the whale looks.

**Relation to the no-count rule.** Rule R1 of [the graph design](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules) and the owner's [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) say no count routes a worker's endings; the later owner rulings [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) and Section 1.8 put a counted breaker in front of the whale. This design adds no count, ceiling or budget, so it does not deepen that tension, and it does not reopen it: the later-dated owner rulings already govern the breaker.

---

## 6. Open question: whether a candidate may land with a non-blocking finding open

The one owner question this design raises lives in the landing-review design, which owns the pass condition it would amend: [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4). It asks whether, when a re-review's only findings are ones [`D-JR1`](#D-JR1) classifies as non-blocking, the candidate may land with those findings filed as one follow-up request. Its three options are, in short: A, land and file every non-blocking finding as a follow-up; B, as A but a `bug` finding still blocks; C, do not land with an open finding and only label the refusal. The designer leans to A.

It is the owner's call because two owner rulings stand in the way of landing with an open finding: [`D-DR1`](./tillr-diff-review.md#D-DR1), whose pass needs "no finding", and [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10), which returns "every unanswered finding" to the worker. Partial landing ([`D-JL42`](../reference/tillr-judge-and-lifecycle.md#D-JL42)) was ruled for unfinished criteria, not for open findings.

---

## 7. Build items and what done looks like

Each item is stated for the plan seat; none is built here.

- **`jr1` (label, [`D-JR2`](#D-JR2)):** add `earlier_finding_fates` to `LandingVerdict` with the existing decoder; require a fate for every prior finding on a re-review of either kind; compute and record the label on each judge refusal; show it in `tillr-drain why`. Tests: one fixture per label, including precedence.
- **`jr2` (breaker and whale, [`D-JR3`](#D-JR3)):** carry the label on `CircuitBreakerAttempt`; add `judge-ratchet` to `TrippedBy` and the reason text; change the `retry-circuit-breaker` mover text. Ceilings unchanged. Test: a generation of four fixed-then-new refusals trips with `judge-ratchet`; one with a `not-fixed` fate trips without it.
- **`jr3` (bounded re-review, [`D-JR1`](#D-JR1)):** write `fix.diff` for every re-review; add the re-review brief text; classify findings at intake by the four grounds; refuse a met-to-not-met criterion without fix-delta or decision evidence. Built with the disposition [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4) picks.
- **`m1` (measurement):** after `jr1` ships, report the share of judge refusals per label and attempts per landed judged item over a stated window, so the request's 66–75% and 8–13 figures can be checked against this tree's own records.

**Done looks like:** a judged item whose worker fixes every finding lands in a bounded number of reviews, with late non-blocking findings visible on its page (and filed, under Option A or B of [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4)); a breaker hold on a ratchet says so in `tillr-drain why`; and a worker repeating the same defect still goes to the design seat or the owner as today.

**Amendments owed when this is accepted:** [diff review, Section 5.4](./tillr-diff-review.md#54-when-the-reviewer-and-the-worker-disagree) (the weak point is answered here) and Section 6 (the re-review brief); [the lifecycle reference, Section 4.4](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10) ending 1b, under Option A or B of [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4); and [the quota-burn controls, Section 6](./drain-quota-burn-and-scope-controls.md#6-control-4-per-item-retry-circuit-breaker-and-dialect-aware-liveness) (the `judge-ratchet` label).

---

## Decision Ledger

Every `D-JR*` row is the designer's decision, from an operator-filed request, and the owner may overturn it. No row here is an owner ruling.

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-JR1"></a>`D-JR1` | **Designer's decision; the owner may overturn it.** The first review is unchanged. A re-review reads everything, but blocks only on a `not-fixed` prior finding, a finding inside the fix delta, a `secret` or `removed-check` finding, or a finding that cites an item criterion or an existing recorded decision anchor. The intake classifies; the reviewer does not rate its own findings. A met-to-not-met criterion without fix-delta or decision evidence is refused back to the reviewer. **Rejected:** asking the reviewer to mark findings minor or blocking; limiting what a re-review reads, which `D-DR1` forbids; bounding the first review. | 2026-12-19, designer | Ties every blocking re-review finding to something checkable, which is what stops a ratchet. |
| <a id="D-JR2"></a>`D-JR2` | **Designer's decision; the owner may overturn it.** Each judge refusal is labelled `first-review`, `unaddressed-prior-finding` or `new-findings-after-fix`, from `earlier_finding_fates` and the evidence key, with `unaddressed-prior-finding` taking precedence. The landing review gains `earlier_finding_fates`. **Rejected:** a label from the reviewer's own words; a new route keyed on the label. | 2026-12-19, designer | The request asks to tell a ratcheting judge from a spinning worker; the fates already say which. |
| <a id="D-JR3"></a>`D-JR3` | **Designer's decision; the owner may overturn it.** The breaker carries each attempt's label and names `judge-ratchet` when its latest two or more judge refusals are all `new-findings-after-fix`; the whale's hold text changes accordingly. Every refusal still counts against the owner's [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) ceilings. **Rejected:** not counting ratchet refusals, which would change that ruling; a separate ceiling for ratchets. | 2026-12-19, designer | Gives the whale the diagnosis Section 1.8 asks for without moving an owner ceiling. |
| <a id="D-JR4"></a>`D-JR4` | **Designer's decision; the owner may overturn it.** Partial landing (`D-JL42`) is one of three parts of the fix, not the whole of it, and stays as designed. **Rejected:** widening `accept-partial` to accept diff findings, which would bypass `D-JR1`'s grounds and the [`OQ-DR4`](./tillr-diff-review.md#OQ-DR4) ruling. | 2026-12-19, designer | Partial landing covers unfinished criteria; the ratchet is new findings on finished work. |
