---
title: "Declarative review and iteration loops: composable workflows and orchestrator-driven check subtrees"
author: "Agent"
date: 2026-12-06
updated: 2026-12-25
status: accepted
stage: DECIDED
next: "Finish the TOML composition passes and the shared CLI/item/watch integration, migrate post-gate readers, and prove a non-Git pack per declarative-review-loops-plan.md; then settle this design to BUILT."
depends-on:
  - declarative-domain-policy.md
  - ../reference/statemap.md
  - tillr-graph-is-the-path.md
tags: [tillr, design, workflows, review-loops, declarative-policy, gascity-borrowing, chart]
summary: "P1 sub-design reconciled with the whole-item graph: composable workflow templates expand to nodes, checks separate verdicts from infrastructure exceptions, and the git-lean post-gate readers move into domain policy. The compiler and generic check engine are partly built; migration and non-Git proof remain."
vantage:
  status-chip: true
---

# Extract hardcoded post-gate review and retry loops into composable declarative check subtrees

**Status:** Reconciled 2026-12-22 against the [whole-item graph](./tillr-graph-is-the-path.md), current [`statemap`](../reference/statemap.md) work, and this tree; compiler status corrected 2026-12-24. The strict TOML/JSON decoders and compiled form (`tools/tillr/workflow`), generic `tools/tillr-drain/internal/checkloop` engine, `loop.check.*` events, startup validation, and ordinary-workflow check settlement are built. The embedded `git-lean` loop specimen exists, but the live post-gate reader path still uses `postgatereview`; the TOML composition passes (`extends`, `[vars]`, `condition`, `description_file`, and `[steps.check]` expansion), `tillr drain workflow show`, and the non-Git end-to-end fixture are not built. Authored policy remains strict TOML under [`D-DDP5`](./declarative-domain-policy.md#D-DDP5). [`OQ-DRL1`](#OQ-DRL1) is settled under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) by standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), and designer's decisions [`D-DRL1`](#D-DRL1) through [`D-DRL6`](#D-DRL6) remain overturnable by the owner.

> **In short.** Post-gate diff review, compliance reading, and worktree-hygiene retries are domain loops, not core `tillr-drain` Go code. Moving them into declarative workflow specs with `extends`, `[vars]`, compile-time `condition`, layer-shadowed `description_file`, and orchestrator-driven `[check]` subtrees (with explicit `0`/`75`/`78`/nonzero exit semantics) removes hardcoded Git review logic from core and gives non-Git consumers like `chart` identical review-fix machinery out of the box.

**Why it matters.** Today `tools/tillr-drain/internal/postgatereview/` (`Classify`, `NeedsReaders`, `RunReaders`, `Decide`, `ComplianceReader`, `LandingReader`, `PlanReader`, `AuditReader`), `tools/tillr-drain/internal/diffreview/`, `tools/tillr-drain/internal/reviewcheck/`, and `postGateReview` in `tools/tillr-drain/drain/judge_landing.go` hardcode Git-specific post-gate review orchestration, while six tracked files under `config/tillr/workflows/` copy multi-kilobyte single-line prompt strings across separate JSON definitions. Neither can be customized for `chart` without editing core Go code.

**The shape.** A pure workflow compiler in `tools/tillr/workflow` (`extends` -> `[vars]` -> `condition` -> `description_file` resolution) expands a declarative template into the item's graph. Check and review stages are distinct nodes; the domain-agnostic drain check driver records their explicit endings and `loop.check.*` events. A template is gone after expansion, and neither a live loop nor a mutable stage owns item history.

**Cost.** Keeps `tools/tillr/workflow` distinct from `tools/tillr/loops` (which owns `composable-audit-loops` / `tillr-audit`), preserves read compatibility with `config/tillr/workflows/*.json` and `tools/tillr-drain/workflow/workflow.go` (`WorkflowWatch`, `WorkflowPrecondition`), and completes migration of live `postgatereview` routing into the embedded `git-lean` domain loop.

**Start at [§2](#2-workflow-composition-extends-vars-condition-description_file)** for inheritance and [§3](#3-orchestrator-driven-check-review-fix-subtrees) for `[check]` subtrees, `0`/`75`/`78` exit handling, and convergence rules.

**Needs your ruling:** None; [`OQ-DRL1`](#OQ-DRL1) is settled in the [Decision Ledger](#decision-ledger) under standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), and designer's decisions `D-DRL1` through `D-DRL6` remain overturnable by the owner.

**Current build boundary (2026-12-24):** `tools/tillr/workflow` owns strict TOML/JSON decoding, graph validation, and IR, but does not yet run the [§2](#2-workflow-composition-extends-vars-condition-description_file) composition passes or expand `[steps.check]`; `tools/tillr-drain/internal/checkloop` owns generic command/agent check execution and `loop.check.*` persistence; drain startup/reload and workflow settlement invoke them. Still on the old path: live `postGateReview` continues through `internal/postgatereview`, shared item/watch consumers and `workflow show` are incomplete, and no non-Git `chart` end-to-end proof exists. This is a partial build, not a reason to stamp `BUILT`.

**Reads with:** [`declarative-domain-policy.md`](./declarative-domain-policy.md) (umbrella boundary and strict-TOML policy format [`D-DDP5`](./declarative-domain-policy.md#D-DDP5)), [`gascity-borrowing.md`](../research/gascity-borrowing.md) (Gas City Formulas v2 audit), [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) (P2 - consumes loop outcomes), [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md) (node, policy, ending, and repetition model), and [`tillr-review-rules.md`](./tillr-review-rules.md) (existing `git-lean` review routing).

---

## 1. What Leaves `tillr-drain` Core

Today, `tools/tillr-drain/` and `config/tillr/workflows/` hardcode two distinct surfaces that belong in domain policy:

1. **Git-lean post-gate readers:** `tools/tillr-drain/internal/postgatereview/` (`classify.go`, `readers.go`, `route.go`, `runner.go`), `internal/diffreview/`, `internal/reviewcheck/`, and `postGateReview` (`tools/tillr-drain/drain/judge_landing.go`) classify changed files, run concurrent read-only `compliance`, `landing`, `plan:<path>`, and `audit:<path>` readers, probe and restore reader Git worktrees on dirtiness or `HEAD` movement, group findings by repair actor (`designer` staged before `worker`), and detect identical repeated objection keys. `MaxAttempts = 2` is an implementation compatibility mechanism, not the target graph policy.
2. **Duplicated workflow definitions:** Six tracked files under `config/tillr/workflows/` (`build-pieces@v1.json`, `conflict-answer@v1.json`, `design-from-scouts@v1.json`, `doc-triage@v1.json`, `planned-build@v1.json`, `scouted-design@v1.json`), resolved by `ResolveWorkflowFile` (`tools/tillr-item/item/workflow.go`) and validated by `tools/tillr-drain/workflow/workflow.go`, duplicate stage definitions and inline multi-paragraph prompts because the JSON format has no `extends`, `[vars]`, or `description_file`.

Under this design, **`tillr` core executes a generic `[check]` review-fix engine** that knows nothing about Git diffs, worktrees, or compliance rulebooks. The `git-lean` domain pack declares its diff-review, compliance, plan-readiness, and design-audit nodes using that engine; **`chart`** declares its own artifact- or data-review nodes using the exact same engine.

### Terms

- **Check subtree** *(coined here)*: a declarative `[steps.check]` verifier or `check_group` reader bundle attached to a workflow template. Expansion creates ordinary item-graph nodes; the orchestrator, not the worker session, claims and settles them.
- **Convergence witness** *(coined here)*: the checked node's cause plus its normalized evidence keys (the wording-independent `finding_key` set for actionable findings), compared against earlier node endings in the item's chain before returning findings to a writer. The node retains its input digest as provenance, not as part of a repeat key.
- **Layer-shadowed `description_file`** *(coined here)*: a relative `../assets/<path>.md` prompt reference resolved through pack and repository priority layers so a consumer overrides a rubric without copying the workflow DAG.
- **Sandbox probe** *(coined here)*: an optional pack-supplied read-only verification and restore hook invoked after a check node runs (used by `git-lean` for worktree cleanliness and `HEAD` checks; omitted by non-Git packs).

---

## 2. Workflow Composition (`extends`, `[vars]`, `condition`, `description_file`)

Borrowed from Gas City Formulas v2 ([`gascity-borrowing.md` §2.1](../research/gascity-borrowing.md#21-formulas-v2-docsreferencespecsformula-spec-v2md)) and adapted to `tillr`'s strict validation rules in a new `tools/tillr/workflow` compiler package (distinct from `tools/tillr/loops`, which owns `composable-audit-loops` / `tillr-audit` and `loop.cycle.*` events). Per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5), new authored loop files use strict TOML decoded with `github.com/pelletier/go-toml/v2` (`DisallowUnknownFields()`), while the compiled intermediate representation (IR) remains format-agnostic ([`D-DRL4`](#D-DRL4)) so existing `config/tillr/workflows/*.json` files continue to load into the same IR.

1. **Inheritance (`extends = ["<base-workflow>"]`):**
   - A child workflow may extend one or more parent workflows (evaluated left-to-right), found highest-priority first across `CompileOptions.WorkflowLayers`.
   - A child stage with the same `id` as an inherited stage replaces that stage **whole-step in-place** (preserving its declaration order, which lets a child splice new stages before an inherited stage by redeclaring its `needs`). New child stages append.
   - Top-level maps (`vars`, `scopes`, `inputs`, `outputs`) merge left-to-right, with later parents and then the child overriding matching keys. `[defaults]` overlays field by field. Optional top-level settings (`watch`, `exit`, `precondition`, `max_parallel`) come from the rightmost parent unless the child sets them. `edges` concatenate, dropping only exact duplicates: every edge field must match, including `requires_passed`, so edges with different prerequisites are both kept.
   - Circular `extends` chains fail compilation with the full cycle path. Two parents may share an ancestor.
   - `checkpoint = true` (analogous to Gas City's `pour`) is monotonic through `extends`: a child cannot opt out of an ancestor's checkpoint persistence. This holds for the workflow and for each replaced stage; an explicit `checkpoint = false` against an ancestor's `true` fails compilation.
2. **Typed variables (`[vars.<name>]`):**
   - Each variable declares `default` (optional), `required` (`bool`, default `false`), and optional `pattern` (a Go regexp that must match the whole value). Combining `required = true` with `default` is a validation error, and so is supplying an undeclared variable.
   - `{{var}}` substitutes into stage and check `title`, `description`, `prompt`, `description_file`, and `argv` entries (never concatenated into `sh -c`), duration values (`check_timeout`, `[steps.check].timeout`, `infra_backoff`), and numeric policy values (`max_parallel`, `timeout_ms`, `description_file_inline_limit_bytes`). Unresolved `{{var}}` references fail compilation immediately.
3. **Compile-time `condition`:**
   - Supports `{{var}}`, `!{{var}}`, `{{var}} == "value"`, and `{{var}} != "value"` (falsy values: `""`, `"false"`, `"0"`, `"no"`, `"off"`). An omitted condition is true; a condition whose variable is empty is false.
   - Excluded stages are pruned along with their incoming/outgoing edges, and their IDs leave the remaining `needs`, `check_group` `children`, and edge `requires_passed` lists, before graph validation. If pruning removes a required exit stage, disconnects one, or empties a `check_group`, compilation fails loudly.
4. **Layer-shadowed `description_file`:**
   - Stages may specify `description_file = "../assets/<path>.md"` instead of an inline `prompt` string. Setting both fails compilation.
   - Paths starting with `../assets/` resolve through pack/repo priority layers (highest layer wins), letting a repo or domain pack override only a reviewer's rubric while inheriting the entire loop DAG unchanged.
   - Absolute paths, `..` traversal, and symlinks that leave the layer root fail compilation at once, without trying a lower layer. A `Layer.Root` directory follows symlinks that stay inside it. A `Layer.FS` (an in-memory or embedded file system) has no real root to compare a symlink target against, so any symlink on the path is refused. Parent workflows loaded through `extends` follow the same rules ([`D-DRL3`](#D-DRL3)).
   - Missing `description_file` paths fail compilation fast (never silently falling back to an empty prompt). Files larger than `4096` bytes render as a verified file-read pointer (resolved path, byte size, and SHA-256 digest) in the worker brief to keep prompt envelopes bounded.
5. **Preserved `tillr` workflow contracts:**
   - Existing `tools/tillr-drain/workflow/workflow.go` fields compile unchanged into the IR: `precondition` (`WorkflowPrecondition`, exit `77` skip), `watch` (`WorkflowWatch`: `cycle_anchor` and `oscillation_pairs`, validated by `ValidateWorkflowWatchRefs` and linted by `tools/tillr/watch/lint_workflow.go`), `inputs`/`outputs`, `write_scope`, `max_parallel`, and `exit` (`requires_nodes`, `requires_candidate`).
6. **How a TOML workflow is found and run:** An *item workflow* (a term used in this document) is a file named `<name>@v<N>.json` or `<name>@v<N>.toml` that an item can name. A *loop file*, such as `post-gate-review.toml`, has no `@v<N>` in its name and is never resolved by reference.
   - **Lookup ([`D-DRL8`](#D-DRL8)):** Directories keep their existing order: configured charter, repository, built-in charter, installation. The first directory holding either extension wins. If that directory holds both `<ref>.json` and `<ref>.toml`, the lookup fails with `workflow-ambiguous-file` and names both paths.
   - **Running ([`D-DRL7`](#D-DRL7)):** `tillr-drain` compiles a TOML item workflow through `tools/tillr/workflow`, converts the compiled form to the drain's own JSON shape, and passes that to the existing `DecodeWorkflow`. Every drain validation rule therefore applies to both formats.
   - **Nothing is dropped silently:** Each compiled field is copied to the drain field of the same meaning, already applied by the compiler (for example `extends`, `condition`, `needs`, and `description_file`), or refused with `workflow-toml-unsupported`, which names the step and field. Until the drain can run them, the refused set includes `check` and `check_group` stages, `scopes`, and `role = "teardown"`.
   - **Arguments:** TOML declares `[vars]`, not `args`. Arguments supplied by an item or a containing stage become variable values, and each must be a string. An undeclared or missing required variable refuses the load.

## 3. Orchestrator-Driven `[check]` Review-Fix Subtrees

Instead of writing Go state machines per review type, a stage may declare a `[steps.check]` table (either a command verifier or a read-only agent reviewer subtree). **The orchestrator drives every check node outside any writer session** ([`D-DRL1`](#D-DRL1)). A fix is not another execution of the old node: the policy function appends a new repair node and, when needed, a new check node. Done and started nodes stay immutable under the [graph fog-of-war invariant](./tillr-graph-is-the-path.md#3-the-model).

### 3.1 Exit-code and outcome contract (Verdict vs. Infrastructure)

Borrowing Gas City's exit `0` / `75` / `78` / nonzero separation, while keeping [graph `R1`](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules): verdicts create stated endings, infrastructure failures are uncounted exceptions, and neither a worker nor a checker gets a round-count budget.

| Checker outcome | Meaning | Counts as a review/fix round? | Orchestrator action |
| :--- | :--- | :--- | :--- |
| **Exit `0` (or agent verdict `pass`)** | Satisfied | n/a | Ends the check node `pass` and makes downstream graph nodes ready. |
| **Exit `75` (`EX_TEMPFAIL`), `tillr-gate` `stalled`, or a liveness timeout** | Infrastructure unreachable / blind read | **No** | Records an exception, not an ending. The same check node resumes with bounded exponential backoff (`10s`, `30s`, then `90s`), without re-running a writer. Repetition of the same exception records a tooling defect; no authored check retry maximum ends work. |
| **Exit `78` (`EX_CONFIG`) or unlaunchable script** | Environment misconfiguration (missing binary, non-executable) | **No** | Emits `loop.check.unlaunchable` and names the tooling/configuration mover. It never consumes a writer turn. |
| **Malformed/unreadable agent verdict or failed `sandbox_probe`** | Reader did not state a valid ending, or dirtied its read-only sandbox | **No** | Restores the sandbox where configured, then requires the probe to verify a clean sandbox before any reader resumes. The malformed reader node ends `missing-output`; after successful restoration and verification, the policy function creates a resume node for the same reader session with the missing-output diagnosis. A restoration failure or failed clean verification is the tooling outcome `sandbox-restore-failed`, not a reader finding: it names the tooling/configuration mover and creates no reader resume. Repeated identical endings create graph diagnosis/tooling work, not a worker finding ([`D-DRL5`](#D-DRL5)). |
| **Other nonzero (or agent verdict `not-done` / `findings`)** | Actionable "not yet" verdict | **Yes** | Ends the check `fail` with normalized findings. A novel ending adds repair nodes by actor; a repeated evidence key invokes graph repetition diagnosis. A supported suspended `land` call can deliver the diagnosis to the producer's warm session, but that delivery does not reopen the done check node. |
| **Hard failure (`failure_class = "hard"`)** | Unrecoverable policy/tool error (for example, path escape or unknown schema field) | **No** | Refuses the transformation or records the check node's closed tooling ending as applicable; the failure never becomes a worker finding. |

### 3.2 Convergence, repeat-key halts, and oscillation detection

`tillr`'s standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) forbids arbitrary worker attempt-count exhaustion (*"No attempt counts, retry budgets or 'exhausted' states"*), and owner ruling [`OQ-DR2`](./tillr-diff-review.md#decision-ledger) ([`tillr-diff-review.md` §5.4](./tillr-diff-review.md#54-when-the-reviewer-and-the-worker-disagree)) requires stopping for escalation on an identical repeated objection without a dismissal mechanism.

- **Identical repeat (same cause and normalized evidence key, [`D-DRL2`](#D-DRL2)):** For an actionable finding, the normalized evidence key is the wording-independent `finding_key`; the checked `input_digest` identifies which candidate was read but **does not participate in the repeat key**. Thus a new `finding_key` on an unchanged candidate is novel, while the same `finding_key` after a changed candidate is a repeat. Other endings use their normalized failure-specific evidence key. If an ending's cause and normalized evidence key equal an earlier ending in the item's chain, graph rule 19 adds a design-diagnosis node instead of another repair resume ([what stops repetition](./tillr-graph-is-the-path.md#7-what-stops-repetition)). The diagnosis may give a different instruction, name stronger machinery/a stronger seat, or file a tooling defect. The objection and writer response remain together. It does not route to the owner unless the diagnosing node writes an explicit owner question.
- **Non-identical oscillating edits ([`OQ-DRL1`](#OQ-DRL1), Option B):** Applying [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), loop specs carry **no** worker or checker round-count ceiling (`escalate_after_rounds`, `infra_retry_max`, and `malformed_retry_max` are migration debt, not desired policy). A `[steps.check]` table on `<stage-id>` expands to a graph node named `<stage-id>.check`, which depends on `<stage-id>`. Downstream pass edges then start from the check node. An edge that carries a file (`from_output`) still starts from `<stage-id>`, which produces the file, and gains `<stage-id>.check` in `requires_passed`; any other `requires_passed` entry naming `<stage-id>` names the check node instead. The named node lets `watch.oscillation_pairs` expose unusual alternation through the existing `WorkflowWatch` contract. Watch is a liveness signal and may file diagnosis/tooling work; it does not add an ending, cap, or route to the owner.

### 3.3 Repair-actor routing and read-only `sandbox_probe`

To extract `postgatereview.Decide` and `postgatereview.RunReaders` out of core Go without losing any `git-lean` behavior ([`D-DRL5`](#D-DRL5), [`D-DRL6`](#D-DRL6)):

- **Deterministic aggregation and repair-actor order:** Sibling read-only reader nodes inside a `check_group` run concurrently and reconverge at a join before routing; findings aggregate in template declaration order. Each finding may carry a `repair_actor` (defaulting to the checked stage's writer). When findings span actors, the policy function creates one joined repair node per actor in declared `repair_actor_order` (for example `["designer", "worker"]` in `git-lean`, preserving [`D-RJ4`](./tillr-review-rules.md#D-RJ4)). The reader nodes end and are never reopened.
- **Optional `sandbox_probe` hook:** A `check_group` or `[steps.check]` may declare a pack-supplied `sandbox_probe` command/hook run after each reader node. `git-lean` registers its worktree cleanliness/`HEAD` probe and restore hook; `chart` omits it. A taint result is a `probe -> restore -> verify-clean` transaction: only a successful verification makes a replacement reader session resumable. If restoration or verification fails, the driver records `sandbox-restore-failed` as a tooling outcome, preserves the tainted sandbox for diagnosis, and must not resume or start another reader against it. Core never inspects `.git` state directly.

### 3.4 Fail-closed scopes and post-settlement teardown

A template may group nodes inside a `scope` (`on_fail = "abort_scope"`): only `pass` and `skipped` leave downstream nodes ready; any stated ending that the table cannot continue from removes remaining in-fog scope nodes and preserves the ending's metadata. Started siblings finish. Optional `role = "teardown"` nodes are appended *after* settlement only when the graph's final facts select them; they inspect the outcome (for example, clean workspace on pass, preserve artifacts on failure) and never re-grade the item.

### 3.5 Concrete specimens: `git-landing` vs. `chart`

The specimens below use strict TOML per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5). The current embedded charter is named `git-lean`; this is the concrete form of the earlier `git-landing` domain language.

**In the `git-lean` domain pack (`loops/post-gate-review.toml`):**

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
sandbox_probe = "git-lean:worktree-clean"
on_findings = "return_to_writer"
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
on_findings = "return_to_writer"
```

Both expand through the same core graph compiler and check driver; core never inspects Git state to drive either loop. The exact names, asset paths, and actors remain domain-policy data.

---

## 4. Completeness and Operational Invariants

- **Degenerate inputs:** Zero `steps`, duplicate step IDs, `extends` cycles, `check` combined with `gate` on the same step, `check_timeout <= 0s`, or any attempt/round budget such as `infra_retry_max`, `malformed_retry_max`, or `escalate_after_rounds` fail static compilation before any run starts. Empty `children` on a `check_group` is a compilation error. The checked-in 2026-12-15 implementation still accepts the two legacy retry fields; removing them is migration work, not permission to author new budgets.
- **Defaults (with units):** `check_timeout = "5m"` is a liveness timeout, not a verdict deadline; exception backoff is `"10s"`, `"30s"`, then repeats `"90s"`; `description_file_inline_limit_bytes = 4096`. The timeout says when to interrupt and resume a stuck command. It never marks the work failed.
- **Trigger:** Compilation runs once at `tillr drain loop --check` / startup and on pass-boundary policy reload. Expansion writes check nodes into the item's fog; the policy function makes them ready when their checked node closes. No file, commit, or policy digest is a trigger by itself ([graph R2](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules)).
- **Concurrency & ordering:** Sibling read-only reader nodes inside a `check_group` execute concurrently and reconverge at a join before routing; findings aggregate in deterministic template declaration order so a repair node sees every relevant finding in one pass.
- **One writer & event namespace:** Only the graph transition writer records node claims/endings and emits `loop.check.*` events (disjoint from `tools/tillr/loops`'s `loop.cycle.*`, `loop.evidence.*`, and `loop.brief.*` events); checker scripts and read-only agent readers never mutate store state.
- **Existing state:** Existing `config/tillr/workflows/*.json` files remain valid and load through the same compiled representation. The migration removes live dependency on `tools/tillr-drain/internal/postgatereview/` without changing the store schema. The generic check driver must not own Git behavior; the registered `git-lean:worktree-clean` hook does.
- **Forbidden behavior:** Core must never execute check commands via `sh -c` with interpolated `{{var}}` strings (always direct `argv` exec); a check path escaping the repository or pack root (`../` traversal or outside symlink) is refused as `hard_fail` ([`D-DRL3`](#D-DRL3)).
- **What done looks like:** `tillr drain workflow show <path to post-gate-review.toml>` ([`D-DRL9`](#D-DRL9)) prints the expanded graph and resolved `description_file` paths; `tools/tillr-drain` executes both the `git-lean` post-gate review and a non-Git `chart` `[steps.check]` loop using zero Git-specific branches in the generic check driver. A repeated ending is handled by graph diagnosis, not by a count or an owner stop.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-DRL1"></a>[`OQ-DRL1`](#OQ-DRL1) | **Settled under [Operating rulings Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) by standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6) (2026-11-17: *"No attempt counts, retry budgets or 'exhausted' states."* - Option B, owner may overturn):** Forbid worker and checker round-count ceilings in loop specs; repeated endings create graph diagnosis, while non-identical oscillation is observed through `workflow.watch.oscillation_pairs` / `cycle_anchor` without changing a node's ending. **Rejected:** `escalate_after_rounds`, `infra_retry_max`, and `malformed_retry_max` (Option A), which introduce attempt counts forbidden by [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6). | 2026-12-06; reconciled 2026-12-22 | [§3.2](#32-convergence-repeat-key-halts-and-oscillation-detection) | policy partly built; legacy retry knobs remain to remove |
| <a id="D-DRL1"></a>`D-DRL1` | **Designer's decision (owner may overturn):** All `[check]` graph expansion and check execution happens outside writer sessions; each reviewer or checker is a separate node. **Rejected:** in-session self-checking prompts where the worker grades its own output. | 2026-12-06; reconciled 2026-12-22 | [§3](#3-orchestrator-driven-check-review-fix-subtrees) | partly: generic engine built, post-gate migration outstanding |
| <a id="D-DRL2"></a>`D-DRL2` | **Designer's decision (owner may overturn):** An ending whose cause and normalized evidence key equals an earlier ending in its chain adds a design-diagnosis node instead of another repair resume. For actionable findings, that evidence key is the wording-independent `finding_key`; `input_digest` is candidate provenance and is not part of the key. Therefore a new finding on the same candidate is novel, while the same finding on a changed candidate repeats. This honors graph R1 and [Operating ruling 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner). The owner is reached only by an explicit question in the diagnosis. **Rejected:** counts, an `owner-stop` default, raw-digest-only comparison, or a dismissal override. | 2026-12-06; amended 2026-12-22 | [§3.2](#32-convergence-repeat-key-halts-and-oscillation-detection) | partially built with older `owner-stop` semantics; migration outstanding |
| <a id="D-DRL3"></a>`D-DRL3` | **Designer's decision (owner may overturn):** Check commands execute via direct `argv` only (never `sh -c` interpolation) and refuse paths escaping pack or repository roots as `hard_fail`. Compile-time reads from a `Layer.FS` refuse every symlink. **Rejected:** shell-interpolated command strings, silent fallback on missing `description_file`, or reading a `Layer.FS` without a symlink check. | 2026-12-06; amended 2026-12-24 | [§2](#2-workflow-composition-extends-vars-condition-description_file), [§4](#4-completeness-and-operational-invariants) | partly: the check engine runs direct `argv` and refuses escaping paths; compile-time refusal is not built |
| <a id="D-DRL4"></a>`D-DRL4` | **Designer's decision (owner may overturn):** Place the workflow/loop compiler in `tools/tillr/workflow` (keeping `tools/tillr/loops` dedicated to `tillr-audit`) with a format-agnostic compiled IR that loads existing `config/tillr/workflows/*.json` alongside strict TOML authored loop files ([`D-DDP5`](./declarative-domain-policy.md#D-DDP5)). **Rejected:** overloading `tools/tillr/loops` or breaking read compatibility with tracked JSON workflows. | 2026-12-06 | [§2](#2-workflow-composition-extends-vars-condition-description_file) | partly: decoders, IR, and drain use are built; TOML composition passes and CLI/item/watch completion remain |
| <a id="D-DRL5"></a>`D-DRL5` | **Designer's decision (owner may overturn):** Keep read-only sandbox verification (`sandbox_probe`) as an optional pack-supplied hook. A tainted sandbox is restored and then verified clean before a reader resumes. If restoration or verification fails, the driver records the tooling outcome `sandbox-restore-failed`, preserves the sandbox for diagnosis, and creates no resume node. A malformed reader on a verified-clean sandbox ends `missing-output`, and graph policy adds a resume node for that session with the diagnosis; a repeated identical ending creates tooling work rather than consuming an arbitrary retry budget or becoming a writer finding. **Rejected:** hardcoding Git worktree probing in core, `malformed_retry_max`, resuming into an unverified sandbox, or treating malformed reader output or restoration failure as an actionable candidate defect. | 2026-12-06; amended 2026-12-22 | [§3.1](#31-exit-code-and-outcome-contract-verdict-vs-infrastructure), [§3.3](#33-repair-actor-routing-and-read-only-sandbox_probe) | engine supports the probe but still carries legacy retry/hold semantics |
| <a id="D-DRL6"></a>`D-DRL6` | **Designer's decision (owner may overturn):** Support declared `repair_actor_order` on `check_group` so mixed findings create one joined repair node per actor in deterministic order (staging `designer` before `worker` for `git-lean`, preserving [`D-RJ4`](./tillr-review-rules.md#D-RJ4)). **Rejected:** hardcoding `designer`-first routing in core or sending separate unjoined turns per reader to the same writer. | 2026-12-06; reconciled 2026-12-22 | [§3.3](#33-repair-actor-routing-and-read-only-sandbox_probe) | generic batching built; live post-gate migration outstanding |
| <a id="D-DRL7"></a>`D-DRL7` | **Designer's decision (owner may overturn):** The drain runs a TOML item workflow by converting the compiled form to its JSON shape and decoding that with `DecodeWorkflow`. A compiled field the drain cannot carry is refused by name. **Rejected:** refusing all TOML in the drain, which would let an item name a workflow that can never run; a second set of drain validation rules for TOML; and dropping unsupported fields. | 2026-12-25 | [§2](#2-workflow-composition-extends-vars-condition-description_file) | no |
| <a id="D-DRL8"></a>`D-DRL8` | **Designer's decision (owner may overturn):** One directory holding both `<ref>.json` and `<ref>.toml` is an error, because either choice would silently ignore a file someone wrote. Order between directories is unchanged. **Rejected:** preferring one extension. | 2026-12-25 | [§2](#2-workflow-composition-extends-vars-condition-description_file) | no |
| <a id="D-DRL9"></a>`D-DRL9` | **Designer's decision (owner may overturn):** The command is `tillr drain workflow show <name@vN or path> [--json]`, beside the existing `tillr drain workflow check`. `tools/tillr-cli` only forwards nouns to their binaries, so this needs no change there. **Rejected:** a new `workflow` noun, which would need its own binary and would split `show` from `check`. | 2026-12-25 | [§4](#4-completeness-and-operational-invariants) | no |
