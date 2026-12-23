---
title: "Full-space tail and balanced interval rank allocation for placement-gap-exhausted settlement faults"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - tillr-item
  - tillr-drain
  - placement
  - settle-failed
  - design
summary: "Fix false placement-gap-exhausted refusals during item placement (including request filing inside run settlement) by extending betweenKeys for open-ended tail allocation when lo reaches 64 bytes and for bounded suffix/prefix intervals, replacing sequential 'm'-append respacing in intervalInsertionKeys and targetPreservingInsertionKeys with balanced binary-bisection key allocation, letting unrankedTailKeys respace the non-roadmap ranked prefix before refusing, and preserving full-sync fallback parity in scopedInsertionKeys while keeping every roadmap-governed rank immutable and verifying automatic settle-failed clearing and candidate recovery."
depends-on:
  - ../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional
  - ./companion-plan-placement-gap-parity.md
  - ../reference/tillr-request-amendment.md
vantage:
  status-chip: true
---

# Full-space tail and balanced interval rank allocation for `placement-gap-exhausted` settlement faults

**Status:** 2026-12-23. Decided; not built. [`D-PGT1`](#D-PGT1) through [`D-PGT4`](#D-PGT4) in the [Decision Ledger](#5-decision-ledger) are the designer's decisions, made in answer to a drain-filed `settle-failed` defect request, and the owner may overturn any of them. No new owner ruling is quoted here; they follow the standing 2026-12-03 owner policy in [Roadmap-governed priority](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) and the routine-hold policy in [The whale is optional: abolish `operator_next`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next).

> **In short.** Run settlement that files a request (`item.FileRequest` -> `insertRequest` -> `Place` -> `PlaceWhy` -> `insertOrdered`) fails with `settle: cannot place item "<id>" without changing a roadmap rank` (`placement-gap-exhausted`) when lexical rank allocation falsely runs out of room under the 64-byte cap. In `tools/tillr-item/item/place.go`, `betweenKeys(lo, "")` only appends `"m"` and fails after 57 sequential tail appends past an `r-XXXXX` roadmap key; `intervalInsertionKeys` respaces `width` items by calling `betweenKeys(cursor, hi)` sequentially (repeating the same 57-key ceiling on open tails and packing bounded intervals into 64-byte `"m"` chains); and `unrankedTailKeys` returns a hard refusal `[]string{}` without attempting prefix respacing. Extending `betweenKeys` across the full lexical space of `(lo, ∞)` and `(lo, hi)`, replacing sequential interval respacing with balanced binary bisection, and letting `unrankedTailKeys` respace the non-roadmap ranked prefix eliminate false `placement-gap-exhausted` failures while keeping every roadmap-governed rank strictly immutable. In `tools/tillr-drain/`, automatic clearing and candidate re-settlement of the resulting `settle-failed` hold are already wired (`clearLandedItemFaults`, `releasePreUpgradeSettleFaults`, and `recoverClearedSettleFaultCandidates`) and are verified by a regression test.

**Needs your ruling:** None. Roadmap rank immutability is settled by the 2026-12-03 owner ruling ([Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)), routine machinery holds are settled to resolve inside `tillr` ([Section 1.1](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)), and the lexical allocation and balanced respacing algorithms follow directly from those invariants and standard engineering practice.

**Reads with:** [Prevent companion-plan placement gaps from breaking roadmap sync and align dry-run parity](./companion-plan-placement-gap-parity.md) (`D-CPG2`) and [Request amendment](../reference/tillr-request-amendment.md) ([principles P1 to P8](../reference/tillr-request-amendment.md#11-standing-principles)).

---

## 1. Diagnosis on `4d6734c6`

Inspected directly on `4d6734c6` on 2026-12-23 after a drain-filed defect request reported a split-part settlement hitting `settle-failed` with detail `settle: cannot place item "item-request-1b4dc56810" without changing a roadmap rank`:

1. **How a `settle-failed` hold gets that exact detail.** In [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go), `(*Loop).holdExaminationFailure` records `ReasonSettleFailed` (`"settle-failed"`, defined in [`tools/tillr-drain/internal/runhistory/item_fault.go`](../../tools/tillr-drain/internal/runhistory/item_fault.go)) with `detail = fmt.Sprintf("%s: %s", step, cause)` (`step = ActionSettle`, `"settle"`). The exact message `cannot place item %q without changing a roadmap rank` (`placement-gap-exhausted`) is emitted in only three production functions: `insertOrdered` ([`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go)), `placeFrom` ([`tools/tillr-item/item/sync_from.go`](../../tools/tillr-item/item/sync_from.go)), and `previewScopedRanks` ([`tools/tillr-item/item/sync_scope_preview.go`](../../tools/tillr-item/item/sync_scope_preview.go)). During run settlement, filing a request (`outsidework.SettleContinueWithPolicy` / `SettleSurfaceBlockWithPolicy` -> `item.RecordOutsideWork`, `SettleOutsideWorkTriageWithPolicy`, or `amendment.RecordAmendment` -> `recordDeferrals`) enters `item.FileRequest` -> `insertRequest` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)) -> `Place` -> `PlaceWhy` -> `insertOrdered` ([`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go)), most commonly with `Destination{To: "last"}` (and with triage-parsed `first`, `last`, `before`, or `after` destinations in `SettleOutsideWorkTriageWithPolicy`).
2. **Open-ended tail placement (`hi == ""`) hits a hard 57-item ceiling after a roadmap rank.** In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go), `betweenKeys` handles `hi == ""` with `key := lo + "m"; return key, len(key) <= 64`. Because canonical roadmap ranks have 7 bytes (`r-00500`), appending 57 non-roadmap requests via `Destination{To: "last"}` produces a 64-byte tail rank (`r-00500` plus 57 `'m'`s). On the 58th append, `betweenKeys(lo, "")` returns `(lo + "m", false)` — the 65-byte candidate paired with `ok == false` — failing placement even though `(lo, ∞)` over `RankAlphabet` (`0-9a-z`) holds more than $10^{90}$ unused keys of length at most 64.
3. **Sequential respacing in `intervalInsertionKeys` repeats the exact same ceiling.** When `betweenKeys` returns false, `intervalInsertionKeys` ([`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go)) tries widening windows `(start, end)` around `pos`, skipping any window containing a `roadmap == true` row. Inside each window, however, it allocates `width` keys by looping `next, ok := betweenKeys(cursor, hi)` sequentially. When `hi == ""` (any window reaching the tail), calling `betweenKeys(cursor, "")` `width` times again appends `'m'` on every step, so respacing the entire non-roadmap tail after `r-00500` still fails whenever `width > 57`. Once widening reaches the last roadmap-governed row (`rest[index].roadmap == true`), `intervalInsertionKeys` cannot widen further and returns `[]string{}`, producing `placement-gap-exhausted`. In bounded intervals (`hi != ""`), sequential `'m'` appending similarly wastes key length instead of spreading `width` keys evenly across `(lo, hi)`.
4. **`unrankedTailKeys` short-circuits to a hard refusal without trying prefix respacing.** In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go), when any unranked item (`rank == ""`) sits at the end of `rest` and `pos >= start`, `unrankedTailKeys` calls `betweenKeys(lo, "")` once and immediately returns `[]string{}` on failure — bypassing `intervalInsertionKeys` completely even when the ranked non-roadmap prefix `rest[:start]` has ample room to respace without touching any roadmap row.
5. **Bounded `betweenKeys(lo, hi)` and `scopedInsertionKeys` gaps already identified in `D-CPG2` are not yet built on `4d6734c6`.** In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go), `betweenKeys` still returns `("", false)` when `common < len(lo)` and `b - a == 1` (without scanning `lo[common+1:]` or checking `hi[:common+1]`), still omits a 64-byte check on `b - a > 1`, and `scopedInsertionKeys` still short-circuits on `allowed == nil` before `tiedRunKeysBefore` and `allTerminalBefore`.
6. **Automatic clearing of `settle-failed` already exists in `tools/tillr-drain/`.** On `4d6734c6`:
   - `appendItemFaultTx` -> `fileRoutineHoldDefectTx` ([`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)) binds routine `settle-failed` faults to a deduplicated defect item (`ClearKind = "item"`, `ClearItem = <defect-id>`), and `clearLandedItemFaults` (`tools/tillr-drain/drain/pass.go` -> `itemfaultclear.Sweep` in [`tools/tillr-drain/internal/itemfaultclear/itemfaultclear.go`](../../tools/tillr-drain/internal/itemfaultclear/itemfaultclear.go)) clears the hold automatically once the defect lands and the live drain binary contains its commit (`rollHeld`).
   - `releasePreUpgradeSettleFaults` (`tools/tillr-drain/drain/pass.go` -> `selfheal.ReleasePreUpgradeSettleFaults` in [`tools/tillr-drain/internal/selfheal/self_heal.go`](../../tools/tillr-drain/internal/selfheal/self_heal.go)) clears pre-upgrade infrastructure `settle-failed` holds whenever the rolled `tillr-drain` build hash changes (`isInfraSettleFault` returns true for every `settle-failed` fault except repeated read-only worktree violations).
   - `recoverClearedSettleFaultCandidates` (`tools/tillr-drain/drain/pass.go` -> [`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)) restores eligible cleared `settle-failed` pinned candidates for re-settlement so the item settles cleanly without re-running the worker.

---

## 2. Settled contract

### 2.1 Full-space `betweenKeys` for open tails and bounded gaps (`D-PGT1`)

In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go), preserve the existing 64-byte maximum key length and `validRankChars` / `RankAlphabet` ordering while extending `betweenKeys(lo, hi)` so it never falsely exhausts open lexical space:

1. **Open upper bound (`hi == ""`):**
   - Keep `if key := lo + "m"; len(key) <= 64 { return key, true }` so short tail appends retain their existing keys.
   - When `len(lo) >= 64` (so `lo + "m"` would exceed 64 bytes), select `alphabet := RankAlphabet` (or `validRankChars` when `strings.ContainsRune(lo, '-')`), set `last := len(alphabet) - 1` (`'z'`), and scan `i` from `0` through `len(lo) - 1`. At the first index where `digit := strings.IndexByte(alphabet, lo[i])` satisfies `digit >= 0 && digit < last`, form `candidate := lo[:i] + string(alphabet[(digit+last+1)/2])`. Because `(digit+last+1)/2 > digit`, `candidate` is strictly greater than `lo` and uses only `RankAlphabet` bytes (never `'-'`). Return `(candidate, true)` when `len(candidate) <= 64`. Return `("", false)` only when every character in the first 64 bytes of `lo` is already `'z'`.
2. **Bounded gap (`hi != ""`):**
   - Keep `if lo >= hi { return "", false }` and `if candidate := lo + "m"; candidate < hi && len(candidate) <= 64 { return candidate, true }`.
   - When `common < len(lo)`:
     - For `b - a > 1`: return `(lo[:common] + string(alphabet[(a+b)/2]), true)` only when `len(candidate) <= 64` (matching [`D-CPG2`](./companion-plan-placement-gap-parity.md#D-CPG2)).
     - For `b - a == 1`:
       1. Scan `i` from `common + 1` through `len(lo) - 1`; at the first index where `digit := strings.IndexByte(alphabet, lo[i])` satisfies `digit >= 0 && digit < last`, return `(lo[:i] + string(alphabet[(digit+last+1)/2]), true)` when `len(candidate) <= 64` (matching [`D-CPG2`](./companion-plan-placement-gap-parity.md#D-CPG2)).
       2. If every suffix byte of `lo[common+1:]` is already `'z'` (or `lo` has no suffix past `common`) and `len(hi) > common + 1`, return `(hi[:common+1], true)` when `common + 1 <= 64` (for example, `lo = "r-0005" + 58*'z'` and `hi = "r-00060"` yield `"r-0006"`, which satisfies `lo < "r-0006" < hi`).
   - When `common == len(lo)` (strict prefix):
     1. Keep the scan of `i` from `common` through `len(hi) - 1` for `digit > 0`, preferring `hi[:i] + string(alphabet[(digit-1)/2]) + "m"` when its length is `<= 64`, and falling back to `hi[:i] + string(alphabet[(digit-1)/2])` (length `i + 1 <= 64`) when appending `"m"` would reach 65 bytes.
     2. If every byte in `hi[common:]` is `alphabet[0]` (so no `digit > 0` exists) and `len(hi) > common + 1`, return `(hi[:common+1], true)` when `common + 1 <= 64` (for example, `("a", "a00")` yields `"a0"`, and `("", "00")` yields `"0"`, both strictly between `lo` and `hi`). Only when `len(hi) == common + 1` and `hi[common] == alphabet[0]` (genuinely empty prefixes such as `("a", "a0")` or `("", "0")` under `RankAlphabet`, or `("r-", "r--")` under `validRankChars`) does `betweenKeys` return `("", false)`.

**Rejected:** removing the 64-byte key length cap or silently appending past a genuinely crowded bounded slot. Keeping the 64-byte cap prevents unbounded key growth, and advancing within `(lo, ∞)` or `(lo, hi)` preserves exact requested ordering with zero silent fallbacks.

### 2.2 Balanced multi-key interval allocation in `intervalInsertionKeys` and `targetPreservingInsertionKeys` (`D-PGT2`)

In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go), add a pure helper `allocateIntervalKeys(lo, hi string, count int) ([]string, bool)` that allocates `count` strictly ascending keys inside `(lo, hi)` (or `(lo, ∞)` when `hi == ""`) by recursive binary bisection:

- Base case `count == 0`: return `(nil, true)`.
- Recursive step for `dst` of length `n > 0`: choose `mid := n / 2`, compute `key, ok := betweenKeys(l, h)`; if `!ok`, return `false`; set `dst[mid] = key` and recurse on `(l, key, dst[:mid])` and `(key, h, dst[mid+1:])`.

Use `allocateIntervalKeys` in both interval respacers while keeping the hard roadmap-boundary invariant (`rest[index].roadmap == true` rows are never rewritten):

- **`intervalInsertionKeys`:** For each candidate `(start, end)` window, first verify that no existing item `i != pos` in `[start, end)` has `rest[index].roadmap == true`. Then call `fresh, ok := allocateIntervalKeys(lo, hi, width)` instead of looping `betweenKeys(cursor, hi)` sequentially.
- **`targetPreservingInsertionKeys`:** After verifying no `i != pos` in `[start, end)` has `rest[index].roadmap == true`, allocate `left` with `allocateIntervalKeys(lo, target.rank, pos-start)` and `right` with `allocateIntervalKeys(target.rank, hi, end-pos-1)`, keeping `keys[pos] = target.rank`.

With binary bisection, respacing `N` non-roadmap items produces keys of depth $\lceil \log_2(N+1) \rceil$ (for example, under 20 bytes for 100 items and under 30 bytes for 10,000 items), leaving wide sparse gaps between adjacent items for subsequent $O(1)$ placements.

**Rejected:** keeping sequential `betweenKeys(cursor, hi)` inside `intervalInsertionKeys`. Sequential allocation degenerates into linear `"m"` chains and forces repeated respacing on every subsequent insert.

### 2.3 Prefix-respacing fallback in `unrankedTailKeys` and full-sync `scopedInsertionKeys` parity (`D-PGT3`)

In [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go):

1. **`unrankedTailKeys`:** Pass `target` into `unrankedTailKeys(target, rest, pos)`. Keep the fast path `betweenKeys(lo, "")` that assigns only `target` a key above the ranked prefix while leaving every unranked row in `rest[start:]` empty (`""`). When `betweenKeys(lo, "")` returns `false` (for example, `rest[start-1]` is a non-roadmap row saturated at 64 `'z'`s), call `prefixKeys := intervalInsertionKeys(target, rest[:start], start, false)` before refusing:
   - If `len(prefixKeys) == 0` (no writable non-roadmap prefix can be respaced without changing a roadmap rank), return `[]string{}` (hard refusal, unchanged).
   - Otherwise, splice `prefixKeys[:start]` for `rest[:start]`, keep every unranked item in `rest[start:]` at `""`, and place `prefixKeys[start]` at `keys[pos]`.
2. **`scopedInsertionKeys` full-sync parity:** Match [`D-CPG2`](./companion-plan-placement-gap-parity.md#D-CPG2) by guarding the early return on `len(keys) > 0 && (allowed == nil || scopedPlacementRefusal(...) == nil)` so full syncs and `PlaceWhy` (`allowed == nil`) also try `tiedRunKeysBefore` and `allTerminalBefore` whenever `len(keys) == 0`, without modifying any `roadmap == true` row.

### 2.4 Scope boundary, pack mirror, and automatic `settle-failed` clearing verification (`D-PGT4`)

- **No redundant clearing machinery in `tools/tillr-drain/`.** `clearLandedItemFaults` (`itemfaultclear.Sweep`), `releasePreUpgradeSettleFaults` (`selfheal.ReleasePreUpgradeSettleFaults`), and `recoverClearedSettleFaultCandidates` already clear `settle-failed` automatically after this fix lands and rolls, and re-settle eligible pinned candidates. Do not add a second competing `settle-failed` clearing path or weaken `isInfraSettleFault`.
- **Keep companion-plan `sync` changes separate (`P3`).** `D-CPG1`, `D-CPG3`, and `D-CPG4` in [`docs/design/companion-plan-placement-gap-parity.md`](./companion-plan-placement-gap-parity.md) (`sync.go` roadmap-ranked `placeFrom` skip, actionable `Sync` refusal text, and `--dry-run` preview parity) belong to their own item and are out of scope here. The shared `place.go` fixes (`D-PGT1`–`D-PGT3`) are strictly compatible with `D-CPG2`.
- **Pack mirror parity:** Because `tools/tillr-item/item/place.go` changes, sync the pack mirror (`just pack-sync`) in the build commit.

---

## 3. Invariants and failure modes

1. **Strict roadmap rank immutability:** No `Place`, `PlaceWhy`, `insertOrdered`, `intervalInsertionKeys`, `targetPreservingInsertionKeys`, `unrankedTailKeys`, or `scopedInsertionKeys` path ever modifies `items.rank` on any row with `roadmap_file != ""`.
2. **Strict monotonic order and 64-byte cap:** Every key returned by `betweenKeys` and `allocateIntervalKeys` belongs to `validRankChars`, has length `1..64`, and satisfies `lo < keys[0] < ... < keys[n-1]` (and `< hi` when `hi != ""`).
3. **Unranked rows stay unranked:** `unrankedTailKeys` never assigns non-empty ranks to unrelated unranked rows in `rest[start:]`.
4. **Genuinely unplaceable roadmap boundaries still refuse cleanly:** Two active roadmap-governed rows sharing the same rank where `target.id` does not sort between them, or two roadmap-governed rows at `("a", "a0")`, still return `placement-gap-exhausted` with zero store mutations.

---

## 4. Build scope and verification

- **Implementation files:** `tools/tillr-item/item/place.go` (plus synced pack mirror under `yolo-packs/tillr/` via `just pack-sync`).
- **Failing-first regression tests** (using synthetic disposable stores — never reading a live repository store):
  1. **Tail append past 64 bytes (`tools/tillr-item/item/place_test.go`):** Starting from a store whose last roadmap-governed item has rank `r-00500`, file/place 70+ non-roadmap requests sequentially with `Destination{To: "last"}` (including multi-request filing inside one transaction and a store whose tail already sits at `r-00500` + 57 `'m'`s and at 64 `'z'`s). Assert every placement succeeds, all ranks are strictly increasing and `<= 64` bytes, and every roadmap-governed rank is unchanged.
  2. **Balanced interval respacing and bounded `betweenKeys` (`tools/tillr-item/item/place_test.go`):** Place 100 non-roadmap items inside a bounded interval between two roadmap-governed items (`r-00050` and `r-00060`), plus direct unit tests for `betweenKeys` on `(lo, "")` at 64 bytes, `("r-0005" + 58*'z', "r-00060")`, `("", "0"*63 + "1")`, and `("a", "a00") -> ("a0", true)`. Assert every key is valid, strictly ordered, `<= 64` bytes, and neither roadmap rank changes; also assert `("a", "a0")` still returns `("", false)`.
  3. **`unrankedTailKeys` prefix-respacing fallback (`tools/tillr-item/item/place_test.go`):** With a roadmap row `r-00500`, a non-roadmap row at 64 `'z'`s, and an unranked row (`""`), place a new request at `Destination{To: "last"}`. Assert placement succeeds without changing `r-00500`, the unranked row remains `""`, and the ranked prefix + new item are strictly ordered.
  4. **Genuine roadmap tie refusal preserved (`tools/tillr-item/item/place_test.go`):** Two active roadmap-governed items tied at the same rank where `target.id` does not sort between them still return `placement-gap-exhausted` with no store mutation.
  5. **End-to-end settlement & automatic `settle-failed` clearing (`tools/tillr-drain/drain/`):** In a synthetic disposable store where a split part (`item-part-*`) previously hit `settle-failed` with `settle: cannot place item "item-request-..." without changing a roadmap rank` bound to a landed defect item (and/or pre-upgrade build hash), verify that after clearing via `clearLandedItemFaults` / `releasePreUpgradeSettleFaults`, the hold clears automatically and filing/placing the request against a 64-byte tail after a roadmap-governed rank succeeds without re-faulting.

---

## 5. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-PGT1"></a>`D-PGT1` | **Designer's decision, made in answer to a drain-filed request; the owner may overturn it.** Extend `betweenKeys` in `tools/tillr-item/item/place.go` so (a) open-ended `hi == ""` keeps `lo + "m"` up to 64 bytes and then scans `lo[0:]` for the first byte below `'z'` to advance to its midpoint with `'z'`, (b) bounded `common < len(lo)` with `b - a == 1` scans `lo[common+1:]` (`D-CPG2`) and falls back to `hi[:common+1]` when `lo[common+1:]` is all `'z'`s and `len(hi) > common + 1`, (c) `b - a > 1` checks `len <= 64`, and (d) strict-prefix `common == len(lo)` falls back to omitting the trailing `"m"` when adding `"m"` would reach 65 bytes, and returns `hi[:common+1]` when every byte of `hi[common:]` is `alphabet[0]` and `len(hi) > common + 1` (e.g. `("a", "a00") -> ("a0", true)`), returning `("", false)` only when `len(hi) == common + 1` and `hi[common] == alphabet[0]` (e.g. `("a", "a0")`). **Rejected:** removing the 64-byte cap or silent queue-end fallback. | 2026-12-23, designer | Eliminates the 57-append ceiling after `r-XXXXX` roadmap ranks on `Destination{To: "last"}` and closes bounded 64-byte lexical exhaustion without violating roadmap rank immutability or the 64-byte bound. |
| <a id="D-PGT2"></a>`D-PGT2` | **Designer's decision, made in answer to a drain-filed request; the owner may overturn it.** Replace sequential `betweenKeys(cursor, hi)` loops in `intervalInsertionKeys` and `targetPreservingInsertionKeys` with recursive binary bisection (`allocateIntervalKeys`) while keeping every `roadmap == true` row strictly immutable. **Rejected:** sequential `"m"`-append respacing. | 2026-12-23, designer | Keeps respaced keys at $O(\log_2 N)$ length across both open tails and bounded intervals between roadmap rows, leaving sparse gaps for future $O(1)$ placements. |
| <a id="D-PGT3"></a>`D-PGT3` | **Designer's decision, made in answer to a drain-filed request; the owner may overturn it.** When `betweenKeys(lo, "")` fails in `unrankedTailKeys`, attempt `intervalInsertionKeys(target, rest[:start], start, false)` over the ranked prefix while keeping every unranked row in `rest[start:]` empty before returning `[]string{}`; also apply `D-CPG2`'s full-sync (`allowed == nil`) fallback parity in `scopedInsertionKeys`. | 2026-12-23, designer | Prevents an unranked tail item from blocking valid non-roadmap prefix respacing and keeps `PlaceWhy` / full sync consistent with scoped sync without touching roadmap rows. |
| <a id="D-PGT4"></a>`D-PGT4` | **Designer's decision, made in answer to a drain-filed request; the owner may overturn it.** Keep `tools/tillr-drain/`'s existing automatic `settle-failed` clearing (`clearLandedItemFaults`, `releasePreUpgradeSettleFaults`, `recoverClearedSettleFaultCandidates`) without adding a duplicate clearing mechanism; keep `sync.go` / dry-run preview work (`D-CPG1`, `D-CPG3`, `D-CPG4`) in its own item per `P3`; verify placement and automatic clearing with synthetic-store tests and run `just pack-sync`. | 2026-12-23, designer | Fixes the root placement defect without duplicating drain fault-clearing machinery or pulling unrelated `sync` scope into this item. |
