---
title: "Composable charters and a statemap-backed post-landing bug lifecycle with mandatory post-mortem and cluster retrospectives"
author: "Agent"
date: 2026-12-08
updated: 2026-12-24
status: accepted
stage: DECIDED
next: "Build tasks cb1–cb6 in composable-charters-and-bug-lifecycle-plan.md (zero open questions; all designer decisions D-CB1–D-CB10 are open to owner overturn; the composed root is the sole git-lean charter)."
depends-on:
  - tillr-core-and-git-landing.md
  - declarative-domain-policy.md
  - portable-domain-packs.md
  - tillr-charter-kinds-moves-and-owner-handoff.md
  - ../reference/statemap.md
  - ../reference/composable-audit-loops.md
tags:
  - tillr
  - design
  - charters
  - bug-lifecycle
  - statemap
  - retrospectives
  - domain-packs
summary: "Defines composable charters so reusable domain lifecycles (such as bug-lifecycle) compose into git-lean and other charters without baking software-bug assumptions into tillr core; specifies mechanical post-landing bug filing via a generic charter-driven intake verb, a statemap .sm-backed bug lifecycle with closed bug-type classification, a mandatory statemap post-mortem stage for state-machine bugs, and inline retrospective bug-cluster analysis feeding structural fixes, statemap upgrades, and gate/watch rules."
vantage:
  status-chip: true
---

# Composable charters host a `statemap`-backed post-landing bug lifecycle with mandatory post-mortem and cluster retrospectives

**Status:** 2026-12-22. Nothing from this design is built yet; reconciled with `git-lean` as the sole Git landing charter on the live tree and with the 2026-12-22 owner ruling ([`tillr-core-and-git-landing.md` Section 8.7](./tillr-core-and-git-landing.md#87-owner-ruling-2026-12-22-rename-canonical-charter-to-software-dev), `R-CG1`) that renames the canonical root charter to `software-dev` (with `git-lean` kept as a transparent alias; rename not yet built on trunk). The four architectural directions in [Section 1](#1-owner-direction-and-problem-statement) remain the owner's 2026-12-07 ruling; all ten engineering decisions (`D-CB1`–`D-CB10`, the last two added 2026-12-24 to settle how `.sm` checks run and the `[[patches.charter]]` schema) in the [Decision Ledger](#decision-ledger) are designer's decisions that the owner may overturn. Zero open questions remain under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents).

> **In short.** Charters become composable by allowing a root charter to import reusable charter fragments (`composes`), so a standalone `statemap`-backed `bug-lifecycle` fragment plugs cleanly into the sole `git-lean` charter (and any other software charter) while keeping `tillr` core 100% free of software-bug assumptions. Every post-landing bug is filed mechanically through a generic charter-driven intake verb, classified by `bug_type`, routed mechanically through a mandatory `statemap` post-mortem whenever `bug_type == "state-machine"`, and evaluated inline by retrospective cluster analysis before closing so recurring failure families automatically produce structural fixes, `statemap` upgrades, and gate/watch rules.

**Why it matters.** Today, post-landing defects discovered after a change lands are filed as ad-hoc requests or fixed manually, with no dedicated lifecycle, no mechanical classification by bug type, no guarantee that a state-machine bug audits why `.sm` specs or `statemap check` missed it, and only a delayed periodic audit (`bug-class-audit`) to notice recurring failure families. Hardcoding a bug tracker into `tillr` core would violate the core-vs.-domain boundary established in [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) and [`declarative-domain-policy.md`](./declarative-domain-policy.md).

**The shape.** Four coupled layers: a pure charter composition compiler (`definition.Compose`) with per-kind `prerequisites`, `intake_schema`, and `state_machine` bindings in `tools/tillr/definition` and `tools/tillr/domainpolicy`; a generic mechanical filing verb (`tillr item file --kind <kind>`) validated against the active charter's schema; the reusable `builtin://bug-lifecycle` charter fragment backed by `bug-lifecycle.sm` with mandatory `statemap_postmortem` routing for `state-machine` bugs; and inline `cluster_review` / `cluster_action` integration with `tools/tillr/loops/bugclass.go`.

**Cost.** Extends `Definition` and `Lifecycle` additively under `version: 1` (existing single-file charters remain byte-compatible), adds `tillr item file` and additive `item_fields` / `bug_cluster_actions` tables in the store, and composes `builtin://bug-lifecycle` into `git-lean`. Non-software charters (such as `chart`) pay zero runtime or schema cost because they do not compose `bug-lifecycle`.

**Start at [Section 2](#2-composable-charters)** for the composition model, [Section 4](#4-statemap-backed-bug-lifecycle-and-mandatory-post-mortem) for the `.sm`-backed lifecycle and mandatory `statemap` post-mortem, and [Section 5](#5-integrated-retrospective-bug-cluster-analysis) for inline cluster retrospectives.

**Needs your ruling:** None - all ten engineering decisions ([`D-CB1`](#D-CB1)–[`D-CB10`](#D-CB10)) are designer's decisions that the owner may overturn.

**Reads with:** [`composable-charters-and-bug-lifecycle-plan.md`](./composable-charters-and-bug-lifecycle-plan.md) (companion build plan staging tasks `cb1`–`cb6`), [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md) (founding core-vs.-charter split), [`declarative-domain-policy.md`](./declarative-domain-policy.md) (core-vs.-domain boundary and three-format contract), [`portable-domain-packs.md`](./portable-domain-packs.md) (`pack.toml` and `builtin://` pack resolution), [`tillr-charter-kinds-moves-and-owner-handoff.md`](./tillr-charter-kinds-moves-and-owner-handoff.md) (per-kind lifecycles and decision moves), [`statemap.md`](../reference/statemap.md) (`.sm` DSL, `SM001`–`SM005`, and `statemap verify`), and [`composable-audit-loops.md`](../reference/composable-audit-loops.md) (`bug-class-audit` and Owner Brainstorm Briefs).

---

## 1. Owner direction and problem statement

### 1.1 Owner ruling (2026-12-07, verbatim)

> - We need a **mechanical way to file post-landing bugs** (defects discovered after a change lands) with their own declared lifecycle.
> - Because not every charter has software bugs, this should be modeled via **composable charters**: author a reusable `bug-lifecycle` charter (or base composable charter fragments) and compose it into `git-landing` (and any other charter that wants it), rather than baking bug assumptions into `tillr` core.
> - The bug lifecycle (backed by `statemap` `.sm`) classifies each bug by **bug type**. Whenever a bug is classified as **`state-machine`**, it mechanically enters the **`statemap` post-mortem** path: determine why our `.sm` specs, `statemap check`, and tests failed to catch it, and improve `statemap` / specs so we would have caught it.
> - Pull **retrospective bug-cluster analysis** directly into the same lifecycle so recurring failure families automatically turn into structural fixes, `statemap` upgrades, and gate rules.

The 2026-12-17 owner ruling in [`tillr-core-and-git-landing.md` Section 8.6](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter) retires the `git-landing` name and makes `git-lean` the sole Git landing charter; the 2026-12-22 owner ruling in [`tillr-core-and-git-landing.md` Section 8.7](./tillr-core-and-git-landing.md#87-owner-ruling-2026-12-22-rename-canonical-charter-to-software-dev) (`R-CG1`) renames that canonical charter to `software-dev` while keeping `git-lean` as a transparent migration alias (not yet built on trunk). This design preserves the 2026-12-07 architectural direction and targets that sole canonical root charter (`git-lean` today, `software-dev` once the rename build lands); it does not revive the retired `git-landing` charter, templates, loops, workflows, or fallback paths.

### 1.2 Ground truth on the 2026-12-22 tree

Four prerequisites are already built on the current tree, leaving four exact gaps this design closes:

| Capability | Built on the current tree | Remaining gap closed by this design |
| :--- | :--- | :--- |
| **Per-kind lifecycles** | `Definition.Kinds` and `Definition.DefaultKind` exist in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) (`LifecycleFor`, `AllStates`, `AllFinished`). | A charter file is still monolithic: it cannot compose reusable charter fragments (`composes`), override `prerequisites` per kind, or bind a `Lifecycle` to a `.sm` spec. |
| **Domain packs & policy** | `tools/tillr/pack` and `tools/tillr/domainpolicy` resolve `pack.toml`, `packs.lock`, `[[patches.*]]`, and the embedded default policy, while `git-lean` is separately embedded under [`tools/tillr/definition/builtin/git-lean/`](../../tools/tillr/definition/builtin/git-lean/) and protected by `TestBoundaryCorePackages` in [`tools/tillr/domainpolicy/boundary_test.go`](../../tools/tillr/domainpolicy/boundary_test.go). | Packs bundle loops, escalation ladders, and checks, but cannot compose charter fragments or attach fragment-owned intake schemas, `.sm` specs, and watch/audit rules. |
| **`statemap` verification** | `tools/statemap` (`check`, `export`, `gen`, `verify`) statically verifies `.sm` specs against `SM001`–`SM005` and generates Go `Handlers` + `Step()` routers. | `rg -n 'bug-lifecycle\.sm\|statemap_postmortem' tools/ config/` returns `0` matches (checked 2026-12-22): no `bug-lifecycle.sm` exists and nothing mechanically routes `state-machine` bugs through a mandatory `statemap` post-mortem before closing. |
| **Bug-class clustering** | `tools/tillr/loops/bugclass.go` (`ClusterIncidents`, `ScanStoreIncidents`) and [`config/tillr/loops/bug-class-audit.json`](../../config/tillr/loops/bug-class-audit.json) cluster incidents on a `24h` / `50`-landing schedule using keyword heuristics. | Clustering runs out-of-band on a timer rather than inline before a bug closes, relies on keyword guessing instead of typed `(bug_type, failure_shape)`, and does not mechanically gate bug resolution on filing structural prevention items. |

---

## 2. Composable charters

### 2.1 Architecture: root charters and reusable charter fragments (`D-CB1`, `D-CB2`)

A **charter fragment** *(coined here)* is a standalone, reusable `version: 1` charter JSON file marked `"fragment": true` that declares one or more item `kinds`, their `.sm`-backed `Lifecycle` definitions, per-kind `prerequisites`, typed `intake_schema` contracts, `intake_sources`, `default_criteria`, and companion pack assets (`workflows`, `loops`, `watch_rules`). A **root charter** (such as `git-lean`) owns store-wide execution mechanics (`completes`, `retention`, `document_paths`, `hooks`) and composes zero or more fragments via `"composes"`.

```mermaid
flowchart TB
  subgraph Core["tillr Core (zero software-bug assumptions)"]
    DC["definition.Compose<br/>(pure DAG merger & validator)"]
    SMV["Lifecycle parity<br/>(neutral .sm graph vs. charter)"]
    IF["tillr item file<br/>(generic schema-driven intake)"]
    DPC["domainpolicy.Compile<br/>(EffectivePolicy & pack loader)"]
  end

  subgraph Frag["Reusable Fragment: builtin://bug-lifecycle"]
    BLD["charter/bug-lifecycle.json<br/>(fragment: true, kind: bug)"]
    BLS["statemachines/bug-lifecycle.sm<br/>(triage -> fix -> postmortem -> cluster -> resolved)"]
    BLW["workflows/bug-*.toml & watch/bug-*.toml"]
  end

  subgraph GitLanding["Root Charter: git-lean"]
    GLR["definition.json<br/>(composes: [builtin://bug-lifecycle])"]
  end

  subgraph Chart["Root Charter: chart (non-software)"]
    CHR["charter/definition.json<br/>(composes: [])"]
  end

  Frag --> GLR
  GLR --> DC
  CHR --> DC
  DC --> SMV
  DC --> DPC
  DPC --> IF
```

### 2.2 Additive `version: 1` charter schema (`D-CB1`)

All additions to `Definition` and `Lifecycle` in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) are optional under `version: 1` so every existing charter file (including [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json) and non-Git charters) remains valid without migration.

On `Definition`:
- **`fragment` (`bool`, optional, default `false`):** Marks a reusable charter fragment. A fragment may omit `completes`, `retention`, `document_paths`, and `hooks`, and must declare at least one entry in `kinds`. A standalone charter with `fragment: false` may also be composed *if* its `completes` is omitted or matches the root, though reusable fragments should set `"fragment": true`.
- **`composes` (`[]ComposeRef`, optional):** Ordered list of fragments composed into this charter:
  ```json
  "composes": [
    {
      "ref": "builtin://bug-lifecycle",
      "as": "",
      "override_kinds": []
    }
  ]
  ```
  - `ref`: `builtin://<name>`, `pack://<binding>/<subpath>`, or a repo-relative path (`./fragments/<name>.json`). Never an absolute host path or URL (remote packs resolve strictly through `pack.toml` + `packs.lock`, preserving [`D-PDP3`](./portable-domain-packs.md#D-PDP3)).
  - `as` (optional slug `^[a-z][a-z0-9-]*$`): Renames a single-kind fragment's kind to `<as>`, or prefixes a multi-kind fragment's kinds as `<as>-<kind>`, eliminating collisions when a charter composes two fragments that both declare a generic kind name.
  - `override_kinds` (optional `[]string`): Explicit allowlist permitting the composing charter's own `kinds.<k>` entry to replace a composed fragment's kind `<k>` wholesale (never partial silent shadowing).
- **`companion_loops` (`[]string`, optional)** and **`companion_watch_rules` (`[]string`, optional):** Declares loop IDs and watch-rule filenames bundled with the fragment so `domainpolicy.Compile` activates them automatically if and only if the fragment is composed.
- **`intake_sources` composition:** The effective definition merges and validates fragment-declared intake-source slugs with the root's existing set. This is the closed vocabulary for that effective charter, so the fragment may declare `post-landing-bug` without adding that domain literal or a switch branch to core.

On `Lifecycle`:
- **`prerequisites` (`*[]string`, optional):** Pointer to a slice of prerequisite names from the closed vocabulary (`design-document`, `design-questions`, `owner-clean`, `fence`). When omitted (`nil`), the kind inherits the root charter's top-level `prerequisites`. When explicitly set (for example `"prerequisites": []` on `bug`), it overrides the root list for items of that kind - ensuring a post-landing `bug` filed in `git-lean` is never held for prerequisites unrelated to its mechanical filing path.
- **`state_machine` (`string`, optional):** Pack-relative or repo-relative path to a `statemap` `.sm` spec (e.g., `"statemachines/bug-lifecycle.sm"`). When set, `definition.Compose` and `tillr policy check` verify both `statemap check` (`SM001`–`SM005`) and exact state/transition parity between the `.sm` spec and the `Lifecycle` JSON, through the inspector and parity rule in [Section 2.5](#25-how-composition-checks-a-bound-sm-spec-d-cb9) (rejecting non-binding `.sm` documentation that can silently drift and rejecting runtime-only generation that hides the effective lifecycle from static charter inspection).
- **`intake_schema` (`*IntakeSchema`, optional):** Declares typed fields, enum sets, required-at-filing vs. required-before-transition constraints, and default deduplication key template for `tillr item file --kind <kind>` ([Section 3](#3-mechanical-post-landing-bug-filing)).
- **`transition_guards` (`[]TransitionGuard`, optional):** Declares named mechanical predicates bound to `(from, to)` moves (such as requiring a verified `statemap_postmortem` artifact before exiting `statemap_postmortem`, or requiring `bug_type` before exiting `triaging`), evaluated deterministically by the core's transition validator without hardcoding domain names.

### 2.3 Pure composition rules and failure contract

**Pure planning, separate effects:** `definition.Compose(root, resolver, inspect)` executes purely in memory before any SQLite transaction opens, producing an immutable `EffectiveDefinition` (including `ComposedFrom []string` provenance for `tillr policy check --json` and `tillr store definition`, which prints the stored definition when `--set` is omitted).

| Case | Rule | Failure diagnostic (exit `2`) |
| :--- | :--- | :--- |
| **Empty `composes`** | Returns `root` unchanged with `ComposedFrom: []`. | None (zero-cost degenerate path). |
| **Kind collision** | Two composed fragments (or fragment + root) declare the same effective kind name without `as` aliasing or explicit `override_kinds`. | `compose-kind-collision: kind "<k>" declared by both "<refA>" and "<refB>"`. |
| **Cross-kind role conflict** | Two kinds share a state name `S` with disagreeing role (`ready`, `blocked`, `closed`, `finished`), or disagree on `closed`. | `compose-role-conflict: state "<S>" has conflicting roles across kinds "<k1>" and "<k2>"`. |
| **Root-field conflict** | A composed fragment sets `completes`, `retention`, `document_paths`, or `hooks` that conflict with the root charter. | `compose-root-field-forbidden: fragment "<ref>" cannot override root field "<field>"`. |
| **Cycle or duplicate ref** | `A` composes `B` which composes `A`, or the same `(ref, as)` appears twice. | `compose-cycle: <path>` or `compose-duplicate-ref: <ref>`. |
| **`.sm` parity drift** | The bound `.sm` spec does not parse, `statemap check` reports any `SM001`–`SM005` violation, or the `Lifecycle` breaks the parity rule in [Section 2.5](#25-how-composition-checks-a-bound-sm-spec-d-cb9). | `compose-statemap-invalid: kind "<k>": <spec>:<line>: <rule>: <message>` (or the parse error), or `compose-statemap-mismatch: kind "<k>": <spec>: <difference>`. |
| **No inspector** | A kind binds `state_machine` but the caller passed no inspector. | `compose-statemap-uninspected: kind "<k>": <spec>`. Never a skipped check. |
| **Pack-level override** | A repo's `pack.toml` may also attach a fragment without editing `git-lean/definition.json` via `[[patches.charter]]` ([Section 2.6](#26-attaching-fragments-from-packtoml-d-cb10)), compiled by `tools/tillr/domainpolicy`. | Dangling `ref` fails fast with `compose-ref-not-found: <ref>` at `tillr policy check` and `tillr-drain loop --check`. |

### 2.4 Core-vs.-domain boundary invariant (`D-CB2`)

Production core packages (`tools/tillr/definition`, `tools/tillr/domainpolicy`, `tools/tillr/pack`, `tools/tillr-item`, `tools/tillr-drain`) must **never** contain bug-domain literals or branches naming `"bug"`, `"bug-lifecycle"`, `"state-machine"`, or `"statemap_postmortem"`. Extending `TestBoundaryCorePackages` in [`tools/tillr/domainpolicy/boundary_test.go`](../../tools/tillr/domainpolicy/boundary_test.go) enforces this statically at CI time. Charter-name literals are not part of this ban: generic resolver support necessarily names built-ins, and the retired `git-landing` compatibility alias remains allowed solely for migration. All bug-domain vocabulary lives inside the `builtin://bug-lifecycle` fragment and its companion `.sm` / loop / watch / generated-router files.

### 2.5 How composition checks a bound `.sm` spec (`D-CB9`)

The check runs in process, and `tools/tillr` never imports `tools/statemap`. The calling program passes `definition.Compose` an **inspector** *(coined here)*: a function that parses and checks one `.sm` file and returns its graph as plain strings. This is the pattern already built for escalation ladders, where `CompileVerified` in [`tools/tillr-drain/internal/domainpolicy/verified.go`](../../tools/tillr-drain/internal/domainpolicy/verified.go) parses `.sm` files with the `statemap` library and hands core a neutral list of states and edges.

`tools/tillr/definition` declares the types:

```go
type StateMachineGraph interface {
	StateNames() []string
	InitialStates() []string
	TerminalStates() []string
	Edges() [][2]string    // {from, to}: sorted, unique, no self-loops
	Diagnostics() []string // "<spec>:<line>: <rule>: <message>"; empty when the check passes
}

type StateMachineInspector func(file string, raw []byte) (StateMachineGraph, error)
```

One implementation exists, in a new package `tools/statemap/inspect`. It calls `spec.ParseString` and `check.Check` (the default rules, the same ones `statemap check` runs without `--liveness`), and returns a type whose methods satisfy the interface. It uses only the standard library and does not import tillr, so `tools/statemap` stays a standalone module. Each program that checks charters wraps it in a short closure.

No new module dependency spreads. On 2026-12-24 the `go.mod` files of [`tools/tillr-cli`](../../tools/tillr-cli/go.mod), [`tools/tillr-store`](../../tools/tillr-store/go.mod) and [`tools/tillr-drain`](../../tools/tillr-drain/go.mod) - the three modules that check charters - each already require `tools/statemap` and replace it with `../statemap`. The only `go.mod` change is that `tools/tillr-cli` drops the `// indirect` comment.

**Parity rule.** For each kind with `state_machine` set, compare the lifecycle that `LifecycleFor(kind)` returns with the graph. Every line must hold:

| Charter | `.sm` spec |
| :--- | :--- |
| `states`, as a set | All declared state names. |
| `finished`, as a set | The states marked `terminal`. |
| `ready` | One of the states marked `initial`. |
| `transitions`, as a set of `(from, to)` | Every declared transition, plus each `wait` state's edge to its `escalate` state, plus each bounded transition's edge from its source to its `escalate` state. Duplicates collapse, and self-loops are dropped because a charter does not count a same-state write as a move. |

`blocked` and `closed` have no `.sm` counterpart; the existing rule that they name declared states is enough. A charter transition from a state to itself is reported as a mismatch. Report every difference, sorted, naming the side that lacks it.

**Where it runs.** `tillr policy check`, `tillr-drain loop --check` and startup, and `tillr store init` / `definition --set` pass the inspector. The store keeps the composed result, so programs that only read a stored definition need neither the inspector nor the `.sm` file.

**Rejected:**

- **Importing `tools/statemap` from `tools/tillr`.** Go ignores a dependency's `replace` lines, so every module that uses `tools/tillr` would need its own `require` and `replace`, including the many that never check a charter.
- **Running a `statemap` binary.** `resolveStatemapCommand` in [`tools/tillr/loops/deepdive.go`](../../tools/tillr/loops/deepdive.go) does this for a scheduled audit. For startup validation, the binary on `PATH` can be a different version from the tree, may be missing, and needs embedded specs written to disk first.
- **Reimplementing `SM001`–`SM005` in core.** Two checkers would drift.

### 2.6 Attaching fragments from `pack.toml` (`D-CB10`)

```toml
[[patches.charter]]
compose = [
  { ref = "builtin://bug-lifecycle", as = "", override_kinds = [] },
]
```

`compose` is required and non-empty. Each entry has the same three fields and rules as a charter's `composes` entry, and unknown keys are refused. There is no `target`, because a repository has exactly one root charter. The same schema goes in both structs that decode `pack.toml`: `Patches` in [`tools/tillr/pack/types.go`](../../tools/tillr/pack/types.go) and `PackPatches` in [`tools/tillr/domainpolicy/types.go`](../../tools/tillr/domainpolicy/types.go).

- **Order:** Entries are appended after the root charter's own `composes`, in file order, and then composed under the same rules. Repeating a `(ref, as)` pair the charter already has is `compose-duplicate-ref`.
- **Only the repository's own `pack.toml` may use it.** An imported pack or the user-local patch layer that declares `[[patches.charter]]` is refused with `patches-charter-not-root: <pack>`. A charter defines the store's vocabulary, so an import or one person's settings must not change it.
- **A root charter is required.** If the repository's `.tillr.toml` configures no charter, the patch is refused with `compose-root-missing`.

**Finding the root charter.** `domainpolicy.Compile` gains the option `WithCharter(source, inspect)`. The calling program finds the charter with `setupcheck.ResolveCharter`; `Compile` appends the patches, calls `definition.Compose`, and adds one optional `charter` object to the policy snapshot: `name`, `composed_from`, and one `{kind, spec, status}` row per bound spec. With no configured charter and no charter patch, the snapshot is unchanged. `tillr store init` and `definition --set` apply the same patches before storing, so the stored kinds match what `tillr policy check` reports.

**Resolving a `ref`:**

- `builtin://<name>` reads `charter/<name>.json` in the embedded pack `<name>`.
- A `./` path is relative to the root of the tree holding the composing file: the repository for a root charter, the pack for a fragment.
- `pack://<binding>/<subpath>` works when the binding imports a `builtin://` pack. For a local or remote import it is refused with `compose-ref-unavailable: <ref>`, because `domainpolicy.Compile` records those imports but does not load their files. Lifting that limit is separate work.

A `state_machine` path is relative to the same tree as the charter that names it. Absolute paths and `..` are refused. Packs may now have a top-level `statemachines/` directory; `reservedDirs` in [`tools/tillr/pack/validate.go`](../../tools/tillr/pack/validate.go) refuses it today.

---

## 3. Mechanical post-landing bug filing

### 3.1 Generic charter-driven intake verb (`D-CB4`)

To give operators, [the whale](../reference/authority-not-approval.md#terms) (the coordinating AI session operating tillr on the owner's behalf), `tillr-watch` alert triage, after-merge trunk proof handlers (`trunk-proof`), and worker-reported out-of-scope defect surfacing (`outside_work`) a single mechanical filing path **without** baking software-bug flags into `tillr-item` core, `tools/tillr-item` adds one generic subcommand:

```bash
tillr item file \
  --kind <kind> \
  --title "<short defect title>" \
  --field <key>=<value> ... \
  [--fields-json <path|->] \
  [--dedupe-key <key>] \
  [--blocked-by <item_id> ...] \
  [--json]
```

**Execution contract:**
1. Loads the store's active `EffectiveDefinition` and looks up `lc, ok := d.LifecycleFor(kind)`. If `kind` is not declared (for example, calling `--kind bug` against a `chart` store that did not compose `bug-lifecycle`), exits `2` with `kind-unknown`.
2. Validates the merged `--field` / `--fields-json` map strictly against `lc.IntakeSchema`:
   - Rejects unknown field keys (`intake-unknown-field`, exit `2`).
   - Rejects missing `required_at_filing` fields (`intake-field-missing`, exit `2`).
   - Validates closed enums (`enum`), regex patterns (`pattern`), and typed references (`ref_type`: `"git-ancestor-or-landing"`, `"item-id"`, `"rfc3339"`).
   - Evaluates conditional requirements (`required_when`, e.g., `bug_type == "other"` requires non-blank `bug_type_rationale`).
3. **Idempotent deduplication:** Computes `dedupe_key` from `--dedupe-key` or `lc.IntakeSchema.DedupeTemplate`. If an unfinished item of the same `(kind, dedupe_key)` already exists in the store, `tillr item file` does **not** create a duplicate item; instead, in one SQLite transaction it appends an `item.sighting` event (recording `discovered_by`, `discovered_at`, and any new evidence fields) and returns `{"item_id": "<existing>", "deduplicated": true, "sightings": N}` with exit `0`.
4. **Atomic creation:** Otherwise, creates the item in `lc.Ready` (for example `"filed"` in `bug-lifecycle`), sets `intake_source` to `lc.IntakeSchema.IntakeSource`, persists the validated fields in a structured `item_fields` table (queryable by `tillr-item`, `tillr-drain`, `tillr-view`, and `tools/tillr/loops/bugclass.go`), applies `lc.DefaultCriteria`, and emits `item.add` + `item.fields.set` in one SQLite transaction.

### 3.2 `bug-lifecycle` intake schema (`kind: "bug"`)

The `builtin://bug-lifecycle` fragment declares the following strict `intake_schema` (with `intake_source: "post-landing-bug"` and `dedupe_template: "bug:{{landed_ref}}:{{repro_command_sha256}}"`):

| Field | Type | Required | Validation / Semantics |
| :--- | :--- | :--- | :--- |
| `landed_ref` | `string` | At filing | Landing ID (`landings.landing_id`), landed commit SHA, or originating landed `item_id`. Under `git-lean`, validated as an ancestor of `HEAD` or an existing `landings` row (never an orphan lane SHA or scratch path). |
| `symptom` | `string` | At filing | Non-blank description of the post-landing defect observed. |
| `repro_command` | `string` | At filing | Deterministic reproduction command/test, or `"non-deterministic:<evidence-ref>"` for production races/flakes. |
| `discovered_by` | `string` | At filing | Non-blank actor/source (`owner`, `whale`, `trunk-proof`, `watch:<rule_id>`, `lane:<run_id>`). |
| `discovered_at` | `rfc3339` | Default `now` UTC | Timestamp when the defect was observed. |
| `recurs_from` | `item-id` | Optional | Prior `resolved` bug `item_id` when a defect recurs after an earlier fix (preserves terminal monotonicity per [`D-CB6`](#D-CB6) and accelerates cluster escalation). |
| `bug_type` | `enum` | Before leaving `triaging` | Closed set: `state-machine`, `concurrency`, `contract`, `perf`, `tooling`, `other` ([`D-CB5`](#D-CB5)). |
| `bug_type_rationale` | `string` | When `bug_type == "other"` | Non-blank explanation why none of the five concrete types apply (blocks using `"other"` to evade `statemap_postmortem`). |
| `failure_shape` | `slug` | Before leaving `triaging` | Canonical failure-family identifier (`^[a-z][a-z0-9-]*$`, e.g., `routing-self-loop`, `subprocess-env-leak`) used as the primary cluster key in [Section 5](#5-integrated-retrospective-bug-cluster-analysis). |

**Updating fields during triage/post-mortem:** Workers and operators update mutable stage fields (such as setting `bug_type` and `failure_shape` during `triaging`, or recording `statemap_postmortem` evidence) via `tillr item fields set --item <id> --field <k>=<v> [--json]`, which validates against the same `IntakeSchema` and emits an `item.fields.set` event.

---

## 4. `statemap`-backed bug lifecycle and mandatory post-mortem

### 4.1 The `bug-lifecycle.sm` state machine (`D-CB5`, `D-CB6`)

The `builtin://bug-lifecycle` fragment is backed by `statemachines/bug-lifecycle.sm`, verified statically by `statemap check` (`SM001`–`SM005`) and compiled into a typed Go router via `statemap gen --go`.

```mermaid
stateDiagram-v2
  [*] --> filed
  filed --> triaging : begin_triage
  triaging --> closed : classify [IsDuplicateOrInvalid]
  triaging --> fixing : classify [IsConfirmedBug]
  triaging --> owner_review : classify [NeedsOwnerRuling] / timeout(30m)
  fixing --> fixing : fix_retry [bounded max=3]
  fixing --> statemap_postmortem : fix_verified [BugTypeIsStateMachine]
  fixing --> cluster_review : fix_verified [BugTypeIsNotStateMachine]
  fixing --> owner_review : escalate / timeout(2h)
  statemap_postmortem --> statemap_postmortem : postmortem_rework [bounded max=2]
  statemap_postmortem --> cluster_review : postmortem_complete [PostmortemResolutionVerified]
  statemap_postmortem --> owner_review : escalate / timeout(1h)
  cluster_review --> resolved : cluster_evaluated [ClusterBelowThreshold]
  cluster_review --> cluster_action : cluster_evaluated [ClusterThresholdCrossed]
  cluster_review --> owner_review : timeout(15m)
  cluster_action --> resolved : cluster_action_recorded [ClusterPreventionLinked]
  cluster_action --> owner_review : escalate / timeout(1h)
  owner_review --> triaging : owner_resume_triage
  owner_review --> fixing : owner_resume_fixing
  owner_review --> statemap_postmortem : owner_resume_postmortem
  owner_review --> closed : owner_close
  resolved --> [*]
  closed --> [*]
```

#### Normative `.sm` specification (`bug-lifecycle.sm`)

```text
machine bug_lifecycle
  package buglifecycle
  rationale:
    Post-landing defect lifecycle with mandatory bug_type classification,
    mandatory statemap post-mortem for state-machine bugs, and inline
    retrospective cluster evaluation before resolution.

state filed initial
  rationale: Newly filed post-landing bug with validated mechanical intake payload.
state triaging wait owner=seat:triage timeout=30m escalate=owner_review
  rationale: Reproduce defect, confirm landed_ref, classify bug_type and failure_shape.
state fixing wait owner=seat:build timeout=2h escalate=owner_review
  rationale: Implement fix and failing-first regression test through host charter completion.
state statemap_postmortem wait owner=seat:design timeout=1h escalate=owner_review
  rationale: Mandatory diagnosis for state-machine bugs before entering cluster_review.
state cluster_review wait owner=drain:cluster-eval timeout=15m escalate=owner_review
  rationale: Evaluate (bug_type, failure_shape) against rolling cluster thresholds.
state cluster_action wait owner=seat:design timeout=1h escalate=owner_review
  rationale: File or link structural fix, statemap upgrade, gate/watch rule, or owner brief.
state owner_review human_wait owner=owner
  rationale: Human-authority hold for retry exhaustion, ambiguous triage, or owner briefs.
state resolved terminal
  rationale: Fix verified, post-mortem complete (if state-machine), cluster action recorded.
state closed terminal
  rationale: Duplicate, invalid, or owner-waived with recorded actor and reason.

event begin_triage
  input  { ItemID string }
  output { RunID string }

event classify
  input  { ItemID string, BugType string, FailureShape string, Confirmed bool, NeedsOwner bool }
  output { NextSeat string }

event fix_retry
  input  { ItemID string, FixAttempts int, Reason string }
  output { NextAttempt int }

event fix_verified
  input  { ItemID string, BugType string, FixCommitSHA string }
  output { NextStage string }

event postmortem_rework
  input  { ItemID string, PostmortemAttempts int, MissingFields []string }
  output { NextAttempt int }

event postmortem_complete
  input  { ItemID string, MissedLayer string, ResolutionKind string, EvidenceRef string }
  output { Verified bool }

event cluster_evaluated
  input  { ItemID string, ClusterID string, ThresholdCrossed bool }
  output { ActionRequired bool }

event cluster_action_recorded
  input  { ItemID string, ClusterID string, PreventionItemIDs []string }
  output { Linked bool }

event escalate
  input  { ItemID string, Reason string }
  output { Waiter string }

event owner_decision
  input  { ItemID string, Action string, Actor string, Reason string, DecisionSeq int }
  output { TargetState string }

subsystem intake_and_triage
  from filed on begin_triage -> triaging
    effect DispatchTriage
    actor  seat:triage
    code   "(*Router).BeginTriage in buglifecycle"

  from triaging on classify -> closed
    guard  IsDuplicateOrInvalid
    effect CloseFromClassify
    actor  drain
    code   "(*Router).Classify in buglifecycle"

  from triaging on classify -> fixing
    guard  IsConfirmedBug
    effect DispatchFix
    actor  seat:build
    code   "(*Router).Classify in buglifecycle"

  from triaging on classify -> owner_review
    guard  NeedsOwnerRuling
    effect ParkForOwnerFromClassify
    actor  owner
    code   "(*Router).Classify in buglifecycle"

subsystem fix_and_postmortem
  from fixing on fix_retry -> fixing
    bounded FixAttempts max=3 escalate=owner_review
    effect ScheduleFixRetry
    actor  seat:build
    code   "(*Router).FixRetry in buglifecycle"

  from fixing on fix_verified -> statemap_postmortem
    guard  BugTypeIsStateMachine
    effect DispatchStatemapPostmortem
    actor  seat:design
    code   "(*Router).FixVerified in buglifecycle"

  from fixing on fix_verified -> cluster_review
    guard  BugTypeIsNotStateMachine
    effect EnqueueClusterFromFix
    actor  drain:cluster-eval
    code   "(*Router).FixVerified in buglifecycle"

  from fixing on escalate -> owner_review
    effect ParkForOwnerFromEscalate
    actor  owner
    code   "(*Router).Escalate in buglifecycle"

  from statemap_postmortem on postmortem_rework -> statemap_postmortem
    bounded PostmortemAttempts max=2 escalate=owner_review
    effect SchedulePostmortemRework
    actor  seat:design
    code   "(*Router).PostmortemRework in buglifecycle"

  from statemap_postmortem on postmortem_complete -> cluster_review
    guard  PostmortemResolutionVerified
    effect EnqueueClusterFromPostmortem
    actor  drain:cluster-eval
    code   "(*Router).PostmortemComplete in buglifecycle"

  from statemap_postmortem on escalate -> owner_review
    effect ParkForOwnerFromEscalate
    actor  owner
    code   "(*Router).Escalate in buglifecycle"

subsystem cluster_retrospective
  from cluster_review on cluster_evaluated -> resolved
    guard  ClusterBelowThreshold
    effect ResolveAfterClusterReview
    actor  drain
    code   "(*Router).ClusterEvaluated in buglifecycle"

  from cluster_review on cluster_evaluated -> cluster_action
    guard  ClusterThresholdCrossed
    effect DispatchClusterAction
    actor  seat:design
    code   "(*Router).ClusterEvaluated in buglifecycle"

  from cluster_action on cluster_action_recorded -> resolved
    guard  ClusterPreventionLinked
    effect ResolveAfterClusterAction
    actor  drain
    code   "(*Router).ClusterActionRecorded in buglifecycle"

  from cluster_action on escalate -> owner_review
    effect ParkForOwnerFromEscalate
    actor  owner
    code   "(*Router).Escalate in buglifecycle"

subsystem owner_handoff
  from owner_review on owner_decision -> triaging
    guard   OwnerResumesTriage
    witness DecisionSeq
    effect  RecordOwnerResumeTriage
    actor   seat:triage
    code    "(*Router).OwnerDecision in buglifecycle"

  from owner_review on owner_decision -> fixing
    guard   OwnerResumesFixing
    witness DecisionSeq
    effect  RecordOwnerResumeFixing
    actor   seat:build
    code    "(*Router).OwnerDecision in buglifecycle"

  from owner_review on owner_decision -> statemap_postmortem
    guard   OwnerResumesPostmortem
    witness DecisionSeq
    effect  RecordOwnerResumePostmortem
    actor   seat:design
    code    "(*Router).OwnerDecision in buglifecycle"

  from owner_review on owner_decision -> closed
    guard  OwnerClosesBug
    effect CloseFromOwner
    actor  owner
    code   "(*Router).OwnerDecision in buglifecycle"
```

**Static verification proof (`SM001`–`SM005`):**
- `SM001` (no dead-ends): every non-terminal state has at least one outgoing transition and every `wait` state has a `timeout` escalation edge.
- `SM002` (no unowned waits): all five `wait` states declare explicit `owner`, `timeout`, and `escalate=owner_review`; `owner_review` is `human_wait owner=owner`.
- `SM003` (bounded self-loops and multi-hop cycles): `fixing -> fixing` (`max=3`) and `statemap_postmortem -> statemap_postmortem` (`max=2`) both declare explicit `bounded` counters escalating to `owner_review`, and `owner_review` resume edges carry `witness DecisionSeq` to prove monotonic progress across human-resumed cycles.
- `SM004` (terminal monotonicity): `resolved` and `closed` are `terminal` with out-degree `0`. Neither can be hijacked or mutated back to an active state; a recurring regression files a new bug linking `recurs_from: <prior_bug_id>` ([`D-CB6`](#D-CB6)).
- `SM005` (reachability & guard disambiguation): all 9 states are reachable from `filed`, and every multi-edge `(from, on)` pair (`triaging/classify`, `fixing/fix_verified`, `cluster_review/cluster_evaluated`, `owner_review/owner_decision`) has mutually exclusive named guards.

### 4.2 Mandatory `statemap` post-mortem contract (`D-CB5`)

Whenever a confirmed bug is classified as `bug_type == "state-machine"`, **no path exists** from `fixing` to `cluster_review` or `resolved` without traversing `statemap_postmortem`. Free-form `bug_type` strings (which would break mechanical guard routing and fragment cluster keys) and advisory/opt-in post-mortems (which would allow closing a `state-machine` bug as `resolved` without diagnosing why `.sm` or `statemap` missed it) are rejected:

1. **Mechanical routing:** `BugTypeIsStateMachine` and `BugTypeIsNotStateMachine` are mutually exclusive guards evaluated against the persisted `item_fields` row (`bug_type`). Neither a worker nor an operator calling `tillr item state` can jump `fixing -> resolved` or `fixing -> cluster_review` when `bug_type == "state-machine"`: the transition guard refuses with exit `2` (`guard-failed: BugTypeIsNotStateMachine`).
2. **Required diagnosis artifact (`statemap_postmortem`):** Before `PostmortemResolutionVerified` allows `statemap_postmortem -> cluster_review`, the `design` seat must record a validated `statemap_postmortem` evidence packet (via `tillr item fields set` or `tillr-audit record`) containing:
   - **`missed_layer`** *(closed enum, required)*:
     - `unmodeled-machine` - the buggy state machine had no `.sm` spec at all;
     - `missing-spec-invariant` - a `.sm` spec existed, but omitted the state, guard, witness, or terminal constraint;
     - `statemap-check-gap` - `statemap check` lacked a static rule capable of detecting this structural defect class;
     - `codegen-or-test-gap` - `statemap gen` or the generated/conformance test suite failed to enforce or exercise the spec invariant.
   - **`why_missed`** *(non-blank string, required)*: Concise root-cause diagnosis citing the exact `.sm` file (or unmodeled package), `statemap check` rule (`SM001`–`SM005`), or test symbol that failed to catch the bug.
   - **`resolution_kind`** *(closed enum, required)* - exactly one of two verifiable closure paths:
     - **`spec-and-test-added`**: Requires `spec_paths` (non-empty list of tracked `.sm` / test paths) and `verify_command_passed: true` (mechanically verified by running `statemap verify` / targeted test on the landed fix or follow-up commit) proving the missing invariant/test now catches the defect class.
     - **`statemap-capability-filed`**: Requires `capability_item_id` naming an existing open (or already landed) item in `.tillr/state.db` whose scope adds the missing `statemap` rule, DSL construct, or codegen/test-gen capability.
3. **Zero bypass on `resolved`:** Even from `owner_review`, the owner can close a bug as `closed` (waived, with mandatory `--by owner --reason`), or resume `statemap_postmortem`, but cannot mark an un-postmortemed `state-machine` bug `resolved`. Thus `state == "resolved" && bug_type == "state-machine"` is a hard, mechanically checkable store invariant.
4. **Reclassification safety:** If during `fixing` a worker discovers that a bug initially triaged as `concurrency` or `contract` is actually a `state-machine` bug, updating `bug_type` to `state-machine` via `tillr item fields set` automatically activates `BugTypeIsStateMachine` when `fix_verified` fires - no manual re-routing required.

---

## 5. Integrated retrospective bug-cluster analysis

### 5.1 One shared cluster engine, two triggers (`D-CB7`)

Rather than building a second disconnected clustering subsystem, `bug-lifecycle` pulls the existing `ClusterIncidents` engine in [`tools/tillr/loops/bugclass.go`](../../tools/tillr/loops/bugclass.go) directly into the `cluster_review` stage:

- **Inline trigger (primary, zero-latency):** Every confirmed bug entering `cluster_review` runs `drain:cluster-eval` (a pure deterministic command step, `spend_status: "not-applicable"`), which queries `.tillr/state.db` over the rolling window (default `168h` = 7 days, configurable per fragment) and evaluates the cluster keyed by `(bug_type, failure_shape)`.
- **Scheduled trigger (complementary):** The existing `bug-class-audit` meta-loop ([`config/tillr/loops/bug-class-audit.json`](../../config/tillr/loops/bug-class-audit.json), every `24h` / `50` landings) continues catching non-bug `alert_episodes` and direct trunk fix commits, sharing the exact same `cluster_fingerprint` table so the two triggers never double-file prevention items.

### 5.2 Cluster key and escalation thresholds (`D-CB7`)

For typed `bug` items, `ClusterIncidents` uses `cluster_fingerprint = "<bug_type>:<failure_shape>"` directly (falling back to keyword `FailureShapeRule` matching only for untyped legacy items and `alert_episodes`).

A cluster crosses the threshold (`ClusterThresholdCrossed`) when **any** of three conditions holds in the rolling window (default `168h`):

1. **Incident count:** `>= 3` distinct bugs/incidents share `cluster_fingerprint` (matching [`D-CAL3`](../reference/composable-audit-loops.md#D-CAL3)), **or**
2. **Spend / attempt share:** the cluster accounts for `>= 15%` of total rolling-window drain spend or worker attempts (matching [`D-CAL3`](../reference/composable-audit-loops.md#D-CAL3)), **or**
3. **Post-prevention recurrence:** `>= 2` bugs in the same `cluster_fingerprint` carry a `recurs_from` pointer (or landed *after* a previously linked prevention item for that cluster landed), signaling that an earlier fix or rule failed to close the structural hole.

### 5.3 Mechanical feedback into structural fixes, `statemap` upgrades, and gate/watch rules (`D-CB8`)

When `ClusterThresholdCrossed` routes a bug into `cluster_action`, the `design` seat must link at least one concrete structural prevention artifact in `bug_cluster_actions` (deduplicated by `cluster_fingerprint` so multiple bugs in an already-tracked active cluster link to the existing open prevention item rather than spamming duplicates):

| Prevention kind | Target artifact | When required / preferred |
| :--- | :--- | :--- |
| **`structural-fix`** | Deduplicated `design` or `build` item eliminating the failure family by construction (e.g., canonical `SubprocessEnvSpec` builder). | Default for `concurrency`, `contract`, `perf`, and `tooling` clusters. |
| **`statemap-upgrade`** | Deduplicated `statemap` capability item (new `SM00N` rule, `.sm` DSL construct, or `statemap gen` test generator) or `.sm` migration item for an unmodeled subsystem. | **Mandatory candidate** whenever `bug_type == "state-machine"` or any cluster member's `statemap_postmortem.missed_layer` is `statemap-check-gap` or `codegen-or-test-gap`. |
| **`gate-or-watch-rule`** | New mechanical check under `tools/gate/checks/` (or `TestArchitecture` rule) or watch rule under `tools/tillr-watch/rules/*.toml` that rejects or flags the failure shape automatically. | Required whenever a cluster's failure shape is statically or dynamically detectable at gate or watch time. |
| **`owner-brainstorm-brief`** | 1-page Owner Brainstorm Brief (reusing [`tools/tillr/loops/brief.go`](../../tools/tillr/loops/brief.go) with `>= 2` options, primary evidence pointers, and one owner decision question) escalating to `owner_review`. | Triggered when eliminating the cluster requires an owner architecture or policy tradeoff (rather than an uncontested engineering fix). |

**Guard verification (`ClusterPreventionLinked`):** `cluster_action -> resolved` succeeds if and only if `bug_cluster_actions` has at least one row for `cluster_fingerprint` pointing to a valid open (or landed) `item_id` or `brief_id` in `.tillr/state.db`. When `bug_type == "state-machine"`, the guard additionally verifies that at least one linked prevention item (either from `statemap_postmortem` or `cluster_action`) addresses the `.sm` / `statemap` gap. Advisory-only cluster warnings (which let recurring families close without structural prevention) and un-deduplicated per-bug prevention filing (which would spam duplicate items for the same cluster) are rejected.

**Observability:** `tillr view bugs [--json]` (and the Bugs & Clusters panel in the [Observatory](./observatory-control-room.md), tillr's live web control room) shows open post-landing bugs by state and `bug_type`, `statemap_postmortem` completion status, active clusters approaching or crossing threshold, and linked structural prevention items. `tillr-watch` rules bundled in `builtin://bug-lifecycle` (`bug-postmortem-overdue.toml` and `bug-cluster-threshold-crossed.toml`) fire only when the fragment is composed.

---

## 6. Completeness and operational invariants

| Concern | Specified behavior |
| :--- | :--- |
| **Degenerate inputs** | Empty `composes: []` is a zero-cost no-op. A store without `bug-lifecycle` rejects `tillr item file --kind bug` with exit `2` (`kind-unknown`). An empty rolling window (`0` prior bugs) evaluates `ClusterBelowThreshold` cleanly without division-by-zero on spend share (`total_spend == 0` yields `0.0`). Duplicate `--field` keys or unknown fields fail fast with exit `2`. |
| **Failure paths** | Invalid composition (`compose-kind-collision`, `compose-cycle`, `compose-statemap-mismatch`) fails fast at `tillr policy check` and `tillr-drain loop --check` (exit `2`) before opening any store transaction. `fixing` retries up to `3` times then escalates to `owner_review`; `statemap_postmortem` reworks up to `2` times then escalates to `owner_review`; `cluster_review` timeout (`15m`) escalates to `owner_review`. No failure silently closes a bug or drops a post-mortem. |
| **Concurrency & ordering** | `definition.Compose` is pure and deterministic (lexicographical tie-breaking on merged unions). `tillr item file` deduplication runs inside one SQLite write transaction (`BEGIN IMMEDIATE`) keyed by a unique partial index on `(kind, dedupe_key)` for unfinished items, so two concurrent filings of the same defect serialize cleanly into 1 item + 2 sightings. `cluster_review` reads a consistent snapshot and upserts `bug_cluster_actions` idempotently by `cluster_fingerprint`. |
| **Defaults (with units)** | `triaging` timeout `30m`; `fixing` timeout `2h`, `FixAttempts` max `3`; `statemap_postmortem` timeout `1h`, `PostmortemAttempts` max `2`; `cluster_review` timeout `15m`; `cluster_action` timeout `1h`; cluster rolling window `168h` (7 days); thresholds `min_incidents = 3`, `min_spend_share = 0.15`, `min_attempt_share = 0.15`, `min_post_prevention_recurrences = 2`. |
| **Triggers** | Composition validation runs on `tillr policy check`, `tillr store definition --set`, and `tillr-drain loop --check` / startup. Bug intake runs on demand via `tillr item file`. `cluster_review` runs automatically on every `fix_verified` (non-`state-machine`) and `postmortem_complete` (`state-machine`) transition; `bug-class-audit` continues on its `24h` / `50`-landing schedule. |
| **Existing state** | Existing stores with `version: 1` `definition.json` and no `composes` open unchanged; `items.kind` defaults to `""` (or `default_kind` when set). Additive store tables (`item_fields`, `bug_cluster_actions`) migrate in place via `store.SchemaVersion` bump with zero backfill required for non-bug items. |
| **One writer** | Only `tillr-item` (and drain's item-store mutation path) writes `items`, `item_fields`, and `events`. Only `drain:cluster-eval` / `tillr-audit` writes `bug_cluster_actions`. `tillr-view` and `tillr-watch` are strictly read-only. |
| **Forbidden behavior** | Production core packages must never branch on `"bug"`, `"bug-lifecycle"`, `"state-machine"`, or `"statemap_postmortem"`; charter compatibility aliases are outside that domain-vocabulary ban. No code path may transition a `state-machine` bug to `resolved` without a verified `statemap_postmortem` artifact. No code path may transition out of terminal states `resolved` or `closed`. |
| **What done looks like** | (1) `tillr policy check --json` resolves `git-lean` composing `builtin://bug-lifecycle` with `statemap verify` green, while a `chart` fixture without `bug-lifecycle` passes with zero bug kinds/rules and refuses `tillr item file --kind bug`. (2) Filing a `state-machine` bug via `tillr item file --kind bug`, verifying its fix, attempting to skip directly to `resolved` fails with exit `2`, completing `statemap_postmortem` routes to `cluster_review`, and a 3rd bug in the same `(bug_type, failure_shape)` mechanically enters `cluster_action` and requires a linked structural prevention item before `resolved`. |

---

## 7. Open questions

None - all four product directions are settled by the owner's 2026-12-07 ruling ([Section 1.1](#11-owner-ruling-2026-12-07-verbatim)), and all ten engineering decisions below are resolved under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) as designer's decisions that the owner may overturn.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="R-CB0"></a>`R-CB0` | **Owner ruling (2026-12-07), reconciled 2026-12-22:** Model post-landing bugs via composable charters (`bug-lifecycle` composed into the then-named Git landing charter and any other charter that wants it, never baked into `tillr` core), with mechanical filing, a `.sm`-backed bug lifecycle classifying by `bug_type`, mandatory `statemap` post-mortem for `state-machine` bugs, and integrated retrospective bug-cluster analysis feeding structural fixes, `statemap` upgrades, and gate rules. The 2026-12-17 ruling set the root name to `git-lean`, and the 2026-12-22 ruling ([`R-CG1`](./tillr-core-and-git-landing.md#R-CG1), not yet built on trunk) renames it to `software-dev` (with `git-lean` kept as a transparent alias), without changing this architecture. | 2026-12-07 | [§1.1](#11-owner-ruling-2026-12-07-verbatim) | not built |
| <a id="D-CB1"></a>`D-CB1` | **Designer's decision (owner may overturn):** Add optional `fragment`, `composes` (`ref`, `as`, `override_kinds`), `companion_loops`, and `companion_watch_rules` to `Definition`, plus optional per-kind `prerequisites`, `state_machine`, `intake_schema`, and `transition_guards` to `Lifecycle` under `version: 1`, resolved purely by `definition.Compose`. **Rejected:** Bumping to charter `version: 2` (unnecessary breaking churn) or partial field-by-field silent shadowing across fragments. | 2026-12-08 | [§2.2](#22-additive-version-1-charter-schema-d-cb1), [§2.3](#23-pure-composition-rules-and-failure-contract) | not built |
| <a id="D-CB2"></a>`D-CB2` | **Designer's decision (owner may overturn):** Forbid production core packages (`definition`, `domainpolicy`, `pack`, `tillr-item`, `tillr-drain`) from branching on bug-domain literals `"bug"`, `"bug-lifecycle"`, `"state-machine"`, or `"statemap_postmortem"`, enforced by extending the static AST boundary test in `tools/tillr/domainpolicy/boundary_test.go`; permit generic charter-name handling and the retired-name compatibility alias. **Rejected:** Hardcoding bug-specific branches behind a config flag inside core packages (leaks software-bug assumptions into non-software charters). | 2026-12-08 | [§2.4](#24-core-vs-domain-boundary-invariant-d-cb2) | not built |
| <a id="D-CB3"></a>`D-CB3` | **Designer's decision (owner may overturn):** Bind `Lifecycle.state_machine` to a `.sm` spec verified statically at composition time (`statemap check` `SM001`–`SM005` + exact state/transition parity) so charter JSON and `.sm` specs can never drift. **Rejected:** Treating `.sm` specs as non-binding documentation checked only manually (allows silent drift), or generating `Lifecycle` JSON dynamically at runtime from `.sm` (hides the effective lifecycle from static charter inspection). | 2026-12-08 | [§2.2](#22-additive-version-1-charter-schema-d-cb1), [§2.3](#23-pure-composition-rules-and-failure-contract) | not built |
| <a id="D-CB4"></a>`D-CB4` | **Designer's decision (owner may overturn):** Expose one generic charter-driven mechanical filing verb (`tillr item file --kind <kind>`) with strict `intake_schema` validation, `item_fields` persistence, and transactional `(kind, dedupe_key)` sighting deduplication. **Rejected:** Hardcoding a `tillr item bug` subcommand with software-bug flags inside `tillr-item` core. | 2026-12-08 | [§3.1](#31-generic-charter-driven-intake-verb-d-cb4), [§3.2](#32-bug-lifecycle-intake-schema-kind-bug) | not built |
| <a id="D-CB5"></a>`D-CB5` | **Designer's decision (owner may overturn):** Close `bug_type` to `state-machine | concurrency | contract | perf | tooling | other` (requiring non-blank `bug_type_rationale` on `other`) and enforce mandatory `statemap_postmortem` routing for `state-machine` bugs via mutually exclusive `.sm` guards (`BugTypeIsStateMachine` / `BugTypeIsNotStateMachine`) and a verified `statemap_postmortem` artifact (`missed_layer`, `why_missed`, and `spec-and-test-added` or `statemap-capability-filed`). **Rejected:** Free-form `bug_type` strings (break mechanical routing and fragment cluster fingerprints) or advisory/opt-in post-mortems that allow closing a `state-machine` bug as `resolved` without diagnosing why `.sm` / `statemap` missed it. | 2026-12-08 | [§4.1](#41-the-bug-lifecyclesm-state-machine-d-cb5-d-cb6), [§4.2](#42-mandatory-statemap-post-mortem-contract-d-cb5) | not built |
| <a id="D-CB6"></a>`D-CB6` | **Designer's decision (owner may overturn):** Preserve `statemap` `SM004` terminal monotonicity for `resolved` and `closed` (zero outgoing transitions); represent recurring regressions as newly filed bugs with `recurs_from: <prior_bug_id>` so recurrence accelerates cluster escalation without mutating terminal history. **Rejected:** Reopening terminal `resolved` bugs in place (violates `SM004` terminal monotonicity and obscures recurrence history). | 2026-12-08 | [§4.1](#41-the-bug-lifecyclesm-state-machine-d-cb5-d-cb6) | not built |
| <a id="D-CB7"></a>`D-CB7` | **Designer's decision (owner may overturn):** Reuse `tools/tillr/loops/bugclass.go` (`ClusterIncidents`) inline at `cluster_review` keyed by `(bug_type, failure_shape)` with default thresholds `>= 3` incidents in `168h`, `>= 15%` spend/attempt share, or `>= 2` post-prevention recurrences (`recurs_from`), sharing `cluster_fingerprint` with scheduled `bug-class-audit`. **Rejected:** Building a separate bug-only clusterer disconnected from `bug-class-audit` (causes split fingerprints and duplicate prevention filings). | 2026-12-08 | [§5.1](#51-one-shared-cluster-engine-two-triggers-d-cb7), [§5.2](#52-cluster-key-and-escalation-thresholds-d-cb7) | not built |
| <a id="D-CB8"></a>`D-CB8` | **Designer's decision (owner may overturn):** Gate `cluster_action -> resolved` on `ClusterPreventionLinked` requiring at least one deduplicated prevention link (`structural-fix`, `statemap-upgrade`, `gate-or-watch-rule`, or `owner-brainstorm-brief`) in `bug_cluster_actions`, with `statemap-upgrade` mandatory when `bug_type == "state-machine"` or `missed_layer` implicates `statemap`. **Rejected:** Advisory-only cluster warnings that let bugs close as `resolved` without linking a prevention artifact, or auto-filing one prevention item per bug without `cluster_fingerprint` deduplication. | 2026-12-08 | [§5.3](#53-mechanical-feedback-into-structural-fixes-statemap-upgrades-and-gatewatch-rules-d-cb8) | not built |
| <a id="D-CB9"></a>`D-CB9` | **Designer's decision (owner may overturn):** Check a bound `.sm` spec in process through an inspector function the calling program passes to `definition.Compose`, implemented once in `tools/statemap/inspect`; compare states, terminal states, initial state and edges (including wait and bounded `escalate` edges) by the Section 2.5 parity rule; fail when no inspector is passed. **Rejected:** Importing `tools/statemap` from `tools/tillr` (forces `require` and `replace` lines on every module that uses it), running a `statemap` binary (version skew, may be missing), or reimplementing `SM001`–`SM005` in core (two checkers drift). | 2026-12-24 | [§2.5](#25-how-composition-checks-a-bound-sm-spec-d-cb9) | not built |
| <a id="D-CB10"></a>`D-CB10` | **Designer's decision (owner may overturn):** `[[patches.charter]]` holds one required `compose` list with the same entry fields as `composes`, has no `target`, and is valid only in the repository's own `pack.toml`; `pack://` refs work only for bindings that import a `builtin://` pack until `domainpolicy.Compile` loads other imports. **Rejected:** Letting imported packs or the user-local layer attach fragments (changes the store's vocabulary from outside the repository). | 2026-12-24 | [§2.6](#26-attaching-fragments-from-packtoml-d-cb10) | not built |
