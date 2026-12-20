---
title: "Derive design graduation criterion roadmap target from configured roadmaps"
status: accepted
stage: DESIGN
stage-since: 2026-12-09
updated: 2026-12-20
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
design-audit:
  content-sha256: "622c897d297a17e3d57e83df809e58259ad352a6eefe36edd8b8457d4547eee1"
  open-oqs:
    - OQ-BDG1
---

# Derive design graduation criterion roadmap target from configured roadmaps

**Status:** 2026-12-09. Decided; nothing specified here is built yet (verified at `62dfa95bf495`). [`D-GCR1`](#D-GCR1) and [`D-GCR2`](#D-GCR2) in the [Decision Ledger](#4-decision-ledger) are the designer's engineering decisions (from Flapboard ticket `TILLR-4-sync-design-hardcoded-roadmap-path`, reported by `project:seatbench/agent`), not owner rulings; the owner may overturn either decision. Implementation task `gcr1` lives in [`graduation-criterion-roadmap-path-plan.md`](./graduation-criterion-roadmap-path-plan.md). 2026-12-20: [`D-BDG1`](#D-BDG1) holds the filed catch-all remaining `stage: BUILT` design-doc graduation request on [`OQ-BDG1`](#OQ-BDG1) ([Section 5](#5-remaining-stage-built-graduation-scope)); `D-GCR1`, `D-GCR2`, and `gcr1` are unaffected.

> **In short.** When `tillr-item sync` synthesizes a **graduation item** (`item-graduate-design-<slug>`, the queue item that retires a `BUILT` design document into `docs/reference/`), its `c1` criterion names the repository's single configured roadmap path (for example `roadmap.md` or `docs/tillr/roadmap.md`) when `[sync] roadmaps` or `SyncInput.Roadmaps` configures one roadmap, and says `the repository roadmap` when zero or multiple roadmaps are configured.

**Why it matters.** Consumer repositories adopt `tillr` with their own document layouts, such as `[sync] roadmaps = ["roadmap.md"]` at the repository root with no `docs/tillr/` directory. Today `planDesignGraduations` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) hardcodes `and update docs/tillr/roadmap.md.` in `c1`, instructing build and docs workers in consumer repositories to edit a file that does not exist and violating the repository-agnostic core rule ([Operating Rulings](../reference/operating-rulings.md) [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)).

**The shape.** One pure helper (`graduationRoadmapTarget(in SyncInput) string`) in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) resolves the effective configured roadmap list from `SyncInput.Roadmaps` (or `.tillr.toml` `[sync] roadmaps` via `settings.Read(in.Root)` when `SyncInput.Roadmaps` is empty), normalizes and deduplicates paths, returns the single path when `len == 1`, and returns `"the repository roadmap"` when `len == 0` or `len > 1`.

**Cost.** Zero schema migrations, zero CLI flag changes, and zero changes to existing in-flight store items. Unscoped unit-test callers that pass neither `SyncInput.Roadmaps` nor a `.tillr.toml` `[sync] roadmaps` list now receive `"and update the repository roadmap."` instead of `"and update docs/tillr/roadmap.md."`.

**Start at [Section 2](#2-configured-roadmap-resolution-for-graduation-criteria)**: the resolution precedence, why unscoped file discovery is not treated as explicit configuration, and how existing graduation items stay stable.

**Needs your ruling:** [`OQ-BDG1`](#OQ-BDG1) — which (if any) of the two eligible `stage: BUILT` design topics remaining on `9fd8ea1f` ([`statemap-liveness.md`](./statemap-liveness.md) + [`statemap-liveness-plan.md`](./statemap-liveness-plan.md), and [`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md)) the filed catch-all cleanup should graduate into `docs/reference/` and physically delete from `docs/design/` ([Section 5](#5-remaining-stage-built-graduation-scope)). None for `D-GCR1`, `D-GCR2`, or `gcr1`: standing rulings ([Operating Rulings](../reference/operating-rulings.md) [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), and [Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)) decide that boundary; designer's decisions [`D-GCR1`](#D-GCR1), [`D-GCR2`](#D-GCR2), and [`D-BDG1`](#D-BDG1) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./graduation-criterion-roadmap-path-plan.md) (`gcr1` implementation slice), [Queue mirrors designs](./tillr-queue-mirrors-designs.md) (design-mirror and graduation lifecycle), [Operating rulings](../reference/operating-rulings.md) (language-agnostic core and optional roadmaps), and [the consumer contract](../reference/tillr-consumer-contract.md) (`tillr-item sync` surface).

---

## 1. Diagnosis

Verified on `62dfa95bf495` on 2026-12-09:

1. **Hardcoded tillr-specific path in `planDesignGraduations`.** In [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go), `planDesignGraduations` synthesizes each new `item-graduate-design-<slug>` item with a single criterion `c1`:
   `Graduate <target> into docs/reference/ (or its documented reference target) following system-doc and doc-constellation rules, rewrite inbound links, retire or remove the superseded design doc, and update docs/tillr/roadmap.md.`
   The trailing path `docs/tillr/roadmap.md` is hardcoded regardless of `SyncInput.Roadmaps` or `.tillr.toml`.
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
  - Never hardcode `docs/tillr/roadmap.md` in `tools/tillr-item/item/sync_design.go` (or its synced pack mirror).
  - Never mutate the stored criteria of an already-open `item-graduate-*` row during an ordinary idempotent sync pass.
- **Observable done state:**
  - `rg 'docs/tillr/roadmap\.md' tools/tillr-item/item/sync_design.go` returns nothing.
  - Generating an `item-graduate-design-<slug>` item with a single configured roadmap `roadmap.md` (via `SyncInput.Roadmaps` or `.tillr.toml` `[sync] roadmaps`) produces `c1` ending in `and update roadmap.md.`.
  - Generating an `item-graduate-design-<slug>` item with `docs/tillr/roadmap.md` configured (such as this repository's `.tillr.toml`) produces `c1` ending in `and update docs/tillr/roadmap.md.`.
  - Generating an `item-graduate-design-<slug>` item with two or more configured roadmaps, or with no configured roadmaps, produces `c1` ending in `and update the repository roadmap.`.

---

## 4. Decision Ledger

`D-GCR1`, `D-GCR2`, and `D-BDG1` below are **designer's decisions** (not owner rulings; the owner may overturn any entry). [`OQ-BDG1`](#OQ-BDG1) awaits an owner ruling.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-GCR1"></a>`D-GCR1` | **Resolve the graduation criterion roadmap label from explicit `SyncInput.Roadmaps` or `.tillr.toml` `[sync] roadmaps`, falling back to `"the repository roadmap"`.** Clean and deduplicate configured paths; return the single path when `len == 1`, and `"the repository roadmap"` when `len == 0` or `len > 1`. Do not infer a single configured roadmap from unscoped `docs/**/roadmap.md` file discovery. | Designer (from Flapboard `TILLR-4`, reported by `project:seatbench/agent`), 2026-12-09 | Removes tillr-specific path coupling from `tillr-item` ([Operating Rulings Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)), supports root-level consumer roadmaps like `roadmap.md`, and gives deterministic fallback text when roadmaps are multiple or unspecified ([Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)). |
| <a id="D-GCR2"></a>`D-GCR2` | **Apply derived criterion text on graduation item creation without rewriting existing open `item-graduate-*` rows.** Keep `planDesignGraduations`'s `out.unchanged` behavior for already-existing unfinished graduation items. | Designer (from Flapboard `TILLR-4`), 2026-12-09 | Preserves criterion-hash stability for any active run or recorded verdict on an existing graduation item while ensuring fresh syncs and ephemeral-store rebuilds always emit the configured path. |
| <a id="D-BDG1"></a>`D-BDG1` | **Hold catch-all `stage: BUILT` graduation scope on [`OQ-BDG1`](#OQ-BDG1) rather than guessing past store-only filing exclusions.** Require physical `git rm` deletion (not `stage: GRADUATED` stubs) on the `design` seat for every authorized topic, keep [`tillr-separable-parts.md`](./tillr-separable-parts.md) in `docs/design/` under [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1) while [`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8) remain open, and keep non-`docs/` link updates and verification on the `build` seat. | Designer (answering the filed catch-all `stage: BUILT` graduation conflict), 2026-12-20 | The 13 topic follow-ups and `remaining-built-design-docs` filed by `amend-item-request-dca94f556f-1` are store-only and absent from git history ([Section 5](#5-remaining-stage-built-graduation-scope)); graduating without owner confirmation contradicts `c1`/`c4`, and retiring to stubs leaves requested deletions undone. |
| [`OQ-BDG1`](#OQ-BDG1) | **Open (awaits owner ruling).** Which of the two eligible `stage: BUILT` design topics remaining on `9fd8ea1f` (`statemap-liveness` and `tillr-shared-install-paths`) the filed catch-all cleanup should graduate into `docs/reference/` and delete from `docs/design/`. | Open (2026-12-20) | [Section 5](#5-remaining-stage-built-graduation-scope) |

---

## 5. Remaining `stage: BUILT` graduation scope

*Designer's decision ([`D-BDG1`](#D-BDG1)); the owner may overturn it.*

A filed catch-all request asks to graduate and physically delete *"any unnamed remaining `stage: BUILT` design-doc cleanup not already covered by the 13 topic follow-ups and `remaining-built-design-docs` filed by `amend-item-request-dca94f556f-1`."*

### 5.1 Verified `stage: BUILT` inventory on `9fd8ea1f`

Checked on 2026-12-20 against base `9fd8ea1f` with `git grep -l '^stage: BUILT' -- docs/design/`: exactly four files across three topics carry `stage: BUILT` under `docs/design/` (recursively). Earlier graduations already landed on trunk: `de797b69` graduated 11 `stage: BUILT` design docs into `docs/reference/`, and `9fd8ea1f` graduated `docs/design/tillr-watch/cgroup-pids-high.md` into [`docs/reference/tillr-watch/cgroup-pids-high.md`](../reference/tillr-watch/cgroup-pids-high.md) and deleted the superseded design file.

| Topic | File(s) on `9fd8ea1f` | Open OQs | Existing `docs/reference/` coverage | Eligible to graduate? |
| :--- | :--- | :--- | :--- | :--- |
| `statemap` liveness checks | [`statemap-liveness.md`](./statemap-liveness.md), [`statemap-liveness-plan.md`](./statemap-liveness-plan.md) | 0 | [`statemap.md`](../reference/statemap.md) does not cover `SM006`–`SM010` (`git grep -n 'SM006' -- docs/reference/statemap.md` returns empty), and `docs/reference/statemap-liveness.md` does not exist (`test ! -e docs/reference/statemap-liveness.md` exits `0`). Advanced to `stage: BUILT` in `a7b85182`. | Yes (new reference doc + delete both design and plan files) |
| Shared install paths | [`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md) | 0 | Built in `4727be02`; `docs/reference/tillr-shared-install-paths.md` does not exist (`test ! -e docs/reference/tillr-shared-install-paths.md` exits `0`). Also linked outside `docs/` from [`tools/tillr-run/shims/README.md`](../../tools/tillr-run/shims/README.md) and its pack mirror [`yolo-packs/tillr/files/local/share/tillr/tillr-run/shims/README.md`](../../yolo-packs/tillr/files/local/share/tillr/tillr-run/shims/README.md). | Yes (new reference doc + delete design file + non-`docs/` link update) |
| Separable parts | [`tillr-separable-parts.md`](./tillr-separable-parts.md) | 2 ([`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7), [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8)) | Built consumer contract and toolbox boundary are already covered in [`tillr-consumer-contract.md`](../reference/tillr-consumer-contract.md) and [`tillr-toolbox-mandate.md`](../reference/tillr-toolbox-mandate.md). | **No** — barred by [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1) and `planDesignGraduations` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) while [`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8) remain unanswered. |

### 5.2 Why a lane cannot resolve the exclusion clause or seat split on its own

1. **The excluded filings do not exist in git.** Checked on 2026-12-20 on `9fd8ea1f` with `git log --all --grep="dca94f556f"`, `git log --all --grep="remaining-built-design-docs"`, and `git log --all --grep="delete-skip-gate-on-objection-ending-design"` across all refs: every search returns zero commits. Those filings live solely in the runtime store, which lanes are forbidden to inspect. The fact that `9fd8ea1f` just graduated `tillr-watch/cgroup-pids-high.md` shows other filings are actively draining the remaining `stage: BUILT` docs. Graduating either remaining eligible topic without establishing that it falls outside the 13 topic follow-ups and `remaining-built-design-docs` guesses past the request's explicit exclusion clause (violating `c1` and `c4`).
2. **Design-seat deletion vs. build-seat verification.** `DesignDocumentRule` in [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go) forbids the `build` seat from editing or deleting files under `docs/design/`, matching `planDesignGraduations` in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) (`Seat: "design"`). When graduation proceeds, the `design` seat must write the `docs/reference/` pages, rewrite inbound `docs/` links (including [`design-status.md`](../tillr/design-status.md) and [`roadmap.md`](../tillr/roadmap.md)), and physically delete (`git rm`) the superseded `docs/design/` files rather than leaving `stage: GRADUATED` stubs behind. Any remaining non-`docs/` link update ([`tools/tillr-run/shims/README.md`](../../tools/tillr-run/shims/README.md) and its pack mirror via `just pack-sync`) and verification (`uvx vantage-check` per [`tools/gate/checks/documents.json`](../../tools/gate/checks/documents.json), plus `go run -C tools/tillr ./cmd/tillr-docs-check` per [`tools/gate/checks/tillr-docs.json`](../../tools/gate/checks/tillr-docs.json)) belong on the `build` seat.
3. **Why [`tillr-separable-parts.md`](./tillr-separable-parts.md) stays in `docs/design/`.** Owner ruling [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1) forbids open questions in `docs/reference/`. Until [`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8) are answered, [`tillr-separable-parts.md`](./tillr-separable-parts.md) cannot be graduated or deleted.

### 5.3 Open Questions

1. <a id="OQ-BDG1"></a>💬 **OQ-BDG1: Which of the two eligible `stage: BUILT` design topics remaining on `9fd8ea1f` ([`statemap-liveness.md`](./statemap-liveness.md) + [`statemap-liveness-plan.md`](./statemap-liveness-plan.md), and [`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md)) should the filed catch-all cleanup graduate into `docs/reference/` and delete from `docs/design/`?**

   The filed catch-all request explicitly excludes *"the 13 topic follow-ups and `remaining-built-design-docs` filed by `amend-item-request-dca94f556f-1`"*, which are store-only records invisible to any lane. On `9fd8ea1f` (after `9fd8ea1f` graduated `tillr-watch/cgroup-pids-high.md`), only those two zero-OQ topics are eligible for graduation ([`tillr-separable-parts.md`](./tillr-separable-parts.md) stays in `docs/design/` under [`R-NOQ1`](./no-open-questions-in-references.md#R-NOQ1) while [`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8) remain unanswered). Once answered, the `design` seat will graduate the authorized set, `git rm` the superseded `docs/design/` files, rewrite all inbound `docs/` links, and record the exact `build`-seat follow-up scope (including [`tools/tillr-run/shims/README.md`](../../tools/tillr-run/shims/README.md) + `just pack-sync` if [`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md) is included).

   **Options:**

   - **Option A (graduate and `git rm` both remaining eligible `stage: BUILT` topics now):** Authorize this item to graduate [`statemap-liveness.md`](./statemap-liveness.md) (+ companion [`statemap-liveness-plan.md`](./statemap-liveness-plan.md)) and [`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md) into `docs/reference/`, physically delete all three superseded files from `docs/design/`, rewrite all inbound `docs/` links, and keep [`tillr-separable-parts.md`](./tillr-separable-parts.md) in `docs/design/` under `R-NOQ1` — superseding any overlap with the store-only filings from `amend-item-request-dca94f556f-1`.
   - **Option B (graduate and `git rm` only one owner-named topic):** Specify in the answer which of the two eligible topics belongs to this item; the `design` seat graduates and deletes only that topic and leaves the other untouched for its existing follow-up.
   - **Option C (close this catch-all item as redundant; graduate nothing here):** Both remaining eligible topics are already covered by existing follow-ups or `tillr-item sync-design` graduation items (just as `9fd8ea1f` graduated `tillr-watch/cgroup-pids-high.md`); close this catch-all item without modifying `docs/design/` or `docs/reference/`.

   <!-- vantage: question id=OQ-BDG1 leaning="Option A: both remaining zero-OQ stage: BUILT topics are still ungraduated on trunk at 9fd8ea1f, and graduating plus deleting all three superseded files in one pass eliminates their carrying cost immediately without waiting on store-only exclusions." -->

   _Leaning:_ Option A (designer's). Both remaining zero-OQ `stage: BUILT` topics are still sitting in `docs/design/` on `9fd8ea1f`, and graduating and physically deleting all three superseded files in one clean pass immediately clears the remaining carrying cost while leaving [`tillr-separable-parts.md`](./tillr-separable-parts.md) protected by `R-NOQ1`.

   **Answer:**

   > _(empty — fill in when decided)_
