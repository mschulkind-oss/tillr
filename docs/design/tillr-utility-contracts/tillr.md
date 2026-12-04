---
title: "Contract: tillr (the library)"
status: accepted
stage: DECIDED
tags: [tillr, contract, library]
summary: "What the tillr library provides to every other tillr utility and what it expects: the record envelope, the six exit codes, the event log, the store opener and its three registries, the board definition, settings, the Vantage index reader and the watch rules. It expects nothing from another utility by design, and reads four of their tables."
depends-on:
  - ../tillr-utility-contracts.md
---

# Contract: tillr (the library)

**Status:** The contract examples and the contract check are not built: `fd -t d '^contract$' tools` finds nothing. The lists below describe what the code provides and reads; the watch rows follow [the watch design](../tillr-watch.md). This is one of the thirteen files of [every tillr utility has a written contract](../tillr-utility-contracts.md), which defines entry, expectation, contract example, reach-in and part, and holds the rules, the one open question and the build order. Which parts are contract and which are private is the designer's decision, and the owner may overturn it.

**What it is.** A Go library at `tools/tillr` with no program of its own. Every Go utility links it. This contract covers seven packages others can import (`record`, `event`, `store`, `definition`, `settings`, `vantage`, `watch`) and one that holds only tests (`conformance`). The library also holds `checkresult` and `notify`, which this contract does not list yet.

## 1. What it provides

### 1.1 Faces

None. The faces that operate the store belong to [tillr-store](./tillr-store.md).

### 1.2 Go packages

| Package | What it answers | Linked by | Names they use |
| :--- | :--- | :--- | :--- |
| `record` | The envelope every record is wrapped in, and the exit codes | every Go utility except `tillr-watch` | `Envelope Producer Subject Encode Decode System SupportedVersion ErrUnsupportedVersion ErrForeignSystem`, and `ExitOK ExitNegative ExitUsage ExitIncompatible ExitExternal ExitInternal` |
| `event` | The registry of event kinds and the one way to append an event | drain, gate, item, land, run, store, view | `Register Lookup Kinds Event Append EventsDDL` |
| `store` | Opening, migrating, reading and writing the SQLite store | every Go utility except the gate and the dispatcher | Opening: `Open OpenRead OpenMigrated OpenOption WithBusyTimeout`. Transactions: `Store Reader Tx` with `ReadTx WriteTx Query QueryRow Exec Append Events EventsOfKind EventsSelected EventSelection`. Registries: `RegisterDDL RegisterColumn RegisterMaterializer`. Fixtures: `Seed InitFixture`. Upkeep: `Checkpoint CheckpointOwner CreateAndOwnCheckpoints Recover NeedsRecovery Fingerprint SchemaVersion IsBusy`. Guards: `HoldsWrite CheckIO ReportIO`. Tracing: `FlushSQLiteTraceAtExit` |
| `definition` | The item lifecycle: states, transitions, prerequisites, hooks | store, item, drain, view | `Definition ForStore ForReader Set Read Record GitLanding GitLandingName Hooks OccupiedStatesError`, and the four prerequisite names |
| `settings` | The repository's `.tillr.toml` | cli, drain, gate (`D-UC23`, `D-UC26`), item, loop (`D-UC23`, `D-UC26`), run | `Read ReadWithoutLanding ReadChecksDir ParseChecksDir Settings DefaultTrunkBranch DefaultChecksDir`, and `PushNone PushTip PushGreen` ([`D-UC23`](../tillr-utility-contracts.md#88-the-check-declarations-directory-is-configured-in-tillrtoml), [`D-UC26`](../tillr-utility-contracts.md#811-candidate-and-check-declaration-reads-tolerate-unknown-tillrtoml-tables-and-keys)) |
| `vantage` | The one decoder of the Vantage question index | drain, item, view | `ParseIndex RunIndexCommand DefaultIndexCommand IndexCommandName IndexError Question QuestionAnswered QuestionSource VantageQuestions Preloaded WithoutQuestions` |
| `watch` | Watch rules, their evaluation and their delivery | `tillr-watch` only | `LoadRules Rule Evaluator Notice Bundle` |
| `buildstamp` | The binary's build stamp and embedded `SupportRevision` (`D-UC25` of [the overview](../tillr-utility-contracts.md#810-the-loop-verifies-support-files-and-install-root-revision-at-startup), the designer's decision from an operator request, which the owner may overturn) | cli, drain (`D-UC25`), gate, item, land, loop, roll, run, store, trace, view, watch | `Read Stamp` (including `SupportRevision` under `D-UC25`) |
| `setupcheck` | Pre-start verification of adapters, workflows, and installed support-file / `support-revision` parity (`D-UC25`) | cli, drain (`D-UC25`) | `CheckAdapter CheckBriefTemplate ResolveWorkflowFile` (plus install-root support-file and `support-revision` verification under `D-UC25`) |

### 1.3 Records and event kinds

The envelope has nine fields: `record_version`, `kind`, `id`, `producer` (`system`, `utility`, `version`), `created_at`, `subject` (`kind`, `id`), `correlation_id`, `idempotency_key`, `payload`. `Decode` refuses a version other than 1 and a system other than `tillr`.

| Event kind | Owner | Payload fields |
| :--- | :--- | :--- |
| `fixture.seed` | `store` | `records` |
| `store.definition.set` | `store` | `old_sha256 new_sha256` |
| `store.judge-grants-archived` | `store` | the archived rows |
| `watch.alert.opened` | `watch` | `alert_id rule_id subject_key severity receiver opened_seq` |
| `watch.alert.acknowledged` | `watch` | `alert_id rule_id subject_key severity by note` (plus optional `item_id` when `--item` is given; [`../tillr-watch.md` Section 6.10](../tillr-watch.md#610-tracking-an-alert-cause-with-an-open-queue-item-d-tw67)) |
| `watch.alert.tracked` | `watch` | `alert_id rule_id subject_key severity item_id by note` ([`../tillr-watch.md` Section 6.10](../tillr-watch.md#610-tracking-an-alert-cause-with-an-open-queue-item-d-tw67)) |
| `watch.alert.silenced` | `watch` | `alert_id rule_id subject_key severity reason`, plus `until` or `until_change` |
| `watch.alert.reopened` | `watch` | `alert_id rule_id subject_key severity receiver cause` (plus `item_id item_state` on `tracked-item-landed` and `tracked-item-closed`) |
| `watch.alert.resolved` | `watch` | `alert_id rule_id subject_key severity resolved_seq reason` (including `reason: "item-<state>"` under [`D-TW63`](../tillr-watch.md#D-TW63), plus optional `receiver`, `note`, and `item_id` under [`D-TW67`](../tillr-watch.md#D-TW67)) |
| `watch.rule.set` | `watch` | `rule_id by` |
| `watch.rule.reset` | `watch` | `rule_id by` |

### 1.4 Tables

`events`, with its append-only triggers and two indexes; `meta`; `schema_migrations`; and for the watch rules `alert_episodes` (including `tracking_item_id` and `tracked_lag_pair` under [`D-TW67`](../tillr-watch.md#D-TW67)), `foreground_delivery`, `watch_rule_overrides` and `watch_rule_baselines` ([`D-TW66`](../tillr-watch.md#D-TW66)). `events` is read with raw SQL by the drain, the view, the item utility and land. The four watch tables have no reader outside the library and `tillr-watch` (`rg -n 'alert_episodes|foreground_delivery|watch_rule_overrides|watch_rule_baselines' tools -g '*.go' -g '*.py' -g '!tools/tillr/watch/**' -g '!tools/tillr-watch/**'` returns nothing).

### 1.5 Files and environment

| Place | Read by |
| :--- | :--- |
| The store file, and beside it `-wal`, `-shm` and `-checkpoint-owner` | every utility that opens the store; `tillr-store`'s inventory |
| The `meta` row `store.definition` | `definition` |
| `.tillr.toml` at the repository root, written by people | `settings` |
| `<install_root>/tillr/buildstamp/support-revision` (mirrored from `tools/tillr/buildstamp/support-revision` by `pack-sync` under `D-UC25`) | `buildstamp` (`//go:embed`), `setupcheck` |
| `TILLR_INSTALL_ROOT` | `setupcheck`, `tillr-run`, `tillr-loop`, `tillr-item` |
| `TILLR_SQLITE_TRACE` | the library, the gate, land, the roller |

### 1.6 Names others match on

- **Exit codes.** 0 done, 1 a negative decision, 2 usage, 3 incompatible, 4 an external failure, 5 an internal failure.
- **The system name** `tillr` and **the record version** 1; **the schema version** 6.
- **The default definition's name** `git-landing`, and the prerequisite names `fence`, `design-document`, `design-questions`, `owner-clean`.
- **A question's answered state** `answered`.

One sentence is compared by another utility, and the contract makes it private: the recovery remedy in `store/recover.go`, which the view repeats in `apierror.go` and tests for.

## 2. What it expects

The library is the bottom of the build: its `go.mod` requires no other tillr module. What it reads from others:

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| Rows of `items` (`item_id`, `state`, `seat`, `waiting_on`), to refuse a definition that drops a state items hold, evaluate the `items` watch projection, auto-close terminal item-subject episodes (`D-TW63`), and validate/reconcile item-tracked alerts (`D-TW67`) | [tillr-item](./tillr-item.md) | SQL | `definition/store.go`, `watch/tillr_source.go`, `watch/lifecycle.go`, `watch/eval.go` |
| Rows of `workflow_selections` (`item_id`, `workflow`), to evaluate `workflow:<name>` watch rule scopes (`D-TW31`) | [tillr-drain](./tillr-drain.md) | SQL | `watch/tillr_source.go` |
| `workflow_selections`, `graph_revisions`, `node_runs`, rewritten when a store moves to schema version 6 | [tillr-drain](./tillr-drain.md) | SQL | `store/judge_migration.go` |
| `item_grants`, a table of earlier schema versions, archived and dropped by the same migration | [tillr-item](./tillr-item.md) | SQL | `store/judge_migration.go` |
| The owners' registrations, made when their packages load: the library composes the schema from whatever the running program linked | every utility that owns a table or a kind | Go, at load | `store/registry.go` |
| The Vantage index command's JSON: `id state title line preference leaning blockedOn` | `vantage-check`, outside tillr | subprocess | `vantage/vantage.go` |
| For each watch rule, the kinds it names and the payload fields its text addresses | the kind's owner | SQL on `events` | `watch/pattern.go` |

## 3. Contract and private

**Contract:**

- The envelope's nine fields, the two refusals of `Decode`, and the six exit codes.
- The `event` and `store` names listed in [§1.2](#12-go-packages), and the rule that a second owner for a kind or a different DDL for an owner is refused.
- The `events` table's columns, and that it accepts no update and no delete.
- `definition`, `settings` and `vantage` by the names listed.
- The names of [§1.6](#16-names-others-match-on).
- The watch rule file format, which a rule author depends on.

**Private:**

- `meta` and `schema_migrations`, their keys, and the schema digest.
- Every error sentence, the recovery remedy included. A consumer branches on `NeedsRecovery`.
- The trace format, and the guard counters the drain's tests read (`WholeLogReads`, `EventLogReads`, `OpenWriteTransactions`). These stay exported for tests and are not listed.
- `CompatibilityJudgeGraph`, which rewrites a drain workflow from inside the library.
- `alert_episodes`, `foreground_delivery`, `watch_rule_overrides` and `watch_rule_baselines`.

`Reader.Query` and `Tx.Exec` stay, because every owner reads its own tables through them. What changes is that a query naming a table the caller does not own must match a table entry in the owner's contract.

## 4. How the contract is pinned

All pins live in `tools/tillr` and run in its fast suite.

- **Exists.** `TestTheFourContractPiecesArePresent`, `TestTheExitCodesAreTheContract`, `TestTheEnvelopeRefusesAnUnsupportedVersionAndAForeignSystem`, `TestTheKindRegistryRefusesASecondOwner`, `TestTheEventUtilitysDDLIsAppendOnly` and `TestTheStoreUtilityRegistersItsOwnContract`, and the import guard in `definition/definition_test.go`.
- **Packages.** One file per package uses every listed name with the caller's types, so a rename or a changed signature fails to compile in the library.
- **The envelope.** One example file per field arrangement, encoded and decoded by the test.
- **Tables.** The `events` columns are compared with the list; a test opens a store and reads each listed column.
- **Builders.** `store` publishes a builder that makes an empty store with every linked owner's schema, and one that appends an event through `Tx.Append`. Other utilities' builders are built on these two.
- **The contract check.** It lives in `conformance`, as [the overview](../tillr-utility-contracts.md#72-the-contract-check) describes, and reads every utility's contract directory.

## 5. Reach-ins to fix

Owned in this contract:

| ID | Reach-in | Fix | Slice |
| :--- | :--- | :--- | :--- |
| RI-40 | The library provides no typed read of any table, so every reader is a string of SQL typed where it is used | Fixed pair by pair, as each owner gains readers | every slice |
| RI-41 | The library reads tables of utilities above it: `store/judge_migration.go` names `items`, `workflow_selections`, `node_runs` and `graph_revisions`, and `definition/store.go` reads `items` | Removed: the owner provides the migration step and the check | 10 |
| RI-45 | The store-recovery wording is typed in the library and in the view | Removed: a name beside the sentence | 10 |

Cross-references to reach-ins owned in other contracts: `RI-42` ([`tillr-store.md`](./tillr-store.md#5-reach-ins-to-fix)) and `RI-44` ([`tillr-cli.md`](./tillr-cli.md#5-reach-ins-to-fix)).

## 6. Build slices

| Slice | Pair | What it builds | Done when |
| :--- | :--- | :--- | :--- |
| 5 | The contract check | The check of [§7.2 of the overview](../tillr-utility-contracts.md#72-the-contract-check) in the conformance suite, with its list of allowed exceptions equal to what is left of [§10 of the overview](../tillr-utility-contracts.md#10-reach-ins-today), and the gate's selection rule of [§7.1 of the overview](../tillr-utility-contracts.md#71-the-steps) | A new import of another utility's package with no expectation fails the check. A change under a `contract/` path selects its consumers' contract tests |
| 10 | `tillr` → every utility | The library's entries: the names each utility uses of each package. The library stops reading tables above it. Clears RI-41, RI-45 | `rg 'FROM items' tools/tillr` finds nothing outside tests |
| 14 | The store, the watch and the dispatcher | The registrations as entries, one program list, the watch under the four pieces. Clears RI-42 to RI-44, RI-46 | The contract check's list of allowed exceptions is empty, and the check has no such list |

## 7. Decision Ledger

`D-UC26` is a designer decision made from an operator request, not an owner ruling; the owner may overturn it.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-UC26"></a>`D-UC26` | **From an operator request; the designer's decision, not an owner ruling.** Answering the first build run's definition obstacle on `c1`, `c5`, `c6` and `c7` and amending `D-UC23`, `D-UC24` and `D-UC11`: `settings.Read` and `settings.ReadWithoutLanding` stay strict (`D-RT7`), refusing unknown tables, unknown keys, wrong types, invalid values and unreadable/malformed `.tillr.toml` at `tillr-drain loop` startup, `tillr-drain loop --check`, `reloadSettingsOnLanding`, `tillr-cli doctor` and `tillr-item`; `tools/tillr/settings` adds `ReadChecksDir(root)` and `ParseChecksDir(path, raw)`, which validate TOML syntax, table `[gate]` when present, and `gate.checks_dir` when present with the same clean relative-subdirectory refusal rule (never falling back to `"tools/gate/checks"` on unreadable/malformed `.tillr.toml`, non-table `[gate]`, or invalid `gate.checks_dir`) while ignoring all other keys in `[gate]` and all other tables; every candidate, gate, classification and trunk-proof check-declaration reader (`UnformattedRepoFiles` in `internal/boundary/format_check.go`, `checkNodeTasks` in `workflow/workflow_task_check.go`, `composeGate` and `revisionCheck` in `tools/tillr-loop/loop/loop.go`, `resolveChecksDir` in `tools/tillr-gate/change_gate.go`, `checksFace` in `checks.go`, `commitSet` and `worktreeSet` in `classify.go`, `gateFailureContext` and `gateCheckReads` in `drain/steps.go`, `runDirectGateChecks` in `drain/gate_recovery.go`, `fixerCheck` in `drain/fixer_gate.go`, `FixerHeavyDeclaration` in `fixer/fixer_gate.go`, `HeavyCheckDeclarations` and `JudgeHeavy` in `internal/gatespans/heavy_steps.go`, `gateCheckInventory` in `drain/obstacle_hold.go`, and `fixerGateCodePaths` in `drain/trunk.go`) switches from `settings.Read` to `ReadChecksDir` / `ParseChecksDir` (skipping `<checks_dir>` scanning in `steps.go` and `workflow_task_check.go` on `ReadChecksDir` error rather than falling back to `DefaultChecksDir`, and keeping `l.settingsUnreadable()` on trunk drift), while `tillr-land` and the non-format settlement checks read no candidate `.tillr.toml` at all, and the build commit message states the rule (`StagePackMirror` updates `yolo-packs/tillr/` on settlement). **Rejected:** relaxing `settings.Read` at loop startup, ignoring candidate `[gate] checks_dir` and reading only trunk's `checks_dir`, decoding unrelated `.tillr.toml` tables in a permissive full-`Settings` reader, falling back to `"tools/gate/checks"` on malformed TOML or invalid `gate.checks_dir` | 2026-11-28, designer, from an operator request | [§8.8 of the overview](../tillr-utility-contracts.md#88-the-check-declarations-directory-is-configured-in-tillrtoml), [§8.11 of the overview](../tillr-utility-contracts.md#811-candidate-and-check-declaration-reads-tolerate-unknown-tillrtoml-tables-and-keys) | `00d3ef1c` |
