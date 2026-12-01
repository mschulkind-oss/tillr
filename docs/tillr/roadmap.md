---
title: "Roadmap — tillr"
status: accepted
tags: [roadmap, tillr, drain, gate, observatory]
summary: "The unfinished work on tillr, in the order it should be done and why: a clone that builds and tests, a core that carries only its own code, a gate that names what failed, and the designs behind them."
---

# Roadmap — tillr

**Reconciled:** 2026-11-30, against the tree and `uvx vantage-check index --roadmap docs/tillr/roadmap.md`.

This page holds unfinished work and its order. Each linked design owns its own state, next step
and questions; work with no design has its only home here, with its outcome, reason and
dependencies written under the entry. What is built is described by the references under
[`docs/reference/`](../reference/) and by each module's README, and what changed is in Git history.

Three words recur. A **seat** is a role in an item's workflow (design, build, review), which the
backend policy maps to a model. The **drain** is the loop that plans, runs, gates and lands queued
items ([`tools/tillr-drain`](../../tools/tillr-drain/)). The **gate** is the set of checks a change
passes before and after it lands ([`tools/tillr-gate`](../../tools/tillr-gate/)).

## Ordering basis

The first rule that separates two entries decides. Document order is priority order.

1. **A decision only the owner can make comes before the work it blocks**, because nobody else can
   make it. The decisions are collected under
   [Open decisions that block entries](#open-decisions-that-block-entries).
2. **A defect that stops the running loop, or leaves the trunk red, outranks any build.**
3. **A substrate outranks what sits on it.** A clone that cannot build or test is the lowest
   substrate there is, so that work is first.
4. **Ties break toward the smaller change.**

## Open decisions that block entries

Each question is stated, with its options, in the document that owns it. This list says only
which entry waits. A question that blocks nothing yet is reached through its design's link below.

| Decision | Owner of the question | Blocks |
| :--- | :--- | :--- |
| Whether candidates keep landing while a heavy check is red on the trunk | [`OQ-TRM1`](../design/trunk-repair-on-moving-trunk.md#OQ-TRM1) | Task `s3` of entry 12; tasks `s1` and `s2` do not wait |
| Whether a closed blocker releases the items it blocks | [`OQ-IP5`](../design/tillr-idea-pipeline.md#OQ-IP5) | Closing-blocker release on `blocked_by` items in entry 48 |
| Whether an operator may edit the saved words of a set of open items in one command | [`OQ-RA2`](../design/tillr-request-amendment.md#OQ-RA2) | Multi-item operator request-word edits in entry 43; slices 1 to 8 do not wait |
| Automatic red-trunk rescue entry, default express intake during a rescue, and post-filing lane-class edits, plus releasing queue rescue from the [Icebox](#icebox) (itself the owner's step) | [`OQ-QR1`](../design/tillr-queue-rescue.md#OQ-QR1), [`OQ-QR2`](../design/tillr-queue-rescue.md#OQ-QR2) and [`OQ-QR3`](../design/tillr-queue-rescue.md#OQ-QR3) | Releasing queue rescue from the [Icebox](#icebox) is itself the owner's step; once placed, four slices wait on no question and the remaining slices wait on [`OQ-QR1`](../design/tillr-queue-rescue.md#OQ-QR1), [`OQ-QR2`](../design/tillr-queue-rescue.md#OQ-QR2) and [`OQ-QR3`](../design/tillr-queue-rescue.md#OQ-QR3) |
| Whether a program may repair its own stuck state, what tillr does with no ordered work left, and which seat takes the operator's judgments | [`OQ-OD1`](../design/operator-decisions-inside-tillr.md#OQ-OD1), [`OQ-OD2`](../design/operator-decisions-inside-tillr.md#OQ-OD2) and [`OQ-OD3`](../design/operator-decisions-inside-tillr.md#OQ-OD3) | Three slices of entry 30 |
| What a repository may declare: landing steps, item kinds, or both, and in which file | [`OQ-RL1`](../design/tillr-repository-landing-steps-and-item-kinds.md#OQ-RL1) | Entries 3, 4 and 48 |
| The five build slices for bringing the fast gate back under its forty-second median (in the [Icebox](#icebox) although the design says it needs no ruling; the only step is the owner releasing them) | [Five build slices](../design/fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget) | Tasks `fgs1` to `fgs5` in the [Icebox](#icebox); the only step is the owner releasing them |
| How a fresh clone gets its first proved commit: the build accepts an unproved commit when no proved one exists, the first full-suite pass creates the ref, or the ref is published with the repository | Unfiled; no design owns it yet, and [the build-commit reference](../reference/tillr-build-commit.md) describes the ref it concerns | Entry 1 |
| How the landing judge weighs a recorded bypass | [`OQ-LS5`](../design/tillr-lane-shims.md#OQ-LS5) | The last slice of entry 22 |
| Whether a run inside a lane may record evidence the gate trusts | [`OQ-ER1`](../design/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) | Entry 23 |
| How a closed backend is probed, and where a failed probe is routed | [`OQ-BP1`](../design/tillr-closed-backend-probe.md#OQ-BP1) to [`OQ-BP3`](../design/tillr-closed-backend-probe.md#OQ-BP3) | Entry 29 |
| Who may drop an ended-item save absent from trunk, what happens when untracked files exceed the save bound, and whether idle ended-item lanes save-and-reset or hold | [`OQ-EW1`](../design/tillr-ended-item-saves.md#OQ-EW1) to [`OQ-EW3`](../design/tillr-ended-item-saves.md#OQ-EW3) | The ended-item-saves part of entry 30 |
| Whether a blind non-owner filing holds on the operator first or goes to the owner, and who moves an operator hold when unattended | [`OQ-SDC1`](../design/tillr-settled-decision-conflicts.md#OQ-SDC1), [`OQ-SDC2`](../design/tillr-settled-decision-conflicts.md#OQ-SDC2) | The later slices of entry 31 |
| Accepted ten-lane `/tmp` ceiling and mount cap, and whether workspace-backed check and suite scratch moves to `tmpfs` | [`OQ-WT1`](../design/workspace-tmpfs-scratch.md#OQ-WT1), [`OQ-WT2`](../design/workspace-tmpfs-scratch.md#OQ-WT2) | Slices 5 and 6 of entry 32 |
| Which fallbacks are kept | [`OQ-FB1`](../design/tillr-fallback-inventory.md#OQ-FB1) to [`OQ-FB8`](../design/tillr-fallback-inventory.md#OQ-FB8) | Entry 34 |
| Whether a worker's `seat` obstacle still moves an item to a stronger model | [`OQ-JL5`](../design/tillr-judge-and-lifecycle.md#OQ-JL5) | Part of entry 35; the removal does not wait |
| Whether every new request is read for flaws before its first worker | [`OQ-RA1`](../design/tillr-request-amendment.md#OQ-RA1) | The last slice of entry 43 |
| What happens to running slices when a review comment arrives, and how the existing backlog is treated | [`OQ-DT1`](../design/tillr-design-to-planning-transition.md#OQ-DT1), [`OQ-DT2`](../design/tillr-design-to-planning-transition.md#OQ-DT2) | The later slices of entry 45 |
| Whether this repository's queue still accepts a bare `tillr item apply` once the missing-block triage route is deleted | [`OQ-IN1`](../design/tillr-intake-paths.md#OQ-IN1) | The last slice of entry 49 |
| Who writes a provisional design, and how it is marked | [`OQ-PD1`](../design/provisional-design-docs.md#OQ-PD1) to [`OQ-PD4`](../design/provisional-design-docs.md#OQ-PD4) | Entry 50 |
| Where the companion-plan rulebook belongs | [`OQ-RJ5`](../design/tillr-review-rules.md#OQ-RJ5) | Part of entry 55 |
| Whether a build run has a strict ceiling at the build tier | [`OQ-PSS3`](../design/tillr-plan-step-and-seat-selection.md#OQ-PSS3) | Entry 57 |
| How a design item starts, and how strictly a designer is pushed to scouts | [`OQ-RD1`](../design/tillr-designer-scouts.md#OQ-RD1) to [`OQ-RD3`](../design/tillr-designer-scouts.md#OQ-RD3) | Entry 58 |
| Which models the held subscription profile uses, and what it does at its reserve | [`OQ-DSP1`](../design/tillr-seat-profiles.md#OQ-DSP1) and [`OQ-DSP2`](../design/tillr-seat-profiles.md#OQ-DSP2) | Entry 60 |
| The watcher's command name, whether a rule may run a probe, and where its episodes live | [`OQ-GW1`](../design/general-agent-watch.md#OQ-GW1) to [`OQ-GW3`](../design/general-agent-watch.md#OQ-GW3) | The later slices of entry 70 |
| Whether a Go package may be the contract between two utilities, and how store-only readiness and history-waiting views obtain the planner's answer | [`OQ-UC1`](../design/tillr-utility-contracts.md#OQ-UC1), [`OQ-UC2`](../design/tillr-utility-contracts.md#OQ-UC2) | The later slices of entry 71 |
| How tillr builds from Git | [`OQ-SH4`](../design/tillr-selfhosted-build.md#OQ-SH4) | Entry 72 |
| How public releases and the Homebrew formula are published, whether `tillr-pi` ships prebuilt packages, and whether macOS bottles wait on Darwin loop supervision | [`OQ-HI1`](../design/installing-tillr-outside-yolo.md#OQ-HI1) to [`OQ-HI3`](../design/installing-tillr-outside-yolo.md#OQ-HI3) | Slices 2 to 5 of entry 77 |
| Which recorded decisions the owner keeps | [The provenance review](./decision-provenance-review.md) | Nothing is held; a decision overturned there reopens the design that rests on it |

[Declared state machines for tillr](../design/tillr-state-machines.md) blocks no entry below. Its
open questions on what a fault stops ([`OQ-TSM3`](../design/tillr-state-machines.md#OQ-TSM3)) and
whether a state machine's invariant runs automatically at commit
([`OQ-TSM4`](../design/tillr-state-machines.md#OQ-TSM4)) take their place in this order here, after
the table.

## 1. A clone that builds and tests

First by rule 3: every other entry is built and verified by someone who starts from a clone.

1. **Establish the first proved commit of a fresh clone.** The README's build command,
   `just tillr-build`, builds from `refs/tillr/green`, the newest commit the full suite has passed
   on. A fresh clone has no such ref, so the documented build fails until the reader sets
   `TILLR_BUILD_UNPROVED`.
   - **Outcome:** a reader who clones the repository and follows the README gets a built tillr
     and a way to run its suites, with no ref created by hand.
   - **Depends on:** [the decision on how the first proved commit is established](#open-decisions-that-block-entries).
   - **Where:** [`README.md`](../../README.md), [`tests/tillr_build_test.go`](../../tests/tillr_build_test.go),
     [the build-commit reference](../reference/tillr-build-commit.md).

2. **Make the test suites independent of the machine.** Second because a suite that is red on a
   clean machine hides every real failure behind it.
   - **Outcome:** every suite passes on a clean machine and in continuous integration, with no
     dependence on the length of a directory path, on a program outside the tree, or on timing.
   - **Known failures:**
     - [`detached_gate_restart_test.go`](../../tools/tillr-drain/drain/detached_gate_restart_test.go)
       races its gate fixture for a process-id file.
     - `TestLandingRollWithFailedStoreMigrationAlarmsAndKeepsOldBuild` in
       [`restart_lost_worker_test.go`](../../tools/tillr-drain/drain/restart_lost_worker_test.go)
       failed once on 2026-11-24 with `database is locked (5) (SQLITE_BUSY)` in its
       `store_event` case while other suites ran beside it, and passed four times run alone
       (`go test ./drain -run TestLandingRollWithFailedStoreMigration -count=4`).
   - **Active recovery:** [Drain suite trunk recovery](../design/drain-suite-trunk-recovery.md)
     measures all 3,055 `tools/tillr-drain` tests at `e3335506f272`, separates the 215
     deterministic failures from the 12 contention-only and shard-order-dependent proof failures,
     and routes 10 parallelizable build tasks through its companion plan.
   - **Depends on:** nothing.

## 2. A core that carries only its own code

Second by rule 3. tillr's core still handles two things that belong to no repository that adopts
it: patch-series forks of an outside tool, and the report format of a judging program that no
longer exists. Both are removed, and the first needs a seam to move behind.

3. [Let a repository declare its own landing steps and item kinds](../design/tillr-repository-landing-steps-and-item-kinds.md):
   ahead of fork removal (entry 4) and idea-pipeline item kinds (entry 48), which depend on this
   seam so repository-specific landing steps and item kinds live in repository files instead of
   the lander and the drain. Planning and builds wait on the owner's choice of what a repository
   may declare and in which file.

4. **Remove fork handling from the lander and the drain.** The core carries handling for
   patch-series forks of an outside tool that this repository does not own, and it calls a program,
   `bin/pi-forks`, that is not in the tree (`fd pi-forks bin` returns nothing).
   - **Outcome:** none of it remains. A repository that needs such a step declares it through
     entry 3.
   - **Where:**
     - The lander: `fork_rebase.go`, `fork_pin.go` and `fork_cache.go` in
       [`tools/tillr-land/land/`](../../tools/tillr-land/land/), and the check name `fork-build`
       that `landing.go` and `fork_rebase.go` treat specially.
     - The drain: [`forkgate/`](../../tools/tillr-drain/forkgate/) (the `tillr-drain fork-gate` face),
       [`held_fork.go`](../../tools/tillr-drain/remotesync/held_fork.go), and the `.forks/lanes/`
       paths that [`workflow_arguments.go`](../../tools/tillr-drain/workflow/workflow_arguments.go)
       rewrites.
     - The roll tool: the `--pi` option of [tools/tillr-roll](../../tools/tillr-roll/).
   - **Depends on:** entry 3.

5. **Remove the drain's rolling-program protocol.** The drain still parses the report format of a
   judging program that has been retired. Declared checks are the protocol now, and two readers of
   one answer disagree: `goAffectedCheckID` in the drain's `trunk.go` is
   `go-affected/affected-tillr-go-test-packages-pass`, which does not match the declared check id
   `go-affected` ([`go-affected.json`](../../tools/gate/checks/go-affected.json)).
   - **Outcome:** declared checks are the only protocol, and replay scoping recognizes the
     declared `go-affected` id.
   - **Where:** [`fork_check_triage.go`](../../tools/tillr-drain/remotesync/fork_check_triage.go),
     [`legacy_watches.go`](../../tools/tillr-drain/internal/gatespans/legacy_watches.go),
     `heavy_legacy_progress.go` in
     [`tools/tillr-drain/heavyrun/`](../../tools/tillr-drain/heavyrun/), `runHeavyLegacy` in
     [`heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), and the `go-tool/`,
     `go-substrate/` and `gate-runner/` id prefixes in
     [`replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go).
   - **Depends on:** nothing. It is behind entry 4 only because both edit the drain's
     heavy-check code and the fork removal deletes more of it.

6. **Give the pi run adapter a compatibility mode.** The adapter
   ([`tools/tillr-run/backends/pi/`](../../tools/tillr-run/backends/pi/)) requires a pi that
   can leave a tool call unanswered and answer it when the session is opened again (a *parked*
   tool call). It asks `pi --features` and
   [refuses](../../tools/tillr-run/backends/pi/README.md#required-pi-features) a pi that does
   not list `parked-tool-calls`. Upstream pi does not list it; the fork
   [mschulkind-oss/tillr-pi](https://github.com/mschulkind-oss/tillr-pi) does, and carries only
   what the adapter requires. The drain's `probePiEndingCapability` asks the same question and
   chooses the report footer for a pi without the feature, a choice the adapter's refusal now
   makes unreachable.
   - **Outcome:** a compatibility mode, chosen deliberately, runs a pi without the feature on
     the report footer and states what is reduced; the refusal stays the default.
   - **Shrink the fork:** every behavior tillr can provide itself leaves the fork, and what
     remains is offered upstream. Three things the adapter uses are in neither upstream pi nor
     the fork, and each needs one of: a named required feature, a replacement inside tillr, or
     a place in the fork.
     - The stop signal: [pausing](../../tools/tillr-run/backends/pi/README.md#pausing-and-continuing)
       sends SIGUSR1 and expects pi to stop at the next gap. A pi without that handler ignores
       it and is killed at the straggler bound. The candidate replacement is tillr stopping the
       worker at a tool-result boundary and reopening the session.
     - The sub-agent extension: the adapter relies on `PI_SUBAGENTS_TEMP_ROOT`, the
       `pi-subagents-v1` marker and `sessionFile` in `status.json`.
     - The background-task extension: [`land.ts`](../../tools/tillr-run/backends/pi/land.ts)
       reads the journal named by `PI_BACKGROUND_TASK_JOURNAL`.
   - **Unverified:** whether upstream pi's `turn_end` event carries the usage fields
     [`extract-report`](../../tools/tillr-run/backends/pi/extract-report) reads.
   - **Also:** [`pi-build-agent-dir`](../../tools/tillr-run/pihelper/build_agent_dir.go), which
     builds the directory pi loads its extensions from, reads three things this repository does
     not have: `yolo-packs/matt/pack.json`, the extensions under `yolo-packs/matt/files/extensions`,
     and `bin/pi-forks.list`. It raises `missing yolo-packs/matt/pack.json on trunk` without the
     first. The outcome includes an agent directory built from what the tree holds.
   - **Depends on:** entry 4 for the fork paths the builder reads.
     [The landing call](../design/tillr-landing-call.md) owns the call form the features serve.

## 3. A gate that names what failed

Third by rule 2: each of these is a place where a red check costs more than the fault behind it.

7. **Attribute a red Go suite to its failing tests.** A declared Go suite (the `go-test-*.json`
   files under [`tools/gate/checks/`](../../tools/gate/checks/)) reports one verdict for a whole
   module.
   - **Outcome:** a red suite names the tests that failed, so a repair item and a replay can
     target them.
   - **Depends on:** nothing.

8. **Replay a change-scope check.** A *change-scope check* compares two commits and so has no
   verdict on a single revision; `tillr-loop replay --only <id>` refuses one for that reason
   ([`tillr-loop`](../../tools/tillr-loop/)).
   - **Outcome:** a red change-scope check can be replayed on the base, so a failure that is
     already red there is acquitted instead of charged to the change.
   - **Depends on:** nothing.

9. **Say why a fixer's named check could not be judged.** When a named heavy check cannot be
   judged, for example because a tool it declares is missing, the gate log says only
   `could not judge`.
   - **Outcome:** the log names the check, the cause and what would make it judgeable.
   - **Depends on:** nothing.

10. [The gate](../reference/gate.md): finish the single classifier of check results and the
    bounded runtime of affected tests. After entries 7 to 9 because those are defects and this is
    a build.

11. [Gate test capacity](../design/gate-test-capacity.md): how many test processes run at once
    and which class of work gets the processors first. Behind its four open questions.

12. [Repairing a red trunk proof while newer landings advance the trunk](../design/trunk-repair-on-moving-trunk.md):
    first among these proof and gate designs because unverified input-touch deferrals leave a red
    trunk proof unrepaired while newer landings keep advancing the trunk. The build waits on the
    owner's choice of repair rule.

13. [Catching same-tool documentation and contract regressions in the pre-merge gate](../design/fast-gate-same-tool-proof-misses.md):
    ahead of the larger test-caching and flaky-judgment builds because wiring static documentation
    checks and fast drain contract tests into pre-merge selection is a small change that stops
    landings from turning the trunk proof red in the tool they edited. The build waits on the
    owner's pre-merge gate choice.

14. [Skipping test work whose result is proved unchanged](../design/gate-test-caching.md):
    after gate test capacity and ahead of per-test flaky judgment because its content-keyed input
    digests and read sandboxing are the substrate that cross-commit test skipping and flaky-test
    fingerprinting build on. The build waits on the owner's soundness and caching rulings.

15. [Judging flaky tests one test at a time in the trunk proof](../design/trunk-proof-per-test-flaky-judgment.md):
    after moving-trunk repair and test caching, which it depends on, and ahead of landing velocity
    because one flaky test otherwise disables a whole module suite check. The owner ruled on
    2026-11-28 that a failed trunk test is disabled without a rerun, listed in the repository and
    sent to the mechanic; no question is open, so every slice may start.

16. [Keeping the trunk proof alive across a loop restart](../design/trunk-proof-survives-restart.md):
    ahead of landing velocity because an in-process trunk proof or culprit search holds pending
    loop restarts or starts over when the loop restarts. The owner ruled on 2026-11-27 for Option A
    (detached `--tillr-heavy-proof` supervision re-attached across `syscall.Exec`), built on `main`
    in `745c6cba`; ready to graduate into the restart and gate references once observed in practice.

17. Landing velocity: a landing tier that runs before the trunk moves and a rolling tier that runs
    on the trunk, built in shadow first. It has no design document; the gate it would change is
    described in [the gate reference](../reference/gate.md).

18. [A failure is diagnosed, not waited out](../design/tillr-judge-and-lifecycle.md#424-diagnosing-a-repeated-failure-the-unbuilt-mechanism): a
    failure is fingerprinted from its own text, and a deterministic one blocks its items on one
    diagnosis ticket. After landing velocity because it reads that tier's results.

19. [The trunk fixer's gate](../reference/gate.md#the-trunk-fixers-gate): the fixer gets the gate any candidate
    gets plus the checks it names. Its fork-release reporting leaves with entry 4.

## 4. A drain that runs unattended

Fourth by rule 2. Each design here removes a way one item's trouble stops the loop or reaches a
person who did not need to be asked.

20. [Why the drain cannot yet run a night alone](../design/unattended-drain.md): eight structural
    gaps, each with a rule and a permanent scenario. First because the others fill in its rules.
    Its next step is its implementation plan.

21. [Restarting the store's write-ahead log when the loop's own short reads are dense](../design/store-checkpoint-restart.md):
    ahead of the builds below and storage trials because the live loop records
    `drain.checkpoint-not-restarted` across cycles under dense in-process short reads and grows
    the write-ahead log without restarting. Three slices
    ([`D-SCR1`](../design/store-checkpoint-restart.md#D-SCR1) to
    [`D-SCR5`](../design/store-checkpoint-restart.md#D-SCR5)) wait on no question: bounded
    two-beat in-process read fencing and tail write catch-up in `CheckpointOwner`, per-call-site
    missed-cycle read attribution on `drain.checkpoint-not-restarted`, and checkpoint-before-CPU
    heartbeat ordering with the loop-level dense-read test.

22. [Preventative command shims and run boundaries for workers](../design/tillr-lane-shims.md):
    a worker is stopped before it kills another lane's process, moves a shared ref or runs a
    whole module suite, not after.

23. [One evidence registry, and no whole-suite runs in lanes](../design/tillr-evidence-registry-and-suite-guardrail.md)
    ([build sketch](../design/tillr-evidence-registry-and-suite-guardrail.md#9-build-phases-sketch)): the gate, the
    trunk proof and a worker's brief trust one recorded result instead of running a check again.

24. [Refused pushes](../reference/tillr-refused-push.md): when the remote branch has moved, replay
    unpublished commits onto it instead of holding every later publication.

25. [Shared-path serialization](../design/tillr-shared-path-serialization.md): two items that
    edit the same file stop meeting as a squash conflict at landing.

26. [Telling a running worker when the trunk goes green and letting it rebase before landing](../design/tillr-green-trunk-worker-rebase.md):
    after preventative command shims and shared-path serialization, and ahead of conflict
    avoidance and repair because that design's in-run overlap notice builds on this turn-gap
    notice and bounded rebase helper. The build waits on the owner's trigger and rebase rulings.

27. [Heading off landing conflicts early and repairing each at the lowest cost](../design/tillr-conflict-avoidance-and-repair.md):
    after worker rebase, which its turn-gap notice depends on, and ahead of conflict-answer
    checking because avoiding squash conflicts and repairing them in warm sessions prevents wasted
    gate runs before a conflict reaches a designer. Standalone rebase, verdict-reuse and
    path-serialization items proceed while its hot-file, gate-entry and overlap-notice rulings
    hold the rest.

28. [A check on a designer's answer to a conflict](../design/tillr-conflict-answer-check.md): an
    answer that names a symbol or key the tree does not have is caught before it lands.

29. [A probe for a closed backend](../design/tillr-closed-backend-probe.md): one failed run stops
    closing a backend for every seat until a person probes it.

30. [What the operator settles is settled inside tillr](../design/operator-decisions-inside-tillr.md)
    and [ended-item saves](../design/tillr-ended-item-saves.md): each kind of hand action gets a
    taker inside tillr, `refs/tillr/ended/<run>` ends without hand deletion, and lane saves bound
    untracked files before Git hashes them. Ten slices of the first design wait on no question.

31. [A conflict that cites a settled decision goes to the operator or owner first](../design/tillr-settled-decision-conflicts.md):
    a blind request collision with a settled decision skips the design seat on the first report,
    alerts at once, and shows the request words beside the broken decisions. Two slices wait on
    neither of its questions.

32. [RAM-backed `/tmp` for tillr's workspace, with `/tmp` use measured and shrunk to fit](../design/workspace-tmpfs-scratch.md):
    bound each check and run to a short private `/tmp` directory, compile one stripped test binary
    per sharded Go package, disable Node's `/tmp/node-compile-cache` in ephemeral runs, stop
    leaking notify `.sock.lock` files, and watch ten-lane `/tmp` occupancy against a `2 GiB`
    ceiling on `drain.tmp-usage`. Four slices wait on neither of its questions.

33. [Convergence](../design/tillr-convergence.md): a cold machine rebuilds the queue from the
    documents, drains it and shows every stopped item with the act that moves it.

34. [Every fallback in the drain, the run adapters and the gate](../design/tillr-fallback-inventory.md):
    each path that runs because the intended one failed is removed with a loud failure, or kept
    on the owner's acceptance. Behind its eight questions.

35. [The judge and the item lifecycle](../design/tillr-judge-and-lifecycle.md): remove the
    automatic move of a failed run to another model, and build the `delivery` obstacle.

36. [The escalation ladder](../design/escalation-ladder.md): a worker whose plan disagrees with
    the tree records the conflict and it is routed to a seat with authority to answer.

37. [The mechanic seat and automatic threshold escalation](../design/tillr-mechanic-escalation.md):
    after the escalation ladder and operator decisions inside tillr because it fits the dedicated
    mechanic seat and threshold chain onto them, and ahead of storage trials because
    non-converging items and red trunks otherwise wait on a person. Core slices proceed while
    queue-reorder, revert-scope and profile rulings hold the rest.

38. [Carrying the store, unlanded candidates and the proved pointer across a trunk history rewrite](../design/tillr-trunk-history-rewrite.md):
    after mechanic escalation because a history rewrite is an explicit pre-publish operation
    rather than an unattended loop fault, and ahead of storage trials because a rewrite without
    commit-map carry-over or queue export wipes the live store and waiting candidates. The build
    waits on the owner's carry-over and ref-pruning rulings.

39. [Storage](../design/tillr-storage.md): fix the store's usage faults, then compare today's
    store with the proposed structures on one workload. Last here because its trials decide
    whether any change is worth making.

## 5. Items: how work enters, is sized and is repaired

Fifth by rule 3: the item model is the substrate of sections 6 and 7.

40. [The item graph is the whole path](../design/tillr-graph-is-the-path.md) and
    [the vocabulary](../design/tillr-vocabulary.md): every act on an item is a node of its graph,
    and worktrees and scratch belong to items. First because the entries below assume it.

41. [Scheduling and notifications](../design/tillr-scheduling-and-notifications.md): the
    scheduling pass decides only which ready node runs next. Six slices, in order.

42. [An oversized item lands in parts](../design/tillr-item-split.md): the accepted parts of a
    change land without the part objected to.

43. [A request that is hard to deliver is amended once](../design/tillr-request-amendment.md):
    the design seat writes an amendment beside the saved words. Eight slices wait on no question.

44. [Criterion repair](../design/criterion-repair.md): a criterion that was wrong when written is
    superseded with a reason, instead of closing its item.

45. [A design with no open questions moves straight to planning](../design/tillr-design-to-planning-transition.md):
    five slices wait on neither of its questions.

46. [The queue mirrors the roadmap's outstanding designs](../design/tillr-queue-mirrors-designs.md)
    and [per-step question holds](../design/tillr-per-step-question-holds.md):
    every unfinished design a roadmap routes has one item in the queue, build steps live in a
    companion plan, and an unanswered question holds only the steps that depend on its answer.

47. [Early design landing](../design/tillr-early-design-landing.md): a question and the design
    it is about land ahead of the item that raised them.

48. [The idea pipeline](../design/tillr-idea-pipeline.md): item kinds, the typed lineage edge and
    the lineage view. Its item kinds wait on entry 3.

49. [Work reaches tillr through several doors](../design/tillr-intake-paths.md): each way work
    enters ends in one stored item record.

50. [Provisional design documents](../design/provisional-design-docs.md): capture a prompt and
    its first questions on the trunk before the worked design pass.

51. [Scheduled tasks](../design/scheduled-tasks.md): a due time and a recurrence on an item.
    Settled and unbuilt; the substrate of the goal monitor in the [Icebox](#icebox).

52. [Multi-agent competition workflows with parallel entries and star judging](../design/tillr-competition-workflow.md):
    last in this section after the item graph and core intake and repair designs because
    multi-round entrant fan-out and comparative judging build on item graphs to add an optional
    tournament workflow rather than unblocking ordinary queue items. The build waits on the
    owner's rulings on round bounds, retention, checkpoints, backend selection, presentation and
    run-count confirmation.

## 6. Review before landing

Sixth: no agent reads a change before tillr lands it, and these designs add that reading. Behind
section 5 because a review returns to an item through the graph that section builds.

53. [A review before every code landing](../design/tillr-diff-review.md): an agent that did not
    write the change reads the diff as it will land.

54. [One compliance check on what an item is about to commit](../design/tillr-design-document-check.md):
    a cheap agent holds a commit to written policies, never to logic.

55. [Review and compliance routing by kind of file](../design/tillr-review-rules.md): which
    changed files trigger entries 53 and 54, and which rulebook each is checked against.

56. [Review comments on a design](../design/tillr-review-comments.md): the fast track that sends
    a comment to the session that wrote the document.

## 7. Seats and models

Seventh because it lowers the cost of every run and stops nothing when it is missing.

57. [Who chooses an item's seat, and what the plan step is for](../design/tillr-plan-step-and-seat-selection.md):
    replaces the upfront plan step and the restart after a failed verify.

58. [What a designer reads itself and what goes to scouts](../design/tillr-designer-scouts.md):
    design and plan sessions use cheap scouts for search.

59. [Planning and model tiering](../design/tillr-planning-node-model-tiering.md): run more build
    items through the planned workflow so its cost can be read. After entries 57 and 58, which
    change that workflow.

60. [Seat profiles and one-command switching](../design/tillr-seat-profiles.md) and
    [live changes to drain capacity](../design/tillr-live-drain-config.md)
    ([build sketch](../design/tillr-live-drain-config.md#8-build-phases-sketch)): named policies an operator
    switches while the drain runs.

61. [Automatic seat-profile switching when subscription quota closes and reopens](../design/tillr-quota-profile-switching.md):
    immediately after seat profiles and live drain capacity because it switches an ordered list
    of those profiles, and ahead of single-adapter and benchmark work because an exhausted
    subscription window otherwise pauses every seat on that account. Core profile-list and pool
    slices proceed while paused-run handoff and reopen-headroom rulings hold the rest.

62. [The `claude` run adapter](../reference/tillr-claude-backend.md) and
    [the landing call](../design/tillr-landing-call.md): the adapter's call-suspending ending
    is the landing call's next build step.

63. [Replaying recorded tasks against several models](../design/model-benchmarks-from-drain-records.md):
    its first step, copying the shortlisted task records, runs no model.

64. [Driving all of tillr with any backend through scripted fakes](../design/tillr-scripted-fakes.md):
    last in this section after the landing call, seat profiles and quota profile switching
    because its offline scripted harness exercises every run adapter and profile switch end to
    end without live credentials. Core fake and scenario slices proceed while command exposure
    and gate-matrix scope wait on the owner's rulings.

## 8. Watching and alerts

Eighth: these report what sections 3 and 4 repair.

65. [The alert workflow](../design/tillr-watch-alert-workflow.md), then
    [the alert triage seat](../design/tillr-alert-triage-seat.md): every alert gets an
    investigation and one recorded outcome, and triage runs in a seat inside tillr. The triage
    slices are chained behind the workflow's.

66. [The watch rules not yet shipped](../design/tillr-watch.md): the designed rules that have no
    file under [`config/tillr/watch/`](../../tools/tillr-watch/rules/).

67. [Watching the hosted continuous-integration run of each published commit](../design/tillr-hosted-ci-watch.md):
    after the alert workflow, alert triage seat and watch rules because it routes distinct
    hosted failures through them, and ahead of read-face timing, session recording and the
    general non-tillr watch because published commits that fail hosted checks otherwise go
    unwatched until a person checks the remote. Observation and event slices proceed ahead of
    its routing and priority rulings.

68. [Read-face timing](../design/tillr-read-face-timing.md): a slow read command is measured and
    alerted on without the read writing to the store.

69. [Session recording](../design/session-recording.md): four owed slices, first the reader
    that reads a Claude run's log and every backend's run record.

70. [A watch any agent can use without tillr](../design/general-agent-watch.md): lower priority
    than the drain's own work by the owner's instruction. Seven slices wait on no question.

## 9. Packaging and contracts

Last because it changes how tillr is delivered and nothing about what it does.

71. [Every tillr utility has a written contract](../design/tillr-utility-contracts.md): what each
    provides and expects, kept by fast tests. Five slices wait on no question.

72. [Self-hosted building](../design/tillr-selfhosted-build.md): tillr builds from what Git
    holds, so the pack's source copy can go. Related to entry 1, which decides the first build.

73. [What tillr changes for a consuming pipeline](../design/tillr-separable-parts.md) and
    [the unbuilt units of the core and charter split](../design/tillr-core-and-git-landing.md#85-the-unbuilt-units):
    four small pieces of work and ten units are not queued.

74. [Per-kind charter lifecycles, recorded decision moves and owner handoffs](../design/tillr-charter-kinds-moves-and-owner-handoff.md):
    after the consuming-pipeline and core-and-charter split entry because it resolves a
    consuming pipeline's item-kind, move-reason and completion-handoff gaps on top of them, and
    ahead of non-landing workflow gaps because charter item kinds and state transitions sit
    beneath workflow execution. The build items wait on the owner's charter-kind, move-reason
    and handoff-state rulings.

75. [Workflow gaps on a store that does not land](../design/tillr-non-landing-workflow-gaps.md):
    after the consuming-pipeline entry and charter kinds because its non-landing evaluator,
    precondition skip, dead-run release hook and plain-directory boundary check extend
    non-landing charter workflows, and ahead of host installation packaging. Unconditional core
    slices proceed while stage-skip and release-hook rulings hold the rest.

76. [Breaking the drain package into single-job internal packages](../design/tillr-drain-package-decomposition.md):
    after the utility-contract and consumer-boundary designs and ahead of host installation
    packaging because splitting the drain package into single-job internal packages reshapes
    internal module structure in conflict-free waves without changing external behavior.
    Remaining extraction waves proceed alongside the owner's review and pre-merge selection
    ruling.

77. [Installing tillr without a yolo jail](../design/installing-tillr-outside-yolo.md): install
    prebuilt release archives on a Linux or macOS host through Homebrew or a POSIX install script
    into `<prefix>/bin` and `<prefix>/share/tillr`, with executable-relative sidecar discovery and
    embedded default workflows. One slice waits on no question; public archives and installers wait
    on Python removal, embedded watch rules, and its three questions.

78. Graduate a built design into a reference:
    [the utilities](../design/board-utilities.md).

79. [Who made the decisions recorded in the designs](./decision-provenance-review.md): the owner
    keeps, overturns or reopens the decisions a designer made. It is last in build order because
    it builds nothing; its questions are listed in
    [Open decisions that block entries](#open-decisions-that-block-entries) above.

## Icebox

Wanted, not now, by the owner's call. Picking one up means giving it a place above.

- **Fetching pending design comments from a Vantage server.** A server poller, its quiet window
  per document and its settings are outside
  [the review comments design](../design/tillr-review-comments.md#OQ-RC4).

- **Prices on the observatory.** The pages show usage and never a price
  ([usage without dollar prices](../reference/observatory-redesign.md#usage-without-dollar-prices)).
  Picking it up means settling how a price is derived per backend, including a subscription that
  is not billed per run, cached tokens, and models whose price changes.

- **The `muse` run adapter** ([reference](../reference/tillr-muse-backend.md#adapter-contract-and-write-boundary)).
  The adapter stays in the tree and no backend policy names it. Picking it up means naming it in a
  policy and running its live sandbox canary.

- **AutoQA, tillr's exploratory testing of itself** ([design](../design/tillr-autoqa.md)). No
  AutoQA code exists. Its question, [`OQ-AQ2`](../design/tillr-autoqa.md#OQ-AQ2), is blocked until
  the design is picked up, and so are
  [`OQ-FQ7`](../design/tillr-separable-parts.md#OQ-FQ7) and
  [`OQ-FQ8`](../design/tillr-separable-parts.md#OQ-FQ8).

- **The goal monitor** ([design](../design/tillr-goal-monitor.md)): a goal as a recurring item
  whose criteria are a property of the system. Nothing is built. Picking it up means a use for a
  scheduled check-in, ruling [`OQ-GM1`](../design/tillr-goal-monitor.md#OQ-GM1) and
  [`OQ-GM2`](../design/tillr-goal-monitor.md#OQ-GM2), and building
  [scheduled tasks](../design/scheduled-tasks.md) first.

- **Several backends for one seat, and spillover from a capped backend**
  ([`OQ-LD2`](../design/tillr-live-drain-config.md#OQ-LD2)). A seat runs on one backend and
  nothing moves work to another by itself; an operator switches the policy. Picking it up means a
  small design that says whether work waits on a capped backend or spills to another, ruled
  before it is built.

- **One clean way to run only the rescue work, hold the rest, and put it all back**
  ([design](../design/tillr-queue-rescue.md)). Listed here unplaced until the owner sets its
  roadmap order above. Four slices of `tillr drain rescue` and non-closing `tillr drain hold` wait
  on no question once placed; automatic red-trunk rescue entry, default express intake during a
  rescue, and post-filing lane-class edits wait on
  [`OQ-QR1`](../design/tillr-queue-rescue.md#OQ-QR1) to
  [`OQ-QR3`](../design/tillr-queue-rescue.md#OQ-QR3).

- **Counting process slots, stopping shim loops, and reaping or holding run survivors**
  ([design](../design/process-slot-bounds-and-run-reaping.md)). Listed here unplaced until the
  owner sets its roadmap order above. Tasks `s1` through `s4` (skipping all lane shim directories
  in `shim_resolve` and enforcing `go/whole-suite` on scratch clones, recording 1-minute cgroup v2
  task counts in `drain.cgroup-pids` with `drain-cgroup-pids-high`, enabling `PR_SET_CHILD_SUBREAPER`
  and immutable `TILLR_ROOT_*` lineage in `tillr-run exec`, and widening `run-processes-live` and
  `lane-run-children-live` to catch and name `PPID = 1` and `/tmp` survivors) wait on no question
  once placed; delegating writable per-run cgroup v2 subtrees with hard `pids.max` caps waits on
  [`OQ-PSB1`](../design/process-slot-bounds-and-run-reaping.md#OQ-PSB1).

- **Declared cheap checks that answer a worker inside its offer call before candidate intake**
  ([design](../design/tillr-offer-checks.md)). Listed here unplaced until the owner sets its
  roadmap order above. Builds wait on [`OQ-OCH1`](../design/tillr-offer-checks.md#OQ-OCH1) to
  settle whether offer checks use existing `tier: "fast"` declarations alone, an explicit
  `"offer": true` opt-in field, or `tier: "fast"` by default with `"offer": true | false`
  overrides.

- **A running worker names work outside its item, and the drain files it once within an owner-set limit**
  ([design](../design/tillr-worker-outside-work.md)). Listed here unplaced until the owner sets its
  roadmap order above. Slices 1 through 3 (the shared `item_followups` provenance table and
  open-item deduplication in `tools/tillr-item`, `outside_work` on `land` and `no_change` plus
  `OUTSIDE-WORK:` on footer runs, and single-writer `tillr-drain` settlement with `held-at-limit`
  surfacing) wait on no question under explicit `[outside_work]` configuration once placed; default
  limit bounds and unattended queue placement wait on
  [`OQ-OW1`](../design/tillr-worker-outside-work.md#OQ-OW1) and
  [`OQ-OW2`](../design/tillr-worker-outside-work.md#OQ-OW2).

- **An item can land owing a live-environment proof, stay visible until proved, and take its own failure back**
  ([design](../design/tillr-owed-live-proof.md),
  [plan seed](../design/tillr-owed-live-proof-plan.md)). Listed here unplaced until the owner sets
  its roadmap order above. Adds `claim_class: "live-run"` so an item lands once its pre-merge
  criteria are met while staying on an owed-proof surface in `tillr-view waiting` and the Web
  Observatory, flags or holds dependents until the proof is recorded, and runs declared
  `tier: "live"` checks post-landing under a single per-environment lease outside worker lanes so a
  failed live run reopens the same item with its failure log. The `tillr-gate --live` runner and
  queue-view owed-proof projection wait on no open question once placed; mechanical verdict
  authority waits on [`OQ-LP1`](../design/tillr-owed-live-proof.md#OQ-LP1), default dependent
  holding vs. flagging waits on [`OQ-LP2`](../design/tillr-owed-live-proof.md#OQ-LP2), and
  clean-tip revert vs. forward-only repair waits on
  [`OQ-LP3`](../design/tillr-owed-live-proof.md#OQ-LP3).

- **A repository can declare shared install paths that lane workers may not write**
  ([design](../design/tillr-shared-install-paths.md)). Built under designer's decision
  [`D-SIP1`](../design/tillr-shared-install-paths.md#D-SIP1) (which the owner may overturn) and
  listed here without setting roadmap order: `.tillr.toml` `[lanes] protected_paths`
  (`lanes.protected_paths`) resolves per run into read-only `config.env` (`TILLR_PROTECTED_PATHS`)
  so the `install`, `cp`, `mv`, `ln`, `rm`, and `truncate` lane shims refuse writes to declared
  shared directories naming the setting, while per-run Linux mount confinement
  ([`tillr-lane-shims-plan.md` Task `t4`](../design/tillr-lane-shims-plan.md#task-t4-add-per-run-linux-pid-and-mount-namespace-confinement-and-authority-side-ref-directory-setup))
  can bind-mount the same `LaneShimSpec.ProtectedPaths` entries read-only once placed.

- **Several items hold on one named outside condition and leave it on one answer or probe**
  ([design](../design/tillr-outside-condition-holds.md)). Listed here unplaced until the owner sets
  its roadmap order above. Slice 1 (store schema, canonical condition-key normalization, filing and
  hand wait commands, and atomic single-answer multi-item release) waits on no question once
  placed; `why` / `waiting` unprobed mover routing, worker `condition` obstacles, and
  repository-declared shell-less probes wait on
  [`OQ-OC1`](../design/tillr-outside-condition-holds.md#OQ-OC1) through
  [`OQ-OC3`](../design/tillr-outside-condition-holds.md#OQ-OC3).

- **A passing verifier judgment survives a clean loop rebase onto a newer trunk**
  ([design](../design/tillr-verifier-judgment-across-rebase.md),
  [build plan](../design/tillr-verifier-judgment-across-rebase-plan.md)). Listed here unplaced
  until the owner sets its roadmap order above, and settled under designer's decisions
  [`D-VJR1`](../design/tillr-verifier-judgment-across-rebase.md#D-VJR1) and
  [`D-VJR2`](../design/tillr-verifier-judgment-across-rebase.md#D-VJR2) from an operator request
  (which the owner may overturn). Tasks `s1` and `s2` (worktree-free three-way `merge-tree`
  rebase-equivalence verification in `tools/tillr-drain/internal/joinmerge` and `JudgeReceipt`
  carry-over plus pre-landing and landing-record checks in `tools/tillr-drain/drain`) wait on no
  open question once placed.

- **An item names a tracked checklist, and each required step becomes a criterion at filing**
  ([design](../design/tillr-item-checklists.md)). Listed here unplaced until the owner sets its
  roadmap order above. Slices 1 and 2 (pre-transaction `config/tillr/checklists/<name>.json`
  loading and `checklist-missing` refusal, copy-at-filing into `item_criteria` with
  `item_checklist_criteria` provenance, separate checklist and filer criteria caps with numeric
  `c<N>` ordering, and `tillr item show` plus `verify-not-done` end-to-end tests) wait on no open
  question once placed; whether `RecordAmendment` may replace or defer an unjudged
  checklist-derived criterion waits on [`OQ-IC1`](../design/tillr-item-checklists.md#OQ-IC1).

- **A candidate failing only in packages it changed returns to its builder without waiting for a base replay**
  ([design](../design/changed-package-gate-fast-return.md)). Built under designer's decisions
  [`D-GCFR1`](../design/changed-package-gate-fast-return.md#D-GCFR1)–[`D-GCFR3`](../design/changed-package-gate-fast-return.md#D-GCFR3)
  (which the owner may overturn) and listed here without setting roadmap order: when an ordinary
  candidate's red gate names every concrete failing test and each belongs to a Go package, an
  adapted check's test suite ([`test-runner-adapters.md`](../design/test-runner-adapters.md)), or
  an explicit narrow `reads` path set touched by `base_sha..head_sha`, `tillr-drain` skips
  `Steps.Replay` and returns `RefusalGate` to the builder immediately while keeping the lane
  worktree and preserving open-fixer holds and `OBSTACLE: trunk` clean-base replay.

- **A repository declares once the environment variables every lane run receives**
  ([design](../design/tillr-lane-env.md)). Listed here unplaced until the owner sets its roadmap
  order above, and settled under designer's decisions
  [`D-LEV1`](../design/tillr-lane-env.md#D-LEV1) through
  [`D-LEV5`](../design/tillr-lane-env.md#D-LEV5) from an operator request (which the owner may
  overturn). Trunk-only `.tillr.toml` `[lanes.env]` parsing and denylist validation in
  `tools/tillr/settings`, caller-environment snapshotting and pre-claim enforcement in
  `tools/tillr-run/run`, `TILLR_REPO_ROOT` propagation plus live settings reload and `{{FACTS}}`
  brief rendering in `tools/tillr-drain/drain`, and the two-run loop test wait on no open question
  once placed.

- **A working method one run finds reaches later runs before they hold on the same tool**
  ([design](../design/tillr-working-methods.md)). Listed here unplaced until the owner sets its
  roadmap order above. Slices 1 through 3 (`config/tillr/working-methods.md` sync projection and
  epoch staging in `tools/tillr-item`, `working_methods` ending transport in `tools/tillr-run`, and
  bounded brief injection plus pre-hold `OBSTACLE: tooling` interception in `tools/tillr-drain`)
  wait on no question under explicit `[working_methods]` configuration once placed; worker
  activation and tracked promotion, default cold-brief inclusion scope, and informed-failure
  demotion wait on [`OQ-WM1`](../design/tillr-working-methods.md#OQ-WM1) through
  [`OQ-WM3`](../design/tillr-working-methods.md#OQ-WM3).

- **Bringing the fast gate back under its forty-second median**
  ([design](../design/fast-gate-runtime.md),
  [build plan](../design/fast-gate-runtime-plan.md)). Listed here unplaced until the owner sets its
  roadmap order above, and settled under designer's decisions
  [`D-FGS1`](../design/fast-gate-runtime.md#D-FGS1) through
  [`D-FGS6`](../design/fast-gate-runtime.md#D-FGS6) from an operator request (which the owner may
  overturn). Tasks `fgs1` through `fgs5` (sharing prebuilt `repo-gate` and `tillr-gate` binaries,
  applying `BypassGitShimEnv` in `tillr-gate` `checkEnv`, and parallelizing `change-checks-test`;
  unthrottling `go-affected` toolchain builds, deduplicating multi-shard links with
  `-ldflags="-s -w" -vet=off`, and building suite CLI binaries lazily once; replacing full-module
  `tillr-drain` compiles in `TestDrainNameParity` and `TestHookDispatchMatchesDrainFlagCases`;
  extracting leaf `schema` packages for `tillr-store` and narrowing `go-test-edges.json` and
  `change-checks-test.json`; and refreshing `tools/go-test-durations.json` across all `14` Go
  modules with duration-based shard sizing) wait on no open question once placed.

- **Sub-package boundaries and native `t.Parallel()` test isolation for `tools/tillr-drain/drain`**
  ([design](../design/drain-subpackages-and-parallel-tests.md)). Listed here unplaced until the
  owner sets its roadmap order above. Reconciles the live `b7f6fe90` state (`190` non-test `.go`
  files, `682` test files, `2,622` `Test*` functions, `0` `t.Parallel()` calls, `40` `internal/*`
  packages) with the standing `E08`–`E23` decomposition, separates the `123` `Setenv`/`Chdir` and
  `15` mutable-global-blocked test files from the `544` hermetic test files under `D-GR47`, and
  sequences eight trunk-green slices (`S1`–`S8`). Slices `S1` through `S3` (removing mutable-global
  blockers and enabling `t.Parallel()` across `internal/*` and the `559` hermetic `drain` test
  files) wait on no open question once placed; refactoring the ~`115` parameterizable `Setenv`
  files, relaxing `tools/tillr-gate/shards` `-parallel 1`, and adding an `internal/*`
  `Setenv`/`Chdir` allowlist in `TestArchitecture` wait on
  [`OQ-DPT1`](../design/drain-subpackages-and-parallel-tests.md#OQ-DPT1) through
  [`OQ-DPT3`](../design/drain-subpackages-and-parallel-tests.md#OQ-DPT3) (alongside
  [`OQ-DPD1`](../design/tillr-drain-package-decomposition.md#OQ-DPD1) for `E08`, `E18`, `E19`, and
  `E23`).

- **What a builder does on a trunk-repair task when the task text is wrong or the base is red**
  ([design](../design/trunk-repair-builder-obstacles.md)). Listed here unplaced until the owner sets
  its roadmap order above. Slices `trb1` through `trb4` (`trunk_repair` item metadata and brief
  suppression of `unprovedBaseNotice`, routing workflow and parallel `RESULT: blocked` reports
  through `routeObstacle` so `OBSTACLE: trunk` returns to the builder rather than `design`,
  forbidding pre-obstacle worktree resets while preserving uncommitted work on every park path, and
  accepting partial-pass trunk-repair commits with `REMAINING-TESTS:`) wait on no open question once
  placed; mechanical symbol-name corrections in `conflict-answer@v1` and disjoint-block concurrency
  for `conflict-design` answers wait on
  [`OQ-TRB1`](../design/trunk-repair-builder-obstacles.md#OQ-TRB1) and
  [`OQ-TRB2`](../design/trunk-repair-builder-obstacles.md#OQ-TRB2).

- **Scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers**
  ([design](../design/trunk-fixer-scoping-pre-dispatch-and-briefing.md)). Listed here unplaced
  until the owner sets its roadmap order above, and settled under designer's decisions
  [`D-TFS1`](../design/trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS1) through
  [`D-TFS4`](../design/trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS4) from an operator
  request (which the owner may overturn). Four follow-on slices (single-cause per-package scoping
  with empty-log guards and `fixer-package-busy` serialization, focused pre-dispatch tip
  verification, refusal-time splitting of pre-existing and newly-pinned cases, and bounded
  cross-fixer brief handoff with narrow reproduction commands) wait on no new open question once
  placed; non-converging disjoint-set candidate splits (`S11`) remain governed by existing
  [`OQ-SP2`](../design/tillr-item-split.md#OQ-SP2).

- **Acting on document dependencies and question blockers without holding on whole documents**
  ([design](../design/tillr-document-dependencies-and-question-blockers.md),
  [build plan](../design/tillr-document-dependencies-and-question-blockers-plan.md)). Listed here
  unplaced until the owner sets its roadmap order above. Tasks `ddq1` and `ddq3` (structured
  `vantage.Blocker`, `AnchorIDs`, prefix-agnostic question-fragment matching, and whole-document
  `document_dependencies` / `document_change_notices` store projection) wait on no open question
  once placed; waking resting or `DECIDED` dependents on whole-document changes, whether answering
  a `blockedOn` target lifts the hold immediately, whether external blockers gain a store-level
  clearance command, and whether missing targets route to `design` or hold for the owner wait on
  [`OQ-DDQ1`](../design/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ1) through
  [`OQ-DDQ4`](../design/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ4).

- **Cutting trunk-conflict cost: stale bases, post-verify repair, pre-gate checks, and shared documents**
  ([design](../design/tillr-trunk-conflict-cost.md)). Listed here unplaced until the owner sets
  its roadmap order above, and settled under designer's decisions
  [`D-TCC1`](../design/tillr-trunk-conflict-cost.md#D-TCC1) through
  [`D-TCC4`](../design/tillr-trunk-conflict-cost.md#D-TCC4) from an operator request (which the
  owner may overturn). Slices `TCC-B1` through `TCC-B3` (in-place workflow conflict repair via
  `conflictBuildReturn` plus non-`-cfix` Go package verdict inheritance, pre-verify `merge-tree`
  checks and detached-gate `activeGates` re-registration, and interim shared-document `livePaths`
  claim coverage) wait on no open question once placed; structural splits of
  [`docs/tillr/roadmap.md`](./roadmap.md) and [`docs/reference/gate.md`](../reference/gate.md)
  (`TCC-B4`) wait on [`OQ-TCC1`](../design/tillr-trunk-conflict-cost.md#OQ-TCC1) (alongside
  [`OQ-CAR1`](../design/tillr-conflict-avoidance-and-repair.md#OQ-CAR1) for
  [`docs/design/tillr-utility-contracts.md`](../design/tillr-utility-contracts.md)).

- **Removing the design workflow's upfront `open` step**
  ([design](../design/design-workflow-open-step.md)). Listed here unplaced until the owner sets its
  roadmap order above, and settled under designer's decision
  [`D-DWO1`](../design/design-workflow-open-step.md#D-DWO1) from an operator request (which the
  owner may overturn via existing [`OQ-RD1`](../design/tillr-designer-scouts.md#OQ-RD1)). Measures
  all `110` `scouted-design@v1` `open` runs (`3` proposals overall, `0` of `96` in the primary
  window, `0` of `68` open/write pairs sharing a session ID), decides to remove `open` from the
  default `design`-seat request workflow (`RequestDefaultWorkflow["design"] = "single-worker@v1"`),
  and routes the follow-up build to
  [Task `rs4`](../design/tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology)
  (or its standalone default-switch slice) once [`OQ-RD1`](../design/tillr-designer-scouts.md#OQ-RD1)
  is ruled.

- **Shortening verify rounds: cheap checks first, rebase carry-over, and automatic escalation**
  ([design](../design/shortening-verify-rounds.md)). Listed here unplaced until the owner sets its
  roadmap order above, and settled under designer's decisions
  [`D-VRS1`](../design/shortening-verify-rounds.md#D-VRS1) through
  [`D-VRS3`](../design/shortening-verify-rounds.md#D-VRS3) from the 2026-12-01 request (which the
  owner may overturn). Seven follow-on build items (`B1` through `B7`: `tillr-gate checks --offer`
  selecting `tier: "fast"` checks, in-session `tillr-run offer-check` plus pre-verify drain
  backstop, `joinmerge.RebasePreservesTree` and `JudgeReceipt` carry-over across clean loop
  rebases including `rebaseCandidateOntoTip`, automatic `design` escalation on twice-refused
  unfixed criteria retiring operator `verify-triage` holds, pre-verify and refusal-time `S1`
  split calls across all item kinds, and the post-settlement `mechanic`/`design` router for
  `distinct_failing_causes` and `non_converging_refusals`) wait on no new open question once
  placed; the optional per-check `"offer"` manifest override remains owned by
  [`OQ-OCH1`](../design/tillr-offer-checks.md#OQ-OCH1).

- **When the plan step is skipped, and what a split proposal with overlapping write pieces does**
  ([design](../design/plan-step-skip-and-overlapping-pieces.md)). Listed here unplaced until the
  owner sets its roadmap order above, and settled under designer's decisions
  [`D-PS1`](../design/plan-step-skip-and-overlapping-pieces.md#D-PS1) through
  [`D-PS3`](../design/plan-step-skip-and-overlapping-pieces.md#D-PS3) from a 2026-12-01 operator
  request (which the owner may overturn). Three slices (pinning `item-part-*` to `single-worker@v1`
  with exact-file static path claims, retiring `needs-companion-plan-slice` while extending
  `companionPlanCurrent` to hold zero-question `DECIDED` designs on `waits-on-pieces` once planned,
  and refusing overlapping `build-pieces@v1` proposals in `settleProposal` as
  `proposal-overlapping-write-scope` so `planned-build@v1` runs `work` as one `build`) wait on no
  open question once placed.

- **Started-item step dispatch order and pass-over recording**
  ([design](../design/started-item-step-dispatch-order.md)). Listed here unplaced until the owner
  sets its roadmap order above. Explains from the planner code and 2026-11-29 to 2026-11-30 store
  forensics why ready `work` steps waited 188 to 342 minutes while other items started first steps;
  proposes dispatching dispatchable ready later steps ahead of unstarted first steps within the
  same priority class ([`D-SSD1`](../design/started-item-step-dispatch-order.md#D-SSD1)) alongside
  transition-only pass-over recording ([`D-SSD2`](../design/started-item-step-dispatch-order.md#D-SSD2),
  [`D-SSD3`](../design/started-item-step-dispatch-order.md#D-SSD3)). Slices `S1` and `S2`
  (transition-only `drain.ready-step-held` recording and `tillr-view why` surfacing) wait on no
  open question once placed; slice `S3` (started-item precedence across owner rank) waits on
  [`OQ-SSD1`](../design/started-item-step-dispatch-order.md#OQ-SSD1) and optional slice `S4`
  (capping new `classify`/`plan` first steps during `build` backend window closures) waits on
  [`OQ-SSD2`](../design/started-item-step-dispatch-order.md#OQ-SSD2).

- **Preventing alert fatigue in `tillr-watch`: episode deduplication, fix-linked quiet periods, and resolved-history wake suppression**
  ([design](../design/tillr-watch/alert-dedup-and-reminder-lifecycle.md)). Listed here unplaced
  until the owner sets its roadmap order above, and settled under designer's decisions
  [`D-TW-AF1`](../design/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1) through
  [`D-TW-AF5`](../design/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) from a
  2026-12-01 operator request (which the owner may overturn). Slices `B1` (reusing the latest
  resolved unsettled episode per `(rule_id, subject_key)` in place with `occurrence_count`) and
  `B3` (excluding `state = 'resolved'` from `UnsettledReminders`, coalescing live reminders per
  owner via `last_reminder_batch_at`, and splitting `live_unsettled` from `historical_unsettled`
  in `status` and `tillr drain why`) wait on no open question once placed; slice `B2` (item-linked
  quiet periods with immediate re-wake on block, stall, close, or post-landing recurrence) waits on
  [`OQ-TWAF1`](../design/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1), and archival
  in slice `B4` waits on
  [`OQ-TWAF2`](../design/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF2).

- **Load-invariant test-budget targets and machine-readable slowness profiling**
  ([design](../design/load-invariant-test-budgets-and-slowness-profiling.md)). Listed here unplaced
  until the owner sets its roadmap order above, and settled under designer's decisions
  [`D-TB1`](../design/load-invariant-test-budgets-and-slowness-profiling.md#D-TB1) through
  [`D-TB6`](../design/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) from a
  2026-12-01 operator request (which the owner may overturn). Evaluates kernel process-tree CPU
  accounting (`perf_event_open`, cgroup v2 `cpu.stat`, `/proc` fallback) and structural proxies
  (explicit sleeps, redundant `go build` subprocesses, serial vs. parallel tests), specifies
  repo-configurable `test_budgets` in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json),
  defines `gate.slowness-profile.json` and `tillr-trace slow` (with `tillr-view` as a thin view),
  and separates load-invariant candidate gate pressure from deduplicated `slow-check-<slug>` drift
  maintenance filing. Slices `TB-B1` through `TB-B3` (CPU timing propagation, cgroup v2 `cpu.stat`,
  `gate.slowness-profile.json`, `tillr-trace slow`, and `tillr-view` projection) wait on no open
  question once placed; `TB-B4` (policy parsing and pre-merge checks), `TB-B5` (drift maintenance
  filing), and `TB-B6` (repo baseline and initial targets) wait on
  [`OQ-TB1`](../design/load-invariant-test-budgets-and-slowness-profiling.md#OQ-TB1) through
  [`OQ-TB4`](../design/load-invariant-test-budgets-and-slowness-profiling.md#OQ-TB4).

- **Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof**
  ([design](../design/per-check-targeted-green.md)). Listed here unplaced until the owner sets its
  roadmap order above, and settled under designer's decisions `D-TG1` through `D-TG7` (which the
  owner may overturn) alongside verbatim 2026-12-01 owner direction to scope red/green to predicted
  or actual file scope and keep `red_cap` disabled by default for now. Replaces global binary
  red/green blocking with a language-agnostic per-check watermark ledger (`check-watermarks.json`),
  scopes optional `red_cap` to overlapping check scopes, reorders trunk fixer verification to run
  targeted checks first and fail fast with a language-agnostic runner hint protocol, and keeps
  `refs/tillr/green` as a derived global summary. Slices `TG-B1`, `TG-B2`, `TG-B4`, and `TG-B5`
  wait on no open question once placed; `TG-B3`, `TG-B6`, and any change to `D-GR5` binary builds
  wait on [`OQ-TG1`](../design/per-check-targeted-green.md#OQ-TG1) through
  [`OQ-TG4`](../design/per-check-targeted-green.md#OQ-TG4).

## What this page does not cover

- **What is built.** The references under [`docs/reference/`](../reference/) and each module's
  README describe it; [the design status table](./design-status.md) lists every design.
- **Which item runs next.** That is the queue's answer, from `tillr-view waiting`.
