---
title: "Surface examining tillr-gate lane occupancy in tillr-view running, statusline, and tillr-status footer"
status: accepted
stage: DECIDED
stage-since: 2026-12-20
updated: 2026-12-25
tags:
  - tillr
  - tillr-view
  - statusline
  - footer
  - lanes
  - design
summary: "Read lanes.retention_state in tillr-view so active examining lanes (both canonical retention_state='examining' and no-expiry examination leases on terminal runs) are projected alongside live worker lanes in running --json, statusline --json, and the tillr-status.ts Pi footer with open-gate age."
depends-on:
  - tillr-utility-contracts/tillr-view.md
vantage:
  status-chip: true
---

# Surface examining `tillr-gate` lane occupancy in `tillr-view running`, `statusline`, and `tillr-status` footer

**Status:** 2026-12-20. Decided; not built. [`D-EGO1`](#D-EGO1) through [`D-EGO5`](#D-EGO5) in the [Decision Ledger](#6-decision-ledger) are the designer's decisions, made in answer to a filed request, and the owner may overturn any of them. No owner ruling is quoted here.

> **In short.** When lanes are occupied by active examining `tillr-gate` runs after their worker exited, `tillr-view` currently reports only live LLM worker runs in `running --json` (`Active`) and `statusline --json` (`running_lanes` and `lanes`), hiding occupied or wedged gating lanes as idle. `tillr-view` will read `lanes.retention_state`, classify active examining lanes across both physical lane representations, surface them in `running --json` (`lanes.examining`, `lanes.occupied`, and `examining[]`) and `statusline --json` (`examining_lanes`, `occupied_lanes`, `max_examining_age_ms`, `lanes[]`, and occupied/gating summary text), and render gating occupancy plus long-running gate age (`>= 5m`) in `yolo-packs/tillr/files/extensions/tillr-status.ts`.

**Why it matters.** A saturated or hung drain with 1 live LLM worker and 3 additional lanes actively running or wedged in `tillr-gate` currently displays as `1/5 lanes` in the footer and omits the 3 examining runs from `running --json` (`Active`), making a nearly full or wedged drain look mostly idle.

**Needs your ruling:** None. All choices here - SQL projection compatibility, additive JSON fields on `view.running` and `statusline`, clock precedence, and footer formatting - are standard engineering decisions within the filed request and standing repository rules.

---

## 1. Diagnosis on `HEAD`

Checked on `a9baa665beb7` on 2026-12-20:

1. **Two physical storage representations exist for examining lanes.**
   - In [`tools/tillr-run/run/machines.go`](../../tools/tillr-run/run/machines.go), `TransitionLane` (backed by `DeclaredLaneMachine` in [`tools/tillr-run/run/lane-store.sm`](../../tools/tillr-run/run/lane-store.sm)) writes canonical examining rows as `retention_state = 'examining'`, legacy `state = 'idle'`, `run_id = <candidate run_id>`, and `leased_until = NULL`.
   - In [`tools/tillr-drain/internal/lanelease/tx_handlers.go`](../../tools/tillr-drain/internal/lanelease/tx_handlers.go), `AcquireExaminationLease` (reached through `lanelease.Step` with `lanelease.EventClaimExamination` in the `(*Loop).claimCandidateRelease` method in [`tools/tillr-drain/drain/held_lane.go`](../../tools/tillr-drain/drain/held_lane.go)) calls `run.LeaseLane` with `leasedUntil = nil`, writing `state = 'leased'`, `retention_state = 'leased'`, `run_id = <candidate run_id>`, and `leased_until = NULL` on a finished candidate run.
   - [`tools/tillr-drain/internal/lanelease/classify.go`](../../tools/tillr-drain/internal/lanelease/classify.go) (`StateFromLaneRow`) already maps both representations onto `StateExamining`.
   - The `lanes` table ([`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go)) has columns `lane_id`, `state`, `retention_state`, `lease_epoch`, `run_id`, and `leased_until`; it carries no `updated_at` or examination-start timestamp column.
2. **`tillr-view` ignores `retention_state` and omits examining lanes from `running --json`.**
   - `readLanesWith` and `storeLane` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) select only `lane_id, state, COALESCE(run_id, ''), leased_until`, so canonical `retention_state = 'examining'` rows (whose legacy `state` is `'idle'`) fall directly into `Lanes.Idle`.
   - `liveRuns` in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) walks each leased lane's `ActiveNodes` (or its `RunID` when `ActiveNodes` is empty). For a run that already has a `runs` row, it rewrites that row to the live state only when the lane has `ActiveNodes` (a read-only group member) or carries a `run.resume` newer than the row (`lane.ResumedSeq > known[i].EventSeq`); otherwise the row keeps its terminal state. `buildRunningPayload` in [`tools/tillr-view/running.go`](../../tools/tillr-view/running.go) only adds runs with `isLiveRunState(run.State)` to `Active`. So a single-run no-expiry examination lease (no `ActiveNodes`, no newer resume) on a finished run stays terminal and is absent from `Active`, and `runningPayload` has no examining block or count.
3. **`tillr-status.ts` reads `tillr-view statusline --json`, not `tillr-view running --json`.**
   - `fetchStatusline` in [`yolo-packs/tillr/files/extensions/tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts) shells out exclusively to `tillr-view statusline --store <storePath> --json`.
   - `readStatusline` in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go) builds a `runningPayload` via `buildRunningPayload` and `reconcileRunningOrphans`, then sets `out.RunningLanes = len(running.Active)` and populates `out.Lanes` only from `running.Active`. `formatStatuslineText` renders `tillr %d/%d lanes` from `RunningLanes` alone, and treats `!loopActive && p.RunningLanes == 0` as stopped even if a detached gate still holds a lane.
4. **Gate start clocks live in `pipeline.jsonl`, with store event and run-finish fallbacks.**
   - Before spawning a detached `tillr-gate` supervisor, [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) calls `pipelineStart(root, candidate.RunID, "gate")`, appending an open `{"step":"gate","started_at_ms":...,"finished_at_ms":null}` observation to `<loopDir>/<runID>/pipeline.jsonl`.
   - [`tools/tillr-view/lane_pipeline.go`](../../tools/tillr-view/lane_pipeline.go) (`readLanePipelineFile`) and `openPipelineStep` in [`tools/tillr-view/running.go`](../../tools/tillr-view/running.go) already read `<loopDir>/<runID>/pipeline.jsonl`.
   - Before `pipeline.jsonl` is written (or in store-only snapshots), `drain.examination-claimed` events, non-`null` `drain.examination.owner` assignment events on `(object_type = 'run', object_id = <run_id>)`, and `runs.finished_at` provide bounded store timestamps. (`drain.examination.owner` is also written through `appendEffect` - which reaches `runhistory.AppendEffect` and its `json.Marshal` - with a typed `(*LoopOwner)(nil)` value, stored as JSON `null`, on owner removal, such as in `clearCandidateRelease` in [`tools/tillr-drain/drain/held_lane.go`](../../tools/tillr-drain/drain/held_lane.go), so `null` payloads are clears rather than start timestamps.)

---

## 2. Detecting examining-gate lanes and gate age (`D-EGO1`)

1. **Read `lanes.retention_state` with read-only schema compatibility.**
   - Add `RetentionState string` to `storeLane` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go).
   - Update `readLanesWith` to query `SELECT lane_id, state, COALESCE(retention_state, ''), COALESCE(run_id, ''), leased_until FROM lanes ORDER BY lane_id`. If `isMissingColumn(err)` reports a missing `retention_state` column on an older read-only store, retry with the existing four-column query leaving `RetentionState` empty (matching `queryRuns`).
   - Update `activeAllocationRunIDs` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) to include `l.RunID` when `l.RetentionState == "examining"` so an examining lane without a `runs` row still loads its `run.allocate` metadata. `readRunningRuns` in [`tools/tillr-view/running_store.go`](../../tools/tillr-view/running_store.go) already fetches missing `runs` rows for every non-empty `lane.RunID` regardless of `lane.State`.
2. **Classify active examining lanes unambiguously.**
   Define `laneRetentionExamining = "examining"` in `tools/tillr-view`. After live worker projection (`out.Active`) and dead/orphan reconciliation, a lane row is an **active examining lane** when all of the following hold:
   - `lane.LaneID` is not already in `activeLanes` (not carrying a live worker run, resumed worker, or active `read_only_runs` group in `out.Active`);
   - `lane.RunID != ""`;
   - `lane.RunID` is not dead or orphaned (`!seenOrphaned[lane.RunID] && !dead[lane.RunID]`, where `dead` comes from `presence.DeadRuns` in [`tools/tillr-drain/presence/presence.go`](../../tools/tillr-drain/presence/presence.go)); and
   - either:
     - **Canonical examining row:** `lane.RetentionState == laneRetentionExamining` (legacy `state = 'idle'`), or
     - **No-expiry examination lease:** `lane.State == laneStateLeased`, `lane.LeasedUntilMS == nil`, `len(lane.ActiveNodes) == 0`, and `runsByID[lane.RunID]` exists with `!isLiveRunState(run.State)` and `lane.ResumedSeq <= run.EventSeq`.
   - **Exclusions:** `retaining-candidate` and `preserved` lanes (`retention_state` in `{"retaining-candidate", "preserved"}`), `free` / unowned lanes (`run_id == ""`), dead/orphaned lanes (moved to `Orphaned` and `Lanes.Idle`), and live no-expiry workers or `read_only_runs` groups (kept in `Active`) are never classified as examining.
   - In `reconcileRunningOrphans` ([`tools/tillr-view/running.go`](../../tools/tillr-view/running.go)), drop an examining lane into `Orphaned` / `Lanes.Idle` only when `seenOrphaned[lane.RunID] || dead[lane.RunID]` holds (never solely because `liveRunProcessesOf` finds no LLM worker PID while a detached `tillr-gate` supervisor or examination owns the lane).
3. **Resolve gate step and start clock with deterministic precedence.**
   Extend `openPipelineStep` in [`tools/tillr-view/running.go`](../../tools/tillr-view/running.go) with a helper `openPipelineObservation(loopDir, runID string) (step string, startedAtMS int64, ok bool)` that inspects `<loopDir>/<runID>/pipeline.jsonl` via `readLanePipelineFile` and returns the newest step whose `FinishedAtMS == nil`. For each active examining lane, resolve `Step`, `StartedAtMS`, and `ElapsedMS` in this order:
   1. **Open pipeline step (preferred):** when `openPipelineObservation` finds an open step (for example `"gate"` or `"land"`), set `Step = step` and `StartedAtMS = startedAtMS` (if `startedAtMS > 0`).
   2. **Examination claim or owner-assignment event:** when no open pipeline step supplies a start clock, query the newest `ts` in `events` for `object_type = 'run' AND object_id = <run_id>` matching `kind = 'drain.examination-claimed' OR (kind = 'drain.examination.owner' AND json_valid(payload) AND json_type(payload) = 'object')` ordered by `seq DESC LIMIT 1` (one bounded lookup per examining run inside the read transaction; ignore missing `events` table). Filtering `drain.examination.owner` to JSON object payloads excludes `(*LoopOwner)(nil)` owner-removal events, which are stored as literal `null`.
   3. **Worker finish timestamp:** if neither (1) nor (2) supplies a positive timestamp, use `run.FinishedAtMS` when `> 0`.
   4. **Unknown clock:** if all three are absent (`StartedAtMS == 0`), leave `ElapsedMS` as `nil` (never fabricate `0`). When `StartedAtMS > 0`, set `ElapsedMS = max(0, now.UnixMilli() - StartedAtMS)`.

**Rejected:** Mixing examining lanes into `Active` (`runningRun`) - finished worker runs in `tillr-gate` have no live worker PID or active worker stream log, so placing them in `Active` would misreport `worker_unspawned` / `worker_live: false` and conflate worker run age with gate age. Also rejected: modifying `lanes` DDL to add a new timestamp column - `pipeline.jsonl` already records the exact `gate` start clock written by `pipelineStart`, and the store already records `drain.examination-claimed` and `runs.finished_at`.

---

## 3. `tillr-view running --json` and text contract (`D-EGO2`)

1. **Additive `runningLanes` fields (`tools/tillr-view/running.go`).**
   Extend `runningLanes`:
   - `Leased int` (`json:"leased"`): non-orphaned leased lane rows (`lane.State == laneStateLeased`) that are not classified as active examining lanes. Keeping the existing lane-row rule from `buildRunningPayload` and `reconcileRunningOrphans` (minus examining lanes moved to `Examining`) preserves `lanes.leased` for every non-examining lease, including a leased lane whose `runs` row and `run.allocate` metadata are absent and which `liveRuns` in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) leaves unprojected in `Active`.
   - `Examining int` (`json:"examining"`): active examining lanes (equal to `len(out.Examining)` after reconciliation).
   - `Occupied int` (`json:"occupied"`): `Leased + Examining`.
   - `Total int` (`json:"total"`): total lanes in `domain.lanes` (unchanged).
   - `Configured *int` (`json:"configured,omitempty"`): configured lane limit (unchanged).
   - `Idle []string` (`json:"idle"`): lane IDs counted in neither `Leased` nor `Examining` (so active examining lanes are never listed in `idle`).
   - **Partition invariant:** `Lanes.Leased + Lanes.Examining + len(Lanes.Idle) == Lanes.Total`, and `Lanes.Occupied == Lanes.Leased + Lanes.Examining`. Because `Leased` retains the existing non-orphaned `lane.State == laneStateLeased` lane-row count minus active examining lanes, whenever `Lanes.Examining == 0` the values of `leased`, `total`, `configured`, and `idle` match prior output identically (including for an unprojected leased lane with no `runs` row or `run.allocate` event).
2. **Additive `Examining []examiningLane` block on `runningPayload`.**
   Add `Examining []examiningLane` (`json:"examining"`, initialized to `[]examiningLane{}`, never `null`) to `runningPayload`, with fields:
   - `lane_id` (`string`), `run_id` (`string`), `item_id` (`string`), `short_id` (`string`) - short IDs stay unique across `Active`, `Examining`, and `Orphaned` together. `assignShortIDs` today takes only `[]runningRun` groups, so the build extends it (or adds a sibling pass sharing its ID set) to cover `examiningLane` entries;
   - `express` (`bool`), `place` (`int`, `omitempty`), `title` (`string`), `seat` (`string`, `omitempty`), `workflow` (`string`, `omitempty`), `node` (`string`, `omitempty`);
   - `step` (`string`, `omitempty`) - open pipeline step (e.g. `"gate"`), omitted when no pipeline step is open;
   - `started_at_ms` (`int64`, `omitempty`) and `elapsed_ms` (`*int64`) - resolved per [`D-EGO1`](#D-EGO1).
3. **Text output (`renderRunning`) and watch mode (`watchRunningJSON`).**
   - In `renderRunning`: when `p.Lanes.Examining == 0`, keep the existing `lanes leased: %d/%d · %s` header verbatim. When `p.Lanes.Examining > 0`, print `lanes occupied: %d/%d (%d leased, %d examining) · %s` using `p.Lanes.Occupied` against `laneTotal`. When `len(p.Examining) > 0`, print an `EXAMINING (%d)` table (`LANE\tITEM\t#\tTITLE\tSEAT\tSTEP\tELAPSED`) between `LIVE RUNS` and `ORPHANED`.
   - In `watchRunningJSON`: treat `len(lastPayload.Examining) > 0` alongside `len(lastPayload.Active) > 0` for `activeDue` heartbeats, and include `Examining` and `Lanes.Examining` in the watch fingerprint so examining-lane transitions emit NDJSON updates promptly.

---

## 4. `tillr-view statusline --json` and footer rendering (`D-EGO3`, `D-EGO4`)

### 4.1 `tillr-view statusline --json` (`D-EGO3`)

In [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go):

1. **Additive `statuslinePayload` fields:**
   - **Partly replaced on 2026-12-25 by [`D-SLH7`](./statusline-queue-hold-reasons.md#D-SLH7) (designer):** the definitions of `running_lanes` and `examining_lanes` in the next two bullets are not to be built. `running_lanes` is the number of ordinary leased lanes, `running.Lanes.Ordinary.Leased`, as the tree already has it, so runs that share one lane count once. `examining_lanes` is `running.Lanes.Examining + running.Lanes.Examinations`, because the tree counts examination leases with no expiry only in `Examinations`. `occupied_lanes` and `max_examining_age_ms` stand.
   - Keep `RunningLanes int` (`json:"running_lanes"`) equal to `len(running.Active)` (projected live worker runs - preserving existing `statuslinePayload.RunningLanes` semantics where a shared `read_only_runs` group lane projects one `Active` run per live member and a leased lane without `runs` or `run.allocate` metadata adds no `Active` run).
   - Add `ExaminingLanes int` (`json:"examining_lanes"`) equal to `running.Lanes.Examining` (`len(running.Examining)`, active examining lane rows).
   - Add `OccupiedLanes int` (`json:"occupied_lanes"`) equal to `running.Lanes.Occupied` (`running.Lanes.Leased + running.Lanes.Examining`, the lane-row occupancy count from [`D-EGO2`](#D-EGO2)). Do **not** compute `OccupiedLanes` as `RunningLanes + ExaminingLanes`: `running.Lanes.Occupied` counts distinct occupied lane rows, so two live `ActiveNodes` members sharing one `read_only_runs` lane count as one occupied lane (not two) and a non-orphaned unprojected leased lane counts identically across `running --json` and `statusline --json`.
   - Add `MaxExaminingAgeMS *int64` (`json:"max_examining_age_ms,omitempty"`), set to the maximum non-nil `ElapsedMS` across all `running.Examining` entries (after enriching examining lanes from `<loopDir>/<runID>/pipeline.jsonl` outside the read transaction, regardless of `maxLanes` so text-only mode with `laneLimit == 0` still formats long-running gate age).
2. **Queue accounting (`countStatuslineQueue`):**
   - Include item IDs from both `running.Active` and `running.Examining` in `activeItems` so an in-queue item actively running `tillr-gate` is not double-counted as `queued`.
3. **Bounded `statuslinePayload.Lanes` (`[]statuslineLane`):**
   - Project live worker rows from `running.Active` followed by examining rows from `running.Examining`, capped together at `maxLanes`.
   - **Extended on 2026-12-25 by [`D-SLH7`](./statusline-queue-hold-reasons.md#D-SLH7) (designer):** the examining rows cover both kinds of examination, including leases with no expiry, so they match `examining_lanes`.
   - For each examining lane row: set `Lane`, `ItemID`, `Title`, `Seat`, `Step` (from `ex.Step`), `State` (`"gating"` when `ex.Step == "gate"`, otherwise `"examining"`), `ElapsedMS` (`ex.ElapsedMS`), and `Elapsed` (`formatCompactAge(...)` when `ex.ElapsedMS != nil`). Leave worker-log fields (`LogPath`, `Turns`, `CostUSD`, `Spent`, `LastActivityMS`, `Activity`, `Tool`, `ToolTarget`) empty/nil so footers do not read stale worker logs for gating lanes.
4. **Summary line (`formatStatuslineText` and `styleStatuslineText`):**
   - **Partly replaced on 2026-12-25 by [`D-SLH7`](./statusline-queue-hold-reasons.md#D-SLH7) (designer):** the ordinary count does not include examining lanes, and `<N> gating` is its own segment, as the tree already renders it. The `tillr <occupied>/<target> lanes (<N> gating)` form below is not to be built. `D-SLH7` also puts `pool: "exam"` on the examining rows in item 3.
   - Guard the stopped/paused branch with `!loopActive && p.RunningLanes == 0 && p.ExaminingLanes == 0` so an active detached gate is not hidden as `tillr stopped`.
   - When `p.ExaminingLanes == 0`, keep `tillr %d/%d lanes` (or `tillr %d lanes`) using `p.RunningLanes` verbatim.
   - When `p.ExaminingLanes > 0`, format `tillr %d/%d lanes (%d gating)` using `p.OccupiedLanes` (`running.Lanes.Occupied`, the occupied lane-row count) as the numerator (or `tillr %d lanes (%d gating)` when `p.TargetLanes == 0`).
   - Define `statuslineLongGateThreshold = 5 * time.Minute` (a designer-chosen fixed threshold; the owner may change it). When `p.ExaminingLanes > 0 && p.MaxExaminingAgeMS != nil && *p.MaxExaminingAgeMS >= int64(statuslineLongGateThreshold/time.Millisecond)`, append a segment `gate age %s` (`formatCompactAge(...)`) and paint `strings.HasPrefix(seg, "gate age ")` with `ansiYellow` in `styleStatuslineText`.

### 4.2 Pi footer extension `tillr-status.ts` (`D-EGO4`)

In [`yolo-packs/tillr/files/extensions/tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts), keeping the exported `fetchStatusline` and `formatStatuslineWidget` signatures (and the `tillr-view statusline --json` subprocess seam) intact for both Pi and external `agy-tillr-status.mjs` consumers:

1. **Additive types and parsing (`TillrStatuslinePayload`, `parseStatuslineOutput`):**
   - Export `LONG_GATE_AFTER_MS = 300_000` (5 minutes, beside `QUIET_AFTER_MS` and `STALLED_AFTER_MS`).
   - Add optional `examining_lanes?: number`, `occupied_lanes?: number`, and `max_examining_age_ms?: number` to `TillrStatuslinePayload` and parse them when present in `parseStatuslineOutput` (degrading cleanly when an older `tillr-view` binary omits them).
2. **Summary line styling and live gate-age rendering (`styleSegment`, `formatStatuslineWidget`):**
   - In `styleSegment`, style `trimmed.startsWith("gate age ")` in `"warning"`.
   - Treat occupied activity as `payload.running_lanes > 0 || (payload.examining_lanes ?? 0) > 0 || (payload.occupied_lanes ?? 0) > 0` when deciding whether to append `gp` / `gate` throughput segments.
   - Compute `oldestGateMs` from `payload.max_examining_age_ms` (falling back to the maximum `elapsed_ms` among `gating`/`examining` rows in `payload.lanes`), adding `sinceReceivedMs` when `live` (`TillrLiveClock`) is provided.
   - If `(payload.examining_lanes ?? 0) > 0` and `payload.text` does not already mention `gating`, append `fg("warning", \`${payload.examining_lanes} gating\`)`.
   - When `oldestGateMs >= LONG_GATE_AFTER_MS`: if `payload.text` already carries a `"gate age "` segment, refresh its formatted age from `oldestGateMs` (so the live clock ticks smoothly without duplicating the segment); otherwise append `fg("warning", \`gate age ${formatCompactElapsed(oldestGateMs)}\`)`.
3. **Lane row rendering (`formatLaneState`, `formatLaneRow`):**
   - In `formatLaneState`, style `"examining"` in `"warning"` alongside `"gating"`.
   - In `formatLaneRow`, for `"gating"` / `"examining"` lanes whose elapsed time (`elapsedMs + sinceReceivedMs`) is `>= LONG_GATE_AFTER_MS`, paint the elapsed age in `"warning"` (instead of `"dim"`) so long-running or wedged gates stand out immediately in the lane list.

---

## 5. Verification scope and pack-sync (`D-EGO5`)

The build commit verifies all new and changed behavior across both layers:

1. **Go unit tests in `tools/tillr-view`:**
   - `running --json` and `renderRunning`:
     - canonical `retention_state = 'examining'` (`state = 'idle'`) lane with open `pipeline.jsonl` `"gate"` step reports `lanes.examining == 1`, `lanes.occupied == lanes.leased + 1`, excludes the lane from `lanes.idle`, and populates `examining[]` with `step: "gate"` and exact `elapsed_ms`;
     - current drain no-expiry examination lease (`state = 'leased'`, `leased_until IS NULL`, terminal `runs` row) is classified as examining (not `active` and not `idle`), while a live no-expiry worker run stays in `active`;
     - `retaining-candidate`, `preserved`, and dead/orphaned lanes are excluded from `examining`, while a non-orphaned leased lane lacking both a `runs` row and `run.allocate` metadata remains counted in `lanes.leased` (and `lanes.occupied`) with `len(active) == 0` and `lanes.examining == 0`;
     - clock fallback order: open `pipeline.jsonl` step -> `drain.examination-claimed` or non-`null` object `drain.examination.owner` event `ts` (verifying that a newer `drain.examination.owner` event with literal `null` payload from owner removal is ignored and never adopted as a start clock) -> `runs.finished_at` -> `nil` `elapsed_ms`;
     - read-only compatibility on a pre-migration `lanes` table lacking `retention_state`.
   - `statusline --json` and `formatStatuslineText`:
     - **Partly replaced on 2026-12-25 by [`D-SLH7`](./statusline-queue-hold-reasons.md#D-SLH7) (designer):** the expected values below change where they use the replaced definitions or text. The first case expects `tillr 1/5 lanes` and a separate `3 gating` segment; its JSON counts stand. Parity case (a) expects `running_lanes: 1`, `examining_lanes: 1`, `occupied_lanes: 2`, with `tillr 1/5 lanes` and `1 gating`. Parity case (b) expects `running_lanes: 1`, `examining_lanes: 1`, `occupied_lanes: 2`, because a leased lane with no run record is an ordinary lane;
     - `1` live worker + `3` examining-gate lanes out of `5` target lanes emits `running_lanes: 1`, `examining_lanes: 3`, `occupied_lanes: 4`, `max_examining_age_ms`, `text` containing `tillr 4/5 lanes (3 gating)` (and `gate age ...` once `>= 5m`), excludes gating items from `queued`, and includes `gating`/`examining` rows in `lanes[]` without worker-log activity fields;
     - `0` live workers + `1` examining-gate lane with `!loopActive` does not collapse to `tillr stopped`;
     - lane-row occupancy parity with `running --json`: (a) one leased `read_only_runs` group lane with `2` live `ActiveNodes` members plus `1` examining lane emits `running_lanes: 2`, `examining_lanes: 1`, `occupied_lanes: 2` (and `tillr 2/5 lanes (1 gating)`), not `3`; (b) one non-orphaned leased lane lacking both `runs` and `run.allocate` metadata plus `1` examining lane emits `running_lanes: 0`, `examining_lanes: 1`, `occupied_lanes: 2` (matching `running.Lanes.Occupied == 2`).
2. **JavaScript unit tests in [`tests/tillr-status.test.mjs`](../../tests/tillr-status.test.mjs):**
   - `parseStatuslineOutput` parses `examining_lanes`, `occupied_lanes`, and `max_examining_age_ms` and stays backward-compatible when omitted;
   - `formatStatuslineWidget` renders occupied/gating summary text, highlights `"gating"` / `"examining"` lane rows, surfaces and live-ticks `gate age` once `>= LONG_GATE_AFTER_MS` without duplicating an existing `gate age` segment from `payload.text`, and highlights long-running gate row elapsed age in `"warning"`.
3. **Pack mirror sync:**
   - Run `just pack-sync` for mirrored `tools/tillr-view` Go files under `yolo-packs/tillr/files/local/share/tillr/tillr-view/` (`yolo-packs/tillr/files/extensions/tillr-status.ts` is itself the canonical extension file).

---

## 6. Decision Ledger

All `D-EGO*` rows below are the designer's decisions made in answer to a filed request, not owner rulings; the owner may overturn any of them.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-EGO1"></a>`D-EGO1` | **Designer decision (from a filed request); owner may overturn.** Read `lanes.retention_state` in `readLanesWith` (with missing-column fallback for older stores) and classify active examining lanes across both canonical `retention_state = 'examining'` and no-expiry examination leases on terminal `runs` rows (excluding `Active` live workers, `retaining-candidate`, `preserved`, and dead/orphaned runs). Resolve examining start clock in order: open `<loopDir>/<runID>/pipeline.jsonl` step -> `drain.examination-claimed` or non-`null` JSON-object `drain.examination.owner` event `ts` (excluding `null` owner-clear payloads) -> `runs.finished_at` -> `nil` `elapsed_ms`. **Rejected:** mixing examining lanes into `Active` (`runningRun`); adding a `lanes` DDL timestamp column; matching `drain.examination.owner` by kind alone without filtering out `null` owner clears. | 2026-12-20, designer, from a filed request | [Section 2](#2-detecting-examining-gate-lanes-and-gate-age-d-ego1) | - |
| <a id="D-EGO2"></a>`D-EGO2` | **Designer decision (from a filed request); owner may overturn.** Extend `view.running` (`runningPayload`) additively with `lanes.examining`, `lanes.occupied` (`leased + examining`), and `examining[]` (`examiningLane` with `step`, `started_at_ms`, and `elapsed_ms`), keeping `lanes.leased` as the non-orphaned `lane.State == laneStateLeased` lane-row count minus active examining lanes (preserving unprojected leased lanes without `runs`/`run.allocate` metadata), keeping examining lanes out of `lanes.idle`, adding `EXAMINING` rendering in `renderRunning`, and keeping `watchRunningJSON` heartbeats/fingerprints aware of `Examining`. | 2026-12-20, designer, from a filed request | [Section 3](#3-tillr-view-running---json-and-text-contract-d-ego2) | - |
| <a id="D-EGO3"></a>`D-EGO3` | **The summary text clause is replaced by [`D-SLH7`](./statusline-queue-hold-reasons.md#D-SLH7) on 2026-12-25 (designer): ordinary and examining lanes are counted in separate segments. `D-SLH7` also replaces two field definitions: `running_lanes` is `running.Lanes.Ordinary.Leased`, not `len(running.Active)`, and `examining_lanes` is `running.Lanes.Examining + running.Lanes.Examinations`, not `running.Lanes.Examining` alone. The examining rows cover both kinds of examination. The rest stands.** **Designer decision (from a filed request); owner may overturn.** Extend `tillr-view statusline --json` (`statuslinePayload`) additively with `examining_lanes` (`running.Lanes.Examining`), `occupied_lanes` (`running.Lanes.Occupied`, the lane-row count from `D-EGO2`, not `running_lanes + examining_lanes`), `max_examining_age_ms` (computed over all `running.Examining` even when `maxLanes == 0`), examining/gating rows in `lanes[]` (`state: "gating"` when `step == "gate"`, else `"examining"`), queue exclusion for examining items, `tillr <occupied>/<target> lanes (<N> gating)` summary text using `occupied_lanes`, and a `gate age <age>` warning segment once `>= 5m`. **Rejected:** deriving `occupied_lanes` as `len(running.Active) + len(running.Examining)` (double-counts shared `read_only_runs` group lanes and drops unprojected leased lanes). | 2026-12-20, designer, from a filed request | [Section 4.1](#41-tillr-view-statusline---json-d-ego3) | - |
| <a id="D-EGO4"></a>`D-EGO4` | **Designer decision (from a filed request); owner may overturn.** Update `yolo-packs/tillr/files/extensions/tillr-status.ts` (preserving `fetchStatusline` and `formatStatuslineWidget` exports and the `tillr-view statusline --json` seam) to parse `examining_lanes` / `occupied_lanes` / `max_examining_age_ms`, style `examining` and `gate age` in `"warning"`, live-tick `gate age` once `>= LONG_GATE_AFTER_MS` (`300_000` ms) without duplicating `payload.text`, and highlight long-running gating row elapsed time in `"warning"`. | 2026-12-20, designer, from a filed request | [Section 4.2](#42-pi-footer-extension-tillr-statusts-d-ego4) | - |
| <a id="D-EGO5"></a>`D-EGO5` | **Designer decision (from a filed request); owner may overturn.** Verify the build in the same commit with Go unit tests in `tools/tillr-view`, JS unit tests in `tests/tillr-status.test.mjs`, and `just pack-sync` for mirrored `tools/tillr-view` files. | 2026-12-20, designer, from a filed request | [Section 5](#5-verification-scope-and-pack-sync-d-ego5) | - |
