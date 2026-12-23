---
title: "Remove hardcoded Principle-Zero roadmap fallback: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-23
planning-actions: none
tags:
  - tillr
  - tillr-drain
  - principle-zero
  - roadmap
  - plan
summary: "One coupled build slice removes the implicit docs/tillr/roadmap.md fallback from Principle-Zero boundary and intake behavior, updates configured and unconfigured roadmap tests, and preserves pack-mirror parity."
depends-on:
  - principle-zero-optional-roadmaps.md
vantage:
  status-chip: true
---

# Implementation plan: remove hardcoded Principle-Zero roadmap fallback

**Design:** [`principle-zero-optional-roadmaps.md`](./principle-zero-optional-roadmaps.md)
**Tree surveyed at:** `1dcd7a99d028f0b8c12302f1cc2e4d5bfbb3aa54` (2026-12-23), rechecked on `70b56cf34223318ae94fe0cbd1fbd506d821879c`

**Delivery boundary:** This plan-only item authors and accepts the companion plan; it does not implement the build task below. The implementation is a separate delivery that must satisfy the task's criteria and produce its own commit.

The design is decided and has no open questions. This plan implements
[`D-PZOR1`](./principle-zero-optional-roadmaps.md#D-PZOR1) and
[`D-PZOR2`](./principle-zero-optional-roadmaps.md#D-PZOR2); it deliberately
leaves recursive-deletion sites unchanged under
[`D-PZOR3`](./principle-zero-optional-roadmaps.md#D-PZOR3).

## Map and traps

- **Boundary fallback:** [`tools/tillr-drain/internal/boundary/write_paths.go`](../../tools/tillr-drain/internal/boundary/write_paths.go) currently returns `docs/tillr/roadmap.md` from `PrincipleZeroRoadmaps` when settings are absent or have no roadmaps, and adds that path in `PrincipleZeroWritePaths` when the roadmap slice is empty. The intended empty result is `nil` from `PrincipleZeroRoadmaps`; `PrincipleZeroWritePaths` still always adds `docs/design/` and appends only valid configured roadmap paths.
- **Intake fallback:** [`tools/tillr-drain/internal/docintake/request.go`](../../tools/tillr-drain/internal/docintake/request.go) independently defaults both Principle-Zero prompts to `docs/tillr/roadmap.md` and makes `ValidateRequestWithRoadmaps` manufacture that same path before refusing an unattached candidate. Boundary, prompt, and validation behavior must change together so an unconfigured repository is not allowed to write no roadmap but required to attach one anyway.
- **Tests must distinguish configured from absent:** Existing boundary assertions and docintake fixtures in [`write_paths_test.go`](../../tools/tillr-drain/internal/boundary/write_paths_test.go) and [`principle_zero_test.go`](../../tools/tillr-drain/internal/docintake/principle_zero_test.go) currently use the implicit fallback. Keep the configured-roadmap coverage, but make its `.tillr.toml` declaration explicit; add separate unconfigured cases for empty boundary results, roadmap-neutral prompts, and design-only candidate acceptance. Update the drain integration fixture in [`principle_zero_advance_test.go`](../../tools/tillr-drain/drain/principle_zero_advance_test.go) so its roadmap-refusal and block-conflict checks exercise a configured roadmap.
- **Scope and pack parity:** The implementation belongs in `tools/tillr-drain/internal/boundary/`, `tools/tillr-drain/internal/docintake/`, and the named drain integration test. Do not edit unrelated roadmap literals in `tools/tillr-item/item/reconcile.go`, `tools/tillr-drain/internal/contextdag/leaves.go`, or `tools/tillr-drain/drain/sync.go`. Because `tools/tillr-drain` is mirrored, run `just pack-sync` in the build slice and include the corresponding mirror changes in the same commit.

## Tasks

### Task make-roadmaps-optional: Make Principle-Zero roadmaps strictly configuration-driven

Implement [`D-PZOR1`](./principle-zero-optional-roadmaps.md#D-PZOR1) and [`D-PZOR2`](./principle-zero-optional-roadmaps.md#D-PZOR2) as one coupled change in `tools/tillr-drain/internal/boundary/write_paths.go` and `tools/tillr-drain/internal/docintake/request.go`. `PrincipleZeroRoadmaps` must return `nil` for an empty root, settings errors, or an empty configured roadmap list, and otherwise return a defensive copy. `PrincipleZeroWritePaths` must preserve its normalized valid input paths, always add `docs/design/`, and append only valid configured roadmaps without an implicit fallback. Promoted intake task text and landing context must name and require roadmap attachment only when roadmaps are configured; validation must retain the unconditional item-block check but skip roadmap modification and title-attachment refusal when the configured list is empty. Update the existing boundary, docintake, and drain integration tests to make configured-roadmap fixtures explicit and add unconfigured-repository regressions for design-only candidates and roadmap-neutral prompts. Run `just pack-sync` so canonical and mirrored `tools/tillr-drain` changes remain identical.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `PrincipleZeroRoadmaps("")`, failed or absent settings, and empty `[sync] roadmaps` return no roadmap; configured roadmaps are returned as a defensive copy. `PrincipleZeroWritePaths(nil, nil)` returns only `docs/design/`, while configured roadmaps are normalized and appended after the design path.
  - **c2:** With no configured roadmaps, `PromotedFeatureRequestTask` and `PromotedRequestLandingContext` instruct the promoted design/landing path using the design document and companion plan without naming `docs/tillr/roadmap.md` or requiring a roadmap edit. `ValidateRequestWithRoadmaps` accepts an otherwise valid design-only candidate without `RequestRoadmapRefusal`, while still refusing forbidden item-block changes.
  - **c3:** With explicitly configured `[sync] roadmaps`, promoted prompts and landing context retain the configured list, `ValidateRequestWithRoadmaps` continues to require roadmap attachment, and the block-conflict exemption remains intact.
  - **c4:** Focused boundary, docintake, and drain integration tests pass; `rg 'docs/tillr/roadmap\.md' tools/tillr-drain/internal/boundary/write_paths.go tools/tillr-drain/internal/docintake/request.go` returns no matches; and `just pack-sync` leaves the canonical and mirrored trees synchronized.
