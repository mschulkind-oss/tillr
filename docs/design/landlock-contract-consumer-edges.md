---
title: "Declare tools/tillr-roll/ in read_tests for TestSelectAffectedPackagesContractConsumers under Landlock"
status: accepted
stage: DECIDED
stage-since: 2026-12-08
updated: 2026-12-08
tags:
  - tillr
  - gate
  - landlock
  - caching
  - design
summary: "Adds tools/tillr-roll/ to read_tests for TestSelectAffectedPackagesContractConsumers in github.com/mschulkind-oss/tillr-gate/goaffected in tools/gate/go-test-edges.json so narrowed go-affected --landlock runs grant read access to tools/tillr-roll/contract/expects alongside the already-declared tillr-drain, tillr-item, tillr-loop, and tillr-view consumer modules."
depends-on:
  - gate-test-caching.md
  - ../reference/operating-rulings.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Declare `tools/tillr-roll/` in `read_tests` for `TestSelectAffectedPackagesContractConsumers` under Landlock

**Status:** 2026-12-08. Decided; implementation has not started. [`D-LCCE1`](#D-LCCE1) through [`D-LCCE3`](#D-LCCE3) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request and standing Landlock edge declarations in [`gate-test-caching.md`](./gate-test-caching.md)), not owner rulings; the owner may overturn any of them. The single implementation task `lcce1` lives in [`landlock-contract-consumer-edges-plan.md`](./landlock-contract-consumer-edges-plan.md).

> **In short.** `TestSelectAffectedPackagesContractConsumers` calls `SelectAffectedPackages` on `tools/tillr-item/contract/provides`, which reads `contract/expects` across consumer modules — including `tools/tillr-roll/contract/expects` — to verify which consumers are selected and which are excluded. In `tools/gate/go-test-edges.json`, `github.com/mschulkind-oss/tillr-gate/goaffected` already lists `TestSelectAffectedPackagesContractConsumers` under `read_tests` for `tools/tillr-drain/`, `tools/tillr-item/`, `tools/tillr-loop/`, and `tools/tillr-view/`, but still omits `tools/tillr-roll/`. Adding `TestSelectAffectedPackagesContractConsumers` to `read_tests["tools/tillr-roll/"]` closes the remaining Landlock gap without weakening read isolation.

**Why it matters.** Under `go-affected --landlock` and sharded Landlock runs, a package `reads` entry is granted to a narrowed test shard only when at least one active test appears in `read_tests` for that path. When `TestSelectAffectedPackagesContractConsumers` runs in a shard without another test declaring `tools/tillr-roll/`, Landlock denies `readExpectedProviders` (`tools/tillr-gate/goaffected/select.go`) read access to `tools/tillr-roll/contract/expects` (`EACCES`), causing `readExpectedProviders` to treat `tools/tillr-roll/contract/expects` as unreadable rather than honestly inspecting it.

**The shape.** Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) to add `"TestSelectAffectedPackagesContractConsumers"` under `github.com/mschulkind-oss/tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]` while leaving the existing `tools/tillr-drain/`, `tools/tillr-item/`, `tools/tillr-loop/`, and `tools/tillr-view/` entries intact, paired with a Landlock policy regression assertion in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go).

**Cost.** Zero new binaries, zero store schema changes, zero widening of whole-package `reads`, and zero weakening of Landlock enforcement. Changes to `tools/tillr-roll/` will also select `TestSelectAffectedPackagesContractConsumers` when `go-affected` evaluates `read_tests`, matching the actual `contract/expects` read dependency.

**Start at [Section 2](#2-edge-declaration-and-regression-coverage)** — the exact `read_tests` addition and Landlock policy regression coverage.

**Needs your ruling:** None. Landlock edge declarations in `tools/gate/go-test-edges.json` are settled under [`gate-test-caching.md`](./gate-test-caching.md) ([`OQ-GC1`](./gate-test-caching.md#OQ-GC1) Option A, `gc4`), [`D-GR44`](../reference/gate.md#D-GR44), [`D-GR51`](../reference/gate.md#D-GR51), and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-LCCE1`](#D-LCCE1)–[`D-LCCE3`](#D-LCCE3) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./landlock-contract-consumer-edges-plan.md) (`lcce1` implementation slice), [Skipping test work whose result is proved unchanged](./gate-test-caching.md) (Landlock read sandboxing and `go-test-edges.json` contract), [Declare `tools/tillr-roll/` in `read_tests` for drain-listing tests under Landlock](./landlock-drain-listing-edges.md) (sibling `tools/tillr-roll/` Landlock edge fix), and [the gate reference](../reference/gate.md) (`D-GR44`, `D-GR51`).

---

## 1. Diagnosis

Verified on `1124b867c124` on 2026-12-08:

1. **`TestSelectAffectedPackagesContractConsumers` inspects consumer `contract/expects` files.** Defined in [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go), `TestSelectAffectedPackagesContractConsumers` calls `goaffected.SelectAffectedPackages` on `tools/tillr-item/contract/provides` and asserts that `tillr-view` and `tillr-loop` are selected while `tillr-roll` is not. Inside [`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go), `readExpectedProviders` opens `<root>/<mod>/contract/expects` for each candidate consumer module, including [`tools/tillr-roll/contract/expects`](../../tools/tillr-roll/contract/expects).
2. **Narrowed `--landlock` runs filter `reads` through `read_tests`.** Both [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) and [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go) (`ResolveLandlockEdgePaths`) inspect `edge.ReadTests[r]` whenever a package runs with a narrowed test set (`activeSet != nil`): if `r` has a `read_tests` entry and none of the active tests is listed, `r` is omitted from the Landlock policy's `ReadOnly` paths.
3. **Only `tools/tillr-roll/` still omits `TestSelectAffectedPackagesContractConsumers` on HEAD.** Commit `16c01a4e` already added `"TestSelectAffectedPackagesContractConsumers"` to `read_tests` for `"tools/tillr-item/"`, `"tools/tillr-loop/"`, and `"tools/tillr-view/"` alongside the earlier `"tools/tillr-drain/"` entry under `github.com/mschulkind-oss/tillr-gate/goaffected` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json). `"tools/tillr-roll/"` is already in `reads`, but `read_tests["tools/tillr-roll/"]` lists only `TestCheckDeclarationsCoverSelectionInputs` and `TestEdgesFileHonestAndEnvRead`, omitting `TestSelectAffectedPackagesContractConsumers`.

---

## 2. Edge declaration and regression coverage

### 2.1 Update `tools/gate/go-test-edges.json` (`D-LCCE1`)

Keep the existing `reads` entry (`"tools/tillr-roll/"` is already declared on `github.com/mschulkind-oss/tillr-gate/goaffected`) and keep the already-present `TestSelectAffectedPackagesContractConsumers` entries under `read_tests` for `"tools/tillr-drain/"`, `"tools/tillr-item/"`, `"tools/tillr-loop/"`, and `"tools/tillr-view/"`. Add `"TestSelectAffectedPackagesContractConsumers"` in alphabetical order under:

- `github.com/mschulkind-oss/tillr-gate/goaffected` → `read_tests["tools/tillr-roll/"]`

### 2.2 Preserve Landlock narrowing and add policy regression coverage (`D-LCCE2`, `D-LCCE3`)

- **Keep `read_tests` scoped (`D-LCCE2`).** Do not drop `read_tests["tools/tillr-roll/"]` to widen read access to every test in `goaffected`, and do not weaken Landlock policy construction to auto-grant undeclared sibling modules. Explicit `read_tests` declarations keep both Landlock least-privilege and narrowed `go-affected` selection honest ([`D-GR44`](../reference/gate.md#D-GR44), [`D-GR51`](../reference/gate.md#D-GR51)).
- **Regression test in `tools/tillr-gate/shards/landlock_edges_test.go` (`D-LCCE3`).** Extend `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) with a subtest asserting that resolving Landlock edge paths for `github.com/mschulkind-oss/tillr-gate/goaffected` narrowed to `["TestSelectAffectedPackagesContractConsumers"]` includes `tools/tillr-drain`, `tools/tillr-item`, `tools/tillr-loop`, `tools/tillr-roll`, and `tools/tillr-view` in `pol.ReadOnly`.

---

## 3. State ownership, invariants, and verification

- **Single source of truth:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) is the sole edge declaration read by both `tillr-gate go-affected` and `tillr-gate shards`.
- **Invariants:**
  - `TestEdgesFileHonestAndEnvRead` (`tools/tillr-gate/goaffected`) and `tools/gate/repo-gate go-edges` pass with zero findings.
  - Because `tools/tillr-gate/` test files are edited, `just format` and `just pack-sync` must run in the same commit so [`yolo-packs/tillr`](../../yolo-packs/tillr/) stays synced.
  - A narrowed run of `TestSelectAffectedPackagesContractConsumers` under `--landlock` grants read-only access to all five consumer modules (`tools/tillr-drain`, `tools/tillr-item`, `tools/tillr-loop`, `tools/tillr-roll`, and `tools/tillr-view`) and passes.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request and [`gate-test-caching.md`](./gate-test-caching.md) on 2026-12-08), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-LCCE1"></a>`D-LCCE1` | **Add `TestSelectAffectedPackagesContractConsumers` to `read_tests["tools/tillr-roll/"]` under `tillr-gate/goaffected`.** Add `"TestSelectAffectedPackagesContractConsumers"` in alphabetical order under `github.com/mschulkind-oss/tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]` in `tools/gate/go-test-edges.json`, leaving the already-present entries for `tools/tillr-drain/`, `tools/tillr-item/`, `tools/tillr-loop/`, and `tools/tillr-view/` intact. | Designer (from filed request), 2026-12-08 | Closes the one remaining undeclared consumer-module `contract/expects` read (`tools/tillr-roll/contract/expects`) after `16c01a4e` added `tillr-item`, `tillr-loop`, and `tillr-view`. |
| <a id="D-LCCE2"></a>`D-LCCE2` | **Preserve explicit per-test `read_tests` scoping rather than widening package-level reads or bypassing Landlock.** Keep `read_tests["tools/tillr-roll/"]` narrowed to the tests that actually read `tools/tillr-roll/`. | Designer (from filed request), 2026-12-08 | Preserves Landlock least-privilege sandboxing and narrowed selection accuracy settled in [`gate-test-caching.md`](./gate-test-caching.md) ([`OQ-GC1`](./gate-test-caching.md#OQ-GC1) Option A) and [`D-GR51`](../reference/gate.md#D-GR51). |
| <a id="D-LCCE3"></a>`D-LCCE3` | **Lock the narrowed Landlock policy for `TestSelectAffectedPackagesContractConsumers` with a policy-resolution regression test.** Assert `tools/tillr-drain`, `tools/tillr-item`, `tools/tillr-loop`, `tools/tillr-roll`, and `tools/tillr-view` appear in `pol.ReadOnly` in `tools/tillr-gate/shards/landlock_edges_test.go`. | Designer (from filed request), 2026-12-08 | Repository rule: every new or changed behavior carries a regression test in the same commit so future edits to `go-test-edges.json` cannot drop the edge silently. |
