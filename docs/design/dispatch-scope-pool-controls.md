---
title: "Explicit pool dispatch-scope modes, entry rules, and loop startup scoping"
status: accepted
stage: DECIDED
updated: 2026-12-19
tags: [design, drain, dispatch-scope, intake]
summary: "Adds an explicit allowlist mode (--only / --sources none), a --requests preset, configurable pool-entry rules (dispatch_scope_rules), and a tillr-drain loop --dispatch-scope startup flag so operators can run a strictly bounded pool of express and ordinary items without unintended roadmap or side-door dispatch."
next: "Implement the six-step build in tools/tillr-drain and graduate to system docs once shipped."
vantage:
  status-chip: true
---

# Explicit pool dispatch-scope modes, entry rules, and loop startup scoping

**Status:** 2026-12-19. Settled design, ready for implementation. Section 7 (the scope-deadlock alarm) is designed and not yet built.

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
- A pool in which every remaining admitted non-terminal item is blocked on a parked trunk fixer raises one `drain.scope-deadlock` alarm instead of idling silently (section 7).

## 7. Scope-deadlock alarm

**Why.** An operator report from the `matt-pi` repository described this sequence. A scoped item in an explicit pool hits a red base check, so tillr files a generated `fixer-main-*` item and blocks the scoped item on it. The fixer is outside the pool, so it is held as `intake-source-paused`. Nothing can run, and no alarm fires. The `drain-slot-idle` watch rule ignores this case: it skips any idle slot whose only reason is `intake-source-paused`, and the blocked scoped item is not ready, so it is not counted as ready work.

**What stays the same** ([`D-DPC1`](#D-DPC1)). The strict-pool defaults in section 3 do not change: unset rules still default to `false` under `--only` and `--sources none`, and no new automatic fixer-admission path is added. Existing pool-entry rules in `computeDispatchScopeAdmitted` continue to govern whether a trunk fixer enters the pool - for example, `safety_repairs=true` seeds trunk fixers directly, and `upstream_deps=true` already admits a previously parked fixer when an admitted item gains a `blocked_by` or `after` edge to it. When no active rule or intake door admits the fixer, it stays parked until the operator widens the pool with `tillr-drain dispatch-scope --add <id>`, `--safety-repairs`, or `--deps`.

**The condition** ([`D-DPC2`](#D-DPC2)). The planner checks this on every `Plan` pass, using the same `EffectiveDispatchScope` snapshot that `computeDispatchScopeAdmitted` and `HeldByDispatchScope` read. This document coins the term **parked fixer**: a non-terminal trunk fixer (an item whose ID starts with `fixer-main-`, the prefix `drainmodel.IsTrunkFixer` tests) that is not admitted and is held as `intake-source-paused`. The condition holds when both of these are true:

1. A dispatch scope is active, and the admitted set has at least one non-terminal item.
2. Every admitted non-terminal item is blocked on a parked fixer. An item counts as blocked on a parked fixer when an unmet `blocked_by` or `after` prerequisite is a parked fixer. It also counts when its unmet prerequisite is another admitted item that is itself blocked on a parked fixer.

If any admitted non-terminal item is running, is ready, or is waiting for any other reason, the condition does not hold. The check works the same way in every scope mode. Because `safety_repairs=true` seeds trunk fixers and `upstream_deps=true` admits fixers reached through `blocked_by` or `after` edges, a trunk fixer blocking an admitted item can remain parked only when no active door or expansion rule admits it (in particular, both `safety_repairs` and `upstream_deps` are `false`). Under section 3's mode defaults, both default to `false` only in strict modes (`--only` and `--sources none`), though an operator can also disable both rules in another scoped mode.

**The signal** ([`D-DPC3`](#D-DPC3)). The loop records a `drain.scope-deadlock` event when the condition starts to hold, and a `drain.scope-deadlock-cleared` event when it stops. It records only these transitions, in the same way `drain.slot-idle` is recorded, so a later pass in the same state writes nothing. The event names:

- the blocked admitted items;
- each parked fixer's ID;
- the scope mode;
- the resolved pool rules.

A new watch rule, `drain-scope-deadlock`, fires on the first `drain.scope-deadlock` event, using the `predicate_match` pattern with no duration threshold and `clear_when` matching `drain.scope-deadlock-cleared`. It has severity `warning`, delivery remediation `escalate`, and receiver `operator-session`. Its guidance names the parked fixers and the commands that widen the pool (`tillr-drain dispatch-scope --add <id>`, `--safety-repairs`, or `--deps`). The alarm holds, parks, and admits nothing.

**Done when.** A test of the planner and loop puts one item in an explicit pool (`--only`, all rules `false`) and blocks it on a `fixer-main-*` item outside the pool. It checks that one `drain.scope-deadlock` event names both items, that a second pass in the same state records nothing more, and that `tillr-drain dispatch-scope --add <fixer>` leads to `drain.scope-deadlock-cleared`. A second case adds another admitted item that is ready, and checks that no `drain.scope-deadlock` event is recorded. A rule test checks that `drain-scope-deadlock` matches that event and clears on `drain.scope-deadlock-cleared`.

## Decision ledger

These decisions come from the design seat, which settled an operator request on 2026-12-19. They are the designer's decisions, not owner rulings, and the owner may overturn any of them.

| ID | Decision | Date, by | Rejected alternatives |
| :--- | :--- | :--- | :--- |
| <a id="D-DPC1"></a>`D-DPC1` | **Designer's decision; the owner may overturn this.** The strict-pool defaults in section 3 stay as written: under `--only` and `--sources none`, unset rules default to `false`, and no new automatic fixer-admission path is added. Existing pool-entry rules (`safety_repairs`, `upstream_deps`, `split_children`, `followups`) and intake doors continue to govern admission, so a fixer stays parked only when none of them admits it. | 2026-12-19, designer (from an operator request) | Making `safety_repairs` default to `true` in strict modes, which would reverse section 3's rule that nothing enters unless it is explicitly enabled. Adding a special-case rule that automatically admits a generated fixer blocking an admitted item even when `safety_repairs` and `upstream_deps` are both `false`, which would widen a strict pool without an enabled rule or explicit operator action. |
| <a id="D-DPC2"></a>`D-DPC2` | **Designer's decision; the owner may overturn this.** The alarm condition is the request's own trigger: every remaining admitted non-terminal item is blocked, directly or through other admitted items, on a parked non-terminal `fixer-main-*` item. It is evaluated on every `Plan` pass from the shared scope snapshot, and works the same way in every scope mode. | 2026-12-19, designer (from an operator request) | Firing when only one admitted item is blocked on a parked prerequisite while the others are stuck for other reasons, because the request asks for an alarm only when every remaining scoped item is blocked on a scope-parked fixer. Counting any parked prerequisite, not only a trunk fixer, for the same reason. Counting only direct edges, which would miss an item that waits on an admitted item blocked by the fixer. |
| <a id="D-DPC3"></a>`D-DPC3` | **Designer's decision; the owner may overturn this.** The loop records the signal as `drain.scope-deadlock` / `drain.scope-deadlock-cleared` events, only when the condition changes. The `drain-scope-deadlock` watch rule (`predicate_match`, `warning`, `escalate`, `operator-session`) fires at once and clears on `drain.scope-deadlock-cleared`, and the alarm holds, parks, or admits nothing. | 2026-12-19, designer (from an operator request) | Using a hold or parking rule, which would hide the deadlock behind another state. Adding a duration threshold, since the request asks for an immediate alarm. Changing the `drain-slot-idle` exemption, which correctly stays quiet for a pool that is simply empty. |
