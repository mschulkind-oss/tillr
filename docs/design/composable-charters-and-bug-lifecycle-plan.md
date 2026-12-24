---
title: "Composable charters and post-landing bug lifecycle - implementation plan"
author: "Agent"
date: 2026-12-08
updated: 2026-12-24
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - composable-charters-and-bug-lifecycle.md
  - tillr-core-and-git-landing.md
  - declarative-domain-policy.md
  - portable-domain-packs.md
  - tillr-charter-kinds-moves-and-owner-handoff.md
  - ../reference/statemap.md
  - ../reference/composable-audit-loops.md
tags:
  - tillr
  - plan
  - charters
  - bug-lifecycle
  - statemap
  - retrospectives
summary: "Re-surveyed on 2026-12-22: per-kind Definition.Kinds, tools/statemap, tools/tillr/pack, tools/tillr/domainpolicy, and tools/tillr/loops/bugclass.go are built, git-lean is the sole Git landing charter, zero open questions remain, and six sequential tasks (cb1–cb6) stage composable charter core, generic schema-driven mechanical filing, the builtin://bug-lifecycle .sm-backed fragment composed into git-lean, mandatory statemap post-mortem enforcement, inline retrospective bug-cluster feedback, and the Observatory Bugs & Clusters panel."
vantage:
  status-chip: true
---

# Composable charters and post-landing bug lifecycle - implementation plan

**Design:** [`composable-charters-and-bug-lifecycle.md`](./composable-charters-and-bug-lifecycle.md)
**Tree re-surveyed:** 2026-12-22 (the 2026-12-17 owner ruling makes `git-lean` the sole Git landing charter)

The owner's 2026-12-07 direction ([`R-CB0`](./composable-charters-and-bug-lifecycle.md#R-CB0)) and all ten designer decisions ([`D-CB1`](./composable-charters-and-bug-lifecycle.md#D-CB1)–[`D-CB10`](./composable-charters-and-bug-lifecycle.md#D-CB10)) are settled with zero open questions. The 2026-12-17 owner ruling later retired `git-landing` in favor of `git-lean`, and the 2026-12-22 owner ruling ([`tillr-core-and-git-landing.md` Section 8.7](./tillr-core-and-git-landing.md#87-owner-ruling-2026-12-22-rename-canonical-charter-to-software-dev), `R-CG1`, not yet built on trunk) renames `git-lean` to `software-dev` with `git-lean` kept as a transparent alias; this plan therefore composes the `statemap`-backed `bug-lifecycle` fragment into that sole canonical root charter (`git-lean` on the current tree, `software-dev` once the rename build lands) without reviving any retired fallback. The six sequential slices (`cb1`–`cb6`) keep `tillr` core free of software-bug assumptions.

## Ground truth on the 2026-12-22 tree

- **Per-kind lifecycles exist in `definition`:** [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) already defines `Lifecycle`, `Definition.Kinds`, `Definition.DefaultKind`, `LifecycleFor`, `AllStates`, and `AllFinished`; [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json) is the sole embedded Git landing charter. `Definition` has no `fragment`, `composes`, `companion_loops`, or `companion_watch_rules` fields yet, and `Lifecycle` has no per-kind `prerequisites`, `state_machine`, `intake_schema`, or `transition_guards`.
- **Domain policy & packs exist:** [`tools/tillr/domainpolicy/`](../../tools/tillr/domainpolicy/) (`compile.go`, `types.go`, `validators.go`, `boundary_test.go`) and [`tools/tillr/pack/`](../../tools/tillr/pack/) (`resolve.go`, `types.go`, `validate.go`) are built on `HEAD`, with `tools/tillr/domainpolicy/builtin/default/` holding the embedded default pack and `TestBoundaryCorePackages` enforcing the core-vs.-domain boundary.
- **`statemap` CLI & library exist:** [`tools/statemap/`](../../tools/statemap/) implements `check` (`SM001`–`SM005`), `export`, `gen`, and `verify` with zero external dependencies.
- **Bug-class clusterer exists:** [`tools/tillr/loops/bugclass.go`](../../tools/tillr/loops/bugclass.go) (`ClusterIncidents`, `ScanStoreIncidents`) and [`tools/tillr/loops/brief.go`](../../tools/tillr/loops/brief.go) are built on `HEAD` alongside [`config/tillr/loops/bug-class-audit.json`](../../config/tillr/loops/bug-class-audit.json).
- **Generic mechanical filing verb does not exist yet:** `tools/tillr-item/internal/cli/cli.go` has `apply`, `request`, `idea`, `doc-triage`, and `outside-work`, but no schema-driven `file` or `fields` subcommands and no `item_fields` / `bug_cluster_actions` store tables.

## Map and traps

- **Core-vs.-domain boundary ([`D-CB2`](./composable-charters-and-bug-lifecycle.md#D-CB2)):** Never hardcode bug-domain literals `"bug"`, `"bug-lifecycle"`, `"state-machine"`, or `"statemap_postmortem"` in production files under `tools/tillr/definition`, `tools/tillr/domainpolicy`, `tools/tillr/pack`, `tools/tillr-item`, or `tools/tillr-drain`. Generic charter resolution and the retired `git-landing` compatibility alias are outside that vocabulary ban. All bug-domain literals belong inside `builtin://bug-lifecycle` assets and its generated router package.
- **Drain architecture rules (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new domain `.go` files to `tools/tillr-drain/drain/`; place new drain-side lifecycle/cluster helpers under `tools/tillr-drain/internal/<pkg>/` with a valid `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`, and keep `struct Loop` within its field and mutex ceilings. Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before committing any drain change.
- **Repository-wide guard tests:** Whenever Go code changes, run `go -C tools/tillr test ./definition -run '^TestNameOnlyInOneConstantAndOnlyLifecycleConsumers$'`, `go -C tools/tillr test ./store -run '^TestEveryStoreProgramFlushesTheSQLiteTraceOnExit$'`, and `go -C tools/tillr-gate test . -run '^TestClassificationScanGoSites$'`.
- **Format and pack mirror:** After `git add` on every task touching `tools/tillr*`, run `just format` and `just pack-sync`, committing the derived `yolo-packs/tillr/` mirror updates in the same commit.
- **`statemap` stays out of `tools/tillr` ([`D-CB9`](./composable-charters-and-bug-lifecycle.md#D-CB9)):** Do not add `tools/statemap` to `tools/tillr/go.mod`. Tests inside `tools/tillr` pass `definition.Compose` a fake graph; tests of real `.sm` files live in `tools/statemap/inspect`, `tools/tillr-cli` and `tools/tillr-drain/internal/domainpolicy`.
- **No broken `.sm` fixtures on disk:** `discoverStateMachineTopology` in [`tools/tillr-drain/internal/domainpolicy/verified.go`](../../tools/tillr-drain/internal/domainpolicy/verified.go) parses every `.sm` file under the repository root and merges its states into the live escalation check. Keep invalid or drifted specs as inline strings or in `t.TempDir()`.
- **Kinds that inherit their states:** `LifecycleFor` copies per-kind fields one by one when a kind declares no `states`. Add each new `Lifecycle` field there, or an inheriting kind silently loses it.
- **Who writes a composed charter to the store:** `cb1` makes `definition.Set` refuse raw content that declares `fragment`, `composes` or `state_machine` (`compose-required`). `cb3` adds the path that applies `[[patches.charter]]`, composes, checks and stores the result in `tools/tillr-store` (`init` and `definition --set`), because it is the first task to compose a fragment into a stored charter.
- **Embedding a second built-in pack:** [`tools/tillr/domainpolicy/compile.go`](../../tools/tillr/domainpolicy/compile.go) embeds only `builtin/default` today. `cb3` must widen that `go:embed` line, or `builtin://bug-lifecycle` is not found.
- **SQLite schema migrations:** Bump `store.SchemaVersion` in [`tools/tillr/store/schema.go`](../../tools/tillr/store/schema.go) when adding `item_fields` (`cb2`) and `bug_cluster_actions` (`cb5`) so read-only opens on older stores report clean schema-version mismatches and write-opens migrate in place without backfilling existing non-bug rows.

## Tasks

### Task cb1: Build composable charter compiler, `.sm` parity verifier, and `domainpolicy` pack wiring

Extend [`tools/tillr/definition/`](../../tools/tillr/definition/) with additive `version: 1` fields (`fragment`, `composes`, `companion_loops`, `companion_watch_rules` on `Definition`; `prerequisites`, `state_machine`, `intake_schema`, `transition_guards` on `Lifecycle`), implement pure `definition.Compose(root, resolver, inspect)` with deterministic collision/cycle/role-conflict diagnostics and `statemap` `.sm` parity verification, wire `[[patches.charter]]` into [`tools/tillr/domainpolicy/`](../../tools/tillr/domainpolicy/) and [`tools/tillr/pack/`](../../tools/tillr/pack/), and extend `TestBoundaryCorePackages` in [`tools/tillr/domainpolicy/boundary_test.go`](../../tools/tillr/domainpolicy/boundary_test.go) ([Section 2](./composable-charters-and-bug-lifecycle.md#2-composable-charters), [`D-CB1`](./composable-charters-and-bug-lifecycle.md#D-CB1)–[`D-CB3`](./composable-charters-and-bug-lifecycle.md#D-CB3), [`D-CB9`](./composable-charters-and-bug-lifecycle.md#D-CB9), [`D-CB10`](./composable-charters-and-bug-lifecycle.md#D-CB10)).

The `.sm` check runs in process through an inspector the calling program passes in; [Section 2.5](./composable-charters-and-bug-lifecycle.md#25-how-composition-checks-a-bound-sm-spec-d-cb9) gives the Go types and the parity rule, and [Section 2.6](./composable-charters-and-bug-lifecycle.md#26-attaching-fragments-from-packtoml-d-cb10) gives the `[[patches.charter]]` schema. Build in this order:

1. Add `tools/statemap/inspect`, which parses and checks one spec and returns its graph.
2. Add the fields, the interface, `Compose` and the `definition.Set` refusal in `tools/tillr/definition`.
3. Add `statemachines` to `reservedDirs`, the charter patch type to both `pack.toml` structs, and `domainpolicy.WithCharter`.
4. Pass the charter and the inspector from `runPolicyCheck` in [`tools/tillr-cli/policy.go`](../../tools/tillr-cli/policy.go), which loads no charter today, and from `CompileVerified` in [`tools/tillr-drain/internal/domainpolicy/verified.go`](../../tools/tillr-drain/internal/domainpolicy/verified.go).

Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Creates:** `tools/statemap/inspect/`
- **Touches:** `tools/statemap/`, `tools/tillr/definition/`, `tools/tillr/domainpolicy/`, `tools/tillr/pack/`, `tools/tillr-cli/`, `tools/tillr-drain/internal/domainpolicy/`
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap test ./inspect/... && go -C tools/tillr test -v ./definition/... ./domainpolicy/... ./pack/... && go -C tools/tillr-cli test . -run '^TestPolicyCheck' && go -C tools/tillr-drain test ./internal/domainpolicy/... && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `definition.Compose` resolves empty `composes` as a zero-cost no-op, merges `kinds` / `intake_sources` / `companion_loops` / `companion_watch_rules` deterministically, honors `as` aliasing and explicit `override_kinds`, and fails fast with exact diagnostics on kind collisions, cross-kind role conflicts, root-field overrides, cycles, and duplicate refs.
  - **c2:** When `Lifecycle.state_machine` is set, `definition.Compose` and `tillr policy check` verify `statemap check` (`SM001`–`SM005`) and exact state/transition parity between the `.sm` file and `Lifecycle`, rejecting drift with exit `2`. The check uses the Section 2.5 inspector and parity rule, a bound spec with no inspector fails with `compose-statemap-uninspected`, and `TestPolicyCheckCharterStateMachine` in `tools/tillr-cli` covers one matching, one drifted and one `SM001`–`SM005`-invalid spec attached through `[[patches.charter]]`.
  - **c3:** Existing `version: 1` charters ([`git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json) and single-file test fixtures) decode unchanged; `TestBoundaryCorePackages` fails if production core packages reference bug-domain literals `"bug"`, `"bug-lifecycle"`, `"state-machine"`, or `"statemap_postmortem"`.

### Task cb2: Add generic schema-driven `tillr item file` and `tillr item fields set` with transactional deduplication

Add the `item_fields` table and unique partial deduplication index to the item store schema, implement the generic charter-driven `tillr item file --kind <kind>` and `tillr item fields set` CLI subcommands in [`tools/tillr-item/`](../../tools/tillr-item/) validating strictly against `d.LifecycleFor(kind).IntakeSchema`, and enforce per-kind `prerequisites` in [`tools/tillr-drain/`](../../tools/tillr-drain/) planner checks ([Section 3.1](./composable-charters-and-bug-lifecycle.md#31-generic-charter-driven-intake-verb-d-cb4), [`D-CB4`](./composable-charters-and-bug-lifecycle.md#D-CB4)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cb1
- **Touches:** `tools/tillr/store/`, `tools/tillr-item/`, `tools/tillr-drain/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test -v ./... -run '^TestItemFile|^TestItemFields' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `tillr item file --kind <kind>` validates `--field` / `--fields-json` strictly against `lc.IntakeSchema` (rejecting unknown keys, missing `required_at_filing` fields, invalid enum/regex/ref values, and unsatisfied `required_when` clauses with exit `2`), and rejects undeclared kinds with `kind-unknown`.
  - **c2:** Concurrent or repeated `tillr item file` calls sharing `(kind, dedupe_key)` while an unfinished item exists serialize in one SQLite write transaction, append an `item.sighting` event, and return `{"item_id": "<existing>", "deduplicated": true, "sightings": N}` with exit `0`.
  - **c3:** `tillr item fields set` updates mutable stage fields with schema validation and emits `item.fields.set`; drain planner honors per-kind `Lifecycle.Prerequisites` (so a kind declaring `"prerequisites": []` is never held on `design-document`).

### Task cb3: Author `builtin://bug-lifecycle` fragment and `bug-lifecycle.sm` and compose into `git-lean`

Author the standalone reusable `builtin://bug-lifecycle` charter fragment (`tools/tillr/domainpolicy/builtin/bug-lifecycle/charter/bug-lifecycle.json`, `tools/tillr/domainpolicy/builtin/bug-lifecycle/statemachines/bug-lifecycle.sm`, generated Go router via `statemap gen --go`, intake schema with closed `bug_type` enum, and companion workflow specs), compose `builtin://bug-lifecycle` into `git-lean`, and prove with an end-to-end fixture that a non-software `chart` charter omitting `bug-lifecycle` loads zero bug kinds/rules and refuses `tillr item file --kind bug` ([Section 3.2](./composable-charters-and-bug-lifecycle.md#32-bug-lifecycle-intake-schema-kind-bug), [Section 4.1](./composable-charters-and-bug-lifecycle.md#41-the-bug-lifecyclesm-state-machine-d-cb5-d-cb6), [`D-CB5`](./composable-charters-and-bug-lifecycle.md#D-CB5), [`D-CB6`](./composable-charters-and-bug-lifecycle.md#D-CB6)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cb2
- **Creates:** `tools/tillr/domainpolicy/builtin/bug-lifecycle/`, `tools/tillr/buglifecycle/`
- **Touches:** `tools/tillr/definition/builtin/git-lean/definition.json`, `config/tillr/charters/git-lean/definition.json` (or their `software-dev` paths once [`R-CG1`](./tillr-core-and-git-landing.md#R-CG1) lands), `tools/tillr/domainpolicy/builtin/default/pack.toml`, `tools/tillr/domainpolicy/compile.go`, `tools/tillr/definition/`, `tools/tillr-store/`
- **Waits on questions:** none
- **Verify:** `go -C tools/statemap run ./cmd/statemap check ../tillr/domainpolicy/builtin/bug-lifecycle/statemachines/bug-lifecycle.sm && go -C tools/tillr test -v ./buglifecycle/... ./domainpolicy/...`
- **Criteria:**
  - **c1:** `bug-lifecycle.sm` passes `statemap check` (`SM001`–`SM005`), `statemap gen --go --check`, and `statemap export --md --check` with zero warnings, and its generated Go router enforces terminal monotonicity on `resolved` and `closed` (`recurs_from` links new regressions).
  - **c2:** `git-lean` composes `builtin://bug-lifecycle` cleanly (`tillr policy check --json` reports `ComposedFrom: ["builtin://bug-lifecycle"]` and `.sm` parity green), accepting `tillr item file --kind bug` with `landed_ref`, `symptom`, `repro_command`, and `discovered_by`, and rejecting `bug_type=other` without `bug_type_rationale`.
  - **c3:** A non-software `chart` fixture pack that does not compose `builtin://bug-lifecycle` passes `tillr policy check --json` with zero bug kinds/watch rules and exits `2` (`kind-unknown`) on `tillr item file --kind bug`.

### Task cb4: Enforce mandatory `statemap_postmortem` routing and diagnosis contract for `state-machine` bugs

Wire `Lifecycle.transition_guards` evaluation in `tools/tillr-item` and the `buglifecycle` router so `fixing -> statemap_postmortem` (`BugTypeIsStateMachine`) and `fixing -> cluster_review` (`BugTypeIsNotStateMachine`) are mutually exclusive, require the validated `statemap_postmortem` artifact (`missed_layer`, `why_missed`, and either `spec-and-test-added` with passing `statemap verify` or `statemap-capability-filed` with a live `capability_item_id`) on `PostmortemResolutionVerified`, and forbid bypassing `statemap_postmortem` into `resolved` from any state ([Section 4.2](./composable-charters-and-bug-lifecycle.md#42-mandatory-statemap-post-mortem-contract-d-cb5), [`D-CB5`](./composable-charters-and-bug-lifecycle.md#D-CB5)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cb3
- **Touches:** `tools/tillr/buglifecycle/`, `tools/tillr-item/`, `tools/tillr-drain/internal/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./buglifecycle/... && go -C tools/tillr-item test -v ./... -run '^TestTransitionGuard|^TestStatemapPostmortem'`
- **Criteria:**
  - **c1:** A bug with `bug_type == "state-machine"` mechanically transitions `fixing -> statemap_postmortem` on `fix_verified`; any attempt to move it directly to `cluster_review` or `resolved` (including via `tillr item state` or from `owner_review`) is refused with exit `2`.
  - **c2:** `statemap_postmortem -> cluster_review` fails unless `missed_layer` is in the closed 4-value enum, `why_missed` is non-blank, and either `spec-and-test-added` (`spec_paths` + verified `statemap verify`) or `statemap-capability-filed` (live `capability_item_id` in `.tillr/state.db`) is recorded; `postmortem_rework` is bounded at `max=2` then escalates to `owner_review`.
  - **c3:** Reclassifying a bug's `bug_type` to `state-machine` during `fixing` automatically routes `fix_verified` into `statemap_postmortem`, while non-`state-machine` bugs route cleanly to `cluster_review`.

### Task cb5: Integrate inline retrospective bug-cluster analysis, prevention linking, views, and watch rules

Connect `cluster_review` and `cluster_action` in `buglifecycle` to [`tools/tillr/loops/bugclass.go`](../../tools/tillr/loops/bugclass.go) (`ClusterIncidents`) keyed by `(bug_type, failure_shape)`, add the `bug_cluster_actions` store table and `ClusterPreventionLinked` guard (`structural-fix`, `statemap-upgrade`, `gate-or-watch-rule`, `owner-brainstorm-brief` via [`tools/tillr/loops/brief.go`](../../tools/tillr/loops/brief.go)), add `tillr view bugs [--json]`, and bundle `bug-postmortem-overdue.toml` and `bug-cluster-threshold-crossed.toml` inside `builtin://bug-lifecycle` ([Section 5](./composable-charters-and-bug-lifecycle.md#5-integrated-retrospective-bug-cluster-analysis), [`D-CB7`](./composable-charters-and-bug-lifecycle.md#D-CB7), [`D-CB8`](./composable-charters-and-bug-lifecycle.md#D-CB8)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cb4
- **Touches:** `tools/tillr/loops/`, `tools/tillr/buglifecycle/`, `tools/tillr/store/`, `tools/tillr-drain/internal/`, `tools/tillr-view/`, `tools/tillr/domainpolicy/builtin/bug-lifecycle/watch/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./loops/... ./buglifecycle/... && go -C tools/tillr-view test -v . -run '^TestViewBugs' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `ClusterIncidents` uses `(bug_type, failure_shape)` as the primary `cluster_fingerprint` for typed bug items (sharing fingerprints with scheduled `bug-class-audit`), evaluating `>= 3` incidents in `168h`, `>= 15%` spend/attempt share, and `>= 2` post-prevention `recurs_from` recurrences without division-by-zero on empty windows.
  - **c2:** When threshold is crossed, `cluster_review` mechanically transitions to `cluster_action` and `ClusterPreventionLinked` refuses `cluster_action -> resolved` until at least one deduplicated prevention link (`structural-fix`, `statemap-upgrade`, `gate-or-watch-rule`, or `owner-brainstorm-brief`) is recorded in `bug_cluster_actions` (requiring a `statemap`-addressing link when `bug_type == "state-machine"`).
  - **c3:** `tillr view bugs --json` reports open bugs by state and `bug_type`, post-mortem status, and active clusters with linked prevention items; bundled watch rules load only when `builtin://bug-lifecycle` is composed.

### Task cb6: Add Observatory Bugs & Clusters panel

Expose the read-only `tillr view bugs` payload over the Observatory HTTP server in [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) and add the Bugs & Clusters panel to the Observatory web front end under [`tools/tillr-view/web/src/`](../../tools/tillr-view/web/src/) ([Section 5.3](./composable-charters-and-bug-lifecycle.md#53-mechanical-feedback-into-structural-fixes-statemap-upgrades-and-gatewatch-rules-d-cb8), [`D-CB8`](./composable-charters-and-bug-lifecycle.md#D-CB8)). Keep `tillr-view` strictly read-only, omit or hide the panel cleanly when the store's charter does not compose `builtin://bug-lifecycle`, and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** cb5
- **Touches:** `tools/tillr-view/serve.go`, `tools/tillr-view/web/src/`, `tools/tillr-view/web/tests/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-view test -v . -run '^TestObservatoryBugs' && npm --prefix tools/tillr-view/web test`
- **Criteria:**
  - **c1:** The Observatory HTTP API serves the read-only bugs-and-clusters snapshot (open post-landing bugs grouped by state and `bug_type`, `statemap_postmortem` completion status, active clusters approaching or crossing threshold, and linked structural prevention items) and returns an explicit inactive/empty state when `builtin://bug-lifecycle` is not composed.
  - **c2:** The Observatory Bugs & Clusters panel renders open post-landing bugs by state and `bug_type`, `statemap_postmortem` completion status, active clusters approaching or crossing threshold, and linked structural prevention items, and hides or shows an inactive notice when the active charter does not compose `builtin://bug-lifecycle`.
  - **c3:** Vitest component tests under `tools/tillr-view/web/tests/` and `TestObservatoryBugs*` in `tools/tillr-view` pass with `npm --prefix tools/tillr-view/web run typecheck` clean.
