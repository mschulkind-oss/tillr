---
title: "Grant scoped tools/statemap reads to drain-building tillr-store test shards"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-24
tags:
  - tillr
  - gate
  - landlock
  - store
  - design
summary: "Declares a scoped tools/statemap/ read grant in tools/gate/go-test-edges.json for the six drain-building github.com/mschulkind-oss/tillr-store tests and adds a source-named Landlock policy regression in tools/tillr-gate/shards/landlock_edges_test.go without widening Landlock isolation or granting repository-root access."
depends-on:
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Grant scoped `tools/statemap/` reads to drain-building `tillr-store` test shards

**Status:** 2026-12-24. Nothing built. Ground truth verified on `956aba6b1720ba2a945c3add9f3f064a1f36eeeb`. Mechanism decisions [`D-STS1`](#D-STS1)–[`D-STS3`](#D-STS3) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from the filed request and the verified repository seams), not owner rulings; the owner may overturn any of them.

> **In short.** Declaring `"tools/statemap/"` under `reads` and scoping it via `read_tests` to the six drain-building `github.com/mschulkind-oss/tillr-store` tests in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) repairs the Landlock `permission denied` failure on `tools/statemap/spec/model.go` while keeping unrelated store tests isolated and granting no repository-root access.

**Why it matters.** Under `go-test-tillr-store` ([`tools/gate/checks/go-test-tillr-store.json`](../../tools/gate/checks/go-test-tillr-store.json)), `tillr-gate shards --landlock` isolates each shard of `github.com/mschulkind-oss/tillr-store`. When a drain-building store test compiles `tillr-drain` on a cold binary cache, `go build` follows the local `replace` to `../statemap` and fails with `open .../tools/statemap/spec/model.go: permission denied` — a sandbox declaration omission rather than a store defect.

**The shape.** Keep `DiscoverTillrModules` and `landlock.BuildPolicy` strict; add one test-scoped `"tools/statemap/"` read entry on `"github.com/mschulkind-oss/tillr-store"` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) matching `build_tests["github.com/mschulkind-oss/tillr-drain"]`, and lock both the positive grant and the negative isolation invariants with a source-named regression in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go).

**Cost.** Zero changes to `tools/tillr-store` production or test code, zero changes to Landlock enforcement logic or module discovery, and one pack-mirror refresh (`just pack-sync tillr-gate`) for the new test in `tools/tillr-gate/shards/`.

**Start at [Section 2](#2-scoped-statemap-read-grant-contract-d-sts1-d-sts2)** — the exact edge declaration and isolation boundary.

**Needs your ruling:** None. The filed request specifies the narrow `tools/statemap/` read grant scoped via `read_tests` on `github.com/mschulkind-oss/tillr-store` and its Landlock policy regression, and standing least-privilege isolation rules settle every mechanism choice under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents). Designer's decisions [`D-STS1`](#D-STS1)–[`D-STS3`](#D-STS3) remain open to owner overturn.

**Reads with:** [Companion build plan](./store-test-sandbox-statemap-reads-plan.md) (`sts1` implementation slice) and [Operating rulings](../reference/operating-rulings.md) (open-question gate and narrow-scope principles).

---

## 1. Diagnosis on `956aba6b1720ba2a945c3add9f3f064a1f36eeeb`

Every link in the failure chain is verified on `956aba6b1720ba2a945c3add9f3f064a1f36eeeb`:

1. **`tillr-drain` depends on standalone `tools/statemap/spec`.** [`tools/tillr-drain/go.mod`](../../tools/tillr-drain/go.mod) requires `github.com/mschulkind-oss/tillr/tools/statemap` and replaces it locally with `../statemap`. [`tools/tillr-drain/internal/domainpolicy/verified.go`](../../tools/tillr-drain/internal/domainpolicy/verified.go) imports `github.com/mschulkind-oss/tillr/tools/statemap/spec`, whose package directory contains [`tools/statemap/spec/model.go`](../../tools/statemap/spec/model.go).
2. **`LoadTillrGraph` omits `tools/statemap` packages from `graph.PkgInfo`.** In [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go), `DiscoverTillrModules` enumerates only `tools/tillr` and `tools/tillr-*` modules, excluding standalone `tools/statemap`. Even when `LoadTillrGraph` runs `go list -deps -test` with an explicit module list (as `runCached` does in [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go)), `LoadTillrGraph` assigns `ownerMod` by matching each package's directory against `modules` and executes `if ownerMod == "" { continue }`. Because `tools/statemap` is absent from `modules`, `github.com/mschulkind-oss/tillr/tools/statemap/spec` never enters `graph.PkgInfo`.
3. **Automatic replacement discovery grants metadata only, never source files.** In [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go), `BuildPolicy` walks `ReplaceGraph` over module roots and grants read-only access only to `go.mod` and `go.sum` (plus ancestor directory listing via `addAncestorReadDirs`), intentionally withholding `.go` source trees unless granted via `PackageDirs`, `ReadPaths`, `BuildDirs`, or `BuildFiles`. When `landlockOptsFor` ([`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go)) calls `SelfBuildPaths` and `ResolveLandlockEdgePaths` ([`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)), walking `info.Deps` skips `github.com/mschulkind-oss/tillr/tools/statemap/spec` because it has no `pkgInfo` entry.
4. **Six `tillr-store` tests build `tillr-drain` (or a fixture importing `tillr-drain/drain`) in subprocesses.** Inspecting all `tools/tillr-store/*_test.go` files with `rg -n 'buildUtility|buildUtilities|utilityBinary|tillr-drain' tools/tillr-store/` and tracing `createWithOwners` / `ownerFixtureBinary` in [`tools/tillr-store/init_schema_test.go`](../../tools/tillr-store/init_schema_test.go) yields exactly six drain-building tests across platforms:
   - `TestInitAloneSupportsEveryReadFace` ([`tools/tillr-store/init_schema_test.go`](../../tools/tillr-store/init_schema_test.go)): calls `buildUtilities(t, "drain", "view", "run")`.
   - `TestInitSchemaMatchesEveryOwner` ([`tools/tillr-store/init_schema_test.go`](../../tools/tillr-store/init_schema_test.go)): calls `initAndOwnerStores` -> `createWithOwners(..., true)` -> `ownerFixtureBinary(true)`, generating a Go program that blank-imports `github.com/mschulkind-oss/tillr-drain/drain` and runs `go build`.
   - `TestInitSchemaMatchesEveryOwnerAndTheLoop` ([`tools/tillr-store/loop_linux_test.go`](../../tools/tillr-store/loop_linux_test.go)): runs both `initAndOwnerStores` and `drainEmptyStore` (`buildUtilities(t, "drain", "item", "run")`).
   - `TestAnOldCoreOnlyStoreStillOpensAndDrains` ([`tools/tillr-store/loop_linux_test.go`](../../tools/tillr-store/loop_linux_test.go)): calls `drainEmptyStore`.
   - `TestDefinitionLegacyDefault` ([`tools/tillr-store/loop_linux_test.go`](../../tools/tillr-store/loop_linux_test.go)): calls `drainEmptyStore`.
   - `TestLoopRefusesUnsupportedRuntimeBeforeStartup` ([`tools/tillr-store/loop_other_test.go`](../../tools/tillr-store/loop_other_test.go), `//go:build !linux`): calls `utilityBinary("drain").Path(t)`.
5. **Static test-binary imports do not execute `go build` inside Landlock.** [`tools/tillr-store/machine_adjudication_test.go`](../../tools/tillr-store/machine_adjudication_test.go) blank-imports `github.com/mschulkind-oss/tillr-drain/drain`, which the outer `go test` compiles into `tillr-store.test` before `landlock-exec` restricts the test process. None of its tests invokes `go build` at runtime (verified by scanning `tools/tillr-store/machine_adjudication_test.go` with `rg -n 'buildUtility|buildUtilities|utilityBinary|exec\.Command' tools/tillr-store/machine_adjudication_test.go`, returning no subprocess `go build` calls). Similarly, `TestStoreProgramDoesNotLinkTheDrainLoopOrTheLander` runs `go list -deps .` against the production store package (which links only `tillr-drain/schema`, not `tillr-drain/drain`).
6. **`tools/gate/go-test-edges.json` omits `tools/statemap/` for `tillr-store`.** Under `"github.com/mschulkind-oss/tillr-store"`, `build_tests["github.com/mschulkind-oss/tillr-drain"]` already lists those exact six tests, and [`tools/gate/checks/go-test-tillr-store.json`](../../tools/gate/checks/go-test-tillr-store.json) already includes `"tools/statemap/"` in its outer check `reads`, but `github.com/mschulkind-oss/tillr-store`'s `reads` array contains only `["config/tillr/charters/"]`. On a cold binary cache, Landlock allows `tools/statemap/go.mod` and `go.sum` and denies `open .../tools/statemap/spec/model.go: permission denied`.

---

## 2. Scoped `statemap` read grant contract (`D-STS1`, `D-STS2`)

### 2.1 Edge declaration in `tools/gate/go-test-edges.json` (`D-STS1`)

Following the sibling-module Landlock edge pattern in commit `e8e680bd012d291c15d41a7d30d81c5b4e37659e` and the existing `tools/statemap/` scoped-read precedent on `"github.com/mschulkind-oss/tillr/statemachine"` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), update the `"github.com/mschulkind-oss/tillr-store"` entry in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json):

- Add `"tools/statemap/"` to `"reads"` alongside `"config/tillr/charters/"`:
  ```json
  "reads": [
    "config/tillr/charters/",
    "tools/statemap/"
  ]
  ```
- Add `"tools/statemap/"` to `"read_tests"` scoped to the exact six drain-building tests matching `build_tests["github.com/mschulkind-oss/tillr-drain"]`:
  ```json
  "read_tests": {
    "config/tillr/charters/": [
      "TestCheckReportsActiveGitLeanCharter",
      "TestInitReportsDefinitionCharter"
    ],
    "tools/statemap/": [
      "TestAnOldCoreOnlyStoreStillOpensAndDrains",
      "TestDefinitionLegacyDefault",
      "TestInitAloneSupportsEveryReadFace",
      "TestInitSchemaMatchesEveryOwner",
      "TestInitSchemaMatchesEveryOwnerAndTheLoop",
      "TestLoopRefusesUnsupportedRuntimeBeforeStartup"
    ]
  }
  ```

**Pure decision vs. effectful shell and one-writer ownership:**

- **One-writer owner of edge declarations:** [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) is the sole authoritative source for cross-module test read/build edges in this repository.
- **Pure decision seam:** `LoadEdges` and `ResolveLandlockEdgePaths` ([`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)) plus `landlock.BuildPolicy` ([`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go)) deterministically resolve `(edge, pkgInfo, activeTests)` into deduplicated `ReadOnly`, `ReadWrite`, and `ReadDirOnly` path allowlists with zero side effects.
- **Effectful shell:** `runCachedGroupWithLandlock` ([`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go)) serializes the resulting `Policy` into per-invocation scratch (`landlock-policy.json`) and launches the test binary through `tillr-gate landlock-exec` (`landlock.Exec` in [`tools/tillr-gate/internal/landlock/landlock_linux.go`](../../tools/tillr-gate/internal/landlock/landlock_linux.go)). No code in either the pure seam or the effectful shell needs to change.

### 2.2 Isolation boundary and rejected alternatives (`D-STS2`)

Keep Landlock enforcement, module discovery, and every other package entry unchanged:

- **Forbidden behavior:**
  - Never grant `repoRoot` in `Policy.ReadOnly` or `Policy.ReadWrite`.
  - Never leave `"tools/statemap/"` unscoped in `github.com/mschulkind-oss/tillr-store`'s `reads` (unrelated store shards such as charter or schema-link tests must not receive `tools/statemap` source read access).
  - Never widen `ReplaceGraph` in `landlock.BuildPolicy` from `go.mod`/`go.sum` metadata to full source directories.
  - Never add `tools/statemap` to `DiscoverTillrModules` in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go).
  - Never modify other packages' entries in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) or production/test files in `tools/tillr-store/`.
- **Rejected alternatives:**
  1. *Adding `tools/statemap` to `DiscoverTillrModules`:* `tools/statemap` is a standalone sibling module with its own pack (`yolo-packs/statemap/`). Including it in `DiscoverTillrModules` would alter `go-affected` discovery, widen `shardsWantRO` across every shard graph consumer, and implicitly grant `tools/statemap` sources whenever any package transitively lists it in `Deps` rather than keeping explicit scoped declarations.
  2. *Granting source directories via `ReplaceGraph` in `landlock.BuildPolicy`:* would weaken Landlock isolation across every module in the repository by exposing sibling source trees even to tests that never compile them.
  3. *Unscoped `"tools/statemap/"` in `tillr-store`'s `reads`:* violates the request's outcome to keep unrelated tests narrowly sandboxed and diverges from the existing `github.com/mschulkind-oss/tillr/statemachine` scoped-read precedent.
  4. *Editing other packages that build `tillr-drain`:* scanning `tools/gate/go-test-edges.json` (via Python JSON inspection of all `builds` prefixes `github.com/mschulkind-oss/tillr-drain`) shows eight other packages list `tillr-drain` in `builds` without `tools/statemap/` in `reads` (`tillr-drain/drain`, `tillr-drain/keep`, `tillr-gate/shards`, `tillr-loop/loop`, `tillr-view`, `tillr/installprefix`, `tillr/scenario`, `tillr/tillrdocs`). Those entries are outside the filed request's `tillr-store` scope and remain untouched here; any future failure on another module is handled in its own item.

---

## 3. Degenerate inputs, failure paths, concurrency, and existing state

- **Subtest selection:** `ResolveLandlockEdgePaths` splits each `activeTests` entry on `"/"` and adds the top-level test name to `activeSet`. Passing a subtest such as `TestInitAloneSupportsEveryReadFace/why` still matches `read_tests["tools/statemap/"]` and grants `tools/statemap`.
- **Unscoped invocation (`activeTests == nil` or empty):** When a caller passes no active test filter, `ResolveLandlockEdgePaths` includes every entry in `edge.Reads` (including `tools/statemap/`), matching existing behavior for whole-package unsharded execution.
- **Platform-tagged test (`//go:build !linux`):** `TestLoopRefusesUnsupportedRuntimeBeforeStartup` lives in [`tools/tillr-store/loop_other_test.go`](../../tools/tillr-store/loop_other_test.go). Both `TestEdgesFileHonestAndEnvRead` ([`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go), using `goaffected.ScanPackageTests` over all `*_test.go` files) and `LoadEdges` accept it identically across `build_tests` and `read_tests`. On Linux shards it is simply never selected into `activeTests`, so it adds no grant to unrelated Linux tests.
- **Failure paths (no silent fallback):** If `"tools/statemap/"` were omitted from `reads` while present in `read_tests`, or given an empty/whitespace test list, `LoadEdges` ([`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)), `loadGoTestEdges` ([`tools/gate/go_edges.go`](../../tools/gate/go_edges.go)), and `TestEdgesFileHonestAndEnvRead` fail loudly with a structured error. If a declared test is later renamed or deleted, `TestEdgesFileHonestAndEnvRead` fails immediately.
- **Concurrency and ordering:** Edge resolution and `landlock.BuildPolicy` run read-only per shard invocation with no shared mutable state; adding one `reads`/`read_tests` entry introduces no concurrency hazards.
- **Existing cached verdicts and binary caches:** `ComputeEdgeDigest` ([`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)) hashes the resolved `reads` paths for the shard's `activeTests` into `TILLR_GATE_EDGE_INPUTS`, and `goaffected.ComputePackageVerdictDigest` incorporates edge inputs into shared verdict keys. Existing cached verdicts and `testbin` entries automatically re-key when `tools/statemap/` changes, requiring zero manual cache migration.

---

## 4. Verification contract and what done looks like (`D-STS3`)

### 4.1 Source-named Landlock policy regression (`D-STS3`)

In [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go):

1. **Follow the existing `statemachine` precedent in `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards`:** add store cases beside the existing `"tillr-store charter tests read config/tillr/charters"` case so the repo-edge matrix verifies both positive (`tools/statemap` granted for drain-building store tests) and negative (`tools/statemap` denied for non-drain-building store tests) isolation.
2. **Add a dedicated source-named regression test** (for example `TestShardsLandlockPolicyStoreDrainBuildsReadStatemapWithoutRepoRoot`) exercising `LoadEdges`, `DiscoverTillrModules`, `LoadTillrGraph`, `ResolveLandlockEdgePaths`, `SelfBuildPaths`, and `landlock.BuildPolicy` for `"github.com/mschulkind-oss/tillr-store"`:
   - For each of the six declared drain-building store tests (and a subtest spelling `TestInitAloneSupportsEveryReadFace/why`), assert `pol.ReadOnly` contains `filepath.Join(repoRoot, "tools/statemap")` and `filepath.Join(repoRoot, "tools/tillr-drain")`, and assert neither `pol.ReadOnly` nor `pol.ReadWrite` contains `repoRoot`.
   - For unrelated store tests (`TestInitReportsDefinitionCharter`, `TestCheckReportsActiveGitLeanCharter`, `TestStoreProgramDoesNotLinkTheDrainLoopOrTheLander`, `TestEmptyStoreStepsUseFixtureExecutable`), assert `pol.ReadOnly` does **not** contain `filepath.Join(repoRoot, "tools/statemap")` and neither `pol.ReadOnly` nor `pol.ReadWrite` contains `repoRoot`.

### 4.2 Observable done state

This design is built when:

1. `github.com/mschulkind-oss/tillr-store` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) declares `"tools/statemap/"` in `reads` and scopes it in `read_tests` to the six drain-building tests.
2. The source-named Landlock policy regression in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go), `TestEdgesFileHonestAndEnvRead` (`tools/tillr-gate/goaffected`), and `TestGoEdges*` (`tools/gate`) all pass.
3. Live Landlock execution of a drain-building `tools/tillr-store` test (prefer `TestInitAloneSupportsEveryReadFace`, which calls `buildUtilities(t, "drain", "view", "run")` and verifies read faces without running `assertSameSchema`) on a fresh empty `TILLR_TESTBIN_CACHE_DIR` with a `runCachedGroupWithLandlock`-equivalent Landlock policy compiles `tools/tillr-drain` inside Landlock without `open .../tools/statemap/spec/model.go: permission denied` and passes. Full whole-module `go-test-tillr-store` Landlock execution belongs to the landing/post-merge gate outside lane worker whole-suite guards ([`tools/tillr-run/shims/lib/go.sh`](../../tools/tillr-run/shims/lib/go.sh) and `CheckCachedWorkerRefusal`); unrelated pre-existing base failures such as `lane_dirs` schema drift between [`tools/tillr-drain/internal/lanepool/lane_dirs.go`](../../tools/tillr-drain/internal/lanepool/lane_dirs.go) and [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go) are outside this design's scope.
4. `just format` and `just pack-sync tillr-gate` leave `go run -C tools/tillr ./cmd/pack-sync-check` green (mirroring the `tools/tillr-gate/shards/landlock_edges_test.go` change into [`yolo-packs/tillr`](../../yolo-packs/tillr/)).

---

## 5. Decision Ledger

All entries below are **designer's decisions** (2026-12-24, synthesized from the filed request and verified repository seams), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-STS1"></a>`D-STS1` | **Add `"tools/statemap/"` to `reads` and `read_tests` for `"github.com/mschulkind-oss/tillr-store"` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), scoped to the exact six tests already declared in `build_tests["github.com/mschulkind-oss/tillr-drain"]`.** | Designer (from filed request), 2026-12-24 | Repairs `open .../tools/statemap/spec/model.go: permission denied` when drain-building store shards compile `tillr-drain` under Landlock, matches the `github.com/mschulkind-oss/tillr/statemachine` scoped-read precedent, and keeps unrelated store shards from reading `tools/statemap/`. | Leaving `"tools/statemap/"` unscoped in `reads` (grants unnecessary access to unrelated store tests) or adding static-import tests from `machine_adjudication_test.go` (they do not run `go build` inside Landlock). |
| <a id="D-STS2"></a>`D-STS2` | **Leave `DiscoverTillrModules`, `landlock.BuildPolicy` (`ReplaceGraph`), `tools/tillr-store` sources, and all other packages in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) unchanged.** | Designer (from filed request), 2026-12-24 | Preserves strict least-privilege Landlock isolation across the repository (`ReplaceGraph` stays metadata-only; `tools/statemap` stays outside `DiscoverTillrModules`) and keeps the change strictly scoped to the filed request. | Adding `tools/statemap` to `DiscoverTillrModules`, widening `ReplaceGraph` to grant source trees, or editing unrelated packages that also build `tillr-drain`. |
| <a id="D-STS3"></a>`D-STS3` | **Lock the grant and isolation invariants with a source-named Landlock policy regression in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) (plus `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` cases), verify edge/policy suites and live Landlock store execution, and sync the `tillr-gate` pack mirror.** | Designer (from filed request), 2026-12-24 | Directly pins `tools/statemap` read access for drain-building store shards, denial for unrelated store shards, absence of any repository-root grant, and pack-mirror parity for `tools/tillr-gate`. | Asserting only `ResolveLandlockEdgePaths` without `landlock.BuildPolicy` (would miss repository-root regressions) or omitting `just pack-sync tillr-gate` (would fail `pack-sync-check`). |
