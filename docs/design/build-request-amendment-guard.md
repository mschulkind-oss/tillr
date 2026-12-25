---
title: "Guard build-code filed requests against docs-only design-amendment loops"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - conflicts
  - circuit-breaker
  - requests
  - design
summary: "Keeps one legitimate design turn for build-seat non-doc filed requests so F5 splits and one-shot amendments still settle, while escalating immediately to the whale on the first conflict-answer answer-contradiction cycle and preventing automated request_amendments resets from allowing repeat docs-only design turns with zero code progress."
depends-on:
  - ../reference/operating-rulings.md
  - ../reference/tillr-request-amendment.md
vantage:
  status-chip: true
---

# Guard build-code filed requests against docs-only design-amendment loops

**Status:** 2026-12-22. Decided; implementation has not started. Verified against `f13e8823422f`. [`D-BRA1`](#D-BRA1) through [`D-BRA4`](#D-BRA4) in the [Decision Ledger](#5-decision-ledger) are **designer's decisions** (synthesized from the filed request and standing owner rulings), not owner rulings; the owner may overturn any of them.

> **In short.** A filed request meant to change code or tests (such as fixing a failing test timeout) can enter [`conflict-answer@v1`](../../config/tillr/workflows/conflict-answer@v1.json) and spin across repeated `answer` → `check` contradiction cycles or repeated docs-only design amendments without ever touching code. Commit `d629554f` added fingerprinted auxiliary failure ceilings and removed the conflict-item exemption from the general per-item circuit breaker (which carries `DefaultCircuitBreakerMaxTotalAttempts = 5` and `DefaultCircuitBreakerMaxDesignChurnBounces = 3`), but left two spin paths open for build-code filed requests: (1) `(*Loop).settleConflictAnswerContradiction` still allows up to `desk.ContradictionCycleCeiling = 4` consecutive non-identical answer→check contradiction cycles before calling `(*Loop).routeDesignCycleCeiling`, and (2) `readCircuitBreakerResets` in `tools/tillr-drain/internal/runhistory/repeated_ending.go` resets `CircuitBreakerReset` on every `request_amendments` row and `item.request-amended` event, allowing repeated `build` → `design` (docs-only) → `build` loops without code progress. This design keeps one legitimate `design` turn for build-code filed requests (preserving `F5` splits and one-shot `F1`–`F7` amendments), lowers their `answer-contradiction` ceiling to `1` (escalating straight to `whale`), stops automated `request_amendments` / `item.request-amended` events from resetting their circuit-breaker generation, and holds directly for `whale` before dispatching a second docs-only design turn when no code change has occurred.

**Why it matters.** Unconditionally disabling the design-amendment path ("direct build") would leave blocked build workers with no mover on genuine multi-behavior (`F5`) requests or missing design decisions, violating [Landing Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) and [Operating Ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next). Leaving the 4-cycle contradiction loop and amendment-triggered breaker resets active burns expensive design/check runs on docs-only churn before tripping [Operating Ruling 1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down) and [Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner). Escalating to the whale on the first contradiction cycle or repeat no-code-progress design turn gives the best of both worlds: clean one-shot amendments land automatically, and stuck loops wake the whale immediately rather than spinning through docs-only repairs.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), [Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) (spend circuit breakers route to the whale, not the owner), [Operating Ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions) (never emit `conflict-owner` or `obstacle-owner`), [Operating Ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), and [request-amendment principles](../reference/tillr-request-amendment.md#11-standing-principles) decide this contract; designer's decisions [`D-BRA1`](#D-BRA1)–[`D-BRA4`](#D-BRA4) remain open to owner overturn.

**Reads with:** [Operating rulings](../reference/operating-rulings.md), [Request amendment reference](../reference/tillr-request-amendment.md), and [Add `--reparent-to` successor option to `tillr-item close`](./close-reparent-to-successor.md) (the independent sibling behavior split from the same filed request under `F5`).

---

## 1. Diagnosis on `f13e8823422f`

Verified on `f13e8823422f` on 2026-12-22 across [`tools/tillr-item/itemmeta/category.go`](../../tools/tillr-item/itemmeta/category.go), [`tools/tillr-item/item/followups.go`](../../tools/tillr-item/item/followups.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`tools/tillr-drain/drain/design_repeat.go`](../../tools/tillr-drain/drain/design_repeat.go), [`tools/tillr-drain/internal/desk/design_repeat.go`](../../tools/tillr-drain/internal/desk/design_repeat.go), [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go), [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go), [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go), and [`tools/tillr-drain/internal/planner/breaker_triage.go`](../../tools/tillr-drain/internal/planner/breaker_triage.go):

1. **Tree-fact reconciliation on "build-category" and "contradiction-repair":**
   - [`tools/tillr-item/itemmeta/category.go`](../../tools/tillr-item/itemmeta/category.go) defines four closed categories: `CategoryFeature` (`"feature"`), `CategoryFix` (`"fix"`), `CategoryDoc` (`"doc"`), and `CategoryMaintenance` (`"maintenance"`). There is no `"build"` category value; routing seat (`item.SeatBuild`, defaulted by `ValidateOutsideWorkEntry` in [`tools/tillr-item/item/followups.go`](../../tools/tillr-item/item/followups.go)) is independent of category.
   - A scoped search (`rg -n 'contradiction-repair' docs/ tools/`) returns no matches on `f13e8823422f`. The implemented contradiction loop is [`conflict-answer@v1`](../../config/tillr/workflows/conflict-answer@v1.json) (`answer` → `check` → `(*Loop).settleConflictAnswerContradiction` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), recording `desk.DesignCauseAnswerContradiction` (`"answer-contradiction"`).
2. **What commit `d629554f` already closed and what remains open:**
   - Commit `d629554f` (*"fix(tillr-drain): close retry circuit-breaker bypasses"*) added fingerprinted auxiliary failure ceilings (`split-call=2`, `rewrite-call=2`, `filing-read=1 failure / 2 malformed`, `repeated-unfixed=2`) via `AuxiliaryFailureCount` / `AuxiliaryCapReached` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and removed the `ConflictID == ""` conflict exemption from the general per-item circuit breaker (whose defaults in [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go) are `DefaultCircuitBreakerMaxTotalAttempts = 5` and `DefaultCircuitBreakerMaxDesignChurnBounces = 3`).
   - Two spin paths remain for build-code filed requests:
     - **Four-cycle contradiction loop:** `(*Loop).settleConflictAnswerContradiction` checks `designRepeatOf` first and then compares `contradictionCycles(conflictMarks, mark)` against `desk.ContradictionCycleCeiling` (`4`). On a build-code filed request, the [`conflict-answer@v1`](../../config/tillr/workflows/conflict-answer@v1.json) `answer` node prompt prohibits editing Go code and restricts writes to design docs under `docs/`; allowing up to 4 non-identical answer→check contradiction cycles before calling `(*Loop).routeDesignCycleCeiling` burns multiple design/review runs without ever touching code.
     - **Amendment-triggered breaker reset:** `readCircuitBreakerResets` in [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go) treats every `request_amendments` row and `item.request-amended` event as a `CircuitBreakerReset` boundary (alongside `retries` table rows, `DesignRetryKind`, `StageRetryKind`, `item.edited`, `item.VerdictsWithdrawnKind`, and definition-changing `item.AddKind`/`item.UpdateKind` snapshots). When a design turn records a docs-only amendment on a build-code filed request and the next `build` run still makes no code change and raises another `OBSTACLE: definition` conflict, the reset clears the generation counters and allows another docs-only design loop.
3. **Whale escalation and breaker triage on `f13e8823422f`:**
   - `escalation.RouteEscalation` in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go) routes all non-question escalations (`Question: false`) to `Route{Status: "whale", WaitingOn: "whale", Mover: "whale"}`, matching [Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) and [Operating Ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions).
   - `(*Planner).BreakerTriageDecision` in [`tools/tillr-drain/internal/planner/breaker_triage.go`](../../tools/tillr-drain/internal/planner/breaker_triage.go) can dispatch a `mechanic` diagnosis before escalating a general or auxiliary breaker hold to the whale, whereas `(*Planner).BreakerHoldDecision` produces a direct whale hold without dispatching another run.

---

## 2. Build-code filed-request predicate and keeping one design turn (`D-BRA1`)

Define a pure helper predicate (shared across `tools/tillr-drain/drain`, `tools/tillr-drain/internal/planner`, and `tools/tillr-drain/internal/runhistory`):

- **Build-code filed request (`isBuildCodeFiledRequest`):** holds when all three are true:
  1. The item is a filed request (no document block: `BodyRef == ""`, saved `request_words` present / in `FiledRequests`).
  2. The item's seat is `item.SeatBuild` (`"build"`) or empty (defaulting to build).
  3. The item's category is not `itemmeta.CategoryDoc` (`"doc"`) — i.e., `fix`, `feature`, `maintenance`, or empty fallback.

**Keep one legitimate design turn (`D-BRA1`):**

- Do **not** unconditionally bypass `conflict-answer@v1` or `rewrite-call` ("direct build") for build-code filed requests.
- The first `OBSTACLE: definition` conflict (or pre-build `rewrite-call`) still dispatches one `design` turn so genuine `F5` splits, `F1` cross-seat readings, and missing design specs settle cleanly without waking the whale ([Operating Ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), [Landing Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)).
- Pre-build `filing-read` (`needsFilingRead` / `filingReadAlreadyScoped` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)) already skips already-scoped requests naming concrete file paths, symbols, design docs, or explicit scope; keep that skip intact.
- **Rejected alternative ("direct build" — removing the design-amendment path for build-code requests):** rejected because build workers encountering a genuine multi-behavior request (`F5`), a forbidden `docs/design/` edit (`F1`), or an unspecified public contract (`c4`) would have no automated design resolver and would bounce straight to the whale on attempt 1.

---

## 3. Cycle-1 contradiction escalation and no-code-progress guard (`D-BRA2`, `D-BRA3`)

### 3.1 Cycle-1 whale escalation on `answer-contradiction` (`D-BRA2`)

1. In [`tools/tillr-drain/internal/desk/design_repeat.go`](../../tools/tillr-drain/internal/desk/design_repeat.go):
   - Add `BuildRequestContradictionCycleCeiling = 1` alongside `ContradictionCycleCeiling = 4`.
   - Add a ceiling-aware companion `DesignCycleCeilingQuestionWithCeiling` (or parameterize `DesignCycleCeilingQuestion`) so the hold text reports the effective ceiling (`1` for build-code filed requests, `4` for all other items) rather than hardcoding `4`.
2. In [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) (`(*Loop).settleConflictAnswerContradiction`) and [`tools/tillr-drain/drain/design_repeat.go`](../../tools/tillr-drain/drain/design_repeat.go) (`(*Loop).routeDesignCycleCeiling`):
   - Compute `ceiling := contradictionCycleCeiling` (`4`), lowering it to `desk.BuildRequestContradictionCycleCeiling` (`1`) when the item satisfies `isBuildCodeFiledRequest`.
   - When `cycles >= ceiling`, call `(*Loop).routeDesignCycleCeiling` immediately (passing the effective ceiling) so the conflict routes via `l.routeEscalation(ctx, c, false)` / `escalation.RouteEscalation(escalation.Input{})` to `Status: "whale", WaitingOn: "whale", Mover: "whale"` (never `conflict-owner`).
   - Doc-category items (`itemmeta.CategoryDoc`), `design`-seat items, and document-backed roadmap items retain `ContradictionCycleCeiling = 4` (re-raising through cycles 1–3 unless `designRepeatOf` detects an identical contradiction earlier).

### 3.2 Escalate to whale on repeat docs-only design turn with zero code progress (`D-BRA3`)

A build-code filed request can also spin across *different* conflicts or amendments: `build` (no code change) → `conflict-answer` (commits `docs/design/*.md` + amendment) → `build` (still no code change, raises `OBSTACLE: definition`) → second `conflict-answer`. Two linked changes close this path:

1. **Do not reset the circuit breaker on automated `request_amendments` / `item.request-amended` for build-code filed requests:**
   - In `readCircuitBreakerResets` ([`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go)), skip `request_amendments` rows and `item.request-amended` events when the item satisfies `isBuildCodeFiledRequest`.
   - Explicit retries (`retries` table rows, `DesignRetryKind`, `StageRetryKind`), audited human/whale in-place edits (`item.edited`), definition-changing `item.UpdateKind` snapshots (which do not fire on automated request amendments, since `request_words` is immutable under `P1`), and `item.VerdictsWithdrawnKind` continue to reset the generation cleanly so the whale can intentionally re-admit an item after clarifying or rewording it.
2. **Hold directly for whale before dispatching a second docs-only design turn with zero code progress:**
   - In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) — where planning dispatches via `(*Planner).conflictDecision` and `(*Planner).rewriteCallDecision` (defined in [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go) and backed by `conflictDecision` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) and `rewriteCallDecision` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)) — before dispatching a `design`-seat run for a build-code filed request:
     - Check whether the current generation (after the latest explicit retry / `item.edited` reset) already has a completed `design`-seat run (`conflict-answer` or `rewrite-call`) with **no intervening `build`-seat run that produced a non-empty code commit** (i.e., zero code progress since that design turn).
     - When that holds, do **not** dispatch another `design` run and do **not** route through `(*Planner).BreakerTriageDecision` for a mechanic detour. Hold the item directly for the **whale** via `(*Planner).BreakerHoldDecision` (reason `retry-circuit-breaker` / `"build-request-no-code-progress: prior docs-only design turn <run_id> produced no code progress on subsequent build run"`, never `conflict-owner`).
     - If a `build` run *did* advance code (produced a candidate commit that later encountered a distinct issue, e.g., verifier split-call), the guard does not trigger, because code progress occurred.
   - **Rejected alternative (hard-capping all items to 1 design turn regardless of seat/category):** rejected because multi-step `design`-seat items and roadmap design graduations legitimately take multiple design turns.

---

## 4. State ownership, invariants, and verification (`D-BRA4`)

- **No new store schema required:** Both guards read existing store facts (`items` seat/category/body_ref, `request_words`, `runs`/`node_runs`/`seat_dispatches`, `drain.design-unanswered`, `events`, `retries`).
- **Architecture guard (`TestArchitecture`):** Keep all edits inside existing packages (`tools/tillr-drain/internal/desk`, `tools/tillr-drain/internal/runhistory`, `tools/tillr-drain/internal/planner`, `tools/tillr-drain/drain`) without adding new domain `.go` files to `tools/tillr-drain/drain/` or adding fields to `struct Loop` (staying within `TestArchitecture`'s file allowlist and `Loop` ceilings in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).
- **Pack mirror:** Run `just format` and `just pack-sync` (defined in [`.justfile`](../../.justfile)) and commit the synced [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror in the same commit.
- **No owner-conflict regression:** Every escalation path introduced here routes to `whale` via `escalation.RouteEscalation(escalation.Input{})` or `(*Planner).BreakerHoldDecision` — never `conflict-owner` or `obstacle-owner` ([Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), [Operating Ruling 2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions)).
- **Targeted regression tests:**
  1. `tools/tillr-drain/drain` (`conflict_answer_cycle_ceiling_test.go`): a build-code filed request (`Seat: "build"`, `Category: "fix"`, `BodyRef: ""`) hitting `answer-contradiction` on cycle 1 routes immediately to `WaitingOn: "whale"` (`Status: "whale"`) with hold text citing ceiling `1`, while a `doc`-category or `design`-seat item with distinct contradictions still re-raises through cycles 1–3 and escalates at cycle 4.
  2. `tools/tillr-drain/internal/runhistory`: an `item.request-amended` event / `request_amendments` row does **not** reset `CircuitBreakerReset` for a build-code filed request, while an explicit `retries` row (`drain retry`) or `item.edited` event does reset it.
  3. `tools/tillr-drain/internal/planner`: a build-code filed request whose current generation already completed a `conflict-answer` (or `rewrite-call`) design turn and whose subsequent `build` run blocked on `OBSTACLE: definition` with no code commit is held directly for `whale` (via `BreakerHoldDecision`, with no mechanic or second design dispatch); an explicit whale retry clears the hold and allows a fresh design turn.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request and standing owner rulings on 2026-12-22), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-BRA1"></a>`D-BRA1` | **Define `isBuildCodeFiledRequest` on live fields (filed request with `BodyRef == ""`, seat `build`/default, category != `doc`) and keep one legitimate `design` turn rather than unconditionally bypassing design ("direct build").** | Unconditionally disabling `conflict-answer` / `rewrite-call` for all build-seat requests. | Designer (from filed request and standing rulings), 2026-12-22 | Preserves one-shot `F5` splits, `F1` cross-seat readings, and missing-spec settlements without waking the whale ([Operating Ruling 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next), [Landing Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)); reconciles the request's "build-category" phrasing against `itemmeta/category.go`. |
| <a id="D-BRA2"></a>`D-BRA2` | **Lower the `answer-contradiction` cycle ceiling to `desk.BuildRequestContradictionCycleCeiling = 1` for build-code filed requests in `(*Loop).settleConflictAnswerContradiction`, escalating straight to `whale` via `(*Loop).routeDesignCycleCeiling`, while keeping `desk.ContradictionCycleCeiling = 4` for doc/design/document-backed items.** | Keeping the 4-cycle ceiling for build-code filed requests or routing to `conflict-owner`. | Designer (from filed request and Operating Rulings 1.9 & 2.6), 2026-12-22 | Eliminates 4-cycle docs-only contradiction-check spin on code-fix requests and routes tripped breakers directly to the whale ([Operating Ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)). |
| <a id="D-BRA3"></a>`D-BRA3` | **Stop automated `request_amendments` / `item.request-amended` events from resetting the circuit breaker on build-code filed requests, and hold directly for `whale` (via `BreakerHoldDecision`, bypassing mechanic triage) before dispatching a second `design` turn in the same generation when no code commit occurred since the first design turn.** | Allowing automated amendments to reset breaker generations, dispatching mechanic triage on a repeat docs-only loop, or capping non-build/design items to one design turn. | Designer (from filed request and Operating Rulings 1.8 & 1.9), 2026-12-22 | Closes the `build` → docs-only `design` → `build` (no code change) → `design` multi-attempt spin while keeping explicit whale `drain retry` and `item.edited` resets functional. |
| <a id="D-BRA4"></a>`D-BRA4` | **Implement inside existing `tools/tillr-drain` packages with zero new store tables, zero new domain `.go` files in `drain/`, targeted unit tests across `drain`, `internal/runhistory`, and `internal/planner`, and synced `yolo-packs/tillr/` mirror via `just pack-sync`.** | Adding a new SQLite table or a new `drain/` file (violating `TestArchitecture`). | Designer, 2026-12-22 | All required signals already exist in the store and event log; respects `TestArchitecture` and pack-sync invariants. |
