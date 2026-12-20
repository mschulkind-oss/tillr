---
title: "Declarative escalation ladders and retry/exhaustion policy bound to statemap"
author: "Agent"
date: 2026-12-06
status: accepted
stage: DECIDED
next: "Author a fresh companion implementation plan against HEAD for the remaining D-DEL3 through D-DEL5 work using fresh local task IDs del-r3, del-r4, and del-r5 (with After: none on del-r3) because del-1 (d2a61f4e) and del-2 (b03d02cf) landed, the prior companion plan's del-1 through del-5 rows were retired via Cancelled by ruling (designer reconciliation open to owner overturn), and planCompanionPlans skips finished task IDs; reconcile D-DEL2 terminal routing with the 2026-12-19 update to Operating rulings §3.6."
depends-on:
  - declarative-domain-policy.md
  - declarative-review-loops.md
  - ../reference/statemap.md
  - escalation-ladder.md
tags: [tillr, design, escalation, holdrules, retry, statemap, declarative-policy, chart]
summary: "P2 sub-design (after statemap and P1): extracts holdrules.Rules, escalation rung chains, and transient retry/exhaustion policy from Go into strict TOML config statically checked against statemap .sm specs and live HandlerKind/HandlerID registries, moving Git-specific holds out of core so chart declares its own ladder."
vantage:
  status-chip: true
---

# Declare escalation ladders, hold rules, and transient retry policy as data verified against `statemap`

**Status:** 2026-12-06. Nothing built; grounded against `HEAD` (`b06d6939503b`), [`escalation-ladder.md`](./escalation-ladder.md), and [`gascity-borrowing.md`](../research/gascity-borrowing.md). Priority **P2** after `statemap` core migrations and P1. Zero open questions remain here (`stage: DECIDED`; strict TOML format settled by [`D-DDP5`](./declarative-domain-policy.md#D-DDP5)). Every `D-DEL` decision below is a designer's decision that the owner may overturn.

> **In short.** Hardcoding one global `holdrules.Rules` Go map and one fixed `worker -> designer -> whale -> owner` escalation path — where **whale** is the coined project term ([defined in `authority-not-approval.md`](../reference/authority-not-approval.md#terms)) for the optional coordinating AI session that operates `tillr` on the owner's behalf — mixes domain policy into `tillr` core. Moving escalation ladders, domain hold rules, and transient retry `on_exhausted` policies into strict TOML config — statically verified against [`statemap`](../reference/statemap.md) `.sm` states and live `HandlerKind`/`HandlerID` registries — keeps the [anti-prose-mover invariant](./escalation-ladder.md#14-machine-checked-contract-and-ci-invariant-against-prose-only-movers) (that every hold must bind a live executable handler rather than prose-only mover text) airtight while letting `git-landing` and `chart` (a non-Git consumer) define completely different rungs and holds.

**Why it matters.** Today `tools/tillr-drain/holdrules/holdrules.go` and `tools/tillr-drain/internal/escalation/` hardcode Git-centric holds (`trunk-broken`, `trunk-unproved`, `gate-stalled`, `fork-held`, `conflict-fix`) alongside generic core holds (`backend-window`, `backend-closed`, `obstacle-access`, `obstacle-owner`, `not-due`, `capacity`), and assume every consumer has a `designer` and `whale` rung (`escalation.RouteEscalation`). A non-Git consumer like `chart` has no trunk proof and may route `worker -> reviewer -> owner` instead.

**The shape.** A core escalation router + `HandlerRegistry` that loads a domain pack's `escalation/*.toml` (ladders, hold rules, transient retry policies) and verifies at startup and CI that every declared hold state exists in `.sm` and every mover binds a live executable handler.

**Cost.** Extracts Git-specific rows out of `tools/tillr-drain/holdrules/holdrules.go` into the embedded `git-landing` domain pack's `escalation/` directory, and adds a static cross-checker (`tillr escalation check`) in CI.

**Start at [§2](#2-separating-check-iteration-transient-retry-and-authority-escalation)** for the three-way boundary between review-loop iteration, transient retry, and authority escalation, and [§4](#4-static-verification-against-statemap-and-the-anti-prose-mover-invariant) for the CI contract.

**Needs your ruling:** None here (umbrella strict-TOML format is settled by [`D-DDP5`](./declarative-domain-policy.md#D-DDP5); ladder invariants follow [`Operating rulings §1.1`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and [`§3.6`](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) — note that the 2026-12-19 update superseded direct `owner` conflict/obstacle holds (`conflict-owner`/`obstacle-owner`), so remaining `D-DEL3`–`D-DEL5` work must reconcile `[ladder]` terminal routing with `question-open` and `conflict-whale`/`drain`).

**Reads with:** [`declarative-domain-policy.md`](./declarative-domain-policy.md) (umbrella), [`escalation-ladder.md`](./escalation-ladder.md) (current `HandlerKind` / `HandlerID` contract), [`statemap.md`](../reference/statemap.md) (`.sm` wait states and timeout edges), and [`declarative-review-loops.md`](./declarative-review-loops.md) (P1 `[check]` loops).

---

## 1. Core vs. Domain Split for Escalation and Holds

| Category | Lives in `tillr` Core | Lives in Domain Pack (`git-landing`, `chart`, ...) |
| :--- | :--- | :--- |
| **Core holds** | `backend-window`, `backend-closed`, `backend-missing`, `obstacle-access`, `obstacle-owner`, `owner-only-owed`, `not-due`, `not-ready`, `blocked`, `capacity`, `agent-limit`, `ready`, `workflow-invalid`, `complete-item-fault`, `item-definition-fault` | Never redefined by packs; core owns their `.sm` states and `drain:*` / `rung:owner:*` handlers ([`D-DEL5`](#D-DEL5)) |
| **Domain holds** | **None.** Core accepts any non-core domain hold ID declared by the active pack | `git-landing`: `trunk-broken`, `trunk-unproved`, `trunk-rewritten`, `trunk-path-dirty`, `gate-stalled`, `gate-stall-rerun`, `gate-failed`, `fork-held`, `land-refused`, `pack-sync-failed`, `conflict-fix`, `conflict-design`, `conflict-whale`, `conflict-owner`<br/>`chart`: `schema-check-stalled`, `upstream-api-down`, `data-review-hold` |
| **Escalation rungs** | Generic ordered rung evaluator replacing hardcoded `escalation.RouteEscalation` (skips unavailable optional rungs such as `whale` when inactive, per [`Operating rulings §1.1`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)) | `git-landing`: `worker -> designer -> whale (optional) -> owner`<br/>`chart`: `worker -> reviewer -> owner` (or any custom chain) |
| **Handler registry** | Closed 7-value `HandlerKind` (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history` — extending `holdrules.HandlerKinds` with `hook`, [`D-DEL4`](#D-DEL4)) + `LoopHandlerRegistry()` and `SeatHandlerRegistry()` verification | Pack declares which `HandlerKind` + `HandlerID` (or pack `hook:*` handler) moves each domain hold |

**Trade-offs for core reservation and handler kinds:**

- **Extending `HandlerKind` with `hook` ([`D-DEL4`](#D-DEL4)):** Adding one explicit `hook` kind preserves a closed 7-value set while cleanly separating in-process Go functions from external pack executables. **Rejected:** overloading `HandlerDrain` with domain pack shell hooks (which conflates compiled Go functions in `LoopHandlerRegistry()` with external executables) or allowing free-form `handler_kind` strings (which breaks closed-set startup and CI validation).
- **Reserving core holds and declarative `match_prefix` ([`D-DEL5`](#D-DEL5)):** Core owns and locks safety/infrastructure hold IDs, while dynamic detail suffixes (`"<reason>: <detail>"`) are declared via `match_prefix = true` in TOML. **Rejected:** letting domain packs shadow or disable core holds (which could silence `obstacle-access` or `backend-window`) or keeping `strings.HasPrefix` dispatch tables hardcoded in Go `holdrules.For` (which would trap domain-specific prefix holds inside `tillr` core).

---

## 2. Separating Check Iteration, Transient Retry, and Authority Escalation

To prevent retry semantics from colliding across layers ([`D-DEL1`](#D-DEL1)), three distinct mechanisms stay separate:

1. **Verdict-driven iteration (`[check]`, owned by P1 [`declarative-review-loops.md`](./declarative-review-loops.md)):** Quality/review/compliance cycles where a deterministic check fails on the artifact (`exit != 0`) and returns to the worker with findings, bounded by convergence witness (`(stage_id, input_digest)` / `finding_key`), `watch.oscillation_pairs`, and `on_stall` (with no worker round-count ceiling per [`OQ-DRL1`](./declarative-review-loops.md#OQ-DRL1)).
2. **Transient failure retry (`[retry]`, owned here):** Orchestrator-classified transient step/hook/external-call infrastructure failures (HTTP 5xx, stream idle timeout, exit `75` `EX_TEMPFAIL`, temporary lock contention). Bounded by `max_attempts` (default `3`) and `backoff` (default `["10s", "30s", "90s"]`), with an explicit `on_exhausted` disposition:
   - `"escalate:<rung>"` — routes onto a declared escalation rung (default for required steps);
   - `"hold:<hold_id>"` — parks the item on a declared hold with a live clearing handler;
   - `"soft_fail"` — closes the step with `final_disposition = "soft_fail"` and degraded-coverage metadata so optional downstream steps (e.g., advisory telemetry or non-blocking enrichers) may continue.
   Systemic backend-wide outages continue to close the backend via core `backend-closed` / `backend-window` holds rather than burning per-item retry budgets.
3. **Authority escalation (`[ladder]`, owned here):** When a stage exhausts retries, hits `on_stall`, or raises a conflict/obstacle, the item climbs the pack's declared escalation ladder (e.g., `worker -> designer -> whale (optional) -> owner`), skipping inactive optional rungs automatically and terminating at `owner` as the mandatory backstop ([`D-DEL2`](#D-DEL2)).

**Trade-offs for primitive separation and ladder totality:**

- **Three non-overlapping primitives ([`D-DEL1`](#D-DEL1)):** Keeping `[check]`, `[retry]`, and `[ladder]` separate makes retry budgets and stall transitions predictable. **Rejected:** folding transient infrastructure retries into `[check]` loop iterations or directly into `[ladder]` promotion (which lets transient network blips burn review-loop budgets or page the owner prematurely).
- **Mandatory terminal backstop with automatic optional-rung skip ([`D-DEL2`](#D-DEL2)):** Every ladder must end in a valid terminal backstop and skip inactive `optional_rungs` automatically (originally specified as `owner` under the 2026-12-04 ladder ruling; note that the 2026-12-19 update to [`Operating rulings §3.6`](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) retired `conflict-owner` and `obstacle-owner`, routing genuine owner decisions to design `OQ-*` open questions / `question-open` and machinery failures to `conflict-whale` or `drain`). **Rejected:** requiring every consumer pack to deploy a `whale` rung or allowing ladders without a terminal backstop (which violates [`Operating rulings §1.1`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next) and strands exhausted escalations).

---

## 3. Declarative Ladder and Hold-Rule Schema

Escalation files use strict TOML parsed with `DisallowUnknownFields()` per [`D-DDP5`](./declarative-domain-policy.md#D-DDP5).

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
id = "trunk-broken"
class = "waits on work"
where = "trunk"
mover = "the trunk fixer to land, or a heavy proof green past its red commit"
handler_kind = "drain"
handler_id = "drain:proveTrunkOrFileFixer"
sm_state = "held"

[[holds]]
id = "trunk-rewritten"
match_prefix = true                   # matches "trunk-rewritten" and "trunk-rewritten: <detail>"
class = "needs you"
where = "trunk"
mover = "restore the trunk's history"
handler_kind = "owner"
handler_id = "rung:owner:decision"
sm_state = "owner_wait"

[[holds]]
id = "conflict-whale"
class = "waits on work"
where = "queue"
mover = "whale"
handler_kind = "whale"
handler_id = "rung:whale"
sm_state = "held"
timeout = "30m"                       # matches escalation.WhaleEscalationBound
on_timeout = "escalate:owner"         # executed by drain:whaleBoundPromote
```

### 3.2 Non-Git `chart` specimen (`escalation/default.toml`)

```toml
schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "reviewer", "owner"]
optional_rungs = []
direct_to_owner = ["access", "owner"]

[retry.upstream_api]
max_attempts = 4
backoff = ["5s", "15s", "45s", "120s"]
on_exhausted = "hold:upstream-api-down"

[[holds]]
id = "upstream-api-down"
class = "alarm"
where = "external"
mover = "upstream health check hook"
handler_kind = "hook"
handler_id = "hook:check-upstream-health"
sm_state = "held"
timeout = "15m"
on_timeout = "escalate:owner"
```

---

## 4. Static Verification Against `statemap` and the Anti-Prose-Mover Invariant

Every escalation file is statically verified at `tillr drain loop --check`, at pack load time, and in CI ([`D-DEL3`](#D-DEL3)). **Rejected:** runtime-only handler lookup when a hold is first entered (which lets a typo or unimplemented `handler_id` sit undetected until a live item stalls) and treating prose `mover` text as a valid mover fallback (which reintroduces the prose-only mover defect barred by [`escalation-ladder.md` §14](./escalation-ladder.md#14-machine-checked-contract-and-ci-invariant-against-prose-only-movers)).

1. **`statemap` binding check:** Every `holds[].sm_state` must name a declared non-terminal wait state in the compiled `.sm` machine (`human_wait` for `handler_kind = "owner"`, `wait` for non-owner active holds); any `timeout` / `on_timeout` target must resolve to a valid escalation transition edge in `.sm`.
2. **Anti-prose-mover check (preserving [`escalation-ladder.md` §14](./escalation-ladder.md#14-machine-checked-contract-and-ci-invariant-against-prose-only-movers) across all 7 `HandlerKind`s, [`D-DEL4`](#D-DEL4)):**
   - Every `holds[].class` must be in the closed `holdrules.Classes` set (`alarm`, `needs you`, `parked`, `waits on work`, `needs a cause`, `ready`, `moving`, `waits on the loop`).
   - Every `handler_kind` must be in the closed 7-value set (`drain`, `worker`, `designer`, `whale`, `owner`, `hook`, `history`).
   - `handler_kind = "drain"` -> `handler_id` (`drain:*`) must exist in `LoopHandlerRegistry()` with a non-nil Go handler function.
   - `handler_kind = "worker"` or `"designer"` -> `handler_id` (`seat:*`) must exist in `SeatHandlerRegistry()` with a non-nil Go handler function.
   - `handler_kind = "whale"` -> `handler_id` must be `"rung:whale"` and the active ladder must declare `"whale"` with a bound timeout promoter (`drain:whaleBoundPromote`).
   - `handler_kind = "owner"` -> `handler_id` must belong to `OwnerHandlerIDs` (`rung:owner:question`, `rung:owner:decision`, `rung:owner:access`, `rung:owner:parked`).
   - `handler_kind = "hook"` -> `handler_id` (`hook:*`) must be advertised by the domain pack's `<hook-argv> describe` capability record at startup.
   - `handler_kind = "history"` -> `handler_id` must be `"retired"` (`holdrules.HandlerRetired`); never written by live code, retained only for historical `why` rendering.
   - Prose `mover` text is strictly display-only; missing or unregistered `handler_id` is a hard startup error (exit 2).
3. **Ladder totality & core-hold reservation check:** Every declared ladder must end in `owner`, contain no duplicate rungs, and reference only rungs with registered dispatch handlers. Every `on_exhausted = "escalate:<rung>"` or `"hold:<hold_id>"` must reference a declared rung or hold ID. No domain pack may redefine a reserved core hold ID ([`D-DEL5`](#D-DEL5)), declare colliding `match_prefix` prefixes, or remove `"access"` / `"owner"` from `direct_to_owner`.

---

## 5. Completeness and Operational Invariants

- **Degenerate inputs:** Empty `rungs`, a ladder not terminating in `owner`, duplicate `holds[].id`, overlapping `match_prefix` prefixes, redefined core hold IDs, `max_attempts < 1`, non-positive `timeout`, or unknown TOML keys fail validation immediately before opening a store write transaction.
- **Defaults (with units):** `max_attempts = 3`, `backoff = ["10s", "30s", "90s"]`, `on_exhausted = "escalate:owner"` when omitted, `optional_rungs = []`, `match_prefix = false`.
- **Trigger:** Loaded and verified at startup (`tillr drain loop --check`) and reloaded atomically at pass boundaries; evaluated synchronously when a stage fails, a loop emits `on_stall`, or a hold timeout fires.
- **Concurrency & ordering:** Rung promotion and hold activation execute inside a single `statemap` CAS transition transaction (`generation` / `lease_epoch` checked), so two concurrent timeout/failure events cannot double-promote an item or clobber a cleared hold.
- **One writer:** Only the drain loop's `statemap` transition writer mutates hold rows and conflict waiters; read-only views (`tillr-view`, `tillr drain why`) read the compiled hold table for display metadata (`class`, `where`, `mover`).
- **Existing state:** Existing `git-landing` stores map 1:1 onto the embedded `git-landing` `escalation/default.toml` (including prefix-dispatched reasons via `match_prefix = true`, [`D-DEL5`](#D-DEL5)); retired historical hold reasons remain under `handler_kind = "history"`, `handler_id = "retired"` so historical `why` queries still render cleanly.
- **Forbidden behavior:** No domain hold may override or disable core `obstacle-access` / `obstacle-owner` / `owner-only-owed` direct-to-owner routing; no silent fallback to an unregistered mover or implicit `"owner"` catch-all when a handler ID is missing.
- **What done looks like:** `tillr escalation check` passes on both the embedded `git-landing` pack and a non-Git `chart` fixture pack; `tools/tillr-drain/holdrules/holdrules.go` contains only core holds + loader/validator logic, with zero Git-specific hold literals.

---

## 6. Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DEL1"></a>`D-DEL1` | **Designer's decision (owner may overturn):** Keep verdict iteration (P1 `[check]`), transient infra retry (`[retry]` with `on_exhausted`), and authority escalation (`[ladder]`) as three distinct, non-overlapping primitives. **Rejected:** folding transient retries into `[check]` loop counts or immediate ladder escalation. | 2026-12-06 | [§2](#2-separating-check-iteration-transient-retry-and-authority-escalation) | not built |
| <a id="D-DEL2"></a>`D-DEL2` | **Designer's decision (owner may overturn):** Every declared escalation ladder skips inactive `optional_rungs` automatically and ends in a terminal backstop (originally `owner` under the 2026-12-04 ladder ruling; note that the 2026-12-19 update to [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) retired `conflict-owner` and `obstacle-owner`, routing owner decisions through design `OQ-*` open questions waiting on `question-open` and machinery failures to `conflict-whale` or `drain`, preserving [`Operating rulings §1.1`](../reference/operating-rulings.md#11-the-whale-is-optional-abolish-operator_next)). **Rejected:** mandatory `whale` rungs across all packs or ladders without a terminal backstop. | 2026-12-06; updated 2026-12-20 | [§2](#2-separating-check-iteration-transient-retry-and-authority-escalation) | partly built (`d2a61f4e`, `b03d02cf`) |
| <a id="D-DEL3"></a>`D-DEL3` | **Designer's decision (owner may overturn):** Statically verify every declared hold against `.sm` wait states and live registries / `describe` hook capabilities at startup and CI, refusing prose-only movers with exit 2. **Rejected:** lazy runtime-only handler lookup or falling back to prose `mover` text. | 2026-12-06 | [§4](#4-static-verification-against-statemap-and-the-anti-prose-mover-invariant) | not built |
| <a id="D-DEL4"></a>`D-DEL4` | **Designer's decision (owner may overturn):** Extend `holdrules.HandlerKinds` from 6 to 7 closed values by adding `hook` (`hook:*`), and enforce closed-set registry verification across all 7 kinds (`LoopHandlerRegistry`, `SeatHandlerRegistry`, `OwnerHandlerIDs`, `rung:whale`, `<hook-argv> describe`, and `retired`). **Rejected:** overloading `HandlerDrain` with pack shell hooks or permitting open-ended `handler_kind` strings. | 2026-12-06 | [§1](#1-core-vs-domain-split-for-escalation-and-holds), [§4](#4-static-verification-against-statemap-and-the-anti-prose-mover-invariant) | not built |
| <a id="D-DEL5"></a>`D-DEL5` | **Designer's decision (owner may overturn):** Reserve core hold IDs exclusively to `tillr` core (rejecting domain-pack redefinition with exit 2) and represent dynamic-detail hold reasons declaratively via `match_prefix = true` rather than Go `strings.HasPrefix` switch tables. **Rejected:** allowing packs to shadow core safety holds or keeping domain prefix rules hardcoded in Go `holdrules.For`. | 2026-12-06 | [§1](#1-core-vs-domain-split-for-escalation-and-holds), [§3.1](#31-git-landing-specimen-escalationdefaulttoml), [§4](#4-static-verification-against-statemap-and-the-anti-prose-mover-invariant) | not built |
