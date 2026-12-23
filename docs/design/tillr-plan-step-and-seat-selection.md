---
title: "Who chooses an item's seat, what the plan step is for, and how builders fan out"
status: accepted
stage: DECIDED
updated: 2026-12-22
tags:
  - tillr
  - drain
  - graphs
  - seats
  - subagents
  - design
summary: "Owner rulings of 2026-11-20 and 2026-12-07 settle all boundaries: design changes run on `design` before `build` implements (`D-PSS1`), `tillr item request` stops choosing a workflow at filing and classifies `docs/design/`-only requests onto `design` while keeping `--seat` only as an override (`OQ-PSS1`), `planned-build@v1` is retired as the default for build requests while keeping lightweight `classify` (`OQ-PSS2`), subagent model tiering belongs in tillr's backend policy rather than harness files (`D-PSS7`), `classify` plus `OBSTACLE: delivery` own fork-vs-repo routing (`D-PSS8`), stuck-builder deep-debugging events are always surfaced and recorded (`D-PSS9`), and a stuck builder may make one logged read-only advisor call to a stronger model before drain-level escalation (`OQ-PSS3`, Option B). Grounded on base `91e69daa`: `OQ-PSS1`, `OQ-PSS2`, `D-PSS2`, `D-PSS3` telemetry, `D-PSS5`, `D-PSS6`, and `D-PSS8` are built (`fdb11592`, `68f10dbe`, `6237e76a`), and `subagent-policy.json` staging is built for `design` and read-only `plan` runs (`f998e4cf`). The sole remaining implementation task is builder subagent policy and enforcement (`D-PSS4`, `D-PSS7`, `D-PSS9`, `OQ-PSS3`), now fully specified in `tillr-plan-step-and-seat-selection-plan.md`."
next: "Implement the single remaining companion plan task subagent-policy-and-enforcement (unblocked by OQ-PSS3 Option B on 2026-12-07)."
depends-on:
  - tillr-planning-node-model-tiering.md
  - escalation-ladder.md
  - ../reference/tillr-item-graphs.md
  - ../reference/tillr-judge-and-lifecycle.md
  - ../reference/tillr-design-to-planning-transition.md
  - ../reference/tillr-shared-path-serialization.md
  - tillr-seat-profiles.md
  - ../reference/tillr-per-step-question-holds.md
vantage:
  status-chip: true
---

# Who Chooses an Item's Seat, What the Plan Step Is For, and How Builders Fan Out

**Status:** Grounded at base `91e69daa`. Seven parts of this document are built: [`OQ-PSS1`](#OQ-PSS1) and [`OQ-PSS2`](#OQ-PSS2) (`fdb11592` and `68f10dbe`: `--workflow` removed from [`request.go`](../../tools/tillr-item/internal/cli/request.go), `request_words.seat_explicit` and `RequestDefaultWorkflow["build"] = "single-worker@v1"` in [`item/request.go`](../../tools/tillr-item/item/request.go) and [`requestmeta.go`](../../tools/tillr-item/requestmeta/requestmeta.go), and `designOnlyDelivery` / `withWorkSeat` in `PlanDelivery` in [`delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go)), `D-PSS2` (`DesignDocumentRule` and `DesignDecisionRule` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) and [`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go), plus filed-request `ObstacleDefinition` routing in [`blocked.go`](../../tools/tillr-drain/drain/blocked.go) and [`obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)), `D-PSS3` telemetry (`6237e76a`: `childSession` in [`progress.go`](../../tools/tillr-run/run/progress.go) and [`child_usage.go`](../../tools/tillr-run/run/child_usage.go) record `model`, `models`, token counters, `tool_call_count`, and `cost_usd` and roll child spend into run records and views), `D-PSS5` (`verifyBuildSession` in [`verify_return.go`](../../tools/tillr-drain/drain/verify_return.go)), `D-PSS6` (`proposalPredecessorReport` in [`node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) and `PreviousReportText` in [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)), and `D-PSS8` (`--path` deprecated and ignored in [`request.go`](../../tools/tillr-item/internal/cli/request.go), `PlanDelivery` `classify`, and `ObstacleDelivery` restaging in [`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go)). Subagent policy staging (`D-PSS4`, `D-PSS7`) is partly built (`f998e4cf`): `CompileSubagentPolicy` in [`subagent_policy.go`](../../tools/tillr-drain/internal/policy/subagent_policy.go) stages `<lane-dir>/subagent-policy.json` for `design` and read-only `plan` runs, translated by [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) (`--subagents-model-settings` with strict `modelScope`) and [`run-claude`](../../tools/tillr-run/backends/claude/run-claude) (`--agents` with read-only tools). What remains unbuilt is builder subagent policy and enforcement: `rg -n 'seat_subagents' tools/tillr-drain tools/tillr-run` returns nothing (`CompileSubagentPolicy` returns `false` for `build` runs, [`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go) does not stage `subagent-policy.json`, `run-pi` does not yet enforce `allowedAgents` via a capability-ceiling extension, `run-claude` does not yet support write-capable `worker` tools or `PreToolUse` validation, and [`brief-template.md`](../../tools/tillr-run/backends/brief-template.md) still states *"Your harness's configuration chooses those sub-agents' models; tillr's policy does not"*). Companion plan [`tillr-plan-step-and-seat-selection-plan.md`](./tillr-plan-step-and-seat-selection-plan.md) records `request-filing-defaults` (`fdb11592`), `classify-design-seat-routing` (`68f10dbe`), and `child-session-model-telemetry` (`6237e76a`) as landed. Its sole ready task, `subagent-policy-and-enforcement`, implements the settled Option B oracle exception; it has no question hold.

**Provenance:** [`D-PSS1`](#D-PSS1), [`OQ-PSS1`](#OQ-PSS1), [`OQ-PSS2`](#OQ-PSS2), [`D-PSS7`](#D-PSS7), and [`D-PSS8`](#D-PSS8) quote the owner's dated words of 2026-11-20 verbatim; [`D-PSS9`](#D-PSS9) and [`OQ-PSS3`](#OQ-PSS3) quote the owner's dated words of 2026-12-07 verbatim. [`D-PSS2`](#D-PSS2) through [`D-PSS6`](#D-PSS6) and every concrete schema, file contract, brief constant, and task boundary in this document are the designer's decisions; the owner may overturn any of them. All three open questions are settled.

> **In short.** A `scout` or `plan` step never decides whether an item is `build` or `design`. Build requests file without `--workflow`, classify their delivery and `write_paths` in the read-only `classify` step, infer `design` when `write_paths` lies wholly inside `docs/design/` (unless `--seat` overrides), and otherwise run a single warm `build` session (`single-worker@v1`) without an upfront `plan` node. When implementation alters or requires a design decision, `build` stops on turn 1 with `OBSTACLE: definition` so `design` updates `docs/design/` first. Inside a `build` run, tillr's backend policy sets which subagent roles (`scout`, mini `worker` escalating to the builder's model, and a one-call read-only `oracle` for a stuck run) a seat may spawn, and the harness adapters enforce that table mechanically.

**Reads with:** [Implementation plan](./tillr-plan-step-and-seat-selection-plan.md), [Planning Node and Model Tiering](./tillr-planning-node-model-tiering.md), [Escalation Ladder](./escalation-ladder.md), [Design-to-Planning Transition](../reference/tillr-design-to-planning-transition.md), [Shared-Path Serialization](../reference/tillr-shared-path-serialization.md), [Seat Profiles](./tillr-seat-profiles.md), [Diff Review](./tillr-diff-review.md), and [Request Amendment](../reference/tillr-request-amendment.md).

---

## 1. Who Chooses an Item's Seat (`D-PSS1`, `D-PSS2`, [`OQ-PSS1`](#OQ-PSS1))

### 1.1 The Owner's 2026-11-20 Rulings

On 2026-11-20, reviewing a drain run in which a `scout` was asked to classify an item between `build` and `design` and every build request paid for a cold `plan` session, the owner ruled ([`D-PSS1`](#D-PSS1)):

- *"Why was scout asked to decide between build and design?"*
- *"Anything that changes a design decision should be done by designer first, then implemented after."*
- *"Most tasks are build tasks which shouldn't require a separate planning step."*
- *"Should builder have subagents and spawn scouts and workers? The worker could use a mini model and escalate to the full model if needed."*
- *"Doesn't review also run in the same session now so it's the same model?"*

On the same day, the owner answered [`OQ-PSS1`](#OQ-PSS1) with `A` (*"Unseated filing; first step classifies. Infer `design` when fenced only to `docs/design/`; else start on `build` (`single-worker@v1`), escalating design changes on turn 1 (`D-PSS2`) or building in 1 run. Drop `--workflow`; keep `--seat` only as an override."*), answered [`OQ-PSS2`](#OQ-PSS2) with `A` (*"Retire `planned-build@v1` for build requests; keep lightweight `classify`."*), and ruled on [`D-PSS7`](#D-PSS7) and [`D-PSS8`](#D-PSS8) (quoted verbatim in [Section 3.3](#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3) and [Section 4](#4-delivery-boundary-dropping---path-on-requests-and-routing-fork-vs-repo-d-pss8)).

### 1.2 Where Seats Come From Today on `HEAD`

Every queue item enters through one of five intake doors:

| Intake door | How `seat` and `workflow` are set on `HEAD` | Source |
| :--- | :--- | :--- |
| Roadmap design sync (`item-design-<slug>`) | `seat = "design"` while `stage` is `SKETCH`/`DESIGN` or unanswered questions hold the design; `seat = "plan"` (dispatching `planned-build@v1` via [`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)) when `DECIDED` and ready for a companion plan or single-commit build | [`sync_design.go`](../../tools/tillr-item/item/sync_design.go) |
| Companion plan task (`<topic>-plan.md`) | Explicit `- **Seat:** <seat>` (`build` or `docs`) per task, defaulting `workflow` to `single-worker@v1` | [`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) |
| Saved idea / comment batch / alert triage | `idea` and comment batches run on `design`; standing alerts run on `triage` (`tillr-item request --filed-by tillr-triage` files follow-up repairs) | [`idea.go`](../../tools/tillr-drain/internal/docintake/idea.go), [`comments.go`](../../tools/tillr-drain/drain/comments.go), [`alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) |
| CLI request (`tillr item request`) | `--workflow` is removed (`fdb11592`); `--seat` is an optional override (`request_words.seat_explicit`), defaulting to `"build"` + `"single-worker@v1"` (`"design"` defaults to `"scouted-design@v1"`), and `PlanDelivery` promotes unoverridden `docs/design/`-only requests to `"design"` after `classify` (`68f10dbe`) | [`request.go`](../../tools/tillr-item/internal/cli/request.go), [`item/request.go`](../../tools/tillr-item/item/request.go), [`delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) |
| Mid-flight obstacle routing | `OBSTACLE: definition` (including on filed requests when `design` is mapped in policy) routes to `design`; `OBSTACLE: seat` walks `policy.Escalate[seat]` in [`seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go) (bridged by [`policy_bridge.go`](../../tools/tillr-drain/drain/policy_bridge.go)) | [`blocked.go`](../../tools/tillr-drain/drain/blocked.go), [`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) |

No workflow stage in `config/tillr/workflows/` asks a `scout` to pick an item's seat; `scouted-design@v1` runs `scout` nodes only *after* an item is already on `design` (`open -> scouts -> design`).

### 1.3 Unseated Request Filing and `classify`-Driven `design` Inference ([`OQ-PSS1`](#OQ-PSS1), Designer Specification)

When [`OQ-PSS1`](#OQ-PSS1) was ruled on 2026-11-20, items still carried per-item `allowed_paths`. Per-item `allowed_paths` and `OBSTACLE: fence` were retired (`R-VO2` in [vocabulary](./tillr-vocabulary.md#R-VO2); `--path` on `tillr item request` prints a deprecation notice and sets `f.Paths = nil`), and [shared-path serialization](../reference/tillr-shared-path-serialization.md) (`D-SPS3`, built in `06a16b8c`) replaced upfront path lists with `write_paths` emitted by the read-only `classify` stage in `PlanDelivery` ([`delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go)).

**Built on `HEAD` (`fdb11592`, `68f10dbe`; designer's decision implementing [`OQ-PSS1`](#OQ-PSS1), which the owner may overturn):**

1. **CLI face (`tools/tillr-item/request.go`, `tools/tillr-item/item/request.go`).** `--workflow` is removed from `tillr-item request` while `RequestFiling.Workflow` remains on the Go struct for internal callers and workflow tests. `--seat` is an optional explicit override:
   - When `--seat` is omitted on the CLI, `RequestFiling.SeatExplicit` is `false`, `f.Seat` normalizes to `"build"`, and `f.Workflow` normalizes to `"single-worker@v1"`.
   - When `--seat <seat>` is passed on the CLI, `RequestFiling.SeatExplicit` is `true`; `f.Workflow` defaults to `RequestDefaultWorkflow[f.Seat]` (`"scouted-design@v1"` for `"design"`, `"single-worker@v1"` for `"build"` and any other valid seat name rather than failing with `workflow-required`).
   - `request_words` persists `seat_explicit INTEGER NOT NULL DEFAULT 0` (exposed read-only via [`requestmeta.SeatExplicit`](../../tools/tillr-item/requestmeta/requestmeta.go) and `item.RequestSeatExplicit`) and `requestInputHash` includes `SeatExplicit` when `true` so legacy rows keep their stored `input_hash` while re-filings that toggle `--seat` are distinguished.
2. **Seat inference after `classify` (`tools/tillr-drain/internal/boundary/delivery.go`).** When an unanchored filed request with `SeatExplicit == false` finishes its read-only `classify` stage with `delivery.Kind == "repo"` and a non-empty `delivery.WritePaths` in which every normalized path starts with `"docs/design/"` (`designOnlyDelivery`), `PlanDelivery` sets the `work` stage's `Seat` to `"design"` via `withWorkSeat` (running one warm `design` session with its `docs/design/` paths already claimed). Whenever `SeatExplicit == true`, `delivery.Kind` is `"fork"` or `"both"`, or any entry of `delivery.WritePaths` lies outside `docs/design/`, `work` keeps `recorded.Seat`.

### 1.4 Turn-1 Design Escalation from `build` (`D-PSS1`, `D-PSS2`)

Under [`D-PSS1`](#D-PSS1), anything that changes a design decision goes to `design` first and is implemented by `build` after. **Built on `HEAD` (`D-PSS2`, *designer's decision; the owner may overturn this*):**

- **Direct `docs/design/` edits are blocked on `build`.** `DesignDocumentRule` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) (tested by `TestBriefDesignDocumentRuleBySeat` in [`brief_seats_test.go`](../../tools/tillr-drain/drain/brief_seats_test.go)) tells `build`, `edit`, `docs`, and `test-write` workers not to edit a design document and to end with an obstacle naming the document and needed edit; `validateDesignDocuments` refuses a non-`design` candidate that touches `docs/design/`.
- **Block-backed and filed-request `OBSTACLE: definition` reports route to `design` and return to `build`.** In `reportedBlock` ([`blocked.go`](../../tools/tillr-drain/drain/blocked.go)) and `requestObstacleDesignInstruction` ([`obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go)), a `definition` obstacle on a filed request routes to `design` whenever policy maps `design` (falling back to `recordObstacleHold` in [`obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go) only when no `design` seat is configured, while `owner`, `trunk`, and `seat` obstacles on filed requests record typed holds via `recordObstacleHold`, covered by `TestRequestObstacleHoldsRecordKindAndFields` in [`obstacle_hold_test.go`](../../tools/tillr-drain/drain/obstacle_hold_test.go) from `df16135c`). When `design` commits a record under `docs/` without adding an item block, `recordBlockAnswer` and `designAnswerSummary` stamp the landed design record's path and heading onto the conflict and dispatch a fresh `build` session carrying that answer (`TestFiledRequestDefinitionObstacleRoutesToDesignAndReturnsBuilder` in [`answered_obstacle_test.go`](../../tools/tillr-drain/drain/answered_obstacle_test.go)). When the `definition` obstacle cites `DECISIONS:`, [settled-decision conflicts](../reference/tillr-settled-decision-conflicts.md) governs person-first vs `design` routing; when a request carries multiple wording flaws, [request amendment](../reference/tillr-request-amendment.md) governs sidecar amendments.
- **Code-only design changes escalate on turn 1 (`68f10dbe`).** `DesignDecisionRule` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) and [`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go) (tested by `TestBriefDesignDecisionRuleBySeat` in [`brief_seats_test.go`](../../tools/tillr-drain/drain/brief_seats_test.go)) instructs `build` workers on turn 1 to check the governing `docs/design/` documents before editing code and, when fulfilling the task alters or requires a design decision not settled there, to stop immediately with `OBSTACLE: definition` (`CRITERIA:`, `EVIDENCE:`, and `DECISIONS:` where applicable) so `design` updates `docs/design/` first.

---

## 2. Retiring `planned-build@v1` on Build Requests While Keeping Companion-Plan Planning ([`OQ-PSS2`](#OQ-PSS2))

[`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) (`plan -> work -> verify`, with `may_replace: {"work": ["build-pieces@v1"]}`) was introduced in [planning node and model tiering](./tillr-planning-node-model-tiering.md) before companion plans (`<topic>-plan.md`) and builder subagents existed. Running it on every `tillr item request` meant every single-commit build request paid for a cold `plan` session even when `plan` made a trivial single-piece proposal or `do-it-now` escape.

**Built on `HEAD` (`fdb11592`)** under the owner's 2026-11-20 ruling on [`OQ-PSS2`](#OQ-PSS2) (`A`), keeping the two planning boundaries distinct (**designer's scope boundary matching [`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3); the owner may overturn this**):

1. **Filed build requests (`tillr item request`) drop `planned-build@v1`.** `RequestDefaultWorkflow["build"]` in [`item/request.go`](../../tools/tillr-item/item/request.go) is `"single-worker@v1"`. Under `PlanDelivery` ([`delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go)), an unanchored request runs `classify -> work`: one fast read-only `classify` run records `{kind, write_paths}` for fork routing and pre-lane path claims, followed by one warm `build` (or `design`, per [Section 1.3](#13-unseated-request-filing-and-classify-driven-design-inference-oq-pss1-designer-specification)) session.
2. **Mirrored accepted designs (`item-design-*` on `seat = "plan"`) keep `planned-build@v1` at the `<topic>.md` -> `<topic>-plan.md` boundary.** `selectWorkflow` in [`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go) still dispatches `planned-build@v1` when an accepted mirrored design (`item-design-*`) runs on `seat = "plan"` ([`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3) in [queue mirrors designs](./tillr-queue-mirrors-designs.md#OQ-QM3), verified by `TestMirroredAcceptedDesignDispatchesPlannedBuildAndHoldsMultiCommitWithNothingCommitted` in [`sync_design_hold_test.go`](../../tools/tillr-drain/drain/sync_design_hold_test.go)). Multi-commit decomposition happens once there by writing `<topic>-plan.md`, whose tasks then enter the queue as `single-worker@v1` `build` or `docs` items ([design-to-planning transition](../reference/tillr-design-to-planning-transition.md)). Accordingly, `config/tillr/workflows/planned-build@v1.json` and `build-pieces@v1.json` remain installed for `item-design-*` planning and explicit workflow fixtures.

```mermaid
flowchart LR
  subgraph RequestPath["CLI Request (tillr item request)"]
    R["Filed request (no --workflow)"] --> C["classify (read-only: delivery kind + write_paths)"]
    C -- "repo & write_paths ⊆ docs/design/ (no --seat)" --> D["work on design seat (1 warm session)"]
    C -- "else" --> B["work on build seat (single-worker@v1)"]
    B -- "turn 1: alters design decision" --> O["OBSTACLE: definition -> design -> build"]
  end
  subgraph DesignPath["Mirrored Design (item-design-*)"]
    M["<topic>.md"] --> P["plan seat -> <topic>-plan.md"]
    P --> T["Plan tasks (single-worker@v1 on build / docs)"]
  end
```

---

## 3. Builder Subagents and Three-Tier Worker Escalation (`D-PSS3`, `D-PSS4`, `D-PSS7`, [`OQ-PSS3`](#OQ-PSS3))

### 3.1 Why Subagents Replace Single-Item `build-pieces@v1` without Replacing Companion Plans (`D-PSS3`)

Inside one commit-sized `build` item, the builder frequently needs parallel read-only exploration across packages or mechanical edits in disjoint files. Expressing that intra-item fan-out as `planned-build@v1 -> build-pieces@v1` cost one drain scheduling pass, one fresh worktree stage, and cold prompt re-reading per piece.

In-session subagents (`D-PSS3`, *designer's decision; the owner may overturn this*) keep one warm orchestrating `build` session on the item's lane while delegating bounded searches to `scout` children and bounded file edits to `worker` children:

- **One writer per directory/worktree.** Concurrent `worker` children must either run sequentially in the lane worktree or use isolated child worktrees merged back by the parent builder before committing; the lane's single-commit candidate contract is unchanged.
- **Subagents never replace cross-commit decomposition.** Work that spans multiple trunk commits still decomposes into `<topic>-plan.md` tasks (or `tillr item split` parts under [item split](./tillr-item-split.md)) so each commit gates and lands independently.

### 3.2 Child-Session Model and Cost Telemetry (`D-PSS3`, `D-PSS4`, Designer Specification)

**Built on `HEAD` (`6237e76a`; designer's decision, which the owner may overturn):** `tillr-run` sets `TILLR_CHILD_SESSIONS_ROOT=<scratch>/pi-subagents` ([`exec.go`](../../tools/tillr-run/run/exec.go)), emits `run.children-recorded` plus one `run.child-session` event per child transcript in [`progress.go`](../../tools/tillr-run/run/progress.go) and [`child_usage.go`](../../tools/tillr-run/run/child_usage.go), and rolls child spend into run records and views. Each recorded `childSession` carries `session_id`, `role`, `started_at_ms`, `ended_at_ms`, `turn_count`, `end_clock`, `transcript`, plus:

- `model` (`string`, `omitempty`): the child's `<provider>/<model>` (or bare model ID when the harness records no provider), read from the child transcript's assistant messages or tool-result metadata; when a resumed child switches models mid-transcript, `models` (`[]string`, `omitempty`, deduplicated in order of appearance) lists each distinct model.
- Token counters (`input`, `output`, `cache_read`, `cache_write`, `tokens`), `tool_call_count`, and `cost_usd` (`*float64`, `omitempty`): summed across the child transcript (or estimated via `ChildCostEstimator` when the harness omits dollar cost), without emitting per-turn store writes while the child is active.

### 3.3 The Three-Tier Fan-Out Structure and Who Enforces It (`D-PSS4`, `D-PSS7`, [`OQ-PSS3`](#OQ-PSS3))

On 2026-11-20, the owner ruled on where subagent model tiering lives ([`D-PSS7`](#D-PSS7)):

> *"The tiering configuration should probably be tillr policy since the whole goal of tillr's seats is to abstract away what models are running in what roles."*

**Partly built on `HEAD` (`f998e4cf`):** `CompileSubagentPolicy` in [`subagent_policy.go`](../../tools/tillr-drain/internal/policy/subagent_policy.go) already compiles `<lane-dir>/subagent-policy.json` (`SubagentPolicyFile`) for `design` and read-only `plan` runs, pinning read-only roles (`scout`, `researcher`, `evidence-auditor`) to `policy.SeatList("scout")`. [`run-pi`](../../tools/tillr-run/backends/pi/run-pi) reads `subagent-policy.json` and passes `--subagents-model-settings` with strict `modelScope` (`enforce: true, strict: true`), and [`run-claude`](../../tools/tillr-run/backends/claude/run-claude) translates `subagent-policy.json` into read-only `--agents` definitions. [`OQ-PSS3`](#OQ-PSS3) is settled as Option B. Extending this existing `<lane-dir>/subagent-policy.json` pipeline to `build` runs and seat-level configuration (`D-PSS4`, `D-PSS7`, *designer's decision; the owner may overturn this*) is therefore ready to implement:

1. **Three-tier builder hierarchy (`D-PSS4`).**
   - **Parent (`build` seat):** full builder model from the seat's selected backend (`req.Route()`, `backend.Effort`). Owns diagnosis, cross-file coherence, git commit creation, verification, and `OBSTACLE:` reporting.
   - **Read-only `scout` child:** fast exploration model from policy; read-only tools only; no escalation.
   - **Write-capable `worker` child:** starts on the policy's mini worker model (`model`, `effort`). When a `worker` fails on reasoning or multi-constraint synthesis rather than a mechanical edit, the parent builder may re-invoke or resume `worker` on its escalation model - which defaults to the parent run's own selected model (`req.Route()`).
   - **Stuck-builder observability and one-shot read-only advisor ([`D-PSS9`](#D-PSS9), [`OQ-PSS3`](#OQ-PSS3), settled 2026-12-07):** Whenever a build worker gets stuck on a deep debugging problem (distinct from a design-plan gap) or escalates above its tier, the parent run must emit a typed terminal event that the drain surfaces and persists with the reason, parent backend/model, oracle-call state, and subsequent obstacle fields (`D-PSS9`). This parent-run observability path is independent of child-session telemetry: skipping the oracle and spawning no child must still record the deep-debugging or above-tier event. Under [`OQ-PSS3`](#OQ-PSS3) (Option B), a stuck builder may make **one logged, read-only `"oracle"` advisor call** to a stronger reasoning model per run (recorded in telemetry) before escalating the item back to the drain.

2. **Policy schema separating seat permissions from backend model IDs (`D-PSS7`, designer's decision).** Two seats in a personal profile may point to the same backend entry (for example `build` and `verify` sharing one model while `verify` is in `read_only_seats`). Policy therefore separates **which child roles a seat may spawn** from **which model IDs a harness backend binds to those roles**:
   - On `Policy` ([`policy.go`](../../tools/tillr-drain/internal/policy/policy.go)): optional `"seat_subagents": { "<seat>": ["scout", "worker", "oracle"] }`. When `seat_subagents` is present, any seat omitted from it (such as `scout`, `classify`, `triage`, or `verify`) spawns **no** subagents; when `seat_subagents` is omitted entirely, existing `design` and read-only `plan` compilation in `CompileSubagentPolicy` stays backward-compatible. `Policy.Check` refuses any `read_only_seats` entry whose `seat_subagents` lists `"worker"` (or any write-capable child role).
   - On `run.Backend` ([`request.go`](../../tools/tillr-run/run/request.go)): optional `"subagents"` map keyed by child role (`"scout"`, `"worker"`, and `"oracle"` for the single logged read-only advisor call ruled in [`OQ-PSS3`](#OQ-PSS3)), each carrying `{ "model": "<id>", "effort": "<optional>", "escalate_to_parent": <bool> }` (with `"worker"` allowing `escalate_to_parent: true` so the parent run's drawn `req.Route()` is automatically its escalation ceiling without repeating the model ID). The `oracle` entry alone may also carry `max_calls: 1`; `Policy.Check` rejects that field on every other role and rejects any oracle limit other than one. `Policy.Check` verifies that every backend reachable from a seat with non-empty `seat_subagents` (for adapters that support subagents, `run-pi` and `run-claude`) binds every listed child role to a non-empty `model`.

3. **Staged lane file and mechanical adapter enforcement (`D-PSS4`, `D-PSS7`, designer's decision).**
   - `CompileSubagentPolicy` in [`subagent_policy.go`](../../tools/tillr-drain/internal/policy/subagent_policy.go), staged by both `LaneStager` ([`stage.go`](../../tools/tillr-drain/drain/stage.go)) and `PlainStage` ([`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go)), extends `<lane-dir>/subagent-policy.json` (`SubagentPolicyFile`) with `parent_model`, `parent_effort`, per-role `access` (`"read_only"` or `"write"`), and escalation routes (`worker` allowing its mini model plus `parent_model`), emitting `"allowed_agents": []` when `seat_subagents` disables subagents for the seat. [`brief-template.md`](../../tools/tillr-run/backends/brief-template.md) (`## Seats`) replaces *"Your harness's configuration chooses those sub-agents' models; tillr's policy does not"* with the staged subagent role table for the run.
   - **`run-pi` ([`tools/tillr-run/backends/pi/run-pi`](../../tools/tillr-run/backends/pi/run-pi)):** keeps its `--subagents-model-settings` strict `modelScope` translation of `<lane-dir>/subagent-policy.json` (including `worker`'s `[miniModel, parentModel]` allow list) and loads a Tillr extension `subagent-policy.ts` calling `registerSubagentCapabilityCeiling({ allowedAgents })` so unlisted roles, empty `allowed_agents: []`, and out-of-scope model overrides are refused before any child process starts.
   - **`run-claude` ([`tools/tillr-run/backends/claude/run-claude`](../../tools/tillr-run/backends/claude/run-claude) and [`claude/landing.go`](../../tools/tillr-run/claude/landing.go)):** when `allowed_agents` is empty, appends `--disallowed-tools "Agent" "Task"`; when non-empty, translates `subagent-policy.json` into `--agents` definitions matching each role's `access` (read-only tools for `scout`/`researcher`/`evidence-auditor`/`oracle`; write tools for `worker`), and validates `Agent` / `Task` tool calls (`subagent_type` and `model`) in `tillr-run claude-landing pre-tool-use` against `<lane-dir>/subagent-policy.json`, returning `permissionDecision: "deny"` for any disallowed role or model.

---

## 4. Delivery Boundary: Dropping `--path` on Requests and Routing Fork vs Repo (`D-PSS8`)

On 2026-11-20, the owner ruled ([`D-PSS8`](#D-PSS8)):

> *"Do we still need path restrictions on `tillr item request`? If we drop those, it makes the fork boundary cleaner. A step in the workflow can figure out if the change is in the fork or the repo (or both) and route appropriately without the person filing needing to know where the code lives."*

**Built on `HEAD`:**

- [`request.go`](../../tools/tillr-item/internal/cli/request.go) deprecates and ignores `--path` (`f.Paths = nil` in [`item/request.go`](../../tools/tillr-item/item/request.go)).
- `PlanDelivery` in [`delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) inserts the read-only `classify` stage ahead of unanchored requests and workflows, recording `{ "kind": "repo" | "fork" | "both", "fork": "<name>", "write_paths": [...] }`, staging fork runs on `patch/<fork>` under `ReasonForkHeld` and repo runs under `ReasonPathHeld`.
- `settleDeliveryObstacle` in [`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) handles `OBSTACLE: delivery` (`FORK: <name>`) when a repo worker discovers mid-run that the change belongs in a fork (or `"both"`, preserving committed repo work and running the fork piece first), while candidate checks refuse direct `patch/<fork>` edits from a repo run.

---

## 5. Recorded Ruling: Same-Model Review and Verification

On 2026-11-20 ([`D-PSS1`](#D-PSS1)), the owner noted: *"Doesn't review also run in the same session now so it's the same model?"*

**Built on `HEAD` (`D-PSS5`, *designer's decision implementing `D-PSS1`; the owner may overturn this*):**

- In [`verify_return.go`](../../tools/tillr-drain/drain/verify_return.go), `verifyBuildSession` routes a `verify` stage's `not-done` refusal back to the writing builder's `WorkerSession` (resuming the warm session with the verifier's findings) unless the report carries `plan-wrong:`, which triggers `Replan`.
- Post-gate holistic diff review before landing (`review` seat, fresh-context independent session vs warm builder return) is owned by [diff review](./tillr-diff-review.md).

---

## 6. Carrying Predecessor Reports Across Workflow Expansion (`D-PSS6`)

When a workflow stage (`plan` in `planned-build@v1` or `scouts` in `scouted-design@v1`) replaces a downstream node via `may_replace`, dropping the predecessor stage's report forced the expanded nodes to re-read files the predecessor had already summarized.

**Built on `HEAD` (`D-PSS6`, *designer's decision; the owner may overturn this*):**

- `proposalPredecessorReport` in [`node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) captures the replacing node's extracted report, and [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) renders it as `### Previous stage report` (`PreviousReport` / `PreviousReportText`) in downstream expanded stages (verified in [`planned_build_test.go`](../../tools/tillr-drain/drain/planned_build_test.go)).

---

## 7. Open Questions

None. [`OQ-PSS1`](#OQ-PSS1) and [`OQ-PSS2`](#OQ-PSS2) were ruled by the owner on 2026-11-20, and [`OQ-PSS3`](#OQ-PSS3) was ruled by the owner on 2026-12-07; all three are recorded in the [Decision Ledger](#decision-ledger).

---

## Decision Ledger

| ID | Provenance & Decision | Date | Settled in | Built on `HEAD` |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PSS1"></a>`D-PSS1` | **Owner ruling.** Quoted verbatim: *"Why was scout asked to decide between build and design?"*; *"Anything that changes a design decision should be done by designer first, then implemented after."*; *"Most tasks are build tasks which shouldn't require a separate planning step."*; *"Should builder have subagents and spawn scouts and workers? The worker could use a mini model and escalate to the full model if needed."*; *"Doesn't review also run in the same session now so it's the same model?"* | 2026-11-20 | [§1.1](#11-the-owners-2026-11-20-rulings) | Partly ([`OQ-PSS1`](#OQ-PSS1), [`OQ-PSS2`](#OQ-PSS2), `D-PSS2`, `D-PSS3` telemetry, and `D-PSS5` built; builder subagent policy is specified by settled [`OQ-PSS3`](#OQ-PSS3) and remains unbuilt) |
| <a id="D-PSS2"></a>`D-PSS2` | **Designer's decision; the owner may overturn this.** `build` never edits `docs/design/` (`DesignDocumentRule`) and checks governing `docs/design/` decisions on turn 1 (`DesignDecisionRule`), raising `OBSTACLE: definition` (including on filed requests when policy maps `design`) so `design` updates `docs/` first and returns to a fresh `build` session. **Rejected:** letting `build` silently alter a settled design decision in code without a design record. | 2026-11-20 | [§1.4](#14-turn-1-design-escalation-from-build-d-pss1-d-pss2) | Yes (`68f10dbe`) |
| <a id="D-PSS3"></a>`D-PSS3` | **Designer's decision; the owner may overturn this.** Intra-item exploration and bounded file edits inside one `build` session use harness subagents (`scout`, `worker`) instead of `planned-build@v1 -> build-pieces@v1`, while `run.child-session` records each child's `model`, `models`, token counters, `tool_call_count`, and `cost_usd` at completion. Cross-commit work still uses `<topic>-plan.md` or `tillr item split`. **Rejected:** multi-node drain expansion for single-commit intra-item fan-out. | 2026-11-20 | [§3.1](#31-why-subagents-replace-single-item-build-piecesv1-without-replacing-companion-plans-d-pss3), [§3.2](#32-child-session-model-and-cost-telemetry-d-pss3-d-pss4-designer-specification) | Yes (`6237e76a`) |
| <a id="D-PSS4"></a>`D-PSS4` | **Designer's decision; the owner may overturn this.** Builder fan-out uses three model tiers (`build` parent orchestrator, read-only `scout` child, and mini `worker` child escalating to the parent's `req.Route()` model), staged as `<lane-dir>/subagent-policy.json` and enforced mechanically by `run-pi` (`--subagents-model-settings` + `allowedAgents`) and `run-claude` (`--agents` + `--disallowed-tools` + `PreToolUse`). **Rejected:** prompt-only instructions asking workers not to spawn stronger models. | 2026-11-20 | [§3.3](#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3) | Partly (`design` and read-only `plan` built in `f998e4cf`; `build` policy is specified by settled [`OQ-PSS3`](#OQ-PSS3) and remains unbuilt) |
| <a id="D-PSS5"></a>`D-PSS5` | **Designer's decision; the owner may overturn this.** Workflow `verify` returns `verify-not-done` to the writer's `WorkerSession` (`verifyBuildSession` in `verify_return.go`) unless `plan-wrong:` triggers `Replan`; post-gate diff review belongs to [diff review](./tillr-diff-review.md). | 2026-11-20 | [§5](#5-recorded-ruling-same-model-review-and-verification) | Yes |
| <a id="D-PSS6"></a>`D-PSS6` | **Designer's decision; the owner may overturn this.** When a stage replaces a downstream node via `may_replace`, `proposalPredecessorReport` carries the replacing stage's report into downstream node briefs as `PreviousReportText`. **Rejected:** forcing expanded nodes to re-discover predecessor findings from scratch. | 2026-11-20 | [§6](#6-carrying-predecessor-reports-across-workflow-expansion-d-pss6) | Yes |
| <a id="D-PSS7"></a>`D-PSS7` | **Owner ruling** (with designer schema in [§3.3](#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3)). Quoted verbatim: *"The tiering configuration should probably be tillr policy since the whole goal of tillr's seats is to abstract away what models are running in what roles."* Designer schema separates `Policy.seat_subagents` (per-seat allowed child roles) from `Backend.subagents` (per-backend child role models). | 2026-11-20 | [§3.3](#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3) | Partly (`CompileSubagentPolicy` built for `design`/`plan` in `f998e4cf`; `seat_subagents` / `Backend.subagents` is specified by settled [`OQ-PSS3`](#OQ-PSS3) and remains unbuilt) |
| <a id="D-PSS8"></a>`D-PSS8` | **Owner ruling.** Quoted verbatim: *"Do we still need path restrictions on `tillr item request`? If we drop those, it makes the fork boundary cleaner. A step in the workflow can figure out if the change is in the fork or the repo (or both) and route appropriately without the person filing needing to know where the code lives."* | 2026-11-20 | [§4](#4-delivery-boundary-dropping---path-on-requests-and-routing-fork-vs-repo-d-pss8) | Yes |
| <a id="OQ-PSS1"></a>[`OQ-PSS1`](#OQ-PSS1) | **Owner ruling.** Question: *"Should `tillr item request` stop choosing a seat and workflow at filing, letting the first step classify?"* Owner's verbatim answer: *"A"* (*"Unseated filing; first step classifies. Infer `design` when fenced only to `docs/design/`; else start on `build` (`single-worker@v1`), escalating design changes on turn 1 (`D-PSS2`) or building in 1 run. Drop `--workflow`; keep `--seat` only as an override."*). With `allowed_paths` retired by `R-VO2`, [§1.3](#13-unseated-request-filing-and-classify-driven-design-inference-oq-pss1-designer-specification) reads `write_paths` from `PlanDelivery`'s `classify` stage. | 2026-11-20 | [§1.3](#13-unseated-request-filing-and-classify-driven-design-inference-oq-pss1-designer-specification) | Yes (`fdb11592`, `68f10dbe`) |
| <a id="OQ-PSS2"></a>[`OQ-PSS2`](#OQ-PSS2) | **Owner ruling.** Question: *"Should `planned-build@v1` be retired for build requests while keeping a lightweight `classify` step?"* Owner's verbatim answer: *"A"* (*"Retire `planned-build@v1` for build requests; keep lightweight `classify`."*). [§2](#2-retiring-planned-buildv1-on-build-requests-while-keeping-companion-plan-planning-oq-pss2) switches `RequestDefaultWorkflow["build"]` to `"single-worker@v1"` while keeping `planned-build@v1.json` installed for `item-design-*` planning on `seat = "plan"` ([`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3)). | 2026-11-20 | [§2](#2-retiring-planned-buildv1-on-build-requests-while-keeping-companion-plan-planning-oq-pss2) | Yes (`fdb11592`) |
| <a id="D-PSS9"></a>`D-PSS9` | **Owner partial ruling (on [`OQ-PSS3`](#OQ-PSS3)).** Always surface and record when a build worker gets stuck on a deep debugging problem or escalates above its tier so we can test and observe the right escape-hatch policy from real runs: *"We should at least be able to surface this, record this, even if we don't act on this right now."* | 2026-12-07 | [§3.3](#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3) | No |
| <a id="OQ-PSS3"></a>[`OQ-PSS3`](#OQ-PSS3) | **Owner ruling.** Allow one logged, read-only `"oracle"` advisor call to a stronger reasoning model per run (recorded in telemetry) before escalating a stuck builder to the drain. Owner's verbatim answer: *"B"*. | 2026-12-07 | [§3.3](#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3) | No (unblocks companion plan task `subagent-policy-and-enforcement`) |
