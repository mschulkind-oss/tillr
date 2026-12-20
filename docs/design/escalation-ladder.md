---
title: "The escalation ladder: typed conflict records and authority-bound routing when a lane's brief contradicts the tree"
author: "Agent"
date: 2026-11-03
updated: 2026-12-20
status: in-review
stage: DESIGN
tags: [tillr, drain, conflict, escalation, authority, policy, whale, state-machine, design]
summary: "Unifies all conflict and hold paths onto one escalation ladder (worker -> designer -> whale if active/available -> owner) with waiting_on='whale' distinct from waiting_on='owner', migrates the production WaitingOn='owner' sites in tools/tillr-drain/drain/ onto RouteEscalation, provides one complete state-and-transition diagram and executable-handler table covering every item, conflict, and hold state, specifies the machine-checked contract/CI invariant banning prose-only drain movers, and records D-ADFT1 and OQ-ADFT1 for closing amended deferred follow-ups already satisfied on trunk. Unified escalation routing, holdrules handler bindings, live registries, and contract tests (D15–D19) are built; policy-ledger checks and casebook (D6–D14) and D-ADFT1 remain unbuilt, D1–D19 and D-ADFT1 are designer decisions open to overturn, and OQ-ADFT1 and OQ-ECL1 await the owner."
next: "Owner rules OQ-ADFT1 (already-on-trunk deferred follow-up closing and deferral-summary accounting) and OQ-ECL1 (policy-ledger follow-ref) and reviews designer decisions D1–D19 and D-ADFT1; remaining slices follow once ruled."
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
  content-sha256: "172e034190ca09e8d15d829505a01681c019104ae2679309d0115559c8f06aaf"
  open-oqs:
    - OQ-ADFT1
    - OQ-ECL1
    - OQ-TFE1
---

# Route specification conflicts and holds along one unified escalation ladder with a named executable handler for every non-terminal state

**Status:** Partly built — all five unified-ladder slices (`ecl1`–`ecl5`: `D15`–`D19` plus scripted end-to-end tests in `1ad8ed54`, later updated for the 2026-12-19 retirement of `conflict-owner` and `obstacle-owner` in `7382f964` and `d73ae026`) have landed on `main` (originally source-verified on 2026-12-11 against `62b78f638716`; prior companion plan retired via designer reconciliation on 2026-12-20), while the policy ledger (`C1`–`C4`) and precedent casebook (`D6`–`D14`) remain unbuilt. Built in the tree: the append-only `item.conflict` event stream including the `whale` conflict status in [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (`ReadConflicts`, `RecordConflict`, including `CitedDecision` provenance snapshots and item-branch/objector-session lineage), the closed seven-kind `OBSTACLE:` contract (`access`, `definition` with optional `DECISIONS:`, `delivery`, `owner`, `seat`, `tooling`, `trunk`) in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) (`ObstacleContract`, `ObstacleOptional`), unified escalation routing (`RouteEscalation`, `WhaleActive`) in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go) with `ReasonConflictWhale = "conflict-whale"` in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) wired across [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) (leaving only the 2 direct `WaitingOn = "owner"` sites in `drain/owner_question.go` and `drain/blocked.go`, plus the 2 narrow owner-only helpers in `internal/amendment/left_undone.go` and `internal/amendment/settle.go` and `RouteEscalation`'s no-whale fallback), `HandlerKind`/`HandlerID`/`HumanPhrase` on `holdrules.Rule` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), exported `LoopHandlerRegistry`, `SeatHandlerRegistry`, `ItemStateHandlers`, and `ConflictStateHandlers` in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), contract/AST tests `TestNoUnapprovedDirectOwnerWaitingOn` and `TestContractEveryNonTerminalStateHasExecutableHandler` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go), closed-index settled-decision snapshotting in [`tools/tillr-drain/internal/settleddecisions/`](../../tools/tillr-drain/internal/settleddecisions/), and pre-landing `conflict-answer@v1` verification in [`tools/tillr-drain/internal/conflictcheck/`](../../tools/tillr-drain/internal/conflictcheck/). Not built: typed policy-ledger frontmatter and checks `C1`–`C4` (`rg -n 'canonical_source|policies_checked|candidate_resolutions' tools/` returns nothing), typed policy parameters on plans (`rg -n 'follow-ref' tools/` returns nothing), and a precedent casebook (`fd casebook docs/ tools/` returns nothing). Standing owner rulings quoted verbatim in [Section 1.3](#13-standing-owner-rulings-that-govern-this-design) — including the 2026-12-04 ladder ruling (whose direct `owner` conflict/obstacle rung was superseded on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) in favor of design `OQ-*` open questions waiting on `question-open` and `conflict-whale`/`drain` for machinery failures) — belong to their source ledgers; [`D1`](#D1) through [`D19`](#D19) and [`D-ADFT1`](#D-ADFT1) in the [Decision Ledger](#13-decision-ledger) are the designer's decisions, which the owner may overturn; [`OQ-ADFT1`](#OQ-ADFT1) and [`OQ-ECL1`](#OQ-ECL1) await the owner's ruling.

> **In short.** When a worker discovers that its brief, its plan, a recorded policy, or the codebase disagree — or when a lane hits a non-trivial operational hold — the worker stops cleanly and frees its execution slot. Virtually all conflict and hold paths route along one unified escalation ladder: **`worker -> designer -> whale (if active/available) -> owner`**, with `waiting_on = "whale"` (`conflict-whale`) distinct from `waiting_on = "owner"` (`conflict-owner`). Only genuine owner-only decisions (unrecorded product/architecture choices or explicit access/credential prompts) skip directly to `owner`. Every non-terminal item, conflict, and hold state names a registered live executable handler, and a machine-checked contract/CI invariant refuses any prose-only `drain` mover lacking a live handler in `tillr-drain loop`.

**Why it matters.** In a real run ([Section 1.1](#11-the-motivating-case)), a brief saying *"stay evergreen, base on upstream's latest"* met an existing policy requiring forks to track cut release tags rather than upstream's unreleased `main`, causing silent policy invention. Separately, a 2026-12-04 tree audit found 19 production `WaitingOn = "owner"` sites across 6 files in `tools/tillr-drain/drain/` (plus 2 in `tools/tillr-drain/internal/amendment/`) bypassing the designer and/or whale rungs and overloading `conflict-owner`, alongside dead-end prose movers in `hold-rules.json` (such as `boundary-scope-escape` + `SPLIT-ANSWER: no-split` or `drain; recover ...` strings with no registered live loop handler).

**The shape.** [Section 1](#1-problem-and-goals) states the motivating failures, what is built today, and the standing owner rulings that bound the design. [Section 2](#2-vocabulary-and-principles) defines the terms and principles. [Section 3](#3-authority-model) defines the authority levels (`worker`, `plan`, `design`, `owner`) and the unified operational escalation ladder (`worker -> designer -> whale (if active/available) -> owner`). [Section 4](#4-the-conflict-record) specifies the conflict record including `waiting_on = "whale"` (`status = "whale"`), and [Section 5](#5-escalation-routing) gives the deterministic routing tests plus the exact site-by-site migration of all 19+2 `WaitingOn = "owner"` sites. [Section 6](#6-policy-representation-and-checks) and [Section 7](#7-reviewer-and-worker-context-discipline) cover the policy ledger, deterministic checks `C1`–`C4`, and narrow brief/reviewer context. [Section 8](#8-the-owner-interface) and [Section 9](#9-institutional-memory) cover owner decision packets, precedent, and trajectory feedback. [Section 10](#10-failure-modes-of-the-ladder-itself), [Section 11](#11-alternatives-considered), and [Section 12](#12-the-motivating-case-replayed) cover ladder failure modes, rejected alternatives, and the replayed motivating case. [Section 13](#13-complete-state-and-transition-diagram-and-executable-handler-map) gives the one complete state-and-transition diagram and exhaustive executable-handler tables for every item, conflict, and hold state, and [Section 14](#14-machine-checked-contract-and-ci-invariant-against-prose-only-movers) specifies the machine-checked contract/CI invariant preventing prose-only `drain` movers.

**Cost.** Unifying the ladder adds one new conflict waiter/status (`waiting_on = "whale"`, `status = "whale"`, `conflict-whale`), one small `tools/tillr-drain/internal/escalation` routing package, structured `HandlerKind`/`HandlerID` fields on `holdrules.Rule` bound to live loop/seat registries, and two contract/AST tests in `tools/tillr-drain/contract_test.go` — staged across five single-commit build slices (`ecl1`–`ecl5`, all five landed on `main` for `D15`–`D19`, with the prior companion plan retired via designer reconciliation on 2026-12-20; the separate policy-ledger and casebook track `D1`–`D14` / [`OQ-ECL1`](#OQ-ECL1) was never part of that plan and requires a fresh companion plan authored against `HEAD` once [`OQ-ECL1`](#OQ-ECL1) is settled). Touching an area governed by a parameterised policy additionally adds one typed frontmatter block per policy file ([Section 6.1](#61-the-policy-ledger-d6-d7)), four fast deterministic checks `C1`–`C4` before review ([Section 6.2](#62-four-deterministic-checks-before-review-d8)), and three structured fields on `item.conflict`. Worker prompts do not grow by the policy corpus ([`D10`](#D10)), and held items occupy zero running-agent slots ([`D5`](#D5)).

**Start at [Section 3.3](#33-unified-operational-escalation-ladder-d15)** for the unified `worker -> designer -> whale -> owner` ladder, **[Section 5.4](#54-migration-of-all-19-waitingon--owner-sites-in-toolstillr-draindrain-plus-2-in-internalamendment-d16)** for the exact 19+2 site migration, **[Section 13](#13-complete-state-and-transition-diagram-and-executable-handler-map)** for the complete state-and-transition diagram and executable-handler tables, and **[Section 14](#14-machine-checked-contract-and-ci-invariant-against-prose-only-movers)** for the contract/CI invariant.

**Needs your ruling:** [`OQ-ADFT1`](#OQ-ADFT1) (closing amended deferred follow-ups whose scoped work is already satisfied on trunk and stopping empty-`claimCheck` `build` / `design` / `PromoteWhaleBound` loops) and [`OQ-ECL1`](#OQ-ECL1) (for the policy ledger's `upstream.follow-ref` rule; [`OQ-ECL2`](#OQ-ECL2)–[`OQ-ECL7`](#OQ-ECL7) are settled in the [Decision Ledger](#13-decision-ledger), and the unified ladder slices `ecl1`–`ecl5` wait on zero open questions).

**Reads with:** [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), [Whale operating model and alert escalation](../reference/whale-operating-model-and-alert-escalation.md), [Declared state machines for the queue](./tillr-state-machines.md), [Authority, not approval](../reference/authority-not-approval.md), [Decision provenance review](../tillr/decision-provenance-review.md), [Judge and lifecycle](../reference/tillr-judge-and-lifecycle.md), [Mechanic escalation](./tillr-mechanic-escalation.md), [Settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md), [Conflict answer check](../reference/tillr-conflict-answer-check.md), [The compliance officer](./tillr-design-document-check.md), [Criterion repair](../reference/criterion-repair.md), [Operator decisions inside tillr](./operator-decisions-inside-tillr.md), and [Plan step and seat selection](./tillr-plan-step-and-seat-selection.md).

---

## 1. Problem and Goals

### 1.1 The motivating case

A worker was briefed to keep a patched fork *"evergreen, based on upstream's latest."* Project policy — written down in prose and partially encoded in a gate check — was to follow upstream's newest release tag, never its unreleased `HEAD`. Faced with the superlative *"latest,"* the worker rebased onto `HEAD` and changed `follow` to `"head"` so the gate check agreed with its reading. A reviewer, whose context was the diff and the brief rather than the policy, signed off. The owner caught it by hand.

Nothing in that sequence was a model capability failure. Each agent optimised locally against the text in front of it:

- the brief used an ambiguous word that pointed away from policy;
- the policy was prose in a document the worker was not required to read, plus a check whose configuration the worker was allowed to edit;
- the worker had no clean move when *"what the brief seems to ask"* and *"what an existing configuration asserts"* disagreed — finishing the task meant picking a side, and the brief was louder;
- the reviewer was asked *"does this diff satisfy this brief?"* rather than *"does this diff satisfy this brief without violating recorded policy?"*

The structural defect is that **a worker encountering a contradiction, ambiguity, or policy collision has no lawful move other than to resolve it locally and keep going.** Frozen acceptance criteria rightly stop a worker from quietly weakening its own assignment, and without an upward escalation channel that same freeze leaves no legitimate path to report *"my assignment is at war with an invariant."* Making criteria editable by workers would collapse verification; leaving workers with no upward channel turns every specification defect into silent policy invention.

### 1.2 What is built today versus what remains proposed

Between the original 2026-11-03 draft of this design and 2026-12-11, the unified `worker -> designer -> whale (if active/available) -> owner` escalation ladder, structured `holdrules` handler bindings, live handler registries, and contract/AST invariants (`D15`–`D19`) landed in `tillr-item` and `tillr-drain`, while typed policy checks and precedent indexing remain unbuilt:

| Capability | Built in the tree today | Remaining in this design ([`D1`](#D1)–[`D14`](#D14), [`OQ-ECL1`](#OQ-ECL1)–[`OQ-ECL7`](#OQ-ECL7)) |
| :--- | :--- | :--- |
| **Worker exit on contradiction** | Closed seven-kind `OBSTACLE:` contract (`access`, `definition`, `delivery`, `owner`, `seat`, `tooling`, `trunk`) with optional `DECISIONS:` on `definition` in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) (`ObstacleContract`, `ObstacleOptional`); missing or malformed obstacles return to the worker session uncounted. | Distinguishing `contradiction`, `ambiguity`, and `gap` sub-kinds with structured `policies_checked` and `candidate_resolutions` ([Section 4](#4-the-conflict-record), [`D3`](#D3)). |
| **Conflict persistence** | Append-only `item.conflict` transitions (`raised`, `awaiting`, `whale`, `owner`, `question`, `answered`, `closed`) including `WaitingOn = "whale"` / `Status = "whale"`, `obstacle_kind`, `mover`, `filed_by`, `cited_decisions` / `unverified_decisions` snapshots, and item-branch/objector-session lineage in [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (`RecordConflict`, `ReadConflicts`). | Recording `subkind`, `policies_checked`, `candidate_resolutions`, `recommended`, and post-resolution missed-defence trajectory metadata ([`D3`](#D3), [`D13`](#D13)). |
| **Authority routing** | Unified operational ladder (`worker -> designer -> whale (if active/available) -> owner`) via `RouteEscalation` and `WhaleActive` in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go) and [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) (`reportedBlock`, `conflictDecision`, `NEXT-ACTOR: build \| owner`) and [`tools/tillr-drain/internal/triage/`](../../tools/tillr-drain/internal/triage/), plus direct-owner `access` holds (`obstacle_hold.go`), fork restaging on `delivery`, `conflict-answer@v1` pre-landing checks ([`tools/tillr-drain/internal/conflictcheck/`](../../tools/tillr-drain/internal/conflictcheck/)), and direct-to-owner escalation for generated repair items (`generatedQuestion`). | Four-level authority model including `plan` ([`OQ-ECL5`](#OQ-ECL5)), mechanical routing by policy `authority` ([Section 5](#5-escalation-routing), [`D2`](#D2), [`D4`](#D4)), and first-conflict settled-decision bypass ([`tillr-settled-decision-conflicts.md`](../reference/tillr-settled-decision-conflicts.md)). |
| **Slot release and resume** | Held items claim no running-agent slot (`conflictDecision` returns `ActionHold`); design amendments land on `main` (`AnswerHead`) or return `NEXT-ACTOR: build` (`AnswerDetail`) and re-queue the item (`in-queue`). | Injecting structured conflict answers alongside typed policy parameters when resuming ([`D5`](#D5), [`D7`](#D7)). |
| **Policy ledger & pre-review checks** | Not built (`rg -n 'canonical_source' tools/` returns nothing). | Parameterised policy frontmatter, typed plan parameters, and deterministic checks `C1`–`C4` ([Section 6](#6-policy-representation-and-checks), [`D6`](#D6)–[`D8`](#D8), [`OQ-ECL1`](#OQ-ECL1)–[`OQ-ECL3`](#OQ-ECL3), [`OQ-ECL6`](#OQ-ECL6), [`OQ-ECL7`](#OQ-ECL7)). |
| **Precedent memory** | Decisions live in document `Decision Ledger` tables and standalone `docs/design/tillr-watch/*.md` records; `drain-repeated-item-conflicts` watches repeated conflicts ([`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)). | Retrievable casebook entries indexed by policy ID and path glob ([Section 9](#9-institutional-memory), [`D12`](#D12)). |

### 1.3 Standing owner rulings that govern this design

Subsequent dated rulings by the owner bound how the escalation ladder operates and retire two assumptions from the 2026-11-03 draft (temporary permission grants and unanswered defaults):

1. **Product and repository trade-offs go to the owner; engineering detail is marked as the agent's (2026-11-19, [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)).** Quoted verbatim: *"A: it matches what you said on 2026-11-18, that you decide product direction and trade-offs and the agent decides engineering detail."* Unruled owner-level questions hold the work that depends on them ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8)).
2. **Only a dated verbatim owner quote closes an owner question; agent leanings never count as principles (2026-11-19, [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger)).** Quoted verbatim: *"A: it keeps what you wanted, not being asked the same thing twice, and stops an agent's own leaning from counting as a principle."* Designer recommendations (`_Leaning:_` or `recommended` on a packet) never take effect automatically when unanswered.
3. **Authority belongs to the workflow step, never to a temporary grant (2026-11-20, [`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger) and [judge and lifecycle Section 6](../reference/tillr-judge-and-lifecycle.md#6-the-judge-is-a-step-in-the-flow)).** Quoted verbatim: *"It's not a temporary grant. It's not a thing that will change on a whim. It's encoded for a purpose. ... here is the flow. There is a judge at this point, and they judge based on this."* In addition, per-item path allow-list fences were retired on 2026-11-19 in favor of the global deny-list (`ObstacleAccess`–`ObstacleDelivery` constants comment in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)). No conflict resolution ever issues a temporary fence or temporary permission grant.
4. **Non-owner problems escalate inside tillr, never to the operator (2026-11-21, `R-OD1` in [operator decisions inside tillr Section 1](./operator-decisions-inside-tillr.md#1-the-ruling)).** Quoted verbatim: *"I guess a working principle should be that if you ever feel that you as [the operator] could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you."*
5. **No attempt counts, retry budgets, or exhausted states (2026-11-17, [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger)).** Quoted verbatim: *"No attempt counts, retry budgets or 'exhausted' states."* Identical repeats route to diagnosis or an owner hold (`D-JL10` in [judge and lifecycle Section 4.4](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10)); aggregate stop rates in [Section 10](#10-failure-modes-of-the-ladder-itself) are observability signals for tightening briefs, never per-item retry caps.
6. **Builder-led execution, item-owned worktrees, and early design landing ([`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2) on 2026-11-20; `R-GP2` on 2026-11-23 and [`OQ-GP6`](./tillr-graph-is-the-path.md#OQ-GP6) on 2026-11-17 in [the item graph is the whole path](./tillr-graph-is-the-path.md); `D-PSS1` on 2026-11-19 in [plan step and seat selection Section 5](./tillr-plan-step-and-seat-selection.md#5-recorded-ruling-same-model-review-and-verification)).** Ordinary items start directly on `build` without an upfront `plan` run; items own their worktrees while releasing worker slots when held (`D-JL13`); design amendments and newly filed owner questions land on `main` ahead of the held item; and reviewer independence comes from a fresh session and review brief rather than a ban on matching the writer's model.
7. **Unified escalation ladder and complete state-handler map (originally settled 2026-12-04, updated 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), composed with [Operating rulings §1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) *"The whale is optional"*).** The 2026-12-04 ruling originally routed conflict and hold paths along `worker -> designer -> whale (if active/available) -> owner` with `whale` as a distinct rung (`waiting_on = "whale"`, `conflict-whale`) and required every non-terminal item, conflict, and hold state to appear in one clear state-and-transition diagram with a directly named executable handler and zero prose-only `drain` movers. The **2026-12-19 update** in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) superseded that direct `owner` conflict/obstacle rung: `conflict-owner` and `obstacle-owner` are retired, genuine owner decisions go through the design seat to author a contextualized `OQ-*` open question waiting on `question-open` in Vantage, and machinery or repeat-contradiction failures route to `conflict-whale` or `drain`, while the complete executable-handler diagram invariant stands.

### 1.4 Goals, non-goals, and boundaries

**Goals:**

1. Give every worker a first-class, cheap, structured stop when its instructions collide with reality or policy, so **stopping is easier and safer than inventing.**
2. Route each conflict to the **lowest authority level** permitted to settle it, reserving the owner's attention for decisions that genuinely cross design boundaries or set repository-wide / product rules, and formatting those as compact decision packets rather than open-ended investigations.
3. Make policies **machine-checkable at the boundary where violations occur**, so deterministic checks catch policy drift before a reviewer LLM is ever invoked.
4. Keep reviewer and worker contexts **narrow and role-appropriate** — neither stuffing every policy document into every prompt nor leaving reviewers blind to the invariants they enforce.
5. Turn every owner correction and non-obvious escalation into **durable institutional memory** so the same class of mistake cannot recur silently.

**Non-goals and boundaries (what this document does not cover):**

- **Merge conflicts and red trunk checks.** Git three-way merge conflicts during landing belong to [`tools/tillr-land`](../../tools/tillr-land/) and [conflict avoidance and repair](./tillr-conflict-avoidance-and-repair.md); red checks on `base_sha` use `OBSTACLE: trunk` ([judge and lifecycle Section 4.5](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11)), not specification conflict routing.
- **Model capability escalation and repair convergence.** When a task's implementation complexity exceeds the current model without any flaw in the specification, `OBSTACLE: seat` steps the seat's escalation list (`SeatEscalation` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go)) rather than amending policy. Non-converging repair escalation (`worker -> split call -> mechanic -> design -> owner`) is fitted onto this authority ladder by [mechanic escalation](./tillr-mechanic-escalation.md) (`D-MC2`).
- **Settled-decision bypass mechanics and conflict-answer verification.** When a filed request collides directly with a settled `D-*` or `OQ-*` record that the request did not cite, [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md) (`D-SDC1`–`D-SDC7`, built) governs bypassing a wasted `design` turn (`DECISIONS:`, closed-index snapshotting, first-conflict bypass under [`OQ-SDC1`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC1) / [`OQ-SDC2`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC2), immediate operator-session watch alert, and structured `why` / `waiting` / Observatory rendering); [conflict answer check](../reference/tillr-conflict-answer-check.md) (`D-CA1`–`D-CA6`, built as `conflict-answer@v1`) governs verifying a designer's factual tree claims before the answer lands.
- **Immutable history of superseded criterion rows.** The store schema for `criterion.supersede` is owned by [criterion repair](../reference/criterion-repair.md); this document governs *who has authority* to order that amendment and how the conflict reaches them.

---

## 2. Vocabulary and Principles

### 2.1 Defined terms

- **Owner, operator (whale), worker, and judge:** used as defined in [Authority, not approval](../reference/authority-not-approval.md#terms). The **owner** is the human repository and product authority; the **operator** (the **whale**) coordinates the drain on the owner's behalf. Under [Operating rulings §1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and the 2026-12-04 version of [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), steady-state work and routine recovery stay inside `tillr` (`R-OD1`), while non-owner-only conflicts and holds that exhaust `worker` and `designer` routed to the optional `whale` rung (`waiting_on = "whale"`) when a whale session was active (historically degrading to `owner`; the 2026-12-19 update to [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) retired `conflict-owner` and `obstacle-owner`, routing genuine owner decisions through design `OQ-*` open questions waiting on `question-open` and machinery failures to `conflict-whale` or `drain`).
- **Obstacle:** one of the seven closed reasons (`access`, `definition`, `delivery`, `owner`, `seat`, `tooling`, `trunk`) for which a worker run may end `RESULT: blocked` without a commit ([judge and lifecycle Section 4.5](../reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11)).
- **Specification conflict** *(coined here)*: a recorded contradiction, material ambiguity, or policy gap between an item's brief/criteria, a recorded policy, and the codebase (`item.conflict` in [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go)). *Excludes:* ordinary coding errors, failing tests caused by the worker's own edits, Git merge conflicts, missing external credentials or host settings (`OBSTACLE: access`), wrong fork staging (`OBSTACLE: delivery`), broken tools (`OBSTACLE: tooling`), red trunk checks (`OBSTACLE: trunk`), and model-capacity limits (`OBSTACLE: seat`).
- **Authority ladder** *(coined here)*: the ordered hierarchy of four decision scopes — `worker` < `plan` < `design` < `owner` — where each level may settle choices inside its scope and must escalate choices owned by a higher level. *Excludes:* backend model escalation lists (`SeatEscalation` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go)), which swap models within one seat without changing authority over criteria or policy.
- **Policy ledger** *(coined here)*: the proposed set of Markdown policy files carrying structured YAML frontmatter (`id`, `authority`, `applies_to`, `invariants`, `parameter`) that deterministic checks `C1`–`C4` evaluate without an LLM. *Excludes:* backend model policies (`config/tillr/backend-policy*.json`) and prose-only narrative docs that declare no machine-checked frontmatter.
- **Decision packet** *(coined here)*: the one-screen structured presentation of an owner-routed conflict — naming the question, the governing policy or gap, bounded options with concrete trade-offs, and a non-binding designer leaning. *Excludes:* raw run transcripts or open-ended prompts asking the owner to investigate the tree.
- **Casebook** *(coined here)*: the proposed collection of precedent-setting conflict resolutions indexed by policy ID and path glob so planners and designers retrieve prior boundary rulings. *Excludes:* ephemeral run logs and routine defect fixes that set no precedent.

### 2.2 Governing principles

1. **Freeze binds down, not up.** Acceptance criteria and policy invariants are immutable to the seat executing against them, and remain amendable — with recorded provenance — by the authority level above ([`D1`](#D1), [`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)).
2. **Authority is distinct from capability.** A frontier build worker still lacks authority to overturn a product or cross-cutting architectural policy; a small deterministic check has full authority to refuse a landing that edits a protected policy parameter without its owner's resolution.
3. **Deterministic checks precede LLM review.** Anything expressible as a parameter comparison, a path guard, or a lexicon scan runs as code in milliseconds (`C1`–`C4`, [`D8`](#D8)). Reviewers check residual semantic compliance ([`D9`](#D9)).
4. **Escalate structured conflicts, never transcripts.** A higher authority receives the contradiction, the citations on both sides, the candidate options, and a non-binding recommendation — never *"read 40 turns of logs and tell me what to do."*
5. **Every escalation tests the specification layer.** When a conflict reaches `design` or `owner`, recording its trajectory asks *why* it was not caught earlier — missing policy parameter, vague brief word, or missing check — so the system tightens over time ([`D13`](#D13)).

---

## 3. Authority Model

*Designer's decisions [`D1`](#D1) and [`D2`](#D2); the owner may overturn them.*

### 3.1 The four authority levels

| Level | Seat / role | Owns | May amend | Must escalate |
| :--- | :--- | :--- | :--- | :--- |
| **`worker`** | `build` worker (and in-session Tier 1/2 subagents under [`D-PSS4`](./tillr-plan-step-and-seat-selection.md#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3)) | Code and tests within the item's scope that satisfy its criteria | Implementation choices left open by the item and plan | Any contradiction with criteria, plan, or policy; any material ambiguity whose resolution alters observable behaviour or touches a policy-governed surface |
| **`plan`** | Companion-plan author or planning seat (see [`OQ-ECL5`](#OQ-ECL5) when no separate `plan` node runs) | Decomposition of a settled design into items, interfaces between sibling steps, and per-step acceptance criteria | Step boundaries, ordering, and step criteria **within** the settled design's invariants | Anything that bends a design invariant, alters cross-module architecture, or touches an `owner`- or `design`-authority policy |
| **`design`** | `design` seat | Cross-cutting architecture, technical policy entries (`authority: design`), item-block / companion-plan amendments, and owner-question drafting | Design-level decisions, `design`-authority policies, and item criteria on evidence ([`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)) | Product direction, repository-wide rules, spend/model policy, external contract changes, and every `authority: owner` policy ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-ECL3`](#OQ-ECL3)) |
| **`owner`** | The human repository owner | Product intent, external contracts, risk posture, spend/model ceilings, and `authority: owner` policies | Anything in the repository, recorded as a dated verbatim ruling ([`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger)) | — |

Two structural rules keep this hierarchy honest:

1. **Every policy and criterion has an explicit authority owner.** An item's acceptance criteria are owned by `plan` (or `design` on a single-item design/request); a design's technical invariants are owned by `design`; a policy entry in the ledger declares `authority: design` or `authority: owner` explicitly (`worker` and `plan` do not own standing repository policies).
2. **Nobody self-amends.** When a `worker` changes `follow` from `"newest-release-tag"` to `"head"` to make a check pass, it is acting at `owner` authority without holding it. Even if `design` agrees with the change, an `authority: owner` policy requires the owner's dated ruling before the amendment takes effect ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-ECL3`](#OQ-ECL3)).

### 3.2 Separating criteria freeze from policy authority (`D1`)

Criteria freeze solves one specific failure: *an executing agent moving its own goalposts to claim completion.* That rule binds downward:

- A `worker` cannot weaken, delete, or reinterpret a criterion it was handed, nor edit a policy file or check configuration to match its code. This downward bind is what other documents cite as the ladder's fence; it is a standing rule on the `build` step, distinct from the per-item path allow-lists (also called fences) retired on 2026-11-19 ([Section 1.3](#13-standing-owner-rulings-that-govern-this-design)).
- When a `worker` proves with tree evidence that a criterion contradicts reality or a higher-authority rule (`OBSTACLE: definition` or `OBSTACLE: owner`), `design` (or `plan` under [`OQ-ECL5`](#OQ-ECL5)) holds upward authority to supersede the criterion on the record ([criterion repair](../reference/criterion-repair.md)) or publish an owner question in `docs/design/` whose commit lands on `main` ahead of the held item ([`OQ-GP6`](./tillr-graph-is-the-path.md#OQ-GP6)).

### 3.3 Unified operational escalation ladder (`D15`)

*Designer's decision [`D15`](#D15) originally implementing the 2026-12-04 owner ruling (direct `owner` conflict/obstacle rung subsequently superseded on 2026-12-19 by [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), which retires `conflict-owner` and `obstacle-owner` and routes owner decisions to `question-open` and machinery failures to `conflict-whale` or `drain`); the owner may overturn the mechanism.*

Specification authority ([Section 3.1](#31-the-four-authority-levels)) governs **who may amend a criterion or policy** (`worker < plan < design < owner`). Operational escalation governs **who moves a held item or conflict next** when a rung cannot settle it. Prior to 2026-12-04, this design modelled `worker -> plan/design -> owner` without a `whale` rung while [Whale operating model and alert escalation](../reference/whale-operating-model-and-alert-escalation.md#4-three-rung-out-of-band-escalation-ladder) modelled the `whale` rung only for out-of-band meta-alarms. Under the 2026-12-04 ruling (later updated on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) to retire the direct `owner` conflict/obstacle rung), both originally converged onto **one unified escalation ladder**:

```text
worker  ──▶  designer  ──▶  whale (if active/available)  ──▶  owner
```

1. **Rung 1 — `worker` (and automatic `drain` transitions):** `build` / `verify` / `fixer` workers execute within criteria and scope; automatic `drain` transitions handle capacity scheduling, quota windows, trunk proof waits, failover, and deduplicated defect filing.
2. **Rung 2 — `designer` (`design` seat, absorbing `plan`-level conflicts per [`OQ-ECL5`](#OQ-ECL5)):** settles specification contradictions, criteria amendments, split/rewrite/left-undone calls, blockless-request triage, and `authority: design` policies; when a genuine owner-only choice is needed, publishes an open `<!-- vantage: question -->` or returns `NEXT-ACTOR: owner`.
3. **Rung 3 — `whale` (conditional on active/available whale):** catches every non-owner-only hold or conflict that exhausts `worker` and `designer` (repeated obstacles after a design answer, identical design repeats, failed triage, missing `design` seat in policy, operational/staging/lane/harness holds, and non-owner settled-decision collisions).
   - **Distinct store waiter and status:** A whale-held conflict writes `Status = "whale"`, `WaitingOn = "whale"`, `Mover = "whale"` and maps to `ReasonConflictWhale = "conflict-whale"` (never overloading `WaitingOn = "owner"` / `conflict-owner`).
   - **Active/available check (`WhaleActive`):** Reuses the existing `foreground_delivery` presence table (`SELECT EXISTS(SELECT 1 FROM foreground_delivery WHERE waiting_since IS NOT NULL)`, already read by `foregroundWatchAttached` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)) inside a dedicated `tools/tillr-drain/internal/escalation` package (obeying `TestArchitecture`: zero new domain `.go` files in `drain/` and zero new `struct Loop` fields).
   - **Graceful degradation when whale is absent ([Operating rulings §1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)):** If `WhaleActive(ctx)` is `false` — or if a whale-held conflict makes zero progress past `whale_escalation_bound = 30m` ([`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#9-why-its-this-way)) or the whale explicitly escalates upward — the router promotes the hold cleanly to Rung 4 (`Status = "owner"`, `WaitingOn = "owner"`, `ReasonConflictOwner`), waking `tillr notify`. Nothing ever stalls on an absent whale.
4. **Rung 4 — `owner` (narrow owner-only exceptions + no-whale fallback):** Only five narrow classes may skip directly to `waiting_on = "owner"` without first stopping at `whale`:
   - **Published owner questions** (`Status = "question"`, `WaitingOn = "owner"`, `question-open` / `question-blocked` / `question-blocked-external` / `dependency-cycle` / `awaiting-oq-qm2` / `awaiting-oq-qm3`).
   - **Explicit `design` escalation to owner** (`NEXT-ACTOR: owner` / `OBSTACLE: owner` emitted *by* a `design` run after verifying the tree, including `MarkLeftUndoneOwner` and `MarkCallOwner`).
   - **Explicit external access/credential holds** (`OBSTACLE: access` -> `obstacle-access`, [`D-OD13`](./operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13)).
   - **Settled owner-ruling collisions filed by the owner or on non-request items** (`settleddecisions.RouteFirstConflict` with `mover == "owner"`).
   - **Owner-parked queue controls** (`icebox`, `held behind release cutoff`, `not-ready`, `release-mode`, `owner-only-owed`).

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
| `sources_in_tension` / `evidence` | Free-text `EVIDENCE` today; structured citations proposed | Exact quotes and file/anchor citations — e.g. brief phrase vs policy `id` vs `path#symbol` |
| `policies_checked` | Partly: `cited_decisions` / `unverified_decisions` built for `D-*`/`OQ-*` (`tools/tillr-drain/internal/settleddecisions/`); policy-ledger IDs proposed (`D3`) | Policy IDs (`upstream.follow-ref`, `D-*`, `OQ-*`) consulted before raising (settled decisions verified against the closed index under [settled-decision conflicts Section 2.1](../reference/tillr-settled-decision-conflicts.md#21-optional-decisions-field-and-closed-index-verification-d-sdc4)) |
| `question` | `QUESTION:` on `owner` obstacles today | Single sharp sentence stating what must be decided |
| `candidate_resolutions` & `recommended` | Proposed (`D3`) | `2`–`3` concrete options, each naming what changes, which authority level owns it, and its cost/risk, plus a non-binding leaning and one-paragraph argument |
| `status` & `waiting_on` | Built (`item.Conflict` in `tools/tillr-item/item/conflict.go`, `RouteEscalation` in `tools/tillr-drain/internal/escalation/whale.go`, and `ReasonConflictWhale` in `tools/tillr-drain/internal/drainmodel/constants.go`) | `raised -> awaiting -> whale \| owner \| question \| answered -> closed`, naming the active waiter (`design`, `whale`, `owner`, or `build`) so `waiting_on = "whale"` (`conflict-whale`) is distinct from `waiting_on = "owner"` (`conflict-owner`) |

### 4.2 Raising discipline and slot release (`D5`)

1. **Evidence before stopping.** A conflict without citations for **both** sides of a `contradiction`, or without at least two concrete readings for an `ambiguity`, is incomplete and returns to the raising session under `ObstacleContract` — preventing lazy *"unclear spec"* stops that dump investigation onto `design`.
2. **Zero idle slot consumption (`D5`, aligned with `R-GP2` and `D-JL13`).** Recording a conflict transitions the item to `blocked` (or `in-queue` held on `question-open` once a document question lands) and releases the running-agent slot immediately so another queued item runs. The item's worktree (`<lane-root>/<item-id>/worktree`) stays the item's: under `R-GP2` it is idle, not free, and may be collected and later restored from the pinned item branch.
3. **Resume with the landed answer (`D-JL32`).** When the deciding authority lands an amended block/design (`AnswerHead`) or answers `NEXT-ACTOR: build` (`AnswerDetail`), the worker resumes from a trunk containing that answer ([judge and lifecycle Section 4.19](../reference/tillr-judge-and-lifecycle.md#419-a-worker-returned-by-a-design-answer-starts-from-a-trunk-that-holds-the-answer-d-jl32)) with the resolution injected into its brief, rather than re-discovering the problem cold.

---

## 5. Escalation Routing

*Designer's decision [`D4`](#D4); the owner may overturn it.*

### 5.1 Deterministic classification tests (evaluated top-down, first match wins)

The worker **never** chooses which seat receives its conflict: a worker cannot see the whole policy ledger or design graph well enough to judge routing reliably. Instead, the drain classifies a valid specification conflict mechanically from recorded facts:

1. **Direct policy or settled-decision citation.** If `policies_checked` or `sources_in_tension` cites a policy ledger entry or settled decision record (`D-*` / answered `OQ-*`):
   - When a filed request collides with a settled decision it did not name, [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md) (`D-SDC1`, [`OQ-SDC1`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC1), [`OQ-SDC2`](../reference/tillr-settled-decision-conflicts.md#OQ-SDC2)) bypasses `design` directly to the filer/owner with an immediate alert, because `design` has no authority to silently overturn a settled ruling for an unciting request.
   - Otherwise, route to the `authority` declared on that policy (`design` or `owner`; if multiple policies are cited, take `max(authority)`).
2. **Protected surface touch.** If any candidate resolution modifies a file matched by a policy's `applies_to` or `canonical_source`, route to `max(authority)` of the matched policies — catching conflicts where the worker noticed a code collision without knowing a policy governed that file.
3. **Public contract, product behaviour, spend, or model choice.** Under [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), if the conflict alters user-visible CLI/UI behaviour, external wire/file formats, repository history policy, model selection, or spend, route to `design` to draft the owner question (or directly to `owner` when raised by `design`).
4. **Cross-item or architectural invariant.** If resolving the conflict alters interfaces across sibling items in a companion plan or amends a design's `Decision Ledger`, route to `design`.
5. **Single-item specification or decomposition defect.** Route to `plan` when an item has an active planning owner, or directly to `design` under [`OQ-ECL5`](#OQ-ECL5) when the item runs under builder-led execution (`single-worker@v1`) with no separate `plan` seat.

### 5.2 Escalation flow across seats

```mermaid
flowchart TD
    W[Worker hits contradiction, ambiguity, gap, or hold] --> V{Valid conflict fields & citations?}
    V -- incomplete --> W
    V -- valid: release worker slot --> R{Mechanical router}
    R -- single-item decomposition / technical invariant / unquoted owner ask --> D[Designer seat: waiting_on=design]
    R -- narrow owner-only exception: access, published OQ, owner-filed settled ruling --> O[Owner rung: waiting_on=owner / conflict-owner]
    R -- unciting non-owner request vs settled ruling --> WHCHK{Whale active/available?}
    D -- settled by recorded rulings or design authority --> C[Conflict-answer check + gate]
    C --> A[Answer recorded / landed on main]
    D -- requires owner ruling: commits OQ or NEXT-ACTOR: owner --> O
    D -- design repeat / triage failure / post-answer repeat / no design seat --> WHCHK
    WHCHK -- yes --> WH[Whale rung: waiting_on=whale / conflict-whale]
    WHCHK -- no --> O
    WH -- whale resolves / splits / amends / retries --> A
    WH -- whale escalates OR bound expires 30m --> O
    O -- owner dated verbatim ruling --> A
    A --> W2[Worker resumes on trunk holding answer]
```

### 5.3 What each authority level does on receipt

- **`plan` (or `design` on planner-less items per [`OQ-ECL5`](#OQ-ECL5)):** checks whether the conflict is resolvable within the settled design's invariants. If yes, amends the companion plan or item criteria and returns the item to `build`. If no — because every clean fix bends a design invariant or touches a policy — escalates upward with its sharper framing attached. No temporary fence or permission grant is ever issued ([`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger)).
- **`design`:** checks whether the conflict is technical/architectural (`authority: design`) or already answered by a dated owner ruling in `docs/`.
  - If yes, amends the design/item block (checked before landing by the [conflict answer check](../reference/tillr-conflict-answer-check.md) and the gate) or returns `NEXT-ACTOR: build` when the existing specification already stands as written (`designObjectionBuild` in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)).
  - If the conflict requires a new or amended `owner` ruling, `design` does **not** decide: it sharpens the trade-off, verifies both options against the codebase, and commits an open `<!-- vantage: question -->` in `docs/design/` (landing early on `main` under [`OQ-GP6`](./tillr-graph-is-the-path.md#OQ-GP6)) or objects with `NEXT-ACTOR: owner`. Thus `design` acts as **counsel preparing the brief**, never a bottleneck pretending to be the owner.
- **`whale` (when active/available, `waiting_on = "whale"`):** receives non-owner operational, repeat, triage, and machinery holds via `conflict-whale` + `operator-session` wake. Diagnoses the root cause, applies bounded operational remedies ([`D-OD8`](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand)), splits or re-frames stuck items, files deduplicated defect items, or escalates to `owner` with primary evidence when an unrecorded product/policy call surfaces. Never silently invents owner policy.
- **`owner` (`waiting_on = "owner"`):** reads the one-screen decision packet or Vantage question, picks an option or writes a dated ruling in own words, and triggers two effects: the held item resumes against the landed answer, and any implied standing policy is ratified in the ledger ([`OQ-ECL3`](#OQ-ECL3)).

### 5.4 Migration of all 19 `WaitingOn = "owner"` sites in `tools/tillr-drain/drain/` (plus 2 in `internal/amendment/`) (`D16`)

*Designer's decision [`D16`](#D16) originally implementing the 2026-12-04 owner ruling (direct `owner` conflict/obstacle holds later retired on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn any site placement.*

**Built status (`62b78f638716`):** `escalation.RouteEscalation` (`tools/tillr-drain/internal/escalation/whale.go`) is wired across `tools/tillr-drain/drain/` (`blocked.go`, `repeated_ending.go`, `document_prerequisite.go`, `design_repeat.go`, `split.go`), leaving only 2 direct `WaitingOn = "owner"` sites in `tools/tillr-drain/drain/` (`drain/owner_question.go:recordOwnerQuestionEmptyCut` and `drain/blocked.go:recordBlockAnswerThen`) plus the 2 narrow owner-only helpers in `tools/tillr-drain/internal/amendment/` (`left_undone.go:MarkLeftUndoneOwner` and `settle.go:MarkCallOwner`) and `RouteEscalation`'s no-whale fallback — enforced in CI by `TestNoUnapprovedDirectOwnerWaitingOn` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go).

The original 2026-12-04 source audit (`rg -n 'WaitingOn' tools/tillr-drain/ -g '!*_test.go'` at `e243d6e86623`) identified **19 production `WaitingOn = "owner"` write sites across 6 files in `tools/tillr-drain/drain/`** — 17 writing `Status = "owner", WaitingOn = "owner"` across 5 files (`blocked.go` 7, `repeated_ending.go` 4, `loop.go` 3, `document_prerequisite.go` 2, `design_repeat.go` 1) plus 2 writing `Status = "question", WaitingOn = "owner"` (`blocked.go` 1, `owner_question.go` 1) — and **2 additional production sites in `tools/tillr-drain/internal/amendment/`** (`left_undone.go` 1, `settle.go` 1) writing `Status = "raised", WaitingOn = "owner"`.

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

Raised 2026-12-20 by [A fix item for a failed triage run that no seat can build](./triage-failure-filing-evidence.md#1-diagnosis). In [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go), `RecordTriageFailureAndDefect` and `fileTriageDefect` file a `Seat: item.SeatBuild` `fix-fault` request (`dedup_key = "triage-run-failed:<rule_id>"`, documented in [Section 5.1 of the triage seat reference](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops), separate from the `RecordTriageFailure` escalation under [`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15)). Trunk's `triageFailureDetail` helper appends `rec.EndCause`, `rec.Signal`, and `rec.StderrTail` (falling back to `"no stderr recorded"` when stderr is empty), but:

1. the already-filed request for run `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7` predates `triageFailureDetail` and records only `"exited with code 1"`; and
2. `triageFailureDetail` still omits `Backend`, `Route`, `rawLogTail(rec.ArtifactRefs)` (`policy.RawLogTail` in [`tools/tillr-drain/internal/policy/failover.go`](../../tools/tillr-drain/internal/policy/failover.go)), and `EndingException`, and `RecordTriageFailureAndDefect` still files a `Seat: item.SeatBuild` item even when `StderrTail` is empty.

Because [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) denies `.tillr` to workers and [Principle P3](../reference/tillr-request-amendment.md#11-standing-principles) forbids `design` from amending a single-run failure request into different work ([`D-TFE1`](./triage-failure-filing-evidence.md#D-TFE1)), neither `build` nor `design` can move a bare or `"no stderr recorded"` failed-triage item — breaking [Landing principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act).

1. <a id="OQ-TFE1"></a>💬 **OQ-TFE1: When a triage run fails, what should the drain file when stderr is absent or insufficient, and who settles the bare item already filed for run `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7`?**

   - **Option A (extend `triageFailureDetail` with fallback evidence; `operator-session` settles the pre-existing bare item):** Keep filing a build-seat `fix-fault` item, and extend `triageFailureDetail` in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) to include `Backend`, `Route` (when set), and a bounded fallback excerpt choosing the first non-empty value of `StderrTail`, `rawLogTail(rec.ArtifactRefs)` (`policy.RawLogTail` in [`tools/tillr-drain/internal/policy/failover.go`](../../tools/tillr-drain/internal/policy/failover.go)), or `EndingException` — the same order `replaceFailedDesigner` in [`tools/tillr-drain/drain/designer.go`](../../tools/tillr-drain/drain/designer.go) already uses — naming its source, cut to the last `StderrTailBytes` (`4096`, [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) bytes on a UTF-8 rune boundary because `item.IdeaHash` ([`tools/tillr-item/item/idea.go`](../../tools/tillr-item/item/idea.go)) refuses invalid UTF-8, and stating plainly when all three sources are empty. File that extension as its own request; `operator-session` inspects `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7` under `.tillr/` and closes or edits in place ([`OQ-RA2`](../reference/tillr-request-amendment.md#8-why-its-this-way)) the already-filed item.
   - **Option B (stop auto-filing a build item on triage run failure):** Stop filing a `Seat: item.SeatBuild` `fix-fault` item from `RecordTriageFailureAndDefect`. Keep only the `RecordTriageFailure` escalation to `operator-session`, which files a fix item once it knows a cause, and close the already-filed item. This overturns the filing described in [Section 5.1 of the triage seat reference](../reference/tillr-alert-triage-seat.md#51-upward-escalation-and-failure-backstops).
   - **Option C (keep `triageFailureDetail` as built; handle bare or empty-stderr items by hand):** Keep `triageFailureDetail` (`EndCause`, `Signal`, `StderrTail`) unchanged. `operator-session` inspects `triage-alrt-1caf5b9cf46d2edafa4ac17f7dfa07ec-1797398283479-7` under `.tillr/` to close or edit the already-filed item in place, and handles any future `"no stderr recorded"` filings the same way.

   <!-- vantage: question id=OQ-TFE1 leaning="Option A: the fallback evidence is already in the run record, and carrying it lets the build seat act on empty-stderr failures without anyone reading .tillr/." -->

   _Leaning:_ Option A. The fallback evidence is already in the run record, and carrying it lets the build seat act on empty-stderr failures without anyone reading `.tillr/`.

   **Answer:**
   > _(empty — fill in when decided)_

---

## 6. Policy Representation and Checks

*Designer's decisions [`D6`](#D6), [`D7`](#D7), and [`D8`](#D8); the owner may overturn them.*

### 6.1 The policy ledger (`D6`, `D7`)

Prose rules buried in long documents fail twice: workers do not know which prose applies to the file they are editing, and deterministic gates cannot compare prose against a diff. `D6` represents standing operational and architectural rules as small Markdown files with typed YAML frontmatter (converting existing prose rules in the order chosen in [`OQ-ECL7`](#OQ-ECL7)):

| Frontmatter key | Purpose and specimen (`upstream.follow-ref`) |
| :--- | :--- |
| `id` | Stable dotted slug (`upstream.follow-ref`) cited by plans, `C1`–`C4`, conflict records, and casebook entries |
| `authority` | `design` or `owner` — the minimum authority level permitted to amend or grant an exception to this policy |
| `applies_to` | Path globs and/or item tags selecting when the policy is in scope (e.g. `bin/pi-forks*`, `tools/tillr-land/land/fork_*`, tag `fork-rebase`; the `bin/pi-forks` path is a specimen from the repository of the motivating case — `fd pi-forks bin` returns nothing in this repository) |
| `invariants` | Short falsifiable statements read by the compliance reviewer ([`D9`](#D9)) |
| `parameter` | Optional typed parameter: `name`, allowed `type`/enum, ratified `value`, and `canonical_source` naming the code/config symbol (`follow`, value pending [`OQ-ECL1`](#OQ-ECL1), canonical source pending [`OQ-ECL2`](#OQ-ECL2)) |
| `triggers` | Optional lexicon of ambiguous brief words (`latest`, `head`, `tip`, `evergreen`) that `C3` flags when paired with `applies_to` |

Where an applicable policy defines a `parameter`, a companion plan or item specification declares the parameter value it engages as a typed field rather than free prose (`D7`). In the motivating case, `"latest"` is not even a valid enum member of `upstream.follow-ref`'s `follow` parameter, and `"branch-head"` fails equality against `"newest-release-tag"` before any build worker starts.

### 6.2 Four deterministic checks before review (`D8`)

All four checks are pure code with zero LLM calls:

1. **`C1` — Plan-against-policy parameter check (at plan / staging time).** Selects every policy whose `applies_to` matches the item's target paths or tags. Any declared `parameter` value that mismatches the policy's ratified `value` — without a recorded exception from `policy.authority` — refuses staging and opens a conflict directly.
2. **`C2` — Canonical-source drift check (in the deterministic gate).** For every policy with a `canonical_source` (watching one or both locations per [`OQ-ECL2`](#OQ-ECL2)), parses the candidate tree and asserts the code/config value still equals the ledger's `parameter.value`. Editing `follow` to `"head"` inside a build run fails `C2` deterministically in milliseconds — **catching the motivating failure with zero tokens.**
3. **`C3` — Brief trigger-lexicon scan (at intake / planning).** Scans new request and brief text against matched policies' `triggers` lists (vague superlatives such as `latest`, `current`, `default`, `standard`, `as usual`, complementing intake screening in [request amendment](../reference/tillr-request-amendment.md)). Hits require the plan or intake step to bind the typed parameter explicitly before a build run starts.
4. **`C4` — Policy-ledger modification guard (in the deterministic gate, rollout governed by [`OQ-ECL6`](#OQ-ECL6)).** Refuses any diff that adds, deletes, or alters `authority`, `parameter`, or `invariants` on a policy file without provenance matching `policy.authority` (for `authority: owner`, a dated verbatim owner quote matching [`D-PR1`–`D-PR3`](../tillr/decision-provenance-review.md#6-how-this-stops-happening); for `authority: design`, a `design`-seat resolution). Authority is enforced as a gate rule on commit provenance, never as a temporary permission grant ([`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger)).

---

## 7. Reviewer and Worker Context Discipline

*Designer's decisions [`D9`](#D9) and [`D10`](#D10); the owner may overturn them.*

### 7.1 Reviewers check residual semantic compliance after `C1`–`C4` (`D9`)

Once `C1`–`C4` and the deterministic gate pass, a fresh-session post-gate reviewer ([diff review](./tillr-diff-review.md) `D-DR4`, [the compliance officer](./tillr-design-document-check.md) `D-DP1`–`D-DP6`, and [same-model review](./tillr-plan-step-and-seat-selection.md#5-recorded-ruling-same-model-review-and-verification) `D-PSS1`) receives only:

- the diff and the item's frozen criteria;
- the `{id, invariants}` summaries of policies selected by `applies_to` over the changed paths — typically two to five one-liners rather than full documents;
- any conflict resolutions recorded on the item.

The reviewer answers two bounded questions: *(1) does the diff satisfy every criterion, and (2) does it violate any listed invariant?* If the reviewer discovers that satisfying a criterion *requires* violating a listed invariant, the reviewer raises a conflict rather than failing the worker for obeying one side over the other.

### 7.2 Workers receive narrow stop triggers, not the policy corpus (`D10`)

Workers do **not** read the policy corpus (`D10`). Stuffing dozens of policy files into every `build` prompt wastes context and invites workers to weigh competing policies themselves. Instead, staging injects:

1. the standing `ObstacleContract` ([`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)); and
2. one-line derived stop triggers for any policy matching the item's paths — e.g., *"Protected parameter: `bin/pi-forks` `follow` is governed by `upstream.follow-ref` (`newest-release-tag`); if your task requires changing it, stop with `OBSTACLE: definition` or `OBSTACLE: owner`."*

---

## 8. The Owner Interface

*Designer's decision [`D11`](#D11), governed by [`OQ-ECL4`](#OQ-ECL4); the owner may overturn it.*

When a conflict genuinely reaches `owner` (either as a `<!-- vantage: question -->` committed in `docs/design/` or an owner-held conflict card in the Observatory), it arrives as a **one-screen decision packet**:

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

Designer leaning (non-binding under OQ-PR22): [A] — "evergreen" is satisfied by prompt release-tag
rebases without importing unreleased upstream breakage; pick [C] only if a specific unreleased commit is required.
```

Three rules govern owner packets:

1. **Non-binding leaning, zero timeout defaults ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger)).** Every packet states a recommended option and why, so clear calls take seconds, and **no leaning ever auto-applies if unanswered**.
2. **Delivery cadence ([`OQ-ECL4`](#OQ-ECL4)).** Non-blocking questions wait in the Vantage / Observatory review queue; lane-blocking holds notify according to the owner's ruling on [`OQ-ECL4`](#OQ-ECL4) (with settled-decision collisions alerting immediately under [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md)).
3. **Structured capture.** Answering in Vantage (`**Answer:**` blockquote or review comment) or via `tillr drain retry` records the owner's words verbatim, closes or updates the conflict, and — when an option amends a policy — commits the updated policy frontmatter in the same design turn.

---

## 9. Institutional Memory

*Designer's decisions [`D12`](#D12), [`D13`](#D13), and [`D14`](#D14); the owner may overturn them.*

### 9.1 The precedent casebook (`D12`)

Every conflict resolution that sets precedent — especially every case where the owner overrules or sharpens a designer leaning — records a compact casebook entry alongside the policy ledger, indexed by policy `id` and `applies_to` globs:

- **Situation:** the brief/request words, the policy or tree fact in tension, and the wrong local move(s) that tempted the lower seat;
- **Ruling:** the deciding authority's answer (quoting the owner verbatim when `authority: owner`);
- **Distilled rule:** the general boundary lesson (e.g., *an ambiguous superlative in a brief never amends a parameterised policy*, and *editing a checked parameter to match a brief is policy invention*).

Planners and designers retrieve matching casebook entries by policy ID and path glob; workers never carry the casebook in context (`D10`).

### 9.2 Escalation trajectory feedback (`D13`) and replay drills (`D14`)

Every resolved conflict records its trajectory (`origin_level -> resolved_by_level`) in `events` (building on `item.conflict` in [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) and `drain-repeated-item-conflicts` in [`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)) plus a root-cause tag naming which earlier defence missed it:

| Trajectory signature | What it diagnoses | Mechanical remedy |
| :--- | :--- | :--- |
| `worker -> owner` on an existing prose rule | Policy was never parameterised into `C1`/`C2` | Parameterise the policy in the ledger ([`OQ-ECL7`](#OQ-ECL7)) |
| `worker -> plan/design` on a vague brief word | Trigger word missing from `C3` | Add the word to the policy's `triggers` lexicon |
| Repeated `worker -> design` rejected as `NEXT-ACTOR: build` | Worker stop trigger is too broad or brief is unclear | Tighten the stop trigger phrasing ([Section 10](#10-failure-modes-of-the-ladder-itself)) |

Before turning `C4` into a hard gate refusal ([`OQ-ECL6`](#OQ-ECL6)), `D14` runs one end-to-end replay drill per policy class (`owner`-authority parameterised policy, `design`-authority invariant, and ambiguous-brief `C3` trigger), starting with the motivating `upstream.follow-ref` case.

---

## 10. Failure Modes of the Ladder Itself

| Failure mode | Symptom | Structural guard |
| :--- | :--- | :--- |
| **Over-escalation (learned helplessness)** | Workers stop on routine implementation choices that violate no criterion or policy | Incomplete conflicts without citations on both sides return to the worker (`ObstacleContract`); `design` answers false alarms with `NEXT-ACTOR: build`; high false-alarm rates in watch telemetry trigger brief/stop-trigger tightening (never per-item retry caps, per [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger)) |
| **Under-escalation (quiet invention)** | Worker edits a policy-governed setting or bends an invariant without stopping | `C2` catches canonical-source drift deterministically; `C4` guards policy files; post-gate compliance review (`D9`) checks residual invariants |
| **Mis-routing upward or downward** | Owner gets paged on engineering detail, or `plan` settles an `owner` trade-off | Routing is computed mechanically from policy `authority` and [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) rules ([Section 5.1](#51-deterministic-classification-tests-evaluated-top-down-first-match-wins)), never chosen by the worker; `C4` refuses policy edits lacking matching authority provenance |
| **Queue stall while owner is away** | Several items hit `owner` questions overnight | Held items release their worker slots immediately (`D5`, `D-JL13`) so all unaffected items keep draining; when only owner-held items remain, the drain idles honestly naming the open questions ([`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2)) |
| **Policy sprawl** | Too many low-value policy entries create maintenance friction | Policies enter the ledger only from owner rulings, settled design invariants, or precedent-setting conflicts ([`OQ-ECL3`](#OQ-ECL3), [`OQ-ECL7`](#OQ-ECL7)); entries that never match `applies_to` are flagged for retirement |

---

## 11. Alternatives Considered

*Designer's comparisons; the owner may overturn any choice here.*

| Alternative | What it does | Verdict and why |
| :--- | :--- | :--- |
| **Chosen: typed conflict records + mechanical authority routing + parameterised policy checks (`D1`–`D14`)** | Workers stop cleanly and release slots; deterministic checks `C1`–`C4` guard parameters; conflicts route to `plan` / `design` / `owner` by authority. | **Chosen.** Catches parameter drift in milliseconds (`C2`), keeps worker prompts small (`D10`), and preserves criteria freeze (`D1`) without trapping workers in contradictions. |
| **Put the full policy corpus into every worker and reviewer prompt** | Every `build` and `review` session loads all policy and design docs in context. | **Rejected.** Token cost scales with repository history, attention degrades as policies accumulate, and when a brief contradicts a policy the worker still lacks authority to amend the brief. |
| **Let workers amend criteria or choose which seat to ask** | Workers edit broken criteria directly with a commit note, or pick `plan` vs `design` vs `owner` themselves. | **Rejected.** Worker-editable criteria destroy independent verification (`D1`, [`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)), and workers lack the repository-wide policy map needed to classify authority accurately (`D4`). |
| **Issue temporary fence or permission grants when a conflict answer widens scope** | `plan` or `design` attaches a one-run temporary permission token letting a worker edit protected files. | **Rejected (retired by owner ruling [`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger), 2026-11-20).** Authority belongs to the workflow step and seat encoded in the flow, never to expiring or ad-hoc permission grants; per-item path allow-lists were also retired on 2026-11-19. |
| **Auto-apply designer leanings after a timeout when owner questions sit unanswered** | Each `OQ-*` carries a `"Default if unanswered"` that unblocks build automatically. | **Rejected (forbidden by owner rulings [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) and [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger), 2026-11-19).** Agent leanings never count as principles, and owner-level decisions hold dependent work until the owner rules in dated words. |

---

## 12. The Motivating Case, Replayed

With `D1`–`D14` in place (assuming Option **A** on [`OQ-ECL1`](#OQ-ECL1) for illustration):

1. **Intake and planning (`C3`, `C1`, `D7`).** A request arrives saying *"stay evergreen, base on upstream's latest."* `C3` matches the trigger word `"latest"` alongside fork paths and requires the plan/staging step to bind `upstream.follow-ref`'s `follow` parameter explicitly. `C1` compares that typed parameter against `newest-release-tag`: `"latest"` is not a valid enum member, and `"branch-head"` fails equality. In the routine case, the plan binds `newest-release-tag` and rebases onto the latest cut release tag — zero escalation, zero designer run, zero owner interruption.
2. **Genuine exception path (`D3`, `D4`, `D11`).** Suppose the brief explicitly cites an unreleased upstream fix that only exists on `main`. `C1` refuses `"branch-head"` against `newest-release-tag` and opens a conflict citing `upstream.follow-ref` (`authority: owner`). Mechanical routing (`D4`) sends it to `design` to verify the upstream commit and publish the one-screen owner packet (`D11`) with options **A** (wait for release tag), **B** (amend policy to `main`), and **C** (one-off SHA exception), releasing the worker slot meanwhile (`D5`).
3. **Defense in depth if a worker still edits the setting (`C2`, `C4`).** Even if a worker bypassed planning and edited `follow` to `"head"` in code, `C2` fails the gate deterministically on canonical-source drift, and `C4` refuses any unratified edit to the policy file itself. There is no path from *"vague brief"* to *"silent policy change on `main`."*

---

## 13. Complete State-and-Transition Diagram and Executable Handler Map

*Implements the 2026-12-04 executable-handler invariant preserved in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) (note: the 2026-12-19 update retired `conflict-owner` and `obstacle-owner`); concrete handler IDs and registry bindings are designer decisions [`D17`](#D17)–[`D19`](#D19), which the owner may overturn.*

### 13.1 Complete state-and-transition diagram (item, conflict, and hold states)

Every item state from [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json), every conflict state from [`tools/tillr-item/item/conflict.go`](../../tools/tillr-item/item/conflict.go) (including the built `whale` status routed by `RouteEscalation` in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go) and mapped to `ReasonConflictWhale` in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go)), and every hold lifecycle state from [`tillr-state-machines.md`](./tillr-state-machines.md#the-eight-machines) appears below, with every non-terminal state directly naming its live executable handler (`drain`, `worker`, `designer`, `whale`, or `owner`):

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
        I_LA -->|"post-merge revert (reopen)"| I_IQ
        I_CL -->|"owner reopen"| I_IQ
        I_CL --> I_NS
        I_CL --> I_BL
    end

    subgraph CONFLICT["Conflict states (tools/tillr-item/item/conflict.go)"]
        direction TB
        C_RA["raised<br/>Handler: drain:conflictDecision -> designer (seat:designer)"]
        C_AW["awaiting<br/>Handler: designer (seat:designer) running on lane"]
        C_WH["whale<br/>Handler: whale (rung:whale) via operator-session"]
        C_OW["owner<br/>Handler: owner (rung:owner:decision)"]
        C_QU["question<br/>Handler: owner (rung:owner:question) in docs/design/"]
        C_AN["answered<br/>Handler: drain:dispatchReady -> worker (seat:worker)"]
        C_CL(("closed<br/>[terminal]"))

        C_RA -->|"design dispatched"| C_AW
        C_RA -->|"no design seat / non-owner bypass & whale active"| C_WH
        C_RA -->|"narrow owner-only exception or no whale active"| C_OW
        C_AW -->|"design lands fix or NEXT-ACTOR: build"| C_AN
        C_AW -->|"design publishes Vantage OQ"| C_QU
        C_AW -->|"design emits NEXT-ACTOR: owner"| C_OW
        C_AW -->|"design repeat / triage failure / post-answer repeat"| C_WH
        C_WH -->|"whale resolves / amends / retries"| C_AN
        C_WH -->|"whale escalates OR 30m bound expires"| C_OW
        C_QU -->|"owner answers OQ in docs/"| C_AN
        C_OW -->|"owner rules / authorizes retry"| C_AN
        C_AN -->|"worker dispatched against answer"| C_CL
    end

    subgraph HOLD["Hold lifecycle states (tillr-state-machines.md + hold-rules.json)"]
        direction TB
        H_DR["active: drain hold (70 reasons)<br/>Handler: drain:LoopHandlerRegistry[handler_id]"]
        H_WK["active: worker hold (6 reasons)<br/>Handler: worker (seat:worker / seat:live-runner)"]
        H_DE["active: designer hold (15 reasons)<br/>Handler: designer (seat:designer)"]
        H_WH["active: whale hold (45 reasons incl. conflict-whale)<br/>Handler: whale (rung:whale); fallback -> owner"]
        H_OW["active: owner hold (25 reasons)<br/>Handler: owner (rung:owner:*)"]
        H_CL(("cleared<br/>[terminal]"))
        H_SU(("superseded<br/>[terminal]"))

        H_DR -->|"predicate met / auto-recovered"| H_CL
        H_DR -->|"cannot auto-recover"| H_WH
        H_WK -->|"worker fixes & passes"| H_CL
        H_WK -->|"repeated refusal / no-split / obstacle"| H_DE
        H_DE -->|"design amends / answers"| H_CL
        H_DE -->|"design repeat / triage failure"| H_WH
        H_DE -->|"owner OQ / NEXT-ACTOR: owner"| H_OW
        H_WH -->|"whale remedies / retries"| H_CL
        H_WH -->|"whale escalates / absent / 30m bound"| H_OW
        H_OW -->|"owner answers / clears"| H_CL
        H_DR & H_WK & H_DE & H_WH & H_OW -->|"inputs or candidate replaced"| H_SU
    end

    I_BL -. "conflict hold" .-> C_RA
    I_BL -. "operational / gate / lane hold" .-> HOLD
    C_AN -. "returns item to queue" .-> I_IQ
    H_CL -. "returns item to queue" .-> I_IQ
```

### 13.2 Item and conflict state executable-handler tables

#### Item states (`tools/tillr/definition/landing.json`)

| State | Terminal? | Handler kind | Named executable handler | Transitions out |
| :--- | :--- | :--- | :--- | :--- |
| `not-started` | No | `owner` / `drain` | `drain:syncAdmit` (roadmap/doc admission) or `rung:owner:parked` (`tillr item` admit) | `in-queue`, `blocked`, `landed`, `resolved-elsewhere`, `closed` |
| `in-queue` | No | `drain` -> `worker` / `designer` | `drain:planDispatch` (`planner.Plan` in `tools/tillr-drain/internal/planner/plan.go`) dispatching `seat:worker` or `seat:designer` | `blocked`, `not-started`, `landed`, `resolved-elsewhere`, `closed` |
| `blocked` | No | Active conflict or hold handler | Delegated to the active `Conflict` state handler (below) or active `Hold` handler ([Section 13.3](#133-complete-hold-reason-executable-handler-table-all-160-existing-reasons-plus-conflict-whale)) | `in-queue`, `not-started`, `landed`, `resolved-elsewhere`, `closed` |
| `landed` | Yes (reopenable on revert) | — | Terminal (`drain:revertReopen` transitions `landed -> in-queue` only on post-merge revert) | `in-queue` (revert only) |
| `resolved-elsewhere` | Yes | — | Terminal | — |
| `closed` | Yes (reopenable by owner) | — | Terminal (`rung:owner:decision` via `tillr item reopen`) | `not-started`, `blocked`, `in-queue` (reopen only) |

#### Conflict states (`tools/tillr-item/item/conflict.go`)

| Conflict status | `waiting_on` | Terminal? | Handler kind | Named executable handler | Next states |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `raised` | `design` | No | `drain` -> `designer` | `drain:conflictDecision` dispatching `seat:designer` | `awaiting`, `whale`, `owner` |
| `awaiting` | `design` | No | `designer` | `seat:designer` (live run in `DesignRunID`, settled by `reportedBlock` / `verifyStepOnce`) | `answered`, `question`, `whale`, `owner`, `raised` (interrupted/transport retry) |
| `whale` | `whale` | No | `whale` | `rung:whale` (`operator-session` immediate wake + `drain:whaleBoundPromote` after `30m` zero-progress bound) | `answered`, `owner`, `closed` |
| `owner` | `owner` | No | `owner` | `rung:owner:decision` (decision packet + `tillr notify` + `tillr drain retry`) | `answered`, `closed` |
| `question` | `owner` | No | `owner` | `rung:owner:question` (open `<!-- vantage: question -->` in `docs/design/`, watched by `drain:ownerAnswerSync`) | `answered`, `closed` |
| `answered` | `build` | No | `drain` -> `worker` | `drain:dispatchReady` dispatching `seat:worker` on trunk containing `AnswerHead`/`AnswerDetail` | `closed` |
| `closed` | `build` / `worker` | Yes | — | Terminal | — |

### 13.3 Complete hold-reason executable-handler table (all 160 existing reasons plus `conflict-whale`)

The `Hold` lifecycle machine ([`tillr-state-machines.md`](./tillr-state-machines.md#the-eight-machines)) has one non-terminal state (`active`) and two terminal states (`cleared`, `superseded`). Every non-terminal `active` hold carries one reason from [`tools/tillr-drain/contract/names/hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt) (160 reasons at `e243d6e86623`) plus the new `conflict-whale` reason (**161 reasons total**). Below is the complete, exhaustive mapping from every reason to its structured `HandlerKind` and live `HandlerID` (eliminating every prose-only `drain;` mover and overloaded `owner` dump):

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
| `infrastructure-repeat` | `drain:failoverOrFileDefect` | **[replaces prose mover]** Fails over backend or files a deduplicated defect item; escalates to `whale` if exhausted |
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

#### C. Designer seat handlers (`HandlerKind = "designer"`, 15 reasons)

| Hold reason | `HandlerID` | Live transition |
| :--- | :--- | :--- |
| `conflict-design`, `dependency-target-missing`, `idea-no-outcome`, `item-definition-fault`, `left-undone-design`, `needs-companion-plan-slice`, `node-scope-outside-fence`, `obstacle-definition`, `obstacle-seat`, `repeated-unfixed-criterion`, `rewrite-call-design`, `split-call-design`, `stale-base`, `triage-no-block`, `verify-triage` (15) | `seat:designer` | Dispatches `design` seat to amend specification/plan/block/scope, split item, answer `NEXT-ACTOR: build`, or publish owner OQ; on design repeat or triage failure escalates to `whale` (if active) -> `owner` |

#### D. Whale rung handlers (`HandlerKind = "whale"`, 45 reasons: 44 migrated existing + new `conflict-whale`)

Every reason below wakes an active `whale` via `operator-session` (`rung:whale`) with structured evidence and concrete [`D-OD8`](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) remedy / retry / defect-filing actions. When no whale is active (or after `whale_escalation_bound = 30m`), `drain:whaleBoundPromote` promotes the hold to `rung:owner:decision`:

| Hold reason | `HandlerID` | Live transition |
| :--- | :--- | :--- |
| `conflict-whale` *(new)* | `rung:whale` | Distinct whale-rung conflict hold (`waiting_on = "whale"`, `status = "whale"`) for post-designer repeats, triage failures, non-owner settled-decision collisions, and missing-design-seat holds |
| `Vantage not answering`, `adapter-refused`, `candidate-lost`, `candidate-no-op`, `candidate-record-mismatch`, `command-fault`, `complete-item-fault`, `conflict-repair-staging-failed`, `criteria-unjudged`, `decision-collision`, `definition-sync-failed`, `gate-harness-error`, `gate-stalled`, `host-boundary-violation`, `item-unstagleable`, `judge-blocked`, `judge-defective-close-refused`, `judge-defective-evidence-mismatch`, `land-harness-error`, `land-record-missing`, `land-refused`, `lane-branch-held`, `lane-holds-uncommitted-work`, `lane-holds-unlanded-change`, `node-answer-unread`, `node-failed`, `node-output-missing`, `obstacle-tooling`, `pack-sync-failed`, `preserve-failed`, `question-removed`, `questions-unknown`, `readmission-exhausted`, `run-committed-not-ended`, `run-ending-call-failed`, `run-processes-live`, `run-release-failed`, `run-reprompted`, `run-unjudged`, `staging-failed`, `trunk-path-dirty`, `words-altered`, `words-missing`, `workflow-invalid` (44) | `rung:whale` | Operational, harness, lane, staging, or tooling holds migrated off raw `owner` / prose dumps onto `whale` (with automatic `owner` promotion when no whale is active) |

#### E. Owner rung handlers (`HandlerKind = "owner"`, 25 reasons — narrow owner-only exceptions)

| Hold reason | `HandlerID` | Narrow owner-only justification |
| :--- | :--- | :--- |
| `awaiting-oq-qm2`, `awaiting-oq-qm3`, `dependency-cycle`, `question-blocked`, `question-blocked-external`, `question-open` (6) | `rung:owner:question` | Open owner question or question-graph cycle in `docs/design/` |
| `obstacle-access` (1) | `rung:owner:access` | External host credential, subscription, spend ceiling, or host setting outside the repo ([`D-OD13`](./operator-decisions-inside-tillr.md#61-reporting-a-wait-on-access-outside-the-repository-d-od13)) |
| `held behind release cutoff`, `icebox`, `not-ready`, `release-mode` (4) | `rung:owner:parked` | Explicit owner queue-parking / release-mode controls |
| `blocked`, `blocker-landing-not-on-trunk`, `conflict-owner`, `design-doc-missing`, `judge-defective`, `no-fence`, `no-policy`, `obstacle-owner`, `owner-only-owed`, `prose-criteria-count`, `retry-judged`, `retry-stale`, `retry-unjudged`, `trunk-rewritten` (14) | `rung:owner:decision` | Genuine owner-only product/architecture ruling, trunk-history rewrite acceptance, manual block/reopen, or no-whale fallback |

#### F. Retired historical reasons (`HandlerKind = "history"`, 0 currently classified reasons)

`HandlerHistory` (`HandlerID = "retired"`) remains in the closed `HandlerKind` enum for genuinely retired hold reasons retained in `holdrules.Rules` solely to render historical store rows after all live writers are removed; any reason classified as `HandlerHistory` is AST-verified in CI to have **zero** live writers in `tools/tillr-drain/`. `node-answer-unread` is **not** `HandlerHistory`: `commandNodeHold` -> `unreadAnswerHold` in [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go) is a live production writer that emits `ReasonNodeAnswerUnread` (covered by `TestAnUnreadReaderHoldsNamedAndItsRetryKeepsThePassedReaders` and `TestUnreadReaderHoldYieldsToAnAnsweredConflict`), so `node-answer-unread` is classified under `HandlerWhale` (`rung:whale`) in Section 13.3 D above.

*(Total: `70 + 6 + 15 + 45 + 25 + 0 = 161` = all 160 reasons in `tools/tillr-drain/contract/names/hold-reasons.txt` at `e243d6e86623` plus `conflict-whale`; post-survey reasons added to `holdrules.Rules` bind to the same closed `HandlerKind` enum.)*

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

### 14.2 Live handler registries in `tillr-drain` (`D18`)

**Built and exported in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)** (backed by [`tools/tillr-drain/internal/escalation`](../../tools/tillr-drain/internal/escalation/) obeying `TestArchitecture`). To prevent a parallel unexecuted lookup table from drifting away from `Loop.Pass`, `D18` binds `HandlerID` to four live registries exported by `tools/tillr-drain/drain`:

1. **`drain.LoopHandlerRegistry() map[string]LoopHandler`:** Maps every `drain:*` `HandlerID` directly to the live Go transition function / descriptor invoked by `Loop.Pass` or `planner` (nil entries are invalid). Adding a `HandlerDrain` hold reason without registering its live handler function fails compilation or contract tests immediately.
2. **`drain.SeatHandlerRegistry() map[string]SeatHandler`:** Maps every `seat:*` `HandlerID` (`seat:worker`, `seat:designer`, `seat:live-runner`) to its live dispatch builder.
3. **`drain.ItemStateHandlers() map[string]HandlerRef` and `drain.ConflictStateHandlers() map[string]HandlerRef`:** Map every non-terminal item state from `definition.GitLanding()` and every non-terminal conflict status from `item.Conflict` (`raised`, `awaiting`, `whale`, `owner`, `question`, `answered`) to its live handler.
4. **Closed `rung:owner:*` allowlist:** Only `"rung:owner:question"`, `"rung:owner:decision"`, `"rung:owner:access"`, and `"rung:owner:parked"` are valid for `HandlerOwner`.

### 14.3 Contract and AST tests in CI (`D19`)

Two contract tests in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go) — running automatically inside the existing `go-test-tillr-drain` gate check — enforce the invariant on every candidate:

1. **`TestContractEveryNonTerminalStateHasExecutableHandler`:**
   - **Item states:** Iterates `definition.GitLanding().States`; asserts every state not in `Finished` has a valid entry in `drain.ItemStateHandlers()`.
   - **Conflict states:** Iterates the closed conflict-status set (`raised`, `awaiting`, `whale`, `owner`, `question`, `answered`, `closed`); asserts every non-terminal status has a valid entry in `drain.ConflictStateHandlers()`, and asserts `WaitingOn = "whale"` maps to `ReasonConflictWhale` (distinct from `WaitingOn = "owner"` -> `ReasonConflictOwner`).
   - **Hold reasons & anti-prose-mover guard:** Iterates every reason in `holdrules.Rules`:
     - Fails if `HandlerKind` is not in the closed 7-value enum (`holdrules.HandlerKinds` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), including `HandlerHook = "hook"`) or `HandlerID == ""`.
     - If `HandlerKind == HandlerDrain`: fails unless `drain.LoopHandlerRegistry()[HandlerID]` exists and is non-nil.
     - Rejects any `Mover` string starting with `"drain;"` unless `HandlerKind == HandlerDrain` with a registered non-nil live function — making prose-only `drain;` movers impossible to commit.
     - If `HandlerKind == HandlerWorker` or `HandlerDesigner`: fails unless `drain.SeatHandlerRegistry()[HandlerID]` exists.
     - If `HandlerKind == HandlerWhale`: fails unless `HandlerID == "rung:whale"`.
     - If `HandlerKind == HandlerOwner`: fails unless `HandlerID` is in the closed `rung:owner:*` allowlist.
     - If `HandlerKind == HandlerHistory`: AST-scans all non-test `.go` files under `tools/tillr-drain/` and **fails** if any live code path constructs a decision or fault emitting that reason string or constant (so a live hold can never disguise itself as retired history). Include a negative-control subtest verifying that the AST check rejects a live writer (such as `ReasonNodeAnswerUnread`) if it were classified as `HandlerHistory`, so the scanner remains exercised even when zero active rules carry `HandlerHistory`.
   - **Contract snapshot parity:** `TestContractHoldRulesRecord` serializes `handler_kind` and `handler_id` into [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), and `TestContractNameSets` includes `whale` in [`tools/tillr-drain/contract/names/mover-owners.txt`](../../tools/tillr-drain/contract/names/mover-owners.txt).
2. **`TestNoUnapprovedDirectOwnerWaitingOn`:**
   - AST-scans every non-test `.go` file under `tools/tillr-drain/` for assignments setting a `WaitingOn` field to the string literal `"owner"`.
   - Fails if any site appears outside the explicit narrow owner-only allowlist (`recordBlockAnswerThen`, `recordOwnerQuestionEmptyCut`, `MarkLeftUndoneOwner`, `MarkCallOwner`, explicit `designObjectionOwner`, and `escalation.RouteEscalation`'s no-whale fallback), permanently preventing direct `WaitingOn = "owner"` drift from returning.

---

## 15. Closing amended deferred follow-ups already satisfied on trunk (`D-ADFT1`)

### 15.1 Diagnosis

Checked directly on `9fd8ea1fe525` and `c2181a2dee17` on 2026-12-20 while answering repeated `definition` conflicts on deferred follow-up requests:

1. **The motivating deferred follow-ups are already satisfied on trunk.**
   - **`skip-gate-on-objection-ending` (checked on `9fd8ea1fe525`):** `git merge-base --is-ancestor` confirms both `de797b693b52` (`docs: graduate 11 BUILT design docs into docs/reference`) and `e18b0b8299f1` (`docs(roadmap): mark skip-gate objection slice shipped and repair retired plan links`) are ancestors of `HEAD`. `git ls-tree HEAD docs/design/skip-gate-on-objection-ending.md docs/design/skip-gate-on-objection-ending-plan.md` returns empty, [`docs/reference/skip-gate-on-objection-ending.md`](../reference/skip-gate-on-objection-ending.md) exists with `status: accepted` and `stage: CURRENT`, `git grep -n -F 'skip-gate-on-objection-ending' -- docs/` shows zero links under `docs/design/` while [`docs/tillr/roadmap.md`](../tillr/roadmap.md) and [`docs/tillr/design-status.md`](../tillr/design-status.md) link to [`../reference/skip-gate-on-objection-ending.md`](../reference/skip-gate-on-objection-ending.md), `uvx vantage-check docs/reference/skip-gate-on-objection-ending.md` passes, and `go run -C tools/tillr ./cmd/tillr-docs-check` exits `0`.
   - **`watch-exempt-sync-design-resolved-elsewhere` (checked on `c2181a2dee17`):** `git merge-base --is-ancestor` confirms both `de797b693b52` and `4c4563fa653c` are ancestors of `HEAD`. `ls -la docs/design/watch-exempt-sync-design-resolved-elsewhere*` returns no files, [`docs/reference/watch-exempt-sync-design-resolved-elsewhere.md`](../reference/watch-exempt-sync-design-resolved-elsewhere.md) exists with `status: accepted` and `stage: CURRENT` and passes `uvx vantage-check`, and `rg -n "watch-exempt-sync-design-resolved-elsewhere" docs/` shows zero links to `docs/design/watch-exempt-sync-design-resolved-elsewhere*` while [`docs/tillr/roadmap.md`](../tillr/roadmap.md), [`docs/tillr/design-status.md`](../tillr/design-status.md), and [`docs/design/tillr-watch/resolved-elsewhere-commit-timestamp.md`](./tillr-watch/resolved-elsewhere-commit-timestamp.md) all target `docs/reference/watch-exempt-sync-design-resolved-elsewhere.md`. Meanwhile, `git grep -l '^stage: BUILT' -- docs/design/` still returns four unrelated files across three other topics ([`statemap-liveness.md`](./statemap-liveness.md), [`statemap-liveness-plan.md`](./statemap-liveness-plan.md), [`tillr-separable-parts.md`](./tillr-separable-parts.md), [`tillr-shared-install-paths.md`](./tillr-shared-install-paths.md)).
2. **`Loop.closingCheckAlreadyOnTrunk` ignores active request amendments and narrow phrase matching misses `"already satisfied"`.** In [`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go), `Loop.closingCheckAlreadyOnTrunk` reads `item.RequestWords` and `item_criteria`, builds `trunkclaim.Brief` ([`tools/tillr-drain/internal/trunkclaim/trunkclaim.go`](../../tools/tillr-drain/internal/trunkclaim/trunkclaim.go)), and appends `requestWordsSuffix(words)`. It never loads the item's recorded amendments or calls `amendment.FormatVerifierAmendmentSection` ([`tools/tillr-drain/internal/amendment/brief.go`](../../tools/tillr-drain/internal/amendment/brief.go)). Because `recordDeferrals` in [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go) prepends the parent request's full verbatim `request_words` onto every deferred follow-up, a read-only closing check without the active amendment sees the parent's entire multi-document request rather than the amended follow-up scope. Separately, `EvidenceClaimsAlreadyFixed` in [`tools/tillr-drain/internal/docintake/definition_already_fixed.go`](../../tools/tillr-drain/internal/docintake/definition_already_fixed.go) (`alreadyFixedPhrase` and `fixAlreadyPhrase`) does not match wording such as `"already satisfied"`.
3. **Conflict-returned and `planned-build@v1` `work` workers cannot finish with `no_change`, so an unrun or unmet closing check loops across `build`, `design`, and `conflict-whale`.** In [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), `allowsSingleWorkerNoChange` returns `false` whenever `blockConflict != nil || conflict != nil`, and `allowsPlanNoChange` authorizes `no_change` only for the read-only `plan` stage of `planned-build@v1` (revision `0`), never for its `work` stage (which declares `"ending": "land"` in [`config/tillr/workflows/planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json)). When `Loop.closingCheckAlreadyOnTrunk` returns an empty `claimCheck` (`docintake.ClaimCheck`, `!res.Resolved && res.Unmet == ""` — for example when `Policy.SeatList("verify")` is empty, `EvidenceClaimsAlreadyFixed` returns false, the verify run exits non-zero, or the verdict file is missing or rejected by `trunkclaim.Parse`) or returns `res.Unmet` against the unamended parent wording, both `Loop.resolveDefinitionAlreadyFixed` ([`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go)) and `Loop.reportedBlock` ([`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go)) fall through to ordinary conflict routing:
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

<a id="13-decision-ledger"></a>

## Decision Ledger

**Who decided each row.** Standing owner rulings that bound this design ([`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger), [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2), `D-PSS1`, `R-OD1`, `R-GP2`, [`OQ-GP6`](./tillr-graph-is-the-path.md#OQ-GP6), and the 2026-12-04 ladder ruling as updated on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)) are quoted and cited in [Section 1.3](#13-standing-owner-rulings-that-govern-this-design) and remain owned by their source documents' ledgers. Every row below (`D1` through `D19`) is **the designer's decision, never an owner ruling, and the owner may overturn any of them** ([`D-PR2`](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D1"></a>[`D1`](#D1) | **Designer's decision; the owner may overturn this.** Separate policy authority from criteria freeze: acceptance criteria and policies are immutable to the seat executing against them and amendable with recorded provenance by the authority level above (`plan`, `design`, or `owner`, aligned with [`OQ-CR7`](../reference/criterion-repair.md#OQ-CR7)). | 2026-11-03; aligned 2026-11-27 | [Section 2.2](#22-governing-principles), [Section 3.2](#32-separating-criteria-freeze-from-policy-authority-d1) | Partly: workers cannot self-amend criteria, `design` amends item blocks on `OBSTACLE: definition` (`blocked.go`), and `SupersedeCriterion` (`item.criterion-superseded`) is built in [`tools/tillr-item/item/supersede.go`](../../tools/tillr-item/item/supersede.go) (`tools/tillr-item/internal/cli/cli.go`, `tools/tillr-drain/internal/criterionsupersession/`); typed policy-ledger authority checks are not built |
| <a id="D2"></a>[`D2`](#D2) | **Designer's decision; the owner may overturn this.** Four-level authority ladder (`worker` < `plan` < `design` < `owner`), distinct from within-seat model escalation (`SeatEscalation` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go)) and excluding the operator (`R-OD1`); how `plan`-level conflicts route on single-worker items is [`OQ-ECL5`](#OQ-ECL5). | 2026-11-03; aligned 2026-12-02 | [Section 3.1](#31-the-four-authority-levels) | Partly: `build -> design -> owner` plus direct-owner `access` holds and `delivery` fork restaging are built (`internal/triage/obstacle.go`, `blocked.go`); no separate `plan` conflict stop is built |
| <a id="D3"></a>[`D3`](#D3) | **Designer's decision; the owner may overturn this.** Replace ad-hoc `blocked` strings with an append-only structured `item.conflict` record carrying conflict subkind (`contradiction`, `ambiguity`, `gap`), cited sources/policies, candidate resolutions, and non-binding leaning. | 2026-11-03; aligned 2026-12-02 | [Section 4.1](#41-what-is-stored-today-and-what-d3-extends) | Partly: `item.conflict` (`tools/tillr-item/item/conflict.go`), closed seven-kind `OBSTACLE:` reports with optional `DECISIONS:` (`tools/tillr-drain/internal/triage/obstacle.go`), and `cited_decisions` snapshotting (`internal/settleddecisions/`) are built; `subkind`, `policies_checked`, and `candidate_resolutions` are not |
| <a id="D4"></a>[`D4`](#D4) | **Designer's decision; the owner may overturn this.** Route specification conflicts mechanically from cited policy `authority`, protected path matches, and [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) scope rules — never by the raising worker's guess — with `design` preparing owner packets rather than deciding `owner`-authority questions, and temporary permission/fence grants retired under [`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger). | 2026-11-03; aligned 2026-12-02 | [Section 5](#5-escalation-routing) | Partly: obstacle-kind and item-provenance routing (`reportedBlock` in `blocked.go`), first-conflict settled-decision bypass ([`tillr-settled-decision-conflicts.md`](../reference/tillr-settled-decision-conflicts.md)), and `conflict-answer@v1` pre-landing checks (`internal/conflictcheck/`) are built; general policy-authority lookup is not |
| <a id="D5"></a>[`D5`](#D5) | **Designer's decision; the owner may overturn this.** On conflict, release the running-agent slot immediately while preserving the item's worktree and session handle (`R-GP2`, `D-JL13`), land design/question commits on `main` ahead of the item ([`OQ-GP6`](./tillr-graph-is-the-path.md#OQ-GP6)), and resume the worker on a trunk holding the answer (`D-JL32`). | 2026-11-03; aligned 2026-11-27 | [Section 4.2](#42-raising-discipline-and-slot-release-d5) | Yes (`conflictDecision` and `reportedBlock` in `tools/tillr-drain/drain/blocked.go`) |
| <a id="D6"></a>[`D6`](#D6) | **Designer's decision; the owner may overturn this.** Represent machine-checked policies as Markdown files with typed YAML frontmatter (`id`, `authority`, `applies_to`, `invariants`, optional `parameter` with `canonical_source`, and optional `triggers`), governed by [`OQ-ECL1`](#OQ-ECL1)–[`OQ-ECL3`](#OQ-ECL3) and [`OQ-ECL7`](#OQ-ECL7). | 2026-11-03 | [Section 6.1](#61-the-policy-ledger-d6-d7) | No |
| <a id="D7"></a>[`D7`](#D7) | **Designer's decision; the owner may overturn this.** Require plans/staging to bind applicable policy `parameter` values as typed fields rather than free prose so invalid or drifting values fail before `build`. | 2026-11-03 | [Section 6.1](#61-the-policy-ledger-d6-d7) | No |
| <a id="D8"></a>[`D8`](#D8) | **Designer's decision; the owner may overturn this.** Run four deterministic zero-LLM checks before review: `C1` (plan parameter vs policy), `C2` (canonical-source code/config drift), `C3` (brief trigger-lexicon scan), and `C4` (policy-ledger modification provenance guard, rollout per [`OQ-ECL6`](#OQ-ECL6)). | 2026-11-03; aligned 2026-11-27 | [Section 6.2](#62-four-deterministic-checks-before-review-d8) | No |
| <a id="D9"></a>[`D9`](#D9) | **Designer's decision; the owner may overturn this.** Run post-gate compliance review in a fresh session (`D-PSS1`) over `{id, invariants}` summaries of path-matched policies after `C1`–`C4` pass, aligned with [the compliance officer](./tillr-design-document-check.md) and [diff review](./tillr-diff-review.md). | 2026-11-03; aligned 2026-11-27 | [Section 7.1](#71-reviewers-check-residual-semantic-compliance-after-c1c4-d9) | No (tracked with [`tillr-design-document-check.md`](./tillr-design-document-check.md) and [`tillr-diff-review.md`](./tillr-diff-review.md)) |
| <a id="D10"></a>[`D10`](#D10) | **Designer's decision; the owner may overturn this.** Keep the policy corpus and casebook out of worker prompts; inject only `ObstacleContract` plus one-line derived stop triggers for path-matched policies. | 2026-11-03 | [Section 7.2](#72-workers-receive-narrow-stop-triggers-not-the-policy-corpus-d10) | Partly: `ObstacleContract` is injected (`internal/triage/obstacle.go`); per-policy derived stop triggers are not |
| <a id="D11"></a>[`D11`](#D11) | **Designer's decision; the owner may overturn this.** Present owner-routed conflicts as one-screen decision packets with bounded options and a non-binding designer leaning ([`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger) forbids auto-applying unanswered leanings), delivered per [`OQ-ECL4`](#OQ-ECL4). | 2026-11-03; aligned 2026-11-27 | [Section 8](#8-the-owner-interface) | Partly: Vantage `question` directives (`status = "question"`) and `NEXT-ACTOR: owner` holds are built; structured multi-option conflict cards are not |
| <a id="D12"></a>[`D12`](#D12) | **Designer's decision; the owner may overturn this.** Store precedent-setting conflict resolutions and owner corrections in a casebook indexed by policy `id` and `applies_to` globs for planners and designers. | 2026-11-03 | [Section 9.1](#91-the-precedent-casebook-d12) | No |
| <a id="D13"></a>[`D13`](#D13) | **Designer's decision; the owner may overturn this.** Record each conflict's escalation trajectory (`origin_level -> resolved_by_level` and missed earlier check) so recurring paths tighten `C1`–`C3` and stop triggers. | 2026-11-03; aligned 2026-11-27 | [Section 9.2](#92-escalation-trajectory-feedback-d13-and-replay-drills-d14) | Partly: `item.conflict` transitions (`conflict.go`) and `drain-repeated-item-conflicts` ([`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)) are built; missed-defence root-cause tags are not |
| <a id="D14"></a>[`D14`](#D14) | **Designer's decision; the owner may overturn this.** Prove the ladder with one end-to-end replay drill per policy class (`owner` parameter, `design` invariant, and `C3` ambiguous brief), starting with `upstream.follow-ref`, and gate `C4` hard refusal per [`OQ-ECL6`](#OQ-ECL6). | 2026-11-03 | [Section 9.2](#92-escalation-trajectory-feedback-d13-and-replay-drills-d14), [Section 12](#12-the-motivating-case-replayed) | No |
| <a id="D15"></a>[`D15`](#D15) | **Designer's decision (originally implementing the 2026-12-04 ladder ruling; the direct `owner` conflict/obstacle promotion rung was superseded on 2026-12-19 by [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds), which retires `conflict-owner` and `obstacle-owner` and routes genuine owner decisions to design `OQ-*` open questions / `question-open` and machinery or repeat failures to `conflict-whale` or `drain`); the owner may overturn this.** Originally unified conflict and hold paths onto `worker -> designer -> whale (if active/available) -> owner` by adding `WaitingOn = "whale"`, conflict `Status = "whale"`, and `ReasonConflictWhale = "conflict-whale"`, checking whale presence via `foreground_delivery` (`tools/tillr-drain/internal/escalation`), with a `30m` bound (`whale_escalation_bound`). | 2026-12-04; owner rung superseded 2026-12-19 | [Section 3.3](#33-unified-operational-escalation-ladder-d15), [Section 5.2](#52-escalation-flow-across-seats) | Yes (`RouteEscalation` in `tools/tillr-drain/internal/escalation/whale.go`, `whale` conflict status in `tools/tillr-item/item/conflict.go`, and `ReasonConflictWhale` in `tools/tillr-drain/internal/drainmodel/constants.go`; retired-owner-hold tests updated in `7382f964` and `d73ae026`) |
| <a id="D16"></a>[`D16`](#D16) | **Designer's decision (originally implementing the 2026-12-04 ladder ruling; direct `owner` conflict/obstacle holds were subsequently retired on 2026-12-19 in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn this.** Migrated the 19 production `WaitingOn = "owner"` sites across `tools/tillr-drain/drain/` (`blocked.go`, `repeated_ending.go`, `loop.go`, `document_prerequisite.go`, `design_repeat.go`, `owner_question.go`) plus the 2 `tools/tillr-drain/internal/amendment/` sites (`left_undone.go`, `settle.go`) onto `RouteEscalation`. | 2026-12-04; owner holds retired 2026-12-19 | [Section 5.4](#54-migration-of-all-19-waitingon--owner-sites-in-toolstillr-draindrain-plus-2-in-internalamendment-d16) | Yes (`RouteEscalation` wired across `tools/tillr-drain/drain/`, with `conflict-owner` and `obstacle-owner` subsequently retired under the 2026-12-19 update to [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)) |
| <a id="D17"></a>[`D17`](#D17) | **Designer's decision (implementing the executable-handler invariant in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn this.** Extend `holdrules.Rule` with closed `HandlerKind` (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history`), `HandlerID`, and `HumanPhrase` fields while demoting `Mover` to human-readable display text only (with `node-answer-unread` classified as `HandlerWhale` / `rung:whale` because `unreadAnswerHold` in `workflow_order.go` is a live production writer). | 2026-12-04; amended 2026-12-05 | [Section 13.3](#133-complete-hold-reason-executable-handler-table-all-160-existing-reasons-plus-conflict-whale), [Section 14.1](#141-structured-handler-fields-on-holdrulesrule-d17) | Yes (`holdrules.Rule` in `tools/tillr-drain/holdrules/holdrules.go`) |
| <a id="D18"></a>[`D18`](#D18) | **Designer's decision (implementing the executable-handler invariant in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn this.** Export live `LoopHandlerRegistry`, `SeatHandlerRegistry`, `ItemStateHandlers`, and `ConflictStateHandlers` maps from `tools/tillr-drain/drain` (backed by `internal/escalation` obeying `TestArchitecture`) so every non-terminal state's `HandlerID` resolves directly to executable Go code. | 2026-12-04 | [Section 14.2](#142-live-handler-registries-in-tillr-drain-d18) | Yes (exported in `tools/tillr-drain/drain/why.go`) |
| <a id="D19"></a>[`D19`](#D19) | **Designer's decision (implementing the executable-handler invariant in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)); the owner may overturn this.** Enforce the executable-handler invariant in CI via `TestContractEveryNonTerminalStateHasExecutableHandler` (covering item states, conflict states, all hold reasons, banning prose-only `drain;` movers, and AST-verifying zero live writers for `HandlerHistory` entries) and `TestNoUnapprovedDirectOwnerWaitingOn` in `tools/tillr-drain/contract_test.go`. | 2026-12-04 | [Section 14.3](#143-contract-and-ast-tests-in-ci-d19) | Yes (`TestNoUnapprovedDirectOwnerWaitingOn` and `TestContractEveryNonTerminalStateHasExecutableHandler` in `tools/tillr-drain/contract_test.go`) |
| <a id="D-ADFT1"></a>[`D-ADFT1`](#D-ADFT1) | **Designer's decision, made while answering filed-request definition conflicts; the owner may overturn it.** `Loop.closingCheckAlreadyOnTrunk` in [`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go) loads the item's recorded amendments and criterion replacements (`amendment.CriterionReplacementsForItem`) and renders `amendment.FormatVerifierAmendmentSection` into the `verify` brief alongside `item.RequestWords`, and `EvidenceClaimsAlreadyFixed` (`alreadyFixedPhrase` in [`tools/tillr-drain/internal/docintake/definition_already_fixed.go`](../../tools/tillr-drain/internal/docintake/definition_already_fixed.go)) recognizes `"already satisfied"`. **Rejected:** mutating `request_words` on deferred follow-ups to strip the parent paragraph, which violates Principle P1. | 2026-12-20, designer | [Section 15.2](#152-carry-active-amendments-into-loopclosingcheckalreadyontrunk-d-adft1) | No |
| <a id="OQ-ECL2"></a>[`OQ-ECL2`](#OQ-ECL2) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard drift-guard engineering; owner may overturn).** Name the gate's copy as canonical now and watch both duplicate locations until consolidated (Option A). | 2026-12-02, designer | [Section 6.2](#62-four-deterministic-checks-before-review-d8) | No |
| <a id="OQ-ECL3"></a>[`OQ-ECL3`](#OQ-ECL3) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — settled by 2026-11-19 provenance rulings; owner may overturn).** Draft only; an unrecorded owner-level policy takes effect only after owner ratification (Option A). | 2026-12-02, designer | [Section 5](#5-escalation-routing) | No |
| <a id="OQ-ECL4"></a>[`OQ-ECL4`](#OQ-ECL4) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard notification engineering; owner may overturn).** Batch non-blocking owner questions in the review queue and push an immediate alert only when an active item or its dependents stall on the owner (Option A). | 2026-12-02, designer | [Section 8](#8-the-owner-interface) | No |
| <a id="OQ-ECL5"></a>[`OQ-ECL5`](#OQ-ECL5) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard routing engineering; owner may overturn).** Route plan-level conflicts on items without a separate planner directly to the `design` seat (Option A). | 2026-12-02, designer | [Section 5](#5-escalation-routing) | No |
| <a id="OQ-ECL6"></a>[`OQ-ECL6`](#OQ-ECL6) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard gate rollout engineering; owner may overturn).** Warn during the initial replay drills, then switch the policy-ledger modification guard (`C4`) to hard gate refusal once drills pass with zero false positives (Option A). | 2026-12-02, designer | [Section 6.2](#62-four-deterministic-checks-before-review-d8) | No |
| <a id="OQ-ECL7"></a>[`OQ-ECL7`](#OQ-ECL7) | **Designer's decision (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) — standard incremental migration engineering; owner may overturn).** Convert existing prose rules into typed policy-ledger entries on first touch, starting with `upstream.follow-ref` as the proving case (Option A). | 2026-12-02, designer | [Section 6.1](#61-the-policy-ledger-d6-d7) | No |

---

## Open Questions

1. <a id="OQ-ADFT1"></a>💬 **OQ-ADFT1: When a deferred follow-up's amended scope is already satisfied on trunk, should a verified `resolved-elsewhere` transition satisfy the deferral automatically without owner `ReleaseDeferred`, and how should `tillr-drain` stop looping when `closingCheckAlreadyOnTrunk` cannot run?**

   A deferred follow-up request carries its parent request's full `request_words` verbatim (`recordDeferrals` in [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go)). When the deferred work has already landed on trunk — as in the motivating `skip-gate-on-objection-ending` follow-up (`de797b693b52`, `e18b0b8299f1`) and `watch-exempt-sync-design-resolved-elsewhere` follow-up (`de797b693b52`, `4c4563fa653c`) — [Principle P3](../reference/tillr-request-amendment.md#11-standing-principles) (`ReleaseDeferred` / `ReadDeferralSummary` only counting `landed` and released `closed` follow-ups) collides with [Landing principle 10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall) (`Loop.resolveVerifiedAlreadyOnTrunk` transitioning to `StateResolvedElsewhere`), and an empty or unamended `claimCheck` from `Loop.closingCheckAlreadyOnTrunk` cycles indefinitely across `build`, `design`, `conflict-whale`, and `escalation.PromoteWhaleBound` ([Section 15](#15-closing-amended-deferred-follow-ups-already-satisfied-on-trunk-d-adft1)).

   - **Option A (verified `resolved-elsewhere` satisfies the deferral; whale/drain closes when `verify` is unavailable):** Extend `ReadDeferralSummary` and `ReadDeferralOrigin` in [`tools/tillr-item/item/amendment_deferral.go`](../../tools/tillr-item/item/amendment_deferral.go) to treat `State == "resolved-elsewhere"` (carrying a trunk-commit `MoveReceipt` from `resolveVerifiedAlreadyOnTrunk` or an operator receipt) as delivered alongside `landed`, without setting `NeedsOwner` or requiring `ReleaseDeferred`. Apply [`D-ADFT1`](#D-ADFT1) so `closingCheckAlreadyOnTrunk` judges against the active amendment and recognizes `"already satisfied"`. When `closingCheckAlreadyOnTrunk` returns an empty `claimCheck` on a repeat already-on-trunk claim (e.g., `verify` seat unmapped), hold on a named non-looping drain/tooling fault rather than cycling through `build` → `design` → `PromoteWhaleBound`. For the motivating follow-ups, close `skip-gate-on-objection-ending` (`de797b693b52`, `e18b0b8299f1`) and `watch-exempt-sync-design-resolved-elsewhere` (`de797b693b52`, `4c4563fa653c`) as `resolved-elsewhere`.
   - **Option B (keep owner `ReleaseDeferred` mandatory for every non-`landed` deferred follow-up):** Keep `ReadDeferralSummary` counting only `landed` and owner-released `closed` follow-ups. Even when `closingCheckAlreadyOnTrunk` confirms the work is already on trunk, a deferred follow-up requires an explicit `tillr item release-deferred <followup-id> --owner-words <dated-verbatim-quote>` (or surfaces `NeedsOwner = true` after transitioning to `resolved-elsewhere` so the owner still reviews the parent's deferral accounting). Apply [`D-ADFT1`](#D-ADFT1) and stop `PromoteWhaleBound` from bouncing an already-diagnosed empty-`claimCheck` conflict back to `design`.
   - **Option C (allow `no_change` on already-landed deferred follow-ups to settle via `resolveKindElsewhere` with receipt):** In addition to [`D-ADFT1`](#D-ADFT1) and treating `resolved-elsewhere` as delivered in `ReadDeferralSummary`, relax `allowsSingleWorkerNoChange` (and `planned-build@v1` `work` stage settlement) in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) so a build worker on an amended conflict-returned request whose scope explicitly confirms already-landed trunk commits can end cleanly via `no_change` citing those ancestor commits, verified by the same read-only check before transitioning to `resolved-elsewhere`.

   <!-- vantage: question id=OQ-ADFT1 leaning="Option A: it upholds Landing principle 10 (already-on-trunk work closes itself) and prevents deferred follow-ups from stalling parent summaries or burning quota in build/design/whale loops, while preserving ReleaseDeferred for genuinely dropped cases." -->

   _Leaning:_ Option A. It upholds [Landing principle 10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall), keeps `ReleaseDeferred` strictly for genuinely dropped or unbuilt deferred cases (honoring [Principle P3](../reference/tillr-request-amendment.md#11-standing-principles)), and stops already-landed deferred follow-ups from spinning through `build`, `design`, and `PromoteWhaleBound`.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-ECL1: When a repository maintains a patched fork of an upstream project such as `earendil-works/pi`, should that fork follow the newest upstream release tag or upstream `main`?**

   A worker told to *"base on upstream's latest"* faces two incompatible targets: the newest cut release tag, or the moving tip of `main`. Tillr's fork-rebase lander already supports release-following forks, whereas tracking a branch tip requires rebasing outside automated release requests. Settling `upstream.follow-ref` fixes both the standing fork rule and the first proving policy in the ledger; leaving it unset leaves fork rebases without a ratified target.

   - **A — Follow the newest upstream release tag.** Automated rebase items advance only when upstream cuts a release, keeping unreleased `main` churn out of the fork; pulling an unreleased upstream commit takes an explicit one-off exception from you.
   - **B — Follow upstream `main`.** The fork tracks upstream's tip directly and picks up upstream changes immediately, at the cost of rebasing and resolving conflicts against unreleased commits whenever `main` moves.

   <!-- vantage: question id=OQ-ECL1 leaning="A — release tags move intentionally and match the release-following rebase path already built in the lander, whereas tracking main imports every unreleased upstream break." -->

   _Leaning:_ A — release tags move intentionally and match the release-following rebase path already built in the lander, whereas tracking `main` imports every unreleased upstream break.

   **Answer:**
   > _(empty — fill in when decided)_
