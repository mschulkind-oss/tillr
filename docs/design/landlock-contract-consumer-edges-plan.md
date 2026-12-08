---
title: "Declare tools/tillr-roll/ in read_tests for TestSelectAffectedPackagesContractConsumers under Landlock — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-08
planning-actions: none
depends-on:
  - landlock-contract-consumer-edges.md
summary: "Surveyed at commit 1124b867c124: single-commit build slice (lcce1) adding tools/tillr-roll/ read_tests for TestSelectAffectedPackagesContractConsumers in tools/gate/go-test-edges.json plus a Landlock policy regression test, with zero open-question waits."
---

# Declare `tools/tillr-roll/` in `read_tests` for `TestSelectAffectedPackagesContractConsumers` under Landlock — implementation plan

**Design:** [`landlock-contract-consumer-edges.md`](./landlock-contract-consumer-edges.md)
**Tree surveyed at:** `1124b867c124` (2026-12-08)

All decisions ([`D-LCCE1`](./landlock-contract-consumer-edges.md#D-LCCE1)–[`D-LCCE3`](./landlock-contract-consumer-edges.md#D-LCCE3)) are designer's decisions (synthesized from the filed request and settled Landlock edge rules in [`gate-test-caching.md`](./gate-test-caching.md)), which the owner may overturn. Task `lcce1` waits on zero open questions.

## Ground truth on HEAD (`1124b867c124`)

- **`tools/tillr-gate/goaffected/selection_test.go` (`TestSelectAffectedPackagesContractConsumers`)** calls `SelectAffectedPackages` on `tools/tillr-item/contract/provides`, which invokes `readExpectedProviders` (`tools/tillr-gate/goaffected/select.go`) to read `contract/expects` across consumer modules including [`tools/tillr-roll/contract/expects`](../../tools/tillr-roll/contract/expects).
- **`tools/gate/go-test-edges.json`** under `github.com/mschulkind-oss/tillr-gate/goaffected` already lists `"tools/tillr-roll/"` in `reads` and already lists `"TestSelectAffectedPackagesContractConsumers"` in `read_tests` for `"tools/tillr-drain/"`, `"tools/tillr-item/"`, `"tools/tillr-loop/"`, and `"tools/tillr-view/"` (the latter three added in `16c01a4e`), but omits `"TestSelectAffectedPackagesContractConsumers"` from `read_tests["tools/tillr-roll/"]`.
- **Policy regression suite:** `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) already tests `ResolveLandlockEdgePaths` + `landlock.BuildPolicy` against the live `tools/gate/go-test-edges.json`.

## Map and traps

- **Alphabetical ordering and honesty checks:** Keep `read_tests` arrays sorted alphabetically and verify with `go -C tools/tillr-gate test ./goaffected -run '^TestEdgesFileHonestAndEnvRead$'` and `tools/gate/repo-gate go-edges`.
- **Formatting and pack mirror:** Because the regression test edits `tools/tillr-gate/shards/landlock_edges_test.go`, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task lcce1: Add `tools/tillr-roll/` `read_tests` entry for `TestSelectAffectedPackagesContractConsumers` and add Landlock policy regression test

Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) to add `"TestSelectAffectedPackagesContractConsumers"` under `github.com/mschulkind-oss/tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]` while keeping the already-present `"tools/tillr-drain/"`, `"tools/tillr-item/"`, `"tools/tillr-loop/"`, and `"tools/tillr-view/"` entries intact ([Section 2.1](./landlock-contract-consumer-edges.md#21-update-toolsgatego-test-edgesjson-d-lcce1), [`D-LCCE1`](./landlock-contract-consumer-edges.md#D-LCCE1), [`D-LCCE2`](./landlock-contract-consumer-edges.md#D-LCCE2)). Add a regression subtest in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) verifying that the narrowed Landlock policy for `TestSelectAffectedPackagesContractConsumers` includes `tools/tillr-drain`, `tools/tillr-item`, `tools/tillr-loop`, `tools/tillr-roll`, and `tools/tillr-view` in `pol.ReadOnly` ([Section 2.2](./landlock-contract-consumer-edges.md#22-preserve-landlock-narrowing-and-add-policy-regression-coverage-d-lcce2-d-lcce3), [`D-LCCE3`](./landlock-contract-consumer-edges.md#D-LCCE3)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `tools/gate/repo-gate go-edges && go -C tools/tillr-gate test ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestSelectAffectedPackagesContractConsumers)$' && go -C tools/tillr-gate test ./shards -run '^TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) lists `"TestSelectAffectedPackagesContractConsumers"` under `github.com/mschulkind-oss/tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]` alongside the already-present `"tools/tillr-drain/"`, `"tools/tillr-item/"`, `"tools/tillr-loop/"`, and `"tools/tillr-view/"` entries, without removing `read_tests` scoping or widening unrelated edges.
  - **c2:** [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) asserts that the narrowed Landlock policy for `TestSelectAffectedPackagesContractConsumers` includes `tools/tillr-drain`, `tools/tillr-item`, `tools/tillr-loop`, `tools/tillr-roll`, and `tools/tillr-view` in `pol.ReadOnly`.
  - **c3:** `tools/gate/repo-gate go-edges`, `TestEdgesFileHonestAndEnvRead`, `TestSelectAffectedPackagesContractConsumers`, `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards`, `just format`, and `just pack-sync` all pass cleanly.
