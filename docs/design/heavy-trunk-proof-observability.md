---
title: "Heavy trunk proof observability: Observatory live panel, scrolling log viewer, cross-agent footer, Pi popup, and Time-to-Fix-Red metrics"
status: draft
stage: DESIGN
owner: mschulkind
created: 2026-12-22
updated: 2026-12-25
next: "Owner settles OQ-HPO1, OQ-HPO2, and OQ-HPO3; then the design seat cuts the five slices into build items"
depends_on:
  - docs/design/observatory-control-room.md
  - docs/design/constant-time-critical-paths.md
  - docs/design/tiered-storage-and-event-compaction.md
  - docs/design/examining-gate-lane-occupancy.md
  - docs/design/trunk-repair-on-moving-trunk.md
  - docs/design/drain-efficiency-metrics.md
  - docs/design/cgroup-aimd-and-efficiency-telemetry.md
---

# Heavy trunk proof observability: Observatory live panel, scrolling log viewer, cross-agent footer, Pi popup, and Time-to-Fix-Red metrics

> **In short.** Give operators and coding agents real-time, check-level visibility into running, queued, and superseded heavy trunk proofs across Observatory, the cross-agent `tillr-view statusline` footer, and a Pi TUI overlay—backed by a bounded read-only API, a safe byte-cursor log-tail endpoint feeding a pre-built ANSI log viewer, and load-invariant Time-to-Fix-Red (`TTFR`) plus red-trunk drag metrics inside `tillr-view efficiency`.

**Why it matters.** Heavy trunk proofs regularly run for tens of minutes across many declared checks, yet today an operator sees only `proof running 23m` in footers and three summary lines on `/trunk` with no per-check live table, no trigger reason, no queued or superseded proof visibility, and no clickable log viewer. Worse, `tillr` records no episode-level Time-to-Fix-Red (`TTFR`) or red-trunk hold drag, so operators cannot prove whether heavy-proof blocking or decoupled rolling policy helps or hurts net `landings/hr` and recovery speed.

**The shape.** Five additive slices grounded in the current tree (`20376062`):

- **Producer metadata:** small extensions in `tools/tillr-drain` (`trigger_reason`, `proof_id`, `planned_checks`, `heavy_policy_mode`, and a liveness-checked `heavy-queued.json` intent file).
- **Bounded read API and log tail:** a constant-time read projection (`GET /api/v1/trunk/heavy-proofs`, `tillr-view heavy-proof --json`) and symlink-safe byte-cursor log-tail reader (`GET /api/v1/trunk/heavy-proofs/{proof_id}/checks/{check_id}/log`, `tillr-view heavy-proof log`).
- **Observatory live panel:** a **Heavy Trunk Proof** panel on `/trunk` with a pre-built virtualized ANSI log viewer.
- **Cross-agent footer and Pi popup:** richer `tillr-view statusline` check-progress formatting (`proof 42d4a1d0 11/18 23m`, `(N red)` badge) plus a Pi TUI popup overlay via `ctx.ui.custom(..., { overlay: true })`.
- **`TTFR` and red-trunk drag metrics:** wall and load-invariant `jail_cpu_sec` `TTFR` plus disjoint red-trunk drag and policy-regime comparisons added to the landed `tillr-view efficiency` engine. An episode counts as repaired by code only when a record ties a landing to each check that failed.

**Origin.** Saved idea [`item-idea-31c93e33e1`](../ideas/item-idea-31c93e33e1.txt) (2026-12-22). It asks to be coordinated with `item-idea-74e870c15d`, now designed in [Cgroup-scoped AIMD and efficiency telemetry](./cgroup-aimd-and-efficiency-telemetry.md), and `item-request-dbf0fd90cc`, which that design treats as [Drain efficiency metrics](./drain-efficiency-metrics.md).

**Needs your ruling:** Three open owner questions—[`OQ-HPO1`](#OQ-HPO1) (the Pi popup slash-command name and namespace), [`OQ-HPO2`](#OQ-HPO2) (how headline `TTFR` separates verified code repair from quarantines, reruns, and overlapping red checks), and [`OQ-HPO3`](#OQ-HPO3) (the evidence standard for blocking-vs-rolling policy comparisons: descriptive observational summaries only versus a controlled comparison before claiming a policy helped or hurt). Every other mechanism below (`D-HPO1` through `D-HPO8`) is a **designer decision that the owner may overturn**.

---

## 1. Ground Truth on `20376062` and Gaps to Close

First inspected on 2026-12-22 and checked again on `20376062` on 2026-12-25. The building blocks for heavy-proof execution already exist, while six concrete observability gaps block real-time and backward-looking insight:

1. **No trigger provenance, check manifest, or durable queued-proof record.** `HeavyProgressFact` in [`tools/tillr-drain/heavyrun/heavy_progress_events.go`](../../tools/tillr-drain/heavyrun/heavy_progress_events.go) emits `tip_sha`, `phase` (`started`, `progress`, `ended`), `check_id`, `outcome`, `failing_checks`, `failure_summary`, `fixer_id`, `cancel_reason`, `cpu_time_ms`, `cpu_source`, `total_cpu_ms`, and `trunk_sha`. Searching `tools/tillr-drain/heavyrun/` (`rg -n "trigger|reason" tools/tillr-drain/heavyrun/`) shows only `cancel_reason` on cancelled endings—no field explains *why* a proof started (`post_land_batch`, `fixer_verification`, `fault_retry`, `deferred_repair`, `startup_attach`, `manual`), nor does `started` record the ordered list of planned checks or the effective policy mode (`decoupleHeavyFailures` in [`heavycadence_bridge.go`](../../tools/tillr-drain/drain/heavycadence_bridge.go)). Meanwhile, `Loop.startHeavy` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) coalesces pending tips inside in-memory `l.heavyState.Wanted`, invisible to any read-only `tillr-view` process.
2. **No heavy-proof detail or log-tail HTTP/CLI face.** Inspecting `server.routes` in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) (`rg -n "/api/v1/" tools/tillr-view/serve.go`) confirms zero routes for trunk heavy-proof detail or heavy-check log tailing; existing transcript and artifact routes are scoped strictly to lane runs (`/api/v1/runs/{id}/...`). Per-check heavy logs already live on disk under `<lane-root>/.rolling/logs/<commit>/` (named `00-<sanitized-check-id>.log` and `00-<sanitized-check-id>.attempt-*.log` by `StartHeavyCheckLogProgressWatcher` in `heavy_progress_events.go`, or resolved via `HeavyCheck.LogRef`/`LogPath`/`heavyLog`), and atomic state files live under `<git-common-dir>/tillr-gate/` (`heavy-running.json`, `heavy-attempt.face.json`, `heavy.json`, `heavy-progress.json`, `check-watermarks.json`, `heavy.timing.jsonl`).
3. **Thin `/trunk` banner with no per-check read and no log viewer.** `projectControlRoomTrunkSQL` in [`tools/tillr-view/control_room.go`](../../tools/tillr-view/control_room.go) no longer scans the whole event history. It reads the one-row `heavy_proof_summary` table through [`heavy_summary.go`](../../tools/tillr-view/heavy_summary.go), and falls back to the newest 200 `drain.heavy-progress` rows when that table is missing or stale. The row holds the running tip and its start, the last ended tip, the last fixer and recent durations, but no checks, trigger or queued tip, and [`TrunkView.tsx`](../../tools/tillr-view/web/src/components/TrunkView.tsx) renders only `heavy_proof_sha`, elapsed vs. median, failing check names, and one active fixer link. Inspecting [`tools/tillr-view/web/package.json`](../../tools/tillr-view/web/package.json) shows React `^19.0.0`, Vite `^7.0.0`, TanStack Query `5.108.7`, `recharts`, `react-markdown`, and `@xyflow/react`, with **no virtualized log viewer or browser ANSI renderer declared**.
4. **Terse footer segment and unused Pi inspector seam.** `readStatuslineTrunk` and `formatStatuslineText` in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go) emit only `proof running <age>`, with `{tip_sha, since_ms, outcome}` in `trunk.current_run`. In [`yolo-packs/tillr/files/extensions/tillr-status.ts`](../../yolo-packs/tillr/files/extensions/tillr-status.ts), the below-editor widget shells out exclusively to `tillr-view statusline --store <cwd>/.tillr/state.db --json` and already exposes `TillrPiStatusHost` (`registerInspectorHook`, `/tillr-status inspect`), but searching `yolo-packs/tillr/` (`rg -n "ui\.custom|overlay" yolo-packs/tillr/files/extensions/`) confirms **no interactive overlay/dialog exists yet**.
5. **No `TTFR` or red-trunk drag accounting.** The efficiency engine has landed ([`efficiency.go`](../../tools/tillr-view/efficiency.go) and [`efficiency_cli.go`](../../tools/tillr-view/efficiency_cli.go), with `--window`, `--since`, `--until` and `--bucket`), but it reports no red-trunk episodes, no jail CPU during them, no `trunk-already-red` hold time or CPU, and no blocking-vs-rolling comparison. Neither do `control_room.go` and `control_room_metrics.go`. Its HTTP route and Observatory card are still owed as tasks `ef2` and `ef3` of the [efficiency plan](./drain-efficiency-metrics-plan.md).
6. **Links from a red check to its repair are recorded, but nothing reads them as an episode.** The drain already records which item was filed for, attached to, or matched with a failing check, and which landing an automatic revert undid. [Section 6.1](#61-red-trunk-episode-model-repair-provenance-and-ttfr-accounting-d-hpo6) lists these records. One link is missing: `FileBestEffortRepairs` in [`repairs.go`](../../tools/tillr-drain/internal/heavycadence/repairs.go) writes nothing when an unfinished `heavy-repair-*` item already covers the check.

---

## 2. Producer Metadata and Queued-Proof Contract (`D-HPO1`)

*Designer decision (2026-12-22, revised 2026-12-25; owner may overturn).* Keep all producer changes strictly additive so existing `drain.heavy-progress` readers and historical events continue working without backfill.

### 2.1 Trigger Provenance, Proof Identity, and Policy Mode

Extend `HeavyProofSpec`, `HeavyProofFace` ([`heavy_proof_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_proof_supervisor.go)), `HeavyProgressFact` ([`heavy_progress_events.go`](../../tools/tillr-drain/heavyrun/heavy_progress_events.go)), and `HeavyTimingObservation` ([`heavy_timing.go`](../../tools/tillr-drain/heavyrun/heavy_timing.go)) with:

| Field | Emitted on | Contract |
| :--- | :--- | :--- |
| `proof_id` | `started`, `progress`, `ended`, face, done, timing, and the proof's `drain.lane-cpu` record | Unique attempt identifier `<tip8>-<started_at_ms>` (correlates all checks, cancellations, and log tails for one attempt even when the same tip is re-proved after a fault). |
| `requested_tip` | `started`, spec, face | The SHA passed to `startHeavy` before `RunAttempt` resolves `trunk^{commit}`, alongside resolved `tip_sha` and `base_sha`. |
| `trigger_reason` | `started`, spec, face, timing | Closed enum: `post_land_batch`, `fixer_verification`, `fault_retry`, `deferred_repair`, `startup_attach`, `manual`. Legacy events lacking the field project truthfully as `"unknown"` (never guessed). |
| `heavy_policy_mode` | `started`, `ended`, timing | Effective mode at attempt time: `decoupled_rolling` (when `decoupleHeavyFailures` is true) or `blocking` (when false). Legacy events project as `"unknown"`. |
| `planned_checks` | `started`, face | Ordered slice of active declared check IDs scheduled for this proof, plus `reused_checks` already satisfied from `heavy-progress.json`. |
| `jail_cpu_start_usec` / `jail_cpu_end_usec` / `cgroup_id` | `started`, `ended`, done | Optional counter readings: the jail's cumulative cgroup v2 `cpu.stat` `usage_usec`, with the time it was read. They are read at the *jail accounting root*, the one cgroup directory that holds the drain and everything it starts, found by the rule in [Cgroup-scoped AIMD Section 2.1](./cgroup-aimd-and-efficiency-telemetry.md#21-architecture-jail-local-sampler-pure-controller-and-telemetry-pipeline-d-aimd1). The drain passes that path to the proof supervisor, whose own cgroup may cover only part of the jail. Absent where there is no such root (`cpu_source: "unavailable"`, never host `/proc/stat`). |
| `duration_ms`, `failure_count`, `attempt`, `reused`, `log_name` | `progress` (per check) | Per-check wall duration (when finished), integer count of `failing_units` (`nil` when unavailable), retry attempt index, cache-reuse flag, and **basename only** of the check log inside `<lane-root>/.rolling/logs/<tip_sha>/` (never an arbitrary host path). |

`StartHeavyCheckLogProgressWatcher` continues sampling at `1s` intervals on log growth so `progress` events remain bounded and low-volume; it populates `log_name` (basename) and `log_bytes` on each growth tick without ever copying log text into SQLite `events`.

**Link an existing repair item to a new failure.** When `FileBestEffortRepairs` finds an unfinished `heavy-repair-*` item for a failing check, it also appends the existing `drain.trunk-failure-linked` event (`item_id`, `red_sha`, `check_id`) instead of only skipping the filing. `red_sha` is the tip the red proof judged, not the newer trunk tip that function uses for the item text. Without that row, a repair that item later lands could not be tied to this failure, and [Section 6.1](#61-red-trunk-episode-model-repair-provenance-and-ttfr-accounting-d-hpo6) would report it as unattributed.

### 2.2 Durable Queued/Coalesced Proof Intent (`heavy-queued.json`)

Because `Loop.startHeavy` coalesces pending requests in memory (`l.heavyState.Wanted`), `tillr-drain` atomically writes `<git-common-dir>/tillr-gate/heavy-queued.json` whenever a requested tip is queued behind an active proof (or held by an exclusive item / pending restart) and removes it when the proof dequeues or the loop exits:

```json
{
  "requested_tip": "80f721ea...",
  "trigger_reason": "fixer_verification",
  "queued_at_ms": 1797942000000,
  "coalesced_count": 3,
  "owner_pid": 41234,
  "owner_start_ticks": 98123456
}
```

Readers validate `(owner_pid, owner_start_ticks)` with the same liveness check `HeavyProofRunning` uses on `heavy-attempt.face.json` so a crashed loop never leaves a stale "queued proof" indicator.

---

## 3. Bounded Read Projection, Log-Tail API, and CLI (`D-HPO2`)

*Designer decision (2026-12-22, revised 2026-12-25; owner may overturn).* One read-only Go package (`tools/tillr-view/internal/heavyproofview` or equivalent under `tools/tillr-view`) serves both HTTP routes and CLI faces so Observatory, `statusline`, and the Pi popup never disagree.

### 3.1 Constant-Time Proof Projection (`GET /api/v1/trunk/heavy-proofs` & `tillr-view heavy-proof --json`)

Aligned with [Constant-time critical paths](./constant-time-critical-paths.md), `tillr-view` never scans the full `drain.heavy-progress` history on hot reads. It starts from the landed `heavy_proof_summary` row and keeps the fallback in `heavy_summary.go` for a store where that row is missing or stale:

- **Refs:** reads `HEAD`, configured trunk ref, `refs/tillr/green`, `green.json` (`proved_at`), and bounded `commits_ahead_of_green` (`rev-list --count` capped or cached per ref pair).
- **Active proofs (`running[]`):** array (currently length `0` or `1` under `heavy.lock`, future-proof for parallel proofs). Combines flock-verified `heavy-running.json` + `heavy-attempt.face.json` with a bounded backward scan of `drain.heavy-progress` events back to the active `started` event (stopping immediately at that `seq`), plus `heavy-progress.json` for reused passes and `stat()` on known check logs in `<lane-root>/.rolling/logs/<tip_sha>/` for live `log_bytes` and `last_output_at_ms`.
- **Queued proof (`queued`):** liveness-verified `heavy-queued.json` (or `null`).
- **Recent proofs (`recent[]`):** bounded last `20` ended lifecycle events (`green`, `red`, `cancelled`/superseded with `cancel_reason`, `fault`), read backward from the newest `drain.heavy-progress` event and stopped at 20 endings or a fixed number of rows, whichever comes first. A cut-off read says so with `recent_truncated: true`.
- **Per-check rows (`checks[]`):** every check in `planned_checks` (plus any observed check not in `planned_checks`) with closed status `passed | running | failed | pending | reused | unavailable | disabled`, `duration_ms`, `cpu_time_ms`, `cpu_source`, `failure_count`, `failing_units[]` (bounded), `log_available`, `log_bytes`, `last_output_at_ms`, and linked `fixer_item`.
- **Red-trunk operational context:** active `fixer-main-*` / `heavy-repair-*` items (ID, title, state, active run ID, elapsed) and currently held `trunk-already-red` items (count + bounded list of `{item_id, title, held_since_ms, waiting_on}`), so both Observatory and the Pi popup render complete recovery context in one read.
- **Control Room summary:** `GET /api/v1/control-room` embeds a compact `trunk.heavy_proof` summary (`running_count`, `queued_count`, `tip_sha`, `trigger_reason`, `passed_checks`, `failed_checks`, `running_checks`, `total_checks`, `elapsed_wall_ms`, `elapsed_jail_cpu_ms`, `cpu_provenance`) from the same bounded projection.

### 3.2 Safe Byte-Cursor Log-Tail Endpoint & CLI

- **HTTP route:** `GET /api/v1/trunk/heavy-proofs/{proof_id}/checks/{check_id}/log`
- **CLI face:** `tillr-view heavy-proof log --store <path> --proof <proof_id> --check <check_id> [--tail-bytes 65536] [--after <offset>] [--before <offset>] [--json]`
- **Cursor protocol:**
  - Initial open (`?tail_bytes=N`, default `65536`, max `1048576`): reads the last `N` bytes, snapping forward to the next newline boundary when `offset > 0` so the first line is never mid-escape-sequence.
  - Live follow (`?after=<next_offset>`): returns only newly appended bytes up to `262144` bytes per poll, plus `active: bool` (false once the check/proof ended and EOF is reached).
  - Scrollback (`?before=<offset>&limit_bytes=N`): loads earlier chunks on demand when `has_more_before == true`.
  - Truncation / rotation guard: if `file_size < after`, returns `reset: true` with fresh tail from `0` (never returns stale garbage or negative read offsets).
- **ANSI and security invariants:**
  - Preserves raw ANSI SGR (`\x1b[...m`) bytes so frontend and terminal viewers render colors faithfully; strips NUL bytes and non-SGR terminal control sequences (OSC/DCS/window-title escapes) so untrusted test output cannot inject terminal escape attacks.
  - **Strict path confinement:** resolves the proof's `tip_sha` (validated 40-char lowercase hex) and check log filename strictly from the proof record or sanitized `check_id` inside `<lane-root>/.rolling/logs/<tip_sha>/`, verifying `filepath.EvalSymlinks` stays under `<lane-root>/.rolling/logs/`. Rejects traversal, symlinks escaping `.rolling/logs/`, or unknown `proof_id`/`check_id` with HTTP `400`/`404`—never accepts a raw file path parameter.
- **WebSocket invalidation:** extend `tools/tillr-view/servews.go` and `tools/tillr-view/web/src/models/socket.ts` with a `heavy-proof` invalidation resource emitted on `drain.heavy-progress`, `drain.heavy-fault`, `drain.heavy-fault-cleared`, or mtime/inode change on `heavy-attempt.face.json` / `heavy-queued.json`. Log byte streaming stays on cursor-based `?after=` HTTP polling (`1000ms` while `active && following && !paused`, mirroring `useRunTranscriptQuery`), keeping `/api/v1/ws` strictly an invalidation channel.

---

## 4. Observatory Live Heavy-Proof Panel & Pre-Built Log Viewer (`D-HPO3`)

*Designer decision (2026-12-22; owner may overturn).*

### 4.1 Placement and Control Room Coherence

- **Primary panel on `/trunk` (`TrunkView.tsx`):** A dedicated **Live Heavy Trunk Proof** panel sits at the top of `Trunk & Releases` (`/trunk#heavy-proof`), replacing the sparse three-line proof summary while keeping hosted CI chips, disabled tests, and the landing stream immediately below.
  - **Header strip:** Running proof count badge (`1 running`, `0 running` / idle), queued proof pill (when `queued != null`, showing coalesced count and trigger reason), expandable **Recent & Superseded Proofs** selector (showing `green`, `red`, `superseded by <sha>` with `cancel_reason`), Git pointer comparison (`Target <sha>` vs `HEAD <sha>` vs `refs/tillr/green <sha>`, plus `N commits ahead of green`), start timestamp, elapsed wall time, elapsed load-invariant jail-CPU time (with explicit provenance badge or `CPU unavailable`), effective policy mode (`Decoupled rolling` vs `Blocking`), and plain-English **Trigger** badge (*Post-land batch*, *Fixer verification*, *Fault retry*, *Deferred repair*, *Startup catch-up*, *Manual*).
  - **Live per-check table:** Columns for Check, Status (`✓ Passed`, `● Running`, `✕ Failed`, `◷ Pending`, `↺ Reused`, `⚠ Unavailable`, `⊘ Disabled`), Duration, Jail/Check CPU, Failure count (with expandable failing unit selectors), Active Fixer link, and Log size / last-output age. Rows update in place as `heavy-proof` WS invalidations arrive, preserving the Control Room row-stability guarantee (focused/selected check row never jumps out from under the operator).
- **Pulse (`/`, `Home.tsx`):** Honors `D-OCR9` (single-viewport clickable summary cards with zero full tables): the Trunk card upgrades its proof line to show live `11/18` progress, red-check count badge when `> 0`, trigger label, and elapsed wall/CPU, clicking straight through to `/trunk#heavy-proof`.

### 4.2 Pre-Built Frontend Scrolling Log Viewer

Per the owner's saved intent, **do not hand-roll virtualized ANSI log scrolling**.

- **Primary component (`D-HPO3`):** Adopt **`@melloware/react-logviewer`** (actively maintained React virtualized streaming ANSI log viewer descended from Mozilla `react-lazylog` / PatternFly LogViewer) inside a dedicated `HeavyProofLogDrawer.tsx` component (`tools/tillr-view/web/src/components/`).
- **Verified fallback rule:** Because `tools/tillr-view/web/package.json` targets React `^19.0.0`, Slice 3 verifies clean `npm install` + `tsc --noEmit` + `vite build` + Vitest jsdom rendering first. If `@melloware/react-logviewer` has an unresolvable React 19 incompatibility at build time, fall back to **`@xterm/xterm` + `@xterm/addon-fit` + `@xterm/addon-search`** wrapped in a thin read-only React container (zero React-version peer coupling, native `\r` progress-bar and ANSI SGR handling).
- **Interaction contract:** Clicking any check row with `log_available: true` opens the log viewer drawer/split pane for that `(proof_id, check_id)`:
  - Streams incremental `?after=<offset>` chunks every `1000ms` while `active && !paused`.
  - Auto-follows the bottom until the user scrolls up (auto-pauses follow and surfaces a "Jump to live tail" pill).
  - Supports in-log search/highlight, line-wrap toggle, copy/download raw check log, and "Load earlier" when `has_more_before` is true.
  - Respects Observatory's global **Pause** control (freezes both WS invalidations and log-tail polling with an explicit "Paused" indicator) and cleanly unmounts timers on check switch or drawer close.
  - Honors `tools/tillr-roll/roll/web.go` (`ensureWebDist`) so production bundles build reproducibly without runtime CDN dependencies.

---

## 5. Cross-Agent Footer (`statusline`) and Pi Popup Dialog (`D-HPO4`, `D-HPO5`)

### 5.1 Cross-Agent Footer Progress (`tillr-view statusline`, `D-HPO4`)

*Designer decision (2026-12-22; owner may overturn).* Upgrade `statuslineProof` and `formatStatuslineText` in [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go) (today `proof running <age>`) using the bounded projection from [Section 3.1](#31-constant-time-proof-projection-get-apiv1trunkheavy-proofs--tillr-view-heavy-proof---json) (keeping `statusline` fast, read-only, and bounded):

- **Additive JSON fields on `trunk.current_run`:** `proof_id`, `trigger_reason`, `passed_checks` (includes `reused`), `failed_checks`, `running_checks`, `total_checks` (pointer—omitted when unknown), `queued_tip`, and `elapsed_jail_cpu_ms` (pointer—omitted when unavailable). Existing fields (`tip_sha`, `since_ms`, `outcome`) remain unchanged.
- **Text segment rendering:**
  - Active proof with known check total and zero failures: `proof 42d4a1d0 11/18 23m`
  - Active proof with failing checks already observed: `proof 42d4a1d0 11/18 (2 red) 23m` (painted red/yellow in `styleStatuslineText` so failures jump out immediately in ANSI terminals)
  - Active proof without a check manifest (legacy event): `proof 42d4a1d0 23m` (never fabricates `0/0`)
- **Cross-agent parity:** Because Pi (`tillr-status.ts`), Claude Code statusline hooks, and shell prompts all consume `tillr-view statusline`, this single upgrade delivers identical live progress across every agent and shell. `tillr-status.ts` preserves its exported `fetchStatusline`, `parseStatuslineOutput`, and `formatStatuslineWidget` contracts (per [Examining gate lane occupancy](./examining-gate-lane-occupancy.md)) while parsing the additive `trunk` fields.

### 5.2 Pi-Native TUI Popup Dialog (`D-HPO5`)

*Designer decision (2026-12-22; owner may overturn); slash command name awaits [`OQ-HPO1`](#OQ-HPO1).*

Extend `yolo-packs/tillr/files/extensions/` (co-located with `tillr-status.ts`, sharing its store-discovery and zero-direct-SQLite invariant) with an interactive Pi TUI overlay component:

- **Overlay mechanism:** Uses Pi's `ctx.ui.custom(factory, { overlay: true, ... })` API so the popup renders as a floating interactive TUI modal and closes cleanly without emitting any user/assistant messages into the conversation transcript. In headless or RPC sessions where `ctx.ui.custom` is unavailable (or when `.tillr/state.db` is absent), it notifies cleanly via `ctx.ui.notify` and exits without throwing.
- **Data transport (zero direct SQLite):** Shells out via async `execFile` exclusively to `tillr-view heavy-proof --store <path> --json` (every `2000ms` while open) and `tillr-view heavy-proof log --store <path> --proof <id> --check <id> --tail-bytes 32768` / `--after <offset>` (every `1500ms` while the selected check is active and follow mode is on), tearing down all timers and child processes on `Esc`/`q` or session shutdown.
- **Layout & keybindings:**
  1. **Header bar:** active proof count, `Target <sha>` vs `HEAD` vs `green`, trigger reason, elapsed wall & jail-CPU, queued/superseded indicator.
  2. **Check progress list (top pane):** scrollable per-check rows (`✓` passed, `●` running, `✕` failed + failure count, `◷` pending, `↺` reused) with durations; `↑`/`↓` or `j`/`k` changes selected check, `Tab` switches focus between check list and log tail.
  3. **Recovery strip (middle bar):** active `fixer-main-*` items (ID, plain title, state/elapsed) and held `trunk-already-red` count (`N held`; `h` expands/collapses the held item list).
  4. **Scrollable log tail (bottom pane):** ANSI-aware scrollable viewport of the selected check's log (`PgUp`/`PgDn`/`g`/`G` scroll, auto-pausing follow; `f` toggles follow-tail; `r` forces immediate refresh; `Esc`/`q` closes overlay).
- **Inspector host integration:** Registers as a built-in low-priority `TillrInspectorHook` on `TillrPiStatusHost` (`Symbol.for("tillr.pi-status.v1")`), so `/tillr-status inspect` opens the heavy-proof overlay by default unless a downstream extension registers a higher-priority hook.

---

## 6. Time-to-Fix-Red (`TTFR`) & Red-Trunk Impact Metrics (`D-HPO6`, `D-HPO7`, `D-HPO8`)

### 6.1 Red-Trunk Episode Model, Repair Provenance, and `TTFR` Accounting (`D-HPO6`)

*Designer decision (2026-12-22, revised 2026-12-25; owner may overturn); headline aggregation awaits [`OQ-HPO2`](#OQ-HPO2).*

A **red-trunk episode** is derived deterministically from recorded store events, landing/quarantine records, and `telemetry.db` cgroup CPU counters, keeping **proof outcome** strictly separate from **repair provenance**:

- **Episode open (`t_red`):** Opens on the first `drain.heavy-progress` `phase: "ended", outcome: "red"` event when no episode is currently open. Records `red_tip_sha`, `red_tree_sha`, `initial_failing_checks[]`, `initial_failing_units[]`, `policy_mode`, `first_check_fail_at_ms` (earliest failing check `progress` timestamp within that proof, informational), and `(jail_cpu_start_usec, cgroup_id)`.
- **Episode tracking while open:** Accumulates every distinct failing check ID (`red_check_ids[]`, `red_check_count_peak`), every failing test selector (`red_failing_units[]`), every `fixer-main-*` / `heavy-repair-*` / `revert-main-*` / `disable-main-*` item linked to or created during the episode (`fixer_items[]`), total run attempts across those items (`fixer_attempt_count`), and any check or test selector newly added to `disabled-tests.json` / Known-Red quarantine during `[t_red, t_resolve]`. Also tracks **per-check intervals** `[t_check_red, t_check_resolved]` for each individual check that fails and later clears, and the last red tip each check failed on (`last_red_tip`).
- **Episode close (`t_resolve`) — proof outcome (`resolution_outcome`):** Closes on the earliest authoritative event clearing the episode's red state:
  - `green_proof`: `drain.heavy-progress` `phase: "ended", outcome: "green"` at a trunk tip equal to or descending from `red_tip_sha` (verified against trunk history / `refs/tillr/green` advancement),
  - `quarantined`: all remaining failing checks of the episode are disabled/quarantined (recorded via disabled-test / Known-Red ledger events) without waiting for a green proof,
  - `acquitted`: all remaining failing checks are explicitly cleared by an acquittal or trunk rewrite without a code fix.
- **Repair provenance (`repair_provenance`), separate from proof outcome:** A passing heavy proof shows only that trunk turned green. It does **not** show that a code change fixed the failure, and neither does a landing that happened in between: a flaky check can fail, an unrelated change can land, and the check can pass on the next proof. A repair is therefore counted only when a record made at the time ties the landing to the failure.

  **Repair link** *(coined here)*: a stored record that names both a failing check of this episode and the item or revert that then landed. Exactly these records count:

  | Record already in the store | What ties it to the failure |
  | :--- | :--- |
  | A `fixer-main-*` item, or a `drain.fixer-attached` event for one | The item was filed during the episode and its `trunk-green` criterion lists the check (read by `FixerChecks` in [`fixer_wait.go`](../../tools/tillr-drain/fixer/fixer_wait.go)), or the event's `red_sha` is a red tip of the episode and its `failing_checks` include the check. |
  | A `heavy-repair-*` item | It was filed during the episode and its `heavy-repair` criterion names the check. An item that was already open needs a `drain.trunk-failure-linked` event, which [Section 2.1](#21-trigger-provenance-proof-identity-and-policy-mode) adds. |
  | `drain.trunk-failure-linked` ([`heavy_link.go`](../../tools/tillr-drain/internal/heavyproof/heavy_link.go)) | Its `red_sha` is a red tip of the episode and its `check_id` is the check. This is how an ordinary item can count. |
  | `drain.revert` ([`heavy_revert.go`](../../tools/tillr-drain/internal/heavyproof/heavy_revert.go)) | Its `result` is `reverted`, its `tip` is a red tip of the episode, and its `checks` include the check. The landing is its `revert` commit. |

  Nothing else is a link. Landing during the episode, touching the same files, or naming the check in a commit message does not count. A `drain.fixer-proved` event does not count either, because the drain also writes it when a rerun simply passes. A link must be recorded before its landing, and is never added afterward from timing.

  **Classes.** Every closed episode gets exactly one, by the first rule that matches:

  1. `mitigated_without_green`: `resolution_outcome` is `quarantined` or `acquitted`, so there was no closing green proof.
  2. `quarantined_then_green`: the closing proof was green, but a failing check or test selector of the episode was newly disabled or quarantined during `[t_red, t_resolve]`, so it was skipped rather than repaired.
  3. `rerun_cleared`: the closing proof was green on the same `red_tip_sha`, or on an identical `tree_sha`, so no code changed.
  4. `code_repaired`: the closing proof was green on a different tree at a tip descending from `red_tip_sha`, and **every** failing check of the episode meets both conditions:
     - It has a repair link whose landing succeeded (`land.landing` with `result == "landed"`, or the revert commit), is not a disable or quarantine change, and lies after that check's `last_red_tip` and at or before the closing tip. A linked landing that a later proof still found red did not repair the check.
     - The check and each of its failing selectors ran, enabled, and passed in the closing proof.
  5. `unattributed_green`: every other green close. This covers an unrelated ordinary landing, a hand-made fix or revert with no link, an external commit or rewrite, an episode where only some checks have links, and a failing check that did not run in the closing proof.

  Only class 4 enters `ttfr_code_repaired`. **An `unattributed_green` episode counts only toward `ttfr_time_to_green`,** and no other series.

  **What a reader can check.** Each episode stores `repair_links[]` (`check_id`, `evidence_kind`, event sequence, `item_id`, landing commit) and, when unattributed, `unlinked_checks[]` with a reason for each. A link shows that the change was made for that failure. It does not prove that the change was the cause of the pass, and the field help says so. Links name checks, not single tests, so a fix for one test in a check also links that check's other failures; `link_granularity: "check"` states this.

  Some real repairs, mostly ones made by hand, will be reported as unattributed. That is the intended error: `ttfr_code_repaired` may miss a repair but does not claim one without a record. `unattributed_count` is shown beside the median so the size of the gap is visible.
- **Distinct summary series:** Project **`ttfr_time_to_green`** (all episodes closing with `resolution_outcome == "green_proof"`, regardless of provenance), **`ttfr_code_repaired`** (strictly `repair_provenance == "code_repaired"`), **`ttfr_mitigated`** (`quarantined_then_green` and `mitigated_without_green`), and **`ttfr_rerun_cleared`** (`rerun_cleared`). Which series serves as the primary headline awaits [`OQ-HPO2`](#OQ-HPO2).
- **Mandatory provenance verification cases (Slice 5):** Unit and integration tests must explicitly verify:
  - *Passing rerun:* a red proof on `red_tip_sha` followed by a green rerun on `red_tip_sha` (zero intervening code landings) classifies as `resolution_outcome: "green_proof"`, `repair_provenance: "rerun_cleared"`, updates `ttfr_time_to_green` and `ttfr_rerun_cleared`, and leaves `ttfr_code_repaired` unchanged.
  - *Green after quarantine:* a red proof failing check/selector `X`, followed by a quarantine/disable landing (`disable-main-*` or `disabled-tests.json` addition for `X`) and a subsequent green heavy proof where `X` is skipped/disabled, classifies as `resolution_outcome: "green_proof"`, `repair_provenance: "quarantined_then_green"`, updates `ttfr_mitigated` and `ttfr_time_to_green`, and leaves `ttfr_code_repaired` unchanged.
  - *Unrelated landing:* flaky check `X` fails, an ordinary item with no repair link lands and changes `tree_sha`, and `X` runs enabled and passes in the next proof. This classifies as `unattributed_green`, updates only `ttfr_time_to_green`, leaves `ttfr_code_repaired` unchanged, and lists `X` in `unlinked_checks[]`. The case repeats with the unrelated item touching a file that `X` reads, with the same result.
  - *Partly linked:* checks `X` and `Y` fail, a fixer linked only to `X` lands, and both pass. This classifies as `unattributed_green`, with `Y` in `unlinked_checks[]`.
  - *Linked landing that did not work:* a fixer linked to `X` lands, the next proof still fails `X`, then an unrelated change lands and `X` passes. This classifies as `unattributed_green`, because the only linked landing is not after `last_red_tip`.
  - *Fixer closed by a passing rerun:* a fixer for `X` ends with `drain.fixer-proved` and no landing of its own. This never classifies as `code_repaired`.
  - *Verified code repair:* `X` fails, an item with a repair link to `X` lands a non-quarantine change, and `X` runs enabled and passes in the next proof. This classifies as `code_repaired`, updates `ttfr_code_repaired`, and stores the link. The case runs once for each of the four kinds of record in the table above.
- **Censoring truthfulness (never silently clip):**
  - **Right-censored (still open at `now`):** Reported separately in `open_episode` with live `elapsed_wall_sec` and `elapsed_jail_cpu_sec`—never omitted and never averaged into completed-episode medians.
  - **Left-censored (`t_red < window_start`):** Flagged `left_censored: true` so operators see that the episode began before the selected window; its true full duration uses `t_red`, while window-clipped drag metrics clip strictly to `[window_start, window_end]`.
- **Load-invariant `ttfr_jail_cpu_sec`:** The difference between the jail's cumulative cgroup v2 `cpu.stat` `usage_usec` at `t_red` and at `t_resolve`, using the evidence states of [`D-AIMD3`](./cgroup-aimd-and-efficiency-telemetry.md#31-sampling-storage-counter-preserving-rollups-and-landing-receipts-d-aimd3). The counter is never interpolated:
  - `exact`: both endpoints have a recorded counter reading from `D-HPO1`, both share a `cgroup_id`, and the counter did not decrease. The counter lasts exactly as long as its cgroup, so two such readings need no samples between them.
  - `partial`: an endpoint has no reading (for example, an episode closed by quarantine without a proof), or the cgroup was replaced during the episode. The value covers only the spans between real readings, and carries `covered_pct` and `unmeasured_gap_ms`.
  - `unavailable`: no pair of readings lies inside the episode, as on a non-cgroup host or for events recorded before this work (`ttfr_jail_cpu_sec: null`, never `0` or wall seconds).
  - `estimated` never applies here. That state is reserved for prorated execution records, which this value does not use.

### 6.2 Red-Trunk Drag and Blocking-vs-Rolling Policy Comparison (`D-HPO7`)

*Designer decision (2026-12-22, revised 2026-12-25; owner may overturn); policy-comparison evidence standard awaits [`OQ-HPO3`](#OQ-HPO3).*

Within any query window `[t_0, t_1]` (default `24h`, `7d`, `30d`, or explicit `--since`/`--until`), project:

1. **Candidate holds (`trunk-already-red`):**
   - `held_landings_count`: count of `drain.refusal` events with `step == "trunk-already-red"` (plus `land.landing` acquittal rows) inside `[t_0, t_1]`.
   - `held_unique_items_count`: distinct `item_id` values held at least once by `trunk-already-red`.
2. **Wall time lost to red-trunk holds:**
   - `item_hold_wall_sec_total` and `item_hold_wall_sec_p50`: sum and median of per-item non-overlapping `[hold_start, hold_release]` intervals (from `trunk-already-red` hold until release/next dispatch/landing, clipped to `[t_0, t_1]`).
   - `trunk_blocked_wall_sec`: **union (deduplicated calendar time)** during which `>= 1` candidate was held by `trunk-already-red`, preventing multi-item concurrency from inflating calendar wall-time loss above window length.
3. **Disjoint CPU time lost to red-trunk drag (`red_trunk_wasted_cpu_sec`):**
   All three buckets add up `drain.lane-cpu` records only. `drain.fast-gate-timing` and `drain.heavy-progress` repeat the same CPU, so they supply detail and outcomes and are never added. Records that cross a window edge, or lack a start time, follow the placement rules of [`D-AIMD4`](./cgroup-aimd-and-efficiency-telemetry.md#32-cpu-budget-reconciliation-and-decomposed-metrics-d-aimd4), including its `estimated` state. Each record goes to one bucket, and all CPU of a repair item, including its gates, goes to the second:
   - `wasted_gate_and_replay_cpu_sec`: attributed CPU of pre-gate / base-replay / re-gate work for candidates refused with `trunk-already-red` (plus redundant re-gating after red cleared),
   - `fixer_and_revert_cpu_sec`: attributed CPU of `fixer-main-*`, `heavy-repair-*`, `revert-main-*`, and `disable-main-*` runs overlapping `[t_0, t_1]`,
   - `red_and_superseded_proof_cpu_sec`: CPU of heavy proofs ending `red` or `cancelled` (`superseded by ...`) overlapping `[t_0, t_1]`, with the outcome joined by `proof_id`.
   - This is another view of CPU that the `D-AIMD4` budget already holds (its rework, unlanded and shared trunk categories), so it is never added to that budget. `red_trunk_wasted_cpu_pct` divides it by the measured jail CPU for the same covered interval, and is `unavailable` when that budget does not reconcile.
   - Idle lane opportunity cost while blocked is surfaced separately via `idle_reasons.trunk_repair_lock` from [Observatory Control Room Section 5.2](./observatory-control-room.md#52-per-pass-slot-capacity-attribution), keeping wall opportunity cost cleanly separated from burned CPU.
4. **Blocking vs. Decoupled-Rolling policy stratification (`policy_comparison`):**
   - Stratify observed windows by `heavy_policy_mode` (`blocking` vs `decoupled_rolling`, stamped by `D-HPO1` plus a lightweight `drain.policy-changed` event whenever effective mode toggles).
   - For each regime, record raw per-regime facts and sample sizes: `observed_hours`, `completed_episodes`, `landings_count`, `net_landings_per_hr`, `net_landings_per_jail_cpu_hr` (load-invariant throughput), `ttfr_code_repaired_wall_p50_sec`, `ttfr_code_repaired_jail_cpu_p50_sec`, `ttfr_time_to_green_wall_p50_sec`, `held_landings_per_hr`, and `red_trunk_wasted_cpu_pct`, alongside confounding-context metadata (`median_target_lanes`, active `backend_profiles[]`, and `declared_check_count_range`).
   - **Evidence standard deferred to owner ([`OQ-HPO3`](#OQ-HPO3)):** Screening out small sample counts alone cannot prove that a policy *caused* faster or slower delivery because workload mix, lane targets, quotas, and test suites drift across windows. Whether `tillr-view efficiency` and Observatory report **descriptive observational summaries only** (never issuing an automated causal "improved/degraded" verdict), require a **controlled comparison protocol** before making any impact claim, or emit an observational delta after a chosen sample floor is left open in [`OQ-HPO3`](#OQ-HPO3).

### 6.3 Shared `tillr-view efficiency` Seam (`D-HPO8`)

*Designer decision (2026-12-22, revised 2026-12-25; owner may overturn).* The efficiency engine has landed, so this work extends it and creates no package, command or route of its own:

- **One computation:** `computeEfficiency` in [`tools/tillr-view/efficiency.go`](../../tools/tillr-view/efficiency.go) gains a `red_trunk` sub-object, so `tillr-view efficiency` prints it over the ranges that already exist (`--window`, `--since`, `--until`, `--bucket`). A new `--compare-policy` flag adds the per-regime table. `GET /api/v1/control-room` carries a short summary for `/trunk`.
- **What must land first:** the time-varying lane capacity and separate `telemetry.db` snapshot (`ef1b`), the `GET /api/v1/efficiency` route (`ef2`) and the Drain Efficiency card (`ef3`) of [Drain efficiency metrics](./drain-efficiency-metrics.md). `red_trunk` joins that route and card rather than adding a second one.
- **What does not have to land first:** the [cgroup telemetry design](./cgroup-aimd-and-efficiency-telemetry.md), which waits on its own open questions. `ttfr_jail_cpu_sec` needs only the counter readings of `D-HPO1`. Until that design's CPU budget and rollups exist, `red_trunk_wasted_cpu_pct` is `unavailable` and a `partial` episode has fewer readings to draw on. If it has not yet added the jail accounting root lookup, Slice 1 adds it by that design's rule, and that design then uses it.
- **No-dollar-price invariant ([`OQ-OR1`](../reference/observatory-redesign.md#usage-without-dollar-prices)):** Observatory HTML pages (`/trunk`, `/performance`) render wall seconds, `jail_cpu_sec`, episode/hold counts, and dimensionless percentages (`red_trunk_wasted_cpu_pct`), never dollar prices (per [Observatory redesign](../reference/observatory-redesign.md#usage-without-dollar-prices)).

---

## 7. Failure Modes, Concurrency, and What Done Looks Like

| Condition | Truthful behavior (zero silent fallback) |
| :--- | :--- |
| Loop stopped / crashed while proof was running or queued | `readRunning` checks `heavy-running.lock` and `HeavyProofRunning` checks `(pid, start_ticks)` on `heavy-attempt.face.json` and `heavy-queued.json`; dead PIDs clear live badges and surface last ended proof truthfully. |
| Missing or GC'd check log file on disk | `log_available: false` in proof JSON; `.../log` returns HTTP `404` (`log-unavailable`); UI shows *"Log file no longer on disk"* instead of an empty log pane. |
| Log file truncated or replaced mid-tail | `.../log?after=<offset>` detects `size < after`, emits `reset: true` with fresh tail from byte `0`; frontend/Pi viewer clears buffer and resumes following cleanly. |
| Non-cgroup host or historical pre-instrumentation events | `trigger_reason: "unknown"`, `heavy_policy_mode: "unknown"`, `cpu_provenance: "unavailable"`, `ttfr_jail_cpu_sec: null`—never fabricated as `0` or wall seconds. |
| Ongoing red episode at query time | Reported in `open_episode` with live elapsed wall & CPU; excluded from completed-episode P50/P90 so medians are never right-censored downward. |
| Headless / RPC Pi session or missing `tillr-view` binary | Pi slash command prints one concise notification via `ctx.ui.notify` and exits cleanly without touching `.tillr/state.db` or polluting the transcript. |
| Concurrency & read safety | All HTTP routes, CLI faces, and Pi probes open SQLite strictly read-only (`store.OpenRead`, `telemetry.OpenReadOnly`) and never hold `heavy.lock`. |

**What done looks like:**
1. While a heavy proof runs on `tillr` itself, `/trunk` shows the live proof target vs. `HEAD` vs. `refs/tillr/green`, trigger reason, elapsed wall & jail-CPU, queued/superseded proofs, and a live-updating per-check table where clicking any running or completed check opens a smooth pre-built ANSI scrolling log viewer.
2. `tillr-view statusline` (and Pi's below-editor widget) displays `proof <sha> <done>/<total> <age>` (plus `(<n> red)` when failures appear) identically in Pi, Claude Code, and any shell.
3. Invoking the Pi popup slash command opens an interactive TUI overlay showing live proof checks, active `fixer-main-*` items, held `trunk-already-red` count, and a scrollable live log tail without adding a single message to the conversation transcript.
4. `tillr-view efficiency --json` and Observatory `/performance` + `/trunk` report completed and ongoing `TTFR` (wall and load-invariant `jail_cpu_sec`) separating `ttfr_code_repaired` from `ttfr_time_to_green`, `ttfr_mitigated`, and `ttfr_rerun_cleared` (verified with the passing-rerun, green-after-quarantine and unrelated-landing test cases), the recorded link behind every episode counted as a code repair, per-episode red-check and fixer-attempt counts, `trunk-already-red` hold counts and disjoint wall/CPU drag, and blocking-vs-rolling regime metrics under the evidence standard settled in [`OQ-HPO3`](#OQ-HPO3).

---

## 8. Open Questions

1. <a id="OQ-HPO1"></a>💬 **[`OQ-HPO1`](#OQ-HPO1)** — Which slash command should open the Pi heavy-proof popup dialog in `yolo-packs/tillr`?

   - **Option A:** Register `/tillr-proof` for the heavy-proof overlay, keep `/tillr-status` (`on | off | refresh | inspect`) unchanged, and register the overlay as the default `TillrInspectorHook` so `/tillr-status inspect` also opens it. *Pros:* narrow, self-explanatory command that does not claim the broad `/tillr` root namespace before a multi-tab Pi control room exists. *Cons:* slightly longer to type than `/tillr`.
   - **Option B:** Register `/tillr` as the primary interactive Pi overlay command (opening directly to Heavy Proof today, with `/tillr proof` as an alias and room for future tabs like lanes, queue, and efficiency). *Pros:* shortest command name and single memorable entry point. *Cons:* sets an expectation of a broader multi-tab Pi TUI immediately.
   - **Option C:** Add `/tillr-status proof` as a subcommand under the existing `/tillr-status` command only (no new top-level slash command). *Pros:* zero new top-level commands. *Cons:* awkward to type frequently during red-trunk triage.

   <!-- vantage: question id=OQ-HPO1 leaning="Option A: /tillr-proof plus wiring as the default TillrInspectorHook keeps the command focused and avoids claiming the broad /tillr namespace prematurely." -->

   _Leaning:_ Option A: `/tillr-proof` plus wiring as the default `TillrInspectorHook` keeps the command focused and avoids claiming the broad `/tillr` namespace prematurely.

   **Answer:**
   > _(empty, fill in when decided)_

2. <a id="OQ-HPO2"></a>💬 **[`OQ-HPO2`](#OQ-HPO2)** — How should headline `TTFR` handle overlapping red checks and separate verified code repair from quarantines and passing reruns?

   - **Option A:** Use **whole-trunk episode `TTFR`** (`t_red` to trunk clear) as the headline metric (with per-check `TTFR` in the breakdown), and **split headline summary stats by repair provenance** ([Section 6.1](#61-red-trunk-episode-model-repair-provenance-and-ttfr-accounting-d-hpo6)): primary **`ttfr_code_repaired`** (strictly `repair_provenance == "code_repaired"`, requiring a recorded repair link from a non-quarantine landing to every failing check, and un-disabled passing execution of every failing check/unit) reported beside **`ttfr_time_to_green`** (any passing proof, and the only series that counts a green with no recorded repair), **`ttfr_mitigated`** (`quarantined_then_green`, `quarantined`, `acquitted`), and **`ttfr_rerun_cleared`** (passing rerun without a code landing). *Pros:* matches actual `refs/tillr/green` outage duration while preventing flaky reruns, unrelated landings, or test-disabling followed by a green proof from silently improving the repair metric. *Cons:* displays distinct repair vs. time-to-green series, and leaves hand-made fixes with no recorded link out of the repair series.
   - **Option B:** Label the sole headline metric **Time-to-Green-Proof (`ttfr_time_to_green`)** across all resolutions (green proof after code repair, green proof after quarantine, passing rerun, or direct acquittal/quarantine), keeping `repair_provenance` strictly on per-episode rows rather than splitting headline summaries. *Pros:* single honest headline number matching time until trunk clears without claiming code-repair causality. *Cons:* does not separate genuine repair speed from test disabling or flake reruns at the top level.
   - **Option C:** Report per-check `TTFR` (time each individual failing check stays red, split by `repair_provenance`) as the sole headline metric instead of whole-trunk episode `TTFR`. *Pros:* isolates independent regressions when two unrelated checks fail concurrently. *Cons:* hides continuous trunk outage length when overlapping regressions keep `refs/tillr/green` stalled back-to-back.

   <!-- vantage: question id=OQ-HPO2 leaning="Option A: whole-trunk episode TTFR splitting verified ttfr_code_repaired from ttfr_time_to_green, ttfr_mitigated, and ttfr_rerun_cleared matches refs/tillr/green outages while preventing passing reruns, unrelated landings and green-after-quarantine from counting as repairs." -->

   _Leaning:_ Option A: whole-trunk episode `TTFR` splitting verified `ttfr_code_repaired` from `ttfr_time_to_green`, `ttfr_mitigated`, and `ttfr_rerun_cleared` matches `refs/tillr/green` outages while preventing passing reruns, unrelated landings and green-after-quarantine from counting as repairs.

   **Answer:**
   > _(empty, fill in when decided)_

3. <a id="OQ-HPO3"></a>💬 **[`OQ-HPO3`](#OQ-HPO3)** — What evidence standard should `tillr-view efficiency` and Observatory require for comparing heavy-proof `blocking` vs. `decoupled_rolling` policies?

   - **Option A:** **Descriptive observational comparisons only (no causal verdict).** Stratify windows by `heavy_policy_mode` and display per-regime metrics (`net_landings_per_hr`, `net_landings_per_jail_cpu_hr`, `TTFR`, hold drag, sample sizes, and confounding context such as lane target, backend profile, and check count), explicitly labelled as observational/non-causal with a low-sample caution when counts are small; never render an automated *"policy improved/degraded delivery speed"* verdict. *Pros:* immediately useful for operator inspection without making unsupported causal claims from confounded before/after windows. *Cons:* proving causality requires an external controlled experiment run by the operator.
   - **Option B:** **Require a controlled comparison protocol before claiming either policy helped or hurt.** Show raw per-regime totals only by default, and enable cross-regime impact deltas/verdicts only over explicitly marked controlled experiments (for example, alternating ABAB regime windows with matched lane target, backend profile, and active declared check set). *Pros:* enforces causal rigor before attributing throughput or `TTFR` shifts to policy. *Cons:* adds experiment-marking plumbing and delays cross-regime comparison summaries until a controlled trial is run.
   - **Option C:** **Observational delta/verdict after a minimum sample floor** (such as `>= 3` completed red episodes and `>= 6h` observed per regime, or another owner-set threshold), surfacing a direct improved/degraded indicator once both regimes clear the floor. *Pros:* automatic dashboard verdict once enough historical data accumulates. *Cons:* sample-size thresholds alone do not control for workload, test-suite, or quota confounders and can attribute unrelated changes to heavy-proof policy.

   <!-- vantage: question id=OQ-HPO3 leaning="Option A: report descriptive per-regime observational comparisons with explicit sample sizes and confounding context, and never emit automated causal improved/degraded verdicts without a controlled experiment." -->

   _Leaning:_ Option A: report descriptive per-regime observational comparisons with explicit sample sizes and confounding context, and never emit automated causal "improved/degraded" verdicts without a controlled experiment.

   **Answer:**
   > _(empty, fill in when decided)_

---

## Decision Ledger

| ID | Decision | Origin / Status | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="D-HPO1"></a>`D-HPO1` | Additive producer metadata (`proof_id`, `requested_tip`, `trigger_reason`, `heavy_policy_mode`, `planned_checks`, jail-CPU snapshots, per-check `duration_ms`/`failure_count`/`log_name`), a link event when an open repair item already covers a failing check, and liveness-checked `heavy-queued.json` ([Section 2](#2-producer-metadata-and-queued-proof-contract-d-hpo1)) | Designer decision (2026-12-22, revised 2026-12-25; owner may overturn) | Closes all missing producer facts without breaking historical events or copying log text into SQLite. |
| <a id="D-HPO2"></a>`D-HPO2` | Bounded constant-time read projection (`GET /api/v1/trunk/heavy-proofs`, `tillr-view heavy-proof --json`), symlink-confined byte-cursor log-tail API/CLI (`.../log`), and `heavy-proof` WS invalidation ([Section 3](#3-bounded-read-projection-log-tail-api-and-cli-d-hpo2)) | Designer decision (2026-12-22, revised 2026-12-25; owner may overturn) | Builds on the landed `heavy_proof_summary` row, bounds every other `drain.heavy-progress` read, keeps `/api/v1/ws` invalidation-only, and prevents arbitrary path traversal. |
| <a id="D-HPO3"></a>`D-HPO3` | Live Heavy Trunk Proof panel on Observatory `/trunk` (clickable summary on Pulse per `D-OCR9`) using `@melloware/react-logviewer` (with `@xterm/xterm` verified fallback if React 19 peer deps conflict) ([Section 4](#4-observatory-live-heavy-proof-panel--pre-built-log-viewer-d-hpo3)) | Designer decision (2026-12-22; owner may overturn) | Honors owner intent to use a maintained pre-built virtualized ANSI log viewer rather than hand-rolling one, while safeguarding React 19 build compatibility. |
| <a id="D-HPO4"></a>`D-HPO4` | Backward-compatible `tillr-view statusline` upgrade (`proof <sha> <done>/<total> <age>` and `(<n> red)` when failing checks appear) preserving `tillr-status.ts` exported seams ([Section 5.1](#51-cross-agent-footer-progress-tillr-view-statusline-d-hpo4)) | Designer decision (2026-12-22; owner may overturn) | Single producer delivers identical progress across Pi, Claude Code, and any shell without breaking existing consumers. |
| <a id="D-HPO5"></a>`D-HPO5` | Pi TUI popup overlay via `ctx.ui.custom(..., { overlay: true })` shelling out exclusively to `tillr-view heavy-proof` (zero direct SQLite) and wired as default `TillrInspectorHook` ([Section 5.2](#52-pi-native-tui-popup-dialog-d-hpo5)) | Designer decision (2026-12-22; owner may overturn) | Keeps conversation transcripts clean, respects `tillr-status.ts`'s zero-direct-SQLite boundary, and degrades safely in headless/RPC hosts. |
| <a id="D-HPO6"></a>`D-HPO6` | Deterministic red-trunk episode state machine separating proof outcome (`resolution_outcome`) from repair provenance. `code_repaired` needs a recorded repair link for every failing check; a green with no such link is `unattributed_green` and counts only toward `ttfr_time_to_green`. Explicit left/right censoring (`open_episode`) and the `D-AIMD3` evidence states for jail CPU ([Section 6.1](#61-red-trunk-episode-model-repair-provenance-and-ttfr-accounting-d-hpo6)) | Designer decision (2026-12-22, revised 2026-12-25; owner may overturn) | Prevents passing reruns, unrelated landings and green proofs after quarantine from counting as repairs, avoids right-censoring bias during live outages, and never fabricates CPU when cgroup counters are absent. |
| <a id="D-HPO7"></a>`D-HPO7` | Disjoint red-trunk CPU drag buckets (`wasted_gate_and_replay`, `fixer_and_revert`, `red_and_superseded_proof`), deduplicated calendar hold wall time, and per-regime `heavy_policy_mode` stratification with sample counts and confounding metadata, summed from `drain.lane-cpu` alone ([Section 6.2](#62-red-trunk-drag-and-blocking-vs-rolling-policy-comparison-d-hpo7)) | Designer decision (2026-12-22, revised 2026-12-25; owner may overturn) | Eliminates double-counting across concurrent held items and records raw per-regime facts without hardcoding a causal evidence standard ahead of [`OQ-HPO3`](#OQ-HPO3). |
| <a id="D-HPO8"></a>`D-HPO8` | Add a `red_trunk` sub-object to the landed efficiency engine in `tools/tillr-view/efficiency.go`, and through it to `GET /api/v1/efficiency` and Observatory `/performance` + `/trunk` once tasks `ef1b`, `ef2` and `ef3` land, respecting [`OQ-OR1`](../reference/observatory-redesign.md#usage-without-dollar-prices) on HTML pages ([Section 6.3](#63-shared-tillr-view-efficiency-seam-d-hpo8)) | Designer decision (2026-12-22, revised 2026-12-25; owner may overturn) | One computation serves this idea, `item-idea-74e870c15d` and `item-request-dbf0fd90cc`, with no duplicate command, route or package. |
| [`OQ-HPO1`](#OQ-HPO1) | Pi heavy-proof popup slash command name (`/tillr-proof` vs `/tillr` vs `/tillr-status proof`) | Open (unsettled; designer leaning Option A) | Genuine product/UX naming call left open in the saved idea. |
| [`OQ-HPO2`](#OQ-HPO2) | Headline `TTFR` handling of overlapping red checks and repair provenance (`ttfr_code_repaired` vs `ttfr_time_to_green` vs per-check) | Open (unsettled; designer leaning Option A) | Genuine metric-policy call affecting whether test disabling, passing reruns or unrelated landings can mask slow code repairs. |
| [`OQ-HPO3`](#OQ-HPO3) | Evidence standard for blocking-vs-rolling heavy-proof policy comparisons (descriptive observational only vs controlled protocol vs observational threshold) | Open (unsettled; designer leaning Option A) | Sample-size thresholds alone cannot prove policy causality across confounded windows; requires an explicit policy ruling. |

---

## 9. Closing Item Block

### Add build slices for heavy trunk proof observability

- **Theme:** Trunk Observability & Efficiency

Operators and coding agents currently have to inspect raw files or wait blindly while heavy trunk proofs run for tens of minutes, and `tillr` lacks episode-level Time-to-Fix-Red and red-trunk hold drag metrics to evaluate blocking versus rolling heavy-proof policies. Once the owner settles the three open questions on the Pi popup command name, the headline Time-to-Fix-Red provenance policy, and the blocking-versus-rolling comparison evidence standard, this design-seat follow-up folds those rulings into the design and companion plan and cuts the work into five small, file-fenced build items covering producer metadata, the bounded proof and log-tail read surfaces, the Observatory panel with a pre-built ANSI log viewer, the cross-agent footer and Pi popup overlay, and the shared efficiency metrics.

**Outcomes:**

- Record the owner's rulings on all three open questions and advance the design document to accepted status.
- Emit five ordered, testable build items carrying provenance from the saved idea, including passing-rerun, green-after-quarantine and unrelated-landing test cases for the repair metric.
- Refresh the companion implementation plan and clear the roadmap's open-decision hold in the same commit.

**Agent Details:**

- **Ref:** [Section 2](#2-producer-metadata-and-queued-proof-contract-d-hpo1) through [Section 8](#8-open-questions) and [the companion plan seed](./heavy-trunk-proof-observability-plan.md).
- **Where:** `docs/design/heavy-trunk-proof-observability.md`, `docs/design/heavy-trunk-proof-observability-plan.md`, and `docs/roadmap.md`.
- **Verify:** Run `uvx vantage-check` on all touched Markdown documents and confirm every emitted build item has a disjoint path fence, testable acceptance criteria (including the passing-rerun, green-after-quarantine and unrelated-landing cases for Slice 5), `from="item-idea-31c93e33e1"`, and explicit `blocked_by` ordering.

<!-- tillr: item id="item-design-heavy-proof-observability-slices" seat="design" from="item-idea-31c93e33e1" paths="docs/design/heavy-trunk-proof-observability.md,docs/design/heavy-trunk-proof-observability-plan.md,docs/roadmap.md" prose="2" -->

- **c1:** [`OQ-HPO1`](#OQ-HPO1), [`OQ-HPO2`](#OQ-HPO2), and [`OQ-HPO3`](#OQ-HPO3) are settled in the [Decision Ledger](#decision-ledger) with dated owner rulings, folded into the body sections, and the frontmatter transitions to `status: accepted` and `stage: DECIDED`.
- **c2:** Five build-seat item blocks carrying `from="item-idea-31c93e33e1"` are added in dependency order, covering heavy-proof producer metadata and `heavy-queued.json`, bounded read projection and safe log-tail HTTP/CLI faces, the Observatory `/trunk` live heavy-proof panel with a pre-built virtualized ANSI log viewer, the `tillr-view statusline` check-progress upgrade and Pi popup overlay, and `TTFR` (separating `repair_provenance` from `resolution_outcome`, with a recorded repair link required for `code_repaired` and test cases for a passing rerun, green after quarantine, and an unrelated landing that must classify as `unattributed_green`), red-trunk drag, and blocking-vs-rolling policy metrics under the settled [`OQ-HPO3`](#OQ-HPO3) standard in `tillr-view efficiency`.
- **c3:** [The companion plan](./heavy-trunk-proof-observability-plan.md) is updated in the same commit with concrete file-fenced tasks and targeted verification commands, including passing-rerun, green-after-quarantine and unrelated-landing tests and live verification against `tillr` itself.
- **c4:** [The tillr roadmap](../roadmap.md) clears the open-decision row for this design and `uvx vantage-check` passes with zero errors on all touched documents.
