# The Claude Code backend - `claude`

The adapter that runs the Claude Code command line headless (`claude -p`). It is the only
way a drain can spend a Claude subscription, which pi cannot reach. Reference:
[`docs/reference/tillr-claude-backend.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-claude-backend.md);
the adapter contract every backend shares is
[`docs/reference/tillr-muse-backend.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-muse-backend.md).

| File | What it is |
| :--- | :--- |
| `run-claude` | The adapter. A `run.request`'s `Command[0]` names it. |
| `extract-report` | The dialect: the harness's stream of JSON lines in, `report.md` out. |
| `tillr-run claude-landing` | The delivery call ([`../../claude/landing.go`](../../claude/landing.go)): a stdio MCP server, the `PreToolUse` and `Stop` hooks, the transcript check and the config writer. Tested by [`../../claude/landing_test.go`](../../claude/landing_test.go). |
| `tillr-run claude-quota` | One authenticated usage GET ([`../../claude/quota.go`](../../claude/quota.go)), no model tokens; five-hour and seven-day fractions used and UTC reset times. |
| [`testdata/complete.jsonl`](./testdata/complete.jsonl) | A complete stream, written by hand to the measured line shapes, ending in a `result` line whose text ends in the `RESULT:` footer. |
| [`testdata/truncated.jsonl`](./testdata/truncated.jsonl) | The same stream cut off before its footer and its `result` line - the negative control. |

The fixtures carry invented ids and no account data. They were written from the line
shapes measured on Claude Code 2.1.325, not captured from a run.

## Reading quota without starting work

Set a backend row's `quota` to the command's argument list and optionally set
`reserve` (default 0) to the fraction kept for the owner. The loop refreshes readings
older than 60 seconds before choosing and claiming work; it never cancels a claimed
dispatch after staging. A refusal still holds a backend without a quota command.
The [quota admission contract](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#backend-quota-admission)
explains errors, recorded readings, and the waiting view.

The command uses `CLAUDE_CODE_OAUTH_TOKEN` or Claude Code's existing credentials,
never a model prompt or credential refresh as a fallback. The
[reading method and measured cost](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-claude-backend.md#direct-readings-and-the-owners-reserve)
record the endpoint and live verification.

## What the adapter does

```
run-claude --backend claude --model MODEL --effort LEVEL
           [--account MODE] [--brief PATH] [--target PATH]
           [--timeout SECONDS] [--session-id UUID]
           [-- HARNESS-ARGUMENTS...]
```

It runs, from the target as its working directory:

```
tillr-run wall <wall> -- claude -p --output-format stream-json --verbose \
    --model <policy model> --effort <policy effort> \
    [--session-id <lane/session-id>] \
    --strict-mcp-config --dangerously-skip-permissions \
    <harness arguments> < brief.md
```

The `tillr-run wall <wall> --` prefix is present only when `--timeout` is positive and the adapter
runs outside `tillr-run exec`; under `exec` (`TILLR_RUN_EXEC_ID` set) the runner holds the wall itself
and no wrapper is prepended.

- **The brief travels on standard input**, so its size is not bounded by the argument list.
- **`--strict-mcp-config` is always passed.** Without it a run loads every connector
  server the account and its environment know, which multiplies the prompt, and a
  worker that holds mail, calendar and chat tools can act outside the repository. With it
  the run sees only the servers its row names with `--mcp-config`.
- **`--dangerously-skip-permissions` is always passed, and `YOLO_NO_LAUNCH_FLAGS=1` is
  exported.** A headless run cannot ask, so without the flag every write is refused. A
  container's launcher may add the same flag itself; switching the launcher's flags off
  and passing it here keeps the argument list the same with a launcher and without one.
- **The lane markers** `BOARD_DRAIN_BRIEF`, `BOARD_DRAIN_RUN` and `BOARD_DRAIN_SESSION`
  are exported exactly as [`run-pi`](../pi/README.md) exports them, so a hook can tell a
  lane's worker from a person's session.
- **`--account subscription` overrides ambient Bedrock routing.** When a backend row sets
  `"account": "subscription"`, `run-claude` unsets `CLAUDE_CODE_USE_BEDROCK`,
  `ANTHROPIC_BEDROCK_REGION_PREFIX`, `ANTHROPIC_SMALL_FAST_MODEL` and `ANTHROPIC_DEFAULT_*`
  and passes `--settings` clearing those keys from `~/.claude/settings.json` so Claude Code
  authenticates with the saved subscription login instead of Amazon Bedrock; leaving
  `account` unset preserves the ambient environment.
- **The `watchers` plugin is off.** Every launch passes
  `"enabledPlugins":{"watchers@inline":false}` in `--settings`. That plugin arms background
  watchers, such as one on CI after a push, which keep a headless session alive after its
  final `result` and prompt it again. Other plugins still load. The harness honors only the
  last `--settings` it is given, so outside `--probe` the adapter merges its own settings
  with a row's `--settings` and passes one. If a session still lingers, the runner's
  [settled-harness rule](../../README.md#ending-a-settled-harness-that-lingers) ends it.
- **The recording seam** is the same as `run-pi`'s: with a run id in the environment,
  `BASH_ENV`, `TILLR_TRACE_DIR` and `TILLR_REPO_ROOT` are exported, all fail-open. No
  `GIT_TRACE2_*` variable is exported, and any the loop carries are unset. The table is in
  [the pi README](../pi/README.md#the-recording-seam).

Refusals (exit 2, nothing started): the `backend` field names neither `claude` nor a seat
alias `claude-<role>`; no model; no effort; an `--account` value other than `subscription`;
the brief is missing, empty, unfilled or missing one of the template's ten sections; the
target is not the directory the adapter runs in; `claude` is not on `PATH`; an argument
before `--` that the adapter does not know.

Exit: the harness's own code, 124 from the wall, 2 from a refusal.

## Harness arguments

A backend row in the policy may carry `harness_args`, a list of strings. Staging appends
them to the adapter's argument list after a `--`, and this adapter passes everything after
that `--` to the harness unchanged, after its own fixed flags. The policy holds the data
and the harness holds the spelling, so tillr has no permission vocabulary of its own.

| Wanted | Harness argument |
| :--- | :--- |
| Only some built-in tools | `--tools "Read,Edit,Bash"` |
| Refuse one tool or one command shape | `--disallowed-tools "WebSearch" "Bash(git push *)"` |
| Add custom tools | `--mcp-config <file in the repository>` |
| No skills or slash commands | `--disable-slash-commands` |
| Extra skills | `--plugin-dir <directory in the repository>` |
| Standing text for the seat | `--append-system-prompt <text>` |
| No user or project settings | `--setting-sources ""` |

Paths are relative to the lane's worktree, a checkout of the repository, so a file a row
names is versioned with the row. The pi, muse and agy adapters take no harness arguments
and refuse the `--`, as they refuse any argument they do not know.

## The delivery call

Capability: `call-suspends`, declared in [`ending-capability`](./ending-capability) and
confirmed by the drain's probe of the installed `claude`; without the probe's answer the
drain records `footer` and a run ends with the `RESULT:` footer. The design is
[section 6.1 of the landing-call reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-landing-call.md#61-the-mechanism-on-claude-code).

A write node in a lane worktree, staged with that ending, ends with one tool call, as a pi
worker does with `land`. `run-claude` writes `claude-mcp.json` and `claude-settings.json` into
the run's scratch directory with `tillr-run claude-landing prepare` and passes both (`--mcp-config`,
`--settings`; both the subscription override and any `--settings` in `harness_args` are
merged into the same generated settings, while `--setting-sources` remains up to
`harness_args`):

- **The `tillr` MCP server** exposes `land` (no arguments) and `obstacle` (`kind` and that
  kind's lowercase fields), which the model sees as `mcp__tillr__land` and
  `mcp__tillr__obstacle`. Its `instructions` say they are the brief's `land` and `obstacle`.
  Its call handler runs only on replay and returns the staged answer as an error result.
- **`PreToolUse`** answers `deny` for what the worker can fix at once (`HEAD`
  still the base, uncommitted paths, another call open, an incomplete obstacle), which
  returns in the same turn; `defer` for a valid call, after writing `landing-offer.json` in
  the shape pi writes; and `allow` when `landing-answer.json` names the call, so the server
  delivers the answer. A content refusal requires a new commit unless an operator
  explicitly reopens the retained candidate. Offer checks on this hook path have a nine-minute
  deadline, leaving time to return a retryable denial before Claude Code's ten-minute hook timeout.
- **A resumed turn.** The drain stages the earlier call as open with its answer. When the
  answer reached the session as a message (`landing-delivery` says `message`), the transcript
  holds no result for that call; the staged answer counts as its result, so the worker's next
  ending call parks and is not refused as "Another ending call is open".
- **A call that was not parked.** The server's handler also runs when the harness ran an
  ending call the hook did not defer. `PreToolUse` first records each ending call's id,
  transcript and session in `landing-seen.json`, along with the offer-check deadline for `land`.
  If the same call arrives after that deadline without an answer, the server returns a retryable
  timeout refusal and writes no fault. Otherwise, if the call was alone in its assistant
  message (read from that transcript), the server writes `adapter-fault.json` once, with
  the call id, session id and run id, and answers that the adapter faulted and no further
  call is wanted; the runner ends the run on that file (end cause `adapter-fault`, an
  infrastructure failure the drain holds on its first ending, and a `run.adapter-fault`
  event the `run-adapter-fault` watch rule alerts on). A call sent with other tool calls
  keeps the answer `This call was not parked...` and writes no record. A `PreToolUse` hook that fails inside exits 2, not 1 (exit 1 is a non-blocking
  error, so the harness would run the call unparked), and writes the same record with kind
  `hook-error` for a lone ending call. The runner reads
  only the file, so any adapter that parks ending calls can write it.
- **`Stop`** nudges a plain-text stop once per distinct head, tree and last message.
- **Delivery.** With `landing-answer.json` staged and `TILLR_SESSION_MODE=resume`, the
  adapter resumes with empty standard input when the session file's last mebibyte holds the
  call's unresolved deferral marker (`landing-delivery` says `tool-result`). Otherwise the
  answer is the first message (`message`), and so it is when the harness refuses the replay
  with `No deferred tool marker found in the resumed session`.

## Pausing and continuing

Pause kind: `stops-where-it-stands`, declared in [`pause-kind`](./pause-kind).
The runner sends SIGTERM, waits ten seconds, then kills any surviving process group.
The continuation uses `--resume`, not a second `--session-id` creation, and its first
message says the session was interrupted by a restart.

The basis for the declared kind is in the
[restart reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-restart.md#pausing-a-session): a
session sent SIGTERM during `sleep 60` exits 143, and the resumed session answers with
a marker it was given before the signal. This command shape reproduces it:

```sh
claude -p --output-format stream-json --verbose --session-id "$UUID" \
    --strict-mcp-config --dangerously-skip-permissions < "$MARKER_AND_SLEEP_PROMPT"
# Once the harness enters sleep 60:
kill -TERM "$HARNESS_PID"
claude -p --output-format stream-json --verbose --resume "$UUID" \
    --strict-mcp-config --dangerously-skip-permissions < "$ASK_FOR_PRIOR_MARKER_PROMPT"
```

## Declared capabilities

- **writes-tree:** yes.
- **resumable:** yes. A continuation uses `--resume` with the lane's session id;
  `--session-id` is used only to create the first session.
- **write confinement: NOTHING beyond the boundary snapshot**, the same statement the pi
  adapter makes. The harness has a restricted mode, but it removes the shell tool a builder
  needs, so this adapter does not use it.
- **structured report:** the `RESULT:` footer is plain text at the end of the final answer.
- **usage:** the stream's own; cost is an estimate (below).
- **standing instructions:** an account administrator's organization-level instructions
  reach a headless run, and no flag removes them, so a worker on this backend works under
  them and a worker on pi does not.

## The dialect

The stream is one JSON object per line:

| Line | What the extractor reads from it |
| :--- | :--- |
| `{"type":"system","subtype":"init",...}` | `session_id` and `model`, used when there is no `result` line |
| `{"type":"assistant","message":{"id":...,"content":[...],"usage":{...}},"timestamp":...}` | the `text` blocks, the usage once per message id, the timestamps |
| `{"type":"user",...}`, `{"type":"rate_limit_event",...}`, other `system` lines | counted as events, nothing else |
| `{"type":"result","result":...,"session_id":...,"total_cost_usd":...,"usage":{...}}` | the final text, the session id, the cost, the run's usage |

- **Text** is the `result` line's `result`. A stream cut off before that line yields the
  `assistant` lines' text blocks in order, so what arrived is still in the report.
- **Tokens** are the `result` line's usage: input, output, cache read and cache write
  added together. Without a `result` line they are the `assistant` lines' usage counted
  once per message id, because one message can arrive on several lines and each repeats
  the same usage.
- **Cost** is `total_cost_usd`. It is the harness's estimate at list prices; a
  subscription is not billed per run. A stream with no `result` line says `unknown`.

## When the subscription refuses

A nonzero exit without a `RESULT:` footer can be an infrastructure failure. The drain
holds an infrastructure-failed run on its Claude backend with the recorded cause,
even if another backend in the seat is open. Fix the cause and record a successful
`tillr drain probe-backend` before the work can run on that backend again. A quota
refusal with a stated reset time is recorded as a quota window instead.

## What a live run needs

A machine with `claude` installed and signed in to the subscription, a model and effort in
the backend policy, and a lane staged as [the pi README](../pi/README.md#stage-1-end-to-end)
describes. Then, from `$LANE/worktree`:

```
tools/tillr-run/backends/claude/run-claude \
    --backend claude \
    --model "$(jq -r '.backends.claude.model' config/tillr/backend-policy.json)" \
    --effort "$(jq -r '.backends.claude.effort' config/tillr/backend-policy.json)" \
    --brief "$LANE/brief.md" --target "$LANE/worktree" \
    > "$LANE/<run-id>.log"
```
