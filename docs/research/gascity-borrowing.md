---
title: "Borrowing from Gas City: capability inventory, format comparison, and priority ranking for tillr"
author: "Agent"
date: 2026-12-06
status: accepted
stage: CURRENT
tags: [research, tillr, gascity, declarative-policy, workflows, escalation, packs]
summary: "Source-verified inventory of gastownhall/gascity (Formulas v2, Packs v2, Orders, agent/prompt composition) evaluated against tillr's invariants, with a Borrow/Adapt/Skip matrix, JSON vs. TOML vs. .sm format comparison, and an explicit post-statemap priority order."
vantage:
  status-chip: true
---

# Borrowing from Gas City: capability inventory, format comparison, and priority ranking for `tillr`

**Status:** Verified from source against [`gastownhall/gascity`](https://github.com/gastownhall/gascity) `main` (`103913782818`, checked 2026-12-06) and `tillr` `main` (`de776483884a`, checked 2026-12-06). Evergreen research record; no open questions live here.

> **In short.** Gas City (`gastownhall/gascity`) has solved four declarative authoring problems that `tillr` currently hardcodes in Go: composable workflow inheritance (`extends` + `[vars]`), orchestrator-driven `[check]` vs. `[retry]` loops with explicit infrastructure-vs.-verdict exit codes, lockfile-pinned no-fork domain packs (`pack.toml`, `packs.lock`, `[[patches]]`), and secret-by-pointer credentials. `tillr` should borrow and adapt those clean ideas into `tillr`-native declarative policy **after** the `statemap` core migrations, while explicitly **skipping** bi-directional Gas City runtime/compiler coupling, Dolt/beads storage, and tmux session management.

**Reads with:** [`declarative-domain-policy.md`](../design/declarative-domain-policy.md) (umbrella design establishing the core-vs.-domain boundary and format split), [`declarative-review-loops.md`](../design/declarative-review-loops.md) (P1 sub-design), [`declarative-escalation-ladders.md`](../design/declarative-escalation-ladders.md) (P2 sub-design), [`portable-domain-packs.md`](../design/portable-domain-packs.md) (P3 sub-design), and [`statemap.md`](../reference/statemap.md) (the prerequisite transition-graph substrate).

---

## 1. Scope and Framing

This research answers one question: **what ideas should `tillr` borrow from [`gastownhall/gascity`](https://github.com/gastownhall/gascity) - and in what order - to make `tillr`'s workflows, escalation ladders, review loops, and domain packs cleanly declarative and cleanly separated from Git-landing specifics?**

Two boundaries govern every verdict below:

1. **Good ideas only; no bi-directional `gc` coupling.** `tillr` remains its own orchestrator, with its ephemeral single-file SQLite store, worktree isolation, three-way mechanical gate (`tillr-gate`), verdict-bound squash lander (`tillr-land`), `parked-tool-calls` refusal delivery, and `statemap`-verified transition routers. We do **not** adopt `gc` as an outer runner, do **not** compile `gc` bead graphs into Dolt, and do **not** constrain `tillr`'s schema to track upstream `gc` runtime internals.
2. **Core vs. domain separation is first-class.** Everything Git-landing-specific - diff review, compliance checking, trunk-red holds, merge-conflict repair, fork-drift handling - must move out of `tillr` core into a customizable domain pack so non-Git consumers such as **`chart`** *(a non-Git consuming pipeline on `tillr` core; see [`tillr-core-and-git-landing.md`](../design/tillr-core-and-git-landing.md))* can define their own lifecycles, loops, ladders, and packs without touching core Go code.

---

## 2. Gas City Capability Inventory

All facts below were verified from source on 2026-12-06 against [`gastownhall/gascity`](https://github.com/gastownhall/gascity) at commit `103913782818`.

### 2.1 Formulas v2 (`docs/reference/specs/formula-spec-v2.md`)

In Gas City, a **formula** *(defined in [`formula-spec-v2.md`](https://github.com/gastownhall/gascity/blob/main/docs/reference/specs/formula-spec-v2.md))* is a TOML file specifying *how* work is carried out - its steps, dependencies, and control flow - compiled into a flat graph of independently routable work beads plus orchestrator-owned control beads (`check`, `retry`, `fanout`, `drain`, `scope-check`, `workflow-finalize`). Agents execute only plain work beads; the orchestrator drives all control flow outside agent sessions.

Key primitives verified from source:

- **Inheritance (`extends`) and variables (`[vars]`):** A child formula extends one or more parents. Child steps with a matching `id` replace the parent step whole-step in-place (preserving position, enabling middle-of-pipeline splicing by redeclaring `needs`); new child steps append. Parent `[vars]` are inherited and overridable; `pour` (checkpoint persistence) is monotonic through `extends`. Circular `extends` chains fail validation.
- **Compile-time `condition`:** `{{var}}`, `!{{var}}`, `{{var}} == value`, `{{var}} != value` prune steps and their dependency edges before execution.
- **Layer-shadowed `description_file`:** Steps can point `description_file = "../assets/..."` so a higher-priority pack or repo overrides only the prompt prose while inheriting the parent formula's DAG and step IDs unchanged. Files over 4096 bytes render as file pointers rather than inline walls.
- **Orchestrator-driven `[steps.check]`:** Wraps a step (or a scoped group of `children` steps) in a run/check loop driven by an exec script (`mode = "exec"`, `path`, `timeout`, `max_attempts`, supporting `"{{var}}"` substitution). Crucially, it distinguishes **verdict exits** from **infrastructure outcomes**:
  - `0` = pass (closes step);
  - `75` (`EX_TEMPFAIL`) or timeout = infrastructure unreachable, **no attempt spent**, retried under a separate bounded `check_infra_retry` budget;
  - `78` (`EX_CONFIG`) or unlaunchable script = environment misconfiguration, **no attempt spent**, held open with `control.check_unlaunchable` / `control.stalled` diagnostics until fixed;
  - other nonzero = "not yet" verdict (spends an attempt and spawns next iteration).
  - Hard failure (`gc.failure_class = hard`) terminates the loop immediately without running the check script.
- **Transient `[steps.retry]`:** Distinct from `[steps.check]`. Re-runs only orchestrator-classified transient failures up to `max_attempts`, with explicit `on_exhausted = "hard_fail" | "soft_fail"` (`soft_fail` closes with degraded-coverage metadata so downstream steps may continue).
- **Convoy fan-out (`[steps.drain]`):** Scatters a convoy into unit work items with `context = "separate" | "shared"`, `member_access = "read" | "exclusive"`, `max_units` cap, and `on_item_failure = "skip_remaining" | "continue"`.
- **Scopes (`gc.on_fail = "abort_scope"`) and post-settlement teardown:** Groups steps under a fail-closed scope body (`pass` and `skipped` are the only non-aborting closes); `teardown` steps run *after* `workflow-finalize` so cleanup can read the final outcome ("clean up on pass, preserve workspace on fail") without re-grading the run.
- **Expansion templates (`type = "expansion"`):** Reusable multi-step macros (`template` steps with `{target}` / `{target.description}`) inlined via `expand` + `expand_vars`.
- **Known Gas City gaps (verified in spec):** `[steps.loop]` with `until` is parsed and labeled but has no runtime consumer; `extends` drops `advice`/`pointcuts` and partially drops `compose` rules; `[steps.tally]` was removed.

### 2.2 Packs v2 (`docs/reference/specs/pack-spec.md`, `cmd/gc/cmd_import_credential.go`)

A **pack** *(defined in [`pack-spec.md`](https://github.com/gastownhall/gascity/blob/main/docs/reference/specs/pack-spec.md))* is a directory containing `pack.toml` (`schema = 2`) plus reserved well-known subdirectories (`agents/`, `assets/`, `commands/`, `doctor/`, `formulas/`, `orders/`, `skills/`, `mcp/`, `template-fragments/`, `overlay/`).

Key primitives verified from source:

- **Strict manifest (`pack.toml`):** Rejects unknown keys in `pack.toml` and `[imports.<binding>]`. Imports use `[imports.<binding>]` with `source` and `version = "sha:..."`, sorted lexicographically for deterministic load order.
- **Lockfile pinning (`packs.lock`):** Verified in [`examples/gastown/packs.lock`](https://github.com/gastownhall/gascity/blob/main/examples/gastown/packs.lock) (`schema = 1`): maps each pack source URL to exact `version = "sha:<40-hex>"` and `commit = "<40-hex>"`.
- **Binding-qualified namespacing:** Imported definitions are qualified by the consumer's chosen binding (`<binding>.<name>`), so two packs defining `reviewer` coexist without collision.
- **No-fork overrides (`[[patches.agent]]` + `[agent_defaults]`):** Consumers patch an existing imported entity by qualified identity (replacing or appending fields like `session_setup_append`) without copying or forking upstream pack files. Pack-level `[agent_defaults]` fills unset fields on discovered agents.
- **City vs. rig separation:** `scope = "city"` vs. `scope = "rig"` cleanly separates orchestrator-wide definitions from per-repository/per-target definitions without hardcoding consumer repo names inside reusable packs.
- **Secret-by-pointer credentials (`cmd/gc/cmd_import_credential.go`, `internal/credentialprovider`):** Git/pack credentials store *pointers* (`--helper CMD`, `--token-file PATH`, `--token-env NAME`, `--ssh-key-file PATH`) rather than literal secrets, and actively refuse secret-shaped literals (`ghp_`, `github_pat_`, etc.) at the CLI boundary. Non-interactive credential providers speak a narrow JSON protocol with secret-safe error codes, and [`docs/reference/trust-boundaries.md`](https://github.com/gastownhall/gascity/blob/main/docs/reference/trust-boundaries.md) strips inherited secret-looking env vars (`TOKEN`, `SECRET`, `API_KEY`, etc.) from orchestrator shell helpers by default.

### 2.3 Orders (`docs/tutorials/07-orders.md`)

An **order** *(defined in [`07-orders.md`](https://github.com/gastownhall/gascity/blob/main/docs/tutorials/07-orders.md))* pairs a trigger with an action (formula or exec command) evaluated on a 30-second orchestrator tick. Five trigger types exist: `cooldown` (`interval`), `cron` (5-field expression), `condition` (shell exit 0), `event` (`on = "<event>"`), and `manual`.

### 2.4 Agents, Roles, and Prompt Composition (`docs/reference/config.md`)

- **Directory-as-identity (`agents/<name>/`):** Optional `agent.toml` plus colocated `prompt.template.md`; directory name is identity.
- **Prompt fragments (`template-fragments/`, `append_fragments`):** Reusable prompt fragments auto-appended after template rendering.
- **Semantic role aliases (`gc.<role>`):** Workflows target abstract roles resolved to concrete local agents/providers at dispatch time (parallel to `tillr`'s seat policy).
- **Preemptive session cycling (`max_session_age` + `max_session_age_jitter`):** Idle-gated session rotation to avoid provider SDK credential-expiry wedging (e.g., Bedrock tokens).

---

## 3. Borrow / Adapt / Skip Matrix

Every Gas City primitive evaluated against `tillr`'s architecture (`de776483884a`):

| Gas City Primitive | Verdict | Target in `tillr` | Rationale |
| :--- | :--- | :--- | :--- |
| **`extends` + `[vars]` + `condition`** | **Borrow** | P1: [`declarative-review-loops.md`](../design/declarative-review-loops.md) | Eliminates copy-pasted JSON workflow files (`config/tillr/workflows/*.json`) and lets domain packs splice steps into base workflows cleanly. |
| **Orchestrator-driven `[steps.check]` with exit `0`/`75`/`78`/nonzero split** | **Adapt** | P1: [`declarative-review-loops.md`](../design/declarative-review-loops.md) | Extracts hardcoded post-gate review/retry loops out of `tools/tillr-drain/drain/` and `internal/postgatereview/`. Adapt termination to respect `tillr`'s standing no-arbitrary-attempt-cap ruling ([`OQ-PT6`](../design/tillr-planning-node-model-tiering.md#decision-ledger)) while adopting bounded infra-stall retries and `0`/`75`/`78` separation aligned with `tillr-gate`'s `stalled` verdict. |
| **`description_file` layer shadowing (`../assets/...`)** | **Borrow** | P1 & P3 | Lets repos and domain packs override review/stage prompt prose without forking workflow topology; replaces giant single-line JSON `"prompt"` strings (as in [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json)). |
| **Fail-closed scopes + post-settlement teardown** | **Adapt** | P1 | Cleanly models "clean up worktree on pass, preserve on failure" in declarative workflows without hardcoding retention rules in `drain/`. |
| **`[steps.retry]` with `on_exhausted` (`hard_fail` / `soft_fail`)** | **Adapt** | P2: [`declarative-escalation-ladders.md`](../design/declarative-escalation-ladders.md) | Cleanly separates transient infra/tool retries from authority escalation and check/verdict iteration; `on_exhausted` routes onto a declared escalation rung rather than silently retrying forever. |
| **Declarative escalation & hold-handler tables** | **Adapt** *(synthesized)* | P2: [`declarative-escalation-ladders.md`](../design/declarative-escalation-ladders.md) | Gas City does not ship a unified authority ladder like `tillr`'s `worker -> designer -> whale -> owner`, but its declarative-table + strict-validation pattern lets `tillr` move `holdrules.Rules` (`tools/tillr-drain/holdrules/holdrules.go`) and escalation rungs out of Go into validated TOML statically checked against `statemap` `.sm` specs. |
| **Pack layout (`pack.toml` + well-known dirs) & `packs.lock` SHA pinning** | **Borrow** | P3: [`portable-domain-packs.md`](../design/portable-domain-packs.md) | Gives `tillr` portable, reproducible domain packs (`git-landing`, `chart`, org review packs) with zero floating-ref drift and jail-safe Git caching. |
| **No-fork `[[patches.*]]` + `[defaults]` + binding namespaces** | **Borrow** | P3: [`portable-domain-packs.md`](../design/portable-domain-packs.md) | Lets consumers customize imported packs (seats, checks, escalation rungs, prompts) by qualified `<binding>.<name>` without forking upstream repos. |
| **Secret-by-pointer `credentials.toml` + literal-token refusal + env scrubbing** | **Borrow** | P3: [`portable-domain-packs.md`](../design/portable-domain-packs.md) | Hardens pack fetching and domain hooks (e.g., `chart` API/DB tokens) so secrets never enter Git-tracked pack files or leak via ambient shell env. |
| **City vs. rig scope split** | **Adapt** | P3: [`portable-domain-packs.md`](../design/portable-domain-packs.md) | Maps cleanly onto `tillr` **core/global** (drain-wide policy, seat profiles) vs. **repo/store** (domain pack, charter, checks) without hardcoding repo names in packs. |
| **Prompt `template-fragments/` + `append_fragments`** | **Borrow** | P1 & P3 | Composes brief/review rules cleanly across core and domain packs instead of duplicating policy boilerplate across every stage prompt. |
| **`[steps.drain]` convoy fan-out** | **Defer** | Future (post-P3) | `tillr` already has `build-pieces@v1` DAG fan-out and `tillr-competition-workflow.md`; evaluate only if batch-convoy workflows emerge for `chart`. |
| **Orders (`cooldown`/`cron`/`condition`/`event`)** | **Skip / Defer** | Already covered by [`scheduled-tasks.md`](../design/scheduled-tasks.md) & `tools/tillr-watch` | `tillr` already has a settled scheduled-tasks design and TOML watch rules (`tools/tillr-watch/rules/*.toml`); borrowing `event`/`condition` trigger ideas can happen incrementally there without a new Order subsystem. |
| **Bi-directional `gc` runtime / formula compiler coupling** | **Skip** | - | Explicitly rejected by owner direction: couples `tillr` to `gc` internal bead metadata (`gc.kind`, `gc.routed_to`), Dolt storage, and upstream churn. |
| **`beads` / Dolt persistence & tmux session runtime** | **Skip** | - | Violates `tillr`'s zero-daemon ephemeral SQLite core, `parked-tool-calls` suspend/resume, and headless run-adapter architecture. |
| **Implicit `until` loops & `advice`/`pointcuts` AOP** | **Skip** | - | Even Gas City's own v2 spec warns `until` has no runtime consumer and `extends` drops `advice`/`pointcuts`. Avoid dead complexity. |

---

## 4. Declarative Format Comparison: JSON vs. TOML vs. `.sm` DSL

`tillr` already uses three formats across the tree:
- **Strict JSON** (`tools/tillr/definition/landing.json`, `config/tillr/workflows/*.json`, `tools/gate/checks/*.json`, `record_version: 1` envelopes);
- **TOML** (`.tillr.toml`, `tools/tillr-watch/rules/*.toml`, `.vantage.toml`);
- **`.sm` DSL** (`tools/statemap/`, e.g., `tools/tillr-drain/internal/alertrouting/alert-triage.sm`).

Evaluating all three for authoring escalation ladders, review/iteration loops, workflow inheritance/variables, and domain packs:

| Criterion | Strict JSON | Strict TOML | `.sm` DSL (`statemap`) |
| :--- | :--- | :--- | :--- |
| **Agent authoring accuracy** | High for flat records; **poor** for multi-line prompts (escaped `\n`, `\"` as seen in [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json)) and nested control flow. | **Very high** - native multi-line strings (`"""`), comments, clean table headers (`[vars]`, `[[steps]]`, `[[patches.loop]]`), zero trailing-comma syntax errors. | **High** for small transition graphs (~120 LOC grammar); **poor** for arbitrary nested maps, lists of tables, and config metadata. |
| **Comments & rationale** | None (forces fake `"_comment"` keys or external prose). | Native `#` comments beside every rule and threshold. | Native `#` comments and indented `rationale:` blocks. |
| **Git diff clarity** | Noisy on brace/comma churn; single-line prompt edits produce unreadable 1-line diffs. | Clean line-oriented diffs; `description_file` keeps prompts in `.md`. | Cleanest possible diffs for state/event/edge graphs. |
| **Strict validation in Go** | `encoding/json` + custom duplicate-key/unknown-key decoder (already in `tools/tillr/definition`). | `BurntSushi/toml` (`MetaData.Undecoded()` rejects unknown keys strictly; already a Go dependency in `tillr`). | Custom zero-dependency parser + 4-defect static verifier + Go codegen (`tools/statemap`). |
| **Machine emission / wire safety** | **Best** - canonical, unambiguous, universal across Go/TS/CLI `--json`. | Weak for streaming/wire envelopes (not line-delimited, weaker cross-language schema tooling). | Not a wire format. |

### Verdict: Three-layer format split (adopt for v1)

Do **not** force one format onto three different jobs. Adopt a crisp three-layer split:

1. **`.sm` DSL (`tools/statemap`)** - *Topology only.* Owns state sets, events, guards, witnesses, terminal monotonicity, and generated Go `Handlers` + `Step()` routers. Never carries prompts, credentials, or pack metadata.
2. **Strict TOML** - *Human- and agent-authored declarative domain policy.* Owns review/iteration loops, workflow inheritance (`extends`, `[vars]`, `condition`), escalation ladders & hold rules, domain pack manifests (`pack.toml`), lockfiles (`packs.lock`), `[[patches.*]]` overrides, and secret-by-pointer `credentials.toml`. Every loader rejects unknown keys (`Undecoded()`), duplicate keys, and invalid UTF-8 - matching `tools/tillr/definition`'s strictness.
3. **Strict JSON** - *Machine contracts and wire envelopes.* Keeps `record_version: 1` CLI/gate/verdict envelopes, `definition.json` (existing stable store contract in [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md)), and compiled/resolved runtime snapshots (e.g., `tillr pack resolve --json`). Existing `config/tillr/workflows/*.json` remain supported as compiled/legacy workflows while new authored workflows and loops use TOML.

---

## 5. Priority Ranking (Sequenced After `statemap` Core Migrations)

All Gas City borrowing work is explicitly sequenced **after** the `statemap` core migrations ([`statemap.md`](../reference/statemap.md) and [`tillr-state-machines.md`](../design/tillr-state-machines.md)), because `statemap` establishes the statically verified transition-graph skeleton that declarative loops, ladders, and domain packs bind into. Building declarative policy before `statemap` core migrations finish would either bind to ad-hoc Go `if`/`switch` chains or force rewriting every binding twice.

Once the `statemap` core migrations land, execute in this order (highest leverage and lowest dependency fan-in first):

1. **P1 - Declarative Review & Iteration Loops ([`declarative-review-loops.md`](../design/declarative-review-loops.md)):** Highest immediate payoff. Replaces hardcoded post-gate review/retry loops in `tools/tillr-drain/drain/` and `internal/postgatereview/` with composable TOML loop/workflow definitions (`extends`, `[vars]`, `condition`, orchestrator `[check]` subtrees with `0`/`75`/`78`/nonzero exit semantics, and `description_file` shadowing), immediately separating Git-landing diff/compliance review from core loop execution.
2. **P2 - Declarative Escalation Ladders & Retry/Exhaustion Policy ([`declarative-escalation-ladders.md`](../design/declarative-escalation-ladders.md)):** Builds on P1's loop outcomes and `statemap`'s verified graphs. Extracts `holdrules.Rules`, escalation rungs (`worker -> designer -> whale -> owner`), and transient retry `on_exhausted` policy into validated TOML checked statically against `.sm` states and live `HandlerKind`/`HandlerID` registries - moving Git-specific hold reasons out of core.
3. **P3 - Portable Domain Packs & No-Fork Overrides ([`portable-domain-packs.md`](../design/portable-domain-packs.md)):** Bundles charters (`definition.json`), P1 workflows/loops, P2 escalation ladders, gate checks, watch rules, and prompt assets into lockfile-pinned (`packs.lock`) domain packs with `[[patches.*]]` no-fork overrides and secret-by-pointer `credentials.toml`. Extracts `git-landing` as the first-party built-in pack so `chart` and other non-Git consumers ship peer packs with zero core changes.

---

## 6. Fast-moving - verify before building

- **Gas City schema versions (`103913782818`, checked 2026-12-06):** `formula_compiler >=2.0.0`, `pack.toml` `schema = 2`, `packs.lock` `schema = 1`, `credential-provider/v1`. Because `tillr` is borrowing ideas rather than coupling to `gc`, upstream renames do not break `tillr`, but re-check `formula-spec-v2.md` and `pack-spec.md` before building P3 if we decide to keep field names aligned for optional export ([`OQ-PDP1`](../design/portable-domain-packs.md#OQ-PDP1)).
- **Gas City `until` loops and `compose` inheritance:** As of 2026-12-06, `until` loops have no runtime consumer in `gc` and `extends` drops `advice`/`pointcuts`. Do not assume those are solved upstream.
- **`tillr` `statemap` migration progress:** As of `de776483884a` (2026-12-06), `tools/statemap` is built and `tools/tillr-drain/internal/alertrouting/alert-triage.sm` is the first migrated router; the remaining core drain routers are still in Go. Verify completion of the core `.sm` migrations before starting P1.

---

## 7. Sources and See Also

- [`gastownhall/gascity` `formula-spec-v2.md`](https://github.com/gastownhall/gascity/blob/main/docs/reference/specs/formula-spec-v2.md) - Authoritative specification of Formulas v2 (`extends`, `[vars]`, `condition`, `[steps.check]`, `[steps.retry]`, `[steps.drain]`, scopes, and exit `0`/`75`/`78` semantics).
- [`gastownhall/gascity` `pack-spec.md`](https://github.com/gastownhall/gascity/blob/main/docs/reference/specs/pack-spec.md) - Authoritative specification of Packs v2 (`pack.toml`, well-known directories, `[[patches.agent]]`, `[agent_defaults]`, city vs. rig scoping).
- [`gastownhall/gascity` `07-orders.md`](https://github.com/gastownhall/gascity/blob/main/docs/tutorials/07-orders.md) - Order trigger types (`cooldown`, `cron`, `condition`, `event`, `manual`) and tick dispatch.
- [`gastownhall/gascity` `trust-boundaries.md`](https://github.com/gastownhall/gascity/blob/main/docs/reference/trust-boundaries.md) - Command execution trust boundaries and ambient secret-env stripping.
- [`gastownhall/gascity` `cmd_import_credential.go`](https://github.com/gastownhall/gascity/blob/main/cmd/gc/cmd_import_credential.go) - Secret-by-pointer credential registration and literal-token refusal (`ghp_`/`github_pat_`).
- [`docs/reference/statemap.md`](../reference/statemap.md) - `tillr`'s standalone `.sm` transition-graph verifier, doc exporter, and Go router generator (prerequisite substrate).
- [`docs/design/tillr-core-and-git-landing.md`](../design/tillr-core-and-git-landing.md) - Founding core-vs.-charter boundary that this work extends to loops, ladders, and domain packs.
- [`docs/design/escalation-ladder.md`](../design/escalation-ladder.md) - Unified `worker -> designer -> whale -> owner` escalation ladder and anti-prose-mover CI invariant.
- [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md) - Current strict JSON charter (`definition.json`) and hook program contract.
