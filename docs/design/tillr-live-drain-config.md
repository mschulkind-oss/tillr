---
title: "Live Drain Capacity and Allocation Changes"
status: accepted
stage: DECIDED
updated: 2026-12-24
next: "Build the remaining slices in tillr-live-drain-config-plan.md, including ld1 for tillr drain alloc and cap enforcement under D-LD13; none waits on an open question."
related:
  - ../reference/tillr-restart.md
  - ./tillr-vocabulary.md
  - ./tillr-graph-is-the-path.md
  - ../reference/tillr-claude-backend.md
vantage:
  status-chip: true
---

# Live Drain Capacity and Allocation Changes

**Status:** Partly built. Built: `tillr drain scale` (`--lanes`, `--express`, `--pause`, `--wait`),
`ordinary_lanes`, `express_lanes`, `seat_profile`, `backend_caps`, `seat_caps` and `work_caps`
as stored keys in `drain_runtime_config`, enforcement of positive backend and seat caps,
`drain.config-changed` events,
`.tillr.toml` reload between passes (`refreshSettings` in
[`settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)), the startup
lane-count line with fresh-start flag replacement (`Scale` and `refreshLaneCount` in
[`live_scale.go`](../../tools/tillr-drain/drain/live_scale.go)), uniform
`TILLR_DRAIN_<OPTION>` and `[drain] <option>` start defaults (`D-LD11`), per-user lane defaults
in `drain.json` with `TILLR_DRAIN_EXPRESS_LANES` (`D-LD12`), `tillr drain
profile` (`list`, `show`, `use`), and `tillr drain config` (`--json`, `--reset`).
Not built: the cap-setting CLI face (`tillr drain alloc`), zero as a pause, `work_caps`
enforcement, baseline caps in the policy file and the three capped wait reasons (all in
[Section 4.2](#42-concurrency-limits-per-backend-per-seat-and-per-kind-of-work)); Observatory
scale and cap write controls ([`OQ-LD4`](#OQ-LD4)); share counting from `seat_share_epochs`,
which exists as a table only (`D-LD7`); and slot retirement.
The `lanes` `lifecycle` column and its reader exist, but no drain step marks a lane `draining`
or `retired`.
See [`tillr-seat-profiles.md`](./tillr-seat-profiles.md) for the `seat_profile` key that
replaced the sketched `policy_path` key.

**Decision:** `D-LD12` resolves [`OQ-LD5`](#OQ-LD5) by choosing Option B: `drain.json` accepts optional per-user `ordinary_lanes` and `express_lanes`, and `TILLR_DRAIN_EXPRESS_LANES` is added without creating a lane-only exception to [`D-LD11`](#D-LD11). The effective order remains CLI > stored runtime target > `.tillr.toml` > environment > `drain.json` > built-in default. The owner ruling in [`OQ-DSP2`](./tillr-seat-profiles.md#OQ-DSP2) established the broader user/project/runtime hierarchy; it did not choose Option B or rank lane-count environment variables against legacy `.tillr.toml` keys. That specific application is the designer's decision in `D-LD12`, and no owner question remains open.

**Implementation plan:** [`tillr-live-drain-config-plan.md`](./tillr-live-drain-config-plan.md).

---

## 1. The request, what is true in the tree today, and how it fits the vocabulary

The owner asked that lane counts and allocations be changeable without restarting the drain,
that adding and removing lanes be graceful rather than a kill, and that the design survey
what else should be changeable without a restart.

What the tree does:

- **Both lane counts are machine-local runtime targets.** `tillr drain scale --lanes N` and
  `--express N` save targets in `drain_runtime_config`; the loop reads them at pass boundaries.
  Legacy ordinary and express lane-count keys remain accepted by `.tillr.toml` for compatibility, but operators should save machine-local targets with `tillr drain scale` in `.tillr/state.db` instead of committing them.
- **Seat-to-backend routing reloads on file edits, with three gaps.** `refreshPolicy` in
  [`policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go) hashes the active
  backend policy file each pass and reloads it when it changes. Which file the loop watches
  is fixed at startup; the policy schema in [`policy.go`](../../tools/tillr-drain/internal/policy/policy.go)
  has no concurrency limits; and the share count in
  [`seat_shares.go`](../../tools/tillr-drain/internal/planner/seat_shares.go) runs over the whole history
  of `seat_dispatches`, so a changed ratio on a live store starves one backend until lifetime
  totals catch up.
- **A restart re-passes the original command line.**
  [`restart.go`](../../tools/tillr-drain/restart/restart.go) re-executes the loop with its
  original arguments, so a live change survives only if the store owns it.

### Relationship to item-owned worktrees in the vocabulary design

[The vocabulary design](./tillr-vocabulary.md) replaces the fixed lane pool with worktrees
that belong to items and a running-agent limit, keeping `--lanes` as an alias. That is not
built, and the drain dispatches into numbered slots (`lane-1..N`, `express-1..M`).

This design does not create surfaces to throw away. What the operator sets and reads
(overall and express concurrency, the active policy, and caps per backend, seat and kind of
work) is the same under numbered slots and under item-owned worktrees. Only slot retirement
changes: with item-owned worktrees, lowering the concurrency setting simply stops new claims
until running work falls below the limit.

---

## 2. Choices behind lane add and remove

| Choice | Why |
| :--- | :--- |
| Raising capacity stages new slots and dispatches on the next pass | Staging in [`stage.go`](../../tools/tillr-drain/drain/stage.go) is idempotent, and a store event wakes the loop. |
| Lowering finishes in-flight work above the target before retiring slots | The owner's request; it keeps work in progress and lands candidates already produced. |
| The views say which lanes are draining out | Without it, 18 busy lanes after setting 16 looks like a failed command. |
| An idle slot retires before a busy one; among equals, the highest number first | Frees capacity at once and keeps lane names compact. |
| Desired state lives in the store, whether the loop is running or stopped | A process-id liveness check fails across container process namespaces, and a stopped drain must still accept the change. Loop presence is the file lease in [`presence.go`](../../tools/tillr-drain/presence/presence.go). |
| No tracked configuration file is the mutation path | Editing a tracked file dirties the trunk checkout and collides with landings. |
| Zero lanes is allowed | It drains ordinary work to idle while the loop keeps landing, proving and running express items. |
| No terminal hotkeys | The loop runs detached under its keeper with no terminal. |
| A slot does not retire the moment a subprocess exits | An idle slot can still hold a multi-step workflow, an unlanded candidate, a fork checkout or a paused segment. |
| No kill option; an opt-in pause instead | A kill orphans state and discards paid work. Session pause ([`tillr-restart.md`](../reference/tillr-restart.md#pausing-a-session)) reclaims capacity within seconds and loses nothing. |

---

## 3. Live lane scaling and graceful slot retirement

### 3.1 Operator command surface

```text
tillr drain scale [--lanes N] [--express M] [--pause] [--wait] [--json]
```

- `--lanes N` (`N >= 0`) sets the target count of ordinary lanes. Zero stops new ordinary
  starts while in-flight ordinary work, landings, rolling checks and express lanes continue.
- `--express M` (`M >= 0`) sets the target count of express lanes, the lanes reserved for
  work the owner is waiting on.
- At least one of the two is required; omitting one leaves that pool unchanged.
- **Graceful by default.** Without `--pause`, no running worker is interrupted; excess slots
  finish their work and then retire. With `--pause` on a lowered pool, excess running workers
  above the new target, newest first, are asked to pause
  ([Section 3.4](#34-removing-lanes-gracefully-target--active)). `--pause` has no effect when
  a pool is raised or unchanged, or when no loop is running.
- `--wait` blocks until a running loop acknowledges the target on its next pass, and times
  out cleanly if the loop is in a slow step; the stored target stays in force.
- **Works whether the loop is running or stopped.** The command writes the target to
  `drain_runtime_config` and appends a `drain.config-changed` event, then reports either that
  a running loop will apply it on the next pass or that it is saved for the next start
  ([Section 5.4](#54-startup-lane-count-reporting-and-fresh-start-flag-replacement)).

### 3.2 Slot lifecycle in `.tillr/state.db`

Run rows reference `lanes(lane_id)`, so **a `lanes` row is never deleted when scaling down.**
An additive migration adds one column:

```sql
ALTER TABLE lanes ADD COLUMN lifecycle TEXT NOT NULL DEFAULT 'active'
  CHECK (lifecycle IN ('active', 'draining', 'retired'));
```

| `lifecycle` | `state` | Planner behavior | View accounting |
| :--- | :--- | :--- | :--- |
| `active` | `idle`, `leased` or `dirty` | Eligible for new work and continuations when idle | Counted in the active target and offered capacity |
| `draining` | `leased`, `idle` or `dirty` | Closed to fresh items. May run continuations of the item pinned to its worktree until the retirement preconditions clear | Shown with active work and a `draining` badge; excluded from the target |
| `retired` | `idle` | Ignored; the row stays for history and the worktree stays clean on disk | Hidden from the lane strip and from offered counts |

### 3.3 Adding lanes (`target > active_or_draining`)

At the top of each pass:

1. **Cancel draining first.** A `draining` slot within the raised target returns to `active`
   with no worktree operation, and any run paused by scaling there becomes eligible to
   resume.
2. **Reactivate retired slots, then stage new ones**, in ascending index order.
3. **No fixed completion buffer.** Completions queue behind a mutex with a wake signal, so
   scaling up while workers are in flight never blocks a finishing worker.
4. **Dispatch on the same pass.** Reconciliation runs before planning, and a `drain.lanes`
   event records the before and after counts and what was staged, draining and retired.

### 3.4 Removing lanes gracefully (`target < active`)

Lowering a pool from `N` to `N'` moves `N - N'` slots out of `active`:

1. **Which slots leave first.**
   - **Tier 1, idle with nothing held** (highest number first): no workflow pin, no unlanded
     candidate, no paused segment, no warm session. These retire in the same pass.
   - **Tier 2, idle holding only a warm session for a refused single-step worker.** The slot
     retires; the refused item starts a fresh worker on another lane with no committed work
     lost.
   - **Tier 3, a running run or a pinned worktree obligation.** The slot becomes `draining`.
     Nothing is signaled, and while running workers in the pool meet or exceed `N'`, idle
     active slots wait instead of starting fresh items.
2. **With `--pause`.** Tiers 1 and 2 retire first. If running workers `R` still exceed `N'`,
   the `R - N'` newest-started workers have their slots set to `draining` and receive a
   bounded session-pause request (the bound is `roll.pause_timeout_seconds`):
   - An adapter that stops at a gap finishes its current turn or tool call and pauses with
     nothing lost.
   - A resumable adapter that stops where it stands is terminated and redoes the turn in
     progress when resumed.
   - An adapter that cannot resume is terminated and continues the same attempt in a fresh
     session from the worktree and transcript.

   > [!WARNING]
   > A run paused by scaling must not fall through to the immediate continuation that
   > `resumeAfterWall` gives a paused run, which would put running concurrency back above
   > `N'`. A durable scale-pause hold, parallel to `quota_pauses` in
   > [`quota_continue.go`](../../tools/tillr-drain/drain/quota_continue.go), keeps the segment
   > dormant until running concurrency drops below `N'` or the target is raised; it then
   > resumes in place as the same attempt, ahead of fresh starts.

3. **Seven preconditions before `draining` becomes `retired`**, checked at each pass and
   after each settlement:
   - no run presence lease on the lane;
   - no open writer on the run's stream;
   - no multi-node workflow pinned to the lane (a workflow in progress runs its remaining
     steps on the draining lane);
   - no item keeping the lane for an unlanded candidate
     ([`read.go`](../../tools/tillr-drain/lanestate/read.go));
   - no paused run bound to the lane, whatever paused it;
   - no dirty fork checkout;
   - a clean reset of the worktree to the trunk base.
4. **Retired worktrees stay on disk.** Removing a worktree inside the pass loop contends with
   the landing lock, changes what [`boundary.go`](../../tools/tillr-drain/internal/boundary/boundary.go)
   reads, and forces a full checkout on the next scale-up. Disk bounds belong to the worktree
   collector in [the vocabulary design](./tillr-vocabulary.md).

### 3.5 View, Observatory, and `why` representation

- **Counts.** `lanes_target` and `express_target` are the configured targets; `lanes_active`
  and `lanes_draining` (and the express equivalents) count rows by lifecycle. Each draining
  row carries its lane, its run or item, and why it has not retired: running, paused by
  scaling, finishing a workflow, or holding a candidate. Retired rows are excluded from every
  offered and idle count.
- **Display.** The status faces print, for example,
  `ordinary: 16 target, 18 present (16 active, 2 draining: lane-19, lane-20); express: 2 target, 2 active`.
  The Observatory's lane strip
  ([`LaneStrip.tsx`](../../tools/tillr-view/web/src/components/LaneStrip.tsx)) keeps draining
  lanes visible with a badge naming what they are finishing.
- **Controls ([OQ-LD4](#OQ-LD4)).** The Observatory's lane summary opens a control for lane
  counts, the pause option and caps. It writes the same store records and events as the CLI,
  under the Observatory's write-access rule
  ([`OQ-PR16`](../tillr/decision-provenance-review.md#OQ-PR16)). The view server's own store
  handle stays read-only: the write endpoints run the drain's commands as subprocesses.

---

## 4. Changing allocations on a running loop

Allocations have two halves: **routing** (which seats go to which backends, models, fallback
chains and shares) and **concurrency limits** (how many simultaneous runs a backend, a seat
or a kind of work may hold).

### 4.1 Live seat-to-backend and model routing

1. **Switching or editing the policy.**
   - Editing the active policy file reloads it on the next pass.
   - `tillr drain profile use <name>` (or `use --file <path>`) stores `seat_profile` in
     `drain_runtime_config`, taking the place of the sketched `policy_path` key and
     `tillr drain policy set <path>` (`D-DSP4`). `tillr drain policy` prints the accepted
     snapshot, and `tillr drain profile show` prints the active or named profile's seats,
     shares, and caps.
   - **Validation before activation.** `profile use` refuses an invalid or held profile
     synchronously. A bad edit to the active profile leaves the previous valid policy in
     force and records `refusal` on `PolicyState` (`tillr view status` appends
     `[reload refused]` and `tillr view waiting` shows the `backend-policy` warning row).
2. **In-flight runs and warm sessions.** A run never changes backend or model mid-run;
   routing applies at each new claim. A worker returned after its seat's route changed starts
   fresh on the new route (`workerSessionReason` in
   [`worker_session.go`](../../tools/tillr-drain/drain/worker_session.go) answers
   `seat-changed`). Designer sessions are looked up by backend, so switching the design
   backend starts or resumes that backend's own session.
3. **Shares take effect from the change.** A `seat_share_epochs` row records, per seat, the
   point at which its normalized share map last changed, and the deficit count runs only over
   dispatches after that point. History stays intact for audit.

### 4.2 Concurrency limits per backend, per seat, and per kind of work

**A concurrency limit never fails, cancels or rewrites an item; it only holds new claims
until a holder finishes.** Three optional maps cap simultaneous dispatches. Zero pauses new
dispatches on a key while active ones finish; an absent key is uncapped.

| Cap map | Keys | Example | What counts |
| :--- | :--- | :--- | :--- |
| `backend_caps` | Declared backends | `{"claude-designer": 2}` | Every active run on that backend, including parallel children |
| `seat_caps` | Declared seats | `{"design": 3, "build": 14}` | Every active run under that seat, across backends |
| `work_caps` | Workflow names or built-in work kinds | `{"scouted-design@v1": 2, "fixer": 1}` | Every active item or run of that workflow or kind |

- **Baseline in the policy file, overrides in the store ([OQ-LD3](#OQ-LD3)).** Standing caps
  live in the tracked backend policy beside the seats and backends they govern. Temporary
  per-checkout throttles are set with `tillr drain alloc` and stored in
  `drain_runtime_config`, never touching a tracked file. A per-key override wins over the
  baseline for that key; clearing it restores the baseline
  ([Section 5.2](#52-precedence-across-startups-tillr-drain-restart-and-tillr-keep)).
- **The command (`D-LD13`).** `tillr drain alloc` takes at least one repeatable option:

  ```text
  tillr drain alloc [--backend NAME=VALUE] [--seat NAME=VALUE] [--work NAME=VALUE]
                    (--root DIR | --store PATH) [--json]
  ```

  | `VALUE` | Stored | Effect on this checkout |
  | :--- | :--- | :--- |
  | An integer, zero or more | The number | Caps the key; zero pauses new claims |
  | `none` | `null` | No cap, even where the policy file sets one |
  | `reset` | The key is removed from the map | The policy file's baseline applies again |

  One command checks every option before it writes, then merges its keys into the stored maps in
  one write transaction, so two commands that change different keys keep both changes. A map left
  empty by `reset` loses its row. Names must be declared: a backend in the active policy's
  `backends`; a seat in its `seats` or in the seat catalog; for work, a workflow the checkout
  defines, written `name@vN`, or the built-in kind `fixer` (items whose id starts with `fixer-`)
  or `mechanic` (mechanic runs). An undeclared name, a repeated key, a bad value or no option at
  all exits 2 and writes nothing. `reset` alone accepts an undeclared name, so an override left
  behind by a policy change can be removed.
- **What the tree does today.** The loop enforces positive `backend_caps` and `seat_caps`. It
  ignores a stored zero (`readPositiveCapMap` in
  [`runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go)), never
  enforces `work_caps`, reads no caps from the policy file, and reports a cap hold as
  `agent-limit`. Task `ld1` closes these gaps with the command. From then on, a zero already
  stored on a checkout starts pausing its key.
- **No spillover ([OQ-LD2](#OQ-LD2)).** Spilling from a capped backend onto a fallback, and
  multi-backend setups generally, are outside this design and parked on
  [the tillr roadmap's Icebox](../roadmap.md#icebox). Hitting a cap holds new claims
  with the reason `backend-capped`, `seat-capped` or `work-capped` (`D-LD8`).

### 4.3 Four scheduling invariants required so caps work cleanly

1. **Claims are counted inside the pass.** The planner decides for every idle lane before any
   subprocess starts, so active counts are seeded from in-flight runs and incremented as each
   decision is emitted. Otherwise several lanes in one pass each see room under the cap.
2. **Parallel children count.** A parallel workflow step runs several child runs on one lane
   ([`parallel.go`](../../tools/tillr-drain/drain/parallel.go)). Each live child takes a slot
   before it starts; the rest queue; at least one child is always allowed when the cap is one
   or more.
3. **Continuations before fresh starts.** An item already holding a lane takes a free cap
   slot ahead of a fresh item, so lanes pinned by workflows cannot deadlock behind new work.
4. **Lowering a cap is graceful, and the wait reason is its own.** Runs over a lowered cap
   keep running and new claims wait. A capped item reports its cap, the count and the
   holders, never `backend-unavailable`, which means exhausted quota.

---

## 5. Where running configuration lives, restart persistence, and reading current values

### 5.1 Canonical storage in `.tillr/state.db`

```sql
CREATE TABLE IF NOT EXISTS drain_runtime_config (
  key        TEXT PRIMARY KEY,
  value_json TEXT NOT NULL,
  source     TEXT NOT NULL CHECK (source IN ('operator', 'migrated')),
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL
);
```

Keys: `ordinary_lanes` and `express_lanes` (integers, zero or more), `seat_profile` (profile
name, ordered list, or `--file` path; replacing the sketched `policy_path`), and
`backend_caps`, `seat_caps`, `work_caps` (maps of per-key overrides; a `null` value clears the
baseline cap for that key on this checkout).

Every mutation runs in one write transaction and appends a `drain.config-changed` event
carrying the key, the previous and new values, the source, who made it, and whether a loop
was present. The loop wakes on store events, so no socket, signal or tracked-file edit is
involved.

### 5.2 Precedence across startups, `tillr-drain restart`, and `tillr-keep`

| Priority | Source | When it wins |
| :--- | :--- | :--- |
| **1** | An explicit command-line option (`--lanes N` / `--max-agents N`, `--policy`, `--profile`, and the other standing start flags) on a fresh `tillr-drain loop` start (no `TILLR_RESTART_REQUEST` handoff in the environment, not `--check`) | On that start; for options backed by `drain_runtime_config` (`ordinary_lanes` and `seat_profile`), it also replaces the saved target so later passes, unflagged starts and in-place restarts inherit it (`D-LD10`, `D-LD11`). |
| **2** | `drain_runtime_config` (saved scale target / operator runtime override, a deliberate later act) | Across every pass boundary, across an in-place `exec` restart (`TILLR_RESTART_REQUEST` set) even when inherited `argv` holds an earlier `--lanes` or `--policy`, across keeper relaunches after a crash, and on any start that omits the CLI option. |
| **3** | `.tillr.toml` ([`settings.go`](../../tools/tillr/settings/settings.go)), including shared `[drain] <snake_case>` keys (with path keys resolved relative to `<root>`) | For repository-shared settings neither a fresh-start CLI option nor `drain_runtime_config` sets; overrides `TILLR_DRAIN_*` (`D-LD11`). Legacy lane-count keys remain parsed for compatibility; do not commit machine-local targets here. |
| **4** | `TILLR_DRAIN_<OPTION>` environment variable (`os.LookupEnv`) | Standing per-machine / jail defaults when none of priorities 1–3 sets the option; lane counts may use this machine-local source when no saved scale target exists; an invalid active value refuses startup with exit 2 naming the variable and value (`D-LD11`). |
| **5** | `~/.config/tillr/drain.json` (resolved under `TILLR_CONFIG_DIR` / `XDG_CONFIG_HOME` by the profile resolver) | Optional per-user `ordinary_lanes` and `express_lanes` defaults, plus the existing seat-profile selector. A lane-only file skips the policy rung; negative counts and an empty object refuse. |
| **6** | Built-in defaults | Two ordinary lanes; express capacity is `ceil(ordinary_lanes * 0.5)` with floor `1` (`DefaultExpressRatio = 0.5`, `DefaultExpressFloor = 1`); `<root>/config/tillr/backend-policy.json`; and each flag's compiled default. |

The keeper ([`tillr-drain keep`](../../tools/tillr-drain/keep/keep.go)) and `tillr-drain keep --restart`
(`just tillr-restart`) pass the environment (`TILLR_DRAIN_*`) through unchanged, pass an explicit
`--lanes` / `--max-agents` only on the first launch (omitting it on crash relaunches after a runtime
scale change so `tillr drain scale` survives recovery), synthesize no unset `--policy` or `--profile`
flag, and supply `LoopCommand`'s default helper flags (`--gate`, `--land`, `--verdict`, `--brief-template`)
only when not already provided in `extra`, `.tillr.toml` `[drain]`, or `TILLR_DRAIN_*` (`D-LD11`).
`tillr drain config --reset [lanes|express|policy|alloc|all]` deletes the named keys and falls back
to the lower sources.

### 5.3 How an operator reads the current value

`tillr drain config [--json]` prints every runtime setting, its effective value, any
transition in progress, and its source; the status faces and the Observatory header
summarize it.

```text
$ tillr drain config
ordinary_lanes   20        source: operator (via tillr drain scale)
                           status: 20 active, 0 draining
express_lanes    2         source: operator (via tillr drain scale)
seat_profile     copilot-gemini  source: operator (via tillr drain profile use)
backend_caps     claude-designer=2 (2/2 active)
                           source: operator override
seat_caps        (none)
work_caps        fixer=1 (0/1 active)
                           source: policy file
```

### 5.4 Startup lane-count reporting and fresh-start flag replacement

`D-LD10`, which amends `D-LD6`. A saved target that silently overrode an explicit launch flag
would let the loop run a lane count nobody asked for and nobody was told about.

1. **The start lines state each effective start value and its source.** After the build line and
   `.tillr.toml` summary, the loop reports the ordinary lane count and its source:
   - `loop: ordinary lanes: N (from --lanes flag; replaced saved target M)` (or `--max-agents`;
     the replacement clause appears only when a different target was saved);
   - `loop: ordinary lanes: N (from saved target)`;
   - `loop: ordinary lanes: N (from .tillr.toml)`;
   - `loop: ordinary lanes: N (from environment variable TILLR_DRAIN_LANES)` (or `TILLR_DRAIN_MAX_AGENTS`);
   - `loop: ordinary lanes: N (from default)`.

   Alongside it (`D-LD11`), the loop prints a start-options summary line and writes the resolved
   start options and their sources (`option`, `saved scale target`, `.tillr.toml`, `environment variable`,
   or `built-in default`) into `PolicyState` (`.tillr/loop/backend-policy.json`) so `tillr drain policy`
   (text and `--json`) shows every start value in force and where it came from. A live lane change
   between passes reports `loop: ordinary lane target is now N`.
2. **An explicit `--lanes N` (or `--max-agents N`) on a fresh start is the lane count and replaces
   the saved target**, with a `drain.config-changed` event when it changes a saved value. Standing
   defaults in `.tillr.toml` and `TILLR_DRAIN_*` never overwrite `drain_runtime_config`. `N < 0` is a
   usage error; zero offers no ordinary lanes. `tillr-drain loop --check` never writes the store.
3. **Restart persistence holds.** An in-place restart (`TILLR_RESTART_REQUEST` set) ignores the
   inherited `--lanes` / `--max-agents` when a target is saved; an unflagged start uses the saved
   target before `.tillr.toml` and `TILLR_DRAIN_*`; a keeper crash relaunch omits the boot flag.

| Alternative | Verdict |
| :--- | :--- |
| The saved target overrides `--lanes` on a fresh start | Rejected: the loop runs a count the launch command contradicts, without saying so. |
| Refuse to start when the flag and the saved target disagree | Rejected: a keeper launched with `--lanes` would crash-loop until someone intervened. |
| Let inherited `--lanes` override the store on an in-place restart or `--check` | Rejected: every binary roll would wipe live scale changes (`D-LD3`). |
| Honor `--lanes` in memory only | Rejected: the first pass re-reads the saved target and snaps back to it. |

### 5.5 Uniform environment and `.tillr.toml` start defaults

`D-LD11` (designer's decision from an operator request, paired with
[`D-DSP19`](./tillr-seat-profiles.md#44-uniform-environment-and-tillrtoml-start-defaults-for-tillr-drain-loop);
not an owner ruling - the owner may overturn it):

1. **Uniform mapping:** Every standing `tillr-drain loop` start option (`25` options:
   `--exit-when-drained`, `--store`, `--max-agents`, `--lanes`, `--worktree-count`,
   `--worktree-disk-budget`, `--max-concurrent-triage`, `--lane-root`, `--backoff-base`,
   `--fallback-poll`, `--no-notify`, `--policy`, `--profile`, `--run-bin`, `--item-bin`,
   `--brief-template`, `--gate`, `--land`, `--verdict`, `--replay`, `--heavy-gate`,
   `--rolling`, `--fixer-gate`, `--questions-cmd`, `--questions-index`) derives environment
   variable `TILLR_DRAIN_<UPPER_SNAKE>` and `.tillr.toml` key `[drain] <snake_case>`, with no
   per-option exception. Only `--check`, `--migrate-owner-questions`, `--now`, and `--root` are
   excluded (one-shot modes, injected test clock, and checkout selector). Lane counts are
   machine-local and set through `tillr-drain scale`; shared `[lanes]` protections and environment
   declarations stay in `.tillr.toml`, along with `[brief] template` and `[worktrees]` `max_count` /
   `disk_budget_bytes` aliases. Conflicting `max-agents` and `lanes` values at the same rung also
   refuse with exit 2.
2. **Portable paths in `.tillr.toml` and strict env validation:** Path-valued `[drain]` keys in
   `.tillr.toml` (`policy`, `brief_template`, `store`, `questions_index` via `validRepoFilePath`,
   and `lane_root` via `cleanChecksDir`) forbid absolute paths, `..` traversal, and `.git`, and
   resolve against `<root>`. Any active `TILLR_DRAIN_<OPTION>` value that the option refuses exits
   2 naming the variable and value - never falling through. `tools/tillr-drain/README.md` documents
   the variables, excluded flags, and precedence order.
3. **Per-user lane fallback (`D-LD12`):** `drain.json` may additionally provide
   `ordinary_lanes` and `express_lanes`. It remains below both `.tillr.toml` and the environment,
   so a legacy repository lane key still wins over a machine's environment or user default.
   `TILLR_DRAIN_EXPRESS_LANES` is the express counterpart to `TILLR_DRAIN_LANES`; a fresh explicit
   CLI lane flag or a stored runtime target still wins above all these start defaults.

---

## 6. Survey of everything fixed at loop start today

The rule (`D-LD9`): a setting consulted afresh for each run, candidate, landing or pass is
changeable while running; a setting that identifies the drain instance or is compiled into
the process needs a restart. A reloaded file is hashed at the top of each pass; a malformed
edit is refused with a `drain.settings-refused` event and the last valid settings stay in
force; an operator override in `drain_runtime_config` wins.

| Surface | Class | Reason |
| :--- | :--- | :--- |
| `--lanes`, `--express` | Changeable while running | [Section 3](#3-live-lane-scaling-and-graceful-slot-retirement) |
| `--policy` and the policy file's contents, shares and caps | Changeable while running | [Section 4](#4-changing-allocations-on-a-running-loop) |
| `--backoff-base`, `--brief-template`, `--gate`, `--land`, `--verdict`, `--replay`, `--heavy-gate`, `--rolling` (non-empty only), `--fixer-gate`, `--questions-cmd` | Changeable while running | Each is a wait or a command used for the next subprocess; a step in flight finishes with what it started with. |
| Every key of `.tillr.toml` and of `config/tillr/gate-policy.json` | Changeable while running | Each is consulted at a pass, staging, landing or proof boundary. |
| Workflow files, the brief template, backend adapter scripts, gate check declarations | Already live | Read per item, per run or per gate process. An item in flight keeps the graph it started with. |
| `--root`, `--store`, `--lane-root`, `--run-bin`, `--item-bin`, `--exit-when-drained` | Restart required | They identify the repository, the store, the worktree root and the process's lifetime. |
| The process environment | Restart required | It cannot be changed from outside a running process. Credential files it points at are re-read per use. |
| The compiled `tillr-drain` binary | Restart required | New code needs a re-execution; [graceful restart](../reference/tillr-restart.md) pauses and resumes runs in place. |
| Binaries run as subprocesses (gate, land, the CLI) | Live once reinstalled | Each invocation runs the installed binary. |
| The keeper's own flags and the Observatory server | Their own restart | Neither restart touches the loop or a running lane. |

---

<a id="7-decision-ledger"></a>
## Decision Ledger

### Settled by the owner

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| `D-LD1` | Ordinary and express lane counts change on a running drain: raising takes effect at the next start decision, lowering is graceful, and the views show lanes draining out. | 2026-11-19 | [Section 3](#3-live-lane-scaling-and-graceful-slot-retirement) | Partial: both lane counts change live; no slot is marked draining (`ld3`) |
| `D-LD2` | Allocations, both routing and concurrency caps, change on a running drain. | 2026-11-19 | [Section 4](#4-changing-allocations-on-a-running-loop) | Partial: policy file reload, `tillr drain profile use`, and positive backend and seat caps; no cap-setting command (`ld1`) |
| `D-LD3` | Running configuration persists across restarts and keeper relaunches, and operators have a read surface showing effective values and their sources. | 2026-11-19 | [Section 5](#5-where-running-configuration-lives-restart-persistence-and-reading-current-values) | Yes: `drain_runtime_config` and `tillr drain config` |
| <a id="OQ-LD1"></a>[`OQ-LD1`](#OQ-LD1) | **Owner ruling:** lowering lanes is graceful by default, and `--pause` is an opt-in that pauses excess running workers, newest first, through session pause instead of killing processes. | 2026-11-19 | [Section 3.1](#31-operator-command-surface), [Section 3.4](#34-removing-lanes-gracefully-target--active) | Yes: `tillr drain scale --pause` |
| <a id="OQ-LD2"></a>[`OQ-LD2`](#OQ-LD2) | **Owner ruling:** multi-backend setups and cap spillover are deferred to a separate design on the roadmap's Icebox; no spillover option was chosen. "I'm not ready for this. I will manually switch them right now and restart. But I do want to do this eventually". | 2026-11-20 | [Section 4.2](#42-concurrency-limits-per-backend-per-seat-and-per-kind-of-work) | Not applicable |
| <a id="OQ-LD3"></a>[`OQ-LD3`](#OQ-LD3) | **Owner ruling:** baseline caps live in the tracked backend policy, with live per-checkout overrides in the store, "standing subscription protections belong in git, while one-hour machine throttles must never dirty the trunk checkout." | 2026-11-20 | [Section 4.2](#42-concurrency-limits-per-backend-per-seat-and-per-kind-of-work), [Section 5.1](#51-canonical-storage-in-tillrstatedb) | Partial: the store keys; no baseline in the policy file and no `alloc` (`ld1`) |
| <a id="OQ-LD4"></a>[`OQ-LD4`](#OQ-LD4) | **Owner ruling:** both CLI commands and Observatory controls adjust lane counts and caps, writing the same store records, under the Observatory's write-access rule. | 2026-11-20 | [Section 3.5](#35-view-observatory-and-why-representation) | Partial: `tillr drain scale` only (`ld1`, `ld2`) |

### The designer's decisions, awaiting the owner's review

None of these is the owner's ruling; the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| `D-LD4` | A `lifecycle` column on `lanes` (`active`, `draining`, `retired`); rows are never deleted, retired worktrees stay on disk, idle excess slots retire at once, and a draining slot waits for seven preconditions. **Rejected:** deleting rows; retiring between nodes of a workflow; removing worktrees in the pass loop. | 2026-11-19 | [Section 3.2](#32-slot-lifecycle-in-tillrstatedb), [Section 3.4](#34-removing-lanes-gracefully-target--active) | Partial: the column and its reader (`ld3`) |
| `D-LD5` | Zero is a valid lane count for either pool, and completions queue without a fixed buffer. **Rejected:** a minimum of one; a buffer sized at startup. | 2026-11-19 | [Section 3.1](#31-operator-command-surface), [Section 3.3](#33-adding-lanes-target--active_or_draining) | Yes |
| `D-LD6` | Runtime overrides live in `drain_runtime_config` with `drain.config-changed` events and work whether the loop runs or not. Amended by `D-LD10` and `D-LD11`. **Rejected:** mutating tracked files; letting inherited arguments overwrite stored changes on restart. | 2026-11-19; amended 2026-11-23, 2026-11-28 | [Section 5.1](#51-canonical-storage-in-tillrstatedb), [Section 5.2](#52-precedence-across-startups-tillr-drain-restart-and-tillr-keep) | Yes |
| `D-LD7` | Share deficits count from a per-seat epoch recorded when that seat's share map changes. **Rejected:** deleting dispatch history; all-time counting. | 2026-11-19 | [Section 4.1](#41-live-seat-to-backend-and-model-routing) | Table only (`ld7`) |
| `D-LD8` | Caps count claims inside the pass, count parallel children, put continuations ahead of fresh starts, and report their own wait reasons. **Rejected:** counting only after spawn; ignoring parallel children; reusing `backend-unavailable`. | 2026-11-19 | [Section 4.3](#43-four-scheduling-invariants-required-so-caps-work-cleanly) | Partial: positive backend and seat caps count inside the pass; holds still read `agent-limit` (`ld1`) |
| `D-LD9` | Settings consulted per pass, run or landing reload live and refuse invalid edits; settings that identify the instance or are compiled in need a restart. The owner may overturn this row by row. | 2026-11-19 | [Section 6](#6-survey-of-everything-fixed-at-loop-start-today) | Partial: `.tillr.toml` reload |
| `D-LD10` | The start line states the ordinary lane count and its source; an explicit `--lanes` on a fresh start is the count and replaces the saved target; restarts, unflagged starts and keeper relaunches use the saved target (extended across `.tillr.toml` and `TILLR_DRAIN_*` by `D-LD11`). **Rejected:** the alternatives in Section 5.4. | 2026-11-23; extended 2026-11-28 | [Section 5.2](#52-precedence-across-startups-tillr-drain-restart-and-tillr-keep), [Section 5.4](#54-startup-lane-count-reporting-and-fresh-start-flag-replacement) | Yes |
| <a id="D-LD11"></a>`D-LD11` | **From an operator request; the designer's decision, not an owner ruling (the owner may overturn it).** Extends `D-LD6` and `D-LD10` and pairs with [`D-DSP19`](./tillr-seat-profiles.md#decision-ledger): every standing `tillr-drain loop` start option (`25` options; excluding only `--check`, `--migrate-owner-questions`, `--now`, and `--root`) maps uniformly to `TILLR_DRAIN_<UPPER_SNAKE>` (`os.LookupEnv`) and `[drain] <snake_case>` in `.tillr.toml` (with path keys validated as clean `<root>`-relative paths and resolved against `<root>`, and existing `[brief] template` / `[worktrees]` keys kept as `.tillr.toml`-rung aliases). Precedence on a fresh start: CLI option > saved runtime target in `drain_runtime_config` (outranks inherited boot `argv` on `TILLR_RESTART_REQUEST` in-place `exec` restarts) > `.tillr.toml` > `TILLR_DRAIN_<OPTION>` > built-in default. Invalid active `TILLR_DRAIN_*` values exit 2 naming the variable and value; loop start output and `tillr drain policy` (`PolicyState`) report each value and its source; `tillr-drain keep` and `just tillr-restart` pass `TILLR_DRAIN_*` through unchanged without synthesizing unset CLI flags. **Rejected:** `environment > .tillr.toml`; skipping invalid `TILLR_DRAIN_*` values; letting `.tillr.toml` or `TILLR_DRAIN_*` overwrite `drain_runtime_config`. | 2026-11-28, designer, from an operator request | [Section 5.2](#52-precedence-across-startups-tillr-drain-restart-and-tillr-keep), [Section 5.4](#54-startup-lane-count-reporting-and-fresh-start-flag-replacement), [Section 5.5](#55-uniform-environment-and-tillrtoml-start-defaults) | Yes |
| `D-LD12` | Add optional per-user `ordinary_lanes` and `express_lanes` defaults to `~/.config/tillr/drain.json`, add `TILLR_DRAIN_EXPRESS_LANES`, and preserve [`D-LD11`](#D-LD11)'s uniform precedence: CLI > stored runtime target > `.tillr.toml` > `TILLR_DRAIN_*` > `drain.json` > built-in default. This is a designer's application of the layered hierarchy recorded in [`OQ-DSP2`](./tillr-seat-profiles.md#OQ-DSP2); it is a designer's decision, and the owner may overturn it. The request's `environment > .tillr.toml` exception is rejected. | 2026-12-22, designer | [Question resolution](#question-resolution), [Section 5.2](#52-precedence-across-startups-tillr-drain-restart-and-tillr-keep) | Yes (`44a08c76`, `ld6`) |
| <a id="D-LD13"></a>`D-LD13` | `tillr drain alloc` sets caps with repeatable `--backend`, `--seat` and `--work` `NAME=VALUE` options, where a value is a number, `none` or `reset`; it merges keys in one write transaction and refuses undeclared names. Zero pauses a key everywhere caps are checked. **Rejected:** keeping today's reading of a stored zero as uncapped, because `none` already says that and lane counts treat zero as stop; replacing a whole map per command, which would lose another command's change; accepting unknown names, which would store a cap nothing enforces. | 2026-12-24, designer | [Section 4.2](#42-concurrency-limits-per-backend-per-seat-and-per-kind-of-work) | No (`ld1`) |
| <a id="OQ-LD5"></a>[`OQ-LD5`](#OQ-LD5) | **Resolved by `D-LD12`, a designer's application of the owner ruling.** The owner settled the layered model: a user default is overridden by project configuration, then by runtime/agent overrides. The owner did not explicitly rank lane-count environment variables against legacy `.tillr.toml` keys; `D-LD12` makes that specific design choice and selects Option B. | 2026-12-22 (owner ruling 2026-12-07) | [Question resolution](#question-resolution), `D-LD12` | Yes (`44a08c76`, `ld6`) |

---

## 8. Build phases (sketch)

A seed for an implementation plan, not a hand-off: it holds what the design work surfaced and is
incomplete until a planner reads the tree. On any conflict about behavior, the sections above win.
`tillr-keep` already reads the saved ordinary lane target from the store.

The phases are ordered so each slice compiles and passes its module's suite on the trunk, and so independent slices touch different files.

| Phase | Scope and target files | Rests on | Done when |
| :--- | :--- | :--- | :--- |
| **1. Runtime config store, precedence and keeper sync** | [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go) and [`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go) (the lane lifecycle column and `seat_shares` epochs), [`live_scale.go`](../../tools/tillr-drain/drain/live_scale.go), [`loop.go`](../../tools/tillr-drain/drain/loop.go), [`main.go`](../../tools/tillr-drain/main.go) (a `config` read and reset face, and the lane count on the start line), [`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go) (read every runtime value from the store, and omit the boot-time `--lanes` on a crash relaunch) | `D-LD3`, `D-LD4`, `D-LD6`, `D-LD10`, `D-LD11` | Runtime values persist across an in-place `tillr drain restart`, an unflagged start and a `tillr-keep` crash relaunch; `tillr drain config [--json]` prints each effective value and its source |
| **2. Lane scaling and graceful slot retirement** | [`main.go`](../../tools/tillr-drain/main.go) (the `scale` face), [`loop.go`](../../tools/tillr-drain/drain/loop.go) (an unbounded completion queue and slot reconciliation at the start of a pass), [`stage.go`](../../tools/tillr-drain/drain/stage.go), [`lane_base.go`](../../tools/tillr-drain/internal/lanepool/lane_base.go), [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go) (eligibility by lifecycle, and the retirement preconditions the design lists), [`why.go`](../../tools/tillr-drain/why.go) | [OQ-LD1](#OQ-LD1) | Scaling ordinary or express lanes up stages or reactivates slots on the next pass; scaling down retires idle slots at once and holds busy slots in `draining` until every precondition clears, without deleting `lanes` rows or ending runs; `0` is allowed; a re-increase flips `draining` slots back to `active` first |
| **3. Draining lanes in the view and the Observatory** | [`tools/tillr-view/lanes.go`](../../tools/tillr-view/lanes.go), [`serveread.go`](../../tools/tillr-view/serveread.go), [`LaneStrip.tsx`](../../tools/tillr-view/web/src/components/LaneStrip.tsx), and the header and status components and tests under [`tools/tillr-view/`](../../tools/tillr-view/) | [OQ-LD4](#OQ-LD4) | `retired` rows do not count toward the lane totals; `tillr view status`, `tillr view lanes` and the Observatory show target counts, active counts, and each `draining` lane with why it is still finishing |
| **4. Policy switching, `seat_shares` epochs and concurrency caps** | [`policy.go`](../../tools/tillr-drain/internal/policy/policy.go), [`policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go), [`seat_shares.go`](../../tools/tillr-drain/internal/planner/seat_shares.go), [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go), [`parallel.go`](../../tools/tillr-drain/drain/parallel.go), [`main.go`](../../tools/tillr-drain/main.go) (the `alloc` face; `profile use` is built) | [OQ-LD2](#OQ-LD2), [OQ-LD3](#OQ-LD3), `D-LD13` | `tillr drain profile use` swaps the active policy and refuses an invalid one; a `seat_shares` change counts from a fresh epoch; `backend_caps`, `seat_caps` and `work_caps` count claims made within a pass and parallel child runs, and `tillr drain why` names `backend-capped`, `seat-capped` or `work-capped` |
| **5. Reload of `.tillr.toml` and `gate-policy.json` between passes, and operating documents** | [`settings.go`](../../tools/tillr/settings/settings.go), [`redcap/policy.go`](../../tools/tillr/redcap/policy.go), [`loop.go`](../../tools/tillr-drain/drain/loop.go), [the drain README](../../tools/tillr-drain/README.md), [the view README](../../tools/tillr-view/README.md) and the `tillr-operating` skill | `D-LD9` | Editing `.tillr.toml` or `config/tillr/gate-policy.json` takes effect at the next pass, an invalid file is refused with `drain.settings-refused` and the last valid values stay in force, and every new face answers `--help` |

### Checks for the planner

- **Keep slot reconciliation behind one narrow interface** in `tools/tillr-drain/drain/`. When [item-owned worktrees](./tillr-vocabulary.md#3-what-a-lane-was-and-the-worktree-as-a-resource) replace numbered lanes, the runtime config table and the `scale`, `alloc` and `config` faces should carry over to the running-agent limit without a schema change.
- **Read-only faces open stores that were never migrated.** [`lanestate/read.go`](../../tools/tillr-drain/lanestate/read.go), [`lanes.go`](../../tools/tillr-view/lanes.go) and [`serveread.go`](../../tools/tillr-view/serveread.go) open a store read-only and run no migration, so a query on a new column or table is guarded by schema introspection, and a store without the lifecycle column reads as every lane `active`.
- **Phases 2 and 4 share files.** Both change [`plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and [`main.go`](../../tools/tillr-drain/main.go), so phase 4 follows phase 2. Phase 3 can run beside either once phase 1's schema is in.
- **A documented face must exist.** `FacesHelpError` in [`tools/tillr/tillrdocs`](../../tools/tillr/tillrdocs) runs each documented `tillr drain <face>` with `--help`, so a slice that documents a new face ships with, or after, the face itself.

---

## Question resolution

[`OQ-LD1`](#OQ-LD1) through [`OQ-LD4`](#OQ-LD4) are settled owner rulings compacted into [Section 7](#7-decision-ledger). [`OQ-LD5`](#OQ-LD5) is resolved below by the designer's `D-LD12` application of the owner's broader layered-configuration ruling. The owner ruling constrains the hierarchy but does not itself decide the lane-specific Option B precedence; this design has no open owner question and is ready to plan and build.

A filed request asks to extend `userDefault` in [`tools/tillr-drain/profile_rungs.go`](../../tools/tillr-drain/profile_rungs.go) (keeping `DisallowUnknownFields`) with optional `ordinary_lanes` and `express_lanes` integers in `~/.config/tillr/drain.json`, add `TILLR_DRAIN_EXPRESS_LANES` in [`tools/tillr-drain/loop_options.go`](../../tools/tillr-drain/loop_options.go) for parity with `TILLR_DRAIN_LANES`, and apply the precedence `explicit CLI flags > stored drain_runtime_config overrides > env vars (TILLR_DRAIN_LANES / TILLR_DRAIN_EXPRESS_LANES) > per-repo .tillr.toml > ~/.config/tillr/drain.json > built-in defaults (2 ordinary / 1 express)`.

- **Tree state checked on `00d248e9` (2026-12-20) and why a precedence decision was required (F7):**
  - [`D-LD11`](#D-LD11) ([Section 5.2](#52-precedence-across-startups-tillr-drain-restart-and-tillr-keep), paired with [`D-DSP19`](./tillr-seat-profiles.md#D-DSP19)) establishes one uniform precedence across all 25 standing `tillr-drain loop` start options: `CLI option > drain_runtime_config > .tillr.toml > TILLR_DRAIN_<OPTION> > built-in default`, and explicitly lists `environment > .tillr.toml` as rejected. Owner ruling [`OQ-DSP2`](./tillr-seat-profiles.md#OQ-DSP2) (2026-12-07) similarly describes a user-level default plumbed through a jail overridden by per-project `.tillr.toml`, overridden in turn by runtime/agent overrides.
  - Conversely, [Standing operating ruling 1.4](../reference/operating-rulings.md#14-standing-restart-authority-and-lane-target-sanctity) and [Machine-local lane counts](../reference/tillr-machine-local-lane-counts.md) establish that lane counts are machine-local capacity rather than repository policy; `[drain] lanes`, `[drain] max_agents`, and `[lanes] express` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) remain parsed only for legacy consumer compatibility and are omitted from this repository's [`.tillr.toml`](../../.tillr.toml).
  - [`D-DSP12`](./tillr-seat-profiles.md#D-DSP12) and [`D-DSP15`](./tillr-seat-profiles.md#D-DSP15) define `~/.config/tillr/drain.json` as a seat-profile selector only (`userDefault` has `Profile` and `Profiles` fields, and `resolveUserDefaultRung` in [`tools/tillr-drain/profile_rungs.go`](../../tools/tillr-drain/profile_rungs.go) currently refuses a `drain.json` that names neither `profile` nor `profiles`). Commit `afdf4da3` already promoted this conflict to the roadmap's [Open Owner Decisions](../roadmap.md#open-owner-decisions-oq-) table for owner ruling.
- **Full-request flaw audit (`P6`, [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json)):** Beyond F7 above, auditing the whole saved request finds two amendable flaws (and no split under F5) that must be reflected once [`OQ-LD5`](#OQ-LD5) is answered:
  - **F3 (tree contradictions):**
    - The request describes the built-in express default as fixed `1` (`built-in defaults (2 ordinary / 1 express)`), whereas `ResolveExpressLimit` in [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go) uses `DefaultExpressRatio = 0.5` and `DefaultExpressFloor = 1` (`ceil(ordinary_lanes * 0.5)` with floor `1`, which equals `1` at `ordinary_lanes = 2` but scales when `ordinary_lanes > 2`).
    - `tillr-drain loop` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) has `--lanes` / `--max-agents` for ordinary lanes and no `--express` CLI flag (express overrides come from `tillr drain scale --express`, stored in `drain_runtime_config`).
    - Wiring `express_lanes` defaults into the running loop and read surfaces requires updating `expressAgentLimit` in [`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go), `ResolveExpressLimit` in [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go), [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), and `collectConfigSettings` in [`tools/tillr-drain/config_face.go`](../../tools/tillr-drain/config_face.go), as well as letting `resolveUserDefaultRung` skip the policy rung when `drain.json` specifies only lane counts (`ordinary_lanes` / `express_lanes` as `*int`, allowing `0` per `D-LD5` and refusing negative values or empty `{}`).
  - **F6 (joined criterion clauses):** Criterion `c6` combines `TILLR_DRAIN_EXPRESS_LANES` env-var parity with the full 6-rung cross-source precedence order across both ordinary and express lane pools.

1. <a id="OQ-LD5"></a>**[`OQ-LD5`](#OQ-LD5) - settled as Option B.** `drain.json` accepts per-user lane defaults, and lane environment variables remain below project `.tillr.toml`.

   Adding per-user lane defaults in `~/.config/tillr/drain.json` and `TILLR_DRAIN_EXPRESS_LANES` lets an operator carry machine-local concurrency defaults across repositories (for example via a personal pack into jails), just like seat profiles. The policy choice is whether lane counts should take a machine-local exception that puts `TILLR_DRAIN_LANES` / `TILLR_DRAIN_MAX_AGENTS` / `TILLR_DRAIN_EXPRESS_LANES` ahead of legacy `.tillr.toml` lane keys, keep [`D-LD11`](#D-LD11)'s uniform `.tillr.toml > TILLR_DRAIN_* > drain.json` order, or leave `drain.json` strictly for seat profiles. Under either Option A or Option B, `drain.json` keeps `DisallowUnknownFields`, accepts optional nonnegative integer `ordinary_lanes` and `express_lanes` (`0` allowed per `D-LD5`; negative refused with exit 2), allows a lane-only `drain.json` without `profile`/`profiles` to skip the policy rung cleanly, and preserves `ResolveExpressLimit`'s built-in formula (`ceil(ordinary_lanes * 0.5)` with floor `1`) when no express override or default is set.

   - **Option A - Adopt the request's lane-count precedence (`CLI > drain_runtime_config > env > .tillr.toml > drain.json > built-in`) as a machine-local exception to [`D-LD11`](#D-LD11).** Extend `userDefault` in `tools/tillr-drain/profile_rungs.go` with optional `ordinary_lanes` and `express_lanes`, add `TILLR_DRAIN_EXPRESS_LANES` in `tools/tillr-drain/loop_options.go` (wired through `expressAgentLimit` and `collectConfigSettings`), and rank `TILLR_DRAIN_LANES` / `TILLR_DRAIN_MAX_AGENTS` / `TILLR_DRAIN_EXPRESS_LANES` above legacy `.tillr.toml` lane keys (`[drain] lanes`, `[drain] max_agents`, `[lanes] express`) because lane counts are machine-local capacity rather than repository policy. Keep [`D-LD11`](#D-LD11)'s `.tillr.toml > TILLR_DRAIN_*` order for all other standing loop options.
   - **Option B - Add `drain.json` lane defaults and `TILLR_DRAIN_EXPRESS_LANES`, keeping [`D-LD11`](#D-LD11)'s uniform precedence (`CLI > drain_runtime_config > .tillr.toml > env > drain.json > built-in`).** Extend `userDefault` in `tools/tillr-drain/profile_rungs.go` with optional `ordinary_lanes` and `express_lanes` and add `TILLR_DRAIN_EXPRESS_LANES` for parity with `TILLR_DRAIN_LANES`, while preserving one uniform precedence order across all loop options ([`D-LD11`](#D-LD11), [`D-DSP19`](./tillr-seat-profiles.md#D-DSP19), and [`OQ-DSP2`](./tillr-seat-profiles.md#OQ-DSP2)). In repositories following [Machine-local lane counts](../reference/tillr-machine-local-lane-counts.md) (omitting lane keys from `.tillr.toml`), env vars and `drain.json` apply normally; in legacy consumer repositories that explicitly set `[drain] lanes` / `[lanes] express` in `.tillr.toml`, `.tillr.toml` continues to outrank `TILLR_DRAIN_*`.
   - **Option C - Keep [`D-LD11`](#D-LD11) and [`D-DSP15`](./tillr-seat-profiles.md#D-DSP15) unchanged (no `drain.json` lane keys and no `env > .tillr.toml` change).** Keep `~/.config/tillr/drain.json` strictly as the person's default seat-profile selector (`profile` / `profiles`), keep `.tillr.toml > TILLR_DRAIN_*`, and decline expanding `drain.json` to lane counts (either declining the request whole or accepting only `TILLR_DRAIN_EXPRESS_LANES` below `.tillr.toml` as a narrow follow-up).

   _Leaning:_ Option B. It delivers both per-user `drain.json` lane defaults and `TILLR_DRAIN_EXPRESS_LANES` while preserving one uniform precedence rule across all loop start options ([`D-LD11`](#D-LD11), [`D-DSP19`](./tillr-seat-profiles.md#D-DSP19), and [`OQ-DSP2`](./tillr-seat-profiles.md#OQ-DSP2)), and any repository obeying [Machine-local lane counts](../reference/tillr-machine-local-lane-counts.md) omits lane keys from `.tillr.toml` anyway.

   **Answer:**

   > Owner ruling, 2026-12-07: "we should allow a default in a user config that is passed in somehow as well. That's plumbed through YoloJail as well as a per project override, as well as allow the agent to override even that."
   >
   > **Designer's resolution (`D-LD12`, 2026-12-22):** That owner ruling establishes user, project, and runtime layers but does not select Option B or explicitly order lane-count environment variables against legacy `.tillr.toml` keys. Applying the layered model, this design selects Option B: extend `userDefault` with optional nonnegative `ordinary_lanes` and `express_lanes`, add `TILLR_DRAIN_EXPRESS_LANES`, and preserve CLI > `drain_runtime_config` > `.tillr.toml` > `TILLR_DRAIN_*` > `drain.json` > built-in default. A lane-only `drain.json` is valid and skips profile resolution; negative values and an empty object are refused. The existing `ResolveExpressLimit` formula remains the final built-in fallback. `D-LD12` is a designer's decision that the owner may overturn.
