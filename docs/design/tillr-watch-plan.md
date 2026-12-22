---
title: "Agent Alerting and Process Watchdog (tillr-watch) - Companion Build Plan"
author: "Agent"
date: 2026-12-03
status: accepted
stage: DECIDED
stage-since: 2026-12-03
tags: [design, tillr, watch, alerting, plan]
depends-on:
  - tillr-watch.md
planning-actions: none
summary: "Completed companion build plan for tillr-watch.md: tasks b1 through b4 are built, with zero open questions or remaining implementation slices."
vantage:
  status-chip: true
---

# Agent Alerting and Process Watchdog (`tillr-watch`) - Companion Build Plan

**Design:** [`tillr-watch.md`](./tillr-watch.md) | **Tree reconciled at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22)

Companion build plan for [`tillr-watch.md`](./tillr-watch.md). The watch engine ([`tools/tillr/watch/`](../../tools/tillr/watch)), CLI ([`tools/tillr-watch/`](../../tools/tillr-watch)), linter, episode lifecycle, rule load baselines, item tracking, agent watches, subscribe cursor persistence, shipped-versus-repository rule split, [D-TW77](./tillr-watch.md#D-TW77) through [D-TW82](./tillr-watch.md#D-TW82), and [D-TW89](./tillr-watch.md#D-TW89) are built on the current tree. [D-TW7](./tillr-watch.md#D-TW7) (Mode A) is implemented through the graduated [alert triage reference](../reference/tillr-alert-triage-seat.md). All four tasks below are complete; no implementation task from this plan remains, and [Section 8](./tillr-watch.md#8-open-questions) has zero open questions.

## Tasks

### Task b1: Add `tillr watch subscribe` and `watch_consumers` cursor persistence

**Built.** The command, cursor table, migrations, and CLI tests are present on the reconciled tree.

Implement [`D-TW9`](./tillr-watch.md#D-TW9) ([§4.1](./tillr-watch.md#41-new-utility-tillr-watch-vs-face-of-an-existing-utility-d-tw1-oq-tw1), [§6.5](./tillr-watch.md#65-how-other-mechanisms-subscribe-to-the-same-alerts-d-tw9)) across [`tools/tillr/watch/state.go`](../../tools/tillr/watch/state.go), [`tools/tillr/watch/state_sqlite.go`](../../tools/tillr/watch/state_sqlite.go), [`tools/tillr/watch/delivery.go`](../../tools/tillr/watch/delivery.go), and [`tools/tillr-watch/main.go`](../../tools/tillr-watch/main.go). Add the additive `watch_consumers` cursor table storing each consumer's last delivered sequence, stream episode transition records (`watch.alert.*` and episode metadata) as one JSON object per line via `tillr watch subscribe --consumer <id>`, resume from the stored cursor on restart without re-emitting already delivered transitions, support both `--store` and `--state` backends while preserving `TestSourceNeutralCoreFilesHaveZeroTillrImports`, and run `just format` and `just pack-sync`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch && go -C tools/tillr-watch test . -run 'TestSubscribe|TestState|TestDelivery' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `watch_consumers` is added via additive migration on both the `--store` and `--state` SQLite schemas (preserving zero `tillr/*` imports in source-neutral core files), storing each consumer's `last_seq` cursor and updated timestamp.
  - **c2:** `tillr watch subscribe` streams episode transition records as newline-delimited JSON objects, advances the named consumer's cursor in `watch_consumers` as transitions are emitted, and resumes strictly after the stored cursor on restart.
  - **c3:** Unit and CLI tests cover initial stream delivery, cursor persistence across restarts, and both `--store` and `--state` modes; `just format` and `just pack-sync` pass.

### Task b2: Add `tillr watch edit` for ad-hoc agent watches

**Built.** The complete `add`/`list`/`edit`/`drop` surface is present on the reconciled tree.

Implement [`D-TW8`](./tillr-watch.md#D-TW8) ([§4.1](./tillr-watch.md#41-new-utility-tillr-watch-vs-face-of-an-existing-utility-d-tw1-oq-tw1), [§6.4](./tillr-watch.md#64-mode-b-persistent-self-registered-foreground-agent-watches-d-tw8-oq-tw3)) across [`tools/tillr/watch/agent_watch.go`](../../tools/tillr/watch/agent_watch.go), [`tools/tillr-watch/agent_watch_cli.go`](../../tools/tillr-watch/agent_watch_cli.go), [`tools/tillr-watch/agent_watch_cli_test.go`](../../tools/tillr-watch/agent_watch_cli_test.go), and [`tools/tillr-watch/main.go`](../../tools/tillr-watch/main.go). Complete the `add`/`list`/`edit`/`drop` CLI surface for ad-hoc agent watches by adding `tillr watch edit` to update an existing active watch in `agent_watches` while enforcing rule-schema and `D-TW2` boundaries (refusing `--remedy`) and preserving episode and cursor invariants, then run `just format` and `just pack-sync`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch -run 'TestAgentWatch' && go -C tools/tillr-watch test . -run 'TestAgentWatch' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tillr watch edit` updates an existing active watch in `agent_watches` (in both `--state` and `--store` paths where supported) without losing existing episode or delivery-cursor state.
  - **c2:** `tillr watch edit` refuses unknown or dropped watch IDs and refuses any `--remedy` flag or forbidden remedy field per [`D-TW2`](./tillr-watch.md#D-TW2), returning non-zero with a clear diagnostic.
  - **c3:** Unit and CLI tests in `tools/tillr/watch` and `tools/tillr-watch/agent_watch_cli_test.go` verify editing, refusal of `--remedy`, and `list` reflection of updated watch definitions; `just format` and `just pack-sync` pass.

### Task b3: Record state-change `drain.run-scratch-process` events in `tillr-drain`

**Built.** The registered event, state-change observer, migrations, and synthetic `/proc` tests are
present on the reconciled tree.

Implement [`D-TW89`](./tillr-watch.md#D-TW89) Slice 1 ([§5.20](./tillr-watch.md#520-process-left-alive-under-an-ended-runs-scratch-directory-d-tw89)) across [`tools/tillr-drain/internal/procguard/`](../../tools/tillr-drain/internal/procguard), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/pass_observation.go`](../../tools/tillr-drain/drain/pass_observation.go), and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json). Respect `TestArchitecture` in `tools/tillr-drain`: place new domain Go code and unit tests in `tools/tillr-drain/internal/procguard/`, add no new domain `.go` file in `tools/tillr-drain/drain/`, and keep `struct Loop` within its field and mutex ceilings. Register `drain.run-scratch-process`, scan `l.procRootPath()` every 1 minute alongside `recordProcessCPUIfDue` and `keepSessionAlive` with startup seeding from un-cleared events, a `5s` post-`finished_at` grace, path-component-boundary matching on `run.DurableDir` and `{Kind: "scratch"}` `artifact_refs` (raw and symlink-resolved), live-run exclusion across `lanes`, `read_only_runs`, in-flight `Loop` runs, and `/proc/<pid>/environ` (`TILLR_RUN_ID`, `TILLR_RUN_EXEC_ID`), and emit `drain.run-scratch-process` (`object_type = "run"`, `object_id = &runID`) only on state changes (`live_count > 0` on enter/change, `live_count = 0` once on clear), then run `just format` and `just pack-sync`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/procguard && go -C tools/tillr test ./eventcontract && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `drain.run-scratch-process` is registered as a `Utility` event and recorded in `tools/tillr/eventcontract/contract.json`, with `object_type = "run"` and `object_id = &runID` and the payload fields specified in [`D-TW89`](./tillr-watch.md#D-TW89) (`session_id`, `run_id`, `item_id`, `lane_id`, `scratch_dir`, `live_count`, `process_keys`, `process_summary`, `processes`).
  - **c2:** New domain logic lives in `tools/tillr-drain/internal/procguard/` (no new domain `.go` file in `tools/tillr-drain/drain/` and `TestArchitecture` stays green), scanning `l.procRootPath()` on the 1-minute cadence alongside `recordProcessCPUIfDue` and `keepSessionAlive` with startup seeding, `5s` post-`finished_at` grace, path-component-boundary matching (raw and symlink-resolved), and live-run exclusion across `lanes`, `read_only_runs`, in-flight `Loop` runs, and `/proc/<pid>/environ`.
  - **c3:** Emission is strictly state-change driven (zero idle store writes when no ended run has matching processes and `activeScratchRuns` is empty; emit `live_count > 0` on enter or `process_keys` change; emit `live_count = 0` once on clear including after loop restart or run resume).
  - **c4:** Unit tests in `tools/tillr-drain/internal/procguard/` cover synthetic `/proc` scanning, boundary matching (`run-1` vs `run-10`), symlink resolution, live-run exclusion, startup seeding, and clearing; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task b4: Add `drain-run-scratch-process-live` watch rule and tests

**Built.** The shipped rule and opening, terminal-item, fingerprint-change, lint, and clearing tests
are present on the reconciled tree.

Implement [`D-TW89`](./tillr-watch.md#D-TW89) Slice 2 ([§5.20](./tillr-watch.md#520-process-left-alive-under-an-ended-runs-scratch-directory-d-tw89)) in [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules) and [`tools/tillr-watch/`](../../tools/tillr-watch). Add the shipped unwindowed `predicate_match` rule `drain-run-scratch-process-live` grouped by `run_id` (`match = 'event.live_count > 0'`, `clear_when = 'event.live_count == 0'`, `fingerprint = ["process_keys"]`, `[rule.variables]` exposing `item_id`, `lane_id`, `scratch_dir`, `process_keys`, and guidance obeying [`D-TW2`](./tillr-watch.md#D-TW2) and [`D-TW73`](./tillr-watch.md#D-TW73)) with evaluation tests covering `tillr watch lint`, opening on `live_count > 0`, staying open when `item_id` is terminal, reopening `silence --until-change` on `process_keys` change, and resolving on `live_count == 0`, then run `just format` and `just pack-sync`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** b3
- **Waits on questions:** none
- **Creates:** `tools/tillr-watch/rules/drain-run-scratch-process-live.toml`
- **Verify:** `go -C tools/tillr-watch test . -run 'TestRunScratchProcessLiveRule|TestShippedRules|TestLint' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-watch/rules/drain-run-scratch-process-live.toml` defines the unwindowed `predicate_match` rule grouped by `run_id` with `match = 'event.live_count > 0'`, `clear_when = 'event.live_count == 0'`, `fingerprint = ["process_keys"]`, `[rule.variables]`, and `D-TW2`/`D-TW73`-compliant guidance.
  - **c2:** `tillr watch lint` passes on the shipped rule set with `drain-run-scratch-process-live` embedded.
  - **c3:** Tests in `tools/tillr-watch` verify opening on `live_count > 0`, staying open when `item_id` reaches a terminal state, reopening `silence --until-change` when `process_keys` changes, and resolving on `live_count == 0`; `just format` and `just pack-sync` pass.
