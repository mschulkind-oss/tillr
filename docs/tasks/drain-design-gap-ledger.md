# Drain Design-vs-Code Gap Ledger

**Baseline snapshot:** `45426cf6` (2026-12-27)
**Method:** 10 cold read-only `gpt-6.2-sol` scouts across 5 domains (Wave 1 `0a8adb96`, Wave 2 `50898d40`). Every entry is source-verified against both the settled design/reference contract and the current Go/TOML/`.sm` implementation, with its test escape and smallest shippable fix + real test.

> **Open owner rulings (2):**
> - **D2-02 (`falsified-by-repeat` timer retry):** `docs/design/tillr-closed-backend-probe.md` (`D-BP4`/`OQ-BP1`) forbids timer-only retry on unchanged inputs, while `closed_backend_probe_test.go:348–399` explicitly asserts slow same-input retry. Confirm which is authoritative.
> - **D5-06 (`tillr-roll --pi` / `--pi-extensions`):** `docs/design/tillr-utility-contracts/tillr-roll.md` (`D-UC17`) documents both flags and exit 1 on usage failure; `tools/tillr-roll/main.go` registers neither and exits 2. Confirm whether PI installation is retired or should be wired.

---

## P1 — Behavioral, Law & Silent-Failure Gaps (13)

| ID | Batch | Domain | Gap Summary | Contract | Code Reality | Status |
|---|---|---|---|---|---|---|
| **D1-01** | B1 | Green/Gate | Green-ref floor reads required check declarations from caller checkout instead of resolved trunk commit. | `docs/design/per-check-targeted-green.md:333–334` | `tools/tillr-drain/heavyrun/watermarks.go:255–292`, `tools/tillr/heavy/watermarks.go:181–224` | `done` (`99277e8e`) |
| **D1-02** | B1 | Green/Gate | Heavy proof silently discards corrupt/unreadable watermark read faults instead of surfacing diagnostic. | `docs/design/per-check-targeted-green.md:131–136` | `tools/tillr-drain/heavyrun/watermarks.go:48–56`, `heavy.go:347` | `done` (`99277e8e`) |
| **D1-03** | B2 | Green/Gate | Green tip proof records bypass open trunk-fixer case matching (`D-FCM1/2/3`), taking `RepairedAt`/generic fallback first. | `docs/design/tillr-fixer-case-match-on-green-base.md:249–251` | `tools/tillr-drain/drain/trunk.go:1094–1154` | `done` (`TestTrunkAlreadyRedMatchesOpenFixerCasesBeforeProofRepair`) |
| **D2-01** | B1 | Profiles | Profile-switch TOCTOU: selects from validated snapshot, then rereads disk JSON and installs without re-validating adapters/quota groups. | `docs/reference/tillr-quota-profile-switching.md:70,84,106–110` | `tools/tillr-drain/internal/policy/profile_select.go:605–630,667–715` | `done` (`b39f0642`) |
| **D2-02** | Hold | Profiles | `falsified-by-repeat` backend probe retries on unchanged-input timer; contradicts `D-BP4/OQ-BP1` (pinned by `closed_backend_probe_test.go:348–399`). | `docs/design/tillr-closed-backend-probe.md:151–169,246–249` | `tools/tillr-drain/internal/policy/closed_backend_probe.go:79–106,223–227` | `needs-ruling` |
| **D3-01** | B2 | Planner | Legacy unmarked `conflict-whale` records excluded from whale escalation reconciliation without verifying a live route exists. | `docs/design/tillr-mechanic-escalation.md:308`, `escalation-routing-transitions.md:29–44` | `tools/tillr-drain/drain/blocked.go:78–87`, `whale_escalation.go:39–61,81–90` | `in-progress` |
| **D3-03** | B2 | Planner | Mechanic `retry_with_brief` formerly authorized automatic work from prose alone. | [D-MC13](../design/tillr-mechanic-escalation.md#D-MC13) | `CheckBreakerRetry` verifies the dispatch binding and `recordDispatchStaged` spends the authorization with `drain.staged`. | `done` (`TestBreakerRetryWithBriefStartsFreshWorkerSession`, `TestBreakerRetryAuthorizationRejectsStaleEvidenceAndSurvivesStageFailure`) |
| **D4-01** | B1 | Lanes/Disk | `drain-slot-idle.toml` unconditionally silences `worktree-bound` even with 0 active workers (rejected by `D-WBE9`). | `docs/design/worktree-budget-largest-eviction.md:207–224` | `tools/tillr-watch/rules/drain-slot-idle.toml:18–24` | `done` (`0e37aab1`) |
| **D4-02** | B1 | Lanes/Disk | Sustained disk overshoot re-walks disk every 30s instead of keeping over-budget measurement (incl. run logs) for 5m / invalidator (`D-WBE8`). | `docs/design/worktree-budget-largest-eviction.md:181–205` | `tools/tillr-drain/drain/worktree_collect.go:639–645,733–739`, `worktreebudget/cache.go:16–18` | `done` (`0e37aab1`) |
| **D4-03** | M3 | Storage | Tiered storage semantic compaction (`OQ-TS2/3/5`) unbuilt; manual `tillr-store compact` still does legacy archive/delete/vacuum. | `docs/design/tiered-storage-and-event-compaction.md:249–286,334–337` | `tools/tillr-store/compact.go:272–308,518–579` | `queued-m3` |
| **D4-06** | B2 | Scratch | Released `/tmp/th-*` heavy-proof scratch formerly stayed until the owning loop exited. | [D-WT1](../reference/workspace-tmpfs-scratch.md#D-WT1) | `sweepStaleTmpDirsWith` now reclaims unlocked heavy-proof scratch if the Linux process reference check clears it, even while the owner lives. | `done` (`TestSweepReleasedHeavyTmpWithLiveMapping`) |
| **D5-01** | B1 | Statemap | Refreshing a closed backend window bumps `window_gen=window_gen+1` via direct SQL outside `backend-closure-store.sm`. | `tools/tillr-drain/schema/backend-closure-store.sm:1–35`, `backend-closure-store-transitions.md:27–34` | `tools/tillr-drain/internal/policy/quota_window.go:163–194` | `done` (`b39f0642`) |
| **D5-05** | B3 | Statemap | Migrate the remaining routers to automatic-recovery and fault-exit enforcement. | [D-SML11](../design/statemap-liveness.md#D-SML11) | `run-recovery.sm` and `hold-lifecycle.sm` pass `statemap check --liveness`. `TestRunRecoveryLivenessRejectsMissingAssuredExit` and `TestHoldLifecycleLivenessRejectsMissingAssuredExit` remove the assured exits and check that liveness fails. `TestRunRecoveryHeldStatesAdmit` covers admission and settlement in SQLite; `TestHoldLifecycleAdmissionAndSettlement` drives each admission through the router; `TestHoldLifecycleSweepSettlesAdmittedFault` verifies hold and dependency cleanup in SQLite. | Slices 1–2 `done`; remaining routers `queued` |

---

## P2 — Projection, Contract, Telemetry & Doc-Reality Gaps (11)

| ID | Batch | Domain | Gap Summary | Contract | Code Reality | Status |
|---|---|---|---|---|---|---|
| **D2-03** | B3 | Profiles | Named `profile show <name>` pairs unaccepted disk routing with the accepted snapshot's hash. | `docs/design/tillr-seat-profiles.md:339,406` (`D-DSP7`) | `tools/tillr-drain/internal/policy/profile_report.go:226–245` | `done` (`TestProfileShowUsesOneRevisionForHashRoutesAndCaps`) |
| **D2-04** | B3 | Profiles | `profile show` omits configured backend/seat/work caps and structured seat shares (`D-DSP7`, `D-LD2`). | `docs/design/tillr-seat-profiles.md:339,406`, `tillr-live-drain-config.md:233–235` | `tools/tillr-drain/internal/policy/profile_report.go:158–190` | `done` (`TestProfileShowUsesOneRevisionForHashRoutesAndCaps`) |
| **D3-02** | B2 | Planner | Named `why` omits transitive root's hold reason & next mover when distant root isn't in `answer.Rows` (`D-TAM4`). | `docs/design/typed-admission-and-milestone-identity.md:148–168` | `tools/tillr-drain/why.go:240–245`, `drain/why.go:197–204,289–350` | `done` (`8221afd1`) |
| **D4-04** | B3 | Lanes | `why --summary` mislabels cumulative `lease_epoch >= 100` rows as "churning free<->leased" with no time window or edge filter. | `docs/reference/lane-lease-transitions.md:69` | `tools/tillr-drain/internal/whyview/why_summary.go:409`, `why_summary.go:120` | `done` (`TestWhyCachedSummaryQuietLaneWithHighLeaseEpoch`) |
| **D4-05** | B3 | Roll | `roll-lifecycle-transitions.md` documents 5s `awaiting_restart` vs 30s child context in `roll.go`; timeout omits last milestone. | `docs/reference/roll-lifecycle-transitions.md:14,43` | `tools/tillr-roll/roll/roll.go:31,1003–1022` | `done` (`TestDefaultRestartDistinguishesDelayedAcknowledgmentFromRefusal`) |
| **D4-07** | B3 | WAL | Heartbeat alone samples periodic process CPU after checking for a due checkpoint. | [D-SCR3](../reference/store-checkpoint-restart.md#D-SCR3) | `keepSessionAlive` owns baseline and periodic sampling. | `done` (`TestHeartbeatCheckpointsBeforeRecordingProcessCPU`) |
| **D4-08** | B3 | DST | Saved DST schedules compare projected observations on a fresh replay and stop at the first divergent turn. | [OQ-DST1](../design/drain-deterministic-simulation.md#OQ-DST1) | `replayScheduleCase` passes the expected result to `dst.ReplayAgainst`. | `done` (`TestDSTSavedCases`, `TestDSTScheduleReplayStopsAtFirstProjectedDivergence`) |
| **D5-02** | B1 | Contracts | `tillr-loop describe` does not accept `--check-argv` (`D-UC20`). | `docs/design/tillr-utility-contracts/tillr-loop.md:22–33,126` | `tools/tillr-loop/loop/flags.go:51–59`, `loop.go:170–189` | `done` (`b39f0642`) |
| **D5-03** | B3 | Docs | Retired shipped `sml-7`/`sml-8` from the roadmap and separated the shipped checker from the pending router migration. | [D-SML11](../design/statemap-liveness.md#D-SML11) | `checkAutomaticRecovery` implements `SM011`–`SM013`; rollout is D5-05. | `done` (source and docs reconciled) |
| **D5-04** | B3 | Docs | Marked sibling resolution shipped and kept Git-based pack delivery open. | [D-SH1](../design/tillr-selfhosted-build.md#D-SH1) | `recoveryFace` resolves `examine` siblings. | `done` (`TestResolveExamineDefaultsToSiblingBeforePATH`, `TestPartialBundleRefusalExitsExternal`) |
| **D5-06** | Hold | Contracts | `tillr-roll` omits documented `--pi` / `--pi-extensions` flags and exits 2 instead of 1 (`D-UC17`). | `docs/design/tillr-utility-contracts/tillr-roll.md:25–30,79,122` | `tools/tillr-roll/main.go:18–31` | `needs-ruling` |

---

## Execution Plan

- **Batch 1 (In Progress — 3 parallel workers):** `D1-01`, `D1-02`, `D2-01`, `D4-01`, `D4-02`, `D5-01`, `D5-02` (7 gaps, 6 P1 + 1 P2).
- **Batch 2 (Next — 3 parallel workers):** `D1-03`, `D3-01`, `D3-02`, `D3-03`, `D4-06` (5 gaps, 4 P1 + 1 P2).
- **Batch 3 (Follow-up):** `D2-03`, `D2-04`, `D4-04`, `D4-05`, `D4-07`, `D4-08`, `D5-03`, `D5-04`, plus per-machine `D-SML11` migration (`D5-05`, after `run-recovery.sm`).
- **M3 Architectural Slice:** `D4-03` (tiered storage semantic compaction).
- **Awaiting Owner Ruling:** `D2-02`, `D5-06`.
