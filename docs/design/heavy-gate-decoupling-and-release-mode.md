---
title: "Heavy-gate decoupling and release mode"
author: "Agent"
date: 2026-12-06
updated: 2026-12-07
status: accepted
stage: BUILT
tags: [tillr, drain, gate, heavy-proof, release-mode, cadence, push, design]
summary: "Codifies the owner's 2026-12-03 rulings decoupling post-merge heavy suites from trunk red/green (120m / 30-landing cadence, best-effort heavy-repair-* items, no ordinary-landing supersession of in-flight proofs), documents release mode v1 (Stage 1 --stop-after cutoff and Stage 2 stabilization) and [push] modes (after-land / after-post-gate), and records the implemented slices (85752e75, 8e1ccde6, 8c12e893) that eliminated the 84-hour red-trunk starvation and priority-inversion defects."
next: "None — all slices (hgd1–hgd3) are built in HEAD (2c459f3c)."
depends-on:
  - landing-principles.md
  - ../reference/operating-rulings.md
related:
  - ../reference/load-invariant-test-budgets-and-slowness-profiling.md
  - ../reference/gate.md
  - ../tillr/roadmap.md
vantage:
  status-chip: true
---

# Heavy-gate decoupling and release mode

**Companion plan:** [`heavy-gate-decoupling-and-release-mode-plan.md`](./heavy-gate-decoupling-and-release-mode-plan.md)

**Status:** Built and source-verified on 2026-12-07 against `2c459f3c`. All capabilities in this design — heavy cadence, snapshot proof completion (`85752e75`), normal-mode obstacle decoupling (`8e1ccde6`), release mode v1 Stage 1 and Stage 2 with planner hold surfacing (`8c12e893`), and `[push]` modes — are implemented in the tree (see [Section 1.3](#13-implementation-status-on-head-2c459f3c) and [Section 4](#4-push-publish-modes-r-hgd5)).

> **In short.** Post-merge heavy suites run on a calm cadence (`120m` or `30` landings by default), complete their snapshot commit without being killed by ordinary landings, and file deduplicated best-effort `heavy-repair-*` items in normal mode without blocking ordinary work or inverting priority. When a release needs a green heavy gate, `tillr-drain release-mode` provides Stage 1 (`--stop-after <item-id|rank|milestone>`) to drain up to a priority cutoff and Stage 2 (`--enable`) to hold ordinary trunk merges until the heavy gate turns green.

**Why it matters.** Under active multi-lane velocity, coupling heavy post-merge checks to trunk red/green and killing in-flight heavy proofs on every overlapping landing caused an 84-hour red-trunk stall: `refs/tillr/green` could never advance because ordinary landings repeatedly cancelled the in-flight proof, while high-priority trunk-quality fixes touching the red package were held on `obstacle-trunk` / `trunk-broken` behind `refs/tillr/green` as lower-priority features in untouched packages kept landing.

**Open questions:** None. All five product and policy choices are settled by the owner's 2026-12-03 rulings ([`R-HGD1`](#R-HGD1)–[`R-HGD5`](#R-HGD5)), per [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents).

---

## 1. Problem, Root Cause, and Settled Owner Rulings

### 1.1 The 84-hour starvation and priority-inversion failure mode

Before slices `hgd1`–`hgd3` landed, three concrete mechanisms defeated the 2026-12-03 heavy-decoupling posture even though `config/tillr/gate-policy.json` already enabled `heavy_cadence` (`interval_minutes: 120`, `commit_threshold: 30`):

1. **In-flight heavy proof starvation and cadence bypass (resolved in `85752e75`):**
   - `HeavyRunner.RunAttempt` in [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go) unconditionally launched `startSupersedeWatcher` ([`tools/tillr-drain/heavyrun/heavy_supersede.go`](../../tools/tillr-drain/heavyrun/heavy_supersede.go)). Whenever any check was red — either newly failed or seeded from `check-watermarks.json` via `newHeavySupersedeState` — `commitSupersedesRedTip` cancelled the in-flight proof with `ErrHeavySuperseded` (`superseded by <sha>`) as soon as any ordinary landing touched an overlapping read path (such as `tools/tillr-drain/`).
   - `runDetachedHeavyLoop` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) and the in-process loop in `startHeavy` then re-entered immediately for a newer tip without consulting `l.heavyCadenceDue(heavyCtx, newest)`.
   - Together, high landing velocity killed each heavy proof before completion and restarted a replacement proof back-to-back, starving `refs/tillr/green` and burning unbounded post-gate CPU. This violated [Landing principles Section 2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [Section 3](./landing-principles.md#3-gate-what-will-be-the-tip-once): a mechanism whose cost rises with trunk activity is pointed the wrong way.

2. **`obstacle-trunk` priority inversion in normal decoupled mode (resolved in `8e1ccde6`):**
   - Although `heavy_loop.go` already called `l.decoupleHeavyFailures(ctx)` to file best-effort `heavy-repair-*` items instead of `fixer-main-*` items and skip `trunkproof.StateFailed`, the worker obstacle path did not consult `decoupleHeavyFailures`.
   - `gateCheckInventory` in [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) classified every check with `Scope == "tree" && Tier == "heavy"` as a trunk proof check. When a worker emitted `OBSTACLE: trunk` naming a decoupled heavy check, `triage.RouteObstacle` ([`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go)) replayed the check and called `AcquitRedWithPaths` (filing a `fixer-main-*` item and holding the worker's item on `trunk-broken`) or fell through to `recordObstacleHold` (`obstacle-trunk`, waiting on `ReleaseTrunkObstacleHolds` and `refs/tillr/green`).
   - High-priority items — including trunk-quality fixes touching the red package — therefore stalled on `obstacle-trunk` or `trunk-broken` while lower-priority features in unrelated packages kept landing.

3. **Invisible Stage 2 release-mode holds (resolved in `8c12e893`):**
   - `landCandidate` (`drain/loop.go`), `findLandableCandidates`, and `claimCandidateLand` (`drain/judge_landing.go`) held ordinary candidates from landing while `release_mode` was enabled, and [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) registered `"release-mode"`, but `planner` never emitted `ReasonReleaseMode` for gated ordinary candidates waiting on stabilization. That left held candidates unattributed in `tillr-drain why` and `tillr-view waiting`, contrary to [Landing principles Section 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report).
   - Verified on 2026-12-07 against `2c459f3c`: `rg -n 'ReasonReleaseMode' tools/tillr-drain/internal/planner/plan.go` returns the planner hold branch emitting `drainmodel.ReasonReleaseMode` (`8c12e893`).

### 1.2 Settled owner rulings (2026-12-03)

These five rulings from [Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) and [Section 2.3](../reference/operating-rulings.md#23-edit-items-in-place-and-publish-only-proved-commits) are the fixed contract for this design:

- <a id="R-HGD1"></a>**`R-HGD1` — Decouple heavy tests from trunk red/green:** Heavy post-merge tests run on a configurable schedule or commit-count threshold (`120m` or `30` landings default) with best-effort repair (`heavy-repair-*`) in normal mode. Heavy check failures must not declare trunk red, must not block ordinary items via `obstacle-trunk`, `trunk-broken`, or `red-cap`, and must not cause priority inversion where trunk-quality fixes touching the red package are held while lower-priority features keep landing.
- <a id="R-HGD2"></a>**`R-HGD2` — Never supersede an in-flight heavy proof on every ordinary landing:** A scheduled heavy proof runs to completion on its snapshot commit without being killed or restarted by ordinary landings, so high landing velocity cannot starve `refs/tillr/green`. This narrows the earlier 2026-12-02 [Operating rulings Section 1.6](../reference/operating-rulings.md#16-kill-obsolete-red-heavy-proofs-immediately) posture so ordinary landings never terminate an in-flight heavy proof.
- <a id="R-HGD3"></a>**`R-HGD3` — Release mode v1 (hold ordinary merges while stabilizing):** Explicitly hold ordinary merges to trunk while stabilizing on the heavy gate until the heavy gate turns green (no alternate landing branch in v1). Stabilization fixes (`fixer-main-*`, `heavy-repair-*`, disabled/flaky repairs, reverts, and remote-sync repairs) continue landing normally.
- <a id="R-HGD4"></a>**`R-HGD4` — Release mode Stage 1 priority cutoff:** Support `--stop-after <item-id|rank>` via CLI and store (structured to also accept an optional roadmap release marker once releases are part of the roadmap format): ordinary features at or ahead of the cutoff build and land normally; ordinary features past the cutoff hold from dispatch (`held behind release cutoff`); ad-hoc requests ranked ahead of the cutoff, fixers (`fixer-*`), and defects (`defect-*`) continue through normally.
- <a id="R-HGD5"></a>**`R-HGD5` — `[push]` publish modes:** Support explicit `[push] what` modes `after-land` (this repository's target) and `after-post-gate`, with no legacy `green` alias.

### 1.3 Implementation status on `HEAD` (`2c459f3c`)

Verified against `2c459f3c` on 2026-12-07; all six capabilities and all three plan slices (`hgd1`–`hgd3`) are built:

| Capability | Implementation in `HEAD` (`2c459f3c`) | Status |
| :--- | :--- | :--- |
| **Heavy cadence policy & state** | `HeavyCadencePolicy` in [`tools/tillr/testbudgets/heavy_cadence.go`](../../tools/tillr/testbudgets/heavy_cadence.go); `interval_minutes: 120`, `commit_threshold: 30` in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json); `heavy-cadence.json` and `heavycadence.ShouldRun` in [`tools/tillr-drain/internal/heavycadence/cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go); `Loop.startHeavy`, `runDetachedHeavyLoop`, and `reportHeavyRun` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) gate both initial launch and post-completion re-entry on `heavyCadenceDue` (`85752e75`). | Built (`hgd1`) |
| **Snapshot proof completion (no ordinary-landing supersede)** | Detached proof supervisor in [`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_proof_supervisor.go) propagates `NoSupersedeOrdinary`; `HeavyRunner.RunAttempt` ([`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go)) skips `startSupersedeWatcher` when `NoSupersedeOrdinary` is set, and `commitSupersedesRedTip` ([`tools/tillr-drain/heavyrun/heavy_supersede.go`](../../tools/tillr-drain/heavyrun/heavy_supersede.go)) supersedes only on trunk history rewrites or stabilization landings (`85752e75`). | Built (`hgd1`) |
| **Normal-mode heavy failure decoupling** | `Loop.decoupleHeavyFailures` files deduplicated `heavy-repair-*` items (`FileBestEffortRepairs`) and skips `fixer-main-*` and `trunkproof.StateFailed` in `heavy_loop.go`; `triage.RouteObstacle` ([`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go)), [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), and [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) route heavy-only `OBSTACLE: trunk` claims to best-effort repairs and auto-clear stale heavy-only `obstacle-trunk` holds (`8e1ccde6`). | Built (`hgd2`) |
| **Release mode Stage 1 cutoff (`--stop-after`)** | `tillr-drain release-mode --stop-after <item-id\|rank\|milestone>` / `--clear-cutoff` / `--status`, `drain_runtime_config` persistence (`release_cutoff`), `planner.heldBehindReleaseCutoff` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)), `why.go`, `tillr-view`, and `Home.tsx`, verified by `TestReleaseCutoffHoldsPostCutoffFeaturesAndAllowsFixersDefectsAndAdHoc`. | Built |
| **Release mode Stage 2 stabilization (`--enable`)** | `tillr-drain release-mode --enable` / `--disable`, cadence bypass (`ShouldRun` when `releaseMode == true`), landing hold in `landCandidate` / `findLandableCandidates` / `claimCandidateLand`, auto-clear on green in `clearReleaseModeOnGreen` (`TestReleaseModeHoldsOrdinaryMergesUntilHeavyGateGreen`), and `ReasonReleaseMode` emission in `planner` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) surfaced in `why` and `tillr-view waiting` (`8c12e893`). | Built (`hgd3`) |
| **`[push]` publish modes (`R-HGD5`)** | `PushAfterLand = "after-land"` and `PushAfterPostGate = "after-post-gate"` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go); legacy `"green"` refused (`TestRefusalsNameFileKeyAndExpectation` in [`tools/tillr/settings/settings_test.go`](../../tools/tillr/settings/settings_test.go)); [`.tillr.toml`](../../.tillr.toml) configured to `what = "after-land"`. | Built |

---

## 2. Normal Mode Architecture: Calm Cadence and Decoupled Heavy Checks

### 2.1 Snapshot proof completion without ordinary-landing supersession (`D-HGD1`)

When a heavy proof begins at commit `tip` (either in-process via `HeavyRunner.RunAttempt` or out-of-process via `heavyrun.HeavyProofSpec` and `--tillr-heavy-proof`), it owns a fixed snapshot checkout at `tip` and runs to completion:

1. **Ordinary landings never cancel an in-flight proof:** `NoSupersedeOrdinary bool` on `HeavyRunner` (`heavyrun/heavy.go`) and `heavyrun.HeavyProofSpec` (`heavyrun/heavy_proof_supervisor.go`) controls supersession (`85752e75`). In normal decoupled mode (`l.decoupleHeavyFailures(ctx)`), `NoSupersedeOrdinary` is `true`, and `RunAttempt` does not start `startSupersedeWatcher` at all. Even when `NoSupersedeOrdinary` is `false` (release stabilization mode or non-decoupled legacy policy), `commitSupersedesRedTip` (`heavyrun/heavy_supersede.go`) supersedes only when trunk history was rewritten (`!onTrunk`) or an explicit stabilization landing (`hasFixerLandingInRange`, including `heavy-repair-*`) landed — never because an ordinary feature landing happened to touch a path inside a red check's `Reads` / `ObservedReads`.
2. **Cadence gate on post-run loop re-entry:** After a heavy proof finishes and `reportHeavyRun` records `heavy-cadence.json`, both `runDetachedHeavyLoop` and the in-process goroutine in `startHeavy` (`drain/heavy_loop.go`) check `l.heavyCadenceDue(heavyCtx, newest)` before looping for a newer `newest != attempted`. If cadence is not due (and the run was not explicitly superseded in release mode), the heavy goroutine exits cleanly and waits for the next `120m` interval or `30`-landing threshold.
3. **Advancing `refs/tillr/green` on a behind-tip snapshot:** `settleDetachedHeavyProof` (`drain/heavy_loop.go`) and `RunAttempt` (`heavyrun/heavy.go`) already verify `fixer.TrunkAncestor(ctx, root, tip, current)` rather than requiring `tip == current`. Letting the snapshot finish therefore advances `refs/tillr/green` to `tip` even when ordinary landings moved `main` ahead while the proof was running.

### 2.2 Decoupling `obstacle-trunk` and `trunk-broken` in normal mode (`D-HGD2`)

In normal decoupled mode (`l.decoupleHeavyFailures(ctx) == true`), heavy post-merge checks (`Scope == "tree" && Tier == "heavy"` in `gateCheckInventory`) are observational health signals, not trunk-blocking gates:

1. **Worker `OBSTACLE: trunk` routing:** When a worker raises `OBSTACLE: trunk` and every named check in `CHECKS:` is a decoupled heavy post-merge check while `l.decoupleHeavyFailures(ctx)` is `true`:
   - `drain/obstacle_route.go` / `internal/triage/obstacle_route.go` does **not** call `AcquitRedWithPaths` (which would file `fixer-main-*` and hold the item on `trunk-broken`) and does **not** call `recordObstacleHold` (which would hold the item on `obstacle-trunk` waiting on `refs/tillr/green`).
   - Instead, it files or deduplicates a best-effort `heavy-repair-*` item for the named heavy checks via `l.fileBestEffortHeavyRepairs` (reusing the existing deduplication by scope key in `internal/heavycadence/repairs.go`) and returns the item to its worker uncounted (`RefusalNoOp`) with a concise explanation that those checks are decoupled post-merge heavy checks and do not block ordinary landing.
   - If the obstacle names any non-heavy / pre-gate check, or if `release_mode` is active (`decoupleHeavyFailures == false`), the existing trunk-obstacle replay and hold flow runs unchanged.
2. **Clearing stale decoupled `obstacle-trunk` holds:** In `Loop.releaseTrunkObstacleHolds` (`drain/obstacle_hold.go`), when `l.decoupleHeavyFailures(ctx)` is `true`, any pre-existing `obstacle-trunk` hold whose `Checks` list contains only decoupled heavy post-merge checks is cleared immediately with reason `"decoupled heavy check in normal mode"` so items stranded before a restart or mode transition resume immediately without manual intervention.
3. **Preserving pre-gate and stale-base protections:** `CheckObstacleTrunkGuard` (`tools/tillr-run/run/trunk_green_notice.go`) and pre-gate changed-package checks continue to govern candidate correctness before merge. High-priority trunk-quality fixes touching a package with a red heavy check therefore build, pass pre-gate, and land in normal rank order with zero priority inversion.

---

## 3. Release Mode v1: Stage 1 Cutoff and Stage 2 Stabilization

Release mode v1 is a two-stage operator workflow managed via `tillr-drain release-mode` and stored in `drain_runtime_config` (`release_mode` and `release_cutoff`), with no alternate landing branch required:

1. **Stage 1 — Priority cutoff (`--stop-after <item-id|rank|milestone>`):** Built (`R-HGD4`). `SetReleaseCutoff` resolves an item ID, a synced roadmap `##` milestone heading/prefix (ready for roadmap release markers), or a raw rank token into a `ReleaseCutoff` rank. `planner.heldBehindReleaseCutoff` (`internal/planner/plan.go`) holds ordinary items ranked after the cutoff with `held behind release cutoff <target>` (`class = "parked"`), while letting ordinary items at/ahead of the cutoff, express items at/ahead of the cutoff (or unranked), `fixer-*`, `defect-*`, generated repairs, and release stabilization items dispatch normally. `--clear-cutoff` removes the cutoff.
2. **Stage 2 — Stabilization (`--enable` / `--disable`):** Built (`R-HGD3`). Enabling `release_mode`:
   - sets `decoupleHeavyFailures(ctx)` to `false`, so heavy check failures file `fixer-main-*` items and drive stabilization;
   - bypasses `heavy_cadence` in `heavycadence.ShouldRun` so the heavy gate runs immediately against the latest stabilization commit;
   - holds ordinary candidates from landing in `findLandableCandidates`, `claimCandidateLand`, and `landCandidate` while allowing `IsReleaseStabilizationItem` (`fixer-main-*`, `heavy-repair-*`, `repair-disabled-*`, `flaky-*`, `revert-main-*`, `disable-main-*`, remote-sync repairs) to land;
   - clears `release_mode` automatically in `clearReleaseModeOnGreen` once the heavy gate passes and advances `refs/tillr/green`.
3. **Planner and observability parity (`D-HGD3`, designer decision that the owner may overturn):** `releaseState.Enabled` is wired into `planner` (`internal/planner/plan.go`) alongside `releaseCutoff` (`8c12e893`). When `p.releaseMode` is `true` and an item has a gated ordinary candidate waiting to land (`!IsReleaseStabilizationItem(item.ItemID)`), `planner` emits `ActionHold` with `ReasonReleaseMode` (`"release-mode"`, registered in `holdrules.Rules`). Both `tillr-drain why` and `tillr-view waiting` then report the exact hold reason and clear it automatically when `release_mode` turns off on green. Rejected alternatives: leaving Stage 2 landing holds enforced only inside `landCandidate` / `findLandableCandidates` / `claimCandidateLand` (silent skip/retry without a planner hold reason) was rejected because it hides parked work from `why` and `tillr-view waiting` in violation of [Landing principles Section 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report); synthesizing a `"release-mode"` label only inside `why` and `tillr-view` read paths was rejected because display-only heuristics drift from planner hold rules.

---

## 4. `[push]` Publish Modes (`R-HGD5`)

`[push]` mode support is complete in `HEAD` (`2c459f3c`, verified 2026-12-07):

- [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) defines `PushAfterLand = "after-land"` and `PushAfterPostGate = "after-post-gate"` and rejects `"green"` (`TestRefusalsNameFileKeyAndExpectation` in [`tools/tillr/settings/settings_test.go`](../../tools/tillr/settings/settings_test.go)).
- [`.tillr.toml`](../../.tillr.toml) sets `[push] what = "after-land"` for this repository.
- [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go) and [`tools/tillr-drain/drain/remote_sync.go`](../../tools/tillr-drain/drain/remote_sync.go) execute `after-land` after each landing and `after-post-gate` only after `refs/tillr/green` advances.

No further code slice is required for `R-HGD5`.

---

## 5. Decision Ledger and Open Questions

### 5.1 Decision ledger

| ID | Decision | Authority | Date |
| :--- | :--- | :--- | :--- |
| [`R-HGD1`](#R-HGD1) | Decouple heavy post-merge tests from trunk red/green (`120m` or `30` landings default, best-effort `heavy-repair-*`, never block ordinary items via `obstacle-trunk` / `trunk-broken` / `red-cap` or invert priority). | Owner | 2026-12-03 |
| [`R-HGD2`](#R-HGD2) | Never supersede an in-flight heavy proof on ordinary landings; let each scheduled proof complete on its snapshot commit so high landing velocity cannot starve `refs/tillr/green`. | Owner | 2026-12-03 |
| [`R-HGD3`](#R-HGD3) | Release mode v1 holds ordinary trunk merges while stabilizing on the heavy gate until green (no alternate landing branch in v1). | Owner | 2026-12-03 |
| [`R-HGD4`](#R-HGD4) | Release mode Stage 1 `--stop-after <item-id\|rank>` cutoff holds ordinary features past the cutoff while allowing up-to-cutoff features, ahead-of-cutoff ad-hoc requests, fixers, and defects through normally. | Owner | 2026-12-03 |
| [`R-HGD5`](#R-HGD5) | `[push]` supports `after-land` (this repo's target) and `after-post-gate` with no legacy `green` alias. | Owner | 2026-12-03 |
| <a id="D-HGD1"></a>`D-HGD1` | Disable `startSupersedeWatcher` when `NoSupersedeOrdinary` is set (normal decoupled mode), restrict `commitSupersedesRedTip` to history rewrites and stabilization landings only, and gate `runDetachedHeavyLoop` / `startHeavy` post-run re-entry on `heavyCadenceDue` (rejected: keeping read-path overlap supersession with a debounce timer, which still scales cancellations with landing velocity). | Designer (owner may overturn) | 2026-12-06 |
| <a id="D-HGD2"></a>`D-HGD2` | In normal decoupled mode, route worker `OBSTACLE: trunk` claims naming only heavy post-merge checks to deduplicated `heavy-repair-*` filing + uncounted worker return, and auto-clear stale heavy-only `obstacle-trunk` holds in `releaseTrunkObstacleHolds` (rejected: ignoring heavy-check obstacles silently without filing `heavy-repair-*`, which would drop failure signals, or keeping `obstacle-trunk` holds until manual clear). | Designer (owner may overturn) | 2026-12-06 |
| <a id="D-HGD3"></a>`D-HGD3` | Emit `ReasonReleaseMode` from `planner` (`tools/tillr-drain/internal/planner/plan.go`) for gated ordinary candidates held during Stage 2 stabilization so `why` and `tillr-view waiting` accurately report held work (rejected: silent landing-only skips without a planner hold reason, which hide parked work, or display-only heuristics in `why` / `tillr-view`, which drift from planner hold rules). | Designer (owner may overturn) | 2026-12-06 |

### 5.2 Open questions

None. All product and policy questions are settled by [`R-HGD1`](#R-HGD1)–[`R-HGD5`](#R-HGD5).
