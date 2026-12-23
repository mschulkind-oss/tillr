---
title: "Implementation plan: Who made the decisions recorded in the tillr designs"
status: accepted
stage: DECIDED
planning-actions: none
tags: [tillr, review, provenance, decisions, plan]
summary: "Companion implementation plan for docs/tillr/decision-provenance-review.md: the D-PR3 decision-provenance gate and [prose] rewrite retirement are built and retired from active dispatch; OQ-PR19 is settled by the 2026-12-19 whale-routed circuit-breaker ruling, and only OQ-PR10 still waits on an owner answer."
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
  - Task `provenance-gate-check` (`D-PR3`, enforcing `D-PR1`, `D-PR2`, and [`OQ-PR22`](./decision-provenance-review.md#OQ-PR22)): built in `6564b02d`, migrated in `fb8301ab` and `91d695b5` to the fast `sh`/`awk` check, and fully documented in `19520522`; retired from active dispatch under [`D-PR6`](./decision-provenance-review.md#D-PR6).
  - Task `retire-prose-rewrite-setting` ([`OQ-PR14`](./decision-provenance-review.md#OQ-PR14)): built in `b21feee7` (removed `[prose] rewrite = true` from `.tillr.toml`) and retired from active dispatch under [`D-PR5`](./decision-provenance-review.md#D-PR5).
- **Tracked in dedicated plans elsewhere:**
  - [`OQ-PR2`](./decision-provenance-review.md#decision-ledger): [`tillr-diff-review-plan.md`](../design/tillr-diff-review-plan.md).
  - [`OQ-PR1`](./decision-provenance-review.md#decision-ledger) (final deletion of legacy HTML block retirement) and full code deletion of `prose_rewrite.go`: [`tillr-queue-mirrors-designs.md`](../design/tillr-queue-mirrors-designs.md) Slice 5.
  - [`OQ-PR19`](./decision-provenance-review.md#OQ-PR19): the `heavy-second-stall-policy` task in [`tillr-fallback-inventory-plan.md`](../design/tillr-fallback-inventory-plan.md). The 2026-12-19 ruling releases its question hold and requires the repeat-stall circuit breaker to route to the whale, not the owner.
- **Unbuilt settled work owned elsewhere:** [`OQ-PR9`](./decision-provenance-review.md#OQ-PR9), [`OQ-PR15`](./decision-provenance-review.md#OQ-PR15), [`OQ-PR16`](./decision-provenance-review.md#OQ-PR16), [`OQ-PR18`](./decision-provenance-review.md#OQ-PR18), and [`OQ-PR19`](./decision-provenance-review.md#OQ-PR19) remain explicitly `No` or `Partly` in the decision ledger; their implementation remains owned by the more specific designs named there. The provenance-review-owned gate and prose tasks are both complete.
- **Still open for the owner ([`OQ-PR10`](./decision-provenance-review.md#OQ-PR10)):** Whether tracked queue state should admit a document-free list or stay document-backed. Rather than declare a speculative task, the design item remains on `question-open`. When the owner answers, the design blob changes and a reconciliation plan run adds any task the chosen branch requires.

## Tasks

### Task provenance-gate-check: Add the D-PR3 decision-provenance change check to tools/gate

Complete on `HEAD`: the check, tests, fast `sh`/`awk` migration, and reference-document sync have all landed. Retired from active dispatch under [`D-PR6`](./decision-provenance-review.md#D-PR6).

- **Seat:** `build`
- **After:** none
- **Cancelled by ruling:** `docs/tillr/decision-provenance-review.md#D-PR6` — the implementation and its `docs/reference/gate-check-rules.md` sync are present on `HEAD`, so the task has no remaining repository diff.
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Provide the `provenance` fast change check declared in `tools/gate/checks/provenance.json` (`id: "provenance"`, `scope: "change"`, `tier: "fast"`, `budget_ms: 300`, `remember: false`, `command: ["sh", "tools/gate/provenance.sh"]`, `tools: ["sh", "git", "awk"]`, `reads` covering `docs/`, `tools/gate/provenance.sh`, `tools/gate/provenance.awk`, and `tools/gate/checks/provenance.json`) implemented via `tools/gate/provenance.sh` and `tools/gate/provenance.awk` over changed Markdown files under `docs/` without building or invoking `tools/gate/repo-gate` (designer's engineering choice, open to owner overturn, matching `fb8301ab` and `91d695b5`; do not revert `tools/gate/checks/provenance.json` to `repo-gate`). Keep the `tools/gate/provenance.go` (`provenanceFindings`) Go subcommand wired through `tools/gate/main.go` (`case "provenance"`) and `runChangeCheck` in `tools/gate/change_common.go` intact alongside it.
  - **c2:** Enforce `D-PR1` and `D-PR3` on added unfenced Markdown table rows inside `## Decision Ledger` sections of changed `docs/**/*.md` files: refuse (`exit 1` with `<path>:<line>:`) any added ledger row that attributes a decision to the owner (contains `owner ruling`, `owner's ruling`, `ruled by the owner`, or `ruled` / `owner` without marking the row as `designer's decision`, `designer decision`, `operator request`, `withdrawn`, or `superseded`, and without merely stating `the owner may overturn` or `awaits owner`) unless the row carries both a quotation (`"..."` or curly double quotes) and an ISO date (`YYYY-MM-DD`).
  - **c3:** Enforce [`OQ-PR22`](./decision-provenance-review.md#OQ-PR22) and `D-PR3` when `base..head` removes an unfenced `<!-- vantage: question id=<ID> ... -->` (or `oq`) directive present in `base` or transitions `<ID>` from unanswered in `base` to answered in `head` in `docs/**/*.md`: refuse (`exit 1` naming `<path>` and `<ID>`) unless the `head` version of `<path>` carries both a quotation and an ISO date (`YYYY-MM-DD`) in `<ID>`'s `## Decision Ledger` row (or inline in `<ID>`'s `**Answer:**` block when kept in place), or unless `<ID>`'s ledger row explicitly marks `<ID>` `withdrawn` or `superseded` without claiming an owner ruling.
  - **c4:** Enforce `D-PR2` and `D-PR3` in changed `docs/**/*.md` files whose `head` `## Decision Ledger` holds one or more `designer's decision` / `designer decision` rows: refuse (`exit 1` with `<path>:<line>:`) an added unfenced `**Needs your ruling:**` line whose value begins with `None`, `nothing`, or `No open questions` (case-insensitive) unless that line also discloses those designer decisions (naming `designer's decision` / `designer decision` with a count or `D-` identifiers), and refuse an added frontmatter `title:` or `# ` top-level heading that calls such a document a `ruling`.
  - **c5:** Satisfied on trunk (`19520522`): `docs/reference/gate-check-rules.md` lists `tools/gate/provenance.sh` and `tools/gate/provenance.awk` in `covers:` and its `provenance` enforcement row records the live `sh`/`awk` declaration and tests alongside `provenanceFindings`. `TestProvenanceDeclMatchesAllRules`, `TestProvenanceCheck*`, `TestProvenance`, and the complete fast-inventory expectation remain intact and passing.

### Task retire-prose-rewrite-setting: Turn off [prose] rewrite in .tillr.toml

Already implemented and verified on trunk (landed in `b21feee7`, `chore: turn off prose rewrite in .tillr.toml`): [`.tillr.toml`](../../.tillr.toml) has no `[prose]` table (`rg '^\[prose\]' .tillr.toml` returns no matches), and `settings.Prose` (`type Prose struct{ Rewrite bool }` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)) defaults `Rewrite` to `false`. Retired from active dispatch via designer reconciliation ([`D-PR5`](./decision-provenance-review.md#D-PR5)) so fresh syncs do not re-queue a no-op build.

- **Seat:** `build`
- **After:** none
- **Cancelled by ruling:** `docs/tillr/decision-provenance-review.md#D-PR5` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): criterion `c1` already landed on trunk in `b21feee7` (removing `[prose]` / `rewrite = true` from `.tillr.toml` so `settings.Prose.Rewrite` defaults to `false`), leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Satisfied on trunk (`b21feee7`): the `[prose]` table (`rewrite = true`) is removed from [`.tillr.toml`](../../.tillr.toml), so `settings.Prose` (`type Prose struct{ Rewrite bool }` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go)) defaults `Rewrite` to `false` (and `SyncInput.ProseRewrite` in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) carries that default) per [`OQ-PR14`](./decision-provenance-review.md#OQ-PR14), leaving [`tools/tillr-item/item/prose_rewrite.go`](../../tools/tillr-item/item/prose_rewrite.go), [`tools/tillr-item/item/prose_rewrite_test.go`](../../tools/tillr-item/item/prose_rewrite_test.go), and [`tools/tillr-drain/internal/docintake/prose_rewrite.go`](../../tools/tillr-drain/internal/docintake/prose_rewrite.go) intact until [`tillr-queue-mirrors-designs.md`](../design/tillr-queue-mirrors-designs.md) Slice 5 ([`qm5`](../design/tillr-queue-mirrors-designs-plan.md#task-qm5-delete-item-side-html-comment-machinery-and-every-drain-caller)) deletes legacy HTML block support.
