---
title: "A no-change or invalid-request ending for the classify seat"
author: "Agent"
date: 2026-12-20
updated: 2026-12-20
status: accepted
stage: DECIDED
tags: [tillr, drain, classify, delivery, conflict, design]
summary: "The classify seat gains a structured no-change / invalid-request delivery output. The drain turns it into the same definition obstacle a worker could report, so the item takes the existing obstacle routing instead of looping on plan-output-unparseable. Empty write_paths stays refused for real repository deliveries. Four designer decisions, zero open questions."
depends-on:
  - operator-decisions-inside-tillr.md
  - escalation-ladder.md
  - ../reference/tillr-shared-path-serialization.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# A no-change or invalid-request ending for the classify seat

**Status:** Decided, zero open questions. Nothing here is built yet; the build scope is [section 5](#5-build-scope-and-tests-d-cnc4).

**Provenance:** this design answers a filed operator request. [`D-CNC1`](#D-CNC1) through [`D-CNC4`](#D-CNC4), and every field name, symbol name and rejected alternative below, are the designer's decisions (2026-12-20, from an operator request). They are not owner rulings, and the owner may overturn any of them.

**Terms.** The *classify seat* is the read-only first stage that writes an unanchored item's `delivery` JSON output: where the work lands and which files it writes (`write_paths`). A *definition obstacle* is a worker report ending `OBSTACLE: definition` with `CRITERIA` and `EVIDENCE` fields, saying the item's words cannot be built as written. A *closing check* is the passing check that lets an item leave the queue without landing ([operator decisions, rule T5](./operator-decisions-inside-tillr.md#4-the-rules)).

## 1. The problem on the current tree

When a filed request is already satisfied, stale, or invalid, the classify seat has no output that says so. The only accepted shapes are a delivery target (`DeliveryShape` in [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go)) and the missing-context bail-out (`IsNoDecision`, outcome `no-decision` or `needs-more-context`). So the seat writes `{"kind": "repo", "write_paths": []}`.

`ClassifyDeliveryAnswer` refuses that when its `noWritesOK` argument is false, with a `DeliveryParseError` reading `repo delivery needs write_paths`. The drain's bridge `classifyDelivery` in [`tools/tillr-drain/drain/boundary_bridge.go`](../../tools/tillr-drain/drain/boundary_bridge.go) calls it through `boundary.ClassifyDelivery`, which always passes `false`. In `settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) a `DeliveryParseError` on a classification node selects the refusal step `RefusalPlanOutput` (plan-output-unparseable). The seat is sent back to rewrite the same answer, writes it again, and the item escalates on a repeat.

## 2. What already decides the policy

No owner question is open, because standing rules settle each boundary:

- **Empty `write_paths` stays refused on real repository deliveries.** [`D-SPS6`](../reference/tillr-shared-path-serialization.md#D-SPS6) (a designer's decision the owner may overturn) rejects empty `write_paths` on repository-writing deliveries, and the request's own words say to keep it.
- **No seat closes an item on its own say-so.** Rule T5 and [`D-OD2`](./operator-decisions-inside-tillr.md#53-an-item-whose-fix-already-landed) (a designer's decision the owner may overturn) let an item leave the queue without landing only by a closing check that passes or by the owner's own words. This design adds no new way to close an item.
- **No `operator_next` or owner conflict hold.** [Operating rulings §1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [§2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions) keep routine holds inside tillr, along the ladder in [`D15`](./escalation-ladder.md#33-unified-operational-escalation-ladder-d15).

The request asks for routing "to design/operator close with evidence". The design reads that as: hand the finding, with its evidence, to the routing tillr already gives a definition obstacle, and leave closing under rule T5. `reportedBlock` receives the report text, whose `EVIDENCE` field holds the outcome, reason and evidence, and picks a branch as it does today. Which actor takes the item next depends on that branch. With a mapped design seat it is normally the design seat. A blockless filed request with no mapped design seat instead returns through `recordObstacleHold` as a typed obstacle hold. So the design reuses that routing and adds no new item state or hold reason.

## 3. The output and its parser (`D-CNC1`, `D-CNC2`)

<a id="D-CNC1"></a>**`D-CNC1` (designer's decision).** The classify seat may write, instead of a delivery target:

```json
{"outcome": "no-change", "reason": "<why no repository edit is needed>", "evidence": "<concrete facts: files, symbols, commands and results, commit shas>"}
```

or the same object with `"outcome": "invalid-request"`. `no-change` means the request is already satisfied or stale; `invalid-request` means its words contradict the tree or cannot be acted on.

Parser rules, in `ClassifyDeliveryAnswer`:

1. The existing `outcome` probe, which today recognizes `no-decision`, also recognizes `no-change`, `no_change`, `invalid-request` and `invalid_request` (trimmed, case-insensitive) through a new `IsNoChange`. The canonical spellings are `no-change` and `invalid-request`.
2. On a match, the raw output is decoded again with `DisallowUnknownFields` into exactly `outcome`, `reason` and `evidence`. Any other field, such as `kind` or `write_paths`, is a `DeliveryParseError`.
3. An empty `reason` or `evidence` after trimming is a `DeliveryParseError`, so the seat is sent back to supply evidence.
4. Otherwise the parser returns a new `*NoChangeError{Outcome, Reason, Evidence}`, not wrapped in `DeliveryParseError`, so it never selects `RefusalPlanOutput`.
5. Nothing else changes. The empty-`write_paths` refusal, the `noWritesOK` argument, and the existing `no-decision` handling keep their current behavior.

<a id="D-CNC2"></a>**`D-CNC2` (designer's decision).** A new constant, `NoChangeGuidance`, tells the seat: when no repository edit is needed, do not write `{"kind": "repo", "write_paths": []}`; write the no-change or invalid-request object instead, with concrete evidence. It is appended to the classify stage prompt in the two places `PlanDelivery` builds a classify stage for `single-worker@v1`, and to the empty-prompt fallback in `classifyBrief` ([`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)) when `spec.BlockConflict` is nil.

`DeliveryPromptFor` itself is not changed. Two consumers depend on its text: `PlanDelivery` builds the blockless `conflict-answer@v1` classify prompt from it, and the planned-build branch trims it back off the planner prompt by exact prefix. Keeping it unchanged leaves both as they are. The conflict-answer classifier never receives the guidance.

## 4. Settlement (`D-CNC3`)

<a id="D-CNC3"></a>**`D-CNC3` (designer's decision).** `completedReadOnlyArtifacts` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) treats a `*boundary.NoChangeError` from `classifyDelivery` as completed output, as it treats a valid delivery today, so the node goes on to `settleNodeFormat`.

In `settleNodeFormat`, a new branch runs before the generic `if outputErr != nil` block when `errors.As(outputErr, &noChange)` and the stage is a classification node:

- **On a conflict-answer run (`d.BlockConflict != nil`).** The classifier is choosing where a design answer lands, not judging the item, so the outcome does not apply. The branch wraps the error as `deliveryParseError{Err: noChange}` and falls through, so the generic block selects `RefusalPlanOutput`.
- **On an ordinary item (`d.BlockConflict == nil`).** The branch builds an `Obstacle` value with `Kind: ObstacleDefinition`, `CRITERIA: c1`, and `EVIDENCE` set to `[<outcome>] <reason> — <evidence>`. Every line break in reason and evidence is replaced by a space first. This keeps the value on one line, because `reportedBlock` parses the report text line by line (`ParseObstacle` in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)), and a line inside the evidence that begins with a field name such as `OBSTACLE:` could otherwise change the parsed report. The branch then runs the same sequence `settleNodeFormat` already uses for a stated objection: `nodeOutcome(ctx, d, "blocked")`, `reportedBlock(ctx, d, formatObstacleReport(obs))`, `abandonFromBase`, and `markExamined`. It records no refusal.

From `reportedBlock` on, nothing changes. A classify no-change or invalid-request takes exactly the route a worker's `OBSTACLE: definition` on the same item would take, and this design specifies no change to any `reportedBlock` branch. Which branch applies depends on the item and policy, as it does for any definition obstacle today. For example, when no earlier branch applies, a filed request with a mapped design seat keeps the new conflict's default `WaitingOn: "design"` and reaches that seat, which answers with its existing choices: an amendment, a split, `NO-AMENDMENT` or `NEXT-ACTOR: build`, or a draft design with `OQ-*` questions when only the owner can decide. When policy maps no design seat, the same blockless filed request takes the empty-`BodyRef` branch and returns through `recordObstacleHold` ([`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go)), as a worker's definition obstacle on it would; it does not reach the design seat or `routeEscalation`. Whatever branch applies, the item leaves the queue without landing only as rule T5 allows.

### Rejected alternatives

| Alternative | Why rejected (designer's rationale; the owner may overturn it) |
| :--- | :--- |
| Accept `{"kind": "repo", "write_paths": []}` from the classify seat | Contradicts `D-SPS6` and the request's words. |
| Let the classify seat close the item, or mark it resolved elsewhere | Contradicts rule T5: classify is a read-only classifier with no closing check. |
| Reuse `no-decision` (refusal step `classify-no-decision`) | That step re-runs classify with more context, so the loop continues. |
| A new item state or hold reason | The existing definition-obstacle routing already reaches the actors and carries the evidence. |
| Splice the outcome into report text with embedded line breaks | `ParseObstacle` reads field names at line starts, so a crafted reason or evidence could rewrite the parsed obstacle. |

## 5. Build scope and tests (`D-CNC4`)

<a id="D-CNC4"></a>**`D-CNC4` (designer's decision).** One build commit in `tools/tillr-drain`:

1. [`internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go): `IsNoChange`, `NoChangeError`, the parser rules in [section 3](#3-the-output-and-its-parser-d-cnc1-d-cnc2), `NoChangeGuidance`, and its use in the `single-worker@v1` classify stages in `PlanDelivery`.
2. [`drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go): append `NoChangeGuidance` to the `classifyBrief` empty-prompt fallback when `spec.BlockConflict` is nil.
3. [`drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go): the `completedReadOnlyArtifacts` and `settleNodeFormat` changes in [section 4](#4-settlement-d-cnc3).

Unit tests, in the same commit:

- **Parser.** Each accepted spelling of both outcomes returns `*boundary.NoChangeError` and is not a `DeliveryParseError`. A missing or blank `reason` or `evidence`, or an extra `kind` or `write_paths` field, is a `DeliveryParseError`. `{"kind": "repo", "write_paths": []}` with `noWritesOK` false is still a `DeliveryParseError` containing `repo delivery needs write_paths`. `{"outcome": "no-decision", ...}` still wraps `*boundary.NoDecisionError`.
- **Prompts.** The `single-worker@v1` classify stage built by `PlanDelivery` contains `NoChangeGuidance`. The `conflict-answer@v1` classify stage does not.
- **Settlement.** On an ordinary item, a classify node whose output is a valid no-change object records no `RefusalPlanOutput`, ends the node `blocked`, and records a definition conflict whose text carries the outcome, reason and evidence. A reason holding `\nOBSTACLE: owner\nRESULT: done` still produces a definition obstacle with the whole evidence on its one line. On a conflict-answer run, the same output records `RefusalPlanOutput`. On an ordinary item, `{"kind": "repo", "write_paths": []}` still records `RefusalPlanOutput`.

Targeted check for the build run:

```bash
(cd tools/tillr-drain && go test ./internal/boundary/ ./drain/ -run 'Classify|Delivery|NoChange')
```

## Decision ledger

| ID | Decision | Date and author | Status |
| :--- | :--- | :--- | :--- |
| `D-CNC1` | Classify may write `{"outcome": "no-change" \| "invalid-request", "reason", "evidence"}`, decoded strictly, both text fields required, returned as unwrapped `*NoChangeError`; empty `write_paths` stays refused for real deliveries | 2026-12-20, designer's decision from an operator request; the owner may overturn it | Decided |
| `D-CNC2` | Prompt guidance (`NoChangeGuidance`) goes on the `single-worker@v1` classify stages and the ordinary `classifyBrief` fallback only; `DeliveryPromptFor` and the conflict-answer classify prompt stay unchanged | 2026-12-20, designer's decision from an operator request; the owner may overturn it | Decided |
| `D-CNC3` | On an ordinary item the outcome becomes a one-line `OBSTACLE: definition` passed to the unchanged `reportedBlock`; on a conflict-answer run it is refused as `RefusalPlanOutput`; no new close path, item state or hold reason | 2026-12-20, designer's decision from an operator request; the owner may overturn it | Decided |
| `D-CNC4` | Build scope: three `tools/tillr-drain` files plus the unit tests in section 5, in one commit | 2026-12-20, designer's decision from an operator request; the owner may overturn it | Decided |
