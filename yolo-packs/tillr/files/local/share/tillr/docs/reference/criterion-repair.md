---
title: "Repairing a frozen criterion"
status: accepted
stage: CURRENT
verified: 2026-12-04
verified_commit: 3eff27ed36a962c4b1dd227fdb25816d8da4da81
covers:
  - tools/tillr-item/item/schema.go
  - tools/tillr-item/item/supersede.go
  - tools/tillr-item/item/apply.go
  - tools/tillr-item/item/claim.go
  - tools/tillr-item/item/verdict.go
  - tools/tillr-item/item/judge.go
  - tools/tillr-item/item/lifecycle.go
  - tools/tillr-item/item/show.go
  - tools/tillr-item/item/export.go
  - tools/tillr-item/main.go
  - tools/tillr/eventcontract/contract.json
  - tools/tillr-drain/internal/criterionsupersession/supersession.go
  - tools/tillr-drain/drain/judge.go
  - tools/tillr-drain/internal/splitclosing/split_closing.go
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/contract/holds/hold-rules.json
  - tools/tillr-view/serveread.go
  - tools/tillr-view/serve.go
  - tools/tillr-view/web/src/models/types.ts
  - tools/tillr-view/web/src/components/ItemDetailPane.tsx
tags:
  - tillr
  - criterion
  - judge
  - reference
summary: "Once a verdict is recorded against a criterion its text is frozen, so a criterion that was wrong when written or later stale cannot be edited in place. Criterion supersession replaces the whole text via an append-only record written by the design seat with a required reason, renders both replaced and standing texts to the judge and on the Observatory item page, invalidates stale in-flight judge verdicts via hash mismatch, and routes defective judge closes to the design seat to reopen and supersede."
related:
  - ./tillr-judge-and-lifecycle.md
  - ./tillr-request-amendment.md
  - ../design/tillr-planning-node-model-tiering.md
  - ../design/tillr-item-checklists.md
  - ../design/tillr-item-split.md
  - ../design/escalation-ladder.md
  - ../design/tillr-vocabulary.md
vantage:
  status-chip: true
---

# Repairing a frozen criterion

> **Delivered copy.** This is `docs/reference/criterion-repair.md` from this repository at commit `193e2efd12` (2026-12-08), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/criterion-repair.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** Verified 2026-12-04 against `3eff27ed36a962c4b1dd227fdb25816d8da4da81` (built across `154bb082`, `c9d4e323`, `50999f3c`, and `d55be1cf`). Owner ruling [`OQ-CR7`](#OQ-CR7) and designer decisions / pre-`D-PR1` paraphrases [`OQ-CR1`](#OQ-CR1)–[`OQ-CR6`](#OQ-CR6) (open to owner overturn) are preserved in [Why it's this way](#5-why-its-this-way).

Once a verdict is recorded against an item's criterion, its text is frozen so a writer cannot move the bar after seeing a result. When a frozen criterion is wrong or its premise has expired, the design seat repairs it by recording an append-only **criterion supersession** (`tillr item supersede`) that replaces the standing text with a required reason, keeps the replaced text visible to the judge and on the Observatory item page, invalidates any in-flight verdict written against the replaced text, and resets the criterion's verdict state so it can be judged afresh.

| Component | Lives in |
| :--- | :--- |
| Freeze enforcement (`criterion-frozen`), hardening-only claim classes (`checkClaimMove`), and verdict text-hash binding (`CriterionHash`, `criterion-hash`) | [`tools/tillr-item/item/apply.go`](../../tillr-item/item/apply.go), [`tools/tillr-item/item/claim.go`](../../tillr-item/item/claim.go), [`tools/tillr-item/item/verdict.go`](../../tillr-item/item/verdict.go), [`tools/tillr-item/item/judge.go`](../../tillr-item/item/judge.go) |
| Append-only `item_criterion_supersessions` table, `item.criterion-superseded` event, `SupersedeCriterion`, `CriterionSupersessionsOf`, `tillr item supersede` CLI, `show` projection, and `export`/`import` round-tripping | [`tools/tillr-item/item/schema.go`](../../tillr-item/item/schema.go), [`tools/tillr-item/item/supersede.go`](../../tillr-item/item/supersede.go), [`tools/tillr-item/main.go`](../../tillr-item/main.go), [`tools/tillr-item/item/show.go`](../../tillr-item/item/show.go), [`tools/tillr-item/item/export.go`](../../tillr-item/item/export.go), [`tools/tillr/eventcontract/contract.json`](../../tillr/eventcontract/contract.json) |
| Judge brief rendering (`criterionsupersession.Format`) and stale in-flight verdict detection (`criterionsupersession.VerdictStale`, `supersessionStale`) | [`tools/tillr-drain/internal/criterionsupersession/supersession.go`](../../tillr-drain/internal/criterionsupersession/supersession.go), [`tools/tillr-drain/drain/judge.go`](../../tillr-drain/drain/judge.go), [`tools/tillr-drain/internal/splitclosing/split_closing.go`](../../tillr-drain/internal/splitclosing/split_closing.go) |
| Routing `defective` judge closes to the `design` seat (`routeDefectiveToDesign`, `item.Reopen`) and `judge-defective` hold mover | [`tools/tillr-drain/drain/judge.go`](../../tillr-drain/drain/judge.go), [`tools/tillr-item/item/lifecycle.go`](../../tillr-item/item/lifecycle.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tillr-drain/contract/holds/hold-rules.json) |
| Observatory item-page supersession projection and UI display | [`tools/tillr-view/serveread.go`](../../tillr-view/serveread.go), [`tools/tillr-view/serve.go`](../../tillr-view/serve.go), [`tools/tillr-view/web/src/models/types.ts`](../../tillr-view/web/src/models/types.ts), [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tillr-view/web/src/components/ItemDetailPane.tsx) |

**Reads with:** [judge and lifecycle](tillr-judge-and-lifecycle.md) (verdicts, the judge step, and `close`/`reopen`), [request amendment](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-request-amendment.md) (how `design` amends unfrozen criteria before a verdict), and [planning and model tiering](../design/tillr-planning-node-model-tiering.md) (a planner never edits the bar it is held to).

**Words.** [The vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md#5-the-words) defines item, criterion, criterion verdict, and judge. Three terms govern criterion repair:

- **Freeze:** the store's refusal (`criterion-frozen`) to edit a criterion's text in place once a criterion verdict has been recorded against it (`item_criteria.state != ''`).
- **Criterion supersession:** an append-only record replacing a frozen criterion's whole text while preserving the prior text, its hash, the replacement text, its hash, the reason, and the actor. It is not an in-place edit, and it is distinct from the lander's *supersession* finding (that a change is already on the trunk).
- **Design seat:** the seat authorized to answer definition questions — editing an item's criteria before any verdict, and superseding a frozen criterion after one ([`OQ-CR7`](#OQ-CR7)). It is neither the worker that builds the item nor the judge.

---

## 1. The invariant the freeze protects

> **P1. A criterion may become harder to satisfy, never easier — and no part of it may move once a result can be seen.**

Three mechanisms enforce `P1`, and criterion supersession operates inside all three:

| Mechanism | Enforced in | What it stops |
| :--- | :--- | :--- |
| **The freeze (`criterion-frozen`)** | `carryCriteria` in [`apply.go`](../../tillr-item/item/apply.go), `RecordAmendment` in [`amendment.go`](../../tillr-item/item/amendment.go) | Editing a criterion's text in place once a verdict (`state != ''`) is recorded against it |
| **Hardening-only claim classes** | `checkClaimMove` in [`claim.go`](../../tillr-item/item/claim.go) | Weakening a criterion's claim class away from `owner-only` so a weaker actor could retire it |
| **Verdict text-hash binding (`criterion-hash`)** | `CriterionHash` in [`verdict.go`](../../tillr-item/item/verdict.go), intake check in [`judge.go`](../../tillr-item/item/judge.go) | Recording a judge verdict computed against one text against a different standing text |

An attempt that did not land writes no verdict ([judge and lifecycle, Section 4.1](tillr-judge-and-lifecycle.md#41-attempt-outcomes-are-not-criterion-verdicts-d-jl5)), so the freeze begins only at a real grading (`done` after landing, or `defective`). Before any verdict, the design seat corrects wrong criteria in place when a worker raises `OBSTACLE: definition` or a judge reports `blocked`.

---

## 2. Criterion supersession record and CLI

Criterion supersession follows the `tillr item reopen` precedent: an append-only record with a required reason and named actor written through one store operation and CLI command ([`OQ-CR1`](#OQ-CR1), [`OQ-CR2`](#OQ-CR2)).

### 2.1. Schema and event contract

[`tools/tillr-item/item/schema.go`](../../tillr-item/item/schema.go) defines the append-only `item_criterion_supersessions` table with columns `(item_id, criterion_id, seq, prior_text, prior_hash, new_text, new_hash, reason, "by", at)` ordered by `(item_id, criterion_id, seq)`. Each write also appends an `item.criterion-superseded` event (declared in [`tools/tillr/eventcontract/contract.json`](../../tillr/eventcontract/contract.json)) carrying the JSON-encoded `CriterionSupersession` record.

### 2.2. `SupersedeCriterion` and `tillr item supersede`

`SupersedeCriterion` in [`tools/tillr-item/item/supersede.go`](../../tillr-item/item/supersede.go) — exposed via `tillr item supersede --store <path> --item <id> --criterion <cid> --text <new-text> --reason <reason> --by <who> [--now <rfc3339>]` in [`tools/tillr-item/main.go`](../../tillr-item/main.go) — performs one atomic transaction:

1. **Validates inputs and item state:** requires non-empty `--item`, `--criterion`, `--text` (`criterion-text`), `--reason` (`criterion-reason`), and `--by`; refuses claimed landings in progress; refuses closed items (`closed-use-reopen`, directing the caller to `tillr item reopen` first); refuses terminal items (`state-terminal`); refuses missing criteria (`criterion-missing`), unfrozen criteria where `state == ''` (`criterion-not-frozen`), and unchanged replacement text (`criterion-unchanged`).
2. **Appends the supersession row:** computes `seq = COALESCE(MAX(seq), 0) + 1`, hashes both `prior_text` and `new_text` with `CriterionHash`, and inserts into `item_criterion_supersessions`.
3. **Updates the standing text and clears verdict state:** updates `item_criteria.text = new_text` and resets `item_criteria.state = ''` so there is always one standing text per `(item_id, criterion_id)` and the criterion can be judged afresh against the new hash.
4. **Records the event and returns the updated item envelope:** appends `item.criterion-superseded`, updates `items.event_seq` and `items.updated_at`, and includes the supersession list on the criterion.

### 2.3. Projection and export round-tripping

- **Read/show projection:** `CriterionSupersessionsOf` ([`supersede.go`](../../tillr-item/item/supersede.go)) reads `item_criterion_supersessions` (checking `sqlite_master` for backward compatibility with older stores), and [`show.go`](../../tillr-item/item/show.go) attaches per-criterion supersession history to the `tillr item show` output.
- **Export/import:** [`export.go`](../../tillr-item/item/export.go) exports and restores `item_criterion_supersessions` rows alongside items and criteria.

---

## 3. Judge visibility, stale verdict invalidation, and defective routing

Visibility — not a narrower owner-only permission — is the guard against an agent weakening a bar it wants retired ([`OQ-CR2`](#OQ-CR2), [`OQ-CR3`](#OQ-CR3), [`OQ-CR7`](#OQ-CR7)).

### 3.1. Judge brief display

`criterionsupersession.Format` in [`tools/tillr-drain/internal/criterionsupersession/supersession.go`](../../tillr-drain/internal/criterionsupersession/supersession.go) is wired into both single-item judge briefs ([`tools/tillr-drain/drain/judge.go`](../../tillr-drain/drain/judge.go)) and split-parent closing briefs ([`tools/tillr-drain/internal/splitclosing/split_closing.go`](../../tillr-drain/internal/splitclosing/split_closing.go)). When a criterion has supersession rows, it appends a `## Replaced criteria` section listing, in `criterion_id` and `seq` order:

- each replacement's sequence number, actor, timestamp, prior hash, and new hash;
- the **Replaced text**, **Replacing text**, and **Reason**;
- the **Standing text** to judge.

The prompt explicitly states that the replacement *replaced* the frozen criterion text and is *not an added criterion*, so the judge grades the standing text while seeing whether the replacement weakened the original bar ([`OQ-CR3`](#OQ-CR3)).

### 3.2. In-flight verdict invalidation

Because every judge verdict carries `criterion_hash`, superseding a criterion while a judge is in flight causes verdict intake to reject the receipt with `criterion-hash`. In [`tools/tillr-drain/drain/judge.go`](../../tillr-drain/drain/judge.go), `supersessionStale` calls `criterionsupersession.VerdictStale` to check whether the rejected verdict's `criterion_hash` matches any recorded `prior_hash` for that criterion. When it matches, the loop discards the stale receipt and starts a fresh judge session against the updated brief (`markRunID(..., "amended")`, `Resume = false`), matching the handling for mid-judge amendments and edits ([`OQ-CR6`](#OQ-CR6)). A `criterion-hash` naming an unknown hash that was never superseded remains a form error.

### 3.3. Defective judge close routing and expired premises

- **Defective close routes to `design` ([`OQ-CR5`](#OQ-CR5), [`OQ-CR7`](#OQ-CR7)):** There is no separate verdict value for an unsatisfiable criterion; the judge records `defective`, which closes the item. Inside the same transaction in [`tools/tillr-drain/drain/judge.go`](../../tillr-drain/drain/judge.go), `routeDefectiveToDesign` reads the frozen criterion text, reopens the item via `item.Reopen` with reason `"judge found <cid> defective; reopening to supersede it"`, and raises a conflict waiting on `design` carrying the verdict reason and frozen criterion text. Both [`tools/tillr-drain/holdrules/holdrules.go`](../../tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tillr-drain/contract/holds/hold-rules.json) map `judge-defective` (`class: "waits on work"`, `where: "judge"`) to mover `"the design seat; supersede the defective criterion and return the item to the queue"`. The design seat supersedes the criterion with a reason and returns the item to the queue without asking the owner.
- **Expired premises use existing verdicts ([`OQ-CR4`](#OQ-CR4)):** The judge step performs no separate structural premise check. A worker reports a false or expired premise before grading via `OBSTACLE: definition`; a judge reports it via `blocked` (waiting on `design`) when repairable or `defective` when unsatisfiable.

---

## 4. Observatory item page display

[`tools/tillr-view/serveread.go`](../../tillr-view/serveread.go) reads `item_criterion_supersessions` (guarded via `sqlite_master` for older stores) and [`tools/tillr-view/serve.go`](../../tillr-view/serve.go) projects the ordered replacement history onto each `criterionView`. In the web UI, [`tools/tillr-view/web/src/models/types.ts`](../../tillr-view/web/src/models/types.ts) and [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tillr-view/web/src/components/ItemDetailPane.tsx) display each criterion's standing text alongside its supersession history — showing replaced text, replacing text, reason, actor, and timestamp using *replaced* wording rather than *added* ([`OQ-CR2`](#OQ-CR2), [`OQ-CR3`](#OQ-CR3)).

---

## 5. Why it's this way

**Provenance.** [`OQ-CR7`](#OQ-CR7) is an owner ruling with verbatim quoted words. [`OQ-CR1`](#OQ-CR1) and [`OQ-CR4`](#OQ-CR4) are designer decisions (the owner may overturn them). [`OQ-CR2`](#OQ-CR2), [`OQ-CR3`](#OQ-CR3), [`OQ-CR5`](#OQ-CR5), and [`OQ-CR6`](#OQ-CR6) are pre-`D-PR1` designer paraphrases of 2026-11-17 owner choices whose verbatim words were not recorded in `89c2de58` (treated as designer decisions that the owner may overturn).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-CR1"></a>[`OQ-CR1`](#OQ-CR1) | **Designer's decision; the owner may overturn it.** A repair supersedes the whole criterion with a new frozen record that names the text it replaced and why. It never retracts a clause and never edits the frozen text. | 2026-11-16, designer | [Section 2](#2-criterion-supersession-record-and-cli) | Yes (`criterion-frozen` in [`apply.go`](../../tillr-item/item/apply.go); `item_criterion_supersessions`, `SupersedeCriterion`, `tillr item supersede`, `show`, and `export`/`import` in `154bb082`) |
| <a id="OQ-CR2"></a>[`OQ-CR2`](#OQ-CR2) | **Designer paraphrase of 2026-11-17 owner choice (pre-`D-PR1`, verbatim words not recorded in `89c2de58`; designer's decision, the owner may overturn it).** An agent supersedes a criterion, with a required reason, and the replaced text goes in the judge's packet and on the item's page. Visibility, not a narrower permission, is the guard against an agent lowering a bar it wants retired, because an owner-only repair parks the item until one person acts. [`OQ-CR7`](#OQ-CR7) names the design seat as that agent. | 2026-11-17, designer paraphrase | [Section 2](#2-criterion-supersession-record-and-cli), [Section 3](#3-judge-visibility-stale-verdict-invalidation-and-defective-routing), [Section 4](#4-observatory-item-page-display) | Yes (`SupersedeCriterion` requires `--reason` and `--by` in `154bb082`; judge brief in `c9d4e323`; item page in `d55be1cf`; design-seat route in `50999f3c`) |
| <a id="OQ-CR3"></a>[`OQ-CR3`](#OQ-CR3) | **Designer paraphrase of 2026-11-17 owner choice (pre-`D-PR1`, verbatim words not recorded in `89c2de58`; designer's decision, the owner may overturn it).** The judge sees both texts, the reason, and which replaced which, and its prompt says *replaced*, not *added*. The prior text is the only thing that makes a weakening visible to the judge. | 2026-11-17, designer paraphrase | [Section 3.1](#31-judge-brief-display), [Section 4](#4-observatory-item-page-display) | Yes (`criterionsupersession.Format` in [`supersession.go`](../../tillr-drain/internal/criterionsupersession/supersession.go), wired into [`judge.go`](../../tillr-drain/drain/judge.go) and [`split_closing.go`](../../tillr-drain/internal/splitclosing/split_closing.go) in `c9d4e323`; [`ItemDetailPane.tsx`](../../tillr-view/web/src/components/ItemDetailPane.tsx) in `d55be1cf`) |
| <a id="OQ-CR4"></a>[`OQ-CR4`](#OQ-CR4) | **Designer's decision; the owner may overturn it.** The judge step gets no separate check of a criterion's premise. A judge reports an expired premise with the `blocked` or `defective` verdict it already has, and a worker with a `definition` obstacle. **Rejected:** a structural check that named files or checks still exist (misses quoted measurements that stop holding) and a new "premise moved" state (redundant with `blocked` with a waiter). | 2026-11-18, designer | [Section 3.3](#33-defective-judge-close-routing-and-expired-premises) | Yes |
| <a id="OQ-CR5"></a>[`OQ-CR5`](#OQ-CR5) | **Designer paraphrase of 2026-11-17 owner choice (pre-`D-PR1`, verbatim words not recorded in `89c2de58`; designer's decision, the owner may overturn it).** An unsatisfiable criterion stays a judge finding (`defective`), with no new verdict value, and the repair is to reopen the item and then supersede the criterion, keeping the sequence legal and cheap. | 2026-11-17, designer paraphrase | [Section 3.3](#33-defective-judge-close-routing-and-expired-premises) | Yes (`defective` close + `item.Reopen` + `SupersedeCriterion` in `154bb082`, `50999f3c`) |
| <a id="OQ-CR6"></a>[`OQ-CR6`](#OQ-CR6) | **Designer paraphrase of 2026-11-17 owner choice (pre-`D-PR1`, verbatim words not recorded in `89c2de58`; designer's decision, the owner may overturn it).** A supersession refuses a verdict in flight: the mismatch between the judged text and the current text rejects it and the item is judged again against the current text, because a verdict names the world it judged. | 2026-11-17, designer paraphrase | [Section 3.2](#32-in-flight-verdict-invalidation) | Yes (`CriterionHash` + `supersessionStale` / `criterionsupersession.VerdictStale` in [`judge.go`](../../tillr-drain/drain/judge.go) and [`supersession.go`](../../tillr-drain/internal/criterionsupersession/supersession.go) in `c9d4e323`) |
| <a id="OQ-CR7"></a>[`OQ-CR7`](#OQ-CR7) | **Owner ruling:** The design seat replaces a criterion's text after a verdict has frozen it: when a judge finds a criterion `defective`, the loop sends the item to the design seat, which reopens it and writes the replacement and its reason, returning the item to the queue with both texts and the reason shown on its page and to the judge without asking the owner. Ruled on 2026-11-20 as a review comment: *"A — the design seat: it already rewrites a criterion before a verdict, it is neither the worker nor the judge, and your ruling of 2026-11-17 chose visibility over a narrower permission."* | 2026-11-20, owner | [Section 3.3](#33-defective-judge-close-routing-and-expired-premises) | Yes (`routeDefectiveToDesign` in [`judge.go`](../../tillr-drain/drain/judge.go) and `judge-defective` mover in [`holdrules.go`](../../tillr-drain/holdrules/holdrules.go) / [`hold-rules.json`](../../tillr-drain/contract/holds/hold-rules.json) in `50999f3c`) |

### 5.1. What must not change and rejected alternatives

Four invariants from `P1` must not be broken: no bare retraction without recording the removed text, no supersession hidden from the judge, no in-place rewrite of frozen history, and no owner-only repair permission that parks items waiting on one person.

| Alternative | Verdict |
| :--- | :--- |
| Leave it; `defective` is the repair | Rejected. `defective` answers a wrong bar by closing the item and freezing the condemned text. |
| Append a retraction sentence to the criterion | Rejected. Produces a self-contradicting text the judge is told to apply in full. |
| File a replacement item and drop the old one | Rejected as the standing mechanism. Orphans the old item's runs and verdicts with no link. |
| Hand-edit the frozen record | Rejected. Destroys the audit trail and leaves recorded verdicts naming a text that no longer exists. |
| Expire a criterion after some number of verdicts | Rejected. Makes the bar a function of effort rather than the world. |
| Let the judge propose the replacement text | Rejected. A proposal is authorship, and the judge may not author the bar it applies. |
