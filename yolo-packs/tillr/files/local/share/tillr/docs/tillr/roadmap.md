---
title: "Roadmap — tillr"
status: accepted
tags: [roadmap, tillr, drain, gate, observatory]
summary: "The unfinished work on tillr, in the order it should be done and why: a clone that builds and tests, a core that carries only its own code, a gate that names what failed, and the designs behind them."
---

# Roadmap — tillr

> **Delivered copy.** This is `docs/tillr/roadmap.md` from this repository at commit `193e2efd12` (2026-12-08), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/roadmap.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Reconciled:** 2026-12-07, against the tree and `uvx vantage-check index --roadmap docs/tillr/roadmap.md`.

This page holds unfinished work and its order. Each linked design owns its own state, next step
and questions; work with no design has its only home here, with its outcome, reason and
dependencies written under the entry. What is built is described by the references under
[`docs/reference/`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/) and by each module's README, and what changed is in Git history.

Three words recur. A **seat** is a role in an item's workflow (design, build, review), which the
backend policy maps to a model. The **drain** is the loop that plans, runs, gates and lands queued
items ([`tools/tillr-drain`](../../tillr-drain/)). The **gate** is the set of checks a change
passes before and after it lands ([`tools/tillr-gate`](../../tillr-gate/)).

## Ordering basis

The first rule that separates two entries decides. Document order is priority order.

1. **A decision only the owner can make comes before the work it blocks**, because nobody else can
   make it. The decisions are collected under
   [Open decisions that block entries](#open-decisions-that-block-entries).
2. **A defect that stops the running loop, or leaves the trunk red, outranks any build.**
3. **A substrate outranks what sits on it.** A clone that cannot build or test is the lowest
   substrate there is, so that work is first.
4. **Ties break toward the smaller change.**

## Open decisions that block entries

Each question is stated, with its options, in the document that owns it. This list says only
which entry waits. A question that blocks nothing yet is reached through its design's link below.

| Decision | Owner of the question | Blocks |
| :--- | :--- | :--- |
| Releasing queue rescue from the [Icebox](#icebox) ([`OQ-QR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#OQ-QR1)–[`OQ-QR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#OQ-QR3) settled 2026-12-02) | [Queue rescue design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#decision-ledger) | Releasing queue rescue from the [Icebox](#icebox) is itself the owner's step |
| How a fresh clone gets its first proved commit: the build accepts an unproved commit when no proved one exists, the first full-suite pass creates the ref, or the ref is published with the repository | Unfiled; no design owns it yet, and [the build-commit reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-build-commit.md) describes the ref it concerns | Entry 1 |
| Who writes a provisional design, and how it is marked | [`OQ-PD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD1) to [`OQ-PD4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD4) | Entry 49 |
| Which models the held subscription profile uses, and what it does at its reserve | [`OQ-DSP1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md#OQ-DSP1) and [`OQ-DSP2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md#OQ-DSP2) | Entry 59 |
| Projection ownership, high-churn telemetry ring tables, `.tillr/lanes/` directory hygiene, Observatory archive pagination, and `100k`-row scale-guard gate placement | [`OQ-CT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/constant-time-critical-paths.md#OQ-CT1) to [`OQ-CT5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/constant-time-critical-paths.md#OQ-CT5) | Constant-time critical paths (Tier 1–2) |
| Cross-tier telemetry read boundary, terminal grace window, cold archive retention, hot payload compression, and automatic vs manual compaction cadence | [`OQ-TS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#OQ-TS1) to [`OQ-TS5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#OQ-TS5) | Tiered storage and semantic event compaction (Tier 1–2) |
| The watcher's command name, whether a rule may run a probe, and where its episodes live | [`OQ-GW1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW1) to [`OQ-GW3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW3) | The later slices of entry 68 |
| How public releases and the Homebrew formula are published, whether `tillr-pi` ships prebuilt packages, and whether macOS bottles wait on Darwin loop supervision | [`OQ-HI1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/installing-tillr-outside-yolo.md#OQ-HI1) to [`OQ-HI3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/installing-tillr-outside-yolo.md#OQ-HI3) | Slices 2 to 5 of entry 75 |
| Which recorded decisions the owner keeps | [The provenance review](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md) | Nothing is held; a decision overturned there reopens the design that rests on it |
| Ceremony diff-envelope bounds, omitted `--ceremony` default, `fast` post-gate review, disjoint-module admission, and `pack-sync` auto-repair scope | [`OQ-PCV1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md#OQ-PCV1) to [`OQ-PCV5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md#OQ-PCV5) | Proportionate ceremony and drain velocity campaign (below) |

## Urgent: Drain quota-burn and scope controls

Top priority per the owner's 2026-12-07 direction after a scoped drain burned 124.1M tokens across two five-hour quota wipes to land 3 items. Issues 1–4 go first for an external agent to plan and build; Issue 5 (`agy` quota-window detection) stays in the local limited queue until Issues 1–4 are working.

1. [Fix drain quota-burn and scope controls — intake leaks, lane accounting, `design` waste, and retry/silence churn (Issues 1–4)](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls.md) ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls-plan.md), `qb1` through `qb8`, zero open-question waits) — first because a scoped drain cannot safely run on any metered backend while `dispatch_intake_sources` is bypassed by conflicts, `heavy-repair-*`, and alert-filed `"request"` items, `blocked` `conflict-answer@v1` runs escape lane accounting, `rewrite-call`/`ClassifyCategory` escalate mechanical work onto `design`, and unbounded runs/retries burn 84% of tokens with zero landings.

2. [Detect `agy` quota exhaustion and pause on the reset window (Issue 5)](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls.md#7-deferred-work-agy-quota-detection-and-window-pausing) — sequenced strictly after Issues 1–4 land and are verified locally; parses `agy`'s `"Individual quota reached … Resets in …"` error envelope in `AgyDialect` so `tillr-drain` records `backend_windows` and `quota_pauses` instead of classifying exit 3 as `infrastructure`.

3. [Proportionate ceremony without upfront judges, and the velocity levers behind it](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md) ([plan seed](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity-plan.md)): matches workflow and post-gate review ceremony to work size (`fast`, `standard`, `design`) with worker self-escalation and a zero-LLM Go diff-envelope guardrail, paired with mechanical `pack-sync` auto-repair, sub-60s pre-gate enforcement, disjoint-module admission scheduling, and `0001-scale-1` through `0001-scale-3` store scale (`TILLR-24` worktree reclamation already landed in `5ee7a7ee`). Waiting on owner rulings [`OQ-PCV1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md#OQ-PCV1) through [`OQ-PCV5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md#OQ-PCV5).

## Tier 0: Queue, escalation, and graph correctness

Top priority per the owner's 2026-12-04 direction: make sure Tier 0 actually happens — unify every conflict and hold path onto `worker -> designer -> whale -> owner` with live executable handlers, and cut `tillr-drain` over to the graph executor and fog-of-war `graphpolicy` / `graphstore` transformations so design fixups run as normal downstream graph nodes instead of `blocked` side-channels.

1. [The escalation ladder — unified operational ladder and complete state-handler map](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder-plan.md)): adds `waiting_on = "whale"` /
   `conflict-whale`, migrates all 19 `WaitingOn = "owner"` sites in `tools/tillr-drain/drain/`
   (plus 2 in `internal/amendment/`), binds every non-terminal item, conflict, and hold state to a
   live registered executable handler, and enforces the anti-prose-mover invariant in CI (`ecl1`
   through `ecl5`, zero open-question waits).

2. [The item graph is the whole path, and one pure function decides what comes next](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-graph-is-the-path-plan.md)): cuts every item onto the graph
   executor (`single-worker@v1`), separates stated endings from process exceptions, wires the pure
   `graphpolicy` function and `tools/tillr/graphstore` fog-of-war checks into `tillr-drain`, models
   `take-in`, `gate run`, `land attempt`, `rewrite`, and `design answer` fixups as normal
   downstream graph nodes, and deletes the legacy count/hash/hold/failover side-channels (`gp1`
   through `gp9`, zero open-question waits).

3. [Prevent premature lane release and unpinned sibling drops in parallel writer settlement](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/parallel-writer-settlement-ordering.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/parallel-writer-settlement-ordering-plan.md)): fixes three compounding
   parallel write-piece settlement defects (`settleParallelWriters` dead `len(d.Parallel) > 0`
   guard releasing the lane prematurely and emitting duplicate `drain.node-advanced` events,
   `node_runs.outcome = 'passed'` committed before `pinNodeCommit`, and `runJoinStage` silently
   dropping unpinned siblings) that caused intermittent `TestScenarioPieces/claude` partial
   landings under concurrent scenario load (`pws1`, zero open-question waits).

## Tier 0.5: Observatory Control Room (orthogonal `+1` berth)

Promoted per the owner's 2026-12-04 direction to run in parallel alongside Tier 0–2 on a dedicated `+1` ordinary berth (`--lanes 6`) because `tools/tillr-view/web/` and `tools/tillr-view/` do not contend with `tools/tillr-drain/`:

1. [Observatory Control Room: human-first introspection with on-demand drill-down](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-control-room.md):
   top-down redesign of the observatory into a plain-English four-view Control Room (`Pulse`,
   `Queue & Priorities`, `Trunk & Releases`, `Item Story`) backed by Tier 2 implementation
   forensics and four upstream tillr contracts (work category and priority band, per-pass
   slot-capacity attribution, native efficiency and queue-trend rollups, and plain-English reason
   and anomaly translation); [`OQ-OCR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-control-room.md#OQ-OCR1) through
   [`OQ-OCR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-control-room.md#OQ-OCR3) are settled as Option A
   (2026-12-04), ready for implementation planning and build.

## Tier 1–2: Fast tests, caching, and drain decomposition

Second priority (2026-12-03 direction): bring `go-test-tillr-drain` and the fast gate under budget, parallelize and cache test work, and split the drain package into single-job internal packages before general feature work.

1. [Sub-package boundaries and native `t.Parallel()` test isolation for `tools/tillr-drain/drain`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-subpackages-and-parallel-tests.md):
   shrinks `go-test-tillr-drain` below the two-minute pre-gate budget; all open questions
   ([`OQ-DPT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-subpackages-and-parallel-tests.md#OQ-DPT1) through
   [`OQ-DPT3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-subpackages-and-parallel-tests.md#OQ-DPT3) and parent
   [`OQ-DPD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-drain-package-decomposition.md#OQ-DPD1)) are settled and slices
   `dpt-s8b` through `dpt-s8d` are unblocked.

2. [Skipping test work whose result is proved unchanged](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/gate-test-caching.md)
   ([companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/gate-test-caching-plan.md)): content-keyed input digests and read
   sandboxing that eliminate redundant test runs across commits; remaining tasks `gc5`–`gc6` wait
   on zero open questions.

3. [Cutting trunk-conflict cost: stale bases, post-verify repair, pre-gate checks, and shared documents](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-trunk-conflict-cost.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-trunk-conflict-cost-plan.md)): settled under designer's decisions
   [`D-TCC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-trunk-conflict-cost.md#D-TCC1) through
   [`D-TCC4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-trunk-conflict-cost.md#D-TCC4) and
   [`OQ-TCC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-trunk-conflict-cost.md#OQ-TCC1) Option A (`12efcd7a`) from an
   operator request (which the owner may overturn). Task `tcc1` is built on `main` (`95bd48b0`,
   alongside sibling `s4` in `339795ff` and `JudgeReceipt` carry-over in `d24bb8f0`); remaining
   tasks `tcc2` and `tcc3` are unblocked with zero open questions.

4. [Declare `tools/tillr-roll/` in `read_tests` for drain-listing tests under Landlock](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/landlock-drain-listing-edges.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/landlock-drain-listing-edges-plan.md)): adds `tools/tillr-roll/` to
   `read_tests` for `TestSelectionRules`, `TestOverBudgetPackageRunsTargetedTestsPreMerge`, and
   `TestDrainNameParity` in `tools/gate/go-test-edges.json` so narrowed `go-affected --landlock`
   runs can read `tools/tillr-drain`'s local `../tillr-roll` replace target (`ldle1`, zero
   open-question waits).

5. [Isolate `GOCACHE` under Landlock with a read-through overlay so `EACCES` cannot poison shared `modindex` entries](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/landlock-gocache-isolation.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/landlock-gocache-isolation-plan.md)): moves shared `GoCacheDir` from
   `ReadWrite` to `ReadOnly` in `landlock.BuildPolicy`, redirects `GOCACHE` into `<scratch>/go-cache`
   at the `landlock-exec` boundary via `Policy.ChildEnv`, and attaches a stdlib-only
   `tillr-gate gocache-overlay` `GOCACHEPROG` helper so Landlocked test binaries read warm shared
   artifacts without ever writing `permission denied` `modindex` entries into `/home/agent/.cache/go-build`
   (`lgci1`, zero open-question waits).

6. [Deflake drain loop tests that fail under heavy parallel load](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-parallel-loop-test-deflake.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-parallel-loop-test-deflake-plan.md)): reproduces and eliminates
   the parallel `-race` timing dependence (rejected/held candidates and double-counted runs)
   across five `t.Parallel()` tests in `tools/tillr-drain/drain/` without removing parallelism,
   masking with sleeps, or relaxing `TestArchitecture` (`dpl1`, zero open-question waits).

7. [Breaking the drain package into single-job internal packages](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-drain-package-decomposition.md):
   splits `tools/tillr-drain/drain` into single-job internal packages so test packages stay small,
   parallel, and conflict-free (`e11`–`e22`).

7. [Constant-time critical paths across `tillr`: eliminating history-scaled queries, walks, and folds](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/constant-time-critical-paths.md)
   ([plan seed](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/constant-time-critical-paths-plan.md)): complexity audit and target
   architecture moving every hot SQL query, filesystem walk, `/proc` scan, and Git revision walk
   to `O(1)` or `O(delta)` via materialized projections, cursor readers, covering/partial indexes,
   bounded telemetry rings, active-set lane indexing, and Principle Zero `EXPLAIN QUERY PLAN` plus
   `100k`-row scale-invariance guards (waits on [`OQ-CT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/constant-time-critical-paths.md#OQ-CT1)
   through [`OQ-CT5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/constant-time-critical-paths.md#OQ-CT5)).

8. [Tiered storage and semantic event compaction: keeping `state.db` hot without deleting history](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md)
   ([plan seed](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction-plan.md)): splits the monolithic
   `state.db` into three independent tiers (hot operational `state.db` under `50 MB`, separate
   `telemetry.db` with `5m`/`1h`/`1d` rollups, and cold `history.db` terminal item summaries plus
   compressed `.tillr/archive/` bundles), paired with content-addressed `payload_blobs`
   deduplication and a crash-safe five-phase compaction and migration pipeline (waits on
   [`OQ-TS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#OQ-TS1) through
   [`OQ-TS5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#OQ-TS5)).

## Milestone: `statemap` Core Drain Migrations

Ordered immediately after `sm7` in [tillr state machines](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-state-machines.md)
([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-state-machines-plan.md)): once SQLite state-machine triggers and
adjudication are active, migrate the core drain transition routers onto
[`statemap`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap.md) ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-plan.md)) so behavioral
routing is statically verified and compile-time checked instead of living in hand-rolled Go
switches.

1. **Migrate `lane-lease.sm`, `hold-lifecycle.sm`, and `candidate-landing.sm` onto `tools/statemap` (landed):**
   declare each machine as a `.sm` specification under [`tools/tillr-drain/`](../../tillr-drain/),
   generate compile-time-checked Go `Handlers` interfaces and exhaustive `Step()` routers with
   [`tools/statemap`](https://github.com/mschulkind-oss/tillr/blob/main/tools/statemap/), export drift-checked Markdown and Mermaid transition
   tables, and retire the corresponding hand-rolled `if`/`switch` chains.

2. **Migrate the remaining operational control-loop lifecycles (`heavy-proof.sm`, `watch-episode.sm`, and `roll-lifecycle.sm`) onto `tools/statemap`:**
   migrate the trunk-proof and release-mode lifecycle under
   [`tools/tillr-drain/heavy/`](../../tillr-drain/heavy/) and
   [`tools/tillr/heavy/`](../../tillr/heavy/) (`item-request-52605c4fbf`), the alert episode
   lifecycle under [`tools/tillr-watch/`](../../tillr-watch/) and
   [`tools/tillr/watch/`](../../tillr/watch/) (`item-request-54bdeaa679`), and the binary
   roller lifecycle under [`tools/tillr-roll/`](../../tillr-roll/)
   (`item-request-a2c0933859`), all sequenced after the recurring `.sm` drift and switch audit
   (`item-request-11c9023c9c`).

3. **Unify `tools/tillr/statemachine` SQLite DDL and triggers onto `.sm` specs compiled by `tools/statemap`:**
   extend [`tools/statemap/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/statemap/) to compile `.sm` specifications into SQLite
   `CHECK` and `RAISE(ABORT)` trigger DDL, typed Go `Declaration` and router types, and
   drift-checked transition docs for all eight store entities (`item`, `hold`, `lane`, `run`,
   `candidate`, `landing`, `trunk_proof`, and `backend_closure`), retiring the hand-written and
   duplicated `Declared*Machine()` structs across [`tools/tillr/statemachine/`](../../tillr/statemachine/)
   and the utility schema/runtime packages (`item-request-d46dc0960c`, blocked by
   `item-request-11c9023c9c`).

4. **Collapse dual state columns on `runs` and `lanes` onto single state-machine-backed columns:**
   unify `runs.state` / `runs.machine_state` and `lanes.state` / `lanes.retention_state` in
   [`tools/tillr-run/`](../../tillr-run/) onto one canonical `.sm`-backed state column per
   table, retiring the hand-written translation switch and updating all state-partition, drain, and
   observatory readers (`item-request-948b3cdbaa`, blocked by `item-request-11c9023c9c`).

5. **Unify observatory item and node state projections onto one shared contract:**
   consolidate [`tools/tillr-view/`](../../tillr-view/) server-side item projections,
   terminal-state tables, node-run outcome switches, and TypeScript board state constants onto one
   canonical state contract served in the snapshot payload (`item-request-8c471ffcf7`, blocked by
   `item-request-11c9023c9c`).

## Milestone: Token Efficiency & Spend Reduction

Promoted per the owner's 2026-12-07 direction directly after `statemap` core drain migrations to
cut per-run token spend, eliminate duplicate work, and keep expensive seats focused on planning
and judgment:

1. [What a designer reads itself and what goes to scouts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md):
   design and plan sessions use cheap scouts for search. Tasks `rs1`–`rs4` (`D-RD1`–`D-RD5`) are
   built; [`OQ-RD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-RD1)–[`OQ-RD3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-RD3)
   settled under the open-question gate, unblocking remaining enforcement Tasks `rs5` and `rs6`.

2. [Who chooses an item's seat, and what the plan step is for](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md):
   replaces the upfront plan step and the restart after a failed verify
   ([`OQ-PSS3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS3) settled 2026-12-07 on Option B, unblocking `subagent-policy-and-enforcement`).

3. [Planning and model tiering](../design/tillr-planning-node-model-tiering.md): run more build
   items through the planned workflow so cheap models handle bounded mechanical steps and spend
   can be measured cleanly. Ordered after seat selection and designer/plan scouts.

4. **Declared cheap checks that answer a worker inside its offer call before candidate intake**
   ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-offer-checks.md)): settled under
   [`OQ-OCH1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-offer-checks.md#OQ-OCH1) (`tier: "fast"` by default with optional
   `"offer": true | false` overrides).

5. **Shortening verify rounds: cheap checks first, rebase carry-over, and automatic escalation**
   ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/shortening-verify-rounds.md)): settled under designer's decisions
   [`D-VRS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/shortening-verify-rounds.md#D-VRS1) through
   [`D-VRS3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/shortening-verify-rounds.md#D-VRS3); seven follow-on build items (`B1`
   through `B7`) wait on no new open question.

6. [Heading off landing conflicts early and repairing each at the lowest cost](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-conflict-avoidance-and-repair.md):
   Tasks `s1`–`s4` (`5a25a56e`, `1b85946c`, `d41e0ecc`, `339795ff`) and shared-path serialization
   (`36b0afd6`..`55da75f7`, graduated in `1846ee0e`) are built on `main`, `s6` is cancelled under
   [`OQ-CAR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-conflict-avoidance-and-repair.md#OQ-CAR2) Option A, and remaining
   task `s5` (opt-in path-filtered `<lane>/trunk-overlap.json` turn-gap notices under
   [`OQ-CAR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-conflict-avoidance-and-repair.md#OQ-CAR3) Option A) is unblocked
   in the [companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-conflict-avoidance-and-repair-plan.md).

7. [Scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-fixer-scoping-pre-dispatch-and-briefing.md):
   single-cause per-package scoping with empty-log guards and `fixer-package-busy` serialization,
   focused pre-dispatch tip verification, refusal-time splitting of pre-existing and newly-pinned
   cases, bounded cross-fixer brief handoff with narrow reproduction commands, and non-starving
   moving-trunk filing / held-fixer handling. All five tasks (`tfs-s1` through `tfs-s5`,
   `D-TFS1`–`D-TFS5`) in the
   [companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-fixer-scoping-pre-dispatch-and-briefing-plan.md) are built on
   `main` (`91cef49a` with `eb22d116`/`5c2111f9`/`39d308ad`, `27599493`, `49d9c24a`, `c5644e0c`,
   and `264b3c44`), and both documents are stamped `BUILT` (2026-12-08).

## Milestone: Declarative Domain Policy & Core/Git-Landing Separation

Ordered after the `statemap` core drain migrations: tie the remaining core-and-charter separation
units together with declarative domain policy (borrowing Gas City's best ideas without
bi-directional `gc` runtime coupling) so `chart` and other non-Git consumers are first-class
citizens on the same queue-and-graph substrate.

1. [Core and `git-landing` charter separation](../design/tillr-core-and-git-landing.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-core-and-git-landing-plan.md)): complete the remaining units
   (`cg1`–`cg5` [3/6] — charter `finished_by_state` Observatory views, `detail` hook panel,
   `blocked`-item waiting parity, charter `graph_policy` and `workflow-size-budget` hold, and
   `after-completion` hooks).

2. [Declarative domain policy and core-vs.-domain boundary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/declarative-domain-policy.md)
   (backed by [Gas City borrowing research](https://github.com/mschulkind-oss/tillr/blob/main/docs/research/gascity-borrowing.md)):
   umbrella architecture splitting domain-agnostic `tillr` core from Git-landing specifics and
   setting the `.sm` / TOML / JSON three-format contract.

3. [P1: Declarative review and iteration loops](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/declarative-review-loops.md):
   first declarative build after `statemap` core migrations — adds `extends`, `[vars]`,
   compile-time `condition`, layer-shadowed `description_file`, and orchestrator-driven `[check]`
   review-fix subtrees (`0`/`75`/`78`/nonzero exit split) to extract hardcoded post-gate review
   loops from `tools/tillr-drain/drain/`.

4. [P2: Declarative escalation ladders and retry/exhaustion policy](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/declarative-escalation-ladders.md):
   after P1 because it consumes loop stall/failure outcomes — extracts `holdrules.Rules`,
   escalation rung chains, and transient retry `on_exhausted` policies into validated declarative
   config statically verified against `.sm` states and live executable handler registries.

5. [P3: Portable domain packs and no-fork overrides](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/portable-domain-packs.md):
   after P1 and P2 because it bundles charters, loops, ladders, checks, and watch rules into
   `packs.lock`-pinned domain packs with `[[patches.*]]` no-fork overrides and secret-by-pointer
   `credentials.toml`, extracting `git-landing` from core so `chart` ships a clean peer pack.

## Milestone: Operational Audits on `composable-audit-loops` (`tillr-audit`)

Ordered alongside ongoing drain operations on top of the built
[composable audit and meta-loops](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/composable-audit-loops.md)
([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/composable-audit-loops-plan.md)) engine: wire our actual recurring
repository and drain audits onto `tillr-audit` and [`config/tillr/loops/`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/loops/)
so drift and regressions are caught mechanically and linked to deduplicated queue items.

1. **Doc-drift and link/citation audit:** schedule recurring Markdown link, anchor, commit-SHA
   citation, and scratch-path checks on `tillr-audit` with mechanical evidence verification and
   deduplicated follow-up filing (`item-request-2dc0702166`).

2. **State-machine `.sm` drift and hand-rolled switch audit:** schedule recurring `statemap`
   `check` / `export --check` / `gen --check` sweeps and hand-rolled Go switch tracking across core
   drain packages on `tillr-audit` (`item-request-11c9023c9c`).

3. **Slow-check and gate-CPU regression audit:** schedule recurring gate verdict timing and CPU
   regression scans across fast and heavy checks on `tillr-audit` so checks regressing past budget
   are linked or filed automatically (`item-request-dd5e062f0f`).

## 1. A clone that builds and tests

First by rule 3: every other entry is built and verified by someone who starts from a clone.

1. **Establish the first proved commit of a fresh clone.** The README's build command,
   `just tillr-build`, builds from `refs/tillr/green`, the newest commit the full suite has passed
   on. A fresh clone has no such ref, so the documented build fails until the reader sets
   `TILLR_BUILD_UNPROVED`.
   - **Outcome:** a reader who clones the repository and follows the README gets a built tillr
     and a way to run its suites, with no ref created by hand.
   - **Depends on:** [the decision on how the first proved commit is established](#open-decisions-that-block-entries).
   - **Where:** [`README.md`](https://github.com/mschulkind-oss/tillr/blob/main/README.md), [`tests/tillr_build_test.go`](https://github.com/mschulkind-oss/tillr/blob/main/tests/tillr_build_test.go),
     [the build-commit reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-build-commit.md).

2. **Make the test suites independent of the machine.** Second because a suite that is red on a
   clean machine hides every real failure behind it.
   - **Outcome:** every suite passes on a clean machine and in continuous integration, with no
     dependence on the length of a directory path, on a program outside the tree, or on timing.
   - **Known failures:**
     - [`detached_gate_restart_test.go`](../../tillr-drain/drain/detached_gate_restart_test.go)
       races its gate fixture for a process-id file.
     - `TestLandingRollWithFailedStoreMigrationAlarmsAndKeepsOldBuild` in
       [`restart_lost_worker_test.go`](../../tillr-drain/drain/restart_lost_worker_test.go)
       failed once on 2026-11-24 with `database is locked (5) (SQLITE_BUSY)` in its
       `store_event` case while other suites ran beside it, and passed four times run alone
       (`go test ./drain -run TestLandingRollWithFailedStoreMigration -count=4`).
   - **Recovery reference:** [Drain suite trunk recovery](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/drain-suite-trunk-recovery.md)
     documents the hermetic test bundle, lock-safe resets, synchronous cold index loading, and
     proof-diagnostic invariants established by the ten-task recovery from `e3335506f272`.
   - **Depends on:** nothing.

## 2. A core that carries only its own code

Second by rule 3. tillr's core still handles two things that belong to no repository that adopts
it: patch-series forks of an outside tool, and the report format of a judging program that no
longer exists. Both are removed, and the first needs a seam to move behind.

3. [Let a repository declare its own landing steps and item kinds](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-repository-landing-steps-and-item-kinds.md):
   ahead of fork removal (entry 4) and idea-pipeline item kinds (entry 47), which depend on this
   seam so repository-specific landing steps and item kinds live in repository files instead of
   the lander and the drain. Planning and builds wait on the owner's choice of what a repository
   may declare and in which file.

4. **Remove fork handling from the lander and the drain.** The core carries handling for
   patch-series forks of an outside tool that this repository does not own, and it calls a program,
   `bin/pi-forks`, that is not in the tree (`fd pi-forks bin` returns nothing).
   - **Outcome:** none of it remains. A repository that needs such a step declares it through
     entry 3.
   - **Where:**
     - The lander: `fork_rebase.go`, `fork_pin.go` and `fork_cache.go` in
       [`tools/tillr-land/land/`](../../tillr-land/land/), and the check name `fork-build`
       that `landing.go` and `fork_rebase.go` treat specially.
     - The drain: [`forkgate/`](../../tillr-drain/forkgate/) (the `tillr-drain fork-gate` face),
       [`held_fork.go`](../../tillr-drain/remotesync/held_fork.go), and the `.forks/lanes/`
       paths that [`workflow_arguments.go`](../../tillr-drain/workflow/workflow_arguments.go)
       rewrites.
     - The roll tool: the `--pi` option of [tools/tillr-roll](../../tillr-roll/).
   - **Depends on:** entry 3.

5. **Remove the drain's rolling-program protocol.** The drain still parses the report format of a
   judging program that has been retired. Declared checks are the protocol now, and two readers of
   one answer disagree: `goAffectedCheckID` in the drain's `trunk.go` is
   `go-affected/affected-tillr-go-test-packages-pass`, which does not match the declared check id
   `go-affected` ([`go-affected.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-affected.json)).
   - **Outcome:** declared checks are the only protocol, and replay scoping recognizes the
     declared `go-affected` id.
   - **Where:** [`fork_check_triage.go`](../../tillr-drain/remotesync/fork_check_triage.go),
     [`legacy_watches.go`](../../tillr-drain/internal/gatespans/legacy_watches.go),
     `heavy_legacy_progress.go` in
     [`tools/tillr-drain/heavyrun/`](../../tillr-drain/heavyrun/), `runHeavyLegacy` in
     [`heavy_steps.go`](../../tillr-drain/internal/gatespans/heavy_steps.go), and the `go-tool/`,
     `go-substrate/` and `gate-runner/` id prefixes in
     [`replay_go_affected.go`](../../tillr-drain/internal/gatespans/replay_go_affected.go).
   - **Depends on:** nothing. It is behind entry 4 only because both edit the drain's
     heavy-check code and the fork removal deletes more of it.

6. **Give the pi run adapter a compatibility mode.** The adapter
   ([`tools/tillr-run/backends/pi/`](../../tillr-run/backends/pi/)) requires a pi that
   can leave a tool call unanswered and answer it when the session is opened again (a *parked*
   tool call). It asks `pi --features` and
   [refuses](../../tillr-run/backends/pi/README.md#required-pi-features) a pi that does
   not list `parked-tool-calls`. Upstream pi does not list it; the fork
   [mschulkind-oss/tillr-pi](https://github.com/mschulkind-oss/tillr-pi) does, and carries only
   what the adapter requires. The drain's `probePiEndingCapability` asks the same question and
   chooses the report footer for a pi without the feature, a choice the adapter's refusal now
   makes unreachable.
   - **Outcome:** a compatibility mode, chosen deliberately, runs a pi without the feature on
     the report footer and states what is reduced; the refusal stays the default.
   - **Shrink the fork:** every behavior tillr can provide itself leaves the fork, and what
     remains is offered upstream. Three things the adapter uses are in neither upstream pi nor
     the fork, and each needs one of: a named required feature, a replacement inside tillr, or
     a place in the fork.
     - The stop signal: [pausing](../../tillr-run/backends/pi/README.md#pausing-and-continuing)
       sends SIGUSR1 and expects pi to stop at the next gap. A pi without that handler ignores
       it and is killed at the straggler bound. The candidate replacement is tillr stopping the
       worker at a tool-result boundary and reopening the session.
     - The sub-agent extension: the adapter relies on `PI_SUBAGENTS_TEMP_ROOT`, the
       `pi-subagents-v1` marker and `sessionFile` in `status.json`.
     - The background-task extension: [`land.ts`](../../tillr-run/backends/pi/land.ts)
       reads the journal named by `PI_BACKGROUND_TASK_JOURNAL`.
   - **Unverified:** whether upstream pi's `turn_end` event carries the usage fields
     [`extract-report`](../../tillr-run/backends/pi/extract-report) reads.
   - **Also:** [`pi-build-agent-dir`](../../tillr-run/pihelper/build_agent_dir.go), which
     builds the directory pi loads its extensions from, reads three things this repository does
     not have: `yolo-packs/matt/pack.json`, the extensions under `yolo-packs/matt/files/extensions`,
     and `bin/pi-forks.list`. It raises `missing yolo-packs/matt/pack.json on trunk` without the
     first. The outcome includes an agent directory built from what the tree holds.
   - **Depends on:** entry 4 for the fork paths the builder reads.
     [The landing call](../reference/tillr-landing-call.md) owns the call form the features serve.

## 3. A gate that names what failed

Third by rule 2: each of these is a place where a red check costs more than the fault behind it.

- [Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/per-check-targeted-green.md):
  prioritized at the front of section 3 per the owner's 2026-12-01 direction. All four open
  questions ([`OQ-TG1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/per-check-targeted-green.md#OQ-TG1) through
  [`OQ-TG4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/per-check-targeted-green.md#OQ-TG4)) are settled as Option A; slices
  `TG-B1` (`875ca24d`), `TG-B2` (`45345b6b`), `TG-B3` (`fbdc5ed0`), and `TG-B4` (`d461ef57`) are
  built on `main`, and remaining slices `TG-B5` and `TG-B6` are unblocked.

7. **Attribute a red Go suite to its failing tests.** A declared Go suite (the `go-test-*.json`
   files under [`tools/gate/checks/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/)) reports one verdict for a whole
   module.
   - **Outcome:** a red suite names the tests that failed, so a repair item and a replay can
     target them.
   - **Depends on:** nothing.

8. **Replay a change-scope check.** A *change-scope check* compares two commits and so has no
   verdict on a single revision; `tillr-loop replay --only <id>` refuses one for that reason
   ([`tillr-loop`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-loop/)).
   - **Outcome:** a red change-scope check can be replayed on the base, so a failure that is
     already red there is acquitted instead of charged to the change.
   - **Depends on:** nothing.

9. **Say why a fixer's named check could not be judged.** When a named heavy check cannot be
   judged, for example because a tool it declares is missing, the gate log says only
   `could not judge`.
   - **Outcome:** the log names the check, the cause and what would make it judgeable.
   - **Depends on:** nothing.

10. [The gate](../reference/gate.md): graduated to an evergreen reference (`stage: CURRENT`); the
    single classifier of check results, affected-test runtime, `build_tests` narrowing, `SIGQUIT`
    triage, and [`OQ-GR4`](../reference/gate.md#OQ-GR4)–[`OQ-GR7`](../reference/gate.md#OQ-GR7)
    are built, leaving only the unbuilt upstream drift probe
    ([`D-GR12`](../reference/gate.md#D-GR12)).

11. [Repairing a red trunk proof while newer landings advance the trunk](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-repair-on-moving-trunk.md):
    first among these proof and gate designs because unverified input-touch deferrals leave a red
    trunk proof unrepaired while newer landings keep advancing the trunk. The build waits on the
    owner's choice of repair rule.

12. [Catching same-tool documentation and contract regressions in the pre-merge gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/fast-gate-same-tool-proof-misses.md):
    ahead of the larger test-caching and flaky-judgment builds because wiring static documentation
    checks and fast drain contract tests into pre-merge selection is a small change that stops
    landings from turning the trunk proof red in the tool they edited. The build waits on the
    owner's pre-merge gate choice.

14. [Detached trunk proofs across a loop restart](../reference/tillr-restart.md#detached-trunk-proofs-across-a-loop-restart):
    built on `main` in `745c6cba` under the owner's 2026-11-27 Option A ruling
    ([`OQ-TPS1`](../reference/tillr-restart.md#OQ-TPS1)) and graduated into
    [the restart reference](../reference/tillr-restart.md#detached-trunk-proofs-across-a-loop-restart)
    and [the gate reference](../reference/gate.md#after-merge-proof-and-the-green-pointer).

15. Landing velocity: a landing tier that runs before the trunk moves and a rolling tier that runs
    on the trunk, built in shadow first. It has no design document; the gate it would change is
    described in [the gate reference](../reference/gate.md).

16. [A failure is diagnosed, not waited out](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-failure-diagnosis.md): a
    failure is fingerprinted from its own text, and a deterministic one blocks its items on one
    diagnosis ticket. After landing velocity because it reads that tier's results.

17. [The trunk fixer's gate](../reference/gate.md#the-trunk-fixers-gate): the fixer gets the gate any candidate
    gets plus the checks it names. Its fork-release reporting leaves with entry 4.

- *Declared cheap checks inside `offer`* — promoted to [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction) above.

- **An item can land owing a live-environment proof, stay visible until proved, and take its own failure back**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-owed-live-proof.md)): built on `main` across `lp1`–`lp7`
  (`95833c6a`, `90a3e2c8`, `f0adb34e`, `8a66f473`, `1ff0f1d9`, `89f7fd9a`, `8720199b` under
  designer's decisions
  [`OQ-LP1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-owed-live-proof.md#OQ-LP1)–[`OQ-LP3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-owed-live-proof.md#OQ-LP3)
  and [`D-LP1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-owed-live-proof.md#D-LP1)–[`D-LP7`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-owed-live-proof.md#D-LP7),
  which the owner may overturn) and graduated to `CURRENT`. Adds `claim_class: "live-run"`,
  owed-proof surfaces in `tillr-view waiting` and the Web Observatory, declared `tier: "live"`
  checks serialized per environment outside worker lanes with tip coalescing and bisection,
  dependent holding (`blocked_by`) and flagging (`after`), and atomic forward-repair reopen of
  the same item on failure.

- **Test-runner adapters: keeping the gate generic while supporting Go, Node, Rust, and Python**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/test-runner-adapters.md)). Settled under
  [`OQ-TRA1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/test-runner-adapters.md#OQ-TRA1)–[`OQ-TRA3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/test-runner-adapters.md#OQ-TRA3)
  (zero open questions).

- **A passing verifier judgment survives a clean loop rebase onto a newer trunk**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md)): built on `main`
  (`d90a0b77`, `d24bb8f0` under designer's decisions
  [`D-VJR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md#D-VJR1) and
  [`D-VJR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md#D-VJR2) from an operator
  request, which the owner may overturn) and graduated to `CURRENT`. Completed passing
  `JudgeReceipt`s carry over across clean loop rebases via worktree-free `RebasePreservesTree`
  verification so only the gate runs on the rebased candidate.

## 4. A drain that runs unattended

Fourth by rule 2. Each design here removes a way one item's trouble stops the loop or reaches a
person who did not need to be asked.

- [Prevent heavy trunk proof from self-triggering cascading quarantine commits](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-proof-quarantine-cascade.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-proof-quarantine-cascade-plan.md)): skips trunk tips carrying the
  `Tillr-Disabled-By: trunk-proof` trailer in heavy proof scheduling (`heavycadence.CheckDue`,
  `heavycadence.ShouldRun`, and `HeavyRunner.RunAttempt`) and refuses cascading quarantine commits
  or `fixer-main-*` filings in `Loop.landDisabledTests` when `run.TipSHA` already carries that
  trailer, using a recorded commit fact with no cooldown, timer, or counter (`tpqc1`, zero
  open-question waits).

- [Restage or hold instead of looping on gate exit 4 (`--base` not ancestor of `--head`)](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-non-ancestor-precondition.md):
  built on `main` (`5f367f4d`, `29c5d590` under designer's decisions
  [`D-GNA1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-non-ancestor-precondition.md#D-GNA1)–[`D-GNA4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-non-ancestor-precondition.md#D-GNA4)
  from Flapboard TILLR-15, which the owner may overturn) and graduated to `CURRENT`. Closes
  pre-gate ancestry bypasses (`nonLanding`, `BaseRef`, `early`, `fixer`/`remote-sync`, and bound
  `WorkerHeadSHA`/fork/reattach guards) and classifies `tillr-gate` exit `4`
  (`--base must resolve to an ancestor of --head`) as a non-retryable `candidate-record-mismatch`
  fault so off-base candidates replay onto their recorded base where safe or hold on the first
  failure instead of looping on `gate-no-verdict`.

20. [Why the drain cannot yet run a night alone](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/unattended-drain.md): eight structural
    gaps, each with a rule and a permanent scenario. First because the others fill in its rules.
    Its next step is its implementation plan.

22. [Preventative command shims and run boundaries for workers](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-lane-shims.md):
    a worker is stopped before it kills another lane's process, moves a shared ref or runs a
    whole module suite, not after.

23. [One evidence registry, and no whole-suite runs in lanes](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md):
    built and graduated to `CURRENT` (Phases 1–5 built; [`OQ-ER1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)
    Option A closed Phase 6 with registry write authority strictly outside worker runs). The gate,
    the trunk proof, and a worker's brief trust one recorded result instead of running a check
    again, paired with the two-seam whole-suite guardrail (`tillr-gate shards` and the lane `go`
    shim).

24. [Refused pushes](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-refused-push.md): when the remote branch has moved, replay
    unpublished commits onto it instead of holding every later publication.

25. [Shared-path serialization](../reference/tillr-shared-path-serialization.md): exact-file path
    claims, first-write base refresh, `do-it-now` retirement, path-filtered pre-gate mechanical
    rebase, and same-owner examination lease reclamation (pre-dispatch `shared-path-held` holds
    later removed in `f2217ef5`).

26. [Green-trunk worker rebase](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md): built on `main`
    (`wr1`–`wr5` in `edea0bec`, `e05ad7ba`, `734f95c0`, `2473ea72`, `aff5af82` under
    [`OQ-WR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md#OQ-WR3)
    Option A) and graduated to `CURRENT`. Monotonic `<lane>/trunk-green.json` notices,
    preventative lane `git rebase` shim, `tillr-run lane-rebase` (`rebased-base.json` and
    `NodeBaseSHA` mapping), adapter turn-gap hooks, and pre-gate / between-node rebase.

27. *Heading off landing conflicts early and repairing each at the lowest cost* — promoted to
    [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
    above.

28. [A check on a designer's answer to a conflict](../reference/tillr-conflict-answer-check.md): an
    answer that names a symbol or key the tree does not have is caught before it lands.

29. [A probe for a closed backend](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-closed-backend-probe.md): one failed run stops
    closing a backend for every seat until a person probes it.

30. [What the operator settles is settled inside tillr](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md)
    and [ended-item saves](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-ended-item-saves.md): each kind of hand action gets a
    taker inside tillr, `refs/tillr/ended/<run>` ends without hand deletion, and lane saves bound
    untracked files before Git hashes them. All slices wait on no question after
    [`OQ-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#OQ-OD1)–[`OQ-OD3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#OQ-OD3)
    were ruled on 2026-12-02.

32. [RAM-backed `/tmp` for tillr's workspace, with `/tmp` use measured and shrunk to fit](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/workspace-tmpfs-scratch.md):
    built and graduated to reference. Bounds each check and run to a short private `/tmp`
    directory, compiles one stripped test binary per sharded Go package, disables Node's
    `/tmp/node-compile-cache` in ephemeral runs, stops leaking notify `.sock.lock` files, moves
    ephemeral check and suite scratch off workspace btrfs with bounded failure-artifact
    preservation, and watches ten-lane `/tmp` occupancy against a `2 GiB` ceiling on
    `drain.tmp-usage` (`123f510c`, `2e3c666b`, `70c72ed2`, `1a172b7f`, `de8990ce`, `aab7689f`,
    `a247b891`, `cd69eafc`, `9a010977`; [`OQ-WT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/workspace-tmpfs-scratch.md#OQ-WT1)
    and [`OQ-WT2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/workspace-tmpfs-scratch.md#OQ-WT2) settled on Option A under the
    open-question gate; enabling `ephemeral_storage = "tmpfs"` waits on the separate repository's
    `yolo-jail.toml`).

33. [Convergence](../design/tillr-convergence.md): a cold machine rebuilds the queue from the
    documents, drains it and shows every stopped item with the act that moves it.

34. [Every fallback in the drain, the run adapters and the gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-fallback-inventory.md):
    each path that runs because the intended one failed is removed with a loud failure, or kept
    on the owner's acceptance. Behind its eight questions.

35. [The judge and the item lifecycle](../reference/tillr-judge-and-lifecycle.md): built and
    graduated to reference (automatic escalation on tested `seat` obstacles removed in `3ec96100`
    under [`OQ-JL5`](../reference/tillr-judge-and-lifecycle.md#OQ-JL5); `delivery` obstacle built
    in `0b93367d` and `9725b59f`).

36. *The escalation ladder* — promoted to [Tier 0](#tier-0-queue-escalation-and-graph-correctness)
    above.

37. [The mechanic seat and automatic threshold escalation](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-mechanic-escalation.md):
    after the escalation ladder and operator decisions inside tillr because it fits the dedicated
    mechanic seat and threshold chain onto them, and ahead of storage trials because
    non-converging items and red trunks otherwise wait on a person. Core slices proceed while
    queue-reorder, revert-scope and profile rulings hold the rest.

38. [Storage](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-storage.md): fix the store's usage faults, then compare today's
    store with the proposed structures on one workload. Last here because its trials decide
    whether any change is worth making.

- *Scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers* — promoted to
  [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
  above.

- **One clean way to run only the rescue work, hold the rest, and put it all back**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md)). Settled at `DECIDED`: Task `qr7` (`tillr item class`,
  [`OQ-QR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#OQ-QR3)) is built on `main` (`ef2b8519`), and remaining
  tasks `qr1`–`qr6` are unblocked after the owner's 2026-12-02 rulings on
  [`OQ-QR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#OQ-QR1) through
  [`OQ-QR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#OQ-QR3); awaiting owner release from the Icebox.

- **Counting process slots, stopping shim loops, and reaping or holding run survivors**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/process-slot-bounds-and-run-reaping.md)). Tasks `s1` through `s4` are built
  on `main` (`bdfdf5a6`, `ca3577fd`, `e68efe37`, `b99942f6`, `dc59194c`); delegating writable
  per-run cgroup v2 subtrees with hard `pids.max` caps (Task `s5`) waits on
  [`OQ-PSB1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/process-slot-bounds-and-run-reaping.md#OQ-PSB1).

- [Forbid raw `syscall.Kill` and `unix.Kill` outside `procgroup` and `proctest`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/forbid-raw-kill-outside-procgroup.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/forbid-raw-kill-outside-procgroup-plan.md)): replaces the regex-only
  production scan in `tools/tillr/procgroup` with a Go AST scanner covering both production and
  `*_test.go` files under `tools/` for `syscall.Kill` and `unix.Kill`, adds
  `proctest.SignalOwned`, and migrates all 17 offending test files under `tools/` to `procgroup`
  or `proctest` (`rk1` and `rk2`, zero open-question waits).

- [Prevent `conflict-answer` `write_scope` from diffing a sibling objector head](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/conflict-answer-write-scope-base.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/conflict-answer-write-scope-base-plan.md)): binds `conflict-answer@v1`
  `worker_session.node_base_sha` to the commit actually checked out in the node worktree
  (`base_sha` when starting on `base_sha`, `objector_head_sha` only when starting on
  `objector_head_sha`) and guards `fenceDiffBase`, `settleNodeFormat`,
  `settleConflictAnswerMechanical`, and `settle` so a non-ancestor `nodeBase` cannot trigger false
  `boundary-scope-escape` refusals (`caw1`, zero open-question waits).

- [Route non-build seat worker obstacles through `routeObstacle`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/non-build-seat-obstacle-routing.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/non-build-seat-obstacle-routing-plan.md)): removes the build-only seat
  check (`d.Seat == "" || d.Seat == "build"`) from `workerContract` in
  `tools/tillr-drain/drain/obstacle_route.go` so non-build seat workers (`seat: design`, `edit`,
  `plan`, etc.) on regular items (`BlockConflict == nil`, `Backend != "command"`, non-comment
  items) route complete `OBSTACLE: trunk` (and `delivery` / `tooling`) reports through
  `Loop.routeObstacle` instead of falling through to `Loop.reportedBlock` and misrouting into a
  `waiting_on: "design"` conflict (`nbor1`, zero open-question waits).

- **What a builder does on a trunk-repair task when the task text is wrong or the base is red**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-repair-builder-obstacles.md)). Slices `trb1` through `trb5` are
  unblocked after [`OQ-TRB1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-repair-builder-obstacles.md#OQ-TRB1) and
  [`OQ-TRB2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-repair-builder-obstacles.md#OQ-TRB2) were pruned under the
  open-question gate (`trb6` deferred).

- **Started-item step dispatch order and pass-over recording**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/started-item-step-dispatch-order.md)): built and graduated to
  reference. Dispatches dispatchable ready later steps ahead of unstarted first steps within the
  same priority class ([`D-SSD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/started-item-step-dispatch-order.md#D-SSD1),
  [`OQ-SSD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/started-item-step-dispatch-order.md#OQ-SSD1) Option A) alongside
  transition-only pass-over recording
  ([`D-SSD2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/started-item-step-dispatch-order.md#D-SSD2),
  [`D-SSD3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/started-item-step-dispatch-order.md#D-SSD3)) in `22e115d2`, `07ef040b`,
  and `aca24d3d` (optional `S4` not built under
  [`OQ-SSD2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/started-item-step-dispatch-order.md#OQ-SSD2) Option A).

- **A repository declares once the environment variables every lane run receives**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-lane-env.md)): built and graduated to reference (`4858016d`).
  Parses trunk-only `[lanes.env]` in `.tillr.toml` with bounded single-pass caller interpolation,
  a hard denylist, live reload with `settings-drift` alarms, and a `## Facts carried` brief
  summary under designer's decisions [`D-LEV1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-lane-env.md#D-LEV1) through
  [`D-LEV5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-lane-env.md#D-LEV5) from an operator request (which the owner may
  overturn).

- **A working method one run finds reaches later runs before they hold on the same tool**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-working-methods.md)): built on `main` across `wm1` (`2f1b0143`),
  `wm2` (`98d3c7af`), `wm3` (`ad90f007`, `be021a61`, `05adcbc3`, `e38b97d2`), and `wm4`
  (`a81b3490`) under designer's decisions
  [`D-WM1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-working-methods.md#D-WM1)–[`D-WM6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-working-methods.md#D-WM6)
  and pruned [`OQ-WM1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-working-methods.md#OQ-WM1)–[`OQ-WM3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-working-methods.md#OQ-WM3)
  (which the owner may overturn) and graduated to `CURRENT`.

## 5. Items: how work enters, is sized and is repaired

Fifth by rule 3: the item model is the substrate of sections 6 and 7.

39. [The vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md): worktrees and scratch belong to items
    (*The item graph is the whole path* is promoted to
    [Tier 0](#tier-0-queue-escalation-and-graph-correctness) above). First because the entries
    below assume it.

40. [Scheduling and notifications](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-scheduling-and-notifications.md): the
    scheduling pass decides only which ready node runs next. Six slices, in order.

41. [An oversized item lands in parts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md): the accepted parts of a
    change land without the part objected to.

43. [Criterion repair](../reference/criterion-repair.md): built on `main` across all four
    slices (`154bb082`, `c9d4e323`, `50999f3c`, `d55be1cf`) and graduated to `CURRENT`; a
    frozen criterion that was wrong when written or later stale is superseded with a reason by
    the design seat instead of closing its item.

44. [A design with no open questions moves straight to planning](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-design-to-planning-transition.md):
    built on `main` across all six slices (`s1`–`s6`) and graduated to `CURRENT`, including
    late-comment in-flight piece handling ([`OQ-DT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-design-to-planning-transition.md#OQ-DT1))
    and the existing-backlog cutover ([`OQ-DT2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-design-to-planning-transition.md#OQ-DT2)).

45. [The queue mirrors the roadmap's outstanding designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md)
    and [per-step question holds](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-per-step-question-holds.md) (built and
    graduated to reference): every unfinished design a roadmap routes has one item in the queue,
    build steps live in a companion plan, and an unanswered question holds only the steps that
    depend on its answer.

46. [Early design landing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-early-design-landing.md): a question and the design
    it is about land ahead of the item that raised them.

47. [The idea pipeline](../design/tillr-idea-pipeline.md): item kinds, the typed lineage edge and
    the lineage view. Its item kinds wait on entry 3.

48. [Work reaches tillr through several doors](../design/tillr-intake-paths.md): each way work
    enters ends in one stored item record.

49. [Provisional design documents](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md): capture a prompt and
    its first questions on the trunk before the worked design pass.

50. [Scheduled tasks](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scheduled-tasks.md): a due time and a recurrence on an item.
    Settled and unbuilt; the substrate of the goal monitor in the [Icebox](#icebox).

51. [Multi-agent competition workflows with parallel entries and star judging](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-competition-workflow.md)
    ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-competition-workflow-plan.md)):
    last in this section after the item graph and core intake and repair designs because
    multi-round entrant fan-out and comparative judging build on item graphs to add an optional
    tournament workflow rather than unblocking ordinary queue items. Task `cw1` landed in
    `21a6e3df` and `cw2` is ready now; after `650205b2` pruned
    [`OQ-CW1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-competition-workflow.md#OQ-CW1),
    [`OQ-CW2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-competition-workflow.md#OQ-CW2),
    [`OQ-CW4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-competition-workflow.md#OQ-CW4), and
    [`OQ-CW6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-competition-workflow.md#OQ-CW6), remaining tasks `cw3`–`cw6` wait
    only on the owner's rulings on between-round checkpoints
    ([`OQ-CW3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-competition-workflow.md#OQ-CW3)) and default deliverable
    presentation ([`OQ-CW5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-competition-workflow.md#OQ-CW5)).

- **Several items hold on one named outside condition and leave it on one answer or probe**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-outside-condition-holds.md),
  [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-outside-condition-holds-plan.md)). All slices are unblocked after
  [`OQ-OC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-outside-condition-holds.md#OQ-OC1)–[`OQ-OC3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-outside-condition-holds.md#OQ-OC3)
  were pruned under the open-question gate.

- **An item names a tracked checklist, and each required step becomes a criterion at filing**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-checklists.md),
  [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-checklists-plan.md)). Tasks `ic1` (`ba9b8cd4`) and `ic2`
  (`08eb9f5b`) landed on `main`; remaining tasks `ic3`–`ic5` are unblocked after
  [`OQ-IC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-checklists.md#OQ-IC1) was pruned under the open-question gate.

- **Acting on document dependencies and question blockers without holding on whole documents**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-document-dependencies-and-question-blockers.md)). Tasks `ddq1`
  through `ddq6` are built on trunk (`67293339`, `2127d3a5`, `81e0a35e`, `f47b2a9a`, `b4cc372c`,
  `56f34a57`, `e50cef15`) after
  [`OQ-DDQ1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ1)–[`OQ-DDQ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ4)
  were pruned under the open-question gate; graduated to `docs/reference/`.

- **Removing the design workflow's upfront `open` step**
  ([reference](../reference/tillr-item-graphs.md#D-DWO1)). Built under designer's decision
  [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1) and
  [`OQ-RD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-RD1) Option A (owner may overturn):
  `RequestDefaultWorkflow["design"]` defaults to `single-worker@v1` (`f2d0dda7`) while
  `scouted-design@v1.json`, `design-from-scouts@v1.json`, and
  `workflowProposalOnlyPredecessors` remain intact,
  [Task `rs4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology)
  landed the design-session briefing and skill updates (`ba3da96a`), and the design graduated into
  [`docs/reference/tillr-item-graphs.md`](../reference/tillr-item-graphs.md).

- **In-doc audit tracking for designs waiting on owner OQs, and strict non-design folder routing**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/design-audit-tracking-for-ephemeral-store.md)). Implements the owner's
  2026-12-02 ephemeral-store ruling (`R-DA1`) with a mechanical top-level `design-audit:`
  frontmatter stamp (`D-DA1`–`D-DA4`) and generic allowlist-or-`stage:` folder routing (`D-DA5`,
  designer's decisions the owner may overturn). All four slices (`DA-B1` through `DA-B4`) wait on
  no open question.

- **External ticket bridge: tracker-agnostic CLI/JSON adapter contract with Flapboard as first reference adapter**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/external-ticket-bridge.md),
  [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/external-ticket-bridge-plan.md)). Defines `[[tickets.bridge]]` in
  `.tillr.toml`, a 6-operation CLI/JSON stdin/stdout adapter contract (`ticket.adapter.*`),
  closed-loop inbound intake into `request` vs. `idea` doors, durable outbox lifecycle sync
  (`triaged`, `in_progress`, `needs_info`, `resolved` with commit SHA, `declined`), generic
  `external_ticket_links` lineage in `tillr item show` and Observatory, outbound upstream filing,
  and the `flapboard` reference adapter (`D-ETB1`–`D-ETB9`, designer's decisions from an operator
  request that the owner may overturn). All six slices (`etb1` through `etb6`) wait on zero open
  questions.

## 6. Review before landing

Sixth: no agent reads a change before tillr lands it, and these designs add that reading. Behind
section 5 because a review returns to an item through the graph that section builds.

52. [A review before every code landing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md): an agent that did not
    write the change reads the diff as it will land.

53. [One compliance check on what an item is about to commit](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-design-document-check.md):
    a cheap agent holds a commit to written policies, never to logic.

54. [Review and compliance routing by kind of file](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md): which
    changed files trigger entries 52 and 53, and which rulebook each is checked against.

- *Shortening verify rounds* — promoted to
  [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
  above.

55. [Review comments on a design](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-review-comments.md): built on `main` across
    `rc1`–`rc4` (`2127d3a5`, `63022b94`, `0bef1e71`, `949cf458`) and graduated to `CURRENT`. The
    standing rule, FIFO `comment` track at `desk-<doc>`, native `docquestions` reader,
    `ReviewAdapter` seam, `tillr item comment` CLI, and post-save canonical reply receipts.

## 7. Seats and models

Seventh because it lowers the cost of every run and stops nothing when it is missing.

56. *Who chooses an item's seat, and what the plan step is for* — promoted to
    [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
    above.

57. *What a designer reads itself and what goes to scouts* — promoted to
    [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
    above.

58. *Planning and model tiering* — promoted to
    [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
    above.

59. [Seat profiles and one-command switching](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md) and
    [live changes to drain capacity](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config.md)
    ([build sketch](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config.md#8-build-phases-sketch)): named policies an operator
    switches while the drain runs.

60. [The `claude` run adapter](../reference/tillr-claude-backend.md) and
    [the landing call](../reference/tillr-landing-call.md): built on `main` across pi, Claude Code,
    and `native` (`6079c019`, `c9455679`, `10302089`, `2bd05bd3`), with
    [`OQ-LC1`](../reference/tillr-landing-call.md#OQ-LC1) settled (Option A, idle-until-proven
    worktree retention), and graduated to `CURRENT`.

61. [Replaying recorded tasks against several models](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/model-benchmarks-from-drain-records.md):
    its first step, copying the shortlisted task records, runs no model.

62. [Driving all of tillr with any backend through scripted fakes](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-scripted-fakes.md):
    last in this section after the landing call, seat profiles and quota profile switching
    because its offline scripted harness exercises every run adapter and profile switch end to
    end without live credentials. Core fake and scenario slices proceed while command exposure
    and gate-matrix scope wait on the owner's rulings.

## 8. Watching and alerts

Eighth: these report what sections 3 and 4 repair.

- [Alert episode deduplication, item-linked quiet periods, and reminder lifecycle](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md):
  built on `main` across all four slices — `B1` episode deduplication (`69e749ef`), `B2`
  fix-linked quiet periods (`91f14b0b`), `B3` resolved-history wake suppression and batched
  reminders (`1b914bca`), and `B4` auto-settlement and queue routing of resolved alerts
  (`654675cb`) — with [`OQ-TWAF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1)
  and [`OQ-TWAF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF2)
  settled, and graduated to `CURRENT`.

63. [The alert triage seat](../reference/tillr-alert-triage-seat.md): built; triage runs in a seat
    inside tillr on top of [the alert workflow](../reference/tillr-watch-alert-workflow.md).

- [Add `--outcome no-change` to `tillr watch settle` (TILLR-13)](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch-settle-no-change.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch-settle-no-change-plan.md)): amends
  [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1)
  ([`D-TW64`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW64)) per the 2026-12-07 owner ruling on Flapboard
  `TILLR-13` to allow settling investigated alerts with `--outcome no-change` without `--item`
  when `--by`, `--cause`, and `--evidence` are all non-empty (`wsnc1`, zero open-question waits).

- [Exclude post-gate review objections from `drain-repeated-item-conflicts`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/watch-exclude-post-gate-conflicts.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/watch-exclude-post-gate-conflicts-plan.md)): amends
  [`D-TW51`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW51)
  ([`D-TW-RIC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1))
  backward-only so routine post-gate review objections (`event.conflict_id matches "^post-gate-"`
  with `event.waiting_on == "design"`, staged by `stagePostGateDesignerRepair`) are excluded from
  `drain-repeated-item-conflicts` and do not combine with a single worker obstacle to trigger a
  false alert (`wpg1`, zero open-question waits).

- [Exempt `sync-design` parents resolved by their own child slices from `drain-resolved-elsewhere-after-run` (TILLR-10)](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/watch-exempt-sync-design-resolved-elsewhere.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/watch-exempt-sync-design-resolved-elsewhere-plan.md)): exposes
  `item.intake_source` through the source-neutral `items` watch projection and narrows
  `drain-resolved-elsewhere-after-run.toml` so normal `tillr-item/sync` `doc:` stage completions
  of `sync-design` parent items do not fire false-positive warnings while genuine wasted-run
  `resolved-elsewhere` alerts remain active (`resd1`, zero open-question waits).

64. [The watch rules not yet shipped](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md): the designed rules that have no
    file under [`config/tillr/watch/`](../../tillr-watch/rules/).

65. [Watching the hosted continuous-integration run of each published commit](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-hosted-ci-watch.md):
    after the alert workflow, alert triage seat and watch rules because it routes distinct
    hosted failures through them, and ahead of read-face timing, session recording and the
    general non-tillr watch because published commits that fail hosted checks otherwise go
    unwatched until a person checks the remote. Slices 1 and 2 (`s1`–`s2`) are built
    (`f8847346`, `46d640fa`); [`OQ-CI1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-hosted-ci-watch.md#OQ-CI1)–[`OQ-CI3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-hosted-ci-watch.md#OQ-CI3)
    settled under the open-question gate, unblocking Slices 3–5 (`s3`–`s5`).

- [First-class whale operating model, binary alert remediation, and unified operator briefing](../design/whale-operating-model-and-alert-escalation.md):
  replaces the external `attended-drain` stopgap with a versioned, language-agnostic whale
  operating contract (`tillr operator contract`), binary `auto-item` vs. `escalate` watch
  remediation wired to
  [`D-TW-AF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1)–[`D-TW-AF5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF5)
  and [`D-TB6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/load-invariant-test-budgets-and-slowness-profiling.md#D-TB6), a
  three-rung out-of-band escalation ladder, and one read-only machine-readable briefing command
  (`tillr operator brief --json`). All three open questions
  ([`OQ-WO1`](../design/whale-operating-model-and-alert-escalation.md#OQ-WO1)–[`OQ-WO3`](../design/whale-operating-model-and-alert-escalation.md#OQ-WO3))
  are settled and all six slices are built on `main` (`WO-B1` `1f329dfe`, `WO-B2` `f8a45056` /
  adjusted `4ab491a9`, `WO-B3` `7bf81cd8`, `WO-B4` `8b63764c`, `WO-B5`
  `4f08cc4c`/`c033b009`/`585d4c62`, and `WO-B6` `0ad00dc6`); both the design and its
  [companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/whale-operating-model-and-alert-escalation-plan.md) are
  `stage: BUILT`.

- *Observatory Control Room* — promoted to [Tier 0.5](#tier-05-observatory-control-room-orthogonal-1-berth)
  above.

66. [Read-face timing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-read-face-timing.md): a slow read command is measured and
    alerted on without the read writing to the store. Built on `main` across Slice 1 (`rft1`,
    `c857afb9`, single-flight sampler and `drain.read-face-timing` event) and Slice 2 (`rft2`,
    `5f868cfa`, live-baseline-calibrated `read-face-slow.toml` watch rules); both the design and
    its [companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-read-face-timing-plan.md) are `stage: BUILT`.

67. [Session recording](../design/session-recording.md): slices `sr1` (`59aed743`, Claude logs and
    `run.record.json` usage) and `sr2` (`313e3e84`, JSON-safe `bash-shim.sh`) are built on `main`;
    two independent slices remain in the [companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/session-recording-plan.md)
    (`sr3` shim wiring for `run-agy` and `run-muse`, and `sr4` removing retired `slot-waits.jsonl`
    readers).

68. [A watch any agent can use without tillr](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md): lower priority
    than the drain's own work by the owner's instruction. Slices 1 through 7 are built on `HEAD`;
    the remaining three slices (`s8` to `s10`) wait on
    [`OQ-GW1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW1) to
    [`OQ-GW3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW3).

## 9. Packaging and contracts

Last because it changes how tillr is delivered and nothing about what it does.

69. [Every tillr utility has a written contract](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md): what each
    provides and expects, kept by fast tests. Five slices wait on no question.

70. [Self-hosted building](../design/tillr-selfhosted-build.md): tillr builds from what Git
    holds, so the pack's source copy can go. Related to entry 1, which decides the first build.

71. [What tillr changes for a consuming pipeline](../design/tillr-separable-parts.md) and
    [the unbuilt units of the core and charter split](../design/tillr-core-and-git-landing.md#85-the-unbuilt-units):
    all five separable-parts slices (`s1`–`s5`: `7aca104c`, `e375b693`, `c988c8df`, `a3f0cb26`,
    `d6454051`) have landed while [`OQ-FQ7`](../design/tillr-separable-parts.md#OQ-FQ7) and
    [`OQ-FQ8`](../design/tillr-separable-parts.md#OQ-FQ8) remain blocked on AutoQA leaving the
    Icebox; the five unbuilt units in the core-and-charter split remain.

72. [Per-kind charter lifecycles, recorded decision moves and owner handoffs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-charter-kinds-moves-and-owner-handoff.md):
    after the consuming-pipeline and core-and-charter split entry because it resolves a
    consuming pipeline's item-kind, move-reason and completion-handoff gaps on top of them, and
    ahead of non-landing workflow gaps because charter item kinds and state transitions sit
    beneath workflow execution. The build items wait on the owner's charter-kind, move-reason
    and handoff-state rulings.

74. [Installing tillr without a yolo jail](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/installing-tillr-outside-yolo.md): install
    prebuilt release archives on a Linux or macOS host through Homebrew or a POSIX install script
    into `<prefix>/bin` and `<prefix>/share/tillr`, with executable-relative sidecar discovery and
    embedded default workflows. One slice waits on no question; public archives and installers wait
    on Python removal, embedded watch rules, and its three questions.

75. [Who made the decisions recorded in the designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md): the owner
    keeps, overturns or reopens the decisions a designer made. It is last in build order because
    it builds nothing; its questions are listed in
    [Open decisions that block entries](#open-decisions-that-block-entries) above.

## Icebox

Wanted, not now, by the owner's call. Picking one up means giving it a place above.

- **Fetching pending design comments from a Vantage server.** A server poller, its quiet window
  per document and its settings are outside
  [the review comments reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-review-comments.md#OQ-RC4).

- **Prices on the observatory.** The pages show usage and never a price
  ([usage without dollar prices](../reference/observatory-redesign.md#usage-without-dollar-prices)).
  Picking it up means settling how a price is derived per backend, including a subscription that
  is not billed per run, cached tokens, and models whose price changes.

- **The `muse` run adapter** ([reference](../reference/tillr-muse-backend.md#adapter-contract-and-write-boundary)).
  The adapter stays in the tree and no backend policy names it. Picking it up means naming it in a
  policy and running its live sandbox canary.

- **AutoQA, tillr's exploratory testing of itself** ([design](../design/tillr-autoqa.md)). No
  AutoQA code exists. Its question, [`OQ-AQ2`](../design/tillr-autoqa.md#OQ-AQ2), is blocked until
  the design is picked up, and so are
  [`OQ-FQ7`](../design/tillr-separable-parts.md#OQ-FQ7) and
  [`OQ-FQ8`](../design/tillr-separable-parts.md#OQ-FQ8).

- **The goal monitor** ([design](../design/tillr-goal-monitor.md)): a goal as a recurring item
  whose criteria are a property of the system. Nothing is built. Picking it up means a use for a
  scheduled check-in, ruling [`OQ-GM1`](../design/tillr-goal-monitor.md#OQ-GM1) and
  [`OQ-GM2`](../design/tillr-goal-monitor.md#OQ-GM2), and building
  [scheduled tasks](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scheduled-tasks.md) first.

- **Several backends for one seat, and spillover from a capped backend**
  ([`OQ-LD2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config.md#OQ-LD2)). A seat runs on one backend and
  nothing moves work to another by itself; an operator switches the policy. Picking it up means a
  small design that says whether work waits on a capped backend or spills to another, ruled
  before it is built.

- **A repository can declare shared install paths that lane workers may not write**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-shared-install-paths.md)). Built under designer's decision
  [`D-SIP1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-shared-install-paths.md#D-SIP1) (which the owner may overturn) and
  listed here without setting roadmap order: `.tillr.toml` `[lanes] protected_paths`
  (`lanes.protected_paths`) resolves per run into read-only `config.env` (`TILLR_PROTECTED_PATHS`)
  so the `install`, `cp`, `mv`, `ln`, `rm`, and `truncate` lane shims refuse writes to declared
  shared directories naming the setting, while per-run Linux mount confinement
  ([`tillr-lane-shims-plan.md` Task `t4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-lane-shims-plan.md#task-t4-add-per-run-linux-pid-and-mount-namespace-confinement-and-authority-side-ref-directory-setup))
  can bind-mount the same `LaneShimSpec.ProtectedPaths` entries read-only once placed.

## What this page does not cover

- **What is built.** The references under [`docs/reference/`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/) and each module's
  README describe it; [the design status table](design-status.md) lists every design.
- **Which item runs next.** That is the queue's answer, from `tillr-view waiting`.
