---
title: "Derive design graduation criterion roadmap target from configured roadmaps: implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-22
planning-actions: none
depends-on:
  - graduation-criterion-roadmap-path.md
summary: "Built on fd76c28b: graduation criteria derive their roadmap target from SyncInput.Roadmaps or .tillr.toml [sync] roadmaps, use the repository-roadmap fallback for zero or multiple configured paths, and preserve existing open graduation items. Targeted tests and pack mirrors are complete; zero tasks remain."
---

# Derive design graduation criterion roadmap target from configured roadmaps: implementation plan

**Design:** [`graduation-criterion-roadmap-path.md`](./graduation-criterion-roadmap-path.md)
**Tree verified at:** `3537bed` (2026-12-22)

The implementation specified by [`D-GCR1`](./graduation-criterion-roadmap-path.md#D-GCR1) and [`D-GCR2`](./graduation-criterion-roadmap-path.md#D-GCR2) landed in `fd76c28b` on 2026-12-15. Both this plan and its parent design are `stage: BUILT`; zero implementation tasks remain.

## Completion evidence on `fd76c28b`

- `graduationRoadmapTarget` and `configuredRoadmaps` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go) resolve explicit `SyncInput.Roadmaps` before the `.tillr.toml` `[sync] roadmaps` fallback, normalize and deduplicate repository-relative paths, return one configured path, and otherwise return `the repository roadmap`.
- `planDesignGraduations` receives the derived target and uses it only when creating a new graduation item. Its existing-item branch retains `out.unchanged`, so active stored criteria remain stable.
- `TestGraduationCriterionRoadmapTarget` in [`sync_design_test.go`](../../tools/tillr-item/item/sync_design_test.go) covers explicit and configured custom single roadmaps, `docs/tillr/roadmap.md`, duplicate normalization, multiple roadmaps, and no configured roadmap.
- The implementation commit updates both the source module and its derived `yolo-packs/tillr/` mirror; `TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent` also pins the existing-item idempotency contract.

## Tasks

None. Task `gcr1` landed as `fd76c28b`; no planned build work remains.
