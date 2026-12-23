---
title: "Prevent companion-plan placement gaps from breaking roadmap sync and align dry-run parity"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - tillr-item
  - sync
  - roadmap
  - placement
  - design
summary: "Skip placeFrom for items that already received a deterministic roadmap rank in planRoadmapRanks while still recording derived_from; fix betweenKeys full-interval search and full-sync scopedInsertionKeys fallbacks without rewriting roadmap-governed ranks; make genuinely exhausted placement refusals actionable while preserving the exit-1 empty-stdout stderr contract; and run the same rank-placement model in dry-run preview across full syncs, scoped syncs, and design/companion-plan creates."
depends-on:
  - ../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional
vantage:
  status-chip: true
---

# Prevent companion-plan placement gaps from breaking roadmap sync and align dry-run parity

**Status:** 2026-12-23. Decided; not built. [`D-CPG1`](#D-CPG1) through [`D-CPG4`](#D-CPG4) in the [Decision Ledger](#5-decision-ledger) are the designer's decisions, made in answer to an operator-filed request, and the owner may overturn any of them. They follow the standing owner policy in [Roadmap-governed priority](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) (settled 2026-12-03).

> **In short.** Companion-plan sync hits false `placement-gap-exhausted` refusals and dry-run/live disagreement for four concrete reasons: live `Sync` calls `placeFrom` even after `planRoadmapRanks` already assigned a deterministic `r-` rank; `betweenKeys` stops at 64-byte `"m"` suffixes instead of using the rest of the lexical interval while `scopedInsertionKeys` skips its terminal-prefix fallback on full syncs (`allowed == nil`); genuine `placement-gap-exhausted` refusals omit source, boundary, and remediation details; and `previewScopedRanks` skips both `plan.allowed == nil` and `plan.designMirror` creates/updates, so `--dry-run` misses every companion-plan task and every full-sync gap check.

**Needs your ruling:** None. Protecting roadmap-governed ranks is settled by the 2026-12-03 owner ruling in [Roadmap-governed priority](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional), the drain's refusal contract is established in `21a82eaf`, and the allocation and preview parity fixes follow directly from those constraints and standard engineering practice.

---

## 1. Diagnosis on `217b2a2ce686`

Inspected on `217b2a2ce686` on 2026-12-23 after an operator-filed request reported `tillr-item sync --roadmap docs/roadmap.md --json` exiting 1 with empty stdout and stderr `cannot place item "item-tasks-reliability-campaign-rc1" without changing a roadmap rank`:

1. **Roadmap-governed companion-plan tasks are placed twice.** In [`tools/tillr-item/item/sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go), `planRoadmapRanks` already appends `dm.companion.tasksByParent[target]` right after `designByTarget[target]` (`item-design-<slug>`), recording `out.governingFile[tid] = d.Path` and assigning deterministic middle-band keys (`r-00010`, `r-00020`, …) to every active non-parked task. Yet `planCompanionPlans` in [`tools/tillr-item/item/companion_sync.go`](../../tools/tillr-item/item/companion_sync.go) still emits `sourcePlacement{id, designItemID(parent)}`, and `Sync` in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) still calls `placeFrom` for every created placement regardless of whether `plan.roadmap.ranks[p.id]` already assigned its deterministic rank. On a healthy source this rewrites a canonical `r-` key into a suffixed key (for example `r-00200m`), causing unnecessary rank churn on the next sync; on a finished, tied, or crowded source next to a roadmap-governed row it trips `placement-gap-exhausted`.
2. **Non-roadmap `from` placement falsely exhausts open lexical gaps and skips terminal-source fallback on full syncs.** In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go):
   - `betweenKeys` tries `lo + "m"` first; once `len(lo)` reaches 64 bytes against an upper bound differing by 1 at `common` (for example `r-00050` plus 57 `'m'`s against `r-00060`), the `common < len(lo)` branch sees `b - a == 1` and returns `("", false)` without inspecting `lo[common+1:]`, even though shorter keys such as `r-0005h` sit strictly between `lo` and `hi`. Separately, the `b - a > 1` branch returns a midpoint without checking `len(candidate) <= 64`.
   - `scopedInsertionKeys` short-circuits on `if allowed == nil || ...` before trying `tiedRunKeysBefore` and the `allTerminalBefore` below-tie placement. As a result, when a terminal source shares an old roadmap rank with an active roadmap-governed neighbor and ID order does not sit between them, a narrowed sync (`allowed != nil`) places the new item cleanly below the tie without touching any roadmap row, whereas a full sync (`allowed == nil`) immediately returns an empty non-nil slice and refuses with `placement-gap-exhausted`.
3. **Genuine `placement-gap-exhausted` refusals are not actionable.** `placeFrom` ([`tools/tillr-item/item/sync_from.go`](../../tools/tillr-item/item/sync_from.go)), `insertOrdered` ([`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go)), and `previewScopedRanks` ([`tools/tillr-item/item/sync_scope_preview.go`](../../tools/tillr-item/item/sync_scope_preview.go)) emit only `cannot place item %q without changing a roadmap rank`, omitting the rule token, the `from` source item, the blocking roadmap boundary item(s) and rank(s), and any remediation step.
4. **Dry-run preview skips full syncs and ignores design and companion-plan mirrors.** In [`tools/tillr-item/item/sync_scope_preview.go`](../../tools/tillr-item/item/sync_scope_preview.go), `previewScopedRanks` returns `nil` at entry whenever `plan.allowed == nil` (introduced in `8b010650` before `34eb4ed0` added roadmap-bounded `intervalInsertionKeys` and `placement-gap-exhausted`), so full-sync dry runs never run the rank-exhaustion check. Even when `plan.allowed != nil` (such as `--roadmap docs/roadmap.md --dry-run`), `previewScopedRanks` populates `all` and `created` only from `writes` (`fileWrites` from item blocks) and never from `plan.designMirror.creates`, `plan.designMirror.updates`, `plan.designMirror.resolves`, `plan.designMirror.closes`, or `plan.roadmap.governingFile`. Every companion-plan task therefore has `created[p.id] == false` in dry-run preview and is silently skipped. `previewPlacements` in [`tools/tillr-item/item/sync_placement_report.go`](../../tools/tillr-item/item/sync_placement_report.go) likewise populates `payloads` and `newIDs` only from `writes`.

---

## 2. Settled contract

### 2.1 Skip `placeFrom` for items already ranked by `planRoadmapRanks` (`D-CPG1`)

When a sync assigns an item a deterministic roadmap rank (`plan.roadmap.ranks[p.id] != ""`):

- **Keep lineage:** `Sync` still calls `writeDerivedFromIfTargetExists` so newly created companion-plan tasks keep their `derived_from` edge to `item-design-<slug>`.
- **Skip `placeFrom`:** `Sync` does **not** call `placeFrom` for any placement whose `plan.roadmap.ranks[p.id]` is non-empty, because `planRoadmapRanks` already placed the task directly after its parent design in deterministic middle-band roadmap order (`r-00010`, `r-00020`, …) with `roadmap_file` set.
- **Consistent placement reporting:** In both `Sync` (`tools/tillr-item/item/sync.go`) and `previewPlacements` (`tools/tillr-item/item/sync_placement_report.go`), an item placed by `plan.roadmap.ranks` keeps its roadmap-band entry in `report.Placed` (`From: ""`) rather than attributing a skipped `placeFrom` move, so dry-run and live `Placed` outputs agree.

This satisfies [Roadmap-governed priority](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) (2026-12-03): roadmap-backed companion-plan tasks land directly at their canonical `r-` ranks with zero rank churn on subsequent syncs and never collide with a finished or crowded parent source rank.

**Rejected:** allowing `placeFrom` to rewrite `plan.roadmap.ranks[p.id]` or to respace neighboring roadmap ranks. Rewriting the task's own canonical `r-` rank breaks zero-write idempotency on the next sync, and rewriting neighboring roadmap ranks contradicts the standing owner ruling and `34eb4ed0`.

### 2.2 Full-space lexical allocation and full-sync fallback parity without touching roadmap ranks (`D-CPG2`)

When `plan.roadmap.ranks[p.id] == ""` (for example, an unscoped sync without configured roadmaps, a partial document sync, or a non-roadmap companion plan or item block whose `from` source sits near existing roadmap-governed rows in the store), `placeFrom` and `insertOrdered` still run and enforce strict roadmap protection:

- **Hard boundary invariant preserved:** Every row with `orderedItem.roadmap == true` (`roadmap_file != ""`) keeps its stored rank unchanged. Neither `intervalInsertionKeys`, `tiedRunKeys`, nor `tiedRunKeysBefore` may rewrite a roadmap-governed row. Non-roadmap local respacing (`intervalInsertionKeys`) continues to rewrite only writable non-roadmap rows in the narrowest interval that fits while preserving their relative order.
- **`betweenKeys` full-interval search and uniform 64-byte cap:** In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go):
  1. Keep the `b - a > 1` midpoint branch bounded by `len(candidate) <= 64`.
  2. When `common < len(lo)` and `b - a == 1` (adjacent characters at the first differing byte), scan `i` from `common + 1` through `len(lo) - 1`. At the first index where `digit := strings.IndexByte(alphabet, lo[i])` is strictly less than `last := len(alphabet) - 1`, form `candidate := lo[:i] + string(alphabet[(digit+last+1)/2])`. Because `lo[common] < hi[common]`, any string starting with `lo[:common+1]` that exceeds `lo` is strictly less than `hi`; return `(candidate, true)` when `len(candidate) <= 64`.
  3. Keep the prefix branch (`common == len(lo)`) unchanged so genuinely empty lexical prefixes such as `("a", "a0")` under `RankAlphabet` continue to trigger local respacing rather than inventing out-of-alphabet keys.
- **Full-sync parity in `scopedInsertionKeys`:** In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go), change the early-return guard from `if allowed == nil || (len(keys) > 0 && ...)` to return early only when `len(keys) > 0 && (allowed == nil || scopedPlacementRefusal(...) == nil)`. When `len(keys) == 0` (exhausted gap) on a full sync (`allowed == nil`), `scopedInsertionKeys` then tries:
  1. `tiedRunKeysBefore(rest, pos)` (which returns `nil` if any tied row before `pos` has `roadmap == true`, preserving roadmap boundaries), and
  2. the existing `allTerminalBefore` check, placing `target` at `betweenKeys(lo, tie)` below the tie when every tied row before `pos` is terminal (`!InOrder(rest[i].state)`), leaving every roadmap and active row untouched.

**Rejected:** silently falling back to appending the item at the end of the queue when a non-roadmap `from` gap is genuinely unplaceable. Silent append would violate explicit `from` ordering without telling the operator and violates the repository's no-silent-fallback principle.

### 2.3 Actionable `placement-gap-exhausted` refusal preserving `21a82eaf` (`D-CPG3`)

When `plan.roadmap.ranks[p.id] == ""` and every roadmap-preserving allocation in [`D-CPG2`](#D-CPG2) fails (`keys != nil && len(keys) == 0`), `placeFrom`, `insertOrdered`, and dry-run preview all return the same `Rejectionf("placement-gap-exhausted", id, ...)` refusal through one shared formatting helper:

- **Diagnostic content:** The message includes the rule token `placement-gap-exhausted`, the target item id, the source item id when `from != ""`, the blocking neighbor item id(s) and rank(s) at `pos-1` / `pos` (highlighting which are roadmap-governed), and a concrete next action (run a roadmap sync so roadmap-governed items receive canonical `r-` ranks, or move/re-rank the conflicting non-roadmap or terminal boundary).
- **CLI exit and stream contract preserved:** Whole-sync placement refusals continue to exit 1 with **empty stdout** and the refusal line on **stderr** (including when `--json` is passed), matching `ProcessSteps.Sync` in [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go) (landed in `21a82eaf`), which treats exit 1 with empty stdout as `SyncRefusedError` and exit 1 with a JSON `SyncReport` on stdout as partial-success findings.

### 2.4 Dry-run and live placement feasibility parity (`D-CPG4`)

Dry-run preview (`Sync` with `tx == nil`, calling `previewPlacements` -> `previewScopedRanks`) must agree with live `Sync` on placement feasibility for every starting store, across both full syncs (`plan.allowed == nil`) and scoped/partial syncs (`plan.allowed != nil`), and across both item blocks and design/companion-plan mirrors:

- **Always run rank-feasibility preview:** Remove the `if plan.allowed == nil { return nil }` early return from `previewScopedRanks` ([`tools/tillr-item/item/sync_scope_preview.go`](../../tools/tillr-item/item/sync_scope_preview.go)). `scopedPlacementRefusal` ([`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go)) already returns `nil` when `allowed == nil`, so full-sync dry runs enforce `placement-gap-exhausted` without triggering scoped-unread refusals.
- **Model the complete pre-`placeFrom` state:** Seed `previewScopedRanks` (and `payloads`/`newIDs` in `previewPlacements` in [`tools/tillr-item/item/sync_placement_report.go`](../../tools/tillr-item/item/sync_placement_report.go)) with every state, rank, and `roadmap` change that live `Sync` applies before running `plan.placements`:
  1. accepted item-block `writes`;
  2. `plan.designMirror.creates` and `plan.designMirror.updates` (including companion-plan tasks, setting `created[id]`, `state`, `rank` from `plan.roadmap.ranks` or `appendRank`, `rank = ""` when blocked/parked, and `roadmap` from `plan.roadmap.governingFile`);
  3. `plan.designMirror.resolves` and `plan.designMirror.closes` (updating `state` to the target finished/closed state);
  4. `plan.roadmap.governingFile` / `plan.roadmap.ranks` updates on existing unchanged roadmap-governed rows (and clearing `roadmap` on unscoped non-roadmap syncs where live `Sync` clears `roadmap_file`, keeping design items whose governing roadmap was not mirrored);
  5. parked items (`rank = ""`).
- **Share the `plan.placements` loop rule:** Skip `p` when `plan.roadmap.ranks[p.id] != ""` (matching [`D-CPG1`](#D-CPG1)), and for every remaining created in-order `p.from != ""` placement run the exact same `scopedInsertionKeys`, shared actionable `placement-gap-exhausted` refusal helper, and `scopedPlacementRefusal` checks as `placeFrom`.

---

## 3. Invariants and failure modes

1. **Roadmap rank immutability:** No `placeFrom` or `insertOrdered` call changes `items.rank` on any row where `roadmap_file != ""`.
2. **Idempotent roadmap sync:** A second `tillr-item sync --roadmap ...` after importing a companion plan writes zero rank updates when roadmap order is unchanged.
3. **Dry-run/live feasibility equivalence:** Given the same starting store and `SyncInput`, `Sync` with `tx == nil` (`--dry-run`) and `Sync` with a write `tx` either both succeed with the same `Placed` items or both refuse with `placement-gap-exhausted` (and identical error message).
4. **Transactional rollback on live refusal:** A live `placement-gap-exhausted` refusal aborts the write transaction so the store is unchanged and `tillr-item sync --json` exits 1 with empty stdout and the actionable diagnostic on stderr.
5. **Pack mirror parity:** Mirror any changed files under `tools/tillr-item/` into `yolo-packs/tillr/` via `just pack-sync` in the build commit.

---

## 4. Build scope and verification

- **Implementation files:** `tools/tillr-item/item/sync.go`, `tools/tillr-item/item/place.go`, `tools/tillr-item/item/sync_from.go`, `tools/tillr-item/item/sync_scope_preview.go`, `tools/tillr-item/item/sync_placement_report.go` (plus synced pack mirror).
- **Failing-first regression tests** (using synthetic disposable stores in `tools/tillr-item/item/` — never reading a live repository store):
  1. **Roadmap-governed companion-plan task with tied/crowded parent source:** A roadmap-linked design item (including a terminal or tied-rank parent design) with companion-plan tasks imports cleanly under `--roadmap` sync, keeps every roadmap-governed rank intact (zero rank churn on a repeat sync), records `derived_from`, and agrees between `--dry-run` and live sync.
  2. **Non-roadmap `from` placement in a 64-byte gap between adjacent roadmap ranks (`r-00050` / `r-00060`) and beside a terminal source tied with a roadmap item:** Full sync (`allowed == nil`) and narrowed sync (`allowed != nil`) both place the task without modifying any roadmap-governed rank, and `--dry-run` matches live sync.
  3. **Genuinely unplaceable roadmap-bounded gap (for example two active roadmap-governed items sharing a rank where target ID does not sort between them, or two roadmap-governed items at `"a"` and `"a0"`):** Both `--dry-run` and live sync (full and scoped) refuse with `placement-gap-exhausted`, the message names the target, source, blocking roadmap neighbor(s)/rank(s), and remediation, no store row changes, and CLI `tillr-item sync --json` exits 1 with empty stdout and the diagnostic on stderr.
- **Out of scope:** `tillr-drain` refusal handling (already shipped in `21a82eaf`) and changing how `planRoadmapRanks` formats `r-%05d` keys.

---

## 5. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-CPG1"></a>`D-CPG1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** When `plan.roadmap.ranks[p.id] != ""`, live `Sync` still writes `derived_from` (`writeDerivedFromIfTargetExists`), and both live `Sync` and dry-run preview skip `placeFrom` (with dry-run writing nothing and matching `Sync`'s roadmap-band `Placed` entry), keeping the item's deterministic roadmap rank. **Rejected:** letting `placeFrom` overwrite `r-` ranks or respace roadmap neighbors. | 2026-12-23, designer | Follows the 2026-12-03 standing owner ruling ([Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)): eliminates canonical rank churn and false `placement-gap-exhausted` failures on roadmap-governed companion-plan tasks. |
| <a id="D-CPG2"></a>`D-CPG2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** For non-roadmap `from` placements (`plan.roadmap.ranks[p.id] == ""`), keep roadmap-governed rows (`roadmap == true`) strictly immutable; extend `betweenKeys` (`common < len(lo)`, `b - a == 1`) to search `lo[common+1:]` for a character below the alphabet max while enforcing `len <= 64` uniformly; and run `tiedRunKeysBefore` and `allTerminalBefore` in `scopedInsertionKeys` whenever `len(keys) == 0`, including on full syncs (`allowed == nil`). **Rejected:** silent append fallback on unplaceable gaps. | 2026-12-23, designer | Removes artificial 57-key gap exhaustion and full-vs-scoped fallback asymmetry while preserving strict roadmap rank protection and no silent fallbacks. |
| <a id="D-CPG3"></a>`D-CPG3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** When no roadmap-preserving rank exists, share one actionable `placement-gap-exhausted` formatter across `placeFrom`, `insertOrdered`, and preview naming rule, target, source, blocking roadmap neighbor(s)/rank(s), and remediation; keep CLI whole-sync refusal as exit 1 with empty stdout and diagnostic on stderr even under `--json`. | 2026-12-23, designer | Gives operators a consistent actionable refusal while preserving `tillr-drain`'s `SyncRefusedError` contract established in `21a82eaf`. |
| <a id="D-CPG4"></a>`D-CPG4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Remove `if plan.allowed == nil { return nil }` from `previewScopedRanks` and seed preview (`previewScopedRanks` and `previewPlacements`) with `plan.designMirror.creates`, `updates`, `resolves`, `closes`, `plan.roadmap.governingFile`, and `plan.roadmap.ranks` before running the shared `plan.placements` loop. | 2026-12-23, designer | Guarantees identical placement feasibility between `--dry-run` and live `Sync` on the same starting store across full syncs, scoped syncs, item blocks, and companion plans. |
