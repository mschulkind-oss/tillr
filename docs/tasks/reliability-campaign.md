---
title: "Reliability campaign: repair, simulate, fuzz, and prove"
status: accepted
stage: DECIDED
next: "Build the approved controlled replay harness and integrate reviewed B4 interruption and B6 input-fuzz tests."
tags: [tillr, correctness, testing]
---

# Reliability campaign: repair, simulate, fuzz, and prove

**Revised:** 2026-12-14. The owner requested deterministic simulation testing and fuzzing
inside the current campaign. This document owns campaign scope, task status and completion
criteria. It does not approve a harness architecture or replace the build plans that follow
its design. The existing A/B/C labels stay stable; B5 and B6 are added.

## What each technique contributes

- **Regression testing** preserves a particular failure as a permanent test.
- **Deterministic simulation testing (DST)** runs real system logic with controlled event
  ordering and faults. A recorded schedule must replay the same result. A seed is the input
  that determines generated choices; record the actual schedule as well.
- **Fuzzing** generates and varies inputs or action sequences to find violations. Input
  fuzzing challenges parsing and validation; schedule fuzzing explores competing actions
  through the deterministic replay harness. Retain the smallest reproducing case found.
- **Model checking** explores allowed actions in a simplified model within stated bounds.
  Quint is the proposed modeling language. A model result needs a mapping to production
  behavior before it supports a claim about Tillr.
- **Mutation testing** deliberately removes or breaks one defense to check whether a test
  detects its absence.

DST controls execution; fuzzing chooses cases to explore. Neither a passing fuzz campaign
nor exhaustive exploration of a bounded model proves unrestricted production safety.

## Scope and operating limits

**Tillr Core** owns scheduling, store transactions, ownership and recovery. The **Git-landing
charter** owns Git-specific candidate verification and landing behavior. **Composition**
checks exercise their interaction, including process crashes and concurrent cleanup.
Reusable external-charter guarantees require a separate non-Git consumer test in B4.

Use scripted local workers, disposable stores and repositories, and no paid model calls.
Keep the automated drain stopped during this campaign. Preserve live work, owner holds and
pins. Committed code, pushed code, verified code and installed code are separate facts.
A test must not invent new retry limits, lease expiration or exactly-once external effects.

## A: Prepare

### A1: Calibrate historical incidents

**Complete for the original set:** 18 incidents selected after screening 420 commit subjects.
For each incident, identify the failure mechanism and the earliest effective safeguard.

The existing set seeds both DST schedules and fuzz inputs. New discoveries extend coverage;
they do not erase the original incident definitions or inflate their proof counts.

### A2: Stabilize the baseline

**Complete for the original baseline:** the five original failures were repaired.
Subsequent confirmed test and infrastructure failures remain defects to repair, not reasons
to retry unchanged until green.

For B5/B6, record the source revision, environment, seed corpus (the saved starting cases),
fault boundaries, run budgets and assertions before measuring results. Separate a harness
failure from a product failure; neither counts as a passing campaign.

## B: Build safeguards and discovery tools

### B1: Ownership, dispatch and settlement

**Current repairs integrated and locally verified.** Snapshot/claim owner protections,
resumed-candidate settlement and auxiliary-review owner guards are integrated. Independent
review caught the no-workflow candidate judgment bypass; its regression now checks repeated
holds, preservation of evidence and resumption after the owner answers.

**Done when:** owner waits prevent unauthorized work; legitimate settlement and owner release
still progress; repeated planning preserves pending evidence. Permanent regressions cover
ordinary dispatch and completion handoff. Feed these schedules into B5/B6.

### B2: Resource lifecycle, recovery and cleanup

**Integrated and locally verified for the current repairs.** Stable collection/dispatch
exclusion, pending-checkout protection, live-child protection and missed-wake recovery have
production-path regression coverage. Large-history reader cost is being measured.

**Done when:** every participating destructive collector preserves active or pending work,
then collects it after protection ends. Test both race orders, independent collectors,
resumed readers and unrelated sibling cleanup. Retain process/filesystem integration tests
where simulation cannot represent the operating system faithfully.

### B3: Evidence and completion consistency

**Partly complete.** Split settlement and resumed-run receipt handling are repaired.
External-hook verdict replay remains a separate limitation exposed by B4 calibration.

**Done when:** recovered evidence belongs to the current candidate and attempt; stale records
do not settle newer work; missing evidence remains visible. Test restart boundaries and
legitimate rejudgment. Do not deduplicate all identical verdict content.

### B4: Reusable conformance kit and non-Git reference charter

**Five permanent cases integrated and locally verified; broader kit unfinished.** The
successful pair, missing receipt, identical duplicate, conflicting duplicate and authorized
retry cases use original offline paired-evaluation fixtures and the public CLI. The retry
case retains failed-attempt evidence and distinguishes all attempted synthetic units from
the selected pair. Interrupted-publication coverage is in progress. A readiness audit
separates existing behavior tests from cases that require a new Core contract.

**Done when:** committed, documented tests cover a missing arm, duplicate versus retry,
conflicting records, all attempted synthetic costs, inconclusive versus tooling-fault,
partial publication and restart. A cooperative sink must show one visible comparison,
without requiring one hook invocation. Run these cases through the shared replay approach
where applicable. Keep consumer-specific behavior distinct from Core guarantees.

### B5: Shared deterministic simulation and replay

**Design approved; build planning active; reusable harness not built.** Existing
controlled-order regressions and small offline models are starting material, not completion
of this stage. The owner approved the [controlled-boundary design](../design/drain-deterministic-simulation.md#decision-ledger)
and authorized its implementation on 2026-12-14.
The resumed receipt test (`TestResumeRestartAfterLandingReceipt` in the
[settlement tests](../../tools/tillr-drain/drain/resume_settlement_test.go)) supplies a real
child-process interruption. The non-Git `TestHookCompletionRestartAfterMove` in the
[hook tests](../../tools/tillr-drain/drain/hook_completion_test.go) supplies a second consumer
boundary. Neither is a general generated scheduler.

1. Complete the [simulation design](../design/drain-deterministic-simulation.md) and its
   grounded build handoff. Reuse real planner/store/settlement logic with scripted workers;
   control the relevant clock, event delivery and crash boundaries explicitly.
2. Start with restart between publication of a landing receipt and settlement, including a
   resumed run. Record source revision, choices, ordered trace and failed assertion.
3. Add the cleanup-versus-dispatch and owner-hold-versus-auxiliary-review schedules from
   B1/B2. Replay each historical failure and its repaired version.
4. Check safety after each action and recovery after faults stop and eligible participants
   get turns. An owner hold is a valid wait; a pending drain action that never advances is not.
5. Keep the replay cases and fixtures in the repository. Prove that the harness catches an
   independently broken defense. Report which real process/Git effects remain outside it.

**Done when:** the named cases replay reproducibly, use production logic, distinguish valid
waits from stranded work, and fail with the relevant defense removed. Git-specific adapters
must not become a hidden dependency of Core-only tests.

### B6: Input and schedule fuzzing

**First bounded baseline exposed a repaired fixture defect; expanded targets pending.** Both
seed suites passed. One 60-second planner run passed 68 executions; graph exploration failed
after 716 executions because its fixture omitted the production `cut` and `owner-question`
declarations. The retained input failed before and passed after the narrow fixture repair;
a refusal control still rejects an undeclared action. A fresh post-fix 60-second graph run
reported 53,851 executions with no new failure. The baseline failure remains part of the
record. Neither run covers competing process schedules. Two existing
action-sequence targets provide a starting point: `FuzzPlannerRetryMoverTotality` in the
[planner retry tests](../../tools/tillr-drain/drain/planner_retry_fuzz_test.go) checks consistency
between retry authority and the named next mover; `FuzzFogOfWar` in the
[graph-policy tests](../../tools/tillr-drain/internal/graphpolicy/fuzz_test.go) checks graph
transitions and waits. These sequential traces do not schedule real competing process
completions, crashes or notification delivery. Inventory is source inspection, not a new
exploration run.

1. Add or reuse input targets for relevant event/report decoding, validation and identity
   boundaries. Assert semantic outcomes, such as rejection without state changes, rather
   than only absence of a panic.
2. Feed generated legal action sequences and fault choices into B5. Exercise duplicate,
   delayed and stale evidence, restarts, competing ownership and cleanup. Test malformed
   external inputs separately from legal internal schedules.
3. Seed exploration from the historical cases. Bound actors, steps and injected faults;
   declare assumptions and exploration budgets before running, not after seeing results.
4. Save failures, reduce reproducing sequences and turn confirmed defects into permanent
   regressions. Preserve the failing verdict until the defect is explained and repaired.
5. Keep deterministic saved-case replay in normal local/CI checks. Specify a separate bounded
   exploration job and its corpus retention before making fresh fuzz exploration a CI gate.

**Done when:** input and schedule targets run, report their explored scope, retain replayable
failures and detect the selected broken defenses. Schedule exploration depends on B5; input
fuzzing can proceed in parallel. Report zero discovered failures as a bounded observation.

## C: Prove and resume

### C1: Historical replay, adversarial exploration and proof audit

**Active.** All 18 original incidents have provisional classifications: nine structural
exclusions under named assumptions, six recovery mechanisms and three detection mechanisms.
Review has exposed omitted schedules; retain qualifications rather than calling this universal
proof. Permanent shared DST, campaign fuzz targets and their exploration remain unfinished.

**Done when:**

- Each original incident names its invariant, enforcement, assumptions and regression.
- Applicable cases run through B5, and B6 challenges combinations beyond the handpicked cases.
- Selected independent defense mutations fail for the intended reason; surviving mutations
  and missing observations remain visible.
- Confirmed campaign defects are repaired and verified, or explicitly block restart.
- The [Quint work](../design/drain-quint-protocols.md) maps its first bounded recovery model
  to a real Go replay. State the explored bounds and any production behavior outside them.
- Retained evidence names commands, source revisions, results and dates in the repository.

### C2: Controlled rollout and attended restart

**Not started.** Local fast gates through `58cbc7c6a` are green. This is not deployment or
native macOS verification, and the running installation has not received this campaign.

**Entry criteria:** remaining confirmed blockers repaired; B4/B5/B6 and C1 completion evidence
reviewed; applicable local gates and exact-revision hosted CI green; preserved live work and
holds reconciled without discarding them. Establish a predeclared bounded fuzz exploration
result and a replayable corpus before restart. A longer campaign may continue afterward.

Roll and verify the installed revision only after those conditions and the existing owner
restart boundary are satisfied. Begin attended operation at two ordinary lanes and one
express lane. Consider five plus two only after measured readiness. An empty queue does not
by itself demonstrate successful completion.

## Current verification and parallel work

On 2026-12-14, the integrated cleanup regression command and
`just done --fast --since 0e21fcd9b` passed at `334d5398b`. The inner and outer hook-parity
tests and `just done --fast --since 334d5398b` passed at `58cbc7c6a`. These are local results;
previous hosted CI was red and the repaired candidates need hosted verification.

On 2026-12-14, owner-conflict regressions and `just done --fast --since 6f60881f1` passed at
`894af5cc1`. The four permanent non-Git cases (`go test -C tools/tillr ./scenario -run
'^TestPairCheckNonGit$' -count=1`) and `just done --fast --since 6fa0ea6ae` passed at
`3e917197f`. Markdown checks and `just done --fast --since 3e917197f` passed for the replay
proposal at `42190421c`.

The first fuzz baseline at `6f60881f1` passed both seed suites, then ran each target with
`-fuzztime=60s -parallel=1` and `GOMAXPROCS=1`. `FuzzFogOfWar` failed on input
`e7f747dc85c5e4bd`; the graph run stopped after that failure. No unchanged retry erased it.

On 2026-12-14, all five non-Git cases and `just done --fast --since 8540f160d` passed at
`2c16e4e9b`. The graph policy/wiring suites and `just done --fast --since 2c16e4e9b` passed
at `f5ac7b377`. At that revision, `FuzzFogOfWar` passed all 13 seeds and one new run with
`-fuzztime=60s -parallel=1`, `GOMAXPROCS=1`: 53,851 reported executions, 128 new interesting
inputs, no new failure. Counters include coverage gathering and do not count unique histories.

The owner approved the controlled replay design on 2026-12-14. Active work is its grounded
build plan plus review of B4 interruption/restart and B6 input-fuzz candidates. Integrate
fixes serially, push verified changes continuously, and keep verification bound to an
unchanged source revision. Pushing does not authorize rollout or restart.

## Related work retains its own completion criteria

- [Statemap liveness](../design/statemap-liveness.md) and its
  [plan](../design/statemap-liveness-plan.md): strict checks are enabled; runtime lock and
  retry-bound claims still need honest enforcement. A static annotation is not a recovery test.
- [Context evaluation](../design/precomputed-context-and-incremental-digests-plan.md): context
  correctness and measured savings remain separate from reliability test coverage.
- [Remaining state-machine migrations](../design/statemap-remaining-migrations.md): use
  incident traces and simulation results to prioritize migrations, without assuming that
  generated routing alone excludes concurrency failures.
