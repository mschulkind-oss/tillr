---
title: "Add live hold reasons beside statusline queue counts"
status: accepted
stage: DECIDED
stage-since: 2026-12-25
updated: 2026-12-25
planning-actions: none
tags:
  - tillr
  - tillr-view
  - tillr-drain
  - statusline
  - readiness
  - queue
  - design
summary: "Exposes live runnable supply, held counts, and grouped planner hold reasons beside queue inventory in tillr-view statusline text and --json by extending the contracted tools/tillr-drain/readiness and holdrules packages (item-scoped indexed dispatches reads plus pure queue classification and circuit-breaker detail labeling) and reading owner-only criteria for all queued items, without duplicating planner rules, changing starvation alerts, weakening any hold, scanning unindexed runs history, or changing dispatch, token ceilings, retry authorizations, session policy, or ordinary/express accounting. Section 3.3 then replaces the word held in the rendered text with five queue buckets (ready, waiting, deferred, needs-owner, faulted) and labels capacity as lanes and express. Section 3.4 counts every active lane pool (ordinary, express, triage and examinations) and gives each pool a glyph in the Pi footer. Both sections are decided and not built."
depends-on:
  - landing-principles.md
  - tillr-utility-contracts/tillr-view.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Add live hold reasons beside statusline queue counts

**Status:** 2026-12-25. Built: `tools/tillr-drain/readiness/queue.go`, `holdrules.BaseReason`, and `tools/tillr-view/statusline_queue.go`. Not built: the five queue buckets and the `lanes`/`express` labels in [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6). Also not built: the lane pool counts and glyphs in [Section 3.4](#34-lane-pool-counts-and-glyphs-d-slh7). A filed request carries each build, so this document sets `planning-actions: none` and no plan task is owed. After both builds land, the `design` seat sets `stage: BUILT` and removes `planning-actions`. [Section 1](#1-diagnosis-on-20dbf2abccf35498371be25666e70e1df488079a) describes the tree before the change. Ground truth verified on `20dbf2abccf35498371be25666e70e1df488079a` (the lane base, which is an ancestor of this design settlement) by inspecting `tools/tillr-view/statusline.go`, `tools/tillr-view/statusline_test.go`, `tools/tillr-drain/readiness/readiness.go`, `tools/tillr-drain/readiness/holds.go`, `tools/tillr-drain/holdrules/holdrules.go`, `tools/tillr-drain/ownercriteria/criteria.go`, `tools/tillr-drain/internal/runhistory/repeated_ending.go`, `tools/tillr-drain/internal/cutoffsplit/cutoffsplit.go`, `tools/tillr-item/schema/schema.go`, and `yolo-packs/tillr/files/extensions/tillr-status.ts`.

**Design settlement:** The first pass settled at `status: accepted`, `stage: DECIDED` with zero unanswered question directives under [Operating ruling 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents). The [companion build plan](./statusline-queue-hold-reasons-plan.md) is accepted at the same stage with `planning-actions: none` and defines two sequential single-module build slices (`slh1` in `tools/tillr-drain`, `slh2` in `tools/tillr-view`).

> **In short.** `tillr-view statusline` currently reports edge-unblocked `in-queue` inventory (`2 queued`) without consulting recorded planner holds or unanswered owner-only criteria — making a queue whose items are all held at the 15M generation token ceiling look like runnable supply. Routing compact queue classification through the established `tillr-drain/readiness`, `tillr-drain/holdrules`, and `tillr-drain/ownercriteria` contracts keeps queue inventory and existing starvation-alert behavior compatible while surfacing exact runnable supply, held counts, and grouped hold reasons (including generation token-budget holds) in both text and structured JSON using only bounded indexed reads.

**Why it matters.** Consumer report Flapboard `TILLR-489` (`c2`) observed `tillr-view statusline` showing two queued items with zero active reservations and zero runnable work while both items were legitimately held above the `15_000_000`-token per-generation ceiling (`retry-circuit-breaker`). Hiding active holds behind a bare `2 queued` count violates [Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) (*"A surface that hides parked work is a false report"*) and tempts operators to treat valid budget holds as a drain capacity leak.

**The shape.** One pure base-reason helper in [`tools/tillr-drain/holdrules`](../../tools/tillr-drain/holdrules/holdrules.go), one item-scoped indexed decision reader and pure queue-readiness classifier in [`tools/tillr-drain/readiness`](../../tools/tillr-drain/readiness/holds.go), and additive queue-hold fields plus compact text formatting in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go) (paired with the existing indexed `ownercriteria.ReadOwnerCriteriaForItems` reader) — pinned on both sides of the utility boundary in `tools/tillr-drain/contract/` and `tools/tillr-view/contract/expects`.

**Cost.** This paragraph describes the first build; [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) also edits `tillr-status.ts`. Adds two bounded indexed lookups inside `readStatusline`'s existing read-only transaction when `Queued > 0` (`dispatches` via `dispatches_item (item_id)` and `item_criteria` via `PRIMARY KEY (item_id, criterion_id)`, both in 400-ID chunks and issuing zero SQL queries when `Queued == 0`), plus three additive JSON fields on `statuslinePayload` (`runnable_queued`, `held_queued`, `queue_holds`). Zero changes to existing `starvation` alert policy, ANSI styling rules, dispatch, token ceilings, retry authorizations, session policy, ordinary/express lane accounting, or `yolo-packs/tillr/files/extensions/tillr-status.ts`.

**Start at [Section 2](#2-drain-readiness-contract-for-queue-hold-classification-d-slh1-d-slh2)** — the contracted drain reader and pure classifier that keep planner rules out of `tillr-view`.

**Needs your ruling:** None. All decisions in [Section 6](#6-decision-ledger) are **designer's decisions** (synthesized from the filed operator request under [Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report), [Utility Contracts](./tillr-utility-contracts.md#1-the-ruling), and [Operating ruling 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)); none is presented as an owner ruling, and the owner may overturn any of them.

**Reads with:** [`statusline-queue-hold-reasons-plan.md`](./statusline-queue-hold-reasons-plan.md) (the two-slice companion build plan: `slh1` in `tools/tillr-drain`, `slh2` in `tools/tillr-view`), [`landing-principles.md`](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) (governing visibility principle), [`tillr-utility-contracts/tillr-view.md`](./tillr-utility-contracts/tillr-view.md) (`tillr-drain` -> `tillr-view` contract rules), and [Roadmap](../roadmap.md#milestone-2-active-consumer-bugs-and-unattended-drain-polish) (Milestone 2 routing).

---

## 1. Diagnosis on `20dbf2abccf35498371be25666e70e1df488079a`

Inspecting the live tree establishes four concrete facts behind the `TILLR-489` (`c2`) omission:

1. **Generation token-budget holds are recorded in `dispatches` under `retry-circuit-breaker`.**
   - In [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go), `DefaultCircuitBreakerMaxTokens` is `15_000_000`. When an item's current generation exceeds the token ceiling (with no valid superseding retry authorization), `planner.decide` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) emits a `hold` decision with `CircuitBreakerState.Reason()` (for example: `retry-circuit-breaker: 0 failed attempts, 15400000 tokens in generation (ceiling: 4 attempts / 15000000 tokens)`), and `writeHolds` in [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) persists it to `dispatches` (`CREATE INDEX IF NOT EXISTS dispatches_item ON dispatches (item_id)` in [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go)) while `items.state` stays `in-queue`.
   - Other planner holds on `in-queue` items (`intake-source-paused`, `held behind milestone cutoff`, `question-open`, `obstacle-*`, `condition-wait`, `not-due`, `retry-judged`, `retry-unjudged`, `diagnosis-ticket-held`, `trunk-broken`, `backend-closed`, `backend-window`, `workflow-size-budget`) follow the same durable `dispatches` pattern and are already cataloged in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go).
   - Unanswered owner-only criteria (`item_criteria` where `claim_class = 'owner-only' AND state <> 'done'`, indexed by `PRIMARY KEY (item_id, criterion_id)` in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go)) are read directly from current criterion state via [`ownercriteria.ReadOwnerCriteriaForItems`](../../tools/tillr-drain/ownercriteria/criteria.go) in both `planner` (`hydrateItemRows`) and `tillr-view` (`serveread.go`), so an item with an unanswered owner-only criterion is held even before a planner pass writes `owner-only-owed` to `dispatches`, and a human verdict lifts a stale `owner-only-owed` hold immediately.
2. **`countStatuslineQueue` ignores planner holds and owner-only criteria completely.**
   - In [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go), `countStatuslineQueue` classifies open items solely by `items.state` (`blocked` vs `in-queue` minus `activeItems`) and unsatisfied `item_edges` (`readBlockedInQueueItems`), plus `statuslineMilestoneCutoffHolds` when a milestone cutoff is active. It never reads `dispatches`, `tools/tillr-drain/readiness`, or `tools/tillr-drain/ownercriteria`.
   - As a result, two `in-queue` items held above the 15M token ceiling render identically to two runnable items: `tillr 0/2 lanes · 2 queued`.
3. **`readStatusline` keeps `starvation` scoped to cutoff telemetry and blocked-only queues.**
   - In `readStatusline` ([`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go)), when `loopActive && noLiveWork && out.Queued+out.Blocked > 0`:
     - If `cutoff != nil`, it reads planner telemetry (`drain.cutoff-stalled`) via `readStatuslineCutoffStarvation`.
     - If `cutoff == nil`, it sets `out.Starvation` only under `else if out.Queued == 0` (`&statuslineStarvation{StuckHeld: out.Blocked}`).
   - Keeping that existing `starvation` alert policy untouched matches `TILLR-489` (`c2`): valid token-budget holds should be explained beside queue inventory (`2 queued (0 runnable, 2 held: 2 token-budget)`) rather than treated as a starvation or capacity-leak alert.
4. **Why `statusline` must read `dispatches` via `readiness` (and `item_criteria` via `ownercriteria`) instead of recomputing `ReadCircuitBreakerStatesForItems`.**
   - `statusline` guarantees bounded indexed queries with no full-table scans (package doc of [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go)).
   - Inspecting `tools/tillr-run/schema/ddl/ddl.go` and `tools/tillr-drain/internal/runhistory/repeated_ending.go` (`ReadCircuitBreakerStatesForItems`) shows that `runs` has no `item_id` index and `ReadCircuitBreakerStatesForItems` executes a `json_extract(payload, '$.item_id')` query over `events`, while also importing `tillr-item/item` and `tillr-run/run`.
   - By contrast, `dispatches` is indexed on `item_id` (`dispatches_item`) and `item_criteria` has `PRIMARY KEY (item_id, criterion_id)`. Reading them via contracted `tools/tillr-drain/readiness` and `tools/tillr-drain/ownercriteria` keeps `statusline` strictly `O(queued_items)` using indexed 400-ID chunked lookups without duplicating planner breaker rules or importing `drain` (`D-GR47`).
   - Also verified: `formatStatuslineWidget` in [`yolo-packs/tillr/files/extensions/tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts) splits `payload.text` on `" · "` directly and does not rebuild the queue segment from `queued`/`blocked`, so updating `statusline.go` automatically surfaces live hold reasons in the Pi footer without changing `tillr-status.ts`. That held for the first build only: the segment order and colors in that file match on the old words, so [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) changes them.

---

## 2. Drain readiness contract for queue hold classification (`D-SLH1`, `D-SLH2`)

All hold-reason parsing, capacity-wait exclusion, owner-only readiness alignment, and breaker sub-classification live inside `tools/tillr-drain` (preserving [Utility Contracts P1–P6](./tillr-utility-contracts.md#4-the-six-rules) and `D-GR47` leaf-package isolation: neither `holdrules` nor `readiness` imports `tools/tillr-drain/drain`).

### 2.1 Single canonical base-reason extractor in `holdrules` (`D-SLH1`)

In [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), add `BaseReason(reason string) string` sharing one internal resolution table with `For(reason string) Rule` so prefix rules can never drift:

- For any reason matching a known prefix or exact key in `holdrules.Rules` (such as `"held behind milestone cutoff v0.9"` -> `"held behind milestone cutoff"`, `"retry-circuit-breaker: 0 failed attempts, 16000000 tokens ..."` -> `"retry-circuit-breaker"`, `"intake-source-paused: generated"` -> `"intake-source-paused"`, `"staging-failed: lane-1"` -> `"staging-failed"`, `"seat-degraded: seat build ..."` -> `"seat-degraded"`), `BaseReason` returns that exact canonical key from `holdrules.Rules`.
- For an unrecognized non-empty reason (where `For` returns `Unknown`), `BaseReason` returns `strings.TrimSpace(reason)`. For an empty/whitespace-only reason, `BaseReason` returns `""`.
- Register `BaseReason` in `tools/tillr-drain/contract/readers/holdrules.txt` (pinned by `tools/tillr-drain/contract_test.go`).

### 2.2 Item-scoped indexed decision reader and pure queue classifier in `readiness` (`D-SLH2`)

Add two contracted capabilities to [`tools/tillr-drain/readiness`](../../tools/tillr-drain/readiness/holds.go) (effectful read separated cleanly from pure classification):

1. **Effectful read — `ReadLatestDecisionsForItems(r *store.Reader, itemIDs []string) (map[string]ItemDecision, error)`:**
   - When `len(itemIDs) == 0`, returns an empty map and `nil` error with **zero SQL queries**.
   - Deduplicates non-empty `itemIDs` and queries `dispatches` in bounded chunks of `400` IDs (`WHERE d.item_id IN (...)`), hitting `dispatches_item (item_id)` directly instead of scanning all open items.
   - Applies the exact same optional-column existence checks (`pragma_table_info('dispatches')`) and audit-hold exclusion (`reason <> 'judge-grant-absent'` and excluding `trunk-foreign-identity` holds) as `ReadLatestDecisions`, returning the latest `(dispatched_at DESC, decision_id DESC)` decision per item.
   - Treats missing `dispatches` table (`IsMissingTable(err)`) as an empty map with `nil` error; propagates all real SQLite I/O or schema-read errors.

2. **Pure classification — `ClassifyQueue(items []QueueItem, decisions map[string]ItemDecision) QueueSummary`:**
   - Input types:
     - `QueueItem`: `{ ItemID string; BehindCutoff bool; OwnerOwed bool }` — represents one non-running, edge-unblocked `in-queue` item (an element of queue inventory), with `OwnerOwed` populated directly from current `item_criteria` state via `ownercriteria.ReadOwnerCriteriaForItems`.
     - `QueueHoldSummary`: `{ Reason string; Kind string; Label string; Class string; Count int }`.
     - `QueueSummary`: `{ Total int; Runnable int; Held int; Holds []QueueHoldSummary }`.
   - **Per-item classification precedence (pure, deterministic, matching `planner.decide`, `ResolveHold`, and `cutoffsplit.Classify`):**
     1. **Cutoff membership (`it.BehindCutoff == true`):** Classified as **Held** under canonical reason `"held behind milestone cutoff"`, `Kind: ""`, `Label: "milestone-cutoff"`, `Class: holdrules.For("held behind milestone cutoff").Class` (`"parked"`). Cutoff membership wins over any competing recorded hold reason (matching `cutoffsplit.Classify` in [`tools/tillr-drain/internal/cutoffsplit/cutoffsplit.go`](../../tools/tillr-drain/internal/cutoffsplit/cutoffsplit.go)).
     2. **Recorded planner hold (`d, ok := decisions[it.ItemID]` with `d.Action == "hold"`):**
        - **Lifted `owner-only-owed`:** If `d.Reason == "owner-only-owed" && !it.OwnerOwed`, treat the stale hold as cleared (same rule as `ResolveHold` in [`tools/tillr-drain/readiness/holds.go`](../../tools/tillr-drain/readiness/holds.go)) and fall through to step 3 (so it classifies as **Runnable**).
        - Resolve `base := holdrules.BaseReason(d.Reason)` and `rule := holdrules.For(d.Reason)`.
        - **Ready/moving classes or live capacity waits:** If `rule.Class == "ready"` or `rule.Class == "moving"`, or if `base` is `"agent-limit"` or `"no-lane"` (the two live capacity-wait reasons recognized by `cutoffsplit.Classify`), treat the recorded decision as non-blocking and fall through to step 3 (so an item with no `OwnerOwed` classifies as **Runnable**, while an item that has acquired an unanswered owner-only criterion still classifies as **Held** under `"owner-only-owed"`). The historical `"capacity"` rule is not named as a live planner capacity wait: it remains an active hold unless the recorded reason is one of the two reasons the planner currently emits.
        - **Active blocking hold:** Otherwise classify as **Held**:
          - `Reason`: `base` (or `"unknown"` if `base == ""`).
          - `Kind`: when `base == "retry-circuit-breaker"`, determined by pure `ClassifyCircuitBreakerKind(d.Reason)`:
            - Parse `<failed> failed attempts, <tokens> tokens in generation (ceiling: <maxAttempts> attempts / <maxTokens> tokens)` when present (`tokenTripped = maxTokens > 0 && tokens >= maxTokens`, `attemptTripped = maxAttempts > 0 && failed >= maxAttempts`).
            - Precedence:
              1. `tokenTripped && attemptTripped` -> `"attempts+token-budget"`
              2. `tokenTripped` -> `"token-budget"`
              3. `attemptTripped` -> `"failed-attempts"`
              4. contains `"design-churn:"` -> `"design-churn"`
              5. contains `"ping-pong cycles"` -> `"ping-pong"`
              6. contains `"non-converging attempts"` -> `"non-converging"`
              7. otherwise (bare `"retry-circuit-breaker"` or unrecognized detail) -> `""`.
            - For all non-breaker reasons, `Kind = ""`.
          - `Label`: deterministic compact token via `QueueHoldLabel(reason, kind)`:
            - `reason == "held behind milestone cutoff"` -> `"milestone-cutoff"`
            - `reason == "retry-circuit-breaker" && kind != ""` -> `kind` (for example `"token-budget"`)
            - otherwise -> `reason`.
          - `Class`: `rule.Class`.
     3. **No active blocking hold from `dispatches` (missing decision, `d.Action != "hold"`, lifted `owner-only-owed`, ready/moving class, or capacity wait):**
        - If `it.OwnerOwed` is true, classify as **Held** under `Reason: "owner-only-owed"`, `Kind: ""`, `Label: "owner-only-owed"`, `Class: holdrules.For("owner-only-owed").Class` (`"needs you"`).
        - Otherwise classify as **Runnable**.
   - **Aggregation & ordering invariants:**
     - `Total == len(items)` and **`Runnable + Held == Total`** unconditionally.
     - Group held items by `(Reason, Kind, Label, Class)` and sort `Holds` deterministically by **`Count` DESC, `Label` ASC, `Reason` ASC, `Kind` ASC**.
     - `sum(h.Count for h in Holds) == Held` unconditionally (`Holds` is `nil`/empty iff `Held == 0`).
   - **Contract pinning:**
     - Export `QueueItem`, `QueueHoldSummary`, `QueueSummary`, `ReadLatestDecisionsForItems`, `ClassifyQueue`, and `ClassifyCircuitBreakerKind` in `tools/tillr-drain/contract/readers/readiness.txt`.
     - Add contract examples to `tools/tillr-drain/contract/readiness/holds.json` covering generation token-budget breaker hold, failed-attempts breaker hold, `intake-source-paused`, `held behind milestone cutoff`, capacity wait (`agent-limit`), unanswered `owner-only-owed` with no recorded decision, stale `owner-only-owed` lifted when `!OwnerOwed`, and mixed runnable/held queues.
     - Add a unit test inside `tools/tillr-drain` verifying `ClassifyCircuitBreakerKind` against live `runhistory.CircuitBreakerState.Reason()` outputs across every breaker trip mode so the formatter and classifier cannot drift.

---

## 3. `tillr-view statusline` JSON and compact text surface (`D-SLH3`, `D-SLH4`)

### 3.1 Additive JSON contract (`D-SLH3`)

In [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go), preserve every existing `statuslinePayload` field and its semantics (`queued`, `admitted_queued`, `blocked`, `starvation`, `running_lanes`, `target_lanes`, `express_running_lanes`, `express_target_lanes`, `lanes`, `text`) unchanged, and add three fields beside queue inventory:

```go
type statuslineQueueHold struct {
	Reason string `json:"reason"`
	Kind   string `json:"kind,omitempty"`
	Label  string `json:"label"`
	Class  string `json:"class"`
	Count  int    `json:"count"`
}
```

On `statuslinePayload`:

- `RunnableQueued int` (`json:"runnable_queued"`): exact count of queued items that are runnable (`summary.Runnable`).
- `HeldQueued int` (`json:"held_queued"`): exact count of queued items currently held (`summary.Held`).
- `QueueHolds []statuslineQueueHold` (`json:"queue_holds,omitempty"`): grouped hold breakdown (`summary.Holds`), omitted when `HeldQueued == 0`.

**Integration inside `readStatusline`'s single read-only transaction:**

1. `countStatuslineQueue` retains its exact existing inventory partitioning (`queued`, `admittedQueued`, `blocked`) and additionally returns the ordered slice of unblocked non-running queued items (each carrying `ItemID` and `BehindCutoff`).
2. When `len(queuedItems) > 0`, collect `queuedIDs` and run two bounded indexed reads inside the same `s.ReadTx`:
   - `decisions, err := readiness.ReadLatestDecisionsForItems(r, queuedIDs)` (indexed via `dispatches_item`, 400-ID chunks, tolerates missing `dispatches`).
   - `owed, err := ownercriteria.ReadOwnerCriteriaForItems(r, queuedIDs)` (already contracted in `tools/tillr-view/contract/expects`, indexed via `item_criteria` `PRIMARY KEY (item_id, criterion_id)`, 400-ID chunks, tolerates missing `item_criteria` table or legacy stores without `claim_class`) for **every** queued item — not gated on an existing `owner-only-owed` decision in `dispatches`.
3. Populate `QueueItem.OwnerOwed = owed[it.ItemID] != nil` for each queued item, run pure `readiness.ClassifyQueue(queueItems, decisions)`, and assign `out.RunnableQueued`, `out.HeldQueued`, and `out.QueueHolds`.
4. When `len(queuedItems) == 0`, issue zero queries to `dispatches` and `item_criteria` and leave `out.RunnableQueued == 0`, `out.HeldQueued == 0`, `out.QueueHolds == nil`.

**Exact JSON invariants (all modes, with or without cutoff):**

- `out.RunnableQueued + out.HeldQueued == out.Queued`.
- `sum(h.Count for h in out.QueueHolds) == out.HeldQueued`.
- When `out.AdmittedQueued != nil`, `out.RunnableQueued <= *out.AdmittedQueued <= out.Queued`.
- When `out.Queued == 0`, `out.RunnableQueued == 0`, `out.HeldQueued == 0`, and `out.QueueHolds == nil`.

### 3.2 Compact text rendering and unchanged starvation alert policy (`D-SLH4`)

> [!NOTE]
> [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) replaces the queue text below. The tree now renders `<ready> ready (<held> held)`, not the longer form recorded here; see `statuslineQueuedCount` in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go).

1. **Queue segment formatting (`statuslineQueuedCount` in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go)):**
   - Base inventory prefix is unchanged: `"<Queued> queued"` when `AdmittedQueued == nil`, `"<Admitted>/<Queued> queued"` when `AdmittedQueued != nil`, `"0/0 queued"` when `Queued == 0 && AdmittedQueued != nil && *AdmittedQueued == 0`, and `""` when `Queued == 0 && AdmittedQueued == nil`.
   - **When to append the hold parenthetical:**
     Append the parenthetical whenever **`p.HeldQueued > 0 && (p.AdmittedQueued == nil || p.RunnableQueued < *p.AdmittedQueued)`** — that is, whenever any non-cutoff hold is active (whether or not a cutoff is configured, and regardless of whether the loop is active, stopped, paused, or running other lanes).
     - When `p.HeldQueued == 0`, the text remains bare `"<N> queued"` (100% compatible with existing healthy-queue output).
     - When `p.AdmittedQueued != nil && p.RunnableQueued == *p.AdmittedQueued` (every admitted item is runnable and the only held items are already parked behind the cutoff), the text remains `"<M>/<N> queued"` to avoid redundant noise on healthy cutoff ticks while JSON still carries the full partition (`runnable_queued = M`, `held_queued = N - M`, `queue_holds = [{reason: "held behind milestone cutoff", ...}]`).
   - **Exact parenthetical grammar (guarantees text/JSON mathematical agreement):**
     - Format: `<base> (<RunnableQueued> runnable, <HeldQueued> held: <buckets>)`.
     - `<buckets>` renders up to **`3`** entries from `p.QueueHolds` in order as `<h.Count> <h.Label>` separated by `", "`.
     - If `len(p.QueueHolds) > 3`, sum the counts of `p.QueueHolds[3:]` as `rest` and append `", +<rest> other"` so the printed counts still sum to `<HeldQueued>`.
   - **Concrete rendered examples:**
     - `TILLR-489` (`c2`, no cutoff, 2 token-held items, 0 runnable, 0 reservations, active loop):
       `tillr 0/2 lanes · 2 queued (0 runnable, 2 held: 2 token-budget)` (no `starved:` segment; `starvation` stays `nil`).
     - Same queue with loop stopped:
       `tillr stopped · 2 queued (0 runnable, 2 held: 2 token-budget)`
     - Unanswered owner-only criterion with no recorded `dispatches` decision (no cutoff, 1 owner-held item, 0 runnable, active loop):
       `tillr 0/2 lanes · 1 queued (0 runnable, 1 held: 1 owner-only-owed)`
     - Mixed queue (no cutoff, 1 runnable + 2 token-held):
       `tillr 1/2 lanes · 3 queued (1 runnable, 2 held: 2 token-budget)`
     - Cutoff active (`2/3` admitted; 1 admitted runnable, 1 admitted token-held, 1 behind cutoff -> `runnable_queued=1, held_queued=2`):
       `tillr 1/2 lanes · 2/3 queued (1 runnable, 2 held: 1 milestone-cutoff, 1 token-budget)`
     - Interrupt-driven paused queue (no cutoff, 2 `intake-source-paused`, 0 runnable, 0 blocked, active loop):
       `tillr 0/2 lanes · 2 queued (0 runnable, 2 held: 2 intake-source-paused)`
   - **Existing starvation and ANSI styling rules stay unchanged:**
     - Keep `readStatusline`'s existing `out.Starvation` logic (`cutoff != nil` reads `readStatuslineCutoffStarvation`, `else if out.Queued == 0` sets `&statuslineStarvation{StuckHeld: out.Blocked}`) completely unchanged. Explaining planner holds beside queue inventory without adding a non-cutoff `starved:` alert avoids treating valid budget holds as a capacity leak and keeps the change strictly within the filed request.
     - Keep `styleStatuslineText` completely unchanged so queue segments remain plain text (`stripANSI(styleStatuslineText(text)) == text` continues to hold and valid/parked holds are not painted as warning alerts).

2. **Utility contract expectations:**
   - Declare the new `symbol readiness ...` entries used by `tools/tillr-view` in [`tools/tillr-view/contract/expects`](../../tools/tillr-view/contract/expects) (where `symbol ownercriteria ReadOwnerCriteriaForItems` is already declared) so `TestContractExpectedReaderSymbols` in `tools/tillr-view/contract_test.go` passes.

### 3.3 Five queue buckets and capacity labels (`D-SLH5`, `D-SLH6`)

**Not built.** This section replaces the queue text and the starvation alert's wording in [Section 3.2](#32-compact-text-rendering-and-unchanged-starvation-alert-policy-d-slh4), and the rule in [Section 4](#4-state-ownership-concurrency-failure-modes-and-boundaries) against editing `tillr-status.ts`. The JSON fields in [Section 3.1](#31-additive-json-contract-d-slh3) do not change.

"Held" says that an item is not running, but not who must act. The rendered line instead puts each queued item in exactly one of five **buckets** (a term coined here for the operator-facing groups):

| Bucket | What it tells the operator |
| :--- | :--- |
| `ready` | The planner would start the item now, or as soon as a slot is free. |
| `waiting` | Other work, a set time or the loop's next pass will move it. |
| `deferred` | Someone chose to put it off: a milestone cutoff, the Icebox, a paused intake source, or an item not marked ready. |
| `needs-owner` | Only the owner can move it. |
| `faulted` | Something is broken or unexplained, and someone other than the owner must repair it. |

**One mapping, in the drain (`D-SLH5`).** `holdrules.go` has eight display classes and no buckets, so the build adds `Bucket(reason string) string` to [`tools/tillr-drain/holdrules`](../../tools/tillr-drain/holdrules/holdrules.go). It looks the reason up with `For` and applies the first row that matches:

| Order | The hold's rule | Bucket |
| :--- | :--- | :--- |
| 1 | `Class` is `parked`, or `HandlerID` is `rung:owner:parked` | `deferred` |
| 2 | `Class` is `needs you` and `HandlerKind` is `HandlerOwner` | `needs-owner` |
| 3 | `Class` is `waits on work`, `waits on the loop`, `ready` or `moving` | `waiting` |
| 4 | anything else: `needs you` with another handler, `needs a cause`, `alarm`, or an unknown reason | `faulted` |

- **`ready` is not a result of `Bucket`.** It is the existing `runnable_queued` count, so the text never claims more supply than the planner does. A hold whose class is `ready` or `moving` still needs another pass and counts as `waiting`.
- **The buckets cannot overlap.** A queued item is either runnable or in one hold group, and each group's reason has one bucket.
- **The bucket is computed when the line is read.** It is not saved in `queue_disposition`, so rows written by an older drain still classify.
- **`needs you` splits by handler** because many of its rows, such as `node-failed` and `retry-circuit-breaker`, are cleared by the coordinating session or a designer. Calling those `needs-owner` would be false.
- **`alarm` is `faulted`**, including `backend-window` (a model quota that is used up), because the display table already marks it as an alarm.

**What the line shows (`D-SLH6`).**

1. **Capacity** (replaced on 2026-12-25 by [Section 3.4](#34-lane-pool-counts-and-glyphs-d-slh7)): `tillr <running>/<limit> lanes · <running>/<limit> express`. The existing rules for a missing limit, a count above the express limit and an unused express pool stay: `tillr 3 lanes`, `12 express`, and no express segment.
2. **Current queue:** one segment per bucket, in the order `ready`, `waiting`, `deferred`, `needs-owner`, `faulted`. For example: `4 ready · 2 waiting · 1 needs-owner`.
3. **Zero counts:** `ready` shows whenever a current partition covers a non-empty queue, including `0 ready`. The other four are left out at zero, so a missing bucket means zero. A comment on the formatter repeats this rule.
4. **Blocked items:** the `<n> blocked` segment goes away and its count joins `waiting`, because those items wait for other items. With a current partition, the five counts add up to `queued + blocked`.
5. **No current partition:** `<n> queued (readiness unavailable)` stays. An older partition reads `<n> queued (last planned 1m ago, 1 covered: 1 ready, 1 faulted)`, with commas inside the parentheses because ` · ` separates segments. In both cases, blocked items follow as their own `<n> waiting` segment. The formatter gets the older partition's hold groups through a Go field that is not written to JSON.
6. **Starvation alert:** `starved: 0 ready (<item id>)`. The stuck count stays in the JSON, and the bucket segments beside the alert show where those items are. When the alert fires does not change.

The cutoff segment (`cutoff v0.9 (5 past cutoff)`) does not change: it describes the cutoff, and the same items count as `deferred`.

**JSON stays compatible.** `held_queued`, `queue_holds`, `blocked`, `stuck_held` and `queue_last_planned.held` keep their names and values, because they are a published contract. The ban on "held" covers the text people read: the `tillr-view statusline` line, the JSON `text` field that copies it, and the Pi footer. Item titles and ids are printed as written.

**The Pi footer** splits `payload.text` into segments, then sorts and colors them, so [`tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts) needs three edits. `priority` recognizes `<n> express` at the old `exp` level. It gives the five bucket segments and any `<n> queued` segment the old queue level. `styleSegment` drops ` blocked` and ` held`, and paints `needs-owner` and `faulted` as warnings.

**Tests the build owes:**

- In `tools/tillr-drain/holdrules`: every row in `Rules`, plus `Unknown`, gets one of the four hold buckets, with one named example for each row of the mapping table.
- In `tools/tillr-view`: all five buckets in one line, zero counts, blocked items, an older partition, the starvation alert, both capacity labels, and no "held" in any of those lines.
- In [`tests/tillr-status.test.mjs`](../../tests/tillr-status.test.mjs): segment order and color for the new text, and no "held" in the footer.

`Bucket` also joins `tools/tillr-drain/contract/readers/holdrules.txt` and `tools/tillr-view/contract/expects`, and the pack mirrors of both modules are synced.

**Outside this change:** the rest of Milestone 5 in the [roadmap](../roadmap.md), including the wording of `why` and `status`.

### 3.4 Lane pool counts and glyphs (`D-SLH7`)

**Not built.** A second filed request carries this build. It replaces item 1 (capacity) of [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) and nothing else there. The two builds can land in either order.

A **pool** is the group of lanes that share one limit. `runningLanes` in [`tools/tillr-view/running.go`](../../tools/tillr-view/running.go) already counts four groups: ordinary, express, triage and examinations. The line shows only some of them, so a live triage run has a row in the footer and no count that explains it.

**What the line shows.** The capacity segments come in this order:

| Pool (`pool` value) | Segment | When it shows |
| :--- | :--- | :--- |
| `ordinary` | `tillr 2/4 lanes` | As today, including `tillr 3 lanes` with no limit and the stopped and paused forms. |
| `express` | `1/2 express` | Always when the limit is above zero, including `0/2 express` when idle and `12/2 express` when over the limit. With no limit above zero: `1 express` while active, nothing when idle. |
| `triage` | `1/2 triage` | Only while a triage lane is active. With no recorded limit: `1 triage`. |
| `exam` | `3 gating` | Only when the count is above zero. An **examination** is a lane held while `tillr-gate` checks finished work. It has no limit of its own. |

- **Express keeps its limit when it is over the limit.** `formatStatuslineExpress` drops the limit exactly when the quota is exceeded, while the ordinary count keeps its limit at any size.
- **The word `gating` stays** in the text, because the footer already matches it. The glyph ties it to the `exam` rows.
- **The Go text carries no glyphs.** `styleStatuslineText` does not change.

**JSON.** All existing fields keep their names. `running_lanes` stays the ordinary lane count, `Lanes.Ordinary.Leased`, as the tree has it. This replaces the `running_lanes` and `examining_lanes` definitions in [`D-EGO3`](./examining-gate-lane-occupancy.md#D-EGO3). The build adds:

- `pool` on every entry of `lanes`: `ordinary`, `express`, `triage` or `exam`.
- `triage_running_lanes` and `triage_target_lanes`, beside the express pair. `triage_target_lanes` is left out when no limit is recorded.
- Rows for both kinds of examination, after the live runs and inside the same `--max-lanes` limit, as [`D-EGO3`](./examining-gate-lane-occupancy.md#D-EGO3) decided. `examining_lanes` counts both kinds of examination that [`D-EGO1`](./examining-gate-lane-occupancy.md#D-EGO1) describes, so it is `Lanes.Examining + Lanes.Examinations`. Today it is only the first. `tillr-view running --json` does not change.

**One rule decides the pool.** The row and the count both use the rule in `runningPoolForRun`. That rule reads the item's express flag as well as the lane id, because the loop runs work in directories named after items, not in `express-<n>` lanes. An examination is always `exam`, whatever its item.

**What "reconcile" means.** Before the row limit is applied:

- The four counts add up to `occupied_lanes`.
- Each count equals the number of different lanes among that pool's rows.

Two cases differ, and the tests name both. Runs that share one read-only lane have a row each and count as one lane. A leased lane with no run record is counted and has no row.

**Where the triage limit comes from.** It is the value the running loop resolved at start, not a new default inside `tillr-view`. The `--max-concurrent-triage` option can override `drain.max_concurrent_triage` in `.tillr.toml`, so reading the settings file could show a limit the loop is not using. The loop already holds the resolved value as the `max-concurrent-triage` entry of `PolicyState.StartOptions`, and `tillr-view` already reads the loop's `backend-policy.json` in [`profile_state.go`](../../tools/tillr-view/profile_state.go).

- This design did not confirm that `StartOptions` is written to that file. The builder checks first. If it is missing, the same build makes the drain write it there.
- A missing file, a missing entry or a value of `0` means no recorded limit, so the line shows `1 triage`. The loop replaces `0` with its own default, and `tillr-view` does not copy that default.

**Glyphs, in the Pi footer only.** [`tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts) holds one table that both the summary and the rows read:

| Pool | Glyph | Theme color |
| :--- | :--- | :--- |
| `ordinary` | `◉` (U+25C9) | `success` |
| `express` | `▸` (U+25B8) | `accent` |
| `triage` | `◊` (U+25CA) | `muted` |
| `exam` | `◌` (U+25CC) | `warning` |

- **Summary:** the glyph goes directly before the count: `tillr ◉ 2/4 lanes · ▸ 1/2 express · ◊ 1/2 triage · ◌ 3 gating`. `tillr stopped` and `tillr paused` have no count and get no glyph.
- **Rows:** every row starts with a two-column prefix: the glyph and one space, or two spaces when the row has no `pool` or one the footer does not know. An older `tillr-view` therefore still renders.
  - **One-column layout, and the left half of the two-column layout:** the prefix takes the place of today's two-space indent, so no column moves.
  - **Right half of the two-column layout:** today `formatStatuslineWidget` removes the indent there with `rightRow.trimStart()`. The build removes that call, so every right-hand row keeps its prefix whether or not it has a glyph. All right-hand columns move two places right of where they are today and line up with each other. Counting from 0, with `leftWidth = floor((width - 3) / 2)`, the ` │ ` separator stays at `leftWidth`, the prefix starts at `leftWidth + 3` and the seat column starts at `leftWidth + 5`. At width 200 those are 98, 101 and 103. The row still fits, because `formatLaneTable` already lays the right half out with the indent included.
- **Order:** `priority` puts `triage` and `gating` at the `express` level, so the pool counts stay together and are not the first thing cut off at the right.
- **Color is never the only signal.** The four shapes differ, so the legend works without a theme. A glyph keeps its pool's color when the loop is stopped.

**Tests the build owes:**

- In `tools/tillr-view`: all four pools live at once, with the counts checked against the rows; the two cases above that differ; an express item in a lane named after the item; both kinds of examination; express idle, over its limit and without a limit; triage idle, with a limit and without one.
- In [`tests/tillr-status.test.mjs`](../../tests/tillr-status.test.mjs): the glyph and color of each pool in the summary and on its row, each glyph one column wide, and a payload without `pool`. Column positions are unchanged in the one-column layout and the left half. In the right half, the prefix is at `leftWidth + 3` and the seat at `leftWidth + 5`, checked with right-hand rows that have a glyph beside rows that have no `pool`, and no line is wider than the terminal.

The existing tests that expect `12 express`, or a summary without glyphs, change with the build. The pack mirror of each edited module is synced.

**Outside this change:** the rest of the [examining-lane design](./examining-gate-lane-occupancy.md), how lanes are counted against limits, and which work each pool accepts.

---

## 4. State ownership, concurrency, failure modes, and boundaries

- **One-writer ownership:** `tillr-drain` remains the sole writer of `dispatches` and `drain_runtime_config`; `tillr-item` remains the sole writer of `item_criteria`. `tillr-view statusline` opens the store strictly read-only (`store.OpenRead`, `PRAGMA query_only = ON`) and never writes, clears, or weakens any hold, budget, retry, criterion, or session row.
- **Snapshot consistency and concurrency:** `items`, `item_edges`, `cutoff`, `dispatches`, and `item_criteria` are all read inside the single `s.ReadTx` WAL snapshot in `readStatusline`. Concurrent drain writes cannot produce torn queue-inventory vs hold-count totals (`RunnableQueued + HeldQueued == Queued` is guaranteed on every snapshot).
- **Known timing window (explicit boundary):** Between a worker run finishing and the next planner pass writing `dispatches`, `statusline` reflects the newest recorded `dispatches` decision (exact parity with `tillr-view waiting` and `tillr-view why --pass`), while milestone cutoff changes (`drain_runtime_config`) and owner-only criterion state (`item_criteria`) take effect immediately. Re-running `ReadCircuitBreakerStatesForItems` inside `statusline` is explicitly rejected because `runs` lacks an `item_id` index and `repeated_ending.go` performs unindexed JSON-extract event scans.
- **Degenerate inputs and legacy stores:**
  - Empty queue (`Queued == 0`): zero `dispatches` or `item_criteria` queries, `RunnableQueued = 0`, `HeldQueued = 0`, `QueueHolds = nil`.
  - Missing `dispatches` or `item_criteria` table, legacy `item_criteria` lacking `claim_class`, or older `dispatches` schema lacking `deferred_by` / `pass_id` / `seat` / `lane_id` / `run_id`: handled cleanly via `IsMissingTable` and `pragma_table_info(...)`, degrading without failing.
  - Real SQLite I/O or corruption errors: propagated to `exitFor(err)`, never swallowed into fabricated zero holds.
  - Unrecognized future hold reason in `dispatches`: falls back to `holdrules.Unknown` (`Class: "needs a cause"`) with trimmed raw reason string so it is never hidden as runnable.
  - Duplicate or multiple `dispatches` rows for one item: `ROW_NUMBER() OVER (PARTITION BY item_id ORDER BY dispatched_at DESC, decision_id DESC) = 1` selects deterministically one latest non-audit decision.
- **Explicit non-goals (forbidden changes):**
  - Do **not** alter `out.Starvation` alert policy (when the alert fires) or `styleStatuslineText` ANSI styling rules. [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) changes only the alert's wording.
  - Do **not** alter planner dispatch ordering, the `15_000_000`-token generation ceiling, `CircuitBreakerState` evaluation, retry authorizations, session policy, or ordinary/express lane accounting (`RunningLanes`, `TargetLanes`, `ExpressRunningLanes`, `ExpressTargetLanes`).
  - **Replaced on 2026-12-25 by [`D-SLH6`](#D-SLH6) (designer):** the first build was told not to edit `yolo-packs/tillr/files/extensions/tillr-status.ts`. The [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) build makes the three edits listed there, and no others, in that file. The [Section 3.4](#34-lane-pool-counts-and-glyphs-d-slh7) build makes its own edits there.
  - Do **not** touch `item-tillr-utility-contracts-t19` (`RI-04` migration of `status`/`waiting`/`why` readers).

---

## 5. What done looks like

> [!NOTE]
> [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) replaces the queue text in these examples. Their JSON values still apply.

An operator (or automated test) inspecting `tillr-view statusline` and `tillr-view statusline --json` observes:

1. **TILLR-489 (`c2`) — two generation-token-held items, zero runnable supply, zero reservations, no cutoff:**
   - `queued == 2`, `admitted_queued == nil`, `runnable_queued == 0`, `held_queued == 2`, `starvation == nil`, `queue_holds == [{reason: "retry-circuit-breaker", kind: "token-budget", label: "token-budget", class: "needs you", count: 2}]`.
   - Text includes `2 queued (0 runnable, 2 held: 2 token-budget)` with no `starved:` segment (both active loop and stopped loop), and `payload.Text` equals the plain CLI text output byte-for-byte.
   - Store contents (`items`, `item_criteria`, `dispatches`, `runs`, `drain_runtime_config`) are completely unchanged after reading.
2. **Unanswered owner-only criterion with no recorded planner decision (and lifted hold parity):**
   - A queued item with an unfinished `claim_class = 'owner-only'` criterion and **zero** rows in `dispatches` reports `queued == 1`, `runnable_queued == 0`, `held_queued == 1`, `queue_holds == [{reason: "owner-only-owed", label: "owner-only-owed", class: "needs you", count: 1}]`, and text `1 queued (0 runnable, 1 held: 1 owner-only-owed)`.
   - Once that criterion is marked `done`, even if a stale `owner-only-owed` decision remains in `dispatches`, the item immediately reports `runnable_queued == 1`, `held_queued == 0`, `queue_holds == nil`, and bare `1 queued`.
3. **Mixed held and runnable work (no cutoff):**
   - With runnable items alongside generation-token-held (and/or other planner-held) items, `runnable_queued > 0`, `held_queued > 0`, `runnable_queued + held_queued == queued`, `starvation == nil`, and text renders `<queued> queued (<runnable> runnable, <held> held: <grouped reasons>)` matching JSON exactly.
4. **Milestone cutoff behavior:**
   - Healthy cutoff (`admitted_queued` items all runnable, other items behind cutoff): text stays `<admitted>/<queued> queued`, while JSON reports `runnable_queued == *admitted_queued`, `held_queued == queued - *admitted_queued`, and `queue_holds` naming `held behind milestone cutoff` (`label: "milestone-cutoff"`).
   - Cutoff with held admitted items (for example 2 admitted items held by token budget + 1 behind cutoff): text renders `2/3 queued (0 runnable, 3 held: 2 token-budget, 1 milestone-cutoff)` agreeing with JSON `runnable_queued == 0`, `held_queued == 3`, and `queue_holds` counts; cutoff starvation telemetry (`drain.cutoff-stalled`) continues working unchanged.
5. **Capacity waits and intentionally parked work:**
   - Items whose latest `dispatches` hold is `agent-limit` or `no-lane` (with no unanswered owner-only criterion) count in `runnable_queued`, not `held_queued`. Historical `capacity` records remain held because the live planner and `cutoffsplit.Classify` do not treat that spelling as a current capacity-wait decision.
   - Items held by `intake-source-paused` or `not-due` appear in `held_queued` and `queue_holds` (and text), while `starvation` remains `nil`.
6. **Contracts and pack mirrors:**
   - `tools/tillr-drain` and `tools/tillr-view` contract tests pass, and `yolo-packs/tillr/files/local/share/tillr/{tillr-drain,tillr-view}` mirrors pass `pack-sync-check`.

---

## 6. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed operator request under standing repository rulings); none is an owner ruling, and the owner may overturn any entry.

| ID | Decision | Date / Provenance | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-SLH1"></a>`D-SLH1` | **Designer's decision (from filed request `TILLR-489` c2); owner may overturn.** Add `holdrules.BaseReason(reason string) string` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) sharing one prefix-matching implementation with `holdrules.For`, and export it in `tools/tillr-drain/contract/readers/holdrules.txt`. **Rejected:** duplicating hold-reason prefix parsing inside `tools/tillr-view/statusline.go`. | 2026-12-24, designer, from filed request | [Section 2.1](#21-single-canonical-base-reason-extractor-in-holdrules-d-slh1) | Yes |
| <a id="D-SLH2"></a>`D-SLH2` | **Designer's decision (from filed request `TILLR-489` c2); owner may overturn.** Extend [`tools/tillr-drain/readiness`](../../tools/tillr-drain/readiness/holds.go) with chunked indexed `ReadLatestDecisionsForItems` (`dispatches_item` index, 400-ID chunks, zero queries on empty queue) and pure `ClassifyQueue` + `ClassifyCircuitBreakerKind` (cutoff precedence, `owner-only-owed` lift and no-decision owner-criterion parity, `ready`/`moving` and the live `agent-limit`/`no-lane` capacity waits falling through to `OwnerOwed` before runnable (while historical `capacity` remains held), breaker sub-kinds `"token-budget"` / `"attempts+token-budget"` / `"failed-attempts"` / `"design-churn"` / `"ping-pong"` / `"non-converging"`, deterministic `Count` DESC / `Label` ASC / `Reason` ASC / `Kind` ASC sort), pinned by contract readers, `contract/readiness/holds.json`, and a cross-check test against `runhistory.CircuitBreakerState.Reason()`. **Rejected:** calling `runhistory.ReadCircuitBreakerStatesForItems` on every statusline poll (unindexed `runs` and `json_extract` event scans violate statusline's bounded indexed-query contract and pull `tillr-item/item` + `tillr-run/run` into `readiness`), or adding `StuckHeld`/`StuckHeldIDs` fields to `QueueSummary` for a starvation alert change not requested by `TILLR-489` c2. | 2026-12-24, designer, from filed request | [Section 2.2](#22-item-scoped-indexed-decision-reader-and-pure-queue-classifier-in-readiness-d-slh2) | Yes |
| <a id="D-SLH3"></a>`D-SLH3` | **Designer's decision (from filed request `TILLR-489` c2); owner may overturn.** Extend `statuslinePayload` in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go) additively with `runnable_queued`, `held_queued`, and `queue_holds` (`{reason, kind?, label, class, count}`), preserving existing `queued`, `admitted_queued`, `blocked`, `starvation`, and ordinary/express lane semantics, enforcing `runnable_queued + held_queued == queued` and `sum(queue_holds.count) == held_queued` in one `s.ReadTx` snapshot, and querying `ownercriteria.ReadOwnerCriteriaForItems(r, queuedIDs)` (indexed PK lookup, 400-ID chunks) for all queued items whenever `len(queuedItems) > 0` so unanswered owner-only criteria are never miscounted as runnable before a planner pass writes `owner-only-owed`. **Rejected:** redefining `queued` to exclude held items (breaks queue-inventory compatibility), adding conflicting `admitted_held` counters whose text and JSON counts disagree, or gating `ReadOwnerCriteriaForItems` on an existing `owner-only-owed` decision in `dispatches` (which misreports owner-held items as runnable before the planner records a hold). | 2026-12-24, designer, from filed request | [Section 3.1](#31-additive-json-contract-d-slh3) | Yes |
| <a id="D-SLH4"></a>`D-SLH4` | **Partly replaced by [`D-SLH6`](#D-SLH6) on 2026-12-25 (designer). The queue text is replaced: `statuslineQueuedCount` no longer renders the form below. The clause that leaves `tillr-status.ts` unchanged is replaced too: its `priority` and `styleSegment` match `exp`, `blocked` and `held`. The starvation alert conditions and `styleStatuslineText` stand.** **Designer's decision (from filed request `TILLR-489` c2); owner may overturn.** Render compact hold details beside queue inventory as `<base> (<runnable> runnable, <held> held: <top 3 count+label>[, +<rest> other])` whenever `HeldQueued > 0 && (AdmittedQueued == nil || RunnableQueued < *AdmittedQueued)` (keeping healthy `"N queued"` and healthy-cutoff `"M/N queued"` unchanged), while leaving `readStatusline`'s existing `out.Starvation` alert policy, `styleStatuslineText`, and `yolo-packs/tillr/files/extensions/tillr-status.ts` completely unchanged. **Rejected:** showing hold reasons only when a milestone cutoff is configured, or adding a non-cutoff `starved:` alert (or yellow warning styling) for valid generation token-budget holds beyond the requested queue display. | 2026-12-24, designer, from filed request | [Section 3.2](#32-compact-text-rendering-and-unchanged-starvation-alert-policy-d-slh4) | Yes |
| <a id="D-SLH5"></a>`D-SLH5` | **Designer's decision (from the filed five-bucket footer request); owner may overturn.** Add `holdrules.Bucket`, which maps each hold reason to `waiting`, `deferred`, `needs-owner` or `faulted` from its rule's class and handler; `ready` is the existing runnable count. **Rejected:** mapping by class alone (it would call work for the coordinating session or a designer `needs-owner`), a mapping inside `tillr-view` (it would copy drain rules), and saving the bucket in `queue_disposition` (older rows would have none). | 2026-12-25, designer, from filed request | [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) | No |
| <a id="D-SLH6"></a>`D-SLH6` | **The capacity clause is replaced by [`D-SLH7`](#D-SLH7) on 2026-12-25 (designer): the tree has four lane pools, not two, and a live triage run had a row with no count. The queue clauses stand.** **Designer's decision (from the filed five-bucket footer request); owner may overturn.** Render capacity as `lanes` and `express`, and the queue as one segment per bucket. Always show `ready` for a current non-empty queue, leave out the other buckets at zero, count blocked items as `waiting`, and keep every JSON field. **Rejected:** renaming `held_queued` and `queue_holds` (it breaks a published contract), and showing all five buckets at zero (it crowds a line that is cut off at the right). | 2026-12-25, designer, from filed request | [Section 3.3](#33-five-queue-buckets-and-capacity-labels-d-slh5-d-slh6) | No |
| <a id="D-SLH7"></a>`D-SLH7` | **Designer's decision (from the filed lane-pool request); owner may overturn, including the glyphs and colors, which the request left open.** Count ordinary, express, triage and examination lanes in the line, put `pool` on every `lanes` entry, add examination rows, and give each pool one glyph and color that the footer shows beside its count and at the start of its rows. The glyph takes the place of the row indent; the right half of the two-column layout, which has no indent today, gains one and moves two columns right. `running_lanes` stays the ordinary lane count and `examining_lanes` counts both kinds of examination, which replaces those two definitions in [`D-EGO3`](./examining-gate-lane-occupancy.md#D-EGO3). The triage limit is the value the loop resolved at start. **Rejected:** a triage default copied into `tillr-view`, or a read of `.tillr.toml` alone (either can show a limit the loop is not using); deciding the pool from the lane id alone (express work runs in lanes named after items); a separate glyph column after the indent (it would move the columns of every row in both layouts); keeping the trim on the right half (rows with and without a glyph would not line up); and renaming `gating` to `exam` in the text (the request does not ask for it, and the footer matches the old word). | 2026-12-25, designer, from filed request | [Section 3.4](#34-lane-pool-counts-and-glyphs-d-slh7) | No |
