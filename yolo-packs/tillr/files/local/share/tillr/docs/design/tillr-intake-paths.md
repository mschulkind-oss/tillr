---
title: "Work reaches tillr through several doors, and every door ends in the same shape"
status: accepted
stage: DECIDED
updated: 2026-12-22
tags:
  - tillr
  - design
  - intake
  - items
summary: "Work enters tillr through mirrored roadmaps and companion plans, saved ideas, owner review comments, requests, alert triage, document triage, split parts, loop repairs and structured records. Every door ends in one stored item record, not in a hidden item comment in a document. States what each door stores, what retiring the item comments removes from intake beyond the queue-mirrors deletion list, what a saved idea's turn must produce afterwards, and one field that records the door."
next: "Implement Slice 2 (tasks in3–in4) in tillr-intake-paths-plan.md; Slices 1 (in1–in2) and 3 (in5) are built."
depends-on:
  - tillr-core-and-git-landing.md
  - tillr-queue-mirrors-designs.md
  - tillr-plan-step-and-seat-selection.md
  - ../reference/tillr-request-amendment.md
vantage:
  status-chip: true
---

# Work reaches tillr through several doors, and every door ends in the same shape

> **Delivered copy.** This is `docs/design/tillr-intake-paths.md` from this repository at commit `dff5efbf7e` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-intake-paths.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Partly built, checked against the tree on 2026-12-03 (with `in1` and `in5` reconciled on 2026-12-22). Every door in [Section 2](#2-the-doors) exists except the command-line comment relay, which its own design tracks. Slice 1 (`in1` in `364f5ad2`, extended with `alert-triage` as the eleventh `intake_source` value in `e6086e3a` and retired from active dispatch under [`D-IN7`](#D-IN7); `in2` in `23e4a8c5`) and Slice 3 (`in5` in `894789dd`, extended with `alert-triage` in `e6086e3a` and retired from active dispatch under [`D-IN8`](#D-IN8)) are built: `items.intake_source`, immutability, door stamping, backfill, `tillr item show`, the Observatory item page, and charter `intake_sources` enforcement (which historically excluded bare `apply` in `tools/tillr/definition/landing.json` before `65e0e34e` retired that legacy charter file in favor of `git-lean` omitting `intake_sources`) are in the tree. Slice 2 (`in3`–`in4`) remains unbuilt: `triageDecision` / `ValidateTriage` remain in `tools/tillr-drain`, and surviving id-prefix readers have not yet switched to `intake_source`. Build tasks live in [`tillr-intake-paths-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-intake-paths-plan.md); zero open questions remain ([`OQ-IN1`](#OQ-IN1) was pruned under the open-question gate as a designer's decision, Option A, and built in `894789dd`).

> **In short.** Work enters tillr by whichever door suits who is bringing it. Every door ends in one **stored item record**: a row in the store with criteria, dependencies, a first seat and, where a person wrote the request, their words kept beside it. Nothing after the doors depends on which door was used.

**Why it matters.** The earlier draft of this document treated a hidden `<!-- inert copy of a tillr directive: item -->` comment in a document as the shape every door had to reach, then listed an exception for each door that never writes one. The owner has since ruled those comments out ([`R-IN3`](#R-IN3)). The design that retires them, [the queue mirrors the designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md), lists what it deletes, and that list leaves three pieces of intake unassigned. This document assigns them.

**The shape.** One stored record per item ([Section 1](#1-the-shape-every-door-ends-in)); nine doors that write it ([Section 2](#2-the-doors)); what changes for intake when the item comments go ([Section 3](#3-what-retiring-the-item-comments-changes-for-intake)); and one field that records the door ([Section 4](#4-one-field-records-the-door)).

**Cost.** One column on `items`, a changed finishing rule for the saved-idea turn, and the deletion of the missing-block triage route with the code that exempts items from it.

**Decisions:** Zero open questions wait on the owner. [`OQ-IN1`](#OQ-IN1) (whether this repository's queue keeps accepting a bare `tillr item apply` once the missing-block triage route is gone) was pruned under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents) as a designer's decision choosing Option A (refuse bare `apply` via charter `intake_sources`, historically configured in `landing.json` before `65e0e34e` retired that legacy charter file in favor of `git-lean` omitting `intake_sources`), alongside `D-IN1` to `D-IN8` in the [ledger](#decision-ledger); the owner may overturn any of them.

**Reads with:** [implementation plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-intake-paths-plan.md) (concrete build tasks `in1`–`in5`, with `in1`, `in2`, and `in5` landed and `in3`–`in4` unblocked), [the core and the `git-landing` charter](tillr-core-and-git-landing.md) (what belongs to a charter), [the queue mirrors the designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md) (roadmap sync, companion plans, and the deletion list), [plan step and seat selection](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md) (which seat a request starts on), [request amendment](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md), [the idea pipeline](tillr-idea-pipeline.md), [provisional design documents](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md), [owner review comments](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-review-comments.md), [alert triage inside tillr](../reference/tillr-alert-triage-seat.md) and [the escalation ladder](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md).

## Words this document uses

**Item**, **criterion**, **seat**, **hold** and **charter** (`definition` in code) keep their meanings from [the vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md). Three more:

- **Door** *(coined here)*: a way work enters tillr, such as a roadmap sync or a saved idea. A door is where an item came from. It is not a seat and not a workflow.
- **Item comment**: the hidden `<!-- inert copy of a tillr directive: item ... -->` comment in a tracked Markdown file that sync reads as an item's declaration. The code calls it a block.
- **Missing-block triage route**: the planner rule that sends an open item with no item comment to the `design` seat, with hold reason `triage-no-block`, to write one.

## 1. The shape every door ends in

Under **`D-IN1`** (*designer's decision; the owner may overturn this*), the shape every door ends in is the stored item record. It is not an item comment in a document.

| Part | Stored in | Rule |
| :--- | :--- | :--- |
| Identity and title | `items.item_id`, `items.title` | The door derives the id, so filing the same thing twice names the same item ([Section 5.3](#53-duplicates)) |
| State and rank | `items.state`, `items.rank`, `items.waiting_on` | A state of the charter's lifecycle; every wait names its next step and actor ([`R-IN1`](#R-IN1)) |
| Criteria | `item_criteria` | At least one, each checkable; no item finishes without a recorded verdict on each ([`R-IN1`](#R-IN1)) |
| Dependencies and design link | `item_edges`, `items.design_doc` | An unfinished blocker holds the item; the design link is what question holds and comment holds read |
| First seat and workflow | `items.seat`, `items.workflow`, `items.workflow_args` | Set by the door ([Section 5.1](#51-no-single-seat-owns-intake)) |
| The door | `items.intake_source` (`D-IN2`, stamped and surfaced in `364f5ad2` and `23e4a8c5`; reader replacement `in3` remains) | Written once, when the row is created ([Section 4](#4-one-field-records-the-door)) |
| The source's own words | The door's side record: `idea_intake` and its words file, `request_words`, `comment_batches`, `item_splits`, `alert_item_links` | Written in the same transaction as the row; never rewritten ([Section 5.2](#52-the-words-are-kept-and-nothing-rewrites-them)) |

**One writer.** One function maps a record to an item row (`Apply` in [`tools/tillr-item/item/apply.go`](../../tillr-item/item/apply.go)). The loop's own filings go through it too (`fileDefectItem` in [`tools/tillr-drain/drain/defect.go`](../../tillr-drain/drain/defect.go) calls `item.Apply`). The item's own row, criteria and edges are therefore checked in one place at filing. The earlier draft asked whether one checker should enforce the shape; that function is it, and no second checker runs at the end of intake.

**There is no per-item path list in the shape.** `items.allowed_paths` exists in the schema, and the owner retired it as a fence ([`R-IN4`](#R-IN4)). No door is required to fill it.

## 2. The doors

| Door | Who uses it, and how | First seat | The source it keeps | In the tree |
| :--- | :--- | :--- | :--- | :--- |
| **A design a roadmap routes** | `tillr item sync` reads a mirrored roadmap and keeps one item per unfinished design | `design` while the design is open; `plan` once it is accepted with no unanswered question ([`R-IN8`](#R-IN8)) | The design document at `items.design_doc` | Built (`sync_design.go`) |
| **A task in a companion plan** | `tillr item sync` reads `## Tasks` in `<topic>-plan.md` | `build` | The task's section in the plan | Built (`companion_plan.go`, `companion_sync.go`) |
| **A saved idea** | `tillr item idea`, or the observatory's idea box (`POST /api/v1/ideas`) | `design`, one turn | `idea_intake` and the words file, byte for byte | Built (`idea.go`). Its turn must still end in item comments ([Section 3.2](#32-what-a-saved-ideas-turn-produces)) |
| **An owner review comment or ruling** | Vantage's review batch through `tillr item comments take`; the command-line relay `tillr item comment` | `design`, at the document's own desk | `comment_batches` | Built (`comments.go`, `tillr item comment`, FIFO comment track, and canonical reply receipts; [owner review comments](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-review-comments.md)) |
| **A request** | `tillr item request`, from the owner, the operator, or the `triage` seat | `build`, or `design` when its paths lie inside `docs/design/` ([`R-IN6`](#R-IN6)) | `request_words`, byte for byte | Built (`request.go`), including unseated filing (`seat_explicit`), post-classify `docs/design/` routing, and the `request_amendments` store (`amendment.go`) |
| **A standing alert** | The drain hands an alert whose rule delivers to `triage` to the read-only `triage` seat, which links an open item or files a request | `triage` ([`R-IN9`](#R-IN9)) | `alert_item_links`, and `request_words.dedup_key` on a request it files | Built (`alert_triage.go`) |
| **A document triage** | `tillr item doc-triage` names up to 48 documents | One `scout` reader per document, then one `design` report writer (`doc-triage@v1`) | The document list in `items.workflow_args` | Built (`doc_triage.go`) |
| **Split parts and loop repairs** | A `design` run's split statement; the loop's trunk fixer, defect, flaky-check, disabled-test repair and revert filings | `build` | `item_splits` and each part's `request_words`; a repair's evidence is in its criteria | Built (`split.go`, `defect.go`, `trunk.go`, `sync_disabled.go`) |
| **A structured record** | `tillr item apply` with an `item.record` | Whatever the record names | The record itself | Built (`apply.go`); charter `intake_sources` enforcement built in `894789dd` ([`OQ-IN1`](#OQ-IN1) / `D-IN3`) historically excluded bare `apply` in retired `landing.json`, while the replacement `git-lean` charter omits `intake_sources` since `65e0e34e` ([`D-IN8`](#D-IN8)) |

Three things the earlier draft listed as doors are not doors:

- **An item comment written to the prose guide** (the `prose="2"` mark) and **the rewrite of one that lacks the mark** (`rewrite-<id>`). Both retire with the item comments ([`R-IN3`](#R-IN3), [`R-IN5`](#R-IN5)). This repository's `.tillr.toml` no longer enables `[prose] rewrite`, though the setting and `prose_rewrite.go` remain in the tree until Slice 5 of [queue mirrors designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#82-what-is-deleted-d-qm22) lands.
- **A worker raising a conflict.** A conflict creates no item. It is a hold on an existing item with a ruling to follow, and [the escalation ladder](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md) owns it.

## 3. What retiring the item comments changes for intake

[Section 8.2 of queue mirrors designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#82-what-is-deleted-d-qm22) (`D-QM22`) deletes the comment scanner (`tools/tillr-item/docshare/`), `prose.go` and `prose_rewrite.go`. Three pieces of intake rest on those and are not on its list. That design mentions `triage-no-block` once, as a route its design items are exempt from, and never as something to delete; `rg -n 'validateIdea|validateTriage|doc-triage|document_prerequisite' docs/design/tillr-queue-mirrors-designs.md docs/design/tillr-queue-mirrors-designs-plan.md` returns nothing.

### 3.1. The missing-block triage route goes, with every exemption from it

Today the `git-landing` charter names the prerequisite `design-document` (formerly `tools/tillr/definition/landing.json`, retired in `65e0e34e`). Under it, an open item that no item comment declares is sent to the `design` seat to have one written (`triageDecision` in [`tools/tillr-drain/drain/document_prerequisite.go`](../../tillr-drain/drain/document_prerequisite.go), backed by `DocumentPrerequisites` and `ValidateTriage` in [`tools/tillr-drain/internal/docintake/document_prerequisite.go`](../../tillr-drain/internal/docintake/document_prerequisite.go)). Every door that never writes an item comment needed its own exemption, and they sit in five places:

1. `SharingWithFinished` in [`docshare.go`](../../tillr-item/docshare/docshare.go) skips comment items by id (`IsCommentItem`).
2. `readStoredStates` in [`sync.go`](../../tillr-item/item/sync.go) marks an item store-declared when it carries `workflow_args` (document triage) or has a `request_words` row (requests and split parts).
3. `unsharedOpenFromDocs` in the same file also skips companion-plan tasks (`companionPlanIDs`), rewrite items (`ProseRewriteOriginal`), design items (`isDesignItemID`), and disabled-test repair items (`IsDisabledRepairID`).
4. `DocumentPrerequisites` and `DocumentPrerequisitesFromInputs` in [`tools/tillr-drain/internal/docintake/document_prerequisite.go`](../../tillr-drain/internal/docintake/document_prerequisite.go) skip loop-generated items (`isGenerated`) and the `item-design-` prefix a second time.
5. Those same functions then skip an item with an `idea_intake` row (`ReadIdeaIntake`). Sync has no such skip, so by the code an open idea is still counted in the `unshared_open` figure of a store that documents feed. That is a reading of the code and was not measured.

Under **`D-IN4`** (*designer's decision; the owner may overturn this*), all of it is deleted in the same slice that retires the route:

- the route itself (`triageDecision`, `ValidateTriage`, and the `triage-no-block` hold reason);
- the `awaits-rewrite` and `prose-criteria-count` holds and the `[prose] rewrite` setting;
- the five exemptions above, and the `unshared_open` count they feed.

**What the `design-document` prerequisite means afterwards.** It gates four hold reasons today (`LandingHolds` and `GeneralHolds` in [`tools/tillr-drain/internal/docintake/definition.go`](../../tillr-drain/internal/docintake/definition.go), aliased in `docintake_bridge.go`): the three above, and `ReasonDesignDocMissing`, which holds an item whose named design document is absent. Only the fourth remains. Any charter that declares `design-document` (formerly `tools/tillr/definition/landing.json`, retired in `65e0e34e`) keeps it with that one meaning: an item that names a design document needs that document to exist. It no longer means that every item needs a document.

**Items held on that route on the day it is deleted** are dispatched from their stored record, on the seat and criteria the record names. None is closed or refused after the fact.

**What replaces the route** for an item that arrives with no source is charter-level enforcement of `intake_sources` ([`OQ-IN1`](#OQ-IN1), [Section 7](#7-charter-enforcement-of-bare-apply-d-in3-oq-in1)), which historically excluded bare `apply` in `landing.json` before `65e0e34e` retired that charter and remains available to any charter that elects to restrict doors ([`D-IN8`](#D-IN8)).

### 3.2. What a saved idea's turn produces

Today a saved idea's `design` turn must write item comments. Its second criterion says "Every piece of work the words ask for is an item block that carries from this idea" (`Idea` in [`tools/tillr-item/item/idea.go`](../../tillr-item/item/idea.go)), and the loop refuses a candidate in which "no new item block carries from=" the idea (`ValidateIdea` in [`tools/tillr-drain/internal/docintake/idea.go`](../../tillr-drain/internal/docintake/idea.go)). Once the scanner is deleted, nothing reads those comments.

Under **`D-IN5`** (*designer's decision; the owner may overturn this*), the turn's candidate must show at least one of these outcomes, and the loop refuses a candidate that shows none, back to the same turn with that reason:

| Outcome | What the candidate holds | What becomes an item |
| :--- | :--- | :--- |
| **A design** | A design document that a mirrored roadmap routes and that the base did not route | The next sync creates its design item, as for any routed design |
| **Requests** | A statement, in the run's scratch, of each bounded piece of work the words ask for that needs no design: title, words, criteria | The loop files each as a request. A worker never writes the store, so the loop files them, as it files the parts of a split statement today (`tools/tillr-drain/drain/split.go`) |
| **Nothing to queue** | A stated reason in the run's report | Nothing; the idea finishes with the reason recorded |

- **The words file stays.** The first criterion, that the owner's words are in the tree byte for byte, is unchanged.
- **Lineage is recorded in the store.** The link from an idea to what it produced is written on the idea's own row when it finishes, as the pointer the idea pipeline already describes ([item kinds, states and edges](tillr-idea-pipeline.md#1-item-kinds-states-and-edges)). No `from` attribute in a document carries it.
- **A request in the statement that fails request validation** refuses the whole candidate with that request's rejection, and files none of them. Filing is one transaction.
- **A second turn on the same idea** produces the same request ids for the same words, so a repeated statement files nothing twice ([Section 5.3](#53-duplicates)).
- The exact fields of the statement file follow the request filing's own fields; their spelling is the planner's.

Two owner questions already open elsewhere bound this and are not asked again here: whether the turn queues work before the owner has seen it ([`OQ-PR11`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR11)), and how fast a first provisional design lands ([`OQ-PD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD1) to [`OQ-PD4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD4)).

### 3.3. Document triage is not affected

A document triage writes one report and "recommends and changes no other file" (its third criterion, in `DocTriage` in [`tools/tillr-item/item/doc_triage.go`](../../tillr-item/item/doc_triage.go)). It writes no item comment and reads none: `rg -n 'tillr: item|item block' tools/tillr-item/item/doc_triage.go config/tillr/workflows/doc-triage@v1.json` returns nothing. It needs no change when the comments retire. Its only tie to the deleted code is exemption 2 above, which goes with the route it guards against.

## 4. One field records the door

After [Section 3.1](#31-the-missing-block-triage-route-goes-with-every-exemption-from-it), the tree still works out which door made an item from the item's id or from a lookup in a side table. Counted on 2026-12-02 with `rg` over the non-test Go files of `tools/tillr`, `tools/tillr-item`, `tools/tillr-drain`, `tools/tillr-view` and `tools/tillr-watch`: `IsCommentItem` appears 34 times in 12 files, `IsGeneratedItem` 14 times in 7, and an `item-design-` prefix test (`strings.HasPrefix(..., "item-design-")` or `isDesignItemID(...)`) 34 times in 18. Each new door adds another.

Under **`D-IN2`** (*designer's decision; the owner may overturn this*), `items` gains one column, `intake_source`, that names the door:

| Value | Written by |
| :--- | :--- |
| `sync-design` | Roadmap sync |
| `sync-plan` | Companion-plan task sync |
| `sync-block` | Item-comment sync, until the comments retire |
| `idea` | `tillr item idea` and the idea box |
| `comment` | The comment intake |
| `request` | `tillr item request`, including a request the `triage` seat or an idea's turn files |
| `doc-triage` | `tillr item doc-triage` |
| `split` | Split filing |
| `generated` | The loop's own repairs |
| `apply` | `tillr item apply` from outside the loop |
| `alert-triage` | Alert triage and drain system-filing routes (added as the eleventh closed-set value in `e6086e3a`) |

- **One writer, once.** The code that creates the row writes the value in the same transaction. No later write changes it: a record that names a different value for an existing item is refused as `intake-source-immutable`, and a record that names none leaves the stored value alone.
- **The command-line `apply` face always writes `apply`** on a row it creates, and refuses a record that claims any other value (`intake-source-reserved`). Otherwise any caller could claim to be the loop. Callers inside tillr's own programs pass their own value.
- **Rows that exist on the day this ships** are given a value by one fixed rule, first match wins (a stored non-empty `intake_source`, including `alert-triage`, returns unchanged; empty legacy rows are never inferred as `alert-triage`): a comment item id is `comment`; an `idea_intake` row is `idea`; a part named in `item_splits` is `split`; a `request_words` row is `request`; the `doc-triage@v1` workflow is `doc-triage`; a design item id is `sync-design`; a loop-generated or disabled-test repair id is `generated`; an item a companion plan declares is `sync-plan`; an item an item comment declares is `sync-block`; anything else is `apply`. Split comes before request because a split part also has a `request_words` row. Whether a migration writes the column or a reader applies the rule to an empty value is the implementer's choice, as long as one function holds the rule.
- **It is not the item's kind.** The idea pipeline's `items.kind` (built in `2ace506c`) says what an item owns (an idea, a design or a build). `intake_source` says only which door filed it. A request and a companion-plan task are both build work from different doors.
- **Where a person sees it.** `tillr item show` and the observatory's item page name the door in words.
- **Done looks like:** each prefix test and side-table lookup counted above is replaced by a read of the column, and the one backfill function is the only place those id patterns remain.

**Rejected:** rewiring the five exemptions of [Section 3.1](#31-the-missing-block-triage-route-goes-with-every-exemption-from-it) onto the column first. They are deleted outright, so the column is stamped before that deletion and read only by the code that survives it.

## 5. Rules every door shares

### 5.1. No single seat owns intake

The earlier draft asked whether one seat should. The owner's rulings give each door the seat its content needs:

- An idea, an open design and an owner comment need a document written or changed, so they start on `design` ([`R-IN3`](#R-IN3), [`R-IN9`](#R-IN9)).
- An accepted design with no unanswered question needs cutting into tasks, so it starts on `plan` ([`R-IN8`](#R-IN8)).
- A standing alert needs a cheap read-only look and a match against open items, so it starts on `triage` ([`R-IN9`](#R-IN9)).
- A request, a plan task, a split part and a repair already state checkable criteria, so they start on `build`. They reach `design` only when the builder reports an obstacle that needs it ([`R-IN6`](#R-IN6), [`R-IN7`](#R-IN7)).

### 5.2. The words are kept, and nothing rewrites them

Every door a person types into keeps the bytes typed: the idea's words file, `request_words.words`, and the comment batch. A design document and a roadmap are kept by Git. When a request's wording makes the work hard, the `design` seat writes an amendment beside the words and leaves the words alone ([`R-IN7`](#R-IN7); the `request_amendments` store and `amend-call` face are built, and the rest of the flow is documented in [request amendment](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md)). No cheap model rewrites prose in a document the owner reads ([`R-IN5`](#R-IN5)), so intake has no rewrite step, and the earlier draft's question of one triage agent or two has no second agent left to count.

### 5.3. Duplicates

Filing is deterministic and calls no model. What each door does with a repeat is built:

| Door | A repeat is | Result |
| :--- | :--- | :--- |
| Roadmap sync | The same design path | The same `item-design-<slug>` row; nothing new |
| Saved idea | The same bytes (`idea_intake.words_hash` is unique; the bytes are not normalized) | The existing item is answered |
| Request | The same bytes and the same choices (`requestInputHash`) | The existing item is answered. The same words with different choices are refused as `request-differs`; a match on a closed item is refused as `request-closed` and names `tillr item reopen` |
| Alert triage | The same `--dedup-key` on an open request | The alert is linked to the existing item |
| Loop defect | The same failing command (`DefectItemID`) | The same item |

Overlap in meaning, where two differently worded asks want the same work, is not a filing concern. The run that notices finishes its item as resolved elsewhere, with a pointer to the item or commit that covers it.

### 5.4. When an intake turn stops

No run spends a retry budget ([`R-IN2`](#R-IN2)). Under **`D-IN6`** (*designer's decision; the owner may overturn this*), that rule covers `design`, `plan` and `triage` turns at a door exactly as it covers build runs:

- An interrupted turn runs again and is not counted.
- A refused candidate returns to the same turn with the refusal's reason.
- An ending identical to the one before it goes to `design` for diagnosis with both runs' records (`repeatedEnding` in [`tools/tillr-drain/drain/runhistory_bridge.go`](../../tillr-drain/drain/runhistory_bridge.go)).
- A choice only the owner can make lands as an open question in a design document, and holds only the work that names it ([`OQ-PR8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR8)).
- An alert the `triage` seat cannot settle is handed upward ([alert triage, Section 5](../reference/tillr-alert-triage-seat.md#5-escalation-failure-handling-and-receiver-lease-fallback)).

## 6. How this lands

Each slice lands alone, staged into tasks `in1`–`in5` in [`tillr-intake-paths-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-intake-paths-plan.md). A slice that touches `tools/tillr*` carries the pack mirror in the same commit.

1. **Slice 1 - stamp the door (`D-IN2`, tasks `in1`–`in2`, built in `364f5ad2` and `23e4a8c5`, with `alert-triage` added in `e6086e3a` and `in1` retired from active dispatch under [`D-IN7`](#D-IN7)).** Add `items.intake_source`, write it at every creation site, apply the backfill rule to existing rows, and show it in `tillr item show` and on the item page.
2. **Slice 2 - replace id-prefix readers, retire the route and change the idea turn (`D-IN2`, `D-IN4`, `D-IN5`, tasks `in3`–`in4`, unbuilt).** Replace the surviving id-prefix and side-table readers with `intake_source` (`in3`), then retire the missing-block triage route and replace the saved-idea turn's item-comment finishing rule (`in4`) so Slice 5 of [queue mirrors designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#11-rollout-sequence-high-level) can delete the comment scanner cleanly.
3. **Slice 3 - charter enforcement of bare `apply` (`D-IN3`, [`D-IN8`](#D-IN8), [`OQ-IN1`](#OQ-IN1), task `in5`, built in `894789dd`, extended with `alert-triage` in `e6086e3a`, and retired from active dispatch under [`D-IN8`](#D-IN8)).** Add optional `intake_sources` to charters and exclude `apply` in `landing.json` ([`OQ-IN1`](#OQ-IN1) settled as Option A under the open-question gate); `65e0e34e` later retired `landing.json` in favor of `git-lean` omitting `intake_sources` while preserving the allowlist mechanism.

## 7. Charter enforcement of bare `apply` (`D-IN3`, [`OQ-IN1`](#OQ-IN1))

Questions that touch one door stay in the document that owns them, so each is asked once: a tracked list for work with no document ([`OQ-PR10`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR10)), an idea's turn queueing work unseen ([`OQ-PR11`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR11)), provisional designs ([`OQ-PD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD1) to [`OQ-PD4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD4)), and a reader at request filing ([`OQ-RA1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md#8-why-its-this-way)).

**How option A is built** (`D-IN3`, *designer's decision; the owner may overturn this*). A charter file gains an optional list, `intake_sources`, of the [Section 4](#4-one-field-records-the-door) values it accepts. A charter without the list accepts every value, so every existing charter file keeps its meaning. With the list, `tillr-item` refuses to create an item whose door is not on it, as `intake-source-not-allowed`, and the refusal names the commands the charter does accept. When built in `894789dd`, `tools/tillr/definition/landing.json` listed every value except `apply`; `65e0e34e` later retired `landing.json` and the legacy `git-landing` charter, leaving the replacement `git-lean` charter ([`config/tillr/charters/git-lean/definition.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/charters/git-lean/definition.json) and embedded [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tillr/definition/builtin/git-lean/definition.json)) without an `intake_sources` restriction while preserving `intake_sources` enforcement for any charter that elects to restrict doors ([`D-IN8`](#D-IN8)). Rows already stored are untouched. The rule lives in the charter, not in `tillr-item`'s code, because which doors exist is one use's choice ([`R-IN1`](#R-IN1)).

## Decision Ledger

### 8.1. Owner rulings this design rests on

Each row summarizes a ruling recorded in the document it links, where the owner's dated words are. None is first claimed here.

| ID | Owner ruling, and where it is recorded | Date |
| :--- | :--- | :--- |
| <a id="R-IN1"></a>`R-IN1` | An item's lifecycle, prerequisites and retention belong to the charter and not the core, and no item waits without a named next step and an actor ([the core and `git-landing`, Section 1](tillr-core-and-git-landing.md#1-the-direction-in-the-owners-words)). | 2026-11-16 |
| <a id="R-IN2"></a>`R-IN2` | A worker's ending never spends a retry budget; each ending does the one thing it means, and an identical repeat goes to the `design` seat ([judge and lifecycle, Section 4.4](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10)). | 2026-11-17 |
| <a id="R-IN3"></a>`R-IN3` | tillr reads no markup of its own from documents: *"tillr decided on its own markdown tags and is silently loading them everywhere"* was rejected. A roadmap sync creates one item per unfinished design, and work definitions live in the companion plan (`D-QM1`, `D-QM3` and [`OQ-QM1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM1) in [that ledger](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#decision-ledger)). | 2026-11-18 |
| <a id="R-IN4"></a>`R-IN4` | There is no per-item path fence ([`R-VO2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#R-VO2)). | 2026-11-19 |
| <a id="R-IN5"></a>`R-IN5` | No cheap model rewrites wording inside the owner's design documents ([`OQ-PR14`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#decision-ledger) in the provenance review's ledger). | 2026-11-20 |
| <a id="R-IN6"></a>`R-IN6` | A request does not choose its workflow; it starts on `build`, or on `design` when its paths lie inside `docs/design/`, and there is no separate upfront plan step ([`OQ-PSS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS1), [`OQ-PSS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS2)). | 2026-11-20 |
| <a id="R-IN7"></a>`R-IN7` | How a request is worded should not decide how hard the work is; some part of the design may rewrite a request that is hard to deliver ([request amendment](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md#8-why-its-this-way)). | 2026-11-21 |
| <a id="R-IN8"></a>`R-IN8` | *"if I don't want to build it, it shoudl be in the icebox, otherwise, if it has no OQs, it's ready to build."* ([`OQ-QM2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM2); see also [`OQ-QM3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md#OQ-QM3) and [the 2026-11-22 ruling](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-design-to-planning-transition.md#R-DT1)). An unanswered question holds only the work that depends on it ([`OQ-PR8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#OQ-PR8)). | 2026-11-22 |
| <a id="R-IN9"></a>`R-IN9` | Comments on a design become work for that document's design agent, and unstarted work on that design waits meanwhile ([`OQ-PR12`](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md#decision-ledger) in the provenance review's ledger). A standing alert goes first to a dedicated read-only `triage` seat ([`OQ-AT1`](../reference/tillr-alert-triage-seat.md#OQ-AT1)). | 2026-11-20, 2026-11-23 |

### 8.2. Designer's decisions

Every row is the designer's decision, not an owner ruling. The owner may overturn any of them.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-IN1"></a>[`OQ-IN1`](#OQ-IN1) | **Designer's decision (pruned under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn).** Refuse bare `tillr item apply` in this repository's `git-landing` charter (`intake_sources` excludes `apply`, Option A) so every item enters through a door that records its source, while leaving other charters unaffected. | 2026-12-02, designer | [Section 7](#7-charter-enforcement-of-bare-apply-d-in3-oq-in1) | Yes (`in5` in `894789dd`; `landing.json` retired in `65e0e34e`, `in5` retired under [`D-IN8`](#D-IN8)) |
| <a id="D-IN1"></a>`D-IN1` | **Designer's decision; the owner may overturn this.** The shape every door ends in is the stored item record, checked at filing by the one function that writes a row. **Rejected:** making doors that have no document write an item comment to reach a shared shape. | 2026-11-27 | [Section 1](#1-the-shape-every-door-ends-in) | Yes (`items.intake_source` added in `364f5ad2`) |
| <a id="D-IN2"></a>`D-IN2` | **Designer's decision; the owner may overturn this.** `items.intake_source` names the door, is written once at creation, and replaces working the door out from an item's id or a side table. The command-line `apply` face can write only `apply`. **Rejected:** another id-prefix test for each new door; reusing the idea pipeline's `items.kind`, which answers a different question. | 2026-11-27 | [Section 4](#4-one-field-records-the-door) | Partly (`in1` in `364f5ad2`, extended with `alert-triage` in `e6086e3a` and retired under [`D-IN7`](#D-IN7); `in2` in `23e4a8c5`; id-prefix reader replacement `in3` remains) |
| <a id="D-IN3"></a>`D-IN3` | **Designer's decision; the owner may overturn this.** Implements Option A of [`OQ-IN1`](#OQ-IN1): a charter may list the doors it accepts (`intake_sources`); with no list it accepts all, and `landing.json` excludes `apply`. **Rejected:** a `git-landing` refusal written into `tillr-item`'s code. | 2026-11-27 | [Section 7](#7-charter-enforcement-of-bare-apply-d-in3-oq-in1) | Yes (`in5` in `894789dd`, extended with `alert-triage` in `e6086e3a`; `landing.json` retired in `65e0e34e`, `in5` retired under [`D-IN8`](#D-IN8)) |
| <a id="D-IN4"></a>`D-IN4` | **Designer's decision; the owner may overturn this.** The missing-block triage route, the rewrite holds, the `[prose] rewrite` setting and the five exemptions are deleted in the slice that deletes the comment scanner. Items held on the route are dispatched from their record. The `design-document` prerequisite keeps only its missing-document hold. **Rejected:** keeping the route for bare `apply` items, which would keep a `design` turn whose only product is a comment nothing reads. | 2026-11-27 | [Section 3.1](#31-the-missing-block-triage-route-goes-with-every-exemption-from-it) | No |
| <a id="D-IN5"></a>`D-IN5` | **Designer's decision; the owner may overturn this.** A saved idea's turn ends in a routed design, a statement of requests the loop files, or a stated reason that nothing is queued; lineage is recorded in the store. **Rejected:** keeping a `from`-marked comment for ideas alone, which is the markup [`R-IN3`](#R-IN3) rules out; letting the worker file requests itself, since a worker never writes the store. | 2026-11-27 | [Section 3.2](#32-what-a-saved-ideas-turn-produces) | No |
| <a id="D-IN6"></a>`D-IN6` | **Designer's decision; the owner may overturn this.** [`R-IN2`](#R-IN2) covers intake turns as it covers build runs. **Rejected:** a separate attempt cap for intake turns. | 2026-11-27 | [Section 5.4](#54-when-an-intake-turn-stops) | Yes: the repeat rule, alert hand-up, and per-step question holds ([`tillr-per-step-question-holds.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-per-step-question-holds.md)) are built |
| <a id="D-IN7"></a>`D-IN7` | **Designer's decision; the owner may overturn this.** Retire companion-plan task `in1` (`item-tillr-intake-paths-in1`) from active dispatch in [`tillr-intake-paths-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-intake-paths-plan.md#task-in1-add-itemsintake_source-enforce-immutability-and-cli-apply-restriction-stamp-every-creation-site-and-add-the-backfill-rule) via `- **Cancelled by ruling:**` and reconcile [Section 4](#4-one-field-records-the-door) with the eleven-value closed set (including `alert-triage` added in `e6086e3a`) because all four criteria (`c1`–`c4`) already landed on trunk in `364f5ad2` (with SQLite schema registration in [`tools/tillr-item/schema/schema.go`](../../tillr-item/schema/schema.go), legacy backfill extracted to [`tools/tillr-item/intakemeta/intakemeta.go`](../../tillr-item/intakemeta/intakemeta.go) in `23e4a8c5`, CLI `apply` wiring in [`tools/tillr-item/internal/cli/cli.go`](../../tillr-item/internal/cli/cli.go), and `alert-triage` added as the eleventh value in `e6086e3a`), answering `conflict-run-item-tillr-intake-paths-in1-a1-n1` without dispatching a no-op or regressive build. **Rejected:** leaving `in1` uncancelled under `## Tasks`, which re-queues a no-op build whenever the store syncs fresh; deleting the `### Task in1` heading, which drops the task's identity from the plan; or reverting `alert-triage` to match the stale ten-value wording in `c1`, which would regress `e6086e3a`. | 2026-12-22 | [Section 4](#4-one-field-records-the-door) | Built (`364f5ad2`, `23e4a8c5`, `e6086e3a`) |
| <a id="D-IN8"></a>`D-IN8` | **Designer's decision; the owner may overturn this.** Retire companion-plan task `in5` (`item-tillr-intake-paths-in5`) from active dispatch in [`tillr-intake-paths-plan.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-intake-paths-plan.md#task-in5-add-charter-intake_sources-allowlist-and-exclude-bare-apply-in-landingjson) via `- **Cancelled by ruling:**` and keep the replacement `git-lean` charter ([`config/tillr/charters/git-lean/definition.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/charters/git-lean/definition.json) and embedded [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tillr/definition/builtin/git-lean/definition.json)) without an `intake_sources` restriction, answering `conflict-run-item-tillr-intake-paths-in5-a1-n1`. All three criteria (`c1`–`c3`) already landed on trunk in `894789dd` (extended with `alert-triage` as the eleventh closed-set value in `e6086e3a`): `Definition.IntakeSources`, `AllIntakeSources`, `ValidIntakeSource`, `Definition.AllowsIntakeSource`, and `Definition.Validate` in [`tools/tillr/definition/definition.go`](../../tillr/definition/definition.go); `intake-source-not-allowed` enforcement in `ApplyWithReceipt` ([`tools/tillr-item/item/apply.go`](../../tillr-item/item/apply.go)) naming accepted commands via `acceptedIntakeCommands` ([`tools/tillr-item/item/intake_source.go`](../../tillr-item/item/intake_source.go)); `intake_sources` documentation in [`tools/tillr/definition/README.md`](../../tillr/definition/README.md); and targeted tests (`TestIntakeSources` in [`tools/tillr/definition/definition_test.go`](../../tillr/definition/definition_test.go), `TestIntakeSourceCharterAllowlist` in [`tools/tillr-item/item/intake_source_test.go`](../../tillr-item/item/intake_source_test.go), and `TestApplyFaceCharterIntakeSourcesAllowlist` in [`tools/tillr-item/intake_source_cli_test.go`](../../tillr-item/intake_source_cli_test.go)). Commit `65e0e34e` intentionally retired `tools/tillr/definition/landing.json` and the legacy `git-landing` charter in favor of `git-lean`, which intentionally omits `intake_sources` (accepting all doors including bare `apply`) as documented in [`tools/tillr/definition/README.md`](../../tillr/definition/README.md) and asserted in `TestGitLeanLiteralValues` and `TestIntakeSources`. **Rejected:** re-creating the retired `tools/tillr/definition/landing.json`, which would undo `65e0e34e`; adding `intake_sources` to `git-lean`, which would regress `65e0e34e`'s documented no-restriction contract and break `TestGitLeanLiteralValues` and `TestIntakeSources` (the owner may overturn this in a new task if they later want `git-lean` or a repo-local charter to restrict `apply`); leaving `in5` uncancelled under `## Tasks`, which re-queues an unbuildable task whenever the store syncs fresh; or deleting the `### Task in5` heading, which drops the task's identity from the plan. | 2026-12-22 | [Section 7](#7-charter-enforcement-of-bare-apply-d-in3-oq-in1) | Built (`894789dd`, `e6086e3a`; `landing.json` retired in `65e0e34e`) |
