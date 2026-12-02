---
title: "What a non-landing workflow still lacks — build plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
summary: "Build tasks for tillr-non-landing-workflow-gaps.md: P6 (shared /proc liveness and interrupted tillr run status) landed in d6454051; Tasks t1 (plain-directory boundary check), t2 (digest-bound evaluator_slot before complete-item), t4 (charter release-run hook, OQ-NLW2 Option A), and t5 (skippable command preconditions and optional inputs, OQ-NLW1 Option A) all carry zero open-question holds."
depends-on:
  - tillr-non-landing-workflow-gaps.md
vantage:
  status-chip: true
---

# What a non-landing workflow still lacks — build plan

Companion execution plan for
[`tillr-non-landing-workflow-gaps.md`](./tillr-non-landing-workflow-gaps.md)
([Section 7](./tillr-non-landing-workflow-gaps.md#7-build-items-for-what-belongs-in-the-core),
[`D-NLW1`](./tillr-non-landing-workflow-gaps.md#D-NLW1)–[`D-NLW5`](./tillr-non-landing-workflow-gaps.md#D-NLW5),
[`OQ-NLW1`](./tillr-non-landing-workflow-gaps.md#OQ-NLW1),
[`OQ-NLW2`](./tillr-non-landing-workflow-gaps.md#OQ-NLW2)).

**Design stamped at:** `5997d761d7eff4858b039ea8d0cdd6a24ecdcfc4`

---

## Ground truth on `HEAD`

Verified against `HEAD` on 2026-12-02:

1. **Gap 4 — Plain-directory boundary brackets (`t1`, unheld):**
   - `Loop.snapshot` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) returns `nil, nil` immediately when `l.nonLanding` is true because `TakeBoundary` in [`tools/tillr-drain/internal/boundary/boundary.go`](../../tools/tillr-drain/internal/boundary/boundary.go) shells out to `git`.
   - Per-node `read_only` and `write_scope` checks in `settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), `settleHookGroup` ([`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go)), and `judgeCandidate` ([`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)) are skipped behind `if !l.nonLanding`.
   - `stagePlain` (`PlainDir = "work"` in [`tools/tillr-drain/drain/plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go)) stages `<lane-root>/<lane-id>/work` (where `<lane-id>` is `<item-id>` under `ItemWorktrees: true` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)) and writes `brief.md`, `session-id`, `ending_capability`, and `brace_literals` in `<lane-dir>/` (or `<lane-dir>/nodes/<run-id>/` for isolated parallel runs), while `run.ScratchDir` ([`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go)) writes per-run scratch in `<lane-dir>/scratch/<run-id>/` (with legacy `<lane-dir>/durable/<run-id>/`).
2. **Gap 1 — Digest-bound `exit.evaluator_slot` before `complete-item` (`t2`, unheld):**
   - `Plan` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) refuses `evaluatorSlot(w) != ""` when `def.Completes != "landing"` with `workflow-evaluator-requires-landing` (tested by subtest `"evaluator-refused"` of `TestHookCompletionCommandWorkflowDirectoryAndEnvironment` in [`tools/tillr-drain/drain/hook_completion_test.go`](../../tools/tillr-drain/drain/hook_completion_test.go)).
   - `evaluatorCandidate` in [`tools/tillr-drain/drain/workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go) calls `revParse(..., "HEAD")`, and `CheckJudge` / `checkEvaluator` in [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) and [`tools/tillr-item/item/evaluator.go`](../../tools/tillr-item/item/evaluator.go) require `evaluated_head` and `evaluated_tree` to be Git SHAs.
   - [`tools/tillr/examples/recorded-verdict/hook.go`](../../tools/tillr/examples/recorded-verdict/hook.go) and [`hook.sh`](../../tools/tillr/examples/recorded-verdict/hook.sh) currently stamp `actor_kind: "mechanical"` verdicts directly because non-landing workflows cannot run `evaluator_slot`.
3. **Gap 3 — Dead-run liveness (`P6`, built in `d6454051`) and charter `release-run` hook (`t4`, unheld after [`OQ-NLW2`](./tillr-non-landing-workflow-gaps.md#OQ-NLW2) Option A):**
   - Core Build Item 3 (`P6`: moving `/proc` liveness scanning into [`tools/tillr-run/run/liveness.go`](../../tools/tillr-run/run/liveness.go) so `tillr-run status` reports `interrupted` without a running drain) landed in `d6454051`, so `t4` no longer waits on `item-tillr-separable-parts-s5`.
   - `knownHooks` in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) and `checkHooks` / `hookFlags` in [`tools/tillr-drain/drain/hooks.go`](../../tools/tillr-drain/drain/hooks.go) do not yet include `release-run`, and `reapDeadAndExpired` in [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) frees reaped lanes before external leases can be released.
   - [`OQ-NLW2`](./tillr-non-landing-workflow-gaps.md#OQ-NLW2) settled on Option A under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) (designer's decision; owner may overturn), so `t4` carries `Waits on questions: none`.
4. **Gap 2 — Skippable command preconditions and optional inputs (`t5`, unheld after [`OQ-NLW1`](./tillr-non-landing-workflow-gaps.md#OQ-NLW1) Option A):**
   - `DecodeWorkflow` in [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go) restricts `when_outcome` to `"pass"`, `"fail"`, or `""`, and `settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) marks any command exit code outside `0` and `1` (including `77`) as `"fault"`.
   - [`OQ-NLW1`](./tillr-non-landing-workflow-gaps.md#OQ-NLW1) settled on Option A under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) (designer's decision; owner may overturn), so `t5` carries `Waits on questions: none`.

---

## Map and traps

- **`TestArchitecture` freezes `tools/tillr-drain/drain/` domain files ([`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go), [`D-DPD8`](./tillr-drain-package-decomposition.md#decision-ledger)).** Adding `tools/tillr-drain/drain/plain_boundary.go` fails `checkDrainFiles` (`drainAllowlist`), and `struct Loop` is capped at `159` fields and `26` mutexes. Put `PlainBoundarySpec`, `PlainBoundary`, and `TakePlainBoundary` in `tools/tillr-drain/internal/boundary/plain.go` (`// tillr-arch: layer=1 imports=drainmodel`) with `<= 10`-line forwarding functions and type aliases in [`tools/tillr-drain/drain/boundary_bridge.go`](../../tools/tillr-drain/drain/boundary_bridge.go), and wire CLI `--plain` on `tillr-drain boundary snapshot` and `tillr-drain boundary check` in [`tools/tillr-drain/boundary.go`](../../tools/tillr-drain/boundary.go).
- **Excuse both `scratch/<run-id>/` and legacy `durable/<run-id>/`, and never convict concurrent lanes.** Active runs write per-run scratch in `<lane-dir>/scratch/<run-id>/` (`run.ScratchDir`), legacy callers use `<lane-dir>/durable/<run-id>/`, and isolated parallel nodes use `<lane-dir>/nodes/<run-id>/`. In multi-lane loops (`--lanes >= 2`), active sibling directories (`spec.SiblingDirs`) are covered by their own brackets and must be excluded from this run's snapshot, while idle watched lanes (`spec.Lanes`) and `<root>` (excluding `.tillr/loop/` and SQLite store/WAL/SHM/journal files) are hashed.
- **Event contract manifest (`tools/tillr/eventcontract/contract.json`) and `just pack-sync`.** Any new event kind registered under `drain` (such as `drain.run-released` in `t4`) must be added in sorted order to [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) or `eventcontract.Mismatch("tillr-drain")` fails unit tests. Any commit touching `tools/tillr*` or `yolo-packs/tillr/` must run `just pack-sync` so mirrored pack files stay byte-identical.
- **Non-finished `complete-item` states (`D-CK4`).** In `t2`, when `complete-item` exits `0` with a checked `JudgeReceipt`, record `item.RecordJudge` and move the item in one store transaction, passing `--require-verdicts` when `lc.IsFinished(answer.State)` is true and omitting `--require-verdicts` when `complete-item` transitions to a non-finished handoff state ([`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md)).

---

## Tasks

### Task t1: Plain-directory host boundary bracket and per-node `read_only` / `write_scope` target check

Implement [`D-NLW4`](./tillr-non-landing-workflow-gaps.md#D-NLW4) ([Section 6.3](./tillr-non-landing-workflow-gaps.md#63-recommendation-takeplainboundary-around-runs-and-per-node-plain-target-checks-d-nlw4)) so plain-directory lanes get Git-free host boundary brackets and per-node target enforcement without touching `git-landing`, respecting `tools/tillr-drain` `TestArchitecture` (no new domain `.go` file in `drain/`, `<= 10`-line wrappers in `*_bridge.go`, and `struct Loop` within its field and mutex ceilings):

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/boundary/... ./drain -run 'TestPlainBoundary|TestBoundary' && just pack-sync-test`
- **Criteria:**
  - **c1:** Add pure-Go, symlink-no-follow (`os.Lstat` + `os.Readlink`), SHA-256 `PlainBoundarySpec`, `PlainBoundary`, and `TakePlainBoundary` in `tools/tillr-drain/internal/boundary/plain.go` (`// tillr-arch: layer=1 imports=drainmodel`), bridged via `<= 10`-line wrappers and type aliases in [`tools/tillr-drain/drain/boundary_bridge.go`](../../tools/tillr-drain/drain/boundary_bridge.go) and exposed on `tillr-drain boundary snapshot --plain` and `tillr-drain boundary check --plain` in [`tools/tillr-drain/boundary.go`](../../tools/tillr-drain/boundary.go), failing closed on unreadable paths or safety-bound overflow (`100,000` entries or `2 GiB` hashed) while keeping `TestArchitecture` green.
  - **c2:** Wire `Loop.snapshot` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)) when `l.nonLanding` is true to write and compare `boundary.before.json` and `boundary.after.json` in `<root>/.tillr/loop/<run-id>/` over `<root>` (excluding `.tillr/loop/`, SQLite store/WAL/SHM/journal siblings, and nested `<lane-root>`) and `<lane-root>` (watching idle `spec.Lanes` and target staging metadata `brief.md`, `session-id`, `ending_capability`, and `brace_literals`, while excusing target `<working_dir>`, `scratch/<run-id>/`, legacy `durable/<run-id>/`, `nodes/<run-id>/`, and active `spec.SiblingDirs`), stopping on mutations with `StopHostBoundaryViolation`.
  - **c3:** Snapshot `<lane>/<working_dir>` (`target_before.json`) before non-landing single nodes, parallel reader batches (`claimParallel`), and `evaluator_slot` runs; at settlement (`settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), `settleHookGroup` in [`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go), and `judgeCandidate` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)), refuse `"read_only"` target mutations with `RefusalFence` while restoring `<lane>/<working_dir>` from the pre-run snapshot, and refuse `"write"` changes outside explicit `write_scope`, common deny-list entries, or symlinks escaping `<lane>/<working_dir>` with `RefusalFence` (`boundary-scope-escape`).
  - **c4:** Add unit and loop tests in `tools/tillr-drain/internal/boundary/plain_test.go` and `tools/tillr-drain/drain/plain_boundary_test.go` covering host mutations (`<root>/definition.json` and idle sibling lanes) vs allowed writes (`SiblingDirs`, `scratch/<run-id>/`, `durable/<run-id>/`, `.tillr/loop/<run-id>/`, SQLite WAL), `"read_only"` single-node and parallel-group restoration, `write_scope` and symlink escape refusal, and fail-closed read errors; run `just format` and `just pack-sync`.

### Task t2: Digest-bound `exit.evaluator_slot` before `complete-item` on non-landing stores

Implement [`D-NLW1`](./tillr-non-landing-workflow-gaps.md#D-NLW1) ([Section 3.3](./tillr-non-landing-workflow-gaps.md#33-recommendation-digest-bound-evaluator_slot-before-complete-item-d-nlw1)) so `completes: "hook"` workflows run an independent `evaluator_slot` judge bound to `evaluated_digest` before `complete-item`, respecting `tools/tillr-drain` `TestArchitecture` (no new domain `.go` file in `drain/`, `<= 10`-line wrappers in `*_bridge.go`, and `struct Loop` within its field and mutex ceilings):

- **Seat:** build
- **After:** t1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'TestEvaluator|TestJudge' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestHookCompletion|TestWorkflowEvaluator' && just pack-sync-test`
- **Criteria:**
  - **c1:** Add `EvaluatedDigest` (`^sha256:[0-9a-f]{64}$`, mutually exclusive with Git `Head`/`Tree`) to `JudgeOptions`, `JudgeOutput`, and `verdictPayload` in [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go), [`verdict.go`](../../tools/tillr-item/item/verdict.go), and [`evaluator.go`](../../tools/tillr-item/item/evaluator.go), enforcing `checkIndependence`, `EvaluatorBinding`, `judge_classes`, `evaluated-digest` mismatch rejection, and `artifact:<node>/<name>` / `work:<rel_path>` evidence locator validation with one format-resume retry.
  - **c2:** Remove the `workflow-evaluator-requires-landing` refusal in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), compute canonical `evaluated_digest` over accepted `node_artifacts` rows (resolving `source_attempt`) and `<lane>/<working_dir>` entries in `evaluatorCandidate` ([`tools/tillr-drain/drain/workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go)), and inject `evaluated_digest` into the non-landing evaluator brief in `stageJudge` ([`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)).
  - **c3:** Settle `not-done`, `blocked`, and `defective` evaluator outcomes directly in `settleEvaluator` without invoking `complete-item`; on `pass`, write checked `<run-dir>/judge.json` without freezing criterion rows early (`D-JL5`), then in `settleHook` ([`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go)) invoke `complete-item` and, on exit `0`, record `item.RecordJudge` and move the item atomically (passing `--require-verdicts` when `lc.IsFinished(answer.State)` and preserving non-evaluator workflows unchanged).
  - **c4:** Add tests in [`tools/tillr-item/item/evaluator_test.go`](../../tools/tillr-item/item/evaluator_test.go) and [`tools/tillr-drain/drain/hook_completion_test.go`](../../tools/tillr-drain/drain/hook_completion_test.go) covering `evaluated_digest` binding, producer/judge independence, dangling `artifact:` / `work:` locator refusal, `not-done` / `blocked` / `defective` short-circuiting before `complete-item`, atomic `pass` + `complete-item` verdict recording (`exit 1` leaves criteria unfrozen), and backward compatibility with [`tools/tillr/examples/recorded-verdict/`](../../tools/tillr/examples/recorded-verdict/); run `just format` and `just pack-sync`.

### Task t4: Charter `release-run` hook before lane reclamation and retry, with `run-release-failed` hold

Implement [`D-NLW3`](./tillr-non-landing-workflow-gaps.md#D-NLW3) ([Section 5.3](./tillr-non-landing-workflow-gaps.md#53-recommendation-charter-level-release-run-hook-before-lane-reclamation-and-retry-plus-p6-d-nlw3-gated-on-oq-nlw2), [`OQ-NLW2`](./tillr-non-landing-workflow-gaps.md#OQ-NLW2) Option A; `P6` landed in `d6454051`), respecting `tools/tillr-drain` `TestArchitecture` (no new domain `.go` file in `drain/`, `<= 10`-line wrappers in `*_bridge.go`, and `struct Loop` within its field and mutex ceilings):

- **Seat:** build
- **After:** t1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition/... ./eventcontract/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./holdrules/... ./drain -run 'TestReleaseRun|TestHook|TestOrphan' && go -C tools/tillr-view test ./... -run 'TestWaiting' && just pack-sync-test`
- **Criteria:**
  - **c1:** Add optional hook `"release-run"` to `knownHooks` in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) (and document its flags and exit contract in [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md)), validate `<argv> describe` at loop startup in `checkHooks` / `hookFlags` ([`tools/tillr-drain/drain/hooks.go`](../../tools/tillr-drain/drain/hooks.go)), and register `drain.run-released` in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) with zero subprocess overhead when `"release-run"` is undeclared.
  - **c2:** Invoke `<hooks.argv> release-run` outside SQLite write transactions (bounded timeout, `TILLR_LANE_DIR` and `TILLR_SCRATCH_DIR` set) for every ended or reaped run before `reapDeadAndExpired` / `ReapDeadLoopRuns` ([`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), [`tools/tillr-drain/internal/procguard/orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go)), `restartInterruptedNode` ([`tools/tillr-drain/drain/workflow_failover.go`](../../tools/tillr-drain/drain/workflow_failover.go)), or normal settlement frees the lane, removes scratch files, or dispatches `-restart` / `-r1`, skipping duplicate calls when `drain.run-released` already exists for `<run-id>`.
  - **c3:** On non-zero exit or timeout from `release-run`, leave `<lane-dir>/scratch/<run-id>/` intact, keep the lane quarantined or withhold retry dispatch, and record `drain.item-fault` with reason `run-release-failed` (wired in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go), and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go)) so `tillr drain retry` re-runs `release-run` and releases the hold once it exits `0`.
  - **c4:** Add tests covering startup `describe` validation, `SIGKILL` orphan reap ordering (`release-run` completes before lane release and before `-restart`), idempotent recovery via `drain.run-released`, `run-release-failed` hold and `tillr drain retry` recovery, and zero extra subprocesses on `git-landing`; run `just format` and `just pack-sync`.

### Task t5: Skippable command preconditions (exit `77`), `when_outcome: "skip"`, and `"optional": true` consumer inputs

Implement [`D-NLW2`](./tillr-non-landing-workflow-gaps.md#D-NLW2) ([Section 4.3](./tillr-non-landing-workflow-gaps.md#43-recommendation-skippable-command-preconditions-when_outcome-skip-and-optional-inputs-d-nlw2-gated-on-oq-nlw1), [`OQ-NLW1`](./tillr-non-landing-workflow-gaps.md#OQ-NLW1) Option A), respecting `tools/tillr-drain` `TestArchitecture` (no new domain `.go` file in `drain/`, `<= 10`-line wrappers in `*_bridge.go`, and `struct Loop` within its field and mutex ceilings):

- **Seat:** build
- **After:** t1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./workflow/... ./drain -run 'TestWorkflow|TestCommand' && go -C tools/tillr-view test ./... -run 'TestItemNodes' && just pack-sync-test`
- **Criteria:**
  - **c1:** Extend [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go) and [`tools/tillr-drain/workflow/workflow_check.go`](../../tools/tillr-drain/workflow/workflow_check.go) with command `"skippable": true`, stage `"precondition"` (`"read_only"` registered command in `config/tillr/commands.json`, forbidden on `exit.evaluator_slot`), three-valued `when_outcome` (`"pass"`, `"fail"`, `"skip"`, or `""`), and object-form consumer `inputs` with `"optional": true` (accepted only when every feeding producer is statically skippable).
  - **c2:** Update [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) and [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go) so exit `77` on a `"skippable": true` command or stage `precondition` records `node_runs.outcome = 'skipped'` (with zero agent launch on `precondition` skip, while exit `77` without `"skippable": true` still faults), plain ordering edges pass across `'skipped'`, and stages whose incoming `when_outcome` edges are all eliminated transition immediately to `'skipped'`.
  - **c3:** Update [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go), [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go), [`tools/tillr-drain/drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go), and [`tools/tillr-view/item_nodes.go`](../../tools/tillr-view/item_nodes.go) so `"optional": true` inputs omit missing paths cleanly and render `<port>: skipped (producer <node> precondition false)` when the producer was `'skipped'`, `requires_nodes` accepts `'skipped'` only on statically skippable stages while still holding on `'failed'`, and Observatory displays `'skipped'` node outcomes distinctly.
  - **c4:** Add schema and loop tests in [`tools/tillr-drain/workflow/workflow_test.go`](../../tools/tillr-drain/workflow/workflow_test.go) and [`tools/tillr-drain/drain/command_loop_test.go`](../../tools/tillr-drain/drain/command_loop_test.go) covering `skippable` and `precondition` exit `77` vs unopted `77` fault, `A -> B -> C` skip propagation and `"optional": true` briefs, `requires_nodes` pass-on-skip vs hold-on-fail, and `evaluator_slot` rejection of `skippable`/`precondition`; run `just format` and `just pack-sync`.
