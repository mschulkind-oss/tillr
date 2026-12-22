---
title: "Session Recording - Companion Build Plan"
author: "Agent"
date: 2026-12-02
updated: 2026-12-22
status: accepted
stage: DECIDED
stage-since: 2026-12-02
tags: [design, tillr, observability, recording, provenance, plan]
depends-on:
  - session-recording.md
planning-actions: none
summary: "Companion build plan for session-recording.md declaring four independent build tasks (sr1 through sr4): sr1 (D-SR2, 59aed743) and sr2 (D-SR3, 313e3e84, retired from active dispatch under D-SR7) are built on main, and remaining tasks sr3 (shim environment wiring in run-agy and run-muse, D-SR4) and sr4 (retirement of slot-waits.jsonl readers and docs, D-SR5) wait on zero open questions."
vantage:
  status-chip: true
---

# Session Recording - Companion Build Plan

**Design:** [`session-recording.md`](./session-recording.md) | **Design stamped at:** `54a08348452f1d2cad7608c479418d4ed16f0777`
**Tree surveyed at:** `7fbd6b84` (2026-12-03)

Tasks `sr1` (`59aed743`, `D-SR2`) and `sr2` (`313e3e84`, `D-SR3`; retired from active dispatch under
[`D-SR7`](./session-recording.md#D-SR7)) are built on `main`. Remaining tasks `sr3` (`D-SR4`) and
`sr4` (`D-SR5`) wait on zero open questions (`Waits on questions: none`).

## Tasks

### Task sr1: Read Claude run logs and take tokens and dollars from `run.record.json` for every backend (`D-SR2`)

Implement Slice 1 (`D-SR2` in the [Decision Ledger](./session-recording.md#122-decision-ledger); [Section 4.5](./session-recording.md#45-one-reader-for-every-backend-d-sr2), [Section 6.3](./session-recording.md#63-single-source-of-truth-which-store-is-authoritative-for-which-fact), [Section 8.3](./session-recording.md#83-mechanical-claim-verification-tillr-trace-verify-claims), and [Section 10.2](./session-recording.md#102-what-is-not-built)) across [`tools/tillr-trace/parse.go`](../../tools/tillr-trace/parse.go), [`tools/tillr-trace/corpus.go`](../../tools/tillr-trace/corpus.go), [`tools/tillr-trace/query.go`](../../tools/tillr-trace/query.go), [`tools/tillr-trace/render.go`](../../tools/tillr-trace/render.go), [`tools/tillr-trace/claims.go`](../../tools/tillr-trace/claims.go), [`tools/tillr-trace/trace_test.go`](../../tools/tillr-trace/trace_test.go), and [`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md). Read tokens and dollar totals from `run.record.json` for every backend (authoritative over log usage when both exist; falling back to parsed log usage only when `run.record.json` is absent, and reporting `not recorded` rather than `0` when neither has usage), attribute multi-model runs to `mixed` in the per-model table of `tillr-trace cost` without guessing a per-model dollar split while counting their dollars in full under lane and route, add a Claude stream-JSONL log parser beside the existing `pi` parser that emits `llm.turn` and `tool.call` rows and maps Claude tool names (`Edit`, `Write`, `Bash`) onto the edit/write/shell categories used by `claims.go`, and mark any unrecognized log shape `unreadable` with a reason naming the backend (never `ok` with zero rows) with claims `unverified`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-trace test . -run 'TestParser|TestCost|TestAudit|TestClaude|TestUnrecognized|TestDiscrepancies' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tillr-trace` reads tokens and dollar totals from `run.record.json` for every backend (taking precedence when the run record and run log disagree), falls back to parsed log usage only when `run.record.json` is missing, and reports `not recorded` (never `0`) when neither records usage.
  - **c2:** `parseRunLog` parses Claude JSONL run logs in addition to `pi` logs, emitting `llm.turn` and `tool.call` rows and mapping Claude's edit, write, and shell tool names onto the edit/write/shell join used by `claims.go`, so `tillr-trace audit` of a Claude run lists its turns, tool calls, and claim verdicts.
  - **c3:** A run log whose shape neither the `pi` nor Claude parser recognizes reports `unreadable` (naming the backend in its reason) instead of `ok` with `0` rows, and its claims report `unverified`.
  - **c4:** `tillr-trace cost` over Claude-only runs prints a dollar total equal to the sum of those runs' `run.record.json` totals, counts multi-model runs under `mixed` in the per-model table without splitting dollars by token share while counting full dollars under lane and route, and unit tests in `tools/tillr-trace/trace_test.go`, `just format`, and `just pack-sync` pass.

### Task sr2: Guarantee every `proc-exec.jsonl` line written by `bash-shim.sh` is valid JSON (`D-SR3`)

Implemented Slice 2 (`D-SR3` in the [Decision Ledger](./session-recording.md#122-decision-ledger); [Section 7.1](./session-recording.md#71-four-mechanical-fail-open-guarantees), [Section 7.2](./session-recording.md#72-overhead), and [Section 10.2](./session-recording.md#102-what-is-not-built)) across [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh) and [`tools/tillr-trace/shim_test.go`](../../tools/tillr-trace/shim_test.go) in `313e3e84` (with `TestShimEscapesControlCharsAndCapsAt512Bytes` adjusted for builtin filtering in `27b5b429`), retiring this task from active dispatch under [`D-SR7`](./session-recording.md#D-SR7) (designer's reconciliation answering `conflict-run-item-session-recording-sr2-a1-n2`, 2026-12-22; the owner may overturn it - the heading stays unchanged to preserve the task's identity and `body_ref` anchor).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Cancelled by ruling:** `docs/design/session-recording.md#D-SR7` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): `D-SR3` already landed on trunk in `313e3e84` (with `TestShimEscapesControlCharsAndCapsAt512Bytes` adjusted for builtin filtering in `27b5b429`), and `D-SR7` reconciles `c2`/`c3` to the shipped `__tillr_proc_cap=512` bash substring cap (512 characters in the active locale — 512 bytes for ASCII, without pinning a byte-counting locale — and ASCII boundary test fixtures), leaving no remaining repository diff for this task (answering `conflict-run-item-session-recording-sr2-a1-n2`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-trace test . -run 'TestBashShim|TestShim' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Satisfied on trunk (`313e3e84`): `__tillr_proc_json_str` and `__tillr_proc_flush` in [`tools/tillr-trace/bash-shim.sh`](../../tools/tillr-trace/bash-shim.sh) escape `\`, `"`, `\n`, `\t`, `\r`, `\b`, and `\f` and strip remaining control characters `0x01`–`0x1f` across `cmd`, `cwd`, `rel`, `TILLR_RUN_ID`, and `TILLR_LANE_ID` using shell parameter expansion only (no external process forks).
  - **c2:** Satisfied on trunk (`313e3e84`, reconciled under [`D-SR7`](./session-recording.md#D-SR7)): `__tillr_proc_flush` caps escaped `cmd` via bash substring expansion at `__tillr_proc_cap=512` (`cmd=${__tillr_proc_escaped:0:$__tillr_proc_cap}` — 512 characters in the shell's active locale, i.e. 512 bytes for ASCII and character-counted in multibyte locales without pinning a byte-counting locale or splitting multibyte characters) and, when the trailing backslash run has odd length, removes one trailing backslash (`cmd=${cmd%\\}`) while preserving any preceding escaped `\\` pairs so truncation never splits an escape sequence.
  - **c3:** Satisfied on trunk (`313e3e84`, adjusted for builtin filtering in `27b5b429`, reconciled under [`D-SR7`](./session-recording.md#D-SR7)): `TestShimEscapesControlCharsAndCapsAt512Bytes` in [`tools/tillr-trace/shim_test.go`](../../tools/tillr-trace/shim_test.go) executes commands containing a tab, a newline, a carriage return, an ANSI escape character (`0x1b`), backspace, form feed, quotes, backslashes, and ASCII 512-character boundary escape sequences (plus special characters in `run_id`, `lane_id`, and `cwd`), asserting `json.Valid` for every emitted `proc-exec.jsonl` line and `parseProcExec` state `ok`.
  - **c4:** Satisfied on trunk (`313e3e84`): `just format` and `just pack-sync` pass cleanly and existing fail-open and exit-code preservation tests remain green.

### Task sr3: Wire `TILLR_TRACE_DIR`, `BASH_ENV`, and git trace2 unset into `run-agy` and `run-muse` (`D-SR4`)

Implement Slice 3 (`D-SR4` in the [Decision Ledger](./session-recording.md#122-decision-ledger); [Section 2.2](./session-recording.md#22-architectural-ruling-collector-commandgit-shim-and-in-process-hook-no-network-proxy) and [Section 10.2](./session-recording.md#102-what-is-not-built)) across [`tools/tillr-run/backends/agy/run-agy`](../../tools/tillr-run/backends/agy/run-agy), [`tools/tillr-run/backends/muse/run-muse`](../../tools/tillr-run/backends/muse/run-muse), [`tools/tillr-run/backends_trace_env_test.go`](../../tools/tillr-run/backends_trace_env_test.go), [`tools/tillr-run/backends/agy/README.md`](../../tools/tillr-run/backends/agy/README.md), and [`tools/tillr-run/backends/muse/README.md`](../../tools/tillr-run/backends/muse/README.md). Match [`tools/tillr-run/backends/native/run-native`](../../tools/tillr-run/backends/native/run-native): unset `GIT_TRACE2_EVENT`, `GIT_TRACE2_PARENT_SID`, `GIT_TRACE2`, and `GIT_TRACE2_PERF`, resolve `TILLR_REPO_ROOT` (skipping `git rev-parse` when `TILLR_NON_LANDING=1`), resolve `TILLR_TRACE_DIR` (falling back to `$repo_root/.tillr/loop/$TILLR_RUN_ID` when `TILLR_RUN_ID` is set), and export `TILLR_TRACE_DIR` and `BASH_ENV` pointing to `tools/tillr-trace/bash-shim.sh` whenever the shim is readable and the trace directory is writable (failing open otherwise).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test . -run 'TestNoRunAdapterExportsOrInheritsGitTrace2|TestNonLandingAdaptersNeverRunGitRevParseOrWriteEnclosingRepo|TestAgy|TestMuse|TestBackend' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-run/backends/agy/run-agy` and `tools/tillr-run/backends/muse/run-muse` unset `GIT_TRACE2_EVENT`, `GIT_TRACE2_PARENT_SID`, `GIT_TRACE2`, and `GIT_TRACE2_PERF` and export `TILLR_TRACE_DIR`, `BASH_ENV` (pointing to `bash-shim.sh`), and `TILLR_REPO_ROOT` using the same fail-open logic and `TILLR_NON_LANDING=1` guard as `run-native`.
  - **c2:** Tests in `tools/tillr-run/backends_trace_env_test.go` verify that fake `agy` and `muse` harnesses receive `TILLR_TRACE_DIR` and `BASH_ENV`, that a non-interactive bash command spawned by each records a `proc.exec` row in `proc-exec.jsonl`, that inherited `GIT_TRACE2_*` variables are unset, and that `TILLR_NON_LANDING=1` skips `git rev-parse`.
  - **c3:** `tools/tillr-run/backends/agy/README.md` and `tools/tillr-run/backends/muse/README.md` document the shim environment wiring and fail-open behavior when a harness runs shells outside the adapter's environment.
  - **c4:** `just format` and `just pack-sync` pass.

### Task sr4: Remove retired `slot-waits.jsonl` readers, API/UI fields, and documentation checks (`D-SR5`)

Implement Slice 4 (`D-SR5` in the [Decision Ledger](./session-recording.md#122-decision-ledger); [Section 4.4](./session-recording.md#44-worker-test-slot-wait-recording-run-wall-time-split-and-chronological-scheduling-decisions-d-sr1) and [Section 10.2](./session-recording.md#102-what-is-not-built)) across [`tools/tillr-view/run_timing.go`](../../tools/tillr-view/run_timing.go), [`tools/tillr-view/run_timing_test.go`](../../tools/tillr-view/run_timing_test.go), [`tools/tillr-view/run_face.go`](../../tools/tillr-view/run_face.go), [`tools/tillr-view/serveobs.go`](../../tools/tillr-view/serveobs.go), [`tools/tillr-view/README.md`](../../tools/tillr-view/README.md), [`tools/tillr-view/web/src/models/types.ts`](../../tools/tillr-view/web/src/models/types.ts), [`tools/tillr-view/web/src/components/RunTiming.tsx`](../../tools/tillr-view/web/src/components/RunTiming.tsx), [`tools/tillr-view/web/tests/run-timing.test.tsx`](../../tools/tillr-view/web/tests/run-timing.test.tsx), [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go), and [`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md). Remove `slotWaitRow`, `readSlotWaitRows`, `SlotWaitMS`, and `ToolActiveMS` (which depended on subtracting `slot_wait_ms`) from `run_timing.go`, `run_face.go`, and `GET /api/v1/runs/{id}`, remove `slot_wait` timeline spans from `serveobs.go`, remove the test-slot wait row from `RunTiming.tsx` and `types.ts`, and update `tools/tillr-view/README.md`, `yolo-packs/tillr/skills/tillr-operating/SKILL.md`, and `CheckRunTimingAndScheduleDocumented` in `tools/tillr/tillrdocs/tillrdocs.go` so no code or README under `tools/` names `slot-waits.jsonl` while keeping `model_ms`, `tool_ms`, `uncovered_ms`, and `schedule` intact.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'TestRunTiming|TestRunFace|TestTimeline' && go -C tools/tillr test ./tillrdocs -run 'TestCheckRunTimingAndScheduleDocumented' && npm --prefix tools/tillr-view/web test -- tests/run-timing.test.tsx && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-view/run_timing.go`, `tools/tillr-view/run_face.go`, and `tools/tillr-view/serveobs.go` no longer read `slot-waits.jsonl` or emit `slot_wait_ms`, `tool_active_ms`, or `slot_wait` timeline spans on `GET /api/v1/runs/{id}` or the run timeline, while preserving total wall time, `model_ms`, `tool_ms`, `uncovered_ms`, and chronological `schedule`.
  - **c2:** `tools/tillr-view/web/src/models/types.ts` and `tools/tillr-view/web/src/components/RunTiming.tsx` carry no test-slot wait field or row, and `tools/tillr-view/web/tests/run-timing.test.tsx` passes.
  - **c3:** `tools/tillr-view/README.md`, `yolo-packs/tillr/skills/tillr-operating/SKILL.md`, and `CheckRunTimingAndScheduleDocumented` in `tools/tillr/tillrdocs/tillrdocs.go` are updated so `rg 'slot-waits\.jsonl' tools/` returns nothing and `tillr-docs` passes.
  - **c4:** Updated tests in `tools/tillr-view/run_timing_test.go`, `just format`, and `just pack-sync` pass.
