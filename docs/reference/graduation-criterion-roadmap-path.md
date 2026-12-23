---
title: "Design graduation criterion roadmap target resolution"
status: accepted
stage: CURRENT
verified: 2026-12-23
verified_commit: e85a0630ea48051cf7caed8ffbd426562dc9bccc
covers:
  - tools/tillr-item/item/sync_design.go
  - tools/tillr-item/item/sync_design_test.go
  - tools/tillr-item/item/sync_scope.go
  - tools/tillr/settings/settings.go
tags:
  - tillr
  - item
  - sync
  - roadmap
  - reference
summary: "How tillr-item sync derives the roadmap label in generated item-graduate-design-<slug> c1 criteria from SyncInput.Roadmaps or .tillr.toml [sync] roadmaps, naming the single configured path when len == 1, falling back to 'the repository roadmap' when zero or multiple roadmaps are configured, and leaving existing open graduation items unchanged."
vantage:
  status-chip: true
---

# Design graduation criterion roadmap target resolution

**Status:** Verified 2026-12-23 against `e85a0630ea48051cf7caed8ffbd426562dc9bccc`. Built on `main` in `fd76c28b43cc9d6a852988f64ccbe20f5c6882e2`. Designer's decisions [`D-GCR1`](#D-GCR1) and [`D-GCR2`](#D-GCR2) (from the consumer report by `project:seatbench/agent`; open to owner overturn) are preserved in [Why it's this way](#why-its-this-way).

When `tillr-item sync` synthesizes a **graduation item** (`item-graduate-<designSlug>`, the `design`-seat queue item that retires a `stage: BUILT` design document into `docs/reference/`), its `c1` criterion derives the trailing roadmap target from explicit roadmap configuration rather than hardcoding a `tillr`-specific path. When exactly one roadmap path is configured (such as `roadmap.md` or `docs/roadmap.md`), `c1` names that path; when zero or multiple roadmaps are configured, `c1` says `the repository roadmap`.

| Component | Lives in |
| :--- | :--- |
| Pure roadmap-target resolution (`configuredRoadmaps`, `graduationRoadmapTarget`) and graduation item synthesis (`planDesignMirror`, `planDesignGraduations`) | [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) |
| CLI `--roadmap` and `.tillr.toml` / `.tillr/local.toml` `[sync] roadmaps` reader (`ReadRoadmapDocuments`) | [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go) |
| `.tillr.toml` `[sync]` settings parser (`settings.Read`, `settings.Sync.Roadmaps`) | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) |
| Regression coverage (`TestGraduationCriterionRoadmapTarget`, `TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent`) | [`tools/tillr-item/item/sync_design_test.go`](../../tools/tillr-item/item/sync_design_test.go) |

**Reads with:** [Queue persistence](./tillr-queue-persistence.md) (`tillr item sync`, scoped `--roadmap` reads, and Vantage index integration), [The queue mirrors the designs](../design/tillr-queue-mirrors-designs.md) (design-mirror lifecycle and companion plans), [Operating rulings](./operating-rulings.md) ([Section 2.2](./operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) language-agnostic core and [Section 2.5](./operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) optional roadmaps), and [Consumer contract](./tillr-consumer-contract.md) (stable vs. internal CLI boundaries).

**Terms:**

- **Graduation item (`item-graduate-<designSlug>`):** A `design`-seat queue item synthesized by `planDesignGraduations` (`graduateItemID(target)`) for an eligible `stage: BUILT` design document (`vantage.StageRoleBuilt`) that has zero unanswered questions, no unfinished item blocks, and no other active in-flight item referencing the design or its companion plan.
- **`SyncInput.Roadmaps`:** The caller-supplied slice of repository-relative roadmap paths on `item.SyncInput`. CLI callers populate it from `ReadRoadmapDocuments` in [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go) (which resolves explicit `--roadmap` flags or `ReadSyncSettings(root)` over `.tillr.toml` and optional `.tillr/local.toml`).
- **`[sync] roadmaps` (`settings.Sync.Roadmaps`):** The TOML list of repository-relative roadmap paths parsed from `.tillr.toml` by `settings.Read` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (for example, `roadmaps = ["docs/roadmap.md"]` in this repository's [`.tillr.toml`](../../.tillr.toml)).
- **`routedDesigns.mirroredRoadmaps`:** The list of roadmap documents discovered in `in.Documents` by `collectRoutedDesigns` during a sync pass, including unscoped `docs/**/roadmap.md` matches when no explicit roadmaps are configured.
- **`out.unchanged`:** The slice on `designMirrorPlan` recording existing open item IDs that `Sync` leaves untouched on an idempotent sync pass.

---

## 1. Invariants and boundaries

- **No hardcoded `tillr`-specific roadmap path ([`D-GCR1`](#D-GCR1)).** `tools/tillr-item/item/sync_design.go` contains no hardcoded `docs/tillr/roadmap.md` literal (`rg -n 'docs/tillr/roadmap\.md' tools/tillr-item/item/sync_design.go` returns nothing on `e85a0630ea48051cf7caed8ffbd426562dc9bccc`).
- **Explicit configuration only ([`D-GCR1`](#D-GCR1)).** `graduationRoadmapTarget` reads only explicit roadmap configuration (`SyncInput.Roadmaps`, falling back to `settings.Read(in.Root)` for `.tillr.toml` `[sync] roadmaps`), never unscoped `routedDesigns.mirroredRoadmaps` file discovery.
- **Criterion-hash stability for existing open graduation items ([`D-GCR2`](#D-GCR2)).** When `gradID` already exists in `held` and is not finished, `planDesignGraduations` never rewrites its stored `c1` text; it either resolves the item as `resolved-elsewhere` when the design reaches `vantage.StageRoleDone` or records `gradID` in `out.unchanged`.
- **Single-writer purity.** Path normalization, deduplication, and single-vs-fallback selection in `configuredRoadmaps` and `graduationRoadmapTarget` mutate no store state or package globals; `Sync` in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) remains the sole SQLite `WriteTx` writer of `item-graduate-*` rows.

### What this mechanism does not cover

- **Rewriting open stored graduation criteria.** Existing open `item-graduate-*` rows keep their stored `c1` text across subsequent syncs (`D-GCR2`).
- **Recreating finished graduation items.** When `held[gradID]` exists and `finished(st.state)` is true, `planDesignGraduations` skips the target (`continue`) rather than recreating `gradID`.
- **Principle-Zero file-path write fences.** File-path `WriteScope.Paths` helpers in `tools/tillr-drain` cannot carry prose labels such as `"the repository roadmap"`; unconfigured Principle-Zero roadmap handling is tracked separately in [`principle-zero-optional-roadmaps.md`](../design/principle-zero-optional-roadmaps.md).

---

## 2. Configured roadmap resolution (`D-GCR1`)

### 2.1 Precedence, normalization, and target selection

`configuredRoadmaps(in SyncInput) []string` and `graduationRoadmapTarget(in SyncInput) string` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) resolve the criterion's roadmap label before `planDesignGraduations` runs:

1. **Source precedence (`configuredRoadmaps`):**
   - Uses `in.Roadmaps` when `len(in.Roadmaps) > 0` (explicit CLI `--roadmap` flags or pre-loaded `ReadRoadmapDocuments` output override `.tillr.toml`).
   - Otherwise, when `in.Root != ""`, calls `settings.Read(in.Root)`. If `err == nil`, reads `cfg.Sync.Roadmaps`. If `in.Root == ""` or `settings.Read` returns an error, treats the candidate list as empty.
2. **Normalization and deduplication (`configuredRoadmaps`):**
   - Trims surrounding whitespace from each entry with `strings.TrimSpace` and skips empty strings.
   - Normalizes each entry with `filepath.ToSlash(filepath.Clean(roadmap))`, strips any leading `"./"` prefix in a loop, and skips `""` or `"."`.
   - Deduplicates normalized paths while preserving first-seen order (so `[]string{"roadmap.md", " ./roadmap.md ", "roadmap.md"}` collapses to `[]string{"roadmap.md"}`).
3. **Target selection (`graduationRoadmapTarget`):**
   - **Single configured roadmap (`len(roadmaps) == 1`):** returns `roadmaps[0]` (for example `"roadmap.md"` in a consumer repository or `"docs/roadmap.md"` in this repository).
   - **Zero or multiple configured roadmaps (`len(roadmaps) == 0` or `len(roadmaps) > 1`):** returns `"the repository roadmap"`.
4. **Criterion interpolation (`planDesignMirror` and `planDesignGraduations`):**
   - `planDesignMirror` computes `roadmapTarget := graduationRoadmapTarget(in)` and passes it into `planDesignGraduations`.
   - When creating a new graduation item, `planDesignGraduations` sets `c1` to:
     `fmt.Sprintf("Graduate %s into docs/reference/ (or its documented reference target) following system-doc and doc-constellation rules, rewrite inbound links, retire or remove the superseded design doc, and update %s.", target, roadmapTarget)`

### 2.2 Degenerate inputs

| Input condition | `configuredRoadmaps` output | `graduationRoadmapTarget` result |
| :--- | :--- | :--- |
| `in.Roadmaps` empty and `in.Root == ""` | `[]` | `"the repository roadmap"` |
| `in.Roadmaps` holds only whitespace or `"."` | `[]` | `"the repository roadmap"` |
| Duplicate spellings (`"roadmap.md"`, `" ./roadmap.md "`) | `["roadmap.md"]` | `"roadmap.md"` |
| Missing or unreadable `.tillr.toml` at `in.Root` | `[]` | `"the repository roadmap"` |
| Two or more distinct configured roadmaps | `["a.md", "b.md", ...]` | `"the repository roadmap"` |

### 2.3 Why unscoped file discovery is excluded

When `len(in.Roadmaps) == 0` and `.tillr.toml` does not declare `[sync] roadmaps`, `collectRoutedDesigns` still scans `in.Documents` for files matching `docs/**/roadmap.md` and populates `rd.mirroredRoadmaps`. `graduationRoadmapTarget` ignores `rd.mirroredRoadmaps` because:

- Unscoped discovery only matches `docs/**/roadmap.md` and cannot see root-level consumer roadmaps such as `roadmap.md`, whereas `[sync] roadmaps` accepts arbitrary repository-relative Markdown paths.
- An unconfigured repository may contain incidental or sub-component `docs/<subproject>/roadmap.md` files alongside unrouted `BUILT` designs inspected by `graduationCandidates`; falling back to `"the repository roadmap"` avoids guessing which roadmap owns graduation updates.

---

## 3. Existing graduation items and idempotency (`D-GCR2`)

In `planDesignGraduations` ([`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go)):

- **Source design removed from disk:** Any open `item-graduate-*` row whose `design_doc` is absent from `rd.byPath` is closed with reason `"design document retired or removed"`.
- **Source design reached `StageRoleDone` (such as `GRADUATED` or `CURRENT`):** Any open `item-graduate-*` row whose design role is `vantage.StageRoleDone` is resolved to `resolved-elsewhere` with `ResolvesVia: "doc:" + target`.
- **Existing open graduation item for a still-`BUILT` design:** `planDesignGraduations` appends `gradID` to `out.unchanged` without modifying stored criteria (`D-GCR2`), preserving criterion-hash stability for active worker runs and recorded verifier verdicts.
- **New graduation item (or fresh `.tillr/state.db` rebuild):** When `gradID` is not in `held` (and not declared by an explicit item block in `blocks`), `planDesignGraduations` synthesizes `gradID` with the `c1` text derived from `graduationRoadmapTarget(in)`.

---

## 4. Verification coverage

Regression coverage in [`tools/tillr-item/item/sync_design_test.go`](../../tools/tillr-item/item/sync_design_test.go) pins every resolution branch and idempotency rule:

- **`TestGraduationCriterionRoadmapTarget`:** Exercises all six resolution cases — explicit single custom `roadmap.md`, `.tillr.toml` `[sync] roadmaps = ["roadmap.md"]` fallback via `SyncInput.Root`, explicit nested roadmap (`docs/tillr/roadmap.md`), duplicate normalized paths (`"roadmap.md"`, `" ./roadmap.md "`, `"roadmap.md"`), multiple configured roadmaps (`"the repository roadmap"`), and unspecified roadmaps (`"the repository roadmap"`).
- **`TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent`:** Verifies that unscoped syncs emit `c1` ending in `and update the repository roadmap.`, exclude paired companion plans and `stage: GRADUATED` / `stage: CURRENT` docs, pass `CheckDocumentSharing`, and leave existing open graduation items in `Unchanged` with zero appended store events on a second sync pass.

---

## Why it's this way

Before `fd76c28b43cc9d6a852988f64ccbe20f5c6882e2`, `planDesignGraduations` hardcoded `and update docs/tillr/roadmap.md.` in `c1`, instructing workers in consumer repositories (such as repositories with root-level `roadmap.md` and no `docs/tillr/` directory) to edit a nonexistent file and coupling `tillr-item` to a single repository layout.

All entries below are **designer's decisions** (synthesized from the consumer report by `project:seatbench/agent` on 2026-12-09), not owner rulings. The owner may overturn either entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-GCR1"></a>`D-GCR1` | **Resolve the graduation criterion roadmap label from explicit `SyncInput.Roadmaps` or `.tillr.toml` `[sync] roadmaps`, falling back to `"the repository roadmap"`.** Clean and deduplicate configured paths; return the single path when `len == 1`, and `"the repository roadmap"` when `len == 0` or `len > 1`. Do not infer a single configured roadmap from unscoped `docs/**/roadmap.md` file discovery. | Keeping a hardcoded `docs/tillr/roadmap.md` (or `docs/roadmap.md`) literal, or inferring a single roadmap from unscoped `routedDesigns.mirroredRoadmaps`. | Designer (from consumer report by `project:seatbench/agent`; owner may overturn), 2026-12-09 | Removes repository-specific path coupling from `tillr-item` ([Operating Rulings Section 2.2](./operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)), supports root-level consumer roadmaps like `roadmap.md`, and provides deterministic fallback text when roadmaps are multiple or unspecified ([Section 2.5](./operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)). |
| <a id="D-GCR2"></a>`D-GCR2` | **Apply derived criterion text on graduation item creation without rewriting existing open `item-graduate-*` rows.** Keep `planDesignGraduations`'s `out.unchanged` behavior for already-existing unfinished graduation items. | Rewriting `c1` in place on open `item-graduate-*` rows during sync. | Designer (from consumer report by `project:seatbench/agent`; owner may overturn), 2026-12-09 | Preserves criterion-hash stability for any active run or recorded verdict on an existing graduation item while ensuring fresh syncs and ephemeral-store rebuilds always emit the configured path. |
