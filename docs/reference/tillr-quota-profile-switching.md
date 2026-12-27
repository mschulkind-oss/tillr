---
title: "Automatic seat-profile switching on subscription quota closure and reopen"
status: accepted
stage: CURRENT
verified: 2026-12-02
verified_commit: 2127d3a570d1f25943697907ca7d3230364b2ff6
covers:
  - tools/tillr/settings/settings.go
  - tools/tillr-drain/loop_options.go
  - tools/tillr-drain/profile_rungs.go
  - tools/tillr-drain/policy.go
  - tools/tillr-drain/internal/policy/seat_profile.go
  - tools/tillr-drain/internal/policy/quota_pool.go
  - tools/tillr-drain/internal/policy/quota_probe.go
  - tools/tillr-drain/internal/policy/quota_window.go
  - tools/tillr-drain/internal/policy/profile_select.go
  - tools/tillr-drain/internal/policy/policy_reload.go
  - tools/tillr-drain/internal/policy/seat_escalation.go
  - tools/tillr-drain/drain/quota_continue.go
  - tools/tillr-drain/drain/worker_session.go
  - tools/tillr-view/profile_state.go
  - tools/tillr-view/waiting_quota.go
  - tools/tillr-view/web/src/components/ObservatoryHeaderBar.tsx
tags: [tillr, drain, backend-policy, quota, reference]
summary: "How tillr-drain resolves an ordered list of named seat profiles, shares quota probes across subscription pools, switches automatically on verified quota closure, restarts quota-paused runs on the active profile's backend, switches back without a timer when fresh readings clear reserve, and reports active and bypassed profiles across CLI and Observatory."
vantage:
  status-chip: true
---

# Automatic seat-profile switching on subscription quota closure and reopen

**Status:** Verified 2026-12-02 against `2127d3a570d1f25943697907ca7d3230364b2ff6`. Owner rulings [`R-QPS1`](#R-QPS1), [`OQ-QPS1`](#OQ-QPS1), and [`OQ-QPS2`](#OQ-QPS2) quote the owner's dated words verbatim in [Why it's this way](#why-its-this-way); designer's decisions [`D-QPS1`](#D-QPS1)–[`D-QPS7`](#D-QPS7) (from an operator request) remain open to the owner's overturn.

`tillr-drain` accepts an ordered list of named seat profiles instead of a single fixed backend policy. The loop runs the highest-ranked profile whose subscription-backed active seat backends all have quota, switches automatically to the next quota-open profile when a verified quota closure or a failed active-profile quota probe shuts one of them - starting any run paused mid-attempt again at once in a fresh session on the new profile's backend while keeping its lane's commits and uncommitted files ([`OQ-QPS1`](#OQ-QPS1)) - and switches back without a timer as soon as a fresh post-reset reading shows every window of the preferred profile strictly below its reserve line ([`OQ-QPS2`](#OQ-QPS2)). Failed, stale, and missing quota readings never make a profile an open switch target; infrastructure failures, adapter refusals, and failed runs keep their existing holds and alarms.

| Component | Lives in |
| :--- | :--- |
| `[drain] profiles` setting and startup line | [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) (`Settings.Drain`, `StartupLine`) |
| Seven-rung profile-list resolution and validation | [`tools/tillr-drain/loop_options.go`](../../tools/tillr-drain/loop_options.go), [`tools/tillr-drain/profile_rungs.go`](../../tools/tillr-drain/profile_rungs.go), [`tools/tillr-drain/internal/policy/seat_profile.go`](../../tools/tillr-drain/internal/policy/seat_profile.go) |
| Quota pool key, group validation, and peer lookup | [`tools/tillr-drain/internal/policy/quota_pool.go`](../../tools/tillr-drain/internal/policy/quota_pool.go) (`QuotaPoolKey`, `CheckQuotaGroups`, `QuotaPoolPeers`) |
| Multi-profile quota probing and runtime window closure | [`tools/tillr-drain/internal/policy/quota_probe.go`](../../tools/tillr-drain/internal/policy/quota_probe.go) (`RefreshQuotas`, `QuotaFresh`, `DecodeQuota`), [`tools/tillr-drain/internal/policy/quota_window.go`](../../tools/tillr-drain/internal/policy/quota_window.go) (`RefusedWindow`, `RecordBackendWindow`, `ReopenBackendWindow`) |
| Profile selector, startup choice, and `drain.profile-switched` event | [`tools/tillr-drain/internal/policy/profile_select.go`](../../tools/tillr-drain/internal/policy/profile_select.go) (`ActiveSeatBackends`, `SelectProfile`, `StartupProfile`, `RecordProfileSwitch`) |
| `PolicyState` snapshot and live pass-boundary reload | [`tools/tillr-drain/internal/policy/policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go) (`PolicyState`, `SkippedProfileQuota`, `RefreshPolicyWithStore`) |
| Mid-attempt `quota_pauses` handoff and session/escalation scoping | [`tools/tillr-drain/drain/quota_continue.go`](../../tools/tillr-drain/drain/quota_continue.go) (`quotaSingleRun`, `pauseQuotaPeers`, `resumeQuotaRun`), [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go) (`workerSessionReason`), [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go) (`EscalatedBackend`) |
| CLI and Observatory read surfaces | [`tools/tillr-drain/policy.go`](../../tools/tillr-drain/policy.go), [`tools/tillr-view/profile_state.go`](../../tools/tillr-view/profile_state.go), [`tools/tillr-view/waiting_quota.go`](../../tools/tillr-view/waiting_quota.go) (`waitingBackendQuotas`), [`tools/tillr-view/web/src/components/ObservatoryHeaderBar.tsx`](../../tools/tillr-view/web/src/components/ObservatoryHeaderBar.tsx) |

**Reads with:** [drain seat profiles](../design/tillr-seat-profiles.md), [live drain configuration](../design/tillr-live-drain-config.md), [the judge and lifecycle design](./tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27), [the Claude backend reference](./tillr-claude-backend.md), [designer sessions](./tillr-designer-sessions.md), and [the `tillr-drain` README](../../tools/tillr-drain/README.md#backend-quota-admission).

---

## 1. Ordered profile list and start-default precedence

A **profile list** *(coined here)* is an ordered, non-empty list of distinct profile names matching `[a-z0-9][a-z0-9_-]*`, ordered from highest preference (index `0`) to lowest preference (index `N - 1`). Each name resolves to `<config-dir>/backend-policy.<name>.json` via `ResolveConfigDir` (`$TILLR_CONFIG_DIR`, else `$XDG_CONFIG_HOME/tillr`, else `$HOME/.config/tillr`). A single `--profile <name>` is a one-element profile list `[<name>]`.

[`tools/tillr-drain/profile_rungs.go`](../../tools/tillr-drain/profile_rungs.go) and [`tools/tillr-drain/loop_options.go`](../../tools/tillr-drain/loop_options.go) resolve the active policy or profile list through seven ordered rungs (highest first):

1. **Command line** (`source: "option"`, on a fresh start when `TILLR_RESTART_REQUEST` is unset): `--policy <path>` pins one file by path and wins over `--profiles` / `--profile`; otherwise `--profiles <name,name,...>` (comma-separated, whitespace-trimmed) or singular `--profile <name>`. Passing both `--profile` and `--profiles` exits `2`.
2. **Stored selection in `drain_runtime_config`** (`source: "operator"`): the `seat_profile` row ([`tools/tillr-drain/internal/policy/seat_profile.go`](../../tools/tillr-drain/internal/policy/seat_profile.go)) stores `{"profiles": ["<name>", ...]}`, `{"profile": "<name>"}`, or `{"path": "<abs-path>"}` written by `tillr drain profile use`. On an in-place `exec` restart (`TILLR_RESTART_REQUEST` set), `seat_profile` outranks inherited boot `argv`.
3. **Workspace `.tillr.toml`** (`source: ".tillr.toml"`): `[drain] policy = "<path>"` wins over `[drain] profiles = [...]` or `[drain] profile = "<name>"` in [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go). Setting both `profile` and `profiles`, an empty list, duplicates, or invalid names is refused when `.tillr.toml` is read. `StartupLine()` prints `drain.profiles=[...]` for multi-profile lists and `drain.profile="..."` for singular `profile`.
4. **Environment variable** (`source: "environment variable"`): `TILLR_DRAIN_POLICY` wins over `TILLR_DRAIN_PROFILES` or `TILLR_DRAIN_PROFILE`. Conflicting or invalid values exit `2`.
5. **Per-user default** (`source: "user-default"`): `<config-dir>/drain.json`.
6. **Sole ready profile** (`source: "sole-profile"`): the only usable profile in `<config-dir>`.
7. **Repository fallback** (`source: "built-in default"`): `<root>/config/tillr/backend-policy.json`.

### Upfront full-list validation

Every profile named in `[P_0, ..., P_{N-1}]` is loaded and validated in full (`DecodePolicy`, `Policy.Check`, `CheckQuotaGroups`, adapter path resolution, and `RefuseDispatch` refusing `"example": true` and `hold` profiles) at `tillr-drain loop` startup, in `tillr-drain loop --check`, and on pass-boundary reloads:

- **Startup refusal:** If *any* profile in the list is missing, malformed, held, an example, or has conflicting `quota_group` commands, startup exits `2` with a per-rung report naming the offending entry and `<config-dir>`.
- **In-flight disk edits:** If a profile file already accepted into memory becomes invalid or disappears while the loop runs, `RefreshPolicyWithStore` retains the last accepted snapshot in memory and records the fault in `PolicyState.Refusal` without interrupting running work.

---

## 2. Vendor-neutral subscriptions and shared quota pools

Nothing in `tools/tillr*` branches on a provider name, adapter name, or window-kind string. A backend row is subscription-backed whenever it configures `"quota": ["<prog>", ...]` (decoded by `DecodeQuota` in [`tools/tillr-drain/internal/policy/quota_probe.go`](../../tools/tillr-drain/internal/policy/quota_probe.go) as `{"windows": [{"kind": "<string>", "fraction": <number>, "reset_at": "<RFC3339>|null"}]}`) or when a run report header carries a runtime rate-limit refusal parsed by `RefusedWindow` ([`tools/tillr-drain/internal/policy/quota_window.go`](../../tools/tillr-drain/internal/policy/quota_window.go)). A backend row without `quota` stays quota-open unless a runtime refusal records a `backend_windows` row for it.

Backends that draw from the same subscription account share one **quota pool** *(coined here)*:

1. **Pool key derivation (`QuotaPoolKey` in [`tools/tillr-drain/internal/policy/quota_pool.go`](../../tools/tillr-drain/internal/policy/quota_pool.go)):**
   - `"group:" + b.QuotaGroup` when the optional `quota_group` field (`[a-z0-9][a-z0-9_-]*`) is set on `run.Backend`.
   - `"cmd:" + QuotaCommandKey(b.Quota)` (canonical JSON encoding of `b.Quota`) when `quota_group` is omitted and `len(b.Quota) > 0`.
   - `"backend:" + name` when neither is set.
   - `CheckQuotaGroups` refuses two backends within one policy or across a profile list that declare the same explicit `quota_group` with different non-empty `quota` commands.
2. **One probe per pool, retained across all listed profiles (`RefreshQuotas`):**
   - `RefreshQuotas` receives the full loaded slice `[P_0, ..., P_{N-1}]` and `activeIndex`.
   - `backend_quota` rows are deleted only for backends absent from *every* profile in `[P_0, ..., P_{N-1}]`, so bypassed higher-ranked profiles retain their rows and keep getting probed for automatic switch-back.
   - Unique pools across all loaded profiles (ordered with `P_{activeIndex}` first) whose reading is missing or stale (`!QuotaFresh`, i.e., `age > QuotaProbeInterval` or `!w.ResetAt.After(at)`) run their `quota` command **once** and fan out `observed_at`, `windows`, and `error` to every backend in the pool, preserving each backend's configured `Reserve`.
3. **Simultaneous pool closure on runtime refusal (`RecordBackendWindow` and `QuotaPoolPeers`):**
   - Recording a runtime `RefusedWindow` writes `backend_windows` for every backend sharing the refusing backend's quota pool across the loaded profile list and calls `pauseQuotaPeers` across live `quotaSingleRun` peers on all backends in that pool in the same write transaction.

---

## 3. Quota-only switching and timer-free switch-back

For any profile `P`, `ActiveSeatBackends` in [`tools/tillr-drain/internal/policy/profile_select.go`](../../tools/tillr-drain/internal/policy/profile_select.go) collects every backend referenced by `P.DefaultBackend`, `P.Seats`, `P.SeatLists`, and `P.Escalate` (sorted, deduplicated; no repository `seats.json` catalog filtering exists in the tree).

### Verified quota closure

Profile `P` is **quota-closed** *(coined here)* at time `at` if at least one active seat backend `b` in `P` satisfies one of these conditions:

1. **Verified reserve closure:** `len(b.Quota) > 0`, its `QuotaStatus` `q` is fresh (`QuotaFresh(q, QuotaCommandKey(b.Quota), at)`), `q.Error == ""`, and at least one window `w` in `q.Windows` has `w.Fraction >= 1 - b.Reserve`;
2. **Failed quota probe:** `len(b.Quota) > 0` and `q.Error != ""`; or
3. **Unexpired runtime refusal window:** `backend_windows` holds a row for `b` with `reset_at > at`.

A failed probe closes the active profile for switch-away because the same error also blocks dispatch on that backend. It does not make the failed profile strict-open, so the selector can never switch to or back to it before a fresh error-free reading.

When a verified quota closure leaves no usable route in the active profile, a lower-ranked profile can take over even if it has an infrastructure-closed backend. It must have at least one usable route and no quota closure, and its non-infrastructure-closed routes must have open quota. Work on a closed backend still waits for a successful probe; dispatch does not silently reroute it. A failed quota probe alone does not permit this exception.

The drain does not report a pass `backend-window` alarm for quota exhaustion while an eligible fallback remains. If no fallback can take over, the alarm still reports the quota blockage. `profile show` reports the profile chain configured in `drain.json` separately from the last accepted chain and selection reason.


| Event on active profile `P` | Switch profile? | Behavior |
| :--- | :--- | :--- |
| Fresh quota reading with `w.Fraction >= 1 - b.Reserve`, failed quota command (`q.Error != ""`), or unexpired `RefusedWindow` in `backend_windows` | **Yes** when on the active profile (to the first eligible `P_j`) | Appends `drain.profile-switched` (`cause: "quota-closed"`), updates `PolicyState`, and dispatches subsequent work on `P_j`. The switch detail names `quota probe failed: ...` for command failures. |
| Infrastructure failure (`AttemptInfrastructure` / `backend_outcomes`) | **Never** (`D-JL24`) | Closes that backend in `backend_outcomes`, raises `backend-closed`, and holds affected work until reopened. An infrastructure-closed backend stays closed even if the drain switches profiles for quota. Switch-back still requires all routes to be open. |
| Missing or stale quota reading (`!QuotaFresh`) | **Never** | Holds that backend and raises the quota-probe alarm; the profile is not an open switch target. |
| Adapter preflight / brief refusal (`AttemptRefused`) | **Never** | Holds the item as `adapter-refused`; closes no backend and switches no profile. |
| Worker run failure, missing `RESULT:` footer, gate/verify refusal, or `OBSTACLE: seat` | **Never** | Handled inside the active profile `P` (refusal return or `escalate` within `P`). |
| Every profile `P_0 .. P_{N-1}` is quota-closed | **No open target** | Keeps index `0` (`P_0`) in force (emitting `cause: "all-quota-closed"` if returning from `active > 0`), raises the `backend-window` alarm, and waits for the earliest reopen. |

```mermaid
flowchart TD
    Start(["StartupProfile selects first open profile (no switch event)"]) --> Pref["Preferred profile P_0 in force"]
    Pref -->|"Verified quota closure on P_0<br/>(w.Fraction >= 1 - reserve or backend_windows)<br/>emit drain.profile-switched (quota-closed)"| Fall["Next eligible profile P_j in force"]
    Pref -->|"Failed active quota probe<br/>switch to first strict-open fallback"| Fall
    Pref -->|"Infra failure, stale/missing probe, or run failure<br/>hold; failed/stale profile is not a target"| Pref
    Fall -->|"Fresh post-reset reading on P_0 (q.Error == empty)<br/>all windows w.Fraction < 1 - reserve<br/>emit drain.profile-switched (quota-reopened)"| Pref
    Fall -->|"All listed profiles quota-closed<br/>return to P_0 (all-quota-closed); raise backend-window alarm"| Alarm["All profiles quota-closed (backend-window alarm)"]
    Alarm -->|"P_0 reopens with all windows < 1 - reserve"| Pref
    Alarm -->|"P_j reopens while P_0 still closed"| Fall
```

### Timer-free switch-back (`SelectProfile` and `StartupProfile`)

No timer, cooldown, minimum dwell duration, or sleep is used in profile selection. `SelectProfile` is a pure function of `(Policies, Names, Active, Statuses, Windows, Closed, At)`:

- **Fresh post-reset reading required (`D-QPS4`):** Reaching `w.ResetAt` (`!w.ResetAt.After(at)`) marks a cached reading stale in `QuotaFresh`, but wall-clock passage alone never reopens a quota-probed backend. `RefreshQuotas` must re-run the pool's `quota` command, obtain a fresh reading with `q.Error == ""`, and clear any `backend_windows` row via `ReopenBackendWindow` (`drain.backend-quota-reopened`). Only a backend with `len(b.Quota) == 0` shut solely by `backend_windows` reopens when `now >= reset_at`.
- **Strict reserve reopen line ([`OQ-QPS2`](#OQ-QPS2), option B):** A higher-ranked profile `P_i` (`i < active`) retakes control as soon as **every** window `w` of **every** quota-probed active seat backend `b` in `P_i` satisfies `w.Fraction < 1 - b.Reserve`, with no unexpired `backend_windows` row, no infrastructure closure (`in.Closed`), and a fresh error-free reading (`q.Error == ""`). Failed, stale, or missing readings keep the profile non-open.
- **Startup selection (`StartupProfile`):** Evaluates the ordered list at loop start against stored readings as startup state without appending a `drain.profile-switched` event.

---

## 4. Paused, live, and resumable runs at each switch

Profile switches happen at pass boundaries (and immediately inside `RecordBackendWindow` settlement after a quota refusal) without killing running child processes and without ever passing one harness's session ID or transcript to a different backend or model route.

| Work state at the switch | On switch-away (`P_{pref} -> P_{next}`) | On switch-back (`P_{next} -> P_{pref}`) |
| :--- | :--- | :--- |
| **Live run on an open backend** (worker, scout, plan, verify, gate, or lander) | **Finishes undisturbed** on its launched backend, model, and effort, then gates and lands normally. Proactive reserve closure never pauses live runs; only a runtime `RefusedWindow` calls `pauseQuotaPeers` on live `quotaSingleRun` peers of the exhausted pool. | **Finishes undisturbed** on `P_{next}`'s backend and model; switching back never kills or preempts a live fallback worker. |
| **Clean first-turn quota refusal** (`HEAD == base_sha`, no uncommitted paths, or held at planner before staging) | Releases or skips `quota_pauses` and **dispatches immediately on `P_{next}`'s backend** in a fresh session. | **Dispatches on `P_{pref}`'s backend** in a fresh session. |
| **Run paused mid-attempt in `quota_pauses`** with committed or uncommitted lane work (`quotaSingleRun`, [`OQ-QPS1`](#OQ-QPS1) option A) | `resumeQuotaRun` clears `quota_pauses`, keeps the lane's commits and uncommitted files intact, mints a fresh `session-id`, and **starts again at once in a fresh session on `P_{next}`'s backend** for its seat. | A run paused on a fallback backend waits only when every profile is closed (when `all-quota-closed` has already put `P_0` back in force); as soon as `P_0`'s backend window opens, `resumeQuotaRun` clears `quota_pauses`, keeps lane commits and uncommitted files, and starts on `P_0`'s backend. |
| **Multi-node workflow in flight** (`planned-build@v1`, `scouted-design@v1`, `build-pieces@v1`, `doc-triage@v1`) | Running nodes finish on their claimed backend; unclaimed downstream nodes store seat names and resolve against **`P_{next}`** when claimed. | Running nodes finish on `P_{next}`; unclaimed downstream nodes resolve against **`P_{pref}`** when claimed. |
| **Returned resumable worker session (`WorkerSession`)** | `workerSessionReason` ([`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go)) compares `s.Backend` and `s.Route`, answers `seat-changed`, and starts a **fresh session on `P_{next}`'s backend** on top of retained `HeadSHA`. | Answers `seat-changed` for a `P_{next}` session, or `resumed-worker` if the saved `P_{pref}` session still matches `s.Backend`, `s.Route`, and lane `session-id`. |
| **Warm designer desk (`last_designers` at `desk-<doc>`)** | `last_designers` is keyed by `(document, backend, route)` in `desk-<doc>/durable/`, keeping `P_{pref}`'s transcript intact while opening a fresh session on `P_{next}`'s `design` backend. | `chooseDesigner` finds and resumes `P_{pref}`'s saved `(document, backend, route)` transcript with the `What moved:` diff ([`tillr-designer-sessions.md`](./tillr-designer-sessions.md#choosing-at-dispatch)). |
| **Parked tool call (`land` / `obstacle` `call-suspends`)** | A passed `land` call lands without another turn; a refused `land` call whose backend is quota-shut settles and continues on `P_{next}` as a `seat-changed` fresh session on `HeadSHA`. | If a `P_{next}` worker's `land` gate finishes while `P_{next}`'s backend is still open, the refusal tool result is delivered to that parked `P_{next}` session. |
| **`cannot-resume` adapters and `drain.seat-escalated` history** | `cannot-resume` adapters start fresh on retained commits automatically. `SeatEscalation` carries optional `profile` (`json:"profile,omitempty"`), and `EscalatedBackend` scopes escalations to the active profile. | Same rule: escalations recorded under `P_{pref}` apply again only when `P_{pref}` is active. |

---

## 5. Store events and read surfaces

### Structured store event (`drain.profile-switched`)

`ProfileSwitchedKind = "drain.profile-switched"` is registered in [`tools/tillr-drain/internal/policy/profile_select.go`](../../tools/tillr-drain/internal/policy/profile_select.go) under `drainmodel.Utility`. Whenever `SelectProfile` changes the active index (`CauseQuotaClosed`, `CauseQuotaReopened`, or `CauseAllQuotaClosed`), `RecordProfileSwitch` appends one event on `object_type = "drain"`, `object_id = "policy"`:

```json
{
  "from_profile": "claude-sub",
  "to_profile": "copilot-gemini",
  "from_index": 0,
  "to_index": 1,
  "profiles": ["claude-sub", "copilot-gemini"],
  "cause": "quota-closed",
  "trigger_backend": "claude-sonnet",
  "quota_group": "cmd:[\"tillr-run\",\"claude-quota\"]",
  "reading": {
    "source": "probe",
    "observed_at": "2026-11-27T18:08:12Z",
    "reserve": 0.2,
    "windows": [
      { "kind": "five_hour", "fraction": 0.82, "reset_at": "2026-11-27T20:30:00Z" },
      { "kind": "seven_day", "fraction": 0.34, "reset_at": "2026-12-02T00:00:00Z" }
    ]
  }
}
```

### `PolicyState` snapshot and four read surfaces

`PolicyState` in `.tillr/loop/backend-policy.json` ([`tools/tillr-drain/internal/policy/policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go)) records `profile`, `profile_index`, `profiles`, `source`, `why`, `switched_from`, `switched_at`, and `skipped_profiles` (`SkippedProfileQuota`, with `ReopenThreshold` left `0` and omitted under [`OQ-QPS2`](#OQ-QPS2) option B):

1. **`tillr-drain loop` stderr:** prints the startup profile and source, switch-away and switch-back lines with the closing or reopened window fractions and `reset_at`, and `profile=<active>` (plus fallback reset note when `profile_index > 0`) on status lines.
2. **`tillr drain policy` (`--json` and text):** [`tools/tillr-drain/policy.go`](../../tools/tillr-drain/policy.go) prints the active profile, position in `profiles`, `source`, `why`, and `skipped_profiles` ahead of the seat table, and emits the full `PolicyState` struct under `--json`.
3. **`tillr view status`:** includes the active profile and fallback reason in its drain summary ([`tools/tillr-view/profile_state.go`](../../tools/tillr-view/profile_state.go)).
4. **Observatory header and waiting rows:** [`ObservatoryHeaderBar.tsx`](../../tools/tillr-view/web/src/components/ObservatoryHeaderBar.tsx) renders the active profile badge (with fallback reset time and detail popover when `profile_index > 0`), and `waitingBackendQuotas` ([`tools/tillr-view/waiting_quota.go`](../../tools/tillr-view/waiting_quota.go)) classifies a quota-closed backend belonging to a bypassed higher-ranked profile as `waits on work` rather than `alarm` while an open fallback profile carries the queue - keeping `alarm` (`tillr view alarms` exit `1`) reserved for probe errors (`q.Error != ""`) and all-profiles-closed holds.

---

## What this does not do

- Switches away from an active profile on a failed quota command (`q.Error != ""`) to a strictly open lower-ranked profile, but never switches to a profile with a failed, stale, or missing reading. It still does not switch profiles on infrastructure failures (`AttemptInfrastructure`), stale or missing quota commands (`!QuotaFresh`), adapter preflight refusals (`AttemptRefused`), or worker run failures.
- Does not use timers, cooldowns, sleeps, or reopen headroom math when switching back to a higher-ranked profile.
- Does not filter `ActiveSeatBackends` against a repository `seats.json` catalog.
- Does not resume a harness session ID or transcript across different backends or model routes.

---

## Why it's this way

Per [`decision-provenance-review.md`](../tillr/decision-provenance-review.md#6-how-this-stops-happening), [`R-QPS1`](#R-QPS1), [`OQ-QPS1`](#OQ-QPS1), and [`OQ-QPS2`](#OQ-QPS2) are **owner rulings** quoting the owner's dated words verbatim; [`D-QPS1`](#D-QPS1)–[`D-QPS7`](#D-QPS7) are **designer's decisions** from an operator request that the owner may overturn.

| ID | Ruling / Decision | Date | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="R-QPS1"></a>`R-QPS1` | **Owner ruling:** *"use a claude involved profile until the quota runs out, then autoswitch to something else when it runs out, then back to the claude profile when it is back. and this should be generic enough for any sub with a quota, agy, openai/codex, etc."* | 2026-11-27, owner | Authorizes whole-profile switching on subscription quota closure and reopen across any subscription adapter, while preserving [`D-JL24`](./tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) (no fallbacks on failure) and per-user profile storage (`D-DSP10`/`D-DSP11` in [`tillr-seat-profiles.md`](../design/tillr-seat-profiles.md#decision-ledger)). |
| <a id="OQ-QPS1"></a>[`OQ-QPS1`](#OQ-QPS1) | **Owner ruling (option A):** *"option B for 2. don't do any fancy math. if there's quota, use it. 1. A for sure"* | 2026-11-28, owner | A single-worker run paused mid-attempt in `quota_pauses` with committed or uncommitted work clears `quota_pauses`, mints a fresh `session-id`, and starts again at once on the new profile's backend keeping the lane's files and commits intact. |
| <a id="OQ-QPS2"></a>[`OQ-QPS2`](#OQ-QPS2) | **Owner ruling (option B):** *"option B for 2. don't do any fancy math. if there's quota, use it. 1. A for sure"* | 2026-11-28, owner | Switching back uses no timer and no reopen headroom: a higher-ranked profile retakes control as soon as fresh readings show every window strictly below `1 - b.Reserve`. |
| <a id="D-QPS1"></a>`D-QPS1` | **Designer's decision (from an operator request); the owner may overturn this.** Ordered distinct profile lists resolved across the seven start-default rungs with upfront full-list validation at startup, `--check`, and pass-boundary reload. | 2026-11-27, designer; revised 2026-11-28 | Prevents discovering a missing, held, or malformed fallback profile hours later when the primary subscription runs out. |
| <a id="D-QPS2"></a>`D-QPS2` | **Designer's decision (from an operator request); the owner may overturn this.** Vendor-neutral `quota` argv and `RefusedWindow` contracts, `QuotaPoolKey` (`quota_group` or canonical `quota` argv), single probe per pool retained across all listed profiles, and simultaneous pool closure/pause. | 2026-11-27, designer | Eliminates redundant probes across backends sharing one subscription account and keeps bypassed profiles' quota rows refreshed for automatic switch-back. |
| <a id="D-QPS3"></a>`D-QPS3` | **Designer's decision (from an operator request); the owner may overturn this.** Switch away on verified quota closure (`w.Fraction >= 1 - b.Reserve` or unexpired `backend_windows`) or an active backend's failed quota probe (`q.Error != ""`), never to a profile whose reading failed, is stale, or is missing, and never on infrastructure failures, adapter refusals, or run failures; keep index `0` in force with `backend-window` alarm when all profiles are closed. | 2026-11-27, designer | Avoids holding dispatch on a profile whose probe failure has blocked the active backend while preserving strict-open checks when a failed quota probe triggered the switch. |
| <a id="D-QPS4"></a>`D-QPS4` | **Designer's decision (from an operator request); the owner may overturn this.** Require a fresh error-free post-reset reading (`QuotaFresh` with `q.Error == ""`) across every window before switching back; wall-clock passage past `reset_at` alone never reopens a quota-probed backend. | 2026-11-27, designer; revised 2026-11-28 | Avoids switching back into a still-closed secondary window (such as `seven_day`) or an unverified reset. |
| <a id="D-QPS5"></a>`D-QPS5` | **Designer's decision (from an operator request); the owner may overturn this.** Leave live runs undisturbed, resolve unclaimed workflow nodes by seat, never cross-resume transcripts (`seat-changed` fresh session on `HeadSHA`), key `last_designers` by `(document, backend, route)`, and scope `SeatEscalation` by `profile`. | 2026-11-27, designer; revised 2026-11-28 | Keeps active turns intact across switches and preserves warm designer desks and per-profile escalation ladders. |
| <a id="D-QPS6"></a>`D-QPS6` | **Designer's decision (from an operator request); the owner may overturn this.** Emit `drain.profile-switched`, populate `PolicyState` switch/bypass fields, surface them across loop logs, `tillr drain policy`, `tillr view status`, and Observatory, and classify bypassed profiles as `waits on work` rather than `alarm`. | 2026-11-27, designer; revised 2026-11-28 | Makes active fallback state auditable without firing continuous `tillr view alarms` exit `1` during healthy fallback operation. |
| <a id="D-QPS7"></a>`D-QPS7` | **Designer's decision (from an operator request); the owner may overturn this.** Sequenced delivery into five slices (profile list + validation, quota pools, switching + session safety, read surfaces, mid-run `quota_pauses` handoff). | 2026-11-27, designer; revised 2026-11-28 | All five slices landed (`40a6ef03fa9c`, `83d111864e1f`, `b66f99ad3989`, `67086b705273`, `37dc7d0a920f`, `ee4d4c67f8fb`). |
