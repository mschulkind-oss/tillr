---
title: "Finish state-machine migrations without duplicating state - implementation plan"
status: accepted
stage: BUILT
next: "Keep the route-owner contract green; no migration work remains."
updated: 2026-12-24
planning-actions: none
depends-on:
  - statemap-remaining-migrations.md
  - statemap-liveness.md
  - declarative-escalation-ladders-plan.md
tags: [tillr, plan, statemap, planner, holds]
summary: "Concrete, ordered plan for routing the four planner sinks and two settlement/fault sinks through generated statemap code, then binding the held states through declarative escalation policy."
---

# Plan: finish state-machine migrations without duplicating state

**Status:** 2026-12-24. Complete and built. `sm-rem-1` landed as `fdd3f543bfb27c7cdab692e0f101f4bd01e01966`, `sm-rem-2` as `11f971296d0029cc1a0463f799c30d28583629dc`, and `sm-rem-3` as `a8e0959917b765eda374435fa7d08d6e872edd82`; `sm-rem-4` retires the final auxiliary breaker selection and graduates this plan.

**Design:** [`statemap-remaining-migrations.md`](./statemap-remaining-migrations.md).

**Precedence:** the design wins on behavior; the tree at the build commit wins on names and placement; this plan is the first thing to update when the tree has moved. Stop and report rather than committing if a named symbol is gone, a predicted test does not fail for the stated reason, `del-r3` is already editing a named escalation file, or a required file is outside the migration fence.

**Completed gap:** The original 16-spec audit at `bfd141674d29` found only `adapter-refused` in a spec and five handwritten paths. The migration now routes planner, repeating-call, adapter-fault, and stale-base selection through generated routers; planner router errors are fatal.

## Map

| Path | Change |
| :--- | :--- |
| `tools/tillr-drain/internal/runrecovery/run-recovery.sm` | **new** - topology for breaker, missing/unjudged run, and repeating-call disposition |
| `tools/tillr-drain/internal/runrecovery/zz_generated_transitions.go` | **new, generated** - typed state/event router |
| `tools/tillr-drain/internal/runrecovery/handlers.go` | **new** - pure guards/effects returning planner and settlement output |
| `tools/tillr-drain/internal/runrecovery/run_recovery_test.go` | **new** - router totality, bounds, outputs, and undeclared-transition behavior |
| `docs/reference/run-recovery-transitions.md` | **new, generated** - exported machine reference |
| `tools/tillr-drain/internal/planner/plan.go` | replace the four sink decisions and stop suppressing router errors |
| `tools/tillr-drain/drain/repeating_call.go` | use generated routing before recording a fresh or held repeating-call ending |
| `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm` | add stale-base settlement/held topology; retain adapter-refused in `triage_fault_held` |
| `tools/tillr-drain/internal/holdlifecycle/zz_generated_transitions.go` | **generated** update |
| `tools/tillr-drain/internal/holdlifecycle/handlers.go` | pure stale-base and raise-fault guards/effects |
| `tools/tillr-drain/internal/holdlifecycle/hold_lifecycle_test.go` | adapter and stale-base transition coverage |
| `tools/tillr-drain/drain/item_fault.go` | validate `raise_fault` through generated routing in the write transaction |
| `tools/tillr-drain/drain/stale_base.go`, `trunk_repair.go`, `pass.go`, `loop.go` | adapt stale restage/hold callers to the generated output; no new state store |
| `tools/tillr-drain/internal/domainpolicy/` | validate each migrated hold against the discovered generated state |
| embedded `git-lean` escalation policy | bind the six reasons to exactly one generated state and executable handler, landed with `del-r5` |
| `docs/design/declarative-escalation-ladders-plan.md` | record the six-state binding dependency in `del-r5` |
| this design and plan | advance to `BUILT` only after code, policy binding, and full verification land |

## Reuse before writing

- **`holdlifecycle` generated conventions:** mirror `hold-lifecycle.sm`, `zz_generated_transitions.go`, `handlers.go`, and `hold_lifecycle_test.go`. The existing machine already proves that a `.sm` state can be derived from durable fault facts rather than persisted separately.
- **Fault transaction:** keep `appendItemFaultTx` as the one effectful writer. Add generated validation before the append, not a competing write.
- **Breaker arithmetic:** reuse `runhistory.EvaluateCircuitBreaker` and `CircuitBreakerState.Reason`. Pass `Tripped` and the already-built reason into `runrecovery.Step`; do not reimplement thresholds in handlers.
- **Repeating-call history:** reuse `runhistory.RepeatedCall`, `ReadRepeatedCalls`, and the preserved `Backends` / `RunID` facts. Replace only the route choice with generated output.
- **Stale-base facts:** reuse `lanepool` refusal/preservation classification, `recordStaleBase`, `holdStaleItemBase`, and `settleRebasedBase`. Generated routing chooses between their existing effects; it does not perform Git operations.
- **Liveness:** use the real bounded repetition count and real recovery exits. Follow D-SML8: no synthetic wait, lock, or counter just to make `--liveness` green.
- **Policy binding:** `del-r3` supplies topology/handler verification and `del-r5` supplies hold-table extraction. The migration must call those interfaces, not recreate them.

## House style and traps

- **Constraint - pure planning remains pure.** `internal/planner` must not perform store writes, filesystem writes, Git, or process effects. A generated router supplies output; the existing pass/apply shell commits effects.
- **Constraint - fail closed on router errors.** `ErrUndeclaredTransition`, a handler error, or an output of the wrong type aborts the plan. Never map it to `run-link-missing`.
- **Constraint - one route owner.** A direct Go branch selecting one of the six migrated reasons outside a generated effect is a defect, even if the output happens to match current behavior.
- **Constraint - no persisted generated state.** Do not add columns, tables, event payload fields, or a state cache that stores `runrecovery.State` / `holdlifecycle.State` as authoritative data.
- **Constraint - no new domain `.go` file under `tools/tillr-drain/drain/`.** `TestArchitecture` enforces the boundary. Add the router and helpers under `internal/runrecovery` and existing internal hold packages.
- **Trap - repeated ending is recorded in two shapes.** Item-level runs settle through `settleRepeatingCall`; workflow nodes use `restartRepeatingNode`. Both must feed the same generated route before updating node state or abandoning a lane.
- **Trap - `run-link-missing` has no single source.** Missing run row, missing finish, and finished-without-outcome are separate observations. Preserve their detail strings while collapsing only the route choice into one held state.
- **Trap - stale-base may be retryable or final.** Automatic restage and a preserved-work fault are two generated exits from one event. Do not route every stale-base error directly to `stale_base_fault_held`.
- **Trap - `adapter-refused` is already partially represented.** Adding a new held state would duplicate `triage_fault_held`. Fix the write path and retain the existing planner/clear path.
- **Trap - hold wording is compatibility data.** `holdrules` / policy rows keep class, mover, and instructions; they do not decide topology. Do not import `holdrules` into the generated router to reconstruct transitions.
- **Coordination - `del-r3` is fenced off.** `sm-rem-1` and `sm-rem-2` must not edit `tools/tillr/escalation/`, `tools/tillr/domainpolicy/`, or the startup compiler path until `del-r3` is landed. `sm-rem-3` starts after that prerequisite.

## Tasks

### Task sm-rem-1: add `run-recovery` and migrate the four planner sinks

- **After:** none. This slice is independent of `del-r3` and does not edit escalation compiler code.
- **Settled (do not re-open):** the generated router owns disposition, while `runs`, retries, breaker arithmetic, and the existing decision envelope remain authoritative facts. The external reason strings and the one-fresh-attempt repeating limit do not change. Router errors are fatal to planning.
- **Tests first:** add `internal/runrecovery/run_recovery_test.go` with table cases for breaker hold, missing run row, missing finish, unjudged interrupted recovery, unjudged wall hold, first repeating call, repeated-after-fresh hold, and malformed input. Add a planner test proving an injected/unknown route returns a planning error and does not emit any `ActionHold` decision. Before production wiring, the focused test command must fail because the generated package does not yet exist.
- **Red command:** `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./internal/runrecovery ./internal/planner -run 'TestRunRecovery|TestPlan.*Router|TestPlanner.*Undeclared'`.
- **Change:** create the `.sm`, generated Go, pure handlers, generated Markdown reference, and package tests. Replace the breaker/repeating/unclassified terminal branches in `planner.decide` and `retryHoldReason` with generated outputs. Preserve returned-ending, refusal, gate, and conflict routes outside the six-reason scope. Refactor repeated-call route construction in `drain/repeating_call.go` and both item/workflow settlement paths to use the same generated event.
- **Invariant tests:** call `Step` directly for every `(state,event)` branch; prove `RepeatingCallCount=0` reaches `fresh_attempt`, `Count=1` reaches `repeating_call_held`, and an out-of-range negative count is rejected. Prove breaker detail text is returned byte-for-byte from the existing `CircuitBreakerState`.
- **Generated artifacts:** run `statemap gen --go`, `statemap export --md`, and their `--check` forms. Do not hand-edit generated files.
- **Gates:**
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./internal/runrecovery`
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./internal/planner -run 'TestPlan|Test.*Circuit|Test.*Unjudged|Test.*LinkMissing|Test.*Repeating'`
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./drain -run 'Test.*Repeating.*Call|Test.*Planner.*Retry|Test.*UnstartedRun'`
  - `go run -C tools/statemap ./cmd/statemap-repo-check --liveness`
- **Fences:** no changes to `holdlifecycle`, `holdrules`, escalation compilers, stale-base production paths, or pack mirrors in this task.
- **Commit:** `refactor(statemap): route planner run sinks through generated recovery`
- **Report:** red command/output, generated check output, targeted green commands, and the exact planner branches removed.

### Task sm-rem-2: make adapter and stale-base writes enter `hold-lifecycle`

- **After:** sm-rem-1.
- **Settled (do not re-open):** `adapter-refused` continues to use `triage_fault_held`. `stale-base` gets one held state in `hold-lifecycle`; automatic clean restage remains terminal and non-mutating in the router. Existing item-fault and stale-base events remain authoritative.
- **Tests first:** extend `hold_lifecycle_test.go` to require generated `raise_fault` selection for adapter refusal and generated `settle_stale_base` outcomes for clean restage, preserved dirty work, in-progress work, and contradictory facts. Add transaction tests in `drain` proving an invalid generated route appends neither an item fault nor a stale finding, and a duplicate stale hold remains idempotent.
- **Red command:** `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./internal/holdlifecycle ./drain -run 'Test.*RaiseFault.*Adapter|Test.*Stale.*Statemap|Test.*StaleItemBase'`.
- **Change:** extend `hold-lifecycle.sm` with `stale_base_fault_held`, the `stale_base_restage` terminal, and `settle_stale_base`; regenerate Go/docs. Route `appendItemFaultTx` / `holdItemFaultTx` through `EventRaiseFault` inside the same transaction. Replace the final stale route choices in `stale_base.go`, `trunk_repair.go`, `pass.go`, and the stage path in `loop.go` with generated output. Keep Git preservation, refs, event append, lane release, and report text in the existing effect shell.
- **Invariant tests:** preserve exact `adapter-refused` detail, no backend failure charge, one active stale fault, retained item/run refs, clear-fault command, and current clean-lane restage behavior. Verify `stale_base_fault_held` is not also classified into a new `runrecovery` state.
- **Gates:**
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./internal/holdlifecycle`
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./drain -run 'Test.*Adapter|Test.*Stale|Test.*Preserv|Test.*UnstartedRun|Test.*Sett'`
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./internal/planner -run 'Test.*Fault|Test.*Stale'`
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`
  - `go run -C tools/statemap ./cmd/statemap-repo-check --liveness`
- **Fences:** do not edit `del-r3` compiler files or alter handler/mover text. Do not add lane lock declarations to `hold-lifecycle`.
- **Commit:** `refactor(statemap): route fault and stale-base settlement`
- **Report:** red/green output, generated checks, and evidence that no fault or stale finding is appended on a router error.

### Task sm-rem-3: bind the six held states through `del-r3` and extract them through `del-r5`

- **After:** sm-rem-2 and the landing of `del-r3`. Coordinate this task with `del-r5`; do not reopen the `del-r3` compiler implementation in this worktree.
- **Settled (do not re-open):** each active reason has exactly one `sm_state` from the table in the design and exactly one executable handler. The router owns topology; policy owns display and handler metadata. No owner machinery hold is introduced.
- **Precondition:** the `del-r3` task's focused verification passes and `escalation.CompileFiles` accepts discovered state/handler maps. If either is false, stop and report rather than recreating the compiler.
- **Tests first:** add contract cases in `internal/domainpolicy` for the six migrated reasons. Include unknown state, duplicate reason, nil handler, duplicate `match_prefix`, and a historical `why` read. Add a clean embedded `git-lean` policy check and a non-Git fixture proving the core compiler does not assume Git hold spelling.
- **Red command:** `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./internal/domainpolicy ./holdrules -run 'Test.*Statemap.*Hold|Test.*MigratedHold|Test.*Why.*Hold'`.
- **Change:** bind the six `sm_state` targets in the embedded policy; remove corresponding live exact/prefix decisions from Go as part of `del-r5`; keep historical rendering only where the current hold table promises it. Update [`declarative-escalation-ladders-plan.md`](./declarative-escalation-ladders-plan.md) to list the new states as extraction inputs, not as a parallel policy implementation.
- **Policy contract:** `retry-circuit-breaker -> retry_breaker_held -> rung:whale`; `run-link-missing -> run_link_missing_held -> drain:recoverOrFileDefect`; `run-unjudged -> run_unjudged_held -> rung:whale`; `repeating-call -> repeating_call_held -> drain:restartFreshOrFileDefect`; `stale-base -> stale_base_fault_held -> seat:designer`; `adapter-refused -> triage_fault_held -> rung:whale`.
- **Gates:**
  - `TMPDIR=/var/tmp go -C tools/tillr test -timeout 60s ./escalation/... ./domainpolicy/...`
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s ./internal/domainpolicy/... ./holdrules/... -run 'Test.*Hold|Test.*Policy|Test.*Why'`
  - `TMPDIR=/var/tmp go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$|^TestContractEveryNonTerminalStateHasExecutableHandler$'`
  - `go run -C tools/statemap ./cmd/statemap-repo-check --liveness`
- **Fences:** no topology change in `run-recovery` or `hold-lifecycle` unless the `del-r3` verifier finds a real undeclared edge. Fix a real graph gap in a separate migration commit, not by weakening validation.
- **Commit:** `refactor(policy): bind migrated statemap holds`
- **Report:** compiled state/handler bindings, removed Go literals, policy and contract results, and any historical presentation exceptions.

### Task sm-rem-4: retire duplicate switches and graduate the docs — built

- **After:** sm-rem-3.
- **Tests first:** add an architecture/contract test that scans production Go for literal selection of the six migrated reasons and fails on a new direct decision outside the generated handler adapters. Add a positive allowance list for string use in constants, tests, diagnostics, persisted-event decoding, and the declarative policy source.
- **Audit commands:**
  - `rg -n --glob '*.go' 'ReasonRetryCircuitBreaker|ReasonRunLinkMissing|ReasonRunUnjudged|ReasonRepeatingCall|ReasonStaleBase|ReasonAdapterRefused' tools/tillr-drain`
  - `rg -n --glob '*.go' '"retry-circuit-breaker"|"run-link-missing"|"run-unjudged"|"repeating-call"|"stale-base"|"adapter-refused"' tools/tillr-drain/internal/planner tools/tillr-drain/drain`
  - `go run -C tools/statemap ./cmd/statemap-repo-check --liveness`
- **Change:** delete only the obsolete selection switches/helpers proved unreachable by the negative audit; do not delete reason constants, wire compatibility, or durable-event readers. Update the migration design and this plan to `status: accepted`, `stage: BUILT` with the landed commits and verification evidence. Add the observable one-route-owner and liveness guarantees to the relevant system reference if the generated transition document does not carry them.
- **Full verification:** use the repository gate commands named for the changed packages, plus `TMPDIR=/var/tmp go test` for every touched Go package. Keep the existing `GOCACHE` untouched.
- **Document gate:** `uvx vantage-check docs/design/statemap-remaining-migrations.md docs/design/statemap-remaining-migrations-plan.md`.
- **Fences:** no policy redesign, reason rename, data migration, or unrelated hold extraction.
- **Commit:** `docs(statemap): graduate remaining migration design`
- **Built:** The final direct selection was the auxiliary workflow retry ceiling in `auxiliaryCapHold`; it now calls the planner's generated `BreakerHoldDecision` adapter. `checkMigratedReasonSelectionOwnership` in `TestArchitecture` rejects a future direct `Reason` assignment/composite/return or migrated switch case in production planner or drain code unless the exact function is categorized as compatibility decoding, diagnostics, or a generated output adapter.
- **Intentional literal uses:** Reason constants preserve wire compatibility; tests assert compatibility; diagnostics and `why` readback render historical values; `workflow_order` decodes persisted node outcomes; hold/fault callers pass semantic facts into generated writers; and declarative policy remains the state/handler source. The literal audit on 2026-12-24 found only tests and one comment in the planner/drain production scope after replacing stale-base literals with constants.
- **Verification evidence (2026-12-24):** `go -C tools/statemap run ./cmd/statemap-repo-check --liveness` exited 0; the focused architecture, planner, repeating/adapter/stale tests exited 0; and `go -C tools/tillr-drain build ./...` exited 0.

## Ships with

- **Generated state map:** one run-recovery transition reference and refreshed hold-lifecycle transition reference.
- **Unit coverage:** all six hold routes, repeating bounds, breaker detail pass-through, stale clean/preserved outcomes, adapter classification, and strict undeclared-transition errors.
- **Integration coverage:** planner -> decision, item-level and workflow repeating settlement, stale base preservation/restage, adapter fault -> retry, `why` rendering, and alert/handler lookup.
- **Contract coverage:** one reason -> one `.sm` state -> one executable handler; no direct planner switch may return a migrated sink; `--liveness` catches sink cycles and undeclared held states.
- **Compatibility:** existing event kinds, payload fields, reason strings, retry flags, mover instructions, clear commands, and historical reads remain unchanged.
- **Documents:** the two generated transition references, this design, this plan, and the `del-r5` plan. Advance the design/plan to `BUILT` only in sm-rem-4.

## Do not

- Do not add a generated-state database column, shadow state table, or event solely to save `State`.
- Do not duplicate breaker thresholds, hold policy, or escalation handler selection inside a generated handler.
- Do not fabricate a timeout/lock/retry count to satisfy liveness.
- Do not let a generated router error become `run-link-missing` or any other user-facing hold.
- Do not change owner routing or reintroduce `conflict-owner` / `obstacle-owner`.
- Do not modify `del-r3` compiler files from a migration slice; land the independent router work first and bind it after `del-r3`.

## Blockers

None from design. Build preconditions are technical sequencing only:

- `sm-rem-3` waits for `del-r3` to land.
- Policy extraction waits for the `del-r5` hold-table task when those tasks are not combined safely.
- A generated graph must stay green under `--liveness`; changing the graph to make a wrong implementation pass is a stop-and-report condition.
