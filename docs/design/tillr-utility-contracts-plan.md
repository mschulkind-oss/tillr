---
title: "Every tillr utility has a written contract — implementation plan"
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - tillr-utility-contracts.md
summary: "Stamps tillr-utility-contracts.md into thirteen immediate tasks (t01 to t12 and t18, with t01, t04, and t05 already landed) covering Slices 1a to 1c, 2 to 5, 9a, 10, 11, 12, 13a and 14a, plus six tasks (t13 to t17 and t19) held on OQ-UC1 and OQ-UC2 covering Slices 1d, 6, 7, 8, 9b, 13b and 14b."
---

# Every tillr utility has a written contract — implementation plan

**Design:** [`tillr-utility-contracts.md`](./tillr-utility-contracts.md)
**Design stamped at:** `dbed49f5fedafcd3fb2f6103556295f501d04d6e`
**Tree surveyed at:** `32e29dcf38da` (2026-12-02)

> **Provenance:** [`R-UC1`](./tillr-utility-contracts.md#decision-ledger) (`2026-11-21`) is the owner's ruling. Every `D-UC*` decision in [`tillr-utility-contracts.md`](./tillr-utility-contracts.md) and the task boundaries in this companion plan are the designer's decisions (with `D-UC16` through `D-UC27` made from operator requests), not owner rulings, and the owner may overturn them.

## Ground truth on `HEAD` (`32e29dcf38da`)

1. **Contract directories and conformance scan (`D-UC1`–`D-UC15`, `D-UC27`):**
   - `fd -t d '^contract$' tools` lists `tools/tillr-drain/contract` (`03cbaa7e`, `t01` / Slice 1a: `provides`, `expects`, `holds/hold-rules.json`, `names/{hold-classes,hold-reasons,mover-owners,obstacle-kinds}.txt`, `readers/*.txt` for all fourteen imported reader packages, nine `why/*/why.json` examples, and root `tools/tillr-drain/contract_test.go` including `TestContractEveryHoldReasonHasARule`; plus `028fde80`, `t04` / Slice 3: `drain/symbols.txt`, `drain/plan-decisions.json`, `drain/retry-record.json`, and `tools/tillr-drain/drain_contract_test.go`, clearing `RI-13` and `RI-14`) and `tools/tillr-run/contract` (`fac2d8cc`, `t05` / Slice 4, clearing `RI-15`). `tillr-watch` exit-code alignment has also landed (`94ca672e`). The remaining eleven `tools/tillr*/contract/` directories, consumer example tests, and the `tools/tillr/conformance` contract check ([`tillr-utility-contracts.md` §7.2](./tillr-utility-contracts.md#72-the-contract-check)) are not yet built.
2. **Already-landed Python-to-Go and install-root decisions (`D-UC16`–`D-UC26`, plus `tillr-trace`):**
   - All tracked Python scripts and Python test suites have been ported to Go or retired (`git ls-files '*.py'` returns nothing, enforced by [`tools/gate/checks/no-python.json`](../../tools/gate/checks/no-python.json)): `D-UC16` (`ee5d0f5a`, `cc7347df`), `D-UC17` (`48b1589f`, `tools/tillr-roll` Go module and `tools/tillr-drain/keep`), `D-UC18` (`bc431c25`, `tools/tillr-gate/shards`), `D-UC19` (`8231d777`, `tools/tillr-gate/goaffected`), `D-UC20` (`19f56bb8`, `tools/tillr-loop/loop`, clearing `RI-49` and `RI-50`), `D-UC21` (`a78f41ff`, `tools/tillr-run/pihelper`), `D-UC22` (`1f54988f`, `tools/tillr-run/extract`), `D-UC23` (`501ee3cc`), `D-UC24` (`ff91d16e`, `1eeef862`, `tillr-gate change-gate` and `tree-check`), `D-UC25` (`94f6eef2`, `SupportRevision` and install-root verification), `D-UC26` (`00d3ef1c`, `settings.ReadChecksDir` / `ParseChecksDir`), and `tillr-trace` (`9706ffb1`, standalone Go module at `tools/tillr-trace/`).
3. **Remaining reach-in hot spots verified on `HEAD`:**
   - `tools/tillr-view/*_test.go` (`planner_internal_test.go`, `why_stop_test.go`, `why_internal_test.go`, `obstacle_waiting_test.go`, `conflict_transitions_test.go`, `alarms_test.go`, `order_record_internal_test.go`, `waiting_fault_test.go`, `waiting_retry_lane_test.go`, `restart_test.go`, and `dispatchable_test.go`) still compiles `tillr-drain` from source, seeds foreign tables via `INSERT INTO` and [`tools/tillr-view/testdata/serve-fixture.sql`](../../tools/tillr-view/testdata/serve-fixture.sql), and links fourteen `tillr-drain` packages and four `tillr-item` packages (`docshare`, `requestmeta`, `rollup`, `workflowmeta`). Under `D-UC27` ([`tillr-utility-contracts.md` §8.12](./tillr-utility-contracts.md#812-slice-1-splits-what-tillr-view-can-verify-today-from-new-drain-entries-and-store-only-readiness)), `stopExplanation` (`serve.go`) is already `stop.Explanation`, `waitingRow`, `buildStamp`, and `launcherDigest` are view-owned presentation/cache helpers, `SessionGraceMS` (`heartbeat.go`) and `drain.*` event-kind names need provider entries first (`t18`, Slice 1c), and `dispatchable.go` (`status --store` and `/api/v1/snapshot`) plus `readWaitingAt` and `why_pass.go` (`waiting --history`, `/api/v1/waiting`, and `/api/v1/why`'s recorded-pass fast path) wait on [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) and [`OQ-UC2`](./tillr-utility-contracts.md#OQ-UC2) (`t19`, Slice 1d).
   - `tools/tillr-land/go.mod` still requires `github.com/mschulkind-oss/tillr-drain` (`RI-27`).
   - `tools/tillr-drain/internal/storelog/events.go` and `tools/tillr-gate/{plan,run}.go` both register `"gate.plan"` and `"gate.verdict"` via `event.Register` (`RI-37`), while shipped watch rules in `tools/tillr-watch/rules/*.toml` and readers in `lanestate` / `presence` match `"gate.verdict"`.
   - `tools/tillr` queries upper-layer tables (`items`, `workflow_selections`, `node_runs`, `graph_revisions`) in `store/judge_migration.go`, `definition/store.go`, and `watch/{tillr_source,source,silences,lifecycle,eval}.go` (`RI-41`).
   - `tools/tillr-roll/roll/roll.go` still opens `.tillr/state.db` directly via `modernc.org/sqlite` (`RI-51`) and parses two human stdout lines from `tillr-{drain,view} restart --root <root> --wait` in `defaultRestart` (`RI-52`).
   - `tools/tillr-trace/corpus.go` still looks up dead `manifest.json` (`RI-56`) and swallows SQL query errors on `runs` / `dispatches` (`RI-55`), and `tools/tillr-view/serveread.go` decodes unversioned `tillr-trace run` output (`RI-57`).

## Map and traps

1. **Drain `TestArchitecture` standing rules (`tools/tillr-drain/architecture_test.go`):**
   - `checkDrainFiles` freezes the non-test `.go` filenames allowed in `tools/tillr-drain/drain/` — **add no new domain `.go` file to `tools/tillr-drain/drain/`**; place new domain packages under `tools/tillr-drain/internal/<pkg>` (with a `doc.go` header `// tillr-arch: layer=<N> imports=<csv>`) or in existing leaf packages.
   - `*_bridge.go` and `*_aliases.go` files in `drain/` may hold only type aliases, `const`/`var` re-exports, and forwarding wrappers of at most `10` lines.
   - `struct Loop` (`tools/tillr-drain/drain/loop.go`) must stay within `maxLoopFields` (`159`) and `maxLoopMutexes` (`26`).
   - Universal `D-GR47` isolation forbids any subpackage under `tools/tillr-drain/...` other than root `github.com/mschulkind-oss/tillr-drain` and `drain` itself from importing `drain` (even in `*_test.go`). Therefore `tools/tillr-drain/contract/` holds plain data/example files (or leaf-only builders that do not import `drain`), while in-process contract tests that call `drain` live in root `tools/tillr-drain/*_test.go`.
2. **Pre-merge `go-affected` deferral on `tillr-drain/drain` (`tools/tillr-gate/goaffected/select.go`):**
   - `DeferredProofPackages` omits `github.com/mschulkind-oss/tillr-drain/drain` from pre-merge `go-affected` (`5e728e5a`), whereas root `github.com/mschulkind-oss/tillr-drain` runs in pre-merge `go-affected` whenever `drain/*.go` changes. Keeping `tillr-drain`'s provider contract tests in root `tools/tillr-drain/contract_test.go` and declaring `"tools/tillr-drain/contract/"` in `tools/gate/go-test-edges.json` ensures every provider break fails in the lane's pre-merge gate (`R-UC1`, `D-UC8`).
3. **Source-scanning test edges (`tools/gate/go_edges.go` and `tools/gate/go-test-edges.json`):**
   - Any test in `tools/tillr/conformance` that walks `tools/tillr*/` must register in `sourceScanningEdges` (`tools/gate/go_edges.go`) and declare `reads` / `read_tests` for every module in `tools/gate/go-test-edges.json`.
4. **Pack mirror sync and formatting:**
   - Every task modifying `tools/tillr*` must run `just format` and `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` (including `contract/` directories and `support-revision`) stays in sync.
5. **Per-step question holds ([`tillr-per-step-question-holds.md`](./tillr-per-step-question-holds.md)):**
   - Tasks `t01` through `t12` and `t18` (`Slices 1a–1c, 2–5, 9a, 10, 11, 12, 13a, 14a`; `t01`, `t04`, and `t05` already landed) use `D-UC15`, `D-UC27`, or pure CLI/record/file/`tillr` contracts that work identically under options A, B, and C of [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1), so they declare `- **Waits on questions:** none`.
   - Tasks `t13` through `t17` and `t19` (`Slices 1d, 6, 7, 8, 9b, 13b, 14b`) depend on whether cross-utility Go packages stay contracted or become CLI/record faces ([`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1)) and, for `t19` and `t17`, how store-only readiness and history-waiting surfaces replace `tillr-view`'s duplicate planner ([`OQ-UC2`](./tillr-utility-contracts.md#OQ-UC2)), so they declare `- **Waits on questions:**` on those questions.

## Tasks

### Task t01: Build tillr-drain why and hold-rule contract examples and provider pins (Slice 1a)

Create `tools/tillr-drain/contract/` (`provides`, `expects`, plain name-set files for hold reasons, hold classes, mover owners, and obstacle kinds, listed symbols for the fourteen reader packages imported by `tillr-view`, and deterministic `why` JSON examples covering every hold class, every obstacle kind, an empty queue, and a full queue), pin them with fast in-process unit tests in root `tools/tillr-drain/contract_test.go` and leaf reader packages (`TestWaitingEveryDrainReasonHasARule` moved into `tillr-drain`, `RI-07`), declare `"tools/tillr-drain/contract/"` in `tools/gate/go-test-edges.json` under `github.com/mschulkind-oss/tillr-drain`, prove the negative controls of [`tillr-utility-contracts.md` §3](./tillr-utility-contracts.md#3-the-failures-this-answers), and record measured contract-test wall time (`D-UC14`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place any helper code in `tools/tillr-drain/internal/<pkg>` with `// tillr-arch:` in `doc.go`), do not import `drain` from any subpackage under `tools/tillr-drain/...` (`D-GR47`; keep `drain`-calling contract tests in root `tools/tillr-drain/`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** none
- **Verify:** `go -C tools/tillr-drain test . ./holdrules/... ./obstacles/... -run 'TestArchitecture|TestContract'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-drain/contract/` holds `provides`, `expects`, the hold/class/mover/obstacle name-set files, the listed reader-package symbols (`RI-07`), and byte-stable `why` record examples built through real `tillr-drain` code with fixed clock and IDs.
  - **c2:** Root `tools/tillr-drain/contract_test.go` rebuilds and verifies every `contract/` example and name set in-process in under 5 seconds (`D-UC14`), is wired in `tools/gate/go-test-edges.json` so pre-merge `go-affected` runs it on `drain` or `contract/` edits, and passes `TestArchitecture`.

### Task t02: Switch tillr-view waiting and why tests to tillr-drain contract examples (Slice 1b)

Create `tools/tillr-view/contract/` (`provides`, `expects` naming the `tools/tillr-drain/contract/` entries landed in `t01`: `why-answer`, `holds/hold-rules.json`, `names/{hold-classes,hold-reasons,mover-owners,obstacle-kinds}.txt`, and `readers/*.txt` for the fourteen imported reader packages, including `restart.Request` and `restart.Answer` write expectations for `RI-06`) and pin them with fast unit tests in `tools/tillr-view/contract_test.go`; correct the package comment in `tools/tillr-view/main.go` so it no longer claims `"writes nothing anywhere"` and states `restart` store writes and `tillr-item` HTTP POST delegations (`RI-06`); remove `TestWaitingEveryDrainReasonHasARule` from `tools/tillr-view/waiting_internal_test.go` (`RI-07`, now pinned by `TestContractEveryHoldReasonHasARule` in `tools/tillr-drain/contract_test.go`); remove `buildPair`, `buildPairInto`, `buildPairWithFlagsInto`, `buildFreshDrainBinary`, and `restart_test.go`'s `go -C ../tillr-drain build` helpers across `planner_internal_test.go`, `why_stop_test.go`, `why_internal_test.go`, `conflict_transitions_test.go`, `alarms_test.go`, `order_record_internal_test.go`, `obstacle_waiting_test.go`, `waiting_fault_test.go`, `waiting_retry_lane_test.go`, and `restart_test.go`, switching those tests onto `tools/tillr-drain/contract/why/*/why.json` examples and stub planner scripts (`RI-01`, `RI-08`); and replace private `why`, `mover`, and remedy sentence-prose assertions across `tools/tillr-view`'s waiting, `why`, obstacle, and stop tests with contracted `reason`, `class`, `where`, `mover` owner, and `obstacle` names (`P5`).

**Scope boundary (`D-UC27`, [`tillr-utility-contracts.md` §8.12](./tillr-utility-contracts.md#812-slice-1-splits-what-tillr-view-can-verify-today-from-new-drain-entries-and-store-only-readiness)):** Leave `SessionGraceMS` (`heartbeat.go`) and `drain.*` event-kind literals to `t18` (Slice 1c, `RI-05`, which adds the missing `tillr-drain` provider entries first), leave `dispatchable.go`, `dispatchable_test.go` (`tillr-drain plan` parity build), `why_pass.go`, and `readWaiting` / `readWaitingAt` (`status --store`, `/api/v1/snapshot`, `/api/v1/waiting`, `/api/v1/why`, and `waiting --history`) to `t19` (Slice 1d, `RI-04`, held on [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) and [`OQ-UC2`](./tillr-utility-contracts.md#OQ-UC2)), and keep view-owned `waitingRow`, `buildStamp`, and `launcherDigest` (`stopExplanation` is already `stop.Explanation`). Run `just format` and `just pack-sync` before committing.

- **After:** t01
- **Verify:** `go -C tools/tillr-view test ./... -run 'TestContract|TestWaiting|TestWhy|TestStop|TestAlarm|TestObstacle|TestPlanner|TestConflict|TestOrder|TestRestart'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-view/contract/{provides,expects}` and `tools/tillr-view/contract_test.go` pin `tillr-view`'s provided surface and `tillr-drain` expectations against `tools/tillr-drain/contract/` examples, `tools/tillr-view/main.go`'s header and `contract/expects` accurately state `restart` store writes (`RI-06`), and `TestWaitingEveryDrainReasonHasARule` is removed from `tools/tillr-view` (`RI-07`).
  - **c2:** `buildPair*`, `buildFreshDrainBinary`, and `restart_test.go`'s `tillr-drain` source builds are removed from `tools/tillr-view` (`rg 'buildPair|buildFreshDrainBinary' tools/tillr-view` returns nothing; only `dispatchable_test.go` retains its `tillr-drain plan` parity build until `t19`, `RI-01`, `RI-08`), and no waiting, `why`, stop, alarm, or obstacle test in `tools/tillr-view` compares private `tillr-drain` sentence prose (`P5`).

### Task t18: Provide tillr-drain SessionGrace and event-kind contract entries and switch tillr-view off local literals (Slice 1c)

Expose `SessionGrace` from `tools/tillr-drain/stop` (re-aliased in `drain/stop.go` and listed in `tools/tillr-drain/contract/readers/stop.txt`), add the `drain.*` event-kind name set (`tools/tillr-drain/contract/names/event-kinds.txt`, listed in `tools/tillr-drain/contract/provides` and pinned against registered `drain.*` event kinds in `tools/tillr-drain/contract_test.go`), update `tools/tillr-view` (`heartbeat.go` `SessionGraceMS`, `serveread.go` `drain.*` event-kind literals, and `tools/tillr-view/contract/expects` + `contract_test.go`) to read those contracted `tillr-drain` entries (`RI-05`, `D-UC27`), and sync the pack mirror.

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, do not import `drain` from any subpackage under `tools/tillr-drain/...` (`D-GR47`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t02
- **Verify:** `go -C tools/tillr-drain test . ./stop/... -run 'TestArchitecture|TestContract' && go -C tools/tillr-view test ./... -run 'TestContract|TestStop|TestServe|TestPresence|TestHeartbeat'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-drain/contract/` provides and pins `stop.SessionGrace` (`readers/stop.txt`) and `names/event-kinds.txt` in `tools/tillr-drain/contract_test.go`, and `TestArchitecture` passes.
  - **c2:** `tools/tillr-view` reads `stop.SessionGrace` and `tillr-drain`'s contracted `drain.*` event-kind names instead of a separate `5000` literal in `heartbeat.go` and unpinned `drain.*` string literals (`RI-05`), verified by `tools/tillr-view/contract_test.go`.

### Task t03: Build tillr-item contract examples and builders and switch tillr-view off raw item inserts (Slice 2)

Create `tools/tillr-item/contract/` (`provides`, `expects`, item states name set, stored-wait record examples, rejection-rule name set, `place` and `idea` face examples, idea words path place entry, and test builder for item/criterion/dependency rows) with in-process provider contract tests, expose a reader for derived `waiting_on` queries (`RI-09`), update `tools/tillr-view` to consume `tillr-item`'s name sets, record entry, and idea words place entry (`RI-11`, `RI-12`), and replace every `INSERT INTO items` and `ALTER TABLE` schema copy in `tools/tillr-view/*_test.go` with `tillr-item`'s builder (`RI-10`).

- **After:** t02
- **Verify:** `go -C tools/tillr-item test ./... -run 'TestContract' && go -C tools/tillr-view test ./... -run 'TestContract|TestItem|TestOrder|TestIdea|TestPlace'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-item/contract/` pins item states, stored waits, rejection rules, `place` and `idea` faces, the idea words place, and the item builder with fast in-process provider tests (failing when a field is added to the stored wait).
  - **c2:** `rg 'INSERT (OR \w+ )?INTO items\b' tools/tillr-view -g '*_test.go'` returns nothing, and `RI-09` through `RI-12` are cleared.

### Task t04: Pin the drain package surface used by tillr-drain's command package (Slice 3)

List in `tools/tillr-drain/contract/` the exported symbols of `tools/tillr-drain/drain` that the root `tillr-drain` command package calls (`RI-14`), add structured fields/names beside command outputs where root tests inspect results, and rewrite root `tools/tillr-drain/*_test.go` command tests so they read `drain`'s contract examples and structured names instead of compiling the `tillr-drain` binary to compare human sentences (`RI-13`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place any new helper in `tools/tillr-drain/internal/<pkg>` with `// tillr-arch:` in `doc.go`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its field and mutex ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t01
- **Verify:** `go -C tools/tillr-drain test . -run 'TestArchitecture|TestContract'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every exported `drain` symbol referenced by root `tools/tillr-drain/*.go` (non-test) is listed and pinned by a compile-and-example contract test (`RI-14`), and `TestArchitecture` passes.
  - **c2:** Changing a private human report sentence in `drain` breaks no root command-package test (`RI-13`).

### Task t05: Build tillr-run extractor and adapter contract examples and pin Go readers (Slice 4)

Create `tools/tillr-run/contract/` (`provides`, `expects`, nineteen-key report header and `report.md` examples generated by `tools/tillr-run/extract` tests, `RESULT:` footer name set and parser examples, obstacle-field name set, `ending-capability` and `pause-kind` place entries, and adapter exit codes `2` and `124`), resolve `tillr-trace/bash-shim.sh` from `TILLR_INSTALL_ROOT` with sibling checkout fallback, and pin `tools/tillr-run/extract` (`report.go`, `D-UC22`) and `tools/tillr-run/run` (`settled.go` and tests) to those shared examples (`RI-15`, and the `tillr-run` half of `RI-16`–`RI-18`).

- **After:** none
- **Verify:** `go -C tools/tillr-run test ./...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-run/contract/` holds byte-stable report, `RESULT:` footer, obstacle-field, adapter-place, and exit-code entries written and checked by `tools/tillr-run/extract` unit tests.
  - **c2:** `tools/tillr-run/run` tests read `tools/tillr-run/contract/` examples rather than hand-typed report bytes (`RI-15`), and changing a header key in `extract/report.go` fails `extract`'s own contract test first.

### Task t06: Add baseline contract manifests, the conformance contract check, and go-affected consumer selection (Slice 5)

Seed baseline `contract/provides` and `contract/expects` files in the remaining nine utilities (`tillr`, `tillr-cli`, `tillr-store`, `tillr-gate`, `tillr-land`, `tillr-watch`, `tillr-loop`, `tillr-trace`, `tillr-roll`), implement the cross-utility contract check in `tools/tillr/conformance` ([`tillr-utility-contracts.md` §7.2](./tillr-utility-contracts.md#72-the-contract-check), `D-UC9`) with a monotonic shrinking allowlist of the remaining [Section 10](./tillr-utility-contracts.md#10-reach-ins-today) reach-in IDs, register the check in `sourceScanningEdges` (`tools/gate/go_edges.go`) and `tools/gate/go-test-edges.json`, and update `tools/tillr-gate/goaffected` so a changed path under `tools/<provider>/contract/` selects each consumer utility's contract tests in the lane gate ([`tillr-utility-contracts.md` §7.1](./tillr-utility-contracts.md#71-the-steps), `D-UC8`).

- **After:** t02, t03, t04, t05, t18
- **Verify:** `go -C tools/tillr test ./conformance/... && go -C tools/tillr-gate test ./goaffected/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every `tools/tillr*` utility has `contract/provides` and `contract/expects`, and `tools/tillr/conformance` fails on any unpinned entry, missing provider entry, undeclared cross-utility Go import, undeclared foreign SQL table, undeclared sibling binary invocation, or newly added allowlist ID (`D-UC9`), with `sourceScanningEdges` green.
  - **c2:** `SelectAffectedPackages` in `tools/tillr-gate/goaffected` selects the contract tests of every consumer declaring an expectation on `<provider>` whenever `tools/<provider>/contract/...` changes, and selects no extra consumer tests when `contract/` is untouched (`D-UC8`).

### Task t07: Build tillr-gate contract examples, places, exit codes, and event-kind ownership (Slice 9a)

Populate `tools/tillr-gate/contract/` with `gate.change`, `gate.plan`, and `gate.verdict` examples (`pass`, `fail`, `error`, `stalled`, and `pass-inherited`), exit codes (including stall `6`, `RI-36`), and output/shared places (`RI-35`, `RI-38`, replacing drain stderr text parsing on the gate with record fields), give `tillr-drain`'s wrapped store events distinct `drain.gate-*` event kinds so a binary can link both `tillr-gate` and `tillr-drain` while keeping historical `"gate.plan"` / `"gate.verdict"` store events readable in `lanestate`, `presence`, and `tools/tillr-watch/rules/*.toml` (`RI-37`), remove dead `land.candidate` and `land.attempt` models in `tools/tillr-view` (`RI-39`), and add consumer example-decoding tests in `tillr-land`, `tillr-drain`, `tillr-view`, `tillr-trace`, and `tillr-loop`, removing `RI-35`–`RI-39` from the conformance allowlist.

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t06
- **Verify:** `go -C tools/tillr-gate test ./... && go -C tools/tillr test ./conformance/... ./watch/... && go -C tools/tillr-drain test . ./lanestate/... ./presence/... -run 'TestArchitecture|TestContract|TestGate'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-gate/contract/` pins `gate.change`, `gate.plan`, and `gate.verdict` across all five outcomes plus exit codes and places, and tests in `tillr-land`, `tillr-drain`, `tillr-view`, `tillr-trace`, and `tillr-loop` decode `tillr-gate`'s example files directly.
  - **c2:** `RI-35`, `RI-36`, `RI-37`, `RI-38`, and `RI-39` are cleared and removed from the conformance allowlist, and watch rules plus `lanestate`/`presence` match both historical `"gate.verdict"`/`"gate.plan"` rows and the disambiguated `drain.gate-*` event kinds.

### Task t08: Pin tillr library entries and remove upward SQL reads from tools/tillr (Slice 10)

Complete `tools/tillr/contract/` with compile-checked symbol pins for the `tools/tillr` packages imported across utilities, move upward SQL reads of `items`, `workflow_selections`, `node_runs`, and `graph_revisions` out of `tools/tillr` (`store/judge_migration.go`, `definition/store.go`, and `watch/{tillr_source,source,silences,lifecycle,eval}.go`) behind caller-provided hooks or registered projection callbacks owned by the table owners (`RI-41`), and add a structured recovery code beside the store-recovery sentence consumed by `tillr-view` (`RI-45`), removing `RI-41` and `RI-45` from the conformance allowlist.

- **After:** t06
- **Verify:** `go -C tools/tillr test ./... && go -C tools/tillr-view test ./... -run 'TestContract|TestRecovery|TestStatus'`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `rg 'FROM (items|workflow_selections|node_runs|graph_revisions)\b' tools/tillr -g '!*_test.go'` returns nothing (`RI-41`), with behavior preserved across `store`, `definition`, and `watch` tests.
  - **c2:** `tools/tillr/contract/` pins the library's exported contract symbols and structured recovery code (`RI-45`), and `RI-41` and `RI-45` are removed from the conformance allowlist.

### Task t09: Pin tillr-loop against gate, land, item, and drain contract examples (Slice 11)

Populate `tools/tillr-loop/contract/` (`describe` and the step faces), replace permissive shell stand-ins in `tools/tillr-loop/loop/*_test.go` with contract checks against `tillr-gate`, `tillr-land`, and `tillr-item` face definitions and examples so a renamed provider flag fails both the provider's and `tillr-loop`'s contract tests (`RI-47`), and replace `tillr-loop`'s local `item.verdict`, criterion-hash, and claim-class copies with `tillr-item`'s contract examples and name sets (`RI-48`), removing `RI-47` and `RI-48` from the conformance allowlist (`RI-49` and `RI-50` were cleared in `19f56bb8`).

- **After:** t07
- **Verify:** `go -C tools/tillr-loop test ./... && go -C tools/tillr test ./conformance/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-loop` contract tests validate `tillr-gate`, `tillr-land`, and `tillr-item` invocations against each provider's `contract/` face entries rather than stand-ins that ignore flags (`RI-47`).
  - **c2:** `tillr-loop` uses `tillr-item`'s contracted `item.verdict` shape, criterion hash, and claim-class name set (`RI-48`), and `RI-47`–`RI-50` are absent from the conformance allowlist.

### Task t10: Move tillr-roll and tillr-drain keep onto CLI records and place entries without opening the store (Slice 12)

Populate `tools/tillr-roll/contract/`, replace `tools/tillr-roll`'s direct SQLite reads and writes (`drain.build-started`, `landings`, and `drain.roll-failed`) with `tillr-drain` and `tillr-land` CLI faces so `tillr-roll` opens no store and `modernc.org/sqlite` leaves `tools/tillr-roll/go.mod` (`RI-51` and the roller half of `RI-58`), replace human-line matching between `tillr-roll`, `tillr-drain`, and `tillr-view` (`schema migration required`, two-line `restart --wait` in `defaultRestart`, and `tillr-roll: ` prefix) with structured exit codes and `--json` records (`RI-52`), and contract shared roll files, exit code `3`, sharded module lists, and `tillr-drain keep` process/`stop` entries (`RI-53`, `RI-54`).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place new domain code in `tools/tillr-drain/internal/<pkg>` or `keep/`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t06
- **Verify:** `go -C tools/tillr-roll test ./... && go -C tools/tillr-drain test . ./keep/... -run 'TestArchitecture|TestContract|TestKeep|TestRestart' && go -C tools/tillr test ./conformance/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-roll` opens no SQLite database (`rg 'sql\.Open|modernc\.org/sqlite' tools/tillr-roll` returns nothing) and uses provider seed/example files in tests (`RI-51`, roller half of `RI-58`).
  - **c2:** `RI-52`, `RI-53`, and `RI-54` are cleared and removed from the conformance allowlist, and `TestArchitecture` passes.

### Task t11: Build tillr-trace contract examples, surface SQL errors, drop manifest.json, and contract run states (Slice 13a)

Populate `tools/tillr-trace/contract/` (`run` JSON document examples for the canary run, a run without a log, and an unknown run, plus a `bash-shim.sh` `proc.exec` line example), update `tools/tillr-view` (`serveread.go` and `trace_test.go`) to decode `tillr-trace`'s contracted `run` document and examples while removing `tillr-view`'s second `proc-exec.jsonl` parser (`RI-57`), make `tools/tillr-trace` fail with an explicit error on SQL schema/query errors instead of returning empty rows (`RI-55`), remove dead `manifest.json` lookup in `tools/tillr-trace/corpus.go` (`RI-56`), replace hand-typed DDL in `tools/tillr-trace/trace_test.go` with provider seed files (`RI-58`), and switch `tillr-item` and `tillr-view` onto `tillr-run`'s contracted run-state name set (`RI-20`, plus the trace half of `RI-18`).

- **After:** t05, t07
- **Verify:** `go -C tools/tillr-trace test ./... && go -C tools/tillr-view test ./... -run 'TestContract|TestTrace|TestRun' && go -C tools/tillr test ./conformance/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tools/tillr-trace` reports SQL column/table errors instead of empty run rows (`RI-55`), removes `manifest.json` (`RI-56`), seeds tests from provider builders rather than inline DDL (`RI-58`), and pins `run` and `bash-shim.sh` examples in `tools/tillr-trace/contract/`.
  - **c2:** `tools/tillr-view` reads `tillr-trace`'s contract examples without running the `tillr-trace` binary in unit tests or parsing `proc-exec.jsonl` a second time (`RI-57`), and `RI-20`, `RI-55`, `RI-56`, `RI-57`, and `RI-58` are removed from the conformance allowlist.

### Task t12: Unify the program list, list store/watch registrations, and bring tillr-watch under conformance (Slice 14a)

Move the canonical program list into `tools/tillr` and read it from `tillr-cli`, `tillr-drain` schema roll, `tillr-roll`, and `packmirror` (`RI-44`), list load-time table/event registrations as explicit contract entries (`RI-42`), switch `tillr-store` inventory and schema tests to read owners' `contract/` place and table entries without building sibling binaries (`RI-43`), and bring `tillr-watch` under the four conformance pieces (`tillr` exit codes, contracted envelopes, `conformance.RunBinarySuite`, `tillr-store init` watch table creation, and `gate` event-kind linkage enabled by `t07`; `RI-46`).

- **After:** t07, t08, t10
- **Verify:** `go -C tools/tillr-cli test ./... && go -C tools/tillr-store test ./... && go -C tools/tillr-watch test ./... && go -C tools/tillr test ./conformance/...`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tillr-cli`, `tillr-drain`, `tillr-roll`, and `packmirror` read one shared program list from `tools/tillr` (`RI-44`), and `tillr-store` inventory/tests build no sibling binaries (`RI-42`, `RI-43`).
  - **c2:** `tillr-watch` passes `conformance.RunBinarySuite`, links `gate` event kinds without error, has its tables created by `tillr-store init` (`RI-46`), and `RI-42`–`RI-44` and `RI-46` are removed from the conformance allowlist.

### Task t13: Settle tillr-run to tillr-drain table writes and shared names (Slice 6)

Complete `tools/tillr-run/contract/` (`run.record`, run states, end causes, pause kinds, `landing-offer` and `ending-capability` place entries) and eliminate raw SQL writes to `lanes`, `read_only_runs`, and `quota_pauses` plus duplicate `RESULT:` parsers and obstacle-field tables in `tools/tillr-drain` (`RI-16`, `RI-17`, `RI-19`, `RI-21`) using the cross-utility boundary ruled in [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) (listed `tools/tillr-run/run` functions under Option A or C, or `tillr-run` CLI faces and records under Option B).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t05, t06
- **Verify:** `go -C tools/tillr-run test ./... && go -C tools/tillr-drain test . -run 'TestArchitecture|TestContract' && go -C tools/tillr test ./conformance/...`
- **Waits on questions:**
  - [`docs/design/tillr-utility-contracts.md#OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) — decides whether `tillr-drain` calls listed Go functions in `tools/tillr-run/run` (Options A/C) or `tillr-run` CLI faces and records only (Option B)
- **Criteria:**
  - **c1:** No production file in `tools/tillr-drain` executes `INSERT`, `UPDATE`, or `DELETE` on `runs`, `lanes`, `read_only_runs`, or `quota_pauses` (`RI-19`).
  - **c2:** `RI-16`, `RI-17`, `RI-18`, `RI-19`, and `RI-21` are cleared per [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) and removed from the conformance allowlist, and `TestArchitecture` passes.

### Task t14: Settle tillr-item and tillr-drain bidirectional reads, writes, and faces (Slice 7)

Eliminate raw SQL writes from `tools/tillr-drain` to `items`, `item_criteria`, `comment_intake`, and `comment_intake_documents` (`RI-22`), settle `tillr-drain` ↔ `tillr-item` table reads, retry/acknowledgment name sets, unregistered event-kind matches, and `state` / `sync` face contracts (`RI-23`–`RI-26`) per the owner's ruling on [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) (listed `tools/tillr-item/item` package functions under Options A/C, or CLI faces and contracted plain tables with cross-utility Go imports removed under Option B).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t03, t06
- **Verify:** `go -C tools/tillr-item test ./... && go -C tools/tillr-drain test . -run 'TestArchitecture|TestContract' && go -C tools/tillr test ./conformance/...`
- **Waits on questions:**
  - [`docs/design/tillr-utility-contracts.md#OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) — decides whether `tillr-drain` calls listed Go functions in `tools/tillr-item/item` (Options A/C) or CLI faces and contracted plain tables only (Option B)
- **Criteria:**
  - **c1:** No production file in `tools/tillr-drain` writes `tillr-item`-owned tables directly (`RI-22`), and `tillr-drain` no longer parses `tillr-item state --help` or matches unregistered item event kinds (`RI-25`, `RI-26`).
  - **c2:** `RI-22` through `RI-26` are cleared per [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) and removed from the conformance allowlist, and `TestArchitecture` passes.

### Task t15: Break the tillr-land and tillr-drain module cycle and contract landing interfaces (Slice 8)

Complete `tools/tillr-land/contract/` (`land.landing`, landing results, refusal reasons, ref prefixes, land lock, and landing row builder), remove `github.com/mschulkind-oss/tillr-drain` from `tools/tillr-land/go.mod` (`RI-27`), and settle `trunk_history` / `trunk_rewrites` ownership (`RI-28`), duplicate `trunk_lock.go` (`RI-29`), landing result/reason copies (`RI-30`), ref-prefix literals (`RI-31`), and `items` / `landing_claims` / `landings` reads (`RI-33`, plus `tillr-drain` / `tillr-item` half of `RI-32`) per [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1).

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t06
- **Verify:** `go -C tools/tillr-land test ./... && go -C tools/tillr-drain test . -run 'TestArchitecture|TestContract' && go -C tools/tillr test ./conformance/...`
- **Waits on questions:**
  - [`docs/design/tillr-utility-contracts.md#OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) — decides whether `tillr-drain` links `tools/tillr-land/land` types and lock (Options A/C) or uses CLI faces, records, and place entries only (Option B)
- **Criteria:**
  - **c1:** `tools/tillr-land/go.mod` does not require `github.com/mschulkind-oss/tillr-drain` (`RI-27`), and each ref prefix and table has a single contracted owner (`RI-28`, `RI-31`).
  - **c2:** `RI-27` through `RI-31` and `RI-33` are cleared per [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) and removed from the conformance allowlist, and `TestArchitecture` passes.

### Task t16: Settle gate record types and remaining tillr-view cross-utility reads and fixtures (Slices 9b and 13b)

Settle `RI-34` per [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) (either extracting shared record types/decoders into `tools/tillr-gate/gate` under Option A or keeping local decoders pinned exclusively to `tools/tillr-gate/contract/` examples under Options B and C), settle the remaining `tillr-view` cross-utility reads over `tillr-drain`, `tillr-run`, `tillr-land`, and `tillr-item` (`RI-03`, `RI-32`, and removing `tillr-view`'s cross-utility Go imports in favor of CLI record faces if Option B or C is chosen), replace the remaining hand-seeded drain/run/land test fixtures in `tools/tillr-view/*_test.go` with owner builders (`RI-02`, `RI-32`), and delete [`tools/tillr-view/testdata/serve-fixture.sql`](../../tools/tillr-view/testdata/serve-fixture.sql).

**Standing `tools/tillr-drain` rules:** If `tools/tillr-drain` is modified (e.g., adding CLI faces under Option B or C), must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/`, keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t07, t11, t13, t14, t15
- **Verify:** `go -C tools/tillr-view test ./... && go -C tools/tillr test ./conformance/...`
- **Waits on questions:**
  - [`docs/design/tillr-utility-contracts.md#OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) — decides whether `tillr-view` links listed reader/record packages (Option A) or links no other utility outside `tools/tillr` and reads CLI records and contracted plain tables (Options B and C)
- **Criteria:**
  - **c1:** `tools/tillr-view/testdata/serve-fixture.sql` is deleted, no `tools/tillr-view` test seeds foreign tables by hand (`RI-02`, `RI-32`), and `tillr-view`'s cross-utility imports conform to [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1).
  - **c2:** `RI-02`, `RI-03`, `RI-32`, and `RI-34` are cleared and removed from the conformance allowlist.

### Task t19: Replace tillr-view store-only readiness and history-waiting copies with tillr-drain's contracted reader (Slice 1d)

Implement the owner's rulings on [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) and [`OQ-UC2`](./tillr-utility-contracts.md#OQ-UC2) (`D-UC27`, [`tillr-utility-contracts.md` §8.12](./tillr-utility-contracts.md#812-slice-1-splits-what-tillr-view-can-verify-today-from-new-drain-entries-and-store-only-readiness)): provide the chosen `tillr-drain` store-only / `--at-seq` readiness and waiting interface and its `tools/tillr-drain/contract/` examples (or CLI `why` surfaces under [`OQ-UC2`](./tillr-utility-contracts.md#OQ-UC2) Options B and C), delete `tools/tillr-view/dispatchable.go`, `tools/tillr-view/dispatchable_test.go`, and `tillr-view`'s local history-waiting planner rules in `tools/tillr-view/waiting.go` and `tools/tillr-view/why_pass.go`, switch `status --store` (`status_store.go`, `counts.go`), Observatory `GET /api/v1/snapshot`, `GET /api/v1/waiting`, and `GET /api/v1/why` (`serve.go`, `waiting.go`, `why_pass.go`), `tillr-view waiting --history`, and the store-only waiting tests onto `tillr-drain`'s contracted surface and examples (`RI-04`), and remove `RI-04` from the `tools/tillr/conformance` allowlist.

**Standing `tools/tillr-drain` rules:** Must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` — add no new domain `.go` file in `tools/tillr-drain/drain/` (place new domain code in `tools/tillr-drain/internal/<pkg>` or a leaf reader package without importing `drain`, `D-GR47`), keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and keep `struct Loop` within its ceilings. Run `just format` and `just pack-sync` before committing.

- **After:** t02, t06
- **Verify:** `go -C tools/tillr-drain test . -run 'TestArchitecture|TestContract' && go -C tools/tillr-view test ./... && go -C tools/tillr test ./conformance/...`
- **Waits on questions:**
  - [`docs/design/tillr-utility-contracts.md#OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) — decides whether `tillr-view` links a listed `tillr-drain` Go reader package under Option A or calls `tillr-drain` CLI record faces only under Options B and C
  - [`docs/design/tillr-utility-contracts.md#OQ-UC2`](./tillr-utility-contracts.md#OQ-UC2) — decides how `status --store`, Observatory `/api/v1/snapshot` and `/api/v1/waiting`, and `waiting --history` obtain readiness and hold answers once `dispatchable.go` and `readWaitingAt` are removed
- **Criteria:**
  - **c1:** `tools/tillr-view/dispatchable.go`, `tools/tillr-view/dispatchable_test.go`, and local hold-derivation rules in `tools/tillr-view/waiting.go` are removed (`RI-04`), and no `tools/tillr-view` test builds a `tillr-drain` binary (`rg 'tillr-drain' tools/tillr-view -g '*_test.go'` matches no `go build` invocation).
  - **c2:** `status --store`, `/api/v1/snapshot`, `/api/v1/waiting`, and `waiting --history` follow the owner's [`OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) and [`OQ-UC2`](./tillr-utility-contracts.md#OQ-UC2) rulings against `tools/tillr-drain/contract/` examples, `RI-04` is removed from the conformance allowlist, and `TestArchitecture` passes.

### Task t17: Remove the empty reach-in allowlist from the conformance contract check (Slice 14b)

Verify that every reach-in `RI-01` through `RI-58` in [`tillr-utility-contracts.md` §10](./tillr-utility-contracts.md#10-reach-ins-today) has been cleared across all thirteen utilities and delete the reach-in exception allowlist and its exemption code path from `tools/tillr/conformance` ([`tillr-utility-contracts.md` §11 Slice 14](./tillr-utility-contracts.md#11-what-i-would-build-in-order)).

- **After:** t09, t10, t12, t16, t19
- **Verify:** `go -C tools/tillr test ./conformance/...`
- **Waits on questions:**
  - [`docs/design/tillr-utility-contracts.md#OQ-UC1`](./tillr-utility-contracts.md#OQ-UC1) — requires the question-held slices (`t13` to `t16` and `t19`) to land before the conformance exception list reaches zero
  - [`docs/design/tillr-utility-contracts.md#OQ-UC2`](./tillr-utility-contracts.md#OQ-UC2) — requires Slice 1d (`t19`, `RI-04`) to land before the conformance exception list reaches zero
- **Criteria:**
  - **c1:** `tools/tillr/conformance` enforces every rule of [`tillr-utility-contracts.md` §7.2](./tillr-utility-contracts.md#72-the-contract-check) with no allowed-exception list, and passes across the whole repository.
