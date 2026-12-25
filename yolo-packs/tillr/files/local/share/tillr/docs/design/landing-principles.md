---
title: "Landing principles - the durable rulings, and what enforces each"
status: accepted
stage: CURRENT
tags: [tillr, landing, principles, rulings, library]
summary: "Eighteen landing principles, each with the measurement it rests on, what enforces it, what does not, and the program it binds. A principle whose enforcement line says 'nothing' is a stated intent, not a rule."
---

# Landing principles

> **Delivered copy.** This is `docs/design/landing-principles.md` from this repository at commit `dff5efbf7e` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/landing-principles.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

This is the library, not another ruling. Each entry is one durable principle, the measurement it
rests on, **what enforces it**, what is not enforced, and a scope line naming the program it binds.
A principle with nothing on the enforcement line is a stated intent; saying so keeps this file from
reading as a description of the machinery.

Read this to check a proposed change against what is settled.

## Scope: which lander a principle binds

The tree has one lander: [`tools/tillr-land`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-land/). It is the only program that
moves the trunk ref for a candidate. A scope line takes one of three shapes:

- **`the landing transaction`** - the single publish path, `tools/tillr-land`.
- **`not lander-scoped`** - the principle binds the dispatch side, `tillr-drain` and `tillr-loop`,
  and says nothing about the lander.
- **a named program** - the entry binds that program and no other.

---

## 1. A refusal must be a verdict

Anything that records a candidate as failed must be able to name what **the candidate** did wrong. If
it cannot, it is a statement about the machinery, and it must not consume the candidate's standing,
park it, or hold it out of the queue.

*Basis:* in one day's landing records, 53 of 53 refusals carried a cause meaning "the gate has no
opinion", and none was a gate verdict: each was a patch-id mismatch, a git error or a regeneration
failure.

*Enforced by:* [`tools/tillr-land`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-land/). No refusal reason means "unverified":
`Reasons()` in [`landing.go`](../../tillr-land/land/landing.go) is a closed set
(`verdict-mismatch`, `verdict-failed`, `verdict-error`, `trunk-worktree-uncommitted`,
`patch-rewind`, `patch-at-head`, `item-not-landable`, `trunk-rewritten`, `already-on-trunk`,
`unchanged-tree`),
pinned by `TestTheRefusalReasonsAreTheRegisteredSet` in
[`conformance_test.go`](../../tillr-land/land/conformance_test.go). `squash-conflict`
(`ResultSquashConflict`) is its own outcome, not a refusal. Refusals that are not about the
candidate (`verdict-error`, `trunk-worktree-uncommitted`, `trunk-rewritten`, `already-on-trunk`)
leave the verdict standing and pin `refs/tillr/runs/<run_id>` at the head. On the dispatch side,
`trunk-rewritten` and `red-cap` are holds that retain the already-gated candidate rather than
failing it.

*Scope:* **the landing transaction.**

## 2. Re-application preserves the change, not the patch

When a candidate is re-applied onto a newer base, the resulting **diff** is expected to differ. A
check that demands the patch survive measures the base, not the author, and its failure rate rises
with how busy the trunk is.

*Basis:* a patch-identity check refused one candidate for a day because seven commits landed in the
directory it changed after its branch point, and recorded two different replayed patch-ids for its
one authored diff in a single pass.

*Enforced by:* `Trunk.Squash` in [`trunk.go`](../../tillr-land/land/trunk.go) three-way merges
the candidate's `base..head` change onto the current tip
(`git merge-tree --write-tree --merge-base=<base> <trunk> <head>` plus `git commit-tree`) and never
compares patch identity. A `landed_tree` that differs from `gated_tree` on `landings` is the normal
outcome of a concurrent landing.

*Scope:* **the landing transaction.** [Section 3](#3-gate-what-will-be-the-tip-once) is the same
mechanism from the throughput side.

## 3. Gate what will be the tip, once

The gate runs once. If the trunk moves during a gate, the already-gated change is re-applied onto
the new tip and **landed without a second gate**, so throughput does not depend on the rate of
incoming change. Lanes run independently, landings must outpace them at ten lanes and again at
twenty, and nothing a landing waits for may be shared between lanes except the squash itself
(owner ruling [`D-GR2`](../reference/gate.md#D-GR2), 2026-11-15).

*Basis:* re-gating on every trunk move makes landing a function of everyone else's velocity - the
inverted polarity of principle 2. The owner's stated model is a protected branch that does not
require candidates to be up to date before they merge, paired with the 2026-11-15 ruling
[`D-GR2`](../reference/gate.md#D-GR2) that landings must outpace independent lanes at ten lanes
and again at twenty.

*Enforced by:* [`tools/tillr-land`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-land/) and [`tillr-drain`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/).
The gate runs outside `land.lock`, and sibling gates enter without waiting on an in-flight gate.
Under the lock, `Land` ([`landing.go`](../../tillr-land/land/landing.go)) calls `Trunk.Squash`
to merge `base..head` onto `trunkBefore` through plumbing with no working tree, commits with the
scope-checked `LandingIdentity` and the head's own message, and `Trunk.Move` advances the trunk
guarded against `trunkBefore`. A landed commit carries no `Tillr-Item:` trailer
([queue persistence](../reference/tillr-queue-persistence.md#landing-receipts-without-commit-trailers)).
`Land` records the outcome in the `landings` table with both trees: `gated_tree` is the head's tree
the verdict bound, `landed_tree` is the tree the trunk published.

- **A squash that conflicts** is recorded with `result = "squash-conflict"` and `conflict_paths`,
  and pins the head: never landed and never re-gated, because the conflict is about the candidate.
- **A change the trunk already holds** is refused as `already-on-trunk`
  ([Section 10](#10-supersession-is-a-verdict-not-a-stall)).
- **A retry after a crash** between the trunk move and the receipt does not publish again: the
  lander points `refs/tillr/landed/<run_id>` at the squash commit before the move, and a retry that
  finds it in the trunk's history records it. This is not a general once-only guarantee; the
  [lander README](../../tillr-land/README.md#state-invariants) states the cases.
- **Fork delivery branches** are not the trunk: the lander publishes the exact built fork head
  ([fork delivery](../../tillr-land/README.md)).

Pinned by `TestAMovedTrunkSquashesTheChangeOntoTheNewTip` and
`TestASquashConflictIsRecordedAndPinsTheHead` in
[`main_test.go`](../../tillr-land/main_test.go), and at ten and twenty concurrent lanes by
`TestTenLanesLandWithoutWaitingOnEachOther` and `TestTwentyLanesLandWithoutWaitingOnEachOther` in
[`scale_test.go`](../../tillr-drain/drain/scale_test.go) (every sibling lands while the
first lane's gate stays held open).

*Not enforced:* the scale tests enter at the candidate-examination seam with fixture gates and
assert no wall-clock rate ([the gate check rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-check-rules.md#a-check-asserts-what-was-recorded-never-elapsed-time));
whether landings outpace real workers at ten and twenty lanes is observed from recorded gate and
landing timings rather than gated by a test.

*Scope:* **the landing transaction and the drain.**

## 4. Every outcome is state-changing

A pass may not return a candidate to the queue in the same state, against the same tip, with the
same authored tip. Every outcome is landed, exited, judged, or blocked by an open item. A repeat is
a defect by definition.

*Basis:* one candidate was isolated four times in a day with the same reason and detail.

*Enforced by:* nothing as a whole. The acceptance test is a drain cycle with zero repeated
`(candidate, tip, reason)` isolations; the repeat detection of
[Section 6](#6-a-budget-escalates-it-does-not-loop) covers worker and design endings.

*Scope:* **not lander-scoped.**

## 5. Only verdicts charge

Parks, provider failures, no-candidate lanes and machinery faults never consume an item's standing.
The rule holds without a counter: a worker's ending is never counted, and numeric repair thresholds
are rejected (owner ruling `D-JL10`, 2026-11-17, in
[`tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10)).

*Basis:* ten candidates sat with spent attempt budgets and none had a judged repair tree; four had
spent the whole budget on provider failures.

*Enforced by:* [`tillr-drain`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/). A refused run, a run with no commit, a
fence escape, a refused landing and a squash conflict
[return to the worker](../../tillr-drain/README.md#a-refused-run-goes-back-to-its-worker) with
their evidence, uncounted (`TestAFailedCandidateGoesBackToItsWorkerUntilItRepeats` in
[`loop_test.go`](../../tillr-drain/drain/loop_test.go)). An infrastructure failure closes that
backend and walks to the next open one
([recorded backend availability](../../tillr-drain/README.md#recorded-backend-availability)).

*Scope:* **not lander-scoped.** The lander writes `landings` and keeps no attempt counter.

## 6. A budget escalates, it does not loop

Work that keeps failing escalates; it never stalls silently and never loops. Escalation is triggered
by an **identical repeat** or an explicit **named obstacle**, not by a number of attempts: neither
worker runs nor design runs have numeric attempt thresholds (owner rulings `D-JL9` and `D-JL10`,
2026-11-17, in the
[judge and lifecycle decision ledger](../reference/tillr-judge-and-lifecycle.md#decision-ledger)),
except where the owner has explicitly narrowed that rule - including the per-item retry circuit
breaker of [`OQ-QB5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls.md#OQ-QB5) (2026-12-07) and the
3-refusal retry circuit breaker with cumulative refusal history on `split-closing-extend`
([`OQ-SP3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#OQ-SP3), 2026-12-18; mechanism [`D-SP20`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#D-SP20)).

*Enforced by:* [`tillr-drain`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/). A refused worker run returns to its worker
until an ending repeats an earlier ending of the same producer, cause and normalized evidence
(`repeatedEnding` in [`returned.go`](../../tillr-drain/drain/returned.go)), or until the worker
reports a named obstacle. Either routes to the `design` seat. The owner is reached only by a design
run's `NEXT-ACTOR: owner` objection or a repeated non-gate design ending (`designRepeatOf` in
[`design_repeat.go`](../../tillr-drain/drain/design_repeat.go);
`TestBlockedReportRoutesOnceToDesignThenOwner`). No authority below the owner grants an exception or
answers an owner question.

*Not enforced:* the four-rung dispatch and exceptions ledger of
[the escalation ladder](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md).

*Scope:* **not lander-scoped.** The lander records `squash-conflict` or a refusal; routing is the
dispatch side's.

## 7. A surface that hides parked work is a false report

The queue surface must show what is **not** moving, not only what is. A candidate held out of the
pass is visible as held, with the reason, on the surface used to judge the queue's health.

*Basis:* a queue surface drew parked candidates under a "rejected" heading; twelve of fifteen
entries read as refused work when nothing had judged most of them.

*Enforced by:* [`tools/tillr-view`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-view/) and
[`holdrules.go`](../../tillr-drain/holdrules/holdrules.go). `tillr-view waiting`
[reports why each unlanded item is not moving](../../tillr-view/README.md#why-each-unlanded-item-is-not-moving),
with its next actor and required action. Every exported drain hold reason must have a display rule
(`TestEveryReasonConstantHasAHoldRule` in
[`hold_rules_test.go`](../../tillr-drain/hold_rules_test.go)), and every rule renders
with a class, reason and mover (`TestWaitingEveryDrainReasonHasARule` in
[`waiting_internal_test.go`](../../tillr-view/waiting_internal_test.go)).

*Scope:* **not lander-scoped.** The lander keeps no candidate queue.

## 8. A gate that cannot answer must say which

"Could not run" and "ran and said no" are different facts and must not share a class. A suite that
crashes, stalls or produces no extractable verdict means the gate's own integrity is unknown; a
suite that names failing assertions is a verdict about the tree, and routes like one.

"Times out" means stopped making progress, never ran longer than expected (owner ruling
[`D-GR15`](../reference/gate.md#why-its-this-way), 2026-11-17). A time limit on a check is a target
that is measured and reported. A check still making progress is not stopped because a clock passed.

*Basis:* a single stale assertion in the gate's own test suite was reported as "not verified"
rather than as a verdict, so a whole batch was refused instead of the offender being isolated.

*Enforced by:* [`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/). A check that could not run and a check
that failed are separate outcomes with separate exit codes. The progress observer in
[`watchdog.go`](../../tillr-gate/watchdog.go) produces `stalled` when a check shows neither
output nor CPU progress ([budgets and the stall watchdog](../reference/gate.md#budgets-and-the-stall-watchdog)).
The drain retains a first stall as `gate-stall-rerun` and holds a second on the same head tree as
`gate-stalled`. The lander refuses a verdict whose result is `error` with `ReasonVerdictError`,
never as a failure of the candidate.

*Scope:* **the landing transaction** and the gate.

## 9. Fix the machinery; never hand-carry the work

When the queue cannot land a candidate for a reason that is not about the candidate, the answer is a
deduplicated repair item, not a landing by hand past the queue's own proof. A hand-carried landing
leaves the machinery broken for the next candidate.

*Enforced by:* nothing. The owner has ruled that no excepted landing is available while a machinery
item is open.

*Scope:* **not lander-scoped.** It governs the operator and the drain.

## 10. Supersession is a verdict, not a stall

Work whose change is already on the trunk exits the queue on that finding. "Already present" is a
result, not a state to wait in.

*Enforced by:* the lander and the drain. When the trunk already holds the candidate's change, the
three-way merge answers the tip's own tree; `Trunk.SquashWithMessage` answers an empty squash with
no commit, and `Land` records `result = "refused"`, `reason = "already-on-trunk"` and moves nothing
(`TestAnEmptySquashIsRefusedAsAlreadyOnTrunk` in
[`idempotent_test.go`](../../tillr-land/idempotent_test.go)). `tillr-drain` gives that refusal
its own branch (`settleAlreadyOnTrunk` in
[`already_on_trunk.go`](../../tillr-drain/drain/already_on_trunk.go)): it records the passing
verdict, moves the item to `resolved-elsewhere`, and releases the lane. The item is never held as
`land-refused`.

*Scope:* **the landing transaction and the drain.** The lander's `patch-at-head` and `patch-rewind`
refusals concern `refs/heads/patch/*` delivery branches, not this case.

## 11. A failure is diagnosed, not waited out

No mechanism may re-run work, or hold work for later re-running, on the ground that time has passed.
A retry, a retry budget, a cooldown and a bench-with-expiry are one mechanism in four spellings.
Work is re-admitted only against a **named change**: an input the failure implicated has changed and
the change is verified, or the failure itself stated a clearing condition (a `Retry-After`, a quota
reset) and that condition was checked. A failure that cannot name a clearing condition is diagnosed
before anything it blocks runs again. Determinism is established by observation: the same failure
repeats under unchanged inputs, or strikes items that share nothing but the machinery. The test for
any proposed failure mechanism is one question: *what will be different on the next run, and how
will the system know?* A mechanism whose answer is "time passed" is refused.

*Basis:* a persisted 30-minute cooldown benched 55 items behind a model identifier that could not
resolve; a re-admitted item failed again within eight seconds on the same configuration error, and
383 of 1,083 child logs carried that one error.

*Enforced by:* partly; no test asserts the principle as a whole. `tillr-drain` does not hold a
refused worker run: it returns the refusal to the worker with its evidence, and nothing in that path
waits on a clock. An ending whose producer, cause and normalized evidence equal an earlier ending of
the item goes to the design seat with both records (`repeatedEnding`); a squash conflict repeats
only when its paths and normalized hunks match (`conflictEndingKey`). A repeated design ending goes
to the owner (`designRepeatOf`). A named change is an event that names the item: an operator's
retry, a design answer, or the recovery of a killed run. Infrastructure failures are handled by
[recorded backend availability](../../tillr-drain/README.md#recorded-backend-availability).

*Not enforced:* the failure fingerprint store, the fleet trip and the drain's own probes specified
in [the failure-diagnosis design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-failure-diagnosis.md).

*Scope:* **not lander-scoped.** The lander dispatches no lanes and keeps no retry state.

## 12. A principle cites the measurement that produced it

Every entry here states the measurement or ruling that made it non-negotiable. A principle without
one is a preference, and preferences lose to whatever is convenient on the day.

*Enforced by:* this file's shape. An entry with no basis or no enforcement line is visibly
incomplete.

*Scope:* **not lander-scoped.** The scope line is part of the shape: an entry that does not say
which program it binds is as incomplete as one with no measurement.

## 13. A held state names a mover that can still act

A state that holds work out of the queue must name the act that will next change it, and that act
must be one that can still happen. A mover that cannot act - a repair lane that does not exist, a
session that is gone, a person nobody asked - is a hold with no exit. When the named mover cannot
act, the state either installs one that can or hands the work to a state whose mover can, and the
surfaces say which.

*Basis:* ten items sat in progress for 15 to 22 hours behind a mover naming a repair lane that did
not exist; in a later measurement, five of seven design conflicts awaited a design run that had
already ended.

*Enforced by:* `tillr-drain`, hold by hold:

- **A claim whose run never launched** is released and its item dispatched again
  (`releaseUnlaunchedClaims` in
  [`unlaunched_claim.go`](../../tillr-drain/drain/unlaunched_claim.go)).
- **A design conflict awaiting an ended design run** is raised again for the design seat by how the
  run ended, never by a count
  ([judge and lifecycle design, Section 4.3](../reference/tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9);
  `settleUnansweredDesignRuns` in
  [`design_unanswered.go`](../../tillr-drain/drain/design_unanswered.go)).
- **An interrupted triage run** is triaged again rather than sent to the owner
  (`TestAnInterruptedTriageRunIsTriagedAgainNotSentToTheOwner`).
- **A lane with uncommitted files** under a pinned candidate is refused for that lane alone as
  `lane-holds-uncommitted-work` (`ReasonLaneUncommittedWork` in
  [`lane_rotation.go`](../../tillr-drain/drain/lane_rotation.go)).
- **A committed design answer** is read by its block's id and section; a hold that misread it is
  raised again (`settleMisreadDesignAnswers` in
  [`design_answer.go`](../../tillr-drain/drain/design_answer.go)).
- **An owner hold over a design run's objection** has an owner's command,
  `tillr drain retry --item <id> --run <design run>`. Every retry refusal names the command that
  would be accepted, or says none exists and who moves (`authorizeDesignRetry` in
  [`design_retry.go`](../../tillr-drain/drain/design_retry.go);
  `TestEveryRetryRefusalNamesTheAcceptedCommandOrTheMover`).

*Not enforced:* the gate's trunk-already-red replay cannot judge a fast-gate check id, so a design
run refused for the trunk's sake returns to the design seat until the trunk is fixed. The remaining
drain-side work is under
[`D-JL14`](../reference/tillr-judge-and-lifecycle.md#47-offered-commits-own-candidate-lanes-unlaunched-claims-and-named-hold-movers-d-jl14).

*Scope:* **not lander-scoped.** This is the held-state half of
[Section 11](#11-a-failure-is-diagnosed-not-waited-out): that section forbids waiting on time, this
one forbids waiting on an actor that is not there.

## 14. Convict a run on what it did, not on what happened while it ran

A run is convicted only on evidence that the run itself made the change. A movement that merely
happened inside the run's window - a worktree added or removed, a branch, a tag, a fetch, a stash, a
hand commit, an operator's pin - can be the owner's or another agent's. It is recorded as
information and never holds an item or stops the loop. Owner ruling, 2026-11-17: ordinary git use
and ad hoc commits must not break the drain.

*Basis:* two runs that made no edits were held for a boundary violation whose cause was the loop's
own rolling checkout appearing during their window.

*Enforced by:* `CompareRunObserved` in
[`boundary.go`](../../tillr-drain/internal/boundary/boundary.go). It convicts a write into a watched, idle
sibling lane worktree, and the run's own lane worktree going away. It only observes a rogue ref
inside tillr's namespaces, any other worktree's registration, and a main-checkout branch switch;
observations go on the run's `boundary.check` event and the check stays clean. The
[common deny-list](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#51-the-work-and-its-statement) refuses a candidate whose
committed change touches protected paths or item declarations. Pinned by
`TestOrdinaryGitUseDuringARunNeverConvictsIt`. For a hand-made commit on the trunk
([`D-VO21`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#D-VO21)), `HeavyRunner.RunAttempt` in
[`heavy.go`](../../tillr-drain/heavyrun/heavy.go) judges the tree at the tip and advances
`refs/tillr/green` when checks pass, `Loop.pushTipOnce` in
[`remote_sync.go`](../../tillr-drain/drain/remote_sync.go) pushes without withholding, and
each commit with no `landings` record is recorded once as a `drain.unrecorded-trunk-commit` event
that holds no item, stops no proof, and raises no alarm. Pinned by
`TestHandMadeTrunkCommitStillProvesGreen` in
[`heavy_loop_test.go`](../../tillr-drain/drain/heavy_loop_test.go).

*Not enforced:* a worker whose only escape lies outside the lanes is not stopped. A rogue ref or a
stray worktree is named for an operator, and nothing acts on it.

*Scope:* **not lander-scoped.** The lander never convicts a run; the trunk proof and the push are
the loop's.

## 15. Land the smallest functional change

A change lands as the smallest functional change possible, as a human engineer would land it. Part
of a design or a request may land alone, and that is the healthier outcome: a small change is easier
to review and test, and the work moves faster (owner ruling, 2026-11-21).

Two consequences follow. A change is not held back because a named case of its request is unmet: the
case follows as its own change. And "functional" limits "smallest": what lands works alone and
leaves the trunk no worse.

*Basis:* across 1,049 recorded landings the median changed 2 files and added 75 lines; of 95 landed
planned-build items, the 19 above the 95th percentile in size averaged 3.3 verifier refusals and the
other 76 averaged 1.1.

*Enforced by:* partly. The design seat can divide a request into parts that are filed as their own
items (`tillr drain split`, `FileSplit` in
[`split.go`](../../tillr-item/item/split.go)).

*Not enforced:* nothing reads the size of a request, a plan or a candidate; a verifier still refuses
a whole candidate for one unmet case; and landing the accepted part of an oversized candidate, as
[the split design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md) specifies, is not built. Beyond the split statement this
entry binds whoever files a request, writes a design or plans a build.

*Scope:* **not lander-scoped.** The lander lands one squashed commit per item whatever its size.

## 16. What the operator can settle is settled inside tillr

A problem the operating agent could solve without the owner does not go to the operating agent. It
goes to a similarly responsible agent, process or item inside tillr, which is given the evidence the
operating agent would have had to read (owner ruling, 2026-11-21). The operating agent is the
foreground session that watches the drain and acts as operator.

Two consequences follow. The operator is not a mover for any hold: a hold only the operator can end
waits for a check-in, which by
[Section 13](#13-a-held-state-names-a-mover-that-can-still-act) is a mover that cannot act when the
session is gone. And the test for reaching the owner is whether the decision is the owner's, never
whether a seat inside tillr failed or took long.

*Basis:* in one day the store recorded 34 items closed or set to landed by the operator; 30 of them
were settled without any word from the owner, and one of the hand finishes was wrong.

*Enforced by:* nothing as a whole. The drain releases a wait when its blocker lands and releases a
trunk obstacle when the named checks are green.

*Not enforced:* `tooling` and `seat` obstacles on a filed request name the operator as mover
(`rg -n 'Mover = "operator"' tools/tillr-drain/obstacles/read.go` finds three assignments), and an
item is closed or set to landed on a reason typed by hand.
[The design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md) names the seat or process that takes each kind of
hand action.

*Scope:* **not lander-scoped.** The lander holds no item and asks no one.

## 17. Disable a flaky check, file its repair, and count it neither green nor blocking

Under the owner's 2026-11-28 rulings ([`OQ-TPF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1),
[`OQ-TPF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF2),
[`OQ-TPF3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF3), amending `D-GR21` of 2026-11-21 in
[the gate reference](../reference/gate.md#a-contradicted-check-is-disabled)), a test that fails
once in the trunk proof was disabled at once without rerun.

**Amended 2026-12-03** ([operating rulings §3.1](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)):
Overnight evidence (2026-12-02/03) showed that unconditional single-failure disabling combined with
after-merge-only Go testing let a single regression disable 100+ tests and spawn 52 duplicate fixers
while advancing `refs/tillr/green`. Going forward: (1) changed-package unit/integration tests within
the repository's pre-gate CPU budget run **pre-merge**, (2) **flakes are identified by judgment** -
inspecting the failing test against the change at hand to determine that the change could not
reasonably be responsible, just as a human would - across **pre-gate, post-gate, and implementation
workers** (who may raise a flake claim with evidence), under a bounded blast-radius cap (`<= 3`
failing tests per proof run) and global quarantine cap, and (3) change-caused or multi-test
regressions refuse the candidate pre-gate, and post-gate regressions route to deduplicated
fix-forward repair items rather than disabling tests or auto-reverting. *(Amended 2026-12-22:
automatic post-gate trunk revert and inline historical bisection are removed; route post-merge
failures exclusively to targeted fix-forward repairs at `HEAD` or flake quarantine, preserving
read-only decoding of historical `drain.revert` events for existing stores and keeping explicit
operator/mechanic-gated revert distinct from automatic dispatch.)*

The listed test itself is still excluded from the pass, remembered and fail counts and reported
apart as `disabled`, never `pass`. Its repair removes the entry from the tracked list and lands
when the named test passes once (`"after the fix, we run it again, if it passes, that's good
neough"`), going round the same loop again if it later fails again.

*Basis:* teaching each consumer of check results about `disabled` separately produced a candidate of
111 files that its verifier refused eleven times, because separate sites still credited a
contradicted check green or turned `disabled` into `error` (one classifier is the remedy); and on
2026-11-27, whole-check contradiction disabling (`D-GR21`) saw `(fail, fail)` across two proof runs
of `go-test-tillr-drain` on `50e065bc`, disabled nothing, and stalled `refs/tillr/green` all day.

*Enforced by:*

- **One classifier.** Classification sites route through
  [`classify.go`](../../tillr/checkresult/classify.go) (`Classify`, `Aggregate`), guarded by
  `TestClassificationScanGoSites`, `TestClassificationScanDrainSites` and
  [`classification_scan_test.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/classification_scan_test.go). `Aggregate` leaves
  `disabled` out of both failing and unknown outcomes, and the run summary counts `disabled` apart
  (`TestDisabledCheckExcludedFromPassAndFailCountsAndListedAsDisabled`).
- **Tracked disabled list and exclusion.** Disabled leaf Go test selectors
  (`go-test:<module>:<pkg>:<Parent>/<Sub>`, widening to `<Parent>` only when `<Parent>` fails
  outside subtests; [`OQ-TPF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF2) option A) and whole check ids live in `[gate] disabled_tests`
  ([`tools/gate/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/disabled-tests.json) here;
  [`disabledtests.go`](../../tillr/disabledtests/disabledtests.go)), validated by
  [`tools/gate/checks/disabled-tests.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/disabled-tests.json).
  `tillr-gate shards`, `tillr-gate go-affected` (unioning worktree and trunk tip),
  `tillr-gate disabled-args` (used by `.justfile`'s `test` recipe), and `tillr-gate` whole-check
  planning exclude listed entries; `landDisabledTests` in
  [`heavy_revert.go`](../../tillr-drain/drain/heavy_revert.go) lands the disabling commit on
  the trunk tip (`disable-main-`); and `tillr-gate enable` removes an entry from a worktree's list.
- **Mechanic job, sync, one-pass repair gate, and status views.** Each proof run with disabled
  tests or an unpinnable failure files one repair job (`fixer-main-<tip12>` via
  [`tools/tillr-drain/internal/mechanicjob`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/internal/mechanicjob/));
  `tillr item sync` queues one `repair-disabled-*` job per uncovered entry at `HEAD`;
  `settleRepairGate` in [`fixer_gate.go`](../../tillr-drain/drain/fixer_gate.go) refuses
  absent or skipped tests and accepts a removal on one pass (`-count=1`); and `tillr-drain`
  (`heavyStatusLine`, `reportHeavyRun`) and `tillr-view` (`status`, `GET /api/v1/disabled-tests`,
  and the Trunk screen) report listed entries and their covering items.

*Not enforced:* `SeatMechanic` ([`tillr-mechanic-escalation.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-mechanic-escalation.md))
and structured `test_selection` (`D-TRA6` in [`test-runner-adapters.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/test-runner-adapters.md))
are not yet built, so proof and sync repairs currently file on the trunk fixer/build seat
(`fixer-main-<tip12>` / `repair-disabled-<hash12>`) and match selectors by text and id.

*Scope:* **not lander-scoped.** It binds `tillr-gate`, `tillr-drain`, `tillr-item`, `tillr-view` and
`tillr-loop`. The lander reads only the top-level `gate.verdict` result and keeps no check state.

## 18. A passing verifier judgment survives a clean loop rebase; the gate runs once on the rebased tree

When `tillr-drain` mechanically rebases an already-verified candidate onto a newer trunk before the
gate (`Loop.preRebaseRepairedTrunk` in [`trunk_repair.go`](../../tillr-drain/drain/trunk_repair.go),
or `Loop.repairMirrorOnlyConflict` in [`conflict.go`](../../tillr-drain/drain/conflict.go) when
only derived pack-mirror paths conflicted) and the three-way merge resolves with no non-mirror hunk
conflict, a completed passing `JudgeReceipt` (`len(receipt.Raw) > 0`, `Outcome == "pass"`) carries
over without running another verifier; **only the gate** runs on the rebased `(new_base, prepared_tree)`.
A verifier runs again only when no completed passing receipt exists yet (`len(receipt.Raw) == 0`),
when a non-mirror conflict sends the candidate to `conflictFix` (`-cfix`) where a worker commits a
new resolution ([`D-DR8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md#D-DR8)), or when `item.CheckJudge` in
[`judge.go`](../../tillr-item/item/judge.go) refuses a changed `CriterionHash`,
`EvaluatorBinding`, or `AmendmentID`. This entry is a designer's decision from an operator request
of 2026-11-30 ([`D-VJR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md#D-VJR1) and
[`D-VJR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md#D-VJR2)), which the owner may overturn.

- **Which evidence runs again (comparing the three alternatives against [Section 2](#2-re-application-preserves-the-change-not-the-patch) and [Section 3](#3-gate-what-will-be-the-tip-once)).**
  1. *The gate only (chosen).* `Trunk.Squash` in [`trunk.go`](../../tillr-land/land/trunk.go)
     already re-applies `base_sha..head_sha` onto a moved trunk after the gate (`landed_tree !=
     gated_tree`) with neither a second gate nor a second verifier
     ([`D-JL28`](../reference/tillr-judge-and-lifecycle.md#6-the-judge-is-a-step-in-the-flow)). Performing
     that same conflict-free three-way merge *before* the gate preserves the worker's authored
     change ([Section 2](#2-re-application-preserves-the-change-not-the-patch)) and is strictly
     stronger than post-gate `Trunk.Squash`, because the gate then checks compilation, types,
     contracts, and affected tests on the combined tree. Because `preRebaseRepairedTrunk` runs
     before the gate starts on an ungated candidate, the gate still runs once on what will be the
     tip ([Section 3](#3-gate-what-will-be-the-tip-once), [`D-GR2`](../reference/gate.md#D-GR2)),
     and verifier spend stays one run per authored candidate ([Section 5](#5-only-verdicts-charge),
     [`D-SPS8`](../reference/tillr-shared-path-serialization.md#D-SPS8)).
  2. *The verifier when the rebase changed files the candidate touches; the gate always (rejected).*
     Fails [Section 2](#2-re-application-preserves-the-change-not-the-patch) and
     [Section 3](#3-gate-what-will-be-the-tip-once). [Section 2](#2-re-application-preserves-the-change-not-the-patch)
     exists because sibling commits in shared files change replayed diffs and blob hashes without
     conflicting with the candidate's hunks; on contested files such as
     [`loop.go`](../../tillr-drain/drain/loop.go), `Trunk.Squash` merges disjoint hunks after
     the gate with no second verifier, so demanding a second verifier when the merge happens before
     the gate penalizes shared-file traffic and holds higher-placed contenders out. Conversely, a
     semantic regression from a trunk repair commonly crosses file boundaries (`callee.go` vs.
     `caller.go`), where path overlap does not fire and the gate on `(new_base, prepared_tree)`
     catches the break.
  3. *The verifier always (rejected).* Fails
     [Section 2](#2-re-application-preserves-the-change-not-the-patch),
     [Section 3](#3-gate-what-will-be-the-tip-once) ([`D-GR2`](../reference/gate.md#D-GR2)),
     [Section 4](#4-every-outcome-is-state-changing), [Section 5](#5-only-verdicts-charge),
     [Section 6](#6-a-budget-escalates-it-does-not-loop) (`D-JL9`, `D-JL10`), and
     [Section 11](#11-a-failure-is-diagnosed-not-waited-out): every trunk repair newer than
     `BaseSHA` discards the passing receipt and spends ~30.5 minutes on a `-fresh` verifier run for
     an unchanged authored change, letting further trunk repairs trigger additional rebases and
     re-judgments before the candidate reaches the gate.
- **Recorded binding and check sites.** `JudgeReceipt` records `JudgedBase` (`B_0`, the candidate
  `BaseSHA` when judged) alongside immutable `Options.Head` (`H_0`) and `Options.Tree` (`T_0`),
  pins `H_0` at `refs/tillr/runs/<judge_run_id>` (and pre-rebase `HeadSHA` at
  `refs/tillr/runs/<run_id>`), and retains `Candidate.RebasedFromHead = H_0` across chained clean
  rebases. Carry-over never compares `git patch-id` ("the candidate's own diff is unchanged"), which
  breaks on nearby context edits ([Section 2](#2-re-application-preserves-the-change-not-the-patch));
  instead, `joinmerge.RebasePreservesTree` in
  [`tools/tillr-drain/internal/joinmerge/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/internal/joinmerge/) checks
  against the object store in `l.cfg.Root` that `B_0` is an ancestor of `H_0` and `c.BaseSHA`
  (`B_k`), `B_k` is an ancestor of `workerHead` (`c.WorkerHeadSHA` if non-empty, else `c.HeadSHA`),
  and conflict-free three-way `git merge-tree --write-tree` re-application of `B_0..H_0` onto `B_k`
  equals `workerHead^{tree}` (modulo `boundary.PackMirrorModule` paths matching `B_k^{tree}`). Three
  sites enforce that binding alongside `item.CheckJudge` (called with immutable `H_0` and `T_0`):
  `Loop.judgeCandidate` in [`judge.go`](../../tillr-drain/drain/judge.go) before the gate,
  `Loop.checkJudgeForLanding` in [`judge_landing.go`](../../tillr-drain/drain/judge_landing.go)
  before `tillr-land`, and `bindSavedJudge` / `Loop.recordLandedJudge` in
  [`judge.go`](../../tillr-drain/drain/judge.go) (including `recoverJudgePublication`) when
  recording `item.verdict` with `evaluated_head: H_0`, `evaluated_tree: T_0`, and
  `landed: [trunk_after]`.
- **Bounding re-judgments against trunk-repair starvation.** If judgment did not carry over, every
  candidate bound would break settled rulings: a numeric re-judgment cap breaks
  [Section 1](#1-a-refusal-must-be-a-verdict), [Section 5](#5-only-verdicts-charge), and
  [Section 6](#6-a-budget-escalates-it-does-not-loop) (`D-JL9`, `D-JL10`) whether it waives review
  or parks valid work; skipping the rebase gates against a known-red base; and holding trunk repairs
  behind an ordinary verifier breaks [Section 3](#3-gate-what-will-be-the-tip-once) and
  [Section 9](#9-fix-the-machinery-never-hand-carry-the-work). Under carry-over, clean loop rebases
  cause **zero** re-judgments regardless of trunk repair frequency, and genuine non-mirror merge
  conflicts routed to `conflictFix` (`-cfix`) remain bounded without a counter by `D-JL12` in
  [`tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md#decision-ledger) (a second
  identical conflict restarts from trunk, and a further identical conflict parks for the operator).

*Basis:* in the keeper session log of 2026-11-30, `pre-rebased <item> onto <tip> before gate`
appeared 266 times and `re-judging <item> after pre-gate rebase` appeared 100 times. One candidate
(the authority-refs slice of the namespace-confinement fix) passed its verifier, was rebased and
re-judged, passed again, and was rebased and re-judged a second time within roughly 45 minutes
because two trunk repairs landed in that window, holding
[`loop.go`](../../tillr-drain/drain/loop.go) throughout while three higher-placed items waited
on that path. In the 24 hours before 6:40 AM US Eastern on 2026-11-30, the store recorded 46
`-fresh` verifier runs costing $43.53 and averaging 30.5 minutes (including `-fresh` runs started
for other reasons; the re-judgment share is not separated).

*Enforced by:* `d90a0b77` (`RebasePreservesTree` and `InferPreUpgradeJudgedBase` in
[`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`](../../tillr-drain/internal/joinmerge/rebase_preserves.go)
with tests in [`rebase_preserves_test.go`](../../tillr-drain/internal/joinmerge/rebase_preserves_test.go))
and `d24bb8f0` (`JudgeReceipt.JudgedBase`, Git run pins, completed-receipt carry-over in
`Loop.judgeCandidate` including `repairMirrorOnlyConflict` and `candidateReviewBackendHold` in
[`settle_judge.go`](../../tillr-drain/drain/settle_judge.go), and `RebasePreservesTree`
enforcement in `Loop.checkJudgeForLanding`, `bindSavedJudge`, and `Loop.recordLandedJudge`
including `recoverJudgePublication`, in [`judge.go`](../../tillr-drain/drain/judge.go),
[`judge_landing.go`](../../tillr-drain/drain/judge_landing.go),
[`trunk_repair.go`](../../tillr-drain/drain/trunk_repair.go), and
[`trunk_repair_test.go`](../../tillr-drain/drain/trunk_repair_test.go)).

*Not enforced:* none.

*Scope:* **not lander-scoped.** It binds `tillr-drain`'s pre-gate rebase, verify, pre-landing, and
landing-verdict publication steps; `tillr-land` continues to enforce `gate.verdict` on
`(base_sha, head_sha^{tree})` and three-way squash onto `trunk_before`.

---

## Keeping this read

[`AGENTS.md`](https://github.com/mschulkind-oss/tillr/blob/main/AGENTS.md) links this library from the repository guide, and the rulings link
here, so a reader who arrives from a ruling finds the principle it established.

When a ruling is overturned, the principle is amended or retired here **in the same commit**. A
principle that stops being true and stays in this file is a rule a reader cannot tell is dead.
