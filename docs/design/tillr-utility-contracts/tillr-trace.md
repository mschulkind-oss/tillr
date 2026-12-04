---
title: "Contract: tillr-trace"
status: accepted
stage: DECIDED
updated: 2026-11-29
tags: [tillr, contract, trace]
summary: "What tillr-trace provides and expects: a Go program at tools/tillr-trace with six subcommands, of which `run` prints the one JSON document the view reads, and a shell shim that writes one line per command an agent runs. It expects two tables of the runner and the drain, the run directory, and the gate's records, and it turns every SQL error into an empty answer."
depends-on:
  - ../tillr-utility-contracts.md
---

# Contract: tillr-trace

**Status:** What it provides and what it expects describe the code as it is. The split into contract and private, the pins and the reach-in fixes are proposed and not built. This is one of the thirteen files of [every tillr utility has a written contract](../tillr-utility-contracts.md), which defines entry, expectation, contract example, reach-in and part, and holds the rules, the one open question and the build order. Which parts are contract and which are private is the designer's decision, and the owner may overturn it.

**What it is.** A Go module at `tools/tillr-trace` (ported from `tillr_trace.py` and `tests/tillr-trace.test.py` in `9706ffb1`) that reads one run's logs and records into a timeline and checks what the run claimed against what was observed, and a shell file, `bash-shim.sh`, that records each command an agent's shell runs. It writes no file of its own and keeps its rows in memory.

## 1. What it provides

### 1.1 Faces

Global flags `--store`, `--loop-dir`, `--trace-root`, then a subcommand:

| Subcommand | What it prints |
| :--- | :--- |
| `run [--json] <run>` | One JSON document (`run`, `events`, `claims`, `shim_refusals`, `shim_bypasses`). For an unknown run: `{"run": null, "events": [], "claims": [], "shim_refusals": [], "shim_bypasses": []}` |
| `tick`, `audit <run>`, `refusals [--json]`, `cost`, `discrepancies` | Text (or JSON on `refusals --json`) |

Exit 0, or 2 for arguments it cannot parse.

### 1.2 The `run` document

| Part | Fields |
| :--- | :--- |
| `run` | `run_id log_path log_state proc_path proc_state git_path git_state brief_path fence_path base_sha detail`, and the rest of its run row |
| each of `events` | `obs_id kind ts_start ts_end duration_ms seam span_id summary payload` |
| each of `claims` | `claim_id claim_kind claim_text observed_status discrepancy_reason observed_at` |

The event `kind` here is the trace's own word and not a store event kind: `llm.turn`, `tool.call`, `run.lifecycle`, `proc.exec`, `gate.plan`, `gate.verdict`, `tick.decision`, `unreadable`.

The view runs `tillr-trace --store <store> --loop-dir <dir> run <id>` and reads this document.

### 1.3 The shim

A shell that has `BASH_ENV` pointing at the shim and `TILLR_TRACE_DIR` set appends one JSON line per command to `$TILLR_TRACE_DIR/proc-exec.jsonl`: `kind` (`proc.exec`), `seam` (`bash-shim`), `ts ts_end duration_ms run_id lane_id pid ppid cwd repo_rel_cwd exit_code span_id`, and the command.

### 1.4 Go packages, events, tables

None. Its three tables exist only in memory.

### 1.5 Names others match on

The file name `proc-exec.jsonl`; the shim's path, which the runner's adapters compute; the script's path, which the view looks for in three places.

## 2. What it expects

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| `runs`: `run_id item_id lane_id backend state exit_code started_at finished_at artifact_refs`, and that an artifact reference is `kind` and `ref` with the kind `log` for the harness log | [tillr-run](./tillr-run.md) | SQL (`database/sql`) | `corpus.go` |
| `dispatches`: `decision_id item_id lane_id run_id action reason dispatched_at` | [tillr-drain](./tillr-drain.md) | SQL (`database/sql`) | `corpus.go` |
| The run directory `.tillr/loop/<run>/`: `base_sha`, `fence.txt`, `brief.md`, `shim-refusals.jsonl` | [tillr-drain](./tillr-drain.md), [tillr-run](./tillr-run.md) | files | `corpus.go`, `shim.go` |
| The harness log, at the path the run's artifact reference names | [tillr-run](./tillr-run.md) | files | `parse.go` |
| The log's line format: `session`, `request_start`, `tool_execution_start`, `tool_execution_end`, `turn_end` and their fields | the agent harness, outside tillr | files | `parse.go` |
| `gate.plan.json` and `gate.verdict.json`: `plan_id verdict_id base_sha tree_sha registry_digest result`, and per check `check_id result duration_ms` | [tillr-gate](./tillr-gate.md) | files | `parse.go` (`parseGateRecord`) |
| `TILLR_RUN_ID` and `TILLR_LANE_ID` in the shell's environment | [tillr-run](./tillr-run.md) | environment | `bash-shim.sh` |
| `TILLR_TRACE_DIR`, `TILLR_REPO_ROOT` and `BASH_ENV`, set by the adapters | [tillr-run](./tillr-run.md) | environment | `bash-shim.sh` |
| `manifest.json` in a run directory: `tick_id base_sha head_sha tree_sha` | nobody. `rg -n 'manifest\.json' tools/tillr* -g '!tools/tillr-view/web/**' -g '!*_test.go'` finds only `tools/tillr-trace/corpus.go` and `README.md` | files | `corpus.go` |

A SQL error of any kind is caught and read as no rows, so a renamed column shows as "no store row for this run".

## 3. Contract and private

**Contract:** `run <id>` with its three flags; the document's three parts with the fields listed; the absent-run document; the shim's line fields and file name; the environment names the shim reads.

**Private:** the four text subcommands; the in-memory tables; the claim-checking rules; `--trace-root`.

Two columns of the run row, `git_path` and `git_state`, are kept only because a comment says the view reads them by name. As listed fields they are held by a test and the comment can go.

## 4. How the contract is pinned

In `tools/tillr-trace/*_test.go`.

- **Existing tests.** `trace_test.go` and `shim_test.go` run `tillr-trace` and `bash-shim.sh` and assert that no file is written.
- **Examples.** The `run` document for three situations, written as files by the suite: a full run from the checked-in canary log, a run with no log, an unknown run. The view's `trace_test.go` reads these and stops running the binary.
- **The shim's line.** One example line made by running the shim, compared for its field names. The view's second parser of `proc-exec.jsonl` goes; it reads the document.
- **Its expectations.** The hand-typed DDL for six tables in `trace_test.go` is replaced by a seed file the runner and the drain produce from their builders: a small store holding one finished run and one dispatch. The gate inputs are the gate's plan and verdict examples.
- **Errors.** One test renames a column in the seed store and requires a refusal that names the column, and not an empty answer.

## 5. Reach-ins to fix

Owned in this contract:

| ID | Reach-in | Fix | Slice |
| :--- | :--- | :--- | :--- |
| RI-55 | `tillr-trace` reads `runs` and `dispatches` with `sqlite3` and treats every SQL error as an empty result, so a renamed column shows as "no store row for this run" | Listed, and the error is reported | 13 |
| RI-56 | `tillr-trace` reads a `manifest.json` that nothing in the repository writes (`rg -n 'manifest\.json' tools/tillr-* -g '!tools/tillr-view/web/**' -g '!tools/tillr-trace/test.py'` finds only the reader) | Removed | 13 |
| RI-57 | The view decodes `tillr-trace run` with an unnamed struct and parses the shim's `proc-exec.jsonl` a second time | Removed: the trace's examples | 13 |

Cross-references to reach-ins owned in other contracts: `RI-18` ([`tillr-run.md`](./tillr-run.md#5-reach-ins-to-fix)), `RI-34` ([`tillr-gate.md`](./tillr-gate.md#5-reach-ins-to-fix)), `RI-58` ([`tillr-roll.md`](./tillr-roll.md#5-reach-ins-to-fix)).

## 6. Build slices

`tillr-trace` participates in Slice 13 (see [`tillr-view.md`](./tillr-view.md#6-build-slices)): settling `runs` / `dispatches` reads and `tillr-trace` examples and clearing `RI-55`–`RI-58`.
