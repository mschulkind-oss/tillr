---
title: "Per-check targeted green, scope-aware red_cap, and fail-fast targeted fixer re-proof — companion build plan"
status: accepted
stage: DECIDED
created: 2026-12-01
updated: 2026-12-16
tags: [design, tillr, drain, gate, heavy-proof, red-cap, fixer, plan]
depends-on:
  - per-check-targeted-green.md
planning-actions: none
summary: "Companion build plan for per-check-targeted-green.md cut into six single-commit build tasks (tg1 through tg6). All four open questions (OQ-TG1 through OQ-TG4) are settled as Option A, and all six tasks — tg1 (875ca24d), tg2 (45345b6b), tg3 (fbdc5ed0), tg4 (d461ef57), tg5 (b82bb7d0), and tg6 (efb023b0) — have landed on main and are retired from active dispatch via designer reconciliation."
---

# Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof — companion build plan

**Design:** [`per-check-targeted-green.md`](./per-check-targeted-green.md) | **Tree surveyed at:** `09615834e056` (2026-12-16)

Companion build plan for [Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof](./per-check-targeted-green.md). Every task cut, package path, schema layout, verification command, cancellation reconciliation, and acceptance criterion below is a **designer's decision** implementing [`D-TG1`](./per-check-targeted-green.md#D-TG1) through [`D-TG7`](./per-check-targeted-green.md#D-TG7) (alongside the verbatim 2026-12-01 owner direction quoted in [Section 1.1](./per-check-targeted-green.md#11-owner-direction-2026-12-01-verbatim)), never an owner ruling, and the owner may overturn any of them. Owner rulings [`OQ-TG1`](./per-check-targeted-green.md#OQ-TG1) through [`OQ-TG4`](./per-check-targeted-green.md#OQ-TG4) are settled as Option A in the parent design's [Decision Ledger](./per-check-targeted-green.md#decision-ledger), so no task waits on an open question. All six tasks — `tg1` (`875ca24d`), `tg2` (`45345b6b`), `tg3` (`fbdc5ed0`), `tg4` (`d461ef57`), `tg5` (`b82bb7d0`), and `tg6` (`efb023b0`) — have landed on `main` and are retired from active dispatch via `Cancelled by ruling:` so re-syncing does not queue no-op builds (`stage: DECIDED` is intentionally retained through this reconciliation pass so `tillr-item sync` processes the cancellation closures before both documents graduate to `stage: BUILT`). Binary installation under [`D-GR5`](../reference/gate.md#D-GR5) stays bound to global `refs/tillr/green` per [`OQ-TG3`](./per-check-targeted-green.md#OQ-TG3).

## Standing build rules

- **Drain architecture (`TestArchitecture`):** Any task touching `tools/tillr-drain` must obey `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go): add no new domain `.go` files directly in `tools/tillr-drain/drain/` (new domain packages go under `tools/tillr-drain/internal/<pkg>` with `// tillr-arch: layer=<N> imports=<csv>` in `doc.go`, or in existing sibling packages such as `heavy`, `heavyrun`, `redcap`, `fixer`), keep any `*_bridge.go` or `*_aliases.go` in `drain/` to type aliases, re-exports, and forwarding wrappers of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before committing.
- **Zero language-specific parsers in tillr core:** Never parse `.go` imports, `Cargo.toml`, `pyproject.toml`, or `package.json` inside `tools/tillr-drain`, `tools/tillr-land`, or `tools/tillr-gate` core; scopes come strictly from declared `reads` and optional runner-emitted `observed_reads` path prefixes, and `failing_units` entries are opaque UTF-8 strings.
- **Formatting and pack mirror:** For every task touching `tools/tillr*`, stage new files first, run `just format`, then run `just pack-sync` and commit the mirror in the same commit.
- **Targeted test runs:** Run the narrowest package and `-run` selection named in each task's `Verify` line; never run `go test ./...` on a whole module suite inside a lane.

## Tasks

### Task tg1: Add per-check watermark ledger and scope-overlap primitives in `tillr-drain`

Already implemented and verified on trunk at `09615834e056` (landed in `875ca24d`): [`D-TG1`](./per-check-targeted-green.md#21-authoritative-per-check-watermark-ledger-d-tg1) and [`D-TG2`](./per-check-targeted-green.md#22-language-agnostic-file-scope-resolution-d-tg2) live in [`tools/tillr/heavy/watermarks.go`](../../tools/tillr/heavy/watermarks.go) and [`tools/tillr/heavy/status.go`](../../tools/tillr/heavy/status.go) (moved from `tools/tillr-drain/heavy/` in `e5e0bfec`, with [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go) retained as a compatibility bridge) and [`tools/tillr-drain/heavyrun/watermarks.go`](../../tools/tillr-drain/heavyrun/watermarks.go). `AdvanceWatermark`, `ScopesOverlap`, carry-forward, migration, rewrite translation, corrupt-file fallback, and single-writer atomic `PublishHeavyJSON` persistence in loop-lock-authorized `HeavyRunner` are present and pass their targeted tests on unmodified `HEAD`. Retired from active dispatch via designer reconciliation so no no-op build commit is dispatched.

- **After:** none
- **Seat:** build
- **Cancelled by ruling:** `docs/design/per-check-targeted-green.md#D-TG1` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-TG1`](./per-check-targeted-green.md#D-TG1) and [`D-TG2`](./per-check-targeted-green.md#D-TG2) already landed on trunk in `875ca24d` (with shared `heavy` files later moved to [`tools/tillr/heavy/`](../../tools/tillr/heavy/) in `e5e0bfec`), leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./heavy -run 'TestAdvanceWatermark|TestScopesOverlap|TestWatermarkMigration' && go -C tools/tillr-drain test ./heavyrun -run 'TestHeavyRunnerWritesWatermarks|TestWatermarkCarryForward|TestDeriveGlobalGreen' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`875ca24d`, moved to [`tools/tillr/heavy/watermarks.go`](../../tools/tillr/heavy/watermarks.go) in `e5e0bfec`): `AdvanceWatermark` is a pure function handling `Pass`, `Fail`, `Unavailable`, and carry-forward across disjoint diffs; proved by `TestAdvanceWatermarkTransitionsAndCarryForward`.
  - **c2:** Satisfied on trunk (`875ca24d`, moved to [`tools/tillr/heavy/watermarks.go`](../../tools/tillr/heavy/watermarks.go) in `e5e0bfec`): `ScopesOverlap` uses `observed_reads` precedence, declared `reads` fallback, and zero language-specific parsers; proved by `TestScopesOverlapPrefixAndObservedReads`.
  - **c3:** Satisfied on trunk (`875ca24d`, moved to [`tools/tillr/heavy/watermarks.go`](../../tools/tillr/heavy/watermarks.go) in `e5e0bfec`): first-read migration, deleted/renamed check pruning, `trunk_rewrites` SHA translation, and corrupt-JSON fallback to `status: "unknown"`; proved by `TestWatermarkMigrationAndCorruptFallback`.
  - **c4:** Satisfied on trunk (`875ca24d`): only loop-lock-authorized `HeavyRunner` ([`tools/tillr-drain/heavyrun/watermarks.go`](../../tools/tillr-drain/heavyrun/watermarks.go)) writes `check-watermarks.json` atomically on individual check completion and fixer/revert proof (`TestHeavyRunnerWritesWatermarksPerCheckAndRejectsUnauthorized`), and `TestArchitecture` passes.

### Task tg2: Derive global `refs/tillr/green`, scope `unprovedBaseNotice`, and surface per-check watermarks in `tillr-view`

Already implemented and verified on trunk at `09615834e056` (landed in `45345b6b`): `DeriveGlobalGreen` lives in [`tools/tillr-drain/heavyrun/watermarks.go`](../../tools/tillr-drain/heavyrun/watermarks.go), `ScopedUnprovedBaseNotice` and `UnprovedBaseNotice` live in [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go) (forwarded via `scopedUnprovedBaseNotice` in [`tools/tillr-drain/drain/stager_bridge.go`](../../tools/tillr-drain/drain/stager_bridge.go), called from [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), and tested by `TestUnprovedBaseNoticeScopedToPredictedPaths` in [`tools/tillr-drain/drain/lane_base_test.go`](../../tools/tillr-drain/drain/lane_base_test.go)), and [`tools/tillr-view/`](../../tools/tillr-view/) exposes the per-check watermark table alongside global `refs/tillr/green` (`TestHeavyStatusWatermarks` in [`tools/tillr-view/heavy_status_test.go`](../../tools/tillr-view/heavy_status_test.go)), keeping `D-GR5` binary builds on global `refs/tillr/green` per [`OQ-TG3`](./per-check-targeted-green.md#OQ-TG3) (Option A). Retired from active dispatch via designer reconciliation.

- **After:** tg1
- **Seat:** build
- **Cancelled by ruling:** `docs/design/per-check-targeted-green.md#D-TG7` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-TG7`](./per-check-targeted-green.md#D-TG7) and [`OQ-TG3`](./per-check-targeted-green.md#OQ-TG3) already landed on trunk in `45345b6b`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./heavyrun ./drain -run 'TestDeriveGlobalGreen|TestUnprovedBaseNoticeScoped' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-view test . -run 'TestHeavyStatusWatermarks'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`45345b6b`): `HeavyRunner` computes the oldest `green_commit` along `main`'s first-parent history across active required heavy checks and advances `refs/tillr/green` and `green.json` only when strictly newer and non-empty; proved by `TestDeriveGlobalGreenFromCheckWatermarks`.
  - **c2:** Satisfied on trunk (`45345b6b`, moved to [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go)): `ScopedUnprovedBaseNotice` / `UnprovedBaseNotice` (forwarded via `scopedUnprovedBaseNotice` in [`tools/tillr-drain/drain/stager_bridge.go`](../../tools/tillr-drain/drain/stager_bridge.go)) scope warnings to predicted item paths (`fencePaths` / `stager.FencePaths`) and name overlapping `"red"`/`"unknown"` checks and active fixers; proved by `TestUnprovedBaseNoticeScopedToPredictedPaths`.
  - **c3:** Satisfied on trunk (`45345b6b`): `tools/tillr-view` keeps the global `refs/tillr/green` summary line and exposes the per-check watermark table; proved by `TestHeavyStatusWatermarks`.
  - **c4:** Satisfied on trunk (`45345b6b`): `TestArchitecture`, formatting, and `yolo-packs/tillr` sync pass.

### Task tg3: Add scope-aware `red_cap` policy, `CheckScoped`, and per-check hold release

Already implemented and verified on trunk at `09615834e056` (landed in `fbdc5ed0`, with shared `redcap` moved to [`tools/tillr/redcap/policy.go`](../../tools/tillr/redcap/policy.go) and [`tools/tillr/redcap/cap.go`](../../tools/tillr/redcap/cap.go) in `e5e0bfec` and [`tools/tillr-drain/redcap/redcap.go`](../../tools/tillr-drain/redcap/redcap.go) retained as a compatibility alias): [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json), `ReadGatePolicy`, 8-parameter `CheckScoped(policy, watermarks, candidateScope, passedOnCandidate, landedCommits, itemID, ref, now)` (with `redcap.Check` retained as a `(nil, nil)` compatibility stub), `CheckRepo`, `redcap.Hold` (`OverlappingChecks`, `OverlappingPaths`, `FixerItems`), [`tools/tillr-drain/drain/red_cap.go`](../../tools/tillr-drain/drain/red_cap.go), [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go), and [`tools/tillr-view/waiting_red_cap_test.go`](../../tools/tillr-view/waiting_red_cap_test.go) implement [`D-TG3`](./per-check-targeted-green.md#D-TG3), [`D-TG4`](./per-check-targeted-green.md#D-TG4), [`OQ-TG1`](./per-check-targeted-green.md#OQ-TG1) (Option A), and [`OQ-TG2`](./per-check-targeted-green.md#OQ-TG2) (Option A). Retired from active dispatch via designer reconciliation.

- **After:** tg1
- **Seat:** build
- **Cancelled by ruling:** `docs/design/per-check-targeted-green.md#D-TG3` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-TG3`](./per-check-targeted-green.md#D-TG3), [`D-TG4`](./per-check-targeted-green.md#D-TG4), [`OQ-TG1`](./per-check-targeted-green.md#OQ-TG1), and [`OQ-TG2`](./per-check-targeted-green.md#OQ-TG2) already landed on trunk in `fbdc5ed0` (with shared `redcap` files later moved to [`tools/tillr/redcap/`](../../tools/tillr/redcap/) in `e5e0bfec`), leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./redcap -run 'TestReadGatePolicyRedCap|TestCheckScoped' && go -C tools/tillr-drain test ./drain -run 'TestRedCapHold' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-land test ./land -run 'TestLandRedCap' && go -C tools/tillr-view test . -run 'TestWaitingRedCap'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`fbdc5ed0`, moved to [`tools/tillr/redcap/policy.go`](../../tools/tillr/redcap/policy.go) in `e5e0bfec`): `ReadGatePolicy` parses and validates optional `red_cap`; proved by `TestReadGatePolicyRedCapDefaultsAndValidation`.
  - **c2:** Satisfied on trunk (`fbdc5ed0`, moved to [`tools/tillr/redcap/cap.go`](../../tools/tillr/redcap/cap.go) in `e5e0bfec`): `CheckScoped` enforces exemptions, per-check scope-overlapping landings, [`OQ-TG1`](./per-check-targeted-green.md#OQ-TG1) and [`OQ-TG2`](./per-check-targeted-green.md#OQ-TG2) Option A, and unreadable watermark faults; proved by `TestCheckScopedPerCheckOverlapAndExemptions`.
  - **c3:** Satisfied on trunk (`fbdc5ed0`): `redcap.Hold` populates `OverlappingChecks`, `OverlappingPaths`, and `FixerItems`, lifts automatically when overlapping checks turn green, and renders in `tillr-view waiting`; proved by `TestRedCapHoldLiftsWhenOverlappingChecksTurnGreen` and `TestWaitingRedCap`.
  - **c4:** Satisfied on trunk (`fbdc5ed0`): `TestArchitecture`, formatting, and `yolo-packs/tillr` sync pass.

### Task tg4: Reorder trunk fixer verification to targeted-first, fail-fast two-phase execution

Already implemented and verified on trunk at `09615834e056` (landed in `d461ef57`): `SortFixerChecks` in [`tools/tillr-drain/fixer/fixer_gate.go`](../../tools/tillr-drain/fixer/fixer_gate.go) and two-phase targeted-first, fail-fast verification (`runFixerPhase1`, `finishFixerPhase2`, `settleFixerGate`) in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) implement [`D-TG5`](./per-check-targeted-green.md#41-targeted-first-fail-fast-fixer-gate-order-d-tg5) (`classifyFixerCheckWord` in [`tools/tillr/checkresult/classify.go`](../../tools/tillr/checkresult/classify.go) maps `error`/`stalled` to `checkresult.Unknown`, which stops Phase 1 and records `gateFault`, while `dropped`/`absent` map to `checkresult.Unavailable` and are logged to `fixer-named.log` as omitted checks). Retired from active dispatch via designer reconciliation.

- **After:** none
- **Seat:** build
- **Cancelled by ruling:** `docs/design/per-check-targeted-green.md#D-TG5` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-TG5`](./per-check-targeted-green.md#D-TG5) already landed on trunk in `d461ef57`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./fixer ./drain -run 'TestSortFixerChecks|TestSettleFixerGate' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`d461ef57`): `SortFixerChecks` in [`tools/tillr-drain/fixer/fixer_gate.go`](../../tools/tillr-drain/fixer/fixer_gate.go) sorts narrowest-first with prior-failure tie-breaking; proved by `TestSortFixerChecksSpecificityAndPriorFailure`.
  - **c2:** Satisfied on trunk (`d461ef57`): Phase 1 runs targeted checks before Phase 2 and stops on first `Fail` (returning `RefusalGate`) or `checkresult.Unknown` (`error`/`stalled`, recording `gateFault`), while `dropped`/`absent` (`checkresult.Unavailable`) are logged as omitted; proved by `TestSettleFixerGateTargetedFirstAndFailFast`.
  - **c3:** Satisfied on trunk (`d461ef57`): Phase 2 runs ordinary pre-merge gate after Phase 1 passes, skips Phase 1 on empty `ids`, and skips unrelated heavy checks; proved by `TestSettleFixerGatePhaseTwoAndEmptyIDs`.
  - **c4:** Satisfied on trunk (`d461ef57`): `TestArchitecture`, formatting, and `yolo-packs/tillr` sync pass.

### Task tg5: Add language-agnostic fail-fast runner hint protocol and opt `tillr-gate shards` in

Already implemented and verified on trunk at `09615834e056` (landed in `b82bb7d0`): [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go), [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), and [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) (`env.go`, `runner.go`, `cli.go`, `fail_fast_priority_test.go`) implement [`D-TG6`](./per-check-targeted-green.md#42-language-agnostic-fail-fast-runner-hint-protocol-d-tg6) (`TILLR_GATE_FAIL_FAST`, `TILLR_GATE_PRIORITY_UNITS`, shard-0 priority scheduling, and fail-fast sibling cancellation). Retired from active dispatch via designer reconciliation.

- **After:** tg1, tg4
- **Seat:** build
- **Cancelled by ruling:** `docs/design/per-check-targeted-green.md#D-TG6` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all four criteria (`c1`–`c4`) for [`D-TG6`](./per-check-targeted-green.md#D-TG6) already landed on trunk in `b82bb7d0`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'TestFixerCheckExportsFailFastAndPriorityUnits' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-gate test ./shards -run 'TestShardsPriorityUnits|TestShardsFailFast'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`b82bb7d0`): fixer verification exports `TILLR_GATE_FAIL_FAST=1` and opaque `TILLR_GATE_PRIORITY_UNITS` JSON array file without language-specific parsing in tillr core; proved by `TestFixerCheckExportsFailFastAndPriorityUnits`.
  - **c2:** Satisfied on trunk (`b82bb7d0`): [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) schedules `TILLR_GATE_PRIORITY_UNITS` at the front of shard 0; proved by `TestShardsPriorityUnitsFrontOfShardZero`.
  - **c3:** Satisfied on trunk (`b82bb7d0`): [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) cancels sibling shards on first failure when `TILLR_GATE_FAIL_FAST=1`; proved by `TestShardsFailFastCancelsSiblings`.
  - **c4:** Satisfied on trunk (`b82bb7d0`): `TestArchitecture`, formatting, and `yolo-packs/tillr` sync pass.

### Task tg6: Add per-check lag details and optional `red_cap` advisory to `trunk-proof-lag.toml`

Already implemented and verified on trunk at `09615834e056` (landed in `efb023b0`): [`tools/tillr/watch/check_watermarks.go`](../../tools/tillr/watch/check_watermarks.go), [`tools/tillr/watch/git.go`](../../tools/tillr/watch/git.go), [`tools/tillr/watch/bundle.go`](../../tools/tillr/watch/bundle.go), [`tools/tillr/watch/lint_rules.go`](../../tools/tillr/watch/lint_rules.go), [`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml), [`tools/tillr-watch/trunk_proof_rule_test.go`](../../tools/tillr-watch/trunk_proof_rule_test.go), and [`tools/tillr-watch/triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go) implement the `check_watermarks:<ref>` projection, `{{lagging_checks}}`, `group_by = "check_id"` `predicate_match` over `check.*`, and the `trunk-check-red-cap-advisory` operator-session rule under [`D-TG7`](./per-check-targeted-green.md#5-clean-graduation-path-and-global-green-summary-d-tg7) and [`OQ-TG4`](./per-check-targeted-green.md#OQ-TG4) (Option A). Retired from active dispatch via designer reconciliation.

- **After:** tg1, tg2
- **Seat:** build
- **Cancelled by ruling:** `docs/design/per-check-targeted-green.md#D-TG7` — designer's reconciliation on 2026-12-16 (not an owner ruling; owner may overturn): all three criteria (`c1`–`c3`) for [`D-TG7`](./per-check-targeted-green.md#D-TG7) watch visibility and [`OQ-TG4`](./per-check-targeted-green.md#OQ-TG4) Option A already landed on trunk in `efb023b0`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch -run 'TestCheckWatermarks|TestLint' && go -C tools/tillr-watch test . -run 'TestTrunkProof|TestShippedRuleReceiversMatchAlertTriageDesign'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`efb023b0`): `tools/tillr/watch/` implements `check_watermarks:<ref>`, `{{lagging_checks}}`, and `check.*` operands/placeholders for `group_by = "check_id"` rules; proved by `tools/tillr/watch/check_watermarks_test.go`.
  - **c2:** Satisfied on trunk (`efb023b0`): [`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) surfaces `{{lagging_checks}}` and ships `trunk-check-red-cap-advisory` without auto-enabling `red_cap`; proved by `TestTrunkProofLagNamesLaggingChecksAndStaysCleanWithoutWatermarks` and `TestShippedRuleReceiversMatchAlertTriageDesign`.
  - **c3:** Satisfied on trunk (`efb023b0`): formatting and `yolo-packs/tillr` sync pass.
