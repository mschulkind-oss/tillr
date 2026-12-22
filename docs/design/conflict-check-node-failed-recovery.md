---
title: "Conflict-answer check holds, contradiction-verdict footer handling, and fifth-attempt discounting"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - conflict-answer
  - review
  - watch
  - design
summary: "Settles the TILLR-419 design questions and isolates the two live bugs that still produce node-failed: check holds on conflict-answer@v1 rounds. Distinct contradiction cycles already auto-continue up to ContradictionCycleCeiling (4) and drain-item-fifth-attempt already discounts distinct conflict findings; fast-gate-run-slow is already exempted from consumer-repo D-OD8 escalation (529224a0). D-CCNR1 stops commandNodeHold from masking active whale holds or legacy owner-conflict routing behind node-failed: check when a build workflow is selected; D-CCNR2 consumes a valid contradiction verdict JSON even when check exits RESULT: failed; D-CCNR3 retains ContradictionCycleCeiling = 4 and distinct-finding fifth-attempt discounting with regression coverage; D-CCNR4 records the no-op tree evidence for fast-gate-run-slow."
next: "Build D-CCNR1 (commandNodeHold conflict-escalation precedence), D-CCNR2 (check RESULT: failed with valid contradiction verdict JSON and brief wording), and D-CCNR3 (multi-round distinct-contradiction fifth-attempt regression test)."
depends-on:
  - ../reference/tillr-conflict-answer-check.md
  - ../reference/operating-rulings.md
  - ./conflict-answer-check-no-verdict.md
  - ./landing-principles.md
vantage:
  status-chip: true
---

# Conflict-answer check holds, contradiction-verdict footer handling, and fifth-attempt discounting

**Status:** 2026-12-22. Decided; build work for [`D-CCNR1`](#D-CCNR1) through [`D-CCNR3`](#D-CCNR3) has not started (tree facts verified against `42d4a1d0`). Every `D-CCNR` decision in the [Decision Ledger](#decision-ledger) is a **designer's decision (from an operator request; the owner may overturn this)**, not an owner ruling.

> **In short.** On `42d4a1d0`, three parts of the TILLR-419 request are already built: `(*Loop).settleConflictAnswerContradiction` already auto-continues distinct contradiction rounds up to `ContradictionCycleCeiling` (`4`), `drain-item-fifth-attempt` already discounts distinct conflict findings (and valid contradiction settlements never emit `drain.refusal`), and `fast-gate-run-slow` is already exempted from consumer-repo `D-OD8` escalation (`529224a0`). Two real bugs still leave `conflict-answer@v1` items held at `node-failed: check`: (1) `commandNodeHold` only exempts `conflictRaisedForDesign` (`status == "raised"` and `waiting_on == "design"`), so once `routeDesignCycleCeiling` or `routeDesignRepeat` routes `item.conflict` to `whale` (naming `answerRunID` in `DesignRunID`) and records `check` as `failed`, `Plan` applies `pre.commandNodeHolds[item.ItemID]` before `p.decide` on any item with a selected workflow (`w != nil`), masking `ReasonConflictWhale` behind `node-failed: check` while `AuthorizeDesignRetry` still demands `--run <answerRunID>`; and (2) `(*Loop).settleNodeFormat` handles `footer == "failed"` before `isConflictAnswerNode(d, "check")`, ignoring a valid contradiction `verdict` JSON if `check` ended with `RESULT: failed`. [`D-CCNR1`](#D-CCNR1) and [`D-CCNR2`](#D-CCNR2) fix both gaps; [`D-CCNR3`](#D-CCNR3) retains the four-cycle ceiling and distinct-finding fifth-attempt discounting with regression tests; [`D-CCNR4`](#D-CCNR4) confirms no code change is needed for `fast-gate-run-slow`.

**Why it matters.** When `node-failed: check` masks `ReasonConflictWhale`, the operator sees a generic failed-node hold instead of the circuit-breaker summary (cycle count, spend, last contradictions, and the exact `tillr drain retry --item <id> --run <answerRunID>` command), tries retrying the failing `check` run, and gets refused. And when a `check` run writes a valid contradiction `verdict` JSON but finishes with `RESULT: failed`, the drain stops auto-continuing distinct findings and stalls on `node-failed: check` instead of returning to `answer`'s warm session.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing owner rulings already settle both policy questions: [operating rulings Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) (routine lifecycle progress settles inside `tillr` without manual CLI intervention), [Section 1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down) (bound spinning before unbounded spend), and [Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) (spend circuit breakers for conflict-design answer and check loops route to the whale, not the owner). Every `D-CCNR` row below is recorded as the designer's decision and remains open to owner overturn.

**Reads with:** [Conflict-answer check (`conflict-answer@v1`)](../reference/tillr-conflict-answer-check.md), [Preserve committed conflict-answer candidate when check exits without a verdict](./conflict-answer-check-no-verdict.md), [Landing principles](./landing-principles.md), and [Operating rulings](../reference/operating-rulings.md).

---

## 1. Ground truth verified on `42d4a1d0`

Every path, symbol, and commit below was verified directly on `42d4a1d0` (2026-12-22):

1. **Commits named in TILLR-419 are in `HEAD`.** `git merge-base --is-ancestor` returns exit status `0` on `42d4a1d0` for `ac2f1f16`, `2c2f2575` (filed-request no-commit conflict settlement and circuit-breaker design-churn resets), `77730398` (repeated-refusal `consecutive_refusal_attempts` annotation and `drain-item-fifth-attempt` rework), and `caae6e48` (`answeredDesignRunCircuitRetry`).
2. **Valid `RESULT: done` contradiction rounds already auto-continue up to cycle 4.**
   - In [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), `(*Loop).settleConflictAnswerContradiction` keys contradictions through `designEndingKey` -> `conflictcheck.ContradictionKey` (canonicalized `(Category, Checked, SymbolOrKey)` tuples in [`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tools/tillr-drain/internal/conflictcheck/conflictcheck.go)).
   - On an identical repeat (`designRepeatOf`), it calls `(*Loop).routeDesignRepeat`.
   - On `contradictionCycles(conflictMarks, mark) >= contradictionCycleCeiling` (`desk.ContradictionCycleCeiling = 4` in [`tools/tillr-drain/internal/desk/design_repeat.go`](../../tools/tillr-drain/internal/desk/design_repeat.go)), it calls `(*Loop).routeDesignCycleCeiling`, routing `item.conflict` to `whale` (`Status: "whale"`, `WaitingOn: "whale"`, `DesignRunID: answerRunID` from `workflowNodeRunID(d, 0)`), with `DesignCycleCeilingQuestion` naming `tillr drain retry --item <id> --run <answerRunID>`.
   - On cycles 1 through 3 with distinct contradiction keys, it sets `c.Status = "raised"`, `c.WaitingOn = "design"`, `c.DesignRunID = answerRunID`, saves `item.conflict` and `drain.design-unanswered`, and records `(*Loop).nodeOutcome(ctx, d, "failed")` for `check`. On the next pass, `commandNodeHold` in [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go) calls `conflictRaisedForDesign`, which returns `true` and suppresses `node-failed: check`, so `Plan` dispatches `answer`'s warm continuation (`prepareDesignContinuation` in [`tools/tillr-drain/drain/design_continuation.go`](../../tools/tillr-drain/drain/design_continuation.go)).
3. **Live bug 1: `commandNodeHold` masks `ReasonConflictWhale` behind `node-failed: check` whenever `w != nil`.**
   - After `routeDesignCycleCeiling` or `routeDesignRepeat` routes `item.conflict` to `whale` (or `owner`), `settleConflictAnswerContradiction` still executes `l.nodeOutcome(ctx, d, "failed")` on the `check` node.
   - On the next planning pass, `commandNodeHold` checks `publishedOwnerQuestion` (for `status == "question"` only, added in `99524aa5`) and `conflictRaisedForDesign` (for `status == "raised" && waiting_on == "design"` only). Neither matches `status == "whale"` or `status == "owner"`, so `commandNodeHold` returns `"node-failed: check"`.
   - In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `Plan` evaluates `pre.commandNodeHolds[item.ItemID]` before `p.decide` whenever `w != nil` (any item with a selected workflow). That overrides `conflictDecision`'s `ReasonConflictWhale` (`tools/tillr-drain/drain/blocked.go`) with `Reason: "node-failed: check"`. (`TestConflictCheckContradictionCycleCeilingRoutesAwayFromDesignSeat` in [`tools/tillr-drain/drain/conflict_answer_cycle_ceiling_test.go`](../../tools/tillr-drain/drain/conflict_answer_cycle_ceiling_test.go) passed because its fixture selects no build workflow for `item-a`, leaving `w == nil`.)
   - When an operator sees `node-failed: check` and runs `tillr drain retry --item <id> --run <checkRunID>`, `AuthorizeDesignRetry` in [`tools/tillr-drain/internal/desk/design_retry.go`](../../tools/tillr-drain/internal/desk/design_retry.go) hits the `c.Status == "whale"` refusal branch first and demands `c.DesignRunID` (the `answer` run ID), explaining why TILLR-419 observed that retry had to name the design run rather than the failing check run. By contrast, on a plain `node-failed: check` hold whose conflict is still `awaiting` / `design`, `isDesignNodeFailedHold` accepts the failed `check` run and refuses the earlier passed `answer` run (`TestConflictAnswerCheckNodeFailedDesignRetryUnblocksDispatch` in [`tools/tillr-drain/drain/conflict_answer_settle_test.go`](../../tools/tillr-drain/drain/conflict_answer_settle_test.go)).
4. **Live bug 2: `check` exiting `RESULT: failed` with a valid contradiction `verdict` JSON skips contradiction settlement.**
   - In [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), `(*Loop).settleNodeFormat` checks `if failedCommand || (stage.Kind == "agent" && (footer == "failed" || judgeRejected))` before `checkNodeOutputs` and `if isConflictAnswerNode(d, "check")`.
   - Although [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) gives `check` the generic read-only instruction (`RESULT: done`) and reserves the `RESULT: failed` instruction for `spec.Node.ID == "judge" && spec.Node.Seat == "review"`, neither `node_brief.go` nor `conflictcheck.VerdictSchemaDescription` tells `check` explicitly to end with `RESULT: done` even when `"verdict": "contradiction"`. If a `review` model ends a contradiction report with `RESULT: failed`, `settleNodeFormat` never reads the declared `verdict` JSON, writes `node_runs.outcome = 'failed'`, leaves `item.conflict` `awaiting` / `design`, and stalls the item on `node-failed: check`.
5. **`drain-item-fifth-attempt` already discounts conflict rounds with distinct findings.**
   - [`tools/tillr-watch/rules/drain-item-fifth-attempt.toml`](../../tools/tillr-watch/rules/drain-item-fifth-attempt.toml) matches only `event.kind == "drain.refusal" and event.consecutive_refusal_attempts >= 5 and event.consecutive_refusal_attempts % 5 == 0 and event.step != "judge-unreadable"`.
   - `(*Loop).settleConflictAnswerContradiction` writes `drain.design-unanswered` and never calls `recordRefusal`, so valid contradiction cycles never emit `drain.refusal` or increment `consecutive_refusal_attempts`.
   - When a conflict-answer run does emit `drain.refusal` (such as a fast-gate or fence refusal), `(*Loop).annotateRefusalAttempts` in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) increments `ConsecutiveRefusalAttempts` only when `previous.Step == payload.Step && previous.Evidence == payload.Evidence && previous.Detail == payload.Detail` across attempts; any distinct finding resets the streak to `1`.
6. **`fast-gate-run-slow` is already exempted from consumer-repo `D-OD8` escalation.**
   - In [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tools/tillr-drain/internal/alertroute/auto_item.go), `"fast-gate-run-slow"` and `"fast-gate-median-slow"` are in both `consumerItemRuleIDs` and `consumerCoreRulePathIDs` (added in `529224a0`).
   - In [`tools/tillr-drain/internal/alertroute/route.go`](../../tools/tillr-drain/internal/alertroute/route.go), `isConsumerCoreRule` excludes `consumerCoreRulePathIDs`, so neither `RouteAutoItems` (the sole emitter of `"consumer repository lacks tillr source for core rule %s (%s); refusing to file unbuildable tillr code item (D-OD8)"`, verified with `rg -n "lacks tillr source" tools/`) nor `ConsumerCoreSkipRules` blocks `fast-gate-run-slow` in a consumer repository.
   - Regression coverage already exists in `TestConsumerSlowGateRulesRemainLocallyTriagable` ([`tools/tillr-drain/internal/alertroute/auto_item_test.go`](../../tools/tillr-drain/internal/alertroute/auto_item_test.go)) and `TestDispatchAlertTriageGivesConsumerSlowGateRuleASeatPath` ([`tools/tillr-drain/drain/consumer_core_triage_test.go`](../../tools/tillr-drain/drain/consumer_core_triage_test.go)).

---

## 2. Preserve whale holds and legacy owner-conflict routing ahead of `node-failed` (`D-CCNR1`)

In [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go), add a helper `conflictHeldForEscalation(r *store.Reader, itemID string) (bool, error)` beside `conflictRaisedForDesign` and check it at the same `commandNodeHold` sites where `conflictRaisedForDesign` suppresses a node hold (in particular before returning `fmt.Sprintf("%s: %s", ReasonNodeFailed, node)` and in `unreadAnswerHold` for parity with its existing `owner`/`question` check).

`conflictHeldForEscalation` reads `conflicts, err := item.ReadConflictsForItems(r, []string{itemID})`, returns `(false, err)` on error, and returns `(true, nil)` when `c, ok := conflicts[itemID]` satisfies all of:

- `c.Status != "closed" && c.Status != "answered"`;
- `c.Status == "whale" || c.Status == "owner" || c.WaitingOn == "whale" || c.WaitingOn == "owner"`;
- when `internalplanner.IsOpenPostGateConflict(c)` is true, unpacking `superseded, err := internalplanner.PostGateConflictSuperseded(r, c)` returns `(false, err)` if `err != nil` and `(false, nil)` if `superseded` is true (matching `conflictRaisedForDesign` so a superseded `post-gate-*` conflict never suppresses a real `node-failed` hold).

**Effect on planning and retry:**

- When `routeDesignCycleCeiling` or `routeDesignRepeat` moves `item.conflict` to `whale` (`WaitingOn: "whale"`) and records `check` as `failed`, `commandNodeHold` returns `("", nil)` even when the item has a selected build workflow (`w != nil`). `Plan` falls through to `p.decide` -> `conflictDecision` (`tools/tillr-drain/drain/blocked.go`), whose `case c.WaitingOn == "whale":` branch surfaces `ReasonConflictWhale` with `DeferredBy: c.DesignRunID` (`answerRunID`) and the full cycle-ceiling / repeat diagnostic text.
- For a legacy conflict with `WaitingOn: "owner"` and `Status != "question"`, suppressing `node-failed` lets `Plan` reach `conflictDecision`'s owner branches instead of stranding the item on `node-failed`: when `p.Tick.OwnerMigration` is enabled (and `c.Mover == "" || c.Mover == "owner"`), `conflictDecision` dispatches the deterministic `owner-question` conversion command on `design` (or holds on `ReasonNoLane` / exclusive start hold); otherwise `case c.WaitingOn == "owner" && c.Status != "question":` rewrites the obsolete owner escalation back to `status: "raised"`, `waiting_on: "design"` and recurses into `p.ConflictDecision(row, c)`. (Active `Status: "question"` conflicts are already handled ahead of `commandNodeHold` by `publishedOwnerQuestion`, surfacing `ReasonQuestionOpen` or `ReasonQuestionRemoved`.)
- When the whale subsequently runs `tillr drain retry --item <id> --run <answerRunID>`, `AuthorizeDesignRetry` moves `item.conflict` back to `status: "raised"`, `waiting_on: "design"`, `DesignRunID: ""`; `conflictRaisedForDesign` then keeps `commandNodeHold` empty and `Plan` dispatches `conflict-answer@v1` node `0` (`answer`) for the next generation.
- When `item.conflict` is still `status: "awaiting"`, `waiting_on: "design"` (a plain `check` node failure with no contradiction escalation), neither `conflictRaisedForDesign` nor `conflictHeldForEscalation` is true, so `commandNodeHold` still returns `"node-failed: check"` and `TestConflictAnswerCheckNodeFailedDesignRetryUnblocksDispatch` remains unchanged.

**Rejected by the designer:** skipping `l.nodeOutcome(ctx, d, "failed")` inside `settleConflictAnswerContradiction`. Recording the `check` node's failed outcome in `node_runs` keeps workflow history truthful and matches the existing `conflictRaisedForDesign` and `publishedOwnerQuestion` (`99524aa5`) pattern in `commandNodeHold`.

---

## 3. Consume valid contradiction verdicts on `check` `RESULT: failed` (`D-CCNR2`)

In [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), inside `(*Loop).settleNodeFormat`, add a narrow check for `isConflictAnswerNode(d, "check") && stage.Kind == "agent" && footer == "failed"` before entering the early `if failedCommand || (stage.Kind == "agent" && (footer == "failed" || judgeRejected))` failure branch:

1. Call `_, outputErr := checkNodeOutputs(l.cfg.Root, d)`.
2. Compute `checkBase := l.workerForkPoint(ctx, Candidate{Worktree: target, BaseSHA: l.conflictAnswerSettlementBase(ctx, d, target, base, head), HeadSHA: head})` (the exact base computation already used by the `RESULT: done` `check` block).
3. Call `verdict, verdictErr := l.validateConflictCheckVerdict(ctx, target, checkBase, head, rec.RunID, outputErr)`.
4. **Only when `verdictErr == nil && verdict.Verdict == conflictcheck.OutcomeContradiction`:** bypass the early `footer == "failed"` branch so the run settles through the existing `isConflictAnswerNode(d, "check")` verdict path (`tryApplyConflictCorrections`, then `settleConflictAnswerContradiction` when not mechanically corrected, auto-continuing distinct findings up to `ContradictionCycleCeiling = 4` and routing identical repeats or cycle 4 to `whale`).
5. **When `verdictErr != nil` or `verdict.Verdict != conflictcheck.OutcomeContradiction`:** keep the failure path unchanged. In particular, never accept `"verdict": "pass"` paired with `RESULT: failed` as a passing check; non-verdict `RESULT: failed` exits without a valid contradiction verdict remain governed by [`conflict-answer-check-no-verdict.md`](./conflict-answer-check-no-verdict.md) (`D-CACB1`–`D-CACB4`).

In addition, clarify in [`tools/tillr-drain/internal/conflictcheck/conflictcheck.go`](../../tools/tillr-drain/internal/conflictcheck/conflictcheck.go) (`VerdictSchemaDescription`) or [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) (for `check` stages) that `check` ends its report with `RESULT: done` for both `"pass"` and `"contradiction"` verdicts, reserving `RESULT: blocked` for obstacles.

---

## 4. Settled policy on cycle ceiling, fifth-attempt discounting, and `fast-gate-run-slow` (`D-CCNR3`, `D-CCNR4`)

1. **Auto-continuation ceiling stays `ContradictionCycleCeiling = 4` (`D-CCNR3`):** Distinct contradiction rounds in `conflict-answer@v1` auto-continue for cycles 1, 2, and 3 (returning to `answer`'s warm session via `prepareDesignContinuation`) and trip the spend circuit breaker on cycle 4 via `routeDesignCycleCeiling`, routing to `whale` (`ReasonConflictWhale`) per [operating rulings Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner). Identical `(Category, Checked, SymbolOrKey)` repeats continue to escalate immediately via `routeDesignRepeat`. Do not remove the ceiling or lower it below `4`.
2. **`drain-item-fifth-attempt` continues to discount conflict rounds with distinct findings (`D-CCNR3`):** Keep [`tools/tillr-watch/rules/drain-item-fifth-attempt.toml`](../../tools/tillr-watch/rules/drain-item-fifth-attempt.toml) and `(*Loop).annotateRefusalAttempts` ([`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go)) as built:
   - Valid `answer-contradiction` settlements write `drain.design-unanswered` and emit no `drain.refusal`, so distinct contradiction cycles never advance `consecutive_refusal_attempts`.
   - Distinct `(Step, Evidence, Detail)` refusal endings during conflict rounds already reset `ConsecutiveRefusalAttempts` to `1`.
   - Repeated identical refusals (`Step`, `Evidence`, and `Detail` all equal across 5 attempts) stay alertable by `drain-item-fifth-attempt`; do not exempt conflict-answer runs from repeated identical refusal alerting.
3. **`fast-gate-run-slow` needs no change (`D-CCNR4`):** Already exempted for consumer repositories in `529224a0` via `consumerItemRuleIDs` and `consumerCoreRulePathIDs` in [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../tools/tillr-drain/internal/alertroute/auto_item.go) and `isConsumerCoreRule` in [`tools/tillr-drain/internal/alertroute/route.go`](../../tools/tillr-drain/internal/alertroute/route.go). Do not modify `alertroute` or `fast-gate-slow.toml` under this item.

---

## 5. Build scope and verification

Write failing-first regression tests before applying the production edits:

1. **`D-CCNR1` tests (`tools/tillr-drain/drain/conflict_answer_cycle_ceiling_test.go` and/or `tools/tillr-drain/drain/design_answer_test.go`):**
   - Seed an item with an explicit selected build workflow (`w != nil`, e.g. `work-then-judge@v1` or `planned-build@v1` in `workflow_selections`), settle the 4th distinct `answer-contradiction` cycle (`routeDesignCycleCeiling`), and assert `commandNodeHold` returns `""` and `decisionFor(t, l, itemID).decision` is `ActionHold` with `Reason: ReasonConflictWhale` (not `"node-failed: check"`), and that `AuthorizeDesignRetry` on `answerRunID` unblocks the next `conflict-answer` node `0` dispatch.
   - Verify a superseded `post-gate-*` conflict in `whale`/`owner` status does not suppress a genuine `node-failed` hold, and verify `TestConflictAnswerCheckNodeFailedDesignRetryUnblocksDispatch` still holds `"node-failed: check"` when `item.conflict` is `awaiting`/`design`.
2. **`D-CCNR2` tests (`tools/tillr-drain/drain/conflict_answer_settle_test.go`):**
   - Settle a `conflict-answer@v1` `check` run that writes a valid `artifacts/verdict` with `"verdict": "contradiction"` and ends with `RESULT: failed`: assert it auto-continues (`item.conflict` returns to `status: "raised"`, `waiting_on: "design"`, `DesignRunID: answerRunID`, `drain.design-unanswered` recorded, and planner dispatches `answer` instead of holding on `"node-failed: check"`).
   - Settle a `check` run that writes `"verdict": "pass"` with `RESULT: failed` (and another with no/malformed `verdict` and `RESULT: failed`): assert neither lands or passes the workflow.
3. **`D-CCNR3` test (`tools/tillr-drain/drain/conflict_answer_settle_test.go` or `tools/tillr-watch/item_fifth_attempt_rule_test.go`):**
   - Settle consecutive distinct `answer-contradiction` check rounds and assert zero `drain.refusal` events are emitted (and that `drain-item-fifth-attempt` fires zero notices on distinct conflict findings while still firing on 5 identical repeated refusals).
4. **Docs and pack sync:** Update [`docs/reference/tillr-conflict-answer-check.md`](../reference/tillr-conflict-answer-check.md) if its `check` outcomes table or brief contract changes; run `just pack-sync` if any file mirrored into `yolo-packs/` changes; run targeted `go test` on `./drain/...` and `./internal/conflictcheck/...` in `tools/tillr-drain` and `uvx vantage-check` on every changed Markdown file.

---

## Decision Ledger

| ID | Decision | Status / Authority | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="D-CCNR1"></a>[`D-CCNR1`](#D-CCNR1) | **Designer's decision (from an operator request; the owner may overturn this):** Suppress `node-failed` in `commandNodeHold` (`tools/tillr-drain/drain/workflow_order.go`) when the item has an active non-closed, non-answered, non-superseded conflict on `whale` or `owner` (`conflictHeldForEscalation`, unpacking `(bool, error)` from `internalplanner.PostGateConflictSuperseded`), so `Plan` delegates to `conflictDecision` instead of masking it behind `node-failed: check` when `w != nil`: `whale` conflicts surface `ReasonConflictWhale`, while legacy `owner` conflicts follow `conflictDecision`'s `OwnerMigration` conversion dispatch or obsolete-owner return to `design`. | Decided (2026-12-22, designer) | Matches `conflictRaisedForDesign` and `publishedOwnerQuestion` (`99524aa5`); stops `pre.commandNodeHolds` from hiding the cycle-ceiling/repeat `ReasonConflictWhale` diagnostic (and its `tillr drain retry --run <answerRunID>` remedy) or legacy owner-conflict routing behind a generic `node-failed: check` hold. |
| <a id="D-CCNR2"></a>[`D-CCNR2`](#D-CCNR2) | **Designer's decision (from an operator request; the owner may overturn this):** In `(*Loop).settleNodeFormat` (`tools/tillr-drain/drain/workflow.go`), when `isConflictAnswerNode(d, "check")` exits with `footer == "failed"`, validate the declared `verdict` JSON first; if valid with `verdict == "contradiction"`, settle through `tryApplyConflictCorrections` / `settleConflictAnswerContradiction` instead of holding on `node-failed: check`, while never accepting `"pass"` on `RESULT: failed` and explicitly documenting `RESULT: done` for `check` contradiction reports. | Decided (2026-12-22, designer) | A reviewer mistaking a contradiction verdict for `RESULT: failed` should not defeat automatic distinct-contradiction continuation; rejecting `"pass"` on `RESULT: failed` keeps failure handling fail-closed, and non-verdict exits remain covered by [`conflict-answer-check-no-verdict.md`](./conflict-answer-check-no-verdict.md). |
| <a id="D-CCNR3"></a>[`D-CCNR3`](#D-CCNR3) | **Designer's decision (from an operator request; the owner may overturn this):** Keep `ContradictionCycleCeiling = 4` (`tools/tillr-drain/internal/desk/design_repeat.go`) for auto-continuing distinct `answer-contradiction` rounds before routing to `whale`, and keep `drain-item-fifth-attempt` (`tools/tillr-watch/rules/drain-item-fifth-attempt.toml`, `(*Loop).annotateRefusalAttempts`) discounting conflict rounds with distinct findings while continuing to alert on 5 identical repeated refusals; add regression coverage for distinct contradiction rounds. | Decided (2026-12-22, designer) | Already settled by [operating rulings Sections 1.1, 1.8, and 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) and built in `1847e392` and `77730398`; preserves spend bounds and avoids noisy fifth-attempt alerts on healthy progress without blinding repeated identical refusals. |
| <a id="D-CCNR4"></a>[`D-CCNR4`](#D-CCNR4) | **Designer's decision (from an operator request; the owner may overturn this):** Make no code change for `fast-gate-run-slow` consumer-repo escalation; the live tree at `42d4a1d0` already exempts `fast-gate-run-slow` from `D-OD8` escalation via `consumerItemRuleIDs` and `consumerCoreRulePathIDs` (`529224a0`) with regression coverage. | Decided (2026-12-22, designer) | Eliminates already-landed duplicate work (F3) and avoids splitting an empty second part under F5. |
