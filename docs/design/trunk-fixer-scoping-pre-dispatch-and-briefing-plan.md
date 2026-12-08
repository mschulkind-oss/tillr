---
title: "Implementation plan: scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers"
status: accepted
stage: BUILT
stage-since: 2026-12-08
updated: 2026-12-08
planning-actions: none
tags:
  - tillr
  - drain
  - gate
  - fixer
  - repair
  - plan
summary: "Five ordered build tasks (tfs-s1 through tfs-s5) for trunk-fixer-scoping-pre-dispatch-and-briefing.md verified against HEAD 08ae8abb0a61: all five tasks are built on main (tfs-s1 in 91cef49a with follow-ups eb22d116, 5c2111f9, and 39d308ad; tfs-s2 in 27599493; tfs-s3 in 49d9c24a; tfs-s4 in c5644e0c; tfs-s5 in 264b3c44); both the design and this plan were stamped BUILT on 2026-12-08."
depends-on:
  - trunk-fixer-scoping-pre-dispatch-and-briefing.md
vantage:
  status-chip: true
---

# Implementation plan: scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers

**Design:** [`trunk-fixer-scoping-pre-dispatch-and-briefing.md`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md)
**Design stamped at:** `e4675400b42bc343fd3e495c580d117d5f94dae9`
**Tree stamped at:** `08ae8abb0a61f4fa566f233bf0f730f297282cdc`

Companion build plan for [Scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers](./trunk-fixer-scoping-pre-dispatch-and-briefing.md). Every task boundary, item identifier, seat, dependency edge, verification command, and acceptance criterion here — like decisions [`D-TFS1`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS1) through [`D-TFS5`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS5) in the design — is **a designer's decision (from an operator request), not an owner ruling**, and the owner may overturn any of them. **All five tasks (`tfs-s1` through `tfs-s5`) are built on `main`** (completion audit `2026-12-08` against `08ae8abb0a61`): `tfs-s1` ([`D-TFS1`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS1)) in `91cef49a` (with follow-ups `eb22d116`, `5c2111f9`, and `39d308ad`), `tfs-s2` ([`D-TFS3`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS3)) in `27599493`, `tfs-s3` ([`D-TFS2`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS2)) in `49d9c24a`, `tfs-s4` ([`D-TFS4`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS4)) in `c5644e0c`, and `tfs-s5` ([`D-TFS5`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS5)) in `264b3c44`. Non-converging disjoint-set candidate splits (`S11`) remain advisory under settled designer decision [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) Option A in [`tillr-item-split.md`](./tillr-item-split.md).

## Map and traps

- **Completion audit at `08ae8abb0a61f4fa566f233bf0f730f297282cdc` (2026-12-08):** All five tasks (`tfs-s1` through `tfs-s5`) are built on `main` with zero fixer tests in [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json):
  - **`tfs-s1` built (`91cef49a`, plus `eb22d116`, `5c2111f9`, and `39d308ad`):** [`tools/tillr-drain/fixer/scope.go`](../../tools/tillr-drain/fixer/scope.go) implements single-cause per-package scoping and empty-log rejection; `ReasonFixerPackageBusy = "fixer-package-busy"` is registered across `drainmodel`, `holdrules`, `docintake`, [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `why.go`, and `tools/tillr-view` (`waiting_fixer.go`, `waiting.go`).
  - **`tfs-s2` built (`27599493`):** [`tools/tillr-drain/fixer/predispatch.go`](../../tools/tillr-drain/fixer/predispatch.go) and [`tools/tillr-drain/drain/fixer_resolve.go`](../../tools/tillr-drain/drain/fixer_resolve.go) / [`loop.go`](../../tools/tillr-drain/drain/loop.go) implement pre-dispatch focused tip verification for trunk fixers with unit and integration coverage in [`tools/tillr-drain/fixer/predispatch_test.go`](../../tools/tillr-drain/fixer/predispatch_test.go) and [`tools/tillr-drain/drain/fixer_predispatch_test.go`](../../tools/tillr-drain/drain/fixer_predispatch_test.go).
  - **`tfs-s3` built (`49d9c24a`):** [`tools/tillr-drain/fixer/refusal_split.go`](../../tools/tillr-drain/fixer/refusal_split.go) (`ClassifyFixerRefusal`) and [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) implement refusal-time splitting of pre-existing trunk failures and newly-pinned unpinnable refusals while keeping `S11` advisory under [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) Option A.
  - **`tfs-s4` built (`c5644e0c`):** [`tools/tillr-drain/fixer/cross_fixer_brief.go`](../../tools/tillr-drain/fixer/cross_fixer_brief.go) (`QueryCrossFixerEntries`, `FormatCrossFixerSection`, `FormatNarrowReproSection`) and `prepareTrunkFixerFacts` in [`tools/tillr-drain/drain/fork_check_triage.go`](../../tools/tillr-drain/drain/fork_check_triage.go) project bounded cross-fixer history and narrow per-test reproduction commands into `{{FACTS}}`.
  - **`tfs-s5` built (`264b3c44`):** Removed dead `trunkFixerOpen` / `trunkFixerOpenInRepo` from [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) (verified `0` matches with `rg 'trunkFixerOpen' tools/tillr-drain/`), retained `fixerSupersededByGreenCommit`, updated `fileSingleScopedFixer` to skip superseded fixers and avoid attaching newer-tip or expanded failures onto `StateBlocked` fixers, and updated `seedActiveFixers` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) to exclude `StateBlocked` and `faulted` fixers from `p.activeFixers`.
- **`tools/tillr-drain` architecture rules (`TestArchitecture`):** [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) forbids adding new non-test `.go` files in `tools/tillr-drain/drain/` (place new scoping, failure-signature, pre-dispatch, and cross-fixer projection helpers in [`tools/tillr-drain/fixer/`](../../tools/tillr-drain/fixer/) or under [`tools/tillr-drain/internal/`](../../tools/tillr-drain/internal/)), limits `*_bridge.go` and `*_aliases.go` wrappers to `<= 10` lines, and caps `struct Loop` at `maxLoopFields = 159` and `maxLoopMutexes = 26`. Never raise or weaken a ceiling or rule in `TestArchitecture`.
- **Hold-reason registration contract:** Adding `ReasonFixerPackageBusy = "fixer-package-busy"` in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) (and re-exporting it in [`tools/tillr-drain/drain/model_aliases.go`](../../tools/tillr-drain/drain/model_aliases.go)) requires a matching rule in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), prerequisite entry in [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), presentation in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), and waiting-view handling in [`tools/tillr-view/waiting_fixer.go`](../../tools/tillr-view/waiting_fixer.go) and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go). Verify with `TestEveryReasonConstantHasAHoldRule` and `TestAllDefinedHoldReasonsAreClassified`.
- **Non-overlap with sibling plans:** Tasks `tfs-s1` through `tfs-s4` do not overlap Tasks `s2` ([`D-TRM3`](./trunk-repair-on-moving-trunk.md#D-TRM3)) or `s3` ([`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) / [`D-TRM4`](./trunk-repair-on-moving-trunk.md#D-TRM4)) of [`trunk-repair-on-moving-trunk-plan.md`](./trunk-repair-on-moving-trunk-plan.md), and `tfs-s3` must not guess or auto-enable `S11` promotion while [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) remains open.
- **Formatting and pack sync:** Stage new files with `git add` before running `just format`, and run `just pack-sync` in the same commit whenever any path under `tools/tillr*` changes.

## Tasks

### Task tfs-s1: Single-cause fixer scoping, empty-log guard, and per-package serialization

*(Landed in `91cef49a`, with follow-ups `eb22d116`, `5c2111f9`, and `39d308ad`.)*

Implement [`D-TFS1`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS1) ([Section 2.1](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#21-one-failing-test-or-one-single-package-cause-per-fixer-d-tfs1)) across [`tools/tillr-drain/fixer/`](../../tools/tillr-drain/fixer/), [`tools/tillr-drain/internal/mechanicjob/`](../../tools/tillr-drain/internal/mechanicjob/), [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go), [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go), [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go), [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go), [`tools/tillr-drain/drain/model_aliases.go`](../../tools/tillr-drain/drain/model_aliases.go), and [`tools/tillr-view/waiting_fixer.go`](../../tools/tillr-view/waiting_fixer.go) / [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) without adding new domain `.go` files in `tools/tillr-drain/drain/` or weakening `TestArchitecture`.

- Place failure-signature extraction and scope-grouping logic in [`tools/tillr-drain/fixer/`](../../tools/tillr-drain/fixer/) (or a new package under `tools/tillr-drain/internal/`): never bundle failures from different Go packages or different checks; within the same Go package in one proof, group tests sharing an identical normalized failure signature `(package, first_failing_frame_or_assertion)` into one fixer and file separate fixers for distinct signatures; keep unpinnable failures scoped to their single check ID.
- Preserve `fixer-main-<sha12>` when a proof yields one scope, and use deterministic `fixer-main-<sha12>-<scope6>` (first 6 hex chars of SHA-256 over the sorted scope key) when one proof yields multiple scopes.
- Guard `fixHeavyChecks` and `fileTrunkFixerNoted` against red checks whose log, `check.Detail`, and `DisabledTest.FirstLine` carry no extractable failing line: classify as unjudged (`unknown`) on the existing replay/heavy alarm surface instead of filing a `fixer-main-*` build item.
- Deduplicate against open `fixer-main-*` and `repair-disabled-*` items by selector and check overlap (`fixerCheckOverlaps` / `mechanicjob.Covers`), attaching new evidence to matching open fixers without opening duplicates.
- Register `ReasonFixerPackageBusy = "fixer-package-busy"` in `drainmodel`, `model_aliases.go`, `holdrules.go`, `docintake/definition.go`, `why.go`, and `tools/tillr-view`, and serialize concurrent trunk fixers in `plan.go` whenever their target Go package (`<module>/<pkg>`) or declared `allowed_paths` overlap (letting disjoint-package, disjoint-fence fixers dispatch concurrently, and surfacing a fault when the active fixer cannot progress).

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./fixer ./holdrules ./drain -run 'Test(EveryReasonConstantHasAHoldRule|AllDefinedHoldReasonsAreClassified|Fixer|Heavy|MechanicJob|PackageBusy)' && go -C tools/tillr-view test . -run 'TestWaiting.*Fixer|TestWaiting.*PackageBusy' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `fixHeavyChecks`, `fileMechanicJob`, and `routeTrunkFixer` file one fixer per failing test selector or single-package failure signature (never bundling different packages or checks), using `fixer-main-<sha12>` for a single scope and deterministic `fixer-main-<sha12>-<scope6>` when one proof yields multiple scopes, while deduplicating against open `fixer-main-*` and `repair-disabled-*` items.
  - **c2:** A red check whose log/detail carries no extractable failing line is never filed as a `fixer-main-*` build item and instead records an unjudged/replay alarm.
  - **c3:** `ReasonFixerPackageBusy` (`"fixer-package-busy"`) is registered across `drainmodel`, `holdrules`, `docintake`, `drain/why.go`, and `tools/tillr-view`; overlapping-package or overlapping-fence trunk fixers serialize in `plan.go` with `fixer-package-busy` naming the active fixer as mover (and fault if the active fixer cannot progress), while disjoint-package fixers dispatch concurrently.
  - **c4:** Unit and integration tests cover multi-package splitting, same-package shared-signature grouping vs. distinct-signature splitting, empty-log rejection, deduplication, and `fixer-package-busy` serialization/view presentation; `TestArchitecture`, `TestEveryReasonConstantHasAHoldRule`, `TestAllDefinedHoldReasonsAreClassified`, `just format`, and `just pack-sync` pass.

### Task tfs-s2: Pre-dispatch focused tip verification for trunk fixers

*(Landed in `27599493`.)*

Implement [`D-TFS3`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS3) ([Section 3.1](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#31-trigger-and-execution-boundary) and [Section 3.2](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#32-outcomes--what-happens-when-named-tests-pass-partially-pass-fail-vanish-or-error)) across [`tools/tillr-drain/fixer/`](../../tools/tillr-drain/fixer/), [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go), [`tools/tillr-drain/drain/fixer_rebase.go`](../../tools/tillr-drain/drain/fixer_rebase.go), [`tools/tillr-drain/drain/fixer_resolve.go`](../../tools/tillr-drain/drain/fixer_resolve.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), and [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) without adding new domain `.go` files in `tools/tillr-drain/drain/` or weakening `TestArchitecture`.

- Track `last_confirmed_red_tip` per trunk fixer (initialized from filing `red_sha` or latest `drain.fixer-logs` event for existing open fixers). Immediately before launching a worker run for any `fixer-main-*` or `repair-disabled-*` item, compare `current_tip` (`refs/heads/main`) with `last_confirmed_red_tip`: skip verification (`0` subprocesses) when equal.
- When `current_tip != last_confirmed_red_tip`, run focused verification **outside** any SQLite write transaction in an isolated detached worktree at `current_tip`:
  - Named `go-test:<module>:<pkg>:<TestName>` selectors: replay only those exact leaf selectors via `JudgeRequired` / `JudgeHeavyGo` with `heavyRepairKey` (never whole-module `go-test-*` shards or broad `-run` patterns).
  - Non-Go named checks: skip replay (`0` subprocesses) when `last_confirmed_red_tip..current_tip` is disjoint from the check's declared `reads`; otherwise replay only that named check.
  - Unpinnable whole-module `go-test-*` checks: never run a 6-shard suite at dispatch; resolve only if a newer green proof already covers the check, else dispatch.
- Implement all five outcomes from [Section 3.2](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#32-outcomes--what-happens-when-named-tests-pass-partially-pass-fail-vanish-or-error) for both non-disabled (or already-re-enabled) fixers and still-listed `tools/gate/disabled-tests.json` fixers, preserving [`OQ-TPF1`](../reference/trunk-proof-per-test-flaky-judgment.md#OQ-TPF1) (never silently closing a still-disabled test) and [Landing Principle §8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which) (never treating error/stall as pass).

- **Seat:** build
- **After:** tfs-s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./fixer ./drain -run 'Test(PreDispatch|Fixer.*Tip|ResolveFixerPassingOnTip|ChecksStillRedAtTip|FixerIntermittent)' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Dispatching a trunk fixer when `current_tip == last_confirmed_red_tip` runs zero replay subprocesses; when `current_tip != last_confirmed_red_tip`, focused verification runs outside any SQLite write transaction in an isolated detached worktree at `checked_tip` and never invokes whole-module `go-test-*` shards.
  - **c2:** On full pass at `checked_tip`, a non-disabled (or already-re-enabled) non-intermittent fixer closes immediately as `resolved-elsewhere` via `resolveFixerPassingOnTip` with `drain.fixer-proved`, `trunk-repair.json`, and waiter release at zero worker runs; a test still listed in `tools/gate/disabled-tests.json` at `checked_tip` still dispatches with the tip-pass note and touching commits in its brief.
  - **c3:** Partial pass narrows active non-disabled tests (or annotates still-listed disabled tests) and updates `last_confirmed_red_tip = checked_tip`; still-failing tests refresh failure logs and update `last_confirmed_red_tip`; absent tests close non-disabled fixers and dispatch disabled fixers for stale-entry cleanup; compile errors dispatch with compiler output while machinery errors/stalls never resolve as green and record a replay-unknown alarm.
  - **c4:** Unit and integration tests cover unchanged tip, all five outcomes for both non-disabled and disabled fixers, untouched-`reads` skip for non-Go checks, and tip movement during verification; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task tfs-s3: Refusal-time splitting of pre-existing and newly-pinned cases

*(Landed in `49d9c24a`.)*

Implement [`D-TFS2`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS2) ([Section 2.2](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#22-when-a-refusal-that-names-new-cases-splits-a-fixer-d-tfs2)) across [`tools/tillr-drain/fixer/`](../../tools/tillr-drain/fixer/), [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go), [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go), and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) without adding new domain `.go` files in `tools/tillr-drain/drain/` or weakening `TestArchitecture`.

- Place pure refusal-case classification (`T_own` vs. `T_new = T_ref \ T_own` into Cases 1–4) in [`tools/tillr-drain/fixer/`](../../tools/tillr-drain/fixer/).
- **Case 1 (pre-existing trunk failure):** when `T_own` passes on the candidate and every case in `T_new` also fails on `current_tip` (confirmed via focused tip replay or already named by an open `fixer-main-*`), file or attach scoped per-cause fixer(s) for `T_new` under [`D-TFS1`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS1) and do not charge `T_new` to the current fixer (land `pass-inherited` if disjoint from the candidate's changed paths, or hold the kept candidate behind the new fixer if intersecting).
- **Case 2 (unpinnable-to-pinnable narrowing):** when an unpinnable whole-suite fixer's refusal pins cleanly to concrete named tests across two or more distinct packages or failure signatures, split immediately into scoped per-cause fixers under [`D-TFS1`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS1) and mark the monolithic parent `resolved-elsewhere` (or parent waiting on its parts per [`tillr-item-split.md` Section 7.7](./tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first)).
- **Case 3 (candidate-introduced regression):** when any case in `T_new` passes on `current_tip` (and is not a disjoint non-converging swap), do not split; return `RefusalGate` to the fixer's worker.
- **Case 4 (`S11` non-converging disjoint swap):** record and surface `S11` without auto-routing to a design split call while [`OQ-SP2`](./tillr-item-split.md#OQ-SP2) remains open.
- **Failure path:** if filing a split fixer in Case 1 or Case 2 fails due to a store error, neither drop `T_new` nor land unchecked; leave the current fixer queued with a recorded `drain.item-fault`.

- **Seat:** build
- **After:** tfs-s1, tfs-s2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./fixer ./drain -run 'Test(FixerGate|RefusalSplit|SettleFixerGate|SettleTrunkAlreadyRed|SplitPreExisting|UnpinnableNarrow)' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** When a scoped fixer's candidate passes `T_own` and fails only pre-existing `T_new` cases confirmed red on `current_tip`, `T_new` splits immediately into per-cause fixer(s) under `D-TFS1` without charging the current fixer (landing disjoint candidates or holding intersecting candidates behind the new fixer).
  - **c2:** When an unpinnable whole-suite fixer's gate refusal narrows cleanly to concrete tests across two or more packages or failure signatures, it splits immediately into scoped fixers under `D-TFS1`.
  - **c3:** Candidate-introduced regressions (`T_new` passes on `current_tip`) still return `RefusalGate`; `S11` disjoint swaps are recorded without guessing [`OQ-SP2`](./tillr-item-split.md#OQ-SP2); store errors during split filing record `drain.item-fault` without dropping `T_new` or landing unchecked.
  - **c4:** Unit and integration tests cover all four classification cases and the split-filing store-error path; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task tfs-s4: Cross-fixer brief handoff and narrow reproduction contract

*(Landed in `c5644e0c`.)*

Implement [`D-TFS4`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS4) ([Section 4.1](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#41-which-earlier-fixers-are-selected) and [Section 4.2](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#42-exact-brief-contents-and-byte-bounds)) across [`tools/tillr-drain/fixer/`](../../tools/tillr-drain/fixer/) (or [`tools/tillr-drain/internal/evidencebrief/`](../../tools/tillr-drain/internal/evidencebrief/)), [`tools/tillr-drain/drain/fork_check_triage.go`](../../tools/tillr-drain/drain/fork_check_triage.go), and [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) without adding new domain `.go` files in `tools/tillr-drain/drain/` or weakening `TestArchitecture`.

- Extend `prepareTrunkFixerFacts` (read-only projection; zero store writes) to query `items`, `item_criteria`, `landings`, and `events` for up to `5` recent overlapping trunk fixers (`fixer-main-*` and `repair-disabled-*`, excluding the current fixer) matching by same check ID (`fixerCheckOverlaps`), same Go package (`<module>/<pkg>`), or overlapping `allowed_paths` / landed commit paths since the filing `refs/tillr/green` commit (or within `24 hours` when `refs/tillr/green` has advanced), ordered newest first.
- Project structured-only summaries (never scraping raw agent session transcripts per [`R-TW-DR2`](./tillr-watch/decision-record-files.md#R-TW-DR2)):
  - For landed fixers: ID, `trunk_after` SHA, commit subject, changed paths from `git diff-tree --no-commit-id --name-only -r <sha>` (falling back to `(paths unavailable)` if `git diff-tree` fails), and repaired selectors.
  - For closed, `resolved-elsewhere`, or held fixers: ID, state, close/resolution/hold reason, named selectors, and structured `drain.refusal` / `item.conflict` obstacle fields.
  - Enforce byte bounds: `500` bytes per entry, `2,500` bytes total (truncating oldest entries first while preserving ID, state, and SHA); omit the section entirely when zero overlapping fixers match.
- Include the pre-dispatch tip-check summary when recorded (automatically surfaced once `tfs-s2` lands) and emit exact per-test reproduction commands (`go -C <module> test <pkg> -count=1 -run '^<TestName>$'`) together with the explicit prohibition on running whole-module shard suites (`go-test-*`, `tillr-gate shards`, `go test ./...`) or broad `-run` patterns inside a fixer lane.

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./fixer ./internal/evidencebrief ./drain -run 'Test(PrepareTrunkFixerFacts|CrossFixerBrief|FixerBrief|TrunkFixerFacts)' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `prepareTrunkFixerFacts` projects up to `5` overlapping recent trunk fixers (same check, same Go package, or overlapping paths, within the green-proof / `24h` window) into `{{FACTS}}` as a read-only projection with landed commit SHAs, subjects, changed paths (`(paths unavailable)` on `git diff-tree` failure), repaired selectors, and structured closed/resolved/held/refusal/obstacle summaries — never raw session transcripts.
  - **c2:** Per-entry (`500` bytes) and total (`2,500` bytes) caps are enforced by truncating oldest entries first while preserving ID, state, and SHA, and zero matching earlier fixers omit the cross-fixer section completely.
  - **c3:** The fixer brief prints the exact `go -C <module> test <pkg> -count=1 -run '^<TestName>$'` command for each named Go test selector, explicitly forbids whole-module shard runs and broad `-run` patterns in fixer lanes, and renders any recorded pre-dispatch tip-check summary.
  - **c4:** Unit and integration tests cover zero matches, landed + closed/held/refused overlapping fixers, `500`/`2,500`-byte truncation, `git diff-tree` failure fallback, narrow reproduction commands, and pre-dispatch summary rendering; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task tfs-s5: Moving-trunk fixer filing and non-starving held/blocked fixers

*(Landed in `264b3c44`.)*

Implement [`D-TFS5`](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#D-TFS5) ([Section 2.3](./trunk-fixer-scoping-pre-dispatch-and-briefing.md#23-moving-trunk-fixer-filing-widening-vs-parallel-fixers-and-heldblocked-fixers-d-tfs5)) across [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go), [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), and [`tools/tillr-drain/drain/trunk_test.go`](../../tools/tillr-drain/drain/trunk_test.go) without adding new domain `.go` files in `tools/tillr-drain/drain/` or weakening `TestArchitecture`.

- Remove dead `trunkFixerOpen` and `trunkFixerOpenInRepo` from `tools/tillr-drain/drain/trunk.go` (and their dead-code unit tests in `tools/tillr-drain/drain/trunk_test.go`), retaining `fixerSupersededByGreenCommit`.
- Update `fileSingleScopedFixer` in `tools/tillr-drain/drain/trunk.go` so superseded open fixers (via `fixerSupersededByGreenCommit` or a green watermark in `check-watermarks.json` at or after the fixer's `red_sha`) are skipped, disjoint failure scopes file parallel fixers without waiting on narrow open fixers, and `StateBlocked` open fixers never absorb newer-tip or expanded failure sets (attaching only exact-same-tip, exact-same-failure-set repeats).
- Update `seedActiveFixers` in `tools/tillr-drain/internal/planner/plan.go` so `StateBlocked` and `faulted` fixers do not enter `p.activeFixers` and never hold newer dispatchable fixers under `fixer-package-busy`.

- **Seat:** build
- **After:** tfs-s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Test(TrunkFixer|RouteTrunkFixer|FixerPackageBusy|SeedActiveFixers)' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `trunkFixerOpen` and `trunkFixerOpenInRepo` are removed from `tools/tillr-drain/drain/trunk.go` (retaining `fixerSupersededByGreenCommit`), with no remaining callers or dead-code tests.
  - **c2:** `fileSingleScopedFixer` skips superseded open fixers (via `fixerSupersededByGreenCommit` or green `check-watermarks.json` watermark), files parallel scoped fixers for disjoint failure scopes, and refuses to attach newer-tip or expanded failure sets to a `StateBlocked` fixer while still deduplicating exact-same-tip, exact-same-failure-set repeats.
  - **c3:** `seedActiveFixers` in `tools/tillr-drain/internal/planner/plan.go` excludes `StateBlocked` and `faulted` fixers from `p.activeFixers`, so only actively moving fixers hold `fixer-package-busy` and a blocked/faulted fixer never starves a newer dispatchable fixer.
  - **c4:** Unit and integration tests cover superseded-fixer skip, parallel filing on expanded failures, blocked-fixer non-absorption vs. exact-repeat deduplication, and non-starving `fixer-package-busy`; `TestArchitecture`, `just format`, and `just pack-sync` pass.
