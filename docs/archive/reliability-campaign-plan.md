---
title: "Reliability campaign: implementation and proof plan"
status: deprecated
stage: SUPERSEDED
planning-actions: none
depends-on:
  - reliability-campaign.md
tags: [tillr, reliability, testing]
---

# Reliability campaign: implementation and proof plan

This is a historical record. The [active recovery plan](../tasks/recovery-plan.md) tracks remaining work.

**Companion to:** [Reliability campaign: repair, simulate, fuzz, and prove](./reliability-campaign.md).
**Tree surveyed at:** `29e5addd2cfc68ba05a19c0ad9bad2ad4389e3b6`, rechecked at
`3dcb4c0e459b94d0822ebb9b7b89a59430f1984e` (2026-12-22) and
`1956ca827d4926f795d8517e7b413c41db59412f` (2026-12-23).

This plan covers work left open by the campaign. It does not repeat the repairs and fixed
replay infrastructure that the campaign already records as landed. It also treats mechanisms
now marked built in the current design and roadmap as verification targets, not unfinished
implementation: in particular, quota/scope controls and their finite 45-minute default worker
timeout require focused regressions rather than a second repair. A task may produce a
repair, a permanent regression, a proof artifact, or an explicit unresolved finding; it must
not turn missing evidence into a pass. Ship a confirmed consumer blocker independently when
its focused repair and verification are complete, rather than waiting for the whole campaign.

## Execution contract

- A reproduced defect is repaired only after a permanent failing reproduction and a matching
  negative control exist. Keep the first failure if a later run makes progress.
- Record the source revision, environment, seeds or schedules, fault boundaries, exact limits,
  commands, results and date for every bounded run. A timeout, harness failure and product
  failure are different outcomes, and none is green evidence.
- Separate Core guarantees from Git-landing consumer behavior and from exact-once behavior
  at an external sink. Use real SQLite, Git, process and filesystem effects where the
  observation cannot establish the reported property.
- Keep fresh schedule exploration outside normal gates. Retained cases replay exact resolved
  actions; generation changes must never change a saved counterexample.
- Use focused, named tests during task work. Leave whole-module and whole-gate regression
  runs to the landing gate unless an exact focused package command is named below.
- Every evidence document change must follow the [document evidence rules](../reference/document-evidence-rules.md).
  Keep restart blocked if a P0 trigger has no repair, exclusion proof or explicit owner hold.

## Tasks

### Task rc1: Re-prove the combined reliability harness and fixed schedules

Audit the landed shared replay implementation and the fixed receipt, hook, delivery,
collection and owner adapters against the campaign's production-boundary contract. Replay
the retained cases in `internal/dst` and the focused drain adapters, and record any missing
observation, uncontrolled divergence, stale fixture or abandoned reachability assumption.
Do not add a new driver or duplicate harness: repair the smallest shared seam or a specific
adapter where a retained case fails.

**Designer ruling (2026-12-23, answering `conflict-run-item-tasks-reliability-campaign-rc1-a4-n1`
and `conflict-run-item-tasks-reliability-campaign-rc1-a6-n1`; subject to owner overturn):**
[Task 4](../design/drain-deterministic-simulation-plan.md#task-4-control-delivery-clock-and-competing-examiners)
(`tools/tillr-drain/drain/dst_delivery_test.go`, covering store-event wake/scan delivery,
fallback timer fan-out, duplicate/stale `run.ResumeKind` history folding, and competing-examiner
ownership) was landed in `93870586` under the owner-approved
[`OQ-DST1`](../design/drain-deterministic-simulation.md#OQ-DST1) boundaries and wired
into `tools/tillr-drain/drain/dst_schedule_fuzz_test.go` in `a85713ed`. It had no dependency on
the `bin/pi-forks` fork-delivery subsystem, but `bd2ffa38` accidentally deleted
`tools/tillr-drain/drain/dst_delivery_test.go` and stripped the `delivery` and
`claim-other-run-successor` categories (and their three seeds) from `dst_schedule_fuzz_test.go`;
`afad3e48` and `fe5ac9ed` then removed `TestDSTScheduleSelectionRejectsNoAlternative` and retired
`TestDSTScheduleExploresEnabledOrder` in `tools/tillr-drain/retired-tests.json`. Restoring that
previously landed adapter and its schedule-selector wiring is in scope for `rc1` and does not
violate the no-new-driver boundary:

1. Restore `tools/tillr-drain/drain/dst_delivery_test.go` from
   `git show a85713ed:tools/tillr-drain/drain/dst_delivery_test.go` per
   [Task 4](../design/drain-deterministic-simulation-plan.md#task-4-control-delivery-clock-and-competing-examiners),
   reusing `fixtureWriteError` from `tools/tillr-drain/drain/git_helpers_test.go` rather than
   redeclaring it, and reconciling any current-tree behavioral drift (such as `dst.ReplayAgainst`
   checking `ctx.Err()` after `Start`) while preserving all seven fixed cases (`scan-before-wake`,
   `wake-before-scan`, `fallback`, `duplicate-resume`, `stale-resume`, `same-run-successor`,
   `other-run-successor`), their safety checks, and negative controls.
2. Restore the `delivery` (category 4) and `claim-other-run-successor` (category 5) categories,
   the three removed seeds (`{4, 0, 1}`, `{4, 1, 0, 1}`, `{5, 1, 0}`), runtime/manifest/reducer
   dispatch, `TestDSTScheduleExploresEnabledOrder`, and
   `TestDSTScheduleSelectionRejectsNoAlternative` in
   `tools/tillr-drain/drain/dst_schedule_fuzz_test.go`, and remove the mistaken
   `TestDSTScheduleExploresEnabledOrder` entry from `tools/tillr-drain/retired-tests.json`.
3. Run `just pack-sync tillr-drain` so the mirrored files under
   `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` stay synchronized.

- **After:** none
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-drain/drain/dst_delivery_test.go` and its `dst_schedule_fuzz_test.go`
    categories, seeds and selection tests are restored (with the mistaken
    `TestDSTScheduleExploresEnabledOrder` entry removed from
    `tools/tillr-drain/retired-tests.json`); all fixed receipt, hook, delivery, collection and
    owner cases replay from clean fixtures, and each adapter checks safety immediately and its
    bounded recovery outcome.
  - **c2:** Every retained case in the tracked replay record
    (`docs/reference/reliability-rc1-replay-record.md`, not an ephemeral scratch file) names its
    own source revision, fixture version, complete exact resolved action sequence (no truncated
    ellipses or ambiguous multi-case groupings), real dependencies and observed exclusions;
    skipped env-gated replay loaders (`TILLR_DST_CASE` / `TILLR_DST_REDUCE_CASE`), zero-match
    `TestDSTSavedCases` globs, helpers, timeouts and malformed archives are not counted as
    product passes.
  - **c3:** The relevant shared-driver (`internal/dst`), fixed adapter
    (`TestResumeRestartAfterLandingReceipt`, `TestHookCompletionRestartAfterMove`,
    `TestHookCompletionReplayControls`, `TestDST*`, `FuzzDSTSchedule` seeds), architecture
    (`TestArchitecture`), sibling-build (`TestSiblingBuildInputsCoverEveryChildProgram`) and
    pack-mirror (`pack-sync-check`) focused checks pass, and any confirmed defect is a separate
    retained regression before repair.

### Task rc2: Run bounded fresh schedule exploration

Use the integrated B5 schedule selector and B6 schedule target to explore legal competing
orders after the fixed cases are green. Predeclare the revision, seed corpus, action bounds,
fault boundaries, execution count and assertion set. Save each confirmed failure at its
smallest replayable resolved schedule and replay it twice from clean fixtures before
promoting it. Feed confirmed cases back to the responsible consumer-repair tasks.

- **After:** rc1
- **Seat:** `test-write`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Fresh exploration varies duplicate, delayed and stale evidence, restart, competing
    ownership, collection and owner-review orders through the real adapters, without turning
    malformed bytes into store histories.
  - **c2:** Original Go inputs and original resolved actions are retained before reduction; changed
    failure identity rejects a reduction, and each retained reduction reproduces the same
    failing boundary twice.
  - **c3:** The repository records exact limits and outcomes. A clean bounded run is reported only as
    bounded evidence, and a confirmed product failure blocks this task until permanently
    reproduced and repaired or explicitly recorded as a campaign blocker.

### Task rp1: Verify the five critical consumer reports

For R1 through R5 in the [roadmap repair order](./reliability-roadmap-audit.md#p0-five-critical-consumer-reports),
first challenge the named trigger and distinguish it from its controls. Use real disposable
files, Git, SQLite, workers and stores where the replay driver cannot observe the reported
effect. File one focused repair task for each confirmed failure; unchanged duplicate triggers
share evidence rather than inventing another defect count.

- **After:** rc1
- **Seat:** `tricky`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** R1 proves live producer inputs survive the tested collection boundaries, including normal
    reuse, later cleanup and missing-file handling; R2 proves valid unread input is consumed
    once without bypassing a genuine owner hold and names a correction accepted for invalid
    input. A conflict-answer n2 must still receive, audit and execute the n1 amendment or split
    after n1 scratch collection, retaining the originating design run rather than substituting
    the checker run. Its resumed review continuation must publish the verdict under n2's current
    run identity, while stale or read-only continuation output remains a refusal rather than a
    successful completion.
  - **c2:** R3 distinguishes quota evidence from malformed or successful responses while preserving
    the candidate and capacity; R4 proves only matching final publication proof closes work
    through busy-store and restart boundaries, including no-duplicate-publication controls.
  - **c3:** R5 distinguishes dead, live, reused-PID and reassigned-lane ownership and proves an
    unrelated ready peer can progress without collecting uncertain or live work. The current
    stale-base recovery is challenged in both branches: a clean no-candidate lane recovers onto
    trunk and releases one eligible pre-fix `settle-failed` hold without clearing a repeated hold
    or moving earlier pins; dirty, diverged or operation-in-progress lanes remain preserved and
    held for an authorized recovery action rather than being reset.
  - **c4:** Each case records setup, ordered actions, expected and actual result, revision, control,
    owning layer and disposition. Every reproduced failure has a red permanent regression
    before its repair and a passing replay afterward.

### Task rp2: Challenge cross-cutting P0 restart risks

Challenge R6 through R10 from the [P0 risk table](./reliability-roadmap-audit.md#p0-risks-outside-the-critical-rows),
including scope admission, proof identity, parallel landing, retry termination and runaway
resources. Run independent cases in parallel but keep each trigger's evidence and disposition
separate.

- **After:** rc1
- **Seat:** `tricky`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** R6 verifies the shipped quota/scope controls admit only permitted work and spend through
    restart and explicit unpause, including the finite worker timeout's later 45-minute default
    and startup during a live backend quota window. A closed primary must not be admitted until
    its window clears, and configured fallback capacity must remain usable. Missing or surviving
    defenses are new regressions, not a plan to rebuild the controls. R7 binds the
    actual named failure to the current base, tree, checkout and inputs rather than a log
    string; R8 checks both writer-completion orders, missing sibling refs and no early or
    partial release.
  - **c2:** R9 proves unchanged attempts are bounded only after comparing exact and changed
    prerequisites, including normalized ephemeral-tooling refusals with transient command and
    evidence text removed; a distinct normalized evidence key must not trip the repeat ladder.
    R10 measures actual processes, resource pressure and eventual exit or hold rather than
    configuration alone.
  - **c3:** Every P0 trigger is repaired and verified, excluded in the proposed scope with a
    mutation-sensitive control, or left explicit as a C2 restart blocker. Unrelated cases do
    not share a pass merely because they are in the same risk group.

### Task rp3: Complete P1 recovery, evidence and visibility cases

Execute H1 through H8 in the [P1 audit](./reliability-roadmap-audit.md#p1-recovery-evidence-and-visibility),
prioritizing reproduced work loss, false success and retry loops. Apply the separate
non-Git charter controls in H3 without imposing Git landing requirements on Core. Promote
new confirmed defects to small consumer repair tasks; retain residual P1 risks with recovery
paths instead of describing them as verification failures after the fact.

- **After:** rp1, rp2
- **Seat:** `mechanic`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Intake, retry, settlement, evidence, runtime, storage, routing and operator-action cases
    contain a distinguishing control and a tested actual state transition, not only a command
    exit or predicate result.
  - **c2:** External-charter cases cover missing or stale judgments, partial publication, changed
    evidence, read-only refusal and non-Git recovery while keeping consumer publication
    semantics separate from Core guarantees.
  - **c3:** Each confirmed defect has a permanent reproduction and repair evidence; unresolved P1
    cases identify the owning layer, residual impact, safe next action and recovery path.

### Task rp4: Complete diagnostics, N1 and boundary controls

Challenge the N1 elapsed-time, usage, alarm, wakeup, terminal-display and progress cases in
the [P2 audit](./reliability-roadmap-audit.md#p2-diagnostics-and-boundaries). Run the listed
real terminal, pipe, proof-phase and operator-notification controls, and verify that a
diagnostic change never settles or silences a still-current failure.

- **After:** rp3
- **Seat:** `test-write`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** CPU and elapsed time, absent and unknown usage, normal and repeated review/completion,
    heavy-proof phases, replacement rolling, stale wakes and interactive stalls each have a
    comparison that distinguishes success from a misleading signal. Buffered-envelope runs
    are checked as silent-but-live work: ordinary byte-stream silence must not kill them,
    while their finite wall timeout and any explicit adapter idle heartbeat still do.
  - **c2:** A genuine new actionable alert still reaches its intended owner, and no diagnostic repair
    removes its underlying failure or recovery path.
  - **c3:** Confirmed defects have focused regressions; non-defect observations retain their scope and
    limits as bounded evidence.

### Task rf1: Re-run and retain input-fuzz evidence

Re-establish seed behavior, then run bounded input fuzzing separately from schedule selection
for landing validation, usage extraction, graph/retry authority and any new external-input
parser implicated by the campaign. Use a predeclared time or execution budget and retain the
original Go input plus the smallest same-failure reduction.

- **After:** rc1
- **Seat:** `test-write`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Each target's seed corpus, environment, limits and result are recorded independently;
    schedule-generation targets are not reported as parser-fuzz evidence.
  - **c2:** Any failure is replayed twice from clean fixtures before reduction and has an intended
    negative/positive control; retained cases enter the normal Go checks.
  - **c3:** A clean run reports only the bounded input space explored, and no placeholder corpus is
    added when no confirmed failure exists.

### Task rm1: Finish historical incident replay and mutation audit

Complete the [18-incident proof matrix](./reliability-incident-evidence.md#proof-matrix) audit:
run each applicable case through B5, challenge combinations through B6, and retain the
intended defense mutations. Update the classification only when the control reaches the
historical boundary and demonstrates the stated invariant, enforcement and assumptions.

- **After:** rc1, rf1
- **Seat:** `verify`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** All 18 incidents retain an invariant, enforcement, assumptions, regression and bounded
    classification; structural exclusions, recoveries and detections are not overstated as
    unrestricted production guarantees.
  - **c2:** Selected mutations fail for the intended assertion or safety boundary. A surviving
    mutation, missing observation or unsupported historical schedule remains unresolved and
    visible instead of being counted as proof.
  - **c3:** Replayed evidence names the exact focused commands, source revisions, results and dates;
    superseded duplicates link to the same trigger evidence without increasing the proof
    count.

### Task rm2: Map Quint recovery to a production replay

Refine one bounded concurrent-receipt model only enough to map its actions, state and
counterexample to the shared Go replay. Compare the same action order against recorded
store events and real Git effects, and label every model behavior without a production
observation as outside the proof. Keep broader protocol exploration and richer models in a
separate design item.

- **After:** rc1
- **Seat:** `design`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The model states its participants, actions, invariants, bounds and omitted production
    behavior, and contains a control that violates a named guard.
  - **c2:** One counterexample maps unambiguously to a retained shared replay and the production
    observations agree or the mismatch is reported as unknown with the missing field named.
  - **c3:** The resulting evidence supports no claim beyond the explored actions and mapping; the
    design document is updated only after the focused model-to-Go check passes.

### Task rv1: Verify repair delivery and the combined resource envelope

For each confirmed consumer repair, independently verify the combined candidate's failing
case, positive controls and packaged copy before publication and request consumer
confirmation separately. Then run the combined gate/resource campaign at the declared
`GOMAXPROCS=2`, `GOFLAGS=-p=1`, 8 GiB and 256-task envelope, checking coverage, elapsed and
CPU time, memory plus swap, task-limit events, queue wait and cleanup.

- **After:** rp1, rp2, rp3, rp4, rm1
- **Seat:** `verify`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every delivered repair names its candidate, permanent red test, repaired replay, negative
    controls, mirrored/package state and consumer confirmation status; no candidate is
    described as delivered solely because it is committed locally.
  - **c2:** The combined verification records the first unsafe observation even if limits recover,
    distinguishes a Git-read failure from a valid empty result, and compares the predeclared
    two-, four- and eight-worker probes without treating their synthetic benchmark as a speed
    proof.
  - **c3:** Any affected-test slowness profile retained for diagnosis preserves truthful per-test,
    build/compile and candidate-range evidence through the gate and repair-lane handoff; it
    does not change test selection, correctness checks, CPU budgets or shared caches. This
    measurement is bounded by the [affected-test evidence plan](../design/affected-test-cpu-profile-evidence-plan.md)
    and is not a substitute for the resource-envelope checks above.
  - **c4:** Applicable local gates pass on the exact candidate. Native macOS tracing and exact-revision
    hosted Linux history-rewrite, roll and restart checks remain explicit prerequisites rather
    than inferred from local Linux.

### Task rc3: Complete the C1 proof audit and hold or clear C2

Assemble the [C1 completion evidence](./reliability-campaign.md#c1-historical-replay-adversarial-exploration-and-proof-audit)
without collapsing the original 18 incidents, the 20 reports and roadmap triggers into one
count. Review B4, B5, B6, historical mutations, model mapping, consumer repairs and residual
risks. Update the campaign with commands, revisions, results, dates and unresolved restart
impact, then either authorize the C2 entry review or leave C2 blocked with named facts.

- **After:** rv1, rf1, rm2
- **Seat:** `verify`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every original incident and priority/roadmap trigger has a disposition, evidence or an
    explicit unresolved state; confirmed campaign defects are repaired and verified or named
    as restart blockers.
  - **c2:** B4's cooperative publication behavior, B5's replay reachability and B6's bounded input
    and schedule observations are reviewed separately, including surviving mutations and
    missing observations.
  - **c3:** The campaign's C1 and C2 status accurately reflects exact-revision local, hosted and native
    verification; no rollout, roll or restart is performed by this task itself.

### Task rr1: Controlled rollout and attended restart

Only after rc3 clears C2, reconcile preserved work and holds, verify the installed revision,
and carry out the existing attended restart boundary. Start at the owner-approved capacity;
the plan does not itself grant a new ordinary-lane, express-lane or ramp setting.

- **After:** rc3
- **Seat:** `mechanic`
- **Waits on questions:** none
- **Conditions:** c2-owner-restart-approval — C2 explicit owner approval and the live owner restart boundary must be satisfied before rollout and restart
- **Criteria:**
  - **c1:** Remaining P0 blockers are absent, C1 evidence is reviewed, applicable exact-revision local
    and hosted checks are green, the fresh bounded corpus is replayable, and live work, holds
    and pins are reconciled without discarding them.
  - **c2:** The rolled and installed revisions are independently identified and verified. Startup,
    preserved-work admission, lane capacity and unrelated-ready-work progress are observed
    against explicit rollback and hold criteria.
  - **c3:** Restart completion is reported only after the predeclared post-start checks; an empty queue
    alone is not evidence of campaign completion.
