---
title: "Adaptive model routing and prompt-cache preservation without upfront LLM judges"
status: in-review
stage: DESIGN
updated: 2026-12-23
tags: [design, drain, routing, prompt-cache, backend-policy, telemetry, cost]
summary: "Grounds tillr's next routing evolution in GitHub Copilot Fusion, Project HydraFusion, Devin Fusion, and academic routing work, proposing six concrete improvements: prompt-cache preservation and cold-prefix telemetry, attempt-based cascade without upfront LLM judges, cross-family critique with warm-root revision, unified per-seat quota and health degradation, trace-driven rule tuning, and an optional local/cheap mechanical lane."
next: "Rule OQ-AMR1 through OQ-AMR3 (attempt-based cascade vs. OQ-JL5, health-aware degradation vs. D-JL24, and cache-warmth stickiness on reopen vs. OQ-QPS2) so this design can move to DECIDED."
depends-on:
  - ./proportionate-ceremony-and-drain-velocity.md
  - ./tillr-seat-profiles.md
  - ./tillr-plan-step-and-seat-selection.md
  - ../reference/tillr-quota-profile-switching.md
vantage:
  status-chip: true
design-audit:
  content-sha256: "9b5c35bc753e675f725cf695d548c0777847d959743f5c29e28ff6d7c01dc470"
  open-oqs:
    - OQ-AMR1
    - OQ-AMR2
    - OQ-AMR3
---

# Adaptive model routing and prompt-cache preservation without upfront LLM judges

**Status:** 2026-12-23. Nothing built. Original codebase claims were verified against commit `30037513`; the `TILLR-340` converging pre-breaker `build -> tricky` conflict audit in [Section 3.2](#32-attempt-based-cascade-escalate-on-failure-not-upfront) and [`OQ-AMR1`](#OQ-AMR1) was verified on 2026-12-23 against commit `bd6f5ad29c48`.

> **In short.** Fixed per-seat model assignments and whole-profile quota swaps force `tillr` to either overpay on routine turns or lose warm prompt caches across all fifteen seats at once. `tillr` can capture the cost, latency, and quality gains of modern multi-model harnesses without adding an upfront LLM router by combining warm root-model ownership, mechanical attempt-based cascade, cross-family critique, unified per-seat failover, and trace-driven rule tuning.

**Why it matters.** Across multi-hour drains, spending frontier-model tokens on first-pass mechanical builds burns subscription quotas quickly, while switching whole profiles on a single backend's quota closure re-bills long conversation prefixes at full uncached rates.

**The shape.** Five cooperating mechanisms built onto existing `tillr-drain`, `tillr-run`, and `tillr-trace` surfaces: cache-preserving root-model ownership and cold-prefix telemetry, attempt-based builder cascade, cross-family critique with warm-root revision, unified per-seat degradation with rule-firing logs, and offline wheel-spin mining from `state.db` and `tillr-trace`, plus an optional local or cheap lane for mechanical seats.

**Cost.** Adds optional per-seat cascade and fallback lists to `Policy`, extends `tillr-trace` run summaries with cache hit rate and cold-prefix re-bill estimates, and asks the owner to revisit two settled rulings ([`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) and [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)).

**Start at:** [Section 2](#2-external-survey-multi-model-routing-and-what-applies-to-tillr) for the external evidence, then [Section 3](#3-concrete-proposals-for-tillr) for the six `tillr` proposals.

**Needs your ruling:** [`OQ-AMR1`](#OQ-AMR1), [`OQ-AMR2`](#OQ-AMR2), [`OQ-AMR3`](#OQ-AMR3) (each narrows or amends a standing ruling: [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5), `R-BP2` / [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5), [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27), and [`OQ-QPS2`](../reference/tillr-quota-profile-switching.md#OQ-QPS2)). Six engineering defaults ([`D-AMR1`](#D-AMR1)–[`D-AMR6`](#D-AMR6), including [`D-AMR4`](#D-AMR4) compacted from [`OQ-AMR4`](#OQ-AMR4)) are settled by the designer under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and remain overturnable by the owner in the [Decision Ledger](#decision-ledger).

**Reads with:** [`adaptive-model-routing-and-cache-preservation-plan.md`](./adaptive-model-routing-and-cache-preservation-plan.md) (the implementation plan seed, waiting on [`OQ-AMR1`](#OQ-AMR1)–[`OQ-AMR3`](#OQ-AMR3)), [Proportionate ceremony and drain velocity](./proportionate-ceremony-and-drain-velocity.md) (ceremony tiers and zero-upfront-judge rule), [Drain seat profiles](./tillr-seat-profiles.md) (per-user profile storage and `tillr drain profile`), [Plan step and seat selection](./tillr-plan-step-and-seat-selection.md) (in-session `scout`/`worker`/`oracle` subagent tiering), [Automatic seat-profile switching](../reference/tillr-quota-profile-switching.md) (existing `--profiles` quota switching), [Drain quota-burn and scope controls](./drain-quota-burn-and-scope-controls.md) (incident evidence and spend caps), and [the roadmap](../roadmap.md) (priority placement).

---

## 1. Problem and motivation

Today `tillr-drain` maps each of its fifteen workflow seats (`design`, `plan`, `build`, `review`, `verify`, `scout`, `classify`, and peers) to a fixed backend row in a named **seat profile** (a complete per-user backend policy file; defined in [Drain seat profiles](./tillr-seat-profiles.md#2-boundary-and-vocabulary-what-a-seat-profile-is-and-is-not)). Automatic quota switching ([Automatic seat-profile switching](../reference/tillr-quota-profile-switching.md)) lets a loop fail over across an ordered profile list such as `--profiles claude-mix,gemini`, and in-session subagent tiering ([Plan step and seat selection](./tillr-plan-step-and-seat-selection.md#33-the-three-tier-fan-out-structure-and-who-enforces-it-d-pss4-d-pss7-oq-pss3)) lets a `build` run delegate searches and mechanical edits to cheaper `scout` and `worker` children.

Four structural gaps remain on `30037513`:

1. **Every `build` attempt pays the same tier upfront.** Whether a task is a ten-line bug fix or a subtle concurrency repair, attempt 1 starts on the `build` seat's single configured model. If that seat is set to a frontier model, routine work overpays; if it is set to a cheaper model, harder tasks spin across repeated gate or verifier refusals without escalating.
2. **Whole-profile swaps over-invalidate unaffected seats and warm caches.** In `SelectProfile` (`tools/tillr-drain/internal/policy/profile_select.go`), a quota closure on one active backend in profile `P_0` moves all fifteen seats to `P_1`. Any returned worker session whose `(backend, route)` no longer matches answers `seat-changed` in `workerSessionReason` (`tools/tillr-drain/drain/worker_session.go`) and starts a cold session, re-billing the entire accumulated prompt prefix at full input price instead of roughly one-tenth the price for a **prompt-cache hit** (reusing provider-cached KV state for an unchanged conversation prefix).
3. **Prompt-cache health is invisible in trace rollups.** `tillr-trace` (`tools/tillr-trace/parse.go`) already parses `cache_read` and `cache_write` token counts per run, and `tillr-view` displays raw counters, but neither computes per-run cache hit rate, flags cold-prefix re-bill events caused by model or profile switches, nor attributes runs to the routing rule that dispatched them.
4. **Seat tuning is manual guesswork.** When a personal profile under-provisions a seat and causes three or more retry attempts on a class of items, operators discover the pattern by reading individual run logs rather than from a structured trace rollup.

Recent production results from multi-model coding harnesses quantify how large this gap is: GitHub Copilot Fusion (December 7, 2026) and Devin Fusion (June to September 2026) both cut per-task coding cost by 31% to 67% while matching or beating single-frontier baselines, and both identified prompt-cache preservation as the single most decisive systems constraint.

---

## 2. External survey: multi-model routing and what applies to `tillr`

### 2.1 Grounded comparison of external systems

| System / paper | Date & source | Core routing mechanism | Prompt-cache strategy | Reported coding / routing results |
| :--- | :--- | :--- | :--- | :--- |
| **GitHub Copilot Fusion** | Dec 7, 2026 ([GitHub Blog](https://blog.github.com/ai-and-ml/copilot-fusion-1-among-coding-agents-at-one-third-the-cost/)) | Turn-level capability scoring into ordered, versioned decision tables (`Standard`, `High`, `Max`) selecting `Single`, `Cascade` (cheap draft + 1-to-5 read-only judge + strong repair), or `Critique` (draft + up to 3 cross-family critics + original model revises) | Root-model ownership (judges/critics never take over main context), keep-by-default (cut root-model switches from 52% to 37% of turns), and history-length-aware switch threshold; achieved **95% cache hit rate** | #1 of 17 on Artificial Analysis Coding Agent Index v2.1 (score 60 at $4.13/task vs. Claude Code Opus 5.5 at score 58 and $12.61/task, 67% cheaper); 71.2% on Terminal-Bench 4.1 (+5.4 pp over Opus 5.5 at 57% lower cost) |
| **Project HydraFusion & HyDRA** | May 16, 2026 ([arXiv:2605.17106](https://arxiv.org/abs/2605.17106)); Sept 4, 2026 ([GitHub Blog](https://github.blog/ai-and-ml/github-copilot/project-hydrafusion-frontier-quality-via-multi-model-orchestration/)) | ModernBERT encoder with 4 sigmoid heads (reasoning, code generation, debugging, tool use) plus **shortfall matching** (selecting the cheapest configured model profile whose capability vector meets query requirements without retraining on catalog changes) | Early preview held intermediate drafts until final result; isolated tool-less review contexts | +4.9 pp verified task quality on TerminalBench 2.1 at 67% lower estimated cost vs. Claude Opus 5 |
| **Devin Fusion & Local Fusion** | June 29, 2026 ([Cognition Blog](https://cognition.ai/blog/devin-fusion)); Sept 11, 2026 ([Cognition Blog](https://cognition.ai/blog/local-fusion)) | Persistent two-agent split: a frontier **lead** owns planning, ambiguity, and review, while a cheaper **sidekick** executes edits and slow test runs; exchanges briefs and results rather than full transcripts | Separate warm prompt caches for lead and sidekick; explicitly warns that one-shot "Smart Friend" / "Advisor" calls pay cold-prefix costs on every call and notes 5-minute cache TTL pressure | Up to 60% cheaper on FrontierCode 1.1 Extended; 31% lower cost than Claude Code Opus 5.5 at higher score (68.1 vs. 66); delegating judgment-heavy work hurt score (-27 pp) while delegating tests saved 62% |
| **Aider Architect + Editor** | Sept 26, 2024 ([Aider Blog](https://aider.chat/2024/09/26/architect.html)) | Static two-stage pipeline: reasoning model (Architect) describes the fix in prose; cheaper model (Editor) emits exact file patches | None across stages; two serial calls per edit | 85% SOTA on Aider's 2024 code editing benchmark (`o1-preview` + DeepSeek/`o1-mini`); value narrows as frontier models emit clean patches natively |
| **FrugalGPT** | May 9, 2023 ([arXiv:2305.05176](https://arxiv.org/abs/2305.05176)) | **LLM cascade** (sequentially querying cheaper models first and escalating to stronger models only when a scoring function rejects the output) | Stateless single-turn queries; no session cache model | Up to 98% cost reduction on single-turn NLP benchmarks while matching or beating GPT-4 |
| **AutoMix** | Oct 19, 2023 ([arXiv:2310.12963](https://arxiv.org/abs/2310.12963)) | Self-verification few-shot check paired with a POMDP router deciding whether to escalate from small to large model | Stateless single-turn queries | Over 50% cost reduction at matched accuracy on reasoning benchmarks |
| **Hybrid LLM** | Apr 22, 2024 ([arXiv:2404.14618](https://arxiv.org/abs/2404.14618)) | Difficulty-aware router between a small/edge model and a large cloud model with a test-time quality-vs-cost knob | Stateless single-turn queries | Up to 40% fewer calls to the large model with no quality drop |
| **RouteLLM** | June 26, 2024 ([arXiv:2406.18665](https://arxiv.org/abs/2406.18665)) | Preference-data-trained routers (matrix factorization, BERT, similarity) routing prompts between strong and weak models | Stateless single-turn queries | Over 2x cost reduction on MT-Bench, MMLU, and GSM8K; requires retraining or calibration when preference distributions drift |
| **Stateful-agent cache-aware routing** | Oct 13, 2026 ([arXiv:2610.19292](https://arxiv.org/abs/2610.19292)) | Zero-shot cost-aware routing at the user-turn boundary incorporating session history, reasoning effort, and prompt-cache reuse | Explicitly prices the prefix re-bill penalty when switching models mid-session | Demonstrates that naive turn-by-turn routers lose their savings once prompt-cache invalidation is accounted for |

### 2.2 Three Copilot Fusion findings that transfer directly to `tillr`

Copilot Fusion's production telemetry surfaced three empirical lessons that map cleanly onto `tillr`'s drain architecture:

1. **Prompt-cache stability dominates raw token price.** In Copilot Fusion's early multi-model tests, changing conversation prefixes between roles dropped full cache hits on one model family from roughly 9 in 10 turns to 1 in 10 turns. Keeping one root model as conversation owner and keeping that model by default restored a 95% cache hit rate.
2. **Multi-model workflows win on long, verifiable tasks.** Copilot Fusion found that every cost-quality-optimal configuration on long terminal tasks used a multi-model workflow (`Cascade` or `Critique`), whereas short conversational turns did not beat a single model. `tillr` drains are almost exclusively long, verifiable repository tasks.
3. **Hand-written rules fail mostly by under-provisioning, and quota-blind routers fail online.** Learned routers beat Copilot Fusion's hand-written decision tables primarily where rules sent hard tasks to weak models, and an offline-optimal router lost online engagement because its reward ignored subscription quota effects.

### 2.3 What applies to `tillr`, and what does NOT apply

`tillr` is an autonomous, worktree-isolated, mechanically gated drain rather than an interactive chat assistant. That architectural difference makes several parts of Copilot Fusion unnecessary or counterproductive in `tillr`, while making other parts even stronger here:

| Technique | Applies to `tillr`? | Why |
| :--- | :--- | :--- |
| **Upfront ModernBERT / LLM turn router** | **No.** | Violates [Proportionate ceremony Section 1](./proportionate-ceremony-and-drain-velocity.md#1-thesis-and-governing-principles) (no upfront LLM judge) and Principle Zero (do not add opaque ML inference infrastructure when deterministic signals exist). Furthermore, `tillr` items already carry structured metadata (`seat`, `category`, `ceremony`, `workflow`, `attempt`, and `write_paths`). |
| **LLM 1-to-5 quality judge inside Cascade** | **No.** | Copilot Fusion needs an LLM judge because an interactive turn has no mandatory build/test gate. `tillr` already has worktree isolation and a deterministic pre-gate (`tillr-gate`), plus `verify` / post-gate review (`postGateReview`) for `standard` and `design` items. A real compiler/test verdict beats a 1-to-5 LLM score on both cost and truth. |
| **Holding unrolled-back drafts in memory** | **No (already solved better).** | Project HydraFusion had to hide intermediate drafts because it operated on a shared user workspace. `tillr` already isolates every item in its own lane worktree (`<lane-root>/<item-id>/worktree`) and squashes onto trunk only after `gate.verdict` binds `(base_sha, head_sha^{tree})`. |
| **Root-model ownership & keep-by-default** | **Yes.** | Directly eliminates prefix re-billing across gate refusals, verifier returns, wall-clock continuations, and critique revisions. |
| **Attempt-based Cascade (escalate on mechanical failure)** | **Yes (subject to [`OQ-AMR1`](#OQ-AMR1)).** | Captures Cascade's cost win without an upfront judge: start cheap on attempt 1, escalate only after a real gate or verifier refusal. |
| **Cross-family Critique with warm-root revision** | **Yes ([`D-AMR4`](#D-AMR4)).** | `tillr`'s `postGateReview` (`tools/tillr-drain/drain/judge_landing.go`) already runs isolated, read-only reviewers outside the builder's context; pairing a different model family for `review`/`verify` while returning revisions to the warm builder session gives Fusion's Critique pattern with zero architectural churn. |
| **Versioned policy-as-data + rule-firing telemetry + per-seat graceful degradation** | **Yes (subject to [`OQ-AMR2`](#OQ-AMR2)).** | Extends `tillr`'s existing startup-validated profile loader (`Policy.Check`) so one quota closure degrades only affected seats rather than evicting all fifteen seats, while logging every rule firing and fallback. |
| **Mining wheel-spin to tune rules** | **Yes.** | Replaces opaque online ML training with a deterministic, inspectable `tillr-trace` report showing exactly which item classes spin for `>= 3` attempts. |

---

## 3. Concrete proposals for `tillr`

The six proposals below are ordered from highest leverage and lowest risk to optional extensions. Together they keep `tillr` free of upfront LLM judges, preserve single-writer store invariants, and remain fully testable with scripted fakes ([Operating Rulings Section 3.5](../reference/operating-rulings.md#35-fake-driven-testing-and-native-backend-boundaries)).

```mermaid
flowchart TD
    Dispatch["Dispatch decision (seat, ceremony, attempt)"] --> PolicyEval["Pure policy evaluator (no LLM call)<br/>logs routing_rule + cache_decision"]
    PolicyEval -->|"Attempt 1 (root model)"| Build["Build worker in lane worktree<br/>owns warm prompt cache"]
    Build --> Gate["Deterministic pre-gate (tillr-gate)"]
    Gate -->|"Pass + fast inside envelope"| Land["tillr-land squash onto trunk"]
    Gate -->|"Pass + standard / design"| Critique["Read-only cross-family PGR / verify<br/>(isolated context, never owns root)"]
    Critique -->|"Accept"| Land
    Critique -->|"Findings returned"| WarmRev{"Cache-aware revision check<br/>(attempt < cascade_after & backend open?)"}
    Gate -->|"Mechanical refusal"| WarmRev
    WarmRev -->|"Yes: keep root model"| Build
    WarmRev -->|"No: attempt >= cascade_after<br/>or seat quota-closed"| Escalate["Escalate to stronger model / fallback<br/>emit drain.route-escalated"] --> Build
```

### 3.1 Prompt-cache preservation and telemetry

**Root-model ownership.** One **root model** *(coined here: the `(backend, route)` pair that owns an item's primary `build` or `design` conversation transcript in the lane)* keeps ownership of the lane's conversation across:

- gate refusal returns (`gateBuildReturn` in `tools/tillr-drain/drain/worker_session.go`),
- verifier/critique revision returns (`verifyBuildReturn`),
- conflict-repair returns (`conflictBuildReturn`), and
- wall-clock or turn-cap continuations within the same attempt.

Read-only reviewers (`postGateReview` readers, `verify`, `compliance`, and one-shot `oracle` advisor calls under [`OQ-PSS3`](./tillr-plan-step-and-seat-selection.md#OQ-PSS3)) always run in isolated contexts and return concise structured findings to the root session. They never replace the root session's transcript.

**Cache-aware switching threshold.** Before switching an active returned session to a different `(backend, route)` (for example when a preferred profile reopens after a quota reset, or when a seat's share draw would pick a different sibling backend), the pure dispatch planner evaluates a deterministic **cache-stickiness check** *(coined here: a pure predicate comparing the returned session's last recorded `cache_read + cache_write` prefix size and elapsed idle time against a configured threshold before breaking session affinity)*:

- If the returned session's last recorded prompt prefix is at least `cache_sticky_min_tokens` (default `25000` tokens), the time since its last assistant turn is within `cache_ttl_seconds` (default `300` seconds, matching typical 5-minute provider prompt-cache TTLs), and the current backend is still quota-open and healthy, the planner keeps the current `(backend, route)` for that revision turn and records `cache_decision: "kept-warm"` rather than forcing a `seat-changed` cold restart.
- If the backend is quota-closed, infrastructure-closed, or the session is past `cache_ttl_seconds`, switching incurs no extra cache loss and proceeds normally (`cache_decision: "cold-switch"`). Cache-stickiness applies only to same-tier revision turns (such as preferred-profile reopen under [`OQ-AMR3`](#OQ-AMR3) or sibling share draws); an intentional `seat_cascades` escalation onto a stronger model rung (under [`OQ-AMR1`](#OQ-AMR1)) is never blocked by cache-stickiness. Whether preferred-profile reopen overrides warmth stickiness is ruled by [`OQ-AMR3`](#OQ-AMR3). ([`D-AMR1`](#D-AMR1))

**Telemetry in `tillr-trace` and `run.record.json`.** `tillr-trace` (`tools/tillr-trace/parse.go`) already parses `cache_read` and `cache_write` tokens. Extend `tillr-trace` read-only summaries (no persistent index, preserving `tools/tillr-trace/README.md`) and `drain.started` event payloads with four derived metrics:

1. **Prompt-cache hit rate** per run and per item: `cache_read / (cache_read + cache_write + uncached_input)` (reported as `null` when total input tokens equal `0`).
2. **Cold-prefix re-bill events:** count and estimated extra input tokens whenever attempt `N > 1` on the same item starts with `cache_read == 0` (or drops by more than `50%` from attempt `N - 1`'s final prefix) alongside a `seat-changed`, `profile-switched`, or `session-lost` transition.
3. **Cold-prefix re-bill cost:** estimated dollar overhead using the run's model price sheet (or marked `unpriced` when no rate is recorded).
4. **Routing rule attribution:** every `drain.started` payload records `routing_rule` (for example `seat:build`, `cascade:build:attempt-2`, `fallback:build:quota-closed`, `override:item-123`) so `tillr-trace cost` can aggregate spend and cache hit rate by rule.

### 3.2 Attempt-based Cascade (escalate on failure, not upfront)

Instead of an upfront LLM classifier predicting whether a task is hard, `tillr` uses its existing deterministic gate and verifier as the cascade trigger.

**Policy shape.** A seat entry in a personal seat profile may declare an optional ordered **attempt cascade** *(coined here: a bounded sequence of `(backend, effort)` rungs indexed by failed build-attempt count, evaluated purely in Go at dispatch time)*:

```json
{
  "seat_cascades": {
    "build": [
      { "from_attempt": 1, "backend": "pi-fast", "effort": "medium" },
      { "from_attempt": 2, "backend": "pi-strong", "effort": "high" }
    ]
  }
}
```

**Pure decision rule:**

- **Attempt 1:** Runs on the rung matching `attempt == 1` (a fast, cost-effective builder). If deterministic pre-gate and any required post-gate review pass, the item lands without ever invoking the stronger tier.
- **Mechanical gate or verifier refusal:** On a refusal where the worker's own warm session can fix a narrow issue (such as a single lint or missing unit test), rung 1 may take one warm revision turn if configured with `from_attempt: 3`, or escalate immediately on `from_attempt: 2` when the failure is a substantive test failure or verifier rejection.
- **Same-family effort escalation first (optional):** When rung 2 changes only `effort` (for example `medium` to `high`) on the same model and adapter supports per-turn effort changes without invalidating the prefix, the warm prompt cache survives the escalation. When rung 2 changes the model, the lane preserves `HeadSHA` and uncommitted work and starts a fresh session on the stronger model with the refusal verdict attached.
- **Hard ceiling:** A cascade has at most `3` rungs (validated by `Policy.Check`) and never bypasses the per-item retry circuit breaker in [Drain quota-burn and scope controls](./drain-quota-burn-and-scope-controls.md#6-control-4-per-item-retry-circuit-breaker-and-dialect-aware-liveness).
- **Relationship to `OBSTACLE: seat` and [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5):** `OBSTACLE: seat` (a worker reporting that the task is structurally underspecified or too large) continues routing to `design` to plan or split. Attempt-based cascade applies strictly to failed verification attempts on a well-scoped item. Because `Policy.CheckEscalate` (`tools/tillr-drain/internal/policy/seat_escalation.go`) currently bans automatic escalation under [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5), enabling `seat_cascades` requires owner ruling [`OQ-AMR1`](#OQ-AMR1).

#### Converging pre-breaker `build -> tricky` seat escalation (`TILLR-340`, `D-AMR6`)

*Designer's decision ([`D-AMR6`](#D-AMR6)) answering the filed-request definition conflict on `TILLR-340`; the owner may overturn it.*

Filed request `TILLR-340` asks `tillr-drain` to detect converging late build attempts (decreasing unmet criteria or blockers across consecutive attempts), escalate the builder seat tier (e.g. `build -> tricky`) once before hard-halting on the 4-attempt retry circuit breaker, and add unit tests in `tools/tillr-drain` covering converging escalation versus non-converging halt. Audited on 2026-12-23 against [`config/tillr/request-flaws.json`](../../config/tillr/request-flaws.json) on `bd6f5ad29c48`:

- **Flaw audit (`P6`):** `F1`–`F5` do not hold as standalone blockers (implementation and tests belong on `build`; both the 4-attempt breaker and `tricky` seat exist; scope is bounded to late build attempts before the breaker; the two criteria cover one behavior and its tests); `F6` (compound criterion 1) is secondary; **`F7` holds** because automatic `build -> tricky` escalation collides directly with owner ruling `R-BP2` (2026-11-20, [`tillr-closed-backend-probe.md#decision-ledger`](./tillr-closed-backend-probe.md#decision-ledger): *"why does Terra having some error mean that we automatically flip to Sol? I don't like that. I hate fallbacks. Fallbacks are almost always wrong. We need deliberate choices, not fallbacks. We need to fix what's wrong. We don't need to just randomly try something else."*) and settled decision [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) (2026-12-02, built in `3ec96100`), and any extra attempt beyond 4 failures also narrows owner ruling [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) (4 failed attempts / 15M tokens escalating to the whale under [Operating rulings Section 1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down) and [Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)) and [`escalation-ladder.md` Section 1.3](./escalation-ladder.md#13-standing-owner-rulings-that-govern-this-design) item 5.
- **Verified ground truth on `bd6f5ad29c48`:**
  1. **Circuit breaker:** [`tools/tillr-drain/internal/runhistory/repeated_ending.go`](../../tools/tillr-drain/internal/runhistory/repeated_ending.go) defines `DefaultCircuitBreakerMaxFailedAttempts = 4`, `DefaultCircuitBreakerMaxTotalAttempts = 5`, `DefaultCircuitBreakerMaxPingPongCycles = 2`, `DefaultCircuitBreakerMaxDesignChurnBounces = 3`, and `DefaultCircuitBreakerMaxTokens = 15_000_000`, evaluated by `ReadCircuitBreakerStatesForItems` and `EvaluateCircuitBreaker` and enforced by `circuitBreakerTripped` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) (`drainmodel.ReasonRetryCircuitBreaker`).
  2. **No per-attempt unmet-criteria or blocker scalar exists:** Running `git grep -n -E 'UnmetCriteriaCount|BlockerCount|unmet_criteria_count|blocker_count' -- tools/tillr-drain/` on `bd6f5ad29c48` returns nothing. `CircuitBreakerAttempt` tracks `Failed`, `Acquitted`, `Progress`, and `Tokens`; structured refusal evidence lives in `RefusalPayload` ([`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go), carrying `VerifyFeedback` and `FailingChecks`), `JudgeOutput` ([`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go)), and `LandingVerdict` / `UnmetCriteria` ([`tools/tillr-drain/internal/reviewcheck/landing.go`](../../tools/tillr-drain/internal/reviewcheck/landing.go)), while `judgeRefusalFindings` ([`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)) includes only `not-done` entries with non-empty `Findings` and blockers span `JudgeEntry.WaitingOn` plus item-graph dependencies (`isBlocked`, `promoteBlockers`).
  3. **`tricky` seat has no automatic promotion:** [`config/tillr/seats.json`](../../config/tillr/seats.json) declares `"tricky"` (*"Implement a change the ordinary build seat has failed at or that is too intricate for it."*). Running `git grep -n 'tricky' -- tools/tillr-drain/ ':!*_test.go'` on `bd6f5ad29c48` returns only `baseSeats` in [`tools/tillr-drain/internal/graphwire/wire.go`](../../tools/tillr-drain/internal/graphwire/wire.go) and the implementation-seat switch in [`tools/tillr-drain/internal/stager/stage.go`](../../tools/tillr-drain/internal/stager/stage.go). `rebindWorkThenJudgeSeat` ([`tools/tillr-drain/internal/planner/work_seat.go`](../../tools/tillr-drain/internal/planner/work_seat.go)) and `SeatCurrentBackend` ([`tools/tillr-drain/internal/policy/backend_move.go`](../../tools/tillr-drain/internal/policy/backend_move.go)) dispatch an item's existing seat (including an explicit operator `EditItem` override in [`tools/tillr-item/item/edit.go`](../../tools/tillr-item/item/edit.go)), while `Policy.Check` calls `Policy.CheckEscalate` ([`tools/tillr-drain/internal/policy/seat_escalation.go`](../../tools/tillr-drain/internal/policy/seat_escalation.go)) to reject non-empty `Policy.Escalate` lists and `git grep -n 'escalateSeat' -- tools/tillr-drain/ ':!*_test.go'` returns only the bridge declaration in [`tools/tillr-drain/drain/policy_bridge.go`](../../tools/tillr-drain/drain/policy_bridge.go) (zero production callers).
- **Holding contract (`D-AMR6`):** Hold `TILLR-340` on [`OQ-AMR1`](#OQ-AMR1) rather than unilaterally weakening `R-BP2`, [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5), or [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5). If the owner approves converging `build -> tricky` promotion (Option A, B, or C of [`OQ-AMR1`](#OQ-AMR1)), convergence is defined deterministically as a strictly decreasing count of unmet criteria from structured `VerifyFeedback` / `LandingVerdict` (or failing check count from `RefusalPayload.FailingChecks` when no criterion verdict ran) across the last two consecutive failed `build` attempts (missing or incomparable counts are treated as non-converging), `DefaultCircuitBreakerMaxTokens` (`15_000_000`) stays unconditional, `OBSTACLE: seat` keeps routing to `design`, and `Policy.CheckEscalate` keeps refusing deprecated `Policy.Escalate` lists.

### 3.3 Cross-family Critique with warm-root revision

Copilot Fusion's Critique pattern pairs a drafting model with independent read-only critics from a different model family, then returns feedback to the original drafting model so its prompt cache stays warm.

`tillr` already has the exact execution topology for this pattern:

- `postGateReview` (`tools/tillr-drain/drain/judge_landing.go`) runs read-only readers (`landing`, `compliance`, `plan`, `audit`) in isolated contexts after `tillr-gate` passes.
- `verifyBuildReturn` (`tools/tillr-drain/drain/worker_session.go`) returns findings to the builder's warm session (`resumed-worker`).

**Proposed refinement:**

1. **Optional `family` tag on `run.Backend`:** Each backend row in a personal profile may declare an optional `family` string (for example `"claude"`, `"gemini"`, `"gpt"`, `"local"`), keeping `tillr` core vendor-neutral (the core compares opaque strings and never hardcodes vendor names).
2. **Scope bound by ceremony tier:** Cross-family critique applies only to `standard` and `design` items (and `fast` items that breached the diff envelope and mechanically upgraded to `standard`). Bounded `fast` items follow [Proportionate ceremony](./proportionate-ceremony-and-drain-velocity.md#2-the-three-ceremony-tiers) and never pay for multi-reader critique fanout.
3. **Warm-root revision guarantee:** When a cross-family `review` or `verify` reader requests changes, the drain routes the structured findings back to the root `build` session (`workerSessionReason == "resumed-worker"`) rather than letting the critic model edit files or taking over the conversation.
4. **Policy check ([`D-AMR4`](#D-AMR4)):** Under designer's decision [`D-AMR4`](#D-AMR4) (overturnable by the owner), `Policy.Check` enforces distinct `family` values between `build` and `review`/`verify` only when the profile explicitly sets `require_distinct_review_family: true` (default `false`); when unset, `tillr drain profile show` emits a non-blocking advisory note when `build` and `review`/`verify` share a declared `family`, and single-provider profiles continue loading unchanged.

### 3.4 Quota-aware and health-aware unified policy degradation

Today, operators manage quota exhaustion either by manually switching profiles (`tillr drain profile use`) or by passing an ordered profile list (`--profiles claude-mix,gemini`) where a single exhausted backend flips all fifteen seats at once ([Automatic seat-profile switching](../reference/tillr-quota-profile-switching.md#3-quota-only-switching-and-timer-free-switch-back)). Meanwhile, [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) prohibits any automatic move away from a backend experiencing provider errors.

**Unified per-seat degradation table.** Allow a single startup-validated policy file to declare an ordered `fallbacks` list per seat (or per backend), validated in full at startup (`Policy.Check`, `CheckQuotaGroups`, and adapter resolution):

```json
{
  "seat_fallbacks": {
    "build": ["claude-sonnet", "gemini-pro"],
    "review": ["gemini-pro", "gpt-reviewer"]
  }
}
```

- **Per-seat blast radius on verified quota closure:** When `claude-sonnet`'s quota pool closes (`w.Fraction >= 1 - reserve` or unexpired `backend_windows`), only seats whose primary backend belongs to that exhausted pool degrade to their next quota-open entry in `seat_fallbacks`. Seats already on `gemini-pro` or unaffected pools keep running with zero cache disruption.
- **Timer-free reopen:** Reuses the exact timer-free reopen contract of `SelectProfile` (`tools/tillr-drain/internal/policy/profile_select.go`): as soon as a fresh post-reset reading clears reserve with `q.Error == ""`, new dispatches return to the primary seat backend (subject to [`OQ-AMR3`](#OQ-AMR3) for warm returned sessions).
- **Precedence with `seat_cascades` ([`D-AMR2`](#D-AMR2)):** When a seat declares both `seat_cascades` (if approved under [`OQ-AMR1`](#OQ-AMR1)) and `seat_fallbacks`, `ResolveSeatRoute` selects the cascade rung for `attempt` first, and then walks `seat_fallbacks` only if that rung's backend is quota-closed (or unhealthy under [`OQ-AMR2`](#OQ-AMR2) Option B).
- **Backward compatibility with `--profiles`:** Ordered profile lists remain supported unchanged; `seat_fallbacks` simply removes the need to duplicate all fifteen seat entries across multiple profile files when only two or three seats need quota failover.
- **Health-aware degradation (requires [`OQ-AMR2`](#OQ-AMR2)):** Copilot Fusion checks live endpoint availability and error rates before issuing a plan and logs every skipped model. In `tillr`, [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27) deliberately holds infrastructure errors as alarms so bugs are fixed rather than hidden. [`OQ-AMR2`](#OQ-AMR2) asks the owner whether `seat_fallbacks` should stay strictly quota-only (preserving `D-JL24`) or allow opt-in fallback on verified provider 5xx / capacity errors (for example, `>= 3` consecutive provider errors within `10` minutes) **only** while keeping the `backend-closed` alarm visible and logging every fallback.
- **Observable fallbacks:** Every dispatch that skips a primary backend emits a structured `drain.route-fallback` event recording `seat`, `primary_backend`, `selected_backend`, `reason` (`quota-closed` or, if approved, `provider-unhealthy`), and `routing_rule`. `tillr view status` and `tillr-trace cost` surface fallback counts so degradations are never silent.

### 3.5 Data-driven rule tuning from `state.db` and `tillr-trace`

Copilot Fusion's telemetry showed that learned routers beat hand-written rules mainly where hand-written rules under-provisioned a task class. `tillr` can capture that insight without training or hosting an ML router.

Add a read-only command, `tillr-trace tuning` (opening `.tillr/state.db` in `mode=ro` and reading recent run artifacts, default window: last `200` terminal items or `--since <duration>`), that mines **wheel-spin** *(coined here: an item requiring `>= 3` build attempts before landing or holding)* grouped by:

- `category` (`fix`, `feature`, `doc`, `maintenance`) and `ceremony` (`fast`, `standard`, `design`),
- primary `seat`, `backend`, `model`, and `routing_rule`,
- diff shape (changed file count bucket and module count), and
- refusal cause (`gate`, `verify-not-done`, `conflict`, `report-missing`).

For each bucket with at least `5` items, the report prints: first-attempt pass rate, wheel-spin rate (`>= 3` attempts), median tokens and cost per landed item, median prompt-cache hit rate, and cold-prefix re-bill share. An operator (or [the whale](../reference/authority-not-approval.md#terms) during a periodic review) reads one table to see whether a cheap attempt-1 model is saving money or losing it to retries, then edits the versioned profile file directly. No model weights, no online reward loop, and no hidden state.

### 3.6 Optional local or cheap model lane for mechanical steps

Some drain steps are read-only or bounded by deterministic verification and do not benefit from frontier reasoning:

- `classify` (emitting `{kind, write_paths}` in `PlanDelivery`),
- `scout` (read-only codebase search subagents),
- `test-run` (running commands and summarizing test output), and
- narrow mechanical `docs` or formatting fixes gated by `tillr-gate` and `vantage-check`.

Because `tillr` backends are adapter-neutral (`run-pi`, `run-claude`, `run-agy`, `run-muse`, or any custom adapter honoring the `tillr-run` contract), operators can bind these seats (and planned `seat_subagents` roles under [`D-PSS7`](./tillr-plan-step-and-seat-selection.md#D-PSS7)) to a local model endpoint or a low-cost hosted model inside their personal seat profile with zero core changes beyond two guardrails ([`D-AMR5`](#D-AMR5)):

1. **Mechanical-lane scope boundary:** A backend marked `"tier": "mechanical"` in policy may only be assigned to `read_only_seats`, planned `seat_subagents` read-only roles (`scout`, wired once `subagent-policy-and-enforcement` lands under [`D-PSS7`](./tillr-plan-step-and-seat-selection.md#D-PSS7)), or attempt-1 rungs of a `seat_cascades` entry (never as the sole backend for `design`, `plan`, or `review`). `Policy.Check` enforces this at startup.
2. **Same failure and quota contract:** A local endpoint is subject to the exact same timeout, liveness, and `AttemptInfrastructure` rules as a cloud provider; it never bypasses `tillr-gate` or `postGateReview`.

---

## 4. Relationship to existing designs and non-goals

### Relationship to sibling designs

- **[Proportionate ceremony and drain velocity](./proportionate-ceremony-and-drain-velocity.md):** Orthogonal and complementary. Proportionate ceremony decides *how much workflow and post-gate review* an item gets (`fast`, `standard`, `design`) with zero upfront LLM judges. This design decides *which model tier runs each attempt, how prompt caches stay warm across turns, and how seats degrade under quota or provider pressure*. Bounded `fast` items never trigger cross-family critique fanout.
- **[Drain seat profiles](./tillr-seat-profiles.md) and [Automatic seat-profile switching](../reference/tillr-quota-profile-switching.md):** Seat profiles remain the personal, per-user storage unit (`~/.config/tillr/backend-policy.<name>.json`) validated at startup and pass boundaries. `seat_cascades`, `seat_fallbacks`, and `family` tags are optional additive fields inside the same profile schema; existing profiles load unchanged.
- **[Plan step and seat selection](./tillr-plan-step-and-seat-selection.md):** In-session subagents (`scout`, mini `worker`, one-shot `oracle` advisor) handle *intra-attempt* delegation inside one warm builder run. Attempt-based cascade handles *inter-attempt* escalation after a full candidate fails deterministic pre-gate or verification. Both share `tillr-run`'s child-session usage telemetry.

### Non-goals

- **No upfront LLM or neural router node** before `build` (no ModernBERT service, no learned classifier inside `tillr-drain`).
- **No provider-specific logic in `tillr` core.** Family labels, quota commands, and model names live strictly in per-user seat profiles.
- **No persistent trace database.** `tillr-trace` remains read-only over `.tillr/state.db` and run artifacts (`tools/tillr-trace/README.md`).
- **No silent suppression of alarms.** Even if health-aware fallback is approved in [`OQ-AMR2`](#OQ-AMR2), provider outages continue raising visible alarms in `tillr view alarms`.
- **No automatic edits to personal profile files.** `tillr-trace tuning` reports evidence; humans (or explicit profile edits) update policy files.

---

## 5. Operational invariants, defaults, failure modes, and done state

### Degenerate inputs and backward compatibility

- **Existing profiles without new fields:** A policy file that omits `seat_cascades`, `seat_fallbacks`, `family`, `require_distinct_review_family`, and `cache_policy` loads with identical behavior to `30037513` (single backend per seat, whole-profile switching only).
- **Zero-token or unrecorded runs:** Runs whose logs lack `cache_read`/`cache_write` counters report `cache_hit_rate: null` and `cold_rebill_tokens: null` in `tillr-trace` rather than `0` (distinguishing unrecorded telemetry from a `0%` hit rate).
- **Empty or single-element cascade/fallback lists:** `Policy.Check` rejects an empty `seat_cascades.<seat>` or `seat_fallbacks.<seat>` array (use omission instead) and rejects duplicate backends or non-monotonic `from_attempt` values.
- **All fallbacks exhausted:** When every entry in `seat_fallbacks.<seat>` is quota-closed (or unhealthy if [`OQ-AMR2`](#OQ-AMR2) allows health fallback), the seat holds on its primary backend and raises the existing `backend-window` or `backend-closed` alarm.

### Concurrency, ordering, triggers, and single writer

- **Pure routing decision vs. effectful shell:** One pure function `ResolveSeatRoute(policy, seat, attempt, sessionCacheState, quotaState, healthState, now)` computes `(backend, effort, routingRule, cacheDecision, fallbackReason)`. The effectful drain shell persists `drain.started`, `drain.route-escalated`, or `drain.route-fallback` inside the existing single-writer dispatch transaction in `.tillr/state.db`.
- **Triggers:** Policy validation runs at startup (`tillr-drain loop`, `tillr-drain loop --check`) and on pass-boundary reload (`RefreshPolicyWithStore`). Routing evaluation runs synchronously once per dispatch decision. `tillr-trace tuning` runs strictly on operator demand.
- **Idempotency on restart:** Because `drain.started` records the resolved `(backend, effort, routing_rule, cache_decision)` for each `run_id`, restarting `tillr-drain` mid-run never re-routes an active process.

### Defaults (with units)

| Knob | Default | Unit | Notes |
| :--- | :--- | :--- | :--- |
| `cache_policy.sticky_min_tokens` | `25000` | tokens | Minimum warm prefix before cache-stickiness applies |
| `cache_policy.ttl_seconds` | `300` | seconds | Provider prompt-cache expiry window (5 minutes) |
| `seat_cascades` max rungs | `3` | rungs per seat | Enforced by `Policy.Check` |
| `health_fallback.error_threshold` | `3` | consecutive provider errors | Applies only if [`OQ-AMR2`](#OQ-AMR2) selects Option B |
| `health_fallback.window_seconds` | `600` | seconds | Rolling error window (10 minutes); applies only under [`OQ-AMR2`](#OQ-AMR2) Option B |
| `tillr-trace tuning` default window | `200` | terminal items | Overridable via `--limit` or `--since` |
| `tillr-trace tuning` minimum bucket size | `5` | items | Suppresses noisy single-item buckets |

### Forbidden behavior

- **Never add an upfront LLM router or classifier call** before `build`.
- **Never transfer one harness's session ID or transcript** to a different `(backend, route)`.
- **Never let a read-only critic or verifier take over** the builder's root session.
- **Never hide a backend outage** behind a fallback without emitting an alarm and fallback event.
- **Never auto-mutate a user's profile file** on disk.

### Observable done state

1. `tillr-trace cost` and `tillr-trace audit <run-id>` display prompt-cache hit rate, cold-prefix re-bill counts/tokens, and spend broken down by `routing_rule`.
2. A returned `build` session with a warm prefix (`>= 25000` tokens within `300` seconds) keeps its root model across gate/critique revision turns and records `cache_decision: "kept-warm"`.
3. Under a configured `seat_cascades` policy (if [`OQ-AMR1`](#OQ-AMR1) approves), attempt 1 runs on the fast backend and lands without escalating when pre-gate passes; on gate/verifier refusal, attempt 2 escalates automatically and emits `drain.route-escalated`.
4. Under a configured `seat_fallbacks` policy, exhausting one seat's quota pool degrades only the affected seat(s), emits `drain.route-fallback`, leaves unaffected seats untouched, and returns to the primary backend after a fresh post-reset quota reading.
5. `tillr-trace tuning` prints a wheel-spin and cache-efficiency table from `.tillr/state.db` in read-only mode with zero store writes.

---

## 6. Open questions

1. 💬 **OQ-AMR1: Should `tillr` allow automatic builder-tier escalation on verification/gate refusals — via opt-in `seat_cascades` and/or converging pre-breaker `build -> tricky` promotion (`TILLR-340`) — narrowing `R-BP2`, [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5), and (if past 4 attempts) [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)?**

   Settled ruling [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) (resting on owner ruling `R-BP2` in [`tillr-closed-backend-probe.md#decision-ledger`](./tillr-closed-backend-probe.md#decision-ledger)) removed automatic seat escalation (`Policy.CheckEscalate` rejects non-empty `escalate` lists), and [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5) sets the per-item circuit breaker at 4 failed attempts or 15M cumulative tokens escalating to the whale. Both `seat_cascades` ([Section 3.2](#32-attempt-based-cascade-escalate-on-failure-not-upfront)) and filed request `TILLR-340` keep `OBSTACLE: seat` routed to `design`, but propose automatic stronger-tier escalation after real gate or verifier refusals:

   - **Option A (allow opt-in `seat_cascades` and converging `build -> tricky` inside the 4-attempt breaker):** Enable bounded (max 3 rungs) profile `seat_cascades` and/or once-only `build -> tricky` promotion on the final pre-breaker attempt when consecutive late refusals strictly decrease unmet criteria or failing checks (when `Policy.Seats["tricky"]` maps to a distinct open backend); keep `OBSTACLE: seat` routed to `design` and keep [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)'s 4-failed-attempt and 15M-token ceilings unchanged.
   - **Option B (converging `build -> tricky` only, inside the 4-attempt breaker — no general `seat_cascades`):** Keep fixed single-backend seats by default, but narrow [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) solely to dispatch attempt 4 on `tricky` once when consecutive late `build` attempts are strictly converging; non-converging items halt on `build`, and [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)'s 4-attempt and 15M-token ceilings remain unchanged.
   - **Option C (converging `build -> tricky` as a 5th attempt — narrows [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) and [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)):** Allow one extra converging `tricky` attempt (attempt 5) after 4 failed `build` attempts before tripping `retry-circuit-breaker` to the whale, preserving the 15M-token ceiling. Trade-off: relaxes [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)'s 4-failed-attempt ceiling and [Operating rulings Section 1.8](../reference/operating-rulings.md#18-hard-three-attempt-ceiling-and-idle-timer-spin-down) by one attempt for converging items.
   - **Option D (preserve strict `R-BP2`, [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5), and [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)):** Keep one fixed model per seat across all attempts with zero automatic `build -> tricky` promotion, close `TILLR-340`, let the 4-attempt breaker escalate to the whale (which can explicitly re-seat to `tricky` via `EditItem` / retry or split under [Operating rulings Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)), and rely solely on in-session `scout`/`worker` subagents for cost tiering.

   <!-- vantage: question id=OQ-AMR1 leaning="Option A: bounded verification-triggered escalation (including converging build -> tricky inside the 4-attempt breaker) captures Cascade and TILLR-340 recovery wins using real gate/judge verdicts without relaxing OQ-QB5's 4-attempt or 15M-token ceilings or altering OBSTACLE: seat routing." -->

   _Leaning:_ Option A: bounded verification-triggered escalation (including converging `build -> tricky` inside the 4-attempt breaker) captures both Cascade's cost savings and `TILLR-340`'s late-attempt recovery using real gate/judge verdicts, with zero upfront LLM judge, without relaxing [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5)'s 4-attempt or 15M-token ceilings, and while keeping structural `OBSTACLE: seat` routed to `design`.

   **Answer:**
   > _(empty, fill in when decided)_

2. 💬 **OQ-AMR2: Should `seat_fallbacks` stay strictly quota-only (`D-JL24`), or also allow opt-in health-aware degradation on provider outages?**

   Under [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27), provider or infrastructure errors hold the backend closed and raise an alarm rather than failing over. Per-seat `seat_fallbacks` can improve on whole-profile switching for quota closures either way, but provider 5xx/capacity spikes during long unattended drains raise a direct policy choice.

   - **Option A (quota-only `seat_fallbacks`, preserving [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)):** Fail over per seat only on verified quota closures; provider errors keep holding and alarming.
   - **Option B (opt-in health-aware fallback with mandatory alarm):** Allow profiles to opt into per-seat fallback after `>= 3` consecutive verified provider 5xx/capacity errors within `10` minutes, while still raising the `backend-closed` alarm and logging `drain.route-fallback`.

   <!-- vantage: question id=OQ-AMR2 leaning="Option B: an explicit opt-in health fallback with mandatory alarm and telemetry keeps unattended drains moving through upstream provider outages without hiding defects." -->

   _Leaning:_ Option B: an explicit opt-in health fallback with mandatory alarm and telemetry keeps unattended drains moving through upstream provider outages without hiding defects.

   **Answer:**
   > _(empty, fill in when decided)_

3. 💬 **OQ-AMR3: When a preferred backend reopens after quota reset, should a warm returned worker session finish its revision turn before switching back?**

   Under [`OQ-QPS2`](../reference/tillr-quota-profile-switching.md#3-quota-only-switching-and-timer-free-switch-back), a reopened preferred profile retakes control immediately, causing returned fallback sessions to hit `seat-changed` and start cold. Keeping a warm fallback session (`>= 25000` tokens within `300` seconds) for its current revision turn avoids a full cold-prefix re-bill while all new dispatches switch back immediately.

   - **Option A (keep warm returned sessions for their revision turn):** New items switch back immediately on reopen; returned sessions within the warm cache window finish on their current root model.
   - **Option B (switch immediately for all returned sessions):** Preserve [`OQ-QPS2`](../reference/tillr-quota-profile-switching.md#3-quota-only-switching-and-timer-free-switch-back) verbatim even when it incurs a cold-prefix re-bill.

   <!-- vantage: question id=OQ-AMR3 leaning="Option A: keeping a warm returned session for one revision turn avoids re-billing 25k+ cached tokens while every new dispatch switches back to the preferred backend immediately." -->

   _Leaning:_ Option A: keeping a warm returned session for one revision turn avoids re-billing 25k+ cached tokens while every new dispatch switches back to the preferred backend immediately.

   **Answer:**
   > _(empty, fill in when decided)_

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-AMR1"></a>`D-AMR1` | **Designer's decision; the owner may overturn this.** Preserve warm prompt caches via root-model ownership across gate/verifier/conflict/continuation returns, isolated read-only critics/reviewers, default `cache_policy` thresholds (`sticky_min_tokens: 25000`, `ttl_seconds: 300`; applied only to same-tier revisions and never blocking `seat_cascades` escalations), and read-only `tillr-trace` cache hit rate, cold-prefix re-bill (`null` when unrecorded), and `routing_rule` attribution. **Rejected:** letting critics take over the root conversation or storing a persistent trace index. | 2026-12-09, designer | [Section 3.1](#31-prompt-cache-preservation-and-telemetry), [Section 5](#5-operational-invariants-defaults-failure-modes-and-done-state) | Unbuilt |
| <a id="D-AMR2"></a>`D-AMR2` | **Designer's decision; the owner may overturn this.** Add optional per-seat `seat_fallbacks` evaluated in pure `ResolveSeatRoute` (after `seat_cascades` rung selection when both exist) so verified quota closures degrade only affected seats while preserving `--profiles` compatibility, timer-free reopen, hold-with-alarm when all fallbacks are exhausted, and structured `drain.route-fallback` observability. Health-aware extension remains gated by [`OQ-AMR2`](#OQ-AMR2). **Rejected:** duplicating all 15 seats across profile files for single-seat quota failover or hiding fallbacks without events. | 2026-12-09, designer | [Section 3.4](#34-quota-aware-and-health-aware-unified-policy-degradation), [Section 5](#5-operational-invariants-defaults-failure-modes-and-done-state) | Unbuilt |
| <a id="D-AMR3"></a>`D-AMR3` | **Designer's decision; the owner may overturn this.** Add read-only `tillr-trace tuning` (`mode=ro` over `.tillr/state.db` and run artifacts, default last `200` terminal items or `--since`, minimum bucket size `5`) mining wheel-spin (`>= 3` build attempts) and cache efficiency by category, ceremony, seat, backend, rule, diff shape, and refusal cause, with zero store writes and zero auto-edits to personal profile files. **Rejected:** online learned routers or automatic policy mutation. | 2026-12-09, designer | [Section 3.5](#35-data-driven-rule-tuning-from-statedb-and-tillr-trace), [Section 5](#5-operational-invariants-defaults-failure-modes-and-done-state) | Unbuilt |
| <a id="D-AMR4"></a><a id="OQ-AMR4"></a>`D-AMR4` | **Designer's decision (compacted from [`OQ-AMR4`](#OQ-AMR4) under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** Add optional opaque vendor-neutral `family` string on `run.Backend` plus opt-in `require_distinct_review_family` boolean (default `false`) enforced by `Policy.Check` (emitting a non-blocking advisory note in `tillr drain profile show` when unset), bounding cross-family critique to `standard`/`design` (and envelope-upgraded `fast`) items with warm-root revision returns (`resumed-worker`). **Rejected:** hardcoding vendor names in `tillr` core or breaking single-provider profiles by default. | 2026-12-09, designer | [Section 3.3](#33-cross-family-critique-with-warm-root-revision) | Unbuilt |
| <a id="D-AMR5"></a>`D-AMR5` | **Designer's decision; the owner may overturn this.** Enforce startup mechanical-lane scope boundaries in `Policy.Check`: a backend marked `"tier": "mechanical"` may only bind to `read_only_seats`, planned `seat_subagents` read-only roles (`scout`, [`D-PSS7`](./tillr-plan-step-and-seat-selection.md#D-PSS7)), or attempt-1 rungs of `seat_cascades` (never as the sole backend for `design`, `plan`, or `review`), under the same timeout, liveness, `AttemptInfrastructure`, and gate contract. **Rejected:** exempting local/cheap lanes from `tillr-gate` or `postGateReview`. | 2026-12-09, designer | [Section 3.6](#36-optional-local-or-cheap-model-lane-for-mechanical-steps) | Unbuilt |
| <a id="D-AMR6"></a>`D-AMR6` | **Designer's decision (from the filed-request definition conflict on `TILLR-340`); the owner may overturn this.** Hold automatic converging `build -> tricky` pre-breaker escalation on [`OQ-AMR1`](#OQ-AMR1) rather than unilaterally narrowing `R-BP2`, [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5), or [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5); if authorized, define convergence deterministically from strictly decreasing structured refusal counts (`VerifyFeedback` / `LandingVerdict` unmet criteria, or `RefusalPayload.FailingChecks` when no criterion verdict ran; missing/incomparable counts treated as non-converging), preserve `DefaultCircuitBreakerMaxTokens` (`15_000_000`) and `OBSTACLE: seat -> design`, and keep `Policy.CheckEscalate` refusing deprecated `Policy.Escalate` lists. **Rejected:** silently overturning `R-BP2` or [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5) in a request amendment, or using an unverified prose convergence heuristic. | 2026-12-23, designer | [Section 3.2](#32-attempt-based-cascade-escalate-on-failure-not-upfront) | Unbuilt |
| [`OQ-AMR1`](#OQ-AMR1) | **Open (awaits owner decision).** Whether to allow opt-in, bounded attempt-based `seat_cascades` and/or converging pre-breaker `build -> tricky` seat escalation (`TILLR-340`, inside or past the 4-attempt breaker), narrowing `R-BP2`, [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5), and optionally [`OQ-QB5`](./drain-quota-burn-and-scope-controls.md#OQ-QB5), or keep one fixed model per seat. | Open | [Section 3.2](#32-attempt-based-cascade-escalate-on-failure-not-upfront) | Unbuilt |
| [`OQ-AMR2`](#OQ-AMR2) | **Open (awaits owner decision).** Whether per-seat `seat_fallbacks` stay strictly quota-only (preserving [`D-JL24`](../reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27)) or allow opt-in health-aware fallback on verified provider outages with mandatory alarm. | Open | [Section 3.4](#34-quota-aware-and-health-aware-unified-policy-degradation) | Unbuilt |
| [`OQ-AMR3`](#OQ-AMR3) | **Open (awaits owner decision).** Whether warm returned worker sessions finish their revision turn on quota reopen or switch back immediately under [`OQ-QPS2`](../reference/tillr-quota-profile-switching.md#3-quota-only-switching-and-timer-free-switch-back). | Open | [Section 3.1](#31-prompt-cache-preservation-and-telemetry) | Unbuilt |
