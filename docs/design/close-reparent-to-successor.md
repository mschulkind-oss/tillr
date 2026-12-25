---
title: "Add --reparent-to successor option to tillr-item close"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - tillr-item
  - lifecycle
  - dependencies
  - design
summary: "Adds an optional --reparent-to <successor-id> flag to tillr-item close (backed by CloseOptions and CloseWithOptions in tools/tillr-item/item/lifecycle.go) that validates the successor, atomically reparents all open blocked_by dependents via SetDepsBy and retargets stale waiting_on holds in the same store transaction, while preserving the default OQ-IP5 close-has-open-dependents refusal."
depends-on:
  - ./tillr-idea-pipeline.md
vantage:
  status-chip: true
---

# Add `--reparent-to` successor option to `tillr-item close`

**Status:** 2026-12-22. Decided; implementation has not started. Verified against `f13e8823422f`. [`D-CRS1`](#D-CRS1) through [`D-CRS4`](#D-CRS4) in the [Decision Ledger](#5-decision-ledger) are **designer's decisions** (synthesized from the filed request within owner ruling [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5)), not owner rulings; the owner may overturn any of them.

> **In short.** Under owner ruling [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) (2026-12-02), `item.CloseAs` refuses an ordinary close of an item that still has open `blocked_by` dependents (`close-has-open-dependents`) and directs the caller to *"confront them immediately: close them, remove the dependency, or reparent them"*. Today, reparenting requires manually editing every dependent's edges before running `tillr-item close` across separate non-atomic commands. This design adds `--reparent-to <successor-id>` to `tillr-item close` (`lifecycleFace` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go)) and `item.CloseOptions` / `item.CloseWithOptions` in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go), validating the successor (non-self, exists, not closed, introduces no dependency cycle), atomically transferring every open `blocked_by` dependent onto the successor via `item.SetDepsBy`, and retargeting any open-successor `waiting_on: item:<closedID>` waiter in the same `store.Tx` as closing the item. Ordinary closes without `--reparent-to` keep the existing `close-has-open-dependents` refusal and its existing finding / defective / resolved-elsewhere exemptions unchanged.

**Why it matters.** When an operator or whale supersedes a stuck or split item with a successor, reparenting dependents one by one before closing is tedious and non-atomic (a partial failure leaves dependents split across the old and new blocker). An atomic `--reparent-to <successor-id>` flag makes the explicit reparenting confrontation endorsed by [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) safe, single-command, and audited.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), owner ruling [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) (2026-12-02) already settles that ordinary closing with open dependents must be refused by default and that reparenting open dependents is one of the three valid confrontations. Designer's decisions [`D-CRS1`](#D-CRS1)–[`D-CRS4`](#D-CRS4) settle the CLI flag, Go API, waiter handling, and validation rules and remain open to owner overturn.

**Reads with:** [Idea pipeline (`OQ-IP5`)](./tillr-idea-pipeline.md#OQ-IP5) and [Guard build-code filed requests against docs-only design-amendment loops](./build-request-amendment-guard.md) (the independent sibling behavior split from the same filed request under `F5`).

---

## 1. Diagnosis on `f13e8823422f`

Verified on `f13e8823422f` on 2026-12-22 across [`docs/design/tillr-idea-pipeline.md`](./tillr-idea-pipeline.md#OQ-IP5), [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go), [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go), [`tools/tillr-item/item/dep.go`](../../tools/tillr-item/item/dep.go), [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go), [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go), [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go), and [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md):

1. **Settled owner ruling ([`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5), 2026-12-02):** [`docs/design/tillr-idea-pipeline.md#OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) overturned [`D-IP7`](./tillr-idea-pipeline.md#D-IP7). Owner's verbatim words (2026-12-02): *"if you try to cancel something that another task depends on, you should need to confront those other tasks immediately, and the cancel shouldn't even be allowed, because there's not actually a right answer here."* The [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) ledger summary specifies confronting open dependents immediately by closing them, removing the dependency, or reparenting them.
2. **Current close path:**
   - `lifecycleFace` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) parses `--store`, `--item` (or positional `<id>`), `--reason`/`--why`, `--by`, `--hand-action`, and `--now`, then calls `item.CloseAs` (for `verb == "close"`) or `item.Reopen` (for `verb == "reopen"`).
   - `item.CloseAs` in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) checks `if p.Finding == nil && !IsDefectiveClose(lc.Closed, reason) && !IsResolvedElsewhereClose(lc.Closed, reason)` (with `IsDefectiveClose` and `IsResolvedElsewhereClose` defined in [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go)) and calls `refuseOpenDependents(tx.Reader(), d, id)`, which queries direct `blocked_by` edges in `item_edges`, filters to non-finished dependents (including unknown dependent kinds) via `!ok || !depLC.IsFinished(state)`, and returns `Rejectionf("close-has-open-dependents", id, ...)` directing the caller to close them, remove the dependency, or reparent them (or record `resolved-elsewhere`).
   - After passing guards, `CloseAs` updates `items`, calls `clearConditionWaitsOnTerminal` ([`tools/tillr-item/item/condition_waits.go`](../../tools/tillr-item/item/condition_waits.go)), `clearActiveHoldsOnTerminal` ([`tools/tillr-item/item/hold.go`](../../tools/tillr-item/item/hold.go)), `enqueueWontfixOnClose`, `recordLifecycle`, and `releaseWaitersOnClose`.
   - In `releaseWaitersForBlocker` ([`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go)), `hasOtherOpenBlockers(tx.Reader(), d, bw.id, closedID)` skips releasing any waiter that still has another open blocker. Therefore, after reparenting a dependent onto an **open** successor, `releaseWaitersOnClose` alone would leave a `blocked` dependent carrying a stale `waiting_on = "item:" + id` pointer unless the close path explicitly retargets it.
3. **Existing dependency mutation primitive:** `item.SetDepsBy` in [`tools/tillr-item/item/dep.go`](../../tools/tillr-item/item/dep.go) atomically adds and removes `blocked_by` edges (and clears legacy `after` edges for named targets) via `replaceEdges` ([`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go)), deduplicates existing edges, updates `items.updated_at` and `items.event_seq`, appends `UpdateKind` (`"item.update"`, [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go)), and appends `DepKind` (`"item.dep"`) with `added_by` when `by` is non-empty and at least one `blocked_by` edge is newly added (`addedBlockedBy`).
4. **No existing reparent flag:** A scoped search (`rg -n 'reparent-to' tools/tillr-item/`) returns no matches on `f13e8823422f`.

---

## 2. CLI contract and preserving [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) (`D-CRS1`)

- **Default behavior unchanged:** Running `tillr-item close <id> --reason <why> --by <who>` without `--reparent-to` continues to refuse closing whenever open `blocked_by` dependents exist (unless exempted by `p.Finding != nil || IsDefectiveClose(lc.Closed, reason) || IsResolvedElsewhereClose(lc.Closed, reason)` as today), returning rejection rule `close-has-open-dependents`.
- **Hint update:** Update the `close-has-open-dependents` message in `refuseOpenDependents` (`tools/tillr-item/item/lifecycle.go`) to insert `(pass --reparent-to <successor-id>)` immediately after `or reparent them`, while keeping the existing `; if %q was resolved elsewhere, record it with ... instead` suffix intact.
- **New CLI flag on `close` only:** Add `--reparent-to <item-id>` (default `""`) to `lifecycleFace` in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) when `verb == "close"`. Passing `--reparent-to` to `reopen` is rejected as an unknown flag / usage error (the flag is registered only when `verb == "close"`).

---

## 3. Go API, validation, and atomic transaction (`D-CRS2`, `D-CRS3`)

### 3.1 Go API and successor validation (`D-CRS2`)

In [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go):

- Add:
  ```go
  // CloseOptions carries optional modifiers for CloseWithOptions.
  type CloseOptions struct {
      HandAction handaction.Kind
      ReparentTo string
  }

  // CloseWithOptions closes an item and, when opts.ReparentTo is non-empty,
  // atomically reparents open blocked_by dependents onto opts.ReparentTo.
  func CloseWithOptions(ctx context.Context, tx *store.Tx, id, reason, by string, at time.Time, opts CloseOptions) (record.Envelope, error)
  ```
- Keep `Close` and `CloseAs` unchanged in signature as thin wrappers delegating to `CloseWithOptions` so no existing caller breaks.
- Extract a helper `openBlockedByDependents(r *store.Reader, d definition.Definition, id string) ([]string, error)` shared by `refuseOpenDependents` and `CloseWithOptions` (returning sorted open dependent IDs using the exact existing `item_edges` + `!ok || !depLC.IsFinished(state)` predicate).
- When `reparentTo := strings.TrimSpace(opts.ReparentTo)` is non-empty, validate **before mutating any row** (in order):
  1. **Self-reparent refusal (`close-reparent-self`):** If `reparentTo == id`, return `Rejectionf("close-reparent-self", id, ...)`.
  2. **Missing target refusal (`close-reparent-target-missing`):** Read `reparentTo` via `readStoredItem(tx.Reader(), reparentTo)` ([`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go)). If not found, return `Rejectionf("close-reparent-target-missing", id, ...)`.
  3. **Closed target refusal (`close-reparent-target-closed`):** Resolve `targetLC` via `d.LifecycleFor(target.Kind)`. If `target.State == targetLC.Closed`, return `Rejectionf("close-reparent-target-closed", id, ...)`. An open successor (e.g., `queued`, `in-progress`, `blocked`) or an already-`landed` successor is valid.
  4. **Cycle / dependent-is-successor refusal (`close-reparent-cycle`):** Collect `openDeps` via `openBlockedByDependents`. If `reparentTo` equals any `depID` in `openDeps`, or if `reparentTo` transitively depends on any `depID` in `openDeps` along `blocked_by` edges in `item_edges` (BFS/DFS with visited set over `item_edges`), return `Rejectionf("close-reparent-cycle", id, ...)`.
- **Zero open dependents with `--reparent-to`:** Still run validations (1)–(3) so typos and invalid targets are never silently ignored; if valid and `len(openDeps) == 0`, proceed cleanly to close `id` with no edge writes.
  - **Rejected alternative (refusing `--reparent-to` when zero open dependents exist):** rejected because callers retiring a superseded item in scripts or retrying after dependents finished should not fail spuriously when the target is valid.

### 3.2 Atomic transactional reparenting, waiter retargeting, and event recording (`D-CRS3`)

Inside the same `store.Tx` in `CloseWithOptions`:

1. After all lifecycle and successor validations succeed, if `reparentTo != ""` and `len(openDeps) > 0`:
   - For each `depID` in `openDeps` (sorted order), call `SetDepsBy(ctx, tx, depID, []string{reparentTo}, []string{id}, by, at)` ([`tools/tillr-item/item/dep.go`](../../tools/tillr-item/item/dep.go)).
   - Propagate any returned error immediately so the enclosing `store.Tx` (`writeStore`) rolls back completely (zero partial reparents and zero partial close).
   - If `depID` already has `reparentTo` in its `blocked_by` list, `SetDepsBy` deduplicates automatically while removing `id`.
   - `SetDepsBy` appends `UpdateKind` (`"item.update"`) whenever `depID`'s edges change, and appends `DepKind` (`"item.dep"`, with `added_by: by`) when `by` is non-empty and `reparentTo` is newly added (`addedBlockedBy == true`); when `depID` already depended on `reparentTo`, removing `id` emits `"item.update"` without appending a duplicate `"item.dep"`.
   - **Retarget stale `waiting_on: item:<id>` holds when the successor is open:** If `reparentTo` is not finished (`!targetLC.IsFinished(target.State)`), update any reparented dependent whose `items.waiting_on` equals `"item:" + id` to `waiting_on = "item:" + reparentTo` in the same transaction (recording `"item.update"` so its blocked waiter reflects the live successor instead of the closed item). If `reparentTo` is already finished (e.g., `landed`), leave `waiting_on` for `releaseWaitersOnClose` below, which releases the dependent back to its ready (or `not-started` under `git-lean`) state when no other open blockers remain.
2. When `reparentTo == ""`, run the existing `if p.Finding == nil && !IsDefectiveClose(lc.Closed, reason) && !IsResolvedElsewhereClose(lc.Closed, reason)` → `refuseOpenDependents` guard unchanged.
3. Proceed with the existing close steps: update `items`, `clearConditionWaitsOnTerminal`, `clearActiveHoldsOnTerminal`, `enqueueWontfixOnClose`, `recordLifecycle`, and `releaseWaitersOnClose`.
4. Extend the anonymous struct returned by `lifecycleEvent` (or add a companion close-event helper in `tools/tillr-item/item/lifecycle.go`) with optional `reparented_to` (`string, omitempty`) and `reparented_dependents` (`[]string, omitempty`) fields on the `close` lifecycle event when `reparentTo != ""` and `len(openDeps) > 0`, leaving existing `itemPayload` fields untouched for backward compatibility.

---

## 4. Scope, documentation, and verification (`D-CRS4`)

- **Files to update:**
  - [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go): `CloseOptions`, `CloseWithOptions`, `openBlockedByDependents`, cycle check, `waiting_on` retargeting for open successors, `refuseOpenDependents` hint, and close event metadata.
  - [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go): `--reparent-to` flag on `close` in `lifecycleFace`.
  - [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md): document `--reparent-to <successor-id>` under the bold list item **Closing and reopening are explicit commands.**
  - [`tools/tillr-item/lifecycle_test.go`](../../tools/tillr-item/lifecycle_test.go): targeted unit and CLI tests.
  - [`yolo-packs/tillr/`](../../yolo-packs/tillr/): synced via `just format` and `just pack-sync` ([`.justfile`](../../.justfile)) in the same commit.
- **Targeted regression tests in `tools/tillr-item/lifecycle_test.go`:**
  1. Closing with open dependents without `--reparent-to` still fails with `close-has-open-dependents`, hints `--reparent-to`, and preserves the `resolved-elsewhere` hint (`TestCloseRefusesWithOpenDependents`).
  2. Closing with `--reparent-to <successor>` atomically transfers single and multiple open `blocked_by` dependents onto `<successor>`, removes `<closed>` from their `blocked_by`, leaves terminal dependents untouched, closes `<closed>`, and records `UpdateKind` (`"item.update"`), `DepKind` (`"item.dep"`) for each dependent where `<successor>` was newly added, and the close lifecycle event.
  3. Deduplication: a dependent that already depends on both `<closed>` and `<successor>` ends with a single `blocked_by` entry for `<successor>` and emits `"item.update"` without a duplicate `"item.dep"`.
  4. Target validations roll back completely (item stays open, zero edges modified) for `close-reparent-self`, `close-reparent-target-missing`, `close-reparent-target-closed`, direct self-edge (`reparentTo` is an open dependent), and transitive cycle (`reparentTo` depends on an open dependent via `blocked_by` → `close-reparent-cycle`).
  5. Closing with `--reparent-to <valid-target>` when there are zero open dependents succeeds cleanly; closing with `--reparent-to <landed-target>` succeeds cleanly.
  6. A dependent blocked on `waiting_on: item:<closed>` is retargeted to `waiting_on: item:<successor>` when `<successor>` is open, and released to ready by `releaseWaitersOnClose` when `<successor>` is already `landed` (and no other open blockers remain).
  7. `tillr-item reopen --reparent-to ...` is rejected as an unknown flag / usage error.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request within owner ruling [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) on 2026-12-22), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-CRS1"></a>`D-CRS1` | **Keep the default `close-has-open-dependents` refusal and its finding / defective / resolved-elsewhere exemptions unchanged per [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5), add `--reparent-to <successor-id>` on `tillr-item close` only (`lifecycleFace`), and hint `--reparent-to` in the refusal text while keeping the `resolved-elsewhere` hint.** | Automatically guessing a successor or allowing silent close with open dependents. | Designer (from filed request within owner ruling [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5)), 2026-12-22 | Preserves [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5)'s explicit-confrontation rule while making reparenting a single explicit command. |
| <a id="D-CRS2"></a>`D-CRS2` | **Add `CloseOptions` and `CloseWithOptions` in `tools/tillr-item/item/lifecycle.go` (keeping `Close` and `CloseAs` unchanged), validating non-self (`close-reparent-self`), existence (`close-reparent-target-missing`), non-closed (`close-reparent-target-closed`), and acyclicity (`close-reparent-cycle`), while allowing valid no-op reparent when zero open dependents exist.** | Breaking `CloseAs`'s signature, allowing closed targets, or failing when zero open dependents exist. | Designer, 2026-12-22 | Prevents invalid dependency graphs and closed-blocker limbo while keeping existing Go callers and scripted retries clean. |
| <a id="D-CRS3"></a>`D-CRS3` | **Reparent each open `blocked_by` dependent inside the same `store.Tx` via `SetDepsBy(ctx, tx, depID, []string{reparentTo}, []string{id}, by, at)`, retarget `waiting_on: item:<id>` holds to `item:<reparentTo>` when the successor is open (letting `releaseWaitersOnClose` release them when the successor is already finished), and record optional `reparented_to` / `reparented_dependents` on the close event.** | Mutating `item_edges` with raw SQL bypassing `SetDepsBy`, leaving stale `waiting_on: item:<closedID>` pointers on open-successor reparents, or performing multi-transaction CLI loops. | Designer, 2026-12-22 | Guarantees atomicity (via enclosing transaction rollback), edge deduplication, accurate waiter metadata, and `UpdateKind` (`"item.update"`) plus newly-added `DepKind` (`"item.dep"`) audit history. |
| <a id="D-CRS4"></a>`D-CRS4` | **Deliver in one slice updating `tools/tillr-item/item/lifecycle.go`, `tools/tillr-item/internal/cli/cli.go`, `tools/tillr-item/README.md`, `tools/tillr-item/lifecycle_test.go`, and syncing `yolo-packs/tillr/` via `just pack-sync`.** | Splitting CLI flag and library support across separate items. | Designer, 2026-12-22 | Single cohesive user-facing feature with atomic tests, docs, and pack mirror. |
