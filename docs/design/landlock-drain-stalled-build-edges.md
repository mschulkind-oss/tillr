---
title: "Declare TestExitOnStalledCLIAndEnv sibling build edges under Landlock"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-24
tags:
  - tillr
  - gate
  - landlock
  - caching
  - design
summary: "Declares TestExitOnStalledCLIAndEnv in build_tests for github.com/mschulkind-oss/tillr-run and github.com/mschulkind-oss/tillr-item under github.com/mschulkind-oss/tillr-drain in tools/gate/go-test-edges.json, keeps detached-slot 0700 staging and scoped Landlock policy construction unchanged, and locks the narrowed policy with regression tests."
depends-on:
  - ../reference/gate-test-caching.md
  - ../reference/gate.md
  - ../reference/operating-rulings.md
  - landlock-drain-listing-edges.md
  - detached-slot-orphan-recovery.md
vantage:
  status-chip: true
---

# Declare `TestExitOnStalledCLIAndEnv` sibling build edges under Landlock

**Status:** 2026-12-24. Decided; not built (verified on `HEAD` `f324d82cf473`). Decisions [`D-LDSB1`](#D-LDSB1) through [`D-LDSB3`](#D-LDSB3) in the [Decision Ledger](#decision-ledger) are designer's decisions made in answer to an operator-filed request; none is an owner ruling, and the owner may overturn any of them. No owner ruling is quoted here.

> **In short.** `TestExitOnStalledCLIAndEnv` in `tools/tillr-drain/exit_on_stalled_test.go` invokes `faceSiblingBins` (`go build -C ../tillr-run` and `go build -C ../tillr-item`), but is missing from `build_tests` for both sibling modules in `tools/gate/go-test-edges.json`. When a sharded or `--replay-pkg` `go-affected --landlock` run isolates `TestExitOnStalledCLIAndEnv`, Landlock grants `ReadDirOnly` on `tools/tillr-run` (as an ancestor of imported subpackages) and denies opening `tools/tillr-run/adapter_policy_test.go` with `EACCES`. Adding `TestExitOnStalledCLIAndEnv` to both `build_tests` lists and locking the narrowed policy with regression tests fixes the failure while keeping detached-slot `0700` staging and scoped Landlock enforcement intact.

**Why it matters.** Detached-slot base replays (`ReplayGoCheck` and `RunNamedGoTestsInReplay` in [`tools/tillr-drain/internal/gatespans/replay_go_affected.go`](../../tools/tillr-drain/internal/gatespans/replay_go_affected.go)) run `go-affected` with `TILLR_GATE_LANDLOCK=1`. When `TestExitOnStalledCLIAndEnv` lands in a shard without another declared `tillr-run` builder or runs narrowed under `--replay-pkg`, `go build -C ../tillr-run` fails with `permission denied` opening `tools/tillr-run/adapter_policy_test.go`, producing false red trunk proofs (`fixer-main-0e2800fd8912`, `fixer-main-0bc2002926ef`, `fixer-main-f324d82cf473`) while unsandboxed or differently sharded lane runs pass.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), explicit per-test Landlock edge declarations are already settled by [`gate-test-caching.md`](../reference/gate-test-caching.md) ([`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1) Option A), [`decisions-go-tests.md`](../reference/gate/decisions-go-tests.md) ([`D-GR44`](../reference/gate/decisions-go-tests.md#D-GR44), [`D-GR51`](../reference/gate/decisions-go-tests.md#D-GR51), [`D-LCCE2`](../reference/gate/decisions-go-tests.md#D-LCCE2)), and [`landlock-drain-listing-edges.md`](./landlock-drain-listing-edges.md) ([`D-LDLE2`](./landlock-drain-listing-edges.md#D-LDLE2)); detached-slot ownership staging is settled in [`detached-slot-orphan-recovery.md`](./detached-slot-orphan-recovery.md) ([`D-DSOR1`](./detached-slot-orphan-recovery.md#D-DSOR1)). Designer's decisions [`D-LDSB1`](#D-LDSB1) through [`D-LDSB3`](#D-LDSB3) below remain open to owner review and overturn.

**Reads with:** [Declare `tools/tillr-roll/` in `read_tests`](./landlock-drain-listing-edges.md), [Cross-process ownership leases and bounded orphan recovery for detached worktree slots](./detached-slot-orphan-recovery.md), [Skipping test work whose result is proved unchanged](../reference/gate-test-caching.md), and [Go test gate decisions](../reference/gate/decisions-go-tests.md).

---

## 1. Diagnosis on `f324d82cf473`

Direct inspection of `HEAD` (`f324d82cf473`) establishes four facts:

1. **`TestExitOnStalledCLIAndEnv` builds `tillr-run` and `tillr-item` without a `build_tests` declaration.** Commit `cfaccef48876` (an ancestor of `0e2800fd8912`, `0bc2002926ef`, and `f324d82cf473`) added `TestExitOnStalledCLIAndEnv` in [`tools/tillr-drain/exit_on_stalled_test.go`](../../tools/tillr-drain/exit_on_stalled_test.go). Both subtests call `setupStalledLoopRepo`, which calls `faceSiblingBins` in [`tools/tillr-drain/item_worktrees_face_test.go`](../../tools/tillr-drain/item_worktrees_face_test.go) to execute `go build -C ../tillr-run` and `go build -C ../tillr-item`. In [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), under `github.com/mschulkind-oss/tillr-drain`, `TestExitOnStalledCLIAndEnv` is missing from both `build_tests["github.com/mschulkind-oss/tillr-run"]` and `build_tests["github.com/mschulkind-oss/tillr-item"]`. It is also absent from [`tools/go-test-durations.json`](../../tools/go-test-durations.json).
2. **Per-shard and replay narrowing omits `tools/tillr-run` while leaving `ReadDirOnly` on the directory.** In [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go), `buildInvocationLandlockPolicy` filters `edge.Builds` against each shard's `SelectedTests` (copied from `inv.shardTests`, or the single test named by `--replay-pkg`). Because `github.com/mschulkind-oss/tillr-drain` imports `github.com/mschulkind-oss/tillr-run/run`, `BuildPolicy` in [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go) adds `tools/tillr-run` to `ReadDirOnly` as an ancestor directory of the imported subpackage, without adding it to `ReadOnly`. When `TestExitOnStalledCLIAndEnv` runs without a declared `tillr-run` builder in the same shard, `go build -C ../tillr-run` reads the directory listing via `ReadDirOnly` and attempts to open the alphabetically first `.go` file (`tools/tillr-run/adapter_policy_test.go`) during Go's `go/build` file classification, hitting kernel Landlock `EACCES` (`permission denied`).
3. **Detached-slot directory mode `0700` is non-causal.** `(*Pool).createSlot` in [`tools/tillr-drain/internal/detachedpool/pool.go`](../../tools/tillr-drain/internal/detachedpool/pool.go) creates each detached slot with `os.MkdirTemp(parent, "slot-")`, producing mode `0700` owned by the running user ID. Every `go-affected` and nested `go build` subprocess executes under the same UID and therefore has full read, write, and traverse permissions on the slot directory. Mode `0700` cannot cause `EACCES` on `tools/tillr-run/adapter_policy_test.go`.
4. **`testinputs.Track` is non-causal.** `Track` in [`tools/tillr-drain/internal/testinputs/inputs.go`](../../tools/tillr-drain/internal/testinputs/inputs.go) returns `nil` immediately whenever `LandlockPolicyEnv` (`TILLR_LANDLOCK_POLICY`) is set, which holds for every sandboxed `go-affected --landlock` and detached-slot `TILLR_GATE_LANDLOCK=1` replay. Even when `track` runs unsandboxed, it explicitly skips every `*_test.go` file (`strings.HasSuffix(name, "_test.go")`) and never opens `adapter_policy_test.go`.

---

## 2. The contract (`D-LDSB1`, `D-LDSB2`, `D-LDSB3`)

### 2.1 Declare the missing `build_tests` entries (`D-LDSB1`)

In [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) under `github.com/mschulkind-oss/tillr-drain`:

1. Add `"TestExitOnStalledCLIAndEnv"` in alphabetical order to `build_tests["github.com/mschulkind-oss/tillr-run"]`.
2. Add `"TestExitOnStalledCLIAndEnv"` in alphabetical order to `build_tests["github.com/mschulkind-oss/tillr-item"]`.

Both targets already appear in `github.com/mschulkind-oss/tillr-drain`'s `builds` list; no package-level widening is needed.

**Rejected:** Dropping `build_tests` scoping for `github.com/mschulkind-oss/tillr-run` or `github.com/mschulkind-oss/tillr-item` on `github.com/mschulkind-oss/tillr-drain`. Dropping `build_tests` would re-run the entire package whenever `tillr-run` or `tillr-item` changes and widen Landlock read grants to unrelated tests, contradicting [`D-GR51`](../reference/gate/decisions-go-tests.md#D-GR51) and [`D-LDLE2`](./landlock-drain-listing-edges.md#D-LDLE2).

### 2.2 Preserve detached-slot `0700` staging, `testinputs.Track`, and scoped Landlock construction (`D-LDSB2`)

- Keep `(*Pool).createSlot` in [`tools/tillr-drain/internal/detachedpool/pool.go`](../../tools/tillr-drain/internal/detachedpool/pool.go) creating slots with `os.MkdirTemp(parent, "slot-")` (`0700`) as settled in [`D-DSOR1`](./detached-slot-orphan-recovery.md#D-DSOR1).
- Keep `Track` in [`tools/tillr-drain/internal/testinputs/inputs.go`](../../tools/tillr-drain/internal/testinputs/inputs.go) unchanged.
- Keep `BuildPolicy` in [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go), `buildInvocationLandlockPolicy` in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go), and `ResolveLandlockEdgePaths` in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go) free of blanket sibling-module auto-grants.

**Rejected:**
- Changing detached-slot directory permissions to `0755` in `createSlot`: weakens temporary checkout privacy without fixing the Landlock `EACCES`.
- Auto-granting sibling `tools/*` source directories in `landlock.BuildPolicy`: breaks the coupling between kernel-enforced Landlock read rules and the content-keyed verdict hash in [`gate-test-caching.md`](../reference/gate-test-caching.md) ([`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1) Option A), and contradicts [`D-LDLE2`](./landlock-drain-listing-edges.md#D-LDLE2) and [`D-LCCE2`](../reference/gate/decisions-go-tests.md#D-LCCE2).

### 2.3 Narrowed Landlock policy regression coverage (`D-LDSB3`)

Add narrowed Landlock policy regression coverage in [`tools/tillr-gate/goaffected/landlock_policy_test.go`](../../tools/tillr-gate/goaffected/landlock_policy_test.go) (extending `TestLandlockPolicyGrantsRepoContractAndHookParityEdges` or adding a sibling test calling `LoadEdges`, `LoadTillrGraph`, and `buildInvocationLandlockPolicy`) and/or [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) (extending `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` using `SelfBuildPaths`, `ResolveLandlockEdgePaths`, and `landlock.BuildPolicy`) asserting that resolving the Landlock policy for `github.com/mschulkind-oss/tillr-drain` narrowed to `["TestExitOnStalledCLIAndEnv"]` includes both `tools/tillr-run` and `tools/tillr-item` in `pol.ReadOnly`.

**Rejected:** Relying solely on an unsandboxed `go test` run or an unnarrowed full-package shard run, which can mask missing per-test `build_tests` entries when another declared builder shares the same shard.

---

## 3. Verification and scope

- **In scope:**
  - [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json): add `"TestExitOnStalledCLIAndEnv"` to `github.com/mschulkind-oss/tillr-drain` `build_tests["github.com/mschulkind-oss/tillr-run"]` and `build_tests["github.com/mschulkind-oss/tillr-item"]`.
  - [`tools/tillr-gate/goaffected/landlock_policy_test.go`](../../tools/tillr-gate/goaffected/landlock_policy_test.go) and/or [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go): narrowed Landlock policy regression assertions for `TestExitOnStalledCLIAndEnv`.
  - [`yolo-packs/tillr/`](../../yolo-packs/tillr/): run `just format` and `just pack-sync` in the same commit when mirrored `tools/tillr-gate/` test files change.
- **Explicitly out of scope:**
  - Any edit to `tools/tillr-drain/internal/detachedpool/pool.go`, `tools/tillr-drain/internal/testinputs/inputs.go`, or `tools/tillr-gate/internal/landlock/policy.go`.
  - Unrelated edge cleanups in `tools/gate/go-test-edges.json` not needed for `TestExitOnStalledCLIAndEnv`.
- **Verification commands for the build commit:**
  - `tools/gate/repo-gate go-edges`
  - Targeted Landlock policy regression tests in `tools/tillr-gate` (`go test -C tools/tillr-gate ./goaffected -run TestLandlockPolicy` and/or `./shards -run TestShardsLandlockPolicy`)
  - Narrowed sandboxed replay: `tillr-gate go-affected --root "$PWD" --landlock --replay-pkg github.com/mschulkind-oss/tillr-drain:TestExitOnStalledCLIAndEnv`

---

## Decision Ledger

All entries below are **designer's decisions** (synthesized from the operator-filed request and settled Landlock rules on 2026-12-24), not owner rulings. The owner may overturn any entry.

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-LDSB1"></a>`D-LDSB1` | **Designer's decision (from an operator-filed request; the owner may overturn it).** Add `"TestExitOnStalledCLIAndEnv"` to `build_tests["github.com/mschulkind-oss/tillr-run"]` and `build_tests["github.com/mschulkind-oss/tillr-item"]` under `github.com/mschulkind-oss/tillr-drain` in `tools/gate/go-test-edges.json`. **Rejected:** dropping `build_tests` scoping to widen `tillr-run` and `tillr-item` access package-wide. | 2026-12-24, designer | Matches the actual `go build -C ../tillr-run` and `go build -C ../tillr-item` calls in `faceSiblingBins` reached by `TestExitOnStalledCLIAndEnv`, while preserving [`D-GR51`](../reference/gate/decisions-go-tests.md#D-GR51) narrowed selection and Landlock least-privilege. |
| <a id="D-LDSB2"></a>`D-LDSB2` | **Designer's decision (from an operator-filed request; the owner may overturn it).** Keep detached-slot `os.MkdirTemp` mode `0700` (`pool.go`), `testinputs.Track` (`inputs.go`), and `landlock.BuildPolicy` (`policy.go`) unchanged. **Rejected:** changing detached-slot staging permissions to `0755` or auto-granting undeclared sibling `tools/*` modules in `BuildPolicy`. | 2026-12-24, designer | Mode `0700` grants full same-UID access and `testinputs.Track` is a no-op under `TILLR_LANDLOCK_POLICY` (and skips `*_test.go`), so neither causes the `EACCES`; auto-granting sibling modules breaks [`OQ-GC1`](../reference/gate-test-caching.md#OQ-GC1) Option A content-keyed verdict soundness and [`D-LDLE2`](./landlock-drain-listing-edges.md#D-LDLE2). |
| <a id="D-LDSB3"></a>`D-LDSB3` | **Designer's decision (from an operator-filed request; the owner may overturn it).** Lock `TestExitOnStalledCLIAndEnv`'s narrowed Landlock `ReadOnly` grants for `tools/tillr-run` and `tools/tillr-item` with policy-resolution regression tests in `tools/tillr-gate`. **Rejected:** relying on unsandboxed `go test` or unnarrowed multi-test shard runs as regression proof. | 2026-12-24, designer | Unnarrowed shards can mask a missing `build_tests` entry whenever a neighbor test in the same shard declares the build target; a single-test policy test fails deterministically if the edge is dropped. |
