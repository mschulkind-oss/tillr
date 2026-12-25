---
title: "Surviving retry authorization on a blocked item: dispatch retry-owned blocks and explain held retries in why"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - retry
  - why
  - obstacles
  - design
summary: "An item with a surviving retry authorization in retries can remain stuck in state=blocked, bucket=held, reason=blocked while tillr-drain retry refuses with 'already authorized for retry' and tillr-drain why shows only the old obstacle. D-SRB1 treats historical closed conflicts as non-blocking in AuthorizeRetry and includes access obstacle holds alongside owner ones while preserving the retried-run worker whale-conflict exemption. D-SRB2 defines a shared RetryOwnsPersistedBlock predicate aligned with (*planner).retryFor so Plan and applyPlanRecorded recover already-persisted surviving retries on retry-owned blocks atomically without triggering FaultBlockedRunning. D-SRB3 exports surviving retry authorizations on planDetails and surfaces them in tillr-drain why (WhyRow in internal/whyview) on every held item. D-SRB4 specifies the regression tests and pack mirror sync."
next: "Build D-SRB1 through D-SRB4 in tools/tillr-drain and sync mirrored sources under yolo-packs/tillr/files/local/share/tillr/."
depends-on:
  - landing-principles.md
  - conflict-design-retry-and-answer-staging.md
  - ../reference/operating-rulings.md
  - ../reference/tillr-judge-and-lifecycle.md
vantage:
  status-chip: true
---

# Surviving retry authorization on a blocked item: dispatch retry-owned blocks and explain held retries in why

**Status:** 2026-12-22. Decided. None of [`D-SRB1`](#D-SRB1) through [`D-SRB4`](#D-SRB4) is built yet (tree claims checked on `75be4201` on 2026-12-22). [`D-SRB1`](#D-SRB1) through [`D-SRB4`](#D-SRB4) are the designer's decisions, from an operator-filed request, and the owner may overturn any of them.

> **In short.** When `tillr-drain retry` refuses a repeat call for an already-authorized run, its message promises: *"the loop moves: its next pass dispatches the retry, or holds it naming why (tillr drain why)"*. On `75be4201`, three surviving-retry seams break that contract on blocked items: historical `closed` conflicts with `DesignRunID` or `TriageVersion` set prevent `AuthorizeRetry` from releasing a later retry-owned `blocked` wait even as `recordBuildRetry` inserts the `retries` row; already-persisted surviving retries on retry-owned obstacle blocks are refused by `recordBuildRetry` and held forever by `Plan` because `Plan` only exempts ready items from obstacle holds while `statepartition.Reconcile` forbids running an ordinary attempt on a persisted `blocked` item; and `tillr-drain why` does not surface surviving retry authorizations when `d.Action == ActionHold`, leaving held retries showing only the old obstacle or bare `blocked`. [`D-SRB1`](#D-SRB1) through [`D-SRB4`](#D-SRB4) close all three seams under existing standing rulings with zero open questions, while keeping non-retry `ObstacleAccess` classification out of scope.

**Why it matters.** A surviving retry that neither dispatches nor explains why it is held violates [Landing principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) and [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and contradicts the refusal text emitted by `recordBuildRetry`.

**Needs your ruling:** None. Under the open-question gate in [operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing rulings and the lifecycle retry contract decide every branch. All `D-SRB*` rows in the [Decision Ledger](#decision-ledger) are the designer's decisions, and the owner may overturn any of them.

**Reads with:** [Landing principles](./landing-principles.md), [operating rulings Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), [retry lifecycle and lane-wait reporting](../reference/tillr-judge-and-lifecycle.md#416-an-operator-retry-that-waits-for-a-lane-says-so-d-jl29), and [conflict-design retry](./conflict-design-retry-and-answer-staging.md#D-CDHR1).

---

## 1. Diagnosis

Checked on `75be4201` (2026-12-22) by reading the named functions and checking git ancestry.

1. **Rollout commits already in `HEAD` do not address this seam.** Both `1ae4cf72` (*fix(tillr-drain): preserve graph seat sessions*) and `38339cd2` (*chore(pack): sync build escalation fix*) are ancestors of `75be4201`. `1ae4cf72` adds post-plan graph-node session binding (`bindNodeSession`, `applyNodeSessionBindings`) without changing `AuthorizeRetry`, blocked-item dispatch eligibility, `namedWaitHold`, or `why`. `38339cd2` syncs packaged `repeatedUnfixedDecision` / `NextSeatBackend` under `yolo-packs/tillr/`. Later commits `04841e82` (*tillr-drain: release retry-owned item blocks*) and `36f8dac9` (*fix(tillr-drain): release only the retried run's worker conflict-whale hold*) added `retryOwnsBlockedWait`, `retryRouteOut.ClearFault` release, and exact-run worker `whale` release in `AuthorizeRetry`, and `e5823cbe` routed access obstacles matching declared probes into `holdObstacleOnCondition`, leaving the surviving-retry seams below open.
2. **Historical `closed` conflicts mask retry-owned block release in `AuthorizeRetry`.** In `AuthorizeRetry` ([`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go)), `item.ReadConflicts(tx.Reader())` returns the item's latest conflict row regardless of status, including historical `closed` conflicts whose design answer was already consumed by a subsequent build. When `state == lc.Blocked`, the `else if c, ok := conflicts[req.ItemID]; ok` arm captures every item that has ever had a conflict. Its release guard requires `c.DesignRunID == "" && c.TriageVersion == ""`. Because an earlier design-answered conflict carries `DesignRunID != ""`, the guard evaluates to false and skips the no-conflict release arm (`else if retryRouteOut.ClearFault || triage.Reason != reasonVerifyTriage || ownerHeld`). `recordBuildRetry` still commits the `INSERT INTO retries` row while leaving `items.state = 'blocked'` and `items.waiting_on` intact. By contrast, an `answered` conflict is still awaiting its build dispatch, so `(*planner).retryFor` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) intentionally returns `nil` unconditionally when `c.Status == "answered"`. In addition, `runHeldOnOwner` checks only `kind == "owner"`, not `kind == "access"`, even though `(*Loop).recordObstacleHold` ([`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go)) writes `StateBlocked` for both `ObstacleOwner` and ordinary `ObstacleAccess` (when no declared probe matches).
3. **Why a blocked obstacle hold appears as `state=blocked, bucket=held, reason=blocked` in `why`.** Commit `7ccc5a51` (*fix: retire owner conflict holds*) updated `(*Loop).recordObstacleHold` so ordinary `ObstacleAccess` writes `item.WaitingOn{Waiter: "whale", Reason: hold.Reason}` and `ObstacleOwner` writes `Waiter: "design"`. In `obstacles.NewHold` ([`tools/tillr-drain/obstacles/read.go`](../../tools/tillr-drain/obstacles/read.go)), `case "access"` sets `h.Mover = "drain"`. Because `namedWaitHold` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) requires `hold.Mover == wait.Waiter && hold.Reason == wait.Reason`, an ordinary `ObstacleAccess` hold falls back to `d.Reason = drainmodel.ReasonBlocked` (`reason=blocked`), `statepartition.PartitionOf` ([`tools/tillr/statepartition/partition.go`](../../tools/tillr/statepartition/partition.go)) places the blocked item in `BucketHeld` (`bucket=held`), and `Why` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)) prints `waiting.Reason` (the old obstacle text). Changing how `namedWaitHold` classifies `ObstacleAccess` holds when no retry is present is an independent behavior outside the scope of this request and is left untouched here.
4. **Already-persisted surviving retries on blocked items never recover, and naive in-memory override would trigger `FaultBlockedRunning`.** Once a `retries` row exists for `req.RunID` on a `blocked` item, any repeat `tillr-drain retry` hits `recordBuildRetry`'s duplicate-row refusal (`"already authorized for retry: the authorization ... survives in the store"`). Meanwhile, `planWithDetailsWith` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) puts any independent `waiting_on` into `p.waits` without checking `retries`, evaluates the early `if waiting` branch (`namedWaitDecision`) before retry dispatch, restricts the obstacle-hold retry exemption to `item.State == lc.Ready`, and holds `p.isBlocked(item, edges)` before checking retries in `(*planner).decide`. Simply overriding `items[i].State = lc.Ready` only inside `Plan` (as `supersededPostGate` does) would leave `items.state = 'blocked'` in SQLite when `(*Loop).applyPlanRecorded` ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)) calls `run.ClaimLease` and `startNode`, which `statepartition.Reconcile` ([`tools/tillr/statepartition/reconcile.go`](../../tools/tillr/statepartition/reconcile.go)) flags as `FaultBlockedRunning` (`BucketInvalid`).
5. **`tillr-drain why` omits surviving retries on held items.** `Why` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)) consults retry state only for `d.Action == ActionRetry`, `ReasonNoLane` / `ReasonAgentLimit` with `details.RetryLaneWait[it.ItemID]`, and retry-refusal reasons (`retry-judged`, `retry-unjudged`). When a surviving retry is held by `ReasonBlocked` (independent `item:` wait, split parent wait, dependency edge, manual wait, or blast-radius quarantine), an obstacle hold, an active conflict, `question-open`, or any other `ActionHold`, `Why` shows only the underlying wait or obstacle and never mentions the surviving retry authorization.

---

## 2. Release retry-owned blocks past historical conflicts (`D-SRB1`)

**Designer's decision, from an operator-filed request; the owner may overturn it.**

In `AuthorizeRetry` ([`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go)), refine the `state == lc.Blocked` release branch:

1. **Historical `closed` conflicts are not active blockers.** Treat `conflicts[req.ItemID]` as an active conflict only when `c.Status != "closed"`. When no conflict row exists, or when the latest conflict row has `c.Status == "closed"`, bypass the active-conflict arm and evaluate the no-active-conflict release check (`retryRouteOut.ClearFault || triage.Reason != reasonVerifyTriage || obstacleBlockedRun`). Leave `c.Status == "answered"` on its existing path: an `answered` conflict represents a pending design answer whose build has not yet run, and `(*planner).retryFor` intentionally returns `nil` for `answered` conflicts so that pending answer takes precedence over any retry (while `answeredDesignRunCircuitRetry` continues to govern circuit-breaker retries of answered design runs). Preserve the `36f8dac9` exact-run worker `whale` release (`c.Status == "whale" && c.RunID == req.RunID`) on the active-conflict arm.
2. **Cover both obstacle kinds that set `StateBlocked`.** Extend `runHeldOnOwner` (or generalize it to `runHeldOnBlockedObstacle`) so it returns true when the latest `obstacles.HeldKind` event for `req.ItemID` names `req.RunID` with `kind == "owner"` or `kind == "access"`, matching the exact two obstacle kinds for which `(*Loop).recordObstacleHold` calls `item.SetState(..., StateBlocked, ...)`.
3. **Preserve all independent-wait and active-conflict vetoes.** Keep every existing refusal to requeue intact:
   - `waiting != nil && strings.HasPrefix(waiting.Waiter, "item:")` (`retryOwnsBlockedWait = false`);
   - `waiting != nil && waiting.Reason == drainmodel.ReasonIcebox` (`retryOwnsBlockedWait = false`);
   - active conflict with `c.Status == "question"` (`retryOwnsBlockedWait = false`);
   - `splitHeld == true` (split parent waiting on `item.SplitWaitSource`);
   - active non-stale conflict (`c.Status` in `{"raised", "awaiting"}`, or `c.Status` in `{"owner", "whale"}` with `c.DesignRunID != ""` or `c.TriageVersion != ""`).
4. **Keep one retry row per run.** Do not weaken `recordBuildRetry`'s existing duplicate-row refusal (`"already authorized for retry"`). Items whose `retries` row was already recorded while `items.state == 'blocked'` recover automatically on the next pass via [`D-SRB2`](#D-SRB2).

**Rejected by the designer:** making a duplicate `tillr-drain retry` silently mutate item state on a repeat call (leaves unattended loops stuck until a second manual CLI call, contradicting the refusal text's promise that *"the loop moves: its next pass dispatches the retry, or holds it naming why"*); treating `c.Status == "answered"` as historical in `AuthorizeRetry` (contradicts `(*planner).retryFor`, which returns `nil` for `answered` conflicts so the pending design answer dispatches first).

---

## 3. Next-pass recovery of an already-stored surviving retry (`D-SRB2`)

**Designer's decision, from an operator-filed request; the owner may overturn it.**

Define one pure helper `RetryOwnsPersistedBlock` (in `tools/tillr-drain/internal/planner` so both `planWithDetailsWith` and `(*Loop).applyPlanRecorded` call the exact same predicate) that reports whether a `state == lc.Blocked` item's persisted block is owned by an already-recorded surviving retry:

- **All four conditions must hold:**
  1. The item has a valid surviving retry for its latest terminal run (`retry != nil && retry.Refusal == ""` under `(*planner).retryFor`, which already returns `nil` when `c.Status == "answered"` or when a `closed` conflict's raising run already consumed that retry).
  2. The item has no active or pending-answer conflict: latest conflict is absent or has `Status == "closed"` (never `"raised"`, `"awaiting"`, `"question"`, `"owner"`, `"whale"`, or `"answered"`).
  3. `waiting` is absent, OR `waiting` is not an independent non-retry wait (`!strings.HasPrefix(waiting.Waiter, "item:")`, `waiting.Source != item.SplitWaitSource`, `waiting.Reason != drainmodel.ReasonIcebox`).
  4. Either an active obstacle hold exists for the item with `obsHold.RunID == retry.SupersedesRunID` and `obsHold.Kind` in `{"owner", "access"}` (the exact obstacle kinds that write `StateBlocked`), OR `waiting == nil` (bare blocked state with no named waiter and no active conflict).

  An explicit manual block with `waiting != nil` and no matching `owner`/`access` obstacle hold on `retry.SupersedesRunID` returns `false`, so operator-authored blocks are never silently bypassed.

- **Pure planning behavior (`tools/tillr-drain/internal/planner/plan.go`):**
  1. In `planWithDetailsWith`, when `row.State == lc.Blocked` and `RetryOwnsPersistedBlock` holds, do **not** insert `row.ItemID` into `waits` and treat `items[i].State = lc.Ready` for the in-memory planning snapshot (just as `supersededPostGate` does, while still passing the unmodified `blockedWaits` map to `tick.ObserveQueue` so `applyPlanRecorded`'s `plannedWaits` race guard continues to detect any newly arriving wait).
  2. Because `items[i].State` is now `lc.Ready` in the planning snapshot and `retries[item.ItemID].SupersedesRunID == obsHold.RunID && p.Latest[item.ItemID] == obsHold.RunID`, the obstacle-hold branch in `planWithDetailsWith` exempts the retried obstacle hold cleanly and `(*planner).decide` plans `ActionRetry` (or surfaces any remaining real hold such as `no-lane`, `agent-limit`, dependency `blocked`, `backend-closed`, or cutoff).
- **Atomic SQLite transition on claim (`tools/tillr-drain/drain/pass.go`):**
  1. Inside `(*Loop).applyPlanRecorded`'s write transaction, in the `case ActionDispatch, ActionRetry:` branch, after the `version` and `plannedWaits` checks pass and **before** `run.ClaimLease` and `startNode`: if `d.Action == ActionRetry`, `hasTargetRow`, and `targetRow.State == lifecycleFor(*p.definition, targetRow.Kind).Blocked`, verify `RetryOwnsPersistedBlock` against the transaction reader; if false, decline with `declineStateChanged` to force a replan; if true, call `item.SetState(ctx, tx, d.ItemID, lc.Ready, claimAt)`.
  2. Calling `item.SetState(..., lc.Ready, claimAt)` in the same transaction clears `items.waiting_on`, transitions `items.state` to `in-queue`, emits the `item.update` event that clears the `owner`/`access` hold in `obstacles.foldObstacleEvents`, and guarantees `statepartition.Reconcile` never observes `(items.state='blocked', active ordinary run)` (`FaultBlockedRunning`) or `FaultBlockedLeased`.

**Rejected by the designer:** dispatching `ActionRetry` while leaving `items.state == 'blocked'` in SQLite (causes `FaultBlockedRunning` / `FaultBlockedLeased` / `BucketInvalid` in `statepartition.Reconcile`); or bypassing every `blocked` wait on any surviving retry (would violate independent `item:<dep>`, split-parent, icebox, published-question, active-conflict, and manual operator blocks).

---

## 4. Surface held surviving retries in `tillr-drain why` (`D-SRB3`)

**Designer's decision, from an operator-filed request; the owner may overturn it.**

Whenever an item has a valid surviving retry authorization for its latest terminal run (the same truth source as `(*planner).retryFor`: `retry != nil && retry.Refusal == ""`) and `Why` reports a hold (`d.Action == ActionHold`, including after blast-radius quarantine rewrites `ActionRetry` to `ActionHold` / `ReasonBlocked`), `tillr-drain why` must disclose the surviving retry alongside what holds it:

1. **Carry surviving retries on `planDetails` (`tools/tillr-drain/internal/planner/plan.go`):**
   - Add `SurvivingRetry` (`RetryID string`, `SupersedesRunID string`) and `SurvivingRetries map[string]SurvivingRetry` on `planDetails`, populated from `(*planner).retryFor(item.ItemID)` (when `retry != nil && retry.Refusal == ""`) in the final planning pass. This keeps `Plan` pure and avoids duplicating `retryFor`'s conflict/latest-run/judge-writer rules in `why.go`.
2. **Expose structured and human-readable output in `Why` (`tools/tillr-drain/internal/whyview/why.go` and `tools/tillr-drain/drain/why.go`):**
   - Add `SurvivingRetry *WhySurvivingRetry` (`json:"surviving_retry,omitempty"`, fields `retry_id` and `supersedes_run_id`) to `whyview.WhyRow` ([`tools/tillr-drain/internal/whyview/why.go`](../../tools/tillr-drain/internal/whyview/why.go)) and re-export the type alias in `drain` if needed. Populate it in `why` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)) whenever `d.Action == ActionHold` and `details.SurvivingRetries[it.ItemID]` is present (including when blast-radius quarantine converts a planned `ActionRetry` into `ActionHold` / `ReasonBlocked`).
   - Preserve `row.Reason` as the underlying hold reason code (matching [`D-JL29`](../reference/tillr-judge-and-lifecycle.md#416-an-operator-retry-that-waits-for-a-lane-says-so-d-jl29) JSON reason stability).
   - When `row.SurvivingRetry != nil` and the row is not already explaining a retry wait (`details.RetryLaneWait[it.ItemID]` on `no-lane`/`agent-limit`, or a retry-refusal reason `retry-judged`/`retry-unjudged`):
     - If `row.Why` is bare `ReasonBlocked` (no `waiting_on`, no unsatisfied dependency edges, no quarantine reason), set `row.Why` to explain the bare state (`blocked: item state is blocked`) before appending the surviving-retry note.
     - Append `; surviving retry <retry_id> for <supersedes_run_id> held` to `row.Why` (and include the same surviving-retry note in `row.TableReason()` when `row.TableReason()` would otherwise be bare `blocked` or only the old obstacle text).
     - Apply the surviving-retry annotation **after** the `waiting_on` / obstacle / blast-radius quarantine formatting in `why` so none of those branches overwrite it.

**Out of scope:** Changing `namedWaitHold` to classify ordinary `ObstacleAccess` holds without a retry as `obstacle-access` instead of `blocked` is an independent behavior not requested by this item and is left unchanged.

---

## 5. Verification and pack sync (`D-SRB4`)

**Designer's decision, from an operator-filed request; the owner may overturn it.**

Write failing regression tests first in `tools/tillr-drain/drain` and `tools/tillr-drain/internal/planner`, then implement `D-SRB1`–`D-SRB3`:

1. **Historical `closed` conflict + retry-owned block in `AuthorizeRetry`:** an item with an earlier `closed` conflict having `DesignRunID != ""` (from an earlier run, not the run being retried) that later hits `ObstacleOwner` or ordinary `ObstacleAccess` (`StateBlocked`) moves back to `in-queue` on `AuthorizeRetry`, clears `waiting_on`, and plans `ActionRetry` on the next pass.
2. **Independent wait preserved + surfaced by `Why`:** a `blocked` item with an independent `item:<dep>` wait (or a published `question` conflict, or a manual `waiting_on` with no matching obstacle hold) keeps `items.state = 'blocked'` after `AuthorizeRetry`, and `Why` reports `row.SurvivingRetry` plus both the hold reason and the surviving retry note in `row.Why`.
3. **Already-persisted surviving retry recovery on next pass:** seed a store matching the reported stuck tuple (`items.state = 'blocked'`, `waiting_on` + `obstacles.HeldKind` for ordinary `ObstacleAccess` — reproducing `state=blocked, bucket=held, reason=blocked` prior to the fix — and a sibling `ObstacleOwner` fixture on `run-...-a16-n1`, with a surviving `retries` row already present so repeat `AuthorizeRetry` refuses with `"already authorized for retry"`):
   - `Plan` plans `ActionRetry` (not `ActionHold` / `ReasonBlocked`);
   - running the loop pass (`applyPlanRecorded`) atomically transitions `items.state` to `in-queue`, clears `waiting_on`, claims the lease, and `statepartition.Reconcile` reports zero `FaultBlockedRunning` or `FaultBlockedLeased` faults;
   - if a newly arriving independent wait races before `applyPlanRecorded`, `plannedWaits` declines and forces a replan without dispatching.
4. **Blast-radius quarantine holding a surviving retry:** when quarantine converts `ActionRetry` to `ActionHold` / `ReasonBlocked`, `Why` populates `row.SurvivingRetry` and names both the quarantine root and the held surviving retry.
5. **Pack mirror parity:** mirror all changed Go files under `yolo-packs/tillr/files/local/share/tillr/` so `pack-sync-test` passes.

---

## Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-SRB1"></a>`D-SRB1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** In `AuthorizeRetry` (`tools/tillr-drain/drain/retries.go`), treat `closed` conflicts as historical (not active blockers) so they do not prevent `releaseBlocked = true`, while keeping `answered` conflicts on their existing path (matching `(*planner).retryFor`, which returns `nil` for `answered` conflicts so the pending design answer takes precedence) and preserving the `36f8dac9` exact-run worker `whale` exemption. Recognize both `owner` and `access` obstacle holds naming `req.RunID` alongside `retryRouteOut.ClearFault` and `triage.Reason != reasonVerifyTriage`. Preserve all independent-wait (`item:`, `icebox`, `splitHeld`, `question`) and active-conflict vetoes, and keep `recordBuildRetry`'s duplicate-retry refusal unchanged. **Rejected:** mutating item state inside the duplicate-retry refusal path (leaves unattended loops stuck until a second manual CLI call); treating `answered` conflicts as historical (contradicts `(*planner).retryFor`). | 2026-12-22, designer | A historical `closed` conflict from an earlier attempt must not strand a later retry-owned block in `state=blocked` while committing a surviving `retries` row. |
| <a id="D-SRB2"></a>`D-SRB2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Share a pure predicate `RetryOwnsPersistedBlock` between `planWithDetailsWith` (`tools/tillr-drain/internal/planner/plan.go`) and `(*Loop).applyPlanRecorded` (`tools/tillr-drain/drain/pass.go`). When a `blocked` item has a valid surviving retry (`(*planner).retryFor` non-nil with empty `Refusal`), latest conflict absent or `Status == "closed"`, no independent wait (`item:`, `split`, `icebox`), and either a matching `owner`/`access` obstacle hold on `retry.SupersedesRunID` or no `waiting_on`, `Plan` treats the item as `lc.Ready` in its planning snapshot (preserving `blockedWaits` for `ObserveQueue`) and `applyPlanRecorded` atomically calls `item.SetState(..., lc.Ready, claimAt)` inside the claim write transaction before `run.ClaimLease`. **Rejected:** in-memory-only `Plan` override without persisted `SetState` (triggers `FaultBlockedRunning` / `FaultBlockedLeased` in `statepartition.Reconcile`); bypassing manual or independent blocks without a matching obstacle hold. | 2026-12-22, designer | Recovers already-stuck live stores on the next loop pass while upholding `statepartition.Reconcile` invariants, `(*planner).retryFor` conflict precedence, and Landing principle 13. |
| <a id="D-SRB3"></a>`D-SRB3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Export `SurvivingRetries` (`RetryID`, `SupersedesRunID`) on `planDetails` from `(*planner).retryFor` and expose `SurvivingRetry *WhySurvivingRetry` (`json:"surviving_retry,omitempty"`) on `whyview.WhyRow` (`tools/tillr-drain/internal/whyview/why.go`), populated by `why` (`tools/tillr-drain/drain/why.go`). Whenever `d.Action == ActionHold` (including blast-radius quarantine) and a surviving retry exists outside existing retry lane-wait / refusal branches, preserve `row.Reason` and append `; surviving retry <retry_id> for <supersedes_run_id> held` to `row.Why` (and table reason when otherwise bare `blocked` or only the old obstacle). Leave non-retry `ObstacleAccess` classification in `namedWaitHold` out of scope. | 2026-12-22, designer | Fulfils Landing principle 7 and `recordBuildRetry`'s refusal contract (*"or holds it naming why (tillr drain why)"*) while keeping JSON `reason` stable per `D-JL29` and avoiding unrelated non-retry scope. |
| <a id="D-SRB4"></a>`D-SRB4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Add unit and loop regression tests covering historical `closed`-conflict retry release, preserved independent waits with `why` surviving-retry output, next-pass recovery of an already-persisted surviving retry with zero `FaultBlockedRunning` or `FaultBlockedLeased` faults, and blast-radius quarantine `why` output; sync mirrored files under `yolo-packs/tillr/files/local/share/tillr/`. | 2026-12-22, designer | Prevents regression across both source and packaged copies (`pack-sync-test`). |
