---
name: tillr-operating
description: Compose the eight `tillr*` binaries across the seven-step loop — plan, stage, run, judge, land, verify, audit — in a repository that has a tillr store. Covers the order, the one command per step, and which exit code means what; every face's flags are learned from the binary, not from this skill.
---

# Operating the tillr loop

> [!NOTE]
> **Operating boundaries (verified 2026-11-19).**
> 1. **Pack launchers vs live source:** the `tillr*` binaries on `PATH` run the rendered pack copy under `~/.local/share/tillr/<module>/`, whereas this repository's daemon runs from `just tillr-build`. Edits under `tools/tillr*` reach pack launchers only after `just pack-sync` and `yolo host apply --assert`.
> 2. **Supported seam:** external callers compose `tillr` through processes, exit codes, explicit `--store` paths, and versioned JSON records (`record_version: 1`). Go packages, SQLite tables, and `.tillr/loop` layout are internal and move continuously.

`tillr` is eight binaries that act on one store. `tillr` is the umbrella dispatcher; the
seven `tillr-<noun>` binaries are the tools it dispatches to, and each also runs on its
own. **Learn a face's flags from the binary**: a face invoked without its required flags
names them in its refusal, and the flags are the tool's own. The foreground watcher
procedure below spells out its launch flags so it can attach to the right repository.

Every face takes the store it acts on, and a face invoked without one says so.
`tillr store init` creates a store with every module's tables and binds its charter
(`git-landing` by default, or a custom charter file for workflows that finish through a hook
without Git landing; `tillr store definition` inspects it). Nothing here initializes a
repository on your behalf, and no binary does it implicitly.

**Two-doors intake standard (Principle Zero):**
- **Quick/tactical work** (bug fixes, test flakes, small doc/config chores, single-scope
  operational repairs) uses `tillr item request` (`classify -> build`, no extra design turn).
- **Features, new capabilities, UX/subsystem additions, and multi-part work** must enter the
  roadmap/milestone-backed path (`tillr item idea` -> roadmap milestone + design/plan doc so
  clearing `.tillr/state.db` and re-running `tillr item sync` recovers active implementation
  work and its `items.roadmap_milestone`). Misfiled feature or multi-package requests are
  automatically detected and promoted by the Principle-Zero gator onto the roadmap-backed
  design path.

`tillr drain loop` is a daemon by default: it keeps running when nothing is
dispatchable, waiting for a new item, a changed hold, or a trunk move. Its waiting
line names the held count and the first five items with their reasons, then stays
quiet until something changes. SIGINT or SIGTERM stops it with exit code 0 and a
final line saying it was stopped by the operator. The runs are left alone on a
signal, a fault, or any other ordinary exit. A restarted loop settles and judges
those runs once, including ones that finished while it was absent.

New lanes normally start at the last proved trunk commit, selected by the
repository's `lane_base` gate setting. A `trunk-unproved` hold means a finished
blocker's landing still needs proof from the heavy runner, not more work from
the blocker. A lane whose item's block is newer than that commit starts at the
oldest trunk commit carrying the block instead, and a worker's `blocked` report
from a base that lacked what made its item ready is restaged by the loop, never
sent to the owner. The `tip` setting opts out; a trunk fixer always starts at the tip.
With no proved pointer yet, the loop uses the tip and says so once. The
[lane-base contract](../../../../tools/tillr-drain/README.md#the-commit-a-new-lane-starts-from)
explains recorded bases and safe reuse of idle lanes.

An item may ask for an independent review with `judge="agent"` in its directive, and a
workflow may declare a read-only evaluator node in `exit.evaluator_slot` (such as
`planned-build@v1`, which runs `plan`, `work`, and `verify` by default on build work;
naming `single-worker@v1` skips planning and that evaluator when one worker run is enough).
The selected evaluator needs a mapped seat and can judge only criteria whose stored
claim class appears in its `judge_classes`. The shipped `verify` and compatibility
`review` steps list only `verification-only`; `owner-only` stays with the owner.
The judge's authority is part of the selected workflow, so there is no renewal
command or timer. The read-only judge runs after the common deny-list check and before the
gate; the judge reads the diff and changed paths to check scope; only a successful landing records the checked agent verdicts, without the mechanical
verdict program. A workflow evaluator's `not-done` is a `verify-not-done` refusal (for both
document items and filed requests): the loop pins the candidate commit the verifier read and
dispatches the build step (`work` on the `build` seat, inserting `work` before the evaluator
when `plan` expanded `work` into pieces) on that candidate commit with the verifier's
`not-done` findings word for word (resuming the builder's session when available on the
original lane, or staging a fresh builder on that candidate commit on any available lane,
including fork checkouts). The `plan` step runs again only when (a) a verifier's `not-done`
reason begins with `plan-wrong:` (any case) because the plan itself was wrong, or (b) the
builder reports it cannot meet the findings within the plan (`RESULT: blocked` with
`OBSTACLE: definition` and `EVIDENCE: plan-wrong: <reason>`, or a report line beginning
`PLAN-WRONG:`), recorded as `plan-wrong` (the rule is in
[`planned-build@v1.json`](../../../../config/tillr/workflows/planned-build@v1.json)'s verify
prompt). An opted-in item judge instead holds a document item's `not-done` as `eval-failed`,
whereas on a filed request (`tillr item request`), an ordinary judge's `not-done` returns all
`not-done` findings to the builder's same session with no operator hold. `judge-unreadable` and `eval-failed`
are holds, not criterion verdicts. The
[opted-in judge contract](../../../../tools/tillr-drain/README.md#opted-in-judgment-before-the-gate)
explains the retained file, failure reasons, and candidate restoration.

Repository settings in `.tillr.toml` can also reserve `[lanes] express` slots outside the
ordinary worker cap (`express-1`, `express-2`, and so on) so saved ideas, CLI requests
(unless filed ordinary), and express-marked blocks do not wait behind background builds.

Use the stop face for an explicit operator request:

```sh
tillr drain stop --root <repository>
tillr drain stop --root <repository> --end-runs
```

To move a running loop onto the binary now on disk, file a restart request. It is a
store fact, so it also works while no loop runs: the next loop answers it.

```sh
tillr drain restart --root <repository> --wait
tillr view restart --store <store> --wait
```

The loop reads the request at the top of a pass, starts no work in that pass, checks
the new binary with `--check`, and replaces itself with the same process id and arguments
without signaling workers. On its next pass, the new loop requests a turn-gap pause (with
no kill timeout) for live workers started on an older recorded build whose adapter declares
`stops-at-gap`, so they continue on the new build as the same attempt; workers whose
adapter cannot stop at a gap finish under the build they started with.
The answer is `restarted`, `already-current`, `refused` (the old loop keeps running)
or `superseded`. Nothing restarts without a request.

Without `--end-runs`, stop ends supervision only: it cancels in-flight gate and
trunk-proof checks without waiting for them to finish, leaves worker runs alone,
and leaves unjudged candidates and proofs for the next loop to resume. With it, the drain records the
interruption before sending SIGTERM to each in-flight run face. It does not ask the
runs to pause, so those items start over on their own backend without spending a
retry. Repeated stops need no authorization.

An infrastructure failure holds the item on the backend that failed. Read the
run and cause in `tillr drain why` or `tillr view waiting`, repair the backend,
then record a successful `tillr drain probe-backend --store .tillr/state.db --backend <name>`
(which derives the adapter's `--probe` smoke check from the active policy, or accepts an
explicit `-- <command>`). If the same failure
recurs, `infrastructure-repeat` names both runs. Reopening the backend does not
clear that item hold; repair the cause before using `tillr drain clear-fault`.

When `tillr-drain` probes a closed backend and the probe fails (after any bounded
transient backoff), the `drain-backend-closed` alert routes by self-repair
reachability and failure class:

- **Blocked self-repair (`operator-session` immediate bypass):** If the closed backend
  hosts `triage` or any seat required to land a repair (`plan`, `build`, `review`,
  `verify`), `tillr-drain` bypasses quiet settlement and escalates immediately to
  `operator-session` naming `blocked_repair_seats` (while still linking any filed
  repair item).
- **Reachable self-repair:** An in-repository adapter or configuration defect settles
  inside `tillr` via one deduplicated express repair item whose landing changes
  `inputs_digest` and triggers re-probing; host/process faults and
  `falsified-by-repeat` probes escalate to `operator-session`; credential, billing,
  subscription, or policy-switch failures escalate to `owner` with explicit options
  and zero automatic model fallback.
- **Handling the failed-probe escalation packet:** Every upward escalation carries the
  closed backend, route, `affected_seats`, `held_items`, `closing_run_id` and
  `closing_cause`, probe trigger/digest/exit code/duration/redacted summary/`probe_evidence_path`,
  `triage_run_id`, `linked_item_id`, `blocked_repair_seats`, and `action_needed` or
  `owner_question`. Inspect `probe_evidence_path` and `closing_run_id`, resolve the
  reported fault (or put the `owner_question` options to the owner) without moving
  seats to another model, and reopen with `tillr drain probe-backend --store .tillr/state.db --backend <name>`.

After a jail relaunch, a starting loop recovers dead runs (including resumed runs) on
its own: a run whose loop ended its session (or left its presence file unheld) and whose
`run.record.json` and `run.stderr` no process holds open for writing is ended as
interrupted, has its work preserved under `refs/tillr/preserved/<run-id>`, returns its
lane to rotation, and has its item offered again in the starting loop's first pass, with
no operator action. `tillr-view` applies the same evidence and stops showing those runs
as live even before a replacement loop runs. The tillr-drain README describes the
evidence.

Stop acts on what its own process domain can see and says what it left alone on
stderr, one `loop: stop left alone: ...` line each: a session in another process
domain (stale heartbeat: treated as dead; current heartbeat: a live loop to stop
there), a session whose loop process is gone, and a run owned by another domain. Its
exit code: 0 when a loop was stopped, or with `--end-runs` when the runs were ended
(it prints "in-flight runs were ended" only then); 4 when a live loop in another
process domain was left running, after the local loops were stopped and, with
`--end-runs`, the local runs ended; 2 when no live loop is registered and `--end-runs`
was not given. With `--end-runs`, a worker whose run face has died is ended too. Stop the keeper first if supervision must stay stopped.

A caller that needs a finite
drain instead of a waiting service should learn the exit option from `loop --help`.
Waiting needs no option.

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

**Claude Code:** start a background Bash tool call with the following command, replacing
`<root>` with the absolute working-tree root (quote paths as shell words):

```text
command:            tillr watch wait --store '<root>/.tillr/state.db' --root '<root>' --owner operator-session --timeout 110m
run_in_background:  true
timeout:            7200000
```

An exit wakes the agent. On exit `0`, read the labeled notices and the recorded-data
bundles, then start another background Bash call with the printed `re-arm:` command,
including its `--seen-through` confirmation, and the same harness timeout. On quiet
exit `1` (the timeout elapsed with nothing pending), re-arm with the printed command and
the same harness timeout. Re-arm before long work. On exit `2` through `5`, investigate
rather than blindly re-arming; the codes are in "Exit codes, once".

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

## Change an item's place without changing its work

A [place](../../../../docs/reference/observatory-actions.md#queue-order-and-places)
is an item's position in the full order, counted from 1. Read faces show places,
not stored ordering keys. Parked and finished items have no place. Filters keep
true places, including gaps.

Use `tillr item place` to move an existing item; learn its destinations from the
binary. It preserves state, workflow, criteria, dependency edges, fence and runs.
Sync never changes a nonempty key. It fills empty keys after the last keyed item,
in item id order, in its own transaction; readers count the same order before
that sync. New items and items leaving a parked section enter at the end unless
they already have a key. Opening or migrating a store never supplies a key.
Existing item records still accept `rank` through apply and fixture seeding.

## Declare document-fed work before building it

In a store fed by documents, an item needs a document block before it is built.
This is a prerequisite of the repository landing workflow, not a queue rule.
The [drain’s prerequisite reference](../../../../tools/tillr-drain/README.md#document-fed-workflow-prerequisite)
defines the comparison, the one-document triage run on the design seat, and the
three outcomes: a ready declaration, a declaration with an owner question, or a
duplicate/finished report waiting on the owner. Stores with no declared item
continue to route items to their own seats.

## Update a running drain

Start the drain and observatory from the `just tillr-build` bin directory.
After a tillr landing the loop runs `just tillr-roll --no-request`, then requests restarts; under after-merge proof, the proof runner owns the suites.
An in-place drain restart leaves live workers on their original leases and dispatches new work on free lanes. A refused restart leaves the old loop running.
After a manual commit, run `just tillr-roll` (in-place) or `just tillr-restart` (rebuild HEAD, restart keeper and loop).
Pack launchers use a separate install: run `yolo host apply --assert` before requesting a restart.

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
    [the restart reference](../../../../docs/reference/tillr-restart.md#why-its-this-way)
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

## Exit codes, once

Every binary answers with the same contract, so a caller reads a decision rather than a
failure:

| Code | Meaning |
| :--- | :--- |
| `0` | completed; where the face decides, the decision is positive |
| `1` | completed with a negative decision — the record says why |
| `2` | usage error, or a malformed/unsupported input record; nothing ran |
| `3` | store, schema or record version incompatible, or the store stayed locked past the bound |
| `4` | an external dependency prevented a decision (distinct from a failed check) |
| `5` | a bug, not an outcome; any write transaction was rolled back |
| `6` | gate only: `stalled`, no verdict about the candidate |

`1` and `4` are the pair that matters unattended: `1` is a verdict about the candidate,
`4` is the tool saying it could not judge. Retrying a `1` is not a fix.

## Standalone on an explicit store

A program that is not the drain can use tillr on a store of its own. Every face takes
`--store`, and a plain command runs as a leased run with an end cause on a store the drain
never opened. Nothing here needs a Git checkout, a drain or a keeper. This recipe runs as
written in a directory outside any checkout, and the `tillr-docs-check` documentation check
runs it on a fresh store.

```sh
mkdir -p consumer
STORE="$PWD/consumer/state.db"
LANES="$PWD/consumer/lanes"
NOW=$(date -u +%Y-%m-%dT%H:%M:%SZ)

cat > consumer/charter.json <<JSON
{"definition":"standalone","version":1,"states":["not-started","blocked","in-queue","done","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["done","closed"],"transitions":[{"from":"not-started","to":"in-queue"},{"from":"in-queue","to":"done"}],"prerequisites":[],"completes":"hook","retention":"keep","brief_template":"","hooks":{"argv":["/bin/true"],"names":["complete-item"]}}
JSON
tillr store init --store "$STORE" --definition consumer/charter.json

cat > consumer/item.json <<JSON
{"record_version":1,"kind":"item.record","id":"consumer-item-1","producer":{"system":"tillr","utility":"item","version":"0.1.0"},"created_at":"$NOW","payload":{"item_id":"item-1","title":"Run a nightly check","body_ref":"briefs/item-1.md","state":"not-started","criteria":[{"criterion_id":"c1","text":"The check exits 0","state":"open"}],"blocked_by":[]}}
JSON
tillr item apply --store "$STORE" --input consumer/item.json --now "$NOW"

cat > consumer/request.json <<JSON
{"record_version":1,"kind":"run.request","id":"consumer-request-1","producer":{"system":"tillr","utility":"run","version":"0.1.0"},"created_at":"$NOW","payload":{"run_id":"run-1","item_id":"item-1","lane_id":"","backend":"command","command":["/bin/true"],"working_dir":".","timeout_ms":60000,"env_refs":[]}}
JSON
tillr run exec --store "$STORE" --lane-root "$LANES" --input consumer/request.json

tillr item show --store "$STORE" --item item-1
tillr run status --store "$STORE" --run run-1
tillr view status --store "$STORE" --item item-1
tillr view events --store "$STORE" --since 0
```

The `item.record` and `run.request` are versioned JSON records whose `producer.system` is
`tillr`. `--lane-root` names a directory the run's lane lives under; keep it outside every
checkout. `tillr run exec` exits with the command's own exit code and records `exited`, the
`normal-exit` end cause and `spend_status` `not-applicable`, because a plain command has no
model spend ([the plain-command path](../../../../tools/tillr-run/README.md#running-a-plain-command)).
`tillr view events --since` reads the events after a cursor, so a caller keeps the last
`seq` it saw and passes it next time.

**One store has one dispatcher.** Either the caller or `tillr-drain` starts runs on a
store, never both. The drain holds an item whose run it did not dispatch as
`run-link-missing`, so a store a caller drives with `tillr run exec` must not also be given
to a drain or a keeper unless the drain is the sole dispatcher. The hold's recovery is under
[Recovery](#recovery).

## 1. Plan — preview dispatchable work
`tillr drain why` and `tillr drain plan`

`tillr drain why` asks the planner why each unlanded item is in its current place, naming
its hold reason, mover, and landed-item costs. `tillr drain plan` reads a pass input record
and writes the resulting `drain.decision` records without mutating the store (answering `0`
even when zero items are dispatchable; `tillr drain once` records and dispatches one pass).
`tillr drain policy` and `tillr drain workflow` validate and print the effective backend
policy and workflow definitions. `tillr drain method` (`list`, `record`, `promote`, and
`retire`) inspects, records, promotes to `[working_methods] file`, and retires recorded
working methods; `tillr view status` and Observatory surface `unshared_working_methods`
alongside `candidate` and `suspect` counts. Flagless `[working_methods]` defaults
activate landed worker notes immediately in the store (`worker_activation = "active"`),
include active path-overlapping and repository-wide methods in cold briefs up to `2 KiB`
(`brief_scope = "all"`), and on a repeat `OBSTACLE: tooling` from an informed worker
demote unpromoted store notes to `suspect` immediately while keeping tracked notes
`active` with a contested warning until updated or retired (`failure_demotion = "suspect"`).

## 2. Stage — sync documents or file store-declared work
`tillr item sync` and `tillr item request`

The item state a pass will act on, read from the item blocks in the repository's tracked
documents: sync is how a document-declared item enters a store, and `tillr drain loop` runs
it before its first plan and whenever the trunk moves. A second run over unchanged documents
writes nothing. `1` names a block with a finding, and every other document was still
written (`tillr item reconcile` reports tracked documents that still owe queue work). To
validate a companion `*-plan.md` against its parent design without opening `.tillr/state.db`,
run `tillr item sync --check-plan <plan.md> [--root .] [--json]`, which exits `0` on valid
`DECIDED` or `SKETCH` plans and non-zero with structured `plan-has-question` or
`plan-task-invalid` findings otherwise.

For work that needs no Markdown block, `tillr item request` files an item straight from
standard input with a title and optional dependencies. The retired `--path` flag is ignored
with a notice. A request enters the express
pool by default unless marked ordinary, carries four fixed criteria plus optional additions,
and refuses any candidate diff that touches item blocks. `tillr item dep` adds or removes
dependencies on an existing item without rewriting the rest of its record or changing its
place in the queue. `tillr item idea` saves an owner idea,
`tillr item doc-triage` files a one-document reconciliation run, `tillr item stamp-audit`
writes or clears in-doc `design-audit` frontmatter stamps for open-question backfill and
forced re-audits, and `tillr item` also
provides `apply`, `list`, `show`, `order`, `state`, `close`, `reopen`, `edit`, `decision`, `mail`,
`verdict` and `judge`.

Open (non-terminal) items can be updated in place with full audit history via
`tillr item edit --item <id> --store <path> --by <who> [--reason <text>] ...` (or `--batch <file|->`
for JSON/JSONL batches). Changes to `request_words`, `task`, or non-standard `criteria` increment
`edit_revision` and reset criterion verdicts; `tillr item show` projects `edit_revision` and
`edit_history` newest-first.

For design-seat amendments without editing the saved words directly, `tillr item amend-call <id> --flaw <F1..F7> --evidence <text> --store <path>`
records an operator's call for an amendment (flaws are listed in `config/tillr/request-flaws.json`);
the design seat answers it, the saved words stay byte for byte, and `tillr item show` lists each
`amendment` (newest first, with replaced criteria's old and new text) and every `rewrite_call`.
A deferred follow-up closed without an owner release surfaces as needing the owner until
`tillr item release-deferred <followup-id> --owner-words <dated-verbatim-quote> --store <path>`
records the owner's release.

Worker-surfaced outside-work reports (`item_followups`) are inspected and settled with
`tillr item outside-work`:
- `tillr item outside-work list --store <path> [--pending] [--mode continue|block]` lists
  worker-surfaced reports (`--pending` shows `pending-triage` and legacy `held-at-limit`
  reports awaiting post-completion `SeatTriage` batching or manual settlement; `--held`
  is kept as a compatibility alias).
- `tillr item outside-work file <followup_link_id> --store <path> --by <who>` promotes a
  `pending-triage`, `held-at-limit`, or `dismissed` report, coalescing sibling pending
  duplicates and re-pointing any owner-parked `mode = "block"` waiters.
- `tillr item outside-work dismiss <followup_link_id> --store <path> --by <who> --reason <text>`
  reversibly marks a `pending-triage` or `held-at-limit` report as `dismissed`.
- `tillr item show` projects outbound `followups`, inbound `followup_origins`, and `unblocks`.

### Relay owner comments and question rulings

**Standing rule:** When the owner comments on a design or planning document or rules on an
open question in a session, relay the owner's exact words within seconds using
`tillr item comment` (`--doc`, `--question` or `--anchor`, `--body`, `--batch <file-or-stdin>`,
`--wait`, and `show`). **Never** scout the repository first, **never** edit the design
document from the operator session, and **never** use `tillr item request` for owner
comments or question rulings (`tillr item request` refuses `--question` and directs callers
to `tillr item comment`).

For delivered Vantage review threads, `tillr item comments take` reads one document's
pending review threads from Vantage and prints the new item id, or nothing when none is
pending. The loop runs comment batches on the design seat at a fixed
[document desk](../../../../docs/reference/tillr-designer-sessions.md#the-desk), reusing its last
recorded designer rather than a numbered lane's unrelated session. A desk has a worktree
only during its run. Session selection follows the ordered
[dispatch table](../../../../docs/reference/tillr-designer-sessions.md#choosing-at-dispatch):
warm sessions resume unchanged; expired ones over 40,000 tokens compact only when the adapter
provides that step. The compaction receipt records reported cost against the comment item.
A resume that fails before any model response is dispatched once more to a new session,
with the old transcript named in its brief. Deleted or done-role documents lose their rows,
not their transcripts. The drain performs zero runtime Vantage HTTP calls (no automatic
polling, pre-claim HTTP check, or post-delivery HTTP confirmation).

A committed revision delivers replies after its recorded landing and after the served
checkout matches it (writing `.vantage/inbox/<item_id>.jsonl` through `ReviewAdapter`). An
answer-only run records `answered`, skips gate and landing, delivers its replies, and
closes the item. Delivery waiting on an owner's edit remains in the store for a later pass.

To file fork work, use `tillr item request`. Name the fork and the change in the words
on standard input and supply `--title`. The ignored `--path` flag does not select a
fork; do not name a lane checkout path. Planning records the delivery target. For
mixed delivery, the fork lands before the repository part starts. Staging materializes
the dispatched lane's checkout from the delivered patch tip. The worker commits there
only and never edits the shared cache. The fork gate builds a clean copy of that exact
head, and only then does the lander move the fork's patch branch to the built head, write
its landed marker, and refresh the shared cache's `main`. Items for the same fork are serialized.
An unsuccessful fork run's pins and preserved edits live inside its lane fork checkout.
Before releasing that checkout, the drain saves the work, clears any rebase, and restores
`main` to the delivered tip. Do not reset the checkout yourself to recover a run's edits.

## 3. Run — execute a candidate in an isolated lane
`tillr run exec`

`tillr run pause` requests a pause without judging or retrying the attempt.
`tillr run exec` with resume continues that run in the same lane; the adapter declaration
determines whether it reopens the session or starts a fresh one with the prior
transcript and worktree named in its first prompt. The drain continues a paused
run on its next settlement pass and judges only its completed candidate.

When the installed `pi` binary advertises `parked-tool-calls`, the drain runs workers in
`call-suspends` mode with the `land` and `obstacle` extension tools: `land` verifies a clean
worktree ahead of `base_sha` and suspends the tool call, `obstacle` validates structured
blocker fields and suspends, and a gate, land, or revert refusal reopens that session
without a new prompt to deliver the refusal as the suspended call's result. Where
`parked-tool-calls` is absent, workers end with `RESULT:` text footers. A Claude-backed
worker has the same one-call ending when the installed `claude` supports deferred-tool
resume: it calls `mcp__tillr__land` or `mcp__tillr__obstacle`, the session ends with the
call open, and the gate's answer, with the same text pi receives, comes back as that call's
result on a promptless `--resume`. An older `claude`, or one run with
`CLAUDE_CODE_DISABLE_DEFERRED_TOOL_RESUME` set, ends with the `RESULT:` footer.
A Pi turn with no text or tool call supplies no report, even after exit zero. The drain
preserves the work and restarts the workflow node through its missing-report route.

When `pi` recovers from a loop in-run (`loop_detected` with `action: "recovered"`), the
runner records `loop_recovery` (count, shape, tokens before and after) on the run and
`tillr view running` displays it without ending the run. If `pi` still ends a worker for
a loop (`repeating-call` after in-run recovery, `action: "ended"`), the drain pins
uncommitted work, never resumes the looping session, skips a fresh restart on the same
backend and goes straight to the seat's next backend with a brief note naming the
repeated call, and holds the item as `repeating-call` (with the operator as mover) only
when no other backend remains; an older `pi` without `action` still retries fresh once
before failing over. A
settled harness that lingers past its idle grace is ended as `settled-idle`. Seat policies
route across Copilot, Bedrock, and headless Claude backends, reloading on change without a
loop restart (`tillr drain probe-backend` checks availability).

One candidate, one lane, one record of what the run cost (`tillr-trace` records the
commands a run executes, and `tillr run copied-usage` / `tillr run mark-copied-usage` audit
historical copied usage). `tillr run lanes`, `tillr run status` and `tillr run release`
inspect and clean up the lanes a pass left behind; a lane released is not a candidate
retried.

### Worker verification in this repository

While working on Go code, use a targeted `-run` for the behavior being changed, and leave
the whole suite to the gate: it runs every suite the change selects once at landing, with
priority on the test slots, and a failure comes back naming the test. In the drain module, drop `-count=1` for the working
loop: the tests declare the sibling sources as inputs Go's result cache can see, so a
sibling change reruns tests and an unchanged tree still caches. The drain README explains
the mechanism and names the permanent cache regression check. A worker runs tests, not
the landing gate (`just done`); the gate owns its landing lock.

The gate runs a whole suite through the repository's runner, on the modules the
gate runs through it; a worker uses it only when no selection covers a change.
The runner always executes tests fresh; Go's test result cache does not apply.
It builds each package's test binary once and runs up to six independent test
processes per package, balancing recorded durations. Tests without a duration are
spread across shards using the mean recorded cost (or a unit cost when none is
recorded); no duration entry is required to run a test. Each process has its own
scratch directory and git global configuration file. A shard has a 480-second
limit without top-level test starts or completions, including during test setup;
ordinary output does not reset it. On timeout the runner kills its process group,
reports the package, shard, active and unfinished tests, and preserves partial
`--events`. For a genuinely longer test, set `--shard-timeout SECONDS`; `--timeout`
separately controls Go's own test deadline.

```bash
go run -C tools/tillr-gate . shards tools/tillr-drain -k 6 --scratch "$TMPDIR"
```

Never run `go test ./...` on a whole suite directly: several lanes doing so at once
overloaded the machine and hit Go's ten-minute timeout.

Replace the module path for another tillr module and point `--scratch` at the run's
scratch directory. On each iteration, run the narrowest test selection (the specific
package and targeted `-run` pattern) that covers your change rather than a whole module
suite:

```bash
cd tools/tillr-drain && go test ./drain -run '^TestName$'
```

Before committing, run the full suite once for the modules the change reaches. Workers
never run `just done`: the landing gate owns that check. In another repository,
use that repository's documented test command, not this repository-specific runner.

## 4. Judge — evaluate the candidate against the gate
`tillr gate run`

A working check keeps its own verdict past its measured target. The gate samples
output and process-group CPU every second; sixty samples with neither is `stalled`,
not pass, fail or a harness error. The first stall retains the candidate as
`gate-stall-rerun`, waiting for fewer gates in flight, or none other, then gates
the same head without another worker or charged attempt. A second stall on the
same head tree holds it as `gate-stalled`, naming both observations. Diagnose it
and use `tillr drain clear-fault`. `gate-harness-error` remains a program that
could not start or crashed. If group CPU cannot be read, `watchdog unavailable`
is reported and no stall is declared.

The landing gate runs the change checks and every fast whole-tree declaration
(`tillr-gate checks` and `tools/gate/checks/`; `tillr-gate change`, `tillr-gate plan`, and
`tillr-gate shadow` run without a store). `just done` runs those fast tree declarations
from the last verified commit through HEAD. Under `after-merge` landing, a background heavy
runner proves the full declaration and legacy suites on a detached trunk checkout, advancing
`refs/tillr/green` (and pushing proved commits when `[push] what = "after-post-gate"`, or pushing after every landing when `[push] what = "after-land"`). With
`auto_revert` enabled, a red heavy check bisects the culprit landing, gates and lands its
inverse (`revert-main-<sha12>`), withdraws the item's verdicts, returns the item to
`in-queue`, and hands the failure back to its worker before filing a deduplicated trunk
fixer when automatic revert is not possible. Legacy rolling watermarks remain only on the
`before-merge` compatibility path.

While a trunk check is red and a fixer is open, non-fixer items still dispatch with a
trunk-state notice in their brief and no landing cap (per
[`OQ-GP7`](../../../../docs/design/tillr-graph-is-the-path.md#OQ-GP7)). When a candidate
fails only checks already red on its base and the trunk tip, the loop compares its changed
paths against each red check's declared `reads`: if they do not intersect, the verdict
promotes to `pass-inherited` and the candidate lands; if they intersect, the candidate is
acquitted without charge (`trunk-already-red`) and blocked behind the fixer (`trunk-broken`
in waiting views). Once the fixer lands and the selected lane base contains the repair — or once the fixer is
closed, or a proof at or past the red commit passes the named checks — the next pass clears
the waiter and starts a fresh run from the repaired trunk without an authorized retry. A check green on the base, or a failure of the candidate's own, keeps the
ordinary refusal.

The verdict about the candidate.

## 5. Land — squash the passing candidate onto the trunk
`tillr land pass`

The trunk moves only through this step (`tillr land one` gates and lands a branch in one
call; non-landing charters skip `tillr-land` and finish through their `complete-item`
hook). One landing is one stateless squashed commit for ordinary repository work; a fork
delivery keeps the built fork head and refreshes its shared cache instead. A refused
landing returns to the worker session with the lander's answer, uncounted
(`returned-with-evidence`), except `already-on-trunk` (`resolved-elsewhere`) and boundary or
author holds waiting on the operator. A land that conflicts — `squash-conflict`, because another
landing moved the trunk first, or because the squashed tree does not build (its paths are then `go build` or `go vet` entries naming a module) — is not a refusal: the loop stages a conflict-fix run for
the same candidate, carrying the conflicting paths and the three-way markers in its brief,
and judges that run like any other change. Conflicts are not counted: each one goes back
to the worker with its paths on the latest trunk. The second conflict with the same paths
and the same hunks within the current retry cycle (since the item's latest `tillr drain
retry`) discards the candidate, resets the lane to the current trunk and starts a fresh
attempt of the item's workflow from its first stage, whose brief says the earlier attempt
conflicted twice and names the paths. Only if that fresh attempt conflicts at landing does the
item park for the operator (`conflict-owner`), whether or not the paths or hunks changed.
`conflict-exhausted` is history: an item parked under it is returned at
the next loop start. If repair staging
fails, the affected item holds as `conflict-repair-staging-failed` without stopping
siblings. Its original candidate and conflict evidence remain retained across restarts.
Use the waiting view's cause to correct the item, backend policy, brief template, or
build; the next pass retries the retained repair only when those inputs change.
Queue rank, timestamps, and advancing trunk do not authorize that retry.

The owner's uncommitted edits in the main checkout do not delay a landing: the lander
carries them across as `git pull --autostash` does, leaves untouched paths alone, and keeps
a recovery copy under `refs/tillr/owner-recovery/` while it works. The only pause the owner's
tree causes is a predicted conflict (or a merge, rebase or cherry-pick in progress), held as
`trunk-path-dirty` with the conflicting paths; the advice is to commit, restore, or change
the edit, and the landing proceeds as soon as it no longer conflicts. A landing fault names a
path and a `refs/tillr/owner-recovery/` ref that holds bytes the owner saved.

## 6. Verify — check store and invariant integrity
`tillr store check`

Whether the store still satisfies its own invariants (`tillr store inventory` summarizes its
contents read-only, and `tillr store recover` repairs an interrupted writer). Run
`tillr store check` after a pass and before trusting anything `tillr view` says. Its
report's `log` says how large the write-ahead log (SQLite's `state.db-wal`) has grown.

The store's recent work lives in `state.db-wal`, not in `state.db`: never copy, hash or
hand over `state.db` alone. To make that one file current, run `tillr store checkpoint`
with no drain loop running (it refuses while one runs, because the loop checkpoints on
its own). A log file left large by a long run without a loop shrinks only with
`tillr store checkpoint --truncate`, which refuses while any other process has the store
open. Otherwise copy through SQLite (`.backup` or `VACUUM INTO` on a read-only
connection). The supported ways are listed in tillr-store's README, under "Backing up or
copying the store".

## 7. Audit — inspect recorded status and events
`tillr view events`

The record of what happened (`tillr store events` exports raw event envelopes by cursor),
alongside `tillr view status` for current board and green-proof state, `tillr view waiting`
for held items and lanes, `tillr view passes` for per-pass decisions and timings,
`tillr view lanes` and `tillr view running` for active work and leases, `tillr view run` for one run's wall-time split
(`model_ms`, `tool_ms`, `tool_active_ms`, and unioned `slot_wait_ms` from
`slot-waits.jsonl`) and chronological drain scheduling decisions (`schedule`), `tillr view trace`
and `tillr view perf-log` for run spans and observatory latency logs, and `tillr view serve`
for the read-only web observatory (where `/run/<id>` renders the same wall-time split,
`slot_wait` spans, and interleaved time-order stream). Where an event was never recorded, the absence is the
finding — never reconstruct history from memory.

For a scheduled check-in, run `tillr view alarms --store <store>`. Exit 0 means no active
alarms; exit 1 means at least one, and the output names the cause, affected items and
lanes, and what clears it. Other exit codes mean the check could not answer. Fix an
infrastructure failure before recording a probe; for quota, check the reported reset or
repair the quota reading. An unavailable judge clears with its backend. Do not route work
elsewhere to hide an alarm.

## Recovery

Use `tillr drain acquit` when a run's recorded fault was not its doing. It closes
that conviction with the operator's explanation, keeps the evidence, and makes
the retained candidate eligible for examination again. A run with no conviction
is refused; acquittal does not erase a failing gate verdict. For external Git
movements that pause landings until the owner confirms them, use
`tillr drain accept-rewrite` or `tillr drain acknowledge-patch-move`;
`tillr drain sweep-refs` prunes retired run refs.

Acknowledging a patch move clears the hold, not the publication check. A fork rebase
can replace the remote tip only when it matches this clone's last-published OID and
successful landings for that fork connect it to the exact outgoing OID. The host
publisher uses an explicit lease on the observed remote tip. A direct push checks the
same proof, but refuses even a verified rewrite.
A force flag or explicit refspec does not waive proof. If the remote tip or receipts do
not match, inspect both before proceeding; leave the remote tip alone.

For a refused trunk push, use `tillr view waiting` to identify the mover. A
`remote-sync-conflict` normally waits on the generated `sync-remote-<short(R)>`
repair item, not on a document block. Let the worker finish unless the row names
an owner or operator escalation. `remote-sync-proving` waits on heavy proof in
green mode; tip mode publishes the completed replay at once. If the row names
you, clear the reported cause first: reconcile `remote-rewritten` without forcing
publication, check out `main` or deal with clashing edits for
`remote-sync-worktree-dirty`, acknowledge a verified `push-patch-move-held`, or
inspect the server's reason for `push-remote-declined` and the failure detail for
`push-failed`. Run `tillr drain push` for one synchronous push-or-heal turn against
the configured destination.

Use `tillr drain examine` to judge one retained candidate through the loop's own
gate, landing and verdict steps. Supply the same step programs and backend policy
as the loop. It refuses a lane that is held: stop its loop first, then examine the
run. Nothing new is dispatched merely to choose the candidate.

Use `tillr drain set-aside` when a committed candidate cannot land and needs
rework. It retains the head at the run's named Git reference, releases the lane,
and holds the original item with the operator's reason. The command prints the
reference. Uncommitted lane work and patch-branch candidates are refused. After
correcting the cause, clear the recorded hold with `tillr drain clear-fault` and
authorize rework through `tillr drain retry`, still under the same item id.
Learn each face's required inputs from its `--help`.

A worker run the gate refused, that committed nothing, that matched the common deny-list or whose
landing was refused needs no retry: the next pass sends it back to its worker with the
refusal's evidence in the brief (`returned-with-evidence`), every time and uncounted. Only
an identical repeat of an earlier ending (same seat, cause and normalized evidence) goes to
the design seat instead, with both records. An edit to an item's block or policy
re-runs nothing.

Retry a failed item under its own id with `tillr drain retry`. Read the failed
run's record, correct the cause, and authorize the retry through that face; learn
its required inputs from `tillr drain retry --help`. Subsequent worker and judge
briefs carry the retry reason (with who recorded it and when) under `## Retry reasons`,
and pair any answered worker owner question with its recorded answer (from
`tillr drain retry`, a settled document question, or an item-scoped owner decision)
under `## Answered owner questions` so an answered question is not asked again. For a
filed request (which has no document block), both an `owner` obstacle and an
identical-repeat hold name `tillr drain retry` to clear the hold and deliver the answer
or revised instruction in the next run's brief. Moving a blocked item with an
unanswered run back to the queue through `tillr item state` is refused, printing the
exact `tillr drain retry` command to run instead; if an item is already held as
`run-link-missing`, the hold names that run and command. Keep the original item so
its run history and other items' dependencies remain attached to the same id.
Do not file a replacement item to escape a hold or mark the original resolved
elsewhere when its intent has not been satisfied.

An item held `conflict-owner` names the design run whose objection put the question to
the owner: its report named `NEXT-ACTOR: owner`. A report naming no actor, even one
ending `RESULT: blocked`, goes back to the design seat to state it. No count of design runs ever sends a conflict there: a gate refusal, a killed run
or a run that committed nothing goes back to the design seat, and a gated design commit
is the answer whatever it changed. The one exception is an identical repeat: a design
ending with the same cause and evidence as an earlier one of the item (a second run that
names no actor for the same conflict and block, or a second gate refusal with the same
failing checks and output). The loop then holds it `conflict-owner` itself, with a
question in the conflict's text naming both runs. Change what the design seat is given
before answering it. To give the design seat another turn instead of
ruling, name the item and that design run to the same face: `tillr drain retry --item
<id> --run <design run> --by <who> --why <reason>`. The conflict is raised for one more
design run, and the face records who asked and why. A design run the conflict no longer names is refused, naming
the current one. Every retry refusal names the exact command the face would accept, or
says that none exists and who moves, so read the refusal before trying another spelling.

Sync reports `clone-of-held-item` when a new id appends a numeric version suffix
to an unfinished item already in the store. The finding names both ids and the
retry command, and that document writes nothing. Final items and ids already in
the store are not refused by this rule.

## Stop conditions

Stop the loop and read the record, rather than retrying, when:

- the gate answers `4` — it could not judge, and a retry does not make it able to;
- `tillr store check` answers non-zero — nothing built on that store is trustworthy;
- a land refuses — the loop records it and sends the item back to its worker with the
  lander's answer, as it does a gate refusal. Two negative land answers are not stops. A squash
  conflict goes back to the worker with its paths on the latest trunk, uncounted; an
  identical repeat (same paths, same hunks) discards the candidate and starts a fresh
  attempt from the current trunk, parking for the operator (`conflict-owner`) only if that
  fresh attempt conflicts again. On `already-on-trunk` (the trunk already carries the whole change) the
  loop records the verdict and settles the item as `resolved-elsewhere`. A pending run whose
  item was already landed or closed by hand is not a stop either: the loop settles it as
  `item-already-terminal`, which judges nothing and releases the lane.

## Trunk history rewrites

For a content-scrubbing or root-rewriting trunk history rewrite (`git filter-repo`), stop
the loop, workers, and any detached heavy proof (`heavy-running.lock`) first, then run
`tillr drain rewrite-history --root <repo> --commit-map <path>` (before pruning if
waiting candidate heads are not covered by `--keep-refs` or `--commit-map`). It updates
`trunk_rewrites` transitively, carries waiting candidates onto their rewritten bases via
`drain.candidate-carried`, drops pre-rewrite `accepted/*`, `lost`, and settled pins by
default (refusing if surviving `ended/*`, `held/*`, or `recovery/*` refs still reach
unmapped pre-rewrite commits unless `--allow-old-refs`), carries `refs/tillr/green` and
writes `green-<G_new>.json` (`carried_from: G_old`) only when `old_tree == G_new^{tree}`
and fast `commit-identity` passes over the rewritten commits reachable from `G_new`
(rewinding to the newest unrewritten proved ancestor or clearing `refs/tillr/green`
otherwise), and reports any orphaned Markdown commit-SHA citations in
`orphaned_doc_citations`.
