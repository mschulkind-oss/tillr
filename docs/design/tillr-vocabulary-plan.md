---
title: "One word per thing: the vocabulary of tillr's items, nodes, runs, sessions and worktrees - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-23
planning-actions: none
depends-on:
  - tillr-vocabulary.md
summary: "Reconciles the five Section 9 resource-and-view slices against the tree: the running-agent limit, item-owned worktrees, worktree bounds, Running work view, and parallel-writer joins are built, so v1 through v5 are retired by reconciliation. The remaining work is the OQ-VO6 derived proven mark, the later stored proven lifecycle, the OQ-VO4 charter terminology cutover in code and non-design docs, and post-landing design-doc reconciliation."
next: "Build v6 to derive proven from the green pointer and landing evidence without changing stored item state, then v7 to add the stored proven state, v8 to make charter canonical in code and non-design docs while retaining definition aliases, and v9 on the design seat to reconcile docs/design/ once v8 lands."
---

# One word per thing: the vocabulary of tillr's items, nodes, runs, sessions and worktrees - implementation plan

**Design:** [`tillr-vocabulary.md`](./tillr-vocabulary.md)
**Tree surveyed at:** `7f54f473a83e87924618238f197de811394f85e2`

[`OQ-VO1`](./tillr-vocabulary.md#OQ-VO1), [`OQ-VO2`](./tillr-vocabulary.md#OQ-VO2), [`OQ-VO4`](./tillr-vocabulary.md#OQ-VO4), [`OQ-VO5`](./tillr-vocabulary.md#OQ-VO5), [`OQ-VO6`](./tillr-vocabulary.md#OQ-VO6), and the `R-VO` rows are owner rulings. The `D-VO` rows and the task cuts, cancellation reconciliations, interfaces, and verification commands below are the designer's engineering decisions; the owner may overturn them.

The parent design's five [Section 9](./tillr-vocabulary.md#9-drafted-items) slices are represented on this tree and marked built. The dependency design [`tillr-graph-is-the-path-plan.md`](./tillr-graph-is-the-path-plan.md) records the same five ahead-of-migration slices, and the tree contains their current evidence: `--max-agents` and `--lanes` alias handling, item-owned worktree roots and collection, worktree budgets, the Observatory's Running work projection, and per-node writer checkouts with `join`. Tasks `v1` through `v5` therefore remain in this plan only as explicit cancellation reconciliations so plan synchronization does not re-queue already-built behavior.

## Ground truth on HEAD

- **Running-agent limit:** [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) exposes `--max-agents` and the `--lanes` alias; [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go) persists and applies the limit; [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) names `agent-limit`; and [`tools/tillr-drain/drain/running_agents_test.go`](../../tools/tillr-drain/drain/running_agents_test.go) covers agent-slot counting, movers, parallel readers, command exclusions, and owner-awaited work.
- **Item-owned worktrees and collection:** [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), the item path in `tools/tillr-drain/drain/stage.go`, and the item pin/branch helpers implement resource ownership by item while retaining the legacy lane-root names as aliases.
- **Count and disk bounds:** [`tools/tillr-drain/internal/worktreebudget/`](../../tools/tillr-drain/internal/worktreebudget/) measures item and node worktrees plus scratch; collection and restoration are wired through the drain rather than a fixed numbered pool.
- **Running work view:** [`tools/tillr-view/`](../../tools/tillr-view/) has the current running-work projection and tests for its count, liveness, node, and glossary surfaces; the compatibility lane route remains for stored records.
- **Parallel writers and join:** the workflow layer accepts explicit piece dependencies, stages node-owned checkouts, pins sibling commits, and joins them before later workflow nodes. The behavior is described and tracked in [`tillr-graph-is-the-path-plan.md`](./tillr-graph-is-the-path-plan.md) rather than duplicated here as another active migration.
- **Still owed:** the view has `landed, proof pending` for landing calls in [`tools/tillr-view/landing_calls.go`](../../tools/tillr-view/landing_calls.go), but the ordinary item's lifecycle still treats stored `landed` as finished. The built-in charter in [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json) and its tracked copy in [`config/tillr/charters/git-lean/definition.json`](../../config/tillr/charters/git-lean/definition.json) have no stored `proven` state. The store accepts the preferred `--charter` flag alongside the retained `--definition` alias, but the canonical store face, record and meta keys still say `definition` in [`tools/tillr-store/`](../../tools/tillr-store/) and [`tools/tillr/definition/`](../../tools/tillr/definition/).
- **Live proof-failure path:** [`HeavyRunner.Run`](../../tools/tillr-drain/heavyrun/heavy.go) judges the current trunk tip. A failed proof is recorded at that tested tip; settlement calls `repairHeavyRun`, whose active decoupled-heavy branch files deduplicated targeted fix-forward repairs at `HEAD` (and the retained `fixHeavyChecks` fallback links an actionable open repair before filing one). The proof does not bisect historical commits, select a culprit, revert a landing, or move the provisionally landed item back to `in-queue`: `FindFirstRed` and `SearchFirstRed` no longer exist, historical `drain.revert` and attribution state are read-only compatibility data, and an explicitly invoked gated revert remains a **separately planned ability, not a shipped command**, as [drain-suite trunk recovery](../reference/drain-suite-trunk-recovery.md#heavy-proof-attribution-tip-fixers-and-open-item-linking), the [mechanic escalation plan](./tillr-mechanic-escalation-plan.md), and the [proof-repair ruling](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) specify.

## Tasks

### Task v1: Replace the fixed lane pool with the running-agent limit

The Section 9 Slice 1 behavior is built on this tree. `--max-agents` is the preferred loop and scale setting, `--lanes` remains accepted as an alias, capacity waits use `agent-limit`, command nodes do not consume agent slots, and owner-awaited work runs outside the ordinary limit without reserved directories.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Cancelled by ruling:** `docs/design/tillr-vocabulary.md#D-VO6` - designer's reconciliation at the surveyed tree: the running-agent-limit behavior described by [Section 3.5](./tillr-vocabulary.md#35-what-limits-how-many-agents-run-at-once) is present in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go), and [`tools/tillr-drain/drain/running_agents_test.go`](../../tools/tillr-drain/drain/running_agents_test.go), leaving no repository diff for this slice.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Test.*RunningAgent|TestMaxAgentsFlagAndScaleAlias|TestParallelReadOnlyAgentsRespectRunningAgentLimitOneByOne'`
- **Criteria:**
  - **c1:** Satisfied on the tree: the loop and `scale` expose `--max-agents`, retain `--lanes` as an alias, reject disagreement, and persist the machine-local target.
  - **c2:** Satisfied on the tree: ordinary agent nodes stop at the limit with `agent-limit`, the wait names running agents as its mover, and command executions do not consume a slot.
  - **c3:** Satisfied on the tree: owner-awaited/express work has no numbered reserved pool and proceeds outside the ordinary limit under the settled express-cap rules.

### Task v2: Move worktree and scratch ownership from lanes onto items

The Section 9 Slice 2 lifecycle is built. Sequential nodes share an item-owned checkout and scratch, the store pins the item branch, ended-item collection retains records and pins, and the legacy lane-root surface remains a compatibility path.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** v1
- **Cancelled by ruling:** `docs/design/tillr-vocabulary.md#D-VO5` - designer's reconciliation at the surveyed tree (also satisfying [`R-VO4`](./tillr-vocabulary.md#R-VO4)): item paths, item pins, preservation, and collection are implemented in [`tools/tillr-drain/drain/stage.go`](../../tools/tillr-drain/drain/stage.go), [`tools/tillr-drain/drain/ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go), and [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), leaving no repository diff for this slice.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Test.*(ItemWorktree|EndedItem|Collect.*Worktree|Restore.*Worktree)'`
- **Criteria:**
  - **c1:** Satisfied on the tree: a sequential item's working checkout is derived from the item id and its branch head is pinned independently of the checkout.
  - **c2:** Satisfied on the tree: ending an item collects its worktree and scratch while retaining its branch/ref, records, logs, and sessions; running or interrupted work is not collected.
  - **c3:** Satisfied on the tree: `--lane-root` and `TILLR_LANE_ID` continue to name compatibility surfaces without restoring the fixed-pool scheduler.

### Task v3: Bound idle worktrees and scratch by count and disk

The Section 9 Slice 3 resource bounds are built. Item and node worktrees are measured with their scratch, idle resources are collected under the configured bound, and an at-bound item with no collectable checkout waits rather than failing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** v2
- **Cancelled by ruling:** `docs/design/tillr-vocabulary.md#D-VO10` - designer's reconciliation at the surveyed tree (also satisfying [`OQ-VO2`](./tillr-vocabulary.md#OQ-VO2)): measurement and collection are implemented in [`tools/tillr-drain/internal/worktreebudget/`](../../tools/tillr-drain/internal/worktreebudget/), [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), and their focused tests, leaving no repository diff for this slice.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/worktreebudget/... -run 'Test.*(Budget|Measure|Collect|Restore)' && go -C tools/tillr-drain test ./drain -run 'Test.*(WorktreeBudget|WorktreeCollect|WorktreeRestore)'`
- **Criteria:**
  - **c1:** Satisfied on the tree: count and byte budgets include primary worktrees, per-node writer checkouts, and scratch, with settings rather than fixed code constants controlling the bounds.
  - **c2:** Satisfied on the tree: collection uses the ended-item, owner/other-item wait, then least-recently-used order from [Section 3.3](./tillr-vocabulary.md#33-the-life-of-a-worktree), and preserves an in-use or interrupted checkout.
  - **c3:** Satisfied on the tree: restoration reuses the item-derived path and pinned head; when all bounded worktrees are in use, dispatch waits and exposes a concrete running-node mover.

### Task v4: Replace the Observatory's lane surfaces with running work

The Section 9 Slice 4 view is built. Current work is shown as running nodes against the running-agent limit, resource totals describe worktrees and scratch, node execution detail belongs on the item graph, and legacy lane records remain reachable only as compatibility data.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** v3
- **Cancelled by ruling:** `docs/design/tillr-vocabulary.md#D-VO16` - designer's reconciliation at the surveyed tree (also satisfying [`D-VO3`](./tillr-vocabulary.md#D-VO3) and `D-VO12`): the running-work and item-node projections are present under [`tools/tillr-view/`](../../tools/tillr-view/) and the legacy lane route remains explicitly secondary, leaving no repository diff for this slice.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Test.*(RunningWork|Running|ItemGraph|Glossary|LaneRoute)'`
- **Criteria:**
  - **c1:** Satisfied on the tree: the Observatory identifies `R of L running`, reports owner-awaited work separately, and does not invent idle pool slots from retained worktrees.
  - **c2:** Satisfied on the tree: Home and the item detail show node-level kind, seat, backend, liveness, elapsed work, action, and execution records on the graph.
  - **c3:** Satisfied on the tree: the glossary and labels use run, node, path, session, wait, and worktree with the settled meanings while preserving `#/lane/<id>` only as a stored-record route.

### Task v5: Run planned parallel writers in isolated checkouts and join them

The Section 9 Slice 5 writer topology is built on the pre-policy-function executor and is owned in implementation detail by the graph design plan. Omitted piece ordering stays sequential; explicit independent writers run in per-node checkouts; a built-in join folds committed sibling trees onto the item branch, resolves generated mirror-only conflicts mechanically, and routes source overlap to reconciliation without discarding either commit.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** v4
- **Cancelled by ruling:** `docs/design/tillr-vocabulary.md#D-VO15` - designer's reconciliation at the surveyed tree (also satisfying [`R-VO3`](./tillr-vocabulary.md#R-VO3), [`D-VO19`](./tillr-vocabulary.md#D-VO19), and [`D-VO20`](./tillr-vocabulary.md#D-VO20)): the behavior is implemented and covered by [`tillr-graph-is-the-path-plan.md`](./tillr-graph-is-the-path-plan.md)'s ahead-of-migration Slice 5, so this companion plan carries no duplicate active build.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./workflow/... -run 'Test.*(Piece|Join|Parallel)' && go -C tools/tillr-drain test ./drain -run 'Test.*(ParallelWriter|Join|FencePaths)'`
- **Criteria:**
  - **c1:** Satisfied on the tree: piece ordering remains backward-compatible, with omitted `after` serializing writers and explicit disjoint dependencies enabling parallel writer nodes.
  - **c2:** Satisfied on the tree: concurrent writers commit from isolated node worktrees to disjoint pinned refs, and resource measurement, preservation, boundary checks, and collection recognize those paths.
  - **c3:** Satisfied on the tree: join preserves every sibling commit, folds mirror-only regeneration mechanically, and turns an overlapping source join into an explicit reconcile writer or an identical-repeat design objection.

### Task v6: Derive the proven mark from landing evidence and the green pointer

Add the read-only, no-schema-change half of [`OQ-VO6`](./tillr-vocabulary.md#OQ-VO6): a final landing is shown as **landed, proof pending** while its commit is absent from `refs/tillr/green`, and as **proven** when a stored landing for that item is contained in the proved commit with no later revert removing it. Keep the item row in its stored `landed` state and release dependent work at landing, as settled by the ruling. The derived mark applies to status, snapshot, item detail, and finished/draining grouping, while early landings and calls remain separately labeled.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** v4
- **Creates:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Test.*(Proven|ProofPending|LandingCall)' && go -C tools/tillr-drain test ./drain -run 'Test.*(LandingProven|LandingCallLifecycle)'`
- **Criteria:**
  - **c1:** Status and snapshot projections in [`tools/tillr-view/status_store.go`](../../tools/tillr-view/status_store.go) and [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) derive proven only from the final landing's recorded trunk commit, ancestry in `refs/tillr/green`, and unreverted landing evidence; an unreadable green pointer or missing landing evidence stays unknown, not proven or failed.
  - **c2:** Item and landing-call views distinguish provisional `landed, proof pending` from proven, use the derived mark in draining/finished categories and counts, and continue to treat early landings as cuts rather than the item's final proof.
  - **c3:** The projection changes no store schema or item state, dependencies still become dispatchable when the final landing lands, and focused CLI/API/UI tests prove the transition from proof pending to proven and the non-transition on an unproved tip.

### Task v7: Persist the proven item state after the derived mark is stable

After v6 has proved the read semantics, add `proven` to the Git-landing lifecycle and make it the item's stored ending once a proof has passed on a trunk commit containing the final landing. Preserve the charter's `landed -> in-queue` transition for the separately planned, explicitly invoked operator/mechanic-gated revert ability, historical-store decoding, and explicit reopen, but do not treat that edge as an automatic response to an ordinary proof failure. The live failure path proves the tip and routes through `repairHeavyRun` to deduplicated fix-forward repair or flake quarantine while the original item remains provisionally `landed`. It performs no historical bisection and never selects a culprit for automatic revert. Task v7 does not ship the recovery command and does not restore proof-time attribution, revert dispatch, or automatic reopen; any implementation of the recovery ability remains the separate mechanic-plan task, while restoring any automatic proof-time action requires another explicit plan task with its own trigger, safety, repair, and regression criteria.

- **Seat:** `tricky`
- **Workflow:** `single-worker@v1`
- **After:** v6
- **Creates:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition/... -run 'Test.*(GitLean|Definition|State)' && go -C tools/tillr-drain test ./drain -run 'Test.*(Proven|Proof|RepairHeavy|HeavyChecks|Landed)' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** The tracked and embedded Git-landing charter definitions ([`config/tillr/charters/git-lean/definition.json`](../../config/tillr/charters/git-lean/definition.json) and [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json)) declare `proven`, allow the proof transition from provisional `landed`, and preserve `landed -> in-queue` as a valid transition for the separately planned operator/mechanic-gated revert ability, historical-store decoding, or explicit reopen; the edge does not make that unshipped recovery ability or reopen automatic on proof failure, and an already-proven item is never reopened by a revert.
  - **c2:** Proof settlement in [`tools/tillr-drain/`](../../tools/tillr-drain/) atomically moves an item's final landing from `landed` to `proven` only when the proved green commit contains it. A failed tip proof follows the live `repairHeavyRun` path: it routes to deduplicated fix-forward repair or flake-quarantine handling and leaves the original item provisionally `landed`, without historical bisection, culprit selection, revert dispatch, or automatic reopen; focused tests pin those exclusions and the unchanged charter edge.
  - **c3:** Dependency readers, terminal views, split checks, cleanup, and migration readers in [`tools/tillr-view/`](../../tools/tillr-view/) and [`tools/tillr-drain/`](../../tools/tillr-drain/) accept both landed-as-release-point and proven-as-finished without treating an unreverted provisional landing as finished; the charter transition, pack mirrors, repair routing, and focused proof-settlement tests pass. Implementing explicit gated revert remains the separate mechanic-plan task; any later proof-time attribution or automatic revert/reopen is separately planned and implemented rather than inferred from the retained charter edge.

### Task v8: Make charter the canonical public word while retaining definition aliases

Finish the code and non-design documentation half of [`OQ-VO4`](./tillr-vocabulary.md#OQ-VO4) without rewriting stores in place. Add the preferred charter-facing command/record/event vocabulary, keep `--definition`, `store.definition`, `store.definition.set`, the `definition` package, and existing JSON files readable as compatibility aliases, and reserve **definition** for an item's title/reason/criteria/dependencies in owner-facing prose. Do not rename a stored table or event by destructive migration; old stores and old command lines must continue to work. Per [`D-VO22`](./tillr-vocabulary.md#D-VO22) (designer's decision answering the `v8` seat conflict; the owner may overturn it), this `tricky`-seat task must not edit `docs/design/` — post-landing design-document and utility-contract reconciliation is split into [Task v9](#task-v9-reconcile-design-documents-and-utility-contracts-to-charter-vocabulary).

- **Seat:** `tricky`
- **Workflow:** `single-worker@v1`
- **After:** none
- **Creates:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition/... -run 'Test.*(Charter|Definition|Store)' && go -C tools/tillr-store test . -run 'Test.*(Init|Definition|Charter)' && go run -C tools/tillr ./cmd/tillr-docs-check && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** [`tools/tillr-store/`](../../tools/tillr-store/) exposes charter as the preferred face and continues to accept the shipped `--definition` initialization/update spelling and the `definition` face as aliases, with the same validation and transactional behavior.
  - **c2:** [`tools/tillr/definition/`](../../tools/tillr/definition/) and store readers emit or accept a canonical charter record/key/event while resolving existing `store.definition` rows and `store.definition.set` events without a data rewrite; event-contract and compatibility tests pin both spellings.
  - **c3:** Current utility READMEs, CLI help, non-design guides and reference prose (such as `docs/guide/`, `docs/reference/`, and `config/tillr/charters/*/README.md`), packed examples, and `yolo-packs/tillr/` skills and mirrors use "charter" for the file selecting a use and "item definition" for an item's deliverable, while explicitly labeling retained storage (`store.definition`, `store.definition.set`, `definition.json`, package `definition`) and CLI (`--definition`, `definition` face) terms as aliases; `docs/design/` is intentionally excluded from this `tricky`-seat task (split to `v9` per [`D-VO22`](./tillr-vocabulary.md#D-VO22)), and no flag-table, docs, or pack-mirror check regresses.

### Task v9: Reconcile design documents and utility contracts to charter vocabulary

Complete the `docs/design/` half of [`OQ-VO4`](./tillr-vocabulary.md#OQ-VO4) on the `design` seat once [Task v8](#task-v8-make-charter-the-canonical-public-word-while-retaining-definition-aliases) has landed on trunk ([`D-VO22`](./tillr-vocabulary.md#D-VO22), designer's decision; the owner may overturn it). Reconcile active design documents and utility-contract tables with the landed `charter` face, `--charter` flag, `store.charter` record/key, and `store.charter.set` event while keeping retained `definition` spellings explicitly documented as compatibility aliases and leaving verbatim dated owner rulings unchanged.

- **Seat:** `design`
- **Workflow:** `scouted-design@v1`
- **After:** v8
- **Creates:** none
- **Waits on questions:** none
- **Verify:** `tools/gate/repo-gate scratch && sh tools/gate/provenance.sh HEAD~1 HEAD && tools/gate/repo-gate citations HEAD~1 HEAD && tools/gate/repo-gate documents HEAD~1 HEAD && go -C tools/tillr-item run . sync --root ../.. --check-plan docs/design/tillr-vocabulary-plan.md`
- **Criteria:**
  - **c1:** After confirming `v8` has landed on `HEAD`, update [`docs/design/tillr-vocabulary.md`](./tillr-vocabulary.md) (header status, [Section 5.1](./tillr-vocabulary.md#51-the-work-and-its-statement), [Section 6](./tillr-vocabulary.md#6-renames), and [`OQ-VO4`](./tillr-vocabulary.md#OQ-VO4) / [`D-VO22`](./tillr-vocabulary.md#D-VO22) ledger rows) and [`docs/design/tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) (terminology note, active prose, and [Section 8.2](./tillr-core-and-git-landing.md#82-what-is-built-and-what-is-not) built status, without altering verbatim dated owner rulings) so canonical "charter" surfaces (`--charter`, `charter` face, `store.charter`, `store.charter.set`) are described as built and retained `definition` spellings are labeled as compatibility aliases.
  - **c2:** Update [`docs/design/tillr-utility-contracts/tillr-store.md`](./tillr-utility-contracts/tillr-store.md), [`docs/design/tillr-utility-contracts/tillr.md`](./tillr-utility-contracts/tillr.md), and any sibling contract files under `docs/design/tillr-utility-contracts/` whose face, flag, record, event, or `meta`-key tables still list `definition` as sole canonical spelling so they reflect the landed `charter` face, `--charter` flag, `store.charter` record/key, and `store.charter.set` event alongside the retained `definition` aliases.
  - **c3:** `tools/gate/repo-gate scratch`, `sh tools/gate/provenance.sh`, `tools/gate/repo-gate citations`, `tools/gate/repo-gate documents`, and `tillr-item sync --check-plan` all exit `0`, with no unlanded commits or scratch paths cited and no `tillr: item` directive comments edited or removed.
