---
title: "A single-flight sampler in tillr-drain loop times read faces into drain.read-face-timing so read faces stay read-only — Companion Build Plan"
author: "Agent"
date: 2026-12-02
updated: 2026-12-08
status: accepted
stage: BUILT
stage-since: 2026-12-08
tags: [tillr, watch, drain, alerting, performance, contracts, design, plan]
depends-on:
  - tillr-read-face-timing.md
planning-actions: none
summary: "Companion build plan for tillr-read-face-timing.md declaring two concrete build tasks: rft1 (single-flight drain loop sampler and drain.read-face-timing event, built on main in c857afb9) and rft2 (live-baseline-calibrated watch rules and rule tests, built on main in 5f868cfa using the 2026-12-06 live baseline in 2ac5fbaa) with zero open questions. Both the design and this plan were verified against 5f868cfaaafe and stamped BUILT on 2026-12-08."
vantage:
  status-chip: true
---

# A single-flight sampler in `tillr-drain loop` times read faces into `drain.read-face-timing` so read faces stay read-only — Companion Build Plan

**Design:** [`tillr-read-face-timing.md`](./tillr-read-face-timing.md) | **Design stamped at:** `5796bab7520218892ca7c0d4ec5aa47339b0b5f0`

## Tasks

### Task rft1: Single-flight read-face sampler and `drain.read-face-timing` event in `tools/tillr-drain`

*(Landed in `c857afb9`.)*

Implement Slice 1 (`D-RFT1`, `D-RFT2`, `D-RFT3`, and `D-RFT6` in the [Decision Ledger](./tillr-read-face-timing.md#decision-ledger); [§2](./tillr-read-face-timing.md#2-who-measures-and-why-not-the-face-itself-or-the-observatory), [§3.1](./tillr-read-face-timing.md#31-execution-isolation-and-concurrency-d-rft2), [§3.2](./tillr-read-face-timing.md#32-the-event-drainread-face-timing-d-rft3), and [§5.1](./tillr-read-face-timing.md#51-two-slices-d-rft6)) across a new package `tools/tillr-drain/internal/readfacetiming`, [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go), [`tools/tillr-drain/drain/storelog_bridge.go`](../../tools/tillr-drain/drain/storelog_bridge.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/post_landing.go`](../../tools/tillr-drain/drain/post_landing.go), and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), keeping `tools/tillr-drain` `TestArchitecture` green (no new domain `.go` file in `tools/tillr-drain/drain/` — new code goes in `tools/tillr-drain/internal/readfacetiming`, `*_bridge.go` and `*_aliases.go` files hold only type aliases, re-exports, and forwarding wrappers of at most 10 lines, and `struct Loop` stays under its field and mutex ceilings). Register `drain.read-face-timing` (`ReadFaceTimingKind`, object type `read_face`, object id `<face>`) in `storelog` and the event contract manifest; run one background single-flight sampler goroutine from `Loop.Run` (outside `pollOnly` and `ownerMigrationItem`, joined on shutdown alongside `stopSync`/`stopGC`/`stopCIWatch`, never holding loop/restart locks or store transactions during subprocess execution); resolve sibling binaries from `os.Executable()`'s directory with no `PATH` fallback; default to `["drain.why"]` invoked as `<tillr-drain> why --store <store> --root <root> [--policy <policy>] --json` (omitting `--lanes`, `--questions-cmd`, and `--questions-index`); wait `30s` after start and `5m` after each cycle finishes; count and discard stdout, cap stderr at 4 KiB, enforce a `10m` deadlock ceiling (ending the child's process group with `exit_code = 124` and `timed_out = true`), write nothing when interrupted by loop shutdown, and compute `median12_wall_ms` inside the single short `WriteTx` over at most the 11 newest earlier successful samples using `INDEXED BY events_by_object`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./eventcontract && go -C tools/tillr-drain test ./internal/readfacetiming ./internal/storelog && go -C tools/tillr-drain test ./drain -run 'TestReadFace' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `drain.read-face-timing` (`ReadFaceTimingKind`) is registered in `tools/tillr-drain/internal/storelog/events.go` (re-exported in `tools/tillr-drain/drain/storelog_bridge.go`) and listed in `tools/tillr/eventcontract/contract.json`; events use object type `read_face`, object id `<face>`, and payload fields `face`, `wall_ms`, `exit_code`, optional `timed_out` (present and `true` only on the `10m` ceiling), `output_bytes`, `event_head_seq`, `wal_bytes` (`0` if absent), optional `median12_wall_ms`, and optional `error` (trimmed, at most 512 bytes, present only on failure).
  - **c2:** `tools/tillr-drain/internal/readfacetiming` implements the single-flight sampler wired into `Loop.Run` (outside every scheduling pass, loop/restart lock, and store transaction), resolving sibling executables from the loop executable's directory with no `PATH` fallback, defaulting to `drain.why` with `--store`, `--root`, optional `--policy`, and `--json` (without `--lanes`, `--questions-cmd`, or `--questions-index`), waiting `30s` initially and `5m` after each cycle completes, returning immediately without arming a timer when the face list is empty, counting/discarding stdout, capping stderr at 4 KiB, terminating the child's process group on `10m` ceiling (`exit_code = 124`, `timed_out = true`) or shutdown, writing no event when interrupted by loop shutdown, and printing `drain: could not publish read-face timing for <face>: <err>` on stderr if the event append fails.
  - **c3:** The rolling median query reads at most the 11 newest earlier successful (`exit_code == 0`) samples for the face via `events INDEXED BY events_by_object` inside the same short write transaction as the append, emits `median12_wall_ms` (floor mean of the 6th and 7th sorted values of the 12 successful samples) starting on the 12th successful sample, and excludes failed/timed-out samples from the median.
  - **c4:** Unit and loop tests verify that the read face itself writes nothing to the store, a slow child never overlaps the next sample, an empty face list exits cleanly, the median appears on the 12th successful sample and ignores failures, loop shutdown during a sample kills the child process group and writes no event, `EXPLAIN QUERY PLAN` confirms `events_by_object` is used for the median query, and `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task rft2: Calibrated `read-face-slow.toml` watch rules and rule tests in `tools/tillr-watch`

*(Landed in `5f868cfa`.)*

Implement Slice 2 (`D-RFT4`, `D-RFT5`, and `D-RFT6` in the [Decision Ledger](./tillr-read-face-timing.md#decision-ledger); [§4.2](./tillr-read-face-timing.md#42-measure-then-set-the-threshold-d-rft4-d-rft5), [§4.3](./tillr-read-face-timing.md#43-the-rules-d-rft4), and [§5.1](./tillr-read-face-timing.md#51-two-slices-d-rft6)) across a new shipped rule file `tools/tillr-watch/rules/read-face-slow.toml`, a new rule test file `tools/tillr-watch/read_face_slow_rule_test.go`, [`tools/tillr-watch/internal/wire/wire.go`](../../tools/tillr-watch/internal/wire/wire.go), and [`tools/tillr-watch/triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go) (following [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) and [`tools/tillr-watch/fast_gate_slow_rule_test.go`](../../tools/tillr-watch/fast_gate_slow_rule_test.go), automatically embedded by [`tools/tillr-watch/shipped_rules.go`](../../tools/tillr-watch/shipped_rules.go)). Use the live `drain.read-face-timing` baseline recorded below (collected from the live store via `tillr-view events --store .tillr/state.db --since 630000`, never raw SQL, because lane workers do not have direct read access to the live store), compute `T_median_ms` and `T_sample_ms` using the [§4.2](./tillr-read-face-timing.md#42-measure-then-set-the-threshold-d-rft4-d-rft5) formulas rounded up to whole seconds, and record the measurement date, sample count, `event_head_seq` and `wal_bytes` ranges, percentiles, and resulting thresholds in the comments above the calibrated rules.

**Recorded live baseline (`drain.why`, measured 2026-12-06 via `tillr-view events --store .tillr/state.db --since 630000`):**

| Field | Measured value |
| :--- | :--- |
| Measurement date & UTC window | `2026-12-06` (`2026-12-06T16:49:09.485Z` to `2026-12-06T19:03:47.231Z`) |
| Face | `drain.why` (only face sampled in the live store) |
| Sample count | `24` consecutive successful (`exit_code == 0`) samples (event seqs `634016..639062`) |
| Computed `median12_wall_ms` count | `24` (range `13177..17328` ms; `max_median12_ms = 17328` ms) |
| Trunk landings spanned | `12` `land.landing` events within seqs `634016..639062` |
| `event_head_seq` range | `634015..639061` |
| `wal_bytes` range | `290645432..290645432` (290,645,432 bytes) |
| `wall_ms` percentiles (nearest-rank, matching `tools/tillr-view/performance.go`) | `min = 11209` ms, `p50 = 17060` ms (middle-two mean `17140` ms), `p95 = 41634` ms, `max = 46070` ms |
| `T_median_ms` ([§4.2](./tillr-read-face-timing.md#42-measure-then-set-the-threshold-d-rft4-d-rft5)) | `ceil(max(2.0 * 17060, 1.5 * 17328) / 1000) * 1000 = 35000` ms (`35 s`; identical `35000` ms using `p50 = 17140` ms) |
| `T_sample_ms` ([§4.2](./tillr-read-face-timing.md#42-measure-then-set-the-threshold-d-rft4-d-rft5)) | `ceil(max(2.0 * 41634, 1.5 * 46070) / 1000) * 1000 = 84000` ms (`84 s`) |

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rft1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-watch test . -run 'TestReadFaceSlow|TestShippedRules|TestShippedRuleReceiversMatchAlertTriageDesign' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-watch/rules/read-face-slow.toml` defines the three `core` rules reading `drain.read-face-timing`, grouped by `face`, delivering with mandatory `[rule.delivery]` (`remediation` and `receiver`, matching `tools/tillr-watch/rules/fast-gate-slow.toml`) and no automatic remedy: `read-face-median-slow` (`warning`, window `24h`, fires when `exit_code == 0` and `median12_wall_ms > T_median_ms`, clears when `median12_wall_ms <= T_median_ms`), `read-face-sample-slow` (`warning`, window `1h`, fires when `exit_code == 0` and `wall_ms > T_sample_ms`, clears as the slow sample ages out), and `read-face-failed` (`high`, no window, fires on `exit_code != 0`, clears when a later sample exits `0`), with guidance rendering the subject and `wall_ms`, `median12_wall_ms`, `wal_bytes`, `event_head_seq`, and `error`.
  - **c2:** `T_median_ms` (`35000`) and `T_sample_ms` (`84000`) are set strictly from the 2026-12-06 live `drain.read-face-timing` baseline recorded above (24 consecutive successful live samples for `drain.why` with 24 computed medians and 12 trunk landings, read via `tillr-view events`, never raw SQL), and the comment above each calibrated rule records the measurement date, sample count, `event_head_seq` and `wal_bytes` ranges, percentiles, and resulting thresholds (with no guessed placeholders).
  - **c3:** `tools/tillr-watch/internal/wire/wire.go` mirrors `ReadFaceTimingKind = "drain.read-face-timing"`, `tools/tillr-watch/triage_cutover_test.go` (`TestShippedRuleReceiversMatchAlertTriageDesign`) registers the three new shipped rules and updated counts, and `tools/tillr-watch/read_face_slow_rule_test.go` verifies that all three shipped rules load cleanly, fire and hold at each threshold boundary, clear on recovery (including window age-out for `read-face-sample-slow`), and keep episodes separate per `face`.
  - **c4:** `tillr watch lint` (or equivalent shipped-rule load test), `TestReadFaceSlow*`, `TestShippedRuleReceiversMatchAlertTriageDesign`, `just format`, and `just pack-sync` pass.
