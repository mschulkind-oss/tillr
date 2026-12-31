# tillr-run - one request to a terminal run record

> [!WARNING]
> **Known gaps.** Two things about `tillr` are not what a first reading assumes:
> 1. **The observatory front end is a separate build** - a `tillr-view` built by a plain
>    `go build` answers 404 for the UI. The front end under `tools/tillr-view/web` is a
>    Node build, embedded only under the `observatory` build tag (`just observatory` does
>    both) or served from a directory named with `--web-dist`.
> 2. **A `tillr` installed from the pack is not this working tree** - the pack under
>    `yolo-packs/tillr` builds from its own mirrored copy of the source, which
>    `just pack-sync` regenerates. To run an edit under `tools/tillr*`, build the working
>    tree with `just tillr-build`.

## What this module owns

`tillr-run` executes one run request to a terminal run record under a caller-named lane
root, and reads the lane and run state back. `exec` is the run itself; `request` builds the
request; `pause` requests a restart interruption; `lanes`, `status` and `release` inspect
and clean up what a tick left behind. `copied-usage` detects repeated usage pairs;
`mark-copied-usage` corrects one run whose usage came from an earlier run. Three Pi
adapter helper faces - `pi-stop-at-gap`, `pi-compact`, and
`pi-landing-call-held` - back the Pi adapter and drain compaction. `native-agent` backs
the built-in [`native`](./backends/native/README.md) adapter.

The design that splits this surface into `--help`, this README and the composition
skill is [`docs/reference/tillr-distribution.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-distribution.md);
the shared adapter, brief, report, and policy contract is
[`docs/reference/tillr-muse-backend.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-muse-backend.md).

## State invariants

- **One candidate, one lane, one record of what the run cost.** The record is written
  whatever the run's outcome, because a run with no record is a run nobody can judge.
- **Run provenance is recorded from the request.** `run.record`, `run.allocate`, and
  `runs` carry `seat`, `workflow`, and `node` from `run.request` alongside `backend` and
  `route`; each is omitted when the request does not carry it.
- **A lane released is not a candidate retried.** Release reclaims the directory; the
  candidate's outcome is the store's.
- **Spend is read from the backend's own report**, not reconstructed from a transcript, so
  the number answers to the thing that spent it. After an operator ends the face,
  extraction still runs outside the canceled request, with its own time bound.
  Usage emitted before cancellation therefore remains measurable. A record with neither
  tokens nor cost says `spend_status: unreported` and carries a `spend_note` explaining why,
  except a registered command: backend `command` has no model, skips report extraction
  and completed-session detection, and records `spend_status: not-applicable` with no usage,
  note, or model route. The drain owns the command's exit-code meaning; see
  [registered command nodes](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#registered-command-nodes).
  Reclaiming a dead face's lease records that it left no terminal record; it does not
  extract its log or invent a price. Partial measurements retain their missing fields.
- **The backends are the boundary.** A pi, muse or other adapter's dialect never leaks into
  the record's shape; the adapters produce one report and this module owns the mapping.
- **A backend row's `harness_args` reach the harness unchanged.** A policy row may list
  arguments for the harness itself (tools, servers, standing text); the request's argv ends
  with `--` and then those arguments, in order, and a row with none gets no `--`. Only the
  claude adapter takes them; the others refuse the `--` before anything runs
  ([the Claude backend reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-claude-backend.md#controlling-what-a-seat-may-use)).
- **Only external `SIGTERM` and `SIGINT` record `end_cause: signal`.** When a run has not
  already settled, hit a repeating-call limit, timed out, or recorded an
  `ending_exception`, `exec` records `end_cause: signal` for a direct `SIGTERM` or `SIGINT`,
  a canceled run context (`tillr-run`'s own signal handler killing the process group), or
  an adapter-forwarded exit code `130` (`SIGINT`) or `143` (`SIGTERM`). Crash signals
  (`SIGSEGV`, `SIGABRT`, `SIGBUS`, `SIGILL`, or unrequested `SIGKILL` with an uncanceled
  context) and all other non-zero exits keep `end_cause: normal-exit` so broken backends
  still close. Whatever the cause, every signaled exit, whether the process died by the
  signal or an adapter forwarded exit 128 plus its number, records the signal's name in the
  record's `signal` field (`SIGKILL`, `SIGSEGV`), so a kill is distinguishable from a crash
  and from a plain exit. The drain still classifies on `end_cause`: a crash signal or an
  unrequested `SIGKILL` counts against the backend, and only `SIGTERM`/`SIGINT` is an
  interruption.

## Standalone invocation

```sh
tillr-run exec
tillr-run lanes
tillr-run wall <seconds> -- <program> [args...]
```

`exec` is what a caller drives when it runs its own candidate rather than a whole drain;
`lanes` is the read-only answer to what a tick left behind.

`wall` is the portable replacement for GNU `timeout`, which macOS does not ship. It runs the
program in its own process group and, when the whole-number seconds are positive and expire,
ends that group and exits 124, as `timeout` does. A program that finishes in time, or a wall
of 0, exits with the program's own status. Under `exec` the runner already holds the run's wall
on the child group, so the adapters (`run-pi`, `run-claude`, `run-agy`, `run-muse`) prepend
`${TILLR_RUN_BIN:-tillr-run} wall` only when `TILLR_RUN_EXEC_ID` is unset and `--timeout` is
positive.

`exec --max-idle-timeout DURATION` enables an additional idle watchdog for agy buffered
runs; stream bytes or `proc-exec.jsonl` heartbeat updates reset it. The default `0` disables
this watchdog. This is separate from the run wall and from the ordinary stream-silence bound.

The ordinary stream-silence bound ends a streaming run after 15 minutes with no activity: no
stream bytes, no CPU use in the worker's process group and no new `proc-exec.jsonl` record. It
does not count time while a `bash` tool call is in flight (a `tool_execution_start` with no
matching `tool_execution_end`) in a run with a wall, so a long `sleep` or SSH wait is bounded by
`timeout_ms`. A run with `timeout_ms: 0` has no wall, so there the bound still applies.

`exec --resume` continues a run instead of starting one. The run id is unchanged, so the
`runs` row is one row and the resume is a `run.resume` event on it; the harness session
staging pinned in the lane (`session-id`, which every adapter passes to its harness) is
reused, so the provider's prefix cache is warm; and the run's log is appended to rather than
truncated, because the killed segment's transcript is the evidence the resume continues.
A request may supply `resume_prompt` to replace the default interrupted-session instruction;
it is ignored on ordinary fresh executions and also included when an adapter requires a fresh session
for the continuation. The drain uses it to ask an exited build worker to finish verification
and commit existing work, without changing the staged brief.

The drain can instead set `session_turn` after a worker refusal: a new run id and
normal allocation in the same retained harness session. Its first message includes
`resume_prompt`, the current brief and the requirement to make a new commit. Both
endings stay separate records for the drain's identical-repeat check. This is not
`exec --resume`, which continues the existing run record. The lane must carry a
session handle before a returned turn can be claimed.

A resumed request can also set `fresh_session` to force a new harness session even
when the adapter can resume. This is how quota continuations move to a different
backend without reusing an unrelated harness's session id. The new first message
includes the supplied reason, earlier transcript, worktree, any report for this
run, and the original brief. The log remains appended and the run id unchanged.
The resume event carries the request so a replacement loop reads the current
backend and command. Its claim atomically removes any recorded quota pause. The
new session id is published to the lane only after that claim commits; recovery
uses the claimed id if publication was interrupted. A peer's paused finish also
marks its quota row as waiting in the same transaction, so a restarted loop and
the waiting face see the pause without needing another settlement pass.

## Running a plain command

A request whose `backend` is `command` runs an ordinary program, such as `/bin/true`, with no
model and no tillr-drain. `exec` needs no Git repository, and it needs no backends directory:
with `--backends-dir` omitted it does not look for the install root, so a standalone install
runs it. The shipped `backends/command` directory still holds the stock adapter files, a
`pause-kind` declaration of `cannot-resume` and an `extract-report` script that writes an empty
report, for a caller that points `--backends-dir` at the shipped tree.

The record ends `exited` with `end_cause` `normal-exit`, the command's own `exit_code`, and
`spend_status` `not-applicable`. The store holds `run.allocate` and `run.finish` events and no
`run.usage` event, because a command has no spend to attribute. `exec` itself exits with the
command's code.

## Worker child cleanup

When the worker ends (normal exit, timeout, signal, settled-idle stop, or pause), `exec`
sends `SIGKILL` to the remaining members of the worker's process group and scans `/proc`
for any non-zombie processes owned by the caller's effective UID carrying this
execution's `TILLR_RUN_EXEC_ID` marker, ending them across detached sessions and process
groups before writing the terminal record and releasing the lane. Each matched PID's start
time is re-verified via `pidfd` before signaling, and the scan-and-kill pass repeats
briefly so a dying parent racing a fork cannot leak a child; if live marked processes
survive past the bounded wait, `exec` returns an external error. For non-`stops-at-a-gap`
pauses, `exec` sends `SIGTERM` to both the worker's process group and marked detached
groups before waiting for the straggler bound. The same cleanup also runs before the
worker starts, for processes of an earlier execution of the same run: a resume gets a new
execution id, so a runner killed before it cleaned up leaves processes the id never finds.
When `TILLR_LOOP_STORE` is set, those carry the run's `TILLR_RUN_ID` and that store, and
are ended (the runner and its ancestors never are); without a store the run id is not
unique and only the execution id is used. As a fallback if a process ever survives
cleanup, the drain keeps the lane out of rotation while children still carry the run and
store environment markers and have working directories inside the lane; see
[lane holds](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#lanes-that-staging-refuses).

## Worker CPU priority

`exec` does not override process priority on its own: it inherits the caller's cgroup v2
subgroup or niceness (set by `tillr-drain` across the `repair`, `proof`, `gate`, and
`worker` classes), and every child process started by the worker inherits it automatically.

## Child environment

`exec` sets the following variables for every backend, including registered commands.
Request identities replace inherited values; an omitted `node_id` removes any inherited
node identity. A run with no item exports an empty item identity.

```text
TILLR_RUN_ID              Always: the request's run_id.
TILLR_RUN_EXEC_ID         Always: a unique per-execution token used to end detached child sessions when the run ends.
TILLR_LANE_EXEC_ID        Always: the run's execution token, held constant for the whole run (unlike TILLR_RUN_EXEC_ID, which a native bash call rotates), so lane shims can tell this run's processes apart.
TILLR_ITEM_ID             Always: the request's item_id, empty when omitted.
TILLR_NODE_ID             Only when node_id is nonempty: the request's node_id; otherwise unset.
TILLR_LANE_ID             Always: the resolved lane id (allocated if omitted).
TILLR_ACCESS              Always: read_only or write, resolved from access, read_only_group or triage seat, staged access metadata, or write by default.
TILLR_SEAT                Only when seat is nonempty: the request's seat; otherwise unset.
TILLR_OUTPUTS_DIR         When run_id is nonempty: <store parent>/loop/<run_id>/artifacts; otherwise unset.
TILLR_INPUTS_FILE         When run_id is nonempty and <store parent>/loop/<run_id>/inputs.json exists as a file: that file's path; otherwise unset.
TILLR_BRIEF_PATH          Always: the resolved absolute brief path (the command's --brief resolved lexically against the worktree, or <lane dir>/brief.md when omitted).
TILLR_SESSION_MODE        Always: new for fresh/non-resumable sessions, resume for resumable continuations.
TILLR_RESUME_PROMPT_FILE  Always: the continuation prompt path, empty for a fresh execution.
TILLR_PAUSE_REQUEST       Always: the request-file path in this run's scratch directory.
TILLR_PROGRESS_FILE       Always: the progress file in this run's scratch directory; workers append one criterion claim per line.
TILLR_EVIDENCE_FILE       Only when the drain staged a snapshot: the path of evidence.json in this run's scratch directory, the established check results (JSON) the drain writes before the run starts or resumes; read-only for the worker; otherwise unset.
TILLR_CHILD_SESSIONS_ROOT Always: the pi-subagents directory in this run's scratch directory, where the pi adapter's child sessions are discovered and where the Claude adapter writes the claude-session file naming Claude Code's subagent transcripts.
TILLR_CHILD_SESSIONS_MARKER Always: the child-sessions-recorded marker path in this run's scratch directory; its content is pi-subagents-v1 or claude-subagents-v1, its presence reports child-session recording, and its absence means not recorded. Each recorded child carries its model, tokens, tool-call count and cost, and the run's spend totals include the known child spend.
TILLR_HARNESS_RECORD_FILE Always: the harness-record file in this run's scratch directory; an adapter writes one line naming the chosen binary, recorded on runs.harness.
TILLR_SIDE_DUTY_DIR       Always: the side-duties directory in this run's scratch directory; an adapter appends non-fatal auxiliary duty failures (`duty\tdetail`) to `failures.tsv` so `tillr-run exec` raises a standing alarm without discarding finished work.
TILLR_READ_ONLY_GROUP     Only when read_only_group is nonempty: the group sharing a lane lease; otherwise unset.
TILLR_DEPLOYED_PI_AGENT_DIR When set in the caller's environment, else the caller's `PI_CODING_AGENT_DIR`: the environment-provided pi agent directory the Pi adapter uses; otherwise unset, and the Pi adapter refuses naming it. It is never defaulted to `$HOME/.pi/agent` or a repository layout.
TILLR_NODE_ENDING_CONTRACT Only when the drain staged a typed ending for the node: a JSON object `{kind, required_tools, required_artifacts?, max_nudges?}` naming the node's ending kind (`land`, `verdict`, `plan`, `conflict-answer`, `mechanic`, or `report`), the tools that satisfy it, and the nudge cap (default 2). `ending-guard.ts` reads it to register `verdict` (judge nodes) or `finish_node` (other non-land nodes) and to nudge a session that ends without one; otherwise unset.
TILLR_EXTENSION_SET_RECORD_FILE Always: the file path in this run's scratch directory where the Pi adapter records the selected extension set.
TILLR_RUN_BIN             When unset on the caller and os.Executable resolves: the active tillr-run binary path; otherwise inherited.
TILLR_LOOP_STORE          When unset on the caller and --store is set: the canonicalized store path; otherwise inherited.
TILLR_MAX_TURNS           When max_turns is positive: the integer turn ceiling from the request; otherwise inherited.
TILLR_MAX_TOKENS          When max_tokens is positive: the integer token ceiling from the request; otherwise inherited.
TILLR_TRACE_DIR          Only for the triage seat, when run_id is nonempty and the caller left it unset: <repository root>/.tillr/loop/<run_id>, the one writable trace directory inside the triage read-only view, so shell tracing never writes under the read-only work directory; otherwise inherited.
RUSTC_WRAPPER             When the work directory contains Cargo.toml, RUSTC_WRAPPER is empty or unset, and sccache is on PATH: the resolved sccache path; otherwise inherited.
SCCACHE_DIR               When the runner sets RUSTC_WRAPPER, SCCACHE_DIR is empty or unset, and the cache directory can be created: <lane root>/.caches/sccache; otherwise inherited.
GIT_CEILING_DIRECTORIES   Always: the parent directory of the lane root, stopping Git from walking up into an enclosing repository.
TMPDIR                    When scratch_env is omitted or true: <run scratch>/tmp (with lifeline cleanup); false preserves the caller's value or absence.
YOLO_DURABLE_DIR          When scratch_env is omitted or true: <lane dir>/scratch/<run_id> (or an existing <lane dir>/durable/<run_id> from before the rename); false preserves the caller's value or absence.
```

The optional Boolean request field `scratch_env` defaults to true, preserving the drain's
existing scratch isolation. False opts out of setting the scratch-directory variable,
not out of creating the run's directory. The terminal record's `artifact_refs` always
includes a `scratch` entry naming that directory, also stored on the run row and returned
by `status`. Logs, continuation prompts, and pause requests retain their normal locations.

## Harness attribution

`tillr-run exec` reads the line written by the adapter to `TILLR_HARNESS_RECORD_FILE`
and persists it on `runs.harness` and `run.Record.Harness` (as well as the `run.finish`
event returned by `tillr-run status`), so every run record names the exact binary and
build identity that served it.

The [Pi adapter](./backends/pi/README.md#resolving-the-pi-binary) resolves `pi` from
`PI_HARNESS_BIN` or `PATH` and refuses clearly when no executable is available. It records
`<real-path> (installed <version>)` or `<real-path> (installed unversioned)`. Tillr does
not build a Pi binary or inspect repository-specific fork layouts; the environment supplies
the required tool.

## Extension-set attribution

Before starting a backend, `exec` clears any prior `extension-set` file in the run's
scratch directory and exports `TILLR_EXTENSION_SET_RECORD_FILE`. When the Pi adapter writes
the selected extension set to that file, `exec` records it on `runs.extension_set` and
`run.Record.ExtensionSet` (returned by `tillr-run status` and `run.finish`). The adapter
uses the environment-provided agent directory (`TILLR_DEPLOYED_PI_AGENT_DIR`, or the
caller's `PI_CODING_AGENT_DIR`) and verifies it is readable before running.

## Ending a settled harness that lingers

A top-level `agent_settled` stream event means the session has finished its work;
`agent_end` alone does not. The executor requires a fresh report, produced by
this execution, whose final nonempty line is a recognized `RESULT:` footer. It then
ends the harness's private process group after **five consecutive one-second
samples** with no output or CPU activity. The interval and count are constants in
[the run package](./run/settled.go), with injected sample instants in the tests.
New stdout, stderr (including the adapter's separate stream error file), CPU ticks,
or changed group membership restarts the count. A new `agent_start` removes the
settlement evidence. For a `claude` or `claude-<role>` backend the settlement event is
Claude Code's `result` line without `is_error`, and a later turn (`system` `init`,
`assistant` or `user`) or a failed `result` removes it. A resumed execution cannot reuse an earlier segment's footer.

If Pi's last assistant turn has neither visible text nor a tool call, the extractor
reports a missing result even if an earlier turn printed a footer or Pi exited zero.
For a workflow worker, the drain uses its missing-report path: it preserves the work
and holds the node on its original backend instead of marking it complete. The node
can run again there after recorded backend recovery.
A separately recorded landing offer remains independent evidence of a tool call.

The kill reaches the harness and helpers in its private process group, not sibling
processes in the lane. Linux process counters include helper CPU and the CPU of
children the harness has reaped. Missing or unreadable evidence does not authorize
termination. This is not a watchdog for unfinished work: an unsettled session or a
report without a final footer can remain silent indefinitely.

The run stays `exited`, retaining its observed signal exit code, with
`end_cause: settled-idle`. Its `run.record`, `run.finish` event and `run status`
include `settled_at` (when the executor observed settlement) and `harness_ended_at`
(the terminating sample's instant). Ordinary exits keep their own cause and
omit these fields; an immediate exit never arms the injected sampling clock. The
[drain judges the answer](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#settled-harnesses), rather than
retrying it as infrastructure failure.

The five quiet seconds never come for a harness whose own timers keep running: a
session hold that keeps an extension timer armed wakes Pi's main thread every few
seconds. So the
[Pi adapter's watcher](./backends/pi/README.md#ending-a-settled-session-pi-does-not-exit)
also ends a settled session on Pi's own statement that nothing more is owed. It
then appends a `tillr_harness_ended` event to the stream and exits 0. The executor
copies that event into the record as `ending_exception`, for example
`ended at agent_settled; pi did not exit after its session settled with no background
work owed; sent SIGTERM to pi 1234; harness exited 143`. The run stays `exited` with
`end_cause: normal-exit` and exit 0. That makes it an answered run, judged on its
report. It is neither a failure nor an interruption: the drain must not replay it
or treat it as signal-killed. `ending_exception` is accepted only on an `exited`
record, and `run status` returns it from the finish event. The settled-idle rule
stays as the ending for other harnesses.

## A session pi ended for a repeating call

Pi ends a session itself when the model keeps making one identical tool call. That is
pi's own loop detection, which runs in foreground sessions too. In `--mode json` it
first emits `{"type":"loop_detected","toolName":"read","args":{…},"streak":40}`, and
then the run ends and the process exits 0 like any ended run.

When the executor sees that event, it records the run as `exited`, with its real exit
code and `end_cause: repeating-call` rather than `normal-exit`. The record's
`repeating_call` names the tool, the arguments, an `args_digest` and the `streak`.
The arguments are re-encoded with sorted keys. `args_digest` is the SHA-256 of that
whole text, and `args` quotes at most its first 400 bytes. `run status` returns
`repeating_call` from the finish event. The record is refused if it has the cause but
no named call, or a named call under any other cause. The
[drain routes the ending](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#a-session-pi-ended-for-a-repeating-call):
it starts the work again in a new session, and never resumes the conversation that
looped.

When pi detects a loop and recovers in-run (`action: "recovered"`), it emits
`loop_detected` with `shape`, `tokensBefore`, and `tokensAfter` and resumes the
session without ending it. The executor records `loop_recovery` (`count`, `shape`,
`tokens_before`, `tokens_after`) on the run record without setting `repeating-call`;
if pi later emits `action: "ended"` (or omits `action`), both `loop_recovery` and
`repeating_call` are recorded.

`TestALoopDetectedStreamEndsAsRepeatingCall` runs two fixtures through `run.Exec`. They
are nine-call excerpts of recorded runs, with the event appended.

## Pausing a live run

```sh
tillr-run pause --store STORE --run RUN_ID --pause-timeout-seconds 120
tillr-run exec --store STORE --lane-root LANES --input REQUEST --resume
```

`pause` appends a durable request. The executor gives the adapter a request-file
path in `TILLR_PAUSE_REQUEST`; adapters that cannot stop at a tool-call gap also
receive SIGTERM, with ten seconds before a process-group kill. A gap adapter is
allowed to finish until the requested straggler bound, then its process group is
killed. A request with no `timeout_ms` has no bound: a gap adapter stops at its next gap
or ends on its own, and nothing is killed
(`TestAPauseWithNoBoundWaitsForTheGapOrTheRunsOwnEnd`). The first continuation message
identifies an interrupted command and says it may be run again. `paused` is an attempt outcome, never a verdict or a retry.

The adapter declares its kind beside its program in `pause-kind`, not in a backend
policy. A missing or invalid declaration is refused before claiming the lane.
The CLI always requires that declaration; the Go package's empty `BackendsDir`
option is only for tests that execute raw commands without any adapter.

For review-comment dispatches, the Pi adapter also ships a
[compact step](./backends/pi/README.md#compacting-before-an-expired-resume). The drain calls it
before an expired, large-session resume and records its token and cost receipt against the
item; expiry itself runs nothing.

A resumable adapter continues its session; a non-resumable one gets a fresh UUID
in the same lane and worktree, plus a first prompt pointing to the prior run log,
report when present, and uncommitted work. The staged brief is kept unchanged.
Resume appends to the log and records `run.resume`, without allocating a second
attempt. The drain retains the item's `running` position while paused, continues
it on the next settlement pass, and only judges the completed candidate. Multiple
pauses are permitted on that same attempt.

## Usage attribution

Each spend extraction writes into a fresh directory inside the lane. A failed
extractor that writes no new report therefore records unknown tokens and cost, never
the preceding attempt's report. This applies to an immediately interrupted retry and
to extraction after a resumed segment; resume still parses its appended run log.
The prior report remains available rather than being deleted to make a retry safe.

The [interrupted-retry regression](./run/spend_retry_test.go) requires a retry
interrupted before output to record unknown usage, in both its returned record and its
stored row, while the first attempt's measured usage is preserved.

### Correcting copied usage

A store can hold runs whose recorded usage is an earlier run's report: a shared report
destination let a failed extraction answer with the preceding attempt's tokens and cost.
Per-attempt destinations prevent that; they do not repair usage already stored. The
operator, not a lane, applies the correction to a live store.

First inspect the detector's JSON list. Each entry names a run, the earliest
strictly earlier run with equal nonzero tokens and cost, and the matching values.
It excludes unknown or zero usage, equal start times, and the same run continued
under its unchanged run id. Detection is read-only and writes no events.

```sh
tillr run copied-usage --store .tillr/state.db
# After checking that the listed matches are copied reports:
tillr run copied-usage --store .tillr/state.db --apply --reason 'Attempts reused the preceding report'
# Check again: after correction the list should be [].
tillr run copied-usage --store .tillr/state.db
```

Use the actual store path if it differs. The standalone binary takes the same
arguments after its face name:

```sh
tillr-run mark-copied-usage --store /path/to/state.db --run copied-run --source-run earlier-run --reason 'Preceding report reused'
tillr-run copied-usage --store /path/to/state.db
```

Equal measurements alone do not prove copying: two independent runs can cost the
same. Review the matches before applying, and use `mark-copied-usage` for selected
runs when a whole-store correction is not justified. A single mark requires both
known values to equal the named source's values and the source to have started
strictly earlier. A continued run cannot name itself as its source. A missing run,
unequal or unknown measurement, invalid ordering, or blank reason is refused
without changing a run or appending an event.

Each mark clears both stored measurements to unknown and appends one
`run.usage.copied` event holding the old tokens and cost, the corrected run,
the source run and the operator's reason. The row's event sequence points at this
event. Batch detection and all its marks happen in one transaction; any failure
rolls back all marks and events. The transaction does no Git, artifact-file or
process work. An empty batch changes no rows and appends no events. Running it
again after correction is therefore harmless.

The observatory, item totals and pass spend count corrected runs
as runs, but not their copied measurements. Missing-usage counts rise,
and sums remain lower bounds, not a claim that the corrected runs spent zero.
Stored pass snapshots retain their values; their displayed totals
exclude pairs identified by the correction events.

## What it refuses

- **A request whose lane root is not there** - refused before anything runs.
- **A policy naming no backend** - refused, naming the backends the policy does have.
- **A release of a lane a live run holds** - refused, so a release cannot pull the directory
  out from under a process.
- **A resume with no session to continue** - refused before the lane is claimed: a cold start
  wearing a continuation's name would pay for the whole transcript again.

## Test

`go test ./...` in this directory builds the binary and drives the faces against scratch
lane roots and stub backends; the run package's own suite pins the schema and the mapping.

### Usage and ending validation

The native ending tools check staged JSON before parking. For `left_undone`, use
an effective filer criterion ID or copy an exact quote from the saved request.
When the tool refuses an ending, correct the output and call it again in the same
session. See the [native adapter contract](backends/native/README.md).

Each attributable run records one `run.usage` observation at its first non-paused
finish, whether it succeeded, failed, or was reclaimed. Unreported measurements
are null or absent, while measured zeros stay zero. The run row carries the
current totals when a session continues after that finish.
