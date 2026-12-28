---
title: "Drain recovery plan"
status: active
stage: CURRENT
summary: "Verify post-relaunch recovery, keep ordinary work independent of trunk proof, and close the remaining reliability evidence gaps."
---

# Drain recovery plan

Revision 7 (2026-12-27) supersedes the Pillar 1 receipt-only closure plan with the owner-mandated
**Exact-Selector Trunk Recovery Plan** below, after cold audit `8fcdf270` proved that production
dispatch (`PlanRedReproof` + `heavy_loop.go:335–365`) still launched the full 6-shard
`go-test-tillr-drain` suite instead of exact failing named selectors. Revision 6's five-pillar
long-term plan remains below for Pillars 2–5. The old dated observations below are historical
baselines, not a current live readback. For live drain inspection, use the
[operating manual](../reference/whale-operating-manual.md).

## Exact-Selector Trunk Recovery Plan (Revision 7, Owner-Approved 2026-12-27)

**Non-negotiable owner contract (zero exceptions):**
- Never freeze `main` or pause ordinary landings to finish a full-suite proof.
- When a heavy check fails, extract and persist the complete named failure inventory (`pass`, `fail`, `skip`, `timeout` + culprit + unexecuted).
- In recovery mode, dispatch **only** the affected exact named red selectors — never substitute the parent suite (`go-test-tillr-drain`) when its red inventory is named.
- Treat drain landings and out-of-band `main` commits identically.
- The moment the last required named selector has a valid pass, close the parent suite watermark to **presumptive green** and advance `refs/tillr/green` immediately with **zero** second/full-suite run. Periodic heavy cadence exists solely for later rediscovery.
- Verify the **deployed live process** (binary identity, `heavy-attempt.spec.json`, process argv, watermarks, `refs/tillr/green`), never just `HEAD`.

### Live Status Matrix (`Code` vs `Deployed` vs `Observed`)

| Step | Scope & Exact File Targets | Code | Deployed | Observed |
|---|---|---|---|---|
| **Step 1 — Complete named red inventory** | `tools/tillr-drain/internal/gatespans/heavy_go.go`, `tools/tillr-drain/internal/gatespans/heavy_steps.go`, `tools/tillr-drain/heavyrun/red_reproof.go`, `tools/tillr-gate/shards/inventory.go` | landed (`4e4a5f4f`, `61b57c73`, `1c5c3ae3`, `0ea5ce8f`) | rolled (`9c82395ebe86`, keeper `4039089` / loop `4039108`) | **proved 2026-12-28 (M2):** `61b57c73` persisted all 13 exact named red selectors (`2 fail`, `11 timeout`); `9c82395ebe86` produced a complete (`incomplete=false`) inventory with 1 exact named selector (`TestARunWhoseItemIsAlreadyTerminalIsSettledWithoutJudging/closed/unsettled-commit`, `parent_check_id: go-test-tillr-drain`) and dropped all 13 superseded prior children |
| **Step 2 — Exact named-selector recovery dispatch** | `tools/tillr-drain/heavyrun/red_reproof.go`, `tools/tillr-drain/internal/heavycadence/repairs.go`, `tools/tillr-drain/drain/heavy_loop.go` | landed (`4de98764`, `f5705362`, `12962b50`, `90a3e6e1`, `9c82395ebe86`) | rolled (`9c82395ebe86`, keeper `4039089` / loop `4039108`) | **proved 2026-12-28 (M3):** durable `heavy.dispatch` emitted `purpose: "named-recovery"`, `only_red_checks: ""`, exact `selectors` (`13 -> 12 -> 10 -> 1`); live `ps` executed single-test `go test -json -count=1 -run ^<test>$ ./drain` with zero full-suite recovery substitute; incomplete-inventory escape fired only when prior receipt carried `Go test inventory incomplete:` |
| **Step 3 — Presumptive green on last valid selector pass** | `tools/tillr-drain/heavyrun/watermarks.go`, `tools/tillr-drain/drain/heavy_loop.go`, `tools/tillr/heavy/status.go` | landed (`1078f6a7`, `1c5c3ae3`) | rolled (`9c82395ebe86`, keeper `4039089` / loop `4039108`) | **proved 2026-12-28T01:11:01Z (M4):** after single-selector `heavy.dispatch` at `01:10:54Z` on `8d86d267`, `heavy.selector.settled` recorded `result: "pass"`, `parent_check_id: "go-test-tillr-drain"`, `green_advanced: true`, `derived_green: 1298e018eeda`; `check-watermarks.json` reached `55/55` green (`go-test-tillr-drain` `presumptive: true`, `green_commit: 8d86d267`) and `refs/tillr/green` advanced from `f971168d` to `1298e018eeda` in 7.12s with zero second full-suite run |
| **Step 4 — Deployed process verification, last-seat alarms & honest summary** | Deployed `tillr-drain`/`tillr-gate` binaries, `check-watermarks.json`, `refs/tillr/green`, fallback-alarm & `why --summary` acceptance tests | landed (`7fb1aa84`, `f5705362`, `286ae9ff`) | rolled (`286ae9ffc5e1`, keeper `1382897` / loop `1382915`, matching sha256 `0ba49673e8cf...`) | **proved 2026-12-28 (M1, M5, M6, M7):** cold `gpt-6.2-sol` M7 re-audit returned **PASS-WITH-CAVEATS** (M1–M5 **PASS**; M6 **PARTIAL** only because 0 candidate gates were live at the instant of sampling — `286ae9ff` `examinationOpenSQL` fix + `-race -count=2` regression test + `TestConstantTimeQueryPlans` verified and live). Ordinary lanes (`e886b35e`, `160e69a2`, `2136d4af`, `8d86d267`, `2e9d3971`) and direct pushes landed on `main` without freeze; `profile show --json` reports `["claude-floor", "copilot-bedrock-floor"]` (`active: copilot-bedrock-floor`) with zero spurious `backend-window` alarms |

### Step-by-Step Acceptance Criteria

1. **Step 1 — Complete, named red inventory (`heavy_go.go`, `heavy_steps.go`).**
   - Extract and persist exact per-test outcomes (`pass`, `fail`, `skip`, `timeout` + timeout culprit + unexecuted tests) from failed heavy gate artifacts, never collapsing a red suite to only a suite failure bit.
   - **Pass:** A fixture with a failure and an interrupted/timed-out shard preserves completed verdicts, names the timeout culprit when known, and never counts skipped/unexecuted tests as passing. Missing evidence is reported as a bounded diagnosis, never a freeze or false green.
2. **Step 2 — Exact named-selector reproof as primary recovery dispatch (`red_reproof.go`, `repairs.go`, `heavy_loop.go`).**
   - Return an explicit recovery mode carrying exact named selectors, separate from periodic heavy cadence and diagnostic discovery.
   - Do not admit the parent suite as a substitute when its red inventory is named.
   - Consume qualifying landing receipts first; use `JudgeRequired` for remaining affected exact selectors identically for drain landings and out-of-band commits.
   - **Pass:** Driving the real loop with a red suite and multiple named obligations records child requests for **exact selectors only**, **never invokes the parent suite command** in recovery mode, and allows unrelated ordinary work to land concurrently.
3. **Step 3 — Presumptive green on the last valid selector pass, with zero second run (`watermarks.go`, `heavy_loop.go`, `status.go`).**
   - Persist partial selector closure across moving `main` tips (do not erase a named obligation when an in-flight proof is superseded; carry evidence only when identity/impact rules support it, re-running only affected outstanding selectors otherwise).
   - When the final required exact selector passes validly, close the parent suite watermark to presumptive green and advance `refs/tillr/green` immediately without a full-suite re-run.
   - **Pass:** Simulated lane and out-of-band commits with tip movement between passes advance `refs/tillr/green` on the last valid selector pass with no freeze and no post-fix suite run; wrong-tree, no-test, timeout, and incomplete receipts cannot clear an obligation; a later ordinary cadence run can reopen red.
4. **Step 4 — Verify the deployed process, last-seat-only alarms, and honest summary.**
   - Roll the verified build live and inspect the deployed binary's identity, `.git/tillr-gate/heavy-attempt.spec.json`, live process argv, `check-watermarks.json`, and `refs/tillr/green` (fixing any single remaining red selector such as `TestWritingSessionAnswersFirstComment` through exact-selector recovery, not a full-suite freeze).
   - Add acceptance fixtures proving fallback profile `backend-window` alarms fire **only** when the final fallback profile is unavailable (not on non-final fallbacks) and proving `why --summary` matches real lane occupancy.
   - Keep profiling, storage compaction (`TILLR-557`), consumer-repo `D-OD8` (`TILLR-558`), and broader design-gap audits decoupled from green recovery.
   - **Pass:** Independent cold audit confirms every step above against code, deployed binary, and live observed state.

## Current Recovery Streams

M1 is 100% complete. Ordinary work remains independent of trunk proof; no timer, commit-count,
manual request, or obsolete-proof cancellation can retire a named selector's evidence obligation.
The true milestone cutoff governs release, and Wave 1 is the SoT. The five-pillar plan below is
ordered by milestone and priority; mechanical closeout tests are part of each pillar, not inferred
from status prose.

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

## 5-Pillar Three-Legged 5-Whys Long-Term Plan

Each pillar closes a structural cause across the technical, test/gate, and runtime-detection legs.
Tracked file targets and acceptance criteria are the contract; dated observations above remain
historical evidence only.

1. **Pillar 1 — M2, P0: Named-Selector Watermark Closure & Truthful Trunk Proof.** Fix the
   `why_summary.go:274` `TestArchitecture` violation. In `heavy_loop.go:829–909`, provide an
   evidence-preserving same-tree closure path for persisted named-selector reds. Report live
   failure, historical unretired selector, and out-of-catalog worker command as distinct states.
   **Accept when:** architecture test passes; same-tree passing evidence alone retires a named red;
   and fixture tests distinguish all three classifications without dropping persisted evidence.
2. **Pillar 2 — M2, P0: Automate Settlement, Not Clearing (retire `temp-unstick-5m`).** Encode
   durable recovery obligations in `hold-lifecycle.sm` and `run-recovery.sm`; `statemap --liveness`
   rejects dead-end clear/retry self-loops. Implement two-phase proof-backed `RestageLane` for
   `stale-base`, a command+environment preflight probe for `command-fault`, a typed five-destination
   retry circuit breaker, and causal-fingerprint watch folding.
   **Accept when:** liveness tests reject both self-loop classes; stale-base restaging retains and
   validates proof before mutation; preflight reproduces command and environment; all five circuit
   destinations are typed and bounded; and repeated causal episodes fold to one watch record.
3. **Pillar 3 — M2→M4, P0/P1: Admission & Graph Law + Versioned Policy.** Replace immutable-looking
   milestone names with immutable milestone IDs and typed admission credentials; remove the
   unconditional `defect-` prefix bypass at `plan.go:3291–3332`. Add root-blocker frontier and split
   leaf projection for `gp5`-style waits, a shared policy-version handshake on restart/roll, and
   Docs Wave 2 shelf cleanup.
   **Accept when:** only valid typed credentials bypass admission, milestone rename cannot change
   identity, graph projection identifies root blockers and leaf work, restart/roll refuses a policy
   version mismatch, and Docs Wave 2 has no stale/duplicate shelf entries under its audit test.
4. **Pillar 4 — M3 Fast Pass, P0: Single Revisioned Capacity Ledger & `<1s` Event-Delta Planner.**
   Unify scheduler, `statusline`, and `why --summary` on one revisioned ledger of `workers`,
   `reservations`, `examinations`, and `authorized_borrow`. Split `pass.go:4371` `plan` timing into
   attributable spans and move planning to an indexed event-delta active frontier. Track
   `idle-ready slot-seconds`.
   **Accept when:** all three readers agree on the same ledger revision and counts; a gate test at
   10× terminal history measures p99 planning below 1,000 ms; spans account for plan time; and
   idle-ready slot-seconds are emitted and tested.
5. **Pillar 5 — M5, P1: Cross-Session Fault-Class Structural Ratchet.** Fingerprint recovery episodes
   by `(fault_class, violated_invariant)` across items and sessions. On budget exhaustion, automatically
   open one durable milestone-linked structural investigation with a regression obligation.
   **Accept when:** replayed episodes across items/sessions deduplicate by the pair, budget exhaustion
   opens exactly one linked investigation, and its regression obligation is enforced before closure.
