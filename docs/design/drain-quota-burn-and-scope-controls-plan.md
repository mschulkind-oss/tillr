---
title: "Drain quota-burn and scope controls: companion plan seed"
status: draft
stage: DESIGN
updated: 2026-12-07
tags: [plan, seed, drain, quota, concurrency, intake]
summary: "Seed of code locations surfaced during the 2026-12-07 quota-burn diagnosis; ready for a planner to complete against HEAD now that OQ-QB1 through OQ-QB5 are settled."
next: "Complete this seed into an implementation plan for Controls 1 through 4 against HEAD."
depends-on:
  - drain-quota-burn-and-scope-controls.md#OQ-QB1
  - drain-quota-burn-and-scope-controls.md#OQ-QB2
  - drain-quota-burn-and-scope-controls.md#OQ-QB3
  - drain-quota-burn-and-scope-controls.md#OQ-QB4
  - drain-quota-burn-and-scope-controls.md#OQ-QB5
vantage:
  status-chip: true
---

# Drain quota-burn and scope controls: companion plan seed

**Status:** 2026-12-07. Seeded during design; [`drain-quota-burn-and-scope-controls.md`](./drain-quota-burn-and-scope-controls.md) is now accepted ([`OQ-QB1`](./drain-quota-burn-and-scope-controls.md#OQ-QB1) through [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) settled in its [Decision Ledger](./drain-quota-burn-and-scope-controls.md#decision-ledger)), so this seed is ready for a planner to turn into a full implementation plan. On every behavior question, the design document wins.

> **In short.** This seed parks the exact Go packages, symbols, and file paths surfaced while diagnosing the 2026-12-07 quota burn at commit `4b411e36`, so a planner does not have to rediscover them once [`OQ-QB1`](./drain-quota-burn-and-scope-controls.md#OQ-QB1) through [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) are settled.

**Reads with:** [Design document](./drain-quota-burn-and-scope-controls.md) (authoritative behavior and open questions).

---

## Surfaced code locations (verify against `HEAD` before planning)

### Control 1: Scope gate and system-filed intake sources

Blocked on [`OQ-QB1`](./drain-quota-burn-and-scope-controls.md#OQ-QB1) and [`OQ-QB2`](./drain-quota-burn-and-scope-controls.md#OQ-QB2).

- `tools/tillr-drain/internal/planner/plan.go`: `decide` evaluates `heldByDispatchScope` after `conflictDecision`, `splitCallDecision`, `rewriteCallDecision`, `repeatedUnfixedDecision`, and `filingReadDecision`; `computeDispatchScopeAdmitted` seeds `isSafetyRepairItem` (`IsHeavyRepairItem`) unconditionally.
- `tools/tillr-drain/drain/pass.go`: `pendingDecisionInternal` (`workflow-next-node`) does not check `heldByDispatchScope`.
- `tools/tillr-drain/internal/heavycadence/repairs.go`: `FileBestEffortRepairs` omits `intake_source`.
- `tools/tillr-drain/internal/alertroute/route.go` (`RouteWithOptions`), `tools/tillr-drain/drain/alert_triage.go` (`fileTriageDefect`, `dispatchAlertTriage`, `routeResolvedAlerts`), `tools/tillr-drain/internal/outsidework/triage.go` (`SettleOutsideWorkTriageWithPolicy`), and `tools/tillr-drain/drain/item_fault.go` (`fileRoutineHoldDefectTx`): all call `item.FileRequest` with empty `IntakeSource`, defaulting to `"request"` in `tools/tillr-item/item/request.go` (`insertRequest`).
- `tools/tillr-item/item/schema.go`: intake source enum definitions.

### Control 2: Concurrency accounting and reopen ramp-up

Blocked on [`OQ-QB3`](./drain-quota-burn-and-scope-controls.md#OQ-QB3).

- `tools/tillr-drain/internal/planner/running_agents.go`: `CollectActiveAgentPools` and `CollectActiveExpressAgents` filter out `ReadBlockedOrSettledItemIDs` (`state IN ('blocked', 'closed', 'landed', 'resolved-elsewhere')`).
- `tools/tillr-drain/drain/pass.go`: `applyPlanRecorded` and `applyReadyPlan` lack an atomic claim-time `ExpressLimit` re-check.
- `tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`: `BackendCaps`, `SeatCaps`, and `WorkCaps` are declared but unread across `tools/tillr-drain`.
- `tools/tillr-drain/internal/postgatereview/runner.go` (`RunReaders`), `tools/tillr-drain/drain/alert_triage.go` (`dispatchAlertTriage`), comment desks (`desk-*`), and mechanic runs: verify every dispatch path checks the unified caps.
- `tools/tillr-drain/drain/loop.go`: `runPasses` (reopen ramp-up / probe stagger).

### Control 3: Design-seat admission and per-run ceilings

Blocked on [`OQ-QB4`](./drain-quota-burn-and-scope-controls.md#OQ-QB4) and [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5).

- `tools/tillr-item/itemmeta/category.go` (`ClassifyCategory`) and `tools/tillr-item/itemmeta/principle_zero.go` (`ShouldPromoteFeatureRequest`): unrecognized titles default to `CategoryFeature`.
- `tools/tillr-run/backends/agy/run-agy`, `tools/tillr-run/run/exec.go`, and `tools/tillr-drain/main.go`: `TimeoutMS == 0` is unbounded; `run-agy` passes `--print-timeout` only when `TimeoutMS > 0`.
- `tools/tillr-run/backends/brief-template.md`: `LEFT-UNDONE:` instructions rendered unconditionally regardless of `HasRequestWords`.
- `tools/tillr-drain/drain/split.go`: `needsFilingRead` checks `p.Latest[row.ItemID] != ""` instead of a recorded `request_filing_reads` row.
- Check alert-filing template emitting `tillr watch investigate` without `--store` (violating `deny-list.json`), and check `item.RecordAmendment` / `item.FileSplit` rejection of generated items without `request_words`.

### Control 4: Retry circuit breaker and dialect-aware liveness

Blocked on [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5).

- `tools/tillr-drain/drain/returned.go` (`Loop.endingEvidence`), `tools/tillr-drain/drain/repeated_ending.go`, `tools/tillr-drain/drain/trunk.go` (`trunkAlreadyRed`, `settleTrunkAlreadyRed`), and `tools/tillr-drain/internal/triage/obstacle_route.go` (`RouteObstacle`, `RefusalNoOp`).
- `tools/tillr-run/run/silence.go` (`DefaultSilenceTimeout = 15 * time.Minute`) and `tools/tillr-run/run/settled.go` (`settledMonitor.observe`).
- `tools/tillr-drain/internal/procguard/orphan.go` (`ReapDeadLoopRuns`): check whether container relaunch across PID namespaces still triggers false reaping once PID-namespace isolation lands.

### Control 5 (Deferred): `agy` quota detection and window pausing

Sequenced strictly after Controls 1 through 4 land and are verified.

- `tools/tillr-run/extract/dialects.go` (`AgyDialect`): inspect `envelope["status"]` and `envelope["error"]`, populate `DialectResult.Window`.
- `tools/tillr-drain/internal/policy/failover.go` (`ClassifyAttempt`), `tools/tillr-drain/internal/policy/quota_window.go` (`RefusedWindow`), and `tools/tillr-drain/internal/planner/backend_outcomes.go` (`ClassifyUnsavedBackendOutcomes`).
