---
title: "Derive design graduation criterion roadmap target from configured roadmaps"
status: accepted
stage: BUILT
stage-since: 2026-12-15
updated: 2026-12-22
tags:
  - tillr
  - item
  - sync
  - roadmap
  - design
summary: "Replaces the hardcoded docs/tillr/roadmap.md path in generated item-graduate-design-<slug> graduation criteria with a pure resolution helper over SyncInput.Roadmaps and .tillr.toml [sync] roadmaps, naming the single configured roadmap path when exactly one is configured and falling back to 'the repository roadmap' when multiple or none are configured."
depends-on:
  - tillr-queue-mirrors-designs.md
  - ../reference/operating-rulings.md
  - ../reference/tillr-consumer-contract.md
vantage:
  status-chip: true

---

# Derive design graduation criterion roadmap target from configured roadmaps

**Status:** Built on `fd76c28b` (2026-12-15) and verified on `3537bed` (2026-12-22). [`D-GCR1`](#D-GCR1) and [`D-GCR2`](#D-GCR2) are implemented by `graduationRoadmapTarget` and its tests; this design and its [companion plan](./graduation-criterion-roadmap-path-plan.md) therefore carry `stage: BUILT`, with zero remaining implementation work. The later catch-all design-graduation-scope question is owned by [`built-design-doc-graduation-scope.md`](./built-design-doc-graduation-scope.md) and does not change this implementation.

> **In short.** When `tillr-item sync` synthesizes a **graduation item** (`item-graduate-design-<slug>`, the queue item that retires a `BUILT` design document into `docs/reference/`), its `c1` criterion names the repository's single configured roadmap path (for example `roadmap.md` or `docs/roadmap.md`) when `[sync] roadmaps` or `SyncInput.Roadmaps` configures one roadmap, and says `the repository roadmap` when zero or multiple roadmaps are configured.

**Why it matters.** Consumer repositories adopt `tillr` with their own document layouts, such as `[sync] roadmaps = ["roadmap.md"]` at the repository root with no `docs/tillr/` directory. Before this change, `planDesignGraduations` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) hardcoded `and update docs/tillr/roadmap.md.` in `c1`, instructing build and docs workers in consumer repositories to edit a file that might not exist and violating the repository-agnostic core rule ([Operating Rulings](../reference/operating-rulings.md) [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)).

**The shape.** One pure helper (`graduationRoadmapTarget(in SyncInput) string`) in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) resolves the effective configured roadmap list from `SyncInput.Roadmaps` (or `.tillr.toml` `[sync] roadmaps` via `settings.Read(in.Root)` when `SyncInput.Roadmaps` is empty), normalizes and deduplicates paths, returns the single path when `len == 1`, and returns `"the repository roadmap"` when `len == 0` or `len > 1`.

**Cost.** Zero schema migrations, zero CLI flag changes, and zero changes to existing in-flight store items. Unscoped unit-test callers that pass neither `SyncInput.Roadmaps` nor a `.tillr.toml` `[sync] roadmaps` list now receive `"and update the repository roadmap."` instead of `"and update docs/tillr/roadmap.md."`.

**Start at [Section 2](#2-configured-roadmap-resolution-for-graduation-criteria)**: the resolution precedence, why unscoped file discovery is not treated as explicit configuration, and how existing graduation items stay stable.

**Needs your ruling:** None. Standing rulings ([Operating Rulings](../reference/operating-rulings.md) [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), and [Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)) decide the boundary; designer's decisions [`D-GCR1`](#D-GCR1) and [`D-GCR2`](#D-GCR2) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./graduation-criterion-roadmap-path-plan.md) (`gcr1` implementation slice), [Queue mirrors designs](./tillr-queue-mirrors-designs.md) (design-mirror and graduation lifecycle), [Operating rulings](../reference/operating-rulings.md) (language-agnostic core and optional roadmaps), and [the consumer contract](../reference/tillr-consumer-contract.md) (`tillr-item sync` surface).

---

## 1. Diagnosis

Verified on `62dfa95bf495` on 2026-12-09:

1. **Hardcoded tillr-specific path in `planDesignGraduations`.** In [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go), `planDesignGraduations` synthesizes each new `item-graduate-design-<slug>` item with a single criterion `c1`:
   `Graduate <target> into docs/reference/ (or its documented reference target) following system-doc and doc-constellation rules, rewrite inbound links, retire or remove the superseded design doc, and update docs/tillr/roadmap.md.`
   The trailing path `docs/roadmap.md` is hardcoded regardless of `SyncInput.Roadmaps` or `.tillr.toml`.
2. **Configuration already exists on `SyncInput` and `settings.Sync`.** [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) already parses `[sync] roadmaps` from `.tillr.toml` into `cfg.Sync.Roadmaps`, and `ReadRoadmapDocuments` in [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go) populates `SyncInput.Roadmaps` from explicit `--roadmap` CLI flags or `cfg.Sync.Roadmaps`. In the same file (`sync_design.go`), `effectiveDesignDirs(in SyncInput)` already establishes the pattern for direct Go callers that supply `SyncInput.Root` without pre-populating `SyncInput` slice fields from `settings.Read(in.Root)`.
3. **Existing unscoped test pins the hardcoded path.** In [`tools/tillr-item/item/sync_design_test.go`](../../tools/tillr-item/item/sync_design_test.go), `TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent` calls `syncWithIndex` with `SyncInput.Roadmaps == nil` and `SyncInput.Root == ""` (while passing `docs/roadmap.md` in `Documents`) and asserts `strings.Contains(crit, "docs/tillr/roadmap.md")`.

---

## 2. Configured roadmap resolution for graduation criteria

### 2.1 Pure resolution rule (`D-GCR1`)

Add a pure helper `graduationRoadmapTarget(in SyncInput) string` (paired with `configuredRoadmaps(in SyncInput) []string`) in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go):

1. **Source precedence.**
   - If `len(in.Roadmaps) > 0`, read candidate paths from `in.Roadmaps` (explicit CLI `--roadmap` flags or pre-loaded `ReadRoadmapDocuments` output win over `.tillr.toml`).
   - Otherwise, if `in.Root != ""`, call `settings.Read(in.Root)`. When `err == nil`, read candidate paths from `cfg.Sync.Roadmaps`. When `settings.Read` returns an error or `in.Root == ""`, treat the configured list as empty (`nil`).
2. **Normalization and deduplication.**
   - For each candidate path `raw`, trim surrounding whitespace. Skip empty strings.
   - Normalize to a clean forward-slash repository-relative path via `filepath.ToSlash(filepath.Clean(trimmed))`, stripping any leading `"./"` produced or left by cleaning and skipping `"."`.
   - Deduplicate normalized paths while preserving first-seen order (matching `ReadRoadmapDocuments` in [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go), so `--roadmap roadmap.md --roadmap ./roadmap.md` counts as one configured roadmap: `"roadmap.md"`).
3. **Target selection.**
   - **Single configured roadmap (`len(unique) == 1`):** return `unique[0]` (for example `"roadmap.md"` or `"docs/tillr/roadmap.md"`).
   - **Multiple or unspecified roadmaps (`len(unique) == 0` or `len(unique) > 1`):** return `"the repository roadmap"`.
4. **Criterion interpolation.**
   - Pass `roadmapTarget := graduationRoadmapTarget(in)` from `planDesignMirror` into `planDesignGraduations`, formatting `c1` as:
     `fmt.Sprintf("Graduate %s into docs/reference/ (or its documented reference target) following system-doc and doc-constellation rules, rewrite inbound links, retire or remove the superseded design doc, and update %s.", target, roadmapTarget)`

### 2.2 Why unscoped file discovery is not explicit configuration (`D-GCR1`)

When `len(in.Roadmaps) == 0` and `.tillr.toml` does not set `[sync] roadmaps`, `collectRoutedDesigns` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) scans `in.Documents` for any file matching `docs/**/roadmap.md` and records matches in `rd.mirroredRoadmaps`.

`graduationRoadmapTarget` deliberately checks explicit configuration (`SyncInput.Roadmaps` and `[sync] roadmaps`) rather than `rd.mirroredRoadmaps`:

- Unscoped discovery only matches `docs/**/roadmap.md` and misses root-level roadmaps such as `roadmap.md`, whereas `[sync] roadmaps` supports arbitrary repository-relative paths.
- A repository with no `[sync] roadmaps` setting may hold incidental or sub-component `docs/<subproject>/roadmap.md` files alongside unrouted `BUILT` designs (`graduationCandidates` scans all `in.Documents` on an unscoped sync, not only `rd.routedList`). Naming `"the repository roadmap"` when no explicit roadmap is configured avoids guessing which file owns graduation updates and matches the contract for unspecified roadmaps.

### 2.3 Existing store items and idempotency (`D-GCR2`)

`planDesignGraduations` checks whether an item with `gradID` (`item-graduate-<designSlug>`) already exists in the store:

- If the graduation item already exists and is not `done` or `closed`, `planDesignGraduations` appends `gradID` to `out.unchanged` and does **not** rewrite stored criteria (`D-GCR2`). Keeping existing unfinished graduation items untouched preserves criterion-hash stability for any active worker run or recorded verifier verdict on that item.
- Newly created graduation items (and graduation items recreated on a fresh `.tillr/state.db` or after an earlier graduation item closed while the design remained `stage: BUILT`) receive the `c1` text derived from `graduationRoadmapTarget(in)`.

---

## 3. State ownership, concurrency, and invariants

- **Pure core vs. effectful shell:** Path normalization, deduplication, and single-vs-fallback label selection are pure functions of `[]string`; only the fallback read of `.tillr.toml` (`settings.Read(in.Root)` when `len(in.Roadmaps) == 0 && in.Root != ""`) touches the filesystem read-only during sync planning before the store write transaction commits.
- **One writer and concurrency:** `Sync` in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) remains the sole writer of `item-graduate-*` definitions inside its SQLite `WriteTx`; `graduationRoadmapTarget` mutates no package global or store state.
- **Degenerate inputs:**
  - `in.Roadmaps` nil or empty and `in.Root == ""` (in-memory unit tests): returns `"the repository roadmap"`.
  - `in.Roadmaps` containing only whitespace or `"."` entries: normalizes to zero paths and returns `"the repository roadmap"`.
  - Duplicate entries (`[]string{"roadmap.md", "./roadmap.md"}`): deduplicates to `["roadmap.md"]` and returns `"roadmap.md"`.
  - Unreadable or missing `.tillr.toml` at `in.Root`: `settings.Read` returns zero `Sync.Roadmaps` (when missing) or an error (ignored for fallback), returning `"the repository roadmap"`.
- **Forbidden behaviors:**
  - Never hardcode `docs/roadmap.md` in `tools/tillr-item/item/sync_design.go` (or its synced pack mirror).
  - Never mutate the stored criteria of an already-open `item-graduate-*` row during an ordinary idempotent sync pass.
- **Observable done state:**
  - `rg 'docs/tillr/roadmap\.md' tools/tillr-item/item/sync_design.go` returns nothing.
  - Generating an `item-graduate-design-<slug>` item with a single configured roadmap `roadmap.md` (via `SyncInput.Roadmaps` or `.tillr.toml` `[sync] roadmaps`) produces `c1` ending in `and update roadmap.md.`.
  - Generating an `item-graduate-design-<slug>` item with `docs/roadmap.md` configured (such as this repository's `.tillr.toml`) produces `c1` ending in `and update docs/tillr/roadmap.md.`.
  - Generating an `item-graduate-design-<slug>` item with two or more configured roadmaps, or with no configured roadmaps, produces `c1` ending in `and update the repository roadmap.`.

---

## Decision Ledger

`D-GCR1` and `D-GCR2` below are **designer's decisions** (not owner rulings; the owner may overturn either entry). Both are built on `HEAD`.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-GCR1"></a>`D-GCR1` | **Resolve the graduation criterion roadmap label from explicit `SyncInput.Roadmaps` or `.tillr.toml` `[sync] roadmaps`, falling back to `"the repository roadmap"`.** Clean and deduplicate configured paths; return the single path when `len == 1`, and `"the repository roadmap"` when `len == 0` or `len > 1`. Do not infer a single configured roadmap from unscoped `docs/**/roadmap.md` file discovery. | Designer (from Flapboard ``, reported by `project:seatbench/agent`), 2026-12-09 | Removes tillr-specific path coupling from `tillr-item` ([Operating Rulings Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)), supports root-level consumer roadmaps like `roadmap.md`, and gives deterministic fallback text when roadmaps are multiple or unspecified ([Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)). |
| <a id="D-GCR2"></a>`D-GCR2` | **Apply derived criterion text on graduation item creation without rewriting existing open `item-graduate-*` rows.** Keep `planDesignGraduations`'s `out.unchanged` behavior for already-existing unfinished graduation items. | Designer (from Flapboard ``), 2026-12-09 | Preserves criterion-hash stability for any active run or recorded verdict on an existing graduation item while ensuring fresh syncs and ephemeral-store rebuilds always emit the configured path. |
| <a id="OQ-BDG1"></a>[`OQ-BDG1`](#OQ-BDG1) | **Withdrawn from this design and superseded by the same question in [`built-design-doc-graduation-scope.md`](./built-design-doc-graduation-scope.md#OQ-BDG1).** The unrelated catch-all graduation-scope decision now owns the question independently of the completed roadmap-target mechanics. | Designer, 2026-12-22 | [Completed scope handoff](./built-design-doc-graduation-scope.md#3-decision-and-open-question) |

---
