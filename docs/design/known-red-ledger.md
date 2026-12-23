---
title: "Unify disabled tests and known-red trunk checks into one adapter-driven Known-Red ledger"
status: in-review
stage: DESIGN
updated: 2026-12-23
tags:
  - tillr
  - tillr-gate
  - tillr-drain
  - tillr-view
  - gate
  - adapters
  - testing
  - design
summary: "Replaces the split between tracked disabled-test quarantine and pre-land base-replay acquittal with one Known-Red ledger built on the generic test-runner adapter contract, using read-scope overlap to exclude unrelated and flaky tests while running overlapping regression tests first via targeted inclusion."
next: "Rule OQ-KR1 (ledger storage authority) and OQ-KR2 (related-regression shipping policy) before cutting build slices."
depends-on:
  - ./test-runner-adapters.md
  - ./landing-principles.md
  - ./trunk-repair-on-moving-trunk.md
  - ../reference/operating-rulings.md
  - ../reference/trunk-proof-per-test-flaky-judgment.md
  - ../reference/trunk-proof-quarantine-cascade.md
  - ../reference/gate.md
related:
  - ./per-check-targeted-green.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "5f06aebf0c01ee3fb5c2d741c305d4be2126b9d039b1212a50631521d0ff5c5b"
  open-oqs:
    - OQ-KR1
    - OQ-KR2
---

# Unify disabled tests and known-red trunk checks into one adapter-driven Known-Red ledger

**Status:** 2026-12-22; reconciled 2026-12-23 against `c4f09d9e` and [`trunk-proof-per-test-flaky-judgment.md`](../reference/trunk-proof-per-test-flaky-judgment.md) (`79604c73fa14`). Nothing built; baseline inventory verified at `b1172a41` and re-verified at `c4f09d9e`. Drafted from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt); [`OQ-KR1`](#OQ-KR1) and [`OQ-KR2`](#OQ-KR2) remain open for owner ruling.

> **In short.** Keeping a tracked disabled-tests quarantine beside a separate pre-land base-replay and trunk-acquittal pipeline duplicates waiter release, burns candidate CPU running tests already known to fail on `main`, and froze landings for 3.5 hours when leaf Go selectors fell back to whole-tree scope. Unifying both into one **Known-Red ledger** on top of the generic test-runner adapter contract lets `tillr-gate` exclude unrelated and flaky tests up front and probe overlapping regressions first in seconds.

**Why it matters.** On 2026-12-22, the split between quarantine and base-replay caused a 3.5-hour repo-wide landing freeze (88 refusals, ~$208 spent during the stall) when leaf Go selectors missed exact-key scope lookup and defaulted to `["."]`, while unrelated lanes kept paying to execute and replay tests already known to be red on `main`.

**The shape.** One **Known-Red ledger** keyed by adapter `TestID` with mandatory `read_scope` and explicit `kind` (`flake` or `regression`, plus migration-only `legacy-unclassified` for pre-existing unjudged entries), read by `tillr-gate` to compute pure repair-proof, exclusion, and red-first inclusion plans through `gate.adapter.*`, reconciled to active repair items by `tillr-item`, and projected in `tillr-view`, statusline, and Observatory.

**Cost.** Retires [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) (50 entries on `b1172a41`), redundant base-replay acquittal for already-recorded failures, and log-scraping fixer matching; waits on [`test-runner-adapters.md`](./test-runner-adapters.md) slices `tra1`–`tra4` and two owner rulings.

**Start at [§2](#2-the-unified-known-red-ledger-d-kr1-d-kr2)** for the ledger model and invariants, and **[§3](#3-adapter-driven-candidate-gating-and-red-first-selection-d-kr3-d-kr4)** for candidate gating behavior.

**Needs your ruling:** [`OQ-KR1`](#OQ-KR1), [`OQ-KR2`](#OQ-KR2).

**Reads with:** [`known-red-ledger-plan.md`](./known-red-ledger-plan.md) (the implementation plan seed - incomplete while [`OQ-KR1`](#OQ-KR1) and [`OQ-KR2`](#OQ-KR2) are open), [`test-runner-adapters.md`](./test-runner-adapters.md) (the `gate.adapter.*` wire contract this ledger builds on), [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md) ([`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) overlapping red-trunk rule), and [`per-check-targeted-green.md`](./per-check-targeted-green.md) (per-check watermarks and [`OQ-TG5`](./per-check-targeted-green.md#OQ-TG5)).

**Terms.** **Known-Red ledger** *(coined here)*: the single authority recording every test or opaque check currently known to fail on `main`, its `read_scope`, its `kind` (`flake` or `regression`, plus migration-only `legacy-unclassified` for imported pre-existing entries awaiting review), and its covering repair state. **Known-Red entry** *(coined here)*: one record in the Known-Red ledger keyed by canonical `TestID` (for adapted test checks) or whole `check_id` (for opaque command checks). **Red-first selection** *(coined here)*: running only the overlapping `regression` `TestID`s via the adapter's `mode: "include"` before running the rest of a candidate's gate. **Read scope**: the repository-relative path prefixes a test or check depends on (the declared `reads` of [`gate.md`](../reference/gate.md) narrowed by adapter-reported suite/package paths, matching `effective_reads` in [`per-check-targeted-green.md`](./per-check-targeted-green.md)). **Adapted test check** and **opaque command check**: defined in [`test-runner-adapters.md` Section 2.5](./test-runner-adapters.md#25-how-a-repository-declares-an-adapter---here-and-in-external-repositories-d-tra3).

---

## 1. Ground truth on `b1172a41`, hard constraints, and why the split failed

### 1.1 Settled owner rulings and hard constraints

Every proposal in this document is bounded by four standing owner rulings already in the tree:

1. **No automatic post-gate trunk revert or inline historical bisection (2026-12-22, `b1172a41`).** Recorded in [`operating-rulings.md` Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable), [`landing-principles.md`](./landing-principles.md), and [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md). Post-merge failures route exclusively to targeted fix-forward repairs at `HEAD` or flake quarantine; explicit operator/mechanic-gated `revert-landing` stays distinct from automatic dispatch.
2. **Zero silent fallbacks (`R-TW-DR2`) and charter/language-agnostic core ([`operating-rulings.md` Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)).** Test filtering, inclusion, and exclusion must work through the generic `gate.adapter.*` (`record_version: 1`) contract defined in [`test-runner-adapters.md`](./test-runner-adapters.md), never through Go-only log scraping or hard-coded runner internals. Adapter-less opaque command checks remain strictly at whole-check granularity.
3. **Never count a skipped or known-red test as `pass`, and never hide it ([Landing Principle 7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report), [Landing Principle 17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking)).** Every Known-Red entry must stay visibly surfaced in `tillr-view`, the statusline/footer, and the Web Observatory, and must remain paired with an active progressing repair item (faulting visibly if uncovered or stuck per [`D-TRM4`](./trunk-repair-on-moving-trunk.md#decision-ledger)).
4. **Flake judgment and one-run repair verification ([`operating-rulings.md` Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable), [`OQ-TPF3`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF3)).** A failure is classified as a flake only by judgment (or same-input contradiction), never blindly; re-enabling a repaired test accepts one clean passing run with `require_present: true` (refusing `absent` or `skipped` per [`D-GR53`](../reference/gate.md#D-GR53)).

### 1.2 Verified two-subsystem inventory on `b1172a41`

Inspected directly against `b1172a41`, tillr operates two separate mechanisms for tests that are known-broken on `main`:

1. **Quarantine ([`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json), 50 entries on `b1172a41`, all `source: "trunk-proof"`).**
   - Validated by `disabledtests.List` in [`tools/tillr/disabledtests/disabledtests.go`](../../tools/tillr/disabledtests/disabledtests.go) (`version: 1`, `selector`, `source`, optional `failed_on` and `first_line`). Selectors accept only whole check IDs or Go-specific `go-test:<module>:<pkg>:<Test>[/<sub>]` strings.
   - Written by `landDisabledTests` in [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go) (called from `quarantineJudgedFlakes` in [`tools/tillr-drain/drain/flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go)), which emits the `Tillr-Disabled-By: trunk-proof <full-sha>` trailer (`heavy.DisableTrailer` in [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go)) checked by `heavy.IsTrunkProofDisableCommit` so proof-landed list commits never self-trigger cascading heavy proofs ([trunk-proof quarantine anti-cascade guard](../reference/trunk-proof-quarantine-cascade.md)); backstopped by `planDisabledRepair` in [`tools/tillr-item/item/sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go) (`repair-disabled-*` items); removed via `enableFace` in [`tools/tillr-gate/enable.go`](../../tools/tillr-gate/enable.go) and verified by `settleRepairGate` in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go).
   - Enforced unconditionally across every branch by `Run` ([`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)), `DisabledSet.Plan` / `SkipFor` ([`tools/tillr-gate/shards/disabled.go`](../../tools/tillr-gate/shards/disabled.go)), `LoadDisabledTests` ([`tools/tillr-gate/goaffected/disabled.go`](../../tools/tillr-gate/goaffected/disabled.go), unioning worktree and trunk tip), and `disabledArgsFace` ([`tools/tillr-gate/disabled_args.go`](../../tools/tillr-gate/disabled_args.go), invoked by `just test` in [`.justfile`](../../.justfile) and CI).
   - Surfaced in [`tools/tillr-view/disabled_tests.go`](../../tools/tillr-view/disabled_tests.go) (`/api/v1/disabled-tests`) and [`tools/tillr-view/web/src/components/TrunkView.tsx`](../../tools/tillr-view/web/src/components/TrunkView.tsx), but **absent** from the statusline/footer (`readStatuslineTrunk` in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go)).
2. **Pre-land base-replay, `trunk-already-red`, `pass-inherited`, and `fixer-main-*` waiter release.**
   - When a broken test is *not* in `disabled-tests.json`, every candidate whose gate reaches it runs the broken test anyway, watches it fail, triggers `Loop.trunkAlreadyRed` and `Loop.settleTrunkAlreadyRed` ([`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go)) to replay it on `base_sha` (and tip), checks path overlap via `trunkland.IntersectingRedPaths` ([`tools/tillr-drain/internal/trunkland/trunk.go`](../../tools/tillr-drain/internal/trunkland/trunk.go)) or `Loop.settleGatePassedRedHeavy` calling `heavy.ScopesOverlap` ([`tools/tillr/heavy/watermarks.go`](../../tools/tillr/heavy/watermarks.go)), and either records `pass-inherited` or parks the candidate in `acquitRedWithPaths` behind `fixer-main-*` until `Loop.repairedTrunkWaiter` and `Loop.releaseTrunkAcquittals` ([`tools/tillr-drain/drain/trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go)) release it.
   - **Verified root cause of the 2026-12-22 3.5-hour freeze (88 refusals, ~$208 spent):** [`D-TRM3`](./trunk-repair-on-moving-trunk.md#decision-ledger) emits leaf `go-test:<module>:<pkg>:<TestName>` `HeavyCheck`s with `Reads: nil`. Both `trunkland.IntersectingRedPaths` and `heavy.ScopesOverlap` look up `checkReads[checkID]` by exact key and default missing or empty reads to `["."]` (whole-tree). Because no check declaration has a leaf `go-test:...` ID, every leaf selector silently expanded to whole-tree scope, blocking unrelated candidates across the entire repository while every lane burned CPU executing and replaying the same known-red tests.
   - **Open-repair matching duplication:** `Loop.findOpenTestFixer` ([`tools/tillr-drain/drain/test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go)) scrapes raw `.log` files and English prose without checking item progressability, diverging from `findOpenCheckFixer` / `itemCanProgressOnItsOwn` ([`tools/tillr-drain/drain/heavy_link.go`](../../tools/tillr-drain/drain/heavy_link.go)).

### 1.3 Verified readiness of [`test-runner-adapters.md`](./test-runner-adapters.md) on `b1172a41`

On `b1172a41`, [`test-runner-adapters.md`](./test-runner-adapters.md) is `status: accepted`, `stage: DECIDED` - all three adapter questions ([`OQ-TRA1`](./test-runner-adapters.md#OQ-TRA1)–[`OQ-TRA3`](./test-runner-adapters.md#OQ-TRA3)) are settled as designer decisions (Option A). In code, only the wire-contract half of slice `tra1` is built (`AdapterRecordVersion = 1`, `TestID`, `FormatTestKey`, `ParseTestKey`, and request/result/event types in [`tools/tillr-gate/gate/adapter.go`](../../tools/tillr-gate/gate/adapter.go) plus seven pinned examples under `tools/tillr-gate/contract/adapter/`). Check-declaration `"adapter"` parsing in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go), the subprocess runner, the `adapter` / `test-list` / `test-run` faces in [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go), and slices `tra2`–`tra7` ([`test-runner-adapters-plan.md`](./test-runner-adapters-plan.md)) remain unbuilt.

---

## 2. The unified Known-Red ledger (`D-KR1`, `D-KR2`)

### 2.1 Entry schema and mandatory `read_scope` (`D-KR1`)

*Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this. Storage authority (tracked file vs. store-backed) is put to the owner in [`OQ-KR1`](#OQ-KR1).*

Replace the Go-only `disabledtests.Entry` schema and ad-hoc `heavy.json` red-check lists with one versioned **Known-Red ledger** (`version: 2`, or `known-red` v1) whose logical entry shape is runner-agnostic:

```json
{
  "version": 1,
  "entries": [
    {
      "test_key": "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestPlannedBuildPieceScheduling",
      "test_id": {
        "adapter": "go-test",
        "suite": "tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain",
        "case": ["TestPlannedBuildPieceScheduling"]
      },
      "check_id": "go-test-tillr-drain",
      "read_scope": ["tools/tillr-drain/drain/", "tools/tillr-drain/internal/"],
      "kind": "regression",
      "source": "trunk-proof",
      "failed_on": "8f7ab433f6d950f7375f14733d914d98af138ef5",
      "first_line": "planned_build_test.go: writers [2 3] readers 0",
      "recorded_at": "2026-12-22T10:15:00Z"
    }
  ]
}
```

| Field | Type & constraint | Semantics |
| :--- | :--- | :--- |
| `test_key` | `string`, unique primary key | Canonical `FormatTestKey(test_id)` ([`D-TRA2`](./test-runner-adapters.md#D-TRA2)) for adapted test entries, or bare `<check_id>` for adapter-less opaque command checks. Duplicate keys are a hard validation error. |
| `test_id` | `gate.TestID` (omitted iff opaque check) | Structured runner-agnostic test identity (`adapter`, `suite`, `case[]`, optional `variant`). Validated to match `FormatTestKey(test_id) == test_key` (`R-TW-DR2`: never re-parsed by regex). |
| `check_id` | `string`, required | Owning declaration ID under `<checks_dir>/*.json`. |
| `read_scope` | `[]string`, **non-empty required** | Sorted repo-relative path prefixes that could affect this test. **Empty or `nil` `read_scope` is refused by schema validation** - eliminating the silent fallback to `["."]` that caused the 2026-12-22 freeze. Whole-tree scope must be written explicitly as `["."]` and is permitted only when the owning check declaration itself declares `["."]` (or has no narrower suite scope). For adapted tests, the writer derives `read_scope` from the adapter's reported suite/test scope intersected with (or defaulting to) the owning `check_id`'s declared `reads` - never from an exact-key lookup on a leaf selector. |
| `kind` | `"flake" \| "regression" \| "legacy-unclassified"` | Closed Name Set. `"flake"` means judgment or contradiction established the failure is intermittent/unrelated to a trunk change ([`operating-rulings.md` Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)); `"regression"` means a real broken behavior on `main` awaiting fix-forward repair; `"legacy-unclassified"` is **strictly migration-only** for pre-existing entries imported from [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) whose flakiness has not yet been judged. Schema validation and `ApplyEvent` forbid creating any *new* `"legacy-unclassified"` entry from trunk proofs, base-replay, pre-gate judgment, or `hand`, and forbid transitioning any entry back into `"legacy-unclassified"`. |
| `source` | `"trunk-proof" \| "base-replay" \| "pre-gate-judgment" \| "hand"` | Provenance of how the entry entered the ledger. |
| `failed_on` | `string` (optional on `"hand"`) | Trunk commit SHA where the failure was recorded. |
| `first_line` | `string` (optional) | Compact single-line failure summary for views and briefs. |
| `recorded_at` | RFC 3339 timestamp | When the entry was first recorded (used for age display and anti-rot alerts). |
| `repair_item_id` | Projected (if Git-tracked) or stored (if store-backed) | Under [`OQ-KR1`](#OQ-KR1) Option A (tracked in Git), `repair_item_id` is **not** written into the tracked JSON file (honoring [`operating-rulings.md` Section 3.9](../reference/operating-rulings.md#39-no-tillr-leakage-into-repository-documents) and matching [`trunk-proof-per-test-flaky-judgment.md` Section 1.2](../reference/trunk-proof-per-test-flaky-judgment.md#12-the-tracked-disabled-list)); it is bound at read time from open items whose structured `test_selection` ([`D-TRA6`](./test-runner-adapters.md#D-TRA6)) contains `test_key`. Under Option B (store-backed), `repair_item_id` is stored directly on the ledger row. In both cases, every logical entry carries a bound `repair_item_id` in runtime APIs and views, and an absent or non-progressing `repair_item_id` is surfaced as an explicit fault. |

### 2.2 Pure decision vs. effectful shell, one-writer ownership, and failure modes (`D-KR2`)

*Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this.*

Separate all ledger logic into pure functions and a single effectful writer per state boundary:

- **Pure functions (zero I/O, deterministic):**
  1. `PlanCandidate(changedPaths []string, ledger Ledger, proveTargets []string, policy Policy) -> CandidatePlan`:
     first separates every entry matching `proveTargets` (never placing any `proveTargets` entry into exclusions), then partitions remaining active entries into:
     - `ProveByCheck map[string][]gate.TestID` — every adapted entry in `proveTargets` (populated mechanically from the union of (a) the item's structured `test_selection` per [`D-TRA6`](./test-runner-adapters.md#D-TRA6) for any repair item covering a `flake`, `regression`, or `legacy-unclassified` entry, and (b) under [`OQ-KR1`](#OQ-KR1) Option A, every `test_key` removed from the tracked ledger by the candidate's own diff).
     - `OpaqueProve []string` — opaque whole-check entries in `proveTargets`.
     - `ExcludeByCheck map[string][]gate.TestID` — every remaining adapted entry that is unrelated (`!ScopesOverlap(changedPaths, entry.ReadScope)`), `kind == "flake"`, or `kind == "legacy-unclassified"`.
     - `RedFirstByCheck map[string][]gate.TestID` — every remaining adapted entry that is related (`ScopesOverlap(changedPaths, entry.ReadScope)`) AND `kind == "regression"`.
     - `OpaqueExclude []string` — remaining opaque whole-check entries that are unrelated, `kind == "flake"`, or `kind == "legacy-unclassified"`.
     - `OpaqueRedFirst []string` — remaining opaque whole-check entries that are related AND `kind == "regression"`.
  2. `ApplyEvent(ledger Ledger, ev LedgerEvent) -> (next Ledger, cleared []Entry, err error)`:
     pure state transitions for `Add` (idempotent upsert; rejects `kind == "legacy-unclassified"` on any new entry), `Reclassify` (transitions `"legacy-unclassified"` -> `"flake"` only with recorded judgment/contradiction evidence per [`operating-rulings.md` Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) or `"legacy-unclassified"` -> `"regression"`, and between `"flake"` and `"regression"` only on an explicit judgment event; rejects transitioning into `"legacy-unclassified"`), `Clear` (removes exact `test_key`s only when supplied with a verified `head_sha`-bound `gate.adapter.run-result` showing `outcome: "pass"`, `cached: false`, and zero `unattributed_errors` for each key), and `Prune` (removes entries whose `check_id` no longer exists in `<checks_dir>/*.json`).
- **One writer per state:**
  - **`tillr-drain` (loop-lock-authorized proof and landing settlement)** is the sole automated writer of Known-Red entries (adding entries from trunk proofs or newly discovered base-replay failures, reclassifying entries on explicit judgment/review events, and clearing entries only when verified `head_sha`-bound proof evidence exists). Under [`OQ-KR1`](#OQ-KR1) Option A (tracked in Git), automated ledger commits follow the [trunk-proof quarantine anti-cascade guard](../reference/trunk-proof-quarantine-cascade.md) scoped strictly by writer path:
    1. *Heavy-proof ledger writes (`source: "trunk-proof"`):* carry `heavy.DisableTrailer` (`Tillr-Disabled-By: trunk-proof <full-sha>` in [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go)) checked by `heavy.IsTrunkProofDisableCommit` so `heavycadence.ShouldRun`, `heavycadence.CheckDue`, and `HeavyRunner.RunAttempt` skip the list-only commit as a standalone heavy-proof tip; the `D-TPQC3` marked-tip refusal applies **only** to this heavy-proof path (refusing to file/land another proof-generated ledger commit when the heavy proof's own `run.TipSHA` already carries `heavy.DisableTrailer`).
    2. *Base-replay discovery writes (`source: "base-replay"`):* are **exempt** from the heavy-proof marked-tip refusal so a newly confirmed trunk failure is never stranded when `main` already sits on a trailer-marked ledger commit. Under the loop lock, `tillr-drain` re-reads current `main`'s ledger, applies idempotent `ApplyEvent(Add)` (skipping any commit if a concurrent lane already recorded that `test_key`), lands the list-only commit carrying `heavy.DisableTrailer` (`Tillr-Disabled-By: trunk-proof <confirmed-sha>`) so it does not self-trigger a heavy proof, files one deduplicated `repair_item_id`, and immediately routes the discovering candidate through `PlanCandidate` against the new entry's `read_scope` ([§3.2](#32-narrowing-base-replay-to-first-seen-failures-and-superseding-oq-tg5-d-kr4)).
    3. *Accidental-fix clearances:* omit `heavy.DisableTrailer` (folded into the landing candidate's own commit when possible, or landed as a trailer-free post-land clearance commit) so the ordinary landing and clearance remain subject to normal heavy-proof scheduling and never hide an unproved landing behind a suppressed tip.
  - **`tillr-gate`** is strictly a **read-only consumer** of the ledger during candidate gating; it never mutates entries. Explicit human/mechanic CLI maintenance (`tillr-gate known-red add|classify|remove`, superseding `tillr-gate enable`) is the only non-drain write path; hand edits and repair-candidate commits omit `heavy.DisableTrailer` and remain subject to normal heavy-proof scheduling.
  - **`tillr-item sync`** is the sole backstop that ensures every active Known-Red entry (including every migrated `"legacy-unclassified"` entry) has a covering open repair item with structured `test_selection` (`prove_disabled: true`, [`D-TRA6`](./test-runner-adapters.md#D-TRA6)), preventing any entry from silently rotting.
  - **`tillr-view` and `tillr-watch`** are strictly read-only projectors.
- **Degenerate inputs, concurrency, and forbidden behavior:**
  - *Empty ledger:* `PlanCandidate` returns empty proof, exclusion, and red-first sets; gate behaves identically to a clean trunk.
  - *Empty `changedPaths`:* overlaps no `read_scope` (including `["."]`), so all non-`proveTargets` entries are treated as unrelated and excluded. (A repair candidate whose `proveTargets` is non-empty still executes Phase 1 on its `proveTargets` even if `changedPaths` touches only fixture or config files.)
  - *Concurrent lanes on a moving trunk:* `tillr-gate` unions the candidate worktree's ledger with the current trunk tip's ledger before evaluating `PlanCandidate` (`proveTargets` subtracts from exclusions rather than deleting from the union), matching `LoadDisabledTests` in [`tools/tillr-gate/goaffected/disabled.go`](../../tools/tillr-gate/goaffected/disabled.go). A lane cannot silently bypass a Known-Red entry by branching before it was added or by deleting the entry without proving the test passes.
  - *Corrupt or unreadable ledger:* `tillr-gate` exits `4` (`record.ExitExternal`, `"could not judge"`) and never falls back to an empty list (`R-TW-DR2`, [Landing Principle 1](./landing-principles.md#1-a-refusal-must-be-a-verdict)).
  - *Deleted or skipped test in a candidate:* a candidate that deletes or skips a Known-Red test receives `outcome: "absent"` or `"skipped"` from the adapter (`require_present: true`), which refuses the candidate (`ResultUnavailable` / incomplete repair per [`D-GR53`](../reference/gate.md#D-GR53)) and **never** clears the entry.
  - *Repair candidate without executed proof:* a candidate with non-empty `proveTargets` (including any `flake` or `legacy-unclassified` repair item) **never** passes the gate without an explicit `outcome: "pass"`, `cached: false` record for every `proveTargets` `test_key` in its `head_sha`-bound `gate.adapter.run-result`; a missing record refuses landing (`ResultError`).
  - *Entry with no progressing repair item:* never silently skipped without visibility; `tillr-view` marks the entry **`uncovered`** (or **`fault: repair held`**) and `tillr-watch` alerts the named responder.

---

## 3. Adapter-driven candidate gating and red-first selection (`D-KR3`, `D-KR4`)

### 3.1 Candidate gating decision flow (`D-KR3`)

*Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this. Behavior when a related `regression` red-first probe still fails is put to the owner in [`OQ-KR2`](#OQ-KR2).*

```mermaid
flowchart TD
    start["Candidate ready for pre-merge gate"] --> plan["Pure PlanCandidate(changedPaths, ledger, proveTargets, policy)"]
    plan --> hasProve{"Any proveTargets (repair item test_selection or removed tracked entry)?"}
    hasProve -->|Yes| p1prove["Phase 1 (Repair proof): Run ONLY ProveByCheck/OpaqueProve via mode=include (cache=false, require_present=true, prove_disabled=true)"]
    p1prove --> provRes{"Repair proof outcome"}
    provRes -->|Error or Stalled| err["Exit 4 or 6: unknown / could not judge (do not convict candidate)"]
    provRes -->|Absent or Skipped| abs["Refuse candidate: incomplete repair (never clear entry)"]
    provRes -->|Any fail| refuse["Return failure to worker (skip Phase 2)"]
    provRes -->|All pass| p2prove["Phase 2: Run rest of gate (other unrelated/flake excluded; proveTargets NOT excluded)"]
    p2prove -->|Pass| landProve["Verify head_sha-bound pass evidence; land, clear proved entries, close repair_item_id"]
    p2prove -->|Fail| refuse
    hasProve -->|No| hasRed{"Any overlapping kind=regression entries?"}
    hasRed -->|No| p2["Phase 2: Run ordinary gate with ExcludeByCheck in adapter exclude_tests"]
    hasRed -->|Yes| p1["Phase 1 (Red-first): Run ONLY RedFirstByCheck via adapter mode=include (cache=false, require_present=true)"]
    p1 --> p1res{"Phase 1 outcome"}
    p1res -->|Error or Stalled| err
    p1res -->|Absent or Skipped| abs
    p1res -->|All pass| p2fix["Phase 2: Run rest of gate (unrelated + flake excluded; fixed regressions NOT excluded)"]
    p2fix -->|Pass| landFix["Verify head_sha-bound pass evidence; land, clear fixed entries, auto-close repair_item_id if empty"]
    p2fix -->|Fail| refuse
    p1res -->|Any fail| pol{"OQ-KR2 policy for still-failing related regression"}
    pol -->|"Hold (default / Option A)"| park["Fail fast in seconds: save candidate, park behind repair_item_id"]
    pol -->|"Opt-in allow-ship (Option B/C)"| p2ship["Phase 2: Run rest of gate with failed regression in exclude_tests; ship if zero new failures"]
    p2 -->|Pass| land["Land candidate (excluded tests recorded as known-red-excluded, never pass)"]
    p2 -->|Fail on unrecorded test| br{"Reproduces on base_sha?"}
    br -->|No| refuse
    br -->|Yes: newly discovered trunk red| addKR["Record new regression entry in Known-Red ledger + file repair_item_id; apply policy"]
```

The candidate-gating cases are completely deterministic, separating **repair/removal candidates** (`proveTargets` non-empty) from **ordinary candidates**:

| Candidate & check kind | Overlap / role | Entry `kind` | Execution through `tillr-gate` | Verdict, clearing evidence & landing outcome |
| :--- | :--- | :--- | :--- | :--- |
| **Repair or entry-removal candidate** (`proveTargets` non-empty; adapted or opaque) | Targets listed in item `test_selection` (`prove_disabled: true`) or removed from tracked ledger by candidate diff | `flake`, `regression`, or `legacy-unclassified` | **Never excluded.** **Phase 1:** run ONLY `proveTargets` via `tillr-gate test-run` (`mode: "include"`, `require_present: true`, `cache: false`, `prove_disabled: true`; whole check if opaque). **Phase 2:** run rest of ordinary gate without excluding `proveTargets`. | **All `proveTargets` emit `outcome: "pass"`, `cached: false`, zero `unattributed_errors` in `head_sha`-bound `VerdictCheck.test_report_ref`:** land and clear entry (see clearing contract below). **Any `fail`:** return to worker immediately (skip Phase 2). **`absent`/`skipped` or missing report:** refuse landing (`ResultUnavailable`/`ResultError`); never clear entry. |
| **Ordinary candidate, adapted check** | Unrelated (no overlap) | `flake`, `regression`, or `legacy-unclassified` | Pass `entry.test_id` in `gate.adapter.run-request.exclude_tests`. Never execute; never base-replay. | Recorded on `gate.test-report` / `gate.verdict` as `outcome: "known-red-excluded"` carrying `entry.kind` (never `"pass"`). Does not block landing. |
| **Ordinary candidate, adapted check** | Related (overlaps) | `flake` | Pass `entry.test_id` in `exclude_tests`. Run remaining tests normally. | Recorded as `known-red-excluded` (`kind: "flake"`). Candidate ships if remaining tests pass; its covering `repair_item_id` runs through the repair-candidate path above to prove and clear it ([`OQ-TPF3`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF3)). |
| **Ordinary candidate, adapted check** | Related (overlaps) | `legacy-unclassified` | Preserves pre-migration exclusion continuity: pass `entry.test_id` in `exclude_tests` (distinct from confirmed `"flake"`). Run remaining tests normally. | Recorded as `known-red-excluded` (`kind: "legacy-unclassified"`, never `"pass"` and never `"flake"`). Does not block cutover while its covering `repair_item_id` is queued to fix or classify it ([§4.1](#41-converging-toolsgatedisabled-testsjson-and-retiring-duplicate-paths-d-kr5)). |
| **Ordinary candidate, adapted check** | Related (overlaps) | `regression` | **Phase 1:** run ONLY overlapping `regression` `test_id`s via `tillr-gate test-run` (`mode: "include"`, `require_present: true`, `cache: false`). | **All pass:** run Phase 2, land candidate, clear entry using the Phase 1 `test_report_ref` proof, and auto-close `repair_item_id` (`resolved-elsewhere`) if all its targets cleared. **Any fail:** fail fast in seconds and park behind `repair_item_id` (or apply explicit [`OQ-KR2`](#OQ-KR2) policy). |
| **Ordinary candidate, opaque check** | Unrelated / related `flake` or `legacy-unclassified` / related `regression` | `flake`, `legacy-unclassified`, or `regression` | Whole-check granularity (`D-TRA3`): skip unrelated, `flake`, or `legacy-unclassified` checks (`known-red-excluded`); run overlapping `regression` check first in Phase 1 before Phase 2. | Same truthful classification and clearing evidence contract with zero runner log scraping (`R-TW-DR2`). |

**Clearing evidence contract (both [`OQ-KR1`](#OQ-KR1) storage options):**
No Known-Red entry (`flake`, `regression`, or `legacy-unclassified`) may be cleared by an ordinary pass that excluded it, by deleting or skipping the test, or by an unverified commit:

1. **Required proof artifact:** The candidate's `head_sha`-bound `gate.verdict` must carry a validated `gate.adapter.run-result` (`VerdictCheck.test_report_ref`, `record_version: 1`) containing an explicit test observation for each cleared `test_key` with `outcome: "pass"`, `cached: false`, and empty `unattributed_errors` (or a passing whole-check verdict with `cached: false` for an opaque check).
2. **Under [`OQ-KR1`](#OQ-KR1) Option A (tracked in Git):** A `repair_item_id` candidate must remove its proved `test_key`(s) from the tracked ledger in its own commit (just as `settleRepairGate` verifies removal today in [`tools/tillr-drain/drain/fixer_resolve.go`](../../tools/tillr-drain/drain/fixer_resolve.go)); if the candidate proves the test passing but leaves the entry in the tracked file, settlement refuses it as an incomplete repair, and if any candidate removes an entry from the tracked file without the Phase 1 proof artifact above, `settleRepairGate` refuses landing. For an ordinary candidate that unexpectedly fixes a `regression` in Phase 1, `tillr-drain` clears the entry on landing (preferring a mechanical pre-land ledger-removal folded into the candidate's own landing commit, or an atomic post-land clearance commit **without** `heavy.DisableTrailer` referencing the signed `test_report_ref` so heavy proof proves the landing and clearance normally rather than skipping the tip) and closes `repair_item_id` as `resolved-elsewhere`.
3. **Under [`OQ-KR1`](#OQ-KR1) Option B (store-backed):** Inside the post-land settlement transaction, `tillr-drain` validates the landed candidate's `head_sha`-bound `test_report_ref` against `ApplyEvent(Clear)` and deletes the proved `test_key`(s) from the store ledger atomically alongside closing `repair_item_id`.

### 3.2 Narrowing base-replay to first-seen failures and superseding [`OQ-TG5`](./per-check-targeted-green.md#OQ-TG5) (`D-KR4`)

*Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this.*

1. **Base-replay becomes a once-per-failure discovery backstop, never a per-lane tax.** Once a test is in the Known-Red ledger, **no candidate ever base-replays it again**. `Loop.trunkAlreadyRed` runs only when a candidate fails a test *not* yet in the Known-Red ledger (for example, a regression landed minutes ago before the next heavy proof ran). If base-replay confirms the test is already broken on `base_sha` and `HEAD`, `tillr-drain` immediately records a `kind: "regression"` entry (`source: "base-replay"`) in the Known-Red ledger (with its narrow `read_scope`) and files one deduplicated `repair_item_id` with structured `test_selection`, so every subsequent lane uses the ledger directly. Under [`OQ-KR1`](#OQ-KR1) Option A (tracked in Git), this base-replay write runs under the loop lock as an idempotent `ApplyEvent(Add)` upsert carrying `heavy.DisableTrailer` (`Tillr-Disabled-By: trunk-proof <confirmed-sha>`) and is **never** refused merely because current `main` already sits on a trailer-marked ledger commit (only heavy-proof writes on a marked `run.TipSHA` trigger the `D-TPQC3` refusal). Once recorded, the discovering candidate proceeds immediately via `PlanCandidate` against the new entry's `read_scope`: an unrelated candidate re-gates with the entry in `exclude_tests` (`known-red-excluded`) and lands (advancing `main` with a non-trailer commit so heavy proof resumes over the range), while a related candidate follows the settled [`OQ-KR2`](#OQ-KR2) rule (holding behind `repair_item_id` by default, or running Phase 2 with the entry excluded under an explicit opt-in toggle).
2. **Relationship to [`OQ-TG5`](./per-check-targeted-green.md#OQ-TG5) in [`per-check-targeted-green.md`](./per-check-targeted-green.md).** [`OQ-TG5`](./per-check-targeted-green.md#OQ-TG5) asks whether ordinary candidate gates should export `TILLR_GATE_FAIL_FAST=1` and `TILLR_GATE_PRIORITY_UNITS` env hints to `go-affected` on a red trunk. Under this design, adapted checks do not need ad-hoc env-var hints for ordinary candidates: Phase 1 explicitly invokes `mode: "include"` on the exact overlapping `regression` `TestID`s and stops immediately on failure before Phase 2 spawns. `D-TG6`'s env-var hints remain strictly for fixer verification and legacy opaque sharded checks until migrated.
3. **Cache soundness ([`gate-test-caching.md`](../reference/gate-test-caching.md)).** Every remembered check or package verdict digest (`memory.go`, `ComputePackageVerdictDigest`) folds the sorted active `exclude_tests` set into its input digest (generalizing `VerdictDigestCache.Disabled` in [`tools/tillr-gate/goaffected/verdicts.go`](../../tools/tillr-gate/goaffected/verdicts.go)), so a pass recorded while a test was excluded is never reused after the test is cleared from the ledger.

---

## 4. Convergence, truthful status surfaces, and sequencing (`D-KR5`, `D-KR6`)

### 4.1 Converging [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) and retiring duplicate paths (`D-KR5`)

*Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this.*

1. **Deterministic migration of all 50 existing entries without fabricating flake proof:**
   - Parse every entry in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) via `gate.ParseTestKey` ([`tools/tillr-gate/gate/adapter.go`](../../tools/tillr-gate/gate/adapter.go)) into structured `TestID` (or whole `check_id` for opaque checks).
   - Map every migrated entry to `kind: "legacy-unclassified"` (never `"flake"`!), because all 50 entries on `b1172a41` were added under the legacy unconditional-disable trunk proof (`source: "trunk-proof"`) with zero recorded judgment distinguishing an intermittent flake from a real trunk regression. This preserves existing exclusion continuity during cutover without falsely claiming flakiness proof.
   - Derive `read_scope` from the owning check declaration's `reads` narrowed by the test's package/suite directory (verified non-empty; never `nil`), and preserve `source`, `failed_on`, and `first_line`.
   - Open `repair-disabled-*` and `fixer-main-*` items remain matched by canonical `test_key` until closed; newly filed repairs use one uniform repair kind with structured `test_selection` (`prove_disabled: true`, [`D-TRA6`](./test-runner-adapters.md#D-TRA6)).
   - **Review and retirement lifecycle for `"legacy-unclassified"` entries:**
     1. *Immediate repair/triage coverage:* `tillr-item sync` ensures every `"legacy-unclassified"` entry is covered by an open repair item whose brief instructs the worker/mechanic either to fix and prove the test (clearing the entry directly via Phase 1 proof) or, if the failure cannot be cleared immediately, to classify it explicitly.
     2. *Explicit classification transition:* `tillr-gate known-red classify --key <test_key> --kind flake|regression --evidence <ref>` (and `tillr-drain`'s `ApplyEvent(Reclassify)`) moves an entry out of `"legacy-unclassified"`: promoting to `"regression"` immediately enables Phase 1 red-first probing for all related candidates; reclassifying to `"flake"` requires recorded judgment or contradiction evidence per [`operating-rulings.md` Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable).
     3. *Deterministic reproduction promotes to `"regression"`:* whenever a repair or triage run reproduces a `"legacy-unclassified"` failure deterministically on clean `HEAD` without fixing it in the same turn (for example, splitting, re-scoping, or deferring), `tillr-drain` records `ApplyEvent(Reclassify -> "regression")` so a confirmed regression never continues bypassing the red-first probe.
     4. *Visible retirement:* no new entry may enter `"legacy-unclassified"`; once the `"legacy-unclassified"` count reaches zero, the migration bucket disappears from status views and can be removed from the schema.
2. **Code paths retired once converged:**
   - Legacy [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) and Go-only `disabledtests.ParseGoSelector` hard-coding (replaced by the unified Known-Red ledger package using `gate.TestID` and `FormatTestKey`/`ParseTestKey`).
   - Redundant base-replay acquittal for tests already listed in the Known-Red ledger (`Loop.settleGatePassedRedHeavy` and `Loop.trunkAlreadyRed` skip ledger-covered failures because `PlanCandidate` already handled them in Phase 1/Phase 2).
   - Split quarantine-vs-fixer waiter release and log-scraping matchers (`failingTestsFromLog` and `findOpenTestFixer` in [`tools/tillr-drain/drain/test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go); `heavyCheckTestNames` prose matching in [`tools/tillr-drain/drain/heavy_link.go`](../../tools/tillr-drain/drain/heavy_link.go)). Waiter release in [`tools/tillr-drain/drain/trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go) reads one unified rule: release a held candidate when every `test_key` it waited on is absent from the Known-Red ledger (or its `repair_item_id` resolved/closed, triggering rebase and re-gate per [`trunk-repair-on-moving-trunk.md` Section 3.3](./trunk-repair-on-moving-trunk.md#33-how-held-candidates-get-unheld-and-checked-again-before-landing)).
   - **Explicitly retained:** operator/mechanic-gated `revert-landing` (kept separate from retired automatic post-gate revert per the 2026-12-22 ruling in `b1172a41`).
3. **Truthful visibility across all four surfaces:**
   - **Gate verdicts (`gate.verdict`, `gate.test-report`):** Closed `outcome` Name Set adds `"known-red-excluded"` alongside `"pass"`, `"fail"`, `"skipped"`, and `"absent"`, carrying the entry's `kind` (`flake`, `regression`, or `legacy-unclassified`). Summary counters report `passed`, `failed`, `skipped`, and `known_red_excluded` separately so excluded tests never inflate `passed`.
   - **`tillr-view` CLI (`tillr-view known-red`, `tillr-view status`, `tillr-view waiting`):** Displays entries grouped by `kind` (`regression`, then `legacy-unclassified`, then `flake`), showing `test_key`, `read_scope`, age, `failed_on`, `repair_item_id` (or **`uncovered`** / **`fault: repair held`** using [`D-TRM4`](./trunk-repair-on-moving-trunk.md#decision-ledger) progressability checks), and number of held candidates waiting on each entry.
   - **Statusline / footer ([`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go)):** `readStatuslineTrunk` adds a compact non-zero Known-Red badge (for example `KR: 2 reg / 5 flake / 12 unclass`, omitting zero buckets and highlighting when regressions, unclassified, or uncovered entries exist), closing the current blind spot where 50 disabled tests are invisible in the footer.
   - **Web Observatory ([`tools/tillr-view/web/src/components/TrunkView.tsx`](../../tools/tillr-view/web/src/components/TrunkView.tsx), [`Home.tsx`](../../tools/tillr-view/web/src/components/Home.tsx), `/api/v1/known-red`):** Replaces the disabled-tests-only table with the unified Known-Red ledger table filterable by `kind` (`regression` / `legacy-unclassified` / `flake`), showing `read_scope`, repair item link or **`uncovered`** alert, and held-waiter counts.
   - **Watch anti-rot rule ([`operating-rulings.md` Section 3.10](../reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm)):** A Known-Red entry with no active progressing `repair_item_id` raises a deduplicated watch alarm naming its responder (`tillr-item sync` / whale) so entries can never rot silently.

### 4.2 Sequencing with [`test-runner-adapters.md`](./test-runner-adapters.md) (`D-KR6`)

*Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt), applying the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and `R-TW-DR2`; the owner may overturn this.)*

Because [`OQ-TRA1`](./test-runner-adapters.md#OQ-TRA1)–[`OQ-TRA3`](./test-runner-adapters.md#OQ-TRA3) are already settled (`stage: DECIDED`, Option A) on `b1172a41`, **zero adapter open questions block this work**. Under `R-TW-DR2` (no silent fallbacks) and [`operating-rulings.md` Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light) (language-agnostic core), we do **not** build a throwaway Go-only Known-Red filtering layer ahead of the adapter contract. Instead, implementation sequences cleanly in three stages:

1. **Adapter substrate (`tra1`–`tra4` of [`test-runner-adapters-plan.md`](./test-runner-adapters-plan.md)):** Finish `tra1` (checkfile `"adapter"` resolution, subprocess runner, `test-list`/`test-run`), build `tra2` (`go-test` adapter) and `tra3` (`vitest` adapter), roll `tillr-gate` onto `refs/tillr/green` ([`D-GR32`](../reference/gate.md#D-GR32)), and execute `tra4` (migrate `tools/gate/checks/` test declarations onto `"adapter"`).
2. **Converged Known-Red core (absorbs `tra5` base-replay & `tra6` item `test_selection`):** Build the Known-Red ledger schema/storage (per [`OQ-KR1`](#OQ-KR1)), wire `PlanCandidate` + Phase 1/Phase 2 red-first gating (per [`OQ-KR2`](#OQ-KR2)) into `tillr-gate` and `tillr-drain`, and land structured item `test_selection` (`tra6`) in one pass so `tillr-drain` does not migrate base-replay onto adapters only to immediately retire it.
3. **Migration, surfaces, and retirement:** Migrate the 50 entries in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json), ship the `tillr-view` / statusline / Observatory / watch surfaces, and delete legacy `disabled-tests.json`, Go-only selector parsing, and log-scraping fixer matchers.

*(Note: If the live `checkReads` leaf-selector whole-tree fallback bug in [`tools/tillr-drain/internal/trunkland/trunk.go`](../../tools/tillr-drain/internal/trunkland/trunk.go) recurs before `tra1`–`tra4` land, a small standalone bugfix resolving leaf selector parent check `reads` can land independently without changing this architecture.)*

---

## 5. Open questions

1. 💬 **OQ-KR1: Where should the authoritative Known-Red ledger live — tracked in Git, store-backed with optional export, or split by kind?**

   A developer runs `just test` locally and GitHub CI runs `just check-ci` while ten drain lanes land concurrently on `main`. Today [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) is tracked in Git (so local tests, CI, and cold store resets share identical exclusions), while trunk regressions live in ephemeral drain state (creating zero Git commits on `main`). Unifying both forces a choice between single-file Git parity and zero trunk commit churn.

   - **A — Tracked in Git (`tools/gate/known-red.json` replacing `disabled-tests.json`).** Local `just test`, CI, and fresh clones read the exact same exclusions automatically, and store resets lose nothing. Newly discovered trunk failures (`trunk-proof` or `base-replay`) land one small ledger commit carrying `Tillr-Disabled-By: trunk-proof` (`heavy.IsTrunkProofDisableCommit`, [trunk-proof quarantine anti-cascade guard](../reference/trunk-proof-quarantine-cascade.md)) so they do not self-trigger cascading heavy proofs (with the `D-TPQC3` marked-tip refusal scoped strictly to heavy-proof writes on a marked `run.TipSHA` so base-replay discoveries are never stranded); fixing and clearing commits omit the trailer and are proved normally.
   - **B — Store-backed authority with explicit export (`tillr-gate known-red export`).** Trunk proofs and landing settlement flip entries atomically with zero Git commits on `main`. Local `just test`, CI, and cold clones diverge until someone exports and commits, and store resets clear active entries until the next proof.
   - **C — Split by kind (tracked `flake` entries; store-backed `regression` entries).** Keeps durable flakes in Git for CI while avoiding commits for fast-moving regressions, at the cost of two persistence authorities merged on every read.

   <!-- vantage: question id=OQ-KR1 leaning="A (Tracked in Git) — keeps one authoritative source shared by tillr-gate, local just test, and CI, survives ephemeral store resets, and avoids extra commits on fix because the fixing candidate removes the entry in its own commit." -->

   _Leaning:_ A (Tracked in Git) — keeps one authoritative source shared by `tillr-gate`, local `just test`, and CI, survives ephemeral store resets, and avoids extra commits on fix because the fixing candidate removes the entry in its own commit.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-KR2: When a related candidate's red-first probe still fails on a `kind: regression` test, should a repo toggle allow it to ship or should it always hold?**

   A worker edits a file inside a large package's `read_scope` while one `regression` test in that package is already broken on `main`. Phase 1 runs only that broken test via `--include`, and it still fails in three seconds. Under [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1), tillr always parks the candidate behind `repair_item_id` until trunk heals; under [`operating-rulings.md` Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency), waiting on one stubborn bug can stall unrelated edits in the same package.

   - **A — Always hold behind `repair_item_id` (keep [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) strict, no toggle).** Every overlapping candidate that does not fix the regression waits until `repair_item_id` lands. Prevents compounding regressions; relies on narrow per-package `read_scope` to keep waits small.
   - **B — Hold by default, with an explicit per-repo toggle in `gate-policy.json` (`"hold" | "exclude-and-ship"`).** Preserves [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) out of the box. When a repo explicitly opts into `"exclude-and-ship"`, Phase 1 still runs first (so accidental fixes still clear the ledger), and on failure Phase 2 excludes that one known-red test so the candidate can prove zero new failures and ship while `repair_item_id` stays open.
   - **C — Always exclude and ship after the red-first probe fails.** Maximizes queue throughput everywhere, but allows new commits in the same package to stack on top of an active regression.

   <!-- vantage: question id=OQ-KR2 leaning="B (Hold by default with an explicit per-repo toggle) — preserves OQ-TRM1 safety by default while giving operators an explicit, zero-fallback escape hatch when one regression sits in a broad package." -->

   _Leaning:_ B (Hold by default with an explicit per-repo toggle) — preserves [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) safety by default while giving operators an explicit, zero-fallback escape hatch when one regression sits in a broad package.

   **Answer:**
   > _(empty — fill in when decided)_

---

## 6. What done looks like

An operator and implementing agent can verify the completed system against six observable outcomes:

1. **Zero unrelated execution or base-replay on Known-Red tests:** With an active Known-Red entry whose `read_scope` is `["tools/tillr-drain/drain/"]`, gating a candidate editing `docs/` or `tools/tillr-view/` passes that `TestID` in `exclude_tests`, executes `0` runs and `0` base-replays of that test, records `outcome: "known-red-excluded"` (never `"pass"`), and lands immediately.
2. **Sub-second red-first probing on related regressions, and mandatory proof on repairs:** Gating an ordinary candidate whose diff overlaps a `regression` entry's `read_scope` invokes Phase 1 (`mode: "include"`, `require_present: true`, `cache: false`) on only the overlapping red `TestID`(s); passing clears the entry (with signed `head_sha`-bound `test_report_ref` evidence) and auto-closes `repair_item_id` after Phase 2 passes, while failing stops before Phase 2 and follows the settled [`OQ-KR2`](#OQ-KR2) rule. Gating any `repair_item_id` candidate (`flake`, `regression`, or `legacy-unclassified`) or any candidate removing a tracked entry puts its targets into `proveTargets` (never `exclude_tests`), executes Phase 1 targeted proof, and refuses landing or clearing unless every target emits `outcome: "pass"`, `cached: false`, and zero `unattributed_errors`.
3. **Mandatory non-empty `read_scope`:** Schema validation rejects any Known-Red entry with empty or `nil` `read_scope`; leaf test selectors never fall back to `["."]`.
4. **Cross-runner generality:** Integration tests prove the identical Known-Red exclusion, repair-proof, and red-first inclusion flow on both `go-test` and `vitest` (and whole-check behavior on an opaque command check) with zero runner log scraping.
5. **Honest legacy migration and retirement:** [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) (50 entries) is migrated as migration-only `kind: "legacy-unclassified"` (never fabricating `"flake"` proof) and deleted; new `"legacy-unclassified"` entries are rejected by schema validation; `tillr-gate known-red classify` and repair items review/clear every legacy entry; and `tillr-gate`, `just test`, CI, `tillr-drain`, `tillr-item`, and `tillr-view` all read the unified ledger.
6. **Truthful visibility everywhere:** `tillr-view known-red`, `tillr-view status`, `tillr-view waiting`, the statusline/footer (`tools/tillr-view/statusline.go`), and Web Observatory (`TrunkView`) all display active Known-Red counts split by `regression`, `legacy-unclassified`, and `flake`, `read_scope`, covering `repair_item_id`, and explicit **`uncovered`** / **`fault: repair held`** markers when no progressing repair exists.

---

## Decision Ledger

Every `D-KR*` row below is a **designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn any of them.** Owner decisions [`OQ-KR1`](#OQ-KR1) and [`OQ-KR2`](#OQ-KR2) remain open above.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-KR1"></a>`D-KR1` | **Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this.** Define one runner-agnostic Known-Red entry schema keyed by canonical `test_key` (`FormatTestKey(test_id)` or opaque `check_id`) carrying `test_id`, `check_id`, mandatory non-empty `read_scope` (no silent fallback to `["."]`), `kind` (`"flake" \| "regression" \| "legacy-unclassified"`, with `"legacy-unclassified"` strictly migration-only and forbidden on new entries), `source`, `failed_on`, `first_line`, `recorded_at`, and store-projected (or stored, per [`OQ-KR1`](#OQ-KR1)) `repair_item_id`. | 2026-12-22 | [§2.1](#21-entry-schema-and-mandatory-read_scope-d-kr1) | No |
| <a id="D-KR2"></a>`D-KR2` | **Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this.** Separate pure `PlanCandidate` / `ApplyEvent` decisions from effectful I/O with strict one-writer rules: `tillr-drain` (under loop lock) is the sole automated ledger writer — under [`OQ-KR1`](#OQ-KR1) Option A, automated failure-recording commits (`trunk-proof` and `base-replay`) carry `heavy.DisableTrailer` (`heavy.IsTrunkProofDisableCommit`, [trunk-proof quarantine anti-cascade guard](../reference/trunk-proof-quarantine-cascade.md)) so they do not self-trigger cascading heavy proofs, the `D-TPQC3` marked-tip refusal is narrowed strictly to heavy-proof writes on a marked `run.TipSHA` so base-replay discoveries never strand on a marked tip, and accidental-fix clearances, repair candidates, and manual `tillr-gate known-red` commits omit `heavy.DisableTrailer` so normal heavy-proof scheduling applies — `tillr-gate` is a read-only gate consumer (unioning worktree + trunk tip, never excluding `proveTargets`, and exiting `4` on unreadable ledger per `R-TW-DR2`), `tillr-item sync` is the repair-coverage backstop, `Reclassify` requires recorded evidence for `"flake"` and rejects `"legacy-unclassified"`, and `absent`/`skipped` or missing-proof outcomes refuse candidates rather than clearing entries. | 2026-12-22 (amended 2026-12-23) | [§2.2](#22-pure-decision-vs-effectful-shell-one-writer-ownership-and-failure-modes-d-kr2) | No |
| <a id="D-KR3"></a>`D-KR3` | **Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this.** Drive candidate gating through `gate.adapter.run-request`: route every repair or entry-removal candidate's `proveTargets` (never excluded) through Phase 1 targeted proof (`mode: "include"`, `cache: false`, `require_present: true`, `prove_disabled: true`) and clear entries only on `head_sha`-bound `test_report_ref` `outcome: "pass"`, `cached: false`, zero `unattributed_errors`; for ordinary candidates, exclude unrelated, `flake`, and `legacy-unclassified` entries via `exclude_tests` (`known-red-excluded`, never `pass`), run overlapping `regression` entries first in Phase 1 via `mode: "include"`, and keep adapter-less opaque checks at whole-check granularity. Still-failing Phase 1 policy waits on [`OQ-KR2`](#OQ-KR2). | 2026-12-22 | [§3.1](#31-candidate-gating-decision-flow-d-kr3) | No |
| <a id="D-KR4"></a>`D-KR4` | **Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this.** Narrow `Loop.trunkAlreadyRed` base-replay strictly to first-seen unrecorded trunk failures: record confirmed failures immediately into the Known-Red ledger (idempotent `ApplyEvent(Add)` under the loop lock, exempt from the heavy-proof marked-tip refusal under [`OQ-KR1`](#OQ-KR1) Option A and carrying `heavy.DisableTrailer`), route the discovering candidate immediately through `PlanCandidate` (unrelated candidates re-gate with `exclude_tests` and land; related candidates follow [`OQ-KR2`](#OQ-KR2)), fold active `exclude_tests` into verdict cache digests, and supersede [`OQ-TG5`](./per-check-targeted-green.md#OQ-TG5) env-var hints for adapted checks via explicit Phase 1 `mode: "include"`. | 2026-12-22 (amended 2026-12-23) | [§3.2](#32-narrowing-base-replay-to-first-seen-failures-and-superseding-oq-tg5-d-kr4) | No |
| <a id="D-KR5"></a>`D-KR5` | **Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt)); the owner may overturn this.** Migrate all 50 entries in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) to the unified ledger as migration-only `kind: "legacy-unclassified"` (preserving exclusion continuity without fabricating `"flake"` proof, with derived non-empty `read_scope`, repair/triage coverage, `tillr-gate known-red classify`, and deterministic reproduction promotion to `"regression"`), retire legacy `disabled-tests.json`, Go-only selector parsing, and log-scraping fixer matchers while keeping explicit operator/mechanic-gated `revert-landing`, and project unified Known-Red status (separating `regression`, `legacy-unclassified`, and `flake`) in `tillr-view`, the statusline/footer, Web Observatory, and a responder-named watch anti-rot alert. | 2026-12-22 | [§4.1](#41-converging-toolsgatedisabled-testsjson-and-retiring-duplicate-paths-d-kr5) | No |
| <a id="D-KR6"></a>`D-KR6` | **Designer's decision (from saved idea [`item-idea-fa0dbd654c.txt`](../ideas/item-idea-fa0dbd654c.txt), applying the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and `R-TW-DR2`); the owner may overturn this.** Sequence Known-Red implementation strictly on top of [`test-runner-adapters.md`](./test-runner-adapters.md) slices `tra1`–`tra4` (noting [`OQ-TRA1`](./test-runner-adapters.md#OQ-TRA1)–[`OQ-TRA3`](./test-runner-adapters.md#OQ-TRA3) are already settled) and converge `tra5` (base-replay migration) and `tra6` (structured item `test_selection`) directly into Known-Red build slices so zero throwaway Go-only filtering code is built. | 2026-12-22 | [§4.2](#42-sequencing-with-test-runner-adaptersmd-d-kr6) | No |

---

## Closing item: settle questions and cut build slices

### Add build slices after settling known-red ledger questions

Today the gate and the drain track broken trunk tests in two disconnected places: a quarantined skip list that hides failing tests everywhere, and a base-replay pipeline that runs known-red tests on every candidate branch anyway and can stall unrelated landings when a leaf test lacks a narrow scope. Before engineers can replace both paths with one unified Known-Red ledger on top of the generic test-runner adapter contract, two product choices need the owner's ruling — where the authoritative ledger lives so local tests and CI stay consistent ([`OQ-KR1`](#OQ-KR1)), and whether a repository may opt into shipping overlapping work past a still-failing regression ([`OQ-KR2`](#OQ-KR2)). Neither question may be answered or removed without dated verbatim owner rulings ([`OQ-PR21`](../tillr/decision-provenance-review.md#OQ-PR21), [`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22), `D-PR3`); this closing item waits on the owner until both rulings are recorded, after which this design must be compacted into its decided form and cut into small, ordered build slices so each change lands cleanly behind the adapter substrate.

**Outcomes:**

- Fold the owner's answers to the two open policy questions into the Known-Red ledger design and advance the document to its decided stage.
- Cut the unified ledger, adapter-driven exclusion and red-first gating, legacy quarantine migration, and status-surface visibility into small, ordered build slices with clear prerequisites.
- Clear the open-decision waits on the roadmap so build work can dispatch as soon as the test-runner adapter substrate is in place.

**Agent Details:**

- **Waits on owner rulings:** [`OQ-KR1`](#OQ-KR1) and [`OQ-KR2`](#OQ-KR2) (must carry dated verbatim owner quotes before closing per [`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22) and `D-PR3`).
- **Ref:** [`OQ-KR1`](#OQ-KR1), [`OQ-KR2`](#OQ-KR2), [§4.2](#42-sequencing-with-test-runner-adaptersmd-d-kr6), and [`docs/design/known-red-ledger-plan.md`](./known-red-ledger-plan.md).
- **Where:** [`docs/design/known-red-ledger.md`](./known-red-ledger.md), [`docs/design/known-red-ledger-plan.md`](./known-red-ledger-plan.md), and [`docs/roadmap.md`](../roadmap.md).
- **Verify:** Run `uvx vantage-check docs/design/known-red-ledger.md docs/design/known-red-ledger-plan.md docs/roadmap.md` and `uvx vantage-check index` to confirm zero errors, zero open questions remaining in [`docs/design/known-red-ledger.md`](./known-red-ledger.md), and every build slice in [`docs/design/known-red-ledger-plan.md`](./known-red-ledger-plan.md) carries testable criteria and explicit `blocked_by` ordering against `tra1`–`tra4`.

<!-- tillr: item id="item-design-known-red-ledger-slices" seat="design" paths="docs/design/known-red-ledger.md,docs/design/known-red-ledger-plan.md,docs/roadmap.md" from="item-idea-fa0dbd654c" prose="2" -->

- **c1:** [`OQ-KR1`](#OQ-KR1) and [`OQ-KR2`](#OQ-KR2) in [`docs/design/known-red-ledger.md`](./known-red-ledger.md) are answered and compacted into the normative body and [Decision Ledger](#decision-ledger), frontmatter is updated to `status: accepted` and `stage: DECIDED`, and `uvx vantage-check` reports zero errors.
- **c2:** [`docs/design/known-red-ledger-plan.md`](./known-red-ledger-plan.md) is promoted from a draft seed to an accepted implementation plan (`status: accepted`, `stage: DECIDED`) with small, single-fence build tasks covering the unified Known-Red ledger schema and storage, adapter-driven `--include`/`--exclude` red-first candidate gating, migration of [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json), retirement of redundant base-replay acquittal and regex/prose fixer matching, and `tillr-view`/statusline/Observatory/watch visibility.
- **c3:** The first build task proves the smallest end-to-end vertical slice of Known-Red ledger exclusion and red-first inclusion through `gate.adapter.*` without Go-only log scraping or silent fallbacks (`R-TW-DR2`), and every task declares its explicit prerequisites against [`test-runner-adapters-plan.md`](./test-runner-adapters-plan.md) (`tra1`–`tra4`).
- **c4:** [`docs/roadmap.md`](../roadmap.md) removes [`OQ-KR1`](#OQ-KR1) and [`OQ-KR2`](#OQ-KR2) from its open blocking decisions table and reflects the settled build order.
