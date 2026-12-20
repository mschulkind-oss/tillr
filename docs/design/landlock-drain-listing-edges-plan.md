---
title: "Declare tools/tillr-roll/ in read_tests for drain-listing tests under Landlock - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-08
planning-actions: none
depends-on:
  - landlock-drain-listing-edges.md
summary: "Surveyed at commit fb29a880a1e8: single-commit build slice (ldle1) adding tools/tillr-roll/ read_tests entries for TestSelectionRules, TestOverBudgetPackageRunsTargetedTestsPreMerge, and TestDrainNameParity in tools/gate/go-test-edges.json plus Landlock policy regression tests, with zero open-question waits."
---

# Declare `tools/tillr-roll/` in `read_tests` for drain-listing tests under Landlock - implementation plan

**Design:** [`landlock-drain-listing-edges.md`](./landlock-drain-listing-edges.md)
**Tree surveyed at:** `fb29a880a1e8` (2026-12-08)

All decisions ([`D-LDLE1`](./landlock-drain-listing-edges.md#D-LDLE1)–[`D-LDLE3`](./landlock-drain-listing-edges.md#D-LDLE3)) are designer's decisions (synthesized from the filed request and settled Landlock edge rules in [`gate-test-caching.md`](../reference/gate-test-caching.md)), which the owner may overturn. Task `ldle1` waits on zero open questions.

## Ground truth on HEAD (`fb29a880a1e8`)

- **`tools/tillr-drain/go.mod`** declares `replace github.com/mschulkind-oss/tillr-roll => ../tillr-roll`.
- **`tools/gate/go-test-edges.json`** already lists `"tools/tillr-roll/"` in `reads` for both `github.com/mschulkind-oss/tillr-gate/goaffected` and `github.com/mschulkind-oss/tillr-gate/shards`, but omits:
  - `"TestOverBudgetPackageRunsTargetedTestsPreMerge"` and `"TestSelectionRules"` from `github.com/mschulkind-oss/tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]`; and
  - `"TestDrainNameParity"` from `github.com/mschulkind-oss/tillr-gate/shards` `read_tests["tools/tillr-roll/"]`.
- **Policy regression suite:** `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) already tests `ResolveLandlockEdgePaths` + `landlock.BuildPolicy` against the live `tools/gate/go-test-edges.json`.

## Map and traps

- **Alphabetical ordering and honesty checks:** Keep `read_tests` arrays sorted alphabetically and verify with `go -C tools/tillr-gate test ./goaffected -run '^TestEdgesFileHonestAndEnvRead$'` and `tools/gate/repo-gate go-edges`.
- **Formatting and pack mirror:** Because the regression test edits `tools/tillr-gate/shards/landlock_edges_test.go`, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task ldle1: Add `tools/tillr-roll/` `read_tests` entries for drain-listing tests and add Landlock policy regression tests

Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) to add `"TestOverBudgetPackageRunsTargetedTestsPreMerge"` and `"TestSelectionRules"` under `github.com/mschulkind-oss/tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]` and `"TestDrainNameParity"` under `github.com/mschulkind-oss/tillr-gate/shards` `read_tests["tools/tillr-roll/"]` ([Section 2.1](./landlock-drain-listing-edges.md#21-update-toolsgatego-test-edgesjson-d-ldle1), [`D-LDLE1`](./landlock-drain-listing-edges.md#D-LDLE1), [`D-LDLE2`](./landlock-drain-listing-edges.md#D-LDLE2)). Add regression subtests in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) verifying that narrowed Landlock policies for all three tests include `tools/tillr-roll` in `pol.ReadOnly` ([Section 2.2](./landlock-drain-listing-edges.md#22-preserve-landlock-narrowing-and-add-policy-regression-coverage-d-ldle2-d-ldle3), [`D-LDLE3`](./landlock-drain-listing-edges.md#D-LDLE3)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `tools/gate/repo-gate go-edges && go -C tools/tillr-gate test ./goaffected -run '^(TestEdgesFileHonestAndEnvRead|TestSelectionRules|TestOverBudgetPackageRunsTargetedTestsPreMerge)$' && go -C tools/tillr-gate test ./shards -run '^(TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards|TestDrainNameParity)$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) lists `"TestOverBudgetPackageRunsTargetedTestsPreMerge"` and `"TestSelectionRules"` under `github.com/mschulkind-oss/tillr-gate/goaffected` `read_tests["tools/tillr-roll/"]`, and `"TestDrainNameParity"` under `github.com/mschulkind-oss/tillr-gate/shards` `read_tests["tools/tillr-roll/"]`, without removing `read_tests` scoping or widening unrelated edges.
  - **c2:** [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) asserts that narrowed Landlock policies for `TestSelectionRules`, `TestOverBudgetPackageRunsTargetedTestsPreMerge`, and `TestDrainNameParity` each include `tools/tillr-roll` in `pol.ReadOnly`.
  - **c3:** `tools/gate/repo-gate go-edges`, `TestEdgesFileHonestAndEnvRead`, `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards`, `TestSelectionRules`, `TestOverBudgetPackageRunsTargetedTestsPreMerge`, `TestDrainNameParity`, `just format`, and `just pack-sync` all pass cleanly.
