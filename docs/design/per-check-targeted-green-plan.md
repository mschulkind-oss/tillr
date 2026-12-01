---
title: "Per-check targeted green, scope-aware red_cap, and fail-fast targeted fixer re-proof — companion build plan"
status: accepted
stage: DECIDED
created: 2026-12-01
updated: 2026-12-01
tags: [design, tillr, drain, gate, heavy-proof, red-cap, fixer, plan]
depends-on:
  - per-check-targeted-green.md
planning-actions: none
summary: "Companion build plan for per-check-targeted-green.md cut into six single-commit build tasks (tg1 through tg6). Tasks tg1, tg2, tg4, and tg5 wait on no open question; tg3 waits on OQ-TG1 and OQ-TG2, and tg6 waits on OQ-TG4."
---

# Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof — companion build plan

**Design:** [`per-check-targeted-green.md`](./per-check-targeted-green.md) | **Design stamped at:** `7e5c2ed7f8e9ec58a2aebd76eaa969214748b505`

Companion build plan for [Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof](./per-check-targeted-green.md). Every task cut, package path, schema layout, and verification command below is a **designer's decision** implementing [`D-TG1`](./per-check-targeted-green.md#decision-ledger) through [`D-TG7`](./per-check-targeted-green.md#decision-ledger) (alongside the verbatim 2026-12-01 owner direction quoted in [Section 1.1](./per-check-targeted-green.md#11-owner-direction-2026-12-01-verbatim)), never an owner ruling, and the owner may overturn any of them. Owner open questions [`OQ-TG1`](./per-check-targeted-green.md#OQ-TG1) through [`OQ-TG4`](./per-check-targeted-green.md#OQ-TG4) live in the parent design: Tasks `tg1`, `tg2`, `tg4`, and `tg5` wait on no open question once placed, while `tg3` and `tg6` name the exact questions they wait on ([per-step question holds](./tillr-per-step-question-holds.md)). Binary installation under [`D-GR5`](../reference/gate.md#D-GR5) stays bound to global `refs/tillr/green` until [`OQ-TG3`](./per-check-targeted-green.md#OQ-TG3) is ruled.

## Standing build rules

- **Drain architecture (`TestArchitecture`):** Any task touching `tools/tillr-drain` must obey `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go): add no new domain `.go` files directly in `tools/tillr-drain/drain/` (new domain packages go under `tools/tillr-drain/internal/<pkg>` with `// tillr-arch: layer=<N> imports=<csv>` in `doc.go`, or in existing sibling packages such as `heavy`, `heavyrun`, `redcap`, `fixer`), keep any `*_bridge.go` or `*_aliases.go` in `drain/` to type aliases, re-exports, and forwarding wrappers of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before committing.
- **Zero language-specific parsers in tillr core:** Never parse `.go` imports, `Cargo.toml`, `pyproject.toml`, or `package.json` inside `tools/tillr-drain`, `tools/tillr-land`, or `tools/tillr-gate` core; scopes come strictly from declared `reads` and optional runner-emitted `observed_reads` path prefixes, and `failing_units` entries are opaque UTF-8 strings.
- **Formatting and pack mirror:** For every task touching `tools/tillr*`, stage new files first, run `just format`, then run `just pack-sync` and commit the mirror in the same commit.
- **Targeted test runs:** Run the narrowest package and `-run` selection named in each task's `Verify` line; never run `go test ./...` on a whole module suite inside a lane.

## Tasks

### Task tg1: Add per-check watermark ledger and scope-overlap primitives in `tillr-drain`

Implement [`D-TG1`](./per-check-targeted-green.md#21-authoritative-per-check-watermark-ledger-d-tg1) and [`D-TG2`](./per-check-targeted-green.md#22-language-agnostic-file-scope-resolution-d-tg2) in [`tools/tillr-drain/heavy/`](../../tools/tillr-drain/heavy/) and [`tools/tillr-drain/heavyrun/`](../../tools/tillr-drain/heavyrun/). Define the versioned `check-watermarks.json` schema (`<git-common-dir>/tillr-gate/check-watermarks.json`), the pure state transition `AdvanceWatermark(prior, tip, tipTree, changedSincePrior, verdict, now)`, the pure scope-overlap predicate `ScopesOverlap(candidatePaths, checkReads)` reusing `fixer.ReadsCoverPath` prefix semantics with `observed_reads` precedence, carry-forward across disjoint landings, rewrite translation via `RewriteResolve`/`green_tree_sha`, first-read migration from `refs/tillr/green` (`green.json`) + `heavy-progress.json` + `heavy.json`, pruning of deleted/renamed check declarations, and corrupt-file fallback to `status: "unknown"`. Wire single-writer atomic persistence (`PublishHeavyJSON`) in loop-lock-authorized `HeavyRunner` on every individual check completion and fixer/revert proof.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./heavy ./heavyrun -run 'TestAdvanceWatermark|TestScopesOverlap|TestWatermarkMigration|TestWatermarkCarryForward|TestWatermarkCorruptFallback' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `AdvanceWatermark` is a pure function handling `Pass` (advancing `green_commit`/`green_tree_sha`/`proved_at` and clearing `red_since_*`/`failing_units`/`fixer_item`), `Fail` (preserving `green_commit`, setting `red_since_commit`/`red_since_at` on first red transition, recording opaque `failing_units` and `fixer_item`), and `Unavailable` (`status: "unknown"`, preserving `green_commit` and `red_since_*`, never treating `"unknown"` as `"green"` or clearing `"red"`), plus carry-forward across disjoint diffs when `effective_reads` is non-empty, not `"."`, and `remember != false`; proved by `TestAdvanceWatermarkTransitionsAndCarryForward`.
  - **c2:** `ScopesOverlap` uses `observed_reads` when present and non-empty on a red check, falls back to declared `reads` (and whole-tree `"."` when empty), returns `(false, nil)` for empty `candidatePaths`, and contains zero language-specific parsers; proved by `TestScopesOverlapPrefixAndObservedReads`.
  - **c3:** First-read migration seeds `check-watermarks.json` from existing `green.json`, `heavy-progress.json`, and `heavy.json`, prunes deleted/renamed check declarations, translates SHAs across `trunk_rewrites`, and reports a read fault falling back to `status: "unknown"` on corrupt JSON; proved by `TestWatermarkMigrationAndCorruptFallback`.
  - **c4:** Only loop-lock-authorized `HeavyRunner` writes `check-watermarks.json` atomically on each individual check completion and fixer/revert proof, `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, `just format`, and `just pack-sync` pass.

### Task tg2: Derive global `refs/tillr/green`, scope `unprovedBaseNotice`, and surface per-check watermarks in `tillr-view`

Implement [`D-TG7`](./per-check-targeted-green.md#5-clean-graduation-path-and-global-green-summary-d-tg7) across [`tools/tillr-drain/heavyrun/`](../../tools/tillr-drain/heavyrun/), [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), and [`tools/tillr-view/`](../../tools/tillr-view/) (`status.go`, `waiting_heavy.go`, `why_pass.go`, and `heavy_status_test.go`). Derive global `refs/tillr/green` as the oldest `green_commit` along `main`'s first-parent history across all active required heavy checks (advancing only when strictly newer and every active required check has a non-empty `green_commit`), keeping `D-GR5` binary builds on global `refs/tillr/green` until [`OQ-TG3`](./per-check-targeted-green.md#OQ-TG3) is ruled. Update `unprovedBaseNotice` in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) to consult `check-watermarks.json` against the item's predicted scope (`fencePaths`), omitting the warning when all overlapping checks are `"green"` at `base_sha` and naming specific overlapping `"red"`/`"unknown"` checks and active fixers otherwise. Add the per-check watermark table (`status`, `green_commit`, `landings_since`, `red_since_at`, `effective_reads` count, `fixer_item`) to `tools/tillr-view` while keeping the global green summary line.

- **After:** tg1
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./heavyrun ./drain -run 'TestDeriveGlobalGreen|TestUnprovedBaseNoticeScoped' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-view test . -run 'TestHeavyStatusWatermarks|TestStatusAssembly'`
- **Criteria:**
  - **c1:** After each `check-watermarks.json` update, `HeavyRunner` computes the oldest `green_commit` along `main`'s first-parent history across active required heavy checks and advances `refs/tillr/green` and `green.json` only when strictly newer and no active required check has an empty `green_commit`; proved by `TestDeriveGlobalGreenFromCheckWatermarks`.
  - **c2:** `unprovedBaseNotice` in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go) omits the unproved-base warning when every check overlapping the item's predicted scope (`fencePaths`) is `"green"` at `base_sha` (even if an unrelated check is red), and names each overlapping `"red"` or `"unknown"` check and its active fixer otherwise; proved by `TestUnprovedBaseNoticeScopedToPredictedPaths`.
  - **c3:** `tools/tillr-view` keeps the global `refs/tillr/green` summary line and exposes the per-check watermark table (`status`, `green_commit`, `landings_since`, `red_since_at`, `effective_reads` count, `fixer_item`) in status and heavy views; proved by `TestHeavyStatusWatermarks`.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, `just format`, and `just pack-sync` pass.

### Task tg3: Add scope-aware `red_cap` policy, `CheckScoped`, and per-check hold release

Implement [`D-TG3`](./per-check-targeted-green.md#31-policy-configuration--disabled-by-default-d-tg3) and [`D-TG4`](./per-check-targeted-green.md#32-per-check-cap-evaluation-and-scope-matching-d-tg4) across [`tools/tillr-drain/redcap/policy.go`](../../tools/tillr-drain/redcap/policy.go), [`tools/tillr-drain/redcap/cap.go`](../../tools/tillr-drain/redcap/cap.go), [`tools/tillr-drain/drain/red_cap.go`](../../tools/tillr-drain/drain/red_cap.go), [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go), and [`tools/tillr-view/`](../../tools/tillr-view/) (`waiting_heavy.go`, `waiting_red_cap_test.go`). Parse the optional `red_cap` block in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) defaulting to `enabled: false`, `landings: 0`, `minutes: 0` (refusing explicit `null`, negative values, or `enabled: true` with both `landings == 0` and `minutes == 0`). Replace the `redcap.Check` stub with pure `CheckScoped(policy, watermarks, candidateScope, passedOnCandidate, itemID, ref, now)` counting only scope-overlapping landings per red check, preserving `redcap.Exempt`, extending `redcap.Hold` with `OverlappingChecks`, `OverlappingPaths`, and `FixerItems`, lifting holds automatically when all `OverlappingChecks` turn `"green"`, and surfacing a read fault (`verdict-error`) instead of a silent bypass or fabricated hold if `check-watermarks.json` is unreadable. Honor the owner's rulings on [`OQ-TG1`](./per-check-targeted-green.md#OQ-TG1) and [`OQ-TG2`](./per-check-targeted-green.md#OQ-TG2).

- **After:** tg1
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/per-check-targeted-green.md#OQ-TG1`](./per-check-targeted-green.md#OQ-TG1) — decides how whole-tree `"."` checks and `status: "unknown"` checks behave under scope-aware `red_cap`
  - [`docs/design/per-check-targeted-green.md#OQ-TG2`](./per-check-targeted-green.md#OQ-TG2) — decides whether enabling `red_cap` holds only landings or also pauses dispatching new workers whose predicted scope overlaps the red-capped check
- **Verify:** `go -C tools/tillr-drain test ./redcap ./drain -run 'TestReadGatePolicyRedCap|TestCheckScoped|TestRedCapHold' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-land test ./land -run 'TestLandRedCap' && go -C tools/tillr-view test . -run 'TestWaitingRedCap'`
- **Criteria:**
  - **c1:** `ReadGatePolicy` parses optional `red_cap` (`enabled` default `false`, `landings` default `0`, `minutes` default `0`), rejects explicit `null`, negative values, or `enabled: true` with both bounds zero, and never enforces a global binary freeze; proved by `TestReadGatePolicyRedCapDefaultsAndValidation`.
  - **c2:** `CheckScoped` exempts `fixer-main-*`, `revert-main-*`, `disable-main-*`, and `patch/*`, counts only landed trunk commits overlapping each red check's `effective_reads` toward `landings_since`, allows unrelated candidates and candidates whose verdict already proved the overlapping red check green, honors [`OQ-TG1`](./per-check-targeted-green.md#OQ-TG1) and [`OQ-TG2`](./per-check-targeted-green.md#OQ-TG2), and surfaces a read fault on unreadable `check-watermarks.json`; proved by `TestCheckScopedPerCheckOverlapAndExemptions`.
  - **c3:** `redcap.Hold` populates `OverlappingChecks`, `OverlappingPaths`, and `FixerItems`, `redCapHold.current` lifts the hold as soon as every check in `OverlappingChecks` turns `"green"` (even while unrelated checks remain red) or `red_cap.enabled` is turned off, and `tillr-view waiting` / `tillr drain why` display the check IDs, intersecting paths, and active fixer(s); proved by `TestRedCapHoldLiftsWhenOverlappingChecksTurnGreen` and `TestWaitingRedCap`.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, `just format`, and `just pack-sync` pass.

### Task tg4: Reorder trunk fixer verification to targeted-first, fail-fast two-phase execution

Implement [`D-TG5`](./per-check-targeted-green.md#41-targeted-first-fail-fast-fixer-gate-order-d-tg5) in [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) and [`tools/tillr-drain/fixer/fixer_gate.go`](../../tools/tillr-drain/fixer/fixer_gate.go) (with any pure ordering helper placed in `tools/tillr-drain/fixer/` to obey `TestArchitecture`). Reorder trunk fixer candidate verification into two sequential phases: Phase 1 sorts the fixer's named checks `ids` from most specific to broadest (leaf failing unit selectors first, then narrow named checks, then broader declaration checks, breaking ties toward the check that failed on the immediately preceding attempt) and stops immediately on the first `Fail` (writing the failing `gate.verdict` with its log reference and returning `RefusalGate`) or first `Unavailable` (recording `gateFault`); Phase 2 runs the ordinary pre-merge gate (`tier: "fast"`, scoped to changed paths) only after every check in Phase 1 passes, returning `RefusalGate` noting Phase 1 passed if Phase 2 fails. Preserve existing direct ordinary-gate behavior when `len(ids) == 0`, and never run unrelated heavy checks during fixer verification.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./fixer ./drain -run 'TestSortFixerChecks|TestSettleFixerGate' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** A pure ordering helper in `tools/tillr-drain/fixer/` sorts fixer check IDs narrowest-first (leaf unit selectors before narrow named checks before broad declaration checks) with tie-breaking toward the immediately preceding attempt's failing check; proved by `TestSortFixerChecksSpecificityAndPriorFailure`.
  - **c2:** Trunk fixer verification runs Phase 1 targeted checks before Phase 2 ordinary pre-merge gate, stops on the first `Fail` (skipping remaining Phase 1 checks and Phase 2 and returning `RefusalGate` with the failing check's log reference) and on the first `Unavailable` (recording `gateFault`); proved by `TestSettleFixerGateTargetedFirstAndFailFast`.
  - **c3:** When all Phase 1 checks pass, Phase 2 runs the ordinary pre-merge gate to emit the binding `gate.verdict` (noting Phase 1 passed if Phase 2 fails), `len(ids) == 0` skips Phase 1 directly to Phase 2, and unrelated heavy checks never execute; proved by `TestSettleFixerGatePhaseTwoAndEmptyIDs`.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, `just format`, and `just pack-sync` pass.

### Task tg5: Add language-agnostic fail-fast runner hint protocol and opt `tillr-gate shards` in

Implement [`D-TG6`](./per-check-targeted-green.md#42-language-agnostic-fail-fast-runner-hint-protocol-d-tg6) across [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go) (and `ProcessSteps.fixerCheck` / `JudgeRequired` env propagation) and [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) (`env.go`, `runner.go`, `cli.go`). During fixer verification, export `TILLR_GATE_FAIL_FAST=1` and, when non-empty opaque `failing_units` exist in `check-watermarks.json` (or `drain.fixer-logs`), write them as a JSON string array in the run's scratch directory and export its absolute path via `TILLR_GATE_PRIORITY_UNITS` (leaving both unset outside fixer verification and leaving `TILLR_GATE_PRIORITY_UNITS` unset when empty). Opt [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) into reading `TILLR_GATE_PRIORITY_UNITS` to schedule previously failing packages/tests at the front of shard 0 and reading `TILLR_GATE_FAIL_FAST=1` to cancel sibling shards on the first failing shard while returning the normal failing exit code. Preserve graceful fallback for check commands that ignore both variables.

- **After:** tg1, tg4
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'TestFixerCheckExportsFailFastAndPriorityUnits' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-gate test ./shards -run 'TestShardsPriorityUnits|TestShardsFailFast'`
- **Criteria:**
  - **c1:** `ProcessSteps.fixerCheck` exports `TILLR_GATE_FAIL_FAST=1` during fixer verification (never outside it) and writes opaque `failing_units` from `check-watermarks.json` / `drain.fixer-logs` to a JSON array file in the run's scratch dir exported as `TILLR_GATE_PRIORITY_UNITS` (omitting the variable when empty), with zero language-specific parsing in tillr core; proved by `TestFixerCheckExportsFailFastAndPriorityUnits`.
  - **c2:** [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) reads `TILLR_GATE_PRIORITY_UNITS` to place matching units at the front of shard 0 and ignores missing/unmatched entries gracefully without error; proved by `TestShardsPriorityUnitsFrontOfShardZero`.
  - **c3:** [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) reads `TILLR_GATE_FAIL_FAST=1` to cancel remaining sibling shards as soon as any shard fails and returns its normal failing exit code, while leaving behavior unchanged when unset; proved by `TestShardsFailFastCancelsSiblings`.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, `just format`, and `just pack-sync` pass.

### Task tg6: Add per-check lag details and optional `red_cap` advisory to `trunk-proof-lag.toml`

Implement the watch-rule visibility part of [`D-TG7`](./per-check-targeted-green.md#5-clean-graduation-path-and-global-green-summary-d-tg7) and the optional per-check advisory governed by [`OQ-TG4`](./per-check-targeted-green.md#OQ-TG4) in [`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) and `tools/tillr-watch/`. Emit per-check lag details alongside global `refs/tillr/green` lag so alerts name the lagging check(s) instead of implying the entire repository is unproved, and add or omit the per-check `red_cap` advisory (when one check stays red past 30 minutes or 5 overlapping landings while `red_cap.enabled` is false) according to the owner's ruling on [`OQ-TG4`](./per-check-targeted-green.md#OQ-TG4).

- **After:** tg1, tg2
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/per-check-targeted-green.md#OQ-TG4`](./per-check-targeted-green.md#OQ-TG4) — decides whether `red_cap` stays strictly a manual `gate-policy.json` switch or also adds a per-check `tillr-watch` advisory when one check stays red past 30 minutes or 5 overlapping landings
- **Verify:** `go -C tools/tillr-watch test ./... -run 'TestTrunkProofLag|TestRules'`
- **Criteria:**
  - **c1:** [`tools/tillr-watch/rules/trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml) surfaces per-check lag details alongside global `refs/tillr/green` lag so alerts name the specific lagging check(s); proved by targeted rule tests in `tools/tillr-watch`.
  - **c2:** Per-check `red_cap` advisory behavior matches the owner's ruling on [`OQ-TG4`](./per-check-targeted-green.md#OQ-TG4) without turning `red_cap.enabled` on automatically; proved by targeted rule tests in `tools/tillr-watch`.
  - **c3:** `just format` and `just pack-sync` pass.
