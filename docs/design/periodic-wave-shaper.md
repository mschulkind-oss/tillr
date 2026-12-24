---
title: "One cheap periodic session can shape the next wave without ever holding it"
status: accepted
stage: DECIDED
updated: 2026-12-24
tags: [design, tillr, drain, scheduling, throughput, advisory]
summary: "A detached, periodic, read-only session looks at the next 20 to 30 runnable items and recent trunk history, then writes one strict JSON report of expiring hints: already_satisfied, path_hints, sequence_or_bundle and risk_tier. Hints only break ties or show advice. A missing, late, stale or malformed report leaves the drain exactly as it is today."
next: "Write the companion implementation plan against the current tree, starting with path_hints because its consumer, fp-2 soft disjoint dispatch, already exists."
depends-on:
  - fast-path-landing-and-batch-code-audit.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# One cheap periodic session can shape the next wave without ever holding it

**Status:** 2026-12-24. Nothing built: `rg -n -i 'wave.?shap' tools config` returned no matches at `516004f5`, the commit every claim about the tree below was checked against.

> **In short.** The planner sees one item at a time and only the facts someone declared. One cheap session that reads the next 20 to 30 items together can spot work that is already done, files that will collide and items that belong together. Its answers are hints that expire. The drain never waits for them.

**Why it matters.** Soft disjoint dispatch can separate only items whose files it can predict. An item that names no file gets no protection from collisions, and nothing in the planner reads two items side by side.

**The shape.** A background actor in `tillr-drain` freezes a snapshot, runs one read-only session, validates its JSON and appends one event. The planner and `tillr-drain why` read the latest event.

**Cost.** At most one cheap session every 30 minutes, one new event kind, one config file and one extra touch-set source in the planner.

**Start at** [Section 4](#4-what-each-hint-may-do), which limits what a hint can change.

**Needs your ruling:** None. Seven designer's decisions, `D-WS1` through `D-WS7`, are recorded in the [Decision Ledger](#decision-ledger), and the owner may overturn any of them.

**Reads with:** [fast landing and code audits](./fast-path-landing-and-batch-code-audit.md) (`fp-2` soft disjoint dispatch and the `fp-4` actor this one copies), [already-resolved screening](./pre-dispatch-already-resolved-check.md) (the only path that may close finished work), [proportionate ceremony](./proportionate-ceremony-and-drain-velocity.md) (the tier names), and [the roadmap](../roadmap.md) (its place in Milestone 2).

---

## 1. Terms and principles

- **Drain:** the loop that plans, runs, gates and lands queued items.
- **Wave-shaper** *(coined here)*: the periodic session and the actor that runs it. It is not a scheduler, a judge or a queue item.
- **Snapshot** *(coined here)*: the frozen input for one session: a trunk commit, a list of items and a list of recent commits.
- **Hint** *(coined here)*: one expiring suggestion about one item. It is never a fact, a hold or a dependency.
- **Touch-set:** the files the planner predicts an item will change, as defined in [soft file-disjoint scheduling](./fast-path-landing-and-batch-code-audit.md#31-predict-one-durable-touch-set).
- **Runnable:** ready to start now, with no dependency, wait, fault, obstacle or scope hold.

Three principles decide everything below:

- **P1. No hints means today's behavior.** Deleting every hint must leave a drain that plans exactly as it does without this feature.
- **P2. A hint may reorder equals, never remove one.** It can choose between ready peers of the same priority class. It cannot stop an item from taking a free slot.
- **P3. A hint is not evidence.** Closing an item, skipping a check or lowering review needs proof from the path that already owns that decision.

## 2. When it runs

The actor follows the `fp-4` code-audit pattern in [`code_audit.go`](../../tools/tillr-drain/internal/auditsched/code_audit.go): its own goroutine, its own reserved lane outside the agent pools, a read-only session and a report file. One pure function decides whether a run is due. The actor performs the effects.

A run is due when **all** of these hold:

1. At least **30 minutes** have passed since the last attempt ended.
2. At least **5** items are runnable. Below that, queue order is good enough.
3. The snapshot differs from the last successful one: the trunk moved, or the selected items or their text changed.
4. No wave-shaper session is alive, including one that outlived an earlier loop.
5. The `scout` seat maps to a backend that is open and has at least **two** free slots, so the session leaves one for a worker.

**A worker always wins the slot.** If a later pass would hold an item only because that backend is full, the drain stops the wave-shaper session and gives the slot to the item.

After a failed attempt the wait doubles, up to **4 hours**. A success resets it to 30 minutes. A session the drain stopped to free a slot is not a failure.

The feature is on when `config/tillr/wave-shaper.json` exists and off when it does not. It sits outside `config/tillr/loops/` because files there declare audit cycles that must be verified and closed. A wave-shaper run owes nobody a verified close.

| Setting | Default |
| :--- | :--- |
| `interval` | 30 minutes |
| `min_items` / `max_items` | 5 / 30 items |
| `commit_window` | 50 first-parent trunk commits |
| `hint_ttl` | 2 hours |
| `wall_budget` | 45 minutes, the floor set by [the timeout ruling](../reference/operating-rulings.md#04-no-arbitrary-short-timeouts) |

An invalid config file turns the feature off and reports the parse error. It never stops the loop.

## 3. What goes in and what comes out

### 3.1 The snapshot

The drain writes the inputs before the session starts, so the session needs no store access:

- the trunk commit;
- the first 30 runnable items in queue order, or all of them if there are fewer, each with its ID, title, request text, criteria and any predicted files;
- the running items and their predicted files, as context only;
- the last 50 trunk commits, each with its message and changed file names.

Each item carries a fingerprint of its title, request text and criteria. An edit to any of those makes that item's hints stale.

### 3.2 The report

The session writes one JSON document and nothing else counts. Prose in the transcript is ignored.

```json
{
  "snapshot_id": "ws-20261224T190000Z",
  "hints": [
    {"item_id": "item-a", "kind": "already_satisfied", "commits": ["<full sha>"], "reason": "one line"},
    {"item_id": "item-b", "kind": "path_hints", "paths": ["tools/tillr-view/waiting.go"], "reason": "one line"},
    {"item_id": "item-c", "kind": "sequence_or_bundle", "relation": "after", "items": ["item-b"], "reason": "one line"},
    {"item_id": "item-d", "kind": "risk_tier", "tier": "fast", "reason": "one line"}
  ]
}
```

An empty `hints` list is a valid, successful answer.

**Shape errors reject the whole report.** These are an unknown field or kind, a missing field, a second JSON document, a wrong `snapshot_id`, two hints of one kind for one item, or a file over 64 KiB. The drain does not repair or partly accept a malformed report.

**Content errors drop one hint.** The drain counts each dropped hint by reason:

| Hint | Dropped when |
| :--- | :--- |
| Any | The item is not one of the snapshot's selected runnable items, or `reason` is empty or over 200 characters |
| `already_satisfied` | It names no commit, more than 3, or one outside the supplied commit window |
| `path_hints` | Any path is absolute, a directory, a glob or outside the repository, or there are more than 20 |
| `sequence_or_bundle` | It names itself or an unknown item, `after` does not name exactly one item, `bundle` names none or more than 4, or the `after` hints form a cycle (every hint in the cycle is dropped) |
| `risk_tier` | The tier is not `fast`, `standard` or `design` |

A path need not exist yet, because an item may create a file.

### 3.3 Storage and expiry

The drain loop is the only writer. It appends one `drain.wave-shaped` event per attempt with the snapshot ID, trunk commit, outcome, accepted hints, dropped counts and expiry time. The session cannot write to the store. No table or migration is needed, and an existing store simply has no such event.

Readers use only the latest **successful** event, so a failed attempt leaves earlier hints to expire on their own clock. A new success replaces the whole set. There is no merging.

A hint is ignored as soon as any of these is true:

- two hours have passed since its snapshot was taken;
- the item has started a run, left the ready state or changed its fingerprint;
- for `already_satisfied`, a named commit is no longer on the trunk;
- for `sequence_or_bundle`, another named item has finished or changed its fingerprint.

## 4. What each hint may do

| Hint | Used by | Allowed effect | Never |
| :--- | :--- | :--- | :--- |
| `path_hints` | `fp-2` soft disjoint dispatch | Supplies a touch-set when no declared or inferred source names a file | Overrides another source, claims a file as a lock or narrows what a worker may edit |
| `already_satisfied` | The already-resolved evidence scout | Puts the item and its commits at the front of the scout's list | Closes the item, or starts or delays a check on the dispatch path |
| `sequence_or_bundle` with `after` | Planner tie-break | When both items are ready peers in one pass, the named predecessor is offered the slot first | Writes a dependency, or holds the second item when the first cannot start |
| `sequence_or_bundle` with `bundle` | `tillr-drain why` | Shows that the items look like one change | Merges items or edits their criteria |
| `risk_tier` | `tillr-drain why` | Shows the suggested tier beside the current one | Sets an item's tier, workflow, gate or review |

**`path_hints` is the main payoff.** `softDisjoint.predict` in [`soft_disjoint.go`](../../tools/tillr-drain/internal/planner/soft_disjoint.go) tries five sources and then answers `unknown`. The hint becomes the last source before `unknown`, recorded as `wave-hint` with `inferred` confidence. The existing rule still applies: if no disjoint peer is ready, the overlapping item is dispatched anyway.

**Dispatch does not wait for `already_satisfied`.** If an item reaches a free slot before the scout has checked it, it runs. The scout may settle an item only through the independent closing check in [already-resolved screening](./pre-dispatch-already-resolved-check.md#3-mandatory-read-only-closing-check-and-truthful-trunk-tip-settlement-d-pdr3). Until the scout exists, this hint is display only.

**`risk_tier` stays advice.** [Proportionate ceremony](./proportionate-ceremony-and-drain-velocity.md#1-thesis-and-governing-principles) rejects a model that picks the tier before each build. This session runs beside the queue rather than in front of an item, and its tier has no authority, so that principle holds.

Hint text never enters a worker's brief. Item text is untrusted input to the session, and this keeps one item's wording from steering another item's worker.

## 5. When something goes wrong

Every row ends in ordinary dispatch.

| Case | What the drain does |
| :--- | :--- |
| No `scout` backend, backend shut or too few free slots | Skips the run and records why in memory for status output |
| Session fails, times out or writes no report | Appends a failed event and backs off |
| Malformed report | Same, with the validation error |
| Trunk moves during the session | Keeps the report. Expiry rules remove what no longer applies |
| Items finish or change during the session | Drops hints for those items |
| Loop restarts during the session | Waits for the old session to end, discards its report and starts a fresh interval |
| Planner cannot read or decode the event | Plans with no hints |

**No alarm fires.** A missed run leaves nothing unproved and needs nobody to act, so [the alarm ruling](../reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm) rules one out. This is the deliberate difference from `fp-4`, whose failed audits leave commits unaudited. The wave-shaper therefore also drops that actor's cycle reservation, report recovery and item filing.

The planner reads the event once per pass, in the read it already makes. It runs no model, Git command or file read on behalf of a hint.

## 6. What done looks like

1. With the config file absent, the planner's decisions match those of a build without the feature on the same store.
2. With a valid report, two ready items that share a hinted file are not started together while a disjoint peer is ready. With no such peer, both start.
3. Killing the session, corrupting its report or letting every hint expire changes no item's state and holds no item.
4. `tillr-drain why <item>` shows each live hint, its reason, its age and whether it affected the last decision.
5. Status output shows the last attempt's time, outcome, and accepted and dropped counts, or the reason no run is due.

**Each kind has to earn its place.** After an item lands, compare its `path_hints` with the files it changed. When the evidence scout runs, record whether it confirmed `already_satisfied`. Once 50 hints of a kind have been scored, remove that kind if fewer than half were right. For `sequence_or_bundle` and `risk_tier`, which have no automatic score, a person reviews 50 of them against the same bar.

## 7. Alternatives considered

- **Ask a model about each item before dispatch.** Rejected. It adds a wait and a cost to every item, and still cannot compare items.
- **Let hints write dependencies or holds.** Rejected. A wrong guess would strand work until someone cleared it.
- **Run it as a queue item.** Rejected. It would take a worker's place in the queue it is meant to speed up.
- **Reuse audit cycles as `fp-4` does.** Rejected. An unclosed cycle asks for a response, and a missed hint batch needs none.
- **Run after every landing.** Rejected. A busy drain would start sessions faster than hints could be used.

## 8. Non-goals

- Changing queue rank, priority classes or lane counts.
- Splitting, merging, filing or closing items.
- Replacing the already-resolved screen, the code audit or the run-efficiency audit.
- Reading worker transcripts or store history beyond the snapshot.

## Decision Ledger

The request for this document fixed the outline: one detached periodic actor in the `fp-4` pattern, 20 to 30 items plus recent history as input, strict JSON output, the four hint kinds, expiry and strict fail-open behavior. The rows below are designer's decisions, dated 2026-12-24, that fill in the rest.

| ID | Designer's decision | Where |
| :--- | :--- | :--- |
| <a id="D-WS1"></a>`D-WS1` | Run at most every 30 minutes, only with 5 or more runnable items and a changed snapshot, and back off to 4 hours on failure | [Section 2](#2-when-it-runs) |
| <a id="D-WS2"></a>`D-WS2` | Leave a free backend slot at start and yield the session's slot when a worker needs it | [Section 2](#2-when-it-runs) |
| <a id="D-WS3"></a>`D-WS3` | Reject a malformed report whole, and drop single hints whose content does not check out | [Section 3.2](#32-the-report) |
| <a id="D-WS4"></a>`D-WS4` | Store hints in one event per attempt, with the loop as sole writer, a 2-hour life and no table | [Section 3.3](#33-storage-and-expiry) |
| <a id="D-WS5"></a>`D-WS5` | Let only `path_hints` and `after` influence dispatch, and only between ready peers | [Section 4](#4-what-each-hint-may-do) |
| <a id="D-WS6"></a>`D-WS6` | Raise no alarm and keep no audit cycle for a failed run | [Section 5](#5-when-something-goes-wrong) |
| <a id="D-WS7"></a>`D-WS7` | Remove a hint kind that is right less than half the time over 50 scored hints | [Section 6](#6-what-done-looks-like) |
