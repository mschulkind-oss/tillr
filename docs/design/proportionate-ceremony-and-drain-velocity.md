---
title: "Proportionate ceremony without upfront judges, and the velocity levers behind it"
status: in-review
stage: DESIGN
updated: 2026-12-09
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

**Status:** 2026-12-09. Nothing built. Code verified at commit `e4fba9ee`.

> **In short.** Applying the same multi-reader review ceremony to a ten-line bug fix and a cross-cutting architecture change slows the drain without making small fixes safer. Right-sizing ceremony requires no upfront LLM judge: trust the filing agent and build worker with clear tier criteria, enforce a zero-LLM mechanical diff envelope in Go after the gate, and pair it with four drain-velocity levers.

**Why it matters.** Today every `final_merge` candidate in landing scope pays for parallel post-gate review (PGR) readers (up to four reader families and two fresh sessions each), while forgotten `pack-sync` runs, slow pre-gate packages, overlapping lane dispatches, and store contention compound turnaround time.

**The shape.** Three declared ceremony tiers (`fast`, `standard`, `design`), worker self-escalation (`OBSTACLE: needs-standard` / `OBSTACLE: needs-design`), a pure-Go post-gate diff-envelope guardrail in `tillr-drain` driven by repository-configured bounds, and four companion velocity levers (`pack-sync` auto-repair, sub-60s pre-gate enforcement, disjoint-module admission, and store/worktree scale).

**Cost.** Adds an explicit `ceremony` field to item filing and store records, introduces a mechanical upgrade path when a `fast` diff exceeds its envelope, and narrows post-gate LLM review on bounded `fast` fixes.

**Start at:** [Section 2](#2-the-three-ceremony-tiers) for the three tiers, then [Section 3](#3-trust-without-an-upfront-judge-self-escalation-and-the-diff-envelope) for the zero-LLM safety guardrail.

**Needs your ruling:** [`OQ-PCV3`](#OQ-PCV3) (narrows or preserves owner ruling [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)). Four engineering defaults ([`D-PCV1`](#D-PCV1), [`D-PCV2`](#D-PCV2), [`D-PCV4`](#D-PCV4), [`D-PCV5`](#D-PCV5)) are settled by the designer under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) and remain overturnable by the owner in the [Decision Ledger](#decision-ledger).

**Reads with:** [`proportionate-ceremony-and-drain-velocity-plan.md`](./proportionate-ceremony-and-drain-velocity-plan.md) (the implementation plan seed, waiting on [`OQ-PCV3`](#OQ-PCV3)), [the roadmap](../tillr/roadmap.md) (priority placement), [drain quota-burn and scope controls](./drain-quota-burn-and-scope-controls.md) (companion spend-control boundary), [review rules](./tillr-review-rules.md) (settled [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) landing-review scope), [constant-time critical paths](./constant-time-critical-paths.md) (store and query scaling), and [landing principles](./landing-principles.md) (settled drain and gate invariants).

---

## 1. Thesis and governing principles

Velocity drops when a drain pays architectural review overhead on routine fixes, and safety drops when shortcuts rely on honor-system discipline alone. The natural reflex is to insert an upfront LLM classifier or judge node before every build to decide how much ceremony an item deserves. That reflex points the wrong way: an upfront judge adds latency, burns tokens on every item, and still has to guess before anyone has read the tree.

This design takes the opposite path, governed by four principles:

1. **No upfront LLM ceremony judge.** The actor making the filing or routing decision (the owner, [the whale](../reference/authority-not-approval.md#terms), triage, or the build worker once it inspects the tree) receives the tier criteria directly and chooses a **ceremony tier** *(coined here: one of three declared workflow and review intensities (`fast`, `standard`, `design`) controlling design promotion and post-gate LLM review)*. No separate classifier node runs before build.
2. **Mechanical verification beats upfront guessing.** Safety does not depend on trusting a filing label blindly. After deterministic gate checks pass, `tillr-drain` evaluates a pure-Go **diff envelope** *(coined here: a deterministic, zero-LLM set of path, module, file-count, and test-change bounds checked against `base_sha..head_sha`)* and upgrades any over-envelope `fast` candidate to `standard` review automatically.
3. **Upgrades are never refusals.** Crossing the `fast` diff envelope means the change grew past `fast`, not that the candidate is broken. Under [Landing Principle 1](./landing-principles.md#1-a-refusal-must-be-a-verdict), crossing the envelope routes the candidate into `standard` review rather than failing it or discarding the worker's commit.
4. **Throughput scales across independent work.** Under [Operating Rulings Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency) and [Landing Principle 3](./landing-principles.md#3-gate-what-will-be-the-tip-once), companion velocity levers remove mechanical retry waste, keep pre-gate checks fast, reduce cross-lane rebase churn, and clear store contention without starving idle lanes.

### What exists on HEAD today

On `e4fba9ee`, **post-gate review (PGR)** (the read-only LLM review phase executed after deterministic gate checks pass and before `tillr-land` squashes a candidate onto trunk) runs inside `postGateReview` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go). Its routing is purely path-driven:

- `postGateCandidate` collects changed paths across `base_sha..head_sha` and `postgatereview.Classify` in [`tools/tillr-drain/internal/postgatereview/classify.go`](../../tools/tillr-drain/internal/postgatereview/classify.go) delegates to `reviewrules.ClassifyCandidate` in [`tools/tillr/reviewrules/classify.go`](../../tools/tillr/reviewrules/classify.go) (skipping only empty diffs, automatic reverts, and mechanical companion-plan stamp refreshes).
- `postGateReaders` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) instantiates up to four reader families: `compliance`, `landing`, per-file `plan:<path>`, and per-file `audit:<path>`.
- `postgatereview.RunReaders` in [`tools/tillr-drain/internal/postgatereview/runner.go`](../../tools/tillr-drain/internal/postgatereview/runner.go) launches all triggered readers concurrently with `MaxAttempts = 2` fresh sessions per reader. A single `final_merge` candidate can therefore trigger 3 to 8 LLM sessions across readers and retries, and even a bounded single-file bug fix with a regression test pays for `landing` (and any matched `compliance` rulebooks).
- Meanwhile, `ClassifyCategory` in [`tools/tillr-item/itemmeta/category.go`](../../tools/tillr-item/itemmeta/category.go) classifies item category (`fix`, `doc`, `maintenance`, `feature`) for queue routing and observability, but items carry no ceremony tier governing PGR intensity or design promotion.

---

## 2. The three ceremony tiers

Every queued item runs under one of three ceremony tiers: `fast`, `standard`, or `design`.

| Tier | Intended work | Workflow & design promotion | Post-gate LLM review | Mechanical guardrail |
| :--- | :--- | :--- | :--- | :--- |
| **`fast`** | Bounded bug fix or single-module change with a concrete repro and regression test; zero design, schema, state-machine, or policy edits | Skips `classify`-to-design promotion; runs directly on `build` | Bypasses the multi-reader PGR fanout (`audit`, `compliance`, `plan`, multi-fresh `landing`); exact residual check ruled by [`OQ-PCV3`](#OQ-PCV3) | Pure-Go post-gate diff envelope ([Section 3.3](#33-mechanical-post-gate-diff-envelope)); any breach upgrades to `standard` PGR |
| **`standard`** | Ordinary feature work, multi-file or multi-module changes, refactors, and doc updates without new architectural contracts | Ordinary build/planned workflow; may escalate to `design` only via explicit obstacle or conflict | Standard path-driven PGR (`postgatereview.Classify` and `postGateReaders`) | Existing rulebook and landing-scope classification |
| **`design`** | Architectural changes, new contracts, cross-cutting state machines, or work requiring owner rulings in `docs/design/` | Starts on or promotes to the `design` seat with companion plan and open-question gating | Full PGR including `audit`, `plan`, `compliance`, and `landing` as matched | Existing design-audit and plan-readiness checks |

### Deterministic defaults when `--ceremony` is omitted

Filing commands accept an optional `--ceremony fast|standard|design` flag. Under [`D-PCV2`](#D-PCV2) (designer's decision; overturnable by owner), when `--ceremony` is omitted, `tillr-item` computes a deterministic default from existing item attributes (`category`, `intake_source`, `seat`, `workflow`, and `allowed_paths`) with zero LLM calls: narrow `fix` items (`fixer-main-*`, `defect-*`, `flaky-*`, or `category = fix` whose `allowed_paths` span at most one configured module/package root and touch zero protected paths) infer `fast`, and everything else defaults to `standard`.

Explicit `--ceremony` always wins over inference, subject to one static guard: an item whose declared `seat` is `design` or whose `allowed_paths` include any configured protected path (such as `docs/design/`) cannot be filed as `fast` and is rejected at filing time with a structured CLI error.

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

A filing agent sometimes picks `fast` (or `standard`) before reading the code and discovers a hidden contract, schema change, or cross-module coupling. Rather than forcing the worker to hack around the tier or wait for a post-gate upgrade, the worker brief documents two structured obstacles alongside existing `OBSTACLE:` kinds:

- `OBSTACLE: needs-standard` (valid only when `ceremony == "fast"`): records the worker's `EVIDENCE:` and promotes the item's tier from `fast` to `standard`, re-queuing it on `build` without discarding committed work.
- `OBSTACLE: needs-design` (valid when `ceremony` is `fast` or `standard`): records `EVIDENCE:` and promotes the item's tier to `design`, routing it onto the `design` escalation path.

**Pure decision vs. effectful shell.** A pure routing function maps `(current_ceremony, obstacle_kind, escalation_count)` to `(next_ceremony, action)`. The effectful settlement shell persists the tier promotion event (`item.ceremony.escalated`), updates `items.ceremony`, and transitions the item state in one transaction.

**Bounded escalation.** An item may self-escalate at most once per item generation per tier step (`fast -> standard` and `standard -> design`). Emitting `OBSTACLE: needs-standard` on an item that is already `standard` or `design` (or repeating `OBSTACLE: needs-design` on a `design` item) is treated as an invalid obstacle and routed to `whale` rather than looping.

### 3.3 Mechanical post-gate diff envelope

Inside `postGateReview` ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)), before `postgatereview.Classify` and `postGateReaders` run, `tillr-drain` evaluates a pure Go function over the candidate's `base_sha..head_sha` diff whenever `item.ceremony == "fast"`. Zero LLM calls and zero network calls occur during this check.

To keep `tillr` core language-agnostic ([Operating Rulings Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)), the envelope evaluates generic path globs and module-marker filenames declared in `.tillr.toml` under `[ceremony.fast_envelope]` rather than hardcoding Go-only paths in `tillr-drain`. Under [`D-PCV1`](#D-PCV1) (designer's decision; overturnable by owner), a `fast` candidate stays inside its envelope only when **all** of the following hold:

1. **No protected paths touched:** zero changed paths match configured `protected_paths` (in this repository: `docs/design/**`, `**/*.sm`, SQL schema/migration files `**/*.sql`, `config/tillr/**`, and `tools/gate/checks/**`).
2. **File count within ceiling:** total changed files (excluding mechanical mirror files regenerated by `pack-sync`) do not exceed `max_files` (default `6` non-mirror files).
3. **Single module boundary:** all changed program files belong to at most `max_modules` (default `1`) module/package root, determined by nearest configured `module_markers` ancestor (for example `go.mod`, `Cargo.toml`, `package.json`, `pyproject.toml`; non-program edits outside protected paths do not count as a second module).
4. **Regression test present on program edits:** when `require_test_on_program_change` is `true` (default) and at least one file matching configured `program_paths` (in this repository: `tools/**`, `bin/**`) changes, at least one file matching configured `test_paths` (in this repository: `*_test.go`, `tests/**`) also changes in the same candidate diff.

**When the envelope is breached:**

- `tillr-drain` records a `review.ceremony.upgraded` event naming the exact breached rule(s) and paths (for example, `exceeded_file_limit: 9 > 6`, `touched_protected_path: docs/design/foo.md`, `multiple_modules: tools/tillr, tools/tillr-drain`, or `missing_test_change`).
- `postGateReview` immediately proceeds with the ordinary `standard` classification (`postgatereview.Classify` and `postGateReaders`) for this head.
- The candidate is **not** refused, its commit is preserved, and its gate verdict remains valid.
- If the candidate stays **inside** the envelope, `postGateReview` takes the `fast` review path ruled by [`OQ-PCV3`](#OQ-PCV3) (advancing directly to landing on green deterministic pre-gate, or running one slim diff reader) and records `review.ceremony.fast-passed`.

---

## 4. Companion velocity levers

Cutting unnecessary PGR sessions removes one major bottleneck, but four adjacent mechanical drags still slow the drain. Shipping them as one campaign turns ceremony savings into end-to-end landing velocity.

### 4.1 Mechanical `pack-sync` auto-repair

Today, `prepareCandidate` in [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go) already invokes `StagePackMirror` ([`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go)) to regenerate shipped pack mirrors after the worker's fence check for non-`early` candidates touching `tools/`, `yolo-packs/tillr/files/local/share/tillr/`, or `config/tillr/workflows/`. However, workers still burn full LLM retry turns when `pack-sync` fails during offer checks, when an edited path outside `StagePackMirror`'s narrow path filter (such as `config/tillr/` assets) drifts the pack mirror, or when a `pack-sync` gate refusal returns `RefusalGate` to the worker.

**Target behavior:**

- Expand `StagePackMirror` path selection so every pack-mirrored source tree checked by [`tools/gate/checks/pack-sync.json`](../../tools/gate/checks/pack-sync.json) is regenerated mechanically before the gate binds a verdict.
- When `pack-sync` is the **sole** failing check on a candidate (and no other check failed), run loop-owned mirror regeneration and commit the mirror update on the candidate branch without returning the candidate to an LLM worker ([`D-PCV5`](#D-PCV5)).
- **Fail closed:** if mirror regeneration exits non-zero, encounters a broken candidate sync program, or modifies any path outside declared mirror roots, abort auto-repair and hold the item on `pack-sync-failed` (never silently landing a half-synced tree).

### 4.2 Sub-60s pre-gate enforcement

Under the 2026-12-03 pre-gate budget ruling, [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) already sets `pre_gate_budget_ms: 120000` (120 seconds CPU budget) and `ResolveDeferredPackages` in [`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go) defers over-budget packages (such as `tools/tillr-drain/drain`) to post-merge heavy proofs while running only targeted or under-budget packages pre-merge.

**Target behavior:**

- Enforce a **60-second pre-gate wall-clock target** alongside the existing `120000` ms CPU budget so no ordinary or `fast` candidate waits minutes in pre-gate while an over-budget package slips back in.
- Keep `tools/tillr-drain/drain` and any package whose recorded duration in `tools/go-test-durations.json` exceeds `pre_gate_budget_ms` mechanically deferred out of full-package pre-gate selection (running targeted changed tests pre-merge and full suites post-merge).
- Emit a structured `gate.pre-gate.budget-breach` warning event (visible in status and Observatory) whenever a pre-gate run exceeds 60 seconds wall time, naming the slowest package so regressions are caught before they compound across lanes.

### 4.3 Disjoint-module admission scheduling

When multiple lanes simultaneously edit the same module or package root (in this repository, especially `tools/tillr-drain`), every landing forces sibling lanes to rebase, re-gate, or re-judge. Under [Operating Rulings Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency), we never serialize lanes globally or leave an idle lane empty. Instead, the drain planner applies **disjoint-module admission** *(coined here: a soft scheduling preference favoring queued items whose inferred target module/scope does not overlap currently active lanes)*:

- **Pure inference:** for each queued item and each active lane, infer target module/scope root(s) deterministically from `allowed_paths` using configured `module_markers` (or top-level directory prefixes when no marker is configured) with zero Git or LLM calls. Items with no inferable scope carry an empty set (treated as non-overlapping).
- **Same-band soft tie-breaker, never a hold ([`D-PCV4`](#D-PCV4)):** when selecting the next item for an open ordinary slot, prefer an eligible item whose inferred module set is disjoint from the union of active lanes' inferred modules **only among items in the same priority band**. Never invert priority bands ([Operating Rulings Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)).
- **Zero idle-lane penalty:** if every eligible queued item in the highest priority band overlaps an active lane's module, dispatch the highest-priority overlapping item immediately. Disjoint-module admission never holds an item out of an idle lane.

### 4.4 Store and worktree scale (`0001-scale-1` through `0001-scale-3`, with `TILLR-24` landed)

Fast review and smart scheduling still stall if the loop itself spends tens of seconds blocked on SQLite locks or bloated worktree scans:

- **Worktree reclamation (`TILLR-24`, landed in `5ee7a7ee`):** terminal, parked, and per-node worktrees are now reclaimed under budget, removing unbounded worktree-directory accumulation.
- **Store scale (`0001-scale-1` through `0001-scale-3`):** eliminate the measured 97-second loop tick lag and `SQLITE_BUSY` write contention under concurrent multi-lane load by separating read snapshots from write transactions, tightening lock hold durations in the loop pass, and indexing hot event/item scans, coordinated with [constant-time critical paths](./constant-time-critical-paths.md) and [`tillr-storage.md`](./tillr-storage.md).

---

## 5. Operational invariants, failure modes, and observable done state

### Degenerate inputs and edge cases

- **Empty diff:** `postgatereview.Classify` already skips empty diffs (`SkipEmptyDiff`); the diff-envelope check is a no-op on empty diffs.
- **Automatic reverts:** loop-generated revert items (`IsRevertItem`) continue skipping PGR regardless of ceremony tier.
- **Doc-only `fast` edits (non-`docs/design/`):** changes touching only non-protected Markdown (for example `README.md` or `docs/reference/` typo fixes) have zero program paths changed, so the regression-test requirement does not trigger; protected `docs/design/` paths always upgrade to `standard`.
- **Omitted `--ceremony` on existing store rows:** items already in `.tillr/state.db` on ship day with an empty or NULL `ceremony` column are read as `standard` (never auto-downgraded to `fast`, requiring zero destructive migration of historical rows).

### Concurrency, ordering, and triggers

- **Trigger for diff-envelope evaluation:** runs synchronously once per candidate head inside `postGateReview`, immediately after deterministic gate checks pass and before `postgatereview.Classify`.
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
| `pre_gate_wall_target_ms` | `60000` | milliseconds (wall clock) | [Section 4.2](#42-sub-60s-pre-gate-enforcement) |
| `max_self_escalations_per_tier` | `1` | transitions per item generation | [Section 3.2](#32-worker-side-self-escalation) |

### Forbidden behavior

- **Never add an upfront LLM ceremony judge or classifier node** before `build`.
- **Never silently downgrade** an item's ceremony tier (`design -> standard`, `design -> fast`, or `standard -> fast`).
- **Never fail or discard a `fast` candidate** solely because its diff crossed the `fast` envelope; always upgrade it to `standard` PGR.
- **Never leave an idle ordinary lane empty** solely to preserve disjoint-module admission.
- **Never auto-commit non-mirror changes** during mechanical `pack-sync` auto-repair.

### Observable done state

An operator or [the whale](../reference/authority-not-approval.md#terms) can verify every piece directly from CLI output and store events:

1. Filing with `--ceremony fast` shows `ceremony=fast` in item status and `tillr-drain why`.
2. A bounded single-module fix with a regression test passes pre-gate in under 60 seconds wall time, records `review.ceremony.fast-passed`, and lands without launching `audit`, `compliance`, `plan`, or multi-fresh `landing` readers.
3. A `fast` candidate that edits `docs/design/`, touches two Go modules, exceeds the file limit, or omits test changes records `review.ceremony.upgraded` with the exact breached bound(s) and runs `standard` PGR automatically.
4. A worker emitting `OBSTACLE: needs-design` or `OBSTACLE: needs-standard` promotes the item once and records `item.ceremony.escalated`.
5. A candidate whose only gate failure is `pack-sync` auto-repairs cleanly without burning an LLM retry turn.
6. With two queued items in the same priority band (one overlapping an active lane's module and one disjoint), `tillr-drain` dispatches the disjoint item first and records the selection reason.

---

## 6. Open questions

1. 💬 **OQ-PCV3: On a `fast` candidate that stays inside the diff envelope and passes deterministic pre-gate, what post-gate LLM review runs?**

   Once a `fast` candidate passes deterministic pre-gate checks (including its regression test) and satisfies the diff envelope, it bypasses `audit`, `compliance`, `plan`, and multi-fresh `landing`.

   **Why this needs an owner ruling:** Settled owner ruling [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) (`c92f06c1`, 2026-11-20) establishes that in-scope `tillr` code receives post-gate landing review while only out-of-scope config edits skip landing review. Choosing Option A narrows [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) by carving out bounded `fast` code fixes inside the mechanical diff envelope; choosing Option B preserves at least one LLM landing review per [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2) while still eliminating the multi-reader fanout.

   - **Option A (zero LLM post-gate review; narrows [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)):** Land directly on green deterministic pre-gate plus the required regression test.
   - **Option B (one slim diff check; preserves [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)):** Run a single read-only diff-review session on a cheap/fast model with no `compliance`, `plan`, or `audit` fanout.

   <!-- vantage: question id=OQ-PCV3 leaning="Option A: landing directly on green deterministic pre-gate plus a regression test eliminates the 3-to-8-session PGR bottleneck completely, while the diff envelope mechanically upgrades anything risky to standard PGR." -->

   _Leaning:_ Option A: landing directly on green deterministic pre-gate plus a regression test eliminates the 3-to-8-session PGR bottleneck completely, while the diff envelope mechanically upgrades anything risky to standard PGR.

   **Answer:**
   > _(empty, fill in when decided)_

---

## Decision Ledger

Four engineering defaults originally drafted as [`OQ-PCV1`](#OQ-PCV1), [`OQ-PCV2`](#OQ-PCV2), [`OQ-PCV4`](#OQ-PCV4), and [`OQ-PCV5`](#OQ-PCV5) are settled below as designer's decisions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn any of them. [`OQ-PCV3`](#OQ-PCV3) remains open for owner ruling because Option A narrows settled owner ruling [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2).

| ID | Decision and rejected alternatives | Settled | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PCV1"></a><a id="OQ-PCV1"></a>`D-PCV1` ([`OQ-PCV1`](#OQ-PCV1)) | **Designer's decision (withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** Set strict, repository-configurable `[ceremony.fast_envelope]` defaults: at most `6` changed non-mirror files, at most `1` configured module/package root (`module_markers`), zero edits to configured `protected_paths`, and at least `1` matching `test_paths` change whenever `program_paths` changes; any breach mechanically upgrades to `standard` PGR without refusing the candidate. **Rejected:** looser `10`-file / no-test bounds; hardcoding Go-only `go.mod`/`*_test.go` rules inside `tillr-drain` (which violates [Operating Rulings Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light)). | 2026-12-09, designer | [Section 3.3](#33-mechanical-post-gate-diff-envelope) | Unbuilt |
| <a id="D-PCV2"></a><a id="OQ-PCV2"></a>`D-PCV2` ([`OQ-PCV2`](#OQ-PCV2)) | **Designer's decision (withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** When `--ceremony` is omitted on new filings, infer `fast` deterministically for narrow `fix` items (`fixer-main-*`, `defect-*`, `flaky-*`, or `category = fix` with single-module `allowed_paths` and zero protected paths) and default everything else to `standard`, backed by the mechanical post-gate diff-envelope guardrail. Existing store rows with empty/NULL `ceremony` read as `standard`. **Rejected:** defaulting every omitted filing to `standard` (which leaves routine fixes paying full ceremony until every caller passes `--ceremony fast`). | 2026-12-09, designer | [Section 2](#2-the-three-ceremony-tiers) | Unbuilt |
| [`OQ-PCV3`](#OQ-PCV3) | **Open (awaits owner decision).** Whether an in-envelope `fast` candidate lands directly on green deterministic pre-gate (Option A, narrowing [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)) or runs one slim diff-review session (Option B, preserving [`OQ-RJ2`](./tillr-review-rules.md#OQ-RJ2)). | Open | [Section 6](#6-open-questions) | Unbuilt |
| <a id="D-PCV4"></a><a id="OQ-PCV4"></a>`D-PCV4` ([`OQ-PCV4`](#OQ-PCV4)) | **Designer's decision (withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** Apply disjoint-module admission as a same-band soft tie-breaker among eligible queued items in the same priority band; never invert priority bands ([Operating Rulings Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)) and never leave an idle lane empty ([Operating Rulings Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency)). **Rejected:** cross-band leapfrogging (which breaks explicit priority ordering) and hard per-module serialization (which leaves lanes idle). | 2026-12-09, designer | [Section 4.3](#43-disjoint-module-admission-scheduling) | Unbuilt |
| <a id="D-PCV5"></a><a id="OQ-PCV5"></a>`D-PCV5` ([`OQ-PCV5`](#OQ-PCV5)) | **Designer's decision (withdrawn under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn this).** Expand pre-gate `StagePackMirror` coverage to every `pack-sync`-checked source tree and mechanically auto-repair single-cause `pack-sync` gate failures without returning the candidate to an LLM worker, failing closed to `pack-sync-failed` if regeneration errors or modifies any non-mirror path ([Landing Principle 9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work)). **Rejected:** pre-gate preparation only (which still burns an LLM retry turn on post-gate `pack-sync` drift). | 2026-12-09, designer | [Section 4.1](#41-mechanical-pack-sync-auto-repair) | Unbuilt |
