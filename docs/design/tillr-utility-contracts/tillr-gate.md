---
title: "Contract: tillr-gate"
status: accepted
stage: DECIDED
updated: 2026-11-28
tags: [tillr, contract, gate]
summary: "What tillr-gate provides and expects: nine faces on HEAD (`shards` under `D-UC18` and `go-affected` under `D-UC19` now landed, plus `change-gate` and `tree-check` under `D-UC24`), four record kinds, seven exit codes with the stall code 6, and the remembered-results directory. Its record types are in a `main` package nobody can import, so five utilities each hold a copy. It expects the check declarations (`[gate] checks_dir` in `.tillr.toml` under `D-UC23`) and the registry from the operated repository. By `D-UC16` and `D-UC24` the default gate runners move into compiled `tillr-gate change-gate` and `tillr-gate tree-check` faces with the Python runner scripts deleted, by `D-UC18` `tools/go-test-shards.py` moved into `tillr-gate shards`, and by `D-UC19` `tools/gate/go_affected.py` moved into `tillr-gate go-affected`."
depends-on:
  - ../tillr-utility-contracts.md
---

# Contract: tillr-gate

**Status:** What it provides and what it expects describe the code as it is. The split into contract and private, the pins and the reach-in fixes are proposed and not built. This is one of the thirteen files of [every tillr utility has a written contract](../tillr-utility-contracts.md), which defines entry, expectation, contract example, reach-in and part, and holds the rules, the one open question and the build order. Which parts are contract and which are private is the designer's decision, and the owner may overturn it.

**What it is.** One Go program at `tools/tillr-gate`. It derives what a candidate changed, plans which checks that change needs, runs them, and writes a verdict, opening no store. By `D-UC18` ([§8.3 of the overview](../tillr-utility-contracts.md#83-the-go-test-shard-runner-moves-to-go)), `D-UC19` ([§8.4 of the overview](../tillr-utility-contracts.md#84-the-affected-packages-calculator-moves-to-go)) and `D-UC24` ([§8.9 of the overview](../tillr-utility-contracts.md#89-the-remaining-python-files-move-to-go-and-a-gate-check-prevents-reintroduction)) — the designer's decisions from operator requests, which the owner may overturn — `tools/go-test-shards.py` moved into `tools/tillr-gate/shards` as `tillr-gate shards`, `tools/gate/go_affected.py` moved into `tools/tillr-gate/goaffected` as `tillr-gate go-affected`, and `tools/tillr-gate/{change-gate,tree-check,classify,change-gate.test}.py` move into compiled `tillr-gate change-gate` and `tillr-gate tree-check` faces with the Python files deleted.

## 1. What it provides

### 1.1 Faces

| Face | Flags others pass | What it writes | Run by |
| :--- | :--- | :--- | :--- |
| `change` | `--item --lane --run --worktree --base --head --now --output` | `gate.change` | `tillr-loop` |
| `plan` | `--registry --input --output --root` | `gate.plan` | `tillr-loop` |
| `run` | `--input --worktree --output --logs --gate --gate-arg --gate-timeout --tree-overrun` | `gate.verdict`, written before it exits | `tillr-loop` |
| `checks` | `--base --head --worktree --checks --logs`, one of `--fast-tree` or `--heavy-tree`, and `--scope-to-change --only --tree-overrun` | `gate.verdict` on standard output | the drain (heavy tree), the repository's gate scripts (fast tree) |
| `shadow` | `--input --worktree --output --logs` | `gate.shadow` | nobody in the tree |
| `classify` | `--aggregate --repo --store --prove-disabled`, with a JSON array of check observations on standard input | the classifications on standard output, in order | `tillr-loop`, the repository's gate scripts |
| `enable` | `--check --episode --worktree --store` | the result store's entry for the named check | people |

| Exit | Meaning |
| :--- | :--- |
| 0 | The verdict is a pass |
| 1 | The verdict is a fail |
| 2 | Usage, or malformed input |
| 3 | Incompatible: the plan's registry digest does not match |
| 4 | It could not judge. Never a failed check |
| 5 | Internal |
| 6 | A check stalled |

Under `D-UC18` of [the overview](../tillr-utility-contracts.md#83-the-go-test-shard-runner-moves-to-go) (the designer's decision from an operator request, landed in `bc431c25`), `tillr-gate` gained an eighth face, `shards`, porting `tools/go-test-shards.py` with identical flags (`<module>` in any order with flags, `--edge-digest`, `-k`/`--shards`, `--cache`, `--durations`, `--record`, `--events`, `--scratch`, `--timeout`, `--shard-timeout`, `--progress-file` and `--progress-interval`), exit codes (`0` on pass, `--edge-digest` or `--help`; `1` on shard failure, lane `--cache` refusal or runtime error; `2` on usage or missing scratch configuration; `128 + signum` on `SIGINT`/`SIGTERM`), `go-test-shards: ` summary and failure lines, and JSON output files, run by `.justfile`, `tools/gate/checks/go-test-tillr-*.json`, `tillr-roll` and developers.

Under `D-UC19` of [the overview](../tillr-utility-contracts.md#84-the-affected-packages-calculator-moves-to-go) (the designer's decision from an operator request, landed in `8231d777`), `tillr-gate` gained a `go-affected` face, porting `tools/gate/go_affected.py` with identical flags (`--root`, `--base`, `--head`, `--changed`, `--drop-module`, `--select-only`, `--evidence-out`, `--verdicts-in`, `--verdicts-out` and `--invocation-guard`), exit codes (`0` on pass, `--select-only`, zero affected packages or `--help`; `1` on test failure or runtime error; `2` on usage error; `6` on binary stall; `128 + signum` on signals), `go-affected: ` progress, summary and failure lines plus [`D-GR52`](../../reference/gate.md#D-GR52) `SIGQUIT` case extraction and bounded `fork-check: triage --` failure output, and JSON evidence and package-verdict files, run by `tools/gate/checks/go-affected.json`, `tillr-drain` base replay (`replay_go_affected.go`) and developers.

Under `D-UC24` of [the overview](../tillr-utility-contracts.md#89-the-remaining-python-files-move-to-go-and-a-gate-check-prevents-reintroduction) (the designer's decision from an operator request, which the owner may overturn, landed in `ff91d16e`), `tillr-gate` gained two faces — `change-gate` (`--base`, `--head`, `--logs`, optional `--checks` and `--runner`, plus `-h`/`--help`) and `tree-check` (`--only`, optional `--base`, `--head`, `--checks`, `--logs` and `--runner`, plus `-h`/`--help`) — porting `tools/tillr-gate/{change-gate,tree-check,classify}.py` into Go (reading `[gate] checks_dir` from `.tillr.toml` under `D-UC23` and `D-UC26` when `--checks` is omitted), classifying via `checkresult.Classify` in-process, and exiting `0` (`pass` / `pass-inherited`), `1` (`fail`), `6` (`stalled`), or `4` (could not judge), run by `tillr-loop` (`gate`, `replay`, `fixer-gate`) and developers.

### 1.2 Go packages

Under `D-UC18` ([§8.3 of the overview](../tillr-utility-contracts.md#83-the-go-test-shard-runner-moves-to-go), `bc431c25`) and `D-UC19` ([§8.4 of the overview](../tillr-utility-contracts.md#84-the-affected-packages-calculator-moves-to-go), `8231d777`) — the designer's decisions from operator requests — `tools/tillr-gate/shards` (`github.com/mschulkind-oss/tillr-gate/shards`) holds the sharded Go test runner and its ported Go test suite, and `tools/tillr-gate/goaffected` (`github.com/mschulkind-oss/tillr-gate/goaffected`) holds the affected-packages calculator and runner plus its ported Go test suite, while the gate's record types remain in `package main` and are governed by [Section 3](#3-contract-and-private).

### 1.3 Records

| Record | Payload fields |
| :--- | :--- |
| `gate.change`, with the id `change-<run>` | `head_sha base_sha tree_sha changed_paths subject` |
| `gate.plan` | `plan_id base_sha tree_sha registry_digest checks in_process`. A check has `check_id command timeout_ms reads writes depends_on kind label env drop needs tier exclusive exclusive_reason forced`, and optionally `declaration_digest scope budget_ms tools remember` |
| `gate.verdict` | `verdict_id plan_id registry_digest base_sha tree_sha result checks inherited_failures`. A check has `check_id result duration_ms cpu_time_ms log_ref`, and optionally `budget_ms over_budget_ms start_unix_nano end_unix_nano last_output_line missing_needs memory fingerprint pass_time fail_time unbound_path cpu_source silent_samples watchdog_unavailable`. An inherited failure has `check_id tip_sha log_ref output` |
| `gate.shadow` | its own |

The gate registers these four names as event kinds and appends none of them. The events named `gate.plan` and `gate.verdict` are appended by the drain, with nine fields of its own beside the gate's.

### 1.4 Tables

None.

### 1.5 Files and environment

| Place | Read by |
| :--- | :--- |
| The record files, written where `--output` says; by convention `.tillr/loop/<run>/gate.change.json`, `gate.plan.json`, `gate.verdict.json` | land, drain, view, `tillr-trace` |
| `<logs>/<check>.log` and `.triage.log`, named by a check's `log_ref` | drain |
| `<git common directory>/tillr-gate/results/<key>.<verdict>.json`, the remembered results | the repository's gate scripts |
| `TILLR_FAST_VERDICT_OUT`, which it sets for the `--gate` program and reads back | the gate scripts; the drain also sets it |
| Under `D-UC18` (not yet built), `TILLR_GO_SHARDS_PROGRESS_OUT` / `--progress-file`, `TILLR_GO_SHARDS_EVIDENCE_OUT`, `--events` and `--record` written by `shards` | drain (`JudgeHeavy` and `runHeavyLegacy`), `go_affected.py` (or `goaffected` under `D-UC19`) cross-tool cache tests, callers |
| Under `D-UC19` (not yet built), `TILLR_GO_AFFECTED_EVIDENCE_OUT` / `--evidence-out`, `TILLR_GO_VERDICTS_IN` / `--verdicts-in`, `TILLR_GO_VERDICTS_OUT` / `--verdicts-out` and `TILLR_GATE_EDGE_INPUTS` read and written by `go-affected` | `change-gate.py`, `tillr-drain fork-gate` (`forkgate.go`), `goevidence.go`, drain base replay (`replay_go_affected.go`), `TestEdgeInputs` helpers (`edge_inputs_test.go`) |

### 1.6 Names others match on

- **Verdict results.** `pass`, `fail`, `error`, `stalled`, `pass-inherited`.
- **Check results.** Those five, and `unavailable`, `inherited`, `over-budget`, and the one sentence `skipped: no changed path is read`.
- **The stall exit code** 6, and the rule for a gate program's exit: 0 pass, 1 fail, 6 stalled, anything else an error.
- **The check id of the gate program:** `gate:<program name>`.

## 2. What it expects

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| The envelope, the exit codes, the kind registry, settings (`.tillr.toml` `[gate] checks_dir` via `ReadChecksDir` and `ParseChecksDir`; `D-UC23`, `D-UC26`) | [tillr](./tillr.md) | Go import | throughout |
| The check declarations: each direct `*.json` under `[gate] checks_dir` in `.tillr.toml` (default `tools/gate/checks`, or an explicit `--checks` directory, read via `settings.ReadChecksDir` / `settings.ParseChecksDir` ignoring unknown tables and unknown keys; `D-UC23` and `D-UC26` of [the overview](../tillr-utility-contracts.md#811-candidate-and-check-declaration-reads-tolerate-unknown-tillrtoml-tables-and-keys), the designer's decisions from operator requests, which the owner may overturn), with the keys `id label command scope tier budget_ms timeout_ms reads tools needs remember writes exclusive` and no others | the operated repository, outside tillr | files | `checkfiles.go`, `checks.go`, `classify.go`, `change_gate.go`, `tree_check.go` |
| The registry: `digest declarations in_process`, with the digest being the hash of the two arrays | the operated repository, outside tillr | files | `registry.go` |
| The `--gate` program: its exit code, and the fast verdict it writes to the path in `TILLR_FAST_VERDICT_OUT` | the caller's program; in the drain's loop, the change gate (`change-gate.py` under `D-UC16`, replaced by `tillr-gate change-gate` under `D-UC24`) | subprocess, files | `gate.go` |
| `TILLR_HEAVY_LOCK_FD`, an open lock handle | [tillr-drain](./tillr-drain.md) | environment | `checkgroup.go` |
| An inherited `TILLR_FAST_VERDICT_OUT` | [tillr-drain](./tillr-drain.md) | environment | `gate.go` |
| That the fast tier's limit, 9000 ms, equals the limit in `tools/gate/checks/gate-budget.py` | this repository's declared checks | a test | `run.go` |

It reads no store, imports no other utility, and runs no other tillr program.

**The runner scripts (`D-UC16` and `D-UC24`).** Wherever this file says "the repository's gate scripts" as a reader or a caller, it originally meant `change-gate.py`, `tree-check.py` and the modules they imported under `tools/gate/`. `D-UC16` of [the overview](../tillr-utility-contracts.md#81-defaults-come-from-tillrs-installation) moved them into `tools/tillr-gate/`, and `D-UC24` ([§8.9 of the overview](../tillr-utility-contracts.md#89-the-remaining-python-files-move-to-go-and-a-gate-check-prevents-reintroduction)) — both the designer's decisions from operator requests, which the owner may overturn — ports them into compiled `tillr-gate change-gate` and `tillr-gate tree-check` faces sharing `checkresult.Classify` in-process and deletes `tools/tillr-gate/{change-gate,tree-check,classify,change-gate.test}.py`. The check declarations stay the operated repository's own (`[gate] checks_dir` in `.tillr.toml` under `D-UC23`).

## 3. Contract and private

**Contract:**

- `change`, `plan`, `run` and `checks` with the flags above, and the seven exit codes.
- Under `D-UC18` (the designer's decision from an operator request, which the owner may overturn), `shards` with its flags and positional/flag ordering, exit codes (`0`, `1`, `2` and `128 + signum`), refusal to choose a scratch directory itself, refusal of `--cache` in a lane (`TILLR_RUN_ID`), child process-group lifetime guard, `go-test-shards: ` summary and shard-failure lines read by the drain and the roller, and JSON shapes for `--events`, `--record`, `--progress-file` / `TILLR_GO_SHARDS_PROGRESS_OUT` and `TILLR_GO_SHARDS_EVIDENCE_OUT`.
- Under `D-UC19` (the designer's decision from an operator request, which the owner may overturn), `go-affected` with its flags, exit codes (`0`, `1`, `2`, `6` and `128 + signum`), `MAX_SHARDS = 2 * runtime.NumCPU()` (`12` when undetermined) and single-test shard `GOMAXPROCS=1` / `-p 1`, explicit `git` lookup against the shim-bypassed `PATH` in `cmd.Env` with `WritePrivateGitconfig` error propagation, Linux `PR_SET_CHILD_SUBREAPER` lifeline guard, binary stall watchdog, `go-affected: ` progress/summary/failure lines read by the drain, and JSON shapes for `--evidence-out` / `TILLR_GO_AFFECTED_EVIDENCE_OUT` and `--verdicts-in` / `--verdicts-out` (`TILLR_GO_VERDICTS_IN` / `TILLR_GO_VERDICTS_OUT`).
- Under `D-UC24` (the designer's decision from an operator request, which the owner may overturn), `change-gate` and `tree-check` with their flags (`--base`, `--head`, `--logs`, `--only`, `--checks`, `--runner`), `[gate] checks_dir` default resolution under `D-UC23`, `HEAD` checkout verification, `go-build` cache warm-up (`TILLR_GO_BUILD_WARMED=1`), `TILLR_FAST_VERDICT_OUT` / `TILLR_FAST_TREE_TIMING` handling, `checkresult.Classify` outcome mapping, and exit codes (`0`, `1`, `4` and `6`).
- `gate.change` whole. Of `gate.plan`: `plan_id base_sha tree_sha registry_digest`, and per check `check_id reads kind label tier`. Of `gate.verdict`: all eight top-level fields; per check `check_id result duration_ms budget_ms over_budget_ms log_ref`; the inherited failure whole.
- The names of [§1.6](#16-names-others-match-on).
- The remembered-results directory and its file name form, because the gate scripts read it.
- The declaration keys and the registry shape, as what the gate accepts.

**Private:**

- The other check fields of the plan and the verdict; `gate.shadow`.
- Everything `run` prints on standard error: the summary line, the `unavailable` and `remembered pass` lines.
- The watchdog, the budgets' arithmetic, the Go environment memory.

**How the types reach consumers.** Under option A of [OQ-UC1](../tillr-utility-contracts.md#OQ-UC1) the record types move to a small package `tools/tillr-gate/gate` that holds only types, names and decoders, and land, the drain and the view import it. Under option B they stay where they are and consumers read the examples. Either way the copies go.

## 4. How the contract is pinned

In `tools/tillr-gate`, in its fast suite.

- **Existing tests.** `TestThePlanFaceIsConformant`, `TestTheRunFaceIsConformant`, `TestTheGateProgramsExitIsTheVerdict`, `TestRunRecordsAFailedCheckAsAVerdict`, `TestRunExitsFourForACheckThatCannotStart`, `TestTheChangeFaceDerivesTheCandidatesRecord`.
- **Examples.** One `gate.change`, one `gate.plan`, and one `gate.verdict` per result: pass, fail, error, stalled, pass-inherited, and one with an unavailable check. Each is made by the face in process over a fixture registry whose checks are `true` and `false`, and compared whole with the file. Land's hand-built verdict and the trace's hand-typed plan are replaced by these.
- **Exit codes.** A name-set file with the seven codes, compared with the constants. The drain, the adapter and the two gate scripts compare against it.
- **What it accepts.** A test loads every real declaration under this repository's `tools/gate/checks` (plus a fixture exercising a non-default `[gate] checks_dir` in `.tillr.toml` under `D-UC23`) and the registry example. This one reads outside the module by design: the declarations are its input, and a declaration it refuses must fail here before a drain meets it.
- **Events.** The gate keeps the record kinds. The drain's events take names of their own ([the overview's fix for RI-37](../tillr-utility-contracts.md#10-reach-ins-today)), so a program can link both, and `tillr-watch` can know them.
- **Shard runner (`D-UC18`).** Once built, Go unit tests in `tools/tillr-gate/shards` replace `tests/go-test-shards.test.py`, `tools/tillr-land/shards_test.py` and `tools/tillr-land/shards_liveness_test.go` in the same commit, keeping every case.
- **Affected-packages runner (`D-UC19`).** Once built, Go unit tests in `tools/tillr-gate/goaffected` replace `tests/go-affected.test.py` and `tools/gate/checks/go-affected-test.json` in the same landed commit (squashed across per-piece lane commits when built via `build-pieces@v1`), keeping every case (including `TestDiscoverModules`, `TestEdgeInputs`, the refusing-git-shim test, and `TestCheckDeclarationsCoverSelectionInputs` pinning `go-affected.json`'s `exec go run -C tools/tillr-gate . go-affected --root "$PWD" --base "$1" --head "$2"` command and `go-test-tillr-gate.json` coverage over a synthetic repository staging `tools/tillr` and `tools/tillr-gate`).
- **Change-gate and tree-check faces (`D-UC24`).** Once built, Go unit tests in `tools/tillr-gate` replace `tools/tillr-gate/change-gate.test.py` (alongside the Go cases in `tools/gate/change_gate_test.go` and Go AST classification scans in `tools/tillr-gate/classification_scan_test.go`) in the same piece that deletes `tools/tillr-gate/{change-gate,tree-check,classify,change-gate.test}.py`.

## 5. Reach-ins to fix

Owned in this contract:

| ID | Reach-in | Fix | Slice |
| :--- | :--- | :--- | :--- |
| RI-34 | The gate's record types cannot be imported, so each consumer has a copy: land's `verdict.go`, files of the drain, the view's `payloads.go` (which names land as the owner and lacks `inherited_failures`), and `tillr-trace` | Removed: one definition and one set of examples, read by all five | 9 |
| RI-35 | Land recomputes the gate's registry digest and reads the gate's files out of the run directory | Listed as record and place entries | 9 |
| RI-36 | The stall exit code 6 is typed in the gate, the drain, the adapter and two gate scripts | Removed: the gate's exit-code name set | 9 |
| RI-37 | `gate.plan` and `gate.verdict` are registered as event kinds by the gate and by the drain, with different payloads, so no program can link both | Removed: one owner for each kind, and a second name for the drain's wrapped event | 9 |
| RI-38 | The directory `tillr-gate/` under the Git common directory holds the gate's remembered results and the drain's proof files, with no owner stated. Two environment variables carry paths and a file handle between the drain and the gate. The drain parses the gate program's standard error | Listed as place entries; the parsed text becomes a record field | 9 |
| RI-39 | The view models `land.candidate` and `land.attempt`, which land does not write | Removed | 9 |

Cross-references to reach-ins owned in other contracts: `RI-46` ([`tillr-watch.md`](./tillr-watch.md#5-reach-ins-to-fix)) and `RI-47` ([`tillr-loop.md`](./tillr-loop.md#5-reach-ins-to-fix)).

## 6. Build slices

| Slice | Pair | What it builds | Done when |
| :--- | :--- | :--- | :--- |
| 9 | `tillr-gate` → its five readers | The gate's `contract/`: the three records with examples for pass, fail, error, stalled and pass-inherited; exit codes; the places it writes. One owner per event kind. Clears RI-34 to RI-39 | Each of the five readers decodes the gate's own example files in its tests |

## 7. Decision Ledger

`D-UC18`, `D-UC19`, `D-UC23`, and `D-UC24` are designer decisions made from operator requests, not owner rulings; the owner may overturn any of them.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-UC18"></a>`D-UC18` | **From an operator request; the designer's decision, not an owner ruling.** `tools/go-test-shards.py`, `tests/go-test-shards.test.py` and `tools/tillr-land/shards_test.py` are ported to Go as `tillr-gate shards` (`tools/tillr-gate/shards`) with identical CLI flags, exit codes, `go-test-shards: ` output lines, JSON progress/evidence/event/duration records, `--cache` lane refusal, child process-group lifetime guard, and refusal to choose a scratch directory itself; the Python script, both Python test files and `tools/tillr-land/shards_liveness_test.go` are deleted in the same change alongside updates to `.justfile`, `.github/workflows/ci.yml`, `tools/gate/checks/`, `tools/gate/go-test-edges.json`, `tools/gate/go_affected.py` and `tests/go-affected.test.py`, `tools/tillr-roll/` and `tests/tillr-roll.test.py`, `tools/tillr-drain/drain/shard_balance_test.go`, linked documents, and `just pack-sync`, with coupled callers and test suites kept inside the same plan piece fences. **Rejected:** omitting `tests/tillr-roll.test.py` or `tests/go-affected.test.py` from caller piece fences, adding a fourteenth Go module, defaulting scratch to `/tmp`, keeping Python files | 2026-11-25, designer, from an operator request | [§8.3 of the overview](../tillr-utility-contracts.md#83-the-go-test-shard-runner-moves-to-go) | `bc431c25` |
| <a id="D-UC19"></a>`D-UC19` | **From an operator request; the designer's decision, not an owner ruling.** `tools/gate/go_affected.py` and `tests/go-affected.test.py` are ported to Go as `tillr-gate go-affected` (`tools/tillr-gate/goaffected`) with identical CLI flags, exit codes (`0`, `1`, `2`, `6` and `128 + signum`), `go-affected: ` progress/summary/failure lines plus [`D-GR52`](../../reference/gate.md#D-GR52) `SIGQUIT` case extraction and bounded `fork-check: triage --` failure output, JSON evidence and `cfix` package-verdict files, `MAX_SHARDS = 2 * runtime.NumCPU()` (`12` if undetermined), `GOMAXPROCS=1` and `-p 1` on `-parallel 1` shards, explicit `git` resolution against the shim-bypassed `PATH` in `cmd.Env` with `WritePrivateGitconfig` error propagation, Linux `PR_SET_CHILD_SUBREAPER` lifeline guard, and binary stall watchdog; `tools/gate/checks/go-affected.json` invokes `exec go run -C tools/tillr-gate . go-affected --root "$PWD" --base "$1" --head "$2"`, and `TestCheckDeclarationsCoverSelectionInputs` in `tools/tillr-gate/goaffected` asserts that command and `go-test-tillr-gate.json` coverage while staging `tools/tillr` and `tools/tillr-gate` in its synthetic repository fixture; `tools/gate/go_affected.py`, `tests/go-affected.test.py` and `tools/gate/checks/go-affected-test.json` are deleted in the same change alongside updates to `tools/gate/checks/go-affected.json`, `tools/gate/checks/go-test-tillr-*.json`, `tools/gate/go-test-edges.json`, `tools/go-test-shards.py` and `tests/go-test-shards.test.py` (or `tools/tillr-gate/shards`), `tools/gate/checks/go-edges.py`, `tools/gate/checks/go-module-inventory.py` and `go-module-inventory.json` (**subsequently ported to `tools/gate/repo-gate` subcommands with the `.py` files deleted under `D-UC24`**), `tools/gate/checks/change_checks_test.py`, `tools/tillr-drain/drain/replay_go_affected*.go`, linked documents, and `just pack-sync`, with `tools/tillr-gate/` (and `tests/tillr-docs.test.py` when `main.go` changes), `yolo-packs/tillr/`, coupled callers and test suites kept inside the cutover/deletion plan piece fences, and every `build-pieces@v1` `write` piece that modifies files formatting, committing on the lane branch, and finishing via `land` so `Trunk.Squash` squashes `base_sha..head_sha` into one landed trunk commit. **Rejected:** instructing a `build-pieces@v1` write piece to leave changes uncommitted in the worktree, invoking bare `tillr-gate go-affected` on `PATH` or omitting `--root "$PWD"` in `go-affected.json`, requiring `"tillr-gate go-affected"` without staging `tools/tillr` and `tools/tillr-gate` in `TestCheckDeclarationsCoverSelectionInputs`, omitting `tools/tillr-gate/`, `tests/go-test-shards.test.py`, `go-edges.py`, `go-module-inventory.py` or `change_checks_test.py` from the cutover/deletion node's writable paths, passing bare `"git"` to `exec.Command` or discarding `WritePrivateGitconfig` errors, adding a fourteenth Go module, keeping Python files | 2026-11-25, designer, from an operator request; amended 2026-11-26 | [§8.4 of the overview](../tillr-utility-contracts.md#84-the-affected-packages-calculator-moves-to-go), [§8.9 of the overview](../tillr-utility-contracts.md#89-the-remaining-python-files-move-to-go-and-a-gate-check-prevents-reintroduction) | `8231d777` |
| <a id="D-UC23"></a>`D-UC23` | **From an operator request; the designer's decision, not an owner ruling.** Amends `D-UC16` and `D-UC11`: `.tillr.toml` gains `[gate] checks_dir` (`DefaultChecksDir = "tools/gate/checks"`, validated in `tools/tillr/settings` as a clean repository-relative subdirectory outside `.git` with invalid paths and unreadable/malformed `.tillr.toml` files refused rather than falling back, unknown tables and keys refused by strict startup `settings.Read` / `ReadWithoutLanding` and ignored by check-declaration readers `settings.ReadChecksDir` / `ParseChecksDir` as **amended by `D-UC26`**, reported in `StartupLine()`, and reloaded in place on landing when `settings.Read` succeeds); the fast gate (`tools/tillr-loop/loop/loop.go`, `flags.go`, `tools/tillr-gate/change_gate.go` and `tree_check.go` ported under `D-UC24`, plus `checks.go` and `classify.go`), trunk proof (`tools/tillr-drain/internal/gatespans/heavy_steps.go`, passing `--checks <checks_dir>` to `tillr-gate checks --heavy-tree`), fixer gate (`tools/tillr-drain/drain/fixer_gate.go`, `tools/tillr-drain/fixer/fixer_gate.go`, `tools/tillr-loop/loop/loop.go`, plus subtracting `<checks_dir>/` and `.tillr.toml` from fixer fences in `tools/tillr-drain/drain/trunk.go`), format check (`tools/tillr-drain/internal/boundary/format_check.go`), and drain check-declaration and recovery readers (`steps.go`, `gate_recovery.go`, `obstacle_hold.go`, `workflow_task_check.go`) all read `[gate] checks_dir` via `settings.ReadChecksDir` / `ParseChecksDir` (`D-UC26`), while `tillr-loop gate` and `self-check` preserve explicit `--registry` > `TILLR_LOOP_REGISTRY` > `<worktree>/<checks_dir>` > `<worktree>/tools/gate/checks` precedence (forwarding `--checks <dir>` to the change-gate runner when `--registry` or `TILLR_LOOP_REGISTRY` names a directory rather than a `.json` file), `tools/tillr-loop` and `tools/tillr-gate` update `go.mod`/`go.sum`, and `just pack-sync` syncs `yolo-packs/tillr/`. **Rejected:** adding `--checks` flags to `tillr-drain loop`, placing `checks_dir` in `gate-policy.json`, silently falling back to `tools/gate/checks` on invalid `.tillr.toml`, applying `.json` `TILLR_LOOP_REGISTRY` files to revision checks | 2026-11-25, designer, from an operator request; amended 2026-11-26, 2026-11-28 | [§8.8 of the overview](../tillr-utility-contracts.md#88-the-check-declarations-directory-is-configured-in-tillrtoml), [§8.9 of the overview](../tillr-utility-contracts.md#89-the-remaining-python-files-move-to-go-and-a-gate-check-prevents-reintroduction), [§8.11 of the overview](../tillr-utility-contracts.md#811-candidate-and-check-declaration-reads-tolerate-unknown-tillrtoml-tables-and-keys) | `501ee3cc` |
| <a id="D-UC24"></a>`D-UC24` | **From an operator request; the designer's decision, not an owner ruling.** All remaining tracked Python files and extensionless Python shebangs are eliminated and guarded against return: `tools/tillr-gate/{change-gate,tree-check,classify,change-gate.test}.py` port to Go as compiled `tillr-gate change-gate` and `tillr-gate tree-check` faces (sharing `checkresult.Classify` in-process under `classification_scan_test.go` rules and preserving `D-UC23` and `D-UC26`'s `--checks` / `.tillr.toml` `[gate] checks_dir` resolution via `settings.ReadChecksDir(".")`, with Go tests in `tools/tillr-gate`, `tillr-loop` invoking `tillr-gate change-gate` and `tillr-gate tree-check` directly instead of `python3` via `resolveGateRunner`, and `runDrainTests` in `committed_events_main_test.go` building `tools/tillr-gate` on `PATH` for pre-roll `drain` tests); `tools/gate/checks/{go-edges,go-module-inventory}.py` port to `tools/gate/repo-gate` subcommands; `tools/tillr/examples/recorded-verdict/{hook,prepare,stage}.py`, `tools/tillr/store/testdata/crash_writer.py`, `tests/{format,observatory-dev,tillr-build,tillr-muse-backend,tillr-scratch}.test.py` and `.justfile`'s `format` recipe (`#!/usr/bin/env python3`) and `tillr-build` `os.replace` call move to Go / POSIX shell (with Pi shell helpers dropping `require_harness python3`, and `README.md` and `docs/guide.md` dropping Python 3 from install prerequisites); `docs/research/go-test-caching-experiments/{baseline_timings,proto_content_cache,proto_fine_shards,proto_sandbox_inputs,test_prototypes}.py` are deleted with `docs/research/go-test-caching-experiments.md` citing ancestor commit `b9a403d7`; every deleted `.py` file's callers, gate declarations, edge inventories, Markdown links and `just pack-sync` mirror update in matching plan piece fences; and the final piece adds a fast gate check under `tools/gate/checks` (with zero allowlist exemptions) refusing tracked `*.py` files and extensionless Python shebangs, verified to fail on a fixture adding a Python file. **Rejected:** keeping or exempting `tillr-gate/*.py`, `go-edges.py`, `go-module-inventory.py` or `docs/research/go-test-caching-experiments/*.py`; porting 2,014 lines of superseded research prototypes to dead Go code; adding the `no-python` check before earlier pieces delete `.py` files; running `drain` tests against pre-roll `tillr-gate` on `PATH` without building candidate `tools/tillr-gate` | 2026-11-26, designer, from an operator request; amended 2026-11-28 | [§8.9 of the overview](../tillr-utility-contracts.md#89-the-remaining-python-files-move-to-go-and-a-gate-check-prevents-reintroduction), [§8.11 of the overview](../tillr-utility-contracts.md#811-candidate-and-check-declaration-reads-tolerate-unknown-tillrtoml-tables-and-keys) | `ff91d16e`, `1eeef862` |
