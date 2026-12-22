---
title: "Declarative review and iteration loops - implementation plan"
author: "Agent"
date: 2026-12-07
updated: 2026-12-22
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - declarative-review-loops.md
  - declarative-domain-policy.md
  - ../reference/statemap.md
  - tillr-graph-is-the-path.md
tags: [tillr, design, plan, workflows, review-loops, declarative-policy]
summary: "Reconciled 2026-12-22 with the item-graph design and partial tree build: the TOML/JSON compiler and generic check engine exist, while shared consumers, retry-budget retirement, live post-gate migration, and non-Git proof remain. Six implementation slices retain the original order."
---

# Declarative review and iteration loops - implementation plan

**Design:** [`declarative-review-loops.md`](./declarative-review-loops.md)
**Tree reconciled at:** 2026-12-22 on the item worktree's base tree `09df72f8a735d6c2a182ca35a8df80d669f928a9`

All decisions in [`declarative-review-loops.md`](./declarative-review-loops.md#decision-ledger) ([`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) settled under standing owner ruling [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), and designer's decisions `D-DRL1`–`D-DRL6`) are settled and open to owner overturn. Tasks `drl-1` through `drl-6` wait on zero open questions and remain the build sequence. Their 2026-12-22 status is recorded below so later work does not rebuild the compiler or engine twice.

## Ground truth on HEAD

- **The compiler and generic engine exist:** on 2026-12-22, `tools/tillr/workflow` holds strict TOML/JSON compilation and IR types; `tools/tillr-drain/internal/checkloop` runs checks, records `loop.check.*` events, and has a generated `check-round.sm` router. This is evidence from the paths and symbols in this tree, not a claim that the complete design is built.
- **`go-toml/v2` is already a direct dependency of `tools/tillr`:** [`tools/tillr/go.mod`](../../tools/tillr/go.mod) already requires `github.com/pelletier/go-toml/v2 v2.2.3`, so strict TOML decoding (`DisallowUnknownFields()`) per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5) adds zero new external Go dependencies.
- **Core `statemap` drain migrations are in place:** `tools/tillr-drain/internal/alertrouting/alert-triage.sm`, `tools/tillr-drain/internal/candland/candidate-landing.sm`, `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm`, `tools/tillr-drain/internal/lanelease/lane-lease.sm`, `tools/tillr/heavy/heavy-proof.sm`, `tools/tillr/watch/watch-episode.sm`, and `tools/tillr-roll/roll/roll-lifecycle.sm` are checked in.
- **The embedded loop is a specimen, not the live route:** `tools/tillr/domainpolicy/builtin/default/loops/post-gate-review.toml` exists, but [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) still calls `postgatereview.Classify`, `RunReaders`, and `Decide`. The live migration and old package retirement remain.
- **Existing workflow loading and linting surfaces:** eight JSON workflows live under [`config/tillr/workflows/`](../../config/tillr/workflows/), resolved by `ResolveWorkflowFile` in [`tools/tillr-item/item/workflow.go`](../../tools/tillr-item/item/workflow.go), validated by [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go) (`WorkflowWatch`, `WorkflowPrecondition`), and linted by [`tools/tillr/watch/lint_workflow.go`](../../tools/tillr/watch/lint_workflow.go).
- **CLI and event-contract surfaces:** `tools/tillr/eventcontract/contract.json` already registers `loop.check.*`; `tillr-drain workflow` currently supports `check <path>`, not the designed `show <name>` face. The remaining CLI work is `show`, not a second compiler.

## Map and traps

- **Drain architecture rules (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new non-test `.go` files to `tools/tillr-drain/drain/` (place new engine code under `tools/tillr-drain/internal/checkloop/` with a valid `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`), keep `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, and stay under the `struct Loop` field (`maxLoopFields`) and mutex (`maxLoopMutexes`) ceilings. Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` on every drain commit.
- **Keep `tools/tillr/workflow` distinct from `tools/tillr/loops` (`D-DRL4`):** `tools/tillr/loops` owns `composable-audit-loops` (`tillr-audit`) and `loop.cycle.*` / `loop.evidence.*` / `loop.brief.*` events. The new compiler lives in `tools/tillr/workflow`, and check-loop events live in the disjoint `loop.check.*` namespace registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json).
- **No worker or checker round-count ceilings ([`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) / [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6)):** Static compilation must reject `escalate_after_rounds`, `infra_retry_max`, `malformed_retry_max`, or any attempt-count knob. Infrastructure exceptions resume the same node with backoff; repeated exceptions create tooling work. The current engine's retry fields are legacy implementation debt. Non-identical review-fix oscillations may be observed through `watch.oscillation_pairs` (`a != b`) and `watch.cycle_anchor`, but watch supplies no ending or cap.
- **Direct `argv` only and path-escape refusal (`D-DRL3`):** Never execute check commands through `sh -c` with interpolated `{{var}}` values. Reject `description_file` or check command paths escaping the pack or repository root (`../` traversal or outside symlink) as compile errors or `hard_fail`.
- **Zero Git-specific branches in core:** `tools/tillr/workflow` and `tools/tillr-drain/internal/checkloop` must never inspect `.git` state or branch on pack name; `git-lean`'s worktree cleanliness/`HEAD` probe and restore hook registers through the generic `sandbox_probe` hook (`D-DRL5`).
- **Formatting and pack mirror sync:** Every commit touching `tools/tillr*` must run `just format` (after staging new files) and `just pack-sync` so `yolo-packs/tillr/` stays synchronized in the same commit.

## Tasks

### Task drl-1: Build `tools/tillr/workflow` TOML and JSON workflow compiler and IR

Create the pure workflow compiler package `tools/tillr/workflow` supporting strict TOML (`github.com/pelletier/go-toml/v2` with `DisallowUnknownFields()`) and format-agnostic IR loading for existing `config/tillr/workflows/*.json` files ([§2](./declarative-review-loops.md#2-workflow-composition-extends-vars-condition-description_file), [§3](./declarative-review-loops.md#3-orchestrator-driven-check-review-fix-subtrees), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants), [`D-DRL3`](./declarative-review-loops.md#D-DRL3), [`D-DRL4`](./declarative-review-loops.md#D-DRL4), [`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1)). Run `just format` and `just pack-sync`.

- **Build status (2026-12-22):** complete for compiler/IR; a follow-up removes legacy retry fields
- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./workflow/...`
- **Criteria:**
  - **c1:** `tools/tillr/workflow` compiles strict TOML loop specs and existing JSON workflow specs into one format-agnostic compiled IR while preserving `precondition`, `watch` (`cycle_anchor`, `oscillation_pairs`), `inputs`/`outputs`, `write_scope`, `max_parallel`, and `exit`.
  - **c2:** Inheritance (`extends` left-to-right, whole-step in-place replacement, full cycle-path error, monotonic `checkpoint = true`), typed `[vars.<name>]` (`default`, `required`, regexp `pattern`, `{{var}}` substitution into `title`/`description`/`argv`/numeric policy values, unresolved `{{var}}` error), compile-time `condition` pruning (with disconnected-exit check), and layer-shadowed `description_file` (`../assets/<path>.md`, fast fail on missing, path-escape refusal, `4096`-byte inline limit rendering a verified file-read pointer) are implemented and covered by table-driven tests.
  - **c3:** `[steps.check]` expands to a `<stage-id>.check` node, `check_group` validates non-empty `children` and `repair_actor_order`, `scope` (`on_fail = "abort_scope"`) and `role = "teardown"` compile cleanly, liveness/prompt defaults (`check_timeout = "5m"`, exception backoff `10s`/`30s`/`90s`, `description_file_inline_limit_bytes = 4096`) apply, and degenerate inputs (zero `steps`, duplicate step IDs, `check` + `gate` on one step, `check_timeout <= 0s`, or any `infra_retry_max`/`malformed_retry_max`/`escalate_after_rounds` knob) fail compilation with clear diagnostics.

### Task drl-2: Wire `tools/tillr/workflow` IR into drain validation, `tillr-item`, `tillr-watch`, and `tillr workflow show`

Connect the compiled IR from `tools/tillr/workflow` into [`tools/tillr-drain/workflow/workflow.go`](../../tools/tillr-drain/workflow/workflow.go), `ResolveWorkflowFile` in [`tools/tillr-item/item/workflow.go`](../../tools/tillr-item/item/workflow.go), and [`tools/tillr/watch/lint_workflow.go`](../../tools/tillr/watch/lint_workflow.go), and expose `tillr workflow show <name> [--json]` via [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) ([§2](./declarative-review-loops.md#2-workflow-composition-extends-vars-condition-description_file), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants), [`D-DRL4`](./declarative-review-loops.md#D-DRL4)). Run `just format` and `just pack-sync`.

- **Build status (2026-12-22):** partial; drain/workflow consumes the IR and startup validates declarations, while `ResolveWorkflowFile`, watch's full compiled refs, and `workflow show` are incomplete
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

- **Build status (2026-12-22):** core engine and events are built; current retry/owner-stop mappings must be migrated to graph exceptions and design diagnosis
- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./eventcontract/... ./event/... && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./internal/checkloop/...`
- **Criteria:**
  - **c1:** `tools/tillr/eventcontract/contract.json` registers `loop.check.*` events (including `loop.check.unlaunchable`) disjoint from `tools/tillr/loops`'s `loop.cycle.*`, `loop.evidence.*`, and `loop.brief.*` events, and `tools/tillr-drain/internal/checkloop` passes `TestArchitecture` with zero Git imports or `.git` inspection.
  - **c2:** The check driver enforces the `0`/`75`/`78`/nonzero/malformed/`hard_fail` contract as graph endings versus exceptions: exit `0` or agent `pass` ends `pass`; exit `75`/`stalled`/timeout records an exception and resumes the same check node with backoff; exit `78` or an unlaunchable script emits `loop.check.unlaunchable` and names a tooling/configuration mover; malformed verdict or failed `sandbox_probe` attempts restoration, requires a successful clean verification before any reader resume, ends the malformed reader `missing-output`, and adds a resume node only after that verification; restoration or verification failure records tooling outcome `sandbox-restore-failed` and no resume. Repeated identical endings create tooling work. `mode = "exec"` runs direct `argv` only and refuses escaping paths as `hard_fail`.
  - **c3:** Repeat detection uses the same cause and normalized evidence key, with actionable findings keyed by `finding_key` and `input_digest` excluded, so a new finding on one candidate is novel and the same finding on a changed candidate repeats. Repeated cause/evidence endings add graph design diagnosis rather than `owner-stop`; `check_group` runs sibling read-only readers concurrently and joins findings in deterministic declaration order; `repair_actor_order` creates one joined repair node per actor; and `scope` (`on_fail = "abort_scope"`) plus post-settlement `role = "teardown"` nodes behave per [§3.4](./declarative-review-loops.md#34-fail-closed-scopes-and-post-settlement-teardown).

### Task drl-4: Wire `checkloop` into `tillr-drain` startup `--check`, stage settlement, and `statemap` transitions

Connect `tools/tillr/workflow` compilation to `tillr drain loop --check` / startup and pass-boundary policy reload, and wire `tools/tillr-drain/internal/checkloop/` into drain stage settlement so `[steps.check]` and `check_group` outcomes emit `loop.check.*` events through the single drain `statemap` transition writer ([§3](./declarative-review-loops.md#3-orchestrator-driven-check-review-fix-subtrees), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants), [`D-DRL1`](./declarative-review-loops.md#D-DRL1)). Obey `TestArchitecture` and run `just format` and `just pack-sync`.

- **Build status (2026-12-22):** startup/reload and workflow settlement are wired; outcome mapping still needs the graph reconciliation above
- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestCheckLoop'`
- **Criteria:**
  - **c1:** `tillr drain loop --check`, startup, and pass-boundary policy reload compile declared workflow/loop specs via `tools/tillr/workflow` and fail fast before launching any worker when a spec is invalid.
  - **c2:** When a stage with `[steps.check]` or `check_group` closes, the drain invokes `checkloop`, records node transitions and `loop.check.*` events exclusively through the graph transition writer, returns novel findings to a repair node (including warm/parked session delivery when active), resumes exceptions without a count, and routes repeated endings to design diagnosis with explicit tooling/configuration movers for hard infrastructure faults.
  - **c3:** `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) passes with no new domain `.go` files in `tools/tillr-drain/drain/` and no ceiling increases on `struct Loop`.

### Task drl-5: Migrate `git-lean` post-gate review loop to declarative TOML and retire hardcoded `postgatereview` orchestration

Express `git-lean`'s post-gate review loop (`diff-review`, `compliance`, `plan`, `audit`) as a declarative TOML loop file with layer-shadowed `description_file` rubrics, `repair_actor_order = ["designer", "worker"]`, `sandbox_probe = "git-lean:worktree-clean"`, and `watch.oscillation_pairs`, register the `git-lean:worktree-clean` sandbox probe/restore hook outside core `checkloop`, and route `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) through `checkloop` ([§1](./declarative-review-loops.md#1-what-leaves-tillr-drain-core), [§3.3](./declarative-review-loops.md#33-repair-actor-routing-and-read-only-sandbox_probe), [§3.5](./declarative-review-loops.md#35-concrete-specimens-git-landing-vs-chart), [`D-DRL5`](./declarative-review-loops.md#D-DRL5), [`D-DRL6`](./declarative-review-loops.md#D-DRL6)). Run `just format` and `just pack-sync`.

- **Build status (2026-12-22):** not migrated; only the embedded TOML specimen exists
- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestPostGateReview'`
- **Criteria:**
  - **c1:** `post-gate-review` is declared as a strict TOML loop file with `check_group`, `repair_actor_order = ["designer", "worker"]`, `sandbox_probe = "git-lean:worktree-clean"`, `watch.oscillation_pairs`, and `description_file` prompt rubrics, and the workflow show face prints its expanded graph and resolved paths. It carries no retry-count field.
  - **c2:** `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) executes via `checkloop` and the registered `git-lean:worktree-clean` probe hook, retiring hardcoded reader-retry and routing orchestration from [`tools/tillr-drain/internal/postgatereview/`](../../tools/tillr-drain/internal/postgatereview/) without changing store schema.
  - **c3:** Existing behavior is covered by updated tests for skips, concurrent readers, worktree taint restore plus verified clean resume, `sandbox-restore-failed` with no resume on restoration failure, `designer`-first staged batching, exception resumption, a new finding on the same candidate, the same finding on a changed candidate, and identical-repeat diagnosis. Legacy assertions for a retry count or default `owner-stop` are rewritten to the graph contract.

### Task drl-6: Add non-Git `chart` `[steps.check]` end-to-end fixture test and settle design docs to `BUILT`

Add an end-to-end fixture test proving `tools/tillr-drain` executes a non-Git `chart` `[steps.check]` loop with zero `.git` directory and zero Git-specific branches in core, verify `tillr workflow show post-gate-review`, and settle [`declarative-review-loops.md`](./declarative-review-loops.md) and `declarative-review-loops-plan.md` to `stage: BUILT` ([§3.5](./declarative-review-loops.md#35-concrete-specimens-git-landing-vs-chart), [§4](./declarative-review-loops.md#4-completeness-and-operational-invariants)). Run `just format` and `just pack-sync`.

- **Build status (2026-12-22):** not built
- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** drl-5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestChartCheckLoop' && uvx vantage-check docs/design/declarative-review-loops.md`
- **Criteria:**
  - **c1:** An end-to-end test runs a `chart` `artifact-review.toml` loop (`mode = "exec"` validator script + layer-shadowed `description_file`) in a temp directory containing no `.git` directory, exercising exit `0`, exit `75` same-node exception resumption, exit `78` configuration mover, actionable nonzero findings return, and repeat-key design diagnosis. A `sandbox_probe` fixture also proves that a reader resumes only after verified restoration and that `sandbox-restore-failed` creates no resume.
  - **c2:** Static check/test confirms `tools/tillr/workflow` and `tools/tillr-drain/internal/checkloop` contain zero Git-specific branches or pack-name checks.
  - **c3:** [`declarative-review-loops.md`](./declarative-review-loops.md) and its companion implementation plan are updated to `stage: BUILT` with ledger statuses updated, and `uvx vantage-check` passes with exit `0`.
