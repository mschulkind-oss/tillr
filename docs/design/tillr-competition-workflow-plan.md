---
title: "Multi-agent competition workflows — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-11-30
planning-actions: none
depends-on:
  - tillr-competition-workflow.md
summary: "Surveyed at commit e83b81e33832: stages seven single-commit build tasks (cw1 to cw7) for tillr-competition-workflow.md. Under OQ-PR8, foundation tasks cw1 (bundle directory outputs, TILLR_INPUTS_FILE command inputs, competition SQLite DDL) and cw2 (blind-slot staging with head-to-head parent calibration, model disjointness, without-replacement SeatLists draws, compete-select engine and atomic settlement projection) have no question waits and dispatch immediately, while cw3 through cw7 wait only on the specific OQ-CW1 to OQ-CW6 rulings they depend on."
---

# Multi-agent competition workflows — implementation plan

**Design:** [`tillr-competition-workflow.md`](./tillr-competition-workflow.md)
**Design stamped at:** `998d32cd14165080e77e23183c6494e99ff484cb`
**Tree surveyed at:** `e83b81e33832` (2026-11-30)

Only the dated owner rulings cited in [§1.1](./tillr-competition-workflow.md#11-verbatim-owner-request-and-settled-rulings) govern this plan as settled owner policy. [`D-CW1`](./tillr-competition-workflow.md#D-CW1) through [`D-CW10`](./tillr-competition-workflow.md#D-CW10), together with the package boundaries, CLI shapes, schemas, and task cuts below, are the designer's engineering decisions, which the owner may overturn. Under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) ([per-step question holds](./tillr-per-step-question-holds.md)), foundation tasks `cw1` and `cw2` depend on none of [`OQ-CW1`](./tillr-competition-workflow.md#OQ-CW1)–[`OQ-CW6`](./tillr-competition-workflow.md#OQ-CW6) and build immediately, while `cw3` through `cw7` wait only on the specific open questions their contracts depend on.

## Ground truth on `HEAD` (`e83b81e33832`)

- **No competition code, schema, command, or workflow exists yet:** `rg -n 'compete-select|competition_rounds|competition_entries|competition_ratings' tools/ config/` and `fd -i 'compet' config/ tools/` return nothing on `e83b81e33832`.
- **Workflow outputs, inputs, and proposals (`tools/tillr-drain/workflow/`, `tools/tillr-drain/drain/`, `tools/tillr/watch/`):**
  - `OutputTypeValid` in [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go) accepts only `"markdown"`, `"json"`, `"patch"`, and `"graph.proposal"`, and `checkNodeOutputs` in [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) refuses any directory output (`!info.Mode().IsRegular()`).
  - `readItemGraphIn` in [`tools/tillr-view/item_nodes.go`](../../tools/tillr-view/item_nodes.go) calls `readArtifact` (`os.ReadFile`) on every `node_artifacts.location`, which would fail on a directory output unless `"bundle"` is handled explicitly.
  - `TILLR_OUTPUTS_DIR` is exported for every run with a `RunID` in [`tools/tillr-run/run/exec.go`](../../tools/tillr-run/run/exec.go), whereas `spec.InputPaths` (`l.nodeInputPaths` in [`node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)) is formatted only into `brief.md` in [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) — registered `"command"` stages currently receive no structured JSON manifest of their wired `inputs`.
  - `settleProposal` (`graph_proposal.go`) and `acceptNodeSettlementWithDelivery` (`node_outputs.go`) already run for both `"agent"` and `"command"` stages inside one SQLite write transaction.
- **Policy seats, `SeatLists`, and parallel checkouts (`tools/tillr-drain/internal/policy/`, `tools/tillr-drain/drain/parallel.go`):**
  - `Policy.SeatLists` in [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go) and [`seat_shares.go`](../../tools/tillr-drain/internal/policy/seat_shares.go) draw backends per run from historical `seat_dispatches` shares rather than without replacement across sibling entrants in a parallel round.
  - [`D-GP16`](./tillr-graph-is-the-path.md#D-GP16) is **already built** (`HasConcurrentWriter` in [`workflow_check.go`](../../tools/tillr-drain/workflow/workflow_check.go), `<lane-root>/<item-id>/nodes/<node-key>/worktree` in `l.nodeTarget`, and `pinNodeCommit` in [`parallel.go`](../../tools/tillr-drain/drain/parallel.go)), refusing overlapping `write_scope` paths (`workflow-concurrent-writers`) and converging via three-way `join`.
- **Empirical two-round competition artifact on `HEAD`:** [`docs/design/observatory-mockups/index.md`](./observatory-mockups/index.md) (`5bb8c46f7dd9`) demonstrates both blind head-to-head parent recalibration in Round 2 (`4` variations + `2` Round 1 winners rated together without Round 1 numeric scores) and the opaque-origin `localStorage` `SecurityError` failure mode (`r1-raildeck`).

## Map and traps

1. **Drain `TestArchitecture` rules ([`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):**
   - Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.
   - `drainAllowlist` freezes `.go` filenames in `tools/tillr-drain/drain/`: **add no new domain `.go` file to `drain/`**. Place competition domain logic (bundle manifest hashing, blind-slot remapping, judge-overlap checks, `outputs.selection` store projection, and `--mode worktree` helpers) in a loop-free package `tools/tillr-drain/internal/competition/` with a `doc.go` `// tillr-arch:` header obeying the layer DAG (never importing `drain` or root `tillr-drain`, per [`D-GR47`](../reference/gate.md#D-GR47)).
   - Keep any `drain/competition_bridge.go` or `*_aliases.go` forwarding wrappers at most `10` lines, and add **zero** fields or mutexes to `struct Loop` (`maxLoopFields = 159` and `maxLoopMutexes = 26` are at ceiling).
2. **Dual workflow validators (`workflow_check.go` and `tools/tillr/watch/lint_workflow.go`):**
   - [`tools/gate/workflows.go`](../../tools/gate/workflows.go) runs **both** `tillr-drain workflow check config/tillr/workflows` and `tillr-watch lint .` whenever `config/tillr/` or `tools/tillr*` changes. Any schema change (`"bundle"` output type in `cw1`, registered `commands.json` entry in `cw2`, workflow templates or `workflow-max-parallel` in `cw3`) must update `tools/tillr-drain/workflow/` and `tools/tillr/watch/lint_workflow.go` together.
3. **Event contract and store inventory (`contract.json`, `event_contract_test.go`, `inventory.go`):**
   - Register `drain.competition-round-settled` (and any `item.competition-pick` / `drain.competition-swept` events in `cw6`/`cw7`) in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) (checked by [`tools/tillr-drain/event_contract_test.go`](../../tools/tillr-drain/event_contract_test.go) and [`tools/tillr-item/event_contract_test.go`](../../tools/tillr-item/event_contract_test.go)), and add descriptions for `competition_rounds`, `competition_entries`, and `competition_ratings` (plus `compete` in `refDescriptions` in `cw7`) in [`tools/tillr-store/inventory.go`](../../tools/tillr-store/inventory.go) so `tillr store inventory` never prints `"undescribed"`.
4. **Module `README.md` flag-table ban (`tillrdocs`), formatting, and `pack-sync`:**
   - Never add a Markdown flag table or indented `--flag` list to any module `README.md` or `SKILL.md` (`CheckNoFlagTable` in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)).
   - Stage new files first, run `just format`, and run `just pack-sync` on every commit touching `tools/tillr*` or `config/tillr/workflows/*`.
5. **Question-index isolation in Go tests:**
   - Never let Go tests invoke live `uvx`; pass stubbed `QuestionsCmd` or synthetic fixtures in `tillr-item` and `tillr-drain` tests.

## Tasks

### Task cw1: Add bundle directory outputs, TILLR_INPUTS_FILE command inputs, and competition SQLite DDL

Add the bounded `"bundle"` directory output port ([§3.1](./tillr-competition-workflow.md#31-per-node-bundle-directories-for-artifact-competitions-d-cw2), [`D-CW2`](./tillr-competition-workflow.md#D-CW2)), write `<loop-dir>/<run-id>/inputs.json` and export `TILLR_INPUTS_FILE` so registered `"command"` nodes receive wired upstream artifacts ([§2.1](./tillr-competition-workflow.md#21-stage-topology-for-r-rounds), [`D-CW1`](./tillr-competition-workflow.md#D-CW1)), and register the `competition_rounds`, `competition_entries`, and `competition_ratings` SQLite tables plus event/inventory metadata ([§4.2](./tillr-competition-workflow.md#42-ratings-recorded-as-store-data-d-cw5), [`D-CW5`](./tillr-competition-workflow.md#D-CW5)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./workflow ./internal/competition ./drain -run 'TestBundle|TestOutput|TestInputsFile' && go -C tools/tillr-run test ./run -run 'TestEnvironment|TestInputsFile' && go -C tools/tillr test ./store ./eventcontract ./watch -run 'TestRegister|TestContract|TestLint' && go -C tools/tillr-store test . -run 'TestInventory' && go -C tools/tillr-view test . -run 'TestItemGraph.*Bundle'`
- **Criteria:**
  - **c1:** `OutputTypeValid` in `tools/tillr-drain/workflow/workflow.go` and `lint_workflow.go` in `tools/tillr/watch/` accept `"bundle"`, `checkNodeOutputs` (`node_outputs.go`, delegating to `tools/tillr-drain/internal/competition/`) validates `"bundle"` directories via `os.Lstat` (requiring `entry.json` with non-empty `title`, `summary`, and clean relative `entrypoint` targeting a regular file inside the bundle; refusing symlinks, special files, `..` traversal, `> 256` files, `> 2 MiB` single file, or `> 16 MiB` total bytes) and computes `node_artifacts.sha256` over sorted `<relpath>\0<file-sha256>\n` records, and `readItemGraphIn` (`tools/tillr-view/item_nodes.go`) verifies that manifest digest and exposes `entry.json` instead of calling `os.ReadFile` on the directory.
  - **c2:** When staging a workflow node with `len(spec.InputPaths) > 0` (`stage.go` / `node_brief.go`), the stager writes deterministic JSON `<loop-dir>/<run-id>/inputs.json` (`map[string][]NodeInput`) and `tools/tillr-run/run/exec.go` exports `TILLR_INPUTS_FILE=<loop-dir>/<run-id>/inputs.json` when that file is present (clearing stale ambient `TILLR_INPUTS_FILE` otherwise, matching `TILLR_OUTPUTS_DIR`).
  - **c3:** `competition_rounds`, `competition_entries`, and `competition_ratings` (with primary key `(item_id, attempt, entry_id, round)` and `CHECK (overall_stars BETWEEN 1 AND 5)`) are registered via `store.RegisterDDL` and described in `tools/tillr-store/inventory.go`, `drain.competition-round-settled` is registered in `tools/tillr/eventcontract/contract.json`, `TestArchitecture` passes (zero new domain files in `drain/`, zero new fields on `struct Loop`), and `just pack-sync` is clean.

### Task cw2: Add blind-slot staging, judge model disjointness, without-replacement SeatLists draws, and compete-select settlement

Implement deterministic blind-slot input remapping with head-to-head parent calibration ([§4.1](./tillr-competition-workflow.md#41-criteria-written-before-reading-and-blind-cross-model-evaluation-d-cw4), [`D-CW4`](./tillr-competition-workflow.md#D-CW4)), entrant/judge `(adapter, model)` disjointness and without-replacement `Policy.SeatLists` draws across parallel sibling entrants ([§5.1](./tillr-competition-workflow.md#51-parameters-on-tillr-item-compete), [`D-CW8`](./tillr-competition-workflow.md#D-CW8)), and the registered `compete-select` single-round rating/selection command plus atomic SQLite settlement projection ([§4.2](./tillr-competition-workflow.md#42-ratings-recorded-as-store-data-d-cw5), [§4.3](./tillr-competition-workflow.md#43-relation-to-the-terminal-verdict-judge-d-cw6), [`D-CW5`](./tillr-competition-workflow.md#D-CW5), [`D-CW6`](./tillr-competition-workflow.md#D-CW6)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cw1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/competition ./internal/policy ./drain -run 'TestBlindSlot|TestJudgeOverlap|TestWithoutReplacement|TestCompeteSelect|TestCompetitionSettlement' && go -C tools/tillr-item test ./item -run 'TestCompeteSelect' && go -C tools/tillr test ./watch -run 'TestLint'`
- **Criteria:**
  - **c1:** Staging a competition `judge` node (`tools/tillr-drain/internal/competition/` + `node_brief.go`) maps entrant bundles — and, in Round `r >= 2`, advancing Round `r-1` parent bundles with Round `r-1` numeric scores stripped — to neutral `slot-1..slot-N` labels ordered by `sha256(item_id, round, entry_key)`, omits producer `seat`, `backend`, `model`, and run metadata from the judge's brief and `inputs.json`, and persists the `slot -> entry` map in `<loop-dir>/<run-id>/slot-map.json` for `compete-select`; entrant briefs note that static HTML bundles execute inside an opaque sandbox where `localStorage` throws `SecurityError`.
  - **c2:** Policy helpers in `tools/tillr-drain/internal/policy/` enforce `competition-judge-overlap` whenever a competition `judge` stage's resolved `(adapter, model)` matches any entrant's resolved `(adapter, model)` in the item, and `claimParallelWithWorks` draws open backends **without replacement** before repeating any backend when sibling parallel entrants in the same round share a multi-backend `Policy.SeatLists` seat.
  - **c3:** `tillr-item compete-select` (registered as `"compete-select"` in `config/tillr/commands.json`) reads `TILLR_INPUTS_FILE` without opening `.tillr/state.db`, verifies `ratings.rubric_sha256 == rubric.sha256`, `uniqueJSON`, complete `slot-1..slot-N` coverage, integer `overall_stars` and `criterion_stars[*]` in `1..5`, strict permutation `rank` in `1..N`, `weighted_score`, `K' = min(K, viable)` advancement, and `parent_outscored_children` (`rank(parent) < min(rank(children))`), and writes canonical `outputs.selection` (`"json"`).
  - **c4:** `acceptNodeSettlementWithDelivery` (`node_outputs.go`) atomically projects `outputs.selection` into `competition_rounds`, `competition_entries`, and `competition_ratings` and appends `drain.competition-round-settled` inside the same `WriteTx` as `node_artifacts` and `settleProposal`, without retiring `item_criteria` (`D-CW6`); `TestArchitecture` passes and `just pack-sync` is clean.

### Task cw3: Ship tracked competition workflows, multi-round may_replace variation expansion, and Markdown index rendering

Add the tracked competition workflow templates under `config/tillr/workflows/`, extend `compete-select` to emit `outputs.proposal` (`may_replace`) expanding Round `r+1` with `K' * V` cross-seat variation `WorkflowPiece`s plus `parent_entries` (and `0`/`1`-survivor collapse), and implement deterministic scratch-free Markdown index rendering ([§2.1](./tillr-competition-workflow.md#21-stage-topology-for-r-rounds)–[§2.3](./tillr-competition-workflow.md#23-fixed-stage-unrolling-vs-a-new-round-rule), [§3.3](./tillr-competition-workflow.md#33-what-is-kept-for-losing-entries-and-what-lands-d-cw3), [§5.3](./tillr-competition-workflow.md#53-presentation-observatory-gallery-landed-index-or-both-d-cw7), [`D-CW1`](./tillr-competition-workflow.md#D-CW1), [`D-CW3`](./tillr-competition-workflow.md#D-CW3), [`D-CW7`](./tillr-competition-workflow.md#D-CW7)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cw2
- **Waits on questions:**
  - [`docs/design/tillr-competition-workflow.md#OQ-CW1`](./tillr-competition-workflow.md#OQ-CW1) — chooses finite `1..4` unrolled stage templates (`A`/`B`, with `max_parallel` `8` vs. `12`) vs. bounded self-similar `competition-round@v1` tail replacement (`C`)
  - [`docs/design/tillr-competition-workflow.md#OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5) — chooses the default workflow exit deliverable (`both` with landed Markdown index vs. `observatory` `no_commit` vs. index-only)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain run . workflow check config/tillr/workflows && go -C tools/tillr-drain test ./workflow ./internal/competition ./drain -run 'TestCompetitionWorkflow|TestCompeteProposal|TestMaxParallel' && go -C tools/tillr-item test ./item -run 'TestCompeteSelect.*Proposal|TestRenderCompetitionIndex' && go -C tools/tillr test ./watch -run 'TestLint'`
- **Criteria:**
  - **c1:** Tracked workflow JSON files under `config/tillr/workflows/` implement the exact round topology and `workflow-max-parallel` bound ruled in [`OQ-CW1`](./tillr-competition-workflow.md#OQ-CW1) and the exit candidate rule from [`OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5), wiring `rubric` with zero incoming entrant edges, wrapping Round `r >= 2` `vary` + `judge` inside `competition-round@v1` (`exit.outputs` pointing to non-repeated `judge`), and passing both `tillr-drain workflow check` and `tillr-watch lint`.
  - **c2:** On non-final rounds with `K' >= 2` (or `K' >= 1` when variations are requested), `compete-select` writes `outputs.proposal` (`"graph.proposal"`) rotating each survivor's `V` variation pieces across distinct seats from `entrant_seats` so survivors are cross-pollinated onto models that did not author them, passing immutable parent bundle paths and `variation_guidance` plus `parent_entries` for head-to-head calibration, and collapsing cleanly without rewriting started nodes when `K' == 0`.
  - **c3:** `compete-select --render-index` deterministically renders `docs/competitions/<date>-<slug>.md` (or `--report <path>`) with frontmatter, brief, locked rubric weights, expected vs. actual run counts by seat/model, per-round score tables, `show_top` showcase, and zero `.tillr/loop/` or scratch paths (`scratch` and `vantage-check` compliant); `TestArchitecture` passes and `just pack-sync` is clean.

### Task cw4: Add tillr item compete intake CLI, parameter validation, and pre-start run-budget preview

Add `tillr item compete` (`tools/tillr-item` and `tools/tillr-cli` passthrough) validating all competition parameters, binding seats (and policy backends if ruled), enforcing `competition-judge-overlap` against `--policy`, printing the exact expected run-count and critical-path table on `--dry-run` and filing, and writing `items.workflow` + `items.workflow_args` ([§5.1](./tillr-competition-workflow.md#51-parameters-on-tillr-item-compete), [§6](./tillr-competition-workflow.md#6-cost-visibility-before-starting-d-cw9), [`D-CW8`](./tillr-competition-workflow.md#D-CW8), [`D-CW9`](./tillr-competition-workflow.md#D-CW9)). Run `just format` and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cw3
- **Waits on questions:**
  - [`docs/design/tillr-competition-workflow.md#OQ-CW1`](./tillr-competition-workflow.md#OQ-CW1) — sets valid `--rounds` and concurrent-wave width bounds in `tillr item compete`
  - [`docs/design/tillr-competition-workflow.md#OQ-CW3`](./tillr-competition-workflow.md#OQ-CW3) — sets `--between-rounds` availability and default (`judge` vs. `owner`, or end-only under Option B)
  - [`docs/design/tillr-competition-workflow.md#OQ-CW4`](./tillr-competition-workflow.md#OQ-CW4) — decides whether `tillr item compete` accepts `--entrant-seats` / `--judge-seat` only (`A`) or also `--entrant-backends` / `--judge-backend` validated against `--policy` (`B`)
  - [`docs/design/tillr-competition-workflow.md#OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5) — sets `--deliverable` options and default (`both`, `observatory`, or `index`)
  - [`docs/design/tillr-competition-workflow.md#OQ-CW6`](./tillr-competition-workflow.md#OQ-CW6) — decides whether queuing `> 20` expected agent runs requires `--confirm-runs <N>` (`A`) or relies on static caps (`B`)
- **Verify:** `go -C tools/tillr-item test . ./item -run 'TestCompeteIntake|TestCompeteDryRun|TestCompeteRunBudget|TestCompeteJudgeOverlap' && go -C tools/tillr-cli test . -run 'TestItemCompete' && go -C tools/tillr test ./tillrdocs`
- **Criteria:**
  - **c1:** `tillr item compete` validates `--title`, `--brief` (inline or `@file`), `--entrants` (`2..12`), `--advance`, `--variations` (`K * V <= 12`), `--rounds`, `--entrant-seats`, `--judge-seat`, `--show-top`, optional `--criteria` (`@json` switching `rubric` to a zero-LLM lock step) and `--directions`, `--mode`, `--between-rounds`, and `--deliverable` per the rulings on [`OQ-CW1`](./tillr-competition-workflow.md#OQ-CW1), [`OQ-CW3`](./tillr-competition-workflow.md#OQ-CW3), [`OQ-CW4`](./tillr-competition-workflow.md#OQ-CW4), and [`OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5), refusing `competition-judge-overlap` before filing when `--policy` resolves overlapping entrant and judge models.
  - **c2:** Both `--dry-run` (which writes nothing to `.tillr/state.db`) and live filing compute and print `AgentRuns_expected = J_rubric + (E + 1) + (R - 1)(K * V + 1) + J_verdict`, deterministic command runs, critical-path agent depth, peak concurrent width, and per-seat/resolved-backend run counts with zero dollar estimates ([`D-CW9`](./tillr-competition-workflow.md#D-CW9), [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way)), enforcing `--confirm-runs <N>` above `20` expected agent runs if ruled in [`OQ-CW6`](./tillr-competition-workflow.md#OQ-CW6) while never adding a mid-flight spend stop ([`OQ-GP3`](./tillr-graph-is-the-path.md#OQ-GP3)).
  - **c3:** `tools/tillr-item/README.md` documents `tillr item compete` in prose without flag tables (`go -C tools/tillr test ./tillrdocs` passes), and `just pack-sync` is clean.

### Task cw5: Add Observatory competition gallery, terminal summary, and sandboxed live bundle route

Add `/compete/<item-id>`, the competition panel on `/items/<item-id>`, the read-only live bundle preview route `GET /compete/<item-id>/entries/<entry-id>/raw/<path>`, and the `tillr view` terminal summary table ([§3.3](./tillr-competition-workflow.md#33-what-is-kept-for-losing-entries-and-what-lands-d-cw3), [§5.3](./tillr-competition-workflow.md#53-presentation-observatory-gallery-landed-index-or-both-d-cw7), [`D-CW7`](./tillr-competition-workflow.md#D-CW7)) unless cancelled by Option C of [`OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5). Run `just format` and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cw2
- **Waits on questions:**
  - [`docs/design/tillr-competition-workflow.md#OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5) — decides whether the Observatory competition gallery and sandboxed preview route ship (`A`/`B`) or are omitted in favor of a landed Markdown index only (`C`, which cancels `cw5`)
- **Verify:** `go -C tools/tillr-view test . -run 'TestCompeteView|TestCompeteRawBundle|TestCompeteTerminal' && npm --prefix tools/tillr-view/web test -- --run Compete && go -C tools/tillr test ./tillrdocs`
- **Criteria:**
  - **c1:** `GET /compete/<item-id>/entries/<entry-id>/raw/<path>` in `tools/tillr-view` resolves `<path>` strictly inside `competition_entries.bundle_location` (refusing `..`, symlinks, and missing/swept bundles with structured `404`/`403` responses), verifies the bundle's canonical manifest digest against `competition_entries.bundle_sha256`, sets accurate MIME types, and sends `Content-Security-Policy: sandbox allow-scripts; default-src 'self' 'unsafe-inline' data: blob:; connect-src 'none'` (without `allow-same-origin`) plus `X-Frame-Options: SAMEORIGIN`.
  - **c2:** `/compete/<item-id>` and the `/items/<item-id>` competition panel (`tools/tillr-view/web`) render the top-`S` showcase (`1–5 ★` chips, per-criterion bars, seat/backend/model, tokens and wall time with zero dollar figures per [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way), parent-superiority badges when `parent_outscored_children` holds, and sandboxed live iframe previews) above an expandable Round `1..R` lineage bracket including eliminated entries.
  - **c3:** `tillr view` exposes a terminal competition summary table (`D-OR5` in [the Observatory ledger](../reference/observatory-redesign.md#why-its-this-way)), `tools/tillr-view/README.md` documents the surface without flag tables (`tillrdocs` passes), Go and Vitest tests pass, and `just pack-sync` is clean.

### Task cw6: Add lane-free competition-pick owner holds, tillr item compete-pick, and Observatory write form

Implement the derived `competition-pick` owner hold (releasing the lane immediately), `tillr item compete-pick`, and the `--write`-gated Observatory pick form for between-round picks and final winner promotion ([§5.2](./tillr-competition-workflow.md#52-where-the-owner-comes-in-end-only-default-vs-between-round-picks), [§5.3](./tillr-competition-workflow.md#53-presentation-observatory-gallery-landed-index-or-both-d-cw7), [`D-CW7`](./tillr-competition-workflow.md#D-CW7)) as ruled by [`OQ-CW3`](./tillr-competition-workflow.md#OQ-CW3) and [`OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cw4, cw5
- **Waits on questions:**
  - [`docs/design/tillr-competition-workflow.md#OQ-CW3`](./tillr-competition-workflow.md#OQ-CW3) — decides whether between-round owner picks ship as opt-in (`A`), are omitted (`B`), or are the default (`C`)
  - [`docs/design/tillr-competition-workflow.md#OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5) — decides whether finale winner promotion (`--deliverable winner` / Option B) uses `compete-pick` and whether the Observatory UI form exists
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/competition ./drain -run 'TestCompetitionPick' && go -C tools/tillr-item test ./item -run 'TestCompetePick' && go -C tools/tillr-view test . -run 'TestCompetePickHandler' && go -C tools/tillr test ./eventcontract ./tillrdocs`
- **Criteria:**
  - **c1:** When a round (`--between-rounds owner` under [`OQ-CW3`](./tillr-competition-workflow.md#OQ-CW3) Options A/C) or finale (`--deliverable winner` / Option B under [`OQ-CW5`](./tillr-competition-workflow.md#OQ-CW5)) requires an owner pick, settlement places the item on derived `owner` hold `competition-pick` and releases the lane immediately (`D-JL13` in [judge and lifecycle §4.6](./tillr-judge-and-lifecycle.md#46-a-held-item-never-occupies-a-lane-d-jl13)).
  - **c2:** `tillr item compete-pick --item <id> --entries <e_a,...> [--guidance "..."]` (registered in `tools/tillr/eventcontract/contract.json` and invoked by `POST /api/v1/items/{id}/compete-pick` in `tillr-view serve --write`, following `placeHandler` in `tools/tillr-view/serveplace.go`) validates entry IDs against `competition_entries`, settles `round-(r+1)`'s `graph.proposal` (or records the chosen winner for promotion), and returns the item to `in-queue`; `TestArchitecture` and `tillrdocs` pass and `just pack-sync` is clean.

### Task cw7: Add worktree-mode code competitions, single-winner promotion, and post-completion bundle and ref sweep

Extend [`D-GP16`](./tillr-graph-is-the-path.md#D-GP16)'s per-node checkout staging (`<lane-root>/<item-id>/nodes/<node-key>/worktree`) to support `--mode worktree` same-path code entrants pinned at `refs/tillr/compete/<item-id>/<entry-id>`, parent-ref branching in Round `r >= 2`, single-winner promotion onto the item branch, and post-completion bundle/ref retention and `SweepRefs` cleanup per [`OQ-CW2`](./tillr-competition-workflow.md#OQ-CW2) ([§3.2](./tillr-competition-workflow.md#32-isolated-per-node-worktrees-for-code-competitions-d-cw2), [§3.3](./tillr-competition-workflow.md#33-what-is-kept-for-losing-entries-and-what-lands-d-cw3), [`D-CW2`](./tillr-competition-workflow.md#D-CW2), [`D-CW3`](./tillr-competition-workflow.md#D-CW3)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cw3
- **Waits on questions:**
  - [`docs/design/tillr-competition-workflow.md#OQ-CW2`](./tillr-competition-workflow.md#OQ-CW2) — chooses post-completion disk bundle and `refs/tillr/compete/<item-id>/*` retention and `SweepRefs` pruning policy (`A`, `B`, or `C`)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./workflow ./internal/competition ./drain -run 'TestWorktreeCompetition|TestCompeteWinnerPromote|TestSweepRefsCompete' && go -C tools/tillr-store test . -run 'TestInventory'`
- **Criteria:**
  - **c1:** In `--mode worktree`, `workflow_check.go` permits overlapping `write_scope` paths across sibling competition entrants that converge at `compete-select` rather than `join`, `parallel.go` (`l.nodeTarget`) stages Round 1 entrants in `<lane-root>/<item-id>/nodes/<node-key>/worktree` at `base_sha` and Round `r >= 2` variations at `refs/tillr/compete/<item-id>/<parent-entry-id>`, pins each completed entrant commit at `refs/tillr/compete/<item-id>/<entry-id>` (`compete` described in `refDescriptions` in `tools/tillr-store/inventory.go`), and exports `git diff` plus check output as a `"bundle"` for `judge-<r>`.
  - **c2:** Competing entrant refs never three-way merge; once the final winner is selected, promotion brings only that winning entry's tree onto the item's lane branch ahead of `exit.evaluator_slot`, the gate, and `Trunk.Squash`, keeping all losing trees off `main`.
  - **c3:** While a competition item is active or waiting on `competition-pick`, `SweepRefs` (`tools/tillr-drain/drain/refs.go`) and artifact cleanup retain all entry bundles and `refs/tillr/compete/<item-id>/*` refs; after item completion, retention and pruning follow the exact predicate ruled in [`OQ-CW2`](./tillr-competition-workflow.md#OQ-CW2) while preserving `competition_rounds`, `competition_entries`, and `competition_ratings` in `.tillr/state.db` permanently; `TestArchitecture` passes and `just pack-sync` is clean.
