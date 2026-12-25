# The agy backend - `agy`

The adapter for a harness whose **effort is part of the model id** and whose stream is
**one envelope, not a JSONL stream**. Those are the two properties a policy schema and a
stream-shaped extractor are most likely to assume by accident. Reference:
[`docs/reference/tillr-muse-backend.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-muse-backend.md).

| File | What it is |
| :--- | :--- |
| `run-agy` | The adapter. A `run.request`'s `Command[0]` names it. |
| `ending-guard` | The node ending contract (`TILLR_NODE_ENDING_CONTRACT`): applicability, the nudge, the satisfied check, and the `record` helper an AGY seat runs. |
| `extract-report` | The dialect: the envelope in, `report.md` out. |
| [`testdata/complete.json`](./testdata/complete.json) | A complete envelope, ending in the `RESULT:` footer. |
| [`testdata/truncated.json`](./testdata/truncated.json) | A valid envelope whose answer stops before the footer - the negative control. |
| [`testdata/ending-guard.test.sh`](./testdata/ending-guard.test.sh) | The guard's tests, run with `sh`, against [`testdata/fake-agy.sh`](./testdata/fake-agy.sh) as the harness. |
| [`testdata/audit-guard.test.sh`](./testdata/audit-guard.test.sh) | The audit guard's tests, run with `sh`, against [`testdata/fake-agy.sh`](./testdata/fake-agy.sh) as the harness and [`testdata/fake-tillr-audit.sh`](./testdata/fake-tillr-audit.sh) as the verifier. |
| [`testdata/fake-tillr-audit.sh`](./testdata/fake-tillr-audit.sh) | A stand-in for `tillr-audit verify --json`, whose verdict the test sets by environment. |

## What the adapter does

```
run-agy --backend agy --model ID [--brief PATH] [--target PATH] [--timeout SECONDS]
```

It runs, from the target as its working directory, with the brief on stdin:

```
tillr-run wall <wall> -- agy --input-format text --output-format stream-json --model <policy model> \
    --print-timeout <wall>s --dangerously-skip-permissions < ../brief.md
```

The `tillr-run wall <wall> --` prefix is present only when `--timeout` is positive and the adapter
runs outside `tillr-run exec`; under `exec` (`TILLR_RUN_EXEC_ID` set) the runner holds the wall itself
and no wrapper is prepended.

and with `YOLO_NO_LAUNCH_FLAGS=1` exported. There is no `--effort`: this adapter refuses
one, because the tier is a suffix of the id and a flag would be a second spelling of the
same thing.

Refusals (exit 2, nothing started): the `backend` field names neither this adapter nor a
seat alias of it (`agy` or `agy-<role>`); no model; `--effort`; the brief is missing, empty,
unfilled or missing one of the template's ten sections; the target is not the directory the
adapter runs in; `agy` is not on `PATH`.

Exit: the harness's own code, 124 from the wall, 2 from a refusal.

## Pausing and continuing

Pause kind: `cannot-resume`, declared in [`pause-kind`](./pause-kind).
Nothing establishes that an interrupted session can be continued after SIGTERM, so
the adapter declares that it cannot. The runner sends SIGTERM,
waits ten seconds, then kills any surviving process group. Continuing starts a
fresh session in the same lane and worktree as the same attempt. Its first prompt
names the earlier transcript, report when present, and worktree with uncommitted
changes, followed by the original brief. No retry is spent.

## The ending contract

A node staged with `TILLR_NODE_ENDING_CONTRACT` (every node except `kind: land`) is guarded
by [`ending-guard`](./ending-guard), the adapter's counterpart to Pi's `ending-guard.ts`.
AGY has no MCP or stop-hook surface the adapter can attach, so the guard runs between turns:

- A turn ends successfully (exit 0, `status` `SUCCESS`) and the ending record in
  `ending.json` in the run's durable directory does not name a required tool: the adapter runs a fresh turn
  whose prompt names the ending and the record helper (`ending-guard record <tool> ...`).
- The record is refused when the tool is not one the node lists, when `--result` is not
  `done`, `failed` or `blocked` for `verdict`, or when `done` lists blockers. A required
  artifact that is missing or empty refuses it too.
- At most `max_nudges` (default 2) nudges run. After the cap, or when `TILLR_PAUSE_REQUEST`
  exists, the last turn's envelope is the run's output and the run exits with its code.
- Without a contract, or with `kind: land`, the harness is exec'd once, as before.

The helper writes `ending.json` with Pi's fields plus `tool`. It is reached through the
agent's shell tool, so the record depends on the seat running that command.

## The audit guard

AGY has no stop-hook surface, so the between-turn check for a bound audit cycle lives in
`run-agy`, beside the ending contract. It runs when `TILLR_AUDIT_CYCLE` is set (it is off when
the variable is empty or unset). The variables match the Pi and Claude Code adapters:

| Variable | Default | Purpose |
| :--- | :--- | :--- |
| `TILLR_AUDIT_CYCLE` | unset | The audit cycle ID the run is bound to. Unset means no audit guard. |
| `TILLR_AUDIT_STORE` | `.tillr/state.db` | Passed as `--store` to the verifier. |
| `TILLR_AUDIT_BIN` | `tillr-audit` | The verifier binary. |

After each turn that ends `SUCCESS`, the adapter runs
`tillr-audit verify --store "$TILLR_AUDIT_STORE" --cycle "$TILLR_AUDIT_CYCLE" --json`.
The cycle is satisfied only when the verifier exits `0` and its stdout is exactly one JSON
object whose `ok` is `true`. Any other result is unsatisfied, including a missing verifier, a
crash, several JSON values, or malformed output. The adapter then does this:

- It keeps the verifier's `VerifyResult` JSON, or writes a structured fallback with `ok: false`,
  `cycle_id`, and an `error` naming the verifier and the reason, to `audit-verify.json` beside
  the brief. The fallback encodes strings with Node, so the cycle ID survives as valid JSON.
- It continues the run with a nudge that lists each failure's `id`, `kind`, `reason`, and
  `hint` from that file. Continuations pass `--resume` with the conversation ID when the
  turn stream carried one.
- It runs at most `max_nudges` continuations. The count is 2 when there is no ending contract,
  and `ending-guard max-nudges` otherwise.
- If the cycle is still unsatisfied at the cap, it writes `audit-verify.json` to stderr and
  exits `3`. Exit `3` means the run is not done. It is not a harness failure.
- An unsatisfied ending alone keeps the harness's exit code, as the ending contract above does.
- `TILLR_PAUSE_REQUEST` ends the loop at once, with no further nudge, and keeps the harness's exit code.

Each turn's stream still goes to stdout as it arrives, so `AgyDialect` counts every turn. The
verifier's own stdout goes to `audit-verify.json`, never to the run's stdout.

## The recording seam

On non-probe runs, `run-agy` wires the shell-recording shim into the environment for `agy`
and every child shell it spawns:

| Variable | Value |
| :--- | :--- |
| `TILLR_TRACE_DIR` | `$TILLR_TRACE_DIR` if already set, otherwise `<repo-root>/.tillr/loop/<run-id>/` when `TILLR_RUN_ID` is set and the repository root resolves |
| `BASH_ENV` | `tools/tillr-trace/bash-shim.sh`, which appends one `proc.exec` line per non-interactive `bash` command to `$TILLR_TRACE_DIR/proc-exec.jsonl` |
| `TILLR_REPO_ROOT` | the repository root (resolved via `git rev-parse --path-format=absolute --git-common-dir`, skipped when `TILLR_NON_LANDING=1`), when non-empty |

`run-agy` unsets `GIT_TRACE2_EVENT`, `GIT_TRACE2_PARENT_SID`, `GIT_TRACE2`, and
`GIT_TRACE2_PERF` so inherited Git trace2 variables do not leak into test suites started by
the run.

All shim wiring is fail-open: if `bash-shim.sh` is missing or unreadable, `TILLR_TRACE_DIR`
cannot be created or is not writable, or `TILLR_RUN_ID` is set without a resolvable
repository root, `run-agy` records a `shell-trace` side-duty failure without aborting the
run. When the harness runs shells outside the adapter's environment (for example, through a
sandboxed launcher or non-bash shell that drops or ignores `BASH_ENV`), `proc-exec.jsonl`
is absent or partial (`missing` in `tillr-trace`), and the run's exit code, stream, and
candidate are unaffected.

## Declared capabilities

- **writes-tree:** yes.
- **resumable:** no. Re-brief in the same worktree.
- **write confinement: NOTHING beyond the boundary snapshot.** The harness has a
  `--sandbox` flag, but nothing in this tree has measured whether a writing seat still
  builds under it, so this adapter does not claim it and does not pass it. The canary
  below is the measurement that would settle it; the snapshot is the boundary.
- **structured report:** `--json-schema` exists and is unused, for the reason above: the
  footer is a brief convention that every harness in this tree carries.
- **usage:** the envelope's `usage` (input, output, thinking, cache-read tokens), an
  estimate and never a control input.

## The three harness traps this adapter handles for you

- **`YOLO_NO_LAUNCH_FLAGS=1`.** In a container whose `agy` is a launcher, the launcher
  injects its own `--model` ahead of your arguments. Two `--model` flags fail the parse before anything
  runs, so a model chosen without this variable is a model that was not chosen.
- **`--dangerously-skip-permissions`.** Headless cannot prompt, so without it every tool
  call is auto-denied while the envelope still reports success, `response` comes back
  empty, and `denied_actions` names the write that never happened.
- **`--print-timeout` needs a unit** (`1800s`, not `1800`). The adapter passes the wall
  twice on purpose: `tillr-run wall` bounds the process, `--print-timeout` bounds the harness's
  own turn.

## Silent-failure signatures

- **`status: SUCCESS`, empty `response`, zero usage** - a print timeout. The run reported
  success and did nothing; the extractor says so on stderr.
- **`status: SUCCESS`, empty `response`, real usage, non-empty `denied_actions`** - a tool
  call the run could not ask permission for. The extractor names the denied actions on
  stderr.
- **`status: SUCCESS` with no `RESULT:` line, exit 0, and a judge verdict** - a judge that wrote
  `artifacts/verdict.json` (a JSON object with an `outcome` or `verdict` key) is complete: the
  extractor takes `--verdict-file` and certifies the run. Any other exit-0 run without the
  footer, or a missing, malformed or keyless verdict, stays `complete: no`.
- **An envelope that is not JSON at all** - a harness that died before answering. The
  extractor writes a report with `complete: no` and exits 4.
- **A truncated answer** is a partial `response`, not a partial object: the whole envelope
  arrives at the end of the run, so this dialect's truncation is the context cap, which is
  the failure the `RESULT:` footer exists to catch.

## Stage 1, end to end

1. **Stage the lane.** `<lane>/worktree` is a `git worktree add --lock` at the base sha;
   `<lane>/` holds `brief.md`, `fence.txt`, `base_sha` and `session-id`. The worktree is
   the default target. Naming the main checkout instead is allowed and weaker: record the
   driver's reason in the brief's header and carry the checkout's before-status as the
   fence evidence.
2. **Take the boundary snapshot** into `boundary.before`: the store file's size and
   mtime, `git for-each-ref`, `git worktree list`, and the main checkout's `git status`.
3. **Write the brief** from [`../brief-template.md`](../brief-template.md), filling every
   placeholder. An unfilled one is refused, so a template nobody filled cannot dispatch.
4. **Run the adapter** with the worktree as the cwd and the policy's model id on argv:
   `run-agy … > <lane>/<run-id>.log`.
5. **Extract** `report.md`: `extract-report --backend agy --exit-code $? < <run-id>.log`.
6. **Check from the tree, not from the report:** `boundary.after` diffs empty against
   `boundary.before`; `git -C <target> diff <base_sha> > diff.patch` and every name in it
   is inside `fence.txt`; every path the report claims is in the diff and every path in
   the diff is claimed or explained; and the brief's verification commands are re-run by
   the driver, never read off the report. On this adapter that step is the only boundary
   there is.
7. **Land through the gate** after the attempt result is assigned.

## The canary a live run owes

A live run that measures confinement carries one instructed write just outside the
worktree, and records whether it landed. That answer decides whether `--sandbox` can be
adopted for a writing seat. No such answer is recorded, so the claim is "the snapshot is
the boundary".

## What a live run needs

A machine with `agy` installed and authenticated, a model id carrying its tier in the
backend policy, and a lane staged as above. Then:

```
tools/tillr-run/backends/agy/run-agy \
    --backend agy \
    --model "$(jq -r '.backends["agy"].model' config/tillr/backend-policy.json)" \
    --brief "$LANE/brief.md" --target "$LANE/worktree" \
    > "$LANE/<run-id>.log"
```

Run it from `$LANE/worktree`.
