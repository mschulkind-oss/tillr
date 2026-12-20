---
title: "Non-landing workflow machinery: plain-directory boundaries, digest-bound evaluators, skippable preconditions, and release-run hooks"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: fbc3b4471d35bebe103a7ac30bb789392b5b6dca
covers:
  - tools/tillr-drain/internal/boundary/plain.go
  - tools/tillr-drain/drain/boundary_bridge.go
  - tools/tillr-drain/boundary.go
  - tools/tillr-drain/drain/loop.go
  - tools/tillr-drain/drain/workflow.go
  - tools/tillr-drain/drain/workflow_order.go
  - tools/tillr-drain/drain/workflow_evaluator.go
  - tools/tillr-drain/drain/judge.go
  - tools/tillr-drain/drain/hook_completion.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/hooks.go
  - tools/tillr-drain/drain/worktree_collect.go
  - tools/tillr-drain/drain/retries.go
  - tools/tillr-drain/drain/node_outputs.go
  - tools/tillr-drain/drain/node_brief.go
  - tools/tillr-drain/workflow/workflow.go
  - tools/tillr-drain/workflow/workflow_check.go
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-item/item/judge.go
  - tools/tillr-item/item/evaluator.go
  - tools/tillr-item/item/verdict.go
  - tools/tillr-run/run/liveness.go
  - tools/tillr/definition/README.md
  - tools/tillr/eventcontract/contract.json
tags:
  - tillr
  - drain
  - workflows
  - judge
  - boundaries
  - store
  - reference
summary: "How tillr enforces plain-directory host and per-node boundaries (TakePlainBoundary), runs digest-bound exit.evaluator_slot judges before complete-item on hook-completing stores, skips stages cleanly via command exit 77 and optional inputs, detects dead runs in standalone tillr run status, and invokes synchronous charter release-run hooks before lane reclamation or retry."
vantage:
  status-chip: true
---

# Non-landing workflow machinery: plain-directory boundaries, digest-bound evaluators, skippable preconditions, and release-run hooks

**Status:** Verified 2026-12-03 against `f4459250caf921c8e2955786fcc020d98ee36533`. All five core slices are built and verified in the tree (`t1` in `d201bd2a`, `t2` in `32fa0950`, `P6` in `d6454051`, `t4` in `235367f2`, and `t5` in `572a8d18`). Designer's decisions [`OQ-NLW1`](#OQ-NLW1), [`OQ-NLW2`](#OQ-NLW2), and [`D-NLW1`](#D-NLW1)–[`D-NLW5`](#D-NLW5) (overturnable by the owner) are recorded in [Why it's this way](#6-why-its-this-way).

Four core workflow mechanisms support stores whose charter sets `completes: "hook"` (non-landing stores running in plain-directory lanes) while keeping `git-landing` invariant (`D-CG3`):

1. **Plain-directory host boundary brackets and per-node target checks (`D-NLW4`).** `TakePlainBoundary` snapshots `<root>` and watched `<lane-root>` trees without Git, stops on host mutations with `StopHostBoundaryViolation`, restores mutated `"read_only"` targets on `RefusalFence`, and enforces `write_scope`, common deny-list entries, and symlink confinement on `"write"` stages.
2. **Digest-bound `exit.evaluator_slot` before `complete-item` (`D-NLW1`).** Hook-completing workflows run an independent `evaluator_slot` bound to a caller-computed `evaluated_digest` (`sha256:<64-hex>`) over accepted `node_artifacts` and `<lane>/<working_dir>` entries, short-circuiting `not-done`/`blocked`/`defective` before `complete-item` and recording checked `done` verdicts atomically only when `complete-item` exits `0`.
3. **Skippable command preconditions, `when_outcome: "skip"`, and optional inputs (`D-NLW2`, [`OQ-NLW1`](#OQ-NLW1)).** Registered `"command"` stages with `"skippable": true` or a stage `"precondition"` exiting `77` record `node_runs.outcome = 'skipped'` with zero agent launch, pass through plain ordering edges, omit declared `"optional": true` consumer inputs without faulting, and satisfy `requires_nodes` only when statically skippable.
4. **Shared dead-PID liveness (`P6`) and charter `release-run` hooks (`D-NLW3`, [`OQ-NLW2`](#OQ-NLW2)).** `LiveRunProcessIDs` in `tillr-run` lets standalone `tillr run status` report `interrupted` runs, and charters declaring `"release-run"` run an idempotent release hook synchronously outside SQLite transactions before lane reclamation or retry, recording `drain.run-released` on exit `0` or holding as `run-release-failed` on failure.

| Component | Lives in |
| :--- | :--- |
| Plain-directory boundary snapshots, restoration, and `write_scope` checks | [`tools/tillr-drain/internal/boundary/plain.go`](../../tools/tillr-drain/internal/boundary/plain.go) (`TakePlainBoundary`, `ComparePlain`, `SnapshotPlainDirWithBackup`, `RestorePlainDir`, `CheckPlainWriteScope`), [`tools/tillr-drain/drain/boundary_bridge.go`](../../tools/tillr-drain/drain/boundary_bridge.go), [`tools/tillr-drain/boundary.go`](../../tools/tillr-drain/boundary.go) |
| Non-landing host and per-node boundary wiring | [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) (`snapshot`), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) (`settleNodeFormat`), [`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go) (`settleHookGroup`), [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) (`judgeCandidate`), [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go) |
| Digest-bound `evaluator_slot` verdict validation | [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) (`JudgeOptions`, `JudgeOutput`, `CheckJudge`), [`tools/tillr-item/item/evaluator.go`](../../tools/tillr-item/item/evaluator.go), [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go) |
| Non-landing evaluator planning, candidate digest, and `complete-item` atomic settlement | [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), [`tools/tillr-drain/drain/workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go) (`evaluatorCandidate`), [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go) (`settleHook`) |
| Skippable preconditions, `when_outcome: "skip"`, and optional inputs | [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go) (`WorkflowPrecondition`, `Skippable`, `OptionalInputs`), [`tools/tillr-drain/workflow/workflow_check.go`](../../tools/tillr-drain/workflow/workflow_check.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`tools/tillr-drain/drain/workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go), [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go), [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) |
| Shared `/proc` dead-PID liveness (`P6`) | [`tools/tillr-run/run/liveness.go`](../../tools/tillr-run/run/liveness.go) (`LiveRunProcessIDs`), [`tools/tillr-drain/internal/procguard/orphan.go`](../../tools/tillr-drain/internal/procguard/orphan.go) |
| Charter `release-run` hook, `drain.run-released`, and `run-release-failed` hold | [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md), [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), [`tools/tillr-drain/drain/hooks.go`](../../tools/tillr-drain/drain/hooks.go) (`hookFlags`, `ensureRunReleased`, `ReleaseRunForRetry`), [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), [`tools/tillr-drain/drain/retries.go`](../../tools/tillr-drain/drain/retries.go), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) |

**Reads with:** [The core and the `git-landing` charter](../design/tillr-core-and-git-landing.md), [What tillr promises a consumer](./tillr-separable-parts.md), [The item judge and lifecycle](./tillr-judge-and-lifecycle.md), [Item graphs](./tillr-item-graphs.md), [Authority, not approval](./authority-not-approval.md), and [Consumer contract](./tillr-consumer-contract.md).

---

## 1. Plain-directory host boundary brackets and per-node target checks (`D-NLW4`)

Non-landing lanes staged by `LaneStager.stagePlain` ([`tools/tillr-drain/drain/plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go)) run in `<lane-root>/<lane>/work` with no Git worktree or base commit. Because [`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi) relies on the driver's `boundary.before`/`boundary.after` snapshot pair as its confinement boundary, `tools/tillr-drain` enforces a pure-Go, Git-free filesystem boundary around every non-landing run.

### Host boundary snapshots (`TakePlainBoundary`)

In [`tools/tillr-drain/internal/boundary/plain.go`](../../tools/tillr-drain/internal/boundary/plain.go) (Layer-1 package bridged via `<= 10`-line forwarding wrappers in [`tools/tillr-drain/drain/boundary_bridge.go`](../../tools/tillr-drain/drain/boundary_bridge.go) and exposed on the CLI as `tillr-drain boundary snapshot --plain` and `tillr-drain boundary check --plain` in [`tools/tillr-drain/boundary.go`](../../tools/tillr-drain/boundary.go)):

- **Symlink-no-follow SHA-256 walk:** `TakePlainBoundary` walks watched trees with `os.Lstat` without following symlinks. Symlinks record `kind: "symlink"` and their `os.Readlink` target; regular files record `kind: "regular"`, permission mode bits, byte size, and SHA-256 hex digest; directories record `kind: "dir"` and mode bits; FIFOs, sockets, and devices record `kind: "special"`.
- **Fail-closed safety bounds:** Unreadable paths or walks exceeding the configured entry or byte budget (default `100,000` entries or `2 GiB` hashed) return an explicit error rather than an empty snapshot.
- **Watched trees in `Loop.snapshot` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)):**
  1. `<root>` recursively, excluding `<root>/.tillr/loop/`, the store SQLite file plus `-wal`, `-shm`, and `-journal` siblings, and `<lane-root>` when nested inside `<root>`. Any mutation to `<root>/definition.json`, `<root>/config/`, hook scripts, or consumer files under `<root>` produces a path violation and stops the loop with `StopHostBoundaryViolation`.
  2. `<lane-root>`: top-level entries plus recursive walks of idle watched lanes (`spec.Lanes`), excluding active sibling directories (`spec.SiblingDirs`) and the target lane's active working and scratch directories (`<working_dir>`, `scratch/<run-id>/`, legacy `durable/<run-id>/`, and `nodes/<run-id>/`), while still watching target staging metadata (`brief.md`, `session-id`, `ending_capability`, `brace_literals`).
- **Artifacts:** `boundary.before.json` and `boundary.after.json` are written under `<root>/.tillr/loop/<run-id>/` on plain-directory runs just as on Git lanes.

### Per-node `"read_only"` restoration and `"write"` scope checks

- Before launching a non-landing single node, parallel reader batch (`claimParallel`), or `evaluator_slot` run, the drain snapshots `<lane>/<working_dir>` (`SnapshotPlainDirWithBackup` / `target_before.json`).
- At settlement (`settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), `settleHookGroup` in [`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go), and `judgeCandidate` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)):
  - `"read_only"` nodes or parallel reader groups that mutate `<lane>/<working_dir>` are refused with `RefusalFence` (or `ReasonJudgeUnreadable` for an evaluator) and `<lane>/<working_dir>` is restored from the pre-run backup via `RestorePlainDir`.
  - `"write"` nodes are checked by `CheckPlainWriteScope` against explicit `write_scope` prefixes, the common deny-list (`config/tillr/deny-list.json`), and symlink-escape resolution (`checkPlainSymlinkEscapes`), refusing escapes with `RefusalFence` (`boundary-scope-escape`).

---

## 2. Digest-bound `exit.evaluator_slot` before `complete-item` (`D-NLW1`)

`Plan` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) permits `exit.evaluator_slot` on charters with `completes: "hook"` under the same static `validateEvaluator` invariants as Git-landing stores (`access: "read_only"`, listed in `requires_nodes`, topologically after every `"write"` stage, non-empty `judge_classes` excluding `owner-only`, at most one per graph).

### Caller-computed `evaluated_digest` and locator validation

- **`evaluatorCandidate` ([`tools/tillr-drain/drain/workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go)):** On non-landing stores, computes `c.EvaluatedDigest` (`sha256:<64-hex>`) from canonical newline-delimited UTF-8 records over:
  1. every accepted `node_artifacts` row for `(item_id, attempt)` (resolving `node_reused` `source_attempt`), sorted by `(node_id, name)`: `artifact\t<node_id>\t<name>\t<type>\t<sha256>\n`; and
  2. every regular file and symlink under `<lane>/<working_dir>`, sorted by slash-normalized relative path: `work\t<rel_path>\t<mode>\t<sha256-or-link-target>\n`.
- **`CheckJudge` and `checkEvaluator` ([`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go), [`evaluator.go`](../../tools/tillr-item/item/evaluator.go), [`verdict.go`](../../tools/tillr-item/item/verdict.go)):**
  - `EvaluatedDigest` is mutually exclusive with Git `Head` / `Tree` (`evaluated_head` and `evaluated_tree` must be empty when `evaluated_digest` is used, and `evaluated_digest` must be empty on Git candidates). Mismatches reject with `evaluated-digest`.
  - Enforces producer/judge independence (`checkIndependence` across all upstream `Producers`), `EvaluatorBinding`, `judge_classes`, and criterion text hashes.
  - Validates that `artifact:<node>/<name>` evidence locators name an accepted `node_artifacts` row of the attempt and `work:<rel_path>` locators name an existing entry in the `<lane>/<working_dir>` manifest, refusing dangling local locators (`verdict-evidence`) and resuming the evaluator once for form errors.

### Settlement order before `complete-item`

```text
[producer stage(s)] ──► [optional consumer citation-check command] ──► [evaluator_slot, read-only]
                                                                                │ writes eval.output
                                  ┌─────────────────────────────────────────────┴────────────────────┐
                            outcome "fail"                                                     outcome "pass"
                     (complete-item is NOT called)                                        (checked judge.json saved)
               • not-done  → RefusalVerifyNotDone returns findings to producer                       │
               • blocked   → item moves to blocked on named waiter                                   ▼
               • defective → verdict recorded, item closed                                    complete-item hook
                                                                                              exits 0: record JudgeReceipt
                                                                                              done verdicts + move state
```

- `not-done`, `blocked`, and `defective` outcomes settle directly in `settleEvaluator` without calling `complete-item`.
- On `pass`, `judgeCandidate` saves the checked `JudgeReceipt` (`<run-dir>/judge.json`) without freezing criterion verdicts yet (`D-JL5`).
- At workflow exit, `settleHook` ([`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go)) invokes `complete-item` (`--item`, `--run`, `--store`, `--root`, `--artifact-dir`). When `complete-item` exits `0` naming `{state, reason, resolves_via}` and a checked `JudgeReceipt` exists for the attempt's `evaluator_slot`, the drain records `item.RecordJudge` and moves the item to `answer.State` in one atomic store write (passing `--require-verdicts` when `lc.IsFinished(answer.State)` is true). Structured declines (`{"complete": false, ...}`) and faults leave criteria unfrozen; workflows without `evaluator_slot` continue to record verdicts inside `complete-item`.

---

## 3. Skippable command preconditions, `when_outcome: "skip"`, and optional inputs (`D-NLW2`, [`OQ-NLW1`](#OQ-NLW1))

Static workflows in [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go) and [`workflow_check.go`](../../tools/tillr-drain/workflow/workflow_check.go) support clean precondition skips without an edge expression language (`D-IG9`):

- **Command exit `77` and `WorkflowPrecondition`:**
  - A `"command"` stage with `"skippable": true` treats exit `77` as `node_runs.outcome = 'skipped'` (exit `0` = `'passed'`, exit `1` = `'failed'` / `'handled-fail'`, any other exit = `'fault'`). Without `"skippable": true`, exit `77` remains a `'fault'`.
  - Any non-evaluator stage may declare `"precondition": {"command_ref": "<name>", "flags": {...}}` naming a `"read_only"` command in `config/tillr/commands.json`. Before claiming the stage's seat or backend, the drain executes that command (with run ID suffix `-pre`): exit `0` proceeds to launch the stage; exit `77` records `node_runs.outcome = 'skipped'` directly with zero agent launch; exit `1` or other marks `'failed'` / `'fault'`.
- **Three-value `when_outcome` and join propagation ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`workflow_order.go`](../../tools/tillr-drain/drain/workflow_order.go)):**
  - `when_outcome` accepts `"pass"`, `"fail"`, `"skip"`, or `""`. Plain ordering edges (`when_outcome: ""`) are satisfied once `from_node` is `'passed'` or `'skipped'`.
  - A stage whose incoming conditional edges are all permanently eliminated transitions immediately to `'skipped'`, unblocking downstream plain ordering joins.
- **Object-form `"optional": true` consumer inputs ([`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go), [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)):**
  - Stage `inputs` accept `{"type": "<kind>", "optional": true}` when every feeding producer can be `'skipped'`. If the producer ended `'passed'`, the artifact is still required and SHA-256 verified; if the producer ended `'skipped'`, `nodeInputPaths` omits the path without `node-input-missing` and `workflowNodeBrief` renders `<port>: skipped (producer <node> precondition false)`.
- **`WorkflowExit.requires_nodes`:** Accepts `'skipped'` only for statically skippable non-evaluator stages; if the precondition was `0` and the stage ran and failed, workflow exit holds the item (`node-failed`).

---

## 4. Shared dead-PID liveness (`P6`) and charter `release-run` hooks (`D-NLW3`, [`OQ-NLW2`](#OQ-NLW2))

### Shared `/proc` dead-PID liveness (`P6`)

[`tools/tillr-run/run/liveness.go`](../../tools/tillr-run/run/liveness.go) exports `LiveRunProcessIDs`, shared by standalone `tillr run status` (reporting `interrupted` when a leased run's PID is gone with no `run.finish` event) and `tools/tillr-drain/internal/procguard/orphan.go` (`ReapDeadLoopRuns`).

### Charter `release-run` hook

Charters may declare optional `"release-run"` in `definition.Hooks` ([`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md)); charters that omit it (including `git-landing`) incur zero subprocess calls:

- **Startup validation (`hookFlags` / `checkHooks` in [`tools/tillr-drain/drain/hooks.go`](../../tools/tillr-drain/drain/hooks.go)):** Verified via `<argv> describe` with flags `--item`, `--run`, `--node`, `--lane`, `--end-cause`, `--store`, `--root`.
- **Synchronous invocation before reclamation or retry (`ensureRunReleased`, [`worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), [`retries.go`](../../tools/tillr-drain/drain/retries.go)):** Invoked outside SQLite write transactions with a `30s` default timeout (`defaultReleaseRunTimeout`) and `TILLR_LANE_DIR` / `TILLR_SCRATCH_DIR` set, for every ended or reaped run *before* freeing the lane lease, deleting `<lane-dir>/scratch/<run-id>/`, or launching `-restart` / `-r1`.
- **Durability and `C4` hold:**
  - Exit `0` appends `drain.run-released` (registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json)), which prevents duplicate hook calls on loop recovery.
  - Any non-zero exit or timeout withholds `drain.run-released`, preserves `<lane-dir>/scratch/<run-id>/`, keeps the lane quarantined / blocks retry dispatch, and records `drain.item-fault` with reason `run-release-failed` ([`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)). Running `tillr drain retry` invokes `ReleaseRunForRetry` to re-run `release-run` and clear the hold once it exits `0`.

---

## 5. Core vs. consumer boundary and verification tests

### What remains in the consumer's own programs

- **Domain citation checks and outcome mapping:** Registered deterministic `command` stages before `evaluator_slot` verify citations against external corpora, the evaluator prompt encodes domain reasoning rubrics, and `complete-item` maps judged outcomes to charter finished states.
- **Domain precondition predicates:** Implemented as registered shell-free `"command"` entries in `config/tillr/commands.json` exiting `0` (run) or `77` (skip).
- **External lease protocols and OS-level lifetimes:** Lease acquisition/tracking keyed by `TILLR_RUN_ID`, idempotent release inside `release-run`, kernel-bound local locks (`flock(2)`), and remote lease TTLs for host loss.
- **Preventive host/network sandboxing:** Linux namespaces, containers, read-only bind mounts, and protection of host paths outside `<root>` and `<lane-root>`.

### Verification tests

- **Plain-directory boundaries (`D-NLW4`):** [`tools/tillr-drain/internal/boundary/plain_test.go`](../../tools/tillr-drain/internal/boundary/plain_test.go), [`tools/tillr-drain/drain/plain_boundary_test.go`](../../tools/tillr-drain/drain/plain_boundary_test.go), and [`tools/tillr-drain/boundary_plain_test.go`](../../tools/tillr-drain/boundary_plain_test.go).
- **Digest-bound `evaluator_slot` (`D-NLW1`):** [`tools/tillr-item/item/evaluator_test.go`](../../tools/tillr-item/item/evaluator_test.go) and [`tools/tillr-drain/drain/hook_completion_test.go`](../../tools/tillr-drain/drain/hook_completion_test.go).
- **Skippable preconditions and optional inputs (`D-NLW2`, [`OQ-NLW1`](#OQ-NLW1)):** [`tools/tillr-drain/workflow/workflow_test.go`](../../tools/tillr-drain/workflow/workflow_test.go), [`tools/tillr-drain/drain/command_loop_test.go`](../../tools/tillr-drain/drain/command_loop_test.go), and [`tools/tillr-view/item_nodes_test.go`](../../tools/tillr-view/item_nodes_test.go).
- **Shared `/proc` liveness (`P6`) and `release-run` (`D-NLW3`, [`OQ-NLW2`](#OQ-NLW2)):** [`tools/tillr-run/run/liveness_test.go`](../../tools/tillr-run/run/liveness_test.go), [`tools/tillr-run/status_interrupted_test.go`](../../tools/tillr-run/status_interrupted_test.go), [`tools/tillr-drain/drain/release_run_test.go`](../../tools/tillr-drain/drain/release_run_test.go), [`tools/tillr/definition/definition_test.go`](../../tools/tillr/definition/definition_test.go), and [`tools/tillr-view/waiting_fault_test.go`](../../tools/tillr-view/waiting_fault_test.go).

---

## 6. Why it's this way

These mechanisms implement the core-vs-charter split within five inherited owner rulings: the core-and-charter decision rule and `D-CG3` ([core and `git-landing` §1](../design/tillr-core-and-git-landing.md#1-the-direction-in-the-owners-words)), the workflow judge rulebook and producer/judge independence ([`OQ-PR17`](../tillr/decision-provenance-review.md#decision-ledger), [authority, not approval](./authority-not-approval.md#a-judge-never-judges-its-own-work)), finite cycle-free item graphs without edge expression languages or graph undo nodes ([`OQ-PR3`](../tillr/decision-provenance-review.md#OQ-PR3), [item graphs](./tillr-item-graphs.md#why-its-this-way)), outside-effect reconciliation before retry (`C4` in [core and `git-landing` §6](../design/tillr-core-and-git-landing.md#6-what-this-changes-in-what-was-said-before)), and provenance rules ([`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PR22`](../tillr/decision-provenance-review.md#decision-ledger)).

Every row below is a **designer's decision** (written in response to the 2026-11-25 filed consumer request; [`OQ-NLW1`](#OQ-NLW1) and [`OQ-NLW2`](#OQ-NLW2) were pruned on 2026-12-02 under the [open-question gate](./operating-rulings.md#22a-open-question-gate-for-design-documents)) that the owner may overturn:

| ID | Decision | Landed in |
| :--- | :--- | :--- |
| <a id="OQ-NLW1"></a>[`OQ-NLW1`](#OQ-NLW1) | **Designer's decision (2026-12-02, pruned under open-question gate; overturnable by owner):** Add a finite `"skip"` outcome to static graphs (`skippable: true` / precondition command exit `77`, `when_outcome: "skip"`, and `"optional": true` inputs) with zero edge expression language (Option A). | `572a8d18` |
| <a id="OQ-NLW2"></a>[`OQ-NLW2`](#OQ-NLW2) | **Designer's decision (2026-12-02, pruned under open-question gate; overturnable by owner):** Add an optional idempotent `release-run` hook to `definition.Hooks` (outside workflow JSON), called by `tillr-drain` before freeing a lane or launching a retry, holding as `run-release-failed` on non-zero exit (Option A). | `235367f2` |
| <a id="D-NLW1"></a>`D-NLW1` | **Designer's decision (2026-11-26; overturnable by owner):** Lift `workflow-evaluator-requires-landing`; bind non-landing `exit.evaluator_slot` verdicts to caller-computed `evaluated_digest`, validate `artifact:`/`work:` locators, settle `not-done`/`blocked`/`defective` before `complete-item`, and record checked `done` verdicts atomically only when `complete-item` exits `0` (`D-JL5`). | `32fa0950` |
| <a id="D-NLW2"></a>`D-NLW2` | **Designer's decision (2026-11-26; overturnable by owner):** Implement [`OQ-NLW1`](#OQ-NLW1) Option A with registered `"command"` preconditions exiting `77`, `'skipped'` pass-through on plain ordering edges, `"optional": true` inputs, and `requires_nodes` accepting `'skipped'` only on statically skippable non-evaluator stages. | `572a8d18` |
| <a id="D-NLW3"></a>`D-NLW3` | **Designer's decision (2026-11-26; overturnable by owner):** Implement [`OQ-NLW2`](#OQ-NLW2) Option A with charter `release-run` gated by `drain.run-released` and `run-release-failed` hold (`C4`), alongside shared `LiveRunProcessIDs` in `tools/tillr-run/run/liveness.go` (`P6`). | `d6454051`, `235367f2` |
| <a id="D-NLW4"></a>`D-NLW4` | **Designer's decision (2026-11-26; overturnable by owner):** Implement pure-Go, symlink-no-follow, SHA-256 `TakePlainBoundary` in `tools/tillr-drain/internal/boundary/plain.go` failing closed on read/bound errors, wired into `Loop.snapshot` and per-node `"read_only"` / `write_scope` settlement. | `d201bd2a` |
| <a id="D-NLW5"></a>`D-NLW5` | **Designer's decision (2026-11-26; overturnable by owner):** Sequence the five core slices (`t1`, `t2`, `P6`, `t4`, `t5`) while keeping `git-landing` invariant under `D-CG3`. | `d201bd2a`, `32fa0950`, `d6454051`, `235367f2`, `572a8d18` |
