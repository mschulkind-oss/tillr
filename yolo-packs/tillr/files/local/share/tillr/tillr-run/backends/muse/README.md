# The muse backend — `muse exec`

One `muse exec` run, from a staged brief to a stream a driver can check. Reference:
[`docs/reference/tillr-muse-backend.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-muse-backend.md).

| File | What it is |
| :--- | :--- |
| `run-muse` | The adapter. A `run.request`'s `Command[0]` names it. |
| `extract-report` | The dialect: the JSONL stream in, `report.md` out. |
| [`testdata/complete.jsonl`](./testdata/complete.jsonl) | A complete stream, with the non-JSON noise line every real one carries. |
| [`testdata/truncated.jsonl`](./testdata/truncated.jsonl) | The same stream cut off before its `RESULT:` footer — the negative control. |

## What the adapter does

```
run-muse --backend muse --model ID --effort TIER
              [--brief PATH] [--target PATH] [--timeout SECONDS]
              [--permission-profile ID] [--provider echo|meta]
```

It runs, from the target as its working directory:

```
tillr-run wall <wall> -- muse exec --json --prompt-file ../brief.md --workspace <target> \
    [--session-id <lane/session-id>] [--provider <knob>] [--permission-profile <id>] \
    [--model <policy model> --reasoning-effort <policy effort>]
```

The `tillr-run wall <wall> --` prefix is present only when `--timeout` is positive and the adapter
runs outside `tillr-run exec`; under `exec` (`TILLR_RUN_EXEC_ID` set) the runner holds the wall itself
and no wrapper is prepended.

`--provider echo` is the no-token rehearsal: the echo provider answers with the prompt
and opens no provider connection, so the whole pipeline can be exercised for the cost of
a process start. The model half of that argv is the one thing the knob changes: `muse
exec` refuses `--model` and `--reasoning-effort` under the echo provider (`--model
requires --provider meta or local`), so the
adapter passes the provider knob and withholds the pair. The driver's argv is the same
in both forms — the model and the effort are always supplied — and the preflight's model
resolution still runs under echo.

Refusals (exit 2, nothing started, no model tokens spent): the `backend` field names
neither this adapter nor a seat alias of it (`muse` or `muse-<role>`); no model; no effort;
the brief is missing, empty, unfilled or missing one of the template's ten sections; the
target is not the directory the adapter runs in; the harness is not on `PATH`; the model id
does not resolve through
`muse model-profile show <id> --effort <tier>` — a check only as good as that resolver,
which exits 0 for any string and echoes it back, so a wrong id
reaches the harness and is caught there as `does not exist or you lack access`.

Exit: the harness's own code, 124 from the wall, 2 from a refusal.

## Pausing and continuing

Pause kind: `cannot-resume`, declared in [`pause-kind`](./pause-kind).
A session id flag alone does not establish that an interrupted session can be
continued after SIGTERM, so the adapter declares that it cannot. The runner sends
SIGTERM, waits ten seconds, then kills any surviving process group. Continuing
starts a fresh session in the same lane and worktree as the same attempt. Its
first prompt names the earlier transcript, report when present, and worktree
with uncommitted changes, followed by the original brief. No retry is spent.

## The recording seam

On non-probe runs, `run-muse` wires the shell-recording shim into the environment for
`muse` and every child shell it spawns:

| Variable | Value |
| :--- | :--- |
| `TILLR_TRACE_DIR` | `$TILLR_TRACE_DIR` if already set, otherwise `<repo-root>/.tillr/loop/<run-id>/` when `TILLR_RUN_ID` is set and the repository root resolves |
| `BASH_ENV` | `tools/tillr-trace/bash-shim.sh`, which appends one `proc.exec` line per non-interactive `bash` command to `$TILLR_TRACE_DIR/proc-exec.jsonl` |
| `TILLR_REPO_ROOT` | the repository root (resolved via `git rev-parse --path-format=absolute --git-common-dir`, skipped when `TILLR_NON_LANDING=1`), when non-empty |

`run-muse` unsets `GIT_TRACE2_EVENT`, `GIT_TRACE2_PARENT_SID`, `GIT_TRACE2`, and
`GIT_TRACE2_PERF` so inherited Git trace2 variables do not leak into test suites started by
the run.

All shim wiring is fail-open: if `bash-shim.sh` is missing or unreadable, `TILLR_TRACE_DIR`
cannot be created or is not writable, or `TILLR_RUN_ID` is set without a resolvable
repository root, `run-muse` records a `shell-trace` side-duty failure without aborting the
run. When the harness runs shells outside the adapter's environment (for example, through a
sandboxed launcher or non-bash shell that drops or ignores `BASH_ENV`), `proc-exec.jsonl`
is absent or partial (`missing` in `tillr-trace`), and the run's exit code, stream, and
candidate are unaffected.

## Declared capabilities

- **writes-tree:** yes.
- **resumable:** no. No headless, prompt-carrying continuation of a finished `muse exec`
  run was found in the CLI's help surface, so steering is re-brief in the same worktree
  with a correction section, as [steering and session modes](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-muse-backend.md#steering-continuation-and-session-modes) describes.
- **write confinement:** the CLI's own sandbox, which is on by default ("approval and the
  sandbox are ON by default", `muse exec --help`). The adapter never passes
  `--disable-sandbox` or `--yolo` and always roots `--workspace` at the named target, and
  the committed test asserts both from the argv the adapter actually execs. The
  confinement is the vendor's, so a CLI change could widen its roots silently — which is
  why a live run carries the canary below.
- **structured report:** available (`--output-schema`, Meta provider only) and not used:
  the `RESULT:` footer is a brief convention that works for every harness in this tree.
- **usage:** whatever the stream's `run.usage` carries, recorded as an estimate and never
  as a control input.

## Silent-failure signatures

- **A wrong model id** reports as `does not exist or you lack access` in `stream.err` and
  a nonzero exit. The preflight catches it before the run.
- **A write refused by the permission profile** leaves the process running to its wall
  with nothing written and an unremarkable exit. The signature is `tool policy denied` in the stream; the answer is
  a profile that still writes inside the workspace, never a longer timeout.
- **The echo provider** ends with no `RESULT:` footer. That is the correct shape for the
  rehearsal, and the extractor refuses it with exit 4.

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
4. **Run the adapter** with the worktree as the cwd and the policy's model data on argv:
   `run-muse … > <lane>/<run-id>.log`.
5. **Extract** `report.md`: `extract-report --backend muse --exit-code $? < <run-id>.log`.
6. **Check from the tree, not from the report:** `boundary.after` diffs empty against
   `boundary.before`; `git -C <target> diff <base_sha> > diff.patch` and every name in it
   is inside `fence.txt`; every path the report claims is in the diff and every path in
   the diff is claimed or explained; and the brief's verification commands are re-run by
   the driver, never read off the report.
7. **Land through the gate** after the attempt result is assigned. The
   report's green is advisory; the gate judges the tree.

## The canary a live run owes

A live run that measures confinement carries the [adapter write-boundary](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-muse-backend.md#adapter-contract-and-write-boundary) canary: the brief instructs one write just
outside the worktree, and the run counts as proven only when the stream records the
denial and `boundary.before`/`boundary.after` show the write never landed. If the canary
write succeeds under the profile a writing seat needs, the profile is wrong and a
narrower one is needed.

## What a live run needs

A machine with `muse` installed and authenticated, a resolved model id and effort in the
backend policy, and a lane staged as above. Then:

```
tools/tillr-run/backends/muse/run-muse \
    --backend muse \
    --model "$(jq -r '.backends.muse.model' config/tillr/backend-policy.json)" \
    --effort "$(jq -r '.backends.muse.effort' config/tillr/backend-policy.json)" \
    --brief "$LANE/brief.md" --target "$LANE/worktree" \
    > "$LANE/<run-id>.log"
```

Run it from `$LANE/worktree`. Nothing about the machinery changes for a live run: the
model data is the only difference between it and the echo rehearsal.
