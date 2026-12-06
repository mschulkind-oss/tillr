---
title: "Declarative escalation ladders and retry/exhaustion policy bound to statemap"
author: "Agent"
date: 2026-12-06
status: in-review
stage: DESIGN
next: "Wait for statemap core migrations and P1 (declarative-review-loops.md), then author the implementation plan."
depends-on:
  - declarative-domain-policy.md#OQ-DDP1
  - declarative-review-loops.md
  - statemap.md
  - escalation-ladder.md
tags: [tillr, design, escalation, holdrules, retry, statemap, declarative-policy, chart]
summary: "P2 sub-design (after statemap and P1): extracts holdrules.Rules, escalation rung chains, and transient retry/exhaustion policy from Go into validated declarative config statically checked against statemap .sm specs and live HandlerKind/HandlerID registries, moving Git-specific holds out of core so chart declares its own ladder."
vantage:
  status-chip: true
---

# Declare escalation ladders, hold rules, and transient retry policy as data verified against `statemap`

**Status:** 2026-12-06. Nothing built; grounded against `HEAD` (`de776483884a`), [`escalation-ladder.md`](./escalation-ladder.md), and [`gascity-borrowing.md`](../research/gascity-borrowing.md). Priority **P2** after `statemap` core migrations and P1.

> **In short.** Hardcoding one global `holdrules.Rules` Go map and one fixed `worker -> designer -> whale -> owner` escalation path mixes domain policy into `tillr` core. Moving escalation ladders, domain hold rules, and transient retry `on_exhausted` policies into strict declarative config — statically verified against `statemap` `.sm` states and live `HandlerKind`/`HandlerID` registries — keeps the anti-prose-mover invariant airtight while letting `git-landing` and `chart` define completely different rungs and holds.

**Why it matters.** Today `tools/tillr-drain/holdrules/holdrules.go` and `tools/tillr-drain/internal/escalation/` hardcode Git-centric holds (`trunk-red`, `merge-conflict`, `gate-stall`, `fork-drift`) alongside generic core holds (`dependency`, `backend-window`, `item-fault`), and assume every consumer has a `designer` and `whale` rung. A non-Git consumer like `chart` has no trunk proof and may route `worker -> reviewer -> owner` instead.

**The shape.** A core escalation router + `HandlerRegistry` that loads a domain pack's `escalation/*.toml` (ladders, hold rules, transient retry policies) and verifies at startup and CI that every declared hold state exists in `.sm` and every mover binds a live executable handler.

**Cost.** Extracts Git-specific rows out of `tools/tillr-drain/holdrules/holdrules.go` into the embedded `git-landing` domain pack's `escalation/` directory, and adds a static cross-checker (`tillr escalation check`) in CI.

**Start at [§2](#2-separating-check-iteration-transient-retry-and-authority-escalation)** for the three-way policy split, and [§3](#3-declarative-ladder-and-hold-rule-schema) for the schema and `statemap` binding.

**Needs your ruling:** None here (umbrella format choice is [`OQ-DDP1`](./declarative-domain-policy.md#OQ-DDP1); standing rulings [`Operating rulings §3.6`](../reference/operating-rulings.md#36-unified-escalation-ladder-and-complete-state-handler-map) and [`R-OD1`](./operator-decisions-inside-tillr.md#1-the-ruling) already settle the ladder invariants).

**Reads with:** [`declarative-domain-policy.md`](./declarative-domain-policy.md) (umbrella boundary), [`declarative-review-loops.md`](./declarative-review-loops.md) (P1 — feeds loop failures into this ladder), [`escalation-ladder.md`](./escalation-ladder.md) (current unified ladder & anti-prose-mover invariant), [`statemap.md`](./statemap.md) (`.sm` static verifier), and [`portable-domain-packs.md`](./portable-domain-packs.md) (P3 — packages these files into domain packs).

---

## 1. Core vs. Domain Split for Escalation and Holds

| Category | Lives in `tillr` Core | Lives in Domain Pack (`git-landing`, `chart`, ...) |
| :--- | :--- | :--- |
| **Core holds** | `dependency`, `backend-window`, `item-fault`, `config-hold`, `owner-decision`, `owner-access` | Never redefined by packs; core owns their `.sm` states and `drain:*` handlers |
| **Domain holds** | **None.** Core accepts any domain hold ID declared by the active pack | `git-landing`: `trunk-red`, `gate-stall`, `merge-conflict`, `fork-drift`, `conflict-design`, `conflict-whale`<br/>`chart`: `schema-check-stalled`, `upstream-api-down`, `data-review-hold` |
| **Escalation rungs** | Generic ordered rung evaluator (skips unavailable optional rungs such as `whale` when inactive, per [`Operating rulings §1.1`](../reference/operating-rulings.md#11-the-whale-is-optional--abolish-operator_next)) | `git-landing`: `worker -> designer -> whale (optional) -> owner`<br/>`chart`: `worker -> reviewer -> owner` (or any custom chain) |
| **Handler registry** | `HandlerKind` (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history`) + `LoopHandlerRegistry` verification | Pack declares which `HandlerKind` + `HandlerID` (or pack hook name) moves each domain hold |

---

## 2. Separating Check Iteration, Transient Retry, and Authority Escalation

Borrowing Gas City Formulas v2's sharp distinction between `[steps.check]` and `[steps.retry]` ([`gascity-borrowing.md` §2.1](../research/gascity-borrowing.md#21-formulas-v2-docsreferencespecsformula-spec-v2md)), `tillr` enforces three non-overlapping mechanisms ([`D-DEL1`](#D-DEL1)):

1. **Verdict iteration (`[check]`, owned by P1):** Actionable review/check findings returned to a writer to produce a new candidate. Never uses blind retry counts.
2. **Transient failure retry (`[retry]`, owned here):** Orchestrator-classified transient infrastructure/transport failures (HTTP 5xx, Bedrock stream idle timeout, exit `75` `EX_TEMPFAIL`, temporary lock contention). Bounded by `max_attempts` (default `3`) and `backoff` (default `["10s", "30s", "90s"]`), with an explicit `on_exhausted` disposition:
   - `"escalate:<rung>"` — routes onto a declared escalation rung (default for required steps);
   - `"hold:<hold_id>"` — parks the item on a declared hold with a live clearing handler;
   - `"soft_fail"` — closes the step with `final_disposition = "soft_fail"` and degraded-coverage metadata so optional downstream steps (e.g., advisory telemetry or non-blocking enrichers) may continue.
3. **Authority escalation (`[ladder]`, owned here):** Contradictions, policy collisions, unrecoverable failures, or exhausted retries that cannot be solved at the current authority level. Walks the declared rung list in order, skipping any rung whose `availability_probe` reports inactive (e.g., `whale` when no whale session is attached), and stopping at the first rung authorized to decide — with `owner` always as the terminal backstop ([`D-DEL2`](#D-DEL2)).

---

## 3. Declarative Ladder and Hold-Rule Schema

### 3.1 `git-landing` specimen (`escalation/default.toml`)

```toml
schema = 1
domain = "git-landing"

[ladder.default]
rungs = ["worker", "designer", "whale", "owner"]
optional_rungs = ["whale"]            # skipped automatically when whale is inactive
direct_to_owner = ["access", "owner"] # obstacle kinds that bypass intermediate rungs

[retry.transient_default]
max_attempts = 3
backoff = ["10s", "30s", "90s"]
on_exhausted = "escalate:whale"

[[holds]]
id = "trunk-red"
class = "waits on work"
where = "trunk"
mover = "trunk fixer or green trunk proof"
handler_kind = "drain"
handler_id = "drain:trunkProofGreen"
sm_state = "held"

[[holds]]
id = "conflict-whale"
class = "needs you"
where = "escalation"
mover = "active whale session"
handler_kind = "whale"
handler_id = "rung:whale"
sm_state = "held"
timeout = "30m"
on_timeout = "escalate:owner"
```

### 3.2 `chart` specimen (`escalation/default.toml`)

```toml
schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "reviewer", "owner"]
direct_to_owner = ["access", "owner"]

[retry.upstream_api]
max_attempts = 4
backoff = ["5s", "15s", "45s", "120s"]
on_exhausted = "hold:upstream-api-down"

[[holds]]
id = "upstream-api-down"
class = "alarm"
where = "external"
mover = "api health probe hook"
handler_kind = "hook"
handler_id = "hook:check-upstream-health"
sm_state = "held"
timeout = "1h"
on_timeout = "escalate:owner"
```

---

## 4. Static Verification Against `statemap` and the Anti-Prose-Mover Invariant

Every escalation file is statically verified at `tillr drain loop --check`, at pack load time, and in CI ([`D-DEL3`](#D-DEL3)):

1. **`statemap` binding check:** Every `holds[].sm_state` must name a declared non-terminal wait/hold state in the compiled `.sm` machine; any `on_timeout` target must resolve to a valid transition edge in `.sm`.
2. **Anti-prose-mover check (preserving [`escalation-ladder.md` §14](./escalation-ladder.md#14-machine-checked-contract-and-ci-invariant-against-prose-only-movers)):**
   - Every `handler_kind` must be in the closed set (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history`).
   - Every `handler_kind = "drain"` `handler_id` must exist in `LoopHandlerRegistry` with a non-nil Go handler function.
   - Every `handler_kind = "hook"` `handler_id` must be advertised by the domain pack's `<hook-argv> describe` capability record at startup.
   - Every `handler_kind = "owner"` `handler_id` must belong to `OwnerHandlerIDs` (`rung:owner:question`, `rung:owner:decision`, `rung:owner:access`, `rung:owner:parked`).
   - Prose `mover` text is strictly display-only; missing or unregistered `handler_id` is a hard startup error (exit 2).
3. **Ladder totality check:** Every declared ladder must end in `owner`, contain no duplicate rungs, and reference only rungs with registered dispatch handlers. Every `on_exhausted = "escalate:<rung>"` or `"hold:<hold_id>"` must reference a declared rung or hold ID.

---

## 5. Completeness and Operational Invariants

- **Degenerate inputs:** Empty `rungs`, a ladder not terminating in `owner`, duplicate `holds[].id`, `max_attempts < 1`, non-positive `timeout`, or unknown TOML keys fail validation immediately before opening a store write transaction.
- **Defaults (with units):** `max_attempts = 3`, `backoff = ["10s", "30s", "90s"]`, `on_exhausted = "escalate:owner"` when omitted, `optional_rungs = []`.
- **Trigger:** Loaded and verified at startup (`tillr drain loop --check`) and reloaded atomically at pass boundaries; evaluated synchronously when a stage fails, a loop emits `on_stall`, or a hold timeout fires.
- **Concurrency & ordering:** Rung promotion and hold activation execute inside a single `statemap` CAS transition transaction (`generation` / `lease_epoch` checked), so two concurrent timeout/failure events cannot double-promote an item or clobber a cleared hold.
- **One writer:** Only the drain loop's `statemap` transition writer mutates hold rows and conflict waiters; read-only views (`tillr-view`, `tillr drain why`) read the compiled hold table for display metadata (`class`, `where`, `mover`).
- **Existing state:** Existing `git-landing` stores map 1:1 onto the embedded `git-landing` `escalation/default.toml`; retired historical hold reasons remain under `handler_kind = "history"`, `handler_id = "retired"` so historical `why` queries still render cleanly.
- **Forbidden behavior:** No domain hold may override or disable core `owner-access` / `owner-decision` direct-to-owner routing; no silent fallback to an unregistered mover or implicit `"owner"` catch-all when a handler ID is missing.
- **What done looks like:** `tillr escalation check` passes on both the embedded `git-landing` pack and a non-Git `chart` fixture pack; `tools/tillr-drain/holdrules/holdrules.go` contains only core holds + loader/validator logic, with zero Git-specific hold literals.

---

## 6. Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DEL1"></a>`D-DEL1` | **Designer's decision (owner may overturn):** Keep verdict iteration (P1 `[check]`), transient infra retry (`[retry]` with `on_exhausted`), and authority escalation (`[ladder]`) as three distinct, non-overlapping primitives. | 2026-12-06 | [§2](#2-separating-check-iteration-transient-retry-and-authority-escalation) | not built |
| <a id="D-DEL2"></a>`D-DEL2` | **Designer's decision (owner may overturn):** Every declared escalation ladder must terminate at `owner` and skip inactive `optional_rungs` automatically (preserving [`Operating rulings §1.1`](../reference/operating-rulings.md#11-the-whale-is-optional--abolish-operator_next) and [§3.6](../reference/operating-rulings.md#36-unified-escalation-ladder-and-complete-state-handler-map)). | 2026-12-06 | [§2](#2-separating-check-iteration-transient-retry-and-authority-escalation) | not built |
| <a id="D-DEL3"></a>`D-DEL3` | **Designer's decision (owner may overturn):** Statically verify every declared hold against `.sm` wait states and `LoopHandlerRegistry` / `describe` hook capabilities at startup and CI, refusing prose-only movers with exit 2. | 2026-12-06 | [§4](#4-static-verification-against-statemap-and-the-anti-prose-mover-invariant) | not built |
