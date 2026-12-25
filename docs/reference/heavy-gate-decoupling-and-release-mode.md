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
  - tools/tillr-drain/internal/heavycadence/cutoff.go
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
  - tools/tillr-drain/drain/cutoff_cli_test.go
  - tools/tillr-run/run/trunk_green_notice.go
tags:
  - tillr
  - drain
  - gate
  - heavy-proof
  - release-mode
  - cadence
  - push
  - reference
summary: "Routine heavy audits, the landed evidence required after a red proof, the retired release stabilization policy and current milestone cutoff, and push policy."
vantage:
  status-chip: true
---

# Heavy-gate decoupling and release mode

**Status:** The original implementation was verified on 2026-12-07 against
`e86b7bbe6df24945639f9d658e3250bf5e78b1be`. Since then, the milestone cutoff replaced release mode
(`8566beee`). The [historical rulings](#5-why-its-this-way) distinguish the two policies.

Routine post-merge audits run on a time or landing-count cadence (`120m` or `30` landings by
default). After a red proof, the next full proof is eligible only after landed passing evidence
covers every named check from that proof. Ordinary dispatch and landing continue independently;
failures route to deduplicated `heavy-repair-*` items. Release stabilization was explicitly
invoked, separate from red-trunk recovery. Today the milestone cutoff limits intake; it does not
start a heavy proof.

| Component | Lives in |
| :--- | :--- |
| Heavy cadence policy & defaults (`interval_minutes`, `commit_threshold`, `decouple_trunk`) | [`tools/tillr/testbudgets/heavy_cadence.go`](../../tools/tillr/testbudgets/heavy_cadence.go) (`HeavyCadencePolicy`, `ParseHeavyCadenceRaw`, `ReadHeavyCadenceRepo`), [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) (`heavy_cadence`) |
| Cadence state (`heavy-cadence.json`), `ShouldRun`, best-effort `heavy-repair-*` filing | [`cadence.go`](../../tools/tillr-drain/internal/heavycadence/cadence.go) (`ShouldRun`), [`repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go) (`CheckDue`, `FileBestEffortRepairs`) |
| Drain loop cadence bridge, heavy proof scheduling | [`tools/tillr-drain/drain/heavycadence_bridge.go`](../../tools/tillr-drain/drain/heavycadence_bridge.go) (`heavyCadenceDue`, `decoupleHeavyFailures`, `fileBestEffortHeavyRepairs`), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) (`startHeavy`, `runDetachedHeavyLoop`, `reportHeavyRun`, `settleDetachedHeavyProof`) |
| Snapshot proof completion and supersession guard (`NoSupersedeOrdinary`) | [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go) (`HeavyRunner.NoSupersedeOrdinary`, `HeavyRunner.RunAttempt`), [`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_proof_supervisor.go) (`HeavyProofSpec.NoSupersedeOrdinary`), [`tools/tillr-drain/heavyrun/heavy_supersede.go`](../../tools/tillr-drain/heavyrun/heavy_supersede.go) (`startSupersedeWatcher`, `commitSupersedesRedTip`, `hasFixerLandingInRange`) |
| Normal-mode heavy-check obstacle routing and stale hold clearing | [`tools/tillr-drain/internal/triage/obstacle_route.go`](../../tools/tillr-drain/internal/triage/obstacle_route.go) (`RouteObstacle`), [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) (`DecoupleHeavyFailures`), [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) (`gateCheckInventoryWithHeavy`, `releaseTrunkObstacleHolds`), [`tools/tillr-run/run/trunk_green_notice.go`](../../tools/tillr-run/run/trunk_green_notice.go) (`CheckObstacleTrunkGuard`) |
| Milestone cutoff CLI and configuration | [`main.go`](../../tools/tillr-drain/main.go) (`cutoffFace`), [`cutoff.go`](../../tools/tillr-drain/internal/heavycadence/cutoff.go), [`cutoff_cli_test.go`](../../tools/tillr-drain/drain/cutoff_cli_test.go) |
| Explicit `[push]` publish modes (`after-land` / `after-post-gate`) | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (`PushAfterLand`, `PushAfterPostGate`), [`tools/tillr/settings/settings_test.go`](../../tools/tillr/settings/settings_test.go) (`TestRefusalsNameFileKeyAndExpectation`), [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go) (`afterLandingCandidate`, `offerGreenAdvance`, `afterGreen`), [`tools/tillr-drain/drain/remote_sync.go`](../../tools/tillr-drain/drain/remote_sync.go) (`PushOnce`, `triggerPushNow`, `HasUnpublishedCommits`), [`.tillr.toml`](../../.tillr.toml) |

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
- **Normal decoupled mode:** When `heavy_cadence.decouple_trunk` is enabled,
  [`Loop.decoupleHeavyFailures`](../../tools/tillr-drain/drain/heavycadence_bridge.go) routes heavy
  failures to best-effort `heavy-repair-*` items without blocking ordinary landings.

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

- **Routine audits:** For a newer, unproved tip without an outstanding red proof, the time since
  `LastRunAt` or the number of landings since `LastTipSHA` determines when cadence is due.
- **Recovery after a red proof:** While any named check from the last red proof lacks landed
  passing evidence, `ShouldRun` returns `red-checks-unproved`. No timer, commit count, or manual
  request authorizes a full proof. Once the final named check has landed passing evidence,
  `red-checks-cleared` makes the newer tip eligible without waiting for the routine cadence.
  See [Operating ruling 1.6](./operating-rulings.md#16-kill-obsolete-red-heavy-proofs-immediately).

Both initial launch and re-entry after a completed proof consult `Loop.heavyCadenceDue`.
Canceling an obsolete pre-fix proof does not authorize a replacement. Neither red nor unproved
trunk pauses ordinary dispatch or landing; see the [operating manual](./whale-operating-manual.md).

### 1.2 Snapshot proof completion without ordinary-landing supersession

When a heavy proof starts at commit `tip` (in-process via `HeavyRunner.RunAttempt` or
out-of-process via `heavyrun.HeavyProofSpec`), it owns a fixed snapshot checkout at `tip`.
Keep a valid audit running even as ordinary landings advance the tip. When a fix lands for a
known failure on the older snapshot, stop that obsolete heavy-proof process, never a worker.
The supersession watcher below describes automatic behavior; ruling 1.6 also applies when the
operator must stop the obsolete proof.

1. **Ordinary landings do not cancel a valid audit (`D-HGD1`):** `Loop.startHeavy` and
   detached proof staging set `NoSupersedeOrdinary` to `l.decoupleHeavyFailures(ctx)` on
   `HeavyRunner` ([`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go))
   and `HeavyProofSpec`
   ([`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_proof_supervisor.go)).
   When `NoSupersedeOrdinary` is `true`, `HeavyRunner.RunAttempt` skips `startSupersedeWatcher`
   entirely.
2. **Stabilization-only supersession when watcher is active:** Even when `NoSupersedeOrdinary` is
   `false` (when `decouple_trunk` is explicitly disabled),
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
([`tools/tillr-drain/drain/heavycadence_bridge.go`](../../tools/tillr-drain/drain/heavycadence_bridge.go)) is `true`, heavy post-merge checks act as observational health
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
   checks do not block ordinary landing. Obstacles naming a pre-gate or non-heavy check follow the
   scoped trunk-obstacle replay flow and need candidate-specific evidence.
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

**Historical:** Stage 1 set a priority cutoff. Stage 2 held ordinary merges until a passing heavy
proof and required an explicit `tillr-drain release-mode --enable` invocation. It was never an
automatic response to a red proof. Commit `8566beee` removed the command and Stage 2; the
[CLI refusal test](../../tools/tillr-drain/drain/cutoff_cli_test.go) covers the retired command and
flags.

**Current:** `tillr-drain cutoff --root <repo> --stop-after <item-id|rank|milestone>` limits ordinary
admission past the named boundary. Read it back with `--status --json` and remove it with `--clear`.
This cutoff does not authorize a full proof after red or hold trunk merges until green.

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

Current configuration and source defaults:

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| `heavy_cadence.interval_minutes` | `120` | [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) |
| `heavy_cadence.commit_threshold` | `30` | [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) |
| `heavy_cadence.decouple_trunk` default | `true` | [`tools/tillr/testbudgets/heavy_cadence.go`](../../tools/tillr/testbudgets/heavy_cadence.go) (`ParseHeavyCadenceRaw`) |
| Repository `[push] what` | `"after-land"` | [`.tillr.toml`](../../.tillr.toml) |
| Supported `[push] what` publish modes | `"after-land"`, `"after-post-gate"` (`"green"` refused) | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) |
| Runtime cutoff key | `release_cutoff` | [`cutoff.go`](../../tools/tillr-drain/internal/heavycadence/cutoff.go) (`CutoffKey`) |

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

### Owner rulings (2026-12-03)

From [Operating rulings Section 3.1](./operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)
and [Section 2.3](./operating-rulings.md#23-edit-items-in-place-and-publish-only-proved-commits):

| ID | Ruling | Authority | Date |
| :--- | :--- | :--- | :--- |
| <a id="R-HGD1"></a>`R-HGD1` | Decouple heavy post-merge tests from trunk red/green (`120m` or `30` landings default, best-effort `heavy-repair-*`, never block ordinary items via `obstacle-trunk` / `trunk-broken` / `red-cap` or invert priority). | Owner | 2026-12-03 |
| <a id="R-HGD2"></a>`R-HGD2` | Let valid audits finish on their snapshots so ordinary landings cannot starve `refs/tillr/green`. Under [Operating ruling 1.6](./operating-rulings.md#16-kill-obsolete-red-heavy-proofs-immediately), stop a known-red pre-fix proof once its fix lands. Cancellation does not make a replacement eligible. | Owner | 2026-12-03 |
| <a id="R-HGD3"></a>`R-HGD3` | Historical: explicitly invoked release mode v1 holds ordinary trunk merges while stabilizing on the heavy gate until green (no alternate landing branch in v1); stabilization fixes continue landing normally. | Owner | 2026-12-03 |
| <a id="R-HGD4"></a>`R-HGD4` | Historical: release mode Stage 1 `--stop-after <item-id\|rank>` cutoff holds ordinary features past the cutoff while allowing up-to-cutoff features, ahead-of-cutoff ad-hoc requests, fixers, and defects through normally. | Owner | 2026-12-03 |
| <a id="R-HGD5"></a>`R-HGD5` | `[push]` supports `after-land` (this repo's target) and `after-post-gate` with no legacy `green` alias. | Owner | 2026-12-03 |

### Designer's decisions (owner may overturn)

| ID | Decision | Authority | Date |
| :--- | :--- | :--- | :--- |
| <a id="D-HGD1"></a>`D-HGD1` | Disable `startSupersedeWatcher` when `NoSupersedeOrdinary` is set (normal decoupled mode), restrict `commitSupersedesRedTip` to history rewrites and stabilization landings only, and gate `runDetachedHeavyLoop` / `startHeavy` post-run re-entry on `heavyCadenceDue` (rejected: keeping read-path overlap supersession with a debounce timer, which still scales cancellations with landing velocity). | Designer (owner may overturn) | 2026-12-06 |
| <a id="D-HGD2"></a>`D-HGD2` | In normal decoupled mode, route worker `OBSTACLE: trunk` claims naming only heavy post-merge checks to deduplicated `heavy-repair-*` filing + uncounted worker return, and auto-clear stale heavy-only `obstacle-trunk` holds in `releaseTrunkObstacleHolds` (rejected: ignoring heavy-check obstacles silently without filing `heavy-repair-*`, which would drop failure signals, or keeping `obstacle-trunk` holds until manual clear). | Designer (owner may overturn) | 2026-12-06 |
| <a id="D-HGD3"></a>`D-HGD3` | Historical: emit `ReasonReleaseMode` from `planner` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) for gated ordinary candidates held during Stage 2 stabilization so `why` and `tillr-view waiting` accurately report held work (rejected: silent landing-only skips without a planner hold reason, which hide parked work, or display-only heuristics in `why` / `tillr-view`, which drift from planner hold rules). | Designer (owner may overturn) | 2026-12-06 |
