---
title: "Preventative shell shims and run boundaries for tillr lane workers"
status: in-review
stage: DESIGN
tags:
  - tillr
  - run
  - drain
  - safety
  - shims
  - design
summary: "Replaces post-hoc boundary crashes and advisory brief rules with preventative per-run command shims (PATH wrappers chained ahead of yolo-jail's block directory plus a BASH_ENV kill-builtin wrapper) injected by tillr-run, backed by per-run PID and mount isolation wherever the kernel permits it."
next: "Build the independent tasks in tillr-lane-shims-plan.md while OQ-LS5 awaits the owner's ruling for the final judge-weighing task."
depends-on:
  - ../tillr/decision-provenance-review.md
  - ./tillr-vocabulary.md
  - ./session-recording.md
related:
  - ./tillr-lane-shims-plan.md
  - ./tillr-evidence-registry-and-suite-guardrail.md
---

# Preventative shell shims and run boundaries for tillr lane workers

**Status:** Unbuilt as a lane-shim layer: `rg -l 'shim-refusals|TILLR_SHIM|lane-bash-env' tools` returns nothing, and `tools/tillr-run/shims/` does not exist (narrow guards added later on `HEAD` cover shared trunk Git config/init in [`tools/tillr-run/run/git_guard.go`](../../tools/tillr-run/run/git_guard.go) and read-only `triage` / `native` `bash` confinement in [`tools/tillr-run/run/triage_guard.go`](../../tools/tillr-run/run/triage_guard.go)). Four policies are owner rulings ([the ledger](#decision-ledger)); the effect of a bypass on the landing judgment ([OQ-LS5](#OQ-LS5)) is the one open question. Companion implementation plan: [`tillr-lane-shims-plan.md`](./tillr-lane-shims-plan.md).

> **In short.** A tillr lane worker runs as the same user (`uid=0` inside the jail) in the same process and filesystem namespace as the drain loop, the landing gate, the after-merge proof, and every sibling lane, restrained mainly by prose in its brief and a post-hoc snapshot check that stops the loop *after* shared state has already changed. Injecting a per-run shim directory first on `PATH` and a `BASH_ENV` builtin wrapper from [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) blocks cross-run kills, shared `refs/tillr/` updates, writes to `/workspace/.git/tillr-gate/` and `.tillr/state.db`, cross-lane `rm`/`mv`, and root build recipes *before* they execute — printing the exact remedy and logging each refusal to the run's trace directory — while per-run Linux PID and mount isolation, where supported, stops direct system calls and `/bin/*` bypasses at the kernel boundary.

**Why it matters.** Nothing stops a lane worker from killing test-shard processes outside its run (the after-merge proof then reads the signal as a failed suite), moving `refs/tillr/green`, writing under `/workspace/.git/tillr-gate/`, changing `refs/tillr/stranded/*` inside the drain's boundary bracket, or saturating shared cores with an unsharded `go test ./...` or an eight-binary `just tillr-build` ([Section 1](#1-what-a-brief-cannot-enforce)).

**The shape.** `tillr-run exec` materializes a read-only shim directory per run ahead of `PATH` (chaining to `yolo-jail`'s `/home/agent/.yolo/bin/block/` rather than replacing it) and prepends a `kill` builtin wrapper to `BASH_ENV` ahead of [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh) ([Section 3](#3-which-commands-get-a-shim-and-what-each-refuses), [Section 4](#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them)). Where the kernel allows `CLONE_NEWPID | CLONE_NEWNS` (measured in [Section 5](#5-what-shims-cannot-stop-and-what-backs-them-up)), `tillr-run` will also isolate the run's `/proc` view and bind-mount shared refs, `.git/tillr-gate/`, `.tillr/state.db`, and sibling lanes read-only ([Section 5](#5-what-shims-cannot-stop-and-what-backs-them-up)).

**Cost.** Zero model tokens and under 2 ms of startup per run; shell invocations that pass through add one POSIX shell exec (~1–2 ms) only on the nine shimmed command names.

**Start at [Section 3](#3-which-commands-get-a-shim-and-what-each-refuses)** for the command matrix, [Section 4](#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them) for how `pi`, `claude -p`, `just`, `go test`, and `python3` inherit the boundary, and [Section 5](#5-what-shims-cannot-stop-and-what-backs-them-up) for what bypasses a shell shim and what stops it at the kernel level.

**Needs your ruling:** [OQ-LS5](#OQ-LS5) — how should the landing judge weigh a bypass after reading its reason?

**Reads with:** [the decision provenance review](../tillr/decision-provenance-review.md) ([OQ-PR21](../tillr/decision-provenance-review.md#OQ-PR21) and [OQ-PR22](../tillr/decision-provenance-review.md#OQ-PR22) on owner rulings versus engineering detail), [the vocabulary](./tillr-vocabulary.md) ([OQ-VO5](./tillr-vocabulary.md#OQ-VO5) and [OQ-VO6](./tillr-vocabulary.md#OQ-VO6) on the `git-landing` charter and green proof), [session recording](./session-recording.md) (the `BASH_ENV` trace seam and the no-derived-index ruling), and the companion implementation plan [`tillr-lane-shims-plan.md`](./tillr-lane-shims-plan.md).

---

## 1. What a brief cannot enforce

Every worker brief rendered from [`tools/tillr-run/backends/brief-template.md`](../../tools/tillr-run/backends/brief-template.md) tells the worker to edit only inside its target worktree, never to kill processes by pattern, never to run `just done`, and to run full suites on sharded Go modules through [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards). None of those instructions is enforced before a command executes. Inside a `yolo-jail` container, the drain loop, its gate and after-merge proof, `tillr-roll`, interactive shells, and every lane worker run as the same user (`id` prints `uid=0(root) gid=0(root)`). Four classes of command show what prose and after-the-fact checks leave open:

1. **Pattern kills that hit the trunk proof and other lanes.** `pkill -f go-test-shards` from a lane kills shard runners outside its own run. The check-result classifier ([`tools/tillr/checkresult/classify.go`](../../tools/tillr/checkresult/classify.go)) reads an exit that encodes an outside signal as no verdict, which covers one `SIGTERM` on the gate; `pkill -9`, repeated kills, and kills that hit sibling lane workers, `tillr-roll`, or `tillr-drain` itself still succeed.
2. **A test that writes the live repository's proof state.** A Go test in a lane worktree that roots its fixture at `/workspace` instead of an isolated `git init` directory can move `refs/tillr/green` and write under `/workspace/.git/tillr-gate/`. Two guards exist: `LoopLock` in [`tools/tillr-drain/heavyrun/heavy_authority.go`](../../tools/tillr-drain/heavyrun/heavy_authority.go) and a `TestMain` guard in [`tools/tillr-drain/drain/real_repo_guard_test.go`](../../tools/tillr-drain/drain/real_repo_guard_test.go). They cover the heavy runner inside Go processes and `go test` in one package. Any shell command, script, or test in another package can still call `git update-ref refs/tillr/*`, write `/workspace/.git/tillr-gate/`, open `.tillr/state.db`, or `rm` another lane's directory.
3. **A worker changing `refs/tillr/stranded/*`.** [`tools/tillr-drain/internal/boundary/boundary.go`](../../tools/tillr-drain/internal/boundary/boundary.go) (`TakeBoundary` and `Compare`) detects a shared-ref change only after the run finishes, and then halts the whole drain with `StopHostBoundaryViolation`. A comparison after the run turns one worker's mistake into a loop stop after the damage is done.
4. **Whole-module `go test ./...` and `just tillr-build` from a lane worktree.** An unsharded `go test ./...` in a sharded Go module bypasses the machine-wide lock pool in [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards); measured unsharded, the `tillr-drain` module's 1,166 tests take 171 s. `just tillr-build` ([`.justfile`](../../.justfile)) checks out `refs/tillr/green`, so it ignores every edit on the lane branch, and compiles all eight Go binaries.

---

## 2. How `yolo-jail` shims work, and where a lane differs

The container's own preventative shims live in `/home/agent/.yolo/bin/block/`. Reading `find`, `grep`, `rm`, `mv`, and `git` there, alongside `/home/agent/.bashrc` and `yolo config-ref`, shows how they work:

- **One directory first on `PATH`.** At container boot, `yolo` writes POSIX `#!/bin/sh` scripts into `/home/agent/.yolo/bin/block/` and places that directory ahead of `/home/agent/.yolo/bin/launch/`, `/bin`, and `/usr/bin` in both the container's boot `PATH` and `/home/agent/.bashrc`. It defines no shell functions (`bash -c 'declare -f'` and `bash -ic 'declare -f'` print nothing).
- **Two preventative shim shapes** (alongside credential-broker forwarders for `aws`, `gh`, and `git-remote-yolo`):
  1. *Wrong-tool / wrong-flag blockers* (`find` and `grep`, configured by `security.blocked_tools` in the `guardrails` pack): `find` exits `127` unconditionally; `grep` scans `"$@"` for `--recursive` or `-r`/`-R`/`-*[rR]*` and exits `127`, forwarding non-recursive pipe and single-file calls via `exec /bin/grep "$@"`. Both print why the form was blocked and a `Suggestion: Try: ...` line on `stderr`.
  2. *Protected-tree guards* (`rm`, `mv`, `git`): `rm` and `mv` resolve each operand's parent directory physically with `cd -P` and `pwd -P` (`_yg_resolve`) and refuse any path inside `/workspace/.yolo` or any ancestor directory that contains `/workspace/.yolo` (`/` or `/workspace`), exempting the durable scratch subtree beneath it (`exit 1`). `git` intercepts `git clean` (handling `-C`, `--git-dir`, and `--work-tree`), normalizes dot segments, and refuses cleaning `/workspace/.yolo` unless `-e .yolo` is present (`exit 1`).
- **Bypass and logging.** Every `yolo` block shim checks `[ "${YOLO_BYPASS_SHIMS:-}" = 1 ]` at line 2 (and mentions that variable in its error footer on `rm`, `mv`, and `git`), hardcodes `/bin/<tool>` for pass-through, and writes no structured log record (`rg -n receipt /home/agent/.yolo/bin/block/` returns nothing).

Modeled directly on that pattern, a **lane shim** *(coined here: a preventative wrapper executable or `BASH_ENV` builtin function injected by `tillr-run` into one worker execution's environment; not a container-wide `yolo` shim and not a post-hoc `boundary.go` snapshot check)* must handle four differences between a whole container and one worker run inside it:

| Dimension | `yolo-jail` (`/home/agent/.yolo/bin/block/`) | `tillr` lane worker (`tillr-run exec`) |
| :--- | :--- | :--- |
| **Who sees it** | Every process in the container, interactive or unattended | Only child processes of `tillr-run exec` — never `tillr-drain`, `tillr-gate`, the heavy proof, `tillr-roll`, or interactive shells |
| **Pass-through target** | Hardcodes `exec /bin/<tool> "$@"` because nothing sits between `block/` and `/bin` | **Must chain down `PATH`** after removing its own shim directory (`D-LS2`); calling `/bin/rm` directly would bypass `yolo`'s `/home/agent/.yolo/bin/block/rm` guard on `/workspace/.yolo` |
| **Shell builtins & `.bashrc`** | Only external binaries (`find`, `grep`, `rm`, `mv`, `git`) are guarded | `kill` is a shell builtin in both `bash` and `/bin/sh` (`bash -c 'type -a kill'` and `/bin/sh -c 'type kill'` both report `kill is a shell builtin` ahead of `/bin/kill`), and `/home/agent/.bashrc` resets `PATH` unconditionally on `bash -ic`/`-lc` |
| **Self-service bypass** | Prints `(YOLO_BYPASS_SHIMS=1 bypasses this shim.)` for an interactive session | After a denial, the worker may bypass the named shim, not the whole set; each use and its reason are logged ([OQ-LS1](#OQ-LS1)) |

---

## 3. Which commands get a shim and what each refuses

Every lane shim exits `1` on a refusal rather than `127` (`D-LS3`). In POSIX shells — and in the check-result classifier, which reads exits `124`, `125`, `126`, `127` and `137` as "could not answer" ([`tools/tillr/checkresult/classify.go`](../../tools/tillr/checkresult/classify.go)) — exit `127` means "executable not installed," which causes models to try fallback commands (`killall`, `ps | awk | xargs kill`, `python3 -c 'os.remove(...)'`). Exit `1` with a structured refusal and remedy tells scripts and models alike that the tool exists and rejected the specific target by policy.

| Family | Shimmed names | Refused in a lane worker | Passed through to next `PATH` entry |
| :--- | :--- | :--- | :--- |
| **Process signaling** | `pkill`, `killall`, `kill` (`PATH` binary + `BASH_ENV` `kill` function) | Every `pkill` and `killall` call; `kill` targeting `0`, `-1`, any `<pid>` not bearing this execution's `TILLR_RUN_EXEC_ID` in `/proc/<pid>/environ`, any `<pid>` in the runner's ancestor lineage, or any `-<pgid>` with a live member outside this execution (`D-LS4`) | `kill -l` / `-L`; shell `%job` specs (`builtin kill`); `kill` of child PIDs and process groups started inside this `tillr-run exec` |
| **Shared Git refs & common dir** | `git` | When the target repo's `--git-common-dir` (or a local `git push` destination) resolves to `$TILLR_REPO_COMMON_DIR`: `update-ref` on `refs/tillr/*`, `refs/heads/main`, `refs/heads/patch/*`, main-checkout `HEAD`, or another lane's `refs/heads/tillr/*`; any `push`; `fetch --update-head-ok`, `pull`, `receive-pack`; `branch`/`tag`/`checkout -B`/`switch -C`/`reset` mutating `main`, `patch/*`, or another lane's branch; `worktree` (`remove`, `prune`, `move`, `unlock`, `repair`) outside `$TILLR_SCRATCH_DIR`; `gc`, `repack`, `prune`, `pack-refs` (`D-LS5`) | Normal commits, merges, rebases, diffs, status, `log`, `rev-parse`, and `show-ref` on `$TILLR_LANE_BRANCH`; scratch subagent worktrees under `$TILLR_SCRATCH_DIR`; **all** `git` commands inside isolated fixture repos (`git init` in `$TMPDIR` or scratch) |
| **Protected paths & live store** | `rm`, `mv`, `cp`, `ln`, `install`, `truncate`, `sqlite3`, `tillr`, `tillr-*` | Physical paths (or ancestor dirs holding them) resolving to `/workspace/.git/tillr-gate`, `/workspace/.git/refs/tillr`, `/workspace/.git/land.lock*`, `/workspace/.git/tillr-loop.lock`, `/workspace/.git/hooks`, `/workspace/.git/worktrees` (outside scratch), `/workspace/.tillr/` (except `$TILLR_SCRATCH_DIR` and `$TILLR_OUTPUT_DIR`), any sibling lane `$TILLR_LANE_ROOT/<other>`, or `/workspace` outside `$TILLR_TARGET_DIR` (`D-LS6`); `sqlite3` opening files under `/workspace/.tillr/` or `.git/tillr-gate/`; `tillr` / `tillr-*` targeting `$TILLR_LOOP_STORE` or `--root /workspace` (`D-LS7`) | Edits, moves, and removals inside `$TILLR_TARGET_DIR` (`<lane>/worktree` or staged target), `$TILLR_SCRATCH_DIR`, `$TILLR_OUTPUT_DIR`, and `$TMPDIR`; `sqlite3` and `tillr* --store <tmp> --root <tmp>` against test fixtures |
| **Root recipes & Go suites** | `just`, `go` | `just` against the repo/worktree `.justfile` for `done`, `tillr-build`, `tillr-roll`, `tillr-keep`, `tillr-restart`, and `pack-docs`; unsharded whole-module `go test` on the seven sharded Go modules per [OQ-LS2](#OQ-LS2) | `just pack-sync`, `just pack-sync-test`, `just go-test-shards`; `go build`, `go vet`, `go list`, `go tool`, `go test -c`, `go test ... -run <pattern>`, non-sharded modules, and all `go test` runs inside temp fixture modules |

### Key scoping details that keep tests and extensions working

1. **Identifying processes this run started (`D-LS4`).** [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) mints a fresh 128-bit random `TILLR_RUN_EXEC_ID` per `Exec` call (`newExecID()`) and places it *only* in `cmd.Env` of the adapter child — never in `tillr-drain`, `tillr-gate`, the after-merge proof, `tillr-roll`, or sibling lanes (`tools/tillr-run/run/children.go` uses the same marker for post-run orphan cleanup). Because [`tools/tillr-run/native/bash.go`](../../tools/tillr-run/native/bash.go) rotates `TILLR_RUN_EXEC_ID` per `bash` tool call for per-call orphan reaping, `exec.go` also stamps `TILLR_LANE_EXEC_ID` with the run's execution ID in both `cmd.Env` and `config.env` (`native/bash.go` preserves `TILLR_LANE_EXEC_ID` unchanged across tool calls). Checking `/proc/<pid>/environ` for `TILLR_LANE_EXEC_ID=$TILLR_LANE_EXEC_ID` (or `TILLR_RUN_EXEC_ID=$TILLR_RUN_EXEC_ID`, while excluding the adapter wrapper's own PID in `TILLR_RUNNER_LINEAGE`) requires no daemon and never matches another lane or the proof. For a negative target `-<pgid>`, the `kill` shim scans `/proc/[0-9]*/stat` for processes whose `pgrp == <pgid>` and refuses unless at least one exists and every member carries this run's execution marker.
2. **Distinguishing the live repository from test fixture repositories (`D-LS5`).** Unit suites in `tools/tillr-drain`, `tools/tillr-land`, and `tools/tillr-gate` run `git update-ref refs/tillr/green`, `git push`, and `git worktree` hundreds of times against temporary `git init` repositories. The `git` shim resolves the target repository with `git <global-flags> rev-parse --path-format=absolute --git-common-dir`: if that path does not equal `$TILLR_REPO_COMMON_DIR` (and no local `git push` destination resolves to `$TILLR_REPO_COMMON_DIR`), the shim immediately execs the next `git` on `PATH`. That passes every isolated fixture test while catching a test that omits `git init` and walks up to `/workspace/.git`.
3. **Keeping subagent scratch worktrees and `land`/`obstacle` tools intact.** Inside a `pi` worker, [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts) runs only read-only `git rev-parse`, `git diff`, and `git ls-files` plus writes in `$TILLR_SCRATCH_DIR`, and `pi-subagents` with `worktree: true` creates and removes worktrees under `$TILLR_SCRATCH_DIR/worktrees`. Allowing `git worktree` when the worktree path resolves inside `$TILLR_SCRATCH_DIR` preserves `pi-subagents` isolation while blocking `git worktree remove` or `prune` against `/workspace` and `$TILLR_LANE_ROOT/*`.
4. **Preventing write-redirection and copy overwrites (`D-LS6`).** Guarding only `rm` and `mv` would still let `cp bad.db /workspace/.tillr/state.db` or `truncate -s 0 /workspace/.git/tillr-gate/green.json` clobber shared files; `cp`, `ln`, `install`, and `truncate` check destination operands against the same physical-path resolver (`cd -P` + `pwd -P` on the destination's existing parent directory, matching `yolo`'s `_yg_resolve`).

---

## 4. Where the shims live and how every backend and child process gets them

[`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) installs narrow guards (`installGitGuard` in [`tools/tillr-run/run/git_guard.go`](../../tools/tillr-run/run/git_guard.go) and `installTriageGuard` in [`tools/tillr-run/run/triage_guard.go`](../../tools/tillr-run/run/triage_guard.go)), while [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) and [`tools/tillr-run/backends/claude/run-claude`](../../tools/tillr-run/backends/claude/run-claude) overwrite `BASH_ENV` with [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh) (which sources `$TILLR_SEAT_BASH_ENV` at startup) — leaving `command` workflow nodes and other adapters without a shared lane-shim layer. Centralizing lane-shim setup in `tillr-run/run/exec.go` (`D-LS1`) puts one boundary in front of every backend and child process:

```mermaid
flowchart TD
    Exec["tillr-run exec (exec.go)"] --> Env["Stages read-only <scratch>/shims/bin ahead of git-guard on PATH\nChains TILLR_SEAT_BASH_ENV & BASH_ENV = lane-bash-env.sh -> bash-shim.sh\nWrites 0444 config.env with canonical physical boundary paths"]
    Env --> Pi["pi backend (run-pi)"]
    Env --> Claude["claude -p backend (run-claude)"]
    Env --> Native["native backend (native/bash.go)"]
    Env --> Cmd["command workflow node"]
    Pi --> BashTool["bash -c tool calls\n(sources lane-bash-env.sh + bash-shim.sh)"]
    Claude --> BashTool
    Native --> BashTool
    Cmd --> BashTool
    BashTool --> Just["just recipe (/bin/sh -cu)\ninherits PATH"]
    BashTool --> GoTest["go test / tillr-gate shards\ninherits PATH"]
    BashTool --> Py["python3 / node scripts\ninherits PATH"]
    Just --> Chain["<scratch>/shims/bin/<tool>\nstrips self from PATH -> git-guard -> /home/agent/.yolo/bin/block/<tool> -> /bin/<tool>"]
    GoTest --> Chain
    Py --> Chain
```

How each execution path inside a lane interacts with the two mechanisms (`PATH` + `BASH_ENV` / `TILLR_SEAT_BASH_ENV`):

- **`pi` (`run-pi`), `claude -p` (`run-claude`), `native` ([`tools/tillr-run/native/bash.go`](../../tools/tillr-run/native/bash.go)), and `command` nodes:** Non-interactive `bash -c` reads `BASH_ENV` (`bash-shim.sh` in `run-pi`/`run-claude`, which sources `$TILLR_SEAT_BASH_ENV` at startup, or `lane-bash-env.sh` directly on `command` nodes and `native` calls without `bash-shim.sh`). Guarded by a per-PID sentinel (`__TILLR_LANE_BASH_ENV_PID=$$`), `lane-bash-env.sh` re-prepends `$TILLR_SHIM_BIN` to `PATH` if missing (keeping any read-only `<triage-guard>/bin` ahead of `$TILLR_SHIM_BIN`), defines a `kill()` shell function (forwarding `-l`/`-L` and `%job` specs to `builtin kill` and delegating PID/PGID signals to `$TILLR_SHIM_BIN/kill`), sources any prior `$TILLR_PREV_SEAT_BASH_ENV` hook (`triage-bash-env.sh`), and chains to `bash-shim.sh` when `TILLR_TRACE_DIR` is set so `proc.exec` tracing keeps working unchanged. Per `yolo config-ref`, Claude Code defines shell functions for `grep` and `find` inside its Bash tool, which do not shadow any of the tillr shim names (`pkill`, `killall`, `git`, `rm`, `mv`, `cp`, `ln`, `install`, `truncate`, `sqlite3`, `tillr*`, `just`, `go`).
- **`PATH` ordering with `triage-guard` and `git-guard` (`D-LS1`, `D-LS2`):** `PATH` is ordered `[<triage-guard/bin>:]<shims/bin>:<git-guard>:<caller PATH>`. Keeping `# tillr-git-guard` ([`tools/tillr-run/run/git_guard.go`](../../tools/tillr-run/run/git_guard.go)) immediately behind `<shims/bin>` preserves `protectedCommonDirsFromPath` in [`tools/tillr-drain/internal/boundary/worktree_authority.go`](../../tools/tillr-drain/internal/boundary/worktree_authority.go) and ensures that even a post-denial bypass of `shims/bin/git` never bypasses shared `.git/config` protection or read-only `triage` confinement.
- **`just` recipes:** `just` runs recipe lines under `/bin/sh -cu` by default (`dash` on Debian). `/bin/sh` does not read `BASH_ENV`, so `PATH` is what intercepts `pkill`, `git`, `rm`, `mv`, `go`, `just`, and `sqlite3` inside recipes.
- **`go test`, [`tools/tillr-gate/shards`](../../tools/tillr-gate/shards), `python3`, and Node subprocesses:** Compiled Go tests calling `exec.Command("git", ...)` and scripts calling `subprocess` resolve executables via `PATH`.
- **Where the shim files live on disk (`D-LS1`, `D-LS2`).** The canonical scripts live in versioned source under `tools/tillr-run/shims/` (embedded into `tillr-run`, registered in `SupportFileLogicalPath` / `ComputeSupportRevision` of [`tools/tillr/packmirror/packmirror.go`](../../tools/tillr/packmirror/packmirror.go) so shim edits update `support-revision` and invalidate cached pack binaries, and mirrored by `just pack-sync` into `yolo-packs/tillr/files/local/share/tillr/tillr-run/shims/`). At `tillr-run exec` start, `exec.go` materializes the active shim set into `<run-scratch>/shims/bin` (`0555`) alongside a read-only `config.env` (`0444`) pinning the canonical physical paths (`TILLR_REPO_COMMON_DIR`, `TILLR_REPO_ROOT`, `TILLR_LANE_ROOT`, `TILLR_TARGET_DIR`, `TILLR_SCRATCH_DIR`, `TILLR_OUTPUT_DIR`, `TILLR_TRACE_DIR`, `TILLR_SHIM_LOG`, `TILLR_LANE_BRANCH`, `TILLR_LOOP_STORE`, `TILLR_LANE_EXEC_ID`, `TILLR_RUNNER_LINEAGE`). Reading paths from that per-run `config.env` rather than mutable shell variables means `TILLR_TARGET_DIR=/workspace rm ...` in a worker shell cannot widen its own boundary!

---

## 5. What shims cannot stop, and what backs them up

A shell and `PATH` shim stops accidental commands and teaches the remedy, yet four execution paths bypass user-space shims entirely:

1. **Direct system calls from compiled tests or interpreters:** Go's `os.WriteFile("/workspace/.git/tillr-gate/...")`, `os.RemoveAll`, `syscall.Kill`, Python's `os.kill` / `sqlite3.connect`, or Node's `fs.rmSync`.
2. **Explicit absolute binary paths:** `/bin/pkill`, `/bin/kill`, `/bin/rm`, `/bin/git`.
3. **POSIX `/bin/sh` builtin `kill`:** `/bin/sh -c 'kill -15 <pid>'` uses `dash`'s builtin `kill` (`sh -c 'type kill'` prints `kill is a shell builtin`) without reading `BASH_ENV`.
4. **Deliberate `PATH` replacement:** `env PATH=/usr/bin:/bin pkill ...` or an interactive `bash -ic` subshell whose `/home/agent/.bashrc` overwrites `PATH`.

### Measured kernel namespace support inside the jail

Probing `/proc/self/status` and Linux `unshare(2)` / `mount(2)` through Python `ctypes` inside a `yolo-jail` container (`python3 -c` reading `/proc/self/status` and testing `CLONE_NEWPID | CLONE_NEWNS`) established four facts:

1. **Capabilities are present.** Every jail session runs with `Uid: 0`, `CapEff: 00000000882c35fb` (including `CAP_SYS_ADMIN` and `CAP_KILL`), `NoNewPrivs: 0`, and `Seccomp: 2`, and `unshare(CLONE_NEWPID | CLONE_NEWNS)` succeeds (`rc=0`) with no `yolo-jail` container changes.
2. **Per-run PID namespace + private `/proc` completely isolates signals.** After `unshare(CLONE_NEWPID | CLONE_NEWNS)`, `mount("none", "/", NULL, MS_REC | MS_PRIVATE, NULL)`, fork, and `mount("proc", "/proc", "proc", MS_NOSUID | MS_NODEV | MS_NOEXEC, NULL)` (`rc=0`), `os.listdir("/proc")` sees **only** PIDs inside that child namespace (`['1']`). Inside that namespace, `/bin/pkill`, `/bin/sh -c 'kill -9 -1'`, and Go's `syscall.Kill` cannot see or signal `tillr-drain`, the after-merge proof, `tillr-gate`, or any sibling lane (`ESRCH`). *(Measured pitfall: adding `CLONE_NEWUSER` causes `mount("proc", "/proc", ...)` to fail with `EPERM`; when `euid == 0`, `CLONE_NEWPID | CLONE_NEWNS` must be called without `CLONE_NEWUSER`.)*
3. **Read-only bind-remounts inside `CLONE_NEWNS` block direct file and ref writes with `EROFS`.** Bind-mounting a path onto itself (`MS_BIND | MS_REC`) and remounting read-only while preserving filesystem flags (`MS_BIND | MS_REMOUNT | MS_RDONLY | statvfs.f_flag`) returned `errno=30 (Read-only file system)` on direct Python/Go file opens against protected files while leaving sibling directories writable. Tested on a linked git worktree: mounting `.git/refs/tillr` and `.git/tillr-gate` read-only allowed `git commit` on the worktree branch (`rc=0`) while blocking both `git update-ref refs/tillr/green HEAD` (`rc=128`, `Unable to create '.../green.lock': Read-only file system`) and `git update-ref -d refs/tillr/green` against packed refs (`rc=1`). Mounting `.tillr/state.db` (and `-wal`/`-shm`, or masking `.tillr/` while re-binding `$TILLR_TARGET_DIR`, `$TILLR_SCRATCH_DIR`, and `$TILLR_TRACE_DIR` read-write) likewise blocks direct SQLite opens and sibling-lane `os.RemoveAll` calls at the kernel level.
4. **What a mount guard still leaves to the `git` shim.** Normal `git commit` in a linked worktree needs `.git/objects` and `.git/packed-refs` writable, and loose branches under `.git/refs/heads/` share a parent directory (though `.git/refs/heads/main` and `.git/refs/heads/patch` can be mounted read-only when `TARGET_KIND` is a lane worktree). On macOS or unprivileged Linux hosts without `CAP_SYS_ADMIN`, `unshare` returns `EPERM`. The two layers therefore complement each other: shims give clear remedies everywhere and guard loose refs, `go test`, and `just`, while namespaces stop syscalls and `/bin/*` inside Linux jails. Ship both layers together wherever the kernel permits per-run PID and mount isolation. Elsewhere, keep the shims without requiring namespace support ([OQ-LS3](#OQ-LS3)).

### Authority-side protection for the proof and shared refs (`D-LS8`)

Independently of [OQ-LS3](#OQ-LS3), two small authority-side hardening steps back up the shared state from the loop's side:

- **Pre-create `.git/refs/tillr`, `.git/refs/heads/patch`, and `.git/tillr-gate` at drain startup** so those directories always exist before any worker starts (required if `CLONE_NEWNS` bind-mounts them read-only, and harmless otherwise), and extend the `LoopLock` and `land.lock` precondition checks to every internal helper that updates `refs/tillr/*`.
- **Keep reading an outside signal as no verdict** in the check-result classifier ([`tools/tillr/checkresult/classify.go`](../../tools/tillr/checkresult/classify.go)) so gate and proof runs on non-namespace hosts still recover from an external signal.

---

## 6. Refusal messages that name the next step

For unsharded whole-module `go test`, refuse rather than rewriting the command. Print the exact targeted `-run` and `tillr-gate shards` commands ([OQ-LS2](#OQ-LS2)). Printing the sharded command does not grant permission to run the suite; [the whole-suite grant ruling](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2) still applies.

Modeled on `/home/agent/.yolo/bin/block/rm` and `/home/agent/.yolo/bin/block/grep`, every refusal writes two lines to `stderr` (`D-LS9`): **what was refused (`<tool>/<rule>`) and why**, followed by **`Remedy:` naming the exact command or action to take instead** — with no bypass variable advertised:

```text
tillr-shim (pkill/pattern-kill): refused in lane worker (lane-13, run-item-example-a1-n2): pattern kills hit test shards, sibling lanes, and the trunk proof sharing this container.
  Remedy: capture your child's PID when starting it (pid=$!) and run `kill "$pid"`, or stop a harness task with `background_task` (`action: "stop"`). If waiting on `tillr-gate shards`, wait for the lock slot rather than killing test runners.

tillr-shim (kill/foreign-pid): refused in lane worker (lane-13, run-item-example-a1-n2): PID 41820 belongs to another process tree, not to this run execution.
  Remedy: pass only a PID or `%job` started by this run, or `kill -l` to list signal names.

tillr-shim (git/shared-ref-write): refused in lane worker (lane-13, run-item-example-a1-n2): `git update-ref refs/tillr/green` targets the live repository's shared refs (/workspace/.git).
  Remedy: commit your change on this lane's branch (`git commit`); `tillr-land` and the after-merge proof own `refs/tillr/*` and `main`. In a test, run `git init` in `t.TempDir()` so commands target an isolated fixture repo.

tillr-shim (rm/protected-path): refused in lane worker (lane-13, run-item-example-a1-n2): `/workspace/.tillr/lanes/lane-04/worktree` is outside this run's writable paths.
  Remedy: modify or remove files only inside your target (`/workspace/.tillr/lanes/lane-13/worktree`), your run scratch directory, or `$TMPDIR`.

tillr-shim (just/root-recipe): refused in lane worker (lane-13, run-item-example-a1-n2): `just tillr-build` checks out `refs/tillr/green` (ignoring lane edits) and rebuilds all eight Go binaries.
  Remedy: compile or test only the module you changed (`cd tools/<module> && go build ./...` or `go test ./<pkg> -run '^TestName$'`).

tillr-shim (go/whole-suite): refused in lane worker (lane-13, run-item-example-a1-n2): unsharded `go test ./...` in `tools/tillr-drain` bypasses the machine-wide test slot pool.
  Remedy: run `cd tools/tillr-drain && go test -exec true ./...` to compile-check the module and `cd tools/tillr-drain && go test ./drain -run '^TestName$'` for edited tests. For an explicitly granted whole-suite run, use `go run -C tools/tillr-gate . shards tools/tillr-drain -k 6` from the worktree root.
```

---

## 7. Recording refusals and bypasses without touching the live store

Under the owner's ruling in [`docs/design/session-recording.md`](./session-recording.md) (no derived SQLite index and no extra lock contention on `.tillr/state.db`), every refusal and every post-denial bypass ([OQ-LS1](#OQ-LS1), `D-LS10`, `D-LS12`) appends one newline-terminated JSON record (`O_WRONLY | O_CREAT | O_APPEND`) to `$TILLR_SHIM_LOG` (`$TILLR_TRACE_DIR/shim-refusals.jsonl` beside `proc-exec.jsonl` in `.tillr/loop/<run-id>/`, falling back to `<run-scratch>/shim-refusals.jsonl` when `TILLR_TRACE_DIR` is unset):

```json
{"v":1,"kind":"shim.refusal","ts":1795184210.412,"run_id":"run-item-example-a1-n2","lane_id":"lane-13","item_id":"item-example","tool":"git","rule":"shared-ref-write","cwd":"/workspace/.tillr/lanes/lane-13/worktree","argv":["git","update-ref","refs/tillr/green","HEAD"],"target":"/workspace/.git"}
{"v":1,"kind":"shim.bypass","ts":1795184225.108,"run_id":"run-item-example-a1-n2","lane_id":"lane-13","item_id":"item-example","tool":"git","rule":"shared-ref-write","reason":"reproducing packed-refs lock diagnostic on scratch ref","cwd":"/workspace/.tillr/lanes/lane-13/worktree","argv":["git","pack-refs","--all"],"target":"/workspace/.git"}
```

- **Fail-closed on the guard, fail-open on the refusal log write.** Unlike [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh) (which lets the traced command run if trace writing fails), a shim refusal **always exits `1`** even if `$TILLR_TRACE_DIR` is missing or unwritable; conversely, a `shim.bypass` must successfully append its `kind: "shim.bypass"` record to `$TILLR_SHIM_LOG` before forwarding, refusing (`exit 1`) if the bypass audit record cannot be written (`D-LS12`).
- **How the operator reads it.** [`tools/tillr-trace`](../../tools/tillr-trace/) gains a `refusals` subcommand (`tillr-trace refusals [--runs 100] [--json]`) that scans `.tillr/loop/run-*/shim-refusals.jsonl` on demand — matching `audit` and `cost`, which scan runs in milliseconds — and prints which lanes and items hit which `(tool, rule)` and how many times alongside every `shim.bypass` and its `reason`, plus `shim_refusals` and `shim_bypasses` fields in `tillr-trace run <run-id>` rendered on that run's Observatory detail page via [`tools/tillr-view`](../../tools/tillr-view/). Keep refusals and bypasses on these trace and per-run surfaces; do not add a counter to `tillr view status` or Observatory Home ([OQ-LS4](#OQ-LS4)).

---

## 8. Testing the shims and granting legitimate needs

### Automated test suite (`D-LS11`)

A dedicated Go + shell test suite in `tools/tillr-run` tests the real staged shim directory and `lane-bash-env.sh` across every invocation path:

1. **Per-shim allow/refuse table:** Executes each shim via `bash -c`, `/bin/sh -c`, `just`, `go test`, and `python3` against a temp layout mirroring `/workspace`, `.git`, `.tillr/state.db`, two lanes (`lane-01`, `lane-02`), and a fixture `git init` repo in `$TMPDIR`. Asserts exit `0` on allowed calls and exit `1` + `Remedy:` on `stderr` + untouched target state + one `shim.refusal` JSONL line on refused calls.
2. **Process-tree signal test:** Spawns one child bearing the run's `TILLR_RUN_EXEC_ID` and one sibling process outside the run; verifies `kill <child>` succeeds (`0`), while `kill <outsider>`, `kill -1`, `bash -c 'kill <outsider>'` (testing the `bash` builtin hook!), `pkill`, and `killall` all exit `1` and leave the outsider alive.
3. **`yolo-jail` chaining test:** Places `<run-shims>/bin` ahead of a mock `/home/agent/.yolo/bin/block` on `PATH` and verifies that `rm /workspace/.yolo/state` passes the lane shim (if staged on `main checkout`) and is **still refused** by the chained `yolo` `rm` shim, proving lane shims never short-circuit `yolo`'s own guards.
4. **Immutable `config.env` test:** Verifies `TILLR_TARGET_DIR=/workspace TILLR_RUN_EXEC_ID=other rm /workspace/.tillr/state.db` in the worker shell still reads the runner-written read-only `config.env` and refuses.
5. **`pack-sync` parity:** [`tools/tillr/cmd/pack-sync-check`](../../tools/tillr/cmd/pack-sync-check) (`tools/tillr/packsync`) verifies that every committable file under `tools/tillr-run` and `tools/tillr-trace` is byte-identical in `yolo-packs/tillr/`.

### Granting a legitimate need rather than working around it

Most legitimate needs require **no special override** because `tillr-run exec` derives the run's scope from the staged run request into the read-only `config.env`:

- **Main-checkout runs (`TARGET_KIND = main checkout`):** `TILLR_TARGET_DIR` is `/workspace`, so edits and `rm`/`mv` on ordinary repo files in `/workspace` pass while `.tillr/`, `.git/tillr-gate/`, `refs/tillr/*`, and cross-run kills remain blocked.
- **Fork checkout runs:** `TILLR_TARGET_DIR` includes the lane's fork checkout while `$TILLR_REPO_COMMON_DIR` still protects `/workspace/.git` (the fork's delivery branch in `/workspace/.git` is moved by `tillr-land` after the fork's gate, never by the worker).
- **Non-`git-landing` charters:** When `tillr-run` executes a workflow for an external charter that sets no `git-landing` repository boundary ([`tillr-separable-parts.md`](./tillr-separable-parts.md)), repo-specific `git`/`just`/`go` rules stay off while `pkill`/`killall`/`kill` process-tree scoping remains active.

After seeing a denial, the worker may use one setting to bypass one named shim for the issue it encountered. There is no setting to disable all lane shims. Log every use with its reason. At landing the judge reads which bypasses the worker used and why ([OQ-LS1](#OQ-LS1)); how that evidence affects the judgment is [OQ-LS5](#OQ-LS5).

**Mechanism (`D-LS12`, designer's decision — the owner may overturn this):**

1. **One setting per `(tool, rule)`, carrying a non-empty reason.** A bypass is passed as `TILLR_SHIM_BYPASS_<TOOL>_<RULE>="<reason>"`, with `<TOOL>` and `<RULE>` uppercased and `-` mapped to `_` (for example, `TILLR_SHIM_BYPASS_JUST_ROOT_RECIPE="testing pack-docs output in disposable worktree"`). Neither `TILLR_BYPASS_SHIMS` nor a whole-tool `TILLR_SHIM_BYPASS_<TOOL>` variable exists, and a blank, whitespace-only, or boolean-literal value (`1`, `true`, `yes`) is rejected (`exit 1`) so every bypass states why in prose.
2. **Honored only after a recorded denial in the same run.** Before honoring `TILLR_SHIM_BYPASS_<TOOL>_<RULE>`, the shim checks `$TILLR_SHIM_LOG` for an existing `kind: "shim.refusal"` line matching both `"tool":"<tool>"` and `"rule":"<rule>"` in this run. Pre-exporting a bypass variable before hitting the denial still triggers the `exit 1` refusal first.
3. **Boundaries that stay non-self-bypassable.** Under [`OQ-ER2`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2), whole-suite Go test runs (`go/whole-suite` and `tillr-gate shards`) honor only loop-written suite grant files, never a worker environment variable; `# tillr-git-guard` (shared trunk `.git/config`), `triage-guard` (read-only `triage` seat), and kernel `CLONE_NEWPID | CLONE_NEWNS` mounts ([OQ-LS3](#OQ-LS3)) remain non-bypassable.
4. **Judge brief delivery.** When staging a candidate's judge or workflow evaluator brief (`stageJudge` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) and `evaluatorCandidate` in [`tools/tillr-drain/drain/workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go)), the drain collects every `kind: "shim.bypass"` record across the candidate attempt's runs and renders a `## Recorded shim bypasses` section listing `(run_id, tool, rule, argv, target, reason)` (or `(none)` when empty). How the judge weighs those entries is [OQ-LS5](#OQ-LS5).

---

## 9. Scope and risks

- **In scope:** Worker executions started through [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go) (`pi`, `claude`, future agent adapters, and `command` workflow nodes) and trace reporting in [`tools/tillr-trace`](../../tools/tillr-trace/) / [`tools/tillr-view`](../../tools/tillr-view/).
- **Out of scope:** Changing `yolo-jail`'s own `/home/agent/.yolo/bin/block/` container shims for interactive human sessions; replacing `boundary.go` (which remains in `tillr-drain` as a post-run assertion that catches anything both layers missed).

| Risk | Mitigation |
| :--- | :--- |
| A lane shim calls `/bin/rm` or `/bin/git` directly and bypasses `yolo-jail`'s `/workspace/.yolo` protection | `D-LS2` strips only `$TILLR_SHIM_BIN` from `PATH` and resolves the next executable down `PATH`, pinned by a dedicated chaining test (`D-LS11`) |
| `git` or `sqlite3` shims break unit tests that run `git update-ref refs/tillr/green` or open SQLite stores in `t.TempDir()` | `D-LS5` and `D-LS7` compare resolved physical paths against `$TILLR_REPO_COMMON_DIR` and `$TILLR_LOOP_STORE`; isolated temp repos and temp DBs pass straight through |
| A worker mutates `TILLR_TARGET_DIR` or `TILLR_RUN_EXEC_ID` in its shell to widen shim permissions | `D-LS1` writes boundary paths and `EXEC_ID` into a read-only `config.env` (`0444`, owned by the runner outside writable mount targets under [OQ-LS3](#OQ-LS3)) beside the shim scripts |
| In `CLONE_NEWNS` ([OQ-LS3](#OQ-LS3)), `.git/refs/tillr` does not exist yet on a fresh clone so `mount(MS_BIND)` fails | `D-LS8` pre-creates `.git/refs/tillr`, `.git/refs/heads/patch`, and `.git/tillr-gate` when `tillr-drain` starts, and degrades cleanly with a logged warning when namespaces are unsupported |

---

## Decision Ledger

This design inherits the owner's settled rulings in [the decision provenance review](../tillr/decision-provenance-review.md) ([OQ-PR21](../tillr/decision-provenance-review.md#OQ-PR21) and [OQ-PR22](../tillr/decision-provenance-review.md#OQ-PR22)), [the vocabulary](./tillr-vocabulary.md) ([OQ-VO5](./tillr-vocabulary.md#OQ-VO5) and [OQ-VO6](./tillr-vocabulary.md#OQ-VO6)), and [session recording](./session-recording.md) (the ruling against persistent derived SQLite trace indexes). Rows `D-LS1` through `D-LS12` below are a designer's engineering decisions; none is the owner's ruling, and the owner may overturn any of them. None is built.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-LS1"></a>[`OQ-LS1`](#OQ-LS1) | After denial the worker may bypass one named shim per setting, never all shims. Log every use and reason for the landing judge to read. | 2026-11-20 | Owner ruling; [Section 8](#granting-a-legitimate-need-rather-than-working-around-it) | — |
| <a id="OQ-LS2"></a>[`OQ-LS2`](#OQ-LS2) | Refuse unsharded whole-module `go test` and print the exact `-run` and `go-test-shards.py` (now `tillr-gate shards`) remedies. | 2026-11-20 | Owner ruling; [Section 6](#6-refusal-messages-that-name-the-next-step) | — |
| <a id="OQ-LS3"></a>[`OQ-LS3`](#OQ-LS3) | Ship shims with per-run PID and mount isolation where supported; fall back to shims elsewhere. | 2026-11-20 | Owner ruling; [Section 5](#5-what-shims-cannot-stop-and-what-backs-them-up) | — |
| <a id="OQ-LS4"></a>[`OQ-LS4`](#OQ-LS4) | Report refusals through `tillr-trace refusals` and each run’s Observatory detail page, not status or Home counters. | 2026-11-20 | Owner ruling; [Section 7](#7-recording-refusals-and-bypasses-without-touching-the-live-store) | — |
| `D-LS1` | **Designer's decision; the owner may overturn this.** Inject both `<run-scratch>/shims/bin` (ahead of `git-guard` on `PATH`, mode `0555`, reading a runner-written read-only `config.env`) and `lane-bash-env.sh` (`TILLR_SEAT_BASH_ENV` and `BASH_ENV` chaining to `tools/tillr-trace/bash-shim.sh`) centrally in `tools/tillr-run/run/exec.go`, registered in `packmirror` `SupportRevision`. **Evidence:** `kill` is a builtin in `bash` (`type -a kill`), `.bashrc` resets `PATH` on interactive subshells, `run-pi`/`run-claude` overwrite `BASH_ENV` with `bash-shim.sh` (which sources `$TILLR_SEAT_BASH_ENV`), `just`/`go test`/`python3` read `PATH` without `BASH_ENV`, and per-backend setup misses `command` nodes and `native` calls. **Rejected:** `PATH`-only shims (miss `bash` builtin `kill`); `BASH_ENV`-only functions (miss `just`, `go test`, and `python3`); duplicating setup per backend script; reading boundary paths from worker-mutable env vars. | 2026-11-20, designer; amended 2026-11-28 | [Section 4](#4-where-the-shims-live-and-how-every-backend-and-child-process-gets-them) | — |
| `D-LS2` | **Designer's decision; the owner may overturn this.** Every lane shim forwards allowed calls by stripping only `$TILLR_SHIM_BIN` from `PATH` and resolving the next executable, never hardcoding `/bin/<tool>`. **Evidence:** `# tillr-git-guard` and `/home/agent/.yolo/bin/block/{rm,mv,git}` sit on `PATH` ahead of `/bin` and protect trunk `.git/config` and `/workspace/.yolo`; `exec /bin/rm` would bypass downstream guards. **Rejected:** hardcoding `/bin/<tool>`. | 2026-11-20, designer | [Section 2](#2-how-yolo-jail-shims-work-and-where-a-lane-differs) | — |
| `D-LS3` | **Designer's decision; the owner may overturn this.** Return exit code `1` (not `127`) on every lane shim refusal. **Evidence:** POSIX shells and the check-result classifier (`tools/tillr/checkresult/classify.go`) treat `127` as "command not installed," nudging agents toward alternative binaries; `yolo`'s `rm`/`mv`/`git` guards use `1`. **Rejected:** exit `127` or `126`. | 2026-11-20, designer | [Section 3](#3-which-commands-get-a-shim-and-what-each-refuses) | — |
| `D-LS4` | **Designer's decision; the owner may overturn this.** Refuse `pkill` and `killall` unconditionally, and allow `kill` (both `PATH` binary and `BASH_ENV` `kill` function) only for `-l`/`-L`, `%job` specs, and PIDs/PGIDs whose live `/proc/<pid>/environ` carries this execution's `TILLR_LANE_EXEC_ID` / `TILLR_RUN_EXEC_ID` outside `TILLR_RUNNER_LINEAGE` (refusing `0` and `-1`). **Evidence:** `exec.go` mints a unique 128-bit execution ID per `Exec` call (`TILLR_LANE_EXEC_ID` stays constant across `native/bash.go` tool calls while `TILLR_RUN_EXEC_ID` rotates per `native` call) that no other lane, gate, or proof process carries. **Rejected:** matching by UID (all processes in-jail are `uid=0`); matching only process group `pgid` (`tillr-gate shards` and `pi` subagents call `setsid`/`Setpgid`, creating new child PGIDs that still inherit `TILLR_LANE_EXEC_ID`). | 2026-11-20, designer; amended 2026-11-28 | [Section 3](#3-which-commands-get-a-shim-and-what-each-refuses) | — |
| `D-LS5` | **Designer's decision; the owner may overturn this.** Scope `git` ref, push, branch, worktree, and maintenance refusals to invocations whose resolved `--git-common-dir` (or local `push` destination) equals `$TILLR_REPO_COMMON_DIR`, while allowing commits on `$TILLR_LANE_BRANCH` and worktrees under `$TILLR_SCRATCH_DIR`. **Evidence:** `tillr-*` unit suites run `git update-ref refs/tillr/green` and `git push` against temp `git init` repos, and `pi-subagents` creates worktrees under scratch. **Rejected:** blocking `refs/tillr/*` regardless of repository (breaks `tillr-drain` and `tillr-land` tests); blocking all `git worktree` calls (breaks `pi-subagents` `worktree: true`). | 2026-11-20, designer | [Section 3](#3-which-commands-get-a-shim-and-what-each-refuses) | — |
| `D-LS6` | **Designer's decision; the owner may overturn this.** Guard `rm`, `mv`, and destination operands of `cp`, `ln`, `install`, and `truncate` using physical parent-directory resolution (`cd -P` + `pwd -P`) and ancestor-containment checks against `/workspace/.git/tillr-gate`, `/workspace/.git/refs/tillr`, repo lock files, `/workspace/.tillr/` (outside `$TILLR_SCRATCH_DIR` and `$TILLR_OUTPUT_DIR`), sibling lanes, and `/workspace` outside `$TILLR_TARGET_DIR`. **Evidence:** matches `yolo`'s `_yg_resolve` + `_yg_hit` so symlinks, relative `..`, and `rm -rf /workspace/.tillr` ancestor deletes are all caught. **Rejected:** lexical prefix matching; guarding `rm`/`mv` without destination checks on `cp`/`ln`/`truncate`. | 2026-11-20, designer | [Section 3](#3-which-commands-get-a-shim-and-what-each-refuses) | — |
| `D-LS7` | **Designer's decision; the owner may overturn this.** Shim `sqlite3`, `tillr`, and `tillr-*` to refuse opening or targeting `$TILLR_LOOP_STORE` or `--root /workspace` while passing temp-path invocations through. **Evidence:** `TILLR_LOOP_STORE` must stay in the worker environment for the drain's presence scan (`tools/tillr-drain/presence/presence.go`) and `children.go`, and worker CLI calls without `--store` default to `<root>/.tillr/state.db`. **Rejected:** unsetting `TILLR_LOOP_STORE` (breaks those `/proc` scans); blocking `sqlite3` and `tillr*` unconditionally (breaks CLI integration tests). | 2026-11-20, designer | [Section 3](#3-which-commands-get-a-shim-and-what-each-refuses) | — |
| `D-LS8` | **Designer's decision; the owner may overturn this.** Pre-create `.git/refs/tillr`, `.git/refs/heads/patch`, and `.git/tillr-gate` at drain startup, require `LoopLock` or `land.lock` on internal `refs/tillr/*` writers, and keep reading an outside signal as no verdict in `tools/tillr/checkresult/classify.go`. **Evidence:** mount guards need concrete target directories before bind-mounting, and non-namespace hosts still benefit from authority checks and signal retry. **Rejected:** relying on worker shims alone with no authority-side invariant. | 2026-11-20, designer | [Section 5](#5-what-shims-cannot-stop-and-what-backs-them-up) | — |
| `D-LS9` | **Designer's decision; the owner may overturn this.** Standardize refusal `stderr` to two parts — `tillr-shim (<tool>/<rule>): refused in lane worker (<lane>, <run>): <why>` plus `Remedy: <exact next step>` — with no bypass env var printed. **Evidence:** matches `yolo`'s actionable `Suggestion:` pattern while avoiding advertising a workaround to an unattended model. **Rejected:** bare "permission denied" errors; printing a bypass variable in `stderr`. | 2026-11-20, designer; amended 2026-11-28 | [Section 6](#6-refusal-messages-that-name-the-next-step) | — |
| `D-LS10` | **Designer's decision; the owner may overturn this.** Append one JSONL record (`kind: "shim.refusal"` or `kind: "shim.bypass"`) to `$TILLR_TRACE_DIR/shim-refusals.jsonl` (fail-open on refusal log I/O, fail-closed on bypass audit I/O and on the exit `1` refusal) and read on demand via `tillr-trace refusals` and `tillr-trace run <id>`. **Evidence:** honors the [`session-recording.md`](./session-recording.md) ruling (zero `.tillr/state.db` writes or derived cache) and works from POSIX `sh` without SQLite locking. **Rejected:** writing refusals into `.tillr/state.db` during worker shell execution; letting a trace-write error allow the blocked command. | 2026-11-20, designer; amended 2026-11-28 | [Section 7](#7-recording-refusals-and-bypasses-without-touching-the-live-store) | — |
| `D-LS11` | **Designer's decision; the owner may overturn this.** Verify every shim, `BASH_ENV` `kill` hook, `yolo` `PATH` chaining, and `config.env` immutability in `tools/tillr-run` automated tests, mirrored by `just pack-sync`. **Evidence:** catches regressions in shell quoting, `dash` vs `bash` builtins, and `yolo` guard composition before roll. **Rejected:** testing only mock scripts in isolation without `bash`, `/bin/sh`, and chained `block/` stubs. | 2026-11-20, designer | [Section 8](#8-testing-the-shims-and-granting-legitimate-needs) | — |
| `D-LS12` | **Designer's decision; the owner may overturn this.** Implement [`OQ-LS1`](#OQ-LS1) via per-(tool, rule) `TILLR_SHIM_BYPASS_<TOOL>_<RULE>="<non-empty reason>"`, honored only when `$TILLR_SHIM_LOG` already records a prior `shim.refusal` for that `(tool, rule)` in the same run (excluding `go/whole-suite` per [`OQ-ER2`](./tillr-evidence-registry-and-suite-guardrail.md#OQ-ER2), `# tillr-git-guard`, `triage-guard`, and kernel mounts), logging `kind: "shim.bypass"` with `reason` and rendering `## Recorded shim bypasses` into `stageJudge` and workflow evaluator briefs. **Evidence:** prevents pre-emptive or whole-shim bypasses, requires prose justification on every use, and delivers every bypass and reason to the landing judge without touching `.tillr/state.db`. **Rejected:** a global `TILLR_BYPASS_SHIMS=1` or whole-tool `TILLR_SHIM_BYPASS_<TOOL>=1` toggle; honoring a bypass before a refusal occurred in the run; allowing bare `1`/`true` without a reason. | 2026-11-28, designer | [Section 7](#7-recording-refusals-and-bypasses-without-touching-the-live-store), [Section 8](#granting-a-legitimate-need-rather-than-working-around-it) | — |

---

## Open Questions

1. 💬 **OQ-LS5: How should the landing judge weigh a recorded shim bypass?**

   When a lane worker hits a command guard and uses a one-off override (a shim bypass) with a written reason, the runner logs that override and passes it to the landing judge. An earlier ruling settled that the judge reads every override and its reason, rather than banning overrides outright. Now we need to decide what rule governs the judge's verdict and landing approval when a candidate's run includes an override.

   - **A — Case-by-case review with required acknowledgment.** The landing judge evaluates each override and its written reason alongside the code changes, rejects the candidate if the override was unnecessary, unsafe, or hid a bug, and records an explicit review note confirming it checked the overrides. This lets justified overrides land unattended while preventing the judge from overlooking them.
   - **B — Case-by-case review with no required acknowledgment.** The landing judge reads the list of overrides and weighs them inside its normal pass-or-fail checks, with no extra confirmation step. This keeps the judge's output simpler, though an override could be missed without an explicit check.
   - **C — Hold for human or coordinator approval.** Even if the landing judge passes the candidate, any run that used an override pauses before landing until the operator or coordinating session reviews the reason and clears it. This gives strict oversight on every override, at the cost of blocking unattended landing whenever one is used.

   <!-- vantage: question id=OQ-LS5 leaning="A (Case-by-case review with required acknowledgment) — lets justified overrides land unattended while ensuring the judge explicitly reviews every override and sends unjustified ones back to the worker." -->

   _Leaning:_ A (Case-by-case review with required acknowledgment) — lets justified overrides land unattended while ensuring the judge explicitly reviews every override and sends unjustified ones back to the worker.

   **Answer:**

   > _(empty — fill in when decided)_
