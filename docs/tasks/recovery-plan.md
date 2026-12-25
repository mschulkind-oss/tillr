---
title: "Drain recovery plan"
status: active
stage: CURRENT
summary: "Verify post-relaunch recovery, keep ordinary work independent of trunk proof, and close the remaining reliability evidence gaps."
---

# Drain recovery plan

Revision 5 consolidates the 2026-12-22 to 2026-12-25 recovery records. The next actor is the
whale: inspect the current drain through the [operating manual](../reference/whale-operating-manual.md),
reconcile the open checks below, and retire any instruction that would restart heavy cadence on red.
The dated observations below are baselines, not a current live readback.

## Owner Intent & End-State Contract

Keep intake open with no release cutoff, an ordinary AIMD ceiling of 10 lanes,
express target 2, and the copilot-bedrock-floor fallback. Preserve worker evidence
and shared Go caches. Do not kill workers or move trunk backward. The parent owns watchers.

- [ ] The keeper and loop run the current checkout's normally verified rolled build.
- [ ] Live admission respects the saved 10 ordinary / 2 express targets after restart.
- [x] Intake remains open, no cutoff, and the saved fallback profile remains active.
- [x] Policy-bearing Pi launches succeed before closed backends reopen.
- [ ] Current trunk proof passes, or each failure has a targeted active repair.
- [ ] High-priority holds recover without losing completed worker output.
- [ ] An ordinary worker starts and an unrelated candidate lands with a bound receipt on red or
  unproved trunk, including after restart. Affected candidates still need ordinary gate evidence.
- [ ] With two named red checks, a full proof stays ineligible until both have landed passing
  evidence. The timer, commit count, manual request and obsolete-proof cancellation cannot bypass it.
- [x] Observatory answers HTTP on port 4318.

## What Is Not Working & Dated Evidence

On 2026-12-22 at 2:51 AM EST, `tillr-drain keep` with the saved fallback policy restored the
keeper and loop on the existing installed build. `just observatory 4318` restored
the UI; HTTP GET `/` returned 200. Process inspection confirmed both services.
The drain still reports `4408bf52+dirty`; checkout advanced to `63715f8b`.
The loop's automatic normal roll at `85e500c4` failed its scenario suite after
304.494 seconds (five-minute timeout); a targeted trunk fixer was auto-filed.
No competing roll, silent rerun, or test bypass was started by this check-in.

At 2:51 AM EST, the three continuation acceptance tests still failed (14.565s):
`TestTwoPausesContinueOneAttemptAndLandOnce`,
`TestAResumeContinuesTheKilledRunsOwnSession`, and
`TestAnUncommittedRunCutShortByAWallResumesOnceAndLands`.
Command: `go -C tools/tillr-drain test ./drain -run
'^(TestTwoPausesContinueOneAttemptAndLandOnce|TestAResumeContinuesTheKilledRunsOwnSession|TestAnUncommittedRunCutShortByAWallResumesOnceAndLands)$' -count=1`.
Each failure recorded different session IDs across continuation. The existing
repair remains near the queue head, blocked by settlement, not by upstream Pi.

At 2:53 AM EST, the verifier counted 15 ordinary and 9 express recorded runs
against targets 10 and 2. `tillr-drain workers` independently showed 26 live
workers and one ended worker. Startup restarted many orphaned workflows before
normal express admission began refusing excess occupancy. The existing startup
capacity repair now carries this fresh evidence; no worker was signaled.

The [December 25 recovery record](../archive/whale-groundhog-day-recovery-plan.md) identified a
saved cadence request and outdated prose that could reintroduce a global pause. It did not prove
current queue state or a live regression. Check both before changing anything.

On 2026-12-15, `just done --fast --since eaa5a06d0` passed 28 checks locally in 736 seconds
without task-limit or out-of-memory events. This was one local plan, not exact-revision hosted
or native macOS evidence. On 2026-12-23 the [RC1 replay record](../reference/reliability-rc1-replay-record.md#verification-checks)
recorded the focused drain suite passing in 319.994 seconds and all nine fixed schedule seeds
passing. Fixed seeds do not prove fresh exploration or all production schedules.

## What We Have Tried

| Action | Measured result | Verdict |
| --- | --- | --- |
| Earlier serialized normal roll | Drain and gate suites failed; no install | Failed |
| Restore services on existing installed build | Keeper, loop, live workers, Observatory HTTP 200 | Helped |
| Deploy updated upstream Pi extension | Installed source defers CLI resolution to session start | Helped |
| Run real policy-bearing Pi session | Expected response, exit 0, no extension errors | Passed |
| Probe three closed Pi backends with that command | All three successful probes recorded | Passed |
| Clear ten matching infrastructure-repeat faults | Two retries accepted; eight design paths returned to loop settlement | Helped |
| Replay continuation acceptance tests | All three still fail | Failed |
| Reconcile stale settlement receipts | Completed output still retained; two repair workers resumed | Unresolved |
| Bound focused replays and select ephemeral scratch | Local suites pass; initial roll failures remain tracked by `item-request-c7eb666883` | Deployed |
| Replay normal roll on successor trunk | Exposed a new Git-worktree prerequisite in focused replays and an undeclared scratch-cleanup import | Failed |
| Remove that prerequisite and declare the import | Regression tests and normal roll pass; installed build matches `63d8a1f2` | Passed |

## Root Causes (Verified vs. Suspected)

### Verified

- The upstream Pi flag lifecycle fix is now installed. A real `pi --print --mode
  json` session explicitly loaded the installed pi-subagents bundle, supplied
  valid nonempty version-1 settings with role-specific model scope, and unset
  `PI_SUBAGENT_CHILD`. It returned the requested live marker without extension
  errors. Two preliminary smoke drafts had schema errors and were not accepted.
- Backend probes reopened pi-review, pi-high, and pi-tricky. Four backend alert
  episodes and the repeated storage check episode were settled against the
  verified upstream fix. The upstream ticket remains resolved, with local
  verification posted separately from deployment labels.
- The storage check's empty log was not an independent model failure. Its run
  record captured the same unknown-option/missing-JSON-value extension fault.
  A subsequent review produced a verdict; a later rebase conflict now trips the
  item's circuit breaker. That separate hold remains, without another blind retry.
- Emergency scratch pressure came from concurrent focused Go replays, not a missing
  cleanup defer. On 2026-12-22 EST, `df -h` on the system temporary filesystem showed 99% used, 122 MiB free.
  Inspection of `/proc/*/cmdline` found 35 lifetime supervisors owned by loop
  PID 3009581, running focused scenario tests. Referenced `th-3009581-*`
  directories disappeared as tests ended. `JudgeHeavyGo` bypassed the shared
  coordinator that bounds declaration suites, so dozens of live replays each
  held hundreds of MiB. Both scratch creators also hardcoded the system temporary directory, bypassing
  ephemeral-root selection and low-headroom spillover.
- Settlement still rejects retained rebased-base ancestry metadata after successful
  workers. Consumer recurrence reopened the settlement ticket to in-progress.
  Preserve all original worktrees, candidates, and sessions until recovery is verified.

### Suspected

- Startup workflow restarts bypass or misclassify saved capacity. The existing
  capacity repair must distinguish dispatch-slot accounting from current item flags.
- A continuation defect survives the fake transcript-layout fix. The three tests
  above are its acceptance probes; an earlier fix or ticket closure is insufficient.

## Next Batches

1. Finish settlement recovery before restarting the completed continuation repair.
   - [x] Before: inspect completed run reports and retained rebased-base receipts.
   - [ ] After: candidates settle or enter a safe retryable state without losing output.
   - The rebased-head repair landed as `07a255c8`; the stale-base candidate
     awaits examination. Neither is deployed in the still-stale loop binary.
     Do not repeatedly clear unchanged settlement faults.
2. Repair session continuation and complete a normal serialized roll.
   - [x] Before: all three acceptance tests fail on the current drain sources.
   - [ ] After: all three pass, normal roll succeeds, and keeper adopts the new build.
   - Keep the existing continuation request prioritized. The automatic roll failed
     its scenario suite; retain that verdict and its auto-filed fixer. Re-run only
     after the named blockers change, without competing rolls or skipped tests.
3. Verify startup capacity and improve performance diagnosis.
   - [x] Before: actual live workers exceed saved targets; existing repair updated.
   - [ ] After: fake-backed restart proves admission honors both targets.
   - The latest 20 code gates have p50 135741, p90 717312, max 1245190 CPU ms;
     12/20 exceed the 120000 CPU ms line. Twenty doc/config gates have p50 5422.
     Affected tests contribute 3571856 CPU ms, the largest measured component.
     The existing speed repair lacks hotspot data; a deduplicated diagnostic repair
     was filed first without relaxing checks or budgets.
4. Reconcile check-in evidence and remaining alerts.
   - [x] Before: proof pending, retained settlement holds, open watchdog episodes.
   - [ ] After: current green proof and no stranded admitted work.
   - At 2:59 AM EST, `tillr-audit verify` accepted all six evidence/postcondition
     checks with `ok: true`, `duty_outstanding: true`. The cycle remains open:
     proof is pending, 17 alert episodes remain unsettled, and express occupancy
     still exceeds its saved target. Verification is a report receipt, not recovery.
   - Flapboard review found no inbox, open, needs-info, or pending attention tickets;
     132 triaged and four in-progress tickets were read, plus linked resolved or
     closed tickets. No watchers were started.

5. Stop emergency scratch pressure before further recovery work.
   - [x] Before: the system temporary filesystem 99% used; focused replays bypassed the existing heavy-run slot.
   - [x] Local proof: regression tests fail without slot acquisition and ephemeral
     parent selection; full `gatespans`, gate root, and gate library tests pass.
   - [x] After: normal roll and restart adopt the fix; retired-loop scratch has
     no process references and the system temporary filesystem has headroom. All live worker paths preserved.
   - At 11:59 PM EST on 2026-12-22, `just tillr-roll --no-request` and
     `just tillr-restart` succeeded. `go version -m` reported installed drain
     revision `63d8a1f2`, matching HEAD, with `vcs.modified=false`. Keeper and loop
     PIDs were 539029 and 539048; Observatory GET `/` returned HTTP 200.
   - `df -h` on the system temporary filesystem improved from 99% used, 122 MiB free to 7% used, 7.3 GiB free.
     PID 3009581 was absent. A `/proc` scan of command arguments, environment,
     memory maps, cwd, executable, root and open FDs found no references to its
     scratch. No matching directories remained; this worker deleted none.
   - The live statusline still showed 0/10 lanes, 161 queued, 521 blocked, a
     12-hour red trunk and three alarms. Emergency disk recovery is not full drain
     recovery. Independent review and the earlier batches remain open.

6. Repair the remaining trunk-proof checks and deploy successor trunk.
   - [x] Before: heavy proof on `2c2514a8` failed the busy-pass telemetry
     assertion, `pack-sync-test`, and `tillr-docs`; all other checks passed.
   - [x] Local diagnosis on 2026-12-23 EST: compiled baseline pack/docs tests
     reproduce both failures with `GOTMPDIR` inside this checkout. Launcher
     fixtures discover the enclosing checkout rather than their installed pack;
     the explicit-store Git preflight omits its prepared ceiling environment.
     Bound fixture Git discovery and give the preflight the same environment as
     the recipe. Synchronize the pack mirror before checking and committing.
   - [x] The busy-pass retry and drained assertions passed in the failed proof;
     only its telemetry wait failed after 300.41 seconds. The focused test passed
     once and in two 20-count replays on successor trunk. Its unverified
     load-sensitive telemetry cause is tracked by `item-request-c8e120464f`,
     filed with `tillr-item request --to first` before the normal roll.
   - [x] All three target checks pass on the repaired sources; `just format`
     and the synchronized pack checker pass. Fix landed as `145e79b2`.
   - [ ] After: normal roll and restart adopt current HEAD.
   - Two normal, no-skip rolls failed on unrelated tests. The first roll's eight
     cases passed focused replay and are tracked by `item-request-277ebbfa9e`
     and `item-request-de193e3bb4`. The second roll, on successor `650af4d7`,
     exposed unclassified `worktree_checkout`, a missing non-landing brief
     prohibition, and conflict/design/resume/zero-OQ regressions. Their exact
     cases are filed first in `item-request-4f89c3a41a`. Deployment stopped on
     supervisor direction; neither failed roll installed a build or restarted.
   - The trunk-red-no-repair episode was investigated and silenced for two hours
     against that targeted repair (no fingerprint permits until-change). The
     historical loop-no-pass episode was resolved and settled no-change.
     Live keeper/loop PIDs 2807825/2807843 and Observatory HTTP 200 were observed;
     the installed revision was `460787bb` with modified sources, not current
     HEAD. Statusline showed 1/10 ordinary lanes, 1 express, 254 queued,
     405 blocked, red trunk and five alarms. `df -h` on the system temporary filesystem showed 24% used,
     6.1 GiB free. Recovery remains incomplete.

7. Retire contradictory work orders and check their sources.
   - [ ] Before: use `tillr item show` and `tillr-drain why` to read
     `item-request-re-prove-red-trunk-promptly` and its lane. Check queued, held and resumable
     briefs for the same instruction.
   - [ ] After: close any superseded cadence instruction with a recorded reason. Preserve saved
     work. Keep a separate replay-ID repair only if `replay_go_affected_test.go` and the declared
     check IDs in `heavy_steps.go` reproduce it. Read back the original and any replacement.
   - Check source and generated ordinary and repair briefs for global freezes, mandatory full
     proofs and unqualified unproved-base claims. Run `go test -C tools/tillr ./tillrdocs`,
     document evidence checks, `just pack-sync` and `just pack-sync-test`. See the archived
     [source checklist](../archive/whale-groundhog-day-recovery-plan.md#phase-1-retire-the-contradictory-instructions)
     for the files to inspect. Report named red checks, actual item holds and proof still owed
     separately. A change to cadence or release policy requires owner authority.
8. Verify dispatch, gate, landing and proof separately.
   - [ ] Before: seed a live fixer, a named red check and ordinary work in throwaway stores.
   - [ ] After: an unrelated worker continues, another starts, and an unrelated candidate lands
     with a bound receipt on red and unproved bases, including after restart with a saved red hold.
     A real prerequisite, candidate regression and wrong tree binding still stop the affected item.
   - Audit saved waits, inherited failures and hinted verdict replay; a hint cannot replace a
     full candidate verdict. In the heavy-cadence suite exercise the two-check contract above;
     the first repair must not start a full proof. Use the [focused checks and controls](../archive/whale-groundhog-day-recovery-plan.md#phase-2-prove-the-ordinary-path-is-independent)
     on source and synced pack. Use an isolated red fixture when no check is red live.
9. Finish reliability work in milestone pairs.
   - [ ] Before: reconcile the [roadmap](../roadmap.md), the live admission readback, and the
     [trigger ledger](../reference/reliability-trigger-ledger.md). Deduplicate consumer cases and
     keep one disposition per trigger. A proposed candidate or local replay is not delivery.
   - [ ] After: record tests, live readback and remaining owner questions for each pair before
     advancing. Start with Milestones 1–2; pull forward only the latency plumbing needed for their
     exit checks. The [milestone verification checklist](../archive/whale-groundhog-day-recovery-plan.md#phase-3-finish-two-milestones-at-a-time)
     retains test scopes and budgets. Do not invoke release stabilization or lower lane targets.
   - Confirm gate coverage, cleanup, elapsed and CPU time under the campaign's 8 GiB / 256-task
     budget, including fallback discovery and a one-CPU control. Check exact-revision hosted
     Linux and native macOS cases independently of the local run. Verify consumer fixes one at a
     time against the [paused campaign's cases and controls](../archive/reliability-campaign.md#next-deliver-consumer-repairs).
10. Finish the remaining replay, exploration and rollout evidence.
    - [ ] Before: compare the fixed replays with the [18-incident proof matrix](../archive/reliability-incident-evidence.md#proof-matrix),
      including external-hook receipt recovery, collection, owner holds and notification orders.
    - [ ] After: review non-Git conformance under the shared replay where applicable, close
      parallel replay and further schedule gaps, and run a declared bounded fault search. Preserve
      original failing inputs and resolved cases before reduction. Verify selected defenses by
      removing them in fixtures, and record survivors and missing coverage. Resolve the
      record-envelope fuzz counter plateau before crediting that result.
    - Review confirmed blockers, exact-revision gates, preserved live work, and the replayable
      corpus before any campaign rollout. The [archived rollout criteria](../archive/reliability-campaign.md#c2-controlled-rollout-and-attended-restart)
      are historical evidence; standing restart authority governs current operations. Keep
      unrelated eligible work moving while evidence is outstanding.

## Evaluation Protocol & Stop Rules

Use only tillr CLIs for store access. Compare actual PIDs with recorded workers.
Never infer recovery from busy workers, upstream ticket status, or an empty queue.
Do not reopen a backend on an argument-free or extension-free smoke. Serialize
rolls, preserve shared caches, and retain failed verdicts.

An independent verifier judges landed changes. `CLEARED` means the contract passes;
`CLEARED WITH FOLLOW-UPS` permits proved production behavior with non-blocking
hygiene repair; `HELD` names a concrete production regression. More than two
corrective sub-batches or two hours of roll delay requires a fresh wide-angle
plan. Retire this plan only when every contract check passes.
