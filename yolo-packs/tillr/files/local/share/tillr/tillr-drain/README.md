# tillr-drain - the pass, and the loop that advances items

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

`tillr-drain` turns store state into per-item successor decisions and, as `loop`, carries
them out unattended. It reads items, lanes and runs from the tillr store (the SQLite file
at `<root>/.tillr/state.db`) and never judges work itself: the gate, the lander and the
verdict are programs the caller names.

The words this document uses:

- An **item** is one piece of queued work with criteria. A **run** is one execution of a
  harness (the agent program an adapter starts) for an item.
- A **pass** visits items in queue order and applies at most one transition per item.
- A **lane** is a worktree the loop stages work in, under `<root>/.tillr/items/<lane>/`
  by default (or `<root>/.tillr/lanes/<lane>/` on an existing checkout where
  `<root>/.tillr/lanes` already exists, unless `--lane-root` overrides it).
- A **seat** is a workflow role such as `build` or `design`; a **backend** is the execution
  service the backend policy maps a seat to.
- A **candidate** is the committed change a run leaves in its lane. The **trunk** is the
  branch `main`.
- A **hold** is a recorded reason an item cannot advance; its **mover** is the question,
  item, run, lane or operator action that can advance it.
- An **examination** is the loop settling or judging one finished run.

The faces, each of which prints its own flags with `--help`:

- `plan` computes one pass and writes its decisions to the file the caller names. It writes
  nothing else. `once` plans the same way, records the decisions in the store's `dispatches`
  table, and hands each run request to the `record-sink` runner.
- `loop` is the unattended supervisor. It requires Linux, even for `loop --check`, which
  validates flags, settings, policies, step programs and any required store migration
  without starting a pass. On other systems both exit 4 before writing startup state:
  the loop cannot yet establish process ownership for recovery. On macOS, run the loop
  in a Linux VM. You can still use `tillr-store init` and `tillr-store check` natively.
- `why` explains every item's position and mover; `policy` prints the backend policy in
  force; `workflow check` validates workflow files. `context status` lists Tier-2 cached
  nodes and lag/count metrics, `context show <node_id> [--param k=v]` renders the exact
  cached body plus live delta a seat receives, and `context compact [<node_id>]` enqueues
  an explicit refresh. Each subcommand supports `--help`, and status/show/compact support
  `--json`.
- `profile` manages seat profiles in the per-user configuration directory. Bare `profile` is
  `profile list`, which names the directory and which of `$TILLR_CONFIG_DIR`,
  `$XDG_CONFIG_HOME` or `$HOME` chose it, validates every `backend-policy.<name>.json`
  file in full, and marks each `active`, `ready`, `held` or `invalid` beside its summary
  (malformed file names are listed as ignored). `profile show [<name>]` prints the active
  profile, or the named one even when held, with its seat routing, escalation ladders and
  quota settings; both `list` and `show` are read-only and take `--json`.
  `profile use <name> [<name>...]` (or `profile use --file <path>`) validates the target
  profile(s) or file (refusing held, example, or invalid targets with exit 2 without touching
  the store), records `seat_profile` in `drain_runtime_config` in `.tillr/state.db` with a
  `drain.config-changed` event, and switches a running loop at the next pass boundary.
- `retry`, `clear-fault`, `acquit`, `answer-condition`, `examine`, `set-aside` and `restage-lane` are the operator's acts on a
  held item. `answer-condition` records one clearing fact for a named outside condition and releases every item waiting on it in one transaction. `split` files a design seat's division of a request into parts.
- `method` manages recorded working methods (`method list`, `method record`,
  `method promote`, and `method retire`), projecting between the tracked
  `[working_methods] file` (`config/tillr/working-methods.md` by default) and
  `.tillr/state.db`. By default, landed worker-reported methods activate
  immediately in `.tillr/state.db` (`worker_activation = "active"`) while
  promotion to `[working_methods] file` stays an explicit operator action,
  cold briefs include active path-overlapping and repository-wide methods capped
  at `2 KiB` (`brief_scope = "all"`), and a repeat `OBSTACLE: tooling` from an
  informed worker demotes unpromoted store notes to `suspect` immediately while
  keeping tracked methods `active` with a contested warning until updated or
  retired (`failure_demotion = "suspect"`).
- `stop`, `restart` and `scale` act on a running loop. `resume` continues one run in its own
  session. `alloc` caps how many runs a backend, seat or kind of work may hold at once on this
  checkout ([live caps](#live-concurrency-caps)). `config` reads the runtime settings (see below).
- `push`, `ci-status`, `live-run`, `accept-rewrite`, `rewrite-history`, `acknowledge-patch-move` and `sweep-refs` act on the trunk's
  publication, its hosted CI status, owed post-landing live checks, its history and tillr's refs. `probe-backend` records a smoke check of a
  backend.
- `why` also prints a grouped `conditions:` section when open items wait on outside conditions, and prints one `hosted ci <target>:` line per target when a `[[ci.target]]` is configured or a CI event exists: the latest
  completed run's conclusion, commit, workflow, URL and failure signature, the commits published since that run, and an active probe
  error. The Observatory shows the same in its snapshot's `hosted_ci`. Both read through `hostedci` and write nothing. When a worker is
  staged for an item linked to a failed `drain.ci-run` (an `alert_item_links` row to a `ci-run-failed` episode, or a `ci:<target>:<workflow>:<signature>`
  dedup key), the scrubbed log is copied to `ci.logs/<commit>-<run>.log` in the run's durable directory and the brief names that copy, so
  the worker never reads `.tillr/`.
- `boundary snapshot` and `boundary check` record the write boundary before and after a run
  and compare the pair.

The design that divides this surface into `--help`, this README and the composition
skill is [`docs/reference/tillr-distribution.md`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-distribution.md).
Positions and transitions are defined in the
[drain successor reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-drain-successor.md).

## Moving an existing checkout to `.tillr/items`

When `--lane-root` is omitted, `loop` (along with `resume`, `examine`, `set-aside`,
and `tillr-view`) defaults to `<root>/.tillr/items`, unless `<root>/.tillr/lanes`
already exists, in which case it keeps `<root>/.tillr/lanes` so live runs are not
stranded. To move an existing checkout to `<root>/.tillr/items`:

1. Stop the loop cleanly with no run live (`tillr drain stop` and wait for it to exit).
2. Start the loop again with `--lane-root <root>/.tillr/items` (or move/remove the old
   `<root>/.tillr/lanes` directory once no live run remains so future default invocations
   also choose `<root>/.tillr/items`).

Candidates that were held are staged again in their item directories from their pins.

## Moving a running loop onto new code

Start the drain and observatory from the `just tillr-build` bin directory.
After a tillr landing the loop runs `just tillr-roll --no-request`, then requests restarts; under after-merge proof, the proof runner owns the suites.
The drain starts work on free lanes while an in-place restart waits for a gate or landing. Replacement leaves live workers on their original leases; a refusal leaves the old loop running.
After a manual commit, run `just tillr-roll` (in-place) or `just tillr-restart` (rebuild HEAD, restart keeper and loop).
Pack launchers use a separate install: run `yolo host apply --assert` before requesting a restart.

## Standalone invocation

```sh
tillr-drain plan
tillr-drain once
tillr-drain loop
tillr-drain resume --run <run-id>
tillr-drain push --root <repository>
tillr-drain mechanic-logs --proof
tillr-drain mechanic-suite --item <item-id> --module <module>
```

`plan` is the read-only half an external caller composes against its own reporter. `loop`
is the whole service and needs the gate, land and verdict programs named, or a store
definition whose hook program supplies them
([step-program argument contract](#step-program-argument-contract)).

Interrupting `resume` or `once` stops that command, not its worker. The run face (the
`tillr-run exec` process the drain started) runs in its own process group, finishes, and
writes its terminal record; the next loop settles it.

### Exit codes

Every face answers with the suite's record contract (`tools/tillr/record/exit.go`): 0 for
completion, 1 for a completed negative decision, 2 for a usage error or malformed input, 3
for an incompatible store, 4 when an external dependency prevented a decision, and 5 for an
internal fault.

`loop` maps its stop reason through `StopExitCode`. `queue-drained` (only with
`--exit-when-drained`: nothing is dispatchable and no run is in flight) and `operator-stop`
(SIGINT, SIGTERM or `tillr drain stop`) exit 0. `lanes-leased` (nothing is dispatchable
because a lane is leased with no expiry by another owner) exits 1. A `fault`
([which faults](#faults-that-stop-the-whole-loop)) exits 5. `restart --wait` exits 1 when
the loop refuses the request, and `resume` exits with the run's own nonzero exit code.

### Files and environment

Read:

- `<root>/config/tillr/backend-policy.json` (or the `--policy` file), `gate-policy.json`,
  `deny-list.json`, `commands.json` and `workflows/` in the same directory, and
  `plan-guidance.md` when present.
- `<root>/.tillr.toml`: shared repository settings in the tables `lanes` (protected paths and
  environment only; lane counts are machine-local), `push`, `roll`, `comments`, `workflows`,
  `prose`, `sync`, `candidate_size`, `preservation` (untracked-file bounds of a lane save: 256 files, 2 MiB a file, 16 MiB in all) and `ci` (`[[ci.target]]`).
- The installed `tillr-run` brief template (`$TILLR_INSTALL_ROOT/tillr-run/backends/brief-template.md`, or `tools/tillr-run/backends/brief-template.md` when run from tillr's source checkout; or the `--brief-template` file), from which staging renders each brief.

Written:

- The store, and `<store>.loops/*.present`, a presence file each loop holds open for writing
  while it runs.
- `<root>/.tillr/loop/`: one record per loop (`drain-<first>-<last>.json`), one directory
  per run, `backend-policy.json` and `backend-policy-changes.jsonl`.
- `<lane root>/<lane>/`: the worktree and, beside it, `brief.md`, `session-id`, `fence.txt`,
  `base_sha`, `target` and `brace-literals`. The loop also keeps its own directories under
  the lane root: `.requests/`, `.fixers/`, `.rolling/`, `.replay/` and `.revert/`.
- In the Git common directory: `tillr-loop.lock`, the heavy runner's files beside
  `tillr-gate/`, and refs under `refs/tillr/`
  ([ref lifetimes](#ref-lifetimes-and-backlog-cleanup)).

Environment the drain reads: `TILLR_INSTALL_ROOT` (absolute path to tillr's installed modules), `TILLR_SQLITE_TRACE` (`1` traces store statements),
`TILLR_RESTART_REQUEST` and `TILLR_RESTART_FROM` (set by an in-place restart),
`CLAUDE_CODE_DISABLE_DEFERRED_TOOL_RESUME` ([landing calls](#landing-calls)). It marks every
process of a run with `TILLR_RUN_ID` and `TILLR_LOOP_STORE` (the canonical store path), and
hands a rolling program `TILLR_GATE_SPANS_OUT`.

## The loop's steps

At startup the loop takes the repository's loop lock, records its session, checks every step
program's arguments, rechecks lanes (staging only configured desk lanes; ordinary and express
items stage `<lane root>/<item-id>/worktree` at dispatch), and recovers runs whose owning loop
is gone. Then it
repeats, waking on a store notification, a lane release, a trunk move, or the
`--fallback-poll` interval:

1. **Read the policy.** A changed `--policy` file is checked and, when valid, becomes the
   policy in force ([backend policy changes](#backend-policy-changes)).
2. **Sync the documents.** At a new trunk commit the loop runs `tillr-item sync` (the
   `--item-bin` binary) and refreshes the open-question index. Passes at the same commit
   reuse both. A block with a finding holds its item; a sync that cannot run at all is a
   fault.
3. **Observe the trunk.** The tip is compared with `trunk_history`
   ([Git movement](#git-movement-and-run-convictions)).
4. **Probe quota** for backends whose reading is stale
   ([backend quota admission](#backend-quota-admission)).
5. **Reap and reconcile.** Lanes whose examination is recorded done are reclaimed, held
   candidates release or reclaim lanes, and refs are cleaned.
6. **Plan.** The planner computes each item's position and transition: `dispatch`, `retry`,
   `settle` or `judge` when work can advance, and `none` with a reason otherwise.
7. **Claim and stage.** A dispatch claims its lane, backend and attempt in one store
   transaction, then stages the lane: worktree, base commit, brief, fence and session id.
8. **Run.** The loop starts `tillr-run exec` for the request inside a boundary bracket (a
   snapshot of refs and worktrees before and after).
9. **Settle.** The finished run is classified, its boundary checked, and its ending routed:
   a candidate, an obstacle, a refusal or a continuation.
10. **Judge.** A candidate passes the deny-list check, any opted-in judgment, and the gate
    program.
11. **Land.** A passing candidate goes to the land program; the verdict program then
    records the item's criteria.
12. **After the landing** the loop triggers the after-merge heavy run, any roll, and any
    push the repository's settings ask for.

Dispatched runs and examinations proceed independently; the loop does not wait for a batch
to finish. When nothing is dispatchable and no run is in flight it prints the held count
and the first five items with their reasons once, then waits. After consecutive
infrastructure failures it waits `--backoff-base`, doubling to a five-minute cap; that is a
wait, never a stop.

## State invariants

- **`plan` writes nothing.** A preview that moved state would make "what would happen" and
  "what happened" the same question.
- **The loop owns the order and the stopping conditions, never a step's judgment.**
- **There is no pass, spend or token budget.** The pile is the only throttle. The loop is a
  daemon unless `--exit-when-drained` is given.
- **A held lane is never reported as a drained queue.** `lanes-leased` and `queue-drained`
  are different answers.
- **A seat is a role, not a model.** An item names a seat and never a model ID. If the
  active policy does not map the seat, the item waits as `seat-unmapped` while the loop
  continues with other items. The hold names the seat and policy file. It clears when the
  operator puts a policy that maps the seat in force; no default backend fills a named
  seat. If the seat's backend is closed, the item also waits.
- **An adapter's refusal of a brief is the brief's fault, not the backend's.** An adapter
  that prints `run-<adapter>: refused: <reason>` and exits 2 classifies as `refused`: no
  backend is closed, and the item is held as `adapter-refused` until
  `tillr drain clear-fault`. An exit 2 without those words is an infrastructure failure.
- **A run id carries one counter and a bounded stem.** The second and later restart, fresh
  session or interruption of one node is `<id>-<count>-<kind>`, and a digest bounds the stem
  so every run id stays under 120 characters.
- **Shares choose the backend for new work.** Neither shares nor item overrides send an
  infrastructure-failed run to another backend.

## Pass observations and report identity

The input kind is `drain.pass`. Its payload needs no `now` or `available_lanes`: the
envelope's creation time supplies the observation time, and registered lanes are offered in
lane-id order. A caller may supply those fields, and `max_dispatches`, for a simulation;
reaching the cap simulates `no-lane`. The live loop supplies no cap. Each plan record prints
`position` and `transition`. A missing usable policy is a fault, not an item hold.

An applied pass receives a store-counted **generation**, the ordinal defined by the
[trigger and generation model](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-drain-successor.md#generations-timing-and-the-trigger-loop).
An empty pass allocates none. Timing lives in `drain_passes`, whose `tick_id` column carries
the generation: `claim_ms` measures from the later of item readiness and lane availability
to the completed claim, and `stage_ms` records staging separately. `gate_ms`, `land_ms` and
`gate_count` measure ordinary candidates only; a change to the gate runner proves its own
suite before merging
([the runner-change rule](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate.md#affected-go-tests-before-the-merge))
and is recorded apart as `runner_gate_ms`, `runner_land_ms` and `runner_gate_count`.

Loop reports are named by their inclusive first and last generations: `drain-1-3.json`
holds record id `loop-1-3`, and `drain-0-0.json` is a loop that applied no generation. An
existing `drain-0-0.json` is archived to `drain-0-0-<unixNano>.json` before the new one is
written. On exit the loop reports the spend it accumulated, separating work it started from
earlier loops' runs it settled; a sum that omits a measurement is labeled a lower bound.

## The commit a new lane starts from

The gate policy's `lane_base` defaults to `green`. Under `green`, a new dispatch records
and stages the commit at `refs/tillr/green`, the
[green pointer](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate.md#after-merge-proof-and-the-green-pointer) that
names the last proved trunk commit. With `tip` it stages the trunk tip. This repository
sets `lane_base` to `tip` in
[`config/tillr/gate-policy.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/gate-policy.json) while keeping `green`
as the program default for repositories with no setting. Whenever a non-fixer lane's base
is not the proved commit, the worker's brief warns that the base is unproved and may carry
red tests unrelated to the change, and instructs the worker to report such a failure as a
`trunk` obstacle instead of fixing it inside the item. A trunk fixer (the generated item
that repairs a red trunk check) always starts from the tip.

- **A finished blocker must be proved.** Under `green`, a dependent item waits with
  `trunk-unproved` until the green pointer contains its blocker's landing.
- **The lane carries the item's own block.** When the green pointer holds another version
  of the item's document block, or none, the claim cuts the lane from the oldest trunk
  commit after green that carries the tip's version.
- **A stale base is the drain's fault, not the item's.** When a worker reports `blocked`
  and a trunk commit after its base carries the dispatched block, or a blocker landing its
  base lacks was recorded before the dispatch, the loop records `drain.stale-base` and
  treats the run as interrupted.
- **With no pointer** the dispatch uses the tip and the loop reports that choice once. An
  invalid pointer, or one outside trunk history, is an error.

The decision is recorded in the dispatch's `base_sha`.

## Express lanes

The [saved-idea rule](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/observatory-actions.md#the-saved-idea-item)
names **express work**: a saved idea, a [filed request](#filed-requests) with
`--express`, and an item whose block sets `express="true"`. Reserve express for
[exceptional repairs](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#27-express-is-for-exceptional-repairs-only). Express work runs in its own
item directory (`<lane root>/<item-id>/worktree`) outside the ordinary `--max-agents`
(`--lanes`) running-agent limit, and no running work is stopped to make room.

Express capacity is a machine-local runtime target, not a `.tillr.toml` setting. Use
`tillr drain scale --root . --express N`; `scale` saves `express_lanes` in
`<root>/.tillr/state.db` (`drain_runtime_config`) and names that path in its output. A positive
`N` caps concurrent express agents; an express item past the cap holds on `agent-limit` until
one finishes, independently of the ordinary limit. Zero stops new express starts. Without a
saved target, express capacity defaults to `ceil(ordinary_lanes * 0.5)` with a floor of `1`
(`DefaultExpressRatio = 0.5`, `DefaultExpressFloor = 1`). Repository-shared `[lanes] protected_paths` and
`[lanes.env]` remain valid `.tillr.toml` settings. Review-comment work stays at its document's
[desk](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-designer-sessions.md#the-desk), a lane assigned to that
document, and never waits on the ordinary limit. A running comment desk borrows an idle
express slot first (an `express-*` lane with named lanes, one of the `n` with item
directories), so an express item can wait behind it; once every express slot is busy, comment
desks still start, bounded only by `comments.max_running`.

## Live concurrency caps

Three optional cap maps hold new claims, never cancel work: `backend_caps` (every active run on
a backend, including parallel children), `seat_caps` (every active run under a seat, across
backends) and `work_caps` (every active item or run of a workflow such as `scouted-design@v1`,
or the built-in kinds `fixer` and `mechanic`). An absent key is uncapped. A lowered cap leaves
running work running; only new claims wait, with the hold reason `backend-capped`,
`seat-capped` or `work-capped`.

The baseline lives in the tracked backend policy, beside the backends and seats it governs:

```json
{
  "backend_caps": {"claude-med": 2},
  "seat_caps": {"build": 14},
  "work_caps": {"scouted-design@v1": 2, "fixer": 1}
}
```

Every key must be declared: a backend in the policy's `backends`, a seat the policy maps or
the seat catalog declares, and a work key that is `fixer`, `mechanic`, or a `name@vN` workflow
the checkout defines under `config/tillr/workflows/`. A policy with an undeclared key does not
load.

A checkout's temporary throttle goes in its machine-local store, not a tracked file:

```text
tillr drain alloc (--root DIR | --store PATH) [--backend NAME=VALUE] [--seat NAME=VALUE] [--work NAME=VALUE] [--json]
```

`VALUE` is a number of zero or more, `none` (no cap, even where the policy sets one) or `reset`
(the policy's baseline again). Repeat an option for several keys; a key may appear once per
command. Each option is checked before anything is written: an undeclared name, a repeated key,
a bad value, or no option at all exits `2` and writes nothing. `reset` alone accepts an
undeclared name, so a stale override can be removed. Two commands that change different keys
of one map both keep their change. The override is saved in `drain_runtime_config` in
`.tillr/state.db`, with one `drain.config-changed` event per changed map.

A zero pauses new claims on its key everywhere caps are checked, while runs already running
on it finish. `tillr drain config` prints each map's keys with the effective cap and its source
(`operator` or `policy`); `config --reset alloc` clears the overrides so the policy's caps show
again. If the policy cannot load, `config` still shows the stored overrides and says why the
baseline is missing.

## Backend policy changes

Each seat names one backend unless it gives explicit shares to every backend it lists. An
unshared multi-backend list is refused with the seat's name. The keys `preference`,
`max_failovers` and `red_cap` are accepted and ignored
(`TestLegacyPreferenceAndFailoverBudgetAreIgnored`). `read_only_seats` and `seat_purposes` come from `<root>/config/tillr/seats.json` when that
catalog exists (ignoring any inline blocks in the policy file, requiring every catalog seat
to be mapped in `seats`, and marking any extra mapped seat as unused); without
`config/tillr/seats.json`, the policy carries both blocks inline. Workflow loading refuses an
`access: write` node on a read-only seat with `workflow-read-only-seat-writes`.

At the start of each pass `loop` reads its `--policy` file and compares its SHA-256 with the
previous reading. The startup checks must pass before the new content becomes the policy in
force. Every dispatch planned from that pass uses it; a running request keeps its backend
and command. Invalid or unreadable content prints the startup refusal and leaves the
accepted policy in force, and `tillr view waiting` shows one policy warning row until a
valid reading. Each changed reading is appended to
`.tillr/loop/backend-policy-changes.jsonl` with the previous, new and accepted hashes, and
the accepted policy is kept in `.tillr/loop/backend-policy.json`.

`tillr drain policy` prints the accepted snapshot without activating disk edits. Before a
loop has recorded a policy it refuses. Both `tillr drain policy` (text and `--json`) and the
loop's `loop: start-options:` startup line report each effective start value and where it came
from.

## Loop start defaults and precedence

Standing options for `tillr-drain loop` can be set once in environment variables (such as a
jail's environment settings) or in the repository's `.tillr.toml` under `[drain]`, instead of
passing them on every start or restart command.

### Order of precedence (highest first)

1. **Command-line option** (`option`) on a fresh start (`--policy`, `--profile`, `--profiles`,
   `--lanes`, `--max-agents`, and the rest). On a fresh start, `--lanes` / `--max-agents` also
   updates `ordinary_lanes` and `--policy` / `--profile` / `--profiles` updates `seat_profile`
   in `drain_runtime_config`.
2. **Saved runtime target** (`saved scale target` / `operator` `seat_profile`) in `.tillr/state.db`
   (`drain_runtime_config`, set by `tillr drain scale` and `tillr drain profile use`). On an
   in-place `exec` restart (`TILLR_RESTART_REQUEST` set), the saved target outranks the
   inherited boot flags.
3. **Repository `.tillr.toml`** (`.tillr.toml`), for shared settings under `[drain] <snake_case>`
   (plus existing aliases `[brief] template`, `[worktrees] max_count`, and
   `[worktrees] disk_budget_bytes`). Ordinary and express lane counts describe one machine;
   use `tillr drain scale` to save their targets in `.tillr/state.db` rather than committing
   them in `.tillr.toml`. `[drain] max_agents` and `[lanes] express` remain accepted; the
   retired `[drain] lanes` key is refused as an unknown key.
4. **Environment variable** (`environment variable`), including `TILLR_DRAIN_LANES` and
   `TILLR_DRAIN_EXPRESS_LANES` for machine-local lane counts.
5. **Per-user defaults** (`user-default`) in `<config-dir>/drain.json`: `ordinary_lanes`
   (or its `lanes` alias) and `express_lanes`. These fields may sit beside `profile` or
   `profiles`, or the file may contain only lane defaults.
6. **Built-in default** (`built-in default`).

Within any single rung that offers both a policy file path and a profile selection (`--policy` /
`--profile` / `--profiles`, `[drain] policy` / `[drain] profile` / `[drain] profiles`,
`TILLR_DRAIN_POLICY` / `TILLR_DRAIN_PROFILE` / `TILLR_DRAIN_PROFILES`), `policy` wins over
`profile` and `profiles`. Setting both the single profile and the profile list in the same rung
is refused with exit 2 (in the environment, when they disagree). Every profile named in a list is
loaded and validated at startup and `--check`; any missing or invalid entry stops startup with
exit 2. When a higher rung sets an option, lower rungs for that option are not consulted. An active
`TILLR_DRAIN_<OPTION>` variable or `.tillr.toml` key with a value the option would refuse stops
the start with exit 2 and names the source and the value; it is never skipped.

For the policy, `loop` resolves a seven-rung lookup order:

1. Command-line option (`--policy`, `--profiles`, `--profile`).
2. Stored `seat_profile` in `drain_runtime_config`.
3. Repository `.tillr.toml` (`[drain] policy`, `profiles`, `profile`).
4. `TILLR_DRAIN_*` environment variables (`TILLR_DRAIN_POLICY`, `TILLR_DRAIN_PROFILES`, `TILLR_DRAIN_PROFILE`).
5. `<config-dir>/drain.json` (`user-default`), holding `{"profile": "<name>"}` or
   `{"profiles": ["<name>", ...]}` and optionally `ordinary_lanes` (or `lanes`) and
   `express_lanes`; lane-only files do not select a profile. A malformed file or a missing,
   held or example profile target stops the start with exit 2, and an absent file skips the rung.
6. The sole valid, non-held, non-example `backend-policy.<name>.json` in `<config-dir>`
   (`sole-profile`); zero or two or more such files skip the rung.
7. `<root>/config/tillr/backend-policy.json`.

Both per-user rungs (5 and 6) only read `<config-dir>`. A start prints one stderr line naming the policy file, the rung that chose it, and
the rungs above it that named nothing (`--check` prints it too). With no usable policy, or when an
active rung fails, the start exits 2 and lists every rung with what it found.

A profile with a `hold` block (`reason`, optional `depends_on`) and any policy with
`"example": true` are refused with exit 2 by `loop` (including `--check`) and `examine`, whichever
rung selected them; `why --policy` still loads an example policy read-only. A profile's one-line
description is its `summary`, falling back to `about`.

`tillr-drain keep` and `tillr-drain keep --restart` pass `TILLR_DRAIN_*` through unchanged
and supply default `--gate`, `--land`, `--verdict`, and `--brief-template` flags only when not
already set in `extra`, `.tillr.toml`, or `TILLR_DRAIN_*`.

### Uniform naming, relative paths, and excluded options

Every included `--<option>` maps mechanically to `TILLR_DRAIN_<UPPER_SNAKE>` (replacing `-`
with `_` and uppercasing) and `[drain] <snake_case>` (replacing `-` with `_`):

- **Included (26 options):** `--exit-when-drained` (`TILLR_DRAIN_EXIT_WHEN_DRAINED`),
  `--store` (`TILLR_DRAIN_STORE`), `--max-agents` (`TILLR_DRAIN_MAX_AGENTS`), `--lanes`
  (`TILLR_DRAIN_LANES`), `--worktree-count` (`TILLR_DRAIN_WORKTREE_COUNT`),
  `--worktree-disk-budget` (`TILLR_DRAIN_WORKTREE_DISK_BUDGET`), `--max-concurrent-triage`
  (`TILLR_DRAIN_MAX_CONCURRENT_TRIAGE`), `--lane-root` (`TILLR_DRAIN_LANE_ROOT`),
  `--backoff-base` (`TILLR_DRAIN_BACKOFF_BASE`), `--fallback-poll`
  (`TILLR_DRAIN_FALLBACK_POLL`), `--no-notify` (`TILLR_DRAIN_NO_NOTIFY`), `--policy`
  (`TILLR_DRAIN_POLICY`), `--profile` (`TILLR_DRAIN_PROFILE`), `--profiles`
  (`TILLR_DRAIN_PROFILES`), `--run-bin`
  (`TILLR_DRAIN_RUN_BIN`), `--item-bin` (`TILLR_DRAIN_ITEM_BIN`), `--brief-template`
  (`TILLR_DRAIN_BRIEF_TEMPLATE`), `--gate` (`TILLR_DRAIN_GATE`), `--land`
  (`TILLR_DRAIN_LAND`), `--verdict` (`TILLR_DRAIN_VERDICT`), `--replay`
  (`TILLR_DRAIN_REPLAY`), `--heavy-gate` (`TILLR_DRAIN_HEAVY_GATE`), `--rolling`
  (`TILLR_DRAIN_ROLLING`), `--fixer-gate` (`TILLR_DRAIN_FIXER_GATE`), `--questions-cmd`
  (`TILLR_DRAIN_QUESTIONS_CMD`), and `--questions-index` (`TILLR_DRAIN_QUESTIONS_INDEX`).
  `TILLR_DRAIN_EXPRESS_LANES` has no loop flag and configures the express count directly;
  `[lanes] express` is the repository setting for the same count.
- **Excluded (4 options):** `--check` (validation-only exit), `--migrate-owner-questions`
  (one-shot migration exit), `--now` (injected RFC 3339 test clock), and `--root`
  (checkout selector).
- **Relative paths in `.tillr.toml`:** Because `.tillr.toml` is tracked repository content,
  path-valued `[drain]` keys (`policy`, `brief_template`, `store`, `questions_index`, and
  `lane_root`) must be clean repository-relative paths outside `.git` (no absolute paths or
  `..` traversal) and are resolved relative to `--root`.

## Seat backend shares and selection

To spread fresh dispatches across backends, give every entry of a seat a positive numeric
`share`:

```json
{
  "seats": {
    "build": [{"backend": "claude", "share": 3}, {"backend": "pi", "share": 1}],
    "review": {
      "backends": [{"backend": "claude", "share": 1}, {"backend": "pi", "share": 1}],
      "pick": "round-robin"
    }
  }
}
```

Each named backend needs a row in the policy's `backends` map. Tillr resolves `adapter` in
this order:

1. **Built-in adapter names** (`run-pi`, `run-claude`, `run-agy`, `run-muse`): resolved
   directly to tillr's installed executable under `$TILLR_INSTALL_ROOT/tillr-run/backends/`
   (or `<checkout>/tools/tillr-run/backends/` on a direct source invocation), independently
   of the backend key. A missing installed executable is an error, not a `PATH` lookup.
2. **Absolute paths**: used as given.
3. **Relative shipped adapter paths** under `tools/tillr-run/backends/` (for example,
   `tools/tillr-run/backends/claude/run-claude`): resolved first under the operated
   repository root (`<root>/<adapter>`), then against tillr's installed backends directory
   (`$TILLR_INSTALL_ROOT/tillr-run/backends/<rest>`, or `<checkout>/tools/tillr-run/backends/<rest>`
   on a direct source invocation) when the operated repository has no file at the relative
   path. When neither location has the adapter, validation refuses and names every location
   tried.
4. **Other relative paths** (containing a path separator): resolved under the operated
   repository root (`<root>/<adapter>`).
5. **Other bare command names** (no path separator): looked up on `PATH`.

Direct source invocations use the source checkout; a binary run elsewhere can set
`TILLR_INSTALL_ROOT` to the rendered installation root.

A seat object's `pick` is
`in-order` (the default: the backend whose next dispatch is earliest in the proportional
count order, ties in list order), `round-robin` (forward through the list from the seat's
last recorded dispatch) or `random` (one draw per fresh dispatch with odds proportional to
shares).

The choice is made inside the store transaction that claims the dispatch
(`selectSeatDispatch`; `selectReviewDispatch` for an agent review outside a workflow) and
recorded once in `seat_dispatches`. Failed transactions and cancelled staging claims count
nothing. The claim chooses before checking availability: if the choice is closed, the item
waits for that backend. An item override wins for a worker's fresh dispatch. Interrupted
runs keep their backend.

## Backend quota admission

A backend row can name `quota`, an argument list for a command that reads remaining quota
without starting work, and `reserve`, the fraction of every window kept for the owner
(default 0, range 0 through 1):

```json
"quota": ["tillr-run", "claude-quota"],
"reserve": 0.2
```

The command runs from the repository root and answers one JSON document:

```json
{"windows":[{"kind":"five_hour","fraction":0.8,"reset_at":"2026-11-19T13:00:00Z"}]}
```

Before planning, the loop probes readings older than `QuotaProbeInterval`, changed commands
and reached resets. A missing, malformed, failed or stale reading holds that backend.
Commands are limited to 15 seconds and 64 KiB of output. The latest reading is in
`backend_quota`. With reserve 0.2 a window at 0.8 used closes admission. Checks happen while
choosing and claiming a backend, never after staging, and do not stop running work.

When a run is refused for quota, the loop records the paused run in `quota_pauses`, keeps
its lane, and waits. A refusing run that left work continues under the same run id when the
backend reopens; one that left none starts a new run there. The quota command for the
`claude` backend is described in the
[backend reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-claude-backend.md#direct-readings-and-the-owners-reserve).

## Stages that name workflows

A **workflow** is a tracked JSON file in
[`config/tillr/workflows/`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows) whose stages become the nodes one
item runs. The schema, selection, expansion, proposals and evaluator routing are in
[the item-graph reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-item-graphs.md#workflows-selection-and-expansion).
What the drain does with one:

- A `workflow` stage is replaced before dispatch by the executable nodes of the file it
  names, with ids `<stage>/<inner id>`. A whole value spelled `${args.name}` substitutes a
  declared argument; no expression is evaluated.
- An item that names a workflow may carry `workflow_args`
  ([item record](https://github.com/mschulkind-oss/tillr/blob/main/tillr-item/README.md#workflow-arguments-and-store-declared-items)). A
  workflow that declares `args` and is named without them holds the item as
  `workflow-argument-missing`.
- The stored graph holds the expanded nodes, parents, scopes and SHA-256 hashes of every
  contributing file. Continuation and restart use that snapshot, not edited files.
- A planner's refused `graph.proposal` leaves the graph intact and records its rule, such
  as `proposal-seat-unmapped` or `proposal-scope-outside-fence`.

`tillr drain workflow check <file-or-directory>` applies the same loader and prints each
file's node count, dependency depth and fan-out. Its `--help` lists every rule id.

### Document triage

[`doc-triage@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/doc-triage@v1.json) checks a list of
documents for relevance and accuracy. `tillr-item doc-triage` files the item
([how](https://github.com/mschulkind-oss/tillr/blob/main/tillr-item/README.md#filing-a-document-triage)). Its `read` stage repeats over
`args.docs` (at most 48), one read-only `scout` node per document, each writing a `finding`.
Its `report` stage is the one writing node, on the `design` seat, and its write scope is
exactly the report path. The triage item is store-declared, so the
[document-fed prerequisite](#document-fed-workflow-prerequisite) does not apply.

### Filed requests

`tillr-item request` files work straight into the queue
([how](https://github.com/mschulkind-oss/tillr/blob/main/tillr-item/README.md#filing-a-request)). The item names a workflow, and its words,
held in the store's `request_words` table, are its whole statement. It never has a document
block. The drain runs it like any other item, with these additions:

- **Brief.** Every node's brief ends with the words in a byte-counted suffix,
  `## Saved request words (verbatim; N bytes)`. An agent judge or a workflow's
  `evaluator_slot` node reads the same suffix.
- **Candidate check.** A candidate that adds, removes or edits an item block is refused
  with a detail starting `request-item-block:` and returns to its worker.
- **Owner questions and repeats.** An `owner` obstacle or an identical-repeat hold names
  `tillr drain retry` on the held run. The retry's text reaches later briefs under
  `## Answered owner questions` or `## Retry reasons`.

`build`, `design`, and other seat requests run the built-in `single-worker@v1`; [`scouted-design@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/scouted-design@v1.json) remains tracked for explicit opt-in and in-flight graphs.

### Conflict answers

[`conflict-answer@v1`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/workflows/conflict-answer@v1.json) runs on
`conflict-design` dispatches whenever `review` is mapped in `policy.Seats` (and
`workflows.default["conflict-design"]` does not opt out with `single-worker@v1`). Its
`answer` stage (`design`, `write`) drafts the conflict answer, and its `check` stage
(`review`, `read_only`, `outputs: {"verdict": "json"}`) audits the committed diff against
`conflict.json` and the live tree across five closed factual categories (`missing-path`,
`wrong-symbol-or-type`, `wrong-schema-or-decoder`, `breaks-tracked-config`, and
`ledger-or-conflict-mismatch`) without overwriting the blocked item's `workflow_selections`
row. Non-committing `answer` objections and mechanical gate failures settle before `check`
runs; a `"contradiction"` verdict withholds landing and returns to `answer`'s warm session
under `answer-contradiction` (routing to `owner` on an identical repeat).

### Early cuts of design documents

When a `conflict-design` run (single-turn or `conflict-answer@v1`) or a non-terminal `design`
stage on a build item ends `answered` having changed the item's `document_paths`, the loop
queues an early landing: a cut of those whole documents that lands on the trunk ahead of the
item ([the design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-early-design-landing.md)). The objector's session
resumes on the designer's head at once and never waits for the cut's gate or landing. An answer
that changed no document, and a design item's own deliverable, queue no cut. At most one cut per
item gates and lands at a time; a second reads the latest pinned design head and ends `empty`
when nothing new remains, and an unstarted cut is cancelled when the item's final candidate is
submitted. The landing row carries `kind = 'early'`; every item-final query (required checks,
test-fix holds, landed cost, ended-lane state) reads `COALESCE(kind, 'final') = 'final'`, so an
early landing never counts as the item landing.

A cut that is gate-refused, conflicts, or is reverted by the proof is repaired only once the
item's running writer ends. While it waits, the loop records `drain.early-cut-repair-queued`
(object type `item`, carrying the repair's kind, run, paths and detail) and, when the repair is
applied or dropped on a terminal item, `drain.early-cut-repair-cleared`. A reverted early landing
does not return the item as landed: the resumed designer is told to restore the pulled documents
from the designer's head.

### Filing a design-seat split

`tillr drain split --item <parent-id>` reads the design seat's statement on standard input.
The parent is a queued or blocked request with no attempt in flight.

```json
{
  "parts": [
    {"label":"core", "title":"Build the core", "share":"Implement the core behavior", "leaves":{"cases":"Add the edge cases"}, "criteria":["The core cases pass"], "required":true},
    {"label":"cases", "title":"Cover the edge cases", "share":"Add the edge cases", "follows":["core"], "criteria":["The edge cases pass"], "required":true}
  ],
  "coverage": {"c5":[{"part":"cases"}]}
}
```

`leaves` maps sibling labels to work left to them; `follows` lists siblings that finish
first. A coverage entry without `clause` assigns the whole criterion; `{"closing_check":true}`
leaves an end-to-end criterion to the final check. Replaying a statement changes nothing,
and a refused statement files nothing. Once every required part has landed the parent stays
blocked and `tillr drain why` names the operator to check its criteria.

## Seat contracts and spike results (pilot v1)

`config/tillr/seats.json` defines v1 contracts for `build`, `tricky`, `spike`,
`design`, and `review`. The contract limits the inputs and write scope a stage
can ask for, and names its tool classes, output, and proof. The backend policy
chooses the runner, not the contract. The planner checks fit before claiming a
lane and the claim checks it again. Review cannot claim write access even in a
workflow with no declaration. Existing workflows without a declaration otherwise
keep their existing behavior; spike dispatch always requires one.

For a bounded build, declare an exact `write_scope` or inherit a narrow item
fence, as `planned-build@v1` does. The contract counts the item brief and wired
input artifacts. For example:

```json
{
  "version": 1,
  "tools": ["read", "edit", "run"],
  "output": "patch",
  "proof": ["targeted-checks"]
}
```

Place this object in the stage or proposed piece's `seat_fit`. Build accepts up
to four exact write paths. Tricky allows twelve and also requires
`failure-reproduction` proof. If work does not fit, narrow or split it instead of
changing backend. Tool classes describe admitted work and are printed in the
brief; the runner's existing access guards and write-fence checks still apply.

The `design-from-scouts@v1` design node may report one bounded question from a
clean lane. Put the request on one line in its report, then finish with
`RESULT: done`:

```text
SPIKE_REQUEST: {"version":1,"mode":"research","question":"Where is the receipt written?","method":"Trace the writer and its caller","stop":"Stop after citing both"}
```

Research is read-only. For write/run measurements use `"mode":"measurement"`
and give one to four exact prototype file paths in `"paths"`. The episode creates
one child with a ten-minute run limit and an hour to settle. The child writes
`result.json` with the exact `question`, a compact `summary`, nonempty `sources`,
and `limits`. It reports the artifact, never a landing. Its checkout and any
prototype are the child's, not the designer's or the parent's build candidate.

The recovery episode binds the question to the child and the next designer run.
The designer resumes once with the result's path and SHA-256 or a refusal,
timeout, missing-result, or failure outcome. Derived build slices can reuse the
same object without copying its contents into the brief. Its provenance names
the child, run, source base and contract version.

## Node write scopes

A writing stage may set `write_scope` to `"inherit"` (the default) or a nonempty list of
repository-relative path prefixes; the loader's rules are in
[the item-graph reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-item-graphs.md#lane-lifecycle-write-scopes-and-chained-commits).
Writing nodes run one at a time in the item's single Git target, and at each exit the drain
checks only that node's changed paths. An escape, or a dirty target left by a node that
ended with a readable answer, is refused as `boundary-scope-escape`, naming the node and
path. Passing every node does not waive the
[deny-list check](#the-deny-list-and-the-session) of the whole committed change.

## Parallel read-only nodes

Ready read-only [nodes](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-item-graphs.md#the-words) of one item
start together on its lane and worktree, bounded by the workflow's `max_parallel` (4 when
omitted, at most 8). The item's lane stays leased until every reader has a terminal record;
a changed HEAD or dirty tree then holds the item as `boundary-scope-escape`
([the claim and its tables](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-item-graphs.md#parallel-read-only-nodes)).

A node's answer is the word after its report's last `RESULT:`, read through Markdown
emphasis. An agent node whose footer is missing, or names none of `done`, `failed` and
`blocked`, gave no answer and runs again. A node that ended `blocked` with no cause holds
as `node-answer-unread: <node>`; its mover is a retry of the item's latest finished run.

## Registered command nodes

A stage with `kind: command` runs a registered program, not a model. Its `command_ref` names
an entry in [`config/tillr/commands.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/commands.json), which supplies
`argv` and a `flags` map from accepted long flag names to `string`, `number` or `path`
([the registry](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-item-graphs.md#shipped-workflows-and-command-registry)).
Flags become separate `--name=value` arguments in sorted order; no value is interpreted by a
shell. The command runs through `tillr run exec` with backend `command`: no model route,
spend or quota window. Exit 0 passes and exit 1 fails; any other exit, a program that cannot
start, and an expired `timeout_ms` hold the item as `command-fault`. A failed command
follows a ready `when_outcome: fail` edge; otherwise the item holds as
`node-failed: <node>`.

For a command fault, the drain records one read-only preflight. It checks the
registered command, working directory, policy, and requirements without replaying
the command or recording environment values. A denied or unproved environment
is held, not redispatched. A diagnosed environment repair can attach one
investigation; that investigation's landing does not substitute for a passing
preflight or authorize a retry.

Offered `format` and `pack-sync` failures name the exact gate, its base and
candidate, and the paths to repair together. A source-only command does not
prove the whole-tree check. The drain returns each check for repair once;
if the required proof is still missing, it ends the recovery episode and
alerts the mechanic. It does not report a formatting problem as a scope escape.

## Document-fed workflow prerequisite

**An item needs a document block before it is built.** A store is document-fed when at
least one stored item has a block in the tracked documents that sync reads. Terminal items,
generated items (`IsGeneratedItem` in [`drain/defect.go`](./drain/defect.go): `fixer-main-*`,
`defect-*`, `rewrite-*`, `revert-main-*`, `gate-budget-*`) and store-declared items (a
[document triage](#document-triage) or a [filed request](#filed-requests)) are exempt.

An open item without a block goes to **triage**, the design-seat run that shapes a stored
request into a document declaration, with reason `triage-no-block`. Its fence (the paths a
run may change) admits only the Markdown document its body reference names. Its brief
carries the stored title, reference, criteria and the
[prose guide](https://github.com/mschulkind-oss/tillr/blob/main/.agents/skills/tillr-prose-style/SKILL.md), and offers three results:

1. A ready block with the same item id, committed for the gate and landing.
2. That block plus a numbered owner question; after landing the `question-open` rule holds
   the item.
3. A report naming a duplicate item or explaining why the work is already done.

Before the gate, the loop checks the candidate with sync's parser; any finding or warning
on the triage block refuses it. A report with no block, a blocked run, or a reference that
names no Markdown document under `docs/` becomes an owner conflict, shown under
`conflict-owner`. The owner closes the item or answers the conflict. Each version of the
stored title, body reference, and criteria gets at most one run; a run a loop stop
interrupted, or a claim staging cancelled, does not count as that run.

## Prose rewrites before build

[Opt-in sync rewrites](https://github.com/mschulkind-oss/tillr/blob/main/tillr-item/README.md#automatic-prose-rewrites) run on the build
seat. Queue planning places trunk fixers first, then rewrites, then ordinary items, keeping
rank order within each group. When every offered lane is occupied, a trunk fixer or a
remote-sync item is dispatched to `desk-trunk-fixer`, a lane only those items use, one at a
time (`lane == "desk-trunk-fixer"` in [`internal/planner/plan.go`](./internal/planner/plan.go)). The original waits with `awaits-rewrite` until the rewrite
lands or its block passes the prose check. When the original has more than eight criteria,
its rewrite waits on the owner with `prose-criteria-count`.

Before the gate, the loop compares the original block in the base and candidate. A changed
`id`, `paths`, `blocked_by` or `seat`, an added, removed or renumbered criterion, a missing
block, or a remaining prose finding refuses the rewrite. A valid rewrite lands without
retiring the block.

## Opted-in judgment before the gate

An item directive with `judge="agent"` asks for an independent, read-only review of its
candidate. The drain persists a fixed `review` evaluator before the worker starts; the
policy must map its seat. A workflow may instead set `exit.evaluator_slot` to a read-only
node that follows every writer and declares `judge_classes`
([workflow evaluator](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-item-graphs.md#workflow-evaluator)). An
item with both gets only the workflow's evaluator.

The review runs in the worker's lane after the deny-list check, with its own run and
session. Its brief carries the criteria, their hashes, the candidate's tree identity, the
path to the retained `candidate.diff`, and the path for its verdict. A review that commits
or dirties the worktree is refused and the candidate restored. The
[item judge intake](https://github.com/mschulkind-oss/tillr/blob/main/tillr-item/README.md#written-judge-verdicts) checks the written
file:

| Finding | Effect |
| :--- | :--- |
| Missing or refused file | `judge-unreadable`, attributed to the review run. |
| `not-done`, ordinary judge, document item | `eval-failed`; no gate, landing or verdict. |
| `not-done`, ordinary judge, filed request | Returned to the builder's session. |
| `not-done`, workflow evaluator | `verify-not-done`; [returns to the build step](#a-refused-run-goes-back-to-its-worker). |
| `blocked` | The item is blocked with the entry's reason and `waiting_on.waiter`. |
| `defective` | The item closes with `defective: <criterion>: <reason>`. |

For mixed findings `defective` outranks `blocked`, which outranks `not-done`. A pass
permits the gate and landing; only a successful landing records the checked verdicts, bound
to the landed commit, in the same transaction that marks the item landed.

## Post-gate review readers

After a passed gate, and before the candidate is recorded for landing, the loop sorts the
gated range into the compliance and review readers it needs
([the review rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#7-ordering-concurrency-and-failure-behavior)).
A design item's landing counts as the designer's early cut; every other landing is a final
merge. An empty diff, an automatic revert and a change to a companion plan's
`**Design stamped at:**` lines alone need no reader. A passing `conflict-answer@v1` `check`
verdict for the head stands in for the design fact audit. The rulebooks are the built-in
ones layered with `<root>/config/tillr/compliance/*.toml` (or `[review] compliance_dir`),
and they and the `[review]` scope reload when a trunk landing changes either.

The `[review]` table in `.tillr.toml` sets which paths the review covers. `in_scope` lists
repository-relative path globs or prefixes; when it is omitted, every path is in scope.
`out_of_scope` lists paths removed from that scope, and it wins over `in_scope` when both
match. `compliance_dir` names the directory of the repository's own rulebooks and defaults
to `config/tillr/compliance`. Each rulebook there is a `*.toml` file layered on the
built-in ones.

The review runs only when the backend policy names a `compliance` seat. Its readers start
together as fresh read-only sessions on the gated head, in one read-only group of the
item's lane. A reader that moves `HEAD` or dirties the worktree has the worktree restored
to the head and its verdict discarded, and every reader of that round runs once more in a
fresh session; a second bad attempt holds the item on `judge-unreadable`. The loop alone
records `review.reader.*` events and one `review.post_gate.route` decision per head:

| Decision | Effect |
| :--- | :--- |
| `advance` | The candidate goes on to landing. |
| `return` | The objections return as one `verify-not-done` turn to the writer's session; a designer's objections come first. |
| `owner-stop` | An objection key repeats an earlier one: the item is blocked on the owner with the objection and the writer's last commit message. |
| `unreadable` | `judge-unreadable`, naming the readers. |

## Settled harnesses

A worker can answer and commit without its harness exiting. The
[run face's completed-session rule](https://github.com/mschulkind-oss/tillr/blob/main/tillr-run/README.md#ending-a-settled-harness-that-lingers)
ends such a harness and records `end_cause: settled-idle`. Because the report answered, the
drain classes the attempt as `answered`: candidate examination and the gate follow, not an
infrastructure retry. A pi run whose adapter ended its settled session
([pi's ending](https://github.com/mschulkind-oss/tillr/blob/main/tillr-run/backends/pi/README.md#ending-a-settled-session-pi-does-not-exit))
is judged on its answer the same way.

## A session pi ended for a repeating call

The runner records a session that pi ended for one repeated tool call with
[`end_cause: repeating-call`](https://github.com/mschulkind-oss/tillr/blob/main/tillr-run/README.md#a-session-pi-ended-for-a-repeating-call).
The drain does not judge it or charge it to the backend. It records `drain.repeating-call`,
pins the run's commit at `refs/tillr/runs/<run>`, preserves uncommitted work, and either
starts a new session on the same backend, whose brief names the repeated call, or holds the
item for the operator as `repeating-call`. The hold is taken when pi already recovered in
the run (a recorded `loop_recovery` or `action: "ended"`) or the replacement session also
repeats. The dispatch decision carries the ending it answers as `repeated_call`; there is no
counter. A workflow node takes the same routes. Tests:
[`drain/repeating_call_test.go`](./drain/repeating_call_test.go).

## Landing calls

A **landing call** is a worker's request, made as a tool call, that the drain judge and land
its commit ([the reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-landing-call.md)). The drain owns one store
record per call id: `call.offered` binds the offer to its run, session, worktree, base and
head, and `call.answered` stores the one answer. The harness publishes `landing-offer.json`
in the run's directory, and the drain writes `landing-answer.json` in the directory of the
run that delivers the answer. At loop start the drain records each adapter's
`ending-capability`, `footer` or `call-suspends`; an absent binary records `footer`.

## Nothing re-runs because an input changed

A pass does not compare a held item's block, workflow file, allowed paths, backend policy
or running build with the inputs recorded at its dispatch. An item moves on an event that
names it: `tillr drain retry`, a design answer, or the recovery of a killed run
(`TestAChangedInputReDispatchesNothing` in
[`drain/readmit_test.go`](./drain/readmit_test.go)). A retry authorization naming a run
other than the item's latest run does not speak.

A loop stop or fault leaves in-flight runs alone:

```sh
tillr drain stop --root <repository>
tillr drain stop --root <repository> --end-runs
```

The first stops supervision only. `--end-runs` is the drain's only run-ending path: it
records the interruption, then sends SIGTERM to each run face. An interruption is no attempt
outcome ([`D-DSP20`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md#D-DSP20)): an interrupted run
that resumes its recorded session stays on the recorded backend, while one restarted from
preserved work in a new session keeps the recorded backend while the seat still maps to it
and otherwise moves to the seat's current backend (`drain.backend-moved`).

A stop takes effect without waiting for an in-flight gate or trunk proof: the loop cancels
its run context and exits `operator-stop` without recording a verdict on interrupted work.
Gate steps run under a subreaper supervisor (a process that adopts orphaned descendants),
so descendants in other sessions are ended. A rolling or replay program gets SIGTERM, then
five seconds, then SIGKILL. A stop acts on what its process domain (boot, PID namespace and
user) can see and reports the rest as `loop: stop left alone:` lines; a live loop in
another domain makes the stop exit nonzero.

At startup a replacement loop reclaims a claim with no terminal record only on evidence
that its owner is dead and no worker survives: an earlier boot, an ended drain session, a
dead recorded process, or, for another process domain, a presence file with no writer and
no process holding `run.record.json` or `run.stderr` open. Reclaimed runs are closed as
interrupted, their work kept under `refs/tillr/preserved/<run-id>`, and their items offered
again. A claim without that evidence stays protected.

### A worker ends with its commit or a named obstacle

A single-worker build run has two endings: its commit, or `RESULT: blocked` with a line
`OBSTACLE: <kind>` and that kind's fields
([the reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-judge-and-lifecycle.md#45-what-a-worker-may-end-with-d-jl11)).
An **obstacle** is one of seven named reasons:

| Kind and fields | Route |
| :--- | :--- |
| `definition` (`CRITERIA`, `EVIDENCE`, optional `DECISIONS`) | A design-seat conflict, or a direct first-conflict hold on `operator` (when a foreground watch session is attached) or `owner` (when unattended, owner-filed, or document-backed against an owner ruling) when `DECISIONS` or `EVIDENCE` cites a settled decision ([the reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-settled-decision-conflicts.md#11-first-conflict-routing-matrix-d-sdc1-d-sdc2)). |
| `owner` (`QUESTION`) | A design-seat conflict carrying the question; the design seat answers or objects `NEXT-ACTOR: owner`. |
| `access` (`MISSING`, `EVIDENCE`) | Held for the owner in the same pass (`obstacle-access`, `waiting_on: owner`) with `<MISSING> (<EVIDENCE>)` as the question and no design run, on every item shape. |
| `trunk` (`CHECKS`, `BASE`) | The named checks are replayed on the base and tip. All red: a trunk fixer is filed and the item waits on it. Red only on the base: the lane is rebased onto the tip and the session continues. |
| `tooling` (`COMMAND`, `EVIDENCE`, `PATHS`) | A defect item `defect-<digest>`; the item holds as `tooling-defect` behind it. |
| `seat` (`TRIED`, `MISSING`, and a change in the worktree) | Routes directly to the `design` seat (raising a design-seat conflict asking for a plan or split, or an owner hold for a generated repair item). |

Workers must never run `git checkout -- .`, `git restore .`, `git reset --hard`, or `git clean`
before raising an obstacle or parking: passing edits must be left in the working tree (or
committed on the lane branch) so `abandonFromBase` (`PreserveWorkFromBase`) preserves them
automatically under `refs/tillr/preserved/<run-id>` before any lane reset, or leaves them
live in the worktree on a same-session `returnToWorker` return.

`RESULT: failed`, a blocked report without a complete obstacle, and a report with no footer
are a missing output: with no commit the run is refused as `no-op` and returns to its
worker. An `access` obstacle whose `MISSING` names an in-repository path or a declared gate
check ID is also refused as `no-op` and returned to its worker without holding the owner; a
valid `access` hold releases on `tillr drain retry` (quoting the worker's words and the
answer under `## Answered owner questions`), on unblocking the item to `in-queue`, or on
`tillr item close` when unlanded. A filed request records `drain.obstacle-hold` instead of a
conflict: `owner` and `access` hold on the owner, `trunk` holds until a green proof covers
the checks, and `tooling` and `seat` hold for the operator. `tillr drain why` renders settled-decision conflict holds with `filed_by` and `request_words` (or `body_ref`), each broken `cited_decisions` entry (`id`, `authority`, `source`, `summary`), the worker's `EVIDENCE`, and the close / retry / supersede actions, attributing `Summary.OperatorNext` vs `Summary.OwnerWaiting` from `c.Mover`. Code:
[`drain/obstacle_route.go`](./drain/obstacle_route.go),
[`drain/obstacle_hold.go`](./drain/obstacle_hold.go),
[`drain/why.go`](./drain/why.go), and
[`internal/settleddecisions/`](./internal/settleddecisions/index.go).

### A post-run hold records its cause

Six holds follow a run that started: `boundary-scope-escape`, `candidate-no-op`, `gate-failed`,
`report-missing`, `run-unjudged` and `run-link-missing`. Each is recorded with a **cause statement** (a term this README coins: the three facts a person needs to see why the held
run failed without opening its log). The loop appends one `drain.hold-cause` event on the item when
it first records the hold decision, and carries the same statement on the decision's `cause` field.
The fields are:

- `decision_id`, `item_id` and `reason`: the hold decision the statement belongs to, the item, and
  one of the six reasons above.
- `run_id`: the held run. It is context only; the error never contains it.
- `stage`: where the run failed: `fence` (`boundary-scope-escape`), `no-op` (`candidate-no-op`),
  `gate` (`gate-failed`), `report` (`report-missing`), `run` (`run-unjudged`) or `run-link`
  (`run-link-missing`).
- `error`: the failure's message, normalized to one line of at most 400 characters. Run ids, lane
  paths, worktree paths, scratch paths, timestamps, durations, full hashes and temporary directories
  are replaced by `<run>`, `<lane>`, `<worktree>`, `<tmp>`, `<time>`, `<duration>` and `<sha>`, so two
  runs that fail the same check with the same message in different lanes at different times record
  the same `error`.
- `inputs`: the `RunInputs` (`item_block`, `workflow_definition`, `allowed_paths`, `backend_policy`
  and `tillr_build`) that the loop recorded in the run's `drain.inputs` event at dispatch. They are
  read from that event and never recomputed when the hold is recorded; the field is absent when the
  run recorded none.

`tillr drain why` prints `cause: stage <stage>: <error>` under a held row and
`cause: no cause statement` under one of the six holds recorded without a statement (a hold from
before cause statements existed). Its JSON row carries `cause` or `cause_note`. `tillr-view`'s
waiting rows carry the same two fields, read from the `drain.hold-cause` event whose
`decision_id` is the current hold's. `conflict-exhausted` is a retired reason: a store row written
before its retirement may still carry it, along with the cause statement recorded then.

### A refused run goes back to its worker

A worker run's failure is not counted and does not park its item
([the reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-judge-and-lifecycle.md#44-how-a-worker-runs-ending-moves-its-item-d-jl10)).
When the gate refuses a candidate, a run ends with no commit, a candidate escapes its
fence, a landing is refused, a squash conflicts, or a landing is reverted, the item returns
to its worker with evidence, dispatched as `returned-with-evidence`. The evidence is the
refusal's words, each failing gate check with its log, each failing case's single-case
reproduce command, and the refs that keep the earlier work.

The worker keeps the same lane and session when the adapter can resume it. The next turn
has a distinct run record and must make a new commit: the refused head alone is not a new
candidate. A workflow returns to the producing node; predecessors are referenced, not
rerun. The decision's `worker_session_reason` names the path:

| Reason | Meaning |
| :--- | :--- |
| `resumed-worker` | The session continues on its lane. |
| `cannot-resume` | The adapter declares no resume. |
| `session-missing` | The lane's session handle is missing or does not match. |
| `seat-changed` | The backend or model does not match. |
| `lane-unavailable` | The retained lane is occupied or not offered. |
| `workflow-restarted` | The producing node cannot resume, so the workflow restarts at its entry. |
| `resume-failed` | The harness refused to open the session; a fresh run replaces it. |

A workflow evaluator's `verify-not-done` carries each not-done criterion and its reason
word for word, and the build step is dispatched on the candidate the verifier read. The
`plan` step runs again only when a reason begins `plan-wrong:` or the builder reports
`PLAN-WRONG:`.

**An identical repeat stops repetition, not a count.** A refusal records an evidence key:
the failing checks with digests of their normalized logs, or the uncommitted paths and a
digest of their content, or the refusal's normalized words. When an ending's seat, cause and
key equal an earlier ending of the same item, the item goes to the design seat with both
runs' evidence, or to the owner when the item has no design document or the policy no
design seat (`repeatedEnding` in [`drain/returned.go`](./drain/returned.go)).

**Squash conflicts.** On a moved trunk the loop stages a conflict-fix run with the
conflicting paths and markers. `conflictFix` resumes the session only when replaying the
worker's commits onto the tip is clean; otherwise it restages the lane on the tip and starts
a fresh fix run. A second conflict with the same paths and hunks digest within one retry
cycle restarts the item's workflow from its first stage (`restartConflicted`); a conflict of
that fresh attempt holds as `conflict-owner`.

A normal build exit with uncommitted work and no commit is continued in its own session for
as long as each continuation changes that work; see the
[build-commit continuation reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-build-commit.md).

### Recorded backend availability

An **infrastructure failure** means the harness could not produce a judgable answer: it
failed to start, refused before running, or died without a report. The latest terminal run
on a backend closes that backend only in this class; a later run ending in a
non-infrastructure, non-interrupted class reopens it. The loop records the class once, in
`backend_outcomes` and a `drain.backend-outcome` event. An external SIGTERM or SIGINT, a run
the loop interrupted itself, a refusal with a stated reset time, a missing worktree, and a
resumed session that is gone neither close nor reopen a backend.

An infrastructure failure holds the item as `backend-closed`, naming the backend in
`deferred_by`. Recovery admits the work only on its original backend. A repeat of the same
failure (backend, end cause and normalized error words) holds the item as
`infrastructure-repeat`. The drain does not file an investigation item for that repeat when
it is raised. While the recorded backend reads closed, the repeat waits for its probe. On the
first pass where the backend reads open and no recovery has cleared the repeat, the drain
admits it to an investigation item, as it does for the other faults. A repeat with no
recorded backend is admitted on the next pass, since no probe can clear it. The loop clears
that hold itself once the recorded backend reopens on a passing probe or a later
non-infrastructure run, with no failover to another backend and no timer or retry count. A
recovery clears an admitted repeat as well, and removes the repeat's `blocked_by` edge to its
investigation item with the hold. A returning repeat waits for a changed-inputs probe or a manual
probe. `tillr drain clear-fault` stays the explicit override. The loop probes a closed backend
on its own, after the closing outcome and on bounded transient backoff; the input-change
re-probe and the `falsified-by-repeat` guard apply to those probes.

A run that resumed a session the harness no longer has ends with the same "no conversation
found" diagnostic every time. That ending is not a repeat of an infrastructure failure: it
never holds the item, it does not extend the infrastructure streak, and the retry starts a
fresh session with the full brief.

```sh
tillr-drain probe-backend --store .tillr/state.db --backend <name> [--policy <path> | --profile <name>] [--route <model>]
tillr-drain probe-backend --store .tillr/state.db --backend <name> -- <smoke-check-command> <args>
```

When `-- <smoke-check-command>` is omitted, `probe-backend` derives the backend's smoke
check from the policy entry's `probe` override or the adapter's `--probe` mode (running
sessionlessly from the repository root with tools disabled and bounded wall time) and
records `inputs_digest` and `route` on `drain.backend-probe`. Exit zero records a
successful `drain.backend-probe` and clears the closure and any active refusal window
(`drain.backend-quota-reopened`); every other exit records a failed probe.

### Owner decisions in documents

An owner decision is a report's question together with at least two alternatives.
Settlement writes it as a numbered Vantage question below the item's block, with an `OC`
id, through the same fence, gate and landing as a design answer. Answer sync indexes the
trunk commit, not the checkout, so an uncommitted edit records no answer. A question counts
as answered when the index marks it answered, or when it is absent from the question list
and its id is in the document's decision ledger. If the id is in neither place, the item
holds as `question-removed` and the operator restores the entry.

`tillr drain loop --migrate-owner-questions` converts owner decision reports held as
conflicts into document questions, prints each conversion or skipped report, and exits.

### A design run that ends without answering

A raised conflict gets one design-seat dispatch, and the claim marks the conflict
`awaiting` that run. Every ending moves the conflict and none is counted
([the reference, Section 4.3](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9)):

| Ending | Route |
| :--- | :--- |
| A commit that passes the gate and lands | The conflict is `answered` and the item returns to its worker. |
| A commit the gate refuses | The same designer session, with the failing checks, as a new run record. |
| An interrupted or killed run | Its recorded session continues on the same lane when available. |
| An objection, `NEXT-ACTOR: build` | The conflict is answered. |
| An objection, `NEXT-ACTOR: owner`, with a question and alternatives | The [document question](#owner-decisions-in-documents) is published; the conflict is `question`. |
| No commit and no named actor | A missing output: the design seat is dispatched again, never the owner by default. |
| `conflict-answer@v1` `check` reports `answer-contradiction` | Landing is withheld; a first or changed `(category, checked, symbol_or_key)` tuple set returns to `answer`'s warm session at `head_sha`, and an identical repeat moves to `owner`. |
| The same cause and evidence key as an earlier design ending (gate refusals excepted) | An owner conflict naming both runs and the command that moves it. |

Each re-raise and repeat writes one `drain.design-unanswered` event. The owner's command for
a conflict held on an objection is
`tillr drain retry --item <id> --run <design run> --by <who> --why <reason>`, which records
`drain.retry.design` and writes no `retries` row. Tests:
[`drain/design_unanswered_test.go`](./drain/design_unanswered_test.go).

## Owner edits and waiting landings

Uncommitted content in the main checkout belongs to the owner. Boundary snapshots attribute
it to no run. When the lander predicts that the owner's content conflicts with the landed
result, or finds the checkout in a merge, rebase or cherry-pick, the drain retains the gated
candidate and verdict and records `trunk-path-dirty: ` followed by the sorted paths. The
next pass retries only the landing
([the owner's working tree](https://github.com/mschulkind-oss/tillr/blob/main/tillr-land/README.md#the-owners-working-tree)). When the
owner commits the candidate's whole change, the lander answers `already-on-trunk` and the
item moves to `resolved-elsewhere`.

An item can reach a terminal state (`landed`, `closed` or `resolved-elsewhere`) while one of
its runs is pending. The next pass settles that run with reason `item-already-terminal`,
judges nothing, and records one `drain.item-already-terminal` event.

## Git movement and run convictions

Fetching, pulling, tagging and committing on the trunk are ordinary activity, not evidence
against a run. A trunk that advances keeps accepting gated candidates: the lander reapplies
each change onto the new tip without another gate
([landing principles](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/landing-principles.md)).

Each pass compares the trunk with `trunk_history`, the last observed tip, and keeps the
observed and lost tips under `refs/tillr/trunk-history/`. When the observed tip is not an
ancestor of the trunk:

- **A rebase that kept every commit is absorbed.** The loop matches each replaced commit to
  one on the new trunk by `git patch-id --stable`, records the pairs in `trunk_rewrites`,
  moves `refs/tillr/green`, and appends `drain.trunk-rewrite-absorbed`.
- **An amended hand-made commit is absorbed.** When `git commit --amend` changed a trunk commit
  that is not a recorded landing, the loop pairs it with the commit that has the same parent,
  author, author date and message and still changes every path it changed. Commits rebased on top
  of it are matched by patch as above. `refs/tillr/green` is deleted if it is off the new trunk, so
  the tip is proved again.
- **Any other rewrite holds landings** as `trunk-rewritten: <lost-tip> -> <current-tip>`.
  Runs continue and candidates are gated. Restoring the lost tip as an ancestor clears the
  hold.
- **`tillr drain accept-rewrite`** accepts a rewrite it can prove kept the content: the same
  tree and commit count, or a patch match (`git cherry`) for every lost commit. Run it with
  the loop stopped.
  A rewrite that changed content is refused; `tillr-drain accept-rewrite --help` carries the flags
  and a worked example, and the refusal names the next command.
- **`tillr drain rewrite-history --root <repository> --commit-map <path>`** carries `.tillr/state.db`,
  waiting candidates, worktrees, and `refs/tillr/*` across a content-scrubbing or root-rewriting
  trunk rewrite (including pruned empty commits and chained rewrites) using the `<old-sha> <new-sha>`
  commit map written by `git filter-repo`. Run it with the loop, workers, and detached heavy proof
  stopped. It updates `trunk_rewrites` transitively, replays waiting candidates onto their rewritten
  bases via `drain.candidate-carried` (re-entering the fast gate without worker runs, or returning
  conflicted candidates to a worker via `drain.candidate-rewrite-conflict`), snapshots dirty stopped
  worktrees under `refs/tillr/preserved/<run_id>`, deletes pre-rewrite `accepted/*`, `lost`, and
  settled pins by default, moves `landed/*`, `published/*`, and `refs/heads/tillr/*`, and refuses
  (unless `--allow-old-refs`) if any `ended/*`, `held/*`, `recovery/*`, `refs/heads/recovery/*`, or
  `owner-recovery/*` ref still reaches unmapped pre-rewrite commits. When `refs/tillr/green`
  was rewritten (`G_old -> G_new`), it carries `refs/tillr/green` to `G_new` and writes
  `green-<G_new>.json` (`carried_from: G_old`) only when `old_tree == G_new^{tree}` (reading
  `GreenProof.TreeSHA` from `green-<G_old>.json` if `G_old` was already pruned) and fast
  `commit-identity` passes over the rewritten commits reachable from `G_new`; otherwise it
  rewinds `refs/tillr/green` to the newest unrewritten proved ancestor or clears it on a root
  rewrite. It also scans tracked Markdown for rewritten commit SHAs no longer reachable from
  the new trunk and reports them in `orphaned_doc_citations`.

A landed commit left unmapped holds its dependents as `blocker-landing-not-on-trunk`.

The run bracket convicts on attribution, never on correlation in time:

| Movement | Outcome |
| :--- | :--- |
| Remote-tracking refs, tags, `refs/stash`, notes, and branches outside tillr's namespaces | Ignored |
| Trunk commits, rewritten trunk history, and main-checkout content | Ignored |
| The run's own branch, sibling lane branches, and the loop's own refs under `refs/tillr/` | Ignored |
| The loop's scratch worktrees under the lane root | Ignored |
| Any other ref in tillr's namespaces, any other worktree, or the main checkout's branch changing | Observed: named on the `boundary.check` event; the check stays clean |
| Changed status of a path in a watched, idle sibling lane worktree | Convicted |
| The run's own lane worktree going away | Convicted |
| A named store file changing in an adapter-only bracket | Convicted, in the standalone boundary check |

A conviction holds the item as `host-boundary-violation`; `tillr drain acquit` records an
operator's acquittal and keeps the conviction record. An observed move of a
`refs/heads/patch/<fork>` branch is stored in the event's `patch_moves` and holds
publication, not the run, until the owner acknowledges it:

```sh
tillr drain acknowledge-patch-move --store .tillr/state.db --observation 123 --fork pi --by owner
```

## After-merge heavy runs

With `landing_strategy` set to `after-merge`, each landing and each loop start trigger one
**heavy runner**, which proves the trunk tip in a detached checkout
([the gate reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate.md#after-merge-proof-and-the-green-pointer)).
This section states what the drain owns.

**The proof.** Only the proof of the loop that holds the repository's loop lock
(`tillr-loop.lock` in the Git common directory) moves the pointer or writes under
`tillr-gate/`. `--heavy-gate` names the declaration judge (default `tillr-gate`), and
`--rolling` names an optional rolling program judged as well; it is empty by default
(`DefaultRollingProgram` in [`drain/trunk.go`](./drain/trunk.go)). A proof that judged no
checks is never green. Each passing check is saved with the exact tip before the next starts
(`heavy-progress.json`), so a replacement loop's proof reuses them. A run with no failing or
unjudged check moves `refs/tillr/green` with a guarded update: the value read before judging
must be current and an ancestor of the tip.

**A red check.** The runner records the exact failing checks and tests from the `HEAD`
pass in `heavy.json` and `heavy-cadence.json`, then exits. It does not replay historical
commits, bisect a first-red landing, revert trunk commits, or file a fixer. The operator or a
repair item moves forward from the recorded evidence.

**Pushing.** With `[push] what = "after-post-gate"` in `.tillr.toml`, the loop pushes the pointer's
commit when a heavy post-gate run passes and advances it (and at loop start); `"after-land"` (and
existing `"tip"`) pushes the trunk tip after each landing; `"none"` pushes nothing. The drain never forces a push. Each attempt is a
`drain.post-landing-action` event whose `kind` is `push-ok`, `push-remote-declined` (the
server answered `[remote rejected]`), `push-patch-move-held` (no ref status while a patch
move awaits acknowledgment), `push-failed`, `remote-sync-proving`,
`remote-sync-worktree-dirty`, `remote-rewritten` or `remote-sync-conflict`
([the repair](#remote-sync-conflict-repair)). When the remote has moved, the drain replays
the unpublished commits onto the fetched tip under the landing lock; each kind's meaning and
mover are in the
[refused-push reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-refused-push.md#71-waiting-rows-and-named-movers).
`tillr drain push` runs one publication attempt with the same settings and lock; its exit
status reflects the recorded event.

## Rolling trunk audits on the before-merge path

A rolling run happens only with `landing_strategy` `before-merge` and a rolling program
named by `--rolling` or the definition's `rolling` hook (`RollingConfigured` in
[`drain/steps.go`](./drain/steps.go)). A named program is due every eight landings, every
twenty minutes, and once before the queue drains. It judges a detached worktree of the tip;
a green run advances the watermark, and `rolling_runs` binds the outcome to its base and
tip. A red tree check files one deduplicated trunk fixer.

While a trunk check is red and a fixer is open, every other item may still start. Only
landing waits, by path intersection:

- A candidate refused only by checks that also fail on its base and on the tip, whose
  changed paths intersect none of those checks' declared `reads`, is promoted to
  `pass-inherited` and lands.
- When its paths do intersect, the loop records `trunk-already-red` and blocks the item on
  `item:<fixer id>`; the planner reports `trunk-broken`.
- When any failing check passes on the tip, no fixer is filed: the loop rebases the worker's
  commits onto the tip and returns the ordinary refusal.

The replay program (`--replay`) judges the failing checks on the base and the tip; an empty
value disables the acquittal.

## Faults that hold one item

The loop never stops on one item's condition. Each of these holds only its item and
survives a restart; none records a failing criterion verdict:

| Hold | Cause | Mover |
| :--- | :--- | :--- |
| `gate-stall-rerun` | The gate's first `stalled` answer (exit 6). | The loop: it gates the same head again with fewer gates in flight. |
| `gate-stalled` | A second stall on the same head tree. | The drain admits an investigation item; the hold clears when that item finishes. `clear-fault`, or a retry when the fix is on the trunk. |
| `gate-no-verdict` | The gate ran and judged nothing. | The loop: one retry for the same candidate/base, then hold until the binding changes or is explicitly re-gated. |
| `gate-harness-error` | The gate could not start, or refused its own arguments. | The drain admits an investigation item; the hold clears when that item finishes. The operator fixes the gate, then `clear-fault` or a retry. |
| `host-boundary-violation` | A recorded boundary conviction. | The drain admits an investigation item; the hold clears when that item finishes. `tillr drain acquit`. |
| `candidate-record-mismatch` | The lane's HEAD differs from the recorded candidate. | The drain admits an investigation item; the hold clears when that item finishes. `clear-fault` or a retry. |
| `definition-sync-failed` | The item's document cannot be synced. | Correcting the block on the trunk; the hold then ends by itself. |
| `stage-failed` | The run could not be staged. | The drain admits an investigation item to fix the staging fault; the hold clears when that item finishes. `clear-fault` clears it sooner. |
| `decision-collision` | The decision id is recorded with other columns. | The drain admits an investigation item; the hold clears when that item finishes. `clear-fault`. |
| `settle-failed` | An item-local error while settling or judging. | The drain admits an investigation item to fix the settle error; the hold clears when that item finishes. `clear-fault` clears it sooner. |
| `pack-sync-failed` | The mirror could not be regenerated. | `clear-fault`. |
| `preserve-failed` | Uncommitted work could not be saved. | The drain admits an investigation item; the hold clears when that item finishes. `clear-fault` ([preservation](#earlier-uncommitted-work)). |

The candidate is always judged by the installed `tillr-gate`, never by the candidate's own
build. `tillr view waiting` shows each fault with one complete command, such as
`tillr drain clear-fault --store <store> --item <id> --fault <n>`, where the fault number is
the event sequence. If one item has several active fault reasons, clear them together with
`--item <id> --all-matching`; add a kind or prefix after `--all-matching` to limit the clear.
The whole-store form `--all-matching <kind-or-prefix>` clears matching active faults across
items. A stale sequence is refused when newer evidence holds the item. Clearing
a gate fault rejudges the retained candidate; it dispatches no run. When the candidate
itself is what fails, the release is a retry naming the held run,
`tillr drain retry --item <id> --run <run> --by <who> --why <reason>`, with
`--acknowledge gate-failed` when a `gate.verdict` was recorded. The loop then pins the
candidate, resets the lane, records `drain.candidate-superseded`, and dispatches the item
fresh ([`drain/retry_supersede.go`](./drain/retry_supersede.go)). Passing `--re-gate` to
`tillr drain retry` instead gates the refused candidate's same head again without a
worker run when the lane still holds that head, recording `drain.candidate-regate` and
keeping the earlier failing `gate.verdict` beside the new one.

`tillr drain examine` settles and judges one named run with the loop's own step programs.
`tillr drain set-aside` pins an item's committed candidate, releases its lane, and holds the
item for rework.

`tillr-drain restage-lane` recovers a clean, idle landing lane held by `stale-base` after a
trunk history rewrite, when the lane's `item_base_sha` is on neither its `HEAD` nor trunk and
its `HEAD` holds unlanded commits. Run it with only `--item` and `--run` first: it reads the
lane's `HEAD`, item base and trunk and prints the exact command to run next. That second form
adds `--head`, `--item-base`, `--trunk` and `--why`, and it refuses if any value has changed.
It saves the `HEAD` at `refs/tillr/preserved/lane-tip-<head>` before it moves the lane and both
base files to trunk. It ends the held run as examined and unjudged, and authorizes one retry.
It lands nothing. `clear-fault` and `retry` alone raise the stale-base hold again while the item
base is off trunk.

The loop also restages a held lane itself, as `drain:restage-stale-base`, under
[operating ruling 3.11](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#311-narrow-automatic-stale-base-restaging).
It reads the three commits, then acts on exactly those commits, with these differences from the
command:

- The run's saved snapshot must hold the lane's `HEAD`, and the lane must be leased to the held run
  or be the item's own idle lane.
- The item base may be on trunk when it is not on `HEAD`. The command refuses that lane.
- It restages an item once. A second stale-base hold stays until someone other than the drain
  authorizes a retry.

A dirty, active, moved or unsaved lane stays held, and the loop reports the reason once. A fresh
attempt whose kept commit conflicts with trunk no longer starts on that commit: staging saves it
at `refs/tillr/preserved/lane-tip-<commit>`, starts the lane on trunk, and names the ref in the
brief.

## Faults that stop the whole loop

A fault stop is for a failure that cannot be attributed to one item: the store cannot be
opened, read or written; the trunk cannot be read; settings are invalid or shared machinery
cannot start (no usable backend policy or a document sync program that cannot run); or a
step program exits 2 at run time or refuses its argument check. When the loop ends on an
error it appends `drain.loop-ended` to the store before writing its result file.

## Held candidate capacity

A held candidate is pinned independently of its lane. A gate stall, an item fault, a
dirty-trunk wait, a trunk-broken wait and a rewritten-trunk wait release the lane once the
drain reads back the exact candidate commit at `refs/tillr/runs/<run>`. The drain saves the
fence, preserves uncommitted work, and records `drain.candidate-release-started` before the
reset and `drain.candidate-lane` after it. Clearing the hold claims any free lane
(`drain.candidate-assigned`, then `drain.candidate-staged`); it starts no worker, and a
retained passing verdict retries landing, not gating.

These classes keep their lanes: a conflict repair that owns the pending transition, a hold
before a candidate is recorded, a live or unsettled workflow member, a host-boundary
violation, a candidate-record mismatch, and an unverified pin or a failed preservation or
reset. `tillr drain why` and both waiting views say `lane released` or `lane kept`, with the
reason.

### Reading and resetting the runtime configuration

`tillr drain config --root .` prints each runtime setting (ordinary lanes, express lanes, the
policy path, `seat_profile`, the backend, seat and work caps, and `dispatch_intake_sources`) plus
the active policy snapshot (`profile`, `path`, `source`, `hash`, and any `refusal`) with its
effective value, its transition status and the source that supplied it: `operator` for a row in
`drain_runtime_config`, `.tillr.toml`, a `TILLR_DRAIN_*` variable, or the built-in default.
`--json` prints the same settings and policy snapshot as JSON. `tillr drain config --root . --reset`
(defaulting to `all`, or `--reset <group>` for `lanes`, `express`, `policy`, `alloc`, `dispatch`
or `all`) deletes the operator rows (including `ordinary_lanes`, `seat_profile`, and
`dispatch_intake_sources`) so the lower sources apply again; each deleted row appends a
`drain.config-changed` event holding the cleared value. Every change to a runtime setting appends
that event with the key, the previous and new values, the source, the actor and whether a loop was
running.

### Filtering dispatch by intake source (`dispatch-scope`)

`tillr drain dispatch-scope --root .` scopes which `items.intake_source` doors may dispatch:

- `--interrupt`: sets `dispatch_intake_sources` to `request, idea, comment, doc-triage`. Each `Plan` pass computes a fixed-point admitted set seeded by non-terminal items matching those sources plus safety repairs (`fixer-*`, `defect-*`, `flaky-repair-*`, `heavy-repair-*`, `remote-sync-*`, and release-stabilization items, excluding `slow-check-*`), then transitively pulls in upstream `item_edges` (`blocked_by` and `after`) prerequisites (including `sync-design`, `sync-plan`, and `sync-block` roadmap items needed to deliver an admitted item) and downstream `item_splits` children and `item_followups` targets of admitted items. Unreferenced roadmap items and splits of paused roadmap parents stay `parked` under `intake-source-paused`, and `slow-check-*` drift items stay paused unless `generated` is explicitly added.
- `--sources <csv>`: sets an explicit comma-separated list of allowed `intake_source` doors (with the same safety-repair seeds and transitive dependency/descendant closure).
- `--roadmap <path>` (repeatable): sets `dispatch_roadmap_focus` so open items synced from the named roadmap(s) (`items.roadmap_file`) are admitted with their dependency/descendant closure, alongside the interrupt doors. Roadmaps that a focused roadmap links to by Markdown (a `[child](https://github.com/mschulkind-oss/tillr/blob/main/child/roadmap.md)` link in the synced parent, recorded in `roadmap_links`) are admitted transitively, so their open items dispatch too; `--status` lists the reached children as `linked child roadmaps` and `linked_roadmaps` in JSON. Missing, external, reference-titled, parked, excluded, and non-roadmap links are ignored, cycles terminate, and roadmaps not reached by a link stay paused under `intake-source-paused`. With no stored `dispatch_intake_sources`, the focus scopes doors to `request, idea, comment, doc-triage`; a stored `--sources` list is kept and widened by the focused roadmap's items.
- `--clear-roadmaps`: clears `dispatch_roadmap_focus` so every roadmap dispatches again; a stored `--sources` list is kept.
- `--all`: clears both the intake-source override and the roadmap focus so all doors and every roadmap dispatch again. `--clear-roadmaps` clears only the roadmap focus. `tillr drain config --root . --reset dispatch` also clears both.
- `--status` (with optional `--json`): prints the active filter without changing it.

Safety and trunk repairs (`fixer-*`, `defect-*`, `flaky-repair-*`, `heavy-repair-*`, `remote-sync-*`, and stabilization items) remain unconditionally seeded so trunk health repairs can always run, while `slow-check-*` drift maintenance respects `dispatch_intake_sources`.

### Isolating a pilot milestone

The pilot overlay holds all new item claims except for the listed milestone roots and attached work that qualifies under the cutoff. It does not pull in other express items, trunk repairs, dependencies, or followups. Pausing the overlay does not signal in-flight runs or discard their evidence.

1. Rehearse in a disposable checkout and store. Verify the replacement binaries, the synced milestone ID, and the root list. Save `dispatch-scope --status --json`, `cutoff --status --json`, and the current launch arguments. Stand down the keeper and stop the loop without `--end-runs` before syncing or changing the cutoff.
2. Sync the roadmap and verify that the roots belong to the pilot milestone and that existing ranks did not change. Set `tillr-drain cutoff --stop-after MS_ID`, then run `tillr-drain dispatch-scope --pilot MS_ID --only ROOT_A,ROOT_B`. Use the same `--root` and `--store` for each command. The pilot does not change ordinary scope settings.
3. Inspect `tillr-drain dispatch-scope --status --json` for the pilot state, milestone, exact roots, and preserved `ordinary_scope`. Restart with the verified binaries and check the first pass and actual claims.
4. To roll back, run `tillr-drain dispatch-scope --pause-pilot` first. Let existing runs settle. While the pilot is paused, restore the saved cutoff with `cutoff --stop-after PREVIOUS_TARGET` (or `cutoff --clear` if no cutoff was active). Verify the preserved scope, then run `tillr-drain dispatch-scope --leave-pilot` to resume ordinary admission. `--all` is not a rollback: it changes ordinary scope settings and does not remove the pilot.

See the [pilot runbook](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/closed-loop-drain-and-seat-contracts-plan.md#operator-runbook-after-the-rehearsal-is-green) for the full rollout sequence.

### Changing the ordinary lane count with work in flight

`tillr drain scale --root . --max-agents 3` (or its alias `--lanes 3`) saves the running-agent limit; the running loop
applies it on its next pass without signaling workers. An explicit `--max-agents` (or `--lanes`) on a fresh
start replaces the saved target. Lowering it stops fresh ordinary dispatches once active ordinary
agents reach the new limit; running items keep serving the work they hold.

`tillr drain scale` also takes:

- `--express M` saves the express-agent limit (`express_lanes`). In item-worktree mode the loop
  stops new express starts at the limit, and `0` stops them all; express work already running,
  workflows, and unlanded candidates finish. Without a saved value, express capacity defaults to
  `ceil(ordinary_lanes * 0.5)` with a floor of `1` (`DefaultExpressRatio = 0.5`,
  `DefaultExpressFloor = 1`).
- `--pause` (with a running loop) asks the newest running single-worker runs above a lowered
  limit to pause their session, bounded by `roll.pause_timeout_seconds`. Each enters a durable
  scale-pause hold (the `scale_pauses` table, beside its `quota_pauses` row), so it stays
  dormant across loop restarts until running concurrency in its pool drops below the limit or
  the limit is raised. It then resumes in place, ahead of any fresh start. Workflow runs above
  the limit are not paused; they finish.
- `--wait` blocks until a running loop has applied the saved limit on a pass (and applied a
  queued `--pause`), or until `--wait-timeout` (default one minute). On timeout the saved limit
  is kept, the command says so and exits 1.
- `--json` prints the result, including `loop_present`, `pause_queued`, `acknowledged` and
  `timed_out`.

At least one of `--max-agents`/`--lanes` or `--express` is required, and `0` is valid for either.

## Lanes that staging refuses

Some staging refusals are about the lane, not the item:

| Reason | What the lane holds | Remedy |
| :--- | :--- | :--- |
| `lane-holds-unlanded-change` | A commit that the base, the trunk, a run pin and every recorded landing lack. | Land the change, or [reset the lane](#resetting-a-lane). |
| `lane-branch-held` | Its branch, checked out by another worktree. | Remove that worktree. |
| `lane-holds-uncommitted-work` | Uncommitted or untracked files when a pinned candidate is staged onto it. | Commit or remove the files, or reset the lane. |
| `lane-run-children-live` | Processes of an ended run whose working directory is inside the lane. | End the processes the waiting row names. |

The loop takes such a lane out of rotation, writes one `drain.lane-refused` event, and
offers the item the next free lane in the same pass. It re-checks after the lane's HEAD,
status or branch changes, and otherwise every ten minutes; a live-process hold is checked
every pass. A cleared lane writes `drain.lane-restored`. The item whose run left processes
holds as `run-processes-live`. A refused staging cancels the claim; a claim left without a
started run is recognized at the next pass, which dispatches the item again.

### What the attempt number counts

The attempt number names an item's next dispatch: `run-<item>-a<N>`. It is one more than
the highest attempt among the item's recorded node runs. A dispatch that ends before a
worker starts does not raise it, because cancelling a claim deletes its node rows. It is
therefore not a count of failed builds. For work done, read `tillr view lanes` and the
item's `work` entry.

### Resetting a lane

Reset a lane only after deciding its change does not land from that lane, and only when the
change is kept on the trunk or at a pin under `refs/tillr/runs/<run>`:

1. Confirm the lane is idle: `tillr view lanes` shows no run on it.
2. Confirm the commit is kept: `git merge-base --is-ancestor <sha> main`, or
   `git for-each-ref refs/tillr/runs` lists a ref at it.
3. Point the worktree and branch at the trunk:
   `git -C <lane root>/<lane>/worktree checkout --force -B <lane branch> main`. The lane
   branch has the form `tillr/<scope>/<lane>`.

The next pass re-checks the lane because its HEAD changed.

## Conflict repair that cannot be staged

A conflict-repair staging failure holds only its item as `conflict-repair-staging-failed`.
The candidate is pinned before the lane is reset, and a `drain.repair-held` event keeps the
candidate, the conflict reports, the staging error and the next action. Correcting the
reported cause lets the next pass stage the repair against the current trunk. Tests:
[`drain/conflict_hold_test.go`](./drain/conflict_hold_test.go).

## Earlier uncommitted work

Before resetting a settled lane, the loop saves its uncommitted edits at
`refs/tillr/preserved/<run-id>`: tracked edits, nonignored untracked files, and, for an
interrupted run, commits made past its base. It builds that commit from temporary indexes,
never the lane's own. When staged bytes differ from both HEAD and the working copy, a second
parent keeps the staged version. The `drain.work-preserved` event names the item, run and
ref. A clean lane creates neither ref nor event.

The saved commit is recovery evidence only: it is never gated or landed, and the next
attempt's brief names it. If saving fails, the loop keeps the lane and holds the item as
`preserve-failed`. Preservation and every lane reset first remove a stale `index.lock`, one
that no process holds open in a lane no process has as its working directory, and record
`drain.stale-index-lock-removed`. When the item is already terminal, the loop records the
lane's status in `drain.lane-discarded`, pins the head, and resets the lane. Saved-edit refs
are removed when the item is landed, resolved elsewhere, closed or removed from the store
(`drain.work-pruned`).

Work left in the lane of an item that has already ended is saved the same way at
`refs/tillr/ended/<run-id>` (`drain.ended-work-saved`; see
[ended-item worktree and scratch collection](#ended-item-worktree-and-scratch-collection)).
Its lifetime is [stated below](#ended-work-saves): the sweep removes it only when the item is
finished and the bytes are on the trunk or in someone else's custody.

## Ended-item worktree and scratch collection

Once per pass (`reclaim_ended_item_lanes`), the loop collects worktrees and scratch owned by
items that have ended. An item has ended when it is closed, removed, resolved elsewhere, or
landed with its trunk commit contained in `refs/tillr/green`; a landed item whose proof is
still pending keeps its directory until `refs/tillr/green` advances past it.

- **Item directory (`<lane root>/<item-id>/`):** saves any uncommitted work under
  `refs/tillr/ended/<run>`, pins the item branch head, removes `worktree/` through Git and
  prunes its registration under the worktree registry lock, deletes `scratch/` and any older
  `durable/` directory, and deletes the item's idle row in `lanes` (never a leased row).
- **Pool lane (`lane-*`, `express-*`, `desk-*`):** deletes `scratch/<run>` and `durable/<run>`
  for any ended run whose item has ended, while keeping the pool lane's worktree and `lanes`
  row.
- **Save, then reclaim; or hold in place:** an idle ended-item checkout whose uncommitted work
  is within the `[preservation]` untracked bounds is saved under `refs/tillr/ended/<run>` and
  then reclaimed (the item directory is deleted, the pool lane is reset), so no byte is lost and
  the lane stays available. Every save opens a watch alert (`drain-ended-work-saved`) that is
  cleared only by a recorded disposition or a prune, so the cause is still investigated. When
  untracked files pass a bound, or the save fails, nothing is deleted or reset: the tracked edits
  are still saved, the checkout stays as it is, and the lane is held with
  `untracked-save-bound-exceeded` (or `lane-holds-uncommitted-work`) in `drain.lane-refused` until
  the build output is ignored or removed and the lane is cleared deliberately.
- **Safety:** nothing is deleted while any node of the item is running, leased, or interrupted
  without an ending, or while a child process still holds the directory.
- **Kept:** the item ref (`refs/tillr/items/<item>`), run pins (`refs/tillr/runs/<run>`), run
  logs, briefs, per-run reports, node directories, and every store record. Before deleting a
  run's scratch, the four files drain readers may still consult (`graph-exit.json`,
  `landing-offer.json`, `eval.output`, and `replies.jsonl`) are copied beside the run's log
  under `<root>/.tillr/loop/<run>/`.
- **Reporting and retry:** each completed collection records `drain.ended-worktree-collected`
  naming the item and what was deleted. A directory that cannot be deleted is left in place,
  recorded in `drain.ended-worktree-collect-failed` with the directory and reason, and retried
  on a later pass.

**Old pool lane directories at start.** Under item-owned worktrees, every run takes its item's
own directory, so the pool lane directories left from before (`lane-*`, `express-*`; desks are
not included) are swept once when the loop starts. A pool lane directory is kept while a run,
staging step or pending work uses it, while a lane condition holds it, while unpruned preserved
work names it, while it holds a fork checkout, or while its worktree holds unlanded work
(uncommitted changes, or a `HEAD` the trunk does not contain). Every other pool lane directory
has its run scratch files copied as above, its worktree removed through Git, and the directory
deleted. The start report's `loop: pool lane directories:` line names each directory removed
and each one kept, with the reason it stays.

## Ref lifetimes and backlog cleanup

A **run pin** is the commit pointer for a worker attempt; a **landing marker** is the
lander's crash-recovery pointer
([the landing contract](https://github.com/mschulkind-oss/tillr/blob/main/tillr-land/README.md#known-cases-the-marker-does-not-settle)).

| Namespace under `refs/tillr/` | Writer and lifetime |
| :--- | :--- |
| `runs/<run>` | The loop or lander. Removed once the run has a recorded landing or the item is finished or removed. For retryable items the newest two examined pins are kept (`RetryPinLimit`). |
| `runs/<run>-set-aside-base`, `runs/<run>-superseded-head` | The loop, for `set-aside` and a superseding retry. |
| `items/<item>`, `items-long/<digest>` | The loop. Moves to each item's most recently pinned commit whenever the loop pins a run for that item; removed once the item finishes or is removed, or when an idle item's pin is already an ancestor of trunk. |
| `refs/heads/tillr/*` | The loop. Removed when its worktree or warm-pool slot is collected/released, or when `sweep-refs` finds no active worktree attached. |
| `landed/<run>` | The lander. Removed after that run's `landed` row and a matching published commit. |
| `preserved/<run>` | The loop. Removed when the item finishes or is removed. |
| `ended/<run>` | The loop, for uncommitted work left in an ended item's lane. Removed only when the item is finished or removed and the trunk contains the saved bytes (`trunk-contains`), custody moved on (`custody-transferred`), or an authorized actor recorded a commit-bound `drop` (`disposed-drop`); see [ended-work saves](#ended-work-saves). |
| `held-forks/<digest>` | The loop, for a held fork candidate. |
| `sync-remote/<item>` | The repair filer; kept until the item is finished or removed. |
| `held/<name>`, `recovery/<name>` | An operator, by hand. No tillr program writes or deletes them. |
| `green` | The proof. Cleanup never deletes it. |
| `trunk-history/observed`, `trunk-history/lost`, `trunk-history/accepted/<lost-tip>` | The loop. Cleanup deletes none of them. |

The loop cleans refs after each settlement and on later passes. For accumulated refs:

```sh
tillr-drain sweep-refs --root . --store .tillr/state.db --dry-run
tillr-drain sweep-refs --root . --store .tillr/state.db
```

The sweep reports each ref as removed or kept, with its reason. Unknown ownership, symbolic
refs, unrecorded landings and mismatched markers are kept. It takes the common-directory
`land.lock` before sampling, and deletion is guarded by each ref's observed commit. Run it
against the repository's own store.

### Ended-work saves

`sweep-refs` keeps `refs/tillr/ended/<run>` while the item is active (`ended-work save; item
active`) and while a finished item's save has no disposition (`awaiting disposition`). It
removes the ref and records `drain.ended-work-pruned` (`ended_sha`, `prune_reason`) when the
item is closed, resolved elsewhere, landed or removed, and one of these holds:

- **`trunk-contains`:** every file the save changed matches the trunk tip, and every file it
  deleted is absent there. A save with a staged-index second parent (`^2`) must pass for that
  parent too.
- **`custody-transferred`:** the operator recorded where the work went with
  `tillr-drain dispose-ended`, naming the run, the commit at the ref, and a disposition: promote
  to a target item (kept as `promoted to <item>` until that item is finished or removed), or
  hold at a ref under `refs/tillr/held/` or `refs/heads/recovery/`, which pins the save at that
  ref if absent and requires an existing ref to hold the same commit. The disposition is bound
  to the commit: a moved ref is un-disposed again.
- **`disposed-drop`:** an authorized actor (`--by` one of `operator`, `owner`, `triage`, or
  `tillr-triage`) recorded `--disposition drop` with `--sha` matching the ref, a non-empty
  `--reason`, and `--evidence` (diff/stat inspection proof bound to `--sha`).

`dispose-ended` appends `drain.ended-work-disposed` on the run.

### Remote-sync conflict repair

When a replay onto a moved remote stops at a conflict, the drain records
`remote-sync-conflict` and files or reuses one express repair item `sync-remote-<short>`
per fetched remote tip. Its lane starts from the pinned replay prefix, and a gated repair
lands by linear replay under `land.lock`. If the operator reconciles `main` by hand, the
next sweep closes the repair and records `remote-sync-cleared`. The checks on the repair
and its recovery are in the
[refused-push reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-refused-push.md#6-when-rebasing-onto-the-remote-conflicts).

## Staging without Git landing

A store's [definition](https://github.com/mschulkind-oss/tillr/blob/main/tillr/definition/README.md#keys-types-defaults-and-readers) sets
`completes`. When it is not `landing`, staging creates an ordinary directory named `work`
and writes the brief and session id beside it, with no worktree, base, fence or Git
metadata. The definition's `brief_template` is required. Tests:
[`drain/plain_stage_test.go`](./drain/plain_stage_test.go).

## Completion without landing

For a definition with `completes: "hook"`, an ended run goes directly to the
`complete-item` hook: no candidate, boundary bracket, gate, lander or Git command. The hook
records criterion verdicts and answers one JSON object naming a finished `state`, a `reason`
and an optional `resolves_via` (with optional `"complete": true`), or declines by printing
`{"complete": false, "reason": "<nonblank>"}` with no `state` or `resolves_via`. The drain
moves the item with `--require-verdicts`. Missing verdicts hold the item as
`criteria-unjudged`; any non-zero exit with no valid decline answer or any other invalid
answer holds it as `complete-item-fault`.

## Where step programs come from

For gate, fixer gate, land and verdict, a configured command naming `tillr-loop`,
`builtin:tillr-loop`, or the legacy `tools/tillr-loop/tillr-loop` path under `--root` runs
the compiled-in Go adapter package ([`tools/tillr-loop/loop`](https://github.com/mschulkind-oss/tillr/blob/main/tillr-loop/loop)); the
working-tree is not read. Other programs run as configured, and a definition's hook
program always runs the declared executable. Changing the standard step programs means
rebuilding the tillr programs and restarting the loop
([the adapter README](https://github.com/mschulkind-oss/tillr/blob/main/tillr-loop/README.md#step-programs-belong-to-the-running-build)).

## Step-program argument contract

A **step program** is the configured gate, fixer gate, land or verdict command. A store
definition may instead name one hook program whose `describe` record lists its steps
([hook contract](https://github.com/mschulkind-oss/tillr/blob/main/tillr/definition/README.md#hook-program-contract)).

A program that supports startup validation advertises the literal
`tillr-step-argv-check-v1` in its `--help` and accepts `--check-argv`: it parses every
argument with the step's own parser and returns 0, or 2 with a diagnostic naming the refused
flag. It reads no candidate artifact, opens no store and moves no ref. Both
`tillr drain loop --check` and startup pass every candidate flag through this mode before
any dispatch. A command that does not advertise support is named once as `unchecked` and the
loop starts. A supported command that refuses the check stops startup with exit 2.

## The deny-list and the session

Per-item path fences do not decide which files a candidate may change. Before the gate, the
drain reads [`config/tillr/deny-list.json`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/deny-list.json) from the
committed trunk and checks the worker's base-to-head change against it. A refusal returns
the matched entry, the path and its reason to the worker. For a trunk candidate, the drain
then regenerates the pack mirror for the shipped modules the candidate changed and commits
the result; a failed regeneration holds only that item (`pack-sync-failed`).

**A pool lane is not a session.** Staging mints a fresh session id for an ordinary dispatch
and writes it beside the brief as `session-id`. `resume` names the id it continues.

## Hand-driven comment delivery

An item created by `tillr item comments take` dispatches on the design seat to its
document's desk. New build dispatches for that document wait with `design-under-comment`
until the batch settles. `comments.max_running` (defaults to `ordinary_lanes`) bounds occupied desks; an item
beyond it waits with `waits on a desk`. Comment items queue after trunk fixers and ahead of
rewrites, express and ordinary work, first in first out, and always run the
`single-worker@v1` workflow whatever `[workflows.default]` names.

The session is chosen by the reference's
[dispatch table](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-designer-sessions.md#choosing-at-dispatch). Only
an expired session over 40,000 tokens is compacted, and only when its adapter ships an
executable compact step; otherwise it resumes with `resumed-expired`. A reply-only
`RESULT: done` records `answered`, skips the gate and landing, and closes the item. The
[keep-warm rule](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-designer-sessions.md#the-keep-warm-rule) ends a
designer's session when its document is deleted or its stage is done, and
[settlement](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-designer-sessions.md#settlement-and-reply-delivery)
describes how replies reach the inbox.

## Ask the planner why

```sh
tillr drain why --store /path/to/.tillr/state.db --policy /path/to/policy.json --lanes lane-1,lane-2
tillr drain why <item-id> --store /path/to/.tillr/state.db --policy /path/to/policy.json
```

`why` runs the planner `plan` runs, with no pass input file, and writes nothing. It prints
place, item id, position, reason and mover for every item not stored as `landed`, then a
summary that partitions the rows into running items, items the next pass could advance,
and holds counted by reason. Naming an item prints its full explanation, and `--json` gives
the rows and summary as one object. `--lanes` takes a comma-separated list of lane ids or a
count. With no policy, readiness is held as `no-policy`. When a live loop session is active,
`why` also prints its `priority:` status line (and `process_priority` in `--json`).

## Process-class priority

At startup, `Loop.Run` probes cgroup v2 `cpu.weight` subgroup creation once and logs one
line stating whether `cgroup v2` (`repair=400`, `proof=200`, `gate=100`, `worker=50`) or
`nice` (`base + {0, 5, 10, 15}` clamped to `19`, in order `repair`, `proof`, `gate`, `worker`)
is in force. Every worker, gate, replay,
and trunk-proof child process is placed into its class at spawn and inherits it across
all child processes.

## Mechanic abilities

```sh
tillr drain mechanic-logs [--run <id>] [--item <id>] [--proof] [--check <id>] [--file <path>] [--after-byte <n>] [--max-bytes <n>]
tillr drain mechanic-suite [--item <id>] [--mechanic-run-id <run-id>] [--commit <sha>] [--module <path>] [--check <pattern>]
tillr drain split --by mechanic --item <id> [--mechanic-run-id <run-id>]    # JSON split statement on stdin
tillr drain restart --role drain --by mechanic --reason <text> [--mechanic-run-id <run-id>]
tillr drain split-call --by mechanic --item <id> [--mechanic-run-id <run-id>] [--commit <sha>]    # {"causes":{"<cause>":"<part label>"}} on stdin
```

- **`mechanic-logs`:** Provides read-only paged inspection (`--max-bytes <= 262144`, byte cursor `--after-byte`) over `<lane-root>/*/scratch/`, `<lane-root>/.rolling/logs/`, `.tillr/loop/run-*/`, and `.tillr/heavy/`. Each invocation records `drain.mechanic-action` (`ability: "inspect-logs"`), refusing out-of-bounds paths or `--max-bytes > 262144`. Where `CLONE_NEWNS` is active, sibling lane and heavy directories are bind-mounted `MS_RDONLY`, and `CompareRunObserved` convicts any cross-lane write.
- **`mechanic-suite`:** Stages an isolated node worktree at `<lane-root>/<item-id>/nodes/suite-<seq>/worktree`, enforces the `3`-invocations-per-run cap, runs sharded tests with `GOMAXPROCS=1` / `-p 1` per shard and `repair` (`fixer-main-*`) vs `worker` cgroup/`nice` placement, never writes `gate.verdict` or `refs/tillr/green`, records `drain.mechanic-action` (`ability: "run-suite"`), and removes `suite-<seq>` on pass, fail, or cancellation.
- **`split --by mechanic`:** Files a split of a generated repair item (`fixer-main-*`, `defect-*`, `flaky-*`, `revert-main-*`, `disable-main-*`, `gate-budget-*`, `sync-remote-*`, `rebase-fork-*`, `item-help-*`) directly through `FileSplit` by cause under [`tillr-item-split.md` §7.7](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#77-items-with-no-verifier-trunk-fixers-first), with at most `12` parts. It refuses a worded user item and a statement of more than `12` parts with exit `2`, and records `drain.mechanic-action` (`ability: "split-item"`, `outcome: "ok"` or `"refused"`, `linked_ids` listing the filed parts) either way. A generated parent has no saved request words, so `FileSplit` writes each part's words from the parent's title and criteria, requires every failing check or test (the `(red: ...)` list of its `trunk-green` criterion, else the statement's `failing` list) to be owned by exactly one part (`failing` on the part), refuses a part that takes the donor whole, and gives each part the parent's express standing and path fence. Every refusal is recorded.
- **`restart --role drain --by mechanic`:** Files a `drain.restart-request` (`requested_by: "mechanic"`, `run_id`, `reason`, `candidate_binary_digest`) through `restart.FileRequest` so a fixed `tillr-drain` binary replaces the running loop in place at its safe pass boundary after `loop --check`. It resolves the candidate (the pack launcher's current build, else this binary), hashes it, and refuses with exit `2` any role other than `drain`, a candidate whose digest equals the running loop's build (`already-current`), and a second request by the same mechanic run for the same digest. It records `drain.mechanic-action` (`ability: "request-restart"`, `outcome: "ok"` or `"refused"`) either way; a refusal files no request.
- **`split-call --by mechanic`:** For a worded user item, the mechanic does not file parts (rule `P3`: the design seat alone divides user-facing criteria). It reads the proposed cause-to-part map on standard input (at least two and at most `12` distinct parts), pins `--commit` (default `HEAD`) as the donor at `refs/tillr/runs/<mechanic-run-id>`, and records a pending split call (`caller: "mechanic"`, signal `mechanic-causes`) so the item waits on `split-call-design`. The proposed map is recorded in the `proposal` field of the `drain.mechanic-action` event (`ability: "split-item"`), and the `split-call-design` brief prints it as sorted `cause -> part` lines under the heading "Mechanic's proposed cause-to-part map". A generated item is refused: use `split --by mechanic`.

### Adding a hold reason

A hold reason is an exported `Reason...` string constant in the `drain` package. How it is
shown is one table, `Rules` in [`holdrules/holdrules.go`](holdrules/holdrules.go), a leaf
package the read-only `tillr view` face imports. To add one, declare the constant with a
string literal value, add its row (class, where, mover, handler, bucket and next mover) to
`holdrules.Rules`, handle its prefix in `holdrules.For` when it carries detail after a colon, and
run `go test -run TestEveryReasonConstantHasAHoldRule .` here. The bucket and next mover follow
[Section 13.5](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md#135-every-hold-rule-declares-one-bucket-and-one-next-mover-d21);
`needs-owner` is allowed only for the reasons on `holdrules.NeedsOwnerReasons`.

## What it refuses

- **A loop with no gate, land or verdict program** - it judges nothing itself.
- **A root it cannot write a record under** - the record is the answer.
- **A re-dispatch of a held run nobody authorized** - a retry is an operator's act.
- **A resume with no session to continue, or of a judged run** - continuing judged work is
  a retry.
- **A seat it cannot route** - the refusal names the requested seat, the mapped seats and
  the policy file.

## Known gaps

- **An escape outside the lanes is only observed.** A rogue ref or stray worktree does not
  hold its item; the `boundary.check` event names it for an operator.
- **No drain face resets a lane.** [Resetting a lane](#resetting-a-lane) is three Git
  commands by hand.
- **An in-flight heavy check is not carried across a loop stop.** Passed checks are reused;
  the check in flight starts over.
- **A design run's gate refusal that the trunk caused is not recognized.** The replay has
  no verdict for a change check, so such a refusal returns to the design seat each time.
- **`reserve` is a threshold on the last reading.** A run can overshoot it between
  probes.
- **A report changed before the drain first reads an ended run** can change that run's
  first classification; a probe or a later run corrects availability.

## Test

```sh
go run -C tools/tillr-gate . shards tools/tillr-drain -k 6
```

That runs the module's Go suites in six balanced processes with Go's own test timeout off.
The suites build the binary and drive each face against a scratch store and scratch lane
roots.

The deterministic simulation suite replays receipt, hook, delivery, collection and owner
schedules through the shared driver. Run the fixed cases and retained schedule seeds without
starting fresh exploration:

```sh
go -C tools/tillr-drain test ./internal/dst -count=1
go -C tools/tillr-drain test ./drain -count=1 -parallel=1 \
  -run '^(TestResumeRestartAfterLandingReceipt|TestHookCompletionRestartAfterMove|TestDST.*|FuzzDSTSchedule)$'
```

Set `TILLR_DST_CASE` to replay a reviewed resolved `case.json` without regenerating its actions.
Set `TILLR_DST_OUT` to keep manifests, resolved cases, observations and verdicts outside the Go
test cache. A bounded exploration is a separate job: declare revision, corpus, limits and
recovery rounds, use a fresh cache and output directory, and run `FuzzDSTSchedule` with the
repository's stated fuzz budget. Fresh fuzzing is evidence about only that bounded search; it
is not a normal gate. On a confirmed product failure, preserve the original Go input and
resolved case, then replay and minimize with `TestDSTReduce` in a fresh fixture.

The test binary declares the sibling sources as inputs that Go's test-result cache can see:
the tests open the sibling Go sources through an ignored, module-local symlink to the
parent directory. The one sibling list is
[siblings.txt](internal/testinputs/siblings.txt). The
[cache regression check](cmd/cache-test/main.go) warms the result in an isolated clone, confirms an
unchanged tree reports `(cached)`, then changes each sibling and requires a noncached
failure. The gate check `go-shard-helpers-test` runs
`(cd tools/tillr-drain && go run ./cmd/cache-test --run TestTheComposedPipelineRunsEndToEndOnAFixture)`,
the case that builds every sibling; without `--run` the program repeats the whole suite for
each sibling.

### Effective briefs and handoff evidence

Use the effective instructions at the start of a filed-request brief. Amendments
and recorded rulings take precedence over the saved request words, which remain
at the end so a worker can quote them exactly. In `LEFT-UNDONE`, name an effective
filer criterion or copy a request quote. When the request has no filer criteria,
use the quote alone.

The drain keeps a design answer and its candidate when settlement cannot validate
the output. A held answer does not advance the work. When a design amendment
stands, the drain records the amendment, the per-entry answers, and the next
workflow step in one transaction. Replaying that settlement does not advance it
again.

`run.usage` records the first non-paused finish for an attributable run. A null
measurement means the adapter did not report it; a reported zero stays zero.
The run row carries current totals after any continuation. Read those rows for
current usage rather than summing finish events. Item and pass views identify
unpriced runs alongside the known total.

### Pilot rung budget and rank pressure

In strict pilot dispatch scope, a terminal worker rejection with candidate-attributed
findings uses one try. Two `build` tries lead to one `tricky` try and then one
forced `design` move. Work already sized for `tricky` starts there. Restarts,
backend failovers, and new generation numbers do not grant more tries for the
same scope and proof. The forced designer must file a valid split, request one
bounded spike, or ask an actionable owner question. Spike re-entry finishes
that same move.

Tooling and provider incidents use their existing recovery paths. Ordinary owner
questions do not stop unrelated dispatch. A failed recovery, exhausted ladder,
or three distinct admitted pilot items still broken puts pressure on lower-ranked
new work. Existing work continues; each active cord independently permits
qualifying repairs for its affected items. Parked backlog faults are shown
separately. Acknowledgment and closure of the failed operation do not release
the pressure; use matching proof, a valid split, or explicit item closure.

Set `"owner_consultation": {"version": 1, "appetite": "consult"}` in the active
repository backend policy or owner-selected profile. `consult` is the default;
`bounded-default` prefers an already-authorized default in optional cases. Neither
setting changes a mandatory owner question or cord. The recorded decision carries
the effective version and appetite.
