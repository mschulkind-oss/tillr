---
title: "Declare tools/tillr-roll/ in read_tests for drain-listing tests under Landlock"
status: accepted
stage: BUILT
stage-since: 2026-12-08
updated: 2026-12-22
tags:
  - tillr
  - gate
  - landlock
  - caching
  - design
summary: "Declares tools/tillr-roll/ in read_tests for TestSelectionRules, TestOverBudgetPackageRunsTargetedTestsPreMerge (tillr-gate/goaffected), and TestDrainNameParity (tillr-gate/shards) in tools/gate/go-test-edges.json so narrowed go-affected --landlock runs grant read access to tools/tillr-drain's local replace target ../tillr-roll."
depends-on:
  - ../reference/gate-test-caching.md
  - ../reference/operating-rulings.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Declare `tools/tillr-roll/` in `read_tests` for drain-listing tests under Landlock

**Status:** 2026-12-08. Built by commit `ec8728fb55af06457030abbe051cc3e7d5c34e7b`: the three scoped `read_tests` entries and their narrowed-policy regression cases are present on trunk. [`D-LDLE1`](#D-LDLE1) through [`D-LDLE3`](#D-LDLE3) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request and standing Landlock edge declarations in [`gate-test-caching.md`](../reference/gate-test-caching.md)), not owner rulings; the owner may overturn any of them. The single implementation task `ldle1` was completed from [`landlock-drain-listing-edges-plan.md`](./landlock-drain-listing-edges-plan.md).

> **In short.** When `go-affected --landlock` runs narrowed tests that invoke `go list -json ./...` in `tools/tillr-drain`, Linux Landlock grants a `reads` entry only when the selected test appears in `read_tests` for that path. Adding `tools/tillr-roll/` to `read_tests` for `TestSelectionRules`, `TestOverBudgetPackageRunsTargetedTestsPreMerge`, and `TestDrainNameParity` closes the missing edge without weakening Landlock isolation.

**Why it matters.** When `tools/go-test-durations.json` changes, `go-affected --landlock` selects narrowed tests `TestSelectionRules` and `TestOverBudgetPackageRunsTargetedTestsPreMerge` in `github.com/mschulkind-oss/tillr-gate/goaffected`, and `TestDrainNameParity` in `github.com/mschulkind-oss/tillr-gate/shards`. All three invoke `go list -json ./...` inside `tools/tillr-drain`, whose [`go.mod`](../../tools/tillr-drain/go.mod) declares `replace github.com/mschulkind-oss/tillr-roll => ../tillr-roll`. Because `tools/tillr-roll/` is already in `reads` for both packages but omits those three test names from `read_tests["tools/tillr-roll/"]`, Landlock denies `go list` read access to `tools/tillr-roll/` (`EACCES`) and all three tests fail under `--landlock` while passing without it.

**The shape.** Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) to list `TestOverBudgetPackageRunsTargetedTestsPreMerge` and `TestSelectionRules` under `github.com/mschulkind-oss/tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]` and `TestDrainNameParity` under `github.com/mschulkind-oss/tillr-gate/shards` `read_tests["tools/tillr-roll/"]`, paired with regression assertions in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) verifying the resolved Landlock read-only policy for each narrowed test.

**Cost.** Zero new binaries, zero store schema changes, zero widening of whole-package `reads`, and zero weakening of Landlock enforcement. Changes to `tools/tillr-roll/` will now also select these three narrowed tests when `go-affected` evaluates `read_tests`, matching the actual `go list` dependency.

**Start at [Section 2](#2-edge-declaration-and-regression-coverage)** - the exact `read_tests` additions and policy regression tests.

**Needs your ruling:** None. Landlock edge declarations in `tools/gate/go-test-edges.json` are settled under [`gate-test-caching.md`](../reference/gate-test-caching.md) ([`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1) Option A, `gc4`), [`D-GR44`](../reference/gate.md#D-GR44), [`D-GR51`](../reference/gate.md#D-GR51), and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-LDLE1`](#D-LDLE1)–[`D-LDLE3`](#D-LDLE3) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./landlock-drain-listing-edges-plan.md) (`ldle1` implementation slice), [Skipping test work whose result is proved unchanged](../reference/gate-test-caching.md) (Landlock read sandboxing and `go-test-edges.json` contract), and [the gate reference](../reference/gate.md) (`D-GR44`, `D-GR51`).

---

## 1. Diagnosis

Verified on `fb29a880a1e8` on 2026-12-08:

1. **`tools/tillr-drain/go.mod` replaces `tillr-roll` locally.** [`tools/tillr-drain/go.mod`](../../tools/tillr-drain/go.mod) declares `replace github.com/mschulkind-oss/tillr-roll => ../tillr-roll` alongside `../tillr`, `../tillr-gate`, `../tillr-item`, `../tillr-run`, `../tillr-land`, and `../tillr-loop`. Any `go list -json ./...` executed in `tools/tillr-drain` therefore reads `tools/tillr-roll/`.
2. **Narrowed `--landlock` runs filter `reads` through `read_tests`.** Both [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) and [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go) (`ResolveLandlockEdgePaths`) inspect `edge.ReadTests[r]` whenever a package runs with a narrowed test set (`activeSet != nil`): if `r` has a `read_tests` entry and none of the active tests is listed, `r` is omitted from the Landlock policy's `ReadOnly` paths.
3. **Three drain-listing tests are omitted from `read_tests["tools/tillr-roll/"]`.** In [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json):
   - Under `github.com/mschulkind-oss/tillr-gate/goaffected`, `reads` already contains `"tools/tillr-roll/"`, but `read_tests["tools/tillr-roll/"]` lists only `TestCheckDeclarationsCoverSelectionInputs` and `TestEdgesFileHonestAndEnvRead` - omitting `TestOverBudgetPackageRunsTargetedTestsPreMerge` and `TestSelectionRules` (both defined in [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go)).
   - Under `github.com/mschulkind-oss/tillr-gate/shards`, `reads` already contains `"tools/tillr-roll/"`, but `read_tests["tools/tillr-roll/"]` lists only `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` and `TestShardsLandlockPolicyGrantsTillrViewForTillrBuilders` - omitting `TestDrainNameParity` (defined in [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go)).

---

## 2. Edge declaration and regression coverage

### 2.1 Update `tools/gate/go-test-edges.json` (`D-LDLE1`)

Keep the existing `reads` entries (`"tools/tillr-roll/"` is already declared on both packages) and add the three missing test names in alphabetical order:

1. Under `github.com/mschulkind-oss/tillr-gate/goaffected` → `read_tests["tools/tillr-roll/"]`, add:
   - `"TestOverBudgetPackageRunsTargetedTestsPreMerge"`
   - `"TestSelectionRules"`
2. Under `github.com/mschulkind-oss/tillr-gate/shards` → `read_tests["tools/tillr-roll/"]`, add:
   - `"TestDrainNameParity"`

### 2.2 Preserve Landlock narrowing and add policy regression coverage (`D-LDLE2`, `D-LDLE3`)

- **Keep `read_tests` scoped (`D-LDLE2`).** Do not drop `read_tests["tools/tillr-roll/"]` to widen read access to every test in `goaffected` or `shards`, and do not weaken Landlock policy construction to auto-grant undeclared sibling modules. Explicit `read_tests` declarations keep both Landlock least-privilege and narrowed `go-affected` selection honest ([`D-GR44`](../reference/gate.md#D-GR44), [`D-GR51`](../reference/gate.md#D-GR51)).
- **Regression test in `tools/tillr-gate/shards/landlock_edges_test.go` (`D-LDLE3`).** Extend `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` (or add a companion subtest in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go)) asserting that resolving Landlock edge paths for:
  - `github.com/mschulkind-oss/tillr-gate/goaffected` narrowed to `["TestSelectionRules"]`,
  - `github.com/mschulkind-oss/tillr-gate/goaffected` narrowed to `["TestOverBudgetPackageRunsTargetedTestsPreMerge"]`, and
  - `github.com/mschulkind-oss/tillr-gate/shards` narrowed to `["TestDrainNameParity"]`
  includes `tools/tillr-roll` in `pol.ReadOnly`.

---

## 3. State ownership, invariants, and verification

- **Single source of truth:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) is the sole edge declaration read by both `tillr-gate go-affected` and `tillr-gate shards`.
- **Invariants:**
  - `TestEdgesFileHonestAndEnvRead` (`tools/tillr-gate/goaffected`) and `tools/gate/repo-gate go-edges` pass with zero findings.
  - Because `tools/tillr-gate/` test files are edited, `just format` and `just pack-sync` must run in the same commit so [`yolo-packs/tillr`](../../yolo-packs/tillr/) stays synced.
  - Narrowed runs of all three tests under `--landlock` grant `tools/tillr-roll` read-only access and pass.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request and [`gate-test-caching.md`](../reference/gate-test-caching.md) on 2026-12-08), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-LDLE1"></a>`D-LDLE1` | **Add `tools/tillr-roll/` `read_tests` entries for all three drain-listing tests.** Add `TestOverBudgetPackageRunsTargetedTestsPreMerge` and `TestSelectionRules` under `tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]`, and `TestDrainNameParity` under `tillr-gate/shards` `read_tests["tools/tillr-roll/"]` in `tools/gate/go-test-edges.json`. | Designer (from filed request), 2026-12-08 | Directly satisfies `tools/tillr-drain/go.mod`'s `replace github.com/mschulkind-oss/tillr-roll => ../tillr-roll` read during `go list -json ./...` under `--landlock`. |
| <a id="D-LDLE2"></a>`D-LDLE2` | **Preserve explicit per-test `read_tests` scoping rather than widening package-level reads or bypassing Landlock.** Keep `read_tests["tools/tillr-roll/"]` narrowed to the tests that actually read `tools/tillr-roll/`. | Designer (from filed request), 2026-12-08 | Preserves Landlock least-privilege sandboxing and narrowed selection accuracy settled in [`gate-test-caching.md`](../reference/gate-test-caching.md) ([`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1) Option A) and [`D-GR51`](../reference/gate.md#D-GR51). |
| <a id="D-LDLE3"></a>`D-LDLE3` | **Lock the three narrowed Landlock policies with policy-resolution regression tests.** Assert `tools/tillr-roll` appears in `pol.ReadOnly` for each narrowed test in `tools/tillr-gate/shards/landlock_edges_test.go`. | Designer (from filed request), 2026-12-08 | Repository rule: every new or changed behavior carries a regression test in the same commit so future edits to `go-test-edges.json` cannot drop the edge silently. |
