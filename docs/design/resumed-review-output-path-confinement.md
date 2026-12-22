---
title: "Refresh current output paths and confinement carving on resumed read-only runs"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - tillr-drain
  - tillr-run
  - confinement
  - review
  - design
summary: "Continuation prompts for SessionTurn and Resume runs explicitly state the current run's writable TILLR_OUTPUTS_DIR and declared output paths while keeping prior runs' artifact directories read-only, and laneMountOps carves out OutputDir with canonicalPathWithMissing so resumed read-only review runs never hit EROFS."
vantage:
  status-chip: true
---

# Refresh current output paths and confinement carving on resumed read-only runs

**Status:** 2026-12-22. Decided; not built. [`D-RRO1`](#D-RRO1) through [`D-RRO4`](#D-RRO4) in the [Decision Ledger](#4-decision-ledger) are the designer's decisions, made in answer to an operator-filed request, and the owner may overturn any of them. No owner ruling is quoted here.

> **In short.** When a workflow reuses a retained node session across rounds (`Request.SessionTurn`), `tillr-drain` allocates a new run ID with a new output directory (`.tillr/loop/<current-run-id>/artifacts`) and `tillr-run` mounts `.tillr` read-only while carving out only that current output directory as writable. Because continuation prompts in `nodeSessionDeltaPrompt`, `stageNodeSession`, and `prepareContinuationSession` never state the new output directory (and `run-pi` feeds `TILLR_RESUME_PROMPT_FILE` instead of the newly staged brief), a resumed read-only review session writes its verdict to the prior run's read-only `.tillr/loop/<prior-run-id>/artifacts` path and fails with kernel `EROFS`. In addition, `laneMountOps` canonicalizes `OutputDir` with `canonicalPath` instead of `canonicalPathWithMissing` before `os.MkdirAll`, which can skip the writable carve-out under a symlinked repository root. This design preserves warm session reuse and prior-run artifact immutability by refreshing current-run output paths in continuation prompts and fixing `OutputDir` creation and canonicalization.

**Why it matters.** A build run stopped on 2026-12-22 because the filed request named Landlock path binding and a literal `pi-review` / `design-review` runner that do not exist in `tools/tillr-run/`, and no design document settled whether resumed review runs should refresh the current run's output path in-session or discard warm session reuse.

**Needs your ruling:** None. Existing node-session reuse tests ([`TestGraphSeatsReuseNodeSessionsAcrossRounds`](../../tools/tillr-drain/internal/planner/node_session_test.go)), prior-run artifact immutability under `.tillr`, and standard confinement practice decide the mechanism without introducing a product-policy trade-off.

---

## 1. Diagnosis

Checked on `7af84da17881` on 2026-12-22:

1. **Read-only lane confinement is Linux mount namespaces plus lane shims, not Landlock.**
   - `rg -n 'landlock|Landlock' tools/tillr-run` matches only two test comments ([`tools/tillr-run/run/read_only_step_test.go`](../../tools/tillr-run/run/read_only_step_test.go) and [`tools/tillr-run/run/triage_guard_test.go`](../../tools/tillr-run/run/triage_guard_test.go)) describing `tillr-gate`'s Landlock sandbox (`tools/tillr-gate/internal/landlock/policy.go`). No production code in `tools/tillr-run/` invokes Landlock.
   - Instead, `confineLaneRun` and `laneMountOps` in [`tools/tillr-run/run/lane_confine.go`](../../tools/tillr-run/run/lane_confine.go) bind-mount `<repo>/.tillr` read-only (`MountOp{Src: tillrDir, Dst: tillrDir, ReadOnly: true}`) inside a private Linux mount namespace (applied via `MS_REMOUNT|MS_RDONLY` in [`tools/tillr-run/run/triage_guard_linux.go`](../../tools/tillr-run/run/triage_guard_linux.go), which produces kernel `EROFS`), and then carve out only the current run's writable directories (`ArtifactDir`, `BriefDir`, `TargetDir`, `ScratchDir`, `OutputDir`, `TraceDir`, `ShimLogDir`), paired with PATH/`BASH_ENV` shims in [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go).
   - `rg -n 'pi-review' tools/tillr-run tools/tillr-drain/drain tools/tillr-drain/internal/planner` returns nothing. `pi-review` is a consumer backend name mapped to the `review` seat on the generic `pi` adapter ([`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi)).
2. **Retained node sessions change `RunID` and `TILLR_OUTPUTS_DIR` without refreshing the prompt.**
   - `stagedNodeSessionBindings` in [`tools/tillr-drain/drain/start_stage.go`](../../tools/tillr-drain/drain/start_stage.go) records a `flowgraph.NodeSessionBinding` ([`tools/tillr-drain/internal/flowgraph/node_session.go`](../../tools/tillr-drain/internal/flowgraph/node_session.go)) for every staged agent workflow node, including `read_only` review nodes with declared outputs (such as `check` in [`config/tillr/workflows/conflict-answer@v1.json`](../../config/tillr/workflows/conflict-answer@v1.json) declaring `"outputs": {"verdict": "json"}`).
   - On a later round for the same `(item_id, node_id, seat, backend, route)`, `bindNodeSession` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and `stageNodeSession` in [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go) set `Request.SessionTurn = true` with a new `RunID` and a delta prompt (`nodeSessionDeltaPrompt` or `stageNodeSession`'s fallback) instructing the session not to replay the original brief.
   - `run.Exec` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) sets `TILLR_OUTPUTS_DIR` from the current `req.RunID` (`filepath.Join(filepath.Dir(root), "loop", req.RunID, "artifacts")`), matching `nodeOutputsDir` in [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go).
   - [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) feeds `TILLR_RESUME_PROMPT_FILE` rather than the newly staged `brief.md` (`prompt=${TILLR_RESUME_PROMPT_FILE:-$brief}`).
   - Neither `nodeSessionDeltaPrompt`, nor `stageNodeSession`, nor `prepareContinuationSession` in [`tools/tillr-run/run/pause.go`](../../tools/tillr-run/run/pause.go) names the current run's `TILLR_OUTPUTS_DIR` or declared output file paths. Worse, `prepareContinuationSession` appends writer-oriented wording (`"make only the one requested commit"` on default `Resume`, and `"make only the newly requested change"` on `SessionTurn`) even when `access` is `AccessReadOnly`.
   - As a result, a resumed review session retains the prior run's absolute `.tillr/loop/<prior-run-id>/artifacts/verdict` path from its first turn, attempts to write there, and hits `EROFS` because `.tillr` is mounted read-only and only the current run's `OutputDir` is carved out writable.
3. **`laneMountOps` uses `canonicalPath` instead of `canonicalPathWithMissing` for run directories.**
   - In [`tools/tillr-run/run/lane_confine.go`](../../tools/tillr-run/run/lane_confine.go), `laneMountOps` canonicalizes `c.CacheDirs` with `canonicalPathWithMissing(dir)` so `isUnder(dir, tillrDir)` succeeds before `os.MkdirAll`, but canonicalizes `c.ArtifactDir`, `c.BriefDir`, `c.TargetDir`, `c.ScratchDir`, `c.OutputDir`, `c.TraceDir`, and `c.ShimLogDir` with `canonicalPath(dir)` before calling `os.MkdirAll(dir, 0o755)`.
   - When `c.RepoRoot` (or an ancestor) traverses a symlink and `c.OutputDir` does not yet exist on disk, `tillrDir` resolves the symlink via `canonicalPath(c.RepoRoot)` while `canonicalPath(c.OutputDir)` cannot resolve `EvalSymlinks` on the missing leaf, causing `!isUnder(dir, tillrDir)` to skip carving `c.OutputDir` out of the read-only `.tillr` mount.

---

## 2. The contract

### 2.1 Preserve warm `SessionTurn` reuse and prior-run immutability (`D-RRO1`)

Warm node-session reuse across rounds (`Request.SessionTurn`) remains enabled for graph nodes, including read-only review nodes, preserving [`TestGraphSeatsReuseNodeSessionsAcrossRounds`](../../tools/tillr-drain/internal/planner/node_session_test.go) and prompt-cache reuse. Prior runs' `.tillr/loop/<prior-run-id>/artifacts` directories remain read-only inside `<repo>/.tillr`; confinement never grants write access to an earlier run's output directory.

Instead, every `SessionTurn` continuation prompt for a workflow node with declared outputs (or read-only access) explicitly refreshes the current run's output paths:

1. **Planner delta prompt (`bindNodeSession` / `nodeSessionDeltaPrompt` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)):**
   - Pass the repository root (`p.DocumentRoot`) into `applyNodeSessionBindings` and `bindNodeSession`.
   - When `root != ""`, `d.RunRequest.RunID != ""`, and the stage is `read_only` or declares `Outputs` (`d.Workflow != nil` with valid `d.NodeIndex`), compute `dir := nodeOutputsDir(root, d.RunRequest.RunID)` (using [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go)) and append to `nodeSessionDeltaPrompt`:
     - the current run's writable output directory (`dir`),
     - each declared output file path in sorted key order (`Output <name> (<type>): <filepath.Join(dir, name)>`), matching [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go), and
     - an explicit notice that prior run `binding.LastRunID`'s output directory is read-only and must not be written to.
2. **Staging safety net (`stageNodeSession` in [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go)):**
   - Compute the current run's `dir := nodeOutputsDir(l.cfg.Root, d.RunRequest.RunID)` and declared output lines for the staged node whenever `l.cfg.Root != ""` and `d.RunRequest.RunID != ""`.
   - If `d.RunRequest.ResumePrompt` is empty (fallback path) or does not already contain `dir` (for example when a decision was planned without a root or its run ID changed during staging/restart), append the same current-run output directory, sorted declared output file paths, and prior-run read-only warning.

**Rejected alternatives:**
- *Starting a fresh session for every read-only/review node when a prior output path is immutable:* every prior run's output directory under `.tillr/loop/` is always read-only, so this would disable `SessionTurn` reuse for all review nodes, contradict [`TestGraphSeatsReuseNodeSessionsAcrossRounds`](../../tools/tillr-drain/internal/planner/node_session_test.go), discard prompt-cache reuse across review rounds, and still fail to protect same-run interrupted `Resume` or symlinked `OutputDir` confinement.
- *Mounting prior runs' `.tillr/loop/<prior-run-id>/artifacts` directories writable:* violates audit immutability of earlier run records and would still leave the drain looking for the verdict in the current run's `nodeOutputsDir`.

### 2.2 Runner-level continuation backstop for `Resume` and `SessionTurn` (`D-RRO2`)

`prepareContinuationSession` in [`tools/tillr-run/run/pause.go`](../../tools/tillr-run/run/pause.go) is the single continuation-prompt builder shared by every adapter (`pi`, `claude`, `agy`, `native-agent`) for both `Request.Resume` (same-run continuation, such as interrupted post-gate or workflow review runs) and `Request.SessionTurn` (new-run warm session turn).

1. In [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), resolve `access` (`AccessReadOnly` or `AccessWrite`) and `outputsDir` (`filepath.Join(filepath.Dir(root), "loop", req.RunID, "artifacts")` when `req.RunID != ""`) before calling `prepareContinuationSession`, and pass both to `prepareContinuationSession`.
2. When `access == AccessReadOnly`:
   - In the default interrupted-and-continued fallback notice (`len(notice) == 0`), replace `"keep existing work and make only the one requested commit"` with read-only guidance stating not to modify the worktree or commit and to write declared outputs only under `outputsDir` (when non-empty).
   - In the `req.SessionTurn` trailer, replace `"make only the newly requested change"` with read-only wording: inspect the current checkout without modifying it and write declared outputs only under `outputsDir` (when non-empty).
3. Whenever `outputsDir != ""` and `notice` does not already contain `outputsDir` (checked on the final continuation prompt before writing `resume-prompt`), append an explicit line naming `outputsDir` as the current run's writable `TILLR_OUTPUTS_DIR` and stating that any earlier run's `.tillr/loop/<prior-run-id>/artifacts` directory is read-only and must not be written to. Existing callers that already embed the current run's path — such as same-run verdict correction in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) and `malformedConflictVerdictPrompt` (defined in [`tools/tillr-drain/drain/flowgraph_bridge.go`](../../tools/tillr-drain/drain/flowgraph_bridge.go), called from [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) — are not duplicated.

### 2.3 Unconditional writable `OutputDir` creation and carving (`D-RRO3`)

1. In [`tools/tillr-run/run/lane_confine.go`](../../tools/tillr-run/run/lane_confine.go), `laneMountOps` resolves `c.ArtifactDir`, `c.BriefDir`, `c.TargetDir`, `c.ScratchDir`, `c.OutputDir`, `c.TraceDir`, and `c.ShimLogDir` (as well as `targetCanon` and `artifactCanon`) using `canonicalPathWithMissing` instead of `canonicalPath`, matching the `c.CacheDirs` loop immediately below it. Because `canonicalPathWithMissing` resolves symlinks on the longest existing ancestor before rejoining any not-yet-created tail, `isUnder(dir, tillrDir)` succeeds before `os.MkdirAll(dir, 0o755)` even when `c.RepoRoot` traverses a symlink.
2. In [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), when `outputsDir != ""`, create `outputsDir` with `os.MkdirAll(outputsDir, 0o755)` before calling `InstallLaneShims` and `confineLaneRun`, so both the lane shims' `config.env` (`canonicalPath` in [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go)) and the mount-namespace layer (`laneMountOps`) pin the same existing canonical writable directory.

---

## 3. Verification and scope (`D-RRO4`)

Build verification requires focused regression tests in the same commit as the code change:

1. **Planner and staging continuation prompts (`tools/tillr-drain/internal/planner/node_session_test.go`, `tools/tillr-drain/drain/node_session_test.go`):**
   - A `SessionTurn` continuation for a `read_only` review node declaring `"outputs": {"verdict": "json"}` includes the new run's `nodeOutputsDir(root, newRunID)` and `filepath.Join(dir, "verdict")` in `ResumePrompt` and warns that the prior run's output directory is read-only.
   - `stageNodeSession` refreshes/appends the current run's output directory and declared `verdict` path both on its fallback prompt path and when a pre-populated `ResumePrompt` lacks the current run's output directory.
2. **Runner continuation prompt (`tools/tillr-run/run/`):**
   - `prepareContinuationSession` with `AccessReadOnly` and a non-empty `outputsDir` emits `outputsDir` and read-only wording (without `"make only the one requested commit"` or `"make only the newly requested change"`) on both `Resume` and `SessionTurn`, and does not duplicate `outputsDir` when `ResumePrompt` already contains it.
3. **Mount-namespace confinement carving (`tools/tillr-run/run/`):**
   - `laneMountOps` under a symlinked `RepoRoot` with a not-yet-created `OutputDir` under `<repo>/.tillr/loop/<current-run-id>/artifacts` emits a writable (`ReadOnly: false`) bind mount for the canonical `OutputDir` after the read-only `.tillr` mount, while leaving a sibling `<repo>/.tillr/loop/<prior-run-id>/artifacts` directory uncarved (read-only).
4. **End-to-end resumed read-only review execution (`tools/tillr-run/run/`):**
   - Extending the read-only confinement coverage alongside [`TestReadOnlyStepRefusesCommitAndWorktreeWrite`](../../tools/tillr-run/run/read_only_step_test.go), a resumed (`SessionTurn` or `Resume`) `AccessReadOnly` run writes a valid JSON verdict to `$TILLR_OUTPUTS_DIR/verdict` (current run) without hitting `EROFS`, while an attempted write to a prior run's `.tillr/loop/<prior-run-id>/artifacts/verdict` fails (`EROFS` when unprivileged `CLONE_NEWNS` is available, or lane-shim refusal in fallback mode).

**Out of scope:** `tools/tillr-gate/internal/landlock/` (Go-test caching only), `tools/tillr-run/run/triage_guard_linux.go` (triage seat confinement), and post-gate reader session freshness in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) (which already starts a fresh session per candidate review and passes through `prepareContinuationSession` if interrupted and resumed).

---

## 4. Decision Ledger

| ID | Decision | Date and source | Why |
| :--- | :--- | :--- | :--- |
| <a id="D-RRO1"></a>`D-RRO1` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Keep warm `NodeSessionBinding` / `SessionTurn` reuse for graph nodes and keep prior runs' `.tillr/loop/<prior-run-id>/artifacts` directories read-only; refresh the current run's writable `nodeOutputsDir` and sorted declared output paths (with a prior-run read-only warning) in `bindNodeSession` / `nodeSessionDeltaPrompt` (`tools/tillr-drain/internal/planner/plan.go`) and `stageNodeSession` (`tools/tillr-drain/drain/worker_session.go`). **Rejected:** disabling warm `SessionTurn` reuse for review nodes; mounting prior runs' artifact directories writable. | 2026-12-22, designer | Preserves `TestGraphSeatsReuseNodeSessionsAcrossRounds`, prompt-cache reuse, and prior-run artifact immutability while fixing the stale-path `EROFS`. |
| <a id="D-RRO2"></a>`D-RRO2` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Resolve `access` and `outputsDir` before `prepareContinuationSession` in `tools/tillr-run/run/exec.go`; make `prepareContinuationSession` (`tools/tillr-run/run/pause.go`) append the current run's writable `outputsDir` (when absent from `notice`) with a prior-run read-only warning, and emit read-only wording instead of commit/edit boilerplate when `access == AccessReadOnly`. | 2026-12-22, designer | One runner-level backstop covering both `Resume` and `SessionTurn` across every adapter (`pi`, `claude`, `agy`, `native-agent`). |
| <a id="D-RRO3"></a>`D-RRO3` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Use `canonicalPathWithMissing` for the run-directory carve-out loop (and `targetCanon` / `artifactCanon`) in `laneMountOps` (`tools/tillr-run/run/lane_confine.go`), and `os.MkdirAll` `outputsDir` in `tools/tillr-run/run/exec.go` before `InstallLaneShims` and `confineLaneRun`. | 2026-12-22, designer | Closes the symlinked-`RepoRoot` missing-`OutputDir` carve-out skip and keeps shims and mount namespaces aligned on the same canonical directory. |
| <a id="D-RRO4"></a>`D-RRO4` | **Designer's decision, from an operator-filed request; the owner may overturn it.** Require regression tests in `tools/tillr-drain` and `tools/tillr-run` covering continuation prompt output-path refresh, read-only wording, `laneMountOps` symlinked `OutputDir` carving with read-only prior-run artifacts, and end-to-end resumed read-only JSON verdict writes. | 2026-12-22, designer | Pins every seam of the `EROFS` failure mode so neither continuation prompts nor mount-namespace carving can regress. |
