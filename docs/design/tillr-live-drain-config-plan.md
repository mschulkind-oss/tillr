---
title: "Live Drain Capacity and Allocation Changes - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-24
planning-actions: none
depends-on:
  - tillr-live-drain-config.md
summary: "Five remaining-task implementation plan for live drain configuration: cap-setting CLI and cap enforcement (ld1), Observatory write controls (ld2), lane lifecycle visibility (ld3), seat-share counting from the last change (ld7), and final documentation/design graduation (ld5). All tasks have zero open-question waits."
vantage:
  status-chip: true
---

# Live Drain Capacity and Allocation Changes - implementation plan

**Design:** [`tillr-live-drain-config.md`](./tillr-live-drain-config.md)
**Tree surveyed at:** `ac8ca54c` (2026-12-24)

All five questions ([`OQ-LD1`](./tillr-live-drain-config.md#OQ-LD1) through
[`OQ-LD5`](./tillr-live-drain-config.md#OQ-LD5)) are settled in [Section 7 of the parent
design](./tillr-live-drain-config.md#7-decision-ledger). Every task below declares
`Waits on questions: none`, and the unbuilt ones are dispatchable in `After:` order. `ld6`, the
per-user lane-default hierarchy (`D-LD12`), is built.

## Ground truth on HEAD

The parent design records the landed implementation at this survey point:

- `tillr drain scale` already supports `--lanes`, `--express`, `--pause`, `--wait`, and the live
  ordinary/express runtime targets.
- `drain_runtime_config`, `drain.config-changed`, `seat_profile`, `backend_caps`, `seat_caps`,
  and `work_caps` are present as stored settings.
- `.tillr.toml` reloads between passes; startup lane provenance, `tillr drain profile`, and
  `tillr drain config` are present.
- `backend_caps` and `seat_caps` are enforced for positive values at three places: `capCheckOpen`
  in [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go), and
  `checkAtomicBackendSeatCaps` and `tryAcquireAdHocCapSlot` in
  [`live_scale.go`](../../tools/tillr-drain/drain/live_scale.go). They hold with `agent-limit`.
- Four parts of the cap design are not built, and Task `ld1` owns them. `readPositiveCapMap` in
  [`runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go) drops a
  zero, so zero means uncapped. `work_caps` is stored, validated and printed but never enforced.
  The `Policy` struct in [`policy.go`](../../tools/tillr-drain/internal/policy/policy.go) has no
  cap fields, so there is no baseline to restore. `runtimeconfig.Set` replaces a whole map, so a
  one-key change needs a merge inside its write transaction.
- The `lanes.lifecycle` column and its read-only reader (`Status` in
  [`lifecycle.go`](../../tools/tillr-drain/lanestate/lifecycle.go)) exist, and `tillr drain config`
  prints from that reader. No drain step marks a lane `draining` or `retired`; Task `ld3` owns that.
- `seat_share_epochs` exists as a table only: on 2026-12-24,
  `git grep seat_share_epochs HEAD -- 'tools/tillr-drain/*.go' ':!*_test.go'` found its DDL and no
  reader or writer. Task `ld7` owns the use of it.
- `tillr view lanes` and the Observatory lane strip already show a draining group. They infer it
  from a busy lane outside the configured set (`classifyLaneGroup` in
  [`lanes.go`](../../tools/tillr-view/lanes.go)), not from the lifecycle column.
- The per-user lane defaults of `D-LD12` are built (`44a08c76`, Task `ld6`): `drain.json` accepts
  `ordinary_lanes` (or its alias `lanes`) and `express_lanes`, `TILLR_DRAIN_EXPRESS_LANES` is
  read, and the loop and `tillr drain config` use both in the decided order.
- The other remaining gap is the Observatory scale/cap write controls (`ld2`). Task `ld5` owns
  final documentation and graduation after every gap lands.

## Shared constraints

1. Work under `tools/tillr*` runs the repository's pack synchronization in the same commit and
   keeps mirrored `yolo-packs/tillr/` content aligned.
2. `tillr-drain` changes preserve its architecture bounds and add domain helpers below the permitted
   `internal/<pkg>` layers rather than directly in the frozen `drain/` directory.
3. Read-only store consumers must tolerate stores whose migration has not yet added the new schema;
   guard `lanes.lifecycle` and related queries with schema introspection.
4. The Observatory keeps its SQLite handle read-only. Write controls invoke the existing drain CLI
   as subprocesses and must not write the store through the view server.
5. Do not restamp a design-doc blob SHA. Companion plans are mutable advice; when a relevant design
   change lands, the plan is updated in that same change.

## Tasks

### Task ld1: Add the live cap-setting CLI face

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tillr drain alloc` writes and clears per-checkout `backend_caps`, `seat_caps`, and
    `work_caps` overrides in `drain_runtime_config`, with the options, values and one-transaction
    merge of [`D-LD13`](./tillr-live-drain-config.md#D-LD13) and a `drain.config-changed` event for
    each changed map. It is listed in `faceList` in
    [`main.go`](../../tools/tillr-drain/main.go).
  - **c2:** The backend policy accepts the three baseline cap maps. One resolver overlays the stored
    overrides on them, and the planner preview, the atomic claim, the ad-hoc slot check, `alloc`
    and `tillr drain config` all use it. `alloc` and `config` print each key's effective cap and
    its source (`operator` or the policy file), print a removed cap as `none`, and show the
    baseline again after `reset`. An undeclared backend, seat or work key is refused.
  - **c3:** Zero holds new claims on its key at every one of those checks, for all three maps, and
    `work_caps` is enforced at each of them. Runs over a lowered cap keep running. Focused CLI,
    storage and planner tests cover set, replace, `none`, `reset`, zero, unknown-key refusal, two
    commands changing different keys of one map, and a cap lowered below its active runs. The
    tests that pin zero as uncapped change with the behavior:
    `TestReadCapsFromReaderZeroAndNullOmitted`, `TestExpressBonusAndBackendSeatCapsEnforcement`,
    `TestRunningAgentsBackendSeatCapsAndExpressBonus` and `TestWhySurfacesBindingCapReason`. Where
    one of them stores zero only to clear a cap, it stores `null` instead.
  - **c4:** A capped hold carries the reason `backend-capped`, `seat-capped` or `work-capped`
    instead of `agent-limit`, and names the cap, the active count and the runs holding it. Each
    reason has a row in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and is
    treated as a capacity wait wherever `agent-limit` is. Tests that expect `agent-limit` for a
    backend or seat cap hold change to the new reason; lane-count holds keep `agent-limit`.

### Task ld2: Add Observatory scale and cap write controls

- **After:** ld1
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The lane summary/control exposes ordinary target, express target, and optional pause
    when lowering, backed by subprocess invocation of `tillr drain scale`.
  - **c2:** The cap control exposes `backend_caps`, `seat_caps`, and `work_caps`, including clear and
    zero, backed by subprocess invocation of `tillr drain alloc`.
  - **c3:** The view server's store handle remains read-only; command output and refusal details are
    projected to the UI without directly mutating SQLite.
  - **c4:** Focused server and web tests cover successful writes, refusals, a missing writable CLI,
    and the unchanged read-only-open behavior.

### Task ld3: Project the lane lifecycle and draining state

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The drain writes the existing `lanes.lifecycle` column (`active`, `draining`, or
    `retired`), and retired rows remain for history rather than being deleted.
  - **c2:** The planner can mark excess idle work retiring immediately and busy work `draining`,
    while continuations remain eligible on their pinned worktree and fresh ordinary/express
    claims honor the configured targets.
  - **c3:** Scale-up cancels eligible draining state before creating new worktree capacity; scale-down
    reaches `retired` only after the seven parent-design preconditions clear.
  - **c4:** The views take each lane's draining state from the lifecycle column instead of inferring
    it from the configured set. They use schema introspection, render old stores as `active`, and
    show target/active/draining counts plus the reason each draining lane is retained.

### Task ld6: Per-user lane defaults and express environment parity

- **Status:** Built (`44a08c76`). No work remains; the criteria below record what landed.
- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** [`tools/tillr-drain/profile_rungs.go`](../../tools/tillr-drain/profile_rungs.go) extends
    `userDefault` with optional `ordinary_lanes` and `express_lanes` nonnegative integers (`0`
    allowed), keeps `DisallowUnknownFields`, accepts a lane-only `drain.json` by skipping the policy
    rung, and refuses an empty object or negative count with a source-naming error.
  - **c2:** [`tools/tillr-drain/loop_options.go`](../../tools/tillr-drain/loop_options.go),
    [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go),
    [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go),
    and the `tillr drain config` reader wire `TILLR_DRAIN_EXPRESS_LANES` and `drain.json` into both
    ordinary and express limits while preserving `ResolveExpressLimit`'s ratio-and-floor fallback.
  - **c3:** Resolution and reported provenance follow `D-LD12`: CLI > stored runtime target >
    `.tillr.toml` > environment > `drain.json` > built-in. Legacy `.tillr.toml` lane keys continue
    to outrank environment variables; no lane-only exception to `D-LD11` is introduced.
  - **c4:** Focused precedence, zero, negative, empty-user-default, startup-report, and read-surface
    tests pass. Documentation names `TILLR_DRAIN_EXPRESS_LANES` and the `drain.json` rung without
    weakening the machine-local target rule.

### Task ld7: Count seat shares from the last share change

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** When a seat's normalized share map changes, the drain records the point of the
    change in `seat_share_epochs`, and `ChooseSeatBackend` counts only that seat's dispatches from that point
    (`D-LD7`). An unchanged map keeps its point, and dispatch history is not deleted.
  - **c2:** Focused tests cover the first recorded map, a changed ratio on a store with a long
    dispatch history, an unchanged map across a restart, and two seats with separate points.

### Task ld5: Documentation and design graduation

- **After:** ld1, ld2, ld3, ld6, ld7
- **Seat:** docs
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The drain and view operating documentation describe `alloc`, the Observatory scale/cap
    controls, lifecycle reporting, and per-user lane defaults, and every documented drain face
    answers `--help` without a forbidden flag table.
  - **c2:** The parent design and this plan accurately distinguish the built tree from remaining
    work, record only landed implementation evidence, and remove no-owner-needed open questions.
  - **c3:** After all implementation tasks land, the parent and plan move to `stage: BUILT`
    (`status: implemented`) in one documentation change. No blob-stamp hash is introduced or
    refreshed.
  - **c4:** The focused document, architecture, formatting, and pack-sync checks pass on the final
    candidate.
