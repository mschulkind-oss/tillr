---
title: "Diagnosing a Repeated Failure in Tillr"
status: accepted
stage: DECIDED
updated: 2026-12-22
tags:
  - tillr
  - drain
  - diagnosis
  - failure
  - design
summary: "Partly built failure-diagnosis contract: failure fingerprints, inputs_hash, ticket-backed admission, fleet suspension, legacy-hold migration, and Tier 1 probes are shipped; production T1–T4 wiring, Tier 2 diagnosis, ticket completion, and undiagnosed surfaces remain."
next: "Complete Task fd4 in the companion plan: wire the T1–T4 actions, add one Tier 2 diagnosis per fingerprint, and implement ticket clearing and the undiagnosed surface."
depends-on:
  - ../reference/tillr-judge-and-lifecycle.md
  - landing-principles.md
  - escalation-ladder.md
---

# Diagnosing a Repeated Failure in Tillr

**Status:** accepted and **partly built** as reconciled on 2026-12-22. Failure fingerprinting, `inputs_hash`, additive observation/ticket storage, ticket-referenced admission, fleet suspension, legacy timestamp migration, and Tier 1 pre-admission probes landed in `1bcd600b`, `b8aabc9f`, and `142a1819` (with later probe and cache corrections). The T1–T4 classifier is implemented as a tested helper but is not yet a production planner input: `rg -n 'diagnosis\.Classify|diagnosisClassify|ActionDiagnose' tools/tillr-drain -g '*.go'` finds only the helper and tests. One-design-run Tier 2 diagnosis, immediate Tier 3 escalation, automatic ticket completion, and the `"undiagnosed"` surface remain [`fd4`](./tillr-failure-diagnosis-plan.md#task-fd4-tier-2-design-seat-diagnosis-tier-3-escalation-ticket-clearing-undiagnosed-surface-and-end-to-end-tests).

**Reads with:** [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [The item judge and lifecycle reference](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10), [The escalation ladder](./escalation-ladder.md), and [Convergence](./tillr-convergence.md).

---

## 1. Scope and Terms

[Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) rules that
nothing re-runs until a named change has happened, or a clearing condition stated by the failure
itself has been verified. Its *Enforced by* paragraph is the statement of record for what the drain
does. The worker-run path is built as [Section 4.4 of the judge and lifecycle reference](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10):
a refusal goes back to the worker with its evidence, and only an identical repeat goes to the
design seat. This document owns the failure-specific mechanism around that worker path. The fingerprint and
input observations, ticket store, fleet suspension and Tier 1 probes are built; production action
selection from T1–T4, Tier 2 diagnosis, ticket completion and the `"undiagnosed"` surface are not.
[Roadmap entry 16](../roadmap.md) retains the remaining work.

Two terms are coined here. The **fingerprint** is a hash over the failing stage and the
normalized error lines, with timestamps, run ids, ports and paths containing uuids stripped, so
two runs whose errors differ only in when they happened share one. The **inputs hash** is a hash
over the lane model string, the provider, the names (never values) of relevant environment keys,
the item's brief revision, the base tip and the gate's identity.

---

## 2. The Four Tests

<a id="the-four-tests"></a>

On every failed run the drain records the failing stage, the child's final error lines quoted
from its log, the exit code, the duration, whether a candidate was produced, the inputs hash and
the fingerprint. Then, in order:

| # | Test | Question | If yes |
| :--- | :--- | :--- | :--- |
| T1 | Literal cause | Does the quoted error name a precondition of running at all (model resolution, authentication, a missing binary, a permission, a full disk)? | Machinery fault: diagnosis. The item is charged nothing |
| T2 | Repetition | Has this fingerprint occurred on this item with no change to the inputs hash since? | Deterministic by observation: diagnosis |
| T3 | Fleet recurrence | Has this fingerprint occurred on three or more distinct items in the current drain run? | Common cause: one fleet diagnosis, and admission of further lanes under the same inputs hash is suspended until the ticket clears |
| T4 | Verdict | Did the lane produce work that a gate or judge assessed and refused? | A verdict about the work: the existing path for a judged refusal |

- **T1 is a table of quoted strings, not an inference.** A row is added only by quoting a real
  child log and naming the component that emitted it.
- **T2 and T3 make determinism a measurement.** No classifier labels a failure transient or
  deterministic in advance.
- **A first failure that passes no test is unknown, and is not re-run as a test.** It goes back to
  its own session with its evidence, as [Section 4.4 of the judge and lifecycle reference](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10) states. On the worker-run path a changed inputs
  hash on its own re-runs nothing.
- **Classification is not yet enforcement.** `Classify` implements this order and its contract is
  unit-tested, but production failure recording currently does not call it and stores the observation
  tier as empty. [`fd4`](./tillr-failure-diagnosis-plan.md#task-fd4-tier-2-design-seat-diagnosis-tier-3-escalation-ticket-clearing-undiagnosed-surface-and-end-to-end-tests)
  must wire the returned action into planner routing, not merely call the helper.

---

## 3. Admission After a Failure

<a id="admission-after-a-failure"></a>

An item whose last run failed is admissible only if one of these holds:

- a named change has happened since that failure, in a field its diagnosis ticket named as the
  clearing condition;
- the failure itself stated a clearing condition the loop can check (a `Retry-After` value, a
  quota reset time the provider quoted, a lock held by a named live holder), and the check found
  it clear. The wait lasts as long as the source stated. A stated duration with nothing to check
  is treated as unstated. If the same fingerprint returns after a verified-clear condition, the
  failure is diagnosed and not waited out again. The quota skip is this rule, and it is built.

Every other failed item is held, visibly, blocked by its fingerprint's ticket. The stored condition
of a hold is a ticket reference, never a timestamp. An item found held by a stored timestamp is
converted once: its last failed run is fingerprinted from the stored log and it is set blocked by
that fingerprint's ticket.

This rules out a clock-based cooldown, but it does not erase an explicit later spend ruling. The
owner's [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) is a separate per-item circuit
breaker at four failed attempts or 15M cumulative tokens, routing to the whale. It is an intervention
ceiling, not readmission on elapsed time; it does not make an otherwise identical failure ready to
run. The diagnosis admission rule still requires a named change or a verified clearing condition.

---

## 4. Diagnosis

Diagnosis produces a cause, not a fix, in three tiers, cheapest first:

1. **The drain's own probes, no agent.** Before a lane is admitted under an inputs hash the drain
   has not seen succeed, and whenever T3 trips, the drain checks once per inputs hash that the lane
   model string resolves, that the provider credential is present in the child's environment, and
   that the tools a lane calls exist. A failed probe is a complete diagnosis.
2. **One diagnosis run per fingerprint,** never per item, on the design seat, with its cost
   reported per failure. It may reproduce the failure and may not land a fix. It never runs under
   the inputs hash it is diagnosing.
3. **[The escalation ladder](./escalation-ladder.md),** when the run cannot conclude or the remedy
   is a policy decision. A diagnosis that fails with the fingerprint it was sent to diagnose
   escalates at once; there is no second diagnosis run. It follows the ladder's current terminal
   routing: machinery goes to the whale or drain, while a genuine owner question is authored by
   design and waits on `question-open`; this design never creates a direct owner hold.

A diagnosis is complete when the fingerprint's ticket records the cause in one claim, the quoted
evidence, which inputs-hash fields the cause implicates, a checkable clearing condition ("wait a
while" is not one), and the item, configuration change or owner decision that would produce it.
When the clearing condition verifies, the ticket closes and every item blocked by it becomes
admissible. If no tier can run, the ticket stays open and the drain's output names the
fingerprint, the items held and "undiagnosed".

**Measured basis.** Under a stored 30-minute hold, 55 items were held behind one lane model string
that could not resolve; 383 of 1,083 child logs carried the same error line, and a re-admitted
item died 8 seconds after launch.

---

## 5. Built reconciliation (2026-12-22)

The companion plan's first three slices are present on `HEAD`; `fd4` is the only remaining slice.

| Slice | Reconciled state |
| :--- | :--- |
| `fd1` | Fingerprint normalization, `inputs_hash`, `failure_observations` / `diagnosis_tickets`, the T1–T4 helper and targeted unit coverage landed in `1bcd600b`. Production routing is deliberately not counted here: the planner does not yet consume `Classify` results. |
| `fd2` | Ticket-referenced holds, T3-derived fleet suspension, checkable clearing conditions, legacy timestamp migration, hold contracts and waiting views landed in `b8aabc9f`. |
| `fd3` | Per-`inputs_hash` and T3 agentless probes, including complete probe-failure tickets, landed in `142a1819`; the placeholder-policy test was corrected in `c73032d2`. |
| `fd4` | **Remaining.** Wire T1–T4 actions, dispatch at most one Tier 2 design diagnosis per fingerprint, route diagnosis failures immediately through Tier 3, close verified tickets, and expose `"undiagnosed"` held work. |

The 2026-12-19 escalation ruling and [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) are reconciled in Sections 3 and 4. They do
not reopen the core diagnosis model; they constrain where escalation waits and preserve the
explicit spend circuit breaker as an owner-set exception to the no-retry-budget rule.

## Decision Ledger

All decisions below are the designer's (which the owner may overturn); they build on [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) (no automatic retry as a test; a worker run's failure is never counted).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-FD1"></a>`D-FD1` | **Designer's decision (the owner may overturn this), reconciled 2026-12-22.** Time-based retry, cooldown and expiring-bench readmission are one mechanism and are removed. A durable hold is kept; its clock is not. The owner's explicit [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) spend circuit breaker (four failed attempts or 15M cumulative tokens) is a later, narrow exception: it stops churn and routes intervention to the whale, but does not authorize readmission on elapsed time. **Rejected:** a cooldown kept "only for transient failures", because nothing can know in advance that a failure is transient. | 2026-11-17; reconciled 2026-12-22 | [Section 3](#3-admission-after-a-failure) | Partly; `fd2`, with [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) shipped separately |
| <a id="D-FD2"></a>`D-FD2` | **Designer's decision (the owner may overturn this).** Determinism is established by observation (T1 to T3), never classified in advance. | 2026-11-17, designer | [Section 2](#2-the-four-tests) | Partly; helper and tests shipped, planner routing remains `fd4` |
| <a id="D-FD3"></a>`D-FD3` | **Designer's decision (the owner may overturn this), reconciled 2026-12-22.** The loop dispatches the diagnosis itself, on the design seat; a wait exists only where the loop can check that the condition has cleared; destinations are existing machinery (the deduplicated ticket of [principle 9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work) keyed by fingerprint, and the current [escalation ladder](./escalation-ladder.md)), with no new ticket kind, failure vocabulary or direct owner hold. | 2026-11-17; reconciled 2026-12-22 | [Section 4](#4-diagnosis) | Tier 1 built; Tier 2/3 remain `fd4` |
