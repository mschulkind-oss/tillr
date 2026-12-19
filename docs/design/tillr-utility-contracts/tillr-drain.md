---
title: "Contract: tillr-drain"
status: accepted
stage: DECIDED
tags: [tillr, contract, drain]
summary: "What tillr-drain provides to the other tillr utilities and what it expects from them: its faces, its reader packages, the planner's answer, the hold reasons and their rules, its tables, its event kinds and the run directory. It is the largest provider and the largest consumer, and the pair it forms with tillr-view is the first slice of the build."
depends-on:
  - ../tillr-utility-contracts.md
---

# Contract: tillr-drain

**Status:** Initial provider examples and checks in `tools/tillr-drain/contract/` and `tools/tillr-drain/contract_test.go` have landed on `HEAD` (`03cbaa7e`, Slice 1a / `t01`); `SessionGrace`, the `drain.*` event-kind name set, command-package pins, and store-only readiness/waiting entries remain to build in later slices ([`tillr-utility-contracts.md` §8.12](../tillr-utility-contracts.md#812-slice-1-splits-what-tillr-view-can-verify-today-from-new-drain-entries-and-store-only-readiness)). The lists below describe what the code provides and reads. This is one of the thirteen files of [every tillr utility has a written contract](../tillr-utility-contracts.md), which defines entry, expectation, contract example, reach-in and part, and holds the rules, the two open questions and the build order. Which parts are contract and which are private is the designer's decision, and the owner may overturn it.

**What it is.** The drain plans the queue and drives the other utilities through it. It is one Go module at `tools/tillr-drain` with a command package, the engine package `drain`, and a set of smaller packages. The command package and `drain` are two **parts**: each has its own test suite, and a change in one can break the other's.

## 1. What it provides

### 1.1 Faces

`faceList` in `main.go` names them: `probe-backend`, `workflow`, `why`, `policy`, `plan`, `once`, `split`, `retry`, `clear-fault`, `accept-rewrite`, `acknowledge-patch-move`, `push`, `sweep-refs`, `acquit`, `examine`, `set-aside`, `boundary`, `resume`, `scale`, `stop`, `restart`, `loop`.

Exit codes are the library's six. These faces are run or named by another utility:

| Face | Read by | Arguments they pass | What they read back |
| :--- | :--- | :--- | :--- |
| `why --json` | `tillr-view` | `--store --root --json`, and optionally `--now --policy --lanes --questions-index - --questions-cmd` | One JSON object: `rows`, `summary`, `build`, and also `alarms`, `lanes`, `definition`, `trunk`. A row has `place item_id state position reason why class where mover since class_source waiting_on decision lane_status lane_reason refusals landing`. The summary has `lanes_busy lanes_reserved lanes_workers lanes_examining lanes_offered running could_run held owner_waiting drain_next design_next operator_next` |
| `loop --check` | `tillr-roll` | `--root --store --gate --land --verdict` | Exit 3 for a store this build cannot open, and the printed line `tillr-drain: schema migration required`; under `D-UC25` ([the overview](../tillr-utility-contracts.md#810-the-loop-verifies-support-files-and-install-root-revision-at-startup), the designer's decision from an operator request, which the owner may overturn), exit 2 naming both the binary and the missing support file or mismatched `<install_root>/tillr/buildstamp/support-revision` |
| `loop` | `tillr-roll`'s keeper, `tillr-store`'s schema test | `--root --gate --land --verdict --policy --lanes` and more | The process itself, found by name; the loop result file |
| `restart --wait` | `tillr-roll` | `--root --wait` | Two printed lines; the second holds the answer word `restarted` or `refused` |
| `stop` | the keeper | `--root` | Exit 0, or 2 when there is nothing to stop |
| `plan` | `tillr-view`'s tests | `--store --input --output` | A file holding an array of `drain.decision` records |
| `retry`, `clear-fault`, `acknowledge-patch-move`, `push`, `probe-backend` | people; `tillr-item` and `tillr-view` print them as remedies | — | — |

`StopExitCode` maps the loop's stop reason to its exit: `queue-drained` and `operator-stop` are 0, `host-boundary-violation` and `lanes-leased` are 1, `gate-harness-error` is 4, anything else 5.

### 1.2 Go packages

| Package | What it answers | Linked by | Names they use |
| :--- | :--- | :--- | :--- |
| `holdrules` | For a hold reason: its class, where it sits, who moves it | view | `For Rule Rules` |
| `obstacles` | The recorded obstacle holds | view | `Hold Read`; tests `HeldKind NewHold` |
| `alarms` | Backend alarms | view | `Alarm Closed Print Read ReadPolicy Window` |
| `faults` | Item faults that hold a lane | view | `Read` |
| `heavy` | The trunk's proof state | view | `Green HeavyStatus ProofAge ReadStatus` |
| `lanestate` | Which lanes hold a candidate | view | `Read` |
| `ownercriteria` | Criteria only the owner can meet | view | `OwnerCriterion ReadOwnerCriteria` |
| `patchmoves` | Patch-branch moves awaiting acknowledgment | view | `Pending`; tests `Acknowledge` |
| `presence` | Whether a loop owns the store; dead runs | view | `DeadRuns Owner SessionOwnerGone`; tests `CurrentOwner OpenLoopPresence StoreIdentity` |
| `preserved` | Work kept from ended runs | view | `PreservedWork ReadPreservedWork` |
| `quota` | Provider quota readings | view | `ProbeInterval QuotaStatus ReadStatuses`; tests `DDL QuotaWindow` |
| `restart` | The restart request, answer and build fact, read and written | view | `Answer AnswerRefused AwaitAnswer Build BuildFact ErrSuperseded File FileDigest LauncherCandidate PublishBuild ReadBuild ReadState Request Restarter RoleDrain RoleView` |
| `spend` | Recorded cost | view | `Read` |
| `stop` | Why the loop stopped, as a sentence and a next step | view | `Explain Explanation` |
| `redcap` | The gate policy; the red-cap hold type | land | `Hold` |
| `drain` | The engine | the command package; `tillr-store` and `tillr-watch`, for no name | see [§3](#3-contract-and-private) |

### 1.3 Records and event kinds

Records: `drain.decision` (written to `plan`'s output file), `drain.loop` (the loop result file), and the push outcome printed by `push --json`.

Event kinds: the drain registers its kinds under the owner `drain`, found with `rg -o '"drain\.[a-z0-9.\-]+"' tools/tillr-drain -g '!*_test.go'`. Other utilities read these by name:

| Kind | Read by | Fields they read |
| :--- | :--- | :--- |
| `drain.refusal` | view, item, watch rules | `step item_id detail replan` |
| `drain.revert` | view, item, watch rules | `result landing item_id run_id` |
| `drain.graph-completed` | item | `item_id` |
| `drain.started`, `drain.node-advanced` | view | `decision.item_id`, `decision.run_request.run_id` |
| `drain.gate-stall` | view | `candidate.item_id` |
| `drain.post-landing-action` | view | `action what detail kind` |
| `drain.lane-refused`, `drain.lane-restored` | view | `reason detail` |
| `drain.retry.ack` | view | the retry's id |
| `drain.obstacle-hold`, `drain.obstacle-hold-cleared` | view (through `obstacles`) | the `Hold` |
| `drain.restart-request`, `drain.restart-answer`, `drain.build-started` | view (through `restart`), `tillr-roll` | `role revision digest modified` |
| `drain.roll-failed` | written by `tillr-roll`, read by `alarms` | `commit step detail mover` |
| `drain.orphaned`, `drain.repair-held`, `drain.examined` | view | kind only |

The drain also appends `gate.plan` and `gate.verdict` events, which wrap the gate's records with nine fields of its own, and `boundary.check` and the five `call.*` kinds.

### 1.4 Tables

The drain's tables are in [the overview's list](../tillr-utility-contracts.md#23-who-owns-which-table). These are read from outside with the reader's own SQL:

| Table | Read by |
| :--- | :--- |
| `dispatches` | view, `tillr-trace` |
| `drain_passes`, `drain_pass_spend`, `drain_sessions`, `gate_spans`, `backend_windows` | view |
| `node_runs`, `node_artifacts`, `node_reused`, `graph_revisions` | view; the library's judge migration |
| `retries` | view, item |
| `workflow_selections` | item, the library's judge migration |
| `trunk_history` | land, which also writes it |
| `trunk_rewrites` | land, item |
| `last_designers`, `comment_runs`, `comment_deliveries`, `comment_arrivals`, `comment_reply_states`, `comment_confirmation` | view |

The rest have no reader outside the drain's module.

### 1.5 Files, refs and environment

| Place | Read by |
| :--- | :--- |
| `.tillr/loop/drain-<first>-<last>.json`, the loop result | view |
| `.tillr/loop/backend-policy.json` | view, the drain's `alarms` |
| `.tillr/loop/<run>/`: `steps.jsonl`, `pipeline.jsonl`, `brief.md`, `fence.txt`, `base_sha`, `run.record.json`, `run.stderr`, `gate.spans.json` | view, `tillr-trace`, `tillr-store`'s inventory |
| `.tillr/lanes/<lane>/`: the request file, `brief.md`, `session-id`, `ending-capability`, `landing-answer.json` | `tillr-run` and its adapters |
| `<store>.loops/<hash>.present` | view, through `presence` |
| `refs/tillr/green`, `refs/tillr/runs-long/`, `refs/tillr/held/`, `refs/tillr/published/<remote>/<branch>` | view, `tillr-roll` |
| `<git common directory>/tillr-gate/heavy.json`, `green.json` | view, through `heavy` |
| Environment for children: `TILLR_RUN_ID`, `TILLR_LOOP_STORE`, `TILLR_RUN_RESUME` to `tillr-run`; `TILLR_GATE_SPANS_OUT`, `TILLR_FAST_VERDICT_OUT`, `TILLR_FORK_DRIFT`, `TILLR_HEAVY_LOCK_FD` to gate programs; `TILLR_LAND_OBSERVE` to the land step; `TILLR_LOOP_ADAPTER_BUILD` to the adapter | each named utility |
| The process name `tillr-drain` or `tillr-drain-<hex>` with the argument `loop` | the keeper |

### 1.6 Names others match on

- **Hold reasons.** The keys of `holdrules.Rules`, with prefix forms such as `trunk-rewritten: `. `TestEveryReasonConstantHasAHoldRule` holds the list against the engine's constants. Hold reasons map **many-to-one** onto waiting classes through `holdrules.Rules`, `holdrules.For`, `whyview.WhyPresentation`, and `drain/why.go` (for example, `conflict-owner` maps to `needs you`, `conflict-whale` and `conflict-design` map to `waits on work`, and `ready` and `conflict-answered` map to `ready`). Under [`D-UC28`](#D-UC28) (the designer's decision from an operator request, which the owner may overturn), `why --json` preserves this contracted many-to-one `class`/`reason` vocabulary unchanged, while the plain-text `why` face keeps its five-column row layout and surfaces a deterministic `classes:` line grouping each displayed row's `reason` under its `WhyRow.Class` alongside `--help` documentation of the many-to-one mapping.
- **Classes.** `alarm`, `needs you`, `parked`, `waits on work`, `needs a cause`, `ready`, `moving`, `waits on the loop` (`holdrules.Classes`; terminal rows in `tools/tillr-drain/drain/why.go` also carry `done`).
- **Obstacle kinds.** `owner`, `trunk`, `tooling`, `seat`, `definition`; a hold's reason code is `obstacle-<kind>`.
- **Alarm kinds.** `backend-closed`, `backend-window`, `judge-backend-unavailable`.
- **Stop reasons.** `queue-drained`, `lanes-leased`, `operator-stop`, `host-boundary-violation`, `gate-harness-error`, `fault`.
- **Retry acknowledgments.** `gate-failed`, `unjudged`.
- **Restart answers.** `restarted`, `refused`.

Sentences other utilities compare, which the contract makes private: every mover's text after its owner, every `why` text after its reason code, the alarm line, the stop explanation's sentence and next step, and the `loop: …` report lines.

## 2. What it expects

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| The envelope, exit codes, store opener, registries, event log, definition, settings, Vantage index | [tillr](./tillr.md) | Go import | throughout |
| Names of the `item` package: state changes, verdicts and judging, conflicts and waits, comments, sync, stored reads | [tillr-item](./tillr-item.md) | Go import | throughout `drain` |
| `docshare`: `Attributes Fence ReadQueue Start` | [tillr-item](./tillr-item.md) | Go import | `deny_list.go`, `document_prerequisite.go` |
| `tillr-item state`, its flags, exit codes and the `item.rejection` record's `rule` | [tillr-item](./tillr-item.md) | subprocess | `steps.go` |
| `tillr-item sync --json`, the `item.sync` record, and that exit 1 means it ran | [tillr-item](./tillr-item.md) | subprocess | `sync.go` |
| Rows of `items`, `item_criteria`, `item_edges`, `decisions`, `comment_taken`, `request_words`, `idea_intake`; and writes to `items`, `item_criteria`, `comment_intake`, `comment_intake_documents` | [tillr-item](./tillr-item.md) | SQL | throughout `drain` |
| Names of the `run` package: the request and record types, states, end causes, pause kinds, lane functions, directory helpers | [tillr-run](./tillr-run.md) | Go import | throughout `drain` |
| `tillr-run exec`, its arguments, and the `run.record` it prints | [tillr-run](./tillr-run.md) | subprocess | `steps.go` |
| Rows of `runs`, `lanes`, `read_only_runs`, `quota_pauses`, read and written | [tillr-run](./tillr-run.md) | SQL | throughout `drain` |
| The report footer's result word; adapter exit codes 2 and 124; the adapter directory's file names | [tillr-run](./tillr-run.md) | files | `failover.go` |
| `land`: `DecodeVerdict LandedRefPrefix OpenLock OpenTrunk PublishedRefPrefix RecordReplayLanding Trunk Verdict VerdictPass VerdictPassInherited` | [tillr-land](./tillr-land.md) | Go import | `drain` |
| `land.landing` from the land step: `result reason conflict_paths trunk_after lock_observation red_cap`; exit 0 landed, 1 refused | [tillr-land](./tillr-land.md) | subprocess, through the adapter | `steps.go`, `loop.go` |
| Rows of `landings`; the land lock file; the ref prefixes | [tillr-land](./tillr-land.md) | SQL, files | `drain` |
| `gate.verdict` and `gate.plan` as files; `tillr-gate checks --heavy-tree`; exit 0, 1, 6 | [tillr-gate](./tillr-gate.md) | subprocess, files | `steps.go`, `heavy_steps.go` |
| The check declarations under `[gate] checks_dir` in `.tillr.toml` (default `tools/gate/checks`, read via `settings.ReadChecksDir` ignoring unknown tables and unknown keys while keeping `settings.Read` strict at loop startup and `--check`; `D-UC23` and `D-UC26` of [the overview](../tillr-utility-contracts.md#811-candidate-and-check-declaration-reads-tolerate-unknown-tillrtoml-tables-and-keys), the designer's decisions from operator requests, which the owner may overturn), including optional `<checks_dir>/format.json` | the operated repository, outside tillr | files | `internal/gatespans/heavy_steps.go`, `drain/fixer_gate.go`, `fixer/fixer_gate.go`, `drain/trunk.go`, `internal/boundary/format_check.go`, `drain/steps.go`, `drain/gate_recovery.go`, `drain/obstacle_hold.go`, `workflow/workflow_task_check.go` |
| The brief template, `backends/brief-template.md`, as the default of `--brief-template`, read from the runner's installed directory. Not so today: the default is `<root>/tools/tillr-run/backends/brief-template.md`. `D-UC16` of [the overview](../tillr-utility-contracts.md#81-defaults-come-from-tillrs-installation), amended by `D-UC25` ([§8.10](../tillr-utility-contracts.md#810-the-loop-verifies-support-files-and-install-root-revision-at-startup)), the designer's decisions from operator requests, which the owner may overturn | [tillr-run](./tillr-run.md) | files | `main.go`, `recovery.go` |
| The fork gate, now the `tillr-drain fork-gate` face (built into `tillr-drain`, invoked from `steps.go`) rather than `fork-gate.py`. `D-UC16` | itself | subprocess | `steps.go` |
| The adapter's `describe` answer, its three step faces and `--check-argv` | [tillr-loop](./tillr-loop.md) | subprocess; an embedded copy | `hooks.go`, `adapter_build.go` |
| The roll command and what it prints | [tillr-roll](./tillr-roll.md) | subprocess | `post_landing.go` |

## 3. Contract and private

**Contract:**

- The `why --json` answer: the row and summary fields listed in [§1.1](#11-faces), with `reason`, `class`, `where`, `class_source` and the owner part of `mover` as names.
- The name sets of [§1.6](#16-names-others-match-on).
- The reader packages, by the names in [§1.2](#12-go-packages), and `redcap.Hold` until slice 8 moves it.
- Of the `drain` package: the names the command package uses in production. The further names its tests use are listed only if a test needs them after slice 3; the default is private.
- The faces and exit codes in [§1.1](#11-faces) that another utility runs.
- The event kinds and fields in [§1.3](#13-records-and-event-kinds), and the tables in [§1.4](#14-tables) for the columns read today.
- The places in [§1.5](#15-files-refs-and-environment).

**Private:**

- Every sentence. A mover is contract as "who" (`owner`, `operator`, `drain`, `design seat`) and private as "how".
- Everything a face prints on standard error, including `loop: …` lines.
- The other tables, the other event kinds, and their payloads.
- The plain-text output of `why`.
- Every exported name of `drain` and of the reader packages that is not listed.

## 4. How the contract is pinned

All pins live in `tools/tillr-drain` and run in its fast suite, in process.

- **The planner's answer.** For each example situation, the engine's `why` function is called on a fixture store and its JSON is compared with the example file. Examples cover each class, each obstacle kind, a conflict in each status, an owner-only criterion, a backend alarm, the empty queue, and a queue with every lane busy.
- **Name sets.** One test per set compares the file with the constants. The hold-reason test exists (`TestEveryReasonConstantHasAHoldRule`) and gains the file.
- **Reader packages.** One file per package uses every listed name with the caller's types. Each reader is run on the example stores and its answer compared.
- **Events.** One test compares the registered kinds with the list. Each kind another utility reads has a payload example made by the code that appends it.
- **Faces.** `stop`, `restart --wait` and `loop --check` are called in process for each exit code another utility branches on.
- **Builders.** `drain` publishes builders that make a hold, a dispatch, a pass and a session through its own write path. The view's tests use them in place of typed rows.
- **The engine for the command package.** The same, one level in: the engine's examples are what a command-package test reads, and the command package compares names and not report lines.

## 5. Reach-ins to fix

Owned in this contract (between `tillr-drain`'s `drain` package and its command package):

| ID | Reach-in | Fix | Slice |
| :--- | :--- | :--- | :--- |
| RI-13 | The drain's command-package tests build the binary and compare text the `drain` package prints | Cleared on `HEAD` (`028fde80`): root command tests read `drain/plan-decisions.json` and `drain/retry-record.json` examples and structured names instead of compiling `tillr-drain` to compare report prose | 3 |
| RI-14 | The command package and its tests use exported names of `drain`, and nothing says which of the package's names are its surface | Cleared on `HEAD` (`028fde80`): exported `drain` symbols called by root `tillr-drain/*.go` are listed in `tools/tillr-drain/contract/drain/symbols.txt` and pinned by `tools/tillr-drain/drain_contract_test.go` | 3 |

Cross-references to reach-ins owned in other contracts:

- As provider: `RI-01`–`RI-08` ([`tillr-view.md`](./tillr-view.md#5-reach-ins-to-fix)), `RI-24` ([`tillr-item.md`](./tillr-item.md#5-reach-ins-to-fix)), `RI-28` ([`tillr-land.md`](./tillr-land.md#5-reach-ins-to-fix)), `RI-51`–`RI-54` ([`tillr-roll.md`](./tillr-roll.md#5-reach-ins-to-fix)), `RI-55` ([`tillr-trace.md`](./tillr-trace.md#5-reach-ins-to-fix)).
- As consumer: `RI-16`–`RI-19` and `RI-21` ([`tillr-run.md`](./tillr-run.md#5-reach-ins-to-fix)), `RI-22`, `RI-23`, `RI-25`, and `RI-26` ([`tillr-item.md`](./tillr-item.md#5-reach-ins-to-fix)), `RI-27` and `RI-29`–`RI-32` ([`tillr-land.md`](./tillr-land.md#5-reach-ins-to-fix)), `RI-34` and `RI-36`–`RI-38` ([`tillr-gate.md`](./tillr-gate.md#5-reach-ins-to-fix)), `RI-42` ([`tillr-store.md`](./tillr-store.md#5-reach-ins-to-fix)), `RI-49` ([`tillr-loop.md`](./tillr-loop.md#5-reach-ins-to-fix)).

## 6. Build slices

| Slice | Pair | What it builds | Done when |
| :--- | :--- | :--- | :--- |
| 3 | The drain's `drain` package → its command package | Landed in `028fde80`: the engine's entries for the names the command package uses (`drain/symbols.txt`, `drain/plan-decisions.json`, `drain/retry-record.json`), and structured names beside command outputs (`drain_contract_test.go`). Cleared RI-13, RI-14 | A changed report sentence in `drain` fails no command-package test |

Cross-utility slices involving `tillr-drain`: Slice 1 ([`tillr-view.md`](./tillr-view.md#6-build-slices)), Slice 6 ([`tillr-run.md`](./tillr-run.md#6-build-slices)), Slice 7 ([`tillr-item.md`](./tillr-item.md#6-build-slices)), Slice 8 ([`tillr-land.md`](./tillr-land.md#6-build-slices)), Slice 9 ([`tillr-gate.md`](./tillr-gate.md#6-build-slices)), Slice 11 ([`tillr-loop.md`](./tillr-loop.md#6-build-slices)), Slice 12 ([`tillr-roll.md`](./tillr-roll.md#6-build-slices)).

## 7. Decision Ledger

`D-UC25` and `D-UC28` are designer decisions made from operator requests, not owner rulings; the owner may overturn either.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-UC25"></a>`D-UC25` | **From an operator request; the designer's decision, not an owner ruling.** Answering the first build run's definition obstacle on `c6` and `c7` and amending `D-UC16` and `D-UC11`: `packmirror.Sync` writes the deterministic SHA-256 `SupportRevision` (`sha256:<64-hex>`) over tillr's runtime support files (`tillr-run/backends/**` excluding `testdata/`, `README.md` and build outputs; `tillr-trace/bash-shim.sh`; non-test `tillr-gate/*.py` until `D-UC24` deletes them; and `workflows/*.json`) to `tools/tillr/buildstamp/support-revision` and mirrors it to `yolo-packs/tillr/files/local/share/tillr/tillr/buildstamp/support-revision`, `tools/tillr/buildstamp` embeds it via `//go:embed support-revision` (overridable via `-ldflags "-X github.com/mschulkind-oss/tillr/buildstamp.supportRevision=..."`) on `buildstamp.Read()` and `drain.ReadBuildStamp()`, `yolo-packs/tillr/programs/*/run` includes `-o -name 'support-revision'` in its cache-key hash, `packsync` verifies parity on non-`--candidate` runs, and `stagePackMirror` / `filterMirrorConflictReports` / `restorePackMirrorPaths` regenerate and repair `tools/tillr/buildstamp/support-revision` and its mirror whenever a candidate changes any runtime support file; `tillr-drain loop` and `tillr-drain loop --check` verify before dispatching lanes or passing `tillr-roll`'s pre-swap check that every support file read from the installation exists and that `<install_root>/tillr/buildstamp/support-revision` matches `drain.ReadBuildStamp().SupportRevision` whenever any support file resolves from the installation, refusing with `record.ExitUsage` (`2`) and naming both the binary (`os.Executable()`, build stamp, `SupportRevision`) and the missing file path or `<install_root>` with its recorded/`unrecorded` revision; and explicit `TILLR_INSTALL_ROOT` overrides are preserved via `TILLR_INSTALL_ROOT=${TILLR_INSTALL_ROOT:-$root}` in `yolo-packs/tillr/programs/*/run` (updating `TestPackLaunchersPassInstallRootOnColdAndWarmPaths`), `TILLR_LAUNCHER` / `os.Executable()` child resolution in `tools/tillr-drain/keep/keep.go`, and `<checkout>/config/tillr/workflows` fallback in `setupcheck.ResolveWorkflowsDir` and `item.ResolveWorkflowsDir` when `TILLR_INSTALL_ROOT` is `<checkout>/tools`. **Rejected:** comparing `vcs.revision` against a `pack-sync` file, re-hashing support files on disk at loop startup instead of reading `support-revision`, overwriting caller `TILLR_INSTALL_ROOT` in pack launchers or crossing `PATH` in `keep`, omitting `support-revision` from launcher cache keys | 2026-11-26, designer, from an operator request | [§8.10 of the overview](../tillr-utility-contracts.md#810-the-loop-verifies-support-files-and-install-root-revision-at-startup) | `94f6eef2` |
| <a id="D-UC28"></a>`D-UC28` | **From an operator request; the designer's decision, not an owner ruling.** Answering the build run's definition obstacle on `tillr-drain why` placement vocabulary: hold reasons in `holdrules.Rules` (with prefix forms in `holdrules.For` and presentation overrides in `whyview.WhyPresentation` and `tools/tillr-drain/drain/why.go`) map **many-to-one** onto the closed `holdrules.Classes` set (`alarm`, `needs you`, `parked`, `waits on work`, `needs a cause`, `ready`, `moving`, `waits on the loop`, plus `done` for terminal rows); `why --json` keeps its contracted `WhyRow.Class` and `WhyRow.Reason` fields and name sets ([§1.1](#11-faces), [§1.6](#16-names-others-match-on), [§3](#3-contract-and-private)) unchanged. To align human and JSON placement vocabulary without breaking the five-column human table prefix pinned by `TestWhyLegacyDefinitionReasonsUnchanged` in `tools/tillr-drain/drain/definition_cli_test.go`, `whyFace` in `tools/tillr-drain/why.go` keeps its five-column tab-separated row format (`place`, `label`, `position`, `reason`, `mover`), emits a deterministic `classes: <class> [<reason>, ...]; ...` footer line after the rows (ordered by `holdrules.Classes`, then any remaining classes sorted, with sorted unique `WhyRow.Reason` values per class) whenever `answer.Rows` is non-empty, and documents the many-to-one `reason` → `class` mapping in `why --help`. Items 1, 2, and 4 of the same audit request are already implemented and tested on trunk in `56427866` (with `bd50c9fe`). **Rejected:** renaming or collapsing `holdrules.Classes` / `holdrules.Rules` to force a 1-to-1 bijection (breaks the `tillr-view` contract in [§1.6](#16-names-others-match-on) and [§3](#3-contract-and-private)); inserting a new tab column ahead of `reason` in the human table (breaks `TestWhyLegacyDefinitionReasonsUnchanged` and its `TILLR_DRAIN_BEFORE_BINARY` core-row check) | 2026-12-19, designer, from an operator request | [§1.6](#16-names-others-match-on) | pending |
