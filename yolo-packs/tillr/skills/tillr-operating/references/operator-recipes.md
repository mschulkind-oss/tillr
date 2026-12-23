---
name: tillr-operating-operator-recipes
description: On-demand operator recipes for watcher delivery, Observatory hosting, and keeping a repository drain running.
---

# tillr operator recipes

These procedures are optional context for operating a live repository drain. For command
flags, trust each binary's current `--help` output.

## Foreground alert delivery

At session start, and after compaction or handoff, attach a foreground watcher for the
working tree the session is using. Find its absolute root with `git rev-parse
--show-toplevel`; use that root's `.tillr/state.db` (and optional `config/tillr/watch`
if present, which `tillr watch` infers automatically from `--store`), not a home-directory
or environment default. Check that the store file exists before starting. If it is
missing, print one line naming the missing path:

```text
tillr watch: not started, missing <absolute path>
```

Do not start the watcher if the store is missing; try again at the next start, compaction
or handoff. Shipped rules load automatically, and an optional `<root>/config/tillr/watch`
directory layers on top when present. Reuse a live session watcher rather than starting a
duplicate after compaction.

**Claude Code:** start one persistent watcher with `mcp__watchers__watcher_start` in streaming
`mode: "line"` with `restart_policy: "always"`, replacing `<root>` with the absolute working-tree
root (quote paths as shell words). Do not add `--timeout`: omitting it blocks indefinitely until a
notice arrives, so the watcher stays attached without a time limit. Never use a raw Bash
`run_in_background` call for this watcher:

```text
mode:               line
restart_policy:     always
command:            tillr watch wait --store '<root>/.tillr/state.db' --root '<root>' --owner operator-session --follow
```

The streaming watcher is one long-lived connection: read each labeled notice batch as it
arrives, and do not re-arm it. On exits `2` through `5`, investigate rather than blindly
restarting; the codes are in "Exit codes, once". The retired recipe was a `--timeout 110m`
background Bash call: it expired every two hours and left the session in empty wake loops.
Do not use it.

**Pi:** start one `background_task` with no timeout. Its command is
`tillr watch wait --store '<root>/.tillr/state.db' --root '<root>' --owner operator-session --follow`.
Register the initial one-shot output watch atomically in the start call:
`watch: {condition: "output", pattern: "TILLR_WATCH_NOTICE", wake: true}`.
After a wake:

1. Read the task logs with `action: "logs"` and `afterByte: 0` on the first read of a
   new task. Do not omit `afterByte`: the default tails the log and can skip the start
   of a notice. Page forward with each response's `nextByte` (the end offset in the
   displayed byte range) as the next `afterByte` until caught up. Save that offset for
   the next wake and retain any partial batch across pages and wakes.
2. Register the next output watch on the same task (`action: "watch"`,
   `condition: "output"`, `pattern: "TILLR_WATCH_NOTICE"`, `wake: true`). If the
   identical watch is refused during its one-second re-arm cooldown, retry
   registration after the cooldown; do not confirm until registration succeeds.
3. Confirm the highest `through_seq` whose full notice batch you read (ending at
   `re-arm:`), with `tillr watch seen --store '<root>/.tillr/state.db' --owner operator-session --through <seq>`.
   A marker alone is not a full batch. If the cursor is refused because it exceeds
   `shown_seq`, publication may still be finishing; try confirmation again on the next
   wake.

A pending marker repeats every minute, so a notice that arrived between reading and
re-registering still wakes the agent. If a task ends, investigate errors and attach
again; a new session needs a new task.

Printing is not confirmation, and confirmation is not alert acknowledgement. Delivery
only tells the foreground agent: do not execute the guidance or otherwise act on an alert
as part of delivery. Never finish a waiting turn without a watcher attached, except when
attachment is deferred because a required path is missing.

## Hosting the Observatory in a yolo jail

To expose the Observatory from inside a yolo jail, start `tillr-view serve` from the
installed `bin` directory (`just tillr-build`) or the pack launcher (`tillr-view` on `PATH`
under `~/.local/bin/tillr-view`, which exports `TILLR_LAUNCHER` so in-place restarts
resolve newly rolled binaries):

```sh
tillr-view serve --addr 0.0.0.0:4318 --store <path> --root <path> --policy <path> --write
```

- **Why `0.0.0.0:4318`:** A yolo jail uses bridged container networking, so `127.0.0.1`
  inside the jail is unreachable from the host. Binding `0.0.0.0:4318` listens on the
  container interface while `wsOriginAllowed` still accepts loopback browser `Origin`
  headers (`localhost` or `127.0.0.1` on any forwarded host port). `--write` delegates
  idea intake and item placement to `tillr-item` while keeping `tillr-view`'s own store
  handle read-only.
- **Publish the port in `yolo-jail.toml`:** Add the port mapping to the workspace
  `yolo-jail.toml` (`$YOLO_HOST_DIR/yolo-jail.toml` on the host, `/workspace/yolo-jail.toml`
  inside the jail):

  ```toml
  [machine]
  ports = [{ host = 4318, jail = 4318 }]
  ```

  When running multiple jails simultaneously, keep `jail = 4318` inside each jail and
  assign a distinct `host` port per jail (for example `4318`, `4319`, `4320`). On the host,
  run `yolo config apply` and `yolo stop`, then relaunch the jail so the port publish takes
  effect.
- **Verify reachability:** Inside the jail, confirm the API responds with
  `curl -sf http://127.0.0.1:4318/api/v1/snapshot`. From the host, open
  `http://localhost:<host-port>` (for example `http://localhost:4318`) in the browser.
- **Live updates and binary/UI rolls (no filesystem watcher):**
  - *Live store updates:* The browser subscribes to `GET /api/v1/ws`, which listens on the
    local notification socket (`tillr notify serve`) with `--fallback-poll` reconciliation
    (`15s` connected, `1s` disconnected) and reconnects automatically across restarts
    (while the `lanes` query keeps polling).
  - *Binary and UI rolls:* Per
    [the restart reference](../../../../../docs/reference/tillr-restart.md#why-its-this-way)
    (D-RT2, D-RT5), `tillr-view serve` has no filesystem watcher or hot reload. After a
    landing touching `roll.paths`, `roll.command` (`just tillr-roll --no-request`) installs
    updated binaries (with embedded front-end assets) and `tillr-drain loop` files a
    `drain.restart-request` for role `view` (after `drain` on schema upgrades).
    `tillr-view serve` polls every `250ms`, validates the candidate with `--check`, closes
    WebSocket connections, shuts down within `30s`, and replaces itself in place via
    `syscall.Exec`. For manual rolls or standalone restarts, run `just tillr-roll` or
    `tillr-view restart --store <path> --wait`.

## Keep the repository loop running

In this repository, `just tillr-keep` runs the **keeper**: the process that starts
an absent loop, waits for its exit, and starts it again. It does not authorize or
retry an item. It composes the repository's gate, land, and verdict adapters and
leaves the loop's after-merge check enabled. Learn its options from
`just tillr-keep --help`; additional loop options pass through after `--`.

The keeper runs in the foreground. On Linux it finds a loop by its own process
name, `tillr-drain` (including the pack's source-digest suffix), owned by the same
user and running in the same checkout. Its arguments must be the `loop` face for that
checkout: a `tillr-drain why`, `plan` or other face beside the loop is not the loop. The
keeper parses those arguments rather than searching them. More than one matching process
is a refusal,
not a reason to choose one. Start the loop in its repository checkout, not from
another directory with a different root named in its arguments.

After a loop runs for less than five minutes, the waits are 60 seconds, 120,
240, and so on, capped at thirty minutes. A run of at least five minutes resets
the wait to 60 seconds. For an adopted loop, time is measured from adoption.
The wait and each start are printed; startup errors stop the keeper explicitly.
The keeper's per-checkout lock prevents two keepers from starting duplicate loops.

`just tillr-keep --stop` stops only the keeper; the loop stays running. Ctrl-C
on the keeper does the same. Stopping the loop itself is a separate operator
action: stop the keeper first if the loop must stay stopped.

Use ordinary Git on the repository while the loop runs. That covers commits, pulls,
branches, tags, stashes, fetches, `git worktree add` and `remove`, fork exports, and
hand-written pins. None of it convicts a run. A run's boundary check convicts only what it
can attribute to the run: a write into another lane's worktree, or the run's own lane
worktree going away. Every other movement it sees is recorded as an observation on the
run's `boundary.check`. Leave the lane root's own worktrees alone, because they belong to
the loop.

A lane whose own state refuses staging, such as a change nobody landed or a branch another
worktree holds, leaves rotation for the session. A lane commit that a run pin keeps, or that a
recorded landing names, is not refused. Staging resets that lane and records
`drain.lane-copy-cleared`. The loop records it once and offers the
item the next lane. `tillr view waiting` shows it as `lane:<id>` with its remedy. Reset such
a lane only as the tillr-drain README's "Resetting a lane" describes.

An idle lane also stays out of rotation with `lane-run-children-live` while an ended
run's processes carry its run/store markers and have working directories inside the
lane. Its waiting row names the process ids and a `kill` command; wait for them to exit
or end them deliberately. The loop checks this on every pass and restores rotation
once none remain. A marked process outside the lane does not hold it. `run exec` ends
the worker's remaining process group on normal exit too, but children that created
another group can survive and are covered by this lane hold. If marked processes
survive when an ended run is settled or examined, the loop retains that lane and holds
only that run's item with `run-processes-live` (listing the surviving processes) so the
rest of the loop keeps running; end those processes and run `tillr drain clear-fault`.
