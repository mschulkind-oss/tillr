---
title: "Implementation plan: Who made the decisions recorded in the tillr designs"
status: accepted
stage: DECIDED
planning-actions: none
tags: [tillr, review, provenance, decisions, plan]
summary: "Companion implementation plan for docs/tillr/decision-provenance-review.md: builds the settled D-PR3 decision-provenance gate check and retires [prose] rewrite = true in .tillr.toml while the nine open owner questions wait on the owner's answers."
depends-on:
  - decision-provenance-review.md
---

# Implementation plan: Who made the decisions recorded in the tillr designs

**Design stamped at:** `6b9f8edf35a0156581a84052c8d7f72e6f5c8525`

This companion implementation plan pairs with [`decision-provenance-review.md`](./decision-provenance-review.md) (`planning-actions: none` per [`OQ-QM1`](../design/tillr-queue-mirrors-designs.md#OQ-QM1) and [`tillr-per-step-question-holds.md`](../design/tillr-per-step-question-holds.md)).

## Settled ground truth on `HEAD`

- **Already built on `HEAD`:**
  - [`OQ-PR8`](./decision-provenance-review.md#OQ-PR8) and [`OQ-PR21`](./decision-provenance-review.md#OQ-PR21): per-step question holds (`companion_plan.go`, `companion_sync.go`, `question_waits.go` in `tools/tillr-item/item/`, `openDesignState` and `recordedQuestionState` in `tools/tillr-drain/drain/plan.go`, built in `bc481231`, `c3aa9b2a`, `d1d56756`, `99bdb8cb`) and provenance instructions in `tools/tillr-drain/drain/node_brief.go`.
  - [`OQ-PR3`](./decision-provenance-review.md#decision-ledger), [`OQ-PR4`](./decision-provenance-review.md#decision-ledger), [`OQ-PR5`](./decision-provenance-review.md#decision-ledger), [`OQ-PR12`](./decision-provenance-review.md#decision-ledger), [`OQ-PR13`](./decision-provenance-review.md#decision-ledger), [`OQ-PR17`](./decision-provenance-review.md#decision-ledger) (intake `grant-retired` in `tools/tillr-item/item/verdict.go`), and [`OQ-PR20`](./decision-provenance-review.md#decision-ledger) (`pass-inherited` / `trunk-already-red` in `tools/tillr-drain`).
- **Tracked in dedicated companion plans elsewhere:**
  - [`OQ-PR2`](./decision-provenance-review.md#decision-ledger): [`tillr-diff-review-plan.md`](../design/tillr-diff-review-plan.md).
  - [`OQ-PR1`](./decision-provenance-review.md#decision-ledger) (final deletion of legacy HTML block retirement) and full code deletion of `prose_rewrite.go`: [`tillr-queue-mirrors-designs.md`](../design/tillr-queue-mirrors-designs.md) Slice 5.
- **Unbuilt settled work owned by [`decision-provenance-review.md`](./decision-provenance-review.md) (`Waits on questions: none`):**
  1. **Task `provenance-gate-check`** (`D-PR3`, enforcing `D-PR1`, `D-PR2`, and [`OQ-PR22`](./decision-provenance-review.md#OQ-PR22) in `tools/gate`). Note that Task `s1` in [`tillr-design-to-planning-transition-plan.md`](../design/tillr-design-to-planning-transition-plan.md) checks `stage: DECIDED` files for non-`None` owner holds, whereas `D-PR3` checks all changed Markdown documents under `docs/` for unquoted/undated owner rulings, questions closed without a dated owner quotation, and `Needs your ruling: None` lines or `ruling` titles over uncounted designer decisions. Putting `D-PR3` in its own `tools/gate/provenance.go` file and `tools/gate/checks/provenance.json` check keeps it fast (`< 50 ms`, pure `git` reads, skipped whenever `docs/` is untouched) and avoids merge conflicts with `documents` edits.
  2. **Task `retire-prose-rewrite-setting`** ([`OQ-PR14`](./decision-provenance-review.md#OQ-PR14)): `.tillr.toml` still sets `[prose] rewrite = true`, which causes `tillr item sync` to file cheap-model `rewrite-*` items on legacy un-opted blocks; removing `[prose] rewrite = true` from `.tillr.toml` hot-reloads via `reloadSettingsOnLanding` in `tools/tillr-drain/drain/settings_reload.go`.
- **Deferred until the owner answers the nine open questions ([`OQ-PR6`](./decision-provenance-review.md#OQ-PR6), [`OQ-PR7`](./decision-provenance-review.md#OQ-PR7), [`OQ-PR9`](./decision-provenance-review.md#OQ-PR9), [`OQ-PR10`](./decision-provenance-review.md#OQ-PR10), [`OQ-PR11`](./decision-provenance-review.md#OQ-PR11), [`OQ-PR15`](./decision-provenance-review.md#OQ-PR15), [`OQ-PR16`](./decision-provenance-review.md#OQ-PR16), [`OQ-PR18`](./decision-provenance-review.md#OQ-PR18), [`OQ-PR19`](./decision-provenance-review.md#OQ-PR19)):**
  - Each of the nine open questions in [`decision-provenance-review.md`](./decision-provenance-review.md#2-questions-for-the-owner) is a fork between keeping current `HEAD` behavior (`no_change`) and changing or removing an existing behavior. Rather than declaring speculative tasks that guess one branch of an unruled fork, `item-design-tillr-decision-provenance-review` rests on `question-open` once the two settled tasks below land; when the owner answers any of those nine questions in [`decision-provenance-review.md`](./decision-provenance-review.md), its git blob SHA moves past `Design stamped at` and `openDesignState` dispatches a reconciliation plan run to append any tasks the owner's ruling calls for.

## Tasks

### Task provenance-gate-check: Add the D-PR3 decision-provenance change check to tools/gate

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Add `tools/gate/provenance.go` and `tools/gate/checks/provenance.json` (`id: "provenance"`, `scope: "change"`, `tier: "fast"`, `budget_ms: 400`, `remember: false`, `command: ["tools/gate/repo-gate", "provenance"]`, `tools: ["git"]`, `reads` covering `docs/`, `tools/gate/provenance.go`, `tools/gate/change_common.go`, `tools/gate/main.go`, and `tools/gate/checks/provenance.json`), wired into `tools/gate/main.go` and `runChangeCheck` in `tools/gate/change_common.go` over changed Markdown files under `docs/`.
  - **c2:** Enforce `D-PR1` and `D-PR3` on added unfenced Markdown table rows inside `## Decision Ledger` sections of changed `docs/**/*.md` files: refuse (`exit 1` with `<path>:<line>:`) any added ledger row that attributes a decision to the owner (contains `owner ruling`, `owner's ruling`, `ruled by the owner`, or `ruled` / `owner` without marking the row as `designer's decision`, `designer decision`, `operator request`, `withdrawn`, or `superseded`, and without merely stating `the owner may overturn` or `awaits owner`) unless the row carries both a quotation (`"..."` or curly double quotes) and an ISO date (`YYYY-MM-DD`).
  - **c3:** Enforce [`OQ-PR22`](./decision-provenance-review.md#OQ-PR22) and `D-PR3` when `base..head` removes an unfenced `<!-- vantage: question id=<ID> ... -->` (or `oq`) directive present in `base` or transitions `<ID>` from unanswered in `base` to answered in `head` in `docs/**/*.md`: refuse (`exit 1` naming `<path>` and `<ID>`) unless the `head` version of `<path>` carries both a quotation and an ISO date (`YYYY-MM-DD`) in `<ID>`'s `## Decision Ledger` row (or inline in `<ID>`'s `**Answer:**` block when kept in place), or unless `<ID>`'s ledger row explicitly marks `<ID>` `withdrawn` or `superseded` without claiming an owner ruling.
  - **c4:** Enforce `D-PR2` and `D-PR3` in changed `docs/**/*.md` files whose `head` `## Decision Ledger` holds one or more `designer's decision` / `designer decision` rows: refuse (`exit 1` with `<path>:<line>:`) an added unfenced `**Needs your ruling:**` line whose value begins with `None`, `nothing`, or `No open questions` (case-insensitive) unless that line also discloses those designer decisions (naming `designer's decision` / `designer decision` with a count or `D-` identifiers), and refuse an added frontmatter `title:` or `# ` top-level heading that calls such a document a `ruling`.
  - **c5:** Add `TestProvenanceCheck*` regression tests in `tools/gate/change_checks_test.go` covering passes (quoted and dated owner rulings, designer decisions disclosed alongside `Needs your ruling: None`, withdrawn questions, specimen fenced blocks, pre-existing unchanged lines) and exit-1 refusals for each rule in `c2`, `c3`, and `c4`; include `TestProvenance` in `tools/gate/checks/change-checks-test.json`; update `TestChangeAdapterRecordsCompleteFastInventoryIncludingSkips` in `tools/gate/change_checks_test.go` (`expected` and `skipped`, since `README.md` is outside `docs/`); and add the `provenance` rule row and `covers` entry to `docs/reference/gate-check-rules.md`.

### Task retire-prose-rewrite-setting: Turn off [prose] rewrite in .tillr.toml

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Remove the `[prose]` table (`rewrite = true`) from `.tillr.toml` so `tillr item sync` and `tillr-drain` default `ProseRewrite` to `false` in this repository per [`OQ-PR14`](./decision-provenance-review.md#OQ-PR14), leaving the `prose_rewrite.go` implementation and its unit tests intact until [`tillr-queue-mirrors-designs.md`](../design/tillr-queue-mirrors-designs.md) Slice 5 deletes legacy HTML block support.
