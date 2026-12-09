---
title: "Derive design graduation criterion roadmap target from configured roadmaps: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-09
planning-actions: none
depends-on:
  - graduation-criterion-roadmap-path.md
summary: "Surveyed at commit 62dfa95bf495: replaces hardcoded docs/tillr/roadmap.md in tools/tillr-item/item/sync_design.go graduation criteria with graduationRoadmapTarget(SyncInput), updates unit tests in tools/tillr-item/item/sync_design_test.go for custom single, tillr single, and multiple/unspecified roadmaps, and syncs the yolo-packs/tillr mirror in one build task (gcr1) with zero open-question waits."
---

# Derive design graduation criterion roadmap target from configured roadmaps: implementation plan

**Design:** [`graduation-criterion-roadmap-path.md`](./graduation-criterion-roadmap-path.md)
**Tree surveyed at:** `62dfa95bf495` (2026-12-09)

**Precedence:** [`graduation-criterion-roadmap-path.md`](./graduation-criterion-roadmap-path.md) governs semantics; this companion plan grounds file locations, helpers, and traps at `62dfa95bf495`. All decisions ([`D-GCR1`](./graduation-criterion-roadmap-path.md#D-GCR1) and [`D-GCR2`](./graduation-criterion-roadmap-path.md#D-GCR2)) are designer's engineering decisions (from Flapboard ticket `TILLR-4-sync-design-hardcoded-roadmap-path` and standing [Operating Rulings](../reference/operating-rulings.md) [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), and [Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)), which the owner may overturn. Task `gcr1` waits on zero open questions.

## Ground truth on HEAD (`62dfa95bf495`)

- **Hardcoded graduation criterion:** `planDesignGraduations` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) constructs `c1` for `item-graduate-design-<slug>` with the literal suffix `and update docs/tillr/roadmap.md.`.
- **Settings fallback pattern in the same file:** `effectiveDesignDirs(in SyncInput)` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) checks `in.DesignDirs` first and falls back to `settings.Read(in.Root)` when `in.Root != ""`, using [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (already imported in `sync_design.go`).
- **Path deduplication precedent:** `ReadRoadmapDocuments` in [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go) cleans paths via `filepath.ToSlash(filepath.Clean(p))` and deduplicates them in order before populating `SyncInput.Roadmaps`.
- **Existing test assertion:** `TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent` in [`tools/tillr-item/item/sync_design_test.go`](../../tools/tillr-item/item/sync_design_test.go) runs `syncWithIndex` with `SyncInput.Roadmaps == nil` and `SyncInput.Root == ""` and asserts `strings.Contains(crit, "docs/tillr/roadmap.md")`.

## Map and traps

- **Files to edit and mirror:**
  - [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) (`graduationRoadmapTarget`, `planDesignMirror`, `planDesignGraduations`)
  - [`tools/tillr-item/item/sync_design_test.go`](../../tools/tillr-item/item/sync_design_test.go) (update `TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent` and add matrix coverage for custom single `roadmap.md`, `.tillr.toml` `[sync] roadmaps`, `docs/tillr/roadmap.md`, and multiple/unspecified roadmaps)
  - [`yolo-packs/tillr/files/local/share/tillr/tillr-item/item/sync_design.go`](../../yolo-packs/tillr/files/local/share/tillr/tillr-item/item/sync_design.go) and [`yolo-packs/tillr/files/local/share/tillr/tillr-item/item/sync_design_test.go`](../../yolo-packs/tillr/files/local/share/tillr/tillr-item/item/sync_design_test.go) (derived via `just pack-sync`; never hand-edit)
- **Trap 1 (existing unscoped test assertion):** In `TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent`, `syncWithIndex` sets neither `SyncInput.Roadmaps` nor `SyncInput.Root`. Under [`D-GCR1`](./graduation-criterion-roadmap-path.md#D-GCR1), that unscoped call has no configured roadmap and produces `"and update the repository roadmap."`. Update that assertion in `TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent` to check `"and update the repository roadmap."` (and add dedicated cases proving `"and update roadmap.md."` and `"and update docs/tillr/roadmap.md."` when configured).
- **Trap 2 (scoped sync routing from a root-level `roadmap.md`):** When `len(in.Roadmaps) > 0`, `planDesignMirror` treats the sync as scoped (`scoped := len(in.Roadmaps) > 0`), so `graduationCandidates` inspects `rd.routedList` (designs linked from the selected roadmap). In `collectRoutedDesigns`, relative Markdown links resolve against `filepath.Dir(doc.Path)` and only targets starting with `"docs/"` are collected (`!strings.HasPrefix(target, "docs/")`). Therefore, in a test where the roadmap document is at repo root (`Path: "roadmap.md"`), link the built design as `[Built](docs/design/built.md)` (not `[Built](design/built.md)`).
- **Trap 3 (formatting and pack mirror):** Run `just format` after staging changes and then run `just pack-sync` before committing so the pack copy under `yolo-packs/tillr/` matches byte-for-byte.

## Tasks

### Task gcr1: Derive graduation criterion roadmap target from configured roadmaps

Add `graduationRoadmapTarget(in SyncInput) string` in `tools/tillr-item/item/sync_design.go` ([Section 2.1](./graduation-criterion-roadmap-path.md#21-pure-resolution-rule-d-gcr1), [`D-GCR1`](./graduation-criterion-roadmap-path.md#D-GCR1)) resolving `SyncInput.Roadmaps` (or `settings.Read(in.Root).Sync.Roadmaps` when `len(in.Roadmaps) == 0 && in.Root != ""`), normalizing and deduplicating non-empty paths with `filepath.ToSlash(filepath.Clean(...))`, returning the single path when `len == 1`, and returning `"the repository roadmap"` when `len == 0` or `len > 1`. Thread the resolved target from `planDesignMirror` into `planDesignGraduations` in place of the hardcoded `docs/tillr/roadmap.md` suffix while leaving existing open `item-graduate-*` items unchanged ([Section 2.3](./graduation-criterion-roadmap-path.md#23-existing-store-items-and-idempotency-d-gcr2), [`D-GCR2`](./graduation-criterion-roadmap-path.md#D-GCR2)). Update `TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent` and add unit tests in `tools/tillr-item/item/sync_design_test.go` covering a custom single roadmap (`roadmap.md` via `SyncInput.Roadmaps` and via `.tillr.toml` `[sync] roadmaps`), `docs/tillr/roadmap.md`, duplicate single-path entries, multiple configured roadmaps, and unspecified roadmaps. Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test -timeout 60s ./item -run 'TestSyncMirrorsBuiltDesignToGraduation|TestGraduationCriterionRoadmap'`
- **Criteria:**
  - **c1:** Generated `item-graduate-design-<slug>` items in `tools/tillr-item/item/sync_design.go` name the repository's configured roadmap path (from `SyncInput.Roadmaps` or `.tillr.toml` `[sync] roadmaps`, cleaned and deduplicated) when a single roadmap is configured, and say `the repository roadmap` when multiple or no explicit roadmaps are configured, with zero hardcoded `docs/tillr/roadmap.md` literals remaining in `sync_design.go` and existing open `item-graduate-*` items left unchanged on repeat syncs.
  - **c2:** Unit tests in `tools/tillr-item/item/sync_design_test.go` verify graduation `c1` criterion text for a custom single roadmap (`roadmap.md` via `SyncInput.Roadmaps` and via `.tillr.toml` `[sync] roadmaps`), for `docs/tillr/roadmap.md`, for duplicate entries normalizing to one roadmap, for multiple configured roadmaps, and for unspecified roadmaps.
  - **c3:** `just format` and `just pack-sync` leave `yolo-packs/tillr/files/local/share/tillr/tillr-item/item/sync_design.go` and `sync_design_test.go` in sync with `tools/tillr-item/item/`, and targeted `go -C tools/tillr-item test -timeout 60s ./item` tests pass.
