---
title: "Finish state-machine migrations without duplicating state"
status: accepted
stage: BUILT
next: "Maintain the generated route owners and the production-selection contract."
updated: 2026-12-25
depends-on:
  - statemap-liveness.md
  - declarative-escalation-ladders-plan.md
tags: [tillr, correctness, statemap, planner]
summary: "Moves the six remaining planner, settlement, and fault-hold sinks behind generated statemap routers while keeping run, fault, retry, and lane facts in their existing stores."
---

# Finish state-machine migrations without duplicating state

**Status:** 2026-12-24. Built and tree-audited. The planner migration landed in `fdd3f543bfb27c7cdab692e0f101f4bd01e01966`, fault and stale-base settlement landed in `11f971296d0029cc1a0463f799c30d28583629dc`, and the six policy bindings landed in `a8e0959917b765eda374435fa7d08d6e872edd82`.

> **In short.** The remaining migrations make generated routers own transition choice, not a second copy of persisted run, lane, retry, or fault state. Existing rows and events remain the facts; each handoff is derived from them once and passed through one generated `Step` router.

**Why it matters.** A planner decision can currently become a hold through several independent Go switches while settlement can write a different hold directly. The code still works in ordinary cases, but an unmapped branch can silently fall through to `run-link-missing`, a repeated run can be routed twice, and a fault writer can bypass the graph that `statemap --liveness` is meant to prove.

**The shape.** One new `run-recovery` router owns the four planner-disposition sinks. The existing `hold-lifecycle` router owns the two settlement/fault sinks. `del-r3` and `del-r5` bind those declared held states to executable escalation policy; no runtime component keeps a parallel state column or state table.

**Cost.** The migrations must retain the existing hold reason strings, event payloads, retry commands, mover words, and automatic-recovery behavior. The planner becomes strict about undeclared router transitions and therefore reports an internal planning fault instead of quietly choosing another reason.

**Needs your ruling:** None. Standing routing rulings and the existing behavior settle every choice below.

**Start at [The migration boundary](#2-the-migration-boundary).** It separates generated routing from persisted facts and prevents the migration from adding a second state model.

**Reads with:** [the liveness design](./statemap-liveness.md) (the proof rules this design uses), [the state-machine baseline](./tillr-state-machines.md) (generated storage and router conventions), [the declarative escalation plan](./declarative-escalation-ladders-plan.md) (handler and hold-policy binding), and [the companion build plan](./statemap-remaining-migrations-plan.md).

The completed ownership guarantee is observable: `TestArchitecture` scans production Go under `internal/planner` and `drain` and rejects a direct migrated `Reason` selection outside the generated adapters. Only categorized compatibility uses remain: constants, tests, diagnostics, persisted-event decoding, and generated output adapters. The statemap repository check is the corresponding graph guarantee: `go -C tools/statemap run ./cmd/statemap-repo-check --liveness` proves the reachable graphs and every held-state recovery path on 2026-12-24.

The separate `statemap-live-consumers` gate opts in `run-recovery.sm`. Build retry records
its durable authorization through `EventRecover` when the breaker is tripped. The same
retry write is the registered exit for a repeating-call hold, an acknowledged unjudged
attempt, or an unclassified finished run. Retry cannot repair a missing run row or authorize
a run that is still live. `hold-lifecycle.sm` is not opted in: reauthorization from
`retry_refused` and dispatch from `retry_authorized` are declared edges but the existing
fault-state classifier cannot supply either source to those callers.

## 1. Audit of the remaining hand-coded paths

Before the migration, on 2026-12-24, `fd -e sm . tools/ | sort` found 16 tracked `.sm` specifications. Across those files, a literal audit for the six named reasons found only `adapter-refused`, in `hold-lifecycle.sm`. At that point, `adapter-refused` was classified into `triage_fault_held`, but `holdItemFault` still appended the fault directly instead of entering through generated `raise_fault` routing.

The source of each path at the start of the migration was:

| Hold or sink | Live path before migration | Existing `.sm` coverage | Required owner after migration |
| :--- | :--- | :--- | :--- |
| `retry-circuit-breaker` | `planner.decide` returns the hand-computed `CircuitBreakerState.Reason()` before ordinary retry reasoning | none | `run-recovery.sm` planner evaluation |
| `run-link-missing` | `planner.retryHoldReason` falls through to `unclassifiedRunReason` | none | `run-recovery.sm` planner evaluation |
| `run-unjudged` | `planner.retryHoldReason` maps `AttemptUnjudged` directly | none | `run-recovery.sm` planner evaluation |
| `repeating-call` | `newRepeatedCall` / `runhistory.RepeatingRoute` chooses one fresh attempt or hold; `planner.decide` later emits the hold | none | `run-recovery.sm` settlement plus planner readback |
| `stale-base` | `stageLane`, `settleRebasedBase`, stale-obstacle settlement, and `holdStaleItemBase` return refusal or write an item fault through several handwritten branches | none | `hold-lifecycle.sm` stale-base settlement and hold evaluation |
| `adapter-refused` | judge, verifier, and runner adapters call `holdItemFault` / `holdItemFaultTx` | partial: classification exists, raise transition exists, writer bypasses `Step` | `hold-lifecycle.sm` `raise_fault` |

`rg` on the planner confirms that the named planner sinks are not delegated to generated code. The planner delegates ordinary `item_faults` evaluation through `holdlifecycle.Step`, but it silently ignores `ErrUndeclaredTransition`, which is itself an unproved fallback. That suppression ends in the first migration slice.

## 2. The migration boundary

### 2.1 Generated code owns routing, not facts

The authoritative inputs remain:

- `runs`, `node_runs`, run endings, refusals, and gate records for what happened;
- `drain.retry` and amendment events for a new generation;
- `item_faults` and clearing events for an active fault;
- `drain.repeating-call` and `drain.stale-base` for the durable settlement evidence;
- the planner's read-only snapshot for scheduling facts such as capacity and work retention.

The migration does **not** add a `statemap_state` column, a shadow state table, or a cache of generated `State` values. A generated state is a derived classification for one router call. The existing records remain the only facts that can be replayed after a restart.

The pure `Step` call returns a typed route: for example, `hold`, `fresh-attempt`, `retry-authorized`, or `restage`. The effectful shell then records the result once in the existing store transaction. A second implementation must not independently recalculate or override that route. In particular, planner rendering, `why`, and alert presentation read the resulting action and reason; they do not re-run breaker or repetition classification.

### 2.2 One writer for each transition family

Two generated routers divide responsibility without sharing state:

1. **`run-recovery`** owns disposition of an ended run when the planner can no longer dispatch it normally. It handles `retry-circuit-breaker`, `run-link-missing`, `run-unjudged`, and `repeating-call`.
2. **`hold-lifecycle`** owns fault creation and hold/retry clearing. It handles `adapter-refused` and the final held form of `stale-base`.

A reason appears in exactly one router family. `stale-base`'s automatic restage is an event in `hold-lifecycle`; it does not become a competing `run-recovery` state. `adapter-refused` remains a fault state and does not gain a planner-specific state.

### 2.3 Preserve the current external behavior

The migration preserves these distinctions:

- A first unrecovered repeating-call ending gets one fresh session. A repeat after that fresh attempt, or a run already recovered in-session, holds as `repeating-call`.
- An interrupted `run-unjudged` or `run-link-missing` run remains eligible for self-healing. A wall-cut, non-interrupted `run-unjudged` run still requires explicit acknowledgement before retry.
- A tripped breaker returns the existing detailed `retry-circuit-breaker` reason, with the same attempt and token details. The router owns the sink decision, not the existing breaker arithmetic.
- Clean stale-base work is restaged automatically. Dirty, unlanded, in-progress, or unpreservable stale work is held without cleaning or resetting it and keeps the existing retained refs and clear command.
- Adapter refusal writes the same `adapter-refused` fault and detail, consumes no backend failure, and remains clearable by the existing retry path.

## 3. `run-recovery` topology

`tools/tillr-drain/internal/runrecovery/run-recovery.sm` is a new router-mode machine. Its initial `run_ended` state represents one pure evaluation, not a persisted run state. The machine ends each evaluation at a fresh-dispatch handoff, a cleared generation, or an explicit held state. A later planner pass reconstructs facts from the store and starts a new evaluation.

The machine declares these held states and exits:

| State | Kind | Owner / existing handler | Exit events |
| :--- | :--- | :--- | :--- |
| `retry_breaker_held` | `human_wait held` | whale / `rung:whale` | explicit retry, amendment, or split/defect resolution starts a new generation |
| `run_link_missing_held` | `human_wait held` | drain / `drain:recoverOrFileDefect` | self-heal retry, recovered outcome, or defect filing |
| `run_unjudged_held` | `human_wait held` | whale / `rung:whale` | acknowledged retry or recovered interrupted outcome |
| `repeating_call_held` | `human_wait held` | drain / `drain:restartFreshOrFileDefect` | fresh-session restart, explicit retry, or defect filing |
| `fresh_attempt` | `terminal` | drain | a new run starts outside this router call |
| `generation_cleared` | `terminal` | drain | normal planning resumes outside this router call |

Every hold state has at least one declared release edge, and every non-held path reaches a terminal handoff. No state exists only as a prose classification. The generated output includes the existing `Action` and full `Reason`; it does not introduce a new wire reason.

Repeating-call history is an existing generation fact, so the generated router receives `RepeatingCallCount` as an integer. The first fresh-attempt transition is declared with `bounded RepeatingCallCount max=1 escalate=repeating_call_held`. This both documents and enforces the existing one-fresh-attempt rule; it is not a new retry budget. The circuit-breaker thresholds remain in `EvaluateCircuitBreaker`; the router receives only `BreakerTripped` and the detailed reason that evaluator already produced.

Router failure is fatal to that plan pass. `ErrUndeclaredTransition`, handler errors, and malformed generated output become internal planning errors. They are never converted into `run-link-missing`, because doing so would recreate the silent sink this migration removes.

## 4. `hold-lifecycle` extensions

The existing machine gains one explicit `stale_base_fault_held` state and settlement edges. It keeps `triage_fault_held` for `adapter-refused`.

### 4.1 Adapter refusal

`holdItemFaultTx` calls generated `holdlifecycle.Step` with `EventRaiseFault` before appending an item fault. The generated guard selects `triage_fault_held` for `adapter-refused`; a mismatch returns an error and rolls back the surrounding transaction. The generic `ClassifyFaultState` helper may remain as a read adapter at call sites, but it is no longer allowed to decide the state of a newly written fault independently of `Step`.

`AuthorizeRetry` and planner evaluation continue to use the existing generated `authorize_retry` and `evaluate_plan` edges. No `adapter_refused_held` state is added alongside `triage_fault_held`.

### 4.2 Stale base

A `settle_stale_base` event accepts facts already known by settlement: whether the lane is clean, whether restaging advanced the base, whether work was preserved, and whether the current transaction can safely restart. Generated guards choose one of:

- `stale_base_restage` terminal: restage or retry on the current trunk, with no item fault;
- `stale_base_fault_held` (`human_wait held`, owner `seat:designer`): preserve the work and append one `stale-base` item fault;
- an internal error when the observed facts contradict the route, so the transaction does not mutate a lane on an ambiguous result.

The held state has outgoing `authorize_retry`, `clear_fault`, and `evaluate_plan` edges to the existing retry or cleared handoffs. Existing stale-base finding events, retained refs, and convergence-epoch reset behavior are unchanged.

This design deliberately does not attach `locks=lane_lock` to `stale_base_fault_held`. Lane leases are owned by `lane-lease.sm`; a stale-base preservation operation releases or retains the lane through that machine and existing lane-fact writes. Re-declaring the lock in a fault machine would duplicate ownership and violate D-SML2.

## 5. Declarative escalation binding

The `del-r3` implementation remains the authority for validating policy against `.sm` topology and live handler registries. The `del-r5` implementation remains the authority for extracting the domain hold table from Go. This migration does not copy or reimplement those compilers.

At completion, each active hold row must bind as follows:

| Reason | `sm_state` | Handler source |
| :--- | :--- | :--- |
| `retry-circuit-breaker` | `retry_breaker_held` | `rung:whale` |
| `run-link-missing` | `run_link_missing_held` | `drain:recoverOrFileDefect` |
| `run-unjudged` | `run_unjudged_held` | `rung:whale` |
| `repeating-call` | `repeating_call_held` | `drain:restartFreshOrFileDefect` |
| `stale-base` | `stale_base_fault_held` | `seat:designer` |
| `adapter-refused` | `triage_fault_held` | `rung:whale` |

`del-r3` verifies that every target is a declared state, every handler is executable, and every timeout/rung edge exists. `del-r5` moves the current display and handler metadata into the embedded policy. Until `del-r5` lands, the old Go rows remain display compatibility data only; they are not allowed to become a second transition router.

Owner routing stays unchanged. None of these machinery holds targets `owner`. A genuine product question uses `question-open`; circuit breakers route to the whale as required by the standing operating ruling.

## 6. Verification and completion criteria

The migration completed with all of the following true:

1. The only production sites that choose among the six reasons are generated `Step` calls or generated output adapters. A negative `rg` audit finds no direct planner branch, repeated-route branch, or fault-writer branch selecting those sink states outside the router effects.
2. `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` passes for every tracked spec, including `run-recovery.sm` and the extended `hold-lifecycle.sm`.
3. Generated Go and transition Markdown pass their drift checks, and no generated file is hand-edited.
4. Existing retry, hold, `why`, alert, stale-base preservation, and adapter-refusal behavior tests pass, including the existing detailed reason strings and self-heal distinctions.
5. A planner-generated `ErrUndeclaredTransition` test proves the planner returns an internal error and does not emit a hold with another reason.
6. A policy contract test proves each live hold reason has exactly one compiled `sm_state` and executable handler, with no duplicate or unknown prefix rule.
7. The repository check proves the run-recovery and hold-lifecycle machines have a path from every reachable state to a terminal or live human wait, and every hold has a declared recovery event. No fake wait timeout, lock, or retry ceiling is added solely to satisfy a liveness check.

The companion plan sequences these checks so each commit remains green. The policy-extraction and planner migrations are intentionally separate from `del-r3`; the new routers can land first, and `del-r3` then validates their static bindings without requiring a rewrite of either transition family.

## 7. Decision ledger

| ID | Decision | Why |
| :--- | :--- | :--- |
| `D-SRM1` | Keep persisted run, lane, fault, and retry facts in their existing stores; generated states are call-local classifications. | This is a routing migration, not a state-storage migration. |
| `D-SRM2` | Add one `run-recovery` router for four planner sinks and extend `hold-lifecycle` for `adapter-refused` and `stale-base`. | One router family owns each reason and no state is duplicated across machines. |
| `D-SRM3` | Preserve all external reason strings and mover behavior during the migration. | Hold consumers and historical events must remain readable. |
| `D-SRM4` | Route only the one-fresh-attempt repeating-call limit through `bounded`; retain breaker arithmetic in `EvaluateCircuitBreaker`. | The limit is real; re-expressing domain arithmetic would create duplicate policy. |
| `D-SRM5` | Treat undeclared generated transitions as internal errors, never as a different hold fallback. | A generated graph must fail loudly rather than recreate the silent sink. |
| `D-SRM6` | Bind held states to handlers through the `del` compiler and extraction path; do not duplicate policy in the router. | `.sm` owns topology while declarative policy owns executable movers. |
| `D-SRM7` | Do not add synthetic waits, locks, or ceilings to make a graph pass. | Liveness annotations must describe runtime behavior, per D-SML8. |

## 8. Graduating this document

**Designer's decision, 2026-12-25; the owner may overturn it.** The graduation criterion says to "rewrite inbound links". For this document that means every live link to it or to its [companion plan](./statemap-remaining-migrations-plan.md). It does not include links in the pack's documentation snapshot: the dated copy of these documents under `yolo-packs/tillr/files/local/share/tillr/docs/`. This replaces any reading of the criterion that counts a link in that directory as unfinished work.

The snapshot's copy of the roadmap, `yolo-packs/tillr/files/local/share/tillr/docs/tillr/roadmap.md`, has two GitHub links to this file, and both will stop resolving when this file is deleted. That is accepted until the snapshot is next refreshed, for three reasons:

- **A hand edit fails the gate.** The `pack-sync-test` check runs `CaseDocsDelivered` in [`packsync.go`](../../tools/tillr/packsync/packsync.go). It requires each delivered copy to match, byte for byte, the text generated from the source version named in `snapshot.json`. The roadmap's source version there dates from 2026-12-20, so its links cannot change on their own.
- **A lane must not refresh it.** `just pack-docs` rebuilds the whole snapshot from committed `HEAD`. Its comment in the [`.justfile`](../../.justfile) says it is run by hand, "never per landing". It would also read the roadmap as it stood before the graduation commit.
- **Graduation policy already leaves it out.** [`D-BDG3`](./built-design-doc-graduation-scope.md#D-BDG3) names this directory as the prefix its link rule ignores, and [`D-BDG2`](./built-design-doc-graduation-scope.md#D-BDG2) keeps the `design` seat inside `docs/`. The setting that applies the prefix in sync and the gate is not built yet, but the policy is settled.

The graduation is complete when all of these hold:

1. The reference page exists under `docs/reference/`, describes the current tree, and keeps decisions `D-SRM1` through `D-SRM7`.
2. This file and its companion plan are deleted, with no redirect left behind.
3. [The roadmap](../roadmap.md) is updated, and this command finds no Markdown link to either deleted file: `rg -n "statemap-remaining-migrations(-plan)?\.md" --glob '*.md' --glob '!yolo-packs/tillr/files/local/share/tillr/docs/**' .` Links to the new reference page may match and are correct.
4. Nothing under `yolo-packs/tillr/files/local/share/tillr/docs/` changes in the graduation commit.

The next `just pack-docs` run after the graduation lands picks up the rewritten roadmap links. No separate item is needed.
