---
title: "Scope and deletion policy for remaining stage: BUILT design-doc graduations: implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-25
planning-actions: none
depends-on:
  - ./built-design-doc-graduation-scope.md
summary: "Implementation plan for the shared external-link rule, atomic graduation chains, deletion gate, and one-time redirect cleanup."
tags: [plan, tillr, design, graduation, documents]
vantage:
  status-chip: true
---

# Scope and deletion policy for remaining `stage: BUILT` design-doc graduations: implementation plan

**Design:** [`built-design-doc-graduation-scope.md`](./built-design-doc-graduation-scope.md)

The implementation has four independently landable slices. `bdg-1` removes the external links to existing redirects. `bdg-2` supplies the shared link rule and makes `tillr-item sync` the atomic recorder of every remaining graduation step. `bdg-3` then makes the store-free documents gate reject redirects and broken external links. `bdg-4` deletes the redirects and exposes the two currently invisible `BUILT` designs to sync.

The chain invariant is stronger than a post-landing cleanup: before a newly created page, links, or delete item can be dispatched, sync has already committed all required item rows and their `blocked_by` edges in its existing single transaction. In particular, a page item and its result are never the only record left of an externally linked graduation. The landing path checks the chain rows and edges before accepting a page or links handoff; if they are absent or inconsistent, the handoff is refused while the source remains `BUILT`, and the next sync reconstructs the missing steps from Git. This is the pre-landing stop for a missing record. The independent documents gate supplies the store-free safety net after that: no new redirect may land, and no design or plan deletion may land while the head tree retains a real external Markdown link to it.

No task edits a machine-local store. Generated pack files are updated only through `just pack-sync` in the slice that changes a shipped source.

## Tasks

### Task bdg-1: Repoint external links away from existing redirects

Repoint every live external Markdown link to the `tillr-shared-install-paths` and `tillr-separable-parts` redirect designs to the corresponding `docs/reference/` pages. Treat the design's Section 1.2 paths as the initial inventory and re-scan at implementation time so newly added links are not omitted. Run the repository pack regeneration rather than hand-editing generated copies.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** No external Markdown link identified by the Section 3 rule remains pointed at either redirect design or its companion plan; the authoring files under the tools and pack source trees point directly to the replacement reference page.
  - **c2:** `just pack-sync` completes and its generated changes are included, with no hand-edited generated pack copy.
  - **c3:** A focused Markdown-link scan confirms that only ignored generated snapshots or no files at all remain for the two targets, and `git diff --check` plus the targeted link-checking test pass.

### Task bdg-2: Add the shared link rule and atomically record graduation chains

Add the pure `FindExternalMarkdownLinks` helper under `tools/tillr/`, replacing the gate's local path-pattern behavior with that shared rule as specified in Section 3. Add the tracked `[sync] external_link_ignore_prefixes` setting, extend sync's document preload only when graduation work needs external Markdown, and change graduation planning in `tools/tillr-item/item/sync_design.go` from one delete item to the three-step recovery model in Section 4. Keep the existing `item-graduate-` namespace, identify steps by full computed IDs, and preserve unrelated criteria, verdicts, and blockers on held items.

`planDesignGraduations` is the sole chain recorder. For a source that needs a chain, it prepares the page, links, and delete rows plus both `blocked_by` edges in one plan and the existing sync transaction commits the complete plan before any of them becomes dispatchable. The required pre-landing handoff check runs as part of the graduation landing/sync path: a page or links candidate cannot resolve or close while its successor row or required edge is missing, points at another `design_doc`, or is internally inconsistent. Such a failure leaves the source `BUILT` and blocks the handoff rather than landing an orphaned intermediate result; the next sync recreates the missing chain from tracked Git documents. Transaction failure rolls back every create and edge, so it exposes neither a partial chain nor a dispatchable predecessor.

- **Seat:** `tricky`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Sync and the gate-facing package call the same `FindExternalMarkdownLinks` implementation, whose tests cover the four supported link forms, fenced/inline-code and comment exclusions, fragments and queries, percent escapes, root- and file-relative resolution, `/blob/<branch>/` URLs, configured ignored prefixes, and deterministic sorted paths.
  - **c2:** A linked `BUILT` source creates exactly page, links, and delete items with the expected full IDs and both edges in the same sync transaction; injecting failure on the final create leaves no item or edge. An unlinked source creates only the delete item, unblocked.
  - **c3:** Before any chain item is dispatched, the complete required row-and-edge set is committed. The page and links landing/handoff path refuses a missing, mismatched, or uncommitted successor record and edge; tests prove that no page or links result can land as an orphan and that the next sync reconstructs the chain while the source remains `BUILT`.
  - **c4:** With an empty or rebuilt store, every Links-remain/Page-exists row in Section 4.2 recreates exactly the unfinished steps and edges. Repeated sync is zero-write once the recorded state matches Git, and page/link resolution plus delete retirement use the existing landed/resolved-elsewhere and source-retirement paths.
  - **c5:** A held delete item gains the links blocker while retaining its other blockers, criteria, and verdicts; an already-running attempt is not rewritten. A finished chain step whose tracked result is missing is reopened, except that an operator close is respected, and an older sync cannot reopen a step landed after the sync read.
  - **c6:** The page and links items remain exempt from the unrelated in-flight and trunk-preflight retirement checks for `BUILT` sources; a different `design_doc` for an expected ID, or a planner that needs external Markdown without receiving the preload, returns an explicit error rather than silently passing.
  - **c7:** Focused `tillr-item`, shared-helper, and sync package tests pass; comment-only, fenced, inline-code, plain-prose, and ignored-prefix references do not create a links item, and `just pack-sync` includes every changed shipped Go mirror.

### Task bdg-3: Guard design retirement in the documents gate

Add `designRetirementFindings` to the `documents` change check and run it before the `len(documents) == 0` return. Compare base and head with `--no-renames`: refuse a newly introduced `GRADUATED` or `SUPERSEDED` file under `docs/design/` unconditionally, and refuse deletion of a design or companion plan when the shared external-link rule still finds a live link in head. Read `.tillr.toml` and the required head Markdown from Git objects in one batched `git cat-file` operation; inability to read the required input is exit 4, never a pass. Document the rule in `docs/reference/gate-check-rules.md` and add the one-line deletion policy to the documents section of `AGENTS.md`.

- **Seat:** `build`
- **After:** bdg-2
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The gate refuses every new redirect even when it has a valid `superseded-by:` target and a live external link, and refuses moving a `BUILT` design to `GRADUATED` or `SUPERSEDED`.
  - **c2:** A deletion-only change is judged: deleting a design or companion plan while the head tree contains a supported live external link is refused and the finding lists each linking file. The ignored generated snapshot does not hold a deletion open, and an `http(s)` or resolved relative link does count.
  - **c3:** Comment-only, fenced, inline-code, plain-prose, and ignored-prefix references pass; editing or deleting an existing redirect passes; an unrelated change while redirects already exist passes; a renamed redirect is refused as a new file because the diff uses `--no-renames`.
  - **c4:** A Git/config/input read failure returns the documents check's could-not-judge result, and required head data is loaded from Git objects rather than the working tree. `.tillr.toml` and external Markdown are read in one batched `git cat-file` invocation only when a design deletion requires the shared-link evaluation.
  - **c5:** Targeted `tools/gate` tests cover all gate cases in Section 6, including a deletion that touches no other Markdown, the shared helper parity, and the store-free behavior. The reference and `AGENTS.md` updates pass `uvx vantage-check`, and `git diff --check` is clean.

### Task bdg-4: Delete existing redirects and expose the remaining BUILT designs

After `bdg-1` has removed the live external links, delete every `stage: GRADUATED` or `stage: SUPERSEDED` redirect found under `docs/design/` by the Section 1 command, but only after confirming its replacement page exists. Rewrite any remaining links inside `docs/`. Remove `planning-actions: none` from [`statemap-remaining-migrations.md`](./statemap-remaining-migrations.md), and add a direct roadmap link to [`statusline-queue-hold-reasons.md`](./statusline-queue-hold-reasons.md), so `tillr-item sync` can create the ordinary graduation item for each. Re-scan at implementation time rather than deleting a hard-coded historical list.

- **Seat:** `design`
- **After:** bdg-1
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every file reported by `rg -l '^stage: (GRADUATED|SUPERSEDED)' docs/design` is deleted only after its replacement `docs/reference/` page is tracked and any link inside `docs/` points to that page.
  - **c2:** The two previously invisible `BUILT` designs are in sync's reach without changing their design content: [`statemap-remaining-migrations.md`](./statemap-remaining-migrations.md) no longer carries `planning-actions: none`, and the roadmap directly links [`statusline-queue-hold-reasons.md`](./statusline-queue-hold-reasons.md) in the appropriate active location rather than under Icebox.
  - **c3:** The Section 1 scan returns no redirect, no internal Markdown link in the changed constellation points at a deleted design, and the two newly visible designs produce no design/planning error under the store-free plan and document validators.
  - **c4:** Changed documents pass `uvx vantage-check`, `tillr-item sync --check-plan` reports no companion-plan error for the affected plans, and `git diff --check` is clean.

## Verification map

- `bdg-1`: focused external-link scan, pack generation, and targeted Markdown/check tests.
- `bdg-2`: shared-link parser tests and named `tillr-item` sync/graduation tests, including transaction rollback and missing-record landing refusal.
- `bdg-3`: focused `tools/gate` documents-check tests, `uvx vantage-check` on the changed reference documents, and `git diff --check`.
- `bdg-4`: redirect scan, focused link checks, `uvx vantage-check`, companion-plan validation, and `git diff --check`.
