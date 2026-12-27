---
title: "Per-check targeted green, scope-aware red_cap, and fail-fast targeted fixer re-proof"
status: accepted
stage: BUILT
updated: 2026-12-25
tags:
  - tillr
  - drain
  - gate
  - heavy-proof
  - red-cap
  - fixer
  - design
summary: "Replaces global binary red/green trunk blocking with language-agnostic per-check green watermarks, scope-aware red_cap (disabled by default per owner direction), fail-fast targeted fixer verification, scoped ordinary-candidate fail-fast hints on known-red trunks, and a clean graduation path that preserves a global green summary without freezing unrelated work."
next: "TG-B1 through TG-B7 are built. Graduate this design to an implementation reference when the documentation graduation work reaches it."
depends-on:
  - ./landing-principles.md
  - ./trunk-repair-on-moving-trunk.md
  - ./trunk-repair-on-moving-trunk.md#OQ-TRM1
  - ../reference/trunk-fixer-scoping-pre-dispatch-and-briefing.md
  - ./tillr-graph-is-the-path.md
  - ./tillr-graph-is-the-path.md#decision-ledger
  - ../reference/gate.md
  - ../reference/gate.md#D-GR2
  - ../reference/gate.md#D-GR5
  - ../reference/gate.md#D-GR6
related:
  - ./test-runner-adapters.md
  - ../reference/trunk-proof-per-test-flaky-judgment.md
  - ../reference/tillr-restart.md#detached-trunk-proofs-across-a-loop-restart
  - ../tillr/decision-provenance-review.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof

**Status:** 2026-12-25. Audited against `3537bed9b836`; the runner, declaration and fixer-record claims in [Section 4.3](#43-ordinary-candidate-gates-on-a-known-red-trunk-d-tg8) were re-checked at `91e3bf343668` on 2026-12-25. Original six slices are built on `main`: `TG-B1` (`875ca24d`, per-check watermark ledger and scope-overlap primitives; shared `heavy` files later moved to [`tools/tillr/heavy/`](../../tools/tillr/heavy/) in `e5e0bfec`), `TG-B2` (`45345b6b`, derived global `refs/tillr/green`, scoped `ScopedUnprovedBaseNotice`/`UnprovedBaseNotice`, and `tillr-view` watermark table), `TG-B3` (`fbdc5ed0`, scope-aware `red_cap` policy, `CheckScoped`, and per-check hold release; shared `redcap` files later moved to [`tools/tillr/redcap/`](../../tools/tillr/redcap/) in `e5e0bfec`), `TG-B4` (`d461ef57`, targeted-first, fail-fast two-phase fixer verification), `TG-B5` (`b82bb7d0`, fail-fast runner hint protocol and `tillr-gate shards` opt-in; `tools/tillr-gate/goaffected` opt-in consumer landed in `7bef43cd`), and `TG-B6` (`efb023b0`, per-check `check_watermarks:<ref>` projection, `{{lagging_checks}}`, and `trunk-check-red-cap-advisory` watch rule). On 2026-12-20 (refined 2026-12-25), [`OQ-TG5`](#OQ-TG5) was withdrawn under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and settled by the designer's [`D-TG8`](#D-TG8), with slice `TG-B7` now built: ordinary gates receive per-check hints from red trunk sources and run again in full before inheriting a hinted failure. Its [companion implementation plan](./per-check-targeted-green-plan.md) is complete. Decisions `D-TG1` through `D-TG8` in the [Decision Ledger](#decision-ledger) are **the designer's decisions, not owner rulings**, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). Verbatim owner direction from the 2026-12-01 request is quoted directly below.

> **In short.** Treating trunk health as one global binary pointer (`refs/tillr/green`) forces one red check to taint every unrelated package, doc, and design, while trunk fixers and overlapping ordinary candidates pay for full heavy suites before proving the one check or unit already known red. Tracking green watermarks per check over language-agnostic file scopes, scoping `red_cap` to overlapping checks (disabled by default), and running fail-fast priority-ordered checks for fixers and overlapping known-red ordinary candidates keeps unrelated work moving and eliminates doomed red-trunk CPU burn without sacrificing after-merge landing velocity.

**Why it matters.** A single slow or flaky heavy check (for example `go-test-tillr-drain` or `tillr-docs`) holds `refs/tillr/green` behind `main` for hours, marking unrelated doc, design, and sibling-module lanes as unproved, tripping global lag alerts, and forcing trunk fixers and overlapping ordinary candidates through slow full-check runs on every attempt.

**The shape.** Four coupled pieces across [`tools/tillr-drain`](../../tools/tillr-drain/), [`tools/tillr-gate`](../../tools/tillr-gate/), [`tools/tillr-land`](../../tools/tillr-land/), and [`tools/tillr-view`](../../tools/tillr-view/): an authoritative per-check watermark ledger (`check-watermarks.json`, [Section 2](#2-per-check-targeted-green-watermarks-d-tg1-d-tg2)), a scope-aware `red_cap` disabled by default ([Section 3](#3-scope-aware-red_cap-d-tg3-d-tg4)), fail-fast targeted fixer verification and known-red ordinary-candidate hints with a language-agnostic runner hint protocol ([Section 4](#4-fail-fast-targeted-fixer-re-proof-d-tg5-d-tg6-d-tg8)), and a derived global green summary ([Section 5](#5-clean-graduation-path-and-global-green-summary-d-tg7)).

**Cost.** One atomic JSON watermark file beside `heavy-progress.json`, four optional environment variables in `tillr-gate` (`TILLR_GATE_FAIL_FAST`, `TILLR_GATE_PRIORITY_UNITS`, `TILLR_GATE_HINT_CHECKS`, and `TILLR_GATE_PRIORITY_UNITS_BY_CHECK`), and reordering `settleFixerGate` to verify targeted checks before the ordinary gate. Adds zero language-specific parsers or hardcoded check IDs to tillr core and zero extra serialization to ordinary landings.

**Start at** [Section 2](#2-per-check-targeted-green-watermarks-d-tg1-d-tg2) for per-check watermarks, [Section 3](#3-scope-aware-red_cap-d-tg3-d-tg4) for scope-aware `red_cap`, and [Section 4](#4-fail-fast-targeted-fixer-re-proof-d-tg5-d-tg6-d-tg8) for fail-fast fixer verification and known-red ordinary-candidate hints.

**Needs your ruling:** None - [`OQ-TG1`](#OQ-TG1) through [`OQ-TG4`](#OQ-TG4) are settled owner rulings, [`OQ-TG5`](#OQ-TG5) was withdrawn under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), and `D-TG1` through `D-TG9` (9 designer's decisions in the [Decision Ledger](#decision-ledger)) are the designer's decisions that the owner may overturn.

**Reads with:** [`landing-principles.md`](./landing-principles.md) (the standing rulings every mechanism must satisfy), [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md) (`D-TRM1`–`D-TRM4` and owner ruling [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B), [`trunk-fixer-scoping-pre-dispatch-and-briefing.md`](../reference/trunk-fixer-scoping-pre-dispatch-and-briefing.md) (single-cause fixer scoping, pre-dispatch tip checks, and cross-fixer briefing), and [`docs/reference/gate.md`](../reference/gate.md) (`refs/tillr/green`, `D-GR2`, `D-GR5`, and the trunk fixer's gate).

**Terms.** **Check watermark** *(coined here)*: the newest trunk commit SHA at which one named check is proved green (directly executed or carried forward across disjoint landings). **Effective scope** *(coined here)*: the set of repository path prefixes covering a check - its declared `reads` from the check's JSON file, narrowed by any observed affected-path mapping emitted by the gate or check runner, without language-specific parsing in tillr core. **Predicted scope** *(coined here)*: an item's declared `allowed_paths` plus derived companions (`fencePaths` in [`stager_bridge.go`](../../tools/tillr-drain/drain/stager_bridge.go), forwarding to `stager.FencePaths` in [`internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go)), known before execution. **Actual scope** *(coined here)*: the exact changed file paths in `base..head`, known once a candidate commits.

---

## 1. Owner direction and current state in the tree

### 1.1 Owner direction (2026-12-01, verbatim)

This design answers two verbatim statements from the owner on 2026-12-01:

> *"can we have a happy medium somehow? can we get a 'targetted green' or something? anything where the whole gate has to run with no work going on just seems entirely wasteful"*

> *"yes, I like this idea. scope red/green to our predicted or actual file scope. disable red_cap for now and let's see what happens and how quickly we can heal ourselves."*

### 1.2 What exists in the tree today (`3537bed9b836`)

Verified against the tree at `3537bed9b836` (originating from the pre-build baseline at `adc2448a0ec7`):

1. **Per-check watermark ledger, derived global green pointer, and watch projection (`TG-B1` in `875ca24d`, `TG-B2` in `45345b6b`, `TG-B6` in `efb023b0`).** [`tools/tillr/heavy/watermarks.go`](../../tools/tillr/heavy/watermarks.go) (moved from `tools/tillr-drain/heavy/` in `e5e0bfec`, with [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go) retained as a compatibility bridge) and [`tools/tillr-drain/heavyrun/watermarks.go`](../../tools/tillr-drain/heavyrun/watermarks.go) persist `check-watermarks.json` on each individual check completion and derive global `refs/tillr/green` (`heavy.GreenRef` in [`tools/tillr/heavy/status.go`](../../tools/tillr/heavy/status.go), written by loop-lock-authorized `HeavyRunner` in [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go) / [`heavy_authority.go`](../../tools/tillr-drain/heavyrun/heavy_authority.go)) from the oldest active required check watermark. `ScopedUnprovedBaseNotice` and `UnprovedBaseNotice` in [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go) (forwarded via `scopedUnprovedBaseNotice` in [`tools/tillr-drain/drain/stager_bridge.go`](../../tools/tillr-drain/drain/stager_bridge.go), called from [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) scope warnings to predicted item paths, `tools/tillr-view` surfaces the per-check watermark summary alongside global `refs/tillr/green`, and [`tools/tillr/watch/check_watermarks.go`](../../tools/tillr/watch/check_watermarks.go) plus [`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) expose `check_watermarks:refs/heads/main`, `{{lagging_checks}}`, and the per-check `trunk-check-red-cap-advisory` rule. Binary builds under [`D-GR5`](../reference/gate.md#D-GR5) remain on global `refs/tillr/green` per [`OQ-TG3`](#OQ-TG3).
2. **Broad declared `reads` on heavy checks.** Check declarations under `tools/gate/checks/*.json` (loaded by [`checkfiles.go`](../../tools/tillr-gate/checkfiles.go)) declare `reads` prefixes (empty defaults to `"."`, whole tree). At the `72fc54f76a60` baseline snapshot, [`go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) declared `27` `reads` entries and [`tillr-docs.json`](../../tools/gate/checks/tillr-docs.json) declared `24` `reads` entries spanning most `tools/tillr*` modules.
3. **Scope-aware `red_cap` policy and `CheckScoped` are built (`TG-B3` in `fbdc5ed0`), disabled by default.** Owner ruling [`OQ-GP7`](./tillr-graph-is-the-path.md#decision-ledger) (2026-11-18) removed the global landing-count/time `red_cap` ([`OQ-GR1`](../reference/gate.md#OQ-GR1)). `ReadGatePolicy` in [`tools/tillr/redcap/policy.go`](../../tools/tillr/redcap/policy.go) (moved from `tools/tillr-drain/redcap/` in `e5e0bfec`, with [`tools/tillr-drain/redcap/redcap.go`](../../tools/tillr-drain/redcap/redcap.go) retained as a compatibility alias) parses the optional `red_cap` block in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) (`enabled: false`, `landings: 5`, `minutes: 30`), `redcap.CheckScoped` and `redcap.CheckRepo` in [`tools/tillr/redcap/cap.go`](../../tools/tillr/redcap/cap.go) evaluate per-check scope-overlapping landings and elapsed red time (preserving `redcap.Exempt` and populating `OverlappingChecks`, `OverlappingPaths`, and `FixerItems` on `redcap.Hold`, while retaining `redcap.Check` as a `(nil, nil)` compatibility stub), and [`tools/tillr-drain/drain/red_cap.go`](../../tools/tillr-drain/drain/red_cap.go), [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go), and [`tools/tillr-view/waiting_red_cap_test.go`](../../tools/tillr-view/waiting_red_cap_test.go) wire per-check hold enforcement, automatic release, and waiting-surface visibility.
4. **Targeted-first, fail-fast two-phase fixer verification and runner hint consumers are built (`TG-B4` in `d461ef57`, `TG-B5` in `b82bb7d0`, `goaffected` consumer in `7bef43cd`); ordinary-candidate hint export (`TG-B7`) is also built.** [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) (`runFixerPhase1`, `finishFixerPhase2`, `settleFixerGate`) and [`tools/tillr-drain/fixer/fixer_gate.go`](../../tools/tillr-drain/fixer/fixer_gate.go) (`SortFixerChecks`, `WriteFixerPhase1Verdict`) run targeted fixer checks sorted narrowest/recently-failed first and stop on the first `Fail` (returning `RefusalGate`) or `checkresult.Unknown` (`error`/`stalled` from `classifyFixerCheckWord` in [`tools/tillr/checkresult/classify.go`](../../tools/tillr/checkresult/classify.go), recording `gateFault`) before running the ordinary pre-merge gate (`dropped`/`absent` map to `checkresult.Unavailable` and are logged to `fixer-named.log` as omitted checks). Fixer verification exports `TILLR_GATE_FAIL_FAST` and `TILLR_GATE_PRIORITY_UNITS` via `fixerCheckHintEnv` / `fixerPriorityUnits` in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go), [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) (`programWithEnv` and `checkProcessEnv` strip `gateHintEnv`), and [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go). Both [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/) (`env.go`, `runner.go`, `cli.go`) and [`tools/tillr-gate/goaffected/hints.go`](../../tools/tillr-gate/goaffected/hints.go) (`FailFastEnv`, `PriorityUnitsEnv`, `priorityPkgMatches`, `invocationHasPriority`, `priorityTopTests`, exercised via `goaffected.RunSelectedTests`, `goaffected.Selection`, `goaffected.SelectedPackage`, and `goaffected.RunOptions`) opt into priority unit scheduling and fail-fast cancellation. `ordinaryGateHintEnv` in [`gate_hints.go`](../../tools/tillr-drain/drain/gate_hints.go) collects red trunk evidence, skips disabled selectors and superseded fixers, and writes isolated per-check unit files. `startOrAttachDetachedGate` strips inherited hints and exports only the planned recipients. `checkEnvWithStripped` routes those hints to each recipient. Before promoting a hinted failure, settlement requests one full gate on the same base and head ([Section 4.3](#43-ordinary-candidate-gates-on-a-known-red-trunk-d-tg8)).

---

## 2. Per-check targeted green watermarks (`D-TG1`, `D-TG2`)

### 2.1 Authoritative per-check watermark ledger (`D-TG1`)

By the designer's decision (`D-TG1`, which the owner may overturn), tillr promotes per-check trunk proof state from ephemeral restart resumption (`heavy-progress.json`) to an authoritative, single-writer ledger at `<git-common-dir>/tillr-gate/check-watermarks.json`.

**Single writer and concurrency.** Only the loop-lock-authorized `HeavyRunner` ([`heavy_authority.go`](../../tools/tillr-drain/heavyrun/heavy_authority.go)) writes `check-watermarks.json`, atomically via temp-file + `fsync` + `rename` (`PublishHeavyJSON`). Every other process (`tillr-land`, `tillr-drain` planners and stagers, `tillr-view`, `tillr-watch`) is strictly read-only. Because `HeavyRunner` already holds `heavy-running.lock` and `tillr-loop.lock`, concurrent writers cannot arise.

**Schema.** `check-watermarks.json` stores a versioned map keyed by `check_id`:

```json
{
  "version": 1,
  "updated_at": "2026-12-01T21:40:00Z",
  "checks": {
    "go-test-tillr-drain": {
      "check_id": "go-test-tillr-drain",
      "status": "red",
      "green_commit": "177b2b395fdd...",
      "green_tree_sha": "9a8b7c6d...",
      "proved_at": "2026-12-01T19:10:00Z",
      "carried_from": "",
      "last_judged_commit": "adc2448a0ec7...",
      "red_since_commit": "2b1b13a805ae...",
      "red_since_at": "2026-12-01T20:05:00Z",
      "effective_reads": ["tools/tillr-drain/", "tools/tillr-gate/"],
      "failing_units": ["tools/tillr-drain/drain:TestFoo"],
      "fixer_item": "fixer-main-2b1b13a805ae"
    },
    "tillr-docs": {
      "check_id": "tillr-docs",
      "status": "green",
      "green_commit": "adc2448a0ec7...",
      "green_tree_sha": "4e5f6a7b...",
      "proved_at": "2026-12-01T21:38:00Z",
      "carried_from": "177b2b395fdd...",
      "last_judged_commit": "adc2448a0ec7...",
      "effective_reads": ["docs/", "README.md", "AGENTS.md"]
    }
  }
}
```

**Exact triggers and pure state transitions.** Planning the next watermark state is a pure function `AdvanceWatermark(prior, tip, tipTree, changedSincePrior, verdict, now) -> next`; persisting it is the effectful shell in `HeavyRunner`:

1. **On each individual check completion during a trunk proof** (not waiting for the entire heavy tier to finish):
   - `Pass`: set `status = "green"`, `green_commit = tip`, `green_tree_sha = tipTree`, `proved_at = now`, `last_judged_commit = tip`, `carried_from = ""`, and clear `red_since_commit`, `red_since_at`, `failing_units`, `fixer_item`.
   - `Fail`: preserve `green_commit` and `green_tree_sha`; set `status = "red"`, `last_judged_commit = tip`; if transitioning from non-red (or `red_since_commit == ""`), set `red_since_commit = tip` and `red_since_at = now`; record opaque `failing_units` emitted by the runner and active `fixer_item` once filed.
   - `Unavailable` (`error`, `stalled`, or `dropped`): preserve `green_commit`, `red_since_commit`, and `red_since_at`; set `status = "unknown"`, `last_judged_commit = tip`. Under [Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), `"unknown"` is never treated as `"green"` and never clears an active `"red"`.
2. **On tip advance before re-running unchanged checks (carry-forward):** When `tip` advances to a descendant `tip'` and `changed = diff(last_judged_commit, tip')` has zero overlap with a `"green"` check's `effective_reads` (and `remember != false`, and `effective_reads` is non-empty and not `"."`), carry the check forward immediately: `green_commit = tip'`, `green_tree_sha = tree(tip')`, `carried_from = prior.green_commit`, `last_judged_commit = tip'`. A check with `reads: []` or `["."]` (whole-tree) or `remember: false` never carries forward across a non-empty diff.
3. **On fixer landing that proves check `X`:** When a candidate (or an explicit operator/mechanic-gated revert; automatic post-gate revert was removed by the 2026-12-22 owner ruling in [operating rulings 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)) lands with a `gate.verdict` proving check `X` passed on the landed tree (or `D-TFS3` pre-dispatch tip check proves `X` passed on `checked_tip`), `HeavyRunner` advances `X`'s watermark to that proved commit immediately without waiting for an unrelated check `Y` in the heavy tier.

**Degenerate inputs and existing state migration:**
- **Absent `check-watermarks.json` on upgrade:** On first read, initialize each active heavy declaration from existing `refs/tillr/green` (`green.json`), `heavy-progress.json`, and `heavy.json`. Any check with no prior record starts as `status: "unknown"`, `green_commit: ""`.
- **Deleted or renamed check declaration:** A check ID no longer present in `tools/gate/checks/` is pruned from `check-watermarks.json` on the next proof cycle and never holds a landing.
- **Trunk history rewrite (`trunk_rewrites`):** `green_commit`, `last_judged_commit`, and `red_since_commit` translate through `RewriteResolve` / `green_tree_sha`, matching `heavy.GreenProof`.
- **Corrupt or unreadable file:** Never silently treat all checks as green; report a read fault and fall back to `status: "unknown"` until the next `HeavyRunner` write repairs the file.

### 2.2 Language-agnostic file scope resolution (`D-TG2`)

By the designer's decision (`D-TG2`, which the owner may overturn), tillr core (`tillr-drain`, `tillr-land`, `tillr-gate` core) contains **zero language-specific parsers**. Every check's `effective_reads` comes strictly from two language-agnostic inputs:

1. **Declared `reads` in the check's JSON file** (`tools/gate/checks/<id>.json`, loaded by [`checkfiles.go`](../../tools/tillr-gate/checkfiles.go)): static repository-relative file or directory prefixes (e.g., `docs/`, `tools/tillr-view/`).
2. **Observed affected-path scope emitted by the repository's gate or check runner:** A check command (or a repo-configured affected-check mapper) may optionally write a structured JSON list of repository-relative path prefixes (`observed_reads`) alongside its verdict or failure record - for example, narrowing a red `go-test-tillr-drain` failure to the specific package directory (`tools/tillr-drain/drain/`) rather than all `27` `reads` entries. When `observed_reads` is present and non-empty on a red check, scope overlap checks use `observed_reads`; when absent or empty, tillr falls back to the check's declared `reads` (and whole-tree `"."` when declared `reads` is empty).

**Scope overlap predicate (pure function):** `ScopesOverlap(candidatePaths, checkReads) -> (bool, []string)` reuses `fixer.ReadsCoverPath` prefix semantics:
- If `candidatePaths` is empty, return `(false, nil)`.
- If `checkReads` is empty or contains `"."`, behavior follows [`OQ-TG1`](#OQ-TG1) (Option A: whole-tree overlap only when `status == "red"`, never when `status == "unknown"`).
- Otherwise, return `true` and the sorted intersecting paths whenever any path in `candidatePaths` matches any prefix in `checkReads`.

**Forbidden behavior:** Tillr core must never parse `.go` imports, `Cargo.toml`, `pyproject.toml`, or `package.json` to infer check scope. Language-specific dependency graphs belong strictly inside repo-configured check commands or external gate plugins that emit plain path prefixes.

---

## 3. Scope-aware `red_cap` (`D-TG3`, `D-TG4`)

### 3.1 Policy configuration - disabled by default (`D-TG3`)

Honoring the owner's 2026-12-01 direction (*"disable red_cap for now and let's see what happens and how quickly we can heal ourselves"*) and reconciling [`OQ-GP7`](./tillr-graph-is-the-path.md#decision-ledger) with [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B, by the designer's decision (`D-TG3`, which the owner may overturn):

1. **Optional `red_cap` block in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json):**
   ```json
   {
     "landing_strategy": "after-merge",
     "budget_ms": 10000,
     "lane_base": "tip",
     "red_cap": {
       "enabled": false,
       "landings": 5,
       "minutes": 30
     }
   }
   ```
2. **Defaults with units:** When `red_cap` is omitted from `gate-policy.json`, `enabled` defaults to **`false`**, `landings` defaults to **`0` landings** (disabled), and `minutes` defaults to **`0` minutes** (disabled). When `enabled: true`, at least one of `landings > 0` or `minutes > 0` must be set (explicit `null` or negative values are refused by `ReadGatePolicy`, matching [`policy.go`](../../tools/tillr/redcap/policy.go)).
3. **No global binary `red_cap` mode:** Even when `enabled: true`, `red_cap` is always evaluated per failing check against candidate file scope - never as a global freeze on unrelated work.

### 3.2 Per-check cap evaluation and scope matching (`D-TG4`)

By the designer's decision (`D-TG4`, which the owner may overturn), [`tools/tillr/redcap/cap.go`](../../tools/tillr/redcap/cap.go) retains `redcap.Check` as a compatibility stub returning `(nil, nil)` and performs pure scope-aware evaluation via `CheckScoped(policy, watermarks, candidateScope, passedOnCandidate, landedCommits, itemID, ref, now)` (taking `landedCommits []LandedCommit` ordered oldest-to-newest):

```mermaid
flowchart TD
    start["Candidate ready to land"] --> exempt{"redcap.Exempt(ref, itemID)?"}
    exempt -->|Yes: fixer, revert, disable, patch/*| land["Proceed to lander"]
    exempt -->|No| enabled{"red_cap.enabled == true?"}
    enabled -->|No| trm1["Apply OQ-TRM1 Option B on overlapping red checks"]
    enabled -->|Yes| overlap{"Actual diff overlaps any red check X past cap?"}
    overlap -->|No: unrelated docs, designs, green packages| land
    overlap -->|Yes| proved{"Candidate verdict already proved X green?"}
    proved -->|Yes| land
    proved -->|No| hold["Hold with ReasonRedCap naming X, paths, and fixer"]
```

1. **Exemptions preserved:** `redcap.Exempt(ref, itemID)` continues to exempt `fixer-main-*`, `revert-main-*`, `disable-main-*`, and `patch/*` deliveries so repair work can always land.
2. **Per-check breach calculation (cost does not rise with unrelated trunk activity):** For each check `X` in `check-watermarks.json` with `status == "red"`:
   - `landings_since_X` counts only landed trunk commits in `X.green_commit..tip` (or `X.red_since_commit..tip` if `X` has never been green) whose diff overlapped `X.effective_reads`. Unrelated doc, design, or sibling-module landings never increment `landings_since_X` ([Landing Principles §2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)).
   - `minutes_since_X` is `floor((now - X.red_since_at).Minutes())`.
   - `X` is **past cap** iff `(policy.Landings > 0 && landings_since_X >= policy.Landings)` or `(policy.Minutes > 0 && minutes_since_X >= policy.Minutes)`.
3. **Actual vs. predicted scope:**
   - **At landing time (`tillr-land` and `redCapHold.current`):** uses the candidate's **actual scope** (`git diff --name-only base..head`).
   - **At dispatch / planning time:** uses the item's **predicted scope** (`fencePaths(item.AllowedPaths)`). Per [`OQ-TG2`](#OQ-TG2) (Option A), enabling `red_cap` holds landings only - parallel worker execution continues building unrelated items and overlapping items without pausing dispatch.
4. **Composition with [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B:**
   - When `red_cap.enabled == false` (default): [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B governs overlapping candidates (run the red check before landing; land as the fix on pass; hold behind `fixer-main-<sha>` on fail). Unrelated candidates land immediately with `pass-inherited`.
   - When `red_cap.enabled == true`: a candidate overlapping a red check `X` that is **past cap** is held immediately with `ReasonRedCap` (retaining its already-gated commit without burning another pre-merge heavy run of `X`). A candidate overlapping a red check `X` that is **below cap** still follows [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B.
5. **Release and visibility ([Landing Principle §7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)):**
   - `redcap.Hold` adds `OverlappingChecks []string`, `OverlappingPaths []string`, and `FixerItems []string` so `tillr-view waiting` and `tillr drain why` state the exact failing check(s), intersecting paths, and active fixer(s).
   - A `redCapHold` lifts automatically as soon as every check in `OverlappingChecks` reaches `status == "green"` in `check-watermarks.json` (even if an unrelated check `Y` remains red), or when `red_cap.enabled` is turned off, or when `ObservedTrunk` advances and supersession settles the candidate.
   - **Failure path:** If `check-watermarks.json` cannot be read at landing time, do not silently fabricate a hold or silently bypass an active policy error - record a `verdict-error` / store-read fault without consuming the candidate's standing ([Landing Principle §1](./landing-principles.md#1-a-refusal-must-be-a-verdict)).

---

## 4. Fail-fast targeted fixer re-proof (`D-TG5`, `D-TG6`, `D-TG8`)

### 4.1 Targeted-first, fail-fast fixer gate order (`D-TG5`)

By the designer's decision (`D-TG5`, which the owner may overturn), trunk fixer verification in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) is reordered into two sequential phases so a fixer repairing check `X` pays only for `X` (and its failing units first) before paying for anything else:

1. **Phase 1 - Targeted failing checks first, fail-fast:**
   - **Check ordering (pure function):** Sort the fixer's named checks `ids` from most specific to broadest: leaf failing unit selectors (e.g., `go-test:<module>:<pkg>:<TestName>` or runner-emitted unit selectors) first, then narrow named checks, then broader declaration checks; ties break toward the check that failed on the fixer's immediately preceding attempt.
   - **Stop on first failure or error:** Run each check in order. On the **first** `Fail` outcome, stop immediately, skip all remaining checks in `ids` and skip Phase 2, write the failing `gate.verdict` with the failing check's log reference, and return `RefusalGate` to the fixer worker. On the **first** `checkresult.Unknown` (`error`/`stalled` from `classifyFixerCheckWord` in [`tools/tillr/checkresult/classify.go`](../../tools/tillr/checkresult/classify.go)) outcome, stop immediately and record `gateFault` ([Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)). Explicitly omitted upstream or absent selectors (`dropped`/`absent`) classify as `checkresult.Unavailable`, are logged to `fixer-named.log`, and do not halt Phase 1.
   - **No full heavy tree:** A fixer repairing check `X` never runs unrelated heavy checks `Y, Z` during candidate verification.
2. **Phase 2 - Ordinary pre-merge gate only after Phase 1 passes:**
   - Once every named check in `ids` answers `Pass`, run the ordinary pre-merge gate (`tier: "fast"`, scoped to the fixer's changed paths) to catch fast-check regressions and emit the final `gate.verdict` binding `(base_sha, head_sha^{tree})` for `tillr-land`.
   - **Degenerate case (`len(ids) == 0`):** Skip Phase 1 and run the ordinary pre-merge gate directly (preserving existing behavior).
   - **Failure path in Phase 2:** If Phase 1 passes and Phase 2 fails, return `RefusalGate` naming the Phase 2 regression while noting in the verdict that Phase 1 passed.

### 4.2 Language-agnostic fail-fast runner hint protocol (`D-TG6`)

By the designer's decision (`D-TG6`, which the owner may overturn; extended to ordinary candidate gates on a known-red trunk by [`D-TG8`](#D-TG8)), `tillr-gate`, `ProcessSteps.fixerCheck`, and `ProcessSteps.startOrAttachDetachedGate` pass optional, language-agnostic environment variables to opt-in check runners:

| Variable | Value | Contract |
| :--- | :--- | :--- |
| `TILLR_GATE_FAIL_FAST` | `"1"` (always set during fixer Phase 1; set during ordinary candidate gates only when a non-empty recipient set matches active red trunk state per [`D-TG8`](#D-TG8); unset and stripped otherwise) | Tells a check runner that supports early exit to stop remaining shards/units as soon as any unit fails and return its normal failing exit code. |
| `TILLR_GATE_PRIORITY_UNITS` | Absolute path to a JSON file containing `["<opaque-unit-id>", ...]` (written in the run's scratch or gate dir; unset when empty for that check) | Passes the opaque unit/shard IDs emitted by a check runner or test-runner adapter in `check-watermarks.json`'s `failing_units` (or `drain.fixer-logs`) so a runner can execute previously failing units/shards **first**. |
| `TILLR_GATE_HINT_CHECKS` | Comma-separated list of opaque `PlanCheck.CheckID` values (unset during fixer Phase 1; required to be non-empty during ordinary candidate gates per [`D-TG8`](#D-TG8); always stripped before spawning child checks) | Tells `tillr-gate` (`checkEnvWithStripped`) which checks may receive fail-fast and priority-unit hints while keeping `tillr-gate` core free of hardcoded check IDs. |
| `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` | Absolute path to a JSON object `{"<check_id>": "<abs-path-to-check-units.json>", ...}` (set during ordinary candidate gates when at least one recipient has units; always stripped before spawning child checks) | Gives each matching `PlanCheck.CheckID` its own `TILLR_GATE_PRIORITY_UNITS` file, holding only IDs that an adapter or runner emitted for that check. A check with no entry gets no priority units. |

- **Zero language-specific parsing in tillr core:** Tillr core treats every entry in `failing_units` as an opaque UTF-8 string produced by the check runner or test-runner adapter and handed back verbatim via `TILLR_GATE_PRIORITY_UNITS`.
- **Opt-in by check runners:**
  - In this repository, [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/) (the Go sharded test runner invoked by `go-test-*.json`) and [`tools/tillr-gate/goaffected`](../../tools/tillr-gate/goaffected/) (invoked by [`go-affected.json`](../../tools/gate/checks/go-affected.json), landed in `7bef43cd`) opt in by reading `TILLR_GATE_PRIORITY_UNITS` to run previously failing packages/tests first and reading `TILLR_GATE_FAIL_FAST=1` to cancel unstarted shards/invocations on the first failure.
  - Any non-Go repository adopting tillr (Python/pytest, Rust/cargo, JS/vitest, etc.) opts in by reading the same two child environment variables (`TILLR_GATE_FAIL_FAST` and `TILLR_GATE_PRIORITY_UNITS`) inside its check wrapper script.
- **Graceful fallback:** A check command that does not read either variable runs normally and returns its usual exit code; Phase 1's cross-check fail-fast and targeted-first ordering still apply.
- **Integration with [`trunk-fixer-scoping-pre-dispatch-and-briefing.md`](../reference/trunk-fixer-scoping-pre-dispatch-and-briefing.md):** `D-TFS1`–`D-TFS4` scope each fixer to one failure cause, verify named failures at the tip before dispatch, and project earlier fixer outcomes into the brief; `D-TG5`–`D-TG6` verify the fixer's resulting candidate fail-fast without running the full heavy tree.

### 4.3 Ordinary candidate gates on a known-red trunk (`D-TG8`)

*Designer's decision (from an operator request); the owner may overturn this.*

**Why standing rulings decide this without an open owner question.** Extending [`D-TG6`](#D-TG6) (itself a designer's decision) to ordinary candidate gates over a known-red trunk is a pure efficiency optimization with zero correctness or landing-policy impact:
- A **passing** candidate still runs every remaining affected unit to completion after its priority units pass - proof strength is unchanged ([Section 0.1 of the operating rulings](../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing)).
- A **failed** hinted check never ran its cancelled units, so its failure is not inherited as it stands. The candidate is gated again in full first (rule 5 below).
- On a **green** trunk or whenever no active red trunk check overlaps the candidate's diff, hints are unset and stripped - ordinary candidate failure diagnostics are unchanged.
- On an **overlapping red** trunk, [`OQ-GP7`](./tillr-graph-is-the-path.md#decision-ledger) (`D-GP14`) and [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B already forbid landing unless the candidate makes the overlapping red check pass; running 10–38 minutes of remaining packages after the known-red unit has already failed burns CPU without changing the verdict, violating [Section 0.2](../reference/operating-rulings.md#02-speed-and-ceremony-parity-with-isolated-subagents), [Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency), [Section 1.6](../reference/operating-rulings.md#16-kill-obsolete-red-heavy-proofs-immediately), and the owner's 2026-12-01 direction in [Section 1.1](#11-owner-direction-2026-12-01-verbatim). Keeping hints fixer-only (the rejected Option B of withdrawn [`OQ-TG5`](#OQ-TG5)) or exporting priority ordering without `TILLR_GATE_FAIL_FAST=1` (rejected Option C) leaves that CPU burn intact.

**Pure decision vs. effectful shell.** Computing ordinary-candidate hints is a pure, language-agnostic function `PlanOrdinaryCandidateGateHints(changedPaths, sources, checkDecls, isForkDelivery) -> OrdinaryCandidateGateHints{Active bool, CheckHints map[string]CheckHint}` where each `CheckHint` carries `{FailFast bool, PriorityUnits []string}` for one verified recipient `PlanCheck.CheckID`. Reading trunk state, resolving supersession, adapting language-specific red selectors into core-agnostic `RedTrunkHintSource` values, writing per-check JSON files, and configuring the subprocess environment belong strictly to the effectful shell and test-runner adapter boundary invoked by `startOrAttachDetachedGate` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)).

1. **Where runner IDs and path metadata come from (adapters key every ID by the check that consumes it; zero language parsing in core):**
   - `PlanOrdinaryCandidateGateHints` consumes only `RedTrunkHintSource{SourceCheckID string, ScopePaths []string, PriorityUnitsByCheck map[string][]string}` records. Each key of `PriorityUnitsByCheck` is the check ID whose runner will read the IDs, and its value holds IDs in that runner's own format. Core treats keys and IDs as opaque. It **never** copies IDs from one key to another, **never** parses `go-test:...` or any other language-specific selector syntax, and **never** infers filesystem paths from IDs ([`D-TG2`](#D-TG2)).
   - **Why the consumer is the key.** Overlapping `reads` show that two checks cover the same files. They do not show that one runner understands the other's IDs. This repository already has two formats: for a package named by directory, `matchPriorityTests` in [`tools/tillr-gate/shards/env.go`](../../tools/tillr-gate/shards/env.go) matches the module-relative path (`internal/cli:TestBroken`), while `invocationHasPriority` in [`tools/tillr-gate/goaffected/hints.go`](../../tools/tillr-gate/goaffected/hints.go) matches the repository-relative path (`tools/tillr/internal/cli:TestBroken`). Both accept the full Go import path.
   - **Source 1 - Active red watermarks (`check-watermarks.json`):** For every entry with `status == "red"` (never `"unknown"`, per [`OQ-TG1`](#OQ-TG1) and [Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)), construct `RedTrunkHintSource` with:
     - `SourceCheckID = wm.CheckID`;
     - `ScopePaths = heavy.EffectiveCheckReads("red", wm.Reads, wm.ObservedReads)` (plain repository-relative path prefixes from runner-emitted `observed_reads` when non-empty, else declared `reads`, else whole-tree `["."]`); and
     - `PriorityUnitsByCheck = {wm.CheckID: wm.FailingUnits}`, or an empty map when `failing_units` is empty. The check's own runner emitted these IDs, so no other check may receive them.
     - An entry whose check ID is a selector that a test-runner adapter recognizes goes through that adapter instead, as in Source 2.
   - **Source 2 - Active non-superseded trunk-fixer records (`fixer-main-*`):** For each open `fixer-main-*` item, take each red check named in its `trunk-green` criterion that is not superseded (rule 2 below):
     - **A selector the Go test-runner adapter recognizes** (`go-test:<module>:<pkg>:<TestName>`, parsed by `fixer.ParseGoTestSelector` in [`tools/tillr-drain/fixer/scope.go`](../../tools/tillr-drain/fixer/scope.go)). The adapter returns:
       - `SourceCheckID`: the module's suite check, `go-test-<module name>`, the first ID from `GoSuiteProofIDs` in [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go);
       - `ScopePaths`: the selector's module directory (for example `["tools/tillr/"]`), the same scope `goTestSelectorReads` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) gives that red test; and
       - `PriorityUnitsByCheck`: one entry for each check whose Go runner the adapter knows, namely the suite check above (run by `shards`) and `GoAffectedCheckID` (run by `go-affected`). When `<pkg>` is an import path, which is what `DeclarationGoSuiteFailures` records, both entries hold `<import-path>:<TestName>`. When `<pkg>` is a directory (`.`, or a path that starts with `./`), the suite entry holds the module-relative form and the `go-affected` entry holds the repository-relative form from `fixer.TargetGoPackage`. `TargetGoPackage` must not be applied to an import path: it would join the module directory to it and name no package.
     - **Any other check ID:** `PriorityUnitsByCheck` holds only that check's own entry, `{checkID: failing_units_by_check[checkID]}` from `drain.fixer-logs`. The flat `failing_units` list does not say which check its IDs belong to, so it is used only when the fixer names exactly one check, and otherwise ignored. `ScopePaths` is `observed_reads_by_check[checkID]` when recorded, else the check's `effective_reads` in `check-watermarks.json`, else its declared `reads`, else the fixer item's `allowed_paths`.
     - **Disabled tests contribute nothing.** Skip a selector that is active in the repository's disabled-test list ([`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) here). The gate does not run that test, so its open repair item does not make the trunk red.
   - **What supplies IDs today (`91e3bf343668`).** The selector path is the one that works now. The two `drain.fixer-logs` writes in `trunk.go` record only `fixer_item`, `red_sha` and `check_logs`, and `DecodeHeavyVerdictWithClassifier` in [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go) does not fill `FailingUnits`. The other fields above are read when a runner supplies them, and their absence means fail-fast without priority units. `TG-B7` does not add a producer for them.
   - **Relation to declared adapters.** The checks here are opaque `command` declarations, so the Go adapter names the check IDs it serves. When a check moves to the `adapter` declaration in [Test runner adapters](./test-runner-adapters.md), its adapter emits the IDs under that check's key, and the routing rules here do not change.
   - **Forbidden sources:** Never derive ordinary-candidate hints from candidate-only failure logs (such as a prior failed candidate `go-affected` log or candidate refusal events). Never apply trunk `main` red watermarks or fixers to fork deliveries (`refs/heads/patch/<fork>`, where `isForkDelivery == true`).
2. **Per-check fixer supersession rule (matching [`trunk.go`](../../tools/tillr-drain/drain/trunk.go)):**
   - Given an open `fixer-main-*` item's `red_sha` (from its latest `drain.fixer-logs` `red_sha`, falling back to `TrunkFixerSHA(itemID)`), evaluate supersession **per affected check** `chk`:
     - **Global green pointer:** if global `refs/tillr/green` (`greenSHA`) is non-empty and covers `red_sha` (`greenSHA == red_sha` or `red_sha` is an ancestor of `greenSHA` on trunk, matching `fixerSupersededByGreenCommit` plus exact-commit parity), every check on the fixer is superseded and the fixer is excluded.
     - **Per-check watermark:** otherwise, `check-watermarks.json` supersedes affected check `chk` **if and only if** `wm.Checks[chk]` exists for that **exact affected check `chk`**, has `status == "green"`, has non-empty `green_commit`, AND `green_commit` covers `red_sha` (`green_commit == red_sha` or `red_sha` is an ancestor of `green_commit` on trunk, matching `fixerSupersededByWatermarks`).
     - **What never supersedes `chk`:** a green watermark belonging to any different check `Y != chk`; a **historical** green watermark on `chk` whose `green_commit` is strictly older than (does not cover) `red_sha`; a watermark whose `status != "green"`; a missing entry for `chk` in `check-watermarks.json`; or an unresolvable `red_sha` / failed ancestry lookup.
     - On a multi-check fixer, drop only the superseded checks and keep the non-superseded ones; exclude the whole fixer only when every affected check on it is superseded.
3. **Overlap matching, recipient eligibility, and per-check priority-unit isolation (no hardcoded check IDs; no cross-check unit leakage):**
   - Every recipient check ID must exist in active `checkDecls` (`settings.ReadChecksDir`). For each `RedTrunkHintSource` `S`:
     - **Narrow `ScopePaths`** (non-empty and not containing `"."`): compute `intersectingPaths` via `heavy.ScopesOverlap(changedPaths, S.ScopePaths)`. When `len(intersectingPaths) > 0`:
       - if `S.SourceCheckID` names an active declaration in `checkDecls`, add it to `CheckHints`; and
       - for every active declaration `C` in `checkDecls` with `C.Scope == "change"` and `C.Tier == "heavy"` whose declared `reads` overlap at least one path in `intersectingPaths` (`heavy.ScopesOverlap(intersectingPaths, C.Reads)`), add `C.ID` to `CheckHints`. In this repository, [`go-affected.json`](../../tools/gate/checks/go-affected.json) (`scope: "change"`, `tier: "heavy"`) matches automatically without hardcoding `"go-affected"` in `tillr-drain` or `tillr-gate` core; any consumer repository's change-scoped heavy test runner matches by the same declaration rule.
     - **Whole-tree `ScopePaths`** (empty or containing `"."`): per [`OQ-TG1`](#OQ-TG1), when `len(changedPaths) > 0`, if `S.SourceCheckID` names an active declaration in `checkDecls`, add it to `CheckHints`. A whole-tree source **never** attaches `scope: "change", tier: "heavy"` checks (a producer must emit narrow `observed_reads` path prefixes to reach change-scoped runners; core never maps opaque unit IDs to paths).
     - **Fallback when an overlapping source yields zero eligible check IDs:** if an overlapping watermark or fixer selector matches neither an active `SourceCheckID` in `checkDecls` nor any overlapping active `scope: "change", tier: "heavy"` check, drop that source cleanly (it adds no entry to `CheckHints`).
   - **Overlap grants fail-fast; only a keyed entry grants units.** Every recipient `id` added above gets `FailFast = true`. Its `PriorityUnits` are the trimmed, deduplicated, sorted union of `S.PriorityUnitsByCheck[id]` over the sources that matched `id`, and nothing else. When no matching source has an entry for `id`, the list is empty and `id` runs with fail-fast in its normal order. A keyed entry never makes a check a recipient by itself: an entry for a check that is undeclared or was not matched is dropped.
   - **Non-empty recipient invariant:** `Active` is `true` **if and only if** `len(CheckHints) > 0`. Whenever `len(CheckHints) == 0` (including when overlapping fixer selectors yielded no eligible active check ID or when `checkDecls` could not be loaded), `startOrAttachDetachedGate` **must not** export any hint environment variable and must strip all four variables in `gateHintEnv`.
4. **Environment delivery in `startOrAttachDetachedGate` and `checkEnvWithStripped`:**
   - Extend `gateHintEnv` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) to all four variables: `TILLR_GATE_FAIL_FAST`, `TILLR_GATE_PRIORITY_UNITS`, `TILLR_GATE_HINT_CHECKS`, and `TILLR_GATE_PRIORITY_UNITS_BY_CHECK`. Strip `gateHintEnv` unconditionally in `startOrAttachDetachedGate`, `programWithEnv`, and `checkProcessEnv`.
   - When `Active == true` (`len(CheckHints) > 0`), `startOrAttachDetachedGate`:
     - exports `TILLR_GATE_FAIL_FAST=1` and `TILLR_GATE_HINT_CHECKS=<comma-separated sorted recipient IDs>`;
     - for each recipient `id` with `len(CheckHints[id].PriorityUnits) > 0`, writes an isolated JSON array atomically to `<run-scratch-or-gate-dir>/candidate-priority-units-<sanitized-id>.json` (absolute path) and records `byCheck[id] = absPath`;
     - when `len(byCheck) > 0`, writes `<run-scratch-or-gate-dir>/candidate-priority-units-by-check.json` atomically and exports `TILLR_GATE_PRIORITY_UNITS_BY_CHECK=<abs-path>` (never exporting a shared `TILLR_GATE_PRIORITY_UNITS` across recipients).
   - In `checkEnvWithStripped` ([`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)):
     - Always strip `TILLR_GATE_HINT_CHECKS` and `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` from every child check process.
     - **When `TILLR_GATE_HINT_CHECKS` is unset** (`!present` via `os.LookupEnv`): preserve existing [`D-TG6`](#D-TG6) pass-through behavior unchanged - forward `TILLR_GATE_FAIL_FAST` and `TILLR_GATE_PRIORITY_UNITS` to every `PlanCheck` (100% backward-compatible with fixer Phase 1 and direct `tillr-gate shards` callers).
     - **When `TILLR_GATE_HINT_CHECKS` is set but parses to zero non-empty IDs** (`present && len(parsedIDs) == 0`): fail closed - strip `TILLR_GATE_FAIL_FAST` and `TILLR_GATE_PRIORITY_UNITS` from every `PlanCheck` so a malformed empty filter can never broadcast hints to all checks.
     - **When `TILLR_GATE_HINT_CHECKS` is set with one or more non-empty IDs** (`present && len(parsedIDs) > 0`):
       - for non-matching `PlanCheck.CheckID`: strip `TILLR_GATE_FAIL_FAST` and `TILLR_GATE_PRIORITY_UNITS`;
       - for matching `PlanCheck.CheckID`: forward `TILLR_GATE_FAIL_FAST`; if `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` is set, look up `map[check.CheckID]` and set child `TILLR_GATE_PRIORITY_UNITS=<mapped-abs-path>` (or strip `TILLR_GATE_PRIORITY_UNITS` if `check.CheckID` has no map entry or if the map file is unreadable/malformed); if `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` is unset, strip `TILLR_GATE_PRIORITY_UNITS`, because a shared file does not say which check its IDs belong to.
5. **Degenerate inputs, failure paths, concurrency, and one-writer rules:**
   - **Empty diff, green trunk, non-overlapping red checks, fork delivery, or zero eligible recipient check IDs:** `Active == false`; strip all four hint variables and run the full ordinary candidate gate.
   - **Recipient check with empty `PriorityUnits`** (including a recipient matched only by path overlap, with no entry from any adapter): omit `id` from `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` (so `checkEnvWithStripped` forwards `TILLR_GATE_FAIL_FAST=1` without `TILLR_GATE_PRIORITY_UNITS` to `id`, while other recipients with units still receive their own isolated unit files).
   - **Unreadable hint sources or write errors:** missing/corrupt `check-watermarks.json` or unreadable store degrades cleanly by skipping that unreadable source; unreadable `checkDecls` degrades cleanly to `Active == false` (strip all four vars); a failed atomic write of a per-check unit file or routing map omits that entry / omits `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` (still never leaking another check's units). An optional efficiency hint must never fail, refuse, or stall an ordinary candidate gate.
   - **A hinted failure is not inherited (designer's decision, 2026-12-25).** A failed gate can still land as `pass-inherited`: for example, when `tryPreGateFlakeQuarantine` quarantines the failing test, or when the routed trunk fixer has already finished. After fail-fast, the cancelled units have no result, so inheriting that verdict would land untested code. When a check that received hints has failed, the verdict is therefore not rewritten to `pass-inherited`. The candidate is gated once more on the same base and head without hints, and only that full result may be inherited. A failure confined to checks that received no hints is inherited as before.
   - **Trunk repair work gets no hints.** Trunk fixers (whose Phase 1 has its own hints), `heavy-repair` items, reverts, disable items, and items marked as trunk repairs may land over an unrelated red check, so their ordinary gate runs in full.
   - **One writer and restart re-attach:** each candidate run is the sole writer of its own `<run-scratch-or-gate-dir>/candidate-priority-units-*.json` files (written atomically before spawning `--tillr-gate-supervisor`, absolute paths); `check-watermarks.json` and the store are read-only, adding zero cross-lane lock contention. Re-attaching to an already-running or pre-done detached gate supervisor preserves its immutable `detachedGateSpec.Env` without rewriting any priority-units file.
6. **What done looks like:**
   - A candidate gate on a green trunk, non-overlapping red trunk, fork delivery, after a candidate-only prior failure, or when an overlapping fixer selector yields zero eligible active check IDs launches with none of `TILLR_GATE_FAIL_FAST`, `TILLR_GATE_PRIORITY_UNITS`, `TILLR_GATE_HINT_CHECKS`, or `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` in `detachedGateSpec.Env`.
   - A historical green watermark on check `X` older than a fixer's `red_sha`, or a green watermark on an unrelated check `Y`, does not suppress that fixer's hint source; a green watermark on affected check `X` covering `red_sha` (or global `refs/tillr/green` covering `red_sha`) suppresses `X` cleanly.
   - When multiple checks match (for example `go-affected` and a tree-scoped red check, or two disjoint change-scoped heavy checks), `detachedGateSpec.Env` carries a non-empty `TILLR_GATE_HINT_CHECKS` plus `TILLR_GATE_PRIORITY_UNITS_BY_CHECK`, and `checkEnvWithStripped` delivers each recipient strictly its own `TILLR_GATE_PRIORITY_UNITS` file while stripping `TILLR_GATE_HINT_CHECKS` and `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` from every child, failing closed on an explicitly empty `TILLR_GATE_HINT_CHECKS`, and leaving unset-filter fixer/`tillr-gate shards` callers unchanged.
   - **Two overlapping recipients with different ID formats.** One red source has narrow `ScopePaths` and `PriorityUnitsByCheck = {"suite-a": ["pkg/x:TestBroken"], "suite-b": ["tests/x.py::test_broken"]}`. The declarations are the source check `suite-a` and three change-scoped heavy checks, `suite-b`, `suite-c` and `suite-d`; the candidate's changed paths overlap the source's `ScopePaths` and the `reads` of every check except `suite-d`. The plan gives `suite-a` and `suite-b` only their own IDs, gives `suite-c` fail-fast with an empty unit list, and omits `suite-d`. In the environments `checkEnvWithStripped` builds, `suite-a` and `suite-b` name different unit files, `suite-c` has `TILLR_GATE_FAIL_FAST=1` and no `TILLR_GATE_PRIORITY_UNITS`, and `suite-d` has neither.
   - **The same case through the Go adapter.** The directory-form selector `go-test:tools/tillr:./internal/cli:TestBroken` yields `internal/cli:TestBroken` for `go-test-tillr` and `tools/tillr/internal/cli:TestBroken` for `go-affected`; an import-path selector yields `<import-path>:TestBroken` for both. Each runner is fed its own entry and schedules the named test first: `goaffected.RunSelectedTests` (with a matching `SelectedPackage.DirRel`) cancels unstarted ordinary invocations when it fails, and the `shards` runner places it in shard 0.
   - An open fixer whose only red selectors are in the disabled-test list produces no hints.
   - A candidate whose hinted check failed is gated again without hints before that failure can become `pass-inherited`, and trunk repair work launches with none of the four variables.

---

### 4.4 Re-prove affected red aggregate checks on a new trunk tip (`D-TG9`)

A red receipt with unresolved aggregate checks can otherwise block its own recovery: a fix pushed directly to `main` has no drain-landed fixer proof. The owner confirmed on 2026-12-27 that a direct commit and a drain-landed commit are treated the same when either changes what a red check reads (`TILLR-554`).

- If cadence returns `red-checks-unproved` and the trunk tip descends from but differs from the red receipt's tip, compare the changed paths with each unresolved check's `effective_reads`. Fall back to its declared `reads`, then to the whole tree (`.`). A carried red check keeps its original judged commit as the comparison base. Named Go test selectors keep their existing reconciliation path.
- Pass only the affected unresolved aggregate check IDs to `HeavyRunner`, pinned to that exact tip. Do not rerun already-green checks, run checks whose inputs did not change, or use the clock to retry an unchanged red tip. The runner claims each `(tip_sha, red_check_id)` under the proof lock before invoking the check. The claim survives cancellation and restart; a stall does not earn a second attempt.
- Record passing checks as green in the per-check watermarks. Keep any unproved red checks in the receipt without treating them as new verdicts. When all unresolved checks pass or have covering green evidence, publish a green receipt and advance `refs/tillr/green` through the existing required-watermark floor ([`D-TG7`](#D-TG7)). An already-green check whose own inputs changed still holds that floor back; the targeted proof does not supply missing evidence for it.
- When `startHeavy` suppresses a proof, log the reason once per tip. For `red-checks-unproved`, include the unresolved check IDs. This changes proof scheduling, not candidate dispatch or landing policy.

## 5. Clean graduation path and global green summary (`D-TG7`)

By the designer's decision (`D-TG7`, which the owner may overturn), `refs/tillr/green` is retained as a **derived global summary** for human visibility while per-check watermarks drive scheduling, `red_cap`, and targeted repair:

1. **How global `refs/tillr/green` is derived:** After each update to `check-watermarks.json`, compute the newest trunk commit `G` such that every active required heavy check has `green_commit` equal to `G` or a descendant of `G` (equivalently, the oldest `green_commit` along `main`'s first-parent history across all active required heavy checks). When `G` is a strict descendant of the current `refs/tillr/green`, `HeavyRunner` advances `refs/tillr/green` to `G` and writes `green.json`.
   - **Degenerate case:** If any active required check has `green_commit == ""` (never proved green yet), `refs/tillr/green` does not advance.
2. **Per-check consumers replace global binary checks:**
   - **Brief `ScopedUnprovedBaseNotice` / `UnprovedBaseNotice` ([`internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go), forwarded via `scopedUnprovedBaseNotice` in [`stager_bridge.go`](../../tools/tillr-drain/drain/stager_bridge.go)):** Reads `check-watermarks.json` against the item's predicted scope (`fencePaths` / `stager.FencePaths`). If every check overlapping the item's predicted scope is `"green"` at `base_sha`, omit the unproved-base warning - even when an unrelated check is red. If an overlapping check is `"red"` or `"unknown"`, name that specific check and its active fixer.
   - **Observatory and CLI (`tools/tillr-view`):** Keep the global green summary line (`refs/tillr/green`) at the top for quick human orientation, and add a per-check watermark table showing each check's `status`, `green_commit`, `landings_since`, `red_since_at`, `effective_reads` count, and active `fixer_item`.
   - **Watch rules ([`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml)):** Emit per-check lag details alongside global lag so an alert names the lagging check rather than implying the whole repository is unproved. By the designer's decision (which the owner may overturn), `tools/tillr/watch/` adds a read-only `check_watermarks:<ref>` projection (mirroring `green_proof:<ref>` in [`git.go`](../../tools/tillr/watch/git.go) without importing `tools/tillr-drain`) that reads `<git-common-dir>/tillr-gate/check-watermarks.json` (returning empty when absent and `unreadableProjection` on corrupt JSON), computes each check's `red_minutes` and scope-overlapping `overlapping_landings` against `<ref>` (filtered to store `landings` rows via `store.Reader.Query` when a tillr store is open, with zero language-specific parsers; `overlappingCommits` in [`check_watermarks.go`](../../tools/tillr/watch/check_watermarks.go) calls `pathsOverlap(paths, reads, whole)`, which counts changed commits for empty or `"."` `effective_reads`, while the shipped `trunk-check-red-cap-advisory` rule in [`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) guards on `check.status == "red"` per [`OQ-TG1`](#OQ-TG1)), exposes `{{lagging_checks}}` to `lag_behind` rules, and supports projection-only `predicate_match` rules with `group_by = "check_id"` over `check.id`, `check.status`, `check.red_minutes`, `check.overlapping_landings`, and `check.fixer_item` (driving the per-check `trunk-check-red-cap-advisory` rule under [`OQ-TG4`](#OQ-TG4)).
3. **Preserving after-merge landing velocity ([Landing Principles §2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)):**
   - Ordinary candidates whose actual scope overlaps no red check still run their fast pre-merge gate once, then squash onto the moving trunk if the verdict and tree binding allow it. A full candidate re-gate runs every required pre-merge check without fail-fast hints; it is not the optional full after-merge audit. The audit is not a landing prerequisite.
   - Per-check watermark reads are local file reads outside `land.lock` (or a single atomic read inside `redcap.CheckScoped` when `red_cap.enabled == true`), adding negligible overhead and zero cross-lane lock contention at 10–20 lanes.
4. **Binary deployment (`D-GR5`):** Remains bound to global `refs/tillr/green` per [`OQ-TG3`](#OQ-TG3).

---

## 6. Open questions

None - all open questions are settled or withdrawn in the [Decision Ledger](#decision-ledger) below.

---

## 7. Follow-on build slices

Each slice is scoped to one testable unit of work with targeted tests in the same commit (and `just pack-sync` for any `tools/tillr*` change). Slices `TG-B1` through `TG-B7` are built (along with the `goaffected` opt-in consumer in `7bef43cd`); the completed `TG-B7` build is recorded in [`per-check-targeted-green-plan.md`](./per-check-targeted-green-plan.md):

1. **`TG-B1` (`tg1`, built in `875ca24d`, shared package moved to [`tools/tillr/heavy/`](../../tools/tillr/heavy/) in `e5e0bfec`) - Per-check watermark ledger (`D-TG1`, `D-TG2`):** Added `check-watermarks.json` schema, pure `AdvanceWatermark` / `ScopesOverlap` / carry-forward logic, migration from `refs/tillr/green` + `heavy-progress.json` + `heavy.json`, and single-writer updates in `HeavyRunner` on each check completion and fixer/revert proof.
2. **`TG-B2` (`tg2`, built in `45345b6b`) - Derived global green summary and per-check `ScopedUnprovedBaseNotice`/`UnprovedBaseNotice` / `tillr-view` (`D-TG7`, [`OQ-TG3`](#OQ-TG3)):** Derived `refs/tillr/green` from `check-watermarks.json`, scoped `ScopedUnprovedBaseNotice` and `UnprovedBaseNotice` (now in [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go), forwarded via `scopedUnprovedBaseNotice` in [`tools/tillr-drain/drain/stager_bridge.go`](../../tools/tillr-drain/drain/stager_bridge.go)) to predicted item scope, kept binary install on global `refs/tillr/green`, and added the per-check watermark table to `tools/tillr-view`.
3. **`TG-B3` (`tg3`, built in `fbdc5ed0`, shared package moved to [`tools/tillr/redcap/`](../../tools/tillr/redcap/) in `e5e0bfec`) - Scope-aware `red_cap` policy and `CheckScoped` (`D-TG3`, `D-TG4`, [`OQ-TG1`](#OQ-TG1), [`OQ-TG2`](#OQ-TG2)):** Parsed optional `red_cap` (`enabled: false` default) in [`tools/tillr/redcap/policy.go`](../../tools/tillr/redcap/policy.go), implemented 8-parameter `CheckScoped` and `CheckRepo` in [`tools/tillr/redcap/cap.go`](../../tools/tillr/redcap/cap.go) (retaining `redcap.Check` as a `(nil, nil)` compatibility stub) counting only scope-overlapping landings (treating whole-tree checks as overlapping all items only when `status == "red"`, never `"unknown"`, and holding landings only without pausing parallel worker dispatch), extended `redcap.Hold` with `OverlappingChecks`/`OverlappingPaths`/`FixerItems`, and wired per-check hold release in [`drain/red_cap.go`](../../tools/tillr-drain/drain/red_cap.go), [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go), and `tillr-view waiting`.
4. **`TG-B4` (`tg4`, built in `d461ef57`) - Targeted-first, fail-fast fixer verification (`D-TG5`):** Reordered trunk fixer candidate verification in [`drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) to run Phase 1 (targeted checks, sorted narrowest/recently-failed first, stopping on first `Fail` or `checkresult.Unknown` `error`/`stalled` while logging `dropped`/`absent` `checkresult.Unavailable` checks as omitted) before Phase 2 (ordinary pre-merge gate).
5. **`TG-B5` (`tg5`, built in `b82bb7d0`; `goaffected` consumer in `7bef43cd`) - Language-agnostic runner hint protocol (`D-TG6`) and runner opt-ins:** Exported `TILLR_GATE_FAIL_FAST=1` and `TILLR_GATE_PRIORITY_UNITS` from fixer check execution in `tillr-drain` / `tillr-gate`, and opted [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/) (`b82bb7d0`) and [`tools/tillr-gate/goaffected`](../../tools/tillr-gate/goaffected/) (`7bef43cd`) into priority unit scheduling and fail-fast cancellation.
6. **`TG-B6` (`tg6`, built in `efb023b0`) - Per-check watermark watch projection, lag visibility, and `red_cap` advisory (`D-TG7`, [`OQ-TG4`](#OQ-TG4)):** Added the `check_watermarks:<ref>` projection and `group_by = "check_id"` projection-only `predicate_match` support in `tools/tillr/watch/`, updated [`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) to include `{{lagging_checks}}` alongside global lag, and added the per-check `trunk-check-red-cap-advisory` rule firing when a check stays red past 30 minutes or 5 overlapping landings while keeping `red_cap` manual.
7. **`TG-B7` (built - [completed plan](./per-check-targeted-green-plan.md)) - Per-check priority-scoped fail-fast hints on ordinary candidate gates over a known-red trunk (`D-TG8`):** Implement core-agnostic `RedTrunkHintSource` (with `PriorityUnitsByCheck` keyed by consuming check) and pure `PlanOrdinaryCandidateGateHints`, add the Go adapter that turns proof selectors into per-check IDs outside core, skip disabled tests, implement exact per-check fixer supersession and non-empty recipient enforcement, wire `startOrAttachDetachedGate` and 4-variable `gateHintEnv` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) to strip and conditionally export `TILLR_GATE_FAIL_FAST=1`, `TILLR_GATE_HINT_CHECKS`, and isolated per-check `TILLR_GATE_PRIORITY_UNITS_BY_CHECK`, re-gate without hints before a hinted failure is inherited, wire `TILLR_GATE_HINT_CHECKS` + `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` resolution and child stripping in `checkEnvWithStripped` ([`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)) with pass-through when unset and fail-closed on empty, and add targeted drain/gate unit tests, including two overlapping recipients with different ID formats and recognition proofs against both `goaffected.RunSelectedTests` and the `shards` runner.

---

8. **`TG-B8` ([`D-TG9`](#D-TG9)) - Targeted red-check re-proof:** Re-prove only affected unresolved aggregate checks after an in-scope trunk change, including a direct push. Bound the attempts by tip and check, and log suppression once per tip.

## Decision Ledger

Owner rulings [`OQ-TG1`](#OQ-TG1) through [`OQ-TG4`](#OQ-TG4) are recorded below; [`OQ-TG5`](#OQ-TG5) was withdrawn under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and settled by [`D-TG8`](#D-TG8). All `D-TG*` rows below are **the designer's decisions, not owner rulings**, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-TG1"></a>[`OQ-TG1`](#OQ-TG1) | **Owner ruling (Option A).** Treat whole-tree checks as overlapping all items only when status is `red` (never when `unknown`), and rely on declared `reads` plus `observed_reads` hints to keep scopes narrow. | 2026-12-01, owner | [Section 3.2](#32-per-check-cap-evaluation-and-scope-matching-d-tg4), [Section 7](#7-follow-on-build-slices) | Yes (`fbdc5ed0`) |
| <a id="OQ-TG2"></a>[`OQ-TG2`](#OQ-TG2) | **Owner ruling (Option A).** Hold landings only and keep parallel worker execution running; revisit pre-dispatch pausing only if token waste on long-held overlapping lanes is measured. | 2026-12-01, owner | [Section 3.2](#32-per-check-cap-evaluation-and-scope-matching-d-tg4), [Section 7](#7-follow-on-build-slices) | Yes (`fbdc5ed0`) |
| <a id="OQ-TG3"></a>[`OQ-TG3`](#OQ-TG3) | **Owner ruling (Option A).** Keep requiring the whole repository (`refs/tillr/green`) to be green for tool binary installs and loop auto-restarts; add per-binary check lists later only if documentation failures frequently block drain fixes. | 2026-12-01, owner | [Section 5](#5-clean-graduation-path-and-global-green-summary-d-tg7), [Section 7](#7-follow-on-build-slices) | Yes (`45345b6b`) |
| <a id="OQ-TG4"></a>[`OQ-TG4`](#OQ-TG4) | **Owner ruling (Option A).** Keep `red_cap` manual (disabled by default) and add a per-check watcher alert when one check stays red for more than 30 minutes or 5 overlapping landings. | 2026-12-01, owner | [Section 7](#7-follow-on-build-slices) | Yes (`efb023b0`) |
| <a id="OQ-TG5"></a>[`OQ-TG5`](#OQ-TG5) | **Closed without owner ruling (withdrawn under [Section 2.2a of the operating rulings](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)).** Extending designer decision [`D-TG6`](#D-TG6) to ordinary candidate gates on a known-red trunk is a pure efficiency optimization with zero correctness or landing-policy change, decided by standing rulings ([Section 0.1](../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing), [Section 0.2](../reference/operating-rulings.md#02-speed-and-ceremony-parity-with-isolated-subagents), [Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency), [Section 1.6](../reference/operating-rulings.md#16-kill-obsolete-red-heavy-proofs-immediately), [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)). Settled as designer decision [`D-TG8`](#D-TG8) (which the owner may overturn). | 2026-12-20, designer | [Section 4.3](#43-ordinary-candidate-gates-on-a-known-red-trunk-d-tg8), [Section 7](#7-follow-on-build-slices) | Yes (`TG-B7`) |
| <a id="D-TG1"></a>[`D-TG1`](#D-TG1) | `[designer]` Maintain an authoritative single-writer per-check watermark ledger (`<git-common-dir>/tillr-gate/check-watermarks.json`) updated by loop-lock-authorized `HeavyRunner` on each check completion, with carry-forward across disjoint landings and rewrite survival. | 2026-12-01 | [Section 2.1](#21-authoritative-per-check-watermark-ledger-d-tg1) | Yes (`875ca24d`) |
| <a id="D-TG2"></a>[`D-TG2`](#D-TG2) | `[designer]` Resolve check scopes strictly via language-agnostic declared `reads` and optional runner-emitted `observed_reads` path prefixes, with zero language-specific parsers in tillr core. | 2026-12-01 | [Section 2.2](#22-language-agnostic-file-scope-resolution-d-tg2) | Yes (`875ca24d`) |
| <a id="D-TG3"></a>[`D-TG3`](#D-TG3) | `[designer]` Add optional `red_cap` policy block to `config/tillr/gate-policy.json` defaulting to `enabled: false` and supporting only scope-aware per-check enforcement when enabled. | 2026-12-01 | [Section 3.1](#31-policy-configuration---disabled-by-default-d-tg3) | Yes (`fbdc5ed0`) |
| <a id="D-TG4"></a>[`D-TG4`](#D-TG4) | `[designer]` Evaluate `red_cap` per failing check by counting only scope-overlapping landings and elapsed red time, holding only candidates whose actual diff overlaps a red-capped check (exempting fixers/reverts/disables/patches) and lifting the hold as soon as overlapping checks turn green. | 2026-12-01 | [Section 3.2](#32-per-check-cap-evaluation-and-scope-matching-d-tg4) | Yes (`fbdc5ed0`) |
| <a id="D-TG5"></a>[`D-TG5`](#D-TG5) | `[designer]` Verify trunk fixers in two phases: Phase 1 runs targeted named checks (narrowest and recently-failed first) and stops immediately on the first `Fail` or `checkresult.Unknown` (`error`/`stalled`, recording `gateFault`, while `dropped`/`absent` map to `checkresult.Unavailable` and are logged as omitted); Phase 2 runs the ordinary pre-merge gate only after Phase 1 passes, never requiring the full heavy tree. | 2026-12-01 | [Section 4.1](#41-targeted-first-fail-fast-fixer-gate-order-d-tg5) | Yes (`d461ef57`) |
| <a id="D-TG6"></a>[`D-TG6`](#D-TG6) | `[designer]` Expose a language-agnostic runner hint protocol (`TILLR_GATE_FAIL_FAST=1` and `TILLR_GATE_PRIORITY_UNITS=<json-path>`) for check runners (opted into by `tools/tillr-gate/shards` and `tools/tillr-gate/goaffected`) to run previously failing units first and abort on first failure without language parsing in tillr core. Extended to ordinary candidate gates on a known-red trunk by [`D-TG8`](#D-TG8). | 2026-12-01 | [Section 4.2](#42-language-agnostic-fail-fast-runner-hint-protocol-d-tg6) | Yes (`b82bb7d0`, `7bef43cd`) |
| <a id="D-TG7"></a>[`D-TG7`](#D-TG7) | `[designer]` Keep `refs/tillr/green` as a derived global summary (oldest required check watermark) for human visibility while per-check watermarks drive `ScopedUnprovedBaseNotice`/`UnprovedBaseNotice`, `tillr-view`, `red_cap`, and targeted repair. | 2026-12-01 | [Section 5](#5-clean-graduation-path-and-global-green-summary-d-tg7) | Yes (`45345b6b`, `efb023b0`) |
| <a id="D-TG8"></a>[`D-TG8`](#D-TG8) | `[designer]` Extend [`D-TG6`](#D-TG6) to ordinary candidate gates (excluding fork deliveries) only when a non-empty set of verified active recipient checks matches overlapping red trunk sources from `check-watermarks.json` (`status == "red"`) or non-superseded active trunk-fixer records (superseded per affected check only by global `refs/tillr/green` covering `red_sha` or that exact check's `status == "green"` watermark covering `red_sha`; never from candidate-only logs). Keep core `PlanOrdinaryCandidateGateHints` strictly language-agnostic over `{SourceCheckID, ScopePaths, PriorityUnitsByCheck}`. Adapters emit unit IDs keyed by the check that consumes them, and a recipient selected by path overlap with no entry of its own gets fail-fast without priority units (selectors become runner IDs and plain `ScopePaths` in the test-runner adapter; tests in the disabled-test list contribute nothing; whole-tree red checks match only their own active `SourceCheckID` and never attach change-scoped heavy checks without narrow `observed_reads`). Drop overlapping sources yielding zero eligible active check IDs, require `len(CheckHints) > 0` before exporting any hint var, isolate per-check priority units via `TILLR_GATE_PRIORITY_UNITS_BY_CHECK`, and in `checkEnvWithStripped` pass through when `TILLR_GATE_HINT_CHECKS` is unset, fail closed when set-but-empty, resolve each matching `PlanCheck.CheckID` to its own `TILLR_GATE_PRIORITY_UNITS`, and always strip `TILLR_GATE_HINT_CHECKS` and `TILLR_GATE_PRIORITY_UNITS_BY_CHECK` from children. Give trunk repair work no hints, and re-gate a candidate in full before a hinted check's failure is inherited. **Rejected:** keeping hints fixer-only, exporting priority ordering without fail-fast, parsing Go selectors or guessing unit paths in core, forwarding a source check's IDs to every check with overlapping `reads` (overlap does not show that the recipient understands them), naming the ID format in a new check-declaration field (`checkdecl.Parse` refuses unknown fields, so an older installed gate would refuse the declarations), sharing one `TILLR_GATE_PRIORITY_UNITS` file across multiple checks, and hardcoding `go-affected` in core. | 2026-12-20 (refined 2026-12-25), designer (from an operator request) | [Section 4.3](#43-ordinary-candidate-gates-on-a-known-red-trunk-d-tg8), [Section 7](#7-follow-on-build-slices) | Yes (`goaffected` consumer in `7bef43cd`; drain/gate slice `TG-B7` built) |
| <a id="D-TG9"></a>[`D-TG9`](#D-TG9) | `[designer]` On an advanced trunk tip, re-prove only unresolved aggregate checks whose read scopes overlap the change. Claim each check once per tip, retain the required-watermark floor, and log proof suppression once per tip. Direct and drain-landed commits qualify equally (owner confirmation, 2026-12-27). | 2026-12-27 | [Section 4.4](#44-re-prove-affected-red-aggregate-checks-on-a-new-trunk-tip-d-tg9) | Yes (`TG-B8`) |
