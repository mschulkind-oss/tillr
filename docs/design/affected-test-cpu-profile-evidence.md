---
title: "Retain per-test, build, and candidate-range evidence in affected-test slowness profiles"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - gate
  - drain
  - profiling
  - slow-check
  - design
summary: "Propagates per-check slowness profiles through tillr-gate run --gate, change-gate, and checks into go-affected (and any check honoring TILLR_GATE_CHECK_PROFILE_OUT), fixes go-affected build/compile accounting within record_version 1, attaches the decoded candidate and selection ranges from gate.change.json during slow-check drift filing/refresh, and stages actionable changed-package reproduction evidence into slow-check repair lanes without altering test selection, correctness checks, CPU budgets, or shared caches."
depends-on:
  - ../reference/operating-rulings.md
  - ../reference/load-invariant-test-budgets-and-slowness-profiling.md
vantage:
  status-chip: true
---

# Retain per-test, build, and candidate-range evidence in affected-test slowness profiles

**Status:** 2026-12-22. Nothing built. Ground truth first verified on `7af84da17881` and rechecked at `58beeba4fb17`; on 2026-12-22, `git diff --quiet 7af84da17881 58beeba4fb17 -- tools/tillr-gate tools/gate/change_gate.go tools/tillr-drain/internal/gatespans tools/tillr-drain/drain/steps.go` exited `0`, so the diagnosed implementation surfaces are unchanged.

> **In short.** Affected-test slowness profiles arrive empty in generated `slow-check-*` repair lanes because `tillr-gate checks` never collects per-check profile sidecars, `tillr-gate run --gate` overwrites the run's slowness profile with a single outer wrapper stub, and `tillr-drain` discards the originating candidate's changed-path range when filing and staging repairs. Propagating inner check profiles under a single-writer contract, counting real Go build/compile invocations, and carrying the originating candidate range into the staged profile and brief restores actionable diagnostic evidence without changing test selection, correctness checks, CPU budgets, or shared caches.

**Why it matters.** A 2026-12-22 measurement of the 20 newest code-touching `gate.timing.jsonl` runs recorded `go-affected` at 3,571,856 CPU ms total (ahead of `go-vet` at 1,196,017 CPU ms and `go-build` at 654,704 CPU ms), with 12/20 runs above the 120,000 CPU ms pre-gate dividing line. Yet the generated `slow-check-go-affected-2` repair lane stalled with `top_tests: []`, all-zero `builds`, and a no-change checkout that selected zero tests — blocking the existing performance repair from naming any hotspot.

**The shape.** Language-agnostic inner profile propagation across `tillr-gate run --gate` → `change-gate` → `checks` → check sidecars (`TILLR_GATE_CHECK_PROFILE_OUT`), accurate `go-affected` build/compile accounting in `BuildsProfile`, and provenance-accurate profile selection, `candidate_range` attachment from `gate.change.json`, non-clobbering refresh, and changed-package reproduction guidance in `tillr-drain` slow-check filing and staging.

**Cost.** Adds one optional `--profile-out` flag on `tillr-gate checks`, forwards `TILLR_GATE_PROFILE_OUT` through `change-gate`, and adds optional `omitempty` fields (`compile_ms`, `compiled_packages`, `candidate_range`) inside the existing `record_version: 1` slowness profile schema. Zero changes to test selection, correctness checks, `config/tillr/gate-policy.json` budgets, Landlock policies, or shared Go caches.

**Start at [Section 2](#2-propagating-inner-check-profiles-through-the-gate-d-ape1-d-ape2)** — the single-writer profile handoff through `run --gate`, `change-gate`, and `checks`.

**Needs your ruling:** None. All decisions below are **designer's decisions** (synthesized from the filed request under standing [operating rulings](../reference/operating-rulings.md) and [load-invariant test budgets and slowness profiling](../reference/load-invariant-test-budgets-and-slowness-profiling.md)), not owner rulings; the owner may overturn any entry in [Section 6](#6-decision-ledger).

**Reads with:** [`affected-test-cpu-profile-evidence-plan.md`](./affected-test-cpu-profile-evidence-plan.md) (the two-slice implementation plan), [Load-invariant test budgets and slowness profiling](../reference/load-invariant-test-budgets-and-slowness-profiling.md) (canonical two-plane budget and profile contract), and [Roadmap](../roadmap.md#milestone-2-active-consumer-bugs-and-unattended-drain-polish) (Milestone 2 routing).

---

## 1. Diagnosis on `7af84da17881`

Every ordinary candidate gate runs through [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) (`startOrAttachDetachedGate`) → [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go) (`gate` adapter) → [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go) (`runFace --gate tillr-gate --gate-arg change-gate ...`) → [`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) (`changeGateFace`) → [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) (`checksFace --fast-tree --scope-to-change ...`) → [`tools/tillr-gate/goaffected/cli.go`](../../tools/tillr-gate/goaffected/cli.go) (`Run`).

Direct inspection of `7af84da17881` establishes three compounding defects along this path:

1. **Ordinary candidate gates never collect or keep inner per-check profiles.**
   - `checksFace` in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) never initializes `options.profileCollector` and accepts no `--profile-out` flag. In [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go), `RunWith` injects `TILLR_GATE_CHECK_PROFILE_OUT` (`checkProfileEnv`) into check subprocesses only when `options.profileCollector != nil`. Consequently, `goaffected.Run` receives an empty `ProfilePath` and skips `WriteProfileAtomic`, discarding every per-test duration, parallelism count, and build/cache count already parsed from `go test -json` inside `RunSelectedTests` ([`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go)).
   - Even if `checksFace` emitted a profile, `runFace` in [`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go) executes `RunGate` ([`tools/tillr-gate/gate.go`](../../tools/tillr-gate/gate.go)) for `--gate` programs without threading `options.profileCollector`, receives an outer verdict containing only `check_id: "gate:tillr-gate"` (plus any stalled checks), and unconditionally writes `<runDir>/gate.slowness-profile.json` from that outer stub.
   - When `loadSlownessProfileSnapshot` in [`tools/tillr-drain/internal/gatespans/slow_check_drift.go`](../../tools/tillr-drain/internal/gatespans/slow_check_drift.go) later searches `<runDir>/gate.slowness-profile.json` for `check_id == "go-affected"`, no entry matches; it falls through to synthesizing a timing-only stub with `top_tests: []`, all-zero `builds`, and `structural_findings: []`.

2. **`go-affected` build counts conflate shard invocations with compiler invocations and omit compile timing.**
   - In `RunSelectedTests` ([`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go)), `BuildsProfile.GoBuildInvocations` is set to `len(invocations)`. For sharded packages pre-compiled once via `compileGoAffectedTestBinary` (`go test -c ...`), four test shards produce `go_build_invocations: 4` despite only one compilation (and invocations skipped via `tvStore.HasReusablePass` can also inflate the count), while the compilation duration of `compileGoAffectedTestBinary` is not recorded at all.

3. **Slow-check filing, refresh, and lane staging discard the originating candidate range and allow provenance drift.**
   - Every `tillr-loop gate` execution already writes `<runDir>/gate.change.json` (by default `<root>/.tillr/loop/<runID>/gate.change.json`, derived by `DeriveChange` in [`tools/tillr-gate/change.go`](../../tools/tillr-gate/change.go) and written via `tillr-gate change --output` in [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go)), carrying `base_sha`, `head_sha`, `tree_sha`, and `changed_paths`. Yet `rg -n 'gate\.change\.json' tools/tillr-drain/internal/gatespans` returned zero matches on `7af84da17881` (2026-12-22): `slow_check_drift.go` never reads `gate.change.json`, never persists the originating changed-path range in `<root>/.tillr/profiles/<itemID>.json`, and never surfaces it in `formatSlowCheckCriteria` or `StageSlowProfile`.
   - Because generated `slow-check-*` repair lanes branch from current `main` (`HEAD == base_sha`), running `go-affected --base <base> --head HEAD` in that unmodified worktree computes an empty `git diff` and selects zero packages (`go-affected: no affected tillr Go test packages`).
   - Additionally, `loadSlownessProfileSnapshot` returns the first profile entry matching `c.CheckID == checkID` without requiring `execution == "ran"` or preferring detailed evidence over empty entries, does not return the matched `sourceRunID` to `fileOrRefreshSlowCheckSlice` (causing `storelog.FixerLogsKind` events to attribute an older profile to `latestObs.runID`), overwrites an existing detailed item profile if a later refresh synthesizes an empty stub, and never updates an open item's stale `reduce-check-slowness` criterion text when detailed profile data arrives.

---

## 2. Propagating inner check profiles through the gate (`D-APE1`, `D-APE2`)

### 2.1 Language-agnostic profile handoff across `run --gate` → `change-gate` → `checks` (`D-APE1`)

To preserve [Operating ruling 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), profile collection remains completely language-agnostic: `tillr-gate` never parses Go-specific output inside `checksFace` or `runFace`; it passes the existing `TILLR_GATE_CHECK_PROFILE_OUT` sidecar contract to any check command and propagates the resulting `SlownessProfile` upward through `TILLR_GATE_PROFILE_OUT`.

- **`checksFace` ([`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go)):**
  - Accepts an optional `--profile-out` flag (default empty).
  - Resolves `profileOutPath` with precedence: `--profile-out`, then `strings.TrimSpace(os.Getenv(gateProfileOutEnv))` (`TILLR_GATE_PROFILE_OUT`).
  - Whenever `profileOutPath != ""`, initializes `options.profileCollector = newSlownessProfileCollector()` before calling `RunWith`, so `RunWith` hands every executed check its own private temporary `TILLR_GATE_CHECK_PROFILE_OUT` sidecar, ingests valid sidecars into `options.profileCollector`, and removes each temp file via `defer os.Remove`.
  - Inside `if verdict.Kind != ""` after `payload` (`VerdictPayload`) is finalized (including skipped checks and `WallMS`), if `profileOutPath != ""`, reads `test_budgets` policy from `*root` (warning to stderr and falling back to an empty policy on error, identical to `runFace`), resolves `runID` (`verdict.CorrelationID`, else `os.Getenv("TILLR_RUN_ID")`), builds `SlownessProfile` via `BuildSlownessProfile`, and writes it atomically via `writeSlownessProfileAtomic`. Write failures warn to stderr and never alter the gate exit code or verdict.
- **Both `change-gate` implementations ([`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go) and [`tools/gate/change_gate.go`](../../tools/gate/change_gate.go)):**
  - Add `TILLR_GATE_PROFILE_OUT` (and `TILLR_GATE_CHECK_PROFILE_OUT`) to `gateHandoffs` so `checkEnvironment()` / `checkEnvironmentFrom()` strips them from helper invocations (`supportsChangeScope` / `supportsChangeScopeWith`, `warmTrimmedGoCache` / `warmTrimmedGoCacheWith`).
  - In `changeGateFace` ([`tools/tillr-gate/change_gate.go`](../../tools/tillr-gate/change_gate.go)) and `runChangeGate` ([`tools/gate/change_gate.go`](../../tools/gate/change_gate.go)), read `profileOut := strings.TrimSpace(os.Getenv("TILLR_GATE_PROFILE_OUT"))` (or `getEnv`) and explicitly append `TILLR_GATE_PROFILE_OUT=<profileOut>` to the `checks` child environment when non-empty.
  - Individual check subprocesses invoked by `checks` continue to have `gateProfileOutEnv` and `checkProfileEnv` stripped by `privateCheckEnv` / `checkEnvWithStripped` in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) so no check ever observes or writes the aggregate profile path directly.
- **`runFace --gate` and `RunGate` ([`tools/tillr-gate/main.go`](../../tools/tillr-gate/main.go), [`tools/tillr-gate/gate.go`](../../tools/tillr-gate/gate.go)):**
  - **One-writer rule:** `runFace` remains the sole writer of `profileOutPath` (`--profile-out` > `TILLR_GATE_PROFILE_OUT` > `<dir of --output>/gate.slowness-profile.json`). The `--gate` child never writes directly to `profileOutPath`.
  - When `*gateProgram != ""` and `profileOutPath != ""`, `runFace` passes a private per-run path `GateProgram.InnerProfilePath = filepath.Join(logs, "inner.slowness-profile.json")` to `RunGate`.
  - `runGateProgram` removes any pre-existing `InnerProfilePath` before spawning the `--gate` subprocess (mirroring its existing `fastPath` cleanup) and sets `TILLR_GATE_PROFILE_OUT=<InnerProfilePath>` in the child environment via `withEnvVar(cmd.Env, gateProfileOutEnv, program.InnerProfilePath)`.
  - After `RunGate` finishes, `runFace` reads `InnerProfilePath` (and removes the temporary file via `defer os.Remove` once consumed) and calls a pure merge helper `mergeGateSlownessProfile(outerVerdict, runID, policy, collector, innerProfile, now)`:
    - **Pure decision:** If `innerProfile` is present, has `Kind == SlownessProfileKind`, and has `len(innerProfile.Checks) > 0`, return a `SlownessProfile` carrying `innerProfile.Checks` with `RecordVersion: SlownessProfileVersion`, `Kind: SlownessProfileKind`, `VerdictID: outerVerdict.VerdictID`, `RunID: runID`, and `GeneratedAt: now`.
    - Otherwise (external `--gate` program that emits no profile, missing file, or zero inner checks), return `BuildSlownessProfile(outerVerdict, runID, policy, collector, now)` unchanged. If `InnerProfilePath` existed on disk but failed JSON decoding, emit a warning to stderr and fall back without changing the verdict.
- **Stale artifact cleanup in `tillr-drain` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)):**
  - `startOrAttachDetachedGate` adds `gatespans.SlownessProfileFile` (`gate.slowness-profile.json`) to the slice of preceding gate measurement files removed before launching a fresh detached gate, preventing a retried gate on the same `runID` from exposing an interrupted attempt's profile.

### 2.2 Accurate `go-affected` build and per-test profiling (`D-APE2`)

Inside `RunSelectedTests` ([`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go)) and [`tools/tillr-gate/internal/profile/profile.go`](../../tools/tillr-gate/internal/profile/profile.go), preserve `record_version: 1` compatibility while fixing build accounting and adding optional compile timing:

- **Pure aggregation (`buildGoAffectedCheckProfile`):** Separate profile aggregation from command execution into a pure helper taking `(selected, invocations, results, compiledPackages, cachedCount)`.
- **Build counts (`BuildsProfile`):**
  - `GoBuildInvocations` counts **actual Go build/compile invocations**: each `compileGoAffectedTestBinary` (`go test -c`) execution counts as `1`, plus each uncompiled `go test -json` invocation that actually ran (excluding invocations satisfied before subprocess launch by shared-verdict reuse `tvStore.HasReusablePass`). Sharded invocations that execute an already-compiled binary via `go tool test2json` do **not** increment `GoBuildInvocations` again.
  - `CachedPackages` counts selected packages satisfied from Go's test cache or reused verdicts; `UncachedPackages` equals `max(0, len(selected)-cachedCount)`.
  - Additive optional fields on `BuildsProfile` (`omitempty`, backward-compatible with `record_version: 1` readers; mirrored in `SlownessBuildsProfile` in [`tools/tillr-drain/internal/gatespans/slow_check_drift.go`](../../tools/tillr-drain/internal/gatespans/slow_check_drift.go)):
    - `compile_ms` (`int64`, `omitempty`): sum of measured `compileGoAffectedTestBinary` durations across compiled packages in milliseconds.
    - `compiled_packages` (`[]CompiledPackageProfile`, `omitempty`): per-package compile records (`package`, `compile_ms`, `shards`, sorted by descending `compile_ms`, then ascending `package`).
- **Top-test ordering:** Sort `TopTests` so uncached executed tests (`Cached == false`) precede cached entries, then descending `ElapsedMS`, then ascending `Package`, then ascending `Test`. This guarantees slow executed tests are never displaced from `policy.TopSlowestTests` (default `10`) by cached entries.
- **Non-zero exit preservation:** When `go-affected` fails a test or a package compilation after `compileGoAffectedTestBinary` runs, `WriteProfileAtomic` (in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go)) still executes before returning a non-zero exit code so slow failing or compile-heavy runs retain their evidence.

---

## 3. Candidate-range preservation and slow-check staging (`D-APE3`, `D-APE4`, `D-APE5`)

### 3.1 Provenance-accurate profile selection and `candidate_range` attachment (`D-APE3`)

In [`tools/tillr-drain/internal/gatespans/slow_check_drift.go`](../../tools/tillr-drain/internal/gatespans/slow_check_drift.go):

- **Pure selection (`selectSlownessProfileSnapshot`):** Given the executed observations newest-first (`obs`), return `(rawBytes, checkProf, sourceRunID, isSynthetic)`:
  1. **Pass 1 (detailed executed profile):** Pick the newest observation whose `<runDir>/gate.slowness-profile.json` decodes cleanly and contains an entry with `c.CheckID == checkID && c.Execution == GateExecutionRan` and detailed evidence (`hasDetailedEvidence(c)`: `len(c.TopTests) > 0 || c.Builds.GoBuildInvocations > 0 || c.Builds.CompileMS > 0 || len(c.Builds.TestSubprocessBuilds) > 0 || len(c.StructuralFindings) > 0`).
  2. **Pass 2 (any executed real profile):** If Pass 1 finds none, pick the newest valid `gate.slowness-profile.json` containing `c.CheckID == checkID && c.Execution == GateExecutionRan`.
  3. **Pass 3 (timing-only fallback):** Only if no observation in `obs` has a real profile for `checkID`, synthesize the minimal `SlownessProfile` from `obs[0]` and mark `isSynthetic = true`.
- **Truthful run attribution:** Pass `sourceRunID` (never a disagreeing `latestObs.runID`) to `withTraceSlowSnapshot`, `candidate_range` loading, and the `storelog.FixerLogsKind` event payload (`run_id: sourceRunID`, plus `latest_run_id: latestObs.runID` when they differ). Keep the second caller `evaluateOverBudgetPackages` passing `sourceRunID = runID`, `latestRunID = runID`, and `isSynthetic = false`.
- **Originating `candidate_range` attachment (additive `omitempty` field on `SlownessProfile`, `record_version: 1`):**
  - Read `<runDir>/gate.change.json` (`filepath.Join(drainmodel.RunDir(root, sourceRunID), "gate.change.json")`, written by `tillr-gate change --output` in [`tools/tillr-loop/loop/loop.go`](../../tools/tillr-loop/loop/loop.go)). This file is a `gate.change` record envelope, not a bare change payload: decode the envelope, require `kind == "gate.change"`, and then decode its `payload` into the change fields (`base_sha`, optional `upstream_base_sha`, `head_sha`, and `changed_paths`). Parse the `packages[].import_path` entries from `checks[checkID].go_affected` (`GateCheckMeasurement.GoAffected`) in `sourceRunID`'s `gate.timing.jsonl` measurement when present.
  - Preserve both ranges represented by a fork/rebase change. `base_sha` remains the candidate's declared base, while optional `upstream_base_sha` names the base used by `DeriveChange` to compute `changed_paths`; the effective path-selection range is therefore `upstream_base_sha..head_sha` when present and `base_sha...head_sha` otherwise (matching the gate's existing two-dot versus three-dot inputs). Never label a fork's upstream-derived path list as plain `base_sha..head_sha`.
  - Attach an additive `candidate_range` object to the stored profile JSON (and preserve both `candidate_range` and the new `Builds` fields when `rewriteProfileBytes` in [`tools/tillr-drain/internal/gatespans/slow_check_slices.go`](../../tools/tillr-drain/internal/gatespans/slow_check_slices.go) rewrites scoped slice profiles):
    ```json
    {
      "run_id": "run-...",
      "base_sha": "<candidate-base-commit>",
      "upstream_base_sha": "<fork-selection-base-commit>",
      "head_sha": "<commit>",
      "changed_paths": ["tools/tillr-drain/drain/loop.go"],
      "changed_paths_total": 1,
      "changed_paths_truncated": false,
      "selected_packages": ["github.com/mschulkind-oss/tillr-drain/drain"]
    }
    ```
    `upstream_base_sha` is omitted for an ordinary candidate, exactly as it is omitted from the `gate.change` payload.
  - **Bounds (defaults with units):** Cap the profile's retained `changed_paths` at `64` paths (sorted lexicographically) and retained `selected_packages` at `64` packages (deduplicated and sorted lexicographically). `changed_paths_total` describes the original path-list cardinality, while `changed_paths` is only the retained bounded subset; when those differ, set `changed_paths_truncated: true`. In all staging and criterion text, call the latter the **retained list**, never the **full list**. `selected_packages` comes from `go_affected.packages` first, then falls back to a sorted, deduplicated set from `TopTests` when that sidecar is absent; a partial or unreadable timing record does not discard a valid change record.
  - **Degenerate inputs:** If `gate.change.json` is absent, unreadable, has a non-`gate.change` kind, or has empty `changed_paths`, omit `changed_paths` cleanly and still populate `run_id` and any `selected_packages` available from `gate.timing.jsonl` or `TopTests`; never fail slow-check filing because the change record is missing or malformed.

### 3.2 Non-clobbering profile refresh and criterion synchronization (`D-APE4`)

In `fileOrRefreshSlowCheckSlice` ([`tools/tillr-drain/internal/gatespans/slow_check_drift.go`](../../tools/tillr-drain/internal/gatespans/slow_check_drift.go)):

- **Never clobber detailed evidence with a synthetic stub:** When refreshing an already-open `slow-check-*` item, if the incoming snapshot has `isSynthetic == true`, inspect the existing `<root>/.tillr/profiles/<openID>.json`. If the existing file decodes with `hasDetailedEvidence` true for `checkID`, retain the existing profile file untouched and still append the `storelog.FixerLogsKind` observation event.
- **Refresh stale criterion text when detailed evidence arrives:** When refreshing an open `slow-check-*` item with a non-synthetic detailed snapshot (or when the existing stored profile lacked detailed evidence and the new snapshot supplies it), re-render the `reduce-check-slowness` criterion via `formatSlowCheckCriteria` and update it inside the same `WriteTx` using [`item.SetCriterionText`](../../tools/tillr-item/item/criterion_text.go) (`tx, openID, SlowCheckCriterion, updatedText`). If `SetCriterionText` returns `item.ErrCriterionMissing` (for example, an operator edited or renamed criteria on the open item), ignore that error and keep the profile refresh non-fatal.
  - **One-writer rule:** `fileOrRefreshSlowCheckSlice` inside `s.WriteTx` is the single writer for `<root>/.tillr/profiles/<itemID>.json` and the `reduce-check-slowness` criterion refresh of open generated `slow-check-*` items.

### 3.3 Staging actionable candidate-range reproduction evidence into repair lanes (`D-APE5`)

The generated `slow-check-*` repair lane continues to stage its git worktree on current `main` (`baseSHA = mainSHA`) so the repair commit lands cleanly on `main` and its own candidate gate verifies its own diff normally. To prevent the repair worker from hitting a zero-selection no-change checkout:

- **`StageSlowProfile` ([`tools/tillr-drain/internal/gatespans/slow_check_drift.go`](../../tools/tillr-drain/internal/gatespans/slow_check_drift.go), called by [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)):**
  - Continues copying `<root>/.tillr/profiles/<itemID>.json` into `<durableDir>/slowness-profile.json` and naming that path in Facts carried.
  - Parses `candidate_range` and the primary check's `builds` / `top_tests` summary from the staged JSON and includes in Facts carried:
    1. The originating `run_id` and candidate `base_sha..head_sha` (abbreviated to 12 hex characters when 40-char SHAs); when `upstream_base_sha` is present, separately name the path-selection range as `upstream_base_sha..head_sha` so the fork/rebase provenance is not misreported.
    2. Up to 10 sample paths from the retained `changed_paths`, noting `changed_paths_total` when larger and explicitly distinguishing this bounded sample and the retained list from the original `gate.change` path list; likewise label the retained `selected_packages` as bounded evidence.
    3. For `go-affected` (or when `changed_paths` is non-empty), state that this repair worktree starts on `main` with an empty diff against `base_sha` and render a shell-quoted, space-separated `tillr-gate go-affected --root "$PWD" --changed <path1> <path2> ...` command (matching [`tools/tillr-gate/goaffected/cli.go`](../../tools/tillr-gate/goaffected/cli.go)). Label the command **exact originating-selection command** only when `changed_paths_truncated == false` and every original path is inline; otherwise label it **sample command (incomplete)** and never claim that it reproduces the originating selection. The staged `slowness-profile.json` remains a pointer only to the retained list (at most 64), not to a full list.
    4. For exact reproduction, first recover the original list from the originating run's `gate.change.json` payload when that record remains available. If it does not but both recorded range endpoints are reachable, re-run the gate's selection-range name-only diff: `<upstream_base_sha>..head_sha` when `upstream_base_sha` is present, otherwise `<base_sha>...head_sha`. If neither source is available, state that the exact original path list and exact originating-selection reproduction are unavailable. Verify individual speedups with targeted `go test -json -run <pattern> <pkg>` after obtaining a complete list.
- **Truncation-aware rendering:** `formatStagedSlowProfileFacts` and `formatSlowCheckCriteria` must not infer completeness from a non-empty retained list: branch on `changed_paths_total`, the retained length, and `changed_paths_truncated`; their tests cover a 10-or-fewer complete list, an inline sample from a complete retained list larger than 10, and an originally truncated list recovered from neither source.
- **`formatSlowCheckCriteria`:**
  - Includes build/compile evidence (`go_build_invocations`, `cached_packages`, `uncached_packages`, `compile_ms` when > 0, and top `compiled_packages` when present) in the `- Redundant builds:` / build summary line so compile-dominated runs surface even if `test_subprocess_builds` is empty.
  - Includes the originating `candidate_range` summary (`run_id` and changed-path count / sample paths) when available.

---

## 4. State ownership, concurrency, failure modes, and invariants

### 4.1 One-writer ownership and pure vs. effectful split

| State artifact | Single writer | Pure decision | Effectful shell |
| :--- | :--- | :--- | :--- |
| Check profile sidecar (`TILLR_GATE_CHECK_PROFILE_OUT`) | Executed check process (`go-affected`, `shards`, or other adapter) | `buildGoAffectedCheckProfile` in `goaffected/runner.go` | `WriteProfileAtomic`; `RunWith` cleans up temp file via `defer os.Remove` |
| Inner gate profile (`<logs>/inner.slowness-profile.json`) | `checksFace` (when launched by `runFace --gate`) | `BuildSlownessProfile` in `tillr-gate/profile.go` | `writeSlownessProfileAtomic`; `runFace` removes after read |
| Run profile (`<runDir>/gate.slowness-profile.json`) | `runFace` (or `checksFace` only when invoked directly with `--profile-out`/`TILLR_GATE_PROFILE_OUT`) | `mergeGateSlownessProfile` in `tillr-gate/profile.go` | `writeSlownessProfileAtomic`; `startOrAttachDetachedGate` clears stale file before launch |
| Item profile (`<root>/.tillr/profiles/<itemID>.json`) & `reduce-check-slowness` criterion | `fileOrRefreshSlowCheckSlice` under `store.WriteTx` | `selectSlownessProfileSnapshot`, `hasDetailedEvidence`, `buildCandidateRange`, `formatSlowCheckCriteria` | `writeAtomicFile`, `item.SetCriterionText`, `tx.Append` |
| Worker scratch copy (`<durableDir>/slowness-profile.json`) | `StageSlowProfile` during `LaneStager.Stage` | `formatStagedSlowProfileFacts` | `os.WriteFile` into per-run durable scratch |

### 4.2 Trigger, concurrency, existing state, and failure modes

- **Trigger:** Profile collection runs on every `tillr-gate run` and every `tillr-gate checks` invoked with `--profile-out` or `TILLR_GATE_PROFILE_OUT` (which now includes every ordinary candidate gate via `run --gate` → `change-gate` → `checks`). Slow-check drift evaluation continues to trigger on every `RecordGateTiming` call in [`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../tools/tillr-drain/internal/gatespans/gate_timing.go).
- **Concurrency & ordering:** Concurrent candidate gates write strictly to distinct per-run `<runDir>` and `<logs>` directories; atomic temp-file + `os.Rename` prevents partial reads. Concurrent `EvaluateSlowCheckDrift` calls serialize item profile and criterion updates inside SQLite `s.WriteTx`, and `writeAtomicFile` writes atomically so `StageSlowProfile` never observes a half-written JSON file.
- **Existing state on ship day:** Already-stored `<root>/.tillr/profiles/<itemID>.json` files lacking `compile_ms`, `compiled_packages`, or `candidate_range` remain valid `record_version: 1` JSON and decode cleanly with zero-value optional fields. Existing open `slow-check-go-affected-*` items with empty synthetic profiles heal automatically on the next over-budget gate run because `fileOrRefreshSlowCheckSlice` overwrites the empty profile and updates `reduce-check-slowness` via `item.SetCriterionText`.
- **Failure paths:** Every profile I/O or decode failure (sidecar missing/corrupt, inner profile corrupt, `gate.change.json` missing, `writeSlownessProfileAtomic` error, `SetCriterionText` returning `ErrCriterionMissing`) degrades gracefully with a stderr warning or clean omission and **never** alters a gate verdict, blocks landing, or crashes `RecordGateTiming`.
- **Pack mirror parity:** Because `tools/tillr-gate` and `tools/tillr-drain` are mirrored under `yolo-packs/tillr/files/local/share/tillr/` (`pack-sync-test`), every implementation commit that edits either module must run `just pack-sync` so the delivered copies stay byte-identical.
- **Forbidden behavior (preserving unchanged gate semantics):**
  - Never change `go-affected` package/test selection logic, `tools/gate/checks/go-affected.json` reads/command, or Landlock rules.
  - Never skip or weaken any correctness check.
  - Never alter `config/tillr/gate-policy.json` CPU budgets, `pre_gate_budget_ms`, or `wall_target_ms`.
  - Never alter shared Go build/test caches (`GOCACHE`, `GOMODCACHE`, `testverdicts` store) or check out an old candidate SHA into a repair lane's git worktree.
  - Never leak `TILLR_GATE_PROFILE_OUT` or `TILLR_GATE_CHECK_PROFILE_OUT` into `warmTrimmedGoCache`, `supportsChangeScope`, or unrelated check subprocesses (`privateCheckEnv` / `checkEnvWithStripped` strips both).

---

## 5. What done looks like

An operator or automated verification can observe all four outcomes directly:

1. **Ordinary candidate gate emits real inner profiles:** Running `tillr-gate run --output <dir>/gate.verdict.json --gate <tillr-gate> --gate-arg change-gate --gate-arg --base --gate-arg <base> --gate-arg --head --gate-arg <head> --gate-arg --runner --gate-arg <tillr-gate> --gate-arg --logs --gate-arg <dir>/change-logs` on a real changed-package git range writes `<dir>/gate.slowness-profile.json` containing a `check_id: "go-affected"` entry (`execution: "ran"`) with non-empty `top_tests` sorted by slow uncached tests first and accurate non-zero `builds` (`go_build_invocations`, `cached_packages`, `uncached_packages`, and `compile_ms` when sharded pre-compilation ran).
2. **Generated slow-check repair carries real evidence and candidate range:** When `EvaluateSlowCheckDrift` files or refreshes `slow-check-go-affected` from those runs, `<root>/.tillr/profiles/<itemID>.json` contains the real `go-affected` `top_tests`, `builds`, and `candidate_range` (`run_id`, `base_sha`, `head_sha`, `changed_paths`, `selected_packages`), and `storelog.FixerLogsKind` records the exact `sourceRunID` matching the profile.
3. **Repair lane brief is actionable and truthful on a clean `main` checkout:** `StageSlowProfile` stages `slowness-profile.json` into scratch and renders Facts carried naming the originating `run_id`, candidate and (when distinct) path-selection ranges, bounded samples, and a labeled exact or sample `--changed` command. It gives recovery steps for a complete original list; if neither the originating change record nor recorded range remains usable, it explicitly says exact originating-selection reproduction is unavailable rather than treating a retained subset as the full workload.
4. **No behavioral regression outside diagnostics:** Existing `tillr-gate` and `tillr-drain` test suites pass with unchanged test selection, correctness checks, CPU budgets, and shared caches, `just pack-sync` keeps mirrors clean, and a fake-backed regression proves end-to-end profile retention from an actual changed-package range through slow-check filing and staging.

---

## 6. Decision Ledger

All entries below are **designer's decisions** (2026-12-22, synthesized from the filed request under standing operating rulings), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-APE1"></a>`D-APE1` | Propagate per-check slowness profiles language-agnostically via `TILLR_GATE_PROFILE_OUT` (`runFace --gate` → `RunGate` private `inner.slowness-profile.json` → `change-gate` → `checksFace --profile-out` → `RunWith` `TILLR_GATE_CHECK_PROFILE_OUT`), keeping `runFace` as sole writer of `<runDir>/gate.slowness-profile.json`. | Designer's decision from filed request | [Operating ruling 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light); [Load-invariant profiling](../reference/load-invariant-test-budgets-and-slowness-profiling.md#32-per-gate-slowness-profile-gateslowness-profilejson); one-writer ownership | Letting `checksFace` overwrite `<runDir>/gate.slowness-profile.json` directly (races with `runFace`); parsing Go logs inside `tillr-gate` core (violates language-agnostic core). |
| <a id="D-APE2"></a>`D-APE2` | Fix `go-affected` `BuildsProfile.GoBuildInvocations` to count actual `go test -c` compilations plus executed uncompiled `go test -json` runs, sort uncached tests before cached entries in `TopTests`, and add additive `omitempty` `compile_ms` and `compiled_packages` fields within `record_version: 1` (mirrored in `tillr-drain`'s `SlownessBuildsProfile`). | Designer's decision from filed request | Filed request Outcomes; backward compatibility with `tillr-trace slow` and `slow_check_drift.go` | Bumping `record_version` to 2 (unnecessary churn across readers); leaving `go_build_invocations = len(invocations)` (inflates shard runs and reused passes into fake builds). |
| <a id="D-APE3"></a>`D-APE3` | Upgrade `selectSlownessProfileSnapshot` to prefer executed profiles with detailed evidence, return and propagate truthful `sourceRunID`, and attach bounded `candidate_range` (`run_id`, candidate `base_sha`, optional `upstream_base_sha`, `head_sha`, up to 64 `changed_paths`, up to 64 `selected_packages`) from the decoded `gate.change` record envelope and `checks[checkID].go_affected` in `gate.timing.jsonl`, falling back to `TopTests` for selected packages. | Designer's decision from filed request | Filed request Outcomes; `<runDir>/gate.change.json` already exists on every `tillr-loop gate` run; fork/rebase changes use an explicit upstream base | Checking out the old candidate SHA into the repair lane worktree (breaks landing onto `main`); attributing an upstream-derived path list to the candidate base; leaving `latestObs.runID` mismatched with fallback profiles. |
| <a id="D-APE4"></a>`D-APE4` | Refuse to clobber an existing detailed `<root>/.tillr/profiles/<itemID>.json` with a synthetic fallback stub on refresh, and update the open item's `reduce-check-slowness` criterion text via `item.SetCriterionText` when detailed profile evidence arrives. | Designer's decision from filed request | Existing [`item.SetCriterionText`](../../tools/tillr-item/item/criterion_text.go) write path; heals already-open empty `slow-check-*` items automatically | Leaving stale `none recorded` criteria frozen forever on refreshed items; calling `item.EditItem` (resets criterion state and emits full amendment churn on routine timing refreshes). |
| <a id="D-APE5"></a>`D-APE5` | Keep generated `slow-check-*` worktrees branched on `main` and surface the originating `candidate_range` plus labeled exact-or-sample `tillr-gate go-affected --root "$PWD" --changed ...` reproduction guidance, bounded-list recovery steps, and an exact-reproduction-unavailable notice in `StageSlowProfile` (Facts carried) and `formatSlowCheckCriteria`. | Designer's decision from filed request | Existing `--changed [PATH ...]` support in [`tools/tillr-gate/goaffected/cli.go`](../../tools/tillr-gate/goaffected/cli.go); truthful bounded evidence preserves unchanged test selection and landing semantics | Modifying `go-affected` selection rules to behave differently on `slow-check-*` items; presenting 10 or 64 retained paths as a complete original selection. |
