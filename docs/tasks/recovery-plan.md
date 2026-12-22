---
title: "Restore the drain after the jail restart"
status: active
stage: CURRENT
summary: "Restore the loop, deploy the upstream Pi flag fix, and recover stale-base settlements without losing worker output."
---

# Post-relaunch drain recovery

Date: 2026-12-22, EST. Revision: 3. Current batch: deploy Pi and repair roll failures.
Next responsible role: host deployment operator and active drain repair workers.

## Owner Intent & End-State Contract

Keep intake open with no release cutoff, an ordinary AIMD ceiling of 10 lanes,
and the copilot-bedrock-floor fallback. Preserve worker evidence and shared Go
caches. Do not kill workers or move trunk backward. The parent owns watchers.

- [ ] The keeper and loop run the current checkout's rolled build.
- [ ] The live loop preserves open intake, no cutoff, and the 10-lane ceiling.
- [ ] Policy-bearing Pi launches succeed before closed backends reopen.
- [ ] Current trunk proof passes, or each failure has a targeted repair.
- [ ] High-priority holds have evidence-backed next actions.
- [x] Observatory answers HTTP on port 4318.

## What Is Not Working & Dated Evidence

At 2:23 AM EST, process inspection found no keeper, drain, or worker.
`tillr-drain config --root /workspace --json` showed saved ordinary target 10,
express target 2, open intake, and the saved fallback profile. Installed drain
reported `4408bf52+dirty`; checkout HEAD was `29e5addd`.

At 2:24 AM EST, a real `pi --print --mode json` smoke with an explicitly loaded
pi-subagents bundle and valid nonempty `--subagents-model-settings` JSON failed
with `Unknown option` and `missing its JSON string value`. The smoke removed
inherited `PI_SUBAGENT_CHILD` so the extension actually initialized. The installed
extension still calls `resolveSessionModelSettings` during registration; the
available pack source defers resolution until `session_start`.

At 2:26 AM EST, the three session-continuation tests still failed on HEAD:
`TestTwoPausesContinueOneAttemptAndLandOnce`,
`TestAResumeContinuesTheKilledRunsOwnSession`, and
`TestAnUncommittedRunCutShortByAWallResumesOnceAndLands`.
Command: `go -C tools/tillr-drain test ./drain -run
'^(TestTwoPausesContinueOneAttemptAndLandOnce|TestAResumeContinuesTheKilledRunsOwnSession|TestAnUncommittedRunCutShortByAWallResumesOnceAndLands)$' -count=1`.
Result: FAIL, 26.847 seconds; resumed invocations used different session IDs.

## What We Have Tried

| Action | Measured result | Verdict |
| --- | --- | --- |
| Run serialized `just tillr-roll --no-request` | Drain and gate suites fail; no install | Failed |
| Start keeper on existing rolled build after refusal | Live repair workers; rolled build still lags HEAD | Helped |
| Start `just observatory 4318` | HTTP 200; checkout build serves the store | Helped |
| Replay policy-bearing Pi launch | Same flag lifecycle failure | Failed |
| Replay session-continuation tests | All three fail despite fake transcript layout fix | Failed |
| Inspect saved ended work against HEAD | Unique 94-line test file, absent from HEAD | Preserved |
| Inspect three settlement faults | Successful workers followed by invalid ancestry metadata | Root class verified |

## Root Causes (Verified vs. Suspected)

### Verified

- Installed Pi extension has not adopted the upstream lifecycle fix. Pack source
  contains the fix, so pack availability alone does not prove installation.
- Settlement faults retain `rebased-base.json` with effective base `08aa557f`,
  which is off current trunk. Original worker worktrees remain necessary.
- The ended run contains unique `tools/tillr-run/pi_node_guard_test.go` tests.
  Its exact saved commit is retained at `refs/tillr/held/pi-node-guard-tests`.
- Three workflow reservations belong to closed pi-tricky work, not live workers.

### Suspected

- An additional session-continuation defect survives the fake transcript layout
  fix. The three failing tests above are the acceptance probes; do not close
  their repair request on the strength of the earlier commit alone.

## Next Batches

1. Restore runtime services without changing owner limits.
   - [x] Before: dead process namespace; stale installed drain.
   - [ ] After: keeper and loop run a verified current build.
   - Normal roll refused installation after six drain shard failures and a gate
     declaration failure. The supervisor authorized starting the existing rolled
     `4408bf52+dirty` build while retaining red verdicts. No tests were bypassed.
   - At 2:32 AM EST, the keeper and loop were live, with repair worker PIDs
     observed. The loop preserved ceiling 10, express target 2, open intake, no
     cutoff, and the explicit copilot-bedrock-floor policy. Observatory serves
     on port 4318. Binary lag remains unresolved.
2. Deploy the available upstream Pi fix.
   - [x] Before: policy-bearing smoke reproduces the flag failure.
   - [ ] Host: `yolo pack update && yolo stop && yolo`.
   - [ ] After: repeat the same smoke, probe closed backends, then settle alerts.
3. Recover stale-base settlements and session continuation.
   - [x] Before: three successful workers cannot settle; continuation tests fail.
   - [ ] After: prioritize the existing settlement repair, preserve original
     output, and clear faults only after the implicated input changes.
   - Startup automatically cleared old settlement faults, then reproduced them
     against the same retained metadata. Treat this as an active defect, not
     recovery. The existing settlement and overnight-roll repair workers run.
   - The gate declaration separately references a removed CPU-source test;
     `TestEdgesFileHonestAndEnvRead` fails. A deduplicated express repair was filed.
4. Reconcile check-in evidence and proof.
   - [x] Before: code-gate p50 265302 CPU ms, p90 930780 CPU ms over 20 runs;
     16 exceed the 120000 CPU ms pre-gate line. Doc/config p50 is 5402 CPU ms.
   - [x] After: recorded an evidence-verified degraded check-in and host
     deployment escalation. The duty remains open; current proof is not green.

## Evaluation Protocol & Stop Rules

Use only tillr CLIs for store access. Compare actual process state with recorded
workers; never report recorded runs as live processes. Do not reopen backends on
a sessionless smoke that omits the failing policy argument. Do not silently
rerun red tests or erase failed evidence. Serialize rolls and retain shared caches.

An independent verifier judges any landed code changes. `CLEARED` means the
contract passes; `CLEARED WITH FOLLOW-UPS` permits rolling proved production
behavior with non-blocking hygiene work in parallel; `HELD` names a concrete
production regression. More than two corrective sub-batches or two hours of roll
delay requires a fresh wide-angle plan. Retire this plan only after the contract
passes; an empty queue or upstream resolved ticket alone is insufficient.
