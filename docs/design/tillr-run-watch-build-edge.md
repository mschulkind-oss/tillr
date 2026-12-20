---
title: "Declare tillr-watch build edge for tillr-run/run in go-test-edges.json"
status: accepted
stage: DECIDED
stage-since: 2026-12-10
updated: 2026-12-10
tags:
  - tillr
  - gate
  - landlock
  - caching
  - design
summary: "Adds github.com/mschulkind-oss/tillr-watch to builds and build_tests (scoped to TestTriageExecRecordTriageWritesToRelativeStore) under github.com/mschulkind-oss/tillr-run/run in tools/gate/go-test-edges.json so go-edges parity passes and narrowed Landlock runs grant read access to tools/tillr-watch."
depends-on:
  - ../reference/gate-test-caching.md
  - ../reference/operating-rulings.md
  - ../reference/gate.md
vantage:
  status-chip: true
---

# Declare `tillr-watch` build edge for `tillr-run/run` in `go-test-edges.json`

**Status:** 2026-12-10. Decided; implementation has not started. [`D-RWBE1`](#D-RWBE1) through [`D-RWBE3`](#D-RWBE3) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request and standing edge-declaration rules in [`gate-test-caching.md`](../reference/gate-test-caching.md)), not owner rulings; the owner may overturn any of them. The single implementation task `rwbe1` lives in [`tillr-run-watch-build-edge-plan.md`](./tillr-run-watch-build-edge-plan.md).

> **In short.** `TestTriageExecRecordTriageWritesToRelativeStore` in [`tools/tillr-run/run/triage_guard_test.go`](../../tools/tillr-run/run/triage_guard_test.go) runs `go build -C ../../tillr-watch`, but `github.com/mschulkind-oss/tillr-run/run` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) declares only `github.com/mschulkind-oss/tillr-run` under `builds` and `build_tests`. Adding `github.com/mschulkind-oss/tillr-watch` to `builds` and scoping `build_tests["github.com/mschulkind-oss/tillr-watch"]` to `TestTriageExecRecordTriageWritesToRelativeStore` restores `go-edges` parity on trunk and grants narrowed Landlock runs least-privilege read access to `tools/tillr-watch`.

**Why it matters.** `TestGoEdgesParityHoldsForTheRepository` in [`tools/gate/go_edges_test.go`](../../tools/gate/go_edges_test.go) (and `tools/gate/repo-gate go-edges`) fails on trunk because `tools/tillr-run/run/triage_guard_test.go` builds `github.com/mschulkind-oss/tillr-watch` without a matching entry in `tools/gate/go-test-edges.json`. Without the `builds` and `build_tests` edge, `go-affected` also misses `TestTriageExecRecordTriageWritesToRelativeStore` when `tools/tillr-watch` changes, and Landlocked narrowed runs cannot read `tools/tillr-watch`.

**The shape.** Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) under `github.com/mschulkind-oss/tillr-run/run` to add `"github.com/mschulkind-oss/tillr-watch"` to `builds` and `"github.com/mschulkind-oss/tillr-watch": ["TestTriageExecRecordTriageWritesToRelativeStore"]` to `build_tests`, paired with a regression subtest in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) verifying that resolving the Landlock policy for `github.com/mschulkind-oss/tillr-run/run` narrowed to `TestTriageExecRecordTriageWritesToRelativeStore` grants read-only access to `tools/tillr-watch`.

**Cost.** Zero new binaries, zero store schema changes, zero widening of Landlock access for unrelated tests in `tillr-run/run`, and zero weakening of `go-edges` parity checks.

**Start at [Section 2](#2-edge-declaration-and-regression-coverage)** - the exact `builds`/`build_tests` additions and policy regression test.

**Needs your ruling:** None. Explicit `builds` and `build_tests` declarations in `tools/gate/go-test-edges.json` are settled under [`gate-test-caching.md`](../reference/gate-test-caching.md) ([`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1) Option A, `gc4`), [`D-GR44`](../reference/gate.md#D-GR44), [`D-GR51`](../reference/gate.md#D-GR51), and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-RWBE1`](#D-RWBE1)–[`D-RWBE3`](#D-RWBE3) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./tillr-run-watch-build-edge-plan.md) (`rwbe1` implementation slice), [Skipping test work whose result is proved unchanged](../reference/gate-test-caching.md) (Landlock read sandboxing and `go-test-edges.json` contract), and [the gate reference](../reference/gate.md) (`D-GR44`, `D-GR51`).

---

## 1. Diagnosis

Verified on `55537542cb5f` on 2026-12-10:

1. **`TestTriageExecRecordTriageWritesToRelativeStore` builds `tillr-watch`.** In [`tools/tillr-run/run/triage_guard_test.go`](../../tools/tillr-run/run/triage_guard_test.go), `TestTriageExecRecordTriageWritesToRelativeStore` runs `exec.Command("go", "build", "-C", filepath.Join("..", "..", "tillr-watch"), "-o", watchBin, ".")`. No other test in `tools/tillr-run/run/` invokes `go build` on `tools/tillr-watch` (`rg -n 'go.*build|tillr-watch' tools/tillr-run/run/` returned only that `exec.Command` site).
2. **`tools/gate/go-test-edges.json` omits `tillr-watch` under `tillr-run/run`.** Under `github.com/mschulkind-oss/tillr-run/run` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), `builds` lists only `["github.com/mschulkind-oss/tillr-run"]` and `build_tests` maps only `"github.com/mschulkind-oss/tillr-run"`.
3. **Trunk parity check fails.** `TestGoEdgesParityHoldsForTheRepository` in [`tools/gate/go_edges_test.go`](../../tools/gate/go_edges_test.go) flags the undeclared build edge, leaving `go-test-gate` red on trunk.

---

## 2. Edge declaration and regression coverage

### 2.1 Update `tools/gate/go-test-edges.json` (`D-RWBE1`, `D-RWBE2`)

Under `github.com/mschulkind-oss/tillr-run/run` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), add in alphabetical order:

1. In `builds`:
   - `"github.com/mschulkind-oss/tillr-watch"` (after `"github.com/mschulkind-oss/tillr-run"`)
2. In `build_tests`:
   - `"github.com/mschulkind-oss/tillr-watch": ["TestTriageExecRecordTriageWritesToRelativeStore"]` (after `"github.com/mschulkind-oss/tillr-run"`)

Keep `build_tests` explicitly scoped to `TestTriageExecRecordTriageWritesToRelativeStore` rather than omitting `build_tests` for `github.com/mschulkind-oss/tillr-watch`, so narrowed `go-affected --landlock` runs grant `tools/tillr-watch` read access only when `TestTriageExecRecordTriageWritesToRelativeStore` is active and select only that test when `tools/tillr-watch` changes ([`D-GR44`](../reference/gate.md#D-GR44), [`D-GR51`](../reference/gate.md#D-GR51)).

### 2.2 Add Landlock policy regression coverage (`D-RWBE3`)

Extend `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) with a subtest asserting that resolving Landlock edge paths for `github.com/mschulkind-oss/tillr-run/run` narrowed to `["TestTriageExecRecordTriageWritesToRelativeStore"]` includes `tools/tillr-watch` in `pol.ReadOnly`.

---

## 3. State ownership, invariants, and verification

- **Single source of truth:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) is the sole edge declaration read by `tools/gate/repo-gate go-edges`, `tillr-gate go-affected`, and `tillr-gate shards`.
- **Invariants:**
  - `tools/gate/repo-gate go-edges` and `go -C tools/gate test . -run '^TestGoEdgesParityHoldsForTheRepository$'` pass with zero findings.
  - `go -C tools/tillr-gate test ./goaffected -run '^TestEdgesFileHonestAndEnvRead$'` passes with zero findings.
  - Because [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) is under `tools/tillr*`, `just format` and `just pack-sync` must run before committing so [`yolo-packs/tillr`](../../yolo-packs/tillr/) stays synced, verified by `go run -C tools/tillr ./cmd/pack-sync-check`.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed request and [`gate-test-caching.md`](../reference/gate-test-caching.md) on 2026-12-10), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-RWBE1"></a>`D-RWBE1` | **Declare `github.com/mschulkind-oss/tillr-watch` in `builds` for `github.com/mschulkind-oss/tillr-run/run`.** Add `"github.com/mschulkind-oss/tillr-watch"` alphabetically to `builds` in `tools/gate/go-test-edges.json`. | Designer (from filed request), 2026-12-10 | Directly matches `exec.Command("go", "build", "-C", filepath.Join("..", "..", "tillr-watch"), ...)` in `TestTriageExecRecordTriageWritesToRelativeStore` and restores `go-edges` parity on trunk. |
| <a id="D-RWBE2"></a>`D-RWBE2` | **Scope `build_tests["github.com/mschulkind-oss/tillr-watch"]` to `TestTriageExecRecordTriageWritesToRelativeStore`.** Declare the single building test in `build_tests` rather than widening the build edge to every test in `tillr-run/run`. | Designer (from filed request), 2026-12-10 | Preserves Landlock least-privilege sandboxing and narrowed `go-affected` selection accuracy settled in [`gate-test-caching.md`](../reference/gate-test-caching.md) ([`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1) Option A) and [`D-GR51`](../reference/gate.md#D-GR51). |
| <a id="D-RWBE3"></a>`D-RWBE3` | **Lock the narrowed Landlock policy with a policy-resolution regression test.** Add a subtest in `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` (`tools/tillr-gate/shards/landlock_edges_test.go`) asserting `tools/tillr-watch` is in `pol.ReadOnly` when `tillr-run/run` is narrowed to `TestTriageExecRecordTriageWritesToRelativeStore`. | Designer (from filed request), 2026-12-10 | Repository rule: every new or changed behavior carries a regression test in the same commit so future edits to `go-test-edges.json` cannot drop the edge silently. |
