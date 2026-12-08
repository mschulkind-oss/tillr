---
title: "Drain quota-burn and scope controls — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-08
planning-actions: none
depends-on:
  - drain-quota-burn-and-scope-controls.md
summary: "Surveyed at commit 86cb0afbac86: eight build slices (qb1 through qb8) implementing Controls 1 through 4 from drain-quota-burn-and-scope-controls.md with zero open-question waits; Control 5 (agy quota detection) stays deferred until Controls 1 through 4 land."
vantage:
  status-chip: true
---

# Drain quota-burn and scope controls — implementation plan

**Design:** [`drain-quota-burn-and-scope-controls.md`](./drain-quota-burn-and-scope-controls.md)
**Tree surveyed at:** `86cb0afbac86` (2026-12-08)

All five owner rulings ([`OQ-QB1`](./drain-quota-burn-and-scope-controls.md#OQ-QB1) through [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)) are settled in the design document's [Decision Ledger](./drain-quota-burn-and-scope-controls.md#decision-ledger). Tasks `qb1` through `qb8` implement Controls 1 through 4 with zero open-question waits. Control 5 (`agy` quota-error and reset-window parsing in [Section 7](./drain-quota-burn-and-scope-controls.md#7-deferred-work-agy-quota-detection-and-window-pausing)) is intentionally deferred until Controls 1 through 4 land and are verified.

## Ground truth on HEAD (`86cb0afbac86`)

- **Intake sources:** Both [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) and [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) define the closed set of ten intake sources (`sync-design`, `sync-plan`, `sync-block`, `idea`, `comment`, `request`, `doc-triage`, `split`, `generated`, `apply`) without `alert-triage`. [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) defaults empty `IntakeSource` to `"request"`, and [`tools/tillr-drain/internal/alertroute/route.go`](../../tools/tillr-drain/internal/alertroute/route.go), [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), [`tools/tillr-drain/internal/outsidework/triage.go`](../../tools/tillr-drain/internal/outsidework/triage.go), and [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go) all omit `IntakeSource`. [`tools/tillr-drain/internal/heavycadence/repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go) also omits `IntakeSource`.
- **Scope leaks:** [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) evaluates `heldByDispatchScope` after `conflictDecision`, `splitCallDecision`, `rewriteCallDecision`, `repeatedUnfixedDecision`, and `filingReadDecision`, and `computeDispatchScopeAdmitted` seeds `isSafetyRepairItem` (which includes `IsHeavyRepairItem`) unconditionally. [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) (`pendingDecisionInternal`) skips `heldByDispatchScope` on `workflow-next-node` continuations, and [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) (`dispatchAlertTriage`) never checks `dispatch_intake_sources`.
- **Concurrency accounting:** [`tools/tillr-drain/internal/planner/running_agents.go`](../../tools/tillr-drain/internal/planner/running_agents.go) (`CollectActiveAgentPools` and `CollectActiveExpressAgents`) filters out `ReadBlockedOrSettledItemIDs` (`state IN ('blocked', 'closed', 'landed', 'resolved-elsewhere')`), dropping live `conflict-answer@v1` runs from lane counts. [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go) declares `BackendCaps`, `SeatCaps`, and `WorkCaps`, but neither [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) nor [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) enforces them.
- **Design-seat admission and ceilings:** [`tools/tillr-drain/internal/alertroute/route.go`](../../tools/tillr-drain/internal/alertroute/route.go) emits `tillr watch investigate` without `--store` (violating [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json)); [`tools/tillr-item/itemmeta/category.go`](../../tools/tillr-item/itemmeta/category.go) (`ClassifyCategory`) defaults unrecognized titles to `CategoryFeature`; [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) renders `LEFT-UNDONE:` unconditionally; [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) (`needsFilingRead`) checks `p.Latest[row.ItemID] != ""` instead of a recorded `request_filing_reads` row; and [`config/tillr/workflows/single-worker@v1.json`](../../config/tillr/workflows/single-worker@v1.json) and [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json) set no node wall timeout.
- **Retry churn and silence kills:** [`tools/tillr-run/run/silence.go`](../../tools/tillr-run/run/silence.go) applies `DefaultSilenceTimeout = 15 * time.Minute` to buffered-envelope backends via [`tools/tillr-run/run/settled.go`](../../tools/tillr-run/run/settled.go); [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) (`settleTrunkAlreadyRed`), [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go) (`endingEvidence`), and [`tools/tillr-drain/drain/repeated_ending.go`](../../tools/tillr-drain/drain/repeated_ending.go) have no per-item attempt/token circuit breaker.

## Map and traps

- **`tools/tillr-drain` architecture test:** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add no new domain `.go` file in `drain/` (put new logic in `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.
- **Pack mirror and formatting:** Every task touching `tools/tillr*` or `config/tillr/` must stage new files, run `just format`, run `just pack-sync`, and commit the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.
- **Repository-wide guard tests:** Tasks touching `tools/tillr/definition` or `tools/tillr-drain` must keep `go -C tools/tillr test ./definition -run '^TestNameOnlyInOneConstantAndOnlyLifecycleConsumers$'`, `go -C tools/tillr-gate test . -run '^TestClassificationScanGoSites$'`, and `go -C tools/tillr-gate test ./goaffected -run '^TestEdgesFileHonestAndEnvRead$'` green.

## Tasks

### Task qb1: Add `alert-triage` intake source and stamp system-filed alert, triage, and heavy-repair items

Add `IntakeSourceAlertTriage = "alert-triage"` to the closed intake-source definitions in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go), [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md), and [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) ([Section 3](./drain-quota-burn-and-scope-controls.md#3-control-1-one-scope-gate-and-separate-system-filings), [`OQ-QB1`](./drain-quota-burn-and-scope-controls.md#OQ-QB1)). Stamp `IntakeSource: "alert-triage"` on all system-filed alert, triage, outside-work, and routine-hold requests in [`tools/tillr-drain/internal/alertroute/route.go`](../../tools/tillr-drain/internal/alertroute/route.go), [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), [`tools/tillr-drain/internal/outsidework/triage.go`](../../tools/tillr-drain/internal/outsidework/triage.go), and [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go), and stamp `IntakeSource: "generated"` in [`tools/tillr-drain/internal/heavycadence/repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go) (`FileBestEffortRepairs`). Update [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go) validation so `dispatch_intake_sources` accepts `alert-triage` while keeping `"request"` strictly for human and whale requests.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition -run '^(TestIntakeSources|TestNameOnlyInOneConstantAndOnlyLifecycleConsumers)$' && go -C tools/tillr-item test ./item -run 'IntakeSource' && go -C tools/tillr-drain test ./internal/runtimeconfig ./internal/alertroute ./internal/outsidework ./internal/heavycadence && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `definition.IntakeSourceAlertTriage` and `item.IntakeSourceAlertTriage` (`"alert-triage"`) are part of the closed intake-source set and accepted by `git-landing` and `runtimeconfig.Validate` for `dispatch_intake_sources`.
  - **c2:** Alert routing (`RouteWithOptions`), alert triage (`fileTriageDefect`, `routeResolvedAlerts`), outside-work triage (`SettleOutsideWorkTriageWithPolicy`), and routine hold defects (`fileRoutineHoldDefectTx`) record `intake_source = "alert-triage"` rather than `"request"`, and `FileBestEffortRepairs` records `intake_source = "generated"`.
  - **c3:** Unit tests verify the stamped intake sources for each filing path, and `just format`, `just pack-sync`, and `TestArchitecture` pass cleanly.

### Task qb2: Enforce one scope gate across every dispatch path and add per-item manual unpause

Move `heldByDispatchScope` evaluation in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) (`decide`) ahead of `conflictDecision`, `splitCallDecision`, `rewriteCallDecision`, `repeatedUnfixedDecision`, and `filingReadDecision`, and enforce the same pure scope check on `workflow-next-node` continuations in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) (`pendingDecisionInternal`) so in-flight runs finish and park on follow-on nodes ([Section 3](./drain-quota-burn-and-scope-controls.md#3-control-1-one-scope-gate-and-separate-system-filings)). Remove `IsHeavyRepairItem` from unconditional safety-repair seeding in `computeDispatchScopeAdmitted` (treating existing `heavy-repair-*` items with empty `intake_source` as `generated`), and pause `alrt-*` triage in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) (`dispatchAlertTriage`) by default whenever `dispatch_intake_sources` is restricted unless `alert-triage` is included ([`OQ-QB2`](./drain-quota-burn-and-scope-controls.md#OQ-QB2)). Add per-item manual scope unpause in [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go) and [`tools/tillr-drain/dispatch_scope_face.go`](../../tools/tillr-drain/dispatch_scope_face.go) so an operator or agent can unpause an individual paused `heavy-repair-*` item or `alrt-*` triage run without widening global `dispatch_intake_sources`, and verify `tillr-drain why` reports scope-held items.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** qb1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/planner -run 'DispatchIntakeSources|DispatchScope' && go -C tools/tillr-drain test . -run '^(TestDispatchScope|TestArchitecture)$'`
- **Criteria:**
  - **c1:** When `dispatch_intake_sources` is restricted (for example to `["request"]`), `Plan` and `pendingDecisionInternal` hold excluded items before conflict resolution, split calls, rewrite calls, filing reads, repeated-failure retries, and next-workflow-node continuations; in-flight runs are not killed and park when their next step is planned.
  - **c2:** `heavy-repair-*` items (including existing store rows with empty `intake_source`) and `alrt-*` alert triage pause by default under a restricted `dispatch_intake_sources`, and manually unpausing one item or alert triage ID admits only that target without widening global `dispatch_intake_sources`.
  - **c3:** `tillr-drain why` reports scope-excluded items with the scope-paused hold reason, and `just format`, `just pack-sync`, and `TestArchitecture` pass cleanly.

### Task qb3: Count active leases regardless of item state and enforce express bonus, backend, and seat caps

Update [`tools/tillr-drain/internal/planner/running_agents.go`](../../tools/tillr-drain/internal/planner/running_agents.go) (`CollectActiveAgentPools` and `CollectActiveExpressAgents`) so every live run lease or active node run occupies a concurrency slot even when its item is `blocked` (never filtering live leases via `ReadBlockedOrSettledItemIDs`) ([Section 4](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up)). Keep `ordinary_lanes` plus configurable bonus `express` capacity (supporting a ratio of `ordinary_lanes`, a fixed count, or a floor, defaulting to a ratio with a floor of 1) in [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go) and [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) ([`OQ-QB3`](./drain-quota-burn-and-scope-controls.md#OQ-QB3)). Enforce `BackendCaps` and `SeatCaps` (with `0` or unset imposing no ceiling beyond pool limits) at both planning time and atomic claim time in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) (`applyPlanRecorded`, `applyReadyPlan`), and route post-gate review readers ([`tools/tillr-drain/internal/postgatereview/runner.go`](../../tools/tillr-drain/internal/postgatereview/runner.go)), alert triage ([`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go)), comment desks, and mechanic runs through the same cap check. Surface the binding cap reason in [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/planner -run 'ActiveAgent|Express|Cap' && go -C tools/tillr-drain test ./drain -run '^(TestExpressLimitZeroIsBindingOnlyWhenSet|TestRunningAgents)' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Live run leases on `blocked` items (including `conflict-answer@v1` runs) are counted in occupancy snapshots immediately, including existing leases present on loop restart.
  - **c2:** Express capacity operates as configurable bonus capacity above `ordinary_lanes` (ratio, fixed count, or floor; default ratio with floor 1) with an atomic claim-time check, and `BackendCaps` and `SeatCaps` are enforced at both planning time and claim time across ordinary work, express work, conflict resolution, rewrite calls, post-gate review readers, alert triage, comment desks, and mechanic runs.
  - **c3:** `tillr-drain why` names the specific backend, seat, or pool cap holding waiting items, and `just format`, `just pack-sync`, and `TestArchitecture` pass cleanly.

### Task qb4: Add staged reopen probe ramp-up after backend closure

Add a pure reopen-ramp state machine in a new internal package under `tools/tillr-drain/internal/` (keeping `struct Loop` within `TestArchitecture` ceilings) and wire it into [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`runPasses`) and [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) ([Section 4](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up)). When a backend transitions from closed (quota or infrastructure closure) back to open, cap that backend to at most 1 concurrent probe run until the probe exits cleanly or has been running and healthy for the default 60-second cool-in window before admitting remaining capacity.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** qb3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/planner -run 'Reopen|Ramp|Probe' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Reopening a closed backend admits at most 1 probe run on that backend even when multiple items are eligible and higher backend/lane capacity is configured.
  - **c2:** Once the probe run exits cleanly (or remains healthy past the configurable 60-second default cool-in window), full configured backend capacity opens; if the probe fails with another closure, the backend stays closed without launching a burst.
  - **c3:** Unit tests cover reopen-burst suppression, clean-exit promotion, cool-in promotion, and probe-failure re-closure, and `just format`, `just pack-sync`, and `TestArchitecture` pass cleanly.

### Task qb5: Fix alert template boilerplate, add filing-time deny-list validation, and bound rewrite/conflict escalation

Fix [`tools/tillr-drain/internal/alertroute/route.go`](../../tools/tillr-drain/internal/alertroute/route.go) so alert templates never emit commands forbidden by [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) (such as `tillr watch investigate` without `--store`) ([Section 5](./drain-quota-burn-and-scope-controls.md#5-control-3-strict-design-seat-admission-and-per-run-ceilings), [`OQ-QB4`](./drain-quota-burn-and-scope-controls.md#OQ-QB4)). Add filing-time boilerplate validation against [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) in [`tools/tillr-item/item/deny_list.go`](../../tools/tillr-item/item/deny_list.go) and [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) so forbidden boilerplate is rejected immediately at filing time rather than reaching an agent. Update [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) (`rewriteCallDecision`) to route mechanical request-wording rewrites (`F6`, `F7`, `F3`) to `plan` or `build` while reserving `design` for genuine architectural conflicts or `docs/design/` edits. Update [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) (`conflictDecision`) so generated items without `request_words` never dispatch to design conflict resolution and instead surface a structured hold for `whale` or `owner`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** qb1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'DenyList|FileRequest' && go -C tools/tillr-drain test ./internal/alertroute ./internal/planner -run 'Route|RewriteCall' && go -C tools/tillr-drain test ./drain -run 'TestConflictDecision' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Alert-routing templates pass [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) validation, and `item.FileRequest` rejects requests containing deny-list boilerplate at filing time with an actionable error.
  - **c2:** Mechanical request-wording rewrites (`F6`, `F7`, `F3`) dispatch to `plan` or `build` rather than `design`, while architectural conflicts and `docs/design/` rewrites remain on `design`.
  - **c3:** Generated items without `request_words` never dispatch to `conflict-answer@v1` on `design` and instead hold for `whale`/`owner`, and `just format`, `just pack-sync`, and `TestArchitecture` pass cleanly.

### Task qb6: Tighten category classification, gate `LEFT-UNDONE:` brief rendering, and fix `needsFilingRead`

Update [`tools/tillr-item/itemmeta/category.go`](../../tools/tillr-item/itemmeta/category.go) (`ClassifyCategory`) and [`tools/tillr-item/itemmeta/principle_zero.go`](../../tools/tillr-item/itemmeta/principle_zero.go) (`ShouldPromoteFeatureRequest`) so unrecognized imperative bugfix titles default to build-tier work rather than `CategoryFeature`, requiring positive feature signals or an explicit feature category before promoting a request onto `design` ([Section 5](./drain-quota-burn-and-scope-controls.md#5-control-3-strict-design-seat-admission-and-per-run-ceilings)). Gate the `LEFT-UNDONE:` instruction in [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) and [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go) so it is rendered only for items that carry request words and can legally accept partial-completion records. Fix [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) (`needsFilingRead`) to check whether a completed `request_filing_reads` row exists rather than `p.Latest[row.ItemID] != ""`, so a failed filing-read attempt (for example exit code 3 on quota) retries filing-read instead of leaking into `build`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./itemmeta -run '^(TestClassifyCategory|TestShouldPromoteFeatureRequest)$' && go -C tools/tillr-drain test ./internal/stager -run 'Brief|LeftUndone' && go -C tools/tillr-drain test ./drain -run 'FilingRead' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Imperative bugfix titles without positive feature signals (such as *"Do not fail..."* or *"Use configured..."*) classify onto build-tier work and are not promoted to `design` by `ShouldPromoteFeatureRequest`, while explicit or positively signaled feature requests still promote.
  - **c2:** Rendered briefs for generated items (without `request_words`) omit `LEFT-UNDONE:` instructions, while filed requests with `request_words` keep them.
  - **c3:** `needsFilingRead` returns `true` after a failed filing-read run that recorded no `request_filing_reads` row, and `just format`, `just pack-sync`, and `TestArchitecture` pass cleanly.

### Task qb7: Add default 15-minute per-run wall timeout and budget-exhausted outcomes

Set a configurable default 15-minute (900,000 ms) wall timeout for build and design workflow nodes in [`config/tillr/workflows/single-worker@v1.json`](../../config/tillr/workflows/single-worker@v1.json), [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json), [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), and [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), and forward configured wall-timeout, turn, and token ceilings to backend adapters that support them including [`tools/tillr-run/backends/agy/run-agy`](../../tools/tillr-run/backends/agy/run-agy) ([Section 5](./drain-quota-burn-and-scope-controls.md#5-control-3-strict-design-seat-admission-and-per-run-ceilings), [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)). When a run hits its ceiling, stop the process cleanly, preserve any committed work on the lane branch, and record a structured budget-exhausted outcome so the drain retry logic can account for it.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./run -run 'Timeout|Budget' && go -C tools/tillr-drain test ./drain -run 'Timeout|Budget' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Build and design workflow nodes carry a 15-minute (900,000 ms) default wall timeout when no explicit override is set, and `run-agy` receives `--print-timeout` for non-zero timeouts.
  - **c2:** Hitting the per-run wall timeout or budget ceiling stops the worker process cleanly, preserves any committed candidate on the lane branch, and records a distinct budget-exhausted outcome.
  - **c3:** Unit tests verify default timeout resolution, clean termination with preserved commits, and recorded budget-exhausted outcomes, and `just format`, `just pack-sync`, and `TestArchitecture` pass cleanly.

### Task qb8: Add per-item retry circuit breaker, fix trunk-red acquittal and no-op hashing, and make liveness dialect-aware

Implement a per-item retry circuit breaker in [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go) and [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) that tracks failed attempts and cumulative recorded tokens per item generation (resetting only when the operator or whale explicitly retries or amends the item) and escalates to `whale` after 4 failed attempts or 15M cumulative tokens while keeping identical-repeat detection as the fast path ([Section 6](./drain-quota-burn-and-scope-controls.md#6-control-4-per-item-retry-circuit-breaker-and-dialect-aware-liveness), [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)). Fix [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) (`trunkAlreadyRed`, `settleTrunkAlreadyRed`) so an accompanying gate-wrapper timeout does not block trunk-red acquittal when base replay confirms every failing check was already red on trunk. Fix [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go) (`endingEvidence`) and [`tools/tillr-drain/drain/repeated_ending.go`](../../tools/tillr-drain/drain/repeated_ending.go) so `RefusalNoOp` hashes its refusal detail alongside worktree state and triggers identical-repeat detection without resetting the workflow back to `classify`. Update [`tools/tillr-run/run/silence.go`](../../tools/tillr-run/run/silence.go) and [`tools/tillr-run/run/settled.go`](../../tools/tillr-run/run/settled.go) (`settledMonitor.observe`) so streaming backends keep the 15-minute byte-stream silence watchdog while buffered-envelope backends disable byte-stream silence and check process liveness (new commits, progress events, or active CPU time) bounded by the explicit per-run wall timeout from `qb7`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** qb7
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./run -run 'Silence|Settled' && go -C tools/tillr-drain test ./internal/runhistory ./internal/planner -run 'Repeat|Circuit|Breaker' && go -C tools/tillr-drain test ./drain -run 'TrunkAlreadyRed|RepeatedEnding|NoOp' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** The per-item circuit breaker escalates an item to `whale` after 4 failed attempts or 15M cumulative tokens within a generation, resets on explicit operator/whale retry or amendment, and surfaces a clear hold in `tillr-drain why`.
  - **c2:** Base replay confirming all failing checks were already red on trunk acquits the item even when a gate-wrapper timeout accompanied the failure, and repeated `RefusalNoOp` refusals hash refusal detail with worktree state and trip identical-repeat detection without resetting to `classify`.
  - **c3:** Buffered-envelope backends are never killed by `stream-silence` solely because `run.log` is 0 bytes while the process is active within its wall timeout, while streaming backends retain the 15-minute byte-stream silence watchdog, and `just format`, `just pack-sync`, and `TestArchitecture` pass cleanly.
