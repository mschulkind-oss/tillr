---
title: "Recovery Plan: restore unattended consumer delivery"
date: 2026-12-22
tags: [tillr, recovery-plan]
---

# Recovery Plan: restore unattended consumer delivery

**2026-12-22, 05:34 UTC (12:34 AM EST). `2da2805a` inspected, `c7144fbd` running. Batch 6 After and Batch 7 HELD.** Four of five contract checks pass. No worker activity for 40 minutes. The coordinator can assign [Batch 6d](#batch-6d-prove-the-same-tip) in parallel with the whale's admission review. Keep all remaining holds.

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

**Live pulse, 2026-12-22, 05:34:26 UTC.** Read [store events](recovery-plan-log.md#batch-6-baseline-and-deployment) through 347509. The last landing was 345043 at 04:49:16 and the last run finished at 345300 at 04:53:51. Counting `run.worker-started`, `run.finish` and `land.landing` over 345301 through 347509 returned zero.

- Duty decisions 347505 through 347509: zero ticket triage, seven watch alerts, five priority holds, zero ready or live. The first hold was `fixer-main-7dba79b4d04b` at rank `000`. Trunk duty requested a repair for the failures on `c7144fbd`. A zero triage count measures scheduler demand, not external ticket closure.
- `SELECT rule_id FROM alert_episodes WHERE state='open' AND settlement_state!='settled'` found stalled cutoff, proof lag, refused repair, heavy fault, saved work, slow fast gate and failed run-ending call. Check the underlying subject before acting. The earlier cleanup fault and the latest completed red proof are different events.

## What We Have Tried

| Change | Measured effect | Verdict |
| --- | --- | --- |
| [Batches 1 through 4](recovery-plan-log.md#batch-4-verification) | Placement, recovery and honest status passed. [Checkpoint load](recovery-plan-log.md#full-checkpoint-hours) remains unmatched. | Helped |
| [Batch 5](recovery-plan-log.md#batch-5f-verification) | Isolated fixtures and protected settlement. Integrated gate, drain and raw suites passed. | Helped |
| [Batch 6](recovery-plan-log.md#batch-6-verification) and [6b](recovery-plan-log.md#batch-6b-verification) | Corrected priority and delivered a handoff. One assisted parent settled. No trial credit. | Helped |
| [6c, task 87](recovery-plan-log.md#batch-6c-verification) | The exact read fixed foreground delivery under Landlock. The full check declaration still omits it. | Helped locally, failed integration |
| Restart alone | Clean executable, different scenario revision, two red checks, still zero ready. | Ruled out as a release proof |

- [ ] **Batch 6c After, HELD 2026-12-22 UTC.** [Task 88](recovery-plan-log.md#batch-6c-verification) verified the foreground repair, attached comparison and unchanged 49 selectors. The gate declaration and writer stress checks failed. Scenario 346914 admitted `dda78c17`, build 346952 ran `c7144fbd`, and heavy 347386 ended red on that build with trunk at `2da2805a`. `refs/tillr/green` remained `f5b2a49a`.
- [ ] **Batch 6 After, reassessed 2026-12-22 UTC.** The [one disposition](recovery-plan-log.md#batch-6b-verification) and priority replay stand. The whale supplied the $2 invocation separately. Event 344637 proves $0.119848 spent, not a numeric limit in the retry row. Preserve both records. Do not repeat the retry. Require the same-tip proof below.

## Root Causes (Verified vs. Suspected)

### Verified

- [Gate shard 2](recovery-plan-log.md#batch-6c-verification): the per-test input and whole-check `reads` disagree. Adding only the exact path to the latter cleared `TestCheckDeclarationsCoverSelectionInputs` on both paths.
- [Drain shard 95 comparison](recovery-plan-log.md#batch-6c-verification): parallel forks can inherit either writer until exec. Closing the parent's descriptor does not close the child's copy. Protecting both windows removed both false failures under the same load.
- [Admission](recovery-plan-log.md#why-there-is-no-ready-pair): a completed proof cannot release held work. Five rank `000` fixers are still blocked. A roll alone will not create an eligible pair.

### Suspected

The shard trace does not identify the child. If the same assertion fails with forks excluded throughout both writes, capture descriptor ownership and lease errors before proposing a production change. On another [cleanup fault](recovery-plan-log.md#suspected-with-a-way-to-disprove-each-claim), save supervisor exit, stderr and guard identity. Compare with and without restart. Never remove a live guard.

## Next Batches

### Batch 6d: Prove the same tip

**Wide-angle review, 2026-12-22 UTC.** This is the third correction after 6. Do not freeze the running drain or wait for another full proof to review admission. The whale should inspect the leading hold and outstanding alerts now under [existing release rules](#evaluation-protocol--stop-rules). Do not release, retry or change rank.

The two test defects alone would justify follow-ups in parallel. **Hold the trial**, not normal operation: crediting this build would certify a revision other than the admitted one, and with zero ready it would measure idle time instead of delivery. Rolling again before integration would still leave both causes and no eligible pair.

- [x] **Before, 2026-12-22 UTC:** [Task 88](recovery-plan-log.md#batch-6c-verification) reproduced both assertions on `2da2805a`. Of 500 stressed writer cases, 12 failed locally and eight under Landlock. The declaration failed both ways. The installed build was clean but did not match scenario admission or trunk.

Tasks 89 and 90 own one file each. No production, sandbox, exclusion or policy changes. The coordinator integrates serially and syncs generated mirrors. Task 91 follows integration.

| Task | Exclusive files | Finish condition |
| --- | --- | --- |
| 89. Complete the check declaration. | `tools/gate/checks/go-test-tillr-drain.json` | Add only `config/tillr/loops/watch-alert-response.json` to `reads`. Pass `TestCheckDeclarationsCoverSelectionInputs`, `TestEdgesFileHonestAndEnvRead` and `TestWhaleDutyActorAddressesForegroundHandoff` locally and in uncached Landlock. Withhold the declaration in an archive to reproduce 347290. Keep task 87's narrow edge. |
| 90. Isolate the writer fixture. | `tools/tillr-drain/drain/relaunch_test.go` | In `TestOpenForWritingSeesAWriterAndNoReader` use the existing `syscall.ForkLock` read-lock pattern across initial creation and the explicit writer through close. Check the close error. Keep parallelism and immediate absent, reader-only, writer and post-close assertions. Pass alone and with the [500-case fork comparison](recovery-plan-log.md#batch-6c-verification) on both paths. No sleep, retry or weaker lease test. |
| 91. Verify the integrated revision independently. | Read only: both files above, `tools/gate/go-test-edges.json`, `tools/gate/disabled-tests.json`, store, logs, executable and refs | Repeat [task 88](recovery-plan-log.md#batch-6c-verification), including attached comparison and task 86 from records only. Confirm `just pack-sync-test` and the same 49 selectors as `afa64dd1`. Verify the coordinator's scenario admission, clean restart, running digest and completed heavy proof as below. |

- [ ] **After:** Record UTC, revision and results for both controls. Require scenario admission, running unmodified build, `phase=ended` green heavy proof, `git rev-parse refs/tillr/green` and trunk all at the **same integrated tip**. Match `/proc` digest to the build event. A changed tip, fault or missing terminal result fails the comparison. Reassess Batch 6 After before opening Batch 7. A green proof grants no hold release.

### Batch 7: Measure unattended delivery and checkpoint load

**HELD until Batch 6 After passes.** Do not start the clock or select a pair from held work.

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
