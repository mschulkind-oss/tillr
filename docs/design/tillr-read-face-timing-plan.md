---
title: "A single-flight sampler in tillr-drain loop times read faces into drain.read-face-timing so read faces stay read-only — Companion Build Plan"
author: "Agent"
date: 2026-12-02
status: accepted
stage: DECIDED
stage-since: 2026-12-02
tags: [tillr, watch, drain, alerting, performance, contracts, design, plan]
depends-on:
  - tillr-read-face-timing.md
planning-actions: none
summary: "Companion build plan for tillr-read-face-timing.md declaring two concrete build tasks (rft1 for the single-flight drain loop sampler and drain.read-face-timing event, and rft2 for the live-baseline-calibrated watch rules and rule tests) with zero open questions."
vantage:
  status-chip: true
---

# A single-flight sampler in `tillr-drain loop` times read faces into `drain.read-face-timing` so read faces stay read-only — Companion Build Plan

**Design:** [`tillr-read-face-timing.md`](./tillr-read-face-timing.md) | **Design stamped at:** `73be014a95e136ab3e598f2a3cbd97ee58477894`

## Tasks

### Task rft1: Single-flight read-face sampler and `drain.read-face-timing` event in `tools/tillr-drain`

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

Implement Slice 2 (`D-RFT4`, `D-RFT5`, and `D-RFT6` in the [Decision Ledger](./tillr-read-face-timing.md#decision-ledger); [§4.2](./tillr-read-face-timing.md#42-measure-then-set-the-threshold-d-rft4-d-rft5), [§4.3](./tillr-read-face-timing.md#43-the-rules-d-rft4), and [§5.1](./tillr-read-face-timing.md#51-two-slices-d-rft6)) across a new shipped rule file `tools/tillr-watch/rules/read-face-slow.toml`, a new rule test file `tools/tillr-watch/read_face_slow_rule_test.go`, and [`tools/tillr-watch/internal/wire/wire.go`](../../tools/tillr-watch/internal/wire/wire.go) (following [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) and [`tools/tillr-watch/fast_gate_slow_rule_test.go`](../../tools/tillr-watch/fast_gate_slow_rule_test.go), automatically embedded by [`tools/tillr-watch/shipped_rules.go`](../../tools/tillr-watch/shipped_rules.go)). Read at least 24 consecutive successful live `drain.read-face-timing` samples (including at least 12 computed `median12_wall_ms` values and spanning at least one trunk landing) via `tillr view events` (never raw SQL), compute `T_median_ms` and `T_sample_ms` using the [§4.2](./tillr-read-face-timing.md#42-measure-then-set-the-threshold-d-rft4-d-rft5) formulas rounded up to whole seconds, and record the measurement date, sample count, `event_head_seq` and `wal_bytes` ranges, percentiles, and resulting thresholds in the comments above the calibrated rules. Never invent placeholder thresholds: if fewer than 24 consecutive successful live samples exist yet or the live baseline cannot be read from the lane, report `OBSTACLE: access` naming the missing live baseline rather than guessing.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** rft1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-watch test . -run 'TestReadFaceSlow|TestShippedRules' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-watch/rules/read-face-slow.toml` defines the three `core` rules reading `drain.read-face-timing`, grouped by `face`, delivering to foreground and subscribers with no automatic remedy: `read-face-median-slow` (`warning`, window `24h`, fires when `exit_code == 0` and `median12_wall_ms > T_median_ms`, clears when `median12_wall_ms <= T_median_ms`), `read-face-sample-slow` (`warning`, window `1h`, fires when `exit_code == 0` and `wall_ms > T_sample_ms`, clears as the slow sample ages out), and `read-face-failed` (`high`, no window, fires on `exit_code != 0`, clears when a later sample exits `0`), with guidance rendering the subject and `wall_ms`, `median12_wall_ms`, `wal_bytes`, `event_head_seq`, and `error`.
  - **c2:** `T_median_ms` and `T_sample_ms` are computed strictly from at least 24 consecutive successful live `drain.read-face-timing` samples (with at least 12 computed medians and spanning at least one trunk landing) read via `tillr view events` (never raw SQL), and the comment above each calibrated rule records the measurement date, sample count, `event_head_seq` and `wal_bytes` ranges, percentiles, and resulting thresholds (with no guessed placeholders).
  - **c3:** `tools/tillr-watch/internal/wire/wire.go` mirrors `ReadFaceTimingKind = "drain.read-face-timing"` and `tools/tillr-watch/read_face_slow_rule_test.go` verifies that all three shipped rules load cleanly, fire and hold at each threshold boundary, clear on recovery (including window age-out for `read-face-sample-slow`), and keep episodes separate per `face`.
  - **c4:** `tillr watch lint` (or equivalent shipped-rule load test), `TestReadFaceSlow*`, `just format`, and `just pack-sync` pass.
