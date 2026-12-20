---
title: "Declare tillr-watch build edge for tillr-run/run in go-test-edges.json - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-10
planning-actions: none
depends-on:
  - tillr-run-watch-build-edge.md
summary: "Surveyed at commit 55537542cb5f: single-commit build slice (rwbe1) adding github.com/mschulkind-oss/tillr-watch to builds and build_tests for TestTriageExecRecordTriageWritesToRelativeStore under github.com/mschulkind-oss/tillr-run/run in tools/gate/go-test-edges.json plus a Landlock policy regression subtest, with zero open-question waits."
---

# Declare `tillr-watch` build edge for `tillr-run/run` in `go-test-edges.json` - implementation plan

**Design:** [`tillr-run-watch-build-edge.md`](./tillr-run-watch-build-edge.md)
**Tree surveyed at:** `55537542cb5f` (2026-12-10)

All decisions ([`D-RWBE1`](./tillr-run-watch-build-edge.md#D-RWBE1)–[`D-RWBE3`](./tillr-run-watch-build-edge.md#D-RWBE3)) are designer's decisions (synthesized from the filed request and settled edge-declaration rules in [`gate-test-caching.md`](../reference/gate-test-caching.md)), which the owner may overturn. Task `rwbe1` waits on zero open questions.

## Ground truth on HEAD (`55537542cb5f`)

- **`tools/tillr-run/run/triage_guard_test.go`** (`TestTriageExecRecordTriageWritesToRelativeStore`) runs `exec.Command("go", "build", "-C", filepath.Join("..", "..", "tillr-watch"), "-o", watchBin, ".")`.
- **`tools/gate/go-test-edges.json`** under `github.com/mschulkind-oss/tillr-run/run` currently declares only `"github.com/mschulkind-oss/tillr-run"` in `builds` and `build_tests`, omitting `"github.com/mschulkind-oss/tillr-watch"`.
- **Trunk parity failure:** `TestGoEdgesParityHoldsForTheRepository` in [`tools/gate/go_edges_test.go`](../../tools/gate/go_edges_test.go) fails on `55537542cb5f` due to this missing build edge.
- **Policy regression suite:** `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) tests `ResolveLandlockEdgePaths` + `landlock.BuildPolicy` against the live `tools/gate/go-test-edges.json`.

## Map and traps

- **Alphabetical ordering and honesty checks:** Keep `builds` arrays and `build_tests` keys sorted alphabetically and verify with `tools/gate/repo-gate go-edges`, `go -C tools/gate test . -run '^TestGoEdgesParityHoldsForTheRepository$'`, and `go -C tools/tillr-gate test ./goaffected -run '^TestEdgesFileHonestAndEnvRead$'`.
- **Formatting and pack mirror:** Because the regression subtest edits [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go), run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task rwbe1: Add `tillr-watch` build edge for `tillr-run/run` in `go-test-edges.json` and add Landlock policy regression test

Update [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) under `github.com/mschulkind-oss/tillr-run/run` to add `"github.com/mschulkind-oss/tillr-watch"` to `builds` and `"github.com/mschulkind-oss/tillr-watch": ["TestTriageExecRecordTriageWritesToRelativeStore"]` to `build_tests` ([Section 2.1](./tillr-run-watch-build-edge.md#21-update-toolsgatego-test-edgesjson-d-rwbe1-d-rwbe2), [`D-RWBE1`](./tillr-run-watch-build-edge.md#D-RWBE1), [`D-RWBE2`](./tillr-run-watch-build-edge.md#D-RWBE2)). Add a regression subtest in `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` ([`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go)) asserting that resolving Landlock edge paths for `github.com/mschulkind-oss/tillr-run/run` narrowed to `["TestTriageExecRecordTriageWritesToRelativeStore"]` includes `tools/tillr-watch` in `pol.ReadOnly` ([Section 2.2](./tillr-run-watch-build-edge.md#22-add-landlock-policy-regression-coverage-d-rwbe3), [`D-RWBE3`](./tillr-run-watch-build-edge.md#D-RWBE3)). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `tools/gate/repo-gate go-edges && go -C tools/gate test . -run '^TestGoEdgesParityHoldsForTheRepository$' && go -C tools/tillr-gate test ./goaffected -run '^TestEdgesFileHonestAndEnvRead$' && go -C tools/tillr-gate test ./shards -run '^TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards$' && go -C tools/tillr-run test ./run -run '^TestTriageExecRecordTriageWritesToRelativeStore$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) under `github.com/mschulkind-oss/tillr-run/run` lists `"github.com/mschulkind-oss/tillr-watch"` in `builds` and `"github.com/mschulkind-oss/tillr-watch": ["TestTriageExecRecordTriageWritesToRelativeStore"]` in `build_tests`, without removing `build_tests` scoping or widening unrelated edges.
  - **c2:** `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) asserts that the narrowed Landlock policy for `github.com/mschulkind-oss/tillr-run/run` (`TestTriageExecRecordTriageWritesToRelativeStore`) includes `tools/tillr-watch` in `pol.ReadOnly`.
  - **c3:** `tools/gate/repo-gate go-edges`, `TestGoEdgesParityHoldsForTheRepository`, `TestEdgesFileHonestAndEnvRead`, `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards`, `TestTriageExecRecordTriageWritesToRelativeStore`, `just format`, `just pack-sync`, and `go run -C tools/tillr ./cmd/pack-sync-check` all pass cleanly.
