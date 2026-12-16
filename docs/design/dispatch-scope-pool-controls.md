---
title: "Explicit pool dispatch-scope modes, entry rules, and loop startup scoping"
status: accepted
stage: DECIDED
updated: 2026-12-16
tags: [design, drain, dispatch-scope, intake]
summary: "Adds an explicit allowlist mode (--only / --sources none), a --requests preset, configurable pool-entry rules (dispatch_scope_rules), and a tillr-drain loop --dispatch-scope startup flag so operators can run a strictly bounded pool of express and ordinary items without unintended roadmap or side-door dispatch."
next: "Implement the six-step build in tools/tillr-drain and graduate to system docs once shipped."
vantage:
  status-chip: true
---

# Explicit pool dispatch-scope modes, entry rules, and loop startup scoping

**Status:** 2026-12-16. Settled design, ready for implementation.

> **In short.** `tillr-drain dispatch-scope` previously treated an empty `dispatch_intake_sources` row as unfiltered (`--all`), unconditionally admitted safety repairs and transitive dependency/split/followup closures, and had no startup flag on `tillr-drain loop`. This design separates "unfiltered" (absent row) from "zero automatic doors" (`[]`), adds `--only` / `--sources none` and `--requests`, makes the four pool-entry expansion rules independently configurable via `dispatch_scope_rules`, and adds `tillr-drain loop --dispatch-scope <spec>` so tick 1 never dispatches out-of-scope items.

## 1. Problem & Motivation

Operators running targeted or ad-hoc drains need to pick a specific set of tasks (or only `request`-sourced tasks), keep both express and ordinary slots usable inside that pool, and control which automatic pool-entry rules (safety repairs, upstream dependencies, split children, followups) may widen the pool. Previously:

1. `dispatch_intake_sources` rejected `[]`, so there was no way to disable all automatic intake doors and run only explicitly picked items.
2. `computeDispatchScopeAdmitted` unconditionally seeded `isSafetyRepairItem` and unconditionally expanded `blocked_by`/`after` edges, `split_parts` children, and `followups`.
3. `tillr-drain loop` had no `--dispatch-scope` startup flag, so a fresh store synced `.tillr.toml` roadmaps and could dispatch an ordinary roadmap item on tick 1 before an operator ran `tillr-drain dispatch-scope`.

## 2. Pure Decision vs. Effectful Shell

- **Pure decision:** `EffectiveDispatchScope` (resolves mode, allowed intake doors, and `ResolvedDispatchScopeRules` from stored config) and `computeDispatchScopeAdmitted` (computes the fixed-point admitted item set) are pure functions over store snapshots. `parseLoopDispatchScopeSpec` is a pure parser/validator for the loop startup flag.
- **Effectful shell and single writer:** `drain_runtime_config` is the single store table holding `dispatch_intake_sources`, `dispatch_scope_unpaused`, `dispatch_roadmap_focus`, and `dispatch_scope_rules`. Only `runtimeconfig.Set`, `runtimeconfig.Reset`, `UnpauseDispatchScopeTargets`, `RepauseDispatchScopeTargets`, and `SetDispatchScopeUnpaused` write these keys, each recording a `drain.config-changed` event.

## 3. Data Model & Defaults

| Key | Absent | `[]` / empty | Non-empty |
| :--- | :--- | :--- | :--- |
| `dispatch_intake_sources` | Unfiltered (`--all`) unless `dispatch_roadmap_focus` is set (which scopes to `InterruptIntakeSources`) | Zero automatic intake doors (`only` / `none` mode) | Admitted `intake_source` doors |
| `dispatch_scope_unpaused` | No manual pool items | No manual pool items | Explicit item or alert triage IDs |
| `dispatch_roadmap_focus` | No roadmap focus | N/A (rejected if empty) | Focused roadmap paths |
| `dispatch_scope_rules` | Mode-dependent defaults | All omitted fields use mode default | Explicit overrides for `safety_repairs`, `upstream_deps`, `split_children`, `followups` |

**Mode-dependent rule defaults:**
- Under `--only` or `--sources none` (`len(sources) == 0 && len(roadmaps) == 0`), any unset rule defaults to `false` (strict pool: nothing enters unless explicitly enabled).
- Under `--requests`, `--interrupt`, `--sources <doors>`, or `--roadmap`, any unset rule defaults to `true` (preserving existing behavior).

**Express vs. ordinary:** Dispatch-scope filtering runs before lane allocation and does not alter `express` behavior. Any item in the admitted pool (whether `express=1` or `express=0`) uses its normal express or ordinary lane slot; any item outside the pool is held as `intake-source-paused` regardless of `express`.

## 4. Degenerate Inputs, Failure Paths, and Concurrency

- **Degenerate inputs:** `null` for `dispatch_intake_sources` is rejected; `[]` is valid. Combining `none` with other source names in `--sources` is rejected. Unknown JSON fields in `dispatch_scope_rules` are rejected. `--only ""` or empty `--unpause`/`--add`/`--repause`/`--remove` targets are rejected with usage exit `2`.
- **Startup `--check`:** `tillr-drain loop --check --dispatch-scope <spec>` parses and validates `<spec>` without opening or mutating `drain_runtime_config`.
- **Concurrency & ordering:** On live loop startup, `--dispatch-scope <spec>` is persisted into `drain_runtime_config` after store initialization/migration and before the first planning pass. Subsequent runtime changes via `tillr-drain dispatch-scope` take effect on the next tick, as `Plan`, `HeldByDispatchScope`, and alert/outside-work triage (`alert_triage.go`) all read the same `EffectiveDispatchScope` snapshot inside their read transactions.

## 5. CLI Surface

- `tillr-drain dispatch-scope`:
  - `--requests`: preset setting `dispatch_intake_sources` to `["request"]` (both express and ordinary requests).
  - `--only <id,...>`: sets `dispatch_intake_sources` to `[]`, replaces `dispatch_scope_unpaused` with `<id,...>`, clears `dispatch_roadmap_focus`, and defaults unset rules to `false`.
  - `--sources none`: sets `dispatch_intake_sources` to `[]` and defaults unset rules to `false`.
  - `--add <id,...>` / `--remove <id,...>`: aliases for `--unpause` / `--repause`.
  - `--safety-repairs`, `--deps`, `--splits`, `--followups`: boolean flags to override individual `dispatch_scope_rules` (explicitly visited flags override mode defaults).
- `tillr-drain loop --dispatch-scope <spec>`:
  - Accepts `all`, `requests`, `interrupt`, `none`, `only:<id,...>`, or `sources:<door,...>`.
  - Empty `--dispatch-scope` keeps the store's existing scope; fresh stores default to `all`.

## 6. What Done Looks Like

- `tillr-drain dispatch-scope --only item-a --json` reports `"mode": "only"`, `"sources": []`, `"unpaused": ["item-a"]`, and all four `rules` fields `false`.
- `tillr-drain dispatch-scope --requests --status` reports `scoped to request` with all four rules enabled unless overridden.
- `tillr-drain config` displays `dispatch_intake_sources` (printing `"none"` when `[]`) and `dispatch_scope_rules`.
- `tillr-drain loop --dispatch-scope only:item-a` never dispatches synced roadmap items, safety repairs, or dependencies on tick 1, while `tillr-view why` reports `intake-source-paused` for excluded items.
