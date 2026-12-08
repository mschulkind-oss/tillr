---
title: "Implementation plan: catching same-tool documentation and contract regressions in the pre-merge gate"
status: accepted
stage: BUILT
stage-since: 2026-12-08
updated: 2026-12-08
planning-actions: none
tags:
  - tillr
  - drain
  - gate
  - go-affected
  - testing
  - plan
summary: "Two ordered build tasks for fast-gate-same-tool-proof-misses.md under OQ-FGM1 Option A: wiring zero-build tillrdocs contract checks into pre-merge go-affected selection (fgm1, built in 0459d0c9) and moving the four fast tillr-drain contract tests into non-deferred root tools/tillr-drain (fgm2, built in a94590d0); both the design and this plan were stamped BUILT on 2026-12-08 against 3437486219ef."
depends-on:
  - fast-gate-same-tool-proof-misses.md
  - landing-principles.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Implementation plan: catching same-tool documentation and contract regressions in the pre-merge gate

**Design stamped at:** `24e38d93108efa151dff2d9f0984e77019da25ec`

**Status:** Built on `main` (completion audit 2026-12-08 against `3437486219ef`). Reconciled companion plan for [`fast-gate-same-tool-proof-misses.md`](./fast-gate-same-tool-proof-misses.md) ([`D-FGM2`](./fast-gate-same-tool-proof-misses.md#D-FGM2), designer's decision, owner may overturn). [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) settled on **Option A** in the parent design's [Decision Ledger](./fast-gate-same-tool-proof-misses.md#decision-ledger) (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); owner may overturn). Both tasks landed on `main`: `fgm1` in `0459d0c9` and `fgm2` in `a94590d0`.

> **In short.** Two ordered tasks (`fgm1` -> `fgm2`) split the `tillrdocs` static contract wiring from the `tillr-drain` contract-test promotion so neither slice mixes unrelated modules and both avoid concurrent edits to [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json). Under [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) Option A, both `fgm1` (`0459d0c9`) and `fgm2` (`a94590d0`) are built on `main`.

- **Start at:** [Tasks](#tasks) for the two ordered build slices and [Reconciliation record](#reconciliation-record) for the [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) Option A audit against `HEAD`.
- **Reads with:** [`fast-gate-same-tool-proof-misses.md`](./fast-gate-same-tool-proof-misses.md), [landing principles](./landing-principles.md), and [the gate reference](../reference/gate.md).

---

## Tasks

### Task fgm1: Wire zero-build tillrdocs contract checks into pre-merge selection

*(Landed in `0459d0c9`.)*

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./tillrdocs && go -C tools/tillr-gate test ./goaffected -run 'TestCheckDeclarationsCoverSelectionInputs|TestEdgesFileHonestAndEnvRead' && tools/gate/repo-gate go-edges`
- **Criteria:**
  - **c1:** Implementing [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) Option A, add zero-build `Test*` entrypoints in [`tools/tillr/tillrdocs/tillrdocs_test.go`](../../tools/tillr/tillrdocs/tillrdocs_test.go) for the `12` unwrapped static `Check*` functions in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go) (including `TestRunEnvironmentDocumented` and the static Markdown half of `CheckDesignerSessionSelectionDocumented` ahead of `BuildModule("tillr-run", ...)`, keeping binary builds isolated to `TestFacesHelpFixtureError`), register `"github.com/mschulkind-oss/tillr/tillrdocs"` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) with narrow `reads` and `read_tests`, and run `just format` and `just pack-sync`.
  - **c2:** Update [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json) (`reads`), [`tools/gate/checks/go-test-tillr-gate.json`](../../tools/gate/checks/go-test-tillr-gate.json) (`tools/tillr/go.mod`), [`tools/gate/checks/go-test-tillr.json`](../../tools/gate/checks/go-test-tillr.json) (`reads`), and [`tools/gate/checks/tillr-docs.json`](../../tools/gate/checks/tillr-docs.json) (`config/tillr/brief-template.md`) so `TestCheckDeclarationsCoverSelectionInputs`, `TestEdgesFileHonestAndEnvRead`, and `tools/gate/repo-gate go-edges` pass and Format 3 remembered heavy-tree verdicts cover every watched input without adding root `README.md`, `tools/dotmod/main_test.go`, or `yolo-packs/tillr/files/local/share/tillr/` to `go-affected.json`.
  - **c3:** Verify with `go run -C tools/tillr-gate . go-affected --select-only` and `go test -C tools/tillr ./tillrdocs` that touching `tools/tillr-run/run/exec.go` or `tools/tillr-run/README.md` selects `TestRunEnvironmentDocumented` before merge and completes in under `2 s` warm; `pack-sync` is clean.

Implementation notes for `fgm1`:

- Keep `CheckRollingEnabled` (`git ls-files -z`) scoped in `go-test-edges.json` to `.justfile`, `config/tillr/`, `tools/tillr-*/`, `yolo-packs/tillr/README.md`, `yolo-packs/tillr/skills/`, and `yolo-packs/tillr/tasks/` rather than root `README.md` or `yolo-packs/tillr/files/`, preserving `TestCheckDeclarationsCoverSelectionInputs` in [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go).
- Note against `HEAD` (2026-12-02): `tools/tillr/tillrdocs/` also contains `consumercontract.go` (`CheckConsumerContractStatic`, already wrapped in `consumercontract_test.go`) and `explicitstore.go` (`explicitstore_test.go`), so `tillrdocs.Main` runs `15` `Check*` functions while the unwrapped count in `tillrdocs.go` remains `12`; include `docs/reference/tillr-consumer-contract.md` in `read_tests` if wiring `CheckConsumerContractStatic` into `go-affected`.
- Because this task edits [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and [`tools/gate/checks/*.json`](../../tools/gate/checks/), `gate-adapters-test` and `change-checks-test` will run pre-merge outside the `9,000 ms` fast-tier budget ([`OQ-GR6`](../reference/gate.md#OQ-GR6)).

### Task fgm2: Move the four fast tillr-drain contract tests into non-deferred root tools/tillr-drain

*(Landed in `a94590d0`.)*

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (new domain code belongs in `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** fgm1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$|^TestAllDefinedHoldReasonsAreClassified$|^TestEveryReasonConstantHasAHoldRule$|^TestWhyEmptyStoreAndMissingStore$|^TestRecordedVerdictExampleREADME$' && go -C tools/tillr-gate test ./goaffected -run 'TestCheckDeclarationsCoverSelectionInputs|TestEdgesFileHonestAndEnvRead|TestDrainTestParity'`
- **Criteria:**
  - **c1:** Implementing [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) Option A, move `TestEveryReasonConstantHasAHoldRule`, `TestAllDefinedHoldReasonsAreClassified` (checking `docintake.LandingHolds` and `docintake.GeneralHolds` in `tools/tillr-drain/internal/docintake/` directly or via a read-only helper without adding a new domain `.go` file in `tools/tillr-drain/drain/`), `TestWhyEmptyStoreAndMissingStore`, and `TestRecordedVerdictExampleREADME` from `tools/tillr-drain/drain/` into root `tools/tillr-drain/` with updated relative paths (`./drain`, `./internal/*`, `.sibling-inputs/`, `../tillr-run/`), ensure every scanned `Reason*` constant across `tools/tillr-drain/drain/` and `tools/tillr-drain/internal/*` is classified or explicitly non-hold-scoped so `TestAllDefinedHoldReasonsAreClassified` passes, keep `TestArchitecture` green, and sync `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` with `just format` and `just pack-sync`.
  - **c2:** In the same commit, update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) so `TestRecordedVerdictExampleREADME` and `TestWhyEmptyStoreAndMissingStore` move cleanly out of `"github.com/mschulkind-oss/tillr-drain/drain"`'s `build_tests` (dropping `"github.com/mschulkind-oss/tillr-store"` there since no other `drain` test lists it, and removing `TestWhyEmptyStoreAndMissingStore` from `drain`'s `build_tests["github.com/mschulkind-oss/tillr-drain"]`) onto `"github.com/mschulkind-oss/tillr-drain"` with `"build_tests"` narrowing ([`D-GR51`](../reference/gate.md#D-GR51)) on `tillr-cli`, `tillr-store`, and `tillr-view` plus `"read_tests"` on `tools/tillr/examples/` and `tools/tillr-run/backends/`, `TestAllDefinedHoldReasonsAreClassified` and `TestEveryReasonConstantHasAHoldRule` join `"read_tests": {"tools/tillr-drain/": [...]}`, and `CheckDrainTestParity` ([`tools/tillr-drain/retired-tests.json`](../../tools/tillr-drain/retired-tests.json)), `TestEdgesFileHonestAndEnvRead`, and `TestCheckDeclarationsCoverSelectionInputs` all pass.
  - **c3:** Verify that `go test -C tools/tillr-drain .` and `go run -C tools/tillr-gate . go-affected --select-only` select and pass all four promoted tests on edits to `tools/tillr-drain/drain/definition.go`, `tools/tillr-drain/why.go`, and `tools/tillr/examples/recorded-verdict/README.md` while keeping `github.com/mschulkind-oss/tillr-drain/drain`'s remaining `~2,507` integration tests deferred to `go-test-tillr-drain`.

Implementation notes for `fgm2`:

- `landingHolds` and `generalHolds` now live in `tools/tillr-drain/internal/docintake/` (`docintake.LandingHolds` and `docintake.GeneralHolds`, bridged in [`tools/tillr-drain/drain/docintake_bridge.go`](../../tools/tillr-drain/drain/docintake_bridge.go)), so root `tools/tillr-drain` (same Go module) can import `github.com/mschulkind-oss/tillr-drain/internal/docintake` directly without touching `tools/tillr-drain/drain/definition.go`.
- Moving `Test*` functions from `tools/tillr-drain/drain/` to `tools/tillr-drain/` preserves module-wide `CheckDrainTestParity` (`tools/tillr-gate/goaffected/parity.go`), so `tools/tillr-drain/retired-tests.json` needs no entries. Update the `go test -run TestEveryReasonConstantHasAHoldRule ./drain` example in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) to `.` in the same commit.
- `After: fgm1` serializes edits to [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) so the two lanes never conflict on the shared edge file (`fgm1` landed in `0459d0c9`).
- Note against `HEAD` (`8c0bd2ac`, 2026-12-03): [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) currently disables `go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestEveryReasonConstantHasAHoldRule` (recorded on `f8603152` because `ReasonFilingRead = "filing-read"` in [`tools/tillr-drain/internal/amendment/filing_reader.go`](../../tools/tillr-drain/internal/amendment/filing_reader.go) lacked a row in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)). When moving `TestEveryReasonConstantHasAHoldRule` to root `tools/tillr-drain`, ensure `ReasonFilingRead` has its holdrule row if still missing and remove the stale `drain`-package selector from [`tools/gate/disabled-tests.json`](../../tools/gate/disabled-tests.json) if it is still present.

---

## Reconciliation record

- **2026-12-02 ([`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) Option A, `8c74bf50`):** [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) was pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) on Option A (designer's decision; owner may overturn). Auditing `HEAD` confirms neither `fgm1` nor `fgm2` has been built yet (only `CheckRollingEnabled` is wrapped in `tools/tillr/tillrdocs/tillrdocs_test.go`, `tillr/tillrdocs` is absent from `tools/gate/go-test-edges.json`, and all four `tillr-drain` contract tests still live in `tools/tillr-drain/drain/`), so no rework task is needed. Both `fgm1` and `fgm2` were narrowed to Option A, unheld (`Waits on questions: none`), updated for `docintake.LandingHolds`/`docintake.GeneralHolds` and `TestArchitecture` standing rules, and restamped to `5cbeb5089d3cd0534a2d549fa27280b302cc2801`.
- **2026-12-03 (grounding at `8c0bd2ac`, restamped after `6285d012`):** `fgm1` landed in `0459d0c9` (`tools/tillr/tillrdocs/tillrdocs_test.go`, `tools/gate/go-test-edges.json`, and `tools/gate/checks/{go-affected,go-test-tillr,tillr-docs}.json` all updated); `fgm2` remains unbuilt (all four contract tests still live in `tools/tillr-drain/drain/`, and `TestEveryReasonConstantHasAHoldRule` is currently listed in `tools/gate/disabled-tests.json` from `f8603152` over missing `ReasonFilingRead` in `holdrules.Rules`). Reconciled the parent design's status and Decision Ledger with `8c74bf50` and `0459d0c9`, marked `fgm1` landed, added the `disabled-tests.json`/`ReasonFilingRead` note to `fgm2`, and restamped the plan to `8acc70f8c73e619a2a0d6b703b4c9a97cc49a8cf`.
- **2026-12-08 (completion audit at `3437486219ef`, stamped `BUILT`):** `fgm2` landed in `a94590d0`. Verified against `3437486219ef`: `tools/tillr/tillrdocs/tillrdocs_test.go` (`TestRunEnvironmentDocumented`, `TestCheckRollingEnabled`) and `tools/gate/go-test-edges.json` (`github.com/mschulkind-oss/tillr/tillrdocs`) pass; all four `tillr-drain` contract tests (`TestAllDefinedHoldReasonsAreClassified` in `tools/tillr-drain/hold_classification_test.go`, `TestEveryReasonConstantHasAHoldRule` in `tools/tillr-drain/hold_rules_test.go`, `TestWhyEmptyStoreAndMissingStore` in `tools/tillr-drain/why_cli_test.go`, and `TestRecordedVerdictExampleREADME` in `tools/tillr-drain/recorded_verdict_example_test.go`) live in root `tools/tillr-drain/`, are absent from `tools/tillr-drain/drain/` and `tools/gate/disabled-tests.json`, are wired in `tools/gate/go-test-edges.json` under `github.com/mschulkind-oss/tillr-drain` with `tools/tillr-drain/README.md` updated to `.`, and pass alongside `TestArchitecture`, `TestCheckDeclarationsCoverSelectionInputs`, `TestEdgesFileHonestAndEnvRead`, and `TestDrainTestParity`. Corrected two stale symbol citations in the parent design (`checksFace` in `tools/tillr-gate/checks.go` and `TILLR_GATE_EDGE_INPUTS`), advanced both [`fast-gate-same-tool-proof-misses.md`](./fast-gate-same-tool-proof-misses.md) and this plan to `stage: BUILT`, and restamped to `24e38d93108efa151dff2d9f0984e77019da25ec`.
