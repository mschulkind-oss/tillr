---
title: "What tillr promises a consumer, what it changes for one, and what it will not change — implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-03
planning-actions: none
depends-on:
  - tillr-separable-parts.md
summary: "Verified at commit 3e35c17dc7d5: all five sequential single-commit tasks (s1 through s5) have landed on HEAD — standalone plain-command tillr run exec and stock command adapter (s1 / P3, 7aca104c), explicit-store standalone recipe and tillrdocs check (s2 / P2, e375b693, 8035a56e), published docs/reference/tillr-consumer-contract.md with tillrdocs verification and dated Changes feed (s3 / P4, c988c8df), drain.node-output-accepted events and accepted node outputs and no_commit receipts on tillr item show (s4 / D-FQ3, a3f0cb26), and shared /proc liveness in tillr-run so tillr run status reports vanished runs as interrupted without tillr-drain (s5 / P6, d6454051) — while blocked OQ-FQ7 and OQ-FQ8 remain parked on AutoQA leaving the Icebox."
---

# What tillr promises a consumer, and what it will not change — implementation plan

**Design:** [`tillr-separable-parts.md`](./tillr-separable-parts.md)
**Design stamped at:** `b6f8b99deb765b4949445505e921db3c853e8198`
**Tree verified at:** `3e35c17dc7d5` (2026-12-03)

Only [`OQ-FQ1`](./tillr-separable-parts.md#OQ-FQ1) (2026-11-17)
and the 2026-11-17 graph-change ruling ([Section 7.2](./tillr-separable-parts.md#72-graph-change))
are owner rulings. [`D-FQ1`](./tillr-separable-parts.md#D-FQ1) through
[`D-FQ5`](./tillr-separable-parts.md#D-FQ5) and all task cuts, file paths, event kinds, schema
columns, and JSON fields below are the designer's engineering decisions, which the owner may
overturn ([`D-PR2`](../tillr/decision-provenance-review.md#decision-ledger)).
[`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8)
remain blocked until [`tillr-autoqa.md`](./tillr-autoqa.md) leaves the Icebox; under
[`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) (2026-11-27,
[per-step question holds](../reference/tillr-per-step-question-holds.md)), neither question holds any of Tasks
`s1` through `s5`.

## Ground truth on HEAD

Verified against `HEAD` (`3e35c17dc7d5`, 2026-12-03) — all five tasks (`s1` through `s5`) have
landed:

- **Pre-existing baseline (`P1`, `P5`, `R3-3`–`R3-10`):** `P1`
  ([`tools/tillr/examples/recorded-verdict/`](../../tools/tillr/examples/recorded-verdict/)) and
  `P5` (`checkTerminalEvidence` in [`terminal_evidence.go`](../../tools/tillr-item/item/terminal_evidence.go),
  `SetStateWithReceipt` in [`state.go`](../../tools/tillr-item/item/state.go), and `--require-verdicts` in
  [`hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go)) are built, along with
  `R3-3` through `R3-10` and `--root` command-registry lookup (`ResolveCommand` in
  [`workflow.go`](../../tools/tillr-drain/workflow/workflow.go)).
- **Task `s1` (`P3`, built in `7aca104c`):** `execFace` in
  [`tools/tillr-run/main.go`](../../tools/tillr-run/main.go) skips `run.ResolveBackendsDir()` when
  `--backends-dir` is empty and `req.Backend == "command"`, and
  [`tools/tillr-run/backends/command/`](../../tools/tillr-run/backends/command/) ships `pause-kind`
  (`cannot-resume`) and `extract-report`.
- **Task `s2` (`P2`, built in `e375b693`, `8035a56e`):**
  [`SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md) carries the explicit-store
  standalone recipe naming the single-dispatcher invariant and `run-link-missing`, exercised
  hermetically by [`tools/tillr/tillrdocs`](../../tools/tillr/tillrdocs).
- **Task `s3` (`P4`, built in `c988c8df`):**
  [`docs/reference/tillr-consumer-contract.md`](../reference/tillr-consumer-contract.md) publishes
  the consumer contract and dated `## Changes` feed, verified by
  [`tools/tillr/tillrdocs`](../../tools/tillr/tillrdocs).
- **Task `s4` ([`D-FQ3`](./tillr-separable-parts.md#D-FQ3), built in `a3f0cb26`):**
  `acceptNodeSettlementWithDelivery` in
  [`node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) appends
  `drain.node-output-accepted` in the same write transaction as `node_artifacts`, and `Show` in
  [`show.go`](../../tools/tillr-item/item/show.go) prints accepted `node_outputs` and the latest
  `drain.graph-completed` `no_commit` receipt (`graph_completed`).
- **Task `s5` (`P6`, built in `d6454051`):**
  [`tools/tillr-run/run/liveness.go`](../../tools/tillr-run/run/liveness.go) owns shared `/proc`
  and runner-owner liveness (`ProcessStoreIdentity`, `ProcessStart`, `LiveRunProcessIDs`), `Exec`
  stamps `TILLR_LOOP_STORE` when unset and records `runner_pid` / `runner_start`,
  `StatusRecordWithLiveness` in [`read.go`](../../tools/tillr-run/run/read.go) reports vanished
  runs as `interrupted` without mutating SQLite bytes, and
  [`orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go) delegates to `tillr-run/run`.
- **Remaining unheld tasks:** none. [`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and
  [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8) remain blocked until
  [`tillr-autoqa.md`](./tillr-autoqa.md) leaves the Icebox.

## Map and traps

- **Drain architecture rules (`TestArchitecture` in
  [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Tasks
  `s4` and `s5` touch `tools/tillr-drain` and must pass
  `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add no new domain `.go` file in
  `tools/tillr-drain/drain/` (place new drain helpers in an `internal/<pkg>` package with a valid
  integer `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`), keep any `*_bridge.go` or
  `*_aliases.go` wrappers in `drain/` to at most 10 lines, and add zero fields or mutexes to
  `struct Loop`.
- **Pack mirror, formatting, and `tillrdocs`:** Every task modifying `tools/tillr*` or
  `yolo-packs/tillr/skills/tillr-operating/SKILL.md` must stage new files first, run `just format`,
  and run `just pack-sync` (when `tools/tillr*` changes) so `yolo-packs/tillr/files/local/share/tillr/`
  has zero drift. Never add a flag table or indented `--flag` option list to any module `README.md`
  or `SKILL.md` (`CheckNoFlagTable` in
  [`tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)); name faces in prose or runnable
  fenced commands and let `--help` carry flags.
- **Companion-plan stamp preservation:** Any task (`s3`, `s5`) that edits
  [`tillr-separable-parts.md`](./tillr-separable-parts.md) must update `Design stamped at` in
  this file to `git hash-object docs/design/tillr-separable-parts.md` after `just format` in the
  same commit so `companionPlanCurrent` and `tillr item sync` stay current.
- **Fresh-store compatibility (`A1`):** Any read added to `tillr item show` or `tillr run status`
  must guard optional tables or columns via `pragma_table_info` so a store initialized only by
  `tillr store init` and `tillr item apply` continues exiting `0`.
- **Sequential `After:` chain:** Tasks `s1` through `s5` run sequentially (`s1 -> s2 -> s3 -> s4 -> s5`,
  keeping `P6` last per [`D-FQ1`](./tillr-separable-parts.md#D-FQ1)) so `just pack-sync` commits
  never collide on `support-revision` and each surface addition after `s3` updates
  `docs/reference/tillr-consumer-contract.md` cleanly.

## Tasks

### Task s1: Run plain commands through standalone tillr run exec and ship a stock command adapter

Update `execFace` in [`tools/tillr-run/main.go`](../../tools/tillr-run/main.go) so `"backend": "command"`
runs via `tillr run exec` without requiring `--backends-dir` or an installed backends root, add a
tracked `tools/tillr-run/backends/command/` adapter (`pause-kind` declaring `cannot-resume` and
`extract-report` writing an empty report) for callers passing `--backends-dir`, document plain
command execution in [`tools/tillr-run/README.md`](../../tools/tillr-run/README.md) without flag
tables, and run `just format` and `just pack-sync` ([Section 1.1 `A4`](./tillr-separable-parts.md#11-now-or-queued-at-once),
[Section 3 `P3`](./tillr-separable-parts.md#3-proposed-work), [`D-FQ1`](./tillr-separable-parts.md#D-FQ1)).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./run -run 'TestCommand' && go -C tools/tillr-run test . -run 'TestExecFace|TestCommand' && go run -C tools/tillr ./cmd/tillr-docs-check`
- **Criteria:**
  - **c1:** `execFace` in `tools/tillr-run/main.go` skips `run.ResolveBackendsDir()` when `--backends-dir` is empty and the decoded `run.request` sets `req.Backend == "command"`, while still resolving `--backends-dir` as before for agent backends.
  - **c2:** `tools/tillr-run/backends/command/pause-kind` (static single-line declaration file containing `cannot-resume\n`, readable by `run.ReadPauseKind` in `tools/tillr-run/run/pause.go`) and `tools/tillr-run/backends/command/extract-report` (executable script accepting `--backend`, `--exit-code`, `--out <path>`, and optional `--landing-offer <path>`, writing an empty report file to `--out <path>` when given and exiting `0`) are tracked and mirrored by `just pack-sync`.
  - **c3:** Automated CLI tests in `tools/tillr-run` run `/bin/true` (exit `0`) and `/bin/false` (exit `1`) through `tillr-run exec` in a non-Git temp directory with no `tillr-drain`, both with `--backends-dir` omitted (`TILLR_INSTALL_ROOT` pointed at a nonexistent path) and with `--backends-dir` pointing at `tools/tillr-run/backends`, asserting `tillr-run exec` process exit codes `0` and `1`, `state: "exited"`, `end_cause: "normal-exit"` with `exit_code` `0` and `1`, `spend_status: "not-applicable"`, recorded `run.allocate` and `run.finish` events, and zero `run.usage` events; `tools/tillr-run/README.md` documents the plain-command path with zero `tillrdocs` findings.

### Task s2: Document the explicit-store consumer recipe and check every command in tillrdocs

Add the standalone explicit-store consumer recipe to
[`yolo-packs/tillr/skills/tillr-operating/SKILL.md`](../../yolo-packs/tillr/skills/tillr-operating/SKILL.md)
(with no flag table or indented `--flag` list) and add mechanical command and execution coverage in
[`tools/tillr/tillrdocs`](../../tools/tillr/tillrdocs) ([Section 1.1 `A3`](./tillr-separable-parts.md#11-now-or-queued-at-once),
[Section 3 `P2`](./tillr-separable-parts.md#3-proposed-work), [`D-FQ1`](./tillr-separable-parts.md#D-FQ1)).
Run `just format` and `just pack-sync` if `tools/tillr*` changes.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./tillrdocs -run 'TestExplicitStore|TestMain' && go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check yolo-packs/tillr/skills/tillr-operating/SKILL.md`
- **Criteria:**
  - **c1:** `yolo-packs/tillr/skills/tillr-operating/SKILL.md` gains an explicit-store standalone section showing a non-drain caller initializing a store with `--store`, applying an `item.record`, running a plain command in a `--lane-root` outside any checkout via `tillr run exec`, and reading back `tillr item show`, `tillr run status`, `tillr view status`, and `tillr view events --since`, while stating the one-dispatcher-per-store invariant and naming the `run-link-missing` hold `tillr-drain` places on runs it did not dispatch.
  - **c2:** `tools/tillr/tillrdocs` verifies that every `tillr` / `tillr-<noun>` command in the explicit-store recipe answers `--help` with exit `0` and includes a hermetic test exercising the documented command sequence on a fresh store outside Git, with `just pack-sync` clean.

### Task s3: Publish the consumer contract reference with mechanical checks and a dated Changes feed

Publish `docs/reference/tillr-consumer-contract.md` carrying the authoritative consumer surface,
internal-surface boundary, breaking-change rules, and dated `## Changes` feed, point
[Section 2 of `tillr-separable-parts.md`](./tillr-separable-parts.md#2-the-contract-between-tillr-and-a-consumer)
at that reference while keeping existing heading anchors intact (and re-stamping this plan), and
verify every named face, flag, and record constant in [`tools/tillr/tillrdocs`](../../tools/tillr/tillrdocs)
([Section 1.1 `A5`](./tillr-separable-parts.md#11-now-or-queued-at-once),
[Section 2](./tillr-separable-parts.md#2-the-contract-between-tillr-and-a-consumer),
[Section 3 `P4`](./tillr-separable-parts.md#3-proposed-work), [`D-FQ1`](./tillr-separable-parts.md#D-FQ1)).
Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./tillrdocs -run 'TestConsumerContract|TestMain' && go -C tools/tillr test ./packdocs -run 'TestDeclared|TestTransform' && uvx vantage-check docs/reference/tillr-consumer-contract.md docs/design/tillr-separable-parts.md docs/design/tillr-separable-parts-plan.md && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** `docs/reference/tillr-consumer-contract.md` defines the stable consumer surface (dispatcher and utility commands, callable faces, explicit-store flags, exit codes `0..5`, `record.Envelope` version `1` and `producer.system` / `producer.utility` rules, consumer-written and consumer-read record kinds, `tillr run exec` environment variables, lane-name aliases, what remains internal, and a dated `## Changes` list with its initial `YYYY-MM-DD` entry), and `docs/tillr/design-status.md` links it as `shipped`.
  - **c2:** `docs/design/tillr-separable-parts.md` links to `docs/reference/tillr-consumer-contract.md` from Section 2 while preserving `#2-the-contract-between-tillr-and-a-consumer`, `#21-the-stable-surface`, `#22-what-is-internal-and-may-change-daily`, `#23-how-a-consumer-learns-of-a-breaking-change`, and `#24-how-requests-and-answers-travel` so all incoming citations pass `design-citations`, and updates `Design stamped at` in `docs/design/tillr-separable-parts-plan.md` to the formatted blob SHA of `docs/design/tillr-separable-parts.md`.
  - **c3:** `tools/tillr/tillrdocs` checks `docs/reference/tillr-consumer-contract.md` in `tillr-docs-check`, failing when any named CLI face or flag does not appear on `--help`, when any named record-kind constant is absent from the codebase, or when `## Changes` lacks a dated `YYYY-MM-DD` entry, with unit tests covering positive and negative cases and `just pack-sync` clean.

### Task s4: Record accepted node-output events and print node outputs and no_commit receipts on item show

Implement the remaining [`D-FQ3`](./tillr-separable-parts.md#D-FQ3) adjustments: emit a store event
for each accepted node output in [`node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)
and include accepted `node_artifacts` and the latest `drain.graph-completed` `no_commit` receipt on
`tillr item show` ([`show.go`](../../tools/tillr-item/item/show.go)), logging the additive surface
update in `docs/reference/tillr-consumer-contract.md` `## Changes`
([Section 1.2 `B2` and `B3`](./tillr-separable-parts.md#12-on-the-existing-design-path),
[Section 3](./tillr-separable-parts.md#3-proposed-work), [`D-FQ3`](./tillr-separable-parts.md#D-FQ3)).
Obey `TestArchitecture` (no new domain `.go` file in `tools/tillr-drain/drain/`, `*_bridge.go` /
`*_aliases.go` wrappers at most 10 lines, and `struct Loop` under its field and mutex ceilings),
run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestNodeOutputs|TestNoCommit' && go -C tools/tillr-item test ./item -run 'TestShow|TestSyncOverThisRepositorysDocuments' && go -C tools/tillr test ./tillrdocs -run 'TestConsumerContract|TestMain'`
- **Criteria:**
  - **c1:** `acceptNodeSettlementWithDelivery` in `tools/tillr-drain/drain/node_outputs.go` appends a `drain.node-output-accepted` event (`object_type: "item"`, `object_id: itemID`, payload carrying `item_id`, `attempt`, `node_id`, `run_id`, `name`, `type`, `sha256`, and `location`) in the same write transaction that inserts each accepted `node_artifacts` row, readable via `tillr view events` / `tillr store events`, while passing `TestArchitecture`.
  - **c2:** `Show` in `tools/tillr-item/item/show.go` reads accepted `node_artifacts` for the item (guarded by `pragma_table_info('node_artifacts')` so stores never opened by `tillr-drain` still exit `0` per `A1`) and the latest `drain.graph-completed` event payload (`reason` and `record` path for `no_commit` completions, alongside charter `lifecycle_reason`, `lifecycle_by`, and `resolves_via`), emitting additive fields on the `item.show` record and recording a dated line under `## Changes` in `docs/reference/tillr-consumer-contract.md`; `just format` and `just pack-sync` leave zero drift.

### Task s5: Share dead-process liveness in tillr-run and report interrupted runs on tillr run status

Move shared `/proc` and runner-owner liveness detection into `tools/tillr-run/run/`, stamp
`TILLR_LOOP_STORE` on `tillr-run exec` child environments when unset while recording the runner's
`(pid, start)` on `runs`, report `running` rows whose runner and marked worker processes are dead as
`interrupted` on `tillr run status` without mutating the store, delegate
[`orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go) to the shared `tillr-run/run`
scanner, and update `docs/reference/tillr-consumer-contract.md` and
[`tillr-separable-parts.md`](./tillr-separable-parts.md) (with this plan re-stamped)
([Section 1.2 `B5`](./tillr-separable-parts.md#12-on-the-existing-design-path),
[Section 3 `P6`](./tillr-separable-parts.md#3-proposed-work), [`D-FQ1`](./tillr-separable-parts.md#D-FQ1)).
Obey `TestArchitecture` (no new domain `.go` file in `tools/tillr-drain/drain/`, `*_bridge.go` /
`*_aliases.go` wrappers at most 10 lines, and `struct Loop` under its field and mutex ceilings),
run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./run -run 'TestStatus|TestLiveRun|TestOrphan' && go -C tools/tillr-run test . -run 'TestStatus|TestOrphan' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/procguard -run 'TestLiveRun|TestOrphan' && go -C tools/tillr-item test ./item -run '^TestSyncOverThisRepositorysDocuments$' && uvx vantage-check docs/design/tillr-separable-parts.md docs/design/tillr-separable-parts-plan.md`
- **Criteria:**
  - **c1:** `tools/tillr-run/run/` owns the Linux `/proc` marked-run and runner-owner liveness helpers (`ProcessStoreIdentity`, `ProcessStart`, `LiveRunProcessIDs`), `Exec` in `tools/tillr-run/run/exec.go` stamps `TILLR_LOOP_STORE` (resolved from `s.Path()`) on child environments when unset and records the `tillr-run exec` runner's `runner_pid` and `runner_start` via `store.RegisterColumn` in `tools/tillr-run/run/schema.go` (preserving compatibility with unmigrated read-only stores via `pragma_table_info('runs')`), and `tools/tillr-drain/internal/procguard/orphan.go` calls `tillr-run/run` instead of maintaining a duplicate `/proc` process scan (`TestArchitecture` passes).
  - **c2:** `statusFace` in `tools/tillr-run/main.go` (via `run.StatusRecordWithLiveness`) reports `state: "interrupted"` and `end_cause: "interrupted"` without modifying SQLite bytes when a stored `running` row has no live recorded runner process (`runner_pid` / `runner_start` check rejecting recycled PIDs) and no live marked worker in `LiveRunIDs(storePath)`, while reporting `state: "running"` while the runner or child is alive.
  - **c3:** A test in `tools/tillr-run` starts a standalone `tillr-run exec` process with no `tillr-drain`, kills the runner and child with `SIGKILL` so no `run.finish` is written, and asserts `tillr-run status --store <db> --run <id>` reports `interrupted`; `docs/reference/tillr-consumer-contract.md` logs the update under `## Changes`, `docs/design/tillr-separable-parts.md` marks `s1`–`s5` built with `docs/design/tillr-separable-parts-plan.md` re-stamped, and `just format` plus `just pack-sync` leave zero drift.

---

## Reconciliation record

- **2026-12-03 (stage `BUILT` settlement, `3e35c17dc7d5`):** Verified all five tasks landed on `HEAD` — `s1` (`7aca104c`), `s2` (`e375b693`, `8035a56e`), `s3` (`c988c8df`), `s4` (`a3f0cb26`), and `s5` (`d6454051`). Advanced both [`tillr-separable-parts.md`](./tillr-separable-parts.md) (`status: in-review` while [`OQ-FQ7`](./tillr-separable-parts.md#OQ-FQ7) and [`OQ-FQ8`](./tillr-separable-parts.md#OQ-FQ8) remain blocked on AutoQA leaving the Icebox) and this companion plan to `stage: BUILT`, updated the body and evidence sections, and restamped the plan to `b6f8b99deb765b4949445505e921db3c853e8198`.
