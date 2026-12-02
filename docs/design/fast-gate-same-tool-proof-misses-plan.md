---
title: "Implementation plan: catching same-tool documentation and contract regressions in the pre-merge gate"
status: accepted
stage: DECIDED
stage-since: 2026-11-30
updated: 2026-12-02
planning-actions: none
tags:
  - tillr
  - drain
  - gate
  - go-affected
  - testing
  - plan
summary: "Stages two ordered build tasks for fast-gate-same-tool-proof-misses.md — wiring zero-build tillrdocs contract checks into pre-merge selection (fgm1) and promoting the four fast tillr-drain contract tests into pre-merge go-affected (fgm2) — both held on OQ-FGM1 until the owner selects Option A, B, C, D, or E."
next: "Rest on OQ-FGM1; when the owner rules, reconcile task scopes (or cancel both tasks under Option E) and re-stamp this plan."
depends-on:
  - fast-gate-same-tool-proof-misses.md
  - landing-principles.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Implementation plan: catching same-tool documentation and contract regressions in the pre-merge gate

**Design stamped at:** `5c5bab3881e7b8494540576c7855dea3034cfd41`

**Status:** Staged companion plan for [`fast-gate-same-tool-proof-misses.md`](./fast-gate-same-tool-proof-misses.md) ([`D-FGM2`](./fast-gate-same-tool-proof-misses.md#D-FGM2), designer's decision, owner may overturn). Both tasks rest on [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) so `item-design-design-fast-gate-same-tool-proof-misses` rests cleanly on `question-open` until the owner rules.

> **In short.** Two ordered tasks (`fgm1` -> `fgm2`) split the `tillrdocs` static contract wiring from the `tillr-drain` contract-test promotion so neither slice mixes unrelated modules and both avoid concurrent edits to [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json). Because [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) spans Option A (designer's lean) through Option E (no pre-merge change), both tasks wait on [`docs/design/fast-gate-same-tool-proof-misses.md#OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) before dispatching.

- **Start at:** [Tasks](#tasks) for the two staged slices and [Reconciliation after the owner rules](#reconciliation-after-the-owner-rules) for how each owner choice maps onto `fgm1` and `fgm2`.
- **Needs your ruling:** [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) in the parent design.
- **Reads with:** [`fast-gate-same-tool-proof-misses.md`](./fast-gate-same-tool-proof-misses.md), [landing principles](./landing-principles.md), and [the gate reference](../reference/gate.md).

---

## Tasks

### Task fgm1: Wire zero-build tillrdocs contract checks into pre-merge selection

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:**
  - [`docs/design/fast-gate-same-tool-proof-misses.md#OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) — chooses between `go-affected` `reads`/`read_tests` wiring (Options A and B), a standalone `tillr-docs-static.json` change check (Option C), or no pre-merge change (Option E, which cancels this task)
- **Criteria:**
  - **c1:** Under Options A or B of [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1), add zero-build `Test*` entrypoints in [`tools/tillr/tillrdocs/tillrdocs_test.go`](../../tools/tillr/tillrdocs/tillrdocs_test.go) for the `12` unwrapped static `Check*` functions in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go) (including `TestRunEnvironmentDocumented` and the static Markdown half of `CheckDesignerSessionSelectionDocumented` ahead of `BuildModule("tillr-run", ...)`, keeping binary builds isolated to `TestFacesHelpFixtureError`), and register `"github.com/mschulkind-oss/tillr/tillrdocs"` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) with narrow `reads` and `read_tests` (or, if [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) rules Option C, add `tools/gate/checks/tillr-docs-static.json` with `scope: "change", tier: "heavy"` running a zero-build `tillr-docs-check` mode).
  - **c2:** Update [`tools/gate/checks/go-affected.json`](../../tools/gate/checks/go-affected.json) (`reads`), [`tools/gate/checks/go-test-tillr-gate.json`](../../tools/gate/checks/go-test-tillr-gate.json) (`tools/tillr/go.mod`), [`tools/gate/checks/go-test-tillr.json`](../../tools/gate/checks/go-test-tillr.json) (`reads`), and [`tools/gate/checks/tillr-docs.json`](../../tools/gate/checks/tillr-docs.json) (`config/tillr/brief-template.md`) so `TestCheckDeclarationsCoverSelectionInputs`, `TestEdgesFileHonestAndEnvRead`, and `tools/gate/repo-gate go-edges` pass and Format 3 remembered heavy-tree verdicts cover every watched input without adding root `README.md`, `tools/dotmod/main_test.go`, or `yolo-packs/tillr/files/local/share/tillr/` to `go-affected.json`.
  - **c3:** Verify with `go run -C tools/tillr-gate . go-affected --select-only` and `go test -C tools/tillr ./tillrdocs` that touching `tools/tillr-run/run/exec.go` or `tools/tillr-run/README.md` selects `TestRunEnvironmentDocumented` before merge and completes in under `2 s` warm.

Implementation notes for `fgm1`:

- Keep `CheckRollingEnabled` (`git ls-files -z`) scoped in `go-test-edges.json` to `.justfile`, `config/tillr/`, `tools/tillr-*/`, `yolo-packs/tillr/README.md`, `yolo-packs/tillr/skills/`, and `yolo-packs/tillr/tasks/` rather than root `README.md` or `yolo-packs/tillr/files/`, preserving `TestCheckDeclarationsCoverSelectionInputs` in [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go).
- Note against `aed9e76b3d76` (2026-12-02): `tools/tillr/tillrdocs/` also gained `consumercontract.go` (`CheckConsumerContractStatic`, already wrapped in `consumercontract_test.go`) and `explicitstore.go` (`explicitstore_test.go`), so `tillrdocs.Main` now runs `15` `Check*` functions while the unwrapped count in `tillrdocs.go` remains `12`; include `docs/reference/tillr-consumer-contract.md` in `read_tests` if wiring `CheckConsumerContractStatic` into `go-affected`.
- Because this task edits [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and [`tools/gate/checks/*.json`](../../tools/gate/checks/), `gate-adapters-test` and `change-checks-test` will run pre-merge outside the `9,000 ms` fast-tier budget ([`OQ-GR6`](../reference/gate.md#OQ-GR6)).

### Task fgm2: Promote the four fast tillr-drain contract tests into pre-merge go-affected

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** fgm1
- **Waits on questions:**
  - [`docs/design/fast-gate-same-tool-proof-misses.md#OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) — chooses between moving the four contract tests to root `tools/tillr-drain` (Option A), adding a `DeferredPackagePreMergeTests` allowlist in `tools/tillr-gate/goaffected` (Option B), re-enabling broader `drain` suites (Option D), or keeping [`OQ-DFG1`](../reference/fast-gate-tillr-drain-options.md#OQ-DFG1) Option C unchanged (Option E, which cancels this task)
- **Criteria:**
  - **c1:** Under Option A of [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1), add a read-only `IsClassifiedHoldReason(name string) bool` helper in [`tools/tillr-drain/drain/definition.go`](../../tools/tillr-drain/drain/definition.go), ensure every scanned `Reason*` constant across `tools/tillr-drain/drain/` and `tools/tillr-drain/internal/*` is classified or explicitly non-hold-scoped so `TestAllDefinedHoldReasonsAreClassified` passes, move `TestEveryReasonConstantHasAHoldRule`, `TestAllDefinedHoldReasonsAreClassified`, `TestWhyEmptyStoreAndMissingStore`, and `TestRecordedVerdictExampleREADME` from `tools/tillr-drain/drain/` into root `tools/tillr-drain/` with updated relative paths (`./drain`, `./internal/*`, `.sibling-inputs/`, `../tillr-run/`), and sync `yolo-packs/tillr/files/local/share/tillr/tillr-drain/` (or implement the ruled Option B `DeferredPackagePreMergeTests` allowlist or Option D selection change).
  - **c2:** In the same commit, update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) and [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) so `TestRecordedVerdictExampleREADME` and `TestWhyEmptyStoreAndMissingStore` move cleanly out of `"github.com/mschulkind-oss/tillr-drain/drain"`'s `build_tests` (dropping `"github.com/mschulkind-oss/tillr-store"` there since no other `drain` test lists it, and removing `TestWhyEmptyStoreAndMissingStore` from `drain`'s `build_tests["github.com/mschulkind-oss/tillr-drain"]`) onto `"github.com/mschulkind-oss/tillr-drain"` with `"build_tests"` narrowing ([`D-GR51`](../reference/gate.md#D-GR51)) on `tillr-cli`, `tillr-store`, and `tillr-view` plus `"read_tests"` on `tools/tillr/examples/` and `tools/tillr-run/backends/`, `TestAllDefinedHoldReasonsAreClassified` and `TestEveryReasonConstantHasAHoldRule` join `"read_tests": {"tools/tillr-drain/": [...]}`, and `CheckDrainTestParity` ([`tools/tillr-drain/retired-tests.json`](../../tools/tillr-drain/retired-tests.json)), `TestEdgesFileHonestAndEnvRead`, and `TestCheckDeclarationsCoverSelectionInputs` all pass.
  - **c3:** Verify that `go test -C tools/tillr-drain .` and `go run -C tools/tillr-gate . go-affected --select-only` select and pass all four promoted tests on edits to `tools/tillr-drain/drain/definition.go`, `tools/tillr-drain/why.go`, and `tools/tillr/examples/recorded-verdict/README.md` while keeping `github.com/mschulkind-oss/tillr-drain/drain`'s remaining `~2,507` integration tests deferred to `go-test-tillr-drain`.

Implementation notes for `fgm2`:

- Moving `Test*` functions from `tools/tillr-drain/drain/` to `tools/tillr-drain/` preserves module-wide `CheckDrainTestParity` (`tools/tillr-gate/goaffected/parity.go`), so `tools/tillr-drain/retired-tests.json` needs no entries.
- `After: fgm1` serializes edits to [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) so the two lanes never conflict on the shared edge file.

---

## Reconciliation after the owner rules

| Ruling on [`OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) | Action on `fgm1` | Action on `fgm2` |
|---|---|---|
| **Option A** *(designer's lean)* | Unhold as written (`go-affected` `reads`/`read_tests` for `tillr/tillrdocs`) | Unhold as written (move `4` tests to root `tools/tillr-drain` + atomic `go-test-edges.json` move) |
| **Option B** | Unhold as written | Narrow `c1`–`c2` to `DeferredPackagePreMergeTests` in `tools/tillr-gate/goaffected/select.go` (no `tools/tillr-drain/` file moves) |
| **Option C** | Narrow `c1`–`c2` to standalone `tools/gate/checks/tillr-docs-static.json` (`scope: "change", tier: "heavy"`) | Follow the paired **A** or **B** choice |
| **Option D** | Pair with **A**/**C** or mark `Cancelled by ruling:` [`docs/design/fast-gate-same-tool-proof-misses.md#OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) if omitted | Rewrite `c1`–`c2` to un-defer `why_cli_test.go` or remove `tillr-drain/drain` from `DeferredProofPackages` and raise `fast-gate-slow.toml` if needed |
| **Option E** | Mark `Cancelled by ruling:` [`docs/design/fast-gate-same-tool-proof-misses.md#OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) — Option E keeps pre-merge selection unchanged | Mark `Cancelled by ruling:` [`docs/design/fast-gate-same-tool-proof-misses.md#OQ-FGM1`](./fast-gate-same-tool-proof-misses.md#OQ-FGM1) — Option E keeps pre-merge selection unchanged |
