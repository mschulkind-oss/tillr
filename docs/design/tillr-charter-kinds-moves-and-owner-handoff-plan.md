---
title: "Two item kinds in one charter, recorded decision moves, and hook handoffs to the owner — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - tillr-charter-kinds-moves-and-owner-handoff.md
summary: "Five-task implementation plan (ck1–ck5) for tillr-charter-kinds-moves-and-owner-handoff.md, all unblocked (Waits on questions: none) after OQ-CK1–OQ-CK3 were pruned as Option A on 2026-12-02: charter Lifecycle/kinds/default_kind and watch charter projection (ck1), items.kind schema v8 and item/store/watch per-kind validation (ck2), drain and observatory per-kind LifecycleFor(kind) planning and projection (ck3), transitions[].decision and actor/reason on unfinished moves (ck4), and complete-item owner/proposal handoffs with crash-idempotent --settled-run and charter guide updates (ck5)."
vantage:
  status-chip: true
---

# Two item kinds in one charter, recorded decision moves, and hook handoffs to the owner — implementation plan

**Design:** [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md)
**Design stamped at:** `2001f83f22235cd4e6451067eab9817dade7a2d8`

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`ck1` through `ck5`), item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`OQ-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1)–[`OQ-CK3`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK3) and [`D-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK1)–[`D-CK6`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK6)) translating [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md). Inherited owner rulings live in [§2 of the parent design](./tillr-charter-kinds-moves-and-owner-handoff.md#2-governing-rulings-and-invariants); [`OQ-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1), [`OQ-CK2`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK2), and [`OQ-CK3`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK3) were pruned on 2026-12-02 under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) as Option A designer's decisions in the [Decision Ledger of the parent design](./tillr-charter-kinds-moves-and-owner-handoff.md#decision-ledger).

All five tasks (`ck1` through `ck5`) now declare `Waits on questions: none` and are immediately dispatchable in `After:` order. Sequential `After:` edges (`ck1 -> ck2 -> ck3 -> ck4 -> ck5`) keep commits small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and prevent concurrent lanes from colliding on `tools/tillr-item/item/state.go`, `finished_receipt.go`, `tools/tillr/definition/definition.go`, and `tools/tillr/buildstamp/support-revision`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor five repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `ck3` and `ck5` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new domain `.go` file directly in `tools/tillr-drain/drain/` (`drainAllowlist` is frozen; place any new drain helper package under `tools/tillr-drain/internal/<pkg>` with an integer `// tillr-arch: layer=<N> imports=<csv>` comment on `doc.go`), keep any `*_bridge.go` or `*_aliases.go` wrappers in `drain/` to at most 10 lines, and add zero fields or mutexes to `struct Loop` (`maxLoopFields = 159`, `maxLoopMutexes = 26`).
2. **Pack mirror, Go formatting, and `tillrdocs` (`just format` and `just pack-sync`).** Stage any newly created files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md` (`CheckNoFlagTable` in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)); name subcommands in prose or runnable fenced examples and let `--help` carry flags.
3. **Legacy and fresh-store compatibility (`D-CG3`).** Existing `version: 1` charters ([`tools/tillr/definition/landing.json`](../../tools/tillr/definition/landing.json) and [`tools/tillr/examples/recorded-verdict/definition.json`](../../tools/tillr/examples/recorded-verdict/definition.json)) must validate unchanged with byte-identical SHA-256 digests. Store readers that run before `tillr-item` migrations (`definition.Set` in [`tools/tillr/definition/store.go`](../../tools/tillr/definition/store.go) and watch readers in [`tools/tillr/watch/`](../../tools/tillr/watch/)) must guard optional `items.kind` reads via `pragma_table_info('items')` so pre-migration or partial fixture stores never fail with raw SQL column errors.
4. **Companion stamp stability.** Tasks `ck1` through `ck4` must **not** edit [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md), keeping `**Design stamped at:**` valid while remaining tasks sync; Task `ck5` graduates both [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md) and this plan to `stage: BUILT` (`status: implemented`) and refreshes `**Design stamped at:**` in the same commit.
5. **Overturn branch ([`OQ-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1) Option B).** If the owner overturns [`OQ-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1) from Option A to Option B (separate SQLite stores joined by `store:<alias>:<id>` pointers rather than `Definition.Kinds`), revise Tasks `ck1`–`ck3` in this companion plan to build the store-registry and `store:<alias>:<id>` pointer layer instead of `Definition.Kinds` and `items.kind`.

## Tasks

### Task ck1: Add per-kind lifecycles to `tools/tillr/definition` and `tools/tillr/watch` charter lint

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition ./watch -run 'Definition|Lifecycle|Kinds|Charter|Lint' && go run -C tools/tillr ./cmd/tillr-docs-check && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Under [`OQ-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK1) Option A, [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) defines `Lifecycle` (`States`, `Ready`, `Blocked`, `Closed`, `Finished`, `Transitions`), adds optional `kinds` (`^[a-z][a-z0-9-]*$`) and `default_kind` under `version: 1` ([`D-CK1`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK1), [`D-CK6`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK6)), extends `checkJSONKeys` with `reflect.Bool` and `reflect.Map` key checking, supports both explicit per-kind lifecycles and shared-top-level-lifecycle inheritance (forbidding partial field-by-field inheritance), enforces cross-kind role consistency (`Ready`, `Blocked`, `Closed`, `IsFinished`) on shared state names plus a single shared `Closed` state across kinds, exposes `LifecycleFor(kind)`, `AllStates()`, and `AllFinished()`, deep-clones `Kinds` in `ForReader` ([`tools/tillr/definition/store.go`](../../tools/tillr/definition/store.go)), and keeps `landing.json` and `examples/recorded-verdict/definition.json` valid with unchanged SHA-256 digests.
  - **c2:** [`tools/tillr/watch/lint_charter.go`](../../tools/tillr/watch/lint_charter.go) (`lintCharterHooks`) and [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go) validate single-kind and multi-kind charters and project unioned `charter.states` and `charter.finished` plus shared `charter.closed` (and shared `charter.ready` / `charter.blocked` when common across kinds) so shipped `scope = "core"` watch rules continue to evaluate without edits.
  - **c3:** Unit tests in `tools/tillr/definition/definition_test.go` and `tools/tillr/watch/lint_test.go` cover explicit two-kind charters (`finding` + `bug`), shared-lifecycle kinds, role-conflict rejections, unknown/duplicate map keys, `ForReader` slice isolation, and `lintCharterHooks`; [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md) documents `kinds` and `default_kind` with no flag table, and `just format` + `just pack-sync` pass.

### Task ck2: Add `items.kind` (`SchemaVersion = 8`), per-kind item/store checks, and `item.kind` watch support

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ck1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./store ./definition ./watch -run 'Migrate|Set|Occupied|Kind|Terminal|Silence|Settle' && go -C tools/tillr-store test ./... && go -C tools/tillr-item test ./item -run 'Kind|Lifecycle|State|Close|Reopen|List|Show' && go run -C tools/tillr ./cmd/tillr-docs-check && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) registers `items.kind TEXT NOT NULL DEFAULT ''` via `store.RegisterColumn` and [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go) bumps `SchemaVersion` from `7` to `8` ([`D-CK2`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK2)); `apply` in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go) validates `payload.kind` against `Definition.Kinds` and `DefaultKind` (`kind-not-declared`, `kind-required`, `kind-unknown`) and refuses mutating a non-empty `items.kind` (`kind-immutable`) while allowing untyped rows (`kind == ""`) to adopt a valid kind on upgrade.
  - **c2:** `tillr item state`, `close`, `reopen`, `show`, `list` (adding `--kind <name>` in [`tools/tillr-item/item/list.go`](../../tools/tillr-item/item/list.go)), `blocked_retry.go`, `finished_receipt.go`, `companion_sync.go`, and `machine.go` resolve each item's lifecycle via `d.LifecycleFor(item.Kind)` so a `finding` cannot enter a `bug`-only state; `definition.Set` in [`tools/tillr/definition/store.go`](../../tools/tillr/definition/store.go) (checking `pragma_table_info('items')` when `kind` is absent) validates every existing `(item_id, kind, state)` row and returns `*definition.OccupiedStatesError` (exit `2` in `tillr store definition --set`) if any row would be orphaned.
  - **c3:** [`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go), [`source.go`](../../tools/tillr/watch/source.go) (`newSourceItemTerminal`), [`silences.go`](../../tools/tillr/watch/silences.go), [`lifecycle.go`](../../tools/tillr/watch/lifecycle.go), [`tillr_source.go`](../../tools/tillr/watch/tillr_source.go), [`rule_schema.go`](../../tools/tillr/watch/rule_schema.go), and [`lint_rules.go`](../../tools/tillr/watch/lint_rules.go) evaluate per-kind terminal states via `d.LifecycleFor(kind)` and expose `item.kind` on the `items` projection; tests cover a two-kind store (`finding` + `bug`) joined by `blocked_by` edges and `item:<id>` pointers, and `just format` + `just pack-sync` pass.

### Task ck3: Thread per-kind `LifecycleFor(kind)` through `tools/tillr-drain` and `tools/tillr-view`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ck2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Kind|Plan|Why|Hook|Blocker' && go -C tools/tillr-view test ./... -run 'Kind|Waiting|History|Split|Serve' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/drain/`](../../tools/tillr-drain/drain/) (`definition.go`, `plan.go`, `why.go`, `terminal_item.go`, `hook_completion.go`, `retries.go`, `settle_judge.go`, `worktree_collect.go`, `held_lane_liveness.go`, `ended_item_lane.go`) and [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go) load `items.kind` onto planner/item rows, filter `readOpenItems` via `d.AllFinished()`, and resolve `d.LifecycleFor(kind)` for ready/blocked/closed/finished checks and cross-kind `docintake.EdgeSatisfied` (bridged as `edgeSatisfied` in [`tools/tillr-drain/drain/docintake_bridge.go`](../../tools/tillr-drain/drain/docintake_bridge.go)) edges while keeping `TestArchitecture` green (no new domain `.go` files in `drain/` and no growth on `struct Loop`).
  - **c2:** [`tools/tillr-view/`](../../tools/tillr-view/) (`serveread.go`, `split.go`, `waiting.go`, `why_pass.go`) resolves per-kind finished/closed states and surfaces `kind` on `tillr drain why`, `tillr view waiting`, and Item API payloads (`omitted` when `kind == ""`).
  - **c3:** Targeted tests in `tools/tillr-drain/drain` and `tools/tillr-view` verify a single `tillr drain` pass planning ready `finding` and `bug` items together, cross-kind `blocked_by` unblocking when a `finding` enters `confirmed` (and staying held when `closed`), and accurate finished projections in `tillr-view`; `just format` + `just pack-sync` pass.

### Task ck4: Add `transitions[].decision` and record actor and reason on unfinished state moves

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ck3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition -run 'Decision|Transition' && go -C tools/tillr-item test ./item -run 'Decision|Receipt|State|Show' && go -C tools/tillr-view test ./... -run 'History|StateMoves' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `Transition` in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) adds `Decision bool` (`json:"decision,omitempty"`), implements `lc.TransitionFor(from, to)` and updates `Allows(from, to)` to match `(from, to)` regardless of `Decision`, rejects duplicate `(from, to)` pairs in one `transitions` slice, and refuses `"decision": true` on transitions into `lc.Closed` (`decision-on-closed-transition`, [`D-CK3`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK3), [`D-CK6`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK6)).
  - **c2:** Under [`OQ-CK2`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK2) Option A, `checkStateReceipt` and `SetStateWithReceipt` in [`tools/tillr-item/item/`](../../tools/tillr-item/item/) accept and record `--reason` and `--by` via `recordLifecycle` on every state change (`from != to`, including `to == lc.Blocked`), keep `flag-not-stored` on same-state no-ops where nothing is written, and refuse blank `--reason` (`transition-reason-missing`, exit `2`) or blank `--by` (`transition-actor-missing`, exit `2`) when `lc.TransitionFor(from, to).Decision` is `true`.
  - **c3:** `Show` in [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) projects `last_decision` (`{from, to, by, reason, at}`) from the latest decision move on the item, and tests in `tools/tillr-item/item` and `tools/tillr-view` (`readStateMoves` in [`item_history.go`](../../tools/tillr-view/item_history.go)) pin unfinished-move actor/reason display and `"decision": true` refusal cases; `just format` + `just pack-sync` pass.

### Task ck5: Support `complete-item` owner handoffs, `--proposal`, and `--settled-run`, and graduate the design

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ck3, ck4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'Waiting|Proposal|SettledRun|State' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'CompleteItem|SettleHook|Handoff|Why' && go -C tools/tillr-view test ./... -run 'Waiting|Show' && go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check docs/guide/charters.md docs/design/tillr-charter-kinds-moves-and-owner-handoff.md docs/design/tillr-charter-kinds-moves-and-owner-handoff-plan.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/waiting.go`](../../tools/tillr-item/item/waiting.go), [`finished_receipt.go`](../../tools/tillr-item/item/finished_receipt.go), and [`state.go`](../../tools/tillr-item/item/state.go) add `WaitingOn.Proposal` (`--proposal <doc|item|commit:ref>`, rejected without `--waiter`) and `--settled-run <run_id>` (`lifecycle_run_id` on `item.update`), permit `--waiter` + `--reason` + optional `--proposal` on `lc.Blocked` and (under [`OQ-CK3`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK3) Option A) any charter-declared unfinished state (`!= lc.Ready`, `!= lc.Closed`), and clear `items.waiting_on` when the item leaves the waiting state ([`D-CK5`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK5)).
  - **c2:** `CompleteItem`, `settleHook`, and `checkHooks` in [`tools/tillr-drain/drain/hook_completion.go`](../../tools/tillr-drain/drain/hook_completion.go) and [`hooks.go`](../../tools/tillr-drain/drain/hooks.go) (preserving `TestArchitecture` and `"complete": false` `RefusalNoOp` declines) accept exit-`0` unfinished handoff answers (`state`, `waiter`, `reason`, optional `proposal`) under [`OQ-CK3`](./tillr-charter-kinds-moves-and-owner-handoff.md#OQ-CK3) Option A without `--require-verdicts`, fault on `lc.Ready`, `lc.Closed`, `"decision": true` transitions, missing `waiter`/`reason`, or `resolves_via` on unfinished states ([`D-CK4`](./tillr-charter-kinds-moves-and-owner-handoff.md#D-CK4)), skip re-running `complete-item` on crash recovery when `hasSettledRun` finds `lifecycle_run_id == run_id`, and classify `WaitingOn.Waiter == "owner"` items as `"needs you"` (`mover: "owner"`, with `Proposal` exposed on `why`, `waiting`, `item show`, and the Item page).
  - **c3:** End-to-end tests in `tools/tillr-drain/drain/hook_completion_test.go` exercise a two-kind charter (`finding` + `bug`), a `complete-item` owner handoff with an unjudged `owner-only` criterion, pre-`drain.examined` crash recovery, and the owner's `"decision": true` follow-up move; [`docs/guide/charters.md`](../guide/charters.md) and [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md) document handoffs and `"decision": true`; and [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md) plus this plan graduate to `stage: BUILT` (`status: implemented`) with refreshed `**Design stamped at:**` and clean `just format` + `just pack-sync`.
