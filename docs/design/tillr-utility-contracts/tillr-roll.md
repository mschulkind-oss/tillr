---
title: "Contract: tillr-roll"
status: accepted
stage: DECIDED
updated: 2026-11-25
tags: [tillr, contract, roll]
summary: "What tillr-roll provides and expects: the Go roller in tools/tillr-roll/ that builds and installs new binaries (ported from Python by D-UC17 while keeping its CLI, file, event and watch-retirement contracts). The keeper moved to tillr-drain keep. The roller expects faces of the drain and the view, printed lines matched character for character, one event kind read and one written, and the `landings` table."
depends-on:
  - ../tillr-utility-contracts.md
---

# Contract: tillr-roll

**Status:** The contract examples and their checks are not built: `fd -t d '^contract$' tools` finds nothing. The lists below describe what the code provides and reads. This is one of the thirteen files of [every tillr utility has a written contract](../tillr-utility-contracts.md), which defines entry, expectation, contract example, reach-in and part, and holds the rules, the one open question and the build order. Which parts are contract and which are private is the designer's decision, and the owner may overturn it.

**What it is.** On `HEAD` as of 2026-11-25:

- **The roller**, the Go module at `tools/tillr-roll` (`main.go` and `roll/`, tested by `tools/tillr-roll/roll/roll_test.go`, `tools/tillr-roll/main_test.go`, and four tests in `tools/tillr-drain/drain/`): builds every tillr program from a commit, tests what the landing did not prove, installs the programs, and asks the running drain and view to restart onto them. Ported from the former `tillr-roll.py` and `tests/tillr-roll.test.py` under `D-UC17` of [the overview](../tillr-utility-contracts.md#82-the-roller-moves-to-go) — the designer's decision from an operator request, which the owner may overturn.
- **The keeper** (formerly `tools/tillr-roll/tillr-keep` and `tests/tillr-keep.test.py`, measured here on 2026-11-24): moved on 2026-11-25 into `tillr-drain` as `tillr-drain keep` (`tools/tillr-drain/keep/keep.go`, `restart.go` and `keep_test.go`). The keeper rows below record the pre-move inventory until slice 12 reconciles them with [tillr-drain](./tillr-drain.md).

## 1. What it provides

### 1.1 Faces

| Command | Flags | Exit |
| :--- | :--- | :--- |
| the roller | `--no-request`, `--commit <rev>`, `--pi`, `--pi-extensions` | 0 rolled; 1 a role refused, a program does not match, or any failure |
| the keeper | `--root`, `--stop`, `--restart`, and after `--` the loop's `--policy` and `--lanes` | 0; 2 on a handled error |

The drain runs the roller after a landing, through the command `.tillr.toml` names (`just tillr-roll --no-request`), and adds `--pi` when a landing touched the agent program.

### 1.2 Events

It inserts one event kind, `drain.roll-failed`, which the drain's `alarms` package registers and reads: `commit step detail`, and `mover` set to `operator` when the step is `store check`.

### 1.3 Go packages, tables

No store tables. Under `D-UC17` of [the overview](../tillr-utility-contracts.md#82-the-roller-moves-to-go) (the designer's decision from an operator request, which the owner may overturn), the Go module at `tools/tillr-roll` (`github.com/mschulkind-oss/tillr-roll`) exposes the `roll` package for Go callers and sibling tests (including `tools/tillr-drain/drain/watch_roll_test.go`, `post_landing_roll_test.go`, `schema_roll_test.go` and `shard_balance_test.go`).

### 1.4 Files

| Place | Also written by | Read by |
| :--- | :--- | :--- |
| The installed programs under the live directory | — | everything |
| `tillr-roll.commit` beside the live directory | drain | the roller |
| A staging directory named `.tillr-schema-roll-<digest>` holding the new programs and `roll.json` (`commit`, `store`) | — | drain |
| `<store>.roll-alarm.json`: `commit step detail mover ts`, written when the event cannot be inserted | — | drain |
| `tillr-watch.retire`, `tillr-roll.lock` | — | the roller |
| `.tillr/keeper.lock`, `.tillr/keeper.launch.json`, the keeper's log | — | the keeper |

### 1.5 Names others match on

- What the roller prints on failure, which the drain reads back to name a failed test: a line starting `tillr-roll: `.
- The step name `store check` and the mover `operator`.

## 2. What it expects

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| `loop --check` with `--root --store --gate --land --verdict`: exit 3 for a store the new build cannot open, and the printed line `tillr-drain: schema migration required` | [tillr-drain](./tillr-drain.md) | subprocess | the roller |
| `restart --root --wait`: exactly two printed lines, the second starting with the first and holding `restarted` or `refused` | [tillr-drain](./tillr-drain.md), [tillr-view](./tillr-view.md) | subprocess | the roller |
| `loop` with `--root --gate --land --verdict --policy --lanes` | [tillr-drain](./tillr-drain.md) | subprocess | the keeper |
| `stop --root`: exit 0, or 2 when no loop runs | [tillr-drain](./tillr-drain.md) | subprocess | the keeper |
| The loop's process: a name `tillr-drain` or `tillr-drain-<hex>`, the argument `loop`, and `--root`, `--policy`, `--lanes` among its arguments | [tillr-drain](./tillr-drain.md) and the pack's launcher | `/proc` | the keeper |
| The event `drain.build-started`: `role revision digest modified` | [tillr-drain](./tillr-drain.md) | SQL, with `sqlite3` | the roller |
| The `events` table accepting an insert of `ts kind object_type object_id payload` | [tillr](./tillr.md) | SQL, with `sqlite3` | the roller |
| `landings`: `trunk_after result gated_tree landed_tree`, and the result `landed` | [tillr-land](./tillr-land.md) | SQL, with `sqlite3` | the roller |
| `refs/tillr/green`, the last proved trunk commit | [tillr-drain](./tillr-drain.md) | Git | the roller |
| `TILLR_ROLL_VERIFICATION` in its environment | [tillr-drain](./tillr-drain.md) | environment | the roller |
| The adapter's path, and its three faces as program words | [tillr-loop](./tillr-loop.md) | files | both |
| Nine modules that build: `cli drain gate item land run store view watch`; and the view's build tag | each utility | `go build` | the roller |
| Each program answering `--help` with exit 0 | each Go utility | subprocess | the roller |
| The exit code 3 meaning incompatible | [tillr](./tillr.md) | a copy | the roller |
| Lines to drop from a failed suite's output: three trace prefixes | [tillr-drain](./tillr-drain.md), [tillr](./tillr.md) | a copy | the roller |
| The shard runner's failure lines and the list of modules it shards | the repository's test scripts, outside tillr | subprocess, a copy | the roller |

## 3. Contract and private

**Contract:** the roller's four flags and two exit codes, because the drain runs it; the `drain.roll-failed` payload and the fallback file's fields; `roll.json`'s two fields and the staging directory's name form; `tillr-roll.commit`; and deferred `tillr-watch.retire` settlement recovery (`D-UC17`: unlinking `tillr-watch.retire` ignores only `os.ErrNotExist`, and any other error unlinking the marker or `.tillr-watch-*` backup fails settlement while restoring `tillr-watch` and preserving `tillr-watch.retire` for retry, as pinned by `TestNamedRollWatchInstallation` in `tools/tillr-drain/drain/watch_roll_test.go`).

**Private:** everything either script prints; the keeper's files; the lock; how suites are chosen.

The one printed thing the drain reads, the failing test's name, becomes a field of the failure event's `detail` in place of a line it searches for.

## 4. How the contract is pinned

The roller's suite is in Go (`tools/tillr-roll/roll/roll_test.go` and `tools/tillr-roll/main_test.go`, alongside the four roller tests in `tools/tillr-drain/drain/`), and the keeper's suite is in Go in `tools/tillr-drain/keep/keep_test.go`. Under `D-UC17` of [the overview](../tillr-utility-contracts.md#82-the-roller-moves-to-go) (the designer's decision from an operator request, which the owner may overturn), these Go tests replaced the deleted `tests/tillr-roll.test.py` (superseding the earlier note that `tests/tillr-roll.test.py` moves into `tools/tillr-roll` unchanged).

- **Exists.** Both suites run without a real store, loop, gate or agent. They type an `events` table of six columns, a `landings` table of four, and a `drain.build-started` payload.
- **What it provides.** One example of the failure event and one of the fallback file, made by `record_failure`; one of `roll.json`, made by the staging function. The drain's `alarms` and schema-roll tests read them.
- **The write goes through the owner.** The roller stops inserting into `events`. It runs a face the drain provides that records a roll failure, so the kind's owner writes its own kind. The fallback file stays for a store that cannot be opened at all.
- **What it expects.** The typed tables are replaced by a seed store the library, the drain and land produce from their builders. The schema line, the two-line restart answer and `stop`'s exit codes are read from the drain's examples of those faces, and the stand-in `tillr-drain` in the keeper's suite prints from them.
- **Names in place of lines.** `loop --check` answers with exit 3 alone; the line beside it becomes private. `restart --wait` gains `--json`, and the roller reads the answer field.
- **The list of programs** is read from the dispatcher's noun file.

## 5. Reach-ins to fix

Owned in this contract:

| ID | Reach-in | Fix | Slice |
| :--- | :--- | :--- | :--- |
| RI-51 | The roller reads `drain.build-started` rows and `landings` with `sqlite3`, and inserts a `drain.roll-failed` event without the event log's write path | Removed: a drain face writes the event; reads are listed | 12 |
| RI-52 | The roller and the drain match each other's printed lines: `tillr-drain: schema migration required`, the two-line answer of `restart --wait`, the `tillr-roll: ` prefix | Removed: exit codes and record fields | 12 |
| RI-53 | Files shared by the roller and the drain with names typed in both: `roll.json`, `tillr-roll.commit`, the roll-alarm file. The roller copies exit code 3 and the list of sharded modules | Listed as place entries; name sets read from their owner | 12 |
| RI-54 | The keeper finds the loop by reading process names and arguments under `/proc`, and accepts exit 0 or 2 from `stop` | Listed: the process name and `stop`'s codes become entries | 12 |
| RI-58 | The scripts' test suites type other utilities' DDL: `tillr-trace`'s `test.py` and the roller's test | Removed: seed files the owners provide | 12, 13 |

Cross-references to reach-ins owned in other contracts: `RI-44` ([`tillr-cli.md`](./tillr-cli.md#5-reach-ins-to-fix)).

## 6. Build slices

| Slice | Pair | What it builds | Done when |
| :--- | :--- | :--- | :--- |
| 12 | `tillr-roll` ↔ the drain and the view | Faces and exit codes in place of matched lines; one writer for the roll event. Clears RI-51 to RI-54 | The roller opens no store |

## 7. Decision Ledger

`D-UC17` is a designer decision made from an operator request, not an owner ruling; the owner may overturn it.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-UC17"></a>`D-UC17` | **From an operator request; the designer's decision, not an owner ruling.** `tools/tillr-roll/tillr-roll.py` and `tests/tillr-roll.test.py` are ported to Go with identical CLI, file, event and environment behavior, and the Python files are deleted (`tillr-keep` already moved to `tillr-drain keep`). Settling `tillr-watch.retire` ignores only `os.ErrNotExist` when unlinking the marker and restores both `tillr-watch` and `tillr-watch.retire` on any marker- or backup-unlink error, as pinned by `TestNamedRollWatchInstallation` in `tools/tillr-drain/drain/watch_roll_test.go`. **Rejected:** discarding non-`os.ErrNotExist` marker-unlink errors, dropping the unlink-failure test case, keeping Python tests | 2026-11-25, designer, from an operator request | [§8.2 of the overview](../tillr-utility-contracts.md#82-the-roller-moves-to-go) | `48b1589f` |
