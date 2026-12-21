---
title: "Recovery Plan: restore unattended consumer delivery"
date: 2026-12-21
tags: [tillr, recovery-plan]
---

# Recovery Plan: restore unattended consumer delivery

**2026-12-21, revision based on `c4cc13d4`, [Batch 5](#batch-5-repair-trunk-and-diagnose-the-held-front-of-the-queue).** The loop is live but starved. The last completed heavy proof failed 36 tests. None of the 62 admitted queued items can start. The coordinator should route trunk repair and the highest-ranked hold investigations together. Preserve the running proof, keep the breakers and whale conflicts in place, and pause new trial dispatch. Three of five contract checks pass.

Give every scout, worker and verifier `docs/tasks/recovery-plan.md` at the saved revision, their role and task number. Follow the [Recovery Plan skill](../../.agents/skills/recovery-plan/SKILL.md). This record does not authorize a restart, a retry or a change to queue policy.

## End-State Contract

- [ ] **Real output.** With two independent consumer requests ready, the normal unattended drain lands both within the same 60 minutes. Count distinct final non-repair landings. Exclude hand-landings, manual commits and generated repairs. [Trial 3: one of two](#trial-3-audit) on 2026-12-21, timed before dispatch.
- [ ] **Consumer delivery.** At least six of nine cases (tasks 2 through 10) each have a published fix, a passing reproduction on the consumer path and a resolution on Flapboard. Count the ghost slot separately from the remaining checkpoint problem. [All nine fixes are published and resolved](#publication-and-consumer-replays). [Zero of nine confirmed](#after-trial-3-what-reached-trunk) on consumer builds as of 15:48 UTC.
- [x] **Stable queue.** File one alert in the crowded fixture and sync. At both steps, zero unrelated roadmap ranks change and the same cutoff admits exactly the same unrelated IDs. Passed on the [crowded fixture](#crowded-fixture), 2026-12-21.
- [x] **Unattended recovery.** Replay the rejected judge, stale conflict retry, lost candidate, abandoned worker slot and resolved blocker. Each progresses automatically or stops once with the true reason and next actor. No repeated operator retry. [Five replays passed](#batch-4-verification), 2026-12-21.
- [x] **Honest status.** One inspection of a fixed snapshot reconciles ordinary and express capacity, live workers, triage, examinations, ready work, cutoff exclusions, capacity waits and genuine blockers. A previous crash cannot flag the healthy session as stuck. [Event 291180](#store-fence-replay) reconciled these counts and labeled old exits historical, 2026-12-21.

## What Is Not Working & Dated Evidence

**2026-12-21, 02:20:45 to 03:20:45 UTC**, start inclusive, end exclusive (December 20, 9:20:45 to 10:20:45 PM EST). Keep this hour fixed. The queue inspection at event watermark 281525 followed the hour. A watermark identifies the last event seen, not a stored planner verdict.

| Probe | Baseline result |
| --- | --- |
| Hour query below, joined by landing event | One final landing, a generated trunk fixer. Zero other landings. A later final landing at 03:27:09 UTC, `item-request-51d9f145a9` (event 281867), falls outside this hour. |
| `tillr-view running` at 03:20:45 UTC, compared with live processes and roles | Five live processes: four ordinary, one express. The display combined them as `5/4` and called the loop stuck after older exits. |
| `tillr-drain why --json` and `tillr-drain cutoff`, Milestone 2 snapshot | 650 open: 581 in queue, 69 blocked. Of 114 admitted, four running, one ready, 85 held and 24 dependency-blocked. Another 536 behind. The 85 include waits for capacity. At the earlier watermark 281452, 31 holds were circuit breakers. |
| `tillr-item sync --dry-run` and the milestone query below | 22 of 23 numbered Milestone 2 entries appeared in skipped diagnostics. All seven open milestone members belonged to the ticket bridge: one design and six implementation slices. |
| Flapboard inventory (`flapboard list --project tillr --status triaged` and `--status in_progress`) compared with the cutoff inspection | 135 triaged, including 40 high, and three in progress. The eight express requests in tasks 2 through 9 were behind the cutoff. Triage did not schedule them. |
| Hour query, checkpoint events and their open readers | 78 failed checkpoint restarts, longest streak seven cycles. `readPassPlansStore` appeared 54 times, oldest read 5,247 ms. `observeCutoffStalled` appeared three times, oldest 718 ms. Readers can overlap. |

Run from the operating checkout with read-only SQLite. This probe reports rows, not credit for delivery. Set `START` to the agreed UTC start for each later hour. Save the exact start, version and output here.

```sh
START='2026-12-21 02:20:45' python3 - <<'PY'
import os, sqlite3
s = sqlite3.connect('file:.tillr/state.db?mode=ro', uri=True)
start, = s.execute('select unixepoch(?) * 1000', (os.environ['START'],)).fetchone()
window = (start, start + 3600000)
for row in s.execute('''select e.seq, datetime(e.ts/1000,'unixepoch'), l.item_id,
    l.kind, l.result, l.run_id from landings l join events e on e.seq=l.event_seq
    where e.ts>=? and e.ts<? order by e.seq''', window):
    print(row)
miss = " from events e where e.kind='drain.checkpoint-not-restarted' and e.ts>=? and e.ts<?"
print(s.execute("select count(*), max(json_extract(payload,'$.consecutive_cycles'))" + miss, window).fetchone())
for row in s.execute('''select json_extract(r.value,'$.site'), count(*),
    max(json_extract(r.value,'$.max_age_ms')) from events e, json_each(e.payload,'$.open_reads') r
    where e.kind='drain.checkpoint-not-restarted' and e.ts>=? and e.ts<? group by 1''', window):
    print(row)
PY
```

## What We Have Tried

Verified 2026-12-21. `git merge-base --is-ancestor <commit> HEAD` passed for the changes below. `git show <commit> | git patch-id --stable` matched the first four patches to their pre-rewrite versions. Use these reachable revisions. The focused command below passed in both packages. It measures the named paths, not subsequent consumer throughput.

| Change | What moved and what remains unproved |
| --- | --- |
| Release unleased slots after unclean node endings (`2b0657e1`) | Timeout, interruption and reclaimed leases free capacity. Clean handoffs retain it. The test disables the paused-work hook. Replay the paused workflow with an older parked landing call in task 2. |
| Release a design slot on an open owner question (`989a99b2`) | The unleased design case passes. This does not classify unread answers or prove the owner sees the question. |
| Release ordinary slots for unleased work behind the cutoff (`77aa4a77`) | The planner case passes. Freeing a slot cannot admit an excluded consumer request. |
| Build the receipt fixture's landing tools explicitly (`24d30fc3`) | The gate lookup error test reaches its intended failure path and passes. It does not exercise the sandbox lock in task 4. |
| Expose cutoff counts, source breakdown, independent membership marker, filter and statusline (`2946ab60`) | The competing-hold marker test passes. Task 13 now verifies this work instead of launching a second implementation. Role counts and capacity classification remain separate checks. |
| Use the staged base (`a5e1c120`), item seat (`fd6f9760`), refreshed retry base (`047837c4`) and repeat breaker (`d629554f`) | Existing focused tests pass. Reproduce the reported settlement, process request, checkout and restart in tasks 7 through 10 before proposing another patch. |

```sh
(cd tools/tillr-drain && go test -count=1 ./internal/planner ./drain -run '^Test(CollectActiveAgentPools|UnleasedDesignBlocked|DSTReceiptGateLookupError|WhyBehindCutoff|WorkThenJudgeHonorsItemSeat|ConflictAnswerWriteScope|ConflictAnswerAfterTrunkObstacleReturn|OrphanedConflictCheckRepeat|WorkThenJudgeNormalExitFailure)')
```

**Ruled out for this snapshot:** five ordinary workers overrunning a four-worker limit (one was express), and an empty queue (650 open). A later sync restored some rank tokens but did not prevent the next rewrite. Do not use sync as the repair. Publication, consumer resolution and the effect on a fresh hour remain unmeasured here.

### Landed batches, 2026-12-21 UTC

`git log --oneline 2946ab60..cbaf74cf` identifies the changes below. All results are fresh checks on the combined revision, not reconstructed pre-dispatch results. Run `go test -v -count=1 -run '<test prefix>' <package>` from the owning module using the named cases below and in the task rows. `tillr-item --version`, `tillr-drain --version` and `tillr-view --version` all reported `cbaf74cf`, built at 04:56:12 UTC.

| Work | Observed result |
| --- | --- |
| Batch 1, tasks 1 to 3: bounded placement `34eb4ed0`, paused slot `99b8cc2c`, long judge `797de3e3` | `TestPlaceLastExhaustedGap` passed but covers a different boundary from the unranked tail. `TestCollectActiveAgentPoolsReleasesIntakePaused` left four ordinary slots occupied and retained a genuine fifth handoff. `TestWorkThenJudgeLongNormalExitFailure` recorded the refusal and selected attempt two. |
| Batch 1, tasks 4 to 6: shared gate slots `3e76019f`, retired checks `5818a0c8`, skipped targets `6e931ad4` | `TestHeavyCheckSlotsUseSharedLaneCache`, `TestFixerResolveRetiredHeavyChecks` and `TestSyncReportsSkippedOpenRoadmapEntries` passed. The read-only common directory did not block the slot test. Retired checks cleared; declared failures and unknown verdicts stayed visible. The `.mjs` diagnostic included path and reason. The separate runner check `TestPiPauseAtGapAndStraggler` passed both restart cases (`0789b9b6`). |
| Batch 2, tasks 7 to 9: resumed base `b9f9763d`, seat `af811761`, restage `ff561eef` | `TestStagedBaseFences` accepted the single design edit and rejected the scope escape. `TestWorkThenJudgeSeatDispatchAfterRetry` dispatched `tricky`, `review`, `tricky` on both workflows. `TestConflictAnswerRestageAfterTrunkObstacle` matched checkout and base to trunk on three retries. |
| Batch 2, tasks 10 to 12: orphan recovery `f88f2a9f`, tooling `2ad64928`, findings `2c96ef81`, `8472bbaa`, `54583b6d` | `TestOrphanedConflictCheckRepeat` recovered once across restart, then held on the second loss and third pass. `TestTrunkReleaseKeepsTooling` kept the wait on unrelated green; `TestToolingDefectTerminalState` cleared it on terminal resolution. `TestWorkThenJudgeNextBuildBrief` kept the four current findings, not stale ones. `TestVerifyNotDoneReturnsThreeDistinctFindings` passed. |
| Batch 3, tasks 13 to 16: inspection `2946ab60`, roles `4d3c6f41`, capacity `53be8a0a`, open members `768d742b`, pack `7203b976` | `TestWhyBehindCutoff`, `TestRunningCapacityIsReportedByRole`, `TestAgentLimitWaits`, `TestMilestoneCutoffUsesOpen`, `TestMilestoneCutoffRejectsMilestone` and `TestReadCutoffRefreshesMilestone` passed. Seven waits counted as zero stuck. An empty milestone was refused. The frozen comparison below found gaps these tests miss. |
| Batch 3, tasks 17 and 18: reuse the pass `929452a4`, owner hold `99524aa5` | `TestObserveCutoffStalledReusesPassSnapshotFor650Items` passed with the database renamed after planning: 325 per side, observer under 200 ms. `TestWorkflowOrderOpenOwnerQuestion` distinguished a published question from an unread answer. `TestHeavyLoopSelfHealsDeadSupervisorCleanupMarker` also passed for dead and live supervisors (`aef4c1d7`). |
| Corrective batch: contracts `fb773bf4`, placement `6659dbbd` and `b0ba45bf`, status `91f9d10c`, settlement `cbaf74cf` | All three drain contracts passed. Placement passed, status failed in part and both settlement cases advanced as detailed below. |

Contract replay: `(cd tools/tillr-drain && go test -v -count=1 -run '^Test(EventContractTillrDrainKinds|ContractNameSets|ContractDrainSurface)$' .)`.

**Delivery credit at `cbaf74cf`:** 0 of 9 verified here, not a claim that zero tickets are resolved. The local roll and fixture results do not establish publication, reproduction in each consumer and Flapboard resolution. The coordinator still needs those three records by task. The unattended 60-minute trial has not started.

### Crowded fixture

On 2026-12-21, both `TestPlaceAfterRankedQueueDoesNotUseUnrankedTailAsOpenBoundary` and `TestPlaceAndRoadmapSyncPreserveUnrankedTail` had passed in `tools/tillr-item/item`. The first checks placement only; the second uses a smaller partial sync. To check both steps together, seed a disposable store with the first test's 649 ranks and 64 empty ranks, marking all 713 as roadmap rows. Include the drain schema: the item-only store initially lacked `drain_sessions`. Set `tillr-drain cutoff --stop-after item-ranked-082` (`a00082`). Pass `--store` with the fixture path to every command. Compare `SELECT item_id,rank FROM items ORDER BY rank='',rank,item_id` and `tillr-drain why --above-cutoff --json` for the original IDs before and after each command:

1. Add the unranked alert and run `tillr-item place --item item-request-fce7bd8f56 --to last --by tillr-alert-route --via tillr-drain`. Position **650**, rank `z00565m`. Zero changed ranked rows, zero changed tail rows, same 83 admitted IDs.
2. Run `tillr-item sync --root . --json` on that store. Zero changes in either group, same 83 IDs and same alert rank. Sync imported additional rows: position 1,165 of 1,232 overall, still 650 within the fixture. This tests the specified order, not the exact historical branch at event 280068.

### Frozen comparison

**2026-12-21, 05:00:21 UTC, event 287014.** One SQLite backup from the read-only connection, with copied loop records and question index. The database checksum matched before and after the reads. The snapshot WAL ended at zero bytes. Use the same `--store` for `tillr-drain cutoff --status --json`, `tillr-drain why --json` with and without `--above-cutoff`, `tillr-view running` and `tillr-view statusline`. Pin `--now` where supported and inspect text and JSON. The copied backend policy failed validation because it omitted the `scout` mapping. Both `why` reads used the default without `--policy` and warned of a stale question index. Do not infer live dispatch eligibility from these rows.

- **Cutoff passed.** Both paths ended at `item-external-ticket-bridge-etb8`, `r-00080`, not the closed `r-00090` design. The filtered ID set exactly matched the 112 unmarked rows of 651 (539 behind). Of 112, zero ran or were ready, two waited for `no-lane`, 86 were stuck and 24 had reason `blocked`. Neither capacity wait counted as stuck.
- **Admission failed.** Rebuild `countStatuslineQueue` by excluding blocked items and open dependency edges other than `derived_from`. That gives 344 queued and 307 blocked. Intersect those 344 IDs with the filtered rows: **54**, not the displayed **53**. `milestoneCutoffHold` exempts the generated repair `heavy-repair-go-sig-tools-tillr-github.com-mschulkind-oss-til-3` at `zi2zi2hu`; the statusline uses rank alone. Comparing 53 directly to 112 would mix populations.
- **Roles partly reconciled.** `why` counted three leases: two examinations and one worker. `running` identified that worker as the orphaned repair awaiting recovery, not a live process. Ordinary 0/4, express 0/1, triage zero, two examinations. The statusline showed 0/4. The two examining requests were the two `no-lane` rows.
- **Exit labeling failed.** `running` reported a current heartbeat but called five December 20 exits a stuck drain and recommended restart. At 2 minutes 55 seconds, the session was inside `repeatedStopRecoveryWindow` with examinations but no active new run. `TestRunningHealthySessionLabelsPriorRepeatedStopsHistorical` passed with a new worker, not this case.
- **Two tests failed.** In `tools/tillr-drain`, `go test -count=1 ./drain -run '^Test(WhySplitsSummaryStalledAboveCutoff|WhySummaryJSONCarriesCutoffBannerWhenStalled)$'` selects the failures. Both fixtures use `no-lane` to expect a stuck hold and banner. `Classify` correctly returned one capacity wait, zero stuck and no banner. Preserve the capacity rule and test the banner with a genuine blocker.

### Live settlement and checkpoints

**2026-12-21, 04:56:12 to 05:03:22 UTC, events 286861 through 287174.** Separate the build timestamp from `drain.build-started` at 04:57:25 UTC (event 286918). Query `events` by `object_id` and `kind` in these ranges and join `landings` as in the hour probe. Both `TestSettleRebasedBaseRemovesReceiptWithNonAncestorStagedBase` and `TestAcquitRedDoesNotReattachTerminalFixer` passed.

- From 03:20:45 until the roll, `item-request-c52ca99aeb` had 157 `drain.item-fault` events containing `effective_base_sha`. Two more came before the new session (286878 and 286903), zero after it started. The drain cleared the fault at 286924, examined the refusal and raised a repeated no-op conflict for design at 286959. The item remains blocked, not delivered.
- After `fixer-main-0789b9b6bbe4-af04a4` resolved at 284215, `item.update` payloads through 286860 named it in `waiting_on` 14 times each for `item-request-6a89317121` and `item-request-b125739b71`. From 286861 through 287174 the same query found zero reattachments. Both landed (`final`, `landed`, events 287049 and 287124). These were already in flight, not a preselected trial pair.
- The hour probe restricted to this roll window found **16 missed checkpoint restarts**, ten in the new session with a streak of ten. In that session `readPassPlansStore` appeared six times (oldest 794 ms), `reconcileOrphanedConflictChecks` reached 4,440 ms. Across all 16 misses `observeCutoffStalled` appeared zero times in `open_reads`. At event 287110 the WAL was 65,829,392 bytes. The shorter observer did not restore checkpoints. This is not a full comparison hour.

### Post-roll verification

**2026-12-21, 05:39:47 UTC (12:39:47 AM EST), event 288678.** Both `tillr-drain --version` and `tillr-view --version` reported `aadab2cd`, built at 05:38:20 UTC. The session started at 05:38:59.961 UTC (`drain.build-started`, event 288638). Repeated the five [frozen comparison](#frozen-comparison) commands on one SQLite backup with copied loop records, `--now 2026-12-21T05:39:47Z` where supported and the copied `--questions-index` without `--policy` for both `why` reads. Both returned the same event watermark. `sha256sum -c` passed after the reads and the backup WAL was empty. These rows measure reporting, not dispatch eligibility.

- **Admission passed** (`583ff948`). The cutoff and both `why` responses ended at `item-external-ticket-bridge-etb8`, `r-00080`. The filtered IDs exactly matched all 110 unmarked rows of 649, with 539 behind. Rebuilding the queue as above gave 345 queued and 304 blocked. The intersection was **52**, matching `statusline`. Rank alone gave 51. The same generated repair at `zi2zi2hu` accounted for the difference.
- **Capacity reconciled.** Of 110 admitted, 86 were stuck (40 retry breakers), 24 had reason `blocked`, and zero were ready, running or waiting for capacity. No `no-lane` row occurred in either `why` read. `TestClassifyAboveCutoffOutcomes` and `TestAgentLimitWaitsAreCountedSeparatelyFromStuckHolds` passed in `internal/cutoffsplit`, including `no-lane` as a wait. The one worker lease in `why` belonged to the orphaned repair awaiting recovery. `running` showed ordinary 0/4, express 0/1, zero triage and zero examinations. The orphan's PID was live on first inspection and dead on a later read. SQLite does not freeze process state.
- **Exit labeling still failed** (`4ac4c47f`). The examination ended at event 288662. Before a new worker started, `running` called five December 20 exits a `stuck drain` and recommended restart. The warning persisted at `--now 2026-12-21T05:39:47.500Z`, 303 ms after the heartbeat. Inside `repeatedStopRecoveryWindow`, `readRunningFromStore` marks prior exits historical only with a current examination or an active run started in the new session. In `tools/tillr-view`, `TestRunningHealthySessionLabelsPriorRepeatedStopsHistorical` passed with two examinations and no new worker at 2 minutes 55 seconds, as did its stalled and current-crash controls. Add the interval after the last examination to that replay. `TestRunningCapacityIsReportedByRole` and `TestStatuslineCountsGeneratedRepairBehindCutoffAsAdmitted` also passed.
- **Both banner tests and all three contracts passed.** Ran the two commands above in `tools/tillr-drain` with `GOMAXPROCS=2` and `-count=1`. The fixtures now use a genuine blocker (`7528b071`, pack `6e1b46db`).
- **Checkpoint recovery failed** (`aadab2cd`). From session start through 05:42:01 UTC, restrict the hour probe to `e.seq BETWEEN 288638 AND 288803`. Six missed restarts formed one streak, five with `fence_timed_out`. In `open_reads`, `readPassPlansStore` appeared four times (2,066, 114, 128 and 343 ms in event order), `releaseTrunkAcquittals` once (205 ms) and `reconcileOrphanedConflictChecks` zero times. One miss had no open reader. `os.stat('.tillr/state.db-wal').st_size` in the operating checkout and all six `log_bytes` values gave **65,829,392 bytes**. The planner still overlaps timeouts. Neither overlap nor file size proves the sole cause. `TestPassPlansModeAllowsCheckpointRestartWhilePlanning`, `TestReconcileOrphanedConflictChecksReleasesReadBeforeVerdictIO` and `TestInputVersionSnapshotMatchesPerItemReads` passed in `./drain`. This short window cannot establish the matched hour.

### Idle replay and WAL reuse

**2026-12-21, 06:01:43.614 UTC (1:01:43.614 AM EST), event 289668.** `tillr-view --version` and `tillr-drain --version` reported `3cc9da6e`, built at 06:00:34 UTC. The new session started at 06:01:09.096 UTC (`drain.build-started`, event 289641). Repeated the five [frozen comparison](#frozen-comparison) commands on one SQLite backup from a read-only connection, with copied loop records and question index, no `--policy` and `--now 2026-12-21T06:01:43.614Z` where supported. Both `why` reads and `running` agreed on the watermark. `sha256sum -c` passed and the backup WAL stayed empty.

- **Exit labeling failed again.** After the examination ended at event 289664, `running --json` reported a current heartbeat at 06:01:43.314 UTC. At 300 ms past that heartbeat and 34.518 seconds into the five-minute `repeatedStopRecoveryWindow`, `running` labeled five December 20 exits a `stuck drain` and recommended restart. The JSON lacked `repeated_stop_historical`. `git diff --exit-code aadab2cd..3cc9da6e -- tools/tillr-view` returned zero with no changes. Task 14 still needs the idle case in `readRunningFromStore` and `TestRunningHealthySessionLabelsPriorRepeatedStopsHistorical`. Preserve the stalled and current-crash controls.
- **Admission and roles passed.** All three cutoff responses matched `item-external-ticket-bridge-etb8` at `r-00080`. The filtered IDs exactly matched the 110 unmarked rows of 649 (539 behind). Of 110, 86 were stuck (40 retry breakers), 24 blocked and zero running, ready or waiting for capacity. Rebuilding the queue as above matched `statusline`: 52 of 345 admitted, including the repair at `zi2zi2hu`, and 304 blocked. `SELECT lane_id FROM lanes WHERE state='leased'` and the one worker lease in `why` both matched that orphan awaiting recovery. `running` showed ordinary 0/4, express 0/1, zero triage and zero examinations. `statusline` showed 0/4.
- **Checkpoints improved.** This roll batched local hold reads (`34f1f348`), preserved hold refresh (`fccd5d1a`) and retried checkpoint races (`d9e310c7`). Compare the first 180 seconds of each session with the hour probe, starting at the `ts` of events 288638 and 289641 respectively. Misses fell from six to zero and `fence_timed_out` from five to zero. The new interval through event 289795 had no `open_reads` samples, so it cannot establish live `readPassPlansStore` durations. Read-only Python probes at 06:03:05, 06:03:17 and 06:04:18 UTC showed the WAL checkpoint sequence advancing from 1 to 2 to 3, with 488, 69 and 19 committed frames respectively. Read the fourth big-endian word of the WAL header and `mxFrame` from the two matching WAL index headers. `os.stat('.tillr/state.db-wal').st_size` stayed at **65,829,392 bytes**. SQLite [reused the log](../reference/store-checkpoint-restart.md#1-invariants-and-sqlite-wal-restart-conditions) without shrinking the file. The matched hour remains open.
- **Focused checks passed.** With `GOMAXPROCS=2`, ran `go test -v -count=1 -run '^TestRunning' .` in `tools/tillr-view` (36 top-level passes, including the examination case). In `tools/tillr-drain`, the three contracts above passed. `go test -v -count=1 ./internal/storelog` passed the concurrent-reader restart and 13 other tests. Two unrelated write-accounting tests skipped for lack of block-backed temporary storage. `go test -v -count=1 -run '^Test(ReadPassPlansStore650ItemsReleasesFenceForCheckpoint|PassPlansModeAllowsCheckpointRestartWhilePlanning|ObserveCutoffStalledReusesPassSnapshotFor650Items)$' ./drain` passed. The 650-item planner fixture kept each measured read under 200 ms and restarted without a fence timeout.

### Healthy idle session

**2026-12-21, 06:07:15.007 UTC (1:07:15.007 AM EST), event 289959.** `git diff --stat 3cc9da6e..181705d1 -- tools/tillr-view` showed changes to `running.go` and `running_test.go` (51 insertions, 11 deletions). `tillr-view --version` and `tillr-drain --version` reported `181705d1`, built at 06:06:03 UTC. The new session started at 06:06:32.063 UTC (`drain.build-started`, event 289919).

Repeated the [frozen comparison](#frozen-comparison) on one SQLite backup from a read-only connection. Used copied loop records and question index, no `--policy` and `--now 2026-12-21T06:07:15.007Z` where supported. Both `why` reads and `running --json` agreed on the watermark. `sha256sum -c` passed and the backup WAL was empty.

- **Idle display passed.** After the examination ended at event 289943, the session was 42.944 seconds into the five-minute `repeatedStopRecoveryWindow`. The heartbeat was 745 ms old. With zero active runs and zero examinations, `tillr-view running` showed `historical loop exits (current session healthy)` for all five December 20 exits. The text contained neither `stuck drain` nor `restarts with tillr-drain loop`. In JSON, `loop.repeated_stop_historical` was `true`. The historical record still carries the old restart advice in `loop.repeated_stop.next`. Readers must check the historical flag before treating that field as current advice.
- **Admission and roles passed.** All three cutoff responses matched the last open Milestone 2 item, `item-external-ticket-bridge-etb8` at `r-00080`. The filtered IDs and reasons matched all 110 unmarked rows of 649 (539 behind). `class_source` identified 95 planner and 15 store rows. Of 110, 86 were stuck (40 retry breakers), 24 blocked and zero running, ready or waiting for capacity. Rebuilding the queue as above matched `statusline`: 52 of 345 admitted, including the repair at `zi2zi2hu`, and 304 blocked. The sole leased lane in `lanes` and worker lease in `why` matched that orphan in `running`. Live capacity was ordinary 0/4, express 0/1 and zero triage. `statusline` showed 0/4.
- **Controls passed.** In `tools/tillr-view`, `GOMAXPROCS=2 go test -count=1 -run '^TestRunning' .` passed. With `-v`, all 36 top-level tests passed, including `TestRunningHealthySessionLabelsPriorRepeatedStopsHistorical` with idle, examining, stalled and current-session crash cases.

### Missed restarts after the view fix

**2026-12-21 UTC.** Split the hour probe at `drain.build-started` and check `payload.session_id`. Between the build at 06:06:03 and the session change at 06:06:32.063, the previous session missed five consecutive restarts (events 289892 through 289909). All five had `fence_timed_out`. Four listed `readPassPlansStore` (oldest 1,911 ms), one `observeSlotIdle` (154 ms).

**The new session also missed restarts.** Restrict the hour probe to the first 180 seconds from the `ts` of each build event. The previous session had zero misses (events 289641 through 289795). The new one had two through 06:09:32.063 UTC, end exclusive (events 289919 through 290073). At 06:07:32.262 and 06:07:33.263 UTC, events 289977 and 289978 formed a streak of two. Both recorded `fence_timed_out` with `readPassPlansStore` open for 260 and 235 ms respectively. Check whether the planner held the read across the checkpoint deadline before attributing the misses to it. This short window cannot establish the matched hour.

The [WAL header probes](#idle-replay-and-wal-reuse) at 06:07:00, 06:07:45 and 06:08:39 UTC returned checkpoint sequences 5, 1 and 2 with 428, 69 and 4 committed frames. The two WAL index headers agreed at each read. The sequence advanced after dropping to 1. These samples show reuse, not uninterrupted progress.

### Planner fence replay

**2026-12-21 UTC.** `tillr-drain --version` and `tillr-view --version` both reported `626063a8`, built at 06:17:50. The drain started the session at 06:18:20.011 (1:18:20.011 AM EST), `drain.build-started` event 290553.

**Planner timeouts fell from two to zero in the first 180 seconds.** Repeat the [previous comparison](#missed-restarts-after-the-view-fix) through 06:21:20.011 UTC, end exclusive (events 290553 through 290716). Count missed restarts with `fence_timed_out` true and `readPassPlansStore` in `open_reads` for the build event's `session_id`. Total misses fell from two to one. At 06:20:20.225 UTC, event 290668 recorded a timeout with only `triage.ReleaseTrunkObstacleHolds` open (429 ms). `withPollReaderMode` appeared in `read_starts` only.

`git grep -n ReadWALFenced 626063a8 -- tools/tillr-drain` shows that `readPassPlansStore` uses the new fence. `ReleaseTrunkObstacleHolds` calls `ReadTx` directly. The planner wait (`WALReadFenceWait`, five seconds) and the store's `checkpointFenceBudget` (250 ms per cycle) are separate. Replay the triage read across a checkpoint and measure the time in `ReadLostCommit` and `obstacles.Read` before assigning cause. The age at observation does not measure how long the checkpoint waited.

Extending both windows to five minutes (events 289919 through 290169 and 290553 through 290824, new window ending at 06:23:20.011 UTC exclusive) gave **four planner timeouts before, zero after**. Total misses fell from four to one and the longest streak from two to one. The full hour under comparable load remains unmeasured.

**WAL reuse resumed.** The [header probes](#idle-replay-and-wal-reuse) at 06:19:08, 06:20:34, 06:21:25, 06:22:23 and 06:23:26 UTC gave checkpoint sequences 11, 2, 3, 4 and 5 with 631, 97, 4, 1 and 3 committed frames. Both index headers agreed and their salts matched the WAL at each sample. The file stayed at 65,829,392 bytes. The sequence advanced three times after the drop to 2. This shows reuse after the miss, not an uninterrupted series of restarts.

**Frozen inspection passed** at 06:20:42.906 UTC. Repeated the five [frozen comparison](#frozen-comparison) commands with copied loop records and question index, no `--policy` and `--now 2026-12-21T06:20:42.906Z` where supported. Both `why` reads and `running --json` agreed on event 290679. `sha256sum -c` passed and the backup WAL stayed empty.

- All three cutoff responses ended at `item-external-ticket-bridge-etb8`, `r-00080`. The filtered IDs and reasons matched the 110 unmarked rows of 650 (540 behind). Of 110, 95 came from the planner and 15 from the store. There were 86 stuck holds (40 retry breakers), 24 blocked and zero running, ready or waiting for capacity. Rebuilding the queue matched `statusline`: 52 of 346 admitted, including the repair at `zi2zi2hu`, and 304 blocked.
- The one leased lane and the `why` worker lease matched the orphaned repair awaiting recovery. `running` showed ordinary 0/4, express 0/1, zero triage and zero examinations. At 686 ms past the heartbeat, `running` showed zero live runs and labeled all five old exits historical without a restart warning. `loop.repeated_stop_historical` was `true`.

**Focused checks passed.** Repeated the [storelog and three planner checks](#idle-replay-and-wal-reuse) and all three drain contracts with `GOMAXPROCS=2` and `-count=1`. In `internal/storelog`, 15 passed, including `TestWALKeeperWaitsForLongAndBackToBackReaders`. Two write-accounting tests skipped because neither temporary directory was block-backed. The [view controls](#healthy-idle-session) for idle, examining, stalled and current-session crashes also passed, as did role and generated-repair admission tests.

### Store fence replay

**2026-12-21 UTC.** `tillr-drain --version` and `tillr-view --version` both reported `7195e5ca`, built at 06:27:32. The drain started the matching session at 06:27:57.789 (1:27:57.789 AM EST), `drain.build-started` event 291102. `git show 7195e5ca -- tools/tillr/store` shows that the store now waits up to five seconds per cycle instead of 250 ms.

**Short checkpoint check passed.** Start the hour probe at each build event's `ts` and compare the first 180 seconds, end exclusive. Count all `drain.checkpoint-not-restarted` events and those with `fence_timed_out` true before inspecting `open_reads`. Check `session_id` against the build event. On `626063a8` (events 290553 through 290716), the one miss was the triage timeout at event 290668. On `7195e5ca` (events 291102 through 291258, ending at 06:30:57.789), there were **zero misses and zero recorded timeouts** across all readers, including `readPassPlansStore` and `ReleaseTrunkObstacleHolds`. Extending both windows to five minutes gave the same result: one triage timeout through event 290824 before, zero misses or timeouts through event 291377 after (06:32:57.789 UTC exclusive). With no miss samples, this cannot establish live read durations.

**WAL reuse passed.** The [header probes](#idle-replay-and-wal-reuse) at 06:28:33, 06:29:20, 06:30:03, 06:31:25, 06:32:03 and 06:33:05 UTC gave checkpoint sequences 10, 1, 2, 3, 4 and 5 with 449, 216, 6, 336, 5 and 53 committed frames. The sequence reset on the first observed restart, then advanced. The first salt increased by one at each step. Both index headers agreed and their salts matched the WAL. The file stayed at 65,829,392 bytes.

**Frozen inspection passed.** Repeated the [frozen comparison](#frozen-comparison) on one SQLite backup from a read-only connection with copied loop records and question index, no `--policy` and `--now 2026-12-21T06:29:21.234Z` where supported. Both `why` reads and `running --json` agreed on event 291180. `sha256sum -c` passed and the backup WAL was empty.

- The cutoff and both `why` reads ended at the last open Milestone 2 item, `item-external-ticket-bridge-etb8` at `r-00080`. The filtered IDs and reasons matched all 110 unmarked rows of 650 (540 behind). Of 110, 95 came from the planner and 15 from the store. There were 86 stuck holds (40 retry breakers), 24 blocked and zero running, ready or waiting for capacity. Rebuilding the queue matched `statusline`: 52 of 346 admitted, including the repair at `zi2zi2hu`, and 304 blocked.
- The sole leased lane matched the orphaned repair awaiting recovery, accounting for the one worker lease in `why`. Live capacity was ordinary 0/4, express 0/1, zero triage and zero examinations. At 1,249 ms past the heartbeat, `running` labeled five prior exits historical without a restart warning. `loop.repeated_stop_historical` was `true`.

**Focused checks passed.** With `GOMAXPROCS=2 go test -v -count=1` from the owning modules, `./store` passed 156 top-level tests, including `TestCheckpointWaitsFor450msStoreReader` and `TestAReadLeftOpenEndsTheFenceAtItsBound`. A subprocess helper skipped standalone. `./internal/storelog` passed 15, including both keeper tests. Two write-accounting tests skipped for lack of block-backed temporary storage. All three drain contracts, the three planner checks, both banner tests and the role, idle and generated-repair view controls above passed.

**Keep the matched hour open.** Adding `sum(json_extract(payload,'$.fence_timed_out'))` to the fixed baseline hour probe gave 67 timeouts in 78 misses, longest streak seven. At or after 07:27:57.789 UTC, compare misses, streaks, timeouts and reader ages with that hour. Use event 291102's millisecond timestamp plus 3,600,000 ms as the exclusive end. Check load and split at any session change before attributing results to a build. This idle inspection does not establish recovery under five-worker load.

### Batch 4 verification

**2026-12-21 UTC, `80557ae2`: all six focused replays and the three drain contracts passed.** `git diff --stat 478760ca..80557ae2` showed only `docs/roadmap.md`. From each owning module, run `GOMAXPROCS=2 go test -v -count=1 -run '^<prefix>' <package>` with the prefixes below. Use the [contract replay](#landed-batches-2026-12-21-utc) with the same CPU limit.

| Task and fix | Package and test prefix | Result |
| --- | --- | --- |
| 19. Dependency wait (`3eb4e12d`) | `tillr-item`, `./item`, `TestResolvedElsewhereDependencyWaitReleaseRequiresProof` | Commit evidence returned the waiter to the queue and prevented a stale wait. Unresolved and unproved blockers still held it. |
| 20. Alert settlement (`8cf5f7c9`) | `tillr`, `./watch`, `TestAutoSettleInvestigatedResolvedOnLanding` | The evaluator settled the linked `resolved-elsewhere` case once as `external-fix`. A queued item or missing link did not settle it. |
| 21. Retry authorization (`04841e82`) | `tillr-drain`, `./drain`, `TestAuthorizeRetryClearsOnlyRetryOwnedBlockedState` | Authorization cleared the verifier block and the next plan could run. An open owner question and an unmet dependency each survived. |
| 22. Lane recovery (`14793cca`) | `tillr-drain`, `./drain`, `TestStageRecovery` | Recovered the preserved lane on advanced trunk. Protected unknown files, an active lease and an active run. |
| 23. Silence watchdog (`e9046325`) | `tillr-run`, `./run`, `TestSilenceWatchdog` | A silent process with advancing CPU counters survived 600 ms against a 200 ms silence limit. Wedged children and an explicit wall limit still stopped work. This was a scaled test. |
| 24. Split decision (`478760ca`) | `tillr-drain`, `./drain`, `TestSplitNoSplitDecisionReusedForUnchangedRevisionOnly` | Attempts two through five reused one decision. Changing either candidate or base allowed another consultation. |

**Unattended recovery passed on the five specified replays.** In addition to task 19, reran `TestWorkThenJudgeLongNormalExitFailure`, `TestConflictAnswerRestageAfterTrunkObstacle` and `TestOrphanedConflictCheckRepeat` in `tillr-drain` (`./drain`) and `TestCollectActiveAgentPoolsReleasesIntakePaused` in `./internal/planner`. The rejected judge led to attempt two. Three restages used current trunk. The lost candidate triggered one automatic recovery, then a single hold naming the conflict, second run and operator action. Another restart added zero events before the test exercised explicit retry. The abandoned call freed the fifth slot while the clean handoff retained it. These transitions do not prove a consumer landing.

### Publication and consumer replays

**2026-12-21, 06:38 UTC.** `git ls-remote origin refs/heads/main` returned a tip one roadmap commit beyond `80557ae2`. After `git fetch --no-write-fetch-head --no-tags --refmap= origin refs/heads/main`, `git merge-base --is-ancestor 80557ae2 <advertised-tip>` passed. The same ancestry check against `80557ae2` passed for the fixes listed here and in [landed batches](#landed-batches-2026-12-21-utc), including the corrective and reporting fixes. All 24 tasks' changes are published.

`flapboard list --project tillr --limit 1000 --json` returned 432 reports. All 14 requested reports had status `resolved`. Their last comments (`flapboard show <id> --json`) named the published fixes. Ten reports map to **nine** contract cases: two cover the abandoned slot (task 2), then one each for tasks 3 through 10. The other four cover tooling waits, retry findings, role reporting and owner questions (tasks 11, 12, 14 and 18). Count the slot once. Its resolution does not settle the checkpoint question.

**Nine of nine local reproductions passed, zero of nine confirmed in the reporting consumers.** Reran the [named cases](#landed-batches-2026-12-21-utc) for tasks 2 through 10 at `80557ae2` with the Batch 4 command. The closing comments at 06:35:40 to 06:35:41 UTC cite tillr tests. In those ten threads the last comment was from tillr, without a subsequent consumer run on the published build. Obtain the consumer revision, reproduction command and passing result for at least six distinct tasks before claiming delivery.

### Checkpoints after Batch 4

**2026-12-21 UTC.** `tillr-drain --version` reported `478760ca`, built at 06:33:57. The session started at 06:35:02.353 (`drain.build-started`, event 291492). The hour probe restricted to events 291431 through 291897 (build through 06:42:14) found **one missed restart, zero fence timeouts**. The previous session had zero misses in this interval. In the new session's first five minutes (291492 through 291763), event 291695 at 06:39:05.546 recorded a streak of one, 625 frames, `fence_timed_out=false` and empty `open_reads` and `read_starts`. The [preceding build](#store-fence-replay) had zero misses in its first five minutes. This miss does not identify a blocking reader.

The [WAL header probes](#idle-replay-and-wal-reuse) at 06:36:15, 06:38:12, 06:39:25, 06:40:55, 06:41:16 and 06:42:17 UTC showed sequences 1, 3, 4, 5, 6 and 7 with 85, 72, 263, 594, 91 and 76 committed frames. Both index headers agreed and their salts matched the WAL throughout. The file stayed at 65,829,392 bytes. Reuse continued after the miss. Split the full hour at event 291492 and compare worker load before drawing conclusions.

### Trial admission

**2026-12-21, 06:42 UTC, event 291885. Do not start the clock.** `tillr-drain dispatch-scope --status --json` showed mode `all`. In the operating checkout, `tillr-drain why --store .tillr/state.db --above-cutoff --json` warned of a stale question index. Repeated with `uvx vantage-check index --format json` piped to the same command with `--questions-index -`. Of 110 admitted, **zero ready**, zero waiting for capacity, 85 stuck, 24 blocked and one running (a generated heavy repair). The landing join for events 291431 through 291897 returned zero rows. This was not a trial hour.

Match the rows to `request_words.words` by `item_id`. These are investigation candidates, not permission to clear holds:

- **Terminal definition sync** (`item-request-92ac9125b2`): `run-link-missing`. The judge passed on `run-item-request-92ac9125b2-a2-n2`, but the gate stopped on `stale-base` (event 160467). No refusal or landing linked to the run. The operator must reconcile the candidate and missing outcome before deciding whether to supersede the run. A manual retry cannot count as trial output.
- **Duplicate trunk commits** (`item-request-121ded3e24`, matt-pi): all three parts landed, but `closing-extend-item-request-121ded3e24-6` lacks `split-extension.json` (`why`, event 291800). Event 272804 records collection of that run's scratch. The drain needs valid extension evidence and a closing check. Do not count the parts as a final parent landing.
- **Paid probe usage** (`item-request-d718d5a217`, TokenBadger): the breaker stopped five non-converging attempts. Two fence refusals named a roadmap edit outside the owner question's allowed paths (events 204227 and 205308). The early landing at event 212706 published [the session persistence question](../design/tillr-closed-backend-probe.md#OQ-BP4), not the fix. The owner must decide it before any scope correction. Do not reset the breaker.

Keep the cutoff. Recheck for two independent ready requests after the underlying holds change. A ready status bucket on a held row is insufficient.

### Full checkpoint hours

**2026-12-21 UTC. Misses fell under load after the store fence change. The peak load did not match.** Repeat the hour probe with `e.ts` in milliseconds, end exclusive. For each later row, also require `e.seq` at least the listed start event. Count `fence_timed_out` as in the [store fence replay](#store-fence-replay). The last three hours overlap. Do not add their misses.

| Start to end UTC | Start event | Misses / longest streak / timeouts | Worker starts / gate verdicts / item updates |
| --- | --- | --- | --- |
| 02:20:45 to 03:20:45 | Fixed baseline | 78 / 7 / 67 | 22 / 3 / 1,951 |
| 06:27:57.789 to 07:27:57.789 | 291102 (`7195e5ca`) | 3 / 1 / 0 | 32 / 6 / 19 |
| 06:35:02.353 to 07:35:02.353 | 291492 (`478760ca`) | 3 / 1 / 0 | 34 / 6 / 20 |
| 06:54:08 to 07:54:08 | 292596 (restart request) | 2 / 1 / 0 | 29 / 6 / 7 |

Match each miss to `drain.build-started` by `payload.session_id`. The first session had zero misses. The second had one (291695). The third (`c7699076`, event 292597 at 06:54:08.852) had two: 293264 at 07:05:15.052 with 1,454 frames and 294367 at 07:25:26.052 with 1,081. All three had empty `open_reads` and `read_starts`. Neither planner nor cutoff observer appeared, versus 54 and three samples respectively at baseline. No reader age can be inferred from empty lists.

The reported starting WAL sequence was 19. The [header probe](#idle-replay-and-wal-reuse) showed 58 at 07:53:39, 59 at 07:53:49 and 59 on either side of the cutoff (07:54:06 and 07:54:11, 225 and 230 committed frames). Both index headers agreed, salts matched and size stayed at 65,829,392 bytes. The WAL stayed at 65,829,392 bytes across the misses too. This confirms reuse near the end. The start came from a separate observation. Do not infer 40 uninterrupted restarts across a session change.

Count `run.worker-started` (including triage), `drain.gate-verdict` and `item.update` by `kind`. For concurrency, clip `runs` intervals `[started_at, finished_at)` with `run_id LIKE 'run-%'` and `finished_at > 0` to each hour and count overlaps between successive endpoints. This excludes triage and an exited row with zero finish time. The baseline had at least five overlapping runs for 163 seconds. The last hour had four at most, with four for 628 seconds. These are recorded runs, not a live process census. More starts and gates show real work, but neither peak concurrency nor the baseline burst of writes recurred.

- [ ] **Task 17: matched hour.** The 650-item observer fixture passed under 200 ms. The live samples do not measure that duration. Repeat the hour with five workers and comparable store activity before closing this check.

### Loaded output hour

**2026-12-21, 06:54:08 to 07:54:08 UTC (1:54:08 to 2:54:08 AM EST): zero landing rows, zero qualifying finals.** Run the following through the same read-only connection. Use the timestamp predicate even for late records: event 295999 was a boundary check dated 07:48:44, recorded after the hour.

```sql
SELECT e.seq, e.ts, l.item_id, l.kind, l.result, l.run_id
FROM landings l JOIN events e ON e.seq = l.event_seq
WHERE e.seq >= 292596 AND e.ts >= 1797836048000 AND e.ts < 1797839648000
ORDER BY e.seq;
```

**The clock started too late for contract credit.** Trace `events` by `object_id` and `json_extract(payload,'$.item_id')`, in sequence order, matching `runs.run_id` and `runs.item_id`. Before the restart, the operator reordered the express pair (292466 and 292467). Their first workers started at 06:53:06 and 06:53:07 (292522 and 292526). Both had already raised conflicts and started design answers (292579 and 292590). The shard worker and heavy repair also carried over. This hour measures what happened to those four, not a fresh pair timed from before dispatch.

- **Directory store path (`item-request-f46a9ded22`).** Attempt 1 asked whether to normalize or refuse a directory (292571). Attempt 2 amended the request to require explicit refusal and closed the conflict (293078 to 293094). The first failed offer in the hour was `left-undone-invalid` (293173): attempt 3 named standard criterion `c4` instead of a filer criterion. Attempt 4 recovered, passed through judge to candidate (293306), then failed the gate (293546). Both `go-affected` and `go-test-tillr-view` failed on the base too (293549 and 293571). The drain refused `trunk-already-red`, blocked the item and kept the candidate (293576 to 293578). Repair the base and let the drain recheck that candidate, not rebuild the request.
- **Scout instructions (`item-request-25fb184e21`).** Attempt 1 raised a definition conflict (292551). The attempt 2 answer passed its gate (293189), but the check contradicted the proposed D-RD8 entry (293256): the registered Claude scout had Read, Grep and Glob, not LS or Bash. Exempting a hook cannot grant a tool. Attempt 3 passed its answer gate (293370), then the check returned an obstacle without a next actor (`missing-output`, `missing-actor`, 293412 to 293415). The drain preserved the work and raised the conflict again. The designer should compare the preserved answer with `agents_json.scout.tools`, correct any remaining mismatch and require an evidenced check verdict or an obstacle naming the next actor.
- **Shard timeout (`item-request-3f468ef455`).** Attempt 5 started at 292501. Settlement refused a `no-op` offer that lacked a commit or did not name a new HEAD on the staged base (292683). A repeat of attempt 1 raised a conflict (292688). Attempt 6 amended `c5` and closed it (293916 to 293925). Judges refused attempts 7 and 9 for incomplete deadline propagation and abandoned work during teardown (294221 and 294737). Attempt 11 left `c5` undone. Design rejected that deferral on attempt 12 (295479 and 295480). Attempts 8, 10 and 13 each returned `no-split` on different candidates (294401, 294849 and 295684). Attempt 14 started at 295694 and was active at cutoff (295937). Its finish at 07:55:04 (295998) and another `c5` deferral (296004) fall outside. Finish the cancellation and join paths in `joinOwned` and `dispatchContinuation` and test timeout with work in flight against the checklist at 295480. Do not waive `c5`.
- **Generated repair (`heavy-repair-go-sig-tools-tillr-github.com-mschulkind-oss-til-3`).** The restarted worker began at 292310 and finished at 294552. Its candidate already matched trunk (294557). The drain recorded `done` and `resolved-elsewhere` at 07:28:14 (294563 and 294564). No failed transition or further unlock here. This is neither a landing nor consumer work.

**Separate settlement fault.** `SELECT seq,kind,object_id,payload FROM events WHERE seq BETWEEN 292596 AND 296110 AND kind LIKE '%fault%' ORDER BY seq` returned two rows, both in the hour. The new build cleared the old fault at 292602. At 292619 it raised `settle-failed` again for the same part of `item-request-fc4dfae20a`. The `no_change` call for `run-item-part-32d709900c702cb112028805562b2-8f1aae7afa92c410-a5-n1` did not match its staged base at HEAD. Compare the saved call, staged base and lane HEAD in isolation before any retry. The later alert resolution (295964) is not a settlement record.

### Preserved candidate and trunk repair

**2026-12-21 UTC. Start with the failing banner shared by both fixers.** The drain created `fixer-main-c76990767a42-af04a4` at 293572 and attached the store request to it. The companion view fixer `fixer-main-c76990767a42-a1b3e9` (293574) failed its named check at 293726 and raised an owner objection at 293763.

The attached fixer first tried an unsupported `left_undone` on a generated item (294190), then submitted successfully. Its targeted check passed, but the ordinary gate failed (294297): `TestContractItemPackageNamesAreListed` lacked `item.ReadSplitCalls`, `TestContractRejectionRules` differed and `TestStuckDrainBannerClearsAfterRecoveryWindow` expected a stuck banner on a healthy session. Retry 1 passed the targeted check, then failed the banner and `TestPlaceRespacingRetainsUnchangedTargetReceipt` (receipt 2 instead of 77, 294460). Retry 2 tried the refused commit again (294496), named the owner and stopped with a preserved design conflict (294506 to 294509).

1. Replay `go -C tools/tillr-view test -count=1 . -run '^Test(StuckDrainBannerClearsAfterRecoveryWindow|RunningHealthySessionLabelsPriorRepeatedStopsHistorical)$'`. Reconcile the old five-minute banner expectation with the healthy-session contract through the existing objections. Keep the stalled and current-crash controls. For the receipt case, first check whether `intervalInsertionKeys` actually preserves the fixture's target rank before changing `insertOrdered`.
2. Check the complete candidate failure list, not just the fixer summaries. In the operating checkout, `rg -- '--- FAIL:' .tillr/loop/run-item-request-f46a9ded22-a4-n2/change-logs/09-go-affected.log` returned the four tests above plus `TestContractExpectedReaderSymbols` (missing `MilestoneCutoff`) and `TestSilenceWatchdogDoesNotTriggerWhileProcessTreeIsBusy` (`stream-silence`). The earlier focused watchdog pass did not hold here. Reproduce all six on the base and candidate separately before assigning cause. Require both failed checks to pass before releasing the preserved candidate.

### Trial 2 audit

**2026-12-21, 09:32:56 to 10:32:56 UTC (4:32:56 to 5:32:56 AM EST): one qualifying final.** Repeat the [landing join](#loaded-output-hour) and [checkpoint counts](#full-checkpoint-hours) with `e.seq >= 301329 AND e.ts >= 1797845576000 AND e.ts < 1797849176000`. Trace `events` by item and run as above. The two preselected express requests were in queue at `01trial1` and `01trial2` (301327 and 301328). The loop was absent at 301329. The restart request and build `6c701829` followed (301330 and 301331). `min(runs.started_at)` by item gave 09:33:41 and 09:33:42 UTC, both after the clock started.

All three rows had `kind=final`, `result=landed`. Only the first completed a named request.

| UTC / event | Item | Trunk result |
| --- | --- | --- |
| 09:42:33 / 301900 | `item-request-da96eb2202` | `c283d14d`, landed the refusal alert routing fix. |
| 10:07:56 / 303468 | `item-part-7097e318785617f9eb481ef2ee26eb1fc0cc82f868b93a49cfdc5d2cea6a86d9` | `02e4525a`, split part only: seat and dispatch reason. |
| 10:18:04 / 304149 | `defect-7d7047522440` | `d684389f`, generated lock test repair, not consumer output. |

**The second request remained blocked.** The judge first flagged the configured template at 301837, then the bundled template at 302912. The drain split `item-request-dd2d7427c9` at 303068 and 303069. Its other child, `item-part-fa6f921bb8b2fe6433131044a7827b5bcd522b241d1466ba023cd48556ab4bf2`, returned to `in-queue` after the repair (304175 and 304176). Two infrastructure errors followed (304288 and 304551). The next candidate failed `go-affected` at 10:31:40. The base replay passed (304973 to 304976).

**Next:** Replay `TestReadOnlySplitBrief` cases under the same `go-affected --landlock` check. In event 304976's `checks`, the stager tests got `permission denied` reading both the Git Lean and bundled templates. Make both readable in the test fixture without weakening the sandbox, then verify the child and parent closing check. A later landing cannot change this hour.

**WAL:** 13 missed restarts, longest streak three (302960 to 302962), zero fence timeouts and empty `open_reads` throughout the misses. The [same overlap calculation](#full-checkpoint-hours) peaked at two runs for 839 seconds. There were 33 worker start events, eight gate verdicts and 12 item updates. Task 17 still lacks comparable load.

**Consumer delivery, 10:34 UTC:** Repeated the [Flapboard list and show checks](#publication-and-consumer-replays) on all 18 reports updated since 06:35:39 UTC. The ten resolved threads for tasks 2 through 10 still ended with tillr's comments. The only consumer confirmation was from yolo-jail at 08:34:58 UTC on `b54710065c`: `tillr-view status --store .tillr` identified the directory and named `.tillr/state.db` instead of reporting `disk I/O error (10)`. This verifies the [earlier directory request](#loaded-output-hour), outside the nine. Six distinct in-scope consumer replays are still needed.

### Trial 3 audit

**2026-12-21, 10:57:16 to 11:57:16 UTC (5:57:16 to 6:57:16 AM EST): one qualifying final.** Repeat the [landing join](#loaded-output-hour) and [checkpoint counts](#full-checkpoint-hours) with `e.seq >= 306430 AND e.ts >= 1797850636000 AND e.ts < 1797854236000`. After the stop request (306428), the operator placed `item-request-2b64d60e83` at `01t3a` (ordinary, 306429) and `item-request-2eb48560e4` at `01t3b` (express, 306430). The restart and build `2ba67054` followed at 10:57:44 (306431 and 306432). First starts by `min(runs.started_at)` were 10:58:08 and 10:58:07 respectively.

Both rows had `kind=final`, `result=landed`:

| UTC / event | Run | Trunk result |
| --- | --- | --- |
| 11:04:41 / 306920 | `run-fixer-main-2ba6705407a3-a1-n1` | `7a4911c8`, generated stager input repair, excluded. |
| 11:12:59 / 307491 | `run-item-request-2eb48560e4-a4-n2` | `7dba79b4`, scoped heavy cleanup to the run. Counts for express. |

**The ordinary request hit four failures across six numbered attempts.** Match `runs.run_id` to `events.object_id` for `drain.refusal` and apply `ReadCircuitBreakerStatesForItems`. On a copy from the read-only connection after the hour (event 310085), `tillr-drain why --store <copy> --json --now 2026-12-21T11:57:16Z` at `3417a0e7` showed `retry-circuit-breaker`: four failures, 3,718,275 of 15,000,000 tokens. The `runs` and refusal queries showed no further attempts for either held item through that snapshot. The four charged runs all exited zero.

| Run suffix / event | Why it counted |
| --- | --- |
| `a1-n2` / 306624 | Judge requested changes. `sleep 30` could expire under load and signal zero could succeed for a dead, unreaped child. Require a reply after `run.Exec`. |
| `a3-n2` / 307438 | Judge requested changes. If the child exited after signaling ready, opening the release FIFO for writing could block before the timeout. |
| `a4-n2` / 307581 | Judge requested changes. After a successful write, `execDone` can win the `select` before `releaseDone`. Notification order cannot prove premature exit. |
| `a6-n1` / 307762 | Settlement refused `left-undone-invalid` before review. The offer (307760) reported nothing left undone but listed `c3`, a standard criterion, not a filer criterion. |

Attempt 2 passed review but `go-edges` failed on trunk (`trunk-already-red`, 306857, acquitted). After the repair, the old candidate failed again while the repaired base passed (306995 to 306997). Attempt 5 answered `no-split` (307640), not a failed build.

**Smallest next replay:** `git diff refs/tillr/runs/run-item-request-2b64d60e83-a{4,6}-n1 -- tools/tillr-run/run/children_test.go` shows that attempt 6 fixed the notification race but restored `sleep 30` and signal zero. Start from attempt 4's preserved `TestExecLeavesConcurrentForeignRunChildAlive` (307583). Keep its child reply and wait separately for bounded release and completion. Exercise early exit and both notification orders. Verify the offer with no `left_undone` entry for satisfied criteria before considering another trial.

**Trial 2 carryover:** The same `why` read held `item-part-fa6f921bb8b2fe6433131044a7827b5bcd522b241d1466ba023cd48556ab4bf2` at five failures against four: gate (303937), tooling defect (303997), two provider errors (304282 and 304545) and template gate (304976). The template grant in `2ba67054` did not reset that breaker. The hour's `runs` by item and landing join returned zero starts and zero landings. Replay the preserved part under `go-affected --landlock` on repaired trunk before revisiting the hold or parent closing check.

**WAL:** 17 missed restarts, longest streak three (309016 to 309018), zero fence timeouts and empty `open_reads` on every miss. The [same overlap calculation](#full-checkpoint-hours) peaked at three runs for 13 seconds. There were 25 worker starts, five gate verdicts and seven item updates. Task 17 still lacks comparable load.

**Consumer delivery, 11:58 UTC:** Repeated the [Flapboard list and show checks](#publication-and-consumer-replays). All ten resolved threads still ended with tillr's comments. The only report updated since 10:34 UTC concerned a between-node rebase loop, outside the nine. Zero confirmed consumer replays, six needed.

### After Trial 3: what reached trunk

**2026-12-21 UTC.** Repeated both trial joins and checkpoint probes with the stated sequence and time fences. Same finals and misses, still **one of two in each hour**. Using time alone also counts the placement updates at 301327, 301328 and 306429. Do not move either start. From the end of Trial 3 through event 322019, the landing join returned only two generated repairs (313632 and 313725). Neither finishes a trial request.

At `c4cc13d4`, `git log -n 30 --oneline` and `git reflog -n 17 --format='%h %gs' main` showed **15 cherry-picks and two automated landings** after `7dba79b4`. The following work changed the running build, not the delivery score:

| Change | Effect and limits |
| --- | --- |
| Closing verdict instructions `fa6127b1`, template grants `2ba67054`, edge inputs `7a4911c8`, run-specific cleanup `7dba79b4` | The schema instructions address an extra verdict field, not the missing judgment context below. The stager candidate still needs its own sandbox replay. The cleanup change landed for Trial 3, not a green proof. |
| Rebase and collection `3417a0e7`, review output and tooling accounting `0ee22029`, collection interlock `53b8e21e` | The reporting consumer, forms-auto-qa, still saw the rebase loop after two upgrades. Do not repeat a collection-only fix. The Trial 3 audit itself landed as `cc0e5f71`. |
| Tip suite declaration `12c1496e`, serialized replay output `aa5fef6e` | These are the two generated landings above. Both rolls failed the scenario suite (313945, 314253). The second produced another parked fixer. |
| Ephemeral returns `380d300c`, mirror `f45f6ccf`, cold checkout test `1ad865cf`, finish returns before collection `b3f9f909`, ignore retired successors `5322a791` | The test preceded the implementation. The next forms-auto-qa report confirmed collection and scratch improvements but still reported rebase repeats and a read-only review path. |
| Verdict reprompt and session reset `b830ffde`, record conflicts despite old refusals `c8acc567` | Addresses the next two reports. No subsequent successful replay in that reporting thread at inspection. |
| Explicit design retry for raised `f16279e5` and answered `b80ba1e9` conflicts, restart from base `7459d57a`, mirror `c4cc13d4` | At 15:34:30 UTC yolo-jail reported clearing four missing-work faults, one accepted design retry and a restart on `c4cc13d4`. Helped there. Neither intervention authorizes a local release or proves automatic recovery. |

**Consumer count, 15:48 UTC:** `flapboard list --project tillr --limit 1000 --json` returned 443 reports (126 triaged, three in progress); `flapboard attention --for tillr` returned no pending attention. `flapboard show <id> --json` on the ten [original threads](#publication-and-consumer-replays) still ended with tillr's 06:35 comments. **Zero of nine confirmed.** The directory, collection and explicit recovery confirmations above are outside the nine. Route tasks 2, 3, 4 and 7 to forms-auto-qa, 5 to yolo-jail, 6 and 8 to matt-pi, 9 and 10 to Flapboard. Require the reporting project to supply the revision, command and observed result.

**Task 17, 14:47 to 15:47 UTC:** the hour probe returned 23 misses, longest streak three, zero fence timeouts and zero open-reader samples. Zero overlapping finished `run-%` intervals, worker starts, gates, updates or landings. Two build starts inside the hour. This idle hour cannot replace the [loaded comparison](#full-checkpoint-hours). `why` also shows a design conflict on `item-request-784e090fc3`: preserve an atomic planning snapshot versus splitting reads over 250 ms. Measure before proposing either a consistency change or a new limit.

### Why there is no ready pair

**2026-12-21, 15:47 to 15:51 UTC (10:47 to 10:51 AM EST).** Use the operating checkout and rolled binaries. Match `--version` and digest to `drain.build-started` (321418, `c4cc13d4`). The unversioned launcher instead reported the closed `r-00090` endpoint and 98 admitted. `tillr-view running --json` at 321940 showed a live loop, ordinary 0/4, express 0/2 and zero examinations. `dispatch-scope --status --json` returned `all`.

```sh
store=.tillr/state.db
policy=$(tillr-drain config --store "$store" | awk '$1=="active_policy" {print $2; exit}')
tillr-view running --store "$store" --json
tillr-drain cutoff --store "$store"
uvx vantage-check index --format json | tillr-drain why --store "$store" --questions-index - --policy "$policy" --above-cutoff --json
```

- **Rank counts:** `cutoff` listed 97 admitted (62 in queue and 35 blocked), 548 behind. Rebuild with `SELECT item_id,state FROM items WHERE state IN ('in-queue','blocked') AND rank <= 'r-00080'`, including empty ranks as `cutoffAdmissionBreakdown` does.
- **Dispatch counts:** `why` at 322019 matched the reasons at 321952 without policy. Compare `rows[].item_id` with that query. Remove the unranked icebox goal monitor (`why --json item-design-design-tillr-goal-monitor` marks it behind). Add eight heavy repairs and seven slow checks above the boundary by exemption. The result is **111: 85 stuck, 26 dependency or other `blocked` reasons, zero ready, running or waiting for capacity**. Use the reason prefix before the first colon, not `status_bucket`.
- **All 62 queued rows are held:** 40 breakers, nine blocked by other work (including the five bridge successors), six open questions, two missing run links, two unjudged runs, one tooling obstacle, one repeated infrastructure failure and one candidate mismatch. A larger pool cannot help.
- **The other 49 planner rows have stored state `blocked`:** 23 whale conflicts, two more breakers, 17 `blocked` reasons, two each for access, design conflict and repeated infrastructure failure, one unread answer. Rank `000` belongs to five parked trunk fixers. The next ranked part and ordinary trial request both have breakers.

### Hold inventory at event 322019

**2026-12-21 UTC.** For each `why` row join `runs.item_id` to `events.object_id` by run ID, also reading item events and `drain.refusal` by `payload.item_id`. Use `ReadCircuitBreakerStatesForItems` for generation, reset and acquittal boundaries. The groups below route investigations by observed failure, not by presumed blame. Numbers after a slash are event sequences, not commit IDs. A historical refusal can precede the current generation.

**42 breakers.** `CircuitBreakerState.Reason` displayed 18 failure-limit only, 15 token-limit only, three both, two non-convergence only, two non-convergence plus tokens, one design/review loop only and one loop plus non-convergence and tokens. The limits are four failures, 15 million tokens, five non-converging attempts and two design/review cycles. A token stop need not include even one failed build. The reason can omit non-convergence once failures reach four.

| Investigation group | Members and representative evidence | Required disposition before any new attempt |
| --- | --- | --- |
| Trunk or gate interference (4) | Trial 2 split-call part / 304976, `item-request-5280dc9a36` / 282984, `item-design-design-external-ticket-bridge` / 283316, `item-request-2b64d60e83` / 306857 then 307762 | Compare the preserved candidate and repaired base under the same checks. Separate acquitted failures from remaining review and offer defects. A trunk pass alone cannot release these. |
| Possibly superseded (2) | `item-external-ticket-bridge-etb3` / 19677 and `item-request-d46f08af71` / 50524 have final receipts despite being queued | Compare the landed artifact and current criteria, revision and later reopen history. Reconcile proved coverage or isolate remaining scope, never build twice from the receipt alone. |
| Scope, definition or conflict (9) | `item-request-b386e52b3e`, `item-request-d718d5a217`, `item-request-c71e401abe`, `item-request-63eae344c7`, `item-request-4c731bde3f` hit question write boundaries (238159, 205308, 245085, 238682, 94516). `item-request-9c6c4ff9e3`, `item-request-8f1fb234dd` hit document conflicts (211837, 206793). `item-request-9037ee2f79` raised a definition conflict (206102); `item-request-25fb184e21` returned no next actor (293412). | Resolve the specific scope or decision, check current document and tool permissions and require a bounded answer with an actor. Keep real owner questions open. |
| Offer or missing output (9) | `item-request-dcc8b11abf`, `item-request-f86af83cb9` used invalid criterion IDs (221936, 193661). `item-request-095a17f17a` lacked design output (153277). `item-request-a0f70d0112`, `item-request-e74d3e3c0f`, `item-request-fc711d36f9` lacked a new commit (111585, 111694, 207310). `item-request-8c2e8d06a5`, `item-request-b9a7dfb04a`, `item-request-0623aa73d7` named invalid trunk checks (103039, 153339, 91731). | Replay the actual brief and offer validator against staged base and HEAD. Correct misleading instructions or the candidate. A request to deflake a test is not proof the test caused the stop. |
| Review findings or missing tests (18) | `item-request-4b46912f16`, `item-request-97f4ea51fe`, `item-request-834d5b7abc`, `item-request-d90c81823f`, `item-request-64b2e14b62`, `item-request-15cf247408`, `item-request-eaa7205bbc`, `item-graduate-design-tillr-state-machines`, `item-request-c600f92353`, `item-request-24f5fb7436`, `item-request-f78dfc2d6c`, `item-request-803cc96647`, `item-request-b8764e8944`, `item-request-8c1a074f21`, `item-request-e5f84ddd65`, `item-request-dd859be8b5`, `item-request-1bd7540caa`, `item-request-ada707c6c6`. Examples: missing dispatch regression (202323), excessive shim exception (127442), contradictory brief (162981). | Replay each disputed criterion against current trunk and the last judged candidate. Separate product defects, outdated tests, already landed fixes and invalid criteria. Require a failing case and correction, or contrary evidence for a mistaken finding. |

**23 `conflict-whale` rows.** Inspect `why` text and the originating `item.conflict`, not just the waiting actor. These are objections, not independent proof of a flake.

| Group | Evidence and disposition |
| --- | --- |
| Five scenario fixers | `fixer-main-` suffixes `a28fdd9b8272`, `c283d14d2760`, `d684389f10c9`, `7dba79b4d04b`, `aa5fef6e7587` match roll failures 301065, 302273, 304476, 307840, 314253. Each lacked a named failing case. Preserve separate tips until a common reproducer and proof cover each. |
| Eight heavy repairs | Whole-check gate, drain and tillr-gate objections lack a named case or usable lane command. The docs check reports a forbidden lifecycle recipe. Signature repairs for gate, tillr-gate and tillr-item report denied reads; tillr-trace reports a non-reproducing cohort selection failure. Require the original detached sandbox and matched control. Fix declarations or fixtures only after locating the difference. |
| Eight slow checks | `go-affected`, `go-build`, `go-edges`, `go-vet`, `documents`, `go-test-tillr-run`, `go-test-tillr-view`, `go-test-tillr-watch`. Reports include mismatched profiles, wall-only overruns and whole-suite costs. Bind profile to run and input, compare CPU and wall separately and correct unsupported criteria before assigning a speedup. |
| Two generated defects | `defect-c4939c707a79` claims work already present; `defect-b8b4d76541d9` lacks a reproducible shim-compatible criterion. Verify the former against current HEAD and require a sanctioned reproducer for the latter. Neither is a blind retry. |

**Remaining 46 rows.** This accounts for every other primary reason at the same watermark. Match the unique `item-part-` prefixes below to full row IDs before opening their evidence. Multiple holds can coexist. Recompute after any change.

| Rows | Evidence to resolve, without clearing unrelated waits |
| --- | --- |
| 9 queued dependency waits | Follow `item-external-ticket-bridge-etb4` through `etb8` back to the `etb3` receipt conflict. Trace `item-part-f505dd3a` via `item-part-32d70990` to `item-request-fc4dfae20a`, `item-tillr-queue-rescue-qr1b` to `qr1`, and `item-request-808b0f1952` to `item-request-9c6c4ff9e3`. Require proof at the upstream item. |
| 10 blocked split parents | Verify open or closed required parts on `item-request-dd2d7427c9`, `item-request-5bf5fd044e`, `item-request-e27b1fce13`, `item-request-e317b5c634`, `item-request-975fd07805`. For the other five, separate the three [judgment failures](#verified-on-the-stalled-path-2026-12-21) from incomplete coverage (`item-request-61ed1486be`, 179509) and a missing extension (`item-request-121ded3e24`, 228490). Require a valid parent verdict, not a parts count. |
| 7 explicit stops or surfaced blockers | Respect spend and operator stops on `item-part-23f58bcc`, `item-request-1029d07285`, `item-request-a395d73890`. Compare repeated no-op or review evidence on `item-request-c52ca99aeb` and `item-request-71f1ab68f8`. Replay the original trunk check or deadline on `item-part-a8d843b2` and `item-request-5fb19f7b56`. |
| 9 question and design waits | Require the actual answer for `item-request-d5dfda9253`, `item-request-8ecfeed7dc`, `item-request-e46c083dd9`, `item-part-0dff1d0a`, `item-request-b61df3dad0`, `item-request-6994a2f85b`. Distinguish an unread answer (`item-request-5755458555`) from design choices about planner consistency (`item-request-784e090fc3`) and proof lag (`item-request-de064804f5`). |
| 6 infrastructure or access holds | Probe the missing log and temporary space for `item-request-847be7709d` and `defect-bac86813aa55`, the rebase command for `item-request-4a20dbfeea` and the repeated endings for `item-request-aa1990427d`, `item-request-526e1de8fd`, `item-graduate-design-statemap-liveness`. Require a changed condition and successful bounded probe. |
| 5 missing or inconsistent outcomes | Recover run links for `defect-c90e7811e137` and `item-request-92ac9125b2`, judgments for `item-request-fcd7065a00` and `item-request-93683f4b59`, and compare the recorded candidate with the lane for `item-design-tasks-reliability-roadmap-audit`. Preserve conflicting artifacts. |

### Heavy proof and ignored alarms

**2026-12-21, 15:51 UTC.** `tillr-view statusline` showed `red 1d` and one alarm. `git rev-parse refs/tillr/green` gave `36cfeaa445c0`, proved December 10 at 05:44:51 UTC. The keeper's `loop: green=` line showed 274h7m40s since proof, 358 landings since green, 49 disabled, no unavailable checks and `heavy=running`. Split `failing=` on commas and compare with `why.trunk.failing_checks[].check_id`: identical **36**. These belong to the last completed red proof, **not** 36 fresh failures on the running tip.

Read `drain.heavy-progress` in event order by `payload.tip_sha`, then inspect the failed `checks` of the matching `heavy.json` and the original shard output, not just the individual replay summaries. The proofs for `7dba79b4`, `3417a0e7` and `c8acc567` ended cancelled (310064, 310746, 321416). The completed `0ee22029` proof ended red at 313366. On `c4cc13d4` the proof started at 321433, passed `go-test-tillr` at 321843 and was still running `go-test-tillr-drain` at 322140 (15:55:43 UTC). At 16:00 UTC the keeper still reported `heavy=running` for that build. Preserve the result before any planned restart. Recheck against the current tip after any advance.

| Completed proof | Observed failures |
| --- | --- |
| `tillr/scenario` (1) | `TestScenarioTrunkFixer` missed the `fixer-hold` barrier. This is a named failure, unlike the separate roll timeouts. |
| `tillr-drain/drain` (32) | Includes two cutoff strings with an extra marker, two child tests scanning NULL as an item ID, fixer grouping and release assertions, conflict and split transitions, sandbox scratch denial, timeouts and the history regression below. The [replay assignments](#batch-5-repair-trunk-and-diagnose-the-held-front-of-the-queue) partition all 32 by file. |
| `tillr-gate` (3) | `TestEdgesFileHonestAndEnvRead` disputed the stager template declarations, `TestCheckDeclarationsCoverSelectionInputs` found missing hooks coverage and `TestResolveLandlockEdgePathsGrantsRepoGateNoPythonHooks` could not read the edge file. |

**Reproduced on `c4cc13d4`:** `GOMAXPROCS=2 go -C tools/tillr-drain test -v -count=1 ./drain -run '^TestWhyDoesNotScaleWithFinishedHistory$'` failed with 487 versus 753 SQL rows for five versus 100 finished items. Both used 286 queries, one event row and three open items. Heavy failures 308985, 311814 and 320983 name the same test. A diagnostic `go test -overlay` added a stack sample at every successful `countingRows.Next` in `tools/tillr/store/read_counters.go`. Differencing stacks between `measureWhy` counter reads accounted for **all 266 extra rows**: 95 items, 95 runs and 76 receipts through `whyInternal`, `AssessSnapshot`, `ReadSnapshot`. This is not a wall-clock flake.

**The operator signal did not prove action.** The owner reports recurring healthy check-ins while new tickets displaced repairs. That is a report, not a measured 20-minute cadence. The configured health cadence is two minutes. `why` listed five episodes under `unsettled-watch-alerts`: cutoff stall, proof lag, temporary space, saved work and resolution elsewhere after a run. The first two were uninvestigated in `alert_episodes`. The stall resolved at 321443 and reopened for the thirteenth occurrence at 321844. Escalation 321845 already included blocked fixers.

Group `whale.duty.delivered` by `payload.payload.responsibility` and `payload.decision` in events 321418 through 322039: eight drain-health and two trunk-roll escalations, 91 urgent watch notices. `SELECT count(*) FROM whale_duty_progress` returned zero. `SELECT max(seq) FROM events WHERE kind='loop.cycle.closed'` returned 283949. Neither a scheduler record nor an alert wake proves that a human or agent received a briefing, acted or closed a verified check-in.

### Earlier batch assignments and results

Batches 1 through 4 are the historical work orders. Their open boxes preserve missing or failed evidence. Do not redispatch them. Use the dated results above for later publication and replay evidence.

**File key:** all paths start in `tools/`. `D/` means `tillr-drain/drain/`, `P/` means `tillr-drain/internal/planner/`, `I/` means `tillr-item/item/`. A bare filename inherits the preceding directory in its row. `+` marks a new test file. Each row owns only its listed files within that batch. Serialize integration and generated pack updates. If work crosses a boundary, stop and have the investigator revise the assignment first.

### Batch 1: Let consumer work start and finish

- [ ] **Before:** Capture the alert order, ranks and admitted IDs before filing. Replay the abandoned slot, rejected long judge and locked sandbox from forms-auto-qa, the retired check from yolo-jail and the fourth roadmap link from matt-pi. Record which still fail at the dispatch revision. **Result, 2026-12-21:** events 280068 through 280718 show 649 collateral rewrites. The baseline lacks a saved admission map and all five consumer replays at dispatch. Do not backfill them from later tests.

| Task and case | Files | Finish condition |
| --- | --- | --- |
| 1. Limit alert placement to the crowded interval. Replay `item-request-fce7bd8f56`. | `I/place.go`, `+place_test.go` | After placement and again after sync, compare rank and admission maps. No unrelated roadmap rank or unrelated cutoff membership changes. |
| 2. Free the abandoned slot, `item-request-a46e7e8bcc`. | `P/running_agents.go`, `running_agents_test.go` | With four live workers and an unleased, timed-out, intake-paused workflow with an older parked landing call, admit a fifth worker. Keep a genuine handoff's slot. |
| 3. Settle long-workflow rejection, `item-request-49420be064`. | `D/workflow.go`, `work_then_judge_refusal_test.go` | On `work-then-judge-long`, exit 0 with `CHANGES REQUESTED` and `RESULT: failed` records one refusal and schedules a build, never `run-link-missing`. Leave unrelated workflows alone. |
| 4. Run generated defect checks, `item-request-6c7fde1436`. | `tillr-gate/heavy_lock.go`, `heavy_lock_test.go` | With a read-only Git common directory, the sanctioned sandbox check starts and concurrent lanes still share one writable, repository-wide slot limit. |
| 5. Retire obsolete replay checks, `item-request-58ccd65850`. | `D/fixer_resolve.go`, `+fixer_resolve_test.go` | Replay `verifyTrunkFixerBeforeDispatch`. Removed `doc-lint` alone cannot consume another slot. Keep declared failures and report unknown heavy verdicts separately. |
| 6. Explain skipped links, `item-request-d16df06793`. | `I/sync_roadmap.go`, `companion_plan_sync_test.go` | `skippedOpenRoadmapEntries` includes the fourth numbered `.mjs` target with path and unsupported-target reason in `sync --dry-run`. |

- [ ] **After:** Rerun all six cases. Compare both queue snapshots to the initial map. Show that a worker takes the freed slot, gets review feedback, retries and runs its check. Record publication and resolution for each passing consumer case. Keep the WAL issue open. **Result, 2026-12-21:** all six focused cases passed at `cbaf74cf`, including zero rank or admission changes in both comparisons. Separate fixtures do not show one consumer worker completing the whole sequence. Publication, resolution and WAL recovery remain open.

### Batch 2: Stop repeating failed attempts

- [ ] **Before:** Replay the consumer reports of roughly 110 unrelated files charged to one edit, a lost promotion, three stale restages, 36 conflict attempts, an early tooling release and four missing findings. Compare against the focused tests above. These counts are reports, not new local measurements. **Result, 2026-12-21:** the focused baseline at `2946ab60` passed the narrower paths above. The six reported counts and failures lack a matched pre-dispatch replay.

| Task and case | Files | Finish condition |
| --- | --- | --- |
| 7. Verify the staged-base write boundary, `item-request-13e2b05db5`. | `D/conflict_answer_stale_objector_test.go`, `workflow.go` | Through actual settlement after a merged base, accept the single authorized design edit and reject a genuine out-of-scope edit. |
| 8. Carry promotion to the process, `item-request-717b490bed`. | `D/workflow_defaults.go`, `work_then_judge_seat_test.go` | With a stored graph, inspect the dispatched request. Work uses the policy's `tricky` backend, judge stays on review and the old build-seat obstacle does not recur. |
| 9. Restage on current trunk, `item-request-01fa33fa7c`. | `D/conflict_answer_restage_test.go`, `blocked.go` | After `OBSTACLE: trunk`, both checkout and recorded base match current trunk. Preserve genuinely unlanded first-attempt work. |
| 10. Bound lost-candidate recovery across restarts. | `D/conflict_check_orphan_test.go`, `P/plan.go` | Across different run IDs for one conflict, recover once. A second identical loss stops and names the conflict. No third cycle. |
| 11. Preserve tooling waits, `item-request-815690b7a3`. | `D/trunk_release.go`, `trunk_release_test.go` | Unrelated trunk advancement starts zero dependent attempts. Resolving the actual tooling defect releases the dependent once. |
| 12. Pass judge findings to the next builder, `item-request-163d8bcdf8`. | `D/retry_brief.go`, `work_then_judge_refusal_test.go` | The staged brief contains all four current findings without requiring store access. Superseded findings are absent. |

- [ ] **After:** Replay all six through dispatch or settlement, including the restart. Record the actual checkout, seat, findings and attempt count. Check publication and consumer resolution against the nine-case denominator. **Result, 2026-12-21:** all six focused paths passed at `cbaf74cf`: three trunk restages, promoted retry, four findings, one orphan recovery, correct scope and tooling waits. Consumer publication and resolution remain unverified.

### Batch 3: Make the drain report what can move

- [ ] **Before:** On one 650-item fixture, capture the combined lease count, hold reasons, milestone endpoint, worker roles and question routing. Measure read durations and collect an hour of checkpoint events with the same load. **Result, 2026-12-21:** the fixed hour had 78 misses, longest streak seven. The 650-row inspection had 114 admitted. The earlier display showed 5/4. Those observations were not one frozen capture with question routing. Before the latest fixes, the [frozen comparison](#frozen-comparison) showed 53 instead of 54 admitted queued, five prior exits labeled stuck and two failing banner tests. The earlier session missed ten consecutive checkpoint restarts. Before `3cc9da6e`, the [post-roll verification](#post-roll-verification) reproduced the idle warning at 303 ms and found six misses in the first three minutes. At `3cc9da6e`, the [idle replay](#idle-replay-and-wal-reuse) still showed the warning at 300 ms, with zero misses in the first three minutes. Before the planner fence, `181705d1` had [two planner timeouts](#missed-restarts-after-the-view-fix) in the same interval. Before the store fence change, `626063a8` had [one timeout with a triage read open](#planner-fence-replay) in both the three- and five-minute windows.

| Task and case | Files | Finish condition |
| --- | --- | --- |
| 13. Verify the landed inspection work. | `tillr-drain/why.go`, `main.go`, `D/why.go`, `tillr-drain/internal/whyview/why.go`, `tillr-view/statusline.go`, `statusline_test.go` | `why --above-cutoff` excludes every behind-cutoff row even with a competing hold. Independent markers, source counts, cutoff totals and statusline reconcile. |
| 14. Separate capacity by role, `item-request-4b46912f16`. | `tillr-view/running.go`, `+running_test.go` | Report ordinary `4/4`, express `1/1`, triage and examinations separately. Label prior crashes historical and do not recommend restarting a healthy session. |
| 15. Count capacity waits separately. | `tillr-drain/internal/cutoffsplit/cutoffsplit.go`, `cutoffsplit_test.go` | With a full pool, seven capacity holds including `agent-limit` mean seven waiting, zero broken. Real circuit breakers stay visible. |
| 16. Use live milestone members on set and refresh. | `tillr-drain/internal/heavycadence/cutoff.go`, `cutoff_test.go`, `tillr/heavy/cutoff.go` | Both paths end Milestone 2 at the last open bridge slice, not the closed design. Test the empty milestone explicitly. If policy for no live member is unsettled, stop for a ruling. |
| 17. Shorten the cutoff read, `item-request-784e090fc3`. | `D/pass.go`, `why_cutoff_split_test.go` | Reuse membership or narrow the read transaction. With 650 items, `observeCutoffStalled` holds the checkpoint fence for at most 250 ms. Report duration and remaining readers. |
| 18. Identify the real next actor, `item-request-467e8d23b7`. | `D/workflow_order.go`, `+workflow_order_test.go` | Replay Vantage's open owner question on the swap-in task. Name the question and owner for the owner-directed ending. Keep `node-answer-unread` for an unreadable answer. |

- [ ] **After:** Compare `tillr-view running`, `tillr-drain cutoff`, `tillr-drain why --json` and `tillr-drain why --above-cutoff --json` on the same snapshot. Reconcile IDs, roles and reasons. Replay all six cases and compare the next full hour of checkpoint counts, streaks and reader ages. A freed slot is not proof of checkpoint recovery. **Result, 2026-12-21:** [event 287014](#frozen-comparison) reconciled the endpoint, filter and capacity waits but not queued admission or historical exits. Two drain tests failed. The [short checkpoint window](#live-settlement-and-checkpoints) missed ten restarts in the new session. The [post-roll verification](#post-roll-verification) at `aadab2cd` matched 52 of 345 queued and passed both tests. The [idle replay and WAL check](#idle-replay-and-wal-reuse) at `3cc9da6e` matched the same admission count and showed zero misses in the first three minutes. On `181705d1`, the [healthy idle session](#healthy-idle-session) passed the text and historical flag checks. [Missed restarts](#missed-restarts-after-the-view-fix) returned in the new session. The [planner fence replay](#planner-fence-replay) on `626063a8` matched 52 of 346 queued and passed the idle check. The first three minutes had zero planner timeouts but one timeout with a triage read open. The [store fence replay](#store-fence-replay) on `7195e5ca` matched the same admission and idle results with zero recorded timeouts across all readers in the first three and five minutes. The [full hours](#full-checkpoint-hours) improved to three isolated misses across builds and two in the loaded hour, with zero timeouts. Task 17 stays open: the worker peak and write load did not match.

### Batch 4: Move the next item without operator intervention

- [ ] **Before:** Reproduce the manual dependency removal, rejected alert settlement, blocked retry, dirty preserved lane, silent command killed around 17 minutes despite a four-hour budget and repeated split consultation. Record the two ready consumer IDs for the output trial. **Result, 2026-12-21:** the [pre-batch snapshot](#store-fence-replay) had zero ready rows. A matched pre-change replay of all six was not recorded. The [first pair](#loaded-output-hour) started before the clock. [Trial 2](#trial-2-audit) recorded both requests before dispatch, not a pre-batch replay. [Trial 3](#trial-3-audit) also recorded both before dispatch.

| Task and case | Files | Finish condition |
| --- | --- | --- |
| 19. Release resolved dependencies, `item-request-629b317cc0`. | `I/wait_release.go`, `state.go`, `+wait_release_test.go` | Evidence-backed external resolution releases the dependent without `dep --remove`. Unsupported closure and unrelated waits still block. |
| 20. Settle the linked alert, `item-request-cb0f2d9647`. | `tillr/watch/autosettle.go`, `autosettle_test.go` | For a resolved episode linked to an evidenced `resolved-elsewhere` item, use the external-fix disposition once. No duplicate request. A live fault stays open. |
| 21. Dispatch authorized retries, `item-request-5e0ee3f836`. | `D/retries.go`, `retries_test.go` | Clear only the retry-owned block in the authorization transaction. The next pass dispatches eligible work without a state edit. Owner and dependency waits survive. |
| 22. Recover Vantage's preserved lane after trunk repair. | `D/stage.go`, `lanepool_bridge.go`, `+stage_recovery_test.go` | Restage on fixed trunk without losing preserved work or falsely holding it dirty. Only reuse or clear changes covered by evidence. Unknown edits still block. |
| 23. Distinguish quiet work from a dead child, `item-request-33e6a11742`. | `tillr-run/run/pause.go`, `settled.go`, `silence_test.go` | A simulated productive 17-minute command survives on observable tool progress. Still terminate dead children and enforce the wall timeout. |
| 24. Reuse a no-split decision, `item-request-6994a2f85b`. | `D/split.go`, `split_test.go` | Attempts two through five with unchanged scope and trigger produce one consultation and allow the next build. A material scope change permits another. Do not invent a new threshold while the decision is open. |

- [ ] **After:** Replay all six and run the unattended pair for 60 minutes. Record the landing rows, exclusions and any stalled transition. Check every contract result, not just the last batch. **Result, 2026-12-21:** [six focused replays passed](#batch-4-verification), but [no pair was ready](#trial-admission). The [later hour](#loaded-output-hour) returned zero landings. The store candidate stopped on red trunk and the scout answer lacked a next actor. The busy-process watchdog also failed in the candidate gate. [Trial 2](#trial-2-audit) and [Trial 3](#trial-3-audit) each landed one of two named requests. Keep this check open until both land in one qualifying hour.

## Root Causes (Verified vs. Suspected)

### Verified in the baseline store and code, 2026-12-21

**One alert rewrote 649 other ranks.** At 03:16:34 UTC the alert router added `item-request-fce7bd8f56` at event 280068. The next 650 distinct items all changed rank under `tillr-alert-route`, including that one target. Admission rose to 509. At 03:19:30 UTC another 439 updates restored roadmap ranks and admission fell to 114. The conflict write-scope item moved from `r-03040` to `lsd9scyy` and back. Compare membership at each step, not just the endpoints.

Run these queries through the same read-only connection. The first compares each update with its last recorded rank. The second traces the example. The last checks the current milestone endpoint and its competing rank.

```sql
WITH prior AS (
  SELECT object_id, max(seq) AS last_seq, json_extract(payload,'$.rank') AS old_rank
  FROM events WHERE seq < 280069 AND kind IN ('item.add','item.update')
    AND json_type(payload,'$.rank') IS NOT NULL GROUP BY object_id
)
SELECT json_extract(payload,'$.placed_by'), count(DISTINCT object_id),
       sum(old_rank != json_extract(payload,'$.rank'))
FROM events JOIN prior USING(object_id) WHERE seq BETWEEN 280069 AND 280718 GROUP BY 1;
SELECT seq, object_id, json_extract(payload,'$.rank') FROM events
WHERE object_id='item-conflict-answer-write-scope-base-caw1'
  AND seq BETWEEN 279628 AND 281365 ORDER BY seq;
SELECT item_id, state, rank, roadmap_milestone FROM items
WHERE roadmap_milestone LIKE 'Milestone 2:%' OR rank='r-00090' ORDER BY rank DESC;
```

`git grep -nE 'insertionKeys|milestoneCutoffHold|resolveDynamicMilestoneCutoff|resolveMilestoneCutoff|isWorkThenJudgeRejected|isWorkThenJudgeNormalFailure|acquireHeavyCheckSlot|func Classify|observeCutoffStalled' 2946ab60 -- tools` locates the mechanisms:

- In `place.go`, when a gap, tied run and unranked tail all fail, `insertionKeys` allocates eight-digit keys for the **entire** list. Placement writes every changed key. `milestoneCutoffHold` compares ranks even for ranked express requests outside the milestone. Moving unrelated ranks changes admission without changing policy.
- Both milestone lookup at configuration and refresh on read select the highest ranked member regardless of state. The closed heavy-red design at `r-00090` ties a Milestone 4 item. The last open bridge slice is `r-00080`.
- Both judge rejection helpers require the literal `work-then-judge`. The standard rejection test passes but does not exercise `work-then-judge-long`. `acquireHeavyCheckSlot` creates shared slots under the Git common directory, which requires write access there.
- `running.go` counts leased lanes together. `cutoffsplit.Classify` puts ordinary capacity holds in its default stuck bucket. `observeCutoffStalled` rereads membership and checks declines per plan inside a read transaction.

### Verified on the stalled path, 2026-12-21

**The drain can land without repairing the proof.** `tillr-drain config` reported post-gate, tip base and `decouple_trunk=true` (120 minutes or 30 commits). Under [normal heavy policy](../reference/heavy-gate-decoupling-and-release-mode.md), a failed scheduled suite creates repair work, not a universal merge lock. A milestone cutoff is not release stabilization. Direct cherry-picks do not traverse the drain at all. Neither route proves the tip. A running or cancelled proof cannot advance `refs/tillr/green`. Keep that distinction: the [36 failures](#heavy-proof-and-ignored-alarms) need repair, but the [111 holds](#why-there-is-no-ready-pair) explain the empty lanes.

**The highest-ranked repairs cannot execute their brief.** `fileScenarioRollTrunkFailure` passes `scenario-suite` and `GateOutcome{RepairDetail: detail}` without structured checks. For `fixer-main-7dba79b4d04b`, event 307840 captured a package timeout, 307881 named tooling, and 307883 recorded the objection: empty checks, 301.592 seconds, a `launchDrainOnWorld` wait stack and no named test. The lane cannot run the whole package. Five filings left five blocked items, not five repairs. `trunk-red-no-repair` treats adding a fixer as a match even if it subsequently parks. `drain-slot-idle` watches for ready work, not zero eligibility. The separate cutoff alarm actually fired.

**Judgment context is lost.** Both shard parts landed (297024, 298766), but `closing-item-request-3f468ef455-1` exited normally and failed validation at 298840: empty amendment instead of `amend-item-request-3f468ef455-1`. `settleCheck` in `internal/splitclosing/split_closing.go` constructs `item.JudgeOptions` without `AmendmentID` or `EditRevision`. Compare `item-request-e51def143f` (190000, same omission) and `item-request-a20fd3ff98` (201411, edit zero instead of two). Keep the stale-verdict rejection. Separately, `validateLandingOffer` still rejects the same `no_change` staged-base mismatch for the part under `item-request-fc4dfae20a` (292619, 310774, 319650, 321439). A new binary did not settle it.

### Verified gaps in whale check-ins

1. **The scheduler chooses the wrong facts.** In `internal/dutysched/unified.go`, `readFacts` selects up to 100 oldest queued items without a running row. It excludes every blocked fixer and ignores rank and cutoff. The trunk query takes the oldest 100 historical failure or pending events, not the current proof. Both counts were 100 at events 321983 and 322017. `Step` equates empty facts with completion. It evaluates each responsibility separately, without selecting the highest-priority outstanding action across them.
2. **A successful callback does not mean the operator saw anything.** `startWhaleDutyActor` supplies a `Deliver` function that just returns nil. `Evaluate` sets the quiet period before delivery, then records delivery on nil error. The watch cadence of `1ns` becomes zero milliseconds in `whale_duties`. `git grep -n 'RecordProgress(' -- tools/tillr-drain` found no production caller beyond its definition. This explains the gap between [delivery counts and progress](#heavy-proof-and-ignored-alarms), not what a particular person read through other channels.
3. **A check-in can miss the priority failure.** The [playbook](../../yolo-packs/tillr/skills/whale/checkin-playbook.md) requires evidence on the top three held items. `evalCorksAudited` in `tools/tillr/loops/verifier.go` accepts nonnegative counts, including zero checked and zero found with an empty action list. It does not reconcile them with the store. `readStatuslineTrunk` looks back only ten progress rows and favors an uncleared fault. The last `drain.heavy-fault` was cleanup event 232528 (December 20, 09:47:43 UTC). `SELECT count(*) FROM events WHERE kind='drain.heavy-fault-cleared' AND seq<=322019` returned zero. That explains `red 1d`, not the age of the last green proof. A current heartbeat proves neither health nor delivery.

### Suspected, with a way to disprove each claim

- The exhausted-gap fallback may explain the baseline rank rewrite. Only a branch trace on the original ordering can distinguish it from another placement path. The crowded fixture passed. Do not reopen the abandoned-slot or retired-check repairs unless their consumer cases fail.
- Scenario timeouts may share the named barrier failure, and some heavy assertions may be outdated rather than regressions. Compare the named test and active timeout stacks on the same staged binaries. A different blocked test disproves the common cause. Compare each assertion with the owning contract and a failing control before changing it.
- An old receipt may cover reopened work, or the work may have changed. Compare the request revision and surviving criteria with the landed tree. A new unsatisfied criterion rules out supersession. Likewise, inspect the original staged checkout before blaming collection for the `no_change` mismatch.
- Reader contention may still explain some misses. Capture timed reads and restart attempts under matching load. Misses without an overlapping reader disprove a reader-only explanation. Do not infer checkpoint health from the freed slot.
- The missing duty handoff may have let new tickets displace the repairs. Test an attached operator with a fresh ticket, five parked fixers and a restart. If a verified repair remains first and a false healthy report is refused end to end, investigate the other check-in path rather than adding another timer.

## Next Batches

**First restore a green trunk and get admitted work moving.** Keep the [file key](#earlier-batch-assignments-and-results). Within a batch, rows can run in parallel. Outside `tools/`, `root/` means repository root. A read-only assignment has no write set. The cold investigator alone edits this plan. A new failure outside the named files needs a revised assignment, not an improvised patch. Preserve the running proof and all held candidates.

### Batch 5: Repair trunk and diagnose the held front of the queue

- [ ] **Before:** Save the current proof's terminal result or explicit interruption, failing IDs and logs by tip. Reproduce each failure and freeze the [hold inventory](#hold-inventory-at-event-322019) with the same policy. **Partial, 2026-12-21:** 36 failures on `0ee22029`, history regression reproduced on `c4cc13d4`, five parked fixers, zero ready. The tip proof was still running at 322140. Start read-only diagnosis now, not a second heavy run.

| Task | Files | Finish condition |
| --- | --- | --- |
| 25. Make scenario failures actionable. | `tillr-roll/roll/roll.go`, `roll_test.go`, `D/post_landing.go`, `post_landing_roll_test.go`, `tillr-drain/internal/runhistory/refusal_cases.go`, `D/refusal_cases_test.go` | Replay the five roll failures. Preserve test identity, timeout and a sanctioned focused command through the staged fixer evidence. An ambiguous package timeout routes once to tooling with the missing evidence, not another empty fixer. Independently replay `TestScenarioTrunkFixer` against staged binaries. |
| 26. Bound the `why` read (one drain failure). | `D/why.go`, `why_history_scaling_test.go`, `tillr/statepartition/snapshot.go`, `statepartition_test.go` | Evaluate `ReadSnapshotForItems` with the required dependency and fault roots. Compare with full assessment on contradictory receipts and connected blockers. Same quarantine and rows, no growth in queries, SQL rows or events. Do not remove the safety check. |
| 27. Verify the three gate failures. | `tillr-gate/goaffected/selection_test.go`, `tillr-gate/shards/landlock_edges_test.go`, `gate/go-test-edges.json`, `gate/checks/go-affected.json`, `gate/checks/go-test-tillr-gate.json` | Replay with and without the detached sandbox. Reconcile actual inputs, both template grants and hook coverage. Prove undeclared paths still fail. Do not grant the repository wholesale. |
| 28. Separate drain contract drift from regressions (eight cases). | Read only: `D/release_cutoff_dispatch_test.go`, `trunk_test.go`, `trunk_release_test.go`, `fixer_predispatch_test.go` | Replay both cutoff cases, three fixer grouping cases, both release cases and the unpinnable suite using `12c1496e` as a control. Identify intended marker, grouping and base containment for each. |
| 29. Replay settlement and conflict failures (eleven cases). | Read only: `D/decision_collision_test.go`, `landing_refusal_test.go`, `planned_verify_return_test.go`, `base_advanced_test.go`, `design_repeat_test.go`, `conflict_restart_e2e_test.go`, `conflict_test.go`, `split_call_test.go`, `obstacle_route_test.go`, `working_methods_test.go` | Trace each failed transition, including both split calls, against the landed retry and conflict changes. Name the first divergent decision and owning file for each. |
| 30. Replay lifecycle and environment failures (twelve cases). | Read only: `D/lane_children_test.go`, `killed_worktree_add_test.go`, `why_stuck_run_test.go`, `store_busy_test.go`, `stop_continuation_test.go`, `receipt_budget_test.go`, `timeout_budget_test.go`, `start_version_test.go`, `window_start_test.go`, `rolling_stall_test.go`, `dirty_interrupted_test.go` | Include both NULL scans. Compare shard and isolated execution, permissions, lease state and deadlines. Preserve raw failures even when a focused test passes. |
| 31. Audit every admitted hold, in rank order. | Read only: `tillr-drain/internal/runhistory/repeated_ending.go`, `P/plan.go`, `D/retries.go`, `trunk.go`, `trunk_release.go` and the store | For each of 42 breakers and 23 whale conflicts, identify triggering generation, actual causes, candidate and base, contrary evidence, next actor and permitted disposition. Reconcile the other 46 rows by dependency, owner question, resource, missing evidence or failed transition. Start with rank `000` and both trial blockers. Return the first independent consumer work that can safely progress. |
| 32. Collect consumer evidence now. | Read only: original threads and task 2 through 10 files above | Obtain the [nine consumer results](#after-trial-3-what-reached-trunk) or name the missing evidence and reporting project for each. Keep collection independent of proof runtime. |

- [ ] **After:** Reconcile all 36 names and any new tip failures against identical checks. Record pass, reproducible defect or unresolved discrepancy per case. Require the three repairs above to pass their matched controls and all 111 rows to have an evidenced next actor. A cold investigator must assign any remaining red cases by exact production and test file before proceeding. Do not turn a missing replay into a pass.

### Batch 6: Recover held work and enforce priority at check-in

- [ ] **Before:** Capture the first failed transition for each row below on the combined revision, plus the active proof, highest ranks and real responder state. Replay the [ignored alarms](#heavy-proof-and-ignored-alarms) with a new ticket arriving, then detach and restart the responder. Record what the operator actually receives, not just `delivered` events.

| Task | Files | Finish condition |
| --- | --- | --- |
| 33. Restore split judgment context. | `tillr-drain/internal/splitclosing/split_closing.go`, `split_closing_test.go`, `D/split_closing_test.go` | Bind amendment and edit revision to what the judge saw at start, carry them through restart and settlement. Replay `item-request-3f468ef455`, `item-request-e51def143f`, `item-request-a20fd3ff98`; accept unchanged valid verdicts, reject intervening edits. Preserve `c5`. Missing extension output (`item-request-121ded3e24`) and invalid coverage (`item-request-61ed1486be`) must still hold. |
| 34. Recover the original offer, not a replacement. | `D/landing_call.go`, `landing_call_test.go` | Replay the `item-request-fc4dfae20a` part with the recorded call, staged base and worktree. Settle once if valid or stop once naming the mismatch and actor across restart. Preserve unknown edits. |
| 35. Verify both trial candidates in isolation. | Read only: `tillr-run/run/children_test.go`, `gate-timing-declarations.json`, `D/stage.go`, `stager_bridge.go`, `tillr-drain/internal/stager/readonly_brief.go`, `readonly_brief_test.go` (last two on the preserved part) | Use [attempt four](#trial-3-audit) and the candidate from 304867. Show bounded child reply under early exit and either notification order, valid criterion IDs, and the split-brief cases under `go-affected --landlock`. If still red, return the failing case for a repair assignment. Neither breaker is released by the replay. |
| 36. Make the priority decision from current facts. | `tillr-drain/internal/dutysched/unified.go`, `unified_test.go`, `plan.go`, `plan_test.go` | Use current proof, admitted ranks, ready and live counts, blocked fixers, unsettled alerts and last evidenced advance. Coalesce by responsibility. At the next safe boundary put unowned trunk repair and starved admission ahead of routine ticket interrupts. Name the highest blocker, actor, next action, plan revision and age. Preserve pressure across restart and unrelated progress. |
| 37. Deliver to a real responder. | `D/post_landing.go`, `post_landing_test.go`, `tillr-drain/internal/dutysched/scheduler.go`, `scheduler_test.go`, `tillr-watch/wait.go`, `+wait_duty_test.go` | Replace the no-op with the existing foreground path. A receiver test observes one actionable handoff per unchanged escalation, none when absent. Failed delivery stays outstanding. Record progress only on a fact advancing that subject. Acknowledgment, ticket arrival and repeated polls neither clear nor flood it. |
| 38. Keep the stall visible. | `tillr-watch/rules/trunk-red-no-repair.toml`, `tillr-watch/trunk_red_no_repair_rule_test.go`, `tillr-watch/rules/drain-cutoff-stalled.toml`, `tillr-watch/drain_cutoff_stalled_rule_test.go`, `tillr-view/statusline.go`, `statusline_test.go` | A filed but blocked fixer is not a moving repair. Preserve or renew escalation on non-progress. Distinguish stale fault, last completed proof and current run after more than ten progress events. Show starvation with zero ready and actionable holds; intentional pauses and an empty queue are controls. |
| 39. Refuse a false healthy check-in. | `root/config/tillr/loops/periodic-checkin.json`, `tillr/loops/verifier.go`, `verifier_test.go`, `builtin_loops_test.go`, `root/yolo-packs/tillr/skills/whale/checkin-playbook.md` | Require a current watermark, proof state, top held IDs, role and readiness counts, unsettled alerts, named action and evidence of change or escalation. Verify against store facts. Refuse zero-audit, stale, unrelated or healthy claims on a red or starved snapshot. Permit an honest degraded report without closing the outstanding duty. |

- [ ] **After:** Independently replay all cases, including a real attached check-in through the verifier. Demonstrate a named admitted item moving from corrected hold to normal dispatch and a new run or settlement event without altering priority. Recheck that unrelated holds remain. Record a completed green heavy proof for the integrated tip, `refs/tillr/green` at that tip, the roll result, and the disabled list with no failures hidden by new exclusions. A running proof, green subcheck or named repair alone does not pass. Do not stall independent repairs or consumer verification while the proof runs.

### Batch 7: Measure unattended delivery and checkpoint load

- [ ] **Before:** On the proved version record two independent, actually ready consumer requests, active policy, cutoff, store watermark and UTC start before either dispatch. Save the task 2 through 10 scorecard and the baseline concurrency and writes. No eligible pair means no trial.

| Task | Files | Finish condition |
| --- | --- | --- |
| 40. Verify output. | Read only: `D/why.go`, `tillr-view/running.go`, store | Run the [hour probe](#what-is-not-working--dated-evidence) and trace both parents through the normal gate. Two distinct final consumer landings inside 60 minutes, no intervention. |
| 41. Verify task 17 separately. | Read only: `D/pass.go`, `why_cutoff_split_test.go`, `tillr/store/read_counters.go`, store and WAL headers | Use the [overlap method](#full-checkpoint-hours) with five workers and comparable writes. Report seconds at five versus 163, updates versus 1,951, misses, streaks, fence timeouts, reader ages and WAL reuse. Replay the 650-item observer at no more than 250 ms. A lighter hour stays unmatched. |
| 42. Verify consumer delivery. | Read only: task 32 evidence and original threads | Match at least six distinct consumer passes to published fixes and resolved reports. Do not count the two slot reports twice or substitute unrelated confirmations. |

- [ ] **After:** Publish the dated joins, exclusions, matched load and per-task scorecard here. Recheck all five contract outcomes and leave task 17 open without a comparable hour. Recheck the current proof and the next duty after the trial. A miss requires a new cold investigation, not another unchanged hour.

## Evaluation Protocol & Stop Rules

1. **Before every batch**, record `git rev-parse HEAD`, deployed revision, time, workload and the actual failing or already passing cases. Preserve the original hour. Use isolated fixtures for mutating reproductions. Workers run `go test -count=1 -run '<case>' <package>` from the owning module, naming each test and checking that it ran. Follow [operating rulings](../reference/operating-rulings.md) and [landing principles](../design/landing-principles.md). Focused checks do not replace delivery gates.
2. **After every landing group**, an independent verifier repeats the same cases on the landed revision and checks the published consumer path. Record date, command, result, before/after delta, unresolved cases and next actor. For delivery credit add the reachable fix, publication proof, reproduction and resolution against the task number. A cold investigator commits those results in What We Have Tried and both batch checkboxes **before** the coordinator releases the next group. Leave failed checks open.
3. **For the output trial**, keep the cutoff. Check `tillr-drain dispatch-scope --status --json` and confirm both named requests are admitted and ready. If authorized to narrow the trial, use `dispatch-scope --only` with explicit `--deps --safety-repairs`. The pool does not override the cutoff. Start the clock before dispatch. Join the hour's landing rows to the named run histories and count only distinct trial IDs with `kind=final`, `result=landed` through normal automation. No manual retry, dependency deletion, state flip or hand-landing. An idle or assisted window is invalid.
4. **No blind release.** A whale conflict or breaker requires an item-specific record of cause, corrected input or landed fix, matched replay, remaining scope, cost boundary and authorized next actor. Keep it held if any part is missing. Never bulk retry, override a real question or treat a new build as a disposition. Follow the [duty design](../design/ticket-triage-and-whale-duties.md): finish the bounded action, then take the highest-pressure repair. Do not preempt workers, reorder the roadmap, impose a new merge lock or add a second timer.
5. **Stop immediately** on a safety regression, missing evidence, conflicting assignment or repeated unchanged failure. Do not reset a breaker to get another attempt. Do not count occupied lanes, triage or commits as output. Do not bulk-close blocked items, duplicate requests or wait for a full clean run, keeper refresh or green-reference catch-up to start a focused reproduction. Defer bridge, installer, benchmark, documentation and broad rewrite work without deleting it. Keep actual trunk safety repairs in scope.
6. **If a batch misses its check**, pause and send the first failed transition to a new cold investigator. **Zero landings in a valid hour means the recovery failed.** One falls short: identify the stalled item and transition and re-plan before another trial. Even two cannot compensate for another failed contract check. After interruption the coordinator must never diagnose or re-plan inline.
7. **Retire only after all five pass.** Also require the matched task 17 hour, current trunk proof and priority replay. Record the proof, graduate protections into code, tests and reference docs and remove temporary controls with approval. Report the results and obtain owner sign-off. Then delete this plan and its inbound links.
