---
title: "What the operator settled without the owner is settled inside tillr: seven kinds of hand action, and who takes each"
status: accepted
stage: BUILT
updated: 2026-12-23
tags: [tillr, drain, operator, holds, faults, design]
summary: "The owner ruled that a problem the operating agent could solve without him is settled inside tillr. This completion audit maps the seven hand-action kinds to current drain, design, repair-item, outside-condition, and whale handlers. All original build slices are delivered; later owner rulings supersede direct owner holds and make machinery failures executable rather than operator check-ins."
next: "Keep this design as the historical build contract and record later routing changes in the owning current designs and operating rulings."
depends-on:
  - landing-principles.md
  - tillr-item-split.md
  - unattended-drain.md
  - ../reference/tillr-judge-and-lifecycle.md
vantage:
  status-chip: true
---

# What the operator settled without the owner is settled inside tillr

**Status:** Built on `main` and reconciled on 2026-12-23. The thirteen original slices, the judged `no_change` close, `OBSTACLE: access`, and the later `D-OD14`/`D-OD15` recovery rules are represented in the tree. `D-OD16`, `D-OD18`, and `D-OD19` remain separately filed extensions; `D-OD17` is superseded as a mechanism by the routed [pre-dispatch already-resolved design](./pre-dispatch-already-resolved-check.md#6-decision-ledger). These extensions do not reopen the original thirteen-slice build. Three later settlements change the historical wording without reopening the design: [Operating rulings §1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) removes the operator as a routine mover, [§3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) retires direct owner conflict/obstacle holds, and [`D-ETO2`](./ephemeral-tooling-obstacle-routing.md#D-ETO2) returns ad-hoc tooling reports to their worker. The owner's quoted words and the three later `OQ-OD*` rulings are owner authority; the other ledger rows are the designer's decisions and remain overturnable.

> **In short.** Every decision the operator previously took by hand has an executable path inside tillr: the drain for recorded facts, the design seat for item meaning, a defect or repair item for repository machinery, a named outside-condition hold for external state, and the whale only as the exception handler. The routine operator mover is gone, and the owner keeps only genuine product, policy, risk, spending, access, or irreversible decisions.

**Why it matters.** Work waits for the operator's next check-in each time one of these decisions is needed, and a hand decision can be wrong in a way nothing checks: an item set to landed as a duplicate of work that does not deliver it ([§5.3](#53-an-item-whose-fix-already-landed)).

**The shape.** Six original rules, then one section for each of the seven kinds of action, each naming who takes the decision, what that taker is given, and what still needs a genuine owner question.

**Cost.** More design-seat runs: one for each obstacle on a filed request and one for each fault whose cause is not recorded. One read-only verifier run for each item finished without a landing of its own.

**Start at** [§4](#4-the-rules), then the table in [§5](#5-the-seven-kinds).

**Needs your ruling:** None; [OQ-OD1](#OQ-OD1), [OQ-OD2](#OQ-OD2), and [OQ-OD3](#OQ-OD3) were ruled by the owner on 2026-12-02 (Option A), and designer's decisions `D-OD1` through `D-OD19` in the [Decision Ledger](#decision-ledger) remain overturnable by the owner.

**Review note:** the original designer's decisions `D-OD1` to `D-OD15` are built or explicitly superseded in the [Decision Ledger](#decision-ledger). `D-OD16`, `D-OD18`, and `D-OD19` remain separately filed extensions; `D-OD17`'s current normative mechanism is `D-PDR1` through `D-PDR5`. Later owner rulings prevail where a ledger row used `operator` or direct `owner` holds.

**Reads with:** [landing principles](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr) (where the ruling is recorded as a principle), [the split design](./tillr-item-split.md) (which owns the second kind whole), [the unattended-drain design](./unattended-drain.md#67-rule-7-a-hold-names-the-operator-only-for-a-decision-the-rulebook-reserves) (whose seventh rule this design fills in), and [the judge and lifecycle design](../reference/tillr-judge-and-lifecycle.md) (how a worker's ending and a design run's ending move an item).

**Words.** [The vocabulary](./tillr-vocabulary.md#5-the-words) defines item, criterion, candidate, lane, seat and verdict. [The unattended-drain design](./unattended-drain.md#2-terms) defines drain, hold, mover, fixer and operator. These are used here:

- **Hand action** *(coined here)*: a change to the store or the working tree that the operator makes with a command, as opposed to one a tillr program makes while it runs.
- **Obstacle**: one of the seven named reasons a worker may end without a commit: `definition`, `trunk`, `tooling`, `seat`, `owner`, `access` and `delivery` ([the drain's reference](../../tools/tillr-drain/README.md#a-worker-ends-with-its-commit-or-a-named-obstacle)).
- **Fault**: a recorded failure of tillr's own machinery that holds one item ([the drain's reference](../../tools/tillr-drain/README.md#faults-that-hold-one-item)).
- **Clearing fact** *(coined here)*: the recorded fact that ends a fault, which is either a named check being green at a commit that contains a named commit, or a named item having landed.
- **Closing check**: the read-only verification of an item's own criteria against the trunk, defined in [the split design](./tillr-item-split.md#75-when-the-parent-is-finished).

---

## 1. The ruling

The owner ruled on 2026-11-21, verbatim:

> "I guess a working principle should be that if you ever feel that you as [the operator] could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you."

What I take as ruled, because the words state it:

1. The test is whether the problem needs the owner. A problem the operator could solve without him does not belong to the operator either.
2. Its taker is inside tillr, and may be an agent, a process or a ticket.
3. The taker is "similarly responsible": it carries the decision as the operator would have, with the same care and the same answerability.

What the words leave open: which taker gets which problem, what it is given, and where the line to the owner runs. Those are settled below as the designer's decisions, and he may overturn any of them.

## 2. The day, measured

The basis of this design is one calendar day of the store's events, read with `tillr-store events -store <store> -output <file>` and filtered to that day. The table names the event that records each hand action and how many that day held.

| Action | Where the store records it | Count |
| :--- | :--- | ---: |
| An item closed by the operator | `item.update` with `lifecycle_action: close` and `lifecycle_by: operator` | 29 |
| An item set to landed by the operator without a landing of its own | `item.update` with `lifecycle_action: finish-existing-landing` and `lifecycle_by: operator` | 5 |
| A hold addressed to the operator | `drain.obstacle-hold` with `mover: operator` | 29, on 21 items |
| A design retry requested by the operator | `drain.retry.design` with `requested_by: operator` | 2 |
| A fault recorded, and a fault cleared | `drain.item-fault`, `drain.item-fault-cleared` | 30 recorded, 28 cleared |
| An item placed in the order | `item.update` with `placed_by: operator`, `placed_via: cli` | 338 events on 207 items |
| An item added | `item.add` | 192, of which 176 are requests |

The events leave three things unrecorded:

- **A fault clearing names no actor.** `drain.item-fault-cleared` has no field for who cleared it.
- **An added item names no filer.** `item.add` has no field for who filed it.
- **A placement does not say why.** Filing a request writes a placement, and the events do not mark which placements moved a blocking defect to the front.

Slice 1 of [§12](#12-the-build-in-slices-that-each-land-alone) closes those three gaps.

The 34 closes and finishes each carry a reason the operator wrote. Read by reason, they fall into four groups: 8 items too big or refused on changing findings and filed again as smaller items, 5 whose fix had landed from another item, 11 whose words were wrong and were filed again corrected, and 10 in a stuck state or with a returning fault that no command could move. The eleven closes for wrong words belong to the request-amendment design ([§9.2](#92-the-request-rewrite-design)).

## 3. What exists today

| Mechanism | Current built behavior | Remaining boundary |
| :--- | :--- | :--- |
| Obstacles on any item shape | `definition` and `seat` route to the design seat; `trunk` waits on recorded proof; a non-ephemeral repository-tool `tooling` defect files a deduplicated repair item and its waiters attach to it. External access or infrastructure uses an executable drain/outside-condition/whale path, not `obstacle-owner`. | Genuine product decisions are authored as contextualized `OQ-*` questions and held on Vantage `question-open`. |
| Per-item fence | Retired. The deny-list protects shared state; legacy fence holds are only read for release. | none |
| Hold reasons | `HandlerKind` and `HandlerID` name live drain, worker, designer, whale, or external-condition handlers. Routine rows no longer name an operator mover. | `tillr-watch` remedies and the whale remain notification/exception paths, not routine lifecycle handles. |
| Trunk obstacle | The drain replays and releases the hold on recorded green proof, or returns an unsupported claim to the worker. | none |
| Landed blocker | `blocked_by` promotion and release derive transitively from the stored graph without rewriting owner order. | A closed blocker that must be replaced is a design/repair action, not an operator reorder. |
| Item faults | Every reason has a clearing-fact kind. Check-and-commit and item facts clear mechanically; routine no-fact machinery faults file repair work or self-heal; exceptional cases name the whale. | A decision about the item's meaning still goes to design. |
| Split | The split design keeps the parent and files its parts from the design seat's statement. | no hand close/refile cycle |
| Already satisfied elsewhere | A read-only closing check decides an unsplit claim; proved fixers resolve from their named checks; `no_change` is independently judged. | The bare hand command remains available but is recorded as hand action, never evidence. |

[Rule 7 of the unattended-drain design](./unattended-drain.md#67-rule-7-a-hold-names-the-operator-only-for-a-decision-the-rulebook-reserves) rules that a hold names the operator only for a decision the rulebook reserves, and its designer's decision `D-UD7` makes the table of hold reasons enforce that. It does not say which decisions are reserved, and it covers holds only. This design supplies the reserved list (it is empty: [§7](#7-what-the-operator-still-does)) and covers the hand actions that were not answers to a hold.

## 4. The rules

- **T1. Takers are chosen by what decides the matter.** The original three are the normal paths; current executable handlers add an outside-condition and whale path for states no lane can fix.
  - *A recorded fact decides it:* **the drain** acts, and records the fact it acted on.
  - *The item's words or its shape must be judged:* **the design seat** decides, in a run with the evidence in its brief.
  - *Tillr's repository machinery is wrong:* **a defect/repair item** is filed, and the work that met it waits on it.
  - *The blocker is external or an exceptional machinery state:* a named outside-condition or whale handler owns it, with a remedy and evidence.
- **T2. The owner is asked only for what is his** ([§6](#6-what-is-the-owners)). The design seat authors a contextualized `OQ-*` question; the item waits on Vantage `question-open`. Nothing becomes a direct owner/approval hold because another taker failed or took long.
- **T3. The evidence travels with the decision.** Each taker is given the record the operator had to go and read: the obstacle's fields, the fault's detail, the verdicts, the run's log, the commits named. [§5](#5-the-seven-kinds) lists it per kind.
- **T4. Nothing here counts or times.** No rule in this design reads a number of attempts, refusals, clearings or minutes. Every trigger is a single recorded fact or a comparison of two records.
- **T5. A taker never changes the bar.** No seat or process weakens, narrows or drops what the owner's words ask for. An item leaves the queue without landing only by a closing check that passes - for work already on the trunk ([§5.3](#53-an-item-whose-fix-already-landed)) or, on eligible `no_change` workflows, when independent verification (`verify` on `single-worker@v1` / `planned-build@v1`, or `judge` on `work-then-judge@v1` under [`D-JL43`](../reference/tillr-judge-and-lifecycle.md#D-JL43)) passes a worker's `no_change` finding that reproductions show the repository needs no change ([`D-JL34`](../reference/tillr-judge-and-lifecycle.md#421-an-investigation-that-finds-nothing-to-change-ends-inside-tillr-d-jl34), [`D-JL43`](../reference/tillr-judge-and-lifecycle.md#D-JL43), designer's decisions the owner may overturn) - or by the owner's own words.
- **T6. A hand action is evidence of a missing rule.** The operator can still act with ordinary commands. Each hand action is recorded with its kind, and a hand action of a kind whose slice has landed means a taker failed, which is a defect to file and not a routine.

## 5. The seven kinds

| # | The operator's action | Taker | The owner's part |
| ---: | :--- | :--- | :--- |
| 1 | Answering a hold with a technical decision | The design seat for `definition` and `seat`; a defect item for `tooling` | A question the design seat hands on by naming him |
| 2 | Closing an item refused on unrelated findings and filing it again in slices | The split design: the verifier calls, the design seat divides, the drain files | Dropping a required part |
| 3 | Closing an item whose fix had already landed | The drain raises it and a read-only verifier decides; the drain alone for a fixer | Nothing |
| 4 | Clearing a fault, and closing an item whose fault returned | The drain when the fault's clearing fact holds; the design seat when no cause is recorded or the fault returns | Nothing |
| 5 | Clearing a stuck state by hand | A defect item for a persistent tillr-code defect in a tillr-source repository; an operator/whale alert with the remedy command for host/Git/store/external-tool states or in a consumer repository; suppressed or repaired when the loop clears or owns it ([§5.5](#55-a-stuck-state-cleared-by-hand)) | The owner chose startup repair for drain-owned dead holders in [OQ-OD1](#OQ-OD1) |
| 6 | Moving a blocking defect to the front | The drain, from the recorded wait | Every other change of order |
| 7 | Filing ready work when no item waited for a lane | Each source files its own work; when all are empty, the drain stays idle and reports blocking open questions | The owner chose this idle/report behavior in [OQ-OD2](#OQ-OD2) |

### 5.1 A hold answered with a technical decision

**`fence`: nobody.** The owner retired the path list. [Rule 7](./unattended-drain.md#67-rule-7-a-hold-names-the-operator-only-for-a-decision-the-rulebook-reserves) records that this hold has no successor, and this design adds nothing to it.

**`definition` and `seat` on a filed request: the design seat**, by the route a document-backed item takes. A filed request has no design block to amend, so the answer takes one of four forms:

| The design seat's answer | When | What happens next |
| :--- | :--- | :--- |
| **An answer on the item** | The obstacle is a question of fact or of reading, and the request can be built as written once it is answered | The answer is recorded on the item and quoted in the brief of every later run of that item. Where the answer states a rule that outlives the item, the design seat also commits it to the design document that owns the subject, and that commit is gated like any design commit |
| **A split statement** | Part of the request can land alone | [The split design](./tillr-item-split.md#71-the-split-statement) takes over |
| **A rewrite** | The request's words are wrong about the tree | The request-amendment design takes over ([§9.2](#92-the-request-rewrite-design)) |
| **An owner-only question** | The decision is one of [§6](#6-what-is-the-owners) | The design seat authors a contextualized `OQ-*`; Vantage holds on `question-open` |

The seat is given the owner's words, the obstacle's fields, the run's report and candidate if it made one, the item's earlier answers, and the design documents the words reach. Settled-decision conflicts are snapshotted and routed by [the current conflict policy](../reference/tillr-settled-decision-conflicts.md): designer-only contradictions go to design; genuine owner decisions are authored as contextualized `OQ-*` questions and wait in Vantage. They never become an `operator` or direct `owner` hold under [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds).

**`tooling`: a defect item.** A worker that names a broken tool has found a defect in tillr or its harness. The drain files one item from the obstacle's `COMMAND`, `EVIDENCE` and `PATHS` fields, and the held item waits on it through a `blocked_by` edge. The drain releases the wait when the defect item lands.

- **One defect, one item.** Filing is keyed by the tool paths and the command, so a second worker that meets the same defect adds its item to the waiters and files nothing.
- **The worker's claim is not a verdict.** The defect item's own worker tests it. A worker that finds the tool sound ends with a `definition` obstacle, the design seat answers, and the answer goes onto the items that waited.
- **The defect item is dispatched first** ([§5.6](#56-a-blocking-defect-moved-to-the-front)).

### 5.2 An item refused on unrelated findings

[The split design](./tillr-item-split.md) owns this kind whole, and this design changes none of it. Its verifier's call ([slice 8](./tillr-item-split.md#14-the-build-in-slices-that-each-land-alone)) takes the item out of the repair loop, its design seat writes the division, the drain files the parts, and carving (slice 9) keeps the candidate.

Two hand habits differ from that design, and the design wins:

- **The item is not closed.** Closing the item and filing new ones loses the parent. The split design keeps it open as the parent until its closing check passes, and rejects closing it ([its alternatives](./tillr-item-split.md#12-alternatives-considered)).
- **A request is not narrowed.** Under rule T5 the cases a smaller refiling leaves out are parts of the same parent, and only the owner drops one ([slice 12 of the split design](./tillr-item-split.md#14-the-build-in-slices-that-each-land-alone)).

### 5.3 An item whose fix already landed

The failure this kind guards against: an item is set to landed as a duplicate of work that landed, and that work delivers something else. Nothing compares the item's criteria with the trunk.

**The rule: an item is finished without a landing of its own only by a closing check that passes.** Similar titles, a reason written by hand, and a worker's statement are claims. The check is the one [the split design defines for a parent](./tillr-item-split.md#75-when-the-parent-is-finished), run on an item that was never split: a read-only verifier judges the item's own criteria against the trunk.

| Who raises it | On what recorded fact | Who decides |
| :--- | :--- | :--- |
| A worker | It ends its run stating that the trunk already satisfies the request, and names the commits | The closing check |
| The design seat | It holds the item for another reason and states the same, naming the commits | The closing check |
| The drain, for a fixer | Every check the fixer was filed to repair is green at the trunk's tip | The drain alone: a fixer's whole statement is those checks, so running them is the closing check |
| The drain, before first build dispatch ([`D-OD17`](#D-OD17), superseded mechanically by [`D-PDR1`–`D-PDR5`](./pre-dispatch-already-resolved-check.md#6-decision-ledger)) | A bounded ancestor commit or verified optional `Resolves via:` / `Closes via:` lead triggers a candidate screen | The closing check |

- **The verifier is given** the item's words and criteria, the commits named, and the trunk.
- **It passes:** the item is finished as resolved elsewhere, with no commit of its own, and its record lists the commits that satisfied it.
- **It does not pass:** the unmet criteria are named, and the item goes on as ordinary work with that finding in its brief. Nothing is closed.
- **Items that waited on it** are released when it finishes, as when it lands.

**Pre-dispatch stale-work screening before first worker launch (`D-OD17`).** *Historical designer's decision (2026-12-23, from an operator request). The routed [pre-dispatch already-resolved design](./pre-dispatch-already-resolved-check.md) promotes and supersedes this mechanism with `D-PDR1` through `D-PDR5`: it adds optional pointer leads, screens the full bounded ancestor window (including commits after filing), records the verified trunk tip rather than attributing a screening lead, and binds repeat suppression to the verified head. The numbered material below preserves the evidence that motivated the extension; it is not normative where `D-PDR1` through `D-PDR5` differ.*

**Diagnosis verified on `441f7d96` (2026-12-23):** When `.tillr/state.db` is recreated or an item is newly synced/filed after its behavior already landed on trunk — as happened when companion-plan task `item-tillr-graph-is-the-path-gp0a` ([`tillr-graph-is-the-path-plan.md`](./tillr-graph-is-the-path-plan.md#task-gp0a-handle-gate-refusals-where-all-failing-checks-are-undeclared-at-the-trunk-tip)) was created after commit `e318d61d` (`feat(drain): handle mixed gate refusals with undeclared and still-declared tip checks`, committed `2026-12-03`) — three existing surfaces legitimately miss it:

- Forward-only origin reconciliation ([`D-EOC2`](./external-origin-commit-lifecycles.md#2-durable-cursor-trigger-and-degenerate-cases-d-eoc2), [`D-EOC3`](./external-origin-commit-lifecycles.md#3-deterministic-matching-and-ambiguous-overlap-d-eoc3)) bootstraps `origin_reconcile_cursor` to current `HEAD` without historical backfill and matches only explicit IDs.
- `EvaluateTrunkPreflight` (`tools/tillr-drain/internal/docintake/trunk_preflight.go`) inspects only document and companion-plan frontmatter `stage:` / `status:`.
- Normal landed commits in this repository carry no `item_id` or `Tillr-Item:` trailers.

Because `D-OD6` forbids closing an item on similar titles alone, the drain uses commit-subject comparison strictly as a cheap, deterministic **candidate trigger** for the existing read-only `verify` closing check before staging a worktree or launching a build worker.

1. **Where it runs and which items qualify:** Inside `preflightTrunkBeforeDispatch` (`tools/tillr-drain/drain/already_on_trunk.go`, called from `stageDispatches` in `tools/tillr-drain/drain/loop.go`), immediately after the existing terminal-state check (`finishedState`) and `docintake.EvaluateTrunkPreflight` doc-stage check return `Resolved == false`. It runs only when all of the following hold:
   - the dispatch is an ordinary landing-charter dispatch (`!l.nonLanding`, no `BlockConflict`/`SplitCall`/`RewriteCall`/`FilingRead`/left-undone, not an evaluator node, not `item.IsCommentItem(d.ItemID)`, and not a trunk fixer or defect repair);
   - the item has **no prior worker run** (`SELECT 1 FROM runs WHERE item_id = ? LIMIT 1` in `tools/tillr-run/schema/ddl/ddl.go` returns no row), so retried or already-active items are never re-screened;
   - the item has **at least one criterion** in `item_criteria` (required by `trunkclaim.Parse`); and
   - no prior `drain.preflight-stale-checked` event exists in `events` for `(object_type = 'item', object_id = item_id)` covering the same candidate commit SHA set.
2. **Pre-filing timestamp boundary and commit window (preserving legitimate work resolved later):** Determine `itemCreatedAtUnix` as `ts / 1000` of the earliest `events` row with `object_type = 'item' AND object_id = item_id AND kind = 'item.add'` (falling back to `items.updated_at / 1000` when a store has no `item.add` row). Query a bounded first-parent window at `baseSHA`: `git log --first-parent -n 5000 --format=%H%x1f%ct%x1f%s <baseSHA>` (`DefaultStaleCommitWindow = 5000`). On `441f7d96` (2026-12-23), `git log --first-parent -n 5000 --format='%H%x1f%ct%x1f%s' 441f7d96` covers both `e318d61d` (entry 3146) and `a78f2c33` (`feat(tillr-drain): handle gate refusals for checks removed at trunk tip`, entry 3166). Commits older than `DefaultStaleCommitWindow` first-parent ancestors are outside pre-dispatch screening (handled by plan retirement or post-run `resolveDefinitionAlreadyFixed`). Retain only commits whose committer timestamp `%ct` satisfies `commit.CommitterUnix <= itemCreatedAtUnix` (using committer timestamp `%ct` per [`D-TW-RECT1`](./tillr-watch/resolved-elsewhere-commit-timestamp.md#D-TW-RECT1)). Commits strictly newer than the item (`commit.CommitterUnix > itemCreatedAtUnix`) are excluded so items filed before a later external landing remain dispatchable and follow normal forward reconciliation or landing.
3. **Pure deterministic commit/subject comparison (`tools/tillr-drain/internal/docintake/`):** Keep all normalization and matching pure in `tools/tillr-drain/internal/docintake/` (zero new domain `.go` files in `tools/tillr-drain/drain/` and zero new fields or mutexes on `struct Loop`, honoring `TestArchitecture`).
   - **Normalization:** Strip any leading conventional-commit prefix (`<type>(<scope>)?:` or `<type>:`) from the commit subject and any leading `Task <id>:` prefix from the item title; lowercase and split on non-alphanumeric separators (whitespace, punctuation, hyphens, underscores); drop tokens shorter than 3 characters and the fixed stop-word set (`the`, `and`, `for`, `with`, `from`, `that`, `this`, `into`, `onto`, `when`, `where`, `all`, `both`, `not`, `are`, `was`, `were`, `has`, `have`, `had`, `its`, `per`, `via`, `use`, `add`, `fix`, `still`, `already`, `more`, `than`, `only`, `before`, `after`, `under`, `over`, `between`, `within`, `without`).
   - **Candidate match predicate (two forms):**
     - `explicit-id`: the commit subject contains the exact delimiter-bounded `item_id` or, for a `sync-plan` item whose `body_ref` carries `#task-<id>-...`, an explicit task-context token `task <id>`, `(<id>)`, `[<id>]`, or `Tillr-Task: <id>` (matching [`D-EOC3`](./external-origin-commit-lifecycles.md#3-deterministic-matching-and-ambiguous-overlap-d-eoc3) Tier-1 syntax).
     - `subject-overlap`: both normalized token sets hold at least 3 significant tokens, their intersection holds at least 4 shared tokens (or all 3 when the smaller set has 3 tokens), and the overlap coefficient `|itemTokens ∩ commitTokens| / min(|itemTokens|, |commitTokens|) >= 0.60`. Verified on `441f7d96` via `git log --first-parent -n 5000 --format='%H%x1f%ct%x1f%s' 441f7d96` for `gp0a`'s title (`{handle, gate, refusals, failing, checks, undeclared, trunk, tip}`): `a78f2c33` (entry 3166) matches 6 of 7 tokens (`0.86`) and `e318d61d` (entry 3146) matches 6 of 8 tokens (`handle`, `gate`, `refusals`, `undeclared`, `tip`, `checks`, ratio `0.75`).
   - Return up to 3 highest-scoring candidates (tie-breaking by newest first-parent order), recording each candidate's SHA, committer timestamp, raw subject, match basis (`explicit-id` or `subject-overlap`), shared token count, and overlap ratio. When zero candidates match, skip verification with zero LLM calls and return `proceed = true`.
4. **Mandatory `D-OD6` read-only closing check and settlement:** A candidate match **never** retires an item on its own. Reuse the read-only `verify` closing-check machinery (`trunkclaim.Claim`, `trunkclaim.Brief`, `trunkclaim.Parse`, `trunkclaim.Findings` in `tools/tillr-drain/internal/trunkclaim/trunkclaim.go`, `splitclosing`, and `tools/tillr-drain/drain/definition_already_fixed.go`) against `baseSHA` (or trunk tip) and the candidate commit SHAs. Populate `claim.Words` from `item.RequestWords` when present; for non-request items (`sync-plan`, `sync-design`, etc.) with empty `RequestWords`, populate `claim.Words` from `items.title`, `items.task` / `items.prose`, and `items.body_ref` (including the referenced task section from `baseSHA` when readable) alongside all `item_criteria`.
   - **Pass (`outcome.Pass == true`):** Settle via `item.SetStateWithReceipt` to `StateResolvedElsewhere` with `ResolvesVia: "commit:" + topCommitSHA` (full 40-character SHA), `By: "run:" + verifyRunID`, and `Reason` naming the matched commit short SHA, subject, comparison basis (`explicit-id` or `subject-overlap` with shared tokens and ratio), and verifier run ID (falling back to `StateLanded` if `item.RejectionOf` reports `already-landed`). End unfinished runs via `endItemUnfinishedRunsInTx` and return `proceed = false` so no worktree is staged and no build worker launches.
   - **Unmet (`outcome.Pass == false`):** Append one `drain.preflight-stale-checked` event (registered in `tools/tillr/eventcontract/contract.json`) on `(object_type = 'item', object_id = item_id)` carrying `head_sha`, `candidate_shas`, `outcome: "unmet"`, and `verify_run_id`, leave the item `in-queue`, and return `proceed = true` so the build worker dispatches normally without repeating the check for those candidates.
   - **Unavailable or unusable check** (missing `verify` backend in policy, pending restart, failed verifier exit, or unparseable verdict): settle nothing and fail open (`proceed = true`), matching `closingCheckAlreadyOnTrunk`.
5. **Synchronous `tools/tillr-item` intake stays deterministic:** `FileRequest` (`tools/tillr-item/item/request.go`) and `planCompanionPlans` / `parseCompanionPlan` (`tools/tillr-item/item/companion_sync.go`, `companion_plan.go`) remain fast synchronous store writers with no backend policy or `verify` seat; they do not reject items on commit-subject similarity alone. Already-terminal items are never modified.

**What the build adds** (a separately filed request, not a slice of [§12](#12-the-build-in-slices-that-each-land-alone)):

- Pure commit/subject candidate comparison and unit tests in `tools/tillr-drain/internal/docintake/` covering `explicit-id`, `subject-overlap` (including a fixture mirroring `gp0a` vs `e318d61d`), stop-words, unrelated subjects, and the `commit.CommitterUnix <= itemCreatedAtUnix` boundary.
- Pre-dispatch closing-check wiring in `tools/tillr-drain/drain/already_on_trunk.go` and `tools/tillr-drain/drain/definition_already_fixed.go`, plus `drain.preflight-stale-checked` registration in `tools/tillr/eventcontract/contract.json`.
- Regression tests with an injected/stubbed `verify` closing check covering four cases: a pre-filing ancestor match with a passing closing check retires to `resolved-elsewhere` (`commit:<sha>`) with zero build worker dispatches; a subject match with an unmet closing check records `drain.preflight-stale-checked` and leaves the item dispatchable without repeating the check; an ordinary unresolved item triggers zero closing checks and remains dispatchable; and an item created before a matching commit (`committer_ts > item_created_at`) is excluded and remains dispatchable.
- Verification via `TestArchitecture`, `just format`, and `just pack-sync`.

**Rejected alternatives for `D-OD17`:**

- **Retire items automatically on commit-subject similarity alone without a closing check.** Violates `D-OD6` (*"Similar titles, a reason written by hand, and a worker's statement are claims"*) and standing ruling [§0.1](../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing) (closing work unbuilt is a correctness decision).
- **Run a `verify` closing check unconditionally on every item before dispatch.** Violates standing ruling [§0.2](../reference/operating-rulings.md#02-speed-and-ceremony-parity-with-isolated-subagents) by adding an LLM run to every ordinary unresolved item.
- **Reject items synchronously in `tools/tillr-item` intake on subject similarity.** `tillr-item` has no `verify` seat, so synchronous rejection would either drop genuine work without proof or pull LLM orchestration into the store writer.
- **Backfill `origin_reconcile_cursor` across full git history or include commits newer than `item.add`.** Contradicts [`D-EOC2`](./external-origin-commit-lifecycles.md#2-durable-cursor-trigger-and-degenerate-cases-d-eoc2) and blurs stale-at-filing work with legitimate work filed earlier and resolved later by an external landing.

**An investigation that finds nothing to change (`no_change` on eligible workflows).** This is a designer's decision ([`D-JL34`](../reference/tillr-judge-and-lifecycle.md#421-an-investigation-that-finds-nothing-to-change-ends-inside-tillr-d-jl34), extended to `work-then-judge@v1` by [`D-JL43`](../reference/tillr-judge-and-lifecycle.md#D-JL43)) that the owner may overturn; `single-worker@v1` `work` and `planned-build@v1` `plan` are built on HEAD, and `work-then-judge@v1` `work` is filed under `D-JL43`. When the worker's reproductions show that the repository needs no change (including when the target already holds on trunk), the eligible stage ends with `no_change` (`cause`, `evidence`, `why_no_change`). The read-only verifier (`verify` / `judgeCandidate` on `single-worker@v1` and `planned-build@v1`, or `work-then-judge@v1`'s `review`-seat `judge` stage under `D-JL43`) checks that finding independently against the item's words and criteria at `base_sha`. A pass stores `finding` on the item, closes it with `closed_by` naming the verifier/judge run, and silently closes any open `no_change` call (`closed-no-change`), with no `owner` obstacle, no parked call left open, and no hand action. A rejection (`not-done` / `judgeRejected`) keeps the item `in-queue` and returns the verifier's findings to the worker.

### 5.4 A fault cleared, and an item whose fault returned

No fault reason declares what ends it, so each clearing by hand is a judgment that the cause is gone.

**Every fault reason declares its clearing fact**, in the table of hold reasons, as one of three:

| The reason declares | Who ends the fault | Example |
| :--- | :--- | :--- |
| **A check and a commit**: the named check is green at a commit that contains the named commit | The drain, the next time it reads the proof record, recording the fact as a trunk obstacle's release does today | A fault raised because the trunk was red |
| **An item**: the named item has landed | The drain, by the `blocked_by` edge | A fault whose detail names a defect that has been filed |
| **Nothing**: the cause is not known when the fault is raised | The design seat diagnoses it | A decision collision |

**A fault with no recorded cause goes to the handler that can actually settle its kind.** The original rule sent every `none` fact to design. The later owner ruling that machinery failures must never become owner decisions, followed by the executable-handler contract, split that route honestly: routine drain faults self-heal or file a deduplicated defect item; exceptional/reversible machinery faults carry the whale handler; and a cause in the item's words, criteria, or shape goes to the design seat. The handler receives the fault's reason and detail, the run's log, the item's earlier faults, and the trunk commits since the run's base. A design diagnosis answers with one of:

- **The cause is a defect in tillr.** It names the defect; the drain files the defect item as in [§5.1](#51-a-hold-answered-with-a-technical-decision), and the fault takes that item as its clearing fact.
- **The cause is in the item**: its words, its size or its candidate. The answer is one of the four forms in [§5.1](#51-a-hold-answered-with-a-technical-decision).
- **The fault judged nothing and the step can simply run again.** The seat says why, and the drain runs the step. This is the answer for a landing that stopped because the trunk moved while it was being prepared.

**A fault that returns follows the same kind boundary.** When the same reason and detail are recorded after its clearing fact held, the diagnosis was wrong. Item-definition causes return to the design seat; machinery causes carry the new occurrence, the prior clear, and its evidence to a repair item or the whale handler. One return is the trigger, because it is new evidence about the diagnosis and not a count of tries. `D-OD14` and `D-OD15` narrow the automatic release cases so one run cannot loop through clearing and re-recording the same fault.

**Nobody closes an item and files it again to get away from a fault.** Under [principle 9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work) the fault is the thing to fix: the item waits on the repair item or remains owned by the executable handler, and the repair is promoted by the recorded wait.

`verify-triage` holds on a repeated finding ([the drain's reference](../../tools/tillr-drain/README.md#a-refused-run-goes-back-to-its-worker)), and [rule 7](./unattended-drain.md#67-rule-7-a-hold-names-the-operator-only-for-a-decision-the-rulebook-reserves) sends that hold to the item's designer step. This design keeps both.

**A missing lane worktree is released once per run, not on every pass (`D-OD14`).** *Designer's decision (2026-12-20, from an operator request; Rule 1 reconciled 2026-12-22 by the designer with `5408ffad`; not an owner ruling, and the owner may overturn it). It narrows `D-OD7` for this one release rule and supersedes the placeholder question [`OQ-OD4`](#OQ-OD4).*

Live-store tracing on `d1870a1e` (recorded in the operator request) found a loop. Settling a run whose lane worktree is gone failed with `"has no .git"` (raised by `requireLaneWorktreeGit` in `tools/tillr-drain/drain/steps.go`), and `holdExaminationFailure` in `tools/tillr-drain/drain/item_fault.go` held the item with a `settle-failed` fault carrying the run's ID. On the next pass, `releaseMissingWorktreePreserveFaults` in `tools/tillr-drain/drain/preserve_hold.go` cleared that fault because the lane worktree no longer exists, released the run's examination, and the planner examined the same run into the same failure. That function counts nothing, so the loop never ends.

1. **The selector does not change (reconciled 2026-12-22 with `5408ffad`).** The faults the function picks today (its `matchingFaults` closure) are the faults the bound applies to: every `preserve-failed` and `preserve-incomplete` fault (`lanepool.IsPreserveHoldReason`, with or without a recorded candidate), every `settle-failed` fault whose detail matches `missingWorktreeBoundaryDetail` (with or without a recorded candidate, following `5408ffad`), and every `settle-failed` fault whose detail contains `"has no .git"` (without matching `missingWorktreeBoundaryDetail`) and whose pending work has no recorded candidate, in each case only while `laneWorktreeMissing` holds for the fault's lane (or the pending work's lane when the fault names none). First sight of any of them is cleared exactly as today, so the five tests in `tools/tillr-drain/drain/missing_worktree_preserve_test.go` (`TestEndedRunWithMissingWorktreeSettlesWithoutPreserveFailedAndOffersItemAgain`, `TestPreStageSingleWorkerTimedOutRunSettlesWithoutSettleFailed`, `TestDeskRoadmapMissingWorktreeSettlesWithoutSettleFailedLoop`, `TestMissingWorktreeBoundaryBeforeSettleFaultClears`, and `TestMissingWorktreeBoundaryBeforeSettleFaultClearsWithRecordedCandidate`) keep passing unchanged.
2. **The clear is marked.** The function clears through `clearItemFaultWith` (`tools/tillr-drain/drain/runhistory_bridge.go`, which calls `runhistory.ClearItemFaultWithTx`) instead of `clearItemFault`, still with `by` `"drain"`, and adds three payload fields to the `itemFaultClearedKind` event: `auto_clear` set to `"missing-worktree-preserve"`, `effective_run_id`, and `effective_lane_id`. The effective run ID is the fault's `run_id`, or, when the fault has none and pending work for the item exists with a non-nil `Decision.RunRequest`, the pending work's `Decision.RunRequest.RunID` (otherwise empty); the effective lane ID is the fault's `lane_id`, or, when the fault has none and pending work for the item exists, the pending work's `Decision.LaneID` (otherwise empty). The marker is needed because every other drain clear also writes `by` `"drain"`, and the effective fields are needed because `faults.Hold` (`tools/tillr-drain/faults/read.go`) omits an empty `run_id` or `lane_id` from the payload.
3. **A second clear for the same run is refused.** Before clearing a selected fault, the function looks for an earlier `itemFaultClearedKind` event on the same item whose `auto_clear` is `"missing-worktree-preserve"`. When the effective run ID is not empty and such an event has the same `effective_run_id`, the fault stays active. When the effective run ID is empty, the fault stays active if such an event has an empty `effective_run_id` and the same `effective_lane_id`, unless a later `itemFaultClearedKind` event on the item has a non-empty `by` other than `"drain"` (such as `"operator"` from `ClearItemFaultHold` or an explicit `--by` actor on `tillr drain clear-fault` via `ClearItemFaultHoldBy`) or carries a non-empty `effective_run_id` or `run_id`. Clears without the marker (a `tillr drain clear-fault`, a fault cleared by `tillr drain retry`, a landed blocker, or any other drain clear) never count. A new run of the item has a new run ID and gets its own single clear.
4. **A returning fault stays on its declared mover.** The fault left active is the existing record, so the planner holds the item instead of examining it again, and the fault waits on the clearing fact and mover it already records in `tools/tillr-drain/holdrules/holdrules.go`. No hold reason is added:
   - `settle-failed` (`HandlerDrain`, `drain:recoverOrFileDefect`): the fault keeps the clearing fact `appendItemFaultTx` (`tools/tillr-drain/drain/item_fault.go`) recorded for it, and this decision adds no other. That fact is a filed deduplicated defect item (`fileRoutineHoldDefectTx` via `item.FileRequest`) only when routine defect filing ran and succeeded, which needs all of: `isRoutineDefectEscalatable` holds for the reason, the fault's `ClearKind` is empty or `"none"`, the drain is a landing drain (not `nonLanding`), the item ID is not empty, the item is neither a defect item (`IsDefectItem`) nor a trunk fixer (`IsTrunkFixer`), the repository holds tillr-drain's source (`hasDrainSource`), and `fileRoutineHoldDefectTx` returned a non-empty item ID. Then `ClearKind` is `"item"` (`ClearItem` set to that item ID) and the item waits on that defect item. In every other case, including a failed filing, the item stays held until its recorded clearing fact holds or someone runs `tillr drain clear-fault` or `tillr drain retry`. Rule 3 refuses only the automatic release; it guarantees no particular mover beyond what the fault already records.
   - `preserve-failed` (`HandlerWhale`, `rung:whale`): waits for the whale to correct the preservation failure, or for `tillr drain clear-fault` or `tillr drain retry`.
   - `preserve-incomplete` (`HandlerDrain`, `drain:recoverStaging`): waits on the drain's existing staging recovery, or for `tillr drain clear-fault` or `tillr drain retry`.

   **This narrows `D-OD7`.** Item-definition faults still return to design. Missing-worktree machinery remains on its recorded repair, recovery, or whale handler after the bounded second sight; this is the built Slice 8 refinement required by the executable-handler rulings. Both fault events and the marked clear event remain available as evidence.

**Built separately from the thirteen slices.** `releaseMissingWorktreePreserveFaults` now marks a first automatic clear with `auto_clear: "missing-worktree-preserve"`, including the effective run and lane, and leaves a second fault for the same run active. The regression matrix includes the `"has no .git"` and `missingWorktreeBoundaryDetail` forms, with and without a recorded candidate.

**Rejected alternatives for `D-OD14`:**

- **Hold on first sight with no automatic clear.** It sends a state the drain can recover from to a person, against `R-OD1`, and breaks the four existing tests above.
- **Recreate the worktree from the stored base and settle again.** A blank worktree cannot bring back unpreserved work from a deleted checkout, and `settleMissingWorktreePreservation` already keeps preserved refs and recorded candidates without a worktree.
- **Keep the unbounded clear.** That is the loop the request reports.
- **Guard each settle path that reaches lane Git before checking `laneWorktreeMissing`.** That fixes causes one at a time and is separate work (a filed defect item, when routine defect filing runs); the request asks only that the loop end.

**A clean lane whose `item_base_sha` is off `HEAD` recovers automatically; dirty or unlanded work stays preserved and held once (`D-OD15`).** *Designer's decision (2026-12-22, from an operator request; not an owner ruling, and the owner may overturn it). It narrows `D-OD7` for this one release rule alongside `D-OD14`.*

When a worker rebases or resets its lane behind the recorded `item_base_sha` (`ItemBaseSHAFile` in `tools/tillr-drain/drain/stager_bridge.go`) and exits without a new candidate, `settleRebasedBaseReceipt` (`tools/tillr-drain/drain/trunk_repair.go`) falls through to `verifyAndSettleRebasedBase` (`tools/tillr-drain/internal/trunkgreen/rebased_base.go`), which fails with `"item_base_sha <sha> is not an ancestor of HEAD"`. `holdExaminationFailure` (`tools/tillr-drain/drain/item_fault.go`) then holds the item with `ReasonSettleFailed` even when the lane is clean and `HEAD` sits on an earlier trunk commit, and `rebasedBaseStagedAncestorDetail` (`tools/tillr-drain/drain/workflow_exit_record.go`) does not match `item_base_sha` details. Extending automatic fault release without recovering the lane state or bounding retries would loop on dirty or unlanded lanes, just as `D-OD14` prevented for missing worktrees.

1. **Strict receipt verification stays unchanged; recovery lives in `tools/tillr-drain/drain/`.** `VerifyAndSettleRebasedBase` and `SettleRebasedBaseIgnoringStaleResult` (`tools/tillr-drain/internal/trunkgreen/rebased_base.go`) keep rejecting an `item_base_sha` that is not an ancestor of `HEAD` (`D-WR5`); [`D-OD19`](#D-OD19) covers an item base that is on `HEAD`. All stale-`item_base_sha` recovery lives in `tools/tillr-drain/drain/` (editing existing files in `tools/tillr-drain/drain/`, or placing new helpers under `tools/tillr-drain/internal/`, without adding a new domain `.go` file directly in `tools/tillr-drain/drain/` so `TestArchitecture` stays green). Recovery applies only to non-fork landing lanes (`!l.nonLanding && l.laneForkTarget(lane) == ""`) and excludes parallel per-node checkouts (`nodes/`).
2. **Clean no-candidate predicate.** When `curItemBase := l.laneFile(lane, ItemBaseSHAFile)` is non-empty and `!l.isCommitAncestor(ctx, worktree, curItemBase, "HEAD")` — both when `<durableDir>/rebased-base.json` (`trunkgreen.RebasedBaseFile`) is present in `settleRebasedBaseReceipt` and when it is absent on entry to `settleNodeFormat` (`tools/tillr-drain/drain/workflow.go`) — inspect `worktree` against `trunkTip` (`mainSHA`, falling back to `l.trunkRef()`). A lane is a **clean no-candidate lane** iff all three hold:
   - `git status --porcelain --untracked-files=all` is empty;
   - `HEAD` is an ancestor of `trunkTip` (`git log HEAD --not <trunkTip>` is empty, i.e., zero unlanded commits outside trunk); and
   - no Git rebase, merge, or cherry-pick operation is in progress in `worktree`.
3. **Clean no-candidate lanes preserve any earlier candidate, then retire and re-stage on current trunk.**
   - *Strict landing-offer check (`settleRebasedBase` in `tools/tillr-drain/drain/trunk_repair.go`, `recovering == false`, called by `validateLandingOffer` in `tools/tillr-drain/drain/landing_call.go`):* do not mutate the worktree or remove `rebased-base.json`; return `laneRefusalf(lane, ReasonStaleBase, ...)`, which `staleBaseRefusal` recognizes (`bool`) so its callers in `tools/tillr-drain/drain/landing_call.go` set `intake` to `landingOfferMissingCommit` and settlement recovery runs next.
   - *Settlement recovery (`settleRebasedBaseForRecovery` in `tools/tillr-drain/drain/trunk_repair.go`, `settleNodeFormat` in `tools/tillr-drain/drain/workflow.go`, and single-worker settlement when `d.Workflow == nil`):*
     1. **Protect earlier unlanded candidates before touching the lane:** never call `pinLane` with the stale trunk `HEAD` (which would overwrite `refs/tillr/items/<itemID>`), never modify `refs/tillr/held/...` or `refs/tillr/preserved/...`, and never auto-land an earlier candidate. If the store holds an earlier unlanded candidate for the item whose commit exists in `l.lanePinRepository(lane)` and is not an ancestor of `trunkTip`, confirm that its run pin (`refs/tillr/runs/<earlierRunID>`) and item pin (`refs/tillr/items/<itemID>`) exist (restoring a missing pin for that earlier candidate before resetting, or routing through `retainUnpreserved` without resetting if verification or pinning fails).
     2. **Remove the stale receipt and synchronize the lane to `trunkTip`:** remove `<durableDir>/rebased-base.json` if present, reset the clean lane checkout to `trunkTip` via `resetLaneTo`, and update `BaseSHAFile` and `ItemBaseSHAFile` in `laneDir` (and `runDir` when present) to `trunkTip`, because `resetLaneTo` resets Git state without rewriting those metadata files.
     3. **Retire the run without faulting or mis-diffing stale `NodeBaseSHA`:** in `settleNodeFormat`, handle the clean stale-`item_base_sha` `ReasonStaleBase` recovery refusal before comparing `HEAD` against `d.NodeBaseSHA`, record `l.nodeOutcome(ctx, d, "unjudged")`, retire the lane with `abandonFromBase(ctx, lane, rec.RunID, "", trunkTip, ...)` (empty `headSHA` leaves `refs/tillr/items/<itemID>` untouched, and `base == trunkTip == HEAD` on a clean worktree prevents `preserveWorkFromBase` from writing a spurious snapshot), and call `l.markExamined(ctx, d)` so the next pass dispatches cleanly from current trunk.
4. **Dirty or unlanded-commit lanes keep work protected and hold once with an actionable recovery path.** When `curItemBase` is not an ancestor of `HEAD` and the clean no-candidate predicate is false (dirty or untracked files, unlanded commits on `HEAD` outside `trunkTip`, or an in-progress Git op):
   - Never reset, clean, or discard the worktree.
   - Preserve live work with `preserveWorkFromBase` against a trunk-anchored base (`merge-base(HEAD, trunkTip)`, falling back to `trunkTip`) so dirty files and unlanded commits are snapshotted without failing on the off-`HEAD` `curItemBase`, and pin only the run ref `refs/tillr/runs/<runID>` (`WriteRunPin` / `pin`), never clobbering a distinct earlier candidate at `refs/tillr/items/<itemID>`. If preservation or run pinning fails, retain the lane via `retainUnpreserved`.
   - Record one `ReasonStaleBase` item fault (no new hold reason in `tools/tillr-drain/holdrules/holdrules.go`) naming the stale `item_base_sha`, current `HEAD`, the blocking worktree condition (dirty/untracked files, unlanded commits, or in-progress Git op), the preserved snapshot/run refs and any retained earlier candidate ref, and the actionable recovery commands (`tillr drain clear-fault` or `tillr drain retry` after inspecting the preserved work). Because `ReasonStaleBase` is neither auto-cleared by `releaseRebasedBaseSettleFaults` nor escalated by routine defect filing, it never loops.
5. **Pre-fix `item_base_sha` `settle-failed` holds are released at most once per effective run.** The built `releaseRebasedBaseSettleFaults` path also selects `ReasonSettleFailed` faults whose detail contains `"item_base_sha "` and `" is not an ancestor of HEAD"`. Unlike the staged/effective receipt clears, every clear of an `item_base_sha` fault is marked through `clearItemFaultWith` (`by` `"drain"`, `auto_clear` `"stale-item-base-settle"`, `effective_run_id`, `effective_lane_id`), clears any inactive examination owner/lease (`examinationOwnerKind` / `examinationReleasedKind` when `!l.isRunActive(runID)`), and refuses a second marked clear for the same effective run (or empty effective run and same effective lane, with the same non-drain and run-bearing clear reset rule as `D-OD14` / `missingWorktreeEffective` / `missingWorktreeClearRecorded` in `tools/tillr-drain/drain/preserve_hold.go`). On the next pass, a clean no-candidate lane recovers under Rule 3 and a dirty/unlanded lane preserves its work and holds once under Rule 4; even if an unexpected error re-records `ReasonSettleFailed` for the same run, the per-run bound stops any repeat loop.

**Rejected alternatives for `D-OD15`:**

- **Relax `verifyAndSettleRebasedBase` in `tools/tillr-drain/internal/trunkgreen/rebased_base.go` to accept an off-`HEAD` `item_base_sha`.** Violates `D-WR5` receipt verification invariants and splits store/candidate/cleanliness policy into a low-level Git receipt helper outside `tools/tillr-drain/drain/`.
- **Add `"item_base_sha ... is not an ancestor of HEAD"` to `rebasedBaseStagedAncestorDetail` without a per-run bound.** Re-creates the exact repeating `settle-failed` auto-clear loop on dirty or unrecoverable lanes that `D-OD14` eliminated.
- **Call `abandonFromBase` with non-empty stale `headSHA` or `base = curItemBase`.** `pinLane` would overwrite `refs/tillr/items/<itemID>` on an earlier unlanded candidate with a stale trunk commit, and `PreserveWorkFromBase` would snapshot a clean stale trunk `HEAD != curItemBase` as candidate work.
- **Auto-land an earlier preserved candidate during stale-base recovery.** Explicitly unauthorized and bypasses candidate gating.
- **Add a new hold reason in `tools/tillr-drain/holdrules/holdrules.go`.** Reusing `ReasonStaleBase` keeps the hold-reason table minimal and matches existing stale-base fault routing.

**An `item_base_sha` on trunk history settles against its receipt by ancestry, and never loops on the staged base (`D-OD19`).** *Designer's decision (2026-12-23, from an operator request; not an owner ruling, and the owner may overturn it). It covers the case `D-OD15` leaves open: an item base that **is** on `HEAD`. Not built; the operator's filed request builds it.*

A *receipt* here is `rebased-base.json`, the file a lane rebase writes to record the base it started from (`staged_base_sha`) and the base it moved to (`effective_base_sha`). `verifyAndSettleRebasedBase` (`tools/tillr-drain/internal/trunkgreen/rebased_base.go`) requires a differing `item_base_sha` to be an ancestor of both, and otherwise fails with `"item_base_sha <sha> is not on the staged/effective base lineage"`. `holdExaminationFailure` turns that into a `settle-failed` hold. An item base can be a sound trunk commit and still fail, because the loop moves it after a receipt exists: `preRebaseRepairedTrunk`, `rebaseCandidateOntoTip`, and `recordBetweenNodeBaseFiles` (`tools/tillr-drain/drain/trunk_repair.go`) rewrite `ItemBaseSHAFile` and leave the receipt in place.

**What makes a move safe.** The candidate is the diff from the item base to `HEAD`. Moving the item base forward to an effective base that contains it drops only commits already on trunk, because the same function has verified that the effective base is on trunk. Moving it backward would count other items' landed commits as this item's work. Whether the item base is behind the *staged* base says nothing about either.

1. **Choose by ancestry.** When `item_base_sha` is an ancestor of `HEAD`, differs from `effective_base_sha`, and the receipt's effective base is on trunk and on `HEAD`:

   | Item base against effective base | Action |
   | :--- | :--- |
   | **Behind:** the item base is an ancestor of the effective base | Settle to the effective base as today, whether or not the item base is an ancestor of the staged base. |
   | **Ahead:** the effective base is an ancestor of the item base, and the item base is on trunk | The receipt is obsolete. Remove it, leave `BaseSHAFile` and `ItemBaseSHAFile` unchanged, append no `drain.base-advanced` event, log the removal, and continue ordinary settlement. |
   | **Diverged:** neither contains the other, and the item base is on trunk (possible only across a trunk merge commit) | Move no base from the receipt. Use the `D-OD15` recovery: rule 3 when the worktree is clean, no Git operation is in progress, and `HEAD` is on trunk; otherwise rule 4, one `ReasonStaleBase` hold with the work preserved. |
   | **Off trunk:** the item base is not on trunk and not behind the effective base | Keep today's refusal. |

2. **Where each part lives.** The *behind* case drops only the staged-base clause in `verifyAndSettleRebasedBase`. Every other check there stays, including the off-`HEAD` refusal of `D-OD15` rule 1. `RebasedBase.MatchesStagedBase` does not change, so an off-trunk staged base is still accepted only as the recorded lane pin with an item base behind it. The *ahead* and *diverged* cases are decided in `settleRebasedBaseReceipt` (`tools/tillr-drain/drain/trunk_repair.go`) before its stale-receipt checks, because an obsolete receipt must not refuse the run. The *diverged* case has the `D-OD15` scope: landing lanes that are not fork lanes, outside `nodes/`. The landing-offer check refuses a clean diverged lane with `ReasonStaleBase` and changes nothing, as in `D-OD15` rule 3. A hold for a diverged lane says the two bases diverged; it must not say the item base is off `HEAD`.
3. **A lane with no candidate needs no new release rule.** In the *behind* and *ahead* cases settlement succeeds, so the run's ending is read as usual: an obstacle or a finding reported without a commit is kept, and the lane is released with the examination. `KeepReason` (`tools/tillr-drain/lanestate/read.go`) stays as it is under [`D-JL13`](../reference/tillr-judge-and-lifecycle.md#46-a-held-item-never-occupies-a-lane-d-jl13): it explains a lane that is already held, and it did not cause this hold.
4. **Holds already recorded are released once for each run.** `isStaleItemBaseSettleFault` (`tools/tillr-drain/drain/workflow_exit_record.go`) also selects `ReasonSettleFailed` details containing `"item_base_sha "` and `" is not on the staged/effective base lineage"`. They use the marked clear of `D-OD15` rule 5 with the same `auto_clear` value, so a fault that returns for the same run stays held. The log line for this clear names the lineage refusal, not an off-`HEAD` base.

**What the build adds** (a filed request, not a task in the companion plan):

- Failing tests first, in `tools/tillr-drain/internal/trunkgreen/rebased_base_test.go` and `tools/tillr-drain/drain/self_heal_orphan_rebased_test.go`, one for each row of the table. The *behind* test puts the item base between the staged and effective bases. The *ahead* test asserts that both base files are unchanged and the receipt is gone. The *diverged* test builds a trunk merge and covers a clean lane and a lane with an unlanded commit. `TestVerifyAndSettleRebasedBaseWithRefusedLaneStagedBase` stays green.
- A test that a recorded lineage hold on a lane with no candidate clears once, settles with no new `settle-failed` fault, and stays held if the same run records it again.
- The matching sentence in [the worker rebase reference](../reference/tillr-green-trunk-worker-rebase.md#32-bounded-tillr-run-lane-rebase-and-rebased-basejson-settlement), in the same commit as the code.
- `TestArchitecture`, `just format`, and `just pack-sync` for the mirrored files.

**Rejected alternatives for `D-OD19`:**

- **Accept any `item_base_sha` that is on trunk and settle to the effective base.** In the *ahead* case this moves the base backward and charges other items' landed commits to this candidate.
- **Rebase the lane onto the current trunk during settlement.** It rewrites a finished candidate to repair a metadata mismatch, when the recorded item base is already correct.
- **Clear the hold without changing the check.** The same run fails the same way again, which is the loop the request reports.
- **Release the lane in `KeepReason` when the item base is on trunk.** It hides the settlement failure and drops the only worktree of a run whose ending has not been read.

**A transaction-entry `SQLITE_BUSY` `land-harness-error` hold clears once when the store write lock is verified acquirable, never on a sleep/retry timer (`D-OD16`).** *Designer's decision (2026-12-23, from an operator request; not an owner ruling, and the owner may overturn it). It narrows `D-OD7` for this one release rule alongside `D-OD14` and `D-OD15`, and complies with [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) and [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1).*

Live-store evidence (`drain.item-fault` seq 467737, `item-design-design-tillr-selfhosted-build`) showed a reviewed, gated candidate left indefinitely held under `ReasonLandHarnessError` after the land program answered exit `4` with `store: beginning the write transaction: database is locked (5) (SQLITE_BUSY)` and `no judgment was made`. An in-process timed retry loop with sleep/doubling waits inside `ProcessSteps.Land` is refused by [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) and [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1), fails to recover pre-existing faults already recorded in the store, and stalls the single serial land coordinator (`scanAndLand` in `tools/tillr-drain/drain/judge_landing.go`). Instead, recovery checks the concrete clearing condition implicated by the failure — that SQLite's write lock on the store is acquirable (`st.WriteTx` succeeds) — and clears the fault at most once per effective run:

1. **Transaction failure boundary and exit classification (`tools/tillr-land`, `tools/tillr-loop`, `tools/tillr/store`).** Do not lengthen `DefaultBusyTimeout` (`tools/tillr/store/options.go`), alter `(*Store).writeTx` retry parameters (`tools/tillr/store/write.go`), or weaken store/publication atomicity. Under `land.lock`, `publishLanding` (`tools/tillr-land/land/landing.go`) runs Git publication outside SQLite write transactions and uses two short `s.WriteTx` calls: `claimLanding` (before `Trunk.MoveOwner`) and `recordPublished` (after `Trunk.MoveOwner` for a claimed landing, or without a move for a refusal/conflict). A `BeginTx` `SQLITE_BUSY` failure in `claimLanding` leaves trunk unmoved; a `BeginTx` `SQLITE_BUSY` failure in `recordPublished` leaves trunk moved with `refs/tillr/landed/<run_id>` (`LandedRefPrefix` in `tools/tillr-land/land/trunk.go`) in trunk history and no `landings` row yet. Re-invoking `tillr-land` is safe and non-duplicating across both boundaries: `prepareLanding` recovers an already-published commit via `(*Trunk).RecoveredLanding` without squashing or moving trunk again, while an already-persisted final `landings` row is settled by `(*Loop).finalLandedReceipt` (`tools/tillr-drain/drain/loop.go`) and `(*Loop).reconcileLandedItems` (`tools/tillr-drain/drain/terminal_item.go`, landed in `ed3942d1`) without invoking `tillr-land`. In `tools/tillr-land/land/errors.go`, `ExitCode` returns `record.ExitExternal` (exit `4`) for an unwrapped `store.IsBusy(err)` instead of falling through to `record.ExitInternal` (exit `5`), preserving `"store: beginning the write transaction"` and the SQLite busy text on stderr. `execute` in `tools/tillr-loop/loop/loop.go` keeps translating any non-`0`/non-`1` lander exit to `ExitExternal` (`4`) with `"no judgment was made"`.
2. **Candidate preservation and no timed retry loop.** Never add a sleep/backoff retry loop around `ProcessSteps.Land` (`tools/tillr-drain/drain/steps.go`), and never add a new domain `.go` file directly in `tools/tillr-drain/drain/` (`TestArchitecture` / `drainAllowlist` in `tools/tillr-drain/architecture_test.go`; edit existing allowlisted files in `tools/tillr-drain/drain/` or place pure helpers under `tools/tillr-drain/internal/`). `(*Loop).landCandidate` (`tools/tillr-drain/drain/loop.go`) keeps its error-handling order: context cancellation propagates, `errLandRecordMissing` holds `ReasonLandRecordMissing`, `l.finalLandedReceipt` settles a durable final receipt immediately, and any remaining `ExitExternal` error records `ReasonLandHarnessError` (`drain.item-fault`) via `l.landFault` and returns `errItemFaultHeld`. `finishCandidateOutcome` (`tools/tillr-drain/drain/settle_judge.go`) consumes `errItemFaultHeld` without calling `markExamined`, preserving the pinned candidate (`refs/tillr/runs/<runID>` / `refs/tillr/items/<itemID>`), `Gated=true`, and prior review/verdict evidence without treating the machinery fault as a candidate verdict.
3. **Narrow fault-detail selector (`isLandEntryStoreBusyDetail`).** Match only active faults where `f.Reason == ReasonLandHarnessError`, `f.Detail` contains `"beginning the write transaction"`, and `isStoreBusyDetail(f.Detail)` holds (`"database is locked"`, `"SQLITE_BUSY"`, or `"locking protocol"`, defined in `tools/tillr-drain/drain/judge.go`). Do not key on a specific child exit code from `tillr-land`, so both pre-fix faults (where unwrapped busy errors fell through `ExitCode` to exit `5`) and post-fix faults (exit `4`) recover. Never match `ReasonLandRecordMissing`, `ReasonLandRefused`, `ReasonTrunkRewritten`, squash conflicts, Git errors, or non-busy internal lander failures.
4. **Verified-clear, once-per-run pre-admission reconciliation (`releaseLandEntryBusyFaults`).** Invoke `releaseLandEntryBusyFaults` in both `(*Loop).reconcileBeforeAdmission` and `(*Loop).passMode` (`tools/tillr-drain/drain/pass.go`) **strictly after** `l.reconcileLandedItems`, so any item whose final `landings` receipt already exists settles directly to `landed` without re-running `tillr-land`. Perform a read-only pre-check first so passes with no eligible fault open no writable store handle. A matching fault is eligible only when all three hold:
   - the item is non-terminal (`StateInQueue`) and has no current final unreverted landed receipt (rechecked inside `st.WriteTx`);
   - unfinished pending work `w` exists with `w.Candidate != nil` and `!l.isRunActive(effectiveRunID)`; and
   - `autoClearRecorded(tx.Reader(), landEntryBusyAutoClearKind, f.ItemID, effectiveRunID, effectiveLaneID)` is `false`, where `landEntryBusyAutoClearKind = "land-entry-store-busy"` and `(effectiveRunID, effectiveLaneID)` is computed by `autoClearEffective(f, w)` (`tools/tillr-drain/drain/preserve_hold.go`).

   Because the clear executes inside `st.WriteTx` (`BEGIN IMMEDIATE` on the same SQLite store), acquiring that transaction directly verifies that store write-lock contention has cleared rather than waiting on elapsed time; while contention persists across processes, `st.WriteTx` cannot commit and the fault stays active. On commit, record the clear through `clearItemFaultWith` (`tools/tillr-drain/drain/runhistory_bridge.go`, `by` `"drain"`, `auto_clear` `"land-entry-store-busy"`, `effective_run_id`, `effective_lane_id`), call `releaseInactiveExaminationTx` (`tools/tillr-drain/drain/preserve_hold.go`) for any inactive examination owner/lease, report the clear via `l.reportf`, and call `l.signalLandWake()` when `l.isLandCoordinatorActive()`. Once cleared, a retained/dedicated lane is picked up directly by `findLandableCandidates` (`tools/tillr-drain/drain/judge_landing.go`), and a released pool lane (`LaneReleased=true`) receives a replacement lane and pinned checkout restaging (`assignPinnedCandidate` / `stagePinnedCandidate` in `tools/tillr-drain/drain/held_lane.go`) before `runCandidateExamination` (`tools/tillr-drain/drain/settle_judge.go`) routes the already-gated candidate straight to `landCandidate` without re-running the worker or gate.
5. **Returning fault stays held; scope boundaries stay strict.** If landing hits transaction-entry `SQLITE_BUSY` again for the same effective run after its single `"land-entry-store-busy"` clear (matching [Failure Diagnosis §3](./tillr-failure-diagnosis.md#3-admission-after-a-failure): a failure returning after a verified-clear condition is not waited out again), `autoClearRecorded` refuses a second automatic clear: for any non-empty `effectiveRunID`, the first matching `"land-entry-store-busy"` clear returns `true` immediately and no later clear resets that run's bound (only a new run gets a new `effectiveRunID`); only when `effectiveRunID` is empty does `autoClearRecorded` fall back to matching empty `effective_run_id` plus `effective_lane_id`, where a later non-drain or run-bearing clear resets the runless lane-fallback match (matching `D-OD14` and `D-OD15`). The persistent `ReasonLandHarnessError` remains active on its declared mover (`rung:whale`, `tillr drain clear-fault`, or `tillr drain retry`), retaining the candidate, pins, both fault events, and the marked clear event without looping or inventing a successful landing. Do not expand into `claim_gate.go` / stalled-loop lock attribution, completed-land/run-link recovery, busy-timeout increases, unrelated candidates, or signaling live workers.

**What the build adds** (a filed request, not a task in the companion plan):

- `ExitCode` mapping unwrapped `store.IsBusy(err)` to `record.ExitExternal` (exit `4`) in `tools/tillr-land/land/errors.go`, with a unit test.
- `isLandEntryStoreBusyDetail` and `releaseLandEntryBusyFaults` wired after `reconcileLandedItems` in `tools/tillr-drain/drain/` (within existing allowlisted files or `tools/tillr-drain/internal/`).
- Deterministic regression tests covering transaction-entry `SQLITE_BUSY`/no-judgment landing failure (both exit `4` and pre-fix exit `5` lander details) followed by released contention — asserting candidate/evidence preservation, one marked `"land-entry-store-busy"` clear, and valid landing reconciliation without manual `clear-fault` (including post-move missing-receipt recovery without duplicate publication).
- Deterministic regression coverage for persistent/returning contention on the same run remaining held as `ReasonLandHarnessError` with no second auto-clear and no invented landing, and for an existing final landed receipt settling to `landed` without re-running `tillr-land` or duplicate publication.
- Verification with targeted tests, `TestArchitecture`, `just format`, and `just pack-sync` for mirrored files.

**Rejected alternatives for `D-OD16`:**

- **Retry `ProcessSteps.Land` in-process with a fixed attempt budget and doubling sleeps.** Violates [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) and [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1) (re-running on elapsed time), leaves already-held live-store faults stranded, and blocks the serial land coordinator goroutine behind compounded busy waits.
- **Lengthen `DefaultBusyTimeout` or `(*Store).writeTx` retry counts.** Explicitly excluded by scope and masks lock-holder defects rather than recovering stranded landing holds cleanly.
- **Clear `ReasonLandHarnessError` unconditionally on every pass without a per-run marker.** Loops infinitely on persistent contention instead of retaining genuine faults.
- **Suppress `ReasonLandHarnessError` recording on first `SQLITE_BUSY` in `landCandidate` with no durable fault/clear record.** Makes transient landing contention invisible in the event log and provides no durable per-run bound to stop loops when contention persists.

### 5.5 A stuck state cleared by hand

*Amended 2026-12-01 (`D-OD8`, designer's decision from an operator request; not an owner ruling, and the owner may overturn it).*

Examples: a proof worktree that is missing from disk and still locked in Git's registration, a loop that has closed its store and not exited, a `blocked_by` cycle in `.tillr/state.db`, an item that waits on a run that has died, and a lane sitting idle while an offered ready item waits.

The drain checks five invariants at startup and at each run settlement (`Check` in `tools/tillr-drain/internal/invariants/check.go`: `worktree-missing`, `lock-dead-holder`, `run-not-live`, `blocked-cycle`, and `idle-lane`), and `tillr-drain keep` checks one (`ClosedStoreWatch.Observe` in `tools/tillr-drain/keep/closedstore.go`: `closed-store`).

**Why every finding cannot file a build item.** Observed in a consumer repository on 2026-11-28: passing every violation unconditionally to `invariants.File` filed `defect-*` items on the `build` seat (and wired `blocked_by` edges onto stalled items) for Git worktree registrations left by another tool, for an `"initializing"` lock from an interrupted `git worktree add` that the loop itself collected one pass later, and for drain machinery in a repository that does not hold tillr's source. A lane worker can only commit tracked files in the operated repository: it is forbidden from touching `.tillr/state.db`, `.git/worktrees`, other lanes, host processes, or another tool's registrations, and it cannot patch tillr's code in a consumer repository where tillr's source is absent.

**The routing rule.** Three checks decide whether an invariant finding is suppressed, raises an operator alert, or files a build item:

1. **Loop-cleared transient states wait one full pass.** A finding whose state the loop's own normal path clears on its next pass - an abandoned `"initializing"` lock unlocked by `boundary.ReleaseAbandonedRegistration` during staging or collection, an unlocked missing worktree pruned by `git worktree prune`, or a dead-lease run reclaimed by the pass's orphan reaper - is neither filed nor alerted on first sight. It acts only if the same `(kind, subject)` violation **persists across a full pass** (two consecutive observations separated by a completed pass, rather than a timer, keeping rule `T4`).
2. **A build item is filed only for a tillr-code defect in a tillr-source repository.** A persistent violation files one deduplicated `defect-*` item on the `build` seat (and wires `Violation.Stalled` items to wait on it with `blocked_by` edges, when `Stalled` is non-empty) **only** when both conditions hold:
   - the finding points to a defect in tillr's own code that a trunk commit can fix (`run-not-live`, `idle-lane`, or `closed-store`), rather than host, Git, store, or external-tool state; **and**
   - the operated repository holds tillr's source, verified by the same module check `setupcheck` uses (`tools/tillr/go.mod` declaring `module github.com/mschulkind-oss/tillr`).
3. **Every other persistent finding raises an operator alert carrying a remedy command - never a build item and never `blocked_by` edges.** The drain (or keeper) records a deduplicated `drain.invariant-alert` event carrying `kind`, `subject`, `observed`, and `remedy`, and appends `drain.invariant-alert-cleared` once the violation no longer holds (matching `drain.running-without-run` / `drain.running-without-run-cleared`). A shipped `tillr-watch` rule (`tools/tillr-watch/rules/drain-invariant-alert.toml`) notifies the operator with the remedy command and mutates nothing (`D-TW2`). Because no `defect-*` item is filed, no stalled item is given a `blocked_by` edge that would remain behind after an alert is cleared.
   - **`closed-store` in a tillr-source repository does both:** a loop that closed its store cannot dispatch any item (including the defect item itself) until the loop is stopped and restarted, so `ClosedStoreWatch` always raises the operator alert carrying the stop/restart remedy command, and in a tillr-source repository also files the deduplicated `defect-*` item (with no `Stalled` waiters) so a lane worker repairs the underlying bug once a fresh loop starts.

**What a finding does in a consumer repository (tillr's source absent).** When `tools/tillr/go.mod` declaring `module github.com/mschulkind-oss/tillr` is absent from the operated repository, **no invariant kind ever files a `defect-*` build item or writes `blocked_by` edges**. Transient loop-cleared findings are still suppressed for one pass; every persistent finding across all six kinds raises an operator alert carrying the remedy command below - matching the precedent for an installed `tillr-gate` fault where tillr's source is absent.

| Invariant kind (where checked) | Loop-cleared transient rule | In a tillr-source repository | In a consumer repository (no tillr source) | Operator alert remedy command |
| :--- | :--- | :--- | :--- | :--- |
| `worktree-missing` (`invariants/check.go`) | If unlocked and under a collected lane, wait one full pass for `git worktree prune`; alert if it persists | **Operator alert** (host/Git/external-tool state; never a build item, no `blocked_by`) | **Operator alert** (no build item, no `blocked_by`) | Inspect `git -C <root> worktree list --porcelain` (if owned by another tool, remove with that tool's command); otherwise `git -C <root> worktree prune` (or `git -C <root> worktree unlock <worktree> && git -C <root> worktree prune` if locked) |
| `lock-dead-holder` (`invariants/check.go`) | When `locked "initializing"` with no live holder, suppress on first sight and wait one full pass for `boundary.ReleaseAbandonedRegistration`; alert only if it persists | **Operator alert** if persistent (host/Git lock state; never a build item, no `blocked_by`) | **Operator alert** if persistent (no build item, no `blocked_by`) | `git -C <root> worktree unlock <worktree>` (followed by `git -C <root> worktree prune` if absent on disk, or `git -C <root> worktree remove --force <worktree>` if the lane is abandoned) |
| `blocked-cycle` (`invariants/check.go`) | Not loop-cleared; alert immediately | **Operator alert** (store `item_edges` state a lane worker cannot edit; never a build item, no `blocked_by`) | **Operator alert** (no build item, no `blocked_by`) | `tillr item dep --store <store> --item <id> --remove <blocker>` (for one edge in the reported cycle) |
| `run-not-live` (`invariants/check.go`) | Wait one full pass so the pass's orphan/lease reaper can reclaim expired leases; act only if it persists | **Build item** (`defect-*` on `build` seat, wiring stalled item via `blocked_by`) | **Operator alert** (no build item, no `blocked_by`) | `tillr drain why <item-id> --store <store>`, then after verifying no process is live: `tillr item state --store <store> --item <item-id> --state in-queue --by operator --reason "reclaim dead run <run-id>" --now <RFC3339>` |
| `idle-lane` (`invariants/check.go`) | `idleLanes` already skips items never offered a lane and requires `IdleGrace` (`10m`) with all lanes unleased | **Build item** (`defect-*` on `build` seat, wiring stalled item via `blocked_by`) | **Operator alert** (no build item, no `blocked_by`) | `tillr drain why <item-id> --store <store>`, and if no hold explains the skip, `tillr drain restart --root <root>` |
| `closed-store` (`keep/closedstore.go`) | `ClosedStoreWatch` already requires `ClosedStoreGrace` (`60s`) with no open handle on the store or its `-wal`/`-shm` | **Operator alert and build item** (alert so the wedged loop is restarted; deduplicated `defect-*` item with no `blocked_by` waiters so a worker fixes the bug once restarted) | **Operator alert** (no build item, no `blocked_by`) | `tillr drain stop --root <root>` (or `kill <pid>` if the closed store prevents reading the stop request), then start a fresh loop with `tillr drain loop --root <root>` or let `tillr drain keep` restart it |

**Relationship to [OQ-OD1](#OQ-OD1).** The owner chose Option A. At startup, `RepairStartupDeadWorktreeLocks` unlocks and removes only registrations owned by the drain whose holder PID is dead; it records what it repaired and leaves live, ambiguous, or other-tool ownership untouched for alerting. This is Slice 13 as built, not a live owner question.

A stuck state that stops the whole loop is a fault of the kind [rule 5 of the unattended-drain design](./unattended-drain.md#65-rule-5-one-items-fault-holds-that-item-and-nothing-else) removes. This design does not restate that rule.

### 5.6 A blocking defect moved to the front

**The drain dispatches an item ahead of everything that waits on it.** An item's place for dispatch is the earliest of its own place and the places of the items that wait on it, through any number of `blocked_by` edges. The stored order is not rewritten, so what the owner or a filing placed stays where it was put, and the inherited place ends when the waiters are released.

- **Express standing is inherited the same way.** A defect that an express item waits on may run on an express lane.
- **A defect that stops the loop or leaves the trunk red goes first of all.** That is the owner's standing instruction, recorded as the second rule of [the roadmap's ordering basis](../roadmap.md#ordering-basis).
- **The drain is given** the `blocked_by` edges, which kinds 1, 4 and 5 write when they file a defect.

No seat reorders the queue. Any change of order that is not derived from a recorded wait is the owner's.

### 5.7 Ready work filed when no item waited for a lane

When a lane is idle with nothing to take, work comes from four sources, and each source files for itself:

| Source of the work | Who files it |
| :--- | :--- |
| A decided design whose build is not in the queue | The mechanism of [the queue mirrors the designs](./tillr-queue-mirrors-designs.md) |
| A defect a worker, a fault or a program found | The program that found it ([§5.1](#51-a-hold-answered-with-a-technical-decision), [§5.4](#54-a-fault-cleared-and-an-item-whose-fault-returned), [§5.5](#55-a-stuck-state-cleared-by-hand)) |
| The parts of a split | The drain, from the split statement |
| The owner's new words | The operator files them verbatim. This is relaying, not deciding, and it stays the operator's ([§7](#7-what-the-operator-still-does)) |

When those four are empty, no ordered work remains. The built Option A of [OQ-OD2](#OQ-OD2) spends no run: the drain stays idle and `tillr drain why` / `tillr-view` report `no ordered work` with the blocking owner questions or holds.

A lane that is idle while a ready item waits is a different matter: it is a dispatch defect, found by the invariant check of [§5.5](#55-a-stuck-state-cleared-by-hand) - filed as a defect item in a tillr-source repository, or raised as an operator alert in a consumer repository.

## 6. What is the owner's

A taker hands a decision to the owner only when it is one of these. The list is the designer's reading of his recorded rulings, and he may change it.

1. **Changing what he asked for.** Weakening, narrowing or dropping his words, a criterion or a required part ([rule P1 of the split design](./tillr-item-split.md#4-the-rules-a-split-keeps)).
2. **Choosing between two of his own statements** that cannot both hold, or overturning a ledger row that quotes him.
3. **The order of work**, except the order derived from a recorded wait ([§5.6](#56-a-blocking-defect-moved-to-the-front)).
4. **What work is worth doing when nothing he ordered remains.** The owner settled [OQ-OD2](#OQ-OD2): stay idle and point to the blocking question rather than inventing work.
5. **Money and access outside the repository**: a subscription, a credential, a spending limit, a host setting.
6. **An act that cannot be undone**: deleting kept work, rewriting the trunk's history, publishing outside the repository.
7. **Which model fills a seat**, and whether a seat exists.

Not on the list, and so never his: a technical reading of the tree, a division of work into parts, a diagnosis of a fault, a judgment that the trunk already satisfies an item, and the order in which a blocker and its waiters run.

### 6.1 Reporting a wait on access outside the repository (D-OD13)

*Designer's decision (`D-OD13`, from an operator request). The structured `OBSTACLE: access` report is retained; the later owner ruling in [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) supersedes its original direct owner hold.*

A worker that cannot proceed because access outside the repository is missing reports `MISSING` and `EVIDENCE`. The harness still rejects omitted fields, and `invalidAccessObstacle` returns in-repository paths or declared gate checks to the worker, whose refusal text points to `definition`, `tooling`, or `trunk` ([`D-OD18`](#D-OD18) narrows this for a path the lane deny list keeps from every lane). This evidence remains distinct from a design question; design documents cannot supply a credential, local model, subscription, spending limit, or host setting.

The built route is now an executable external-state path rather than `waiting_on: owner`:

- `obstacles.NewHold` names the current drain handler and carries the missing access and first evidence line.
- The drain or [named outside-condition machinery](./tillr-outside-condition-holds.md) groups and displays the condition, keeps it probeable or answerable by the whale, and releases its waiters with a recorded clearing fact.
- If the condition is genuinely an owner policy or spending choice, the design seat authors a contextualized `OQ-*` question; Vantage holds only on `question-open`. If it is mechanical, reversible access work, it routes to the drain or whale. `conflict-owner` and `obstacle-owner` are not emitted.
- A wrong or stale report remains visible in the hold evidence and can be corrected through the normal retry/answer path. `OBSTACLE: access` does not weaken `T5`: no taker treats the missing condition as satisfaction of the item's criteria.

### 6.2 Reporting a path the lane may not read, or a tool the lane lacks (D-OD18)

*Designer's decision (`D-OD18`, 2026-12-23, from an operator request; not an owner ruling, and the owner may overturn it). It narrows [`D-OD13`](#61-reporting-a-wait-on-access-outside-the-repository-d-od13): once built, `access` means access the lane does not have, wherever the missing thing is. Not built yet.*

**The gap, read on `6cd1834f` (2026-12-23).** A valid `OBSTACLE: access` already does what this section needs. `(*Loop).reportedBlock` (`tools/tillr-drain/drain/blocked.go`) sends it to `(*Loop).recordObstacleHold` before any design routing, and the item becomes `blocked` with `waiting_on` set to `whale`. Three things keep a lane-boundary refusal off that route:

- `(*Loop).invalidAccessObstacle` (`tools/tillr-drain/drain/obstacle_hold.go`) refuses a one-word `MISSING` entry that exists under the repository root. `.tillr/state.db` exists there, so the report comes back to the worker even though the brief forbids every lane to read it.
- The refusal text and `ObstacleContract` reserve `access` for things outside the repository and offer `definition` instead. On a filed request, `definition` dispatches the design seat, which cannot grant access to a path either.
- `obstacles.NewHold` sets the hold's mover to `drain` while the item waits on `whale`. `namedWaitHold` (`tools/tillr-drain/internal/planner/plan.go`) shows the hold's own reason and action only when the two match, so `tillr drain why` prints a plain `blocked` row without the next step.

**The rule.** No new obstacle kind and no new worker field. `access` (`MISSING`, `EVIDENCE`) covers three cases, and each is held for the whale on the first report with no design run:

| Case | What `MISSING` names | How the drain treats it |
| :--- | :--- | :--- |
| **Denied path** *(coined here)*: a path that a `path` entry of `config/tillr/deny-list.json` keeps from every lane, such as `.tillr/state.db` | The path | Accepted, although it is inside the repository |
| **Missing tool**: a command the item needs that the lane does not have or its guards refuse, and that no tracked file supplies | The command | Accepted, as today |
| **Host access**: a credential, subscription, spending limit, or host setting | The access | Accepted, as today |

1. **Denied paths are matched, not guessed.** A pure function in `tools/tillr-drain/internal/triage/` takes the `MISSING` entries, the repository root, the run's own directories, and the `item.DenyList` read by `item.ReadDenyList`, and returns the denied paths. It makes an absolute path relative to the root before calling `DenyList.CheckPaths`, which does not do so itself. It never treats a path inside the run's own worktree or scratch directory as denied, because lane directories can sit under `.tillr/`. It does not require the path to exist. An unreadable deny list is an error, not an empty list.
2. **Every other refusal stays.** An existing repository path that is not denied, and a declared gate check, still return to the worker. One such entry in `MISSING` returns the whole report, even beside a denied path.
3. **The hold names the missing thing and the next step.** `Hold` gains an optional `denied_paths` list. When it is set, `Action` says that a retry alone cannot succeed, names the path, and tells the whale to do that read or run outside a lane and hand over the result with `tillr drain retry --item <item> --run <run> --by <who> --why <result>`, which already quotes the answer in the next brief. `WithoutCloseRemedy` keeps that text. Missing tools and host access keep the existing action.
4. **The mover is the whale.** `obstacles.NewHold` sets `Mover` to `whale` for every `access` hold, matching the item's waiter, so `tillr drain why` and `tillr view waiting` show the reason and the action. The `Why` summary counts it as neither a drain move nor an owner wait. Because the planner then reports `obstacle-access` itself, the same build carries that one row of [`D20`](./escalation-ladder.md#D20) (`HandlerWhale`, `rung:whale`) and moves the reason from owner wait to dependency wait in `ClassifyHoldReason`. The other `D20` rows stay with `D20`.
5. **The worker is told.** `ObstacleContract`, its copy in `tools/tillr-run/backends/pi/keep-going.ts`, `InvalidAccessObstacleDetail`, and the obstacle tables and stop conditions in `tools/tillr-run/backends/brief-template.md` and `brief-template-non-landing.md` state the three cases and that the whale receives the hold. `tooling` stays for a defective tool that the repository tracks or declares.

**What does not change.** `definition` still goes to the design seat, even when its evidence mentions a denied path: the drain routes on the typed kind and never searches prose. An ad-hoc command reported as `tooling` still returns to its worker under [`D-ETO2`](./ephemeral-tooling-obstacle-routing.md#D-ETO2). No lane gains permission to read a denied path. Holds already in the store keep the mover they were written with. The owner is not a destination: [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) routes access failures to the whale or the drain, so an `owner/whale` route in a request reads as the whale.

**What the build adds** (a filed request, not a slice of [§12](#12-the-build-in-slices-that-each-land-alone)):

- A failing test first: a filed request whose worker reports `OBSTACLE: access` with `MISSING: .tillr/state.db`, with a design seat configured, ends `blocked` on `whale` with one `drain.obstacle-hold`, no `item.conflict` event and no design run, and a second pass dispatches nothing.
- Unit tests for the matching function: a relative and an absolute denied path, a denied path that does not exist, a path in the run's own worktree under `.tillr/`, an ordinary repository path, and a mixed list.
- `TestAccessObstacleRejectsRepoPathAndGateCheck` still passes unchanged. `TestAccessObstacleHoldsForOwnerInSamePassWithNoDesignRun` and the `tillr-view` waiting test change only where they assert the `drain` mover and the plain `blocked` row.
- Matching updates to the obstacle table in `tools/tillr-drain/README.md` and the `OBSTACLE: access` row in [drain transitions](../reference/drain-transitions.md#5-obstacle-triage-and-settlement), then `TestArchitecture`, `just format`, and `just pack-sync`.

**Rejected alternatives for `D-OD18`:**

- **A new `capability` obstacle kind.** It would need the same fields, hold, waiter and release as `access`, and a change to the closed kind list in every worker adapter, to reach the same handler.
- **Classify a `definition` report by finding `.tillr/` in its evidence.** The path also appears in reports about real contradictions, so the match would send design work to the whale.
- **Let lanes read denied paths.** The deny list protects the live store and other lanes. A request about routing does not justify removing that protection.

## 7. What the operator still does

- **Relays the owner's words** into the queue, verbatim.
- **Watches as the optional whale**, handling only exceptions the executable handlers cannot settle, and records evidence when it files a defect for a fault that no program filed. A fault found that way also indicates a missing invariant check in [§5.5](#55-a-stuck-state-cleared-by-hand).
- **Starts and stops the drain** when the owner asks or standing restart authority applies.
- **May still run any command.** Nothing here removes a command or refuses the operator. [Principle 14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) keeps ordinary tools free to use.

No routine hold reason reserves a decision for the operator. `operator_next` is abolished, and every non-terminal row names a drain, worker, designer, owner-question, repair-item, or whale handler. The whale is an exception path; it is not a check-in sink for ordinary lifecycle work.

## 8. Failure and edge cases

| Case | What happens |
| :--- | :--- |
| The design seat's run dies or ends without an answer | The route for a design run's ending applies ([`D-JL9`](../reference/tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9)): it goes back to the design seat by how the run ended, never by a count, and reaches the owner only by an objection that names him |
| The design seat's subscription is exhausted | The designs stop until it returns, which the owner accepted for now ([`OQ-UD3`](./unattended-drain.md#OQ-UD3)). Holds waiting on the seat name it as their mover and stay visible |
| A defect item is itself held | Its hold names its own mover by the same rules. What waits on it keeps waiting, and the queue shows the chain |
| Two workers name the same broken tool | One defect item; the second item joins the waiters |
| A worker names a tool that is sound | The defect item's worker ends with `definition`; the design seat answers, and the answer goes onto every item that waited |
| The closing check and a worker disagree about "already landed" | The check decides. The item goes on as work with the unmet criteria named |
| A fault's clearing fact holds and the fault is recorded again | It carries both occurrences and the clear to the executable design, repair-item, drain, or whale handler selected by the fault kind ([§5.4](#54-a-fault-cleared-and-an-item-whose-fault-returned)); the same run cannot auto-clear forever. |
| Two items each wait on the other | The invariant check raises an operator alert carrying `tillr item dep --store <store> --item <id> --remove <blocker>` without filing a defect item or adding another `blocked_by` edge ([§5.5](#55-a-stuck-state-cleared-by-hand)); neither inherits a place from the other |
| A decision the design seat was given is one of [§6](#6-what-is-the-owners) | It authors a contextualized `OQ-*` question with options and consequences; the item waits on `question-open`, not a direct owner obstacle. |
| Holds and faults already in the store on the day a slice lands | Each is read by the new rule at its next settlement. A `fence` hold is released as today. Nothing is migrated in bulk |
| The operator takes a hand action of a kind whose slice has landed | It is recorded with its kind, and [tillr-watch](./tillr-watch.md) alerts on it. The alert notifies and does nothing else |

## 9. How this fits what exists

### 9.1 The split design

Kind 2 is that design. Kind 3 reuses its closing check on an item that was never split, and slice 10 here follows its slice 7 for that reason. Rule T5 is its rule P1. The design seat's four answers in [§5.1](#51-a-hold-answered-with-a-technical-decision) include its split statement, so a split may be reached from any obstacle and from a fault's diagnosis, which that design allows: its design seat may write a statement "whenever an item is in its hands for another reason".

### 9.2 The request-rewrite design

[The request-amendment reference](../reference/tillr-request-amendment.md) owns this subject. This design assumes one boundary and decides nothing on that design's side of it:

- **That design owns** when a request is amended, who writes the amendment, how the owner's original words are kept, and what happens to the item's candidate.
- **This design only routes to it.** When the design seat finds a request's words wrong about the tree, its answer is "a rewrite", and that design says what that is.

If that design gives the rewrite to a different seat, the row in [§5.1](#51-a-hold-answered-with-a-technical-decision) changes to name it and nothing else here moves.

### 9.3 A held state names a mover

[Principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) requires a mover that can still act. The operator was not such a steady-state mover. Every hold this design touches now names an executable drain, worker, design-seat, item-dependency, outside-condition, open-question, or whale handler; genuine owner questions wait only on `question-open`.

### 9.4 The standing rulings

- **No fallbacks** ([`D-FB1`](./tillr-fallback-inventory.md#decision-ledger), the owner: "If something fails, you fix it."). No taker here tries a second way when a first fails. A fault's cause is diagnosed and fixed as an item, and a step runs again only when the design seat states that the fault judged nothing.
- **No count of attempts and no time limit fails work** ([`D-JL10`](../reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10)). Rule T4.
- **Tillr-watch applies no remedy** ([its standing ruling](./tillr-watch.md#32-standing-ruling-an-alert-never-fails-benches-or-caps-work-d-tw2), and the owner: "We don't cover issues. We use this to find the issues and fix them."). Every action in this design is taken by the drain, a seat or an item's worker. Tillr-watch only alerts, in slice 12.

## 10. What this does not do

- **It does not add a seat.** The owner chose the existing design seat in [OQ-OD3](#OQ-OD3).
- **It does not remove or refuse any operator command.**
- **It does not let any taker close an item on a reason alone.**
- **It does not change the gate, the lander, the verifier's bar or the split design.**
- **It does not decide what a request rewrite is.**
- **It does not name commands, fields, events or store tables** beyond those that exist today. Those belong to the implementation plan.

## 11. Alternatives considered, and risks

| Alternative | Verdict |
| :--- | :--- |
| A new operator seat inside tillr that takes every hold the operator took | Rejected by the designer: it moves the queue's narrow point without removing it, and most of these decisions need no judgment once the fact that decides them is recorded. Offered to the owner as option B of [OQ-OD3](#OQ-OD3) |
| The drain closes an item when another landing touches the same paths or has a similar title | Rejected: the wrong close described in [§5.3](#53-an-item-whose-fix-already-landed) is this judgment made by hand |
| Clear a fault after it has stayed quiet for some time, or retry a set number of times | Rejected: the owner ruled out counts and time limits |
| Tillr-watch clears faults and moves blockers | Rejected: the owner ruled that it applies no remedy |
| Keep the operator as the mover and shorten the check-in | Rejected by the owner's words in [§1](#1-the-ruling) |
| Route every `OBSTACLE: access` through the `design` seat or directly to the owner | Rejected (`D-OD13`, narrowed by the 2026-12-19 owner ruling): no design document can supply host access, while direct owner holds make a command-only wait into approval-monkey work. Keep the evidence and route it to an outside-condition/drain/whale handler; use a contextualized `OQ-*` only for a real policy or spending decision |

| Risk | Mitigation |
| :--- | :--- |
| The design seat becomes the narrow point | Recorded-fact work stays with drain handlers, repair items and outside-condition handlers; design sees only questions of item meaning. The owner chose the existing design seat in [OQ-OD3](#OQ-OD3), and the queue still shows how long design holds wait. |
| A worker reports `OBSTACLE: access` for an in-repository problem or for outside access the task does not need | `invalidAccessObstacle` refuses in-repository paths and gate check IDs back to the worker as `RefusalNoOp`; required `EVIDENCE` surfaces false outside-access claims in `tillr view waiting` and `drain-obstacle-hold`, and `tillr drain retry --why` sends the item back with the correction pinned |
| A defect item is filed for a tool that is sound | Its own worker tests the claim; the cost is one run |
| A wrong diagnosis sends an item to wait on the wrong defect | A returned item-definition fault goes back to design; returned machinery carries both occurrences to its repair/whale handler, and `D-OD14`/`D-OD15` bound same-run automatic clears. |
| The closing check passes work that does not satisfy the item | It is a verifier judging written criteria against a tree, the same bar as any landing. It replaces a reason typed by hand |
| Hand actions continue out of habit | Each is recorded with its kind and alerted on after its slice lands |

## 12. The build, in slices that each land alone

Each slice was filed and landed independently. This table is the historical delivery contract; the 2026-12-22 completion audit found every row built, with later rulings refining who handles exceptional operator/access cases. The slices and their order are the designer's decision (`D-OD12`).

| Slice | Delivery contract | Why it is useful alone | Follows / delivery status |
| ---: | :--- | :--- | :--- |
| 1 | Every close, finish, retry, placement, fault clearing and filing records who did it and, for the operator, which of the seven kinds it was. The queue's status shows the day's hand actions by kind | The three gaps of [§2](#2-the-day-measured) close, and this design's effect can be measured | none |
| 2 | A `tooling` obstacle on a filed request files one deduplicated defect item, and the held item waits on it | A broken tool is repaired without a check-in, and the brief's statement to the worker becomes true | none |
| 3 | A `definition` or `seat` obstacle on a filed request goes to the design seat. An answer on the item is recorded and quoted in every later brief for it | The technical answers of kind 1 are given inside the drain | none |
| 4 | An item is dispatched ahead of everything that waits on it, and inherits express standing from its waiters | A blocking defect runs first with no placement by hand | none |
| 5 | Every fault reason declares its clearing fact or declares none, and a test fails for a reason that does neither. The item page shows the fact. Nothing is cleared by it yet | A reader of a fault sees what would end it | none |
| 6 | The drain ends a fault whose clearing fact is a green check at a containing commit, and records the fact | Faults caused by a red trunk end when it is green | 5 |
| 7 | The drain ends a fault whose clearing fact is a landed item | An item held by a filed defect resumes when the defect lands | 5 |
| 8 | A fault with no declared cause, or one that returns after its fact held, goes to the handler selected by fault kind: design for item meaning, repair/drain/whale for machinery | Faults are diagnosed by an executable handler inside tillr | Built by the handler contract (`c9a7d811`), with `D-OD14`/`D-OD15` bounds |
| 9 | A fixer is finished by the drain when every check it was filed to repair is green at the trunk's tip | A fixer whose repair landed elsewhere stops occupying a lane | none |
| 10 | A worker or the design seat may state that the trunk already satisfies an item, naming the commits. The closing check decides, and a pass finishes the item as resolved elsewhere | No item is set to landed on a reason typed by hand | Slice 7 of [the split design](./tillr-item-split.md#14-the-build-in-slices-that-each-land-alone) |
| 11 | The drain checks invariants at start and settlement; the keeper checks a closed-running store. Transients wait one full pass, persistent tillr-code defects file repair work in a tillr-source repository, and external/consumer states emit deduplicated invariant alerts with remedy commands. Nothing is repaired by `tillr-watch`. | A stuck state is routed to something able to fix it without unbuildable `defect-*` work. | Built (`1681b6f6`, amended by `be519c6c`) |
| 12 | A tillr-watch rule alerts on a hand action of a kind whose slice has landed. It notifies and does nothing else | A taker that failed is noticed | Built (`f2020033`, after Slice 1) |
| 13 | Startup repairs drain-owned dead-holder locks/registrations, while external-tool registrations remain alerts under `D-OD8` | A drain-owned stuck state no longer waits for a person | Built on Option A of [OQ-OD1](#OQ-OD1) (`RepairStartupDeadWorktreeLocks`) |

Kind 2 has no slice here: it is owned by the split design. Kind 7's first source is the queue-mirrors-designs mechanism, and its empty-queue behavior is the built Option A of [OQ-OD2](#OQ-OD2).

**What done looks like.** Slice 1 records operator hand actions; each landed slice supplies its taker; routine holds name an executable handler; and a manual close, finish, retry, placement or filing remains visible evidence of an exception rather than the normal route.

## Open Questions

1. *(Settled - see [`OQ-OD1`](#OQ-OD1) in the Decision Ledger below.)*
2. *(Settled - see [`OQ-OD2`](#OQ-OD2) in the Decision Ledger below.)*
3. *(Settled - see [`OQ-OD3`](#OQ-OD3) in the Decision Ledger below.)*

All open questions in this document are settled.

## Decision Ledger

**Who decided each row.** `R-OD1` and the three `OQ-OD*` rows quote owner rulings. `D-OD1` to `D-OD19` are designer's decisions (several from operator requests), remain overturnable, and now carry the built status audited on 2026-12-22. `D-OD16` and `D-OD18` remain separately filed extensions; `D-OD17` is superseded and routed through the [pre-dispatch already-resolved design](./pre-dispatch-already-resolved-check.md). Later standing owner rulings supersede any direct `operator` or `owner` obstacle route; this reconciliation does not relabel those later rulings as this design's designer decisions.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| R-OD1 | **Owner ruling (2026-11-21).** *“I guess a working principle should be that if you ever feel that you as [the operator] could solve some problem, and it wouldn't need to be escalated to me, then that problem should escalate to... a similarly responsible agent, process, ticket, whatever, within Tiller, rather than popping up to you.”* | 2026-11-21, owner | [§1](#1-the-ruling) | Built across Slices 1-13 and the executable-handler contract |
| <a id="OQ-OD1"></a>[`OQ-OD1`](#OQ-OD1) | **Owner ruling (2026-12-02, Option A):** Clear dead worktree locks that the drain owns on startup (unlock and remove missing worktree registrations created by the drain once the owning process is dead, log what was cleared, and keep running while still filing a defect task for the bug that left the lock behind; locks owned by other tools still alert a person). Owner's verbatim words: *"A (Clear dead locks it owns on startup) - Once the process holding a lock is dead, clearing the leftover lock lets work continue while the filed defect task still ensures the underlying bug gets fixed."* | 2026-12-02, owner | [§5.5](#55-a-stuck-state-cleared-by-hand) | Built (`RepairStartupDeadWorktreeLocks`) |
| <a id="OQ-OD2"></a>[`OQ-OD2`](#OQ-OD2) | **Owner ruling (2026-12-02, Option A):** Stay idle when no ordered work remains and report what the drain is waiting on (linking directly to blocking open questions), spending no tokens until the owner acts. Owner's verbatim words: *"A (Stay idle and report what it is waiting on) - Choosing what work is worth doing belongs to you, and an idle queue that points straight to the blocking decisions is the clearest signal."* | 2026-12-02, owner | [§5.7](#57-ready-work-filed-when-no-item-waited-for-a-lane) | Built (`d11a9cb7`) |
| <a id="OQ-OD3"></a>[`OQ-OD3`](#OQ-OD3) | **Owner ruling (2026-12-02, Option A):** Route technical holds on filed requests to the existing design seat rather than creating a separate seat, keeping one consistent standard for what requests require. Owner's verbatim words: *"A (Use the existing design seat) - Answering a technical hold often clarifies what a request requires, which is already the design seat's job and keeps one consistent standard."* | 2026-12-02, owner | [§5.1](#51-a-hold-answered-with-a-technical-decision) | Built (`RouteObstacle`, filed-request design answer paths, `3ec96100`) |
| D-OD1 | **Designer's decision; the owner may overturn it.** Three original takers, chosen by what decides the matter: drain, design, and repair item. Later executable-handler rulings add named outside-condition and whale paths for exceptional states. **Rejected:** one operator seat inside tillr for all of it | 2026-11-21, designer | [§4](#4-the-rules) | Built; refined by the current handler contract |
| D-OD2 | **Designer's decision; the owner may overturn it.** No rule counts or times, and no taker changes the bar. On eligible `no_change` workflows (`single-worker@v1` and `planned-build@v1` on HEAD, extended to `work-then-judge@v1` by [`D-JL43`](../reference/tillr-judge-and-lifecycle.md#D-JL43)), an independent verifier/judge may pass the finding that the repository needs no change. | 2026-11-21, designer; amended 2026-11-22, 2026-12-22 | [§4](#4-the-rules), [§5.3](#53-an-item-whose-fix-already-landed) | `single-worker@v1` / `planned-build@v1` built; `work-then-judge@v1` separately filed |
| D-OD3 | **Designer's decision; the owner may overturn it.** `definition` and tested `seat` obstacles on filed requests go to the existing design seat. Its answer can be recorded on the item, a split, an amendment/rewrite, or a contextualized owner `OQ-*` question. Settled-decision authority is enforced by the current conflict router. | 2026-11-21, designer | [§5.1](#51-a-hold-answered-with-a-technical-decision) | Built; see filed-request design-answer and seat-routing tests |
| D-OD4 | **Designer's decision; the owner may overturn it.** A reproducible repository-tool `tooling` obstacle files one deduplicated defect item and its waiters attach to it. [`D-ETO2`](./ephemeral-tooling-obstacle-routing.md#D-ETO2) narrows this for ad-hoc/ephemeral shell commands: return them to the worker with no defect or wait. | 2026-11-21, designer; narrowed 2026-12-18 | [§5.1](#51-a-hold-answered-with-a-technical-decision) | Built (`c45a66e1`, `4b8e467e`, plus repeat proof) |
| D-OD5 | **Designer's decision; the owner may overturn it.** Kind 2 belongs to the split design unchanged: the item stays open as a parent and a request is never narrowed by a taker | 2026-11-21, designer | [§5.2](#52-an-item-refused-on-unrelated-findings) | Built in the split path (`FileSplit`, closing checks) |
| D-OD6 | **Designer's decision; the owner may overturn it.** An item finishes without a landing only by a passing closing check (extended 2026-12-23 to allow a pre-dispatch trigger when [`D-PDR1`–`D-PDR5`](./pre-dispatch-already-resolved-check.md#6-decision-ledger) finds a mechanical lead). Proved fixers, eligible independently verified `no_change` findings, and read-only already-on-trunk claims use that bar; a pass closes an open `no_change` call without a hand action. **Rejected:** closing on a similar title, typed reason, or unjudged claim. | 2026-11-21, designer; amended 2026-11-22, 2026-12-22; extended 2026-12-23 | [§5.3](#53-an-item-whose-fix-already-landed) | `single-worker@v1` / `planned-build@v1` built; pre-dispatch trigger separately routed as `pdr1` |
| D-OD7 | **Designer's decision; the owner may overturn it.** Every fault reason declares a clearing fact. The drain ends facts that hold; item-definition faults go to design, routine machinery faults self-heal or file repair work, and exceptional machinery names the whale. [`D-OD14`](#D-OD14) and [`D-OD15`](#D-OD15) bound returning auto-clears; separately filed [`D-OD16`](#D-OD16) specifies the same bound for transaction-entry `SQLITE_BUSY`. Nobody closes/refiles to escape a fault. | 2026-11-21, designer; narrowed 2026-12-20, 2026-12-22, 2026-12-23 | [§5.4](#54-a-fault-cleared-and-an-item-whose-fault-returned) | Built for the original routes and D-OD14/D-OD15; D-OD16 separately filed |
| D-OD8 | **Designer's decision, amended from an operator request; the owner may overturn it.** Invariant findings wait one pass when loop-cleared, file repair work only for persistent tillr-code defects in a tillr-source repository, and otherwise emit deduplicated alerts with remedy commands and zero repair edges. Startup repair of drain-owned dead holders follows the separately settled [OQ-OD1](#OQ-OD1). | 2026-11-21, designer; amended 2026-12-01 | [§5.5](#55-a-stuck-state-cleared-by-hand), [§12](#12-the-build-in-slices-that-each-land-alone) | Built (`1681b6f6`, `be519c6c`, startup repair and watch rule) |
| D-OD9 | **Designer's decision; the owner may overturn it.** An item is dispatched ahead of everything that waits on it and inherits their express standing; the stored order is not rewritten. No seat reorders the queue | 2026-11-21, designer | [§5.6](#56-a-blocking-defect-moved-to-the-front) | Built (`e3b6bede`, `internal/dispatchorder`) |
| D-OD10 | **Designer's decision; the owner may overturn it.** Each source of ready work files its own. When none remains, the owner-selected behavior is to idle and report open blockers. | 2026-11-21, designer | [§5.7](#57-ready-work-filed-when-no-item-waited-for-a-lane) | Built (`d11a9cb7`) |
| D-OD11 | **Designer's decision; the owner may overturn it.** The owner keeps genuine product/policy/risk/spending/access/irreversible decisions; no routine hold reserves a decision for the operator. The later no-owner-hold ruling makes owner questions contextualized `OQ-*` entries. | 2026-11-21, designer; reconciled 2026-12-19 | [§6](#6-what-is-the-owners), [§7](#7-what-the-operator-still-does) | Built by executable handlers and `operator_next` removal |
| D-OD12 | **Designer's decision; the owner may overturn it.** The build is thirteen independent slices: record first, then each taker. | 2026-11-21, designer | [§12](#12-the-build-in-slices-that-each-land-alone) | All slices built; the companion plan is `BUILT` |
| D-OD13 | **Designer's decision, from an operator request.** Retain structured `OBSTACLE: access` with `MISSING` and `EVIDENCE`, but do not spend a design run merely to repeat missing host access. The 2026-12-19 standing no-owner-hold settlement supersedes the original direct `owner` hold: route external conditions to drain/outside-condition/whale handling and use `OQ-*` only for a genuine policy or spending decision. Narrowed by [`D-OD18`](#D-OD18): a path on the lane deny list is missing access too. | 2026-11-30, designer; reconciled 2026-12-19; narrowed 2026-12-23 | [§6.1](#61-reporting-a-wait-on-access-outside-the-repository-d-od13) | Protocol built; direct owner-hold route retired |
| <a id="D-OD14"></a><a id="OQ-OD4"></a>D-OD14 | **Designer's decision, from an operator request.** Supersedes placeholder [`OQ-OD4`](#OQ-OD4): missing-worktree preservation clears once for each effective run, marks the clear, and leaves a returning fault on its executable handler instead of looping. `D-OD14` narrows `D-OD7` for this bounded recovery. **Rejected:** holding on first sight, recreating the worktree, or unbounded auto-clear. | 2026-12-20, designer; reconciled 2026-12-22 | [§5.4](#54-a-fault-cleared-and-an-item-whose-fault-returned) | Built in `releaseMissingWorktreePreserveFaults` and its tests |
| <a id="D-OD15"></a>D-OD15 | **Designer's decision, from an operator request.** Keep stale `item_base_sha` verification strict. Recover a clean no-candidate lane by retaining earlier pins, resetting metadata and worktree to trunk tip, and retiring it unjudged; preserve dirty/unlanded work and hold once with an actionable `ReasonStaleBase`; auto-clear pre-fix stale-base settlement faults at most once per effective run. **Rejected:** relaxing verification, clobbering pins, snapshotting stale `HEAD`, auto-landing, or unbounded retry. | 2026-12-22, designer, from an operator request | [§5.4](#54-a-fault-cleared-and-an-item-whose-fault-returned) | Built in stale-base settlement recovery and regression tests |
| <a id="D-OD16"></a>D-OD16 | **Designer's decision, from an operator request; the owner may overturn it.** Recover transaction-entry `SQLITE_BUSY` `ReasonLandHarnessError` holds without violating [Landing Principle 11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) or [`D-FD1`](./tillr-failure-diagnosis.md#D-FD1): (1) map unwrapped `store.IsBusy(err)` in `tools/tillr-land/land/errors.go` `ExitCode` to `record.ExitExternal` (exit `4`) without lengthening `DefaultBusyTimeout`, changing `(*Store).writeTx` retries, or weakening `claimLanding`/`recordPublished` atomicity; (2) keep `(*Loop).landCandidate` recording `ReasonLandHarnessError` (after `finalLandedReceipt`) with candidate, pins, and `Gated=true` preserved, and forbid timed sleep/backoff retry loops in `ProcessSteps.Land` (and new domain `.go` files directly in `tools/tillr-drain/drain/` per `TestArchitecture`); (3) add `releaseLandEntryBusyFaults` after `reconcileLandedItems` in `reconcileBeforeAdmission` and `passMode` to select active `ReasonLandHarnessError` faults whose detail names `"beginning the write transaction"` and satisfies `isStoreBusyDetail` (matching both exit `4` and pre-fix exit `5` details) on non-terminal unlanded items with unfinished candidate pending work, verify SQLite write-lock acquirability by committing inside `st.WriteTx`, clear each eligible fault at most once per effective run via `clearItemFaultWith` (`auto_clear: "land-entry-store-busy"`, `effective_run_id`, `effective_lane_id`, checked with `autoClearEffective`/`autoClearRecorded`), call `releaseInactiveExaminationTx`, and wake the land coordinator (`signalLandWake`) so the preserved gated candidate lands without re-gating or rebuilding; (4) refuse a second automatic clear for the same effective run so persistent/returning contention stays held as `ReasonLandHarnessError` on its declared mover. Narrows `D-OD7` until Slice 8 is built. **Rejected:** in-process timed retry loop with doubling sleeps, lengthening busy timeouts, unbounded per-pass fault clearing, and suppressing first-failure fault recording | 2026-12-23, designer, from an operator request | [§5.4](#54-a-fault-cleared-and-an-item-whose-fault-returned) | none (filed request) |
| <a id="D-OD17"></a>D-OD17 | **Historical designer's decision, from an operator request; superseded as a mechanism.** The initial pre-dispatch stale-work extension established the key guard: mechanical subject matches are leads only and every close requires the `D-OD6` read-only closing check. [`D-PDR1`–`D-PDR5`](./pre-dispatch-already-resolved-check.md#6-decision-ledger) now own the routed implementation, replacing the pre-filing timestamp cutoff with the full bounded ancestor window, adding verified `Resolves via:` / `Closes via:` leads, recording the verified trunk tip, and binding repeat suppression to `head_sha`. | 2026-12-23, designer, from an operator request; superseded 2026-12-23 | [§5.3](#53-an-item-whose-fix-already-landed), [pre-dispatch design](./pre-dispatch-already-resolved-check.md) | Superseded; implementation routed as `pdr1` |
| <a id="D-OD18"></a>D-OD18 | **Designer's decision, from an operator request; not an owner ruling, and the owner may overturn it.** `OBSTACLE: access` covers access the lane lacks wherever the missing thing is: a path the lane deny list keeps from every lane, a tool the lane lacks, or host access. The first report holds the item for the whale with the missing thing and the next step, and dispatches no design run. Denied paths are matched against `config/tillr/deny-list.json`; other in-repository paths and gate checks still return to the worker. **Rejected:** a new `capability` kind, matching `.tillr/` in `definition` evidence, and letting lanes read denied paths. | 2026-12-23, designer, from an operator request | [§6.2](#62-reporting-a-path-the-lane-may-not-read-or-a-tool-the-lane-lacks-d-od18) | Separately filed; not built |
| <a id="D-OD19"></a>D-OD19 | **Designer's decision, from an operator request; not an owner ruling, and the owner may overturn it.** An `item_base_sha` on `HEAD` and on trunk settles against its `rebased-base.json` receipt by ancestry. Behind the effective base: settle forward, without requiring it to be behind the staged base. Ahead: remove the obsolete receipt and keep the recorded bases. Diverged across a trunk merge: use the `D-OD15` clean recovery or its single preserved hold. Off trunk: refuse as today. Recorded lineage holds clear once for each run, and `KeepReason` does not change. **Rejected:** settling any trunk ancestor to the effective base, rebasing during settlement, clearing the hold alone, and releasing the lane in `KeepReason`. | 2026-12-23, designer, from an operator request | [Section 5.4](#54-a-fault-cleared-and-an-item-whose-fault-returned) | Separately filed; not built |
