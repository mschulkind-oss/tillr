---
title: "Declarative domain policy - implementation plan"
author: "Agent"
date: 2026-12-07
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - declarative-domain-policy.md
  - ../reference/statemap.md
  - tillr-state-machines.md
  - tillr-core-and-git-landing.md
  - escalation-ladder.md
tags: [tillr, plan, architecture, boundaries, declarative-policy, domain-packs, chart]
summary: "Surveyed at commit d5a7f2185731 (2026-12-07): statemap and tillr-state-machines are BUILT on HEAD, zero open questions remain, and three sequential tasks (ddp1–ddp3) deliver the strict-TOML EffectivePolicy compiler and embedded git-landing default baseline in tools/tillr/domainpolicy, tillr policy check --json and fail-fast tillr-drain loop --check integration, and the core-vs.-domain boundary guard plus non-Git chart end-to-end fixture."
vantage:
  status-chip: true
---

# Declarative domain policy - implementation plan

**Design:** [`declarative-domain-policy.md`](./declarative-domain-policy.md)
**Tree surveyed at:** `d5a7f2185731` (2026-12-07)

All five designer decisions ([`D-DDP1`](./declarative-domain-policy.md#D-DDP1)–[`D-DDP5`](./declarative-domain-policy.md#D-DDP5)) are settled and zero open questions remain. Per [`D-DDP3`](./declarative-domain-policy.md#D-DDP3), this umbrella plan builds the shared strict-TOML policy substrate, `EffectivePolicy` compiler, `tillr policy check --json` CLI, `tillr-drain loop --check` fail-fast preflight, and non-Git `chart` boundary verification; the concrete P1–P3 extractions live in their own sub-designs ([`declarative-review-loops.md`](./declarative-review-loops.md), [`declarative-escalation-ladders.md`](./declarative-escalation-ladders.md), and [`portable-domain-packs.md`](./portable-domain-packs.md)).

## Ground truth on HEAD

- **Prerequisite state machines are built:** Both [`statemap.md`](../reference/statemap.md) (`tools/statemap`) and [`tillr-state-machines.md`](./tillr-state-machines.md) (built at `299e6bdd0617`, including `D10` aligning `landing.json` with SQLite `RAISE(ABORT)` triggers without Go-only bypasses) are `stage: BUILT` on `d5a7f2185731`. Eleven `.sm` specs are checked in under `tools/`, including `tools/tillr-drain/internal/alertrouting/alert-triage.sm`, `tools/tillr-drain/internal/candland/candidate-landing.sm`, `tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm`, `tools/tillr-drain/internal/lanelease/lane-lease.sm`, `tools/tillr-drain/schema/backend-closure-store.sm`, and `tools/tillr-drain/schema/trunk-proof-store.sm`.
- **Strict TOML dependency already present:** `tools/tillr/go.mod` already requires `github.com/pelletier/go-toml/v2 v2.2.3`, and existing strict-TOML readers (`tools/tillr/reviewrules/rulebook.go`, `tools/tillr/loops/config.go`) already use `DisallowUnknownFields()`.
- **No declarative domain-policy package or CLI noun exists yet:** `ls tools/tillr/domainpolicy` fails on `d5a7f2185731`, `tools/tillr-cli/main.go` (`nouns`) has no `policy` noun, and `tools/tillr-drain/main.go` (`--check`) does not yet compile an `EffectivePolicy`.
- **Existing packages to keep distinct:** `tools/tillr/loops` owns `composable-audit-loops` (`tillr-audit`), while `tools/tillr/packsync` and `tools/tillr/packmirror` own repository pack mirroring. Hardcoded Git-landing review and hold tables currently remain in `tools/tillr-drain/internal/postgatereview/` and `tools/tillr-drain/holdrules/holdrules.go` (extracted by P1 and P2 respectively).

## Map and traps

- **Package naming boundaries:** Put the umbrella policy loader, validator interfaces (`reviewloops`, `escalation`, `pack`), and `EffectivePolicy` compiler in a new `tools/tillr/domainpolicy` package - never overload `tools/tillr/loops`, `tools/tillr/packsync`, or `tools/tillr/packmirror`.
- **Drain architecture rules (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** Add no new domain `.go` files to `tools/tillr-drain/drain/`; place new drain-side policy loading and pass-boundary snapshot wiring in an internal package under `tools/tillr-drain/internal/` with a valid `// tillr-arch: layer=<N> imports=<csv>` header in `doc.go`, and keep `struct Loop` within `maxLoopFields` and `maxLoopMutexes`. Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before committing.
- **Pack mirror synchronization:** Every commit touching `tools/tillr*` must run `just format` (after `git add`) and `just pack-sync`, committing the `yolo-packs/tillr/` mirror updates in the same commit.
- **Three-format contract ([`D-DDP2`](./declarative-domain-policy.md#D-DDP2), [`D-DDP5`](./declarative-domain-policy.md#D-DDP5)):** Authored domain policy uses strict TOML with `DisallowUnknownFields()` and zero silent fallbacks; compiled snapshots (`tillr policy check --json`) emit strict JSON carrying `record_version: 1`; `.sm` specs remain owned by `tools/statemap`.
- **Core-vs.-domain rule ([`D-DDP4`](./declarative-domain-policy.md#D-DDP4)):** Core code must never branch on pack name (no `if pack.Name == "git-landing"`), never invoke network `git fetch` during unattended policy resolution, and never interpolate raw secret values into commands or briefs.

## Tasks

### Task ddp1: Build strict-TOML policy loader, EffectivePolicy compiler, and embedded git-landing default baseline in tools/tillr/domainpolicy

Create a new `tools/tillr/domainpolicy` package implementing the umbrella strict-TOML policy loader (`github.com/pelletier/go-toml/v2` with `DisallowUnknownFields()`), pluggable schema validator interfaces for `reviewloops`, `escalation`, and `pack`, the immutable `EffectivePolicy` compiler (`record_version: 1` JSON snapshot output), and the embedded `git-landing` default pack baseline ([Section 2](./declarative-domain-policy.md#2-the-core-vs-domain-boundary), [Section 3.2](./declarative-domain-policy.md#32-three-format-contract-d-ddp2-d-ddp5), [Section 5](./declarative-domain-policy.md#5-system-wide-invariants-and-failure-contract), [`D-DDP2`](./declarative-domain-policy.md#D-DDP2), [`D-DDP4`](./declarative-domain-policy.md#D-DDP4), [`D-DDP5`](./declarative-domain-policy.md#D-DDP5)). Keep `tools/tillr/loops`, `tools/tillr/packsync`, and `tools/tillr/packmirror` untouched. Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Creates:** `tools/tillr/domainpolicy/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./domainpolicy/...`
- **Criteria:**
  - **c1:** Strict TOML decoding via `github.com/pelletier/go-toml/v2` with `DisallowUnknownFields()` rejects unknown keys, duplicate keys, and malformed TOML with deterministic file-path diagnostics, with zero new entries in `tools/tillr/go.mod`.
  - **c2:** `Compile(dir)` builds an immutable `EffectivePolicy` before any store or worker state is touched, resolving an empty repository (no `pack.toml`, `loops/`, or `escalation/`) cleanly to the embedded `git-landing` default pack while rejecting invalid configs without partial-default fallback.
  - **c3:** Schema validator hooks for `reviewloops`, `escalation`, and `pack` plus `.sm` cross-check hooks plug into `EffectivePolicy` compilation and serialize a deterministic `record_version: 1` JSON snapshot (`PackGraph`, `Loops`, `EscalationHandlers`, `StateMachineChecks`), verified by table-driven unit tests in `tools/tillr/domainpolicy`.

### Task ddp2: Wire tillr policy check --json CLI and fail-fast tillr-drain loop --check preflight

Add the built-in `policy` noun to `tools/tillr-cli/main.go` (implementing `tillr policy check [--json] [--dir <path>]`) and wire `EffectivePolicy` compilation into `tools/tillr-drain/main.go` (`--check`) plus a pass-boundary immutable policy holder under `tools/tillr-drain/internal/domainpolicy/` ([Section 5](./declarative-domain-policy.md#5-system-wide-invariants-and-failure-contract)). Obey `TestArchitecture` in `tools/tillr-drain/architecture_test.go`, run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** ddp1
- **Creates:** `tools/tillr-drain/internal/domainpolicy/`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-cli test -v . -run '^TestPolicy' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -v ./internal/domainpolicy/...`
- **Criteria:**
  - **c1:** `tillr policy check --json` prints the `record_version: 1` JSON report (resolved pack graph, compiled loops, bound escalation handlers, and `.sm` cross-checks) with exit `0` on valid policy (including a zero-config repo using the embedded `git-landing` default) and exit `2` on unknown keys, duplicate keys, cyclic `extends`, dangling handler IDs, or missing lockfile SHAs.
  - **c2:** `tillr-drain loop --check` compiles and validates `EffectivePolicy` before opening any SQLite transaction, exiting `2` on policy errors and `0` on valid policy.
  - **c3:** Pass-boundary policy storage under `tools/tillr-drain/internal/domainpolicy/` exposes an immutable `*EffectivePolicy` snapshot during a drain pass and swaps only at pass boundaries, passing `TestArchitecture` and `go -C tools/tillr-drain test -race ./internal/domainpolicy/...`.

### Task ddp3: Add core-vs.-domain boundary guard tests and non-Git chart end-to-end fixture verification

Add static boundary tests enforcing the forbidden-behavior invariants of [Section 5](./declarative-domain-policy.md#5-system-wide-invariants-and-failure-contract) and a minimal non-Git `chart` fixture pack end-to-end test proving `tillr policy check --json` and `tillr-drain` execute custom states, a custom review loop, and a custom escalation ladder without a `.git` directory alongside a regression test proving zero-config repositories continue loading the embedded `git-landing` default unchanged. Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** ddp2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -v ./domainpolicy/... -run '^TestBoundary' && go -C tools/tillr-drain test -v ./internal/domainpolicy/... -run '^TestChartFixture|^TestDefaultGitLandingFallback'`
- **Criteria:**
  - **c1:** Static AST/source guard tests fail if core policy packages (`tools/tillr/domainpolicy`, `tools/tillr-drain/internal/domainpolicy`) branch on pack name (`"git-landing"`), invoke network `git fetch` during policy resolution, or interpolate raw secret values into shell commands or briefs.
  - **c2:** A minimal non-Git `chart` fixture pack (custom charter `definition.json`, custom TOML review loop, custom TOML escalation ladder, zero `.git` directory) passes `tillr policy check --json` with exit `0` and runs a drain preflight/pass end-to-end through `tillr-drain` with no Git repository present.
  - **c3:** A zero-config repository fixture with no `pack.toml`, `loops/`, or `escalation/` passes `tillr policy check --json` and `tillr-drain loop --check` using the embedded `git-landing` default pack with zero migration required.
