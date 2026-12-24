---
title: "Declarative escalation ladders and retry/exhaustion policy - implementation plan"
author: "Agent"
date: 2026-12-22
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - declarative-escalation-ladders.md
  - declarative-domain-policy.md
  - ../reference/statemap.md
  - escalation-ladder.md
tags: [tillr, design, plan, escalation, holds, statemap, declarative-policy]
summary: "Fresh plan reconciled at 72252589 for the remaining D-DEL3 through D-DEL5 work: finish live statemap and handler verification, make the closed seven-kind hook/registry contract authoritative, and move git-lean domain holds and prefix dispatch from Go into the embedded declarative pack while preserving core safety holds and the P1 graph/check boundary."
---

# Declarative escalation ladders and retry/exhaustion policy - implementation plan

**Design:** [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md)
**Tree reconciled at:** `72252589` (2026-12-22)

The earlier `del-1` and `del-2` slices have landed. The remaining work is the verification, executable-handler, and hold-table extraction promised by [`D-DEL3`](./declarative-escalation-ladders.md#D-DEL3), [`D-DEL4`](./declarative-escalation-ladders.md#D-DEL4), and [`D-DEL5`](./declarative-escalation-ladders.md#D-DEL5). The tasks below wait on no open questions and use fresh local IDs `del-r3`, `del-r4`, and `del-r5`; the first has no predecessor. All three decisions remain open to owner overturn, but the implementation must obey the settled 2026-12-19 terminal-routing rule in [Operating rulings: conflict and obstacle routing without owner holds](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds).

## Ground truth on HEAD

- Strict TOML, compiled ladders, retry decisions, `match_prefix` fields, closed handler kinds, and CAS escalation helpers already exist under [`tools/tillr/escalation/`](../../tools/tillr/escalation/) and [`tools/tillr-drain/internal/escalation/`](../../tools/tillr-drain/internal/escalation/). This plan finishes their policy binding rather than replacing them.
- The standalone escalation compiler builds a `VerifyConfig`, but `CompileFiles` currently discards the options without checking the supplied loop, seat, hook, registered-handler, or `.sm`-state maps. [`tools/tillr/domainpolicy/`](../../tools/tillr/domainpolicy/) has a separate validator whose default `.sm` set is a hardcoded eight-name list, so the two compilation paths can disagree.
- `tillr-drain loop --check` compiles an `EffectivePolicy` before opening store state, but its startup call does not supply the live loop/seat registries or states discovered from the checked-in `.sm` machines. The holder snapshots policy at pass boundaries, but the runtime still resolves holds through `holdrules.For` and the Go `Rules` map.
- The embedded default policy currently has only three illustrative hold rows (`trunk-broken`, `trunk-rewritten`, and `conflict-whale`), while [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) still contains the full exact and dynamic-detail dispatch table. `holdrules.For` still hardcodes prefix lists and special suffix logic.
- `HandlerHook` and the `<hook-argv> describe` / `run` protocol already exist, but the policy compiler does not yet bind hook capabilities to live pack hook configuration. Both `tools/tillr/escalation` and `tools/tillr-drain/holdrules` independently spell the seven handler kinds and owner allowlist, leaving a drift boundary.
- The embedded specimen still says `on_timeout = "escalate:owner"` and the design still describes direct `owner` obstacle/conflict holds. Under the current standing ruling, `owner` is a terminal **authority endpoint**, not a direct machinery hold: genuine owner decisions are represented by contextual `OQ-*` questions waiting on `question-open`; machinery failures stay with `conflict-whale` or `drain`. The implementation plan must preserve ladder totality without reviving `conflict-owner` or `obstacle-owner`.

## Map and traps

- **One authoritative compiler:** `tools/tillr/escalation` must own strict schema, defaults, target resolution, prefix collisions, handler-kind checks, and static bindings. `tools/tillr/domainpolicy` should adapt or invoke that compiler, not maintain a second permissive interpretation of the same TOML.
- **Verify topology, not spelling:** statemap verification must discover or accept compiled `.sm` state and edge data. A handwritten list of expected names is not a statemap binding and must be removed from the production path.
- **Keep hook discovery after the verifier boundary:** `del-r3` makes `CompileFiles` honor explicitly supplied hook-capability data in tests, but the embedded startup pack has no active hook row to discover yet. `del-r4` alone introduces configured `<hook-argv> describe` discovery and supplies its live capabilities during startup; this keeps the two commits independently landable.
- **Keep check-graph policy in P1:** the reconciled [`declarative-review-loops.md`](./declarative-review-loops.md) treats check infrastructure exceptions as same-node resumptions and repeated endings as graph diagnosis, not as `[retry]` exhaustion. `D-DEL3` verifies generic transient retry targets and ladder/hold transitions without reviving check attempt counters, `on_stall`, or `owner-stop` semantics.
- **Preserve closed routing:** Optional `whale` rungs may be skipped, but every ladder must remain total. Terminal `owner` validation is reconciled with the standing routing rule by validating owner as an authority target while refusing live `conflict-owner` / `obstacle-owner` holds and routing owner-owned uncertainty through the question-open handler.
- **No prose fallback:** a missing `handler_id`, nil Go function, or absent hook capability is a startup and CI error (exit 2 for the CLI face), never a `mover`-text fallback.
- **History is data:** retired rows may remain available for `why` rendering, with `handler_kind = "history"` and `handler_id = "retired"`; they must never become executable live movers.
- **Pack mirrors and architecture:** commits touching `tools/tillr*` run `just pack-sync` in the same commit. Follow [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go): add engine code to an internal package rather than a new domain file in `tools/tillr-drain/drain/`.

## Tasks

### Task del-r3: Finish statemap, registry, and terminal-routing verification at startup and in CI

Make the existing escalation/domain-policy compilers share one authoritative validation path; bind every declared `sm_state`, timeout transition, rung target, transient retry exhaustion target, and `handler_id` to actual compiled statemap topology and explicitly supplied live registries. Wire the checks into pack load, `tillr-drain loop --check`, and a deterministic `tillr escalation check` face, with the 2026-12-19 owner-routing reconciliation encoded in tests and the embedded specimen updated so it does not promote conflict/obstacle machinery directly to `owner`. Explicit hook-capability options are verified by compiler tests here; configured-hook discovery and startup binding arrive independently in `del-r4`. P1 check nodes remain outside this retry policy: compiler/startup integration must not translate their exceptions, repeated evidence, or missing verdicts into escalation retry exhaustion.

- **After:** none
- **Seat:** `tricky`
- **Waits on questions:** none
- **Workflow:** `planned-build@v1`
- **Verify:** `go -C tools/tillr test -timeout 60s ./escalation/... ./domainpolicy/... && go -C tools/tillr-drain test -timeout 60s ./internal/domainpolicy/... -run 'Test.*Policy|Test.*Chart' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$|^TestContractEveryNonTerminalStateHasExecutableHandler$'`
- **Criteria:**
  - **c1:** `tools/tillr/escalation.CompileFiles` consumes the supplied loop, seat, hook-capability, registered-handler, and known-state options and returns deterministic errors for unknown `.sm` states, undeclared timeout/rung/hold edges, missing or nil Go handlers, and absent explicitly supplied hook capabilities before any store transaction; `tools/tillr/domainpolicy` delegates escalation compilation or validation to that implementation instead of accepting a weaker duplicate schema.
  - **c2:** Startup and `tillr escalation check` discover the repository's checked-in `.sm` states/edges and supply `LoopHandlerRegistry` / `SeatHandlerRegistry` to the compiler; invalid policy exits 2 before store access, and `--json` emits stable state/handler binding results for the embedded `git-lean` pack and a non-Git fixture with no configured hook argv.
  - **c3:** Static checks distinguish a declared terminal authority endpoint from a live hold: every non-empty ladder remains total, optional-rung skipping is preserved, direct owner-only questions resolve through `question-open`, and policy cannot declare or target live `conflict-owner` / `obstacle-owner` holds; the built-in `on_timeout` target follows the current `conflict-whale` / `drain` machinery-routing ruling. The implementation also preserves the P1 graph boundary: check exceptions and repeated endings continue to graph resumption/diagnosis and cannot become `[retry]` exhaustion, `on_stall`, or an implicit owner stop.
  - **c4:** Focused tests cover unknown state, unknown target, unregistered drain/seat/hook handler, nil registry entry, absent explicit hook capability, invalid timeout edge, owner-question terminal routing, a clean embedded-pack check, and refusal of any check-policy attempt budget in the escalation path; the architecture and executable-handler contract tests remain green. Run `just format` and `just pack-sync` for the commit.

### Task del-r4: Make the seven-kind handler registry and pack hook capability contract authoritative

Consolidate the closed seven-value `HandlerKind` and owner-handler contract so policy, hold presentation, and drain contract tests use one type. Complete the configured-hook side of [`D-DEL4`](./declarative-escalation-ladders.md#D-DEL4): packs declare hook argv, startup capability discovery records the advertised `hook:*` IDs, and the policy compiler binds and executes only those IDs while preserving `history` as non-executable. This task supplies the live configured-hook path that `del-r3` deliberately leaves as an explicit verifier input only.

- **After:** del-r3
- **Seat:** `build`
- **Waits on questions:** none
- **Workflow:** `planned-build@v1`
- **Verify:** `go -C tools/tillr test -timeout 60s ./escalation/... ./domainpolicy/... && go -C tools/tillr-drain test -timeout 60s ./internal/escalation/... ./holdrules/... && go -C tools/tillr-drain test -timeout 60s ./drain -run '^TestLoopHandlerRegistry$' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$|^TestContractEveryNonTerminalStateHasExecutableHandler$'`
- **Criteria:**
  - **c1:** `tools/tillr/escalation` is the canonical source for the closed seven kinds (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history`), the owner allowlist, retired handler ID, whale handler ID, and holder capability types; `tools/tillr-drain/holdrules` aliases or converts at its boundary rather than independently defining a competing set.
  - **c2:** The runtime hook registry loads each configured pack `<hook-argv> describe` response strictly, refuses duplicates and IDs outside `hook:*`, supplies the discovered IDs to compilation, and executes `run <handler-id>` directly without a shell only after the ID is bound. Describe failure, malformed output, trailing JSON, or an unadvertised handler is a hard startup error.
  - **c3:** Handler validation is exhaustive for all seven kinds: non-nil `LoopHandlerRegistry` / `SeatHandlerRegistry` functions, the required whale bound-promoter binding, the owner allowlist, advertised hooks, and `history -> retired`. No live row can rely on display-only `Mover` text.
  - **c4:** A non-Git `chart` fixture proves a `hook:check-upstream-health` hold compiles from capability discovery and runs through the bound hook; contract tests prove all live and historical rows satisfy the canonical kind/ID rules. Run `just format` and `just pack-sync` for the commit.

### Task del-r5: Extract domain holds and prefix dispatch from Go into the declarative pack

Move the git-lean-specific exact and prefix hold rows from `holdrules.Rules` into the embedded `git-lean` `escalation/default.toml`, retain only reserved core holds plus loader/validator logic in core, and make runtime presentation and clearing resolution consume the immutable compiled domain policy. Reproduce every dynamic-detail reason through `match_prefix = true` without Go `HasPrefix` switch tables, then verify backward-compatible rendering of existing store reasons and the zero-config default.

The six migrated `sm-rem-3` rows are extraction inputs: `retry-circuit-breaker -> retry_breaker_held`, `run-link-missing -> run_link_missing_held`, `run-unjudged -> run_unjudged_held`, `repeating-call -> repeating_call_held`, `stale-base -> stale_base_fault_held`, and `adapter-refused -> triage_fault_held`. Their generated states and executable handlers are bound by the policy; this task moves their display metadata without creating a parallel policy or transition owner.

- **After:** del-r4
- **Seat:** `tricky`
- **Waits on questions:** none
- **Workflow:** `planned-build@v1`
- **Verify:** `go -C tools/tillr test -timeout 60s ./escalation/... ./domainpolicy/... && go -C tools/tillr-drain test -timeout 60s ./holdrules/... ./internal/domainpolicy/... -run 'Test.*Hold|Test.*Policy|Test.*Chart' && go -C tools/tillr-drain test -timeout 60s . -run '^TestContractEveryNonTerminalStateHasExecutableHandler$' && go -C tools/tillr-drain test -timeout 60s ./drain -run 'TestWhy.*Hold|^TestTheShippedPoliciesPassCheckWithoutEscalation$'`
- **Criteria:**
  - **c1:** Reserved core hold IDs are represented once in core and rejected on pack redefinition; all Git-domain reasons, including `trunk-*`, gate/landing/fork/pack-sync holds, and their historical rows, are declared in the embedded policy with complete `class`, `where`, display mover, handler binding, `sm_state`, timeout (if any), and `on_timeout` metadata.
  - **c2:** Runtime `holdrules.For`-equivalent lookup uses the compiled policy's exact map plus deterministic non-overlapping `match_prefix` entries, and no production core path switches on a Git hold prefix or pack name. Prefix lookup preserves the current special presentation behavior where needed through typed compiled metadata, while unknown reasons still fail closed to `Unknown`.
  - **c3:** Core and pack policy are compiled together before the loop's policy holder is published. Existing store reason strings and the special detail suffixes render exactly enough for the existing `why`, clearing-fact, Observatory, and contract tests to pass; no undeclared prefix can shadow a reserved core hold.
  - **c4:** Static tests classify every live hold reason into exactly one core or domain source, reject duplicate/overlapping prefixes and reserved-ID redefinition, prove every active row has a live handler, and run the zero-config embedded default plus a non-Git chart fixture. `tools/tillr-drain/holdrules/holdrules.go` contains no Git-specific hold literal beyond core loader/display machinery.
  - **c5:** [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md) and its plan are advanced to `stage: BUILT` only after the built tree satisfies the prior criteria, with `D-DEL3`–`D-DEL5` ledger statuses and the reconciled terminal-routing text updated. Run `just format`, `just pack-sync`, and `uvx vantage-check docs/design/declarative-escalation-ladders.md docs/design/declarative-escalation-ladders-plan.md` for the commit.
