---
title: "Show review seats the recorded offer-check result, and leave the held-item check to the mechanic router"
status: accepted
stage: DECIDED
stage-since: 2026-12-18
updated: 2026-12-19
tags:
  - tillr
  - tillr-drain
  - tillr-run
  - review
  - design
summary: "The brief of a review-seat node that judges a build candidate lists the latest recorded offer-check result for the candidate tree, or says none was recorded, and tells the reviewer not to reject a candidate only because the build report is terse. Passing offer-checks are recorded too, so a pass can be shown. The build brief asks for an optional VERIFIED: line before RESULT: done. The check that keeps an item whose non_converging_refusals reading is held off the build seat is added to mechanic plan Task s6, the router that decides where such an item goes."
vantage:
  status-chip: true
---

# Show review seats the recorded offer-check result, and leave the held-item check to the mechanic router

**Status:** 2026-12-18. Decided; not built. [`D-RVE1`](#D-RVE1) through [`D-RVE4`](#D-RVE4) in the [Decision Ledger](#6-decision-ledger) are the designer's decisions, made in answer to an operator-filed request, and the owner may overturn any of them. No owner ruling is quoted here; [Section 4](#4-the-held-item-check-belongs-to-the-mechanic-router-d-rve4) follows the owner's ruling [`R-MC1`](./tillr-mechanic-escalation.md#R-MC1) as the mechanic escalation design already reads it.

> **In short.** A review seat (the `review` seat, which judges a build candidate) today sees the build node's report and the tree, but not the offer-check (the scoped gate checks `tillr-run` runs when a worker offers a candidate for landing). A terse report such as a bare `RESULT: done` then reads as "no evidence", and the reviewer rejects work whose checks already ran. The review brief will list the latest recorded offer-check result for the candidate's tree, and say not to reject only because the report is terse. The build brief asks for a short `VERIFIED:` line. Separately, the request asks that an item whose `non_converging_refusals` reading is held never gets another build attempt. Where such an item goes instead is the mechanic router's decision, so that check is added to mechanic plan Task `s6` rather than built here.

**Why it matters.** A build run stopped on 2026-12-18 because an earlier answer to this request cited this document's sections before the document existed. This document settles the three things that run found unsettled: where the review evidence comes from and how it is shown ([Section 2](#2-recorded-offer-check-evidence-in-review-briefs-d-rve1-d-rve2)), the review and build wording ([Section 3](#3-review-and-build-wording-d-rve3)), and where the check on a held reading is built ([Section 4](#4-the-held-item-check-belongs-to-the-mechanic-router-d-rve4)).

**Needs your ruling:** None. The tree and the mechanic escalation design settle every choice below.

---

## 1. Diagnosis

Checked on `055b805bacd4` on 2026-12-18:

1. **Offer-check results are recorded only when they do not pass.** `RunOfferChecks` in [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) runs `tillr-gate checks --offer --scope-to-change --base <base> --head <head> --worktree <cwd> --logs <dir>`. When the verdict parses and its outcome is a pass, the function returns before it appends anything to `offer-checks.jsonl` (the line `if parsedOK && outcome == checkresult.Pass {` and the `return nil` after it). Only a failing or unreadable result is appended, with `seq`, `at`, `call_id`, `base_sha`, `head_sha`, `tree_sha`, `result`, `wall_ms`, `failed_checks` and `checks` (each check's `id`, `result`, `duration_ms`, and `log_path` when a log was kept).
2. **Each recorded line becomes a store event.** `observeOfferChecks` in [`tools/tillr-run/run/progress.go`](../../tools/tillr-run/run/progress.go) appends one `run.offer-check` event (`OfferCheckKind` in [`tools/tillr-run/run/schema.go`](../../tools/tillr-run/run/schema.go)) per new line, with the line's fields merged into `baseRunEventPayload`, which carries `run_id` and, when the run has an item, `item_id`.
3. **The review brief shows the build report only.** `workflowNodeBrief` in [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) adds "Read the previous node report" and quotes the previous report for a node with no declared inputs. It names no offer-check result, and its `judge` wording says only when to end `RESULT: done` or `RESULT: failed`.
4. **The build brief asks for a bare ending.** Four tracked source build brief templates carry the sentence "Your final message on success is just `RESULT: done`." (checked on `55467f963746` on 2026-12-19): [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md), [`config/tillr/charters/git-lean/brief-template.md`](../../config/tillr/charters/git-lean/brief-template.md), [`tools/tillr/definition/builtin/git-lean/brief-template.md`](../../tools/tillr/definition/builtin/git-lean/brief-template.md), and [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md). The two templates under `tools/` also have pack mirrors under `yolo-packs/tillr/files/local/share/tillr/` synced by `just pack-sync`.
5. **The `non_converging_refusals` reading routes nothing yet.** `ComputeWith` in [`tools/tillr-drain/internal/mechanic/readings.go`](../../tools/tillr-drain/internal/mechanic/readings.go) sets `NonConvergingRefusals.Held` when the reading meets the `[mechanic]` threshold, and its package comment says nothing there routes an item. `tools/tillr-drain/internal/planner/plan.go` does not import the package (`rg -n 'internal/mechanic' tools/tillr-drain/internal/planner/plan.go` returns nothing on this base). The planner already refuses a retry when a per-item circuit breaker has tripped: it reads every open item's breaker state once (`runhistory.ReadCircuitBreakerStatesForItems`) and checks it with `circuitBreakerTripped` before allocating. `item.SeatMechanic` and the mechanic pool exist (mechanic plan Task `s2`), and `isMechanicDecision` in `plan.go` already sends a mechanic decision to that pool.

---

## 2. Recorded offer-check evidence in review briefs (`D-RVE1`, `D-RVE2`)

### 2.1 Record passing offer-checks too (`D-RVE1`)

`RunOfferChecks` appends the `offer-checks.jsonl` line for every parsed verdict, passing or not, with the same fields. A passing line has an empty `failed_checks` and no `log_path` on its checks, because passing logs are still removed. Nothing else changes: a pass still returns no refusal, and `observeOfferChecks` turns the line into a `run.offer-check` event as it does today.

**Rejected:** reading the gate's own records for the candidate. The offer-check is the run's own pre-landing check and already has an event; a second source would need its own binding to the candidate.

### 2.2 What the review brief shows (`D-RVE2`)

A **candidate review node** *(coined here)* is a workflow node on the `review` seat that judges a build candidate in a target worktree: every `review`-seat node except the `check` node of [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json), which `conflictCheckNode` in `node_brief.go` identifies. For every candidate review node, `workflowNodeBrief` adds a section **Recorded verification** before the previous node's report:

- **Which record.** The candidate tree is `git rev-parse HEAD^{tree}` in the node's target worktree. The record is the newest `run.offer-check` event whose payload `item_id` is the node's item and whose `tree_sha` is that tree. "Newest" is the store's own append order: the highest `seq` column of the `events` table (`seq INTEGER PRIMARY KEY AUTOINCREMENT` in [`tools/tillr/event/append.go`](../../tools/tillr/event/append.go)). It is never the payload's `seq` field: `nextOfferCheckSeq` in `landing.go` reads only one run's own `offer-checks.jsonl` (the run's durable directory) and returns `1` when that file is absent, so two runs' payload values do not order against each other. Matching on the tree, not the run, keeps the evidence true after a rebase that leaves the tree unchanged and false after any change to it.
- **What it lists.** The command as `tillr-gate checks --offer --scope-to-change --base <base_sha> --head <head_sha>`, the overall `result`, and one line per check with its `id`, `result` and `duration_ms`.
- **When none matches.** One line: `No offer-check result was recorded for the candidate tree.` The section is never left out, so a reviewer can tell "not recorded" from "not shown".
- **When the store cannot be read.** The staging step fails with the read error, as other store reads in staging do; it does not fall back to "none recorded".

A conflict-answer check node is not a candidate review node. Its brief does not change: it judges a committed design answer, not a build candidate, and its answer report is already withheld.

---

## 3. Review and build wording (`D-RVE3`)

**Review.** Every candidate review node's brief ([Section 2.2](#22-what-the-review-brief-shows-d-rve2)) gets one sentence: "Do not reject a candidate only because the build report is terse, such as a bare `RESULT: done`; judge the diff, the tree and the recorded verification." A reviewer may still reject for a real finding, including a recorded failing check.

**Build.** All four source build brief templates in [Section 1](#1-diagnosis), item 4 ([`config/tillr/brief-template.md`](../../config/tillr/brief-template.md), [`config/tillr/charters/git-lean/brief-template.md`](../../config/tillr/charters/git-lean/brief-template.md), [`tools/tillr/definition/builtin/git-lean/brief-template.md`](../../tools/tillr/definition/builtin/git-lean/brief-template.md), and [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md)), replace "Your final message on success is just `RESULT: done`." with a request for one `VERIFIED: <commands run and their result>` line before `RESULT: done`. The line is optional: its absence refuses nothing, and no parser reads it for a verdict. `just pack-sync` carries the template change to its pack mirrors (`yolo-packs/tillr/files/local/share/tillr/tillr/definition/builtin/git-lean/brief-template.md` and `yolo-packs/tillr/files/local/share/tillr/tillr-run/backends/brief-template.md`).

**Rejected:** making `VERIFIED:` required. The recorded offer-check is the evidence; a required line would add a refusal for worker prose, which is what this design removes.

---

## 4. The held-item check belongs to the mechanic router (`D-RVE4`)

Request point 3 asks that a held item cannot race-launch another build attempt. Keeping the build attempt back is only half the work: the item also needs a next actor, because a hold with no actor stops progress, which [`R-MC1`](./tillr-mechanic-escalation.md#R-MC1) forbids. Choosing that actor is the unified router of the mechanic escalation design: [`D-MC3`](./tillr-mechanic-escalation.md#D-MC3) ([Section 2.2](./tillr-mechanic-escalation.md#22-agreement-with-gate-refusal-split-signals-and-verifier-less-splits-d-mc3) of that design) and [`D-MC5`](./tillr-mechanic-escalation.md#D-MC5), built as mechanic plan Task `s6`, whose criterion `c2` already names planning in `plan.go`.

**Why it cannot be built ahead of `s6`.** On `055b805bacd4` the router's inputs do not yet line up with [`D-MC3`](./tillr-mechanic-escalation.md#D-MC3), so a planner check that routes a held item on its own would either guess or contradict it:

- **Split signals are not evaluated on every charged refusal.** The refusal path in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) calls `verifierSplitCall` on a `gate` refusal only when the refusal is not repeated, has no block conflict, is not a restart on the tip, has a head, and `measureCandidateSize` succeeds (`if size, err := l.measureCandidateSize(ctx, candidate); err == nil {`). `ChargesStep` in [`tools/tillr-drain/internal/mechanic/readings.go`](../../tools/tillr-drain/internal/mechanic/readings.go) counts that refusal either way. A held reading with no pending split call therefore does not show that split signal `S1` was evaluated and did not hold, which [`D-MC3`](./tillr-mechanic-escalation.md#D-MC3) rule 1 needs before routing to `mechanic`.
- **The split evaluator runs on generated repairs.** `verifierSplitCall` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) has a doc comment saying it routes only on measured signal `S1` "on every item kind", so a generated repair (`fixer-main-*`, `defect-*`) can get a pending split call, while [`D-MC3`](./tillr-mechanic-escalation.md#D-MC3) rule 3 sends generated repairs to `mechanic` directly.

Settling both is the job Task `s6` already has. A second, partial router in the planner would need its own answer to each, and would then have to be kept in step with `s6`.

**What changes.** Mechanic plan Task `s6` gains criterion `c5`, carrying the request's words: before the planner allocates an attempt on any seat but `mechanic` for an item whose seat is not `mechanic`, it computes `non_converging_refusals` with `mechanic.ComputeWith` from the same store reader it plans from, so every refusal stored before that read counts, including one the pass settled just before planning. While the reading is held, it allocates no build-seat attempt and routes the item as `s6`'s router decides. A planner unit test seeds an item whose last refusal reaches the threshold just before `Plan` reads and finds no build-seat attempt allocated. Like the per-item circuit breaker, which the planner reads once (`runhistory.ReadCircuitBreakerStatesForItems`) and checks with `circuitBreakerTripped` before allocating, the reading is taken once per plan and checked at each allocation.

**Rejected:** a planner check built before `s6` that holds the item with no actor, which stops progress against [`R-MC1`](./tillr-mechanic-escalation.md#R-MC1). **Rejected:** a planner check built before `s6` that routes the held item itself, which needs the two answers above ahead of the router that owns them.

---

## 5. Verification and scope

- **Recording passes.** A `tillr-run` test runs `RunOfferChecks` against a fake gate that passes and finds one `offer-checks.jsonl` line with `result` `pass`, the head's `tree_sha` and every check.
- **Review evidence.** A `tillr-drain` test stages a candidate review node with a matching `run.offer-check` event and finds the command, shas, result and each check in the brief; a second case with no matching tree finds the "No offer-check result was recorded" line. Both briefs carry the terse-report sentence. A third case stages a conflict-answer `check` node and finds neither the section nor the sentence.
- **Build wording.** A brief test finds the `VERIFIED:` request, and an ending test accepts a report with no `VERIFIED:` line.
- **Held item.** Mechanic plan Task `s6` carries the planner unit test, in its criterion `c5`.
- **Out of scope.** Mechanic plan Task `s6`, including its new criterion `c5`; review verdict parsing; the gate itself.

---

## 6. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-RVE1"></a>`D-RVE1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** `RunOfferChecks` records every parsed offer-check verdict in `offer-checks.jsonl`, passing ones included, with the same fields; passing logs are still removed. **Rejected:** reading the gate's records instead. | 2026-12-18, designer | A review cannot show a pass that was never recorded. |
| <a id="D-RVE2"></a>`D-RVE2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Each candidate review node's brief (a `review`-seat node other than a conflict-answer `check` node) has a **Recorded verification** section: the newest `run.offer-check` event for the item, by the store's `events.seq` order and never the payload's per-run `seq`, whose `tree_sha` is the candidate `HEAD^{tree}`, listing command with base and head shas, result, and each check's id, result and duration, or one line saying none was recorded. A store read error fails staging. | 2026-12-18, designer | The evidence is bound to the tree under review, and "none" is stated rather than implied. |
| <a id="D-RVE3"></a>`D-RVE3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Candidate review node briefs say not to reject only because a build report is terse; all four source build brief templates (`config/tillr/brief-template.md`, `config/tillr/charters/git-lean/brief-template.md`, `tools/tillr/definition/builtin/git-lean/brief-template.md`, and `tools/tillr-run/backends/brief-template.md`, plus pack mirrors via `just pack-sync`) ask for an optional `VERIFIED:` line before `RESULT: done`, whose absence refuses nothing. **Rejected:** a required `VERIFIED:` line. | 2026-12-18 (updated 2026-12-19), designer | Recorded checks are the evidence; worker prose is a convenience. |
| <a id="D-RVE4"></a>`D-RVE4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** The check that keeps an item whose `non_converging_refusals` reading is held off the build seat is mechanic plan Task `s6` criterion `c5`: the planner computes the reading from its own snapshot, allocates no build-seat attempt while it is held, and routes the item as `s6`'s router decides. **Rejected:** a planner check ahead of `s6` that holds the item with no actor; one that routes the item itself. | 2026-12-18, designer | Routing a held item is [`D-MC3`](./tillr-mechanic-escalation.md#D-MC3)'s decision, and on this base split signals are not evaluated on every charged refusal and run on generated repairs, which only `s6` settles. |
