---
title: "Diagnosing a Repeated Failure in Tillr"
status: accepted
stage: DECIDED
updated: 2026-12-03
tags:
  - tillr
  - drain
  - diagnosis
  - failure
  - design
summary: "How tillr fingerprints failed runs, detects deterministic and fleet-wide failures by observation, runs pre-admission probes and one design-seat diagnosis per fingerprint, and holds blocked items on a diagnosis ticket until a named clearing condition verifies."
next: "Sequenced after landing velocity on docs/tillr/roadmap.md (reads rolling-tier gate results)."
depends-on:
  - ../reference/tillr-judge-and-lifecycle.md
  - landing-principles.md
  - escalation-ladder.md
---

# Diagnosing a Repeated Failure in Tillr

**Status:** accepted, not built (`rg -n 'inputs_hash|InputsHash|inputsHash|fleetTrip|FleetTrip' tools -g '*.go'` returns nothing). Extracted from `tillr-judge-and-lifecycle.md` (Section 4.24) when the built judge and lifecycle rules graduated to [`docs/reference/tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md). Sequenced by [roadmap entry 16](../tillr/roadmap.md) after landing velocity, because it reads that tier's results.

**Reads with:** [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [The item judge and lifecycle reference](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10), [The escalation ladder](./escalation-ladder.md), and [Convergence](./tillr-convergence.md).

---

## 1. Scope and Terms

[Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) rules that
nothing re-runs until a named change has happened, or a clearing condition stated by the failure
itself has been verified. Its *Enforced by* paragraph is the statement of record for what the drain
does. The worker-run path is built as [Section 4.4 of the judge and lifecycle reference](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10):
a refusal goes back to the worker with its evidence, and only an identical repeat goes to the
design seat. This document holds the rest of the mechanism, none of which is built
(`rg -n 'inputs_hash|InputsHash|inputsHash|fleetTrip|FleetTrip' tools -g '*.go'` returns
nothing): the fingerprint store, the fleet trip, the drain's own probes and the diagnosis
ticket. [Roadmap entry 16](../tillr/roadmap.md) sequences it.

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
   escalates at once; there is no second diagnosis run.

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

## Decision Ledger

All decisions below are the designer's (which the owner may overturn); they build on [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) (no automatic retry as a test; a worker run's failure is never counted).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-FD1"></a>`D-FD1` | **Designer's decision (the owner may overturn this).** Retry, retry budget, cooldown and expiring bench are one mechanism and are all removed. A durable hold is kept; its clock is not. **Rejected:** a cooldown kept "only for transient failures", because nothing can know in advance that a failure is transient. | 2026-11-17, designer | [Section 3](#3-admission-after-a-failure) | No |
| <a id="D-FD2"></a>`D-FD2` | **Designer's decision (the owner may overturn this).** Determinism is established by observation (T1 to T3), never classified in advance. | 2026-11-17, designer | [Section 2](#2-the-four-tests) | No |
| <a id="D-FD3"></a>`D-FD3` | **Designer's decision (the owner may overturn this).** The loop dispatches the diagnosis itself, on the design seat; a wait exists only where the loop can check that the condition has cleared; destinations are existing machinery (the deduplicated ticket of [principle 9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work) keyed by fingerprint, and the ladder of [principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)), with no new ticket kind, failure vocabulary or escalation path. | 2026-11-17, designer | [Section 4](#4-diagnosis) | No |
