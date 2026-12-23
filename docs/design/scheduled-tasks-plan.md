---
title: "Scheduled items: an item not due yet is simply not ready - Companion Build Plan"
author: "Agent"
date: 2026-12-02
status: accepted
stage: DECIDED
stage-since: 2026-12-02
tags: [tillr, drain, scheduling, cron, design, plan]
depends-on:
  - scheduled-tasks.md
planning-actions: none
summary: "Companion build plan for the remaining scheduled-tasks.md V2 recurrence slice; V1 storage, admission, projection, and idle-wake behavior is already built on HEAD."
vantage:
  status-chip: true
---

# Scheduled items: an item not due yet is simply not ready - Companion Build Plan

**Design:** [`scheduled-tasks.md`](./scheduled-tasks.md)

**Build status:** 2026-12-22. The V1 schedule schema and write faces, planner admission gate,
queue projection, and idle-wake behavior are already built on `HEAD` in `7470ea5d`, `73ddee79`,
and `dbe2f801`. The only remaining build slice is `st4`, which implements V2 recurrence without
rebuilding the landed V1 behavior.

## Tasks

### Task st4: In-place recurrence re-arm (`landed → in-queue`), `schedule.rearm`, verified `no_change` re-arm, cycle-scoped retry history, and document-block retention

Implement [`D-5`](./scheduled-tasks.md#D-5), [`D-6`](./scheduled-tasks.md#D-6), [`D-7`](./scheduled-tasks.md#D-7), [`D-8`](./scheduled-tasks.md#D-8), [`D-11`](./scheduled-tasks.md#D-11), [`D-12`](./scheduled-tasks.md#D-12), and [`OQ-ST2`](./scheduled-tasks.md#12-open-questions) ([§5](./scheduled-tasks.md#5-recurrence-and-the-missed-period-rule), [§9](./scheduled-tasks.md#9-staging-v1-v2-and-the-criterion), [§10](./scheduled-tasks.md#10-verification), and [§14](./scheduled-tasks.md#14-where-the-code-lives-by-symbol)) across [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go), [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go), [`tools/tillr-item/item/withdraw.go`](../../tools/tillr-item/item/withdraw.go), [`tools/tillr-item/item/terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go), [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), and [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go), keeping `tools/tillr-drain` `TestArchitecture` green (no new domain `.go` file in `tools/tillr-drain/drain/`, and `struct Loop` stays under its field and mutex ceilings). Register `schedule.rearm`, re-arm recurring items in place inside `SetStateWithReceipt` (and on verified `RESULT: no_change` in `completeNoChangeExit`) using `landed → in-queue`, `WithdrawVerdicts`, and `due_at = completed_at + recur_interval_ms`, scope planner retry and failure classification to runs started after the latest `schedule.rearm` while keeping attempt numbers monotonic, leave `due_at` unchanged on failed runs with no schedule-specific cap or backoff, and skip retiring document blocks for recurring items.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test . ./item -run 'TestSchedule|TestRearm|TestState|TestTerminalEvidence' && go -C tools/tillr-drain test ./drain ./internal/planner -run 'TestRearm|TestSchedule|TestNoChange|TestRetire' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `schedule.rearm` is registered via `event.Register`, and when `item.SetStateWithReceipt` moves an item with `recur_interval_ms IS NOT NULL` to `landed`, it validates terminal evidence and writes `in-queue → landed` first, then in the same SQLite write transaction calls `WithdrawVerdicts` with reason `schedule-rearm`, updates `items` to `state = "in-queue"` and `due_at = completed_at + recur_interval_ms`, writes the `item.update` lifecycle event via `recordLifecycle` (`landed → in-queue`, `lifecycle_action = "state"`, `lifecycle_reason = "schedule-rearm"`), and appends `schedule.rearm` with `{item_id, previous_due_at, next_due_at, recur_interval_ms, completed_at}`.
  - **c2:** `completeNoChangeExit` in `tools/tillr-drain/drain/workflow_exit_record.go` re-arms a recurring item (`recur_interval_ms IS NOT NULL`) in place on a verified `RESULT: no_change` ending instead of calling `item.Close`, and `retireDocumentBlock` in `tools/tillr-drain/drain/retire.go` skips retiring the declared block of any item whose `recur_interval_ms` is set.
  - **c3:** `mayBeARetry`, `returnedEnding`, and prior-run failure/interruption classification in `tools/tillr-drain/internal/planner/plan.go` scope to runs started after the item's latest `schedule.rearm` event so cycle 2 dispatches fresh once `due_at` arrives, while `readAttemptInputs` / `nextAttempt` keeps incrementing monotonically across cycles so run IDs never collide, and failed or interrupted runs leave `due_at` unchanged with no schedule-specific attempt cap or backoff.
  - **c4:** Tests verify an item 21 days overdue with a 7-day interval drained once produces 1 run row and re-arms to `completed_at + 7d` (not 14 days behind), cycle 1 terminal evidence cannot satisfy cycle 2, cycle 2 dispatches fresh with incremented attempt number, verified `no_change` re-arms instead of closing, failed runs do not advance `due_at`, `tillr item close` stops recurrence and clearing `--every ""` ends recurrence after the current cycle, `retireDocumentBlock` skips recurring items, and `TestArchitecture`, `just format`, and `just pack-sync` pass.
