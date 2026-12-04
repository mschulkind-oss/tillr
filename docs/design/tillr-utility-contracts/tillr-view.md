---
title: "Contract: tillr-view"
status: accepted
stage: DECIDED
updated: 2026-11-30
tags: [tillr, contract, view]
summary: "What tillr-view provides and expects, read from the code: twelve faces, three record kinds, and the HTTP API its own web client reads. It owns no table and is the largest consumer: it names thirty-three tables in its own SQL, links fourteen drain packages, runs four other programs, and its tests write other utilities' rows by hand in 96 files. All three heavy failures were its suite."
depends-on:
  - ../tillr-utility-contracts.md
---

# Contract: tillr-view

**Status:** The surface in sections 1 and 2 describes the code as it is. `tools/tillr-drain/contract/` (`03cbaa7e`) and `tools/tillr-run/contract/` (`fac2d8cc`) have landed on `HEAD`, while `tools/tillr-view/contract/` and the consumer example rewrites of section 4 are not yet built (`fd -t d '^contract$' tools/tillr-view` returns nothing on `a029b35785a3`). This is one of the thirteen files of [every tillr utility has a written contract](../tillr-utility-contracts.md), which defines entry, expectation, contract example, reach-in and part, and holds the rules, the two open questions and the build order. Which parts are contract and which are private is the designer's decision, and the owner may overturn it.

**What it is.** One Go program at `tools/tillr-view` and a web client under `web/`. It shows the store: status, what is waiting and why, lanes, runs, and the observatory server. It is a `main` package, so nothing can import it.

## 1. What it provides

### 1.1 Faces

| Face | What it prints |
| :--- | :--- |
| `status` | `view.status`, or text |
| `events` | `view.events` |
| `running` | `view.running` |
| `waiting` | With `--json`, an array of rows: `alarm quota graph_changes place item_id run_id backend lane_id document observation class position where why mover since waited class_source lane_status lane_reason`. Otherwise a table and a summary line |
| `passes`, `lanes`, `alarms` | With `--json`, an array |
| `run` | With `--json`, one object |
| `trace` | Text, from `tillr-trace` |
| `perf-log` | A summary of the server's own performance log |
| `restart` | The request id; with `--wait` the answer. Exit 1 when refused, 4 when the store is missing |
| `serve` | The HTTP server. `serve --check` opens the store and exits without listening |

Exit codes are the library's six.

One program runs a face and reads what it prints: the roller runs `restart --root --wait` and reads the two-line answer. The drain files a restart request that a running server answers, and names the program in two lists (`rg -n '"tillr-view"' tools -g '*.go' -g '!*_test.go' -g '!tools/tillr-view/*'` finds only those). Every other face is run by people and agents, from the operating skill.

### 1.2 The HTTP API

Read by the web client in the same directory, and by nothing else. Every answer is `snapshot` and `data`, or `snapshot` and `error` with `code` and `message`. Routes under `/api/v1`: `snapshot`, `why`, `waiting`, `passes`, `landings`, `lanes`, `designs`, `questions`, `perf/checks`, `perf/items`, `checks/{id}`, `items/{id}` and its `doc`, `runs/{id}` and its seven parts, the `ws` socket, and three that write: `items/{id}/place`, `ideas`, `client-timing`.

### 1.3 Go packages, events, tables

None. It registers no kind and owns no table.

### 1.4 Files and environment

Its performance log, which only it reads. It reads `TILLR_VANTAGE_BASE_URL`, `TILLR_VIEW_PERF_LOG` and `TILLR_VIEW_PERF_STARTUP`.

### 1.5 Names others match on

None that a program reads. The drain keeps a number equal to the view's session allowance, 5000 ms, by a comment.

## 2. What it expects

From the drain:

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| `why --json`: `rows`, `summary`, `build`; and that `build` equals the view's own build stamp | [tillr-drain](./tillr-drain.md) | subprocess | `why.go`, `siblings.go` |
| Fourteen packages: `alarms faults heavy holdrules lanestate obstacles ownercriteria patchmoves presence preserved quota restart spend stop`, by the names in [the drain's package table](./tillr-drain.md#12-go-packages) | [tillr-drain](./tillr-drain.md) | Go import | 18 files |
| For a hold reason: a class, a place and a mover; and the seven class names | [tillr-drain](./tillr-drain.md) | Go import (`holdrules`) | `waiting.go`, `lanes.go`, `lane_conditions.go` |
| Seventeen tables by column: `dispatches drain_passes drain_pass_spend drain_sessions gate_spans backend_windows node_runs node_artifacts node_reused graph_revisions retries last_designers comment_runs comment_deliveries comment_arrivals comment_reply_states comment_confirmation` | [tillr-drain](./tillr-drain.md) | SQL | `serveread.go`, `passes.go`, `waiting.go`, `designers.go`, and more |
| Event payloads by JSON path: `drain.refusal` (`step item_id detail replan`), `drain.started` and `drain.node-advanced` (`decision.item_id`, `decision.run_request.run_id`), `drain.gate-stall` (`candidate.item_id`), `drain.post-landing-action` (`action what detail kind`), `drain.lane-refused`, `drain.lane-restored`, `drain.retry.ack`, `drain.revert`, `drain.orphaned` | [tillr-drain](./tillr-drain.md) | SQL on `events` | `waiting.go`, `run_schedule.go`, `item_history.go`, and six more |
| The loop directory: `drain-*.json`, `backend-policy.json`, and per run `request.json brief.md fence.txt base_sha steps.jsonl pipeline.jsonl slot-waits.jsonl gate.spans.json` | [tillr-drain](./tillr-drain.md) | files | `serveobs.go`, `passes.go`, `lanes.go`, `running.go` |
| The restart request, answer and build fact, which it also writes | [tillr-drain](./tillr-drain.md) | Go import (`restart`) | `restart.go` |

From the others:

| Expectation | Provider | Through | Where it is read |
| :--- | :--- | :--- | :--- |
| The envelope, exit codes, the read-only store opener, the definition, the Vantage index; `events` by column; the recovery remedy's wording | [tillr](./tillr.md) | Go import, SQL | 43 files |
| `place` and `idea`: their flags, `item.place` and `item.idea`, and eight rejection rules | [tillr-item](./tillr-item.md) | subprocess | `serveplace.go`, `serveidea.go` |
| `workflowmeta.ReadSelection` | [tillr-item](./tillr-item.md) | Go import | `serve.go` |
| Ten tables by column: `items item_criteria item_edges decisions idea_intake design_without_item item_sync_residue comment_intake comment_intake_documents comment_batches`; the JSON in `items.waiting_on`; the six states | [tillr-item](./tillr-item.md) | SQL | `serveread.go`, and nine more |
| `item.record`, `item.verdict`, `item.conflict`, `item.update` (`placed_from`), `item.sync` payloads | [tillr-item](./tillr-item.md) | SQL on `events`, records | `payloads.go`, `serveread.go`, `waiting_conflict.go`, `status.go` |
| The idea words file's path | [tillr-item](./tillr-item.md) | files | `idea_words.go` |
| `runs`, `lanes`, `read_only_runs`, `quota_pauses` by column; run states and end causes | [tillr-run](./tillr-run.md) | SQL | `serveread.go`, and nine more |
| `run.record`, `run.request`, `run.allocate`, `run.resume`, `run.finish`, `run.usage`, `run.progress`, `run.child-session` payloads | [tillr-run](./tillr-run.md) | SQL on `events`, records | `payloads.go`, `usage.go`, `worker_records.go` |
| The harness stream log in the lane directory | [tillr-run](./tillr-run.md) | files | `transcript.go` |
| `landings` by column; `land.landing`; the result `squash-conflict`; the published ref's name | [tillr-land](./tillr-land.md) | SQL, Git | `landings.go`, `waiting.go`, `push_summary.go` |
| `candidates`, `landing_attempts`, `land.candidate`, `land.attempt`: read, and written by nothing | [tillr-land](./tillr-land.md) | SQL | `serveread.go`, `payloads.go` |
| `gate.change`, `gate.plan` and `gate.verdict` files in the run directory; the `gate.verdict` event (`run_id verdict_id result`) | [tillr-gate](./tillr-gate.md), and [tillr-drain](./tillr-drain.md) for the event | files, SQL | `run_schedule.go`, `serveobs.go`, `running.go` |
| `run <id>`: the document `run`, `events`, `claims` | [tillr-trace](./tillr-trace.md) | subprocess | `serveread.go` |
| `proc-exec.jsonl`, which it also parses itself | [tillr-trace](./tillr-trace.md) | files | `run_timing.go`, `transcript.go` |

## 3. Contract and private

**Contract:**

- The faces as people run them: their names, their main flags, and the exit codes. The three record kinds' envelopes.
- `serve --check` and `restart --wait` with its answer words and exit codes, because the roller and the drain depend on a server that can be checked and restarted.

**Private:** nearly all of it.

- The HTTP API. Its one consumer ships in the same directory and is built with it; the web client's tests hold those shapes. It is the view's inner seam and not a seam between utilities.
- The `waiting` rows and every other `--json` array. No program reads them. If one starts to, the rows it reads become an entry.
- All text output, the summary line included.

That the view provides almost nothing to other utilities is the point of this file: its contract is short, and its list of expectations is the longest of the thirteen.

## 4. How the contract is pinned

**What the view provides** is pinned in `tools/tillr-view`: `TestHelpIsTheFaceSurface` exists; a test of `serve --check` and one of `restart`'s exit codes are to add.

**What the view expects** is pinned in each provider, and this is where the view's suite changes most. Each of the following is to build.

- **No sibling is built.** A view test that needs the planner's answer reads the drain's `why` examples. `buildPair`, `buildFreshDrainBinary` and the six builds of `tillr-item` go.
- **No row is typed.** A view test that needs a store asks the owners' builders for the situation: an item blocked on the owner, a held dispatch, a finished run, a landing. `serve-fixture.sql` and the 28 inline `CREATE TABLE` statements go.
- **No sentence is compared.** A view test compares a row's `reason`, `class`, `where` and the owner part of `mover`. The 21 files that compare `why` and `mover` text change to names.
- **No rule is walked.** `TestWaitingEveryDrainReasonHasARule` moves to the drain, where a new reason without a rule fails.
- **One test of its own stays for the join:** given the drain's example answer, the view's `waiting` row carries the same reason, class and mover. That tests the view's code against a fixed input, which is all a consumer's suite should need.

The view keeps one check against the real planner: the build-stamp match at run time, which refuses a planner from a different build. That is a deployment check and not a test.

## 5. Reach-ins to fix

Owned in this contract:

| ID | Reach-in | Fix | Slice |
| :--- | :--- | :--- | :--- |
| RI-01 | View tests build `tillr-drain` from source and run `why`, `plan` and `once`, then compare its sentences: a row's `why`, `mover`, `class` or `where` with a typed literal | Removed: the tests read the drain's examples; no sentence is compared | 1 |
| RI-02 | View tests write drain tables by hand over a copied schema: [`serve-fixture.sql`](../../../tools/tillr-view/testdata/serve-fixture.sql) and inline `CREATE TABLE` statements | Removed: state comes from the owner's builder | 1, 13 |
| RI-03 | View production SQL names drain tables and reads drain event payloads by JSON path, such as `$.decision.run_request.run_id` | Listed for plain rows; derived reads move behind a drain reader | 1, 13 |
| RI-04 | The view holds a second copy of the planner's rule: `dispatchable.go` (backing `status --store` and `/api/v1/snapshot`), and `waiting.go` / `why_pass.go` in history and store modes (`waiting --history`, `/api/v1/waiting`, and `/api/v1/why`'s recorded-pass fast path), with hold reasons typed as literals | Removed: replaced per [`OQ-UC1`](../tillr-utility-contracts.md#OQ-UC1) and [`OQ-UC2`](../tillr-utility-contracts.md#OQ-UC2) (`D-UC27`, Slice 1d) | 1 |
| RI-05 | Cross-utility drain constants and names typed in the view: `SessionGraceMS` in `heartbeat.go` (`SessionGrace`) and `drain.*` event-kind literals (`stopExplanation` is already `stop.Explanation`, and `waitingRow`, `buildStamp`, and `launcherDigest` are view-owned presentation/cache helpers; [§8.12 of the overview](../tillr-utility-contracts.md#812-slice-1-splits-what-tillr-view-can-verify-today-from-new-drain-entries-and-store-only-readiness)) | Removed: the drain provides `SessionGrace` and `names/event-kinds.txt`, and the view reads them (`D-UC27`, Slice 1c) | 1 |
| RI-06 | The view writes the store through the drain's `restart` package, while its own header says it writes nothing | Listed as a package entry, and the header corrected | 1 |
| RI-07 | The view imports fourteen drain packages, and no list says which exported names it may use. `TestWaitingEveryDrainReasonHasARule` walks the drain's rule table inside the view's suite | Listed, name by name; the walk moves to the drain's contract test | 1 |
| RI-08 | The view's test helper builds over a workspace of every `tools/tillr*` module, so a compile error anywhere reaches the view's suite | Removed with RI-01 | 1 |
| RI-09 | View SQL on item tables, and on the stored wait's JSON inside `items.waiting_on` | Listed for plain rows; "who is waiting on what" moves behind an item reader | 2 |
| RI-10 | View tests write item tables by hand and add columns to the copied schema with `ALTER TABLE` | Removed: the item utility's builder | 2 |
| RI-11 | Item names typed in the view: the states, with both `resolved-elsewhere` and `resolved_elsewhere`; a copy of the in-order rule in `order.go`; rejection rule names in `apierror.go`; a copy of the item record in `payloads.go` | Removed: the item utility's name sets and record entry | 2 |
| RI-12 | The idea words path is computed in both utilities | Listed as a place entry | 2 |

Cross-references to reach-ins owned in other contracts: `RI-20` ([`tillr-run.md`](./tillr-run.md#5-reach-ins-to-fix)), `RI-30`–`RI-32` ([`tillr-land.md`](./tillr-land.md#5-reach-ins-to-fix)), `RI-34` and `RI-39` ([`tillr-gate.md`](./tillr-gate.md#5-reach-ins-to-fix)), `RI-45` ([`tillr.md`](./tillr.md#5-reach-ins-to-fix)), and `RI-57` ([`tillr-trace.md`](./tillr-trace.md#5-reach-ins-to-fix)).

## 6. Build slices

| Slice | Pair | What it builds | Done when |
| :--- | :--- | :--- | :--- |
| 1 | `tillr-drain` → `tillr-view`: holds and the planner's answer | The first `contract/` directory, in the drain (`1a`, landed in `03cbaa7e`). Name sets for hold reasons, classes, movers' owners, obstacle kinds, and `drain.*` event kinds, plus `SessionGrace` (`1c`). A record entry for the `why` answer. Examples for each hold class, each obstacle kind, the empty queue and a full one. The view's live waiting/`why` tests read those examples: none builds the drain or compares a sentence (`1b`). Store-only readiness and history waiting (`RI-04`) move behind the drain per [`OQ-UC1`](../tillr-utility-contracts.md#OQ-UC1) and [`OQ-UC2`](../tillr-utility-contracts.md#OQ-UC2) (`1d`). Clears RI-01, RI-04, RI-05, RI-06, RI-07, RI-08 | A change of each of the three shapes of [§3 of the overview](../tillr-utility-contracts.md#3-the-failures-this-answers) either fails a contract test in the drain's suite or leaves the view's suite passing. The view's suite builds no drain binary for a waiting test |
| 2 | `tillr-item` → `tillr-view` | The item utility's `contract/`: states, the stored wait, rejection rules, the `place` and `idea` faces, a builder for item rows. Clears RI-09 to RI-12 | Adding a field to the stored wait fails an item contract test. No view test contains `INSERT INTO items` |
| 13 | The remaining reads of rows: view, trace and item on the runner's, land's and the drain's tables | Table entries and builders for what is still read as plain rows. Clears RI-02, RI-03, RI-20, RI-32, RI-55 to RI-58 | The view's `serve-fixture.sql` is deleted |

## 7. Decision Ledger

`D-UC27` is a designer decision made from an operator request, not an owner ruling; the owner may overturn it.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-UC27"></a>`D-UC27` | **From an operator request; the designer's decision, which the owner may overturn.** Answering the first build run's definition obstacle on `t02` and amending `D-UC11`, `D-UC12`, `D-UC13` and `D-UC15`: Slice 1 (`tillr-drain` → `tillr-view`) splits after `t01` (`03cbaa7e`, Slice 1a) into `t02` (Slice 1b, question-free `tools/tillr-view` work supported on `HEAD`: `tools/tillr-view/contract/{provides,expects}` and `contract_test.go`, `restart` write expectations and `main.go` header fix for `RI-06`, removing `TestWaitingEveryDrainReasonHasARule` for `RI-07`, replacing `buildPair*`, `buildFreshDrainBinary`, and `restart_test.go`'s `tillr-drain` builds with `tools/tillr-drain/contract/why/*/why.json` examples and stub scripts for `RI-01` and `RI-08`, and replacing private sentence assertions with contracted names for `P5`), `t18` (Slice 1c, question-free before Slice 5: providing `stop.SessionGrace` in `contract/readers/stop.txt` and `contract/names/event-kinds.txt` in `tools/tillr-drain/contract/` and switching `tools/tillr-view` off `SessionGraceMS` in `heartbeat.go` and `drain.*` literals in `serveread.go` for `RI-05`, while keeping view-owned `waitingRow`, `buildStamp`, and `launcherDigest` and already-aliased `stop.Explanation`), and `t19` (Slice 1d, held on [`OQ-UC1`](../tillr-utility-contracts.md#OQ-UC1) and [`OQ-UC2`](../tillr-utility-contracts.md#OQ-UC2): replacing `dispatchable.go`, `dispatchable_test.go`, `why_pass.go` hold derivations, and `readWaitingAt` across `status --store`, `/api/v1/snapshot`, `/api/v1/waiting`, `/api/v1/why`, and `waiting --history` for `RI-04`, with `RI-04` retained in Slice 5's conformance allowlist until `t19` lands). **Rejected:** deleting `dispatchable.go` and `readWaitingAt` inside `t02` with no replacement, inventing a new `tillr-drain` Go reader package ahead of [`OQ-UC1`](../tillr-utility-contracts.md#OQ-UC1) and [`OQ-UC2`](../tillr-utility-contracts.md#OQ-UC2), deleting view-owned `waitingRow`, `buildStamp`, or `launcherDigest` | 2026-11-30, designer, from an operator request | [§8.12 of the overview](../tillr-utility-contracts.md#812-slice-1-splits-what-tillr-view-can-verify-today-from-new-drain-entries-and-store-only-readiness), [§5](#5-reach-ins-to-fix), [§6](#6-build-slices) | — |
