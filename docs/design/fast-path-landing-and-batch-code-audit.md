---
title: "Fast landing: avoid predictable collisions, keep routine work light, audit landed batches"
status: accepted
stage: DECIDED
stage-since: 2026-12-24
updated: 2026-12-24
verified: 2026-12-24
verified_commit: 3ec47104c17ce148742dab3c4fcf482b759f0990
tags:
  - tillr
  - drain
  - landing
  - scheduling
  - workflow
  - audit
  - generated-files
summary: "Decided design for four coordinated throughput mechanisms: soft file-disjoint dispatch selection, a single-worker default for routine build work, a fresh read-only code-audit every 10 landed commits, and repo-declared post-rebase regenerators whose outputs are excluded from worker conflict claims and gated before publication."
depends-on:
  - landing-principles.md
  - tillr-conflict-avoidance-and-repair.md
  - periodic-run-efficiency-and-bug-cluster-audits.md
  - ../reference/operating-rulings.md
related:
  - fast-path-landing-and-batch-code-audit-plan.md
vantage:
  status-chip: true
---

# Fast landing: avoid predictable collisions, keep routine work light, audit landed batches

**Status:** 2026-12-24. Decided and mostly built; two corrections to regeneration are still owed, so the stage stays `DECIDED`. Checked against `3ec47104c17ce148742dab3c4fcf482b759f0990`; regeneration was checked again at `6a338865c2c6a0988f758325150ae6beba81547e`.

- **Built:** strict regenerator settings, soft disjoint dispatch, the single-worker default, the ten-commit code-audit, regeneration inside `tillr-land`, derived-path exclusion in the drain's planner, and the drain's answer to `regenerated-tree-ungated`. For that answer, `ProcessSteps.Land` gates the regenerated commit and lands again with `--regenerated-verdict`.
- **Owed, declaration:** `.tillr.toml` declares only `yolo-packs/tillr/**` for `pack-sync`, but the command writes three other tracked outputs. A landing where regeneration changes one of them is refused. [Section 6.1](#61-strict-repository-declaration) gives the full list.
- **Owed, group kill:** the lander stops a regenerator's process group with raw `syscall.Kill` calls, which the repository's `TestNoDirectGroupKillOutsideHelper` forbids. [Section 6.2](#62-regenerate-before-the-final-gate) names the helper to use.

The [build plan](./fast-path-landing-and-batch-code-audit-plan.md#build-state) has the evidence for each task. [Section 2](#2-terms-and-current-seams) describes the tree before the build, at `360b88870e46f4caebefe7ffd7d4639769c66262`.

> **In short.** `tillr-drain` should spend its concurrency on items that are likely to land independently: it predicts a touch-set before dispatch, softly prefers a ready item disjoint from running work, gives routine build items one worker instead of a synchronous judge round-trip, and catches cross-commit defects later in a non-blocking read-only code-audit. `tillr-land` regenerates declared derived files on the rebased tree, then gates that exact tree before publication.

**Why it matters.** Parallel lanes are defeated when several items are dispatched onto the same hot Go or planner files, and synchronous judging adds latency even when a deterministic bugfix has already produced a regression test and passed the fast gate. The missing counterweight is holistic review after landing, not another expensive round-trip on every item.

**The shape.** The four parts share existing boundaries: `internal/pathclaims` and `internal/planner` own collision prediction, `drain` owns workflow and audit scheduling, `settings` owns strict repository config, and `tillr-land` owns regeneration plus publication of the exact gated tree.

**Cost.** Dispatch chooses among ready items instead of serializing every overlap; the audit consumes one detached read-only seat every 10 landed commits; and regeneration adds work only to repositories that declare a regenerator. No mechanism may hold the queue, move the trunk before verification, or permit an ungated generated tree to land.

**Start at** [Section 3](#3-soft-file-disjoint-scheduling) for the throughput mechanism the owner prioritized, then [Section 7](#7-failure-concurrency-and-observability) for the boundaries that keep the fast path safe.

**Needs your ruling:** None. D-FP1 through D-FP12 are settled owner rulings from the request that authorized this document; the plan must not reopen them. D-FP13 and D-FP14 are the designer's, and the owner may overturn them.

**Reads with:** [the companion build plan](./fast-path-landing-and-batch-code-audit-plan.md) (file-level tasks), [landing principles](./landing-principles.md) (safety invariants), and [conflict avoidance and repair](./tillr-conflict-avoidance-and-repair.md) (the existing path-claim and overlap machinery this design extends rather than duplicates).

---

## 1. Problem and goal

The target is approximately six landings in ten minutes under a ready queue of ordinary work. That is a throughput target, not a guarantee: an empty queue, one unavoidable hot-file item, a broken trunk, or a genuinely slow gate can still dominate wall time.

Four costs are addressed together:

1. **Predictable collision cost.** Ready items can name files, packages, documents, or package paths before a lane writes. When two of those predictions overlap a running lane, starting both creates a likely rebase pileup.
2. **Routine workflow cost.** A deterministic build item currently inherits `work-then-judge@v1` in this repository's `[workflows.default]`, so a worker can wait for a synchronous second agent after local regression evidence and the fast gate are already green.
3. **Local-only QA cost.** Per-item tests and review see one candidate, not interactions among several landed commits. A batch view is needed to find cross-commit bugs and architectural drift.
4. **Generated-file collision cost.** Pack mirrors and files produced by `statemap gen` change on behalf of several workers. Treating every generated edit as worker-owned work creates false collisions; treating generation as optional lets stale artifacts land.

These mechanisms are one package because each faster path needs a different safety net: pre-dispatch avoidance reduces rework, the single-worker path keeps the gate, the batch code-audit looks across landings, and regeneration makes derived output deterministic before the final gate.

## 2. Terms and current seams

A **touch-set** is the normalized repository path claim used to compare work. A claim may be exact, directory-shaped, or unknown. An item with no reliable claim is **unanchored**, not collision-free.

A **conflict set** is the touch-set after configured derived paths have been removed. A planner compares conflict sets only; the regenerator owns the removed paths.

A **derived path** is a repository path produced from source by a declared land regenerator. A generated file is not worker-owned even when a worker currently has it modified.

A **code-audit batch** is the immutable trunk range from the last successfully audited commit to a frozen target commit. A **code-audit** is a fresh read-only agent pass over that range plus the landed commit summaries. Read-only here permits filing store items through `tillr-item`; it forbids repository edits and direct SQLite access.

Current code already provides four useful seams:

- `tools/tillr-drain/internal/pathclaims/` derives exact committed, conflict, document, split-part, and delivery-declared claims and expands one-to-one pack companions.
- `tools/tillr-drain/internal/planner/plan.go` builds `LivePaths` and queue-order metadata before deciding items. The old `Contended` helper can describe overlaps, but production currently does not use it for a soft dispatch preference.
- `tools/tillr-drain/internal/planner/fast_path.go` already collapses a narrow class of trivial or express work to `single-worker@v1`; the repository's `.tillr.toml` still sets the general `build` default to `work-then-judge@v1`.
- `tools/tillr-drain/internal/auditsched/` already evaluates landing-count triggers for a zero-token bug-class audit. The new code-audit is a distinct paid, detached agent activity; it must not be folded into that deterministic clusterer.

There is no `tools/tillr/config/` package in the current tree. Repository TOML is strictly parsed by `tools/tillr/settings/`; that is the correct config package for this work. The implementation plan follows the tree rather than creating a duplicate config package.

## 3. Soft file-disjoint scheduling

### 3.1 Predict one durable touch-set

Before the first dispatch of an item, the planner derives a touch-set in this precedence order:

1. A committed candidate's exact diff, when one exists.
2. A workflow node's exact `write_scope`, when it is an explicit file set.
3. The delivery classifier's `write_paths`, for a repository delivery.
4. Static document, body-reference, and split-part claims.
5. Concrete file paths from item `allowed_paths`, title, or request words, using the same conservative path parser as the existing fast-path classifier.

Directory and glob fences remain scheduling hints, not exact file claims. The planner may use a directory as a package claim for package-level overlap, but it must never turn an inaccurate declaration into a hard refusal. Duplicate and canonical mirror companions are collapsed.

The planner marks the claim source and confidence in the dispatch decision. A source that disappears, is unreadable, or produces no concrete path leaves the item unanchored. An unanchored item is still eligible; it does not falsely receive a “safe to parallelize” assertion.

### 3.2 Prefer disjoint ready work without re-prioritizing the queue

The dispatch decision is a **soft preference**, not `shared-path-held` and not an arrival lock.

Within one priority class, when a slot opens, the planner considers ready items in queue order and applies these rules:

1. Preserve hard classes: trunk repair and express work keep their existing precedence; blocked, design, backend, capacity, dependency, and exclusive rules still win.
2. Prefer the first ready item whose conflict set is disjoint from every running lane and every earlier dispatch planned in the same pass.
3. If a candidate conflicts, continue scanning the same priority class for a disjoint peer. The skipped item remains `queued`, is not rewritten, and records the planner reason only for observability.
4. If no disjoint peer exists, dispatch the first ready candidate. A colliding item can therefore never starve behind an endless stream of disjoint work.
5. Unknown touch-sets do not collide by assertion. An unknown item may dispatch, but it may not be described as protected by anti-collision scheduling.

Queue rank remains authoritative across distinct priority classes. The preference affects only the choice among otherwise ready peers; it never sends later ordinary work past a trunk fixer, express item, admitted dependency blocker, or a config-protected exclusive task.

### 3.3 Derived paths are not worker conflict claims

Before overlap comparison, every configured derived path is removed from both a ready item's touch-set and a running lane's committed diff claim. Source paths and non-derived generated outputs remain in the set. Removing a derived path from collision accounting is safe only because the regenerator section below writes it deterministically from the rebased source and the final gate sees that output.

## 4. Light `single-worker@v1` pre-land path

The ordinary `build` seat defaults to `single-worker@v1` for a routine item. In this repository that means changing the tracked `workflows.default.build` override from `work-then-judge@v1`; repos that already have no build override retain their implicit single-worker default.

An item is routine when it:

- is a new or directly amendable `build` item;
- has no open design question, dependency ambiguity, unresolved conflict, split/rewrite decision, or active fork-delivery ambiguity;
- does not explicitly select a multi-stage workflow; and
- is expected to land with a failing-to-passing regression test where the change has testable behavior plus a green fast gate.

`design`, `docs`, `plan`, `tricky`, and any explicit `work-then-judge@v1` selection retain synchronous workflow behavior. A normal build failure may later promote to `tricky` through the existing recovery rules; changing the seat is not a reason to weaken the first worker's gate.

The routine worker writes one candidate and ends. There is no n2 “judge and send back” round-trip unless:

- the worker's verdict or fast gate fails;
- review policy independently requests a post-gate reader;
- the item is `tricky`, `design`, or another judged seat; or
- the item explicitly requires a judge workflow.

The gate remains mandatory. The single-worker path shortens orchestration; it never treats a worker self-assertion as proof.

## 5. Every-10-commits code-audit

### 5.1 Durable anchor and trigger

The default code-audit interval is `10` landed trunk commits. The interval is tracked config, with `10` as the default and a strictly positive integer as the accepted override.

The audit state has one durable last-audited trunk SHA and, while running, one frozen target SHA. The last-audited SHA starts at the trunk tip when this feature is enabled; existing history is not scanned merely because a repository upgrades. After each landing, the drain asks `git rev-list --count <last_audited>..<head>`. At `10` or more, it freezes `head` and reserves one audit cycle.

Only one code-audit may be active. While it runs, later landings continue normally and do not queue another agent. The durable anchor advances only after verified completion of the frozen range. If the trunk advances past the frozen target, the next cycle audits from the anchor to the next target when the remaining count reaches `10` again. Overlap does not cause a re-run of the first range.

If a history rewrite takes the last-audited commit off the trunk, the audit re-anchors at its merge base with the trunk, or at the current trunk tip when the two share no commit or the old commit has been pruned. It records the lost anchor, the new anchor, and the trunk tip in one `drain.code-audit-reanchored` event, and retires a failed cycle left open on the lost range. In the second case the commits through that tip stay unaudited, and the event is the record of that gap. Any other Git failure leaves the anchor where it is.

### 5.2 Detached, fresh, read-only auditor

The code-audit is scheduled outside the ordinary and express lane capacities. It is one fresh model session with no resume continuation and no synchronous judge. It receives:

- `git diff --binary <last_audited_sha>..<target_sha>`;
- the ordered commit subjects and bodies in that range; and
- a bounded repository brief naming the design and architectural boundaries it must check.

Its job is to look for real bugs, missed edge cases, invalid invariants, architectural drift, and interactions that no one commit's local test could expose. “Nits,” style preferences, and known failing-worktree noise are not actionable findings.

### 5.3 Filing and deduplication

Before creating an item, the auditor checks recent trunk summaries and open `tillr` items. A finding needs a concrete failure mode, reproduction or evidence path, affected invariant, and acceptance criterion for a follow-up.

For each actionable finding, the auditor calls `tillr-item request` against the repository store. It never opens `.tillr/state.db` directly. Duplicates are attached as evidence to the matching open item when the item CLI supports that update; otherwise the audit records the duplicate in its durable cycle evidence instead of opening a second item.

The auditor has a default cap of `5` new local items per batch so one sweeping review cannot flood the queue. Overflow findings remain in the durable audit evidence and are not silently lost. An empty audit records a verified `no-change` receipt.

Audit timeouts or malformed output alert and remain retryable operationally, but they do not hold landing lanes and do not roll the anchor forward. A rerun is fresh, not a resumed multi-turn chain.

## 6. Land-time derived-file regeneration

### 6.1 Strict repository declaration

A repository may declare ordered regenerators in `.tillr.toml`:

```toml
[[land.regenerators]]
id = "pack-sync"
command = ["just", "pack-sync"]
derived_paths = [
  "yolo-packs/tillr/**",
  "yolo-packs/statemap/files/local/share/statemap/**",
  "tools/tillr/buildstamp/support-revision",
  "tools/tillr/buildstamp/support.tar.gz",
]
timeout = "10m"

[[land.regenerators]]
id = "statemap"
command = ["statemap", "gen", "tools/tillr-land/schema/*.sm"]
derived_paths = [
  "tools/tillr-land/schema/zz_generated_*.go",
  "docs/generated/tillr-land/*.md",
]
timeout = "2m"
```

Every entry requires a unique ID, a non-empty argv array, at least one repository-relative `derived_paths` pattern, and a positive duration. Patterns are relative to the repository and may not name the repository root, escape it, or address a symlinked external path. The config parser rejects unknown keys and malformed values rather than running a partial list.

An entry must declare every tracked path its command can write, including outputs that sit among source files. The `pack-sync` entry above is the complete list for this repository. `Sync` in `tools/tillr/packmirror/packmirror.go` writes the tillr pack, the statemap pack's mirror (`StatemapMirrorRoot`), and two support files that are built into the binaries (`SupportRevisionRelPath` and `SupportArchiveRelPath`). Name the two support files exactly, because the rest of `tools/tillr/buildstamp/` is hand-written source. Do not declare `yolo-packs/statemap/skills/statemap/SKILL.md`, which `pack-sync` only reads.

Regenerators are ordered as declared. This is necessary when one generator consumes another's output. The default list is empty.

### 6.2 Regenerate before the final gate

`tillr-land` owns the effectful regeneration step. For a candidate that must be rebased or squashed onto the current trunk, it prepares an isolated temporary checkout of that exact post-rebase tree, runs each configured command there, and verifies the command's mutations.

A command may change only paths admitted by the union of its declared `derived_paths`. Any source-path edit, undeclared generated path, or non-repository write is a landing refusal with the command ID and paths in its evidence. A process timeout or non-zero exit produces a `regenerator-failed` refusal; a missing executable is an external/tooling fault and does not convict the candidate's source behavior.

Each command runs in its own process group. The lander kills that group on timeout and again after the command exits, so no child can write to the checkout while it is being read. Both kills go through `procgroup.Kill` in `tools/tillr/procgroup/`, never a raw `syscall.Kill` with a negative process ID. That helper refuses to signal group 1 or lower, the lander's own group, or its parent's group.

After all commands succeed, the lander derives a new commit/tree from the generated content. The normal final gate binds to **that** tree. The publication step refuses if the tree passed by the final gate differs from the prepared regenerated tree. This preserves the existing rule that the landed tree is the gated tree.

If a regenerator produces no diff, the candidate's existing tree remains the result. Re-running the sequence on its own result must be idempotent; a second dirty diff is a refused generation failure, not something the lander publishes and asks the next worker to clean.

### 6.3 Conflict-set exclusion is conditional

The planner excludes configured derived paths from worker conflict sets because `tillr-land` now owns them. It does not exclude every generated-looking file, and the source input to a generator remains conflict-relevant.

If regeneration is disabled, malformed, or absent from the loaded trusted config, no derived exclusion applies. A planner and a lander must consume the same settings revision so one side cannot filter a path the other side will not regenerate.

## 7. Failure, concurrency, and observability

### 7.1 Pure decisions and one effectful writer

The planner's pure decisions are touch-set derivation, derived-path filtering, and disjoint candidate selection. Dispatch and lane claim recording are effectful but remain in the existing planner/loop transaction boundary.

The code-audit scheduler decides a frozen range and reservation; the detached audit process alone emits findings and completion evidence. `tillr-item` remains the only item-store mutation interface for the auditor.

The land regenerator's pure plan is the ordered command list plus the permitted output set. `tillr-land` is the only process that mutates the temporary post-rebase tree; the drain may observe or gate it, but it must not hand-edit generated output.

### 7.2 Concurrent landings and audits

Landings are still serialized only by the existing `tillr-land` publication lock. The planner may prepare several disjoint dispatches in one pass. A second landing after the audit reservation does not mutate the frozen range.

A code-audit cycle never takes an ordinary or express lane and never blocks landing. A concurrent audit launch receives the single reservation or yields; it does not start a duplicate paid session. Closing a failed or canceled cycle does not advance the audited anchor.

### 7.3 Observable state

A planner decision records whether anti-collision was considered, the queue item skipped, its contended paths, and the source/confidence of the chosen touch-set. It does not emit an event for every disjoint comparison.

A code-audit cycle records `last_audited_sha`, `target_sha`, `commits_audited`, trigger reason, filed-item IDs, duplicate dispositions, and a `no-change` reason when there are no findings. The drain's status remains unchanged except for one active detached-audit indicator.

A regenerator refusal records its ID, command, timeout or exit state, attempted output paths, and the prepared base/target tree. Sensitive environment values and command substitution must never be included. Successful runs record only configured IDs and the resulting generated paths needed to audit the tree.

## 8. What done looks like

The package is done when all of these observable outcomes hold:

1. With two running items and a ready peer that overlaps one running lane, the planner selects another ready peer whose conflict set is disjoint; if none exists, it dispatches the queue-first item rather than deadlocking.
2. An ordinary deterministic build item defaults to one `single-worker@v1` worker, while an explicit or `tricky`/`design` judge-required item still selects `work-then-judge@v1`.
3. Ten landed commits trigger exactly one fresh detached code-audit over the bounded range. A second trigger while it is active launches nothing, and lanes continue landing.
4. The code-audit can file a crisp follow-up item and deduplicate a repeated finding without editing the checkout.
5. A declared `pack-sync` or `statemap gen` hook runs after rebase, changes only configured derived paths, and the final gate and landing bind to the regenerated tree.
6. A failed command, forbidden output path, or non-idempotent generation moves nothing on the trunk and leaves actionable evidence.
7. Declared generated mirrors no longer make two otherwise disjoint worker claims collide.

## 9. Alternatives considered

### 9.1 Hard shared-path holds

Hard `shared-path-held` scheduling prevents every overlapping launch, but can serialize the queue around broad directory fences, invent a deadlock mover, and reject the owner-approved preference semantics. The existing conflict-avoidance record removed pre-dispatch hard holds for that reason. This design uses a soft selection preference and falls back to queue-first dispatch.

### 9.2 Keep synchronous work-then-judge for every item

Keeping n2 is locally easy and provides an extra opinion on every candidate, but it spends a whole turn and model session on routine work whose regression test and fast gate are deterministic. Keeping the gate and adding the batch code-audit moves cross-cutting review to a smaller number of holistic passes.

### 9.3 Audit via a normal queue item or periodic timer

A normal item consumes lane capacity and delays delivery. A timer alone misses the owner-approved “every N landed commits” boundary. The selected approach reserves a detached audit from the landing-count boundary and uses the existing audit receipt machinery for verified completion.

### 9.4 Regenerate in each worker

Worker-side generation still collides on mirrors, and it gives the worker authority over hand-edited generated output. Running a trusted repo declaration in `tillr-land` after rebase makes the generated result a property of the landing tree, not the worker's patch.

## 10. Non-goals

- A global gate queue, lock, or serialization barrier.
- A guarantee that arbitrary concurrent edits to the same line merge cleanly.
- Static analysis sophisticated enough to predict every path in unconstrained prose.
- Replacing `tillr-gate`, post-gate compliance review, or trunk proof with the batch audit.
- Supporting shell strings in regenerator config; commands are argv arrays with no implicit shell.
- Making every audit finding an item regardless of evidence or deduplication.
- Removing generated outputs from the final gate or landing receipt.

## Decision ledger

| ID | Settled ruling | Source | Applied in |
| :--- | :--- | :--- | :--- |
| D-FP1 | Anti-collision scheduling is a soft disjoint preference within a priority class, never a hard lane hold. | Owner request, 2026-12-24 | [Section 3](#3-soft-file-disjoint-scheduling) |
| D-FP2 | A touch-set comes from committed, explicit, declared, static, then conservative request-derived claims; unknown stays unanchored. | Owner request, 2026-12-24 | [Section 3.1](#31-predict-one-durable-touch-set) |
| D-FP3 | If no disjoint peer exists, dispatch the first ready item so the preference cannot starve a colliding item. | Owner request, 2026-12-24 | [Section 3.2](#32-prefer-disjoint-ready-work-without-re-prioritizing-the-queue) |
| D-FP4 | Routine build items default to `single-worker@v1`; `tricky`, `design`, and explicit judge requirements keep judged workflows. | Owner request, 2026-12-24 | [Section 4](#4-light-single-workerv1-pre-land-path) |
| D-FP5 | The batch code-audit runs after 10 landed trunk commits, with one active detached cycle and no resume ping-pong. | Owner request, 2026-12-24 | [Section 5](#5-every-10-commits-code-audit) |
| D-FP6 | The audited anchor advances only on verified close; a failed audit does not block landings or skip its range. | Owner request, 2026-12-24 | [Section 5.1](#51-durable-anchor-and-trigger) |
| D-FP7 | Code-audit findings are filed through `tillr-item`, deduplicated, and capped at 5 new items per batch. | Owner request, 2026-12-24 | [Section 5.3](#53-filing-and-deduplication) |
| D-FP8 | `[[land.regenerators]]` is the strict, ordered argv config; the empty list is the default. | Owner request, 2026-12-24 | [Section 6.1](#61-strict-repository-declaration) |
| D-FP9 | `tillr-land` is the sole regenerator writer and may change only configured derived paths. | Owner request, 2026-12-24 | [Section 6.2](#62-regenerate-before-the-final-gate) |
| D-FP10 | The exact post-regeneration tree is the tree the final gate binds and the lander publishes. | Owner request, 2026-12-24 | [Section 6.2](#62-regenerate-before-the-final-gate) |
| D-FP11 | Declared derived paths are removed from worker conflict sets only when the matching trusted regenerator config is loaded by planner and lander. | Owner request, 2026-12-24 | [Section 6.3](#63-conflict-set-exclusion-is-conditional) |
| D-FP12 | None of the mechanisms introduces a global queue, a gate lock, direct store access by an agent, or a landing of an ungated generated tree. | Owner request, 2026-12-24 | [Section 7](#7-failure-concurrency-and-observability) |
| D-FP13 | A regenerator declares every tracked path its command can write. For `pack-sync` that is the tillr pack, the statemap pack's mirror, and the two named support files. | Designer, 2026-12-24; the owner may overturn | [Section 6.1](#61-strict-repository-declaration) |
| D-FP14 | The lander kills a regenerator's process group only through `procgroup.Kill`. | Designer, 2026-12-24; the owner may overturn | [Section 6.2](#62-regenerate-before-the-final-gate) |
