---
title: "Remaining Landlock read grants and notify temp-dir isolation for cli, store, and drain tests"
status: accepted
stage: DECIDED
stage-since: 2026-12-25
updated: 2026-12-25
tags:
  - tillr
  - gate
  - landlock
  - drain
  - design
summary: "Reconciles the 58651e7b Landlock heavy-proof request against already-landed trunk fixes (9594e617, 49ad9ae6, 3a11516a) and specifies the exact remaining scoped go-test-edges.json grants, sorted/unique outer check reads, notify socket scratch isolation in drain tests, and Landlock policy regressions."
depends-on:
  - ../reference/operating-rulings.md
  - ../reference/gate-test-caching.md
  - ./store-test-sandbox-statemap-reads.md
vantage:
  status-chip: true
---

# Remaining Landlock read grants and notify temp-dir isolation for `cli`, `store`, and `drain` tests

**Status:** 2026-12-25. Decided; remaining build work not yet implemented. Ground truth verified on `00f0e34d5210fdb0e2f1a71a835a2b80c0763852` and confirmed unchanged through `c7a214dbef211571b19d53f1bd8c854f08398214`. Decisions [`D-RLG1`](#D-RLG1)–[`D-RLG3`](#D-RLG3) in the [Decision Ledger](#5-decision-ledger) are designer's decisions (synthesized from the operator-filed request and verified repository seams), not owner rulings; the owner may overturn any of them.

> **In short.** Most grants named in the `58651e7b` heavy-proof failure report already landed on trunk in `9594e617`, `49ad9ae6`, and `3a11516a`. On `c7a214dbef211571b19d53f1bd8c854f08398214`, the exact remaining Landlock gaps across `go-test-tillr-cli`, `go-test-tillr-store`, and `go-test-tillr-drain` are scoped `tools/statemap/` reads for `tillr-drain/keep`, scoped `code-audit` reads for `tillr-drain/drain`, missing sorted/unique outer check `reads` in `go-test-tillr-cli.json` and `go-test-tillr-store.json`, `TILLR_NOTIFY_DIR` scratch isolation for two relay-starting drain condition tests, and Landlock edge policy regressions in `tools/tillr-gate/shards/landlock_edges_test.go`.

**Why it matters.** Under `tillr-gate shards --landlock`, detached heavy proofs run in temporary worktrees under `/tmp`, where `landlock.BuildPolicy` ([`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go)) intentionally withholds `/tmp` write access and grants only declared package edges, metadata-only module replacements (`go.mod` / `go.sum`), and private per-invocation scratch. Leaving `tillr-drain/keep` without `tools/statemap/`, `tillr-drain/drain` without shipped `code-audit` fixtures, or relay-starting drain tests without an explicit `TILLR_NOTIFY_DIR` causes Landlock `EACCES` failures under cold caches and `/tmp`-rooted proofs.

**The shape.** Keep `landlock.BuildPolicy` strict and unchanged; add the two missing scoped edge entries in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json); add the missing sorted/unique outer check `reads` in [`tools/gate/checks/go-test-tillr-cli.json`](../../tools/gate/checks/go-test-tillr-cli.json) and [`tools/gate/checks/go-test-tillr-store.json`](../../tools/gate/checks/go-test-tillr-store.json); isolate `TILLR_NOTIFY_DIR` in the two relay-starting drain tests using the `t.TempDir()` + 108-byte relative-chdir pattern already established by `socketRuntimeDir` in [`tools/tillr-drain/drain/examine_coordinator_test.go`](../../tools/tillr-drain/drain/examine_coordinator_test.go); and lock all three policy areas in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go).

**Cost.** Zero changes to Landlock enforcement logic (`tools/tillr-gate/internal/landlock/policy.go`) or production Go packages; only narrow edge/check JSON updates, two test-only `TILLR_NOTIFY_DIR` setup blocks in `tools/tillr-drain`, policy regression cases in `tools/tillr-gate/shards/landlock_edges_test.go`, and a `just pack-sync` mirror refresh into [`yolo-packs/tillr`](../../yolo-packs/tillr/).

**Start at [Section 2](#2-remaining-landlock-read-grants-and-check-declarations-d-rlg1)** — the exact edge and check-declaration updates.

**Needs your ruling:** None. Least-privilege per-test `read_tests` scoping, sorted/unique check `reads`, and strict Landlock `/tmp` / `repoRoot` boundaries are already settled by [`gate-test-caching.md`](../reference/gate-test-caching.md), [`store-test-sandbox-statemap-reads.md`](./store-test-sandbox-statemap-reads.md), and the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents). Designer's decisions [`D-RLG1`](#D-RLG1)–[`D-RLG3`](#D-RLG3) remain open to owner overturn.

---

## 1. Reconciliation on `c7a214dbef211571b19d53f1bd8c854f08398214`

### 1.1 Already landed since `58651e7b` (do not redo or widen)

Direct inspection of `00f0e34d5210fdb0e2f1a71a835a2b80c0763852` (confirmed unchanged through `c7a214dbef211571b19d53f1bd8c854f08398214`) confirms these items from the original `58651e7b` failure report are already on trunk:

1. **`tillr-cli` `statemap` read (`3a11516ae3fd97ded3643107982a9e70771d143c`):** `"github.com/mschulkind-oss/tillr-cli"` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) already lists `"tools/statemap/"` unscoped in `reads` (covering `wrapperBin` in [`tools/tillr-cli/main_test.go`](../../tools/tillr-cli/main_test.go) and `buildHandoffBins` in [`tools/tillr-cli/operator_handoff_test.go`](../../tools/tillr-cli/operator_handoff_test.go), because [`tools/tillr-cli/go.mod`](../../tools/tillr-cli/go.mod) replaces `../statemap`). However, `3a11516a` added no regression test in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go).
2. **`tillr-store` scoped `statemap` read (`49ad9ae6fa355aaa9b9d1c715e2e95dbe8461f87`):** `"github.com/mschulkind-oss/tillr-store"` in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) already declares `"tools/statemap/"` in `reads` and scopes `read_tests["tools/statemap/"]` to all six drain-building tests (`TestAnOldCoreOnlyStoreStillOpensAndDrains`, `TestDefinitionLegacyDefault`, `TestInitAloneSupportsEveryReadFace`, `TestInitSchemaMatchesEveryOwner`, `TestInitSchemaMatchesEveryOwnerAndTheLoop`, `TestLoopRefusesUnsupportedRuntimeBeforeStartup`), with positive and negative regressions in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go). Scanning `tools/tillr-store/` test files confirms no other store test builds a module that imports `tools/statemap/spec` (verified via `go list -C tools/<module> -deps` over `tillr-store`, `tillr-drain`, `tillr-view`, `tillr-item`, `tillr-run`, and `tillr-land`, where only `tillr-drain` depends on `github.com/mschulkind-oss/tillr/tools/statemap/spec`).
3. **`/tmp/tn-*` removal in `examine_coordinator_test.go` (`49ad9ae6fa355aaa9b9d1c715e2e95dbe8461f87`):** `socketRuntimeDir` in [`tools/tillr-drain/drain/examine_coordinator_test.go`](../../tools/tillr-drain/drain/examine_coordinator_test.go) now uses `t.TempDir()` with a `t.Chdir(dir)` / `"."` fallback when the socket path exceeds 108 bytes. Running `git grep -n -F 'tn-' HEAD -- tools/tillr-drain` returns zero matches on `00f0e34d5210fdb0e2f1a71a835a2b80c0763852` (verified unchanged on `c7a214dbef211571b19d53f1bd8c854f08398214`); running `rg -n 'MkdirTemp.*tn-' tools/tillr/ tools/tillr-run/ tools/tillr-view/ tools/tillr-drain/` shows the remaining `tn-*` test callers live outside `go-test-tillr-drain` in [`tools/tillr/notify/notify_test.go`](../../tools/tillr/notify/notify_test.go), [`tools/tillr-run/run/notify_exited_test.go`](../../tools/tillr-run/run/notify_exited_test.go), and [`tools/tillr-view/servews_test.go`](../../tools/tillr-view/servews_test.go).
4. **Root `tillr-drain`, `tillr-drain/drain` `statemap`, and `internal/auditsched` `code-audit` reads (`9594e6176509e01320bafe2ac2fe38caea5796ea`, `49ad9ae6fa355aaa9b9d1c715e2e95dbe8461f87`):** `github.com/mschulkind-oss/tillr-drain` and `github.com/mschulkind-oss/tillr-drain/drain` already list `"tools/statemap/"`; `github.com/mschulkind-oss/tillr-drain/internal/auditsched` and [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) already list `"config/tillr/loops/code-audit.json"` and `"config/tillr/playbooks/code-audit.md"`.

### 1.2 Clarifications on conflict objections and repository conventions

- **No `sorted/unique` package or path exists:** As the worker's conflict objection established, no `sorted/unique` package or path exists in the repository; that earlier phrasing is erroneous wording, not a target path to grant. Separately, as a standing repository convention enforced by `TestCheckDeclarationsCoverSelectionInputs` ([`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go)) and `tools/gate` edge checks, edits to `reads` arrays in `tools/gate/checks/*.json` and [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) keep entries lexicographically sorted and deduplicated.
- **Shard sandbox policy seam:** [`tools/gate/checks/go-test-tillr-cli.json`](../../tools/gate/checks/go-test-tillr-cli.json), [`tools/gate/checks/go-test-tillr-store.json`](../../tools/gate/checks/go-test-tillr-store.json), and [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) invoke `tillr-gate shards ... --landlock`. Their per-shard Landlock policy is built by `landlockOptsFor` in [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go), `ResolveLandlockEdgePaths` in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go), and `landlock.BuildPolicy` in [`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go), and their edge regressions live in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) (`TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards`) — not solely `buildInvocationLandlockPolicy` in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go).

---

## 2. Remaining Landlock read grants and check declarations (`D-RLG1`)

### 2.1 Scoped edge grants in `tools/gate/go-test-edges.json`

1. **`github.com/mschulkind-oss/tillr-drain/keep` (`tools/statemap/`):**
   - `buildDrainBinary` in [`tools/tillr-drain/keep/keep_test.go`](../../tools/tillr-drain/keep/keep_test.go) executes `go build` in `tools/tillr-drain`, whose [`go.mod`](../../tools/tillr-drain/go.mod) replaces `github.com/mschulkind-oss/tillr/tools/statemap => ../statemap` and whose `internal/domainpolicy` imports `tools/statemap/spec`.
   - Under `"github.com/mschulkind-oss/tillr-drain/keep"`, add `"tools/statemap/"` to `reads` in lexicographical sorted/unique order and add `read_tests["tools/statemap/"]` scoped to the exact 12 drain-building tests already listed in `build_tests["github.com/mschulkind-oss/tillr-drain"]`:
     - `TestJustTillrRestartEndToEndRecordsRequestAndQuietsAlert`
     - `TestKeeperPropagatesInstallRootToLoopAndGateAdapter`
     - `TestRestartDrainWaitsForSlowLoopExitThenBuildsAndRelaunches`
     - `TestRestartInConsumerUsesPathProgramsWithoutTillrBuild`
     - `TestRestartRebuildsFromHeadAndPreservesPolicyAndLanes`
     - `TestRestartRefusesBeforeStoppingWhenPathDoesNotResolveBuiltBinaries`
     - `TestRestartStopsSecondLoopFromAnotherBinaryPathAndPackCachedBinary`
     - `TestRestartWhenNoLoopIsRunningUsesRecordedLaunchAndSucceeds`
     - `TestStopAbsentIsNoopAndHelpDoesNotStart`
     - `TestStopLeavesAdoptedLoopAndPreventsSecondKeeper`
     - `TestStopLeavesLaunchedLoopRunning`
     - `TestWaitForKeeperPIDFileFailsFastOnImmediateExit`
2. **`github.com/mschulkind-oss/tillr-drain/drain` (`code-audit` fixtures):**
   - `codeAuditLoop` in [`tools/tillr-drain/drain/code_audit_test.go`](../../tools/tillr-drain/drain/code_audit_test.go) reads `config/tillr/loops/code-audit.json` (`auditsched.DefaultCodeAuditConfigRelPath`) and `config/tillr/playbooks/code-audit.md` directly from the checkout (`filepath.Join("..", "..", "..", rel)`).
   - Under `"github.com/mschulkind-oss/tillr-drain/drain"`, add `"config/tillr/loops/code-audit.json"` and `"config/tillr/playbooks/code-audit.md"` to `reads` in lexicographical sorted/unique order and add `read_tests` entries for both paths scoped to the exact four top-level tests calling `codeAuditLoop`:
     - `TestCodeAuditCountReportsRewrittenAnchor`
     - `TestCodeAuditRunFailuresAreErrors`
     - `TestDetachedAuditErrorIsReportedAndNotFatal`
     - `TestDetachedAuditEveryTenLandingsTakesNoLane`
   - Verified via `rg -n '^func Test|codeAuditLoop' tools/tillr-drain/drain/code_audit_test.go` on `00f0e34d5210fdb0e2f1a71a835a2b80c0763852`: the fifth test in that file (`TestFileCodeAuditFindingRequest`) does not call `codeAuditLoop` or read those shipped files.

### 2.2 Outer heavy-check `reads` declarations (sorted and unique)

Both [`tools/gate/checks/go-test-tillr-cli.json`](../../tools/gate/checks/go-test-tillr-cli.json) and [`tools/gate/checks/go-test-tillr-store.json`](../../tools/gate/checks/go-test-tillr-store.json) omit inputs already declared in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json):

1. In [`tools/gate/checks/go-test-tillr-cli.json`](../../tools/gate/checks/go-test-tillr-cli.json), add `"config/tillr/charters/"` and `"tools/tillr-watch/"` to `reads`, preserving lexicographical sorted/unique order (covering the doctor charter tests, `TestDoctorAcceptsProducerWatchRules`, and `buildHandoffBins` building `tillr-watch`).
2. In [`tools/gate/checks/go-test-tillr-store.json`](../../tools/gate/checks/go-test-tillr-store.json), add `"config/tillr/charters/"` and `"tools/tillr-view/"` to `reads`, preserving lexicographical sorted/unique order (covering the store charter tests and `TestInitAloneSupportsEveryReadFace` building `tillr-view`).
3. [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) already carries all 40 sorted/unique reads including `tools/statemap/`, `config/tillr/loops/code-audit.json`, and `config/tillr/playbooks/code-audit.md` and needs no change.

---

## 3. Notify temp-socket isolation and least-privilege boundary (`D-RLG2`)

### 3.1 Isolating relay-starting drain tests from `/tmp` fallback

In [`tools/tillr/notify/notify.go`](../../tools/tillr/notify/notify.go), `SocketPath` falls back to `filepath.Join("/tmp", fmt.Sprintf("tillr-%d", os.Getuid()))` whenever `TILLR_NOTIFY_DIR` and `XDG_RUNTIME_DIR` are unset. Under a detached proof whose repository checkout lives under `/tmp`, `landlock.BuildPolicy` omits `/tmp` from `Policy.ReadWrite` (`!isSubpath(repoAbs, "/tmp")`), so any test that invokes `notify.Serve` / `notify.Subscribe` without an admitted `TILLR_NOTIFY_DIR` fails with `permission denied`.

Two tests in `tools/tillr-drain` still call `notify.Serve` and `notify.Subscribe` without setting `TILLR_NOTIFY_DIR`:

1. `TestAnswerConditionFaceClearsWaitersAndWakesLoop` in [`tools/tillr-drain/condition_face_test.go`](../../tools/tillr-drain/condition_face_test.go)
2. `TestAnswerClearsAllWaitersAndNotifiesQueueChanged` in [`tools/tillr-drain/internal/conditionhold/conditionhold_test.go`](../../tools/tillr-drain/internal/conditionhold/conditionhold_test.go)

Isolate both tests by setting `TILLR_NOTIFY_DIR` via `t.Setenv` to an admitted per-test `t.TempDir()`, using `t.Chdir(dir)` and `"."` when `len(filepath.Join(dir, strings.Repeat("0", 21))) > 108`, matching `socketRuntimeDir` in [`tools/tillr-drain/drain/examine_coordinator_test.go`](../../tools/tillr-drain/drain/examine_coordinator_test.go). Neither test is marked `t.Parallel()`, so `t.Setenv` and `t.Chdir` are safe and preserve absolute fixture paths (`configFixture(t)` and `filepath.Join(t.TempDir(), "board.db")`).

### 3.2 Forbidden widenings

- Do **not** change `landlock.BuildPolicy` ([`tools/tillr-gate/internal/landlock/policy.go`](../../tools/tillr-gate/internal/landlock/policy.go)) to grant `/tmp` when `repoRoot` is under `/tmp`.
- Do **not** grant `repoRoot` in `Policy.ReadOnly` or `Policy.ReadWrite`.
- Do **not** widen `ReplaceGraph` beyond `go.mod` and `go.sum` metadata.
- Do **not** leave `"tools/statemap/"` on `tillr-drain/keep` or the `code-audit` files on `tillr-drain/drain` unscoped in `read_tests`.

---

## 4. Regression coverage and in-lane verification (`D-RLG3`)

### 4.1 Policy regressions in `tools/tillr-gate/shards/landlock_edges_test.go`

Extend `TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards` in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go) with cases asserting:

1. `"github.com/mschulkind-oss/tillr-cli"` includes `filepath.Join(repoRoot, "tools/statemap")` in `pol.ReadOnly` (and never grants `repoRoot`), closing the regression omission from `3a11516ae3fd97ded3643107982a9e70771d143c`.
2. `"github.com/mschulkind-oss/tillr-drain/keep"` grants `filepath.Join(repoRoot, "tools/statemap")` for a drain-building test (such as `TestJustTillrRestartEndToEndRecordsRequestAndQuietsAlert`) and denies `filepath.Join(repoRoot, "tools/statemap")` for a non-drain-building test (`TestKeepContractProcessAndStop`).
3. `"github.com/mschulkind-oss/tillr-drain/drain"` grants `filepath.Join(repoRoot, "config/tillr/loops/code-audit.json")` and `filepath.Join(repoRoot, "config/tillr/playbooks/code-audit.md")` for `TestDetachedAuditEveryTenLandingsTakesNoLane` and denies both for an unrelated drain test (`TestWhaleDutyActorAddressesForegroundHandoff`).

### 4.2 In-lane verification boundary

Whole-module `tillr-gate shards` invocations are refused inside a lane worker by [`tools/tillr-run/shims/lib/go.sh`](../../tools/tillr-run/shims/lib/go.sh) and `CheckCachedWorkerRefusal` in `tools/tillr-gate/shards`. Full `go-test-tillr-cli`, `go-test-tillr-store`, and `go-test-tillr-drain` runs belong to the landing gate / post-land heavy proof outside the lane worker. Inside the lane, verify with:

1. `go test -C tools/tillr-gate ./shards -run TestShardsLandlockPolicy`
2. `go test -C tools/tillr-gate ./goaffected -run 'TestEdgesFileHonestAndEnvRead|TestCheckDeclarationsCoverSelectionInputs'`
3. `go test -C tools/gate ./...`
4. `go test -C tools/tillr-drain . -run TestAnswerConditionFaceClearsWaitersAndWakesLoop` and `go test -C tools/tillr-drain ./internal/conditionhold -run TestAnswerClearsAllWaitersAndNotifiesQueueChanged`
5. Real single-test Linux Landlock execution via `tillr-gate landlock-exec` (using a `runCachedGroupWithLandlock`-equivalent policy):
   - one `tools/tillr-drain/keep` drain-building test on a fresh empty `TILLR_TESTBIN_CACHE_DIR` / cold build,
   - one `tools/tillr-drain/drain` `codeAuditLoop` test (`TestDetachedAuditErrorIsReportedAndNotFatal` or `TestDetachedAuditEveryTenLandingsTakesNoLane`),
   - both notify-isolated condition tests under a policy omitting `/tmp` from `ReadWrite` and with `TILLR_NOTIFY_DIR` and `XDG_RUNTIME_DIR` cleared in the outer environment.
6. `just format`, `just pack-sync`, and `go run -C tools/tillr ./cmd/pack-sync-check` so [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirrors all changed files in `tools/tillr-gate/` and `tools/tillr-drain/`.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (2026-12-25, synthesized from the operator-filed request and verified repository seams on `00f0e34d5210fdb0e2f1a71a835a2b80c0763852` / `c7a214dbef211571b19d53f1bd8c854f08398214`), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-RLG1"></a>`D-RLG1` | **Add scoped `tools/statemap/` (`tillr-drain/keep`, 12 tests) and `code-audit` (`tillr-drain/drain`, 4 tests) entries to [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), and add the missing sorted/unique outer check reads to [`go-test-tillr-cli.json`](../../tools/gate/checks/go-test-tillr-cli.json) and [`go-test-tillr-store.json`](../../tools/gate/checks/go-test-tillr-store.json).** | Designer (from operator request), 2026-12-25 | Closes every verified remaining Landlock read and outer-check declaration omission across the three checks while preserving per-test least-privilege isolation and avoiding duplicate edits to grants already landed in `9594e617`, `49ad9ae6`, and `3a11516a`. | Leaving `tools/statemap/` or `code-audit` unscoped in `reads`, or omitting the outer check `reads` parity fixes. |
| <a id="D-RLG2"></a>`D-RLG2` | **Isolate `TestAnswerConditionFaceClearsWaitersAndWakesLoop` and `TestAnswerClearsAllWaitersAndNotifiesQueueChanged` with per-test admitted `TILLR_NOTIFY_DIR` (`t.TempDir()` + 108-byte relative-chdir fallback) while keeping `landlock.BuildPolicy` strict.** | Designer (from operator request), 2026-12-25 | Prevents `notify.SocketPath` from falling back to denied `/tmp/tillr-<uid>` during `/tmp`-rooted detached proofs without weakening Landlock's `/tmp`, `repoRoot`, or `ReplaceGraph` boundaries. | Granting `/tmp` when `repoRoot` is under `/tmp`, or relying on ambient `TILLR_NOTIFY_DIR` / `XDG_RUNTIME_DIR`. |
| <a id="D-RLG3"></a>`D-RLG3` | **Lock `tillr-cli`, `tillr-drain/keep`, and `tillr-drain/drain` grants with positive/negative regressions in [`tools/tillr-gate/shards/landlock_edges_test.go`](../../tools/tillr-gate/shards/landlock_edges_test.go), sync `yolo-packs/tillr/`, and verify in-lane via targeted tests plus real single-test `tillr-gate landlock-exec` runs.** | Designer (from operator request), 2026-12-25 | Respects the lane whole-suite shards refusal (`tools/tillr-run/shims/lib/go.sh` and `CheckCachedWorkerRefusal`) while proving both policy resolution and real Linux Landlock execution before the landing/post-land heavy proof runs the whole suites. | Attempting whole-module `tillr-gate shards` inside a lane worker or relying solely on unit-level edge assertions without real `landlock-exec` verification. |
