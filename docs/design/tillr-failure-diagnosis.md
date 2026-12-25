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

**Reads with:** [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [The item judge and lifecycle reference](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10), [The escalation ladder](./escalation-ladder.md), and [Convergence](../reference/tillr-convergence.md).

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

### 4.1 Tier 2 Dispatch, Attachment, Worktree, and `inputs_hash` Isolation (`D-FD4`)

*Designer's decision (the owner may overturn this).* The ordinary item planner
(`planner.RecordPassDecision` writing `storelog.DispatchRow` in
[`tools/tillr-drain/internal/planner/dispatches.go`](../../tools/tillr-drain/internal/planner/dispatches.go))
is item-keyed and is **not** used to dispatch a Tier 2 diagnosis run. Instead, Tier 2 follows the
drain's existing ad-hoc non-item system-run pattern (`dispatchAlertTriage` in
[`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) and
`compactionScoutRunner.RunScout` in
[`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)):

- **Attachment and durable once-per-fingerprint claim.** A Tier 2 run is attached solely to the
  `diagnosis_tickets` row keyed by `fingerprint` (never to a blocked item and never via a synthetic
  roadmap item). Before launch, an atomic SQLite transaction claims the ticket with
  `UPDATE diagnosis_tickets SET diagnosis_run_id = ?, updated_at = ? WHERE fingerprint = ? AND status = 'open' AND diagnosis_run_id = ''`
  and proceeds only when `RowsAffected == 1`, emitting `drain.diagnosis-ticket-updated`
  (`object_type = "drain"`, `object_id = fingerprint`). A ticket qualifies for Tier 2 claim when
  `status = 'open'`, `diagnosis_run_id = ''`, `cause = ''`, and the failure crossed a diagnosis
  trigger recorded by `diagnosis.Classify`: a T1 literal cause, T2 repetition under unchanged
  `inputs_hash`, a repeat after a verified-clear wait (`Admission.Diagnose == true`), or T3 fleet
  recurrence (`>= 3` distinct items in the current drain session after the Tier 1 re-probe passed
  without producing a probe ticket). A first unknown failure returns to its worker session per
  [`D-JL10`](../reference/tillr-judge-and-lifecycle.md#D-JL10) and is never claimed for Tier 2.
- **Run identity and `run.Request`.** The run id is `diag-<fp12>-<unixMillis>` (where `<fp12>` is
  the first 12 hex characters of `fingerprint`, or the full fingerprint if shorter). The request is
  built via `Policy.Request("", slot, runID, backendName)` with empty `ItemID` (`""`, which
  [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) stores as SQL `NULL` in
  `runs.item_id`), `Seat = item.SeatDesign`, `Access = run.AccessReadOnly`, `WorkingDir = "work"`,
  and `ReadOnlyGroup = ""`. Capacity and drained-state accounting reuse
  `(*Loop).tryAcquireAdHocCapSlot` / `(*Loop).releaseAdHocCapSlot` (`l.scale.extraRuns`,
  `seat = item.SeatDesign`, `pool = "diagnosis"`) and `l.triageWG` (`l.signalTriageWake` on
  completion), adding zero fields and zero mutexes to `struct Loop`.
- **Slot, working directory, and non-landing boundary.** The run executes in an ad-hoc slot
  `<lane-root>/diag-<fp12>/` (`LaneID = "diag-<fp12>"`) outside the ordinary item pool, never
  touching any blocked item's worktree or the main checkout. Staging creates
  `<lane-root>/diag-<fp12>/work`, `run.DurableDir(laneDir, runID)`, and
  `<lane-root>/diag-<fp12>/brief.md` naming the read-only repository root, the fingerprint, the
  failing `inputs_hash`, the triggering stage and quoted error lines, the durable log paths of the
  failed run(s), the list of held item ids, and the JSON output path. The run launches via
  `l.cfg.Steps.Run(ctx, req)` and settles directly in the diagnosis completion handler — never
  entering `examineWorkerEnd`, gate verification, or `tillr-land` — so it may inspect logs and run
  reproduction commands in its scratch `work` directory and cannot land a fix.
- **Avoiding the diagnosed `inputs_hash`.** The dispatcher walks `Policy.SeatList(item.SeatDesign)`
  in order, skipping infrastructure-closed and quota-shut backends. For each candidate backend it
  computes `diagnosis.ComputeInputsHash` using the same `(Model, Provider, EnvKeys, BaseTip, GateIdentity)`
  derivation as `laneDiagnosisInputs` in
  [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)
  and selects the first open backend whose hash differs from `ticket.InputsHash` (and from
  `ticket.SuspendedInputsHash` when non-empty). If no open `design`-seat backend yields a different
  `inputs_hash` (including when the `design` seat is unmapped or all its backends are closed), no
  Tier 2 run is claimed; the ticket stays `open` with `cause = ''` and surfaces as `"undiagnosed"`.

### 4.2 Tier 2 Output Contract and Validation (`D-FD5`)

*Designer's decision (the owner may overturn this).* The brief instructs the Tier 2 design-seat
run to write a strict JSON object to `filepath.Join(run.DurableDir(laneDir, runID), "diagnosis.json")`
(or, if it writes no file, to emit a single fenced `json` block in its final report). Settlement
reads `diagnosis.json` from `run.DurableDir(laneDir, runID)` first; when that file is absent, it
extracts the final fenced `json` block from `l.readRunReport(rec)` (unwrapped like `scoutReportBody`
in [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)).

The JSON payload has one schema mapped directly onto `diagnosis_tickets`:

```json
{
  "outcome": "diagnosed",
  "cause": "one-claim root cause statement",
  "quoted_evidence": "verbatim error lines from the failing log or reproduction",
  "implicated_inputs": ["model"],
  "clearing_condition": "field:model@bad-model-id",
  "remedy": "the item, configuration change, or owner decision that clears the condition",
  "escalation_reason": ""
}
```

`outcome` is `"diagnosed"` or `"escalate"`. Settlement validates the decoded payload mechanically
in `tools/tillr-drain/internal/diagnosis/`:

1. **Repeat-fingerprint check first.** If the diagnosis run itself failed (non-zero exit, runner
   error, or timeout) and `diagnosis.Fingerprint` over its failing stage and stderr/error lines
   equals the ticket's `fingerprint`, Tier 3 escalates immediately with no second diagnosis run.
2. **Explicit escalation (`outcome == "escalate"`).** Escalates immediately via Tier 3 using
   `escalation_reason` (defaulting to a descriptive fallback if empty).
3. **Completed diagnosis (`outcome == "diagnosed"`).** All five ticket fields must be valid:
   - `cause`: non-empty single claim (trimmed, single line).
   - `quoted_evidence`: non-empty verbatim quote.
   - `implicated_inputs`: non-empty string array naming `inputs_hash` or `RunFields` keys (`model`,
     `provider`, `env_keys`, `brief_rev`, `base_tip`, `gate_identity`, `item_block`,
     `workflow_definition`, `allowed_paths`, `backend_policy`, `tillr_build`, or `env_key_*` /
     `tool_*`).
   - `clearing_condition`: must parse via `diagnosis.ParseCondition` to a checkable kind
     (`ConditionFieldPair`, `ConditionRetryAfter`, `ConditionQuotaReset`, or `ConditionLockHolder`).
     Any uncheckable prose (such as `"wait a while"`) or bare duration (`"duration:10m"`) parses as
     `ConditionUnstated` and is **refused**.
   - `remedy`: non-empty description of the item, configuration change, or owner decision that
     produces the clearing condition.
4. **Fail-closed on invalid or failed runs.** A non-zero exit, timeout, missing/malformed JSON, or
   rejected field validation never writes a partial diagnosis and never claims a second Tier 2 run;
   it escalates immediately via Tier 3.

### 4.3 Per-Failure Cost Accounting (`D-FD6`)

*Designer's decision (the owner may overturn this).* Because Tier 2 sets `req.ItemID = ""`,
`tillr-run` writes `runs.item_id = NULL`, so blocked items' `ItemSpend`
([`tools/tillr-drain/internal/runhistory/item_spend.go`](../../tools/tillr-drain/internal/runhistory/item_spend.go))
is never charged for a diagnosis run (honoring [Landing principle 5](./landing-principles.md#5-only-verdicts-charge)
and [`D-FD3`](#D-FD3)).

To report cost per failure directly on the ticket:

- `DiagnosisDDL` in [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go)
  adds two nullable columns to `diagnosis_tickets`: `diagnosis_tokens INTEGER` and
  `diagnosis_cost_usd REAL` (with an idempotent additive `ALTER TABLE diagnosis_tickets ADD COLUMN`
  migration helper for existing SQLite stores created before those columns existed).
- On Tier 2 settlement (whether diagnosed or escalated), the drain records `rec.Usage.Tokens` and
  `rec.Usage.CostUSD` onto the ticket row, falling back to `reclaimedusage.ForRun`
  ([`tools/tillr-drain/internal/reclaimedusage/reclaimed_usage.go`](../../tools/tillr-drain/internal/reclaimedusage/reclaimed_usage.go))
  or the `runs` row for `diagnosis_run_id` when `rec.Usage == nil`. Unmeasured values remain SQL
  `NULL` (never silently `0`).
- `drain.diagnosis-ticket-updated` carries `diagnosis_run_id`, `diagnosis_tokens`, and
  `diagnosis_cost_usd` (omitted when nil), and drain logs plus `tillr-drain why` surface per-failure
  cost alongside the ticket's `fingerprint`. HTTP responses from `tools/tillr-view` preserve the
  existing `withoutPrices` filter ([`tools/tillr-view/priceless.go`](../../tools/tillr-view/priceless.go)).

### 4.4 Tier 3 Escalation, Ticket Lifecycle, Durable Clearing, and `"undiagnosed"` Surface (`D-FD7`)

*Designer's decision (the owner may overturn this).*

- **Ticket statuses and holding invariant.** `tools/tillr-drain/internal/diagnosis/` defines three
  statuses: `TicketStatusOpen = "open"`, `TicketStatusEscalated = "escalated"`, and
  `TicketStatusClosed = "closed"`. Both `"open"` and `"escalated"` are **holding states** in
  `Admit`, `SuspendedBy`, and `Load`, so escalating a ticket never silently admits blocked items or
  lifts a T3 `inputs_hash` suspension. Only `"open"` with `diagnosis_run_id == ""` is eligible for
  Tier 2 claim, structurally preventing a second diagnosis run.
- **Tier 3 handoff to the existing escalation ladder.** When Tier 3 triggers (diagnosis cannot
  conclude, fails validation, requires a policy decision, or fails with the diagnosed fingerprint),
  settlement never writes partial `cause`, `quoted_evidence`, `implicated_inputs`, or unvalidated
  `clearing_condition` onto `diagnosis_tickets` (honoring [Section 4.2](#42-tier-2-output-contract-and-validation-d-fd5)
  step 4). Instead, it updates `diagnosis_tickets` to `status = 'escalated'` (retaining
  `diagnosis_run_id`, recording per-failure cost per [`D-FD6`](#D-FD6), storing the escalation
  reason in `remedy`, and leaving `cause`, `quoted_evidence`, `implicated_inputs`, and any
  pre-existing validated `clearing_condition` untouched), computes the ladder rung via
  `escalation.RouteEscalation`
  ([`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go)
  — routing machinery faults to the whale and genuine owner policy questions through committed
  `question-open`, never emitting a direct `conflict-owner` or `obstacle-owner` hold), and records
  **one** deduplicated `item.Conflict` via `item.RecordConflict`
  ([`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go)) keyed by
  `conflict_id = "conflict-diagnosis-" + fingerprint` on the first affected item (quoting the
  fingerprint, all held item ids, `diagnosis_run_id`, and the escalation reason plus any run
  diagnostics — never one conflict per blocked item). When no affected item row exists in the store,
  settlement emits `drain.diagnosis-ticket-updated` with `status = "escalated"` and the ladder
  `mover` so the escalation remains visible without inventing a synthetic item or new escalation
  path.
- **Durable ticket closing and T3 suspension lifting.** `diagnosis.CloseTicketTx` transitions a
  holding ticket (`open` or `escalated`) to `status = 'closed'`, clears `suspended_inputs_hash = ''`,
  sets `closed_at = now.Unix()` and `updated_at = now.Unix()`, and appends
  `drain.diagnosis-ticket-closed`. Before `diagnosis.Load` and planning in each pass (and before
  the idle early-return when holding tickets carry time-based `retry-after` / `quota-reset`
  conditions), `diagnosis.ReconcileClearedTicketsTx` evaluates `ConditionClear` for every holding
  ticket (`status IN ('open', 'escalated')`) against live `Facts` whose `Fields` map merges
  `RunFields(...)` with the current `inputs_hash` and probe fields (`model`, `provider`, `env_keys`,
  `brief_rev`, `base_tip`, `gate_identity`, `env_key_*`, `tool_*`), closing every verified-clear
  ticket (holding tickets whose `clearing_condition` is `ConditionUnstated` remain held until closed
  explicitly). Because `closed_at` is persisted, `diagnosis.Load` ignores pre-closure observations,
  lifting any T3 `inputs_hash` suspension and re-admitting every item blocked by the ticket in the
  same pass. When a previously closed ticket is reopened by a new failure in `RecordFailureTx`,
  stale `cause`, `quoted_evidence`, `implicated_inputs`, `remedy`, `diagnosis_run_id`,
  `suspended_inputs_hash`, `diagnosis_tokens`, and `diagnosis_cost_usd` are reset and the classified
  `tier` from `diagnosis.Classify` is recorded on `failure_observations`.
- **`"undiagnosed"` surface.** [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go),
  [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go),
  [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), and drain loop status output
  enrich `diagnosis-ticket-held` and `diagnosis-fleet-suspended` holds from `diagnosis_tickets`:
  when a holding ticket exists with `cause == ""` and `diagnosis_run_id == ""`, the output names
  the `fingerprint`, the held items, and `"undiagnosed"`; when diagnosed, it surfaces `cause`,
  `clearing_condition`, `remedy`, and (on CLI/drain output) per-failure cost; when escalated, it
  surfaces `"escalated"` and the ladder mover. When no `diagnosis_tickets` row exists for a stored
  dispatch reference (such as minimal fixture rows), the existing fallback wording
  (`blocked by diagnosis ticket <fingerprint>`) is preserved.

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
| <a id="D-FD4"></a>`D-FD4` | **Designer's decision (the owner may overturn this).** Tier 2 diagnosis runs are fingerprint-keyed ad-hoc system runs attached to `diagnosis_tickets.diagnosis_run_id` (no synthetic roadmap item and no item-keyed `storelog.DispatchRow`), claimed atomically with `WHERE status = 'open' AND diagnosis_run_id = ''`, launched via `Steps.Run` with `ItemID = ""`, `Seat = item.SeatDesign`, `Access = run.AccessReadOnly` in `<lane-root>/diag-<fp12>/work` under `tryAcquireAdHocCapSlot`/`triageWG`, and restricted to the first open `design`-seat backend whose computed `inputs_hash` differs from the diagnosed ticket's `inputs_hash` and `suspended_inputs_hash`. | 2026-12-22, designer | [Section 4.1](#41-tier-2-dispatch-attachment-worktree-and-inputs_hash-isolation-d-fd4) | No |
| <a id="D-FD5"></a>`D-FD5` | **Designer's decision (the owner may overturn this).** Tier 2 diagnosis output is a strict JSON object read from `diagnosis.json` in `run.DurableDir(laneDir, runID)` (falling back to the last fenced `json` block in `readRunReport`), validating single-claim `cause`, verbatim `quoted_evidence`, non-empty `implicated_inputs`, `diagnosis.ParseCondition`-checkable `clearing_condition`, and non-empty `remedy`; malformed output, validation refusal, non-zero exit, or a repeat of the diagnosed fingerprint escalates immediately via Tier 3 with no second diagnosis run. | 2026-12-22, designer | [Section 4.2](#42-tier-2-output-contract-and-validation-d-fd5) | No |
| <a id="D-FD6"></a>`D-FD6` | **Designer's decision (the owner may overturn this).** Tier 2 diagnosis cost is recorded per failure via nullable `diagnosis_tokens` and `diagnosis_cost_usd` columns on `diagnosis_tickets` (and `drain.diagnosis-ticket-updated` payloads), never charged to blocked items' `ItemSpend` (via `req.ItemID = ""` -> `runs.item_id = NULL`), leaving unmeasured cost `NULL` rather than `0` and preserving `tools/tillr-view/priceless.go` HTTP stripping. | 2026-12-22, designer | [Section 4.3](#43-per-failure-cost-accounting-d-fd6) | No |
| <a id="D-FD7"></a>`D-FD7` | **Designer's decision (the owner may overturn this).** `diagnosis_tickets` supports `open`, `escalated` (both holding states in `Admit`/`SuspendedBy`/`Load`), and `closed`; Tier 3 transitions the ticket to `escalated` without writing partial diagnosis fields, routes via `escalation.RouteEscalation` (`whale` or committed `question-open`, never direct owner holds), and records one deduplicated `item.RecordConflict` (`conflict-diagnosis-<fingerprint>`) on the first affected item; `CloseTicketTx` + pre-admission `ReconcileClearedTicketsTx` evaluate every holding ticket (`open` or `escalated`), close verified-clear tickets, set `closed_at`, lift T3 suspensions, and re-admit held items; open tickets with empty `cause` and empty `diagnosis_run_id` render `"undiagnosed"` with fingerprint and held items in `why`, `waiting`, and drain output. | 2026-12-22, designer | [Section 4.4](#44-tier-3-escalation-ticket-lifecycle-durable-clearing-and-undiagnosed-surface-d-fd7) | No |
