---
title: "One exact unblock command per hold class and retry circuit-breaker ceiling reset/raise"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-25
tags:
  - tillr
  - tillr-drain
  - tillr-view
  - holdrules
  - circuit-breaker
  - ergonomics
  - design
summary: "Define one shared hold-unblock command resolver across tillr-drain why, tillr-view waiting, and tillr-view HTTP /why, plus --reset-attempts and --raise-token-ceiling on tillr drain retry without fabricating operator commands for automatic drain waits."
vantage:
  status-chip: true
---

# One exact unblock command per hold class and retry circuit-breaker ceiling reset/raise

**Status:** 2026-12-23. Decided; not built. Decisions [`D-HUE1`](#D-HUE1) through [`D-HUE5`](#D-HUE5) in the [Decision Ledger](#5-decision-ledger) are designer decisions, written to answer a conflict raised against an operator-filed request (`TILLR-140`); the owner may overturn any of them. They apply the settled owner rulings in [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5), [Operating rulings — Abolish `operator_next`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), [Operating rulings — Spend circuit breakers](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), and [Operating rulings — Open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) without altering any of them.

> **In short.** Today `tillr-drain why`, `tillr-view waiting`, and `tillr-view` HTTP `/why` carry unblock instructions mainly inside free-form `mover` prose, which mixes actor labels with partial command snippets, omits fault sequences or run acknowledgements across read paths, and truncates at 512 runes in `waiting` tables. Meanwhile `tillr drain retry` already resets both breaker counters on a new generation but accepts neither `--reset-attempts` nor `--raise-token-ceiling`. Adding one pure, shared `holdrules.UnblockCommand` resolver over a closed hold-unblock taxonomy, exposing a structured untruncated `unblock_command` field across all three read paths, and adding bounded `--reset-attempts` and `--raise-token-ceiling` flags to `tillr drain retry` gives operators and the whale one exact copy-paste command for every actionable hold class while keeping automatic drain waits free of fabricated operator commands.

**Needs your ruling:** None. Under [Operating rulings — Open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions remain: default breaker ceilings (`4` failed attempts / `15_000_000` tokens) are settled by [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5), whale ownership of tripped spend breakers is settled by [Operating rulings — Spend circuit breakers](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), and omitting manual commands for automatic drain waits is required by [Operating rulings — Abolish `operator_next`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next).

---

## 1. Ground truth and request audit on `b9f002c0`

Verified on `b9f002c0` (2026-12-23):

1. **No `tillr-view why` CLI face or `tillr drain unblock` command exists.** Running `rg -n 'case "unblock"|case "why"' tools/tillr-drain/main.go tools/tillr-view/main.go` on `b9f002c0` matches only `case "why":` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go). In [`tools/tillr-view/main.go`](../../tools/tillr-view/main.go), `run` dispatches `waiting` (CLI) and `serve` (which serves HTTP `/why` and `/api/v1/why` via [`tools/tillr-view/why.go`](../../tools/tillr-view/why.go) and [`tools/tillr-view/why_pass.go`](../../tools/tillr-view/why_pass.go)), while live `tillr-view waiting` invokes sibling `tillr-drain why --json` and `--history` reads the store via `assembleWaitingRows` in [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go).
2. **No structured `unblock_command` field or retry ceiling flags exist.** Running `rg -n "raise-token-ceiling|reset-attempts|unblock_command" tools/ docs/design/ docs/reference/` on `b9f002c0` returns zero matches. `WhyRow` ([`tools/tillr-drain/internal/whyview/why.go`](../../tools/tillr-drain/internal/whyview/why.go)), `waitingRow` ([`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go)), and `whyPassRow` ([`tools/tillr-view/why_pass.go`](../../tools/tillr-view/why_pass.go)) expose `mover` prose (truncated at `maxTableMoverRunes` in `waiting` tables, and stripped of `--by`/`--why` in `tillr-drain why` table cells), with a structured copy-paste command only on `conditionHoldGroup.ClearCommand` (while `alarms.Alarm.Command` carries human-readable action prose such as `"the loop's probe of the closed backend"` or `"inspect the failed probe, ..."`).
3. **The 171 `holdrules.Rules` entries are not 171 manual holds.** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) maps 171 reason strings across 8 `Rule.Class` values (`alarm`, `needs you`, `parked`, `waits on work`, `needs a cause`, `ready`, `moving`, `waits on the loop`) and 7 `HandlerKind` values (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history`). Sixteen rows are `ready` or `moving`, four are `waits on the loop`, eleven are commented history-only entries, and most `HandlerDrain` rows clear automatically without an operator command.
4. **Ordinary `tillr drain retry` already resets breaker counters; ceiling raise is missing.** In [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go), `ReadCircuitBreakerStatesForItems` constructs a `CircuitBreakerReset` from `retries`, `request_amendments`, item edit/amendment/withdrawal events, and `drain.retry.design` / `drain.retry.stage` events, then calls `EvaluateCircuitBreaker(id, byItem[id], resets[id], DefaultCircuitBreakerMaxFailedAttempts, DefaultCircuitBreakerMaxTokens)`. `EvaluateCircuitBreaker` already accepts a `maxTokens` parameter, but no CLI flag or persisted override feeds it.
5. **Out of scope for `TILLR-140`.** Mid-run 15M token-ceiling enforcement, a new `tillr drain unblock` meta-command, and `why --fix` appear in [the Wave 2 roadmap](../roadmap.md#wave-2-consumer-reliability-self-healing-holds--unblockers) but are not requested by `TILLR-140`. Each actionable hold class uses its existing authority-bound `tillr drain` or `tillr item` command so evidence binding (`--fault`, `--run`, `--acknowledge`, `--condition`) stays intact.

---

## 2. Closed hold-unblock taxonomy and command resolver (`D-HUE1`)

Add a single leaf resolver in `tools/tillr-drain/holdrules/unblock.go` — imported by both `tools/tillr-drain` and `tools/tillr-view` — so fresh planner `why`, live `waiting`, `--history` `waiting`, and recorded-pass HTTP `/why` emit identical commands from one source of truth.

### 2.1 Resolver contract (`UnblockClass`, `UnblockInput`, `UnblockCommand`)

Define a closed enum `UnblockClass` and a pure function `UnblockCommand(in UnblockInput) string` plus `UnblockClassFor(reason string) UnblockClass`:

- `UnblockInput` carries only the concrete store/planner facts already known to the caller:
  - `Reason string`, `ItemID string`, `StorePath string`, `RootPath string`
  - `RunID string`, `RetryAck string` (from `desk.AcceptedAck` or fault/reason inference)
  - `FaultSeq int64`, `FaultReason string`, `FaultRunID string`
  - `ConditionKey string`
  - `Backend string`, `AlarmPhase string`, `AlarmMover string` (from `alarms.Alarm.Phase` and `alarms.Alarm.Mover` in [`tools/tillr-drain/alarms/alarms.go`](../../tools/tillr-drain/alarms/alarms.go); `alarms.Alarm.Command` is human-readable prose such as `"the loop's probe of the closed backend"` or `"inspect the failed probe, ..."` and is never emitted verbatim)
  - `QuestionRef string`, `QuestionHoldState string` (`live-open-oq` vs. `stale-decided-hold`)
  - `WaitingOn string`, `DependencyClosed bool`, `DependencyItemID string`
  - `ConflictAcceptsRetry bool`, `HasLanded bool`
  - `BreakerTrippedBy string`, `BreakerTokenCeiling int64`
  - `LostSHA string`, `CurrentSHA string` (parsed from `trunk-rewritten:` / `blocker-landing-not-on-trunk:` detail when present)
- **Quoting and placeholders.** Shell-quote concrete identifiers (`--store`, `--item`, `--run`, `--condition`, `--backend`, `--root`, `--drop`, `--lost`, `--current`) with POSIX single quotes matching `quote` in [`tools/tillr-drain/faults/read.go`](../../tools/tillr-drain/faults/read.go). Include `--store '<store>'` whenever a command requires `--store` (every `tillr item` subcommand, `tillr drain clear-fault`, `tillr drain probe-backend`) or when `StorePath != ""`; if a required `StorePath` is absent, use `<store>` rather than dropping the mandatory flag. Use `<who>` and `<reason>` only for operator-supplied identity and rationale, and `<smoke-check>` for `probe-backend`. Never emit `<item>` when `ItemID != ""`.

### 2.2 Precedence and exact command per hold class

Evaluate in strict top-to-bottom precedence so live runtime context (such as an active fault sequence or breaker state) wins over a static reason default:

| Precedence | `UnblockClass` | Matching holds / reasons | Exact rendered `unblock_command` |
| :--- | :--- | :--- | :--- |
| 1 | `UnblockClassCircuitBreaker` | `retry-circuit-breaker` (and `retry-circuit-breaker: ...` prefix) | See [Section 3.3](#33-exact-rendered-command-for-retry-circuit-breaker): `tillr drain retry` with `--reset-attempts`, `--raise-token-ceiling <next>`, or both, plus `--acknowledge <ack>` when required. |
| 2 | `UnblockClassItemFault` | Active durable `faults.Hold` (`FaultSeq > 0`), including fault-backed `gate-stalled`, `gate-harness-error`, `land-harness-error`, `land-record-missing`, `pack-sync-failed`, `host-boundary-violation`, `candidate-record-mismatch`, `run-processes-live`, `preserve-failed`, `untracked-save-bound-exceeded`, `preserved-work-missing`, `item-definition-fault`, `stale-base`, `decision-collision`, `adapter-refused`, `stage-failed`, `store-read-failed`, `settle-failed`, `candidate-record-incomplete`, `infrastructure-repeat`, `needs-companion-plan-slice`, `run-release-failed`, and surviving historical `verify-triage` fault records | - If `FaultReason == "verify-triage"` or (`FaultReason == "run-release-failed"` and run ID present): `tillr drain retry --store '<store>' --item '<item>' --run '<run>' [--acknowledge <ack>] --by <who> --why <reason>` (matching `faults.Hold.ClearCommand` without the `"operator; "` prose prefix).<br/>- Else if `FaultSeq > 0`: `tillr drain clear-fault --store '<store>' --item '<item>' --fault <seq>` (strictly evidence-bound to the specific active fault sequence).<br/>- Else (`FaultSeq <= 0`, no live durable fault sequence in the store): `""` — never fall back to bare `--all-matching`, which clears every active fault for the item and drops sequence-level evidence binding. |
| 3 | `UnblockClassCondition` | `condition-wait` (`HandlerOwner`), `condition-probe-failed` (`HandlerDesigner`, `needs a cause`) — including `: <detail>` prefixes | - `condition-wait`: `tillr drain answer-condition [--store '<store>'] --condition '<key>' --by <who> --why <reason>`.<br/>- `condition-probe-failed`: `tillr drain probe-conditions [--store '<store>'] --condition '<key>'`.<br/>- Automatic `condition-wait-probed` (`HandlerDrain`, `waits on the loop`) is classified under `UnblockClassAutomatic` (`""`), never here. |
| 4 | `UnblockClassRunRetry` | `report-missing`, `node-answer-unread`, `node-failed`, `node-output-missing`, `run-unjudged`, `retry-judged`, `retry-unjudged`, `candidate-lost`, `candidate-no-op`, `complete-item-declined`, `complete-item-fault`, `criteria-unjudged`, `land-refused`, `command-fault`, `judge-defective-evidence-mismatch`, `judge-defective-close-refused`, `run-reprompted`, `run-ending-call-failed`, `run-committed-not-ended`, `words-missing`, `words-altered`, `idea-no-outcome`, `staging-failed`, `gate-failed`, `obstacle-tooling`, `obstacle-seat`, `obstacle-definition`, `obstacle-access`, `obstacle-owner` | `tillr drain retry [--store '<store>'] --item '<item>' --run '<run>' [--acknowledge <ack>] --by <who> --why <reason>` where `<ack>` is `in.RetryAck` if set, else `"unjudged"` for `run-unjudged` / `retry-unjudged`, else `"gate-failed"` for `retry-judged` / `gate-failed`. |
| 5 | `UnblockClassWaitingOn` | `blocked` (or stored `state == blocked` with `waiting_on` not owned by a live `question-open` or open `item:<dep>`), `not-ready` | - If waiting on an open `item:<dep>` dependency (`!DependencyClosed`): `""` (automatic dependency wait).<br/>- If waiting on a closed `item:<dep>` dependency (`DependencyClosed` and `DependencyItemID != ""`): `tillr item state --store '<store>' --item '<dep>' --state in-queue --by <who> --reason <reason>`.<br/>- Otherwise (`blocked` / `not-ready`): `tillr item state --store '<store>' --item '<item>' --state in-queue --by <who> --reason <reason>`. |
| 6 | `UnblockClassParked` | `intake-source-paused`, `held behind milestone cutoff`, `icebox` | - `intake-source-paused`: `tillr drain dispatch-scope [--store '<store>'] --unpause '<item>'` (unpauses only the named item without widening `dispatch_intake_sources`).<br/>- `held behind milestone cutoff`: `tillr drain cutoff --store '<store>' --clear`.<br/>- `icebox`: `""` (per [Operating rulings — Icebox](../reference/operating-rulings.md#21--icebox-is-strictly-owner-only), moving out of `## Icebox` is a roadmap edit, not a store flag). |
| 7 | `UnblockClassConflict` | `conflict-whale`, `conflict-owner`, `conflict-design` | - `conflict-whale` / `conflict-owner`: when `ConflictAcceptsRetry && RunID != ""`, emit `tillr drain retry [--store '<store>'] --item '<item>' --run '<run>' --by <who> --why <reason>`; else when `!HasLanded`, emit `tillr item close --store '<store>' --item '<item>' --by <who> --reason <reason>`; else `""`.<br/>- `conflict-design`: `""` (active design-seat dispatch; if its design run fails or trips a fault/breaker, precedence 1, 2, or 4 applies). |
| 8 | `UnblockClassQuestion` | `question-open`, `question-blocked`, `question-blocked-external`, `dependency-cycle`, `question-removed` | - When `QuestionHoldState == "stale-decided-hold"` and `QuestionRef != ""`: `tillr item wait-question --store '<store>' --item '<item>' --drop '<ref>' --reason <reason>`.<br/>- Otherwise (live open `OQ-*` or missing reference): `""` (per [Operating rulings — Tracked open questions](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions), live questions are answered in their design document, never force-bypassed). |
| 9 | `UnblockClassBackendAlarm` | `backend-closed`, `judge-backend-unavailable`, `backend-window` | - `backend-closed` / `judge-backend-unavailable`: only when `AlarmPhase == "escalated"` (`alarms.PhaseEscalated`), `AlarmMover == "operator-session"`, and `Backend != ""`, synthesize `tillr drain probe-backend --store '<store>' --backend '<backend>' -- <smoke-check>` directly (never emitting `alarms.Alarm.Command` verbatim). During automatic phases (`probe-owed`, `probe-backoff`, `triage-pending`, `repair-tracked`), `owner`-mover escalations, or when `AlarmPhase` / `Backend` is empty, emit `""`.<br/>- `backend-window`: `""` (automatic quota reset or policy failover). |
| 10 | `UnblockClassRepoOrConfig` | `blocker-landing-not-on-trunk`, `trunk-rewritten`, `workflow-invalid`, `no-fence`, `boundary-scope-escape`, `lane-holds-unlanded-change`, `lane-holds-uncommitted-work`, `lane-branch-held`, `definition-sync-failed`, `design-doc-missing`, `prose-criteria-count`, `workflow-size-budget`, `no-policy`, `owner-only-owed`, `Vantage not answering`, `questions-unknown`, `item-unstagleable`, `conflict-repair-staging-failed`, `node-scope-outside-fence`, `trunk-path-dirty`, `judge-blocked`, `judge-defective` | - `blocker-landing-not-on-trunk`: `tillr drain accept-rewrite --root '<root>' [--store '<store>'] --lost '<lost>' --current '<current>' --by <who> --why <reason> --now "$(date -u +%Y-%m-%dT%H:%M:%SZ)"`.<br/>- `trunk-rewritten`: `""`. The right command depends on what changed and which branch moved, so the row carries conditional recovery guidance instead ([`D-TRHG2`](./trunk-rewrite-hold-guidance.md#D-TRHG2)).<br/>- `workflow-invalid`: `tillr drain workflow check`.<br/>- `no-fence` / `boundary-scope-escape`: `tillr item apply --store '<store>'` (update `allowed_paths` for `<item>`).<br/>- Manual lane-preservation holds (`lane-holds-unlanded-change`, `lane-holds-uncommitted-work`, `lane-branch-held`) and non-CLI document/config repairs (`definition-sync-failed`, `design-doc-missing`, `prose-criteria-count`, `workflow-size-budget`, `no-policy`, `owner-only-owed`, `Vantage not answering`, `questions-unknown`, `item-unstagleable`, `conflict-repair-staging-failed`, `node-scope-outside-fence`, `trunk-path-dirty`, `judge-blocked`, `judge-defective`): `""` — `tillr` never emits a blind destructive `git reset --hard` or fabricated CLI bypass for manual git/document/config work. |
| 11 | `UnblockClassAutomatic` | All remaining `ready`, `moving`, `waits on the loop` (including `condition-wait-probed`), `HandlerDrain` rows without an active durable `faults.Hold` or escalated backend alarm (`capacity`, `run-live`, `run-link-missing`, `run-lost`, dependency/trunk-proof/auto-recovery rows), active `HandlerWorker` / `HandlerDesigner` auto-dispatch rows, and retired historical rows (including `run-infra-exhausted` and `readmission-exhausted`) | `""` (`unblock_command` omitted from JSON via `omitempty`; no `unblock:` line in text). Enforces [Operating rulings — Abolish `operator_next`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next). |

### 2.3 Exhaustive coverage invariant

Add an explicit `reasonUnblockClass` map (or `UnblockClass` field on `holdrules.Rule`) in `tools/tillr-drain/holdrules/` and a unit test verifying that **every** key in `holdrules.Rules` maps to a valid non-empty `UnblockClass`. Adding a new hold reason without classifying its unblock behavior fails `go test ./holdrules`.

**Rejected:**
- Emitting `tillr drain unblock --item <id>` as a new generic command — outside `TILLR-140`, and hides evidence-bound guards (`--fault`, `--run`, `--acknowledge`, `--condition`).
- Synthesizing a fallback `tillr drain retry` or `git reset --hard` for `UnblockClassAutomatic` or `lane-holds-unlanded-change` — contradicts [Operating rulings — Abolish `operator_next`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and risks silently destroying unlanded commits.

---

## 3. Circuit-breaker ceiling reset and raise on `tillr drain retry` (`D-HUE2`, `D-HUE3`)

### 3.1 CLI flags and validation (`D-HUE2`)

Extend `retryFace` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)), `runhistory.RetryRequest`, `runhistory.Retry` ([`tools/tillr-drain/internal/runhistory/retries.go`](../../tools/tillr-drain/internal/runhistory/retries.go)), `drain.AuthorizeRetry` ([`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go)), and `desk.AuthorizeDesignRetry` ([`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go)) with two optional flags:

- `--reset-attempts` (`bool`, default `false`; `RetryRequest.ResetAttempts`, `Retry.ResetAttempts`): explicitly records an attempt-ceiling generation reset on the retry authorization. Plain `tillr drain retry` without `--reset-attempts` keeps its exact existing behavior (starting a new breaker generation that resets both failed-attempt and cumulative-token counters), preserving backward compatibility and duplicate-retry refusal ([`D-ABRG1`](./auxiliary-breaker-retry-generation.md#D-ABRG1)).
- `--raise-token-ceiling <tokens>` (`int64`, default `0`; `RetryRequest.RaiseTokenCeiling`, `Retry.TokenCeiling`): starts a new breaker generation and raises this item's per-generation token ceiling to `<tokens>`.

Validation rules in `retryFace` and `AuthorizeRetry`:

1. **Incompatible with `--re-gate`:** If `--re-gate` is set alongside `--reset-attempts` or `--raise-token-ceiling`, refuse with a usage error (`--re-gate` re-gates the existing candidate without starting a new worker generation).
2. **Bounds on `--raise-token-ceiling`:** Define `MaxCircuitBreakerTokenCeiling int64 = 150_000_000` (`10 * DefaultCircuitBreakerMaxTokens`) in [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go).
   - Reject `< 0` with a usage error.
   - Read the item's current effective token ceiling (`current`, defaulting to `DefaultCircuitBreakerMaxTokens = 15_000_000`).
   - Reject `0 < tokens <= current` with an incompatible/usage error naming `current` and the next suggested value (`min(2*current, MaxCircuitBreakerTokenCeiling)` when `current < MaxCircuitBreakerTokenCeiling`).
   - Reject `tokens > MaxCircuitBreakerTokenCeiling` with a usage error naming `MaxCircuitBreakerTokenCeiling`.
3. **Composability:** `--reset-attempts` and `--raise-token-ceiling <tokens>` may be passed together on a single `tillr drain retry` invocation when an item tripped both dimensions.

### 3.2 Durable persistence and evaluation (`D-HUE3`)

Persist ceiling overrides in existing registered events with **zero DDL changes** and **zero new event kinds** in [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt):

- **Ordinary build retry (`drain.AuthorizeRetry`):** include `"reset_attempts": true` (when `req.ResetAttempts`) and `"token_ceiling": req.RaiseTokenCeiling` (when `req.RaiseTokenCeiling > 0`) in `resetFields` marshaled into the existing `drain.verify-triage.reset` event (`ObjectType: "item"`, `ObjectID: &req.ItemID`).
- **Design retry (`desk.AuthorizeDesignRetry`):** populate `ResetAttempts: req.ResetAttempts` and `TokenCeiling: req.RaiseTokenCeiling` on `runhistory.Retry`, which is already marshaled into the existing `drain.retry.design` event (`ObjectType: "run"`, `ObjectID: &req.RunID`, payload containing `"item_id"`).
- **Reader (`runhistory.ReadTokenCeilingsForItems`):** add a helper in [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go) that scans `events` for `itemIDs` across `kind = 'drain.verify-triage.reset'` (`object_type = 'item' AND object_id IN (...)`) and `kind = 'drain.retry.design'` (`json_extract(payload, '$.item_id') IN (...)`), extracting `json_extract(payload, '$.token_ceiling')`, and returns each item's monotonic effective ceiling `max(DefaultCircuitBreakerMaxTokens, min(maxRecorded, MaxCircuitBreakerTokenCeiling))`.
- **Evaluator wiring:** in `ReadCircuitBreakerStatesForItems`, pass `ceilings[id]` instead of hardcoded `DefaultCircuitBreakerMaxTokens` into `EvaluateCircuitBreaker(id, byItem[id], resets[id], DefaultCircuitBreakerMaxFailedAttempts, ceilings[id])`.

**Rejected:** Adding a new column to `retries` DDL or registering a new `drain.retry.ceiling` event kind — both add migration/contract surface for metadata that `drain.verify-triage.reset` and `drain.retry.design` already persist transactionally alongside the retry boundary.

### 3.3 Exact rendered command for `retry-circuit-breaker`

When `UnblockCommand` handles `UnblockClassCircuitBreaker`:

- Let `current = in.BreakerTokenCeiling` (defaulting to `15_000_000` when `<= 0`).
- Let `tokensTripped` be true when `in.BreakerTrippedBy` contains `"tokens"` (or, when `TrippedBy` is unavailable on a recorded-pass fallback, when `in.Reason` does not report a non-token-only trip and the parsed token count meets the ceiling, or `TrippedBy` is populated from the planner).
- Let `attemptsTripped` be true when `in.BreakerTrippedBy` contains any of `"attempts"`, `"non-converging"`, `"ping-pong"`, `"design-churn"`, or when `!tokensTripped`.
- If `tokensTripped && current < 150_000_000`:
  - `next := min(current*2, 150_000_000)`
  - Include `--raise-token-ceiling <next>` (and also `--reset-attempts` if `attemptsTripped`).
- Otherwise:
  - Include `--reset-attempts` (covers attempt/convergence trips and token trips already at the `150_000_000` cap so the rendered command is always accepted by `tillr drain retry`).
- Always include `--item '<item>' --run '<run>'` (with `--store '<store>'` when non-empty and `--acknowledge <ack>` when required) plus `--by <who> --why <reason>`.

---

## 4. `why` and `waiting` rendering surfaces and unit tests (`D-HUE4`, `D-HUE5`)

### 4.1 Structured field and untruncated text rendering (`D-HUE4`)

1. **JSON schema:** Add `UnblockCommand string \`json:"unblock_command,omitempty"\`` to:
   - `whyview.WhyRow` in [`tools/tillr-drain/internal/whyview/why.go`](../../tools/tillr-drain/internal/whyview/why.go);
   - `waitingRow` in [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) (automatically inherited by `whyPassRow` in [`tools/tillr-view/why_pass.go`](../../tools/tillr-view/why_pass.go)).
2. **All three read paths populate `UnblockCommand` via `holdrules.UnblockCommand`:**
   - **Fresh planner (`tillr-drain why` & live `tillr-view waiting` & HTTP `/why` fallback):** populate `row.UnblockCommand` in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) from the live fault, condition wait, circuit-breaker state (`TrippedBy`, `MaxTokens`), latest terminal run + `desk.AcceptedAck`, waiting_on/blocker state, conflict state, question-hold state, and backend alarm. Live `tillr-view waiting` decodes `unblock_command` directly from sibling `tillr-drain why --json` without overwriting it in `normalizeWaitingMover`.
   - **Recorded-pass HTTP `/why`:** inside the existing `s.store.ReadTx` in `whyFromPass` ([`tools/tillr-view/why_pass.go`](../../tools/tillr-view/why_pass.go)), load active durable faults for open items via `faults.ReadForItems` ([`tools/tillr-drain/faults/read.go`](../../tools/tillr-drain/faults/read.go)) and pass each item's `faults.Hold` (carrying its exact `Seq`, `Reason`, `RunID`, `RetryAck`), matching active alarm `Phase` and `Mover` (`alarms.Alarm`), and latest terminal run (when `d.RunID == ""` on run-retry or breaker reasons) into `whyPassRecordedRow` -> `holdrules.UnblockCommand`.
   - **History store (`tillr-view waiting --history`):** populate `row.UnblockCommand` in `assembleWaitingRows` ([`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go)) from reconstructed faults (`faults.Hold`), stored `Waiter`/`WaitingReason`, conflicts, conditions, and latest run.
3. **Untruncated text rendering:**
   - In [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) (`printWaitingWithQuiet` / table renderer), keep the compact table row and emit an untruncated `  unblock: <command>` line (never truncated by `maxTableMoverRunes`) beneath each row whose `UnblockCommand != ""` (or in a dedicated per-item block for `--item`), so copy-paste always yields the full valid command.
   - In [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go), emit `  unblock: <command>` untruncated and unstripped (do not strip `--by <who> --why <reason>` from `unblock:` lines) for every held row with `UnblockCommand != ""` in both queue text output and `--item <id>` output.

### 4.2 Required unit tests (`D-HUE5`)

1. **Hold-class resolver tests (`tools/tillr-drain/holdrules/unblock_test.go`):**
   - Exhaustiveness test asserting every key in `holdrules.Rules` maps to a valid `UnblockClass`.
   - Table-driven tests asserting the exact copy-pasteable `UnblockCommand` for every `UnblockClass`:
     - `UnblockClassCircuitBreaker`: attempt trip (`--reset-attempts`), token trip (`--raise-token-ceiling 30000000`), combined attempt+token trip, token trip already at `150_000_000` cap (falls back to `--reset-attempts`), and `--acknowledge gate-failed` / `--acknowledge unjudged` propagation;
     - `UnblockClassItemFault`: normal fault with `FaultSeq > 0` (`--fault <seq>`), retry-only `run-release-failed` / `verify-triage` fault, and `FaultSeq == 0` returning `""` (never bare `--all-matching`);
     - `UnblockClassCondition`: `condition-wait` (`answer-condition`) and `condition-probe-failed` (`probe-conditions`), while `condition-wait-probed` maps to `UnblockClassAutomatic` (`""`);
     - `UnblockClassRunRetry`: `report-missing`, `run-unjudged` (`--acknowledge unjudged`), `gate-failed` (`--acknowledge gate-failed`), `node-failed`, `staging-failed`;
     - `UnblockClassWaitingOn`: `blocked` (`tillr item state ... --state in-queue`), `not-ready`, closed dependency vs. open dependency (`""`);
     - `UnblockClassParked`: `intake-source-paused` (`dispatch-scope --unpause`), `held behind milestone cutoff` (`cutoff --clear`), `icebox` (`""`);
     - `UnblockClassConflict`: retry-eligible `conflict-whale` vs. pre-landing close vs. active `conflict-design` (`""`);
     - `UnblockClassQuestion`: `stale-decided-hold` (`wait-question --drop`) vs. `live-open-oq` (`""`);
     - `UnblockClassBackendAlarm`: `backend-closed` / `judge-backend-unavailable` with `AlarmPhase: "escalated"` and `AlarmMover: "operator-session"` (synthesizes `tillr drain probe-backend --store '<store>' --backend '<backend>' -- <smoke-check>` without `alarms.Alarm.Command` prose) vs. `probe-owed` / `probe-backoff` / `triage-pending` / `repair-tracked` / `owner`-escalated (`""`) and `backend-window` (`""`);
     - `UnblockClassRepoOrConfig`: `blocker-landing-not-on-trunk` (`accept-rewrite`), `workflow-invalid`, `no-fence`, and empty `""` for `trunk-rewritten` / `lane-holds-unlanded-change` / `lane-holds-uncommitted-work`;
     - `UnblockClassAutomatic`: `capacity`, `ready`, `moving`, `trunk-broken`, `gate-no-verdict`, `condition-wait-probed`, `run-live`, `run-link-missing`, `run-lost`, `run-infra-exhausted`, and `readmission-exhausted` all return `""`.
2. **Retry ceiling reset/raise tests (`tools/tillr-drain/internal/runhistory/` and `tools/tillr-drain/drain/`):**
   - `tillr drain retry --reset-attempts` records `"reset_attempts": true`, resets breaker generation, and plain `tillr drain retry` remains backward compatible.
   - `tillr drain retry --raise-token-ceiling 30000000` persists `"token_ceiling": 30000000`, causes `ReadCircuitBreakerStatesForItems` to evaluate subsequent runs against `30_000_000` (not `15_000_000`), stays monotonic across a subsequent plain retry, and works on both build retries and `desk.AuthorizeDesignRetry`.
   - Refusals: `--raise-token-ceiling <= current`, `--raise-token-ceiling > 150000000`, and combining `--re-gate` with `--reset-attempts` or `--raise-token-ceiling`.
3. **Rendering integration tests (`tools/tillr-drain/` and `tools/tillr-view/`):**
   - Verify `unblock_command` in JSON and untruncated `unblock:` lines in text output across `tillr-drain why`, `tillr-view waiting` (live and `--history`), and `whyPassRecordedRow` (`tools/tillr-view/why_pass.go`) covering circuit breaker, durable fault, `waiting_on`, condition wait, parked scope, and automatic wait (omitted).

---

## 5. Decision Ledger

| ID | Provenance & Decision | Date | Settled in |
| :--- | :--- | :--- | :--- |
| <a id="D-HUE1"></a>[`D-HUE1`](#D-HUE1) | **Designer decision (owner may overturn).** Centralize hold unblock commands in one pure leaf resolver `holdrules.UnblockCommand` over an exhaustive 11-class `UnblockClass` taxonomy using existing authority-bound `tillr drain` / `tillr item` commands (no `tillr drain unblock` wrapper, strictly evidence-bound `--fault <seq>` with no bare `--all-matching` fallback, and synthesized `probe-backend` only on `alarms.PhaseEscalated` + `operator-session` rather than verbatim `alarms.Alarm.Command` prose); omit `unblock_command` (`""`) for automatic `HandlerDrain` waits (including `condition-wait-probed`, `run-live`, `run-link-missing`, and `run-lost`, unless a live durable `faults.Hold` or operator-session-escalated backend alarm exists), live `question-open`, `icebox`, retired historical rows, and manual lane-preservation holds. | 2026-12-23 | [Section 2](#2-closed-hold-unblock-taxonomy-and-command-resolver-d-hue1) |
| <a id="D-HUE2"></a>[`D-HUE2`](#D-HUE2) | **Designer decision (owner may overturn).** Add optional `--reset-attempts` and `--raise-token-ceiling <tokens>` flags to `tillr drain retry` (both refused with `--re-gate`; raise bounded strictly above current effective ceiling and at most `MaxCircuitBreakerTokenCeiling = 150_000_000`), keeping plain `tillr drain retry` generation reset and duplicate-retry refusal unchanged. | 2026-12-23 | [Section 3.1](#31-cli-flags-and-validation-d-hue2) |
| <a id="D-HUE3"></a>[`D-HUE3`](#D-HUE3) | **Designer decision (owner may overturn).** Persist `reset_attempts` and monotonic per-item `token_ceiling` in existing registered `drain.verify-triage.reset` and `drain.retry.design` event payloads (zero DDL migration, zero new event kind) and wire `ReadTokenCeilingsForItems` into `ReadCircuitBreakerStatesForItems` -> `EvaluateCircuitBreaker`. | 2026-12-23 | [Section 3.2](#32-durable-persistence-and-evaluation-d-hue3), [Section 3.3](#33-exact-rendered-command-for-retry-circuit-breaker) |
| <a id="D-HUE4"></a>[`D-HUE4`](#D-HUE4) | **Designer decision (owner may overturn).** Add `unblock_command` (`omitempty`) to `WhyRow`, `waitingRow`, and `whyPassRow`, populated across `tillr-drain why`, `tillr-view waiting` (live and `--history`), and `tillr-view` HTTP `/why`, and print an untruncated `unblock: <command>` line in text output without breaking `mover` prose. | 2026-12-23 | [Section 4.1](#41-structured-field-and-untruncated-text-rendering-d-hue4) |
| <a id="D-HUE5"></a>[`D-HUE5`](#D-HUE5) | **Designer decision (owner may overturn).** Require exhaustive `holdrules.Rules` classification coverage tests, unit tests for every `UnblockClass`, retry ceiling reset/raise persistence and bounds tests, and `why` / `waiting` / `why_pass` JSON and untruncated text rendering tests. | 2026-12-23 | [Section 4.2](#42-required-unit-tests-d-hue5) |
