---
title: "Discover .tillr/state.db automatically in the Pi footer after store initialization"
status: accepted
stage: DECIDED
stage-since: 2026-12-23
updated: 2026-12-23
tags:
  - tillr
  - pi
  - footer
  - extension
  - statusline
  - design
summary: "Replaces the early absent-store return in yolo-packs/tillr/files/extensions/tillr-status.ts with a three-mode lifecycle (inactive, discovering, polling) using a quiet, bounded exponential-backoff existence probe (3s to 15s, unref'd, zero tillr-view spawns and zero direct SQLite access), handle-owned timer callbacks, generation-scoped fetch and post-await command isolation, and strict teardown across disable, session switch, headless sessions, and shutdown."
depends-on:
  - ../reference/operating-rulings.md
  - examining-gate-lane-occupancy.md
vantage:
  status-chip: true
---

# Discover `.tillr/state.db` automatically in the Pi footer after store initialization

**Status:** 2026-12-23. Nothing built. Ground truth was reverified on `14974739afdcc1791f84a61d6e3c4a5d3208d251`: `yolo-packs/tillr/files/extensions/tillr-status.ts` and `tests/tillr-status.test.mjs` are unchanged from `c2a30b8eb8d91d3222e8be682e94d86eb16a42d1`, and `node --test tests/tillr-status.test.mjs` passed all 23 existing tests on 2026-12-23.

**Design settlement:** This pass is complete at `status: accepted`, `stage: DECIDED` with zero unanswered question directives. The [companion build plan](./pi-footer-automatic-store-discovery-plan.md) is accepted at the same stage with `planning-actions: none`; `tillr-item sync --check-plan docs/design/pi-footer-automatic-store-discovery-plan.md --root . --json` validated it with zero findings on 2026-12-23. Implementation remains pending under `afd1`.

> **In short.** A Pi UI session started before `.tillr/state.db` exists never discovers the store because `startPolling` in `tillr-status.ts` exits without scheduling any timer when `checkExists(storePath)` is `false`. Separating extension runtime state into three explicit modes (`inactive`, `discovering`, and `polling`) backed by a quiet, bounded exponential-backoff existence probe (`3s -> 6s -> 12s -> 15s`), handle-owned timer callbacks, and generation-scoped fetch and command-continuation isolation restores automatic same-session footer discovery without spawning `tillr-view`, reading SQLite directly, or leaking timers or stale sessions.

**Why it matters.** Consumer report Flapboard `TILLR-483` (formerly `MATT-PI-15`, reported by `project:forms-flow-optimize/agent`) observed that users who open Pi in a repository and then initialize `tillr` or start the drain never see the status footer until they restart Pi or manually toggle `/tillr-status`.

**The shape.** Two pure decision helpers (`decideSessionMode` and `nextDiscoveryDelayMs`) plus one single-writer lifecycle controller inside `registerTillrStatus` in [`yolo-packs/tillr/files/extensions/tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts), verified by deterministic unit tests in [`tests/tillr-status.test.mjs`](../../tests/tillr-status.test.mjs).

**Cost.** Adds one unref'd `setTimeout` (`discoveryTimer`) doing a single `existsSync` (`stat(2)`) check every 3–15 seconds while a UI session is enabled and its store is absent, plus two optional additive fields on `RegisterTillrStatusDeps` (`discoveryIntervalMs`, `discoveryMaxIntervalMs`). Zero changes to `tools/tillr-view`, zero changes to `TillrPiStatusHost` v1 or external `fetchStatusline` / `formatStatuslineWidget` exports, and zero OS filesystem watcher handles.

**Start at [Section 2](#2-three-mode-lifecycle-and-bounded-existence-probe-d-afd1)** — the pure state-machine split and bounded backoff policy.

**Needs your ruling:** None. All decisions below are **designer's decisions** (synthesized from the filed consumer request under [Operating ruling 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)), not owner rulings; the owner may overturn any entry in [Section 6](#6-decision-ledger).

**Reads with:** [`pi-footer-automatic-store-discovery-plan.md`](./pi-footer-automatic-store-discovery-plan.md) (the single-slice companion build plan), [`examining-gate-lane-occupancy.md`](./examining-gate-lane-occupancy.md) (separate occupancy/accounting display work that this design does not widen into), and [Roadmap](../roadmap.md#milestone-2-active-consumer-bugs-and-unattended-drain-polish) (Milestone 2 routing).

---

## 1. Diagnosis on `c2a30b8eb8d91d3222e8be682e94d86eb16a42d1`

Inspecting [`yolo-packs/tillr/files/extensions/tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts) (`registerTillrStatus`, `startPolling`, `refresh`, `renderWidget`, `session_switch`, `session_shutdown`, and `/tillr-status`) and [`tests/tillr-status.test.mjs`](../../tests/tillr-status.test.mjs) establishes four concrete lifecycle gaps:

1. **Absent store terminates lifecycle setup permanently.**
   - When `session_start`, `session_switch`, or `/tillr-status on` calls `startPolling(ctx)`, the early guard `if (!checkExists(storePath))` clears `latestPayload`, calls `publishSnapshot(ctx)` and `renderWidget(ctx)`, and returns before installing any timer.
   - If `.tillr/state.db` is created later during the same UI session (for example by `tillr init` or `tillr-drain`), nothing ever re-checks `storePath` until a new session event or manual `/tillr-status` command runs.
2. **Mid-session store disappearance keeps polling and spams absent snapshots.**
   - When a store exists at `session_start` and is later removed or reset, `refresh()` already avoids spawning `tillr-view`, but `timer` keeps firing every `POLL_INTERVAL_MS` (`3_000` ms) and invokes `publishSnapshot(ctx)` on every tick even though `latestPayload` is already `null`.
3. **Session switching, disabling, and pending manual commands leak stale widget/timer/UI state.**
   - `startPolling(ctx)` does not check `if (!enabled)` before installing `timer`, so switching sessions after `/tillr-status off` installs an idle interval timer.
   - Switching from UI session A (with `widgetMounted === true`) to headless session B (`!ctx.hasUI`) or another UI session B (`prevCtx !== ctx`) does not unmount `prevCtx`'s widget; when session B later renders, `renderWidget(ctxB)` hits `if (widgetMounted && widgetTui?.requestRender)` and requests a render on session A's `widgetTui` instead of mounting on `ctxB`.
   - `inFlight` is a single shared boolean across generations: if session A has a `fetchStatusline` call in flight when `session_switch` moves to session B, session B's initial `refresh(ctxB, true)` returns immediately because `inFlight` is `true`, and `/tillr-status off` does not increment `generation` or re-check `!enabled` after `await fetch(...)`, allowing a returning fetch to publish a stale payload while disabled.
   - In the `/tillr-status` command handler, the continuation after `await refresh(ctx, true)` unconditionally reads shared `latestPayload` and calls `ctx.ui.notify(...)` without verifying that `ctx` is still the current active session, so a session switch, `/tillr-status off`, or `session_shutdown` while a manual refresh is pending can still notify the old UI with the new session's payload text or an unavailable message.
4. **Auxiliary capture-script defect is outside this repository.**
   - Running `rg -n 'report-tillr-footer-bug' .` at repository root on `c2a30b8eb8d91d3222e8be682e94d86eb16a42d1` returned zero matches; `scripts/report-tillr-footer-bug.mjs` does not exist in this tree.

---

## 2. Three-mode lifecycle and bounded existence probe (`D-AFD1`)

### 2.1 Pure decision helpers

Keep scheduling and mode selection pure and side-effect-free before the effectful shell mutates timers or UI state:

1. **Mode selector (`decideSessionMode`):**
   - Inputs: `{ disposed: boolean; enabled: boolean; hasUI: boolean; storeExists: boolean }`.
   - Output: `"inactive" | "discovering" | "polling"`.
   - Rules:
     - If `disposed || !enabled || !hasUI` -> `"inactive"`.
     - Else if `storeExists` -> `"polling"`.
     - Else -> `"discovering"`.
2. **Bounded discovery delay (`nextDiscoveryDelayMs`):**
   - Exported defaults with explicit units:
     - `DISCOVERY_INITIAL_INTERVAL_MS = 3_000` (3 seconds — matches `POLL_INTERVAL_MS` so freshly initialized stores appear promptly).
     - `DISCOVERY_MAX_INTERVAL_MS = 15_000` (15 seconds — caps steady-state absent-store checks to 4 `stat(2)` calls per minute while keeping newly initialized sessions responsive).
   - Inputs: `(absentProbes: number, initialMs: number, maxMs: number)`.
   - Normalization for degenerate inputs:
     - `safeInitial = Number.isFinite(initialMs) && initialMs > 0 ? Math.max(1, Math.floor(initialMs)) : DISCOVERY_INITIAL_INTERVAL_MS`.
     - `safeMax = Number.isFinite(maxMs) && maxMs > 0 ? Math.max(safeInitial, Math.floor(maxMs)) : Math.max(safeInitial, DISCOVERY_MAX_INTERVAL_MS)`.
     - `safeCount = Number.isFinite(absentProbes) && absentProbes > 0 ? Math.min(Math.floor(absentProbes), 16) : 0` (saturating exponent prevents floating-point overflow in arbitrarily long sessions).
   - Formula: `Math.min(safeMax, safeInitial * (2 ** safeCount))`.
   - Default progression: `3_000 ms -> 6_000 ms -> 12_000 ms -> 15_000 ms -> 15_000 ms ...`.

### 2.2 Why a bounded existence probe beats `fs.watch`

The request permits either a lightweight bounded existence probe or a directory watcher. This design chooses a **bounded existence probe over the existing `checkExists(storePath)` seam** (defaulting to `existsSync`, wrapped so any unexpected throw returns `false`) scheduled via one unref'd `setTimeout` (`discoveryTimer`) at a time:

- **No two-stage directory-creation race:** When a Pi session starts before `tillr` is initialized, `<cwd>/.tillr` itself does not exist yet (`ENOENT`). `fs.watch` would have to watch `<cwd>`, triggering callbacks on every unrelated file edit, build output, or Git lock in the project root, and then chain a second watcher on `<cwd>/.tillr` once created without missing an atomic `state.db` creation in between.
- **No OS watcher exhaustion or platform drift:** Zero inotify / kqueue descriptors (cannot trip `EMFILE` or `fs.inotify.max_user_watches` when many Pi sessions stay open), and identical behavior on Linux, macOS, and network filesystems.
- **Zero subprocesses and zero direct SQLite reads:** `checkExists(storePath)` performs only a metadata existence check (`stat(2)`), never opens `.tillr/state.db` bytes, never references SQLite, and never calls `fetchStatusline` / `execFile("tillr-view", ...)` while `checkExists(storePath)` is `false`.
- **Deterministic testability without new mocks:** Reuses `deps.checkExists`, adding only optional `discoveryIntervalMs?: number` and `discoveryMaxIntervalMs?: number` to `RegisterTillrStatusDeps`.

---

## 3. Quiet transitions, concurrency, and lifecycle isolation (`D-AFD2`)

### 3.1 One-writer ownership and timer invariants

The closure inside `registerTillrStatus` is the **sole writer** of all runtime state (`mode`, `generation`, `inFlightGen`, `absentProbes`, `discoveryTimer`, `pollTimer`, `tickTimer`, `lastCtx`, `widgetMounted`, `latestPayload`, `latestSnapshot`). All timer starts and stops route through dedicated transition helpers (`stopAllTimers`, `enterInactive`, `enterDiscovering`, `enterPolling`):

- **Mutual exclusion invariant:** At every point in time, at most ONE of `{discoveryTimer, pollTimer}` is non-null.
- **Timer handle-ownership invariant:** Every timer callback (`discoveryTimer`, `pollTimer`, `tickTimer`) captures both `const gen = generation` and its own timer handle `handle` when scheduled, and verifies ownership (`currentTimer === handle && gen === generation`) before touching that handle or any closure state. A stale callback must leave current-session timer handles and state completely untouched so a late callback from a prior session can never clear or cancel a replacement timer installed after a session switch or mode transition.
- **Inactive silence invariant:** Whenever `mode === "inactive"` (child worker via `TILLR_RUN_ID` or `PI_SUBAGENT_CHILD`, headless `!ctx.hasUI`, disabled `/tillr-status off`, or `session_shutdown`), all three timers (`discoveryTimer`, `pollTimer`, `tickTimer`) are `null` and zero probes or subprocesses run.
- **Non-blocking process exit invariant:** Every `discoveryTimer`, `pollTimer`, and `tickTimer` calls `.unref?.()` immediately upon creation so an extension timer can never prevent Node/Pi from exiting.
- **Lazy global timer lookup:** Schedule timers through `setTimeout` / `clearTimeout` / `setInterval` / `clearInterval` directly at call time (never binding `globalThis.setTimeout` at module load) so both real timers and `node:test` fake timers (`t.mock.timers`) work seamlessly.

### 3.2 Transition table and quietness rules

| Trigger | Guard / Condition | Action & Next Mode |
| :--- | :--- | :--- |
| `session_start` / `session_switch` | Any `ctx` | `stopAllTimers()`, `generation++`, `disposed = false`, reset `latestPayload = null`, `lastSuccessAtMs = undefined`, `consecutiveFailures = 0`, `nextAllowedPollAtMs = 0`, `lastPollError = undefined`, `absentProbes = 0`. If `prevCtx && prevCtx !== ctx`, `unmountWidget(prevCtx)`. Set `lastCtx = ctx`. Then apply `decideSessionMode`: <br>- `"inactive"` (`!ctx.hasUI` or `!enabled`): stay `inactive` (if `ctx.hasUI && !enabled`, unmount widget and publish disabled snapshot; if `!ctx.hasUI`, stay completely quiet). <br>- `"discovering"` (`!safeCheckExists(storePath)`): unmount if mounted, publish **one** absent snapshot (`payload: null`), schedule `discoveryTimer` for `nextDiscoveryDelayMs(0, ...)`. <br>- `"polling"` (`safeCheckExists(storePath)`): install `pollTimer` (`intervalMs`) and trigger immediate `refresh(ctx, true)`. |
| `discoveryTimer` fires | `discoveryTimer !== handle \|\| gen !== generation` (stale callback) | Return immediately **without** touching `discoveryTimer`, calling `clearTimeout`, or mutating any current-session state. |
| `discoveryTimer` fires | `discoveryTimer === handle && gen === generation`, and `disposed \|\| !enabled \|\| !lastCtx \|\| !lastCtx.hasUI` | Callback owns its fired one-shot handle: set `discoveryTimer = null` and return quietly without probing or rescheduling. |
| `discoveryTimer` fires | `discoveryTimer === handle && gen === generation`, active UI session, `safeCheckExists(storePath) === false` | Release own fired handle (`discoveryTimer = null`), increment `absentProbes`, reschedule `discoveryTimer` for `nextDiscoveryDelayMs(absentProbes, ...)`. **Quiet:** zero `fetchStatusline`, zero `publishSnapshot`, zero `setWidget`, zero notifications. |
| `discoveryTimer` fires | `discoveryTimer === handle && gen === generation`, active UI session, `safeCheckExists(storePath) === true` | Release own fired handle (`discoveryTimer = null`), transition `discovering -> polling`: reset `absentProbes = 0`, `nextAllowedPollAtMs = 0`, `consecutiveFailures = 0`, `lastPollError = undefined`, install `pollTimer` (`intervalMs`), and run immediate `refresh(lastCtx, true)`. |
| `pollTimer` fires | `pollTimer !== handle \|\| gen !== generation \|\| disposed \|\| !enabled \|\| !lastCtx \|\| !lastCtx.hasUI` | Return immediately without touching `pollTimer` or mutating state. Otherwise call `void refresh(lastCtx).catch(() => {})`. |
| `refresh(ctx, force)` during `polling` | `safeCheckExists(storePath) === false` | Checked **before** failure-backoff suppression so a deleted store unmounts promptly. Never spawn `tillr-view`. Clear `latestPayload`, `lastSuccessAtMs`, failure/backoff state; unmount widget; publish **one** absent snapshot; transition `polling -> discovering` (`stopAllTimers()`, `absentProbes = 0`, schedule `discoveryTimer`). |
| `refresh(ctx, force)` (e.g. via `host.refresh()`) during `discovering` | `safeCheckExists(storePath) === true` | Promote `discovering -> polling` (clear `discoveryTimer`, reset `absentProbes = 0`, install `pollTimer` if absent) and proceed with fetch, snapshot publication, and widget mount. |
| `/tillr-status off` | Any | `enabled = false`, `generation++`, `stopAllTimers()`, `mode = "inactive"`, `publishSnapshot(ctx)`, `renderWidget(ctx)` (unmounts); if `ctx.hasUI`, notify `"tillr status widget hidden"`. |
| `/tillr-status on` | Any | `enabled = true`, `nextAllowedPollAtMs = 0`, invoke `startPolling(ctx)` (enters `polling` if store exists, `discovering` if absent, or `inactive` if headless); if `ctx.hasUI`, notify `"tillr status widget enabled"`. |
| `/tillr-status refresh` (or bare `/tillr-status`) | Any | If `disposed \|\| !ctx.hasUI`, return quietly. If `lastCtx && lastCtx !== ctx`, `unmountWidget(lastCtx)`. Set `enabled = true`, `nextAllowedPollAtMs = 0`, `lastCtx = ctx`; synchronize lifecycle mode with `safeCheckExists(storePath)` (`polling` if present, `discovering` if absent, without duplicating timers). Capture `const cmdGen = generation`, then `await refresh(ctx, true)`. **Post-`await` current-session guard:** if `disposed \|\| !enabled \|\| cmdGen !== generation \|\| lastCtx !== ctx \|\| !ctx.hasUI`, return without notifying. Otherwise notify `latestPayload ? latestPayload.text : "tillr status unavailable"`. |
| `/tillr-status inspect` | Any | Capture `const cmdGen = generation`. If `!latestSnapshot`, `await refresh(ctx, true)` and re-check `disposed \|\| cmdGen !== generation \|\| (lastCtx !== null && lastCtx !== ctx) \|\| !ctx.hasUI` before opening inspector or notifying. After `await host.openInspector(inspectArgs)`, re-check the same current-session guard before calling `ctx.ui.notify("no tillr inspector hook registered", "info")`. |
| `session_shutdown` | Any | `disposed = true`, `generation++`, `stopAllTimers()`, `mode = "inactive"`, clear `latestPayload`, `latestSnapshot`, `listeners`, `footerHooks`, `inspectorHooks`, remove host from `hostTarget`, unmount widget on `prevCtx`, set `lastCtx = null`. |

### 3.3 Generation-scoped concurrency (`inFlightGen`) and post-`await` command guards

Replace the boolean `inFlight` with `inFlightGen: number | null`:

- At entry to `refresh(ctx, force)`: if `disposed || !enabled || !ctx.hasUI || inFlightGen === generation`, return.
- Capture `const gen = generation;` and set `inFlightGen = gen;` immediately before `await fetch(storePath, ctx.cwd)`.
- After `await fetch(...)`: if `disposed || !enabled || gen !== generation || lastCtx !== ctx || !ctx.hasUI`, discard the result completely (no state mutation, no snapshot publication, no widget render).
- In `finally`: `if (inFlightGen === gen) inFlightGen = null;`.
- **Outer continuation guard on async `/tillr-status` commands:** Because `refresh`'s inner generation guard only discards `fetch`'s return value and does not stop callers after `await refresh(ctx, true)`, `/tillr-status refresh` (and bare `/tillr-status`) must capture `const cmdGen = generation` before awaiting and verify `!disposed && enabled && cmdGen === generation && lastCtx === ctx && ctx.hasUI` after `await refresh(ctx, true)` before reading `latestPayload` or calling `ctx.ui.notify(...)`.

This guarantees:
1. At most one `tillr-view` subprocess is ever in flight for the current session generation.
2. Switching from session A (`gen = 1`, fetch in flight) to session B (`gen = 2`) lets session B fetch immediately without waiting for session A, while session A's late resolution is discarded without clobbering `inFlightGen` or publishing session A's payload into session B.
3. Disabling via `/tillr-status off` (which increments `generation`) or shutting down (`session_shutdown`) prevents any in-flight fetch from publishing stale data after the transition.
4. A pending `/tillr-status refresh` (or bare `/tillr-status`) interrupted by `session_switch`, `session_shutdown`, or `/tillr-status off` exits silently after `await refresh(ctx, true)` and never notifies the superseded or torn-down `ctx` with another session's payload or `"tillr status unavailable"`.

### 3.4 Failure paths and external contract preservation

- **`checkExists` throws:** `safeCheckExists` catches errors and returns `false`, keeping the probe bounded and preventing unhandled timer exceptions.
- **`tillr-view` missing (`ENOENT`) or failing after store appears:** Existing `FAILURE_BACKOFF_CAP_MS` (`30_000` ms) and `SLOW_PROBE_MAX_FAILURES` / `SLOW_PROBE_MAX_AGE_MS` backoff behavior inside `refresh()` remains unchanged; if the store is subsequently deleted while in backoff, the pre-backoff `safeCheckExists` check transitions cleanly back to `discovering`.
- **Preserved external contracts:** Keep exported `fetchStatusline`, `formatStatuslineWidget` (consumed by external `agy-tillr-status.mjs`), `TILLR_PI_STATUS_HOST_SYMBOL`, `getTillrPiStatusHost`, `TillrPiStatusHost` v1 methods, `WIDGET_KEY`, and all existing `RegisterTillrStatusDeps` fields unchanged.
- **Forbidden behavior:** Never reference SQLite (even in comments — enforced by `tests/tillr-status.test.mjs`), never call `readFile`/`readFileSync`, never spawn `tillr-view` when `checkExists(storePath)` is `false`, never leave a timer running when disabled/headless/shut down, never clear a replacement session's timer handle from a stale callback, never notify a superseded/shut-down session after an `await`, and never emit periodic `publishSnapshot` notifications while a store remains absent.

---

## 4. Verification contract (`D-AFD3`)

All new and changed behaviors are verified deterministically in [`tests/tillr-status.test.mjs`](../../tests/tillr-status.test.mjs) via `node --test tests/tillr-status.test.mjs` in the same build commit:

1. **Pure decision unit tests:**
   - `decideSessionMode` across all boolean combinations (`disposed`, `enabled`, `hasUI`, `storeExists`).
   - `nextDiscoveryDelayMs` progression (`3_000 -> 6_000 -> 12_000 -> 15_000 -> 15_000`), custom bounds, `maxMs < initialMs` clamping, large probe counts (no overflow), and non-positive/NaN inputs.
2. **Same-session absent-to-present discovery:**
   - Start with `session_start` while `checkExists` returns `false`.
   - Advance through multiple discovery probes while still absent: assert `fetches === 0`, widget never mounted, and downstream `host.subscribe` receives only the single initial absent snapshot (no duplicate absent-snapshot spam).
   - Flip `checkExists` to `true` without calling `session_start`, `session_switch`, or `/tillr-status`: assert the next discovery probe immediately triggers `fetchStatusline`, mounts the widget, publishes the live snapshot, and continues normal `polling` ticks afterward.
3. **Present-to-absent-to-present recovery:**
   - Store starts present and mounts widget -> store disappears (`checkExists` flips `false`) -> next poll unmounts widget, publishes one absent snapshot, does not spawn `tillr-view`, and stays quiet across further absent probes -> store reappears -> discovery automatically resumes polling and remounts the widget.
4. **Disable (`/tillr-status off`), re-enable (`on` / `refresh`), and pending manual-refresh isolation:**
   - `/tillr-status off` while `discovering` cancels the discovery timer so a later store appearance produces zero existence probes, zero fetches, and zero widget mounts.
   - `/tillr-status off` while a fetch is in flight discards the late fetch result (no stale snapshot published).
   - `/tillr-status on` while store is absent re-enters `discovering` and discovers the store when it later appears; `/tillr-status refresh` transitions cleanly without leaking duplicate timers.
   - **Pending manual refresh interrupted by switch, shutdown, or disable:** Invoke `/tillr-status refresh` (or bare `/tillr-status`) against a deferred `fetchStatusline` promise, then before it resolves:
     - trigger `session_switch` to session B (allowing session B to populate `latestPayload`), then resolve session A's fetch -> assert session A's `ctxA.notifications` remains empty (neither session B's text nor `"tillr status unavailable"` is sent to `ctxA`);
     - trigger `session_shutdown` while session A's manual refresh is pending, then resolve the fetch -> assert `ctxA.notifications` remains empty;
     - trigger `/tillr-status off` while session A's manual refresh is pending, then resolve the fetch -> assert no post-`off` refresh notification is sent to `ctxA`.
5. **Shutdown (`session_shutdown`) isolation:**
   - `session_shutdown` while `discovering` stops all timers so subsequent store appearance produces zero probes, zero fetches, and zero widget/subscriber calls.
6. **Session-switch (`session_switch`) and stale-callback handle-ownership isolation:**
   - Switching from absent session A to absent session B cancels A's discovery; A's store later appearing does not trigger fetches or publish A's path, while B's store appearing publishes and mounts strictly on B.
   - **Stale discovery callback handle ownership:** Exercise a late-firing session A discovery callback after `session_switch` has already installed session B's replacement `discoveryTimer` (e.g., via a test `setTimeout` wrapper that replays A's stale callback after B schedules its handle) -> assert session B's `discoveryTimer` handle is not cleared or cancelled, session B still discovers its store or cancels cleanly on `session_shutdown` / `/tillr-status off` with zero leaked timers.
   - Switching from active session A (with mounted widget and an in-flight fetch) to session B unmounts A, does not drop B's initial fetch, and discards A's late response.
   - Switching from UI session A to headless session B (`hasUI: false`) unmounts A and installs zero timers (neither discovery nor polling).
7. **Unchanged invariants:** Existing static SQLite-free guard, child-worker inertness, missing-binary graceful degradation, hook composition, live 1s ticking, and `fetchStatusline` / `formatStatuslineWidget` export tests stay green.

---

## 5. What done looks like, scope fence, and rollout boundary (`D-AFD4`)

### 5.1 Observable done state (source change)

- Opening a Pi UI session in a directory with no `.tillr/state.db` keeps the footer absent, spawns zero `tillr-view` processes, and emits no repeated snapshots.
- Initializing `.tillr/state.db` in that directory during the same UI session causes the footer widget to appear automatically within one bounded discovery interval (3–15 seconds) without restarting Pi, switching sessions, or running `/tillr-status`.
- Running `/tillr-status off`, running headless (`!ctx.hasUI`), switching sessions, or shutting down leaves zero active timers, never loses replacement timer handles to stale callbacks, and never publishes stale-session payloads or notifications.
- `node --test tests/tillr-status.test.mjs` passes with all existing and new deterministic regression cases green.

### 5.2 Explicit scope fence (non-goals)

- **Touch only:** [`yolo-packs/tillr/files/extensions/tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts) and [`tests/tillr-status.test.mjs`](../../tests/tillr-status.test.mjs).
- **Do not widen into occupancy/accounting display:** Lane occupancy, examining-gate accounting, and `tillr-view` payload semantics are owned separately by [`examining-gate-lane-occupancy.md`](./examining-gate-lane-occupancy.md) and related requests `item-request-4b46912f16` and `item-request-c0a983ba9d`. Do not modify `tools/tillr-view` or `formatStatuslineWidget` lane-accounting display in this work.

### 5.3 Out-of-repo capture-script follow-up and pack rollout boundary

- **Auxiliary capture script is not in this repository:** `scripts/report-tillr-footer-bug.mjs` is absent at `c2a30b8eb8d91d3222e8be682e94d86eb16a42d1` (verified by `rg -n 'report-tillr-footer-bug' .` at repository root returning zero matches). The deployed capture script reported in Flapboard `TILLR-483` (summarizing `parsedPayload.loop` and `parsedPayload.active` without unwrapping the record envelope's `payload` field) lives outside this repository:

  ```text
  /home/agent/.pi/agent/scripts/report-tillr-footer-bug.mjs
  ```

  Do not invent a tracked script path in this repository and do not claim that parsing defect fixed by landing `tillr-status.ts`; record it explicitly as an ownership/rollout follow-up when reporting the footer fix upstream.
- **Source landing vs. pack deployment and consumer verification:** [`yolo-packs/tillr/files/extensions/tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts) is packaged into `.pi/agent/extensions/tillr-status.ts` by [`yolo-packs/tillr/pack.json`](../../yolo-packs/tillr/pack.json). Landing source on `main` does **not** update an already loaded Pi extension. Report the landed source revision separately from pack deployment and a fresh consumer-session absent-to-present verification, and do not close Flapboard `TILLR-483` on source landing alone.

---

## 6. Decision Ledger

All `D-AFD*` rows below are **designer's decisions** made in answer to a filed consumer request (`TILLR-483`), not owner rulings; the owner may overturn any of them.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-AFD1"></a>`D-AFD1` | **Designer decision (from a filed request); owner may overturn.** Split `tillr-status.ts` lifecycle into three explicit modes (`inactive`, `discovering`, `polling`) driven by pure `decideSessionMode` and `nextDiscoveryDelayMs`, using a bounded exponential-backoff `checkExists` probe (`DISCOVERY_INITIAL_INTERVAL_MS = 3_000` ms, `DISCOVERY_MAX_INTERVAL_MS = 15_000` ms, progression `3s -> 6s -> 12s -> 15s`, unref'd `setTimeout`, optional additive `discoveryIntervalMs`/`discoveryMaxIntervalMs` on `RegisterTillrStatusDeps`) instead of `fs.watch` directory watchers. Never spawn `tillr-view` while absent and never touch SQLite directly. | 2026-12-23, designer, from a filed request | [Section 2](#2-three-mode-lifecycle-and-bounded-existence-probe-d-afd1) | - |
| <a id="D-AFD2"></a>`D-AFD2` | **Designer decision (from a filed request); owner may overturn.** Enforce single-writer lifecycle transitions with mutual exclusion between `discoveryTimer` and `pollTimer` (all timers `null` in `inactive`), handle-owned timer callbacks (every timer callback verifies `currentTimer === handle && gen === generation` before touching its handle or closure state so a stale callback never clears or loses a replacement session's timer handle), quiet absent-store probing (publish at most one absent snapshot on entry, zero notifications/renders/spawns on repeat absent probes), automatic `discovering -> polling` promotion (including via `host.refresh()`) and `polling -> discovering` demotion when a store disappears mid-session (checked before failure backoff), generation-scoped `inFlightGen` fetch isolation (with `!enabled`, `lastCtx === ctx`, and `ctx.hasUI` re-checks after `await` and `generation++` on `/tillr-status off`), post-`await` current-session guards on `/tillr-status refresh` (and bare `/tillr-status` / `inspect`) so a switch, shutdown, or disable during a pending command never notifies the old UI, and `prevCtx` widget unmounting on `session_switch` across UI/headless sessions. Preserve all existing exports (`fetchStatusline`, `formatStatuslineWidget`, `TillrPiStatusHost` v1). | 2026-12-23, designer, from a filed request | [Section 3](#3-quiet-transitions-concurrency-and-lifecycle-isolation-d-afd2) | - |
| <a id="D-AFD3"></a>`D-AFD3` | **Designer decision (from a filed request); owner may overturn.** Verify the build in the same commit with deterministic regression tests in [`tests/tillr-status.test.mjs`](../../tests/tillr-status.test.mjs) (`node --test tests/tillr-status.test.mjs`) covering pure helpers, absent-to-present discovery without extra session events or commands, present-to-absent-to-present recovery, `/tillr-status off`/`on`/`refresh`, pending manual refresh interrupted by `session_switch`/`session_shutdown`/`/tillr-status off`, `session_shutdown`, `session_switch` stale-session discovery cancellation, stale discovery callback handle-ownership isolation, in-flight fetch isolation, and headless sessions. | 2026-12-23, designer, from a filed request | [Section 4](#4-verification-contract-d-afd3) | - |
| <a id="D-AFD4"></a>`D-AFD4` | **Designer decision (from a filed request); owner may overturn.** Keep edits strictly fenced to `yolo-packs/tillr/files/extensions/tillr-status.ts` and `tests/tillr-status.test.mjs` (no widening into `tools/tillr-view` or occupancy/accounting display owned by [`examining-gate-lane-occupancy.md`](./examining-gate-lane-occupancy.md) / `item-request-4b46912f16` / `item-request-c0a983ba9d`), do not invent a tracked `scripts/report-tillr-footer-bug.mjs` or claim the external deployed capture-script bug fixed, and report source landing separately from pack deployment and fresh consumer-session verification before closing `TILLR-483`. | 2026-12-23, designer, from a filed request | [Section 5](#5-what-done-looks-like-scope-fence-and-rollout-boundary-d-afd4) | - |
