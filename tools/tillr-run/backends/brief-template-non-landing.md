# {{ITEM_ID}} — {{TITLE}}

You are running unattended: nobody reads or answers your messages while you work. Your
first message without a tool call ends the run, so keep working with tools until the goal
in **Report shape** is met or one of the obstacles it names holds.

<!--
The brief a lane receives for a definition that completes without landing (for example,
via a completion hook in a plain directory). Instances are UNTRACKED: plain-directory
staging renders this file into the lane directory as `brief.md` and fills every
double-brace placeholder. This template carries all ten `##` sections required by
`backends/preflight.sh` so built-in adapters such as `run-pi` accept it without
requiring each non-landing store to author its own template.
-->

## Header

- **Item:** {{ITEM_ID}}
- **Run:** {{RUN_ID}}
- **Backend:** {{BACKEND}}
- **Target:** {{TARGET}} ({{TARGET_KIND}})
- **Date:** {{DATE}}
- **Timeout:** {{TIMEOUT_SECONDS}}

## Task

{{TASK}}

The item's criteria, quoted verbatim. Every criterion maps to a verification line in
**Verification commands** below, or is marked here as not command-verifiable.

{{CRITERION_1}}

## Scope and boundaries

This store completes items without landing on a Git branch. Work inside the target
directory named in the header (`{{TARGET}}`), your run's scratch directory
(`{{DURABLE_DIR}}`), and your run's output directory (`$TILLR_OUTPUT_DIR` /
`$TILLR_OUTPUTS_DIR`, when set for declared stage outputs). You may also read any
declared upstream stage input artifact paths named in this brief. Do not create Git
commits or modify the store, other lanes, or paths outside those directories. Never grep, search, or read `.tillr/`: it holds the store and other lanes. Never
grep, search, or read other paths under `.tillr/` (such as `.tillr/state.db`,
`.tillr/items/`, or `.tillr/lanes/`): all needed item context is already in this brief;
inspect only files in the target directory, declared stage inputs, and your scratch/output
directories (or use the `tillr` CLI only when explicitly instructed).

Running commands is permitted inside the target directory as needed to complete the task
and verify the result.

## Seats

These are seats tillr runs as nodes; a worker cannot start one.

{{SEAT_LINES}}

Give mechanical searching, editing and checking to the cheaper sub-agents your own harness offers.
Your harness's configuration chooses those sub-agents' models; tillr's policy does not.

## Settled decisions - do not redesign

{{SETTLED}}

If this brief is wrong about the workspace or inputs, name the `definition` obstacle with
the evidence; do not invent a mechanism.

## Facts carried

{{FACTS}}

## Method

{{METHOD}}

When you believe a criterion is met, append one line naming its criterion ID
(for example, `c1`) to the progress file named by `TILLR_PROGRESS_FILE` in this
run's scratch directory. Append; do not replace earlier lines. This is a worker
claim, not a verdict: the runner records every line as a `run.progress` event while you
work.

```bash
printf '%s\n' c1 >> "$TILLR_PROGRESS_FILE"
```

Never end processes by name or pattern: no `pkill`, no `killall`, no `kill` fed from
`pgrep`. End only a process you started, by the process ID you recorded when you started it.

## Verification commands

Run each of these.

{{VERIFICATION}}

## Report shape

The goal of this run is to finish the work in the target directory so the store's
completion rule can judge it, without making a Git commit. Do not end your turn until
that work and its verification have run.

The only other ending is an **obstacle**: a fact this run cannot change, of one of the
kinds below, together with what it needs. Each kind leads to a different action, so name
the one that holds:

| `OBSTACLE:` | When | Required lines | What happens next |
|---|---|---|---|
| `definition` | The item's own words are wrong or contradict the inputs | `CRITERIA:` the criteria affected; `EVIDENCE:` the contradiction, quoted | The design seat amends the item |
| `trunk` | A shared upstream dependency is broken, and this run did not cause it | `CHECKS:` exact trunk proof check IDs (from **Facts carried**) or exact reproducing commands (change-scoped gate checks cannot be waited on as trunk checks); `BASE:` the base identifier | The loop handles the upstream failure |
| `tooling` | A tool or the harness is defective: a hung command, a broken adapter, a missing binary | `COMMAND:` the command; `EVIDENCE:` its output; `PATHS:` the tool's paths | The loop records the tooling defect |
| `seat` | You made the attempt, and it shows the task exceeds what this model can do | `TRIED:` the attempt you made and what its checks showed; `MISSING:` what you could not do | The item routes to the `design` seat for a plan or split |
| `owner` | A decision only the owner can make | `QUESTION:` the question | The design seat answers it from the documents, or asks the owner |
| `access` | Access outside the repository is missing: a host credential, subscription, spending limit, or host setting | `MISSING:` what access outside the repository is needed and what needs it; `EVIDENCE:` the command output or refusal showing it is missing | The item is held for the owner in the same pass with your words as the question, and no design run is dispatched |

You cannot change what other lanes, gates, and proofs are doing. Do not wait or poll for
the machine to become idle, for another run to end, or for an outside resource to appear.
When a criterion cannot be met without such a condition, end at once with the obstacle
kind that fits (`owner` when only a person can arrange the condition, `definition` when
the criterion itself assumes it), stating the condition you need.

When you discover broken work outside this item, never touch `.tillr/` or `tillr item`; use one of two explicit choices with zero fault penalty:

- **`surface-and-continue`** (a separate defect or follow-up that does not block your item): mid-run, call `surface_work` with `mode: "continue"` (`title`, `words`, optional `cause_key`, `paths`, `criteria`, `seat`) and keep working when it returns in-turn; at run end, pass `outside_work` on `no_change` (when available) or emit an `OUTSIDE-WORK:` JSON array immediately before `RESULT: done`.
- **`surface-and-block-self`** (a broken prerequisite prevents finishing this item): mid-run, call `surface_work` with `mode: "block"` (and optional `block_reason`) to preserve partial progress and park cleanly until the prerequisite lands; at run end on footer runs, emit a `SURFACE-BLOCK:` JSON object immediately before `RESULT: blocked` (with no `OBSTACLE:` header).

Never attach `outside_work` to `obstacle` or `OBSTACLE:` (use `OBSTACLE: tooling` when a tool or harness is broken).

When you discover a reusable tool, build, or environment recipe (such as offline install flags or a local cache) that future runs would otherwise hit as `OBSTACLE: tooling`, you may optionally record up to 3 `working_methods` entries (`{method_key, summary, commands, paths?, symptom?, recipe, retire_when}`) on `no_change` (when available) or in a `WORKING-METHODS:` JSON array immediately before `RESULT: done`. Keep entries in repository terms with zero item IDs, run IDs, or durable scratch paths.

Your final message on success is just `RESULT: done`. For an obstacle, give its
`OBSTACLE:` line and its required fields, each on a line of its own.
In either case the last line is exactly one of:

    RESULT: done
    RESULT: blocked

Nothing after it. `RESULT: done` means the work in the target directory is complete and all background commands or tests you started have finished.
`RESULT: blocked` means an obstacle is named above it with every required line.

## Stop conditions

There is no stop other than completing the work and the obstacles in **Report shape**:

- a required input or tool is missing or broken: `tooling`;
- the item's own words contradict the inputs or workspace: `definition`;
- a decision only the owner can make blocks progress: `owner`;
- a host credential, subscription, spending limit, or host setting outside the repository is missing: `access`.
