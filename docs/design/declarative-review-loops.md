---
title: "Declarative review and iteration loops: composable workflows and orchestrator-driven check subtrees"
author: "Agent"
date: 2026-12-06
status: in-review
stage: DESIGN
next: "Rule OQ-DDP1 (format) and OQ-DRL1 (convergence termination) after statemap core migrations complete, then author the implementation plan."
depends-on:
  - declarative-domain-policy.md#OQ-DDP1
  - statemap.md
  - tillr-graph-is-the-path.md
tags: [tillr, design, workflows, review-loops, declarative-policy, gascity-borrowing, chart]
summary: "P1 sub-design (first after statemap core migrations): introduces composable workflow inheritance (extends, [vars], condition, description_file shadowing) and orchestrator-driven [check] review-fix subtrees with 0/75/78 infrastructure-vs.-verdict separation, extracting hardcoded post-gate review loops out of tools/tillr-drain/drain/ into domain packs."
vantage:
  status-chip: true
---

# Extract hardcoded post-gate review and retry loops into composable declarative check subtrees

**Status:** 2026-12-06. Nothing built; grounded against `HEAD` (`de776483884a`) and [`gascity-borrowing.md`](../research/gascity-borrowing.md). Priority **P1** after `statemap` core migrations.

> **In short.** Post-gate diff review, compliance reading, and worktree-hygiene retries are domain loops, not core `tillr-drain` Go code. Moving them into declarative workflow specs with `extends`, `[vars]`, compile-time `condition`, layer-shadowed `description_file`, and orchestrator-driven `[check]` subtrees (with explicit `0`/`75`/`78`/nonzero exit semantics) removes hardcoded Git review logic from core and gives non-Git consumers like `chart` identical review-fix machinery out of the box.

**Why it matters.** Today `tools/tillr-drain/internal/postgatereview/` (`classify.go`, `readers.go`, `route.go`, `runner.go`), `internal/diffreview/`, and `internal/reviewcheck/` hardcode Git-specific post-gate review orchestration, while `config/tillr/workflows/*.json` copies multi-kilobyte single-line prompt strings across eight files. Neither can be customized for `chart` without editing core Go code.

**The shape.** A pure workflow compiler (`extends` -> `[vars]` -> `condition` -> `description_file` resolution -> `[check]` subtree expansion) feeding one domain-agnostic orchestrator check-loop driver whose outcomes emit `statemap` events.

**Cost.** Adds a TOML workflow/loop compiler package in `tools/tillr` (preserving read compatibility with existing `config/tillr/workflows/*.json`) and migrates `postgatereview` routing into a declarative `git-landing` loop file.

**Start at [§2](#2-workflow-composition-extends-vars-condition-description_file)** for inheritance and [§3](#3-orchestrator-driven-check-review-fix-subtrees) for `[check]` subtrees and `0`/`75`/`78` exit handling.

**Needs your ruling:** [`OQ-DRL1`](#OQ-DRL1) (plus umbrella format question [`OQ-DDP1`](./declarative-domain-policy.md#OQ-DDP1)).

**Reads with:** [`declarative-domain-policy.md`](./declarative-domain-policy.md) (umbrella boundary), [`gascity-borrowing.md`](../research/gascity-borrowing.md) (Gas City Formulas v2 audit), [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) (P2 — consumes loop escalation outcomes), and [`tillr-review-rules.md`](./tillr-review-rules.md) (existing Git-landing review routing).

---

## 1. What Leaves `tillr-drain` Core

Today, `tools/tillr-drain/` hardcodes two distinct things that belong in domain policy:

1. **Git-landing post-gate readers:** `internal/postgatereview/` classifies changed files, runs concurrent read-only `diff-review` and `compliance` readers, retries once on worktree-hygiene violations, and routes findings back to a builder repair turn or an escalation stop.
2. **Duplicated workflow definitions:** `config/tillr/workflows/planned-build@v1.json`, `single-worker@v1.json`, `scout-then-build@v1.json`, and `conflict-answer@v1.json` duplicate stage definitions and inline multi-paragraph prompts because JSON workflows have no `extends`, `[vars]`, or `description_file`.

Under this design, **`tillr` core executes a generic `[check]` review-fix loop engine** that knows nothing about Git diffs, worktrees, or compliance rulebooks. The `git-landing` domain pack declares its diff-review and compliance loops using that engine; **`chart`** declares its own artifact- or data-review loops using the exact same engine.

---

## 2. Workflow Composition (`extends`, `[vars]`, `condition`, `description_file`)

Borrowed from Gas City Formulas v2 ([`gascity-borrowing.md` §2.1](../research/gascity-borrowing.md#21-formulas-v2-docsreferencespecsformula-spec-v2md)) and adapted to `tillr`'s strict validation rules:

1. **Inheritance (`extends = ["<base-workflow>"]`):**
   - A child workflow may extend one or more parent workflows (evaluated left-to-right).
   - A child stage with the same `id` as an inherited stage replaces that stage **whole-step in-place** (preserving its declaration order, which lets a child splice new stages before an inherited stage by redeclaring its `needs`). New child stages append.
   - Circular `extends` chains fail compilation with the full cycle path.
   - `checkpoint = true` (analogous to Gas City's `pour`) is monotonic through `extends`: a child cannot opt out of an ancestor's checkpoint persistence.
2. **Typed variables (`[vars.<name>]`):**
   - Each variable declares `default` (optional), `required` (`bool`, default `false`), and optional `pattern` (Go regexp). Combining `required = true` with `default` is a validation error.
   - `{{var}}` substitutes into stage `title`, `description`, `command` argv entries (never concatenated into `sh -c`), and numeric knobs such as `infra_retry_max`. Unresolved `{{var}}` references fail compilation immediately.
3. **Compile-time `condition`:**
   - Supports `{{var}}`, `!{{var}}`, `{{var}} == "value"`, and `{{var}} != "value"` (falsy values: `""`, `"false"`, `"0"`, `"no"`, `"off"`).
   - Excluded stages are pruned along with their incoming/outgoing edges before graph validation; if pruning disconnects a required exit stage, compilation fails loudly.
4. **Layer-shadowed `description_file`:**
   - Stages may specify `description_file = "../assets/<path>.md"` instead of an inline `prompt` string.
   - Paths starting with `../assets/` resolve through pack/repo priority layers (highest layer wins), letting a repo or domain pack override only a reviewer's rubric while inheriting the entire loop DAG unchanged.
   - Missing `description_file` paths fail compilation fast (never silently falling back to an empty prompt). Files larger than `4096` bytes render as a verified file-read pointer in the worker brief to keep prompt envelopes bounded.

---

## 3. Orchestrator-Driven `[check]` Review-Fix Subtrees

Instead of writing Go state machines per review type, a stage may declare a `[steps.check]` table (either a command verifier or a read-only agent reviewer subtree). **The orchestrator drives every check iteration outside any worker session** ([`D-DRL1`](#D-DRL1)).

### 3.1 Exit-code and outcome contract (Verdict vs. Infrastructure)

Borrowing Gas City's exit `0` / `75` / `78` / nonzero separation and aligning it with `tillr-gate`'s `pass` / `fail` / `stalled` three-way contract:

| Checker outcome | Meaning | Counts as a review/fix round? | Orchestrator action |
| :--- | :--- | :--- | :--- |
| **Exit `0` (or agent verdict `pass`)** | Satisfied | n/a | Closes the check stage `pass` and advances downstream stages. |
| **Exit `75` (`EX_TEMPFAIL`), `tillr-gate` `stalled`, or check timeout** | Infrastructure unreachable / blind read | **No** | Retries the check *without* re-running the worker, up to `infra_retry_max` (default `3`, exponential backoff `10s`, `30s`, `90s`), then escalates to P2 (`infra-stalled`). |
| **Exit `78` (`EX_CONFIG`) or unlaunchable script** | Environment misconfiguration (missing binary, non-executable) | **No** | Emits `loop.check_unlaunchable` event and routes immediately to P2 hold (`config-hold`), never burning worker turns. |
| **Other nonzero (or agent verdict `not-done` / `findings`)** | Actionable "not yet" verdict | **Yes** | Computes `(stage_id, input_digest)` convergence witness; if input changed, dispatches repair/work stage with findings verbatim (or returns via `parked-tool-calls` when in-session). |
| **Hard failure (`failure_class = "hard"`)** | Unrecoverable stage error (e.g., path-escape refusal, schema violation) | **No** | Closes loop `hard_fail` immediately without invoking checker; routes to P2 escalation. |

### 3.2 Convergence vs. standing attempt-budget ruling

`tillr`'s standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger) forbids arbitrary worker attempt-count exhaustion (*"No attempt counts, retry budgets or 'exhausted' states"*), routing identical repeats (`(state, actor, input_digest)` unchanged) to diagnosis or escalation instead.

- **Identical repeat (`input_digest` unchanged):** Always halts the loop immediately and escalates via P2 (`repeated-finding`), regardless of any round cap ([`D-DRL2`](#D-DRL2)).
- **Non-identical non-converging oscillations** (worker keeps making different edits that fail review repeatedly): Requires an owner call in [`OQ-DRL1`](#OQ-DRL1) on whether to enforce a configurable per-loop `max_rounds` escalation bound or rely strictly on progress-witness / watch-rule detection.

### 3.3 Fail-closed scopes and post-settlement teardown

A loop may group stages inside a `scope` (`on_fail = "abort_scope"`): only `pass` and `skipped` keep the scope alive; any other close aborts remaining open scope members and preserves failure metadata. Optional `role = "teardown"` stages run *after* workflow settlement so cleanup can inspect the final outcome (e.g., clean workspace on pass, preserve artifacts on fail) without re-grading the item.

### 3.4 Concrete specimens: `git-landing` vs. `chart`

**In the `git-landing` domain pack (`loops/post-gate-review.toml`):**

```toml
workflow = "post-gate-review"
version = 1

[vars.enable_compliance]
default = "true"

[[steps]]
id = "diff-review"
kind = "agent"
seat = "review"
access = "read_only"
description_file = "../assets/prompts/diff-review.md"

[[steps]]
id = "compliance"
kind = "agent"
seat = "compliance"
access = "read_only"
condition = "{{enable_compliance}}"
description_file = "../assets/prompts/compliance.md"

[[steps]]
id = "gate-and-review"
kind = "check_group"
children = ["diff-review", "compliance"]
on_findings = "return_to_writer"
on_stall = "escalate:gate-stall"
infra_retry_max = 3
check_timeout = "5m"
```

**In a non-Git `chart` domain pack (`loops/artifact-review.toml`):**

```toml
workflow = "artifact-review"
version = 1

[[steps]]
id = "produce-artifact"
kind = "agent"
seat = "build"
access = "write"
description_file = "../assets/prompts/produce-artifact.md"

[steps.check]
mode = "exec"
argv = ["./checks/validate-chart-schema", "--input", "{{artifact_path}}"]
timeout = "2m"
infra_retry_max = 3
on_findings = "return_to_writer"
on_stall = "escalate:schema-check-stalled"
```

Both run on the exact same core loop engine; core never inspects Git state to drive either loop.

---

## 4. Completeness and Operational Invariants

- **Degenerate inputs:** Zero `steps`, duplicate step IDs, `extends` cycles, `check` combined with `gate` on the same step, or `check_timeout <= 0s` fail static compilation before any run starts. Empty `children` on a `check_group` is a compilation error.
- **Defaults (with units):** `check_timeout = "5m"`, `infra_retry_max = 3`, `infra_backoff = ["10s", "30s", "90s"]`, `description_file_inline_limit_bytes = 4096`.
- **Trigger:** Compilation runs once at `tillr drain loop --check` / startup and on pass-boundary policy reload; `[check]` evaluation triggers deterministically when the wrapped stage's `statemap` transition closes.
- **Concurrency & ordering:** Sibling read-only readers inside a `check_group` (e.g., `diff-review` + `compliance`) execute concurrently under the item's read-only run group and join before routing; findings from all readers are aggregated in deterministic stage-declaration order so the writer sees every finding in one pass.
- **One writer:** Only the drain loop's `statemap` transition writer records loop round transitions and emits `loop.check.*` events; checker scripts and read-only agent readers never mutate store state.
- **Existing state:** Existing `config/tillr/workflows/*.json` files remain valid and load through the same compiled representation; `tools/tillr-drain/internal/postgatereview/` is replaced by the embedded `git-landing` loop file without changing store schema.
- **Forbidden behavior:** Core must never execute check commands via `sh -c` with interpolated `{{var}}` strings (always direct `argv` exec); a check path escaping the repository or pack root (`../` traversal or outside symlink) is refused as `hard_fail`.
- **What done looks like:** `tillr workflow show post-gate-review` prints the compiled DAG and resolved `description_file` paths; `tools/tillr-drain` executes both the `git-landing` post-gate review loop and a non-Git `chart` `[steps.check]` loop using zero Git-specific branches in the loop engine.

---

## 5. Open Questions

1. 💬 **OQ-DRL1: How should a declarative `[check]` review-fix loop handle non-identical oscillating edits that keep failing review?**

   <!-- vantage: question id=OQ-DRL1 leaning="Allow an optional per-loop escalation_after_rounds ceiling (defaulting to none/witness-only) that routes to the P2 escalation ladder rather than closing the item as 'exhausted'." -->

   When a worker repeats the exact same candidate (`input_digest` unchanged), the loop already halts immediately and escalates. But an agent can also oscillate — making slightly different edits each round that fail review without converging. Under [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger), `tillr` has no arbitrary worker retry budgets or "exhausted" states.

   - **Option A (Optional `escalate_after_rounds` bound, routing to P2 ladder):** Loops default to digest-witness convergence, and domain packs may set an explicit `escalate_after_rounds = N` that hands off to the escalation ladder (never closing the item as "exhausted").
   - **Option B (Strict witness-only + watch alert):** Forbid any round count in loop specs; rely solely on digest-repeat halts and `tillr-watch` anomaly rules to page the whale/owner on oscillation.

   _Leaning:_ Allow an optional per-loop escalation_after_rounds ceiling (defaulting to none/witness-only) that routes to the P2 escalation ladder rather than closing the item as 'exhausted'.

   **Answer:**
   > _(empty — fill in when decided)_

---

## 6. Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DRL1"></a>`D-DRL1` | **Designer's decision (owner may overturn):** All `[check]` loop control executes in the orchestrator outside agent sessions; agents execute only plain work/review stages. | 2026-12-06 | [§3](#3-orchestrator-driven-check-review-fix-subtrees) | not built |
| <a id="D-DRL2"></a>`D-DRL2` | **Designer's decision (owner may overturn):** Identical `(stage_id, input_digest)` repeats always halt immediately and route to P2 escalation, honoring [`OQ-PT6`](./tillr-planning-node-model-tiering.md#decision-ledger). | 2026-12-06 | [§3.2](#32-convergence-vs-standing-attempt-budget-ruling) | not built |
| <a id="D-DRL3"></a>`D-DRL3` | **Designer's decision (owner may overturn):** Check commands execute via direct `argv` only (never `sh -c` interpolation) and refuse paths escaping pack or repository roots. | 2026-12-06 | [§4](#4-completeness-and-operational-invariants) | not built |
