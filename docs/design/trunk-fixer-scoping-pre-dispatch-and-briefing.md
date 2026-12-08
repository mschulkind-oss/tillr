---
title: "Scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers"
status: accepted
stage: BUILT
stage-since: 2026-12-08
updated: 2026-12-08
tags:
  - tillr
  - drain
  - gate
  - fixer
  - repair
  - design
summary: "Settles four trunk-fixer behaviors from the 2026-12-01 14-fixer measurement and moving-trunk fixer-hold review without re-proposing anything settled in trunk-repair-on-moving-trunk.md or landing-principles.md: (1) scoping each trunk fixer to one failing test or one single-package failure cause with per-package serialization and refusal-time splitting of pre-existing and newly-pinned cases (D-TFS1, D-TFS2); (2) non-starving moving-trunk filing and held/blocked fixer handling without global trunkFixerOpen locks (D-TFS5); (3) rerunning a fixer's named failing tests at the current trunk tip before dispatch when the tip has moved, closing already-repaired non-disabled fixers at zero worker cost while preserving OQ-TPF1 for still-disabled tests (D-TFS3); and (4) projecting bounded structured findings and landed fix commits from recent overlapping fixers into the next fixer's brief alongside narrow per-test reproduction commands (D-TFS4). All five slices (tfs-s1 through tfs-s5) are built on main (verified 2026-12-08 against 08ae8abb0a61)."
depends-on:
  - ./trunk-repair-on-moving-trunk.md
  - ./trunk-repair-on-moving-trunk.md#D-TRM2
  - ./trunk-repair-on-moving-trunk.md#D-TRM3
  - ./trunk-repair-on-moving-trunk.md#OQ-TRM1
  - ./trunk-repair-on-moving-trunk.md#D-TRM4
  - ./landing-principles.md
  - ../reference/trunk-proof-per-test-flaky-judgment.md
  - ../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1
  - ../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF3
  - ./tillr-item-split.md
  - ./tillr-item-split.md#OQ-SP2
  - ../tillr/decision-provenance-review.md
  - ../reference/gate.md
related:
  - ./trunk-fixer-scoping-pre-dispatch-and-briefing-plan.md
  - ./tillr-fixer-case-match-on-green-base.md
  - ./tillr-mechanic-escalation.md
  - ./trunk-repair-on-moving-trunk-plan.md
vantage:
  status-chip: true
---

# Scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers

**Status:** Built on `main` (completion audit `2026-12-08` against `08ae8abb0a61`). All five slices in [`trunk-fixer-scoping-pre-dispatch-and-briefing-plan.md`](./trunk-fixer-scoping-pre-dispatch-and-briefing-plan.md) (`tfs-s1` through `tfs-s5`) have landed on `main`: **Slice 1** (`tfs-s1`, [`D-TFS1`](#D-TFS1)) in `91cef49a` (with follow-ups `eb22d116`, `5c2111f9`, and `39d308ad`), **Slice 2** (`tfs-s2`, [`D-TFS3`](#D-TFS3)) in `27599493`, **Slice 3** (`tfs-s3`, [`D-TFS2`](#D-TFS2)) in `49d9c24a`, **Slice 4** (`tfs-s4`, [`D-TFS4`](#D-TFS4)) in `c5644e0c`, and **Slice 5** (`tfs-s5`, [`D-TFS5`](#D-TFS5)) in `264b3c44`. Decisions [`D-TFS1`](#D-TFS1) through [`D-TFS5`](#D-TFS5) in the [Decision Ledger](#decision-ledger) are **the designer's decisions (from an operator request), not owner rulings**, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

> **In short.** A trunk fixer succeeds in one short run when it owns one failure cause on a confirmed-red tip and sees what earlier fixers already landed or ruled out; it loops for hours when one fixer bundles shifting multi-cause failures, races another fixer on the same files, or launches against an already-repaired tip with no memory of prior fixers.

**Why it matters.** Across 14 generated trunk fixers (32 session logs) measured on 2026-12-01, seven landed in one run each (most under five minutes), while four closed with nothing changed, two raced on the same three files, three chased the same check in turn, four tool calls hit the 600-second bound on whole-suite shards or broad patterns, and one ran 16 attempts over eight hours (~190 run-minutes) across eight changing failure sets without landing.

**The shape.** Three coupled rules in [`tools/tillr-drain`](../../tools/tillr-drain/): single-cause per-package scoping with package serialization and refusal-time splitting ([Section 2](#2-fixer-scoping-serialization-and-refusal-time-splitting-d-tfs1-d-tfs2)), focused pre-dispatch tip verification ([Section 3](#3-pre-dispatch-tip-verification-of-named-failing-tests-d-tfs3)), and bounded cross-fixer brief handoff ([Section 4](#4-cross-fixer-brief-handoff-and-narrow-reproduction-d-tfs4)).

**Cost.** One focused test replay (`1–30 s`) when a queued fixer dispatches onto a moved tip, and one store query at staging; eliminates multi-hour fix loops, concurrent fixer collisions, and wasted no-op worker runs.

**Start at** [Section 2](#2-fixer-scoping-serialization-and-refusal-time-splitting-d-tfs1-d-tfs2) for scoping and splitting, [Section 3](#3-pre-dispatch-tip-verification-of-named-failing-tests-d-tfs3) for pre-dispatch tip checks, and [Section 4](#4-cross-fixer-brief-handoff-and-narrow-reproduction-d-tfs4) for brief contents.

**Needs your ruling:** None in this document — non-converging disjoint-set candidate splits (`S11`) remain governed by settled designer decision [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) in [`tillr-item-split.md`](./tillr-item-split.md) (pruned on Option A under the open-question gate: keep `S11` advisory until Slice 13's test-level refusal records settle a measured trigger); designer decisions [`D-TFS1`](#D-TFS1) through [`D-TFS5`](#D-TFS5) may be overturned by the owner.

**Reads with:** [`trunk-fixer-scoping-pre-dispatch-and-briefing-plan.md`](./trunk-fixer-scoping-pre-dispatch-and-briefing-plan.md) (companion build plan for `tfs-s1` through `tfs-s5`), [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md) (moving-trunk reverts, proved-pass `RetainRedRepairs`, per-case `HeavyCheck` splitting, and [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) pre-merge red-check holds), [`landing-principles.md`](./landing-principles.md) (the standing rulings every mechanism must satisfy), [`trunk-proof-per-test-flaky-judgment.md`](../reference/trunk-proof-per-test-flaky-judgment.md) (immediate test disabling and [`OQ-TPF1`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)–[`OQ-TPF3`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF3)), [`tillr-item-split.md`](./tillr-item-split.md) (general split mechanics and [`OQ-SP2`](./tillr-item-split.md#OQ-SP2)), and [`tillr-fixer-case-match-on-green-base.md`](./tillr-fixer-case-match-on-green-base.md) (`failing_cases` on `drain.fixer-logs`).

**Terms.** **Trunk fixer** (`fixer-main-*`, plus `repair-disabled-*` queued by `tillr item sync`): a generated repair item targeting a red trunk check or disabled test. **Failure signature** *(coined here)*: the normalized `(package, first_failing_frame_or_assertion)` pair extracted from a Go test failure log, used to group same-package tests that share one immediate root cause. **Last confirmed red tip** *(coined here)*: the newest trunk commit SHA on which a fixer's named check or test selectors were observed failing (initialized from the filing `red_sha` and updated on each pre-dispatch confirmation).

---

## 1. The 2026-12-01 measurement and what is already settled

### 1.1 Measured behavior across 14 generated trunk fixers (2026-12-01)

Measured on 2026-12-01 across the 14 generated trunk fixers in the lane root (32 session logs):

1. **Seven** landed in one run each, most in under five minutes.
2. **Four** were closed with nothing changed: **two** rediscovered fixes already on the trunk, and **two** found no failing line in the red log.
3. **One** ran 16 attempts over about eight hours (~190 run-minutes), was refused seven times with a different failing set each time (`16, 24, 2, 32, 8, 2, 6, 10` cases), hit three merge conflicts, and never landed. Feature commits landed in the same package while the check was red.
4. **Two** fixers ran at the same time on the same three files; **three** chased the same check in turn and only the third changed anything.
5. Whole-suite shard runs and broad test patterns hit the **600-second** tool bound **four** times.

### 1.2 What the two governing documents already settle (not re-proposed here)

Every mechanism already settled in [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md), [`trunk-proof-per-test-flaky-judgment.md`](../reference/trunk-proof-per-test-flaky-judgment.md), and [`tillr-item-split.md`](./tillr-item-split.md) stands unchanged and is not re-proposed:

- **Feature commits landing in the same package while a full-suite check is red:** already settled by owner ruling [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) (Option B, 2026-11-30) and [`D-TRM4`](./trunk-repair-on-moving-trunk.md#D-TRM4) (Task `s3` in [`trunk-repair-on-moving-trunk-plan.md`](./trunk-repair-on-moving-trunk-plan.md)). Candidates touching a red full-suite check's declared `reads` run that check before landing, land as the fix on pass, or hold behind `fixer-main-<sha>` on failure.
- **Building reverts on `confirmedRedTip` and removing unverified input-touch deferrals:** already settled and built in `6ae3f7be` ([`D-TRM1`](./trunk-repair-on-moving-trunk.md#D-TRM1) and [`D-TRM2`](./trunk-repair-on-moving-trunk.md#D-TRM2)).
- **Splitting non-disabling Go suite failures into per-case `go-test:` `HeavyCheck`s and disabling pinnable failures in disabling proofs:** already settled by [`D-TRM3`](./trunk-repair-on-moving-trunk.md#D-TRM3) (Task `s2`) and [`OQ-TPF1`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)–[`OQ-TPF3`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF3) (Slices 1–7 built in `dab3f7ed` and `bfbf21bb`).
- **General split mechanics for verifier-less items and `S11` promotion:** already specified in [`tillr-item-split.md` Section 7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first) and settled designer decision [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) (pruned on Option A: keep `S11` advisory until Slice 13's test-level refusal records settle a measured trigger).

### 1.3 Why the remaining failures happened in `tools/tillr-drain` (and where each slice landed)

Confirmed against the tree at `3d64b5fbad54` and completion-audited against `08ae8abb0a61` (2026-12-08):

- **Bundled filing, exact-ID-only deduplication, and empty-log fixers *(repaired in Slice 1, `91cef49a`, with follow-ups `eb22d116`, `5c2111f9`, and `39d308ad`)*:** Previously, `fixHeavyChecks` ([`heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)), `fileMechanicJob` ([`heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)), and `routeTrunkFixer` ([`trunk.go`](../../tools/tillr-drain/drain/trunk.go)) bundled all failing checks or disabled tests from one proof into a single `fixer-main-<sha12>` item, did not reject red checks whose logs carried no extractable failing line, and dispatched overlapping fixers concurrently without package serialization. `91cef49a` added [`tools/tillr-drain/fixer/scope.go`](../../tools/tillr-drain/fixer/scope.go), empty-log guards, and `fixer-package-busy` serialization across [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `why.go`, `holdrules.go`, and `tools/tillr-view`.
- **No pre-dispatch tip check *(repaired in Slice 2, `27599493`)*:** Previously, `checksStillRedAtTip` ([`heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)) ran only at filing time and `closeFixerThatNoLongerReproduces` ([`blocked.go`](../../tools/tillr-drain/drain/blocked.go)) ran only *after* a worker burned a run. `27599493` added [`tools/tillr-drain/fixer/predispatch.go`](../../tools/tillr-drain/fixer/predispatch.go) and wired pre-dispatch focused tip verification into [`fixer_resolve.go`](../../tools/tillr-drain/drain/fixer_resolve.go), [`fork_check_triage.go`](../../tools/tillr-drain/drain/fork_check_triage.go), and [`loop.go`](../../tools/tillr-drain/drain/loop.go).
- **No refusal-time splitting of pre-existing or newly-pinned cases *(repaired in Slice 3, `49d9c24a`)*:** Previously, `settleFixerGate` ([`fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go)) did not separate pre-existing trunk failures (`T_new`) from a scoped fixer's own test (`T_own`) or split newly-pinned unpinnable refusals into scoped fixers. `49d9c24a` added [`tools/tillr-drain/fixer/refusal_split.go`](../../tools/tillr-drain/fixer/refusal_split.go) (`ClassifyFixerRefusal`) and wired refusal-time splitting into [`fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) and [`loop.go`](../../tools/tillr-drain/drain/loop.go).
- **Zero cross-fixer memory in the brief *(repaired in Slice 4, `c5644e0c`)*:** Previously, `prepareTrunkFixerFacts` ([`fork_check_triage.go`](../../tools/tillr-drain/drain/fork_check_triage.go)) read only the current fixer's own `drain.fixer-logs` events. `c5644e0c` added [`tools/tillr-drain/fixer/cross_fixer_brief.go`](../../tools/tillr-drain/fixer/cross_fixer_brief.go) (`QueryCrossFixerEntries`, `FormatCrossFixerSection`, `FormatNarrowReproSection`) and wired it into `prepareTrunkFixerFacts`.
- **Dead `trunkFixerOpen` and blocked-fixer starvation *(repaired in Slice 5, `264b3c44`)*:** `264b3c44` removed dead `trunkFixerOpen` / `trunkFixerOpenInRepo` from [`trunk.go`](../../tools/tillr-drain/drain/trunk.go) (verified `0` matches with `rg 'trunkFixerOpen' tools/tillr-drain/`), updated `fileSingleScopedFixer` to skip superseded open fixers and avoid attaching newer-tip or expanded failures onto `StateBlocked` fixers, and updated `seedActiveFixers` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) so `StateBlocked` and `faulted` fixers never claim `fixer-package-busy`.

---

## 2. Fixer scoping, serialization, and refusal-time splitting (`D-TFS1`, `D-TFS2`)

### 2.1 One failing test or one single-package cause per fixer (`D-TFS1`)

By the designer's decision ([`D-TFS1`](#D-TFS1), amending designer decision `D-TPF6` in [`trunk-proof-per-test-flaky-judgment.md`](../reference/trunk-proof-per-test-flaky-judgment.md#31-one-repair-job-per-proof-run); the owner may overturn this):

1. **Scope at filing.** Every generated trunk fixer covers **one failure cause inside one package (or one non-Go check)**:
   - **Pinnable Go test failures** (`go-test:<module>:<pkg>:<TestName>` from [`D-TRM3`](./trunk-repair-on-moving-trunk.md#D-TRM3), gate replays, or disabled test selectors from `landDisabledTests`):
     - Failures in **different Go packages** or **different checks** are **never** bundled into one fixer. Each gets its own fixer.
     - Within the **same Go package** in the same proof, tests that share the identical normalized **failure signature** (same package + same build/compile error, or same normalized panic/helper `file:line` and assertion prefix) are grouped into **one** single-cause fixer (so a shared helper breaking 10 tests in one package files one fixer, not ten). Tests in the same package with **different** failure signatures file **separate** single-test fixers.
   - **Unpinnable failures** (package build error, `TestMain` crash, unnamed shard failure, or non-Go check such as `tillr-docs`): scoped to that one check ID.
   - **Fixer item IDs:** when a single proof yields one scope, the ID stays `fixer-main-<sha12>` (preserving existing references). When a single proof yields multiple scopes, each scope takes a deterministic ID `fixer-main-<sha12>-<scope6>` (first 6 hex chars of SHA-256 over the sorted scope key), preserving the `fixer-main-` prefix so `IsTrunkFixer` and all existing store queries continue to match.
2. **Unextractable red log guard (degenerate input).** Before filing a build fixer for a red check, the drain verifies that the check log (or `check.Detail` / `DisabledTest.FirstLine`) contains at least one concrete failing line (a `--- FAIL:` test line, a Go compiler/build error, a triage failure line, or a non-empty check error line). A red check whose log is missing, empty, or contains **no extractable failing line** is **never** filed as a `fixer-main-*` build item: under [Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), it is classified as an unjudged gate output (`unknown`) and recorded on the existing replay/heavy alarm surface so a worker is never dispatched to chase an empty log.
3. **Deduplication before filing.** Before creating a new fixer, `routeTrunkFixer` and `fileMechanicJob` check open `fixer-main-*` and `repair-disabled-*` items (plus open non-fixer items via `linkMatchingOpenFixers`) for exact selector overlap or check overlap (`fixerCheckOverlaps`). Any selector already covered by an open fixer attaches its new evidence (`drain.fixer-logs` / `Extension`) to that open fixer and opens no duplicate.
4. **Per-package and overlapping-fence serialization.** In `plan.go`, two trunk fixers whose **target Go package** (`<module>/<pkg>`) or **declared `allowed_paths`** overlap **never dispatch concurrently**, even before either has committed a candidate:
   - The highest-priority (oldest / lowest-ranked) fixer dispatches first.
   - Each overlapping queued fixer holds visibly with a new drain hold reason `fixer-package-busy` (registered in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-view`](../../tools/tillr-view/)), naming the active fixer ID as its mover (`waits on work`; switches to `needs you` fault under [`D-TRM4`](./trunk-repair-on-moving-trunk.md#D-TRM4) if the active fixer itself cannot progress).
   - Fixers for **disjoint packages and disjoint fences** (for example `tools/tillr-drain/drain` and `tools/tillr-backends/backends`) still dispatch concurrently.

### 2.2 When a refusal that names new cases splits a fixer (`D-TFS2`)

When a trunk fixer's candidate is refused by the gate (`RefusalGate` in `settleFixerGate` or `settleTrunkAlreadyRed`) and the refusal names failing test cases `T_ref` that are **not** in the fixer's assigned scope `T_own`, the drain classifies `T_new = T_ref \ T_own` into four mutually exclusive cases:

| Case | Condition | Action | Requires [`OQ-SP2`](./tillr-item-split.md#OQ-SP2)? |
| :--- | :--- | :--- | :--- |
| **1. Pre-existing trunk failure** | The fixer's own named test(s) `T_own` **pass** on the candidate, and every case in `T_new` **also fails on `current_tip`** (confirmed by focused tip replay, or already named by an open `fixer-main-*` per [`tillr-fixer-case-match-on-green-base.md`](./tillr-fixer-case-match-on-green-base.md)) | **Split out `T_new` immediately.** File (or attach to existing) per-cause fixer(s) for `T_new` under [`D-TFS1`](#D-TFS1). Do **not** charge `T_new` to the current fixer: if `T_new` is disjoint from the candidate's changed paths, land the current fixer (`pass-inherited`); if intersecting, hold the kept candidate behind the new fixer for `T_new` under [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) / [`D-TRM4`](./trunk-repair-on-moving-trunk.md#D-TRM4) | No (Landing Principles [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran), [§15](./landing-principles.md#15-land-the-smallest-functional-change)) |
| **2. Unpinnable-to-pinnable narrowing** | The fixer was filed for an unpinnable whole-suite check (`T_own` had no named tests, e.g. a build error that the candidate fixed), and the refusal now pins cleanly to concrete named tests across **two or more** distinct packages or failure signatures | **Split immediately** into scoped per-cause fixers under [`D-TFS1`](#D-TFS1). If the candidate fixed the build error and only unrelated pre-existing tests remain, pin the candidate as donor or let the first scoped fixer build on it; mark the monolithic parent `resolved-elsewhere` (or parent waiting on its parts per [`tillr-item-split.md` Section 7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)) | No (applies [`D-TFS1`](#D-TFS1) as soon as tests are pinned) |
| **3. Candidate-introduced regression** | One or more cases in `T_new` **pass on `current_tip`** (the fixer's own diff broke them) and `T_ref` is not a disjoint non-converging swap | **Do not split.** Return `RefusalGate` to the fixer's worker with the failing cases as ordinary regressions of its own change | No (ordinary gate verdict) |
| **4. Non-converging disjoint swap (`S11`)** | Consecutive gate refusals on the same fixer produce non-empty **disjoint** failing sets (`S11` in [`tillr-item-split.md` Section 6](./tillr-item-split.md#6-the-signals)) where the new cases are not resolved by Cases 1–2 | **Governed by [`OQ-SP2`](./tillr-item-split.md#OQ-SP2).** Record and display `S11` on the item page from the first refusal; keep `S11` advisory under [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) Option A until Slice 13's test-level refusal records settle a measured trigger (or when [`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md) escalates under `R-MC1`). | **Advisory under [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) Option A** |

**Failure path for split filing:** if filing a split fixer in Case 1 or Case 2 fails due to a store error, do not drop `T_new` or land the candidate unchecked; leave the current fixer queued with a recorded `drain.item-fault` naming the store error.

### 2.3 Moving-trunk fixer filing, widening vs. parallel fixers, and held/blocked fixers (`D-TFS5`)

By the designer's decision ([`D-TFS5`](#D-TFS5), from an operator request executing the owner's direction that newer trunk failures must not wait behind a narrow or stuck earlier fixer, and [Landing Principles §13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) and [§15](./landing-principles.md#15-land-the-smallest-functional-change); the owner may overturn this), verified against the tree at `7532e76e467f`:

1. **No global `trunkFixerOpen` lock (remove dead code):** `trunkFixerOpen` and `trunkFixerOpenInRepo` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) have zero production callers (`plan.go` no longer uses `p.fixerOpen`; per-check watermarks in [`per-check-targeted-green.md`](./per-check-targeted-green.md#decision-ledger) (`D-TG1`, `D-TG4`) and `fixer-package-busy` in [`D-TFS1`](#D-TFS1) replaced global binary trunk holds). Remove `trunkFixerOpen` and `trunkFixerOpenInRepo` (and their dead-code unit tests in `tools/tillr-drain/drain/trunk_test.go`), keeping `fixerSupersededByGreenCommit` which remains live in `trunk.go`.
2. **Parallel fixers vs. widening when new failures arrive while an earlier fixer is open (`routeTrunkFixer` / `fileSingleScopedFixer` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go)):**
   - **Disjoint failure scope (new check ID, different Go package, or different `go-test:` selector / failure signature that does not satisfy `fixerTextOverlapsChecks`):** file a **parallel** scoped fixer (`fixer-main-<sha12>-<scope6>`) immediately. It never waits behind an earlier narrow fixer's completion, and `plan.go` dispatches it concurrently when its target package and `allowed_paths` are disjoint (holding it under `fixer-package-busy` only when its package or `allowed_paths` overlap an actively moving fixer).
   - **Overlapping failure scope on an active (`StateInQueue` or `StateInProgress`) fixer:** `fileSingleScopedFixer` attaches the new evidence (`drain.fixer-logs`), merges overlapping checks and `allowed_paths`, and opens no duplicate fixer for the already-covered failure set.
   - **Superseded open fixer:** skip any open fixer whose `red_sha` is already an ancestor of `refs/tillr/green` (`fixerSupersededByGreenCommit`) or whose check watermark in `check-watermarks.json` ([`per-check-targeted-green.md`](./per-check-targeted-green.md#21-authoritative-per-check-watermark-ledger-d-tg1), `D-TG1`) is already `"green"` at or after its `red_sha`, so a superseded fixer never absorbs new failures.
3. **Held/blocked or faulted fixers must never starve newer failures (`fileSingleScopedFixer` in [`trunk.go`](../../tools/tillr-drain/drain/trunk.go) and `seedActiveFixers` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)):**
   - **Filing deduplication (`fileSingleScopedFixer`):** `pickMatch` must not attach incoming trunk failures to a `StateBlocked` open fixer when the incoming failures either (a) arrive on a newer tip (`redSHA != TrunkFixerSHA(m.id)`), or (b) include any failing check or selector not already covered by that blocked fixer. Instead, skip the blocked fixer as an attachment target and file a fresh dispatchable scoped fixer (`fixer-main-<sha12>` or `fixer-main-<sha12>-<scope6>`). Only an exact-same-tip, exact-same-failure-set repeat attaches to an existing `StateBlocked` fixer so the exact same stuck episode is not duplicated.
   - **Dispatch serialization (`seedActiveFixers` in `plan.go`):** A `StateBlocked` or `faulted` trunk fixer is not actively moving work and must **not** enter `p.activeFixers`. Only fixers that are actively moving (`(work != nil && !work.Done && p.movingWork(it.ItemID, work, waiting)) || it.State == StateInProgress`) claim `fixer-package-busy`, preserving [Landing Principle §13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) (every held state names a mover that can still act) so a blocked or faulted fixer never starves a newer dispatchable fixer on the same package or overlapping `allowed_paths`.

---

## 3. Pre-dispatch tip verification of named failing tests (`D-TFS3`)

By the designer's decision ([`D-TFS3`](#D-TFS3), executing [Landing Principles §4](./landing-principles.md#4-every-outcome-is-state-changing), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [§10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall), and [§17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking) alongside [`D-TRM2`](./trunk-repair-on-moving-trunk.md#D-TRM2) and [`OQ-TPF1`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1); the owner may overturn this):

### 3.1 Trigger and execution boundary

- **Exact trigger:** Immediately before launching a worker run for any trunk fixer (`fixer-main-*` or `repair-disabled-*`), compare `current_tip` (`refs/heads/main`) against the fixer's `last_confirmed_red_tip` (initialized from the filing `red_sha` or latest `drain.fixer-logs` event for existing open fixers).
  - If `current_tip == last_confirmed_red_tip`: **skip** pre-dispatch verification (`0` subprocesses) and dispatch immediately.
  - If `current_tip != last_confirmed_red_tip`: run the focused pre-dispatch check **outside** any SQLite write transaction, in an isolated detached worktree at `current_tip` (never mutating a worker lane).
- **What runs (narrow only; forbidden to run whole-module shards):**
  1. **Named Go test selectors** (`go-test:<module>:<pkg>:<TestName>` in `(red: ...)` or `Disabled test: <selector>`): run **only** those exact leaf selectors via `JudgeRequired` / `JudgeHeavyGo` (`go test -json -count=1 -run '^TestName$'` with `heavyRepairKey`, which ignores `tools/gate/disabled-tests.json`). **Never** run `go test ./...`, a 6-shard whole-module suite, or a broad `-run` regex.
  2. **Non-Go named checks** (for example `tillr-docs` or `tillr-backends`): check whether `last_confirmed_red_tip..current_tip` touched any path covered by the check's declared `reads` (`fixer.ReadsCoverPath`). If disjoint, skip replay and treat the check as still red (`0` subprocesses, matching [`D-TRM2`](./trunk-repair-on-moving-trunk.md#D-TRM2)). If overlapping, run only that named check at `current_tip`.
  3. **Unpinnable whole-module Go suite checks** (`go-test-*` with no named test selectors): **never** run a 6-shard suite at dispatch. Check whether a newer green proof or tip check already passed that check (in which case `resolveProvedFixers` resolves it); otherwise dispatch immediately.
- **Trunk movement during the check:** the check judges the exact `checked_tip` it checked out. If `main` advances again while the check runs, a pass on `checked_tip` still proves the earlier red was repaired on `checked_tip` (which is an ancestor of `main`), and a failure updates `last_confirmed_red_tip = checked_tip` and proceeds to dispatch without looping.

### 3.2 Outcomes — what happens when named tests pass, partially pass, fail, vanish, or error

| Outcome at `checked_tip` | Non-disabled fixer (not in `disabled-tests.json` at `checked_tip`) | Disabled-test fixer (still listed in `tools/gate/disabled-tests.json` at `checked_tip`) |
| :--- | :--- | :--- |
| **All named tests PASS** | Unless marked `intermittent` by a prior pass-then-fail on unchanged inputs, close the fixer immediately as `resolved-elsewhere` (`resolveFixerPassingOnTip`), record `drain.fixer-proved` on `checked_tip`, write `trunk-repair.json`, and release every held waiter via `repairedTrunkWaiter` ([`D-TRM4`](./trunk-repair-on-moving-trunk.md#D-TRM4)). **Zero worker runs.** *(If the entry was previously disabled and another commit already removed it from `disabled-tests.json` at `checked_tip`, it falls in this column and closes at zero worker cost.)* | **Do not close silently** — closing while still listed would leave the test permanently disabled and violate [`OQ-TPF1`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1) (no rerun drops a disabled test from mechanic review). **Dispatch the fixer** with the pre-dispatch pass fact and any commits in `last_confirmed_red_tip..checked_tip` that touched the package in its brief, so the worker either confirms the root cause is fixed and removes the `disabled-tests.json` entry in one fast turn, or fixes the underlying flake ([`OQ-TPF3`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF3)). |
| **Partial pass** (some pass, some still fail) | Narrow the fixer's active named-test list to the tests that still fail, record the passed tests as resolved-on-tip in `drain.fixer-logs` and the brief, set `last_confirmed_red_tip = checked_tip`, refresh the failure log from `checked_tip`, and dispatch. | Keep still-listed tests in scope for `disabled-tests.json` removal, mark which ones passed vs. still failed at `checked_tip` in the brief, refresh failure logs for the still-failing ones, set `last_confirmed_red_tip = checked_tip`, and dispatch. |
| **Still FAIL** | Set `last_confirmed_red_tip = checked_tip`, attach the fresh failure excerpt and log path from `checked_tip` to `drain.fixer-logs`, and dispatch. | Same: set `last_confirmed_red_tip = checked_tip`, attach fresh failure excerpt/log from `checked_tip`, and dispatch. |
| **Test ABSENT** (deleted or renamed at `checked_tip`) | Close as `resolved-elsewhere` with `drain.fixer-proved` noting `test absent at <checked_tip>` (zero worker runs). | Dispatch with the fact that the selector is absent at `checked_tip` so the worker removes the stale entry from `disabled-tests.json` (and verifies coverage was not silently lost). |
| **ERROR or STALL** (could not judge) | Under [Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), **never** treat as a pass. If `checked_tip` fails to compile, attach the compiler error to the brief and dispatch (fixing the build is repairing the trunk). If it is a machinery/infrastructure error or stall, keep the fixer queued and record a replay-unknown alarm. | Same: never treat as a pass; dispatch on compile error, or keep queued and alarm on machinery error. |

**Combined effect with [`D-TFS1`](#D-TFS1):** when three tests in one package fail from a shared helper bug and serialize behind `fixer-package-busy`, Fixer 1 lands the helper fix in one run; Fixers 2 and 3 then run their pre-dispatch tip check against the new tip, see their tests pass, and close as `resolved-elsewhere` with zero worker runs.

---

## 4. Cross-fixer brief handoff and narrow reproduction (`D-TFS4`)

By the designer's decision ([`D-TFS4`](#D-TFS4), executing [Landing Principles §10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall), [§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), and [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr); the owner may overturn this), `prepareTrunkFixerFacts` in [`fork_check_triage.go`](../../tools/tillr-drain/drain/fork_check_triage.go) (called from `LaneStager.Stage` in [`stage.go`](../../tools/tillr-drain/drain/stage.go)) projects a bounded **Earlier fixers on this check or package** section into `{{FACTS}}` at staging time.

### 4.1 Which earlier fixers are selected

Query SQLite (`items`, `item_criteria`, `landings`, and `events`) for trunk fixers (`fixer-main-*` and `repair-disabled-*`, excluding the current fixer) that **overlap** the current fixer on at least one of:

1. **Same check ID** (exact or `fixerCheckOverlaps`), or
2. **Same Go package** (`<module>/<pkg>` from `go-test:` selectors or `failing_cases`), or
3. **Overlapping `allowed_paths` or landed commit paths** (for non-Go or unpinnable checks).

- **Window and cap:** include matching fixers created or updated since the `refs/tillr/green` commit at the current fixer's filing (or within the last **`24 hours`** when `refs/tillr/green` has since advanced), ordered newest first, capped at **`5` earlier fixers**.
- **Degenerate case (zero matches):** omit the section completely so first-time fixers receive no empty boilerplate.

### 4.2 Exact brief contents and byte bounds

Every field comes from structured store records and Git commit metadata — **never** from scraping raw agent session transcripts (no fallbacks, per [`R-TW-DR2`](./tillr-watch/decision-record-files.md#R-TW-DR2)):

1. **Landed earlier fixers (`state == "landed"`):**
   - Fixer ID, landed trunk SHA (`trunk_after` from `landings`), commit subject, changed file paths (`git diff-tree --no-commit-id --name-only -r <sha>`), and the check/test selector(s) it repaired.
   - Tells the next fixer what already changed in this package (`git show <sha>`) so it never rediscovers or undoes an earlier fix.
2. **Closed, resolved-elsewhere, or held earlier fixers (`state` in `resolved-elsewhere`, `closed`, `blocked`):**
   - Fixer ID, state, close/resolution/hold reason (for example `resolved-elsewhere` at `<proved-sha>`, `closed: not-reproducible on tip <sha>`, or hold reason), and its named check/test selector(s).
   - If the earlier fixer recorded a structured refusal (`drain.refusal` failing checks/cases) or structured obstacle (`OBSTACLE:` kind + `EVIDENCE:` / `TRIED:` / `MISSING:` fields stored in `item.conflict`), include that structured summary; never include raw prose transcripts.
3. **Byte bounds:** each earlier fixer entry is capped at **`500 bytes`**, and the entire cross-fixer section is capped at **`2,500 bytes`** (truncating oldest entries first while keeping each included entry's ID, state, and SHA intact).
4. **Pre-dispatch tip-check summary (when [`D-TFS3`](#D-TFS3) ran):**
   - State the exact `checked_tip` SHA, which named selector(s) were confirmed failing there (with the fresh first failing line and log path), and which selector(s) already passed at `checked_tip`.
5. **Narrow reproduction command and prohibition on whole-suite shards:**
   - For each named `go-test:<module>:<pkg>:<TestName>` selector, print the exact targeted command:
     ```text
     go -C <module> test <pkg> -count=1 -run '^<TestName>$'
     ```
   - State explicitly in the fixer brief that running whole-module shard suites (`go-test-*`, `tillr-gate shards`, or `go test ./...`) or broad `-run` patterns inside a fixer lane is forbidden, preventing the 600-second tool-bound timeouts observed four times on 2026-12-01.

**One writer, read-only projection:** `prepareTrunkFixerFacts` writes no store state; `items`, `landings`, `drain.fixer-logs`, `drain.fixer-proved`, `drain.refusal`, `item.close`, and `item.conflict` remain the single authoritative writers. If `git diff-tree` fails for a landed commit (for example after an external rewrite), include the SHA and subject with `(paths unavailable)` rather than failing staging.

---

## 5. Fit with [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md) and [`landing-principles.md`](./landing-principles.md)

### 5.1 Fit with [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md)

| Settled point in [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md) | How this design fits without re-proposing it |
| :--- | :--- |
| **[`D-TRM1`](./trunk-repair-on-moving-trunk.md#D-TRM1) (built in `6ae3f7be`):** automatic reverts build, gate once, and squash on `confirmedRedTip` | Unchanged. Fixers are filed only when no automatic revert resolves the red check. |
| **[`D-TRM2`](./trunk-repair-on-moving-trunk.md#D-TRM2) (built in `6ae3f7be`):** `RetainRedRepairs` drops unverified input-touch deferrals and supersedes only on proved focused replay passes; truthful `trunk-repair.json` | [`D-TFS3`](#D-TFS3) applies the exact same proved-pass-only rule at **dispatch time** (after filing), skips replay when non-Go `reads` are untouched, skips whole-module `go-test-*` shards, and writes `trunk-repair.json` only on demonstrated passes. |
| **[`D-TRM3`](./trunk-repair-on-moving-trunk.md#D-TRM3) (Task `s2`):** non-disabling `JudgeHeavy` splits pinnable Go suite failures into per-case `go-test:` `HeavyCheck`s (`Reads: nil`) | [`D-TFS1`](#D-TFS1) consumes those per-case `HeavyCheck`s (and disabled-test selectors from `dab3f7ed`/`bfbf21bb`) directly instead of re-bundling them into one monolithic `fixer-main-<sha>` in `fixHeavyChecks` and `fileMechanicJob`. |
| **[`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) (owner ruling B, 2026-11-30) and [`D-TRM4`](./trunk-repair-on-moving-trunk.md#D-TRM4) (Task `s3`):** candidates touching red full-suite `reads` run the red check before landing, hold behind `fixer-main-<sha>`, release on fixer resolution, and fault if the fixer cannot progress | Unchanged — this already solves feature commits landing in a red package. [`D-TFS3`](#D-TFS3) closes stale fixers through `resolveFixerPassingOnTip` (`drain.fixer-proved` + `trunk-repair.json`) so `repairedTrunkWaiter` releases held candidates immediately; [`D-TFS1`](#D-TFS1)'s `fixer-package-busy` wait inherits [`D-TRM4`](./trunk-repair-on-moving-trunk.md#D-TRM4)'s fault surfacing if the active fixer stalls. |

### 5.2 Fit with [`landing-principles.md`](./landing-principles.md)

- **Opening rule (cost must not rise with trunk activity):** pre-dispatch checks run only narrow leaf selectors when `main` moved since last confirmation (`1–30 s`), and package serialization + tip checks collapse shared-cause siblings at zero worker cost.
- **[§1](./landing-principles.md#1-a-refusal-must-be-a-verdict) & [§5](./landing-principles.md#5-only-verdicts-charge) (refusals are verdicts; only verdicts charge):** pre-existing trunk failures found during a scoped fixer's gate split out rather than charging the fixer; empty/unextractable logs never file a fixer.
- **[§4](./landing-principles.md#4-every-outcome-is-state-changing) (every outcome is state-changing):** pre-dispatch verification either resolves a stale fixer or confirms it red at `checked_tip` with fresh evidence; no worker launches to rediscover an already-landed fix.
- **[§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop) (escalate on evidence, never numeric counts):** zero attempt counters are introduced; splitting is driven by tip-reproduction evidence, narrowing from unpinnable to pinnable, and (when ruled) [`OQ-SP2`](./tillr-item-split.md#OQ-SP2).
- **[§7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report) & [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) (visible holds with an active mover):** `fixer-package-busy` appears on `tillr drain why` and `tillr view waiting` naming the active fixer as mover, and surfaces as a fault if that mover stalls.
- **[§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which) (distinguish "could not run" from "ran and said no"):** red logs with no failing line never file a build fixer; errored or stalled pre-dispatch checks never resolve a fixer as green.
- **[§10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall) (supersession is a verdict):** passing at `checked_tip` closes a non-disabled (or already-re-enabled) fixer immediately as `resolved-elsewhere`.
- **[§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out) (named change, never time):** package serialization waits on the active fixer's completion, and pre-dispatch checks rerun only on a new tip SHA — never on a timer or cooldown.
- **[§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) & [§15](./landing-principles.md#15-land-the-smallest-functional-change) (convict only on the run's own diff; land the smallest functional change):** single-cause scoping and pre-existing new-case splitting let each small fix land in one run instead of dragging unrelated failures across 16 attempts.
- **[§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr) & [§17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking) (settle inside tillr; honor disabled flaky checks):** deduplication, serialization, pre-dispatch resolution, and cross-fixer briefing run automatically inside `tillr-drain`, while still-listed `disabled-tests.json` entries are never silently dropped.

---

## 6. Follow-on build items

Five small, independently testable build slices — **all five built on `main`** (verified against `08ae8abb0a61`, 2026-12-08). None overlaps Tasks `s2` or `s3` of [`trunk-repair-on-moving-trunk-plan.md`](./trunk-repair-on-moving-trunk-plan.md):

1. **Slice 1 — Single-cause fixer scoping, empty-log guard, and per-package serialization (`D-TFS1`) — built on `main` (`91cef49a`, with follow-ups `eb22d116`, `5c2111f9`, and `39d308ad`):**
   - Split `fixHeavyChecks` and `fileMechanicJob` to file one fixer per failing test / single-package failure signature with deterministic `fixer-main-<sha12>-<scope6>` IDs when a proof yields multiple scopes.
   - Refuse to file a build fixer when a red log has no extractable failing line (record an unjudged-check alarm instead).
   - Serialize overlapping trunk fixers in `plan.go` by target package and `allowed_paths` with visible hold `fixer-package-busy` in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-view`](../../tools/tillr-view/).
   - *Done looks like:* a proof failing two packages files two fixers that can run concurrently; two fixers in the same package run serially with `fixer-package-busy` naming the active fixer on `tillr view waiting` and `tillr drain why`; a red log with no failing line files no fixer and raises an alarm.
   - *Depends on:* [`D-TRM3`](./trunk-repair-on-moving-trunk.md#D-TRM3) (Task `s2`) for non-disabling Go suite per-case splits; works immediately for disabling proofs and `go-affected` fixers.
2. **Slice 2 — Pre-dispatch focused tip verification (`D-TFS3`) — built on `main` (`27599493`):**
   - Before launching a trunk fixer run when `current_tip != last_confirmed_red_tip`, run focused leaf-selector replay (`JudgeRequired` / `JudgeHeavyGo`) or changed-`reads` non-Go check replay in an isolated worktree outside the store transaction (never whole-module `go-test-*` shards).
   - Implement all five outcomes of [Section 3.2](#32-outcomes--what-happens-when-named-tests-pass-partially-pass-fail-vanish-or-error): zero-worker-run `resolved-elsewhere` + `drain.fixer-proved` + `trunk-repair.json` on full pass (for non-disabled or already-re-enabled selectors), brief-annotated dispatch for still-listed disabled tests, partial-pass narrowing, fresh-log refresh on failure, and error/stall safety.
   - *Done looks like:* a queued fixer whose test was fixed by an earlier landing closes as `resolved-elsewhere` before any worker starts and releases held waiters; a still-listed disabled test that passes at tip still dispatches with the tip-pass note; an unchanged tip runs zero replays.
   - *Depends on:* Slice 1.
3. **Slice 3 — Refusal-time splitting of pre-existing and newly-pinned cases (`D-TFS2`) — built on `main` (`49d9c24a`):**
   - On a scoped fixer's gate refusal where `T_own` passes and `T_new` also fails on `current_tip`, split `T_new` into per-cause fixers without charging `T_new` to the current fixer.
   - On an unpinnable fixer's gate refusal that now pins to multiple distinct packages or failure signatures, split into scoped fixers under [`D-TFS1`](#D-TFS1).
   - Keep candidate-caused regressions returning as `RefusalGate`, and keep `S11` disjoint-swap routing advisory under [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) Option A.
   - *Done looks like:* a fixer that repairs its own test is never refused and looped for unrelated pre-existing failures; an unpinnable fixer that fixes a build error splits cleanly into its newly-revealed per-cause test fixers.
   - *Depends on:* Slice 1 and Slice 2.
4. **Slice 4 — Cross-fixer brief handoff and narrow reproduction contract (`D-TFS4`) — built on `main` (`c5644e0c`):**
   - Extend `prepareTrunkFixerFacts` ([`fork_check_triage.go`](../../tools/tillr-drain/drain/fork_check_triage.go)) to inject up to `5` recent overlapping fixers' landed commits (SHA, subject, changed files, repaired selectors) and closed/resolved/held structured outcomes (bounded at `500` bytes each, `2,500` bytes total), the pre-dispatch tip-check summary, and exact per-test `go -C <module> test <pkg> -count=1 -run '^<TestName>$'` commands with the whole-suite shard prohibition.
   - *Done looks like:* a second fixer on the same check or package receives the first fixer's landed SHA, changed files, and structured outcome in `{{FACTS}}`, plus the exact leaf reproduction command; a first-time fixer with no overlapping history gets no empty section.
   - *Depends on:* none (can land independently; surfaces Slice 2's pre-dispatch summary automatically once Slice 2 lands).
5. **Slice 5 — Moving-trunk fixer filing and non-starving held/blocked fixers (`D-TFS5`) — built on `main` (`264b3c44`):**
   - Remove dead `trunkFixerOpen` / `trunkFixerOpenInRepo` from [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) (and their dead-code unit tests in `trunk_test.go`, keeping `fixerSupersededByGreenCommit`).
   - Update `fileSingleScopedFixer` (`trunk.go`) so superseded open fixers (via `fixerSupersededByGreenCommit` or green `check-watermarks.json` watermark) are skipped, disjoint scopes file parallel fixers without waiting on narrow open fixers, and `StateBlocked` fixers never absorb newer-tip or expanded failure sets (attaching only exact-same-tip, exact-same-failure-set repeats).
   - Update `seedActiveFixers` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)) so `StateBlocked` and `faulted` fixers do not enter `p.activeFixers` and cannot hold newer dispatchable fixers under `fixer-package-busy`.
   - *Done looks like:* a narrow or `StateBlocked` fixer never prevents filing or dispatching a fixer for newly introduced failing tests/checks on a moving trunk, while duplicate fixers for the exact same already-covered failure set are still avoided.
   - *Depends on:* Slice 1 (`D-TFS1`).

---

## Decision Ledger

Per [`decision-provenance-review.md` Section 6](../tillr/decision-provenance-review.md#6-how-this-stops-happening), every row below is **the designer's decision (from an operator request), not an owner ruling**, and the owner may overturn any of them.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TFS1"></a>[`D-TFS1`](#D-TFS1) | **Designer's decision (from an operator request, executing the owner's 2026-11-27 targeted-fixes direction and [Landing Principles §7](./landing-principles.md#7-a-surface-that-hides-parked-work-is-a-false-report), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), and [§15](./landing-principles.md#15-land-the-smallest-functional-change), amending designer decision `D-TPF6`); the owner may overturn this.** Scope each generated trunk fixer to one failing test selector or one single-package failure signature (never bundling different packages or checks, using `fixer-main-<sha12>-<scope6>` when one proof yields multiple scopes), refuse to file a build fixer for a red log with no extractable failing line (classify as unjudged/alarm), deduplicate against open fixers by selector and check overlap, and serialize concurrent fixers whose target package or `allowed_paths` overlap via visible hold `fixer-package-busy`. **Rejected:** bundling all failing tests/checks from one proof into one `fixer-main-<sha>`; allowing two fixers to run concurrently on the same package/files; filing build fixers from empty logs. | 2026-12-01, designer, from an operator request | [Section 2.1](#21-one-failing-test-or-one-single-package-cause-per-fixer-d-tfs1) | Yes (Slice 1, `91cef49a`) |
| <a id="D-TFS2"></a>[`D-TFS2`](#D-TFS2) | **Designer's decision (from an operator request, executing [Landing Principles §14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran) and [§15](./landing-principles.md#15-land-the-smallest-functional-change) while respecting [`OQ-SP2`](./tillr-item-split.md#OQ-SP2)); the owner may overturn this.** On a fixer's gate refusal naming new cases `T_new`, split `T_new` into per-cause fixers immediately when (1) `T_own` passes on the candidate and `T_new` also fails on `current_tip` (pre-existing trunk failures, not charged to the current fixer), or (2) an unpinnable whole-suite fixer's refusal now pins cleanly to concrete tests across multiple packages or failure signatures. Keep candidate-caused regressions (`T_new` passes on `current_tip`) returning as `RefusalGate`, and keep non-converging disjoint-set swaps (`S11`) advisory under [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) Option A. **Rejected:** forcing a scoped fixer to absorb pre-existing trunk failures; guessing [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) or adding a numeric refusal counter. | 2026-12-01, designer, from an operator request | [Section 2.2](#22-when-a-refusal-that-names-new-cases-splits-a-fixer-d-tfs2) | Yes (Slice 3, `49d9c24a`) |
| <a id="D-TFS3"></a>[`D-TFS3`](#D-TFS3) | **Designer's decision (from an operator request, executing [Landing Principles §4](./landing-principles.md#4-every-outcome-is-state-changing), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [§10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall), and [§17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking) alongside [`D-TRM2`](./trunk-repair-on-moving-trunk.md#D-TRM2) and [`OQ-TPF1`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1)); the owner may overturn this.** Before launching a trunk fixer when `current_tip != last_confirmed_red_tip`, run focused leaf-selector replay (or changed-`reads` non-Go check replay; never whole-module `go-test-*` shards) out-of-tx on an isolated worktree at `current_tip`. Close non-disabled (and already-re-enabled) fixers as `resolved-elsewhere` with `drain.fixer-proved` and `trunk-repair.json` on full pass (zero worker runs); dispatch still-listed `disabled-tests.json` fixers with the tip-pass note rather than silently dropping them; narrow on partial pass; refresh failure logs on failure; never close on error or stall. **Rejected:** launching fixers onto a moved tip without checking named tests; running 6-shard whole-module suites at dispatch; silently closing a still-disabled test without removing its list entry. | 2026-12-01, designer, from an operator request | [Section 3](#3-pre-dispatch-tip-verification-of-named-failing-tests-d-tfs3) | Yes (Slice 2, `27599493`) |
| <a id="D-TFS4"></a>[`D-TFS4`](#D-TFS4) | **Designer's decision (from an operator request, executing [Landing Principles §10](./landing-principles.md#10-supersession-is-a-verdict-not-a-stall), [§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), and [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr), and [`R-TW-DR2`](./tillr-watch/decision-record-files.md#R-TW-DR2)); the owner may overturn this.** Project up to `5` recent overlapping fixers (same check, same package, or overlapping paths, since last green proof / `24 hours`, capped at `500` bytes each and `2,500` bytes total) into `{{FACTS}}` inside `prepareTrunkFixerFacts`: landed fix commit SHAs, subjects, changed files, and repaired selectors; closed/resolved/held reasons and structured refusal/obstacle fields (never raw session transcripts); pre-dispatch tip-check summary; and exact per-test `go -C <module> test <pkg> -count=1 -run '^<TestName>$'` commands forbidding whole-suite shards and broad patterns. **Rejected:** scraping free-form agent transcripts; unbounded history injection; omitting earlier landed fix commits from the next fixer's brief. | 2026-12-01, designer, from an operator request | [Section 4](#4-cross-fixer-brief-handoff-and-narrow-reproduction-d-tfs4) | Yes (Slice 4, `c5644e0c`) |
| <a id="D-TFS5"></a>[`D-TFS5`](#D-TFS5) | **Designer's decision (from an operator request, executing [Landing Principles §13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) and [§15](./landing-principles.md#15-land-the-smallest-functional-change) and coordinating with [`D-TFS1`](#D-TFS1) and [`per-check-targeted-green.md`](./per-check-targeted-green.md#decision-ledger) `D-TG1`); the owner may overturn this.** Remove dead `trunkFixerOpen` / `trunkFixerOpenInRepo` (`trunk.go`). In `fileSingleScopedFixer` (`trunk.go`), skip superseded open fixers (by `fixerSupersededByGreenCommit` or green `check-watermarks.json` watermark), file parallel scoped fixers for disjoint failure scopes without waiting on narrow open fixers, and never attach newer-tip or expanded failure sets to a `StateBlocked` fixer (deduplicating into a `StateBlocked` fixer only on exact-same-tip, exact-same-failure-set repeats). In `seedActiveFixers` (`tools/tillr-drain/internal/planner/plan.go`), exclude `StateBlocked` and `faulted` fixers from `p.activeFixers` so only actively moving fixers hold `fixer-package-busy`. **Rejected:** retaining dead `trunkFixerOpen`; attaching newer failures onto a `StateBlocked` fixer; letting a blocked or faulted fixer claim `fixer-package-busy` and starve newer dispatchable fixers. | 2026-12-07, designer, from an operator request | [Section 2.3](#23-moving-trunk-fixer-filing-widening-vs-parallel-fixers-and-heldblocked-fixers-d-tfs5) | Yes (Slice 5, `264b3c44`) |
