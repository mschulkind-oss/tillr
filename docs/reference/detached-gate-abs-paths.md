---
title: "Detached gate supervisor path normalization"
status: accepted
stage: CURRENT
verified: 2026-12-25
verified_commit: 0ddef6bd5044f76a36273ed7d999c4e95eef8b01
covers:
  - tools/tillr-drain/main.go
  - tools/tillr-drain/loop_options.go
  - tools/tillr-drain/drain/steps.go
  - tools/tillr-drain/drain/detached_gate_relative_root_test.go
  - tools/tillr-drain/loop_options_test.go
tags: [tillr, drain, gate, supervisor, reference]
summary: "How tillr-drain normalizes relative --root, --store, --lane-root, gateDir, specPath, detachedGateSpec path fields, and gate output environment paths with filepath.Abs across loopFace and ProcessSteps.startOrAttachDetachedGate before spawning --tillr-gate-supervisor inside candidate.Worktree."
vantage:
  status-chip: true
---

# Detached gate supervisor path normalization

**Status:** Verified 2026-12-25 against `0ddef6bd5044`. Built on `main` across `8a7b07fcdc80` (CLI normalization and initial regression coverage) and `bca98a874b07` (detached-supervisor normalization and expanded regression coverage). Designer's decisions [`D-DGA1`](#D-DGA1) through [`D-DGA3`](#D-DGA3) (synthesized from the filed request; open to owner overturn) are preserved in [Why it's this way](#why-its-this-way).

`tillr-drain` turns relative repository, store, worktree, and gate-artifact paths into absolute paths with `filepath.Abs` at two boundaries: the `tillr-drain loop` CLI entry point (`loopFace`) and `ProcessSteps.startOrAttachDetachedGate`. Both run before the detached gate supervisor (`--tillr-gate-supervisor`) is spawned with `cmd.Dir` set to the candidate worktree. The supervisor runs inside that worktree, not in the caller's working directory, so a relative path would resolve to the wrong place. With absolute paths, `gate.spec.json`, `gate.face.json`, `gate.done.json`, stdio logs, and gate measurement outputs all resolve to the repository's run directory, even when the loop is started with `--root . --store .tillr/state.db`.

| Component | Lives in |
| :--- | :--- |
| CLI startup normalization (`--root`, `--store`, `--lane-root`) | [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) (`loopFace`) |
| Option source precedence (`resolveStringOption`, `optionEnvName`) | [`tools/tillr-drain/loop_options.go`](../../tools/tillr-drain/loop_options.go) |
| Detached gate launch, spec construction, and supervisor dispatch | [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) (`init`, `detachedGateDir`, `detachedGateSpec`, `ProcessSteps.startOrAttachDetachedGate`, `superviseDetachedGate`) |
| Detached supervisor relative-path regression suite | [`tools/tillr-drain/drain/detached_gate_relative_root_test.go`](../../tools/tillr-drain/drain/detached_gate_relative_root_test.go) |
| CLI relative `--root`/`--store` normalization test | [`tools/tillr-drain/loop_options_test.go`](../../tools/tillr-drain/loop_options_test.go) (`TestLoopStartOptionsPrecedenceAndReporting/relative_root_and_store_normalized_to_abs`) |

**Reads with:** [Restart](./tillr-restart.md) (detached gate supervisor ownership, fault detachment, and restart reattachment), [Gate](./gate.md) (candidate gate contract and exit codes), [Gate test capacity](./gate-test-capacity.md) (detached gate process-priority classes), and [Operating rulings](./operating-rulings.md) (no silent fallbacks).

**Terms:**

- **Detached gate supervisor (`--tillr-gate-supervisor`):** The re-executed `tillr-drain` process that runs one candidate gate and reaps its descendants. It runs in its own session, so the gate can outlive in-place loop restarts and fault exits. `init()` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) dispatches it to `superviseDetachedGate`.
- **Gate directory (`gateDir`):** The per-run directory holding detached gate state (`gate.spec.json`, `gate.face.json`, `gate.done.json`, `gate.detached.json`, `gate.stdout`, and `gate.stderr`), resolved by `detachedGateDir`.
- **Gate spec (`gate.spec.json`):** The JSON file (`detachedGateSpec`) that tells the supervisor what to run. It carries the child command, environment, working directory, store path, and artifact file paths. `startOrAttachDetachedGate` writes it atomically and passes its path as the supervisor's argument.
- **Live face (`gate.face.json`):** The supervisor's liveness record (`detachedGateFace`, `GateFaceFile`). `superviseDetachedGate` writes it atomically to `spec.FaceFile` once it is ready, before closing the readiness pipe.

---

## Invariants and boundaries

- **Two seams, each sufficient for its callers ([`D-DGA1`](#D-DGA1), [`D-DGA2`](#D-DGA2)).** `loopFace` normalizes CLI paths so every downstream loop component receives absolute paths. `ProcessSteps.startOrAttachDetachedGate` normalizes its own inputs again, so Go callers and tests that construct `ProcessSteps` with relative fields get the same guarantee.
- **Loud failure with zero silent fallbacks.** Any `filepath.Abs` error at either seam aborts immediately and never falls back to a relative path. It is a usage error during `loopFace` startup, and an external error (`Externalf`) in `startOrAttachDetachedGate` before `gate.spec.json` is written or a supervisor is spawned.
- **Empty optional fields stay empty.** Normalization skips `filepath.Abs` when `Root`, `Store`, `Worktree`, `LaneRoot`, or `StdinFile` is `""`, so an unset field never becomes the current working directory.
- **Lexical absolutization without symlink resolution.** Both seams call `filepath.Abs`, not `filepath.EvalSymlinks`. Paths that do not exist yet succeed, and symlinked roots keep the spelling the caller supplied.
- **No shared state and no format change.** Normalization runs per invocation, before the atomic spec write and process start. It adds no shared mutable state, no locks, and no changes to the `gate.spec.json`, `gate.face.json`, or `gate.done.json` schemas.

> [!WARNING]
> **Never pass `""` to `filepath.Abs` on optional path fields.** `filepath.Abs("")` resolves to the current working directory, which would turn an unset `Store` or `StdinFile` into a directory path and break callers that intentionally omit `Root`, `Store`, or `StdinFile`.

> [!WARNING]
> **Do not replace `filepath.Abs` with `filepath.EvalSymlinks`.** `EvalSymlinks` fails when `--store` or `gateDir` does not yet exist on disk, and it rewrites symlinked temp roots that callers and tests compare against.

> [!WARNING]
> **Keep `cmd.Dir` at `candidate.Worktree` and normalize every path field in `detachedGateSpec`, not only `specPath`.** Switching `cmd.Dir` to `s.Root` breaks callers with an empty `s.Root` and leaves `Store` and output environment paths relative inside the gate child. Normalizing only `specPath` lets `superviseDetachedGate` read `gate.spec.json` while still writing `gate.face.json`, `gate.done.json`, and stdio logs relative to `candidate.Worktree`.

### What this mechanism does not cover

- **Symlink canonicalization or existence checks:** `filepath.Abs` does not verify that `--store`, `gateDir`, or `Worktree` exists on disk.
- **Gate-directory probes outside the launch path:** `hasDetachedGate` and `hasSettledDetachedGate` read `ProcessSteps.gateRunDir` without normalizing it. They run in the caller's own process, so a relative path resolves against the caller's working directory, and `loopFace` has already made the loop's paths absolute.
- **Detached heavy trunk proofs (`--tillr-heavy-proof`):** Heavy proof supervision and its artifact directory under `<git-common-dir>/tillr-gate/` are covered by [Restart](./tillr-restart.md).

---

## CLI boundary normalization (`loopFace`)

In [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), `loopFace` normalizes startup paths before handing them to downstream loop components ([`D-DGA1`](#D-DGA1)):

1. **`--root`:** After rejecting an empty `--root` (`loop needs --root <repository>`) and non-Linux hosts, `loopFace` calls `filepath.Abs(*root)`. On error, it aborts via `fail(drain.Usagef("resolving --root %q: %v", *root, err))`.
2. **`--store`:** `resolveStringOption` picks the first source that is set, in this order: the `--store` flag, `drain.store` in `.tillr.toml` (joined under `*root`), the `TILLR_DRAIN_STORE` environment variable, then the default `<root>/.tillr/state.db`. `loopFace` then calls `filepath.Abs(*path)`. On error, it aborts via `failStartup(drain.Usagef("resolving --store %q: %v", *path, err))`.
3. **`--lane-root`:** `resolveStringOption` applies the same order to `--lane-root`, with an empty default. When the result is non-empty, `loopFace` calls `filepath.Abs(*laneRoot)` and aborts via `failStartup(drain.Usagef("resolving --lane-root %q: %v", *laneRoot, err))` on error. `resolveLaneRoot(*root, *laneRoot)` runs later, on the normalized values.
4. **Downstream propagation:** Consumers of the root (`AuthorizeCheckoutRoot`, `checkloop.CompileRoot`, `drain.CompileDomainPolicy`, `settings.Read`, `resolveLaneRoot`), the constructed `ProcessSteps`, `LaneStager`, and `LoopConfig`, and the `store` and `lane-root` entries recorded in `PolicyState.StartOptions` all receive the normalized paths.

A relative `--store`, `--lane-root`, or environment value resolves against the working directory of the `tillr-drain` process. A relative `.tillr.toml` value resolves against the repository root.

`failStartup` delegates to `fail` under `--check` and to `failLoopStartup`, which also records a startup fault, during normal loop startup. Either way the loop exits with a usage diagnostic and does not continue with a relative path.

---

## Detached gate launch normalization (`startOrAttachDetachedGate`)

In [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), `ProcessSteps.startOrAttachDetachedGate` normalizes its path inputs before any pre-attach inspection, file cleanup, spec serialization, or process launch ([`D-DGA2`](#D-DGA2)):

1. **Input normalization:** Non-empty `s.Root`, `s.Store`, and `candidate.Worktree` are each normalized with `filepath.Abs`. Any error returns `Externalf(...)` immediately.
2. **Gate directory resolution:** `detachedGateDir(root, storePath, worktree, candidate.RunID)` selects the run directory from the normalized inputs: under the root when there is one, else beside the store, else inside the worktree's `.git`. `filepath.Abs(gateDir)` then runs unconditionally, returning `Externalf(...)` on error.
3. **Pre-attach checks:** `CheckTrunkWorktree(ctx, root)`, consumption of an existing `gate.done.json` (`consumeDone`), and reattachment to a live supervisor (`readDetachedGateFace(gateDir)`) all use the normalized `root` and `gateDir`. A done record or face is used only when its run id, base sha, and head sha match the candidate.
4. **Gate environment and measurement cleanup:** When `root != ""`, `startOrAttachDetachedGate` sets `PI_FORKS_ROOT` to the normalized `root`, clears preceding measurement files under `RunDir(root, candidate.RunID)`, and sets `TILLR_GATE_SPANS_OUT` and `TILLR_FAST_VERDICT_OUT` to absolute paths in that directory.
5. **Candidate arguments and optional stdin:** `candidateArgs` receives a copy of `candidate` whose `Worktree` is normalized, alongside the normalized `root`, so `--worktree` and `--root` in `spec.Argv` are absolute. `--root` is omitted when `root` is empty. A non-empty `stdinFile` would be normalized the same way; the current launch path never sets one, so `spec.StdinFile` is `""`.
6. **Spec serialization and supervisor launch:** `specPath` and every artifact path on `detachedGateSpec` (`StdoutFile`, `StderrFile`, `FaceFile`, `DoneFile`, `DetachedFile`) are joined onto the absolute `gateDir`, while `spec.Store` and `spec.Cwd` hold the normalized `storePath` and `worktree`. `writeJSONAtomic` writes the spec, and the supervisor starts with `specPath` as its argument, `cmd.Dir = worktree`, `TILLR_LOOP_STORE` set to the normalized `storePath`, its own session, and a readiness pipe.
7. **Supervisor execution:** `superviseDetachedGate` reads `specPath`, sets up descendant reaping (`prepareHeavyTree`), writes `gate.face.json` to `spec.FaceFile`, closes the readiness pipe, runs `spec.Argv` with `child.Dir = spec.Cwd` and `spec.Env`, and writes `gate.done.json` to `spec.DoneFile`.

### Failure modes

- **Unresolvable working directory in `loopFace`:** If `filepath.Abs` fails for `--root`, `--store`, or `--lane-root` (for example, a relative path when the working directory has been removed), startup exits with `record.ExitUsage`.
- **Unresolvable working directory in `startOrAttachDetachedGate`:** If `filepath.Abs` fails for `root`, `storePath`, `worktree`, or `gateDir`, `startOrAttachDetachedGate` returns `Externalf` (`record.ExitExternal`) before writing `gate.spec.json` or spawning a child process.
- **Pre-face supervisor failure:** If `superviseDetachedGate` cannot read or decode the spec, set up reaping, read its process identity, or write `spec.FaceFile`, it closes the readiness pipe and exits before publishing a face. `startOrAttachDetachedGate` finds neither a face nor a done record and returns `Externalf("gate supervisor exited before publishing live face for %s", candidate.RunID)`. A relative `specPath` read from inside the candidate worktree fails this way.

---

## Verification coverage

Two test suites lock down both seams ([`D-DGA3`](#D-DGA3)):

- **[`tools/tillr-drain/drain/detached_gate_relative_root_test.go`](../../tools/tillr-drain/drain/detached_gate_relative_root_test.go):**
  - `TestDetachedGateRelativeRootAndStore` launches a real supervisor with relative `Root`, `Store`, and `Worktree` and runs the gate to completion. It asserts absolute `detachedGateSpec` path fields, absolute `--worktree` and `--root` in `spec.Argv`, absolute `PI_FORKS_ROOT`, `TILLR_GATE_SPANS_OUT`, and `TILLR_FAST_VERDICT_OUT` in `spec.Env`, an empty `spec.StdinFile`, `gate.face.json` and `gate.done.json` in the absolute gate directory, and no `gate.done.json` under `candidate.Worktree`.
  - `TestDetachedGateRelativeRootAbsFailureLoud` removes the working directory, then calls `startOrAttachDetachedGate` with relative `Store` and `Worktree`. It asserts a `record.ExitExternal` error naming `resolving store`.
  - `TestDetachedGateRelativePreAttachConsumeDoneAndFace` verifies that a matching `gate.done.json` and `gate.face.json` already in the absolute gate directory are found from relative inputs.
  - `TestDetachedGateRelativeEmptyOptionalStoreAndRootPreserved` verifies that empty `Store` and `Root` stay empty (`spec.Store == ""`, no `PI_FORKS_ROOT`, no `--root` argument) while a relative `Worktree` becomes an absolute `spec.Cwd` and `--worktree` argument.
- **[`tools/tillr-drain/loop_options_test.go`](../../tools/tillr-drain/loop_options_test.go):**
  - `TestLoopStartOptionsPrecedenceAndReporting/relative_root_and_store_normalized_to_abs` launches `tillr-drain loop` with `--root .` and a relative `--store` from the repository directory, then verifies through `tillr-drain policy --root <root> --json` that the recorded `store` `StartOption` is the expected absolute path.

---

## Current values

Verified at `0ddef6bd5044`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Supervisor dispatch flag | `--tillr-gate-supervisor` | `init` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) |
| Gate artifact filenames | `gate.spec.json` (`gateSpecFile`), `gate.face.json` (`GateFaceFile`), `gate.done.json` (`GateDoneFile`), `gate.detached.json` (`GateDetachedFile`), `gate.stdout`, `gate.stderr` | [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) |
| `gateDir` resolution order | 1. `<root>/.tillr/loop/<run-id>` (`RunDir`), 2. `<dir(store)>/gate-runs/<run-id>`, 3. `<worktree>/.git/tillr-gate/<run-id>` | `detachedGateDir` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) |
| `--store` and `--lane-root` source order | 1. flag, 2. `.tillr.toml` (`drain.store`, `drain.lane_root`), 3. environment (`TILLR_DRAIN_STORE`, `TILLR_DRAIN_LANE_ROOT`), 4. default | `resolveStringOption` in [`tools/tillr-drain/loop_options.go`](../../tools/tillr-drain/loop_options.go) |
| `root`-derived gate environment variables | `PI_FORKS_ROOT`, `TILLR_GATE_SPANS_OUT`, `TILLR_FAST_VERDICT_OUT` | `ProcessSteps.startOrAttachDetachedGate` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) |
| Supervisor readiness pipe and pre-face exit code | File descriptor `3` (`ExtraFiles[0]`); exit code `4` on pre-face failure | `startOrAttachDetachedGate` and `superviseDetachedGate` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) |
| Normalization error exit classes | `record.ExitUsage` (`loopFace`); `record.ExitExternal` (`startOrAttachDetachedGate`) | [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) |

---

## Why it's this way

All entries below are **designer's decisions** (synthesized from the filed request on 2026-12-09), not owner rulings. The owner may overturn any entry.

| ID | Decision |
| :--- | :--- |
| <a id="D-DGA1"></a>`D-DGA1` | **Designer's decision (owner may overturn):** Normalize `--root` and resolved `--store` with `filepath.Abs` in `loopFace` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)), failing startup loudly on error, instead of normalizing only in `steps.go` or calling `filepath.EvalSymlinks`. The code applies the same rule to a non-empty `--lane-root`. |
| <a id="D-DGA2"></a>`D-DGA2` | **Designer's decision (owner may overturn):** Normalize `s.Root`-derived gate environment paths, `gateDir`, `specPath`, `cmd.Dir`, and all non-empty path fields on `detachedGateSpec` with `filepath.Abs` in `ProcessSteps.startOrAttachDetachedGate` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)), returning `Externalf` on error and preserving empty optional fields as `""`. The code also normalizes `PI_FORKS_ROOT` and the `--worktree` and `--root` gate arguments. |
| <a id="D-DGA3"></a>`D-DGA3` | **Designer's decision (owner may overturn):** Lock both seams with real `--tillr-gate-supervisor` regression tests in [`tools/tillr-drain/drain/detached_gate_relative_root_test.go`](../../tools/tillr-drain/drain/detached_gate_relative_root_test.go) plus the `loopFace` normalization test in [`tools/tillr-drain/loop_options_test.go`](../../tools/tillr-drain/loop_options_test.go), instead of testing only a pure path helper. |
