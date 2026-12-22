---
title: "Retry stale rebased-base settlements without stranding settle-failed holds"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - rebased-base
  - settlement
  - design
summary: "Route ReasonStaleBase refusals returned by (*Loop).settleRebasedBase in both landing-offer and workflow-node settlement through retryable stale-base abandonment instead of holdExaminationFailure (ReasonSettleFailed), stop structurally on a second refusal for the same item and trunk tip with ReasonStaleBase, resolve VerifyAndSettleRebasedBase against the caller's validated mainSHA before falling back to refs/heads/main while propagating revParse errors in settleNodeFormat, and clear pre-existing 28d5e38f ReasonStaleBase settle-failed holds automatically in releaseRebasedBaseSettleFaults."
depends-on:
  - ./landing-principles.md
  - ../reference/operating-rulings.md
  - ./tillr-planning-node-model-tiering.md
vantage:
  status-chip: true
---

# Retry stale rebased-base settlements without stranding settle-failed holds

**Status:** 2026-12-22. Decided; nothing here is built. Tree claims were checked on `f94099d5` by reading the named functions. [`D-RBS1`](#D-RBS1) through [`D-RBS4`](#D-RBS4) are **designer's decisions**, written from an operator-filed request; the owner may overturn any of them.

> **In short.** Commit `28d5e38f` changed `(*Loop).settleRebasedBase` so an off-trunk `effective_base_sha` that is still an ancestor of lane `HEAD` (or a `staged_base_sha` not on `rebased_from_head`) returns a `ReasonStaleBase` `*LaneRefusalError` instead of deleting `rebased-base.json`. Neither settlement caller handles that refusal: both return it to `(*Loop).examineClaimed`, where `(*Loop).holdExaminationFailure` records a `ReasonSettleFailed` (`settle-failed`) hold whose text `(*Loop).releaseRebasedBaseSettleFaults` does not match. In addition, `trunkgreen.VerifyAndSettleRebasedBase` prefers hardcoded `refs/heads/main` over its `mainSHA` argument and `(*Loop).settleNodeFormat` discards `revParse` errors, so the raw `effective_base_sha … is not an ancestor of refs/heads/main` error remains reachable. This design settles four points: retry the ended run via stale-base abandonment (`D-RBS1`), stop structurally on a repeat at the same trunk tip with `ReasonStaleBase` (`D-RBS2`), align `VerifyAndSettleRebasedBase` and `settleNodeFormat` on the resolved trunk tip (`D-RBS3`), and clear already-recorded `28d5e38f` `settle-failed` holds automatically (`D-RBS4`).

**Why it matters.** Turning a retryable stale-base refusal into an unclearable `settle-failed` hold violates [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) and [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), while retrying without a structural stop violates [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop).

**Needs your ruling:** None. Standing rulings settle every policy choice: [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) (no numeric retry counts). Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), zero open questions remain.

**Reads with:** [Landing principles](./landing-principles.md) and [Recover a conflict whose passed conflict-answer check lost its pending candidate](./conflict-check-pass-lost-candidate.md) (separate conflict-check path; not touched by this design).

---

## 1. Diagnosis on `f94099d5`

Checked on `f94099d5`, 2026-12-22, by reading the named functions.

1. **Why the earlier conflict citation does not govern this fault.** The worker's objection ran on `8f6aa060`, before commit `28d5e38f` (`fix(drain): retry stale rebased-base settlements`). It pointed at the retired recovery plan log (removed in `095e437a`) and [`docs/design/conflict-check-pass-lost-candidate.md`](./conflict-check-pass-lost-candidate.md). That document governs a passed `conflict-answer@v1` check run whose pending candidate was lost, not `rebased-base.json` settlement.
2. **Where `ReasonStaleBase` from `settleRebasedBase` still becomes `settle-failed`.** In [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go), `(*Loop).settleRebasedBase` checks `(offTrunk && !staleEff) || stagedFromMismatch` and returns `laneRefusalf(lane, ReasonStaleBase, ...)` with message `"%s for run %s has a stale base: effective_base_sha %s is off trunk or staged_base_sha %s is not an ancestor of rebased_from_head %s"`, keeping `<durableDir>/rebased-base.json` in place. Its two production callers propagate that error unchanged:
   - **Landing-offer path:** `(*Loop).validateLandingOffer` returns the error to `(*Loop).intakeLandingOffer` in [`tools/tillr-drain/drain/landing_call.go`](../../tools/tillr-drain/drain/landing_call.go). `intakeLandingOffer` special-cases only `*landingOfferMismatchError` (and `*noChangeWorktreeMismatchError` after the transaction) and returns `validateErr` to `(*Loop).settle` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), which returns `laneOutcome{err: err}`.
   - **Workflow-node path:** `(*Loop).settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) returns `true, err` directly to `(*Loop).settle`, which returns `laneOutcome{err: nodeErr}`.
   - **Examination failure boundary:** `(*Loop).examineClaimed` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) hands any non-nil `completion.outcome.err` (with empty `stop`) to `(*Loop).holdExaminationFailure` in [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go). `holdExaminationFailure` defaults `reason` to `ReasonSettleFailed` and switches only on `*answerDefinitionError`, `*decisionCollisionError`, `*seatDispatchConflictError`, and `isStoreReadFailure`. It does not recognize `*LaneRefusalError` or `ReasonStaleBase`, so it writes a `settle-failed` item fault.
3. **Why `releaseRebasedBaseSettleFaults` does not clear that fault.** In [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), `rebasedBaseStagedAncestorDetail` (called by `rebasedBaseStagedAncestorFaults` and `(*Loop).releaseRebasedBaseSettleFaults` from [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)) matches only three patterns: `"rebased-base.json staged_base_sha "` with `" is not an ancestor of effective_base_sha "`, `"rebased-base.json effective_base_sha "` with `rebasedBaseOffTrunkDetail`, and `"rebased-base.json effective_base_sha "` or `"rebased-base.json effective_node_base_sha "` with `" is not an ancestor of HEAD"` or `" is not a valid commit"`. It does not match `"rebased-base.json for run <run> has a stale base: ..."`, leaving any `28d5e38f` `settle-failed` hold stuck.
4. **Why the raw `refs/heads/main` error remains reachable.** In [`tools/tillr-drain/internal/trunkgreen/rebased_base.go`](../../tools/tillr-drain/internal/trunkgreen/rebased_base.go), `VerifyAndSettleRebasedBase` initializes `trunkTip := "refs/heads/main"` and consults `mainSHA` only when `refs/heads/main^{commit}` does not exist. Meanwhile `(*Loop).settleNodeFormat` in `tools/tillr-drain/drain/workflow.go` executes `mainSHA, _ := l.revParse(ctx, l.cfg.Root, l.trunkRef())`, ignoring `revParse` errors. When `mainSHA` is empty, `settleRebasedBase` skips `offTrunk` (`strings.TrimSpace(mainSHA) != ""`), and when the configured trunk branch (`l.trunkRef()`) differs from an existing local `refs/heads/main`, `settleRebasedBase` checks `mainSHA` while `VerifyAndSettleRebasedBase` checks `refs/heads/main`. Either path falls through to `VerifyAndSettleRebasedBase` and emits `rebased-base.json effective_base_sha <sha> is not an ancestor of refs/heads/main`, which `holdExaminationFailure` turns into `settle-failed`.

---

## 2. Settle a `ReasonStaleBase` refusal as a retryable abandonment (`D-RBS1`)

When `(*Loop).settleRebasedBase` returns an error whose `asLaneRefusal(err)` is non-nil with `Reason == ReasonStaleBase`, both settlement paths settle the ended run as a **retryable stale-base abandonment** rather than letting it reach `holdExaminationFailure` as `ReasonSettleFailed` or routing it through `takeLaneOutOfRotation`.

**Why abandonment rather than `takeLaneOutOfRotation`.** `takeLaneOutOfRotation` puts the item's lane into `laneConditions` without closing the ended run's pending examination (`(*Loop).markExamined`), which strands the finished run instead of staging a fresh attempt on the current trunk. Abandonment with `(*Loop).abandonFromBase` and `(*Loop).markExamined` is the existing contract `(*Loop).settleNodeFormat` already uses for `"reported objection on a stale base"` and `(*Loop).settle` already uses for `"duplicate landing offer"` and `"workflow node was cut short and remains unjudged"`.

**Exact sequence.** Add one unexported helper on `*Loop` (to be added in `tools/tillr-drain/drain/loop.go`; designer's suggested name: `(*Loop).settleStaleRebasedBaseRefusal`) and invoke it from both callers:

1. **Landing-offer path (`(*Loop).settle` in `tools/tillr-drain/drain/loop.go`):** immediately after `l.intakeLandingOffer` returns `err != nil`, if `refusal := asLaneRefusal(err); refusal != nil && refusal.Reason == ReasonStaleBase`, handle the refusal and return the resulting `laneOutcome` with `prepared` still `false`. When `outcome.err == nil && outcome.stop == ""`, `settle`'s deferred `l.markExamined(ctx, decision)` records `examinationDoneKind` and releases the lane lease unless `ensureRunReleased` returns an `isRunReleaseFailed` error (in which case `markExamined` still records `examinationDoneKind` and skips releasing the lane lease until the release failure is cleared). Because `validateLandingOffer` runs before `appendLandingCallEvent(tx, callOffered, ...)` on a new offer (and `intakeLandingOffer` already treats any run with `examinationDoneKind` as `landingOfferSettled` on replay), no extra `callClosed` event is needed.
2. **Workflow-node path (`(*Loop).settleNodeFormat` in `tools/tillr-drain/drain/workflow.go`):** immediately after `l.settleRebasedBase` returns `err != nil`, if `refusal := asLaneRefusal(err); refusal != nil && refusal.Reason == ReasonStaleBase`, run the same abandonment sequence. On a non-empty `stop` from `abandonFromBase`, return `true, retainedAfter(d.LaneID, stop)` without calling `markExamined`; otherwise call `l.markExamined(ctx, d)` explicitly and return `true, err` (matching the other abandonment returns in `settleNodeFormat`, after which `settle` sets `prepared = nodeErr == nil` so deferred `markExamined` does not run twice).
3. **Steps inside the refusal handler (first occurrence; see [Section 3](#3-structural-stop-on-repeated-stale-base-settlement-d-rbs2) for repeat):**
   - Check the store for an earlier `drain.rebased-base-stale-retried` event on `d.ItemID` matching `strings.TrimSpace(mainSHA)` ([Section 3](#3-structural-stop-on-repeated-stale-base-settlement-d-rbs2)).
   - When `d.Workflow != nil`, record `l.nodeOutcome(ctx, d, "unjudged")` so the workflow node is retryable on the next pass.
   - Preserve any committed work and reset the lane via `l.abandonFromBase(ctx, d.LaneID, rec.RunID, l.headOf(ctx, d.LaneID), l.settleBase(d.LaneID, mainSHA), refusal.Error())`. Keep `<durableDir>/rebased-base.json` in `rec.RunID`'s durable directory for diagnosis; the next fresh run uses a new `runID`, and `(*Loop).stageLane` (`tools/tillr-drain/drain/loop.go`) already removes any prior receipt when `!spec.Continue`.
   - If `abandonFromBase` returns a non-empty `stop` (such as `stopLaneRetained`), stop immediately without recording the retry event or calling `markExamined`, so lane retention takes precedence.
   - On a first occurrence, append one `drain.rebased-base-stale-retried` event on the item (`ObjectType: "item"`, `ObjectID: &d.ItemID`, payload fields `item_id`, `run_id`, `lane_id`, `main_sha`, `detail`), log with `l.reportf`, and close the examination (`markExamined`).

On the next pass, the planner dispatches a fresh run staged from the current trunk.

---

## 3. Structural stop on repeated stale-base settlement (`D-RBS2`)

Under [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop) and [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), the retry stop is structural with no numeric retry counter.

- Register a new event kind `drain.rebased-base-stale-retried` in the explicit `init` registration list in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go).
- Before retrying, check whether the store already holds a `drain.rebased-base-stale-retried` event for `object_type = 'item'` and `object_id = d.ItemID` whose `json_extract(payload, '$.main_sha')` equals `strings.TrimSpace(mainSHA)` (matching the latest recorded `run_id` for the hold detail).
- **On a repeat at the same `mainSHA`:** do not retry again and do not record `ReasonSettleFailed`. After `nodeOutcome` (when `d.Workflow != nil`) and `abandonFromBase` succeed (returning empty `stop`), record an item fault via `(*Loop).holdItemFault` with reason `ReasonStaleBase` (`holdrules.For(ReasonStaleBase)` names the designer seat and `tillr drain clear-fault`, satisfying [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)) and a detail naming the earlier retried `run_id`, the current `run_id`, `mainSHA`, and `refusal.Error()`. Then close the examination with `markExamined` so `(*Loop).holdUnsettledExamination` does not fire on top of the hold.
- **When `mainSHA` advances:** a later trunk commit has a new `main_sha`, so an unrelated earlier retry does not permanently block a future stale-base recovery after trunk moves.

---

## 4. Align trunk-tip resolution in `VerifyAndSettleRebasedBase` and `settleNodeFormat` (`D-RBS3`)

1. **`VerifyAndSettleRebasedBase` (`tools/tillr-drain/internal/trunkgreen/rebased_base.go`):** resolve `trunkTip` from `strings.TrimSpace(mainSHA)` first when it is non-empty:
   - If `mainSHA` is non-empty: verify `gitObjectExists(ctx, worktree, mainSHA+"^{commit}")`; if valid, set `trunkTip = mainSHA`, otherwise return an error (`fmt.Errorf("trunk commit %s does not exist to verify %s", mainSHA, RebasedBaseFile)`).
   - If `mainSHA` is empty: fall back to `"refs/heads/main"`, returning the existing `"refs/heads/main does not exist to verify rebased-base.json"` error when absent.
   - This keeps `settleRebasedBase` and `VerifyAndSettleRebasedBase` checking the exact same commit, eliminates the custom-trunk vs local-`refs/heads/main` divergence, and preserves every caller that passes an empty `mainSHA` on a `main` repository as well as every test in `tools/tillr-drain/internal/trunkgreen/rebased_base_test.go` (which passes concrete SHAs and checks error presence).
2. **`(*Loop).settleNodeFormat` (`tools/tillr-drain/drain/workflow.go`):** check the error returned by `l.revParse(ctx, l.cfg.Root, l.trunkRef())` instead of ignoring it (`mainSHA, err := l.revParse(...)`). When `err != nil`, return `true, err` so a missing or unreadable trunk reaches `holdExaminationFailure`'s missing-trunk guard instead of silently bypassing `settleRebasedBase`'s `offTrunk` precheck with an empty `mainSHA`.

---

## 5. Clear pre-existing `28d5e38f` `settle-failed` holds automatically (`D-RBS4`)

Extend `rebasedBaseStagedAncestorDetail` in [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) to also return `true` when `detail` contains both `trunkgreen.RebasedBaseFile + " for run "` and `" has a stale base: effective_base_sha "`.

Keep all existing branches in `rebasedBaseStagedAncestorDetail` and `rebasedBaseOffTrunkDetail` unchanged so pre-existing legacy `effective_base_sha … is not an ancestor of refs/heads/main`, 40-char lowercase hex SHA, `effective_base_sha` / `effective_node_base_sha` `HEAD` or invalid-commit, and `staged_base_sha` holds continue to clear and `TestRebasedBaseOffTrunkDetailMatchesTrunkTipOnly` stays green.

With this addition, `(*Loop).releaseRebasedBaseSettleFaults` (`tools/tillr-drain/drain/heavy_loop.go`) automatically clears any `settle-failed` fault already written by `28d5e38f`'s `ReasonStaleBase` refusal before the item re-settles under [`D-RBS1`](#D-RBS1).

---

## 6. Build scope and verification

- **Files to change:**
  - `tools/tillr-drain/drain/loop.go` — route `ReasonStaleBase` `*LaneRefusalError` from `intakeLandingOffer` and add the stale-base abandonment helper.
  - `tools/tillr-drain/drain/workflow.go` — propagate `revParse` error before `settleRebasedBase` and route `ReasonStaleBase` `*LaneRefusalError` from `settleRebasedBase`.
  - `tools/tillr-drain/drain/events.go` — register `drain.rebased-base-stale-retried`.
  - `tools/tillr-drain/drain/workflow_exit_record.go` — match the `28d5e38f` stale-base detail in `rebasedBaseStagedAncestorDetail`.
  - `tools/tillr-drain/internal/trunkgreen/rebased_base.go` — prefer valid non-empty `mainSHA` in `VerifyAndSettleRebasedBase`.
  - Tests in `tools/tillr-drain/drain/tillr290_rebased_base_test.go`, `tools/tillr-drain/drain/self_heal_orphan_rebased_test.go`, and `tools/tillr-drain/internal/trunkgreen/rebased_base_test.go`.
- **Regression tests (written first and seen failing):**
  1. **Landing-offer path (`D-RBS1`):** an ended run with `landing-offer.json` and an off-trunk `rebased-base.json` (`effective_base_sha` ancestor of `HEAD`, not ancestor of `mainSHA`), plus a `staged_base_sha` / `rebased_from_head` mismatch case, settled through `examineClaimed` / `settle`. Assert zero `ReasonSettleFailed` faults, one `drain.rebased-base-stale-retried` event with `main_sha`, `examinationDoneKind` recorded, lane released (with no failing `release-run` hook), and receipt left scoped to the ended run.
  2. **Workflow-node path (`D-RBS1`):** an ended workflow node without a landing offer hitting `ReasonStaleBase` in `settleNodeFormat` through `examineClaimed` / `settle`. Assert `node_runs.outcome = 'unjudged'`, zero `ReasonSettleFailed` faults, one `drain.rebased-base-stale-retried` event, and `examinationDoneKind` recorded.
  3. **Structural repeat stop (`D-RBS2`):** a second run of the same item hits `ReasonStaleBase` from `settleRebasedBase` at the same `mainSHA`. Assert zero `ReasonSettleFailed` faults, one `ReasonStaleBase` item fault naming both runs and `mainSHA`, and `examinationDoneKind` recorded. In a variant where `mainSHA` advances to a new trunk commit, assert one retry succeeds at the new `mainSHA`.
  4. **Trunk-tip alignment (`D-RBS3`):** `VerifyAndSettleRebasedBase` with an existing divergent `refs/heads/main` and a non-empty `mainSHA` containing `effective_base_sha` succeeds instead of failing with `is not an ancestor of refs/heads/main`; with empty `mainSHA`, it still verifies against `refs/heads/main`. Also verify `settleNodeFormat` surfaces a `revParse` error instead of passing empty `mainSHA`.
  5. **Automatic fault clearing (`D-RBS4`):** a pre-existing `ReasonSettleFailed` fault carrying `28d5e38f`'s `rebased-base.json for run <run> has a stale base: effective_base_sha <sha> is off trunk or staged_base_sha <sha> is not an ancestor of rebased_from_head <sha>` detail is cleared by `releaseRebasedBaseSettleFaults`, while unrelated `settle-failed` faults stay held and `TestRebasedBaseOffTrunkDetailMatchesTrunkTipOnly` stays green.

---

## 7. Decision Ledger

All rows are **designer's decisions**, written on 2026-12-22 from an operator-filed request. The owner may overturn any of them.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-RBS1"></a>`D-RBS1` | **Designer's decision (the owner may overturn this):** Route `ReasonStaleBase` `*LaneRefusalError` from `(*Loop).settleRebasedBase` in both `(*Loop).settle` (after `intakeLandingOffer`) and `(*Loop).settleNodeFormat` through retryable stale-base abandonment (`nodeOutcome(..., "unjudged")` for workflows, `abandonFromBase`, `drain.rebased-base-stale-retried`, and `markExamined`), keeping `<durableDir>/rebased-base.json` scoped to the ended run. | Letting the error reach `holdExaminationFailure` (writes a stuck `settle-failed` fault). Routing through `completion.laneRefusal` / `takeLaneOutOfRotation` (leaves the finished run's examination open and holds the item's lane instead of retrying on current trunk). Deleting `rebased-base.json` and continuing settlement (reverts `28d5e38f`'s guarantee that off-trunk work is retried from current trunk rather than settled with an invalid base). | Designer, from operator request, 2026-12-22 | [Landing principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and the existing stale-base / unjudged abandonment pattern in `workflow.go` and `loop.go`. |
| <a id="D-RBS2"></a>`D-RBS2` | **Designer's decision (the owner may overturn this):** Register `drain.rebased-base-stale-retried` in `tools/tillr-drain/drain/events.go`. Allow one automatic stale-base settlement retry per `(item_id, main_sha)`; on a repeat at the same `main_sha`, abandon the lane, hold the item with `ReasonStaleBase` (naming both runs, `mainSHA`, and the refusal detail), and close the examination with `markExamined`. | Retrying without a stop (violates Landing principle 6). A numeric retry count (violates [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6)). Holding as `ReasonSettleFailed` on repeat (hides the stale-base cause and loses the `ReasonStaleBase` mover). | Designer, from operator request, 2026-12-22 | [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6). |
| <a id="D-RBS3"></a>`D-RBS3` | **Designer's decision (the owner may overturn this):** In `trunkgreen.VerifyAndSettleRebasedBase`, prefer non-empty `mainSHA` (verified as a commit) over hardcoded `"refs/heads/main"`, falling back to `"refs/heads/main"` only when `mainSHA` is empty. In `(*Loop).settleNodeFormat`, return the `revParse` error instead of passing empty `mainSHA` to `settleRebasedBase`. | Preferring `"refs/heads/main"` whenever that branch exists (breaks configured non-`main` trunks and lets `settleRebasedBase` and `VerifyAndSettleRebasedBase` disagree). Ignoring `revParse` errors in `settleNodeFormat` (silently skips `offTrunk` and re-exposes the raw `refs/heads/main` `settle-failed` error). | Designer, from operator request, 2026-12-22 | Eliminates the remaining static path to raw `rebased-base.json effective_base_sha … is not an ancestor of refs/heads/main` faults while keeping empty-`mainSHA` callers compatible. |
| <a id="D-RBS4"></a>`D-RBS4` | **Designer's decision (the owner may overturn this):** Extend `rebasedBaseStagedAncestorDetail` in `tools/tillr-drain/drain/workflow_exit_record.go` to match `28d5e38f`'s `rebased-base.json for run <run> has a stale base: effective_base_sha ...` detail so `(*Loop).releaseRebasedBaseSettleFaults` clears pre-existing holds automatically without disturbing existing detail matchers. | Requiring manual `tillr drain clear-fault` for holds created under `28d5e38f`. Matching all `ReasonStaleBase` faults indiscriminately (would clear intentional repeat holds from [`D-RBS2`](#D-RBS2) or unrelated staging stale-base holds). | Designer, from operator request, 2026-12-22 | Clears pre-existing `settle-failed` faults from `28d5e38f` automatically while preserving [`D-RBS2`](#D-RBS2)'s `ReasonStaleBase` repeat hold. |
