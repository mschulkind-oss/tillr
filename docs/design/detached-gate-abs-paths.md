---
title: "Normalize relative --root, --store, and spec paths with filepath.Abs for the detached gate supervisor"
status: accepted
stage: BUILT
stage-since: 2026-12-15
updated: 2026-12-22
tags:
  - tillr
  - drain
  - gate
  - supervisor
  - design
summary: "Built on 2026-12-10 and 2026-12-15: normalizes relative --root and --store flags in tillr-drain loopFace, then completes gateDir, specPath, detachedGateSpec path-field, and s.Root-derived gate output path normalization before spawning --tillr-gate-supervisor inside candidate.Worktree."
depends-on:
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Normalize relative `--root`, `--store`, and spec paths with `filepath.Abs` for the detached gate supervisor

**Status:** Built across two commits: CLI `--root`/`--store` normalization landed in `8a7b07fcdc80283e5af01d8bb7695103b3a9c104` on 2026-12-10, and detached-supervisor normalization plus its expanded regression coverage landed in `bca98a874b07cbfc9b530076cad29ef31ecd55fa` on 2026-12-15. The design was reconciled with the current tree on 2026-12-22. Mechanism decisions [`D-DGA1`](#D-DGA1) through [`D-DGA3`](#D-DGA3) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request and existing `tools/tillr-drain` seams), not owner rulings; the owner may overturn any of them. The completed implementation task `dga1` is retained as build provenance in [`detached-gate-abs-paths-plan.md`](./detached-gate-abs-paths-plan.md).

> **In short.** Normalize `--root` and `--store` with `filepath.Abs` in `loopFace` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)) and normalize `gateDir`, `specPath`, every path field in `detachedGateSpec`, and `s.Root`-derived gate output environment paths with `filepath.Abs` in `startOrAttachDetachedGate` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)) before launching `--tillr-gate-supervisor` with `cmd.Dir = candidate.Worktree`, so relative startup flags never break detached gate startup.

**Why it matters.** When `tillr-drain loop` is started with relative paths such as `--root .` and `--store .tillr/state.db`, `startOrAttachDetachedGate` constructs a relative `specPath` (`filepath.Join(gateDir, gateSpecFile)`) and relative paths inside `gate.spec.json`, then launches `--tillr-gate-supervisor` with `cmd.Dir = candidate.Worktree`. Inside the candidate worktree, the relative `.tillr/loop/<run-id>/gate.spec.json` path does not exist, so `superviseDetachedGate` exits with code `4` before writing the **live face** (the supervisor liveness JSON file `gate.face.json` / `GateFaceFile` written by `superviseDetachedGate` once the detached gate subreaper is alive and ready), triggering `ALARM installed-gate-fault (gate supervisor exited before publishing live face)` on every candidate.

**The shape.** Normalize paths at two seams with `filepath.Abs` and loud error returns (zero silent fallbacks): (1) at the `tillr-drain loop` CLI boundary in `loopFace` for `--root` and the resolved `--store` path; and (2) defensively inside `ProcessSteps.startOrAttachDetachedGate` for `s.Root`-derived env paths (`TILLR_GATE_SPANS_OUT`, `TILLR_FAST_VERDICT_OUT`), `gateDir`, `specPath`, `cmd.Dir`, and all non-empty path fields on `detachedGateSpec` (`Store`, `Cwd`, `StdinFile`, `StdoutFile`, `StderrFile`, `FaceFile`, `DoneFile`, `DetachedFile`).

**Cost.** Zero new binaries, zero store schema changes, zero new domain `.go` files in `tools/tillr-drain/drain/` (keeping `TestArchitecture` green), and zero change to behavior when callers already pass absolute paths.

**Start at [Section 2](#2-path-normalization-contract)** - the two normalization seams, error handling, and regression tests.

**Needs your ruling:** None. The filed request specifies `filepath.Abs` normalization across `--root`, `--store`, `specPath`, and `detachedGateSpec` path fields plus the regression test, and the loud-failure behavior follows the no-silent-fallbacks rule under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents). Designer's decisions [`D-DGA1`](#D-DGA1)–[`D-DGA3`](#D-DGA3) remain open to owner overturn, but no open question blocks the shipped behavior.

**Reads with:** [Companion build plan](./detached-gate-abs-paths-plan.md) (`dga1` implementation slice) and [Operating rulings](../reference/operating-rulings.md) (no silent fallbacks and open-question gate).

---

## 1. Context and pre-build evidence

Initially verified on `5dfc0cb0fc0e` on 2026-12-09. The CLI portion was implemented by `8a7b07fcdc80283e5af01d8bb7695103b3a9c104` on 2026-12-10, and the detached-supervisor portion was completed by `bca98a874b07cbfc9b530076cad29ef31ecd55fa` on 2026-12-15. The following describes the pre-build defect these changes repaired:

1. **CLI path handling in `loopFace`.** In [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), `loopFace` reads `--root` (`*root`) and resolves `--store` (`*path` via `resolveStringOption`, defaulting to `filepath.Join(*root, ".tillr", "state.db")`), then passes `*root` and `*path` directly into `drain.ProcessSteps`, `drain.LaneStager`, and `drain.LoopConfig` without calling `filepath.Abs`.
2. **Detached gate launch in `startOrAttachDetachedGate`.** In [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go):
   - `detachedGateDir(root, storePath, worktree, runID)` derives `gateDir` from `s.Root` (`RunDir(root, runID)`), else `storePath`, else `worktree`. Relative inputs produce a relative `gateDir`.
   - `startOrAttachDetachedGate` sets `TILLR_GATE_SPANS_OUT` and `TILLR_FAST_VERDICT_OUT` from `RunDir(s.Root, candidate.RunID)`, writes `detachedGateSpec` to `specPath := filepath.Join(gateDir, gateSpecFile)` (`gateSpecFile = "gate.spec.json"`), and launches `exec.Command(self, "--tillr-gate-supervisor", specPath)` with `cmd.Dir = candidate.Worktree`.
   - `detachedGateSpec` carries `Store`, `Cwd`, `StdinFile`, `StdoutFile`, `StderrFile`, `FaceFile`, `DoneFile`, and `DetachedFile`. When `s.Root`, `s.Store`, or `candidate.Worktree` is relative, these fields are written as relative paths.
3. **Supervisor entry point.** In [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go), `init()` checks `len(os.Args) > 1 && os.Args[1] == "--tillr-gate-supervisor"` and dispatches to `superviseDetachedGate(os.Args[2:])`. `superviseDetachedGate` executes with working directory `candidate.Worktree`, reads `args[0]` (`specPath`), and writes the live face (`gate.face.json`, `GateFaceFile`) to `spec.FaceFile` before closing the readiness pipe. When `args[0]` is a relative path pointing under the repository root rather than `candidate.Worktree`, `os.ReadFile(args[0])` fails, `superviseDetachedGate` closes the readiness pipe and exits with code `4`, and `startOrAttachDetachedGate` returns `Externalf("gate supervisor exited before publishing live face for %s", candidate.RunID)`.

---

## 2. Path normalization contract

### 2.1 Normalize `--root` and `--store` at the `loopFace` CLI boundary (`D-DGA1`)

- In `loopFace` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)), immediately after checking `*root != ""`, normalize `*root` with `filepath.Abs(*root)`. If `filepath.Abs` returns an error, fail startup loudly via `fail(drain.Usagef(...))` (never fall back to the relative path).
- Immediately after `resolveStringOption` resolves `--store` into `*path` (whether from `--store`, `TILLR_DRAIN_STORE`, `.tillr.toml`'s `drain.store`, or the default `<root>/.tillr/state.db`), normalize `*path` with `filepath.Abs(*path)`. If `filepath.Abs` returns an error, fail startup loudly via `failStartup(drain.Usagef(...))`.
- Downstream consumers (`AuthorizeCheckoutRoot`, `settings.Read`, `resolveLaneRoot`, `ProcessSteps`, `LaneStager`, `LoopConfig`, and recorded `StartOption` entries) all receive absolute `root` and `store` paths.
- **Degenerate inputs:** Empty `--root` continues to fail with the existing `loop needs --root <repository>` usage error; already-absolute `--root` and `--store` paths pass through `filepath.Abs` unchanged (cleaned).
- **Rejected alternatives:**
  - *Normalizing only inside `steps.go` while leaving `loopFace` relative:* leaves `ProcessSteps.Root`, `ProcessSteps.Store`, `LaneStager`, `LoopConfig`, and other subprocesses with relative paths that fail whenever a child runs under a different working directory.
  - *Using `filepath.EvalSymlinks` instead of `filepath.Abs`:* fails when `--store` or `gateDir` does not yet exist on disk, breaks callers/tests asserting against symlinked temp roots, and goes beyond the request's `filepath.Abs` contract.

### 2.2 Normalize `gateDir`, `specPath`, `detachedGateSpec` path fields, and gate env paths in `startOrAttachDetachedGate` (`D-DGA2`)

- In `startOrAttachDetachedGate` ([`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go)), normalize paths defensively so direct Go callers and tests constructing `ProcessSteps` with relative `Root`, `Store`, or `Candidate.Worktree` are equally protected:
  1. Normalize `s.Root` when non-empty via `filepath.Abs(s.Root)` before clearing preceding gate measurement files and setting `TILLR_GATE_SPANS_OUT` and `TILLR_FAST_VERDICT_OUT` in `env` (so the gate child running in `candidate.Worktree` writes spans and fast-verdict artifacts into the repository's `<abs-root>/.tillr/loop/<run-id>/` directory rather than relative to `candidate.Worktree`).
  2. Normalize `gateDir` via `filepath.Abs(s.gateRunDir(candidate))` before reading `gate.done.json`/`gate.face.json`, creating `gateDir`, or deriving `specPath := filepath.Join(gateDir, gateSpecFile)`, `StdoutFile`, `StderrFile`, `FaceFile`, `DoneFile`, and `DetachedFile`. Because `gateDir` is absolute, every path joined onto it is absolute.
  3. Normalize `spec.Store` (when `s.Store != ""`), `spec.Cwd` (when `candidate.Worktree != ""`), and `spec.StdinFile` (when `stdinFile != ""`) via `filepath.Abs`. Pass the normalized `cwd` to `cmd.Dir` so `cmd.Dir` and `spec.Cwd` agree.
  4. If any `filepath.Abs` call fails, return `Externalf(...)` immediately before writing `gate.spec.json` or spawning `--tillr-gate-supervisor` (no silent fallback to a relative path).
- **Empty optional fields:** Preserve empty `Store` (`""`) and empty `StdinFile` (`""`) as `""` (never turn `""` into the current working directory via `filepath.Abs("")`).
- **Concurrency and ordering:** Normalization is pure per-invocation path resolution before `writeJSONAtomic(specPath, spec)` and `cmd.Start()`, introducing no new shared mutable state or locking.
- **Rejected alternatives:**
  - *Setting `cmd.Dir` to `s.Root` instead of `candidate.Worktree`:* fails when `s.Root` is empty or differs from the caller's cwd, leaves `spec.Store` and `TILLR_GATE_SPANS_OUT` relative inside the gate child, and does not protect callers with relative `Store` or `Worktree`.
  - *Normalizing only `specPath` without normalizing `detachedGateSpec` fields or `TILLR_GATE_SPANS_OUT`/`TILLR_FAST_VERDICT_OUT`:* `superviseDetachedGate` would read `gate.spec.json` but then write `gate.face.json`, `gate.done.json`, `gate.stdout`, and `gate.stderr` relative to `candidate.Worktree`, so `readDetachedGateFace(gateDir)` would still fail to observe the live face and gate output env paths would still miss `RunDir`.

### 2.3 Verification coverage (`D-DGA3`)

- Add a regression test in `tools/tillr-drain/drain/` (in a `*_test.go` file, preserving `TestArchitecture`) that invokes `startOrAttachDetachedGate`, `awaitDetachedGate`, and `finishDetachedGate` with a relative `Root` and relative `Store` (pointing at a temp repository outside `candidate.Worktree`), verifying:
  1. `startOrAttachDetachedGate` succeeds and publishes the live face (`gate.face.json`) in the absolute `gateDir`.
  2. The written `gate.spec.json` contains absolute paths for `Store`, `Cwd`, `StdoutFile`, `StderrFile`, `FaceFile`, `DoneFile`, and `DetachedFile` (and `TILLR_GATE_SPANS_OUT`/`TILLR_FAST_VERDICT_OUT` in `spec.Env` are absolute), while empty `StdinFile` remains `""`.
  3. The gate child runs to exit `0` and writes `gate.done.json` into `gateDir` (not inside `candidate.Worktree`).
- Add a unit test in `tools/tillr-drain/` verifying that `loopFace` normalizes relative `--root` and `--store` flags to absolute paths.
- **Rejected alternative:** Testing only a pure path-normalization helper without launching `--tillr-gate-supervisor`, which would not reproduce the `cmd.Dir = candidate.Worktree` supervisor failure mode.

---

## 3. Invariants, architecture constraints, and pack mirror

- **`TestArchitecture` in `tools/tillr-drain`:** No new domain `.go` file is added in `tools/tillr-drain/drain/` (edits live in existing `steps.go`, `main.go`, and `*_test.go` files), no fields or mutexes are added to `struct Loop`, and no `*_bridge.go` / `*_aliases.go` wrapper exceeds 10 lines.
- **Existing state compatibility:** Existing absolute-path `gate.spec.json` and `gate.face.json` files remain byte-for-byte compatible; no store schema or file format fields change.
- **Formatting and pack mirror:** Because the implementation modifies files under `tools/tillr-drain/`, the build commit runs `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (2026-12-09, synthesized from the filed request), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DGA1"></a>`D-DGA1` | **Normalize `--root` and resolved `--store` with `filepath.Abs` in `loopFace` (`tools/tillr-drain/main.go`), failing startup loudly on error.** | Designer (from filed request), 2026-12-09 | Ensures every downstream consumer (`ProcessSteps`, `LaneStager`, `LoopConfig`, subprocesses) receives absolute `root` and `store` paths even when the loop is launched with `--root . --store .tillr/state.db`. | Normalizing only in `steps.go` (leaves other subprocesses and stager paths relative) or calling `filepath.EvalSymlinks` (fails on not-yet-created store paths and alters symlinked temp roots). |
| <a id="D-DGA2"></a>`D-DGA2` | **Normalize `s.Root`-derived gate env paths, `gateDir`, `specPath`, `cmd.Dir`, and all non-empty path fields on `detachedGateSpec` (`Store`, `Cwd`, `StdinFile`, `StdoutFile`, `StderrFile`, `FaceFile`, `DoneFile`, `DetachedFile`) with `filepath.Abs` in `startOrAttachDetachedGate` (`tools/tillr-drain/drain/steps.go`), failing with `Externalf` on error and leaving empty optional fields empty.** | Designer (from filed request), 2026-12-09 | Protects both CLI and direct `ProcessSteps` callers when `--tillr-gate-supervisor` (`superviseDetachedGate`, dispatched from `init()`) runs with `cmd.Dir = candidate.Worktree`, ensuring `gate.spec.json`, `gate.face.json` (live face), `gate.done.json`, stdio logs, and span/verdict outputs resolve identically across working directories. | Setting `cmd.Dir` to `s.Root` (fails when `s.Root` is empty and leaves `Store`/env paths relative) or normalizing only `specPath` (supervisor would still write `gate.face.json` and `gate.done.json` into `candidate.Worktree` instead of `gateDir`). |
| <a id="D-DGA3"></a>`D-DGA3` | **Verify with a detached-gate supervisor regression test using relative `Root` and `Store` in `tools/tillr-drain/drain/` plus a `loopFace` normalization test in `tools/tillr-drain/`.** | Designer (from filed request), 2026-12-09 | Exercises the real `--tillr-gate-supervisor` (`superviseDetachedGate`) launch with `cmd.Dir = candidate.Worktree` and locks down both the CLI boundary and `ProcessSteps` defense-in-depth seam. | Testing only a pure helper without invoking `--tillr-gate-supervisor`, which would not reproduce the `cmd.Dir = candidate.Worktree` failure mode. |
