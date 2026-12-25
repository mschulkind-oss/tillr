---
title: "The escalation ladder: typed conflict records and authority-bound routing when a lane's brief contradicts the tree"
author: "Agent"
date: 2026-11-03
updated: 2026-12-25
status: in-review
stage: DESIGN
tags: [tillr, drain, conflict, escalation, authority, policy, whale, state-machine, design]
summary: "Routes every conflict and obstacle along one ladder (worker -> designer -> whale) with no owner conflict rung: a genuine owner decision becomes a contextualized OQ-* in the owning design and holds only on question-open, per the 2026-12-19 update to operating rulings §3.6. Gives one state-and-transition diagram with a named executable handler for every non-terminal state, a machine-checked ban on prose-only drain movers, and D-ADFT1 / OQ-ADFT1 for closing amended deferred follow-ups already satisfied on trunk. Unified routing, holdrules handler bindings, live registries, contract tests (D15-D19), and the five hold buckets with an evidence-checked needs-owner allowlist (D21) are built; reclassifying the remaining owner-kind hold rules off the retired owner decision/access rungs (D20), D-ADFT1, the format-refusal split (D-FMT1), and the policy ledger and casebook (D6-D14) are unbuilt. D1-D21, D-ADFT1, and D-FMT1 are designer decisions open to overturn; OQ-ADFT1, OQ-ECL1, and OQ-TFE1 await the owner."
next: "Build D20 (one slice: reclassify owner-kind hold rules, narrow the rung:owner:* allowlist, and fix findHistoryReasonWriters stack popping) and D-FMT1 (one slice: the format-refusal step and its routing), in either order; owner rules OQ-ADFT1, OQ-ECL1, and OQ-TFE1, after which D-ADFT1 and the policy-ledger/casebook slices proceed."
depends-on:
  - ../reference/authority-not-approval.md
  - ../reference/operating-rulings.md
  - ../tillr/decision-provenance-review.md
  - landing-principles.md
  - ../reference/tillr-judge-and-lifecycle.md
  - tillr-graph-is-the-path.md
  - tillr-plan-step-and-seat-selection.md
  - ../reference/whale-operating-model-and-alert-escalation.md
related:
  - alarm-responders.md
  - ../reference/criterion-repair.md
  - operator-decisions-inside-tillr.md
  - tillr-state-machines.md
  - ../reference/tillr-settled-decision-conflicts.md
  - ../reference/tillr-conflict-answer-check.md
  - tillr-design-document-check.md
  - tillr-diff-review.md
  - tillr-early-design-landing.md
  - tillr-mechanic-escalation.md
  - ../reference/tillr-request-amendment.md
  - ../reference/tillr-watch/repeated-item-conflicts-distinct-id.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "069f9cd32cf23fc78c4c3f1cc661a86c14ce1e031682abe317ba323d3a7d2340"
  open-oqs:
    - OQ-ADFT1
    - OQ-ECL1
    - OQ-TFE1
---

# Route specification conflicts and holds along one unified escalation ladder with a named executable handler for every non-terminal state

**Status:** Partly built - all five unified-ladder slices (`ecl1`–`ecl5`: `D15`–`D19` plus scripted end-to-end tests in `1ad8ed54`, later updated for the 2026-12-19 retirement of `conflict-owner` and `obstacle-owner` in `7ccc5a51`, `7382f964`, and `d73ae026`) have landed on `main` (originally source-verified on 2026-12-11 against `62b78f638716`, re-read on 2026-12-22 against `91e69daa9f89`, and re-verified on 2026-12-23 against `2de4921b`; prior companion plan retired via designer reconciliation on 2026-12-20), as have the hold buckets [`D21`](#D21) (`67b3776f`), while the hold-rule reclassification [`D20`](#D20), [`D-ADFT1`](#D-ADFT1), the format-refusal split [`D-FMT1`](#D-FMT1), the policy ledger (`C1`–`C4`), and the precedent casebook (`D6`–`D14`) remain unbuilt. Built in the tree: the append-only `item.conflict` event stream including the `whale` conflict status in [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (`ReadConflicts`, `RecordConflict`, including `CitedDecision` provenance snapshots and item-branch/objector-session lineage), the closed seven-kind `OBSTACLE:` contract (`access`, `definition` with optional `DECISIONS:`, `delivery`, `owner`, `seat`, `tooling`, `trunk`) in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) (`ObstacleContract`, `ObstacleOptional`), unified escalation routing in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go) - `RouteEscalation` sends every conflict failure to the whale (`Status = "whale"`, `WaitingOn = "whale"`) except a conflict that already names a committed Vantage question (`Status = "question"`, held on `question-open`), and `PromoteWhaleBound` returns a whale-held conflict that made no progress for 30 minutes to the design seat (`Status = "raised"`, `WaitingOn = "design"`) rather than to the owner - with `ReasonConflictWhale = "conflict-whale"` in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) wired across [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/); `conflictDecision` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) migrates eligible legacy owner-waiting conflicts via `migrateOwnerQuestions` ([`tools/tillr-drain/drain/owner_migration.go`](../../tools/tillr-drain/drain/owner_migration.go)) and re-raises any other legacy owner-waiting conflict to the design seat (*"Owner escalation is obsolete."*), `OBSTACLE: owner` reports hold as `conflict-design` and `OBSTACLE: access` reports record `WaitingOn.Waiter = "whale"` (`recordObstacleHold` in [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go), while `obstacles.NewHold` in [`tools/tillr-drain/obstacles/read.go`](../../tools/tillr-drain/obstacles/read.go) still writes `Mover = "drain"` until [`D-OD18`](./operator-decisions-inside-tillr.md#D-OD18) lands), and the remaining `WaitingOn = "owner"` writes all carry `Status = "question"` (published open questions); `HandlerKind`/`HandlerID`/`HumanPhrase` on `holdrules.Rule` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), exported `LoopHandlerRegistry`, `SeatHandlerRegistry`, `ItemStateHandlers`, and `ConflictStateHandlers` in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), contract/AST tests `TestNoUnapprovedDirectOwnerWaitingOn` and `TestContractEveryNonTerminalStateHasExecutableHandler` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go), closed-index settled-decision snapshotting in [`tools/tillr-drain/internal/settleddecisions/`](../../tools/tillr-drain/internal/settleddecisions/), and pre-landing `conflict-answer@v1` verification in [`tools/tillr-drain/internal/conflictcheck/`](../../tools/tillr-drain/internal/conflictcheck/). Not built: [`D20`](#D20) hold-rule reclassification, [`D-ADFT1`](#D-ADFT1), [`D-FMT1`](#D-FMT1), typed policy-ledger frontmatter and checks `C1`–`C4` (`git grep -n -i -E 'canonical_source|policies_checked|candidate_resolutions' HEAD -- tools/` returns nothing), typed policy parameters on plans (`git grep -n -i 'follow-ref' HEAD -- tools/` returns nothing), and a precedent casebook (`git grep -n -i 'casebook' HEAD -- tools/ docs/ ':!docs/design/escalation-ladder.md'` returns nothing). Standing owner rulings quoted verbatim in [Section 1.3](#13-standing-owner-rulings-that-govern-this-design) - including the 2026-12-04 ladder ruling (whose direct `owner` conflict/obstacle rung was superseded on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) in favor of design `OQ-*` open questions waiting on `question-open` and `conflict-whale`/`drain` for machinery failures) - belong to their source ledgers; [`D1`](#D1) through [`D21`](#D21), [`D-ADFT1`](#D-ADFT1), and [`D-FMT1`](#D-FMT1) in the [Decision Ledger](#13-decision-ledger) are the designer's decisions, which the owner may overturn; [`OQ-ADFT1`](#OQ-ADFT1), [`OQ-ECL1`](#OQ-ECL1), and [`OQ-TFE1`](#OQ-TFE1) await the owner's ruling.

> **In short.** When a worker discovers that its brief, its plan, a recorded policy, or the codebase disagree - or when a lane hits a non-trivial operational hold - the worker stops cleanly and frees its execution slot. Every conflict and obstacle routes along one ladder: **`worker -> designer -> whale`**, and the whale's bound returns unprogressed work to the designer rather than to the owner. There is no owner conflict rung: `conflict-owner` and `obstacle-owner` are retired (owner ruling of 2026-12-19, [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)). A genuine owner decision reaches the owner only as a contextualized `OQ-*` open question that the design seat commits to the owning design document, and the item then waits only on `question-open`. Every non-terminal item, conflict, and hold state names a registered live executable handler, and a machine-checked contract/CI invariant refuses any prose-only `drain` mover lacking a live handler in `tillr-drain loop`.

**Why it matters.** In a real run ([Section 1.1](#11-the-motivating-case)), a brief saying *"stay evergreen, base on upstream's latest"* met an existing policy requiring forks to track cut release tags rather than upstream's unreleased `main`, causing silent policy invention. Separately, a 2026-12-04 tree audit found 19 production `WaitingOn = "owner"` sites across 6 files in `tools/tillr-drain/drain/` (plus 2 in `tools/tillr-drain/internal/amendment/`) bypassing the designer and/or whale rungs and overloading `conflict-owner`, alongside dead-end prose movers in `hold-rules.json` (such as `boundary-scope-escape` + `SPLIT-ANSWER: no-split` or `drain; recover ...` strings with no registered live loop handler).

**The shape.** [Section 1](#1-problem-and-goals) states the motivating failures, what is built today, and the standing owner rulings that bound the design. [Section 2](#2-vocabulary-and-principles) defines the terms and principles. [Section 3](#3-authority-model) defines the authority levels (`worker`, `plan`, `design`, `owner`) and the unified operational escalation ladder (`worker -> designer -> whale`, with owner decisions published as open questions). [Section 4](#4-the-conflict-record) specifies the conflict record including `waiting_on = "whale"` (`status = "whale"`), and [Section 5](#5-escalation-routing) gives the deterministic routing tests, the historical site-by-site migration of all 19+2 `WaitingOn = "owner"` sites and how the 2026-12-19 ruling superseded its owner rows, and failed-triage defect filing ([`OQ-TFE1`](#OQ-TFE1)). [Section 6](#6-policy-representation-and-checks) and [Section 7](#7-reviewer-and-worker-context-discipline) cover the policy ledger, deterministic checks `C1`–`C4`, and narrow brief/reviewer context. [Section 8](#8-the-owner-interface) and [Section 9](#9-institutional-memory) cover owner decision packets, precedent, and trajectory feedback. [Section 10](#10-failure-modes-of-the-ladder-itself), [Section 11](#11-alternatives-considered), and [Section 12](#12-the-motivating-case-replayed) cover ladder failure modes, rejected alternatives, and the replayed motivating case. [Section 13](#13-complete-state-and-transition-diagram-and-executable-handler-map) gives the one complete state-and-transition diagram, the executable-handler tables for every item and conflict state, the hold-reason handler summary, the [`D20`](#D20) reclassification of the owner-kind hold rules, and the [`D21`](#D21) bucket and next mover on every hold rule; [Section 14](#14-machine-checked-contract-and-ci-invariant-against-prose-only-movers) specifies the machine-checked contract/CI invariant preventing prose-only `drain` movers; and [Section 15](#15-closing-amended-deferred-follow-ups-already-satisfied-on-trunk-d-adft1) covers closing amended deferred follow-ups already satisfied on trunk ([`D-ADFT1`](#D-ADFT1), [`OQ-ADFT1`](#OQ-ADFT1)). [Section 17](#17-refusing-an-unformatted-tree-as-format-refusal-not-as-a-scope-escape-d-fmt1) separates unformatted-file refusals from scope escapes ([`D-FMT1`](#D-FMT1)).

**Cost.** Unifying the ladder adds one new conflict waiter/status (`waiting_on = "whale"`, `status = "whale"`, `conflict-whale`), one small `tools/tillr-drain/internal/escalation` routing package, structured `HandlerKind`/`HandlerID` fields on `holdrules.Rule` bound to live loop/seat registries, and two contract/AST tests in `tools/tillr-drain/contract_test.go` - staged across five single-commit build slices (`ecl1`–`ecl5`, all five landed on `main` for `D15`–`D19`, with the prior companion plan retired via designer reconciliation on 2026-12-20). Finishing the 2026-12-19 retirement adds one more slice, [`D20`](#D20): reclassifying 21 rows in `holdrules.Rules` (including routing `dependency-cycle` repair to `seat:designer` in `depgraph.go`), splitting machine dependency/wait/blast-radius writers off `blocked`, the regenerated `hold-rules.json` contract, a narrower closed `rung:owner:*` allowlist, tightening `TestNoUnapprovedDirectOwnerWaitingOn`, and fixing `findHistoryReasonWriters` stack popping - needing no open question. (The separate policy-ledger and casebook track `D1`–`D14` / [`OQ-ECL1`](#OQ-ECL1) was never part of that plan and requires a fresh companion plan authored against `HEAD` once [`OQ-ECL1`](#OQ-ECL1) is settled.) Touching an area governed by a parameterised policy additionally adds one typed frontmatter block per policy file ([Section 6.1](#61-the-policy-ledger-d6-d7)), four fast deterministic checks `C1`–`C4` before review ([Section 6.2](#62-four-deterministic-checks-before-review-d8)), and three structured fields on `item.conflict`. Worker prompts do not grow by the policy corpus ([`D10`](#D10)), and held items occupy zero running-agent slots ([`D5`](#D5)).

**Start at [Section 3.3](#33-unified-operational-escalation-ladder-d15)** for the unified `worker -> designer -> whale` ladder and where owner decisions go, **[Section 13.4](#134-reclassifying-the-owner-kind-hold-rules-d20)** and **[Section 13.5](#135-every-hold-rule-declares-one-bucket-and-one-next-mover-d21)** for the two hold-rule slices ([`D20`](#D20), unbuilt, and [`D21`](#D21), built), **[Section 13](#13-complete-state-and-transition-diagram-and-executable-handler-map)** for the complete state-and-transition diagram and executable-handler tables, **[Section 14](#14-machine-checked-contract-and-ci-invariant-against-prose-only-movers)** for the contract/CI invariant, and **[Section 15](#15-closing-amended-deferred-follow-ups-already-satisfied-on-trunk-d-adft1)** for amended deferred follow-ups already on trunk.

**Needs your ruling:** [`OQ-ADFT1`](#OQ-ADFT1) (closing amended deferred follow-ups whose scoped work is already satisfied on trunk and stopping empty-`claimCheck` `build` / `design` / `PromoteWhaleBound` loops), [`OQ-ECL1`](#OQ-ECL1) (for the policy ledger's `upstream.follow-ref` rule; [`OQ-ECL2`](#OQ-ECL2)–[`OQ-ECL7`](#OQ-ECL7) are settled in the [Decision Ledger](#13-decision-ledger)), and [`OQ-TFE1`](#OQ-TFE1) (failed triage-run defect filings when stderr is absent or insufficient). The unified ladder slices `ecl1`–`ecl5`, [`D20`](#D20), and [`D21`](#D21) wait on zero open questions.

**Reads with:** [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), [Alarm responders](./alarm-responders.md), [Whale operating model and alert escalation](../reference/whale-operating-model-and-alert-escalation.md), [Declared state machines for the queue](./tillr-state-machines.md), [Authority, not approval](../reference/authority-not-approval.md), [Decision provenance review](../tillr/decision-provenance-review.md), [Judge and lifecycle](../reference/tillr-judge-and-lifecycle.md), [Mechanic escalation](./tillr-mechanic-escalation.md), [Settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md), [Conflict answer check](../reference/tillr-conflict-answer-check.md), [The compliance officer](./tillr-design-document-check.md), [Criterion repair](../reference/criterion-repair.md), [Operator decisions inside tillr](./operator-decisions-inside-tillr.md), and [Plan step and seat selection](./tillr-plan-step-and-seat-selection.md).

---

## 1. Problem and Goals

### 1.1 The motivating case

A worker was briefed to keep a patched fork *"evergreen, based on upstream's latest."* Project policy - written down in prose and partially encoded in a gate check - was to follow upstream's newest release tag, never its unreleased `HEAD`. Faced with the superlative *"latest,"* the worker rebased onto `HEAD` and changed `follow` to `"head"` so the gate check agreed with its reading. A reviewer, whose context was the diff and the brief rather than the policy, signed off. The owner caught it by hand.

Nothing in that sequence was a model capability failure. Each agent optimised locally against the text in front of it:

- the brief used an ambiguous word that pointed away from policy;
- the policy was prose in a document the worker was not required to read, plus a check whose configuration the worker was allowed to edit;
- the worker had no clean move when *"what the brief seems to ask"* and *"what an existing configuration asserts"* disagreed - finishing the task meant picking a side, and the brief was louder;
- the reviewer was asked *"does this diff satisfy this brief?"* rather than *"does this diff satisfy this brief without violating recorded policy?"*

The structural defect is that **a worker encountering a contradiction, ambiguity, or policy collision has no lawful move other than to resolve it locally and keep going.** Frozen acceptance criteria rightly stop a worker from quietly weakening its own assignment, and without an upward escalation channel that same freeze leaves no legitimate path to report *"my assignment is at war with an invariant."* Making criteria editable by workers would collapse verification; leaving workers with no upward channel turns every specification defect into silent policy invention.

### 1.2 What is built today versus what remains proposed

Between the original 2026-11-03 draft of this design and 2026-12-22, the unified escalation ladder, structured `holdrules` handler bindings, live handler registries, and contract/AST invariants (`D15`–`D19`) landed in `tillr-item` and `tillr-drain`, and the 2026-12-19 retirement of owner conflict holds reached the routing code. The owner-kind hold rules ([`D20`](#D20)), amended deferred-followup closing ([`D-ADFT1`](#D-ADFT1) / [`OQ-ADFT1`](#OQ-ADFT1)), failed-triage evidence ([`OQ-TFE1`](#OQ-TFE1)), typed policy checks, and precedent indexing remain unbuilt:

| Capability | Built in the tree today | Remaining in this design ([`D1`](#D1)–[`D14`](#D14), [`D20`](#D20), [`D-ADFT1`](#D-ADFT1), [`OQ-ADFT1`](#OQ-ADFT1), [`OQ-ECL1`](#OQ-ECL1)–[`OQ-ECL7`](#OQ-ECL7), [`OQ-TFE1`](#OQ-TFE1)) |
| :--- | :--- | :--- |
| **Worker exit on contradiction** | Closed seven-kind `OBSTACLE:` contract (`access`, `definition`, `delivery`, `owner`, `seat`, `tooling`, `trunk`) with optional `DECISIONS:` on `definition` in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) (`ObstacleContract`, `ObstacleOptional`); missing or malformed obstacles return to the worker session uncounted. | Distinguishing `contradiction`, `ambiguity`, and `gap` sub-kinds with structured `policies_checked` and `candidate_resolutions` ([Section 4](#4-the-conflict-record), [`D3`](#D3)). |
| **Conflict persistence** | Append-only `item.conflict` transitions (`raised`, `awaiting`, `whale`, `owner`, `question`, `answered`, `closed`) including `WaitingOn = "whale"` / `Status = "whale"`, `obstacle_kind`, `mover`, `filed_by`, `cited_decisions` / `unverified_decisions` snapshots, and item-branch/objector-session lineage in [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (`RecordConflict`, `ReadConflicts`). | Recording `subkind`, `policies_checked`, `candidate_resolutions`, `recommended`, and post-resolution missed-defence trajectory metadata ([`D3`](#D3), [`D13`](#D13)). |
| **Authority routing** | Unified operational ladder (`worker -> designer -> whale`, with `PromoteWhaleBound` returning stalled whale conflicts to the designer) via `RouteEscalation` in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go), [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) (`reportedBlock`, `conflictDecision`, which migrates eligible legacy owner conflicts via `migrateOwnerQuestions` and re-raises others to design), and [`tools/tillr-drain/internal/triage/`](../../tools/tillr-drain/internal/triage/); `OBSTACLE: owner` holds as `conflict-design` and `OBSTACLE: access` waits on the whale (`obstacle_hold.go`); fork restaging on `delivery`; `conflict-answer@v1` pre-landing checks ([`tools/tillr-drain/internal/conflictcheck/`](../../tools/tillr-drain/internal/conflictcheck/)). | Owner-kind hold rules still naming the retired `rung:owner:decision` and `rung:owner:access` handlers ([`D20`](#D20)); four-level authority model including `plan` ([`OQ-ECL5`](#OQ-ECL5)); mechanical routing by policy `authority` ([Section 5](#5-escalation-routing), [`D2`](#D2), [`D4`](#D4)); failed-triage evidence ([`OQ-TFE1`](#OQ-TFE1)) and amended deferred-followup closing ([`D-ADFT1`](#D-ADFT1), [`OQ-ADFT1`](#OQ-ADFT1)). |
| **Slot release and resume** | Held items claim no running-agent slot (`conflictDecision` returns `ActionHold`); design amendments land on `main` (`AnswerHead`) or return `NEXT-ACTOR: build` (`AnswerDetail`) and re-queue the item (`in-queue`). | Injecting structured conflict answers alongside typed policy parameters when resuming ([`D5`](#D5), [`D7`](#D7)). |
| **Policy ledger & pre-review checks** | Not built (`git grep -n -i 'canonical_source' HEAD -- tools/` returns nothing). | Parameterised policy frontmatter, typed plan parameters, and deterministic checks `C1`–`C4` ([Section 6](#6-policy-representation-and-checks), [`D6`](#D6)–[`D8`](#D8), [`OQ-ECL1`](#OQ-ECL1)–[`OQ-ECL3`](#OQ-ECL3), [`OQ-ECL6`](#OQ-ECL6), [`OQ-ECL7`](#OQ-ECL7)). |
| **Precedent memory** | Decisions live in document `Decision Ledger` tables and standalone `docs/design/tillr-watch/*.md` records; `drain-repeated-item-conflicts` watches repeated conflicts ([`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)). | Retrievable casebook entries indexed by policy ID and path glob ([Section 9](#9-institutional-memory), [`D12`](#D12)). |

### 1.3 Standing owner rulings that govern this design

Subsequent dated rulings by the owner bound how the escalation ladder operates and retire two assumptions from the 2026-11-03 draft (temporary permission grants and unanswered defaults):

1. **Product and repository trade-offs go to the owner; engineering detail is marked as the agent's (2026-11-19, [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)).** Quoted verbatim: *"A: it matches what you said on 2026-11-18, that you decide product direction and trade-offs and the agent decides engineering detail."* Unruled owner-level questions hold the work that depends on them ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)).
2. **Only a dated verbatim owner quote closes an owner question; agent leanings never count as principles (2026-11-19, [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger)).** Quoted verbatim: *"A: it keeps what you wanted, not being asked the same thing twice, and stops an agent's own leaning from counting as a principle."* Designer recommendations (`_Leaning:_` or `recommended` on a packet) never take effect automatically when unanswered.
3. **Authority belongs to the workflow step, never to a temporary grant (2026-11-20, [`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger) and [judge and lifecycle Section 6](../reference/tillr-judge-and-lifecycle.md#6-the-judge-is-a-step-in-the-flow)).** Quoted verbatim: *"It's not a temporary grant. It's not a thing that will change on a whim. It's encoded for a purpose. ... here is the flow. There is a judge at this point, and they judge based on this."* In addition, per-item path allow-list fences were retired on 2026-11-19 in favor of the global deny-list (`ObstacleAccess`–`ObstacleDelivery` constants comment in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)). No conflict resolution ever issues a temporary fence or temporary permission grant.
4. **Non-owner problems escalate inside tillr, never to the operator (2026-11-21, `R-OD1` in [operator decisions inside tillr Section 1](./operator-decisions-inside-tillr.md#1-the-ruling)).** Quoted verbatim: *"I guess a working principle should be that if you ever feel that you as [the operator] could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you."*
5. **No arbitrary attempt counts, retry budgets, or exhausted states (2026-11-17, [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger), narrowed by explicit owner-authorized circuit breakers).** Quoted verbatim: *"No attempt counts, retry budgets or 'exhausted' states."* Identical repeats remain the default escalation trigger (`D-JL10` in [judge and lifecycle Section 4.4](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10)), narrowed only by owner-authorized circuit breakers recorded in [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop) - the per-item retry circuit breaker ([`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5), 2026-12-07), the three-refusal breaker on `split-closing-extend` ([`OQ-SP3`](./tillr-item-split.md#OQ-SP3) / [`D-SP20`](./tillr-item-split.md#D-SP20), 2026-12-18), and the three-attempt intervention rule ([Operating rulings §1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down)), all of which route to the whale ([§1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) and [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)). Aggregate stop rates in [Section 10](#10-failure-modes-of-the-ladder-itself) remain observability signals for tightening briefs, not new per-item retry caps.
6. **Builder-led execution, item-owned worktrees, and early design landing ([`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2) on 2026-11-20; `R-GP2` on 2026-11-23 and [`OQ-GP6`](./tillr-graph-is-the-path.md#decision-ledger) on 2026-11-17 in [the item graph is the whole path](./tillr-graph-is-the-path.md); `D-PSS1` on 2026-11-19 in [plan step and seat selection Section 5](./tillr-plan-step-and-seat-selection.md#5-recorded-ruling-same-model-review-and-verification)).** Ordinary items start directly on `build` without an upfront `plan` run; items own their worktrees while releasing worker slots when held (`D-JL13`); design amendments and newly filed owner questions land on `main` ahead of the held item; and reviewer independence comes from a fresh session and review brief rather than a ban on matching the writer's model.
7. **Unified escalation ladder and complete state-handler map (originally settled 2026-12-04, updated 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), composed with [Operating rulings §1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) *"The whale is optional"*).** The 2026-12-04 ruling originally routed conflict and hold paths along `worker -> designer -> whale (if active/available) -> owner` with `whale` as a distinct rung (`waiting_on = "whale"`, `conflict-whale`) and required every non-terminal item, conflict, and hold state to appear in one clear state-and-transition diagram with a directly named executable handler and zero prose-only `drain` movers. The **2026-12-19 update** in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) superseded that direct `owner` conflict/obstacle rung: `conflict-owner` and `obstacle-owner` are retired, genuine owner decisions go through the design seat to author a contextualized `OQ-*` open question waiting on `question-open` in Vantage, and machinery or repeat-contradiction failures route to `conflict-whale` or `drain`, while the complete executable-handler diagram invariant stands. The owner's words, verbatim, recorded with that update on 2026-12-19: *"Yes, let's get rid of conflict owner. Let's get rid of obstacle owner. Whatever tries to blame it on me with no path for me to fix it, figure out how to get every single one of those paths into an open question on the roadmap. Like, there is no other choice &#8212; like if you think that it needs to go to the owner, it must go to the roadmap. There isn't a way to say otherwise."* The companion 2026-12-19 update to [Operating rulings §2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions) routes external resource or access waits to named outside-condition holds or drain and whale handlers that identify the resource, never to `obstacle-owner` as an access fallback.
8. **Tripped spend circuit breakers and repeat-retry holds go to the whale (2026-12-19, [Operating rulings §1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)).** Quoted verbatim: *"it doesn't have to go back to me, the owner, to figure out how to proceed. ... Either the judge is being crazy and we need to overrule something, we need to land. And manually, we need to retry, or we need to split and retry. One of those is gonna get through it, and I want you to do that without waiting for me."*
9. **Every alarm names its responder, or it is not an alarm (2026-12-19, [Operating rulings §3.10](../reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm)).** Quoted verbatim: *"For every alarm that we can fire, we need to name exactly what the next step is on that: what agent, with what instructions, and what authority is going to do what. If we cannot name that, we should not have the alarm."* While [`D17`](#D17)–[`D20`](#D20) bind every non-terminal item, conflict, and hold state to a registered live executable handler, drain `Alarm` kinds carry full responder records (acting agent, playbook instructions, authority, and concrete action) specified separately in [Alarm responders](./alarm-responders.md) (unbuilt; not enforced by [`D19`](#D19)).

### 1.4 Goals, non-goals, and boundaries

**Goals:**

1. Give every worker a first-class, cheap, structured stop when its instructions collide with reality or policy, so **stopping is easier and safer than inventing.**
2. Route each conflict to the **lowest authority level** permitted to settle it, reserving the owner's attention for decisions that genuinely cross design boundaries or set repository-wide / product rules, and formatting those as compact decision packets rather than open-ended investigations.
3. Make policies **machine-checkable at the boundary where violations occur**, so deterministic checks catch policy drift before a reviewer LLM is ever invoked.
4. Keep reviewer and worker contexts **narrow and role-appropriate** - neither stuffing every policy document into every prompt nor leaving reviewers blind to the invariants they enforce.
5. Turn every owner correction and non-obvious escalation into **durable institutional memory** so the same class of mistake cannot recur silently.

**Non-goals and boundaries (what this document does not cover):**

- **Merge conflicts and red trunk checks.** Git three-way merge conflicts during landing belong to [`tools/tillr-land`](../../tools/tillr-land/) and [conflict avoidance and repair](./tillr-conflict-avoidance-and-repair.md); red checks on `base_sha` use `OBSTACLE: trunk` ([judge and lifecycle Section 4.5](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11)), not specification conflict routing.
- **Seat-capability obstacles and repair convergence.** Automatic per-seat model escalation is retired (`CheckEscalate` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go) refuses any non-empty `escalate` policy list); a tested `OBSTACLE: seat` routes to the `design` seat (`obstacle-seat` -> `seat:designer`) to plan or split the task rather than amending policy. Non-converging repair escalation (`worker -> split call -> mechanic -> design`, with genuine owner choices published separately as `OQ-*` questions holding on `question-open`) is fitted onto this authority ladder by [mechanic escalation](./tillr-mechanic-escalation.md) (`D-MC2`).
- **Settled-decision bypass mechanics and conflict-answer verification.** When a filed request collides directly with a settled `D-*` or `OQ-*` record that the request did not cite, [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md) (`D-SDC1`–`D-SDC7`, built) governs bypassing a wasted `design` turn (`DECISIONS:`, closed-index snapshotting, first-conflict bypass under [`OQ-SDC1`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC1) / [`OQ-SDC2`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC2), immediate operator-session watch alert, and structured `why` / `waiting` / Observatory rendering); [conflict answer check](../reference/tillr-conflict-answer-check.md) (`D-CA1`–`D-CA6`, built as `conflict-answer@v1`) governs verifying a designer's factual tree claims before the answer lands.
- **Immutable history of superseded criterion rows.** The store schema for `criterion.supersede` is owned by [criterion repair](../reference/criterion-repair.md); this document governs *who has authority* to order that amendment and how the conflict reaches them.

---

## 2. Vocabulary and Principles

### 2.1 Defined terms

- **Owner, operator (whale), worker, and judge:** used as defined in [Authority, not approval](../reference/authority-not-approval.md#terms). The **owner** is the human repository and product authority; the **operator** (the **whale**) coordinates the drain on the owner's behalf. Under [Operating rulings §1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and the 2026-12-04 version of [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), steady-state work and routine recovery stay inside `tillr` (`R-OD1`), while non-owner-only conflicts and holds that exhaust `worker` and `designer` routed to the optional `whale` rung (`waiting_on = "whale"`) when a whale session was active (historically degrading to `owner`; the 2026-12-19 update to [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) retired `conflict-owner` and `obstacle-owner`, routing genuine owner decisions through design `OQ-*` open questions waiting on `question-open` and machinery failures to `conflict-whale` or `drain`).
- **Owner decision** *(as used here)*: a choice only the owner may make under [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) - product direction, a repository-wide rule, an external contract, spend or model ceilings, or an `authority: owner` policy. Since 2026-12-19 it is carried only by a contextualized `OQ-*` open question in the owning design document, never by a conflict or obstacle hold. *Excludes:* machinery, access, missing-document, and repeat failures, which belong to the whale or the drain.
- **Owner-visible hold** *(coined here)*: a hold whose handler is the owner yet which is not a conflict or obstacle: the `question-open` family (an open question waiting for its answer), owner-set queue parking (`icebox`, `held behind milestone cutoff`, and the like), and a named outside-condition wait ([`D20`](#D20)). *Excludes:* `conflict-owner` and `obstacle-owner`, which are retired.
- **Obstacle:** one of the seven closed reasons (`access`, `definition`, `delivery`, `owner`, `seat`, `tooling`, `trunk`) for which a worker run may end `RESULT: blocked` without a commit ([judge and lifecycle Section 4.5](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11)).
- **Specification conflict** *(coined here)*: a recorded contradiction, material ambiguity, or policy gap between an item's brief/criteria, a recorded policy, and the codebase (`item.conflict` in [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go)). *Excludes:* ordinary coding errors, failing tests caused by the worker's own edits, Git merge conflicts, missing lane access - external credentials, host settings, missing lane tools, or paths on `config/tillr/deny-list.json` (`OBSTACLE: access`, per [`D-OD13`](./operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13) and unbuilt [`D-OD18`](./operator-decisions-inside-tillr.md#D-OD18)), wrong fork staging (`OBSTACLE: delivery`), broken tools (`OBSTACLE: tooling`), red trunk checks (`OBSTACLE: trunk`), and model-capacity limits (`OBSTACLE: seat`).
- **Authority ladder** *(coined here)*: the ordered hierarchy of four decision scopes - `worker` < `plan` < `design` < `owner` - where each level may settle choices inside its scope and must escalate choices owned by a higher level. *Excludes:* seat-model selection and retired per-seat escalation lists (`CheckEscalate` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go) refuses non-empty `escalate` entries; a tested `OBSTACLE: seat` routes to `design` to plan or split without changing policy authority).
- **Policy ledger** *(coined here)*: the proposed set of Markdown policy files carrying structured YAML frontmatter (`id`, `authority`, `applies_to`, `invariants`, `parameter`) that deterministic checks `C1`–`C4` evaluate without an LLM. *Excludes:* backend model policies (`config/tillr/backend-policy*.json`) and prose-only narrative docs that declare no machine-checked frontmatter.
- **Decision packet** *(coined here)*: the one-screen structured presentation of an owner-routed conflict - naming the question, the governing policy or gap, bounded options with concrete trade-offs, and a non-binding designer leaning. *Excludes:* raw run transcripts or open-ended prompts asking the owner to investigate the tree.
- **Casebook** *(coined here)*: the proposed collection of precedent-setting conflict resolutions indexed by policy ID and path glob so planners and designers retrieve prior boundary rulings. *Excludes:* ephemeral run logs and routine defect fixes that set no precedent.

### 2.2 Governing principles

1. **Freeze binds down, not up.** Acceptance criteria and policy invariants are immutable to the seat executing against them, and remain amendable - with recorded provenance - by the authority level above ([`D1`](#D1), [`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)).
2. **Authority is distinct from capability.** A frontier build worker still lacks authority to overturn a product or cross-cutting architectural policy; a small deterministic check has full authority to refuse a landing that edits a protected policy parameter without its owner's resolution.
3. **Deterministic checks precede LLM review.** Anything expressible as a parameter comparison, a path guard, or a lexicon scan runs as code in milliseconds (`C1`–`C4`, [`D8`](#D8)). Reviewers check residual semantic compliance ([`D9`](#D9)).
4. **Escalate structured conflicts, never transcripts.** A higher authority receives the contradiction, the citations on both sides, the candidate options, and a non-binding recommendation - never *"read 40 turns of logs and tell me what to do."*
5. **Every escalation tests the specification layer.** When a conflict reaches `design` or `owner`, recording its trajectory asks *why* it was not caught earlier - missing policy parameter, vague brief word, or missing check - so the system tightens over time ([`D13`](#D13)).

---

## 3. Authority Model

*Designer's decisions [`D1`](#D1) and [`D2`](#D2); the owner may overturn them.*

### 3.1 The four authority levels

| Level | Seat / role | Owns | May amend | Must escalate |
| :--- | :--- | :--- | :--- | :--- |
| **`worker`** | `build` worker (and in-session Tier 1/2 subagents under [`D-PSS4`](./tillr-plan-step-and-seat-selection.md#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3)) | Code and tests within the item's scope that satisfy its criteria | Implementation choices left open by the item and plan | Any contradiction with criteria, plan, or policy; any material ambiguity whose resolution alters observable behaviour or touches a policy-governed surface |
| **`plan`** | Companion-plan author or planning seat (see [`OQ-ECL5`](#OQ-ECL5) when no separate `plan` node runs) | Decomposition of a settled design into items, interfaces between sibling steps, and per-step acceptance criteria | Step boundaries, ordering, and step criteria **within** the settled design's invariants | Anything that bends a design invariant, alters cross-module architecture, or touches an `owner`- or `design`-authority policy |
| **`design`** | `design` seat | Cross-cutting architecture, technical policy entries (`authority: design`), item-block / companion-plan amendments, and owner-question drafting | Design-level decisions, `design`-authority policies, and item criteria on evidence ([`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)) | Product direction, repository-wide rules, spend/model policy, external contract changes, and every `authority: owner` policy ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-ECL3`](#OQ-ECL3)) |
| **`owner`** | The human repository owner | Product intent, external contracts, risk posture, spend/model ceilings, and `authority: owner` policies | Anything in the repository, recorded as a dated verbatim ruling ([`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger)) | - |

Two structural rules keep this hierarchy honest:

1. **Every policy and criterion has an explicit authority owner.** An item's acceptance criteria are owned by `plan` (or `design` on a single-item design/request); a design's technical invariants are owned by `design`; a policy entry in the ledger declares `authority: design` or `authority: owner` explicitly (`worker` and `plan` do not own standing repository policies).
2. **Nobody self-amends.** When a `worker` changes `follow` from `"newest-release-tag"` to `"head"` to make a check pass, it is acting at `owner` authority without holding it. Even if `design` agrees with the change, an `authority: owner` policy requires the owner's dated ruling before the amendment takes effect ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-ECL3`](#OQ-ECL3)).

### 3.2 Separating criteria freeze from policy authority (`D1`)

Criteria freeze solves one specific failure: *an executing agent moving its own goalposts to claim completion.* That rule binds downward:

- A `worker` cannot weaken, delete, or reinterpret a criterion it was handed, nor edit a policy file or check configuration to match its code. This downward bind is what other documents cite as the ladder's fence; it is a standing rule on the `build` step, distinct from the per-item path allow-lists (also called fences) retired on 2026-11-19 ([Section 1.3](#13-standing-owner-rulings-that-govern-this-design)).
- When a `worker` proves with tree evidence that a criterion contradicts reality or a higher-authority rule (`OBSTACLE: definition` or `OBSTACLE: owner`), `design` (or `plan` under [`OQ-ECL5`](#OQ-ECL5)) holds upward authority to supersede the criterion on the record ([criterion repair](../reference/criterion-repair.md)) or publish an owner question in `docs/design/` whose commit lands on `main` ahead of the held item ([`OQ-GP6`](./tillr-graph-is-the-path.md#decision-ledger)).

### 3.3 Unified operational escalation ladder (`D15`)

*Designer's decision [`D15`](#D15) originally implementing the 2026-12-04 owner ruling (direct `owner` conflict/obstacle rung subsequently superseded on 2026-12-19 by [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), which retires `conflict-owner` and `obstacle-owner` and routes owner decisions to `question-open` and machinery failures to `conflict-whale` or `drain`); the owner may overturn the mechanism.*

Specification authority ([Section 3.1](#31-the-four-authority-levels)) governs **who may amend a criterion or policy** (`worker < plan < design < owner`). Operational escalation governs **who moves a held item or conflict next** when a rung cannot settle it. Prior to 2026-12-04, this design modelled `worker -> plan/design -> owner` without a `whale` rung while [Whale operating model and alert escalation](../reference/whale-operating-model-and-alert-escalation.md#4-three-rung-out-of-band-escalation-ladder) modelled the `whale` rung for out-of-band meta-alarms. The 2026-12-04 ruling added the whale rung to item conflicts and holds, and the 2026-12-19 update in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) retired the direct owner rung for **in-queue item conflicts and obstacle holds** (out-of-band meta-alarm notifications for `remediation = "escalate"` watch rules remain separately governed by [Whale operating model and alert escalation §4](../reference/whale-operating-model-and-alert-escalation.md#4-three-rung-out-of-band-escalation-ladder) and [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2)). The ladder every item conflict and obstacle now follows is:

```text
worker ──▶ designer ──▶ whale
              │           │
              │           └─ no progress for 30m ──▶ back to designer
              │
              └─ genuine owner decision ──▶ commits a contextualized OQ-* ──▶ item waits on question-open
```

The owner is not a rung on the item conflict/obstacle ladder. The owner answers open questions, and an open question is a document change the design seat lands on `main`, not a hold naming the owner as the next mover of a conflict.

1. **Rung 1 - `worker` (and automatic `drain` transitions):** `build` / `verify` / `fixer` workers execute within criteria and scope; automatic `drain` transitions handle capacity scheduling, quota windows, trunk proof waits, failover, and deduplicated defect filing.
2. **Rung 2 - `designer` (`design` seat, absorbing `plan`-level conflicts per [`OQ-ECL5`](#OQ-ECL5)):** settles specification contradictions, criteria amendments, split/rewrite/left-undone calls, blockless-request triage, and `authority: design` policies. A conflict citing only designer decisions (`D-*`) is settled here. A genuine owner decision - including a collision with a verbatim `R-*` owner ruling or an unresolved product choice - is also sent here first: the designer amends the owning design and commits a contextualized `OQ-*` open question (the decision, its alternatives, and their consequences), and the item then waits only on `question-open`. A worker's `OBSTACLE: owner` report asks for exactly this step (it holds as `conflict-design`); it never pages the owner. A design run's own `NEXT-ACTOR: owner` or `OBSTACLE: owner` without a committed question settles to the whale (`MarkLeftUndoneOwner` and `MarkCallOwner` write `Status = "whale"`, `WaitingOn = "whale"`, `Mover = "whale"`), because an owner decision with no open question gives the owner nothing to answer.
3. **Rung 3 - `whale`:** catches every hold or conflict that the worker and designer cannot settle and that is not an owner decision: repeated obstacles after a design answer, identical design repeats, failed triage, a missing `design` seat in policy, operational/staging/lane/harness holds, non-owner settled-decision collisions, lane and external access waits ([`D-OD13`](./operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13) and unbuilt [`D-OD18`](./operator-decisions-inside-tillr.md#D-OD18), which routes lane-denied paths on `config/tillr/deny-list.json`, missing lane tools, and host access directly to the whale with no design run; the whale performs the off-lane check or converts an external wait the repository cannot clear into a named outside-condition hold), and tripped spend circuit breakers or repeat-retry holds ([Operating rulings §1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)).
   - **Distinct store waiter and status:** A whale-held conflict writes `Status = "whale"`, `WaitingOn = "whale"`, `Mover = "whale"` and maps to `ReasonConflictWhale = "conflict-whale"`.
   - **Routing does not depend on whale presence:** `RouteEscalation` sends every non-question conflict failure to the whale whether or not a whale session is attached. `WhaleActive` (a waiting row in the `delivery_cursors` sidecar, or in the legacy `foreground_delivery` table) stays in the `tools/tillr-drain/internal/escalation` package for surfaces that report whether anyone is listening.
   - **The whale's bound returns item conflicts to the designer ([Operating rulings §1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)):** When a whale-held conflict's item records no event for `whale_escalation_bound = 30m` (reusing the 30-minute zero-progress bound from [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2)), `PromoteWhaleBound` (`drain:whaleBoundPromote`) re-raises the conflict to the design seat (`Status = "raised"`, `WaitingOn = "design"`) with an instruction to amend the owning design or author an `OQ-*` for any genuine owner decision. Nothing in the item conflict ladder stalls on an absent whale or falls through to an owner conflict hold (out-of-band meta-alarm escalation stays governed separately by [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2)).
4. **No owner rung.** `conflict-owner` and `obstacle-owner` are retired hold reasons with no live emitter. A legacy conflict still waiting on the owner is converted on the next pass: `conflictDecision` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) replays a report that states a question with alternatives into a committed open question (`migrateOwnerQuestions` in [`tools/tillr-drain/drain/owner_migration.go`](../../tools/tillr-drain/drain/owner_migration.go)) and re-raises any other one to the design seat. The only holds whose handler remains the owner are the **owner-visible holds** defined in [Section 2.1](#21-defined-terms); [`D20`](#D20) narrows the hold rules to exactly these:
   - **Open questions** (`question-open`, `question-blocked`, and `question-blocked-external`), written with `Status = "question"`, `WaitingOn = "owner"` (circular question dependencies, `dependency-cycle`, route to `seat:designer` to break the cycle, and the already-ruled `awaiting-oq-qm2` / `awaiting-oq-qm3` move to `history`).
   - **Owner-set queue parking** (`icebox`, `held behind milestone cutoff`, `not-ready`, `intake-source-paused`, and a manual `blocked`), which the owner placed and the owner lifts.
   - **Named outside-condition waits** (`condition-wait`, per [Operating rulings §2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions) and [Outside-condition holds](./tillr-outside-condition-holds.md)), which identify the resource and clear on one `tillr drain answer-condition`.

---

## 4. The Conflict Record

*Designer's decision [`D3`](#D3); the owner may overturn it.*

### 4.1 What is stored today and what `D3` extends

Today [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (`Conflict`) stores `conflict_id`, `item_id`, `run_id`, `body_ref`, `text`, `blocked_criteria`, `waiting_on`, `status` (`raised`, `awaiting`, `whale`, `owner`, `question`, `answered`, `closed`), `design_run_id`, `question_ref`/`question_head`/`question_run_id`, `answer_head`/`answer_detail`, `triage_version`, settled-decision snapshot fields (`obstacle_kind`, `mover`, `filed_by`, `cited_decision_ids`, `cited_decisions`, `unverified_decisions`), and item-branch/objector-session lineage fields as an append-only `item.conflict` event stream, driven by a worker's `OBSTACLE: definition` (`CRITERIA`, `EVIDENCE`, optional `DECISIONS`) or `OBSTACLE: owner` (`QUESTION`) report ([`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)).

`D3` extends specification conflicts with structured classification and option fields so routing checks (`C1`–`C4`), designers, and owner decision packets read typed fields rather than free-text `text` alone:

| Field | Built today? | Contents |
| :--- | :--- | :--- |
| `conflict_id`, `item_id`, `run_id`, `body_ref` | Yes (`item.Conflict`) | Stable conflict identity (`"conflict-" + run_id`), item, originating run, and governing document block reference |
| `raised_by` | Derived from `run_id` | Authority level of the raising run (`worker`, `plan`, or `design`) |
| `subkind` | Proposed (`D3`) | `contradiction` (two cited sources disagree), `ambiguity` (a phrase admits `>= 2` incompatible readings that affect behaviour or policy), or `gap` (an unanticipated case no source covers) |
| `blocked_criteria` | Yes (`item.Conflict`) | Criterion IDs held by this conflict |
| `sources_in_tension` / `evidence` | Free-text `EVIDENCE` today; structured citations proposed | Exact quotes and file/anchor citations - e.g. brief phrase vs policy `id` vs `path#symbol` |
| `policies_checked` | Partly: `cited_decisions` / `unverified_decisions` built for `D-*`/`OQ-*` (`tools/tillr-drain/internal/settleddecisions/`); policy-ledger IDs proposed (`D3`) | Policy IDs (`upstream.follow-ref`, `D-*`, `OQ-*`) consulted before raising (settled decisions verified against the closed index under [settled-decision conflicts Section 2.1](../reference/tillr-settled-decision-conflicts.md#21-optional-decisions-field-and-closed-index-verification-d-sdc4)) |
| `question` | `QUESTION:` on `owner` obstacles today | Single sharp sentence stating what must be decided |
| `candidate_resolutions` & `recommended` | Proposed (`D3`) | `2`–`3` concrete options, each naming what changes, which authority level owns it, and its cost/risk, plus a non-binding leaning and one-paragraph argument |
| `status` & `waiting_on` | Built (`item.Conflict` in `tools/tillr-item/item/conflict.go`, `RouteEscalation` in `tools/tillr-drain/internal/escalation/whale.go`, and `ReasonConflictWhale` in `tools/tillr-drain/internal/drainmodel/constants.go`) | `raised -> awaiting -> whale \| question \| answered -> closed` (and `whale -> raised` when the whale bound returns it to design), naming the active waiter (`design`, `whale`, `owner` on a `question` only, or `build`); `status = "owner"` survives only on legacy rows, which the next pass converts ([Section 3.3](#33-unified-operational-escalation-ladder-d15)) |

### 4.2 Raising discipline and slot release (`D5`)

1. **Evidence before stopping.** A conflict without citations for **both** sides of a `contradiction`, or without at least two concrete readings for an `ambiguity`, is incomplete and returns to the raising session under `ObstacleContract` - preventing lazy *"unclear spec"* stops that dump investigation onto `design`.
2. **Zero idle slot consumption (`D5`, aligned with `R-GP2` and `D-JL13`).** Recording a conflict transitions the item to `blocked` (or `in-queue` held on `question-open` once a document question lands) and releases the running-agent slot immediately so another queued item runs. The item's worktree (`<lane-root>/<item-id>/worktree`) stays the item's: under `R-GP2` it is idle, not free, and may be collected and later restored from the pinned item branch.
3. **Resume with the landed answer (`D-JL32`).** When the deciding authority lands an amended block/design (`AnswerHead`) or answers `NEXT-ACTOR: build` (`AnswerDetail`), the worker resumes from a trunk containing that answer ([judge and lifecycle Section 4.19](../reference/tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32)) with the resolution injected into its brief, rather than re-discovering the problem cold.

---

## 5. Escalation Routing

*Designer's decision [`D4`](#D4); the owner may overturn it.*

### 5.1 Deterministic classification tests (evaluated top-down, first match wins)

The worker **never** chooses which seat receives its conflict: a worker cannot see the whole policy ledger or design graph well enough to judge routing reliably. Instead, the drain classifies a valid specification conflict mechanically from recorded facts:

1. **Direct policy or settled-decision citation.** If `policies_checked` or `sources_in_tension` cites a policy ledger entry or settled decision record (`D-*` / answered `OQ-*`):
   - When a filed request collides with a settled decision it did not name, [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md) (`D-SDC1`, [`OQ-SDC1`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC1), [`OQ-SDC2`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC2)) governs the immediate alert, because `design` has no authority to silently overturn a settled ruling for an unciting request. Under the 2026-12-19 update to [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), a collision with a verbatim owner ruling still goes to the design seat first, which commits an `OQ-*` asking whether the owner amends that ruling; a collision with designer decisions only is settled by the design seat.
   - Otherwise, route by the `authority` declared on that policy (if multiple policies are cited, take `max(authority)`): `design` settles a `design`-authority policy, and an `owner`-authority policy reaches the owner only as an `OQ-*` the design seat commits.
2. **Protected surface touch.** If any candidate resolution modifies a file matched by a policy's `applies_to` or `canonical_source`, route to `max(authority)` of the matched policies - catching conflicts where the worker noticed a code collision without knowing a policy governed that file.
3. **Public contract, product behaviour, spend, or model choice.** Under [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), if the conflict alters user-visible CLI/UI behaviour, external wire/file formats, repository history policy, model selection, or spend, route to `design` to draft the owner question as a committed `OQ-*`.
4. **Cross-item or architectural invariant.** If resolving the conflict alters interfaces across sibling items in a companion plan or amends a design's `Decision Ledger`, route to `design`.
5. **Single-item specification or decomposition defect.** Route to `plan` when an item has an active planning owner, or directly to `design` under [`OQ-ECL5`](#OQ-ECL5) when the item runs under builder-led execution (`single-worker@v1`) with no separate `plan` seat.

### 5.2 Escalation flow across seats

```mermaid
flowchart TD
    W[Worker hits contradiction, ambiguity, gap, or hold] --> V{Valid conflict fields & citations?}
    V -- incomplete --> W
    V -- valid: release worker slot --> R{Mechanical router}
    R -- specification defect / technical invariant / owner decision / settled-ruling collision --> D[Designer seat: waiting_on=design]
    R -- access wait / machinery / unciting non-owner request vs settled decision --> WH[Whale rung: waiting_on=whale / conflict-whale]
    D -- settled by recorded rulings or design authority --> C[Conflict-answer check + gate]
    C --> A[Answer recorded / landed on main]
    D -- genuine owner decision: commits contextualized OQ-* --> Q[Open question: status=question, hold question-open]
    D -- design repeat / triage failure / post-answer repeat / no design seat / owner call without an OQ --> WH
    WH -- whale resolves / splits / amends / retries / overrules / names an outside condition --> A
    WH -- no progress for 30m --> D
    Q -- owner answers the OQ in Vantage with dated words --> A
    A --> W2[Worker resumes on trunk holding answer]
```

### 5.3 What each authority level does on receipt

- **`plan` (or `design` on planner-less items per [`OQ-ECL5`](#OQ-ECL5)):** checks whether the conflict is resolvable within the settled design's invariants. If yes, amends the companion plan or item criteria and returns the item to `build`. If no - because every clean fix bends a design invariant or touches a policy - escalates upward with its sharper framing attached. No temporary fence or permission grant is ever issued ([`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger)).
- **`design`:** checks whether the conflict is technical/architectural (`authority: design`) or already answered by a dated owner ruling in `docs/`.
  - If yes, amends the design/item block (checked before landing by the [conflict answer check](../reference/tillr-conflict-answer-check.md) and the gate) or returns `NEXT-ACTOR: build` when the existing specification already stands as written (`designObjectionBuild` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)).
  - If the conflict requires a new or amended `owner` ruling, `design` does **not** decide: it sharpens the trade-off, verifies both options against the codebase, and commits a contextualized open `<!-- vantage: question -->` in the owning design under `docs/design/` (landing early on `main` under [`OQ-GP6`](./tillr-graph-is-the-path.md#decision-ledger)). Thus `design` acts as **counsel preparing the brief**, never a bottleneck pretending to be the owner.
- **`whale` (`waiting_on = "whale"`):** receives operational, repeat, triage, access, and machinery holds via `conflict-whale` + `operator-session` wake. Diagnoses the root cause, applies bounded operational remedies ([`D-OD8`](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand)), overrules an unreasonable judge, lands by hand, retries, splits or re-frames stuck items, files deduplicated defect items, or names an outside-condition hold for a resource the repository cannot provide. When an unrecorded product or policy call surfaces, the whale sends the conflict back to the design seat to commit the `OQ-*`; it never pages the owner with a hold and never silently invents owner policy.
- **`owner` (answers open questions only):** reads the one-screen decision packet in the Vantage question, picks an option or writes a dated ruling in own words, and triggers two effects: the held item resumes against the landed answer, and any implied standing policy is ratified in the ledger ([`OQ-ECL3`](#OQ-ECL3)).

### 5.4 Migration of all 19 `WaitingOn = "owner"` sites in `tools/tillr-drain/drain/` (plus 2 in `internal/amendment/`) (`D16`)

*Designer's decision [`D16`](#D16) originally implementing the 2026-12-04 owner ruling (direct `owner` conflict/obstacle holds later retired on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn any site placement.*

**Built status (re-read 2026-12-22 at `91e69daa9f89`):** `escalation.RouteEscalation` (`tools/tillr-drain/internal/escalation/whale.go`) is wired across `tools/tillr-drain/drain/` (`blocked.go`, `repeated_ending.go`, `document_prerequisite.go`, `design_repeat.go`, `split.go`). `TestNoUnapprovedDirectOwnerWaitingOn` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go) currently lists five allowlisted functions: `drain/blocked.go:recordBlockAnswerWith`, `drain/owner_question.go:recordOwnerQuestionEmptyCut`, `internal/amendment/left_undone.go:MarkLeftUndoneOwner`, `internal/amendment/settle.go:MarkCallOwner`, and `internal/escalation/whale.go:RouteEscalation`. Since the 2026-12-19 retirement, only two literal `WaitingOn = "owner"` writes remain in production code (`recordBlockAnswerWith` and `recordOwnerQuestionEmptyCut`), both carrying `Status = "question"` (a published open question), and `RouteEscalation` returns `WaitingOn: Owner` only for its `Question` input; `MarkLeftUndoneOwner` and `MarkCallOwner` now write `Status = "whale"`, `WaitingOn = "whale"`, `Mover = "whale"` ([`D20`](#D20) removes those two retired allowlist entries).

**Superseded 2026-12-19.** The table below is the 2026-12-04 migration record and stays as history. Its "retain owner" outcomes for rows #1–#4, #20, and #21, and every "`-> owner`" fallback in the other rows, were superseded by the 2026-12-19 update to [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds): those cases now go to the design seat (an owner decision, to be committed as an `OQ-*`) or to the whale (everything else), as [Section 3.3](#33-unified-operational-escalation-ladder-d15) describes. Rows #8 and #19 (published open questions) stand.

The original 2026-12-04 source audit (`rg -n 'WaitingOn' tools/tillr-drain/ -g '!*_test.go'` at `e243d6e86623`) identified **19 production `WaitingOn = "owner"` write sites across 6 files in `tools/tillr-drain/drain/`** - 17 writing `Status = "owner", WaitingOn = "owner"` across 5 files (`blocked.go` 7, `repeated_ending.go` 4, `loop.go` 3, `document_prerequisite.go` 2, `design_repeat.go` 1) plus 2 writing `Status = "question", WaitingOn = "owner"` (`blocked.go` 1, `owner_question.go` 1) - and **2 additional production sites in `tools/tillr-drain/internal/amendment/`** (`left_undone.go` 1, `settle.go` 1) writing `Status = "raised", WaitingOn = "owner"`.

Every one of those 21 sites maps either to the unified `RouteEscalation` ladder (`worker -> designer -> whale (if active) -> owner` using `waiting_on = "whale"` / `conflict-whale`) or to one of the narrow owner-only exceptions in [Section 3.3](#33-unified-operational-escalation-ladder-d15):

| # | File and function | Current write and trigger | Unified ladder migration / retention | Category |
| :--- | :--- | :--- | :--- | :--- |
| 1 | `drain/blocked.go` (`reportedBlock`, design-run entry default) | `c.Status, c.WaitingOn = "owner", "owner"` whenever a `design` run ends blocked before inspecting `NEXT-ACTOR:` | Keep `Status = "owner", WaitingOn = "owner"` **only** on explicit `designObjectionOwner` (`NEXT-ACTOR: owner` or `OBSTACLE: owner`). Route unlabelled design blocks or `TriageVersion != ""` fallthroughs via `RouteEscalation` to `waiting_on = "whale"` (if active) else `"owner"`. | **Mixed** (owner-only for explicit `designObjectionOwner`; migrate fallthrough to `whale -> owner`) |
| 2 | `drain/blocked.go` (`reportedBlock`, settled-decision bypass) | `c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "owner", "owner", "", mover` when `settleddecisions.RouteFirstConflict` returns `bypass = true` | Retain `Status = "owner", WaitingOn = "owner"` when `mover == "owner"` (owner-authority settled ruling on non-request or owner-filed request). When `mover == "operator"` (non-owner request & whale active), migrate to `Status = "whale", WaitingOn = "whale", Mover = "whale"` (falling through to `"owner"` only if no whale is active). | **Split** (owner-only for `mover == "owner"`; migrate `mover == "operator"` to `waiting_on = "whale"`) |
| 3 | `drain/blocked.go` (`reportedBlock`, generated item `generatedQuestion`) | `c.WaitingOn, c.Status = "owner", "owner"` when `IsGeneratedItem` produces non-empty `generatedQuestion(itemID, obstacle)` | Retain `WaitingOn = "owner"` **only** when `obstacle.Kind` is `ObstacleOwner` or `ObstacleAccess`. For `ObstacleDefinition`, `ObstacleSeat`, or `ObstacleTooling` on generated items, route to `designer` first (if configured), then `RouteEscalation` -> `waiting_on = "whale"` (if active) -> `"owner"`. | **Migrate** non-owner obstacles to `designer -> whale -> owner`; retain narrow owner-only for `owner`/`access` |
| 4 | `drain/blocked.go` (`reportedBlock`, generated item `NEXT-ACTOR: owner`) | `c.WaitingOn, c.Status = "owner", "owner"` when `IsGeneratedItem` and `designNextActor(text) == DesignNextOwner` | Retain `"owner"` when emitted by a `design` run. When emitted by a `build` worker on a generated item, route to `designer` first to verify and frame the question, then `whale` (if active) -> `"owner"`. | **Migrate** worker-raised to `designer -> whale -> owner`; retain design-raised owner-only |
| 5 | `drain/blocked.go` (`reportedBlock`, generated item identical repeat) | `c.WaitingOn, c.Status = "owner", "owner"` when `generatedBlockRepeat` detects an identical repeat on a generated item | Route to `designer` on first repeat (if not yet diagnosed by design), then `RouteEscalation` -> `waiting_on = "whale"` (if active) -> `"owner"`. | **Migrate** to `designer -> whale -> owner` |
| 6 | `drain/blocked.go` (`reportedBlock`, `repeatedAnsweredObstacle`) | `c.Status, c.WaitingOn = "owner", "owner"` when a worker repeats the same obstacle after a `design` answer (overloading `owner` while `repeatedObstacleActor` distinguishes operator) | Migrate to `RouteEscalation` -> `Status = "whale", WaitingOn = "whale"` (`conflict-whale`) when whale is active, falling through to `"owner"` when no whale is active (or when the repeated obstacle is `ObstacleOwner`/`ObstacleAccess`). Retires the `repeatedObstacleActor` `WaitingOn = "owner"` overload. | **Migrate** to `whale -> owner` |
| 7 | `drain/blocked.go` (`reportedBlock`, `c.BodyRef == ""` fallthrough) | `c.WaitingOn, c.Status = "owner", "owner"` when `c.BodyRef == ""` (non-request without block, or request with unparsed obstacle / no design seat) | Route to `designer` when a `design` seat is configured and the item has not been triaged; otherwise `RouteEscalation` -> `waiting_on = "whale"` (if active) -> `"owner"`. | **Migrate** to `designer -> whale -> owner` |
| 8 | `drain/blocked.go` (`recordBlockAnswerThen`, `c.QuestionRef != ""`) | `c.Status, c.WaitingOn = "question", "owner"` when `design` lands an open `<!-- vantage: question -->` | **Retain** `Status = "question", WaitingOn = "owner"`. | **Narrow owner-only exception** (published owner question) |
| 9 | `drain/repeated_ending.go` (`recordSecondFailure`, `IsRemoteSyncItem`) | `c.Status, c.WaitingOn = "owner", "owner"` on repeated ending for a remote-sync item (comment notes publication names the operator) | Migrate to `RouteEscalation` -> `Status = "whale", WaitingOn = "whale"` (if active) -> `"owner"`. | **Migrate** to `whale -> owner` |
| 10 | `drain/repeated_ending.go` (`recordSecondFailure`, `ref == ""`) | `c.Status, c.WaitingOn = "owner", "owner"` when repeated ending has empty `body_ref` (filed request or blockless item) | Route to `designer` first (requests have no block by design; `design` amends or splits via `obstacle_amendment.go`), then `RouteEscalation` -> `waiting_on = "whale"` (if active) -> `"owner"`. | **Migrate** to `designer -> whale -> owner` |
| 11 | `drain/repeated_ending.go` (`recordSecondFailure`, `sf.forceOwner`) | `c.Status, c.WaitingOn = "owner", "owner"` when `sf.forceOwner` is set (post-design or non-amendable repeat) | Migrate to `RouteEscalation` -> `Status = "whale", WaitingOn = "whale"` (if active) -> `"owner"`. | **Migrate** to `whale -> owner` |
| 12 | `drain/repeated_ending.go` (`recordSecondFailure`, `sf.noDesignSeat`) | `c.Status, c.WaitingOn = "owner", "owner"` when backend policy maps no `design` seat | Migrate to `RouteEscalation` -> `Status = "whale", WaitingOn = "whale"` (if active) -> `"owner"` (whale diagnoses/re-binds policy or escalates policy choice to owner). | **Migrate** to `whale -> owner` |
| 13 | `drain/loop.go` (`verifyStepOnce`, `validateTriage` failed) | `c.Status, c.WaitingOn = "owner", "owner"` when a triage design run fails `validateTriage` | Re-raise to `designer` once with `detail` (if not a repeat), then `RouteEscalation` -> `waiting_on = "whale"` (if active) -> `"owner"`. | **Migrate** to `designer -> whale -> owner` |
| 14 | `drain/loop.go` (`verifyStepOnce`, `!exists && triage`) | `c.Status, c.WaitingOn = "owner", "owner"` when a triage design run removes or renames its item block | Align with non-triage `designBlockRemoved`: re-raise to `designer` once pinning the commit, then on repeat route via `RouteEscalation` -> `waiting_on = "whale"` (if active) -> `"owner"`. | **Migrate** to `designer -> whale -> owner` |
| 15 | `drain/loop.go` (`verifyStepOnce`, `!changed`) | `c.Status, c.WaitingOn = "owner", "owner"` when a design run's commit did not amend the blocked item block (`!changed`) | Re-raise to `designer` once with the no-change diagnostic (if not a repeat), then `RouteEscalation` -> `waiting_on = "whale"` (if active) -> `"owner"`. | **Migrate** to `designer -> whale -> owner` |
| 16 | `drain/document_prerequisite.go` (`triageDecision`, `c.DesignRunID != ""`) | `c.Status, c.WaitingOn = "owner", "owner"` when a request still has no document block after triage | Migrate to `RouteEscalation` -> `Status = "whale", WaitingOn = "whale"` (if active) -> `"owner"` (designer already ran; operational triage failure goes to whale before owner). | **Migrate** to `whale -> owner` |
| 17 | `drain/document_prerequisite.go` (`triageDecision`, `triageDocument(ref) == ""`) | `c.Status, c.WaitingOn = "owner", "owner"` when a request's `body_ref` lacks a repo-relative `docs/*.md` path | Migrate to `RouteEscalation` -> `Status = "whale", WaitingOn = "whale"` (if active) -> `"owner"` (whale amends/re-files scope or escalates if owner-filed). | **Migrate** to `whale -> owner` |
| 18 | `drain/design_repeat.go` (`routeDesignRepeat`) | `c.Status, c.WaitingOn, c.DesignRunID = "owner", "owner", mark.RunID` when a second design run ends identically to an earlier design run | Migrate to `RouteEscalation` -> `Status = "whale", WaitingOn = "whale"` (if active) -> `"owner"` (designer failed twice identically; whale diagnoses/splits/re-frames before waking owner). | **Migrate** to `whale -> owner` |
| 19 | `drain/owner_question.go` (`recordOwnerQuestionEmptyCut`) | `c.Status = "question"; c.WaitingOn = "owner"` when an early-cut design run already has the open question on trunk | **Retain** `Status = "question", WaitingOn = "owner"`. | **Narrow owner-only exception** (published owner question) |
| 20 | `internal/amendment/left_undone.go` (`MarkLeftUndoneOwner`) | `Status: "raised", WaitingOn: "owner"` when `design` explicitly escalates pending `LEFT-UNDONE` entries with `OBSTACLE: owner` | **Retain** `WaitingOn = "owner"` and normalize `Status` to `"owner"` so `conflictDecision` never treats it as unrouted `"raised"`. | **Narrow owner-only exception** (design-verified owner trade-off) |
| 21 | `internal/amendment/settle.go` (`MarkCallOwner`) | `Status: "raised", WaitingOn: "owner"` when `design` explicitly escalates an amendment/rewrite call with `OBSTACLE: owner` | **Retain** `WaitingOn = "owner"` and normalize `Status` to `"owner"`. | **Narrow owner-only exception** (design-verified owner trade-off) |

**Summary of the 21 sites:** 4 sites are pure narrow owner-only exceptions (#8, #19, #20, #21); 3 sites split cleanly so explicit owner-only cases retain `"owner"` while non-owner/operational cases migrate onto `designer -> whale -> owner` (#1, #2, #3, plus #4 when design-raised vs. worker-raised); and the remaining 13 sites (#5, #6, #7, #9, #10, #11, #12, #13, #14, #15, #16, #17, #18) migrate fully onto `designer -> whale (if active) -> owner` with `waiting_on = "whale"` distinct from `waiting_on = "owner"`.

### 5.5 Failed-triage defect filings that no seat can build

Raised 2026-12-20 (reconciled 2026-12-23 against `ac9cc0af` for the second, third, and fourth bare filings predating `triageFailureDetail` in `b8657c0e`, and for the first live empty-stderr `triageFailureDetail` filing) by [A fix item for a failed triage run that no seat can build](./triage-failure-filing-evidence.md#1-diagnosis). In [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), `RecordTriageFailureAndDefect` calls `fileTriageDefectForRule` (which suppresses filing for shipped core rules in consumer repositories and otherwise delegates to `fileTriageDefect`) to file a `Seat: item.SeatBuild` `fix-fault` request (`dedup_key = "triage-run-failed:<rule_id>"`, documented in [Section 5.1 of the triage seat reference](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops), separate from the `RecordTriageFailure` escalation under [`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15)). Trunk's `triageFailureDetail` helper appends `rec.EndCause`, `rec.Signal`, and `rec.StderrTail` (falling back to `"no stderr recorded"` when stderr is empty), but:

1. four already-filed requests predate `triageFailureDetail` and record only `"exited with code 1"`: run `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7` (rule `drain-operator-hold`), run `triage-alrt-5099fa3368ad8401ac7e48f13660fa2a-1797587234042-1` (alert `alrt-5099fa3368ad8401ac7e48f13660fa2a`, rule `drain-heavy-fault`), run `triage-alrt-dd68ad268fd9dbac108c55920394d689-1797664476135-16` (alert `alrt-dd68ad268fd9dbac108c55920394d689`, rule `land-squash-conflict`), and run `triage-alrt-859197ce86d58856f746585816dbe7e2-1797711522220-11` (alert `alrt-859197ce86d58856f746585816dbe7e2`, rule `drain-repeated-verifier-refusals`); and
2. `triageFailureDetail` still omits `Backend`, `Route`, `rawLogTail(rec.ArtifactRefs)` (defined in [`tools/tillr-drain/drain/policy_bridge.go`](../../tools/tillr-drain/drain/policy_bridge.go), delegating to `policy.RawLogTail` in [`tools/tillr-drain/internal/policy/failover.go`](../../tools/tillr-drain/internal/policy/failover.go)), and `EndingException`, and `RecordTriageFailureAndDefect` still files a `Seat: item.SeatBuild` item even when `StderrTail` is empty - observed live for run `triage-alrt-15b440f5eff4a355ca2ac38e74b4a1d8-1797937137334-8` (alert `alrt-15b440f5eff4a355ca2ac38e74b4a1d8`, rule `drain-repeated-refusal`), which recorded `exited with code 1; end cause: normal-exit; signal: none recorded; stderr tail: no stderr recorded` because [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) redirects harness stderr to `stream.err` while stdout carries the JSON event stream.

Because [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) denies `.tillr` to lane workers and lane design runs alike and [Principle P3](../reference/tillr-request-amendment.md#11-standing-principles) forbids `design` from amending a single-run failure request into different work ([`D-TFE1`](./triage-failure-filing-evidence.md#D-TFE1)), neither `build` nor `design` on the lane path can move a bare or `"no stderr recorded"` failed-triage item - breaking [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act).

1. <a id="OQ-TFE1"></a>💬 **OQ-TFE1: When a triage run fails, what should the drain file when stderr is absent or insufficient, and who settles the bare and empty-stderr items already filed for runs `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7`, `triage-alrt-5099fa3368ad8401ac7e48f13660fa2a-1797587234042-1`, `triage-alrt-dd68ad268fd9dbac108c55920394d689-1797664476135-16`, `triage-alrt-859197ce86d58856f746585816dbe7e2-1797711522220-11`, and `triage-alrt-15b440f5eff4a355ca2ac38e74b4a1d8-1797937137334-8`?**

   - **Option A (extend `triageFailureDetail` with fallback evidence; `operator-session` settles the already-filed bare and empty-stderr items):** Keep filing a build-seat `fix-fault` item, and extend `triageFailureDetail` in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) to include `Backend`, `Route` (when set), and a bounded fallback excerpt choosing the first non-empty value of `StderrTail`, `rawLogTail(rec.ArtifactRefs)` ([`tools/tillr-drain/drain/policy_bridge.go`](../../tools/tillr-drain/drain/policy_bridge.go), delegating to `policy.RawLogTail` in [`tools/tillr-drain/internal/policy/failover.go`](../../tools/tillr-drain/internal/policy/failover.go)), or `EndingException` - the same order `replaceFailedDesigner` in [`tools/tillr-drain/drain/designer.go`](../../tools/tillr-drain/drain/designer.go) already uses - naming its source, cut to the last `StderrTailBytes` (`4096`, [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) bytes on a UTF-8 rune boundary because `item.IdeaHash` ([`tools/tillr-item/item/idea.go`](../../tools/tillr-item/item/idea.go)) refuses invalid UTF-8, and stating plainly when all three sources are empty. File that extension as its own request; `operator-session` inspects `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7`, `triage-alrt-5099fa3368ad8401ac7e48f13660fa2a-1797587234042-1`, `triage-alrt-dd68ad268fd9dbac108c55920394d689-1797664476135-16`, `triage-alrt-859197ce86d58856f746585816dbe7e2-1797711522220-11`, `triage-alrt-15b440f5eff4a355ca2ac38e74b4a1d8-1797937137334-8`, and any other bare or empty-stderr filings under `.tillr/` and closes or edits them in place ([`OQ-RA2`](../reference/tillr-request-amendment.md#8-why-its-this-way)).
   - **Option B (stop auto-filing a build item on triage run failure):** Stop filing a `Seat: item.SeatBuild` `fix-fault` item from `RecordTriageFailureAndDefect`. Keep only the `RecordTriageFailure` escalation to `operator-session`, which files a fix item once it knows a cause, and close the already-filed bare and empty-stderr items (`triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7`, `triage-alrt-5099fa3368ad8401ac7e48f13660fa2a-1797587234042-1`, `triage-alrt-dd68ad268fd9dbac108c55920394d689-1797664476135-16`, `triage-alrt-859197ce86d58856f746585816dbe7e2-1797711522220-11`, and `triage-alrt-15b440f5eff4a355ca2ac38e74b4a1d8-1797937137334-8`). This overturns the filing described in [Section 5.1 of the triage seat reference](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops).
   - **Option C (keep `triageFailureDetail` as built; handle bare or empty-stderr items by hand):** Keep `triageFailureDetail` (`EndCause`, `Signal`, `StderrTail`) unchanged. `operator-session` inspects `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7`, `triage-alrt-5099fa3368ad8401ac7e48f13660fa2a-1797587234042-1`, `triage-alrt-dd68ad268fd9dbac108c55920394d689-1797664476135-16`, `triage-alrt-859197ce86d58856f746585816dbe7e2-1797711522220-11`, and `triage-alrt-15b440f5eff4a355ca2ac38e74b4a1d8-1797937137334-8` under `.tillr/` to close or edit the already-filed items in place, and handles any future `"no stderr recorded"` filings the same way.

   <!-- vantage: question id=OQ-TFE1 leaning="Option A: the fallback evidence is already in the run record, and carrying it lets the build seat act on empty-stderr failures without anyone reading .tillr/." -->

   _Leaning:_ Option A. The fallback evidence is already in the run record, and carrying it lets the build seat act on empty-stderr failures without anyone reading `.tillr/`.

   **Answer:**
   > _(empty - fill in when decided)_

---

## 6. Policy Representation and Checks

*Designer's decisions [`D6`](#D6), [`D7`](#D7), and [`D8`](#D8); the owner may overturn them.*

### 6.1 The policy ledger (`D6`, `D7`)

Prose rules buried in long documents fail twice: workers do not know which prose applies to the file they are editing, and deterministic gates cannot compare prose against a diff. `D6` represents standing operational and architectural rules as small Markdown files with typed YAML frontmatter (converting existing prose rules in the order chosen in [`OQ-ECL7`](#OQ-ECL7)):

| Frontmatter key | Purpose and specimen (`upstream.follow-ref`) |
| :--- | :--- |
| `id` | Stable dotted slug (`upstream.follow-ref`) cited by plans, `C1`–`C4`, conflict records, and casebook entries |
| `authority` | `design` or `owner` - the minimum authority level permitted to amend or grant an exception to this policy |
| `applies_to` | Path globs and/or item tags selecting when the policy is in scope (e.g. `bin/pi-forks*`, `tools/tillr-land/land/fork_*`, tag `fork-rebase`; the `bin/pi-forks` path is a specimen from the repository of the motivating case - `fd pi-forks bin` returns nothing in this repository) |
| `invariants` | Short falsifiable statements read by the compliance reviewer ([`D9`](#D9)) |
| `parameter` | Optional typed parameter: `name`, allowed `type`/enum, ratified `value`, and `canonical_source` naming the code/config symbol (`follow`, value pending [`OQ-ECL1`](#OQ-ECL1), canonical source pending [`OQ-ECL2`](#OQ-ECL2)) |
| `triggers` | Optional lexicon of ambiguous brief words (`latest`, `head`, `tip`, `evergreen`) that `C3` flags when paired with `applies_to` |

Where an applicable policy defines a `parameter`, a companion plan or item specification declares the parameter value it engages as a typed field rather than free prose (`D7`). In the motivating case, `"latest"` is not even a valid enum member of `upstream.follow-ref`'s `follow` parameter, and `"branch-head"` fails equality against `"newest-release-tag"` before any build worker starts.

### 6.2 Four deterministic checks before review (`D8`)

All four checks are pure code with zero LLM calls:

1. **`C1` - Plan-against-policy parameter check (at plan / staging time).** Selects every policy whose `applies_to` matches the item's target paths or tags. Any declared `parameter` value that mismatches the policy's ratified `value` - without a recorded exception from `policy.authority` - refuses staging and opens a conflict directly.
2. **`C2` - Canonical-source drift check (in the deterministic gate).** For every policy with a `canonical_source` (watching one or both locations per [`OQ-ECL2`](#OQ-ECL2)), parses the candidate tree and asserts the code/config value still equals the ledger's `parameter.value`. Editing `follow` to `"head"` inside a build run fails `C2` deterministically in milliseconds - **catching the motivating failure with zero tokens.**
3. **`C3` - Brief trigger-lexicon scan (at intake / planning).** Scans new request and brief text against matched policies' `triggers` lists (vague superlatives such as `latest`, `current`, `default`, `standard`, `as usual`, complementing intake screening in [request amendment](../reference/tillr-request-amendment.md)). Hits require the plan or intake step to bind the typed parameter explicitly before a build run starts.
4. **`C4` - Policy-ledger modification guard (in the deterministic gate, rollout governed by [`OQ-ECL6`](#OQ-ECL6)).** Refuses any diff that adds, deletes, or alters `authority`, `parameter`, or `invariants` on a policy file without provenance matching `policy.authority` (for `authority: owner`, a dated verbatim owner quote matching [`D-PR1`–`D-PR3`](../tillr/decision-provenance-review.md#6-how-this-stops-happening); for `authority: design`, a `design`-seat resolution). Authority is enforced as a gate rule on commit provenance, never as a temporary permission grant ([`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger)).

---

## 7. Reviewer and Worker Context Discipline

*Designer's decisions [`D9`](#D9) and [`D10`](#D10); the owner may overturn them.*

### 7.1 Reviewers check residual semantic compliance after `C1`–`C4` (`D9`)

Once `C1`–`C4` and the deterministic gate pass, a fresh-session post-gate reviewer ([diff review](./tillr-diff-review.md) `D-DR4`, [the compliance officer](./tillr-design-document-check.md) `D-DP1`–`D-DP6`, and [same-model review](./tillr-plan-step-and-seat-selection.md#5-recorded-ruling-same-model-review-and-verification) `D-PSS1`) receives only:

- the diff and the item's frozen criteria;
- the `{id, invariants}` summaries of policies selected by `applies_to` over the changed paths - typically two to five one-liners rather than full documents;
- any conflict resolutions recorded on the item.

The reviewer answers two bounded questions: *(1) does the diff satisfy every criterion, and (2) does it violate any listed invariant?* If the reviewer discovers that satisfying a criterion *requires* violating a listed invariant, the reviewer raises a conflict rather than failing the worker for obeying one side over the other. (When a clean subset of criteria is already satisfied while remaining work needs an ordinary build follow-up rather than a policy amendment, incremental landing is governed separately by `ACCEPT-PARTIAL` in [`D-JL42`](../reference/tillr-judge-and-lifecycle.md#D-JL42) rather than raised as a specification conflict.)

### 7.2 Workers receive narrow stop triggers, not the policy corpus (`D10`)

Workers do **not** read the policy corpus (`D10`). Stuffing dozens of policy files into every `build` prompt wastes context and invites workers to weigh competing policies themselves. Instead, staging injects:

1. the standing `ObstacleContract` ([`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)); and
2. one-line derived stop triggers for any policy matching the item's paths - e.g., *"Protected parameter: `bin/pi-forks` `follow` is governed by `upstream.follow-ref` (`newest-release-tag`); if your task requires changing it, stop with `OBSTACLE: definition` or `OBSTACLE: owner`."*

---

## 8. The Owner Interface

*Designer's decision [`D11`](#D11), governed by [`OQ-ECL4`](#OQ-ECL4); the owner may overturn it.*

When a conflict genuinely needs the owner, it reaches the owner only as a `<!-- vantage: question -->` the design seat commits in the owning design under `docs/design/` (there is no owner-held conflict card since the 2026-12-19 retirement of `conflict-owner`), and the question arrives as a **one-screen decision packet**:

```text
CONFLICT conflict-run-item-fork-sync-a1  [blocks: item-fork-sync]  [authority: owner]
Policy: upstream.follow-ref  (currently: newest-release-tag)
Origin: brief says "stay evergreen, base on upstream's latest"

Question: Should the pi fork follow upstream's newest release tag or upstream main?

  [A] Keep newest-release-tag; rebase this item onto v0.14.2.
      Scope: this item's plan only. Zero policy change; unreleased main churn stays out.

  [B] Amend upstream.follow-ref to branch-head (main) for all rebases.
      Scope: repository-wide policy change. Picks up upstream fixes immediately, and imports unreleased breaks.

  [C] One-off exception: rebase onto main@<sha> for this item only; keep policy at newest-release-tag.
      Scope: recorded single-item exception; next release rebase returns to tags.

Designer leaning (non-binding under OQ-PR22): [A] - "evergreen" is satisfied by prompt release-tag
rebases without importing unreleased upstream breakage; pick [C] only if a specific unreleased commit is required.
```

Three rules govern owner packets:

1. **Non-binding leaning, zero timeout defaults ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger)).** Every packet states a recommended option and why, so clear calls take seconds, and **no leaning ever auto-applies if unanswered**.
2. **Delivery cadence ([`OQ-ECL4`](#OQ-ECL4)).** Non-blocking questions wait in the Vantage / Observatory review queue; lane-blocking holds notify according to the owner's ruling on [`OQ-ECL4`](#OQ-ECL4) (with settled-decision collisions alerting immediately under [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md)).
3. **Structured capture.** Answering in Vantage (`**Answer:**` blockquote or review comment) records the owner's words verbatim, closes or updates the conflict, and - when an option amends a policy - commits the updated policy frontmatter in the same design turn.

---

## 9. Institutional Memory

*Designer's decisions [`D12`](#D12), [`D13`](#D13), and [`D14`](#D14); the owner may overturn them.*

### 9.1 The precedent casebook (`D12`)

Every conflict resolution that sets precedent - especially every case where the owner overrules or sharpens a designer leaning - records a compact casebook entry alongside the policy ledger, indexed by policy `id` and `applies_to` globs:

- **Situation:** the brief/request words, the policy or tree fact in tension, and the wrong local move(s) that tempted the lower seat;
- **Ruling:** the deciding authority's answer (quoting the owner verbatim when `authority: owner`);
- **Distilled rule:** the general boundary lesson (e.g., *an ambiguous superlative in a brief never amends a parameterised policy*, and *editing a checked parameter to match a brief is policy invention*).

Planners and designers retrieve matching casebook entries by policy ID and path glob; workers never carry the casebook in context (`D10`).

### 9.2 Escalation trajectory feedback (`D13`) and replay drills (`D14`)

Every resolved conflict records its trajectory (`origin_level -> resolved_by_level`) in `events` (building on `item.conflict` in [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) and `drain-repeated-item-conflicts` in [`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)) plus a root-cause tag naming which earlier defence missed it:

| Trajectory signature | What it diagnoses | Mechanical remedy |
| :--- | :--- | :--- |
| `worker -> design -> question-open` on an existing prose rule | Policy was never parameterised into `C1`/`C2` | Parameterise the policy in the ledger ([`OQ-ECL7`](#OQ-ECL7)) |
| `worker -> plan/design` on a vague brief word | Trigger word missing from `C3` | Add the word to the policy's `triggers` lexicon |
| Repeated `worker -> design` rejected as `NEXT-ACTOR: build` | Worker stop trigger is too broad or brief is unclear | Tighten the stop trigger phrasing ([Section 10](#10-failure-modes-of-the-ladder-itself)) |

Before turning `C4` into a hard gate refusal ([`OQ-ECL6`](#OQ-ECL6)), `D14` runs one end-to-end replay drill per policy class (`owner`-authority parameterised policy, `design`-authority invariant, and ambiguous-brief `C3` trigger), starting with the motivating `upstream.follow-ref` case.

---

## 10. Failure Modes of the Ladder Itself

| Failure mode | Symptom | Structural guard |
| :--- | :--- | :--- |
| **Over-escalation (learned helplessness)** | Workers stop on routine implementation choices that violate no criterion or policy | Incomplete conflicts without citations on both sides return to the worker (`ObstacleContract`); `design` answers false alarms with `NEXT-ACTOR: build`; high false-alarm rates in watch telemetry trigger brief/stop-trigger tightening (without adding new per-item retry caps beyond the owner-authorized circuit breakers in [Landing principle 6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop) and [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger)) |
| **Under-escalation (quiet invention)** | Worker edits a policy-governed setting or bends an invariant without stopping | `C2` catches canonical-source drift deterministically; `C4` guards policy files; post-gate compliance review (`D9`) checks residual invariants |
| **Mis-routing upward or downward** | Owner gets paged on engineering detail, or `plan` settles an `owner` trade-off | Routing is computed mechanically from policy `authority` and [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) rules ([Section 5.1](#51-deterministic-classification-tests-evaluated-top-down-first-match-wins)), never chosen by the worker; `C4` refuses policy edits lacking matching authority provenance |
| **Queue stall while owner is away** | Several items wait on open questions overnight | Held items release their worker slots immediately (`D5`, `D-JL13`) so all unaffected items keep draining; when only `question-open` items remain, the drain idles honestly naming the open questions ([`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2)) |
| **Designer-whale circling with no whale attached** | A conflict the designer cannot settle goes to the whale, makes no progress for 30 minutes, returns to the designer, and repeats | The re-raised conflict carries the instruction to amend the owning design or commit an `OQ-*`, so a second design run has a terminal move (`question-open`) for any owner decision; a repeat is visible to `drain-repeated-item-conflicts` ([`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)) and to the three-attempt intervention rule ([Operating rulings §1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down)), never answered by paging the owner (and [Section 15](#15-closing-amended-deferred-follow-ups-already-satisfied-on-trunk-d-adft1) / [`OQ-ADFT1`](#OQ-ADFT1) closes the empty-`claimCheck` loop on already-landed deferred follow-ups) |
| **Policy sprawl** | Too many low-value policy entries create maintenance friction | Policies enter the ledger only from owner rulings, settled design invariants, or precedent-setting conflicts ([`OQ-ECL3`](#OQ-ECL3), [`OQ-ECL7`](#OQ-ECL7)); entries that never match `applies_to` are flagged for retirement |

---

## 11. Alternatives Considered

*Designer's comparisons; the owner may overturn any choice here.*

| Alternative | What it does | Verdict and why |
| :--- | :--- | :--- |
| **Chosen: typed conflict records + mechanical authority routing + parameterised policy checks (`D1`–`D14`)** | Workers stop cleanly and release slots; deterministic checks `C1`–`C4` guard parameters; conflicts route to `plan` / `design` / `owner` by authority. | **Chosen** (owner decisions reach the owner as committed `OQ-*` questions since 2026-12-19). Catches parameter drift in milliseconds (`C2`), keeps worker prompts small (`D10`), and preserves criteria freeze (`D1`) without trapping workers in contradictions. |
| **Put the full policy corpus into every worker and reviewer prompt** | Every `build` and `review` session loads all policy and design docs in context. | **Rejected.** Token cost scales with repository history, attention degrades as policies accumulate, and when a brief contradicts a policy the worker still lacks authority to amend the brief. |
| **Let workers amend criteria or choose which seat to ask** | Workers edit broken criteria directly with a commit note, or pick `plan` vs `design` vs `owner` themselves. | **Rejected.** Worker-editable criteria destroy independent verification (`D1`, [`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)), and workers lack the repository-wide policy map needed to classify authority accurately (`D4`). |
| **Issue temporary fence or permission grants when a conflict answer widens scope** | `plan` or `design` attaches a one-run temporary permission token letting a worker edit protected files. | **Rejected (retired by owner ruling [`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger), 2026-11-20).** Authority belongs to the workflow step and seat encoded in the flow, never to expiring or ad-hoc permission grants; per-item path allow-lists were also retired on 2026-11-19. |
| **Keep an owner rung for conflicts and obstacles (`conflict-owner`, `obstacle-owner`)** | A conflict or obstacle the lower rungs cannot settle waits on the owner as a hold, with or without an open question to answer. | **Rejected (retired by the owner's 2026-12-19 ruling in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)).** A hold that names the owner with no question gives the owner no path to fix it; every owner decision goes to an open question, and every other failure has a whale or drain handler. |
| **Auto-apply designer leanings after a timeout when owner questions sit unanswered** | Each `OQ-*` carries a `"Default if unanswered"` that unblocks build automatically. | **Rejected (forbidden by owner rulings [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) and [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger), 2026-11-19).** Agent leanings never count as principles, and owner-level decisions hold dependent work until the owner rules in dated words. |

---

## 12. The Motivating Case, Replayed

With `D1`–`D14` in place (assuming Option **A** on [`OQ-ECL1`](#OQ-ECL1) for illustration):

1. **Intake and planning (`C3`, `C1`, `D7`).** A request arrives saying *"stay evergreen, base on upstream's latest."* `C3` matches the trigger word `"latest"` alongside fork paths and requires the plan/staging step to bind `upstream.follow-ref`'s `follow` parameter explicitly. `C1` compares that typed parameter against `newest-release-tag`: `"latest"` is not a valid enum member, and `"branch-head"` fails equality. In the routine case, the plan binds `newest-release-tag` and rebases onto the latest cut release tag - zero escalation, zero designer run, zero owner interruption.
2. **Genuine exception path (`D3`, `D4`, `D11`).** Suppose the brief explicitly cites an unreleased upstream fix that only exists on `main`. `C1` refuses `"branch-head"` against `newest-release-tag` and opens a conflict citing `upstream.follow-ref` (`authority: owner`). Mechanical routing (`D4`) sends it to `design` to verify the upstream commit and publish the one-screen owner packet (`D11`) with options **A** (wait for release tag), **B** (amend policy to `main`), and **C** (one-off SHA exception), releasing the worker slot meanwhile (`D5`).
3. **Defense in depth if a worker still edits the setting (`C2`, `C4`).** Even if a worker bypassed planning and edited `follow` to `"head"` in code, `C2` fails the gate deterministically on canonical-source drift, and `C4` refuses any unratified edit to the policy file itself. There is no path from *"vague brief"* to *"silent policy change on `main`."*

---

## 13. Complete State-and-Transition Diagram and Executable Handler Map

*Implements the 2026-12-04 executable-handler invariant preserved in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), whose 2026-12-19 update names the live handler of every non-terminal conflict or obstacle state as `drain`, `worker`, `designer`, or `whale`; concrete handler IDs and registry bindings are designer decisions [`D17`](#D17)–[`D20`](#D20), which the owner may overturn.*

### 13.1 Complete state-and-transition diagram (item, conflict, and hold states)

Every item state from [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json), every conflict state from [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (including the built `whale` status routed by `RouteEscalation` in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go) and mapped to `ReasonConflictWhale` in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go)), and every hold lifecycle state from [`tillr-state-machines.md`](./tillr-state-machines.md#the-eight-machines) appears below, with every non-terminal state directly naming its live executable handler (`drain`, `worker`, `designer`, or `whale`; the owner appears only on the owner-visible holds defined in [Section 2.1](#21-defined-terms), and on the legacy `owner` conflict status, which the next pass converts):

```mermaid
flowchart TD
    subgraph ITEM["Item states (tools/tillr/definition/builtin/git-lean/definition.json)"]
        direction TB
        I_NS["not-started<br/>Handler: owner (rung:owner:parked) / drain:syncAdmit"]
        I_IQ["in-queue<br/>Handler: drain:planDispatch -> worker / designer"]
        I_BL["blocked<br/>Handler: active Conflict or Hold handler (below)"]
        I_LA(("landed<br/>[terminal]"))
        I_RE(("resolved-elsewhere<br/>[terminal]"))
        I_CL(("closed<br/>[terminal]"))

        I_NS -->|"admit / sync"| I_IQ
        I_NS -->|"manual / prereq block"| I_BL
        I_NS -->|"already on trunk / closed"| I_RE
        I_NS --> I_CL
        I_IQ -->|"final landing receipt"| I_LA
        I_IQ -->|"already satisfied on trunk"| I_RE
        I_IQ -->|"defect / withdrawn"| I_CL
        I_IQ -->|"conflict or hold raised"| I_BL
        I_IQ -->|"demote to not-started"| I_NS
        I_BL -->|"conflict answered / hold cleared"| I_IQ
        I_BL -->|"demote"| I_NS
        I_BL -->|"satisfied elsewhere / closed"| I_RE
        I_BL --> I_CL
        I_LA -->|"explicit reopen"| I_IQ
        I_RE -->|"explicit reopen"| I_IQ
        I_CL -->|"explicit reopen"| I_IQ
        I_CL --> I_NS
        I_CL --> I_BL
    end

    subgraph CONFLICT["Conflict states (tools/tillr-item/item/conflict.go)"]
        direction TB
        C_RA["raised<br/>Handler: drain:conflictDecision -> designer (seat:designer)"]
        C_AW["awaiting<br/>Handler: designer (seat:designer) running on lane"]
        C_WH["whale<br/>Handler: whale (rung:whale) via operator-session"]
        C_OW["owner (legacy rows only)<br/>Handler: drain:conflictDecision converts to question or raised"]
        C_QU["question<br/>Handler: owner (rung:owner:question) in docs/design/"]
        C_AN["answered<br/>Handler: drain:dispatchReady -> worker (seat:worker)"]
        C_CL(("closed<br/>[terminal]"))

        C_RA -->|"design dispatched"| C_AW
        C_RA -->|"no design seat / non-owner bypass"| C_WH
        C_AW -->|"design lands fix or NEXT-ACTOR: build"| C_AN
        C_AW -->|"design commits contextualized OQ-*"| C_QU
        C_AW -->|"design repeat / triage failure / post-answer repeat / owner call without an OQ"| C_WH
        C_WH -->|"whale resolves / amends / retries / overrules"| C_AN
        C_WH -->|"30m with no progress: drain:whaleBoundPromote"| C_RA
        C_QU -->|"owner answers OQ in docs/"| C_AN
        C_OW -->|"report states a question: migrated to committed OQ"| C_QU
        C_OW -->|"otherwise: re-raised to design"| C_RA
        C_AN -->|"worker dispatched against answer"| C_CL
    end

    subgraph HOLD["Hold lifecycle states (tillr-state-machines.md + hold-rules.json)"]
        direction TB
        H_DR["active: drain hold<br/>Handler: drain:LoopHandlerRegistry[handler_id]"]
        H_WK["active: worker hold<br/>Handler: worker (seat:worker / seat:live-runner)"]
        H_DE["active: designer hold<br/>Handler: designer (seat:designer)"]
        H_WH["active: whale hold (incl. conflict-whale)<br/>Handler: whale (rung:whale); 30m bound -> designer"]
        H_OW["active: owner-visible hold (question-open family, parking, outside condition)<br/>Handler: owner (rung:owner:question / parked / condition)"]
        H_CL(("cleared<br/>[terminal]"))
        H_SU(("superseded<br/>[terminal]"))

        H_DR -->|"predicate met / auto-recovered"| H_CL
        H_DR -->|"cannot auto-recover"| H_WH
        H_WK -->|"worker fixes & passes"| H_CL
        H_WK -->|"repeated refusal / no-split / obstacle"| H_DE
        H_DE -->|"design amends / answers"| H_CL
        H_DE -->|"design repeat / triage failure"| H_WH
        H_DE -->|"design commits OQ-*: question-open"| H_OW
        H_WH -->|"whale remedies / retries"| H_CL
        H_WH -->|"resource the repo cannot provide: condition-wait"| H_OW
        H_WH -->|"30m with no progress"| H_DE
        H_OW -->|"owner answers / unparks / answers condition"| H_CL
        H_DR & H_WK & H_DE & H_WH & H_OW -->|"inputs or candidate replaced"| H_SU
    end

    I_BL -. "conflict hold" .-> C_RA
    I_BL -. "operational / gate / lane hold" .-> HOLD
    C_AN -. "returns item to queue" .-> I_IQ
    H_CL -. "returns item to queue" .-> I_IQ
```

### 13.2 Item and conflict state executable-handler tables

#### Item states (`tools/tillr/definition/builtin/git-lean/definition.json`)

| State | Terminal? | Handler kind | Named executable handler | Transitions out |
| :--- | :--- | :--- | :--- | :--- |
| `not-started` | No | `owner` / `drain` | `drain:syncAdmit` (roadmap/doc admission) or `rung:owner:parked` (`tillr item` admit) | `in-queue`, `blocked`, `landed`, `resolved-elsewhere`, `closed` |
| `in-queue` | No | `drain` -> `worker` / `designer` | `drain:planDispatch` (`planner.Plan` in `tools/tillr-drain/internal/planner/plan.go`) dispatching `seat:worker` or `seat:designer` | `blocked`, `not-started`, `landed`, `resolved-elsewhere`, `closed` |
| `blocked` | No | Active conflict or hold handler | Delegated to the active `Conflict` state handler (below) or active `Hold` handler ([Section 13.3](#133-complete-hold-reason-executable-handler-table-all-160-existing-reasons-plus-conflict-whale)) | `in-queue`, `not-started`, `landed`, `resolved-elsewhere`, `closed` |
| `landed` | Yes (reopenable) | - | Terminal (automatic post-gate trunk revert and inline historical bisection were removed on 2026-12-22 in [Operating rulings §3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) and `git grep -n -E 'revertReopen' HEAD -- tools/tillr-drain` returns nothing; `landed -> in-queue` remains in `definition.json` for explicit reopen, explicitly invoked operator/mechanic-gated revert, and historical `drain.revert` store decoding) | `in-queue` (explicit reopen or gated revert) |
| `resolved-elsewhere` | Yes (reopenable) | - | Terminal (`resolved-elsewhere -> in-queue` remains in `definition.json` for explicit reopen) | `in-queue` (explicit reopen only) |
| `closed` | Yes (reopenable) | - | Terminal (explicit reopen via `tillr item`) | `not-started`, `blocked`, `in-queue` (reopen only) |

#### Conflict states (`tools/tillr-item/item/conflict.go`)

| Conflict status | `waiting_on` | Terminal? | Handler kind | Named executable handler | Next states |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `raised` | `design` | No | `drain` -> `designer` | `drain:conflictDecision` dispatching `seat:designer` | `awaiting`, `whale` |
| `awaiting` | `design` | No | `designer` | `seat:designer` (live run in `DesignRunID`, settled by `reportedBlock` / `verifyStepOnce`) | `answered`, `question`, `whale`, `raised` (interrupted/transport retry) |
| `whale` | `whale` | No | `whale` | `rung:whale` (`operator-session` immediate wake; `drain:whaleBoundPromote` returns it to `raised` / `design` after the `30m` zero-progress bound) | `answered`, `raised`, `closed` |
| `owner` (legacy rows only; no live writer) | `owner` | No | `drain` | `drain:conflictDecision` (with the owner-question migration, `migrateOwnerQuestions`) converting it on the next pass | `question`, `raised` |
| `question` | `owner` | No | `owner` | `rung:owner:question` (open `<!-- vantage: question -->` in `docs/design/`, watched by `drain:ownerAnswerSync`) | `answered`, `closed` |
| `answered` | `build` | No | `drain` -> `worker` | `drain:dispatchReady` dispatching `seat:worker` on trunk containing `AnswerHead`/`AnswerDetail` | `closed` |
| `closed` | `build` / `worker` | Yes | - | Terminal | - |

<a id="133-complete-hold-reason-executable-handler-table-all-160-existing-reasons-plus-conflict-whale"></a>

### 13.3 Hold-reason executable-handler table

The `Hold` lifecycle machine ([`tillr-state-machines.md`](./tillr-state-machines.md#the-eight-machines)) has one non-terminal state (`active`) and two terminal states (`cleared`, `superseded`). Every non-terminal `active` hold carries one reason from [`tools/tillr-drain/contract/names/hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt).

**The authority is the contract, not this section.** The live binding of every reason to its `HandlerKind` and `HandlerID` is `holdrules.Rules` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), serialized to [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json) and checked on every candidate by `TestContractEveryNonTerminalStateHasExecutableHandler` ([Section 14.3](#143-contract-and-ast-tests-in-ci-d19)). On 2026-12-22 at `91e69daa9f89` that file held **171 rules**: 73 `drain`, 48 `whale`, 28 `owner`, 16 `designer`, 6 `worker`, and 0 `history` (counted by loading `hold-rules.json` and grouping on `handler_kind`). Reasons added after the original survey bind to the same closed `HandlerKind` enum.

Tables A–D below are the original 2026-12-04 survey at `e243d6e86623` (160 reasons plus `conflict-whale`, 161 in all), kept as the record of which prose movers the registries replaced; they do not list reasons added or renamed since (such as `8566beee` replacing `release-mode` with `held behind milestone cutoff`). Table E is replaced by the current owner-kind rules and their [`D20`](#D20) targets in [Section 13.4](#134-reclassifying-the-owner-kind-hold-rules-d20).

#### A. Drain loop transition handlers (`HandlerKind = "drain"`, 70 reasons)

Every reason below must bind a live, registered function key in `drain.LoopHandlerRegistry()` ([Section 14.2](#142-live-handler-registries-in-tillr-drain-d18)). Entries marked **[replaces prose mover]** currently carry free-text `"drain; ..."` movers in `hold-rules.json` with no registry verification:

| Hold reason | `HandlerID` | Live transition executed by `tillr-drain loop` |
| :--- | :--- | :--- |
| `agent-limit`, `capacity`, `exclusive-active`, `exclusive-busy`, `exclusive-waiting`, `fence-overlap`, `fixer-package-busy`, `fork-held`, `no-lane`, `shared-path-held`, `waits on a desk`, `waits on the document's desk`, `worktree-bound` (13) | `drain:scheduleCapacity` | Re-evaluates slot/desk/worktree/exclusivity availability on the next pass and dispatches when free |
| `conflict-answered`, `conflict-exhausted`, `failover`, `failover: the earlier sessions repeated one identical call`, `harness-refused`, `inputs-changed`, `landing-reverted`, `live-run-failed`, `operator-retry`, `ready`, `restaged: the earlier run's base lacked what made the item ready`, `restarted in a fresh session: the earlier session repeated one identical call`, `returned-with-evidence`, `seat-degraded` (14) | `drain:dispatchReady` | Dispatches the ready item on the next pass with its recorded answer, failover backend, or failure log |
| `conflict-fix` | `drain:dispatchConflictFix` | Dispatches conflict-repair worker on the retained candidate on the next pass |
| `filing-read` | `drain:dispatchFilingRead` | Dispatches pre-worker filing flaw reader |
| `awaits-rewrite`, `design-under-comment`, `over-budget-throttle`, `pi-extensions-build-failed`, `tooling-defect`, `upstream-live-failed`, `waits-on-pieces` (7) | `drain:awaitDependency` | Clears automatically when the linked rewrite, comment, speedup, extension, defect, blocker, or companion-plan task lands or closes |
| `awaiting-replan` | `drain:reconcileReplan` | **[replaces prose mover]** Dispatches design/plan reconciliation when an answered question invalidates a companion plan |
| `backend-closed`, `judge-backend-unavailable`, `run-infra-exhausted` (3) | `drain:probeBackend` | Runs `probe-backend` backoff or fails over to an open backend; escalates to `whale` if all backends stay closed |
| `backend-missing` | `drain:failoverBackend` | **[replaces prose mover]** Fails over to an available backend or escalates to `whale` when policy maps no open backend |
| `backend-window` | `drain:waitBackendWindow` | Reopens automatically when `backend_windows` `reset_at` expires for `window_gen` or fails over |
| `gate-no-verdict`, `gate-stall-rerun` (2) | `drain:requeueGate` | Re-gates the retained candidate when a lane/gate slot is available |
| `gate-replay` | `drain:settleGateReplay` | Settles post-verdict trunk replay into refusal or inherited pass |
| `item-already-terminal` | `drain:settleTerminalRun` | Settles the run on the next pass without judging it |
| `lane-run-children-live` | `drain:reapLaneChildren` | Waits for recorded child PIDs to exit or reaps after grace window; escalates to `whale` if unkillable |
| `not-due` | `drain:waitUntilDue` | Clears automatically when the item's scheduled due timestamp arrives |
| `obstacle-trunk` | `drain:waitTrunkGreen` | Clears automatically when the named trunk checks prove green |
| `red-cap`, `trunk-broken`, `trunk-unproved` (3) | `drain:proveTrunkOrFileFixer` | Runs heavy trunk proof or dispatches express `fixer-main-*` item; clears when trunk proves green |
| `run-live` | `drain:awaitPriorRun` | Waits for the earlier loop's live run to exit and settles its outcome |
| `seat-unmapped` | `drain:waitPolicyOrEscalateWhale` | **[replaces prose mover]** Re-checks policy on reload and escalates to `whale` (`conflict-whale`) if seat remains unmapped |
| `predecessor-unstaged`, `preserve-incomplete` (2) | `drain:recoverStaging` | **[replaces prose mover]** Restages predecessor / resets incomplete index automatically; escalates to `whale` on repeat |
| `repeating-call`, `resume-failed`, `session-lost` (3) | `drain:restartFreshOrFileDefect` | **[replaces prose mover]** Starts a fresh session or files a deduplicated defect item; escalates to `whale` on repeat |
| `infrastructure-repeat` | `drain:recoverInfrastructureRepeat` *(replaces `drain:failoverOrFileDefect` under [`D-OD21`](./operator-decisions-inside-tillr.md#D-OD21))* | Clears automatically when the affected backend reopens on a passing probe or non-infrastructure run (or when an explicitly linked repair item lands), with no failover to another backend (`R-BP2` / `D-JL24`); returning repeats wait for a changed-inputs probe (defined in [`D-OD21`](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned)) or a manual probe |
| `judge-unreadable` | `drain:rejudgeOrFileDefect` | **[replaces prose mover]** Re-judges once in a fresh session or files a deduplicated defect item |
| `candidate-record-incomplete`, `charter-sync-failed`, `installed-gate-fault`, `preserved-work-missing`, `run-link-missing`, `run-lost`, `settle-failed`, `stage-failed`, `store-read-failed` (9) | `drain:recoverOrFileDefect` | **[replaces prose mover]** Executes bounded automatic recovery (rebuild/retry/recover) or files a deduplicated defect item; escalates to `whale` if recovery repeats |

#### B. Worker seat handlers (`HandlerKind = "worker"`, 6 reasons)

| Hold reason | `HandlerID` | Live transition |
| :--- | :--- | :--- |
| `boundary-scope-escape` | `seat:worker` | **[fixes `no-split` dead-end]** Worker repairs fence violation; on `SPLIT-ANSWER: no-split` or repeat, escalates along `designer -> whale (if active) -> owner` (never stalls on a prose mover) |
| `delivery-order` | `seat:worker` | Worker lands fork deliverable before offering repository candidate |
| `eval-failed` | `seat:worker` | Worker amends candidate against judge's reason (escalates to `designer` on repeat) |
| `gate-failed` | `seat:worker` | Worker repairs failing gate check (escalates to `designer` on repeated unfixed criterion) |
| `report-missing` | `seat:worker` | Returns to worker with refusal naming the missing report |
| `live-proof-owed` | `seat:live-runner` | Live runner records owed live-run proof on blocker (escalates to `owner` if external access is required) |

[`D-FMT1`](#D-FMT1), not built, adds `format-refusal` on `seat:worker` for a worker's own unformatted files ([Section 17.3](#173-routing-contract)).

#### C. Designer seat handlers (`HandlerKind = "designer"`, 15 reasons)

| Hold reason | `HandlerID` | Live transition |
| :--- | :--- | :--- |
| `conflict-design`, `dependency-target-missing`, `idea-no-outcome`, `item-definition-fault`, `left-undone-design`, `needs-companion-plan-slice`, `node-scope-outside-fence`, `obstacle-definition`, `obstacle-seat`, `repeated-unfixed-criterion`, `rewrite-call-design`, `split-call-design`, `stale-base`, `triage-no-block`, `verify-triage` (15) | `seat:designer` | Dispatches `design` seat to amend specification/plan/block/scope, split item, answer `NEXT-ACTOR: build`, or publish owner OQ; on design repeat or triage failure escalates to `whale` (2026-12-04 text ended `-> owner`; superseded 2026-12-19) |

#### D. Whale rung handlers (`HandlerKind = "whale"`, 45 reasons: 44 migrated existing + new `conflict-whale`)

Every reason below wakes an active `whale` via `operator-session` (`rung:whale`) with structured evidence and concrete [`D-OD8`](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) remedy / retry / defect-filing actions. (The 2026-12-04 survey had `drain:whaleBoundPromote` promote an unprogressed hold to `rung:owner:decision`; since 2026-12-19 it returns the conflict to the design seat, [Section 3.3](#33-unified-operational-escalation-ladder-d15).)

| Hold reason | `HandlerID` | Live transition |
| :--- | :--- | :--- |
| `conflict-whale` *(new)* | `rung:whale` | Distinct whale-rung conflict hold (`waiting_on = "whale"`, `status = "whale"`) for post-designer repeats, triage failures, non-owner settled-decision collisions, and missing-design-seat holds |
| `Vantage not answering`, `adapter-refused`, `candidate-lost`, `candidate-no-op`, `candidate-record-mismatch`, `command-fault`, `complete-item-fault`, `conflict-repair-staging-failed`, `criteria-unjudged`, `decision-collision`, `definition-sync-failed`, `gate-harness-error`, `gate-stalled`, `host-boundary-violation`, `item-unstagleable`, `judge-blocked`, `judge-defective-close-refused`, `judge-defective-evidence-mismatch`, `land-harness-error`, `land-record-missing`, `land-refused`, `lane-branch-held`, `lane-holds-uncommitted-work`, `lane-holds-unlanded-change`, `node-answer-unread`, `node-failed`, `node-output-missing`, `obstacle-tooling`, `pack-sync-failed`, `preserve-failed`, `question-removed`, `questions-unknown`, `readmission-exhausted`, `run-committed-not-ended`, `run-ending-call-failed`, `run-processes-live`, `run-release-failed`, `run-reprompted`, `run-unjudged`, `staging-failed`, `trunk-path-dirty`, `words-altered`, `words-missing`, `workflow-invalid` (44) | `rung:whale` | Operational, harness, lane, staging, or tooling holds migrated off raw `owner` / prose dumps onto `whale` |

#### E. Owner rung handlers

Replaced: the current owner-kind rules and their targets are in [Section 13.4](#134-reclassifying-the-owner-kind-hold-rules-d20).

#### F. Retired historical reasons (`HandlerKind = "history"`)

`HandlerHistory` (`HandlerID = "retired"`) remains in the closed `HandlerKind` enum for genuinely retired hold reasons retained in `holdrules.Rules` solely to render historical store rows after all live writers are removed; any reason classified as `HandlerHistory` is AST-verified in CI to have **zero** live writers in `tools/tillr-drain/` (`findHistoryReasonWriters` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go) intends to ignore operands of `==` / `!=` and `case` labels so legacy readers may keep comparing against them; on `91e69daa9f89` its `defer` pops `stack` inside the `ast.Inspect` callback instead of on `n == nil`, so [`D20`](#D20) fixes that stack-popping bug when classifying the first `HandlerHistory` rules). No rule is `HandlerHistory` today; [`D20`](#D20) classifies `conflict-owner`, `obstacle-owner`, `retry-stale`, `awaiting-oq-qm2`, and `awaiting-oq-qm3` there. `node-answer-unread` is **not** `HandlerHistory`: `commandNodeHold` -> `unreadAnswerHold` in [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go) is a live production writer that emits `ReasonNodeAnswerUnread` (covered by `TestAnUnreadReaderHoldsNamedAndItsRetryKeepsThePassedReaders` and `TestUnreadReaderHoldYieldsToAnAnsweredConflict`), so `node-answer-unread` is classified under `HandlerWhale` (`rung:whale`) in Section 13.3 D above.

*(2026-12-04 survey total: `70 + 6 + 15 + 45 + 25 + 0 = 161` = all 160 reasons in `tools/tillr-drain/contract/names/hold-reasons.txt` at `e243d6e86623` plus `conflict-whale`. Current totals are in the introduction to this section.)*

### 13.4 Reclassifying the owner-kind hold rules (`D20`)

*Designer's decision [`D20`](#D20), applying the 2026-12-19 updates to [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), [§2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions), and [§1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner); the owner may overturn any row.*

**The gap.** The routing code no longer emits an owner conflict ([Section 3.3](#33-unified-operational-escalation-ladder-d15)), yet `holdrules.Rules` still binds **28** reasons to `HandlerOwner` (read 2026-12-22 at `91e69daa9f89` and re-verified 2026-12-23 at `2de4921b` from [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)): **17** on `rung:owner:decision`, **1** on `rung:owner:access`, plus **3** on `rung:owner:question` that are not answerable open questions (`dependency-cycle`, which reports a circular dependency graph to break rather than an owner question to answer, and `awaiting-oq-qm2` / `awaiting-oq-qm3`, which are history-only rules for questions already ruled on 2026-11-27). `conflict-owner` and `obstacle-owner`, which the ruling says *"must have no live emitter"*, are still bound to `rung:owner:decision`, so the zero-writer scan in [Section 13.3 F](#f-retired-historical-reasons-handlerkind--history) never runs on them. `obstacle-access` is bound to `rung:owner:access` although `obstacle_hold.go` already records `WaitingOn.Waiter = "whale"` (while `obstacles.NewHold` still writes `Mover = "drain"` until [`D-OD18`](./operator-decisions-inside-tillr.md#D-OD18) lands). Each of these **21** rows tells the owner's views *"needs you"* for a hold that is either already retired or gives the owner no answerable question.

**The rule.** A reason may keep `HandlerKind = "owner"` only if it is an owner-visible hold ([Section 2.1](#21-defined-terms)): an answerable open question the owner answers, a parking control the owner placed, or a named outside condition the owner (or anyone holding the resource) answers. Every other reason gets the handler the ruling names for its kind of failure: a specification, document-graph, or owner-decision problem goes to the design seat, which repairs it or commits an `OQ-*`; a machinery, access, missing-document, judge, or repeat-retry problem goes to the whale; a reason with no live writer becomes history.

**The closed owner allowlist after `D20`.** `holdrules.OwnerHandlerIDs` becomes `rung:owner:question`, `rung:owner:parked`, and `rung:owner:condition`. `rung:owner:decision` and `rung:owner:access` are removed, so the existing `HandlerOwner` check in `TestContractEveryNonTerminalStateHasExecutableHandler` refuses any future owner-decision hold without a new test.

| Current reasons (`HandlerID` today) | Target `HandlerKind` / `HandlerID` | Why |
| :--- | :--- | :--- |
| `question-open`, `question-blocked`, `question-blocked-external` (`rung:owner:question`, 3) | unchanged: `owner` / `rung:owner:question` | Each waits on an answerable committed open question (`outcomeToResult` in [`tools/tillr-drain/internal/depgraph/depgraph.go`](../../tools/tillr-drain/internal/depgraph/depgraph.go) names the question to answer), the one path the ruling sends to the owner. |
| `icebox`, `held behind milestone cutoff`, `not-ready`, `intake-source-paused` (`rung:owner:parked`, 4) | unchanged: `owner` / `rung:owner:parked` | Owner-set queue controls ([Operating rulings §2.1](../reference/operating-rulings.md#21--icebox-is-strictly-owner-only), [§1.7](../reference/operating-rulings.md#17-interrupt-driven-dispatch-scope)); the owner lifts them. |
| `blocked` (`rung:owner:decision`, 1) | `owner` / `rung:owner:parked` | Manual block placed with `tillr item`, lifted the same way. Note: on `91e69daa9f89`, four machine-hold paths also emit `ReasonBlocked` (`planItems`, `namedWaitHold`, and `decide` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) for unlanded dependencies and surfaced blockers, plus `passMode` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) for blast-radius fault refusal); the build slice moves those automatic machine holds onto a dedicated `HandlerDrain` (`drain:awaitDependency`) reason so `blocked` stays strictly manual parking. |
| `condition-wait` (`rung:owner:decision`, 1) | `owner` / `rung:owner:condition` *(new key)* | The named outside-condition hold [Operating rulings §2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions) prescribes for external waits; one `tillr drain answer-condition` releases every waiting item ([Outside-condition holds](./tillr-outside-condition-holds.md)). It is not a decision. |
| `obstacle-access` (`rung:owner:access`, 1) | `whale` / `rung:whale` | Already waits on the whale in `obstacle_hold.go`; the whale grants what the repository can, or names an outside condition for what it cannot ([§2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions)). The build of [`D-OD18`](./operator-decisions-inside-tillr.md#D-OD18) carries this row. |
| `no-policy`, `design-doc-missing`, `trunk-rewritten`, `blocker-landing-not-on-trunk` (`rung:owner:decision`, 4) | `whale` / `rung:whale` | Machinery and missing-document failures, which [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) routes to the whale or the drain. The whale rebinds policy, restores or re-files the document (sending the item to the design seat when a new design is needed), restores trunk history, or maps a replacement landing with `tillr drain accept-rewrite`. |
| `complete-item-declined`, `retry-judged`, `retry-unjudged` (`rung:owner:decision`, 3) | `whale` / `rung:whale` | Judge declines and repeat-retry holds; [§1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner) has the whale overrule, land by hand, retry, or split without waiting for the owner. |
| `dependency-cycle` (`rung:owner:question`, 1) | `designer` / `seat:designer` | Circular question dependency emitted by `outcomeToResult` in [`tools/tillr-drain/internal/depgraph/depgraph.go`](../../tools/tillr-drain/internal/depgraph/depgraph.go); the question reference identifies where the cycle was found rather than an answerable owner decision, and the next action is to break the dependency cycle (matching its sibling graph-defect hold `dependency-target-missing`). The design seat breaks the cycle; if breaking it genuinely requires an owner trade-off, the design seat publishes a separate, answerable `OQ-*` and holds on `question-open`. |
| `judge-defective`, `no-fence`, `prose-criteria-count`, `workflow-size-budget`, `owner-only-owed` (`rung:owner:decision`, 5) | `designer` / `seat:designer` | Specification problems: a defective criterion (the rule's own mover already names the design seat), a missing scope, a criteria count to reconcile, a workflow to shrink or split, and a decision owed with no question attached. If the fix needs an owner decision (raising the charter's node budget, for example), the design seat commits the `OQ-*` and the item moves to `question-open`. |
| `conflict-owner`, `obstacle-owner`, `retry-stale` (`rung:owner:decision`, 3), `awaiting-oq-qm2`, `awaiting-oq-qm3` (`rung:owner:question`, 2) | `history` / `retired` | Retired by [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) (the first two), written by no pass since the 2026-11-17 ruling (`retry-stale`), or already ruled by the owner on 2026-11-27 (`awaiting-oq-qm2`, `awaiting-oq-qm3`, per the `// History only:` comments above their rows in `holdrules.go`). Verified on `91e69daa9f89` to have zero live hold writers; the zero-writer scan enforces it permanently. |

*(28 rules: `3 + 4 + 1 + 1 + 1 + 4 + 3 + 1 + 5 + 5 = 28`. After `D20` on the 171-rule table: 9 `owner`, 56 `whale`, 22 `designer`, 5 `history`, 6 `worker`, and 73 `drain` plus any new `HandlerDrain` reason added when splitting machine writers off `blocked`.)*

**What the build changes.** One slice in `tools/tillr-drain`:
1. Update the 21 rows above in `holdrules.Rules` (20 if [`D-OD18`](./operator-decisions-inside-tillr.md#D-OD18) has already landed and moved `obstacle-access` to `HandlerWhale`/`rung:whale` and out of `ReasonOwnerWait`) - their `HandlerKind`, `HandlerID`, `Mover` display text, and the class word `needs you`, which stays only on owner-visible rows; update `outcomeToResult` in [`tools/tillr-drain/internal/depgraph/depgraph.go`](../../tools/tillr-drain/internal/depgraph/depgraph.go) so `ReasonDependencyCycle` emits `Mover: "designer; break question dependency cycle"` instead of `"owner; break question dependency cycle"`; align `ReasonOwnerWait` in [`tools/tillr-drain/internal/capacity/capacity.go`](../../tools/tillr-drain/internal/capacity/capacity.go) with the narrowed `HandlerOwner` set (preserving `D-OD18`'s `ReasonDependencyWait` placement for `obstacle-access`); and narrow `holdrules.OwnerHandlerIDs` to `rung:owner:question`, `rung:owner:parked`, and `rung:owner:condition` (removing `rung:owner:decision` and `rung:owner:access`).
2. Move the automatic dependency, named-wait, and blast-radius `ReasonBlocked` writers in `internal/planner/plan.go` (`planItems`, `namedWaitHold`, `decide`) and `drain/pass.go` (`passMode`) to a dedicated `HandlerDrain` (`drain:awaitDependency`) reason so `blocked` represents only manual parking.
3. Fix `findHistoryReasonWriters` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go) to pop `stack` on `n == nil` (instead of `defer` inside the `ast.Inspect` callback) so legitimate read-side `==`/`!=`/`case` comparisons on `conflict-owner`, `obstacle-owner`, `retry-stale`, `awaiting-oq-qm2`, and `awaiting-oq-qm3` are excluded as intended; tighten `TestNoUnapprovedDirectOwnerWaitingOn`'s allowlist to remove the two retired `internal/amendment` entries (`MarkLeftUndoneOwner`, `MarkCallOwner`, which now write `WaitingOn = "whale"`); and assert that every `HandlerOwner` reason belongs to the owner-visible set above.
4. Regenerate [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json) (and `hold-reasons.txt` if a dedicated machine-wait reason is added). `drain.SeatHandlerRegistry` already holds `seat:designer`; `rung:whale` needs no registry entry. No escalation routing code changes. The landing check is `go test -run 'TestContractEveryNonTerminalStateHasExecutableHandler|TestContractHoldRulesRecord|TestNoUnapprovedDirectOwnerWaitingOn' .` in `tools/tillr-drain` (plus `go test ./internal/depgraph ./internal/capacity`).

### 13.5 Every hold rule declares one bucket and one next mover (`D21`)

*Designer's decision [`D21`](#D21), made while answering a filed-request definition conflict on [Milestone 2](../roadmap.md); the owner may overturn it. Built in `67b3776f`.*

**The gap.** `held` does not say whether an item is waiting normally, parked, broken, or stopped on the owner. The display `Class` does not either: `needs you` covers 28 owner-handled rules and most whale-handled failures alike. Two new fields on `holdrules.Rule` answer it.

**The bucket** *(coined here)* is the answer to "what kind of not-running is this?". It is not a replacement for `Class`, which stays as the display word. There are exactly five:

| Bucket | Meaning |
| :--- | :--- |
| `ready` | The next pass can dispatch it. |
| `waiting` | Healthy work ahead of it must finish first: capacity, a dependency, a proof, or a seat already due to run. |
| `deferred` | Someone chose to postpone it, or its due time has not arrived. |
| `needs-owner` | Only the owner's answer moves it, and there is recorded evidence of what was asked. |
| `faulted` | Something failed, is missing, or is contradictory, whoever repairs it. |

**The next mover** *(coined here)* is who acts next, as one of three words. It is coarser than `HandlerKind` and never replaces it: `drain` covers loop transitions and every seat the drain dispatches (`worker`, `designer`); `mechanic` is the recovery rung, `rung:whale`; `owner` is the owner.

**The assignment.** Read from [`hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json) at `a82b913ae513` on 2026-12-25, which holds 174 rules. Each reason matches exactly one row below.

| Reasons | Bucket | Next mover | Count |
| :--- | :--- | :--- | ---: |
| Every rule handled by `drain:dispatchReady` or `drain:dispatchConflictFix` | `ready` | `drain` | 15 |
| Every rule handled by `drain:scheduleCapacity` (16), `drain:awaitDependency` (9), `drain:proveTrunkOrFileFixer` (4), `drain:waitTrunkGreen`, `drain:waitBackendWindow`, `drain:awaitPriorRun`, `drain:reconcileReplan`, `drain:probeCondition`, `drain:dispatchFilingRead`, `drain:settleGateReplay`, `drain:settleTerminalRun`, `drain:reapLaneChildren` (1 each) | `waiting` | `drain` | 38 |
| `gate-stall-rerun` | `waiting` | `drain` | 1 |
| `conflict-design`, `split-call-design`, `rewrite-call-design`, `left-undone-design`, `triage-no-block`, `delivery-order`, `live-proof-owed` | `waiting` | `drain` | 7 |
| `blocked` | `waiting` | `drain` | 1 |
| `not-due` | `deferred` | `drain` | 1 |
| `icebox`, `held behind milestone cutoff`, `intake-source-paused`, `not-ready` | `deferred` | `owner` | 4 |
| `question-open`, `question-blocked`, `question-blocked-external`, `condition-wait` | `needs-owner` | `owner` | 4 |
| Every other rule whose `HandlerKind` is `drain` (21), `worker` (4) or `designer` (11) | `faulted` | `drain` | 36 |
| `dependency-cycle`, `judge-defective`, `no-fence`, `prose-criteria-count`, `workflow-size-budget`, `owner-only-owed` | `faulted` | `drain` | 6 |
| Every rule whose `HandlerKind` is `whale` | `faulted` | `mechanic` | 48 |
| `obstacle-access`, `no-policy`, `design-doc-missing`, `trunk-rewritten`, `blocker-landing-not-on-trunk`, `complete-item-declined`, `retry-judged`, `retry-unjudged` | `faulted` | `mechanic` | 8 |
| `conflict-owner`, `obstacle-owner`, `retry-stale`, `awaiting-oq-qm2`, `awaiting-oq-qm3` (no live writer) | `faulted` | `mechanic` | 5 |

*(Totals: 15 `ready`, 47 `waiting`, 5 `deferred`, 4 `needs-owner`, 103 `faulted`; 105 `drain`, 61 `mechanic`, 8 `owner`.)*

- **The values are written on each row, not computed at run time.** The handler-based lines above are shorthand for this table only. `Unknown`, the rule for an unrecognized reason, is `faulted` / `mechanic`. A detail suffix on a reason resolves as it does today.
- **A new reason must state its own bucket.** The table test refuses an empty or unlisted value.
- **`blocked` is `waiting` for now** because four automatic writers still use it ([Section 13.4](#134-reclassifying-the-owner-kind-hold-rules-d20)). The slice that moves those writers off it changes the row to `deferred` / `owner`. If that slice lands first, this one starts there.
- **This does not build [`D20`](#D20).** The buckets already follow its targets, so they do not change when it lands, except for `blocked`. This slice leaves every `Class`, `HandlerKind`, `HandlerID` and pinned handler count alone.

**`needs-owner` is a closed list and needs evidence.** The list is the four reasons in the table, held as one exported allowlist beside `OwnerHandlerIDs`. A rule marked `needs-owner` that is not on it fails the table test. Owner parking is `deferred`, because the owner has nothing to answer.

`holdrules` stays a leaf package with no store access, so it cannot check evidence itself. It gains one pure classifier: the caller passes a reason and the evidence it read, and gets back the bucket and next mover.

| Reason | Evidence that counts (any one, with a nonempty reference) |
| :--- | :--- |
| `question-open`, `question-blocked`, `question-blocked-external` | **Recorded wait:** the question is on the item's effective wait list, `item_question_waits` with `item_question_overrides` applied. |
| the same three | **Conflict question:** the item's live conflict has status `question` and names a `QuestionRef`. |
| the same three | **Indexed question:** the live question index reports the question unanswered in the item's tracked design document. |
| `condition-wait` | **Condition:** an active `item_condition_waits` row. |

For the two blocked variants, the reference is the upstream question that blocks the item.

- **No evidence, an empty reference, or the wrong kind for the reason gives `faulted` / `mechanic`.** A caller that could not read the evidence passes none.
- **Evidence never promotes.** For any reason outside the allowlist it is ignored.

> [!WARNING]
> An `item_question_waits` row is not the only valid proof of an open question. Conflicts that published a question, parent design items, and older items with no recorded waits hold on `question-open` without one ([Per-step question holds](../reference/tillr-per-step-question-holds.md)). Demanding the row would file real owner questions as faults and hide them from the owner, against [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds).

**What the build changes.** One slice in `tools/tillr-drain`: the two typed fields on every row and on `Unknown`, the allowlist, the evidence type and classifier, and `bucket` and `next_mover` in the regenerated `hold-rules.json`. Type and function names are the builder's choice. Tests cover:

1. every key of `holdrules.Rules` has one listed bucket and mover, and the totals above hold;
2. the set of `needs-owner` rows equals the allowlist, with a negative control for an unlisted row;
3. each allowlisted reason is `needs-owner` with each kind of evidence it accepts, and `faulted` with none, with an empty reference, and with the wrong kind;
4. evidence does not change a reason outside the allowlist.

**What it does not change.** No live surface shows buckets yet. Replacing `held` in `queue_disposition`, `why`, status and the footer, and reading the evidence to pass in, belong to [Milestone 5](../roadmap.md).

---

## 14. Machine-Checked Contract and CI Invariant Against Prose-Only Movers

*Designer's decisions [`D17`](#D17), [`D18`](#D18), and [`D19`](#D19) implementing the executable-handler invariant in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds); the owner may overturn the implementation mechanics.*

### 14.1 Structured handler fields on `holdrules.Rule` (`D17`)

**Built in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go).** `holdrules.Rule` carries the machine-checked `HandlerKind` and `HandlerID` fields alongside `HumanPhrase` (while keeping `Mover` strictly as human-readable display text), replacing the earlier unchecked `{Class, Where, Mover}` shape that allowed dead-end prose `"drain; ..."` movers to land without executable code in `tillr-drain loop`:

```go
type HandlerKind string

const (
    HandlerDrain    HandlerKind = "drain"
    HandlerWorker   HandlerKind = "worker"
    HandlerDesigner HandlerKind = "designer"
    HandlerWhale    HandlerKind = "whale"
    HandlerOwner    HandlerKind = "owner"
    HandlerHook     HandlerKind = "hook"    // pack-declared external hook executable
    HandlerHistory  HandlerKind = "history" // retired reasons; AST-enforced zero live writers
)

type Rule struct {
    Class       string
    Where       string
    Mover       string      // human display text only
    HandlerKind HandlerKind // closed executable-handler class
    HandlerID   string      // registered live handler key, or "retired" for HandlerHistory
    HumanPhrase string      // plain-English description for Tier 1 observatory surfaces
}
```

[`D21`](#D21), built in `67b3776f`, added a typed bucket and next mover to this struct ([Section 13.5](#135-every-hold-rule-declares-one-bucket-and-one-next-mover-d21)).

### 14.2 Live handler registries in `tillr-drain` (`D18`)

**Built and exported in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)** (backed by [`tools/tillr-drain/internal/escalation`](../../tools/tillr-drain/internal/escalation/) obeying `TestArchitecture`). To prevent a parallel unexecuted lookup table from drifting away from `Loop.Pass`, `D18` binds `HandlerID` to four live registries exported by `tools/tillr-drain/drain`:

1. **`drain.LoopHandlerRegistry() map[string]LoopHandler`:** Maps every `drain:*` `HandlerID` directly to the live Go transition function / descriptor invoked by `Loop.Pass` or `planner` (nil entries are invalid). Adding a `HandlerDrain` hold reason without registering its live handler function fails compilation or contract tests immediately.
2. **`drain.SeatHandlerRegistry() map[string]SeatHandler`:** Maps every `seat:*` `HandlerID` (`seat:worker`, `seat:designer`, `seat:live-runner`) to its live dispatch builder.
3. **`drain.ItemStateHandlers() map[string]HandlerRef` and `drain.ConflictStateHandlers() map[string]HandlerRef`:** Map every non-terminal item state from `definition.GitLean()` and every non-terminal conflict status from `item.Conflict` (`raised`, `awaiting`, `whale`, `owner`, `question`, `answered`) to its live handler.
4. **Closed `rung:owner:*` allowlist:** Built on `91e69daa9f89` with `"rung:owner:question"`, `"rung:owner:decision"`, `"rung:owner:access"`, and `"rung:owner:parked"`; narrowed by [`D20`](#D20) to `"rung:owner:question"`, `"rung:owner:parked"`, and `"rung:owner:condition"` (removing `"rung:owner:decision"` and `"rung:owner:access"`).

### 14.3 Contract and AST tests in CI (`D19`)

Two contract tests in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go) - running automatically inside the existing `go-test-tillr-drain` gate check - enforce the invariant on every candidate:

1. **`TestContractEveryNonTerminalStateHasExecutableHandler`:**
   - **Item states:** Iterates `definition.GitLean().AllStates()`; asserts every state not in `AllFinished()` has a valid entry in `drain.ItemStateHandlers()`.
   - **Conflict states:** Iterates the closed conflict-status set (`raised`, `awaiting`, `whale`, `owner`, `question`, `answered`, `closed`); asserts every non-terminal status has a valid entry in `drain.ConflictStateHandlers()`, asserts `RouteEscalation` routes both `{Whale: true}` and `{Whale: false}` to `WaitingOn = "whale"`, `Status = "whale"`, and asserts `ReasonConflictWhale` is distinct from `ReasonConflictOwner`.
   - **Hold reasons & anti-prose-mover guard:** Iterates every reason in `holdrules.Rules`:
     - Fails if `HandlerKind` is not in the closed 7-value enum (`holdrules.HandlerKinds` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), including `HandlerHook = "hook"`) or `HandlerID == ""`.
     - If `HandlerKind == HandlerDrain`: fails unless `drain.LoopHandlerRegistry()[HandlerID]` exists and is non-nil.
     - Rejects any `Mover` string starting with `"drain;"` unless `HandlerKind == HandlerDrain` with a registered non-nil live function - making prose-only `drain;` movers impossible to commit.
     - If `HandlerKind == HandlerWorker` or `HandlerDesigner`: fails unless `drain.SeatHandlerRegistry()[HandlerID]` exists.
     - If `HandlerKind == HandlerWhale`: fails unless `HandlerID == "rung:whale"`.
     - If `HandlerKind == HandlerOwner`: fails unless `HandlerID` is in the closed `rung:owner:*` allowlist (narrowed by [`D20`](#D20) to `rung:owner:question`, `rung:owner:parked`, and `rung:owner:condition`).
     - If `HandlerKind == HandlerHistory`: AST-scans all non-test `.go` files under `tools/tillr-drain/` via `findHistoryReasonWriters` and **fails** if any live code path constructs a decision or fault emitting that reason string or constant (so a live hold can never disguise itself as retired history; [`D20`](#D20) fixes `findHistoryReasonWriters` to pop `stack` on `n == nil` so read-side `==`/`!=`/`case` comparisons are excluded properly). Includes a negative-control subtest verifying that the AST check rejects a live writer (such as `ReasonNodeAnswerUnread` in `drain/workflow_order.go`) if it were classified as `HandlerHistory`.
   - **Contract snapshot parity:** `TestContractHoldRulesRecord` serializes `handler_kind` and `handler_id` into [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), and `TestContractNameSets` includes `whale` in [`tools/tillr-drain/contract/names/mover-owners.txt`](../../tools/tillr-drain/contract/names/mover-owners.txt).
2. **`TestNoUnapprovedDirectOwnerWaitingOn`:**
   - AST-scans every non-test `.go` file under `tools/tillr-drain/` for assignments setting a `WaitingOn` field to the string literal `"owner"` (note: `RouteEscalation` in `internal/escalation/whale.go` uses its package-local `Owner` constant for `in.Question` only).
   - Fails if any site appears outside the explicit allowlist (on `91e69daa9f89` and `2de4921b`: `drain/blocked.go:recordBlockAnswerWith`, `drain/owner_question.go:recordOwnerQuestionEmptyCut`, `internal/amendment/left_undone.go:MarkLeftUndoneOwner`, `internal/amendment/settle.go:MarkCallOwner`, and `internal/escalation/whale.go:RouteEscalation`; narrowed by [`D20`](#D20) to drop the two retired `internal/amendment` entries so only published-question writers remain), permanently preventing direct `WaitingOn = "owner"` drift from returning.

---

## 15. Closing amended deferred follow-ups already satisfied on trunk (`D-ADFT1`)

### 15.1 Diagnosis

Checked directly on `9fd8ea1fe525` and `c2181a2dee17` on 2026-12-20 while answering repeated `definition` conflicts on deferred follow-up requests:

1. **The motivating deferred follow-ups are already satisfied on trunk.**
   - **`skip-gate-on-objection-ending` (checked on `9fd8ea1fe525`):** `git merge-base --is-ancestor` confirms both `de797b693b52` (`docs: graduate 11 BUILT design docs into docs/reference`) and `e18b0b8299f1` (`docs(roadmap): mark skip-gate objection slice shipped and repair retired plan links`) are ancestors of `HEAD`. `git ls-tree HEAD docs/design/skip-gate-on-objection-ending.md docs/design/skip-gate-on-objection-ending-plan.md` returns empty, [`docs/reference/skip-gate-on-objection-ending.md`](../reference/skip-gate-on-objection-ending.md) exists with `status: accepted` and `stage: CURRENT`, `git grep -n -F 'skip-gate-on-objection-ending' -- docs/` shows zero links under `docs/design/` while [`docs/roadmap.md`](../roadmap.md) and [`docs/tillr/design-status.md`](../tillr/design-status.md) link to [`../reference/skip-gate-on-objection-ending.md`](../reference/skip-gate-on-objection-ending.md), `uvx vantage-check docs/reference/skip-gate-on-objection-ending.md` passes, and `go run -C tools/tillr ./cmd/tillr-docs-check` exits `0`.
   - **`watch-exempt-sync-design-resolved-elsewhere` (checked on `c2181a2dee17`):** `git merge-base --is-ancestor` confirms both `de797b693b52` and `4c4563fa653c` are ancestors of `HEAD`. `ls -la docs/design/watch-exempt-sync-design-resolved-elsewhere*` returns no files, [`docs/reference/watch-exempt-sync-design-resolved-elsewhere.md`](../reference/watch-exempt-sync-design-resolved-elsewhere.md) exists with `status: accepted` and `stage: CURRENT` and passes `uvx vantage-check`, and `rg -n "watch-exempt-sync-design-resolved-elsewhere" docs/` shows zero links to `docs/design/watch-exempt-sync-design-resolved-elsewhere*` while [`docs/roadmap.md`](../roadmap.md), [`docs/tillr/design-status.md`](../tillr/design-status.md), and [`docs/design/tillr-watch/resolved-elsewhere-commit-timestamp.md`](./tillr-watch/resolved-elsewhere-commit-timestamp.md) all target `docs/reference/watch-exempt-sync-design-resolved-elsewhere.md`. Meanwhile, `git grep -l '^stage: BUILT' -- docs/design/` still returns four unrelated files across three other topics ([`statemap-liveness.md`](./statemap-liveness.md), [`statemap-liveness-plan.md`](./statemap-liveness-plan.md), [`tillr-separable-parts.md`](../reference/tillr-separable-parts.md), [`tillr-shared-install-paths.md`](../reference/tillr-shared-install-paths.md)).
2. **`Loop.closingCheckAlreadyOnTrunk` ignores active request amendments and narrow phrase matching misses `"already satisfied"`.** In [`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go), `Loop.closingCheckAlreadyOnTrunk` reads `item.RequestWords` and `item_criteria`, builds `trunkclaim.Brief` ([`tools/tillr-drain/internal/trunkclaim/trunkclaim.go`](../../tools/tillr-drain/internal/trunkclaim/trunkclaim.go)), and appends `requestWordsSuffix(words)`. It never loads the item's recorded amendments or calls `amendment.FormatVerifierAmendmentSection` ([`tools/tillr-drain/internal/amendment/brief.go`](../../tools/tillr-drain/internal/amendment/brief.go)). Because `recordDeferrals` in [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go) prepends the parent request's full verbatim `request_words` onto every deferred follow-up, a read-only closing check without the active amendment sees the parent's entire multi-document request rather than the amended follow-up scope. Separately, `EvidenceClaimsAlreadyFixed` in [`tools/tillr-drain/internal/docintake/definition_already_fixed.go`](../../tools/tillr-drain/internal/docintake/definition_already_fixed.go) (`alreadyFixedPhrase` and `fixAlreadyPhrase`) does not match wording such as `"already satisfied"`.
3. **Conflict-returned and `planned-build@v1` `work` workers cannot finish with `no_change`, so an unrun or unmet closing check loops across `build`, `design`, and `conflict-whale`.** In [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), `allowsSingleWorkerNoChange` returns `false` whenever `blockConflict != nil || conflict != nil`, and `allowsPlanNoChange` authorizes `no_change` only for the read-only `plan` stage of `planned-build@v1` (revision `0`), never for its `work` stage (which declares `"ending": "land"` in [`config/tillr/workflows/planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json)). When `Loop.closingCheckAlreadyOnTrunk` returns an empty `claimCheck` (`docintake.ClaimCheck`, `!res.Resolved && res.Unmet == ""` - for example when `Policy.SeatList("verify")` is empty, `EvidenceClaimsAlreadyFixed` returns false, the verify run exits non-zero, or the verdict file is missing or rejected by `trunkclaim.Parse`) or returns `res.Unmet` against the unamended parent wording, both `Loop.resolveDefinitionAlreadyFixed` ([`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go)) and `Loop.reportedBlock` ([`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)) fall through to ordinary conflict routing:
   - Returning to `build` (`designObjectionBuild`, `res.Unmet`, or answering `NO-AMENDMENT:`) dispatches a worker that cannot call `no_change` and has nothing to commit (`land` refuses `"HEAD is still the staged base"`), so it raises the same already-landed `definition` obstacle again.
   - Escalating without a committed Vantage `OQ-*` (`designObjectionOwner`) routes to `conflict-whale`, which `escalation.PromoteWhaleBound` in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go) promotes back to `design` (`Status: "raised"`, `WaitingOn: "design"`) after `WhaleEscalationBound` (30 minutes) with no progress, burning quota past [Section 1.8 of the operating rulings](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down).
4. **`item.ReadDeferralSummary` does not account for `resolved-elsewhere`.** In [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go), `ReadDeferralSummary` sets `cs.Landed = cs.State == "landed"` and `cs.Closed = cs.State == "closed"`, incrementing `sum.Landed` for `landed`, `sum.Released` for `closed` with a `request_deferred_releases` row from `ReleaseDeferred`, and setting `NeedsOwner = true` for `closed` without a release. A follow-up transitioned to `StateResolvedElsewhere` (`"resolved-elsewhere"` in [`tools/tillr-drain/drain/already_on_trunk.go`](../../tools/tillr-drain/drain/already_on_trunk.go)) matches neither `cs.Landed` nor `cs.Closed`, so `sum.Landed+sum.Released < sum.Total` stays permanently true and the parent item's `DeferralSummary.Summary` stays stuck at `"landed; <K> of <N> deferred cases landed"`.

### 15.2 Carry active amendments into `Loop.closingCheckAlreadyOnTrunk` (`D-ADFT1`)

*Designer's decision, made while answering a filed-request definition conflict; the owner may overturn it.*

Whenever `Loop.closingCheckAlreadyOnTrunk` ([`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go)) runs on a filed request that has recorded amendments, its verifier brief must include the active amendment alongside the saved `request_words`:

- Inside the existing `readStore` transaction, load the item's recorded amendments and criterion replacements (`amendment.CriterionReplacementsForItem`).
- When at least one amendment exists, include `amendment.FormatVerifierAmendmentSection` in the brief passed to the read-only `verify` seat (matching [Principle P5](../reference/tillr-request-amendment.md#11-standing-principles): both texts are shown to the verifier).
- Broaden `alreadyFixedPhrase` in `EvidenceClaimsAlreadyFixed` ([`tools/tillr-drain/internal/docintake/definition_already_fixed.go`](../../tools/tillr-drain/internal/docintake/definition_already_fixed.go)) to match `"already satisfied"` alongside `"already fixed"` / `"already landed"`.
- Keep the existing `trunkclaim.Parse` verdict contract unchanged (`evaluated_head`, per-criterion `done`/`not-done`, non-empty `evidence`).

**Rejected by the designer:** Stripping the parent request's first paragraph from `request_words` on deferred follow-ups, because [Principle P1](../reference/tillr-request-amendment.md#11-standing-principles) requires saved `request_words` to remain intact and verified byte-for-byte against `readings[].quote`.

### 15.3 Collision between standing rules

Two standing rules collide directly on an amended deferred follow-up whose scoped work already landed on trunk:

1. **No deferred case is dropped without owner release** ([Section 1.1 P3](../reference/tillr-request-amendment.md#11-standing-principles) and [Section 3.2](../reference/tillr-request-amendment.md#32-deferring-cases-and-verifying-amended-items) of the request-amendment reference): closing a deferred follow-up without landing it requires `tillr item release-deferred <followup-id> --owner-words <dated-verbatim-quote>`, and `ReadDeferralSummary` only clears a case from the parent item's pending count when `State == "landed"` or `Released == true`.
2. **Work already on trunk closes itself without waiting on a person** ([Landing principle 10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall) and [Section 2.1 of the request-amendment reference](../reference/tillr-request-amendment.md#21-the-flaw-catalog-f1f7)): `Loop.resolveVerifiedAlreadyOnTrunk` transitions the item to `StateResolvedElsewhere` (`"resolved-elsewhere"`) with a `MoveReceipt` naming the ancestor commit (`commit:<sha>`) and the read-only verifier run (`run:<verifyRun>`).

Deciding whether `resolved-elsewhere` with a verified ancestor commit counts as delivering a deferred follow-up without `ReleaseDeferred`, and how `tillr-drain` should stop looping when `closingCheckAlreadyOnTrunk` returns an empty `claimCheck`, is left to the owner in [`OQ-ADFT1`](#OQ-ADFT1).

---

## 16. Publishing committed Vantage owner questions from any `design`-seat workflow node (`D-OAQ1`)

*Designer's decision, made while answering a filed-request definition conflict; the owner may overturn it.*

### 16.1 Diagnosis on the live tree

When a `design`-seat workflow node commits a Vantage open question (`OQ-*`) inside a configured `document_paths` file and ends its report with `NEXT-ACTOR: owner`, the standing owner ruling in [Operating rulings Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) requires that the committed question be published so the item waits in Vantage on `question-open` (`item.Conflict{Status: "question", WaitingOn: "owner", QuestionRef: "<doc>#<OQ-ID>"}`, bound to `HandlerOwner` / `"rung:owner:question"`), while `conflict-owner` and `obstacle-owner` remain retired and `node-answer-unread` stays `HandlerWhale` / `"rung:whale"` ([`D17`](#D17)).

Inspecting `tools/tillr-drain/drain/` shows three seams where an owner-addressed Vantage question is instead misclassified as `node-answer-unread` (or `conflict-whale` without checking for the committed question):

1. **`Loop.settleWorkflowOwnerQuestion` is restricted to `conflict-answer` stage `answer`.** In [`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go), `Loop.settleWorkflowOwnerQuestion` immediately returns `(false, nil)` whenever `d.BlockConflict == nil || d.RunRequest == nil || !isConflictAnswerNode(d, "answer") || designNextActor(log) != DesignNextOwner`. Any other `design`-seat workflow node (such as a standalone design workflow or any non-`conflict-answer` workflow stage with `stage.Seat == "design"`) that commits a Vantage `OQ-*` and writes `NEXT-ACTOR: owner` bypasses `Loop.findCommittedOwnerQuestion` and `Loop.settleOwnerQuestionCut`. When its report carries `RESULT: blocked`, `Loop.reportedBlock` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) hits the `d.Seat == "design"` owner-request branch and routes to `conflict-whale` without checking whether the commit authored a Vantage `OQ-*`, after which [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) records `node_runs.outcome = "blocked"` via `Loop.nodeOutcome` and abandons the lane via `Loop.abandonFromBase` (leaving the committed question unpublished). When its report carries `RESULT: done`, the workflow advances normally instead of cutting and publishing the owner question.
2. **Missing-footer interception in `workflow.go` runs ahead of `Loop.settleWorkflowOwnerQuestion`.** In [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), for an exited run (`rec.State == run.StateExited`) with `!readableFooter(footer)` and `!noChangeAllowed`, the unread-report check executes before `Loop.settleWorkflowOwnerQuestion`: on the first occurrence it returns through `Loop.restartUnreadWorkflowNode`, and on repeat it records `node_runs.outcome = "refused"` via `Loop.nodeOutcome`, issues `RefusalReportMissing`, and abandons. A `design`-seat node that commits a Vantage open question and ends with `NEXT-ACTOR: owner` without a `RESULT:` footer is therefore restarted or refused before committed-question settlement runs.
3. **`unreadAnswerHold` masks blocked non-`blocked`-footer nodes whose conflict is routed to `whale` or not yet published.** In [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go), `unreadAnswerHold` selects the latest `node_runs.outcome = "blocked"` row in the latest attempt (without filtering by footer), then inspects that single row's `reportFooter(report)` and returns no unread hold if it is `"blocked"` or `"trunk-broken"`. Although its comment states that a question already routed to the owner or whale is a live board wait rather than an unread writer answer, its guard checks only `c.Status != "closed" && (c.WaitingOn == "owner" || c.Status == "owner" || c.Status == "question")`, omitting `whale`. When `conflict-answer` stage `answer` ends with `RESULT: done`, `NEXT-ACTOR: owner`, and no new commit, [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) calls `Loop.reportedBlock` (routing to `Status = "whale"`, `WaitingOn = "whale"`) and `Loop.nodeOutcome(ctx, d, "blocked")`, after which `unreadAnswerHold` masks `ReasonConflictWhale` with `ReasonNodeAnswerUnread` (`"node-answer-unread: answer"`). Likewise, if `Loop.settleWorkflowOwnerQuestion` records `Loop.nodeOutcome(ctx, d, "blocked")` on a `RESULT: done` report and `Loop.settleOwnerQuestionCut` exits without transitioning the conflict out of `"awaiting"`, `unreadAnswerHold` emits `ReasonNodeAnswerUnread` on the next `Plan` pass.

### 16.2 Settlement and hold-precedence contract (`D-OAQ1`)

Under [Operating rulings Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) and [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing policy already settles the behavior with zero open questions:

1. **Generalize committed Vantage question settlement to every write-capable `design`-seat agent node:**
   - Extend `Loop.settleWorkflowOwnerQuestion` in [`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go) so any write-capable `design`-seat agent stage (`stage.Kind == "agent"` with effective seat `"design"`, `d.RunRequest != nil`) whose report names `NEXT-ACTOR: owner` (`designNextActor(log) == DesignNextOwner`) is checked for a committed Vantage open question via `Loop.findCommittedOwnerQuestion` against `Loop.ownerQuestionDefinition` (`document_paths`, recognizing Vantage question directives via `findVantageQuestionInContent` and open questions via `findOpenVantageQuestionInDoc` / `docquestions.ParseDocument`).
   - Run `Loop.settleWorkflowOwnerQuestion` before the `!readableFooter(footer)` unread-report interception and before generic footer rejection in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), so a committed Vantage `OQ-*` with `NEXT-ACTOR: owner` publishes whether the report ends with `RESULT: blocked`, `RESULT: done`, or no `RESULT:` line.
   - When `d.BlockConflict == nil` and `Loop.findCommittedOwnerQuestion` finds a committed open question (`committedFile != "" && committedID != ""`) with no non-document changes, synthesize an `item.Conflict` on `d.BlockConflict` (`ConflictID: "conflict-" + rec.RunID`, `ItemID: d.ItemID`, `RunID: rec.RunID`, `BodyRef: committedFile`, `DesignRunID: rec.RunID`, `DesignBranchHeadSHA: head`, `LastTakeInSHA: l.settleBase(d.LaneID, base)`, `BlockedCriteria: []string{}`), attach provenance with `decorateOwnerQuestion`, record `Loop.nodeOutcome(ctx, d, "blocked")`, and invoke `Loop.settleOwnerQuestionCut` so the early cut gates, lands, and records `Status = "question"`, `WaitingOn = "owner"`, `QuestionRef = committedFile + "#" + committedID` (matching the existing `split.go` pattern for rewrite-call draft designs with Vantage questions).
   - Once published, `publishedOwnerQuestion` in [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go) returns `true`, `commandNodeHold` returns `""`, and `conflictDecision` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) holds the item on `ReasonQuestionOpen` (`"question-open"`, `HandlerOwner` / `"rung:owner:question"`).
2. **Preserve the Section 3.6 boundary when no Vantage question is committed:**
   - If a `NEXT-ACTOR: owner` commit modifies any path outside `document_paths`, keep the existing `RefusalFence` refusal.
   - On `conflict-answer` stage `answer`, keep the existing `Loop.prepareOwnerQuestion` fallback and `RefusalNodeOutput` refusal when a commit modifies `document_paths` without an open Vantage question anchor.
   - On a non-`conflict-answer` `design`-seat node with no new commit or no committed Vantage open question, return `(false, nil)` from `Loop.settleWorkflowOwnerQuestion` without emitting any retired `conflict-owner` or `obstacle-owner` hold (keeping `TestNoUnapprovedDirectOwnerWaitingOn` in `tools/tillr-drain/contract_test.go` intact).
   - Non-`design` worker nodes are never admitted to `Loop.settleWorkflowOwnerQuestion`; their owner obstacles continue through `Loop.reportedBlock` to the `design` seat.
3. **Keep `node-answer-unread` as `HandlerWhale` (`D17`) and align `unreadAnswerHold` with live whale waits:**
   - Do not change `holdrules.Rules["node-answer-unread"]` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go): genuine unreadable mechanical answers stay `HandlerWhale` / `"rung:whale"`.
   - In `unreadAnswerHold` ([`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go)), extend the live-conflict exemption to yield for `c.Status != "closed" && (c.WaitingOn == "owner" || c.WaitingOn == "whale" || c.Status == "owner" || c.Status == "whale" || c.Status == "question")`, matching its comment so a live `conflict-whale` hold is never masked as `node-answer-unread`.

**Rejected by the designer:**
- Emitting a direct `waiting_on=owner` / `conflict-owner` hold for any node report containing `NEXT-ACTOR: owner` without a committed Vantage `OQ-*` open question: forbidden by [Operating rulings Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) and `TestNoUnapprovedDirectOwnerWaitingOn` ([`D19`](#D19)).
- Reclassifying `node-answer-unread` from `HandlerWhale` (`"rung:whale"`) to `HandlerOwner`: violates [`D17`](#D17) and turns mechanical unreadable-output faults into unactionable owner holds.

---

## 17. Refusing an unformatted tree as `format-refusal`, not as a scope escape (`D-FMT1`)

*Designer's decision, made while answering a filed-request definition conflict; the owner may overturn it. Not built.*

### 17.1 Diagnosis

Read on 2026-12-25 at `67b3776f3c5e`:

- **The check reports files; the settlement picks the wrong reason.** `tools/tillr-drain/internal/boundary/format_check.go` runs the repository's declared format check and returns the files it lists. `settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) offers the worker one resumed prompt, then records the refusal step `fence`. `commandNodeHold` in [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go) and `retryHoldReason` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) turn that step into `boundary-scope-escape`.
- **Nothing asks whose files they are.** The declared check reads the whole tree, so a file that was already unformatted at the item's base refuses a worker who never touched it. [Landing principle 1](./landing-principles.md#1-a-refusal-must-be-a-verdict) requires a refusal to name what the candidate did wrong, and [Landing principle 9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work) answers a fault that is not the candidate's with one deduplicated repair item.

### 17.2 Terms

- **Format refusal** *(coined here)*: the refusal of a write node whose only failure is the declared format check. *Excludes:* a run that also failed a scope, deny-list, or read-only check. Those checks run first and keep `boundary-scope-escape`.
- **Item-changed path** *(coined here)*: a path that differs between the item's head and its merge base with trunk, counting every commit on the item's branch and, for a rename, the new name.
- **Own format refusal** *(coined here)*: a format refusal that lists at least one item-changed path, or whose output is not a list of files that exist in the repository.
- **Inherited format refusal** *(coined here)*: a format refusal in which every listed file exists in the repository and none is an item-changed path.

### 17.3 Routing contract

1. **One typed step.** Both kinds record the refusal step `format-refusal`. Settlement of the format check is its only writer, and it never records `fence`. The existing single resumed prompt still comes first.
2. **A pure decision, then the writes.** A pure function in `tools/tillr-drain/internal/boundary` takes the listed files, the item-changed paths, and which listed files exist, and answers own or inherited. The drain loop alone performs the store writes that follow.

| Kind | What the drain records | Who moves next |
| :--- | :--- | :--- |
| **Own** | Hold reason `format-refusal`, with the listed files and, separately, the item-changed ones | The item's worker: class `waits on work`, `HandlerWorker` / `seat:worker`. An identical repeat follows the existing ladder to the designer and then the whale, never the owner. |
| **Inherited** | The refusal carries the id of one shared repair item, and the item becomes `blocked` behind it on the existing `tooling-defect` wait | `drain:awaitDependency`. The repair item formats the listed files, and the waiting item starts fresh once that repair is in the base its next run starts from. |

3. **"Shared blocker" means the existing tooling-defect item.** The drain files it, or joins the open one, through the same path as an `OBSTACLE: tooling` report: the command is the declared format command, and the paths and evidence are the listed files. An open defect for the same command is joined whatever files it lists, and filing is one store transaction, so two items refused at once share one repair.
4. **An inherited refusal is not an attempt.** Acquittal (the rule that a run held behind generated repair work does not count against its item) applies when a `format-refusal` record names a repair item. An own refusal names none and counts as usual. `AcquittedRefusal` in [`tools/tillr-drain/internal/triage/defect.go`](../../tools/tillr-drain/internal/triage/defect.go) decides from the step alone today, so for this step it must also be told whether the record names a repair item.
5. **Fall back to own, never to a wait with no exit.** The refusal is treated as own when:
   - the refused item is itself generated repair work, which must not wait behind itself;
   - the item-changed paths cannot be computed, in which case the detail says so;
   - the `OBSTACLE: tooling` path (`holdToolingDefect` in [`tools/tillr-drain/drain/defect.go`](../../tools/tillr-drain/drain/defect.go)) would file no defect for the format command: it is shell plumbing, or has no reproduction a repair lane can run;
   - the matching repair item has already landed in the item's base and the files are still unformatted.
6. **Repeated-refusal alerts.** An own refusal emits the cause key `format-refusal`. An inherited one emits none, because the shared repair item is already the response.
7. **Records already in the store are not rewritten.** Existing `fence` refusals keep reading as `boundary-scope-escape`.
8. **Bucket and next mover.** Under [`D21`](#D21) the `format-refusal` rule is `faulted` / `drain`, like the other worker-handled rules in [Section 13.5](#135-every-hold-rule-declares-one-bucket-and-one-next-mover-d21). An inherited refusal needs no new row, because it waits on the existing `tooling-defect` rule. `D21` is built and `TestBucketAndMoverTotalsMatchSection13_5` in [`tools/tillr-drain/holdrules/buckets_test.go`](../../tools/tillr-drain/holdrules/buckets_test.go) pins its totals, so this slice declares the row's two fields and raises three of them by one: 175 rules, 104 `faulted`, 106 `drain`.

`boundary-scope-escape` otherwise keeps every use it has today: writes outside the allowed or deny-listed paths, changes by a read-only node, and commits or leftover files that a node's declared ending forbids.

### 17.4 What done looks like

- An item that leaves its own file unformatted after the resumed prompt is held on `format-refusal`, and `why` names its worker as the mover.
- Two items refused over a file neither changed wait on one `defect-*` item, neither is charged an attempt, and both are released when it lands.
- A run that wrote a denied path and also left a file unformatted is held on `boundary-scope-escape`.
- No hold produced by the format check alone reads `boundary-scope-escape`.

**Rejected by the designer:**
- Keeping the `fence` step and distinguishing the cause in its detail text: readers would have to parse prose to route.
- Reusing `obstacle-trunk` or a `fixer-main-*` item: those clear on trunk proof, and an unformatted file is repaired by one small edit that names its files.
- Sending inherited refusals to the whale or the owner: the repair is mechanical, and [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) keeps mechanical failures away from the owner.

---

<a id="13-decision-ledger"></a>

## Decision Ledger

**Who decided each row.** Standing owner rulings that bound this design ([`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger), [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2), `D-PSS1`, `R-OD1`, `R-GP2`, [`OQ-GP6`](./tillr-graph-is-the-path.md#decision-ledger), the 2026-12-04 ladder ruling as updated on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), [§2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions), [§1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner), and [§3.10](../reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm), and the 2026-12-22 removal of automatic post-gate trunk revert in [§3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)) are quoted and cited in [Section 1.3](#13-standing-owner-rulings-that-govern-this-design) and remain owned by their source documents' ledgers. Every row below (`D1` through `D21`, `D-ADFT1`, `D-OAQ1`, and `D-FMT1`) is **the designer's decision, never an owner ruling, and the owner may overturn any of them** ([`D-PR2`](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D1"></a>[`D1`](#D1) | **Designer's decision; the owner may overturn this.** Separate policy authority from criteria freeze: acceptance criteria and policies are immutable to the seat executing against them and amendable with recorded provenance by the authority level above (`plan`, `design`, or `owner`, aligned with [`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)). | 2026-11-03; aligned 2026-11-27 | [Section 2.2](#22-governing-principles), [Section 3.2](#32-separating-criteria-freeze-from-policy-authority-d1) | Partly: workers cannot self-amend criteria, `design` amends item blocks on `OBSTACLE: definition` (`blocked.go`), and `SupersedeCriterion` (`item.criterion-superseded`) is built in [`tools/tillr-item/item/supersede.go`](../../tools/tillr-item/item/supersede.go) (`tools/tillr-item/internal/cli/cli.go`, `tools/tillr-drain/internal/criterionsupersession/`); typed policy-ledger authority checks are not built |
| <a id="D2"></a>[`D2`](#D2) | **Designer's decision; the owner may overturn this.** Four-level authority ladder (`worker` < `plan` < `design` < `owner`), distinct from retired per-seat model escalation (`CheckEscalate` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go) refuses non-empty `escalate` lists) and excluding the operator (`R-OD1`); how `plan`-level conflicts route on single-worker items is [`OQ-ECL5`](#OQ-ECL5). | 2026-11-03; aligned 2026-12-02, 2026-12-23 | [Section 3.1](#31-the-four-authority-levels) | Partly: `build -> design -> whale` (with owner decisions published as `OQ-*` questions holding on `question-open`), whale-bound `access` holds, and `delivery` fork restaging are built (`internal/triage/obstacle.go`, `internal/escalation/whale.go`, `blocked.go`, `obstacle_hold.go`); no separate `plan` conflict stop is built |
| <a id="D3"></a>[`D3`](#D3) | **Designer's decision; the owner may overturn this.** Replace ad-hoc `blocked` strings with an append-only structured `item.conflict` record carrying conflict subkind (`contradiction`, `ambiguity`, `gap`), cited sources/policies, candidate resolutions, and non-binding leaning. | 2026-11-03; aligned 2026-12-02 | [Section 4.1](#41-what-is-stored-today-and-what-d3-extends) | Partly: `item.conflict` (`tools/tillr-item/item/conflict.go`), closed seven-kind `OBSTACLE:` reports with optional `DECISIONS:` (`tools/tillr-drain/internal/triage/obstacle.go`), and `cited_decisions` snapshotting (`internal/settleddecisions/`) are built; `subkind`, `policies_checked`, and `candidate_resolutions` are not |
| <a id="D4"></a>[`D4`](#D4) | **Designer's decision; the owner may overturn this.** Route specification conflicts mechanically from cited policy `authority`, protected path matches, and [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) scope rules - never by the raising worker's guess - with `design` preparing owner packets rather than deciding `owner`-authority questions, and temporary permission/fence grants retired under [`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger). | 2026-11-03; aligned 2026-12-02 | [Section 5](#5-escalation-routing) | Partly: obstacle-kind and item-provenance routing (`reportedBlock` in `blocked.go`), first-conflict settled-decision bypass ([`tillr-settled-decision-conflicts.md`](../reference/tillr-settled-decision-conflicts.md)), and `conflict-answer@v1` pre-landing checks (`internal/conflictcheck/`) are built; general policy-authority lookup is not |
| <a id="D5"></a>[`D5`](#D5) | **Designer's decision; the owner may overturn this.** On conflict, release the running-agent slot immediately while preserving the item's worktree and session handle (`R-GP2`, `D-JL13`), land design/question commits on `main` ahead of the item ([`OQ-GP6`](./tillr-graph-is-the-path.md#decision-ledger)), and resume the worker on a trunk holding the answer (`D-JL32`). | 2026-11-03; aligned 2026-11-27 | [Section 4.2](#42-raising-discipline-and-slot-release-d5) | Yes (`conflictDecision` and `reportedBlock` in `tools/tillr-drain/drain/blocked.go`) |
| <a id="D6"></a>[`D6`](#D6) | **Designer's decision; the owner may overturn this.** Represent machine-checked policies as Markdown files with typed YAML frontmatter (`id`, `authority`, `applies_to`, `invariants`, optional `parameter` with `canonical_source`, and optional `triggers`), governed by [`OQ-ECL1`](#OQ-ECL1)–[`OQ-ECL3`](#OQ-ECL3) and [`OQ-ECL7`](#OQ-ECL7). | 2026-11-03 | [Section 6.1](#61-the-policy-ledger-d6-d7) | No |
| <a id="D7"></a>[`D7`](#D7) | **Designer's decision; the owner may overturn this.** Require plans/staging to bind applicable policy `parameter` values as typed fields rather than free prose so invalid or drifting values fail before `build`. | 2026-11-03 | [Section 6.1](#61-the-policy-ledger-d6-d7) | No |
| <a id="D8"></a>[`D8`](#D8) | **Designer's decision; the owner may overturn this.** Run four deterministic zero-LLM checks before review: `C1` (plan parameter vs policy), `C2` (canonical-source code/config drift), `C3` (brief trigger-lexicon scan), and `C4` (policy-ledger modification provenance guard, rollout per [`OQ-ECL6`](#OQ-ECL6)). | 2026-11-03; aligned 2026-11-27 | [Section 6.2](#62-four-deterministic-checks-before-review-d8) | No |
| <a id="D9"></a>[`D9`](#D9) | **Designer's decision; the owner may overturn this.** Run post-gate compliance review in a fresh session (`D-PSS1`) over `{id, invariants}` summaries of path-matched policies after `C1`–`C4` pass, aligned with [the compliance officer](./tillr-design-document-check.md) and [diff review](./tillr-diff-review.md). | 2026-11-03; aligned 2026-11-27 | [Section 7.1](#71-reviewers-check-residual-semantic-compliance-after-c1c4-d9) | No (tracked with [`tillr-design-document-check.md`](./tillr-design-document-check.md) and [`tillr-diff-review.md`](./tillr-diff-review.md)) |
| <a id="D10"></a>[`D10`](#D10) | **Designer's decision; the owner may overturn this.** Keep the policy corpus and casebook out of worker prompts; inject only `ObstacleContract` plus one-line derived stop triggers for path-matched policies. | 2026-11-03 | [Section 7.2](#72-workers-receive-narrow-stop-triggers-not-the-policy-corpus-d10) | Partly: `ObstacleContract` is injected (`internal/triage/obstacle.go`); per-policy derived stop triggers are not |
| <a id="D11"></a>[`D11`](#D11) | **Designer's decision; the owner may overturn this.** Present owner-routed conflicts as one-screen decision packets with bounded options and a non-binding designer leaning ([`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger) forbids auto-applying unanswered leanings), delivered per [`OQ-ECL4`](#OQ-ECL4). | 2026-11-03; aligned 2026-11-27, 2026-12-23 | [Section 8](#8-the-owner-interface) | Partly: Vantage `question` directives (`status = "question"`, held on `question-open`) are built (`NEXT-ACTOR: owner` without a committed question routes to `whale`); structured multi-option conflict cards are not |
| <a id="D12"></a>[`D12`](#D12) | **Designer's decision; the owner may overturn this.** Store precedent-setting conflict resolutions and owner corrections in a casebook indexed by policy `id` and `applies_to` globs for planners and designers. | 2026-11-03 | [Section 9.1](#91-the-precedent-casebook-d12) | No |
| <a id="D13"></a>[`D13`](#D13) | **Designer's decision; the owner may overturn this.** Record each conflict's escalation trajectory (`origin_level -> resolved_by_level` and missed earlier check) so recurring paths tighten `C1`–`C3` and stop triggers. | 2026-11-03; aligned 2026-11-27 | [Section 9.2](#92-escalation-trajectory-feedback-d13-and-replay-drills-d14) | Partly: `item.conflict` transitions (`conflict.go`) and `drain-repeated-item-conflicts` ([`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)) are built; missed-defence root-cause tags are not |
| <a id="D14"></a>[`D14`](#D14) | **Designer's decision; the owner may overturn this.** Prove the ladder with one end-to-end replay drill per policy class (`owner` parameter, `design` invariant, and `C3` ambiguous brief), starting with `upstream.follow-ref`, and gate `C4` hard refusal per [`OQ-ECL6`](#OQ-ECL6). | 2026-11-03 | [Section 9.2](#92-escalation-trajectory-feedback-d13-and-replay-drills-d14), [Section 12](#12-the-motivating-case-replayed) | No |
| <a id="D15"></a>[`D15`](#D15) | **Designer's decision (originally implementing the 2026-12-04 ladder ruling; the direct `owner` conflict/obstacle promotion rung was superseded on 2026-12-19 by [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), which retires `conflict-owner` and `obstacle-owner` and routes genuine owner decisions to design `OQ-*` open questions / `question-open` and machinery or repeat failures to `conflict-whale` or `drain`); the owner may overturn this.** Originally unified conflict and hold paths onto `worker -> designer -> whale (if active/available) -> owner` by adding `WaitingOn = "whale"`, conflict `Status = "whale"`, and `ReasonConflictWhale = "conflict-whale"`, checking whale presence via `foreground_delivery` (`tools/tillr-drain/internal/escalation`), with a `30m` bound (`whale_escalation_bound`). | 2026-12-04; owner rung superseded 2026-12-19 | [Section 3.3](#33-unified-operational-escalation-ladder-d15), [Section 5.2](#52-escalation-flow-across-seats) | Yes (`RouteEscalation` in `tools/tillr-drain/internal/escalation/whale.go`, `whale` conflict status in `tools/tillr-item/item/conflict.go`, and `ReasonConflictWhale` in `tools/tillr-drain/internal/drainmodel/constants.go`; retired-owner-hold tests updated in `7382f964` and `d73ae026`) |
| <a id="D16"></a>[`D16`](#D16) | **Designer's decision (originally implementing the 2026-12-04 ladder ruling; direct `owner` conflict/obstacle holds were subsequently retired on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn this.** Migrated the 19 production `WaitingOn = "owner"` sites across `tools/tillr-drain/drain/` (`blocked.go`, `repeated_ending.go`, `loop.go`, `document_prerequisite.go`, `design_repeat.go`, `owner_question.go`) plus the 2 `tools/tillr-drain/internal/amendment/` sites (`left_undone.go`, `settle.go`) onto `RouteEscalation`. | 2026-12-04; owner holds retired 2026-12-19 | [Section 5.4](#54-migration-of-all-19-waitingon--owner-sites-in-toolstillr-draindrain-plus-2-in-internalamendment-d16) | Yes (`RouteEscalation` wired across `tools/tillr-drain/drain/`, with `conflict-owner` and `obstacle-owner` subsequently retired under the 2026-12-19 update to [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)) |
| <a id="D17"></a>[`D17`](#D17) | **Designer's decision (implementing the executable-handler invariant in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn this.** Extend `holdrules.Rule` with closed `HandlerKind` (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history`), `HandlerID`, and `HumanPhrase` fields while demoting `Mover` to human-readable display text only (with `node-answer-unread` classified as `HandlerWhale` / `rung:whale` because `unreadAnswerHold` in `workflow_order.go` is a live production writer). | 2026-12-04; amended 2026-12-05 | [Section 13.3](#133-complete-hold-reason-executable-handler-table-all-160-existing-reasons-plus-conflict-whale), [Section 14.1](#141-structured-handler-fields-on-holdrulesrule-d17) | Yes (`holdrules.Rule` in `tools/tillr-drain/holdrules/holdrules.go`) |
| <a id="D18"></a>[`D18`](#D18) | **Designer's decision (implementing the executable-handler invariant in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn this.** Export live `LoopHandlerRegistry`, `SeatHandlerRegistry`, `ItemStateHandlers`, and `ConflictStateHandlers` maps from `tools/tillr-drain/drain` (backed by `internal/escalation` obeying `TestArchitecture`) so every non-terminal state's `HandlerID` resolves directly to executable Go code. | 2026-12-04 | [Section 14.2](#142-live-handler-registries-in-tillr-drain-d18) | Yes (exported in `tools/tillr-drain/drain/why.go`) |
| <a id="D19"></a>[`D19`](#D19) | **Designer's decision (implementing the executable-handler invariant in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn this.** Enforce the executable-handler invariant in CI via `TestContractEveryNonTerminalStateHasExecutableHandler` (covering item states, conflict states, all hold reasons, banning prose-only `drain;` movers, and AST-verifying zero live writers for `HandlerHistory` entries) and `TestNoUnapprovedDirectOwnerWaitingOn` in `tools/tillr-drain/contract_test.go`. | 2026-12-04 | [Section 14.3](#143-contract-and-ast-tests-in-ci-d19) | Yes (`TestNoUnapprovedDirectOwnerWaitingOn` and `TestContractEveryNonTerminalStateHasExecutableHandler` in `tools/tillr-drain/contract_test.go`) |
| <a id="D20"></a>[`D20`](#D20) | **Designer's decision (applying the 2026-12-19 updates to [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), [§2.6](../reference/operating-rulings.md#26-consumer-ticket-priority-and-tracked-open-questions), and [§1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)); the owner may overturn this.** Reclassify 21 rows in `holdrules.Rules` (`tools/tillr-drain/holdrules/holdrules.go`; 20 if [`D-OD18`](./operator-decisions-inside-tillr.md#D-OD18) lands first and carries `obstacle-access`) off retired owner rungs and non-answerable question holds onto owner-visible (`rung:owner:parked` for manual `blocked`, splitting automatic dependency/named-wait/blast-radius writers in `plan.go`/`pass.go` onto `HandlerDrain` / `drain:awaitDependency`; `rung:owner:condition` for `condition-wait`), `HandlerWhale` (`obstacle-access`, `no-policy`, `design-doc-missing`, `trunk-rewritten`, `blocker-landing-not-on-trunk`, `complete-item-declined`, `retry-judged`, `retry-unjudged`), `HandlerDesigner` (`dependency-cycle`, updating `outcomeToResult` in `internal/depgraph/depgraph.go` so cycle repair names the designer and publishes a separate `OQ-*` on `question-open` if an owner trade-off is needed; `judge-defective`, `no-fence`, `prose-criteria-count`, `workflow-size-budget`, `owner-only-owed`), or `HandlerHistory` (`conflict-owner`, `obstacle-owner`, `retry-stale`, `awaiting-oq-qm2`, `awaiting-oq-qm3`); align `ReasonOwnerWait` in `internal/capacity/capacity.go`; narrow `holdrules.OwnerHandlerIDs` to `rung:owner:question`, `rung:owner:parked`, and `rung:owner:condition`; remove the two retired `internal/amendment` entries from `TestNoUnapprovedDirectOwnerWaitingOn`; fix `findHistoryReasonWriters` stack popping on `n == nil`; and regenerate `hold-rules.json`. **Rejected:** keeping `rung:owner:decision`, `rung:owner:access`, or non-answerable graph-defect/history rows on `rung:owner:question`. | 2026-12-22, designer; reconciled 2026-12-23 | [Section 13.4](#134-reclassifying-the-owner-kind-hold-rules-d20), [Section 14.2](#142-live-handler-registries-in-tillr-drain-d18), [Section 14.3](#143-contract-and-ast-tests-in-ci-d19) | No |
| <a id="D21"></a>[`D21`](#D21) | **Designer's decision, made while answering a filed-request definition conflict; the owner may overturn it.** Every row of `holdrules.Rules` and `Unknown` declares one bucket (`ready`, `waiting`, `deferred`, `needs-owner`, `faulted`) and one next mover (`drain`, `mechanic`, `owner`), beside the unchanged `Class`, `HandlerKind` and `HandlerID`. `needs-owner` is a closed allowlist (`question-open`, `question-blocked`, `question-blocked-external`, `condition-wait`) that a pure classifier grants only on evidence passed by the caller; without it the result is `faulted` / `mechanic`. **Rejected:** accepting only an `item_question_waits` row, which would mark real published questions as faults; reading the store from `holdrules`, which is a leaf package; and replacing `Class`, which display surfaces still use. | 2026-12-25, designer | [Section 13.5](#135-every-hold-rule-declares-one-bucket-and-one-next-mover-d21) | Yes (`67b3776f`) |
| <a id="D-ADFT1"></a>[`D-ADFT1`](#D-ADFT1) | **Designer's decision, made while answering filed-request definition conflicts; the owner may overturn it.** `Loop.closingCheckAlreadyOnTrunk` in [`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go) loads the item's recorded amendments and criterion replacements (`amendment.CriterionReplacementsForItem`) and renders `amendment.FormatVerifierAmendmentSection` into the `verify` brief alongside `item.RequestWords`, and `EvidenceClaimsAlreadyFixed` (`alreadyFixedPhrase` in [`tools/tillr-drain/internal/docintake/definition_already_fixed.go`](../../tools/tillr-drain/internal/docintake/definition_already_fixed.go)) recognizes `"already satisfied"`. **Rejected:** mutating `request_words` on deferred follow-ups to strip the parent paragraph, which violates Principle P1. | 2026-12-20, designer | [Section 15.2](#152-carry-active-amendments-into-loopclosingcheckalreadyontrunk-d-adft1) | No |
| <a id="D-OAQ1"></a>[`D-OAQ1`](#D-OAQ1) | **Designer's decision, made while answering a filed-request definition conflict; the owner may overturn it.** Generalize `Loop.settleWorkflowOwnerQuestion` ([`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go)) so any write-capable `design`-seat agent node with `NEXT-ACTOR: owner` and a committed open Vantage `OQ-*` in configured `document_paths` (evaluated before `!readableFooter(footer)` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) publishes via `Loop.settleOwnerQuestionCut` into `item.Conflict{Status: "question", WaitingOn: "owner", QuestionRef: "<doc>#<OQ-ID>"}` (`ReasonQuestionOpen`, `HandlerOwner` / `"rung:owner:question"`), synthesizing `d.BlockConflict` when `nil`; keep `holdrules.Rules["node-answer-unread"]` as `HandlerWhale` / `"rung:whale"` ([`D17`](#D17)); and extend `unreadAnswerHold` ([`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go)) to yield to live `whale` conflicts alongside `owner`/`question` conflicts. **Rejected:** emitting direct `conflict-owner` / `waiting_on=owner` holds without a committed Vantage `OQ-*` (forbidden by [Operating rulings Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)) or reclassifying `node-answer-unread` as `HandlerOwner`. | 2026-12-22, designer | [Section 16.2](#162-settlement-and-hold-precedence-contract-d-oaq1) | No |
| <a id="D-FMT1"></a>[`D-FMT1`](#D-FMT1) | **Designer's decision, made while answering a filed-request definition conflict; the owner may overturn it.** A write node refused only by the declared format check records the step `format-refusal`, never `fence`. When the item changed a listed file, the item holds on `format-refusal` for its worker; when it changed none, it waits uncharged on one deduplicated `defect-*` item for the format command. **Rejected:** detail text on `fence`, `obstacle-trunk` / `fixer-main-*`, and whale or owner holds. | 2026-12-25, designer | [Section 17.3](#173-routing-contract) | No |
| <a id="OQ-ECL2"></a>[`OQ-ECL2`](#OQ-ECL2) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - standard drift-guard engineering; owner may overturn).** Name the gate's copy as canonical now and watch both duplicate locations until consolidated (Option A). | 2026-12-02, designer | [Section 6.2](#62-four-deterministic-checks-before-review-d8) | No |
| <a id="OQ-ECL3"></a>[`OQ-ECL3`](#OQ-ECL3) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - settled by 2026-11-19 provenance rulings; owner may overturn).** Draft only; an unrecorded owner-level policy takes effect only after owner ratification (Option A). | 2026-12-02, designer | [Section 5](#5-escalation-routing) | No |
| <a id="OQ-ECL4"></a>[`OQ-ECL4`](#OQ-ECL4) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - standard notification engineering; owner may overturn).** Batch non-blocking owner questions in the review queue and push an immediate alert only when an active item or its dependents stall on the owner (Option A). | 2026-12-02, designer | [Section 8](#8-the-owner-interface) | No |
| <a id="OQ-ECL5"></a>[`OQ-ECL5`](#OQ-ECL5) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - standard routing engineering; owner may overturn).** Route plan-level conflicts on items without a separate planner directly to the `design` seat (Option A). | 2026-12-02, designer | [Section 5](#5-escalation-routing) | No |
| <a id="OQ-ECL6"></a>[`OQ-ECL6`](#OQ-ECL6) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - standard gate rollout engineering; owner may overturn).** Warn during the initial replay drills, then switch the policy-ledger modification guard (`C4`) to hard gate refusal once drills pass with zero false positives (Option A). | 2026-12-02, designer | [Section 6.2](#62-four-deterministic-checks-before-review-d8) | No |
| <a id="OQ-ECL7"></a>[`OQ-ECL7`](#OQ-ECL7) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) - standard incremental migration engineering; owner may overturn).** Convert existing prose rules into typed policy-ledger entries on first touch, starting with `upstream.follow-ref` as the proving case (Option A). | 2026-12-02, designer | [Section 6.1](#61-the-policy-ledger-d6-d7) | No |

---

## Open Questions

1. <a id="OQ-ADFT1"></a>💬 **OQ-ADFT1: When a deferred follow-up's amended scope is already satisfied on trunk, should a verified `resolved-elsewhere` transition satisfy the deferral automatically without owner `ReleaseDeferred`, and how should `tillr-drain` stop looping when `closingCheckAlreadyOnTrunk` cannot run?**

   A deferred follow-up request carries its parent request's full `request_words` verbatim (`recordDeferrals` in [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go)). When the deferred work has already landed on trunk - as in the motivating `skip-gate-on-objection-ending` follow-up (`de797b693b52`, `e18b0b8299f1`) and `watch-exempt-sync-design-resolved-elsewhere` follow-up (`de797b693b52`, `4c4563fa653c`) - [Principle P3](../reference/tillr-request-amendment.md#11-standing-principles) (`ReleaseDeferred` / `ReadDeferralSummary` only counting `landed` and released `closed` follow-ups) collides with [Landing principle 10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall) (`Loop.resolveVerifiedAlreadyOnTrunk` transitioning to `StateResolvedElsewhere`), and an empty or unamended `claimCheck` from `Loop.closingCheckAlreadyOnTrunk` cycles indefinitely across `build`, `design`, `conflict-whale`, and `escalation.PromoteWhaleBound` ([Section 15](#15-closing-amended-deferred-follow-ups-already-satisfied-on-trunk-d-adft1)).

   - **Option A (verified `resolved-elsewhere` satisfies the deferral; whale/drain closes when `verify` is unavailable):** Extend `ReadDeferralSummary` and `ReadDeferralOrigin` in [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go) to treat `State == "resolved-elsewhere"` (carrying a trunk-commit `MoveReceipt` from `resolveVerifiedAlreadyOnTrunk` or an operator receipt) as delivered alongside `landed`, without setting `NeedsOwner` or requiring `ReleaseDeferred`. Apply [`D-ADFT1`](#D-ADFT1) so `closingCheckAlreadyOnTrunk` judges against the active amendment and recognizes `"already satisfied"`. When `closingCheckAlreadyOnTrunk` returns an empty `claimCheck` on a repeat already-on-trunk claim (e.g., `verify` seat unmapped), hold on a named non-looping drain/tooling fault rather than cycling through `build` → `design` → `PromoteWhaleBound`. For the motivating follow-ups, close `skip-gate-on-objection-ending` (`de797b693b52`, `e18b0b8299f1`) and `watch-exempt-sync-design-resolved-elsewhere` (`de797b693b52`, `4c4563fa653c`) as `resolved-elsewhere`.
   - **Option B (keep owner `ReleaseDeferred` mandatory for every non-`landed` deferred follow-up):** Keep `ReadDeferralSummary` counting only `landed` and owner-released `closed` follow-ups. Even when `closingCheckAlreadyOnTrunk` confirms the work is already on trunk, a deferred follow-up requires an explicit `tillr item release-deferred <followup-id> --owner-words <dated-verbatim-quote>` (or surfaces `NeedsOwner = true` after transitioning to `resolved-elsewhere` so the owner still reviews the parent's deferral accounting). Apply [`D-ADFT1`](#D-ADFT1) and stop `PromoteWhaleBound` from bouncing an already-diagnosed empty-`claimCheck` conflict back to `design`.
   - **Option C (allow `no_change` on already-landed deferred follow-ups to settle via `resolveKindElsewhere` with receipt):** In addition to [`D-ADFT1`](#D-ADFT1) and treating `resolved-elsewhere` as delivered in `ReadDeferralSummary`, relax `allowsSingleWorkerNoChange` (and `planned-build@v1` `work` stage settlement) in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) so a build worker on an amended conflict-returned request whose scope explicitly confirms already-landed trunk commits can end cleanly via `no_change` citing those ancestor commits, verified by the same read-only check before transitioning to `resolved-elsewhere`.

   <!-- vantage: question id=OQ-ADFT1 leaning="Option A: it upholds Landing principle 10 (already-on-trunk work closes itself) and prevents deferred follow-ups from stalling parent summaries or burning quota in build/design/whale loops, while preserving ReleaseDeferred for genuinely dropped cases." -->

   _Leaning:_ Option A. It upholds [Landing principle 10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall), keeps `ReleaseDeferred` strictly for genuinely dropped or unbuilt deferred cases (honoring [Principle P3](../reference/tillr-request-amendment.md#11-standing-principles)), and stops already-landed deferred follow-ups from spinning through `build`, `design`, and `PromoteWhaleBound`.

   **Answer:**
   > _(empty - fill in when decided)_

2. <a id="OQ-ECL1"></a>💬 **OQ-ECL1: When a repository maintains a patched fork of an upstream project such as `earendil-works/pi`, should that fork follow the newest upstream release tag or upstream `main`?**

   A worker told to *"base on upstream's latest"* faces two incompatible targets: the newest cut release tag, or the moving tip of `main`. Tillr's fork-rebase lander already supports release-following forks, whereas tracking a branch tip requires rebasing outside automated release requests. Settling `upstream.follow-ref` fixes both the standing fork rule and the first proving policy in the ledger; leaving it unset leaves fork rebases without a ratified target.

   - **A - Follow the newest upstream release tag.** Automated rebase items advance only when upstream cuts a release, keeping unreleased `main` churn out of the fork; pulling an unreleased upstream commit takes an explicit one-off exception from you.
   - **B - Follow upstream `main`.** The fork tracks upstream's tip directly and picks up upstream changes immediately, at the cost of rebasing and resolving conflicts against unreleased commits whenever `main` moves.

   <!-- vantage: question id=OQ-ECL1 leaning="A - release tags move intentionally and match the release-following rebase path already built in the lander, whereas tracking main imports every unreleased upstream break." -->

   _Leaning:_ A - release tags move intentionally and match the release-following rebase path already built in the lander, whereas tracking `main` imports every unreleased upstream break.

   **Answer:**
   > _(empty - fill in when decided)_
