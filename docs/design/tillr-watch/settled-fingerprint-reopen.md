---
title: "Carry attempt on run.allocate and reopen settled fingerprinted alerts only when their fingerprint changes"
author: "Agent"
date: 2026-11-30
status: accepted
stage: DECIDED
stage-since: 2026-11-30
tags: [tillr, watch, run, drain, settle, fingerprint, alert, design]
summary: "Stamp the 1-based item attempt number onto run.request and run.allocate, hash numeric scalars in watch fingerprints, add integer remainder % to watch expressions, and reopen settled episodes on rules that declare when.fingerprint only when the fingerprint changes (or all fingerprinted fields are absent), so drain-item-fifth-attempt and per-attempt consumer rules alert once per matching attempt instead of reopening on every subsequent run of the settled attempt."
next: "Build D-TW-SFR1 through D-TW-SFR4 across tools/tillr-run, tools/tillr-drain, tools/tillr/watch, and tools/tillr-watch/rules/drain-item-fifth-attempt.toml (with just pack-sync); the owner may review D-TW-SFR1 through D-TW-SFR4."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW20
  - ../tillr-watch.md#D-TW32
  - ../tillr-watch.md#D-TW33
  - ../../reference/tillr-watch-alert-workflow.md
  - ../../reference/tillr-watch-alert-workflow.md#R-AW4
  - ../../reference/tillr-watch-alert-workflow.md#R-AW5
  - ../../reference/tillr-watch-alert-workflow.md#D-AW5
  - ../../reference/tillr-watch-alert-workflow.md#D-AW14
  - ../../reference/tillr-watch-alert-workflow.md#D-AW17
  - ../tillr-utility-contracts/tillr-run.md
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#R-TW-DR2
  - ./decision-record-files.md#D-TW-DR1
  - ./windowed-ack-reopen.md#D-TW-WAR1
vantage:
  status-chip: true
---

# Carry `attempt` on `run.allocate` and reopen settled fingerprinted alerts only when their fingerprint changes

**Status:** 2026-11-30, verified at `b3013724fb7e`. [`D-TW-SFR1`](#D-TW-SFR1) through [`D-TW-SFR4`](#D-TW-SFR4) are not built yet (`rg -n 'Attempt\s+int' tools/tillr-run` returns nothing; `rg -n 'fingerprint' tools/tillr-watch/rules/drain-item-fifth-attempt.toml` returns nothing). Per [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1), this standalone decision record answers `conflict-run-item-request-bc89e27de0-a1-n1` on `item-request-bc89e27de0` with zero edits to [`../tillr-watch.md`](../tillr-watch.md) or existing [`../tillr-watch/`](./decision-record-files.md) records, paired with matching amendments in [`../../reference/tillr-watch-alert-workflow.md`](../../reference/tillr-watch-alert-workflow.md) ([`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)) and [`../tillr-utility-contracts/tillr-run.md`](../tillr-utility-contracts/tillr-run.md).

> **In short.** When a watch rule declares `when.fingerprint`, that fingerprint defines what constitutes one condition instance across multiple raw events, whereas an empty `when.fingerprint` means the rule declares none ([`D-TW20`](../tillr-watch.md#D-TW20)). Carrying integer `attempt` on `run.allocate`, hashing numeric scalars in `fingerprint`, and reopening a settled fingerprinted episode only when its fingerprint changes stops multi-run item attempts from waking the operator once per workflow node after the attempt's alert is settled.

**Why it matters.** On 2026-11-28 an item at its fifth attempt produced four notices for one attempt because `run.allocate` carried no `attempt` number, `365` of `1,366` item-attempt pairs at attempt five or later did not start on `-n1`, and `(episode).reopenCause` in [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go) reopened any settled episode whenever `newest.Seq > settled_seq` even when `newest.fingerprint == settled_fingerprint` ([§1](#1-the-2026-11-28-four-notices-for-one-attempt-fault-and-the-definition-conflict)).

**The shape.** Keep [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) (`tillr-watch ack`) and [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) (`tillr-watch silence`) untouched; add optional positive integer `attempt` to `run.Request` and `run.allocate` ([§2.1](#21-attempt-on-runrequest-and-runallocate-d-tw-sfr1)); hash numeric scalars in `fingerprint` and add integer `%` to rule expressions ([§2.2](#22-numeric-scalar-hashing-in-fingerprint-and-integer--in-expressions-d-tw-sfr2)); bound settled reopens on rules declaring `when.fingerprint` to `settled_fingerprint` ([§2.3](#23-reopening-settled-fingerprinted-episodes-only-on-fingerprint-change-d-tw-sfr3)); and switch [`drain-item-fifth-attempt.toml`](../../../tools/tillr-watch/rules/drain-item-fifth-attempt.toml) to `event.attempt` and `fingerprint = ["attempt"]` ([§2.4](#24-drain-item-fifth-attempt-matches-eventattempt-with-fingerprint--attempt-d-tw-sfr4)).

**Cost.** Optional `attempt` on `run.Request`, `tillr-run request`, and `run.allocate`; type-tagged numeric hashing in [`tools/tillr/watch/pattern.go`](../../../tools/tillr/watch/pattern.go) and `%` in [`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go); a fingerprint-presence guard in `(episode).reopenCause`; and updating [`drain-item-fifth-attempt.toml`](../../../tools/tillr-watch/rules/drain-item-fifth-attempt.toml) plus `just pack-sync`.

**Start at** [§2.3](#23-reopening-settled-fingerprinted-episodes-only-on-fingerprint-change-d-tw-sfr3).

**Needs your ruling:** None ([`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) and [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) stand unchanged; [`D-TW-SFR1`](#D-TW-SFR1) through [`D-TW-SFR4`](#D-TW-SFR4) in the [Decision Ledger](#decision-ledger) are designer decisions answering a 2026-11-28 operator request, not owner rulings, and the owner may overturn any part of them).

**Reads with:** [`../../reference/tillr-watch-alert-workflow.md`](../../reference/tillr-watch-alert-workflow.md) ([§3.1](../../reference/tillr-watch-alert-workflow.md#31-single-instance-watermarks-on-ack-and-settle), [`D-AW5`](../../reference/tillr-watch-alert-workflow.md#D-AW5), [`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14), [`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)), [`../tillr-watch.md`](../tillr-watch.md) ([`D-TW20`](../tillr-watch.md#D-TW20), [`D-TW32`](../tillr-watch.md#D-TW32), [`D-TW33`](../tillr-watch.md#D-TW33)), [`./windowed-ack-reopen.md`](./windowed-ack-reopen.md) (`ack` watermarks on rolling windows), and [`../tillr-utility-contracts/tillr-run.md`](../tillr-utility-contracts/tillr-run.md) (`request`, `run.request`, and `run.allocate` contracts).

---

## 1. The 2026-11-28 four-notices-for-one-attempt fault and the definition conflict

### 1.1 Verbatim 2026-11-28 operator request (`item-request-bc89e27de0`)

> Seen 2026-11-28. A rule that alerts when an item reaches its fifth attempt matches `run.allocate` by run id. After the operator settles the alert it reopens for every further run of the same attempt (four notices for one attempt). It cannot be fixed in a rule file: `run.allocate` carries no attempt number; an attempt's first run is not reliably `-n1` (365 of 1,366 item-attempt pairs at attempt five or later start on another node or a hashed id); rule expressions cannot extract a number from `run_id`; and a settled alert reopens as `new-instance` on any later match even when its fingerprint is unchanged (`tools/tillr/watch/eval.go`).
>
> This repository's own `drain-item-fifth-attempt` rule has the same shape.
>
> Wanted: `run.allocate` carries `attempt`, and a settled alert reopens only when its fingerprint changes.

### 1.2 Four code seams verified at `b3013724fb7e` and why the first build run stopped

1. **`run.allocate` omits the attempt ordinal.** `ClaimLease` in [`tools/tillr-run/run/lease.go`](../../../tools/tillr-run/run/lease.go) marshals `claim` (`run_id`, `item_id`, `backend`, `seat`, `workflow`, `node`, `lane_id`, `started_at`, `correlation_id`, `leased_until`), and `run.Request` in [`tools/tillr-run/run/exec.go`](../../../tools/tillr-run/run/exec.go) has no `Attempt` field, even though `Decision.Attempt` in [`tools/tillr-drain/drain/plan.go`](../../../tools/tillr-drain/drain/plan.go) already tracks the 1-based attempt ordinal across workflow nodes, reused-plan starts at `-n2`, hashed long IDs from `BoundRunIDBase` in [`tools/tillr-drain/internal/drainmodel/run_id.go`](../../../tools/tillr-drain/internal/drainmodel/run_id.go), designer resumes, and landing `squash-conflict` repair runs (`ConflictFixRunID` in [`tools/tillr-drain/drain/conflict.go`](../../../tools/tillr-drain/drain/conflict.go), where `run_id` retains the prior attempt's stem plus `-cfix` while `Decision.Attempt` advances).
2. **`fingerprint` hashes strings only.** `fingerprint` in [`tools/tillr/watch/pattern.go`](../../../tools/tillr/watch/pattern.go) checks `lookup(name).(string)` and writes a single `0` byte for every non-string value, so an integer payload field such as `"attempt": 5` hashes identically to `"attempt": 10` and to a missing field unless numeric scalars receive canonical tagged encoding.
3. **`(episode).reopenCause` falls through to `newest.Seq > settledSeq` even when `when.fingerprint` is unchanged.** In [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), `(episode).reopenCause` checks `newest.fingerprint != settledFP` first and then, for every non-`lag_behind` rule, checks `if newest.Seq > settledSeq { return "new-instance" }`. On a four-node `planned-build@v1` attempt (`-a5-n1`, `-a5-n2`, `-a5-n3`, `-a5-n4`), settling after `-a5-n1` still reopens three more times during attempt `5`.
4. **Why build run `run-item-request-bc89e27de0-a1-n1` raised `OBSTACLE: definition` (`conflict-run-item-request-bc89e27de0-a1-n1`).** In [`../../reference/tillr-watch-alert-workflow.md`](../../reference/tillr-watch-alert-workflow.md), designer decisions [`D-AW5`](../../reference/tillr-watch-alert-workflow.md#D-AW5) and [`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14) plus [§3.1](../../reference/tillr-watch-alert-workflow.md#31-single-instance-watermarks-on-ack-and-settle) item 2 equated a new settled instance on event rules with any newer matching event past `settled_seq`, without distinguishing rules that declare `when.fingerprint` from rules that declare none ([`D-TW20`](../tillr-watch.md#D-TW20)).

### 1.3 Why owner rulings `R-AW4` and `R-AW5` remain intact

- **[`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) (owner, 2026-11-23, verbatim in [`./windowed-ack-reopen.md`](./windowed-ack-reopen.md): `"yes, you should be able to acknowledge it, but it shouldn't ignore it like you go and fix it. And it's only you should be able to acknowledge one instance of that event"`):** governs `tillr-watch ack` (`state = 'acknowledged'`), which this design leaves unchanged, and states the principle that covering one instance must never ignore later instances.
- **[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) (owner, 2026-11-23):** governs continuing suppression across distinct instances via `tillr-watch silence` (`watch_silences`), which also stays unchanged.
- **What constitutes one instance on `settle` when a rule declares `when.fingerprint`:** a rule declares `when.fingerprint` (`len(r.When.Fingerprint) > 0`, [`D-TW32`](../tillr-watch.md#D-TW32)) specifically when multiple raw events or poll observations describe the same underlying condition instance — all runs of `attempt = 5` on an item, repeated scans of the same `process_keys` ([`D-TW89`](../tillr-watch.md#D-TW89)), or repeated scans of the same `(run_id, head_sha, branch)` worktree ([`ended-run-scratch-worktree.md`](./ended-run-scratch-worktree.md)). Keeping a settled episode settled while matching events carry the same non-empty `settled_fingerprint` covers that single fingerprinted instance without muting any later instance whose fingerprint differs (`attempt = 10`, or `attempt = 6` on an every-attempt rule). Conversely, a rule that omits `when.fingerprint` (`len(r.When.Fingerprint) == 0`) produces `condition_fingerprint == ""` on every event ([`D-TW20`](../tillr-watch.md#D-TW20)); ignoring `settled_seq` there would permanently mute later instances on unwindowed rules, violating [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) and [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5).

---

## 2. Design (`D-TW-SFR1`–`D-TW-SFR4`)

*Every decision in this section (`D-TW-SFR1` through `D-TW-SFR4`) is a designer decision answering the 2026-11-28 operator request (`item-request-bc89e27de0`); none is an owner ruling, and the owner may overturn any part of them.*

### 2.1 `attempt` on `run.Request` and `run.allocate` (`D-TW-SFR1`)

1. **`tools/tillr-run` request and allocation schema.**
   - Add `Attempt int \`json:"attempt,omitempty"\`` to `run.Request` in [`tools/tillr-run/run/exec.go`](../../../tools/tillr-run/run/exec.go) and to `claim` in [`tools/tillr-run/run/lease.go`](../../../tools/tillr-run/run/lease.go), copying `Attempt: req.Attempt` in `ClaimLease`.
   - When `req.Attempt == 0`, `omitempty` omits `"attempt"` from both `run.request` and `run.allocate` JSON payloads so non-attempt runs (such as alert triage runs on `SeatTriage` or standalone `tillr-run` invocations that represent no item attempt) never record a synthetic `0`.
   - When `req.Attempt < 0`, `validateRequest` / `ClaimLease` in `tools/tillr-run/run` and `requestFace` in [`tools/tillr-run/main.go`](../../../tools/tillr-run/main.go) refuse the request with usage exit `2` (`record.ExitUsage`), matching negative `timeout_ms` refusal and [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2).
   - Add optional `--attempt <n>` (`int`, default `0`) to `tillr-run request` in [`tools/tillr-run/main.go`](../../../tools/tillr-run/main.go), populating `req.Attempt`.
2. **`tools/tillr-drain` attempt stamping.**
   - In `stampDecisionRequest(d Decision, req *run.Request)` in [`tools/tillr-drain/drain/plan.go`](../../../tools/tillr-drain/drain/plan.go), stamp `req.Attempt = d.Attempt` whenever `d.Attempt > 0`. Because ordinary dispatches, workflow node starts (`-n1`, reused-plan `-n2`, fan-out `-g*`), hashed `BoundRunIDBase` dispatches, restarts, parallel/workflow failovers, quota continuations, designer resumes, evaluator runs, and landing `squash-conflict` repair runs all flow through `stampDecisionRequest`, every item attempt allocation receives its exact 1-based `Attempt`.
   - In `judgeCandidate` in [`tools/tillr-drain/drain/judge.go`](../../../tools/tillr-drain/drain/judge.go) (for the compatibility `review`-seat judge path when `c.Evaluator == nil`), propagate `c.Request.Attempt` when `c.Request != nil && c.Request.Attempt > 0`, or `attemptFromRunID(c.ItemID, c.RunID)` when `c.Request` is absent in synthetic callers; in `paused_judge_unreadable.go` ([`tools/tillr-drain/drain/paused_judge_unreadable.go`](../../../tools/tillr-drain/drain/paused_judge_unreadable.go)), set `d.Attempt` from `attemptFromRunID(itemID, info.runID)` when `> 0` so resumed unreadable-judge dispatches also stamp `Attempt` when parseable.
   - Non-item dispatches such as `dispatchAlertTriage` in [`tools/tillr-drain/drain/alert_triage.go`](../../../tools/tillr-drain/drain/alert_triage.go) leave `req.Attempt == 0` (`attempt` omitted).

### 2.2 Numeric scalar hashing in `fingerprint` and integer `%` in expressions (`D-TW-SFR2`)

1. **Canonical numeric scalar encoding in `fingerprint` ([`tools/tillr/watch/pattern.go`](../../../tools/tillr/watch/pattern.go)).**
   - Keep `len(names) == 0` returning `""` ([`D-TW20`](../tillr-watch.md#D-TW20)).
   - For each field `name` in `names`, encode `v := lookup(name)` into the SHA-256 preimage with disjoint type tags so strings, numbers, booleans, and absent/non-scalar values never collide:
     - `string`: tag `\x01` + 8-byte big-endian `uint64(len(s))` + UTF-8 bytes of `s` (unchanged).
     - Numeric scalar (`int`, `int64`, `json.Number`, where `text := numberText(v)` is non-empty): normalize `(digits, exp) := decimalParts(text)` (from [`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go)) into canonical decimal string `canon := digits + "e" + exp.String()`, and write tag `\x02` + 8-byte big-endian `uint64(len(canon))` + ASCII bytes of `canon`. Thus `int(5)`, `int64(5)`, `json.Number("5")`, and `json.Number("5.0")` produce the identical `\x02` digest, distinct from string `"5"` (`\x01`) and from missing/`null` (`\x00`).
     - `bool`: tag `\x03` followed by `\x01` (`true`) or `\x00` (`false`).
     - `nil`, `[]any`, `map[string]any`, or any other non-scalar value: single `\x00` byte (unchanged).
   - Update `TestWatchFingerprintEncodingAndSource` in [`tools/tillr/watch/lifecycle_test.go`](../../../tools/tillr/watch/lifecycle_test.go) to assert the tagged `\x02` (`"42e0"`) and `\x03\x01` (`true`) bytes alongside `\x01` strings and `\x00` missing/list/object/null values, and update `extractVariables` in [`tools/tillr/watch/variables.go`](../../../tools/tillr/watch/variables.go) to format non-string scalar `[rule.variables]` values via `formatEventScalar`.
2. **Integer remainder `%` in watch rule expressions ([`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go)).**
   - Lex `%` as a single-character operator token and parse left-associative `a % b` at multiplicative precedence (tighter than `==`, `!=`, `<`, `<=`, `>`, `>=`, `in`, `not in`, `matches`, `contains`).
   - Refuse a literal zero divisor (`% 0` or `% -0`) at parse time in `ParseExpression` so rule loading and `tillr watch lint` reject invalid rules immediately.
   - At evaluation time, evaluate both operands with `integer(v)` (`int`, `int64`, integer `json.Number`): when both are valid `int64` values and the right operand `b != 0` (handling `math.MinInt64 % -1` as `int64(0)` without overflow), return `a % b` as `int64`; if either operand is absent/non-integer (for example `event.attempt` omitted on a triage run) or `b == 0` dynamically, return `nil` so surrounding comparisons (`event.attempt % 5 == 0`) evaluate cleanly to `false`.

### 2.3 Reopening settled fingerprinted episodes only on fingerprint change (`D-TW-SFR3`)

Amend [`D-AW5`](../../reference/tillr-watch-alert-workflow.md#D-AW5), [`D-AW14`](../../reference/tillr-watch-alert-workflow.md#D-AW14), and [§3.1](../../reference/tillr-watch-alert-workflow.md#31-single-instance-watermarks-on-ack-and-settle) item 2 of [`../../reference/tillr-watch-alert-workflow.md`](../../reference/tillr-watch-alert-workflow.md) (recorded there as [`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17)) for `ep.settlementState == "settled"` in `(episode).reopenCause` ([`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), shared by `Evaluator` and `SourceEvaluator`):

1. **Rules that declare `when.fingerprint` (`len(r.When.Fingerprint) > 0`).**
   - Let `settledFP` be `ep.settledFingerprint.String` when `ep.settledFingerprint.Valid`, else `ep.conditionFingerprint`.
   - Record on `observation` (computed alongside `fingerprint(r.When.Fingerprint, lookup)` in [`tools/tillr/watch/pattern.go`](../../../tools/tillr/watch/pattern.go)) whether at least one field named in `r.When.Fingerprint` resolved to a supported non-`nil` scalar (`string`, number, or `bool`) on that observation (`hasFingerprintScalar`).
   - **Fingerprint changed:** if `newest.fingerprint != settledFP` and `(newest.Seq >= ep.last || !ep.settledSeq.Valid || newest.Seq > ep.settledSeq.Int64)`, return `"new-instance"` (which `reconcile` in [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go) and `reconcileRule` in [`tools/tillr/watch/source.go`](../../../tools/tillr/watch/source.go) upgrade to `"recurred-after-item-<state>"` or `"silence-item-<state>"` when `tracking_item_id` is in a terminal item state).
   - **Fingerprint unchanged with a concrete scalar value (`newest.fingerprint == settledFP && newest.hasFingerprintScalar`):** return `""` even when `newest.Seq > settledSeq` (and even if an unrelated or linked item landed mid-attempt while the fingerprinted instance is unchanged). `reconcile` and `reconcileRule` still update `last_observed_seq`, `last_observed_at`, `observation_count`, `bundle_json`, and `variables_json` quietly on the settled episode without emitting `watch.alert.reopened` or waking `wait` / `triage`.
   - **Unproved/missing fingerprint guard (no silent fallback, [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2)):** if `!newest.hasFingerprintScalar` (every field in `r.When.Fingerprint` was missing, `null`, or non-scalar on `newest`), fall through to the `newest.Seq > settledSeq` check so two events that both lacked the fingerprinted payload field cannot hash to identical `\x00...` digests and silently mute later instances.
2. **Rules that declare no `when.fingerprint` (`len(r.When.Fingerprint) == 0`), `ack`, and `silence`.**
   - Unchanged: `lag_behind` rules reopen on `settled_lag_pair` / `reopen_when`; projection-only `predicate_match` rules check projection state; event rules without `when.fingerprint` reopen when `newest.Seq > settledSeq`; `tillr-watch ack` (`ep.state == "acknowledged"`) keeps single-observation / windowed-ack reopen under [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) and [`D-TW-WAR1`](./windowed-ack-reopen.md#D-TW-WAR1); and `tillr-watch silence` (`ep.state == "silenced"`) keeps post-landing reopen when `newest.Seq > landedSeq` under [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) and [`D-AW15`](../../reference/tillr-watch-alert-workflow.md#D-AW15).

### 2.4 `drain-item-fifth-attempt` matches `event.attempt` with `fingerprint = ["attempt"]` (`D-TW-SFR4`)

Update [`tools/tillr-watch/rules/drain-item-fifth-attempt.toml`](../../../tools/tillr-watch/rules/drain-item-fifth-attempt.toml) (and mirror to `yolo-packs/tillr/` via `just pack-sync`):

```toml
[rule.when]
group_by = "item_id"
pattern = "predicate_match"
match = 'event.kind == "run.allocate" and event.attempt >= 5 and event.attempt % 5 == 0'
clear_when = 'event.kind == "land.landing" and event.result == "landed"'
fingerprint = ["attempt"]

[rule.guidance]
summary = "{{subject}} started attempt {{event.attempt}} ({{event.run_id}}) without landing"
```

- **Preserves the 2026-11-27 milestone cadence (`9b2755a8d4`):** only fifth-attempt milestones (`5, 10, 15, ...`) match, so settling an alert on attempt `5` stays quiet across attempts `6..9` and reopens at attempt `10` (`attempt = 10` changes `settled_fingerprint` from `5` to `10`).
- **Elimates `run_id` regex coupling and same-attempt reopens:** an attempt whose first run is `-n2` (reused plan), a plain `run-<id>-a5` run, a hashed `BoundRunIDBase` ID, or a landing `squash-conflict` `-cfix` run whose `Decision.Attempt` is `5` opens the episode from `event.attempt` directly; once settled on attempt `5`, every remaining run of attempt `5` (`-a5-n2`, `-a5-n3`, `-a5-n4`, `-restart`, `-failover`, `-judge`) carries `attempt = 5` and stays settled with zero extra notices.
- **Consumer rules that alert on every attempt from five onward:** write `match = 'event.kind == "run.allocate" and event.attempt >= 5'` with `fingerprint = ["attempt"]`, getting one alert on attempt `5`, zero reopens across further runs of attempt `5` after `settle`, and one reopen when attempt `6` starts.

---

## 3. Answering `conflict-run-item-request-bc89e27de0-a1-n1` and observable verification

All blocked criteria (`c1`, `c5`, `c6`, `c7`, `c8`) are unblocked for `NEXT-ACTOR: build`:

1. **`tools/tillr-run` and `tools/tillr-drain` (`D-TW-SFR1`):** unit tests verify `tillr-run request --attempt` and `ClaimLease` emit `"attempt": <n>` on `run.allocate` when `Attempt > 0`, omit `"attempt"` when `Attempt == 0`, and refuse `Attempt < 0` with exit `2`; `tillr-drain` tests verify `run.allocate` carries `attempt` across multi-node workflow runs, reused-plan `-n2` starts, hashed `BoundRunIDBase` run IDs, `-judge` runs, and `-cfix` runs while omitting `attempt` on alert triage runs.
2. **`tools/tillr/watch` (`D-TW-SFR2`, `D-TW-SFR3`):** unit tests in both `Evaluator` (`Store`) and `SourceEvaluator` (`SQLiteState` / in-memory `ObservationSource`) verify numeric/boolean scalar hashing in `fingerprint`, `%` evaluation and `% 0` parse refusal in `expression.go`, settled fingerprinted episodes staying settled across later matching events with the same scalar fingerprint (`observation_count` and `last_observed_seq` advancing with zero `watch.alert.reopened` events) and reopening as `"new-instance"` (or `"recurred-after-item-<state>"`) when the fingerprint changes or when all fingerprinted fields are `nil`, while rules without `when.fingerprint` and `ack` still reopen on `newest.Seq > settled_seq` / `acked_seq`.
3. **`tools/tillr-watch` (`D-TW-SFR4`):** [`tools/tillr-watch/item_fifth_attempt_rule_test.go`](../../../tools/tillr-watch/item_fifth_attempt_rule_test.go) verifies [`drain-item-fifth-attempt.toml`](../../../tools/tillr-watch/rules/drain-item-fifth-attempt.toml) across attempts `1..4`, multi-node attempt `5` (`-a5-n1` through `-a5-n4` plus `-restart`, `-failover`, `-judge`) settled after the first run with zero same-attempt reopens, non-`-n1` and hashed `BoundRunIDBase` starts at attempt `5`, quiet attempts `6..9`, and reopen at attempt `10`, with `just pack-sync` clean.

---

## Decision Ledger

Every row below is a designer decision answering the 2026-11-28 operator request (`item-request-bc89e27de0`); none is an owner ruling, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TW-SFR1"></a>**D-TW-SFR1** | **Designer's decision from a 2026-11-28 operator request (not an owner ruling; the owner may overturn it).** Add `Attempt int \`json:"attempt,omitempty"\`` to `run.Request` (`tools/tillr-run/run/exec.go`), `tillr-run request --attempt <n>` (`tools/tillr-run/main.go`), and `run.allocate` (`ClaimLease` in `tools/tillr-run/run/lease.go`), omitting `attempt` when `0` and refusing `< 0` with exit `2`; stamp `Decision.Attempt` onto `run.Request` in `stampDecisionRequest` (`tools/tillr-drain/drain/plan.go`), compatibility `judgeCandidate` (`tools/tillr-drain/drain/judge.go`), and `paused_judge_unreadable.go`, leaving non-attempt runs (such as alert triage) at `0`. | 2026-11-30, designer | [§2.1](#21-attempt-on-runrequest-and-runallocate-d-tw-sfr1) | No |
| <a id="D-TW-SFR2"></a>**D-TW-SFR2** | **Designer's decision from a 2026-11-28 operator request (not an owner ruling; the owner may overturn it).** Extend `fingerprint` in `tools/tillr/watch/pattern.go` to hash numeric scalars (`\x02` + length + normalized `<digits>e<exp>` from `decimalParts`) and booleans (`\x03\x01` / `\x03\x00`) alongside strings (`\x01`) and missing/non-scalar values (`\x00`), format non-string scalar `[rule.variables]` values via `formatEventScalar` in `tools/tillr/watch/variables.go`, and add integer remainder `%` (`a % b` on `integer` operands, refusing literal `% 0` in `ParseExpression` and returning `nil` on non-integer or runtime zero operands) in `tools/tillr/watch/expression.go`. | 2026-11-30, designer | [§2.2](#22-numeric-scalar-hashing-in-fingerprint-and-integer--in-expressions-d-tw-sfr2) | No |
| <a id="D-TW-SFR3"></a>**D-TW-SFR3** | **Designer's decision from a 2026-11-28 operator request, within [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) and [`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) and paired with [`D-AW17`](../../reference/tillr-watch-alert-workflow.md#D-AW17) (not an owner ruling; the owner may overturn it).** On a settled episode (`settlement_state == "settled"`) whose rule declares `when.fingerprint` (`len(r.When.Fingerprint) > 0`), `(episode).reopenCause` in `tools/tillr/watch/eval.go` reopens only when `newest.fingerprint != settledFP` (for a newer or rule-changed observation) or when no field in `r.When.Fingerprint` resolved to a supported non-`nil` scalar on `newest` and `newest.Seq > settledSeq`, keeping later matching events with the same concrete fingerprint settled while refreshing `last_observed_seq`, `observation_count`, and `bundle_json`; rules with empty `when.fingerprint` (`D-TW20`), `lag_behind` rules, projection-only rules, `ack`, and `silence` keep their existing reopen rules. | 2026-11-30, designer | [§2.3](#23-reopening-settled-fingerprinted-episodes-only-on-fingerprint-change-d-tw-sfr3) | No |
| <a id="D-TW-SFR4"></a>**D-TW-SFR4** | **Designer's decision from a 2026-11-28 operator request (not an owner ruling; the owner may overturn it).** Update `tools/tillr-watch/rules/drain-item-fifth-attempt.toml` to `match = 'event.kind == "run.allocate" and event.attempt >= 5 and event.attempt % 5 == 0'` and `fingerprint = ["attempt"]` (with `summary = "{{subject}} started attempt {{event.attempt}} ({{event.run_id}}) without landing"` and `just pack-sync`), eliminating `run_id` regex matching so non-`-n1` and hashed-ID starts match by `event.attempt` and settling a milestone attempt (`5, 10, 15, ...`) never reopens on further runs of that same attempt. | 2026-11-30, designer | [§2.4](#24-drain-item-fifth-attempt-matches-eventattempt-with-fingerprint--attempt-d-tw-sfr4), [§3](#3-answering-conflict-run-item-request-bc89e27de0-a1-n1-and-observable-verification) | No |
