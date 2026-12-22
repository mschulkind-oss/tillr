---
title: "Gate run-ending-call-failed holds and watch alerts on run termination"
status: accepted
stage: DECIDED
stage-since: 2026-12-17
updated: 2026-12-22
next: "Build D-ECF1 and D-ECF3, with unit tests and pack-sync"
tags:
  - tillr
  - drain
  - run
  - watch
  - offer-check
  - design
summary: "Prevents live workers retrying in-session land/offer-check refusals from triggering run-ending-call-failed holds in tillr-drain why or high-severity run-ending-call-failed and drain-run-committed-not-ended alerts in tillr-watch, while preserving alerts whenever a run actually terminates without a valid ending."
depends-on:
  - escalation-ladder.md
  - ../reference/tillr-offer-checks.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Gate `run-ending-call-failed` holds and watch alerts on run termination

**Status:** 2026-12-22. [`D-ECF2`](#D-ECF2) is built: its first form landed at `be1c1df6` (`run.Apply` stamps `ending_call_failed` on a non-paused `run.finish`, `statedEndingFromOffer` handles answered and commit-only offers, and the rule fires on one refusal), its first 2026-12-19 revision (a two-refusal minimum, from an operator request) landed at `119060e1` (`run.Apply` records `ending_call_failures` over the run's whole history and the rule fires at two or more), and its second 2026-12-19 revision (the 24-hour refusal window, from a later operator request) is built at `c79d2940` (`run.Apply` records `ending_call_failures_24h` and the rule checks `event.ending_call_failures_24h >= 2`). [`D-ECF1`](#D-ECF1) and [`D-ECF3`](#D-ECF3) are not built. All three entries in the [Decision Ledger](#decision-ledger) are designer's decisions synthesized from filed requests to settle the mechanism across `tillr-drain`, `tillr-run`, and `tillr-watch`; the owner may overturn any implementation choice.

> **In short.** When a live worker calls `land`, fails an in-session **offer check** ([defined in the offer-check reference](../reference/tillr-offer-checks.md#1-vocabulary-and-state-ownership)) such as a transient budget overrun, and stays alive inside the same session retrying `land`, two surfaces still false-alarm: `stuckRunReason` in `tillr-drain why` immediately flips `run-live` to `position=held reason=run-ending-call-failed`, and `holdalert` leaves `drain.run-committed` ticking toward `drain-run-committed-not-ended`. A third surface, `tillr-watch`'s `run-ending-call-failed` rule, used to fire on the second failure while the run was still live (and clear on `run.finish`); that historical `count_in_window` rule was replaced at `be1c1df6` by a rule that fires only at a non-paused `run.finish` with `ending_call_failed == true` and no valid ending, which fires on a single refusal. This design gates `stuckRunReason` on confirmed dead worker liveness ([`D-ECF1`](#D-ECF1)), records `ending_call_failed`, an `ending_call_failures` count and an `ending_call_failures_24h` windowed count onto non-paused `run.finish` events inside `run.Apply` while fixing `statedEndingFromOffer` for commit-only `landing-offer.json` and narrowing that built `run.finish` rule to fire only when the run had two or more refusals within 24 hours of each other ([`D-ECF2`](#D-ECF2)), and suppresses/clears `drain.run-committed` while a live run has a fresh `offer-check-active.json` marker or recorded `run.offer-check` / `run.ending-call-failed` retries ([`D-ECF3`](#D-ECF3)).

**Why it matters.** Transient offer-check failures (budget overruns, disk-pressure refusals, or local test failures the worker fixes and retries in-session) are normal in-session recovery loops, not dead runs requiring operator intervention to save a commit under a ref and kill the worker. False high-severity holds and alerts during live retries wake the **whale** (the coordinating AI session) or owner prematurely and contradict `tillr-run`'s in-session offer-check retry contract.

**The shape.** Three targeted, decoupled changes with zero new SQLite tables and zero new event kinds:

1. **`tillr-drain why` ([`D-ECF1`](#D-ECF1)):** `stuckRunReason` in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) accepts a tri-state liveness probe (`live`, `known`) backed by lazy-cached `liveRunProcessIDs` and emits `ReasonRunEndingCallFailed` only when `known && !live`.
2. **`tillr-run` + `tillr-watch` ([`D-ECF2`](#D-ECF2)):** `run.Apply` in [`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go) sets `EndingCallFailures` (`ending_call_failures`, the count of `run.ending-call-failed` events for that `run_id`) `EndingCallFailures24h` (`ending_call_failures_24h`, the largest number of those events whose timestamps fall within any 24-hour span), and `EndingCallFailed` (`ending_call_failed`, true when that count is at least one) on non-paused `run.finish` records, regardless of run duration; `statedEndingFromOffer` in [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go) recognizes commit-only `landing-offer.json` (with empty `"tool"` and non-empty `"commit"`) as `tool:land`, reads nested `finding` text for `no_change`, and ignores an offer whose `call_id` already matches `landing-answer.json`; `run-ending-call-failed` in [`tools/tillr-watch/rules/run-cannot-end.toml`](../../tools/tillr-watch/rules/run-cannot-end.toml) is a single-event `predicate_match` on `run.finish` (built at `be1c1df6`), whose refusal condition is `ending_call_failures_24h >= 2`, so it fires only when two or more refusals fall within 24 hours of each other and the run has no valid ending.
3. **`tillr-drain` committed-not-ended observation ([`D-ECF3`](#D-ECF3)):** `holdalert.ReadCommittedSnapshot` / `PlanCommittedSnapshot` in [`tools/tillr-drain/internal/holdalert/committed.go`](../../tools/tillr-drain/internal/holdalert/committed.go) and `Loop.observeRunCommitted` in [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go) suppress and clear `drain.run-committed` while a live run has a fresh `offer-check-active.json` marker or recorded `run.offer-check` / `run.ending-call-failed` events.

**Cost.** Zero store schema migrations, zero new event kinds, zero changes to [`holdrules.Rules`](../../tools/tillr-drain/holdrules/holdrules.go) or the [escalation ladder](./escalation-ladder.md), and zero changes to `drain-operator-hold.toml`. All three touched modules (`tillr-drain`, `tillr-run`, `tillr-watch`) are `mirrored: true` in [`tools/tillr/modules/modules.json`](../../tools/tillr/modules/modules.json), so the implementation commit updates their mirrors via `pack-sync`.

**Needs your ruling:** None. Under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), the filed owner request fixes the product goal and standing rulings ([`escalation-ladder.md`](./escalation-ladder.md), [Section 3.3 of the operating rulings](../reference/operating-rulings.md#33-alerts-link-to-items-and-force-investigation)) leave no unresolved policy contradiction. All three decisions (`D-ECF1`–`D-ECF3`) are recorded as designer's decisions that the owner may overturn.

**Reads with:** [Declared cheap offer checks](../reference/tillr-offer-checks.md), [The escalation ladder](./escalation-ladder.md), and [Operating rulings](../reference/operating-rulings.md).

---

## 1. Diagnosis on `6e0c0d43342d`

This section records the tree as it stood on `6e0c0d43342d`, before `be1c1df6`. Since then `be1c1df6` replaced the watch rule described in item 4 with the termination-gated rule of [Part C](#part-c-single-event-tillr-watch-rule-run-ending-call-failed) and fixed `statedEndingFromOffer` as item 5 asks; items 2, 3 and 6 still hold on `be1c1df6`.

Verified directly in the tree on 2026-12-17 (prior to this document, searching `docs/` with `rg 'run\.ending-call-failed|stuckRunReason|drain-run-committed-not-ended|run-cannot-end\.toml' docs/` returned zero hits, leaving this contract undocumented until now):

1. **Offer-check refusals record `run.ending-call-failed` while the worker stays alive.** `RunOfferChecks` in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) formats offer-check refusals via `formatOfferCheckRefusal` and `offerInfraRefusal`, returning `*RefusalError` without caching transient failures (timeout, disk pressure, or budget overrun). Pi ([`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), `runOfferChecks`) and Claude MCP ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), `BuildEndingOffer`) return that refusal as a tool error inside the live session. `workerRecords.observeRunStuckEvents` in [`tools/tillr-run/run/progress.go`](../../tools/tillr-run/run/progress.go) filters only `ANSWER:` and non-fault `PreToolUse:` hook refusals via `isGateAnswer`, so each offer-check refusal appends `run.ending-call-failed` alongside `run.offer-check`.
2. **`tillr-drain why` marks live runs held on the first `run.ending-call-failed`.** In [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), `whyInternal` calls `stuckRunReason(r, d.RunRequest.RunID, at)` whenever `d.Reason == ReasonRunLive && d.RunRequest != nil`. `stuckRunReason` returns `ReasonRunEndingCallFailed` as soon as any `run.ending-call-failed` event exists, without checking whether the worker process is still alive.
3. **`drain.operator-hold` is never emitted for `run-ending-call-failed`.** `holdalert.Observe` (invoked from [`tools/tillr-drain/internal/planner/dispatches.go`](../../tools/tillr-drain/internal/planner/dispatches.go)) only sees planner decisions, where a live run carries `ReasonRunLive` rather than an operator-moved hold. Rewiring `tillr-watch`'s `run-ending-call-failed` rule to watch `drain.operator-hold` with `reason == "run-ending-call-failed"` would therefore produce a dead rule that never fires in production.
4. **Historical (replaced at `be1c1df6`): `tillr-watch`'s `run-ending-call-failed` rule fired while live and cleared on `run.finish`, and a two-event lookback window could drop long-running retries.** In [`tools/tillr-watch/rules/run-cannot-end.toml`](../../tools/tillr-watch/rules/run-cannot-end.toml), `run-ending-call-failed` used `pattern = "count_in_window"` on `6e0c0d43342d` (`threshold = 2`, `window = "24h"`) on `run.ending-call-failed` with `clear_when = 'event.kind == "run.finish" and event.state != "paused"'`. Meanwhile, in [`tools/tillr/watch/pattern.go`](../../tools/tillr/watch/pattern.go), `boundedWindowStartMillis` and `deriveCached` load only observations at or after `now - window` (or `now - maxLookback` for windowless rules), so a two-event `predicate_match` rule armed by an earlier `run.ending-call-failed` event would evict that arming event if a worker lived and retried beyond the lookback window before failing.
5. **`statedEndingFromOffer` misses commit-only `landing-offer.json` and nested `no_change` findings, while `landing-settled.json` carries no tool identity.** In [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go), `statedEndingFromOffer` switches only on `offer["tool"]` (`"land"`, `"no_change"`, `"obstacle"`). Both Pi (`finishLand` in [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts)) and Claude (`BuildEndingOffer` in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go)) write `landing-offer.json` for `land` with `"call_id"`, `"commit"`, `"base"`, and `"transcript"` and no `"tool"` key (matching `landingOffer.toolName()` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)), and nest `no_change` cause/explanation under `offer["finding"]`. Conversely, `landing-settled.json` (`landingSettlement{CallID, Text}` written by `writeLandingSettlement` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go)) is a generic call-blocks settlement record used after `land`, `no_change` ([`completeNoChangeExit`](../../tools/tillr-drain/drain/workflow_exit_record.go)), and parked `surface_work`; it carries no tool or commit identity, and neither `writeLandingSettlement` nor the Claude/Pi waiters delete `landing-offer.json` after normal settlement.
6. **`drain.run-committed` ticks during active and retrying offer checks.** `ReadCommittedSnapshot` and `PlanCommittedSnapshot` in [`tools/tillr-drain/internal/holdalert/committed.go`](../../tools/tillr-drain/internal/holdalert/committed.go) inspect only `runs.state = 'running'` and clean git `HEAD != BaseSHA`, ignoring both the live `offer-check-active.json` marker ([`tools/tillr-run/run/offer_check_pause.go`](../../tools/tillr-run/run/offer_check_pause.go)) and recorded `run.offer-check` / `run.ending-call-failed` events.

---

## 2. Design decisions

### 2.1 Tri-state worker liveness gating in `tillr-drain why` (`D-ECF1`)

In [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go):

1. Supply a tri-state worker liveness probe (`(live, known bool)`) from `whyInternal` to `stuckRunReason`:
   - **Local observable store (`tick.StorePath != ""` and worker owner is local, not foreign):** reuse per-call cached `liveRuns, runFaces` maps populated via `liveRunProcessIDs(tick.StorePath)` (scanning lazily only when `stuckRunReason` actually sees a `run.ending-call-failed` event, so healthy `why` calls perform zero extra `/proc` scans). A worker owner is foreign when `work != nil && work.Owner != nil` and `currentLoopOwner()` shows a different `Domain` or `UID`. When local and `liveRunProcessIDs` succeeds, report `live = liveRuns[runID] || runFaces[runID]`, `known = true`.
   - **Unobservable store (`tick.StorePath == ""`, foreign owner, `currentLoopOwner()` error, or `liveRunProcessIDs` error):** report `(live = false, known = false)`.
2. Inside `stuckRunReason`, return `ReasonRunEndingCallFailed` **only** when `endingFailed && known && !live`:
   - **Live worker (`known && live`):** suppress `ReasonRunEndingCallFailed` so `tillr-drain why` keeps `position=running reason=run-live`.
   - **Unknown liveness (`!known`):** do **not** assume the worker exited; suppress `ReasonRunEndingCallFailed` rather than false-holding a foreign or unprobed live worker.
   - **Confirmed dead unsettled worker (`known && !live`):** return `ReasonRunEndingCallFailed` (`position=held`, class `"needs you"`, whale rung per [`holdrules.Rules`](../../tools/tillr-drain/holdrules/holdrules.go)), preserving `TestWhyShowsStuckRunReasonInPlaceOfRunLive` in [`tools/tillr-drain/drain/why_stuck_run_test.go`](../../tools/tillr-drain/drain/why_stuck_run_test.go) (which passes `StorePath: f.storePath` for a killed worker).
3. `ReasonRunReprompted` (`reprompts >= 3`) and `ReasonRunCommittedNotEnded` (`committed` past `holdalert.CommittedGrace`) keep their existing `stuckRunReason` behavior, with `ReasonRunCommittedNotEnded` governed upstream by [`D-ECF3`](#D-ECF3).

### 2.2 Termination-gated `run-ending-call-failed` watch rule and truthful `run.finish` fields (`D-ECF2`)

#### Part A: Persist the refusal count on non-paused `run.finish` in `run.Apply`

In [`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go):

1. Keep `EndingCallFailed bool` (`json:"ending_call_failed,omitempty"`) and `EndingCallFailures int` (`json:"ending_call_failures,omitempty"`, built at `119060e1`) on `run.Record`, and add `EndingCallFailures24h int` (`json:"ending_call_failures_24h,omitempty"`) beside them.
2. Inside `Apply` (the sole production writer of `run.FinishKind` / `"run.finish"` in the repository), immediately before marshaling `payload` for the `FinishKind` event: when `payload.State != StatePaused`, read the store inside the same SQLite write transaction `tx`, replacing the `SELECT COUNT(*)` query built at `119060e1` (which counts refusals but cannot tell how far apart they were) with:
   ```sql
   SELECT ts FROM events
   WHERE object_type = 'run' AND object_id = ? AND kind = ?
   ORDER BY ts, seq
   ```
   with `(payload.RunID, EndingCallFailedKind)`. `ts` is Unix milliseconds, written by `event.Append` in [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go). Set `payload.EndingCallFailures` to the number of rows, and `payload.EndingCallFailed = true` when that number is at least one. Set `payload.EndingCallFailures24h` to the largest number of rows whose `ts` values all fall within one 24-hour span: a single pass over the sorted timestamps with two indexes, where rows `i` through `j` count together when `ts[j] - ts[i] <= 86400000`. One refusal gives 1; two refusals more than 24 hours apart give 1; two refusals within 24 hours of each other give 2. A paused finish carries none of the three fields, and a run with no refusal carries none of them either.
3. **Why this eliminates lookback-window truncation:** The read inside `Apply` covers the run's full event history in SQLite, with no cutoff measured back from now or from the finish. The 24-hour window is measured between the refusals themselves: two refusals ten minutes apart that happened three days before the run ended still give `ending_call_failures_24h: 2`. Even if a live worker retries offer-checks for longer than 24 hours or across drain-restart pause/resume segments (whose intermediate `run.finish` events have `state == "paused"`), the final non-paused `run.finish` carries counts taken from the run's whole refusal history, stamped at termination time `now`.
4. **Why a count and not only the flag:** Before `be1c1df6`, the rule raised `run-ending-call-failed` only after two `run.ending-call-failed` events for one run (`count_in_window`, `threshold = 2`). The first form of this decision fired on one refusal, which raised a high alert for runs the old rule never alerted on. The count lets the rule keep the old two-refusal minimum while still deciding once, at termination. `ending_call_failed` stays, so readers of earlier `run.finish` events and of the flag keep working.
5. **Why a 24-hour refusal window:** The old rule used `window = "24h"` on the refusal events, so it raised only when two refusals fell within 24 hours of each other. The full-history count built at `119060e1` dropped that window: a run with two uncorrected refusals more than 24 hours apart now raises a high alert that the old rule never raised. `ending_call_failures_24h` restores the window from the refusals' own timestamps inside `Apply`, so it does not depend on `tillr-watch`'s bounded lookback and does not bring back rejected option (b) in [`D-ECF2`](#D-ECF2). The boundary is inclusive: two refusals exactly 24 hours apart count together (a designer's choice that the owner may overturn). `ending_call_failures` stays as the run's total for readers.

#### Part B: Accurate `StatedEnding` from `landing-offer.json` (never guessing from `landing-settled.json`)

In [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go):

1. In `statedEndingFromOffer(offerPath)`:
   - Before classifying an offer, check whether `landing-answer.json` exists in the same `durableDir` with a matching non-empty `"call_id"`. If so, that exact offer was already answered/refused back to the worker in-session (in `call-blocks` mode, where `landing-offer.json` stays on disk until a later call replaces it), so return `nil` rather than misclassifying a post-refusal exit as `submitted`. (In `call-suspends` mode, `landing-answer.json` is written only after process exit during drain settlement, so a newly offered `call_id` never matches a prior answer.)
   - Keep explicit `"tool"` handling for `"land"`, `"no_change"`, and `"obstacle"`. For `"no_change"`, read evidence from top-level `"cause"` / `"why_no_change"` first and fall back to nested `offer["finding"]["cause"]` / `offer["finding"]["why_no_change"]`.
   - For the empty-`"tool"` case (`tool == ""`), treat `landing-offer.json` as a `land` offer returning `&StatedEnding{Cause: "submitted", Source: "tool:land"}` **only** when `"commit"` is a non-empty string (`strings.TrimSpace(commit) != ""`).
   - Do **not** inspect `landing-settled.json` to infer `tool:land`: `landing-settled.json` (`{call_id, text}`) carries no tool or commit identity and is shared by `land`, `no_change`, and parked `surface_work`, whereas normal `land`/`no_change`/`obstacle` settlement retains `landing-offer.json` on disk.
   - Leave `"tool": "surface_work"` and offers lacking both a recognized `"tool"` and a non-empty `"commit"` returning `nil`.
2. Leave `IsExceptionEnd` unchanged so existing exception semantics (including `TestResolveStatedEnding`'s `"exceptions produce no ending"` cases for `EndSettledIdle`, `EndTimeLimit`, etc.) stay intact.

#### Part C: Single-event `tillr-watch` rule `run-ending-call-failed`

In [`tools/tillr-watch/rules/run-cannot-end.toml`](../../tools/tillr-watch/rules/run-cannot-end.toml), `run-ending-call-failed` is already a single-event termination-gated `predicate_match` rule reading `["run.finish"]` (built at `be1c1df6`; the `count_in_window` form is historical). The two-refusal minimum (`event.ending_call_failures >= 2`) is built at `119060e1`. The build keeps the pattern, reads, window, guidance and delivery, and changes only the refusal condition in `match` from `event.ending_call_failures >= 2` to `event.ending_call_failures_24h >= 2`, restoring the old rule's 24-hour window as well as its two-refusal minimum. The rule after that change:

```toml
[[rule]]
id = "run-ending-call-failed"
scope = "core"
severity = "high"

[rule.reads]
events = ["run.finish"]

[rule.when]
group_by = "run_id"
pattern = "predicate_match"
match = 'event.kind == "run.finish" and event.state != "paused" and event.ending_call_failures_24h >= 2 and not (event.end_cause == "settled-idle") and not (event.stated_ending.cause in ["submitted", "objection", "pass"])'
window = "24h"

[rule.guidance]
summary = "{{event.item_id}}: run {{subject}} on {{event.lane_id}} ended ({{event.state}}) without a valid ending after an ending-call failure."
check = [
  "Run tillr drain why {{event.item_id}} and inspect {{subject}}'s log on {{event.lane_id}} to see why the ending call failed before the run ended.",
]
do = [
  "Save the lane's commit under a ref, inspect the ending-call failure, and retry the item.",
]

[rule.delivery]
remediation = "escalate"
receiver = "operator-session"
```

**Why `not (event.<field> == ...)` / `not (event.<field> in [...])` is required:** In [`tools/tillr/watch/expression.go`](../../tools/tillr/watch/expression.go), `compare` returns `false` whenever either operand is `nil`, and `containValue` delegates to `compare("==", ...)`. Because `end_cause`, `stated_ending`, and `ending_call_failures_24h` are `omitempty` on `run.Record`, `event.ending_call_failures_24h >= 2` is `false` when absent (so a `run.finish` written before the windowed count existed never fires), while negated equality and negated `in` ensure a `run.finish` with absent `end_cause` or absent `stated_ending` (such as a timeout, crash, or legacy record) still matches and alerts. `window = "24h"` bounds only how long the alert stays active after the `run.finish` event itself is appended; it never drops earlier `run.ending-call-failed` events from long-running workers. The 24-hour refusal window is `ending_call_failures_24h`, computed in `run.Apply`, not this setting.

**Behavior across all run outcomes:**

| Run sequence | Rule outcome |
| :--- | :--- |
| Live run emits 1+ `run.ending-call-failed` events (for minutes or >24h), no `run.finish` yet | No `run.finish` event exists (**quiet while live**) |
| Live run emits `run.ending-call-failed`, then `run.finish` with `state == "paused"` (drain restart) | `event.state != "paused"` is false (**quiet across pause/resume**; `run.ending-call-failed` remains in store for final finish) |
| Live run emits `run.ending-call-failed`, recovers on retry, emits `run.finish` with `stated_ending.cause` in `["submitted", "objection", "pass"]` or `end_cause == "settled-idle"` | Valid-ending guard is false (**quiet**) |
| Run emits exactly one `run.ending-call-failed` event, then terminates (`run.finish`, `state != "paused"`) without a valid ending | `run.Apply` sets `ending_call_failures: 1`, `ending_call_failures_24h: 1` and `ending_call_failed: true`; `ending_call_failures_24h >= 2` is false (**quiet**, as under the old `threshold = 2` rule) |
| Run emits exactly two `run.ending-call-failed` events more than 24 hours apart, with no other refusal between them, then terminates (`run.finish`, `state != "paused"`) without a valid ending | `run.Apply` sets `ending_call_failures: 2` and `ending_call_failures_24h: 1`; `ending_call_failures_24h >= 2` is false (**quiet**, as under the old rule's `window = "24h"`) |
| Run emits 2+ `run.ending-call-failed` events, at least two of them within 24 hours of each other (even when those refusals were >24h before the finish, or came before a paused finish), then terminates (`run.finish`, `state != "paused"`) with `stated_ending.cause == "missing-output"` (or `"fail"` / `"backend-closed"` / `"refused-by-check"` / absent `stated_ending`, e.g. `timed-out`) | `run.Apply` sets `ending_call_failures_24h` to the largest number of refusals within any 24-hour span (2 or more) on `run.finish`; `match` is true (**high-severity `run-ending-call-failed` alert fires**) |
| Run emits 2+ `run.ending-call-failed` events, then retries successfully and terminates with a valid ending | Valid-ending guard is false (**quiet**, whatever the counts or the refusals' spacing) |
| Run never emitted `run.ending-call-failed`, terminates without valid ending | `ending_call_failures` and `ending_call_failures_24h` are absent; `match` is false (**quiet**; handled by normal drain settlement / other rules) |

**Do not touch `drain-operator-hold.toml`:** `drain.operator-hold` is never produced for `run-ending-call-failed`, so [`tools/tillr-watch/rules/drain-operator-hold.toml`](../../tools/tillr-watch/rules/drain-operator-hold.toml) and `holdalert.Excluded` remain unchanged.

### 2.3 Suppressing `drain.run-committed` during active or retrying offer checks (`D-ECF3`)

In [`tools/tillr-drain/internal/holdalert/committed.go`](../../tools/tillr-drain/internal/holdalert/committed.go) and [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go):

1. Add `OfferCheckActive bool` to `holdalert.LaneCommitState`. In `Loop.observeRunCommitted` ([`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)), check `filepath.Join(run.DurableDir(l.laneDirPath(laneID), runID), run.OfferCheckActiveFile)` for each live run (reusing `run.OfferCheckActiveFile` and `run.OfferCheckStaleAfter` from [`tools/tillr-run/run/offer_check_pause.go`](../../tools/tillr-run/run/offer_check_pause.go)): when the marker exists and `at.Sub(info.ModTime()) < run.OfferCheckStaleAfter`, mark `OfferCheckActive = true`. Pass `runID` alongside `laneID` (or pass `LiveCommittedRun` / an optional run-aware probe) so unit tests remain straightforward.
2. In `holdalert.ReadCommittedSnapshot`, exclude from `snap.Live` any live run that already has a `run.offer-check` (`run.OfferCheckKind`) or `run.ending-call-failed` (`run.EndingCallFailedKind`) event in `events` (scoped to `object_type = 'run'` and `object_id IN (<live run IDs>)`).
3. In `holdalert.PlanCommittedSnapshot`, treat `st.OfferCheckActive == true` as ineligible for `active[x.RunID]`. Because `PlanCommittedSnapshot` emits `drain.run-committed-cleared` for every `runID` in `snap.Open` absent from `active`, both an active offer-check subprocess and a recorded `run.offer-check` / `run.ending-call-failed` retry immediately clear any previously opened `drain.run-committed` event - preventing both `drain-run-committed-not-ended` in `tillr-watch` and `ReasonRunCommittedNotEnded` in `tillr-drain why`.
4. Live runs that never called `land` (zero `run.offer-check`, zero `run.ending-call-failed`, no fresh `offer-check-active.json`) keep the full 15-minute `drain-run-committed-not-ended` detector, and runaway retry loops remain bounded by `run-reprompted`, the run's hard wall timer, and the post-exit `run-ending-call-failed` rule ([`D-ECF2`](#D-ECF2)).

---

## 3. State ownership, invariants, and verification

- **One writer per surface:**
  - `workerRecords.observeRunStuckEvents` and `observeOfferChecks` in [`tools/tillr-run/run/progress.go`](../../tools/tillr-run/run/progress.go) remain the sole writers of `run.ending-call-failed` and `run.offer-check` (unchanged).
  - `run.Apply` in [`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go) remains the sole production writer of `run.finish` (populating `ending_call_failed` atomically inside the terminal write transaction).
  - `Loop.observeRunCommitted` -> `holdalert.ApplyCommitted` remains the sole writer of `drain.run-committed` and `drain.run-committed-cleared`.
  - `tillr-watch` evaluates [`tools/tillr-watch/rules/run-cannot-end.toml`](../../tools/tillr-watch/rules/run-cannot-end.toml) read-only over the event store.
- **Forbidden behaviors:**
  - Never route `run-ending-call-failed` watch alerts through `drain.operator-hold` (no production producer emits `drain.operator-hold` with `reason = "run-ending-call-failed"`).
  - Never correlate `run.ending-call-failed` and `run.finish` through a bounded `tillr-watch` lookback window (evicts arming events when live retries outlast the window).
  - Never treat `landing-settled.json` as proof of `tool:land` (`landing-settled.json` carries no tool or commit identity and is shared across `land`, `no_change`, and parked `surface_work`).
  - Never treat unknown process liveness (`StorePath == ""` or foreign host/UID) as an exited worker in `stuckRunReason`.
  - Never use bare `event.end_cause != "settled-idle"` or `event.stated_ending.cause != "submitted"` in `tillr-watch` expressions (both evaluate to `false` when the field is absent/nil).
  - Never leave `yolo-packs/tillr/files/local/share/tillr/{tillr-drain,tillr-run,tillr-watch}/` out of sync with `tools/` (`pack-sync` must run in the same commit).
- **Required unit tests (in the build commit):**
  1. [`tools/tillr-drain/drain/why_stuck_run_test.go`](../../tools/tillr-drain/drain/why_stuck_run_test.go): live worker (`live=true, known=true`) with `run.ending-call-failed` stays `run-live`; unknown liveness (`known=false`) stays `run-live`; dead unsettled worker (`live=false, known=true`) reports `position=held reason=run-ending-call-failed`.
  2. [`tools/tillr-drain/internal/holdalert/committed_test.go`](../../tools/tillr-drain/internal/holdalert/committed_test.go): live run with `OfferCheckActive == true`, `run.offer-check`, or `run.ending-call-failed` does not emit `drain.run-committed` and clears an already-open `drain.run-committed`, while an ordinary idle committed run still opens `drain.run-committed`.
  3. [`tools/tillr-run/run/ending_record_test.go`](../../tools/tillr-run/run/ending_record_test.go) and `run.Apply` tests in [`tools/tillr-run/run/`](../../tools/tillr-run/run/):
     - `ResolveStatedEnding` resolves commit-only `landing-offer.json` (no `"tool"` key, non-empty `"commit"`) to `{Cause: "submitted", Source: "tool:land"}`, reads nested `finding` on `no_change`, ignores `landing-offer.json` whose `call_id` matches `landing-answer.json`, does not infer `tool:land` from `landing-settled.json` alone, and keeps all `"exceptions produce no ending"` cases green.
     - `run.Apply` (tests that set real event `ts` values) sets `ending_call_failures` to the run's `run.ending-call-failed` count, `ending_call_failures_24h` to the largest number of refusals within any 24-hour span, and `ending_call_failed: true` on a non-paused `run.finish`: two refusals within 24 hours give `ending_call_failures_24h: 2` (including when they were >24h before the finish or preceded a `paused` finish), two refusals more than 24 hours apart give `ending_call_failures: 2` and `ending_call_failures_24h: 1`, and one refusal gives 1 for both; all three fields are omitted when no `run.ending-call-failed` exists or when `state == "paused"`.
  4. [`tools/tillr-watch/run_cannot_end_rule_test.go`](../../tools/tillr-watch/run_cannot_end_rule_test.go): `TestRunEndingCallFailedRule` verifies live `run.ending-call-failed` events stay quiet, paused `run.finish` stays quiet, valid `run.finish` (`submitted` / `objection` / `pass` / `settled-idle`) stays quiet, a non-paused `run.finish` with `ending_call_failures_24h: 1` and no valid ending stays quiet (one refusal, or two refusals more than 24 hours apart with `ending_call_failures: 2`), a non-paused `run.finish` with `ending_call_failures_24h` of 2 or more and no valid ending (`missing-output`, absent `stated_ending`, or `timed-out`) fires the high-severity alert (even when those refusals occurred >24h before the finish), a corrected retry with 2 or more refusals within 24 hours and a valid ending stays quiet, and `TestRunCannotEndRulesLint` passes. The same cases run end to end from `run.Apply` with real event `ts` values (two refusals within 24 hours firing, two refusals more than 24 hours apart quiet, one refusal quiet, corrected retry quiet) so the windowed count and the rule are checked together.
  5. The `yolo-packs/tillr/files/local/share/tillr/` mirrors of the changed `tillr-run` and `tillr-watch` code, rule and tests match `tools/` (`pack-sync` in the same commit).

---

## Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request on 2026-12-17; `D-ECF2` revised twice on 2026-12-19 from later operator requests), not owner rulings. The owner may overturn any entry.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-ECF1"></a>`D-ECF1` | **Designer's decision (from filed owner request; the owner may overturn).** Gate `ReasonRunEndingCallFailed` in `stuckRunReason` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)) on a tri-state worker liveness probe (`live`, `known`) backed by lazy-cached `liveRunProcessIDs(tick.StorePath)`, returning `ReasonRunEndingCallFailed` only when `known && !live`. **Rejected:** passing a bare boolean `observation.faces[runID]` (misclassifies foreign or unprobed live workers as dead). | 2026-12-17 | [Section 2.1](#21-tri-state-worker-liveness-gating-in-tillr-drain-why-d-ecf1) | Not built |
| <a id="D-ECF2"></a>`D-ECF2` | **Designer's decision (from filed requests; revised twice on 2026-12-19 from operator requests; the owner may overturn).** Add `EndingCallFailed` (`ending_call_failed`), `EndingCallFailures` (`ending_call_failures`) and `EndingCallFailures24h` (`ending_call_failures_24h`, the largest number of the run's refusals whose `ts` values fall within any 24-hour span, boundary inclusive) to `run.Record` in [`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go) and populate them inside `run.Apply` on non-paused `run.finish` from the run's `run.ending-call-failed` events over its full history; rewrite `run-ending-call-failed` in [`tools/tillr-watch/rules/run-cannot-end.toml`](../../tools/tillr-watch/rules/run-cannot-end.toml) to a single-event `predicate_match` on `run.finish` checking `event.ending_call_failures_24h >= 2` (the old rule's two refusals within 24 hours) and nil-safe negated valid-ending guards; update `statedEndingFromOffer` in [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go) to recognize commit-only `landing-offer.json` (empty `"tool"`, non-empty `"commit"`), read nested `no_change` `finding` text, and reject offers whose `call_id` matches `landing-answer.json` without inferring `tool:land` from `landing-settled.json`. **Rejected:** (a) keying `run-ending-call-failed` on `drain.operator-hold` (dead rule because `holdalert.Observe` only sees planner `ReasonRunLive`); (b) correlating `run.ending-call-failed` and `run.finish` via a 24h `predicate_match` `after` window (`boundedWindowStartMillis` / `deriveCached` drops the arming event when a run retries >24h); (c) mapping `landing-settled.json` to `tool:land` (`landing-settled.json` is shared with `no_change` and carries no tool or commit identity); (d) firing on one refusal through `event.ending_call_failed == true` alone (the 2026-12-17 form, built at `be1c1df6`: it raised high alerts for single-refusal runs that the old `threshold = 2` rule never raised, which the filed request did not ask for); (e) counting refusals over the full history with no window between them (the first 2026-12-19 form, built at `119060e1`: two uncorrected refusals more than 24 hours apart raised a high alert that the old rule's `window = "24h"` never raised). | 2026-12-17, revised 2026-12-19 (twice) | [Section 2.2](#22-termination-gated-run-ending-call-failed-watch-rule-and-truthful-runfinish-fields-d-ecf2) | Built: `run.Apply` records `ending_call_failed`, `ending_call_failures`, and `ending_call_failures_24h` (`be1c1df6`, `119060e1`, `c79d2940`), `statedEndingFromOffer` handles answered and commit-only offers (`be1c1df6`), and the watch rule fires only on `event.ending_call_failures_24h >= 2` with no valid ending (`c79d2940`) |
| <a id="D-ECF3"></a>`D-ECF3` | **Designer's decision (from filed owner request; the owner may overturn).** Suppress and clear `drain.run-committed` in [`tools/tillr-drain/internal/holdalert/committed.go`](../../tools/tillr-drain/internal/holdalert/committed.go) and `Loop.observeRunCommitted` ([`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)) while a live run has a fresh `offer-check-active.json` marker (`OfferCheckActive`) or recorded `run.offer-check` / `run.ending-call-failed` events, preventing false `drain-run-committed-not-ended` watch alerts and `why` holds during live offer-check retries. **Rejected:** excluding only `run.ending-call-failed` without `offer-check-active.json` or `run.offer-check` (still false-alerts when an active first offer-check runs past `CommittedGrace`). | 2026-12-17 | [Section 2.3](#23-suppressing-drainrun-committed-during-active-or-retrying-offer-checks-d-ecf3) | Not built |
