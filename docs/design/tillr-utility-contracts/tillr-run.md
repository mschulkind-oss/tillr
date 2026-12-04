---
title: "Contract: tillr-run"
status: accepted
stage: DECIDED
updated: 2026-11-30
tags: [tillr, contract, run]
summary: "What tillr-run provides and expects, read from the code. It has two parts: the Go program and `run` package, which give the drain the run record, lanes, run states and end causes (plus, under `D-UC21`, four `pi-*` faces porting the Pi adapter helpers to Go, and under `D-UC22`, the `extract-report` face and `extract` package porting the backend report extractors and shared report/usage modules to Go); and the adapter scripts, which give the Go part the report, the pause kind and the ending capability across a process boundary. The drain writes three of its four tables, and the report footer has three parsers with three grammars."
depends-on:
  - ../tillr-utility-contracts.md
---

# Contract: tillr-run

**Status:** The surface in sections 1 and 2 describes the code as it is (plus optional `attempt` on `request`, `run.request` and `run.allocate` under [`D-TW-SFR1`](../tillr-watch/settled-fingerprint-reopen.md#D-TW-SFR1), designer's decision from a 2026-11-28 operator request, not built yet: `rg -n 'Attempt\s+int' tools/tillr-run` returns nothing). The contract examples, name-set files and builders of section 4 are not built: `fd -t d '^contract$' tools` finds nothing. This is one of the thirteen files of [every tillr utility has a written contract](../tillr-utility-contracts.md), which defines entry, expectation, contract example, reach-in and part, and holds the rules, the one open question and the build order. Which parts are contract and which are private is the designer's decision, and the owner may overturn it.

**What it is.** The runner starts one agent in a lane and records what it did. It lives at `tools/tillr-run` and has two **parts**, each with its own tests in its own language:

- **The Go part**: the program `tillr-run` and the package `run` (plus package `tools/tillr-run/claude` and faces `claude-landing` and `claude-quota`; under `D-UC21` of [the overview](../tillr-utility-contracts.md#86-the-pi-adapter-helpers-move-to-go) — the designer's decision from an operator request, which the owner may overturn — package `tools/tillr-run/pihelper` and four `pi-*` faces porting `backends/pi/{build-agent-dir,stop-at-gap,compact,landing-call-held}` and `backends/pi/testdata/{landing-call-held,parked-exit}.test.py` from Python to Go; and under `D-UC22` of [the overview](../tillr-utility-contracts.md#87-the-backend-report-extractors-move-to-go) — also the designer's decision from an operator request, which the owner may overturn — package `tools/tillr-run/extract` and the `extract-report` face porting `backends/{report.py,usage.py,usage_test.py}`, the four dialect extractors, and `backends/pi/testdata/extract-report-*.test.py` from Python to Go).
- **The adapters**: the scripts under `backends/`, one directory per agent harness, and the shared report extractor (`report.py` on `HEAD` today, replaced under `D-UC22` by `tools/tillr-run/extract` invoked through each adapter's executable POSIX shell `extract-report` wrapper). An **adapter** is the script that starts one harness and turns its output into the one report shape. Under `D-UC21` and `D-UC22`, the four Pi helper scripts and the Python report/usage extractors move into Go inside `tools/tillr-run` while each `backends/<name>/extract-report` remains a separate executable program beside `run-<name>` and the TypeScript extensions (`land.ts`, `obstacle.ts`, `no_change.ts`, `keep-going.ts`) remain in `backends/pi/`.

The Go part runs the adapters and reads the files they write, so the adapters are a provider to it.

## 1. What it provides

### 1.1 Faces

| Face | Flags others pass | What it prints | Exit |
| :--- | :--- | :--- | :--- |
| `exec` | `--store --lane-root --input --now`, and `--resume`, `--backends-dir` | `run.record` | The run's own exit code. The face's own failures keep 2 to 5, and are told from a run that exited 2 to 5 only by whether a record was printed |
| `request` | `--policy --backend --item --lane --run`, and `--seat --workflow --node --now` (plus optional `--attempt` under [`D-TW-SFR1`](../tillr-watch/settled-fingerprint-reopen.md#D-TW-SFR1), unbuilt) | `run.request` | 0; 2 for a backend the policy lacks or `--attempt < 0` |
| `lanes` | `--store` | `run.lanes` | 0 |
| `status` | `--store --run` | `run.status` | 0; 1 when the run is not in the store |
| `release` | `--store --lane --reason` | `run.release` | 0 released; 1 refused |
| `pause` | `--store --run`, and `--pause-timeout-seconds` | one line of text | 0; 2 when the run is not live |
| `mark-copied-usage`, `copied-usage` | `--store` and their own | text; a bare JSON array | 0 |

Only the drain runs `exec`, with exactly the first four flags and sometimes `--resume`.

Under `D-UC21` of [the overview](../tillr-utility-contracts.md#86-the-pi-adapter-helpers-move-to-go) (the designer's decision from an operator request, landed in `a78f41ff`), `tillr-run` gained four Pi adapter helper faces — `pi-build-agent-dir`, `pi-stop-at-gap`, `pi-compact` and `pi-landing-call-held` — porting `tools/tillr-run/backends/pi/{build-agent-dir,stop-at-gap,compact,landing-call-held}` with identical flags, positional arguments, standard output/error contracts, exit codes, files and environment variables, answering `tillr-run <face> --help` on standard output with exit `0` naming `<face>`, and called by `run-pi`, `pi-agent-dir.sh`, the Pi TypeScript extensions (`land.ts`, `obstacle.ts`, `no_change.ts`), the drain's cold-designer compaction (`designer.go` and `designer_compaction.go`), and `RollPiExtensions` in `tools/tillr-roll`.

Under `D-UC22` of [the overview](../tillr-utility-contracts.md#87-the-backend-report-extractors-move-to-go) (the designer's decision from an operator request, landed in `1f54988f`), `tillr-run` gained the `extract-report` face (`--dialect <pi|claude|agy|muse>`, `--backend`, `--model`, `--route`, `--effort`, `--session-id`, `--exit-code`, `--out`, `--landing-offer`, optional stream path or `-`, and `-h`/`--help`, with exit codes `0`–`6`), invoked across the adapter process boundary by each `backends/{pi,claude,agy,muse}/extract-report` shell wrapper.

### 1.2 Go packages

One imported from outside on `HEAD` today: `run`. Only the drain imports it (`tools/tillr-run/claude` holds the ported Claude landing and quota helpers inside `tools/tillr-run`). Under `D-UC21` of [the overview](../tillr-utility-contracts.md#86-the-pi-adapter-helpers-move-to-go) (`a78f41ff`), `tools/tillr-run/pihelper` (`github.com/mschulkind-oss/tillr-run/pihelper`) holds the four ported Pi adapter helpers and their Go unit tests inside `tools/tillr-run`; under `D-UC22` of [the overview](../tillr-utility-contracts.md#87-the-backend-report-extractors-move-to-go) (`1f54988f`), `tools/tillr-run/extract` (`github.com/mschulkind-oss/tillr-run/extract`) holds the nineteen-key report renderer (`report.go`), usage sidecar calculator (`usage.go`), four dialect parsers (`dialects.go`), and their Go unit tests (`usage_test.go`, `pi_test.go`). The 48 names of `run` that production code outside `tillr-run` uses:

- **Records and kinds:** `Record Request RequestRecord StatusRecord Release ArtifactRef Usage Backend`, and `RecordKind RequestKind AllocateKind FinishKind ReleaseKind ResumeKind UsageKind CopiedUsageKind PauseRequestKind`, and `Utility Version`.
- **States and causes:** `StateExited StateFailedToStart StatePaused StateTimedOut`, `EndNormalExit EndSettledIdle EndRestart EndSignal EndLeaseReclaimed EndRepeatingCall`, `LaneStateIdle LaneStateLeased`, `PauseAtGap PauseWhereItStands PauseCannotResume`, `EndingFooter EndingCallSuspends`, `ReleaseReleased`.
- **Functions:** `Apply ClaimLease ReleaseLaneInTx ReapExpiredLeases ReadEndingCapability ReadSessionID IsSessionID`, and the directory helpers `DurableDir NodeDir WorktreeDir`, and `SessionIDFile`.

### 1.3 Records and event kinds

Records: `run.record`, `run.request`, `run.lanes`, `run.status`, `run.release`. Of these, `run.request`, `run.lanes` and `run.status` are never appended as events.

| Event kind | Object | Payload fields |
| :--- | :--- | :--- |
| `run.allocate` | lane | `run_id item_id backend seat workflow node lane_id started_at correlation_id leased_until` (plus optional positive integer `attempt` under [`D-TW-SFR1`](../tillr-watch/settled-fingerprint-reopen.md#D-TW-SFR1), omitted when `0`, unbuilt) |
| `run.finish` | run | the whole record: `run_id item_id lane_id backend route harness seat workflow node state end_cause signal settled_at harness_ended_at resumed exit_code started_at finished_at event_seq artifact_refs usage spend_status spend_note ending_exception repeating_call loop_recovery extension_set` |
| `run.resume` | run | `request run_id item_id lane_id backend session_id resumed_at` |
| `run.release` | lane | `lane_id run_id leased_until released_at result reason terminal_record` |
| `run.pause-request` | run | `timeout_ms` |
| `run.progress` | run | `run_id item_id lane_id criterion_id source_line` |
| `run.child-session` | run | `run_id item_id lane_id session_id role started_at_ms ended_at_ms turn_count end_clock transcript` |
| `run.usage`, `run.usage.copied`, `run.children-recorded`, `run.observation-error`, `run.record` | run | their own |

The request's payload: `read_only_group run_id item_id node_id seat workflow node lane_id backend command working_dir timeout_ms env_refs scratch_env correlation_id resume session_turn resume_prompt fresh_session` (plus optional positive integer `attempt` under [`D-TW-SFR1`](../tillr-watch/settled-fingerprint-reopen.md#D-TW-SFR1), omitted when `0`, unbuilt).

### 1.4 Tables

| Table | Read from outside by | Written from outside by |
| :--- | :--- | :--- |
| `runs` | drain, view (ten files), item, `tillr-trace` | — |
| `lanes` | drain (fourteen files), view | drain |
| `read_only_runs` | drain, view | drain |
| `quota_pauses` | drain, view | drain: the runner holds the DDL, and the rows are inserted by the drain |

### 1.5 Files and environment

| Place | Written by | Read by |
| :--- | :--- | :--- |
| `<lane>/<run>.log`, the harness's output | the Go part | drain, view, `tillr-trace` |
| `<lane>/report.md` and `<scratch>/report.md` | the Go part, from the adapter's extractor | drain |
| `<scratch>/progress`, one criterion id per line | the agent | the Go part |
| `<scratch>/landing-offer.json` | the adapters | the Go part's extractor, drain |
| `<scratch>/pause-request`, `resume-prompt` | the Go part | the adapters |
| `<scratch>/harness`, `extension-set` | the adapters | the Go part |
| `<adapter>/pause-kind`, `ending-capability`, `extract-report` | the repository | the Go part; the drain reads `ending-capability` through the package |
| Under `D-UC21` (not yet built), `TILLR_PI_AGENT_DIRS_DIR` (`current.json`, `status.json`, `.build.lock`, `<key>/agent`), `PI_BACKGROUND_TASK_JOURNAL` (read-only), and `TILLR_COMPACTION_JOURNAL` | `pi-build-agent-dir`, `pi-background-tasks`, drain (`designer_compaction.go`) | `pi-build-agent-dir`, `pi-agent-dir.sh`, `pi-stop-at-gap`, `pi-compact` |

The environment `exec` sets for the adapter: `TILLR_RUN_ID`, `TILLR_ITEM_ID`, `TILLR_NODE_ID`, `TILLR_LANE_ID`, `TILLR_SESSION_MODE`, `TILLR_RESUME_PROMPT_FILE`, `TILLR_PAUSE_REQUEST`, `TILLR_PROGRESS_FILE`, `TILLR_CHILD_SESSIONS_ROOT`, `TILLR_CHILD_SESSIONS_MARKER`, `TILLR_READ_ONLY_GROUP`, `TILLR_PI_BUILDS_DIR`, `TILLR_PI_AGENT_DIRS_DIR`, `TILLR_HARNESS_RECORD_FILE`, `TILLR_EXTENSION_SET_RECORD_FILE`, `TILLR_RUN_EXEC_ID`, and the scratch directory variable (plus `TILLR_RUN_BIN` exported from the executing `tillr-run` binary under `D-UC21` and `D-UC22` so adapter scripts, `extract-report` wrappers, and Pi extensions invoke that binary). `TILLR_RUN_ID` and `TILLR_LANE_ID` are also read by `tillr-trace`'s shim and by the drain, from a process's environment.

### 1.6 Names others match on

- **Run states.** `exited`, `failed-to-start`, `timed-out`, `paused`.
- **End causes.** `settled-idle`, `normal-exit`, `restart`, `time-limit`, `lease-reclaimed`, `signal`, `failed-to-start`, `repeating-call`.
- **Lane states.** `leased`, `idle`.
- **Pause kinds.** `stops-at-a-gap`, `stops-where-it-stands`, `cannot-resume`.
- **Ending capabilities.** `footer`, `call-suspends`, `call-then-message`.
- **Release results and reasons.** `released`, `refused`; `lease-expired`, `lease-unexpired`, `lane-free`, `lane-unknown`.
- **Spend status.** `reported`, `unreported`, `not-applicable`.

### 1.7 The adapters' surface

What the adapter part provides to the Go part and to the drain:

- **The report.** A first line `# run report`; then one `key: value` line per header key, in this order: `backend`, `model`, `route`, `effort`, `session`, `exit code`, `started`, `finished`, `stream lines`, `events`, `unparseable lines`, `tokens`, `cost usd`, `rate limit kind`, `fraction`, `status`, `reset`, `complete`, `result`; then a line `---`; then the agent's text.
- **The footer.** The last non-blank line of the text: `RESULT: ` and one of `done`, `blocked`, `failed`, `trunk-broken`.
- **The obstacle block.** A line `OBSTACLE: <kind>` with kind one of `definition`, `trunk`, `tooling`, `seat`, `owner`, and field lines `CRITERIA EVIDENCE PATHS CHECKS BASE COMMAND TRIED MISSING QUESTION`.
- **The extractor's exit codes.** 0 done, 1 failed, 3 blocked, 4 no footer, 5 trunk-broken, 6 ended by the harness, 2 usage.
- **The adapter's exit codes.** 2 when it refused before running anything, with a line `run-<adapter>: refused: …`; 124 when the time limit ended it.
- **The usage file** beside the report: `models`, `turns`, `first_output_ms`, `output_tokens_per_second`.
- **The landing offer:** `call_id commit base transcript`, or for an obstacle `call_id tool base obstacle`.

## 2. What it expects

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| The envelope, exit codes, store opener, registries, event append | [tillr](./tillr.md) | Go import | throughout |
| The `run.request` the drain writes, and the flags it passes `exec` | [tillr-drain](./tillr-drain.md) | subprocess, files | `main.go` |
| In the lane directory: `brief.md`, `session-id` (a UUID), `ending-capability`, `base_sha`, `fence.txt` | [tillr-drain](./tillr-drain.md) | files | `run/exec.go`, the adapters |
| `landing-answer.json` and `landing-state.json` in the scratch directory | [tillr-drain](./tillr-drain.md) | files | the adapters |
| `TILLR_LOOP_STORE`, `TILLR_RUN_ID`, `TILLR_RUN_RESUME` in its environment | [tillr-drain](./tillr-drain.md) | environment | `run/children.go` |
| That the drain inserted the `lanes` and `read_only_runs` rows for a read-only group before `exec` | [tillr-drain](./tillr-drain.md) | SQL | `run/exec.go` |
| The brief's required headings and its target line | [tillr-drain](./tillr-drain.md), from the runner's own template | files | `backends/preflight.sh`, the adapters |
| That `backends/`, with `brief-template.md` in it, is read from this utility's installed directory when `--backends-dir` and the drain's `--brief-template` are absent (`D-UC16` of [the overview](../tillr-utility-contracts.md#81-defaults-come-from-tillrs-installation), landed in `ee5d0f5a`, the designer's decision from an operator request) | itself, and [tillr-drain](./tillr-drain.md) for the template's default | files | `main.go` (`defaultBackendsDir`) |
| The shell shim, found by a relative path, and the loop directory it writes into | [tillr-trace](./tillr-trace.md), [tillr-drain](./tillr-drain.md) | files | `backends/pi/run-pi`, `backends/claude/run-claude` |
| **The Go part from the adapters:** everything in [§1.7](#17-the-adapters-surface), and the three files of each adapter directory | the adapter part | subprocess, files | `run/exec.go`, `run/settled.go`, `run/pause.go` |
| **The adapters from the Go part:** the argument list `--backend --model --effort --account --timeout`, the working directory, and the environment of [§1.5](#15-files-and-environment) | the Go part | subprocess | each `run-<harness>` |

It imports no other utility's package and runs no other tillr program.

## 3. Contract and private

**Contract:**

- `exec`, `status`, `release` and `lanes` with the flags and exits above; `run.record`'s fields; `run.request`'s fields.
- Under `D-UC21` and `D-UC22` (the designer's decisions from operator requests, which the owner may overturn), `pi-build-agent-dir`, `pi-stop-at-gap`, `pi-compact`, `pi-landing-call-held` and `extract-report` with their flags, exit codes, outputs (`current.json`/`status.json`, `--owed-wakes` JSON array or `null`, `tillr_harness_ended` stream event, compaction receipt JSON, nineteen-key `report.md`, and `.usage.json` sidecar), separate executable `backends/{pi,claude,agy,muse}/extract-report` wrappers, `TILLR_RUN_BIN` propagation, and `TILLR_COMPACTION_JOURNAL` / `PI_BACKGROUND_TASK_JOURNAL` contracts.
- The seven name sets of [§1.6](#16-names-others-match-on).
- The 48 package names, and three to add so that the drain stops writing run tables: a claim for a read-only group, a settle for a read-only run, and a quota-pause write.
- `runs` and `lanes` for the columns other utilities read. `read_only_runs` and `quota_pauses` become private once those three functions exist.
- `run.finish`, `run.allocate`, `run.resume` and `run.progress` with the fields listed.
- The whole of [§1.7](#17-the-adapters-surface), as names: the header keys, the four footer words, the obstacle kinds and fields, the two sets of exit codes.
- The lane and scratch file names of [§1.5](#15-files-and-environment), and the environment names.

**Private:**

- The text faces: `pause`, `mark-copied-usage`. `copied-usage`'s array.
- Everything on standard error, and the refusal line's words after `refused:`.
- The stream log's contents, the settled-idle rule, child-session discovery.
- The other event kinds' payloads.

## 4. How the contract is pinned

Each part pins its own side, in its own fast suite.

- **Exists.** `TestTheRunUtilityRegistersItsOwnContract`, `TestExecAnswersTheRunsExitCodeAndStillRecordsIt`, `TestExecKeepsTheReservedCodesForTheFacesOwnFailures`, `TestStatusReportsAMissingRunAsANegativeDecision`, `TestTerminalEndCauses`, `TestShippedEndingCapabilities`, `TestExecRequestEnvironment`.
- **The adapters' examples (to add).** The report-extractor suite (`report.py` on `HEAD` today, ported to `tools/tillr-run/extract` under `D-UC22`) renders one report per situation: each footer word, no footer, a harness that ended the run, a refused quota window, a commit offer, an obstacle offer. It writes each as a file with the extractor's exit code beside it. These are contract examples: the extractor suite fails if `extract/report.go` (formerly `report.py`) no longer produces them.
- **The Go part reads them (to add).** `run`'s tests read those files and do not start an external extractor process to learn the shape. `TestFinalReportFromCommitOffer` compares the two header values and the footer word, by name, against the commit-offer example.
- **One footer rule (to add).** The footer words and the header keys are a name-set file in the adapter/extractor part. `extract/report.go` (ported from `report.py` under `D-UC22`), `run/settled.go` and the drain each compare against it; the drain's loose reading (the last `RESULT:` anywhere, bold allowed) either becomes the rule for all three or goes.
- **Name sets (to add).** One test per set of [§1.6](#16-names-others-match-on) compares the file with the constants.
- **The record (to add).** One `run.record` example per state and end cause, made by `exec` on the `command` backend, in process.
- **Builders (to add).** `run` publishes builders that make a lane, a run in each state, and a finished run with its events, through `Apply` and `ClaimLease`. The view, the item utility and `tillr-trace` use them in place of typed `INSERT` lines.
- **Pi adapter helpers (`D-UC21`) and backend report extractors (`D-UC22`).** Once `D-UC21` is built, Go unit tests in `tools/tillr-run` (`pihelper` and top-level `*_test.go`) replace `tools/tillr-run/backends/pi/testdata/{landing-call-held,parked-exit}.test.py` and the `runpy` `stop-at-gap` cases in `pi_pause_test.go` and `pi_settled_exit_test.go` in the same commit that deletes those four Python helpers and two Python test files. Once `D-UC22` is built, Go unit tests in `tools/tillr-run/extract` (`usage_test.go` and `pi_test.go`) replace `tools/tillr-run/backends/usage_test.py`, `tools/tillr-run/backends_usage_test.go`, and `tools/tillr-run/backends/pi/testdata/extract-report-{compaction,park,repeating}.test.py` in the same commit that deletes `report.py`, `usage.py`, `usage_test.py`, `backends_usage_test.go`, and the three `extract-report-*.test.py` files while keeping executable POSIX shell `extract-report` wrappers beside each adapter and in `tools/tillr/examples/recorded-verdict/extract-report`.

## 5. Reach-ins to fix

Owned in this contract:

| ID | Reach-in | Fix | Slice |
| :--- | :--- | :--- | :--- |
| RI-15 | The report's header keys are typed in `tools/tillr-run/backends/report.py` (ported to `tools/tillr-run/extract/report.go` under `D-UC22`) and again in a test outside the runner; a Go test types the report's bytes | Cleared on `HEAD` (`fac2d8cc`): `tools/tillr-run/contract/report/` holds `header-keys.txt` and report examples written by `extract`'s own tests and read by `run` tests | 4 |
| RI-16 | Three parsers of the `RESULT:` footer with three grammars: `report.py` (`extract/report.go` under `D-UC22`), the runner's `settled.go`, the drain's `failover.go` | Removed: one name set, one parser per language, both pinned to the same examples | 4, 6 |
| RI-17 | The obstacle field table is typed in two adapter scripts and in the drain | Removed: one name set in the runner's contract | 4, 6 |
| RI-18 | The adapters find `tillr-trace`'s shim by a relative path; the drain derives adapter file names from the adapter directory and types the adapter's exit codes 2 and 124 | Listed as place and name-set entries | 4, 13 |
| RI-19 | The drain writes the runner's tables with its own SQL: `lanes`, `read_only_runs`, `quota_pauses` | Removed: writes go through functions the runner provides | 6 |
| RI-20 | Run states typed as literals outside the runner. The item utility's list omits `paused`; the view queries `'running'`, which nothing writes | Removed: the runner's name set | 6, 13 |
| RI-21 | The landing-offer and ending-capability file names are typed in the drain and in the runner | Listed as place entries | 6 |

## 6. Build slices

| Slice | Pair | What it builds | Done when |
| :--- | :--- | :--- | :--- |
| 4 | The runner's adapter scripts / extractor ↔ its Go code | Landed in `fac2d8cc`: report, footer and obstacle-field examples written by the extractor's own tests and read by the Go tests (`tools/tillr-run/contract/`). Cleared RI-15, and the runner's half of RI-16 to RI-18 | Changing a header key in `extract/report.go` (ported from `report.py` under `D-UC22`) fails the extractor's test, not a caller test first |
| 6 | `tillr-run` → `tillr-drain` | The runner's `contract/`: `run.record`, run states, end causes, pause kinds, lane functions the drain calls to write. Clears RI-16, RI-17, RI-19, RI-21 | No drain file writes a runner table |

## 7. Decision Ledger

`D-UC21` and `D-UC22` are designer decisions made from operator requests, not owner rulings; the owner may overturn either.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-UC21"></a>`D-UC21` | **From an operator request; the designer's decision, not an owner ruling.** `tools/tillr-run/backends/pi/{build-agent-dir,stop-at-gap,compact,landing-call-held}` and `tools/tillr-run/backends/pi/testdata/{landing-call-held,parked-exit}.test.py` (plus the `runpy` `stop-at-gap` unit cases in `pi_pause_test.go` and `pi_settled_exit_test.go`) are ported to Go in `tools/tillr-run` (`tools/tillr-run/pihelper` and four `tillr-run` faces `pi-build-agent-dir`, `pi-stop-at-gap`, `pi-compact` and `pi-landing-call-held`, exporting `TILLR_RUN_BIN` from `run.Exec` and `TestMain`) with identical CLI flags, stdout/stderr contracts, exit codes, files and environment variables, adding no new third-party dependencies, leaving `extract-report` and its tests to `D-UC22` and keeping the TypeScript Pi extensions in TypeScript; the four Python helpers and two Python test files are deleted in the same change alongside updates to `run-pi`, `pi-agent-dir.sh`, `land.ts`, `obstacle.ts`, `no_change.ts`, `testdata/land.test.mjs`, `tools/tillr-run/*_test.go`, `tools/tillr-drain/drain/designer*.go`, `tools/tillr-drain/holdrules/holdrules.go`, `tools/tillr-roll/` (`RollPiExtensions` and its Go tests), `tests/tillr-docs.test.py`, linked documents, and `just pack-sync`, with all of `tools/tillr-run/` and coupled callers kept inside the deletion piece's writable paths and no surviving Python-parity test. **Rejected:** leaving a `pihelper` parity test that shells out to deleted Python outside the cutover piece's fence, falling back to pre-roll `tillr-run` on `PATH` without `TILLR_RUN_BIN`, dropping sibling `<adapter_dir>/compact` checks or enabling compaction on non-Pi adapters, porting `extract-report` in `D-UC21` or rewriting TypeScript extensions | 2026-11-25, designer, from an operator request | [§8.6 of the overview](../tillr-utility-contracts.md#86-the-pi-adapter-helpers-move-to-go) | `a78f41ff` |
| <a id="D-UC22"></a>`D-UC22` | **From an operator request; the designer's decision, not an owner ruling.** `tools/tillr-run/backends/{report.py,usage.py,usage_test.py}`, the four dialect extractors (`tools/tillr-run/backends/{pi,claude,agy,muse}/extract-report`), `tools/tillr-run/backends/pi/testdata/extract-report-{compaction,park,repeating}.test.py`, and `tools/tillr/examples/recorded-verdict/extract-report` move from Python to Go — rebasing the verified candidate `ab9af04a` [unlanded] at `refs/keep/report-extractors-port` onto the lane base — as package `tools/tillr-run/extract` (`report.go`, `usage.go`, `dialects.go`, `usage_test.go`, `pi_test.go`) and the `tillr-run extract-report --dialect <pi|claude|agy|muse>` face (exporting `TILLR_RUN_BIN` from `execFace` in `tools/tillr-run/main.go`) with identical CLI flags, nineteen-key `report.md` and `.usage.json` outputs, exit codes `0`–`6`, live-probe and landing-offer behavior, and no new third-party dependencies; each `backends/{pi,claude,agy,muse}/extract-report` remains a separate executable POSIX shell wrapper delegating to `tillr-run extract-report --dialect <name>`, `tools/tillr/examples/recorded-verdict/extract-report` becomes a POSIX shell script, `report.py`, `usage.py`, `usage_test.py`, `extract-report-{compaction,park,repeating}.test.py` and `backends_usage_test.go` are deleted (and the three `extract-report-*.test.py` entries removed from `pi_landing_call_test.go`), `tools/tillr-run/backends/pi/README.md` and `docs/reference/tillr-muse-backend.md` update alongside link-clean `docs/design/` files, and `just pack-sync` syncs the pack mirror. **Rejected:** in-process-only extraction that removes `backends/*/extract-report`, rebuilding the port from scratch instead of rebasing `refs/keep/report-extractors-port`, leaving broken links to deleted `report.py` or `tools/gate/*.py` files in `docs/design/`, keeping Python extractor files or tests | 2026-11-25, designer, from an operator request | [§8.7 of the overview](../tillr-utility-contracts.md#87-the-backend-report-extractors-move-to-go) | `1f54988f` |
