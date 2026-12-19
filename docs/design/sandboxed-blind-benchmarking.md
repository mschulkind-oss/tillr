---
title: "Blinding benchmark agents and judges with yolo-sandbox"
status: in-review
stage: DESIGN
next: "Rule OQ-SB1, OQ-SB2, and OQ-SB3 before authoring the implementation plan"
tags: [tillr, benchmarks, sandboxing, blinding, design]
summary: "How tillr-trace benchmark wraps candidate arms and blind adjudicators in yolo-sandbox (pivot_root) so agents physically cannot see /workspace, sibling cells, or host session transcripts without requiring a separate manual jail."
---

# Can benchmark arms and judges be physically blinded inside the same jail?

**Status:** 2026-12-19. Nothing built. Current isolation verified against `tools/tillr-trace` (`runBacktestCell`, `stageTempHome`, `MultiHarnessRunner`, `PiRunner`), and sandbox flags verified against live `/bin/yolo-sandbox --help`.

> **In short.** Yes — `yolo-sandbox` replaces `/workspace` via `pivot_root` with the cell's isolated checkout and hides sibling trials and outer home directories inside a Linux user+mount namespace, eliminating the filesystem leaks left by env-only `HOME` staging without forcing the operator to launch a second jail.

**Why it matters.** Today's `tillr-trace benchmark` redirects `HOME` via environment variables, so any candidate arm or judge can still read landed solutions in `/workspace`, sibling `--work-root` cells, or prior session transcripts on disk.

**The shape.** A pure sandbox planner (`PlanCellSandbox`) feeding an effectful cell runner (`RunSandboxedCell`) that wraps candidate arms, blind adjudicators, and post-run gates in `yolo-sandbox`.

**Cost.** Requires Linux user+mount namespaces and `yolo-sandbox` on `PATH` (or an explicit `--sandbox=none` opt-out); adds per-cell namespace setup and per-cell `GOCACHE` cold-build overhead.

**Start at** [§4 Proposed architecture](#4-proposed-architecture) — the mount layouts and pure/effectful split.

**Needs your ruling:** [OQ-SB1](#OQ-SB1), [OQ-SB2](#OQ-SB2), [OQ-SB3](#OQ-SB3).

**Reads with:** [`model-benchmarks-from-drain-records.md`](./model-benchmarks-from-drain-records.md) (cohort selection, freeze, and reading packets), [`observatory-benchmark-explorer.md`](./observatory-benchmark-explorer.md) (how benchmark results and diffs are browsed).

---

## The words

| Word | What it is | What it is not |
| :--- | :--- | :--- |
| **Sandbox cell** | One candidate or adjudicator invocation running inside a `yolo-sandbox` namespace | Not a full workspace jail launched separately by the operator |
| **Mount blinding** | Hiding outer `/workspace`, sibling cells, and outer `$HOME` via `pivot_root` | Not an honor-system prompt instruction or env-var redirect |
| **Candidate arm** | One `(harness, model, effort)` trial replaying a task from `base_sha` | Not a live drain lane |
| **Blind adjudicator** | An adjudicator evaluating anonymized outputs with zero access to labels or history | Not a reviewer reading live `/workspace` |
| **Isolation provenance** | Recorded `isolation_mode`, `sandbox_binary_sha256`, optional `yolo_version`, and `network_mode` per cell | Not an implicit assumption that sandboxing was active |

## 1. Verdict and principles

Wrap every `tillr-trace benchmark` candidate arm, blind adjudicator, and post-run cell verification in `yolo-sandbox` on Linux by default, replacing env-var-only isolation with physical mount blinding.

- **P1. Physical mount blinding beats env-var convention.** An agent must not rely on ignoring paths it can `ls` or `rg`; `pivot_root` removes those paths from its mount namespace.
- **P2. Canonical `/workspace` framing with zero label leakage.** Every sandboxed candidate sees its checkout at `/workspace`, never a path containing `<run-id>-<label>`.
- **P3. Fail-closed blinding provenance.** Every benchmark report records whether cells ran under `yolo-sandbox` or `env-home-only`; silent downgrade is forbidden ([OQ-SB1](#OQ-SB1)).
- **P4. Pure planning, effectful shell.** Computing mounts, env allowlists, and network mode is a pure function tested without namespaces; running `yolo-sandbox` and scrubbing secrets sit in the effectful wrapper.
- **P5. Zero writes to the live workspace or store.** Neither candidate arms nor adjudicators can reach the outer `/workspace` or `.tillr/state.db`.

## 2. What exists today and what still leaks

In `tools/tillr-trace`, `runBacktestCell` (`backtest.go`) already materializes a shallow per-cell git checkout, stages a `0700` temporary `HOME` with dereferenced `0600` credential files via `stageTempHome` (`backtest_home.go`), runs `pi`, `claude`, `codex`, or `agy` via `MultiHarnessRunner` (`backtest_harness.go`), runs optional `tillr-gate` / `--cross-grade`, summarizes spend with `tokenbadger`, and scrubs credentials afterwards.

Because all of that still executes inside the caller's own mount namespace, four leaks remain:

1. **Live `/workspace` visibility.** A candidate can inspect `/workspace` directly — reading landed fixes on `main`, `.tillr/state.db`, or `.tillr/loop/` records from the original run.
2. **Sibling cell visibility.** All cells share `--work-root`, so arm B can inspect arm A's `worktrees/`, `artifacts/`, or `prompts/`.
3. **Outer `$HOME` transcripts and memory.** Redirecting `HOME` via `env` does not prevent an agent or tool from reading `/home/agent/.pi`, `/home/agent/.claude`, `/home/agent/.gemini`, or `/home/agent/.codex` by absolute path.
4. **Stem and label path leakage.** `runBacktestCell` frames the worktree as `<work-root>/worktrees/001-<run-id>-<label>`, exposing both the run ID and candidate label in `pwd` and the brief.

## 3. What `yolo-sandbox` provides

`yolo-sandbox` (shipped in `yolo-jail`) launches a command inside a Linux user+mount namespace:

- `--workdir DIR` mounts `DIR` read-write at `/workspace` inside the sandbox (created if absent) and removes the outer `/workspace` and sibling directories via `pivot_root`.
- `--ro SRC:DST` binds explicit read-only inputs (`SRC` to absolute `DST` inside the sandbox, repeatable), such as anonymized diffs, toolchain stores, or reference files.
- `--rw SRC:DST` binds explicit read-write paths (`SRC` to absolute `DST` inside the sandbox, repeatable), such as a per-cell staged home or per-cell build cache.
- `--home-mode MODE` selects `empty`, `auth-only` (default, binds only agent auth and binaries read-only without transcripts), or `inherit`.
- `--net MODE` selects `inherit` (default) or `none`.
- `--env-clear` starts with a minimal environment (`PATH`, `TERM`, `LANG`, `LC_ALL`, `USER`, certs), and `--env-keep VAR` (repeatable) keeps specific allowlisted variables even if scrubbed by default or `--env-clear`.
- It isolates spawned CLI agents (`pi`, `claude`, `codex`, `agy`), not in-process subagent RPCs, and requires Linux user+mount namespaces.

## 4. Proposed architecture

### 4.1 Pure decision vs. effectful shell

Split sandbox configuration from execution so mount topology and fail-closed rules are unit-tested without kernel namespaces:

- **Pure planner (`PlanCellSandbox`):** Takes `(Platform, SandboxMode, CellRole, WorktreeDir, RunHomeDir, Inputs, Env)` and returns either a `SandboxSpec` (`Workdir`, `ReadOnlyBinds`, `ReadWriteBinds`, `HomeMode`, `NetworkMode`, `CanonicalWorkdir`, `CanonicalScratchDir`, `Env`, `Provenance`) or an explicit refusal error.
- **Effectful shell (`RunSandboxedCell`):** Materializes the cell checkout and temporary `runHome`, invokes `yolo-sandbox` with the planned flags around the harness command, captures `git diff` and `tokenbadger` telemetry after exit, scrubs staged credentials, and writes `Provenance` into the cell record.

### 4.2 Candidate arm mount layout

Every candidate arm runs with `--workdir <cell-worktree>` (seen inside as `/workspace`), canonical brief paths (`/workspace` and a per-cell scratch path without `<label>`), `--env-clear`, and `--env-keep` for explicit safe variables (`HOME`, `XDG_*`, `GOCACHE`, `GOMODCACHE`, `YOLO_NO_LAUNCH_FLAGS`) so outer `TILLR_*` or `YOLO_*` environment variables cannot leak:

| Mount / Setting | Candidate Arm | Post-run Gate / Cross-grade |
| :--- | :--- | :--- |
| `/workspace` | RW cell checkout at `base_sha` (`--workdir`) | RW (or RO) cell checkout (`--workdir`) |
| Outer `/workspace` & sibling cells | Unmounted (`pivot_root`) | Unmounted (`pivot_root`) |
| Toolchains (`/nix`, `/mise`, `/usr`, `/bin`) | Read-only (inherited by `yolo-sandbox`) | Read-only |
| `$HOME` & credentials | Governed by [OQ-SB2](#OQ-SB2) (`--rw` if `runHome` is bound) | Empty temporary `$HOME` (`--home-mode empty`) |
| Go caches (`GOMODCACHE`, `GOCACHE`) | Governed by [OQ-SB3](#OQ-SB3) (`--ro` / `--rw`) | Same as candidate |
| Environment | `--env-clear` + explicit `--env-keep` allowlist | `--env-clear` + explicit `--env-keep` allowlist |
| Network (`--net`) | `inherit` (required for LLM APIs / local brokers) | `none` (offline deterministic verification) |

### 4.3 Blind adjudicator mount layout

`adjudicateBacktestCohort` and `--track2-out` blind dossiers run the adjudicator inside `yolo-sandbox` with:

- `--workdir` pointing to an empty scratch directory (never `/workspace`).
- `--ro <blind-dossier-dir>:/inputs` holding only anonymized diffs, check outputs, and task criteria (with candidate labels, model names, and original run outcomes stripped).
- `--env-clear` with explicit `--env-keep` for the adjudicator's own auth/home variables, preventing outer `TILLR_*` or `YOLO_*` metadata from leaking.
- `--net inherit` only for the adjudicator's own model API call; zero filesystem access to `--work-root` or `/workspace`.

### 4.4 One-writer rules

| State | Single Writer |
| :--- | :--- |
| Cell git checkout | `runBacktestCell` setup/cleanup and the single sandboxed candidate inside it |
| Cell staged `runHome` | `stageTempHome` / `scrubTempHome` and the single sandboxed process ([OQ-SB2](#OQ-SB2)) |
| Cell artifact, diff, and provenance JSON | Outer `runBacktestCell` after the sandboxed child exits |
| Cohort `report.json` and `ground-truth.json` | Cohort coordinator (`runBacktestCommand` / `runBacktestAdjudicate`) |
| Outer `/workspace` and `.tillr/state.db` | Never written by benchmark runs |

### 4.5 Provenance and visibility

Every `BacktestCell`, `report.json`, and `--summary-out` carries:

- `isolation_mode`: `"yolo-sandbox"` or `"env-home-only"` (only when `--sandbox=none` or an approved non-Linux fallback applies).
- `sandbox_binary_sha256`: SHA-256 of the resolved `yolo-sandbox` executable, plus optional `yolo_version` from `yolo --version` when present, captured once at cohort start.
- `network_mode`: `"inherit"` or `"none"`.

## 5. Failure modes and degenerate inputs

| Condition | Behavior | Who finds out |
| :--- | :--- | :--- |
| `yolo-sandbox` missing from `PATH` | Governed by [OQ-SB1](#OQ-SB1): fail closed by default, or warn + `env-home-only` if `--sandbox=none` | CLI stderr + non-zero exit (or cell provenance) |
| Linux user/mount namespaces disabled (`EPERM` / `EINVAL`) | Same as missing binary: never silently pretend blinding succeeded | CLI stderr + cell `error` |
| Non-Linux host (macOS) | Refuse unless `--sandbox=none` is explicitly passed | CLI usage/runtime error |
| Missing/empty credentials for a harness | `stageTempHome` produces zero staged files; harness fails normally without leaking outer `$HOME` | Cell status (`failed` / `error`) |
| Cell timeout (`--timeout`) | Context cancels `yolo-sandbox` process group so child processes inside the namespace are reaped before cleanup | Cell status `timeout` |
| Read-only `GOMODCACHE` misses a module | Build fails cleanly without network/cache corruption if `--net none` gate needs uncached deps | Gate output (`fail`) |

## 6. Non-goals

- Isolating in-process `invoke_subagent` calls (those are controlled by the interactive host harness, not spawned CLI processes).
- Implementing macOS Seatbelt/Apple Container sub-sandboxing in this design (macOS remains `--sandbox=none` until `yolo-sandbox` supports it).
- Changing how `tillr-drain` isolates live production worker lanes (covered separately by `tillr-run` lane fences and XDG `agy-home`).

## 7. Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| **Ask the operator to launch a separate manual jail per round** | Rejected as the primary loop. Slow, manual, and still leaves sibling cells inside that round visible to each other. |
| **Keep env-only `HOME` staging (`stageTempHome`)** | Rejected. Leaves `/workspace`, sibling cells, and outer `/home/agent` readable by absolute path. |
| **Landlock-only shell wrapper around child commands** | Rejected. Restricts child shell commands only, not the spawned agent harness itself, and cannot remap `/workspace` to hide `<label>`. |
| **Wrap `invoke_subagent` instead of `tillr-trace benchmark`** | Rejected. `tillr-trace` already executes spawned CLI harnesses (`pi`, `claude`, `codex`, `agy`) where `yolo-sandbox` applies directly. |

## 8. Risks and mitigations

| Risk | Mitigation |
| :--- | :--- |
| Per-cell `GOCACHE` slows Go test cells | Pre-seed or warm a clean base `GOCACHE` snapshot per cohort if [OQ-SB3](#OQ-SB3) picks per-cell caches |
| `yolo-sandbox --home-mode auth-only` hides session JSONL needed by `tokenbadger` | Settle cleanly in [OQ-SB2](#OQ-SB2) before implementation |
| Harness breaks when `--workdir` is remapped to `/workspace` | Keep `cmd.Dir` inside sandbox as `/workspace` and pass canonical `/workspace` paths in `frameBacktestBrief` |

## 9. What done looks like

- Running `tillr-trace benchmark` with `yolo-sandbox` available sets `isolation_mode: "yolo-sandbox"` in `report.json`, frames briefs with `/workspace` (no `<run-id>-<label>` path), and prevents a probe arm from reading a sentinel file in outer `/workspace`, a sibling cell directory, or outer `/home/agent`.
- Running `tillr-trace benchmark --adjudicate` hides candidate labels and outer `/workspace` from the adjudicator inside `yolo-sandbox`.
- Running post-cell `tillr-gate` executes with `--net none`.
- Removing `yolo-sandbox` from `PATH` refuses to run unblinded unless `--sandbox=none` is explicitly supplied (subject to [OQ-SB1](#OQ-SB1)).

---

## Open Questions

1. 💬 **OQ-SB1: Should `tillr-trace benchmark` fail closed when `yolo-sandbox` is unavailable?**

   Mia runs `tillr-trace benchmark --candidate ...` inside a container or on a developer laptop where `yolo-sandbox` is missing from `PATH` or user namespaces are disabled. Today `tillr-trace` proceeds with env-only `HOME` staging and prints nothing about the leak. Either `tillr-trace` refuses unblinded runs by default, or it falls back with a warning.

   - **A — Fail closed by default (require `--sandbox=none`).** `tillr-trace benchmark` exits non-zero if `yolo-sandbox` cannot start, unless the operator explicitly passes `--sandbox=none` (recording `isolation_mode: "env-home-only"`). No benchmark run can silently masquerade as blinded.
   - **B — Auto-fallback with a stderr warning.** `tillr-trace` logs a warning, runs with `env-home-only`, and records `isolation_mode: "env-home-only"` in `report.json`. Convenient on macOS or restricted containers, but easy to miss in batch runs.

   <!-- vantage: question id=OQ-SB1 leaning="A (Fail closed by default) — unblinded runs invalidate A/B comparisons, so downgrading should require an explicit flag." -->

   _Leaning:_ A (Fail closed by default) — unblinded runs invalidate A/B comparisons, so downgrading should require an explicit flag.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-SB2: How should `$HOME` and `tokenbadger` telemetry cross the sandbox boundary?**

   `runBacktestCell` currently stages a per-cell `0700` `runHome` via `stageTempHome`, lets the harness write session JSONL there, runs `tokenbadger` against `runHome` after exit, and then calls `scrubTempHome`. Inside `yolo-sandbox`, `--home-mode auth-only` creates an internal read-only/ephemeral home rather than writing back to `runHome`, whereas `--home-mode empty` lets `tillr-trace` bind-mount `runHome` read-write as `$HOME`.

   - **A — Bind `stageTempHome`'s per-cell `runHome` RW with `--home-mode empty`.** Preserves `tillr-trace`'s credential allowlist, `0600` dereferencing, post-run `tokenbadger` telemetry, and `scrubTempHome` across all four harnesses (`pi`, `claude`, `codex`, `agy`).
   - **B — Use `yolo-sandbox --home-mode auth-only` plus a separate RW state dir.** Delegates auth projection to `yolo-sandbox` and points XDG state/session dirs at a writable mount, requiring `tokenbadger` and `scrubTempHome` to read the new layout.

   <!-- vantage: question id=OQ-SB2 leaning="A (Bind runHome RW with --home-mode empty) — keeps one credential-staging and tokenbadger path across all harnesses." -->

   _Leaning:_ A (Bind `runHome` RW with `--home-mode empty`) — keeps one credential-staging and `tokenbadger` path across all harnesses.

   **Answer:**
   > _(empty — fill in when decided)_

3. 💬 **OQ-SB3: How should Go build and module caches be mounted for sandboxed coding cells?**

   Today `buildIsolatedHomeEnv` inherits shared `GOCACHE` and `GOMODCACHE` so Go cells do not rebuild the standard library or re-download modules. Inside `yolo-sandbox`, a shared writable `GOCACHE` lets concurrent cells contend on cache locks or observe build artifacts from sibling runs, whereas an isolated empty `GOCACHE` adds cold-compile time to every cell.

   - **A — RO `GOMODCACHE` plus a per-cell writable `GOCACHE`.** Modules stay fast and read-only, while each cell compiles into its own private build cache with zero cross-cell visibility or lock contention.
   - **B — RO `GOMODCACHE` plus shared RW `GOCACHE`.** Keeps warm compile times across cells, at the cost of shared cache lock contention and a minor side-channel between concurrent arms.

   <!-- vantage: question id=OQ-SB3 leaning="A (RO GOMODCACHE + per-cell writable GOCACHE) — prevents cross-cell side channels and lock contention while keeping module downloads off." -->

   _Leaning:_ A (RO `GOMODCACHE` + per-cell writable `GOCACHE`) — prevents cross-cell side channels and lock contention while keeping module downloads off.

   **Answer:**
   > _(empty — fill in when decided)_

---

## Decision Ledger

No rulings settled yet.
