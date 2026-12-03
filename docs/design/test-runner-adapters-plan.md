---
title: "Implementation plan: test runner adapters across tillr"
status: accepted
stage: DECIDED
stage-since: 2026-12-03
updated: 2026-12-03
planning-actions: none
tags:
  - tillr
  - tillr-gate
  - tillr-drain
  - tillr-item
  - adapters
  - testing
  - plan
summary: "Seven ordered build tasks (`tra1` through `tra7`) implementing `docs/design/test-runner-adapters.md` — wire contract and CLI (`tra1`), built-in `go-test` adapter (`tra2`), built-in `vitest` adapter (`tra3`), check-declaration migration (`tra4`), `tillr-drain` and `tillr-loop` structured-report integration (`tra5`), structured `test_selection` on items (`tra6`), and mechanical item `verify` plus verifier-less split closing checks (`tra7`) — all unheld under settled `OQ-TRA1`–`OQ-TRA3` Option A."
next: "Dispatch `tra1` through `tra7` in order (`tra1` -> `tra2` -> `tra3` -> `tra4` -> `tra5` -> `tra6` -> `tra7`)."
depends-on:
  - test-runner-adapters.md
  - landing-principles.md
  - ../reference/gate.md
  - ../reference/trunk-proof-per-test-flaky-judgment.md
vantage:
  status-chip: true
---

# Implementation plan: test runner adapters across tillr

**Design stamped at:** `9265d8650221617cc42f7f674d7f35e6bbe600dd`

**Status:** Companion implementation plan for [`test-runner-adapters.md`](./test-runner-adapters.md) ([Section 6](./test-runner-adapters.md#6-build-slices-smallest-useful-first)). All three open questions ([`OQ-TRA1`](./test-runner-adapters.md#OQ-TRA1), [`OQ-TRA2`](./test-runner-adapters.md#OQ-TRA2), and [`OQ-TRA3`](./test-runner-adapters.md#OQ-TRA3)) are settled on **Option A** in the parent design's [Decision Ledger](./test-runner-adapters.md#decision-ledger) (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions, owner may overturn), so every task carries `Waits on questions: none`.

> **In short.** Seven ordered build slices (`tra1` -> `tra2` -> `tra3` -> `tra4` -> `tra5` -> `tra6` -> `tra7`) introduce the `gate.adapter.*` (`record_version: 1`) contract and built-in `go-test` and `vitest` adapters inside `tillr-gate` before migrating `tools/gate/checks/*.json` (`D-GR32`), then switch `tillr-drain`, `tillr-loop`, and `tillr-item` onto structured `test_report_ref`, `tillr-gate test-run`, and persisted `test_selection`.

- **Start at:** [Tasks](#tasks) for the seven ordered build slices (`tra1`–`tra7`).
- **Reads with:** [`test-runner-adapters.md`](./test-runner-adapters.md), [landing principles](./landing-principles.md), [the gate reference](../reference/gate.md), and [trunk-proof per-test flaky judgment](../reference/trunk-proof-per-test-flaky-judgment.md).

---

## Tasks

### Task tra1: Adapter wire contract, checkfiles/settings resolution, and test-list/test-run CLI

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Creates:** tools/tillr-gate/contract/
- **Verify:** `go -C tools/tillr test -timeout 60s ./settings && go -C tools/tillr-gate test -timeout 60s . -run 'TestCheckFiles|TestAdapter'`
- **Criteria:**
  - **c1:** Define the `gate.adapter.*` (`record_version: 1`) wire contract (`gate.adapter.list-request`/`list-result`, `gate.adapter.select-request`/`select-result`, `gate.adapter.run-request`/`run-result`, `gate.adapter.event`), exit codes `0`–`6` (`record.ExitOK` through `ExitStalled`), `TestID{adapter, suite, case, variant?}`, `FormatTestKey`, and `ParseTestKey` ([`D-TRA1`](./test-runner-adapters.md#D-TRA1), [`D-TRA2`](./test-runner-adapters.md#D-TRA2)), pinned with deterministic contract examples under `tools/tillr-gate/contract/`.
  - **c2:** Extend [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) with optional `"adapter"` (`name`, `config`) mutually exclusive with `"command"` (`R-TW-DR2`), extend [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) and [`tools/tillr-gate/memory.go`](../../tools/tillr-gate/memory.go) for `[gate.adapters.<name>]` resolution (worktree-relative path or `LookPath`, plus `.tillr.toml` and adapter `reads` in input fingerprints and `declaration_digest`), and extend `VerdictCheck` with optional `test_report_ref` and `failing_tests` (`[]TestID`).
  - **c3:** Implement the subprocess adapter runner (`list`, `select`, `run` with `--request`, `--output`, `--events`, check-private `scratch_dir`/`TMPDIR`, `GIT_CEILING_DIRECTORIES`, and `watchdog.go` integration), `tillr-gate test-list` and `tillr-gate test-run` CLI faces, and tests leaving [`tools/gate/checks/`](../../tools/gate/checks/) and [`tools/tillr-drain/`](../../tools/tillr-drain/) untouched; run `just format` and `just pack-sync`.

### Task tra2: Built-in go-test adapter in tillr-gate with Go contract examples

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** tra1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test -timeout 60s . ./shards ./goaffected -run 'TestGoTestAdapter|TestAdapter|TestShards|TestSelect'`
- **Criteria:**
  - **c1:** Implement `tillr-gate adapter go-test` ([`D-TRA4`](./test-runner-adapters.md#D-TRA4)) unifying [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/), [`tools/tillr-gate/goaffected/`](../../tools/tillr-gate/goaffected/), unsharded module checks (`go-test-tillr-cli`), and file-mode Go checks (`observatory-dev`, `format-test`, normalizing Go's synthetic package label to `suite: "file:<rel-path>"`).
  - **c2:** Implement AST-based `list` (`go/parser` for `Test*`, `Example*`, `Fuzz*`), `select` (`goaffected.SelectAffectedPackages`), and `run` supporting `all`/`include`/`exclude_tests` (via Go `-skip`), leaf subtest attribution, closed `failure_kind` mapping (`timeout`, `deadlock`, `sigquit`, `panic`, `assertion`, `setup`), `unattributed_errors` (`compile`, `suite_setup`), and `absent`/`skipped` outcomes.
  - **c3:** Add deterministic Go contract examples under `tools/tillr-gate/contract/` and unit/integration tests covering module, file-mode, and `go-affected` shapes with zero edits to [`tools/gate/checks/`](../../tools/gate/checks/) or [`tools/tillr-drain/`](../../tools/tillr-drain/); run `just format` and `just pack-sync`.

### Task tra3: Built-in vitest adapter in tillr-gate with fixture tests and contract examples

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** tra2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test -timeout 60s . -run 'TestVitestAdapter|TestAdapter'`
- **Criteria:**
  - **c1:** Implement `tillr-gate adapter vitest` ([`D-TRA4`](./test-runner-adapters.md#D-TRA4)) supporting `list` (`vitest list --json --config`), `select` (`vitest list --json --related`), and `run` (`vitest run --reporter=json --outputFile`), exiting `4` (`record.ExitExternal`) when `node_modules` or `vitest` is unavailable rather than convicting the candidate.
  - **c2:** Handle Vitest-specific runner semantics cleanly: escape regex metacharacters for `-t` targeted `mode: "include"`, drop non-requested sibling tests marked `"skipped"` by `-t` while reporting true `test.skip(...)` as `"skipped"` and missing targets as `"absent"`, isolate per-test `exclude_tests` inside multi-test `.test.tsx` files, and map transform/import/`beforeAll` breaks to `unattributed_errors` (`compile` vs. `suite_setup`).
  - **c3:** Add fixture tests and deterministic Vitest contract examples under `tools/tillr-gate/contract/` with zero edits to [`tools/gate/checks/`](../../tools/gate/checks/) or [`tools/tillr-drain/`](../../tools/tillr-drain/); run `just format` and `just pack-sync`.

### Task tra4: Migrate tools/gate/checks/ Go test checks and observatory-web onto adapters

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** tra3
- **Waits on questions:** none
- **Creates:** tools/gate/checks/observatory-web-typecheck.json, tools/gate/checks/observatory-web-affected.json
- **Verify:** `go -C tools/tillr-gate test -timeout 60s . ./goaffected -run 'TestCheckFiles|TestCheckDeclarationsCoverSelectionInputs'`
- **Criteria:**
  - **c1:** Confirm Slices 1–3 (`tra1`–`tra3`) are present on `refs/tillr/green` per [`D-GR32`](../reference/gate.md#D-GR32), then migrate [`tools/gate/checks/`](../../tools/gate/checks/) Go test checks (`go-test-*.json` including [`tools/gate/checks/go-test-tillr-cli.json`](../../tools/gate/checks/go-test-tillr-cli.json), [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json), [`tools/gate/checks/observatory-dev.json`](../../tools/gate/checks/observatory-dev.json), [`tools/gate/checks/format-test.json`](../../tools/gate/checks/format-test.json), and targeted Go test checks) onto `"adapter": {"name": "go-test"}`.
  - **c2:** Implementing [`OQ-TRA2`](./test-runner-adapters.md#OQ-TRA2) Option A, split [`tools/gate/checks/observatory-web.json`](../../tools/gate/checks/observatory-web.json) so `tools/gate/checks/observatory-web-typecheck.json` (`tsc --noEmit`) and change-scoped `tools/gate/checks/observatory-web-affected.json` (`"adapter": {"name": "vitest"}`, `"scope": "change"`) run in the pre-merge lane gate while full `observatory-web.json` (`"adapter": {"name": "vitest"}`, `"scope": "tree"`, `"tier": "heavy"`) stays in the after-merge trunk proof.
  - **c3:** Keep all non-test opaque `"command"` checks (`go-build.json`, `go-vet.json`, `format.json`, `documents.json`, etc.) untouched and verify check-declaration validation passes across [`tools/gate/checks/`](../../tools/gate/checks/).

### Task tra5: Switch tillr-drain and tillr-loop onto test_report_ref and tillr-gate test-run

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (new domain code belongs in `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** tra4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain ./heavyrun ./internal/gatespans ./internal/runhistory -run 'Test.*Refusal|Test.*Replay|Test.*Heavy|Test.*FixerGate'`
- **Criteria:**
  - **c1:** Update [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go), [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go), and [`tools/tillr-drain/internal/runhistory/refusal_cases.go`](../../tools/tillr-drain/internal/runhistory/refusal_cases.go) to read `VerdictCheck.test_report_ref` and `failing_tests` directly, deleting `fork-check: triage --` log scraping and validating consumer tests against `tools/tillr-gate/contract/` examples.
  - **c2:** Switch base-SHA replay and fixer gates in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go), [`tools/tillr-drain/drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go), [`tools/tillr-drain/fixer/fixer_gate.go`](../../tools/tillr-drain/fixer/fixer_gate.go), and [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) onto `tillr-gate test-run` (`mode: "include"`, `require_present: true`, `cache: false`), treating `absent`/`skipped` as `Unavailable` (`D-GR53`) across every adapted runner.
  - **c3:** Switch trunk proof attribution and culprit bisection in [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go), and [`tools/tillr-drain/heavyrun/heavy_attribution.go`](../../tools/tillr-drain/heavyrun/heavy_attribution.go) onto `test_report_ref` and `tillr-gate test-run`, deleting duplicate Go runner code; verify `TestArchitecture` passes and run `just format` and `just pack-sync`.

### Task tra6: Persist structured test_selection on items and match exact TestIDs

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (new domain code belongs in `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** tra5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./store && go -C tools/tillr-item test -timeout 60s ./... && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** Add a [`tools/tillr/store/`](../../tools/tillr/store/) migration and [`tools/tillr-item/`](../../tools/tillr-item/) support (`--test-selection`, `item.show`) to persist optional structured `test_selection` (`[]TestSelectionEntry{check_id, tests []TestID, prove_disabled}`) on items ([`D-TRA6`](./test-runner-adapters.md#D-TRA6)).
  - **c2:** Populate `test_selection` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) (`routeTrunkFixer`) and [`tools/tillr-drain/drain/flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go) (`sweepDisabledMarkers`), rendering exact `tillr-gate test-run` reproduction commands in worker briefs.
  - **c3:** Update `holdForOpenTestFix` in [`tools/tillr-drain/drain/test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go) and `linkMatchingOpenFixers` in [`tools/tillr-drain/drain/heavy_link.go`](../../tools/tillr-drain/drain/heavy_link.go) to match exact canonical `TestID`s against open items' `test_selection` instead of `.log` regexes and English prose; verify `TestArchitecture` passes and run `just format` and `just pack-sync`.

### Task tra7: Mechanical test_selection execution in verify and verifier-less split closing checks

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (new domain code belongs in `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** tra6
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain ./internal/splitclosing -run 'Test.*Verify|Test.*Split|Test.*Judge' && go -C tools/tillr-item test -timeout 60s ./item -run 'Test.*Split'`
- **Criteria:**
  - **c1:** Implementing [`OQ-TRA1`](./test-runner-adapters.md#OQ-TRA1) Option A, execute `item.test_selection` mechanically via `tillr-gate test-run` (`mode: "include"`, `require_present: true`, `cache: false`) in [`tools/tillr-drain/drain/settle_judge.go`](../../tools/tillr-drain/drain/settle_judge.go) and [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go): settle pure test-repair items mechanically with zero LLM `verify` turn, and on multi-criterion worded requests run attached `test_selection`s mechanically before `verify` (returning to `build` on failure and passing the frozen `gate.adapter.run-result` to `verify` on pass).
  - **c2:** Update [`tools/tillr-drain/internal/splitclosing/split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go) and [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go) so verifier-less / trunk-fixer split parts (`D-SP18`) and parent closing checks run their named `TestID` selections via `tillr-gate test-run` across any adapted runner without prose prompts.
  - **c3:** Verify `TestArchitecture` and targeted `tillr-drain` / `tillr-item` tests pass, and run `just format` and `just pack-sync`.
