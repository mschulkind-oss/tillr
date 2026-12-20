---
title: "Record prior operator-stop provenance on drain.build-started for drain-unrequested-start"
author: "Agent"
date: 2026-12-20
status: accepted
stage: DECIDED
stage-since: 2026-12-20
tags: [tillr, watch, drain, restart, alerting, design]
summary: "Record drain.loop-ended on clean operator stops (StopOperatorStop with a minted session_id), correlate it in publishDrainBuild to set prior_operator_stop=true on drain.build-started, and exclude prior_operator_stop=true from drain-unrequested-start so intentional same-domain stop-then-start relaunches stay quiet while faults and same-domain abrupt restarts still alert."
next: "Build D-TW-OS1 across tools/tillr-drain/internal/storelog/loop_ended.go, tools/tillr-drain/drain/storelog_bridge.go, tools/tillr-drain/restart/restart.go, tools/tillr-drain/drain/restart.go, tools/tillr-watch/rules/drain-unrequested-start.toml, docs/reference/tillr-restart.md, just pack-sync, and unit/rule tests; the owner may review D-TW-OS1."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW4
  - ../tillr-watch.md#D-TW44
  - ../tillr-watch.md#D-TW71
  - ../tillr-watch.md#D-TW73
  - ../tillr-watch.md#D-TW74
  - ../tillr-watch.md#D-TW82
  - ../tillr-watch.md#OQ-TW2
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#R-TW-DR2
  - ./decision-record-files.md#D-TW-DR1
related:
  - ../../reference/tillr-restart.md
  - ../../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Record prior operator-stop provenance on `drain.build-started` for `drain-unrequested-start`

**Status:** 2026-12-20, verified at `d7597b6f1356`. Nothing specified in [`D-TW-OS1`](#D-TW-OS1) is
built yet (`rg -n 'prior_operator_stop|PriorOperatorStop' tools` returns nothing, and
`Loop.recordLoopEnded` in [`tools/tillr-drain/drain/storelog_bridge.go`](../../../tools/tillr-drain/drain/storelog_bridge.go)
still returns early for every stop reason other than `StopFault`). Per owner ruling
[`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1),
this decision record lives in its own standalone file under `docs/design/tillr-watch/` and edits
zero lines of [`../tillr-watch.md`](../tillr-watch.md).

> **In short.** Stopping `tillr-drain loop` cleanly by signal (`SIGTERM`/`SIGINT`) without an
> earlier `tillr drain stop` writes `"stop": "operator-stop"` only to the loop result file under
> `.tillr/loop/` and appends no `drain.loop-ended` event to the store. Starting a fresh loop in the
> same process domain (such as after a binary upgrade) then publishes `drain.build-started` with
> `restart_request`, `stop_request`, `initial`, and `session_relaunch` all empty or false, firing a
> false-positive `drain-unrequested-start` warning. Recording `drain.loop-ended` on clean
> `StopOperatorStop` exits (when `session_id` is set), correlating that event by `session_id` and
> `seq` in `publishDrainBuild` to set `prior_operator_stop: true` on `drain.build-started`, and
> adding `not (event.prior_operator_stop == true)` to `drain-unrequested-start` keeps intentional
> same-domain stop-then-start relaunches quiet while preserving alerts on faults, same-domain
> abrupt terminations, and same-domain or live-lease foreign concurrent starts (leaving `D-TW82`'s
> foreign-domain `session_relaunch` classifier unchanged).

**Why it matters.** A filed operator request asks that intentional stop-then-start relaunches
(such as manual binary upgrades) stay quiet on `drain-unrequested-start` while faults and abrupt
restarts still alert. That request fits the broader operational posture in
[`operating-rulings.md` Section 1.1](../../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)
(steady-state drain activity, including automatic `tillr-roll` upgrades, must not wake or involve
the whale) and [Section 1.4](../../reference/operating-rulings.md#14-standing-restart-authority-and-lane-target-sanctity)
(the whale has standing permission to hand-restart the keeper or loop when a restart clears a jam
or picks up a critical build), though the specific foreground-alert requirement for manual
stop-then-start upgrades originates from the filed request rather than from those owner rulings.

**The shape.** `Loop.recordLoopEnded` records `drain.loop-ended` (`stop: "operator-stop"`) on clean
operator stops for started sessions; when `carriedRestart == ""` and `publishDrainBuild`'s startup
query selects a prior `drain.build-started` (`role == "drain"`, rather than `drain.stop-requested`),
`publishDrainBuild` correlates that store event against the selected prior build and stamps
`prior_operator_stop: true` on `restart.BuildFact`; `drain-unrequested-start` excludes
`event.prior_operator_stop == true` without overloading `stop_request` ([`D-TW71`](../tillr-watch.md#D-TW71))
or `session_relaunch` ([`D-TW82`](../tillr-watch.md#D-TW82)).

**Cost.** One focused build across `tools/tillr-drain`, `tools/tillr-watch/rules/drain-unrequested-start.toml`,
`docs/reference/tillr-restart.md`, `just pack-sync`, and unit/rule tests — with zero DDL
migrations, zero filesystem fallbacks, and zero watch-engine changes.

**Start at [§2](#2-recorded-facts-and-provenance-contract-d-tw-os1)** for the store-event and
`BuildFact` contract, [§3](#3-watch-rule-predicate-and-guidance-d-tw-os1) for the watch rule update,
and [§4](#4-build-scope-and-verification-d-tw-os1) for the build files and test cases.

**Needs your ruling:** None. Standing owner rulings [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1),
[`R-TW-DR2`](./decision-record-files.md#R-TW-DR2), [`OQ-TW2`](../tillr-watch.md#OQ-TW2),
[`D-TW73`](../tillr-watch.md#D-TW73), and [`operating-rulings.md` Section 2.2a](../../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)
govern; [`D-TW-OS1`](#D-TW-OS1) is the designer's decision answering a filed operator request and
may be overturned by the owner.

**Reads with:** [`../tillr-watch.md`](../tillr-watch.md) ([§5.12](../tillr-watch.md#512-requested-stop-and-start-quiet-on-drain-unrequested-start-d-tw71)
and [§5.19](../tillr-watch.md#519-session-relaunch-provenance-on-drain-unrequested-start-d-tw82)),
[`./decision-record-files.md`](./decision-record-files.md), and
[`../../reference/tillr-restart.md`](../../reference/tillr-restart.md).

---

## 1. Diagnosis on `d7597b6f1356` and Authority Boundary

### 1.1 Why clean same-domain operator-stop relaunches fire `drain-unrequested-start` today

On `d7597b6f1356`, `drain-unrequested-start`
([`tools/tillr-watch/rules/drain-unrequested-start.toml`](../../../tools/tillr-watch/rules/drain-unrequested-start.toml))
matches `drain.build-started` (`role == "drain"`) when all four provenance fields are empty or
false: `restart_request` ([`D-TW44`](../tillr-watch.md#D-TW44)), `stop_request`
([`D-TW71`](../tillr-watch.md#D-TW71)), `initial` ([`D-TW71`](../tillr-watch.md#D-TW71)), and
`session_relaunch` ([`D-TW82`](../tillr-watch.md#D-TW82), built on trunk in
[`tools/tillr-drain/drain/restart.go`](../../../tools/tillr-drain/drain/restart.go) and
[`tools/tillr-drain/restart/restart.go`](../../../tools/tillr-drain/restart/restart.go)).

When an operator stops a running loop cleanly via signal (`SIGTERM` or `SIGINT`, such as during a
binary upgrade without running `tillr drain stop`):

1. `Loop.Run` in [`tools/tillr-drain/drain/loop.go`](../../../tools/tillr-drain/drain/loop.go)
   exits with `result.Stop = StopOperatorStop` (`"operator-stop"`).
2. Deferred `Loop.recordResult` in [`tools/tillr-drain/drain/looprecord.go`](../../../tools/tillr-drain/drain/looprecord.go)
   calls `l.recordLoopEnded(*result)` and writes `.tillr/loop/drain-<stamp>.json` with
   `"stop": "operator-stop"` via `RecordLoopResult`.
3. `Loop.recordLoopEnded` in [`tools/tillr-drain/drain/storelog_bridge.go`](../../../tools/tillr-drain/drain/storelog_bridge.go)
   returns early whenever `result.Stop != StopFault` (asserted by
   `TestALoopThatEndsOnAnErrorRecordsItsEnd` in
   [`tools/tillr-drain/drain/run_start_failure_test.go`](../../../tools/tillr-drain/drain/run_start_failure_test.go)),
   so no `drain.loop-ended` event is appended to the store.
4. On the next fresh `tillr-drain loop` start in the same process domain, `publishDrainBuild` in
   [`tools/tillr-drain/drain/restart.go`](../../../tools/tillr-drain/drain/restart.go) reads only
   store events and `drain_sessions`. It sees the prior `drain.build-started` (not
   `drain.stop-requested`), `classifySessionRelaunchState` returns `false` at its first guard
   because `prevOwner.Domain == here.Domain`, and `drain.build-started` is published with all four
   quiet provenance fields absent or false — firing `drain-unrequested-start`.

### 1.2 Authority boundary: owner rulings versus designer decision

Five standing owner rulings govern this record without modification:

- **One file per new watch decision record ([`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), 2026-11-25):**
  every new `tillr-watch` decision record lives in its own standalone file under
  `docs/design/tillr-watch/`, with zero edits to [`../tillr-watch.md`](../tillr-watch.md).
- **No fallbacks ([`R-TW-DR2`](./decision-record-files.md#R-TW-DR2), 2026-11-16):** provenance
  reads one authoritative store fact (`drain.loop-ended`), with no fallback to `.tillr/loop/` JSON
  files on disk and no legacy unkeyed-session fallback.
- **No automatic remedies ([`OQ-TW2`](../tillr-watch.md#OQ-TW2), 2026-11-21):** the rule alerts
  only and executes nothing.
- **No `"expected"` firing-alarm text ([`D-TW73`](../tillr-watch.md#D-TW73), 2026-11-22):** no
  rule or alert text calls a firing alarm `"expected"`. Together with
  [`D-TW74`](../tillr-watch.md#D-TW74) (guidance for `drain-unrequested-start` says what to check
  and nothing about normality) and the existing `TestDrainUnrequestedStartRule` check in
  [`tools/tillr-watch/drain_unrequested_start_rule_test.go`](../../../tools/tillr-watch/drain_unrequested_start_rule_test.go)
  rejecting the substring `"expected"` in `[rule.guidance]`, `[rule.guidance]` omits `"expected"`.
- **Open-question gate ([`operating-rulings.md`, Section 2.2a](../../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), 2026-12-02):**
  zero open questions is preferred when standing rulings and standard engineering settle the
  mechanism.

The requirement to keep intentional stop-then-start relaunches quiet on `drain-unrequested-start`
comes from **the filed operator request (2026-12-20)** — not from an owner ruling (while consistent
with the rationale of [`operating-rulings.md` Section 1.1](../../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)
and [Section 1.4](../../reference/operating-rulings.md#14-standing-restart-authority-and-lane-target-sanctity),
which respectively keep steady-state drain activity including automatic `tillr-roll` upgrades from
waking the whale and grant standing hand-restart permission to clear a jam or pick up a critical
build, neither establishes a manual stop-then-start foreground-alert requirement as an owner
ruling). Everything in [`D-TW-OS1`](#D-TW-OS1) — including emitting `drain.loop-ended` on
`StopOperatorStop`, naming `prior_operator_stop` on `restart.BuildFact`, the correlation query in
`publishDrainBuild`, the `drain-unrequested-start` predicate and guidance update, and the rejected
alternatives — is **the designer's decision answering that filed operator request, not an owner
ruling, and the owner may overturn any part of it**.

---

## 2. Recorded Facts and Provenance Contract ([`D-TW-OS1`](#D-TW-OS1))

*Non-owner decision (designer's decision answering a filed operator request; the owner may overturn
any part of this section). Extends [`D-TW71`](../tillr-watch.md#D-TW71) and
[`D-TW82`](../tillr-watch.md#D-TW82) backward-only without changing the semantics of `stop_request`
or `session_relaunch`.*

### 2.1 Record `drain.loop-ended` on clean operator stops for started sessions

In [`tools/tillr-drain/drain/storelog_bridge.go`](../../../tools/tillr-drain/drain/storelog_bridge.go),
`Loop.recordLoopEnded` reads `l.sessionID` and `l.sessionInitialized` under `l.mu` and records
`drain.loop-ended` via `storelog.RecordLoopEnded` for both `StopFault` and `StopOperatorStop`:

- **`result.Stop == StopFault`:** unchanged — always appends `drain.loop-ended` with
  `stop: "fault"` (even when `l.sessionID == ""`, using object ID `"loop"`).
- **`result.Stop == StopOperatorStop`:** appends `drain.loop-ended` with `stop: "operator-stop"`
  and `session_id: l.sessionID` **only when `l.sessionID != ""`**. A process cancelled before
  `publishDrainBuild` or `refreshSession` mints a `session_id` (for example during
  `CheckTrunkWorktree`) never started a loop session and writes no `drain.loop-ended` event, so it
  cannot mask an earlier crashed session.
- **All other stop reasons** (such as `StopQueueDrained`, `StopQueueStalled`, `StopLanesLeased`,
  `StopRestarted`, `StopHostBoundaryViolation`, and `StopGateHarnessError`): unchanged — do not
  append `drain.loop-ended`.

Update the doc comment on `LoopEndedKind` in
[`tools/tillr-drain/internal/storelog/loop_ended.go`](../../../tools/tillr-drain/internal/storelog/loop_ended.go)
to state that `drain.loop-ended` records fault exits and clean operator stops for started sessions.

#### Compatibility with every existing reader of `drain.loop-ended`

Verified against every reader of `drain.loop-ended` on `d7597b6f1356`:

- [`tools/tillr-watch/rules/drain-loop-fault.toml`](../../../tools/tillr-watch/rules/drain-loop-fault.toml)
  matches `event.stop == "fault"` only; [`tools/tillr-watch/loop_fault_rule_test.go`](../../../tools/tillr-watch/loop_fault_rule_test.go)
  already verifies that `drain.loop-ended` with `wire.StopOperatorStop` (`"operator-stop"`, already
  defined in [`tools/tillr-watch/internal/wire/wire.go`](../../../tools/tillr-watch/internal/wire/wire.go))
  does not open `drain-loop-fault`.
- [`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../../tools/tillr-watch/rules/trunk-proof-lag.toml)
  uses `event.kind == "drain.loop-ended"` in `clear_when` on `trunk-proof-stalled` without
  filtering by `session_id` or `stop` reason. In normal single-loop sequential operation, a clean
  operator stop clears an in-flight `trunk-proof-stalled` episode when the loop stops. **Changed
  outcome under concurrent overlapping loops:** if Loop A starts, Loop B starts concurrently and
  opens a `trunk-proof-stalled` episode, and Loop A then cleanly stops while Loop B remains
  stalled, Loop A's `drain.loop-ended` event clears Loop B's episode (previously Loop A's clean
  stop emitted no `drain.loop-ended`). [`D-TW-OS1`](#D-TW-OS1) accepts this existing global
  `clear_when` rule unchanged because overlapping live drain loops are already an abnormal
  condition and narrowing `trunk-proof-stalled` to per-session clearing is outside this item's
  scope.
- `classifySessionRelaunchState` in [`tools/tillr-drain/drain/restart.go`](../../../tools/tillr-drain/drain/restart.go)
  filters `json_extract(payload, '$.stop') = 'fault'`, so `stop == "operator-stop"` never blocks
  foreign-domain `session_relaunch` (and is not used as positive death evidence).
- `isLoopHealthyForEscalation` in [`tools/tillr/watch/escalation.go`](../../../tools/tillr/watch/escalation.go)
  first checks for unresolved episodes in `drain-loop-fault`, `drain-loop-no-pass`,
  `drain-backend-closed`, or `drain-store-busy`, and then compares global `MAX(seq)` of
  `drain.loop-ended` against global `MAX(seq)` of `drain.build-started` with neither a
  `session_id` comparison nor a `stop` filter. In normal single-loop sequential operation, emitting
  `drain.loop-ended` on clean operator stops causes that sequence comparison (`endedSeq > startedSeq`)
  to return `false` while the loop is stopped; once the fresh loop publishes `drain.build-started`,
  `startedSeq > endedSeq` reverses the sequence check (so `isLoopHealthyForEscalation` returns
  `true` provided no unresolved episode in its preceding alert guard keeps it `false`). **Changed
  outcome under concurrent overlapping loops:** if Loop A starts, Loop B starts concurrently while
  Loop A is still live, and Loop A then cleanly stops while Loop B remains running, Loop A's
  `drain.loop-ended` event follows Loop B's `drain.build-started` event (`endedSeq > startedSeq`)
  and makes the unchanged global-`MAX(seq)` check return `false` even though Loop B is still
  running (previously Loop A's clean stop emitted no `drain.loop-ended`). [`D-TW-OS1`](#D-TW-OS1)
  accepts this existing global-`MAX(seq)` heuristic unchanged because overlapping live drain loops
  are already an abnormal condition and narrowing `isLoopHealthyForEscalation` to per-session
  liveness is outside this item's scope.

### 2.2 New field `prior_operator_stop` on `restart.BuildFact`

In [`tools/tillr-drain/restart/restart.go`](../../../tools/tillr-drain/restart/restart.go), add one
boolean provenance field to `BuildFact`:

```go
// PriorOperatorStop is true when startup selects a prior drain.build-started
// (no carried restart request and no newer drain.stop-requested) whose session
// ended cleanly with a matching drain.loop-ended carrying stop == "operator-stop"
// and no vetoing stop == "fault" exit.
PriorOperatorStop bool `json:"prior_operator_stop,omitempty"`
```

### 2.3 Correlation rule in `publishDrainBuild`

In [`tools/tillr-drain/drain/restart.go`](../../../tools/tillr-drain/drain/restart.go), inside
`publishDrainBuild`'s `WriteTx` closure when `carriedRestart == ""` and the latest event matching
`StopRequestedKind` or `drain.build-started` (`role == "drain"`) is a prior `drain.build-started`
at sequence `prevSeq` decoded into `prevBuild`:

1. **Precedence with `restart_request` ([`D-TW44`](../tillr-watch.md#D-TW44)) and `drain.stop-requested` ([`D-TW71`](../tillr-watch.md#D-TW71)):**
   unchanged. Before the event query runs, `publishDrainBuild` populates `fact.RestartRequest` from
   `carriedRestart` (`TILLR_RESTART_REQUEST`) or, when empty, from
   `restart.PendingAfterBuild(tx.Reader(), restart.RoleDrain)`. When `carriedRestart != ""`, the
   event query is skipped and `drain-unrequested-start` stays quiet via `restart_request`. When
   `carriedRestart == ""` and `tillr drain stop` appended `drain.stop-requested` after the prior
   `drain.build-started`, the existing `ORDER BY seq DESC LIMIT 1` query still selects
   `StopRequestedKind` (because `drain.loop-ended` is not part of that `WHERE` clause) and does not
   call `classifyPriorOperatorStop` (`fact.PriorOperatorStop` stays `false`); that branch populates
   `fact.StopRequest` (`stop.ID` or `"stop-drain"`) **only when `fact.RestartRequest == ""`**, and
   deliberately leaves `fact.StopRequest` empty when `PendingAfterBuild` already populated
   `fact.RestartRequest` (in which case the start stays quiet via `restart_request`). Likewise, in
   the legacy `sql.ErrNoRows` branch (when no prior `drain.build-started` or `drain.stop-requested`
   event exists and `publishDrainBuild` falls back to `drain_sessions`), `classifyPriorOperatorStop`
   is not called (`fact.PriorOperatorStop` stays `false`) and the existing `Initial` /
   `stop_requested` / `classifySessionRelaunchState` branches remain unchanged.
2. **Helper `classifyPriorOperatorStop(r, prevSeq, &prevBuild)`:** returns `true` if and only if
   all three conditions hold:
   - **Correlated session ID:** `prevBuild != nil && prevBuild.SessionID != ""`.
   - **No fault exit:** no `drain.loop-ended` event has `json_extract(payload, '$.stop') = 'fault'`
     with `seq > prevSeq` or `json_extract(payload, '$.session_id') = prevBuild.SessionID`.
   - **Recorded clean operator stop for that session after its start:** at least one
     `drain.loop-ended` event has `seq > prevSeq`,
     `json_extract(payload, '$.session_id') = prevBuild.SessionID`, and
     `json_extract(payload, '$.stop') = 'operator-stop'`.
3. **Orthogonality with `session_relaunch` ([`D-TW82`](../tillr-watch.md#D-TW82)) and `restart_request` precedence:**
   In the prior-`drain.build-started` branch (`carriedRestart == ""`), `publishDrainBuild` evaluates
   both `classifySessionRelaunch` and `classifyPriorOperatorStop` on `prevBuild` and records each
   field truthfully (even when `PendingAfterBuild` also populated `fact.RestartRequest`, in which
   case `drain-unrequested-start` stays quiet via `restart_request` regardless of
   `session_relaunch` and `prior_operator_stop`). When `fact.RestartRequest == ""`, the outcomes
   are:
   - Same-domain clean `operator-stop` then fresh start (with non-empty `prevBuild.SessionID` and
     no vetoing `drain.loop-ended` carrying `stop == "fault"` at `seq > prevSeq` or matching
     `prevBuild.SessionID`): `session_relaunch` is `false`, `prior_operator_stop` is `true` ->
     `drain-unrequested-start` stays quiet.
   - Foreign-domain clean `operator-stop` then fresh start (with non-empty `prevBuild.SessionID`
     and no vetoing `drain.loop-ended` carrying `stop == "fault"` at `seq > prevSeq` or matching
     `prevBuild.SessionID`): `prior_operator_stop` is `true` -> `drain-unrequested-start` stays
     quiet. Because `classifySessionRelaunchState` is unchanged (its `drain.loop-ended` query
     vetoes only `stop == "fault"` and does not treat a clean `drain.loop-ended` event as positive
     death evidence), `session_relaunch` (with `prior_domain`) is set to `true` — and
     `drain-loop-no-pass` clears via its `clear_when` predicate on `session_relaunch == true` — if
     and only if the unchanged classifier independently proves the prior foreign domain dead
     (`!presence.SameBoot`, `drain_sessions.ended_at IS NOT NULL`, `.present` `streamUnwritten`, or
     `streamAbsent` with a stale `next_pass_at` heartbeat), in which case both
     `prior_operator_stop: true` and `session_relaunch: true` are recorded truthfully; for example,
     on the same boot with no `drain_sessions` row (or an unended row whose `next_pass_at` is not
     older than `SessionGrace`) and absent `.present` evidence, `session_relaunch` remains `false`
     while `prior_operator_stop: true` still quiets `drain-unrequested-start`.
   - Prior loop exited with `stop == "fault"` (same or foreign domain), or any overlapping session
     appended `drain.loop-ended` with `stop == "fault"` at `seq > prevSeq` (vetoing both
     `session_relaunch` and `prior_operator_stop` even if `prevBuild` itself cleanly stopped): both
     `session_relaunch` and `prior_operator_stop` are `false` -> `drain-unrequested-start` fires.
   - Same-domain abrupt termination (`SIGKILL` or process crash in the same process domain with no
     `drain.loop-ended`): both `session_relaunch` and `prior_operator_stop` are `false` ->
     `drain-unrequested-start` fires.
   - Foreign-domain abrupt termination without a recorded fault (such as a container/jail exit or
     host reboot after power loss): `prior_operator_stop` is `false`.
     - When `classifySessionRelaunchState` returns `true` (`!presence.SameBoot`,
       `drain_sessions.ended_at IS NOT NULL`, `.present` `streamUnwritten`, or `streamAbsent` with
       `next_pass_at` older than `SessionGrace`), `session_relaunch` is `true` under
       [`D-TW82`](../tillr-watch.md#D-TW82) -> `drain-unrequested-start` stays quiet solely via
       `session_relaunch == true` (when `fact.RestartRequest == ""`; if `PendingAfterBuild` also
       populated `fact.RestartRequest`, `restart_request` independently keeps the rule quiet).
     - On the same boot when `classifySessionRelaunchState` returns `false` (no ended
       `drain_sessions` row, `.present` `streamAbsent`, and `next_pass_at` `NULL` or within
       `SessionGrace`), both `session_relaunch` and `prior_operator_stop` are `false` ->
       `drain-unrequested-start` fires.
   - Prior loop is still running (concurrent second loop started without a `drain.loop-ended`
     event): `prior_operator_stop` is `false`.
     - In the same domain, `classifySessionRelaunchState` returns `session_relaunch: false` at its
       domain check -> `drain-unrequested-start` fires.
     - In a foreign domain on the same boot (with an unended `drain_sessions` row),
       `session_relaunch` is `false` — and `drain-unrequested-start` fires — when the prior loop's
       `.present` state is `streamWritten` (holding its `.present` lease) or when `.present` is
       `streamAbsent` and `next_pass_at` is `NULL` or within `SessionGrace`. (Under unchanged
       [`D-TW82`](../tillr-watch.md#D-TW82), if a foreign `.present` file is classified as
       `streamUnwritten`, `classifySessionRelaunchState` returns `session_relaunch: true`
       regardless of heartbeat freshness, keeping `drain-unrequested-start` quiet via
       `session_relaunch == true` even though `prior_operator_stop` is `false`.)
   - Same-domain clean `operator-stop` (with no vetoing fault) followed by Loop 2 (consumes it with
     `prior_operator_stop: true`), then Loop 2 terminates abruptly in the same domain and Loop 3
     starts: Loop 3's `prevBuild` is Loop 2 (`prevSeq` and Loop 2's `session_id`), which has no
     `drain.loop-ended`, so Loop 3 records `session_relaunch: false` and
     `prior_operator_stop: false` -> `drain-unrequested-start` fires.

### 2.4 Rejected alternatives *(designer's decisions)*

- **Rejected: reading `.tillr/loop/drain-*.json` files inside `publishDrainBuild` (either primarily
  or as a fallback).** Loop result files live outside SQLite's `events.seq` causal order, can be
  pruned or absent when `--root` differs from `--store`, and adding a filesystem fallback violates
  owner ruling [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2). Recording `drain.loop-ended` in
  the store makes the store self-contained and exact.
- **Rejected: overloading `stop_request` ([`D-TW71`](../tillr-watch.md#D-TW71)).** `stop_request`
  records the ID of a `drain.stop-requested` event from `tillr drain stop` (or the legacy
  `"drain_sessions"` stop flag). Writing a synthetic string into `stop_request` for an in-process
  signal stop would conflate two distinct stop paths and weaken auditability.
- **Rejected: relaxing `session_relaunch` ([`D-TW82`](../tillr-watch.md#D-TW82)) to cover
  same-domain stops.** `session_relaunch` specifically denotes a foreign process-domain transition
  (`prevOwner.Domain != here.Domain`) and is read by
  [`tools/tillr-watch/rules/drain-loop-no-pass.toml`](../../../tools/tillr-watch/rules/drain-loop-no-pass.toml)
  to clear `drain-loop-no-pass` across container/host relaunches. A dedicated `prior_operator_stop`
  boolean keeps both concepts orthogonal and self-describing.

---

## 3. Watch-Rule Predicate and Guidance ([`D-TW-OS1`](#D-TW-OS1))

*Non-owner decision (designer's decision answering a filed operator request; the owner may overturn
any part of this section).*

Update [`tools/tillr-watch/rules/drain-unrequested-start.toml`](../../../tools/tillr-watch/rules/drain-unrequested-start.toml)
so `match` excludes `prior_operator_stop == true`:

```toml
match = 'event.role == "drain" and empty(event.restart_request) and empty(event.stop_request) and not (event.initial == true) and not (event.session_relaunch == true) and not (event.prior_operator_stop == true)'
```

Update the third entry of `[rule.guidance].check` to state what provenance is missing when the rule
fires: starts carrying `restart_request`, `stop_request`, `initial=true`, `session_relaunch=true`,
or `prior_operator_stop=true` stay quiet, so a firing notice means this `drain.build-started` event
lacked all five provenance markers — check whether the prior loop exited with a fault, terminated
abruptly without a recorded `operator-stop`, is still running concurrently, or left an incomplete
prior session record without `loop_owner` or dead-domain evidence. Keep
[`D-TW73`](../tillr-watch.md#D-TW73) (no rule or alert text calls a firing alarm `"expected"`) and
[`D-TW74`](../tillr-watch.md#D-TW74) (guidance says what to check and nothing about normality)
intact, omit the word `"expected"` from `[rule.guidance]` so the existing check in
`TestDrainUnrequestedStartRule`
([`tools/tillr-watch/drain_unrequested_start_rule_test.go`](../../../tools/tillr-watch/drain_unrequested_start_rule_test.go))
stays green, and preserve the existing check substrings asserted by that test.

---

## 4. Build Scope and Verification ([`D-TW-OS1`](#D-TW-OS1))

One build item implements [`D-TW-OS1`](#D-TW-OS1) across:

1. **Record clean operator stops in `drain.loop-ended`:**
   - [`tools/tillr-drain/drain/storelog_bridge.go`](../../../tools/tillr-drain/drain/storelog_bridge.go)
     (`Loop.recordLoopEnded`: read `l.sessionID` and `l.sessionInitialized` under `l.mu`; emit for
     `StopFault`, and for `StopOperatorStop` when `l.sessionID != ""`).
   - [`tools/tillr-drain/internal/storelog/loop_ended.go`](../../../tools/tillr-drain/internal/storelog/loop_ended.go)
     (update `LoopEndedKind` doc comment).
   - [`tools/tillr-drain/drain/run_start_failure_test.go`](../../../tools/tillr-drain/drain/run_start_failure_test.go)
     (update `TestALoopThatEndsOnAnErrorRecordsItsEnd` to verify `StopFault` always records,
     `StopOperatorStop` records when `sessionID != ""` and skips when `sessionID == ""`, and
     `StopQueueDrained` does not record).
2. **Correlate prior operator-stop provenance on `drain.build-started`:**
   - [`tools/tillr-drain/restart/restart.go`](../../../tools/tillr-drain/restart/restart.go) (add
     `PriorOperatorStop bool` with tag `` `json:"prior_operator_stop,omitempty"` `` on `BuildFact`).
   - [`tools/tillr-drain/drain/restart.go`](../../../tools/tillr-drain/drain/restart.go) (call
     `classifyPriorOperatorStop` in `publishDrainBuild`).
   - [`tools/tillr-drain/drain/restart_build_fact_test.go`](../../../tools/tillr-drain/drain/restart_build_fact_test.go)
     (extend `recordedBuildFields` / `readLatestDrainBuildFields` and add focused tests covering:
     same-domain clean `operator-stop` then start sets `PriorOperatorStop: true`; prior
     `stop == "fault"` keeps `PriorOperatorStop: false`; same-domain abrupt termination with no
     `drain.loop-ended` keeps `PriorOperatorStop: false` and `SessionRelaunch: false`; clean
     `operator-stop` does not carry over past a subsequent same-domain abruptly terminated loop;
     and `drain.stop-requested` still populates `StopRequest` when `fact.RestartRequest == ""`
     while keeping `PriorOperatorStop: false`).
3. **Watch rule, pack mirror, and restart reference:**
   - [`tools/tillr-watch/rules/drain-unrequested-start.toml`](../../../tools/tillr-watch/rules/drain-unrequested-start.toml)
     and [`tools/tillr-watch/drain_unrequested_start_rule_test.go`](../../../tools/tillr-watch/drain_unrequested_start_rule_test.go)
     (add `not (event.prior_operator_stop == true)` to `match`, update `guidance.check` obeying
     [`D-TW73`](../tillr-watch.md#D-TW73), [`D-TW74`](../tillr-watch.md#D-TW74), and the existing
     `"expected"`-substring check in `TestDrainUnrequestedStartRule`, and add the
     `prior_operator_stop` quiet test case).
   - [`docs/reference/tillr-restart.md`](../../reference/tillr-restart.md) (document
     `prior_operator_stop` beside `stop_request`, `initial`, and `session_relaunch` on
     `drain.build-started`).
   - Mirror updated `tillr-drain` source and `tools/tillr-watch/rules/drain-unrequested-start.toml`
     into `yolo-packs/tillr/` via `just pack-sync`.

No new domain `.go` file is added under `tools/tillr-drain/drain/`, and `struct Loop` gains zero
fields or mutexes (`TestArchitecture` in `tools/tillr-drain` stays green).

---

## 5. Decision Ledger

Rows marked "Owner" are standing owner rulings cited for reference. Every other row is a designer
decision answering an operator request that the owner may overturn.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TW-OS1"></a>**D-TW-OS1** | Designer (answering a 2026-12-20 operator request; not an owner ruling, and the owner may overturn it): `Loop.recordLoopEnded` appends `drain.loop-ended` (`stop: "operator-stop"`) on `StopOperatorStop` when `l.sessionID != ""` (keeping `StopFault` unchanged and skipping other stop reasons); `restart.BuildFact` adds `prior_operator_stop` (`PriorOperatorStop bool`); `publishDrainBuild` sets `prior_operator_stop: true` only in its selected prior-`drain.build-started` (`role == "drain"`) branch (when `carriedRestart == ""` and the latest `drain.stop-requested` / `drain.build-started` event is that prior build, not `drain.stop-requested`) when that prior build has a non-empty `session_id` followed by a matching `drain.loop-ended` (`seq > prevSeq`, `stop == "operator-stop"`) and no vetoing `stop == "fault"` exit at `seq > prevSeq` or matching `session_id` (with zero `.tillr/loop/` file fallback); and `drain-unrequested-start` adds `not (event.prior_operator_stop == true)` while keeping `stop_request` ([`D-TW71`](../tillr-watch.md#D-TW71)), `session_relaunch` ([`D-TW82`](../tillr-watch.md#D-TW82)), [`D-TW73`](../tillr-watch.md#D-TW73), and [`D-TW74`](../tillr-watch.md#D-TW74) unchanged. | 2026-12-20 | [§2](#2-recorded-facts-and-provenance-contract-d-tw-os1), [§3](#3-watch-rule-predicate-and-guidance-d-tw-os1), [§4](#4-build-scope-and-verification-d-tw-os1) | no |
