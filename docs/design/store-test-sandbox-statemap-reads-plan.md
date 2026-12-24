---
title: "Grant scoped tools/statemap reads to drain-building tillr-store test shards - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-24
planning-actions: none
depends-on:
  - store-test-sandbox-statemap-reads.md
summary: "Single-slice implementation plan (sts1) on 956aba6b1720ba2a945c3add9f3f064a1f36eeeb: add tools/statemap/ to reads and read_tests (scoped to the six drain-building tests) for github.com/mschulkind-oss/tillr-store in tools/gate/go-test-edges.json, add a source-named Landlock policy regression in tools/tillr-gate/shards/landlock_edges_test.go asserting tools/statemap read access and no repository-root grant, sync the tillr-gate pack mirror, and verify gate/policy tests plus live Landlock store test execution."
---

# Implementation plan: grant scoped `tools/statemap/` reads to drain-building `tillr-store` test shards

**Design:** [`store-test-sandbox-statemap-reads.md`](./store-test-sandbox-statemap-reads.md)
**Tree surveyed at:** `956aba6b1720ba2a945c3add9f3f064a1f36eeeb` (2026-12-24)

Decisions [`D-STS1`](./store-test-sandbox-statemap-reads.md#D-STS1)–[`D-STS3`](./store-test-sandbox-statemap-reads.md#D-STS3) are designer's decisions (synthesized from the filed request), which the owner may overturn.

## Ground truth at `956aba6b1720ba2a945c3add9f3f064a1f36eeeb`

- [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) under `"github.com/mschulkind-oss/tillr-store"` already declares `"github.com/mschulkind-oss/tillr-drain"` in `builds` and lists six tests in `build_tests["github.com/mschulkind-oss/tillr-drain"]` (`TestAnOldCoreOnlyStoreStillOpensAndDrains`, `TestDefinitionLegacyDefault`, `TestInitAloneSupportsEveryReadFace`, `TestInitSchemaMatchesEveryOwner`, `TestInitSchemaMatchesEveryOwnerAndTheLoop`, `TestLoopRefusesUnsupportedRuntimeBeforeStartup`), while `reads` contains only `["config/tillr/charters/"]` and omits `"tools/statemap/"`.
- [`tools/tillr-drain/go.mod`](../../tools/tillr-drain/go.mod) replaces `github.com/mschulkind-oss/tillr/tools/statemap` with `../statemap`, and [`tools/tillr-drain/internal/domainpolicy/verified.go`](../../tools/tillr-drain/internal/domainpolicy/verified.go) imports `github.com/mschulkind-oss/tillr/tools/statemap/spec` (containing [`tools/statemap/spec/model.go`](../../tools/statemap/spec/model.go)).
- [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go) excludes standalone `tools/statemap` from `DiscoverTillrModules`, and `LoadTillrGraph` drops packages whose `ownerMod` is not in `modules` (`if ownerMod == "" { continue }`), so `ResolveLandlockEdgePaths` and `SelfBuildPaths` cannot derive `tools/statemap` source dirs from `graph.PkgInfo`.
- [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go) (`BuildPolicy`) grants only `go.mod` and `go.sum` (plus ancestor dir listing) across `ReplaceGraph`, leaving `tools/statemap` sources denied unless explicitly declared in `ReadPaths`.
- [`tools/gate/checks/go-test-tillr-store.json`](../../tools/gate/checks/go-test-tillr-store.json) already lists `"tools/statemap/"` in its outer check `reads` and runs `CGO_ENABLED=0 go run -C tools/tillr-gate . shards tools/tillr-store -k 6 --cache --timeout 0 --shared-verdicts --landlock`.
- [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) already establishes the `tools/statemap/` scoped-read regression pattern on `github.com/mschulkind-oss/tillr/statemachine` inside `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` (`wantRO` for `TestStatemapSQLRetryAndEscalation`, `denyRO` for `TestDeclaredValidation`).

## Map and traps

- **Preserve strict `read_tests` scoping and exact parity with `build_tests`:** Keep `"tools/statemap/"` in both `reads` and `read_tests` under `"github.com/mschulkind-oss/tillr-store"`, with the exact six test names already in `build_tests["github.com/mschulkind-oss/tillr-drain"]`. `LoadEdges` ([`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)), `loadGoTestEdges` ([`tools/gate/go_edges.go`](../../tools/gate/go_edges.go)), and `TestEdgesFileHonestAndEnvRead` ([`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go)) validate that every `read_tests` key appears in `reads` and every test name exists in `tools/tillr-store/*_test.go`.
- **Keep `CheckCachedWorkerRefusal` (`D-ER9`) in mind inside a lane worker:** Inside a lane worker where `TILLR_RUN_ID` is set, invoking `go run -C tools/tillr-gate . shards tools/tillr-store --cache --landlock` directly is refused by `CheckCachedWorkerRefusal` ([`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)) on repository modules. Do not bypass `D-ER9` on repository modules; instead verify live Landlock enforcement of a drain-building store test inside the test/verification step by building the policy JSON via `landlock.BuildPolicy` + `landlock.WritePolicy` and executing `go -C tools/tillr-store test -exec "<tillr-gate> landlock-exec"` with a fresh empty `TILLR_TESTBIN_CACHE_DIR` (or run `go-test-tillr-store` outside a `TILLR_RUN_ID` worker / in the landing gate, which strips `TILLR_RUN_ID` via `StrippedOuterEnv`).
- **Avoid warm binary-cache false positives:** `tools/tillr-store`'s `utilityBinary` / `ownerFixtureBinary` helpers reuse `TILLR_TESTBIN_CACHE_DIR` when already populated. When verifying that `open .../tools/statemap/spec/model.go: permission denied` is eliminated under Landlock, use a fresh empty temporary `TILLR_TESTBIN_CACHE_DIR` so `go build` genuinely compiles `tools/tillr-drain` inside the Landlock sandbox.
- **Sync the `tillr-gate` pack mirror and format:** Adding the regression test in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) modifies the mirrored `tools/tillr-gate` module. Run `just format` (after `git add`) and `just pack-sync tillr-gate`, commit the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit, and verify `go run -C tools/tillr ./cmd/pack-sync-check`.
- **Stay strictly in scope:** Do not edit `DiscoverTillrModules`, `landlock.BuildPolicy`, `tools/tillr-store/`, or any other package entry in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json).

## Tasks

### Task sts1: Declare scoped `tools/statemap/` reads for `tillr-store` and add Landlock policy regression

Implement [`D-STS1`](./store-test-sandbox-statemap-reads.md#D-STS1), [`D-STS2`](./store-test-sandbox-statemap-reads.md#D-STS2), and [`D-STS3`](./store-test-sandbox-statemap-reads.md#D-STS3):

1. In [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), under `"github.com/mschulkind-oss/tillr-store"`, add `"tools/statemap/"` to `"reads"` and add `"tools/statemap/"` to `"read_tests"` scoped to the exact six drain-building tests (`TestAnOldCoreOnlyStoreStillOpensAndDrains`, `TestDefinitionLegacyDefault`, `TestInitAloneSupportsEveryReadFace`, `TestInitSchemaMatchesEveryOwner`, `TestInitSchemaMatchesEveryOwnerAndTheLoop`, `TestLoopRefusesUnsupportedRuntimeBeforeStartup`).
2. In [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go), add positive and negative `tillr-store` `tools/statemap` cases to `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` (matching the existing `statemachine` precedent) AND add a dedicated source-named regression `TestShardsLandlockPolicyStoreDrainBuildsReadStatemapWithoutRepoRoot` asserting that:
   - every declared drain-building store test (and a subtest spelling such as `TestInitAloneSupportsEveryReadFace/why`) receives `filepath.Join(repoRoot, "tools/statemap")` and `filepath.Join(repoRoot, "tools/tillr-drain")` in `pol.ReadOnly` with neither `pol.ReadOnly` nor `pol.ReadWrite` containing `repoRoot`;
   - unrelated store tests (`TestInitReportsDefinitionCharter`, `TestCheckReportsActiveGitLeanCharter`, `TestStoreProgramDoesNotLinkTheDrainLoopOrTheLander`, `TestEmptyStoreStepsUseFixtureExecutable`) do **not** receive `filepath.Join(repoRoot, "tools/statemap")` in `pol.ReadOnly` and do **not** receive `repoRoot` in `pol.ReadOnly` or `pol.ReadWrite`.
3. Verify the gate policy/edge tests, verify cold-cache Landlock execution of the drain-building `tools/tillr-store` tests (confirming `open .../tools/statemap/spec/model.go: permission denied` no longer occurs), run `just format` and `just pack-sync tillr-gate`, and confirm `go run -C tools/tillr ./cmd/pack-sync-check` passes.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test ./shards -run 'TestResolveLandlockEdgePaths|TestShardsLandlockPolicy|TestComputeEdgeDigestReadTests' && go -C tools/tillr-gate test ./goaffected -run 'TestEdgesFileHonestAndEnvRead' && go -C tools/gate test . -run 'TestGoEdges' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `"github.com/mschulkind-oss/tillr-store"` in `tools/gate/go-test-edges.json` declares `"tools/statemap/"` in `reads` and scopes `read_tests["tools/statemap/"]` to the exact six drain-building tests matching `build_tests["github.com/mschulkind-oss/tillr-drain"]`, leaving all other packages in `tools/gate/go-test-edges.json`, `DiscoverTillrModules`, `landlock.BuildPolicy`, and `tools/tillr-store/` untouched.
  - **c2:** `tools/tillr-gate/shards/landlock_edges_test.go` contains a source-named Landlock policy regression (`TestShardsLandlockPolicyStoreDrainBuildsReadStatemapWithoutRepoRoot`, plus `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` coverage) asserting `tools/statemap` read access for drain-building store shards (including subtest selection), denial of `tools/statemap` for unrelated store shards, and absence of `repoRoot` from both `pol.ReadOnly` and `pol.ReadWrite`.
  - **c3:** Affected gate and edge validation tests (`TestResolveLandlockEdgePaths*`, `TestShardsLandlockPolicy*`, `TestComputeEdgeDigestReadTests` in `tools/tillr-gate/shards`; `TestEdgesFileHonestAndEnvRead` in `tools/tillr-gate/goaffected`; `TestGoEdges*` in `tools/gate`) pass, and cold-cache Landlock execution of drain-building `tools/tillr-store` tests succeeds without `open .../tools/statemap/spec/model.go: permission denied` (with `go-test-tillr-store` passing under Landlock when invoked outside `D-ER9` worker refusal).
  - **c4:** `just format` and `just pack-sync tillr-gate` leave `go run -C tools/tillr ./cmd/pack-sync-check` green with the synced `yolo-packs/tillr` mirror committed in the same commit.
