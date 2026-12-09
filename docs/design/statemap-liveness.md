---
title: "statemap liveness, bounded-retry, and non-retryable-error checks"
status: accepted
stage: DECIDED
updated: 2026-12-09
depends-on:
  - statemap.md
  - tillr-state-machines.md
summary: "Extends tools/statemap (.sm DSL, statemap check rules SM006–SM010, and Go + SQLite codegen) to express and statically verify liveness, lock-holding bounds, typed bounded retries, and non-retryable error escalation so unbounded retry loops like TILLR-34 (ReasonTrunkRewritten spinning while holding a lane lock) are caught before code lands, and specifies a retrofit slice across tillr's 15 existing .sm specs."
---

# `statemap`: liveness, bounded-retry, and non-retryable-error checks

**Companion plan:** [`statemap-liveness-plan.md`](./statemap-liveness-plan.md)
**Reads with:** [`statemap.md`](./statemap.md) (baseline `.sm` DSL, `SM001`–`SM005`, Go router and Markdown export) and [`tillr-state-machines.md`](./tillr-state-machines.md) (SQLite entity-table enforcement)
**Status:** Grounded against `HEAD` (`713ba5c4cde0`, 2026-12-09). All decisions [`D-SML1`](#D-SML1) through [`D-SML7`](#D-SML7) are designer decisions open to owner overturn; zero open questions block the six tasks in [`statemap-liveness-plan.md`](./statemap-liveness-plan.md).

---

## 1. Problem and Motivation

After migrating 15 state machines under `tools/` to `.sm` specs (7 router-mode and 8 storage-mode specs), a live production bug (`TILLR-34`, fixed in commit `59f29bba2008`) exposed a class of liveness defects that `SM001`–`SM005` do not catch.

When `tools/tillr-land/land/landing.go` refused a landing with `ResultRefused` and `ReasonTrunkRewritten` (`"trunk-rewritten"`), `(*Loop).landCandidate` in `tools/tillr-drain/drain/loop.go` returned `errTrunkRewritten` whenever `readTrunkHistory` reported `h.Lost == ""` instead of calling `holdItemFault`. On each subsequent tick, `(*Loop).findLandableCandidates` (`func (l *Loop) findLandableCandidates(ctx context.Context) ([]gateland.LandCandidate, error)`) and `(*Loop).claimCandidateLand` (`func (l *Loop) claimCandidateLand(ctx context.Context, itemID, runID string, at time.Time) (landClaim, error)`) in `tools/tillr-drain/drain/judge_landing.go` re-selected and re-claimed the same gated candidate. Because `ReasonTrunkRewritten` is non-retryable, the item spun in an unbounded retry loop while holding a lane lock instead of transitioning directly to a `held` state.

### Five blind spots verified on HEAD

Inspecting `tools/statemap` and all 15 tracked `.sm` specs at `713ba5c4cde0` (2026-12-09) confirms five structural gaps:

1. **No sink-SCC liveness check:** `check.Check` in `tools/statemap/check/check.go` verifies `SM001` (every non-terminal state has out-degree > 0) and `SM005` (every state is reachable from `initial`), but never checks backward reachability to a `terminal` or `human_wait` state. A non-terminal state trapped in a closed cycle (a livelock) passes `statemap check`.
2. **No lock-holding state semantics:** States that hold an external lock or lease (such as a claimed lane or landing claim) cannot declare resource ownership in `.sm`. Static verification cannot reject unbounded retries or missing lock-release escalation paths from lock-holding states.
3. **No first-class non-retryable error declarations:** Error reasons such as `ReasonTrunkRewritten` live as opaque strings inside hand-written Go guards (`IsLandHeld`, `IsLandRefused`). A `.sm` spec cannot declare that an error class is non-retryable or prove that matching transitions route directly to a `held` or `terminal` state.
4. **Parsed `bounded` metadata is ignored by codegen:** `tools/statemap/spec/parser.go` parses `bounded <counter> max=<N> escalate=<state>` into `Transition.Bounded`, and `tools/statemap/check/check.go` checks `Counter`, `Max`, and `Escalate`, **but neither Go nor SQLite codegen reads `tr.Bounded`**: `rg -n 'Bounded' tools/statemap/codegen/codegen.go tools/statemap/codegen/sql.go` returns exit `1` (zero matches) on 2026-12-09.
5. **Unchecked prose `witness` strings bypass `SM003`:** Across all 15 `.sm` specs (`fd -e sm . tools/ | sort`), `rg -n 'bounded ' tools/ --glob '*.sm'` finds zero `bounded` transition directives on 2026-12-09 (only one prose mention in a `rationale:` comment in `tools/tillr-drain/internal/candland/candidate-landing.sm`). Every retry or loop edge relies on an unvalidated free-form `witness "..."` string, so `statemap` cannot enforce an upper retry bound at spec time or runtime.

### Scope boundary

This design covers single-machine liveness, lock-holding bounds, typed bounded retries, and non-retryable error routing in `tools/statemap`, plus their retrofit onto `tillr`'s 15 existing `.sm` specs. Cross-entity multi-machine invariants and generated exhaustive transition-matrix tests are specified by sibling designs.

---

## 2. `.sm` DSL Extensions

All syntax extensions are additive, line-oriented, and parsed with Go stdlib only in `tools/statemap/spec/parser.go` ([`D-SML1`](#D-SML1)). Existing `.sm` files remain valid without modification.

### 2.1 State attributes: `locks=<resource>` and `held`

A `state` declaration gains two optional attributes (inline on the `state` header or indented in the state body):

- `locks=<resource>` — declares that entering this state holds the named lock or lease (repeatable or comma-separated, e.g., `locks=lane_lock` or `locks=lane_lock,trunk_lock`). Stored as `State.Locks []string` in `tools/statemap/spec/model.go`.
- `held` — marks an operator- or owner-intervention sink state (typically `terminal` or `human_wait`) that non-retryable errors and exhausted retries escalate into. Stored as `State.Held bool`.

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

`SM006`–`SM009` run unconditionally as soon as `sml-2` lands, and all 15 existing `.sm` specs pass them because none contain livelock sink SCCs or opt-in `locks=`, `error ... non_retryable`, or `bounded` directives yet. `SM010` stays behind `--liveness` until `sml-6` retrofits all 15 specs and enables strict liveness in CI.

---

## 4. Go and SQLite Codegen Extensions

### 4.1 Go router codegen (`tools/statemap/codegen/codegen.go`)

For router-mode specs, `GenerateGo` adds compile-time and runtime enforcement while preserving backward compatibility for callers that do not use the new features:

1. **State helpers:**
   - `func (s State) IsHeld() bool` — reports whether `s` is declared `held`.
   - `func (s State) HeldLocks() []string` — returns a fresh slice of lock names declared via `locks=...` (nil when none).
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

## 5. Retrofit Plan for `tillr`'s 15 Existing `.sm` Specs

Every tracked `.sm` spec under `tools/` (7 router-mode, 8 storage-mode, verified via `fd -e sm . tools/ | sort` on 2026-12-09) is covered in retrofit task `sml-6`:

| # | Spec path | Mode | Planned liveness / bounded-retry / non-retryable retrofit |
| :--- | :--- | :--- | :--- |
| 1 | `tools/tillr-drain/internal/candland/candidate-landing.sm` | router | Primary `TILLR-34` target: add `locks=lane_lock` on conflict/landing wait states, mark `candidate_held` and `split_held` as `held`, declare `error trunk_rewritten non_retryable escalate=candidate_held` and `error trunk_worktree_uncommitted non_retryable escalate=candidate_held`, bind `error_field LandReason` on `resolve_land_outcome`, and replace prose `witness` on conflict-requeue and split-extend loops with typed `bounded` retry counters. |
| 2 | `tools/tillr-drain/internal/lanelease/lane-lease.sm` | router | Add `locks=lane_lock` on leased states, verify lock-release escalation paths under `SM007`, and convert retry loops to `bounded` or structured monotonic witnesses under `SM010`. |
| 3 | `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm` | router | Mark held sink states `held`, declare non-retryable escalation errors where applicable, and convert self-loop/cycle witnesses to `bounded` or structured witnesses under `SM010`. |
| 4 | `tools/tillr-drain/internal/alertrouting/alert-triage.sm` | router | Mark `escalated` as `held` and verify clean pass under `SM006`–`SM010`. |
| 5 | `tools/tillr-roll/roll/roll-lifecycle.sm` | router | Mark held/aborted sink states `held`, declare non-retryable roll errors, and verify clean pass under `SM006`–`SM010`. |
| 6 | `tools/tillr/heavy/heavy-proof.sm` | router | Convert retry/backoff self-loops and cycles to `bounded` counters or structured monotonic witnesses so `SM006`–`SM010` pass. |
| 7 | `tools/tillr/watch/watch-episode.sm` | router | Mark escalated sink state `held` and convert retry/poll loop witnesses to `bounded` or structured witnesses under `SM010`. |
| 8 | `tools/tillr-drain/schema/backend-closure-store.sm` | storage | Verify `SM006` liveness and clean pass under `--liveness` (no DDL change unless retry column is needed). |
| 9 | `tools/tillr-drain/schema/trunk-proof-store.sm` | storage | Verify `SM006` liveness and clean pass under `--liveness`. |
| 10 | `tools/tillr-item/item/hold-store.sm` | storage | Verify `SM006` liveness and clean pass under `--liveness`. |
| 11 | `tools/tillr-item/item/item-store.sm` | storage | Verify `SM006` liveness and clean pass under `--liveness`. |
| 12 | `tools/tillr-land/schema/candidate-store.sm` | storage | Verify `SM006` liveness and clean pass under `--liveness`. |
| 13 | `tools/tillr-land/schema/landing-store.sm` | storage | Verify `SM006` liveness and clean pass under `--liveness`. |
| 14 | `tools/tillr-run/run/lane-store.sm` | storage | Verify `SM006` liveness and clean pass under `--liveness`. |
| 15 | `tools/tillr-run/run/run-store.sm` | storage | Verify `SM006` liveness and clean pass under `--liveness`. |

---

## 6. Decision Ledger

All entries below are **designer's decisions**, which the owner may overturn.

| ID | Decision | Rationale & rejected alternatives | Date |
| :--- | :--- | :--- | :--- |
| <a id="D-SML1"></a>`D-SML1` | **Extend the standalone zero-dependency `.sm` DSL in `tools/statemap` ([D-SM2](./statemap.md#D-SM2)).** | Keeps liveness, lock, bounded-retry, and non-retryable-error invariants in the same single-source-of-truth spec that drives Go/SQLite codegen and Markdown export, with zero third-party dependencies. **Rejected:** a separate sidecar YAML/JSON liveness config that drifts from `.sm`. | 2026-12-09, designer |
| <a id="D-SML2"></a>`D-SML2` | **Declare lock ownership on states (`locks=<resource>`), not on transitions.** | Lock ownership is a property of being in a state (such as `landing_claimed` or `leased`). Modeling it on states makes `SM007` a direct graph check over state attributes without path-sensitive lock-acquire/release pairing. **Rejected:** `acquire`/`release` annotations on transitions (fragile across branching paths). | 2026-12-09, designer |
| <a id="D-SML3"></a>`D-SML3` | **Declare error classes at machine scope (`error <name> non_retryable escalate=<state>`) and evaluate them before retry guards in `Step()`.** | Centralizes which errors cannot be retried, lets `SM009` verify coverage across every lock-holding/retryable state, and guarantees `Step()` cannot fall through into a retry branch on `ReasonTrunkRewritten`. **Rejected:** ad-hoc guard naming conventions (invisible to static checks). | 2026-12-09, designer |
| <a id="D-SML4"></a>`D-SML4` | **Enforce `bounded <counter> max=<N> escalate=<state>` in both static checks (`SM008`) and generated Go/SQLite code (extending [D-SM3](./statemap.md#D-SM3)).** | Closes the gap where `parser.go` accepted `bounded` while `codegen.go` and `sql.go` ignored it. Typing `<counter>` against event inputs or `retry_column` makes retry exhaustion compile-time and runtime enforced. **Rejected:** static-only `bounded` annotations without codegen enforcement. | 2026-12-09, designer |
| <a id="D-SML5"></a>`D-SML5` | **Detect livelocks statically via Tarjan's SCC algorithm (`SM006`).** | Reuses `tarjanSCC` already in `tools/statemap/check/check.go`, runs in linear time (`O(V+E)`), and fits inside the 500 ms `statemap` fast gate budget. **Rejected:** external TLA+/Spin model checking (adds heavy non-Go dependencies and slow CI). | 2026-12-09, designer |
| <a id="D-SML6"></a>`D-SML6` | **Keep SQLite retry and non-retryable triggers opt-in via `retry_column` and `error_column`.** | Existing storage-mode specs generate byte-identical SQLite DDL until they opt into retry or error columns, avoiding unnecessary schema migrations on tables that do not retry. **Rejected:** forcing a synthetic `retry_count` column onto every storage table. | 2026-12-09, designer |
| <a id="D-SML7"></a>`D-SML7` | **Gate strict witness-bypass rejection (`SM010`) behind `--liveness` until the 15-spec retrofit (`sml-6`) lands.** | Lets `sml-1` through `sml-5` land incrementally with a green `statemap` gate while existing specs still use prose `witness` strings, then flips `--liveness` on repo-wide in `sml-6`. **Rejected:** breaking all 15 specs in `sml-2` in a single big-bang commit. | 2026-12-09, designer |

---

## 7. Build Order

The [companion implementation plan](./statemap-liveness-plan.md) stages six sequential single-commit tasks (`sml-1` through `sml-6`), with zero open-question waits:

1. **`sml-1`:** `.sm` AST and parser extensions (`locks=`, `held`, `error ... non_retryable`, `on_error`, `error_field`, `escalate_effect`, `retry_column`, `error_column`) in `tools/statemap/spec`.
2. **`sml-2`:** Static liveness, lock, bounded-retry, and non-retryable-error rules (`SM006`–`SM010`) in `tools/statemap/check`.
3. **`sml-3`:** Go router codegen extensions (`IsHeld()`, `HeldLocks()`, `ErrorClass`, non-retryable precedence and runtime `bounded` escalation in `Step()`) in `tools/statemap/codegen/codegen.go`.
4. **`sml-4`:** SQLite DDL/trigger codegen extensions (`retry_column` `CHECK`/trigger and `error_column` non-retryable trigger) in `tools/statemap/codegen/sql.go`.
5. **`sml-5`:** Markdown exporter (`tools/statemap/export`), repo verifier (`tools/statemap/verify`), and CLI wiring (`tools/statemap/cmd/statemap`, `tools/statemap/cmd/statemap-repo-check`) for `--liveness` and new annotations.
6. **`sml-6`:** Retrofit all 15 existing `.sm` specs under `tools/` (including `candidate-landing.sm` for `TILLR-34`), regenerate Go/SQL/Markdown outputs, update pack mirrors (the derived pack copy of `tools/tillr*` updated by `just pack-sync`), and enable `--liveness` in `tools/gate/checks/statemap.json`.
