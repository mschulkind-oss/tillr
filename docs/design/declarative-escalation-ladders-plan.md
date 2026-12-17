---
title: "Declarative escalation ladders and retry/exhaustion policy — implementation plan"
author: "Agent"
date: 2026-12-08
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - declarative-escalation-ladders.md
  - declarative-domain-policy.md
  - declarative-review-loops.md
  - ../reference/statemap.md
  - escalation-ladder.md
tags: [tillr, design, plan, escalation, holdrules, retry, statemap, declarative-policy, chart]
summary: "Surveyed at commit 1124b867c124 (2026-12-08): tools/statemap, tools/tillr/domainpolicy, tools/tillr/workflow, and tools/tillr-drain/internal/domainpolicy are present on HEAD, while tools/tillr/escalation and tillr escalation check do not exist yet and tools/tillr-drain/holdrules/holdrules.go still hardcodes Git-specific holds. Five sequential tasks (del-1 through del-5) deliver the strict-TOML escalation compiler and .sm/7-kind anti-prose-mover validator, generic ladder router and [retry] evaluator with statemap CAS transitions, Git-landing hold extraction into builtin/default/escalation/default.toml, tillr escalation check and drain pass-boundary wiring, and non-Git chart fixture verification."
vantage:
  status-chip: true
---

# Declarative escalation ladders and retry/exhaustion policy — implementation plan

**Design:** [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md)
**Tree surveyed at:** `1124b867c124` (2026-12-08)

All five designer decisions ([`D-DEL1`](./declarative-escalation-ladders.md#D-DEL1)–[`D-DEL5`](./declarative-escalation-ladders.md#D-DEL5)) are settled and zero open questions remain. Tasks `del-1` through `del-5` execute sequentially.

## Ground truth on HEAD

- **Prerequisite umbrella and state-machine packages exist on `1124b867c124`:** [`tools/statemap/`](../../tools/statemap/), [`tools/tillr/domainpolicy/`](../../tools/tillr/domainpolicy/) (strict-TOML `EffectivePolicy` compiler with `EscalationValidator` and `StateMachineChecker` interfaces in [`validators.go`](../../tools/tillr/domainpolicy/validators.go)), [`tools/tillr/workflow/`](../../tools/tillr/workflow/), [`tools/tillr-drain/internal/domainpolicy/holder.go`](../../tools/tillr-drain/internal/domainpolicy/holder.go) (pass-boundary `Holder`), and [`tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm`](../../tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm) are checked in.
- **No dedicated escalation compiler package or CLI noun exists yet:** `ls tools/tillr/escalation` fails with `No such file or directory` on `1124b867c124`, and `nouns` in [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) includes `policy` but has no `escalation` noun (`rg -n 'escalation' tools/tillr-cli/main.go` returns nothing).
- **Incomplete baseline validation in `tools/tillr/domainpolicy/validators.go`:** `defaultValidateEscalation` and `defaultCheckStateMachine` provide only starter checks (`max_attempts < 0` instead of `< 1`, no mandatory `owner` terminal rung check, no core-hold reservation or `match_prefix` collision check, no closed 7-kind `HandlerKind` / `holdrules.Classes` enforcement, and no `<hook-argv> describe` or `.sm` timeout-edge verification).
- **Embedded `git-landing` escalation file is a 3-hold stub:** [`tools/tillr/domainpolicy/builtin/default/escalation/default.toml`](../../tools/tillr/domainpolicy/builtin/default/escalation/default.toml) currently declares only `trunk-broken`, `trunk-rewritten`, and `conflict-whale`, while [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) still hardcodes all Git-specific holds in `Rules`, hardcoded `strings.HasPrefix` tables in `For`, and only 6 `HandlerKind` values (missing `hook`).
- **Escalation router is hardcoded to `git-landing`:** `RouteEscalation` and `PromoteWhaleBound` in [`tools/tillr-drain/internal/escalation/whale.go`](../../tools/tillr-drain/internal/escalation/whale.go) hardcode `worker -> designer -> whale (if active) -> owner` with no compiled `[ladder]` walker or `[retry]` transient-failure policy evaluator.
- **Live handler registries and standing contract tests:** `LoopHandlerRegistry()` and `SeatHandlerRegistry()` live in [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go); `TestEveryReasonConstantHasAHoldRule` in [`tools/tillr-drain/hold_rules_test.go`](../../tools/tillr-drain/hold_rules_test.go) and `TestContractEveryNonTerminalStateHasExecutableHandler` in [`tools/tillr-drain/contract_test.go`](../../tools/tillr-drain/contract_test.go) enforce full reason coverage and the anti-prose-mover invariant.

## Map and traps

- **Drain architecture rules (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new non-test `.go` files to `tools/tillr-drain/drain/` (`drainAllowlist`), keep `*_bridge.go` / `*_aliases.go` wrappers at most 10 lines, keep every `tools/tillr-drain/internal/<pkg>/doc.go` declaring a valid `// tillr-arch: layer=<N> imports=<csv>` header, and stay under `struct Loop` ceilings (`maxLoopFields`, `maxLoopMutexes`). Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` on every drain commit.
- **Preserve the three-way boundary with P1 ([`declarative-review-loops.md`](./declarative-review-loops.md) at `69f21ce0cbce`, [`D-DEL1`](./declarative-escalation-ladders.md#D-DEL1)):** P1 `[check]` loops have no worker round-count ceiling ([`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1) / [`OQ-PT6`](./tillr-planning-node-model-tiering.md#OQ-PT6), using convergence witness + `watch.oscillation_pairs` + `on_stall`). `[retry]` here applies strictly to orchestrator-classified transient infrastructure failures (HTTP 5xx, stream idle timeout, exit `75` `EX_TEMPFAIL`, temporary lock contention) and must never absorb `[check]` review-fix rounds or bypass systemic `backend-closed` / `backend-window` holds.
- **Read-only consumers of `holdrules`:** `tools/tillr-view` (`control_room.go`, `why_pass.go`, `lanes.go`, `lane_conditions.go`, `waiting.go`, `internal/anomalies/anomalies.go`), `tools/tillr-cli/operator_brief_store.go`, `tools/tillr-drain/readiness/holds.go`, `tools/tillr-drain/faults/clearing.go`, and `tools/tillr-drain/internal/whyview/why.go` all read `holdrules`. Keep `tools/tillr-drain/holdrules` a leaf package (no store or writer DDL) and expose a compiled hold-table lookup (`Table.For(reason)`) that preserves 1:1 `git-landing` behavior (including historical `handler_kind = "history"`, `handler_id = "retired"` rows).
- **Core-hold reservation and anti-prose-mover contract ([`D-DEL3`](./declarative-escalation-ladders.md#D-DEL3), [`D-DEL4`](./declarative-escalation-ladders.md#D-DEL4), [`D-DEL5`](./declarative-escalation-ladders.md#D-DEL5)):** Core hold IDs (`backend-window`, `backend-closed`, `backend-missing`, `obstacle-access`, `obstacle-owner`, `owner-only-owed`, `not-due`, `not-ready`, `blocked`, `capacity`, `agent-limit`, `ready`, `workflow-invalid`, `complete-item-fault`, `item-definition-fault`) are reserved to core and rejected with exit `2` if redefined by a domain pack. Missing/unregistered `handler_id` or missing `"access"`/`"owner"` in `direct_to_owner` must fail fast with exit `2`, never falling back to prose `mover` text or an implicit `"owner"` catch-all.
- **Formatting and pack mirror sync:** Every commit touching `tools/tillr*` must run `just format` (after staging new files) and `just pack-sync`, committing `yolo-packs/tillr/` mirror updates in the same commit.

## Tasks

### Task del-1: Build `tools/tillr/escalation` strict-TOML compiler, 7-kind anti-prose-mover validator, and `.sm` cross-checker

Create `tools/tillr/escalation` implementing strict-TOML (`github.com/pelletier/go-toml/v2` with `DisallowUnknownFields()`) compilation and static verification for `escalation/*.toml`, extend `holdrules.HandlerKinds` with `HandlerHook = "hook"` (`D-DEL4`), define the reserved core hold ID set (`D-DEL5`), and plug the validator and `statemap` cross-checker into `tools/tillr/domainpolicy` ([§1](./declarative-escalation-ladders.md#1-core-vs-domain-split-for-escalation-and-holds), [§3](./declarative-escalation-ladders.md#3-declarative-ladder-and-hold-rule-schema), [§4](./declarative-escalation-ladders.md#4-static-verification-against-statemap-and-the-anti-prose-mover-invariant), [§5](./declarative-escalation-ladders.md#5-completeness-and-operational-invariants), [`D-DEL2`](./declarative-escalation-ladders.md#D-DEL2)–[`D-DEL5`](./declarative-escalation-ladders.md#D-DEL5)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Creates:** `tools/tillr/escalation/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./escalation/... ./domainpolicy/... && go -C tools/tillr-drain test -timeout 60s ./holdrules/...`
- **Criteria:**
  - **c1:** `tools/tillr-drain/holdrules` extends `HandlerKinds` to the closed 7-value set (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history`), and `tools/tillr/escalation` compiles strict TOML escalation files applying defaults (`max_attempts = 3`, `backoff = ["10s", "30s", "90s"]`, `on_exhausted = "escalate:owner"`, `optional_rungs = []`, `match_prefix = false`) while rejecting unknown keys and degenerate inputs (empty `rungs`, ladder not ending in `owner`, duplicate rungs, `optional_rungs` outside `rungs`, missing `"access"` or `"owner"` in `direct_to_owner`, duplicate `holds[].id`, overlapping `match_prefix` prefixes, redefined reserved core hold IDs, `max_attempts < 1`, non-positive `timeout`, missing `on_timeout`, or unknown `on_exhausted`/`on_timeout` targets).
  - **c2:** The static verifier enforces all 7 `HandlerKind` bindings (`drain:*` in `LoopHandlerRegistry`, `seat:*` in `SeatHandlerRegistry`, `rung:whale` requiring `"whale"` rung + `drain:whaleBoundPromote`, `OwnerHandlerIDs`, `hook:*` advertised by `<hook-argv> describe`, and `history` = `"retired"`), closed `holdrules.Classes`, and `.sm` wait-state / timeout-edge verification via `tools/statemap/spec` (`human_wait` for `owner`, `wait` for non-owner active holds), refusing prose-only movers and missing bindings.
  - **c3:** `tools/tillr/domainpolicy` wires `tools/tillr/escalation`'s validator and `StateMachineChecker` into `Compile(dir)` so `EffectivePolicy` enforces the full P2 contract, covered by table-driven unit tests in `tools/tillr/escalation` and `tools/tillr/domainpolicy`.

### Task del-2: Build generic ladder router, `[retry]` evaluator, `hook:*` bridge, and `statemap` CAS transitions in `tools/tillr-drain/internal/escalation/`

Generalize [`tools/tillr-drain/internal/escalation/`](../../tools/tillr-drain/internal/escalation/) to evaluate any compiled `[ladder]` chain (skipping inactive `optional_rungs`, honoring `direct_to_owner`, terminating at `owner`), add the `[retry]` transient-failure policy evaluator (`escalate:<rung>`, `hold:<hold_id>`, `soft_fail` with degraded-coverage metadata), add `<hook-argv> describe` capability discovery and invocation for `hook:*` movers, and wrap rung promotion, timeout promotion, and hold activation in single-transaction `statemap` CAS transitions checking `generation` / `lease_epoch` ([§2](./declarative-escalation-ladders.md#2-separating-check-iteration-transient-retry-and-authority-escalation), [§4](./declarative-escalation-ladders.md#4-static-verification-against-statemap-and-the-anti-prose-mover-invariant), [§5](./declarative-escalation-ladders.md#5-completeness-and-operational-invariants), [`D-DEL1`](./declarative-escalation-ladders.md#D-DEL1), [`D-DEL2`](./declarative-escalation-ladders.md#D-DEL2), [`D-DEL4`](./declarative-escalation-ladders.md#D-DEL4)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** del-1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s -race ./internal/escalation/...`
- **Criteria:**
  - **c1:** A generic ordered rung evaluator in `tools/tillr-drain/internal/escalation/` walks arbitrary compiled `[ladder]` specs (supporting `git-landing`'s `worker -> designer -> whale (optional) -> owner` and custom chains like `worker -> reviewer -> owner`), automatically skipping inactive `optional_rungs`, routing `direct_to_owner` obstacles straight to `owner`, and always terminating at `owner`.
  - **c2:** The `[retry]` transient-failure evaluator handles transient infra failures (HTTP 5xx, idle timeout, exit `75`, temporary lock contention) up to `max_attempts` with declared `backoff`, executing `on_exhausted` (`escalate:<rung>`, `hold:<hold_id>`, or `soft_fail` recording `final_disposition = "soft_fail"` with degraded-coverage metadata) while leaving systemic backend closures to core `backend-closed` / `backend-window` holds.
  - **c3:** `hook:*` movers discover capabilities via `<hook-argv> describe` and execute safely, and rung promotion, timeout promotion, and hold activation run inside a single `statemap` CAS transition transaction (`generation` / `lease_epoch` checked) verified under `-race` so concurrent timeout/failure events cannot double-promote or clobber a cleared hold.

### Task del-3: Extract Git-specific domain holds and prefix rules from `holdrules.go` into embedded `git-landing` `escalation/default.toml`

Move every Git-specific hold and dynamic-detail prefix rule out of [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) into [`tools/tillr/domainpolicy/builtin/default/escalation/default.toml`](../../tools/tillr/domainpolicy/builtin/default/escalation/default.toml) using `match_prefix = true` (`D-DEL5`) and `handler_kind = "history"` / `handler_id = "retired"` for retired historical reasons, reduce `holdrules.go` to reserved core holds plus compiled hold-table lookup (`Table.For`), and update read-only consumers and contract tests to query the compiled hold table ([§1](./declarative-escalation-ladders.md#1-core-vs-domain-split-for-escalation-and-holds), [§3.1](./declarative-escalation-ladders.md#31-git-landing-specimen-escalationdefaulttoml), [§5](./declarative-escalation-ladders.md#5-completeness-and-operational-invariants), [`D-DEL5`](./declarative-escalation-ladders.md#D-DEL5)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** del-2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./holdrules/... && go -C tools/tillr-drain test -timeout 60s . -run '^TestEveryReasonConstantHasAHoldRule$|^TestContractEveryNonTerminalStateHasExecutableHandler$|^TestArchitecture$' && go -C tools/tillr-view test -timeout 60s ./...`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) contains only reserved core holds plus compiled hold-table loading/lookup (`match_prefix = true` longest-prefix matching), with zero Git-specific hold literals (`trunk-broken`, `trunk-unproved`, `trunk-rewritten`, `trunk-path-dirty`, `gate-stalled`, `gate-stall-rerun`, `gate-failed`, `fork-held`, `land-refused`, `pack-sync-failed`, `conflict-fix`, `conflict-design`, `conflict-whale`, `conflict-owner`) and zero hardcoded domain `strings.HasPrefix` switch tables.
  - **c2:** [`tools/tillr/domainpolicy/builtin/default/escalation/default.toml`](../../tools/tillr/domainpolicy/builtin/default/escalation/default.toml) carries the complete `git-landing` domain hold table (including prefix-dispatched reasons via `match_prefix = true` and retired historical reasons under `handler_kind = "history"`, `handler_id = "retired"`), preserving 1:1 display and clearing semantics for existing `git-landing` stores.
  - **c3:** Read-only consumers (`tools/tillr-view`, `tools/tillr-cli/operator_brief_store.go`, `tools/tillr-drain/internal/whyview`, `tools/tillr-drain/drain/why.go`) and standing contract tests (`TestEveryReasonConstantHasAHoldRule`, `TestContractEveryNonTerminalStateHasExecutableHandler`) pass against the compiled hold table with zero regressions.

### Task del-4: Wire `tillr escalation check` CLI, `tillr-drain loop --check`, and pass-boundary escalation policy loading

Add the built-in `escalation` noun (`tillr escalation check [--dir <path>] [--json]`) to [`tools/tillr-cli/main.go`](../../tools/tillr-cli/main.go) and wire compiled escalation ladders, hold tables, and timeout promoters into `tillr-drain` startup `--check` and pass-boundary policy reload via [`tools/tillr-drain/internal/domainpolicy/holder.go`](../../tools/tillr-drain/internal/domainpolicy/holder.go) ([§4](./declarative-escalation-ladders.md#4-static-verification-against-statemap-and-the-anti-prose-mover-invariant), [§5](./declarative-escalation-ladders.md#5-completeness-and-operational-invariants), [`D-DEL3`](./declarative-escalation-ladders.md#D-DEL3)). Obey `TestArchitecture`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** del-3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-cli test -timeout 60s . -run '^TestEscalation' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestUnifiedEscalation|TestEscalationPolicy'`
- **Criteria:**
  - **c1:** `tillr escalation check [--dir <path>] [--json]` statically verifies `escalation/*.toml` against `.sm` specs and live handler registries (`LoopHandlerRegistry()`, `SeatHandlerRegistry()`, `OwnerHandlerIDs`, `rung:whale`, `<hook-argv> describe`), exiting `0` on valid policy (including a zero-config repo resolving the embedded `git-landing` pack) and exiting `2` before any store write on invalid TOML, prose-only movers, unregistered `handler_id`, redefined core holds, or `.sm` state/edge mismatches.
  - **c2:** `tillr-drain loop --check` and drain startup run the same static escalation verification (exiting `2` on failure before opening a store write transaction), and active drain passes read compiled ladders, retry policies, and hold tables from `Holder` in `tools/tillr-drain/internal/domainpolicy/holder.go`, swapped atomically only at pass boundaries.
  - **c3:** `TestArchitecture` passes with no new domain `.go` files in `tools/tillr-drain/drain/` and no ceiling increases on `struct Loop`, and existing `TestUnifiedEscalation*` tests pass unchanged.

### Task del-5: Add non-Git `chart` escalation fixture verification, core-purity guard tests, and settle design docs to `BUILT`

Add end-to-end verification proving `tillr escalation check` and `tools/tillr-drain` execute both the embedded `git-landing` pack and a non-Git `chart` fixture pack (custom `worker -> reviewer -> owner` ladder, `[retry.upstream_api]`, and `hook:check-upstream-health` mover with `timeout = "15m"` / `on_timeout = "escalate:owner"` and zero `.git` directory), add a static guard test enforcing zero Git-specific hold literals in `holdrules.go`, and settle [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) and this plan to `stage: BUILT` ([§3.2](./declarative-escalation-ladders.md#32-non-git-chart-specimen-escalationdefaulttoml), [§5](./declarative-escalation-ladders.md#5-completeness-and-operational-invariants)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** del-4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-cli test -timeout 60s . -run '^TestEscalationCheck' && go -C tools/tillr-drain test -timeout 60s ./holdrules -run '^TestHoldRulesCorePurity$' && go -C tools/tillr-drain test -timeout 60s ./internal/escalation -run '^TestChartEscalationFixture$' && uvx vantage-check docs/design/declarative-escalation-ladders.md docs/design/declarative-escalation-ladders-plan.md`
- **Criteria:**
  - **c1:** `tillr escalation check` exits `0` on both the embedded `git-landing` pack and a non-Git `chart` fixture pack (declaring `worker -> reviewer -> owner`, `[retry.upstream_api]`, and `upstream-api-down` with `handler_kind = "hook"`, `handler_id = "hook:check-upstream-health"` backed by a fixture executable advertising `describe`, `timeout = "15m"`, `on_timeout = "escalate:owner"`, and zero `.git` directory), and exits `2` when the fixture omits the `describe` capability or redefines a core hold.
  - **c2:** A static guard test (`TestHoldRulesCorePurity` in `tools/tillr-drain/holdrules`) fails if `tools/tillr-drain/holdrules/holdrules.go` reintroduces any Git-specific hold literal or hardcoded domain prefix table.
  - **c3:** [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) and `docs/design/declarative-escalation-ladders-plan.md` are updated to `stage: BUILT` with all `D-DEL1`–`D-DEL5` ledger rows marked built, and `uvx vantage-check` exits `0` on both files.
