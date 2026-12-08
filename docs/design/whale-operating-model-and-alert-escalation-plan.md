---
title: "First-class whale operating model, binary alert remediation, and unified operator briefing — Companion Build Plan"
author: "Agent"
date: 2026-12-03
updated: 2026-12-08
status: accepted
stage: BUILT
stage-since: 2026-12-08
tags: [tillr, whale, operator, watch, alerting, escalation, design, plan]
depends-on:
  - whale-operating-model-and-alert-escalation.md
  - ../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md
  - ../reference/load-invariant-test-budgets-and-slowness-profiling.md
  - ./operator-decisions-inside-tillr.md
planning-actions: none
summary: "Companion build plan for whale-operating-model-and-alert-escalation.md declaring six concrete build tasks (wo-b1 through wo-b6): all six tasks landed on main (wo-b1 in 1f329dfe, wo-b2 in f8a45056 with later adjustment in 4ab491a9, wo-b3 in 7bf81cd8, wo-b4 in 8b63764c, wo-b5 in 4f08cc4c/c033b009/585d4c62, and wo-b6 in 0ad00dc6). Both the design and this plan were verified against 571eea12bc08 and stamped BUILT on 2026-12-08."
vantage:
  status-chip: true
---

# First-class whale operating model, binary alert remediation, and unified operator briefing — Companion Build Plan

**Design:** [`whale-operating-model-and-alert-escalation.md`](./whale-operating-model-and-alert-escalation.md) | **Design stamped at:** `434760ccf2dc2f34497361efe43c1b8c333de907`
**Tree surveyed at:** `571eea12bc08` (2026-12-08)

All six tasks are built on `main`: `wo-b1` (`1f329dfe`, `tillr operator contract [--json]`), `wo-b2` (`f8a45056`, mandatory binary `delivery.remediation`, liveness lint, and shipped-rule reclassification; `4ab491a9` later removed backend-closure from `isLivenessRule` and returned `drain-backend-closed` to `auto-item` / `triage`), `wo-b3` (`7bf81cd8`, deduplicated `auto-item` filer wired to quiet/re-wake and auto-settle), `wo-b4` (`8b63764c`, three-rung out-of-band escalation ladder), `wo-b5` (`4f08cc4c`, `c033b009`, `585d4c62`, read-only `tillr operator brief [--json]`), and `wo-b6` (`0ad00dc6`, native repeated-tool-call stall detector and zero-script handoff).

## Tasks

### Task wo-b1: Ship versioned, repo-agnostic whale operating contract CLI (`tillr operator contract [--json]`)

*(Landed in `1f329dfe`.)*

Implement [`D-WO1`](./whale-operating-model-and-alert-escalation.md#D-WO1) and owner ruling [`OQ-WO3`](./whale-operating-model-and-alert-escalation.md#OQ-WO3) ([§2](./whale-operating-model-and-alert-escalation.md#2-versioned-repo-agnostic-whale-operating-contract-d-wo1)) in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) (following the built-in noun pattern in [`tools/tillr-cli/doctor.go`](../../tools/tillr-cli/doctor.go) and [`tools/tillr-cli/notify.go`](../../tools/tillr-cli/notify.go), reading the build stamp from [`tools/tillr/buildstamp`](../../tools/tillr/buildstamp)). Register `operator` as a built-in noun in `tools/tillr-cli`, implement read-only `tillr operator contract [--json]` embedding `contract_version = 1`, `tillr_build_sha`, a deterministic `content_hash`, and all six normative sections (`authority`, `triage_order`, `priority_rules`, `direct_vs_file`, `owner_escalation`, `standing_invariants`), keep the contract strictly repo-agnostic and language-agnostic (only tillr nouns, zero Go/Rust/Python/`*.test`/host-path tokens), and keep the pack mirror synced via `just pack-sync`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-cli test . && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `operator` is registered in `nouns` in `tools/tillr-cli/main.go` and `tillr operator --help` / `tillr operator contract --help` document the command surface cleanly.
  - **c2:** `tillr operator contract --json` emits valid JSON containing `contract_version` (`1`), `tillr_build_sha`, deterministic `content_hash`, and all six normative sections (`authority`, `triage_order`, `priority_rules`, `direct_vs_file`, `owner_escalation`, `standing_invariants`) matching [§2.2](./whale-operating-model-and-alert-escalation.md#22-normative-contents-of-the-contract), and `tillr operator contract` (without `--json`) renders the same six sections in human-readable text.
  - **c3:** Unit tests verify `content_hash` determinism, schema completeness, and the absence of language-specific or host-specific tokens (such as `go test`, `*.test`, `/proc`, `python`, or `cargo`) in both text and JSON output.
  - **c4:** `just format` and `just pack-sync` pass with the pack mirror updated in the same commit.

### Task wo-b2: Add mandatory binary `delivery.remediation` schema, liveness lint, and shipped rule reclassification

*(Landed in `f8a45056`; later adjusted in `4ab491a9` to remove backend-closure from `isLivenessRule` and return `drain-backend-closed` to `auto-item` / `triage`.)*

Implement [`D-WO2`](./whale-operating-model-and-alert-escalation.md#D-WO2) ([§3.1](./whale-operating-model-and-alert-escalation.md#31-mandatory-binary-deliveryremediation-declaration-d-wo2)) across [`tools/tillr/watch/rules.go`](../../tools/tillr/watch/rules.go), [`tools/tillr/watch/rule_schema.go`](../../tools/tillr/watch/rule_schema.go), [`tools/tillr/watch/receiver.go`](../../tools/tillr/watch/receiver.go), [`tools/tillr/watch/lint.go`](../../tools/tillr/watch/lint.go), [`tools/tillr/watch/lint_rules.go`](../../tools/tillr/watch/lint_rules.go), [`tools/tillr-watch/lint.go`](../../tools/tillr-watch/lint.go), and all shipped rule files under [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/). Add mandatory `remediation = "auto-item" | "escalate"` to `watch.Delivery`, refuse missing or unknown values in `LoadRuleDocument` / `LoadRuleLayers` and `tillr watch lint` rather than silently defaulting, enforce the liveness lint guard refusing `remediation = "auto-item"` on loop-liveness, store-availability, backend-closure, or trunk-proof-stall rules, derive routing from `remediation` (retiring the drifted `foreground` default), and reclassify all 62 shipped rules (the 60 rules listed in [§3.1](./whale-operating-model-and-alert-escalation.md#31-mandatory-binary-deliveryremediation-declaration-d-wo2) — 26 `auto-item` and 34 `escalate` — plus `drain-settled-decision-conflict` and `trunk-proof-never-green`, both `escalate`, for 26 `auto-item` and 36 `escalate`).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch && go -C tools/tillr-watch test . -run 'TestLint|TestShipped|TestTriage' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `watch.Delivery` in `tools/tillr/watch/rules.go` parses `remediation` from `[rule.delivery]` with closed vocabulary `"auto-item"` and `"escalate"`; `LoadRuleDocument`, `LoadRuleLayers`, and `tillr watch lint` reject missing or unknown values with a clear diagnostic naming the rule and valid values.
  - **c2:** `tillr watch lint` refuses any rule reading loop liveness, store availability, backend closure, or trunk-proof stall events with `remediation = "auto-item"`, requiring `remediation = "escalate"`.
  - **c3:** Routing derives from `delivery.remediation` (`escalate` routes out-of-band to `operator-session` and never enters `SeatTriage` or the ordinary queue; `auto-item` routes to the auto-item/triage pipeline with receiver-liveness fallback per [`D-AT13`](../reference/tillr-alert-triage-seat.md#D-AT13)–[`D-AT15`](../reference/tillr-alert-triage-seat.md#D-AT15)).
  - **c4:** All 62 shipped rules under `tools/tillr-watch/rules/` declare explicit `remediation` (26 `auto-item` and 36 `escalate`, correcting `drain-backend-closed`, `drain-store-busy`, `trunk-proof-lag`, `trunk-proof-stalled`, `run-adapter-fault`, `run-model-timeout`, `drain-settled-decision-conflict`, and `trunk-proof-never-green` to `escalate`, and `drain-item-fifth-attempt`, `gate-fail-then-pass`, `drain-repeated-refusal`, and `land-repeated-squash-conflicts` to `auto-item`) and pass `tillr watch lint`, unit tests, `just format`, and `just pack-sync`.

### Task wo-b3: Build deduplicated `auto-item` filer in `tillr-drain` wired to `D-TW-AF1`–`D-TW-AF5` and `D-TB6`

*(Landed in `7bf81cd8`.)*

Implement [`D-WO3`](./whale-operating-model-and-alert-escalation.md#D-WO3), [`D-WO6`](./whale-operating-model-and-alert-escalation.md#D-WO6), and owner ruling [`OQ-WO1`](./whale-operating-model-and-alert-escalation.md#OQ-WO1) ([§3.2](./whale-operating-model-and-alert-escalation.md#32-auto-item-filing-and-quiet-re-wake-lifecycle-d-wo3) and [§6](./whale-operating-model-and-alert-escalation.md#6-alignment-with-existing-designs-d-wo6)) across [`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go), [`tools/tillr/watch/links.go`](../../tools/tillr/watch/links.go), [`tools/tillr/watch/triage.go`](../../tools/tillr/watch/triage.go), [`tools/tillr-drain/internal/triage/`](../../tools/tillr-drain/internal/triage/), and thin wiring in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/). Respect `tools/tillr-drain` `TestArchitecture` rules: add no new domain `.go` file in `tools/tillr-drain/drain/` (place new domain logic in an `internal/<pkg>` package), keep any `*_bridge.go` or `*_aliases.go` file to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Keep `tillr-watch` purely observational ([`R-AW2`](../reference/tillr-watch-alert-workflow.md#R-AW2)) and make `tillr-drain` the sole writer filing one deduplicated item per `(rule_id, subject_key)` via `--dedup-key` (`watch:<rule_id>:<subject_key>`, or `slow-check-<slug>` for [`D-TB6`](../reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6) drift items) for deterministic `auto-item` rules with a structured filing template while reserving `SeatTriage` for diagnostic rules; enforce [`D-OD8`](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand) consumer-repo safety; and stop settling `auto-item` alerts on filing so [`D-TW-AF2`](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF2) keeps them quiet while moving in `in-queue`, re-wakes immediately on block/stall/close/missing/recurrence, and [`D-TW-AF5`](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) auto-settles on landing.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** wo-b2, item-tillr-watch-alert-dedup-and-reminder-lifecycle-b3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/triage && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tillr-watch` performs zero item creation or fault mutation; on each drain pass, `tillr-drain` checks open unlinked `auto-item` episodes for an existing non-terminal item matching `dedup_key = "watch:" + rule_id + ":" + subject_key` (or `slow-check-<slug>` for `D-TB6` drift rules), linking and appending evidence when one exists and otherwise filing directly from the rule's structured template (for deterministic rules) or dispatching `SeatTriage` (for diagnostic rules).
  - **c2:** When an `auto-item` rule reports a defect in tillr itself inside a consumer repository without tillr source, `tillr-drain` refuses to file an unbuildable code item and promotes the episode to Rung 2 `escalate` with the concrete `D-OD8` remedy command; when filing fails due to busy store or closed backend, the alert remains open and unlinked (never quiet or settled).
  - **c3:** Linking or filing an item for an `auto-item` episode does not settle the alert (superseding [`D-AT7`](../reference/tillr-alert-triage-seat.md#D-AT7)); while the linked item progresses in `in-queue`, `D-TW-AF2` keeps live wakes quiet, immediately re-waking on `blocked`, `stalled`, `not-started` past `10m`, `closed`, `missing`, or post-landing recurrence, and `D-TW-AF5` auto-settles once the fix lands and the condition clears.
  - **c4:** Integration tests cover deduplicated filing, link-to-existing-item reuse, consumer-repo promotion, quiet-while-moving, every re-wake trigger, and post-landing auto-settlement; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task wo-b4: Implement three-rung out-of-band escalation ladder for meta-alarms

*(Landed in `8b63764c`.)*

Implement [`D-WO4`](./whale-operating-model-and-alert-escalation.md#D-WO4) and owner ruling [`OQ-WO2`](./whale-operating-model-and-alert-escalation.md#OQ-WO2) ([§4](./whale-operating-model-and-alert-escalation.md#4-out-of-band-escalation-ladder-for-meta-alarms-d-wo4)) across [`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go), [`tools/tillr/watch/delivery.go`](../../tools/tillr/watch/delivery.go), [`tools/tillr/watch/status.go`](../../tools/tillr/watch/status.go), [`tools/tillr-watch/wait.go`](../../tools/tillr-watch/wait.go), [`tools/tillr-watch/wake.go`](../../tools/tillr-watch/wake.go), [`tools/tillr-cli/notify.go`](../../tools/tillr-cli/notify.go), [`tools/tillr-drain/fixer/fixer.go`](../../tools/tillr-drain/fixer/fixer.go), [`tools/tillr-view/alerts.go`](../../tools/tillr-view/alerts.go), and thin wiring in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/). Respect `tools/tillr-drain` `TestArchitecture` rules: add no new domain `.go` file in `tools/tillr-drain/drain/` (place new drain logic in `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Wire Rung 1 express `fixer-main-*` correlation for trunk-red check failures, Rung 2 immediate `operator-session` structured wake bypassing `last_reminder_batch_at` for non-trunk `escalate` rules or Rung 1 fixer stalls/blocks/proof-stalls (`fixer_start_grace = 10m`, `fixer_stall_after = 30m`), and Rung 3 owner escalation (`escalated_to = "owner"`, `watch.alert.escalated` with `rung: 3`, and `tillr notify` dispatch with primary evidence and real options, never `"Please run X"`) on direct owner-only obstacles or breached wall-clock bounds (`loop_down_owner_bound = 15m`, `whale_escalation_bound = 30m`, `trunk_red_owner_bound = 2h`), with per-`(alert_id, rung)` idempotency in a single SQLite transaction.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** wo-b2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch && go -C tools/tillr-watch test . -run 'TestWake|TestStatus|TestUnsettled' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./fixer && go -C tools/tillr-view test . -run '^TestAlerts' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Trunk-red check failures with a healthy loop correlate to Rung 1 express `fixer-main-*` (rank `000`, express capacity, ordinary queue parked on `trunk-broken`) and keep the whale quiet while the fixer starts within `fixer_start_grace` (`10m`) and makes progress within `fixer_stall_after` (`30m`).
  - **c2:** Any non-trunk `escalate` rule, any `trunk-proof-lag` / `trunk-proof-stalled` alarm, or any Rung 1 fixer that exceeds `fixer_start_grace` / `fixer_stall_after` or becomes `blocked`/faulted promotes to Rung 2 and emits an immediate `Pending` wake on `operator-session` (bypassing `last_reminder_batch_at`) carrying `escalation_rung: 2`, `alert_id`, `rule_id`, `trunk_status`, `active_fixers`, `remedy_command` (when `D-OD8` applies), and the `tillr operator brief --json` pointer.
  - **c3:** Direct owner-only obstacles (`D-OD13` `obstacle-access`, `OBSTACLE: owner` after `NEXT-ACTOR: owner`) or zero progress / no whale attached past `loop_down_owner_bound` (`15m`), `whale_escalation_bound` (`30m`), or `trunk_red_owner_bound` (`2h`) promote to Rung 3 (`escalated_to = "owner"`, `watch.alert.escalated` with `rung: 3` and `reason`), surface in Observatory `#/alerts`, and dispatch via `tillr notify` with primary evidence and concrete options (never `"Please run X"`).
  - **c4:** Escalation transitions are idempotent per `(alert_id, rung)` inside a single SQLite write transaction (zero duplicate Rung 2/Rung 3 notices across repeated evaluation passes, resetting cleanly on episode reopen per `D-TW-AF1`); unit/integration tests, `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task wo-b5: Implement unified read-only whale briefing command (`tillr operator brief [--json]`)

*(Landed in `4f08cc4c`, `c033b009`, and `585d4c62`.)*

Implement [`D-WO5`](./whale-operating-model-and-alert-escalation.md#D-WO5) and owner ruling [`OQ-WO3`](./whale-operating-model-and-alert-escalation.md#OQ-WO3) ([§5](./whale-operating-model-and-alert-escalation.md#5-unified-machine-readable-whale-briefing-surface-d-wo5)) in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) composing read-only state from [`tools/tillr/store`](../../tools/tillr/store), [`tools/tillr/watch/status.go`](../../tools/tillr/watch/status.go), [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go), [`tools/tillr-drain/workers.go`](../../tools/tillr-drain/workers.go), [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go), [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go), [`tools/tillr-view/alerts.go`](../../tools/tillr-view/alerts.go), Git refs, and OS process state. Expose `tillr operator brief [--json]` opening `.tillr/state.db` read-only with no write locks (`< 500ms` p95 target), emitting the `schema_version = 1` JSON object in [§5.2](./whale-operating-model-and-alert-escalation.md#52-machine-readable-json-schema-schema_version-1) (or human-readable summary in exact `triage_order`), handling fresh empty stores cleanly with exit `0` and non-null empty arrays (`[]`), and degrading cleanly with exit `2` when `.tillr/state.db` cannot be opened or queried within `2s`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** wo-b1, wo-b2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-cli test . && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tillr operator brief --json` opens `.tillr/state.db` strictly read-only (never taking write locks or running schema migrations) and emits `schema_version: 1`, `contract_version: 1`, `generated_at`, `event_head_seq`, `loop`, `trunk` (including `active_fixers`), `capacity`, `workers`, `queue` (`counts` and `bottlenecks`), `alerts` (`live_unsettled_count`, `historical_unsettled_count`, `escalated`, `auto_items`), `authority_queue` (`owner_waits` from `D-OD13`/`OBSTACLE: owner` and `whale_actions` from `D-OD8` invariant remedies), and `wasted_work_1h` computed from stored `events`.
  - **c2:** Human-readable `tillr operator brief` renders sections in exact `triage_order` ([§2.2](./whale-operating-model-and-alert-escalation.md#22-normative-contents-of-the-contract)); on a fresh repository with an empty store and zero alerts, `tillr operator brief --json` exits `0` with zeroed counts, `[]` for all array fields (never `null`), and `trunk.health` set to `"green"` when `refs/tillr/green == HEAD` (else `"unproved"`).
  - **c3:** When `.tillr/state.db` is locked or unreadable beyond `2s`, `tillr operator brief --json` exits with code `2` and emits the same top-level JSON schema with `loop.store_healthy = false`, `loop.store_error` populated, and store-independent fields (`trunk.tip_sha`, `trunk.green_sha`, OS `workers`) populated from Git and OS process state.
  - **c4:** Tests verify full schema output on a populated store (meeting the `< 500ms` target), empty-store output, locked/unreadable degraded exit-`2` output, and read-only enforcement; `just format` and `just pack-sync` pass.

### Task wo-b6: Add native repeated-tool-call stall detector and retire external `attended-drain` stopgap scripts

*(Landed in `0ad00dc6`.)*

Implement the stopgap retirement in [`D-WO1`](./whale-operating-model-and-alert-escalation.md#D-WO1) ([§2.3](./whale-operating-model-and-alert-escalation.md#23-retiring-external-stopgap-scripts)) across [`tools/tillr-run/wall.go`](../../tools/tillr-run/wall.go), [`tools/tillr-run/main.go`](../../tools/tillr-run/main.go), [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go), and thin wiring in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/). Respect `tools/tillr-drain` `TestArchitecture` rules: add no new domain `.go` file in `tools/tillr-drain/drain/` (place new drain logic in `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Move language- and harness-agnostic repeated-tool-call stall detection into `tillr-run` / `tillr-drain` (replacing `loop-watch.py`) and verify end-to-end that a fresh whale session operates using only `tillr operator contract`, `tillr operator brief --json`, and `tillr watch wait` with zero external helper scripts (`sample.py`, `report.py`, `loop-watch.py`, `run-keeper-pack.sh`).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** wo-b1, wo-b5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test . -run 'TestWall|TestStall' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-cli test . && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tillr-run` / `tillr-drain` detects repeated identical or non-progressing tool-call loops in a language- and harness-agnostic way (reading normalized run events rather than inspecting language-specific binaries or `/proc`), recording a structured stall event and stopping the stuck run cleanly without killing unrelated processes.
  - **c2:** `tillr operator brief --json` and native `tillr drain` / `tillr-roll` surfaces cover all metrics and lifecycle operations previously provided by `sample.py`, `report.py`, `loop-watch.py`, and `run-keeper-pack.sh` without requiring any external Python or shell wrapper scripts.
  - **c3:** Integration tests verify a simulated stuck worker triggers native repeated-tool-call stall detection and a fresh whale handoff runs end-to-end using only `tillr operator contract --json`, `tillr operator brief --json`, and `tillr watch wait`.
  - **c4:** `TestArchitecture`, `just format`, and `just pack-sync` pass.
