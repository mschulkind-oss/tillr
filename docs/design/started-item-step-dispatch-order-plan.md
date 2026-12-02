---
title: "Started-item step dispatch order and pass-over recording — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - started-item-step-dispatch-order.md
summary: "Four-task implementation plan (s1–s4) for docs/design/started-item-step-dispatch-order.md: transition-only store recording for ready-step pass-over holds (s1), surfacing current and historical pass-overs in tillr-drain why, tillr-view waiting, and item history (s2), started-item ready-step dispatch precedence within priority class gated on OQ-SSD1 (s3), and conditional build-outage first-step throttling gated on OQ-SSD2 (s4)."
vantage:
  status-chip: true
---

# Started-item step dispatch order and pass-over recording — implementation plan

**Design:** [`started-item-step-dispatch-order.md`](./started-item-step-dispatch-order.md)
**Design stamped at:** `8b20d607d56d7a3811bb373e51b02ecba00db819`

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`s1` through `s4`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-SSD1`](./started-item-step-dispatch-order.md#D-SSD1)–[`D-SSD3`](./started-item-step-dispatch-order.md#D-SSD3)) translating [Section 5 of the parent design](./started-item-step-dispatch-order.md#5-follow-up-build-items). Under [per-step question holds](./tillr-per-step-question-holds.md), tasks `s1` and `s2` wait on no open question (`Waits on questions: none`) and are immediately dispatchable; task `s3` waits on [`OQ-SSD1`](./started-item-step-dispatch-order.md#OQ-SSD1), and conditional task `s4` waits on [`OQ-SSD2`](./started-item-step-dispatch-order.md#OQ-SSD2).

Sequential `After:` edges (`s1 -> s2`, `s3 -> s4`) keep each landing small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and separate pass-over observability from dispatch ordering.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor three repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place new ready-step-hold transition logic under `tools/tillr-drain/internal/readystephold/` with a `// tillr-arch:` header in `doc.go`), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Event contract, pack mirror, Go formatting, and `tillrdocs`.** Register `drain.ready-step-held` in both [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json). Stage new Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md`.
3. **Companion stamp stability.** Tasks `s1` through `s4` must **not** edit [`started-item-step-dispatch-order.md`](./started-item-step-dispatch-order.md), keeping `**Design stamped at:**` valid while sibling tasks sync.

## Tasks

### Task s1: Record transition-only ready-step pass-over holds in the store

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Creates:** `tools/tillr-drain/internal/readystephold/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./eventcontract && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/readystephold ./internal/storelog ./drain -run 'ReadyStepHold|PassOver' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/storelog/schema.go`](../../tools/tillr-drain/internal/storelog/schema.go) registers the additive `ready_step_holds` projection table (`item_id`, `run_id`, `node`, `seat`, `reason`, `deferred_by`, `contended_paths_json`, `first_held_at`, `last_pass_id`) via `store.RegisterDDL`, and [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) plus [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) register `drain.ready-step-held` ([Section 4](./started-item-step-dispatch-order.md#4-recording-ready-step-pass-overs-in-the-store), [`D-SSD2`](./started-item-step-dispatch-order.md#D-SSD2)).
  - **c2:** A new internal package `tools/tillr-drain/internal/readystephold/` (with `// tillr-arch:` header in `doc.go`) implements transition-only reconciliation: insert `ready_step_holds` and emit `drain.ready-step-held` (with `reason`, `deferred_by`, sorted `contended_paths`, `seat`, `backend`, `pass_id`, and `node`) when a ready next step (`work.Ready == true`) resolves to `ActionHold` (`ReasonPathHeld`, `ReasonAgentLimit`, `ReasonNoLane`, `ReasonWorktreeBound`, `ReasonForkHeld`, or `ReasonBackendWindow`) with no active row; update the row and emit a new `drain.ready-step-held` event only when `(reason, deferred_by)` changes; write zero events when `(reason, deferred_by)` is unchanged across consecutive passes; and delete the `ready_step_holds` row when the ready step is dispatched, cancelled, or no longer ready.
  - **c3:** [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) (`(*Loop).passMode` and `(*Loop).applyPlanRecorded`) invokes `readystephold` reconciliation for every planning pass without altering `persistentHold` semantics or adding per-pass steady-state writes.
  - **c4:** Targeted tests in `tools/tillr-drain/internal/readystephold`, `tools/tillr-drain/internal/storelog`, and `tools/tillr-drain/drain` prove zero duplicate `drain.ready-step-held` events across unchanged consecutive passes, transition emission when `(reason, deferred_by)` changes (including sorted `contended_paths` for `ReasonPathHeld`), immediate row deletion on dispatch or readiness loss, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task s2: Surface ready-step pass-over holds in `tillr-drain why`, `tillr-view waiting`, and item history

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Why|ReadyStepHold' && go -C tools/tillr-view test . -run 'Waiting|ItemHistory|ReadyStepHold' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) reads `ready_step_holds` and recent `drain.ready-step-held` events for ready-step items so `tillr-drain why` (text and `--json`) reports the current pass-over reason, `deferred_by` holder, contended paths, hold start/duration (`first_held_at`), and recent pass-over transition history without re-running historical planner passes ([Section 4](./started-item-step-dispatch-order.md#4-recording-ready-step-pass-overs-in-the-store), [`D-SSD3`](./started-item-step-dispatch-order.md#D-SSD3)).
  - **c2:** [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) and [`tools/tillr-view/item_history.go`](../../tools/tillr-view/item_history.go) surface the current `ready_step_holds` detail and historical `drain.ready-step-held` transitions on read faces with zero store mutations and clean degradation on older stores lacking `ready_step_holds`.
  - **c3:** Targeted tests in `tools/tillr-drain/drain` and `tools/tillr-view` verify live `why` / `waiting` output, retrospective item-history transitions, missing-table degradation, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task s3: Dispatch dispatchable ready later steps ahead of unstarted first steps within priority class

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** [`docs/design/started-item-step-dispatch-order.md#OQ-SSD1`](./started-item-step-dispatch-order.md#OQ-SSD1)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/dispatchorder ./drain -run 'Promote|DispatchOrder|ReadyStep|StartedItem' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/dispatchorder/dispatchorder.go`](../../tools/tillr-drain/internal/dispatchorder/dispatchorder.go) and [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) implement started-item ready-step precedence per the owner's ruling on [`OQ-SSD1`](./started-item-step-dispatch-order.md#OQ-SSD1) (default design [`D-SSD1`](./started-item-step-dispatch-order.md#D-SSD1): within the same priority class — ordinary with ordinary, express with express, trunk fixers and rewrites unchanged above both — dispatchable ready later steps outrank unstarted first steps, ordered by remaining distance to landing with `verify`/evaluator before `work`, then `promoteBlockers`, `rank`, and `item_id`).
  - **c2:** Dispatch remains strictly work-conserving: a started item's ready later step held by `ReasonPathHeld`, `ReasonForkHeld`, or `ReasonBackendWindow` never stalls a disjoint unstarted item from claiming an open slot ([Section 3](./started-item-step-dispatch-order.md#3-testing-dispatch-order-against-total-landed-work)).
  - **c3:** Targeted planner unit and multi-pass loop tests cover ready-later-step vs. unstarted-first-step ordering, `verify` before `work`, path-held work-conserving skip, blocker promotion, express/fixer class isolation, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task s4: Cap unstarted `classify`/`plan` first steps during `build` backend window closures (conditional)

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s3
- **Waits on questions:** [`docs/design/started-item-step-dispatch-order.md#OQ-SSD2`](./started-item-step-dispatch-order.md#OQ-SSD2)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'BackendWindow|ReadyBuildWIP|Throttle' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Built only if the owner selects Option B of [`OQ-SSD2`](./started-item-step-dispatch-order.md#OQ-SSD2) (cancelled/empty under Option A). When `seat=build` is closed on `ReasonBackendWindow` and the count of ready-for-build items held on `ReasonBackendWindow` reaches the configured multiple of `ordinary_lanes`, [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) holds new unstarted `classify`/`plan` first steps while continuing to dispatch non-build work and unblocked ready steps.
  - **c2:** Targeted tests cover threshold enforcement, release when `build` reopens, `TestArchitecture`, `just format`, and `just pack-sync`.
