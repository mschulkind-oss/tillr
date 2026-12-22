---
title: "Normalize relative --root, --store, and spec paths with filepath.Abs for the detached gate supervisor - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - detached-gate-abs-paths.md
summary: "Built across 8a7b07fcdc80283e5af01d8bb7695103b3a9c104 and bca98a874b07cbfc9b530076cad29ef31ecd55fa: dga1 normalizes loopFace startup paths, completes detached-supervisor path normalization, adds regression coverage, and syncs yolo-packs/tillr; zero build work remains."
---

# Normalize relative `--root`, `--store`, and spec paths with `filepath.Abs` for the detached gate supervisor - implementation plan

**Design:** [`detached-gate-abs-paths.md`](./detached-gate-abs-paths.md)
**Tree reconciled at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22)
**Builds:** CLI normalization `8a7b07fcdc80283e5af01d8bb7695103b3a9c104` (2026-12-10); detached-supervisor completion `bca98a874b07cbfc9b530076cad29ef31ecd55fa` (2026-12-15)

Decisions [`D-DGA1`](./detached-gate-abs-paths.md#D-DGA1)–[`D-DGA3`](./detached-gate-abs-paths.md#D-DGA3) are designer's decisions (synthesized from the filed request), which the owner may overturn. Task `dga1` is built; zero open questions and zero build tasks remain.

## Pre-build ground truth (`5dfc0cb0fc0e`)

- **`tools/tillr-drain/main.go`** (`loopFace`) parses `--root` (`*root`) and resolves `--store` (`*path` via `resolveStringOption`) without calling `filepath.Abs`, then passes both into `drain.ProcessSteps`, `drain.LaneStager`, and `drain.LoopConfig`.
- **`tools/tillr-drain/drain/steps.go`**:
  - `init()` intercepts `os.Args[1] == "--tillr-gate-supervisor"` and calls `superviseDetachedGate(os.Args[2:])`.
  - `detachedGateDir(root, storePath, worktree, runID)` returns `RunDir(root, runID)` when `root != ""`, else `filepath.Join(filepath.Dir(storePath), "gate-runs", runID)` when `storePath != ""`, else `filepath.Join(worktree, ".git", "tillr-gate", runID)`.
  - `startOrAttachDetachedGate` sets `TILLR_GATE_SPANS_OUT` and `TILLR_FAST_VERDICT_OUT` from `RunDir(s.Root, candidate.RunID)`, writes `detachedGateSpec` to `specPath := filepath.Join(gateDir, gateSpecFile)`, and runs `exec.Command(self, "--tillr-gate-supervisor", specPath)` with `cmd.Dir = candidate.Worktree`.
  - `superviseDetachedGate` reads `args[0]` (`specPath`) from inside `candidate.Worktree` and writes the live face (`gate.face.json`, `GateFaceFile`) to `spec.FaceFile` before closing the readiness pipe.
- **`tools/tillr-drain/drain/gate_started_internal_test.go`** shows the existing pattern for driving `startOrAttachDetachedGate` -> `awaitDetachedGate` -> `finishDetachedGate` with a fake shell `GateProgram` in `package drain`.
- **`tools/tillr-drain/architecture_test.go`** (`TestArchitecture`) enforces no new domain `.go` files in `tools/tillr-drain/drain/`, `*_bridge.go` / `*_aliases.go` wrappers <= 10 lines, and `struct Loop` field/mutex ceilings.

## Map and traps

- **Preserve empty optional fields:** Do not call `filepath.Abs("")` on `s.Store`, `candidate.Worktree`, `stdinFile`, or `s.Root` when empty; `filepath.Abs("")` resolves to the current working directory and would change empty-field semantics (for example opening cwd as `StdinFile`).
- **Normalize `s.Root` before `TILLR_GATE_SPANS_OUT` / `TILLR_FAST_VERDICT_OUT`:** Because the gate child runs with `cmd.Dir = candidate.Worktree`, relative `TILLR_GATE_SPANS_OUT` and `TILLR_FAST_VERDICT_OUT` env values would write span/verdict files inside `candidate.Worktree` instead of `<abs-root>/.tillr/loop/<run-id>/`.
- **Parallel test isolation for relative paths:** In Go tests, `t.Chdir` cannot be combined with `t.Parallel()`. Either compute relative paths from `os.Getwd()` via `filepath.Rel(wd, tmpSubdir)` (preserving `t.Parallel()`), or omit `t.Parallel()` if using `t.Chdir` so the test exercises literal `"."` and `".tillr/state.db"` safely.
- **`TestArchitecture` in `tools/tillr-drain`:** Do not add a new domain `.go` file in `tools/tillr-drain/drain/` (modify existing `steps.go` and add/extend `*_test.go` files), do not add fields or mutexes to `struct Loop`, and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.
- **Formatting and pack mirror:** Because files under `tools/tillr-drain/` change, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task dga1: Normalize `--root`, `--store`, `gateDir`/`specPath`, `detachedGateSpec` paths, and gate env paths with `filepath.Abs`

**Status:** Built across two commits; retained here as completed build provenance.

Commit `8a7b07fcdc80283e5af01d8bb7695103b3a9c104` normalized `*root` and resolved `*path` (`--store`) with `filepath.Abs` in `loopFace` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)), failing startup loudly on error, and added the `loopFace` path-normalization regression case ([Section 2.1](./detached-gate-abs-paths.md#21-normalize---root-and---store-at-the-loopface-cli-boundary-d-dga1), [`D-DGA1`](./detached-gate-abs-paths.md#D-DGA1)). Commit `bca98a874b07cbfc9b530076cad29ef31ecd55fa` completed `startOrAttachDetachedGate` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)) by normalizing `s.Root` (when non-empty, before clearing measurement files and building `TILLR_GATE_SPANS_OUT`/`TILLR_FAST_VERDICT_OUT`), `gateDir` (before reading/creating/deriving `specPath`, `StdoutFile`, `StderrFile`, `FaceFile`, `DoneFile`, `DetachedFile`), `s.Store` (when non-empty), `candidate.Worktree` (when non-empty, used for both `spec.Cwd` and `cmd.Dir`), and `stdinFile` (when non-empty) with `filepath.Abs`, returning `Externalf(...)` on error and preserving empty optional fields ([Section 2.2](./detached-gate-abs-paths.md#22-normalize-gatedir-specpath-detachedgatespec-path-fields-and-gate-env-paths-in-startorattachdetachedgate-d-dga2), [`D-DGA2`](./detached-gate-abs-paths.md#D-DGA2)). That second commit also expanded the real `--tillr-gate-supervisor` regression coverage for relative `Root` and `Store` and synchronized the pack mirror ([Section 2.3](./detached-gate-abs-paths.md#23-verification-coverage-d-dga3), [`D-DGA3`](./detached-gate-abs-paths.md#D-DGA3)).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$|TestLoopFace.*Abs|TestLoopFace.*Relative' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestDetachedGate.*Relative|TestGateStartedNotDuplicatedOnAttach' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `loopFace` in `tools/tillr-drain/main.go` normalizes `--root` and resolved `--store` with `filepath.Abs` and fails startup loudly if `filepath.Abs` returns an error.
  - **c2:** `startOrAttachDetachedGate` in `tools/tillr-drain/drain/steps.go` normalizes `s.Root` (when non-empty, including `TILLR_GATE_SPANS_OUT` and `TILLR_FAST_VERDICT_OUT`), `gateDir`, `specPath`, `cmd.Dir`, and all non-empty path fields in `detachedGateSpec` (`Store`, `Cwd`, `StdinFile`, `StdoutFile`, `StderrFile`, `FaceFile`, `DoneFile`, `DetachedFile`) with `filepath.Abs`, preserving empty optional fields as `""` and returning `Externalf` on error.
  - **c3:** Regression tests in `tools/tillr-drain` pass (verifying `--tillr-gate-supervisor` publishes the live face and completes cleanly with relative `Root`/`Store` while `candidate.Worktree` is a separate directory, and verifying `loopFace` normalization), `TestArchitecture` passes, and `just format` plus `go run -C tools/tillr ./cmd/pack-sync-check` pass.
