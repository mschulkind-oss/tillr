---
title: "Replay drain failures with deterministic simulation"
status: in-review
stage: DESIGN
next: "Review the proposed replay boundary and evidence standard before planning the build."
tags: [tillr, correctness]
---

# Replay drain failures with deterministic simulation

**Status:** 2026-12-14. Proposal for [reliability campaign B5 and B6](../tasks/reliability-campaign.md), pending owner approval. The shared driver does not exist yet.

A child process lands a change and exits before the drain settles the item. The next loop
must finish the item without publishing it again. Can we replay that interruption, change
which participant goes next, and distinguish a stranded item from a legitimate wait?

**Proposal:** Share a test driver that replays an ordered list of actions at boundaries the
tests can control. Use the real planner, temporary store and settlement paths with
[scripted workers](./tillr-scripted-fakes.md). Each scenario supplies its own effects and
checks. Keep Git out of the driver and the Core checks.

Separate handwritten tests cost less initially but give the fuzzer no common way to vary
or reduce a schedule. A virtual operating system would control more interleavings at the
cost of replacing the process death and filesystem behavior we need to observe. The
proposed driver trades that breadth for reproducible decisions at a few named boundaries.

## Start where the effect survives the interruption

1. **Git, uninterrupted and resumed.** Follow the [receipt restart test](../../tools/tillr-drain/drain/resume_settlement_test.go).
   Both variants start from a controlled fixture that removes the workflow before dispatch.
   The uninterrupted variant is not proof that the default planner produces that history.
   Run the scripted command directly or interrupt the first segment, examine it and resume
   the same run. Check that only the second route records examination and resume before
   candidate readiness and gating. Supply passing gate evidence bound to the candidate;
   this does not test the gate suite. Demonstrate a production path before counting a
   controlled starting state as reachable in generated production histories. Recovery
   observations after setup retain their stated scope.
2. Have a real child claim the candidate, run the lander and exit after the receipt commits
   but before settlement. Verify that the dead examiner and lane still identify the right
   process and run. Replace the loop on the same store and repository. Reap the examiner,
   verify pending eligibility and reconcile. The item must still be queued without a verdict.
3. Run the replacement's landing scan and consume its completion. Reconcile again. Require
   one landing row, one publication event, one verdict, a landed item and a released lane.
   Check the receipt against the unchanged post-publication tip and its tree. Require the
   landed tree to match the candidate tree only in this isolated case: [concurrent landing can change the tree](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch).
   This exercises selected coordinator steps, not the entire startup path or a crash before
   the receipt.

**Non-Git counterpart.** In the [hook restart test](../../tools/tillr-drain/drain/hook_completion_test.go),
let the real completion call record the confirmed move, then interrupt its return with
cancellation. Restart through `Loop.Run` on the same store. Require the same reason and
reference to evidence, one confirmed update, one examination end and no candidate-ready
event. Preserve this fixture's single hook call check. Cancellation does not demonstrate
process death, and this case makes no general promise about how often a hook runs.

## A schedule controls turns, not the operating system

The driver alone advances the schedule and records the trace. A pure selector takes the
last observation and lists legal actions in stable order. Legality follows the scenario's
physical preconditions, independent of the defense under test. For example, a collector
may **attempt** cleanup while a checkout is protected. Production code must refuse it.

The scenario adapter executes one action against isolated fixtures. Production operations
own the state changes after setup. At a named barrier the adapter waits for a specific
observation, such as a child exit or a queued completion, before returning control. An
operation paused at a barrier can overlap another action until the schedule releases it.
Use no sleeps to pick winners. Tear down children and temporary resources on every exit.

- **Delivery:** Read committed events in [store sequence order](../../tools/tillr/store/read.go)
  after the last cursor. Record commit, wake delivery and [completion consumption](../../tools/tillr-drain/drain/completion_handoff.go)
  separately. In controlled cases disable automatic relay wakes and explicitly release a
  pending signal or let the reader scan. Delaying a wake never hides committed data from
  a scan. Only offer delivery choices the adapter can actually intercept.
- **Time:** Advance injected `Now` and [stepped fallback ticks](../../tools/tillr-drain/drain/trigger_notify_test.go)
  only by recorded actions. Real timers, relay jitter, goroutine scheduling, SQLite locks,
  process liveness, Git and filesystem effects remain outside that clock. Keep live
  integration tests for those effects. A wall-clock watchdog bounds the test process;
  expiry alone cannot establish a product stall.

## Save the actions that actually ran

Keep a versioned case with its fixture version and starting inputs, actor aliases, fault
boundaries, bounds, ordered actions with arguments and expected checks. Record the source
revision, environment and tool versions, corpus identity, generator version and seed or
input bytes alongside each run. **Replay uses the resolved actions**, even if a newer
generator would choose differently.

At each turn record the observed barrier, ordered relevant events, ownership, durable
effects, planner decision and check result. Keep raw diagnostics. For comparison map fresh
IDs and PIDs to stable roles, preserve identity relationships and event order, and check
actual Git identities within each run before comparing their relationships across runs.
Ignore incidental timestamps and temporary paths, not logical time or duplicate events.

On the same revision and fixture, require the same projected trace and outcome, including
the first failing assertion and turn. Stop at the first divergence. Never substitute a
newly enabled action. An unsupported case, missing observation or uncontrolled divergence
leaves replay unverified. Report setup and driver failures separately from observed product
violations. Neither counts as a pass. On a repaired revision compare against the intended
invariants and record where behavior changed; retain the original failure trace.

## Check safety every turn and progress after faults stop

**Safety:** Match each durable effect to its item and run. Check ownership at the effect,
reject stale releases of a successor's lease, preserve pending evidence across planning,
and reject duplicate publication or settlement. Check adapter-specific receipts at the
boundaries above. If a required planner observation is missing, report incomplete evidence;
never skip the item because the planner omitted it.

**Progress:** Before the run, set a recovery bound in rounds for each case. After the last
fault, release withheld deliveries, advance controlled deadlines and give each eligible
participant one turn per round in stable order. New entrants join the next round. Assume
healthy dependencies and terminating scripted commands. Record turns and unmet assumptions.
If the driver cannot provide those conditions, report incomplete evidence.

Within the bound, every item must reach its specified outcome or a wait the case allows
with durable cause and a named participant who can actually act. The receipt cases require
completion. An owner question can justify a wait until answered. A repeated action alone
is not a failure: a contended dispatch may correctly defer, then succeed on the next pass.
Fail if there is no move or valid wait, the named mover cannot act, or the required outcome
or allowed wait remains absent when the recovery bound expires under the stated assumptions.
Check safety violations immediately. The bound measures this schedule only. It sets no
production retry or lease policy.

**Next schedules:** Exercise both orders of dispatch and destructive collection. Protect
active and pending checkouts, allow unrelated cleanup and require collection after protection
ends. Race an [owner hold](../../tools/tillr-drain/drain/amendment_test.go) with auxiliary
review at planning and claim time, including completion handoff and a candidate without a
workflow. Replan while held: preserve the candidate, prohibit unauthorized dispatch or
judgment and allow legitimate settlement. Supply the owner answer and require eligible
work to advance.

## Fuzz external inputs separately from legal schedules

- **Inputs** can start independently. Mutate event and report bytes, validation fields and
  identity bindings. Check decoded meaning on acceptance and unchanged durable state on
  rejection. Keep malformed inputs out of the internal scheduler.
- **Schedules** start after fixed replay works. Seed from the historical cases. Map bytes
  to choices among enabled actions, including restart, competing claims, cleanup and
  delayed, duplicate or stale delivery of previously produced evidence. Never fabricate
  impossible store histories. Stop generation at input exhaustion or the step limit, then
  run the recovery rounds. Preserve a no-move state for the progress check.

Save the original failure before reducing it. Delete action ranges, then simplify arguments
and fault choices. Replay each candidate from a fresh fixture; keep only legal reductions
that reach the same boundary and fail the same assertion for the same reason. Retain the
original and reduced cases through diagnosis. A green rerun does not erase a failure.

## What counts as evidence

Keep fixtures and minimized regressions in the repository. Run fixed cases in normal local
and CI checks. For each historical defect show the failing and repaired outcomes. Independently
remove a relevant defense, such as the owner check before auxiliary review, and require the
corresponding safety assertion to fail. Report a surviving mutation or unrelated failure as
a gap in the evidence.

Run fresh exploration separately. Declare the starting corpus, environment, assertions,
actors, maximum steps, injected faults, recovery rounds and execution or time budget before
starting. Archive the run manifest, corpus additions and failures for review; promote
confirmed defects to permanent cases. Report actual runs, boundaries reached, exclusions and
failures by kind. A clean result applies only to that search. This proposal neither makes
fresh exploration a CI gate nor proves recovery under every interleaving.

## Approval before build planning

1. 💬 **OQ-DST1: Use controlled replay boundaries for the first shared harness?**

   We have real recovery tests with fixed interruption points. We need generated variations
   without replacing the operating-system behavior those tests observe.

   - **A: Controlled replay driver.** Share named action boundaries and observations, retain
     real process/Git tests, and report uncontrolled behavior outside the evidence scope.
   - **B: Broader virtual scheduler first.** Control more timing before sharing the tests;
     defer the first replay slice and validate the simulated effects against real ones.

   <!-- vantage: question id=OQ-DST1 leaning="A: Controlled replay driver, with explicit evidence limits and retained integration tests." -->

   _Leaning:_ A: Controlled replay driver, with explicit evidence limits and retained integration tests.

   **Answer:**
   > Pending owner approval.

The [plan seed](./drain-deterministic-simulation-plan.md) holds notes for after approval.
