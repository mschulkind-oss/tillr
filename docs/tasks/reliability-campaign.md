---
title: "Reliability campaign: repair, simulate, fuzz, and prove"
status: accepted
stage: DECIDED
next: "Repair and verify the fixed receipt replay driver before generating schedules. Compare the bounded Quint model with a two-worker Go replay."
tags: [tillr, correctness, testing]
---

# Reliability campaign: repair, simulate, fuzz, and prove

**Revised:** 2026-12-14. This document tracks campaign scope, progress and completion
criteria. The [controlled replay design](../design/drain-deterministic-simulation.md) and
[build plan](../design/drain-deterministic-simulation-plan.md) govern implementation.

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
The [incident matrix](./reliability-incident-evidence.md#proof-matrix) pairs each failure
with its earliest effective safeguard.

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

**The combined tests and guide are integrated.** The
[paired-charter guide](../guide/paired-charter-conformance.md) shows how to check the public
CLI against known inputs without Git. The original five cases cover success, a missing
receipt, identical and conflicting redeliveries, and authorized retry. Retry preserves the
failed attempt and separates attempted costs from the units selected for comparison.

The [publication crash test](../../tools/tillr/scenario/pair_publication_linux_test.go)
(`3fc2000f7`, strengthened in `2a173d3b1`) interrupts the drain after the hook publishes.
Restart reuses the same runs and the cooperative sink keeps one comparison. In contrast,
when the hook publishes only a report and exits with an error, clearing the fault permits
**new** runs. `TestPairCheckPartialPublication` checks that their manifest binds the existing
report to the new evidence. `TestPairCheckInputPolicy` distinguishes valid disagreement
from wrong inputs that happen to produce the expected sum. These are consumer checks, not
Core guarantees of exactly-once publication. Shared replay coverage remains open.

**Done when:** committed, documented tests cover a missing arm, duplicate versus retry,
conflicting records, all attempted synthetic costs, inconclusive versus tooling-fault,
partial publication and restart. A cooperative sink must show one visible comparison,
without requiring one hook invocation. Run these cases through the shared replay approach
where applicable. Keep consumer-specific behavior distinct from Core guarantees.

### B5: Shared deterministic simulation and replay

**Design and build plan decided; fixed driver under repair.** The owner approved the
[controlled boundaries](../design/drain-deterministic-simulation.md#decision-ledger) on
2026-12-14. [Task 1](../design/drain-deterministic-simulation-plan.md#task-1-fixed-git-receipt-replay)
requires replaying both ordinary and resumed Git receipt cases twice. The shared harness
is not complete.

The resumed receipt test (`TestResumeRestartAfterLandingReceipt` in the
[settlement tests](../../tools/tillr-drain/drain/resume_settlement_test.go)) supplies a real
child-process interruption. The non-Git `TestHookCompletionRestartAfterMove` in the
[hook tests](../../tools/tillr-drain/drain/hook_completion_test.go) supplies a second consumer
boundary. Neither is a general generated scheduler.

1. Repair the fixed driver and verify that a fresh run reproduces the recorded choices and
   observations. Reuse real planner, store and settlement logic with scripted workers.
2. Record the source revision, choices, ordered trace and failed assertion for interruptions
   between receipt publication and settlement. Extend the driver to non-Git completion.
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

**Two input targets integrated; schedule fuzzing still depends on B5.**
[`FuzzValidateLanding`](../../tools/tillr-drain/internal/reviewcheck/landing_fuzz_test.go)
(`a5070c03d`) checks landing verdicts and missing-test exemptions using raw inputs up to
16 KiB and structured decisions. [`FuzzUsageDetails`](../../tools/tillr-run/extract/usage_fuzz_test.go)
(`6dc9b36ce`) checks generated single-turn Pi and Claude records, including absent versus
zero token counts. The [recorded runs](#current-verification-and-parallel-work) cover input
handling, not process schedules.

The first sequential baseline passed both seed suites. In 60 seconds,
[`FuzzPlannerRetryMoverTotality`](../../tools/tillr-drain/drain/planner_retry_fuzz_test.go)
passed 68 executions checking retry authority against the named next mover.
[`FuzzFogOfWar`](../../tools/tillr-drain/internal/graphpolicy/fuzz_test.go) checked graph
transitions and waits. It **failed after 716 executions** because its fixture omitted `cut` and
`owner-question` declarations. The retained input failed before and passed after the narrow
fixture repair. A refusal control still rejects an undeclared action. A fresh 60-second run
reported 53,851 executions without a new failure. Neither sequential target controls competing
process completions, crashes or notification delivery.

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

**Active.** The [18-incident matrix](./reliability-incident-evidence.md) records nine
structural exclusions under named assumptions, six recoveries and three detections.
These are provisional classifications, not universal guarantees. A lost claim detected at
reset intent stops the reset. The [lost-claim test](./reliability-incident-evidence.md#lost-claim) protects a different run's
lease after reset, not every change between checks. The run-start lock spans Git; only desk
removal also takes the registry lock. A [concurrent revert](./reliability-incident-evidence.md#concurrent-revert)
requires a still-failing advanced trunk and a gated inverse that passes the attributed checks.
The [old objection controls](./reliability-incident-evidence.md#old-objection) distinguish
three original survivors from later failures in constructed histories.

The initial Quint sample showed duplicate publication after removing a single receipt guard.
The [refined model and direct Git test](#receipt-reuse-after-replacement) distinguish a
second call from a second successful publication. Neither establishes how a replacement
coordinator would finish with both receipt lookups disabled. Comparing the model with a
two-worker Go replay and exploring further schedules remain open.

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

**Blocked.** The local checks below do not establish exact-revision hosted CI, native macOS
verification or deployment. Candidate results do not authorize rollout or restart.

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

On 2026-12-14 (local time), both input targets passed their seed suites and one 60-second
exploration each on Go 1.27.3, Linux/amd64. Each ran against `d7ecb733e` plus its own test
source. The source hashes match the integrated targets above. These were not reruns on the
combined revision.

```sh
GOMAXPROCS=1 go test -C tools/tillr-drain -parallel=1 -run='^$' -fuzz='^FuzzValidateLanding$' -fuzztime=60s ./internal/reviewcheck
GOMAXPROCS=1 go test -C tools/tillr-run ./extract -run='^$' -parallel=1 -fuzz='^FuzzUsageDetails$' -fuzztime=60s
```

| Target | Seeds | Reported executions | New interesting inputs | Result |
| --- | ---: | ---: | ---: | --- |
| `FuzzValidateLanding` | 9 | 246,547 | 28 | Passed |
| `FuzzUsageDetails` | 4 | 89,255 | 40 | Passed |

On 2026-12-14, `GOMAXPROCS=1 go test -C tools/tillr ./scenario -run '^TestPairCheck' -count=1 -v`
passed all five top-level tests together on `6b655253d` with the now-integrated
partial-publication and input-policy changes: `TestPairCheckNonGit`,
`TestPairCheckInputPolicy`, `TestPairCheckPartialPublication`,
`TestPairCheckPublicationCrash` and `TestPairCheckReapEvidence`.
These five tests cover more than the original five fixture cases.

### Receipt reuse after replacement

On 2026-12-15 UTC, the initial Quint 0.35.0 experiment used `quint run` with
`--backend typescript --seed 42 --max-samples 256 --max-steps 6 --invariants once preserved accounted progress`.
The sample covered two workers with disjoint changes, one replacement and two recovery
rounds. The baseline found no violation. Without the receipt guard, the `once` check failed
at step four: A published, the coordinator was replaced, B published, then A published again.
The model treats publication as atomic and omits real Git, overlapping edits and further
faults. Sampling is not exhaustive and does not establish that Go permits this ordering.

On 2026-12-15 UTC, the refined Quint model separated calls to the lander from successful
landing records. It used two workers with disjoint changes and one replacement after A’s
success was recorded. Eight deterministic cases crossed two replacement orders (A first or
B first) with four lookup settings. The orders were inputs, not observed Go schedules.
In the B-first cases, B finished before the replacement handled A, unlike the initial trace.
Each generated model ran with these bounds:

```sh
quint run "$variant.qnt" --main receipt --backend typescript --seed 42 --max-samples 1 --max-steps 16 --invariants oncePublished leases preserved
```

| Receipt lookups disabled | Land calls, A first | Land calls, B first | Successful publications and reuse |
| --- | --- | --- | --- |
| Neither | AB | AB | A and B once each; coordinator reused A’s receipt. |
| Coordinator only | AAB | ABA | A and B once each; lander reused A’s receipt. |
| Lander only | AB | AB | A and B once each; coordinator masked the missing lander lookup. |
| Both | AA | ABA | Only A so far if A went first; A and B if B went first. Both traces stopped at A’s retry. |

Each letter counts one call, including A’s original call. With both lookups disabled, the
retry outcome is **unknown**. Only two separate controls violated `oncePublished`: each
copied A’s success record after completion without calling the lander again.

On 2026-12-15 UTC, a direct real-Git test landed A, landed B on top, then retried A:

```sh
go test -C tools/tillr-land -count=1 -v -run '^TestARetryOfARecordedLandingBeneathAnotherItemsLanding$' .
```

The lander returned A’s original success (exit 0). B remained at the tip with both changes,
two successful records and two landing events. In a separate experiment, disabling only
`storedLanding` reuse while retaining the marker and recording checks changed the answer to
`refused` / `already-on-trunk` (exit 1). The retry added one refusal and its event, not a
third success. Neither B’s tip nor A’s marker moved. These direct calls bypassed the
coordinator and did not exercise crash recovery or replacement scheduling.

## Related work retains its own completion criteria

- [Statemap liveness](../design/statemap-liveness.md) and its
  [plan](../design/statemap-liveness-plan.md): strict checks are enabled; runtime lock and
  retry-bound claims still need honest enforcement. A static annotation is not a recovery test.
- [Context evaluation](../design/precomputed-context-and-incremental-digests-plan.md): context
  correctness and measured savings remain separate from reliability test coverage.
- [Remaining state-machine migrations](../design/statemap-remaining-migrations.md): use
  incident traces and simulation results to prioritize migrations, without assuming that
  generated routing alone excludes concurrency failures.
