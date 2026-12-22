---
title: "Live Drain Capacity and Allocation Changes - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-live-drain-config.md
summary: "Five remaining-task implementation plan for live drain configuration: cap-setting CLI (ld1), Observatory write controls (ld2), lane lifecycle visibility (ld3), per-user lane defaults and express environment parity (ld6), and final documentation/design graduation (ld5). All tasks have zero open-question waits."
vantage:
  status-chip: true
---

# Live Drain Capacity and Allocation Changes - implementation plan

**Design:** [`tillr-live-drain-config.md`](./tillr-live-drain-config.md)
**Tree surveyed at:** `ec68fc253238` (2026-12-22)

All five questions ([`OQ-LD1`](./tillr-live-drain-config.md#OQ-LD1) through
[`OQ-LD5`](./tillr-live-drain-config.md#OQ-LD5)) are settled in [Section 7 of the parent
design](./tillr-live-drain-config.md#7-decision-ledger). Every task below declares
`Waits on questions: none` and is dispatchable in `After:` order. `ld6` delivers the newly settled
per-user lane-default hierarchy (`D-LD12`).

## Ground truth on HEAD

The parent design records the landed implementation at this survey point:

- `tillr drain scale` already supports `--lanes`, `--express`, `--pause`, `--wait`, and the live
  ordinary/express runtime targets.
- `drain_runtime_config`, `drain.config-changed`, `seat_profile`, `backend_caps`, `seat_caps`,
  `work_caps`, and `seat_share_epochs` are present.
- `.tillr.toml` reloads between passes; startup lane provenance, `tillr drain profile`, and
  `tillr drain config` are present.
- The remaining operator/build gaps named by the parent are the cap-setting CLI face, Observatory
  scale/cap write controls, the `lanes.lifecycle` projection, and the `D-LD12` per-user lane
  defaults. Task `ld5` owns final documentation and graduation after those gaps land.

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
    `work_caps` overrides in `drain_runtime_config` through the same transactional event path as
    `tillr drain scale`; zero is valid and means pause new claims for that key.
  - **c2:** The face reports the effective cap and its source, including restoration of the policy
    baseline on clear, and refuses unknown backend/seat/work keys rather than silently recording
    an unused override.
  - **c3:** Focused CLI, storage, and planner tests cover set, replace, clear, zero, unknown-key
    refusal, and graceful behavior when active runs exceed a newly lowered cap.
  - **c4:** The read and wait surfaces distinguish `backend-capped`, `seat-capped`, and
    `work-capped` and name the cap, active count, and holder work.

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
  - **c1:** The lane schema gains lifecycle `active`, `draining`, or `retired`; existing stores are
    migrated additively, and retired rows remain for history rather than being deleted.
  - **c2:** The planner can mark excess idle work retiring immediately and busy work `draining`,
    while continuations remain eligible on their pinned worktree and fresh ordinary/express
    claims honor the configured targets.
  - **c3:** Scale-up cancels eligible draining state before creating new worktree capacity; scale-down
    reaches `retired` only after the seven parent-design preconditions clear.
  - **c4:** Read-only view consumers use schema introspection, render old stores as `active`, and show
    target/active/draining counts plus the reason each draining lane is retained.

### Task ld6: Per-user lane defaults and express environment parity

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

### Task ld5: Documentation and design graduation

- **After:** ld1, ld2, ld3, ld6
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
