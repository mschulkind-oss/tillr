---
title: "Eight rules that let the drain run unattended - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - unattended-drain.md
summary: "Ground truth on HEAD and 10 build tasks (t1-t10) across Rules 1-8 of docs/design/unattended-drain.md. All owner questions are ruled; t1 is cancelled as superseded by the 2026-12-22 fix-forward ruling, and t4, t5, and t8 are cancelled as already built."
vantage:
  status-chip: true
---

# Eight rules that let the drain run unattended - implementation plan

**Design:** [`unattended-drain.md`](./unattended-drain.md)

All four owner questions ([`OQ-UD1`](./unattended-drain.md#OQ-UD1) through [`OQ-UD4`](./unattended-drain.md#OQ-UD4)) were ruled on 2026-11-21 in [`docs/design/unattended-drain.md`](./unattended-drain.md), so no task waits on open questions. The task cuts, package placements, and verification steps below are the designer's engineering choices, which the owner may overturn.

## Ground truth on HEAD

- **Already built - Rule 1 `lane_gate_selects` and `pre_gate_budget_ms` dividing line ([`OQ-UD1`](./unattended-drain.md#OQ-UD1), [Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)):** All 14 `tools/tillr*` Go modules and `tools/gate/` declare `lane_gate_selects` in [`tools/gate/checks/`](../../tools/gate/checks/) (`e328daa5`), wired into `Registry.Plan` ([`tools/tillr-gate/registry.go`](../../tools/tillr-gate/registry.go)) and `checksFace` ([`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go)). Under `checkExceedsPreGateBudget` ([`tools/tillr-gate/policy.go`](../../tools/tillr-gate/policy.go), `4f32278e`), suites within `test_budgets.pre_gate_budget_ms` (`120000` ms in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json)) run in the pre-merge lane gate, while the four over-budget whole-module suites (`go-test-tillr`, `go-test-tillr-drain`, `go-test-tillr-gate`, and `go-test-tillr-item`; `4f32278e`, `65ea2a24`, `a7e35c3e`) run post-merge in `--heavy-tree` under budget pressure (`TestModuleSuiteSelectionInLaneGatePlan`, `TestGatePlanChecksFaceIncludesModuleSuiteAndKeepsShortGate` in [`tools/tillr-gate/plan_test.go`](../../tools/tillr-gate/plan_test.go), and `TestCheckExceedsPreGateBudgetRepoPolicy` in [`tools/tillr-gate/policy_test.go`](../../tools/tillr-gate/policy_test.go)). Task `t4` is cancelled accordingly.
- **Superseded - Rule 2 automatic revert (`D-UD1`, `t1`):** the 2026-12-22 amendment to [landing principle 17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking) removes automatic post-gate reverts. Current trunk records a completed red proof and files or links one deduplicated fix-forward repair from current tip; legacy revert decoding remains only for old store events. Task `t1` is cancelled so no plan path can reintroduce the removed bisection/revert mechanism.
- **Already built - Rule 3 `outside_inputs`, `tier: live`, and fork-gate package scoping ([`D-UD2`](./unattended-drain.md#D-UD2), [`D-UD3`](./unattended-drain.md#D-UD3), `t5`):** [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go), [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go), [`tools/tillr-gate/change.go`](../../tools/tillr-gate/change.go), and [`tools/tillr-gate/plan.go`](../../tools/tillr-gate/plan.go) (`95833c6a`, `f17092df`) implement `tier: live`, `outside_inputs` declaration/validation and non-refusing `OutsideInputReport` reporting, `--upstream-base` fork-package scoping (`forkPackagesFromPaths`, `expandPackages`), and `isLiveCredentialEnv` credential stripping (`TestCheckFileOutsideInputsDeclarationAndValidation`, `TestOutsideInputCheckReportsWithoutRefusingCandidate`, `TestForkGateAndRebasePackageSelection`, `TestForkGateRunsWithoutLiveCredentials`); the repository's fork-delivery subsystem (`tools/tillr-drain/remotesync/fork_drift.go`) was later removed in `bd2ffa38`, and `rg -n '"outside_inputs"|"tier":\s*"live"' tools/gate/checks/ --glob '*.json'` currently finds 0 declarations on `main`. Task `t5` is cancelled accordingly.
- **Already built - Rule 4 running-agent limit and disk-only worktree budget ([`OQ-UD2`](./unattended-drain.md#OQ-UD2), `t9`):** [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/internal/worktreebudget/`](../../tools/tillr-drain/internal/worktreebudget/), and [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) (`66f173c0`, `a75a50b6`, `7e5a0c4a`) limit running workers via `--max-agents` (`--lanes` alias), deprecate/ignore `--worktree-count`, run with `ItemWorktrees: true` bounded by disk budget only, and report worktree counts and bytes in `why` (`TestWhyWorktreeStatusReportsCountsAndBytes`, `TestLoopRunsItemInItemWorktreeWithoutStagingPoolLanes`, `TestFinishedCandidatesInGateDoNotConsumeRunningAgentLimit`).
- **Already built - Rule 5 per-item fault isolation and effectful-step fault injection (`D-UD4`, `t2`):** `effectfulPassSteps` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) and `TestEffectfulPassStepsEnumerated` / `TestEffectfulStepFaultInjection` in [`tools/tillr-drain/drain/effectful_step_test.go`](../../tools/tillr-drain/drain/effectful_step_test.go) (`a7e6391d`, `ac8649a5`).
- **Already built - Rule 6 deterministic incident-class scenario suite and scenario-admitted binary rolling (`D-UD5`, `D-UD6`, `t6`, `t7`):** [`tools/tillr/scenario/incident_scenarios_test.go`](../../tools/tillr/scenario/incident_scenarios_test.go) (`3bff258f`) covers every scenario-bearing row of Section 7, and [`tools/tillr-roll/roll/roll.go`](../../tools/tillr-roll/roll/roll.go) (`RunScenarios`), [`tools/tillr-drain/restart/restart.go`](../../tools/tillr-drain/restart/restart.go) (`ScenarioAdmission`), and [`tools/tillr-drain/drain/build.go`](../../tools/tillr-drain/drain/build.go) (`BuildStamp.ScenarioRun`) (`913545ff`) gate binary rolls on the scenario suite without holding worker starts.
- **Already built - Rule 7 hold-rules table, reserved-decision validation, fence retirement, report-only refusal handling, `replaces` tracking, and rewritten blocker landings ([`OQ-UD4`](./unattended-drain.md#OQ-UD4), `D-UD7`, `D-UD9`, `D-UD11`, `t3`):** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) (`TestEveryReasonConstantHasAHoldRule` in [`tools/tillr-drain/hold_rules_test.go`](../../tools/tillr-drain/hold_rules_test.go), `TestOperatorMovedRulesDeclareReservedDecision` in [`tools/tillr-drain/holdrules/holdrules_test.go`](../../tools/tillr-drain/holdrules/holdrules_test.go)), [`tools/tillr-drain/drain/trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go) (`resolveBlockerReplacement`), [`tools/tillr-drain/fixer/trunk_rewrite_accept.go`](../../tools/tillr-drain/fixer/trunk_rewrite_accept.go) (`drain.trunk-rewrite-accepted`, `tillr drain accept-rewrite`), and [`tools/tillr-drain/drain/request_test.go`](../../tools/tillr-drain/drain/request_test.go) (`TestReportOnlyFindingCannotRefuseCandidate`) (`5b84629d`, `dbccfb24`, `d48f7785`).
- **Already built - Rule 8 `tillr-watch` alert rules and producers ([`D-UD10`](./unattended-drain.md#D-UD10), `t8`, `t10`):** All seven Section 6.8 rows (covered by nine rule files: [`trunk-red-no-repair.toml`](../../tools/tillr-watch/rules/trunk-red-no-repair.toml), [`drain-repair-refused.toml`](../../tools/tillr-watch/rules/drain-repair-refused.toml), [`drain-slot-idle.toml`](../../tools/tillr-watch/rules/drain-slot-idle.toml), [`drain-same-class-twice.toml`](../../tools/tillr-watch/rules/drain-same-class-twice.toml), the four immediate `predicate_match` rules [`drain-operator-hold.toml`](../../tools/tillr-watch/rules/drain-operator-hold.toml), [`drain-obstacle-hold.toml`](../../tools/tillr-watch/rules/drain-obstacle-hold.toml), [`drain-loop-fault.toml`](../../tools/tillr-watch/rules/drain-loop-fault.toml), and [`drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml), plus the `5m` `duration_without_event` pass-absence rule [`drain-loop-no-pass.toml`](../../tools/tillr-watch/rules/drain-loop-no-pass.toml)) and all three producers (`attachRepairedChecks` / the legacy `appendRevert` recorder, `observeSlotIdle` / `RecordSlotIdle`, and `itemPayload.IncidentClass` on `item.add`) are landed on `main` (`0994e270`, `5542435b`, `c4106486`, `df42aea9`). Task `t8` is cancelled accordingly.

## Map and traps

- **Drain architecture ceiling (`TestArchitecture`):** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Place new domain code under `tools/tillr-drain/internal/` (no new domain `.go` file directly in `tools/tillr-drain/drain/`), keep `*_bridge.go` and `*_aliases.go` files restricted to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.
- **Pack mirror and formatting:** Every task touching `tools/tillr*` must stage new files first, run `just format`, and run `just pack-sync` in the same commit so the pack mirror stays identical.
- **Scenario determinism (`D-UD5`, `D-UD6`):** Scenarios under `tools/tillr/scenario/` must not sleep, read the wall clock, or depend on machine load.

## Tasks

### Task t1: Repair a completed red proof without automatic revert

The original t1 asked for first-red attribution and automatic revert, but the 2026-12-22 amendment to [landing principle 17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking) supersedes that mechanism. Post-merge regressions now file or link a deduplicated fix-forward repair from current trunk; historical revert records are read-only compatibility data.

- **Seat:** `build`
- **After:** none
- **Cancelled by ruling:** `docs/design/landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking` - automatic post-gate revert and bisection are removed; reintroducing t1 would contradict the standing rule.
- **Waits on questions:** none
- **Verify:** none; cancellation reconciles this task with the landed policy and implementation rather than dispatching a no-op build.
- **Criteria:**
  - **c1:** Cancelled: a completed red proof records its failed check and files or links one deduplicated fix-forward repair instead of building an automatic inverse landing.
  - **c2:** Cancelled: later trunk movement cannot erase or duplicate that repair obligation, and `verdictsLeftByReverts` or `droppedRevertFor` can decode historical `drain.revert` events without starting a new revert.

### Task t2: Enforce per-item fault isolation with effectful-step fault injection

Enforce Rule 5 (`D-UD4`) across [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) by enumerating every effectful pass step (stage, pin, preserve, record, start a gate, land, clean up), testing fault injection at each step, and guarding against unenumerated effectful steps.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestEffectfulPassStepsEnumerated|TestEffectfulStepFaultInjection)$'`
- **Criteria:**
  - **c1:** Every effectful pass step in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) (stage, pin, preserve, record, start a gate, land, clean up) is enumerated in a step table, and a guard test fails if a new effectful step is added without a corresponding fault-injection row.
  - **c2:** Fault-injection tests at each enumerated step assert that failure keeps the loop running, holds only that item with the named cause, sets no flag read by another item's start, and starts a second ready item in the same pass.

### Task t3: Enforce reserved-decision hold-table checks, fence retirement, report-only refusal amendment, and refiled-blocker tracking

Complete Rule 7 ([`OQ-UD4`](./unattended-drain.md#OQ-UD4), `D-UD7`, `D-UD9`) across [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) so operator holds declare reserved decisions, remaining active fence enforcement is retired in favor of the deny-list, report-only verifier refusals amend without rebuilding, and waiters follow closed-and-refiled blockers.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^(TestArchitecture|TestEveryReasonConstantHasAHoldRule)$' && go -C tools/tillr-drain test -timeout 60s ./holdrules -run '^TestOperatorMovedRulesDeclareReservedDecision$' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestLandingRetiresItsDocumentBlockBeforeGateOutsideFence|TestReportOnlyFindingCannotRefuseCandidate|TestReplacesLinkFollowsClosedAndRefiledBlockerInPlanAndWhy|TestReplacesLinkReleasesNamedItemWaitWhenReplacementLands)$'`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) requires every hold reason whose mover is `operator` to declare which decision it reserves, and a unit test fails if any operator-moved reason omits it (`D-UD7`).
  - **c2:** Any remaining active fence enforcement is retired in favor of the shared-state deny-list ([`OQ-UD4`](./unattended-drain.md#OQ-UD4)), report-only verifier refusals amend the report against the same candidate without rebuilding (`D-UD9`), and `replaces` links allow waiters to follow a closed-and-refiled blocker automatically.

### Task t4: Run module suites in the lane gate for `tools/tillr*` and `tools/gate/` changes

Rule 1's `lane_gate_selects` plumbing is already built on `main` (`e328daa5`) across [`tools/tillr-gate/registry.go`](../../tools/tillr-gate/registry.go) (`Registry.Plan`), [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) (`checksFace`), and all `tools/gate/checks/go-test-tillr*.json` and `tools/gate/checks/go-test-gate.json` declarations, and the owner's subsequent 2026-12-03 `pre_gate_budget_ms` dividing-line ruling ([Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable), reinforced by [Section 3.7](../reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony)) excludes over-budget whole-module suites (`go-test-tillr`, `go-test-tillr-drain`, `go-test-tillr-gate`, and `go-test-tillr-item`, each exceeding `pre_gate_budget_ms=120000` in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json)) from pre-merge lane gate plans via `checkExceedsPreGateBudget` ([`tools/tillr-gate/policy.go`](../../tools/tillr-gate/policy.go); `4f32278e`, `65ea2a24`, `a7e35c3e`), running them post-merge in `--heavy-tree` while within-budget modules and `go-test-gate` run pre-merge (`TestModuleSuiteSelectionInLaneGatePlan` and `TestGatePlanChecksFaceIncludesModuleSuiteAndKeepsShortGate` in [`tools/tillr-gate/plan_test.go`](../../tools/tillr-gate/plan_test.go)). No further build work remains for `t4`.

- **Seat:** `build`
- **After:** none
- **Cancelled by ruling:** `docs/reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable` - Already built in `e328daa5`, and over-budget whole-module suites (`go-test-tillr`, `go-test-tillr-drain`, `go-test-tillr-gate`, `go-test-tillr-item`) are excluded from pre-merge lane gate plans under `pre_gate_budget_ms=120000` (`4f32278e`, `65ea2a24`, `a7e35c3e`; designer's reconciliation of [`OQ-UD1`](./unattended-drain.md#OQ-UD1) with [Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) and [Section 3.7](../reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony), which the owner may overturn).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test -timeout 60s . -run '^(TestModuleSuiteSelectionInLaneGatePlan|TestGatePlanChecksFaceIncludesModuleSuiteAndKeepsShortGate|TestCheckExceedsPreGateBudgetRepoPolicy)$'`
- **Criteria:**
  - **c1:** Cancelled (already built in `e328daa5` and refined in `4f32278e`, `65ea2a24`, `a7e35c3e` under [Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)): within-budget `tools/tillr*` modules and `tools/gate/` select their module suite into the pre-merge lane gate plan via `lane_gate_selects`, while over-budget suites exceeding `pre_gate_budget_ms` defer to post-merge `--heavy-tree`.
  - **c2:** Cancelled (already verified in `TestModuleSuiteSelectionInLaneGatePlan` and `TestGatePlanChecksFaceIncludesModuleSuiteAndKeepsShortGate`): changes outside `tools/tillr*` and `tools/gate/` keep the short lane gate without adding module suites.

### Task t5: Declare outside inputs on gate checks and scope fork gates to patched packages

Rule 3 ([`D-UD2`](./unattended-drain.md#D-UD2), [`D-UD3`](./unattended-drain.md#D-UD3); designer's decisions, which the owner may overturn) is already built on `main` (`95833c6a`, `f17092df`): [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) parses and validates `outside_inputs` (`checkFile.OutsideInputs`, defaulting `remember` to `false` when `outside_inputs` is non-empty) and `tier: live` (`TestCheckFileOutsideInputsDeclarationAndValidation` in [`tools/tillr-gate/checkfiles_test.go`](../../tools/tillr-gate/checkfiles_test.go)), [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) converts failing checks declaring `outside_inputs` into `ResultUnavailable` and appends `OutsideInputReport` entries ([`tools/tillr-gate/gate/gate.go`](../../tools/tillr-gate/gate/gate.go)) to `verdict.OutsideInputReports` without refusing the candidate (`TestOutsideInputCheckReportsWithoutRefusingCandidate` in [`tools/tillr-gate/run_test.go`](../../tools/tillr-gate/run_test.go)) and strips live credentials from non-live checks via `isLiveCredentialEnv` (`TestForkGateRunsWithoutLiveCredentials` in [`tools/tillr-gate/run_test.go`](../../tools/tillr-gate/run_test.go)), and [`tools/tillr-gate/change.go`](../../tools/tillr-gate/change.go) (`--upstream-base`, `ChangeCandidate.UpstreamBase`, `DeriveChange`) with [`tools/tillr-gate/plan.go`](../../tools/tillr-gate/plan.go) (`forkPackagesFromPaths`, `expandPackages`, `PlanPayload.ForkPackages`) scopes fork and rebase gate package selection to packages differing between the upstream base and the fork head (`TestForkGateAndRebasePackageSelection` in [`tools/tillr-gate/plan_test.go`](../../tools/tillr-gate/plan_test.go)). The repository's fork-delivery subsystem was later removed in `bd2ffa38`, and `rg -n '"outside_inputs"|"tier":\s*"live"' tools/gate/checks/ --glob '*.json'` currently finds 0 declarations on `main` because none of the tracked repo-local checks in `tools/gate/checks/` depend on outside inputs. No further build work remains for `t5`.

- **Seat:** `build`
- **After:** none
- **Cancelled by ruling:** `docs/design/unattended-drain.md#D-UD2` - Already built in `95833c6a` and `f17092df` (designer's reconciliation of [`D-UD2`](./unattended-drain.md#D-UD2) and [`D-UD3`](./unattended-drain.md#D-UD3), not an owner ruling; the owner may overturn it): `outside_inputs` declaration/validation and non-refusing `OutsideInputReport` reporting in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) and [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go), `--upstream-base` fork-package scoping in [`tools/tillr-gate/change.go`](../../tools/tillr-gate/change.go) and [`tools/tillr-gate/plan.go`](../../tools/tillr-gate/plan.go), and `isLiveCredentialEnv` credential stripping in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) already exist on `main`, leaving no remaining build delta.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test -timeout 60s . -run '^(TestCheckFileOutsideInputsDeclarationAndValidation|TestOutsideInputCheckReportsWithoutRefusingCandidate|TestForkGateAndRebasePackageSelection|TestForkGateRunsWithoutLiveCredentials|TestClassificationScanGoSites)$'`
- **Criteria:**
  - **c1:** Cancelled (already built in `95833c6a`, `f17092df`): [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) supports `outside_inputs` declarations and validation (`TestCheckFileOutsideInputsDeclarationAndValidation` in [`tools/tillr-gate/checkfiles_test.go`](../../tools/tillr-gate/checkfiles_test.go)), and [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) records failing `outside_inputs` checks as `ResultUnavailable` with `OutsideInputReport` entries in `verdict.OutsideInputReports` rather than appearing as the failing check of a candidate refusal (`TestOutsideInputCheckReportsWithoutRefusingCandidate` in [`tools/tillr-gate/run_test.go`](../../tools/tillr-gate/run_test.go), [`D-UD2`](./unattended-drain.md#D-UD2)).
  - **c2:** Cancelled (already built in `f17092df`): [`tools/tillr-gate/change.go`](../../tools/tillr-gate/change.go) (`--upstream-base`, `DeriveChange`) and [`tools/tillr-gate/plan.go`](../../tools/tillr-gate/plan.go) (`forkPackagesFromPaths`, `expandPackages`) scope fork and rebase package selection to packages differing between the upstream base and the fork head (`TestForkGateAndRebasePackageSelection` in [`tools/tillr-gate/plan_test.go`](../../tools/tillr-gate/plan_test.go)), and `isLiveCredentialEnv` in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) strips live credentials from non-live checks (`TestForkGateRunsWithoutLiveCredentials` in [`tools/tillr-gate/run_test.go`](../../tools/tillr-gate/run_test.go), [`D-UD3`](./unattended-drain.md#D-UD3)).

### Task t6: Build the deterministic incident-class scenario suite

Implement Rule 6's scenario suite (`D-UD6`) under [`tools/tillr/scenario/`](../../tools/tillr/scenario/) covering every incident class in Section 7 of [`docs/design/unattended-drain.md`](./unattended-drain.md) against a throwaway repository and store. For Section 7 row 7 ("A roll holds starts"), the scenario (`TestScenarioIncidentPendingRollDoesNotHoldStarts`) exercises the existing `drain.roll-pending` event without depending on `t7`'s roll-admission gating, keeping `t7` cleanly ordered after `t6`.

- **Seat:** `build`
- **After:** t1, t2, t3, t5, t9
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 120s ./scenario -run '^TestScenarioIncident'`
- **Criteria:**
  - **c1:** [`tools/tillr/scenario/`](../../tools/tillr/scenario/) contains a deterministic scenario for every incident class row in Section 7 of [`docs/design/unattended-drain.md`](./unattended-drain.md) that requires a scenario or check (including Rule 4 from `t9` for row 5 and the `drain.roll-pending` non-holding check for row 7 without requiring `t7`'s roll-admission wiring).
  - **c2:** Every scenario runs against a throwaway repository and store with no sleeps, wall-clock reads, or machine-load dependence.

### Task t7: Gate binary rolls on the scenario suite without holding worker starts

Implement Rule 6's roll admission (`D-UD5`) across [`tools/tillr-roll/roll/`](../../tools/tillr-roll/roll/), [`tools/tillr-drain/restart/`](../../tools/tillr-drain/restart/), and [`tools/tillr-drain/drain/build.go`](../../tools/tillr-drain/drain/build.go) so new drain builds run `t6`'s scenario suite while the live loop keeps running the old binary and preserves non-holding worker starts, swapping between passes on green and filing a trunk failure on red.

- **Seat:** `build`
- **After:** t6
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-roll test -timeout 60s ./roll -run '^TestScenarioSuiteGatesRollAdmission$' && go -C tools/tillr-drain test -timeout 60s ./restart -run '^TestScenarioAdmissionInSettleReplaceAndAdopt$' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestBuildStampIncludesAdmittingScenarioRunOnBuildLine|TestPostLandingRedScenarioSuiteStaysOnOldBinaryAndFilesTrunkFixer)$'`
- **Criteria:**
  - **c1:** A new drain build runs the scenario suite in [`tools/tillr-roll/roll/`](../../tools/tillr-roll/roll/) and [`tools/tillr-drain/restart/`](../../tools/tillr-drain/restart/) while the live loop continues running the old binary and starting workers without holding starts for pending rolls or in-flight gates.
  - **c2:** On green, the loop swaps to the new binary between passes and records the admitting scenario run on the loop's build line ([`tools/tillr-drain/drain/build.go`](../../tools/tillr-drain/drain/build.go)); on red, the loop stays on the old binary and files a trunk failure for Rule 2 repair.

### Task t8: Complete the Rule 8 `tillr-watch` alert rules and defaults

The watch-only portion of Rule 8 ([`D-UD10`](./unattended-drain.md#D-UD10), designer's split, which the owner may overturn) was first built in `0994e270`, which initially treated any `drain.revert` or `fixer-main-*` `item.add` as resolution. The current rule was changed later in `5542435b`: [`tools/tillr-watch/rules/trunk-red-no-repair.toml`](../../tools/tillr-watch/rules/trunk-red-no-repair.toml) now ships the `duration_without_event` / `global` / `10m` / `24h` escalation without autonomous remedies, and `TestTrunkRedNoRepairRule` verifies clearing only by a successful historical revert/drop or a green proof. A later fix added one more condition: an active drain-filed repair (a `fixer-main-*` item, or any item with `trunk_repair` set) holds the alert back, and blocking it lets the alert fire. The other three producer-backed rows (`Repair refused`, `Slot idle with work ready`, and `Same class twice`) are in `t10` and also landed (`c4106486`, `df42aea9`). No further build work remains for `t8`.

- **Seat:** `build`
- **After:** none
- **Cancelled by ruling:** `docs/design/unattended-drain.md#D-UD10` - First built in `0994e270` and changed to the current resolution semantics in `5542435b` (designer's reconciliation of [`D-UD10`](./unattended-drain.md#D-UD10), not an owner ruling; the owner may overturn it): [`tools/tillr-watch/rules/trunk-red-no-repair.toml`](../../tools/tillr-watch/rules/trunk-red-no-repair.toml), `TestTrunkRedNoRepairRule` in [`tools/tillr-watch/trunk_red_no_repair_rule_test.go`](../../tools/tillr-watch/trunk_red_no_repair_rule_test.go), and `escalate` / `operator-session` classification in [`tools/tillr-watch/triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go) already exist on `main`, while the four immediate Section 6.8 `predicate_match` rules remain immediate, leaving no remaining build delta.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-watch test -timeout 60s . -run '^(TestTrunkRedNoRepairRule|TestDrainOperatorHoldRule|TestDrainObstacleHoldRule|TestDrainObstacleHoldSkipsDrainMovedTrunkHold|TestDrainLoopFaultRule|TestDrainBackendClosedRule|TestShippedRuleReceiversMatchAlertTriageDesign|TestOperatorSessionWakeSurfaceWithCutoverShippedRules|TestDrainSettledDecisionConflictRule)$'`
- **Criteria:**
  - **c1:** Cancelled (first built in `0994e270`, then changed to current behavior in `5542435b`): `trunk-red-no-repair` fires after a red proof remains unresolved for `10m`; a successful historical `drain.revert`/drop or a green proof clears it, while a `fixer-main-*` filing alone does not.
  - **c2:** Cancelled (current behavior verified in `5542435b`): `TestTrunkRedNoRepairRule` verifies the threshold, the green-or-successful-historical-revert/drop clear, the persistence of escalation after a fixer filing, and that the rule executes no autonomous remedy.

### Task t9: Bound worktrees by disk check rather than a count multiplier

Implement Rule 4 ([`OQ-UD2`](./unattended-drain.md#OQ-UD2)) across [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/internal/worktreebudget/`](../../tools/tillr-drain/internal/worktreebudget/), and [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) so `--lanes` / `--max-agents` bounds running workers only, idle worktrees do not consume worker slots, and worktrees are refused only when the disk budget check fails.

- **Seat:** `build`
- **After:** t2, t3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^(TestArchitecture|TestWhyWorktreeStatusReportsCountsAndBytes|TestLoopRunsItemInItemWorktreeWithoutStagingPoolLanes|TestLoopCollectsEndedItemWorktreeAndScratchWhilePreservingRunningScratch)$' && go -C tools/tillr-drain test -timeout 60s ./internal/worktreebudget -run '^(TestMeasureLaneRoot|TestFormatBytes|TestWorktreeBudgetCacheHitsAndInvalidation)' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestWorktreeBoundDiskDefersReadyItemAndCountNeverDoes|TestWorktreeCollectLRUOnDiskBoundNotCount|TestFinishedCandidatesInGateDoNotConsumeRunningAgentLimit|TestEndedRunHeldOnFaultDoesNotCountTowardRunningAgentLimit)$'`
- **Criteria:**
  - **c1:** `--lanes` / `--max-agents` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) limits running workers only; held, blocked, or gate-waiting items keep their worktree in [`tools/tillr-drain/internal/worktreebudget/`](../../tools/tillr-drain/internal/worktreebudget/) without counting against worker slots so ready items start whenever a worker slot is free.
  - **c2:** New worktrees are refused only when the disk check fails (naming the disk check), worktrees are removed when their item lands, closes, or is preserved to a ref, and [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) reports the active worktree count.

### Task t10: Emit missing Rule 8 producer events and add the remaining `tillr-watch` alert rules

Complete the remaining three Section 6.8 alert rules (`D-UD10`, designer's split, which the owner may overturn) by adding their producer events/fields in [`tools/tillr-drain/`](../../tools/tillr-drain/) and [`tools/tillr-item/`](../../tools/tillr-item/) and the corresponding rules and tests in [`tools/tillr-watch/`](../../tools/tillr-watch/).

- **Seat:** `build`
- **After:** t8, t9
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestRepairRefusalRecordsRepairedChecksWithoutAlteringCauses|TestObserveSlotIdleUsesWorkerSlotAccounting)$' && go -C tools/tillr-drain test -timeout 60s ./internal/storelog -run '^TestRecordSlotIdleTransitions$' && go -C tools/tillr-item test -timeout 60s . -run '^TestIncidentClassRecordedOnItemAddWhenSupplied$' && go -C tools/tillr-watch test -timeout 60s . -run '^(TestRepairRefusedRule|TestSlotIdleRule|TestSlotIdleRuleSilentOnIntentionalWaits|TestSlotIdleRuleStillAlarmsOnGenuineStalls|TestSameClassTwiceRule|TestShippedRuleReceiversMatchAlertTriageDesign|TestOperatorSessionWakeSurfaceWithCutoverShippedRules|TestDrainSettledDecisionConflictRule)$'`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/`](../../tools/tillr-drain/) records the repaired check ID on fixer refusals and the legacy `appendRevert` recorder preserves it on compatibility events; `verdictsLeftByReverts` and `droppedRevertFor` decode historical revert payloads without altering `drain-repeated-refusal.toml`'s cross-item cause grouping. The drain also emits slot-idle-with-ready-work state/transition events when a worker slot is free while a ready item waits (using `t9`'s worker-slot accounting), and [`tools/tillr-item/`](../../tools/tillr-item/) records `incident_class` on `item.add` events when supplied.
  - **c2:** [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) adds rules and targeted tests for the three producer-backed Section 6.8 rows - repair refused twice for the same check (`2` refusals), free worker slot idle with ready work (`2m`), and same incident class twice in one run (`2` incidents) - with their delivery classified in [`tools/tillr-watch/triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go) and without executing autonomous remedies.
