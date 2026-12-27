---
title: "The item graph is the whole path, and one pure function decides what comes next - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-27
planning-actions: none
depends-on:
  - tillr-graph-is-the-path.md
  - tillr-storage-plan.md
  - tillr-early-design-landing-plan.md
summary: "Surveyed at commit 05286fd8 (and updated against HEAD 694bbe91 on 2026-12-16 and 84588d11 on 2026-12-22): ahead-of-migration Slices 1–5 of Section 13 (running-agent limit, item-owned worktrees, worktree bounds, Observatory Running work view, per-writer checkouts and join), Section 12 drain-rule precursors, tools/tillr/graphstore (tillr-storage-plan.md t3), docs/reference/tillr-landing-call.md (CURRENT), Step 1 single-worker@v1 defaulting (c69d73dc, 0bef1e71), Step 2 stated node endings and exception logging separation (40f12974; gp2 retired from active dispatch under D-GP22), Step 3 pure graphpolicy Evaluate and graphstore wiring (c4ebdc36, 030e5144, f5ac7b37; gp3 retired from active dispatch under D-GP23), Step 4 take-in, gate run, and land attempt graph nodes (9804d710, 030e5144; gp4 retired from active dispatch under D-GP24), Step 7 gate-refusal row-9 graph recording and D-GP18 TrunkMoved take-in splicing (1ad5d6a0; gp7 retired from active dispatch under D-GP25), open policy-declared seats and rung refusal, and legacy fixer red-trunk brief notices are on HEAD. The plan covers all graph-migration work in 44 single-commit tasks: gp0a–gp0b (D-GP18 undeclared-at-tip gate refusal handling), gp1–gp8 (with gp2, gp3, gp4, and gp7 retired via Cancelled by ruling under D-GP22, D-GP23, D-GP24, and D-GP25), gp9 + gp9a–gp9j (Section 13 Migration Step 9 split into policy rows 16–19, the fog-node dispatcher cutover in gp9g, gp9h, gp9i, gp9a, and gp9j under D-GP32, and per-subsystem legacy deletions in gp9b–gp9f), gp10–gp11, gp12a–gp12f (Section 13 Migration Step 12 split into graphstore queue-graph/trunk facts, drain full-proof scheduling, mechanic filing for a red proof (D-GP27), waiting rule on trunk facts + red-cap deletion (D-GP31), tillr-view trunk panel, and owner-release CLI + graphstore red-trunk worker brief notices), gp13–gp15, gp15b (Observatory queue page inter-item edges), gp17, and gp18–gp26 (policy rows 14–15 cross-item/tooling objections, Section 5.6 foreign definition policy hooks and purity checks, Section 6 nearest-to-done ready-node-kind scheduling and open-seat/rung-free enforcement, Section 7 repeated identical item-node exception defect filing, Section 3.5/D-IG6 when_outcome fog removal, policy row 20 ending replacement requests, policy row 28 KindJoin conflict routing and splice retirement, Section 5.7/D-DS10 tillr-drain plan face cutover, and Section 12.1/D-IG4 workflow depth/size cap removal), and gp27 (move the dst-invariants gate check to the heavy tier, which gp19's landing waits on); Step 16 is owned by tillr-storage-plan.md (t5–t7) and pre-graph early design landing by tillr-early-design-landing-plan.md (el1–el6)."
---

# The item graph is the whole path, and one pure function decides what comes next - implementation plan

**Design:** [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md)
**Design stamped at:** `d8e1566830588deb8814b688668221ccbd3714ff`
**Tree surveyed at:** `05286fd8` (2026-12-03)

In [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md), [`OQ-GP1`](./tillr-graph-is-the-path.md#OQ-GP1), [`OQ-GP3`](./tillr-graph-is-the-path.md#OQ-GP3) through [`OQ-GP7`](./tillr-graph-is-the-path.md#OQ-GP7), [`R-GP1`](./tillr-graph-is-the-path.md#R-GP1), and [`R-GP2`](./tillr-graph-is-the-path.md#R-GP2) are **owner rulings** (with [`OQ-GP2`](./tillr-graph-is-the-path.md#OQ-GP2) closed as superseded by [`tillr-storage.md`](./tillr-storage.md)). [`OQ-GP8`](./tillr-graph-is-the-path.md#OQ-GP8) was closed on 2026-12-20 as a designer's decision; its build (`D-HRA1`–`D-HRA3`) is owned by [`heavy-red-attribution-and-fixer-dedup.md`](./heavy-red-attribution-and-fixer-dedup.md), so no task here carries it. [`D-GP1`](./tillr-graph-is-the-path.md#decision-ledger) through [`D-GP25`](./tillr-graph-is-the-path.md#D-GP25) and [`D-GP27`](./tillr-graph-is-the-path.md#D-GP27) through [`D-GP32`](./tillr-graph-is-the-path.md#D-GP32), together with the task cuts, package boundaries, and internal interfaces in this plan, are **designer engineering decisions**, which the owner may overturn.

## Ground truth on HEAD (`05286fd8`)

- **Ahead-of-migration Slices 1–5 ([Section 13](./tillr-graph-is-the-path.md#13-migration-order)) are built:**
  - Slice 1: running-agent limit (`D-VO6`, `--max-agents`, [`tools/tillr-drain/drain/running_agents_test.go`](../../tools/tillr-drain/drain/running_agents_test.go), [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go)).
  - Slice 2: item-owned worktrees and branch pins (`D-VO5`, [`R-GP2`](./tillr-graph-is-the-path.md#R-GP2)).
  - Slice 3: idle item worktree count and disk bounds (`D-VO10`).
  - Slice 4: Observatory Running work view and node-level execution records (`D-VO3`, `D-VO16`, [`tools/tillr-view/`](../../tools/tillr-view/)).
  - Slice 5: per-node writer checkouts (`refs/tillr/item-nodes/<item-id>/<node-key>`), optional `WorkflowPiece.After` DAG ordering, idempotent `FencePaths` `just pack-sync` companion derivation, in-process `kind: "join"` merges, and `<join-id>-reconcile` splicing ([`D-GP16`](./tillr-graph-is-the-path.md#D-GP16), [`D-GP17`](./tillr-graph-is-the-path.md#D-GP17), [`D-GP19`](./tillr-graph-is-the-path.md#D-GP19), [`D-GP20`](./tillr-graph-is-the-path.md#D-GP20)).
- **Section 12 drain-rule precursors are built:** `pass-inherited` / scoped `trunk-already-red` reasons ([`OQ-GP7`](./tillr-graph-is-the-path.md#OQ-GP7)), without a red-trunk pause on ordinary dispatch or landing, `repeatedEnding` comparison ([`D-GP11`](./tillr-graph-is-the-path.md#decision-ledger)), and gate refusal return to the producing session (R4).
- **`tools/tillr/graphstore` is built ([`tillr-storage-plan.md`](./tillr-storage-plan.md) Task `t3`):** [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) implements the narrow Section 6 `Store` interface, pure [Section 4.3](./tillr-graph-is-the-path.md#43-what-the-store-refuses) fog-of-war refusal checks, SQLite storage over `tools/tillr/store`, and the `storetest` conformance suite ready for Step 3 cutover.
- **Landing call is built and graduated:** [`tillr-landing-call.md`](../reference/tillr-landing-call.md) is at `stage: CURRENT`.
- **Additional precursors verified on HEAD (`694bbe91`, 2026-12-16; updated at `84588d11`, 2026-12-22):** Step 1 `single-worker@v1` ordinary-item defaulting (`c69d73dc`, `0bef1e71`), Step 2 stated node endings and exception logging separation (`40f12974`, retired from active dispatch under [`D-GP22`](./tillr-graph-is-the-path.md#D-GP22): structured adapter records in [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go), closed cause validation and exception separation in [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go) and [`tools/tillr-drain/internal/statedending/exceptions.go`](../../tools/tillr-drain/internal/statedending/exceptions.go), `CheckEnd` objection checks in [`tools/tillr/graphstore/fog.go`](../../tools/tillr/graphstore/fog.go), and drain coverage in [`tools/tillr-drain/drain/stated_ending_test.go`](../../tools/tillr-drain/drain/stated_ending_test.go) and [`tools/tillr-drain/drain/exception_record_test.go`](../../tools/tillr-drain/drain/exception_record_test.go)), Step 3 pure `graphpolicy` `Evaluate` and checked `graphstore` wiring (`c4ebdc36`, with fuzz coverage in `030e5144` and `f5ac7b37`, retired from active dispatch under [`D-GP23`](./tillr-graph-is-the-path.md#D-GP23): [`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go), [`tools/tillr-drain/internal/graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go), `recordGraphEnding` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), and tests in [`tools/tillr/graphstore/fog_test.go`](../../tools/tillr/graphstore/fog_test.go), [`tools/tillr-drain/internal/graphpolicy/policy_test.go`](../../tools/tillr-drain/internal/graphpolicy/policy_test.go), [`tools/tillr-drain/internal/graphpolicy/fuzz_test.go`](../../tools/tillr-drain/internal/graphpolicy/fuzz_test.go), and [`tools/tillr-drain/drain/policy_integration_test.go`](../../tools/tillr-drain/drain/policy_integration_test.go)), Step 4 `take-in`, `gate run`, and `land attempt` graph nodes (`9804d710`, with same-call applied-graph take-in scheduling in `030e5144`, retired from active dispatch under [`D-GP24`](./tillr-graph-is-the-path.md#D-GP24): `Facts.TrunkMoved`, `needsTakeIn`, `scheduleTakeIns`, and rows 4/8 in [`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go), `Execution` and `Writer.Execute` in [`tools/tillr-drain/internal/graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go), and `TestTakeIn*` / `TestTakeInGateLandNodes` in [`tools/tillr-drain/internal/graphpolicy/policy_test.go`](../../tools/tillr-drain/internal/graphpolicy/policy_test.go) and [`tools/tillr-drain/drain/policy_integration_test.go`](../../tools/tillr-drain/drain/policy_integration_test.go)), Step 7 gate-refusal row-9 graph recording and `D-GP18` `TrunkMoved` `take-in` splicing (`1ad5d6a0`, retired from active dispatch under [`D-GP25`](./tillr-graph-is-the-path.md#D-GP25): `Candidate.TrunkMoved` in [`tools/tillr-drain/internal/judgesettle/candidate.go`](../../tools/tillr-drain/internal/judgesettle/candidate.go), `Loop.handleUndeclaredAtTipGateRefusal` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go), `Loop.refuse` calling `Writer.RecordGateRefusal` in [`tools/tillr-drain/drain/refusal.go`](../../tools/tillr-drain/drain/refusal.go), `Writer.RecordGateRefusal` in [`tools/tillr-drain/internal/graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go), rule rows 5, 6, and 9 plus `scheduleTakeIns` (`R8`) in [`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go), and tests in [`tools/tillr-drain/drain/gate_refusal_row9_test.go`](../../tools/tillr-drain/drain/gate_refusal_row9_test.go) and [`tools/tillr-drain/internal/graphpolicy/refusal_return_test.go`](../../tools/tillr-drain/internal/graphpolicy/refusal_return_test.go)), open policy-declared seats (`Policy.Seats` / `SeatCatalog` in [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go) and [`tools/tillr-drain/internal/policy/seat_catalog.go`](../../tools/tillr-drain/internal/policy/seat_catalog.go), [`config/tillr/seats.json`](../../config/tillr/seats.json)), tiering-rung refusal (`CheckEscalate` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go)), and legacy open-fixer red-trunk brief notices (`OpenTrunkRedNotice` in [`tools/tillr-drain/internal/trunkland/trunk.go`](../../tools/tillr-drain/internal/trunkland/trunk.go) wired in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) are landed on trunk.
- **Owned by sibling companion plans (not duplicated here):**
  - **Section 13 Step 16** (storage backend swap S3/S4 behind `graphstore`) is owned by [`tillr-storage-plan.md`](./tillr-storage-plan.md) (`t5`–`t7`, waiting on [`tillr-storage.md#OQ-TS1`](./tillr-storage.md#OQ-TS1) and [`tillr-storage.md#OQ-TS3`](./tillr-storage.md#OQ-TS3)).
  - **Pre-graph early design landing** (`document_paths`, `landings.kind`, `internal/earlycut`, conflict-design on the item branch, and pre-graph owner-question cuts) is owned by [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md) (`el1`–`el6`). Tasks `gp14` and `gp17` in this plan wire `cut` and `owner question` as graph nodes and policy-function rules (rows 13, 23–27) atop `internal/earlycut`.

## Standing architecture and mirror rules

- **Drain architecture (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Every task touching `tools/tillr-drain` must run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before finishing. `drainAllowlist` freezes non-test domain `.go` files in `tools/tillr-drain/drain/` - place new domain packages under `tools/tillr-drain/internal/<pkg>/` with a valid `// tillr-arch: layer=<N> imports=<csv>` `doc.go`, keep `*_bridge.go` / `*_aliases.go` wrappers to at most 10 lines, and respect `struct Loop` ceilings (`maxLoopFields = 148`, `maxLoopMutexes = 22`).
- **Formatting and pack mirror:** For every task touching `tools/tillr*` or `config/tillr/workflows/`, stage new files first, run `just format`, then run `just pack-sync` and include `yolo-packs/tillr/files/local/share/tillr/` in the same commit.
- **No subprocess `uvx` under `go test`:** Any test touching sync or question state injects a stub `QuestionsCmd` or `vantage.ParseIndex`.

## Tasks

### Task gp0a: Handle gate refusals where all failing checks are undeclared at the trunk tip

Implement the first slice of [`D-GP18`](./tillr-graph-is-the-path.md#D-GP18) in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) and gate-refusal handling: when a gate run ends refused and every failing check is no longer declared in `tools/gate/checks/` at the trunk tip commit (read from the tip commit without a checkout, keeping ordinary refusals when tip equals base, the declaration directory cannot be read at tip, or a failing id cannot be matched to a declaration), lead the refusal with the cause message naming the removed check, tip, and base, rebase the lane onto the tip via `moveLaneOntoTip` (staying on base and noting a rebase conflict if one occurs), attach the check output below, and file no fixer. Add a test beside `TestAGateFailureRedOnlyOnAnOldBaseFilesNoFixer` in [`tools/tillr-drain/drain/trunk_ext_test.go`](../../tools/tillr-drain/drain/trunk_ext_test.go). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestAGateFailureRedOnlyOnAnOldBaseFilesNoFixer|TestGateRefusalCheckRemovedAtTip'`
- **Criteria:**
  - **c1:** When every failing check of a gate refusal is absent from `tools/gate/checks/` on the trunk tip commit (and tip differs from base with a readable tip declaration directory), the refusal leads with the exact `D-GP18` cause sentence naming the check, tip, and base, appends the check output as evidence, and files no trunk fixer and no hold.
  - **c2:** The loop rebases the lane onto the trunk tip via `moveLaneOntoTip` and appends the tip-rebase continuation sentence (or leaves the lane on its base and notes the conflict when `moveLaneOntoTip` conflicts).
  - **c3:** Doubt (tip equal to base, unreadable tip check directory, or unmatched failing id) keeps the ordinary refusal; `TestAGateFailureRedOnlyOnAnOldBaseFilesNoFixer`, the new test in `tools/tillr-drain/drain/trunk_ext_test.go`, `TestArchitecture`, and `just pack-sync` pass.

### Task gp0b: Handle mixed gate refusals with both undeclared-at-tip and still-declared checks

Implement the second slice of [`D-GP18`](./tillr-graph-is-the-path.md#D-GP18) in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) and gate-refusal handling: when a gate refusal has both failing checks no longer declared at the trunk tip and failing checks still declared at the tip, separate the two groups in the refusal message (naming those the trunk no longer has apart from those "still declared at the trunk tip and this change's to fix"), rebase onto the tip via `moveLaneOntoTip`, and file no fixer for checks absent at the tip. Add a mixed-case test in [`tools/tillr-drain/drain/trunk_ext_test.go`](../../tools/tillr-drain/drain/trunk_ext_test.go). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp0a
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestGateRefusalCheckRemovedAtTip|TestGateRefusalMixedTipChecks'`
- **Criteria:**
  - **c1:** A gate refusal with both undeclared-at-tip and still-declared-at-tip failing checks names the two groups apart in the refusal text, labeling the still-declared checks as "still declared at the trunk tip and this change's to fix".
  - **c2:** No fixer is filed for the undeclared-at-tip checks, `moveLaneOntoTip` advances the lane onto the tip when clean, and the mixed-case test in `tools/tillr-drain/drain/trunk_ext_test.go`, `TestArchitecture`, and `just pack-sync` pass.

### Task gp1: Run every item on the graph executor via one-node template and delete the single-run path

Execute [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 1 (designer scope clarification answering `conflict-run-item-tillr-graph-is-the-path-gp1-a1-n1`, 2026-12-16; the owner may overturn it - the heading stays unchanged to preserve the item's `body_ref` anchor):
- **Scope of Step 1's single-run deletion:** track [`config/tillr/charters/git-lean/workflows/single-worker@v1.json`](../../config/tillr/charters/git-lean/workflows/single-worker@v1.json) (a one-node `work` agent workflow template), default every ordinary item without an explicit workflow (as well as generated repairs and rebase requests, split parts, comment items, and explicit `single-worker@v1` selections) to `single-worker@v1` via `LoadSingleWorkerWorkflow` ([`tools/tillr-drain/internal/flowgraph/workflow_defaults.go`](../../tools/tillr-drain/internal/flowgraph/workflow_defaults.go), bridged by `loadSingleWorkerWorkflow` in [`tools/tillr-drain/drain/flowgraph_bridge.go`](../../tools/tillr-drain/drain/flowgraph_bridge.go)) and `loadDefaultWorkflow` / `selectWorkflow` / `selectWorkflowFromStored` ([`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)), and delete the implicit `Decision.Workflow == nil` single-worker admission path and plain-run `decision.Workflow == nil` unformatted-file continuation branch in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) ([Section 12.5](./tillr-graph-is-the-path.md#125-what-is-reused)).
- **Explicitly kept intact (do NOT delete in `gp1`):**
  - `loadSingleWorkerWorkflow` / `LoadSingleWorkerWorkflow` (`drain/flowgraph_bridge.go`, `internal/flowgraph/workflow_defaults.go`, called from `drain/workflow_defaults.go`) and `allowsSingleWorkerNoChange` (`drain/stage.go`) - these are the `single-worker@v1` graph-executor path itself, not the legacy single-run path.
  - Legacy gate-refusal dispatch and non-workflow return compatibility (`gateBuildReturn`, `gateBuildSession`, `returnedBrief`, `handleUndeclaredAtTipGateRefusal`, and `d.Workflow == nil || IsSingleWorkerWorkflow(d.Workflow)` / `isSingleWorkerWorkflow(d.Workflow)` guards in `QuotaSingleRun` in `tools/tillr-drain/internal/planner/types.go` and `stageWorkerSession` in `tools/tillr-drain/drain/worker_session.go` via `isSingleWorkerWorkflow` in `tools/tillr-drain/drain/planner_bridge.go`), which Step 7 (`gp7`) keeps live until Step 9 (`gp9b`, `gp9d`–`gp9f`).
  - Legacy design-conflict single-turn opt-out (`conflictDesignWorkflow` returning `nil, nil` in `drain/workflow_defaults.go`, plus `conflictDesignMarks` and `designRepeatOf`), which Step 8 (`gp8`) keeps live until Step 9 (`gp9c`).
  - Internal special-call dispatches (`Decision.SplitCall`, `Decision.RewriteCall`, `Decision.FilingRead`, `Decision.RepeatedUnfixed` declared on `planner.Decision` in `tools/tillr-drain/internal/planner/types.go` and excluded from ordinary workflow attachment in `tools/tillr-drain/internal/planner/plan.go`), which are separate internal coordination dispatches rather than ordinary admitted items.
- **Already delivered on trunk (`c69d73dc`, 2026-12-03, with comment items in `0bef1e71`):** `c69d73dc` landed `config/tillr/workflows/single-worker@v1.json`, `LoadSingleWorkerWorkflow` defaulting in `drain/workflow_defaults.go`, deletion of the plain-run `decision.Workflow == nil` unformatted-file check in `drain/loop.go`, and `tools/tillr-drain/drain/single_worker_graph_test.go` (`TestSingleWorkerGraphTemplateLintAndExpansion`, `TestSingleWorkerGraphDefaultExecution`). Verify `c1`–`c3` with the `Verify` command below; if every criterion already holds on HEAD with no remaining ordinary-item `Decision.Workflow == nil` admission path, close the run with `no_change` and a finding citing `c69d73dc` and the passing verification command. Otherwise fix only the missing ordinary-item `single-worker@v1` gap, respecting `TestArchitecture`, `just format`, and `just pack-sync`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./workflow/... && go -C tools/tillr-drain test ./drain -run 'TestSingleWorkerGraph|TestWorkflow'`
- **Criteria:**
  - **c1:** `config/tillr/charters/git-lean/workflows/single-worker@v1.json` exists, passes workflow lint, and expands into a single `work` node for items that name no workflow and whose seat has no other default.
  - **c2:** Every ordinary item admitted to `tillr-drain` (including generated repairs and rebase requests, split parts, comment items, and explicit `single-worker@v1` items) resolves through `selectWorkflow`/`selectWorkflowFromStored` to a non-nil `*Workflow` (`single-worker@v1` or its explicit workflow) rather than running on the deleted implicit `Decision.Workflow == nil` admission path, while `LoadSingleWorkerWorkflow`, `allowsSingleWorkerNoChange`, the Step 7/8 deferred legacy paths (`gateBuildReturn`, `conflictDesignWorkflow`, and companions retired in `gp9b`–`gp9f`), and internal special-call dispatches (`SplitCall`, `RewriteCall`, `FilingRead`, `RepeatedUnfixed`) remain intact.
  - **c3:** Existing workflow tests, single-worker graph execution tests (`TestSingleWorkerGraphTemplateLintAndExpansion`, `TestSingleWorkerGraphDefaultExecution`), `TestArchitecture`, and `just pack-sync` pass (or, when all criteria already hold on HEAD from `c69d73dc`, the worker verifies them and closes with `no_change`).

### Task gp2: Record stated node endings and separate exception logging from endings

Implemented [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 2 across [`tools/tillr-run/`](../../tools/tillr-run/), [`tools/tillr-drain/`](../../tools/tillr-drain/), and [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) in `40f12974` (2026-12-03), retiring this task from active dispatch under [`D-GP22`](./tillr-graph-is-the-path.md#D-GP22) (designer's reconciliation answering `conflict-run-item-tillr-graph-is-the-path-gp2-a1-n1` and `conflict-run-item-tillr-graph-is-the-path-gp2-a4-n1`, 2026-12-22; the owner may overturn it - the heading stays unchanged to preserve the task's identity and `body_ref` anchor).

- **After:** gp1
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-graph-is-the-path.md#D-GP22` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): all three criteria (`c1`–`c3`) of Section 13 Step 2 already landed on trunk in `40f12974`, leaving no remaining repository diff for this task (and answering `conflict-run-item-tillr-graph-is-the-path-gp2-a4-n1`, where the resumed worker session exposed no `no_change` tool).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-run test ./... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/statedending/... && go -C tools/tillr-drain test ./drain -run 'TestStatedEnding|TestExceptionRecord'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`40f12974`): every node ending is validated against its kind's closed cause list from [Section 3.1](./tillr-graph-is-the-path.md#31-node-kinds) via `CheckEnd` in [`tools/tillr/graphstore/fog.go`](../../tools/tillr/graphstore/fog.go) and `ValidateEnding` / `RecordEndingTx` / `NodeKindForStage` in [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go), with structured adapter records (`EndingRecordFile`, `StatedEnding`, `ResolveStatedEnding`, `WriteStatedEnding`, `statedEndingFromOffer`, `statedEndingFromFooterReport` in [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go) and `FromStructuredInput` in [`tools/tillr-drain/internal/statedending/ending.go`](../../tools/tillr-drain/internal/statedending/ending.go)) supplying `submitted`, `objection` (requiring `next_actor` and `evidence`), `backend-closed`, `missing-output`, and `refused-by-check`.
  - **c2:** Satisfied on trunk (`40f12974`): killed, stopped, or stalled processes are classified as exceptions (`IsExceptionEnd` in [`tools/tillr-run/run/ending_record.go`](../../tools/tillr-run/run/ending_record.go) and `IsExceptionRun` in [`tools/tillr-drain/internal/statedending/exceptions.go`](../../tools/tillr-drain/internal/statedending/exceptions.go)) and logged by `RecordExceptionTx` into `node_exceptions` without writing `node_endings` or incrementing `retries`, and crash recovery resumes the same node under the same node identity.
  - **c3:** Satisfied on trunk (`40f12974`): unit and drain tests cover all ending causes and exception-vs-event separation (`TestResolveStatedEnding` in [`tools/tillr-run/run/ending_record_test.go`](../../tools/tillr-run/run/ending_record_test.go), `TestValidateEndingClosedCauses` and `TestFromStructuredInput` in [`tools/tillr-drain/internal/statedending/ending_test.go`](../../tools/tillr-drain/internal/statedending/ending_test.go), `TestStatedEndingAllCausesAndValidation` in [`tools/tillr-drain/drain/stated_ending_test.go`](../../tools/tillr-drain/drain/stated_ending_test.go), and `TestExceptionRecordSeparatesExceptionsFromEndingsAndResumesSameNode` in [`tools/tillr-drain/drain/exception_record_test.go`](../../tools/tillr-drain/drain/exception_record_test.go)), with `TestArchitecture` and `just pack-sync` passing.

### Task gp3: Wire the pure policy function and `tools/tillr/graphstore` fog-of-war checks into the drain

Implemented [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 3 across [`tools/tillr-drain/`](../../tools/tillr-drain/) and [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) in `c4ebdc36` (2026-12-03, with fuzz coverage in `030e5144` and `f5ac7b37`), retiring this task from active dispatch under [`D-GP23`](./tillr-graph-is-the-path.md#D-GP23) (designer's reconciliation answering `conflict-run-item-tillr-graph-is-the-path-gp3-a1-n1`, 2026-12-22; the owner may overturn it - the heading stays unchanged to preserve the task's identity and `body_ref` anchor).

- **After:** gp2
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-graph-is-the-path.md#D-GP23` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): all three criteria (`c1`–`c3`) of Section 13 Step 3 already landed on trunk in `c4ebdc36` (with fuzz coverage in `030e5144` and `f5ac7b37`), leaving no remaining repository diff for this task (answering `conflict-run-item-tillr-graph-is-the-path-gp3-a1-n1`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestPolicyIntegration|TestImportLegacyRuns'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`c4ebdc36`): [`tools/tillr-drain/internal/graphpolicy/doc.go`](../../tools/tillr-drain/internal/graphpolicy/doc.go) (`// tillr-arch: layer=1 imports=`, distinct from `internal/policy`) and [`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go) define the pure, total, idempotent `Evaluate(g graphstore.Graph, f Facts) (Transformation, []Wait)` reading only the item graph and closed `Facts` (`FactKinds`, `ForbiddenFacts`, `CheckFactNames`), with every `Wait` naming a mover.
  - **c2:** Satisfied on trunk (`c4ebdc36`): [`tools/tillr-drain/internal/graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go) (`Writer`, `Policy`, `NodeID`, `Stage`, `Record`, `Apply`, `ReadGraph`, `ImportLegacyRuns`) and `recordGraphEnding` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) route `tillr-drain` graph state mutations through [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/), recording rule premises on added fog nodes, enforcing all ten [Section 4.3](./tillr-graph-is-the-path.md#43-what-the-store-refuses) checks (`TestTheTenRefusals`, `TestAcceptedTransformations`, `TestPureChecksCreateNothingOnDisk` in [`tools/tillr/graphstore/fog_test.go`](../../tools/tillr/graphstore/fog_test.go)), and importing pre-Step-3 `node_runs` as done nodes in order.
  - **c3:** Satisfied on trunk (`c4ebdc36`, `030e5144`, `f5ac7b37`): pure table and fuzz tests (`TestEvaluateRuleTable`, `TestEvaluateIsPureAndIdempotent`, `TestEveryEndingIsAnsweredWaitedOrFinal`, `TestEveryWaitReasonNamesAMover`, `TestFactsRefuseForbiddenInputs`, `TestAddedNodesPassTheStoreChecks` in [`tools/tillr-drain/internal/graphpolicy/policy_test.go`](../../tools/tillr-drain/internal/graphpolicy/policy_test.go) and `FuzzFogOfWar` in [`tools/tillr-drain/internal/graphpolicy/fuzz_test.go`](../../tools/tillr-drain/internal/graphpolicy/fuzz_test.go)) and drain integration tests (`TestPolicyIntegrationEndingsFlowThroughGraphstore`, `TestPolicyIntegrationStoreRefusesSecondAndOffListEnding`, `TestImportLegacyRunsAsDoneNodes` in [`tools/tillr-drain/drain/policy_integration_test.go`](../../tools/tillr-drain/drain/policy_integration_test.go)), `TestArchitecture`, and `just pack-sync` pass.

### Task gp4: Record `take-in`, `gate run`, and `land attempt` as graph nodes

Implemented [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 4 across [`tools/tillr-drain/`](../../tools/tillr-drain/) and [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) in `9804d710` (2026-12-03, with same-call applied-graph take-in scheduling in `030e5144`), retiring this task from active dispatch under [`D-GP24`](./tillr-graph-is-the-path.md#D-GP24) (designer's reconciliation answering `conflict-run-item-tillr-graph-is-the-path-gp4-a1-n1`, 2026-12-22; the owner may overturn it - the heading stays unchanged to preserve the task's identity and `body_ref` anchor; live fog-node dispatch of `KindTakeIn`, `KindGateRun`, and `KindLandAttempt` stays with `gp9a`).

- **After:** gp3
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-graph-is-the-path.md#D-GP24` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): all three criteria (`c1`–`c3`) of Section 13 Step 4 already landed on trunk in `9804d710` (with same-call applied-graph take-in scheduling in `030e5144`), leaving no remaining repository diff for this task (answering `conflict-run-item-tillr-graph-is-the-path-gp4-a1-n1`; live fog-node claiming and dispatch of `KindTakeIn`, `KindGateRun`, and `KindLandAttempt` belong to `gp9a`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestTakeInGateLandNodes'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`9804d710`, `030e5144`): when `Facts.TrunkMoved` is true, `Evaluate` / `scheduleTakeIns` / `needsTakeIn` in [`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go) schedule a `KindTakeIn` node before ready `KindWork`, `KindRewrite`, `KindTriage`, `KindResume`, `KindDesignAnswer`, `KindJudge`, and `KindGateRun` fog nodes (including nodes added in the same `Evaluate` call via `graphstore.ApplyTransform`), validated against closed endings `clean` and `conflict`.
  - **c2:** Satisfied on trunk (`9804d710`): policy rule rows 4 and 8 in [`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go) add `KindGateRun` (`pass`/`refused`) and `KindLandAttempt` (`landed`/`conflict`) in fog, and `Execution` / `Writer.Execute` in [`tools/tillr-drain/internal/graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go) claim those fog nodes in `tools/tillr/graphstore`, attach execution data as `graphstore.NoteSegment` directly on each node (`R-GP1`), and record validated stated endings (with live fog-node dispatch owned by `gp9a`).
  - **c3:** Satisfied on trunk (`9804d710`, `030e5144`): `TestTakeInScheduledBeforeReadyNodeWhenTrunkMoved`, `TestTakeInNotScheduledWhenTrunkStillOrNotReady`, and `TestTakeInCoversNodesTheSameCallAdds` in [`tools/tillr-drain/internal/graphpolicy/policy_test.go`](../../tools/tillr-drain/internal/graphpolicy/policy_test.go) and `TestTakeInGateLandNodes` in [`tools/tillr-drain/drain/policy_integration_test.go`](../../tools/tillr-drain/drain/policy_integration_test.go) verify end-to-end `take-in -> gate run -> land attempt` node recording, with `TestArchitecture` and `just pack-sync` passing.

### Task gp5: Route landing and take-in conflicts back to the producer via policy rule row 11

Execute the policy slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 5, as scoped by [`D-GP29`](./tillr-graph-is-the-path.md#D-GP29) (designer's decision answering `conflict-run-item-tillr-graph-is-the-path-gp5-a5-n1`, 2026-12-26; the owner may overturn it). Rule row 11 already adds a resume for both conflict endings, but `producer` in [`policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go) picks the session by walking graph edges and never looks at the conflicting paths. Make it [resume the session that last wrote them](./tillr-graph-is-the-path.md#row-11-writer):

- Add `ConflictWriters map[graphstore.NodeID][]graphstore.NodeID` to `Facts` and `conflict-writers` to `FactKinds`. The key is the take-in or land attempt that ended `conflict`; the value is the done nodes that changed a conflicting path. Tests supply the fact here; `gp9a` computes it from Git.
- In row 11, outside a cut's chain (`cutOf`), resume the listed node with the highest `Claim.Revision`, ties broken by node id. Ignore a listed node that is missing, not done, unclaimed or not `Write`. Name the fact on the transformation when it decided the choice.
- With no usable listed node, keep the `producer` walk and add a line to the resume's brief saying that the writer of these paths was not recorded. Update the existing brief assertion in `TestConflictReturnToProducer` for that case.
- When a resume that is, or continues, a row 11 resume ends `answered` with nothing wired after it, add the judge or gate run that row 4 adds for `submitted`. Today that ending matches no rule.

**Do not delete or change** `conflictFix`, `routeConflict`, `restartConflicted` or their callers in `tools/tillr-drain/drain/`. Nothing dispatches resume nodes from the graph yet, so they are the only live way a conflict reaches its producer; `gp9d` retires them. Leave the `conflict-exhausted` name readable for old records. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp4
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestConflictReturnToProducer'`
- **Criteria:**
  - **c1:** For a `conflict` ending on a `take-in` or `land attempt`, rule row 11 adds a `resume` of the node in `Facts.ConflictWriters` with the highest claim revision, even when the nearest graph edge leads to a different writer. With no usable writer listed, it resumes the nearest earlier writer and the brief says the writer was not recorded.
  - **c2:** The live conflict return in `tools/tillr-drain/drain/` (`conflictFix`, `routeConflict`, `restartConflicted`) is unchanged; `gp9d` owns its deletion.
  - **c3:** `internal/graphpolicy` tests cover two writers where the later one did not touch the paths, a design answer as the writer (its resume ending `answered` leads to a gate run), and an empty list. `TestConflictReturnToProducer` shows both conflict kinds return to the producer without a count. `TestArchitecture` passes and `just pack-sync` is clean.

### Task gp6: Make prose `rewrite` a graph node and keep definition edits on the item branch

Execute [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 6: implement policy rule row 2 ([Section 5.3](./tillr-graph-is-the-path.md#53-the-starting-rule-table)) so items with intake prose findings start with a `rewrite` node on a cheap seat followed by the item's template, store branch-revised item definitions in [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) keyed by the revising node ([`D-GP9`](./tillr-graph-is-the-path.md#decision-ledger), R11), and retain the intake behavior that reports findings without creating standalone rewrite items. Prove these changes without live dispatch or a Git commit; that integration belongs to `gp9a` and `gp9b`. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp4
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestRewriteNode|TestDefinitionOnBranch'`
- **Criteria:**
  - **c1:** Rule row 2 adds a `rewrite` node ahead of the item's template when intake reports prose findings, and standalone rewrite items are no longer created.
  - **c2:** `graphstore` persists a branch definition revision keyed by the revising `rewrite`, `triage`, or `design answer` node and exposes the latest revision as the definition in force for downstream briefs, judge, and gate. Trunk sync is recorded separately and cannot overwrite that revision (`D-GP9`). Prove the write and read plumbing with a supplied revision payload, without dispatching a live node or producing a Git commit.
  - **c3:** Isolated policy and graphstore-backed tests prove the rewrite precedes its template and that the branch revision takes precedence over trunk sync. `TestArchitecture` passes and `just pack-sync` is clean.

### Task gp7: Route gate refusals back to the producer via policy rule row 9 and retire legacy refusal routing

Implemented the graph-recording and policy-routing slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 7 across [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/), [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/), [`tools/tillr-drain/internal/judgesettle/`](../../tools/tillr-drain/internal/judgesettle/), and [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) in `1ad5d6a0` (2026-12-04), retiring this task from active dispatch under [`D-GP25`](./tillr-graph-is-the-path.md#D-GP25) (designer's reconciliation answering `conflict-run-item-tillr-graph-is-the-path-gp7-a1-n1`, 2026-12-22; the owner may overturn it - the heading stays unchanged to preserve the task's identity and `body_ref` anchor; live fog-node dispatch and legacy gate-refusal dispatch retirement stay with `gp9a` and `gp9b`).

- **After:** gp0b, gp4
- **Seat:** build
- **Cancelled by ruling:** `docs/design/tillr-graph-is-the-path.md#D-GP25` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): all three criteria (`c1`–`c3`) of the scoped Section 13 Step 7 task already landed on trunk in `1ad5d6a0`, leaving no remaining repository diff for this task (answering `conflict-run-item-tillr-graph-is-the-path-gp7-a1-n1`; live fog-node claiming/dispatch and retirement of the legacy gate-refusal dispatch path belong to `gp9a` and `gp9b`).
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestGateRefusalPolicyRow9'`
- **Criteria:**
  - **c1:** Satisfied on trunk (`1ad5d6a0`): `Loop.refuse` in [`tools/tillr-drain/drain/refusal.go`](../../tools/tillr-drain/drain/refusal.go) calls `graphwire.Writer.RecordGateRefusal` on `RefusalGate`; `Writer.RecordGateRefusal` in [`tools/tillr-drain/internal/graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go) claims and ends the fog `KindGateRun` node with `Cause: "refused"` and applies `graphpolicy.Facts{TrunkMoved: trunkMoved}`; `route` in [`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go) adds an uncounted `KindResume` fog node via rule row 9 (alongside rows 5 and 6 for `refused-by-check` and `missing-output`); and `Loop.handleUndeclaredAtTipGateRefusal` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) sets `candidate.TrunkMoved = true` (`Candidate.TrunkMoved` in [`tools/tillr-drain/internal/judgesettle/candidate.go`](../../tools/tillr-drain/internal/judgesettle/candidate.go)) with `D-GP18` formatted detail and no fixer filed so `R8` (`scheduleTakeIns`) splices a `KindTakeIn` fog node ahead of the row-9 `KindResume` node.
  - **c2:** Satisfied on trunk (`1ad5d6a0`): the live legacy gate-refusal dispatch path (`gateBuildReturn` and `gateBuildSession` in [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go), `returnedBrief` in [`tools/tillr-drain/drain/returned.go`](../../tools/tillr-drain/drain/returned.go), `handleUndeclaredAtTipGateRefusal` in [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go), and `resumeAfterWall` / `continuationStarted` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) and [`tools/tillr-drain/drain/commit_continuation.go`](../../tools/tillr-drain/drain/commit_continuation.go)) stays intact while `graphstore` remains a shadow projection (deferred to `gp9a`/`gp9b`), and no count cap limits gate-refusal returns in `graphpolicy` or `drain/`.
  - **c3:** Satisfied on trunk (`1ad5d6a0`): `TestGateRefusalPolicyRow9` and `TestGateRefusalPolicyRow9UndeclaredAtTip` in [`tools/tillr-drain/drain/gate_refusal_row9_test.go`](../../tools/tillr-drain/drain/gate_refusal_row9_test.go) and `TestRefusalReturnsAreUncountedAcrossCycles` and `TestGateRefusalWithTrunkMovedSplicesTakeInAheadOfResume` in [`tools/tillr-drain/internal/graphpolicy/refusal_return_test.go`](../../tools/tillr-drain/internal/graphpolicy/refusal_return_test.go) verify multi-cycle uncounted row-9 returns, rows 5/6, and `D-GP18` `TrunkMoved` `take-in` + `resume` graph state, with `TestArchitecture` and `just pack-sync` passing.

### Task gp8: Route design objections to a `design answer` node on the item branch and back

Execute the policy-routing slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 8 across [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/) and [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) while keeping the running drain working (designer scope ruling, 2026-12-04; the owner may overturn it): route `objection` endings naming `design` in `tools/tillr-drain/internal/graphpolicy/` via rule row 12 ([Section 5.3](./tillr-graph-is-the-path.md#53-the-starting-rule-table)) to a `design answer` node starting at the objector's head and forking the document's last designer session, and when `design answer` ends `answered`, add a `resume` of the objector from the design's branch commit without resetting the worktree or discarding the warm session ([`D-GP9`](./tillr-graph-is-the-path.md#decision-ledger)). Because `graphstore` remains a shadow projection without a fog-node dispatcher claiming `KindDesignAnswer` or `KindResume` nodes yet, **do not delete** the live legacy design-conflict dispatch path (`conflictDesignWorkflow` in `drain/workflow_defaults.go` called from `drain/plan.go`, `conflictDesignMarks` in `drain/desk_bridge.go` called from `drain/workflow.go`, and `designRepeatOf` in `drain/desk_bridge.go` called from `drain/workflow.go`, `drain/design_repeat.go`, `drain/design_unanswered.go`, and `drain/split.go`); retiring that legacy dispatch path moves to `gp9` alongside the fog-node dispatcher cutover. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp6
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestDesignAnswerNode'`
- **Criteria:**
  - **c1:** Rule row 12 transforms a design-bound `objection` into a `design answer` node on the item branch (forking the document's designer session) and, on `answered`, adds a `resume` of the objector from the designer's branch commit.
  - **c2:** The live legacy design-conflict dispatch path (`conflictDesignWorkflow`, `conflictDesignMarks`, `designRepeatOf`) stays intact while `graphstore` remains a shadow projection; its retirement is deferred to `gp9` alongside the fog-node dispatcher cutover.
  - **c3:** Tests verify objector session preservation and branch-commit continuation, `TestArchitecture` passes, and `just pack-sync` is clean.

### Task gp9: Implement `backend move`, identical-repeat diagnosis, and delete legacy count/hash/hold/failover paths

Execute the pure policy-table slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 9 (split into `gp9` plus `gp9a`–`gp9f` on 2026-12-06, designer engineering decision; the owner may overturn it - the heading stays unchanged to preserve the item's `body_ref` anchor):
- Implement policy rule rows 16–18 in [`policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go) as [the design now specifies them](./tillr-graph-is-the-path.md#rows-16-18) ([`D-GP30`](./tillr-graph-is-the-path.md#D-GP30), designer's decision answering `conflict-run-item-tillr-graph-is-the-path-gp9-a1-n2`, 2026-12-27; the owner may overturn it). `Facts`, `Wait`, `Transformation` and `graphstore.Ending` gain no fields. Tests supply the facts here; `gp9a` computes them.
  - The backend is `Claim.Chosen.Backend`: the ended node's for row 16, and that of the source of the resume's `resumes` edge for row 17. The reopening time is `Facts.BackendReopens[backend]`, and both go in `Wait.Mover`.
  - Row 16 today moves `producer(g, n)` and puts a backend name in the move's `Brief`. Move `n` itself and copy its `Brief`. When `Facts.NextBackend[n.Seat]` is the backend in `n`'s claim, add a resume of `n` instead.
  - Add rows 17 and 18 to `Evaluate` as a pass over fog `KindResume` nodes. Run it on the graph with the ending rules' changes applied, before `serializeFogCuts` and `scheduleTakeIns`. `Facts.SessionUnavailable` is keyed by the source of the `resumes` edge.
  - Row 18 removes a stored resume and adds `move-of-<resume id>` with its premises, rule and edges, including edges added in the same call. When the resume itself was added in the same call, add the move in its place: the store refuses to remove a node it does not hold.
  - Row 17 waits only on a ready resume, and `scheduleTakeIns` skips that resume.
  - Read a `KindBackendMove` as the kind it continues (follow `resumes` edges as `graphstore.EndingCauses` does) wherever a rule tests a node's kind: `isWriterKind`, `producer`, `needsTakeIn`, the judge and design answer cases, `repairsCut`, `continuesRow11` and `revertedCheckBrief`. Today a move that ends `submitted` matches no rule.
  - In `graphwire`, add `Backend` to `Stage` and `Execution` and record it in the claim's `Chosen`. `record` sets only the seat today, and `Execute` sets nothing.
- Implement policy rule row 19 ([`D-GP11`](./tillr-graph-is-the-path.md#decision-ledger) identical-repeat detection over cause and normalized evidence key matching any earlier ending in the chain, including `join` conflicts -> `design answer` diagnosis node that must give a distinct instruction or object to owner/tooling, refusing a repeated instruction as `missing-output`) in [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/), and wire any new `Facts` or node-kind handling in [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/). `backend-closed` has no evidence key and never repeats. `graphpolicy` cannot import `runhistory`, which is in the same architecture layer: to share `NormalizeEvidence`, move it to a layer-0 package under `tools/tillr-drain/internal/` that both import.
- Do **not** wire the live fog-node dispatcher or delete legacy `drain/` paths in this task; those follow sequentially in `gp9a`–`gp9f` so every slice stays within one build seat and keeps existing `drain/` tests green at each commit. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp5, gp7, gp8
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/...`
- **Criteria:**
  - **c1:** Given the backend and session facts, `Evaluate` applies rule rows 16–18 with no failover count: a `backend-closed` ending adds a `backend move` of the node that ended, or a wait whose mover names the backend in its claim and the reopening time; a ready fog `resume` whose session is on a closed backend gives the same kind of wait; and a fog `resume` whose session is unavailable is replaced by a `backend move` that keeps its brief and edges.
  - **c2:** Rule row 19 in `tools/tillr-drain/internal/graphpolicy/` detects identical repeats (cause + normalized evidence key matching any earlier ending in the chain, including `join` conflicts) and routes to a `design answer` diagnosis node whose repeated instruction is refused as `missing-output`, wired through `tools/tillr-drain/internal/graphwire/`.
  - **c3:** Unit tests in `internal/graphpolicy` and `internal/graphwire` cover rule rows 16–19 (including a claim with no recorded backend, a stated and an unstated reopening, and rows 17 and 18 on a resume added in the same call), the backend recorded at a claim, uncounted refusal cycles, ending totality including the endings of a `backend move`, and `graphstore` check conformance; `TestArchitecture` and `just pack-sync` pass without breaking existing `drain/` tests.

### Task gp9g: Build the fog-node dispatcher core and its `graphwire` helpers

First of the five parts of the dispatcher cutover in [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 9 ([`D-GP32`](./tillr-graph-is-the-path.md#D-GP32), designer's decision, 2026-12-27; the owner may overturn it). It adds tested code that no `drain/` file calls yet.

**Graph-driven item** *(coined here)*: an item whose nodes of the seven kinds `KindRewrite`, `KindResume`, `KindTakeIn`, `KindGateRun`, `KindLandAttempt`, `KindDesignAnswer`, and `KindBackendMove` are run by the dispatcher. It is not merely an item that has a graph: the drain already records a graph for items whose work the legacy paths do.

**Already on the tree; reuse, do not rebuild:**
- `Writer.Execute` in [`graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go) claims a fog node, writes one execution note, and ends the node. It skips the claim when the node is already fixed, so it also finishes a node claimed earlier.
- `ReadyNodes` in [`graphstore/ready.go`](../../tools/tillr/graphstore/ready.go) lists ready fog nodes in rank order and skips items held by an inter-item edge.
- `recordFact` and `ReadQueue` in [`graphwire/queue.go`](../../tools/tillr-drain/internal/graphwire/queue.go) write and read durable facts. `Policy()` in `wire.go` declares the fact kinds the store accepts.

**Build, in this order:**
1. In `graphwire`, add `Writer.Claim`, which claims a ready fog node **before** its run starts and records the seat, backend, model, and effort in the claim's `Chosen`. It writes the run id and the item-branch head the run starts from as an execution note (`graphstore.NoteSegment`).
2. Add the end head to `Execution`, and the start and end heads to `Stage`, and write them in the execution note. `ClaimRecord` and `NoteRecord` in [`graphstore/graph.go`](../../tools/tillr/graphstore/graph.go) have no field for a Git head, so keep the heads in the note's text and put the one function that reads them back beside the one that writes them. A note without heads reads as "not recorded", never as an error.
3. Add a fact kind for the graph-driven item to `Policy()`, beside the trunk facts. Its subject is the item id. Its value is the **start node** *(coined here)*: the node after which the dispatcher takes over, or empty for the whole graph. Add a function that records it and one that reads it.
4. Add `tools/tillr-drain/internal/fogdispatch/`, with a `doc.go` declaring `// tillr-arch: layer=3 imports=graphpolicy,graphwire`. It holds no state between calls and has two functions:
   - **Select** is pure. It takes the queue (for rank order and inter-item edge holds via `graphstore.ReadyNodes`), the graphs, the graph-driven facts, the kinds that have a runner, the waits, and the nodes running now. It returns at most one node per item: a ready fog node, or a claimed node that has not ended and is not running (a run lost to a restart). It returns nothing for an item without the fact, for an item that already has a node running, for a node that a wait names, or for a node that does not follow the start node by edges or premises.
   - **Run** takes one selected node, a runner for each kind, and a facts function. It claims the node (unless it is already claimed), calls the runner, asks the facts function for `graphpolicy.Facts` given the node and its result, then finishes the node and evaluates the policy with those facts. When the runner returns an error, the node stays claimed with no ending, and a later selection runs the same node again ([`D-GP3`](./tillr-graph-is-the-path.md#decision-ledger)).

**Traps:**
- Do not select every ready fog node. Graphs recorded beside the legacy paths keep ready `resume-of-…` and `gate-after-…` nodes whose work a legacy path has already done.
- Do not recognize a graph-driven item by its nodes' `Rule`: the template nodes that `Seed` adds have an empty one.
- Do not edit `drain/` in this task. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/fogdispatch/... ./internal/graphwire/...`
- **Criteria:**
  - **c1:** `TestClaimBeforeRun` in `internal/graphwire` proves that a claim made before a run records the seat, backend, model, effort, run, and start head, that finishing the node adds its end head, that both heads read back, and that a note without heads reads as not recorded.
  - **c2:** `TestSelect` in `internal/fogdispatch` proves each rule of **Select**, including an item without the fact, a node before the start node, a node that a wait names, a kind with no runner, and a claimed node whose run was lost.
  - **c3:** `TestRun` in `internal/fogdispatch`, with fake runners over a real store, proves that the claim is stored before the runner is called, that the policy receives the facts function's facts, and that a runner error leaves the node claimed with no ending.
  - **c4:** `go test -list` names the three tests (`go test -run` also passes when no test matches), and `TestArchitecture` and `just pack-sync` pass with no change under `drain/`.

### Task gp9h: Run take-in, gate run, and land attempt nodes from the drain

Second part of the dispatcher cutover ([`D-GP32`](./tillr-graph-is-the-path.md#D-GP32), designer's decision, 2026-12-27; wiring and candidate-mapping details added answering `conflict-run-item-tillr-graph-is-the-path-gp9h-a1-n2`, and promoted to `tricky` answering `conflict-run-item-tillr-graph-is-the-path-gp9h-a4-n2-restart` and `conflict-run-item-tillr-graph-is-the-path-gp9h-a6-n2` after repeated `build` runs hit `OBSTACLE: seat` across this tightly coupled wiring and `TestFogCommandNodes` proof boundary; the owner may overturn these designer decisions). Items reach it only through a switch that is off by default.

**How a command node maps to its `Candidate` (lane, worktree, base, and head):**
- `Candidate` ([`internal/judgesettle/candidate.go`](../../tools/tillr-drain/internal/judgesettle/candidate.go), aliased in [`drain/judgesettle_bridge.go`](../../tools/tillr-drain/drain/judgesettle_bridge.go)) has **no `Branch` field**. The worktree is already checked out on its lane branch (`LaneBranch(l.cfg.LaneRoot, lane)` in [`internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go)), and `Steps.Gate`, `Steps.Land`, and `completeItem` consume `Candidate` directly.
- Never assume `lane == itemID`: pool-lane tests such as `workflowLoopFixture` and `restartGraphFixture` ([`drain/workflow_loop_test.go`](../../tools/tillr-drain/drain/workflow_loop_test.go)) assign `"lane-1"`. Resolve the item's `lane` from the store (`store.OpenRead`): query `SELECT lane_id FROM runs WHERE item_id = ? AND COALESCE(lane_id, '') != '' ORDER BY started_at DESC, rowid DESC LIMIT 1`, falling back to `SELECT lane_id FROM dispatches WHERE item_id = ? AND COALESCE(lane_id, '') != '' ORDER BY dispatched_at DESC, rowid DESC LIMIT 1`, and only then to `itemID`.
- From `lane`, resolve the checkout and commits with the same helpers `Loop.settle` uses ([`drain/loop.go`](../../tools/tillr-drain/drain/loop.go)):
  - `worktree := l.laneTarget(lane)`
  - `mainSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())`
  - `baseSHA := l.settleBase(lane, mainSHA)` (reads `ItemBaseSHAFile`, then `BaseSHAFile`, falling back to `mainSHA`)
  - `baseRef := l.lanePatchRef(lane)` (`""` for ordinary trunk items; fork patch ref for validated fork targets)
  - `headSHA, err := l.revParse(ctx, worktree, "HEAD")`
- Build `Candidate{ItemID: itemID, LaneID: lane, RunID: runID, Worktree: worktree, BaseRef: baseRef, BaseSHA: baseSHA, HeadSHA: headSHA, ObservedTrunk: mainSHA}` where `runID` is the derived fog-node run id (`fogdispatch.RunID(itemID, node.ID)`, replacing `/` with `-`).
- Record `StartHead: headSHA` in `graphwire.Choice` before the run starts, and `StartHead: headSHA`, `EndHead: afterHead` (re-reading `HEAD` from `worktree`) in `graphwire.Execution` when it finishes.

**Where to wire it (and which files to edit under `drainAllowlist`):**
Put shared pure helpers (`ManagedKinds`, `CommandKinds`, `RunID`, `HasActiveManagedNode`) in [`internal/fogdispatch/`](../../tools/tillr-drain/internal/fogdispatch/) (layer 3), the drain dispatcher wiring and three command runners in [`drain/start_coordinator.go`](../../tools/tillr-drain/drain/start_coordinator.go) (already in `drainAllowlist`), and `TestFogCommandNodes` in a new `drain/fog_command_nodes_test.go` (`drainAllowlist` skips `*_test.go`).

1. **Switch and first-attempt seeding.** Add `GraphDriven bool` to `LoopConfig` ([`drain/loop.go`](../../tools/tillr-drain/drain/loop.go)), off by default. In `applyPlanRecorded` ([`drain/pass.go`](../../tools/tillr-drain/drain/pass.go)), **after** the `writeGatheredFrom` transaction closes (never inside an open store transaction, because `graphwire.Writer` opens SQLite itself), when `err == nil && applied && work != nil && l.cfg.GraphDriven && work.Decision.Attempt == 1 && work.Decision.Workflow != nil`:
   - Convert `work.Decision.Workflow` (`Stages` and `Edges` in [`workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go)) into a `graphpolicy.Template` whose node ids use **`graphwire.NodeID(1, stage.ID)`** (`a1/<stage.ID>`), with `Kind: statedending.NodeKindForStage(stage.Kind, stage.Seat, stage.Access, stage.ID)`, `Write: stage.Access == "write"`, `Command` for command kinds or `Seat: stage.Seat` (default `"work"`) for agent kinds, and `EdgeAfter` edges from `Workflow.Edges` (converting `From`/`To` via `graphwire.NodeID(1, ...)`, or wiring `Stages[i-1] -> Stages[i]` sequentially when `Workflow.Edges` is empty). Using `graphwire.NodeID(1, stage.ID)` matches `recordGraphEnding` ([`drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), so non-final stages do not trigger a premature `gate-after-…` node.
   - Call `w.Seed(ctx, itemID, graphpolicy.Facts{}, tmpl)` and `w.RecordGraphDriven(ctx, "graph-driven:"+itemID, itemID, "")` (empty start node = whole graph). The dispatcher serves every item that has the fact, whatever `LoopConfig.GraphDriven` says, so turning it off strands nothing.
2. **Dispatcher scan.** Call the dispatcher helper from `scanAndLaunch` ([`drain/start_coordinator.go`](../../tools/tillr-drain/drain/start_coordinator.go)), after its stop and `runDispatchHeld` checks and **before** `findLaunchableRuns`'s early return for an empty candidate list. Pass `w := graphwire.Writer{Path: l.cfg.Store}`:
   - Read `q, err := w.ReadQueue(ctx)` and collect `driven` from `q.Facts` where `f.Kind == graphwire.FactGraphDriven`. Return immediately when `len(driven) == 0`.
   - Skip any finished, faulted, or paused item (reading `items.state`, `ReadItemFaults`, and `pausedPendingWork`, as `findLaunchableRuns` does), and skip any item that currently has a legacy run in flight (`l.stageLaunch.Launch.Items[itemID] > 0`, `l.active`, or `l.activeBrackets`).
   - Load each remaining item's graph with `w.ReadGraph(ctx, itemID)`, derive `running` from `l.stageLaunch.Launch.Runs` under `l.mu`, and call `fogdispatch.Select(q, graphs, driven, fogdispatch.CommandKinds, nil, running)`.
3. **Per-node goroutine and wake.** For each selected node, derive `runID := fogdispatch.RunID(sel.ItemID, sel.NodeID)`. Under `l.mu`, call `l.stageLaunch.Ensure()`, re-check `!l.stageLaunch.Launch.Runs[runID] && l.stageLaunch.Launch.Items[sel.ItemID] == 0`, call `l.stageLaunch.Launch.MarkStart(sel.ItemID, runID)` and `l.stageLaunch.LaunchWG.Add(1)`, then launch a goroutine running `fogdispatch.Run(ctx, w, sel, runners, factsFn)` (with `factsFn` returning `graphpolicy.Facts{}`). Defer `l.stageLaunch.LaunchWG.Done()` and, under `l.mu`, `l.stageLaunch.Launch.MarkDone(sel.ItemID, runID)` **before** calling `l.signalLaunchWake()` so the woken scan sees the item idle and selects its successor immediately.
4. **Gate and land runners.** Neither runner goes through `l.refuse` or `l.conflictFix`, which also start legacy repair.
   - **Gate (`KindGateRun`):** Resolve `Candidate` and call `gate, err := l.cfg.Steps.Gate(ctx, candidate)`, then `gate.FinishJudgment()` (zero arguments, returns `error`; safe no-op when `gate.Finish == nil`). Return an error directly so `fogdispatch.Run` leaves the node claimed with no ending. `GateOutcome.Outcome` ([`internal/steps/gate_outcome.go`](../../tools/tillr-drain/internal/steps/gate_outcome.go)) admits five values (`GatePassed`, `GatePassedInherited`, `GateFailed`, `GateErrored`, `GateStalled`): end `Cause: "pass"` on `GatePassed` or `GatePassedInherited` (matching live settlement in [`drain/loop.go`](../../tools/tillr-drain/drain/loop.go)); end `Cause: "refused"` on `GateFailed`, formatting `gate.FailingChecks`, `gate.RepairDetail`, and `gate.ErrorDetail` into `Ending.Evidence` (the form `RecordGateRefusal` uses); and return an error on `GateErrored`, `GateStalled`, or any unexpected outcome so the node stays claimed with no ending rather than recording a code refusal.
   - **Land (`KindLandAttempt`):** Resolve `Candidate` (`ObservedTrunk: mainSHA`). First check whether the candidate is **already on trunk** (for restart idempotency when a claimed land attempt runs again): true when `containsCommit(ctx, l.cfg.Root, candidate.HeadSHA, l.trunkRef())` holds, **or** when `mergeTree(ctx, candidate.Worktree, mergeBase, mainSHA, candidate.HeadSHA)` yields zero conflict reports and a tree equal to `l.revParse(ctx, l.cfg.Root, mainSHA+"^{tree}")` (necessary because landings are squash-merges, where `HeadSHA` is not an ancestor of `mainSHA`). If already on trunk, call `l.completeItem(ctx, candidate)` ([`drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go)) if the item is not yet `StateLanded` and end `Cause: "landed"` without calling `Steps.Land`. Otherwise call `landed, err := l.cfg.Steps.Land(ctx, candidate)`:
     - `LandLanded` or (`LandRefused` with `Reason == LandAlreadyOnTrunk`): call `l.completeItem(ctx, candidate)` and end `Cause: "landed"`.
     - `LandSquashConflict`: run the shared model-free repair helper from step 5. If `alreadyOnTrunk`, call `l.completeItem(ctx, candidate)` and end `Cause: "landed"`. If it repairs cleanly to `repairedHead` on `mainSHA`, update `candidate.BaseSHA = mainSHA`, `candidate.HeadSHA = repairedHead`, `candidate.ObservedTrunk = mainSHA`, re-verify with `l.cfg.Steps.Gate(ctx, candidate)` and `gate.FinishJudgment()` (never landing an unverified commit): if `gate.Outcome` is `GatePassed` or `GatePassedInherited`, re-run `l.cfg.Steps.Land(ctx, candidate)` + `l.completeItem(ctx, candidate)` and end `Cause: "landed"`; if `GateErrored` or `GateStalled`, return an error so the node stays claimed with no ending; if `GateFailed` (or repair / re-land conflicts), end `Cause: "conflict"` with `Evidence` naming `conflictPaths(...)` (or the gate refusal detail).
     - Any other refusal or error: return an error so the node stays claimed with no ending.
5. **Model-free conflict repair split and take-in runner.** In [`drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go), `repairMirrorOnlyConflict` and `mechanicalRebaseFromTree` / `finishMechanicalRebase` currently finish by calling `l.settleAlreadyOnTrunk` or `l.verify` (which enters legacy gate/land). Split out a shared pure Git-repair helper on `*Loop` (e.g. `tryModelFreeConflictRepair(ctx, candidate, mainSHA, reapplyHead, reports) (repairedHead string, alreadyOnTrunk bool, mirrorRepaired bool, remainingReports []string, err error)`) that runs `conflictMergeBase` and `mergeTree`, tries the pack-mirror repair (`read-tree --reset -u` + `restorePackMirrorPaths` + pack-sync commit), then the clean `mergeTree` commit, then `tryMechanicalMoveLaneOntoTip`, writes `BaseSHAFile` and `ItemBaseSHAFile` to `mainSHA` when it produces a commit, and returns **without** calling `l.verify` or `l.settleAlreadyOnTrunk`. Keep `routeConflict` calling this helper and then its existing mirror (`MirrorRepairCount` + `recordMirrorRebasedCandidate` + `l.verify`) or mechanical (`finishMechanicalRebase` + `l.verify`) or `settleAlreadyOnTrunk` post-step unchanged.
   - **Take-in (`KindTakeIn`):** Resolve `Candidate`. If `mainSHA == candidate.BaseSHA`, end `Cause: "clean"`. Otherwise call `tryModelFreeConflictRepair(ctx, candidate, mainSHA, candidate.HeadSHA, nil)`: end `Cause: "clean"` when `alreadyOnTrunk` or `repairedHead != ""` (recording `EndHead`), and otherwise end `Cause: "conflict"` with `Evidence: strings.Join(conflictPaths(remainingReports), "\n")`.

**Keep the legacy paths off a graph-driven item:**
- In `finishWorkflow` ([`drain/workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go)), where `if head != base || policy == "commit_required"` currently returns `false, nil` to hand a committed candidate to legacy admission, first check `_, driven, err := graphwire.Writer{Path: l.cfg.Store}.GraphDriven(ctx, d.ItemID)` (with the earlier `s.WriteTx` already committed and `s` closed). When `driven` is true: call `l.nodeOutcome(ctx, d, "passed")` (which writes `node_runs`, `node_endings`, and calls `l.recordGraphEnding` -> `Writer.Record` + `Writer.Apply`, adding the fog `KindGateRun` node because `EndingForOutcome(KindWork, "passed")` returns `"submitted"`), call `l.markExamined(ctx, d)` to release the run lease and clear legacy pending work **without** calling `l.abandon` (which resets the worktree), call `l.signalLaunchWake()`, and return `true, nil`.
- In `planItems` ([`internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)), `drainmodel` has no `ActionNone` and `planItems` envelopes every `Decision` returned by `decide()`. Skip any graph-driven item that has an undone node of the seven kinds (`KindRewrite`, `KindResume`, `KindTakeIn`, `KindGateRun`, `KindLandAttempt`, `KindDesignAnswer`, `KindBackendMove`) following its start node with an early `continue` before `decide()` (beside `if !tick.PlansItem(item.ItemID, work) { continue }`). Read `gs_facts` (`kind = 'graph-driven'`) and `gs_items` (`graph`) directly on the open `r *store.Reader` (ignoring `no such table` for stores without graphstore tables; never open `graphwire.Writer` inside `ReadTx`), and call `fogdispatch.HasActiveManagedNode(g, start)` (adding `fogdispatch` to [`internal/planner/doc.go`](../../tools/tillr-drain/internal/planner/doc.go), layer 11 -> layer 3).
- The stages of the item's own workflow, its joins, and its judges stay with the legacy walk, which records them through `Writer.Record`.

**Traps:**
- `Loop.pass` and test helper `graphPass` do **not** start the launch coordinator or call `scanAndLaunch` (`startLaunchCoordinator` runs only in `Loop.Run`). `TestFogCommandNodes` must either call `l.scanAndLaunch(ctx, &res)` + `l.stageLaunch.LaunchWG.Wait()` or run `stop := l.startLaunchCoordinator(ctx, &res)` to drive the fog command nodes.
- `struct Loop` is at its ceiling (`maxLoopFields = 148`, `maxLoopMutexes = 22`) and `drainAllowlist` admits no new non-test domain file in `drain/`. `LoopConfig` has no ceiling.
- Until `gp9i` and `gp9a` add the other runners, a refusal or conflict stops at a fog node with no runner. That is why `LoopConfig.GraphDriven` stays off by default.
- Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9g
- **Seat:** tricky
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/fogdispatch/... ./internal/graphwire/... && go -C tools/tillr-drain test ./drain -run '^TestFogCommandNodes$|^TestTakeInGateLandNodes$'`
- **Criteria:**
  - **c1:** `TestFogCommandNodes` in `./drain` proves that with the switch on, a committed candidate goes through its gate run and land attempt nodes to a landed item, each claimed before it runs, while no legacy gate, landing, or new attempt starts for it.
  - **c2:** `TestFogCommandNodes` proves that a graph-driven item keeps being dispatched after the switch is turned off, that an item without the fact stays on the legacy paths, and that a claimed land attempt whose candidate is already on the trunk ends as landed without a second landing.
  - **c3:** `TestFogCommandNodes` proves, on a real Git repository, that a conflict the mechanical rebase can repair records no `conflict` ending, and that one it cannot repair records the conflicting paths.
  - **c4:** `go test -list '^TestFogCommandNodes$'` names `TestFogCommandNodes`, the full `./drain` suite passes with the switch off, and `TestArchitecture` and `just pack-sync` pass with no new `Loop` field, mutex, or non-test `drain/` file.

### Task gp9i: Run resume and design answer nodes from the drain

Third part of the dispatcher cutover ([`D-GP32`](./tillr-graph-is-the-path.md#D-GP32), designer's decision, 2026-12-27; the owner may overturn it). It adds two agent runners to the wiring from `gp9h`; the switch stays off by default.

1. **Resume.** Find the producer's session from the run recorded on the node being resumed, with `readStartedWorkForRun` and `captureLandedWorkerSession` ([`drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go)). Deliver the refusal, conflict, or instruction in the node's brief by [the landing call's delivery forms](../reference/tillr-landing-call.md#43-delivery-forms).
2. **Design answer.** Run the design seat on the item branch with the node's brief. Its stated ending carries the instruction or the objection that rows 12 and 19 read. This task does not land an answer ahead of its item; the [early design landing plan](./tillr-early-design-landing-plan.md) owns that.
3. **Both.** Start the run through `Steps.Run`, under the same running-agent limit as a legacy launch. Claim with the backend the run uses, and record the head before and after it. `recordGraphEnding` ([`drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) passes the same backend and start/end heads for the workflow's own stages; without them, the worker that built the item could never be named as a conflict's writer.
4. **`Facts.ConflictWriters`** ([`D-GP29`](./tillr-graph-is-the-path.md#D-GP29)). When a take-in or land attempt ends `conflict`, take each done node that may write, list the paths changed between its two recorded heads, and keep the nodes that touch a conflicting path. Leave out a node with no recorded heads.

**Traps:**
- `workerSessionReason` ([`drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go)) can say that the session is gone. Leave that resume unclaimed: `gp9a` turns it into a backend move.
- A run can state the next actor `seat` or `trunk`. In [`graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go), `objection` treats any `NextActor` other than `"design"`, `"owner"`, or `"tooling"` as an item id under row 14, so `"seat"` or `"trunk"` would wait on an item that does not exist. Map both to `"design"` before evaluating.
- Respect the `Loop` and `drainAllowlist` limits of `gp9h` and `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9h
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/fogdispatch/... ./internal/graphwire/... && go -C tools/tillr-drain test ./drain -run '^TestFogAgentNodes$|^TestFogCommandNodes$'`
- **Criteria:**
  - **c1:** `TestFogAgentNodes` in `./drain`, with a fake `Steps.Run`, proves that a gate refusal resumes the producer's session with the refusal's evidence, and that a design objection runs the design seat, whose instruction then resumes the producer.
  - **c2:** `TestFogAgentNodes` proves that `ConflictWriters` names the node that changed the conflicting path, including a stage the legacy walk recorded, and omits a node with no recorded heads.
  - **c3:** `TestFogAgentNodes` proves that a stated next actor of `seat` or `trunk` adds a design answer and no wait on an item, and that a resume whose session is gone is left unclaimed.
  - **c4:** `go test -list '^TestFogAgentNodes$'` names `TestFogAgentNodes`, the full `./drain` suite passes with the switch off, and `TestArchitecture` and `just pack-sync` pass.

### Task gp9a: Wire the graph-driven fog-node dispatcher beside legacy paths in `tools/tillr-drain/`

Complete the fog-node dispatcher cutover slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 9 (designer engineering decision, 2026-12-06, split by [`D-GP32`](./tillr-graph-is-the-path.md#D-GP32) on 2026-12-27; the owner may overturn both). `gp9g` adds the dispatcher core and its claim helpers, `gp9h` wires the take-in, gate, and landing nodes, and `gp9i` wires resumes, design answers, and `Facts.ConflictWriters` (all three precede this task; do not rebuild them). This task adds the last two runners and the backend facts, then proves the whole path:
- **Rewrite runner.** Run a `KindRewrite` node on the design seat in the item branch, with the commit check a legacy rewrite passes. Record the committed definition with `Writer.ReviseDefinition`, so that `DefinitionInForce` returns it for the template nodes that follow.
- **Backend move runner.** Run a `KindBackendMove` node as the kind of node it continues, in a new session on the backend the policy chose, with the brief the move carries. `KindJoin` dispatch and the retirement of `SpliceReconcileStage` follow in `gp24`.
- Supply the facts [rows 16–18](./tillr-graph-is-the-path.md#rows-16-18) read ([`D-GP30`](./tillr-graph-is-the-path.md#D-GP30)) through the facts function from `gp9h`:
  - `Facts.BackendReopens` holds every closed backend, with the time from the run's stated ending (`ReopenAt` in [`ending_record.go`](../../tools/tillr-run/run/ending_record.go), which nothing in `tools/tillr-drain/` reads today) or the quota probe. `readInfrastructureClosedFrom` ([`drain/planner_bridge.go`](../../tools/tillr-drain/drain/planner_bridge.go)) already returns the closed backends that `startClosedProbeActor` ([`drain/backend_availability.go`](../../tools/tillr-drain/drain/backend_availability.go)) probes. Add the backend before evaluating a `backend-closed` ending. Remove it when its stated time passes, or when a probe finds it open.
  - `Facts.NextBackend` never names a backend in `BackendReopens`.
  - When a resume cannot be claimed because its session is gone, set `Facts.SessionUnavailable` for the node that ran the session and evaluate again.
  - Do not claim a resume that a row 17 wait names.
- Evaluate a passed `KindGateRun` with the row 8 facts from the `graphwire` helper that `gp12d` adds ([`D-GP31`](./tillr-graph-is-the-path.md#D-GP31)). If this task lands first, `gp12d` makes that call.
- Keep the dispatcher **beside** the legacy paths: delete none, and leave the switch from `gp9h` off by default. `gp9j` turns it on, and `gp9b`–`gp9f` then retire each legacy subsystem one by one. Do **not** add fields or mutexes to `struct Loop` or new non-test domain `.go` files to `drain/`. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

**New tests in `./drain`; none of the three exact test functions exists yet** (existing `TestBackendMove*` tests in [`drain/backend_move_test.go`](../../tools/tillr-drain/drain/backend_move_test.go) cover legacy parallel-restart failover, not fog-node moves). Each turns the switch on, runs the drain with a fake `Steps.Run`, and starts from the `restartGraphFixture` and `graphPass` helpers in [`drain/workflow_restart_test.go`](../../tools/tillr-drain/drain/workflow_restart_test.go):
- `TestFogNodeDispatcher` covers the live rewrite (c2) and, on a real Git repository with two writers, the conflict (c4).
- `TestBackendMove` covers the closed backend and the lost session (c5).
- `TestIdenticalRepeatDiagnosis` covers the live half of row 19 (c6). The policy half is already tested in [`graphpolicy/repeat_test.go`](../../tools/tillr-drain/internal/graphpolicy/repeat_test.go); do not repeat those cases.

- **After:** gp9i
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/fogdispatch/... ./internal/graphwire/... && go -C tools/tillr-drain test ./drain -run '^TestFogNodeDispatcher$|^TestBackendMove$|^TestIdenticalRepeatDiagnosis$'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/fogdispatch/` (layer 3) and `tools/tillr-drain/drain/` claim and execute ready fog `KindRewrite`, `KindResume`, `KindTakeIn`, `KindGateRun`, `KindLandAttempt`, `KindDesignAnswer`, and `KindBackendMove` nodes from `graphstore` via `graphwire.Writer` without adding `Loop` fields/mutexes or new `drain/` domain files.
  - **c2:** `TestFogNodeDispatcher` proves that a live rewrite is claimed and dispatched, commits its definition edits on the item branch, and records the revision as the definition in force for the template that follows it. Existing legacy dispatch paths remain intact and existing `drain/` tests stay green.
  - **c3:** `TestFogNodeDispatcher`, `TestBackendMove`, `TestIdenticalRepeatDiagnosis`, `TestArchitecture`, and `just pack-sync` pass, and `go test -list '^TestFogNodeDispatcher$|^TestBackendMove$|^TestIdenticalRepeatDiagnosis$'` names all three new tests (`go test -run` also passes when no test matches).
  - **c4:** `TestFogNodeDispatcher` proves, on a real Git repository, that a live conflict resumes the session that last committed the conflicting path rather than a later writer that did not touch it.
  - **c5:** `TestBackendMove` proves that a stated `backend-closed` ending with a reopening time reaches the wait's mover through the live facts, and that a resume whose session is gone is dispatched as a backend move.
  - **c6:** `TestIdenticalRepeatDiagnosis` proves that a second live ending with the same cause and evidence runs a `diagnose-of-…` design answer and no resume, that a new instruction from it resumes the producer, and that an instruction repeating an earlier one in the chain is refused as missing output by row 19 (`repeatedInstructionBrief`) and dispatched as a resume of the diagnosing session itself.

### Task gp9j: Make every item graph-driven

Last part of the dispatcher cutover ([`D-GP32`](./tillr-graph-is-the-path.md#D-GP32), designer's decision, 2026-12-27; the owner may overturn it). `gp9b` and `gp9c` delete legacy paths, so no item may still depend on them when they land.

1. Turn the switch from `gp9h` on by default.
2. Adopt the items already in progress. On each pass, before it dispatches, the drain takes every unfinished item that has no graph-driven fact, no live run, and no staged legacy work. It imports the item's missing runs with `Writer.ImportLegacyRuns`, then records the fact with the item's latest ended node as the start node. An item with nothing ended gets an empty start node.
3. After adopting an item, evaluate the policy (`Writer.Apply`), so that a start node with no successor gets one.

**Traps:**
- Leave old ready fog nodes where they are. The policy adds a successor to any ended node that lacks one, so a removed node would come back. The start node already keeps the dispatcher off them.
- Leave a held, faulted, or paused item alone: adopting it must not release it.
- An item whose legacy run is live is adopted on a later pass, once that run and its settlement are finished.
- Existing `./drain` tests that assert a legacy path set the switch off explicitly, until `gp9b`–`gp9f` migrate or delete them. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9a
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run '^TestGraphAdoption$|^TestFogNodeDispatcher$|^TestBackendMove$|^TestIdenticalRepeatDiagnosis$'`
- **Criteria:**
  - **c1:** `TestGraphAdoption` in `./drain` proves that an item refused by its gate under the legacy path is adopted, resumes its producer through the dispatcher, and lands, and that an older ready fog node in its graph is never run.
  - **c2:** `TestGraphAdoption` proves that an item with a live legacy run is adopted only after the run settles, that a held item stays held, and that a second pass or a restart adopts nothing twice.
  - **c3:** The switch is on by default, `go test -list '^TestGraphAdoption$'` names `TestGraphAdoption`, and the full `./drain` suite, `TestArchitecture`, and `just pack-sync` pass.

### Task gp9b: Retire the deferred legacy gate-refusal dispatch path

Execute the gate-refusal legacy-retirement slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 9 (designer engineering decision, 2026-12-06; the owner may overturn it):
- Delete the deferred Step 7 legacy gate-refusal dispatch path in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/): `gateBuildReturn` and `gateBuildSession` (`drain/worker_session.go`, `drain/events.go`, `drain/plan.go`, `drain/loop.go`), the gate-refusal branch of `returnedBrief` (`drain/returned.go`), and the `moveLaneOntoTip` rebase inside `handleUndeclaredAtTipGateRefusal` (`drain/trunk.go`, now handled by `KindTakeIn` fog-node dispatch while keeping `moveLaneOntoTip` only for non-gate callers still in use).
- Migrate affected `drain/` gate-refusal tests onto the `gp9a` fog-node dispatcher (`KindGateRun` -> `KindTakeIn` / `KindResume`). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp0b, gp9j
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestGateRefusalPolicyRow9|TestGateRefusalCheckRemovedAtTip|TestGateRefusalMixedTipChecks|TestFogNodeDispatcher'`
- **Criteria:**
  - **c1:** `gateBuildReturn`, `gateBuildSession`, the gate-refusal branch of `returnedBrief`, and `moveLaneOntoTip` inside `handleUndeclaredAtTipGateRefusal` are removed from `tools/tillr-drain/drain/`, with live gate refusals dispatched through `graphstore` fog nodes.
  - **c2:** Migrated gate-refusal and `D-GP18` drain tests, `TestFogNodeDispatcher` (including the live rewrite and item-branch commit proof from `gp9a`), `TestArchitecture`, and `just pack-sync` pass after legacy gate-refusal dispatch is removed.

### Task gp9c: Retire the deferred legacy design-conflict dispatch path

Execute the design-conflict legacy-retirement slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 9 (designer engineering decision, 2026-12-06; the owner may overturn it):
- Delete the deferred Step 8 legacy design-conflict dispatch path across [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) and [`tools/tillr-drain/internal/desk/`](../../tools/tillr-drain/internal/desk/): `conflictDesignWorkflow` (`drain/workflow_defaults.go`, `drain/plan.go`), `conflictDesignMarks` and `designRepeatOf` (`internal/desk/design_repeat.go`, `drain/desk_bridge.go`, `drain/workflow.go`, `drain/design_repeat.go`, `drain/design_unanswered.go`, and the legacy design-repeat calls in `drain/split.go`).
- Migrate affected `drain/` design-conflict and repeat tests (`design_repeat_test.go`, `design_unanswered_test.go`, `conflict_answer_settle_test.go`, `split_test.go`) onto `KindDesignAnswer` fog-node dispatch (rule rows 12 and 19). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9j
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestDesignAnswerNode|TestIdenticalRepeatDiagnosis|TestFogNodeDispatcher'`
- **Criteria:**
  - **c1:** `conflictDesignWorkflow`, `conflictDesignMarks`, `designRepeatOf`, and legacy design-conflict repeat-routing paths in `drain/` and `internal/desk/` are deleted, with design objections and identical-repeat diagnoses dispatched through `graphstore` fog nodes.
  - **c2:** Migrated design-conflict and split drain tests, `TestDesignAnswerNode`, `TestIdenticalRepeatDiagnosis`, `TestArchitecture`, and `just pack-sync` pass.

### Task gp9d: Retire legacy count-based continuation, stall, restart, and triage caps

Execute the legacy-counts and conflict-return retirement slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 9 ([Section 7](./tillr-graph-is-the-path.md#7-what-stops-repetition), [Section 12.4](./tillr-graph-is-the-path.md#124-audit-findings) `F-02`, `F-06`, `F-09`, `F-12`, `F-13`, `F-14`, `F-22`; designer engineering decision, 2026-12-06; the owner may overturn it):
- Delete the single-continuation `Record.Resumed` cap (`resumeAfterWall` in `drain/loop.go`, `continuationStarted` in `drain/commit_continuation.go`, and `Record.Resumed` gating across `drain/` and `internal/`, while retaining `uncommittedPaths` in `drain/commit_continuation.go` for dirty-worktree checks).
- Delete the legacy conflict return deferred from Step 5 ([`D-GP29`](./tillr-graph-is-the-path.md#D-GP29)): `conflictFix` and the part of `routeConflict` that returns a conflict to its producer (`drain/conflict.go`). Their callers record the `conflict` ending and leave the return to rule rows 11 and 19 through the `gp9a` dispatcher. Keep the model-free repairs, `staleGraduationConflict` and `holdRepeatedRebaseConflict` ([`D-RCPB3`](./rebase-conflict-pair-backoff.md#D-RCPB3)), and repoint the `drain:dispatchConflictFix` handler in `drain/why.go`.
- Delete remaining count caps: `unreadReportRepeats` / `ReportMissingDetail` (`drain/workflow_failover.go`, `internal/flowgraph/workflow_failover.go`), `conflictCycle` / `restartConflicted` (`drain/conflict_restart.go`, `drain/repeated_ending.go`), `gateStallHold` / `secondGateStallFault` / `CanRetryGateStall` (`drain/gate_stall.go`, `internal/gatespans/gate_stall.go`, preserving the stall liveness detector itself per `F-14`), `ReasonProseCriteriaCount` and the single-triage `triage_version` cap (`internal/docintake/`, `drain/document_prerequisite.go`), `FleetRecurrenceThreshold` (`internal/diagnosis/classify.go`), and `nextAttempt` attempt-ordinal gating (`drain/plan.go`). Leave `redcap` (`F-05`) removal to `gp12d`.
- Migrate affected drain and internal tests. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9b, gp9c
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/diagnosis/... ./internal/docintake/... && go -C tools/tillr-drain test ./drain -run 'TestFogNodeDispatcher|TestConflictReturnToProducer|TestCommitContinuation|TestGateStall|TestUnreadReport'`
- **Criteria:**
  - **c1:** The single-continuation `Record.Resumed` cap (`resumeAfterWall`, `continuationStarted`), `unreadReportRepeats`, `conflictCycle`/`restartConflicted`, gate-stall rerun/second-stall holds, prose criteria-count and single-triage caps, `FleetRecurrenceThreshold`, and `nextAttempt` gating are removed from `tools/tillr-drain/`, while `uncommittedPaths` and stall liveness detection remain intact.
  - **c2:** Migrated unit and drain tests, `TestArchitecture`, and `just pack-sync` pass.
  - **c3:** `conflictFix` and the producer-return part of `routeConflict` are deleted, and live landing and take-in conflicts reach their producer only through `graphstore` resume nodes, with no count.

### Task gp9e: Retire legacy whole-input hash re-admission and block-hash stale-base paths

Execute the whole-input hash retirement slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 9 ([Section 12.4](./tillr-graph-is-the-path.md#124-audit-findings) `F-01`, `F-07`, `F-21`; designer engineering decision, 2026-12-06; the owner may overturn it):
- Delete `repairHold.unchanged` (`drain/repair_hold.go`, `drain/pass.go`), `runhistory.RunInputs` / `ItemBlockHash` / `ComputeRunInputs` / `ReadLatestInputPayloads` (`internal/runhistory/readmit.go`) and `drain/readmit.go`, in-flight input-hash invalidation (`*plainInputs != *d.Inputs` / `*now != *d.Inputs` in `drain/pass.go`), stale-base block hashing (`lanepool.RunBaseLacks` / `BlockCarrier` in `internal/lanepool/stale_base.go` and `drain/stale_base.go`), and `prior.InputsHash == in.InputsHash` repetition checks in `internal/diagnosis/classify.go`.
- Migrate affected `drain/`, `internal/runhistory/`, `internal/lanepool/`, and `internal/diagnosis/` tests. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9d
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/runhistory/... ./internal/lanepool/... ./internal/diagnosis/... && go -C tools/tillr-drain test ./drain -run 'TestFogNodeDispatcher|TestRepairHold|TestStaleBase'`
- **Criteria:**
  - **c1:** Whole-input hash re-admission (`repairHold.unchanged`, `RunInputs`, `drain/readmit.go`), in-flight input-hash invalidation in `drain/pass.go`, block-hash stale-base detection (`RunBaseLacks`/`BlockCarrier`), and `InputsHash` diagnosis checks are deleted from `tools/tillr-drain/`.
  - **c2:** Migrated internal and drain tests, `TestArchitecture`, and `just pack-sync` pass.

### Task gp9f: Retire legacy hold-vocabulary and failover-budget paths

Execute the hold-vocabulary and failover-budget retirement slice of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 9 ([Section 12.4](./tillr-graph-is-the-path.md#124-audit-findings) `F-04`, `F-23`, `F-25`; designer engineering decision, 2026-12-06; the owner may overturn it):
- Delete the legacy hold-vocabulary display and alert plumbing (`holdrules.Rules` / `ClearingFactFor` in `tools/tillr-drain/holdrules/`, `tools/tillr-drain/internal/holdcause/`, `tools/tillr-drain/internal/holdalert/`, `GeneralHolds` in `internal/docintake/definition.go`, and the legacy hold-mover switch in `drain/why.go`), deriving every wait and mover from `graphpolicy.Evaluate` and `graphstore`.
- Delete remaining failover-budget and infrastructure-streak paths: residual `ReasonInfraExhausted`, `countInfrastructureFailure` / `recordInfrastructureFailure` (`drain/infrastructure_hold.go`), `holdFailedWorkflowNode` / `restartUnreadWorkflowNode` / `holdFailedParallelNode` (`drain/workflow_failover.go`, `drain/parallel_failover.go`), and `policy.AttemptClass` failover classification (`internal/policy/failover.go`, `drain/failover.go`).
- Migrate affected `drain/` and `internal/policy/` tests. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9e
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/policy/... && go -C tools/tillr-drain test ./drain -run 'TestFogNodeDispatcher|TestBackendMove|TestWhy'`
- **Criteria:**
  - **c1:** `holdrules.Rules`, `internal/holdcause`, `internal/holdalert`, `GeneralHolds`, the legacy hold-mover switch in `drain/why.go`, residual `ReasonInfraExhausted`, infrastructure failure streak holds, workflow/parallel failover holds, and `policy.AttemptClass` failover classification are deleted from `tools/tillr-drain/`.
  - **c2:** Migrated policy and drain tests, `TestArchitecture`, and `just pack-sync` pass.

### Task gp10: Make `judge` and `triage` graph nodes

Execute [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 10: implement policy rule rows 3 and 7 ([Section 5.3](./tillr-graph-is-the-path.md#53-the-starting-rule-table)) in `tools/tillr-drain/internal/graphpolicy/` and [`tools/tillr-drain/`](../../tools/tillr-drain/) so undeclared items start with a `triage` node before their template (committing the declaration on the item branch), `judge` runs as a read-only graph node before `gate run` when requested (`pass` -> `gate run`, `fail` -> `resume` producer with findings), and the legacy judge bracket that swaps the lane's brief and session is deleted. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp4, gp6
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestJudgeNode|TestTriageNode'`
- **Criteria:**
  - **c1:** Rule row 3 adds a `triage` node before the template when no document declares the item, and `triage` records its declaration on the item branch.
  - **c2:** Rule row 7 schedules a read-only `judge` node with its own run and session, routing `pass` to `gate run` and `fail` to a `resume` of the producer, and the legacy judge bracket is deleted.
  - **c3:** Tests verify both `triage` and `judge` node lifecycles, `TestArchitecture` passes, and `just pack-sync` is clean.

### Task gp11: Render the whole-life item graph in `tools/tillr-view/`

Execute [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 11 in [`tools/tillr-view/`](../../tools/tillr-view/): update the Observatory API and UI to render the whole-life item graph from [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) per [Section 11](./tillr-graph-is-the-path.md#11-the-view) - top-level "Needs you" (open owner questions only) and "Draining" (ordered by spend, largest first), causal node layout with `resumes` chains and parallel writers feeding `join`, per-node execution records, fog nodes with their adding rule, derived waits with movers, exception marks, graph revision history, and definition-in-force vs trunk diff. Run `just format` and `just pack-sync`.

- **After:** gp4, gp6
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test ./... && (cd tools/tillr-view/web && { [ -d node_modules ] || npm ci --no-audit --no-fund; } && npm run typecheck && npm run test)`
- **Criteria:**
  - **c1:** Top-level Observatory lists split cleanly into "Needs you" (only items with unanswered `owner question` nodes) and "Draining" (all other unfinished items, ordered by spend descending), with single-node items rendered as a one-node graph.
  - **c2:** Item detail (`/api/v1/items/{id}` and `#/item/<id>`) renders causal nodes, `resumes` chains, parallel branches + `join`, per-node execution records, fog nodes with adding rules, derived waits with movers, exception counts/records, revision history, and branch-revised definition vs trunk definition.
  - **c3:** `tools/tillr-view` Go and frontend tests pass, and `just pack-sync` is clean.

### Task gp12a: Add queue-graph node records and typed trunk-fact storage to `tools/tillr/graphstore`

Execute slice 1 of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 12 ([Section 3.1](./tillr-graph-is-the-path.md#31-node-kinds), [Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk), [`D-GP21`](./tillr-graph-is-the-path.md#D-GP21); designer engineering decision, 2026-12-06; the owner may overturn it) in [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/):
- Add queue-graph node kinds (`KindProof`, `KindQueuePlan`, and revert `KindLandAttempt` with `RevertSpec`), `ProofSpec` (`mode`: `"full"` | `"bisect"`, `commit_sha`, `checks`, and bisection bounds/parent fields), `QueueNode` envelope, and `gs_queue_nodes` SQLite persistence behind `Store` (`TransformQueue`, `ClaimQueueNode`, `EndQueueNode`, `NoteQueueNode`, surfaced on `ReadQueue`) enforcing the fog-of-war invariant and request-id idempotency.
- Enforce closed ending cause lists (`KindProof`: `green`, `red` with check outputs; queue-graph revert `KindLandAttempt`: `landed`, `conflict`, `refused`), refusing `"no-verdict"` as an ending cause under [Section 4.3](./tillr-graph-is-the-path.md#43-what-the-store-refuses) check 8 while supporting `NoteProgress` (remembered per-check results) and `NoteException` (interruption/stall observations) on running proof nodes.
- Add typed trunk-fact helpers over `gs_facts` (`trunk-green`, `trunk-red` covering `pending`/`attributed`/`wrong-judge`/`cleared` and remedy references, `trunk-check-disabled`, and `owner-release`) and extend `storetest` conformance tests. Run `just format` and `just pack-sync`.

- **After:** gp4
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/...`
- **Criteria:**
  - **c1:** `tools/tillr/graphstore` persists `QueueNode` records (`KindProof` with `"full"`/`"bisect"` `ProofSpec`, `KindQueuePlan`, and revert `KindLandAttempt` with `RevertSpec`) in `gs_queue_nodes` via `TransformQueue`, `ClaimQueueNode`, `EndQueueNode`, `NoteQueueNode`, and `ReadQueue` without polluting item-graph fog checks or item `ListReadyNodes`.
  - **c2:** `KindProof` accepts only `green` and `red` endings with their structured check outputs, refuses `"no-verdict"` as an ending (check 8), and preserves `NoteProgress` and `NoteException` records on `fixed` proof nodes; typed `trunk-green`, `trunk-red`, `trunk-check-disabled`, and `owner-release` facts round-trip cleanly through `gs_facts`.
  - **c3:** Unit and `storetest` conformance tests cover queue-node fog checks, endings, `no-verdict` refusal, and all four trunk-fact kinds; `just pack-sync` is clean.

### Task gp12b: Schedule proof-only queue-level `proof` nodes in `tools/tillr-drain`

Execute slice 2 of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 12 ([Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk), [`D-GP21`](./tillr-graph-is-the-path.md#D-GP21), [`D-GP26`](./tillr-graph-is-the-path.md#D-GP26); owner ruling, 2026-12-26) in [`tools/tillr-drain/`](../../tools/tillr-drain/) (placing new domain logic under `tools/tillr-drain/internal/` with valid `// tillr-arch:` headers rather than adding domain files to `drain/` or fields/mutexes to `struct Loop`):
- Schedule a `"full"` `KindProof` queue node on any unproven trunk tip ahead of every unstarted item's first node, resuming interrupted, killed, or stalled proof nodes from their remembered `NoteProgress` check results while recording `NoteException` (never marking the trunk red on `no-verdict`, and filing a tooling defect item on a repeated identical stall per [Section 7](./tillr-graph-is-the-path.md#7-what-stops-repetition)).
- On a `green` ending, advance the `trunk-green` fact; on a `red` ending, record `trunk-red` with current-generation check evidence. Bisection and historical attribution are retired by [`D-GP26`](./tillr-graph-is-the-path.md#D-GP26); this full-proof task remains the proof-only prerequisite for its dependents. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp12a
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/heavyproof/... ./internal/trunkproof/... && go -C tools/tillr-drain test ./drain -run 'TestProofNode'`
- **Criteria:**
  - **c1:** `"full"` `KindProof` queue nodes schedule on unproven trunk tips ahead of unstarted items' first nodes, resume on interruption/stall from remembered `NoteProgress` results with `NoteException` logged (never ending `no-verdict` or marking red), and advance `trunk-green` on `green`.
  - **c2:** A `red` ending records current-generation failing-check evidence in `trunk-red`; no bisection or historical attribution is scheduled.
  - **c3:** `TestProofNode`, internal package tests, `TestArchitecture`, and `just pack-sync` pass.

The former `gp12b` criteria for `"bisect"` nodes, landing attribution, `wrong-judge` attribution, and bisection-based `trunk-check-disabled` filing are retired under [`D-GP26`](./tillr-graph-is-the-path.md#D-GP26); dependent tasks use `gp12b` only as the full-proof prerequisite.

### Task gp12c: Execute model-free revert `land attempt`, rule row 22 producer resume, and mechanic filing

The heading keeps its original wording because the item is identified by it. The scope is mechanic filing only: [`D-GP27`](./tillr-graph-is-the-path.md#D-GP27) (designer's decision, 2026-12-26; the owner may overturn it) removes the automatic revert, following the owner rulings in [operating rulings 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) and [`D-GP26`](./tillr-graph-is-the-path.md#D-GP26).

Execute slice 3 of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 12 ([Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk) remedy 3) in [`tools/tillr-drain/internal/heavyproof/`](../../tools/tillr-drain/internal/heavyproof/) and [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/), with a drain test in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/).

Already on the tree; reuse, do not rebuild:
- `RunFullProof` ([`proof.go`](../../tools/tillr-drain/internal/heavyproof/proof.go)) ends the proof node `red` and records one `trunk-red` fact per failing check, with `attribution = "pending"` and `remedy_kind = "none"`. It then returns without filing a repair. That is the gap this task closes.
- `Writer.FileMechanicItem` ([`queue.go`](../../tools/tillr-drain/internal/graphwire/queue.go)) creates the item, seeds its `KindWork` node on the `mechanic` seat (rule `mechanic-remedy`, brief lines `check:<K>` and `tip:<sha>`), ranks it ahead of every other item, and returns the open item for the same key instead of filing a second one.
- `requiredChecks` ([`heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)) reads that `check:` line, so the mechanic's gate run includes `K`.
- Policy rule row 22 is built (`Writer.RecordRevertedLanding`, `TestRuleRow22`). It answers explicit reverts and reverted early landings. Leave it unchanged.

Change:
- After a proof node ends `red`, for each failing check `K` with an active `trunk-red` fact from that node, call `FileMechanicItem` with `AttributionPending` and the proved tip. Then record the same `trunk-red` fact again with only `remedy_kind = "mechanic"` and `remedy_item_id` changed. Use a request id different from the one that opened the fact: a repeated id is treated as a replay and would drop the link.
- File nothing for a check that has a `trunk-check-disabled` fact, or whose fact is `cleared` or already names a remedy.
- Make the step safe to repeat. A restart can land between the `red` ending and the link, and `RunFullProof` then finds the node already done. On that path, record any missing `trunk-red` fact from the node's recorded ending and finish the filing and linking.
- A later red tip for the same check links the mechanic that is still open. Once that mechanic has landed, a new red files a new one.

Do not:
- add a revert `KindLandAttempt` node, a `"bisect"` proof, or a write of `attributed` or `wrong-judge`. Those schema values stay in `graphstore` so that stored records still decode;
- change the legacy proof's repair path (`repairHeavyRun`, `fixHeavyChecks`), or call it from this step;
- build the explicit `mechanic-revert` command. [Task s5 of the mechanic escalation plan](./tillr-mechanic-escalation-plan.md#task-s5-implement-explicit-gated-mechanic-revert-through-toolstillr-land) owns it.

Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp12b
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/... ./internal/heavyproof/... && go -C tools/tillr-drain test ./drain -run 'TestProofNode|TestRedProofFilesMechanic'`
- **Criteria:**
  - **c1:** A `"full"` proof that ends `red` files one mechanic item per failing check, starting from the proved tip, ranked ahead of every other item and with the check in its required checks, and links it on that check's `trunk-red` fact (`remedy_kind = "mechanic"`, `remedy_item_id`). No revert or bisect node is added, and no landing is attributed.
  - **c2:** At most one mechanic is open per check: a repeated call, a restart between the `red` ending and the link, and a later red tip all end linked to the same open item, while a red after that mechanic landed files a new one. A disabled or cleared check files none.
  - **c3:** `TestRedProofFilesMechanic` (new, in `./drain`) covers c1 and unit tests in `internal/heavyproof` cover c2; `TestProofNode`, the existing `TestRuleRow22`, `TestArchitecture`, and `just pack-sync` pass.

### Task gp12d: Drive the waiting rule from `graphstore` trunk facts and delete red-cap code

Execute slice 4 of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 12 ([Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk), [`OQ-GP7`](./tillr-graph-is-the-path.md#OQ-GP7), `D-GP14`, [Section 12.4](./tillr-graph-is-the-path.md#124-audit-findings) `F-05`) as [`D-GP31`](./tillr-graph-is-the-path.md#D-GP31) details it (designer's decision, 2026-12-26, with the wiring point added 2026-12-27; the owner may overturn it). The work has two parts that share no code path. Do Part A, run its tests, then do Part B, and commit both together.

- The *waiting rule* (Part A) decides whether a candidate lands past a red trunk check (`pass-inherited`) or is held behind that check's repair (`trunk-already-red`).
- The *red cap* (Part B) is a different landing hold, which applies after a number of landings or minutes without a green proof. Deleting it changes no landing decision in this repository: [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) sets `red_cap.enabled` to `false`, `redcap.CheckRepo` ([`cap.go`](../../tools/tillr/redcap/cap.go)) then returns no hold, and the waiting rule does not go through the cap. The deletion includes `tools/tillr/redcap`.

**Part A: the waiting rule**, in [`tools/tillr-drain/`](../../tools/tillr-drain/).

Already on the tree; reuse, do not rebuild:
- The rule itself, in [`drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go). `settleGatePassedRedHeavy` handles a passed gate and runs each touched red check on the candidate. `settleTrunkAlreadyRed` handles a failed gate. Both hold through `acquitRedWithPathsOutcome`.
- `activeRedHeavyChecks`, in the same file, is where the passed-gate path learns which checks are red. It reads `heavy.json` and the open `fixer-main-*` items, and no `graphstore` fact. That is the main gap.
- The fact readers `TrunkRedFacts`, `TrunkGreenFacts`, `TrunkCheckDisabledFacts` and `OwnerReleaseFacts` ([`trunk_facts.go`](../../tools/tillr/graphstore/trunk_facts.go)), and `Writer.ReadQueue` ([`queue.go`](../../tools/tillr-drain/internal/graphwire/queue.go)), which returns the facts.
- Policy rule row 8 ([`policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go)). It waits when `Facts.RedChecks` (check to mover) holds any check and `Facts.OwnerRelease` is empty, and otherwise adds the landing. It does not compare the two, so today a release of one check lets the candidate past every red check. Step 5 corrects that.

**Where to wire it: the two settle functions, not `recordGraphEnding` and not the planner.**
- `recordGraphEnding` ([`workflow.go`](../../tools/tillr-drain/drain/workflow.go)) records the endings of workflow stages, and the merge gate is not one. `Writer.RecordGateRefusal` puts a merge-gate refusal in the graph. Nothing puts a candidate's merge-gate pass there until `gp9a`; `Writer.EarlyLanded` records one only for a document cut that has already landed. So leave the empty `graphpolicy.Facts{}` in both as it is.
- The planner cannot decide the hold, because the rule needs to know that the check fails with the candidate, and that is known only when the gate is settled.
- Both settle functions already work out the candidate's changed paths as `changedPaths`: `gate.CandidateChangedPaths`, then `gate.SuspectPaths`, then the diff from the candidate's `BaseSHA` to its `HeadSHA`. Use that value. No new SHA needs to be carried.

Change:
1. **Read the facts.** Add one helper to `graphwire` that takes the item ID and trunk ref and returns the *active* reds, the disabled checks, and the checks released for that item. A `trunk-red` fact is active when it is the latest for its check, its status is `red`, no `trunk-check-disabled` fact disables the check, no `owner-release` names this item and check, and no `trunk-green` fact for the trunk ref has a `proved_seq` above its `opened_seq`. The last test is needed because `RunFullProof` records a green without clearing older reds. An `owner-release` matches on item and check; its `commit_sha` is a record, not a condition, because a rebase changes the candidate's commit.
2. **Feed the rule.** Give `activeRedHeavyChecks` the item ID and add the active reds to its result, using the fact's `reads` when present and the existing declaration fallback when not. Then drop every disabled or released check, whichever source named it. Do the same with the red checks in `settleTrunkAlreadyRed`: a dropped check never holds the candidate and counts as inherited. Keep `heavy.json` and the open fixers as sources, because the existing heavy proof reports through them. If the facts cannot be read, report it and continue with those sources. Do not call the helper inside an open store transaction, because `graphwire` opens the store itself. The choice of active reds may be a pure function in `graphpolicy` with its own unit tests, but the reading of facts belongs in `graphwire`.
3. **Do not hold on whole-tree reads.** `heavy.ScopesOverlap` and `trunkland.IntersectingRedPaths` treat empty or `.` reads as matching every path. Leave their behavior alone, because it is shared. In the two settle functions, count a failing check as intersecting only when its reads, after the existing fallbacks, are present and narrower than the whole tree; otherwise it is inherited. Still run a touched whole-tree check on a passed candidate, because a pass there can resolve the open fixer. Change existing tests that expect a hold from missing or whole-tree reads.
4. **Name the mechanic, and wait on the fixer.** Keep `routeTrunkFixer` and `item:<fixer>` as the stored waiter. `FileMechanicItem` creates a mechanic only in `graphstore`, while `terminalTrunkFixerState` and `releasableItemWait` ([`trunk_release.go`](../../tools/tillr-drain/drain/trunk_release.go)) look the waiter up in the `items` table, so an item waiting on a mechanic would not be released. Add the linked `remedy_item_id` to the hold reason before `; paths: `, which must stay last because `disjointTrunkWait` parses it: `(fixer <id>; mechanic <id>; paths: <paths>)`.
5. **Correct row 8 and give it its facts.** In `policy.go`, make `redCheck` pass over the check that `Facts.OwnerRelease` names, and make row 8 wait while any other check in `RedChecks` is left, whatever `OwnerRelease` holds. Keep the field, because the [`graph-policy` hook](./tillr-graph-is-the-path.md#56-another-definition-supplies-its-own) input has an `owner_release` key. Then add a second `graphwire` helper that turns the checks holding this candidate into `Facts.RedChecks`, with the linked mechanic as mover, or the fixer when none is linked. The helper leaves out released, disabled and unaffected checks and leaves `OwnerRelease` empty, because that field holds one check name and an item may have several releases. Test it through `Writer.Apply` on a graph whose gate run passed. The live dispatch of gate-run nodes belongs to `gp9a`, so do not build it here. If `gp9a` has already landed, call the helper where its dispatcher evaluates a passed gate run.

Do not add the `owner-release` command (`gp12f`) or add a second waiting rule beside this one.

These tests are new, and this task writes them in `./drain`: `TestWaitingRuleGraphFacts`, with a case for each clause of c1 and c4, and `TestPassInherited`, for a candidate disjoint from a red that only `graphstore` records. Seed the facts through `graphwire.Writer`, and a release through `NewOwnerReleaseFactRequest`. A unit test of the same name in another package does not replace the one in `./drain`. For the row 8 correction, add a case to the table in `internal/graphpolicy/policy_test.go`: with two red checks and `OwnerRelease` naming one, row 8 waits on the mover of the other. The existing case, one red check that is released, still lands.

**Part B: the red cap.**

1. **Keep the reader.** [`tools/tillr/redcap/policy.go`](../../tools/tillr/redcap/policy.go) is also the general reader of `gate-policy.json` (`GatePolicy`, `ReadGatePolicy`, `StartupLine`), used by [`tools/tillr-view/gate_policy.go`](../../tools/tillr-view/gate_policy.go) and [`internal/drainmodel/gate_policy.go`](../../tools/tillr-drain/internal/drainmodel/gate_policy.go). Move it and its tests to `tools/tillr/gatepolicy` (a new package, to be created by this task), without `RedCapPolicy` and the `RedCap` field, and point its users there. Remove the `red_cap` key from `gate-policy.json`. Another repository's file may still hold the key, so the reader must accept and ignore it.
2. **Delete the cap.** Remove the rest of `tools/tillr/redcap/`, and use `heavy.GreenRef` where `redcap.GreenRef` was used.
3. **Lander.** In [`tools/tillr-land/`](../../tools/tillr-land/), remove `ReasonRedCap`, the `RedCap` field and the `CheckRepo` call in `land/landing.go`, the `red_cap*_test.go` files, the entries in `contract/readers/land.txt` and `contract/names/refusal-reasons.txt`, and the README section "The red cap".
4. **Drain.** In [`tools/tillr-drain/`](../../tools/tillr-drain/), remove the `redcap/` package, `drain/red_cap.go`, `LandOutcome.RedCap`, `RedCapHold`, `internal/heavyproof/red_cap.go`, the bridges in `drain/heavyproof_bridge.go`, the code that these leave unused (look in `internal/planner`, `internal/gateland`, `internal/whyview` and `internal/docintake`), and the `red_cap.go` entry of `drainAllowlist` in `architecture_test.go`. Keep what `drain/red_trunk_independence_e2e_test.go` proves, without its cap import.
5. **Keep old records readable.** A store may hold `drain.red-cap` events. Keep that event kind registered and decodable, write no new ones, and treat an item whose last hold is a red cap as released. This matches today's result, because `RedCapHold.Current` returns no hold when the cap is off.
6. **Clear the rest.** Remove the `trunk-check-red-cap-advisory` rule from [`trunk-proof-lag.toml`](../../tools/tillr-watch/rules/trunk-proof-lag.toml), and update [the gate reference](../reference/gate.md) and the READMEs. Then run `rg -il 'red.?cap' tools config docs`. The only matches left should be the retired event and its readers, the test for a leftover policy key, and documents that record history.

Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp12c
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./gatepolicy/... && go -C tools/tillr-land test ./... && go -C tools/tillr-view test ./... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/... ./internal/trunkland/... ./internal/heavyproof/... ./internal/planner/... ./internal/steps/... ./internal/drainmodel/... && go -C tools/tillr-drain test ./drain -run 'TestWaitingRuleGraphFacts|TestPassInherited|TestStoredRedCapHoldIsReleased'`
- **Criteria:**
  - **c1:** The drain waiting rule reads `trunk-red`, `trunk-green`, `trunk-check-disabled` and `owner-release` from `graphstore` beside its existing sources. A candidate disjoint from every active red is `pass-inherited`. A candidate that changes an active check's declared inputs and still fails that check is held, with a reason naming the check, the paths, the fixer it waits on and the linked mechanic. Row 8, given the same checks through `graphwire`, waits with the mechanic as mover.
  - **c2:** No code in `tools/` can hold or refuse a landing for a red cap: `tools/tillr/redcap/`, `tools/tillr-drain/redcap/`, `ReasonRedCap`, the drain bridges and holds, the allow-list entry, the watch rule and the `red_cap` policy key are gone.
  - **c3:** `TestWaitingRuleGraphFacts`, `TestPassInherited` and `TestStoredRedCapHoldIsReleased` (all in `./drain`), the rest of the `Verify` command, `TestArchitecture`, and `just pack-sync` pass. `go -C tools/tillr-drain test ./drain -list 'TestWaitingRuleGraphFacts|TestPassInherited|TestStoredRedCapHoldIsReleased'` prints all three names, because `go test -run` also passes when no test matches.
  - **c4:** No candidate is held because a check has missing or whole-tree `reads`, because the tip is unproven, because the check is disabled, by a `trunk-red` fact that a later full proof turned green, or for a check the owner released for that item. A release of one check leaves the item's other red checks in force, both in the drain rule and in row 8 when `Facts.OwnerRelease` names one of two red checks.
  - **c5:** The gate-policy reader works from `tools/tillr/gatepolicy` (a new package, to be created by this task) for the drain and the view with every other setting unchanged, and a policy file that still has a `red_cap` key loads. `TestStoredRedCapHoldIsReleased` (a new test) shows that a stored `drain.red-cap` event still decodes and does not hold its item.

### Task gp12e: Add the trunk panel to `tools/tillr-view`

Execute slice 5 of [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 12 ([Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk), [Section 11](./tillr-graph-is-the-path.md#11-the-view), [`D-GP21`](./tillr-graph-is-the-path.md#D-GP21); designer engineering decision, 2026-12-06; the owner may overturn it) in [`tools/tillr-view/`](../../tools/tillr-view/):
- Project queue-graph `proof` nodes and `trunk-green` / `trunk-red` / `trunk-check-disabled` / `owner-release` facts from [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) into the Observatory API.
- Update [`tools/tillr-view/web/src/components/TrunkView.tsx`](../../tools/tillr-view/web/src/components/TrunkView.tsx) and the queue/home view to render the always-present [Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk) trunk panel: green pointer and landings since it (marked unproven or red), running proof progress (commit, ended vs pending checks, logged exceptions), each red check's proved red commit and active remedy (the linked mechanic item with its current node), waiting candidates with intersecting paths and bypassed (`pass-inherited` / `owner-release`) candidates, and red-duration history as a measurement (never a cap). Keep red trunk work under "draining" unless a remedy objects naming the owner. Run `just format` and `just pack-sync`.

- **After:** gp11, gp12d
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test ./... && (cd tools/tillr-view/web && { [ -d node_modules ] || npm ci --no-audit --no-fund; } && npm run typecheck && npm run test)`
- **Criteria:**
  - **c1:** `tools/tillr-view` API endpoints project `graphstore` queue-graph `proof` nodes and trunk facts (`trunk-green`, `trunk-red`, `trunk-check-disabled`, `owner-release`) including waiting/bypassed candidates and red-duration history.
  - **c2:** The always-present trunk panel in `tools/tillr-view/web/` renders all six [Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk) elements and keeps red trunk work under "draining" unless a remedy objects naming the owner.
  - **c3:** `tools/tillr-view` Go and frontend tests pass, and `just pack-sync` is clean.

### Task gp12f: Add the `owner-release` CLI command and wire `graphstore` red-trunk worker brief notices

Execute the operator-release and worker-brief slice of [Section 5.2](./tillr-graph-is-the-path.md#52-permitted-facts) and [Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk) (designer engineering decision, 2026-12-16; the owner may overturn it) in [`tools/tillr-drain/`](../../tools/tillr-drain/):
- Add an owner CLI subcommand (e.g., `tillr-drain owner-release --item <item-id> --check <check-id> --reason <text> [--commit <sha>]`, documented in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md)) and a matching `RecordOwnerRelease` helper on `graphwire.Writer` ([`tools/tillr-drain/internal/graphwire/queue.go`](../../tools/tillr-drain/internal/graphwire/queue.go)) that validates required flags and records a typed `graphstore.FactOwnerRelease` (`OwnerReleaseFact` via `NewOwnerReleaseFactRequest` in [`tools/tillr/graphstore/trunk_facts.go`](../../tools/tillr/graphstore/trunk_facts.go)) in `gs_facts` so the named candidate lands past the named red check with the owner's reason on the record.
- Extend `OpenTrunkRedNotice` ([`tools/tillr-drain/internal/trunkland/trunk.go`](../../tools/tillr-drain/internal/trunkland/trunk.go)) and `TrunkRedNotice` staging ([`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go)) - which already report legacy open `fixer-main-*` rows - to read active (non-disabled, non-cleared) `graphstore.FactTrunkRed` facts and inform every non-remedy worker started while the trunk is red of each failing check and its active remedy (the linked mechanic item), so the worker does not spend its run on a failure it did not cause. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp12d
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/trunkland/... ./internal/graphwire/... && go -C tools/tillr-drain test ./drain -run 'TestOwnerReleaseCLI|TestTrunkRedWorkerBriefNotice'`
- **Criteria:**
  - **c1:** Running the `tillr-drain owner-release` CLI command with an item id, check id, and reason records a typed `graphstore.FactOwnerRelease` fact in `gs_facts` via `graphwire.Writer.RecordOwnerRelease` (and refuses missing item/check/reason arguments), releasing that candidate past the named red check under `gp12d`'s waiting rule.
  - **c2:** Any non-remedy worker staged while one or more `graphstore.FactTrunkRed` checks are active (and not disabled) receives a brief notice naming each failing check and its active remedy (the linked mechanic item), while remedy runs (`IsTrunkFixer` / `TrunkRepair`) omit the non-remedy notice.
  - **c3:** `TestOwnerReleaseCLI`, `TestTrunkRedWorkerBriefNotice`, `internal/trunkland` and `internal/graphwire` tests, `TestArchitecture`, and `just pack-sync` pass.

### Task gp13: Verify the L2 reader before hoisting children

Execute [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 13 ([Section 9](./tillr-graph-is-the-path.md#9-subagent-hoisting), [`D-GP12`](./tillr-graph-is-the-path.md#decision-ledger), [`OQ-GP5`](./tillr-graph-is-the-path.md#OQ-GP5), [`R-GP1`](./tillr-graph-is-the-path.md#R-GP1), [`D-GP26`](./tillr-graph-is-the-path.md#D-GP26)) across [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/), [`tools/tillr-run/`](../../tools/tillr-run/), and [`tools/tillr-drain/`](../../tools/tillr-drain/): verify the L2 reader interface for `pi` children, then implement L2 observed child nodes (`within` edge) without routing or `input` edges. [`D-GP28`](./tillr-graph-is-the-path.md#D-GP28), a designer's decision that the owner may overturn (amended 2026-12-27 answering `conflict-run-item-tillr-graph-is-the-path-gp13-a13-n2`), gives the files, fields, child record, node fields, and `Execute` wiring. Step 4 (`tools/tillr-view` rendering and tests for `"children: cannot be known"`) already landed on trunk in `e1cb8182`, so this task does not edit `tools/tillr-view/` or run web/npm checks. Defer L3 dispatched child nodes and unverified job-provider routing. Do the steps in order:

1. **Verify the reader.** Capture the child files of a real `pi` run on a scripted model, then test the reader over them. The run makes no model call, needs no credentials or network, and is part of this task. This recipe was tried on 2026-12-26 with `pi` 1.12.0 and `pi-subagents` 0.91.0, and took about 11 seconds.
   - **Scripted model.** Write a `pi` extension that registers `fauxProvider({ provider: "scripted", models: [{ id: "local" }] })` from `@earendil-works/pi-ai` with `pi.registerProvider(faux.provider)`. Give `faux.setResponses` about 50 copies of one function of `context`. It finds its role from a marker such as `ROLE:LEAF` in the first message that has one, and its turn from the number of assistant messages. It answers with `fauxAssistantMessage(text)`, or with `fauxAssistantMessage(fauxToolCall(name, args), { stopReason: "toolUse" })`.
   - **Script.** The parent calls `subagent` with `tasks` for a `leaf` and a `lead`, then `subagent` for a `leaf` with `async: false`, then `subagent_wait`. The `lead` calls `subagent` for a `leaf`, then `subagent_wait`. A `leaf` waits six seconds and answers with text.
   - **Run.** In a scratch directory, make an empty home, an agent directory, and a short working directory (or normalize the encoded session directory name under `agent/sessions/` so tracked fixture paths never embed the run's scratch path). Put the extension in its `extensions` folder, and `leaf.md` (`tools: read`) and `lead.md` (`tools: read, subagent, subagent_wait`) in its `agents` folder, both with `model: scripted/local`. Start `pi --print --mode json --model scripted/local --thinking off --no-context-files --no-skills -e <pi-subagents directory> "ROLE:PARENT"` through `env -i`, setting only `PATH`, `HOME`, `PI_OFFLINE=1`, `PI_CODING_AGENT_DIR` and `PI_SUBAGENTS_TEMP_ROOT`. The installed `pi-subagents` is the one that the agent's own `pi` settings load.
   - **Capture.** Copy both `PI_SUBAGENTS_TEMP_ROOT` and the agent's `sessions` directory each second while `pi` runs, and once after it exits, so each snapshot's transcripts match that snapshot's status files rather than post-exit state. Keep one copy in which all four children are running, and the last one. From each, keep only the `status.json` files, the `foreground-history` files and the transcripts that `sessionFile` names. Replace the scratch path with a placeholder, which the test replaces with its own directory. Save both copies, the script that makes them and the two version numbers under `tools/tillr-run/run/testdata/pi-subagents/` (a new directory).
   - **Test.** Add `TestPiChildReaderReadsRecordedRun` in `tools/tillr-run/run/` (for example `pi_child_reader_test.go`), which runs `workerRecords.observe` in [`progress.go`](../../tools/tillr-run/run/progress.go) over both copies and finds exactly four children, running and then ended. It reads the saved files and never starts `pi`. Add `"partial"` and `"rejected"` to the end-status switch in `workerRecords.collect` in [`progress.go`](../../tools/tillr-run/run/progress.go), with a hand-written test case for each.
   - **Object only on a finding.** If the recipe fails, or the capture contradicts `D-GP28`, stop here with an objection that quotes the error or names the difference. The lack of a capture is not an objection, because this step makes it.
2. **Add the guards.** Match observed children specifically with `n.Kind == graphstore.KindHoistedChild && !n.Dispatched` (leaving L3 `Dispatched == true` children unaffected):
   - Skip observed children in `Ready` and `Finished` ([`tools/tillr/graphstore/ready.go`](../../tools/tillr/graphstore/ready.go)).
   - Refuse observed children as `Input.Producer` on both `t.Add` and `t.Replace` nodes, and as `Edge.From` on `EdgeInput` in `t.AddEdges`, in `validateTransform` / `CheckTransform` ([`tools/tillr/graphstore/fog.go`](../../tools/tillr/graphstore/fog.go)).
   - Skip observed children in `graphpolicy.Evaluate` ([`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go)) and in `doneLeaves` ([`tools/tillr-drain/internal/graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go)).
   - Add `tools/tillr/graphstore/` tests (for example `observed_child_test.go`) covering `Ready`, `Finished`, and `CheckTransform` input refusal (`Add`, `Replace`, and `EdgeInput`).
3. **Write the nodes and add drain integration tests.**
   - In [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/) (for example a new `observed.go` plus wiring in [`wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go)), query the store's `events` table with `WHERE object_type='run' AND object_id=? AND kind=? ORDER BY seq` for `run.children-recorded` (requiring the latest event's `"discovery"` to equal `"pi-subagents-v1"`) and `run.child-session` (taking the latest record per non-empty `session_id` that has `started_at_ms`).
   - Write the parent run's observed children between the parent's claim (`StateFixed`) and `gs.End(...)` in **both** `Writer.Record` and `Writer.Execute` (skipping `Execute` for command kinds in `commandNames`; do **not** skip `Execute` for agent kinds, because [`fogdispatch.Run`](../../tools/tillr-drain/internal/fogdispatch/fogdispatch.go) ends policy-added agent nodes such as `KindResume`, `KindFork`, `KindBackendMove`, `KindWork`, `KindDesignAnswer`, `KindJudge`, `KindRewrite`, and `KindTriage` through `Writer.Execute`). In `Execute`, take the parent run ID from `x.Run` (falling back to `n.Claim.By`) and the parent seat from `n.Seat` (falling back to `n.Claim.Chosen.Seat`, then `"work"`), opening the store with `w.open(ctx, seat)` so any non-base seat passes the declared-seat check.
   - Add all missing children in one `Transform` with `EdgeWithin` from the parent (`ID: <parent node id>/child/<hash from session_id>`, `Kind: KindHoistedChild`, `Dispatched: false`, `Write: false`, `Seat: <parent seat>`, `Brief: <child role>`, `Rule: "observed"`). For each child not yet `StateDone`, claim it (`By: session_id`, `Chosen.Seat: <parent seat>`), append `NoteChild` on the parent, and end it `returned` with evidence holding the transcript path (and noting that the parent ended first when `ended_at_ms` is absent). Any read error or store refusal on a child leaves the parent's ending unchanged.
   - Put `TestObservedChildNodes` in [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) (`tools/tillr-drain/drain/observed_child_test.go`, `package drain`, matching `policy_integration_test.go` and `gate_refusal_row9_test.go` so `TestArchitecture` passes and `./drain -run 'TestObservedChild'` runs it). Seed `run.children-recorded` (`pi-subagents-v1`) and `run.child-session` events, exercise both `Writer.Record` and `Writer.Execute` (for a policy-added agent node such as `KindResume`), and assert: children are recorded inside the parent (`EdgeWithin`, `parent.Children`, `KindHoistedChild`, `Dispatched: false`, `returned` ending including unended-child evidence); the next stage is not wired after them; `Writer.Apply` raises no wait and adds no follow-up node; runs without `pi-subagents-v1` write no children; and a refused child leaves the parent's ending unchanged (white-box refusal coverage may also sit in `tools/tillr-drain/internal/graphwire/observed_test.go`).
4. **Show them (already satisfied on trunk in `e1cb8182`).** [`tools/tillr-view/life_graph.go`](../../tools/tillr-view/life_graph.go) (`lifeNode.ChildrenUnknown`, `lifeInput.ChildrenRecorded`, `buildItemLife`, `readItemLife`), [`tools/tillr-view/web/src/components/LifeGraph.tsx`](../../tools/tillr-view/web/src/components/LifeGraph.tsx), [`tools/tillr-view/life_graph_test.go`](../../tools/tillr-view/life_graph_test.go) (`TestItemLifeMarksUnknownChildrenButRendersObservedWithinChildren`), and [`tools/tillr-view/web/tests/life-graph.test.tsx`](../../tools/tillr-view/web/tests/life-graph.test.tsx) already render observed within-edge children and `"children: cannot be known"` for agent nodes whose runs have no `run.children-recorded` event. Do not edit `tools/tillr-view/` in this task.

Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp3, gp11
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-run test ./... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/... && go -C tools/tillr-drain test ./drain -run 'TestObservedChild' && go -C tools/tillr-view test . -run 'TestItemLifeMarksUnknownChildrenButRendersObservedWithinChildren'`
- **Criteria:**
  - **c1:** The L2 reader interface is verified before L2 child hoisting: `TestPiChildReaderReadsRecordedRun` reads files that a real `pi-subagents` run on a scripted model wrote, and finds each of its four children once, running and then ended (with hand-written `partial` and `rejected` end-status cases in `tools/tillr-run/run/progress.go`). Observed nodes (`Kind == KindHoistedChild && !Dispatched`) use `within` edges and never act as `input` producers or rule triggers.
  - **c2:** L3 job-provider routing remains deferred until the provider is verified.
  - **c3:** Tests cover the reader and observed-child records. `TestObservedChildNodes` in `tools/tillr-drain/drain/observed_child_test.go` shows (for both `Writer.Record` and `Writer.Execute` on a policy-added agent node) that a parent's children are recorded inside it, that the next stage is not wired after them, that they raise no wait, and that a refused child leaves the parent's ending unchanged. `tools/tillr/graphstore/` tests cover `Ready`, `Finished`, and `CheckTransform` input refusal (`Add`, `Replace`, and `EdgeInput`), and `TestItemLifeMarksUnknownChildrenButRendersObservedWithinChildren` in `tools/tillr-view/life_graph_test.go` (already landed in `e1cb8182`) passes. `TestArchitecture` and `just pack-sync` pass.

### Task gp14: Wire `cut`, early question landing, and `owner question` as graph nodes

Execute [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 14 atop `tools/tillr-drain/internal/earlycut/` ([`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md) `el1`–`el5`): model `cut` and `owner question` as graph node kinds ([Section 3.1](./tillr-graph-is-the-path.md#31-node-kinds)) in `tools/tillr-drain/internal/graphpolicy/` and [`tools/tillr-drain/`](../../tools/tillr-drain/), implementing rule rows 13, 23, 24, and 25 ([Section 5.3](./tillr-graph-is-the-path.md#53-the-starting-rule-table)) so an owner-bound objection creates `cut -> gate run -> land attempt -> owner question` (or `owner question` directly on `empty`), routes cut gate refusals and cut conflicts back to the document-writing producer, surfaces `owner question` in "Needs you", and resumes the objector with the committed trunk answer after `take-in`. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp8
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestCutNode|TestOwnerQuestionNode'`
- **Criteria:**
  - **c1:** Policy rule rows 13 and 23–25 create and route `cut` (`cut`, `empty`, `conflict`), `gate run` (no take-in, no judge), `land attempt` (`early`), and `owner question` (`answered`) nodes over `internal/earlycut`.
  - **c2:** An item enters "Needs you" only once its `owner question` node is ready/active (after early landing or `empty`), and an answered question committed on the trunk triggers `take-in` and resumes the objector with the answer text.
  - **c3:** Tests verify the full `objection(owner) -> cut -> gate -> land -> owner question -> take-in -> resume` graph lifecycle, `TestArchitecture` passes, and `just pack-sync` is clean.

### Task gp15: Add the queue planner (mechanical inter-item edges and `queue plan` node)

Execute [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 15 ([Section 8.1](./tillr-graph-is-the-path.md#81-the-queue-planner), [`D-GP13`](./tillr-graph-is-the-path.md#decision-ledger), [`OQ-GP4`](./tillr-graph-is-the-path.md#OQ-GP4)):
- Extend `graphstore.QueueEdge` ([`tools/tillr/graphstore/requests.go`](../../tools/tillr/graphstore/requests.go), serialized in `gs_queue.edges` and returned by `ReadQueue`) with optional provenance fields `Reason string` (`json:"reason,omitempty"`), `Node NodeID` (`json:"node,omitempty"` - the `queue plan` or item node that added the edge), and `Author string` (`json:"author,omitempty"` - e.g., `"authored"` or `"mechanical"` when added outside a node), keeping the existing `From` -> `To` direction (`To` does not start until `From` is finished per `heldByEdge` in [`tools/tillr/graphstore/ready.go`](../../tools/tillr/graphstore/ready.go)). Update `CheckQueueChange` and `ApplyQueueChange` (`tools/tillr/graphstore/ready.go`) to match duplicates and removals by `(From, To)` pair and refuse removing authored edges (or edges not added by a `queue plan` node) from a `queue plan` proposal, updating `tools/tillr/graphstore/storetest/`.
- Create `tools/tillr-drain/internal/queueplan/` (with `doc.go` `// tillr-arch:` header) implementing the pure mechanical inter-item edge function (authored dependencies, cross-item objections, design-answer affected items, filed defect items) and the event-triggered `queue plan` node (cross-item conflict, item-naming objection, or owner request - never at intake or on a timer), enforcing read/write bounds (no node edits, no cancelling running work, no cycles, premise-checked edges, written reason and node/author provenance on every edge) via [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9f, gp12a
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/queueplan/... && go -C tools/tillr-drain test ./drain -run 'TestQueuePlan'`
- **Criteria:**
  - **c1:** `graphstore.QueueEdge` persists `Reason`, `Node`, and `Author` provenance in `gs_queue.edges` (returned by `ReadQueue`), and `tools/tillr-drain/internal/queueplan` derives mechanical inter-item `From` -> `To` edges purely from definitions in force and queue facts without using path lists.
  - **c2:** `queue plan` nodes trigger only on cross-item events (never at intake or on a timer), constrain only future claims, and `graphstore` refuses any proposal that touches item nodes, edits definitions, drops authored edges (or edges not added by a `queue plan` node), or creates cycles.
  - **c3:** `graphstore` conformance tests plus unit and drain tests verify edge provenance persistence, mechanical edges, event triggers, and refusal of out-of-bounds proposals; `TestArchitecture` and `just pack-sync` pass.

### Task gp15b: Render inter-item edges with reason and provenance on the Observatory queue page

Execute the queue-page inter-item edge slice of [Section 11](./tillr-graph-is-the-path.md#11-the-view) (designer engineering decision, 2026-12-16; the owner may overturn it) in [`tools/tillr-view/`](../../tools/tillr-view/): project `graphstore.Queue.Edges` (`QueueEdge` carrying `From`, `To`, and the `Reason`, `Node`, and `Author` provenance fields persisted by `gp15`, read via `ReadQueue`) into the Observatory queue API and render them on the Observatory queue page ([`tools/tillr-view/web/src/components/ItemsPasses.tsx`](../../tools/tillr-view/web/src/components/ItemsPasses.tsx) and [`tools/tillr-view/web/src/components/DependencyGraph.tsx`](../../tools/tillr-view/web/src/components/DependencyGraph.tsx)) beside the trunk panel. Run `just format` and `just pack-sync`.

- **After:** gp12e, gp15
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test ./... && (cd tools/tillr-view/web && { [ -d node_modules ] || npm ci --no-audit --no-fund; } && npm run typecheck && npm run test)`
- **Criteria:**
  - **c1:** `tools/tillr-view` API endpoints project `graphstore.Queue.Edges` (`From`, `To`, `Reason`, `Node`, `Author` from `ReadQueue`) alongside authored dependencies.
  - **c2:** The Observatory queue page renders inter-item edges showing each edge's `reason` and the adding `node` or `author` provenance.
  - **c3:** `tools/tillr-view` Go and frontend tests pass, and `just pack-sync` is clean.

### Task gp17: Cut and early-land every design answer's changed documents via graph nodes

Execute [Section 13](./tillr-graph-is-the-path.md#13-migration-order) Step 17 ([`OQ-GP6`](./tillr-graph-is-the-path.md#OQ-GP6), R11): implement policy rule rows 26 and 27 ([Section 5.3](./tillr-graph-is-the-path.md#53-the-starting-rule-table)) in `tools/tillr-drain/internal/graphpolicy/` and [`tools/tillr-drain/`](../../tools/tillr-drain/) so every `design answer` node ending `answered` on a build item triggers an asynchronous `cut -> gate run -> land attempt` (`early`) chain for its changed documents without holding the objector's `resume` (row 12), serializing cuts per item, cancelling unstarted cuts on final submission, and routing cut repairs/reverts (row 22) without delaying active build work. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp12c, gp14
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... && go -C tools/tillr-drain test ./drain -run 'TestDesignAnswerEarlyCutGraph'`
- **Criteria:**
  - **c1:** Policy rule rows 26 and 27 schedule `cut -> gate run -> land attempt` (`early`) when a `design answer` ends `answered` with changed `document_paths`, while releasing the objector's `resume` (row 12) immediately in parallel.
  - **c2:** At most one cut gates/lands per item at a time, unstarted cuts cancel when the deliverable submits, and gate refusals, conflicts, or reverts (row 22) on an early cut route back to the designer session without interrupting a running writer.
  - **c3:** Tests verify parallel objector resume + early cut, sequential cut serialization, and row 22 revert recovery; `TestArchitecture` and `just pack-sync` pass.

### Task gp18: Implement policy rule rows 14 and 15 for cross-item and tooling objections

Execute [Section 5.3](./tillr-graph-is-the-path.md#53-the-starting-rule-table) policy rule rows 14 and 15 (designer engineering decision, 2026-12-16; the owner may overturn it) across [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/), [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/), `tools/tillr-drain/internal/queueplan/`, and [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/):
- **Rule row 14 (objection naming another item):** in `objection()` ([`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go)), when `<this-item>` objects naming `<named-item>`, emit a typed queue-edge request `graphstore.QueueEdge{From: <named-item>, To: <this-item>, Reason: ..., Node: n.ID}` (holding `To` until `From` finishes, matching `heldByEdge` in [`tools/tillr/graphstore/ready.go`](../../tools/tillr/graphstore/ready.go)) alongside `WaitItem` while `<named-item>` is absent from `Facts.ItemsLanded` (fact kind `"item-landed"` in `graphpolicy.FactKinds`), and once `<named-item>` appears in `Facts.ItemsLanded`, splice `KindTakeIn` (when `Facts.TrunkMoved` holds) followed by `KindResume` of the objector.
- **Rule row 15 (objection naming `"tooling"`):** in `objection()` (`internal/graphpolicy/policy.go`), emit a defect-item intake request and a queue-edge request `graphstore.QueueEdge{From: <defect-item>, To: <this-item>, Reason: ..., Node: n.ID}` alongside `WaitTooling` naming `<defect-item>` while `<defect-item>` is absent from `Facts.ItemsLanded`, and once `<defect-item>` appears in `Facts.ItemsLanded`, splice `KindTakeIn` (when `Facts.TrunkMoved` holds) followed by `KindResume` of the objector.
- Add queue-edge helper(s) on `graphwire.Writer` over `graphstore.Store.ChangeQueue` and wire deduplicated tooling defect-item filing via `Writer.CreateDefectItem` ([`tools/tillr-drain/internal/graphwire/queue.go`](../../tools/tillr-drain/internal/graphwire/queue.go)) through intake in `internal/graphwire/`, `internal/queueplan/`, and `drain/`. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp12b, gp15
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/... ./internal/queueplan/... && go -C tools/tillr-drain test ./drain -run 'TestPolicyRow14|TestPolicyRow15'`
- **Criteria:**
  - **c1:** Policy rule row 14 emits a `QueueEdge{From: <named-item>, To: <this-item>}` request (with `Reason` and `Node` provenance) for an objection naming another item, waits via `WaitItem` while `<named-item>` is absent from `Facts.ItemsLanded`, and adds `take-in` + `resume` of the objector once `<named-item>` appears in `Facts.ItemsLanded`.
  - **c2:** Policy rule row 15 files a deduplicated defect item through intake via `Writer.CreateDefectItem` for an objection naming `"tooling"`, records `QueueEdge{From: <defect-item>, To: <this-item>}` in `graphstore`, waits via `WaitTooling` with the defect item as mover, and adds `take-in` + `resume` of the objector once `<defect-item>` appears in `Facts.ItemsLanded`.
  - **c3:** Table fixtures in `internal/graphpolicy` plus drain integration tests (`TestPolicyRow14`, `TestPolicyRow15`), `TestArchitecture`, and `just pack-sync` pass.

### Task gp19: Support foreign definition policy hooks and double-evaluation purity checks

Execute [Section 5.6](./tillr-graph-is-the-path.md#56-another-definition-supplies-its-own) (designer engineering decision, 2026-12-16; the owner may overturn it) across [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/), [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/), [`tools/tillr/definition/`](../../tools/tillr/definition/), and the definition check surface:
- Invoke an external policy program declared by a non-default definition in the extension-point hook shape ([`tillr-core-and-git-landing.md#5-the-extension-points`](./tillr-core-and-git-landing.md#5-the-extension-points)), passing the serialized item graph and permitted `Facts` JSON and reading back a `(Transformation, []Wait)` payload.
- Apply every foreign policy transformation exclusively through [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) `Store.Transform` so all ten [Section 4.3](./tillr-graph-is-the-path.md#43-what-the-store-refuses) fog-of-war checks refuse invalid foreign transformations without mutating the graph.
- In `tillr-drain loop --check`, run each `graph_policy_fixtures` input through the `graph-policy` hook **twice** and check both decoded answers against each other and `want`, using the comparison and refusal rules in [Section 5.6](./tillr-graph-is-the-path.md#56-another-definition-supplies-its-own). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

**Restore the earlier build and finish its Section 5.6 gaps** (designer's decision answering `conflict-run-item-tillr-graph-is-the-path-gp19-a14-n1`, 2026-12-26; amended 2026-12-27 after `item-tillr-graph-is-the-path-gp19` tripped `retry-circuit-breaker` on `a27-n2`; the owner may overturn it):
- **Restore `80b0fb02` [unlanded] and resolve its one trunk add/add conflict.** `gp27` already landed in `77479636` (`fix(gate): move dst-invariants check to heavy tier`), so `gp19` no longer waits on `gp27` or `gate-budget`. Cherry-pick `80b0fb02` [unlanded] onto the lane's own branch (or build from [Section 5.6](./tillr-graph-is-the-path.md#56-another-definition-supplies-its-own) if Git no longer has it). Trunk commit `7be70e61` independently added `tools/tillr/tlog/edge_inputs_test.go` and its pack mirror, so keep trunk's version of those two files when resolving the add/add conflict.
- **Close the Section 5.6 gaps in `80b0fb02` [unlanded] before verifying:**
  - In `tools/tillr-drain/drain/hooks.go` (`foreignJSONEqual`), compare decoded typed values (treating only omitted optional fields as equal to their zero values) rather than recursively stripping every zero-valued object member and coercing integers through `float64`, and verify the `describe` advertisement maps `"graph-policy"` to `[]`.
  - Centralize foreign hook selection on `graphwire.Writer` across all policy-evaluation paths (`Apply`, `RecordGateRefusal`, `Advance`), not only `Loop.recordGraphEnding` with empty `Facts{}` and discarded waits, and surface runtime faults and waits (reporting the hook and failure with `tooling` as mover without falling back to native `graphpolicy.Evaluate`).
  - Ignore the superseded prior-generation `a3` mechanic diagnosis (`60cbe49a` [unlanded], which used `graph_policy.fixtures` and `lintCharterHooks`); follow HEAD's [Section 5.6](./tillr-graph-is-the-path.md#56-another-definition-supplies-its-own) (`graph_policy_fixtures` and `tillr-drain loop --check`).
- **Do not change `tools/gate/` here.** Gate code lands alone by owner ruling ([`I3`](../reference/gate/owner-rulings.md#I3)).

- **After:** gp3, gp27
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/... ./drain -run 'TestForeignPolicy' && go -C tools/tillr test ./definition/... ./watch/... -run 'TestForeignPolicy|TestLintCharter'`
- **Criteria:**
  - **c1:** A definition declaring an external policy hook program is invoked in the definition hook shape with item graph + permitted `Facts` JSON and returns a `(Transformation, []Wait)` response that is validated and applied through `tools/tillr/graphstore` `Store.Transform` (enforcing all ten Section 4.3 refusal checks).
  - **c2:** The definition check evaluates every fixture twice and refuses a mismatched, invalid, or incorrect response with the fixture and failure named. JSON object order and whitespace alone do not cause refusal.
  - **c3:** `TestForeignPolicy` tests cover valid foreign transformations, store-refused foreign transformations, and non-deterministic double-evaluation refusal; `TestArchitecture` and `just pack-sync` pass.

### Task gp20: Schedule ready graph nodes in Section 6 nearest-to-done order and enforce open-seat / rung-free policy

Execute [Section 6](./tillr-graph-is-the-path.md#6-scheduling), [`D-GP6`](./tillr-graph-is-the-path.md#decision-ledger), `D-IG13` ([Section 12.1](./tillr-graph-is-the-path.md#121-the-item-graph-ledger)), and `D-PT1` / `D-PT3` / `D-PT6` ([Section 12.2](./tillr-graph-is-the-path.md#122-decisions-in-other-documents)) (designer engineering decision, 2026-12-16; the owner may overturn it) across `tools/tillr-drain/internal/fogdispatch/`, [`tools/tillr-drain/internal/dispatchorder/`](../../tools/tillr-drain/internal/dispatchorder/), [`tools/tillr-drain/internal/policy/`](../../tools/tillr-drain/internal/policy/), [`tools/tillr-drain/workflow/`](../../tools/tillr-drain/workflow/), and [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/):
- Implement the [Section 6](./tillr-graph-is-the-path.md#6-scheduling) nearest-to-done scheduling order across ready graph node kinds when ready nodes exceed resources: owner-awaited (`express`) work first outside the ordinary running-agent limit (`D-IG10`), `proof` and mechanic nodes placed per [Section 8.2](./tillr-graph-is-the-path.md#82-proof-and-a-red-trunk), then `land attempt` > `gate run` > `join` and `judge` > `take-in` > `resume` and `backend move` > `design answer` > `rewrite` and `triage` > first nodes of items not yet started (by rank), with a deterministic stable tie-break.
- Audit and enforce open policy-declared seats (`D-GP6`, `D-IG13`, `D-PT1`) end-to-end across `workflow/`, `graphstore.Policy.Seats`, and `fogdispatch/` (removing any residual hardcoded closed seat allowlist so any seat declared in the backend policy is accepted and any undeclared seat is refused at load/claim time), and preserve rung-free seat routing (`D-PT3`, `D-PT6`: keeping `CheckEscalate` refusal of non-empty `escalate` entries in `internal/policy/seat_escalation.go` and allowing a `design answer` diagnosis ending to name a stronger seat directly). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9a, gp12c
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/dispatchorder/... ./internal/policy/... ./internal/fogdispatch/... -run 'TestNearestToDone|TestOpenSeat|TestPolicyCheckRejectsNonEmptyEscalate'`
- **Criteria:**
  - **c1:** When ready graph nodes exceed resources, `internal/fogdispatch` / `internal/dispatchorder` schedules them in exact [Section 6](./tillr-graph-is-the-path.md#6-scheduling) nearest-to-done order (express outside ordinary limit, proof/mechanic per Section 8.2, then `land attempt` > `gate run` > `join`/`judge` > `take-in` > `resume`/`backend move` > `design answer` > `rewrite`/`triage` > unstarted first nodes by rank) with a deterministic stable tie-break.
  - **c2:** Templates, rule tables, `graphstore` checks, and `fogdispatch` accept any seat declared in the backend policy and refuse undeclared seats with zero hardcoded closed seat allowlists (`D-GP6`, `D-IG13`, `D-PT1`), and tiering rungs stay removed (`D-PT3`, `D-PT6`) with diagnosis endings able to name a stronger seat directly.
  - **c3:** `TestNearestToDone`, `TestOpenSeat`, `TestPolicyCheckRejectsNonEmptyEscalate`, `TestArchitecture`, and `just pack-sync` pass.

### Task gp21: Detect repeated identical item-node exceptions, file a tooling defect item, and wait on it

Execute the item-node repeated-exception rule of [Section 7](./tillr-graph-is-the-path.md#7-what-stops-repetition) (designer engineering decision, 2026-12-16; the owner may overturn it) across [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/), [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/), and [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/):
- When a `fixed` (running/resumed) item node logs a `NoteException` whose normalized observation matches an earlier `NoteException` recorded on that same node, record no ending and add no new node; instead, file one deduplicated defect item through intake via `Writer.CreateDefectItem` ([`tools/tillr-drain/internal/graphwire/queue.go`](../../tools/tillr-drain/internal/graphwire/queue.go)) carrying both exception records, record the filed defect item id on that running node via a `NoteRecord` in [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) (respecting `ReasonEdgeConstrains`, which forbids adding an inter-item `QueueEdge` onto an item holding a `StateFixed` node), and derive a `WaitTooling` wait on that node naming the filed defect item as mover while every other item proceeds (`R6`).
- While the filed defect item is absent from `Facts.ItemsLanded` (fact kind `"item-landed"` in `graphpolicy.FactKinds`), the dispatcher keeps that `fixed` node waiting instead of relaunching it; once the filed defect item appears in `Facts.ItemsLanded`, the derived wait clears and the same item node resumes under the same node identity. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9a, gp12b
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/... && go -C tools/tillr-drain test ./drain -run 'TestRepeatedItemNodeException'`
- **Criteria:**
  - **c1:** A second `NoteException` with the same normalized observation on an item node files one deduplicated defect item through intake via `Writer.CreateDefectItem` carrying both exception records without writing an ending, creating a new node, or violating `graphstore.ReasonEdgeConstrains`.
  - **c2:** The affected `fixed` item node waits via `WaitTooling` naming the filed defect item as mover while all other items continue draining, and resumes as the same node once that defect item appears in `Facts.ItemsLanded`.
  - **c3:** Unit and drain tests (`TestRepeatedItemNodeException`), `TestArchitecture`, and `just pack-sync` pass.

### Task gp22: Remove unreachable `when_outcome` shorthand fog nodes in `graphpolicy.Evaluate`

Execute [Section 3.5](./tillr-graph-is-the-path.md#35-edges) and `D-IG6` ([Section 12.1](./tillr-graph-is-the-path.md#121-the-item-graph-ledger)) for template `when_outcome` shorthand (designer engineering decision, 2026-12-16; the owner may overturn it) across [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/), [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/), and [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/):
- Carry each template edge's closed `WhenOutcome` shorthand (`""`, `"pass"`, `"fail"`, `"skip"` from `WorkflowEdge.WhenOutcome` in [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go)) when seeding fog nodes into [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/) as `graphstore.Edge.WhenOutcome` (`when_outcome` in graph JSON), without adding a general condition language, preserving existing fog-of-war refusal checks in `CheckTransform` ([`tools/tillr/graphstore/fog.go`](../../tools/tillr/graphstore/fog.go)) and `storetest`.
- In `graphpolicy.Evaluate` ([`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go)), when the kind and stated `Ending.Cause` of a done predecessor map to a different outcome than the fog node requires, using the table in [Section 3.5](./tillr-graph-is-the-path.md#35-edges), emit that fog node (and transitively any downstream fog nodes whose `EdgeAfter`/`EdgeInput` predecessors are all removed) in `Transformation.Remove` (with their fog edges in `Transformation.RemoveEdges`), applied atomically through `graphwire.Writer.Apply` / `graphstore.Store.Transform` so fixed nodes and recorded premises are never touched. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp3
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/... -run 'TestWhenOutcome'`
- **Criteria:**
  - **c1:** Template `when_outcome` shorthand (`"pass"`, `"fail"`, `"skip"`) is preserved through `graphpolicy.Seed` / `graphstore` persistence for fog nodes without introducing a general edge condition language.
  - **c2:** When a predecessor's ending makes a fog node's `when_outcome` impossible, `graphpolicy.Evaluate` removes that fog node and its unreachable fog dependents via `Transformation.Remove` / `RemoveEdges`, applied through `graphstore.Store.Transform` with idempotence and Section 4.3 premise protection preserved.
  - **c3:** `graphstore` and `TestWhenOutcome` unit/integration tests, `TestArchitecture`, and `just pack-sync` pass.

### Task gp23: Implement policy rule row 20 for ending requests to replace a later node in fog

Execute [Section 5.3](./tillr-graph-is-the-path.md#53-the-starting-rule-table) policy rule row 20, [Section 4.5](./tillr-graph-is-the-path.md#45-relation-to-the-item-graph-rulings) (`D-IG5`), and [`OQ-IG2`](../reference/tillr-item-graphs.md#why-its-this-way) ([Section 12.1](./tillr-graph-is-the-path.md#121-the-item-graph-ledger)) (designer engineering decision, 2026-12-16; the owner may overturn it) across [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/), [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/), [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/), and [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/):
- Extend `graphstore.Node` ([`tools/tillr/graphstore/graph.go`](../../tools/tillr/graphstore/graph.go)) with optional `MayReplace map[string][]string` (fixed at claim, populated from `WorkflowStage.MayReplace` in [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go)) and `graphstore.Ending` with an optional structured replacement request naming the target later fog node and tracked replacement workflow/nodes, keeping all ten [Section 4.3](./tillr-graph-is-the-path.md#43-what-the-store-refuses) checks (including promised outputs and tracked templates/commands) enforced in `CheckTransform`.
- Extend `graphpolicy.Transformation` ([`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go)) with `Replace []graphstore.Node` (forwarded into `graphstore.TransformRequest.Replace` by `graphwire.Writer.Apply`), and implement policy rule row 20 in `route()`: when a done node's ending carries a replacement request for a later node in fog, apply the replacement when the requesting node's `MayReplace` allows `(target, workflow)` and the target is a later `StateFog` node; when disallowed or refused by `graphstore`, leave the graph unchanged and record the refusal reason on the node/graph history. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9a
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./graphstore/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/graphwire/... && go -C tools/tillr-drain test ./drain -run 'TestPolicyRow20'`
- **Criteria:**
  - **c1:** `graphstore.Node.MayReplace` and structured replacement requests on `graphstore.Ending` round-trip through `tools/tillr/graphstore/`, and `graphpolicy.Transformation.Replace` forwards into `graphstore.TransformRequest.Replace`.
  - **c2:** Policy rule row 20 applies a permitted replacement of a later `StateFog` node (validated through `Store.Transform` against all Section 4.3 checks) and records the refusal while leaving the graph unchanged whenever `MayReplace` forbids the request or `Store.Transform` refuses it.
  - **c3:** Table fixtures in `internal/graphpolicy`, `graphstore` tests, `TestPolicyRow20`, `TestArchitecture`, and `just pack-sync` pass.

### Task gp24: Implement policy rule row 28 for `KindJoin` conflicts and retire the `graph_revisions` reconcile splice

Execute [Section 3.8](./tillr-graph-is-the-path.md#38-concurrent-writers-checkouts-and-the-join), [Section 5.3](./tillr-graph-is-the-path.md#53-the-starting-rule-table) policy rule row 28, and [`D-GP17`](./tillr-graph-is-the-path.md#D-GP17) (designer engineering decision, 2026-12-16; the owner may overturn it) across [`tools/tillr-drain/internal/graphpolicy/`](../../tools/tillr-drain/internal/graphpolicy/), `tools/tillr-drain/internal/fogdispatch/`, [`tools/tillr-drain/internal/graphwire/`](../../tools/tillr-drain/internal/graphwire/), and [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/):
- Implement policy rule row 28 in `route()` ([`tools/tillr-drain/internal/graphpolicy/policy.go`](../../tools/tillr-drain/internal/graphpolicy/policy.go)) for `graphstore.KindJoin`: when `KindJoin` ends `"joined"`, its downstream fog dependents (`verify`, `judge`, `gate run`, or dependent writers) become ready on the joined item-branch head; when `KindJoin` ends `"conflict"` (and row 19 identical-repeat diagnosis does not take precedence per `D-GP11`), add a conflict-reconcile `KindWork` node in fog (`Seat: "build"`, `Write: true`, `Rule: "row-28"`, `Premises: premiseOf(n.ID)`) wired after the conflicted `KindJoin` node and ahead of its downstream `EdgeAfter` fog dependents, carrying `<base>`, sibling node IDs and pinned commit SHAs on `refs/tillr/item-nodes/<item-id>/<node-key>`, and the conflicting non-mirror paths in its brief.
- Wire `KindJoin` claiming and execution into `internal/fogdispatch/` (recording stated endings `"joined"` or `"conflict"` in `graphstore` and dispatching the row-28 conflict-reconcile `KindWork` node on the primary item worktree from `<base>`) and retire the pre-Step-3 direct `workflow.SpliceReconcileStage` / `graph_revisions` (`rule = "join-conflict-reconcile"`) splice in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9a
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/graphpolicy/... ./internal/fogdispatch/... && go -C tools/tillr-drain test ./drain -run 'TestPolicyRow28|TestJoinConflictReconcile'`
- **Criteria:**
  - **c1:** Policy rule row 28 handles `KindJoin` `"joined"` (leaving downstream fog nodes ready) and `"conflict"` (splicing a `KindWork` conflict-reconcile fog node carrying `<base>`, sibling commit SHAs on `refs/tillr/item-nodes/<item-id>/<node-key>`, and conflicting paths ahead of downstream fog nodes, with row 19 taking precedence on identical repeats).
  - **c2:** `internal/fogdispatch/` claims and settles `KindJoin` nodes via stated `"joined"`/`"conflict"` endings and dispatches row-28 reconcile nodes on the primary item worktree, with the pre-Step-3 `workflow.SpliceReconcileStage` / `graph_revisions` splice retired from `drain/workflow.go`.
  - **c3:** Table fixtures in `internal/graphpolicy`, `TestPolicyRow28`, `TestJoinConflictReconcile`, `TestArchitecture`, and `just pack-sync` pass.

### Task gp25: Cut `tillr-drain plan` (`planFace`) over to `graphpolicy.Evaluate` and `fogdispatch`

Execute [Section 5.1](./tillr-graph-is-the-path.md#51-signature-and-properties), [Section 5.7](./tillr-graph-is-the-path.md#57-relation-to-the-successor-function), and `D-DS10` ([Section 12.2](./tillr-graph-is-the-path.md#122-decisions-in-other-documents)) (designer engineering decision, 2026-12-16; the owner may overturn it) in [`tools/tillr-drain/`](../../tools/tillr-drain/):
- Cut `planFace` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)) over from legacy `drain.Plan` to a read-only graph planning pass that opens the store read-only (`store.OpenRead`), reads item graphs, queue state, and facts from [`tools/tillr/graphstore/`](../../tools/tillr/graphstore/), evaluates `graphpolicy.Evaluate` per item to produce each item's `(Transformation, []Wait)`, and runs `internal/fogdispatch/` / `internal/dispatchorder/` to compute the Section 6 ready-node schedule that would follow - writing the result to `--output` without applying any transformation, claim, or store write.
- Document the graph-policy `plan` face output in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md). Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9f, gp20
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$|^TestPlan' && go -C tools/tillr-drain test ./internal/fogdispatch/...`
- **Criteria:**
  - **c1:** `tillr-drain plan` (`planFace` in `tools/tillr-drain/main.go`) evaluates `graphpolicy.Evaluate` and the `fogdispatch` Section 6 scheduler over a read-only store and emits each item's `(Transformation, []Wait)` and the resulting ready-node schedule.
  - **c2:** Running `tillr-drain plan` performs zero store mutations, transformations, or claims (`D-DS10`).
  - **c3:** `TestPlanFaceGraphPolicy` and existing `TestPlan*` tests in `tools/tillr-drain/main_test.go`, `internal/fogdispatch` tests, `TestArchitecture`, and `just pack-sync` pass.

### Task gp26: Remove workflow depth and size caps (`D-IG4`) while keeping path IDs and parent stages

Execute `D-IG4` ([Section 12.1](./tillr-graph-is-the-path.md#121-the-item-graph-ledger)) (designer engineering decision, 2026-12-16; the owner may overturn it) across [`tools/tillr/definition/`](../../tools/tillr/definition/) and [`tools/tillr-drain/`](../../tools/tillr-drain/):
- Delete workflow size-budget cap enforcement: remove `ReasonWorkflowSizeBudget` enforcement against `GraphPolicy.MaxExpandedNodes` (`graph_policy.max_expanded_nodes`) in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), remove `MaxExpandedNodes` from `definition.GraphPolicy` ([`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go), preserving `AllowDownstreamInsert` and `AllowAppendAfterFinished`), and remove `ReasonWorkflowSizeBudget` / `"workflow-size-budget"` from [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), [`tools/tillr-drain/drain/docintake_bridge.go`](../../tools/tillr-drain/drain/docintake_bridge.go), [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json), and [`tools/tillr-drain/contract/names/hold-reasons.txt`](../../tools/tillr-drain/contract/names/hold-reasons.txt).
- Confirm zero workflow depth or size caps remain in `tools/tillr-drain/workflow/` or `tools/tillr/graphstore/`, while preserving path IDs, parent-stage tracking, and uncapped size/depth reporting (`WorkflowSize`, `ExpansionDepth` in `tools/tillr-drain/workflow/workflow_check.go`), and replace `TestWorkflowSizeBudgetHoldsPlannedItem` in [`tools/tillr-drain/drain/graph_policy_test.go`](../../tools/tillr-drain/drain/graph_policy_test.go) with a test verifying large/deep expanded workflows are admitted without a cap. Respect `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **After:** gp9f
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition/... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./workflow/... ./internal/planner/... && go -C tools/tillr-drain test ./drain -run 'TestGraphPolicy|TestWorkflowSize'`
- **Criteria:**
  - **c1:** `ReasonWorkflowSizeBudget` / `"workflow-size-budget"` and `GraphPolicy.MaxExpandedNodes` (`max_expanded_nodes`) cap enforcement are removed from `tools/tillr/definition/` and `tools/tillr-drain/`, with no workflow depth or size cap remaining.
  - **c2:** Expanded workflow path IDs, parent-stage tracking, and uncapped `WorkflowSize` / `ExpansionDepth` metrics remain intact (`D-IG4`).
  - **c3:** Updated `TestGraphPolicy` / `TestWorkflowSize*` tests plus `tools/tillr/definition`, `workflow`, `internal/planner` tests, `TestArchitecture`, and `just pack-sync` pass.

### Task gp27: Move the `dst-invariants` gate check to the heavy tier so the fast budget fits its cap

Repair the trunk's `gate-budget` failure in [`tools/gate/checks/dst-invariants.json`](../../tools/gate/checks/dst-invariants.json) (designer's decision, 2026-12-26; the owner may overturn it). `gate-budget` adds up the `budget_ms` of every fast check and fails above 9,000 ms ([Budgets and the stall watchdog](../reference/gate.md#budgets-and-the-stall-watchdog)). On 2026-12-26, at `3685827a`, the fast declarations total 13,200 ms. Commit `054752e3` added `dst-invariants` to the fast tier at 5,000 ms; without it the total is 8,200 ms.

- **Change:** set `tier` to `heavy`, remove `budget_ms`, and add `timeout_ms: 3600000`, the value in [`go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json). Keep the check's id, command, scope and reads. As a heavy tree check it runs in the [after-merge proof](../reference/gate.md#after-merge-proof-and-the-green-pointer).
- **Why this check moves:** it runs tests from `tools/tillr-drain/drain`, and the owner's standing choice is to prove that whole package after the merge ([`D-GR56`](../reference/gate/owner-rulings.md#D-GR56)).
- **Rejected - a smaller `budget_ms`:** the check adds up declared costs ([`D-GR11`](../reference/gate/decisions-checks-and-verdicts.md#D-GR11)), and no measurement supports a smaller figure. A wider selection that includes these tests took 319.994 s on 2026-12-23 ([replay record](../reference/reliability-rc1-replay-record.md#verification-checks)).
- **Rejected - a higher cap:** the cap bounds what every candidate pays, and moving this one check already brings the total under it.
- **Land it alone.** Change no file outside `tools/gate/` ([`I3`](../reference/gate/owner-rulings.md#I3)).

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `tools/gate/repo-gate gate-budget tools/gate/checks && go -C tools/gate test ./...`
- **Criteria:**
  - **c1:** `tools/gate/checks/dst-invariants.json` declares `tier: heavy` with `timeout_ms` and no `budget_ms`, and its id, command, scope and reads are unchanged.
  - **c2:** `tools/gate/repo-gate gate-budget tools/gate/checks` exits 0, with the 9,000 ms cap and every other check's `budget_ms` unchanged.
  - **c3:** The `tools/gate` Go tests pass, and the change touches no file outside `tools/gate/`.
