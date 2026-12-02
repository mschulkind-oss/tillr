---
title: "Scheduled items: an item not due yet is simply not ready — Companion Build Plan"
author: "Agent"
date: 2026-12-02
status: accepted
stage: DECIDED
stage-since: 2026-12-02
tags: [tillr, drain, scheduling, cron, design, plan]
depends-on:
  - scheduled-tasks.md
planning-actions: none
summary: "Companion build plan for scheduled-tasks.md declaring four concrete build tasks (st1 through st4) covering V1 one-shot due times and V2 in-place recurrence with zero open questions."
vantage:
  status-chip: true
---

# Scheduled items: an item not due yet is simply not ready — Companion Build Plan

**Design:** [`scheduled-tasks.md`](./scheduled-tasks.md) | **Design stamped at:** `5226539fe6d273957e10e6f1beed5004bb0b6214`

## Tasks

### Task st1: Store schema, item write validation, CLI faces, and read projection for `due_at` and `recur_interval_ms`

Implement [`D-1`](./scheduled-tasks.md#D-1), [`D-10`](./scheduled-tasks.md#D-10), [`D-11`](./scheduled-tasks.md#D-11), and [`D-12`](./scheduled-tasks.md#D-12) ([§2](./scheduled-tasks.md#2-the-item-fields), [§8](./scheduled-tasks.md#8-migration-and-compatibility), [§9](./scheduled-tasks.md#9-staging-v1-v2-and-the-criterion), and [§14](./scheduled-tasks.md#14-where-the-code-lives-by-symbol)) across [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go), [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go), [`tools/tillr-item/item/list.go`](../../tools/tillr-item/item/list.go), [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go), [`tools/tillr-item/request.go`](../../tools/tillr-item/request.go), and [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go). Add nullable integer millisecond columns `items.due_at` and `items.recur_interval_ms` via `ItemDDL` and `store.RegisterColumn`, bump `store.SchemaVersion` by one with additive migration, enforce write-time validation (`recur-without-due`, `invalid-recur-interval`, and `schedule-authority` restricting schedule adds, changes, and clears to `owner` and `whale` while permitting unchanged `apply` round-trips), add `--due` and `--every` flags to `tillr item request`, add the targeted `tillr item schedule` mutator (`item.SetSchedule`), surface `due_at` and `recur_interval_ms` in `apply`/`show`/`list` JSON and `FormatListTable`, and add no schedule attributes to document item blocks.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./store -run 'TestSchema|TestOpen' && go -C tools/tillr-item test . ./item -run 'TestSchedule|TestRequest|TestApply|TestShow|TestList' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `items` gains nullable `due_at` and `recur_interval_ms` integer millisecond columns registered via `store.RegisterColumn("item", "items", ...)` in `tools/tillr-item/item/schema.go`, `store.SchemaVersion` in `tools/tillr/store/schema.go` rises by one, opening a store at the previous schema version migrates additively with existing items reading as due with no interval, and older builds refuse the newer schema version.
  - **c2:** `itemPayload` and `ApplyWithReceipt` in `tools/tillr-item/item/apply.go` accept nullable integer millisecond `due_at` and `recur_interval_ms`, refusing `due_at == nil && recur_interval_ms != nil` (`recur-without-due`), `recur_interval_ms <= 0` (`invalid-recur-interval`), and any add/change/clear of either field by actors other than `owner` or `whale` (`schedule-authority`) while permitting unchanged `apply` round-trips without extra authority.
  - **c3:** `tillr item request` accepts `--due <when>` (RFC 3339 / ISO-8601 instant or relative `+7d` against `--now` / wall clock) and `--every <duration>` (e.g. `7d`, `36h`), `tillr item schedule` (`--store`, `--item`, `--due <when>|""`, `--every <duration>|""`, `--by owner|whale`) sets, pushes out, or clears (`""` to `NULL`) schedule fields via `item.SetSchedule`, and `Show`, `List`, and `FormatListTable` project `due_at` and `recur_interval_ms` (omitted or null when unset, short hint in `--table`), with no schedule attributes added to document item blocks.
  - **c4:** Unit and integration tests cover migration from the previous schema version, writing and clearing `due_at`, storing `7d` as `604800000`, `recur-without-due`, `invalid-recur-interval`, `schedule-authority` enforcement and unchanged `apply` round-trips, and `just format` and `just pack-sync` pass.

### Task st2: Planner `ReasonNotDue` admission gate, shared hold rules, `WhySummary.NotDue`, and Observatory waiting projection

Implement [`D-1`](./scheduled-tasks.md#D-1), [`D-2`](./scheduled-tasks.md#D-2), [`D-3`](./scheduled-tasks.md#D-3), and [`D-9`](./scheduled-tasks.md#D-9) ([§3](./scheduled-tasks.md#3-readiness-the-not-due-gate), [§4](./scheduled-tasks.md#4-priority-due-ness-never-promotes), and [§14](./scheduled-tasks.md#14-where-the-code-lives-by-symbol)) across [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/drain/model_aliases.go`](../../tools/tillr-drain/drain/model_aliases.go), [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), keeping `tools/tillr-drain` `TestArchitecture` green (no new domain `.go` file in `tools/tillr-drain/drain/`, `model_aliases.go` holds only aliases/re-exports, and `struct Loop` stays under its field and mutex ceilings). Load `due_at` and `recur_interval_ms` in `itemSelect`/`scanItemRow` without filtering them in SQL `WHERE`, evaluate `ReasonNotDue` (`"not-due"`) in `(*planner).decide` for `in-queue` items with no in-flight work ahead of workflow, Vantage question-index, dependency, retry, and lane checks, keep `ReasonNotDue` report-only in `holdWriter`, register `Rules["not-due"]` as `"waits on the loop"`, and count not-due items in `WhySummary.NotDue` only.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** st1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'TestNotDue|TestEveryReasonConstantHasAHoldRule|TestWhy' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-view test . -run 'TestWaiting' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `ReasonNotDue = "not-due"` is exported from `tools/tillr-drain/internal/drainmodel/constants.go` and re-exported in `tools/tillr-drain/drain/model_aliases.go`, `itemRow`/`itemSelect`/`scanItemRow` load `due_at` and `recur_interval_ms` without excluding future items in SQL `WHERE`, and `(*planner).decide` returns `ActionHold`, `ReasonNotDue`, and `Decision.DueAt` for `in-queue` items with `work == nil` and `due_at > now` ahead of workflow, question-index, dependency, obstacle/retry, and lane checks, while finished, `not-started`, `blocked`, and in-flight items keep their own disposition.
  - **c2:** `ReasonNotDue` is report-only in `holdWriter` (`tools/tillr-drain/drain/pass.go`, not in `persistentHold`) so a pass writes neither `dispatches` nor `events` rows for a not-due item, and due or overdue items compete strictly by `items.rank` with no overdue boost and no preemption of running lanes.
  - **c3:** `Rules["not-due"]` in `tools/tillr-drain/holdrules/holdrules.go` declares `Class: "waits on the loop"`, `Where: "queue"`, and `Mover: "the due time to arrive"`, `WhySummary` in `tools/tillr-drain/drain/why.go` counts not-due items exclusively in `NotDue` (`json:"not_due"` — never in `Held`, `OwnerWaiting`, `OperatorNext`, `DesignNext`, `DrainNext`, or `CouldRun`) with a short `Why` detail naming the due instant (and interval when recurring), and `TestEveryReasonConstantHasAHoldRule` and `TestWaitingEveryDrainReasonHasARule` pass.
  - **c4:** Clock-injected tests (with no sleeps and no elapsed-time assertions) verify future `due_at` holds as `not-due` with zero blocked/hold events written, past `due_at` dispatches, rank `a` not-due does not block rank `b` due, rank `a` due beats rank `b` due, `TestArchitecture` passes, and `just format` and `just pack-sync` pass.

### Task st3: Idle-cache `nextExpiry` wake clamping, `heldDetail` not-due clause, and `--exit-when-drained` wait

Implement [`D-3`](./scheduled-tasks.md#D-3), [`D-4`](./scheduled-tasks.md#D-4), and [`D-GM11`](./tillr-goal-monitor.md#8-a-not-due-item-when-the-loop-is-told-to-exit-once-drained) ([§3.4](./scheduled-tasks.md#34-what-a-not-due-item-does-to-ordering-and-to-counts), [§6](./scheduled-tasks.md#6-no-daemon), and [§14](./scheduled-tasks.md#14-where-the-code-lives-by-symbol)) across [`tools/tillr-drain/drain/idle.go`](../../tools/tillr-drain/drain/idle.go), [`tools/tillr-drain/drain/trigger.go`](../../tools/tillr-drain/drain/trigger.go), and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), keeping `tools/tillr-drain` `TestArchitecture` green (no new domain `.go` file in `tools/tillr-drain/drain/`, and `struct Loop` stays under its field and mutex ceilings). Fold the earliest future `Decision.DueAt` across `ReasonNotDue` holds into `idlePlanState.nextExpiry` in `captureIdleState`, clamp `waitForTrigger` to `nextExpiry.Sub(at)` so a longer configured `StorePollInterval` never sleeps past a due time, format `ReasonNotDue` in its own `not-due` clause in `heldDetail`, and make `--exit-when-drained` wait rather than returning `StopQueueDrained` while any `ReasonNotDue` hold remains.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** st2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'TestIdle|TestNotDue|TestExitWhenDrained|TestHeldDetail' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `captureIdleState` in `tools/tillr-drain/drain/idle.go` folds the earliest future `Decision.DueAt` across `ReasonNotDue` holds into `idlePlanState.nextExpiry`, invalidating `idleUnchanged` once `now >= nextExpiry` even when no store event arrived.
  - **c2:** `waitForTrigger` in `tools/tillr-drain/drain/trigger.go` clamps its wait duration to `nextExpiry.Sub(at)` when a future `nextExpiry` precedes `LoopConfig.StorePollInterval` and lane lease deadlines, adding no background daemon, goroutine, or host timer.
  - **c3:** `heldDetail` in `tools/tillr-drain/drain/loop.go` formats `ReasonNotDue` holds in a dedicated `not-due` clause rather than `held` or lane-`deferred`, and `--exit-when-drained` waits rather than returning `StopQueueDrained` while any `ReasonNotDue` hold remains.
  - **c4:** Tests using injected `LoopConfig.Now` (with no real-time sleeps) verify idle-cache expiry at `due_at`, trigger wait clamping, `heldDetail` formatting, and `--exit-when-drained` waiting on `ReasonNotDue`, and `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task st4: In-place recurrence re-arm (`landed → in-queue`), `schedule.rearm`, verified `no_change` re-arm, cycle-scoped retry history, and document-block retention

Implement [`D-5`](./scheduled-tasks.md#D-5), [`D-6`](./scheduled-tasks.md#D-6), [`D-7`](./scheduled-tasks.md#D-7), [`D-8`](./scheduled-tasks.md#D-8), [`D-11`](./scheduled-tasks.md#D-11), [`D-12`](./scheduled-tasks.md#D-12), and [`OQ-ST2`](./scheduled-tasks.md#12-open-questions) ([§5](./scheduled-tasks.md#5-recurrence-and-the-missed-period-rule), [§9](./scheduled-tasks.md#9-staging-v1-v2-and-the-criterion), [§10](./scheduled-tasks.md#10-verification), and [§14](./scheduled-tasks.md#14-where-the-code-lives-by-symbol)) across [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go), [`tools/tillr-item/item/withdraw.go`](../../tools/tillr-item/item/withdraw.go), [`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go), [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), and [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go), keeping `tools/tillr-drain` `TestArchitecture` green (no new domain `.go` file in `tools/tillr-drain/drain/`, and `struct Loop` stays under its field and mutex ceilings). Register `schedule.rearm`, re-arm recurring items in place inside `SetStateWithReceipt` (and on verified `RESULT: no_change` in `completeNoChangeExit`) using `landed → in-queue`, `WithdrawVerdicts`, and `due_at = completed_at + recur_interval_ms`, scope planner retry and failure classification to runs started after the latest `schedule.rearm` while keeping attempt numbers monotonic, leave `due_at` unchanged on failed runs with no schedule-specific cap or backoff, and skip retiring document blocks for recurring items.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** st3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test . ./item -run 'TestSchedule|TestRearm|TestState|TestTerminalEvidence' && go -C tools/tillr-drain test ./drain -run 'TestRearm|TestSchedule|TestNoChange|TestRetire' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `schedule.rearm` is registered via `event.Register`, and when `item.SetStateWithReceipt` moves an item with `recur_interval_ms IS NOT NULL` to `landed`, it validates terminal evidence and writes `in-queue → landed` first, then in the same SQLite write transaction calls `WithdrawVerdicts` with reason `schedule-rearm`, updates `items` to `state = "in-queue"` and `due_at = completed_at + recur_interval_ms`, writes `item.state-changed` (`landed → in-queue`, `reason = "schedule-rearm"`), and appends `schedule.rearm` with `{item_id, previous_due_at, next_due_at, recur_interval_ms, completed_at}`.
  - **c2:** `completeNoChangeExit` in `tools/tillr-drain/drain/workflow_exit_record.go` re-arms a recurring item (`recur_interval_ms IS NOT NULL`) in place on a verified `RESULT: no_change` ending instead of calling `item.Close`, and `retireDocumentBlock` in `tools/tillr-drain/drain/retire.go` skips retiring the declared block of any item whose `recur_interval_ms` is set.
  - **c3:** `mayBeARetry`, `returnedEnding`, and prior-run failure/interruption classification in `tools/tillr-drain/drain/plan.go` scope to runs started after the item's latest `schedule.rearm` event so cycle 2 dispatches fresh once `due_at` arrives, while `readAttemptInputs` / `nextAttempt` keeps incrementing monotonically across cycles so run IDs never collide, and failed or interrupted runs leave `due_at` unchanged with no schedule-specific attempt cap or backoff.
  - **c4:** Tests verify an item 21 days overdue with a 7-day interval drained once produces 1 run row and re-arms to `completed_at + 7d` (not 14 days behind), cycle 1 terminal evidence cannot satisfy cycle 2, cycle 2 dispatches fresh with incremented attempt number, verified `no_change` re-arms instead of closing, failed runs do not advance `due_at`, `tillr item close` stops recurrence and clearing `--every ""` ends recurrence after the current cycle, `retireDocumentBlock` skips recurring items, and `TestArchitecture`, `just format`, and `just pack-sync` pass.
