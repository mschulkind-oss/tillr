---
title: "statemap liveness, bounded-retry, and non-retryable-error checks"
status: accepted
stage: DECIDED
updated: 2026-12-26
planning-actions: none
next: "Build the automatic-recovery rules (SM011-SM013), then close the nine parked fault states"
depends-on:
  - ../reference/statemap.md
  - tillr-state-machines.md
summary: "Two layers. Decided 2026-12-25 and not built: typed state roles and transition triggers, an automatic-only reachability check (SM011-SM013), and an automatic way out of the nine fault states that only an operator or a shutdown can leave today (section 8). Built: the first layer, which extends tools/statemap (.sm DSL, statemap check rules SM006–SM010, and Go + SQLite codegen) to express and statically verify liveness, lock-holding bounds, typed bounded retries, and non-retryable error escalation so unbounded retry loops like  (ReasonTrunkRewritten spinning while holding a lane lock) are caught before code lands, and retrofits runtime lock, held-sink, non-retryable error, and monotonic LeaseEpoch enforcement across tillr's 16 tracked .sm specs. All slices of that first layer (sml-1–sml-8, with sml-6 closed by D-SML8) have landed on main."
---

# `statemap`: liveness, bounded-retry, and non-retryable-error checks

**Companion plan:** [`statemap-liveness-plan.md`](./statemap-liveness-plan.md)
**Reads with:** [`statemap.md`](../reference/statemap.md) (baseline `.sm` DSL, `SM001`–`SM005`, Go router and Markdown export) and [`tillr-state-machines.md`](./tillr-state-machines.md) (SQLite entity-table enforcement)
**Needs your ruling:** None.
**Status:** 2026-12-25. Two layers, one built.

- **Not built:** the automatic-recovery layer in [section 8](#8-every-fault-state-needs-an-automatic-way-out) (`SM011`–`SM013` and the exits for nine parked fault states), decided in [`D-SML9`](#D-SML9) through [`D-SML14`](#D-SML14). Start there.
- **Built:** everything in sections 2 to 5, as described next.

**First layer:** Built on `main` (verified at `14f465328c52`, 2026-12-19). Core `tools/statemap` support (`sml-1`–`sml-5`: `68e92c94`, `ece59498`, `bf86d475`, `ac51bdf2`, `c466e49d`, `dea0b38d`), the `--liveness` gate plus initial `candland`/`heavy` fixes (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`, closing task `sml-6` under [`D-SML8`](#D-SML8)), and the two remaining runtime-enforcement slices (`sml-7`: `ff16bf2b`; `sml-8`: `cc533acc`) have all landed on `main`. No build work remains in that layer. All decisions [`D-SML1`](#D-SML1) through [`D-SML14`](#D-SML14) are designer's decisions open to owner overturn; zero open questions remain.

---

## 1. Problem and Motivation

After migrating 15 state machines under `tools/` to `.sm` specs (7 router-mode and 8 storage-mode specs), a live production bug (``, fixed in commit `59f29bba2008`) exposed a class of liveness defects that `SM001`–`SM005` do not catch.

When `tools/tillr-land/land/landing.go` refused a landing with `ResultRefused` and `ReasonTrunkRewritten` (`"trunk-rewritten"`), `(*Loop).landCandidate` in `tools/tillr-drain/drain/loop.go` returned `errTrunkRewritten` whenever `readTrunkHistory` reported `h.Lost == ""` instead of calling `holdItemFault`. On each subsequent tick, `(*Loop).findLandableCandidates` (`func (l *Loop) findLandableCandidates(ctx context.Context) ([]gateland.LandCandidate, error)`) and `(*Loop).claimCandidateLand` (`func (l *Loop) claimCandidateLand(ctx context.Context, itemID, runID string, at time.Time) (landClaim, error)`) in `tools/tillr-drain/drain/judge_landing.go` re-selected and re-claimed the same gated candidate. Because `ReasonTrunkRewritten` is non-retryable, the item spun in an unbounded retry loop while holding a lane lock instead of transitioning directly to a `held` state.

### Five blind spots verified at initial survey (`713ba5c4cde0`)

Inspecting `tools/statemap` and all 15 tracked `.sm` specs at `713ba5c4cde0` (2026-12-09) confirmed five structural gaps (gaps 1–4 closed in `tools/statemap` by `68e92c94`, `ece59498`, `bf86d475`, `ac51bdf2`, and `c466e49d`; gap 5's runtime retrofit completed across `3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`, `ff16bf2b`, and `cc533acc`):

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

### 2.4 Concrete example: catching `` statically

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

`SM006`–`SM010` are live in `tools/statemap/check/liveness.go` (`ece59498`), and `tools/gate/checks/statemap.json` invokes `./cmd/statemap-repo-check --liveness` (`e683fdfe`). Tasks `sml-7` (`ff16bf2b`) and `sml-8` (`cc533acc`) landed the honest `locks=`, `held`, `on_error`, and structured monotonic witness (`LeaseEpoch > prev`) annotations across the router specs while keeping `go run -C tools/statemap ./cmd/statemap-repo-check --liveness` green on every commit.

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

Every tracked `.sm` spec under `tools/` (8 router-mode, 8 storage-mode) is accounted for below. Earlier 2026-12-14 commits (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`) enabled `--liveness` in `tools/gate/checks/statemap.json` and completed the `` non-retryable routing in `candland`, while exposing places where the initial 2026-12-09 plan assumed wait states or retry loops that do not exist in production code; `sml-7` (`ff16bf2b`) and `sml-8` (`cc533acc`) then completed the remaining runtime-enforcement retrofit:

- **`candidate-landing.sm` conflict handoff (`dba1f548`) and split progress (`7010acfa`):** Each landing attempt ends at conflict handoff (`candidate_early_conflict_pending` and `candidate_final_conflict_pending` are `terminal`), and split extensions enforce monotonic progress (`PartCount > prev`, `RefusalSeq > prev`) rather than a fixed retry counter. This design does **not** add fictitious wait states or artificial `bounded` retry counts to `candidate-landing.sm`; `lane_lock` ownership lives in `lane-lease.sm` (`cc533acc`), and `(*Loop).landCandidate` already releases the lane lock on `StateCandidateHeld` (verified by `TestTrunkRewrittenRefusalStopsRetryingStepLandAndReleasesLaneLock` in `tools/tillr-drain/drain/trunk_history_test.go`).
- **Honest `bounded` scope:** `tools/statemap` statically verifies (`SM008`) and generates Go (`in.<Counter> >= <N>`) and SQLite (`retry_column` `CHECK` + `BEFORE UPDATE` trigger) enforcement for `bounded` transitions (`68e92c94`–`ac51bdf2`), ready for any router or storage spec whose production logic enforces a fixed retry ceiling. None of the 16 existing specs use an in-router retry counter today, so no synthetic retry ceilings are fabricated onto specs that model single-attempt handoffs or monotonic witnesses.
- **Task `sml-6` is closed, not rebuilt ([`D-SML8`](#D-SML8)):** its spec-wide `--liveness` pass and gate activation are on `main`, its `candidate-landing.sm` `held` and `non_retryable` requirements are on `main`, and its `locks=lane_lock` and `bounded` requirements for `candidate-landing.sm` are withdrawn. The remaining annotations landed in `sml-7` (`ff16bf2b`) and `sml-8` (`cc533acc`).

| # | Spec path | Mode | Status on `main` (`14f465328c52`) |
| :--- | :--- | :--- | :--- |
| 1 | `tools/tillr-drain/internal/candland/candidate-landing.sm` | router | **Done** (`3258c16f`, `dba1f548`, `7010acfa`, `ff16bf2b`): `trunk_rewritten` and `trunk_worktree_uncommitted` `non_retryable` errors, `candidate_held` and `split_held` marked `held`, `error_field LandReason`, terminal conflict handoff states, and structured split witnesses (`PartCount > prev`, `RefusalSeq > prev`). |
| 2 | `tools/tillr-drain/internal/lanelease/lane-lease.sm` | router | **Done** (`cc533acc`): `state leased wait owner=drain timeout=30m escalate=free locks=lane_lock`, `LeaseEpoch int64` on all 9 cyclic event inputs, all 24 prose `witness "lease_epoch_incremented"` edges replaced with structured `witness "LeaseEpoch > prev"`, and `in.LeaseEpoch > h.Epoch` enforced in `TxHandlers`. |
| 3 | `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm` | router | **Done** (`ff16bf2b`): `transient_fault_held`, `candidate_fault_held`, `triage_fault_held`, and `non_retryable_fault_held` marked `held`; `error_field FaultReason` on `raise_fault` with `non_retryable` `error` classes (`exec_setup_refused`, `preserve_failed`, `decision_collision`, `host_boundary_violation`) escalating to `non_retryable_fault_held` before ordinary guards (keeping `IsNonRetryableFaultReason` as fallback). |
| 4 | `tools/tillr-drain/internal/alertrouting/alert-triage.sm` | router | **Done** (`ff16bf2b`): `locks=triage_claim` on `claimed` (`wait owner=seat:triage timeout=15m escalate=escalated`) and `escalated` marked `held`. |
| 5 | `tools/tillr-roll/roll/roll-lifecycle.sm` | router | **Done** (`ff16bf2b`): `failed` marked `held`. |
| 6 | `tools/tillr/heavy/heavy-proof.sm` | router | **Done** (`3c9427aa`, `ff16bf2b`): 7 unsupported cycle edges removed; `locks=heavy_lock,heavy_running_lock` on `running` (`wait owner=drain timeout=30m escalate=faulted`, matching its existing rationale) and `faulted` marked `held`. |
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
| <a id="D-SML8"></a>`D-SML8` | **Close task `sml-6` as satisfied by landed work; withdraw its `locks=lane_lock` and `bounded` requirements for `candidate-landing.sm`.** | A build worker on `sml-6` reported on 2026-12-16 that its criterion `c2` could not be met. Two of its parts are already on `main`: `state candidate_held terminal held` and `error trunk_rewritten non_retryable escalate=candidate_held` (`3258c16f`, covered by `TestResolveLandOutcomeHoldsBeforeGuards` in `tools/tillr-drain/internal/candland/candland_test.go`). The other two parts contradict the tree. First, `SM007` in `tools/statemap/check/liveness.go` reports `lock-holding state %q requires a timed wait escalating to a lock-free state` for any `locks=` state that is not a timed `wait`. `candidate_landing_routing` has no `wait` state because each landing attempt ends at a terminal conflict handoff (`dba1f548`), and the `split_parent_completion` wait states do not hold `lane_lock`. Second, neither subsystem has a production retry counter. The split cycles are progress-checked, not bounded: the structured witnesses `RefusalSeq > prev` and `PartCount > prev` (`7010acfa`) prove that each refusal or extension transition makes strict progress, and the `split_parent_completion` rationale in `candidate-landing.sm` states that a refusal settles a distinct active run with a new event sequence, not a bound on future attempts. Criteria `c1` and `c3` (every spec passes `--liveness`, and the gate runs it) are met by `e683fdfe`. `lane_lock` ownership moves to `lane-lease.sm` in `sml-8`, and the remaining `held` and `locks=` annotations move to `sml-7`. **Rejected:** adding a synthetic `wait` state or retry counter to `candidate-landing.sm` that production code does not have; relaxing `SM007` so non-wait states may declare `locks=`. **Built:** `sml-7` (`ff16bf2b`) and `sml-8` (`cc533acc`) landed on `main`. | 2026-12-18, designer |
| <a id="D-SML9"></a>`D-SML9` | **Give each state a typed role: `role=operational`, `fault`, `owner-decision`, `idle`, `projection` or `storage-view` ([section 8.2](#82-state-roles)).** A non-terminal `held` or `human_wait` state must name its role. `owner-decision` is legal only on a `human_wait` state owned by `owner`, and `idle` is illegal on a held state. | The check must know which stops are failures. **Rejected:** inferring a fault from `held` alone (`retry_refused` is a fault and is not `held`; `owner_wait` is a wait and is not a fault); a silent default on held states, which would let a new parked fault pass unnoticed. **Not built.** | 2026-12-25, designer, from an operator request |
| <a id="D-SML10"></a>`D-SML10` | **Map each actor to a trigger (`automatic`, `manual`, `shutdown`, `observation`) in the spec, with a per-transition override ([section 8.3](#83-transition-triggers)).** An actor with no mapping is an error. | `statemap` is a general tool and must not know the names `drain` or `operator`. The override is needed because one actor performs different kinds: `drain` both retries and shuts down. **Rejected:** a hard-coded actor list in the checker; a trigger on every transition with no actor default (the specs would repeat it on each edge). **Not built.** | 2026-12-25, designer, from an operator request |
| <a id="D-SML11"></a>`D-SML11` | **Check recovery on automatic edges only, and require an assured exit from every fault (`SM011`–`SM013`, [section 8.5](#85-three-rules)).** Reachability alone is not enough: a fault whose automatic exits are all guarded fails. | A guarded retry that may never become true parks the state as surely as no edge. **Rejected:** changing `SM006` in place (it would redden specs before their exits exist); proving guards exhaustive (guards are opaque Go predicates). Rules switch on per machine, then for all, the staging [`D-SML7`](#D-SML7) used. **Not built.** | 2026-12-25, designer, from an operator request |
| <a id="D-SML12"></a>`D-SML12` | **Admit investigations through the drain's existing hold-defect transaction and item store; add no store or table ([section 8.6](#86-admitting-an-investigation)).** Committed means the fault, the open investigation item, the hold and the `blocked_by` edge were written in one transaction. Anything less is failed and is retried on the next pass. | `appendItemFaultTx` already files or joins a deduplicated item in the fault's own transaction, but it drops a filing error and records the fault unlinked. **Rejected:** a separate investigations table (a second record of the same wait); counting an attempted filing as progress. **Not built.** | 2026-12-25, designer, from an operator request |
| <a id="D-SML13"></a>`D-SML13` | **Close all nine parked states with the exits in [section 8.7](#87-the-exit-for-each-parked-state); none becomes an owner decision.** A stale-base investigation goes to the `mechanic` seat, which may run the guarded `restage-lane` command of [`D-OD22`](./operator-decisions-inside-tillr.md#D-OD22) under its own name. The loop restages only a clean lane whose work is saved ([operating ruling 3.11](../reference/operating-rulings.md#311-narrow-automatic-stale-base-restaging), a later owner ruling). | Operating rulings [1.1, 1.9 and 3.6](../reference/operating-rulings.md) already require machinery holds to be settled inside tillr. **Rejected:** relabeling a state `owner-decision`; having the drain restage a stale lane whose work is not proved saved, which `D-OD22` rejects; acknowledging a refused retry on the operator's behalf. **Not built.** | 2026-12-25, designer, from an operator request |
| <a id="D-SML14"></a>`D-SML14` | **Reject any automatic cycle that cannot reach a goal, including a self-loop, and mark true resting states `idle` ([section 8.5](#85-three-rules)).** | A state that re-evaluates itself forever is parked while looking busy. The heavy-proof watermark and green-ref states cycle by design, so their resting states are declared goals instead of being exempted by name. **Rejected:** accepting a prose `witness` as proof of progress (it is what lets `evaluate_plan` self-loops pass today). **Not built.** | 2026-12-25, designer, from an operator request |

---

## 7. Build Order

The automatic-recovery layer is the remaining work; its order is in [section 8.8](#88-build-order-and-what-done-looks-like). Every task of the first layer has landed on `main` (verified at `14f465328c52`, 2026-12-19):

1. **`sml-1` (`68e92c94`):** `.sm` AST and parser extensions (`locks=`, `held`, `error ... non_retryable`, `on_error`, `error_field`, `escalate_effect`, `retry_column`, `error_column`) in `tools/statemap/spec`.
2. **`sml-2` (`ece59498`):** Static liveness, lock, bounded-retry, and non-retryable-error rules (`SM006`–`SM010`) in `tools/statemap/check`.
3. **`sml-3` (`bf86d475`):** Go router codegen extensions (`IsHeld()`, `HeldLocks()`, `ErrorClass`, non-retryable precedence and runtime `bounded` escalation in `Step()`) in `tools/statemap/codegen/codegen.go`.
4. **`sml-4` (`ac51bdf2`):** SQLite DDL/trigger codegen extensions (`retry_column` `CHECK`/trigger and `error_column` non-retryable trigger) in `tools/statemap/codegen/sql.go`.
5. **`sml-5` (`c466e49d`, `dea0b38d`):** Markdown exporter (`tools/statemap/export`), repo verifier (`tools/statemap/verify`), and CLI wiring (`tools/statemap/cmd/statemap`, `tools/statemap/cmd/statemap-repo-check`) for `--liveness` and new annotations.
6. **`sml-6`, closed by [`D-SML8`](#D-SML8) (`3258c16f`, `dba1f548`, `7010acfa`, `3c9427aa`, `e683fdfe`):** `` non-retryable trunk refusal routing and structured split witnesses in `candidate-landing.sm`, cycle cleanup in `heavy-proof.sm`, and `--liveness` enforcement in `tools/gate/checks/statemap.json`.
7. **`sml-7` (`ff16bf2b`):** Retrofitted `locks=`, `held`, and `on_error` metadata and runtime tests across `candidate-landing.sm` (`split_held`), `alert-triage.sm` (`claimed`, `escalated`), `heavy-proof.sm` (`running`, `faulted`), `roll-lifecycle.sm` (`failed`), and `hold-lifecycle.sm` (fault-held states and non-retryable `raise_fault` errors).
8. **`sml-8` (`cc533acc`):** Modeled `lane_lock` ownership (`leased` as timed `wait ... locks=lane_lock`) and structured monotonic `LeaseEpoch > prev` witness enforcement in `lane-lease.sm`, `TxHandlers`, and drain callers.

---

## 8. Every fault state needs an automatic way out

*Designer's decisions ([`D-SML9`](#D-SML9) to [`D-SML14`](#D-SML14)), from an operator request; not owner rulings. Nothing in this section is built. Tree facts were read at `b147968a` on 2026-12-25.*

### 8.1 Nine fault states pass today and never move

`checkLiveness` in `tools/statemap/check/liveness.go` walks every edge, so an edge that only an operator can fire counts as a way out. It also treats `human_wait` as a goal. Nine non-terminal fault states pass on those terms and then wait forever when nobody acts:

| Spec | State | The only exits that leave the state today |
| :--- | :--- | :--- |
| `hold-lifecycle.sm` | `triage_fault_held` | `authorize_retry`, `authorize_regate`, `clear_fault`, all by `operator` |
| `hold-lifecycle.sm` | `stale_base_fault_held` | `authorize_retry`, `clear_fault`, both by `operator` |
| `hold-lifecycle.sm` | `non_retryable_fault_held` | `clear_fault` by `operator` |
| `hold-lifecycle.sm` | `retry_refused` | `authorize_retry` by `operator` |
| `run-recovery.sm` | `escalate_whale` | `recover` by `operator` |
| `run-recovery.sm` | `run_link_missing_held` | `recover` by `operator` |
| `run-recovery.sm` | `run_unjudged_held` | `recover` by `operator` |
| `run-recovery.sm` | `repeating_call_held` | `recover` by `operator` |
| `heavy-proof.sm` | `faulted` | `retire_lifecycle`, which is shutdown |

None of the nine is the owner's decision. [Operating rulings](../reference/operating-rulings.md) 1.1, 1.9 and 3.6 require machinery holds to be settled inside tillr, send tripped breakers to the whale and not the owner, and require an executable handler for every non-terminal state.

**Scope.** The check stays within one machine. It does not prove that an investigation item itself finishes; that item runs under its own machines. A state marked `terminal held` has finished its machine and is outside this rule. The `needs-owner` allowlist, the hold-rule state names and the regression guards in [Milestone 2](../roadmap.md#milestone-2--statemap-law-closed-needs-owner-contract--5-whys-ratchet) are separate work.

### 8.2 State roles

A **role** *(coined here)* says what a state means for recovery. It is not the state's owner and does not say who acts. It is an attribute on the `state` header, `role=<name>`:

| Role | Meaning | Goal of the check? | Legal where |
| :--- | :--- | :--- | :--- |
| `operational` | Work is under way or waiting on something other than a person's decision | No | Router; the default for a state that is not `held` or `human_wait` |
| `fault` | Something failed and the machine has stopped normal progress | No | Router |
| `owner-decision` | Only the owner can choose | Yes for `SM013`; never for a fault under `SM012` | Router, on `human_wait` with `owner=owner` |
| `idle` | At rest, and this machine owes no work | Yes | Router; never on a `held` or `human_wait` state |
| `projection` | A read-only view of facts held elsewhere | Exempt | Router, when every edge into the state is an `observation` |
| `storage-view` | A stored column value whose recovery belongs to a router | Exempt | Storage mode only, where it is the default and the only role |

- **No silent default on a stop.** A non-terminal `held` or `human_wait` state in a router must name its role.
- **Terminal states take no role.** A terminal state is a goal, except that `terminal held` does not count as recovery from a fault.
- **An unknown or repeated role is a parse error**, like any unknown state attribute today.

### 8.3 Transition triggers

A **trigger** *(coined here)* says what makes a transition fire. It is not the event name.

| Trigger | Fires because | In the automatic graph? |
| :--- | :--- | :--- |
| `automatic` | A running program takes the step without a person | Yes |
| `manual` | A person, or the whale, chooses to act | No |
| `shutdown` | The process or lifecycle is being retired | No |
| `observation` | Something reads or re-evaluates state and changes nothing | No |

A top-level `actor` stanza maps each actor name to a trigger. A `trigger` line inside a transition overrides it:

```text
actor drain    trigger=automatic
actor operator trigger=manual
actor view     trigger=observation

  from faulted on retire_lifecycle -> retired
    effect  RetireLifecycle
    actor   drain
    trigger shutdown
```

- Actors that are dispatched programs (`drain`, `roller`, `evaluator`, `hold_mover` and every `seat:*`) are `automatic`. `operator`, `whale` and `owner` are `manual`. `view` is `observation`.
- Every actor used in the machine needs exactly one mapping. A transition with no actor needs its own `trigger` line.
- A `wait` state's timeout edge is `automatic`. A `bounded` escalation has the trigger of the transition it belongs to.
- In `hold-lifecycle.sm`, `explain_status` and the `evaluate_plan` self-loops become `observation`. The `evaluate_plan` edges into and on `retry_refused` name `operator` today although the planner takes them; their actor becomes `drain`.

### 8.4 Admission edges

An **investigation** *(coined here)* is an ordinary queue item that finds and removes the cause of a fault. **Admission** *(coined here)* is filing that item, or joining one already open for the same cause, and tying the faulted work to it. An alert or a log line is not an admission.

The spec writes both outcomes as two transitions on one event:

```text
  from triage_fault_held on admit_investigation -> investigating
    guard     InvestigationCommitted
    actor     drain
    admission committed

  from triage_fault_held on admit_investigation -> triage_fault_held
    guard     InvestigationNotCommitted
    actor     drain
    admission failed
    witness   "admission_retried_next_pass"
```

- **`committed`** is the durable outcome of [section 8.6](#86-admitting-an-investigation). It is evidence of recovery only when its `failed` partner is present.
- **`failed`** must be an automatic self-loop. It never counts as progress.
- A pair is exactly one of each on the same state and event, with no third transition on that event.

### 8.5 Three rules

The **automatic graph** *(coined here)* holds only the edges whose trigger is `automatic`. Edges marked `admission failed` are left out. Walking it backward from its goals finds every state that can recover without a person.

An **assured exit** *(coined here)* is an automatic way out that does not depend on a condition that may never hold. It is one of these, and nothing else:

- an automatic transition to another state with no `guard` and no `on_error`, alone on its event;
- the timeout edge of a `wait` state;
- a complete admission pair.

| Rule | Fails when |
| :--- | :--- |
| `SM011` **declarations** | A role, actor mapping, trigger or admission breaks a rule in [section 8.2](#82-state-roles), [section 8.3](#83-transition-triggers) or [section 8.4](#84-admission-edges). |
| `SM012` **fault recovery** | A `fault` state has no assured exit, or no assured exit leads to recovery in the automatic graph. Recovery is an `idle` state, a `terminal` state that is not `held`, or a committed admission edge. An `owner-decision` state is not recovery. |
| `SM013` **closed automatic cycle** | An `operational` state cannot reach a goal in the automatic graph. Goals are `terminal`, `idle` and `owner-decision` states. A state left with only self-loops, a closed group of states, and a state with no automatic exit all fail, and the finding lists the states in the cycle. |

`SM012` messages say which case was found, because the fix differs: only manual exits, only shutdown exits, only self-loops, a conditional retry without a fallback, or an admission with no failed partner.

`SM013` also covers a mislabeled fault. A state wrongly marked `operational` still needs an automatic route to a goal; it escapes only the assured-exit test. The required role on held states is what prevents that mislabeling for real holds.

**Switching on.** The rules run only under `--liveness`. A router is checked once it has an `actor` stanza. The last build part removes that condition, so a router with no `actor` stanza then fails `SM011`. `SM001` to `SM010` do not change. Storage specs need no edits.

### 8.6 Admitting an investigation

**One path, one writer.** The drain admits, using the transaction it already uses to file a defect for a routine hold: `appendItemFaultTx` in `tools/tillr-drain/drain/item_fault.go`. That code files or joins an item by a deduplication key, records the fault with the item that clears it, and adds the `blocked_by` edge. The investigation therefore lives in the item store. Today that code covers a short list of reasons, runs only in a repository that holds the drain's source, and records the fault without an investigation when filing fails.

**Committed** means one store transaction wrote all four of these:

1. the active fault, naming the investigation as what clears it;
2. the investigation item, open, either created or joined;
3. the hold on the faulted item, with `drain` as its mover;
4. the `blocked_by` edge from the faulted item to the investigation.

**Failed** means any one of them was not written, including a `blocked_by` edge that was silently skipped. The transaction rolls back. The fault is then recorded without a link, the error is reported, and the state stays where it is. The next pass tries again, so there is no separate timer or retry count.

The decision and the write are separate. A pure function takes the fault, the open items and the deduplication key and returns *create*, *join* or *already linked*. The transaction applies it. The router then steps on what the transaction returned, never on the attempt. A crash after the commit is harmless, because the state is read from the linked rows.

| Case | What happens |
| :--- | :--- |
| Two items fault for the same cause | The second joins the open investigation. Store write transactions run one at a time. |
| Joining would make a `blocked_by` cycle | A new investigation is created, keyed by the cause and the faulted item. |
| The reason has its own automatic recovery (an owed retry, a closed-backend probe) | That recovery goes first. For `infrastructure-repeat`, while the recorded failure's backend is closed according to `ReadInfrastructureClosedFrom` in `tools/tillr-drain/internal/planner/backend_availability.go` (projected from recorded `backend_outcomes` and probe events, bridged by `readInfrastructureClosedFrom` in `tools/tillr-drain/drain/planner_bridge.go` and called by `recoveredInfrastructureClears` in `tools/tillr-drain/drain/infrastructure_hold.go`), a `D-OD21` probe is pending and admission waits; admission follows on the first pass after `releaseRecoveredInfrastructureRepeatFaults` where the backend is open and no qualifying recovery cleared the fault. |
| The repository does not hold the drain's source | The investigation goes to the `mechanic` seat, not to `build`. |
| The faulted item is itself a repair or investigation item | It joins one shared investigation for the `design` seat. A fault on that shared item records the trunk tip and drain binary it failed on, and is released when either changes. |
| Faults already open when this ships | The next pass admits them. No migration is needed. |

**Settlement.** The sweep that clears faults from finished items (`Sweep` in `tools/tillr-drain/internal/itemfaultclear`) releases the fault when the investigation reaches any terminal state. Today a requested item that is closed without landing does not release it. A landed fix to the drain still waits for the binary roll first.

**Early clearance and retry supersession** *(designer's decision, open to owner overturn).* The `blocked_by` edge written by admission represents the active fault's clearing fact, not an independent dependency.

- **Clearing an admitted fault early removes its fault-owned edge and hold.** Whenever any path clears an active item-fact fault before `Sweep` settles it — manual `ClearItemFault` / `ClearItemFaultHoldBy`, `AuthorizeRetry`, `restage-lane`, or local automatic recovery (`releaseMissingWorktreePreserveFaults`, `releasePreUpgradeSettleFaults`, `releaseRecoveredInfrastructureRepeatFaults`) — `ClearItemFaultWithTx` in `tools/tillr-drain/internal/runhistory/item_fault.go` removes the fault-owned `blocked_by` edge `(f.ItemID, f.ClearItem)` from `item_edges` in the same transaction and clears active `item-fault` holds using each hold's recorded `authorized_mover` (handling both `"drain"`-authorized admitted holds and legacy `"operator"`-authorized holds, because `item.ClearHold` enforces exact mover equality). Leaving the edge behind would block the manual or recovery exits required by [section 8.7](#87-the-exit-for-each-parked-state) and permanently orphan the edge once the fault is no longer active for `Sweep` to scan. The investigation item itself stays open in the queue to diagnose the underlying cause, and any other `blocked_by` edges on the item stay intact.
- **Planner precedence while active and when superseded by a retry.** While an admitted fault is active and not superseded, the planner holds the item under `fault.Reason` (evaluated ahead of dependency edges in `tools/tillr-drain/internal/planner/plan.go`), never replacing the fault reason with generic `blocked`. When an active unrefused `drain.retry` supersedes a transient or candidate fault in planning (`faultSuperseded`) before dispatch clears the fault, the planner excludes only that superseded fault's own `(fault.ClearItem, "blocked_by")` edge from dependency blocking so the retry plans, reports in `why`, and dispatches (clearing the fault and deleting the edge on dispatch); any other unsatisfied dependency edge still blocks.

**A returning fault.** If the cause is still there, the fault is raised again and admits a new investigation that names the previous one. The third investigation of one cause on one item goes to the `design` seat, matching the three-attempt ceiling in [operating ruling 1.8](../reference/operating-rulings.md).

**What an operator sees.** `tillr drain why` names the investigation a held item waits on, or the error from the last failed admission.

### 8.7 The exit for each parked state

Each machine that admits gains an `operational` state for the wait: `investigating` in `hold-lifecycle.sm` and `run-recovery.sm`, and `fault_investigating` in `heavy-proof.sm`. Each leaves by an unguarded automatic `settle_investigation`. Every manual edge that exists today stays, and is also legal from the waiting state, so the operator or whale can still act first.

| State | Automatic retry tried first | Assured exit | After settlement |
| :--- | :--- | :--- | :--- |
| `triage_fault_held` | None | Admission pair | `cleared` |
| `non_retryable_fault_held` | None | Admission pair | `cleared` |
| `stale_base_fault_held` | None | Admission pair, `mechanic` seat | `cleared`; see below |
| `retry_refused` | None | Withdraw the refused retry | `unheld`, with no investigation |
| `run_link_missing_held` | Existing self-heal retry | Admission pair | `generation_cleared` |
| `run_unjudged_held` | Existing self-heal retry | Admission pair | `generation_cleared` |
| `repeating_call_held` | None | Admission pair | `generation_cleared` |
| `escalate_whale` | None; the mechanic has already had its one turn | Admission pair, `design` seat, with the mechanic's diagnosis | `generation_cleared` |
| `faulted` (heavy proof) | A new trunk tip, or the one retry already owed | Admission pair | `fault_released`, a new `idle` state |

**Two more hold states need the same fallback.** `transient_fault_held` and `candidate_fault_held` are `held`, so they must be marked `fault`. Their only automatic exits are guarded on a retry an operator authorized, which `SM012` rejects. They get the same admission pair. For `infrastructure-repeat`, a backend that is closed and awaiting its probe counts as a pending recovery, so [`D-OD21`](./operator-decisions-inside-tillr.md#D-OD21) keeps first claim on that reason.

**Refused retry.** `retry_refused` means that a retry was authorized with an acknowledgment that does not match the run. The drain appends an event that withdraws that one authorization, and the planner ignores a withdrawn retry. If the operator has replaced it in the meantime, the withdrawal does nothing. The run is then judged on its own facts and takes its own path, such as `run_unjudged_held`. The drain never supplies the missing acknowledgment. The refusal text stays in the event.

**Stale base.** Clearing this fault alone does not repair the lane: the next pass finds the same stale base and raises it again. The drain repairs a clean lane whose work is saved, under [operating ruling 3.11](../reference/operating-rulings.md#311-narrow-automatic-stale-base-restaging). Every other stale-base lane is the investigation's job.

- **The `mechanic` seat gets the investigation.** It reads the saved work and the lane, then runs the acting form of `tillr-drain restage-lane` with the three commits it checked, naming itself with `--by`. This gives that seat one ability beyond the list in [its own design](./tillr-mechanic-escalation.md). Every check in [`D-OD22`](./operator-decisions-inside-tillr.md#D-OD22) still applies.
- **Why this fits `D-OD22`.** That decision has an operator start the command, and ruling 3.11 lets the loop start it only for a clean, saved lane. Its document also says that later owner rulings prevail where a row names the operator, and [operating ruling 1.1](../reference/operating-rulings.md) removes the operator as a routine mover. An agent assigned to the fault takes the step instead.
- **When the command succeeds,** it clears the fault and authorizes the retry through the existing `authorize_retry` edge. The later settlement then finds nothing to release.
- **When the command refuses,** the investigation deals with what the refusal names, such as uncommitted work, before it closes. If it closes with the base still stale, the next pass raises the fault again and admits a new investigation, under the returning-fault rule in [section 8.6](#86-admitting-an-investigation).

**Run recovery.** Settlement authorizes one fresh attempt by `drain` that cites the investigation. Attempts before it no longer count toward the breaker; otherwise the breaker would trip again at once. The self-heal retry keeps its present limits in `SelfHealInterruptedRuns`, and is written in the spec as a guarded edge beside the admission pair.

**Heavy proof.** The admission is written in the same transaction as the `drain.heavy-fault` event. It is keyed by the fault's cause and not by the tip, so later tips join it, and the `drain-heavy-fault` watch rule uses the same key so that its automatic item does not become a second one. Settlement resets the count of faults at that tip. While the investigation is open, a new trunk tip still gets its attempt.

The automatic retry and the settlement both lead to `fault_released` and not back to `unjudged`. The spec already says that every attempt begins at `unjudged` and that none starts from an earlier verdict, so an edge back would describe a cycle through the lock-holding `running` state that the runner does not have.

In the same spec, `retire_lifecycle` edges become `shutdown`. `green`, `red`, `unknown`, `superseded`, `wm_green` and `green_ref_at_tip` are `idle`. The first four are finished verdicts of one attempt, and the last two are the resting points of cycles that repeat by design. `unheld` is `idle` in `hold-lifecycle.sm`.

### 8.8 Build order and what done looks like

1. **Checker:** the syntax, the three rules, the generated and exported surfaces, and the unit tests. Nothing in the repository's specs changes, so the gate stays green.
2. **Hold lifecycle:** the shared admission path and the exits in `hold-lifecycle.sm`.
3. **Run recovery:** the exits in `run-recovery.sm`, using the admission path from part 2.
4. **Heavy proof:** the exit in `heavy-proof.sm`, using the same path. Parts 3 and 4 can land in either order.
5. **Enforcement:** annotate the other seven routers and make the declarations mandatory.

Each part changes a spec and the code that performs its new edges together, so no spec claims a recovery that the drain does not perform. The [plan](./statemap-liveness-plan.md) has the file map and traps.

It is done when:

- `statemap-repo-check --liveness --live-consumers` passes with every router declaring its actors, and fails if any of the nine exits is removed.
- A fault raised with no operator present ends in a settled investigation and a released item, in a test that uses the real store.
- With item filing made to fail, the fault stays open and unlinked, `tillr drain why` shows the error, and the next pass with filing restored admits it.
- No item is left held by a finished investigation.
