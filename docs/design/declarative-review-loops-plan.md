---
title: "Declarative review and iteration loops — implementation plan"
author: "Agent"
date: 2026-12-07
updated: 2026-12-07
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - declarative-review-loops.md
  - declarative-domain-policy.md
  - ../reference/statemap.md
  - tillr-graph-is-the-path.md
tags: [tillr, design, plan, workflows, review-loops, declarative-policy]
summary: "Surveyed at commit d5a7f2185731 (2026-12-07): tools/tillr/workflow and tools/tillr-drain/internal/checkloop do not exist yet, zero open questions block build, and six sequential single-commit tasks (drl-1 through drl-6) deliver the TOML/JSON workflow compiler, drain/watch/CLI IR integration, domain-agnostic [check] loop engine, drain pass and statemap wiring, git-landing post-gate review migration, and non-Git chart fixture verification."
---

# Declarative review and iteration loops — implementation plan

**Design:** [`declarative-review-loops.md`](./declarative-review-loops.md)
**Tree surveyed at:** `d5a7f2185731` (2026-12-07)

All decisions in [`declarative-review-loops.md`](./declarative-review-loops.md#decision-ledger) ([`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) settled under standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), and designer's decisions `D-DRL1`–`D-DRL6`) are settled and open to owner overturn. Tasks `drl-1` through `drl-6` wait on zero open questions and build sequentially.

## Ground truth on HEAD

- **`tools/tillr/workflow` and `tools/tillr-drain/internal/checkloop` do not exist on `d5a7f2185731`:** `ls tools/tillr/workflow` and `ls tools/tillr-drain/internal/checkloop` both fail with `No such file or directory` on 2026-12-07.
- **`go-toml/v2` is already a direct dependency of `tools/tillr`:** [`tools/tillr/go.mod`](../../tools/tillr/go.mod) already requires `github.com/pelletier/go-toml/v2 v2.2.3`, so strict TOML decoding (`DisallowUnknownFields()`) per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5) adds zero new external Go dependencies.
- **Core `statemap` drain migrations are in place:** `tools/tillr-drain/internal/alertrouting/alert-triage.sm`, `tools/tillr-drain/internal/candland/candidate-landing.sm`, `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm`, `tools/tillr-drain/internal/lanelease/lane-lease.sm`, `tools/tillr/heavy/heavy-proof.sm`, `tools/tillr/watch/watch-episode.sm`, and `tools/tillr-roll/roll/roll-lifecycle.sm` are checked in.
- **Hardcoded Git post-gate review surfaces to extract:** [`tools/tillr-drain/internal/postgatereview/`](../../tools/tillr-drain/internal/postgatereview/) (`Classify`, `NeedsReaders`, `RunReaders`, `MaxAttempts`, `Decide`), [`tools/tillr-drain/internal/diffreview/`](../../tools/tillr-drain/internal/diffreview/), [`tools/tillr-drain/internal/reviewcheck/`](../../tools/tillr-drain/internal/reviewcheck/), and `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), covered by [`tools/tillr-drain/drain/post_gate_review_routing_test.go`](../../tools/tillr-drain/drain/post_gate_review_routing_test.go) and [`tools/tillr-drain/drain/post_gate_review_lease_test.go`](../../tools/tillr-drain/drain/post_gate_review_lease_test.go).
- **Existing workflow loading and linting surfaces:** eight JSON workflows live under [`config/tillr/workflows/`](../../config/tillr/workflows/), resolved by `ResolveWorkflowFile` in [`tools/tillr-item/item/workflow.go`](../../tools/tillr-item/item/workflow.go), validated by [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go) (`WorkflowWatch`, `WorkflowPrecondition`), and linted by [`tools/tillr/watch/lint_workflow.go`](../../tools/tillr/watch/lint_workflow.go).
- **CLI and event-contract surfaces:** [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) hosts built-in nouns (`notify`, `doctor`, `operator`) alongside sibling binary dispatch, and [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) registers all emitted event kinds (`loop.cycle.*` is owned by [`tools/tillr/loops/`](../../tools/tillr/loops/)).

## Map and traps

- **Drain architecture rules (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new non-test `.go` files to `tools/tillr-drain/drain/` (place new engine code under `tools/tillr-drain/internal/checkloop/` with a valid `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`), keep `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and stay under the `struct Loop` field (`maxLoopFields`) and mutex (`maxLoopMutexes`) ceilings. Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` on every drain commit.
- **Keep `tools/tillr/workflow` distinct from `tools/tillr/loops` (`D-DRL4`):** `tools/tillr/loops` owns `composable-audit-loops` (`tillr-audit`) and `loop.cycle.*` / `loop.evidence.*` / `loop.brief.*` events. The new compiler lives in `tools/tillr/workflow`, and check-loop events live in the disjoint `loop.check.*` namespace registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json).
- **No worker round-count ceilings ([`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) / [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6)):** Static compilation must reject `escalate_after_rounds` or any worker attempt-count knob. Non-identical review-fix oscillations are expressed through `watch.oscillation_pairs` (`a != b`) and `watch.cycle_anchor` referencing the expanded `<stage-id>.check` node.
- **Direct `argv` only and path-escape refusal (`D-DRL3`):** Never execute check commands through `sh -c` with interpolated `{{var}}` values. Reject `description_file` or check command paths escaping the pack or repository root (`../` traversal or outside symlink) as compile errors or `hard_fail`.
- **Zero Git-specific branches in core:** `tools/tillr/workflow` and `tools/tillr-drain/internal/checkloop` must never inspect `.git` state or branch on pack name; `git-landing`'s worktree cleanliness/`HEAD` probe and restore hook registers through the generic `sandbox_probe` hook (`D-DRL5`).
- **Formatting and pack mirror sync:** Every commit touching `tools/tillr*` must run `just format` (after staging new files) and `just pack-sync` so `yolo-packs/tillr/` stays synchronized in the same commit.

## Tasks

### Task drl-1: Build `tools/tillr/workflow` TOML and JSON workflow compiler and IR

Create the pure workflow compiler package `tools/tillr/workflow` supporting strict TOML (`github.com/pelletier/go-toml/v2` with `DisallowUnknownFields()`) and format-agnostic IR loading for existing `config/tillr/workflows/*.json` files ([§2](./declarative-review-loops.md#2-workflow-composition-extends-vars-condition-description_file), [§3](./declarative-review-loops.md#3-orchestrator-driven-check-review-fix-subtrees), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants), [`D-DRL3`](./declarative-review-loops.md#D-DRL3), [`D-DRL4`](./declarative-review-loops.md#D-DRL4), [`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./workflow/...`
- **Criteria:**
  - **c1:** `tools/tillr/workflow` compiles strict TOML loop specs and existing JSON workflow specs into one format-agnostic compiled IR while preserving `precondition`, `watch` (`cycle_anchor`, `oscillation_pairs`), `inputs`/`outputs`, `write_scope`, `max_parallel`, and `exit`.
  - **c2:** Inheritance (`extends` left-to-right, whole-step in-place replacement, full cycle-path error, monotonic `checkpoint = true`), typed `[vars.<name>]` (`default`, `required`, regexp `pattern`, `{{var}}` substitution into `title`/`description`/`argv`/numeric knobs, unresolved `{{var}}` error), compile-time `condition` pruning (with disconnected-exit check), and layer-shadowed `description_file` (`../assets/<path>.md`, fast fail on missing, path-escape refusal, `4096`-byte inline limit rendering a verified file-read pointer) are implemented and covered by table-driven tests.
  - **c3:** `[steps.check]` expands to a `<stage-id>.check` node in the compiled DAG, `check_group` validates non-empty `children` and `repair_actor_order`, `scope` (`on_fail = "abort_scope"`) and `role = "teardown"` compile cleanly, defaults (`check_timeout = "5m"`, `infra_retry_max = 3`, `infra_backoff = ["10s", "30s", "90s"]`, `malformed_retry_max = 1`, `description_file_inline_limit_bytes = 4096`) apply, and degenerate inputs (zero `steps`, duplicate step IDs, `check` + `gate` on one step, `check_timeout <= 0s`, `malformed_retry_max < 0`, or `escalate_after_rounds`) fail compilation with clear diagnostics.

### Task drl-2: Wire `tools/tillr/workflow` IR into drain validation, `tillr-item`, `tillr-watch`, and `tillr workflow show`

Connect the compiled IR from `tools/tillr/workflow` into [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go), `ResolveWorkflowFile` in [`tools/tillr-item/item/workflow.go`](../../tools/tillr-item/item/workflow.go), and [`tools/tillr/watch/lint_workflow.go`](../../tools/tillr/watch/lint_workflow.go), and expose `tillr workflow show <name> [--json]` via [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) ([§2](./declarative-review-loops.md#2-workflow-composition-extends-vars-condition-description_file), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants), [`D-DRL4`](./declarative-review-loops.md#D-DRL4)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./workflow/... ./watch -run 'TestLintWorkflow' && go -C tools/tillr-item test -timeout 60s ./item -run 'TestResolveWorkflow' && go -C tools/tillr-drain test -timeout 60s ./workflow/... && go -C tools/tillr-cli test -timeout 60s . -run 'TestWorkflow'`
- **Criteria:**
  - **c1:** All eight tracked files under [`config/tillr/workflows/`](../../config/tillr/workflows/) load, validate, and lint cleanly through the shared `tools/tillr/workflow` IR with zero behavioral regressions, and `ResolveWorkflowFile` resolves `.toml` and `.json` workflow definitions cleanly.
  - **c2:** `ValidateWorkflowWatchRefs` and [`tools/tillr/watch/lint_workflow.go`](../../tools/tillr/watch/lint_workflow.go) validate `watch.oscillation_pairs` and `watch.cycle_anchor` against expanded `<stage-id>.check` nodes.
  - **c3:** `tillr workflow show <name> [--json]` prints the compiled DAG, resolved `description_file` paths, defaults, and watch rules, verified by CLI unit tests.

### Task drl-3: Build domain-agnostic orchestrator `[check]` loop engine and `loop.check.*` event contract

Create `tools/tillr-drain/internal/checkloop/` (with a valid `// tillr-arch:` header in `doc.go`) implementing the orchestrator-driven `[check]` and `check_group` execution engine and register the disjoint `loop.check.*` event namespace in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) ([§3](./declarative-review-loops.md#3-orchestrator-driven-check-review-fix-subtrees), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants), [`D-DRL1`](./declarative-review-loops.md#D-DRL1)–[`D-DRL6`](./declarative-review-loops.md#D-DRL6)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./eventcontract/... ./event/... && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./internal/checkloop/...`
- **Criteria:**
  - **c1:** `tools/tillr/eventcontract/contract.json` registers `loop.check.*` events (including `loop.check.unlaunchable`) disjoint from `tools/tillr/loops`'s `loop.cycle.*`, `loop.evidence.*`, and `loop.brief.*` events, and `tools/tillr-drain/internal/checkloop` passes `TestArchitecture` with zero Git imports or `.git` inspection.
  - **c2:** The check driver enforces the `0`/`75`/`78`/nonzero/malformed/`hard_fail` outcome contract: exit `0` or agent `pass` closes `pass`; exit `75`/`stalled`/timeout retries only the check up to `infra_retry_max` with `infra_backoff` before `infra-stalled`; exit `78` or unlaunchable script emits `loop.check.unlaunchable` and returns `config-hold`; malformed verdict or failed `sandbox_probe` restores via the optional probe hook and retries fresh up to `malformed_retry_max` before `judge-unreadable`; `mode = "exec"` runs direct `argv` only and refuses escaping paths as `hard_fail`.
  - **c3:** Convergence witness checks halt immediately to `repeated-finding` / `owner-stop` on unchanged `(stage_id, input_digest)` or repeated wording-independent `finding_key`; `check_group` runs sibling read-only readers concurrently and joins findings in deterministic stage-declaration order; `repair_actor_order` routes one joined turn per actor in declared order; and `scope` (`on_fail = "abort_scope"`) plus post-settlement `role = "teardown"` stages behave per [§3.4](./declarative-review-loops.md#34-fail-closed-scopes-and-post-settlement-teardown).

### Task drl-4: Wire `checkloop` into `tillr-drain` startup `--check`, stage settlement, and `statemap` transitions

Connect `tools/tillr/workflow` compilation to `tillr drain loop --check` / startup and pass-boundary policy reload, and wire `tools/tillr-drain/internal/checkloop/` into drain stage settlement so `[steps.check]` and `check_group` outcomes emit `loop.check.*` events through the single drain `statemap` transition writer ([§3](./declarative-review-loops.md#3-orchestrator-driven-check-review-fix-subtrees), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants), [`D-DRL1`](./declarative-review-loops.md#D-DRL1)). Obey `TestArchitecture` and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestCheckLoop'`
- **Criteria:**
  - **c1:** `tillr drain loop --check`, startup, and pass-boundary policy reload compile declared workflow/loop specs via `tools/tillr/workflow` and fail fast before launching any worker when a spec is invalid.
  - **c2:** When a stage with `[steps.check]` or `check_group` closes, the drain invokes `checkloop`, records round transitions and `loop.check.*` events exclusively through the single `statemap` transition writer, returns novel findings to the writer (including warm/parked session delivery when active), and maps `infra-stalled`, `config-hold`, `judge-unreadable`, `repeated-finding`, and `hard_fail` outcomes cleanly into drain holds/escalations.
  - **c3:** `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) passes with no new domain `.go` files in `tools/tillr-drain/drain/` and no ceiling increases on `struct Loop`.

### Task drl-5: Migrate `git-landing` post-gate review loop to declarative TOML and retire hardcoded `postgatereview` orchestration

Express `git-landing`'s post-gate review loop (`diff-review`, `compliance`, `plan`, `audit`) as a declarative TOML loop file with layer-shadowed `description_file` rubrics, `repair_actor_order = ["designer", "worker"]`, `sandbox_probe = "git-landing:worktree-clean"`, and `watch.oscillation_pairs`, register the `git-landing:worktree-clean` sandbox probe/restore hook outside core `checkloop`, and route `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) through `checkloop` ([§1](./declarative-review-loops.md#1-what-leaves-tillr-drain-core), [§3.3](./declarative-review-loops.md#33-repair-actor-routing-and-read-only-sandbox_probe), [§3.5](./declarative-review-loops.md#35-concrete-specimens-git-landing-vs-chart), [`D-DRL5`](./declarative-review-loops.md#D-DRL5), [`D-DRL6`](./declarative-review-loops.md#D-DRL6)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestPostGateReview'`
- **Criteria:**
  - **c1:** `post-gate-review` is declared as a strict TOML loop file with `check_group`, `repair_actor_order = ["designer", "worker"]`, `sandbox_probe = "git-landing:worktree-clean"`, `malformed_retry_max = 1`, `watch.oscillation_pairs`, and `description_file` prompt rubrics, and `tillr workflow show post-gate-review` prints its compiled DAG and resolved `description_file` paths.
  - **c2:** `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) executes via `checkloop` and the registered `git-landing:worktree-clean` probe hook, retiring hardcoded reader-retry and routing orchestration from [`tools/tillr-drain/internal/postgatereview/`](../../tools/tillr-drain/internal/postgatereview/) without changing store schema.
  - **c3:** Every existing test in [`tools/tillr-drain/drain/post_gate_review_routing_test.go`](../../tools/tillr-drain/drain/post_gate_review_routing_test.go) and [`tools/tillr-drain/drain/post_gate_review_lease_test.go`](../../tools/tillr-drain/drain/post_gate_review_lease_test.go) passes unchanged (covering skips, concurrent readers, worktree taint restore + single retry, `designer`-first staged batching and repeat-key accounting, and identical-repeat `owner-stop`).

### Task drl-6: Add non-Git `chart` `[steps.check]` end-to-end fixture test and settle design docs to `BUILT`

Add an end-to-end fixture test proving `tools/tillr-drain` executes a non-Git `chart` `[steps.check]` loop with zero `.git` directory and zero Git-specific branches in core, verify `tillr workflow show post-gate-review`, and settle [`declarative-review-loops.md`](./declarative-review-loops.md) and `declarative-review-loops-plan.md` to `stage: BUILT` ([§3.5](./declarative-review-loops.md#35-concrete-specimens-git-landing-vs-chart), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestChartCheckLoop' && uvx vantage-check docs/design/declarative-review-loops.md`
- **Criteria:**
  - **c1:** An end-to-end test runs a `chart` `artifact-review.toml` loop (`mode = "exec"` validator script + layer-shadowed `description_file`) in a temp directory containing no `.git` directory, exercising exit `0`, exit `75` retry/backoff, exit `78` `config-hold`, actionable nonzero findings return, and repeat-key halt.
  - **c2:** Static check/test confirms `tools/tillr/workflow` and `tools/tillr-drain/internal/checkloop` contain zero Git-specific branches or pack-name checks.
  - **c3:** [`declarative-review-loops.md`](./declarative-review-loops.md) and its companion implementation plan are updated to `stage: BUILT` with ledger statuses updated, and `uvx vantage-check` passes with exit `0`.
