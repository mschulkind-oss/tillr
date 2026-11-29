---
title: "Who chooses an item's seat, what the plan step is for, and how builders fan out — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-11-29
planning-actions: none
depends-on:
  - tillr-plan-step-and-seat-selection.md
summary: "Surveyed at commit 6b613338: D-PSS5, D-PSS6, D-PSS8, and filed-request OBSTACLE: definition routing in D-PSS2 are already built. Three single-commit build tasks (request-filing-defaults, classify-design-seat-routing, and child-session-model-telemetry) wait on no open question; a fourth build task (subagent-policy-and-enforcement) waits on OQ-PSS3 (strict parent-model ceiling vs one-shot read-only oracle exception)."
---

# Who Chooses an Item's Seat, What the Plan Step Is For, and How Builders Fan Out — Implementation Plan

Companion plan for [`tillr-plan-step-and-seat-selection.md`](./tillr-plan-step-and-seat-selection.md).

**Design stamped at:** 1190eee4d2fa35021d1b1f983ba3dca930fb9c2d

**Provenance:** All task boundaries, store columns, brief constants, staged lane files, and adapter wiring below are the designer's decisions implementing the owner's 2026-11-20 rulings ([`D-PSS1`](./tillr-plan-step-and-seat-selection.md#D-PSS1), [`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1), [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2), [`D-PSS7`](./tillr-plan-step-and-seat-selection.md#D-PSS7), and [`D-PSS8`](./tillr-plan-step-and-seat-selection.md#D-PSS8)); the owner may overturn any of them.

## Baseline on `HEAD` (`6b613338`) and architectural invariants

- **Already built (no task needed):**
  - [`D-PSS5`](./tillr-plan-step-and-seat-selection.md#D-PSS5): `verifyBuildSession` in [`verify_return.go`](../../tools/tillr-drain/drain/verify_return.go) returns `verify-not-done` to `WorkerSession`; post-gate diff review belongs to [`tillr-diff-review.md`](./tillr-diff-review.md).
  - [`D-PSS6`](./tillr-plan-step-and-seat-selection.md#D-PSS6): `proposalPredecessorReport` in [`node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) and `PreviousReportText` in [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) carry predecessor reports across `may_replace` expansions.
  - [`D-PSS8`](./tillr-plan-step-and-seat-selection.md#D-PSS8): `--path` is deprecated and ignored in [`request.go`](../../tools/tillr-item/request.go), `PlanDelivery` in [`delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) runs `classify` to record `{kind, write_paths}`, and `settleDeliveryObstacle` in [`obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) restages `OBSTACLE: delivery`.
  - [`D-PSS2`](./tillr-plan-step-and-seat-selection.md#D-PSS2) (design-document fence and `OBSTACLE: definition` routing): `DesignDocumentRule` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) and filed-request `ObstacleDefinition` routing in [`blocked.go`](../../tools/tillr-drain/drain/blocked.go) and [`obstacle.go`](../../tools/tillr-drain/drain/obstacle.go) are built (preserving typed `recordObstacleHold` holds for `owner`, `trunk`, and `seat` on filed requests per `TestRequestObstacleHoldsRecordKindAndFields` in [`obstacle_hold_test.go`](../../tools/tillr-drain/drain/obstacle_hold_test.go)).
- **`tools/tillr-drain` architecture guardrails (`TestArchitecture` in [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):**
  - `maxLoopFields = 159` and `maxLoopMutexes = 26`: add zero fields or mutexes to `drain.Loop`.
  - `drainAllowlist` is frozen: new logic belongs in `tools/tillr-drain/internal/<pkg>` (`internal/boundary/` or `internal/policy/`) with `<= 10`-line forwarding wrappers in `drain/*_bridge.go` and type aliases in `drain/*_aliases.go`.
  - Keep `planned-build@v1.json` and `build-pieces@v1.json` installed in `config/tillr/workflows/` so accepted mirrored designs (`item-design-*` on `seat = "plan"`, [`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3) in [`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)) and explicit workflow fixtures continue to pass.
  - Every commit touching `tools/tillr*` or `config/tillr/workflows/` runs `just format` and `just pack-sync` before committing.

## Scope & question holds

- **Ready to build now (`Waits on questions: none`):**
  - `request-filing-defaults` ([`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1), [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2)): drop `--workflow` from `tillr-item request`, record `request_words.seat_explicit`, and switch `RequestDefaultWorkflow["build"]` from `"planned-build@v1"` to `"single-worker@v1"`.
  - `classify-design-seat-routing` ([`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1), [`D-PSS2`](./tillr-plan-step-and-seat-selection.md#D-PSS2)): promote unoverridden `docs/design/`-only requests to `seat = "design"` after `classify` in `WorkflowForDelivery` and add `DesignDecisionRule` on `build` worker briefs.
  - `child-session-model-telemetry` ([`D-PSS3`](./tillr-plan-step-and-seat-selection.md#D-PSS3), [`D-PSS4`](./tillr-plan-step-and-seat-selection.md#D-PSS4)): record `model` (plus `models` when escalated mid-session) and `usage_cost_usd` on terminal `run.child-session` events in `tillr-run`.
- **Held on [`OQ-PSS3`](./tillr-plan-step-and-seat-selection.md#OQ-PSS3):**
  - `subagent-policy-and-enforcement` ([`D-PSS3`](./tillr-plan-step-and-seat-selection.md#D-PSS3), [`D-PSS4`](./tillr-plan-step-and-seat-selection.md#D-PSS4), [`D-PSS7`](./tillr-plan-step-and-seat-selection.md#D-PSS7), [`OQ-PSS3`](./tillr-plan-step-and-seat-selection.md#OQ-PSS3)): add `Policy.seat_subagents` and `Backend.subagents`, stage `<lane-dir>/subagents.json`, update `brief-template.md`, and enforce role and model bounds in `run-pi` and `run-claude` once [`OQ-PSS3`](./tillr-plan-step-and-seat-selection.md#OQ-PSS3) settles the ceiling rule.

## Tasks

### Task request-filing-defaults: Drop `--workflow` on `tillr item request`, record `seat_explicit`, and default `build` requests to `single-worker@v1`

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Writes:** `tools/tillr-item/request.go`, `tools/tillr-item/request_test.go`, `tools/tillr-item/item/request.go`, `tools/tillr-item/item/request_test.go`, `tools/tillr-item/internal/requestmeta/`, `tools/tillr-drain/drain/workflow_install_test.go`, `tools/tillr-item/README.md`, `tools/tillr-drain/README.md`, `docs/reference/tillr-item-graphs.md`, plus `just pack-sync` mirrors under `yolo-packs/tillr/`
- **Verify:** `go -C tools/tillr-item test ./... && go -C tools/tillr-drain test ./drain -run 'TestWorkflowInstall|TestARequest' && go -C tools/tillr test ./tillrdocs`
- **Criteria:**
  - **c1:** `tools/tillr-item/request.go` removes `--workflow` from the `tillr-item request` CLI flag set while keeping `RequestFiling.Workflow` on the Go struct for programmatic callers and tests ([§1.3](./tillr-plan-step-and-seat-selection.md#13-unseated-request-filing-and-classify-driven-design-inference-oq-pss1-designer-specification), [`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1)). `--seat` remains an optional override flag: omitting `--seat` sets `RequestFiling.SeatExplicit = false` and normalizes `Seat = "build"`, while passing `--seat <seat>` sets `RequestFiling.SeatExplicit = true`.
  - **c2:** `request_words` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) registers column `seat_explicit INTEGER NOT NULL DEFAULT 0` (`store.RegisterColumn`), `requestInputHash` includes `SeatExplicit` only when `true` so existing stored rows keep their `input_hash` while re-filings that add or drop `--seat` are distinguished, and `tools/tillr-item/internal/requestmeta` (re-exported as `item.RequestSeatExplicit`) answers `(bool, error)` read-only without registering DDL.
  - **c3:** `RequestDefaultWorkflow["build"]` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) changes from `"planned-build@v1"` to `"single-worker@v1"`, and `normalizeRequest` defaults any other valid `--seat` with empty `Workflow` to `"single-worker@v1"` (`RequestDefaultWorkflow["design"]` stays `"scouted-design@v1"`, and `config/tillr/workflows/planned-build@v1.json` and `build-pieces@v1.json` stay installed for `item-design-*` planning under [`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3)) ([§2](./tillr-plan-step-and-seat-selection.md#2-retiring-planned-buildv1-on-build-requests-while-keeping-companion-plan-planning-oq-pss2), [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2)).
  - **c4:** `tools/tillr-item` and `tools/tillr-drain/drain/workflow_install_test.go` tests, `tools/tillr-item/README.md`, `tools/tillr-drain/README.md`, `docs/reference/tillr-item-graphs.md`, `just format --check`, `just pack-sync`, and `go -C tools/tillr test ./tillrdocs` pass.

### Task classify-design-seat-routing: Route unoverridden `docs/design/`-only requests to `design` after `classify` and add turn-1 `DesignDecisionRule` on `build`

- **Seat:** build
- **After:** request-filing-defaults
- **Waits on questions:** none
- **Writes:** `tools/tillr-drain/internal/boundary/delivery.go`, `tools/tillr-drain/internal/boundary/delivery_test.go`, `tools/tillr-drain/drain/boundary.go`, `tools/tillr-drain/drain/plan.go`, `tools/tillr-drain/drain/stage.go`, `tools/tillr-drain/drain/plain_stage.go`, `tools/tillr-drain/drain/delivery_routing_test.go`, `tools/tillr-drain/drain/brief_seats_test.go`, plus `just pack-sync` mirrors under `yolo-packs/tillr/`
- **Verify:** `go -C tools/tillr-drain test . ./internal/boundary ./drain -run 'TestArchitecture|TestDelivery|TestBrief|TestFiledRequest|TestRequestObstacle'`
- **Criteria:**
  - **c1:** In [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) (`PlanDelivery` / `WorkflowForDelivery`, wired from `drain` without adding fields or mutexes to `drain.Loop`), when an unanchored filed request with `SeatExplicit == false` completes its read-only `classify` stage with `delivery.Kind == "repo"` and a non-empty `delivery.WritePaths` whose normalized paths all lie inside `docs/design/` (`strings.HasPrefix(p, "docs/design/")`), the subsequent `work` stage's `Seat` is set to `"design"` (running one warm `design` session with its `write_paths` claimed) ([§1.3](./tillr-plan-step-and-seat-selection.md#13-unseated-request-filing-and-classify-driven-design-inference-oq-pss1-designer-specification), [`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1)). Whenever `SeatExplicit == true`, `delivery.Kind` is `"fork"` or `"both"`, or any path in `delivery.WritePaths` lies outside `docs/design/`, `work` keeps `recorded.Seat`.
  - **c2:** [`stage.go`](../../tools/tillr-drain/drain/stage.go) and [`plain_stage.go`](../../tools/tillr-drain/drain/plain_stage.go) add `DesignDecisionRule` on `build`-seat worker briefs (leaving `DesignDocumentRule` byte-identical so `TestBriefDesignDocumentRuleBySeat` stays intact) instructing `build` on turn 1 to check governing `docs/design/` decisions before editing code and, when fulfilling the task alters or requires a design decision not settled there, to stop immediately with `OBSTACLE: definition` (`CRITERIA:`, `EVIDENCE:`, and `DECISIONS:` where applicable) so `design` updates `docs/design/` first ([§1.4](./tillr-plan-step-and-seat-selection.md#14-turn-1-design-escalation-from-build-d-pss1-d-pss2), [`D-PSS2`](./tillr-plan-step-and-seat-selection.md#D-PSS2)).
  - **c3:** Unit and drain tests verify `classify` -> `design` promotion on unoverridden `docs/design/`-only `write_paths`, preservation of `build` when `--seat build` was explicit or `write_paths` includes non-`docs/design/` files, presence of `DesignDecisionRule` on `build` briefs (and absence on `design`/`plan`/`verify`/`scout`), `TestArchitecture`, `just format --check`, and `just pack-sync`.

### Task child-session-model-telemetry: Record child `model`, `models`, and `usage_cost_usd` on terminal `run.child-session` events

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Writes:** `tools/tillr-run/run/progress.go`, `tools/tillr-run/run/progress_test.go`, plus `just pack-sync` mirrors under `yolo-packs/tillr/`
- **Verify:** `go -C tools/tillr-run test ./run -run 'TestChild|TestProgress'`
- **Criteria:**
  - **c1:** `sessionFacts` and `childSession` in [`tools/tillr-run/run/progress.go`](../../tools/tillr-run/run/progress.go) extract assistant message models (`<provider>/<model>` when `provider` is present, else bare `model`, falling back to tool-result metadata `model`) and sum assistant `usage.cost.total`, populating `Model string` (`json:"model,omitempty"`), `Models []string` (`json:"models,omitempty"`, included when more than one distinct model ran across the child transcript), and `UsageCostUSD *float64` (`json:"usage_cost_usd,omitempty"`) once `ended` is true without emitting per-turn store writes while the child is active ([§3.2](./tillr-plan-step-and-seat-selection.md#32-child-session-model-and-cost-telemetry-d-pss3-d-pss4-designer-specification), [`D-PSS3`](./tillr-plan-step-and-seat-selection.md#D-PSS3)).
  - **c2:** Tests in `tools/tillr-run/run/progress_test.go` verify single-model child sessions, mid-session model escalation (`models` carrying mini then parent model), missing-cost transcripts (`usage_cost_usd` omitted rather than zero-fabricated), and malformed observation isolation (`run.observation-error` without killing the parent run), with `just format --check` and `just pack-sync` green.

### Task subagent-policy-and-enforcement: Add Tillr subagent policy table, stage `<lane-dir>/subagents.json`, and enforce child roles and models in `run-pi` and `run-claude`

- **Seat:** build
- **After:** classify-design-seat-routing, child-session-model-telemetry
- **Waits on questions:**
  - [`docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS3`](./tillr-plan-step-and-seat-selection.md#OQ-PSS3) — settles whether `build` subagents cap strictly at the parent builder's model (Option A) or permit a bounded one-call read-only `oracle` above `parent_model` (Option B)
- **Writes:** `tools/tillr-run/run/request.go`, `tools/tillr-run/run/request_test.go`, `tools/tillr-drain/internal/policy/policy.go`, `tools/tillr-drain/internal/policy/subagents.go`, `tools/tillr-drain/internal/policy/subagents_test.go`, `tools/tillr-drain/drain/policy_bridge.go`, `tools/tillr-drain/drain/policy_aliases.go`, `tools/tillr-drain/drain/stage.go`, `tools/tillr-drain/drain/plain_stage.go`, `tools/tillr-run/backends/brief-template.md`, `tools/tillr-run/backends/pi/run-pi`, `tools/tillr-run/backends/pi/subagent-policy.ts`, `tools/tillr-run/backends/pi/testdata/`, `tools/tillr-run/backends/claude/run-claude`, `tools/tillr-run/claude/landing.go`, `tools/tillr-run/claude/landing_test.go`, `config/tillr/backend-policy.json`, `tools/tillr-drain/README.md`, `docs/reference/tillr-claude-backend.md`, plus `just pack-sync` mirrors under `yolo-packs/tillr/`
- **Verify:** `go -C tools/tillr-run test ./... && go -C tools/tillr-drain test . ./internal/policy ./drain -run 'TestArchitecture|TestPolicy|TestSubagent|TestBrief' && go -C tools/tillr test ./tillrdocs`
- **Criteria:**
  - **c1:** `Policy` (`tools/tillr-drain/internal/policy/`) and `run.Backend` (`tools/tillr-run/run/request.go`) add optional `seat_subagents` (per-seat allowed child roles) and `Backend.subagents` (per-role `{model, effort, escalate_to_parent}`, plus `max_calls: 1` on `oracle` only if [`OQ-PSS3`](./tillr-plan-step-and-seat-selection.md#OQ-PSS3) rules Option B) ([§3.3](./tillr-plan-step-and-seat-selection.md#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3), [`D-PSS4`](./tillr-plan-step-and-seat-selection.md#D-PSS4), [`D-PSS7`](./tillr-plan-step-and-seat-selection.md#D-PSS7)). `Policy.Check` refuses `read_only_seats` that list `"worker"` (or any write-capable child role), refuses missing role bindings on `run-pi` / `run-claude` backends reachable from `seat_subagents`, enforces [`OQ-PSS3`](./tillr-plan-step-and-seat-selection.md#OQ-PSS3)'s ceiling rule, and keeps existing policies without `seat_subagents` valid (defaulting to no child roles when `seat_subagents` is explicitly `{}` and backward-compatible unset staging when omitted). `config/tillr/backend-policy.json` illustrates the specimen fields.
  - **c2:** `LaneStager` and `PlainStage` stage `<lane-dir>/subagents.json` for the run's `(seat, backend, route)` and replace the outdated sentence in [`brief-template.md`](../../tools/tillr-run/backends/brief-template.md) (`## Seats`) so worker briefs state the staged Tillr subagent roles and escalation rule rather than claiming Tillr's policy does not choose subagent models.
  - **c3:** `run-pi` (`tools/tillr-run/backends/pi/run-pi` and `subagent-policy.ts`) enforces `<lane-dir>/subagents.json` via `--subagents-model-settings <lane-dir>/subagents-models.json` (`SessionModelSettingsV1` with `modelScope: {enforce: true, strict: true}`) and `registerSubagentCapabilityCeiling({allowedAgents})`, refusing unlisted roles and out-of-scope models (while allowing `worker` to escalate from its default mini model to `parent_model`).
  - **c4:** `run-claude` (`tools/tillr-run/backends/claude/run-claude` and `tools/tillr-run/claude/landing.go`) enforces `<lane-dir>/subagents.json` by passing `--disallowed-tools "Agent" "Task"` when `roles` is empty, passing `--agents <lane-dir>/claude-agents.json` when non-empty, and denying disallowed `subagent_type` or `model` values in `claude-landing pre-tool-use`, verified by adapter and hook tests with `TestArchitecture`, `just format --check`, `just pack-sync`, and `go -C tools/tillr test ./tillrdocs` green.
