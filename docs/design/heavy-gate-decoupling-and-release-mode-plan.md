---
title: "Heavy-gate decoupling and release mode — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-06
planning-actions: none
depends-on:
  - heavy-gate-decoupling-and-release-mode.md
summary: "Surveyed at commit 2ac5fbaa: closes the three actual remaining gaps behind the 84-hour red-trunk starvation and priority-inversion incident without duplicating already-built release-mode CLI/cutoff or [push] modes — (hgd1) stop ordinary landings from superseding in-flight heavy proofs and enforce heavy cadence on loop re-entry, (hgd2) decouple obstacle-trunk and trunk-broken holds from heavy post-merge checks in normal mode, and (hgd3) surface ReasonReleaseMode in planner, why, and tillr-view waiting."
---

# Heavy-gate decoupling and release mode — implementation plan

**Design:** [`heavy-gate-decoupling-and-release-mode.md`](./heavy-gate-decoupling-and-release-mode.md)
**Tree surveyed at:** `2ac5fbaa` (2026-12-06)

All five owner rulings ([`R-HGD1`](./heavy-gate-decoupling-and-release-mode.md#R-HGD1)–[`R-HGD5`](./heavy-gate-decoupling-and-release-mode.md#R-HGD5)) are settled, and zero open questions block any slice. Tasks `hgd1` through `hgd3` target only the remaining unbuilt gaps; `tillr-drain release-mode` (`--enable`, `--disable`, `--stop-after`, `--clear-cutoff`, `--status`), `heavy_cadence` policy parsing, best-effort `heavy-repair-*` filing, and `[push]` modes (`after-land`, `after-post-gate`, no `green` alias) are already built and tested on `HEAD`.

## Ground truth on HEAD (`2ac5fbaa`)

- **Already built:**
  - `config/tillr/gate-policy.json` sets `heavy_cadence` (`interval_minutes: 120`, `commit_threshold: 30`); `tools/tillr/testbudgets/heavy_cadence.go` parses it with `DecoupleTrunk` defaulting `true`.
  - `tools/tillr-drain/internal/heavycadence/` implements `heavy-cadence.json`, `ShouldRun`, `FileBestEffortRepairs`, `SetReleaseMode`, `SetReleaseCutoff`, and `ClearReleaseCutoff`.
  - `tools/tillr-drain/main.go` exposes `tillr-drain release-mode` (`--enable`, `--disable`, `--stop-after`, `--clear-cutoff`, `--status`); `drain/plan.go` (`heldBehindReleaseCutoff`), `drain/loop.go` (`landCandidate`), `drain/judge_landing.go` (`findLandCandidates`, `claimCandidateLand`), `drain/why.go`, `tools/tillr-view/`, and `Home.tsx` enforce and render it.
  - `tools/tillr/settings/settings.go` implements `PushAfterLand` and `PushAfterPostGate` with `"green"` refused; `.tillr.toml` already sets `what = "after-land"`.
- **Remaining gaps causing the 84-hour starvation and priority inversion:**
  - `HeavyRunner.RunAttempt` (`tools/tillr-drain/heavyrun/heavy.go`) unconditionally runs `startSupersedeWatcher` (`tools/tillr-drain/heavyrun/heavy_supersede.go`), killing in-flight heavy proofs whenever an ordinary landing touches a red check's `Reads`/`ObservedReads`.
  - `runDetachedHeavyLoop` and `startHeavy` (`tools/tillr-drain/drain/heavy_loop.go`) loop on `newest != attempted` without re-checking `heavyCadenceDue`, bypassing the `120m` / `30`-landing cadence whenever ordinary landings move `main` during a proof.
  - `triage.RouteObstacle` (`tools/tillr-drain/internal/triage/obstacle_route.go`), `drain/obstacle_route.go`, and `drain/obstacle_hold.go` do not consult `decoupleHeavyFailures`, so worker `OBSTACLE: trunk` reports naming heavy checks still hold ordinary items on `obstacle-trunk` / `trunk-broken` behind `refs/tillr/green`.
  - `rg -n 'ReasonReleaseMode' tools/tillr-drain/drain/plan.go` returns nothing: gated ordinary candidates held from landing during Stage 2 stabilization are not surfaced as `release-mode` holds in `why` / `tillr-view waiting`.

## Map and traps

- **Drain architecture limits (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new domain `.go` files to `tools/tillr-drain/drain/`, add zero fields or mutexes to `struct Loop`, and keep bridge wrappers in `drain/*_bridge.go` concise.
- **Supersede tests (`tools/tillr-drain/heavyrun/heavy_supersede_test.go`):** Existing tests assert that a fixer landing or history rewrite supersedes a red heavy proof when `NoSupersedeOrdinary` is `false`. Preserve that release-mode / explicit-fixer behavior while ensuring ordinary feature landings never supersede an in-flight heavy proof.
- **Formatting and pack mirror:** Run `just format` (after `git add`) and `just pack-sync` for every commit touching `tools/tillr*`.

## Tasks

### Task hgd1: Stop ordinary landings from superseding in-flight heavy proofs and enforce cadence on loop re-entry

Add `NoSupersedeOrdinary bool` to `HeavyRunner` (`tools/tillr-drain/heavyrun/heavy.go`) and `HeavyProofSpec` (`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`), set it when `l.decoupleHeavyFailures(ctx)` is `true`, stop `commitSupersedesRedTip` (`tools/tillr-drain/heavyrun/heavy_supersede.go`) from cancelling an in-flight proof on ordinary non-stabilization landings, and gate the post-run `needMore` loop re-entry in `runDetachedHeavyLoop` and `startHeavy` (`tools/tillr-drain/drain/heavy_loop.go`) on `l.heavyCadenceDue` ([Section 2.1](./heavy-gate-decoupling-and-release-mode.md#21-snapshot-proof-completion-without-ordinary-landing-supersession-d-hgd1), [`R-HGD2`](./heavy-gate-decoupling-and-release-mode.md#R-HGD2), [`D-HGD1`](./heavy-gate-decoupling-and-release-mode.md#D-HGD1)).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./heavyrun -run 'Test.*Supersede' && go -C tools/tillr-drain test ./drain -run 'TestHeavyCadence|TestHeavy.*Supersede'`
- **Criteria:**
  - **c1:** `HeavyRunner.RunAttempt` skips `startSupersedeWatcher` when `NoSupersedeOrdinary` is `true`, and `commitSupersedesRedTip` never cancels an in-flight heavy proof for an ordinary non-stabilization landing.
  - **c2:** `runDetachedHeavyLoop` and `startHeavy` (`tools/tillr-drain/drain/heavy_loop.go`) re-check `l.heavyCadenceDue(heavyCtx, newest)` before looping after a completed proof, so ordinary landings during a proof do not trigger immediate back-to-back reruns when cadence is not due.
  - **c3:** Unit tests in `heavyrun/` and `drain/` verify that an ordinary landing touching a red check's path does not kill an in-flight heavy proof (allowing `refs/tillr/green` to advance on its snapshot commit) and that cadence skips back-to-back reruns after completion; `TestArchitecture` passes.

### Task hgd2: Decouple `obstacle-trunk` and `trunk-broken` holds from heavy post-merge checks in normal mode

Consult `l.decoupleHeavyFailures(ctx)` in `tools/tillr-drain/drain/obstacle_route.go`, `tools/tillr-drain/internal/triage/obstacle_route.go`, and `tools/tillr-drain/drain/obstacle_hold.go` so worker `OBSTACLE: trunk` claims naming only heavy post-merge checks file deduplicated best-effort `heavy-repair-*` items and return to the worker without holding on `obstacle-trunk` or `trunk-broken`, and `releaseTrunkObstacleHolds` clears any stale heavy-only `obstacle-trunk` holds in normal decoupled mode ([Section 2.2](./heavy-gate-decoupling-and-release-mode.md#22-decoupling-obstacle-trunk-and-trunk-broken-in-normal-mode-d-hgd2), [`R-HGD1`](./heavy-gate-decoupling-and-release-mode.md#R-HGD1), [`D-HGD2`](./heavy-gate-decoupling-and-release-mode.md#D-HGD2)).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** hgd1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/triage -run 'Test' && go -C tools/tillr-drain test ./drain -run 'TestObstacle|TestHeavyCadence'`
- **Criteria:**
  - **c1:** When `decoupleHeavyFailures(ctx)` is `true`, a worker's `OBSTACLE: trunk` naming only heavy post-merge checks (`Scope == "tree" && Tier == "heavy"`) does not hold the item on `obstacle-trunk` or `trunk-broken` and does not file `fixer-main-*`; instead it files/deduplicates a `heavy-repair-*` item and returns the item to its worker uncounted (`RefusalNoOp`).
  - **c2:** When `decoupleHeavyFailures(ctx)` is `true`, `Loop.releaseTrunkObstacleHolds` clears any pre-existing `obstacle-trunk` holds whose named checks are all decoupled heavy checks.
  - **c3:** Regression tests prove a high-priority item touching a red heavy-check package is never held on `obstacle-trunk` or `trunk-broken` in normal decoupled mode, while pre-gate checks and release-mode (`decoupleHeavyFailures == false`) trunk obstacles keep existing blocking behavior; `TestArchitecture` passes.

### Task hgd3: Surface `release-mode` landing holds in `planner`, `why`, and `tillr-view waiting`

Wire `releaseState.Enabled` into `planner` (`tools/tillr-drain/drain/plan.go`) so gated ordinary candidates (`!IsReleaseStabilizationItem`) waiting to land while Stage 2 `release_mode` is enabled plan as `ActionHold` with `ReasonReleaseMode` (`"release-mode"`), ensuring `tillr-drain why` and `tillr-view waiting` display the hold accurately and clear it once `release_mode` disables on green ([Section 3](./heavy-gate-decoupling-and-release-mode.md#3-release-mode-v1-stage-1-cutoff-and-stage-2-stabilization), [`R-HGD3`](./heavy-gate-decoupling-and-release-mode.md#R-HGD3), [`D-HGD3`](./heavy-gate-decoupling-and-release-mode.md#D-HGD3)).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** hgd2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestReleaseMode|TestWhy' && go -C tools/tillr-view test . -run 'TestWaiting|TestSnapshotAndStatusExposeReleaseMode'`
- **Criteria:**
  - **c1:** `planner` (`tools/tillr-drain/drain/plan.go`) reads `releaseState.Enabled` and holds gated ordinary candidates (`!IsReleaseStabilizationItem`) with `ReasonReleaseMode` (`"release-mode"`) while permitting stabilization items to proceed normally.
  - **c2:** `tillr-drain why` and `tillr-view waiting` surface the `release-mode` hold using `holdrules.Rules["release-mode"]` and stop reporting it once `release_mode` clears on green.
  - **c3:** Regression tests in `tools/tillr-drain/drain/heavy_cadence_release_mode_test.go` verify `Why()` output for held ordinary candidates vs. permitted stabilization items during `release_mode` and after auto-clear on green; `TestArchitecture` passes.
