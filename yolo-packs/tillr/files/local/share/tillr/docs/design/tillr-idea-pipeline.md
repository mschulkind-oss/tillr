---
title: "The Idea Pipeline: From Owner Sentence to Landed Commit"
status: accepted
stage: DECIDED
updated: 2026-12-22
tags:
  - tillr
  - pipeline
  - observatory
  - design
  - queue
summary: "Partly built design for turning an owner sentence into ranked work, routing open design questions, ordering prerequisite work, and drawing item lineage in the observatory: intake, question holds, express lanes, item kinds, and the derived_from writer are built; the lineage schema hardening, removal of the overturned finish-only edge, and lineage views remain."
next: "Implement the two remaining build tasks in tillr-idea-pipeline-plan.md (retire the overturned after edge and add lineage views), then promote both documents to stage: BUILT on item-design-tillr-idea-pipeline's completion pass."
---

# The Idea Pipeline: From Owner Sentence to Landed Commit

> **Delivered copy.** This is `docs/design/tillr-idea-pipeline.md` from this repository at commit `dff5efbf7e` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-idea-pipeline.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Partly built. [Section 5](#5-what-is-built-and-what-is-not) names each part's state, and
[Section 8](#8-remaining-work) writes out the two units that remain.

- **Built:** clean intake (`tillr-item idea` and the observatory's `POST /api/v1/ideas`), the
  numbered question hold, reserved express lanes (`[lanes] express` in
  [`.tillr.toml`](https://github.com/mschulkind-oss/tillr/blob/main/.tillr.toml), [OQ-IP4](#61-settled-decisions)), the
  [`scouted-design@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/scouted-design@v1.json) workflow template
  ([OQ-IP1](#61-settled-decisions)), and the idea's design-seat turn and pre-gate checks.
- **Remaining:** hardening the typed `blocked_by` / `derived_from` store invariant, retiring the
  overturned `after` edge, and building the lineage tree on the Item page, Dependency Graph page,
  and `tillr view status --tree`.

> **In short.** Record every owner idea immediately as an idea item in `.tillr/state.db` without dirtying `/workspace`, evolve it through `derived_from` edges into design items and fenced build items under the closed seven-state model, route open questions through Vantage back into designer revisions, and render that item-and-edge graph as a lineage tree in the observatory.

**Why it matters.** An idea that lives only in a conversation has to be retold by whoever coordinates the work. Capturing intake, decomposition, and question turnarounds in the store and tracked documents removes that retelling and keeps momentum continuous from raw thought to landed commit.

**The shape.** A clean `.tillr/intake/` writer (`tillr-item idea` - **built**), an autonomous idea design turn and `scouted-design@v1` workflow (**built**; saved ideas run as single-node `design`-seat turns unless `scouted-design@v1` is selected), answers that reach a design as review comments delivered to its designer session ([designer sessions](../reference/tillr-designer-sessions.md), **built**), the remaining `tillr-item` hardening (`items.kind` is **built**; the typed `blocked_by` / `derived_from` migration is **partly built**, and the overturned ordering-only `after` edge must be retired), and a `LineageTree` view in `tillr-view` (**not built**).

**Start at [§5](#5-what-is-built-and-what-is-not)** for the state of each part, and [§8](#8-remaining-work) for the two unbuilt lineage units; read [§1](#1-item-kinds-states-and-edges) and [§2](#2-the-pipeline-and-one-writer-rules) for the store invariants.

**Needs your ruling:** None; all `OQ-IP*` rows (including [`OQ-IP5`](#OQ-IP5)) are settled in [§6.1](#61-settled-decisions), and the designer decisions in the ledger remain overturnable by the owner; [`D-IP7`](#D-IP7) is already overturned by [`OQ-IP5`](#OQ-IP5) (the earlier ones are catalogued in [the decision-provenance review](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md)).

**Reads with:** [observatory-actions.md](../reference/observatory-actions.md#idea-intake-and-the-design-turn) (terminal and browser intake, verbatim text files, and owner-selected place; takes precedence over this pipeline for saving ideas), [observatory-redesign.md](../reference/observatory-redesign.md) (the observatory's linked pages), [tillr-designer-sessions.md](../reference/tillr-designer-sessions.md) (Vantage review-comment delivery to resumed designer sessions), [tillr-queue-persistence.md](../reference/tillr-queue-persistence.md) and [tillr-queue-mirrors-designs.md](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md) (child items declared in tracked documents, and the companion-plan ruling [`OQ-QM1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM1)), [the item-states reference](../reference/tillr-item-states.md) (the seven-state projector), [tillr-selfhosted-build.md](tillr-selfhosted-build.md) (restart and build substrate), and [tillr-intake-paths.md](tillr-intake-paths.md) (the other doors work enters by).

## 1. Item Kinds, States, and Edges

> **Tree state:** `items.kind` (`2ace506c`), typed `item_edges(item_id, blocked_by, kind)` with `PRIMARY KEY (item_id, blocked_by, kind)` (`tools/tillr-item/schema/schema.go`), `migrateItemEdgesTypedPK` (`SchemaVersion = 9` in `tools/tillr/store/schema.go`, installing `idx_item_derived_parent ON item_edges(item_id) WHERE kind = 'derived_from'`), the first-import `derived_from` writer (`AddDerivedFromEdge` / `writeDerivedFromIfTargetExists` in `tools/tillr-item/item/place.go`), and scheduling-reader exclusion of `derived_from` (`d22591be`, `795f2911`) are **built**. The edge table keeps the physical `blocked_by` column name for every target; `tools/tillr-item/schema/schema.go` does not yet declare `idx_item_derived_parent` in its base DDL, and legacy `after` support (`EdgeKindAfter`) still remains to be retired after owner ruling [`OQ-IP5`](#OQ-IP5). Treat `blocked_by` as the only scheduling edge kind and `derived_from` as lineage.

Each package registers its own DDL via `RegisterDDL`. `items.kind` is a store-backed column, ideas are stamped `idea` by `tillr-item idea`, and `from` is written once as `derived_from` by the sync import path. The lineage surface remains unbuilt (Section 8).

Per [the item-states reference](../reference/tillr-item-states.md), **no new lifecycle status strings are added**. Every row projects into the closed seven-state enum (`not_started`, `in_queue`, `working`, `blocked`, `landed`, `resolved_elsewhere`, `closed`). Pipeline stages are distinguished instead by an `items.kind` column (`'idea' | 'design' | 'build'`); legacy rows resolve through the repository's declared default kind rather than from an item-id prefix.

| `items.kind` | Artifact owned (`1:1`) | Entry | Active and held | Terminal state |
| :--- | :--- | :--- | :--- | :--- |
| **`idea`** | `.tillr/intake/<item_id>.txt` (immutable verbatim owner words) | Saved at the owner-selected place; `/workspace` stays git-clean. | A design-seat turn, with scouts when the workflow proposes them ([OQ-IP1](#61-settled-decisions)). | `resolved-elsewhere` (`resolves_via` naming its derived `design` or `build` ids), or `landed` when a single-document idea commits its document directly. |
| **`design`** | `docs/design/<slug>.md` | Declared next to its idea; owner answers make it express work. | Drafts or revises `docs/design/<slug>.md`. A draft with open questions lands on `main` (so Vantage serves it) and the item is held on `question-open`. | `landed` once the document has no open question and its derived items are declared. |
| **`build`** | Code and document paths plus `item_criteria` | Declared when its parent `design` has no open question (or held via a `blocked_by` dependency edge). | A worker edits inside a lane worktree; the gate judges the candidate. | `landed` when the lander advances `refs/heads/main`; `resolved-elsewhere` (with pointer) or `closed` (with reason) if dropped. |

**Typed edges (`item_edges`).** One untyped `blocked_by` list cannot separate scheduling prerequisites from lineage: sibling builds chained by prerequisites would masquerade as parent-child, while cross-tree prerequisites would create multi-parent diamonds. `D-IP2` therefore settles one typed table whose logical shape is `(item_id, target_id, kind)`, with a partial unique index enforcing one `derived_from` parent per child. The current implementation retains the physical target-column name `blocked_by` during migration; readers and writers must interpret it through `kind`. Existing untyped rows mean `blocked_by`.

- **Prerequisite edge (`blocked_by`):** `item_id` needs `target_id`'s delivered outcome. It is satisfied by `landed`, by a confirmed `resolved-elsewhere`, or by a verified `closed` outcome whose finding proves the requested deliverable (for example a verified no-change judgment). Otherwise the dependent remains blocked. Closing an item with open dependents is refused until the caller closes, removes, or reparents those dependents, so a close cannot manufacture an unhandled closed-blocker limbo.
- **Lineage edge (`derived_from`):** `item_id` was spawned from `target_id`. It is written once by `tillr-item sync` when the first import names an existing parent, never inferred by `tillr-view`, and never gated on by `tillr-drain`. It forms a strict cycle-free, single-parent forest.
- **Retired ordering-only edge (`after`):** `D-IP7` once proposed a finish-only edge for writer separation. [`OQ-IP5`](#OQ-IP5) overturned it. New work must refuse `after` edges; overlapping writer fences, queue order, and sequencing are planner concerns rather than dependencies. The migration archives each legacy `after` row in a store event, then deletes the row. Archival preserves the dependency record without treating writer sequencing as an outstanding deliverable.

Across `tillr-item`, `tillr-drain`, and `tillr-view`, lineage readers explicitly select `derived_from`, while scheduling readers explicitly select `blocked_by`. Validation refuses self-dependencies, missing targets, scheduling cycles, a second lineage parent, and lineage cycles. `--after <item>` remains queue placement and is not an edge kind.

## 2. The Pipeline and One-Writer Rules

Scouting and designing inside one idea are nodes of one item's workflow, not separate items. A single-document design workflow uses [`scouted-design@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/scouted-design@v1.json): its read-only `open` node on the design seat proposes scouts only when their work must be planned, fenced, or judged apart. Otherwise it proposes nothing, and `write` may use sub-agents of its own. A proposal replaces the unstarted `write` node with [`design-from-scouts@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/design-from-scouts@v1.json), whose read-only scout nodes each produce a findings file; its writing `join` node reads every file from its recorded producer. The [item-graph rule](../reference/tillr-item-graphs.md#the-words) separates workflow nodes from child sessions. Lineage between items remains for separate deliverables: several design documents or the build work derived from a design.

`scouted-design@v1` is the default for `design`-seat `tillr-item request` filings (`tools/tillr-item/item/request.go`); `tillr-item idea` leaves `workflow` unset, so a saved idea runs as a single `design`-seat turn unless `workflows.default.design` is configured (`tools/tillr-drain/drain/idea.go`, `tools/tillr-drain/drain/workflow_defaults.go`).

| Stage | Actor | Authority and action | Failure or ambiguity |
| :--- | :--- | :--- | :--- |
| **1. Intake** | Owner via `tillr-item idea`, or the observatory with writes enabled | Flushes `.tillr/intake/<id>.txt`, then creates the idea and intake record together at the selected place with zero pre-scouting. | A store failure leaves the words file and names it in the refusal; `/workspace` tracked files are untouched. |
| **2. Open and scout** | `tillr-run exec` (`open` on the design seat; any proposed scouts on the scout seat) | Reads the intake words. May replace `write` with up to eight bounded read-only scouts and `join`; each scout writes its own `findings` output under its run directory. | No proposal leaves `write` in place. A scout that commits holds the item as `boundary-scope-escape`; a missing findings file holds it as `node-output-missing`. Neither releases `join`. |
| **3. Paired design** | `tillr-run exec` (`write` or `write/join` on the design seat) | Consumes the verbatim intake and every wired findings file; writes `docs/design/<slug>.md`. Separate `design` or `build` deliverables are declared in tracked documents, each naming its idea in `from` ([OQ-IP1](#61-settled-decisions), `D-IP6`). | A document check failure fails the gate, and `main` does not move. |
| **4. Build** | `tillr-run exec` (a build seat) | Runs in an isolated lane worktree against the item's criteria once its design has no open question, every `blocked_by` target has produced its required deliverable. | A refused candidate goes back to its worker with the evidence. |
| **5. Gate and land** | `tillr-gate`, then `tillr-land`, driven by `tillr-drain` | Judges the candidate, lands one commit on `main` under the serial landing lock, and sets the item's state. | A merge conflict or landing check failure aborts before `main` moves. |

| State surface | Single writer | Why |
| :--- | :--- | :--- |
| `/workspace/.tillr/state.db` (`items`, `item_edges`) | `tillr-drain` and the operator, through `tillr-item` | Lanes never open the live store; a child item enters it only when sync reads its declaration from a landed document. |
| `.tillr/intake/<item_id>.txt` | `tillr-item idea` (write-once) | Preserves the owner's exact words outside tracked paths, so intake never dirties the checkout. |
| `docs/design/<slug>.md` and code | The owning item's lane, through the lander | Keeps `refs/heads/main` gated on every revision. |

## 3. The Questions Path

1. **Canonical source, zero duplication.** Per [OQ-OBD2](../reference/observatory-design.md#why-its-this-way) and [OQ-OBD6](../reference/observatory-design.md#why-its-this-way), questions and rulings live in `docs/design/<slug>.md`, never in a SQLite `questions` table. They are read from Vantage's planning index (`tools/tillr/vantage/vantage.go`).
2. **How the observatory shows a question hold.** When an item's `design_doc` has unanswered questions, `tillr-drain` records a `hold` decision with `reason: "question-open"` naming the first open question (`tools/tillr-drain/drain/plan.go`), without rewriting `items.state`, and the observatory renders that hold on Home, Items, Item and Questions (`tools/tillr-view/waiting.go`, [observatory-redesign.md](../reference/observatory-redesign.md)).
3. **How answers return.** An owner's answer reaches a design as a Vantage review comment, which the loop delivers to the document's last designer session ([designer sessions](../reference/tillr-designer-sessions.md); `tools/tillr-drain/drain/comment_intake.go`, `comments.go`). Vantage never writes repository files, so nothing saved there can dirty the checkout or stop the loop ([OQ-IP2](#61-settled-decisions)).
4. **Turnaround.** Work the owner is waiting on - a new idea, or answers to a design - runs on express lanes that do not count against the lane cap ([OQ-IP4](#61-settled-decisions)). The designer writes the owner's rulings into the document; once it has no open question, the build items it declares are dispatchable.

## 4. The Tree View in the Observatory

> **Tree state:** **Not built** ([Section 8](#show-an-ideas-lineage-tree-on-the-item-page-and-in-status)). `tools/tillr-view/serve.go` queries only `blocked_by` from `item_edges`, `tools/tillr-view/status.go` has no `--tree` flag, and the Item page lists flat `idea.outcomes` derived from `placed_from` event receipts (`tools/tillr-view/idea_words.go`).

The tree belongs on the Item page and the Dependency Graph page of [the observatory reference](../reference/observatory-redesign.md) (`ItemRunPages.tsx`, `DependencyGraph.tsx` in `tools/tillr-view/web/src/components/`), and `--tree` belongs on `tillr view status`.

- **`LineageTree` on the Item page (rendered when `derived_from` or `derived_children` is non-empty):** Walks `derived_from` up to the root idea and draws the full descendant tree (`idea -> design* -> build*`) with connector guides, `kind` chip, three-way state (color, word and glyph), `rank`, the held question and its Vantage link on held `design` nodes, and a leaf completion counter (`2 / 5 build items landed`). Completed ancestors (`resolved elsewhere`, `landed`) stay visible inside `LineageTree` so provenance never disappears as work finishes; clicking any node opens that item's page.
- **Dependency Graph page:** draws `derived_from` edges in a style distinct from scheduling dependency edges (`blocked_by`).

| Wire / CLI surface | Added fields | Partial-data and truthfulness contract ([observatory-design.md](../reference/observatory-design.md#truthfulness-and-provenance-contract)) |
| :--- | :--- | :--- |
| `/api/v1/snapshot` (`items[]`), `/api/v1/items/{id}`, `tillr view status --tree` | `kind` (`"idea" \| "design" \| "build"`), `derived_from` (`string \| null`), `derived_children` (`string[]`), `resolves_via` (`string[]`, empty `[]` when `items.resolves_via` is empty and `[resolves_via]` when non-empty), `question_summary` (`{open, epistemic_state} \| null`) | **Standalone rows:** `derived_from: null, derived_children: []` render with no empty tree chrome. **Missing parent id:** renders an explicit `unknown parent: <id>` (`absent` badge) root stub, never dropped. **Live split (`working`, `derived_children: []`):** renders `deriving items (run live)`. **Missing or unreadable `design_doc`:** `question_summary.epistemic_state = "unreadable"` (defect badge), never `0 questions`. CLI and HTTP counts match ([OQ-OBD3](../reference/observatory-design.md#why-its-this-way)). |
| `tillr item show` (`tools/tillr-item/item/show.go`) | `kind`, `derived_from` (`string \| null`), `derived_children` (`string[]`), `question_summary` (`{open, epistemic_state} \| null`); preserves existing `resolves_via` (`string`, `itemPayload.ResolvesVia` in `tools/tillr-item/item/apply.go`) so `item.record` materialization and terminal-evidence callers stay intact | Strict `Show` / `ShowWithQuestions` keeps its existing `design-doc-missing` rejection when `design_doc` is absent on disk; `ShowWithQuestionsAllowMissingDesignDoc` (`landedGraduation` / missing doc) and unreadable-source errors emit `question_summary: {open: 0, epistemic_state: "unreadable"}` (never a known `0`), readable docs emit `{open: N, epistemic_state: "known"}`, and items without `design_doc` emit `question_summary: null`. |

## 5. What is built and what is not

Each module owns its own tables (`RegisterDDL`); there is no single schema number.

- **Clean intake: built.** `tillr-item idea` saves the words and the place
  (`tools/tillr-item/item/idea.go`, `TestIdeaUniqueIDAndTitle` in
  `tools/tillr-item/item/idea_test.go`), and the observatory saves an idea through it
  (`tools/tillr-view/serveidea.go`, `TestIdeasHTTPSavesWordsAndShowsIntake` in
  `tools/tillr-view/idea_internal_test.go`). The saved row's `kind` is `idea` in the store, and
  the observatory reads that field rather than inferring it from `idea_intake`.
- **Item kinds and the typed lineage writer: built in part.** `items.kind` is stored (`2ace506c`) and saved ideas are stamped `idea`; `item_edges(item_id, blocked_by, kind)` with `PRIMARY KEY (item_id, blocked_by, kind)`, `EdgeKindDerivedFrom`, `migrateItemEdgesTypedPK` (installing `idx_item_derived_parent` in `tools/tillr/store/schema.go`), first-import `derived_from` writing (`tools/tillr-item/item/place.go`, `sync.go`, `sync_design.go`), and scheduling-reader filtering of `derived_from` are landed (`d22591be`, `795f2911`). The remaining store task (`Task ip1`) declares `idx_item_derived_parent` in `tools/tillr-item/schema/schema.go` and removes legacy `after` support rejected by [`OQ-IP5`](#OQ-IP5). The idea page still uses flat placement outcomes until the lineage view (`Task ip2`) lands.
- **The numbered question hold: built.** The `question-open` hold and its Vantage index
  reader are in `tools/tillr-drain/drain/plan.go`, `tools/tillr-drain/drain/schema.go` and
  `tools/tillr/vantage/vantage.go`, and `tools/tillr-view/waiting.go` surfaces the held question.
- **The lineage tree and `--tree`: not built.** It needs the typed edge.
- **Answer return: built as review comments.** An owner's answer reaches a design as a review
  comment, which the loop delivers to the document's last designer session
  ([designer sessions](../reference/tillr-designer-sessions.md)).
- **Autonomous idea and design runs: built.** [`scouted-design@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/scouted-design@v1.json)
  and [`design-from-scouts@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/design-from-scouts@v1.json) are
  built (`TestScoutedDesignWorkflowLoop` in `tools/tillr-drain/drain/scouted_design_test.go`) and
  default for `design`-seat requests (`tools/tillr-item/item/request.go`), reserved express lanes
  are live (`[lanes] express` in [`.tillr.toml`](https://github.com/mschulkind-oss/tillr/blob/main/.tillr.toml), `tools/tillr-drain/drain/express_test.go`),
  and saved ideas stage on the `design` seat (as a single-node run unless a default
  design workflow is configured) and pass pre-gate candidate checks (`words-missing`,
  `words-altered`, `idea-no-outcome` in `tools/tillr-drain/drain/idea.go`,
  `TestIdeaStageCarriesWordsGuideAndInstructions` and `TestIdeaCandidateChecksBeforeGate` in
  `tools/tillr-drain/drain/idea_test.go`).
- **Child items: declared in tracked Markdown.** `D-QP3` of
  [queue persistence](../reference/tillr-queue-persistence.md#why-its-this-way): a child
  item exists only in tracked Markdown (`from` names its idea).
  [`OQ-QM1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM1) companion `<topic>-plan.md` sync is built,
  and [`tillr-idea-pipeline-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-idea-pipeline-plan.md) is this design's companion plan.

## 6. Decisions and Open Questions

### 6.1 Settled Decisions

| ID | Ruling | Why |
| :--- | :--- | :--- |
| `D-IP1` | Keep the closed seven-state item model; add `items.kind` (`idea`, `design`, `build`, defaulting legacy rows through the repository's declared kind). *(Built in the store and intake path; the remaining work is using it consistently across lineage surfaces.)* | Preserves the single-projector guarantee while distinguishing intake, design, and code stages. |
| `D-IP2` | **Designer's decision; the owner may overturn this.** Change `item_edges` to the logical shape `(item_id, target_id, kind)`, covering prerequisite `blocked_by` and single-parent lineage `derived_from`; enforce one lineage parent with a partial unique index, and make `tillr-drain` gate only on `blocked_by`. *(Partly built on `HEAD` in `d22591be` and `795f2911`: `item_edges(item_id, blocked_by, kind)` with `PRIMARY KEY (item_id, blocked_by, kind)` in `tools/tillr-item/schema/schema.go`, `migrateItemEdgesTypedPK` installing `idx_item_derived_parent` in `tools/tillr/store/schema.go`, first-import `derived_from` writer in `tools/tillr-item/item/place.go`, and `derived_from` exclusion in scheduling readers exist; base-DDL index declaration and retiring legacy `after` edges remain in [Section 8](#8-remaining-work).)* | Separates strict tree genealogy from scheduling prerequisites in one event-logged table. [`OQ-IP5`](#OQ-IP5) rejects the formerly proposed finish-only kind. |
| `D-IP3` | Intake is governed by [observatory-actions](../reference/observatory-actions.md#idea-intake-and-the-design-turn): `.txt` words files, terminal and browser saving, and an owner-selected place, with no reserved rank prefix. *(Built in `tools/tillr-item/item/idea.go` and `tools/tillr-view/serveidea.go`.)* | One intake rule, stated where the observatory's write actions are specified. |
| `D-IP4` | Each `design` item owns one `docs/design/<slug>.md`; a draft with open questions lands on `main` and the item is held until none is open. *(Built as a planner hold: the planner holds `in-queue` items with `reason: "question-open"` from Vantage's live index in `tools/tillr-drain/drain/plan.go` without rewriting `items.state`; on 2026-11-27 [`OQ-PR8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR8) ruled Option B - an unanswered question holds only the steps that depend on its answer, designed in [`tillr-per-step-question-holds.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-per-step-question-holds.md), alongside `D-QM10` of [`tillr-queue-mirrors-designs.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#decision-ledger).)* | Makes drafts immediately readable in Vantage while keeping unruled designs visible instead of prematurely archiving them as `landed`. |
| `D-IP5` | Keep questions canonical in `docs/design/<slug>.md`. Owner answers arrive as Vantage review comments delivered to the document's resumed designer session ([designer sessions](../reference/tillr-designer-sessions.md); `tools/tillr-drain/drain/comment_intake.go`, `comments.go`). **Rejected:** carrying answers through a store mail row. *(Built.)* | Avoids duplicating question prose in SQLite ([OQ-OBD2](../reference/observatory-design.md#why-its-this-way)) while delivering review comments straight to the session that holds the design context. |
| `D-IP6` | A child item is declared in tracked Markdown (`D-QP3` of [queue persistence](../reference/tillr-queue-persistence.md#why-its-this-way)), moving from in-document blocks to companion `<topic>-plan.md` files once [`OQ-QM1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM1) of [the queue mirrors the designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md) is built. **Rejected:** a run-emitted manifest of child items applied to the store after landing. | Preserves single-writer store safety and prevents failed or rejected runs from leaking orphan child items onto the board. |
| <a id="D-IP7"></a>`D-IP7` | **Overturned by owner ruling [`OQ-IP5`](#OQ-IP5) (2026-12-02).** Previously added an ordering-only `after` (`--after-item`) edge alongside `blocked_by` while keeping `blocked_by` held on `closed`. Under [`OQ-IP5`](#OQ-IP5), canceling an item with open dependents is refused up front instead of leaving dependents in a closed-blocker limbo; every dependency is a dependency on a deliverable (code, verified judgment/answers, or confirmed already-fixed resolution), not a separate finish-only `after` edge. | Superseded by owner ruling [`OQ-IP5`](#OQ-IP5) (2026-12-02). |
| OQ-IP1 | Scouting and designing inside one idea are nodes of one item's workflow, [`scouted-design@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/scouted-design@v1.json): the read-only `open` designer may propose replacing the unstarted `write` node with scouts and `join`, as [item graphs](../reference/tillr-item-graphs.md#bounded-graph-proposals-and-the-planner-quick-way) allow. Lineage between items is for separate deliverables; a separate design item is created only when the idea splits into several documents. **Rejected:** a second item for every idea. *(Workflow built in `config/tillr/workflows/scouted-design@v1.json` and `tools/tillr-drain/drain/scouted_design_test.go`, and default for `design` requests in `tools/tillr-item/item/request.go`; `tillr-item idea` does not set `workflow` on saved ideas.)* | The owner's stated flow is one item whose first node is a designer that may fan out to scouts, and item graphs express that as a template inside one item. Designer's decision, 2026-11-15; the owner may overturn it. |
| OQ-IP3 | Withdrawn. Items are listed in rank order on the Items page, and lineage and dependencies are drawn on the dependency graph page of [the observatory redesign](../reference/observatory-redesign.md); there is no separate tree lens on a queue list. | Designer's decision, 2026-11-15; the owner may overturn it. |
| OQ-IP4 | Work the owner is waiting on, a new idea or answers to a design, runs on lanes that do not count against the lane cap. Nothing running is stopped to make room. **Rejected:** a shared pool, and stopping a build run. *(Built: `[lanes] express` in [`.tillr.toml`](https://github.com/mschulkind-oss/tillr/blob/main/.tillr.toml), `tools/tillr-drain/drain/express_test.go`.)* | The owner ruled this on 2026-11-15; it is recorded as `D-IG10` in [item graphs](../reference/tillr-item-graphs.md#why-its-this-way). |
| OQ-IP2 | Withdrawn. Vantage never writes to the repository; the only thing it changes is deleting the response files an agent leaves in its inbox, which git ignores. An owner's answer or comment reaches the tree only when an agent records it in the document, so nothing saved in Vantage can dirty the checkout or stop the loop, and no harvest or watcher is needed. | Owner ruling, 2026-11-16. |
| <a id="OQ-IP5"></a>[`OQ-IP5`](#OQ-IP5) | **Owner ruling (2026-12-02, overturns [`D-IP7`](#D-IP7)):** (1) Refuse canceling/closing an item that still has open dependents - force the caller to confront those dependents immediately (close them, remove the dependency, or reparent them) rather than leaving them in a closed-blocker hold; (2) every dependency is a dependency on a deliverable, which need not be code (it can be code, verified judgment/answers such as a verified `no_change` outcome, or a confirmed already-fixed `resolved-elsewhere` resolution), so verified already-fixed and verified deliverable outcomes unblock dependents automatically; (3) reject the separate finish-only `after` ("dependency that is not a dependency") edge - two tasks touching the same area is a planner/fencing concern, not a dependency. | Owner's verbatim words (2026-12-02): *"if you try to cancel something that another task depends on, you should need to confront those other tasks immediately, and the cancel shouldn't even be allowed, because there's not actually a right answer here. if an investigation finds nothing to change, that's a real outcome, there shouldn't need to be any handling, but why would something depend on a bug fix that may need no change? something bad happened already to get there. in the already fixed case, if we can really identify that, clearly that should unblock downstream no brainer. ... if a task depends on another, it MUST have a deliverable, but that need not always be code, it could be judgement, answers, etc."* |

### 6.2 Open Questions

None - all open questions in this document are settled (see [Section 6.1](#61-settled-decisions)).

## 7. What This Design Does Not Cover

- **Browser intake:** Governed by [observatory-actions](../reference/observatory-actions.md#browser-writes), not excluded. With `--write`, the observatory runs the terminal writer for saving ideas and moving items; its own store handle remains read-only. Vantage remains a separate reading and review surface.
- **Spend display, token budgets, or cost-based stopping:** Spend UI is iceboxed per [OQ-OBD4](../reference/observatory-design.md#why-its-this-way), and `.tillr/state.db` records `usage_cost_usd` without gating dispatch.
- **Self-hosted binary compilation and reload mechanics:** Governed by [tillr-selfhosted-build.md](tillr-selfhosted-build.md) ([OQ-SH1](tillr-selfhosted-build.md#decision-ledger) through [OQ-SH3](tillr-selfhosted-build.md#decision-ledger)).

## 8. Remaining work

Two units are left, and the second waits on the first. They are implementation tasks in the
[companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-idea-pipeline-plan.md), under the companion-plan rule
[`OQ-QM1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM1); this design carries no hidden item
directive.

### Finish the typed-lineage store invariant and retire `after`

Most of `D-IP1` and `D-IP2` is already shipped. The store has `items.kind`, idea intake stores
`kind = idea`, and the observatory reads that field from the store instead of identifying an
idea from `idea_intake`. `item_edges.kind` and the `derived_from` kind also exist, and sync writes
a first-import `derived_from` edge when `from` names an item already in the store. It preserves
that parent on later syncs and writes no lineage edge for a missing parent. The still-flat idea
page retains `placed_from` only as the historical placement/outcome receipt described in
[observatory actions](../reference/observatory-actions.md#staging-gate-refusals-and-outcomes);
that receipt is not the lineage edge.

The remaining store work is therefore narrower: complete migration and database invariants for
the two surviving edge kinds, make every scheduling reader select `blocked_by` explicitly, and
retire the finish-only `after` kind rejected by [`OQ-IP5`](#OQ-IP5). The desired logical shape
remains `(item_id, target_id, kind)`: `blocked_by` is a prerequisite edge and `derived_from` is
the child's single parent. The current database still uses the historical `blocked_by` column
as the target column; the migration must preserve that compatibility without losing either
kind. Lineage display remains the separate second unit below.

**Outcomes:**

- Preserve the shipped `items.kind` and idea-stamping behavior while migrating every existing
  and new store to the completed edge invariant.
- Preserve the shipped first-import `derived_from` writer and make its single-parent and
  cycle-free guarantees database-enforceable where practical and refusal-enforced elsewhere.
- Select `blocked_by` explicitly in every scheduling reader, and archive then remove legacy
  `after` rows rather than interpreting finish-only sequencing as a deliverable dependency.

- **c1:** The `items.kind` behavior described in [Section 5](#5-what-is-built-and-what-is-not)
  remains unchanged: supported kinds, the repository's declared default for legacy rows, and
  `idea` for `tillr-item idea` all have store-backed tests.
- **c2:** The completed edge migration retains every existing `blocked_by` and `derived_from`
  edge. Untyped rows become `blocked_by`; each item has at most one `derived_from` target, and a
  legacy `after` row is archived in a store event and deleted, never silently converted to a
  prerequisite.
- **c3:** A second `derived_from` edge, a self-lineage edge, or lineage that would form a cycle is
  refused with a message that names the child and parent. The migration installs the partial
  unique index for one `derived_from` parent per child.
- **c4:** The shipped first-import writer remains write-once: an existing `from` target creates
  the lineage edge, later sync never rewrites it, and an absent target writes no edge and raises
  no finding. Tests protect those semantics across the migration.
- **c5:** The planner, waiting face, and every other scheduling reader select `blocked_by` only,
  never `derived_from` or legacy `after`; every affected module passes against an upgraded store.
- **c6:** The observatory continues to read `kind` from the store. [Section
  5](#5-what-is-built-and-what-is-not) remains the explicit inventory of the shipped kind and
  lineage writer versus the unbuilt database hardening and lineage display.

**Agent Details:**

- **Paths:** `tools/tillr/`, `tools/tillr-item/`, `tools/tillr-store/`, `tools/tillr-drain/`,
  `tools/tillr-view/`, and the mirror of each under `yolo-packs/tillr/files/local/share/tillr/`
  (`tillr/`, `tillr-item/`, `tillr-store/`, `tillr-drain/`, `tillr-view/`). Do **not** edit
  `docs/design/` inside this `build`-seat task (`DesignDocumentRule`).
- **Ref:** [Section 1](#1-item-kinds-states-and-edges), `D-IP1`, `D-IP2`, and the owner ruling [`OQ-IP5`](#OQ-IP5) in
  [Section 6.1](#61-settled-decisions).
- **Where:** the item tables are in `tools/tillr-item/schema/schema.go`, registered through
  `RegisterDDL`; edge constants and writer logic are in `tools/tillr-item/item/`. `item_edges` is read in `tools/tillr-drain/drain/`, `tools/tillr-view/`,
  `tools/tillr-store/` and `tools/tillr/store/`, and every one of those queries must name the
  edge kind. The `from` receipt is written in `tools/tillr-item/item/place.go`. The view's
  derived kind is set in `tools/tillr-view/serve.go`. Fixtures that build `item_edges` are
  `tools/tillr-view/testdata/serve-fixture.sql` and `tools/tillr-item/testdata/legacy-autoqa.sql`.
  Run `just pack-sync` after the last source edit and commit the regenerated mirror.
- **Verify:** Add `tillr-item` tests for the schema change, the single-parent and cycle refusals,
  and sync's first-import edge. Add a test that a fixture store taken through the change keeps
  every dependency. Run the Go suites of each of the five modules.

### Show an idea's lineage tree on the item page and in status

Once the store records where each item came from, the owner should be able to open any item
and see the whole tree it belongs to: the idea it started as, the designs cut from it, the
builds cut from those, and how many have landed. [Section 4](#4-the-tree-view-in-the-observatory)
specifies that tree and its truthfulness rules. The tree goes on the item page and on the
dependency graph page of [the observatory reference](../reference/observatory-redesign.md), and
a terminal reader gets the same counts from the status face.

**Outcomes:**

- Draw an item's full lineage on its page, with finished ancestors kept in view.
- Draw lineage edges on the dependency graph page, distinct from dependency edges.
- Give the terminal the same tree and the same counts as the page.

- **c1:** The item snapshot and item page carry `kind`, `derived_from` (an id or null) and
  `derived_children` (a list of ids) for every item.
- **c2:** An item with a parent or children shows its whole tree on its page, from the root idea
  down. Each node shows its kind, its state in word and glyph, and links to its own page. The
  tree also shows a count of landed leaf items.
- **c3:** A parent id the store does not hold is drawn as an `unknown parent: <id>` root, and is
  never dropped. An item with neither parent nor children shows no tree.
- **c4:** The dependency graph page draws `derived_from` edges in a style distinct from
  scheduling dependency edges (`blocked_by`), and its legend names each kind.
- **c5:** `tillr view status --tree` prints the same trees, and its counts equal the snapshot's
  for the same store.

**Agent Details:**

- **Waits on:** the unit above (`ip2`'s `derived_from` read schema is already present on `HEAD` in `d22591be` and `795f2911`).
- **Paths:** `tools/tillr-item/item/show.go`, `tools/tillr-view/` (its Go server, `main.go`,
  `status.go`, and `web/`, with `web/tests/`), and the pack mirrors under
  `yolo-packs/tillr/files/local/share/tillr/` (`tillr-item/`, `tillr-view/`). Do **not** edit
  `docs/design/` inside this `build`-seat task (`DesignDocumentRule`); Section 5 reconciliation and
  `stage: BUILT` promotion run on the post-`ip2` completion pass of `item-design-tillr-idea-pipeline`.
- **Ref:** [Section 4](#4-the-tree-view-in-the-observatory) and its wire table.
- **Where:** the snapshot and item page are served from `tools/tillr-view/serve.go`, and `tillr item show`
  is in `tools/tillr-item/item/show.go`. The item page and the dependency graph are
  `tools/tillr-view/web/src/components/` (`ItemRunPages.tsx`, `DependencyGraph.tsx`). The status
  face flags are registered in `statusFaceFormat` (`tools/tillr-view/main.go`) and rendered by
  `tools/tillr-view/status.go`. Run `just pack-sync` after the last source edit and commit the
  regenerated mirror.
- **Verify:** Add Go tests for the wire fields, the unknown-parent root and the `--tree` counts
  against a fixture store. Add frontend tests for the tree, the hidden empty tree and the two edge
  styles. Run the targeted Go suites and the web test suite in `tools/tillr-item` and `tools/tillr-view`.
