---
title: "Remove hardcoded docs/tillr/roadmap.md fallback from Principle-Zero boundary and intake checks"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - tillr-drain
  - principle-zero
  - boundary
  - roadmap
  - design
summary: "Removes the hardcoded docs/tillr/roadmap.md fallback from PrincipleZeroRoadmaps, PrincipleZeroWritePaths, PromotedFeatureRequestTask, PromotedRequestLandingContext, and ValidateRequestWithRoadmaps so Principle-Zero promotion honors configured [sync] roadmaps when present and treats roadmaps as strictly optional when unconfigured."
depends-on:
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Remove hardcoded `docs/tillr/roadmap.md` fallback from Principle-Zero boundary and intake checks

**Status:** 2026-12-22. Decided; not built (verified on `3537bed9`). [`D-PZOR1`](#D-PZOR1) through [`D-PZOR3`](#D-PZOR3) in the [Decision Ledger](#4-decision-ledger) are the designer's decisions, made in answer to a conflict on a filed request, and the owner may overturn any of them. No new owner ruling is introduced here; standing owner rulings in [Operating rulings](../reference/operating-rulings.md) ([Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), and [Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)) settle the unconfigured-repository boundary.

> **In short.** When `.tillr.toml` configures `[sync] roadmaps`, Principle-Zero promotion already reads those paths. When `[sync] roadmaps` is absent or empty, `PrincipleZeroRoadmaps`, `PrincipleZeroWritePaths`, `PromotedFeatureRequestTask`, `PromotedRequestLandingContext`, and `ValidateRequestWithRoadmaps` still fall back to `"docs/tillr/roadmap.md"`. Removing that fallback aligns Principle-Zero promotion with optional roadmaps: unconfigured repositories widen promoted design runs to `docs/design/` only and skip the roadmap-attachment refusal.

**Why it matters.** Consumer repositories adopt `tillr` with their own roadmap paths (or no roadmap at all), and even this repository configures `roadmaps = ["docs/roadmap.md"]` in [`.tillr.toml`](../../.tillr.toml) (`test ! -e docs/tillr/roadmap.md` exits `0` on `3537bed9`). Keeping a silent fallback to a retired `tillr`-specific path violates the repository-agnostic core rule ([Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)) and optional-roadmap policy ([Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)).

**Needs your ruling:** None. Under [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing rulings already exclude keeping a hardcoded repository-specific fallback, and file-path write fences cannot carry prose labels such as `"the repository roadmap"`.

---

## 1. Diagnosis

Verified on `3537bed9` on 2026-12-22:

1. **Hardcoded fallback in boundary helpers.** In [`tools/tillr-drain/internal/boundary/write_paths.go`](../../tools/tillr-drain/internal/boundary/write_paths.go) (introduced in `de284f08`):
   - `PrincipleZeroRoadmaps(root string) []string` returns `[]string{"docs/tillr/roadmap.md"}` when `root == ""`, when `settings.Read(root)` returns an error, or when `len(cfg.Sync.Roadmaps) == 0`.
   - `PrincipleZeroWritePaths(paths, roadmaps []string) []string` adds `"docs/design/"` and, when `len(roadmaps) == 0`, calls `add("docs/tillr/roadmap.md")`.
   - Callers pass these paths into promoted workflow write fences through `ApplyPrincipleZeroOnClassify`, `PlanDeliveryWithPrincipleZero`, and `withPrincipleZeroDesignScope` in [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go), `(*Loop).applyPrincipleZeroOnClassify` in [`tools/tillr-drain/drain/boundary_bridge.go`](../../tools/tillr-drain/drain/boundary_bridge.go), and `Plan` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go).
2. **Paired hardcoded fallback in docintake prompts and candidate validation.** In [`tools/tillr-drain/internal/docintake/request.go`](../../tools/tillr-drain/internal/docintake/request.go):
   - `PromotedFeatureRequestTask` and `PromotedRequestLandingContext` default `roadmapList` to `"docs/tillr/roadmap.md"` when `len(roadmaps) == 0`.
   - `ValidateRequestWithRoadmaps` sets `roadmaps = []string{"docs/tillr/roadmap.md"}` when `requireRoadmap && baseSHA != headSHA && len(roadmaps) == 0`, refusing candidates with `RequestRoadmapRefusal` (`request-roadmap-missing`) unless `docs/tillr/roadmap.md` is modified or already names the request title.
   - `RequestTaskForStaged` and `requestPromotionState` both read `cfg.Sync.Roadmaps` via `settings.Read(root)`, so an unconfigured repository passes an empty slice into all three functions.
3. **Existing tests pin the fallback.**
   - `TestPrincipleZeroRoadmaps` and `TestPrincipleZeroWritePaths` in [`tools/tillr-drain/internal/boundary/write_paths_test.go`](../../tools/tillr-drain/internal/boundary/write_paths_test.go) assert the `"docs/tillr/roadmap.md"` default.
   - `TestRequestTaskForStagedAndValidateRoadmapAttachment` and `TestValidateRequestRoadmapMatchesExistingMilestone` in [`tools/tillr-drain/internal/docintake/principle_zero_test.go`](../../tools/tillr-drain/internal/docintake/principle_zero_test.go) create `docs/tillr/roadmap.md` without writing `.tillr.toml`.
   - `TestValidateRequestSkipsRoadmapForBlockConflictDesignStep` in [`tools/tillr-drain/drain/principle_zero_advance_test.go`](../../tools/tillr-drain/drain/principle_zero_advance_test.go) relies on `generatedFixture` ([`tools/tillr-drain/drain/generated_routing_test.go`](../../tools/tillr-drain/drain/generated_routing_test.go)), which writes no `.tillr.toml` `[sync] roadmaps` entry.
4. **No prior design decision covered the unconfigured Principle-Zero case.** `git grep -E 'PrincipleZeroRoadmaps|PrincipleZeroWritePaths' 3537bed9 -- docs` returns nothing. [`docs/reference/graduation-criterion-roadmap-path.md`](../reference/graduation-criterion-roadmap-path.md) settles only human-readable graduation criterion text in `tools/tillr-item/item/sync_design.go`.

---

## 2. The contract

### 2.1 Boundary helpers (`D-PZOR1`)

Update [`tools/tillr-drain/internal/boundary/write_paths.go`](../../tools/tillr-drain/internal/boundary/write_paths.go):

- **`PrincipleZeroRoadmaps(root string) []string`:**
  - When `root == ""`, return `nil`.
  - Read repository settings via `settings.Read(root)`. When `err != nil` or `len(cfg.Sync.Roadmaps) == 0`, return `nil`.
  - Otherwise return a defensive copy of `cfg.Sync.Roadmaps`.
- **`PrincipleZeroWritePaths(paths, roadmaps []string) []string`:**
  - Preserve normalized valid entries from `paths` and always add `"docs/design/"`.
  - Add every normalized valid entry in `roadmaps`.
  - When `len(roadmaps) == 0`, add no roadmap path. Never fall back to `"docs/tillr/roadmap.md"`.

**Rejected:** keeping `"docs/tillr/roadmap.md"` as a default path. It hardcodes a retired `tillr`-specific layout that does not exist in consumer repositories (or in this repository) and contradicts [Operating Rulings Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) and [Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional).

**Rejected:** substituting a prose string such as `"the repository roadmap"` (the fallback used by `graduationRoadmapTarget` in [`docs/reference/graduation-criterion-roadmap-path.md`](../reference/graduation-criterion-roadmap-path.md)). `PrincipleZeroRoadmaps` and `PrincipleZeroWritePaths` populate `WorkflowStage.WriteScope.Paths`, which enforces repository-relative file paths rather than prose descriptions.

### 2.2 Paired docintake prompts and candidate validation (`D-PZOR2`)

Updating `boundary` alone while leaving `docintake` with a `"docs/tillr/roadmap.md"` default would create a catch-22 in unconfigured repositories: `WriteScope.Paths` would omit `docs/tillr/roadmap.md` while `ValidateRequestWithRoadmaps` would refuse any candidate that did not edit `docs/tillr/roadmap.md`. Update [`tools/tillr-drain/internal/docintake/request.go`](../../tools/tillr-drain/internal/docintake/request.go) in lockstep:

- **`ValidateRequestWithRoadmaps`:** when `requireRoadmap && baseSHA != headSHA`, run the roadmap-modification and `roadmapAttachesTitle` check only when `len(roadmaps) > 0`. When `len(roadmaps) == 0`, skip the roadmap-attachment refusal because roadmaps are strictly optional when `[sync] roadmaps` is unconfigured ([Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)). The item-block check across modified `.md` files remains unconditional.
- **`PromotedFeatureRequestTask`:** when `len(roadmaps) > 0`, retain the roadmap-attachment instruction naming `strings.Join(roadmaps, ", ")`. When `len(roadmaps) == 0`, instruct the design seat to create or link the design document (`docs/design/<slug>.md` with YAML frontmatter) and companion build plan (`docs/design/<slug>-plan.md`) without requiring a roadmap edit or naming `docs/tillr/roadmap.md`.
- **`PromotedRequestLandingContext`:** when `len(roadmaps) > 0`, retain the configured roadmap list and `ValidateRequestForCandidate` requirement. When `len(roadmaps) == 0`, instruct the landing reviewer to judge `c1` and the diff against the design document and companion build plan deliverable without naming `docs/tillr/roadmap.md` or requiring a roadmap edit.

### 2.3 Recursive deletion audit outside lane/item worktree removal (`D-PZOR3`)

Checked on `3537bed9` on 2026-12-22:

- **Named lane/item worktree removal case:** `RemoveEndedDirContext` in [`tools/tillr-drain/internal/lanepool/ended_item_lane.go`](../../tools/tillr-drain/internal/lanepool/ended_item_lane.go) (landed in `b4ef2a32`) already performs a context-checked postorder walk for ended lane/item directories in `tools/tillr-drain`.
- **Remaining non-test `tools/` inventory:** scanning non-test source under `tools/` on `3537bed9` with `rg -l --glob '!**/*_test.go' --glob '!**/testdata/**' 'os\.RemoveAll|rm -rf|"worktree", "remove"' tools | wc -l` returns `89` files (`rg -n` with the same pattern and globs returns `171` matching lines), and `rg -n --glob '!**/*_test.go' --glob '!**/testdata/**' 'RemoveAllForce|removeAllForce|RemoveEndedDir\(' tools | wc -l` returns `27` matching lines across all non-test `tools/` packages (including both `tools/tillr-drain` lane/item cleanup and sites outside it).
- **No concrete stall established in the tree:** while those sites run synchronously (and several replay, heavy-check, and trace cleanups such as `replayTask` in [`tools/tillr-trace/eval.go`](../../tools/tillr-trace/eval.go), `detachedWorktreeAt` and `clearAbandonedReplays` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), `cleanupOrphanedReplayWorktrees` in [`tools/tillr-drain/drain/base_replay_events.go`](../../tools/tillr-drain/drain/base_replay_events.go), `Pool` slot teardown in [`tools/tillr-drain/internal/detachedpool/pool.go`](../../tools/tillr-drain/internal/detachedpool/pool.go), and `finishHeavyCleanupGuard` in [`tools/tillr-drain/heavyrun/heavy_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_supervisor.go) invoke `git worktree remove` without a bounded context), static source inspection establishes no concrete stall outside lane/item worktree removal. Do not modify recursive deletion sites speculatively under this request; file any future measured stall with concrete runtime evidence against its specific site.

---

## 3. Verification and scope

- **Boundary unit tests ([`tools/tillr-drain/internal/boundary/write_paths_test.go`](../../tools/tillr-drain/internal/boundary/write_paths_test.go)):**
  - `TestPrincipleZeroRoadmaps` verifies configured `[sync] roadmaps` are returned intact and that `PrincipleZeroRoadmaps("")` and `PrincipleZeroRoadmaps(t.TempDir())` (no `.tillr.toml` or empty `[sync] roadmaps`) return empty/nil with no `"docs/tillr/roadmap.md"` fallback.
  - `TestPrincipleZeroWritePaths` verifies `PrincipleZeroWritePaths(nil, nil)` returns `[]string{"docs/design/"}` and configured roadmaps are appended after `"docs/design/"`.
- **Docintake unit tests ([`tools/tillr-drain/internal/docintake/principle_zero_test.go`](../../tools/tillr-drain/internal/docintake/principle_zero_test.go)):**
  - Update `TestRequestTaskForStagedAndValidateRoadmapAttachment` and `TestValidateRequestRoadmapMatchesExistingMilestone` to write `.tillr.toml` `[sync] roadmaps` for their configured-roadmap assertions (exercising configured paths rather than an implicit `docs/tillr/roadmap.md` default).
  - Add unconfigured-repository tests verifying that when `.tillr.toml` has no `[sync] roadmaps`, `PromotedFeatureRequestTask` and `PromotedRequestLandingContext` never mention `docs/tillr/roadmap.md`, and `ValidateRequestForCandidate` / `ValidateRequestWithRoadmaps` accept a design-only candidate without returning `RequestRoadmapRefusal`.
- **Drain integration test ([`tools/tillr-drain/drain/principle_zero_advance_test.go`](../../tools/tillr-drain/drain/principle_zero_advance_test.go)):**
  - Update `TestValidateRequestSkipsRoadmapForBlockConflictDesignStep` to configure `[sync] roadmaps` in `.tillr.toml` so the non-conflict `RequestRoadmapRefusal` check and `BlockConflict` exemption both run against an explicitly configured roadmap.
- **Pack mirror sync:** run `just pack-sync` so mirrored `tools/tillr-drain/` files under `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` stay identical to source.
- **Observable done check:** `rg 'docs/tillr/roadmap\.md' tools/tillr-drain/internal/boundary/write_paths.go tools/tillr-drain/internal/docintake/request.go` returns nothing.
- **Out of scope:** unrelated roadmap literals outside Principle-Zero promotion (`tools/tillr-item/item/reconcile.go`, `tools/tillr-drain/internal/contextdag/leaves.go`, and `tools/tillr-drain/drain/sync.go`), and speculative edits to non-stalling recursive deletion sites.

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-PZOR1"></a>`D-PZOR1` | **Designer's decision, answering a conflict on a filed request; the owner may overturn it.** `PrincipleZeroRoadmaps` returns `nil` when `root == ""`, settings fail to read, or `[sync] roadmaps` is empty; `PrincipleZeroWritePaths` adds `"docs/design/"` plus configured `roadmaps` only, with no `"docs/tillr/roadmap.md"` fallback. **Rejected:** keeping `"docs/tillr/roadmap.md"`; returning prose `"the repository roadmap"` in a file-path write scope. | 2026-12-22, designer | Applies [Operating Rulings Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) (repository-agnostic core) and [Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) (roadmaps optional when unconfigured) while keeping `WriteScope.Paths` strictly file paths. |
| <a id="D-PZOR2"></a>`D-PZOR2` | **Designer's decision, answering a conflict on a filed request; the owner may overturn it.** Align `ValidateRequestWithRoadmaps`, `PromotedFeatureRequestTask`, and `PromotedRequestLandingContext` in `tools/tillr-drain/internal/docintake/request.go` with `D-PZOR1`: when `len(roadmaps) == 0`, skip the roadmap-attachment refusal and omit `docs/tillr/roadmap.md` from promoted design-turn prompts and landing context. | 2026-12-22, designer | Prevents a write-scope vs. validation catch-22 in repositories with no configured `[sync] roadmaps`. |
| <a id="D-PZOR3"></a>`D-PZOR3` | **Designer's decision, answering a conflict on a filed request; the owner may overturn it.** Make no speculative edits to recursive deletion sites outside `tools/tillr-drain` lane/item worktree removal under this request, because the non-test `tools/` audit on `3537bed9` establishes no concrete stall outside the already context-aware `RemoveEndedDirContext` path. | 2026-12-22, designer | Honors the request's own evidence condition ("Find whether any exists; if none does, close with that evidence") and avoids unverified churn across 89 matching files. |
