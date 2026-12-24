# tillr-watch

`tillr watch` evaluates watch rules, records alert episodes, and tells an agent when
one needs attention. An **episode** is one run of a condition from opening to
settling. `tillr watch wait` is the face that blocks until a notice is pending, so a
harness can sleep on it instead of polling. A **harness** is the program hosting the
agent (Pi, Claude Code, or a plain shell).

Run `tillr watch <command> --help` for a command-specific usage line, flags and example;
help is printed to standard output without opening a store. Invalid flags stop in the same
validation pass, before any store is opened. The recipes below use `--state PATH`, a
standalone SQLite file that holds episodes, cursors and notices. Replace it with
`--store PATH` to watch a tillr store; the output marker then reads
`TILLR_WATCH_NOTICE` instead of `WATCH_NOTICE`.

## Exit codes

Every face answers with the record exit codes. `wait` uses them as follows:

| Exit | Meaning for `wait` |
| :--- | :--- |
| `0` | Notices were printed. |
| `1` | `--timeout` elapsed with nothing pending (quiet). Only a bounded `--timeout` probe exits `1`. |
| `2` | Usage error. |
| `3` | Incompatible schema, store failure, or running build older than the installed one (prints `re-arm:` to attach again). |
| `4` | Rules or paths unreadable, or other external I/O failed. |
| `5` | A bug. |

`lint` also exits `1` when it finds errors. A notice batch ends with a line starting
`re-arm:` holding the exact command that waits again, including `--seen-through SEQ`,
which confirms the batch was read (**confirming** advances the cursor so a notice is
not printed twice). Run `tillr watch seen --state PATH --through SEQ` to confirm
without waiting.

## Ad-hoc watches

`add` registers one watch in the `--state` file with no rule file, `list` shows the
watches (`--json` for scripts, `--all` to include retired ones) and `drop ID` deletes one:

```sh
tillr watch add --state tmp/watch.db --id api-ready --log tmp/api.log \
  --matches '(?P<state>Listening on :8080|FATAL: .*)' --once --owner agent-main \
  --severity warning --note "API startup finished or faulted."
tillr watch list --state tmp/watch.db
tillr watch drop api-ready --state tmp/watch.db
```

A watch compiles to the same rule a `[[rule]]` file loads to, so `wait`, `eval` and `status`
evaluate it beside `--rules`. Name one source (`--jsonl`, `--log`, `--git-repo`, `--pid`,
`--pid-file` or `--lock-file`); `--jsonl` also needs an `event.kind` in `--where` or
`--clear-where`. `--once` keeps the watch active until its `--owner` confirms the notice with
`seen --through SEQ` (or `wait --seen-through SEQ`); printing it, a `wait` timeout or a restart
does not retire it. One state file reads one source, and `add` refuses a second one.

`lint --rules PATH` checks standalone rule files (`jsonl`, `log`, `git`, `process`) anywhere,
with no `.tillr` files: event kinds of a non-tillr source are not checked against tillr's.

## Pi

Start one background task running `wait --follow`, and register an output watch on
the marker in the same start call:

```text
command: tillr watch wait --state /path/to/watch.db --rules /path/to/rules --follow
watch:   {condition: "output", pattern: "WATCH_NOTICE", wake: true}
```

`--follow` never exits on its own. It prints one batch per new high-water mark of
shown notices and does not repeat a batch while it is unconfirmed. After a wake, read
the log, re-register the output watch, then confirm with `tillr watch seen`.

For a one-shot wait, start the task with `completionPolicy: "wake"` so its exit wakes
the session. Omit `--timeout`: the task blocks until a notice is pending.

```text
command:          tillr watch wait --state /path/to/watch.db --rules /path/to/rules
completionPolicy: "wake"
```

On wake, read the notices, then start the printed `re-arm:` command the same way. Do
not add `--timeout` to it: the `re-arm:` line never carries `--timeout`, so a watcher
stays indefinite across re-arms. Omitting `--timeout` blocks indefinitely. The flag
remains available for compatibility with bounded scripts and probes only; never use it
for a standing watcher.

## Claude Code

Start one persistent streaming watcher with `mcp__watchers__watcher_start` (never a raw Bash
`run_in_background` call) and no `--timeout`. It blocks until a notice is pending and stays
attached:

```text
mode:               line
restart_policy:     always
command:            tillr watch wait --state /path/to/watch.db --rules /path/to/rules --follow
```

Read each notice batch as it arrives. There is no re-arm step for this streaming watcher.
Omitting `--timeout` blocks indefinitely; use `--timeout` only for a bounded probe, and exit
`1` only comes from such a probe. On exit `2` through `5`, investigate before restarting.

## POSIX shell

```sh
cmd='tillr watch wait --state /path/to/watch.db --rules /path/to/rules'
while :; do
  out=$($cmd); code=$?
  case $code in
    0) printf '%s\n' "$out"                      # notices: hand them to a reader
       cmd=${out##*re-arm: } ;;                  # the last line is the next command
    1) : ;;                                      # bounded probe only: wait again
    *) printf 'watch failed with exit %s\n' "$code" >&2; exit "$code" ;;
  esac
done
```

The `re-arm:` line is the last line of the output, so `${out##*re-arm: }` keeps only
the command. Because the command is a shell word list, run it with `eval` only if you
trust the rules and paths it carries; the loop above splits it on whitespace and so
suits paths without spaces.
