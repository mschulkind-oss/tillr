---
title: "Reset auxiliary-breaker generations from durable retry and amendment records"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - tillr-drain
  - circuit-breaker
  - split-call
  - retry
  - design
summary: "Align readAuxiliaryAttemptCounts with the drain's real retry and amendment persistence (the retries table, explicit drain.verify-triage.reset, run-scoped drain.retry.design and drain.retry.stage, and item amendments) without registering drain.retry as an event or relaxing duplicate-retry refusal."
vantage:
  status-chip: true
---

# Reset auxiliary-breaker generations from durable retry and amendment records

**Status:** 2026-12-23. Decided; not built. Decisions [`D-ABRG1`](#D-ABRG1) through [`D-ABRG4`](#D-ABRG4) in the [Decision Ledger](#4-decision-ledger) are designer decisions, written to answer a conflict raised against an operator-filed request; the owner may overturn any of them. They implement the settled owner ruling in [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) without altering it.

> **In short.** Explicit build retries write a `retries` row and an item-scoped `drain.verify-triage.reset` event, never a `drain.retry` event, and explicit design retries write a run-scoped `drain.retry.design` event with `item_id` in its JSON payload. `readAuxiliaryAttemptCounts` currently looks only for item-scoped `drain.retry` and item-scoped `drain.retry.design` events, so an authorized split-call retry stays stranded behind `retry-circuit-breaker: split-call exceeded its conservative retry ceiling` while a second retry command refuses with `already authorized for retry`. Reading real retry and amendment persistence in `readAuxiliaryAttemptCounts` — matching `ReadCircuitBreakerStatesForItems` — recovers both new and already-surviving authorizations without changing the event contract or weakening duplicate-retry refusal.

**Why it matters.** When a split-call design run fails twice (for example, a rejected `split-statement.json` followed by a 45-minute wall timeout) and the whale authorizes an explicit retry of the timed-out run, the next planner pass still holds the item on `retry-circuit-breaker: split-call exceeded its conservative retry ceiling`. Re-running `tillr drain retry` on that same run then fails with `already authorized for retry`, leaving no working recovery path.

**Needs your ruling:** None. Owner ruling [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) already settles that retry circuit breakers reset only on explicit operator or whale retry or amendment while preserving spend protection across generations. Keeping `drain.retry` as a record rather than an event and preserving `AuthorizeRetry`'s duplicate-authorization refusal are already settled tree contracts.

---

## 1. Diagnosis

Checked against `07ed02f1` on 2026-12-23:

1. **Ordinary retries never append a `drain.retry` event.** In [`tools/tillr-drain/internal/runhistory/retries.go`](../../tools/tillr-drain/internal/runhistory/retries.go), `RetryKind` (`"drain.retry"`) is documented as a record and not an appendable event because the `retries` table row is the store's copy, and [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt) registers `drain.retry.ack`, `drain.retry.design`, and `drain.retry.stage` without `drain.retry`. Running `rg "drain\.retry['\"]" tools/tillr-drain --glob '!**/*_test.go'` finds only `const RetryKind = "drain.retry"` in `tools/tillr-drain/internal/runhistory/retries.go` and the reset SQL in `tools/tillr-drain/internal/planner/plan.go` — no production caller appends an event of kind `drain.retry`.
2. **What `AuthorizeRetry` actually writes.** In [`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go), `AuthorizeRetry` calls `authorizeDesignRetry` (defined in [`tools/tillr-drain/drain/desk_bridge.go`](../../tools/tillr-drain/drain/desk_bridge.go), delegating to `desk.AuthorizeDesignRetry` in [`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go)), which accepts the run only when `desk.DesignRunsOf` recognizes it in a conflict transition's `DesignRunID`. A split-call design run with no conflict `DesignRunID` takes the ordinary retry path, which in one transaction:
   - inserts (or, for a new `gate-failed` acknowledgment, updates) one row in `retries` (`retry_id`, `item_id`, `supersedes_run_id`, `requested_by`, `reason`, `requested_at` in Unix milliseconds; schema in [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go));
   - appends `drain.retry.ack` (`object_type = 'retry'`, `object_id = retry_id`) when an acknowledgment is present;
   - appends `drain.verify-triage.reset` (`object_type = 'item'`, `object_id = item_id`, payload `{"by": req.By, ...}` where `req.By` is required non-empty).
3. **Design and stage retries are run-scoped, not item-scoped.** `desk.AuthorizeDesignRetry` ([`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go)) and `runhistory.AuthorizeStageRetry` ([`tools/tillr-drain/internal/runhistory/retries.go`](../../tools/tillr-drain/internal/runhistory/retries.go)) append `drain.retry.design` and `drain.retry.stage` with `ObjectType: "run"`, `ObjectID: &req.RunID`, and `item_id`, `supersedes_run_id`, and `requested_by` inside the JSON payload.
4. **`readAuxiliaryAttemptCounts` misses both real paths.** In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `readAuxiliaryAttemptCounts` resets `drain.auxiliary-attempt` counts only at events where `reset.object_type = 'item' AND reset.object_id = e.object_id AND (reset.kind = 'drain.retry' OR (reset.kind = 'drain.retry.design' AND requested_by <> 'design'))`. Neither an ordinary `AuthorizeRetry` nor a real `desk.AuthorizeDesignRetry` matches that predicate.
5. **The existing unit test masked the mismatch.** `TestExplicitRetryResetsAuxiliaryGeneration` in [`tools/tillr-drain/internal/planner/auxiliary_breaker_test.go`](../../tools/tillr-drain/internal/planner/auxiliary_breaker_test.go) inserts a synthetic `drain.retry` row directly into `events` rather than using `retries` or `AuthorizeRetry`.
6. **The main circuit breaker already reads real persistence.** `runhistory.ReadCircuitBreakerStatesForItems` and `runhistory.EvaluateCircuitBreaker` in [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go) read `retries`, `request_amendments`, item amendment/edit/withdrawal events (`item.request-amended`, `item.edited`, `item.verdicts-withdrawn`), and payload-matched `drain.retry.design` / `drain.retry.stage` events, excluding both the superseded run and all earlier attempts.
7. **Split-call rejection recording bypasses the injected clock.** In [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go), `recordSplitCallRejection` passes `time.Now().UTC()` to `appendEffect` when writing `drain.auxiliary-attempt`, even though every production caller inside `settleSplitCallRun` already carries the loop's injected `at time.Time`.

---

## 2. The contract

### 2.1 Preserve the record contract and duplicate-retry refusal (`D-ABRG1`)

- `runhistory.RetryKind` (`"drain.retry"`) remains a record kind and is not registered as an appendable event. [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt) is unchanged.
- `AuthorizeRetry` in [`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go) keeps its duplicate-authorization refusal (`already authorized for retry`) and its narrow `gate-failed` replacement rule unchanged, preserving `TestRetryFaceRefusesADuplicateAuthorization` ([`tools/tillr-drain/drain/main_cli_test.go`](../../tools/tillr-drain/drain/main_cli_test.go)) and `TestRetryFaceReplacesAnAuthorizationAfterGateFailure` ([`tools/tillr-drain/drain/retry_after_verdict_test.go`](../../tools/tillr-drain/drain/retry_after_verdict_test.go)).

**Rejected:** (a) Registering `drain.retry` as an appendable event and emitting it from `AuthorizeRetry` — this contradicts `internal/runhistory/retries.go`, expands the event contract unnecessarily, and cannot recover an item whose `retries` row already exists in a store from an earlier authorization. (b) Weakening `AuthorizeRetry` to overwrite existing authorizations — this breaks pinned idempotency guarantees instead of making the planner honor the authorization that already exists.

### 2.2 Resolve auxiliary-breaker generation resets from durable retry and amendment records (`D-ABRG2`)

In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `readAuxiliaryAttemptCounts` computes each item's latest explicit generation reset from the durable records the drain actually persists, aligned with `runhistory.ReadCircuitBreakerStatesForItems` ([`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go)):

1. **Ordinary retries (`retries` table).** Guarded by `runhistory.TableExists(r, "retries")`, read `item_id`, `supersedes_run_id`, `requested_by`, and `requested_at` for the requested `itemIDs`, excluding any row with `requested_by = 'design'`. Collect the latest `requested_at` (Unix milliseconds) and every recorded `supersedes_run_id` for each item.
2. **Explicit ordinary-retry reset events (`drain.verify-triage.reset`).** Match `events` with `kind = 'drain.verify-triage.reset'`, `object_type = 'item'`, `object_id` in `itemIDs`, and `COALESCE(json_extract(payload, '$.by'), '') NOT IN ('', 'design')`. Record `seq`.
   - **Automatic diagnosis exclusion.** `settleRepeatedUnfixedRun` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) appends `drain.verify-triage.reset` with an empty `{}` payload (no `"by"` field) and a `drain.retry.design` event with `requested_by = "design"`. Requiring a non-empty `$.by` unequal to `'design'` ensures automatic repeated-unfixed diagnosis never resets the auxiliary ceiling.
3. **Design and stage retries (`drain.retry.design`, `drain.retry.stage`).** Match `events` with `kind IN ('drain.retry.design', 'drain.retry.stage')`, item matching either `(object_type = 'item' AND object_id IN itemIDs)` or `json_extract(payload, '$.item_id') IN itemIDs`, and `COALESCE(json_extract(payload, '$.requested_by'), '') <> 'design'`. Record `seq` and any non-empty payload `supersedes_run_id`.
4. **Item amendments, edits, and verdict withdrawals.** Match `events` with `object_id IN itemIDs` and `kind IN ('item.request-amended', 'item.edited', 'item.verdicts-withdrawn')` (recording `seq`), and — guarded by `runhistory.TableExists(r, "request_amendments")` — read `item_id` and `created_at` from `request_amendments` (recording timestamp).

Read `drain.auxiliary-attempt` events (`seq`, `ts`, `object_id`, `payload`) for the requested `itemIDs` in ascending `seq` order, decoding `family`, `fingerprint`, `outcome`, and `run_id` (`auxiliaryAttempt` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)). For each item, compute:

- `resetSeq`: the maximum `seq` across all matching explicit-reset events from sources (2), (3), and (4);
- `supersededSeq`: the maximum `seq` among that item's `drain.auxiliary-attempt` events whose `payload.run_id` matches any explicit retry's `supersedes_run_id` from sources (1) or (3);
- `seqBoundary`: `max(resetSeq, supersededSeq)`;
- `tableOnlyResetAtMS`: the maximum Unix-millisecond timestamp across `retries.requested_at` (source 1, `requested_by <> 'design'`) and `request_amendments.created_at` (source 4).

Exclude an auxiliary-attempt event `e` as belonging to an earlier generation using two **mutually exclusive** branches:

1. **Anchored sequence boundary (`seqBoundary > 0`):** exclude `e` if and only if `e.seq <= seqBoundary`. Timestamps (`tableOnlyResetAtMS` and `e.ts`) are **never** consulted when `seqBoundary > 0`. Every production reset path (`AuthorizeRetry`, `AuthorizeDesignRetry`, `AuthorizeStageRetry`, `item.RecordAmendment`) appends an explicit reset event (`resetSeq > 0`), and any surviving `retries` row naming a failed auxiliary run matches its `payload.run_id` (`supersededSeq > 0`). Because `seqBoundary > 0` strictly supersedes the table-only fallback, no post-reset failure with `e.seq > seqBoundary` can ever be dropped by timestamp comparison — even under backward clock skew, same-millisecond clocks, or an older unmatched `retries` row carrying a skewed future timestamp.
2. **Table-only fallback (`seqBoundary == 0`):** only when an item has no anchored sequence boundary at all (`seqBoundary == 0`) and `tableOnlyResetAtMS > 0`, exclude `e` if `e.ts < tableOnlyResetAtMS` (strict `<`, handling legacy or table-only `retries` / `request_amendments` fixtures whose superseded run never emitted a `drain.auxiliary-attempt` and wrote no reset event, without swallowing a new failure at `e.ts == tableOnlyResetAtMS`).

This single mechanism serves all four auxiliary families (`split-call`, `rewrite-call`, `filing-read`, and `repeated-unfixed`) uniformly without altering unrelated holds or state.

**Rejected:**

- Bypassing `auxiliaryCapHold` inside `splitCallDecision` whenever `p.retryFor(itemID) != nil` — this would leave `rewrite-call`, `filing-read`, and `repeated-unfixed` broken, miss `drain.retry.design` / `drain.retry.stage` / amendments, and fail to reset the count cleanly for the new generation.
- Disjunctively combining a timestamp check (`e.ts < resetAtMS` or `e.ts < tableOnlyResetAtMS`) with `seqBoundary > 0` — in a mixed store containing both an anchored reset (for example, `seq = 10, ts = 100`) and an older unmatched table-only `retries` row with a skewed higher timestamp (`ts = 200`), a disjunctive timestamp fallback would discard a post-reset failure (`seq = 11, ts = 110`) and undercount against the ceiling promised in [`D-ABRG4`](#D-ABRG4).
- Using `e.ts <= tableOnlyResetAtMS` in the `seqBoundary == 0` fallback — this would swallow new post-retry failures recorded at the same millisecond under deterministic clocks.

### 2.3 Thread the injected clock through `recordSplitCallRejection` (`D-ABRG3`)

Update `(*Loop).recordSplitCallRejection` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) to accept `at time.Time` (falling back to `l.cfg.Now().UTC()` only if `at.IsZero()`) and pass it to `appendEffect` instead of `time.Now().UTC()`. Every production caller in `settleSplitCallRun` already has `at` in scope; pass `at` from each caller so split-call rejection `drain.auxiliary-attempt` events share the same clock domain as `AuthorizeRetry` and `settleSplitCallUnanswered`.

### 2.4 Spend protection, preserved artifacts, and truthful holds (`D-ABRG4`)

- **Preserved evidence.** Resetting the auxiliary-breaker generation leaves pending `split_calls` rows, donor SHAs, prior split statements, rejection records, and unrelated holds intact.
- **Preserved ceilings.** The conservative retry ceilings (`failure=2` for `split-call` and `rewrite-call`, `failure=1` and `malformed=2` for `filing-read`, `escalation=2` for `repeated-unfixed`) remain enforced in full for the new generation. Two fresh `split-call` failures after the reset trip `retry-circuit-breaker: split-call exceeded its conservative retry ceiling` again, naming the new latest run so a subsequent explicit retry carries a fresh `retry_id`.
- **Actionable progression or truthful hold.** Once the generation resets, `splitCallDecision` either dispatches the next split-call design attempt or — when blocked by another live constraint (for example, design backend closed, `ReasonAgentLimit`, `ReasonExclusiveBusy`, or milestone cutoff) — surfaces that truthful hold instead of the stale breaker ceiling. When a repeated unanswered split-call was escalated to a whale or owner conflict via `routeDesignRepeat` ([`tools/tillr-drain/drain/design_repeat.go`](../../tools/tillr-drain/drain/design_repeat.go)), `desk.AuthorizeDesignRetry` writes run-scoped `drain.retry.design` and re-raises the conflict, and `D-ABRG2` resets the auxiliary generation for that path as well.

---

## 3. Verification and scope

Build scope stays inside `tools/tillr-drain/`:

- [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go): update `readAuxiliaryAttemptCounts` per [`D-ABRG2`](#D-ABRG2).
- [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go): thread `at` into `recordSplitCallRejection` per [`D-ABRG3`](#D-ABRG3).
- [`tools/tillr-drain/internal/planner/auxiliary_breaker_test.go`](../../tools/tillr-drain/internal/planner/auxiliary_breaker_test.go):
  - update `TestExplicitRetryResetsAuxiliaryGeneration` to exercise real persistence (`retries` table row, explicit `drain.verify-triage.reset` with `by`, and run-scoped `drain.retry.design` with `object_type = 'run'` and `payload.item_id`) rather than an unregistered `drain.retry` event;
  - cover same-millisecond and backward-skewed post-retry failures (`e.seq > seqBoundary` with `e.ts` earlier than both the reset event timestamp and any older unmatched `retries` row carrying a skewed higher `requested_at`) remaining counted, plus the `seqBoundary == 0` table-only `retries` fallback (`e.ts < tableOnlyResetAtMS`);
  - retain `TestDesignDiagnosisDoesNotResetRepeatedUnfixedCeiling` and also verify that empty-payload `drain.verify-triage.reset` (`{}`) from automatic repeated-unfixed diagnosis does not reset the ceiling.
- [`tools/tillr-drain/drain/split_call_loop_test.go`](../../tools/tillr-drain/drain/split_call_loop_test.go):
  - add an end-to-end regression combining an exhausted `split-call` ceiling (rejected split statement on `a2` plus timed-out `AttemptUnjudged` `a3`) with a surviving `AuthorizeRetry` authorization (`--acknowledge unjudged`) on `a3`: assert duplicate retry of `a3` still refuses with `already authorized for retry`, assert the next plan pass progresses (dispatches `a4` on `design` with pending split call and donor evidence intact) or surfaces a truthful actionable hold when design capacity/backend is closed, and assert two failures in the new generation trip the `split-call` breaker again;
  - cover a repeat-escalated split-call conflict retried through `AuthorizeRetry` / `desk.AuthorizeDesignRetry` resetting the auxiliary generation.
- Retain existing duplicate-retry refusal tests (`TestRetryFaceRefusesADuplicateAuthorization`, `TestRetryFaceReplacesAnAuthorizationAfterGateFailure`).

**Out of scope:** No change to `contract/names/event-kinds.txt`, `internal/runhistory/retries.go` event registrations, `AuthorizeRetry` duplicate-refusal semantics, consumer databases, or external processes.

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-ABRG1"></a>`D-ABRG1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Keep `runhistory.RetryKind` (`"drain.retry"`) as a record, not a registered event, and keep `AuthorizeRetry`'s duplicate-authorization refusal (`already authorized for retry`) unchanged. **Rejected:** registering `drain.retry` as an appendable event; relaxing duplicate-retry refusal. | 2026-12-23, designer | Preserves the existing record-vs-event boundary and idempotency tests, and ensures already-surviving `retries` rows recover without requiring a new event write. |
| <a id="D-ABRG2"></a>`D-ABRG2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Compute per-item auxiliary-breaker generation resets in `readAuxiliaryAttemptCounts` from durable retry and amendment persistence (`retries`, `drain.verify-triage.reset` with `$.by` non-empty and `<> 'design'`, payload-matched `drain.retry.design` and `drain.retry.stage` with `requested_by <> 'design'`, and item amendment/edit/withdrawal events plus `request_amendments`). When `seqBoundary = max(resetSeq, supersededSeq) > 0`, exclude `drain.auxiliary-attempt` events strictly by `e.seq <= seqBoundary` without consulting timestamps; only when `seqBoundary == 0` fall back to `tableOnlyResetAtMS > 0 && e.ts < tableOnlyResetAtMS`. **Rejected:** `splitCallDecision`-only `retryFor` bypass; disjunctive timestamp exclusion alongside `seqBoundary > 0`; `<=` timestamp filtering. | 2026-12-23, designer | Matches `ReadCircuitBreakerStatesForItems` and `EvaluateCircuitBreaker`, repairs all four auxiliary families uniformly, keeps automatic `repeated-unfixed` diagnosis from resetting its own ceiling, and guarantees that skewed timestamps on older unmatched table rows can never drop new-generation failures past an anchored reset boundary. |
| <a id="D-ABRG3"></a>`D-ABRG3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Pass the loop's injected `at time.Time` into `(*Loop).recordSplitCallRejection` instead of calling `time.Now().UTC()` when recording `drain.auxiliary-attempt`. **Rejected:** leaving wall-clock timestamps on rejection events. | 2026-12-23, designer | Keeps rejection `drain.auxiliary-attempt` timestamps in the same clock domain as `AuthorizeRetry` and `settleSplitCallUnanswered`. |
| <a id="D-ABRG4"></a>`D-ABRG4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Preserve pending `split_calls`, donor evidence, prior split statements, unrelated holds, and full conservative retry ceilings across the new generation so authorized recovery either dispatches the next split-call attempt or surfaces a truthful actionable hold. **Rejected:** disabling the split-call ceiling after a retry or clearing unrelated holds. | 2026-12-23, designer | Implements [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) spend protection while eliminating the stranded-retry deadlock. |
