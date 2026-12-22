---
title: "Implementation plan: Who made the decisions recorded in the tillr designs"
status: accepted
stage: DECIDED
planning-actions: none
tags: [tillr, review, provenance, decisions, plan]
summary: "Companion implementation plan for docs/tillr/decision-provenance-review.md: the D-PR3 decision-provenance gate check (migrated to sh/awk in fb8301ab and 91d695b5, with only docs/reference/gate-check-rules.md left to sync in c5) and retiring [prose] rewrite = true in .tillr.toml are built on HEAD, and the remaining open owner questions wait on the owner's answers."
depends-on:
  - decision-provenance-review.md
---

# Implementation plan: Who made the decisions recorded in the tillr designs

**Design stamped at:** `68a89b8f4f51e4ccf739b5abdd0483d65b64c8ca`

This companion implementation plan pairs with [`decision-provenance-review.md`](./decision-provenance-review.md) (`planning-actions: none` per [`OQ-QM1`](../design/tillr-queue-mirrors-designs.md#OQ-QM1) and [`tillr-per-step-question-holds.md`](../reference/tillr-per-step-question-holds.md)).

## Settled ground truth on `HEAD`

- **Already built on `HEAD`:**
  - [`OQ-PR8`](./decision-provenance-review.md#OQ-PR8) and [`OQ-PR21`](./decision-provenance-review.md#OQ-PR21): per-step question holds (`companion_plan.go`, `companion_sync.go`, `question_waits.go` in `tools/tillr-item/item/`, `openDesignState` and `recordedQuestionState` in `tools/tillr-drain/drain/plan.go`, built in `bc481231`, `c3aa9b2a`, `d1d56756`, `99bdb8cb`) and provenance instructions in `tools/tillr-drain/drain/node_brief.go`.
  - [`OQ-PR3`](./decision-provenance-review.md#decision-ledger), [`OQ-PR4`](./decision-provenance-review.md#decision-ledger), [`OQ-PR5`](./decision-provenance-review.md#decision-ledger), [`OQ-PR12`](./decision-provenance-review.md#decision-ledger), [`OQ-PR13`](./decision-provenance-review.md#decision-ledger), [`OQ-PR17`](./decision-provenance-review.md#decision-ledger) (intake `grant-retired` in `tools/tillr-item/item/verdict.go`), and [`OQ-PR20`](./decision-provenance-review.md#decision-ledger) (`pass-inherited` / `trunk-already-red` in `tools/tillr-drain`).
  - Task `provenance-gate-check` (`D-PR3`, enforcing `D-PR1`, `D-PR2`, and [`OQ-PR22`](./decision-provenance-review.md#OQ-PR22)): initially built in `6564b02d` (`tools/gate/provenance.go`, `tools/gate/checks/provenance.json`, `tools/gate/change_checks_test.go`, and `docs/reference/gate-check-rules.md`), then migrated in `fb8301ab` and `91d695b5` so `tools/gate/checks/provenance.json` runs the fast `sh`/`awk` check (`tools/gate/provenance.sh`, `tools/gate/provenance.awk`, guarded by `tools/gate/provenance_test.go`) without building `repo-gate` while keeping `tools/gate/provenance.go` intact; only the `docs/reference/gate-check-rules.md` sync in `c5` remains to reflect the `sh`/`awk` check files.
  - Task `retire-prose-rewrite-setting` ([`OQ-PR14`](./decision-provenance-review.md#OQ-PR14)): built in `b21feee7` (removed `[prose] rewrite = true` from `.tillr.toml`).
- **Tracked in dedicated companion plans elsewhere:**
  - [`OQ-PR2`](./decision-provenance-review.md#decision-ledger): [`tillr-diff-review-plan.md`](../design/tillr-diff-review-plan.md).
  - [`OQ-PR1`](./decision-provenance-review.md#decision-ledger) (final deletion of legacy HTML block retirement) and full code deletion of `prose_rewrite.go`: [`tillr-queue-mirrors-designs.md`](../design/tillr-queue-mirrors-designs.md) Slice 5.
- **Unbuilt settled work owned by [`decision-provenance-review.md`](./decision-provenance-review.md):** refreshing `docs/reference/gate-check-rules.md` in `provenance-gate-check` `c5` to record `tools/gate/provenance.sh`, `tools/gate/provenance.awk`, and `TestProvenanceDeclMatchesAllRules` alongside `tools/gate/provenance.go` (the `D-PR3` gate check code and tests are already on `HEAD`).
- **Deferred until the owner answers the nine open questions ([`OQ-PR6`](./decision-provenance-review.md#OQ-PR6), [`OQ-PR7`](./decision-provenance-review.md#OQ-PR7), [`OQ-PR9`](./decision-provenance-review.md#OQ-PR9), [`OQ-PR10`](./decision-provenance-review.md#OQ-PR10), [`OQ-PR11`](./decision-provenance-review.md#OQ-PR11), [`OQ-PR15`](./decision-provenance-review.md#OQ-PR15), [`OQ-PR16`](./decision-provenance-review.md#OQ-PR16), [`OQ-PR18`](./decision-provenance-review.md#OQ-PR18), [`OQ-PR19`](./decision-provenance-review.md#OQ-PR19)):**
  - Each of the nine open questions in [`decision-provenance-review.md`](./decision-provenance-review.md#2-questions-for-the-owner) is a fork between keeping current `HEAD` behavior (`no_change`) and changing or removing an existing behavior. Rather than declaring speculative tasks that guess one branch of an unruled fork, `item-design-tillr-decision-provenance-review` rests on `question-open` now that both settled tasks below have landed; when the owner answers any of those nine questions in [`decision-provenance-review.md`](./decision-provenance-review.md), its git blob SHA moves past `Design stamped at` and `openDesignState` dispatches a reconciliation plan run to append any tasks the owner's ruling calls for.

## Tasks

### Task provenance-gate-check: Add the D-PR3 decision-provenance change check to tools/gate

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Provide the `provenance` fast change check declared in `tools/gate/checks/provenance.json` (`id: "provenance"`, `scope: "change"`, `tier: "fast"`, `budget_ms: 300`, `remember: false`, `command: ["sh", "tools/gate/provenance.sh"]`, `tools: ["sh", "git", "awk"]`, `reads` covering `docs/`, `tools/gate/provenance.sh`, `tools/gate/provenance.awk`, and `tools/gate/checks/provenance.json`) implemented via `tools/gate/provenance.sh` and `tools/gate/provenance.awk` over changed Markdown files under `docs/` without building or invoking `tools/gate/repo-gate` (designer's engineering choice, open to owner overturn, matching `fb8301ab` and `91d695b5`; do not revert `tools/gate/checks/provenance.json` to `repo-gate`). Keep the `tools/gate/provenance.go` (`provenanceFindings`) Go subcommand wired through `tools/gate/main.go` (`case "provenance"`) and `runChangeCheck` in `tools/gate/change_common.go` intact alongside it.
  - **c2:** Enforce `D-PR1` and `D-PR3` on added unfenced Markdown table rows inside `## Decision Ledger` sections of changed `docs/**/*.md` files: refuse (`exit 1` with `<path>:<line>:`) any added ledger row that attributes a decision to the owner (contains `owner ruling`, `owner's ruling`, `ruled by the owner`, or `ruled` / `owner` without marking the row as `designer's decision`, `designer decision`, `operator request`, `withdrawn`, or `superseded`, and without merely stating `the owner may overturn` or `awaits owner`) unless the row carries both a quotation (`"..."` or curly double quotes) and an ISO date (`YYYY-MM-DD`).
  - **c3:** Enforce [`OQ-PR22`](./decision-provenance-review.md#OQ-PR22) and `D-PR3` when `base..head` removes an unfenced `<!-- vantage: question id=<ID> ... -->` (or `oq`) directive present in `base` or transitions `<ID>` from unanswered in `base` to answered in `head` in `docs/**/*.md`: refuse (`exit 1` naming `<path>` and `<ID>`) unless the `head` version of `<path>` carries both a quotation and an ISO date (`YYYY-MM-DD`) in `<ID>`'s `## Decision Ledger` row (or inline in `<ID>`'s `**Answer:**` block when kept in place), or unless `<ID>`'s ledger row explicitly marks `<ID>` `withdrawn` or `superseded` without claiming an owner ruling.
  - **c4:** Enforce `D-PR2` and `D-PR3` in changed `docs/**/*.md` files whose `head` `## Decision Ledger` holds one or more `designer's decision` / `designer decision` rows: refuse (`exit 1` with `<path>:<line>:`) an added unfenced `**Needs your ruling:**` line whose value begins with `None`, `nothing`, or `No open questions` (case-insensitive) unless that line also discloses those designer decisions (naming `designer's decision` / `designer decision` with a count or `D-` identifiers), and refuse an added frontmatter `title:` or `# ` top-level heading that calls such a document a `ruling`.
  - **c5:** Keep `TestProvenanceDeclMatchesAllRules` in `tools/gate/provenance_test.go` (exercising the declared `sh`/`awk` command in `tools/gate/checks/provenance.json` and asserting it does not invoke `repo-gate` or require `go`) and `TestProvenanceCheck*` in `tools/gate/change_checks_test.go` covering passes (quoted and dated owner rulings, designer decisions disclosed alongside `Needs your ruling: None`, withdrawn questions, specimen fenced blocks, pre-existing unchanged lines) and exit-1 refusals for each rule in `c2`, `c3`, and `c4`; include `TestProvenance` in `tools/gate/checks/change-checks-test.json`; keep `provenance` in `TestChangeAdapterRecordsCompleteFastInventoryIncludingSkips` in `tools/gate/change_checks_test.go` (`expected` and `skipped`, since `README.md` is outside `docs/`); and update `docs/reference/gate-check-rules.md` (`covers` and the `provenance` rule row) so it records the live `sh`/`awk` fast check (`tools/gate/provenance.sh`, `tools/gate/provenance.awk`, `tools/gate/checks/provenance.json`, `TestProvenanceDeclMatchesAllRules`) alongside `tools/gate/provenance.go` (`provenanceFindings`, `TestProvenanceCheck*`).

### Task retire-prose-rewrite-setting: Turn off [prose] rewrite in .tillr.toml

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Remove the `[prose]` table (`rewrite = true`) from `.tillr.toml` so `tillr item sync` and `tillr-drain` default `ProseRewrite` to `false` in this repository per [`OQ-PR14`](./decision-provenance-review.md#OQ-PR14), leaving the `prose_rewrite.go` implementation and its unit tests intact until [`tillr-queue-mirrors-designs.md`](../design/tillr-queue-mirrors-designs.md) Slice 5 deletes legacy HTML block support.
