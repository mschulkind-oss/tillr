---
title: "Adaptive model routing and prompt-cache preservation: implementation plan seed"
status: draft
stage: DESIGN
updated: 2026-12-23
depends-on:
  - adaptive-model-routing-and-cache-preservation.md#OQ-AMR1
  - adaptive-model-routing-and-cache-preservation.md#OQ-AMR2
  - adaptive-model-routing-and-cache-preservation.md#OQ-AMR3
summary: "Implementation seed for adaptive-model-routing-and-cache-preservation.md: parks file-level seams, schema hints, and planner checks while OQ-AMR1 through OQ-AMR3 remain open."
vantage:
  status-chip: true
---

# Adaptive model routing and prompt-cache preservation: implementation plan seed

**Status:** 2026-12-09. Seeded during design; not a hand-off, and incomplete until [`OQ-AMR1`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR1) through [`OQ-AMR3`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR3) are ruled and the design is accepted.

**Design:** [`adaptive-model-routing-and-cache-preservation.md`](./adaptive-model-routing-and-cache-preservation.md) (the design wins on all behavior; no design decision is made here).

This file is a **seed**, not a build hand-off. Six engineering defaults ([`D-AMR1`](./adaptive-model-routing-and-cache-preservation.md#D-AMR1)–[`D-AMR6`](./adaptive-model-routing-and-cache-preservation.md#D-AMR6)) are settled by the designer (overturnable by the owner). Once [`OQ-AMR1`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR1) through [`OQ-AMR3`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR3) are ruled and the design moves to `status: accepted` / `stage: DECIDED`, a planner should survey the live tree at that commit and replace these seed notes with ordered build slices.

---

## 1. Seams surfaced during design

### Prompt-cache preservation and `tillr-trace` telemetry ([`D-AMR1`](./adaptive-model-routing-and-cache-preservation.md#D-AMR1))

- **Session affinity and cache-stickiness:** [`tools/tillr-drain/drain/worker_session.go`](../../tools/tillr-drain/drain/worker_session.go) holds `workerSessionReason`, `gateBuildReturn`, `verifyBuildReturn`, and `conflictBuildReturn`. Place the pure `ResolveSeatRoute` and cache-stickiness predicate (`sticky_min_tokens: 25000`, `ttl_seconds: 300`) in `tools/tillr-drain/internal/policy/` so `drain/` gains no new domain `.go` files.
- **Blocked on [`OQ-AMR3`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR3):** whether preferred-profile reopen overrides cache-warmth stickiness for returned worker sessions.
- **Trace rollups:** [`tools/tillr-trace/parse.go`](../../tools/tillr-trace/parse.go) already parses `cache_read` and `cache_write` tokens, and [`tools/tillr-trace/main.go`](../../tools/tillr-trace/main.go) dispatches `cost` and `audit`. Extend read-only summaries (preserving zero persistent index per [`tools/tillr-trace/README.md`](../../tools/tillr-trace/README.md)) with `cache_hit_rate` (`null` when total input tokens equal `0`), cold-prefix re-bill counts/tokens/cost, and `routing_rule` breakdowns read from `drain.started` payloads.

### Attempt-based builder cascade (blocked on [`OQ-AMR1`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR1))

- **Policy schema and validation:** Inspect `Policy` in [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go) and `Policy.CheckEscalate` in [`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go). If [`OQ-AMR1`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR1) approves `seat_cascades` (Option A), validate optional `seat_cascades` (max `3` rungs, monotonic `from_attempt`, no duplicate backends) while keeping `OBSTACLE: seat` routed to `design` and `Policy.CheckEscalate` rejecting legacy `Policy.Escalate` lists.
- **Retry circuit breaker and converging `build -> tricky` (`TILLR-340`, [`D-AMR6`](./adaptive-model-routing-and-cache-preservation.md#D-AMR6)):** Inspect `EvaluateCircuitBreaker` and `ReadCircuitBreakerStatesForItems` in [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go), `circuitBreakerTripped` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `rebindWorkThenJudgeSeat` in [`tools/tillr-drain/internal/planner/work_seat.go`](../../tools/tillr-drain/internal/planner/work_seat.go), and `RefusalPayload` (`VerifyFeedback`, `FailingChecks`) in [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go). If [`OQ-AMR1`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR1) approves converging `build -> tricky` promotion (Option A, B, or C), add deterministic per-attempt convergence comparison and unit tests in `tools/tillr-drain` covering converging escalation versus non-converging halt while preserving `DefaultCircuitBreakerMaxTokens` (`15_000_000`).

### Cross-family critique and mechanical-lane guardrails ([`D-AMR4`](./adaptive-model-routing-and-cache-preservation.md#D-AMR4), [`D-AMR5`](./adaptive-model-routing-and-cache-preservation.md#D-AMR5))

- **Backend tags:** `run.Backend` in [`tools/tillr-run/run/request.go`](../../tools/tillr-run/run/request.go) holds per-backend configuration; add optional opaque `family` and `tier` (`"mechanical"`) strings, and add optional `require_distinct_review_family` (default `false`) to `Policy` in [`tools/tillr-drain/internal/policy/policy.go`](../../tools/tillr-drain/internal/policy/policy.go).
- **Startup enforcement and profile display:** Enforce `require_distinct_review_family` and `"tier": "mechanical"` seat bounds in `Policy.Check`, and surface non-blocking cross-family advisory notes in `tillr drain profile show`. Note that `seat_subagents` ([`D-PSS7`](./tillr-plan-step-and-seat-selection.md#D-PSS7)) is not yet built on `30037513`; wire the `seat_subagents` mechanical-tier check once `subagent-policy-and-enforcement` lands.
- **Ceremony scoping:** Coordinate with `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) and [`proportionate-ceremony-and-drain-velocity.md`](./proportionate-ceremony-and-drain-velocity.md) so cross-family critique fanout runs only on `standard` and `design` items (plus envelope-upgraded `fast` items).

### Per-seat quota and health degradation ([`D-AMR2`](./adaptive-model-routing-and-cache-preservation.md#D-AMR2), blocked on [`OQ-AMR2`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR2))

- **Pure routing & quota checks:** Inspect `SelectProfile` in [`tools/tillr-drain/internal/policy/profile_select.go`](../../tools/tillr-drain/internal/policy/profile_select.go), `CheckQuotaGroups` in [`tools/tillr-drain/internal/policy/quota_pool.go`](../../tools/tillr-drain/internal/policy/quota_pool.go), and `RefreshPolicyWithStore` in [`tools/tillr-drain/internal/policy/policy_reload.go`](../../tools/tillr-drain/internal/policy/policy_reload.go). Evaluate `seat_cascades` rung selection first, then `seat_fallbacks` per seat on verified quota closure (and on verified provider outages only if [`OQ-AMR2`](./adaptive-model-routing-and-cache-preservation.md#OQ-AMR2) selects Option B), keeping `--profiles` backward-compatible and emitting `drain.route-fallback` on every skipped primary backend.

### Offline wheel-spin tuning report ([`D-AMR3`](./adaptive-model-routing-and-cache-preservation.md#D-AMR3))

- **`tillr-trace tuning`:** Add a read-only `tuning` subcommand in [`tools/tillr-trace/main.go`](../../tools/tillr-trace/main.go) opening `.tillr/state.db` in `mode=ro` (default last `200` terminal items or `--since <duration>`, minimum bucket size `5`, wheel-spin threshold `>= 3` attempts), zero store writes and zero profile file mutations.

---

## 2. Standing repository traps for the planner

- **`tools/tillr-drain` architecture test:** Every build slice touching `tools/tillr-drain` must keep `go -C tools/tillr-drain test . -run '^TestArchitecture$'` green (new domain code belongs in `tools/tillr-drain/internal/<pkg>/`, bridge wrappers stay `<= 10` lines, and `struct Loop` stays within its field and mutex ceilings).
- **Event contract registration:** Any new store event kind (`drain.route-escalated`, `drain.route-fallback`) must be registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) and pass `TestNameOnlyInOneConstantAndOnlyLifecycleConsumers`.
- **Formatting and pack mirror:** Slices touching `tools/tillr*` or `config/tillr/` must stage new files, run `just format`, run `just pack-sync`, and commit the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.
