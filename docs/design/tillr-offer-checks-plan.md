---
title: "Declared cheap checks answer a worker inside its offer call before candidate intake — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-07
planning-actions: none
depends-on:
  - tillr-offer-checks.md
summary: "Four-task implementation plan for tillr-offer-checks.md: och1 adds Option C offer-override schema support and OfferCheckItemCapMS validation to tillr-gate (building on --offer from 85cff693/7cf18b14); och2 wires RunOfferChecks, tillr-run offer-check, run.offer-check ingestion, and all harness hooks while deleting hardcoded format.json readers; och3 pins the end-to-end invariant in TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate; och4 declares drain-architecture.json, retires the build-seat brief prose reminder, and surfaces run.offer-check metrics in tillr-view."
vantage:
  status-chip: true
---

# Declared cheap checks answer a worker inside its offer call before candidate intake — implementation plan

**Design:** [`tillr-offer-checks.md`](./tillr-offer-checks.md)
**Design stamped at:** `af18ff0f36b1f1a47bcff1ab2a961b2948f4c976`
**Tree surveyed at:** `43f11292` (2026-12-05)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut, item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-OCH1`](./tillr-offer-checks.md#D-OCH1)–[`D-OCH4`](./tillr-offer-checks.md#D-OCH4) plus [`OQ-OCH1`](./tillr-offer-checks.md#OQ-OCH1) pruned as Option C under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)) translating [`tillr-offer-checks.md`](./tillr-offer-checks.md). Zero open questions remain in [`tillr-offer-checks.md`](./tillr-offer-checks.md#decision-ledger).

**Current tree state:** `tillr-gate checks --offer` and the fast-tier `isOfferCheck` baseline are already on `main` (`85cff693`, `7cf18b14`, in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) and [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go)). None of the Option C `"offer": true | false` schema override, `OfferCheckItemCapMS` validation, `tillr-run` hooks, `run.offer-check` event ingestion, end-to-end drain test, or `drain-architecture.json` declaration is built yet. Every task touching `tools/tillr-drain` obeys `TestArchitecture` (no new domain `.go` file in `drain/`, wrappers at most 10 lines, `struct Loop` field and mutex ceilings unchanged), and every task touching `tools/tillr*` runs `just format` and `just pack-sync` in the same commit. Under [`D-GR32`](../reference/gate.md#result-classification), Task `och1` lands standalone so `refs/tillr/green` proves `"offer"` schema support before Task `och4` adds `"offer": true` to a tracked check declaration.

## Tasks

### Task och1: Add Option C `"offer"` override field and `OfferCheckItemCapMS` cap to `tillr-gate`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test . -run 'TestChecksOffer|TestCheckFile|Offer' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go), [`tools/tillr-gate/registry.go`](../../tools/tillr-gate/registry.go), and [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) add optional `Offer *bool` (`"offer": true | false`) to `checkFile` and `Declaration`, define `OfferCheckItemCapMS = 10000`, and update `isOfferCheck` to implement [`OQ-OCH1`](./tillr-offer-checks.md#OQ-OCH1) Option C: return `*check.Offer` when explicitly set, else `check.Tier == "fast"`.
  - **c2:** `checkFile.validate()` in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) enforces that whenever `"offer": true` is set (whether `tier: "fast"` or `tier: "heavy"`), `budget_ms` is present, positive, and at most `OfferCheckItemCapMS` (`10000`), leaving `FastTierCapMS = 9000` in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) and [`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go) undisturbed.
  - **c3:** [`tools/tillr-gate/checkscope_test.go`](../../tools/tillr-gate/checkscope_test.go) and [`tools/tillr-gate/plan_test.go`](../../tools/tillr-gate/plan_test.go) add `TestChecksOfferSelectsAndCachesPassingTreeChecks` proving `--offer --scope-to-change` selects `tier: "fast"` checks by default, honors `"offer": false` opt-outs and `"offer": true` opt-ins on path-scoped `tier: "heavy"` checks, rejects `"offer": true` with missing or `> 10000` `budget_ms`, skips checks whose `reads` do not overlap `base..head`, and writes passing `scope: "tree"` fingerprints to `<git-common-dir>/tillr-gate/results/` so a subsequent `--fast-tree` gate call marks them `remembered`; no tracked file under [`tools/gate/checks/`](../../tools/gate/checks/) sets `"offer"` yet ([`D-GR32`](../reference/gate.md#result-classification)); `just format` and `just pack-sync` leave [`yolo-packs/tillr`](../../yolo-packs/tillr/) clean.

### Task och2: Wire `tillr-run` offer checks across all harnesses and ingest `run.offer-check` events

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** och1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./claude ./native ./run -run 'OfferCheck|Offer|Landing|Ending|Progress' && node --test tools/tillr-run/backends/pi/testdata/land.test.mjs && go -C tools/tillr-gate test . -run '^TestClassificationScanGoSites$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) and [`tools/tillr-run/main.go`](../../tools/tillr-run/main.go) implement `claude.RunOfferChecks` and CLI subcommand `tillr-run offer-check --cwd <worktree> --durable <scratch> --base <base> --head <head> [--call-id <id>]` ([`D-OCH1`](./tillr-offer-checks.md#D-OCH1), [`D-OCH2`](./tillr-offer-checks.md#D-OCH2)): after replay/open-call guards and clean-worktree/ancestor/wake preconditions, short-circuit repeated `HEAD` SHAs recorded in `landing-state.json`'s `offer_refused`, skip cleanly when neither `.tillr.toml` `[gate] checks_dir` nor default `tools/gate/checks/` exists, invoke `tillr-gate checks --offer --scope-to-change --base <base> --head <head> --worktree <cwd> --logs <dir>`, append `<run-scratch>/offer-checks.jsonl` and per-check logs under `<run-scratch>/offer-checks/<seq>/<id>.log` on `fail` or `unknown`, return bounded refusal text (`30,000` chars inline + log path + the fix-or-`obstacle(trunk)` moves) on `fail` (or on `unknown` when `base..head` edited `.tillr.toml` or `<checks_dir>/`), and pass other `unknown` outcomes through to `landing-offer.json` without convicting the commit ([Section 4.4](./tillr-offer-checks.md#44-could-not-judge-never-convicts-the-workers-commit)).
  - **c2:** [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go) (`PreToolUse` `deny` and `Stop` hook), [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go) (`isErr = true, parked = false`), [`tools/tillr-run/native/keep_going.go`](../../tools/tillr-run/native/keep_going.go), [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), and [`tools/tillr-run/backends/pi/keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts) invoke `RunOfferChecks` / `tillr-run offer-check` before writing `landing-offer.json` or settling `RESULT: done`, never run offer checks on `obstacle` or `no_change`, and delete hardcoded `unformattedPaths` / `UnformattedPaths` from [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), [`tools/tillr-run/backends/pi/keep-going.ts`](../../tools/tillr-run/backends/pi/keep-going.ts), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), and [`tools/tillr-run/native/keep_going.go`](../../tools/tillr-run/native/keep_going.go) ([Section 7.1](./tillr-offer-checks.md#71-what-this-deletes)).
  - **c3:** [`tools/tillr-run/run/schema.go`](../../tools/tillr-run/run/schema.go), [`tools/tillr-run/run/progress.go`](../../tools/tillr-run/run/progress.go), and [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) register `OfferCheckKind = "run.offer-check"` (`owner = "run"`), ingest complete JSONL lines from `<durableDir>/offer-checks.jsonl` via `workerRecords.observeOfferChecks` during periodic and final `sample` passes (initializing `offerCheckOffset` from existing `run.offer-check` `seq` events on resume for crash recovery, [`D-OCH3`](./tillr-offer-checks.md#D-OCH3)), and add unit tests in [`tools/tillr-run/claude/landing_test.go`](../../tools/tillr-run/claude/landing_test.go), [`tools/tillr-run/native/ending_test.go`](../../tools/tillr-run/native/ending_test.go), [`tools/tillr-run/run/progress_test.go`](../../tools/tillr-run/run/progress_test.go), and [`tools/tillr-run/backends/pi/testdata/land.test.mjs`](../../tools/tillr-run/backends/pi/testdata/land.test.mjs) covering `TestOfferCheckRefusalReturnsInSessionWithoutParking`, same-SHA `offer_refused`, `unknown` pass-through, and `run.offer-check` ingestion; `just format` and `just pack-sync` pass.

### Task och3: Add end-to-end drain test `TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** och2
- **Creates:** `tools/tillr-drain/drain/offer_check_test.go`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain -run '^TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate$' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Create `tools/tillr-drain/drain/offer_check_test.go` (`package drain`) implementing `TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate` ([`D-OCH4`](./tillr-offer-checks.md#D-OCH4), [Section 6.1](./tillr-offer-checks.md#61-named-integration-test-d-och4)) using `drainScriptedProvider` (modeled on [`tools/tillr-drain/drain/native_landing_call_test.go`](../../tools/tillr-drain/drain/native_landing_call_test.go)) against a temporary fixture repository declaring an `invariant-lint.json` offer check under its `[gate] checks_dir` that fails when `bad.txt` exists.
  - **c2:** Assert that Turn 1 (`C1` with `bad.txt`) fails `invariant-lint` inside `land` (`call-1`) with `landing-offer.json` absent and returns an `is_error: true` `tool_result` naming `invariant-lint` and `"forbidden import in internal/bad"` into Turn 2 of the **same process and `session_id`** (`RunsStarted == 1`), and that Turn 2 (`C2` replacing `bad.txt` with `good.txt`) passes `land` (`call-2`) without publishing in-lane registry evidence ([`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), parks, and lands on `main`.
  - **c3:** Assert that the drain loop's gate recorder sees `0` gate invocations for `C1` and `1` for `C2` (whose `gate.verdict` runs `invariant-lint` outside the worker lane and records `result == "pass"` / `memory == "passed"`, not `remembered`, honoring [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)), `.tillr/state.db` holds `0` `call.offered` / `gate.started` / `gate.verdict` events for `C1` and `0` `drain.refusal` events (`GateRefusals == 0`), and `.tillr/state.db` holds exactly `1` `run.offer-check` event with `head_sha == C1`, `call_id == "call-1"`, `result == "fail"`, and `failed_checks == ["invariant-lint"]`; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task och4: Declare `drain-architecture.json`, retire brief prose, and surface `run.offer-check` in `tillr-view`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** och1, och2, och3
- **Creates:** `tools/gate/checks/drain-architecture.json`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$|^TestRepoBrief' && go -C tools/tillr-view test . -run 'ItemProgress|OfferCheck' && go -C tools/gate test . -run 'GateBudget|TreeChecks' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Create `tools/gate/checks/drain-architecture.json` declaring `TestArchitecture` (`go -C tools/tillr-drain test . -run '^TestArchitecture$'`) with `"tier": "heavy"`, `"offer": true`, `"budget_ms": 3000`, `"timeout_ms": 30000`, and `"reads": ["tools/tillr-drain/"]` ([Section 3](./tillr-offer-checks.md#3-where-offer-checks-are-declared), [Section 7.3](./tillr-offer-checks.md#73-sequencing)) without disturbing `LimitMS = 9000` in [`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go).
  - **c2:** Retire the `build`-seat prose reminder to run `TestArchitecture` manually in [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) and update [`tools/tillr-drain/brief_architecture_test.go`](../../tools/tillr-drain/brief_architecture_test.go) to pin the `tools/gate/checks/drain-architecture.json` check declaration while preserving the remaining brief guards (`plan`/`verify` rules and repository-wide guard test assertions, [Section 7.1](./tillr-offer-checks.md#71-what-this-deletes)).
  - **c3:** [`tools/tillr-view/item_progress.go`](../../tools/tillr-view/item_progress.go) keeps `itemProgress.GateRefusals` scoped strictly to `drain.refusal` (`step = "gate"`) and surfaces `OfferCheckFailures` (and offer-check wall-clock telemetry from `run.offer-check` events) as a separate diagnostic figure with zero schema migration and `0` default on existing stores ([Section 5.2](./tillr-offer-checks.md#52-the-offer-checksjsonl-scratch-record-and-runoffer-check-store-event-d-och3)), covered by unit tests in `tools/tillr-view`; `just format` and `just pack-sync` pass.
