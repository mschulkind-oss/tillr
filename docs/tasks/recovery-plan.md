---
title: "Recovery Plan: restore unattended consumer delivery"
date: 2026-12-22
tags: [tillr, recovery-plan]
---

# Recovery Plan: restore unattended consumer delivery

**2026-12-22, 06:10 UTC (1:10 AM EST). `1b57e063` running. CLEARED WITH FOLLOW-UPS.** Keep the drain working and prepare Batch 7. Hold only the timed trial. Four of five contract checks pass. The whale should investigate the closed backend now while the existing lane handles the [heavy failure](#batch-6d-prove-the-same-tip).

Give every scout, worker and verifier `docs/tasks/recovery-plan.md` at the saved revision, their role and task number. Follow the [Recovery Plan skill](../../.agents/skills/recovery-plan/SKILL.md). This record does not authorize a restart, a retry or a change to queue policy.

## Owner Intent & End-State Contract

[Owner priority](../reference/operating-rulings.md#13-throughput-over-latency): “The owner values total drain throughput over single-item latency.” Do not idle the drain over test hygiene. Do not start the trial without a proved tip and two ready requests.

- [ ] **Real output.** With two independent consumer requests ready, the normal unattended drain lands both within the same 60 minutes. Count distinct final non-repair landings. Exclude hand-landings, manual commits and generated repairs. [Trial 3: one of two](recovery-plan-log.md#trial-3-audit) on 2026-12-21, timed before dispatch.
- [x] **Consumer delivery.** At least six of nine cases (tasks 2 through 10) each have a published fix, a passing reproduction on the consumer path and a resolution on Flapboard. Count the ghost slot separately from the remaining checkpoint problem. [All nine fixes are published and resolved](recovery-plan-log.md#publication-and-consumer-replays). **Owner ruling (2026-12-22):** resolved tickets stay closed unless a consumer comments or reopens; do not hold recovery open waiting passively for external confirmations.
- [x] **Stable queue.** File one alert in the crowded fixture and sync. At both steps, zero unrelated roadmap ranks change and the same cutoff admits exactly the same unrelated IDs. Passed on the [crowded fixture](recovery-plan-log.md#crowded-fixture), 2026-12-21.
- [x] **Unattended recovery.** Replay the rejected judge, stale conflict retry, lost candidate, abandoned worker slot and resolved blocker. Each progresses automatically or stops once with the true reason and next actor. No repeated operator retry. [Five replays passed](recovery-plan-log.md#batch-4-verification), 2026-12-21.
- [x] **Honest status.** One inspection of a fixed snapshot reconciles ordinary and express capacity, live workers, triage, examinations, ready work, cutoff exclusions, capacity waits and genuine blockers. A previous crash cannot flag the healthy session as stuck. [Event 291180](recovery-plan-log.md#store-fence-replay) reconciled these counts and labeled old exits historical, 2026-12-21.

## What Is Not Working & Dated Evidence

**Fixed baseline, 2026-12-21, 02:20:45 to 03:20:45 UTC.** The [hour probe](recovery-plan-log.md#what-is-not-working--dated-evidence) found one generated repair and zero qualifying finals. There were 78 missed checkpoint restarts. The end snapshot had 650 open and one ready. Identify the changing builds by `drain.build-started` events 277013, 277385, 278489 and 280059. The [third trial](recovery-plan-log.md#trial-3-audit) still delivered only one of two.

**[Live pulse](recovery-plan-log.md#throughput-after-the-roll), 2026-12-22, 06:08:46 UTC.** Four workers overlapped earlier. At 349665 two workers ran and one lane was reserved. Zero ready, 73 stuck and 24 blocked above cutoff. The last landing was 79 minutes earlier at 345043. Activity resumed, but none of the 32 starts since the build had delivered a landing. At 06:10 UTC eight alerts remained open, including the closed backend, proof lag and repeated refusals.

**Consumer pressure.** Four high-priority reports cover SQLite writer starvation, stale rebase receipts, repeated rebase conflicts and a stale lane reservation. The [planner decisions](recovery-plan-log.md#throughput-after-the-roll) identify three held requests, not a ready pair. Prioritize them over internal work under the [consumer ruling](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions).

## What We Have Tried

| Change | Measured effect | Verdict |
| --- | --- | --- |
| [Batches 1 through 4](recovery-plan-log.md#batch-4-verification) | Placement, recovery and honest status passed. [Checkpoint load](recovery-plan-log.md#full-checkpoint-hours) remains unmatched. | Helped |
| [Batch 5](recovery-plan-log.md#batch-5f-verification) | Isolated fixtures and protected settlement. Integrated gate, drain and raw suites passed. | Helped |
| [Batch 6](recovery-plan-log.md#batch-6-verification) and [6b](recovery-plan-log.md#batch-6b-verification) | Corrected priority and delivered a handoff. One assisted parent settled. No trial credit. | Helped |
| [6c](recovery-plan-log.md#batch-6c-verification) and [6d](recovery-plan-log.md#batch-6d-verification) | Aligned the foreground read and declaration. Guarded both writer lifetimes. All focused checks passed locally and under Landlock. Scenario, build and proof now name one tip. | Helped |
| [Same-tip heavy proof](recovery-plan-log.md#removed-check-on-the-conflict-path) | One unrelated refusal assertion failed. The drain filed and started a repair. Green still lags. | Missed trial prerequisite |

- [ ] **Batch 6 After, reassessed 2026-12-22 UTC.** Priority, attached delivery and [one assisted disposition](recovery-plan-log.md#batch-6d-verification) stand. The whale reported a $2 cap separately. The retry row still lacks the amount. Do not retry. **CLEARED WITH FOLLOW-UPS** for operations. Advance to Batch 7 preparation now. The trial remains **HELD**: a red proof and stale green ref cannot certify the version, and timing held work would measure admission delay instead of unattended delivery.

## Root Causes (Verified vs. Suspected)

### Verified

- [Task 91](recovery-plan-log.md#batch-6d-verification): withholding the whole-check read reproduces the declaration failure. Guarding both writer lifetimes reduced false writer detections from 12 locally and eight under Landlock to zero in 500 cases each.
- [Admission](recovery-plan-log.md#throughput-after-the-roll): the operator closed the five old fixers. The new leading consumer requests need design work, backend recovery or a disposition on an unjudged run. A ready status bucket alone does not make a request dispatchable.

### Suspected

[Shard 43](recovery-plan-log.md#removed-check-on-the-conflict-path) likely exposed a fixture problem. Suppressing the unchecked tip move reproduced the exact refusal. A verified move passed. The original trace cannot tell which tip the loop read. Capture run, base, actual tip, declaration reads and first refusal. If the loop blames the worker despite a verified removed check on a readable tip, treat that as a production defect.

## Next Batches

### Batch 6d: Prove the same tip

- [x] **Before, 2026-12-22 UTC:** [Task 88](recovery-plan-log.md#batch-6c-verification) reproduced both assertions. Scenario, build and trunk differed.
- [ ] **After, 2026-12-22 UTC:** [Tasks 89 through 91](recovery-plan-log.md#batch-6d-verification) passed both controls and pack parity with the same 49 selectors. Scenario 348133, clean build 348168, keeper and loop digest, proof start 348179 and trunk matched `1b57e063919c`. Event 349422 ended red. `refs/tillr/green` remained `f5b2a49a`. Leave this comparison open.

**Wide-angle decision after three corrections.** A fourth serial correction would delay consumers without freeing any of the three held requests. Keep the current roll and normal dispatch. The drain already owns the [heavy failure](recovery-plan-log.md#removed-check-on-the-conflict-path) through 349423 and 349456. Track that repair alongside consumer work under the [heavy-suite ruling](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable). Do not add a duplicate, quarantine, pause or reset.

1. **Whale, next safe boundary:** inspect the recurring missing session on `pi-high` and the reserved lane. The same inputs already failed after an automatic probe. Require a corrected cause and supported smoke check before treating that route as healthy. Check the outstanding alerts by subject.
2. **Design seat and whale:** use the [existing requests and evidence](recovery-plan-log.md#throughput-after-the-roll). Resolve the SQLite split and route the repeated-conflict decision to design. Independently check the timed-out receipt run against its preserved work and spend boundary. Keep every hold until its own release conditions pass. Do not reorder the cutoff.
3. **Independent verifier:** on the next integrated tip compare scenario admission, clean build and live executable digest, `phase=ended` green proof, `git rev-parse refs/tillr/green` and trunk. All must match. A fault, missing terminal result or changed tip fails the comparison. Record the result before opening the clock.

### Batch 7: Measure unattended delivery and checkpoint load

**Prepare now. Hold the clock until Batch 6 After passes.** Review the scorecard and load baseline in parallel. Do not credit already dispatched work or select a pair from holds.

- [ ] **Before:** On the proved version record two independent, actually ready consumer requests, active policy, cutoff, store watermark and UTC start before either dispatch. Save the task 2 through 10 scorecard and the baseline concurrency and writes. No eligible pair means no trial.

| Task | Files | Finish condition |
| --- | --- | --- |
| 40. Verify output. | Read only: `tools/tillr-drain/drain/why.go`, `tools/tillr-view/running.go`, store | Run the [hour probe](recovery-plan-log.md#what-is-not-working--dated-evidence) and trace both parents through the normal gate. Two distinct final consumer landings inside 60 minutes, no intervention. |
| 41. Verify task 17 separately. | Read only: `tools/tillr-drain/drain/pass.go`, `tools/tillr-drain/drain/why_cutoff_split_test.go`, `tools/tillr/store/read_counters.go`, store and WAL headers | Use the [overlap method](recovery-plan-log.md#full-checkpoint-hours) with five workers and comparable writes. Report seconds at five versus 163, updates versus 1,951, misses, streaks, fence timeouts, reader ages and WAL reuse. Replay the 650-item observer at no more than 250 ms. A lighter hour stays unmatched. |
| 42. Check consumer regressions. | Read only: task 32 evidence and original threads | Retain the [nine resolved cases](recovery-plan-log.md#publication-and-consumer-replays). Check for new comments or reopened reports. Follow the owner ruling above, without counting the slot twice or waiting for passive confirmations. |

- [ ] **After:** Publish the dated joins, exclusions, matched load and per-task scorecard here. Recheck all five contract outcomes and leave task 17 open without a comparable hour. Recheck the current proof and the next duty after the trial. A miss requires a new cold investigation, not another unchanged hour.

## Evaluation Protocol & Stop Rules

**Roll/Hold Severity Policy.** `CLEARED`: contract and gate met, roll and advance. `CLEARED WITH FOLLOW-UPS`: production and contract behavior proved, roll and advance immediately while fixing test or harness issues in parallel. `HELD`: name the production, safety or contract risk and hold only the affected action. After more than two corrective sub-batches or a live roll held over two hours, stop narrow repairs. A fresh investigator must reassess the live pulse, open alarms, consumer pressure and owner priorities before any further correction.

1. **Before every batch**, record `git rev-parse HEAD`, deployed revision, time, workload and the actual failing or already passing cases. Preserve the original hour. Use isolated fixtures for mutating reproductions. Workers run `go test -count=1 -run '<case>' <package>` from the owning module, naming each test and checking that it ran. Follow [operating rulings](../reference/operating-rulings.md) and [landing principles](../design/landing-principles.md). Focused checks do not replace delivery gates.
2. **After every landing group**, an independent verifier repeats the same cases on the landed revision and checks the published consumer path. Record date, command, result, before/after delta, unresolved cases and next actor. For delivery credit add the reachable fix, publication proof, reproduction and resolution against the task number. A cold investigator updates What We Have Tried, the batch checkboxes and the [evidence log](recovery-plan-log.md), then commits **before** the coordinator releases the next group. Leave failed checks open.
3. **For the output trial**, keep the cutoff. Check `tillr-drain dispatch-scope --status --json` and confirm both named requests are admitted and ready. If authorized to narrow the trial, use `dispatch-scope --only` with explicit `--deps --safety-repairs`. The pool does not override the cutoff. Start the clock before dispatch. Join the hour's landing rows to the named run histories and count only distinct trial IDs with `kind=final`, `result=landed` through normal automation. No manual retry, dependency deletion, state flip or hand-landing. An idle or assisted window is invalid.
4. **No blind release.** A whale conflict or breaker requires an item-specific record of cause, corrected input or landed fix, matched replay, remaining scope, cost boundary and authorized next actor. Keep it held if any part is missing. Never bulk retry, override a real question or treat a new build as a disposition. Follow the [duty design](../design/ticket-triage-and-whale-duties.md): finish the bounded action, then take the highest-pressure repair. Do not preempt workers, reorder the roadmap, impose a new merge lock or add a second timer.
5. **Stop immediately** on a safety regression, missing evidence, conflicting assignment or repeated unchanged failure. Do not reset a breaker to get another attempt. Do not count occupied lanes, triage or commits as output. Do not bulk-close blocked items, duplicate requests or wait for a full clean run, keeper refresh or green-reference catch-up to start a focused reproduction. Defer bridge, installer, benchmark, documentation and broad rewrite work without deleting it. Keep actual trunk safety repairs in scope.
6. **If a batch misses its check**, pause and send the first failed transition to a new cold investigator. **Zero landings in a valid hour means the recovery failed.** One falls short: identify the stalled item and transition and re-plan before another trial. Even two cannot compensate for another failed contract check. After interruption the coordinator must never diagnose or re-plan inline.
7. **Retire only after all five pass.** Also require the matched task 17 hour, current trunk proof and priority replay. Record the proof, graduate protections into code, tests and reference docs and remove temporary controls with approval. Report the results and obtain owner sign-off. Then delete this plan, its evidence log and inbound links.
