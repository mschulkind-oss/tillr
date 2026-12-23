---
title: "Preserve nested obstacle evidence into durable run artifacts before scratch reclamation"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - drain
  - obstacles
  - scratch
  - gc
  - design
summary: "Captures bounded nested worker evidence from an exited obstacle run's scratch directory into durable RunDir/artifacts/obstacle-evidence/ during obstacle settlement (prioritizing paths cited in the obstacle text, excluding harness/drain internals, and recording explicit omission reasons in manifest.json), stages that captured evidence into each follow-up run's own scratch directory with a brief section so workers never read .tillr/ directly, bounds per-run and per-item retention alongside existing gcLoopRuns cleanup, and leaves preservedScratchFiles and live/paused/interrupted/active-attempt protections unchanged."
depends-on:
  - ./worktree-budget-largest-eviction.md
  - ./tiered-scratch-placement-and-worktree-gc.md
  - ./tillr-vocabulary.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Preserve nested obstacle evidence into durable run artifacts before scratch reclamation

**Status:** 2026-12-23. Decided; implementation pending under the filed consumer request (`TILLR-475`). Verified against `2c2514a864492d52e7e56eb5c66f1cbf6171092b`. Decisions [`D-OEP1`](#D-OEP1) through [`D-OEP4`](#D-OEP4) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from the filed consumer request, standing owner rulings, and code inspection), not owner rulings; the owner may overturn any of them.

> **In short.** `obstacle()` itself does not delete a run's scratch directory. Data loss occurs after the obstacle run exits and releases its lane: `(*Loop).collectIdleWorktrees` (Phase 2 `wait-item` / `wait-owner` and Phase 3 `lru-bound`), `(*Loop).sweepLaneScratch` -> `dirgc.SweepLaneScratch` (per-lane count/byte and global byte caps), and `(*Loop).reclaimEndedItemLanes` preserve only the four top-level drain-reader files in `preservedScratchFiles` / `DefaultPreservedScratchFiles` (`graph-exit.json`, `landing-offer.json`, `eval.output`, `replies.jsonl`), skipping subdirectories and deleting nested worker evidence such as benchmark summaries and compressed remote logs. Capturing bounded nested scratch evidence into `nodeOutputsDir(root, runID)/obstacle-evidence/` during obstacle settlement — before lane release and scratch reclamation — and staging that captured evidence into the follow-up run's own scratch directory (`<durableDir>/recovered-obstacle-evidence/<sourceRunID>/`) preserves reusable evidence bytes without pinning scratch indefinitely, without changing `preservedScratchFiles` ([`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4)), and without weakening live, paused, interrupted, or active-attempt protections.

**Why it matters.** In consumer incident `TILLR-475` (`item-wtier-local-ab`, `run-item-wtier-local-ab-a46-n1`), a worker completed seven EC2 benchmark arms, wrote nested records and remote logs under its run scratch (`ec2/a46-summary.md` and `ec2/evidence/a46-remote.tgz`), terminated the remote instance, and exited through a tooling obstacle naming those paths. After obstacle settlement and lane release, scratch reclamation deleted the run's scratch directory while copying only the four top-level drain-reader files, permanently losing unrecoverable benchmark evidence before follow-up work could inspect or resume from it.

**The shape.** Put the pure bounded capture, manifest, and staging helpers in an internal package under `tools/tillr-drain/internal/` (such as `tools/tillr-drain/internal/lanepool` or a dedicated internal package, keeping zero new domain `.go` files in `tools/tillr-drain/drain/` for `TestArchitecture`), invoke capture idempotently from obstacle settlement in existing `tools/tillr-drain/drain/` files (`obstacle_route.go`, `defect.go`, `obstacle_hold.go`, `blocked.go`) before lane release, and wire follow-up recovery staging into `(*LaneStager).Stage` in `tools/tillr-drain/drain/stage.go`.

**Cost.** Zero store schema changes, zero new configuration knobs, zero new binaries, zero new domain `.go` files in `tools/tillr-drain/drain/`, and zero new fields or mutexes on `struct Loop` (preserving `TestArchitecture`). Normal non-obstacle runs perform zero extra file copies.

**Start at [Section 1](#1-diagnosis-on-head)** - the exact obstacle settlement, lane release, and scratch reclamation deletion path verified on `2c2514a864492d52e7e56eb5c66f1cbf6171092b`.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing ruling [`OQ-VO2`](./tillr-vocabulary.md#OQ-VO2) already establishes bounded lifecycle-driven worktree and scratch retention, [`D-VO10`](./tillr-vocabulary.md#34-the-bound-and-what-happens-at-it), [`D-TSP5`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP5), [`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4), and [`D-WBE7`](./worktree-budget-largest-eviction.md#D-WBE7) establish bounded retention and settlement-time capture into `nodeOutputsDir(root, runID)`, and [Section 2.2 of the operating rulings](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) requires a generic, language-agnostic, markup-light core. The capture destination, exclusion rules, numeric safety bounds, manifest format, and follow-up staging layout are standard engineering decisions recorded as designer's decisions [`D-OEP1`](#D-OEP1)–[`D-OEP4`](#D-OEP4) that the owner may overturn.

**Reads with:** [Worktree budget largest-first eviction](./worktree-budget-largest-eviction.md) ([`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4), [`D-WBE6`](./worktree-budget-largest-eviction.md#D-WBE6), [`D-WBE7`](./worktree-budget-largest-eviction.md#D-WBE7)), [Tiered scratch placement and worktree GC](./tiered-scratch-placement-and-worktree-gc.md) ([`D-TSP5`](./tiered-scratch-placement-and-worktree-gc.md#D-TSP5)), [tillr vocabulary](./tillr-vocabulary.md) ([`OQ-VO2`](./tillr-vocabulary.md#OQ-VO2), [`D-VO10`](./tillr-vocabulary.md#34-the-bound-and-what-happens-at-it)), and [Operating rulings](../reference/operating-rulings.md).

---

## 1. Diagnosis on HEAD

Verified at `2c2514a864492d52e7e56eb5c66f1cbf6171092b` across [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go), [`tools/tillr-drain/drain/defect.go`](../../tools/tillr-drain/drain/defect.go), [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go), [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go), [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), [`tools/tillr-drain/drain/ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), [`tools/tillr-drain/internal/lanepool/ended_item_lane.go`](../../tools/tillr-drain/internal/lanepool/ended_item_lane.go), [`tools/tillr-drain/internal/lanepool/scratch_sweep.go`](../../tools/tillr-drain/internal/lanepool/scratch_sweep.go), [`tools/tillr-drain/internal/dirgc/scratch.go`](../../tools/tillr-drain/internal/dirgc/scratch.go), and [`tools/tillr-drain/internal/dirgc/gc.go`](../../tools/tillr-drain/internal/dirgc/gc.go):

1. **`obstacle()` itself does not delete run scratch.** `BuildEndingOffer` (`tools/tillr-run/claude/landing.go`) validates the obstacle ending and writes `landing-offer.json` inside `run.ScratchDir` / `run.DurableDir` (`<laneDir>/scratch/<runID>`). `run.Exec` (`tools/tillr-run/run/exec.go`) cleans its runner-owned temporary directory on exit and leaves `scratch/<runID>` intact.
2. **Obstacle settlement releases the lane without capturing nested scratch evidence.** When the obstacle run exits (`runs.state = 'exited'`), drain settles it via `(*Loop).routeObstacle` (`tools/tillr-drain/drain/obstacle_route.go`) or `(*Loop).reportedBlock` (`tools/tillr-drain/drain/blocked.go`) -> `(*Loop).holdToolingDefect` (`tools/tillr-drain/drain/defect.go`) / `(*Loop).recordObstacleHold` (`tools/tillr-drain/drain/obstacle_hold.go`) / `RefusalNoOp`. For a tooling defect, `(*Loop).holdBehindDefect` records `RefusalToolingDefect`, adds a `blocked_by` edge, and sets the item to `blocked` (`waiting_on = item:<defectID>`). The loop then resets/releases the lane (`abandon` / `abandonFromBase`, `ensureRunReleased`, lane lease release). None of these paths captures nested evidence from `scratch/<runID>` into durable run artifacts (`nodeOutputsDir(root, runID)` = `<root>/.tillr/loop/<runID>/artifacts/`).
3. **Three reclamation paths then delete nested scratch while preserving only four top-level files.** Both `preservedScratchFiles` (`tools/tillr-drain/drain/ended_item_lane.go`) and `DefaultPreservedScratchFiles` (`tools/tillr-drain/internal/dirgc/scratch.go`) list only `graph-exit.json`, `landing-offer.json`, `eval.output`, and `replies.jsonl`. Both `lanepool.PreserveRunScratchFiles` (`tools/tillr-drain/internal/lanepool/ended_item_lane.go`) and `dirgc`'s `preserveRunScratchFiles` (`tools/tillr-drain/internal/dirgc/scratch.go`) copy only those top-level filenames into `drainmodel.RunDir(root, runID)` and skip subdirectories (`if info.IsDir() { continue }`). Consequently, nested files under `scratch/<runID>/` (such as `ec2/a46-summary.md` and `ec2/evidence/a46-remote.tgz`) are deleted by:
   - **`(*Loop).collectIdleWorktrees` (`tools/tillr-drain/drain/worktree_collect.go`):** Phase 2 (`wait-item` when blocked on `item:<defectID>`, or `wait-owner` on an operator/owner wait) immediately invokes `(*Loop).collectOneIdleWorktreeWithChecker` -> `preserveLaneScratchFiles` -> `(*Loop).removeEndedDir`, deleting the lane's worktree and `scratch/` on the very next collection pass even under zero disk pressure. Under disk pressure, Phase 3 (`lru-bound`) invokes `(*Loop).collectOnePoolRunScratchWithChecker` -> `preserveRunScratchFiles` -> `(*Loop).removeEndedDir`.
   - **`(*Loop).sweepLaneScratch` -> `lanepool.SweepLaneScratchForStore` -> `dirgc.SweepLaneScratch`:** Triggered after attempt completion (`sweepLaneScratchFor` in `tools/tillr-drain/drain/settle_judge.go`), during `runWorktreeCollection` (`sweepCompletedLaneScratch`), and during periodic `dirgc.Run` (with `(*Loop).sweepLaneScratch` wiring `RemoveDirContext: l.removeEndedDirContext`). Because the exited obstacle run has `runs.state = 'exited'` and its lane is idle/free, `readActiveScratchRuns` (`tools/tillr-drain/internal/lanepool/scratch_sweep.go`) does not mark it active, so `dirgc.SweepLaneScratch` removes `scratch/<runID>` once `DefaultMaxLaneScratchRuns` (`2`), `DefaultMaxLaneScratchBytes` (`512 MiB`), `DefaultMaxScratchBytes` (`2 GiB`), or `DefaultRetainAge` (`7 days` in `dirgc.Run`) triggers.
   - **`(*Loop).reclaimEndedItemLanes` (`tools/tillr-drain/drain/ended_item_lane.go`):** Deletes `scratch/` after preserving only `preservedScratchFiles` when the item later reaches a terminal state.
4. **`wbe3` (`D-WBE6`–`D-WBE7`) solves a different boundary.** `protectUnfinishedAttemptRunsIn` (`D-WBE6`) protects predecessor-node scratch only while an item's *current unfinished attempt* is active, and `(*Loop).captureDesignStatements` (`D-WBE7`) captures only `amendment-statement.json` and `split-statement.json` during `conflict-answer@v1` `n1` settlement. Neither captures arbitrary nested evidence from an exited obstacle run whose attempt ended.
5. **Follow-up staging has no obstacle-evidence handoff and workers must not read `.tillr/` directly.** When an item unblocks after `holdBehindDefect` (`RefusalToolingDefect`), `retryCandidate` (`tools/tillr-drain/drain/retry_candidate.go`) does not match `RefusalToolingDefect`, so the follow-up run can start with `spec.RetryCandidate == nil`, `spec.Returned == nil`, and `spec.Continue == false`. In addition, worker confinement (`tools/tillr-run/run/lane_confine.go`) and brief rules forbid workers from reading arbitrary paths under `.tillr/`; recovery inputs (`conflict-markers.txt`, `candidate.diff`, `fixerCopies`, `ciCopies` in `tools/tillr-drain/drain/stage.go`) are instead copied into the follow-up run's own `durableDir` (`<laneDir>/scratch/<newRunID>/`) and named in `brief.md`.

---

## 2. Settlement-time durable capture contract (`D-OEP1`)

Capture nested worker evidence from an exited obstacle run into existing durable run artifacts **during obstacle settlement**, before lane release or scratch reclamation, without altering `preservedScratchFiles` / `DefaultPreservedScratchFiles` ([`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4)):

- **Durable destination:** `<nodeOutputsDir(root, runID)>/obstacle-evidence/` (that is, `<root>/.tillr/loop/<runID>/artifacts/obstacle-evidence/`), reusing `nodeOutputsDir` (`tools/tillr-drain/drain/node_outputs.go`) and `drainmodel.RunDir` (`tools/tillr-drain/internal/drainmodel/spans.go`), the same non-scratch durable run artifact tree used by [`D-WBE7`](./worktree-budget-largest-eviction.md#D-WBE7):
  - `<nodeOutputsDir(root, runID)>/obstacle-evidence/manifest.json`: structured inventory of captured and omitted files, limits, SHA-256 digests, and obstacle provenance.
  - `<nodeOutputsDir(root, runID)>/obstacle-evidence/files/<relpath>`: atomic copies (`.pending` temp file + `os.Rename`) preserving the exact nested directory structure under the run's scratch root.
- **When capture runs (idempotent per `runID`):** Invoke one shared capture helper before lane abandonment/release on every obstacle settlement entry point (`(*Loop).routeObstacle`, `(*Loop).holdToolingDefect`, `(*Loop).recordObstacleHold`, and `(*Loop).reportedBlock` when `parseObstacle` yields a non-empty `Kind`). Because the run is still settled under its active lease before `abandon` / `abandonFromBase` / `ensureRunReleased`, neither `collectIdleWorktrees` nor `sweepLaneScratch` can race with capture. If `<nodeOutputsDir(root, runID)>/obstacle-evidence/manifest.json` already exists, the helper is a no-op so nested call chains (`routeObstacle` -> `recordObstacleHold`, `reportedBlock` -> `holdToolingDefect` -> `recordObstacleHold`) capture once.
- **Source root resolution:** Resolve the obstacle run's scratch root using `run.DurableDir(l.laneDirPath(laneID), runID)` (and when `d.Workflow != nil` with a node-isolated checkout where `run.DurableDir(run.NodeDir(l.laneDirPath(laneID), runID), runID)` exists, prefer that node scratch directory). When `l.cfg.Root == ""` or the scratch root does not exist, return `nil` without error.
- **Deterministic file selection and exclusions:** Walk the source scratch root using `filepath.WalkDir` (never following symlinks):
  - **Skip and do not descend into harness/internal directories:** any path component starting with `.` (dotfiles/dotdirs such as `.git`, `.cache`, `.tmp`), plus top-level directories named `shims` (runner shim binaries staged at `0555`), `tmp`, `offer-checks`, and `recovered-obstacle-evidence` (preventing recursive re-capture across chained obstacle attempts).
  - **Skip symlinks and non-regular files** (FIFOs, sockets, device nodes); record symlinks/non-regular entries found outside excluded internal directories in `manifest.json`'s `omitted` list with reason `symlink` or `non-regular`.
  - **Skip top-level drain-reader and staged metadata files** already stored in `RunDir` or `nodeOutputsDir`: `graph-exit.json`, `landing-offer.json`, `eval.output`, `replies.jsonl`, `conflict.json`, `facts-carried.log`, `conflict-markers.txt`, `candidate.diff`, `amendment-statement.json`, `split-statement.json`, and `progress`.
  - **Priority ordering (cited files first, then lexicographical relative path):**
    1. **Tier 1 (explicitly cited scratch paths):** Extract candidate path tokens from all `Obstacle.Fields` values (`EVIDENCE`, `PATHS`, `COMMAND`, `DETAIL`, etc.) and normalize each against the source scratch root (accepting `<scratchRoot>/<rel>`, `scratch/<runID>/<rel>`, `durable/<runID>/<rel>`, or bare `<rel>`). Reject any path escaping `<scratchRoot>` (`..` or symlink traversal). Sort matching eligible regular files lexicographically by slash-normalized relative path and mark `cited: true`.
    2. **Tier 2 (remaining eligible regular files):** All other eligible regular files in `<scratchRoot>` (both nested and top-level), sorted lexicographically by slash-normalized relative path, marked `cited: false`.
  - **Zero-evidence fast path:** If no eligible files exist and no non-internal files were omitted, write neither `obstacle-evidence/` nor `manifest.json`.
- **Fail-safe error handling:** If reading or copying one file fails with a non-`os.ErrNotExist` error, report via `l.reportf`, record the file in `omitted` (`read-error` or `write-error`), and continue capturing remaining files so a single unreadable artifact never breaks or wedges obstacle settlement.
- **Rejected alternative:** Expanding `preservedScratchFiles` / `DefaultPreservedScratchFiles` in `tools/tillr-drain/drain/ended_item_lane.go` and `tools/tillr-drain/internal/dirgc/scratch.go` to recursively copy all scratch files into `RunDir` at GC time. Rejected because `dirgc.SweepLaneScratch` has no parsed `Obstacle` context (so it would copy arbitrary scratch from every normal completed run and blow out `DefaultMaxLoopBytes = 512 MiB`), copying only at GC deletion time leaves durable artifacts missing until GC runs, and [`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4) / [`D-WBE7`](./worktree-budget-largest-eviction.md#D-WBE7) already keep `preservedScratchFiles` limited to the four top-level drain-reader files while placing structured run artifacts in `nodeOutputsDir(root, runID)` at settlement time.

---

## 3. Explicit retention bounds, manifest schema, and lifecycle GC (`D-OEP2`)

Retention is explicitly bounded at every layer with zero new configuration knobs and zero indefinite scratch pinning:

### 3.1 Capture and per-item bounds

Define exported default constants alongside the internal capture helper (all unit-testable via an options struct without changing production defaults):

| Constant | Default | Purpose |
| :--- | :--- | :--- |
| `DefaultMaxObstacleEvidenceFileBytes` | `16 << 20` (`16 MiB`) | Caps any single captured evidence file (consistent with the `16 MiB` diagnostic artifact bound in [`OQ-WT2`](../reference/workspace-tmpfs-scratch.md#3-workspace-scratch-vs-durable-state-and-failure-artifact-preservation)). |
| `DefaultMaxObstacleEvidenceRunBytes` | `64 << 20` (`64 MiB`) | Caps total captured bytes for one obstacle run, keeping a single run well below `dirgc.DefaultMaxLoopBytes` (`512 MiB`). |
| `DefaultMaxObstacleEvidenceRunFiles` | `128` | Caps captured file count for one obstacle run to bound inode usage and staging latency. |
| `DefaultMaxObstacleEvidenceItemRuns` | `3` | Caps how many obstacle runs retain an `artifacts/obstacle-evidence/` directory simultaneously for one non-terminal item (at most `3 * 64 MiB = 192 MiB` worst case per non-terminal item). |

- **Skip-oversized, continue-smaller policy:** When a candidate file exceeds `maxFileBytes` (`exceeds-file-byte-cap`) or would push cumulative captured bytes past `maxRunBytes` (`exceeds-run-byte-cap`), record it in `omitted` and continue evaluating subsequent smaller candidates (so one oversized raw dump never crowds out a `4 KiB` summary or cited compressed archive). Once `len(captured) >= maxRunFiles`, remaining eligible files are recorded in `omitted` with `exceeds-run-file-cap`.
- **Per-item pruning on capture:** After writing a new `obstacle-evidence/manifest.json` for `itemID`, inspect prior runs of `itemID` (via `runs` ordered newest-first by `started_at DESC, run_id DESC`) that contain `<nodeOutputsDir(root, runID)>/obstacle-evidence/`. Retain the newest `DefaultMaxObstacleEvidenceItemRuns` (`3`) sets and remove only the `obstacle-evidence/` subdirectory of older sets for that item (never removing the rest of `RunDir` or other `artifacts/` entries).

### 3.2 Manifest JSON shape (`manifest.json`)

```json
{
  "run_id": "run-item-wtier-local-ab-a46-n1",
  "item_id": "item-wtier-local-ab",
  "obstacle_kind": "tooling",
  "captured_at": "2026-12-23T00:00:00Z",
  "limits": {
    "max_file_bytes": 16777216,
    "max_run_bytes": 67108864,
    "max_run_files": 128,
    "max_item_runs": 3
  },
  "captured": [
    {"path": "ec2/a46-summary.md", "bytes": 4096, "sha256": "...", "cited": true},
    {"path": "ec2/evidence/a46-remote.tgz", "bytes": 262144, "sha256": "...", "cited": true}
  ],
  "omitted": [
    {"path": "ec2/raw-trace.bin", "bytes": 33554432, "reason": "exceeds-file-byte-cap"}
  ],
  "total_captured_bytes": 266240,
  "total_omitted_bytes": 33554432,
  "truncated": true
}
```

### 3.3 Cleanup and liveness invariants

- **Scratch reclamation remains fully functional:** Because evidence is durably captured outside `<laneRoot>`, `(*Loop).collectIdleWorktrees`, `(*Loop).sweepLaneScratch` / `dirgc.SweepLaneScratch`, and `(*Loop).reclaimEndedItemLanes` continue reclaiming exited obstacle scratch directories normally.
- **Terminal-item lifecycle GC is bounded by existing `gcLoopRuns`:** While `itemID` is non-terminal (including `blocked` behind a tooling defect or held on an obstacle), `gcLoopRuns` (`tools/tillr-drain/internal/dirgc/gc.go`) protects its `RunDir` via `snap.activeItems`, while `DefaultMaxObstacleEvidenceItemRuns` bounds repeated obstacles on the same item. Once `itemID` reaches a terminal state (`landed`, `closed`, `superseded`, `resolved-elsewhere`, etc.), `gcLoopRuns` reclaims `.tillr/loop/<runID>/` (including `artifacts/obstacle-evidence/`) under its existing `DefaultRetainAge` (`7 days`), `DefaultMaxLoopRuns` (`200`), and `DefaultMaxLoopBytes` (`512 MiB`) limits, evicting oldest terminal runs first.
- **Existing liveness protections are untouched:** Live runs (`activeRuns`, leased `lanes`, unsettled `read_only_runs`), paused and interrupted runs on non-terminal items (`readActiveScratchRuns`, `ItemHasLiveOrInterruptedNode`), live child processes (`dirHasLiveChildProcess`), preserved-hold lanes (`preservedLanes`), stage locks (`stagelaunch.AcquireStageLock`), and current unfinished-attempt predecessor scratch (`protectUnfinishedAttemptRunsIn`, [`D-WBE6`](./worktree-budget-largest-eviction.md#D-WBE6)) are not weakened in any way.
- **Rejected alternative:** Protecting exited obstacle runs in `readActiveScratchRuns` / `collectIdleWorktrees` until the item reaches a terminal state so `scratch/<runID>` itself stays on disk. Rejected because it violates the request's explicit rule ("do not ... promise indefinite scratch retention"), lets a blocked item's multi-hundred-MiB raw scratch (including `shims/` and caches) pin the worktree disk budget indefinitely, and blocks Phase 2 `wait-item` / `wait-owner` worktree reclamation.

---

## 4. Follow-up discovery and recovery staging (`D-OEP3`, `D-OEP4`)

### 4.1 Staging captured evidence into follow-up runs (`D-OEP3`)

Update `(*LaneStager).Stage` (`tools/tillr-drain/drain/stage.go`) so follow-up runs of an item automatically receive captured obstacle evidence in their own writable scratch directory without ever reading `.tillr/`:

1. **Source discovery (works across all follow-up paths):** When `!classifyOnly` and `s.Root != ""`, discover retained obstacle-evidence sets for `spec.ItemID` (excluding `spec.RunID`):
   - Check explicit prior-run references first in deterministic order (`spec.RetryCandidate.RunID`, `spec.Returned.RunID`, `spec.PreviousRunID`) when non-empty.
   - When `s.Store != ""`, also query `runs` for `spec.ItemID` (`SELECT run_id FROM runs WHERE item_id = ? AND run_id != ? ORDER BY started_at DESC, run_id DESC`) so fresh re-dispatches after a tooling defect lands (`holdBehindDefect`, where `RetryCandidate` and `Returned` can both be `nil`) still find the captured obstacle evidence.
   - Deduplicate run IDs preserving newest-first order and take up to `DefaultMaxObstacleEvidenceItemRuns` (`3`) runs whose `<nodeOutputsDir(s.Root, prevRunID)>/obstacle-evidence/manifest.json` exists and parses cleanly with `len(manifest.Captured) > 0 || len(manifest.Omitted) > 0`.
2. **Stage into the follow-up run's own `durableDir`:** For each discovered obstacle-evidence set `prevRunID`, copy `manifest.json` and every captured file from `<nodeOutputsDir(s.Root, prevRunID)>/obstacle-evidence/` into `<durableDir>/recovered-obstacle-evidence/<prevRunID>/` (`manifest.json` and `files/<relpath>`), matching how `(*LaneStager).Stage` already copies `conflict-markers.txt`, `candidate.diff`, `fixerCopies`, and `ciCopies` into `durableDir` while honoring lane confinement (`tools/tillr-run/run/lane_confine.go`). Verify that every manifest `path` is a clean, non-escaping relative path before copying.
3. **Surface in `brief.md`:** Append a `## Preserved obstacle evidence` section to the follow-up run's staged `brief.md` (written alongside `returnedBrief` / `retryCandidateBrief`) naming, for each staged set:
   - the source obstacle `run_id` and `obstacle_kind`,
   - the staged directory `<durableDir>/recovered-obstacle-evidence/<prevRunID>/files` and manifest `<durableDir>/recovered-obstacle-evidence/<prevRunID>/manifest.json`,
   - up to `20` captured relative paths with exact byte sizes (linking to `manifest.json` when more than `20` files were captured), and
   - an explicit truncation/omission notice whenever `manifest.Truncated` is `true` (naming the omitted file count and pointing to `manifest.json`).
4. **Generated tooling defect discoverability:** When `(*Loop).fileDefectItem` (`tools/tillr-drain/drain/defect.go`) files a generated `defect-*` item for a tooling obstacle whose reporting run captured obstacle evidence, include a concise line noting the durable `manifest.json` path alongside the obstacle evidence summary so operators and triage can locate it directly.

### 4.2 Architecture constraints, verification, and pack sync (`D-OEP4`)

- **Architecture boundaries (`TestArchitecture`):** Keep pure capture, manifest, path-extraction, per-item pruning, and recovery-staging helpers in `tools/tillr-drain/internal/` (for example in `tools/tillr-drain/internal/lanepool` or a new internal subpackage), and wire calls only in existing `tools/tillr-drain/drain/` files (`obstacle_route.go`, `defect.go`, `obstacle_hold.go`, `blocked.go`, `stage.go`) with zero new domain `.go` files under `tools/tillr-drain/drain/` and zero new fields or mutexes on `struct Loop`.
- **Required regression tests:**
  1. **End-to-end obstacle exit -> scratch reclamation -> recovery staging regression:** Exercise a run exiting through a tooling obstacle with nested evidence files (including both cited files such as `ec2/a46-summary.md` and `ec2/evidence/a46-remote.tgz` and uncited nested files), verify `obstacle()` itself does not delete scratch, settle the obstacle (covering both defect-hold via `holdToolingDefect` / `holdBehindDefect` and returned/held obstacle settlement), run `collectIdleWorktrees` and `sweepLaneScratch` / `dirgc.SweepLaneScratch` so the obstacle run's `scratch/<runID>` is genuinely deleted, then stage a follow-up run via `(*LaneStager).Stage` and assert byte-for-byte equality of the retained nested files in `<durableDir>/recovered-obstacle-evidence/<prevRunID>/files/...`, valid `manifest.json` digests, and the `## Preserved obstacle evidence` brief section.
  2. **Explicit bounds, omission accounting, and lifecycle cleanup tests:** Prove oversized files (`> maxFileBytes`), run-byte caps (`maxRunBytes`), run-file caps (`maxRunFiles`), symlink/excluded-dir skips (`shims/`, `.git/`, `recovered-obstacle-evidence/`), cited-file priority over uncited files, per-item pruning beyond `DefaultMaxObstacleEvidenceItemRuns`, successful scratch deletion after capture, and terminal-item cleanup under `dirgc.Run` (`gcLoopRuns`).
  3. **Preserved liveness protections:** Prove live runs, paused and interrupted non-terminal runs, live child processes, preserved-hold lanes, stage-locked lanes, and current unfinished-attempt predecessor scratch ([`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4), [`D-WBE6`](./worktree-budget-largest-eviction.md#D-WBE6)) remain protected during scratch sweeps and worktree collection.
- **Formatting and pack mirror:** Because files under `tools/tillr-drain/` change, the build commit must run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit and verifying with `go run -C tools/tillr ./cmd/pack-sync-check` and `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from filed consumer request `TILLR-475` and code inspection at `2c2514a864492d52e7e56eb5c66f1cbf6171092b`), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-OEP1"></a>`D-OEP1` | **Capture bounded nested worker evidence from an obstacle run's scratch root into durable `nodeOutputsDir(root, runID)/obstacle-evidence/` (`files/<relpath>` + `manifest.json`) idempotently during obstacle settlement (`routeObstacle`, `holdToolingDefect`, `recordObstacleHold`, `reportedBlock`) before lane release, prioritizing obstacle-cited paths first and excluding symlinks, dotfiles, `shims/`, `tmp/`, `offer-checks/`, `recovered-obstacle-evidence/`, and drain-reader/staged metadata files.** | Designer (from filed consumer request `TILLR-475`), 2026-12-23 | Prevents data loss across all three post-settlement deletion paths (`collectIdleWorktrees`, `dirgc.SweepLaneScratch`, `reclaimEndedItemLanes`) while keeping `preservedScratchFiles` / `DefaultPreservedScratchFiles` unchanged ([`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4)) and avoiding any copies on normal non-obstacle runs. | Expanding `preservedScratchFiles` / `DefaultPreservedScratchFiles` to recursively copy all scratch at GC deletion time (lacks obstacle context, copies arbitrary scratch on every normal run, risks blowing `DefaultMaxLoopBytes`, and delays durability until GC runs). |
| <a id="D-OEP2"></a>`D-OEP2` | **Enforce explicit capture bounds (`16 MiB`/file, `64 MiB`/run, `128` files/run, `3` retained obstacle-evidence sets per non-terminal item) with skip-oversized/continue-smaller ordering, structured `omitted` accounting in `manifest.json`, normal scratch reclamation after capture, terminal-item cleanup via existing `gcLoopRuns` (`7d` / `200` runs / `512 MiB`), and zero weakening of live, paused, interrupted, preserved-hold, locked, or active-attempt protections.** | Designer (from filed consumer request `TILLR-475`), 2026-12-23 | Satisfies standing bounded-storage ruling [`OQ-VO2`](./tillr-vocabulary.md#OQ-VO2) and avoids silent truncation or indefinite scratch pinning while keeping a non-terminal item's obstacle evidence available across defect waits and retries until the item ends. | Pinning exited obstacle `scratch/<runID>` directories in `readActiveScratchRuns` / `collectIdleWorktrees` until item completion (promises indefinite scratch retention, pins raw scratch/caches against the worktree disk budget, and blocks Phase 2 wait reclamation). |
| <a id="D-OEP3"></a>`D-OEP3` | **During `(*LaneStager).Stage`, discover retained `obstacle-evidence/manifest.json` sets for `spec.ItemID` (via explicit `RetryCandidate`/`Returned`/`PreviousRunID` links plus newest-first `runs` store lookup), copy their `manifest.json` and `files/` into the follow-up run's own `<durableDir>/recovered-obstacle-evidence/<prevRunID>/`, and append a `## Preserved obstacle evidence` section to `brief.md` (with a durable manifest note in `fileDefectItem` when filing a tooling defect).** | Designer (from filed consumer request `TILLR-475`), 2026-12-23 | Makes exact retained bytes discoverable and readable across returned runs, operator/whale retries, and fresh post-defect re-dispatches (where `RetryCandidate` and `Returned` are `nil`) without asking workers to violate lane confinement by reading `.tillr/` directly. | Pointing `brief.md` only at `.tillr/loop/<prevRunID>/artifacts/obstacle-evidence/` without staging into `durableDir` (contradicts worker brief rules and lane confinement against reading `.tillr/`). |
| <a id="D-OEP4"></a>`D-OEP4` | **Place pure obstacle-evidence capture, manifest, pruning, and recovery-staging helpers under `tools/tillr-drain/internal/`, wire only existing `tools/tillr-drain/drain/` files with zero new `drain/` domain `.go` files or `Loop` struct fields (`TestArchitecture`), lock the settlement/collection/staging path, bounds, and liveness protections with deterministic regressions, and sync `yolo-packs/tillr` in the same commit.** | Designer (from filed consumer request `TILLR-475`), 2026-12-23 | Keeps the repair focused, architecture-compliant, and verifiable end-to-end without schema changes or config churn. | Adding new domain `.go` files directly in `tools/tillr-drain/drain/` or adding new store tables/config knobs (fails `TestArchitecture` and adds unnecessary surface area). |
