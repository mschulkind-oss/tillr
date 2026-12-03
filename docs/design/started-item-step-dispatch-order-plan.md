---
title: "Started-item step dispatch order and pass-over recording — implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-03
planning-actions: none
depends-on:
  - started-item-step-dispatch-order.md
summary: "Three-task implementation plan (s1–s3) for docs/design/started-item-step-dispatch-order.md against HEAD 5ba4dd1f: all three tasks (s1 in 22e115d2, s2 in 07ef040b, s3 in aca24d3d) are built on HEAD. Conditional Slice S4 is not scheduled under OQ-SSD2 Option A."
vantage:
  status-chip: true
---

# Started-item step dispatch order and pass-over recording — implementation plan

**Status:** 2026-12-03 (verified at `5ba4dd1f`; `MEASURED: go -C tools/tillr test -timeout 60s ./eventcontract`, `go -C tools/tillr-drain test -timeout 60s ./internal/readystephold ./internal/storelog ./internal/dispatchorder`, `go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestReadyStepHold|TestStartedItem|TestWhyReadyStepHoldAndTransitions)'`, and `go -C tools/tillr-view test -timeout 60s . -run '^(TestWaitingReadyStepHoldAndDegradation|TestItemHistoryReadyStepHoldTransitionsAndMissingTable)$'` pass). Every task in this plan (`s1`–`s3`) has landed on `HEAD`.
**Design:** [`started-item-step-dispatch-order.md`](./started-item-step-dispatch-order.md)
**Design stamped at:** `843bfa6aa4a88313e763866f935964a920b1af61`
**Tree verified at:** `5ba4dd1f` (2026-12-03)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`s1` through `s3`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`OQ-SSD1`](./started-item-step-dispatch-order.md#OQ-SSD1)–[`OQ-SSD2`](./started-item-step-dispatch-order.md#OQ-SSD2) Option A pruned on 2026-12-02 under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), and [`D-SSD1`](./started-item-step-dispatch-order.md#D-SSD1)–[`D-SSD3`](./started-item-step-dispatch-order.md#D-SSD3)) translating [Section 5 of the parent design](./started-item-step-dispatch-order.md#5-follow-up-build-items). All three tasks (`s1`–`s3`) are built on `HEAD` (`22e115d2`, `07ef040b`, `aca24d3d`). Conditional Slice `S4` (build-outage first-step throttling) is not scheduled under [`OQ-SSD2`](./started-item-step-dispatch-order.md#OQ-SSD2) Option A (keep dispatch work-conserving during `build` backend window closures).

Sequential `After:` edges (`s1 -> s2`, with `s3` independent) keep each landing small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and separate pass-over observability from dispatch ordering.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor three repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place new ready-step-hold transition logic under `tools/tillr-drain/internal/readystephold/` with a `// tillr-arch:` header in `doc.go`), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Event contract, pack mirror, Go formatting, and `tillrdocs`.** Register `drain.ready-step-held` in both [`tools/tillr-drain/internal/storelog/events.go`](../../tools/tillr-drain/internal/storelog/events.go) and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json). Stage new Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md`.
3. **Companion stamp stability.** Tasks `s1` through `s3` must **not** edit [`started-item-step-dispatch-order.md`](./started-item-step-dispatch-order.md), keeping `**Design stamped at:**` valid while sibling tasks sync.

## Tasks

### Task s1: Record transition-only ready-step pass-over holds in the store

**Status:** Built (`22e115d2`).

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

**Status:** Built (`07ef040b`).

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

**Status:** Built (`aca24d3d`).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/dispatchorder ./drain -run 'Promote|DispatchOrder|ReadyStep|StartedItem' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/dispatchorder/dispatchorder.go`](../../tools/tillr-drain/internal/dispatchorder/dispatchorder.go) and [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) implement started-item ready-step precedence per [`OQ-SSD1`](./started-item-step-dispatch-order.md#OQ-SSD1) Option A and [`D-SSD1`](./started-item-step-dispatch-order.md#D-SSD1) (designer's decision; owner may overturn): within the same priority class — ordinary with ordinary, express with express, trunk fixers and rewrites unchanged above both — any dispatchable ready later step outranks any unstarted first step regardless of rank, ordered by remaining distance to landing with `verify`/evaluator before `work`, then `promoteBlockers`, `rank`, and `item_id`; `express` remains the preemption mechanism for urgent new work.
  - **c2:** Dispatch remains strictly work-conserving: a started item's ready later step held by `ReasonPathHeld`, `ReasonForkHeld`, or `ReasonBackendWindow` never stalls a disjoint unstarted item from claiming an open slot ([Section 3](./started-item-step-dispatch-order.md#3-testing-dispatch-order-against-total-landed-work)), and under [`OQ-SSD2`](./started-item-step-dispatch-order.md#OQ-SSD2) Option A, `build` backend window closures do not throttle independent `classify`/`plan` first steps.
  - **c3:** Targeted planner unit and multi-pass loop tests cover ready-later-step vs. unstarted-first-step ordering, `verify` before `work`, path-held work-conserving skip, blocker promotion, express/fixer class isolation, `TestArchitecture`, `just format`, and `just pack-sync`.
