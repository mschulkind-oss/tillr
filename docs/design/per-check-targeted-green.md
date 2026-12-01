---
title: "Per-check targeted green, scope-aware red_cap, and fail-fast targeted fixer re-proof"
status: in-review
stage: DESIGN
updated: 2026-12-01
tags:
  - tillr
  - drain
  - gate
  - heavy-proof
  - red-cap
  - fixer
  - design
summary: "Replaces global binary red/green trunk blocking with language-agnostic per-check green watermarks, scope-aware red_cap (disabled by default per owner direction), fail-fast targeted fixer verification, and a clean graduation path that preserves a global green summary without freezing unrelated work."
next: "Rule OQ-TG1, OQ-TG2, OQ-TG3, and OQ-TG4 before enabling scope-aware red_cap or changing D-GR5 binary install; slices TG-B1, TG-B2, TG-B4, and TG-B5 can proceed once placed on the roadmap."
depends-on:
  - ./landing-principles.md
  - ./trunk-repair-on-moving-trunk.md
  - ./trunk-repair-on-moving-trunk.md#OQ-TRM1
  - ./trunk-fixer-scoping-pre-dispatch-and-briefing.md
  - ./tillr-graph-is-the-path.md
  - ./tillr-graph-is-the-path.md#decision-ledger
  - ../reference/gate.md
  - ../reference/gate.md#D-GR2
  - ../reference/gate.md#D-GR5
  - ../reference/gate.md#D-GR6
related:
  - ./trunk-proof-per-test-flaky-judgment.md
  - ./trunk-proof-survives-restart.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof

**Status:** 2026-12-01. Nothing specified here is built at `adc2448a0ec7`. Decisions `D-TG1` through `D-TG7` in the [Decision Ledger](#decision-ledger) are **the designer's decisions (from a 2026-12-01 request), not owner rulings**, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)). Verbatim owner direction from the request is quoted directly below.

> **In short.** Treating trunk health as one global binary pointer (`refs/tillr/green`) forces one red check to taint every unrelated package, doc, and design, while trunk fixers pay for the ordinary gate and full heavy suites before proving the one check they repaired. Tracking green watermarks per check over language-agnostic file scopes, scoping `red_cap` to overlapping checks (disabled by default), and running targeted fixer verification first with fail-fast runner hints keeps unrelated work moving and cuts fixer iteration time without sacrificing after-merge landing velocity.

**Why it matters.** A single slow or flaky heavy check (for example `go-test-tillr-drain` or `tillr-docs`) holds `refs/tillr/green` behind `main` for hours, marking unrelated doc, design, and sibling-module lanes as unproved, tripping global lag alerts, and forcing trunk fixers through slow full-check re-proofs on every attempt.

**The shape.** Four coupled pieces across [`tools/tillr-drain`](../../tools/tillr-drain/), [`tools/tillr-gate`](../../tools/tillr-gate/), [`tools/tillr-land`](../../tools/tillr-land/), and [`tools/tillr-view`](../../tools/tillr-view/): an authoritative per-check watermark ledger (`check-watermarks.json`, [Section 2](#2-per-check-targeted-green-watermarks-d-tg1-d-tg2)), a scope-aware `red_cap` disabled by default ([Section 3](#3-scope-aware-red_cap-d-tg3-d-tg4)), fail-fast targeted fixer verification with a language-agnostic runner hint protocol ([Section 4](#4-fail-fast-targeted-fixer-re-proof-d-tg5-d-tg6)), and a derived global green summary ([Section 5](#5-clean-graduation-path-and-global-green-summary-d-tg7)).

**Cost.** One atomic JSON watermark file beside `heavy-progress.json`, two optional environment variables in `tillr-gate`, and reordering `settleFixerGate` to verify targeted checks before the ordinary gate. Adds zero language-specific parsers to tillr core and zero extra serialization to ordinary landings.

**Start at** [Section 2](#2-per-check-targeted-green-watermarks-d-tg1-d-tg2) for per-check watermarks, [Section 3](#3-scope-aware-red_cap-d-tg3-d-tg4) for scope-aware `red_cap`, and [Section 4](#4-fail-fast-targeted-fixer-re-proof-d-tg5-d-tg6) for fail-fast fixer verification.

**Needs your ruling:** [OQ-TG1](#OQ-TG1), [OQ-TG2](#OQ-TG2), [OQ-TG3](#OQ-TG3), [OQ-TG4](#OQ-TG4).

**Reads with:** [`landing-principles.md`](./landing-principles.md) (the standing rulings every mechanism must satisfy), [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md) (`D-TRM1`–`D-TRM4` and owner ruling [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B), [`trunk-fixer-scoping-pre-dispatch-and-briefing.md`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md) (single-cause fixer scoping, pre-dispatch tip checks, and cross-fixer briefing), and [`docs/reference/gate.md`](../reference/gate.md) (`refs/tillr/green`, `D-GR2`, `D-GR5`, and the trunk fixer's gate).

**Terms.** **Check watermark** *(coined here)*: the newest trunk commit SHA at which one named check is proved green (directly executed or carried forward across disjoint landings). **Effective scope** *(coined here)*: the set of repository path prefixes covering a check — its declared `reads` from the check's JSON file, narrowed by any observed affected-path mapping emitted by the gate or check runner, without language-specific parsing in tillr core. **Predicted scope** *(coined here)*: an item's declared `allowed_paths` plus derived companions (`fencePaths` in [`stage.go`](../../tools/tillr-drain/drain/stage.go)), known before execution. **Actual scope** *(coined here)*: the exact changed file paths in `base..head`, known once a candidate commits.

---

## 1. Owner direction and current state in the tree

### 1.1 Owner direction (2026-12-01, verbatim)

This design answers two verbatim statements from the owner on 2026-12-01:

> *"can we have a happy medium somehow? can we get a 'targetted green' or something? anything where the whole gate has to run with no work going on just seems entirely wasteful"*

> *"yes, I like this idea. scope red/green to our predicted or actual file scope. disable red_cap for now and let's see what happens and how quickly we can heal ourselves."*

### 1.2 What exists in the tree today (`adc2448a0ec7`)

Verified against the tree at `adc2448a0ec7`:

1. **One global binary green pointer.** `heavy.GreenRef` (`refs/tillr/green`) in [`tools/tillr-drain/heavy/status.go`](../../tools/tillr-drain/heavy/status.go) advances only when an entire heavy proof finishes green (`HeavyRunner` in [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go), authorized by the loop lock in [`heavy_authority.go`](../../tools/tillr-drain/heavyrun/heavy_authority.go)). Every downstream consumer — `unprovedBaseNotice` in [`stage.go`](../../tools/tillr-drain/drain/stage.go), `lane_base.go` in [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go), `tools/tillr-view`, binary builds under [`D-GR5`](../reference/gate.md#D-GR5), and [`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) — reads that one global pointer.
2. **An existing per-check persistence primitive that is only restart state.** `HeavyProgress` in [`tools/tillr-drain/heavyrun/heavy_progress.go`](../../tools/tillr-drain/heavyrun/heavy_progress.go) (`<git-common-dir>/tillr-gate/heavy-progress.json`) already persists per-check passes (`Checks`, `PassedAt`) and carries a check's pass forward across unrelated landings whenever `len(check.Reads) > 0 && !HeavyReadsChanged(check.Reads, changed)`. It is not yet an authoritative per-check watermark surface.
3. **Broad declared `reads` on heavy checks.** Check declarations under `tools/gate/checks/*.json` (loaded by [`checkfiles.go`](../../tools/tillr-gate/checkfiles.go)) declare `reads` prefixes (empty defaults to `"."`, whole tree). In this repository, [`go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) declares `26` `reads` entries and [`tillr-docs.json`](../../tools/gate/checks/tillr-docs.json) declares `23` `reads` entries spanning most `tools/tillr*` modules.
4. **Global `red_cap` is currently a no-op stub.** Owner ruling [`OQ-GP7`](./tillr-graph-is-the-path.md#decision-ledger) (2026-11-18) removed the global landing-count/time `red_cap` ([`OQ-GR1`](../reference/gate.md#OQ-GR1)). `redcap.Check` in [`tools/tillr-drain/redcap/cap.go`](../../tools/tillr-drain/redcap/cap.go) returns `(nil, nil)`, `ReadGatePolicy` in [`tools/tillr-drain/redcap/policy.go`](../../tools/tillr-drain/redcap/policy.go) parses no `red_cap` key, and [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) contains no `red_cap` block. The hold/exemption plumbing (`redcap.Hold`, `redcap.Exempt`, `drain.red-cap` in [`tools/tillr-drain/drain/red_cap.go`](../../tools/tillr-drain/drain/red_cap.go), and `RedCap *redcap.Hold` in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go)) remains wired and tested.
5. **Fixer verification runs the ordinary gate first and never fails fast.** In [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) and [`tools/tillr-drain/fixer/fixer_gate.go`](../../tools/tillr-drain/fixer/fixer_gate.go), a trunk fixer runs the ordinary pre-merge gate before `settleFixerGate` runs its named checks; `settleFixerGate` iterates every check in `ids` before returning `RefusalGate`; and when a named check is a heavy declaration (such as `go-test-tillr-drain`), `ProcessSteps.fixerCheck` runs the full sharded check via `JudgeRequired` instead of running previously failing shards/units first and stopping on the first failure.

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
3. **On fixer/revert landing that proves check `X`:** When a candidate or automatic revert lands with a `gate.verdict` proving check `X` passed on the landed tree (or `D-TFS3` pre-dispatch tip check proves `X` passed on `checked_tip`), `HeavyRunner` advances `X`'s watermark to that proved commit immediately without waiting for an unrelated check `Y` in the heavy tier.

**Degenerate inputs and existing state migration:**
- **Absent `check-watermarks.json` on upgrade:** On first read, initialize each active heavy declaration from existing `refs/tillr/green` (`green.json`), `heavy-progress.json`, and `heavy.json`. Any check with no prior record starts as `status: "unknown"`, `green_commit: ""`.
- **Deleted or renamed check declaration:** A check ID no longer present in `tools/gate/checks/` is pruned from `check-watermarks.json` on the next proof cycle and never holds a landing.
- **Trunk history rewrite (`trunk_rewrites`):** `green_commit`, `last_judged_commit`, and `red_since_commit` translate through `RewriteResolve` / `green_tree_sha`, matching `heavy.GreenProof`.
- **Corrupt or unreadable file:** Never silently treat all checks as green; report a read fault and fall back to `status: "unknown"` until the next `HeavyRunner` write repairs the file.

### 2.2 Language-agnostic file scope resolution (`D-TG2`)

By the designer's decision (`D-TG2`, which the owner may overturn), tillr core (`tillr-drain`, `tillr-land`, `tillr-gate` core) contains **zero language-specific parsers**. Every check's `effective_reads` comes strictly from two language-agnostic inputs:

1. **Declared `reads` in the check's JSON file** (`tools/gate/checks/<id>.json`, loaded by [`checkfiles.go`](../../tools/tillr-gate/checkfiles.go)): static repository-relative file or directory prefixes (e.g., `docs/`, `tools/tillr-view/`).
2. **Observed affected-path scope emitted by the repository's gate or check runner:** A check command (or a repo-configured affected-check mapper) may optionally write a structured JSON list of repository-relative path prefixes (`observed_reads`) alongside its verdict or failure record — for example, narrowing a red `go-test-tillr-drain` failure to the specific package directory (`tools/tillr-drain/drain/`) rather than all `26` `reads` entries. When `observed_reads` is present and non-empty on a red check, scope overlap checks use `observed_reads`; when absent or empty, tillr falls back to the check's declared `reads` (and whole-tree `"."` when declared `reads` is empty).

**Scope overlap predicate (pure function):** `ScopesOverlap(candidatePaths, checkReads) -> (bool, []string)` reuses `fixer.ReadsCoverPath` prefix semantics:
- If `candidatePaths` is empty, return `(false, nil)`.
- If `checkReads` is empty or contains `"."`, behavior follows [OQ-TG1](#OQ-TG1) (defaulting to whole-tree overlap when `status == "red"`).
- Otherwise, return `true` and the sorted intersecting paths whenever any path in `candidatePaths` matches any prefix in `checkReads`.

**Forbidden behavior:** Tillr core must never parse `.go` imports, `Cargo.toml`, `pyproject.toml`, or `package.json` to infer check scope. Language-specific dependency graphs belong strictly inside repo-configured check commands or external gate plugins that emit plain path prefixes.

---

## 3. Scope-aware `red_cap` (`D-TG3`, `D-TG4`)

### 3.1 Policy configuration — disabled by default (`D-TG3`)

Honoring the owner's 2026-12-01 direction (*"disable red_cap for now and let's see what happens and how quickly we can heal ourselves"*) and reconciling [`OQ-GP7`](./tillr-graph-is-the-path.md#decision-ledger) with [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B, by the designer's decision (`D-TG3`, which the owner may overturn):

1. **Optional `red_cap` block in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json):**
   ```json
   {
     "landing_strategy": "after-merge",
     "auto_revert": true,
     "budget_ms": 10000,
     "lane_base": "tip",
     "red_cap": {
       "enabled": false,
       "landings": 5,
       "minutes": 30
     }
   }
   ```
2. **Defaults with units:** When `red_cap` is omitted from `gate-policy.json`, `enabled` defaults to **`false`**, `landings` defaults to **`0` landings** (disabled), and `minutes` defaults to **`0` minutes** (disabled). When `enabled: true`, at least one of `landings > 0` or `minutes > 0` must be set (explicit `null` or negative values are refused by `ReadGatePolicy`, matching [`policy.go`](../../tools/tillr-drain/redcap/policy.go)).
3. **No global binary `red_cap` mode:** Even when `enabled: true`, `red_cap` is always evaluated per failing check against candidate file scope — never as a global freeze on unrelated work.

### 3.2 Per-check cap evaluation and scope matching (`D-TG4`)

By the designer's decision (`D-TG4`, which the owner may overturn), `redcap.Check` in [`tools/tillr-drain/redcap/cap.go`](../../tools/tillr-drain/redcap/cap.go) is replaced by a pure scope-aware evaluator `CheckScoped(policy, watermarks, candidateScope, passedOnCandidate, itemID, ref, now)`:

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
   - **At dispatch / planning time:** uses the item's **predicted scope** (`fencePaths(item.AllowedPaths)`). By default, parallel worker execution is **never** halted by `red_cap` — workers continue building unrelated items and overlapping items in parallel (whether to pause overlapping dispatch when `red_cap.enabled == true` is left to [OQ-TG2](#OQ-TG2)).
4. **Composition with [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B:**
   - When `red_cap.enabled == false` (default): [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B governs overlapping candidates (run the red check before landing; land as the fix on pass; hold behind `fixer-main-<sha>` on fail). Unrelated candidates land immediately with `pass-inherited`.
   - When `red_cap.enabled == true`: a candidate overlapping a red check `X` that is **past cap** is held immediately with `ReasonRedCap` (retaining its already-gated commit without burning another pre-merge heavy run of `X`). A candidate overlapping a red check `X` that is **below cap** still follows [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) Option B.
5. **Release and visibility ([Landing Principle §7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report)):**
   - `redcap.Hold` adds `OverlappingChecks []string`, `OverlappingPaths []string`, and `FixerItems []string` so `tillr-view waiting` and `tillr drain why` state the exact failing check(s), intersecting paths, and active fixer(s).
   - A `redCapHold` lifts automatically as soon as every check in `OverlappingChecks` reaches `status == "green"` in `check-watermarks.json` (even if an unrelated check `Y` remains red), or when `red_cap.enabled` is turned off, or when `ObservedTrunk` advances and supersession settles the candidate.
   - **Failure path:** If `check-watermarks.json` cannot be read at landing time, do not silently fabricate a hold or silently bypass an active policy error — record a `verdict-error` / store-read fault without consuming the candidate's standing ([Landing Principle §1](./landing-principles.md#1-a-refusal-must-be-a-verdict)).

---

## 4. Fail-fast targeted fixer re-proof (`D-TG5`, `D-TG6`)

### 4.1 Targeted-first, fail-fast fixer gate order (`D-TG5`)

By the designer's decision (`D-TG5`, which the owner may overturn), trunk fixer verification in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) is reordered into two sequential phases so a fixer repairing check `X` pays only for `X` (and its failing units first) before paying for anything else:

1. **Phase 1 — Targeted failing checks first, fail-fast:**
   - **Check ordering (pure function):** Sort the fixer's named checks `ids` from most specific to broadest: leaf failing unit selectors (e.g., `go-test:<module>:<pkg>:<TestName>` or runner-emitted unit selectors) first, then narrow named checks, then broader declaration checks; ties break toward the check that failed on the fixer's immediately preceding attempt.
   - **Stop on first failure or error:** Run each check in order. On the **first** `Fail` outcome, stop immediately, skip all remaining checks in `ids` and skip Phase 2, write the failing `gate.verdict` with the failing check's log reference, and return `RefusalGate` to the fixer worker. On the **first** `Unavailable` (`error`/`stalled`) outcome, stop immediately and record `gateFault` ([Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)).
   - **No full heavy tree:** A fixer repairing check `X` never runs unrelated heavy checks `Y, Z` during candidate verification.
2. **Phase 2 — Ordinary pre-merge gate only after Phase 1 passes:**
   - Once every named check in `ids` answers `Pass`, run the ordinary pre-merge gate (`tier: "fast"`, scoped to the fixer's changed paths) to catch fast-check regressions and emit the final `gate.verdict` binding `(base_sha, head_sha^{tree})` for `tillr-land`.
   - **Degenerate case (`len(ids) == 0`):** Skip Phase 1 and run the ordinary pre-merge gate directly (preserving existing behavior).
   - **Failure path in Phase 2:** If Phase 1 passes and Phase 2 fails, return `RefusalGate` naming the Phase 2 regression while noting in the verdict that Phase 1 passed.

### 4.2 Language-agnostic fail-fast runner hint protocol (`D-TG6`)

By the designer's decision (`D-TG6`, which the owner may overturn), `tillr-gate` and `ProcessSteps.fixerCheck` pass two optional, language-agnostic environment variables to any check command invoked during fixer verification:

| Variable | Value | Contract |
| :--- | :--- | :--- |
| `TILLR_GATE_FAIL_FAST` | `"1"` (unset outside fixer verification) | Tells a check runner that supports early exit to stop remaining shards/units as soon as any unit fails and return its normal failing exit code. |
| `TILLR_GATE_PRIORITY_UNITS` | Absolute path to a JSON file containing `["<opaque-unit-id>", ...]` (written in the run's scratch dir; unset when empty) | Passes the opaque unit/shard IDs recorded in `check-watermarks.json`'s `failing_units` (or `drain.fixer-logs`) so a runner can execute previously failing units/shards **first**. |

- **Zero language-specific parsing in tillr core:** Tillr core treats every entry in `failing_units` as an opaque UTF-8 string produced by the check runner and handed back verbatim via `TILLR_GATE_PRIORITY_UNITS`.
- **Opt-in by check runners:**
  - In this repository, [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/) (the Go sharded test runner invoked by `go-test-*.json`) opts in by reading `TILLR_GATE_PRIORITY_UNITS` to place previously failing packages/tests at the front of shard 0 and reading `TILLR_GATE_FAIL_FAST=1` to cancel sibling shards on the first failing shard.
  - Any non-Go repository adopting tillr (Python/pytest, Rust/cargo, JS/vitest, etc.) opts in by reading the same two environment variables inside its check wrapper script.
- **Graceful fallback:** A check command that does not read either variable runs normally and returns its usual exit code; Phase 1's cross-check fail-fast and targeted-first ordering still apply.
- **Integration with [`trunk-fixer-scoping-pre-dispatch-and-briefing.md`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md):** `D-TFS1`–`D-TFS4` scope each fixer to one failure cause, verify named failures at the tip before dispatch, and project earlier fixer outcomes into the brief; `D-TG5`–`D-TG6` verify the fixer's resulting candidate fail-fast without running the full heavy tree.

---

## 5. Clean graduation path and global green summary (`D-TG7`)

By the designer's decision (`D-TG7`, which the owner may overturn), `refs/tillr/green` is retained as a **derived global summary** for human visibility while per-check watermarks drive scheduling, `red_cap`, and targeted repair:

1. **How global `refs/tillr/green` is derived:** After each update to `check-watermarks.json`, compute the newest trunk commit `G` such that every active required heavy check has `green_commit` equal to `G` or a descendant of `G` (equivalently, the oldest `green_commit` along `main`'s first-parent history across all active required heavy checks). When `G` is a strict descendant of the current `refs/tillr/green`, `HeavyRunner` advances `refs/tillr/green` to `G` and writes `green.json`.
   - **Degenerate case:** If any active required check has `green_commit == ""` (never proved green yet), `refs/tillr/green` does not advance.
2. **Per-check consumers replace global binary checks:**
   - **Brief `unprovedBaseNotice` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)):** Reads `check-watermarks.json` against the item's predicted scope (`fencePaths`). If every check overlapping the item's predicted scope is `"green"` at `base_sha`, omit the unproved-base warning — even when an unrelated check is red. If an overlapping check is `"red"` or `"unknown"`, name that specific check and its active fixer.
   - **Observatory and CLI (`tools/tillr-view`):** Keep the global green summary line (`refs/tillr/green`) at the top for quick human orientation, and add a per-check watermark table showing each check's `status`, `green_commit`, `landings_since`, `red_since_at`, `effective_reads` count, and active `fixer_item`.
   - **Watch rules ([`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml)):** Emit per-check lag details alongside global lag so an alert names the lagging check rather than implying the whole repository is unproved.
3. **Preserving after-merge landing velocity ([Landing Principles §2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch) and [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)):**
   - Ordinary candidates whose actual scope overlaps no red check still run their fast pre-merge gate once, squash onto the moving trunk without waiting on other lanes or on the heavy proof, and land immediately.
   - Per-check watermark reads are local file reads outside `land.lock` (or a single atomic read inside `redcap.CheckScoped` when `red_cap.enabled == true`), adding negligible overhead and zero cross-lane lock contention at 10–20 lanes.
4. **Binary deployment (`D-GR5`):** Remains bound to global `refs/tillr/green` unless the owner rules otherwise in [OQ-TG3](#OQ-TG3).

---

## 6. Open questions

1. 💬 **OQ-TG1: Should a failing repository-wide check block all landings, or only checks with a narrow scope?**

   Some checks watch the entire repository instead of a specific directory, and any check can occasionally stall or error before producing a pass or fail result. If a repository-wide check is failing, treating it as overlapping every change prevents broken code from piling up, while ignoring stalled checks avoids freezing the queue when a runner has a transient hiccup. On the other hand, holding every change for one broad check brings back the global freeze we are trying to remove.

   - **A — Block on failing repository-wide checks, never on stalled checks.** When a repository-wide check fails, hold all incoming changes under the landing cap until it passes; when any check stalls or errors without a result, let landings continue.
   - **B — Exempt repository-wide checks from the landing cap.** Never hold landings for a check that watches the whole repository; require the check to declare or report a narrower directory scope before the landing cap applies to it.

   <!-- vantage: question id=OQ-TG1 leaning="A (Block on failing repository-wide checks, never on stalled checks) — this keeps protection intact when a failure truly spans the repository without freezing work on runner errors." -->

   _Leaning:_ A (Block on failing repository-wide checks, never on stalled checks) — this keeps protection intact when a failure truly spans the repository without freezing work on runner errors.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-TG2: When the landing cap is enabled and a check stays red, should the loop only hold landings or also pause starting overlapping tasks?**

   Once a failing check exceeds its landing limit, finished changes that touch its files must wait before merging. If the loop keeps starting new workers on overlapping tasks anyway, those tasks will be built and ready to land the moment the repair finishes, though they may need a rebase if the repair takes hours. Pausing new dispatches for overlapping tasks saves worker tokens while unrelated code and documentation tasks keep running.

   - **A — Hold landings only.** Keep starting new workers for all tasks in parallel, and park finished overlapping changes at the landing step until the failing check turns green.
   - **B — Also pause starting overlapping tasks.** Stop dispatching new workers for tasks whose planned directories overlap the capped failing check, while unrelated tasks keep running.

   <!-- vantage: question id=OQ-TG2 leaning="A (Hold landings only) — keeping workers running avoids stalling the pipeline, and we can add dispatch pausing later if long-held branches waste noticeable tokens." -->

   _Leaning:_ A (Hold landings only) — keeping workers running avoids stalling the pipeline, and we can add dispatch pausing later if long-held branches waste noticeable tokens.

   **Answer:**
   > _(empty — fill in when decided)_

3. 💬 **OQ-TG3: Should tool binary installs require the whole repository to be green, or allow per-binary check requirements?**

   Today, building local tool binaries and automatically restarting the loop only happens from commits where every heavy check in the repository passed. Because all checks are bundled together, a failing documentation check blocks deploying a critical drain fix even when all drain tests pass on trunk. Allowing a smaller set of required checks per binary would let urgent tool fixes deploy sooner, at the cost of a slightly more complex release rule.

   - **A — Keep requiring the whole repository to be green.** Install binaries and auto-restart the loop only from commits where every heavy check passes, with an optional override later if needed.
   - **B — Allow per-binary required checks.** Let the repository declare which checks each binary depends on so a binary can install and restart as soon as its own checks pass.

   <!-- vantage: question id=OQ-TG3 leaning="A (Keep requiring the whole repository to be green) — keeping one global bar for tool installs is simpler and safer by default, and we can add per-binary check lists if documentation failures frequently block drain fixes." -->

   _Leaning:_ A (Keep requiring the whole repository to be green) — keeping one global bar for tool installs is simpler and safer by default, and we can add per-binary check lists if documentation failures frequently block drain fixes.

   **Answer:**
   > _(empty — fill in when decided)_

4. 💬 **OQ-TG4: While the landing cap is disabled by default, should the watcher alert you when one check stays red too long?**

   Per your direction on December 1, the scope-aware landing cap starts disabled so we can observe how quickly the queue heals itself without holding work. While it is off, overlapping changes still run the failing check before landing and wait behind the active fixer if they fail. Without a cap, though, a chronically red check could linger unnoticed unless the monitoring watcher raises a per-check alert.

   - **A — Keep the cap manual and add a watcher alert.** Leave the landing cap turned off unless enabled in policy, and emit a per-check alert when a single check stays red for more than 30 minutes or 5 overlapping landings.
   - **B — Keep the cap manual with no extra alert.** Leave the landing cap turned off unless enabled in policy, and rely on existing trunk-lag alerts without adding a per-check warning.

   <!-- vantage: question id=OQ-TG4 leaning="A (Keep the cap manual and add a watcher alert) — this gives clear visibility when one check is stuck without automatically blocking landings." -->

   _Leaning:_ A (Keep the cap manual and add a watcher alert) — this gives clear visibility when one check is stuck without automatically blocking landings.

   **Answer:**
   > _(empty — fill in when decided)_

---

## 7. Follow-on build slices

Each slice is scoped to one testable unit of work with targeted tests in the same commit (and `just pack-sync` for any `tools/tillr*` change):

1. **`TG-B1` — Per-check watermark ledger (`D-TG1`, `D-TG2`):** Add `check-watermarks.json` schema, pure `AdvanceWatermark` / `ScopesOverlap` / carry-forward logic, migration from `refs/tillr/green` + `heavy-progress.json` + `heavy.json`, and single-writer updates in `HeavyRunner` on each check completion and fixer/revert proof. No open questions block this slice.
2. **`TG-B2` — Derived global green summary and per-check `unprovedBaseNotice` / `tillr-view` (`D-TG7`):** Derive `refs/tillr/green` from `check-watermarks.json`, scope `unprovedBaseNotice` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) to predicted item scope, and add the per-check watermark table to `tillr-view`. No open questions block this slice (binary install stays on global `refs/tillr/green` until [OQ-TG3](#OQ-TG3) is ruled).
3. **`TG-B3` — Scope-aware `red_cap` policy and `CheckScoped` (`D-TG3`, `D-TG4`):** Parse optional `red_cap` (`enabled: false` default) in [`redcap/policy.go`](../../tools/tillr-drain/redcap/policy.go), implement `CheckScoped` in [`redcap/cap.go`](../../tools/tillr-drain/redcap/cap.go) counting only scope-overlapping landings, extend `redcap.Hold` with `OverlappingChecks`/`OverlappingPaths`/`FixerItems`, and wire per-check hold release in [`drain/red_cap.go`](../../tools/tillr-drain/drain/red_cap.go) and `tillr-view waiting`. Waits on [OQ-TG1](#OQ-TG1) and [OQ-TG2](#OQ-TG2) for whole-tree/dispatch edge policy.
4. **`TG-B4` — Targeted-first, fail-fast fixer verification (`D-TG5`):** Reorder trunk fixer candidate verification in [`drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) to run Phase 1 (targeted checks, sorted narrowest/recently-failed first, stopping on first `Fail` or `Unavailable`) before Phase 2 (ordinary pre-merge gate). No open questions block this slice.
5. **`TG-B5` — Language-agnostic runner hint protocol (`D-TG6`) and `tillr-gate shards` opt-in:** Export `TILLR_GATE_FAIL_FAST=1` and `TILLR_GATE_PRIORITY_UNITS` from fixer check execution in `tillr-drain` / `tillr-gate`, and opt [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards/) into priority unit scheduling and fail-fast shard cancellation. No open questions block this slice.
6. **`TG-B6` — Per-check lag watch rule and optional `red_cap` advisory:** Update [`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) for per-check lag visibility and optional advisory. Advisory behavior waits on [OQ-TG4](#OQ-TG4).

---

## Decision Ledger

All `D-TG*` rows below are **the designer's decisions (from a 2026-12-01 request), not owner rulings**, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| `D-TG1` | `[designer]` Maintain an authoritative single-writer per-check watermark ledger (`<git-common-dir>/tillr-gate/check-watermarks.json`) updated by loop-lock-authorized `HeavyRunner` on each check completion, with carry-forward across disjoint landings and rewrite survival. | 2026-12-01 | [Section 2.1](#21-authoritative-per-check-watermark-ledger-d-tg1) | No |
| `D-TG2` | `[designer]` Resolve check scopes strictly via language-agnostic declared `reads` and optional runner-emitted `observed_reads` path prefixes, with zero language-specific parsers in tillr core. | 2026-12-01 | [Section 2.2](#22-language-agnostic-file-scope-resolution-d-tg2) | No |
| `D-TG3` | `[designer]` Add optional `red_cap` policy block to `config/tillr/gate-policy.json` defaulting to `enabled: false` and supporting only scope-aware per-check enforcement when enabled. | 2026-12-01 | [Section 3.1](#31-policy-configuration--disabled-by-default-d-tg3) | No |
| `D-TG4` | `[designer]` Evaluate `red_cap` per failing check by counting only scope-overlapping landings and elapsed red time, holding only candidates whose actual diff overlaps a red-capped check (exempting fixers/reverts/disables/patches) and lifting the hold as soon as overlapping checks turn green. | 2026-12-01 | [Section 3.2](#32-per-check-cap-evaluation-and-scope-matching-d-tg4) | No |
| `D-TG5` | `[designer]` Verify trunk fixers in two phases: Phase 1 runs targeted named checks (narrowest and recently-failed first) and stops immediately on the first `Fail` or `Unavailable`; Phase 2 runs the ordinary pre-merge gate only after Phase 1 passes, never requiring the full heavy tree. | 2026-12-01 | [Section 4.1](#41-targeted-first-fail-fast-fixer-gate-order-d-tg5) | No |
| `D-TG6` | `[designer]` Expose a language-agnostic runner hint protocol (`TILLR_GATE_FAIL_FAST=1` and `TILLR_GATE_PRIORITY_UNITS=<json-path>`) for check runners (starting with `tools/tillr-gate/shards`) to run previously failing units first and abort on first failure without language parsing in tillr core. | 2026-12-01 | [Section 4.2](#42-language-agnostic-fail-fast-runner-hint-protocol-d-tg6) | No |
| `D-TG7` | `[designer]` Keep `refs/tillr/green` as a derived global summary (oldest required check watermark) for human visibility while per-check watermarks drive `unprovedBaseNotice`, `tillr-view`, `red_cap`, and targeted repair. | 2026-12-01 | [Section 5](#5-clean-graduation-path-and-global-green-summary-d-tg7) | No |
