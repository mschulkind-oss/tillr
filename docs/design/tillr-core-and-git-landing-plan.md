---
title: "tillr is a core of queues and graphs, and landing changes in Git is one charter on top of it — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - tillr-core-and-git-landing.md
summary: "Five-task implementation plan (cg1–cg5) for the remaining core-and-view units in tillr-core-and-git-landing.md Section 8.5: charter finished-state counts and landing-gated Observatory views (cg1), Item-page detail panel via the detail hook (cg2), blocked-item waiting parity across CLI and HTTP (cg3), charter-declared graph_policy and workflow-size-budget hold (cg4), and after-completion hook execution with tillr-loop after-completion and design graduation (cg5)."
vantage:
  status-chip: true
---

# tillr is a core of queues and graphs, and landing changes in Git is one charter on top of it — implementation plan

**Design:** [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md)
**Design stamped at:** `118f07b5e147349681e01fa06c8e4bff0e50f29b`

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`cg1` through `cg5`), item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-CG1`](./tillr-core-and-git-landing.md#decision-ledger)–[`D-CG10`](./tillr-core-and-git-landing.md#decision-ledger)) translating [Section 8.5 of the parent design](./tillr-core-and-git-landing.md#85-the-unbuilt-units). Every question in [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) is settled, so all five tasks carry `Waits on questions: none` and are immediately dispatchable. Downstream charter extensions (per-kind lifecycles and owner handoffs, non-landing `release-run` / `evaluator_slot` / `TakePlainBoundary`, and moving `git-landing` post-worker steps into item-graph nodes) belong to the sibling designs mapped in [Section 7 of the parent design](./tillr-core-and-git-landing.md#7-where-follow-up-charter-and-non-landing-gaps-live) and are not duplicated here.

Sequential `After:` edges (`cg1 -> cg2 -> cg3 -> cg4 -> cg5`) keep commits small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and avoid concurrent-lane collisions across `tools/tillr-view/`, `tools/tillr/definition/`, `tools/tillr-drain/`, and `tools/tillr/buildstamp/support-revision`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `cg4` and `cg5` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new domain `.go` file directly in `tools/tillr-drain/drain/` (`drainAllowlist` is frozen; place any new drain helper package under `tools/tillr-drain/internal/<pkg>` with an integer `// tillr-arch: layer=<N> imports=<csv>` comment on `doc.go`), keep any `*_bridge.go` or `*_aliases.go` wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings (`maxLoopFields = 159`, `maxLoopMutexes = 26`).
2. **Pack mirror, Go formatting, and `tillrdocs` (`just format` and `just pack-sync`).** Stage any newly created files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md` (`CheckNoFlagTable` in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)); name subcommands in prose or runnable fenced examples and let `--help` carry flags.
3. **Legacy and `git-landing` compatibility (`D-CG3`).** Under `git-landing` the queue behaves identically, existing suites pass unchanged, and stores created before these changes open and drain. Embedded [`tools/tillr/definition/landing.json`](../../tools/tillr/definition/landing.json) keeps `hooks: null` and validates unchanged.
4. **Companion stamp stability.** Tasks `cg1` through `cg4` must **not** edit [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md), keeping `**Design stamped at:**` valid while remaining tasks sync; Task `cg5` graduates both [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) and this plan to `stage: BUILT` (`status: implemented`), updates the Decision Ledger `Built` marks for `D-CG6`–`D-CG9`, and refreshes `**Design stamped at:**` in the same commit.

## Tasks

### Task cg1: Expose charter `completes` and `finished_by_state` counts and hide landing-only Observatory UI

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'NonLanding|CharterFinished|Snapshot|Landings|Status' && npm --prefix tools/tillr-view/web test -- --run && npm --prefix tools/tillr-view/web run typecheck && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-view/main.go`](../../tools/tillr-view/main.go) (`view.status`) and [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) / [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) (`GET /api/v1/snapshot`) include `completes` (from `declared.Parsed.Completes`) and `finished_by_state` (`map[string]int`, seeded with `0` for every state in `declared.Parsed.Finished` so zero-count outcomes remain countable), while `GET /api/v1/landings` continues to return HTTP `200` with an empty list on non-landing stores ([Unit 1](./tillr-core-and-git-landing.md#85-the-unbuilt-units), `D-CG6`).
  - **c2:** In the Observatory web UI ([`tools/tillr-view/web/src/models/types.ts`](../../tools/tillr-view/web/src/models/types.ts), [`tools/tillr-view/web/src/components/ObservatoryShell.tsx`](../../tools/tillr-view/web/src/components/ObservatoryShell.tsx), and header summary components), when `snapshot.completes !== "landing"`, hide landing-only navigation items (Trunk / Landings) and landing-only header bands while preserving the base Observatory layout ([`OQ-PR5`](../tillr/decision-provenance-review.md#OQ-PR5)) and showing `finished_by_state` counts cleanly.
  - **c3:** Go tests in [`tools/tillr-view/non_landing_test.go`](../../tools/tillr-view/non_landing_test.go) and Vitest tests in `tools/tillr-view/web/tests/` verify zero-seeded `finished_by_state` and `completes` on both `view.status` and `/api/v1/snapshot`, `200 []` on `GET /api/v1/landings` for non-landing stores, and hidden Trunk/landing UI when `completes !== "landing"` (with unchanged `git-landing` behavior); `just format` + `just pack-sync` pass.

### Task cg2: Add `GET /api/v1/items/{id}/detail` from the charter `detail` hook and render the Item detail panel

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** cg1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'ItemDetail|DetailHook|NonLanding' && npm --prefix tools/tillr-view/web test -- --run && npm --prefix tools/tillr-view/web run typecheck && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) serves `GET /api/v1/items/{id}/detail`: it reads `body_ref` and `store.definition` inside a short `ReadTx` and closes the SQLite reader before spawning any subprocess; returns `{"status":"absent"}` when `body_ref == ""` or `hooks.names` omits `"detail"`; otherwise executes `<argv> detail --body-ref <ref> --root <root>` under a 5-second timeout (setting `GIT_CEILING_DIRECTORIES` when `Completes != "landing"`) and maps exit `0` with a valid `record.Envelope` of kind `item.detail` to `{"status":"ok","payload":...}`, exit `1` to `{"status":"none"}`, and exit `>= 2`, timeout, or malformed JSON to `{"status":"fault","detail":...}` ([Unit 2](./tillr-core-and-git-landing.md#85-the-unbuilt-units), `D-CG7`).
  - **c2:** [`tools/tillr-view/web/src/components/ItemDetailPane.tsx`](../../tools/tillr-view/web/src/components/ItemDetailPane.tsx) and [`tools/tillr-view/web/src/models/api.ts`](../../tools/tillr-view/web/src/models/api.ts) fetch `/api/v1/items/{id}/detail` independently of `/api/v1/items/{id}` and render the `ok` payload, `none`/`absent` omission, and inline `fault` notice without failing or blocking the rest of the Item page.
  - **c3:** Go tests in `tools/tillr-view/` cover all four hook outcomes (`absent`, `ok`, `none`, `fault` including timeout and malformed JSON) plus `GIT_CEILING_DIRECTORIES` isolation for non-landing stores, and Vitest tests cover the Item-page detail panel rendering; `just format` + `just pack-sync` pass.

### Task cg3: Pin `blocked`-item waiting parity across `tillr view waiting` and `GET /api/v1/waiting`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** cg2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test . -run 'Waiting' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-view/waiting_internal_test.go`](../../tools/tillr-view/waiting_internal_test.go) adds parity assertions comparing `tillr view waiting` (CLI JSON) and `GET /api/v1/waiting` (HTTP API) for planned `blocked` items carrying `waiting_on` metadata with `waiter: "owner"`, `waiter: "design"`, and `waiter: "item:<id>"` alongside recorded `hold` dispatches ([Unit 4](./tillr-core-and-git-landing.md#85-the-unbuilt-units)).
  - **c2:** Any CLI/HTTP projection divergence uncovered in [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) or [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) is fixed so both faces agree on `class`, `why`, `mover`, and `where` for all three waiter shapes, with no regression in existing `TestWaiting*` tests; `just format` + `just pack-sync` pass.

### Task cg4: Add charter `graph_policy` (`allow_downstream_insert`, `allow_append_after_finished`, `max_expanded_nodes`) and `workflow-size-budget` hold

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** cg3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition ./watch -run 'GraphPolicy|Definition|Charter|Lint' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./holdrules -run 'GraphProposal|GraphPolicy|SizeBudget|WorkflowSize' && go -C tools/tillr-view test . -run 'TestWaitingEveryDrainReasonHasARule' && go run -C tools/tillr ./cmd/tillr-docs-check && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) adds an optional `GraphPolicy` struct (`allow_downstream_insert`, `allow_append_after_finished`, `max_expanded_nodes` with `0` = unlimited), validates that `allow_append_after_finished: true` is accepted only when the charter declares at least one transition from a `finished` state back to `ready` and rejects negative `max_expanded_nodes`, and [`tools/tillr/watch/lint_charter.go`](../../tools/tillr/watch/lint_charter.go) validates `graph_policy` cleanly while keeping `landing.json` valid unchanged ([Unit 3](./tillr-core-and-git-landing.md#85-the-unbuilt-units), `D-CG8`).
  - **c2:** [`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go) enforces `graph_policy`: when `allow_downstream_insert` is `true`, a running stage's `graph.proposal` may insert one tracked stage or sub-workflow immediately downstream of itself with matching input/output shape without altering its own started node; when `allow_append_after_finished` is `true`, stages may be appended on reopen while keeping prior `node_runs` and `node_artifacts` immutable; all four core invariants (single-writer store transaction recording `graph_revisions` and `drain.graph-changed`, no started node altered, no self-replacement, and downstream input/output shape check) remain unconditional.
  - **c3:** [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) hold an item whose expanded workflow exceeds `graph_policy.max_expanded_nodes` as `workflow-size-budget` naming `owner` as mover (never a silent refusal), `TestArchitecture` and `TestWaitingEveryDrainReasonHasARule` pass, [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md) documents `graph_policy` without a flag table, and `just format` + `just pack-sync` pass.

### Task cg5: Invoke `after-completion` hook, add `tillr-loop after-completion`, and graduate the design to `BUILT`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** cg4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'AfterCompletion|HookCompletion|RecordedVerdict' && go -C tools/tillr-loop test ./... -run 'AfterCompletion' && go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check docs/guide/charters.md docs/design/tillr-core-and-git-landing.md docs/design/tillr-core-and-git-landing-plan.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) and the drain's post-completion path invoke `<argv> after-completion --item <id> --store <path> --root <root>` outside SQLite write locks once an item enters a `finished` state (after landing under `completes: "landing"` and after `complete-item` under `completes: "hook"`) whenever `hooks.names` includes `"after-completion"`, recording an idempotent `drain.after-completion` event keyed by `(item_id, completion_event_seq)` so crash recovery runs an unrecorded follow-up at most once, surfacing exit `>= 2` as an `after-completion-fault` alarm without undoing completion, and recording exit `1` on the same event with neither retry nor alarm ([Unit 5](./tillr-core-and-git-landing.md#85-the-unbuilt-units), `D-CG9`).
  - **c2:** [`tools/tillr-loop/`](../../tools/tillr-loop/) exposes a `tillr-loop after-completion` subcommand wrapping [`tools/tillr/settings/settings.go`](../../tools/tillr/settings/settings.go) roll and push so charters naming `"after-completion"` run roll/push through the hook seam while embedded [`tools/tillr/definition/landing.json`](../../tools/tillr/definition/landing.json) keeps `hooks: null` and existing `git-landing` behavior stays unchanged (`D-CG3`), and `TestArchitecture` passes.
  - **c3:** Targeted tests in `tools/tillr-drain/drain` and `tools/tillr-loop` cover `after-completion` exit `0`, exit `1`, exit `>= 2` fault without rollback, crash-recovery idempotency, and `tillr-loop after-completion`; [`docs/guide/charters.md`](../guide/charters.md) and [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md) reflect the built hooks and views; and [`docs/design/tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) plus this plan graduate to `stage: BUILT` (`status: implemented`) with updated `Built` marks (`D-CG6`–`D-CG9`) and refreshed `**Design stamped at:**` in the same commit, with clean `just format` + `just pack-sync`.
