---
title: "Preventative shell shims and run boundaries for tillr lane workers — implementation plan"
status: implemented
stage: BUILT
updated: 2026-12-09
planning-actions: none
depends-on:
  - tillr-lane-shims.md
summary: "Companion implementation plan for tillr-lane-shims.md: all seven tasks (t1–t7) are built (t1–t5 in df35b7da94ec across tillr-run, tillr-gate, tillr-trace, tillr-view, and tillr-drain; t6 and t7 in a2f021683f3f across tillr-drain and tillr-item)."
next: "None — all seven tasks (t1–t7) are built."
---

# Preventative shell shims and run boundaries for tillr lane workers — implementation plan

**Design:** [`tillr-lane-shims.md`](./tillr-lane-shims.md)
**Design stamped at:** `28d4c24a1ac85523ec260e9de4fb8544fa3c0161`
**Tree surveyed at:** `79e3712f3824` (2026-12-03)

## Ground truth and integration traps on `HEAD`

Five owner rulings ([`OQ-LS1`](./tillr-lane-shims.md#OQ-LS1)–[`OQ-LS5`](./tillr-lane-shims.md#OQ-LS5)) and thirteen designer engineering decisions (`D-LS1`–`D-LS13` in [`tillr-lane-shims.md`](./tillr-lane-shims.md#decision-ledger), any of which the owner may overturn) settle the shim framework, command rules, per-run Linux namespace isolation, refusal/bypass trace surfaces, delivery of recorded bypasses into the landing judge's brief, required judge review acknowledgment, and the deduplicated post-landing bypass-review feedback loop. Tasks `t1`–`t5` are built on `df35b7da94ec` ([`tools/tillr-run/shims/`](../../tools/tillr-run/shims/), [`tools/tillr-run/run/lane_shims.go`](../../tools/tillr-run/run/lane_shims.go), [`tools/tillr-gate/shards/suitegrant.go`](../../tools/tillr-gate/shards/suitegrant.go), [`tools/tillr-run/run/lane_confine.go`](../../tools/tillr-run/run/lane_confine.go), [`tools/tillr-drain/internal/boundary/authority_refs.go`](../../tools/tillr-drain/internal/boundary/authority_refs.go), [`tools/tillr-trace/shim.go`](../../tools/tillr-trace/shim.go), and [`ShimRefusalsPanel.tsx`](../../tools/tillr-view/web/src/components/ShimRefusalsPanel.tsx)). Tasks `t6` and `t7` are built in `a2f021683f3f` ([`tools/tillr-drain/internal/shimbypass/shimbypass.go`](../../tools/tillr-drain/internal/shimbypass/shimbypass.go), [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go), [`tools/tillr-item/item/shim_bypass.go`](../../tools/tillr-item/item/shim_bypass.go), and [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go)); all seven tasks (`t1`–`t7`) are built.

Key codebase seams and invariants to preserve across tasks:

1. **Preserve `# tillr-git-guard` and `triage-guard` on `PATH` (`t1`, `t2`).**
   - `installGitGuard` in [`tools/tillr-run/run/git_guard.go`](../../tools/tillr-run/run/git_guard.go) writes `<durableDir>/git-guard/git` starting with `# tillr-git-guard` and `PROTECTED_COMMON_DIR='...'`, which `gitGuardProtectedCommonDirs` (called by `workerProtectedCommonDirs`) in [`tools/tillr-drain/internal/boundary/worktree_authority.go`](../../tools/tillr-drain/internal/boundary/worktree_authority.go) inspects to refuse nested `tillr-drain` invocations and which `isTillrGitGuard` in [`tools/tillr-gate/shards/env.go`](../../tools/tillr-gate/shards/env.go) and `IsTillrGitGuard` in [`tools/tillr-gate/goaffected/env.go`](../../tools/tillr-gate/goaffected/env.go) recognize.
   - `installTriageGuard` in [`tools/tillr-run/run/triage_guard.go`](../../tools/tillr-run/run/triage_guard.go) confines `Request.Seat == "triage"` and read-only `native` `bash` calls with exit `2` and no bypass variable.
   - Order `PATH` as `[<triage-guard/bin>:]<shims/bin>:<git-guard>:<caller PATH>` so `triage-guard` runs first on read-only triage runs and `# tillr-git-guard` stays active behind `<shims/bin>` even when `shims/bin/git` forwards or honors a post-denial bypass.
2. **Compose `lane-bash-env.sh` with `bash-shim.sh` and `TILLR_SEAT_BASH_ENV` (`t1`).**
   - [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) and [`tools/tillr-run/backends/claude/run-claude`](../../tools/tillr-run/backends/claude/run-claude) overwrite `BASH_ENV` with [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh), which sources `${TILLR_SEAT_BASH_ENV}` at startup.
   - Pointing `TILLR_SEAT_BASH_ENV` at `<durableDir>/shims/lane-bash-env.sh` (saving any prior `TILLR_SEAT_BASH_ENV` as `TILLR_PREV_SEAT_BASH_ENV` so `triage-bash-env.sh` still runs) and pointing `BASH_ENV` at `lane-bash-env.sh` when `bash-shim.sh` is not wrapping the adapter (with a per-PID guard `__TILLR_LANE_BASH_ENV_PID=$$` so `lane-bash-env.sh` never double-runs) covers `pi`, `claude`, `native`, and `command` workflow nodes uniformly.
3. **Preserve run-wide `TILLR_LANE_EXEC_ID` across `native/bash.go` tool calls (`t1`, `t2`).**
   - `execBash` in [`tools/tillr-run/native/bash.go`](../../tools/tillr-run/native/bash.go) rotates `TILLR_RUN_EXEC_ID` per `bash` tool call for per-call orphan reaping. `exec.go` must stamp a run-constant `TILLR_LANE_EXEC_ID` in `cmd.Env` and `config.env` (left untouched by `native/bash.go`) so `kill` in a later `native` tool call can signal background children started in an earlier tool call of the same run (`D-LS4`).
4. **Pack launcher cache invalidation and `SupportRevision` (`t1`–`t6`).**
   - [`yolo-packs/tillr/programs/tillr-run/run`](../../yolo-packs/tillr/programs/tillr-run/run) hashes `*.go`, `*.toml`, `*.json`, `go.mod`, `go.sum`, and `support-revision`. Register `tools/tillr-run/shims/**` (excluding `*.go`, `README.md`, and `testdata/`) in `SupportFileLogicalPath` and `ComputeSupportRevision` of [`tools/tillr/packmirror/packmirror.go`](../../tools/tillr/packmirror/packmirror.go) alongside embedding `tools/tillr-run/shims/` into `tillr-run`, and run `just format` (after `git add` on new `.go` files) and `just pack-sync` on every task touching `tools/tillr*`.
5. **Obey `TestArchitecture` in `tools/tillr-drain` (`t4`, `t6`, `t7`).**
   - Adding a new domain `.go` file directly under `tools/tillr-drain/drain/` fails `TestArchitecture`. Place new domain logic under `tools/tillr-drain/internal/<pkg>` (such as `tools/tillr-drain/internal/boundary/`) and wire only thin call sites into existing `drain/*.go` files.
6. **Keep `tillr-trace` as the single trace reader for `tillr-view` (`t5`).**
   - `traceReader` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) invokes `tillr-trace run <id>`. Extend `tillr-trace run <id>` with `shim_refusals` and `shim_bypasses` and read those fields in `tillr-view` rather than parsing `shim-refusals.jsonl` a second time in Go (`RI-57` in [`tillr-utility-contracts.md`](./tillr-utility-contracts.md)).

## Tasks

### Task t1: Stage the per-run shim directory, `lane-bash-env.sh`, and post-denial bypass framework

Build the shared shim staging and helper plumbing in [`tools/tillr-run`](../../tools/tillr-run/) and [`tools/tillr/packmirror`](../../tools/tillr/packmirror/) (`D-LS1`, `D-LS2`, `D-LS3`, `D-LS9`, `D-LS10`, `D-LS12`, [`OQ-LS1`](./tillr-lane-shims.md#OQ-LS1)). Materialize `<durableDir>/shims/bin` (`0555`), `<durableDir>/shims/config.env` (`0444`), and `<durableDir>/shims/lane-bash-env.sh` from embedded scripts under `tools/tillr-run/shims/`, wire `PATH` (`[<triage-guard/bin>:]<shims/bin>:<git-guard>:<caller PATH>`) and `TILLR_SEAT_BASH_ENV` / `BASH_ENV` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) and [`tools/tillr-run/native/bash.go`](../../tools/tillr-run/native/bash.go), register `tools/tillr-run/shims/` in `SupportFileLogicalPath` / `ComputeSupportRevision`, and sync `yolo-packs/tillr/` via `just pack-sync`.

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Verify:** `go run -C tools/tillr-gate . shards tools/tillr-run -k 4 && go test -C tools/tillr ./packmirror ./packsync`
- **Criteria:**
  - **c1:** `tillr-run` embeds `tools/tillr-run/shims/` and stages `<durableDir>/shims/bin` (`0555`), `lane-bash-env.sh`, and a read-only `config.env` (`0444`) pinning canonical physical boundary paths and a run-constant `TILLR_LANE_EXEC_ID` preserved across `native/bash.go` tool calls (`D-LS1`, `D-LS4`).
  - **c2:** `PATH` orders `<shims/bin>` ahead of `# tillr-git-guard` and behind any read-only `<triage-guard/bin>`, every shim helper strips only `$TILLR_SHIM_BIN` before resolving the next executable on `PATH` (`D-LS2`), and `lane-bash-env.sh` chains cleanly with `TILLR_SEAT_BASH_ENV` and `tools/tillr-trace/bash-shim.sh` across `pi`, `claude`, `native`, and `command` runs without double-sourcing.
  - **c3:** The shared refusal helper writes two-line `tillr-shim (<tool>/<rule>): ...` + `  Remedy: ...` diagnostics to `stderr` (`D-LS9`), appends `kind: "shim.refusal"` JSONL lines to `$TILLR_SHIM_LOG` (`$TILLR_TRACE_DIR/shim-refusals.jsonl`, fallback `<durableDir>/shim-refusals.jsonl`) fail-open on refusal log I/O while always exiting `1` (`D-LS3`, `D-LS10`).
  - **c4:** For bypassable rules, `TILLR_SHIM_BYPASS_<TOOL>_<RULE>="<non-empty reason>"` is honored only when `$TILLR_SHIM_LOG` already records a prior `shim.refusal` for that `(tool, rule)` in the same run, rejects empty/whitespace or boolean-literal (`1`, `true`, `yes`) reasons with exit `1`, and appends `kind: "shim.bypass"` with `reason` before forwarding ([`OQ-LS1`](./tillr-lane-shims.md#OQ-LS1), `D-LS12`).
  - **c5:** `packmirror.SupportFileLogicalPath` and `ComputeSupportRevision` include `tools/tillr-run/shims/` runtime files, and `just pack-sync` + `packsync` checks pass cleanly.

### Task t2: Implement process-signaling, Git, protected-path, store/CLI, and `just` lane shims

Populate `tools/tillr-run/shims/` with the concrete command wrappers for process signaling (`pkill`, `killall`, `kill` binary + `lane-bash-env.sh` `kill` function), shared Git state (`git`), protected paths (`rm`, `mv`, `cp`, `ln`, `install`, `truncate`), live store/CLI protection (`sqlite3`, `tillr`, `tillr-*`), and root `.justfile` lifecycle recipes (`just`), together with the automated `D-LS11` test suite in `tools/tillr-run` and `just pack-sync`.

- **Seat:** build
- **After:** t1
- **Waits on questions:** none
- **Verify:** `go run -C tools/tillr-gate . shards tools/tillr-run -k 4 && go test -C tools/tillr ./packsync`
- **Criteria:**
  - **c1:** `pkill` and `killall` exit `1` with remedies, while both `$TILLR_SHIM_BIN/kill` and the `lane-bash-env.sh` `kill()` function allow `-l`/`-L`, `%job` specs, and child PIDs/PGIDs carrying matching `TILLR_LANE_EXEC_ID` / `TILLR_RUN_EXEC_ID` outside `TILLR_RUNNER_LINEAGE` and refuse `0`, `-1`, and outside processes (`D-LS4`).
  - **c2:** When `TILLR_GIT_LANDING=1` and `--git-common-dir` or a local `push` target resolves to `$TILLR_REPO_COMMON_DIR`, `shims/bin/git` refuses `update-ref` on `refs/tillr/*`, `main`, `patch/*`, trunk `HEAD`, or sibling `refs/heads/tillr/*`, local `push` / `fetch --update-head-ok` / `pull` / `receive-pack`, branch/reset mutations on `main` / `patch/*` / sibling branches, `worktree` mutations outside `$TILLR_SCRATCH_DIR`, and `gc`/`repack`/`prune`/`pack-refs`, while passing `$TILLR_LANE_BRANCH` commits, scratch worktrees, and `$TMPDIR` `git init` fixtures through (`D-LS5`).
  - **c3:** `rm`, `mv`, and destination operands of `cp`, `ln`, `install`, and `truncate` resolve physical parent directories (`cd -P` + `pwd -P`) and refuse targets or ancestor deletions covering `.git/tillr-gate`, `.git/refs/tillr`, repo lock files, `.git/hooks`, `.git/worktrees` outside scratch, `.tillr/` outside `$TILLR_SCRATCH_DIR` and `$TILLR_OUTPUT_DIR`, sibling lanes, and `<repo-root>` outside `$TILLR_TARGET_DIR` (`D-LS6`).
  - **c4:** `sqlite3`, `tillr`, and `tillr-*` refuse invocations targeting `$TILLR_LOOP_STORE` or `--root <repo-root>` while passing temp stores/roots through (`D-LS7`), and `just` refuses repo/worktree `.justfile` recipes `done`, `tillr-build`, `tillr-roll`, `tillr-keep`, `tillr-restart`, and `pack-docs` while passing `pack-sync`, `pack-sync-test`, `go-test-shards`, and `format` through.
  - **c5:** Automated tests in `tools/tillr-run` verify allow/refuse behavior across `bash -c`, `/bin/sh -c`, `just`, `go test`, downstream `yolo-jail` `block/` chaining, `config.env` immutability against shell env overrides, and post-denial `TILLR_SHIM_BYPASS_<TOOL>_<RULE>` logging (`D-LS11`, `D-LS12`), with `yolo-packs/tillr/` synced.

### Task t3: Enforce the whole-module `go test` shim and matching `tillr-gate shards` lane guard

Implement `tools/tillr-run/shims/go` and extend the worker guard in [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards) (`CheckCachedWorkerRefusal` in [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go)) so ungranted whole-module `go test ./...`, unnarrowed `> 25`-test package runs, and ungranted in-repo `tillr-gate shards` runs inside a lane (`TILLR_RUN_ID` set) exit `1` with the compile-check, targeted `-run`, and granted `shards` remedies ([`OQ-LS2`](./tillr-lane-shims.md#OQ-LS2), [`OQ-ER2`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2)), while keeping `$TMPDIR` and scratch fixtures green.

- **Seat:** build
- **After:** t2
- **Waits on questions:** none
- **Verify:** `go run -C tools/tillr-gate . shards tools/tillr-run -k 4 && go test -C tools/tillr-gate ./shards && go test -C tools/tillr ./packsync`
- **Criteria:**
  - **c1:** On repository modules (`TILLR_GIT_LANDING=1`, outside `$TMPDIR` and scratch), `shims/bin/go` refuses unnarrowed `go test ./...` and unnarrowed `> 25`-test package runs when no loop-staged suite grant covers the module, exiting `1`, printing the `go test -exec true ./...` compile check, diff-derived `-run` command (when edited `*_test.go` files exist), and `go run -C tools/tillr-gate . shards <module> -k 6` note, and appending `kind: "shim.refusal"` (`rule: "whole-suite"`) ([`OQ-LS2`](./tillr-lane-shims.md#OQ-LS2)).
  - **c2:** `go build`, `go vet`, `go list`, `go tool`, `go test -c`, `go test -exec true ./...`, `go test ... -run <pattern>`, small packages (`<= 25` tests), and fixture modules under `$TMPDIR` pass straight through `shims/bin/go`.
  - **c3:** Under `TILLR_RUN_ID`, `tillr-gate shards` refuses ungranted runs targeting repository modules or `.forks/` with the same remedy and `shim.refusal` log entry while keeping synthetic fixture tests under `$TMPDIR` green when `TILLR_RUN_ID` is set.
  - **c4:** `go/whole-suite` and `tillr-gate shards` reject `TILLR_SHIM_BYPASS_GO_WHOLE_SUITE` self-bypasses ([`OQ-ER2`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2)), honoring only loop-written single-use suite grants, and `just pack-sync` passes.

### Task t4: Add per-run Linux PID and mount namespace confinement and authority-side ref directory setup

Implement [`OQ-LS3`](./tillr-lane-shims.md#OQ-LS3) and `D-LS8` across [`tools/tillr-run/run`](../../tools/tillr-run/run/) (extending the Linux self-reexec namespace machinery in [`tools/tillr-run/run/triage_guard_linux.go`](../../tools/tillr-run/run/triage_guard_linux.go)) and [`tools/tillr-drain`](../../tools/tillr-drain/) (placing new domain helpers under `tools/tillr-drain/internal/boundary/` so `TestArchitecture` stays green — no new domain `.go` file in `tools/tillr-drain/drain/`).

- **Seat:** build
- **After:** t2
- **Waits on questions:** none
- **Verify:** `go run -C tools/tillr-gate . shards tools/tillr-run -k 4 && go test -C tools/tillr-drain ./internal/boundary ./drain -run 'TestArchitecture|Test.*Boundary|Test.*Ref' && go test -C tools/tillr ./packsync`
- **Criteria:**
  - **c1:** Drain startup and pre-mount setup ensure `<common-dir>/refs/tillr`, `<common-dir>/refs/heads/patch`, and `<common-dir>/tillr-gate` exist before worker runs start, and internal `refs/tillr/*` writers in `tillr-drain` verify `LoopLock` or `land.lock` preconditions (`D-LS8`), keeping `TestArchitecture` green.
  - **c2:** Where Linux permits `CLONE_NEWPID | CLONE_NEWNS` (without `CLONE_NEWUSER` when `euid == 0`), `tillr-run` executes lane runs inside a private PID and mount namespace (`MS_REC | MS_PRIVATE` on `/`, private `/proc`, and read-only bind-remounts preserving `statvfs` flags on `.git/refs/tillr`, `.git/tillr-gate`, `.git/refs/heads/main` and `.git/refs/heads/patch` on lane worktrees, and `.tillr/` outside `$TILLR_TARGET_DIR`, `$TILLR_SCRATCH_DIR`, `$TILLR_OUTPUT_DIR`, and `$TILLR_TRACE_DIR`, plus read-only `<durableDir>/shims`) while keeping `git commit` on `$TILLR_LANE_BRANCH` working ([`OQ-LS3`](./tillr-lane-shims.md#OQ-LS3)).
  - **c3:** Inside the Linux namespace, direct syscalls and `/bin/*` invocations cannot see or signal processes outside the run (`ESRCH`) and fail with `EROFS` on writes to `.git/refs/tillr`, `.git/tillr-gate`, `.tillr/state.db`, sibling lanes, and `<durableDir>/shims/config.env`, while composing cleanly with `triage` / `read_only` mounts.
  - **c4:** On macOS or unprivileged Linux hosts where `CLONE_NEWPID | CLONE_NEWNS` is unavailable (`EPERM`), `tillr-run` records an explicit structured diagnostic rather than failing silently and runs with the `PATH` and `BASH_ENV` shims ([`OQ-LS3`](./tillr-lane-shims.md#OQ-LS3)), with `yolo-packs/tillr/` synced via `just pack-sync`.

### Task t5: Surface shim refusals and bypasses in `tillr-trace` and Observatory Run Detail

Add `tillr-trace refusals` and per-run `shim_refusals` / `shim_bypasses` output in [`tools/tillr-trace`](../../tools/tillr-trace/), and render a `Shim refusals & bypasses` section on Observatory Run Detail in [`tools/tillr-view`](../../tools/tillr-view/) via `traceReader` ([`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go)) without adding counters to `tillr view status` or Observatory Home ([`OQ-LS4`](./tillr-lane-shims.md#OQ-LS4), `D-LS10`, `D-LS12`). Rebuild `tools/tillr-view/web/dist` if front-end TypeScript files change, keeping TypeScript file-size budgets green, and run `just pack-sync`.

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-trace ./... && go test -C tools/tillr-view ./... && go test -C tools/tillr ./tillrdocs ./packsync`
- **Criteria:**
  - **c1:** `tillr-trace refusals [--runs N] [--loop-dir <dir>] [--json]` scans `<loop-dir>/run-*/shim-refusals.jsonl` on demand with zero `.tillr/state.db` writes, reporting per-`(tool, rule)` refusal counts across lanes/items alongside every `kind: "shim.bypass"` entry and its `reason`, with `--help` and [`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md) updated (`D-LS10`, `D-LS12`).
  - **c2:** `tillr-trace run <run-id>` (both human text and `--json`) includes `shim_refusals` and `shim_bypasses` parsed from `<run-dir>/shim-refusals.jsonl` when present.
  - **c3:** `tillr-view` reads `shim_refusals` and `shim_bypasses` through `traceReader` (`tillr-trace run <id>`) and displays a `Shim refusals & bypasses` summary and table on Observatory Run Detail while leaving `tillr view status` and Observatory Home free of refusal counters ([`OQ-LS4`](./tillr-lane-shims.md#OQ-LS4)).
  - **c4:** `tools/tillr-view/web` Vitest tests, Go tests in `tillr-trace` and `tillr-view`, TypeScript file-size budgets, and `just pack-sync` (`web/dist` + pack mirror) all pass.

### Task t6: Render recorded shim bypasses into the landing judge and workflow evaluator briefs

Implement the judge-visibility half of [`OQ-LS1`](./tillr-lane-shims.md#OQ-LS1) and `D-LS12` in [`tools/tillr-drain`](../../tools/tillr-drain/): collect every `kind: "shim.bypass"` entry from `<loop-dir>/<run-id>/shim-refusals.jsonl` across the candidate attempt's runs and render a `## Recorded shim bypasses` section (`(run_id, tool, rule, argv, target, reason)`, or `(none)` when empty) into `stageJudge` ([`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)) and workflow evaluator staging ([`tools/tillr-drain/drain/workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go)), placing any new domain reader package under `tools/tillr-drain/internal/` to keep `TestArchitecture` green.

- **Seat:** build
- **After:** t1, t4
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-drain ./drain -run 'TestArchitecture|Test.*Judge.*Brief|TestWorkflowEvaluator' && go test -C tools/tillr ./packsync`
- **Criteria:**
  - **c1:** A helper in `tools/tillr-drain/internal/` reads `kind: "shim.bypass"` entries (`run_id`, `tool`, `rule`, `reason`, `argv`, `target`, `ts`) from `<loop-dir>/<run-id>/shim-refusals.jsonl` across all runs of the candidate's attempt, ignoring ordinary self-corrected `shim.refusal` lines and keeping `TestArchitecture` green.
  - **c2:** Both `stageJudge` and workflow evaluator staging include a deterministic `## Recorded shim bypasses` section in the judge/evaluator brief listing each bypass and its worker-supplied `reason` (or `(none)` when no bypass occurred) ([`OQ-LS1`](./tillr-lane-shims.md#OQ-LS1), `D-LS12`).
  - **c3:** Unit tests in `tools/tillr-drain` verify both the `(none)` brief case and multi-run `shim.bypass` rendering across plain `stageJudge` and workflow evaluator paths, with `just pack-sync` clean.

### Task t7: Enforce the landing judge's bypass acknowledgment and post-landing remediation feedback loop

Implement [`OQ-LS5`](./tillr-lane-shims.md#OQ-LS5) and `D-LS13` across [`tools/tillr-item/item`](../../tools/tillr-item/item/) (`JudgeOptions.RecordedShimBypasses`, `JudgeOutput.shim_bypass_review`, and `CheckJudge`) and [`tools/tillr-drain`](../../tools/tillr-drain/) (`stageJudge`, `workflow_evaluator.go`, and post-landing settlement, placing new domain logic under `tools/tillr-drain/internal/` so `TestArchitecture` stays green), then stamp [`tillr-lane-shims.md`](./tillr-lane-shims.md) and this plan once all seven tasks are built.

- **Seat:** build
- **After:** t3, t5, t6
- **Waits on questions:** none
- **Verify:** `go test -C tools/tillr-item ./item -run 'Test.*Judge' && go test -C tools/tillr-drain ./drain -run 'TestArchitecture|Test.*Judge' && go test -C tools/tillr ./packsync`
- **Criteria:**
  - **c1:** `JudgeOptions` carries caller-resolved `RecordedShimBypasses`, `JudgeOutput` accepts top-level `shim_bypass_review` (`[{tool, rule, disposition, note}]`), and `CheckJudge` rejects `outcome: "pass"` (`rule: "shim-bypass-review"`) whenever any distinct recorded `(tool, rule)` lacks an entry with `disposition: "justified"` and a non-empty `note`, while leaving zero-bypass candidates and `outcome: "fail"` verdicts unaffected ([`OQ-LS5`](./tillr-lane-shims.md#OQ-LS5), `D-LS13`).
  - **c2:** When one or more recorded bypasses exist, `stageJudge` and workflow evaluator staging instruct the judge to weigh each bypass and emit `shim_bypass_review`, and pass `RecordedShimBypasses` into `CheckJudge` ([`OQ-LS5`](./tillr-lane-shims.md#OQ-LS5), `D-LS13`).
  - **c3:** When a candidate with justified `shim.bypass` entries lands, `tillr-drain` (via a helper under `tools/tillr-drain/internal/` keeping `TestArchitecture` green) calls `item.FileRequest` once per distinct `(tool, rule)` with `dedup_key = "shim-bypass:<tool>/<rule>"` and `filed_by = "tillr-drain"`, attaching corroborating `(item_id, run_id, reason)` evidence when an open review item already exists and logging a structured warning without rolling back the landed commit on transient filing errors; rejected `"unjustified"` bypasses do not file review items ([`OQ-LS5`](./tillr-lane-shims.md#OQ-LS5), `D-LS13`).
  - **c4:** Automated tests in `tools/tillr-item` and `tools/tillr-drain` verify zero-bypass pass, justified-acknowledged pass, unacknowledged-pass rejection, unjustified rejection, and deduplicated post-landing feedback-loop filing/corroboration while keeping `TestArchitecture` and `just pack-sync` green.
