---
title: "Heavy-gate decoupling and release mode"
status: accepted
stage: CURRENT
verified: 2026-12-07
verified_commit: e86b7bbe6df24945639f9d658e3250bf5e78b1be
covers:
  - config/tillr/gate-policy.json
  - .tillr.toml
  - tools/tillr/testbudgets/heavy_cadence.go
  - tools/tillr/settings/settings.go
  - tools/tillr/settings/settings_test.go
  - tools/tillr-drain/main.go
  - tools/tillr-drain/internal/drainmodel/constants.go
  - tools/tillr-drain/internal/heavycadence/cadence.go
  - tools/tillr-drain/internal/heavycadence/repairs.go
  - tools/tillr-drain/internal/heavycadence/release_mode.go
  - tools/tillr-drain/internal/planner/plan.go
  - tools/tillr-drain/internal/triage/obstacle_route.go
  - tools/tillr-drain/heavyrun/heavy.go
  - tools/tillr-drain/heavyrun/heavy_proof_supervisor.go
  - tools/tillr-drain/heavyrun/heavy_supersede.go
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/drain/heavy_loop.go
  - tools/tillr-drain/drain/heavycadence_bridge.go
  - tools/tillr-drain/drain/obstacle_route.go
  - tools/tillr-drain/drain/obstacle_hold.go
  - tools/tillr-drain/drain/loop.go
  - tools/tillr-drain/drain/judge_landing.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-drain/drain/post_landing.go
  - tools/tillr-drain/drain/remote_sync.go
  - tools/tillr-drain/drain/heavy_cadence_release_mode_test.go
  - tools/tillr-run/run/trunk_green_notice.go
  - tools/tillr-view/waiting.go
  - tools/tillr-view/release_mode_test.go
tags:
  - tillr
  - drain
  - gate
  - heavy-proof
  - release-mode
  - cadence
  - push
  - reference
summary: "How tillr decouples post-merge heavy suites from trunk red/green in normal mode (120m / 30-landing cadence, snapshot proof completion without ordinary-landing supersession, best-effort heavy-repair-* items, and decoupled obstacle-trunk routing), manages two-stage release mode via tillr-drain release-mode (--stop-after cutoff and --enable stabilization with ReasonReleaseMode planner holds), and executes explicit [push] publish modes (after-land and after-post-gate)."
vantage:
  status-chip: true
---

# Heavy-gate decoupling and release mode

**Status:** Verified 2026-12-07 against `e86b7bbe6df24945639f9d658e3250bf5e78b1be`. All
capabilities - heavy cadence (`85752e75`), snapshot proof completion without ordinary-landing
supersession (`85752e75`), normal-mode obstacle decoupling (`8e1ccde6`), release mode v1 Stage 1
cutoff and Stage 2 stabilization with `ReasonReleaseMode` planner holds (`8c12e893`), statemap
transition wiring (`70f4035f`), and `[push]` publish modes - are built on `main`. Standing owner
rulings ([`R-HGD1`](#R-HGD1)–[`R-HGD5`](#R-HGD5)) and designer's decisions
([`D-HGD1`](#D-HGD1)–[`D-HGD3`](#D-HGD3), open to owner overturn) are preserved in
[Why it's this way](#5-why-its-this-way).

In normal operation, post-merge heavy suites run on a calm cadence (`120m` or `30` landings by
default) while the last result is green. After a red result, cadence waits for landed fixes to
prove every previously failing check green. Heavy suites run to completion on their snapshot
commit without being cancelled by ordinary landings,
and file deduplicated best-effort `heavy-repair-*` items on failure without declaring the trunk red
or blocking ordinary work. When a release requires a green heavy gate, `tillr-drain release-mode`
provides Stage 1 (`--stop-after <item-id|rank|milestone>`) to drain up to a priority cutoff and
Stage 2 (`--enable`) to hold ordinary trunk merges until the heavy gate turns green.

| Component | Lives in |
| :--- | :--- |
| Heavy cadence policy & defaults (`interval_minutes`, `commit_threshold`, `decouple_trunk`) | [`tools/tillr/testbudgets/heavy_cadence.go`](../../tools/tillr/testbudgets/heavy_cadence.go) (`HeavyCadencePolicy`, `ParseHeavyCadenceRaw`, `ReadHeavyCadenceRepo`), [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) (`heavy_cadence`) |
| Cadence state (`heavy-cadence.json`), `ShouldRun`, best-effort `heavy-repair-*` filing, and runtime release-mode/cutoff persistence | [`tools/tillr-drain/internal/heavycadence/cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go) (`ShouldRun`), [`tools/tillr-drain/internal/heavycadence/repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go) (`FileBestEffortRepairs`), [`tools/tillr-drain/internal/heavycadence/release_mode.go`](../../tools/tillr-drain/internal/heavycadence/release_mode.go) (`SetReleaseMode`, `SetReleaseCutoff`, `ClearReleaseCutoff`) |
| Drain loop cadence bridge, heavy proof scheduling, and green auto-clear | [`tools/tillr-drain/drain/heavycadence_bridge.go`](../../tools/tillr-drain/drain/heavycadence_bridge.go) (`heavyCadenceDue`, `decoupleHeavyFailures`, `fileBestEffortHeavyRepairs`, `clearReleaseModeOnGreen`), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) (`startHeavy`, `runDetachedHeavyLoop`, `reportHeavyRun`, `settleDetachedHeavyProof`) |
| Snapshot proof completion and supersession guard (`NoSupersedeOrdinary`) | [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go) (`HeavyRunner.NoSupersedeOrdinary`, `HeavyRunner.RunAttempt`), [`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_proof_supervisor.go) (`HeavyProofSpec.NoSupersedeOrdinary`), [`tools/tillr-drain/heavyrun/heavy_supersede.go`](../../tools/tillr-drain/heavyrun/heavy_supersede.go) (`startSupersedeWatcher`, `commitSupersedesRedTip`, `hasFixerLandingInRange`) |
| Normal-mode heavy-check obstacle routing and stale hold clearing | [`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go) (`RouteObstacle`), [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) (`DecoupleHeavyFailures`), [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) (`gateCheckInventoryWithHeavy`, `releaseTrunkObstacleHolds`), [`tools/tillr-run/run/trunk_green_notice.go`](../../tools/tillr-run/run/trunk_green_notice.go) (`CheckObstacleTrunkGuard`) |
| Release-mode CLI, stabilization item classification, landing holds, and planner/view surfacing | [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) (`release-mode`), [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) (`IsReleaseStabilizationItem`, `IsHeavyRepairItem`), [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) (`heldBehindReleaseCutoff`, `ReasonReleaseMode`), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) (`"release-mode"`, `"held behind release cutoff"`), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`landCandidate`), [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) (`findLandableCandidates`, `claimCandidateLand`), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) (`why`), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) (`waitingRuleFor`, `assembleWaitingRows`) |
| Explicit `[push]` publish modes (`after-land` / `after-post-gate`) | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (`PushAfterLand`, `PushAfterPostGate`), [`tools/tillr/settings/settings_test.go`](../../tools/tillr/settings/settings_test.go) (`TestRefusalsNameFileKeyAndExpectation`), [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go) (`afterLandingCandidate`, `offerGreenAdvance`, `afterGreen`), [`tools/tillr-drain/drain/remote_sync.go`](../../tools/tillr-drain/drain/remote_sync.go) (`PushOnce`, `triggerPushNow`, `HasUnpublishedCommits`), [`.tillr.toml`](../../.tillr.toml) |
| Regression coverage | [`tools/tillr-drain/drain/heavy_cadence_release_mode_test.go`](../../tools/tillr-drain/drain/heavy_cadence_release_mode_test.go) (`TestReleaseModeHoldsOrdinaryMergesUntilHeavyGateGreen`, `TestReleaseCutoffHoldsPostCutoffFeaturesAndAllowsFixersDefectsAndAdHoc`), [`tools/tillr-view/release_mode_test.go`](../../tools/tillr-view/release_mode_test.go) (`TestWaitingSurfacesReleaseModeHoldAndClearsWhenResolved`) |

**Reads with:** [Gate](./gate.md) (fast and heavy tiers and post-merge trunk proofs),
[Heavy-proof transitions](./heavy-proof-transitions.md) (statemap lifecycle for trunk-proof,
green-ref, and release-mode transitions),
[Operating rulings](./operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)
(the 2026-12-03 decoupling, release-mode, and `[push]` rulings),
[Load-invariant test budgets and slowness profiling](./load-invariant-test-budgets-and-slowness-profiling.md)
(`gate-policy.json` budgets and `pre_gate_budget_ms`),
[Trunk-proof per-test disabling](./trunk-proof-per-test-flaky-judgment.md) (per-test disabling on
heavy failures), and [Landing principles](../design/landing-principles.md) (Principles 2, 3, and 7).

**Terms:**

- **Heavy post-merge check:** A gate check declared with `scope: "tree"` and `tier: "heavy"`
  (identified by `Loop.gateCheckInventoryWithHeavy` in
  [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go)) that
  runs after merge on a trunk snapshot rather than in the pre-merge fast gate.
- **Normal decoupled mode:** The operating state where `Loop.decoupleHeavyFailures(ctx)`
  ([`tools/tillr-drain/drain/heavycadence_bridge.go`](../../tools/tillr-drain/drain/heavycadence_bridge.go),
  via `heavy.EvaluateReleaseGate`) returns `true` (`heavy_cadence.decouple_trunk` is enabled and
  `release_mode` is off), so heavy check failures file best-effort `heavy-repair-*` items without
  blocking ordinary landings.
- **Stabilization item:** Any item for which `drainmodel.IsReleaseStabilizationItem`
  ([`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go))
  returns `true`: trunk fixers (`fixer-main-*`), heavy repairs (`heavy-repair-*`), disabled-test
  repairs, flaky repairs, remote-sync repairs, automatic reverts (`revert-main-*`), and disable
  items (`disable-main-*`).

---

## 1. Normal mode: calm cadence and snapshot proof completion

### 1.1 Heavy cadence gating

[`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) configures `heavy_cadence`
with `interval_minutes: 120` and `commit_threshold: 30`; `ParseHeavyCadenceRaw`
([`tools/tillr/testbudgets/heavy_cadence.go`](../../tools/tillr/testbudgets/heavy_cadence.go))
defaults `DecoupleTrunk` to `true`. `heavycadence.ShouldRun`
([`tools/tillr-drain/internal/heavycadence/cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go))
evaluates persisted cadence state (`heavy-cadence.json`) against the current trunk tip and
`refs/tillr/green`:

- When `releaseMode` is `true`, `ShouldRun` returns `true` (`"release-mode"`) whenever `tip != greenSHA`,
  bypassing both the time interval and the commit-count threshold.
- In normal mode, `ShouldRun` returns `false` (`"already-judged-tip"` or `"cadence-not-due"`) until
  either `interval_minutes` has elapsed since `LastRunAt` (`"interval-elapsed"`) or at least
  `commit_threshold` commits have landed since `LastTipSHA` (`"commit-threshold"`).

Both initial launch (`Loop.startHeavy`) and post-completion re-entry (`runDetachedHeavyLoop` and
the in-process goroutine in `startHeavy`,
[`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)) consult
`Loop.heavyCadenceDue` before starting or looping for a newer trunk tip. After `reportHeavyRun`
records the completed proof in `heavy-cadence.json`, ordinary landings that moved `main` while the
proof was running do not trigger immediate back-to-back reruns unless cadence is due again.

### 1.2 Snapshot proof completion without ordinary-landing supersession

When a heavy proof starts at commit `tip` (in-process via `HeavyRunner.RunAttempt` or
out-of-process via `heavyrun.HeavyProofSpec`), it owns a fixed snapshot checkout at `tip` and runs
to completion:

1. **Ordinary landings never cancel an in-flight proof (`D-HGD1`):** `Loop.startHeavy` and
   detached proof staging set `NoSupersedeOrdinary` to `l.decoupleHeavyFailures(ctx)` on
   `HeavyRunner` ([`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go))
   and `HeavyProofSpec`
   ([`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_proof_supervisor.go)).
   When `NoSupersedeOrdinary` is `true`, `HeavyRunner.RunAttempt` skips `startSupersedeWatcher`
   entirely.
2. **Stabilization-only supersession when watcher is active:** Even when `NoSupersedeOrdinary` is
   `false` (during release stabilization or when `decouple_trunk` is explicitly disabled),
   `commitSupersedesRedTip`
   ([`tools/tillr-drain/heavyrun/heavy_supersede.go`](../../tools/tillr-drain/heavyrun/heavy_supersede.go))
   supersedes only on trunk history rewrites (`!onTrunk`) or explicit stabilization landings
   (`hasFixerLandingInRange`), never because an ordinary feature landing touched a path overlapping
   a red check.
3. **Advancing `refs/tillr/green` on a behind-tip snapshot:** `settleDetachedHeavyProof`
   ([`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)) and
   `HeavyRunner.RunAttempt` verify `fixer.TrunkAncestor(ctx, root, tip, current)` rather than
   requiring `tip == current`, so a passing snapshot advances `refs/tillr/green` to `tip` even when
   ordinary landings moved `main` ahead while the proof ran.

---

## 2. Normal mode: decoupled heavy failures and obstacle routing

When `Loop.decoupleHeavyFailures(ctx)`
([`tools/tillr-drain/drain/heavycadence_bridge.go`](../../tools/tillr-drain/drain/heavycadence_bridge.go),
via `heavy.EvaluateReleaseGate`) is `true`, heavy post-merge checks act as observational health
signals rather than trunk-blocking gates:

1. **Best-effort `heavy-repair-*` filing:** On heavy check failures, `drain/heavy_loop.go` calls
   `Loop.fileBestEffortHeavyRepairs` (`heavycadence.FileBestEffortRepairs` in
   [`tools/tillr-drain/internal/heavycadence/repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go))
   to file deduplicated `heavy-repair-*` items by scope key, skipping `fixer-main-*` filing and
   `trunkproof.StateFailed`.
2. **Worker `OBSTACLE: trunk` routing (`D-HGD2`):** `drain/obstacle_route.go` passes
   `DecoupleHeavyFailures: l.decoupleHeavyFailures(ctx)` into `triage.RouteObstacle`
   ([`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go)).
   When every check named in `CHECKS:` is a decoupled heavy post-merge check (`Scope == "tree" &&
   Tier == "heavy"` from `gateCheckInventoryWithHeavy`), `RouteObstacle` does not call
   `AcquitRedWithPaths` (`fixer-main-*` / `trunk-broken`) and does not call `recordObstacleHold`
   (`obstacle-trunk`). Instead, it files or deduplicates a best-effort `heavy-repair-*` item and
   returns the item to its worker uncounted (`RefusalNoOp`) with an explanation that decoupled heavy
   checks do not block ordinary landing. Obstacles naming any pre-gate / non-heavy check, or raised
   while `release_mode` is active (`decoupleHeavyFailures == false`), run the standard trunk-obstacle
   replay and hold flow.
3. **Auto-clearing stale heavy-only holds:** `Loop.releaseTrunkObstacleHolds`
   ([`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go))
   passes `DecoupleHeavyChecks: l.decoupleHeavyFailures(ctx)` and clears any pre-existing
   `obstacle-trunk` hold whose `Checks` list contains only decoupled heavy post-merge checks with
   reason `"decoupled heavy check in normal mode"`.
4. **Pre-gate protections remain intact:** `CheckObstacleTrunkGuard`
   ([`tools/tillr-run/run/trunk_green_notice.go`](../../tools/tillr-run/run/trunk_green_notice.go))
   and pre-gate changed-package checks continue to govern candidate correctness before merge, so
   high-priority fixes touching a package with a red heavy check build, pass pre-gate, and land in
   normal rank order without priority inversion.

---

## 3. Release mode v1: Stage 1 cutoff and Stage 2 stabilization

`tillr-drain release-mode` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)) manages
two-stage release stabilization backed by `drain_runtime_config` (`release_mode` and
`release_cutoff` in
[`tools/tillr-drain/internal/heavycadence/release_mode.go`](../../tools/tillr-drain/internal/heavycadence/release_mode.go)),
with no alternate landing branch:

1. **Stage 1 - Priority cutoff (`--stop-after <item-id|rank|milestone>` / `--clear-cutoff`):**
   `SetReleaseCutoff` resolves an item ID, a synced roadmap `##` milestone heading/prefix, or a raw
   rank token into a `ReleaseCutoff` rank. `planner.heldBehindReleaseCutoff`
   ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go))
   holds ordinary items ranked after the cutoff under `"held behind release cutoff"`
   (`class = "parked"` in
   [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)),
   while ordinary items at or ahead of the cutoff, express items at or ahead of the cutoff (or
   unranked), `fixer-*`, `defect-*`, generated repairs, and stabilization items dispatch normally.
2. **Stage 2 - Stabilization (`--enable` / `--disable` / `--status`):** Enabling `release_mode`:
   - causes `Loop.decoupleHeavyFailures(ctx)` to return `false`, so heavy failures file
     `fixer-main-*` items and drive stabilization;
   - bypasses `heavy_cadence` in `heavycadence.ShouldRun` so the heavy gate runs immediately against
     each stabilization commit;
   - holds ordinary candidates from landing in `findLandableCandidates`, `claimCandidateLand`
     ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)),
     and `landCandidate` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go))
     while permitting stabilization items (`IsReleaseStabilizationItem`) to land;
   - clears `release_mode` automatically in `Loop.clearReleaseModeOnGreen`
     ([`tools/tillr-drain/drain/heavycadence_bridge.go`](../../tools/tillr-drain/drain/heavycadence_bridge.go),
     via `heavy.ShouldClearReleaseModeOnGreen`, called from `reportHeavyRun`) once the heavy gate
     passes and advances `refs/tillr/green`.
3. **Planner and observability surfacing (`D-HGD3`):** `planner`
   ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go))
   reads `releaseState.Enabled` alongside `releaseCutoff`. When `p.releaseMode` is `true` and an
   item has a gated ordinary candidate waiting to land (`!drainmodel.IsReleaseStabilizationItem(item.ItemID)`),
   `planner` emits `ActionHold` with `drainmodel.ReasonReleaseMode` (`"release-mode"`, registered in
   `holdrules.Rules` in
   [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)).
   In `why` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)), the
   `d.From == "candidate" && d.Reason != ReasonGateReplay && d.Reason != ReasonReleaseMode` branch
   preserves the `release-mode` hold reason on gated candidates, and `waitingRuleFor` /
   `assembleWaitingRows` ([`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go),
   covered by `TestWaitingSurfacesReleaseModeHoldAndClearsWhenResolved` in
   [`tools/tillr-view/release_mode_test.go`](../../tools/tillr-view/release_mode_test.go)) surface
   the `"release-mode"` waiting row and clear it once `release_mode` disables and the next decision
   is `judge`.

---

## 4. `[push]` publish modes and current values

[`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) defines
`PushAfterLand = "after-land"` and `PushAfterPostGate = "after-post-gate"` and refuses the legacy
`"green"` alias (`TestRefusalsNameFileKeyAndExpectation` in
[`tools/tillr/settings/settings_test.go`](../../tools/tillr/settings/settings_test.go)).
In [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go),
`Loop.afterLandingCandidate` submits a tip push immediately after each landing when `Push.What` is
`settings.PushAfterLand`, whereas `Loop.offerGreenAdvance` and `Loop.afterGreen` push only after
`refs/tillr/green` advances when `Push.What` is `settings.PushAfterPostGate`.
In [`tools/tillr-drain/drain/remote_sync.go`](../../tools/tillr-drain/drain/remote_sync.go),
`PushOnce`, `Loop.triggerPushNow`, and `HasUnpublishedCommits` dispatch and count unpublished
commits against the same two `PushAfterLand` and `PushAfterPostGate` modes.

Verified at `e86b7bbe6df24945639f9d658e3250bf5e78b1be`:

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| `heavy_cadence.interval_minutes` | `120` | [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) |
| `heavy_cadence.commit_threshold` | `30` | [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) |
| `heavy_cadence.decouple_trunk` default | `true` | [`tools/tillr/testbudgets/heavy_cadence.go`](../../tools/tillr/testbudgets/heavy_cadence.go) (`ParseHeavyCadenceRaw`) |
| Repository `[push] what` | `"after-land"` | [`.tillr.toml`](../../.tillr.toml) |
| Supported `[push] what` publish modes | `"after-land"`, `"after-post-gate"` (`"green"` refused) | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) |
| Runtime config keys | `release_mode`, `release_cutoff` (`drain_runtime_config`) | [`tools/tillr-drain/internal/heavycadence/release_mode.go`](../../tools/tillr-drain/internal/heavycadence/release_mode.go) |
| Hold rule keys | `"release-mode"`, `"held behind release cutoff"` | [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) |

---

## 5. Why it's this way

Coupling post-merge heavy checks to trunk red/green and cancelling in-flight proofs on overlapping
ordinary landings causes proof starvation and priority inversion whenever landing velocity rises,
violating [Landing principles Section 2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch),
[Section 3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once), and
[Section 7](../design/landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report).
The 2026-12-03 owner rulings in
[Operating rulings Section 3.1](./operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)
and [Section 2.3](./operating-rulings.md#23-edit-items-in-place-and-publish-only-proved-commits)
therefore separate normal-mode heavy observation from release-mode stabilization.

### Standing owner rulings (2026-12-03)

From [Operating rulings Section 3.1](./operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)
and [Section 2.3](./operating-rulings.md#23-edit-items-in-place-and-publish-only-proved-commits):

| ID | Ruling | Authority | Date |
| :--- | :--- | :--- | :--- |
| <a id="R-HGD1"></a>`R-HGD1` | Decouple heavy post-merge tests from trunk red/green (`120m` or `30` landings default, best-effort `heavy-repair-*`, never block ordinary items via `obstacle-trunk` / `trunk-broken` / `red-cap` or invert priority). | Owner | 2026-12-03 |
| <a id="R-HGD2"></a>`R-HGD2` | Never supersede an in-flight heavy proof on ordinary landings; let each scheduled proof complete on its snapshot commit so high landing velocity cannot starve `refs/tillr/green` (narrows [Operating rulings Section 1.6](./operating-rulings.md#16-kill-obsolete-red-heavy-proofs-immediately) so ordinary landings never terminate an in-flight heavy proof). | Owner | 2026-12-03 |
| <a id="R-HGD3"></a>`R-HGD3` | Release mode v1 holds ordinary trunk merges while stabilizing on the heavy gate until green (no alternate landing branch in v1); stabilization fixes continue landing normally. | Owner | 2026-12-03 |
| <a id="R-HGD4"></a>`R-HGD4` | Release mode Stage 1 `--stop-after <item-id\|rank>` cutoff holds ordinary features past the cutoff while allowing up-to-cutoff features, ahead-of-cutoff ad-hoc requests, fixers, and defects through normally. | Owner | 2026-12-03 |
| <a id="R-HGD5"></a>`R-HGD5` | `[push]` supports `after-land` (this repo's target) and `after-post-gate` with no legacy `green` alias. | Owner | 2026-12-03 |

### Designer's decisions (owner may overturn)

| ID | Decision | Authority | Date |
| :--- | :--- | :--- | :--- |
| <a id="D-HGD1"></a>`D-HGD1` | Disable `startSupersedeWatcher` when `NoSupersedeOrdinary` is set (normal decoupled mode), restrict `commitSupersedesRedTip` to history rewrites and stabilization landings only, and gate `runDetachedHeavyLoop` / `startHeavy` post-run re-entry on `heavyCadenceDue` (rejected: keeping read-path overlap supersession with a debounce timer, which still scales cancellations with landing velocity). | Designer (owner may overturn) | 2026-12-06 |
| <a id="D-HGD2"></a>`D-HGD2` | In normal decoupled mode, route worker `OBSTACLE: trunk` claims naming only heavy post-merge checks to deduplicated `heavy-repair-*` filing + uncounted worker return, and auto-clear stale heavy-only `obstacle-trunk` holds in `releaseTrunkObstacleHolds` (rejected: ignoring heavy-check obstacles silently without filing `heavy-repair-*`, which would drop failure signals, or keeping `obstacle-trunk` holds until manual clear). | Designer (owner may overturn) | 2026-12-06 |
| <a id="D-HGD3"></a>`D-HGD3` | Emit `ReasonReleaseMode` from `planner` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) for gated ordinary candidates held during Stage 2 stabilization so `why` and `tillr-view waiting` accurately report held work (rejected: silent landing-only skips without a planner hold reason, which hide parked work, or display-only heuristics in `why` / `tillr-view`, which drift from planner hold rules). | Designer (owner may overturn) | 2026-12-06 |
