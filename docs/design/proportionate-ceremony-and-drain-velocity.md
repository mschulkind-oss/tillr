---
title: "Proportionate ceremony without upfront judges, and the velocity levers behind it"
status: in-review
stage: DESIGN
updated: 2026-12-22
tags: [design, drain, ceremony, velocity, post-gate-review, scheduling, gate]
summary: "Match workflow and post-gate review ceremony to work size through three tiers (fast, standard, design) without adding an upfront LLM judge, backed by worker self-escalation, a zero-LLM Go diff-envelope guardrail, and four companion drain-velocity levers."
next: "Rule OQ-PCV3 (zero LLM post-gate review vs. one slim diff check on in-envelope fast candidates, narrowing or preserving OQ-RJ2) so the design can move to DECIDED and the companion plan can be expanded into build slices."
vantage:
  status-chip: true
design-audit:
  content-sha256: "33af66a7696d84e268c93f08cf3b62e1775c08c67a2cd0d0d9784fdd5e670b5a"
  open-oqs:
    - OQ-PCV3
---

# Proportionate ceremony without upfront judges, and the velocity levers behind it

**Status:** 2026-12-22. Ceremony tiers, worker self-escalation, and the post-gate diff envelope are unbuilt (`rg -n -i 'fast_envelope' tools config` returns 0 matches on `790a8bf7d38b`). Companion pre-gate deferrals, selective reader reuse, build fast-path, and incremental store/worktree scale repairs partially landed on trunk. Code verified at commit `790a8bf7d38b`.

> **In short.** Applying the same multi-reader review ceremony to a ten-line bug fix and a cross-cutting architecture change slows the drain without making small fixes safer. Right-sizing ceremony requires no upfront LLM judge: trust the filing agent and build worker with clear tier criteria, enforce a zero-LLM mechanical diff envelope in Go after the gate, and pair it with four drain-velocity levers.

**Why it matters.** Today every in-scope `final_merge` candidate outside the `git-lean` charter still pays for parallel post-gate review (PGR) readers (up to four reader families and two fresh sessions each), while single-cause `pack-sync` failures, overlapping module dispatches, and remaining history-scaled store paths compound turnaround time.

**The shape.** Three declared ceremony tiers (`fast`, `standard`, `design`), worker self-escalation (`OBSTACLE: needs-standard` / `OBSTACLE: needs-design`), a pure-Go post-gate diff-envelope guardrail in `tillr-drain` driven by repository-configured bounds, and four companion velocity levers (`pack-sync` auto-repair, CPU-governed pre-gate enforcement with wall-clock telemetry, disjoint-module admission, and remaining store scale).

**Cost.** Adds an explicit `ceremony` field to item filing and store records, introduces a mechanical upgrade path when a `fast` diff exceeds its envelope, and narrows post-gate LLM review on bounded `fast` fixes.

**Start at:** [Section 2](#2-the-three-ceremony-tiers) for the three tiers, then [Section 3](#3-trust-without-an-upfront-judge-self-escalation-and-the-diff-envelope) for the zero-LLM safety guardrail.

**Needs your ruling:** [`OQ-PCV3`](#OQ-PCV3) (narrows or preserves owner ruling [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)). Four engineering defaults ([`D-PCV1`](#D-PCV1), [`D-PCV2`](#D-PCV2), [`D-PCV4`](#D-PCV4), [`D-PCV5`](#D-PCV5)) are settled by the designer under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and remain overturnable by the owner in the [Decision Ledger](#decision-ledger).

**Reads with:** [`proportionate-ceremony-and-drain-velocity-plan.md`](./proportionate-ceremony-and-drain-velocity-plan.md) (the implementation plan seed, waiting on [`OQ-PCV3`](#OQ-PCV3)), [the roadmap](../roadmap.md) (priority placement), [review rules](./tillr-review-rules.md) (settled [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) landing-review scope), [declarative review loops](./declarative-review-loops.md) (target migration of `postgatereview` into declarative `[check]` subtrees), [drain quota-burn and scope controls](./drain-quota-burn-and-scope-controls.md) (built spend-control boundary), [constant-time critical paths](./constant-time-critical-paths.md) (remaining store scaling), and [landing principles](./landing-principles.md) (settled drain and gate invariants).

---

## 1. Thesis and governing principles

Velocity drops when a drain pays architectural review overhead on routine fixes, and safety drops when shortcuts rely on honor-system discipline alone. The natural reflex is to insert an upfront LLM classifier or judge node before every build to decide how much ceremony an item deserves. That reflex points the wrong way: an upfront judge adds latency, burns tokens on every item, and still has to guess before anyone has read the tree.

This design takes the opposite path, governed by four principles:

1. **No upfront LLM ceremony judge.** The actor making the filing or routing decision (the owner, [the whale](../reference/authority-not-approval.md#terms), triage, or the build worker once it inspects the tree) receives the tier criteria directly and chooses a **ceremony tier** *(coined here: one of three declared workflow and review intensities (`fast`, `standard`, `design`) controlling design promotion and post-gate LLM review)*. No separate classifier node runs before build.
2. **Mechanical verification beats upfront guessing.** Safety does not depend on trusting a filing label blindly. After deterministic gate checks pass, `tillr-drain` evaluates a pure-Go **diff envelope** *(coined here: a deterministic, zero-LLM set of path, module, file-count, and test-change bounds checked against `base_sha..head_sha`)* and upgrades any over-envelope `fast` candidate to `standard` review automatically.
3. **Upgrades are never refusals.** Crossing the `fast` diff envelope means the change grew past `fast`, not that the candidate is broken. Under [Landing Principle 1](./landing-principles.md#1-a-refusal-must-be-a-verdict), crossing the envelope routes the candidate into `standard` review rather than failing it or discarding the worker's commit.
4. **Throughput scales across independent work.** Under [Operating Rulings Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency) and [Landing Principle 3](./landing-principles.md#3-gate-what-will-be-the-tip-once), companion velocity levers remove mechanical retry waste, keep pre-gate checks fast, reduce cross-lane rebase churn, and clear store contention without starving idle lanes.

### What exists on HEAD today

On `790a8bf7d38b`, **post-gate review (PGR)** (the read-only LLM review phase executed after deterministic gate checks pass and before `tillr-land` squashes a candidate onto trunk) still runs inside `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), while [declarative review loops](./declarative-review-loops.md) (`DECIDED`) plans its migration into declarative `[check]` subtrees. Its live routing remains path-driven:

- Before classification, `postGateReview` checks `postGateReviewEnabled` (which already bypasses PGR under the `git-lean` charter), fast-fails out-of-fence or empty build candidates (`refuseOutOfFenceCandidate`, `refuseEmptyCandidateDiff`), and replays prior same-head advance receipts (`postGateHistory`).
- `postGateCandidate` collects changed paths across `base_sha..head_sha` and `postgatereview.Classify` in [`tools/tillr-drain/internal/postgatereview/classify.go`](../../tools/tillr-drain/internal/postgatereview/classify.go) delegates to `reviewrules.ClassifyCandidate` in [`tools/tillr/reviewrules/classify.go`](../../tools/tillr/reviewrules/classify.go) (skipping empty diffs, legacy `IsRevertItem` markers, and mechanical companion-plan stamp refreshes).
- `postGateReaders` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) instantiates up to four reader families: `compliance`, `landing`, per-file `plan:<path>`, and per-file `audit:<path>`. Matching `InputKey` fingerprints now reuse prior passes (`reusablePostGateReaders`), and a fresh judge receipt on the landed tree skips `landing` (`skipJudgedLandingReader`).
- `postgatereview.RunReaders` in [`tools/tillr-drain/internal/postgatereview/runner.go`](../../tools/tillr-drain/internal/postgatereview/runner.go) launches pending readers concurrently with `MaxAttempts = 2` fresh sessions per reader. A first-attempt `final_merge` candidate outside `git-lean` can still trigger 3 to 8 LLM sessions across readers and retries, and a bounded single-file bug fix with a regression test still pays for `landing` (and any matched `compliance` rulebooks).
- On the workflow-entry side, `evaluateBuildFastPath` in [`tools/tillr-drain/internal/planner/fast_path.go`](../../tools/tillr-drain/internal/planner/fast_path.go) already skips `scout` and `classify` for anchored/trunk-repair/non-request express items and trivial single-file requests. However, `ClassifyCategory` in [`tools/tillr-item/itemmeta/category.go`](../../tools/tillr-item/itemmeta/category.go) classifies only item category (`fix`, `doc`, `maintenance`, `feature`), and items carry no ceremony tier governing PGR intensity or design promotion (`rg -n -i 'fast_envelope' tools config` returns 0 matches on `790a8bf7d38b`).

---

## 2. The three ceremony tiers

Every queued item runs under one of three ceremony tiers: `fast`, `standard`, or `design`.

| Tier | Intended work | Workflow & design promotion | Post-gate LLM review | Mechanical guardrail |
| :--- | :--- | :--- | :--- | :--- |
| **`fast`** | Bounded bug fix or single-module change with a concrete repro and regression test; zero design, schema, state-machine, or policy edits | Skips `classify`-to-design promotion; runs directly on `build` | Bypasses the multi-reader PGR fanout (`audit`, `compliance`, `plan`, multi-fresh `landing`); exact residual check ruled by [`OQ-PCV3`](#OQ-PCV3) | Pure-Go post-gate diff envelope ([Section 3.3](#33-mechanical-post-gate-diff-envelope)); any breach upgrades to `standard` PGR |
| **`standard`** | Ordinary feature work, multi-file or multi-module changes, refactors, and doc updates without new architectural contracts | Ordinary build/planned workflow; may escalate to `design` only via explicit obstacle or conflict | Standard path-driven PGR (`postgatereview.Classify` and `postGateReaders`) | Existing rulebook and landing-scope classification |
| **`design`** | Architectural changes, new contracts, cross-cutting state machines, or work requiring owner rulings in `docs/design/` | Starts on or promotes to the `design` seat with companion plan and open-question gating | Full PGR including `audit`, `plan`, `compliance`, and `landing` as matched | Existing design-audit and plan-readiness checks |

### Deterministic defaults when `--ceremony` is omitted

Filing commands accept an optional `--ceremony fast|standard|design` flag. Because item path fences were retired in `7d6b63fd` and `normalizeRequest` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) clears `f.Paths = nil` on new requests, `allowed_paths` alone is empty on ordinary request filings. Under [`D-PCV2`](#D-PCV2) (designer's decision, amended 2026-12-22; overturnable by owner), when `--ceremony` is omitted, `tillr-item` extracts candidate target paths deterministically from non-empty `allowed_paths` (when present on synced or generated items), `design_doc` (when set), and concrete repo-relative file paths named in the title and request text (using the same deterministic path-token extraction as `singleConcreteFileTarget` in [`tools/tillr-drain/internal/planner/fast_path.go`](../../tools/tillr-drain/internal/planner/fast_path.go)), with zero LLM calls:

- Items with `seat = design` default to `design`.
- Narrow `fix` items (`fixer-main-*`, `defect-*`, `flaky-*`, `trunk_repair = true`, or `category = fix` items with at least one extracted target path where all extracted paths fall inside at most one configured module/package root and touch zero configured `protected_paths`) infer `fast`.
- Everything else (including unanchored `category = fix` requests with zero extractable paths, `feature`, `maintenance`, `doc`, and any item with `design_doc` set or a protected path extracted) defaults to `standard`.

Explicit `--ceremony` always wins over inference, subject to one static guard: an item whose declared `seat` is `design`, whose `design_doc` is non-empty, or whose declared or extracted target paths include any configured protected path (such as `docs/design/`) cannot be filed as `fast` and is rejected at filing time with a structured CLI error.

---

## 3. Trust without an upfront judge: self-escalation and the diff envelope

Removing an upfront judge works because three lightweight mechanisms reinforce each other in sequence: accurate filing context, worker **self-escalation** *(coined here: a structured worker-emitted obstacle signaling that inspecting the tree revealed scope wider than the item's declared ceremony tier)*, and the mechanical post-gate diff envelope.

```text
  Filing (--ceremony or deterministic default)
        │
        ▼
  Build worker inspects tree
        ├── Scope fits tier ──► Commit & deterministic pre-gate
        │                               │
        │                               ▼
        │                     Pure-Go diff-envelope check (0 LLM calls)
        │                       ├── fast & inside envelope ──► fast PGR path (OQ-PCV3) ──► Land
        │                       └── fast & outside envelope ─► Mechanical upgrade to standard PGR ──► Land
        │
        └── Scope exceeds tier ─► OBSTACLE: needs-standard / needs-design (re-queued once at higher tier)
```

### 3.1 Filing-time declaration and single writer

The item's `ceremony` tier is stored on the item record in SQLite (`items.ceremony`). Only item filing, explicit operator/whale amendment, or a settled self-escalation transition may write `items.ceremony`. Workers never edit the store directly, and no automated path may downgrade an item from `design` to `standard` or from `standard` to `fast`.

### 3.2 Worker-side self-escalation

A filing agent sometimes picks `fast` (or `standard`) before reading the code and discovers a hidden contract, schema change, or cross-module coupling. Rather than forcing the worker to hack around the tier or wait for a post-gate upgrade, the worker brief and `ObstacleRequired` in [`tools/tillr-drain/internal/triage/obstacle.go`](../../tools/tillr-drain/internal/triage/obstacle.go) add two structured obstacles alongside the six existing kinds (`access`, `definition`, `trunk`, `tooling`, `seat`, `owner`), each requiring `EVIDENCE:`:

- `OBSTACLE: needs-standard` (valid only when `ceremony == "fast"`): records the worker's `EVIDENCE:` and promotes the item's tier from `fast` to `standard`, re-queuing it on `build` without discarding committed work.
- `OBSTACLE: needs-design` (valid when `ceremony` is `fast` or `standard`): records `EVIDENCE:` and promotes the item's tier to `design`, routing it onto the existing `conflict-design` / `design` escalation path (never emitting retired `conflict-owner` or `obstacle-owner` holds under [Operating Rulings Section 3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds)).

**Pure decision vs. effectful shell.** A pure routing function under `tools/tillr-drain/internal/` maps `(current_ceremony, obstacle_kind, escalation_count)` to `(next_ceremony, action)`. The effectful settlement shell (`routeObstacle` / `recordObstacleHold` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) and [`tools/tillr-drain/drain/obstacle_hold.go`](../../tools/tillr-drain/drain/obstacle_hold.go)) persists the tier promotion event (`item.ceremony.escalated`), updates `items.ceremony`, and transitions the item state in one transaction.

**Bounded escalation.** An item may self-escalate at most once per item generation per tier step (`fast -> standard` and `standard -> design`). Emitting `OBSTACLE: needs-standard` on an item that is already `standard` or `design` (or repeating `OBSTACLE: needs-design` on a `design` item) is treated as an invalid obstacle and routed to `whale` rather than looping or holding on the owner ([Operating Rulings Section 1.9](../reference/operating-rulings.md#19-spend-circuit-breakers-route-to-the-whale-not-the-owner)).

### 3.3 Mechanical post-gate diff envelope

Inside `postGateReview` ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)), after `postGateReviewEnabled`, `refuseOutOfFenceCandidate`, and `refuseEmptyCandidateDiff`, and before `postgatereview.Classify` and `postGateReaders` run, `tillr-drain` evaluates a pure Go function over the candidate's `base_sha..head_sha` diff whenever `item.ceremony == "fast"`. Zero LLM calls and zero network calls occur during this check. Once [declarative review loops](./declarative-review-loops.md) migrates live PGR into declarative `[check]` subtrees, the same pure envelope evaluator plugs into the `git-lean` domain pack's check-group gate with identical events and semantics.

To keep `tillr` core language-agnostic ([Operating Rulings Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)), the envelope evaluates generic path globs and module-marker filenames declared in `.tillr.toml` under `[ceremony.fast_envelope]` rather than hardcoding Go-only paths in `tillr-drain`. Under [`D-PCV1`](#D-PCV1) (designer's decision; overturnable by owner), a `fast` candidate stays inside its envelope only when **all** of the following hold:

1. **No protected paths touched:** zero changed paths match configured `protected_paths` (in this repository: `docs/design/**`, `**/*.sm`, SQL schema/migration files `**/*.sql`, `config/tillr/**`, and `tools/gate/checks/**`).
2. **File count within ceiling:** total changed files (excluding mechanical mirror files regenerated by `pack-sync`) do not exceed `max_files` (default `6` non-mirror files).
3. **Single module boundary:** all changed program files belong to at most `max_modules` (default `1`) module/package root, determined by nearest configured `module_markers` ancestor (for example `go.mod`, `Cargo.toml`, `package.json`, `pyproject.toml`; non-program edits outside protected paths do not count as a second module).
4. **Regression test present on program edits:** when `require_test_on_program_change` is `true` (default) and at least one file matching configured `program_paths` (in this repository: `tools/**`, `bin/**`) changes, at least one file matching configured `test_paths` (in this repository: `*_test.go`, `tests/**`) also changes in the same candidate diff. If `[ceremony.fast_envelope]` omits `program_paths` or `test_paths` while `require_test_on_program_change` is `true`, non-documentation edits fail closed to a `standard` upgrade rather than bypassing the test check silently.

**When the envelope is breached:**

- `tillr-drain` records a `review.ceremony.upgraded` event naming the exact breached rule(s) and paths (for example, `exceeded_file_limit: 9 > 6`, `touched_protected_path: docs/design/foo.md`, `multiple_modules: tools/tillr, tools/tillr-drain`, or `missing_test_change`).
- `postGateReview` immediately proceeds with the ordinary `standard` classification (`postgatereview.Classify` and `postGateReaders`) for this head.
- The candidate is **not** refused, its commit is preserved, and its gate verdict remains valid.
- If the candidate stays **inside** the envelope, `postGateReview` takes the `fast` review path ruled by [`OQ-PCV3`](#OQ-PCV3) and records `review.ceremony.fast-passed`. Because settled owner ruling [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) (`c92f06c1`, 2026-11-20) requires post-gate landing review on in-scope `tillr` code and [Operating Rulings Section 0.1](../reference/operating-rulings.md#01-correctness-vs-efficiency-seat-routing) reserves strong proof for correctness decisions, whether an in-envelope `fast` candidate skips LLM review completely (narrowing [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)) or keeps one slim diff check (preserving [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)) remains open for owner ruling in [`OQ-PCV3`](#OQ-PCV3).

---

## 4. Companion velocity levers

Cutting unnecessary PGR sessions removes one major bottleneck, while four adjacent mechanical drags still slow the drain. Several pieces of these levers have already landed incrementally on trunk since 2026-12-09; the target behavior below specifies what remains.

### 4.1 Mechanical `pack-sync` auto-repair

Today, `prepareCandidate` in [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go) invokes `StagePackMirror` ([`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go)) to regenerate touched shipped pack mirrors before the gate binds a verdict. Commit `9aa8ff08` expanded `StagePackMirror` to recognize and stage `support.tar.gz` alongside shipped modules, `tools/tillr-loop/`, and `config/tillr/workflows/`, holding `ReasonPackSyncFailed` on preparation errors. However, workers still burn full LLM retry turns when an edited path outside `StagePackMirror`'s filter drifts the pack mirror or when a single-cause `pack-sync` gate failure returns `RefusalGate` to the worker.

**Target behavior:**

- Expand `StagePackMirror` path selection so every pack-mirrored source tree checked by [`tools/gate/checks/pack-sync.json`](../../tools/gate/checks/pack-sync.json) is regenerated mechanically before the gate binds a verdict.
- When `pack-sync` is the **sole** failing check on a candidate (and no other check failed), run loop-owned mirror regeneration and commit the mirror update on the candidate branch without returning the candidate to an LLM worker ([`D-PCV5`](#D-PCV5)).
- **Fail closed:** if mirror regeneration exits non-zero, encounters a broken candidate sync program, or modifies any path outside declared mirror roots, abort auto-repair and hold the item on `pack-sync-failed` (never silently landing a half-synced tree).

### 4.2 CPU-governed pre-gate enforcement and sub-60s wall telemetry

Under [Operating Rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) and [Section 0.3](../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription), gate speed and package deferral are measured and governed strictly in **load-invariant CPU time**. On `790a8bf7d38b`, [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) sets `pre_gate_budget_ms: 120000` (120 seconds CPU budget) and already defers five heavy packages (`tools/tillr-drain/drain`, `tools/tillr-gate/goaffected`, `tools/tillr-gate/shards`, `tools/tillr-item/item`, `tools/tillr/scenario`) plus slow individual tests to post-merge (`8f1ba7f1`, `a7e35c3e`, `da6d233a`, `477902f3`, `18bb7d0f`), while `ResolveDeferredPackages` in [`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go) defers any package whose recorded durations in `tools/go-test-durations.json` exceed `pre_gate_budget_ms`.

**Target behavior:**

- Keep pre-gate package admission strictly governed by load-invariant CPU time (`pre_gate_budget_ms`), keeping over-budget packages mechanically deferred out of full-package pre-gate selection (running targeted changed tests pre-merge and full suites post-merge).
- Track an observational **60-second pre-gate wall-clock target** (`pre_gate_wall_target_ms: 60000`) alongside CPU time without ever failing a candidate gate or imposing an arbitrary short timeout ([Operating Rulings Section 0.4](../reference/operating-rulings.md#04-no-arbitrary-short-timeouts)).
- Emit a structured `gate.pre-gate.budget-breach` **telemetry event** (carrying CPU ms, wall ms, and the slowest check or package for status and Observatory visibility) whenever a pre-gate run exceeds `pre_gate_wall_target_ms`. This event is observational telemetry, not an unowned drain alarm ([Operating Rulings Section 3.10](../reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm)): actionable CPU-budget breaches continue routing through the existing deduplicated `slow-check-*` profiler and repair workflow.

### 4.3 Disjoint-module admission scheduling

When multiple lanes simultaneously edit the same module or package root (in this repository, especially `tools/tillr-drain`), every landing forces sibling lanes to rebase, re-gate, or re-judge. On `790a8bf7d38b`, [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and `dispatchorder.Promote` in [`tools/tillr-drain/internal/dispatchorder/dispatchorder.go`](../../tools/tillr-drain/internal/dispatchorder/dispatchorder.go) order eligible items by priority class (`fixer`, `comment`, `rewrite`, `express`, `ordinary`), rank, dependency inheritance, and stage readiness, with no module-disjoint tie-breaker. Under [Operating Rulings Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency), we never serialize lanes globally or leave an idle lane empty. Instead, the drain planner applies **disjoint-module admission** *(coined here: a soft scheduling preference favoring queued items whose inferred target module/scope does not overlap currently active lanes)*:

- **Pure inference:** for each queued item and each active lane, infer target module/scope root(s) deterministically from the union of delivery-classified `write_paths` (when present), non-empty `allowed_paths` or `shared_paths`, and concrete repo-relative file paths extracted from the item's title and request text (reusing the deterministic path-token extractor from [`fast_path.go`](../../tools/tillr-drain/internal/planner/fast_path.go)), mapped to nearest configured `module_markers` ancestor (or top-level directory prefix when no marker matches), with zero Git or LLM calls. Items with no inferable scope carry an empty set (treated as non-overlapping).
- **Same-band soft tie-breaker, never a hold ([`D-PCV4`](#D-PCV4)):** inside `dispatchorder.Promote`, when selecting the next item for an open ordinary slot, prefer an eligible item whose inferred module set is disjoint from the union of active lanes' inferred modules **only among items in the same priority class, rank band, and readiness tier**. Never invert priority bands ([Operating Rulings Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)) and never weaken same-fork exclusion.
- **Zero idle-lane penalty:** if every eligible queued item in the highest priority band overlaps an active lane's module, dispatch the highest-priority overlapping item immediately. Disjoint-module admission never holds an item out of an idle lane.

### 4.4 Store and worktree scale

Fast review and smart scheduling still stall if the loop itself spends tens of seconds blocked on SQLite locks or bloated worktree scans:

- **Worktree reclamation (landed):** Terminal, parked, and per-node worktree reclamation landed in `5ee7a7ee` and was strengthened by terminal/idle cleanup (`00e78567`), clean idle over-budget eviction (`3dcc9bf6`, `c20a68e6`), green-ref collection (`cb1f72bd`), and warm lane pool removal (`338de00c`).
- **SQLite lock and tick-lag repairs (partially landed):** Principal lock-usage faults (`c0aeaa95`, `52213689`, `ba0854e6`) and incremental drain/store contention fixes (`7d35d9ff` SQLite busy timeout and retries, `7ce7f6e5` slimmer payloads and run-ID index, `c178c18e` scoped indexed reads, `f1097aaf` planner speedup, `c141c07b` active-state hot queries, and `6679c29b` releasing read transactions before disk/PSI work) are already on trunk.
- **Remaining scale work:** Eliminate the remaining history-scaled paths by completing the unbuilt target-architecture slices in [constant-time critical paths](./constant-time-critical-paths.md) (incremental materialized projections, active-set directory index, keyset-paginated Observatory archives, remaining Tier-2 telemetry isolation, and mechanical `EXPLAIN QUERY PLAN` / scale-invariance guards), coordinated with [`tillr-storage.md`](./tillr-storage.md) while [`OQ-TS1`](./tillr-storage.md#OQ-TS1) awaits owner ruling.

---

## 5. Operational invariants, failure modes, and observable done state

### Degenerate inputs and edge cases

- **Empty diff:** `refuseEmptyCandidateDiff` in `postGateReview` rejects empty build diffs before classification ([base-replay memo and candidate fast-fail](./base-replay-memo-and-candidate-fast-fail.md#3-mechanical-empty-diff-and-fence-fast-fail-before-judge-or-post-gate-review-d-brf4)), while `postgatereview.Classify` keeps `SkipEmptyDiff` for non-refused empty paths; in both cases the diff-envelope check is a no-op.
- **Legacy revert items:** Automatic post-gate trunk revert was removed under [Operating Rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) (2026-12-22); legacy `IsRevertItem` / `SkipRevert` compatibility in `reviewrules.ClassifyCandidate` continues skipping PGR regardless of ceremony tier if a historical or manual revert item is encountered.
- **Charter-bypassed PGR:** When `postGateReviewEnabled` is `false` (for example under the `git-lean` charter), PGR is already skipped and the diff envelope is a no-op.
- **Doc-only `fast` edits (non-`docs/design/`):** Changes touching only non-protected Markdown (for example `README.md` or `docs/reference/` typo fixes) have zero program paths changed, so the regression-test requirement does not trigger; protected `docs/design/` paths always upgrade to `standard`.
- **Unconfigured `[ceremony.fast_envelope]`:** When a repository omits `[ceremony.fast_envelope]` from `.tillr.toml`, numeric ceilings (`max_files = 6`, `max_modules = 1`, `require_test_on_program_change = true`) and generic `module_markers` (`go.mod`, `Cargo.toml`, `package.json`, `pyproject.toml`) apply by default, and any non-documentation edit fails closed to a `standard` upgrade until `program_paths` and `test_paths` are declared.
- **Omitted `--ceremony` on existing store rows:** Items already in `.tillr/state.db` on ship day with an empty or NULL `ceremony` column are read as `standard` (never auto-downgraded to `fast`, requiring zero destructive migration of historical rows).

### Concurrency, ordering, and triggers

- **Trigger for diff-envelope evaluation:** runs synchronously once per candidate head inside `postGateReview`, immediately after `refuseOutOfFenceCandidate` and `refuseEmptyCandidateDiff` and before `postgatereview.Classify`.
- **Idempotency on restart:** `postGateHistory` already records `postGateRoute` keyed by `(item_id, head_sha)`. A pass replayed after a restart reads the recorded `review.ceremony.upgraded` or `review.ceremony.fast-passed` outcome for `head_sha` and does not re-evaluate or double-upgrade.
- **Single writer per state field:** `items.ceremony` is written only inside item filing, operator/whale amendment, or the drain's single-writer obstacle settlement transaction; `review.ceremony.*` events are written only by `postGateReview`.

### Defaults (with units)

| Knob | Default | Unit | Ruled by |
| :--- | :--- | :--- | :--- |
| `ceremony` (when omitted on existing rows) | `standard` | enum (`fast`, `standard`, `design`) | Fixed for existing rows; new filings via [`D-PCV2`](#D-PCV2) |
| `fast_envelope.max_files` | `6` | changed non-mirror files | [`D-PCV1`](#D-PCV1) |
| `fast_envelope.max_modules` | `1` | distinct configured module/package roots | [`D-PCV1`](#D-PCV1) |
| `fast_envelope.require_test_on_program_change` | `true` | boolean | [`D-PCV1`](#D-PCV1) |
| `pre_gate_budget_ms` | `120000` | milliseconds (CPU) | Existing [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) |
| `pre_gate_wall_target_ms` | `60000` | milliseconds (observational wall telemetry) | [Section 4.2](#42-cpu-governed-pre-gate-enforcement-and-sub-60s-wall-telemetry) |
| `max_self_escalations_per_tier` | `1` | transitions per item generation | [Section 3.2](#32-worker-side-self-escalation) |

### Forbidden behavior

- **Never add an upfront LLM ceremony judge or classifier node** before `build`.
- **Never silently downgrade** an item's ceremony tier (`design -> standard`, `design -> fast`, or `standard -> fast`).
- **Never fail or discard a `fast` candidate** solely because its diff crossed the `fast` envelope; always upgrade it to `standard` PGR.
- **Never fail a candidate gate or shorten worker timeouts** on `pre_gate_wall_target_ms`; admission remains governed by load-invariant CPU time (`pre_gate_budget_ms`).
- **Never leave an idle ordinary lane empty** solely to preserve disjoint-module admission.
- **Never auto-commit non-mirror changes** during mechanical `pack-sync` auto-repair.

### Observable done state

An operator or [the whale](../reference/authority-not-approval.md#terms) can verify every piece directly from CLI output and store events:

1. Filing with `--ceremony fast` shows `ceremony=fast` in item status and `tillr-drain why`.
2. A bounded single-module fix with a regression test stays under `pre_gate_budget_ms` CPU time (and emits no `gate.pre-gate.budget-breach` telemetry under 60 seconds wall time), records `review.ceremony.fast-passed`, and lands without launching `audit`, `compliance`, `plan`, or multi-fresh `landing` readers.
3. A `fast` candidate that edits `docs/design/`, touches two Go modules, exceeds the file limit, or omits test changes records `review.ceremony.upgraded` with the exact breached bound(s) and runs `standard` PGR automatically.
4. A worker emitting `OBSTACLE: needs-design` or `OBSTACLE: needs-standard` promotes the item once and records `item.ceremony.escalated`.
5. A candidate whose only gate failure is `pack-sync` auto-repairs cleanly without burning an LLM retry turn.
6. With two queued items in the same priority band (one overlapping an active lane's module and one disjoint), `tillr-drain` dispatches the disjoint item first and records the selection reason.

---

## 6. Open questions

1. 💬 **OQ-PCV3: What post-gate LLM review runs on an in-envelope `fast` candidate after pre-gate passes?**

   A worker commits a small bug fix with a regression test on a `fast` item. The drain passes pre-gate checks and verifies the diff stays inside the envelope. Today, every in-scope code change still pays for post-gate LLM landing review before merge. Skipping review maximizes speed; keeping one slim check preserves an LLM pass on every code landing.

   - **A - Zero LLM review.** The fix lands as soon as pre-gate and the diff envelope pass.
   - **B - One slim diff check.** One fast read-only session reviews the diff, with no other readers.

   <!-- vantage: question id=OQ-PCV3 leaning="A (Zero LLM review): deterministic pre-gate checks, a required regression test, and the mechanical diff envelope guard small fixes, while any over-envelope change upgrades to standard review." -->

   _Leaning:_ A (Zero LLM review): deterministic pre-gate checks, a required regression test, and the mechanical diff envelope guard small fixes, while any over-envelope change upgrades to standard review.

   **Answer:**
   > _(empty, fill in when decided)_

---

## Decision Ledger

Four engineering defaults originally drafted as [`OQ-PCV1`](#OQ-PCV1), [`OQ-PCV2`](#OQ-PCV2), [`OQ-PCV4`](#OQ-PCV4), and [`OQ-PCV5`](#OQ-PCV5) are settled below as designer's decisions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn any of them. [`OQ-PCV3`](#OQ-PCV3) remains open for owner ruling because Option A narrows settled owner ruling [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2).

| ID | Decision and rejected alternatives | Settled | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PCV1"></a><a id="OQ-PCV1"></a>`D-PCV1` ([`OQ-PCV1`](#OQ-PCV1)) | **Designer's decision (withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** Set strict, repository-configurable `[ceremony.fast_envelope]` defaults: at most `6` changed non-mirror files, at most `1` configured module/package root (`module_markers`), zero edits to configured `protected_paths`, and at least `1` matching `test_paths` change whenever `program_paths` changes (failing closed to `standard` upgrade when `program_paths`/`test_paths` are unconfigured on non-doc edits); any breach mechanically upgrades to `standard` PGR without refusing the candidate. **Rejected:** looser `10`-file / no-test bounds; hardcoding Go-only `go.mod`/`*_test.go` rules inside `tillr-drain` (which violates [Operating Rulings Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)). | 2026-12-09, designer; clarified 2026-12-22, designer | [Section 3.3](#33-mechanical-post-gate-diff-envelope) | Unbuilt |
| <a id="D-PCV2"></a><a id="OQ-PCV2"></a>`D-PCV2` ([`OQ-PCV2`](#OQ-PCV2)) | **Designer's decision (withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** When `--ceremony` is omitted on new filings, infer `design` for `seat = design`, infer `fast` deterministically for narrow `fix` items (`fixer-main-*`, `defect-*`, `flaky-*`, `trunk_repair = true`, or `category = fix` with at least one extracted target path inside a single module and zero protected paths), and default everything else to `standard`. Because `normalizeRequest` clears `f.Paths` after fence retirement (`7d6b63fd`), path extraction reads `allowed_paths`, `design_doc`, and concrete repo-relative path tokens in title and request text (reusing `singleConcreteFileTarget` semantics). Existing store rows with empty/NULL `ceremony` read as `standard`. **Rejected:** defaulting every omitted filing to `standard` (which leaves routine fixes paying full ceremony); relying solely on `allowed_paths` (which is empty on newly filed requests). | 2026-12-09, designer; amended 2026-12-22, designer | [Section 2](#2-the-three-ceremony-tiers) | Unbuilt |
| [`OQ-PCV3`](#OQ-PCV3) | **Open (awaits owner decision).** Whether an in-envelope `fast` candidate lands directly on green deterministic pre-gate (Option A, narrowing [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)) or runs one slim diff-review session (Option B, preserving [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)). | Open | [Section 6](#6-open-questions) | Unbuilt |
| <a id="D-PCV4"></a><a id="OQ-PCV4"></a>`D-PCV4` ([`OQ-PCV4`](#OQ-PCV4)) | **Designer's decision (withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** Apply disjoint-module admission inside `dispatchorder.Promote` as a same-band soft tie-breaker among eligible queued items in the same priority class, rank band, and readiness tier, inferring target modules from `write_paths`, `allowed_paths`/`shared_paths`, and concrete title/request path tokens; never invert priority bands ([Operating Rulings Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)) and never leave an idle lane empty ([Operating Rulings Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency)). **Rejected:** cross-band leapfrogging (which breaks explicit priority ordering), hard per-module serialization (which leaves lanes idle), and `allowed_paths`-only inference. | 2026-12-09, designer; amended 2026-12-22, designer | [Section 4.3](#43-disjoint-module-admission-scheduling) | Unbuilt |
| <a id="D-PCV5"></a><a id="OQ-PCV5"></a>`D-PCV5` ([`OQ-PCV5`](#OQ-PCV5)) | **Designer's decision (withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** Expand pre-gate `StagePackMirror` coverage to every `pack-sync`-checked source tree and mechanically auto-repair single-cause `pack-sync` gate failures without returning the candidate to an LLM worker, failing closed to `pack-sync-failed` if regeneration errors or modifies any non-mirror path ([Landing Principle 9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work)). **Rejected:** pre-gate preparation only (which still burns an LLM retry turn on post-gate `pack-sync` drift). | 2026-12-09, designer | [Section 4.1](#41-mechanical-pack-sync-auto-repair) | Partial (`support.tar.gz` staging landed in `9aa8ff08`; full source-tree coverage and single-cause gate auto-repair unbuilt) |
