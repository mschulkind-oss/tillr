---
title: "Bulk retry for items held on post-gate reader judge-unreadable refusals"
status: accepted
stage: DECIDED
stage-since: 2026-12-18
updated: 2026-12-18
tags:
  - tillr
  - tillr-drain
  - holds
  - workflows
  - design
summary: "tillr-drain retry gains an --all-matching judge-unreadable form. It records one ordinary retry authorization for every item the planner holds on a judge-unreadable refusal that post-gate readers wrote, so an operator can release the items a workflow switch left held in one command. It is the bulk-release alternative the request offers; the planner gains no automatic release."
next: "The build seat builds D-RPU1 to D-RPU4 and the tests in Section 3."
depends-on:
  - landing-principles.md
vantage:
  status-chip: true
---

# Bulk retry for items held on post-gate reader `judge-unreadable` refusals

**Status:** 2026-12-18. Decided; not built. No question is open. [`D-RPU1`](#D-RPU1) through [`D-RPU4`](#D-RPU4) in the [Decision Ledger](#4-decision-ledger) are the designer's decisions, made in answer to an operator-filed request (Flapboard ticket `TILLR-192-stale-reconciliation-and-judge-holds`), and the owner may overturn any of them. No owner ruling is quoted here.

> **In short.** *Post-gate review* is the loop step that `postGateReview` runs on a candidate after the gate passes and before it lands. It loads the compliance rulebooks, then runs read-only reader sessions (`compliance`, `landing`, `audit:<doc>`). When a reader's output cannot be read even after a retry, the drain holds the item as `judge-unreadable`. The request reports 17 such items left held after a repository switched `[workflows.default]`, and offers two fixes: an automatic release or a bulk release path. This design takes the bulk path: `tillr-drain retry --all-matching judge-unreadable --by <who> --why <reason>` records, for every item held on a post-gate *reader* refusal, the same retry authorization the operator can already record one item at a time.

**No ruling is needed.** The request's words leave the choice between its two fixes to whoever builds it. The bulk path works whatever turned post-gate review off or left it on, needs no definition of a "retired" reader that the tree does not hold ([Section 1](#1-diagnosis), item 1), and grants no new authority. Standard practice and the standing rulings settle the rest.

---

## 1. Diagnosis

Checked on `600b1a78c4c8` on 2026-12-18:

1. **Workflows do not declare post-gate readers.** No workflow JSON under `config/tillr/workflows/` or `config/tillr/charters/git-lean/workflows/` names one. Post-gate review is switched for the whole store by `postGateReviewEnabled` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go): off for a loop that does not land, when no reader set is configured and no backend is mapped to the `compliance` seat, or when the store's recorded charter is `git-lean`. Changing only `[workflows.default]` touches none of these, so "the item's active workflow no longer declares post-gate readers" is not a fact the tree records.
2. **The step writes `judge-unreadable` in two places, with two fixed details.** `postGateReview` computes one group id per run and head, `group := judgeRunID(c.RunID + "-pgr-" + shortSHA(c.HeadSHA))`, and passes it to `holdJudge` with `ReasonJudgeUnreadable`:
   - when `reviewRules` fails, before any reader runs, with detail `"compliance rulebooks unreadable: "` followed by the error;
   - in the `postgatereview.ActionUnreadable` branch, after the readers, with detail `"post-gate reader unreadable after a retry in a fresh session: " + strings.Join(decided.Unreadable, ", ")`.

   `holdJudge` appends a `drain.refusal` with `step: "judge-unreadable"` on that group id and records the candidate's `head_sha`. Both detail strings have been unchanged since post-gate review was introduced in `ff8c177d` (2026-11-29): `git log -S'post-gate reader unreadable after a retry in a fresh session' -- tools/tillr-drain` and `git log -S'compliance rulebooks unreadable: ' -- tools/tillr-drain` each list only that commit.
3. **The reader branch writes its route first.** Just before the reader refusal, `recordPostGate` appends a `review.post_gate.route` event (`postGateRouteKind`) on the item. Its payload (`postGateRoute`) carries `run_id`, `head_sha`, `action` (here `"unreadable"`, `postgatereview.ActionUnreadable`) and `unreadable`, the same reader list the refusal's detail joins. The rulebook branch returns before any route is written.
4. **The planner's hold yields to a retry authorization.** In [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go) the hold case that returns `retryHoldReason` applies only while `retry == nil`, where `retry := p.retryFor(item.ItemID)`. An authorization recorded by `AuthorizeRetry` in [`retries.go`](../../tools/tillr-drain/drain/retries.go) therefore releases a `judge-unreadable` hold today, one item and run at a time (`--item`, `--run`, `--by` and `--why` are all required).
5. **`clear-fault` is the wrong face.** `tillr-drain clear-fault --all-matching` clears recorded faults. A refusal-driven hold is not a recorded fault.

---

## 2. The contract

### 2.1 Take the bulk-release alternative (`D-RPU1`)

`tillr-drain retry` gains one form: `--all-matching judge-unreadable`, given with `--by` and `--why` (and optionally `--acknowledge`, applied to every authorization), and without `--item`, `--run` or `--re-gate`. `judge-unreadable` is the only accepted value: any other value, or a combination with `--item`, `--run` or `--re-gate`, is a usage error, so the form cannot widen to other hold reasons.

**Rejected:** automatic release in the planner. The request offers it as the other alternative, not as a second requirement. It would need a definition of a retired reader that the tree does not record ([Section 1](#1-diagnosis), item 1), and it would not cover a store whose post-gate review stays on after a default-only switch. **Rejected:** extending `clear-fault` to refusal holds ([Section 1](#1-diagnosis), item 5).

### 2.2 Which holds match: post-gate reader refusals only (`D-RPU2`)

An item matches when the planner holds it as `judge-unreadable` (`retryHoldReason`, which reads the hold recorded for the item's latest run) and the `drain.refusal` with `step: "judge-unreadable"` behind that hold, *F*, is a *post-gate reader refusal* (a term this document coins). F is one when the item has some `review.post_gate.route` event *R* with `action` `"unreadable"`, and all three hold:

- F's object id equals `judgeRunID(R.run_id + "-pgr-" + <first 12 characters of R.head_sha>)`;
- F's `head_sha` equals R's `head_sha`;
- F's `detail` equals `"post-gate reader unreadable after a retry in a fresh session: "` followed by R's `unreadable` list joined with `", "`.

The first two tie F to the post-gate step at R's run and head. The third ties it to the reader branch: it is the exact string that branch writes from R's reader list ([Section 1](#1-diagnosis), items 2 and 3). A rulebook-load refusal's detail begins `"compliance rulebooks unreadable: "` and can never equal it, so a rulebook refusal never matches, whatever routes exist at the same run and head. The match does not claim F and R were written by one review; when several reviews of a run and head were unreadable, F matches any of them whose reader list it names, and every such F is a reader refusal.

The build extracts that detail into one function that both the reader branch of `postGateReview` and the matcher call, so the writer and the match cannot drift. A test pins the string's exact form, because refusals already stored were written with it.

**Does not match, and stays held:** a rulebook-load refusal; a `judge-unreadable` refusal from a workflow's own judge stage (its object id is not a post-gate group id); any reader refusal whose detail names readers no route at that run and head names.

**Rejected:** matching every `judge-unreadable` refusal on a post-gate group id. That includes rulebook-load refusals, which no reader wrote, and the request asks only about holds left by post-gate readers. **Rejected:** matching on the detail prefix alone, without a route. The route is the structured record of which readers were unreadable. **Rejected:** checking whether post-gate review is still on. The operator who runs the command decides that the readers are retired for these items; the command records that decision as the existing per-item retry would.

### 2.3 What it records and reports (`D-RPU3`)

For each matched item, the command calls `AuthorizeRetry` once, on the item's latest run, with the given `--by`, `--why` and `--acknowledge`, so every check the per-item form applies still applies. Each item is authorized in its own transaction. The output lists every authorized item and every refused item with the refusal `AuthorizeRetry` gave, and the command exits non-zero when any matched item was refused. With no match it says so and exits zero. No refusal is skipped silently.

**Rejected:** one transaction for the whole batch. One refused item would block every other release.

### 2.4 What a released item does (`D-RPU4`)

Nothing new. The planner reads each authorization as it reads a per-item retry today ([Section 1](#1-diagnosis), item 4): the hold no longer applies and the item dispatches on a later pass, subject to every other hold. Its workflow comes from the normal selection (`selectWorkflowFromStored` in [`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)), which this design does not change. If post-gate review still runs in the store, the item's next candidate goes through it again, and a reader that is still unreadable holds it again.

The hold rule `judge-unreadable` in [`hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), its mover and `postGateReviewEnabled` are unchanged.

---

## 3. Verification and scope

Tests in the drain package and the `tillr-drain retry` face:

- **The requested switch, then a bulk retry, makes them dispatchable.** Several items are held on post-gate reader refusals (an `unreadable` route and its matching refusal). `[workflows.default]` is switched to map `build` to `work-then-judge@v1`. `retry --all-matching judge-unreadable --by operator --why <reason>` records one retry authorization per item, and the next plan dispatches each item instead of holding it as `judge-unreadable`.
- **A rulebook-load refusal does not match.** An item whose latest refusal is a rulebook refusal stays held and is not listed, including when an `unreadable` route exists at the same run and head.
- **A workflow judge-stage refusal does not match.** A `judge-unreadable` refusal whose object id is not a post-gate group id stays held and is not listed.
- **A reader list no route names does not match.** A reader refusal whose detail names readers different from every `unreadable` route at its run and head stays held.
- **The detail is pinned.** The shared detail function returns exactly `"post-gate reader unreadable after a retry in a fresh session: compliance, landing"` for readers `compliance` and `landing`.
- **A refused item is reported, not skipped.** When `AuthorizeRetry` refuses one matched item, the others are still authorized, the refused one is listed with its refusal, and the command exits non-zero.
- **Usage is bounded.** `--all-matching` with any value but `judge-unreadable`, or together with `--item`, `--run` or `--re-gate`, is a usage error.

**Out of scope.** No automatic release in the planner, no change to `tillr-drain clear-fault`, the hold rule or its mover, `postGateReviewEnabled`, or workflow selection.

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-RPU1"></a>`D-RPU1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Take the request's bulk-release alternative: `tillr-drain retry --all-matching judge-unreadable --by <who> --why <reason>`, refusing any other value and any combination with `--item`, `--run` or `--re-gate`. **Rejected:** automatic release in the planner. **Rejected:** extending `clear-fault`. | 2026-12-18, designer; earlier same-day drafts that also released holds automatically were refused by check runs before landing | The request offers either fix. This one needs no retirement fact the tree lacks, covers a default-only switch, and batches an authority the operator already holds. |
| <a id="D-RPU2"></a>`D-RPU2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** An item matches only when its latest `judge-unreadable` refusal is a post-gate reader refusal ([Section 2.2](#22-which-holds-match-post-gate-reader-refusals-only-d-rpu2)): its object id and `head_sha` rebuild from an `unreadable` route, and its `detail` equals the reader-branch detail built from that route's `unreadable` list. The detail comes from one shared function, pinned by a test. **Rejected:** matching every refusal on a post-gate group id. **Rejected:** a detail-prefix match without a route. **Rejected:** checking whether post-gate review is on. | 2026-12-18, designer | Only the reader branch writes that detail, so rulebook-load refusals, which no reader wrote, never match. |
| <a id="D-RPU3"></a>`D-RPU3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** One `AuthorizeRetry` call per matched item on its latest run, each in its own transaction, listing authorized and refused items, exiting non-zero on any refusal. **Rejected:** one all-or-nothing transaction. | 2026-12-18, designer | Every per-item check still applies, and no refusal is skipped silently. |
| <a id="D-RPU4"></a>`D-RPU4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** A released item follows the planner's existing handling of a retry authorization and the normal workflow selection; the hold rule, its mover and `postGateReviewEnabled` are unchanged. | 2026-12-18, designer | The planner's hold case already yields to a retry authorization. |
