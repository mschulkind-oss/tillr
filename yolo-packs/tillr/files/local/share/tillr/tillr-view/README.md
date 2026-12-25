# tillr-view - the observatory, with opt-in owner writes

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

`tillr-view` renders a store's status and event log from a store snapshot or from a stream
of records, answers what is running right now, and serves the same answers over HTTP. It
keeps its own store handle read-only, so reads remain safe while writers run.
With `serve --write`, it also delegates item placement, idea saving and question-wait
overrides to the item command.

The design that splits this surface into `--help`, this README and the composition
skill is [`docs/reference/tillr-distribution.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-distribution.md).

## The statusline line

`tillr-view statusline` prints one line for shell prompts and editor footers. It opens the
store read-only and reads only the metrics it needs; it does not compute the discovery
schema, so its startup cost is the store read alone.

- `--json` prints the structured payload; its `text` field is always plain.
- The queue count includes items that cannot start yet. When a planner hold or an unanswered
  owner-only criterion holds any of them, the line adds the split and up to three reasons,
  for example `2 queued (0 runnable, 2 held: 2 token-budget)`. In JSON, `runnable_queued` and
  `held_queued` add up to `queued`, and `queue_holds` groups the held items by reason. Holds
  that come only from the milestone cutoff appear in JSON; the line keeps its short
  `admitted/total queued` form.
- `--ansi` colors the state segments (trunk `red` or `green`, a paused loop, a fallback
  profile, the alarm badge). Without `--ansi` the line has no escape sequences.
- `--width N` truncates the line to N visible columns and ends a cut line with `…`. Escape
  sequences take no columns, and a cut styled line ends with a reset. Columns count Unicode
  code points, one each; wide glyphs are not measured. `N` must be at least 1, so a zero or
  negative width is a usage error (exit 2).
- `--ansi` and `--width` apply to the text line only, so combining either with `--json` is a
  usage error (exit 2).

```sh
tillr-view statusline --store .tillr/state.db --ansi --width 80
```

## Opt-in item placement

`serve` defaults to read-only: every API POST returns 405 `read-only`, and every
response snapshot includes `writes_enabled: false`. Start it with `--write` to
show “Move to top” on eligible Items-page rows and enable
`POST /api/v1/items/{id}/place`. The request body is exactly one of:

```json
{"to":"first"}
{"to":"last"}
{"before":"item-other"}
{"after":"item-other"}
```

The server validates the origin, JSON content type, body size and closed
request shape, then runs `tillr-item place` as a separate process. Requests are
serialized; the server never opens its store for writing. The writer is found
beside this executable, then on PATH, or is named with `--tillr-item`. A missing
writer is an explicit 503 `writer-unavailable`.
The [observatory actions reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-actions.md#http-refusals)
lists the refusal rules. Whoever can reach a write-enabled server can reorder
items; there is no login. These requests never edit the repository or move a ref.

## Saving ideas from every page

With `serve --write`, every page's header has **New idea** (`n` when not typing).
The form has one words box and Top, Bottom, or After an item. Save with the button
or `Ctrl+Enter`. Closing the form keeps the draft; reload restores it from browser
storage scoped to the served store. A confirmed save clears only the matching
submitted draft; a newer draft written by another tab is kept. A refusal
leaves the form and words open; a storage failure is visible rather than claiming
the draft will survive a reload.

`POST /api/v1/ideas` accepts exactly this form:

```json
{"words":"The owner's exact words\n","place":{"to":"first"}}
```

`place` accepts the four destinations above. Both write routes share the origin,
content-type and size checks. The server passes words on standard input to
`tillr-item idea --root <root>`, with its configured store and destination.
Configure `intake.dir` and `intake.paths` in the served repository's settings;
[the item command](https://github.com/mschulkind-oss/tillr/blob/main/tillr-item/README.md#saving-an-idea) owns the words file,
transaction, bounds and retry behavior. Success returns the same position and
event fields as placement, with the new or original item's id.

Items rows show an `idea` chip. The Item page shows the words as plain text in
full, with `not yet in the tree` until the words path is a regular file in the
served repository's current commit. Untracked or uncommitted copies do not
close this gap, and uncommitted edits never replace the saved words on the page.
The committed bytes or, before landing, the intake bytes must match the saved
hash and size. A missing or altered copy is an explicit read refusal, never
invented text.
A failed store write returns 500 `intake-store-failed`, naming the preserved file.
Without `--write`, no New idea control or shortcut is available and POST is refused
before request validation.

## Earlier uncommitted work

The run detail API includes `preserved_work`, the loop's saved-edit settlement
records. The run page displays the saved Git ref, file and line-count summary,
and why the earlier run stopped. A pruned record says the ref was removed rather
than suggesting it can still be inspected. Both the current-planner and
recorded-history waiting views append this evidence to the item's reason, so it
also appears in terminal output and browser waiting tables. These are read-only
projections of events; the view neither creates nor deletes refs. The
[drain's preservation and retention rule](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#earlier-uncommitted-work)
explains how the loop saves this work and when it removes the ref.

## The whole-life item graph

The snapshot carries two top-level lists, `needs_you` (items with an `owner-question` node that has no ending) and `draining` (every other unfinished item, largest recorded spend first, then by id). Each row names its node count and whether its graph came from the graph store (`gs_items`) or is drawn as one node. The HTTP face carries no price, so the rows say only whether spend is recorded.

`GET /api/v1/items/{id}` adds `life`, read from `gs_items` and `gs_revisions` ([`life_graph.go`](./life_graph.go)): nodes with their causal layer, `resumes` chains, `join` nodes with their parallel branches, the claim and ending each node holds, segment counts, exception records and the total, hoisted children marked `dispatched` or `observed`, fog nodes with the rule that added them, waits with their movers, the revision history (nodes added, removed, and the rule behind each), and the branch definition beside the trunk definition when they differ. An item the graph store does not hold is one node. The page draws it at `#/item/<id>` (`LifeGraph.tsx`); the Home lists are in `Home.tsx`. Tests: [`life_graph_test.go`](./life_graph_test.go) and [`web/tests/life-graph.test.tsx`](./web/tests/life-graph.test.tsx).

## Held lanes

The current-planner and recorded-history waiting views include `lane_status`
(`released` or `kept`) and `lane_reason` for pending held work. The same words
appear in the reason column of terminal and browser tables. A kept lane names
why its checkout is still needed or why safe release failed; a released lane
holds no candidate reservation even if another item now runs there. These are
read-only projections of drain events, not inferences from the item's lane
number. See the [drain's held candidate capacity rule](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#held-candidate-capacity)
for the kept classes and the retry behavior.

## Run wall-time split and drain scheduling decisions

`GET /api/v1/runs/{id}` and `tillr view run` return `timing` and `schedule` for a
single run, and the Run page (`#/run/<id>`) renders both alongside the span waterfall:
a **Where wall time went** card, a **Drain scheduling decisions** ledger on the default
timeline tab, and a **Time order** tab (`?tab=time-order`) that interleaves the drain's
decisions with the agent's transcript entries on one clock.

`timing` splits `wall_ms` into:

- `model_ms` - the union of recorded model-turn intervals;
- `tool_ms` - the union of tool execution spans, or `proc-exec.jsonl` subprocess
  intervals;
- `uncovered_ms` - the remaining harness and supervisor wall time outside recorded model
  and tool intervals.

`schedule` orders the drain's recorded decisions for that run (`allocation`, `gate`,
`refusal`, `retry`, `landing`, and `other` holds or conflict pauses) from the store's
events, dispatches, retries and landings, and from the run's `steps.jsonl`,
`pipeline.jsonl` and gate records.

## Verify refusals on the item page

`GET /api/v1/items/{id}` includes `verify_refusals`, projecting each
`drain.refusal` event whose `step` is `verify-not-done` for that item alongside
its `detail`, `replan` flag, and the next step the drain started after it
(`next_step`, `next_seat`, `next_run_id`, `next_attempt`, `next_event_seq`, and
`next_at_ms`, all `null` until a later step has started). The Item page renders a
`Verify refusals` section showing each verify refusal and which step ran next
(such as `work`, `plan`, or a piece node), and records the same entries on the item
timeline. See
[the drain's verify-return rule](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#a-refused-run-goes-back-to-its-worker)
for when a refusal returns to `work` versus `plan`.

## Early landings on the item page

Landing records carry `landing_kind` (`final`, or `early` for a cut of an item's design
documents that landed ahead of the item). `COALESCE(kind, 'final')` is read everywhere the view
reads `landings`, with a `pragma_table_info('landings')` check so a store from before the
column, or a minimal test fixture, reads every row as `final`. `kind` in `/api/v1/landings`
stays the stream entry type (`landing`, `acquittal`, `gap`); `landing_kind` is the landing's
own. The run schedule marks an early landing in its summary and links `landing_kind`. Split
part completion counts `final` landings only, so an early cut never completes a part.

`GET /api/v1/items/{id}` and the subject report of `tillr-view status --item` add
`early_landings`, `early_cut_repairs` and `final_landing` (the item's latest `final` row in
`landings`; `--text` prints all three, early landings first). Each early landing lists its `trunk_after` and its cut
paths, which are the files git reports changed between the landing's `trunk_before` and
`trunk_after` (`cut_paths_state` is `unknown`, with no paths, when git cannot answer). A cut
repair waiting on a running writer is a `drain.early-cut-repair-queued` event for the item with
no later `drain.early-cut-repair-cleared`. The Item page's `Landings` section shows waiting
repairs and the early landings above the item's final landing.

## In-place edit history on the item page

`GET /api/v1/items/{id}` exposes `edit_revision` (`omitempty`) and `edit_history`
(`omitempty`, newest-first from `item_edit_history`, omitted on unedited items),
recording each edit's `edit_id`, `revision`, `edited_by`, `reason`, `edited_at`,
`wording_changed`, and `before`/`after` snapshots. When `edit_history` is
non-empty, the Observatory Item page (`ItemDetailPane`) renders an `Edit history`
section newest-first showing each edit's revision, timestamp, editor, reason, and
prior vs updated wording/fields.

## State invariants

- **Its store handle never writes.** No store is opened read-write by a reading face and
  no migration runs through its reader. Opt-in placement runs the item writer in
  a separate process; only that process takes the store's writer lock. `restart` is the
  one face that files a record of its own: a restart request for a running server.
- **The store is the source of truth, and the absence of a record is the answer.** Where a
  record was never emitted, "there is none" is reported as such and never reconstructed from
  memory.
- **The record stream is the other source.** `status` and `events` read either a store or a
  records file, so a caller with artifacts and no database still gets the same shape.
- **`serve` needs a front end to have been built.** Without one it answers 404 for the UI
  and says so in the response, rather than serving a blank page.

## Standalone invocation

```sh
tillr-view status
tillr-view events
tillr-view waiting --store /path/to/.tillr/state.db
tillr-view passes --store /path/to/.tillr/state.db --last 2
tillr-view lanes --store /path/to/.tillr/state.db [--json]
tillr-view running --store /path/to/.tillr/state.db [--watch] [--json]
tillr-view run --store /path/to/.tillr/state.db --run <run-id> [--json]
tillr-view alarms --store /path/to/.tillr/state.db [--json]
```

An external caller points these at a store snapshot. `status` answers where the board
stands now, and `events` answers what happened in order. `waiting` answers why each
unlanded item is not moving, `passes` lists what each planning round decided, `lanes`
lists every configured lane and its current or last run, `running` answers what is in
flight, and `alarms` lists the active backend alarms. `tillr-view restart` files a restart
request for a running `serve`, which finishes the requests it is serving and replaces
itself in place ([restart reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-restart.md)). Each face's
`--help` owns its flags.

`status --text` prints a readable summary; `status` without a format flag, or with
`--json`, emits its `view.status` record. Store status reads the last whole writing sync's
observation directly from the item-owned table, without importing the item writer or
reading documents for these counts. It prints `unshared_open` (open store items no
document declares), with the oldest item's last-write age in whole minutes, and
`stale_doc_blocks` (blocks for landed items), alongside the sync's timestamp. JSON carries
`synced_at`, both counts, `unshared_open_ids`, `unshared_open_oldest`, and
`stale_doc_block_ids`. The age advances at read time, but the counts describe that saved
sync, not current documents. With no table or row, text says `no sync has been recorded`
and JSON counts are null, never zero. A record stream instead reports its latest supplied
sync observation, or null when it carries none.

Landing calls are read from the store's `call.*` events. `GET /api/v1/items/{id}` returns
`landing_calls` (every call the item made, in offer order) and `parked_on_call`; a store-backed
`status --item <id>` returns the same two fields. Each call's `state` is `open` (parked,
awaiting gate, judge or land), `landed, proof pending` (`call.landed` recorded, awaiting
`refs/tillr/green`), `answered` (awaiting resume delivery), `delivered`, or `closed`
(`close_reason` says `proven`, `superseded`, `withdrawn` or `closed-no-change`). `parked` is
true for `open` and `landed, proof pending`, and `parked_on_call` is true when the item has
such a call. The `counts` object of store-backed `status` and `/api/v1/snapshot` adds
`open_landing_calls`, the number of calls across the queue that are parked, including those
landed with the proof pending.

Store-backed `status` and `/api/v1/snapshot` include a `push` summary with
its destination, published SHA, and the newest push hold's kind, detail, mover and
start time. Counts compare `refs/tillr/green` (proven) and the configured landing branch (default `refs/heads/main`)
(total) with `refs/tillr/published/<remote>/<branch>` in both tip and green mode.
Store-backed `status` also reports the origin reconciliation cursor and the external
landing count. `origin_cursor` (`cursor_sha` and `updated_at`) is read from the
`origin_reconcile_cursor` table and is omitted, without error, when the store has no such
table or no row in it. `external_landings_recent` counts every `land.external-observed`
event the store holds; `status --text` prints both as `origin cursor:` and
`external landings recent:`.

`events --kind <event-kind>` keeps only events of that kind, after `--since`. The flag
repeats: two `--kind` flags answer the union. Without `--kind` the answer is every event
after `--since`. `--limit` and `--tail` then window the kept events, and `next_since` is the
last returned seq. For example, `tillr-view events --store .tillr/state.db --kind
land.external-observed` lists the external landings matched to local items.

An unreadable count is null, not zero. `status --text` and the observatory header
pill label both counts when a push is held or unpublished commits remain.

Store-backed `status` and `/api/v1/snapshot` also include the active seat profile
(`profile`, `profiles`, `profile_index`, `source`, `summary`, and `refusal`) from the
loop's policy snapshot: `status --text` prints `profile: <name>` (or `profile: custom
(<path>)` for a path-selected `--policy` file) and appends `[reload refused]` when a live
reload failed, while the observatory header pill shows the active profile and its `summary`
and the `backend-policy` waiting row names the active profile on reload refusal. Seats come
from `config/tillr/seats.json` when present; operators inspect and switch profiles with
`tillr drain profile` (`list`, `show`, `use`) and `tillr drain config` (`--json`, `--reset`).

### What the waiting face names

For agent reviews, the waiting face recognizes `judge-unreadable`, `eval-failed`,
`judge-blocked`, and `judge-defective`. The judge is a step in the selected workflow.
A failed or unreadable review includes its recorded controlling reason, rather than an
unexplained hold. A blocked item names its recorded waiter and reason; a defective item
is closed and leaves the waiting list. The
[drain's judge contract](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#opted-in-judgment-before-the-gate)
defines those outcomes and when the judge's verdicts become records.

The waiting summary counts document questions as one owner-waiting class. Each such
row names the document and question id to answer. Other held rows name the next
actor and the required action. `remote-sync-conflict` names the active repair item
(`waits on work`) or the owner or operator if escalated (`needs you`). Once a
repair lands in green mode, `remote-sync-proving` names the heavy runner until
proof reaches the repaired tip. `remote-sync-worktree-dirty`, `remote-rewritten`,
`push-patch-move-held`, `push-remote-declined` and `push-failed` name the operator
and the remedy or retry command. `push-ok` and `remote-sync-cleared` show no
push waiting row; a push record without a kind keeps its failure text and
retry mover. A stored conflict without a document says that no document exists; it is an
operator or triage task, not an owner question. Answering the saved document and landing
that edit releases the question hold on the next sync, without a store command.

For an undeclared request, waiting output names triage on the design seat while it is due
or running, then the owner with the full conflict report. When a conflict cites settled
decisions (`cited_decisions`), `waiting` attributes the mover from `c.Mover` (`operator` or
`owner`), shows `filed_by`, `request_words` (or `body_ref`), each broken decision (`id`,
`authority`, `source`, `summary`), worker `EVIDENCE`, and the close / retry / supersede
actions; `/api/v1/items/{id}` exposes `cited_decisions` and `mover`, and Observatory's
`Home` and `ItemDetailPane` render the two-part comparison card above the raw run report.
See the [document-fed workflow prerequisite](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#document-fed-workflow-prerequisite)
and [settled-decision conflicts](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-settled-decision-conflicts.md#3-surfacing-and-immediate-alert-d-sdc7).

### Conflict transitions in the event list

`events` preserves its raw event list and cursor for consumers of the recorded stream.
Conflict events also carry `conflict_id`, `first_seq` (the first record's sequence),
and `transition` (what changed), appending `cited decisions: <ids>` when settled decisions
are cited. Its `conflicts` list groups those records as one
conflict with named, dated transitions. A status or design-run change names that
change; new report evidence names the run that supplied it. Only a changed report
appears again in the grouped transitions, not the report repeated by a routing move.
With `--since`, the grouped list includes only later transitions but still names the
original sequence and compares against the previous record before the cursor.

## Landings named by heavy failures

```sh
tillr view heavy-misses --root /path/to/repository --store /path/to/.tillr/state.db --from <rfc3339> --to <rfc3339>
```

The same flags work with `tillr-view heavy-misses`. The face opens the store
read-only and emits a `view.heavy-misses` JSON record. Both bounds are required
RFC3339 timestamps (`Z` or a numeric UTC offset). The interval includes `--from`
and excludes `--to` for landing, failure observation and fixer outcome event times.
The store snapshot gives the event cursor; event sequence, not the wall clock,
orders the joins. A passing verdict can precede the window, but must precede its
landing in the ledger and bind its run, verdict ID, and recorded base and gated tree.
A failure observation names the most recent preceding successful landing with
that exact trunk commit. Gate-skipped landings are excluded.

A newly filed trunk fixer's `item.add` event gives the complete check list,
including checks whose logs were not kept. The report resolves its 12-character
commit prefix against preceding landing receipts. An immediately following log
from the same creation can identify the exact commit if the prefix is ambiguous;
a later attachment cannot. Unresolved creations appear under `coverage.unmatched`.
For resolved creations, kept logs are supporting evidence, not a new association.
Later attachments name their own exact red commit and checks. Log-only records
still report the checks for which they have logs.

The checks are deduplicated per landing, with the underlying event kinds,
sequences and log or commit references retained:

- `confirmed` means an automatic revert landed after the implicated checks passed on the
  inverse; `reverted_by` is the revert commit.
- `offered` means the revert could not be done and the offered attribution was not
  verified by a landed revert.
- `disproved` means the inverse still left that check red: do not count that offer as a
  catchable miss. In a grouped revert, an inverse that stops at one red check does not
  disprove the other checks. If the receipt does not identify which check stopped the
  replay, the report keeps the grouped offer without marking any check `disproved`.
- `named` means only that a failure record names the commit. A fixer can be reused
  or filed at an observed tip without attributing the failure to that landing.

Fixer records are not always distinguishable by origin, and a `trunk-already-red`
refusal is not evidence against the refused candidate. After the latest
association, a successful landing receipt for that fixer item marks it
`repaired` and supplies the fixer's `landed_sha`. If a later proof names that
exact check but no fixer landing is recorded for the association, the outcome
is `proved-green`: the check passed, but the report does not credit a fixer
landing. Otherwise the fixer is `pending` in the observed history. Neither
fixer outcome changes the separate attribution or revert evidence.

The report uses durable landing, verdict, revert and fixer events, not the most
recent heavy-run file. Failures without such observations are not represented.
`coverage` lists observations that could not be joined and counts landing/check/fixer
associations with neither a fixer landing nor a green proof in the window. Neither the
list nor the summaries measure how many failures the fast gate could have caught.

Changed paths are read from Git at `--root` (default: the current directory),
comparing the actual trunk commits before and after the landing without rename
inference. If Git evidence is unavailable, the report gives the reason rather
than claiming an empty diff. The two summaries count distinct landings per key.
Changed modules are the nearest Go module directories in those commits. Generated
pack mirrors count toward their source modules, while the changed path list
retains both. `(non-module)` labels paths outside a Go module, and `(unknown)`
labels landings for which Git could not supply the module evidence.

## Starting the observatory

From any directory, with any `PATH` that holds the toolchain (`go` and `git`, plus `node` and
`npm` when the front end needs building), on the host or in a yolo jail:

```sh
just --justfile /path/to/checkout/.justfile observatory [port]      # one process, default 4318
just --justfile /path/to/checkout/.justfile observatory-dev [port]  # Vite on port, API on port+1
```

Inside the checkout, `just observatory` is the same command. Both recipes run
[`tools/observatory/run.sh`](https://github.com/mschulkind-oss/tillr/blob/main/tools/observatory/run.sh), which serves *this* checkout's board from
*this* checkout's build:

- **Both programs are built from this tree.** `tillr-view` and the `tillr-drain` it asks for
  Waiting are built static (`CGO_ENABLED=0`) into
  `${YOLO_DURABLE_DIR:-${XDG_CACHE_HOME:-~/.cache}}/tillr-observatory/<key>/`, where `<key>`
  is the first 16 hex digits of the sha256 of the checkout's absolute path. Two checkouts
  never share that directory. The server is handed the planner with `--tillr-drain`, and the
  store and root as absolute paths, so neither `PATH` nor the working directory decides which
  board is served.
- **The front end is rebuilt only when it is older than its sources.** Once `web/dist` is
  current, `just observatory` needs no Node. `node_modules` is stamped with the platform that
  installed it (`node_modules/.tillr-platform`) and is reinstalled with `npm ci` when another
  platform runs it, because a host and a container share it.
- **The URL** is `http://127.0.0.1:<port>`, printed at startup. For `observatory-dev`, that
  port is Vite's UI, and the API one above it answers JSON only.
- **What reloads in `observatory-dev`:** the UI through Vite, and the API through `air`
  (`tools/tillr-view/.air.toml`, pinned in `mise.toml`). A change to the Go that tillr-view is
  built from (this directory and the local modules its [`go.mod`](./go.mod) replaces)
  triggers one rebuild per burst of changes, and a build that succeeds
  replaces the API on the same port. A failed build prints its error in the dev terminal and
  the running API keeps answering. `just observatory` is one process and does not reload.

### Reaching it from the host when it runs in a jail

A yolo jail with bridged networking has its own `localhost`, so a server in the jail is
reachable only from inside the container until the workspace publishes its port. Add this
to the **workspace's** `yolo-jail.toml` (`$YOLO_HOST_DIR/yolo-jail.toml` on the host,
`/workspace/yolo-jail.toml` in the jail), for each port you want to open:

```toml
[machine]
ports = [{ host = 4318, jail = 4318 }]
```

Then run `yolo config apply` and `yolo stop` on the host, and relaunch the jail. While a
port is listed there, the recipe binds `0.0.0.0` (the container's side of the publish), and
the host opens `http://localhost:<port>`. For a port that is not listed, it binds
`127.0.0.1` and prints the line to add. `observatory-dev` publishes only the UI port: the
API is reached through Vite's proxy. The jail cannot see whether it was relaunched after the
line was added, so a listed port that does not answer from the host means it has not been.

### The performance log

`serve` writes its own account of how long things took, on by default under `just observatory`
and `observatory-dev`, so "the board is slow" can be answered from a file rather than
reproduced. It is a different subject from the [Performance API](#performance-api), which
reads the drain's gate and item timings out of the store; this log times the requests the
board itself answers.

- **Where.** The recipe hands `serve` the directory
  `<checkout>/.yolo/durable/tillr-observatory/logs/<hostname>-<port>/` and prints it at
  startup. It is under the served checkout, so a log the host's server wrote is the same
  directory a jail of that checkout reads. Each day is one file, `server-YYYYMMDD.jsonl`,
  and the file `latest` holds the path of the one being written (text, not a symlink,
  because a bind mount may not carry one).
- **What.** One JSON line per record, each with `v` (the record shape, 1), `kind`, `ts` and
  `rev` (the build revision):
  - `start` - the root, store, build, planner, the recipe's phases (`npm_ci`, `web_build`,
    `go_build_view`, `go_build_drain`, in milliseconds) and `listening_ms`, the time from the
    recipe's start to the listening socket;
  - `request` - one per HTTP request: request id (also the `X-Request-Id` response header),
    route, status, body and wire bytes, total milliseconds and the handler's `phases`
    (`payload_ms`, `encode_ms`, and where they apply `vantage`, `planner` and `lane_logs`).
    Query values are never written, only their names;
  - `ws` - per live connection, one line per ten-second window that sent frames: polls,
    slowest poll, frames and which subjects changed;
  - `client` - a batch of the browser's own timings, posted to `POST /api/v1/client-timing`
    every ten seconds and with `sendBeacon` when the page is hidden: each page view's time to
    first data and to settled, every API fetch as the browser waited for it (joined to the
    server's line by request id), long main-thread tasks and renders over 50 ms. The route
    accepts only this board's own origin;
  - `summary` - every minute while requests arrive and at shutdown: per-route count, p50, p95
    and maximum;
  - `dropped` - how many lines were lost. A request never waits for the disk: one writer
    drains a bounded queue, and a full queue drops and counts rather than blocking.
- **Retention.** A day's file is capped at 32 MiB (it rolls to `server-YYYYMMDD.N.jsonl`),
  files older than seven days are deleted, and the directory is capped at 128 MiB, oldest
  first. Nothing but `server-*.jsonl` is ever deleted.
- **Switching it off or moving it.** `OBSERVATORY_PERF_LOG=off just observatory` runs with
  no log; `OBSERVATORY_PERF_LOG=<dir>` writes there instead. `tillr-view serve` on its own
  logs only when given `--perf-log <dir>` (or `TILLR_VIEW_PERF_LOG`).
- **Reading it.** `just observatory-perf` (that is, `tillr-view perf-log`) prints per-route
  and per-page percentiles, the slowest requests with their phases, the browser-minus-server
  gap, the live channel's traffic and each start's phases, for the last 24 hours of every
  server's log; `--since 1h`, `--top 20`, `--json`, or a file or one server's directory
  narrow it.

**Vantage's index is cached.** `/why`, `/questions` and an item's `/doc` all need Vantage's
index, and building it walks the whole tree, which takes seconds. The server
keeps the last index and reuses it while a fingerprint of the tree's Markdown (each
non-hidden `*.md` file's path, size and modification time, plus `.vantage.toml` and
`.vantage/`) is unchanged and the index is under ten minutes old. Taking the fingerprint
is cheap, so an answer written in Vantage still leaves the list on the next read.
Concurrent requests share one build, and a failed build is never kept.

**Nothing slow runs inside a read transaction.** The server's store handle has one
connection, so a route that holds its read transaction makes every other route wait. The
index lookup therefore happens before the transaction opens, and `/why` runs its planner after
its transaction has closed (the planner reads the store in its own process).

### What each refusal means

Every refusal is one sentence on stderr, and it names the fix:

- **`go is not on PATH`** or **`git is not on PATH`**: the toolchain is missing, so nothing
  was built. Run from a shell that has `go` and `git`.
- **`the front end in … is missing or older than its sources, and node is not on PATH`**:
  the embedded UI would be stale. Run once with Node. After that, no Node is needed.
- **`node is not on PATH`** or **`hivemind is not on PATH`** (dev only): Vite or its
  supervisor is missing. Install it, or use `just observatory`.
- **`… is already this build … serving …: open http://…`** (exit 0): the same build already
  serves this store. Open the URL.
- **`… is held by an observatory built from <rev> …, not this build`**: a server from another
  build holds the port. Stop it with the `fuser` command the message prints, then run again.
- **`… is already in use by something that is not an observatory`**: another program holds
  the port. Free the port or pick another one.
- **`… is already answering, so this run would not be the face you see`** (dev only): the
  API port is held. This check runs before any build. Stop the holder and run again.

The header's build line gains **behind the checkout** when the checkout's tillr sources have
moved past the running server's revision, which a long-lived server otherwise hides. The
check runs `git diff` between the build's revision and `HEAD` over `tools/tillr*`, plus the
working tree for a clean build, and its result is cached for three seconds. Restart with
`just observatory`.

## Every lane's current work

`tillr-view lanes` and `GET /api/v1/lanes` read the same rows. Home's lane strip
uses this answer, links every lane, and computes its counts from those rows. The
[Home lane-strip reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-redesign.md#home-waiting-classes-and-the-lane-strip)
defines its three states: idle, running, and settling. A terminal run still held
by a lease is settling, not evidence that a gate or landing is in progress.
A lane whose run row is `paused` is running when a `run.resume` event newer than the
row shows its continuation holds the lease, and otherwise `paused`: waiting to be
resumed, not settling.

Snapshot lane rows preserve the raw lease `state` and add `work_state` using the
same idle/running/settling projection. When `drain_sessions` records the loop's
configured lanes (`lane-1..N` and `express-1..M`), `tillr-view lanes`, `GET /api/v1/lanes`,
and `GET /api/v1/snapshot` stamp each row's `group` (`configured`, `draining`, `desk`, or
`idle`) alongside any unfinished, unreleased reservation (`held_item_id`, `held_run_id`,
`held_reason`). Home's lane strip and the Runs page separate those rows into three labeled
groups - the loop's configured lanes, draining lanes above the count still finishing
earlier work (marked `finishing old work, gets no new work`), and idle lanes
holding nothing folded behind a count. Without a recorded session lane
list, the header, lane strip, and waiting face count ordinary and
[express lanes](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#express-lanes) separately; active document desks stay visible but count in neither pool. When a row
carries no `work_state`, the header reports an unknown running count rather than treating
every lease as work.

Rows carry the item, seat, backend, attempt number, run id, state-start clock,
and latest action with its clock. The seat is resolved from the run record first
(`seat_source` = `run`), then `dispatch` (`dispatches.seat`), `item`, or `none`.
`none` means the item asked for no seat and the policy's default ran it, which Home
shows as "no seat asked (policy default)". An idle row retains its last run and recorded
outcome. Attempt numbers count distinct runs for that item, including allocations
that have no terminal row yet, so an attempt number is an ordinal and not a count of
work done ([what it counts](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#what-the-attempt-number-counts)).
Each row also carries `work`, the same three figures an item entry in the snapshot
carries, and `tillr view lanes` prints them under the row: `runs_started` (runs that
have a run row, so started a worker), `verify_cycles` (attempts in which a verify-seat
node started a worker) and `verify_refusals` (`drain.refusal` events with step
`verify-not-done`). Missing clocks are null, never zero elapsed time.

A settling row carries only the last finished step and its finish clock. Home
draws `after gate ~40s`; `~` marks elapsed time calculated from a recorded clock,
not a recorded step in progress. No finished step means `step -`.

The live action reader recognizes pi and claude stream records, independent of
policy backend aliases. It reads at most the newest 256 KiB on each refresh and
ignores incomplete lines. Actions show a tool name and its first recorded argument,
or the first 80 characters of assistant text. A missing action clock uses the
log's modification time and is explicitly marked as derived. If no readable
action exists, log growth is labeled a liveness signal, not an action; an
unreadable or missing log carries an explicit note. Home marks only running
lanes quiet after five minutes without log growth. Settling lanes never receive
that mark. The strip refreshes on store/log notifications and polls every five
seconds for step files and quiet ages; Pause stops automatic refreshes.

`--loop-dir` and `--lane-root` default to the loop and item/lane directories beside
the store (`<store dir>/items`, or `<store dir>/lanes` if it already exists), on every face including `serve`, so each file is found from the store
the server was given and never from a path recorded under another mount. A log that is
absent is a plain note: `no stream log at <path>`. The JSON command prints the same
array served as the API's `data`.

## Run transcript

`GET /api/v1/runs/{id}/transcript` merges the run's step record, its agent log and its
shell record into one paged list. The agent log is read in two spellings: pi's
(`message_end` events) and the Claude backend's (`claude -p --output-format
stream-json`). From a Claude log each assistant text block is a `message`, each `tool_use`
block is a `tool_call` (tool name and input, truncated like every entry), and each
`tool_result` is a `tool_result` carrying the call's duration: the gap between the
timestamps of the call line and the result line. A page that resumes after a call has
no start for it and leaves the duration out. The closing `result` line is a notice with
the turn count, the run's wall time and the model time (`duration_api_ms`). Claude's
reasoning blocks are empty in the stream and are not shown.

A log that is present but has no line this reader recognizes reports
`sources.log.state: "unparsed"` with the count of lines read, and the transcript's
`epistemic_state` is `unobserved_seam`. It is not an empty transcript. A total of tool time
is not computed.

## Trace downloads

`trace` exports the same spans returned by the run's timeline route, including the
store's gate-check measurements. It prints a standard JSON document directly, with
no tillr record envelope, and writes nothing: neither the store nor any trace file.

```sh
tillr-view trace --store /path/to/.tillr/state.db --run run-1 --format otlp-json
tillr-view trace --store /path/to/.tillr/state.db --item item-1 --format chrome-trace
tillr-view trace --store /path/to/.tillr/state.db --pass 20261115T031405Z
```

Choose exactly one of `--run`, `--item`, or `--pass`. A
[pass](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-redesign.md#entities-and-urls) is a planning
round identified by its UTC dispatch stamp; the second-resolution stamp selects
all dispatch decisions in that second. Only decisions naming a recorded run can
contribute a run. Each run keeps a separate trace id when an item or pass exports
multiple runs. No matching recorded runs is an explicit refusal, not an empty file.
`--loop-dir` has the same default as `serve`.

A run's model turns, tool calls and subprocess rows are read on demand from the run's own
artifacts (its log, `proc-exec.jsonl` and gate records) by
[`tillr-trace run <run-id>`](https://github.com/mschulkind-oss/tillr/blob/main/tillr-trace/README.md#no-index-every-answer-is-read-from-the-artifacts),
once per request; there is no trace index and no cache. `--trace-bin` names that program,
on `serve` and `trace` alike. Its default is a sibling `tillr-trace` beside this
executable (including the launcher's digest-suffixed cache), then `tillr-trace` on
`PATH`, then `<root>/tools/tillr-trace/tillr-trace` (for `trace`, the current directory
is the root). With none found, the `trace` source of every run response reads `absent`
and only the store's and the loop directory's records are shown. A run with hundreds of
thousands of subprocess rows takes seconds to read.

`GET /api/v1/runs/{id}/trace?format=otlp-json` and `format=chrome-trace` download
those same documents. The default format is `otlp-json`; unknown formats are refused.

- **OpenTelemetry JSON** follows the [OTLP JSON encoding](https://opentelemetry.io/docs/specs/otlp/#json-protobuf-encoding):
  resource spans, instrumentation scope spans, hexadecimal trace/span ids, typed
  attributes, and decimal-string nanosecond timestamps. One trace id names each run.
- **Chrome trace-event JSON** follows the [trace-event format](https://chromium.googlesource.com/catapult/+/HEAD/tracing/README.md):
  complete (`X`) events with microsecond start and duration, one process per run,
  and one thread track per span. Standard flow start/finish events link each parent
  to its children across tracks; trace, span and parent ids also remain in `args`.
  Separate tracks prevent overlapping siblings from being inferred as false children.
  Flow events are links, not additional duration spans.

Every span carries item, run, pass, lane, backend and check attributes; an id that
was not recorded is an empty string. Original bounds are retained as
`recorded_start_unix_nano` and `recorded_end_unix_nano`. Parent windows expand to
enclose recorded children, marked `timing_expanded`, because gate work can follow
the agent's finish. A span with incomplete timing carries `timing_missing: true`
and borrows its enclosing parent's window, labeled `timing_source` as
`parent_envelope`. An untimed root derives its bounds from recorded descendants,
labeled `children_envelope`. These are layout bounds, **not measured
durations**; filter marked spans out of duration analysis. Missing timing is never
exported as a zero-duration measurement. If no positive recorded interval exists
anywhere in the run, export refuses rather than inventing a clock. The timeline
route still keeps missing clocks null; only the downloads derive enclosing bounds.

## What each pass decided

`tillr-view passes` lists the newest [passes](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-redesign.md#entities-and-urls)
first. One pass contains every decision with the same `dispatched_at` millisecond.
Decisions appear in current queue place order; items outside the order follow
by item id. Each decision names its item, action, and verbatim reason; actions
that launch work (`dispatch` and `retry`) also name the lane and run when recorded.
Items removed from the queue retain their decisions with no place.

The JSON output is the same array served as `data` by `GET /api/v1/passes`.
Each row carries `dispatched_at_ms`, `decisions`, and `phases`. The API pages
backward with an exclusive `before` clock and takes an inclusive
`since` lower bound. Both accept nonnegative Unix milliseconds or an RFC 3339 time.
The clock on the oldest returned row is the next page's `before` value. Invalid
bounds receive `bad-query`; no decisions is an empty array, not a missing route.

Hold-only passes remain visible with `phases: null`. For dispatched passes, recorded
pass ids select their measurements; a row without that link uses an exact timing-row
start clock. `claim_ms` shows the longest measured start-claim latency before `stage_ms`
(worktree staging). The text output prints `claim: <N> ms` or `claim: absent` before
`stage:`. No matching measurement means absent phases, not zero. Individual unrecorded
phase values remain null. A recorded gate count of zero leaves `gate_ms` null. Measured
zero claim and gate durations remain zero.

Only the newest pass in each loop session carries `stop` and its recorded `detail`.
Paging never moves that annotation to an older pass. Session rows bound decisions by
their start and end clocks. Result records carry no session id: their stop clocks
associate them with the ended session before the next session starts. A missing
result reads `stop not recorded`, including a session still running. A store
without session rows uses successive result clocks as session boundaries; it cannot
identify a missing session boundary. Result files that explicitly record zero passes,
such as startup faults, do not supply any pass's stop. Unreadable or malformed result
files refuse the read explicitly instead of inventing a stop.

## Why each unlanded item is not moving

`waiting` reads the current planner through `tillr-drain why`, as does
`GET /api/v1/why`. The observatory's Home and Items screens use that route for
class, reason, and mover, including items no loop pass has ever considered.
The route's `data` object carries `rows`, `summary`, and the planner's event
sequence; its response snapshot uses that same sequence. Each row includes the
full planner decision. No readiness rules are duplicated in the view utility.

For a [prose rewrite hold](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#prose-rewrites-before-build), the waiting face shows `awaits-rewrite` as the reason and
`rewrite-<item id>` as the mover, classified as waiting on work rather than needing the
owner. A rewrite held by `prose-criteria-count` instead names the owner and the
incompatible criteria limit, rather than pretending that another worker can resolve it.

The planner is found in this order: `--tillr-drain <path>`, then the `tillr-drain` in the
server's own directory (where `just observatory` and `just tillr-build` put both), then
the pack launcher's `tillr-drain-<digest>` beside a `tillr-view-<digest>`, and only then
`PATH`. Its answer must carry a build stamp that matches the server's: the same VCS
revision and dirty flag, or the same launcher digest. A planner that names no build, or
another one, is refused as `planner-mismatch`. A planner that cannot be found or run is
refused as `planner-unavailable`. Both answer 503 and name the fix. Neither is a store
failure, and neither says the drain is not moving: the snapshot and its loop heartbeat
still answer, and Home reads "the planner could not be asked". An invalid policy or
an incompatible store produces an explicit refusal, never a recorded answer
presented as current. Each request starts one planner process and reads the
current document index; it does not migrate the store or write decisions.

Configure `waiting` and `serve` with the loop's `--policy` and `--lanes` inputs.
These inputs are not retained in the store: absent policy means `no-policy`,
and absent lanes means all store lanes are offered. `waiting --json` prints the
presentation rows; the API also carries the summary and full decisions.
`since` reads `current plan`, not an invented start time.
See [the drain's why guide](https://github.com/mschulkind-oss/tillr/blob/main/tillr-drain/README.md#ask-the-planner-why) for
summary accounting and the per-item command.

A conflict's dated transitions are appended to its item's reason line in both the
current-planner and recorded-history waiting faces. A later fault or retained repair
may supply the reason and recovery command, but does not hide the conflict's transitions.

### Recorded-decision history

`waiting --history` reads recorded decisions instead of the current planner, as does
`GET /api/v1/waiting`. It prints one row per item except those stored as
`landed`, `closed`, or `resolved-elsewhere`. The columns are #, item id,
class, where, why, mover, and since. # is the item's
[place](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-actions.md#queue-order-and-places), counted
from 1 across the full order, with empty keys counted last by item id. Parked
items have no place. Readers never print the stored key. Its JSON output and the API
use the same row objects; the API places the array in its usual `data` field beside the
read transaction's snapshot.

The classes are `needs you`, `waits on work`, `needs a cause`, `ready`, `moving`, and
`waits on the loop`. A fixed reason table supplies the class (`class_source: "rule"`),
with a live run supplying `moving`; explicit stored waits carry `class_source: "store"`.
Unknown reasons remain verbatim and read `needs a cause`, with a mover that calls for
adding the missing history rule, not a guessed hold. A test enumerates every exported
drain reason, requires its rule by name, and builds a store holding each reason to
check that every history row has a class, reason, and mover.

**Why** is the newest decision's reason, not a fresh planner prediction. **Since** is
an absolute UTC time: the first decision of the unbroken trailing sequence with the
same action and reason. A changed action breaks that sequence even when the reason is
unchanged. The reader selects only the newest decision and the sequence's exact start
for each displayed item; neither a page size nor a time window truncates the sequence.
An item with no decision reads `waits on the loop` with **Why** `not yet planned`,
**Mover** `the next pass`, and **Since** `no pass yet`.

If the latest run has a recorded `drain.orphaned` event (an explicit loop stop), the
history row instead reads `waits on the loop` with **Why** `run ended by a stop`,
that run's id as **Mover**, and the stop time as **Since**. A later `run.resume`
event for that run withdraws the stop label, even if both events share a millisecond.
A decision recorded at or after the stop also replaces the label, unless it is the
dispatch that launched the stopped run. A hold tied with the stop therefore wins.
Signals, exit codes, and run state alone do not establish a stop. None of these
history labels changes the default face's fresh planner answer.

A run recorded as waiting in `quota_pauses` reads `waits on work` at `backend`,
with its run id, lane, backend, and reopening time in **Why**. This replaces the
item's generic explanation rather than labeling the pause an unjudged fault.
JSON adds `run_id`, `lane_id`, and `backend`. The reopening time comes from the
same reading or refusal window as the backend row; stale or failed readings show
`reopening unknown`. A requested pause that has not yet stopped the run is not a
waiting row, and a closed backend alone never establishes that a run is paused.

A landing held by a predicted conflict with the owner's edits reads `waits on work`
at `land`, with `trunk-path-dirty: ` and the conflicting paths in **Why**, and
`commit, restore, or change your edit; the landing proceeds as soon as it no longer conflicts`
as **Mover**. Its JSON row adds **waited**, a duration rounded to the nearest
second from **Since** to the read time. Other rows carry an empty **waited** value.
The terminal prints the duration after the paths in **Why**; Home shows it beside
**Since**. A different dirty path set starts a different reason sequence and a
new clock. A landed item does not appear in this view.

A replacement loop holds an item on `run-live` while a run from an earlier loop is still
alive, because stopping a loop leaves its runs alone. It reads `waits on work` at `lane`.
**Mover** says the run finishes and the loop then settles it; the operator's option is
`tillr drain stop --end-runs`, which ends the surviving runs.

A retained conflict repair that cannot be staged uses its recorded failure event
instead: **Why** includes `conflict-repair-staging-failed` and the exact staging
cause, **Mover** names the input correction that enables the next repair pass, and
**Since** is that failure's timestamp. It reads `needs you` at `land` even before
another pass records a hold decision. Completing examination clears this failure
from the waiting view without deleting its original evidence.

**Where** reports the recorded stage: queue, lane, fence, gate, land, or trunk, using
the current run's gate and refusal events and landing rows. A later hold does not erase
a recorded stage.
**Mover** names the live run, deferred item, unfinished blockers, or the first unanswered
question in the current design-document index. The index uses the same root and question
command configuration as `status` and `serve`. An unreadable or missing document index is
reported explicitly; a question hold whose question is absent from the index reads
`question not recorded`. Every hold reason resolves to a rule that names its mover; a
reason with no rule reads "add a history rule for this recorded reason". No question or
cause is invented from the reason text.

A `run-processes-live` item fault reads `needs you` with the surviving process list in
**Why** and the `clear-fault` command in **Mover**.

When the trailing `.tillr/loop/drain-*.json` records share two or more consecutive
abnormal exits for the same cause (reset by `queue-drained` or `operator-stop`), `waiting`
and `/api/v1/waiting` also emit a `loop:repeated-exit` observation row (`needs you` at
`loop`) naming the exit count, cause, first exit time, and the stop explanation's next
action.

Both faces open the store read-only and pin assembly to one read transaction. Tests
compare CLI and API rows, all table row counts, and the database bytes before and after
reading.

## What is running right now

`running` is the one command an operator runs before deciding whether to touch a live
drain. It prints three blocks:

1. **The loop and lane header** - `lanes leased: M/K` and the loop's last stop reason from
the newest `.tillr/loop/drain-*.json`. When an event was appended after that file, the
header says `stale stop record - newer run exists at seq <N>`. When the trailing
`drain-*.json` records show two or more consecutive abnormal exits for the same cause,
`running` (both text and `loop.repeated_stop` JSON) and `/api/v1/snapshot`
(`drain_summary.repeated_stop`) report the streak, its time window, and the next
action even while a newly restarted session is active.
2. **The active runs** - the lane, run, item, seat, place, title, elapsed (the viewer's clock from
the run's start), turns and spend so far, in-run loop recoveries (`RECOVERIES`, summarizing
`loop_detected` events with `action: "recovered"` by count, shape, and tokens before and
after), lease left, and the run's `.log` path. The store has no spend or recovery record
for a run until its terminal write, so turns, spend, and live loop recoveries come from the
run's own stream (`turn_end` and `loop_detected` events). A log that is not there yet, a
turn with no cost reported, or a run with no recovery shows `-`. With no live run it says
`0 live runs; lanes idle: lane-1` rather than drawing an empty table.
3. **The last five finished runs** - the outcome (`landed <sha>`, `gate-failed`,
`exited <code>`, `timed-out`, or `repeating-call: <tool> ×<streak>` for a session pi ended
for a loop), seat, in-run loop recoveries (`RECOVERIES`), duration and cost. Both active and
finished rows display each run's seat. The JSON row carries `end_cause`, `loop_recovery`
when recorded on `run.finish`, and, for a `repeating-call` cause, the `repeating_call` the
runner recorded.

The face joins three sources because no two of them suffice: the lane rows and their
`run.allocate` events (a run that is going has no `runs` row until its terminal write), the
terminal `runs` rows (a lease is cleared the moment a run ends), and the loop's own
`drain.loop` result files (the store records no loop stop). Across `running`, `lanes`,
and `serve`, liveness applies the same owner and stream evidence (`tillr-drain/presence`)
as the drain, so proven-dead local, foreign, or resumed runs and workflow nodes are not
shown as live even before a replacement loop runs. `--watch` re-renders once a
second in a terminal and appends every render when its output is a pipe; `--json` emits a
`view.running` record instead of the table.

## Performance API

All three routes use the usual `{snapshot, data}` response envelope and read one
store transaction. They do not migrate or write the store.

`GET /api/v1/perf/checks` returns `data.checks`, ordered by `check_id`. Each row
has `count` (all executions), `sample_count` (executions with valid start and end
clocks), `median_ms`, `p95_ms`, `max_ms`, `waited_ms`, and `failures`. Fast checks
are included with `budget_ms`, `overruns` (runs beyond that target in the requested
range), and `stalls`. A `stalled` check failed and passed nothing; the waiting
reasons `gate-stall-rerun` and `gate-stalled` distinguish its automatic retained-head
rerun from a second-stall item fault. Durations
are in milliseconds and keep fractional precision. The median averages the two
middle samples when the count is even. The 95th percentile uses the
nearest-rank definition: sort the durations and select position `ceil(0.95 * n)`,
counting from one. It is `null` with fewer than five timed samples; median and
maximum are also `null` with no timed samples. Plan spans are not checks. Wait
time sums disjoint recorded causes (`pool`, `writes`, `cheap`, and `after`).
`heavy` and `exclusive` are subcategories already included in `pool`, not extra
waits. Failures count the gate's `FAIL` and `REFUSED` negative judgments, not
`ERR`, `STALE`, or unknown outcomes.

Both performance routes accept optional `from_ms` and `to_ms`: nonnegative Unix
milliseconds, inclusive lower bound and exclusive upper bound. Each may appear
once; malformed, empty, repeated, reversed, or equal bounds return HTTP 400
`bad-query`. Omitted bounds are unbounded. Check ranges select by the check's
start, item ranges by the run's start; an execution without a start clock is
included only when both bounds are omitted. An empty range returns an empty
array, not an error.

`GET /api/v1/checks/{id}` returns `data.check_id` and `data.executions`: every
stored execution of that check, ordered by start and span id, with its `run_id`,
`item_id`, `verdict_id`, `tick_id`, `duration_ms`, and the same span fields as the
run's gate route. Encode slashes in check ids, for example
`/api/v1/checks/gate%2Fpython3`. Missing clocks give a `null` duration; a missing
run or item association gives a `null` item id rather than dropping the execution.
An unknown check returns HTTP 404 `check-not-found`. A store without the
check-measurement table returns HTTP 503 `table-absent`, not an empty measurement.
Malformed recorded waits on `/api/v1/perf/checks` return HTTP 503
`store-unreadable`; the check-detail route preserves the raw wait record.

`GET /api/v1/perf/items` returns `data.items`, ordered by `item_id`. Each row
contains `run_count`, `usage_tokens`, `cost_usd`, and `lower_bound: true`.
A **lower bound** here means the sum of recorded usage only, not an estimate of
missing usage or a claim that the backend reported its full spend. A total is
`null` if no run recorded that quantity; recorded zero remains zero.
`unrecorded_runs` counts runs with neither tokens nor cost, while
`tokens_unrecorded_runs` and `cost_unrecorded_runs` also expose partially reported
runs. Runs with no item association are not assigned to an invented item. Ended
runs contribute their recorded usage just like finished runs; a face that left
no terminal record contributes an unreported run after its lease is reclaimed.
The snapshot header includes `unreported_runs` and `cost_unreported_runs`, and
prints the latter beside the summed price even when some runs reported a price.
Designer sums likewise disclose missing prices beside the reported sum.

Pass responses and the passes command separate `spend_started_in_loop` from
`spend_carried_over`: measurements from work this loop started, and from earlier
loops' workers settled by this pass. Both carry a count of wholly unreported runs
and field-specific missing counts. A pass with no measurement remains
`null`, rather than acquiring an invented zero.

## Designers and review replies

The **Designs** page lists documents named by the store. Each document's page shows
its last designer's session, cache expiration time, measured context size, handled
batches and summed recorded cost. Missing measurements stay visibly unknown.
The item's design-document pane shows the same designer record.

The arrival counts distinguish comments changed within the selected session's cache
lifetime, after it, and comments with no session to resume. Unmeasured arrivals are
separate rather than silently counted as late. Use these counts when choosing
`comments.refresh_hours`. Retrying staging does not add another arrival record.

A comment item's page shows the session-choice reason, threads and replies. A reply
waits on the served checkout before its file is written and stays `written` while
in the inbox. After the file disappears, the loop reads Vantage's review interface:
`delivered` means an agent turn answers the reply's round, `dropped` means the comment
is absent, and `not confirmed` means the comment remains without that answer.
A failed read changes nothing; confirmation never holds the item open.

The loop receives its Vantage address and repository name at startup, not through
another settings read. With neither provided, written replies stay `written` and the
page says replies are not being confirmed. These pages only read loop-owned records:
`GET /api/v1/designs` supplies designers and arrival counts, while the item
and document routes carry their comment and designer details.

## Partly built designs and the questions each task waits on

A routed design's companion tasks (items that name the design and carry the `item-<slug>-`
id stem) each wait on their own open questions, recorded by `tillr-item wait-question` and
the companion plan. The faces show it without writing anything
([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-per-step-question-holds.md), Section 4):

- `tillr view waiting` and `GET /api/v1/waiting`: a question-held task row reads
  `question-open: waits on <doc>#<id> ("title") - reason`, with `Mover` `owner; answer <refs>`.
  Rows gain `question_refs` (task) and `rollup` (the design's own `item-design-*` row).
  The parent row's why reads `waits-on-pieces: 2/5 landed, 1 draining (t3), 2 waiting on
  questions (t4 -> a, t5 -> b)`, or `question-open: partly built (...)` once only
  held tasks remain.
- `tillr view status`: item records gain the same `question_refs` and `rollup`; the text
  prints `partly built: ...` and `waits on: ...` under the item.
- `tillr view waiting --by-roadmap [--json]` and `GET /api/v1/roadmap`: one entry per design
  the mirrored roadmap links in its spine, in the sync's order.

JSON shapes:

```text
question_refs: [{"ref": "<doc>#<id>", "title": "...", "reason": "..."}]   (title, reason omitted when empty)
rollup: {"design": "<doc>", "total": 5, "landed": 2, "draining": 1, "waiting": 2,
         "tasks": [{"item_id": "...", "state": "...", "questions": [question_refs...]}]}
GET /api/v1/roadmap data: {"entries": [{"position": 1, "design": "<doc>",
         "status": "partly built" | "built" | "not planned", "summary": "2/5 landed, ...",
         "rollup": rollup | null, "waiting": [{"item_id", "state", "questions": [...]}]}]}
```

A task with no recorded waits is a legacy item and shows no `question_refs`. The snapshot's
items carry neither field. The observatory's Home and Items pages read their rows through
`fetchWaiting`, which calls `GET /api/v1/why` (the drain's own `why` answer, whose rows name
the task questions `question_holds`), not `/api/v1/waiting`; the pages draw a row's `rollup`
as a segmented landed / running / waiting bar that expands to the design's tasks, and each
question as an `#OQ-*` chip linking into Vantage. Only `tillr view waiting` and
`GET /api/v1/waiting` carry `question_refs` and `rollup` from this program's own reading of
the recorded waits. The Roadmap tab (`/roadmap`) reads `GET /api/v1/roadmap`.

### Question-wait overrides under `--write`

Read-only, these views have no control that changes a task's waits. Under `serve --write`,
each question-held task (its own row, and its line in an expanded design bar) gains a
**reason** field and **Release `<OQ-id>`** (one per question), **Release all** (when it
waits on more than one) and **Hold** (with a `<doc>#<id>` field) buttons. Every button stays
disabled until a reason is typed, because the server and `tillr-item wait-question` both
require one. A click posts `POST /api/v1/items/{id}/question-wait` with exactly one of:

```json
{"op":"drop","ref":"<doc>#<id>","reason":"..."}
{"op":"none","reason":"..."}
{"op":"add","ref":"<doc>#OQ-id","reason":"...","quote":"optional: an unmarked heading's question"}
```

The server checks origin, content type and size as for placement, then refuses a body with
unknown fields, an unknown `op`, a missing or ref-less `<doc>#<id>`, a `quote` on anything
but `add`, or an empty or blank `reason` (400 `bad-request`, message `reason is required`).
It then runs `tillr-item wait-question --item <id> --reason <reason> --by owner` with
`--drop`, `--none` or `--add` (and `--quote`), which records the row in
`item_question_overrides`; an unknown item is 404 `unknown-item`. The page refetches its rows
after a recorded change and shows the server's message after a refusal.

## What it refuses

- **A failed `serve` open is retried on the next API read.** After repairing or creating
  the store, **Read it again** reaches it without a server restart. An interrupted
  rollback-mode writer is diagnosed as `SQLITE_READONLY_ROLLBACK` (extended code 776)
  with `tillr-store recover --store <path>` as the remedy; this face never performs
  recovery or changes journal mode itself. A healthy read-only handle is retained.
- **A store it cannot read** - reported as the version or the path it found, never as an
  empty board.
- **A subject that is not there** - a negative answer with a record, not an error.
- **A database on a stream source** - the two sources are distinct and a caller names one.

## Test

`go test ./...` in this directory builds the binary and drives the faces against a scratch
store, a records file and a served instance; the front end's own suite lives under
`web/` and runs on Node.
