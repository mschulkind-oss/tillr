---
title: "Declare tillr-watch build edge for tillr-run/run in go-test-edges.json - implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-run-watch-build-edge.md
summary: "Built on main: rwbe1 added github.com/mschulkind-oss/tillr-watch to builds and scoped build_tests for TestTriageExecRecordTriageWritesToRelativeStore, plus narrowed Landlock policy coverage; zero build work remains."
---

# Declare `tillr-watch` build edge for `tillr-run/run` in `go-test-edges.json` - implementation plan

**Design:** [`tillr-run-watch-build-edge.md`](./tillr-run-watch-build-edge.md)
**Tree surveyed at:** `55537542cb5f` (2026-12-10)

All decisions ([`D-RWBE1`](./tillr-run-watch-build-edge.md#D-RWBE1)–[`D-RWBE3`](./tillr-run-watch-build-edge.md#D-RWBE3)) are designer's decisions (synthesized from the filed request and settled edge-declaration rules in [`gate-test-caching.md`](../reference/gate-test-caching.md)), which the owner may overturn. Task `rwbe1` is complete, with zero remaining questions or implementation work. The edge landed in `0bf6a479`; the focused policy regression landed in `642a591a`.

## Ground truth on HEAD (`91e69daa9f899`)

- **`tools/tillr-run/run/triage_guard_test.go`** (`TestTriageExecRecordTriageWritesToRelativeStore`) runs `exec.Command("go", "build", "-C", filepath.Join("..", "..", "tillr-watch"), "-o", watchBin, ".")`.
- **`tools/gate/go-test-edges.json`** under `github.com/mschulkind-oss/tillr-run/run` declares `"github.com/mschulkind-oss/tillr-watch"` in `builds` and scopes it to the building test in `build_tests` (`0bf6a479`).
- **Trunk parity:** the declaration satisfies `TestGoEdgesParityHoldsForTheRepository` in [`tools/gate/go_edges_test.go`](../../tools/gate/go_edges_test.go).
- **Policy regression suite:** `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` verifies `ResolveLandlockEdgePaths` + `landlock.BuildPolicy` grants read-only access to `tools/tillr-watch` for the active test (`642a591a`).

## Map and traps

- **Alphabetical ordering and honesty checks:** Keep `builds` arrays and `build_tests` keys sorted alphabetically and verify with `tools/gate/repo-gate go-edges`, `go -C tools/gate test . -run '^TestGoEdgesParityHoldsForTheRepository$'`, and `go -C tools/tillr-gate test ./goaffected -run '^TestEdgesFileHonestAndEnvRead$'`.
- **Formatting and pack mirror:** Because the regression subtest edits [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go), run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task rwbe1: Add `tillr-watch` build edge for `tillr-run/run` in `go-test-edges.json` and add Landlock policy regression test — complete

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
