# {{ITEM_ID}} - {{TITLE}}

You are running unattended: nobody reads or answers your messages while you work. Ending
your turn with no running background tasks ends the run, so keep working with tools until
the goal in **Report shape** is met or one of the obstacles it names holds. (On Antigravity
`agy`, if a background command or subagent is running, ending your turn sleeps until it
finishes and wakes you automatically.)

<!--
Template for worker briefs (ref: docs/reference/tillr-muse-backend.md).
Driver copies to <lane-dir>/brief.md and fills all {{PLACEHOLDERS}}.
Adapters refuse unfilled placeholders, empty briefs, or missing ## sections.
-->

## Header

- **Item:** {{ITEM_ID}}
- **Run:** {{RUN_ID}}
- **Backend:** {{BACKEND}}
- **Base sha:** {{BASE_SHA}}
- **Target:** {{TARGET}} ({{TARGET_KIND}})
- **Date:** {{DATE}}
- **Timeout:** {{TIMEOUT_SECONDS}}

## Task

{{TASK}}

The item's criteria, quoted verbatim. Every criterion maps to a verification line in
**Verification commands** below, or is marked here as not command-verifiable.

1. {{CRITERION_1}}

## Scope and boundaries

Change only what the work needs; never edit outside the target worktree or touch denied paths:

{{OUT_OF_FENCE_PATHS}}

Commands (tests, builds, formatters, linters) run freely inside the target; only the resulting *change* paths are judged. Never touch the store, git refs, other lanes, or the main checkout (unless named as target). Never grep, search, or read `.tillr/` (such as `.tillr/state.db`, `.tillr/items/`, `.tillr/loop/`, or `.tillr/lanes/`): all needed item context is already in this brief; inspect only repository source files (or use the `tillr` CLI only when explicitly instructed).

When done, make **one commit in the target worktree** (conventional message, no attribution trailers, no item id or `Tillr-Item:` trailer). The loop checks HEAD; uncommitted work records `candidate-no-op`, and a second commit is not accepted. In the main-checkout form, commit nothing.

**Pack mirror:** When touching `tools/tillr*`, run `just pack-sync` in the target and commit the mirror in the same commit (never hand-edit it).

**Format and taskfile:** The root taskfile is `.justfile` (there is no `justfile` or `Justfile` - call `just` recipes directly without probing for a justfile). Stage new files (`git add`) first, then run `just format` before `git commit` (then `just pack-sync` if `tools/tillr*` changed).

**The drain has an architecture test.** A change under `tools/tillr-drain` must pass
`TestArchitecture`: no new domain `.go`
file in `drain/` (use `internal/<pkg>`), `*_bridge.go` and `*_aliases.go` hold only type
aliases, re-exports, and forwarding wrappers of at most 10
lines, and `struct Loop` stays under its field and mutex ceilings.

- **plan:** a piece that writes under `tools/tillr-drain` names these rules in its prompt.
- **verify:** run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` as one of your own checks.

Never raise or weaken a ceiling or rule in that test to make a change fit.

**Fast checks and guard tests:** After committing, run `just fast-checks`. If Go code changed, also run: `go -C tools/tillr-drain test . -run '^TestArchitecture$'` (when `tools/tillr-drain` changed), `go -C tools/tillr-gate test . -run '^TestClassificationScanGoSites$'`, `go -C tools/tillr-gate test ./goaffected -run '^TestEdgesFileHonestAndEnvRead$'`, `go -C tools/tillr test ./definition -run '^TestNameOnlyInOneConstantAndOnlyLifecycleConsumers$'`, and `go -C tools/tillr test ./store -run '^TestEveryStoreProgramFlushesTheSQLiteTraceOnExit$'`.

## Seats

These are seats tillr runs as nodes; a worker cannot start one.

{{SEAT_LINES}}

Delegate mechanical searching, editing, and checking to sub-agents when offered.

## Settled decisions - do not redesign

{{SETTLED}}

If this brief is wrong about the tree, name the `definition` obstacle with evidence; do not invent a mechanism.

## Facts carried

{{FACTS}}

## Method

{{METHOD}}

When a criterion is met, append its ID (e.g. `c1`) to `$TILLR_PROGRESS_FILE` (`printf '%s\n' c1 >> "$TILLR_PROGRESS_FILE"`); do not overwrite earlier lines.

Do not run `go test ./...` or `just done` in a lane; leave
the whole suite to the gate. Use the narrowest test selection with `-timeout` (e.g., `cd tools/tillr-drain && go test -timeout 60s ./drain -run '^TestName$'`), or `go run -C tools/tillr-gate . shards <module> -k 6` if broad. When a failure is handed to you, run only that named test. Set `TMPDIR` to this run's scratch.

Never end processes by name or pattern: no `pkill`, no `killall`, no `kill` fed from `pgrep`. End only a process you started, by PID.

If a command may outlive the foreground limit (120s default on Claude Code `Bash`, 600s default on Pi `bash`, 10s on `agy` `run_command`), pass `timeout` on Claude Code/Pi (`Bash` in ms up to `600000`; `bash` in seconds) or `WaitMsBeforeAsync: 10000` + `NotificationTimeoutSeconds` on `agy`. If moved to background, wait reactively: use `Read` on Claude Code, `background_task` (`action: "start"`, `completionPolicy: "wake"`, `logs`) on Pi, or end your turn on `agy` to wake on completion - never poll with `sleep`/`until` loops or `manage_task(status)` loops, and never call `Monitor` without loading its schema via `ToolSearch` first.

## Verification commands

Run each of these. Never run `just done` in a lane.

{{VERIFICATION}}

Use a targeted `-run` for changed Go behavior (in `tools/tillr-drain`, drop `-count=1` for the working loop since tests declare sibling sources).

## Report shape

The goal of this run is one commit in the target meeting the criteria above (in the main-checkout form, leave the finished change uncommitted). Do not end your turn until committed and verified; do not write a summary or test inventory.

The only other ending is an **obstacle**:

| `OBSTACLE:` | When | Required lines | Next |
|---|---|---|---|
| `definition` | Item words contradict the tree | `CRITERIA:`, `EVIDENCE:`, optional `DECISIONS:` | Design amends item |
| `trunk` | A named inherited base failure actually blocks this item | `CHECKS:` exact trunk proof check IDs (from **Facts carried**) or exact reproducing commands (change-scoped gate checks cannot be waited on as trunk checks); `BASE:` | Waits on trunk repair |
| `tooling` | Defective tool or harness | `COMMAND:`, `EVIDENCE:`, `PATHS:` | Tool defect filed |
| `seat` | Task exceeds model capability after attempt | `TRIED:`, `MISSING:` | Routes to design |
| `owner` | Owner-only decision | `QUESTION:` | Design answers or asks owner |
| `access` | Missing external credential/setting | `MISSING:`, `EVIDENCE:` | Held for owner |

Merge conflicts, failing tests, slow suites, and unfinished work are not obstacles, and are work to continue. Never run `git checkout -- .`, `git restore .`, `git reset --hard`, or `git clean` before raising an obstacle or parking: leave passing edits in the working tree (or committed on the lane branch).

{{LEFT_UNDONE_RULE}}

For broken work outside this item, never touch `.tillr/` or `tillr item`; use:
- **`surface-and-continue`**: call `surface_work` with `mode: "continue"` (`title`, `words`, optional `cause_key`, `paths`, `criteria`, `seat`), or pass `outside_work` on `land`/`no_change` / `OUTSIDE-WORK:` JSON before `RESULT: done`.
- **`surface-and-block-self`**: call `surface_work` with `mode: "block"` (optional `block_reason`), or emit `SURFACE-BLOCK:` JSON before `RESULT: blocked`.

Never attach `outside_work` to `obstacle` or `OBSTACLE:`.

For reusable build/env recipes avoiding `OBSTACLE: tooling`, optionally record up to 3 `working_methods` entries (`{method_key, summary, commands, paths?, symptom?, recipe, retire_when}`) on `land`/`no_change` or `WORKING-METHODS:` JSON before `RESULT: done` (no item/run IDs or scratch paths).

Your final message on success ends with one concise `VERIFIED: <the verification you ran and its result>` line, then `RESULT: done`. The `VERIFIED:` line is optional; a report without it is not refused. For an obstacle, give `OBSTACLE:` and its required lines, then `RESULT: blocked` on the last line with nothing after.

## Stop conditions

There is no stop other than the commit and the obstacles in **Report shape**:
- unexpected dirty file / status move: `tooling`;
- missing symbol / wrong brief about tree: `definition`;
- out-of-scope verification failure: continue if unrelated work can proceed; use `trunk` only for a named inherited failure that blocks this item, or `tooling` for a blocking tool defect;
- missing external credential or setting: `access`.
