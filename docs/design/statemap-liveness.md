---
title: "statemap liveness, bounded-retry, and non-retryable-error checks"
status: accepted
stage: DECIDED
updated: 2026-12-18
depends-on:
  - ../reference/statemap.md
  - tillr-state-machines.md
summary: "Extends tools/statemap (.sm DSL, statemap check rules SM006–SM010, and Go + SQLite codegen) to express and statically verify liveness, lock-holding bounds, typed bounded retries, and non-retryable error escalation so unbounded retry loops like TILLR-34 (ReasonTrunkRewritten spinning while holding a lane lock) are caught before code lands, and tracks the remaining runtime-enforcement retrofit across tillr's 16 tracked .sm specs."
---

# `statemap`: liveness, bounded-retry, and non-retryable-error checks

**Companion plan:** [`statemap-liveness-plan.md`](./statemap-liveness-plan.md)
**Reads with:** [`statemap.md`](../reference/statemap.md) (baseline `.sm` DSL, `SM001`–`SM005`, Go router and Markdown export) and [`tillr-state-machines.md`](./tillr-state-machines.md) (SQLite entity-table enforcement)
**Status:** Reconciled against `HEAD` (`da0075b28e9f`, 2026-12-16). Core `tools/statemap` support (`sml-1`–`sml-5`: `68e92c94`, `ece59498`, `bf86d475`, `ac51bdf2`, `c466e49d`, `dea0b38d`) and the `--liveness` gate plus initial `candland`/`heavy` fixes (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`) have landed on `main`, which closes task `sml-6` without further build work ([`D-SML8`](#D-SML8)). Two remaining runtime-enforcement tasks (`sml-7` and `sml-8`) in [`statemap-liveness-plan.md`](./statemap-liveness-plan.md) complete the retrofit across `tillr`'s 16 tracked `.sm` specs before this design advances to `stage: BUILT`. All decisions [`D-SML1`](#D-SML1) through [`D-SML8`](#D-SML8) are designer's decisions open to owner overturn; zero open questions block `sml-7` or `sml-8`.

---

## 1. Problem and Motivation

After migrating 15 state machines under `tools/` to `.sm` specs (7 router-mode and 8 storage-mode specs), a live production bug (`TILLR-34`, fixed in commit `59f29bba2008`) exposed a class of liveness defects that `SM001`–`SM005` do not catch.

When `tools/tillr-land/land/landing.go` refused a landing with `ResultRefused` and `ReasonTrunkRewritten` (`"trunk-rewritten"`), `(*Loop).landCandidate` in `tools/tillr-drain/drain/loop.go` returned `errTrunkRewritten` whenever `readTrunkHistory` reported `h.Lost == ""` instead of calling `holdItemFault`. On each subsequent tick, `(*Loop).findLandableCandidates` (`func (l *Loop) findLandableCandidates(ctx context.Context) ([]gateland.LandCandidate, error)`) and `(*Loop).claimCandidateLand` (`func (l *Loop) claimCandidateLand(ctx context.Context, itemID, runID string, at time.Time) (landClaim, error)`) in `tools/tillr-drain/drain/judge_landing.go` re-selected and re-claimed the same gated candidate. Because `ReasonTrunkRewritten` is non-retryable, the item spun in an unbounded retry loop while holding a lane lock instead of transitioning directly to a `held` state.

### Five blind spots verified at initial survey (`713ba5c4cde0`)

Inspecting `tools/statemap` and all 15 tracked `.sm` specs at `713ba5c4cde0` (2026-12-09) confirmed five structural gaps (gaps 1–4 are now closed in `tools/statemap` by `68e92c94`, `ece59498`, `bf86d475`, `ac51bdf2`, and `c466e49d`; gap 5's runtime retrofit finishes in `sml-7` and `sml-8`):

1. **No sink-SCC liveness check:** `check.Check` in `tools/statemap/check/check.go` verifies `SM001` (every non-terminal state has out-degree > 0) and `SM005` (every state is reachable from `initial`), but never checks backward reachability to a `terminal` or `human_wait` state. A non-terminal state trapped in a closed cycle (a livelock) passes `statemap check`.
2. **No lock-holding state semantics:** States that hold an external lock or lease (such as a claimed lane or landing claim) cannot declare resource ownership in `.sm`. Static verification cannot reject unbounded retries or missing lock-release escalation paths from lock-holding states.
3. **No first-class non-retryable error declarations:** Error reasons such as `ReasonTrunkRewritten` live as opaque strings inside hand-written Go guards (`IsLandHeld`, `IsLandRefused`). A `.sm` spec cannot declare that an error class is non-retryable or prove that matching transitions route directly to a `held` or `terminal` state.
4. **Parsed `bounded` metadata is ignored by codegen:** `tools/statemap/spec/parser.go` parses `bounded <counter> max=<N> escalate=<state>` into `Transition.Bounded`, and `tools/statemap/check/check.go` checks `Counter`, `Max`, and `Escalate`, **but neither Go nor SQLite codegen reads `tr.Bounded`**: `rg -n 'Bounded' tools/statemap/codegen/codegen.go tools/statemap/codegen/sql.go` returns exit `1` (zero matches) on 2026-12-09.
5. **Unchecked prose `witness` strings bypass `SM003`:** Across all 15 `.sm` specs (`fd -e sm . tools/ | sort`), `rg -n 'bounded ' tools/ --glob '*.sm'` finds zero `bounded` transition directives on 2026-12-09 (only one prose mention in a `rationale:` comment in `tools/tillr-drain/internal/candland/candidate-landing.sm`). Every retry or loop edge relies on an unvalidated free-form `witness "..."` string, so `statemap` cannot enforce an upper retry bound at spec time or runtime.

### Scope boundary

This design covers single-machine liveness, lock-holding bounds, typed bounded retries, and non-retryable error routing in `tools/statemap`, plus their honest runtime retrofit onto `tillr`'s 16 tracked `.sm` specs (the 15 original specs plus `tools/tillr-drain/internal/checkloop/check-round.sm`, added in `a2d0bc18`). Cross-entity multi-machine invariants and generated exhaustive transition-matrix tests are specified by sibling designs.

---

## 2. `.sm` DSL Extensions

All syntax extensions are additive, line-oriented, and parsed with Go stdlib only in `tools/statemap/spec/parser.go` ([`D-SML1`](#D-SML1)). Existing `.sm` files remain valid without modification.

### 2.1 State attributes: `locks=<resource>` and `held`

A `state` declaration gains two optional attributes (inline on the `state` header or indented in the state body):

- `locks=<resource>`: declares that entering this state holds the named lock or lease (repeatable or comma-separated, e.g., `locks=lane_lock` or `locks=lane_lock,trunk_lock`). Stored as `State.Locks []string` in `tools/statemap/spec/model.go`.
- `held`: marks an operator- or owner-intervention sink state (typically `terminal` or `human_wait`) that non-retryable errors and exhausted retries escalate into. Stored as `State.Held bool`.

### 2.2 Machine-scoped error declarations: `error` and `on_error`

A new top-level `error` stanza declares error classes and whether they are retryable:

```text
error trunk_rewritten non_retryable escalate=candidate_held
  code "ReasonTrunkRewritten in tools/tillr-land/land/landing.go"
  rationale:
    Trunk history no longer contains the observed tip. Retrying cannot
    succeed; the router must release any held lock and transition to held.

error squash_conflict retryable
  rationale:
    Concurrent trunk activity produced a merge conflict; bounded repair may retry.
```

AST additions in `tools/statemap/spec/model.go`:

- `ErrorClass` struct: `Line int`, `Name string`, `NonRetryable bool`, `Escalate string`, `Code string`, `Rationale string`.
- `Machine.Errors []ErrorClass`.
- `Event.ErrorField string`: optional `error_field <FieldName>` attribute inside an `event` stanza naming the `string` field on `<Event>Input` that carries the error class value.
- `Transition.OnError string`: optional `on_error <error_name>` attribute inside a `from ... on ... -> ...` stanza binding that edge to a declared `error` class.

### 2.3 Typed `bounded` retries and `escalate_effect`

`tools/statemap/spec/parser.go` already parses `bounded <counter> max=<N> escalate=<state>` into `BoundedSpec`. This design adds:

- Optional `escalate_effect <EffectName>` inside `bounded` (stored as `BoundedSpec.EscalateEffect string`) so exhausting a retry bound invokes a dedicated cleanup/hold effect before returning the escalated state.
- For **router-mode** specs, `<counter>` must match a declared integer field (`int`, `int32`, `int64`, `uint`, `uint32`, `uint64`) on the transition's `event` `input { ... }` block.
- For **storage-mode** specs, `storage:` gains optional `retry_column <col>` (repeatable, stored in `StorageConfig.RetryColumns []string`) and `error_column <col>` (`StorageConfig.ErrorColumn string`). A storage-mode `bounded <col> max=<N> escalate=<state>` references a declared `retry_column`.

### 2.4 Concrete example: catching `TILLR-34` statically

```text
machine candidate_landing
  package candland

error trunk_rewritten non_retryable escalate=candidate_held
  code "ReasonTrunkRewritten in tools/tillr-land/land/landing.go"

state candidate_ready initial
state landing_claimed wait owner=drain timeout=5m escalate=candidate_held locks=lane_lock
state candidate_final_landed terminal
state candidate_held terminal held

event resolve_land_outcome
  input  { LandReason string, RetryCount int }
  output { Action string }
  error_field LandReason

subsystem landing
  from candidate_ready on resolve_land_outcome -> landing_claimed
    guard  ClaimAccepted
    actor  drain

  from landing_claimed on resolve_land_outcome -> candidate_held
    on_error trunk_rewritten
    effect HoldTrunkRewrite
    actor  operator

  from landing_claimed on resolve_land_outcome -> candidate_ready
    guard   IsTransientLandError
    bounded RetryCount max=3 escalate=candidate_held escalate_effect=HoldRetryExhausted
    actor   drain

  from landing_claimed on resolve_land_outcome -> candidate_final_landed
    guard  IsLanded
    actor  drain
```

If an author accidentally routes `on_error trunk_rewritten` back to `candidate_ready` or `landing_claimed`, `SM009` rejects the spec immediately. If an author omits `bounded` on the `landing_claimed -> candidate_ready` retry edge while `landing_claimed` declares `locks=lane_lock`, `SM007` rejects the spec immediately.

---

## 3. Static Verification Rules (`SM006`–`SM010`)

`tools/statemap/check/check.go` adds five deterministic rules (`SM006`–`SM010`) alongside `SM001`–`SM005`. Cycle and sink analysis reuses Tarjan's strongly connected components (SCC) algorithm, which partitions a directed graph into maximal subsets of mutually reachable states (already implemented by `tarjanSCC` in `tools/statemap/check/check.go`).

| Rule ID | Defect class | Exact static check |
| :--- | :--- | :--- |
| `SM006` | **Livelock / sink SCC without terminal or human-wait exit** | Run Tarjan's SCC algorithm over the full transition graph (including `wait` timeout escalations and `bounded` escalations). In router-mode machines, every reachable non-terminal state must have a directed path to at least one `terminal` or `human_wait` state (no sink SCC may consist solely of non-terminal, non-`human_wait` states). In storage-mode machines that declare at least one `terminal` or `reclaimable` state, every reachable state must have a path to a `terminal` or `reclaimable` state. |
| `SM007` | **Lock-holding liveness & unbounded lock cycle** | Any state declaring `locks=<resource>` must: (a) be a `wait` state with a valid finite `timeout` and an `escalate` target that does not hold `<resource>`, (b) have no self-loop or multi-hop cycle through states holding `<resource>` unless every cycle edge is `bounded` with an `escalate` target that releases `<resource>`, and (c) have a directed path to a state holding zero locks. |
| `SM008` | **Bounded-retry typing & escalation integrity** | Any transition with `bounded <counter> max=<N> escalate=<state>` must: (a) bind `<counter>` to a declared integer field on the transition's `event` `input` (router mode) or a declared `retry_column` in `storage:` (storage mode), (b) target an `escalate` state that is not in the same retry SCC as `from` (strictly breaking the loop), and (c) if `escalate_effect` is set, bind it cleanly to the same event without conflicting with other events. |
| `SM009` | **Non-retryable error immediate escalation** | Every declared `error <name> non_retryable escalate=<state>` must: (a) escalate to a declared state marked `held` or `terminal` that holds zero `locks`, (b) never appear via `on_error` on a self-loop (`from == to`) or on any edge targeting a state that holds locks or can reach `from` again, and (c) be matched by an explicit `on_error <name>` transition from every lock-holding or retryable state that handles an event declaring `error_field`. |
| `SM010` | **Strict liveness: no prose-only witness bypass on retry cycles** | Active when `--liveness` is passed (or `"liveness": true` in `.statemap.json`). In router-mode machines, any self-loop or multi-hop cycle involving a `wait` or lock-holding state cannot satisfy `SM003` with a bare prose `witness` string; it must declare either `bounded <counter> max=<N> escalate=<state>` or a structured monotonic witness referencing a declared event field (`<Field> > prev` or `<Field> != prev`). |

### Why `SM006`–`SM010` stay green across incremental build slices

`SM006`–`SM010` are live in `tools/statemap/check/liveness.go` (`ece59498`), and `tools/gate/checks/statemap.json` invokes `./cmd/statemap-repo-check --liveness` (`e683fdfe`). At `HEAD` (`da0075b28e9f`, 2026-12-16), `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` exits `0` across all 16 tracked specs, while `rg -n 'locks=' tools/ --glob '*.sm'` returns exit `1` (zero matches) and `rg -n 'bounded ' tools/ --glob '*.sm'` returns exit `1` (zero matches). Tasks `sml-7` and `sml-8` add the remaining honest `locks=`, `held`, `on_error`, and structured monotonic witness (`LeaseEpoch > prev`) annotations so every spec stays green under `--liveness` on each commit.

---

## 4. Go and SQLite Codegen Extensions

### 4.1 Go router codegen (`tools/statemap/codegen/codegen.go`)

For router-mode specs, `GenerateGo` adds compile-time and runtime enforcement while preserving backward compatibility for callers that do not use the new features:

1. **State helpers:**
   - `func (s State) IsHeld() bool`: reports whether `s` is declared `held`.
   - `func (s State) HeldLocks() []string`: returns a fresh slice of lock names declared via `locks=...` (nil when none).
2. **ErrorClass enum (emitted when `len(m.Errors) > 0`):**
   - `type ErrorClass string` with exported `Error<Name>` constants.
   - `func (e ErrorClass) IsNonRetryable() bool` and `func (e ErrorClass) EscalateState() State`.
3. **`TransitionResult` additions:**
   - Adds `Escalated bool` and `ErrorClass ErrorClass` fields to `TransitionResult`. Existing callers inspecting `From`, `Event`, `To`, `Guard`, `Effect`, `Actor`, and `Output` require no changes.
4. **Non-retryable error precedence in `Step(...)`:**
   - For any `(state, event)` pair where `event` declares `error_field <Field>`, `Step` evaluates `on_error` transitions for `non_retryable` error classes **before** any retryable or guarded transitions on that `(state, event)`:
     ```go
     switch ErrorClass(in.<ErrorField>) {
     case ErrorTrunkRewritten:
         // invoke declared effect if present
         return TransitionResult{
             From: state, Event: event, To: StateCandidateHeld,
             Effect: "HoldTrunkRewrite", Actor: "operator",
             ErrorClass: ErrorTrunkRewritten, Output: out,
         }, nil
     }
     ```
   - A non-retryable error can never fall through into a retry branch regardless of transition declaration order.
5. **Runtime bounded-retry escalation in `Step(...)`:**
   - Whenever a matching transition declares `bounded <Counter> max=<N> escalate=<Escalate>` (and optional `escalate_effect <EscEffect>`), `Step` emits an explicit bound check before taking the retry transition:
     ```go
     if in.<Counter> >= <N> {
         // invoke h.<EscEffect>(ctx, in) when escalate_effect is declared
         return TransitionResult{
             From: state, Event: event, To: State<Escalate>,
             Guard: "<Guard>", Effect: "<EscEffect>",
             Actor: "<Actor>", Escalated: true, Output: out,
         }, nil
     }
     ```
   - `Handlers` includes a method for every `escalate_effect` just like ordinary `effect` methods, so missing escalation handlers fail `go build`.

### 4.2 SQLite codegen (`tools/statemap/codegen/sql.go`)

For storage-mode specs, `GenerateSQLDDL` and `GenerateSQL` remain **byte-identical** for specs that omit `retry_column` and `error_column` ([`D-SML6`](#D-SML6)). When declared:

1. **Bounded retry column constraints & triggers (`retry_column <col>` + `bounded <col> max=<N> escalate=<state>`):**
   - `SQLDDL` gains `RetryColumns []string`, emitting one `<col> INTEGER NOT NULL DEFAULT 0 CHECK (<col> >= 0 AND <col> <= <N>)` metadata line per bounded retry column.
   - Emits a `BEFORE UPDATE` trigger `<table>_sm_retry_bound_<col>` that raises `RAISE(ABORT, '<table>: retry count <col> exceeded max <N> without escalating to <state>')` whenever `NEW.<col> > <N>` or (`NEW.<col> >= <N>` and `NEW.<state_col> = OLD.<state_col>`).
2. **Non-retryable error trigger (`error_column <col>` + `error <name> non_retryable escalate=<state>`):**
   - Emits a `BEFORE UPDATE` trigger `<table>_sm_non_retryable` that raises `RAISE(ABORT, '<table>: non-retryable error must transition to its declared escalate state')` whenever `NEW.<error_col>` matches a declared non-retryable error class and `NEW.<state_col>` is not its declared `escalate` state.

### 4.3 Export, verify, and CLI wiring

- **`tools/statemap/export/export.go`:** Renders `locks=...` and `held` in the state table and Mermaid notes, renders a `## Error Classes` table when `len(m.Errors) > 0`, and displays `on_error` and `escalate_effect` in transition tables.
- **`tools/statemap/verify/verify.go`:** Adds `Liveness bool` to `verify.Options` and `Config` (`"liveness": true` in `.statemap.json`), passing `check.Options{Liveness: opts.Liveness}` to `check.CheckWithOptions`.
- **`tools/statemap/cmd/statemap` and `tools/statemap/cmd/statemap-repo-check`:** Add `--liveness` boolean flag to `statemap check`, `statemap verify`, and `statemap-repo-check`.

---

## 5. Retrofit Status and Remaining Plan for `tillr`'s 16 Tracked `.sm` Specs

Every tracked `.sm` spec under `tools/` (8 router-mode, 8 storage-mode, verified via `fd -e sm . tools/ | sort` at `da0075b28e9f` on 2026-12-16) is accounted for below. Earlier 2026-12-14 commits (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`) enabled `--liveness` in `tools/gate/checks/statemap.json` and completed the `TILLR-34` non-retryable routing in `candland`, while exposing places where the initial 2026-12-09 plan assumed wait states or retry loops that do not exist in production code:

- **`candidate-landing.sm` conflict handoff (`dba1f548`) and split progress (`7010acfa`):** Each landing attempt ends at conflict handoff (`candidate_early_conflict_pending` and `candidate_final_conflict_pending` are `terminal`), and split extensions enforce monotonic progress (`PartCount > prev`, `RefusalSeq > prev`) rather than a fixed retry counter. This design does **not** add fictitious wait states or artificial `bounded` retry counts to `candidate-landing.sm`; `lane_lock` ownership belongs in `lane-lease.sm`, and `(*Loop).landCandidate` already releases the lane lock on `StateCandidateHeld` (verified by `TestTrunkRewrittenRefusalStopsRetryingStepLandAndReleasesLaneLock` in `tools/tillr-drain/drain/trunk_history_test.go`).
- **Honest `bounded` scope:** `tools/statemap` statically verifies (`SM008`) and generates Go (`in.<Counter> >= <N>`) and SQLite (`retry_column` `CHECK` + `BEFORE UPDATE` trigger) enforcement for `bounded` transitions (`68e92c94`–`ac51bdf2`), ready for any router or storage spec whose production logic enforces a fixed retry ceiling. None of the 16 existing specs use an in-router retry counter today, so no synthetic retry ceilings are fabricated onto specs that model single-attempt handoffs or monotonic witnesses.
- **Task `sml-6` is closed, not rebuilt ([`D-SML8`](#D-SML8)):** its spec-wide `--liveness` pass and gate activation are on `main`, its `candidate-landing.sm` `held` and `non_retryable` requirements are on `main`, and its `locks=lane_lock` and `bounded` requirements for `candidate-landing.sm` are withdrawn. The remaining annotations are owned by `sml-7` and `sml-8`.

| # | Spec path | Mode | Status at `da0075b28e9f` & remaining retrofit |
| :--- | :--- | :--- | :--- |
| 1 | `tools/tillr-drain/internal/candland/candidate-landing.sm` | router | **Mostly landed** (`3258c16f`, `dba1f548`, `7010acfa`): `trunk_rewritten` and `trunk_worktree_uncommitted` `non_retryable` errors, `candidate_held` `held`, `error_field LandReason`, terminal conflict handoff states, and structured split witnesses (`PartCount > prev`, `RefusalSeq > prev`). **Remaining (`sml-7`):** mark `split_held` as `held`. |
| 2 | `tools/tillr-drain/internal/lanelease/lane-lease.sm` | router | **Remaining (`sml-8`):** declare `state leased wait owner=drain timeout=30m escalate=free locks=lane_lock`, add `LeaseEpoch int64` to cyclic event inputs, replace prose `witness "lease_epoch_incremented"` edges with structured `witness "LeaseEpoch > prev"`, and enforce `in.LeaseEpoch > h.Epoch` in `TxHandlers`. |
| 3 | `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm` | router | **Remaining (`sml-7`):** mark `transient_fault_held`, `candidate_fault_held`, `triage_fault_held`, and `non_retryable_fault_held` as `held`; bind `error_field FaultReason` on `raise_fault` with `non_retryable` `error` classes (`exec_setup_refused`, `preserve_failed`, `decision_collision`, `host_boundary_violation`) escalating to `non_retryable_fault_held` before ordinary guards (keeping `IsNonRetryableFaultReason` as fallback). |
| 4 | `tools/tillr-drain/internal/alertrouting/alert-triage.sm` | router | **Remaining (`sml-7`):** add `locks=triage_claim` on `claimed` (`wait owner=seat:triage timeout=15m escalate=escalated`) and mark `escalated` as `held`. |
| 5 | `tools/tillr-roll/roll/roll-lifecycle.sm` | router | **Remaining (`sml-7`):** mark `failed` as `held`. |
| 6 | `tools/tillr/heavy/heavy-proof.sm` | router | **Partially landed** (`3c9427aa` removed 7 unsupported cycle edges). **Remaining (`sml-7`):** add `locks=heavy_lock,heavy_running_lock` on `running` (`wait owner=drain timeout=30m escalate=faulted`, matching its existing rationale) and mark `faulted` as `held`. |
| 7 | `tools/tillr/watch/watch-episode.sm` | router | **Done (verified under `--liveness`):** passes `SM006`–`SM010` with zero findings; has no escalated sink state (escalation lives in `alert-triage.sm`) and `holding` explicitly carries no wall-clock ceiling while the linked fix item is active. |
| 8 | `tools/tillr-drain/internal/checkloop/check-round.sm` | router | **Done** (`a2d0bc18`): already declares `state round_held terminal held` and passes `SM006`–`SM010` under `--liveness` with zero findings. |
| 9 | `tools/tillr-drain/schema/backend-closure-store.sm` | storage | **Done (verified under `--liveness`):** passes `SM006`–`SM010`; no retry/error columns exist on this table ([`D-SML6`](#D-SML6)). |
| 10 | `tools/tillr-drain/schema/trunk-proof-store.sm` | storage | **Done (verified under `--liveness`):** passes `SM006`–`SM010`; no retry/error columns exist ([`D-SML6`](#D-SML6)). |
| 11 | `tools/tillr-item/item/hold-store.sm` | storage | **Done (verified under `--liveness`):** passes `SM006`–`SM010`; no retry/error columns exist ([`D-SML6`](#D-SML6)). |
| 12 | `tools/tillr-item/item/item-store.sm` | storage | **Done (verified under `--liveness`):** passes `SM006`–`SM010`; no retry/error columns exist ([`D-SML6`](#D-SML6)). |
| 13 | `tools/tillr-land/schema/candidate-store.sm` | storage | **Done (verified under `--liveness`):** passes `SM006`–`SM010`; no retry/error columns exist ([`D-SML6`](#D-SML6)). |
| 14 | `tools/tillr-land/schema/landing-store.sm` | storage | **Done (verified under `--liveness`):** passes `SM006`–`SM010`; no retry/error columns exist ([`D-SML6`](#D-SML6)). |
| 15 | `tools/tillr-run/run/lane-store.sm` | storage | **Done (verified under `--liveness`):** passes `SM006`–`SM010`; no retry/error columns exist ([`D-SML6`](#D-SML6)). |
| 16 | `tools/tillr-run/run/run-store.sm` | storage | **Done (verified under `--liveness`):** passes `SM006`–`SM010`; no retry/error columns exist ([`D-SML6`](#D-SML6)). |

---

## 6. Decision Ledger

All entries below are **designer's decisions**, which the owner may overturn.

| ID | Decision | Rationale & rejected alternatives | Date |
| :--- | :--- | :--- | :--- |
| <a id="D-SML1"></a>`D-SML1` | **Extend the standalone zero-dependency `.sm` DSL in `tools/statemap` ([D-SM2](../reference/statemap.md#D-SM2)).** | Keeps liveness, lock, bounded-retry, and non-retryable-error invariants in the same single-source-of-truth spec that drives Go/SQLite codegen and Markdown export, with zero third-party dependencies. **Rejected:** a separate sidecar YAML/JSON liveness config that drifts from `.sm`. | 2026-12-09, designer |
| <a id="D-SML2"></a>`D-SML2` | **Declare lock ownership on states (`locks=<resource>`), not on transitions.** | Lock ownership is a property of being in a state (such as `landing_claimed` or `leased`). Modeling it on states makes `SM007` a direct graph check over state attributes without path-sensitive lock-acquire/release pairing. **Rejected:** `acquire`/`release` annotations on transitions (fragile across branching paths). | 2026-12-09, designer |
| <a id="D-SML3"></a>`D-SML3` | **Declare error classes at machine scope (`error <name> non_retryable escalate=<state>`) and evaluate them before retry guards in `Step()`.** | Centralizes which errors cannot be retried, lets `SM009` verify coverage across every lock-holding/retryable state, and guarantees `Step()` cannot fall through into a retry branch on `ReasonTrunkRewritten`. **Rejected:** ad-hoc guard naming conventions (invisible to static checks). | 2026-12-09, designer |
| <a id="D-SML4"></a>`D-SML4` | **Enforce `bounded <counter> max=<N> escalate=<state>` in both static checks (`SM008`) and generated Go/SQLite code (extending [D-SM3](../reference/statemap.md#D-SM3)).** | Closes the gap where `parser.go` accepted `bounded` while `codegen.go` and `sql.go` ignored it. Typing `<counter>` against event inputs or `retry_column` makes retry exhaustion compile-time and runtime enforced. **Rejected:** static-only `bounded` annotations without codegen enforcement. | 2026-12-09, designer |
| <a id="D-SML5"></a>`D-SML5` | **Detect livelocks statically via Tarjan's SCC algorithm (`SM006`).** | Reuses `tarjanSCC` already in `tools/statemap/check/check.go`, runs in linear time (`O(V+E)`), and fits inside the 500 ms `statemap` fast gate budget. **Rejected:** external TLA+/Spin model checking (adds heavy non-Go dependencies and slow CI). | 2026-12-09, designer |
| <a id="D-SML6"></a>`D-SML6` | **Keep SQLite retry and non-retryable triggers opt-in via `retry_column` and `error_column`.** | Existing storage-mode specs generate byte-identical SQLite DDL until they opt into retry or error columns, avoiding unnecessary schema migrations on tables that do not retry. **Rejected:** forcing a synthetic `retry_count` column onto every storage table. | 2026-12-09, designer |
| <a id="D-SML7"></a>`D-SML7` | **Gate strict witness-bypass rejection (`SM010`) behind `--liveness` until the 15-spec retrofit (`sml-6`) lands.** | Lets `sml-1` through `sml-5` land incrementally with a green `statemap` gate while existing specs still use prose `witness` strings, then flips `--liveness` on repo-wide in `sml-6`. **Rejected:** breaking all 15 specs in `sml-2` in a single big-bang commit. **Built:** `--liveness` is enabled in `tools/gate/checks/statemap.json` (`e683fdfe`). | 2026-12-09, designer |
| <a id="D-SML8"></a>`D-SML8` | **Close task `sml-6` as satisfied by landed work; withdraw its `locks=lane_lock` and `bounded` requirements for `candidate-landing.sm`.** | A build worker on `sml-6` reported on 2026-12-16 that its criterion `c2` could not be met. Two of its parts are already on `main`: `state candidate_held terminal held` and `error trunk_rewritten non_retryable escalate=candidate_held` (`3258c16f`, covered by `TestResolveLandOutcomeHoldsBeforeGuards` in `tools/tillr-drain/internal/candland/candland_test.go`). The other two parts contradict the tree. First, `SM007` in `tools/statemap/check/liveness.go` reports `lock-holding state %q requires a timed wait escalating to a lock-free state` for any `locks=` state that is not a timed `wait`. `candidate_landing_routing` has no `wait` state because each landing attempt ends at a terminal conflict handoff (`dba1f548`), and the `split_parent_completion` wait states do not hold `lane_lock`. Second, neither subsystem has a production retry counter. The split cycles are progress-checked, not bounded: the structured witnesses `RefusalSeq > prev` and `PartCount > prev` (`7010acfa`) prove that each refusal or extension transition makes strict progress, and the `split_parent_completion` rationale in `candidate-landing.sm` states that a refusal settles a distinct active run with a new event sequence, not a bound on future attempts. Criteria `c1` and `c3` (every spec passes `--liveness`, and the gate runs it) are met by `e683fdfe`. `lane_lock` ownership moves to `lane-lease.sm` in `sml-8`, and the remaining `held` and `locks=` annotations move to `sml-7`. **Rejected:** adding a synthetic `wait` state or retry counter to `candidate-landing.sm` that production code does not have; relaxing `SM007` so non-wait states may declare `locks=`. | 2026-12-18, designer |

---

## 7. Build Order

The [companion implementation plan](./statemap-liveness-plan.md) records the landed baseline and stages the two remaining sequential single-commit tasks (`sml-7` and `sml-8`), with zero open-question waits:

**Landed on `main` (verified at `da0075b28e9f`):**

1. **`sml-1` (`68e92c94`):** `.sm` AST and parser extensions (`locks=`, `held`, `error ... non_retryable`, `on_error`, `error_field`, `escalate_effect`, `retry_column`, `error_column`) in `tools/statemap/spec`.
2. **`sml-2` (`ece59498`):** Static liveness, lock, bounded-retry, and non-retryable-error rules (`SM006`–`SM010`) in `tools/statemap/check`.
3. **`sml-3` (`bf86d475`):** Go router codegen extensions (`IsHeld()`, `HeldLocks()`, `ErrorClass`, non-retryable precedence and runtime `bounded` escalation in `Step()`) in `tools/statemap/codegen/codegen.go`.
4. **`sml-4` (`ac51bdf2`):** SQLite DDL/trigger codegen extensions (`retry_column` `CHECK`/trigger and `error_column` non-retryable trigger) in `tools/statemap/codegen/sql.go`.
5. **`sml-5` (`c466e49d`, `dea0b38d`):** Markdown exporter (`tools/statemap/export`), repo verifier (`tools/statemap/verify`), and CLI wiring (`tools/statemap/cmd/statemap`, `tools/statemap/cmd/statemap-repo-check`) for `--liveness` and new annotations.
6. **`sml-6`, closed by [`D-SML8`](#D-SML8) (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`):** `TILLR-34` non-retryable trunk refusal routing and structured split witnesses in `candidate-landing.sm`, cycle cleanup in `heavy-proof.sm`, and `--liveness` enforcement in `tools/gate/checks/statemap.json`.

**Remaining build tasks before advancing to `stage: BUILT`:**

7. **`sml-7`:** Retrofit `locks=`, `held`, and `on_error` metadata and runtime tests across `candidate-landing.sm` (`split_held`), `alert-triage.sm` (`claimed`, `escalated`), `heavy-proof.sm` (`running`, `faulted`), `roll-lifecycle.sm` (`failed`), and `hold-lifecycle.sm` (fault-held states and non-retryable `raise_fault` errors).
8. **`sml-8`:** Model `lane_lock` ownership (`leased` as timed `wait ... locks=lane_lock`) and structured monotonic `LeaseEpoch > prev` witness enforcement in `lane-lease.sm`, `TxHandlers`, and drain callers.
