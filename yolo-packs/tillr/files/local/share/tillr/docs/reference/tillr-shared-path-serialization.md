---
title: "Shared-path serialization and path-aware candidate preparation"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: f4459250caf921c8e2955786fcc020d98ee36533
covers:
  - tools/tillr-drain/internal/boundary/write_paths.go
  - tools/tillr-drain/internal/boundary/delivery.go
  - tools/tillr-drain/internal/pathclaims/
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/workflow.go
  - tools/tillr-drain/drain/trunk_repair.go
  - tools/tillr-drain/drain/restart_examination.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-run/native/fence.go
  - tools/tillr-view/waiting.go
tags: [tillr, drain, dispatch, concurrency, landing, reference]
summary: "How tillr-drain normalizes exact repository-relative write paths and 1-to-1 pack-mirror companions, resolves path claims across four sources, releases read-only prefix lanes and refreshes first-write bases to trunk tip, forbids do-it-now commits in read-only stages, mechanically pre-rebases ungated candidates only when trunk touched their files, and reclaims stranded same-owner examination claims and stale item-lane leases — while recording that pre-dispatch shared-path-held holds were removed in f2217ef5."
vantage:
  status-chip: true
---

# Shared-path serialization and path-aware candidate preparation

> **Delivered copy.** This is `docs/reference/tillr-shared-path-serialization.md` from this repository at commit `fc76b8bd07` (2026-12-17), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-shared-path-serialization.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-03 against `f4459250caf921c8e2955786fcc020d98ee36533`. Designer's decisions [`D-SPS1`](#D-SPS1)–[`D-SPS9`](#D-SPS9) are recorded in [Why it's this way](#why-its-this-way); the owner may overturn any of them.

The drain tracks exact repository-relative file paths (plus one-to-one generated pack-mirror companions) for unfinished items, refreshes workflow bases to the trunk tip when moving from a read-only prefix into a first writing stage, prevents `read_only` stages from committing via `do-it-now`, mechanically rebases ungated repository candidates before gating only when trunk modified one of their files, and reclaims stranded same-owner examination claims and stale item-lane leases on the next pass. Pre-dispatch `shared-path-held` (`ReasonPathHeld`) hold checks in [`plan.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/plan.go) and [`blocked.go`](../../tillr-drain/drain/blocked.go) were removed in `f2217ef5`; the path-claim model, base refresh, `do-it-now` retirement, pre-gate overlap rebase, lease reclamation, and `ReasonPathHeld` hold-rule/view surfacing remain active in the tree.

| Component | Lives in |
| :--- | :--- |
| Exact path normalization and 1-to-1 mirror expansion | [`tools/tillr-drain/internal/boundary/write_paths.go`](../../tillr-drain/internal/boundary/write_paths.go) (`NormalizeWritePaths`, `ClaimCompanionPaths`) |
| Delivery `write_paths` classification and validation | [`tools/tillr-drain/internal/boundary/delivery.go`](../../tillr-drain/internal/boundary/delivery.go) (`DeliveryDecision`, `DeliveryPrompt`, `ClassifyDelivery`, `PlanDelivery`) |
| Path-claim sources, overlap checks, and holder precedence | [`tools/tillr-drain/internal/pathclaims/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/internal/pathclaims/) (`CandidatePaths`, `TrunkOverlaps`, `DiffPaths`, `ConflictDocPaths`, `StaticDocPaths`, `SplitPartPaths`, `DeclaredPaths`, `Live`, `Holder`) |
| Planner `livePaths` seeding and unanchored classification | [`tools/tillr-drain/drain/plan.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/plan.go) (`seedLivePaths`, `movingWork`, `staticClaims`, `declaredClaims`, `unanchored`) |
| Read-only prefix lane release, first-write base refresh, and `do-it-now` retirement | [`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go) (`advanceNode`, `planAllowsQuickWay`), [`tools/tillr-drain/drain/loop.go`](../../tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/stage.go`](../../tillr-drain/drain/stage.go), [`tools/tillr-run/native/fence.go`](../../tillr-run/native/fence.go) |
| Path-filtered mechanical pre-gate rebase | [`tools/tillr-drain/drain/trunk_repair.go`](../../tillr-drain/drain/trunk_repair.go) (`preRebaseRepairedTrunk`, `abortCandidateRebase`) |
| Stranded same-owner examination and item-lane lease reclamation | [`tools/tillr-drain/drain/restart_examination.go`](../../tillr-drain/drain/restart_examination.go) (`reclaimDetachedGateExaminationsWith`) |
| `ReasonPathHeld` constant, hold rule, and read-face surfacing | [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/drain/why.go`](../../tillr-drain/drain/why.go), [`tools/tillr-view/waiting.go`](../../tillr-view/waiting.go) |

**Reads with:** [Landing principles](../design/landing-principles.md), [Item graphs](tillr-item-graphs.md), [Gate reference](gate.md), [Plan step skip and overlapping pieces](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/plan-step-skip-and-overlapping-pieces.md), [Seat and plan-step selection](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md), [Conflict-answer check](tillr-conflict-answer-check.md), and [Verifier judgment across a clean loop rebase](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md).

---

## 1. Exact file granularity and 1-to-1 mirror expansion

A **write-path set** *(defined here)* is the normalized set of exact repository-relative file paths an item expects to create or modify (or has modified in its committed candidate diff). A **companion mirror path** *(defined here)* is a generated repository path that changes one-for-one in lockstep with a declared source path.

`NormalizeWritePaths` in [`tools/tillr-drain/internal/boundary/write_paths.go`](../../tillr-drain/internal/boundary/write_paths.go) normalizes paths with `filepath.ToSlash(filepath.Clean(raw))` in stable first-seen deduplicated order and refuses empty strings, `.`, `..`, leading or trailing slashes, parent traversal (`..` segments), glob metacharacters (`*`, `?`, `[`), and any path that resolves under `root` to an existing directory. Directory prefixes and globs are never accepted as inter-item claims.

`ClaimCompanionPaths` in [`tools/tillr-drain/internal/boundary/write_paths.go`](../../tillr-drain/internal/boundary/write_paths.go) expands claims bidirectionally and idempotently only to 1-to-1 pack-mirror companions:

- `tools/<module>/<rel>` and `yolo-packs/tillr/files/local/share/tillr/<module>/<rel>` across `packmirror.Shipped` and `tools/tillr-loop/<rel>` (excluding `README.md`, which `pack-docs` owns).
- `config/tillr/workflows/<rel>` and `yolo-packs/tillr/files/local/share/tillr/workflows/<rel>`.

Shared cross-module build artifacts (`tools/tillr/buildstamp/support-revision`, `tools/tillr-view/web/dist/`, and `tools/tillr-view/web/dist-source-digest`, checked by `sharedOutput` in [`pathclaims.go`](../../tillr-drain/internal/pathclaims/pathclaims.go)) and optional fence companions (`SKILL.md`, `tillrdocs/`, module `README.md`) are never added automatically; they enter a claim only when an item's declared paths name them directly.

---

## 2. Four write-path claim sources and `livePaths` seeding

The planner resolves an item's write-path set from four ordered sources in [`tools/tillr-drain/internal/pathclaims/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/internal/pathclaims/):

| Source | Function | What it extracts |
| :--- | :--- | :--- |
| **1. Committed candidate diff and conflict paths** | `CandidatePaths` ([`pathclaims.go`](../../tillr-drain/internal/pathclaims/pathclaims.go)) | `git diff-tree -r --no-commit-id --name-only --no-renames -z <base> <head> --`, joined with non-mirror conflict paths from `FilterMirrorConflictReports`, stripped of `sharedOutput` artifacts, and expanded by `ClaimCompanionPaths`. |
| **2. Raised conflict target documents** | `ConflictDocPaths` ([`static.go`](../../tillr-drain/internal/pathclaims/static.go)) | The file part of `c.BodyRef`, `item.DesignDoc`, and each tracked `docs/**/*.md` file matched in `c.Text` (`docsDocumentPattern` in [`stage.go`](../../tillr-drain/drain/stage.go)) that exists as a regular file under `root`. |
| **3. Static document-intake and split-part metadata** | `StaticDocPaths`, `SplitPartPaths` ([`static.go`](../../tillr-drain/internal/pathclaims/static.go)) | `item.DesignDoc` (plus `<stem>-plan.md` for mirrored `item-design-*` items) on document-intake or `design`/`docs` dispatches, plus `body_ref` and `.md` entries in `allowed_paths` only when the dispatched seat is `design` or `docs`; and for `item-part-*` items, exact-file `SplitPart.Paths` union `SplitPart.SharedFiles` normalized and mirror-expanded via `SplitPartPaths`. Build slices never claim their plan or design document under Source 3. |
| **4. Read-only classification and piece scope** | `DeclaredPaths` ([`declared.go`](../../tillr-drain/internal/pathclaims/declared.go)) | A writing node's explicit `write_scope` exact files (skipping directory prefixes), or `DeliveryDecision.WritePaths` for `"repo"` and non-fork-active `"both"` deliveries, normalized by `NormalizeWritePaths` and expanded by `ClaimCompanionPaths`. |

### Delivery classification and undeclared edits

`DeliveryDecision` in [`tools/tillr-drain/internal/boundary/delivery.go`](../../tillr-drain/internal/boundary/delivery.go) carries `write_paths` (`[]string`). `ClassifyDelivery` validates `write_paths` through `NormalizeWritePaths` and returns a `DeliveryParseError` on empty `write_paths` for `"repo"` or `"both"` deliveries (except when classifying a blockless conflict that makes no `docs/` edit), directories, globs, or out-of-repo paths. When `--classify-unanchored` is enabled (`unanchored` in [`plan.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/plan.go)), `PlanDelivery` wraps unanchored repository requests in `classify -> work` even when `bin/pi-forks.list` is absent (`known == nil`).

Undeclared incidental edits are never a candidate refusal ([Landing principles §1](../design/landing-principles.md#1-a-refusal-must-be-a-verdict)): once a worker commits, Source 1 (`CandidatePaths`) replaces declared paths with the committed diff.

### `livePaths` seeding and holder precedence

At the start of each planning pass, `seedLivePaths` in [`tools/tillr-drain/drain/plan.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/plan.go) builds `p.livePaths` (`pathclaims.Live`) and `p.ownPaths`:

- `movingWork` sets `Live: true` only when an unfinished item is actively moving: an unfinished candidate with `work.Examining || work.Examiner != nil` (never `work.Gated` alone), or pre-candidate work with `!work.Ready && !work.Orphaned` that is not waiting on an item dependency or paused on a backend window.
- Waiting candidates and `work.Ready` committed continuations enter with `Live: false` at queue index `Order: idx`.
- Parked items (faulted, obstructed, waiting on a dependency, `blocked`, loop-held, or `OwnerOwed != nil`) with `!live` are excluded from `livePaths` ([`D-SPS7`](#D-SPS7)).
- `Live.Add` and `Live.Contended` in [`pathclaims.go`](../../tillr-drain/internal/pathclaims/pathclaims.go) rank holders by `Live: true` ahead of `Live: false`, then smaller `Order`; `Contended` selects the highest-precedence blocking holder (`h.Live || h.Order < order`) and returns only the subset of requested paths held by that holder.

---

## 3. Pre-dispatch hold removal and retained `ReasonPathHeld` surfacing

Pre-dispatch `ReasonPathHeld` (`"shared-path-held"`) serialization was built across `s1`–`s7` and subsequently removed in `f2217ef5` (`drain: remove pre-dispatch shared-path-held serialization`), which deleted `pathHolder`, `candidatePathHolder`, and `heldAfterCommit` from [`tools/tillr-drain/drain/plan.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/plan.go) and `conflictPathHolder` from [`tools/tillr-drain/drain/blocked.go`](../../tillr-drain/drain/blocked.go). Verified on `f4459250caf921c8e2955786fcc020d98ee36533` via `rg -n 'conflictPathHolder|candidatePathHolder|heldAfterCommit' tools/tillr-drain/` returning no matches, the planner does not emit new `ReasonPathHeld` holds at dispatch or judge time.

The hold-reason constant and read-face handling remain registered for stored history and hold-rule completeness:

- `ReasonPathHeld = "shared-path-held"` in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tillr-drain/internal/drainmodel/constants.go), aliased in [`tools/tillr-drain/drain/model_aliases.go`](../../tillr-drain/drain/model_aliases.go), listed in [`tools/tillr-drain/internal/docintake/definition.go`](../../tillr-drain/internal/docintake/definition.go), and registered in [`tools/tillr-drain/holdrules/holdrules.go`](../../tillr-drain/holdrules/holdrules.go) (`Class: "waits on work"`, `Where: "queue"`, `Mover: "the active lane or landing holding the shared file; the next pass"`).
- `tillr drain why` ([`why.go`](../../tillr-drain/drain/why.go)), `worktree_collect.go`, `held_lane.go`, and `tillr view waiting` ([`tools/tillr-view/waiting.go`](../../tillr-view/waiting.go)) recognize `ReasonPathHeld`, display `DeferredBy` and `ContendedPaths`, and satisfy `TestEveryReasonConstantHasAHoldRule` and `TestWaitingEveryDrainReasonHasARule`.

---

## 4. Read-only prefix lane release, first-write base refresh, and `do-it-now` retirement

### Read-only prefix lane release and first-write base refresh

When `advanceNode` in [`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go) completes a `read_only` stage on a landing loop with nothing committed in the attempt (`head == base` and `KeptHeadSHA == ""`), it records `LaneReleased: true`, clears `BaseSHA` and `NodeBaseSHA`, and sets `FreshNodeStage: true`.

When staging dispatches a `FreshNodeStage` writing node at any `NodeIndex >= 1` (`classify -> work`, `plan -> work`, `scout -> work`, or multi-reader prefixes) with no kept candidate commits on repository delivery, [`loop.go`](../../tillr-drain/drain/loop.go) and [`stage.go`](../../tillr-drain/drain/stage.go) reset the lane worktree to the current trunk tip and record that tip SHA as the run's `BaseSHA`, `NodeBaseSHA`, and `item_base_sha`. Kept-candidate continuations, retries with kept commits, and conflict-repair runs preserve their existing candidate commits and bases.

### `do-it-now` retirement in `read_only` stages

Read-only workflow stages cannot unlock worktree writes or commit via `do-it-now`:

- `planAllowsQuickWay` in [`tools/tillr-drain/drain/workflow.go`](../../tillr-drain/drain/workflow.go) requires `stage.Access != "read_only"` and excludes `classify` nodes.
- [`config/tillr/workflows/planned-build@v1.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/planned-build@v1.json) routes single-commit builds and companion-plan writes through `write`-access nodes rather than committing inside `plan`.
- [`tools/tillr-run/native/fence.go`](../../tillr-run/native/fence.go) and [`tools/tillr-run/backends/pi/keep-going.ts`](../../tillr-run/backends/pi/keep-going.ts) do not unlock worktree writes for `<artifacts>/do-it-now` during a `read_only` run; any repository modification or commit in a `read_only` stage is refused as a read-only boundary violation.

---

## 5. Path-filtered mechanical pre-gate rebase

Before starting the landing gate on an ungated repository candidate (`!work.Gated`, `candidate.BaseRef == ""`, non-fixer, non-remote-sync, non-fork), `executeGateCandidate` in [`tools/tillr-drain/drain/loop.go`](../../tillr-drain/drain/loop.go) calls `preRebaseRepairedTrunk` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tillr-drain/drain/trunk_repair.go):

1. **Trigger check.** Using `effectivebase.EffectiveBase`, the loop rebases only if either (a) a recorded trunk repair commit is strictly newer than `candidate.BaseSHA`, or (b) `mergeBase` is an ancestor of `mainSHA` and `pathclaims.TrunkOverlaps(root, mergeBase, mainSHA, pathclaims.CandidatePaths(root, mergeBase, candidate.HeadSHA, nil))` is `true`. Disjoint trunk landings trigger no rebase and add zero git or gate cost ([Landing principles §3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once)).
2. **Clean mechanical rebase.** `git rebase --onto <mainSHA> <mergeBase>` runs on the restored pinned candidate (with index-lock retry via `withLaneIndexLock`). On success, it updates `candidate.BaseSHA = mainSHA`, `candidate.HeadSHA = head`, `candidate.RebasedFromHead` (preserving the original authored head when previously empty), `<lane>/base_sha`, `<lane>/item_base_sha`, `pinLane`, and `drain.candidate-prepared`, clears any stale landing offer, and proceeds to gate the combined tree once with zero LLM turns.
3. **Conflicting hunks.** `abortCandidateRebase` aborts the rebase, resets the worktree to `candidate.HeadSHA`, and returns `*candidateRebaseConflict`, which `executeGateCandidate` routes directly to uncounted `conflictFix` (`-cfix`) without running a wasted gate.
4. **Already-gated candidates (`work.Gated == true`).** Candidates that already hold a passing gate verdict skip pre-gate rebase and enter `executeLandCandidate` (`Trunk.Squash` in [`tools/tillr-land/land/trunk.go`](../../tillr-land/land/trunk.go)) directly under [Landing principles §2](../design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once).

---

## 6. Reclaiming stranded same-owner examination claims and stale item-lane leases

`reclaimDetachedGateExaminationsWith` in [`tools/tillr-drain/drain/restart_examination.go`](../../tillr-drain/drain/restart_examination.go) runs at the start of every pass so a live loop self-heals candidates whose examination goroutine exited without releasing state, without waiting for an `exec` restart:

- **Eligibility:** An unfinished candidate (`!w.Done && w.Candidate != nil && w.Decision.RunRequest != nil`) where `!l.isRunActive(id)` and `!busy[w.Decision.LaneID]` hold, and either:
  1. its examination claim belongs to the current loop (`ownsExamination(w, here)`), or
  2. `w.Decision.LaneID` holds an unbounded lease (`leased_until IS NULL`) for `id` or for an earlier ended run of the same item with `!l.isRunActive(lane.runID)`.
- **Process and detached-gate guard:** If a live or done detached gate exists for the candidate (or a judge run for the item is live), the loop adopts or relaunches examination instead of clearing it. Otherwise it verifies no live `runFace` or worker process remains and `!runAwaitsPreservation`.
- **Atomic release inside `WriteTx`:** Re-checks `!l.isRunActive` and the stored pending and `lanes` rows inside `WriteTx`, appends `drain.examination-released` with cleared owner when `Examining || Examiner != nil`, and resets the unbounded `lanes` row to `idle` with `drain.lane-released` (`cause = "reap"`). Cross-process claims (`*owner != *here`) remain governed by `ReapDeadLoopRuns` (`OwnerDead`).

---

## 7. Current values

Verified at `f4459250caf921c8e2955786fcc020d98ee36533`.

| Parameter or symbol | Value or behavior | Defined in |
| :--- | :--- | :--- |
| `ReasonPathHeld` | `"shared-path-held"` (`Class: "waits on work"`, `Where: "queue"`) | [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tillr-drain/holdrules/holdrules.go) |
| `workflowsSourceRoot` | `"config/tillr/workflows/"` | [`tools/tillr-drain/internal/boundary/write_paths.go`](../../tillr-drain/internal/boundary/write_paths.go) |
| Excluded shared build outputs | `support-revision`, `web/dist/`, `web/dist-source-digest` | `sharedOutput` in [`tools/tillr-drain/internal/pathclaims/pathclaims.go`](../../tillr-drain/internal/pathclaims/pathclaims.go) |
| `--classify-unanchored` | `true` by default on `tillr-drain loop` | [`tools/tillr-drain/drain/plan.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/plan.go) (`unanchored`) |
| Pre-dispatch `ReasonPathHeld` holds | Removed (`f2217ef5`) | [`tools/tillr-drain/drain/plan.go`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/drain/plan.go), [`tools/tillr-drain/drain/blocked.go`](../../tillr-drain/drain/blocked.go) |

---

## Why it's this way

Every row below is a designer's decision that the owner may overturn; none is an owner ruling.

| ID | Decision | Date | Rationale and status |
| :--- | :--- | :--- | :--- |
| <a id="D-SPS1"></a>[`D-SPS1`](#D-SPS1) | **Designer's decision (the owner may overturn this):** Pre-lane all-or-nothing path hold (`ReasonPathHeld`, `DeferredBy`, `ContendedPaths`), claiming paths only after a free lane is found and releasing lanes with no commits. | 2026-11-22 | Built in `fccf7ad4`, `262a93ee`, `06a16b8c`. Pre-dispatch `ReasonPathHeld` hold checks were subsequently removed in `f2217ef5` while read-only prefix lane release and `pathclaims` remain in place. |
| <a id="D-SPS2"></a>[`D-SPS2`](#D-SPS2) | **Designer's decision (the owner may overturn this):** Key path claims on exact normalized repository-relative file paths plus 1-to-1 generated mirrors (`tools/<module>/<rel>` and `config/tillr/workflows/<rel>`), rejecting directories/globs and never claiming shared build outputs (`support-revision`, `web/dist`) or optional fence companions automatically. | 2026-11-28 | Built in `36b0afd6`, `fccf7ad4`. Directory prefixes cause contention to scale with total trunk throughput; exact-file granularity keeps disjoint work parallel. |
| <a id="D-SPS3"></a>[`D-SPS3`](#D-SPS3) | **Designer's decision (the owner may overturn this):** Resolve write paths from four ordered sources: committed diff and non-mirror conflict paths, conflict target documents, static document metadata (`item.DesignDoc`, `<stem>-plan.md` on `item-design-*`, `body_ref` on `design`/`docs` seats), and read-only classification (`DeliveryDecision.WritePaths` and `build-pieces@v1` `write_scope`). | 2026-11-28 | Built in `fccf7ad4`, `22301429`, `06a16b8c` (`conflictPathHolder` removed in `f2217ef5`). Keeps build slices from claiming shared design/plan docs and avoids re-adding cold planning sessions. |
| <a id="D-SPS4"></a>[`D-SPS4`](#D-SPS4) | **Designer's decision (the owner may overturn this):** Reset the worktree, run `BaseSHA`, `NodeBaseSHA`, and `item_base_sha` to the trunk tip when a workflow attempt with no commits advances out of a read-only prefix into its first writing stage (`FreshNodeStage`). | 2026-11-22 | Built in `262a93ee`. Prevents a writer starting after a read-only prefix from basing its edits on a stale trunk tip. |
| <a id="D-SPS5"></a>[`D-SPS5`](#D-SPS5) | **Designer's decision (the owner may overturn this):** Stop `do-it-now` commits inside `read_only` workflow stages across `tillr-drain` and `tillr-run`, matching fork delivery. | 2026-11-28 | Built in `55da75f7`. Enforces read-only stage boundaries consistently across repo and fork deliveries. |
| <a id="D-SPS6"></a>[`D-SPS6`](#D-SPS6) | **Designer's decision (the owner may overturn this):** Reject empty, directory, or glob `write_paths` on repository-writing deliveries (allowing empty only for blockless conflicts editing no `docs/` file); never refuse a candidate for modifying an undeclared unheld file; replace declared claims with the committed diff on commit. | 2026-11-28 | Built in `06a16b8c`. Obeys [Landing principles §1](../design/landing-principles.md#1-a-refusal-must-be-a-verdict) and [§14](../design/landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran). |
| <a id="D-SPS7"></a>[`D-SPS7`](#D-SPS7) | **Designer's decision (the owner may overturn this):** Register `ReasonPathHeld` (`"shared-path-held"`) in `holdrules.Rules` (`Class: "waits on work"`, `Where: "queue"`), surface holder and contended paths in `tillr drain why` and `tillr view waiting`, and exclude parked items with no live run or landing from `livePaths`. | 2026-11-22 | Built in `36b0afd6`, `fccf7ad4`. Obeys [Landing principles §7](../design/landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) and [§13](../design/landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act). |
| <a id="D-SPS8"></a>[`D-SPS8`](#D-SPS8) | **Designer's decision (from operator request, the owner may overturn this):** Mark an unfinished item `Live: true` only while actively moving (`Examining || Examiner != nil` on candidates; active non-ready/non-orphaned pre-candidate work), rank holders by `Live` then `Order`, and mechanically rebase an ungated candidate onto trunk before gating only when trunk modified one of its files since `BaseSHA` (routing hunk conflicts to uncounted `conflictFix` and leaving already-gated candidates to `Trunk.Squash`). | 2026-11-30 | Built in `c80b02fa`, `24130a26` (`candidatePathHolder` hold removed in `f2217ef5`; `movingWork`, holder precedence, and path-filtered `preRebaseRepairedTrunk` retained). Zero extra cost on disjoint trunk landings ([Landing principles §3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once)). |
| <a id="D-SPS9"></a>[`D-SPS9`](#D-SPS9) | **Designer's decision (from operator request, the owner may overturn this):** Extend `reclaimDetachedGateExaminationsWith` to release stranded same-owner candidate `Examining`/`Examiner` claims and unbounded `lanes` leases (including leases left by an earlier ended run of the same item) on the next pass whenever `!isRunActive`, no live `runFace`/worker or detached gate exists, and `!runAwaitsPreservation`. | 2026-11-30 | Built in `c843cfa5`. Eliminates 15-hour `candidate` / `no-lane` wedges without waiting for an `exec` restart or weakening cross-process `OwnerDead` checks. |
