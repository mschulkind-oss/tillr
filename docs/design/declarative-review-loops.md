---
title: "Declarative review and iteration loops: composable workflows and orchestrator-driven check subtrees"
author: "Agent"
date: 2026-12-06
updated: 2026-12-06
status: accepted
stage: DECIDED
next: "Author the companion implementation plan (declarative-review-loops-plan.md) once statemap core migrations complete."
depends-on:
  - declarative-domain-policy.md
  - statemap.md
  - tillr-graph-is-the-path.md
tags: [tillr, design, workflows, review-loops, declarative-policy, gascity-borrowing, chart]
summary: "P1 sub-design (first after statemap core migrations): introduces composable workflow inheritance (extends, [vars], condition, description_file shadowing) and orchestrator-driven [check] review-fix subtrees with 0/75/78 infrastructure-vs.-verdict separation, extracting hardcoded post-gate review loops out of tools/tillr-drain/ into domain packs. All local decisions are settled under Operating rulings Section 2.2a."
vantage:
  status-chip: true
---

# Extract hardcoded post-gate review and retry loops into composable declarative check subtrees

**Status:** 2026-12-06. Grounded against `HEAD` (`b06d6939503b`) and [`gascity-borrowing.md`](../research/gascity-borrowing.md). Nothing built yet (`ls tools/tillr/workflow` fails on 2026-12-06). Priority **P1** after `statemap` core migrations (authored policy format settled in [`declarative-domain-policy.md`](./declarative-domain-policy.md#D-DDP5) as strict TOML). [`OQ-DRL1`](#OQ-DRL1) is settled under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) by standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), and designer's decisions [`D-DRL1`](#D-DRL1) through [`D-DRL6`](#D-DRL6) remain overturnable by the owner.

> **In short.** Post-gate diff review, compliance reading, and worktree-hygiene retries are domain loops, not core `tillr-drain` Go code. Moving them into declarative workflow specs with `extends`, `[vars]`, compile-time `condition`, layer-shadowed `description_file`, and orchestrator-driven `[check]` subtrees (with explicit `0`/`75`/`78`/nonzero exit semantics) removes hardcoded Git review logic from core and gives non-Git consumers like `chart` identical review-fix machinery out of the box.

**Why it matters.** Today `tools/tillr-drain/internal/postgatereview/` (`Classify`, `NeedsReaders`, `RunReaders`, `Decide`, `ComplianceReader`, `LandingReader`, `PlanReader`, `AuditReader`), `tools/tillr-drain/internal/diffreview/`, `tools/tillr-drain/internal/reviewcheck/`, and `postGateReview` in `tools/tillr-drain/drain/judge_landing.go` hardcode Git-specific post-gate review orchestration, while eight tracked files under `config/tillr/workflows/` copy multi-kilobyte single-line prompt strings across separate JSON definitions. Neither can be customized for `chart` without editing core Go code.

**The shape.** A pure workflow compiler in `tools/tillr/workflow` (`extends` -> `[vars]` -> `condition` -> `description_file` resolution -> `[check]` subtree expansion) feeding one domain-agnostic orchestrator check-loop driver whose outcomes emit `statemap` events.

**Cost.** Adds `tools/tillr/workflow` (distinct from `tools/tillr/loops`, which owns `composable-audit-loops` / `tillr-audit`), preserves read compatibility with `config/tillr/workflows/*.json` and `tools/tillr-drain/workflow/workflow.go` (`WorkflowWatch`, `WorkflowPrecondition`), and migrates `postgatereview` routing into a declarative `git-landing` loop file.

**Start at [§2](#2-workflow-composition-extends-vars-condition-description_file)** for inheritance and [§3](#3-orchestrator-driven-check-review-fix-subtrees) for `[check]` subtrees, `0`/`75`/`78` exit handling, and convergence rules.

**Needs your ruling:** None; [`OQ-DRL1`](#OQ-DRL1) is settled in the [Decision Ledger](#decision-ledger) under standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), and designer's decisions `D-DRL1` through `D-DRL6` remain overturnable by the owner.

**Reads with:** [`declarative-domain-policy.md`](./declarative-domain-policy.md) (umbrella boundary and strict-TOML policy format [`D-DDP5`](./declarative-domain-policy.md#D-DDP5)), [`gascity-borrowing.md`](../research/gascity-borrowing.md) (Gas City Formulas v2 audit), [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) (P2 — consumes loop escalation outcomes), and [`tillr-review-rules.md`](./tillr-review-rules.md) (existing Git-landing review routing).

---

## 1. What Leaves `tillr-drain` Core

Today, `tools/tillr-drain/` and `config/tillr/workflows/` hardcode two distinct surfaces that belong in domain policy:

1. **Git-landing post-gate readers:** `tools/tillr-drain/internal/postgatereview/` (`classify.go`, `readers.go`, `route.go`, `runner.go`), `internal/diffreview/`, `internal/reviewcheck/`, and `postGateReview` (`tools/tillr-drain/drain/judge_landing.go`) classify changed files, run concurrent read-only `compliance`, `landing`, `plan:<path>`, and `audit:<path>` readers, probe and restore reader Git worktrees on dirtiness or `HEAD` movement (`RunReaders`, `MaxAttempts = 2`), group findings by repair actor (`designer` staged before `worker`), and stop on identical repeated objection keys.
2. **Duplicated workflow definitions:** Eight tracked files under `config/tillr/workflows/` (`build-pieces@v1.json`, `conflict-answer@v1.json`, `design-from-scouts@v1.json`, `doc-triage@v1.json`, `planned-build@v1.json`, `scout-then-build@v1.json`, `scouted-design@v1.json`, `single-worker@v1.json`), resolved by `ResolveWorkflowFile` (`tools/tillr-item/item/workflow.go`) and validated by `tools/tillr-drain/workflow/workflow.go`, duplicate stage definitions and inline multi-paragraph prompts because the JSON format has no `extends`, `[vars]`, or `description_file`.

Under this design, **`tillr` core executes a generic `[check]` review-fix loop engine** that knows nothing about Git diffs, worktrees, or compliance rulebooks. The `git-landing` domain pack declares its diff-review, compliance, plan-readiness, and design-audit loops using that engine; **`chart`** declares its own artifact- or data-review loops using the exact same engine.

### Terms

- **Check subtree** *(coined here)*: a declarative `[steps.check]` verifier or `check_group` reader bundle attached to a workflow stage and driven by the orchestrator outside any worker session.
- **Convergence witness** *(coined here)*: the `(stage_id, input_digest)` candidate digest and wording-independent `finding_key` set checked by the orchestrator before returning findings to a writer.
- **Layer-shadowed `description_file`** *(coined here)*: a relative `../assets/<path>.md` prompt reference resolved through pack and repository priority layers so a consumer overrides a rubric without copying the workflow DAG.
- **Sandbox probe** *(coined here)*: an optional pack-supplied read-only verification and restore hook invoked after a check round (used by `git-landing` for worktree cleanliness and `HEAD` checks; omitted by non-Git packs).

---

## 2. Workflow Composition (`extends`, `[vars]`, `condition`, `description_file`)

Borrowed from Gas City Formulas v2 ([`gascity-borrowing.md` §2.1](../research/gascity-borrowing.md#21-formulas-v2-docsreferencespecsformula-spec-v2md)) and adapted to `tillr`'s strict validation rules in a new `tools/tillr/workflow` compiler package (distinct from `tools/tillr/loops`, which owns `composable-audit-loops` / `tillr-audit` and `loop.cycle.*` events). Per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5), new authored loop files use strict TOML decoded with `github.com/pelletier/go-toml/v2` (`DisallowUnknownFields()`), while the compiled intermediate representation (IR) remains format-agnostic ([`D-DRL4`](#D-DRL4)) so existing `config/tillr/workflows/*.json` files continue to load into the same IR.

1. **Inheritance (`extends = ["<base-workflow>"]`):**
   - A child workflow may extend one or more parent workflows (evaluated left-to-right).
   - A child stage with the same `id` as an inherited stage replaces that stage **whole-step in-place** (preserving its declaration order, which lets a child splice new stages before an inherited stage by redeclaring its `needs`). New child stages append.
   - Circular `extends` chains fail compilation with the full cycle path.
   - `checkpoint = true` (analogous to Gas City's `pour`) is monotonic through `extends`: a child cannot opt out of an ancestor's checkpoint persistence.
2. **Typed variables (`[vars.<name>]`):**
   - Each variable declares `default` (optional), `required` (`bool`, default `false`), and optional `pattern` (Go regexp). Combining `required = true` with `default` is a validation error.
   - `{{var}}` substitutes into stage `title`, `description`, `command` `argv` entries (never concatenated into `sh -c`), and numeric knobs such as `infra_retry_max`. Unresolved `{{var}}` references fail compilation immediately.
3. **Compile-time `condition`:**
   - Supports `{{var}}`, `!{{var}}`, `{{var}} == "value"`, and `{{var}} != "value"` (falsy values: `""`, `"false"`, `"0"`, `"no"`, `"off"`).
   - Excluded stages are pruned along with their incoming/outgoing edges before graph validation; if pruning disconnects a required exit stage, compilation fails loudly.
4. **Layer-shadowed `description_file`:**
   - Stages may specify `description_file = "../assets/<path>.md"` instead of an inline `prompt` string.
   - Paths starting with `../assets/` resolve through pack/repo priority layers (highest layer wins), letting a repo or domain pack override only a reviewer's rubric while inheriting the entire loop DAG unchanged.
   - Missing `description_file` paths fail compilation fast (never silently falling back to an empty prompt). Files larger than `4096` bytes render as a verified file-read pointer in the worker brief to keep prompt envelopes bounded.
5. **Preserved `tillr` workflow contracts:**
   - Existing `tools/tillr-drain/workflow/workflow.go` fields compile unchanged into the IR: `precondition` (`WorkflowPrecondition`, exit `77` skip), `watch` (`WorkflowWatch`: `cycle_anchor` and `oscillation_pairs`, validated by `ValidateWorkflowWatchRefs` and linted by `tools/tillr/watch/lint_workflow.go`), `inputs`/`outputs`, `write_scope`, `max_parallel`, and `exit` (`requires_nodes`, `requires_candidate`).

---

## 3. Orchestrator-Driven `[check]` Review-Fix Subtrees

Instead of writing Go state machines per review type, a stage may declare a `[steps.check]` table (either a command verifier or a read-only agent reviewer subtree). **The orchestrator drives every check iteration outside any worker session** ([`D-DRL1`](#D-DRL1)).

### 3.1 Exit-code and outcome contract (Verdict vs. Infrastructure)

Borrowing Gas City's exit `0` / `75` / `78` / nonzero separation and aligning it with `tillr-gate`'s `pass` / `fail` / `stalled` three-way contract and `postgatereview.RunReaders`'s malformed-verdict retry:

| Checker outcome | Meaning | Counts as a review/fix round? | Orchestrator action |
| :--- | :--- | :--- | :--- |
| **Exit `0` (or agent verdict `pass`)** | Satisfied | n/a | Closes the check stage `pass` and advances downstream stages. |
| **Exit `75` (`EX_TEMPFAIL`), `tillr-gate` `stalled`, or check timeout** | Infrastructure unreachable / blind read | **No** | Retries the check *without* re-running the worker, up to `infra_retry_max` (default `3`, exponential backoff `10s`, `30s`, `90s`), then escalates to P2 (`infra-stalled`). |
| **Exit `78` (`EX_CONFIG`) or unlaunchable script** | Environment misconfiguration (missing binary, non-executable) | **No** | Emits `loop.check.unlaunchable` event and routes immediately to P2 hold (`config-hold`), never burning worker turns. |
| **Malformed/unreadable agent verdict or failed `sandbox_probe`** | Reader broke output schema or dirtied its read-only sandbox | **No** | Restores sandbox via probe hook if configured and retries the reader once in a fresh read-only session (`malformed_retry_max = 1`, matching `postgatereview.MaxAttempts = 2`); a second failure routes to `judge-unreadable` ([`D-DRL5`](#D-DRL5)). |
| **Other nonzero (or agent verdict `not-done` / `findings`)** | Actionable "not yet" verdict | **Yes** | Evaluates convergence witness (`(stage_id, input_digest)` and wording-independent `finding_key`); if novel, routes findings by repair actor (or returns them to the warm worker session via a suspended tool call — "parked tool calls", where the session pauses on a land/check call until the verifier replies). |
| **Hard failure (`failure_class = "hard"`)** | Unrecoverable stage error (e.g., path-escape refusal, schema violation) | **No** | Closes loop `hard_fail` immediately without invoking checker; routes to P2 escalation. |

### 3.2 Convergence, repeat-key halts, and oscillation detection

`tillr`'s standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) forbids arbitrary worker attempt-count exhaustion (*"No attempt counts, retry budgets or 'exhausted' states"*), and owner ruling [`OQ-DR2`](./tillr-diff-review.md#decision-ledger) ([`tillr-diff-review.md` §5.4](./tillr-diff-review.md#54-when-the-reviewer-and-the-worker-disagree)) requires stopping for escalation on an identical repeated objection without a dismissal mechanism.

- **Identical repeat (`input_digest` or `finding_key` unchanged, [`D-DRL2`](#D-DRL2)):** If either `(stage_id, input_digest)` is unchanged OR any returned finding's wording-independent `finding_key` equals a prior recorded key in the item's chain (preserving `reviewcheck.IdenticalRepeats`), the loop halts immediately and routes to P2 escalation (`repeated-finding` / `owner-stop`), preserving the objection and the writer's response together.
- **Non-identical oscillating edits ([`OQ-DRL1`](#OQ-DRL1), Option B):** Applying [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), loop specs carry **no** worker round-count ceiling (`escalate_after_rounds` is rejected as an attempt count). Each `[steps.check]` table expands in the compiled DAG to a `<stage-id>.check` node so non-identical review-fix oscillations are declared via `watch.oscillation_pairs` (`a != b`) and `watch.cycle_anchor` — reusing the `WorkflowWatch` contract already built in `tools/tillr-drain/workflow/workflow.go` and linted by `tools/tillr/watch/lint_workflow.go` — so `tillr-watch` detects and escalates anomalous loops without adding worker attempt budgets to the drain.

### 3.3 Repair-actor routing and read-only `sandbox_probe`

To extract `postgatereview.Decide` and `postgatereview.RunReaders` out of core Go without losing any `git-landing` behavior ([`D-DRL5`](#D-DRL5), [`D-DRL6`](#D-DRL6)):

- **Deterministic aggregation and repair-actor order:** Sibling read-only readers inside a `check_group` run concurrently and join before routing; findings aggregate in stage-declaration order. Each finding may carry a `repair_actor` (defaulting to the checked stage's writer). When findings span multiple actors, the loop dispatches one joined turn per actor in declared `repair_actor_order` (for example `["designer", "worker"]` in `git-landing`, preserving [`D-RJ4`](./tillr-review-rules.md#D-RJ4) and staging `designer` before `worker` while recording only `designer` repeat keys during the staged turn).
- **Optional `sandbox_probe` hook:** A `check_group` or `[steps.check]` may declare a pack-supplied `sandbox_probe` command/hook run after each reader round. `git-landing` registers its worktree cleanliness/`HEAD` probe and restore hook; `chart` omits it. Core never inspects `.git` state directly.

### 3.4 Fail-closed scopes and post-settlement teardown

A loop may group stages inside a `scope` (`on_fail = "abort_scope"`): only `pass` and `skipped` keep the scope alive; any other close aborts remaining open scope members and preserves failure metadata. Optional `role = "teardown"` stages run *after* workflow settlement so cleanup can inspect the final outcome (e.g., clean workspace on pass, preserve artifacts on fail) without re-grading the item.

### 3.5 Concrete specimens: `git-landing` vs. `chart`

The specimens below use strict TOML per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5).

**In the `git-landing` domain pack (`loops/post-gate-review.toml`):**

```toml
workflow = "post-gate-review"
version = 1

[vars.enable_compliance]
default = "true"

[watch]
oscillation_pairs = [{ a = "write", b = "gate-and-review", threshold = 4, hint = "review-fix oscillation" }]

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
repair_actor_order = ["designer", "worker"]
sandbox_probe = "git-landing:worktree-clean"
on_findings = "return_to_writer"
on_stall = "escalate:gate-stall"
infra_retry_max = 3
malformed_retry_max = 1
check_timeout = "5m"
```

**In a non-Git `chart` domain pack (`loops/artifact-review.toml`):**

```toml
workflow = "artifact-review"
version = 1

[watch]
oscillation_pairs = [{ a = "produce-artifact", b = "produce-artifact.check", threshold = 4, hint = "schema check oscillation" }]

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

- **Degenerate inputs:** Zero `steps`, duplicate step IDs, `extends` cycles, `check` combined with `gate` on the same step, `check_timeout <= 0s`, or `malformed_retry_max < 0` fail static compilation before any run starts. Empty `children` on a `check_group` is a compilation error.
- **Defaults (with units):** `check_timeout = "5m"`, `infra_retry_max = 3`, `infra_backoff = ["10s", "30s", "90s"]`, `malformed_retry_max = 1`, `description_file_inline_limit_bytes = 4096`.
- **Trigger:** Compilation runs once at `tillr drain loop --check` / startup and on pass-boundary policy reload; `[check]` evaluation triggers deterministically when the wrapped stage's `statemap` transition closes.
- **Concurrency & ordering:** Sibling read-only readers inside a `check_group` execute concurrently under the item's read-only run group and join before routing; findings aggregate in deterministic stage-declaration order so the writer sees every finding in one pass.
- **One writer & event namespace:** Only the drain loop's `statemap` transition writer records loop round transitions and emits `loop.check.*` events (disjoint from `tools/tillr/loops`'s `loop.cycle.*`, `loop.evidence.*`, and `loop.brief.*` events); checker scripts and read-only agent readers never mutate store state.
- **Existing state:** Existing `config/tillr/workflows/*.json` files remain valid and load through the same compiled representation; `tools/tillr-drain/internal/postgatereview/` is replaced by the embedded `git-landing` loop file without changing store schema.
- **Forbidden behavior:** Core must never execute check commands via `sh -c` with interpolated `{{var}}` strings (always direct `argv` exec); a check path escaping the repository or pack root (`../` traversal or outside symlink) is refused as `hard_fail` ([`D-DRL3`](#D-DRL3)).
- **What done looks like:** `tillr workflow show post-gate-review` prints the compiled DAG and resolved `description_file` paths; `tools/tillr-drain` executes both the `git-landing` post-gate review loop and a non-Git `chart` `[steps.check]` loop using zero Git-specific branches in the loop engine.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-DRL1"></a>[`OQ-DRL1`](#OQ-DRL1) | **Settled under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) by standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) (2026-11-17: *"No attempt counts, retry budgets or 'exhausted' states."* — Option B, owner may overturn):** Forbid worker round-count ceilings in loop specs; halt identical repeats immediately via convergence witness and detect non-identical review-fix oscillations through `workflow.watch.oscillation_pairs` / `cycle_anchor` and `tillr-watch`. **Rejected:** an optional `escalate_after_rounds = N` ceiling (Option A), which introduces a worker attempt count forbidden by [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6). | 2026-12-06 | [§3.2](#32-convergence-repeat-key-halts-and-oscillation-detection) | not built |
| <a id="D-DRL1"></a>`D-DRL1` | **Designer's decision (owner may overturn):** All `[check]` loop control executes in the orchestrator outside agent sessions; agents execute only plain work/review stages. **Rejected:** in-session self-checking prompts where the worker grades its own output. | 2026-12-06 | [§3](#3-orchestrator-driven-check-review-fix-subtrees) | not built |
| <a id="D-DRL2"></a>`D-DRL2` | **Designer's decision (owner may overturn):** Identical `(stage_id, input_digest)` repeats OR repeated wording-independent `finding_key` values always halt immediately and route to P2 escalation, honoring [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) and [`OQ-DR2`](./tillr-diff-review.md#decision-ledger). **Rejected:** checking only raw candidate digest (which misses identical objections across two different commits) or adding a dismissal override. | 2026-12-06 | [§3.2](#32-convergence-repeat-key-halts-and-oscillation-detection) | not built |
| <a id="D-DRL3"></a>`D-DRL3` | **Designer's decision (owner may overturn):** Check commands execute via direct `argv` only (never `sh -c` interpolation) and refuse paths escaping pack or repository roots as `hard_fail`. **Rejected:** shell-interpolated command strings or silent fallback on missing `description_file`. | 2026-12-06 | [§2](#2-workflow-composition-extends-vars-condition-description_file), [§4](#4-completeness-and-operational-invariants) | not built |
| <a id="D-DRL4"></a>`D-DRL4` | **Designer's decision (owner may overturn):** Place the workflow/loop compiler in `tools/tillr/workflow` (keeping `tools/tillr/loops` dedicated to `tillr-audit`) with a format-agnostic compiled IR that loads existing `config/tillr/workflows/*.json` alongside strict TOML authored loop files ([`D-DDP5`](./declarative-domain-policy.md#D-DDP5)). **Rejected:** overloading `tools/tillr/loops` or breaking read compatibility with tracked JSON workflows. | 2026-12-06 | [§2](#2-workflow-composition-extends-vars-condition-description_file) | not built |
| <a id="D-DRL5"></a>`D-DRL5` | **Designer's decision (owner may overturn):** Keep read-only sandbox verification (`sandbox_probe`) as an optional pack-supplied hook and retry malformed/tainted reader sessions once (`malformed_retry_max = 1`) before holding on `judge-unreadable`. **Rejected:** hardcoding Git worktree probing in core or treating malformed reader output as an actionable worker finding. | 2026-12-06 | [§3.1](#31-exit-code-and-outcome-contract-verdict-vs-infrastructure), [§3.3](#33-repair-actor-routing-and-read-only-sandbox_probe) | not built |
| <a id="D-DRL6"></a>`D-DRL6` | **Designer's decision (owner may overturn):** Support declared `repair_actor_order` on `check_group` so mixed findings route one joined turn per actor in deterministic order (staging `designer` before `worker` for `git-landing`, preserving [`D-RJ4`](./tillr-review-rules.md#D-RJ4)). **Rejected:** hardcoding `designer`-first routing in core or sending separate unjoined turns per reader to the same writer. | 2026-12-06 | [§3.3](#33-repair-actor-routing-and-read-only-sandbox_probe) | not built |
