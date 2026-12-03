---
title: "Live Drain Capacity and Allocation Changes — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-03
planning-actions: none
depends-on:
  - tillr-live-drain-config.md
summary: "Five-task implementation plan (ld1–ld5) for the remaining unbuilt slices of tillr-live-drain-config.md, all unblocked (Waits on questions: none): runtime config store extensions, unbounded completion queue, and tillr drain config (ld1); express scaling, --pause durable hold, and --wait (ld2); policy set/show, seat_share_epochs, and concurrency caps with four scheduling invariants (ld3); View & Observatory draining visibility and live subprocess controls (ld4); and gate-policy.json pass-boundary reload with drain.settings-refused plus README updates and design graduation (ld5)."
vantage:
  status-chip: true
---

# Live Drain Capacity and Allocation Changes — implementation plan

**Design:** [`tillr-live-drain-config.md`](./tillr-live-drain-config.md)
**Design stamped at:** `e77af395d77161877e3c8b86e1fca9f81cf2887e`
**Tree surveyed at:** `05286fd81cb5` (2026-12-03)

All four open questions ([`OQ-LD1`](./tillr-live-drain-config.md#OQ-LD1)–[`OQ-LD4`](./tillr-live-drain-config.md#OQ-LD4)) are settled in [Section 7 of the parent design](./tillr-live-drain-config.md#7-decision-ledger), so all five tasks (`ld1`–`ld5`) declare `Waits on questions: none` and are ready for dispatch in `After:` order.

## Ground truth on HEAD

Surveyed against `05286fd81cb5`:

- **Already built on HEAD:**
  - `D-LD10` and `D-LD11`: `tillr drain scale --lanes N` / `--max-agents N`, `ordinary_lanes` in `drain_runtime_config`, the `drain.config-changed` event, startup lane-count provenance reporting and fresh-start flag replacement ([`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go)), uniform `TILLR_DRAIN_<OPTION>` and `[drain] <snake_case>` start defaults ([`tools/tillr-drain/loop_options.go`](../../tools/tillr-drain/loop_options.go)), `PolicyState.StartOptions` ([`tools/tillr-drain/internal/policy/policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go)), and keeper `LaunchExtraForAttempt` / `LoopCommand` ([`tools/tillr-drain/keep/keep.go`](../../tools/tillr-drain/keep/keep.go)).
  - `.tillr.toml` reload between passes ([`tools/tillr-drain/drain/settings_reload.go`](../../tools/tillr-drain/drain/settings_reload.go)).
  - Item-owned worktrees from [`tillr-vocabulary.md`](./tillr-vocabulary.md): the loop stages no fixed numbered slot pool at start; `ordinaryAgentSlotOpen` / `claimOrdinaryAgentSlot` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) enforce the ordinary running-agent limit, lowering concurrency stops new claims while in-flight work finishes, and [`tools/tillr-view/lanes.go`](../../tools/tillr-view/lanes.go) + [`LaneStrip.tsx`](../../tools/tillr-view/web/src/components/LaneStrip.tsx) already render a `draining` lane group. Per [Section 1 of the parent design](./tillr-live-drain-config.md#1-the-request-what-is-true-in-the-tree-today-and-how-it-fits-the-vocabulary), the operator-facing config/scale/alloc/policy surfaces and draining visibility carry over cleanly without reviving a fixed slot pool.
  - `tillr drain policy` read face ([`tools/tillr-drain/policy.go`](../../tools/tillr-drain/policy.go)) and `RefreshPolicyWithStore` ([`tools/tillr-drain/internal/policy/policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go), reading `seat_profile` from `drain_runtime_config`).
- **Still unbuilt on HEAD:**
  - Unbounded completion queue in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`completions` is still a fixed-buffer `make(chan runCompletion, max(4, len(cfg.Lanes)*2))`; `D-LD5`), `tillr drain config [--json] [--reset ...]` read/reset face (`D-LD3`, `D-LD6`), and `express_lanes` / `policy_path` / `backend_caps` / `seat_caps` / `work_caps` keys in `drain_runtime_config` plus `seat_share_epochs` schema (`D-LD7`).
  - `tillr drain scale` extensions (`--express M`, `--pause`, `--wait`, `--json`), live express concurrency enforcement, and `--pause` opt-in pausing excess running workers newest-first via session pause with a durable scale-pause hold parallel to `quota_pauses` in [`tools/tillr-drain/drain/quota_continue.go`](../../tools/tillr-drain/drain/quota_continue.go) ([`OQ-LD1`](./tillr-live-drain-config.md#OQ-LD1), `D-LD1`, `D-LD5`).
  - View and Observatory target/active/draining counts with per-lane draining reason (running, paused by scaling, finishing a workflow, holding a candidate) and Observatory controls for lane counts, `--pause`, and caps running drain CLI commands as subprocesses under the Observatory write-access rule ([`OQ-LD4`](./tillr-live-drain-config.md#OQ-LD4), `D-LD1`).
  - `tillr drain policy set <path>` / `policy show`, `policy_path` in `drain_runtime_config`, `drain.policy-refused` event, `seat_share_epochs` epoch-bounded deficit counting (`D-LD7`), and `backend_caps` / `seat_caps` / `work_caps` baseline in the policy file + store overrides + `tillr drain alloc` + the four scheduling invariants (`D-LD8`, [`OQ-LD3`](./tillr-live-drain-config.md#OQ-LD3): in-pass claim counting, parallel children counting in [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go), continuations ahead of fresh starts, and `backend-capped` / `seat-capped` / `work-capped` wait reasons in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go)).
  - Pass-boundary reload of [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) with last-good fallback and `drain.settings-refused` event (`D-LD9`), plus operating docs ([`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md), [`tools/tillr-view/README.md`](../../tools/tillr-view/README.md)) kept in sync with `FacesHelpError` in [`tools/tillr/tillrdocs`](../../tools/tillr/tillrdocs/tillrdocs.go).

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor these repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new domain `.go` file directly in `tools/tillr-drain/drain/` (`drainAllowlist` is frozen; place new helpers under `tools/tillr-drain/internal/<pkg>` with an integer `// tillr-arch: layer=<N> imports=<csv>` comment on `doc.go`), keep any `*_bridge.go` or `*_aliases.go` wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings.
2. **Pack mirror, Go formatting, and `tillrdocs` (`just format` and `just pack-sync`).** Stage any newly created files first, run `just format`, and run `just pack-sync` (verified by `go -C tools/tillr run ./cmd/pack-sync-check`) so the pack mirror and `tools/tillr*` match in the same commit. Never add a Markdown flag table or indented `--flag` list to `tools/*/README.md` (`CheckNoFlagTable` in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)); every documented `tillr drain <face>` must answer `--help` (`FacesHelpError`).
3. **Read-only store compatibility.** Read-only callers ([`tools/tillr-drain/lanestate/read.go`](../../tools/tillr-drain/lanestate/read.go), [`tools/tillr-view/lanes.go`](../../tools/tillr-view/lanes.go), [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go)) open stores without running migrations and must guard queries against new tables or columns using `pragma_table_info` / `sqlite_master` introspection.
4. **Companion stamp stability.** Tasks `ld1` through `ld4` must **not** edit [`tillr-live-drain-config.md`](./tillr-live-drain-config.md); Task `ld5` graduates both [`tillr-live-drain-config.md`](./tillr-live-drain-config.md) and this plan to `stage: BUILT` (`status: implemented`) and refreshes `**Design stamped at:**` in the same commit.

## Tasks

### Task ld1: Runtime config store extensions, unbounded completion queue, and `tillr drain config`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./store -run 'Schema|RuntimeConfig|SeatShareEpoch' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Completion|Scale|Config' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go) adds the `seat_share_epochs` schema (`D-LD7`) and supports the full `drain_runtime_config` key set (`ordinary_lanes`, `express_lanes`, `policy_path`, `backend_caps`, `seat_caps`, `work_caps`; `D-LD3`, `D-LD6`) with `drain.config-changed` events recording previous/new values, source, actor, and loop presence.
  - **c2:** [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) replaces the fixed-buffer `completions` channel with a mutex-guarded unbounded completion queue and wake signal (`D-LD5`) so scaling up while workers are in flight never blocks a finishing worker, while keeping `TestArchitecture` green (`struct Loop` field/mutex ceilings and no new domain `.go` file in `tools/tillr-drain/drain/`).
  - **c3:** [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) and [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go) (plus helper packages under `tools/tillr-drain/internal/` as needed) implement `tillr drain config [--json]` and `tillr drain config --reset [lanes|express|policy|alloc|all]` ([Section 5.2](./tillr-live-drain-config.md#52-precedence-across-startups-tillr-drain-restart-and-tillr-keep) and [Section 5.3](./tillr-live-drain-config.md#53-how-an-operator-reads-the-current-value)), printing each effective value, transition status, and precedence source (`operator`, `.tillr.toml`, `TILLR_DRAIN_*`, or default); `just format` and `just pack-sync` pass.

### Task ld2: Express scaling, `scale --express/--pause/--wait/--json`, and durable scale-pause hold

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ld1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Scale|Express|Pause|Resume' && go -C tools/tillr-drain test ./keep -run 'LoopCommand|Launch' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) (`scaleFace`) and [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go) extend `tillr drain scale` with `--express M` (`M >= 0`), `--pause`, `--wait` (blocking until a running loop acknowledges the target on its next pass, or timing out cleanly while keeping the stored target), and `--json`, requiring at least one of `--lanes`/`--max-agents` or `--express`, and supporting zero as a valid count for either pool (`D-LD1`, `D-LD5`).
  - **c2:** [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) enforce the live `express_lanes` concurrency limit at pass boundaries alongside `ordinary_lanes` under HEAD's item-owned worktrees ([Section 1](./tillr-live-drain-config.md#1-the-request-what-is-true-in-the-tree-today-and-how-it-fits-the-vocabulary)), stopping new claims above the target while letting in-flight work, workflows, and unlanded candidates finish gracefully.
  - **c3:** When `--pause` is passed on a lowered pool while a loop is running ([`OQ-LD1`](./tillr-live-drain-config.md#OQ-LD1), [Section 3.4](./tillr-live-drain-config.md#34-removing-lanes-gracefully-target--active)), excess running workers newest-first receive a bounded session-pause request (`roll.pause_timeout_seconds`) and enter a durable scale-pause hold parallel to `quota_pauses` in [`tools/tillr-drain/drain/quota_continue.go`](../../tools/tillr-drain/drain/quota_continue.go) so they stay dormant until running concurrency drops below the target (or the target is raised) and then resume in place ahead of fresh starts; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task ld3: Policy switching (`policy set`/`show`), `seat_share_epochs`, and concurrency caps

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ld2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy -run 'Policy|Caps|Reload' && go -C tools/tillr-drain test ./drain -run 'Policy|Share|Epoch|Cap|Parallel|Why' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/policy.go`](../../tools/tillr-drain/policy.go), [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), and [`tools/tillr-drain/internal/policy/policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go) add `tillr drain policy set <path>` (validating synchronously, persisting `policy_path` in `drain_runtime_config`, and migrating `PolicyStateFile` once with a warning if found) and `tillr drain policy show`, while pass-boundary policy reload keeps the previous valid policy in force and records `drain.policy-refused` on invalid edits; [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go) (`workerSessionReason`) returns `seat-changed` when a seat's route changed.
  - **c2:** [`tools/tillr-drain/drain/seat_shares.go`](../../tools/tillr-drain/drain/seat_shares.go) records a `seat_share_epochs` row whenever a seat's normalized share map changes and bounds deficit counting to dispatches after that epoch (`D-LD7`), leaving historical `seat_dispatches` rows intact for audit.
  - **c3:** [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go) adds optional baseline `backend_caps`, `seat_caps`, and `work_caps` maps, `tillr drain alloc` manages per-checkout store overrides in `drain_runtime_config` ([`OQ-LD3`](./tillr-live-drain-config.md#OQ-LD3)), and [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go), and [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go) enforce all four scheduling invariants (`D-LD8`: in-pass claim counting, parallel children counting with at least one child allowed when cap >= 1, continuations before fresh starts, and `backend-capped` / `seat-capped` / `work-capped` wait reasons naming the cap, count, and holders); `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task ld4: View and Observatory draining visibility and live controls

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ld2, ld3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test ./... -run 'Lane|Serve|Config|Scale|Alloc|Drain' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr-view/lanes.go`](../../tools/tillr-view/lanes.go) and [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) project `lanes_target`, `express_target`, `lanes_active`, and `lanes_draining` (plus express equivalents) using `pragma_table_info` / `sqlite_master` schema introspection on read-only stores, exposing each draining item/lane with its draining reason (`running`, `paused by scaling`, `finishing a workflow`, or `holding a candidate`) and summarizing effective runtime config in status/header responses ([Section 3.5](./tillr-live-drain-config.md#35-view-observatory-and-why-representation)).
  - **c2:** [`tools/tillr-view/web/src/components/LaneStrip.tsx`](../../tools/tillr-view/web/src/components/LaneStrip.tsx) and the Observatory header/lane-summary UI render draining badges naming what each draining lane is finishing and open live controls for ordinary/express lane counts, `--pause`, and `backend_caps`/`seat_caps`/`work_caps` overrides.
  - **c3:** Observatory write endpoints invoke the drain CLI (`tillr drain scale`, `tillr drain alloc`) as subprocesses while keeping the view server's own SQLite handle read-only ([`OQ-LD4`](./tillr-live-drain-config.md#OQ-LD4)), covered by `tools/tillr-view` tests; `just format` and `just pack-sync` pass.

### Task ld5: `gate-policy.json` pass-boundary reload, operating docs, and design graduation

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ld3, ld4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./redcap ./drain -run 'Policy|Settings|Reload|Refused' && go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check docs/design/tillr-live-drain-config.md docs/design/tillr-live-drain-config-plan.md && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/redcap/policy.go`](../../tools/tillr-drain/redcap/policy.go) and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) hash and reload [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) at pass/landing boundaries (`D-LD9`), keeping the last valid policy in force and recording a `drain.settings-refused` event on malformed edits.
  - **c2:** [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) and [`tools/tillr-view/README.md`](../../tools/tillr-view/README.md) document the new and extended faces (`config`, `alloc`, `policy set`/`show`, extended `scale`, and Observatory capacity/cap controls) without Markdown flag tables so `tillr-docs-check` (`FacesHelpError` and `CheckNoFlagTable`) passes.
  - **c3:** [`docs/design/tillr-live-drain-config.md`](./tillr-live-drain-config.md) and this plan graduate to `stage: BUILT` (`status: implemented`) with refreshed `**Design stamped at:**`, and `TestArchitecture`, `uvx vantage-check`, `just format`, and `just pack-sync` pass.
