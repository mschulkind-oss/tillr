---
title: "Repairing a frozen criterion — implementation plan"
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - criterion-repair.md
summary: "Implementation plan for criterion-repair.md (OQ-CR1 through OQ-CR7 settled): append-only criterion supersession store and tillr item supersede CLI (cr1), judge brief display and in-flight verdict invalidation (cr2), routing judge-defective closes to the design seat (cr3), item page display in tillr-view (cr4), and design audit/settlement to BUILT (cr5)."
vantage:
  status-chip: true
---

# Repairing a frozen criterion — implementation plan

**Design:** [`criterion-repair.md`](./criterion-repair.md)
**Design stamped at:** `3737958d2cd818abaf4813cf5bda5591069b23db`

Every question in [`criterion-repair.md`](./criterion-repair.md) is settled in its [Decision Ledger](./criterion-repair.md#decision-ledger) ([`OQ-CR1`](./criterion-repair.md#decision-ledger) through [`OQ-CR7`](./criterion-repair.md#decision-ledger)).

## Ground truth on HEAD

- **Criterion freeze refusal (`criterion-frozen`) is built:** `carryCriteria` in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), `RecordAmendment` in [`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go), and [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go) refuse edits to any criterion that has a recorded verdict (`state != ""`) with rule `criterion-frozen`.
- **Verdict hash enforcement (`CriterionHash`) is built:** `CriterionHash` in [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go) and [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) binds every recorded verdict to the SHA-256 of the criterion text it judged, rejecting mismatches.
- **Reopen is built:** `Reopen` (`tillr item reopen`) in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) writes an append-only reopen record with a required reason and actor and restores the item to its pre-close state.
- **`judge-defective` currently holds on `owner`:** [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), and [`tools/tillr-drain/contract/names/hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt) hold `defective` judge closes on `owner` rather than routing them to the `design` seat.
- **No criterion supersession record exists:** `rg -n -i 'supersession|superseded' tools/tillr-item -g '!*_test.go'` finds only the unrelated owner-decision supersession record; there is no `item_criterion_supersessions` table, no `tillr item supersede` command, and no judge or item-page display of replaced criterion text and reason.

## Tasks

### Task cr1: Append-only criterion supersession store, CLI, show, and export in tillr-item

Implement the append-only criterion supersession record, `SupersedeCriterion` and `tillr item supersede` CLI, `show` projection, and `export`/`import` round-tripping in [`tools/tillr-item`](../../tools/tillr-item), plus `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'Supersede|CriterionFrozen|Export|Show' && go -C tools/tillr-item test . -run 'Supersede' && just fast-checks`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) adds the append-only `item_criterion_supersessions` table (`item_id`, `criterion_id`, `seq`, `prior_text`, `prior_hash`, `new_text`, `new_hash`, `reason`, `by`, `at`) and an `item.criterion-superseded` event kind in [`tools/tillr-item`](../../tools/tillr-item).
  - **c2:** `SupersedeCriterion` and `tillr item supersede --item <id> --criterion <cid> --text <new-text> --reason <reason> --by <who>` (modeled on `Reopen` in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go)) require non-empty reason, actor, and new text; refuse missing or unfrozen criteria, closed or terminal items, and landing-in-progress; append the supersession record; update `item_criteria.text` to the standing text; and reset `item_criteria.state` to `''` so the criterion can be judged afresh while `CriterionHash(text)` rejects any verdict written against prior text.
  - **c3:** [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) exposes per-criterion supersession history and [`tools/tillr-item/item/export.go`](../../tools/tillr-item/item/export.go) round-trips `item_criterion_supersessions`, with targeted tests in [`tools/tillr-item/item`](../../tools/tillr-item/item) and [`tools/tillr-item`](../../tools/tillr-item) and the pack mirror synced via `just pack-sync`.

### Task cr2: Judge brief supersession display and in-flight verdict invalidation in tillr-drain

Update judge brief generation and verdict intake handling in [`tools/tillr-drain`](../../tools/tillr-drain) so the judge sees replaced criterion text and reason and discards stale in-flight verdicts after a supersession, plus `just pack-sync`.

- **Seat:** `build`
- **After:** cr1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Judge.*Supersession|JudgeBrief' && just fast-checks`
- **Criteria:**
  - **c1:** Judge brief generation in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) and [`tools/tillr-drain/internal/splitclosing/split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go) reads `item_criterion_supersessions` and renders the replaced text, current standing text, reason, and which replaced which, explicitly stating *replaced* and never *added* ([`OQ-CR3`](./criterion-repair.md#decision-ledger)).
  - **c2:** [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) handles a `criterion-hash` rejection caused by a criterion supersession while a judge is in flight by discarding the stale receipt and starting a fresh judge session against the updated brief (mirroring `isAmendmentStaleError` and `isEditStaleError`, per [`OQ-CR6`](./criterion-repair.md#decision-ledger)).
  - **c3:** Any new helpers live under [`tools/tillr-drain/internal/`](../../tools/tillr-drain/internal/), `TestArchitecture` in [`tools/tillr-drain`](../../tools/tillr-drain) passes without raising ceilings, targeted judge tests pass, and `just pack-sync` is committed.

### Task cr3: Route defective judge closes to the design seat in tillr-drain

Route `defective` judge closes to the `design` seat to reopen and supersede the criterion instead of holding on `owner`, plus `just pack-sync`.

- **Seat:** `build`
- **After:** cr1, cr2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./holdrules -run 'Defective|JudgeDefective' && just fast-checks`
- **Criteria:**
  - **c1:** Per [`OQ-CR5`](./criterion-repair.md#decision-ledger) and [`OQ-CR7`](./criterion-repair.md#decision-ledger), when a judge closes an item as `defective`, [`tools/tillr-drain`](../../tools/tillr-drain) routes the item to the `design` seat instead of holding on `owner` (`judge-defective`).
  - **c2:** The `design` seat receives the defective verdict reason and frozen criterion text so it can reopen the item with a reason and supersede the criterion with replacement text and reason, returning the item to the queue without asking the owner.
  - **c3:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), and [`tools/tillr-drain/contract/names/hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt) (if needed) are updated so the hold view names the `design` seat as mover, `TestArchitecture` and targeted tests pass, and `just pack-sync` is committed.

### Task cr4: Item page display of criterion supersessions in tillr-view

Project and render per-criterion supersession history on the item page in [`tools/tillr-view`](../../tools/tillr-view) and its web UI, plus `just pack-sync`.

- **Seat:** `build`
- **After:** cr1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Criterion|Supersession|Serve' && just fast-checks`
- **Criteria:**
  - **c1:** [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) reads `item_criterion_supersessions` (guarded via `sqlite_master` for older stores) and [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) projects per-criterion supersession history on `criterionView`.
  - **c2:** [`tools/tillr-view/web/src/models/types.ts`](../../tools/tillr-view/web/src/models/types.ts) and [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx) display the replaced text(s), current text, reason, actor/time, and which replaced which (using *replaced*, not *added*, per [`OQ-CR2`](./criterion-repair.md#decision-ledger) and [`OQ-CR3`](./criterion-repair.md#decision-ledger)), with Go and Vitest tests passing and `just pack-sync` committed.

### Task cr5: Audit HEAD against the criterion-repair design and settle to BUILT

After `cr1`–`cr4` land, audit `HEAD` against [`criterion-repair.md`](./criterion-repair.md) and settle both design and plan documents to `stage: BUILT`.

- **Seat:** `design`
- **Workflow:** `single-worker@v1`
- **After:** cr1, cr2, cr3, cr4
- **Waits on questions:** none
- **Verify:** `uvx vantage-check docs/design/criterion-repair.md docs/design/criterion-repair-plan.md docs/tillr/roadmap.md && tools/gate/repo-gate documents HEAD~1 HEAD && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** Audit `HEAD` against [`OQ-CR1`](./criterion-repair.md#decision-ledger) through [`OQ-CR7`](./criterion-repair.md#decision-ledger) in [`docs/design/criterion-repair.md`](./criterion-repair.md), updating the `Built` column and status summary.
  - **c2:** Stamp both [`docs/design/criterion-repair.md`](./criterion-repair.md) and [`docs/design/criterion-repair-plan.md`](./criterion-repair-plan.md) to `stage: BUILT` and update [`docs/tillr/roadmap.md`](../tillr/roadmap.md) if needed so `uvx vantage-check`, `documents`, and `design-citations` pass.
