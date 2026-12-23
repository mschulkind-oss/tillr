---
title: "Reliability campaign: repair, simulate, fuzz, and prove"
status: accepted
stage: DECIDED
next: "Verify the combined gate under the existing limits, then deliver confirmed consumer repairs individually. Keep restart blocked pending C2."
tags: [tillr, correctness, testing]
---

# Reliability campaign: repair, simulate, fuzz, and prove

**Revised:** 2026-12-15. This document tracks campaign scope, progress and completion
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

## Recently landed Wave 2 repairs

These confirmed repairs are shipped on `main`; the entries remain verification facts even
where wider campaign coverage is still open.

- Proved `test-fix-open` defects now close when the named test passes on newer trunk code:
  `304e168f` hardens the auto-close and `5edd858c` handles parent test disables and retry resets.
- Exit-0 `agy` judge `verdict.json` files are accepted at `225637b6` even when `RESULT: done`
  is omitted, provided the envelope and status are healthy.
- The blocking MCP landing tool (`call-blocks`) landed all 6/6 implementation slices. Slice 1
  added the protocol helpers (`251365af`), Slice 2 added the MCP ending tools (`ab605b0b`),
  Slice 3 kept blocking calls inside the cooperative pause (`e3fdebb9`), Slice 4 settled
  landing calls (`ba95a38e`), Slice 5 added and polished Pi adapter support (`56256cf5`,
  `5abd4804`), and Slice 6 added Claude launcher support and the promptless-resume refusal
  (`3fe7bef3`, `28189d21`). The design update records the completed landing (`7572bbe9`).
- Pi session reuse across slots and `unread_report_restart` recovery landed in `61bf200d` and
  `1b7d6671`; `176e3c18` holds `report-missing` and gate refusals by their recorded step.
- Junk shell and Git plumbing obstacles no longer create defects at `4e943da9`.
- `mcp__tillr__obstacle` is accepted without `HEAD`, and `classify` no-decision alerts are
  classified at `fd717439`.
- Missing preserved refs now reconcile by lifecycle at `f9c21632`. Flapboard response handling
  is hardened at `564c3edb`, and waiting rows distinguish `report-missing` and
  `classify-no-decision` at `e6282cfa`.
- Stated objections skip the gate at `5c4477ef`; `tillr-watch` excludes the two expected
  waiting states from repair-refused alerts at `d93b819c`.
- Doctor validates configured charter definitions at `8b24f90c` and their JSON workflows at
  `722e9dbb`. It warns when rolled binaries are stale (`1953d225`) or the store charter drifts
  from the configured charter (`2620e17c`). The drain rejects broken copied `git-lean`
  charters at `1fcd25b1`.
- The live `git-lean` tooling now reports the active charter in the `tillr-view statusline`
  badge (`77536fff`), `tillr-view status` and its waiting/why-pass follow-ups (`b8ffbdca`),
  the Observatory `GET /api/v1/snapshot` response (`700dda68`), and `tillr-store` reports
  (`2e99b0e7`, `139d31c0`). The 82-rule `tillr-watch` regression suite exercises the charter
  (`41e77ee4`), the item lifecycle test covers its state transitions (`453a5d60`), and the
  trace inspection test confirms that a `git-lean` store inspects cleanly (`121c2caf`).
- Dead-keeper PID liveness and non-fast-forward push classification landed at `242fe28d`;
  synthesized non-fast-forward push detail is preserved at `5d70ef36`.
- `tillr-store compact --telemetry` and `--telemetry-only` landed at `fe881602`; their flags
  are implemented on the compact command.

## A: Prepare

### A1: Calibrate historical incidents

**Complete for the original set:** 18 incidents selected after screening 420 commit subjects.
The [incident matrix](./reliability-incident-evidence.md#proof-matrix) pairs each failure
with its earliest effective safeguard.

The existing set seeds both DST schedules and fuzz inputs. New discoveries extend coverage;
they do not erase the original incident definitions or inflate their proof counts.

### Priority extension: 20 reports awaiting verification

On 2026-12-15 UTC the owner prioritized the first review tier from the Tillr board.
These are reports, not 20 confirmed defects. Keep them separate from the original 18.
The groups below name the failure to try to reproduce, not a shared verdict for the group.

- **Gate and landing:** trunk-proof coverage that disables an entire Go test check, gate
  skips for custom Go-affected checks, stale-candidate new gate checks and rewrite-history
  worktree mismatches - introduce a known failing second case and check which tests actually
  run. Change the gate definition or remove the disposable checkout before recovery. Require
  current proof and preserve the candidate.
- **Capacity and settlement:** workflow restart capacity deadlocks, missing run-link receipt
  conflicts, lanes holding unlanded changes, split-closing running-attempt faults and missing
  preserved-ref refault loops - vary restart, release, closure and missing evidence. Check
  both the affected item and whether unrelated ready work can run.
- **Conflict and retry:** conflict-answer ping-pong without a breaker, malformed amendments,
  post-gate landing loops and repeated request-design fences - repeat unchanged answers or
  refusals, then supply the missing prerequisite or corrected input. Count attempts and
  identify who can act next.
- **Resources and monitoring:** WAL checkpoint starvation with open readers, missed owner
  whale alerts and steady-state drain CPU or disk reads - measure SQLite checkpoint progress
  with and without a held reader, alert delivery with a waiting subscriber, and processor use
  and bytes read over comparable idle intervals.
- **Worker and workflow contracts:** unread-report loops, stalled runs without timeouts,
  parallel groups missing ending capability and Principle-Zero classification write paths -
  exercise unreadable output, silent workers, parallel completion and design promotion. Check
  the documented recovery or alert, completion authority and permitted write paths, not just
  the exit status.

For each report, C1 records the owning layer, tested revision, setup, expected and actual
outcome, and a control that distinguishes failure from success. Use B5 for competing actions
and B6 to vary legal orders and inputs. Use real Git, process, storage or measurement tests
when the driver cannot observe the reported effect. Do not simulate the conclusion.

A reproduced defect needs a failing permanent test before repair and a passing replay
or equivalent check afterward. To rule a report out within a stated scope, show why the
reported path cannot fail there and demonstrate that the check detects a broken safeguard.
Record duplicates against the same evidence without counting another fix. Missing evidence,
a timeout or a surviving mutation stays unresolved. At C2 list unresolved cases and their
restart impact explicitly; a performance target alone is not a correctness prerequisite.

### Roadmap extension

The [roadmap audit](./reliability-roadmap-audit.md) adds cases from the full roadmap without
changing the historical set or ranked sample. Record each distinct trigger in C1. Before C2,
verify a repair or demonstrate why each critical trigger cannot occur in the proposed scope.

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

**Shared replay and four fixed adapters currently in tree; delivery adapter restoration assigned to rc1; fresh exploration remains bounded work.** The owner approved the
[controlled boundaries](../design/drain-deterministic-simulation.md#decision-ledger) on
2026-12-14. At `30145d6f2`, [Task 1](../design/drain-deterministic-simulation-plan.md#task-1-fixed-git-receipt-replay)
is in the tree. The [Task 2](../design/drain-deterministic-simulation-plan.md#task-2-preserve-failures-and-check-bounded-recovery)
archive and bounded recovery checks landed in `58a637f77`. They retain the first difference
between runs even when a repaired implementation continues past it. Tasks 3 through 6 added
fixed hook (`e1decd31`), delivery (`93870586`), collection (`9e6e427b`) and owner (`05134a09`)
schedules. Task 7 (`a85713ed`) added stable schedule selection, resolved-case replay,
saved-case checks and opt-in reduction over those real adapters.

**Current-tree reconciliation (2026-12-23):** Commit `bd2ffa38` (removing the unrelated
`bin/pi-forks` fork-delivery subsystem) accidentally deleted
`tools/tillr-drain/drain/dst_delivery_test.go` and removed the `delivery` and
`claim-other-run-successor` categories (and three seeds) from
`tools/tillr-drain/drain/dst_schedule_fuzz_test.go`; `afad3e48` and `fe5ac9ed` then removed
`TestDSTScheduleSelectionRejectsNoAlternative` and retired `TestDSTScheduleExploresEnabledOrder`
in `tools/tillr-drain/retired-tests.json`. Confirmed at `1956ca82` by
`rg -l 'replayDelivery|TestDSTDelivery|scan-before-wake|wake-before-scan|same-run-successor' tools/tillr-drain`
returning no matches. [Task rc1](./reliability-campaign-plan.md#task-rc1-re-prove-the-combined-reliability-harness-and-fixed-schedules)
restores `dst_delivery_test.go`, its schedule-selector wiring and selection tests, and clears
the mistaken retirement entry before re-proving all five fixed adapters.

On 2026-12-15 UTC, focused tests at `d6f6aca03` passed. To select the two receipt tests:

```sh
go test -C tools/tillr-drain ./drain -count=1 -v -run '^(TestResumeRestartAfterLandingReceipt|TestDefaultReceiptRecovery)$'
```

The [fixed driver](../../tools/tillr-drain/drain/dst_receipt_test.go) compared two fresh
executions each for ordinary (11 turns) and resumed (14 turns) work. Both removed the
workflow and used a fixture gate. A child published a real Git landing and exited before
settlement. The replacement settled once without another lander call. Seven changes to
copied observations per case triggered the expected safety failures, including a spurious
replacement call and a duplicate row. These controls did not disable production defenses.
The separate [default workflow test](../../tools/tillr-drain/drain/default_receipt_recovery_test.go)
kept the implicit single-worker workflow. The focused log left revision and Git version
fields blank; the source comes from the enclosing verification run, not a replay archive.

On 2026-12-15 UTC, `go -C tools/tillr-drain test ./internal/dst -count=1`,
`go -C tools/tillr-drain test ./drain -run 'TestDST' -count=1 -parallel=1`, the architecture
check and the pack mirror check all passed. The retained nine schedule seeds reached both receipt
modes, collection orders, owner hold paths, both scan/wake orders and the different-run
successor-claim form without a confirmed failure. This is fixed-seed coverage, not a fresh bounded search.
`just done --fast --since eaa5a06d09d6` could not judge that revision (exit 4), with
failed checks and build and vet errors. These are not results for `30145d6f2` or hosted CI.

1. Keep the fixed receipt, hook, delivery, collection and owner traces reproducible through
the shared driver. Safety is checked at every turn and recovery after withheld faults stop.
2. Keep schedule bytes separate from resolved actions. Saved cases replay their exact actions;
generator changes can affect only fresh selection, never a reviewed counterexample.
3. Preserve original failing inputs and cases before optional ddmin-style reduction. Each
retained reduction must reproduce the same failing boundary twice from clean fixtures.
4. Keep fresh exploration outside normal gates. Declare and archive its revision, corpus,
limits, environment, execution count, boundaries and exclusions before reporting it.
5. The represented schedules retain real SQLite, Git, process and filesystem behavior. They
still do not virtualize unobserved relay timing, arbitrary process scheduling or every
production startup history.

**Done when:** the named cases replay reproducibly, use production logic, distinguish valid
waits from stranded work, and fail with the relevant defense removed. Git-specific adapters
must not become a hidden dependency of Core-only tests.

### B6: Input and schedule fuzzing

**Two input targets and schedule selection integrated; fresh schedule exploration is bounded work.**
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

1. Keep external input targets separate from legal internal schedule selection. Malformed
bytes are not converted into fabricated store histories.
2. Feed bounded choices into B5's real adapters for duplicate, delayed and stale evidence,
restarts, competing ownership, cleanup and owner review. The retained seeds enter normal Go
checks; fresh exploration remains opt-in.
3. Save the original Go input and resolved case before reduction. Recompute round membership,
reject changed failure identities and replay retained reductions twice.
4. Promote only confirmed defects to `drain/testdata/dst` and retain their reviewed Go inputs.
No placeholder corpus files are required while the bounded searches remain clean.
5. Record fresh exploration's exact limits and outcomes separately. A clean bounded run proves
only that search, not recovery for every possible interleaving.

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
coordinator would finish with both receipt lookups disabled. The [two-worker comparison](#two-worker-comparison)
matched selected observations in one order. Parallel replay and further schedules remain open.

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

**Blocked.** The document-sync wake repair passed focused local checks. Critical
roadmap cases remain open even after the integrated fast gate passed locally. Local checks do not establish exact-revision hosted CI,
native macOS verification or deployment. Candidate results do not authorize rollout or restart.

**Entry criteria:** remaining confirmed blockers repaired; B4/B5/B6 and C1 completion evidence
reviewed; applicable local gates and exact-revision hosted CI green; preserved live work and
holds reconciled without discarding them. Establish a predeclared bounded fuzz exploration
result and a replayable corpus before restart. A longer campaign may continue afterward.

Roll and verify the installed revision only after those conditions and the existing owner
restart boundary are satisfied. The proposed start at two ordinary lanes and one
express lane requires explicit owner approval to depart from the [operating rulings](../reference/operating-rulings.md). Consider five plus two only after measured readiness. An empty queue does not
by itself demonstrate successful completion.

## Delivery order after the pause

**2026-12-15 · Manual campaign paused.** The [original incidents](reliability-incident-evidence.md),
[priority reports](#priority-extension-20-reports-awaiting-verification) and
[roadmap risk groups](reliability-roadmap-audit.md) are separate evidence sets. A candidate
below is a proposed change tested or inspected outside main, not a delivered fix. For each
repair, retain the failing case, verify the control cases on the combined tree, check the
packaged copy, publish the revision and request consumer confirmation separately.

### First: make verification reliable

At `5cc70b70c`, `just done --fast --since eaa5a06d0` failed in `go-affected` and
`go-test-gate` after 924 seconds. The group reached 256 tasks, including threads, with 602
refused task creations and no out-of-memory events. On the previous run, limiting only the
outer scheduler also exhausted the group. Neither run is a speed baseline. The isolated
`TestDoctorReviewRefusesInvalidScope` passed; retain stderr on a future failure because the
original assertion did not report it.

`ce99c242b` admits one heavy Go check per plan while lighter checks can overlap. It caps
shard workers independently of the number of shards and preserves inherited Go flags and
CPU limits. Before commit, `go test -C tools/tillr-gate -count=1 -v ./shards` passed 124
top-level tests. That does not establish the combined peak or bound separate gate processes.

On 2026-12-15, `just done --fast --since eaa5a06d0` passed at `f051abc1e` in 736 seconds.
All 28 checks reported success. The group recorded no task-limit or out-of-memory events
and was empty at return. This result covers one local plan, not concurrent consumer gates
or idle drain costs.

- Keep the combined gate within 8 GiB of RAM and 256 tasks with `GOMAXPROCS=2` and `GOFLAGS=-p=1`.
  Check coverage, failures, queue wait, elapsed and CPU time, memory plus swap, task-limit
  events and cleanup. Keep the first unsafe observation even if the group later empties.
  Compare limits of two, four and eight on representative work before claiming a speedup;
  the scheduler benchmark used synthetic commands.
- Check remaining build and vet discovery pools, including fallback paths and tests that
  require two or four simultaneous workers. Keep a one-CPU control. Diagnose any remaining
  sandbox read errors with narrow input declarations, not broad access. Make file-size
  checks distinguish failed Git reads from a valid empty result.
- Check hosted Linux history rewriting, roll and restart tests, plus native macOS shell
  tracing, against the exact pushed revision. A local pass does not clear hosted failures.

### Next: deliver consumer repairs

| Order | Evidence at the pause | Remaining verification |
| --- | --- | --- |
| Dispatch scope and final publication | Four scope tests passed on current drain sources. The landing candidate rejected stale or unreachable receipts and recovered from a busy store after publication. | Integrate separately. Verify new backend identity, preserved pauses, rewritten history, early publications and a changed base and head together. |
| Verifier and runner ownership | Six verifier tests passed, including cancellation and release. The wrapper first saw a populated group, then observed it empty about 2 ms later. The staged-runner fixture has only static review. | Verify release through verdict consumption and collection against the resolved item. Distinguish a live staged owner from an abandoned lease before reaping. |
| Split settlement and reader custody | Ten split comparison groups passed. The reader scheduler retained a refusal beside a paused peer; direct tests omitted pass timing and failed during completion. | Compare full and scoped reads with the authoritative history. Run corrected timing controls for lost logs and missing worktrees. Preserve the reason for leaving work unsettled. |
| Quota and review identity | Structured quota routing and hard-error precedence passed focused tests. Retry accounting and later recovery are open. | Check closed windows through the planner, reset and one landing, keeping actual spend. Bind the brief, checkout, fresh objections, resumed verdict and retry instructions to the right candidate and designer. |
| Cleanup, notifications and wakeups | Duplicate relay launches reproduced during cold startup. A startup lock and separate trunk and disk-space wake candidates passed focused checks. | Verify launcher exit and cleanup without signaling workers. Check missed notifications separately from fallback scans, alert escalation, reader capabilities and database checkpoint progress. |
| Proof and retry boundaries | Custom Go checks now honor declared reads. A quarantine candidate rejects unresolved suite selectors. | Require complete named failures before quarantine. Check stale bases, partial writer promotion, old criterion verdicts on changed inputs, unanswered conflicts and repeated retries against the repair order. |

Finish the non-Git conformance review, replay tasks 3–7 and schedule fuzzing before C1
sign-off. Investigate the record-envelope fuzz counter plateau before counting that candidate
as complete. Keep broader Quint models, context-cache evaluation and per-seat provider
comparisons separate. Provider rate limits and missing compaction timing are not evidence of
model quality or a proven cause of stalls. The [restart criteria](#c2-controlled-rollout-and-attended-restart)
still apply.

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

### Two-worker comparison

On 2026-12-15 UTC, a temporary three-file Go test overlay at `d6f6aca03` compared the
ordinary 11-turn replay with the saved A-first Quint trace with both lookups enabled.
This was not a new Quint search or a committed two-worker test. The overlay used two
real worker processes with the workflow removed. It ran on
Linux/amd64 with Go 1.27.3 and Git 2.56.0:

```sh
GOMAXPROCS=1 go test -C tools/tillr-drain -overlay="$TRACE_DIR/overlay.json" -count=1 -parallel=1 -v -run '^TestResumeRestartAfterLandingReceipt$/^ordinary$' ./drain
```

Parallel settlement first diverged at turn 2: the two executions released lanes in opposite
orders. Serial settlement without recording the pass then failed with `sql: no rows in result set`.
Recording each pass with `observePass` before consuming its completion and running fixture
gates serially gave two matching executions. This narrower schedule avoids the divergence.

- **Per item:** A and B made disjoint changes from one base. The child published A and
  exited normally before its verdict. After reaping, the replacement settled and released
  A before claiming B. It called `Land` only for B. A’s receipt survived, B’s parent was
  A’s squash and both changes remained. Each item had one successful publication, one
  verdict and one examination.
- **Aggregate only:** each execution queued and consumed two gate completions and two
  landing completions. Both worker records repeat the same `Landed=2` total. The counts
  do not identify which run supplied each consumed completion.
- **Independent offline check:** `python3 -B check.py` compared Go turns 4–9 with
  model states 0, 4, 5, 6, 7 and 14. For each saved execution it rejected two altered
  copies: one reduced turn 10’s consumed count to one; the other added a second B
  publication event. Neither control changed Go behavior.

The match covers selected event order, calls, records and verdicts, not every transition.
The check did not observe the internal scan, busy map, receipt lookup, returned settlement
tip or a snapshot just after A finished. Completion consumption at turn 10 lies outside
the model. This does not prove scheduler reachability or recovery in other orders.

## Related work retains its own completion criteria

- [Statemap liveness](../design/statemap-liveness.md) and its
  [plan](../design/statemap-liveness-plan.md): strict checks are enabled; runtime lock and
  retry-bound claims still need honest enforcement. A static annotation is not a recovery test.
- [Context evaluation](../design/precomputed-context-and-incremental-digests-plan.md): context
  correctness and measured savings remain separate from reliability test coverage.
- [Remaining state-machine migrations](../design/statemap-remaining-migrations.md): use
  incident traces and simulation results to prioritize migrations, without assuming that
  generated routing alone excludes concurrency failures.
