---
title: "Two item kinds in one charter, recorded decision moves, and hook handoffs to the owner"
status: in-review
stage: DESIGN
updated: 2026-11-30
next: "Rule OQ-CK1, OQ-CK2, and OQ-CK3 to release the held build tasks ck1–ck5 in tillr-charter-kinds-moves-and-owner-handoff-plan.md, and review D-CK1 to D-CK6 in the Decision Ledger."
depends-on:
  - tillr-core-and-git-landing.md
  - tillr-idea-pipeline.md
  - tillr-separable-parts.md
  - tillr-per-step-question-holds.md
  - ../reference/authority-not-approval.md
  - ../tillr/decision-provenance-review.md
tags:
  - tillr
  - charters
  - definitions
  - items
  - lifecycle
  - hooks
  - drain
summary: "Answers a consuming repository's two open charter requests — per-kind lifecycles in one charter versus cross-store links (OQ-CK1), and actor/reason on unfinished-state moves versus move-linked decision records (OQ-CK2) — specifies how complete-item hands an item and proposal to the owner without finishing it (OQ-CK3), states what existing version 1 charter files change (D-CK6), and pairs with companion plan tillr-charter-kinds-moves-and-owner-handoff-plan.md staging five per-question-held build tasks (ck1–ck5)."
vantage:
  status-chip: true
---

# Two item kinds in one charter, recorded decision moves, and hook handoffs to the owner

**Status:** Not built (`rg -n 'LifecycleFor|DefaultKind|lifecycle_run_id|settled-run' tools/` and `rg -n '\bKind\b' tools/tillr-item/item/apply.go tools/tillr-item/item/schema.go` both return nothing at `e83b81e33832`). Inherited owner rulings live in [§2](#2-governing-rulings-and-invariants); [`OQ-CK1`](#OQ-CK1), [`OQ-CK2`](#OQ-CK2), and [`OQ-CK3`](#OQ-CK3) await the owner's ruling in [Open Questions](#open-questions); [`D-CK1`](#D-CK1) through [`D-CK6`](#D-CK6) in the [Decision Ledger](#decision-ledger) are designer's decisions from a consumer request that the owner may overturn ([decision provenance review §6](../tillr/decision-provenance-review.md#6-how-this-stops-happening)); and companion plan [`tillr-charter-kinds-moves-and-owner-handoff-plan.md`](./tillr-charter-kinds-moves-and-owner-handoff-plan.md) stages five build tasks (`ck1`–`ck5`), each held only on the question whose answer governs its code ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), [per-step question holds](./tillr-per-step-question-holds.md)).

> **In short.** A consuming pipeline running `completes: "hook"` hit three charter limits once real findings and bugs shared one queue: one charter declares only one flat state graph (`R3-1`), `tillr item state` refuses `--reason` and `--by` on moves between unfinished states (`R3-2`), and `complete-item` can either finish an item or decline completion (`RefusalNoOp`) without parking an unfinished draft for owner review. Adding optional `kinds` lifecycles under `version: 1` (`items.kind`), recording `--reason` and `--by` on unfinished moves (required when `transitions[].decision` is `true`), and accepting unfinished waiter/proposal handoffs on `complete-item` exit `0` resolves all three while keeping existing `version: 1` charters byte-compatible.

**Why it matters.** On 2026-11-25, a consumer repository running [`tillr`](./tillr-core-and-git-landing.md) against the 2026-11-24 pack reported its two highest-priority charter gaps after real queue use (`R3-1` and `R3-2` in [What tillr changes for a consuming pipeline §7.4](./tillr-separable-parts.md#74-further-requests), left open in [§7.7 of that document](./tillr-separable-parts.md#77-questions-the-requests-leave-open)), alongside the completion-hook handoff those gaps sit beside. Without per-kind lifecycles, a `finding` can move into a `bug`-only state whenever both share one store for `blocked_by` edges and `item:<id>` pointers; without move receipts on unfinished states, owner triage moves (`awaiting-owner -> approved`) leave blank actor and reason in `item_history`; and without a handoff answer on `complete-item`, an agent run that finishes drafting a bug report either lies that the item is `finished` or declines completion and triggers repeated `RefusalNoOp` retries.

**The shape.** Ground the three live code constraints in [§1](#1-what-the-tree-does-today) and the governing rulings in [§2](#2-governing-rulings-and-invariants), evaluate per-kind lifecycles versus cross-store links in [§3](#3-two-item-kinds-one-charter-versus-links-across-two-stores), evaluate move receipts versus `decision.record` rows in [§4](#4-the-owners-moves-reason-and-actor-on-the-move-versus-a-decision-record), specify `complete-item` owner/proposal handoffs and crash recovery in [§5](#5-handing-an-item-to-the-owner-from-complete-item-without-finishing-it), show exact `version: 1` charter diffs in [§6](#6-what-a-charter-file-written-today-must-change), summarize the five per-question-held build tasks in [§7](#7-build-slices), and present [`OQ-CK1`](#OQ-CK1)–[`OQ-CK3`](#OQ-CK3) and [`D-CK1`](#D-CK1)–[`D-CK6`](#D-CK6) in [Open Questions](#open-questions) and the [Decision Ledger](#decision-ledger).

**Cost.** Five additive build commits (`ck1`–`ck5`) across `tools/tillr/definition`, `tools/tillr/store`, `tools/tillr/watch`, `tools/tillr-store`, `tools/tillr-item`, `tools/tillr-drain`, and `tools/tillr-view`, leaving `git-landing` and `examples/recorded-verdict` unchanged under `D-CG3`.

**Start at:** [§3](#3-two-item-kinds-one-charter-versus-links-across-two-stores) through [§6](#6-what-a-charter-file-written-today-must-change) for the three tradeoffs and charter diff, then [Open Questions](#open-questions) to rule [`OQ-CK1`](#OQ-CK1)–[`OQ-CK3`](#OQ-CK3).

**Needs your ruling:** [`OQ-CK1`](#OQ-CK1) (per-kind lifecycles in one charter and store versus separate stores with cross-store pointers), [`OQ-CK2`](#OQ-CK2) (`reason` and `by` directly on state moves versus `decision.record` move rows), and [`OQ-CK3`](#OQ-CK3) (whether `complete-item` handoffs may target any charter-declared unfinished waiting state or only `blocked`).

**Awaits your review:** the six designer's decisions [`D-CK1`](#D-CK1) through [`D-CK6`](#D-CK6) in the [Decision Ledger](#decision-ledger). You may overturn any of them.

**Reads with:** [the core and the `git-landing` charter](./tillr-core-and-git-landing.md) (charter direction, `D-CG3`, and `complete-item`), [what tillr promises a consumer](./tillr-separable-parts.md) (`R3-1`, `R3-2`, `R3-8`, and consumer stability), [the idea-to-code pipeline](./tillr-idea-pipeline.md) (`D-IP1` and `D-IP2` on `items.kind` and single-store edges), [what a workflow on a store that does not land still lacks](./tillr-non-landing-workflow-gaps.md) (non-landing `evaluator_slot` and plain-lane boundaries), [per-step question holds](./tillr-per-step-question-holds.md) ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) companion-plan holds), and [charters guide](../guide/charters.md) (authoring `version: 1` charters).

**Words.** Item, run, criterion, verdict, hold, and lane keep their meanings in [the vocabulary](./tillr-vocabulary.md#5-the-words); charter ("definition" in code), role state, finished state, store that does not land, and completion hook (`complete-item`) keep their meanings in [the core and `git-landing`](./tillr-core-and-git-landing.md#the-words-this-document-uses); consumer keeps its meaning in [separable parts](./tillr-separable-parts.md#the-words-this-document-uses). Three terms are used with exact meanings here:

- **Kind lifecycle** *(coined here)*: one complete state vocabulary (`states`, `ready`, `blocked`, `closed`, `finished`, and `transitions`) bound to a named item kind (`items.kind`) inside a charter's `kinds` map.
- **Decision transition** *(coined here)*: a charter-declared transition carrying `"decision": true`, marking a state move that represents a human or coordinating-agent judgment and therefore requires recorded actor and reason provenance.
- **Owner handoff** *(coined here)*: a `complete-item` exit-`0` settlement that moves an item out of `ready` into an unfinished waiting state with a required `waiter` (such as `"owner"`), a required `reason`, and an optional typed `proposal` pointer without marking the item `finished` or requiring `owner-only` criterion verdicts up front.

---

## 1. What the tree does today

Re-reading the Go packages at `555c0414` on 2026-11-25 and again at `e83b81e33832` on 2026-11-30 confirms the exact mechanics behind all three gaps:

1. **One flat lifecycle per charter, and no `kind` on an item.** `Definition` in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) has one top-level `states` slice, single `ready`, `blocked`, and `closed` strings, one `finished` slice, and one `transitions` list (alongside store-wide `prerequisites`, `completes`, `retention`, `brief_template`, `default_criteria`, `document_paths`, `hooks`, and `observability`). `checkJSONKeys` in `definition.go` inspects only `reflect.String`, `reflect.Int`, `reflect.Struct`, and `reflect.Slice` fields, rejecting any unknown key such as `"kinds"` or `"default_kind"`. On the store side, `itemPayload` in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go) has no `kind` field (strict decoding refuses `"kind"` as `unknown-field`), `items` in [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) has no `kind` column, and `Set` in [`tools/tillr/definition/store.go`](../../tools/tillr/definition/store.go) checks `SELECT item_id, state FROM items` against one flat `next.Parsed.States` set. When findings and bugs share one store so `blocked_by` edges and `item:<id>` pointers can join them, nothing stops a finding from moving into `reported` or a bug from moving into `inconclusive`.
2. **`--reason` and `--by` are refused on unfinished-to-unfinished moves.** `checkStateReceipt` in [`tools/tillr-item/item/finished_receipt.go`](../../tools/tillr-item/item/finished_receipt.go) computes `entering := !wasFinished && nowFinished`, `leaving := wasFinished && !nowFinished`, and `releasing := currentState == d.Blocked && to == d.Ready`. It refuses `--reason` with `flag-not-stored` unless `entering || leaving || to == d.Blocked || releasing`, and refuses `--by` with `flag-not-stored` unless `entering || leaving || releasing` (even `to == d.Blocked` refuses `--by`). `SetStateWithReceipt` in [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go) calls `recordLifecycle` only on those branches, so `readStateMoves` in [`tools/tillr-view/item_history.go`](../../tools/tillr-view/item_history.go) records blank `Actor` and `Reason` for every owner decision between unfinished states (such as `awaiting-owner -> approved` or `approved -> in-queue`).
3. **`complete-item` can finish an item or decline completion (`RefusalNoOp`), never hand an unfinished item to the owner.** Following `R3-8` ([`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md) and `CompleteItem` in [`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go)), `complete-item` supports two valid shapes:
   - a **deliberate decline** (`{"complete": false, "reason": "<nonblank>"}` with no `state` or `resolves_via` on exit `0` or `1`), on which `CompleteItem` returns `Completed: false` and `settleHook` calls `l.refuse(..., RefusalNoOp)` — keeping the item in `ready`, incrementing the refusal counter, and retrying or faulting the item rather than parking it for the owner (while a bare non-zero exit without a valid decline object raises `complete-item-fault`);
   - a **finished settlement** (`{"state": "<finished>", "reason": "<nonblank>", "resolves_via": "<optional>"}` on exit `0`), on which `CompleteItem` requires `d.IsFinished(answer.State)` — faulting with `"hook must name a finished state and a nonblank reason"` (`complete-item-fault`) if `answer.State` is unfinished — and unconditionally passes `--require-verdicts` to `tillr-item state`.

   Neither shape lets a hook say *"the agent finished drafting this proposal and satisfied its verification criteria; move the item out of `ready` to wait on the owner without finishing it."*

---

## 2. Governing rulings and invariants

Four settled rulings in the repository bound any design here:

- **The owner's 2026-11-16 charter direction** ([The core and the `git-landing` charter §1](./tillr-core-and-git-landing.md#1-the-direction-in-the-owners-words) and `D-CG3`) establishes five invariants:
  - states and allowed transitions are declared in the charter, not in Go code;
  - role states (`ready`, `blocked`, `closed`, `finished`) tell the core how to dispatch and hold without hardcoding state names;
  - *"No item reaches a finished state without a recorded verdict against its criteria"*;
  - *"No item waits without a named next step and an actor who takes it"*;
  - under `D-CG3`, core additions must leave `git-landing` behaving identically, existing suites green, and older stores openable.
- **Item kinds and single-store edges** ([`D-IP1` and `D-IP2` in The idea-to-code pipeline §6](./tillr-idea-pipeline.md#6-decisions-and-open-questions)) already chose a `kind` column on `items` and an `item_edges` table in one SQLite store for tillr's own unbuilt `idea`, `design`, and `build` kinds, rather than separate stores per kind.
- **Provenance discipline** ([`D-PR2`, `OQ-PR21`, and `OQ-PR22` in Decision provenance review](../tillr/decision-provenance-review.md#OQ-PR21)) requires that choices affecting what the owner writes, sees, or operates be put to the owner as open questions, and that designer-originated mechanisms be labeled as designer's decisions the owner may overturn.
- **Per-step question holds** ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), 2026-11-27, implemented in [per-step question holds](./tillr-per-step-question-holds.md)) allows a `stage: DESIGN` document to pair with a stamped `stage: DECIDED` companion plan in which each build task declares only the open question(s) whose answer governs that task's code.

---

## 3. Two item kinds: one charter versus links across two stores

The consumer's queue holds two item kinds — `finding` (an automated or exploratory observation to verify) and `bug` (a confirmed defect to draft, review, and report) — that point at one another (`blocked_by` edges, `--resolves-via item:<id>`, `--waiter item:<id>`) while following distinct state graphs.

### 3.1 The two options

| Dimension | Option A: Per-kind lifecycles in one charter (one store) | Option B: Separate charters across two stores with cross-store links |
| :--- | :--- | :--- |
| **Lifecycle isolation** | `Definition` declares `kinds.<kind>` lifecycles; `items.kind` binds each item to its kind's `states`, roles, `finished` set, and `transitions`. A `finding` cannot enter a `bug`-only state. | Each store has its own single-lifecycle `store.definition`. Isolation comes from file separation. |
| **Edges and pointers** | Existing `item_edges (item_id, blocked_by)` foreign keys, `checkWaitingOn` (`item:<id>`), and `checkStateReceipt` (`--resolves-via item:<id>`) work in one SQLite transaction with `PRAGMA foreign_keys = ON`. | Foreign keys cannot cross SQLite files. Every `item:<id>` pointer and `blocked_by` edge needs a new `store:<alias>:<id>` scheme, a store-registry file, and cross-file existence checks with no transactional integrity. |
| **Drain planning and lanes** | One `tillr drain loop` plans ready findings and ready bugs in one pass against one lane pool and one backend policy; blocker satisfaction (`blockerSatisfied` in [`tools/tillr-drain/drain/definition.go`](../../tools/tillr-drain/drain/definition.go)) resolves `d.LifecycleFor(kind).IsFinished(state)` in memory. | Requires running two `tillr drain loop` processes (splitting lane capacity and agent caps across processes) or teaching `tillr-drain` to attach multiple stores at once. |
| **Observatory, `why`, and `watch`** | One `events` sequence, one `tillr view waiting` list, and one `tillr-watch` source cover both kinds together. | Every CLI and web view (`waiting`, `why`, `status`, Item page links, `tillr-watch`) must federate across stores or force the owner to check two dashboards. |
| **Charter independence** | Kinds in one charter share store-wide `completes`, `retention`, `prerequisites`, and `hooks` program (receiving `--item`, from which `tillr item show` gives `kind`). | Two kinds can use different `completes` modes (`"landing"` vs `"hook"`) without sharing a hook binary. |

### 3.2 Recommendation and designer specification (`D-CK1`, `D-CK2`)

**Recommendation ([`OQ-CK1`](#OQ-CK1)):** Choose **Option A** (per-kind lifecycles in one charter and one store). Findings and bugs in one product pipeline are one queue operated by one owner: splitting them across SQLite files breaks foreign-key integrity on `item_edges`, forces cross-DB pointer syntax into every `item:<id>` consumer, and splits `tillr view waiting` and lane capacity in half, all to avoid a `kinds` map in `Definition` and a `kind` column that [`D-IP1`](./tillr-idea-pipeline.md#6-decisions-and-open-questions) already calls for.

Under Option A, the designer specifies the charter and item mechanics as follows ([`D-CK1`](#D-CK1) and [`D-CK2`](#D-CK2), designer's decisions that the owner may overturn):

- **`Lifecycle` and `Definition.Kinds` (`D-CK1`).** Define a `Lifecycle` struct (`States`, `Ready`, `Blocked`, `Closed`, `Finished`, `Transitions`) in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go), backed on `Definition` alongside optional `Kinds map[string]Lifecycle` (`json:"kinds,omitempty"`) and `DefaultKind string` (`json:"default_kind,omitempty"`):
  - **Strict JSON key validation:** extend `checkJSONKeys` in `definition.go` with `reflect.Bool` (rejecting `"null"` booleans) and `reflect.Map` (rejecting `"null"` maps unless empty, rejecting duplicate map keys, validating each map key against `^[a-z][a-z0-9-]*$`, and recursing into `Lifecycle` values), and expand embedded `reflect.Struct` fields if `Lifecycle` is embedded anonymously so top-level `"states"`, `"ready"`, `"blocked"`, `"closed"`, `"finished"`, and `"transitions"` keep identical validation.
  - **Kind names:** lowercase ASCII slug (`^[a-z][a-z0-9-]*$`). `default_kind` is rejected unless `len(d.Kinds) > 0` and `d.Kinds` declares `d.DefaultKind`.
  - **Two authoring forms when `kinds` is present:**
    - *Explicit per-kind lifecycles* (the `finding` + `bug` case): top-level `states`, `ready`, `blocked`, `closed`, `finished`, and `transitions` are omitted, and every entry in `kinds` declares a complete valid `Lifecycle` (verified by the existing state, role, finished, and transition rules).
    - *Shared lifecycle with named kinds* (the `git-landing` `idea`/`design`/`build` case): top-level `Lifecycle` is present, and a `kinds.<k>` entry with empty `states` inherits the top-level `Lifecycle`; a `kinds.<k>` entry with non-empty `states` must declare its own complete `Lifecycle` (no partial field-by-field inheritance that hides which transitions apply).
  - **Cross-kind role consistency and `charter.*` watch projection:** if two kinds in one charter share a state name `S`, `S` must carry the same role classification in both (`S == lc.Ready`, `S == lc.Blocked`, `S == lc.Closed`, and `lc.IsFinished(S)` all agree), and all lifecycles in one charter share one `closed` state name (`d.Closed`). Distinct state names (such as `confirmed` on `finding` and `reported` on `bug`) stay disjoint, while shared states (`in-queue`, `blocked`, `closed`) keep one unambiguous meaning for SQL open-item filters (`readOpenItems` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go)), unioned `d.AllStates()` / `d.AllFinished()` slices, and shipped `scope = "core"` watch rules (`item.state != charter.closed and item.state not in charter.finished` in [`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`](../../tools/tillr-watch/rules/drain-repeated-item-conflicts.toml) and [`tools/tillr-watch/rules/gate-verdict-overdue.toml`](../../tools/tillr-watch/rules/gate-verdict-overdue.toml), projected via [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go)). When all kinds also share `ready` or `blocked`, `charter.ready` and `charter.blocked` expose that shared name (and `""` if two kinds choose distinct `ready` or `blocked` names). In [`tools/tillr/watch/lint_charter.go`](../../tools/tillr/watch/lint_charter.go), `lintCharterHooks` verifies that on `completes == "hook"` every effective lifecycle has at least one `finished` state and a transition from `lc.Ready` into `lc.Finished` (or, once `D-CK4` lands, into a waiting handoff state that reaches `lc.Finished`).
  - **Lookup and reader-copy helpers:** `d.LifecycleFor(kind string) (Lifecycle, bool)` returns the top-level `Lifecycle` when `len(d.Kinds) == 0` (requiring `kind == ""`), resolves `kind == ""` via `d.DefaultKind` when set, and otherwise looks up `d.Kinds[kind]`. `ForReader` in [`tools/tillr/definition/store.go`](../../tools/tillr/definition/store.go) deep-clones `Kinds` (cloning each `Lifecycle`'s `States`, `Finished`, and `Transitions` slices) alongside `DefaultCriteria` and `DocumentPaths` so cached reader copies remain immutable.
- **`items.kind` and immutability (`D-CK2`).** Register `kind TEXT NOT NULL DEFAULT ''` on `items` via `store.RegisterColumn("item", "items", "kind", "TEXT NOT NULL DEFAULT ''")` alongside `ItemDDL` in [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), and bump `store.SchemaVersion` from `6` to `7` in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go) (matching prior `items` column additions so read-only opens on pre-`7` stores report a clean schema-version mismatch while write-opens migrate in place via `addMissingColumns`):
  - `item.record.payload` in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go) accepts optional `"kind": "<name>"`.
  - When `len(d.Kinds) == 0`: `"kind"` must be omitted or `""` (refused as `kind-not-declared` otherwise).
  - When `len(d.Kinds) > 0`: if `"kind"` is omitted or `""`, `apply` resolves `d.DefaultKind` if non-empty and otherwise refuses with `kind-required`; an unknown kind refuses with `kind-unknown`.
  - Once an item exists, `apply` refuses changing a non-empty `items.kind` (`kind-immutable`), because changing kind mid-life could strand an item in a state or transition history invalid for the new kind; only assigning `d.DefaultKind` (or an explicit kind whose `Lifecycle` contains the item's current state) when upgrading a previously untyped row (`items.kind == ""`) is allowed.
  - `tillr item show`, `tillr item list` (adding optional `--kind <name>` filter in [`tools/tillr-item/item/list.go`](../../tools/tillr-item/item/list.go)), `tillr drain why`, `tillr view waiting`, the Item page, and `tillr-watch`'s `items` projection (`item.kind` in [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go), [`rule_schema.go`](../../tools/tillr/watch/rule_schema.go), and [`lint_rules.go`](../../tools/tillr/watch/lint_rules.go)) expose `kind`.
  - Every item lifecycle check in `tillr-item` (`apply.go`, `state.go`, `lifecycle.go`, `lifecycle_policy.go`, `blocked_retry.go`, `finished_receipt.go`, `companion_sync.go`, `machine.go`), `tillr-drain` (`definition.go`, `plan.go`, `why.go`, `terminal_item.go`, `hook_completion.go`, `retries.go`, `settle_judge.go`, `worktree_collect.go`, `held_lane_liveness.go`, `ended_item_lane.go`), `tillr-view` (`serveread.go`, `split.go`, `waiting.go`), and `tillr/watch` (`eval.go`, `source.go` `newSourceItemTerminal`, `silences.go`, `lifecycle.go`) resolves `lc, ok := d.LifecycleFor(item.Kind)` instead of reading flat single-kind fields.
  - `definition.Set` in [`tools/tillr/definition/store.go`](../../tools/tillr/definition/store.go) (surfaced by `tillr store definition --set` in [`tools/tillr-store/definition.go`](../../tools/tillr-store/definition.go) as exit `2` on `*definition.OccupiedStatesError`) checks `pragma_table_info('items')` for the `kind` column (treating pre-`items.kind` stores as `kind = ''`), resolves `lc, ok := next.Parsed.LifecycleFor(kind)` for every `(item_id, kind, state)` row, and refuses the replacement before any write if any existing item's `kind` is unresolvable or its `state` is absent from `lc.States`.

---

## 4. The owner's moves: reason and actor on the move versus a decision record

When a person triages an unfinished item — approving a bug draft (`awaiting-owner -> approved`), holding a bug (`awaiting-owner -> blocked`), sending a draft back for another pass (`awaiting-owner -> in-queue`), or dismissing a bug — an audit needs **who** made the move and **why**.

### 4.1 Evaluating the options

Today `decisions` in [`tools/tillr-item/item/decision.go`](../../tools/tillr-item/item/decision.go) stores standing policy rulings (`scope` in `global | subsystem | items`, `decided_by` in `owner | whale`, `status` in `active | superseded | revoked`), while `item.update` lifecycle events (`lifecycle_action`, `lifecycle_reason`, `lifecycle_by` in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go)) store per-item state-move provenance surfaced on the Item page by `readStateMoves` in [`tools/tillr-view/item_history.go`](../../tools/tillr-view/item_history.go).

| Dimension | Option A: `reason` and `by` directly on `tillr item state` | Option B: `decision.record` names the move; `state` requires `--decision <id>` | Option C: Option A on every move + optional `--decision <id>` link |
| :--- | :--- | :--- | :--- |
| **Concept fit** | Keeps one-time per-item triage moves on `item.update` (where `close`, `reopen`, finished entry/exit, and `blocked -> ready` already live) and keeps `decisions` pure as standing policy. | Mixes hundreds of routine per-bug triage moves into the standing `decisions` ledger, polluting policy queries (`active | superseded | revoked`) with one-shot state changes. | Separates routine move receipts (`--reason`, `--by`) from standing policy while letting a move cite a standing `decision_id` when one applies. |
| **Operator ergonomics and atomicity** | One atomic command and one transaction: `tillr item state --item X --state approved --by owner --reason "..."`. | Two commands (or a wrapper record) for every owner move; `decided_by` in `decision.go` is closed to `owner \| whale`, blocking named operators or external systems (`user:alice`, `operator`). | Same single command as Option A; `--decision` is optional. |
| **Audit read path** | `readStateMoves` in [`tools/tillr-view/item_history.go`](../../tools/tillr-view/item_history.go) already reads `lifecycle_by` and `lifecycle_reason` from `item.update` payloads — it shows the actor and reason automatically once `SetStateWithReceipt` writes them. | Requires joining `events` against `decisions` and inventing supersession semantics when an item later moves back. | Same as Option A, plus optional link to `decisions.decision_id`. |

### 4.2 Recommendation and designer specification (`D-CK3`)

**Recommendation ([`OQ-CK2`](#OQ-CK2)):** Choose **Option A** now (store `reason` and `by` directly on the state move, accepted on every state change and required when the charter marks the transition `"decision": true`). Standing policy rulings remain in `tillr item decision`; if a consumer later wants a foreign-key link from a move to a standing policy ruling (Option C), optional `--decision <id>` can be added additively without changing charter syntax or existing move events.

Under Option A, the designer specifies the transition and CLI rules as follows ([`D-CK3`](#D-CK3), designer's decision that the owner may overturn):

1. **Charter transition flag (`"decision": true`).** `Transition` in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) gains `Decision bool` (`json:"decision,omitempty"`):
   ```json
   {"from": "awaiting-owner", "to": "approved", "decision": true}
   ```
   - Omitting `"decision"` defaults to `false`, preserving every existing charter file.
   - `lc.TransitionFor(from, to) (Transition, bool)` returns the matching declared transition, and `Allows(from, to)` delegates to `_, ok := lc.TransitionFor(from, to)` rather than `slices.Contains(..., Transition{From: from, To: to})` struct equality so `Decision: true` transitions remain allowed moves, with duplicate `(from, to)` pairs in one `transitions` array rejected at charter validation.
   - Validation rule: a transition to `lc.Closed` stays governed by `tillr item close` (`checkClosedTransition` in [`tools/tillr-item/item/lifecycle_policy.go`](../../tools/tillr-item/item/lifecycle_policy.go) refuses `tillr item state --state <closed>` with `closed-use-close`); setting `"decision": true` on a transition into `lc.Closed` is refused at charter validation (`decision-on-closed-transition`) so charter authors do not write a dead flag that `tillr item close` never consults (`CloseAs` in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) already requires both non-blank `--reason` and non-blank `--by`).
2. **Accept `--reason` and `--by` on every state change (`from != to`).** Remove the `flag-not-stored` refusal in `checkStateReceipt` ([`tools/tillr-item/item/finished_receipt.go`](../../tools/tillr-item/item/finished_receipt.go)) for `--reason` and `--by` on unfinished moves (including `to == lc.Blocked`, which previously accepted `--reason` while refusing `--by`):
   - Whenever `currentState != to` and either `receipt.Reason != ""`, `receipt.By != ""`, `tr.Decision`, `entering`, `leaving`, `releasing`, or `receipt.Waiter != ""`, `SetStateWithReceipt` records the move via `recordLifecycle` (`lifecycle_action`, `lifecycle_reason`, `lifecycle_by`) in the same `item.update` event, rather than plain `updateItemRow`.
   - On an idempotent no-op (`currentState == to` with no waiting-metadata update), no `item.update` event is written; passing `--reason` or `--by` on a same-state no-op where nothing is stored continues to refuse as `flag-not-stored` so provenance is never silently dropped.
   - `--resolves-via` remains restricted to entering a `finished` state (`flag-not-stored` on unfinished moves).
3. **Require `--reason` and `--by` when `"decision": true`.** When `lc.TransitionFor(currentState, to)` has `Decision: true`:
   - Blank `--reason` is refused (`item.UsageError`, exit `2`, rule `transition-reason-missing`) naming `currentState -> to`.
   - Blank `--by` is refused (`item.UsageError`, exit `2`, rule `transition-actor-missing`) naming `currentState -> to` — matching `CloseAs` and `Reopen` in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go), which also require explicit `--by <who>` and never substitute `"unknown"`.
   - Actor format: any non-blank trimmed string with no control characters (matching `lifecycle_by` today: `"owner"`, `"whale"`, `"operator"`, `"definition:<name>"`, or a consumer actor string such as `"owner:matt"`).
4. **Surface in `item show` and `item history`.** `readStateMoves` in [`tools/tillr-view/item_history.go`](../../tools/tillr-view/item_history.go) already reads `lifecycle_by` and `lifecycle_reason` from every `item.update` event, so the Item page timeline displays the actor and reason on unfinished moves with no schema change to `events`. `Show` in [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) additionally projects `last_decision` (`{from, to, by, reason, at}`) from the latest `"decision": true` move on the item (or omits it if none) so CLI consumers can read the latest ruling without scanning the event log.

---

## 5. Handing an item to the owner from `complete-item` without finishing it

When an agent finishes drafting a bug report, preparing a triage recommendation, or investigating an ambiguous finding, the agent's run is done, **the item itself is not finished**, and the next move belongs to the owner reviewing a concrete proposal.

### 5.1 Why deliberate decline and `finished` states both fail this case

- **Deliberate decline (`"complete": false`) means refusal, not handoff.** In [`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go), `CompleteItem` returns `Completed: false` when the hook prints `{"complete": false, "reason": "..."}` on exit `0` or `1`, and `settleHook` calls `l.refuse(ctx, d, RefusalNoOp, ...)`, keeping the item in `ready` so the drain retries it and then faults it on repeated no-op refusals.
- **Naming a `finished` state lies about queue and dependency state.** Marking an unapproved draft `"finished"` satisfies `blocked_by` dependents prematurely, requires all criteria (including any `owner-only` criterion) to carry verdicts already, and blocks subsequent ordinary `tillr item state` transitions (`finished-item-locked` unless reopened or explicitly allowed out of `finished`).

### 5.2 Which unfinished states `complete-item` may target

Every waiting item must obey Principle 5 of [the charter direction](./tillr-core-and-git-landing.md#1-the-direction-in-the-owners-words): *"No item waits without a named next step and an actor who takes it."* Two shapes satisfy that rule when `complete-item` exits `0` naming an unfinished state:

- **Option A — Allow either the lifecycle's `blocked` state or any charter-declared unfinished waiting state (`!= ready`, `!= closed`), requiring `waiter` and `reason` (plus optional `proposal`).** Simple charters with no extra states park the item in `"blocked"` with `"waiter": "owner"`; multi-stage charters (such as `bug` in Product QA) can declare a dedicated state such as `"awaiting-owner"` so `in-queue -> awaiting-owner` is the hook's handoff and `awaiting-owner -> approved` / `awaiting-owner -> dismissed` (`"decision": true`) are exclusively the owner's decision moves, kept distinct from generic dependency blocks.
- **Option B — Allow only the lifecycle's `blocked` state (`"state": "<blocked>"`) on non-finished hook answers.** Every charter reuses its existing `blocked` role state with `"waiter": "owner"`, `"reason"`, and `"proposal"`, and no other unfinished state is accepted from `complete-item`.

**Recommendation ([`OQ-CK3`](#OQ-CK3)):** Choose **Option A**. It is a strict superset of Option B: a charter that declares no extra state uses `"state": "blocked", "waiter": "owner"` with zero charter edits, while a charter with `finding` and `bug` kinds can separate `"awaiting-owner"` (outgoing `"decision": true` moves) from `"blocked"` (dependency or environment holds).

### 5.3 Hook output, store state, planner hold, and crash recovery (`D-CK4`, `D-CK5`)

Under Option A, the designer specifies the `complete-item` contract and settlement path as follows ([`D-CK4`](#D-CK4) and [`D-CK5`](#D-CK5), designer's decisions that the owner may overturn):

1. **`complete-item` stdout JSON contract (`D-CK4`).** Alongside the existing deliberate-decline answer (`{"complete": false, "reason": "<nonblank>"}` on exit `0` or `1`, which still returns `Completed: false` -> `RefusalNoOp`), a positive exit-`0` answer prints one JSON object (strict unknown-field rejection preserved):
   ```json
   {
     "state": "awaiting-owner",
     "waiter": "owner",
     "reason": "Draft report ready; confirm reproduction severity before filing upstream",
     "proposal": "doc:proposals/bug-42.md"
   }
   ```
   `CompleteItem` validates two mutually exclusive positive exit-`0` modes against the item's kind lifecycle `lc` (faulting as `complete-item-fault` if `"complete": false` is mixed with `state`, `waiter`, `proposal`, or `resolves_via`):
   - **Mode 1 — Finished settlement (`lc.IsFinished(answer.State)` and `answer.State != lc.Closed`):**
     - `reason` must be non-blank; `resolves_via` is optional; `waiter` and `proposal` must be empty (refused as `complete-item-fault` if set).
     - `CompleteItem` runs `tillr-item state --store <store> --item <id> --state <state> --require-verdicts --reason <reason> --by definition:<name> [--resolves-via <ref>] --settled-run <run_id>`.
   - **Mode 2 — Waiter/owner handoff (`!lc.IsFinished(answer.State)`):**
     - `answer.State` must be in `lc.States` (or equal `lc.Blocked` only if [`OQ-CK3`](#OQ-CK3) rules Option B), must **not** equal `lc.Ready` (preventing an immediate re-dispatch loop; `"state": "<ready>"` still faults as `complete-item-fault`), must **not** equal `lc.Closed` (`closed` belongs to `tillr item close`), and `lc.Allows(currentState, answer.State)` must hold. If `lc.TransitionFor(currentState, answer.State)` has `Decision: true`, `CompleteItem` faults as `complete-item-fault`: decision moves belong to an explicit human or whale actor, never an automated completion hook.
     - `answer.Waiter` is **required** and validated by `checkWaitingOn` (`"owner"` for an owner handoff; `"design"`, `"plan"`, or `"item:<id>"` are also valid waiters).
     - `answer.Reason` is **required** (non-blank summary of what the agent produced and what decision the owner owes).
     - `answer.Proposal` is **optional** and validated by the same typed pointer checker as `--resolves-via` (`doc:<repo-relative-path>`, `item:<existing-item-id>`, or `commit:<reachable-sha>`); `answer.ResolvesVia` must be empty on an unfinished handoff (`complete-item-fault` if set).
     - **Criterion verdicts on handoff:** `CompleteItem` **omits `--require-verdicts`**. Before printing the handoff JSON, the hook records `item.verdict` entries for whichever `verification-only` criteria the agent run just satisfied; unjudged `owner-only` criteria (or final disposition criteria) remain open until the item later enters a `finished` state, where `--require-verdicts` still enforces the invariant that no item finishes with unjudged criteria.
     - `CompleteItem` runs `tillr-item state --store <store> --item <id> --state <state> --waiter <waiter> --reason <reason> [--proposal <ref>] --by definition:<name> --settled-run <run_id>`.

2. **Store representation of `WaitingOn` and `--proposal` (`D-CK5`).**
   - `WaitingOn` in [`tools/tillr-item/item/waiting.go`](../../tools/tillr-item/item/waiting.go) gains `Proposal string` (`json:"proposal,omitempty"`).
   - `tillr item state` accepts `--waiter <waiter>` and optional `--proposal <kind:ref>` whenever the target state `to` is `lc.Blocked` or (under [`OQ-CK3`](#OQ-CK3) Option A) any other unfinished state (`to != lc.Ready && to != lc.Closed && !lc.IsFinished(to)`). Moving into a non-`ready`, non-`closed`, unfinished state other than `lc.Blocked` without `--waiter` remains allowed when manually parking an item in a passive state (such as `not-started`), whereas supplying `--waiter` requires a non-blank `--reason` (`blocked-reason-missing`) and stores `WaitingOn{Waiter, Reason, Proposal, Source}` in `items.waiting_on` (`Source: "hook"` when `--by` has prefix `definition:`, else `"manual"`). Passing `--proposal` without `--waiter` refuses as `flag-not-stored`.
   - When an item subsequently moves to `lc.Ready`, to `lc.Closed`, to any `lc.Finished` state, or to another unfinished state without `--waiter`, `SetStateWithReceipt` clears `items.waiting_on` (`''`), while preserving the handoff receipt permanently in `events` (`lifecycle_action: "handoff"`, `lifecycle_by`, `lifecycle_reason`, `lifecycle_proposal`, `lifecycle_run_id`).

3. **Planner, `why`, `waiting`, Observatory, and crash-recovery behavior (`D-CK5`).**
   - **Next pass (`plan.go` and `why.go`):** An item in `lc.Blocked` or another unfinished state with `WaitingOn != nil` is held (never dispatched, zero refusals recorded). In [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), when `WaitingOn != nil && WaitingOn.Waiter == "owner"` (whether `d.Reason == ReasonBlocked` or `d.Reason == ReasonNotReady`), the row classifies as `class: "needs you"`, `mover: "owner"`, `why: WaitingOn.Reason` (with `Proposal` surfaced on `WhyRow`, `waitingRow` in [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), `tillr item show`, and the Item page).
   - **Hook capability preflight (`hooks.go`):** `checkHooks` in [`tools/tillr-drain/drain/hooks.go`](../../tools/tillr-drain/drain/hooks.go) checks `--waiter`, `--proposal`, and `--settled-run` alongside `--require-verdicts`, `--reason`, `--by`, and `--resolves-via` in `tillr-item state -h` at loop startup; `complete-item`'s `describe` flags (`--item`, `--run`, `--store`, `--root`, `--artifact-dir` in [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md)) do **not** change.
   - **Crash-recovery idempotence (`settleHook` in `hook_completion.go`):** Today `settleHook` calls `checkItemTerminal` before running `complete-item` so a crash between `CompleteItem` and `markExamined` does not re-run the hook. Because an owner handoff leaves the item **unfinished** (and the owner might even move the item back to `in-queue` before the loop restarts), `checkItemTerminal` alone would miss the already-committed handoff. Recording `--settled-run <run_id>` as `lifecycle_run_id` in the `item.update` event lets `settleHook` check `hasSettledRun(r, d.ItemID, d.RunRequest.RunID)` before invoking `complete-item`: if an `item.update` event on `d.ItemID` already carries `lifecycle_run_id == d.RunRequest.RunID`, `settleHook` skips re-running the hook and returns `laneOutcome{}` so the loop writes `drain.examined` and releases the lane cleanly.

---

## 6. What a charter file written today must change

**`D-CK6` (designer's decision; the owner may overturn this):** Keep `"version": 1` in `Definition` and make `kinds`, `default_kind`, and `transitions[].decision` optional additive fields, matching how optional `default_criteria`, `document_paths`, and `observability` were added to [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) under `version: 1`. Bumping `version` to `2` would force every existing single-kind charter file ([`tools/tillr/definition/landing.json`](../../tools/tillr/definition/landing.json), [`tools/tillr/examples/recorded-verdict/definition.json`](../../tools/tillr/examples/recorded-verdict/definition.json), and the worked example in [`docs/guide/charters.md`](../guide/charters.md)) to edit its version number and would change the SHA-256 digest stored in `meta['store.definition']` for byte-identical semantics.

### 6.1 Summary by capability

| Capability | What an existing `version: 1` charter JSON changes | What the consumer's CLI / hook calls change |
| :--- | :--- | :--- |
| **Keep current single-kind behavior** | **Nothing.** Existing `version: 1` files validate unchanged with the same SHA-256 digest. | **Nothing.** |
| **Record `--reason` and `--by` optionally on unfinished moves** | **Nothing.** `tillr item state` accepts and stores `--reason` and `--by` on any `from != to` move automatically. | Pass `--by <actor> --reason "<why>"` on `tillr item state`. |
| **Require `--reason` and `--by` on specific moves (`R3-2`)** | Add `"decision": true` to each owner-decision object in `transitions` (or `kinds.<kind>.transitions`). | `tillr item state` without both `--by` and `--reason` on those moves exits `2` (`transition-actor-missing` / `transition-reason-missing`). |
| **Hand an item + proposal to the owner via `"blocked"`** | **Nothing** if `{"from": "<ready>", "to": "<blocked>"}` and outgoing `"blocked"` transitions are already declared. | In `complete-item`, exit `0` printing `{"state": "blocked", "waiter": "owner", "reason": "...", "proposal": "doc:..."}` without judging `owner-only` criteria first. |
| **Hand an item + proposal to the owner via a dedicated state (under [`OQ-CK3`](#OQ-CK3) Option A)** | Add the unfinished state (for example `"awaiting-owner"`) to `states` (not `finished`), add `{"from": "<ready>", "to": "awaiting-owner"}`, and add outgoing `"decision": true` transitions from `"awaiting-owner"`. | In `complete-item`, exit `0` printing `{"state": "awaiting-owner", "waiter": "owner", "reason": "...", "proposal": "doc:..."}`. `describe` flags (`--item`, `--run`, `--store`, `--root`, `--artifact-dir`) are unchanged. |
| **Separate two item kinds in one store (`R3-1`, under [`OQ-CK1`](#OQ-CK1) Option A)** | Move top-level `states`, `ready`, `blocked`, `closed`, `finished`, and `transitions` into `"kinds": {"finding": {...}, "bug": {...}}` (and optionally set `"default_kind"` when upgrading an existing store with untyped rows via `tillr store definition --set`). | Include `"kind": "finding"` or `"kind": "bug"` in `item.record.payload` passed to `tillr item apply`. |

### 6.2 Concrete before-and-after charter diff

A `version: 1` hook charter written today (modeled on [`tools/tillr/examples/recorded-verdict/definition.json`](../../tools/tillr/examples/recorded-verdict/definition.json)) that previously squeezed findings and bugs into one flat state list changes as follows:

```diff
 {
-  "definition": "recorded-verdict",
+  "definition": "product-qa",
   "version": 1,
-  "states": ["in-queue", "blocked", "confirmed", "rejected", "closed"],
-  "ready": "in-queue",
-  "blocked": "blocked",
-  "closed": "closed",
-  "finished": ["confirmed", "rejected", "closed"],
-  "transitions": [
-    {"from": "in-queue", "to": "blocked"},
-    {"from": "in-queue", "to": "confirmed"},
-    {"from": "in-queue", "to": "rejected"},
-    {"from": "in-queue", "to": "closed"},
-    {"from": "blocked", "to": "in-queue"},
-    {"from": "blocked", "to": "closed"},
-    {"from": "closed", "to": "in-queue"}
-  ],
+  "kinds": {
+    "finding": {
+      "states": ["in-queue", "blocked", "confirmed", "rejected", "inconclusive", "closed"],
+      "ready": "in-queue",
+      "blocked": "blocked",
+      "closed": "closed",
+      "finished": ["confirmed", "rejected", "inconclusive", "closed"],
+      "transitions": [
+        {"from": "in-queue", "to": "blocked"},
+        {"from": "in-queue", "to": "confirmed"},
+        {"from": "in-queue", "to": "rejected"},
+        {"from": "in-queue", "to": "inconclusive"},
+        {"from": "in-queue", "to": "closed"},
+        {"from": "blocked", "to": "in-queue", "decision": true},
+        {"from": "blocked", "to": "confirmed", "decision": true},
+        {"from": "blocked", "to": "rejected", "decision": true},
+        {"from": "blocked", "to": "closed"},
+        {"from": "closed", "to": "in-queue", "decision": true}
+      ]
+    },
+    "bug": {
+      "states": ["in-queue", "blocked", "awaiting-owner", "approved", "reported", "dismissed", "closed"],
+      "ready": "in-queue",
+      "blocked": "blocked",
+      "closed": "closed",
+      "finished": ["reported", "dismissed", "closed"],
+      "transitions": [
+        {"from": "in-queue", "to": "blocked"},
+        {"from": "in-queue", "to": "awaiting-owner"},
+        {"from": "in-queue", "to": "closed"},
+        {"from": "awaiting-owner", "to": "approved", "decision": true},
+        {"from": "awaiting-owner", "to": "in-queue", "decision": true},
+        {"from": "awaiting-owner", "to": "dismissed", "decision": true},
+        {"from": "awaiting-owner", "to": "closed"},
+        {"from": "approved", "to": "reported", "decision": true},
+        {"from": "approved", "to": "in-queue", "decision": true},
+        {"from": "blocked", "to": "in-queue", "decision": true},
+        {"from": "blocked", "to": "closed"},
+        {"from": "closed", "to": "in-queue", "decision": true}
+      ]
+    }
+  },
   "prerequisites": [],
   "completes": "hook",
   "retention": "keep",
   "brief_template": "brief.md",
   "hooks": {
     "argv": ["python3", "hook.py"],
     "names": ["complete-item"]
   }
 }
```

Upgrading an already-populated store in place runs `tillr store definition --store .tillr/state.db --set charter.json`: if existing rows in `items` were created before `kind` existed (`items.kind = ''`), setting `"default_kind": "finding"` during the migration (and backfilling each bug's kind before removing `"default_kind"`) lets `definition.Set` verify every existing item's `(kind, state)` without rewriting the store from scratch.

---

## 7. Build slices

*Designer's sequencing decision; the owner may overturn this.*

Companion plan [`tillr-charter-kinds-moves-and-owner-handoff-plan.md`](./tillr-charter-kinds-moves-and-owner-handoff-plan.md) decomposes the implementation into five focused build tasks (`ck1` through `ck5`). Under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) ([per-step question holds](./tillr-per-step-question-holds.md)), each task waits **only** on the open question whose ruling governs its mechanism — Tasks `ck1`–`ck3` wait only on [`OQ-CK1`](#OQ-CK1), Task `ck4` waits only on [`OQ-CK2`](#OQ-CK2), and Task `ck5` waits only on [`OQ-CK3`](#OQ-CK3) — while sequential `After:` edges prevent concurrent edits to `tools/tillr-item/item/` and `tools/tillr/buildstamp/support-revision` when questions are ruled together:

| Task | Scope | Decisions | After | Waits on |
| :--- | :--- | :--- | :--- | :--- |
| **`ck1`** | `Lifecycle`, `kinds`, `default_kind`, `LifecycleFor(kind)`, cross-kind role consistency, `ForReader` deep cloning, and `tillr/watch` charter projection and lint (`tools/tillr/definition/`, `tools/tillr/watch/`) | [`D-CK1`](#D-CK1), [`D-CK6`](#D-CK6) | `none` | [`OQ-CK1`](#OQ-CK1) |
| **`ck2`** | `items.kind` column (`SchemaVersion = 7`), `apply`/`state`/`close`/`reopen`/`show`/`list --kind` per-kind enforcement, `definition.Set` `(item_id, kind, state)` guard, and `tillr/watch` `item.kind` + terminal checks (`tools/tillr/store/`, `tools/tillr/definition/`, `tools/tillr-store/`, `tools/tillr-item/`, `tools/tillr/watch/`) | [`D-CK2`](#D-CK2) | `ck1` | [`OQ-CK1`](#OQ-CK1) |
| **`ck3`** | Per-kind `LifecycleFor(kind)` planning, blocker satisfaction, lane collection, and finished-state projection across `tools/tillr-drain/` (`TestArchitecture`-clean) and `tools/tillr-view/` | [`D-CK2`](#D-CK2) | `ck2` | [`OQ-CK1`](#OQ-CK1) |
| **`ck4`** | Charter `transitions[].decision`, `--reason` and `--by` on unfinished moves (`transition-reason-missing`, `transition-actor-missing`), `last_decision` on `tillr item show`, and unfinished-move provenance in `tools/tillr-view/` | [`D-CK3`](#D-CK3), [`D-CK6`](#D-CK6) | `ck3` | [`OQ-CK2`](#OQ-CK2) |
| **`ck5`** | `WaitingOn.Proposal` (`--proposal`), `--settled-run` (`lifecycle_run_id`), `complete-item` unfinished waiter/owner handoffs without `--require-verdicts`, `"needs you"` hold classification across `why`/`waiting`/`item show`/Item page, [`docs/guide/charters.md`](../guide/charters.md) update, and `stage: BUILT` graduation | [`D-CK4`](#D-CK4), [`D-CK5`](#D-CK5) | `ck3`, `ck4` | [`OQ-CK3`](#OQ-CK3) |

---

## Open Questions

1. 💬 **OQ-CK1: Should two item kinds that link to each other live as per-kind lifecycles in one charter and store, or in two stores joined by cross-store pointers?**

   A consuming pipeline tracks findings and bugs that reference one another (`blocked_by` edges, `--resolves-via item:<id>`, `--waiter item:<id>`) while moving through distinct state graphs ([§3](#3-two-item-kinds-one-charter-versus-links-across-two-stores)). Today one charter declares one flat state list (`states`, `ready`, `blocked`, `closed`, `finished`, `transitions`), so sharing one SQLite store lets a finding enter a bug-only state, while splitting into two SQLite stores severs `item_edges` foreign keys and splits `tillr drain` and `tillr view waiting` in two.

   - **A — Per-kind lifecycles in one charter (`kinds` in `Definition` and `kind` on `items` in one store).** Each kind declares its own state graph inside one `version: 1` charter while sharing single-store SQLite foreign-key integrity on `item_edges`, existing `item:<id>` pointers, single-pass `tillr drain` scheduling against one lane pool, one `tillr view waiting` surface, and the single-store `items.kind` model already chosen in [`D-IP1`](./tillr-idea-pipeline.md#6-decisions-and-open-questions).
   - **B — Separate stores (one charter per store) with cross-store `store:<alias>:<id>` pointers and edges.** Each item kind lives in its own SQLite database with an independent `completes` mode and hook program, at the cost of a store-registry file, `store:<alias>:<id>` pointer syntax across CLI flags, no SQLite foreign keys across stores, and split drain loops and observatory views.

   <!-- vantage: question id=OQ-CK1 leaning="A — per-kind lifecycles in one charter and one store, preserving foreign-key edges, item:<id> pointers, single-pass planning, and alignment with D-IP1." -->

   _Leaning:_ A — per-kind lifecycles in one charter and one store, preserving foreign-key edges, `item:<id>` pointers, single-pass planning, and alignment with [`D-IP1`](./tillr-idea-pipeline.md#6-decisions-and-open-questions).

   **Answer:**

   > _(empty — fill in when decided)_

2. 💬 **OQ-CK2: Should a person's decision on a move between unfinished states be recorded as `reason` and `by` on the state move, or as a `decision.record` that names the move?**

   Today `checkStateReceipt` in [`tools/tillr-item/item/finished_receipt.go`](../../tools/tillr-item/item/finished_receipt.go) refuses `--reason` and `--by` on moves between unfinished states as `flag-not-stored`, while `tillr item decision` stores standing policy rulings (`global | subsystem | items`, `active | superseded | revoked`) in the `decisions` table ([§4](#4-the-owners-moves-reason-and-actor-on-the-move-versus-a-decision-record)).

   - **A — Record `reason` and `by` directly on the state move (`tillr item state --reason --by`), accepted on every state change and required when the charter transition sets `"decision": true`.** Keeps one-command atomic moves on `item.update` (where `readStateMoves` on the Item page already reads `lifecycle_by` and `lifecycle_reason`) and reserves `tillr item decision` strictly for standing policy rulings.
   - **B — Extend `decision.record` to name the state move it authorizes, and require `--decision <id>` on `tillr item state` when `"decision": true`.** Writes every per-item triage move into the `decisions` table alongside standing rulings, requiring two writes (or a wrapper command), widening `decided_by` beyond `owner | whale`, and defining supersession rules when an item moves back.
   - **C — Record `reason` and `by` directly on every state move as in Option A, plus an optional `--decision <id>` flag on `tillr item state` when a standing policy ruling also governs the move.** Keeps routine moves lightweight in one `item.update` event while allowing foreign-key linkage to `decisions.decision_id`.

   <!-- vantage: question id=OQ-CK2 leaning="A — record reason and by directly on the state move and require them when transitions[].decision is true, keeping tillr item decision strictly for standing policy rulings." -->

   _Leaning:_ A — record `reason` and `by` directly on the state move and require them when `transitions[].decision` is `true`, keeping `tillr item decision` strictly for standing policy rulings (Option C's `--decision` flag remains an additive extension if later needed).

   **Answer:**

   > _(empty — fill in when decided)_

3. 💬 **OQ-CK3: When `complete-item` hands an item and proposal to the owner without finishing it, may it target any charter-declared unfinished waiting state, or only the charter's `blocked` role state?**

   When an agent run finishes drafting a proposal whose next step belongs to the owner, declining completion (`"complete": false`) triggers `RefusalNoOp` retries while naming a `finished` state prematurely satisfies `blocked_by` dependents and demands `owner-only` criterion verdicts ([§5](#5-handing-an-item-to-the-owner-from-complete-item-without-finishing-it)). Under both options below, an exit-`0` handoff requires `"waiter"` (such as `"owner"`) and a non-blank `"reason"` (plus optional `"proposal"` pointer), omits `--require-verdicts` until the item later finishes, and records `--settled-run <run_id>` so crash recovery never re-runs the hook.

   - **A — Either the charter's `blocked` state or any charter-declared unfinished state (`!= ready`, `!= closed`) allowed by a non-decision transition from the item's current state.** Simple charters use `"blocked"` with zero state additions, while multi-stage charters can declare `"awaiting-owner"` so proposal review has its own outgoing `"decision": true` moves distinct from generic dependency or environment blocks.
   - **B — Only the charter's `blocked` role state.** Every non-finished `complete-item` handoff parks the item in `"blocked"` with `"waiter": "owner"`, `"reason"`, and optional `"proposal"`, and any other unfinished state on `complete-item` exit `0` faults.

   <!-- vantage: question id=OQ-CK3 leaning="A — allow either blocked or any charter-declared unfinished non-ready, non-closed state when waiter and reason are supplied, so simple charters need no new state and multi-stage charters can separate awaiting-owner from generic blocks." -->

   _Leaning:_ A — allow either `blocked` or any charter-declared unfinished non-`ready`, non-`closed` state when `waiter` and `reason` are supplied, so simple charters need no new state and multi-stage charters can separate `awaiting-owner` from generic blocks.

   **Answer:**

   > _(empty — fill in when decided)_

---

## Decision Ledger

Every row in this ledger is a **designer's decision** written in response to the 2026-11-25 consumer request without new words from the owner, and **the owner may overturn** any of them ([`D-PR2`](../tillr/decision-provenance-review.md#decision-ledger)). Inherited owner rulings remain owned by their home ledgers and are cited in [§2](#2-governing-rulings-and-invariants).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CK1"></a>[`D-CK1`](#D-CK1) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-CK1`](#OQ-CK1) Option A, introduce `Lifecycle` (`States`, `Ready`, `Blocked`, `Closed`, `Finished`, `Transitions`) in `tools/tillr/definition/definition.go`, add optional `kinds` (`^[a-z][a-z0-9-]*$`) and `default_kind` with `LifecycleFor(kind)` lookup and `ForReader` deep-cloning, extend `checkJSONKeys` to validate boolean and map fields, enforce cross-kind role consistency (`Ready`, `Blocked`, `Closed`, `IsFinished`) on shared state names plus a shared `closed` state for `charter.closed` watch rules, and project unioned states/finished sets in `tools/tillr/watch/`. **Rejected:** separate SQLite stores with `store:<alias>:<id>` cross-store pointers; partial field-by-field inheritance inside `kinds.<k>`. | 2026-11-26 (refreshed 2026-11-30), designer | [§3.2](#32-recommendation-and-designer-specification-d-ck1-d-ck2), [`OQ-CK1`](#OQ-CK1) | No (`ck1`) |
| <a id="D-CK2"></a>[`D-CK2`](#D-CK2) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-CK1`](#OQ-CK1) Option A, register `items.kind TEXT NOT NULL DEFAULT ''` (`store.SchemaVersion = 7`), validate `item.record.payload.kind` against `Definition.Kinds` and `DefaultKind` on `apply` (`kind-not-declared`, `kind-required`, `kind-unknown`), forbid mutating a non-empty `items.kind` (`kind-immutable`), check `(item_id, kind, state)` in `definition.Set` (`*OccupiedStatesError`), and thread `LifecycleFor(kind)` through `tillr-item`, `tillr-drain`, `tillr-view`, and `tillr/watch` (`item.kind`). | 2026-11-26 (refreshed 2026-11-30), designer | [§3.2](#32-recommendation-and-designer-specification-d-ck1-d-ck2), [`OQ-CK1`](#OQ-CK1) | No (`ck2`, `ck3`) |
| <a id="D-CK3"></a>[`D-CK3`](#D-CK3) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-CK2`](#OQ-CK2) Option A (or C), add `Decision bool` (`"decision": true`) on charter `Transition` (matching moves via `TransitionFor(from, to)` rather than struct equality and refusing `"decision": true` into `closed` as `decision-on-closed-transition`), accept and record `--reason` and `--by` on every state change (`from != to`), require both non-blank when `Decision` is `true` (`transition-reason-missing`, `transition-actor-missing`), and project `last_decision` on `tillr item show`. **Rejected:** storing routine per-item triage moves as rows in `decisions`. | 2026-11-26 (refreshed 2026-11-30), designer | [§4.2](#42-recommendation-and-designer-specification-d-ck3), [`OQ-CK2`](#OQ-CK2) | No (`ck4`) |
| <a id="D-CK4"></a>[`D-CK4`](#D-CK4) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-CK3`](#OQ-CK3), keep `"complete": false` declines returning `RefusalNoOp` while extending positive exit-`0` `complete-item` answers so an allowed unfinished target state (`!= Ready`, `!= Closed`, non-decision transition; `lc.Blocked` or any declared unfinished state under Option A, `lc.Blocked` only under Option B) with required `waiter` and `reason` and optional typed `proposal` parks the item without `--require-verdicts`. **Rejected:** repurposing hook exit `1` or `"complete": false` as an owner handoff; marking unapproved drafts `finished`. | 2026-11-26 (refreshed 2026-11-30), designer | [§5.3](#53-hook-output-store-state-planner-hold-and-crash-recovery-d-ck4-d-ck5), [`OQ-CK3`](#OQ-CK3) | No (`ck5`) |
| <a id="D-CK5"></a>[`D-CK5`](#D-CK5) | **Designer's decision; the owner may overturn this.** Contingent on [`OQ-CK3`](#OQ-CK3), add `Proposal` to `WaitingOn` (`--proposal <doc\|item\|commit:ref>`), record `--settled-run <run_id>` (`lifecycle_run_id`) in `item.update` so `settleHook` is crash-idempotent on non-terminal hook handoffs, clear `items.waiting_on` when leaving the waiting state, and classify `waiter == "owner"` waiting states as `"needs you"` across `why`, `waiting`, `item show`, and the Item page. | 2026-11-26 (refreshed 2026-11-30), designer | [§5.3](#53-hook-output-store-state-planner-hold-and-crash-recovery-d-ck4-d-ck5), [`OQ-CK3`](#OQ-CK3) | No (`ck5`) |
| <a id="D-CK6"></a>[`D-CK6`](#D-CK6) | **Designer's decision; the owner may overturn this.** Keep charter `"version": 1` with optional additive `kinds`, `default_kind`, and `transitions[].decision` fields so existing `version: 1` charters (`landing.json`, `examples/recorded-verdict/definition.json`) keep byte-identical validity and SHA-256 digests, and stage the implementation in [`tillr-charter-kinds-moves-and-owner-handoff-plan.md`](./tillr-charter-kinds-moves-and-owner-handoff-plan.md) as five per-question-held tasks (`ck1`–`ck5`) under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8). **Rejected:** bumping charter schema `version` to `2`. | 2026-11-26 (refreshed 2026-11-30), designer | [§6](#6-what-a-charter-file-written-today-must-change), [§7](#7-build-slices) | Planned in [`tillr-charter-kinds-moves-and-owner-handoff-plan.md`](./tillr-charter-kinds-moves-and-owner-handoff-plan.md) |
